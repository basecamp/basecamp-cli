package commands

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp/eventfeed"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/connector"
	"github.com/basecamp/basecamp-cli/internal/connector/admission"
	"github.com/basecamp/basecamp-cli/internal/connector/ndjson"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// --session-queue is refused where nothing would read the queue, or where
// a runner would take its requests too: before anything is read from
// Basecamp.
func TestTheSessionQueueIsRefusedBesideAShadowOrARunner(t *testing.T) {
	f := newOperatorFixture(t)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--session-queue", "--shadow"}, "keeps no session queue"},
		{[]string{"--session-queue", "--orchestrator", "claude"}, "pass one or the other"},
		// A kept orchestrator starts with any one of the runner's flags.
		{[]string{"--session-queue", "--worker", "codex"}, "pass one or the other"},
		{[]string{"--session-queue", "--permissions", "guarded"}, "pass one or the other"},
		{[]string{"--session-queue", "--run"}, "pass one or the other"},
	} {
		_, err := f.run(t, output.FormatJSON, c.args...)
		e := usageError(t, err)
		assert.Equal(t, output.CodeUsage, e.Code, c.args)
		assert.Contains(t, e.Message, c.want, c.args)
	}
}

// sessionQueueFixture is a profile whose connector runs the session queue:
// its ledger, and the queue served on the profile's own socket as a run
// serves it.
type sessionQueueFixture struct {
	operatorFixture
	ledger *connector.Ledger
	queue  *connector.SessionQueue
	policy admission.Policy
	stop   func()
}

func newSessionQueueFixture(t *testing.T) *sessionQueueFixture {
	t.Helper()
	f := &sessionQueueFixture{operatorFixture: newOperatorFixture(t)}
	dir, err := connectStateDir("agent", f.file, false)
	require.NoError(t, err)
	f.ledger, err = connector.OpenLedger(filepath.Join(dir, connector.LedgerFile))
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.ledger.Close() })
	f.policy, err = f.file.Policy(f.file.Agent.PersonID)
	require.NoError(t, err)
	f.queue, err = connector.NewSessionQueue(connector.SessionQueueOptions{
		Ledger: f.ledger, Policy: f.policy, AgentID: f.file.Agent.PersonID, Pings: true,
		Served: func() (map[int64]admission.Project, error) { return f.file.Projects, nil },
	})
	require.NoError(t, err)
	return f
}

// serve serves the queue on the profile's socket until stop.
func (f *sessionQueueFixture) serve(t *testing.T) {
	t.Helper()
	dir, err := connectStatePath("agent", f.file, false)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	listener, err := listenConnectSessionQueue(ctx, dir)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- connector.ServeSessionQueue(ctx, listener, f.queue) }()
	var once sync.Once
	f.stop = func() { once.Do(func() { cancel(); require.NoError(t, <-done) }) }
	t.Cleanup(f.stop)
}

// admit admits event id in the served project, under the profile's policy.
func admitInto(t *testing.T, ledger *connector.Ledger, policy admission.Policy, projects map[int64]admission.Project, id int64) {
	t.Helper()
	ctx := context.Background()
	_, err := ledger.RecordSeen(ctx, eventfeed.Event{ID: id, Kind: "comment_created", EventType: "comment.created", Action: "created",
		CreatedAt: time.Now(), BucketID: setupProject, CreatorID: setupOperatorPerson, RecordingID: 77}, connector.LanePoll)
	require.NoError(t, err)
	policy.Projects = projects
	_, err = ledger.Admission().Commit(ctx, admission.Verdict{
		EventID: id, EventType: "comment.created", BucketID: setupProject, RecordingID: 77, RequesterID: setupOperatorPerson,
		State: admission.StateAdmitted, Trigger: admission.TriggerMentioned, Acknowledge: true, ConversationKey: "recording:" + jsonText(t, id),
		Reply: &admission.ReplyDestination{Kind: admission.ReplyComment, RecordingID: 70}, Served: true,
		RecordingURL: "https://app.basecamp.com/999/buckets/1/recordings/77",
		Snapshot: &admission.Snapshot{Type: "Comment", Title: "A <b>comment</b>", Content: "<div>" + operatorSecretContent + "</div>",
			UpdatedAt: time.Date(2026, 9, 16, 10, 0, 0, 0, time.UTC)},
		PolicyFingerprint: policy.Fingerprint(setupProject),
	})
	require.NoError(t, err)
}

func jsonText(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

// handOff runs the handoff over ledger until nothing is admitted, with the
// queue or without it, and returns what it wrote to stdout.
func handOffUntilDone(t *testing.T, ledger *connector.Ledger, f *sessionQueueFixture, session *connector.SessionQueue, id int64) string {
	t.Helper()
	var out lockedBuffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- connector.RunHandoff(ctx, connector.HandoffOptions{
			Ledger: ledger, Served: func() (map[int64]admission.Project, error) { return f.file.Projects, nil },
			Pings: true, AgentID: f.file.Agent.PersonID, Lines: ndjson.NewWriter(&out), Session: session,
			Interval: 5 * time.Millisecond,
		})
	}()
	require.Eventually(t, func() bool {
		r, ok, err := ledger.Get(context.Background(), id)
		return err == nil && ok && r.State != connector.StateAdmitted
	}, 5*time.Second, 5*time.Millisecond)
	cancel()
	require.NoError(t, <-done)
	return out.String()
}

