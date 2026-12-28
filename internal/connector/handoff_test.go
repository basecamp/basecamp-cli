package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/connector/admission"
	"github.com/basecamp/basecamp-cli/internal/connector/ndjson"
)

func handoffOptions(ledger *Ledger, out *bytes.Buffer) HandoffOptions {
	return HandoffOptions{
		Ledger: ledger,
		Served: func() (map[int64]admission.Project, error) {
			return map[int64]admission.Project{adapterBucketID: {}}, nil
		},
		AgentID: 999,
		Lines:   ndjson.NewWriter(out),
		// testEvent's requests were made at 10:00 that day.
		Started: time.Date(2026, 9, 16, 10, 0, 30, 0, time.UTC),
	}
}

func handedOffLines(t *testing.T, out *bytes.Buffer) []HandoffLine {
	t.Helper()
	var lines []HandoffLine
	for raw := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
		if raw == "" {
			continue
		}
		var l HandoffLine
		require.NoError(t, json.Unmarshal([]byte(raw), &l))
		lines = append(lines, l)
	}
	return lines
}

// Every trusted request is written once, as the session reads it, and the
// connector is done with it. Two on one conversation are both handed off,
// oldest first: nothing waits for a worker.
func TestEachTrustedRequestIsHandedOffOnce(t *testing.T) {
	ledger := newTestLedger(t)
	admitOn(t, ledger, 1, "recording:1")
	admitOn(t, ledger, 2, "recording:1")
	var out bytes.Buffer
	opts := handoffOptions(ledger, &out)

	require.NoError(t, handOffReady(context.Background(), opts))
	require.NoError(t, handOffReady(context.Background(), opts))

	lines := handedOffLines(t, &out)
	require.Len(t, lines, 2)
	first := lines[0]
	assert.Equal(t, "request", first.Type)
	assert.Equal(t, int64(1), first.EventID)
	assert.Equal(t, "mentioned", first.Trigger)
	assert.True(t, first.Acknowledge)
	assert.Equal(t, "<div>please look</div>", first.Content)
	assert.Equal(t, "Comment", first.Recording.Type)
	assert.Equal(t, adapterBucketID, first.Recording.BucketID)
	assert.Equal(t, "https://app.basecamp.com/2914079/buckets/48699913/recordings/10304028972", first.Recording.URL)
	assert.Equal(t, int64(10304028989), first.ReplyTo.RecordingID)
	assert.Equal(t, int64(2), lines[1].EventID)

	for _, id := range []int64{1, 2} {
		r := getRecord(t, ledger, id)
		assert.Equal(t, StateDiscarded, r.State)
		assert.Equal(t, ReasonHandedOff, r.Reason)
	}
}

// A request made before this run started is not run late: nobody was there
// to take it.
func TestARequestFromBeforeTheRunIsNotHandedOff(t *testing.T) {
	ledger := newTestLedger(t)
	admitOn(t, ledger, 1, "recording:1")
	var out bytes.Buffer
	opts := handoffOptions(ledger, &out)
	opts.Started = opts.Started.Add(time.Hour)

	require.NoError(t, handOffReady(context.Background(), opts))

	assert.Empty(t, out.String())
	r := getRecord(t, ledger, 1)
	assert.Equal(t, StateDiscarded, r.State)
	assert.Equal(t, ReasonBeforeThisRun, r.Reason)
}

func TestAnOldRequestIsLoggedOnlyAfterDiscardSucceeds(t *testing.T) {
	for _, failSave := range []bool{false, true} {
		name := "saved"
		if failSave {
			name = "save_failed"
		}
		t.Run(name, func(t *testing.T) {
			ledger := newTestLedger(t)
			admitOn(t, ledger, 1, "recording:1")
			record := getRecord(t, ledger, 1)
			var out, logs bytes.Buffer
			opts := handoffOptions(ledger, &out)
			opts.Started = opts.Started.Add(time.Hour)
			opts.Logger = slog.New(slog.NewTextHandler(&logs, nil))
			if failSave {
				require.NoError(t, ledger.Close())
			}
			err := handOff(t.Context(), opts, opts.Policy, record)
			if failSave {
				require.Error(t, err)
				assert.NotContains(t, logs.String(), "is not handed off")
			} else {
				require.NoError(t, err)
				assert.Contains(t, logs.String(), "is not handed off")
				assert.Equal(t, ReasonBeforeThisRun, getRecord(t, ledger, 1).Reason)
			}
			assert.Empty(t, out.String())
		})
	}
}

// Only the projects the agent serves, narrowed to the run's --project.
func TestOnlyServedProjectsAreHandedOff(t *testing.T) {
	ledger := newTestLedger(t)
	admitOn(t, ledger, 1, "recording:1")
	var out bytes.Buffer
	opts := handoffOptions(ledger, &out)
	opts.Buckets = []int64{adapterBucketID + 1}

	require.NoError(t, handOffReady(context.Background(), opts))

	assert.Empty(t, out.String())
	assert.Equal(t, StateAdmitted, getRecord(t, ledger, 1).State, "left for a run that serves it")

	// And a project connect.json no longer serves, with no --project.
	opts = handoffOptions(ledger, &out)
	opts.Served = func() (map[int64]admission.Project, error) {
		return map[int64]admission.Project{adapterBucketID + 1: {}}, nil
	}
	require.NoError(t, handOffReady(context.Background(), opts))
	assert.Empty(t, out.String())
	assert.Equal(t, StateAdmitted, getRecord(t, ledger, 1).State)
}

// A Ping is in no project connect.json serves, and its operator's line is
// handed off all the same, saying it is a Ping's, even with no project
// served — by the one connector that hears Pings. Any other connector, and a
// run narrowed to projects, hands off none.
func TestAPingsRequestIsHandedOffWithNoServedProject(t *testing.T) {
	const ping int64 = 2085958521
	ping1 := func(t *testing.T, ledger *Ledger, id int64) {
		t.Helper()
		ev := testEvent(id)
		ev.EventType, ev.BucketID = "chat.line.created", ping
		_, err := ledger.RecordSeen(context.Background(), ev, LanePoll)
		require.NoError(t, err)
		v := admittedVerdict(id, 0, admission.PingConversationKey(ping))
		v.EventType, v.BucketID, v.Served, v.Class = "chat.line.created", ping, false, ""
		v.Trigger = admission.TriggerPinged
		v.Reply = &admission.ReplyDestination{Kind: admission.ReplyChatLine, RecordingID: 1069480220}
		_, err = ledger.Admission().Commit(context.Background(), v)
		require.NoError(t, err)
	}

	t.Run("handed off", func(t *testing.T) {
		ledger := newTestLedger(t)
		ping1(t, ledger, 1)
		admitOn(t, ledger, 2, "recording:1")
		var out bytes.Buffer
		opts := handoffOptions(ledger, &out)
		opts.Served = func() (map[int64]admission.Project, error) { return map[int64]admission.Project{}, nil }
		opts.Pings = true

		require.NoError(t, handOffReady(context.Background(), opts))

		lines := handedOffLines(t, &out)
		require.Len(t, lines, 1, "the project's record waits for its project to be served")
		assert.Equal(t, int64(1), lines[0].EventID)
		assert.True(t, lines[0].Ping)
		assert.Equal(t, "pinged", lines[0].Trigger)
		assert.Equal(t, ping, lines[0].Recording.BucketID)
		assert.Equal(t, InstructionReply{Kind: "chat_line", RecordingID: 1069480220}, lines[0].ReplyTo)
		assert.Equal(t, StateAdmitted, getRecord(t, ledger, 2).State)
	})

	t.Run("a project's line says it is none", func(t *testing.T) {
		ledger := newTestLedger(t)
		admitOn(t, ledger, 1, "recording:1")
		var out bytes.Buffer

		require.NoError(t, handOffReady(context.Background(), handoffOptions(ledger, &out)))

		lines := handedOffLines(t, &out)
		require.Len(t, lines, 1)
		assert.False(t, lines[0].Ping)
	})

	t.Run("a connector that does not hear Pings", func(t *testing.T) {
		ledger := newTestLedger(t)
		ping1(t, ledger, 1)
		admitOn(t, ledger, 2, "recording:1")
		var out bytes.Buffer
		opts := handoffOptions(ledger, &out)

		require.NoError(t, handOffReady(context.Background(), opts))

		lines := handedOffLines(t, &out)
		require.Len(t, lines, 1, "its served project's request is still handed off")
		assert.Equal(t, int64(2), lines[0].EventID)
		assert.Equal(t, StateAdmitted, getRecord(t, ledger, 1).State, "the Ping's is not")
	})

	t.Run("a run narrowed to projects", func(t *testing.T) {
		ledger := newTestLedger(t)
		ping1(t, ledger, 1)
		var out bytes.Buffer
		opts := handoffOptions(ledger, &out)
		opts.Buckets = []int64{adapterBucketID}
		opts.Pings = true

		require.NoError(t, handOffReady(context.Background(), opts))

		assert.Empty(t, out.String(), "a narrowed run hears no Ping, whatever it was told")
		assert.Equal(t, StateAdmitted, getRecord(t, ledger, 1).State)
	})
}