// next prints, byte for byte, the line plain basecamp connect prints for
// the same request, whatever the output format asked for; pending and ack
// follow it through.
func TestTheSessionQueuesCommands(t *testing.T) {
	f := newSessionQueueFixture(t)

	// What plain basecamp connect prints for the request, from a ledger of
	// its own.
	plain, err := connector.OpenLedger(filepath.Join(t.TempDir(), "plain", connector.LedgerFile))
	require.NoError(t, err)
	t.Cleanup(func() { _ = plain.Close() })
	admitInto(t, plain, f.policy, f.file.Projects, 1)
	printed := handOffUntilDone(t, plain, f, nil, 1)
	require.True(t, strings.HasPrefix(printed, `{"type":"request","event_id":1,`), printed)

	admitInto(t, f.ledger, f.policy, f.file.Projects, 1)
	queued := handOffUntilDone(t, f.ledger, f, f.queue, 1)
	assert.Equal(t, `{"type":"queued","event_id":1,"recording_id":77}`+"\n", queued)
	admitInto(t, f.ledger, f.policy, f.file.Projects, 2)
	f.serve(t)

	for _, format := range []output.Format{output.FormatJSON, output.FormatStyled, output.FormatMarkdown} {
		out, err := f.run(t, format, "next", "--wait")
		require.NoError(t, err)
		assert.Equal(t, printed, out, format)
	}
	out, err := f.run(t, output.FormatJSON, "next", "--except", "1")
	require.NoError(t, err)
	assert.Empty(t, out, "without --wait, nothing to give is an answer")

	out, err = f.run(t, output.FormatJSON, "pending")
	require.NoError(t, err)
	assert.Equal(t, printed, out)
	out, err = f.run(t, output.FormatJSON, "pending", "2")
	require.NoError(t, err)
	assert.Equal(t, `{"type":"unknown","event_id":2}`+"\n", out, "admitted, and not kept for the session")

	_, err = f.run(t, output.FormatJSON, "ack", "2")
	assert.Equal(t, output.CodeUsage, usageError(t, err).Code, "the queue does not hold it")
	_, err = f.run(t, output.FormatJSON, "ack", "3")
	assert.Equal(t, output.CodeUsage, usageError(t, err).Code, "nor one the ledger does not")

	out, err = f.run(t, output.FormatJSON, "ack", "1")
	require.NoError(t, err)
	assert.Contains(t, out, `"already_acked": false`)
	out, err = f.run(t, output.FormatJSON, "ack", "1")
	require.NoError(t, err, "acking again is no error")
	assert.Contains(t, out, `"already_acked": true`)

	out, err = f.run(t, output.FormatJSON, "pending", "1")
	require.NoError(t, err)
	assert.Equal(t, `{"type":"acked","event_id":1}`+"\n", out)
	out, err = f.run(t, output.FormatJSON, "next")
	require.NoError(t, err)
	assert.Empty(t, out)
}

// Each way the reading commands end without an answer has a status of its
// own: no connector with the queue, and one that stopped while waiting.
func TestTheSessionQueuesCommandsSayWhyThereIsNoAnswer(t *testing.T) {
	f := newSessionQueueFixture(t)
	for _, args := range [][]string{{"next", "--wait"}, {"pending"}, {"pending", "1"}} {
		_, err := f.run(t, output.FormatJSON, args...)
		e := usageError(t, err)
		assert.Equal(t, output.CodeSessionQueueNotRunning, e.Code, args)
		assert.Equal(t, 11, output.ExitCodeFor(e.Code))
		assert.Contains(t, e.Message, `No connector is running with the session queue for profile "agent"`)
		assert.Contains(t, e.Hint, "basecamp connect -P agent --session-queue")
	}

	f.serve(t)
	got := make(chan error, 1)
	go func() {
		_, err := f.run(t, output.FormatJSON, "next", "--wait")
		got <- err
	}()
	time.Sleep(200 * time.Millisecond)
	select {
	case err := <-got:
		t.Fatalf("next returned with nothing kept: %v", err)
	default:
	}
	f.stop()
	select {
	case err := <-got:
		e := usageError(t, err)
		assert.Equal(t, output.CodeSessionQueueStopped, e.Code)
		assert.Equal(t, 12, output.ExitCodeFor(e.Code))
	case <-time.After(5 * time.Second):
		t.Fatal("next did not return when the connector stopped")
	}

	_, err := f.run(t, output.FormatJSON, "next", "--except", "x")
	assert.Equal(t, output.CodeUsage, usageError(t, err).Code)
}

// Status says whether the running connector has the queue on, how many
// requests it keeps and withholds, and how old the oldest is.
func TestStatusShowsTheSessionQueue(t *testing.T) {
	f := newSessionQueueFixture(t)
	admitInto(t, f.ledger, f.policy, f.file.Projects, 1)
	handOffUntilDone(t, f.ledger, f, f.queue, 1)
	_, err := f.ledger.SetHold(context.Background(), "local:tester", connector.HoldByOperator)
	require.NoError(t, err)

	status := func() connector.SessionQueueStatus {
		out, err := f.run(t, output.FormatJSON, "status")
		require.NoError(t, err, out)
		var envelope struct {
			Data connectStatusReport `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(out), &envelope), out)
		return envelope.Data.Status.SessionQueue
	}
	q := status()
	assert.False(t, q.On)
	assert.Equal(t, 1, q.Pending)
	assert.Nil(t, q.Withheld, "only a running connector can say")
	require.NotNil(t, q.OldestQueuedAt)

	f.serve(t)
	q = status()
	assert.True(t, q.On)
	assert.Equal(t, 1, q.Pending)
	require.NotNil(t, q.Withheld)
	assert.Equal(t, 1, *q.Withheld, "the hold withholds it")

	out, err := f.run(t, output.FormatStyled, "status")
	require.NoError(t, err)
	assert.Contains(t, out, "Session queue  on: 1 pending, 1 withheld, the oldest kept")
}