// The line names the project and, when they wrote the recording, the person
// who asked: the session needn't ask Basecamp as the agent.
func TestTheLineNamesTheProjectAndTheRequester(t *testing.T) {
	ledger := newTestLedger(t)
	seenRecord(t, ledger, 1)
	v := admittedVerdict(1, 0, "recording:1")
	v.Snapshot.ProjectName = "Bring your agents to Basecamp"
	v.Snapshot.RequesterName = "Rob Zolkos"
	_, err := ledger.Admission().Commit(context.Background(), v)
	require.NoError(t, err)
	var out bytes.Buffer

	require.NoError(t, handOffReady(context.Background(), handoffOptions(ledger, &out)))

	lines := handedOffLines(t, &out)
	require.Len(t, lines, 1)
	assert.Equal(t, "Bring your agents to Basecamp", lines[0].Recording.ProjectName)
	assert.Equal(t, "Rob Zolkos", lines[0].RequesterName)
}

// A record with nothing to hand off is closed under its own reason: status
// never claims a delivery that didn't happen.
func TestARecordWithNothingToHandOffIsNotCalledHandedOff(t *testing.T) {
	ledger := newTestLedger(t)
	admitOn(t, ledger, 1, "recording:1")
	_, err := ledger.db.ExecContext(context.Background(), `UPDATE events SET snapshot = '{not json' WHERE id = 1`)
	require.NoError(t, err)
	var out bytes.Buffer

	require.NoError(t, handOffReady(context.Background(), handoffOptions(ledger, &out)))

	assert.Empty(t, out.String())
	r := getRecord(t, ledger, 1)
	assert.Equal(t, StateDiscarded, r.State)
	assert.Equal(t, ReasonUnreadable, r.Reason)
}

// Control sequences in Basecamp's text never reach the line.
func TestTheLineCarriesNoTerminalControlSequences(t *testing.T) {
	ledger := newTestLedger(t)
	seenRecord(t, ledger, 1)
	v := admittedVerdict(1, 0, "recording:1")
	v.Snapshot.Content = "<p>fix it\u009b2J\x1b[31m now</p>"
	v.Snapshot.Title = "A \x1b]0;title\x07card"
	_, err := ledger.Admission().Commit(context.Background(), v)
	require.NoError(t, err)
	var out bytes.Buffer

	require.NoError(t, handOffReady(context.Background(), handoffOptions(ledger, &out)))

	lines := handedOffLines(t, &out)
	require.Len(t, lines, 1)
	for _, s := range []string{lines[0].Content, lines[0].Recording.Title} {
		assert.NotContains(t, s, "\x1b")
		assert.NotContains(t, s, "\u009b")
	}
	assert.Contains(t, lines[0].Content, "fix it")
}

// A task the worker connector left open, by a crash, doesn't keep requests on
// its conversation from being handed off, a follow-up joined to it included
// (Copilot on #814).
func TestATaskLeftOpenByTheWorkerConnectorBlocksNothing(t *testing.T) {
	ledger := newTestLedger(t)
	admitOn(t, ledger, 1, "recording:1")
	launch(t, ledger, 1) // the old dispatcher started a task, then crashed
	admitOn(t, ledger, 2, "recording:1")
	var out bytes.Buffer

	require.NoError(t, handOffReady(context.Background(), handoffOptions(ledger, &out)))

	lines := handedOffLines(t, &out)
	require.Len(t, lines, 1)
	assert.Equal(t, int64(2), lines[0].EventID)
}

// Every line says whose request it is, in the words the local connector uses:
// "operator" or "participant". A record admitted before admission settled a
// role, or carrying a role this build doesn't know, is handed off as a
// participant's: the session's participant rules are the ones that cannot
// lend anyone an operator's standing.
func TestTheLineSaysWhoseRequestItIs(t *testing.T) {
	for name, tc := range map[string]struct {
		role admission.Role
		want string
	}{
		"an operator's":                {admission.RoleOperator, "operator"},
		"a participant's":              {admission.RoleParticipant, "participant"},
		"one admitted before roles":    {"", "participant"},
		"one with a role nobody knows": {"owner", "participant"},
	} {
		t.Run(name, func(t *testing.T) {
			ledger := newTestLedger(t)
			seenRecord(t, ledger, 1)
			v := admittedVerdict(1, 0, "recording:1")
			v.Snapshot.Role = tc.role
			_, err := ledger.Admission().Commit(context.Background(), v)
			require.NoError(t, err)
			var out bytes.Buffer

			require.NoError(t, handOffReady(context.Background(), handoffOptions(ledger, &out)))

			lines := handedOffLines(t, &out)
			require.Len(t, lines, 1)
			assert.Equal(t, tc.want, lines[0].Role)
		})
	}
}

// owner is what admission settled (Snapshot.Owner), and only with an
// operator's role: a snapshot that says owner with any other role, or a record
// admitted before admission settled owner, is not the owner's. The session
// gates controlling the connector itself on this one field.
func TestTheLineSaysWhetherTheOwnerAsked(t *testing.T) {
	for name, tc := range map[string]struct {
		owner bool
		role  admission.Role
		want  bool
	}{
		"the owner":                     {true, admission.RoleOperator, true},
		"an operator who is not owner":  {false, admission.RoleOperator, false},
		"owner with a participant role": {true, admission.RoleParticipant, false},
		"one admitted before owner":     {false, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			ledger := newTestLedger(t)
			seenRecord(t, ledger, 1)
			v := admittedVerdict(1, 0, "recording:1")
			v.Snapshot.Owner, v.Snapshot.Role = tc.owner, tc.role
			_, err := ledger.Admission().Commit(context.Background(), v)
			require.NoError(t, err)
			var out bytes.Buffer

			require.NoError(t, handOffReady(context.Background(), handoffOptions(ledger, &out)))

			lines := handedOffLines(t, &out)
			require.Len(t, lines, 1)
			assert.Equal(t, tc.want, lines[0].Owner)
			assert.Contains(t, out.String(), `"owner":`, "false is written, not left out")
		})
	}
}

// A run that does the work itself is given each request after its line is
// written and before its record is closed. A delivery that fails leaves the
// record open, so the request is delivered again rather than lost; one that
// succeeds closes it, and it is not delivered twice.
func TestARequestIsDeliveredBeforeItsRecordIsClosed(t *testing.T) {
	ledger := newTestLedger(t)
	admitOn(t, ledger, 1, "recording:1")
	var out bytes.Buffer
	opts := handoffOptions(ledger, &out)
	var delivered []int64
	fail := true
	opts.Deliver = func(ctx context.Context, line HandoffLine) error {
		record, ok, err := ledger.Get(ctx, line.EventID)
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, StateAdmitted, record.State, "the record is still open while it is delivered")
		if fail {
			return assert.AnError
		}
		delivered = append(delivered, line.EventID)
		return nil
	}

	require.ErrorIs(t, handOffReady(context.Background(), opts), assert.AnError)
	assert.Equal(t, StateAdmitted, getRecord(t, ledger, 1).State)

	fail = false
	require.NoError(t, handOffReady(context.Background(), opts))
	require.NoError(t, handOffReady(context.Background(), opts))
	assert.Equal(t, []int64{1}, delivered)
	r := getRecord(t, ledger, 1)
	assert.Equal(t, StateDiscarded, r.State)
	assert.Equal(t, ReasonHandedOff, r.Reason)
}
