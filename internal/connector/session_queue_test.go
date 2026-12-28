package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/connector/admission"
)

const sessionPing int64 = 2085958521

// sessionPolicy is the policy the queue's tests admit under: the operator
// alone, the agent 999 as handoffOptions has it, and one served project.
func sessionPolicy() admission.Policy {
	return admission.Policy{AgentID: 999, Trust: admission.Trust{Mode: admission.TrustOperator, OperatorID: adapterOperatorID}}
}

func sessionServed() map[int64]admission.Project {
	return map[int64]admission.Project{adapterBucketID: {}}
}

// stampSession gives v its people and fingerprint under sessionPolicy, as
// admission writes them: the performer testEvent gives and the requester,
// for its bucket and trigger.
func stampSession(v *admission.Verdict) {
	p := sessionPolicy()
	p.Projects = sessionServed()
	stampUnder(p, v)
}

func stampUnder(p admission.Policy, v *admission.Verdict) {
	v.PolicyPeople = []int64{testEvent(v.EventID).CreatorID, v.RequesterID}
	v.PolicyFingerprint = p.Fingerprint(v.BucketID, v.Trigger, v.PolicyPeople...)
}

// admitForSession admits id as admission would under sessionPolicy.
func admitForSession(t *testing.T, ledger *Ledger, id int64, key string) {
	t.Helper()
	seenRecord(t, ledger, id)
	v := admittedVerdict(id, 0, key)
	stampSession(&v)
	_, err := ledger.Admission().Commit(context.Background(), v)
	require.NoError(t, err)
}

// admitPingForSession admits a line in the agent's Ping.
func admitPingForSession(t *testing.T, ledger *Ledger, id int64) {
	t.Helper()
	ev := testEvent(id)
	ev.EventType, ev.BucketID = "chat.line.created", sessionPing
	_, err := ledger.RecordSeen(context.Background(), ev, LanePoll)
	require.NoError(t, err)
	v := admittedVerdict(id, 0, admission.PingConversationKey(sessionPing))
	v.EventType, v.BucketID, v.Served, v.Class = "chat.line.created", sessionPing, false, ""
	v.Trigger = admission.TriggerPinged
	v.Reply = &admission.ReplyDestination{Kind: admission.ReplyChatLine, RecordingID: 1069480220}
	stampSession(&v)
	_, err = ledger.Admission().Commit(context.Background(), v)
	require.NoError(t, err)
}

func newSessionQueue(t *testing.T, ledger *Ledger, change func(*SessionQueueOptions)) *SessionQueue {
	t.Helper()
	opts := SessionQueueOptions{
		Ledger: ledger, Policy: sessionPolicy(), AgentID: 999, Pings: true,
		Served:   func() (map[int64]admission.Project, error) { return sessionServed(), nil },
		Interval: time.Hour,
	}
	if change != nil {
		change(&opts)
	}
	q, err := NewSessionQueue(opts)
	require.NoError(t, err)
	return q
}

// keepForSession runs the handoff in queue mode over what is admitted, and
// returns what it wrote to stdout.
func keepForSession(t *testing.T, ledger *Ledger, q *SessionQueue) string {
	t.Helper()
	var out bytes.Buffer
	opts := handoffOptions(ledger, &out)
	opts.Session, opts.Pings, opts.Buckets = q, q.opts.Pings, q.opts.Buckets
	require.NoError(t, handOffReady(context.Background(), opts))
	return out.String()
}

func nextNow(t *testing.T, q *SessionQueue, except ...int64) []SessionEntry {
	t.Helper()
	entries, err := q.Next(context.Background(), false, except)
	require.NoError(t, err)
	return entries
}

func entryIDs(entries []SessionEntry) []int64 {
	ids := make([]int64, 0, len(entries))
	for _, e := range entries {
		ids = append(ids, e.EventID)
	}
	return ids
}

func withheldReasons(t *testing.T, q *SessionQueue) map[int64]string {
	t.Helper()
	entries, err := q.Pending(context.Background())
	require.NoError(t, err)
	out := map[int64]string{}
	for _, e := range entries {
		out[e.EventID] = e.Withheld
	}
	return out
}

// In queue mode a request is kept, not printed: stdout says which event is
// queued and nothing of what it says, and the record waits for a session
// with its snapshot.
func TestAQueuedRequestIsKeptNotPrinted(t *testing.T) {
	ledger := newTestLedger(t)
	admitForSession(t, ledger, 1, "recording:1")
	q := newSessionQueue(t, ledger, nil)

	out := keepForSession(t, ledger, q)

	assert.Equal(t, `{"type":"queued","event_id":1,"recording_id":10304028972}`+"\n", out)
	assert.NotContains(t, out, `"type":"request"`)
	assert.NotContains(t, out, "please look")
	r := getRecord(t, ledger, 1)
	assert.Equal(t, StateSessionPending, r.State)
	assert.Empty(t, r.Reason)
	assert.NotEmpty(t, r.Decision.Snapshot, "the snapshot is kept while it waits")
	require.NotNil(t, r.SessionQueuedAt)

	// Handed off once: a second pass keeps nothing more.
	assert.Empty(t, keepForSession(t, ledger, q))
}

// next prints the line stdout would have printed for the same record, byte
// for byte, the acknowledgement boost and all, and the command's newline is
// the stream's.
func TestNextGivesTheBytesStdoutWouldHaveWritten(t *testing.T) {
	stdout := newTestLedger(t)
	admitForSession(t, stdout, 1, "recording:1")
	var printed bytes.Buffer
	opts, booster := ackOptions(stdout, &printed)
	require.NoError(t, handOffReady(context.Background(), opts))
	require.Len(t, booster.boosts, 1)

	queued := newTestLedger(t)
	admitForSession(t, queued, 1, "recording:1")
	q := newSessionQueue(t, queued, nil)
	var kept bytes.Buffer
	opts, booster = ackOptions(queued, &kept)
	opts.Session = q
	require.NoError(t, handOffReady(context.Background(), opts))
	require.Len(t, booster.boosts, 1, "the boost is given when the request is kept, as when it is printed")

	entries := nextNow(t, q)
	require.Len(t, entries, 1)
	assert.Equal(t, printed.String(), string(entries[0].Line)+"\n")
	assert.Contains(t, printed.String(), `"ack":{"boost_id":9001`, "the line carries the boost")
	assert.Contains(t, printed.String(), `"acknowledge":false`)
	assert.Contains(t, printed.String(), "\\u003cdiv\\u003e", "and the content is encoded as the stream encodes it")

	// Without a boost the line says an acknowledgement is still owed, as
	// stdout's does.
	stdout, queued = newTestLedger(t), newTestLedger(t)
	admitForSession(t, stdout, 1, "recording:1")
	admitForSession(t, queued, 1, "recording:1")
	printed.Reset()
	require.NoError(t, handOffReady(context.Background(), handoffOptions(stdout, &printed)))
	q = newSessionQueue(t, queued, nil)
	keepForSession(t, queued, q)
	entries = nextNow(t, q)
	require.Len(t, entries, 1)
	assert.Equal(t, printed.String(), string(entries[0].Line)+"\n")
	assert.Contains(t, printed.String(), `"acknowledge":true`)
}

// requestLineFromMain is the line origin/main's handoff (d8583ae0) wrote to
// stdout for admittedVerdict(1, 0, "recording:1") handed off with
// ackOptions: generated by running that commit's handOffReady over that
// record, not by this branch's encoder, with asked_at, added since, at its
// end. Both of this branch's paths must
// write it byte for byte, the newline included.
const requestLineFromMain = `{"type":"request","event_id":1,"event_type":"comment.created","trigger":"mentioned",` +
	`"recording":{"bucket_id":48699913,"recording_id":10304028972,"type":"Comment","title":"A comment",` +
	`"url":"https://app.basecamp.com/2914079/buckets/48699913/recordings/10304028972"},"ping":false,` +
	`"reply_to":{"kind":"comment","recording_id":10304028989},"requester_id":26909558,"role":"participant",` +
	`"owner":false,"acknowledge":false,"go":false,"ask":{"title":"","content":""},` +
	`"ack":{"boost_id":9001,"content":"👀"},"content":"\u003cdiv\u003eplease look\u003c/div\u003e",` +
	`"content_updated_at":"2026-09-16T10:00:00Z","asked_at":"2026-09-16T10:00:00Z"}` + "\n"

// The request line is the one plain basecamp connect has always written,
// on stdout and from next alike.
func TestTheRequestLineIsTheOneMainWrites(t *testing.T) {
	plain := newTestLedger(t)
	seenRecord(t, plain, 1)
	_, err := plain.Admission().Commit(context.Background(), admittedVerdict(1, 0, "recording:1"))
	require.NoError(t, err)
	var printed bytes.Buffer
	opts, _ := ackOptions(plain, &printed)
	require.NoError(t, handOffReady(context.Background(), opts))
	assert.Equal(t, requestLineFromMain, printed.String(), "stdout without the queue")

	queued := newTestLedger(t)
	admitForSession(t, queued, 1, "recording:1")
	q := newSessionQueue(t, queued, nil)
	var kept bytes.Buffer
	opts, _ = ackOptions(queued, &kept)
	opts.Session = q
	require.NoError(t, handOffReady(context.Background(), opts))
	entries := nextNow(t, q)
	require.Len(t, entries, 1)
	assert.Equal(t, requestLineFromMain, string(entries[0].Line)+"\n", "next")

	// And over the socket, as the command prints it.
	path, _ := serveSessionQueue(t, q)
	resp, err := CallSessionQueue(context.Background(), dialSession(t, path), SessionRequest{Op: SessionOpNext})
	require.NoError(t, err)
	require.Len(t, resp.Lines, 1)
	assert.Equal(t, requestLineFromMain, resp.Lines[0]+"\n", "next over the socket")
}

// A request kept for a session is still there however long the connector
// was stopped, and is handed over by the next connector that runs the
// queue. Neither a plain start nor one with an orchestrator touches it.
func TestAKeptRequestOutlivesRestartsAndOtherStarts(t *testing.T) {
	ledger := newTestLedger(t)
	admitForSession(t, ledger, 1, "recording:1")
	keepForSession(t, ledger, newSessionQueue(t, ledger, nil))

	// A plain start a week later, and one that delivers to a runner.
	var out bytes.Buffer
	plain := handoffOptions(ledger, &out)
	plain.Started = plain.Started.Add(7 * 24 * time.Hour)
	require.NoError(t, handOffReady(context.Background(), plain))
	delivered := 0
	runner := handoffOptions(ledger, &out)
	runner.Started = plain.Started
	runner.Deliver = func(context.Context, HandoffLine) error { delivered++; return nil }
	require.NoError(t, handOffReady(context.Background(), runner))
	assert.Empty(t, out.String())
	assert.Zero(t, delivered)
	assert.Equal(t, StateSessionPending, getRecord(t, ledger, 1).State)

	// The ledger closed and opened again, as a restart does.
	path := ledgerPath(t, ledger)
	require.NoError(t, ledger.Close())
	reopened, err := OpenLedger(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })
	q := newSessionQueue(t, reopened, nil)
	assert.Equal(t, []int64{1}, entryIDs(nextNow(t, q)))
}

func ledgerPath(t *testing.T, ledger *Ledger) string {
	t.Helper()
	var path string
	require.NoError(t, ledger.db.QueryRowContext(context.Background(), `SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&path))
	return path
}

// An ack closes a kept request as a printed one is closed, and acking it
// again is no error. What the queue never held is refused, and an acked
// request is handed over no more.
func TestAckClosesAKeptRequestOnce(t *testing.T) {
	ledger := newTestLedger(t)
	ctx := context.Background()
	admitForSession(t, ledger, 1, "recording:1")
	admitForSession(t, ledger, 2, "recording:2")
	q := newSessionQueue(t, ledger, nil)
	keepForSession(t, ledger, q)
	admitForSession(t, ledger, 3, "recording:3")

	res, err := ledger.AckSession(ctx, 1)
	require.NoError(t, err)
	assert.False(t, res.Already)
	r := getRecord(t, ledger, 1)
	assert.Equal(t, StateDiscarded, r.State)
	assert.Equal(t, ReasonHandedOff, r.Reason)
	assert.Empty(t, r.Decision.Snapshot, "the snapshot goes, as it does for a printed request")

	res, err = ledger.AckSession(ctx, 1)
	require.NoError(t, err)
	assert.True(t, res.Already)

	_, err = ledger.AckSession(ctx, 3)
	require.ErrorIs(t, err, ErrNotSessionPending, "an admitted record the queue has not kept")
	assert.Equal(t, StateAdmitted, getRecord(t, ledger, 3).State)
	_, err = ledger.AckSession(ctx, 99)
	require.ErrorIs(t, err, ErrNoSuchRecord)

	assert.Equal(t, []int64{2}, entryIDs(nextNow(t, q)))
	for id, want := range map[int64]string{1: "acked", 3: "unknown", 99: "unknown"} {
		line, err := q.Entry(ctx, id)
		require.NoError(t, err)
		assert.JSONEq(t, `{"type":"`+want+`","event_id":`+jsonID(id)+`}`, string(line), id)
	}

	// A request printed to stdout closes the same way and was never the
	// queue's: it is unknown to it, and an ack of it is refused.
	var out bytes.Buffer
	require.NoError(t, handOffReady(ctx, handoffOptions(ledger, &out)))
	require.Equal(t, ReasonHandedOff, getRecord(t, ledger, 3).Reason)
	line, err := q.Entry(ctx, 3)
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"unknown","event_id":3}`, string(line))
	_, err = ledger.AckSession(ctx, 3)
	require.ErrorIs(t, err, ErrNotSessionPending)
}

func jsonID(id int64) string {
	b, _ := json.Marshal(id)
	return string(b)
}

// A person may discard a kept request, and the queue then says so.
func TestAPersonDiscardsAKeptRequest(t *testing.T) {
	ledger := newTestLedger(t)
	ctx := context.Background()
	admitForSession(t, ledger, 1, "recording:1")
	q := newSessionQueue(t, ledger, nil)
	keepForSession(t, ledger, q)

	res, err := ledger.Discard(ctx, 1, "local:tester")
	require.NoError(t, err)
	assert.Equal(t, StateSessionPending, res.FromState)
	r := getRecord(t, ledger, 1)
	assert.Equal(t, StateDiscarded, r.State)
	assert.Equal(t, ReasonByOperator, r.Reason)

	assert.Empty(t, nextNow(t, q))
	line, err := q.Entry(ctx, 1)
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"discarded","event_id":1}`, string(line))
	_, err = ledger.AckSession(ctx, 1)
	require.ErrorIs(t, err, ErrNotSessionPending, "a session does not ack what a person closed")
}

// --except leaves out what the session already holds. Handing over is a
// read: two sessions waiting at once are both given the same request, and
// its ack is what closes it.
func TestNextLeavesOutWhatTheSessionHoldsAndIsARead(t *testing.T) {
	ledger := newTestLedger(t)
	for _, id := range []int64{1, 2, 3} {
		admitForSession(t, ledger, id, "recording:"+jsonID(id))
	}
	q := newSessionQueue(t, ledger, nil)
	keepForSession(t, ledger, q)

	assert.Equal(t, []int64{1, 2, 3}, entryIDs(nextNow(t, q)), "oldest kept first")
	assert.Equal(t, []int64{2}, entryIDs(nextNow(t, q, 1, 3)))
	assert.Empty(t, nextNow(t, q, 1, 2, 3), "without --wait, nothing is an answer")

	assert.Equal(t, StateSessionPending, getRecord(t, ledger, 2).State, "nothing was written")
}

// Two sessions waiting at once on an empty queue are both woken by one
// request kept, and both given it: neither takes it from the other.
func TestTwoWaitingSessionsAreBothGivenTheRequest(t *testing.T) {
	ledger := newTestLedger(t)
	q := newSessionQueue(t, ledger, nil) // a timer of an hour: only the request kept wakes them
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var (
		wg  sync.WaitGroup
		got [2][]int64
	)
	for i := range got {
		wg.Go(func() {
			entries, err := q.Next(ctx, true, nil)
			assert.NoError(t, err)
			got[i] = entryIDs(entries)
		})
	}
	// Both have read the empty queue and wait on the same change.
	waitFor(t, func() bool { return q.waiting.Load() == 2 })

	admitForSession(t, ledger, 1, "recording:1")
	keepForSession(t, ledger, q)
	wg.Wait()
	require.NoError(t, ctx.Err(), "both returned before the deadline, not with it")
	assert.Equal(t, [2][]int64{{1}, {1}}, got)
	assert.Equal(t, StateSessionPending, getRecord(t, ledger, 1).State, "nothing was written")
}

// A waiting next returns as soon as a request is kept, not on its timer.
func TestAWaitingNextReturnsWhenARequestIsKept(t *testing.T) {
	ledger := newTestLedger(t)
	q := newSessionQueue(t, ledger, nil) // a timer of an hour
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan []SessionEntry, 1)
	go func() {
		entries, err := q.Next(ctx, true, nil)
		assert.NoError(t, err)
		done <- entries
	}()
	waitFor(t, func() bool { return q.waiting.Load() == 1 })
	select {
	case <-done:
		t.Fatal("next returned with nothing kept")
	case <-time.After(50 * time.Millisecond):
	}

	admitForSession(t, ledger, 1, "recording:1")
	keepForSession(t, ledger, q)
	select {
	case entries := <-done:
		assert.Equal(t, []int64{1}, entryIDs(entries))
	case <-time.After(5 * time.Second):
		t.Fatal("next did not return once a request was kept")
	}
}

// What withholds a request can clear without anything written to the
// ledger: connect.json readable again. A waiting next sees it on its timer.
func TestAWaitingNextReturnsWhenAWithheldRequestClearsWithoutALedgerWrite(t *testing.T) {
	ledger := newTestLedger(t)
	admitForSession(t, ledger, 1, "recording:1")
	keepForSession(t, ledger, newSessionQueue(t, ledger, nil))

	var (
		mu       sync.Mutex
		readable bool
	)
	q := newSessionQueue(t, ledger, func(o *SessionQueueOptions) {
		o.Interval = 20 * time.Millisecond
		o.Served = func() (map[int64]admission.Project, error) {
			mu.Lock()
			defer mu.Unlock()
			if !readable {
				return nil, errors.New("connect.json cannot be read")
			}
			return sessionServed(), nil
		}
	})
	assert.Equal(t, map[int64]string{1: WithheldProjectsUnreadable}, withheldReasons(t, q))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan []SessionEntry, 1)
	go func() {
		entries, err := q.Next(ctx, true, nil)
		assert.NoError(t, err)
		done <- entries
	}()
	waitFor(t, func() bool { return q.waiting.Load() == 1 })
	time.Sleep(60 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("next returned a withheld request")
	default:
	}
	mu.Lock()
	readable = true
	mu.Unlock()
	select {
	case entries := <-done:
		assert.Equal(t, []int64{1}, entryIDs(entries))
	case <-time.After(5 * time.Second):
		t.Fatal("next did not return once the request was no longer withheld")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Each reason a pending request is withheld, and that it is withheld, not
// moved: it is handed over once the reason clears.
func TestWhatTheQueueWithholds(t *testing.T) {
	kept := func(t *testing.T) *Ledger {
		ledger := newTestLedger(t)
		admitForSession(t, ledger, 1, "recording:1")
		admitPingForSession(t, ledger, 2)
		keepForSession(t, ledger, newSessionQueue(t, ledger, nil))
		require.Equal(t, StateSessionPending, getRecord(t, ledger, 2).State)
		return ledger
	}

	t.Run("nothing", func(t *testing.T) {
		ledger := kept(t)
		assert.Equal(t, map[int64]string{1: "", 2: ""}, withheldReasons(t, newSessionQueue(t, ledger, nil)))
	})

	t.Run("a hold, and its review after the release", func(t *testing.T) {
		ledger := kept(t)
		q := newSessionQueue(t, ledger, nil)
		held, err := ledger.SetHold(context.Background(), "local:tester", HoldByOperator)
		require.NoError(t, err)
		assert.Equal(t, 2, held.Tagged, "a hold tags what the queue holds")
		assert.Equal(t, StateSessionPending, getRecord(t, ledger, 1).State, "and does not move it")
		assert.Equal(t, map[int64]string{1: WithheldHeld, 2: WithheldHeld}, withheldReasons(t, q))
		_, err = ledger.Release(context.Background(), "local:tester")
		require.NoError(t, err)
		assert.Equal(t, map[int64]string{1: WithheldReview, 2: WithheldReview}, withheldReasons(t, q))
		assert.Empty(t, nextNow(t, q))
	})

	t.Run("a project no longer served", func(t *testing.T) {
		ledger := kept(t)
		q := newSessionQueue(t, ledger, func(o *SessionQueueOptions) {
			o.Served = func() (map[int64]admission.Project, error) { return map[int64]admission.Project{}, nil }
		})
		assert.Equal(t, WithheldNotServed, withheldReasons(t, q)[1])
	})

	t.Run("outside --project", func(t *testing.T) {
		ledger := kept(t)
		q := newSessionQueue(t, ledger, func(o *SessionQueueOptions) { o.Buckets = []int64{adapterBucketID + 1} })
		assert.Equal(t, map[int64]string{1: WithheldOutOfScope, 2: WithheldPingsNotHeard}, withheldReasons(t, q),
			"a run narrowed to projects hears no Ping")
		q = newSessionQueue(t, ledger, func(o *SessionQueueOptions) { o.Buckets = []int64{adapterBucketID} })
		assert.Equal(t, map[int64]string{1: "", 2: WithheldPingsNotHeard}, withheldReasons(t, q))
	})

	t.Run("a run that does not hear Pings", func(t *testing.T) {
		ledger := kept(t)
		q := newSessionQueue(t, ledger, func(o *SessionQueueOptions) { o.Pings = false })
		assert.Equal(t, map[int64]string{1: "", 2: WithheldPingsNotHeard}, withheldReasons(t, q))
	})

	t.Run("someone taken out of the Ping since", func(t *testing.T) {
		guest := admission.Policy{AgentID: 999, Trust: sessionPolicy().Trust,
			Pings: map[int64]admission.PingTrust{sessionPing: {Participants: []int64{1002, 1003}}}}
		guest.Projects = sessionServed()
		ledger := newTestLedger(t)
		// Admitted under the policy without the guest's Ping entry: the
		// Ping's people are no part of a project request's rules.
		admitForSession(t, ledger, 1, "recording:1")
		ev := testEvent(2)
		ev.EventType, ev.BucketID = "chat.line.created", sessionPing
		_, err := ledger.RecordSeen(context.Background(), ev, LanePoll)
		require.NoError(t, err)
		v := admittedVerdict(2, 0, admission.PingConversationKey(sessionPing))
		v.EventType, v.BucketID, v.Served, v.Class = "chat.line.created", sessionPing, false, ""
		v.Trigger = admission.TriggerPinged
		v.RequesterID = 1002 // the guest the Ping entry lets in
		v.Reply = &admission.ReplyDestination{Kind: admission.ReplyChatLine, RecordingID: 1069480220}
		stampUnder(guest, &v)
		_, err = ledger.Admission().Commit(context.Background(), v)
		require.NoError(t, err)
		keepForSession(t, ledger, newSessionQueue(t, ledger, func(o *SessionQueueOptions) { o.Policy = guest }))

		same := guest
		same.Pings = map[int64]admission.PingTrust{sessionPing: {Participants: []int64{1003, 1002}}}
		q := newSessionQueue(t, ledger, func(o *SessionQueueOptions) { o.Policy = same })
		assert.Equal(t, map[int64]string{1: "", 2: ""}, withheldReasons(t, q), "the same people")

		other := guest
		other.Pings = map[int64]admission.PingTrust{sessionPing: {Participants: []int64{1002}}}
		q = newSessionQueue(t, ledger, func(o *SessionQueueOptions) { o.Policy = other })
		assert.Equal(t, map[int64]string{1: "", 2: ""}, withheldReasons(t, q),
			"someone else taken out of the Ping is none of this request's business")

		revoked := guest
		revoked.Pings = map[int64]admission.PingTrust{sessionPing: {Participants: []int64{1003}}}
		q = newSessionQueue(t, ledger, func(o *SessionQueueOptions) { o.Policy = revoked })
		assert.Equal(t, map[int64]string{1: "", 2: WithheldPolicyChanged}, withheldReasons(t, q),
			"the requester taken out of the Ping; the project's request does not turn on it")
	})

	t.Run("another project served since", func(t *testing.T) {
		ledger := kept(t)
		q := newSessionQueue(t, ledger, func(o *SessionQueueOptions) {
			o.Served = func() (map[int64]admission.Project, error) {
				return map[int64]admission.Project{adapterBucketID: {}, adapterBucketID + 1: {WatchCompletions: true}}, nil
			}
		})
		assert.Equal(t, map[int64]string{1: "", 2: ""}, withheldReasons(t, q), "a waiting request is not withheld for another project's sake")
	})

	t.Run("a project setting the request's trigger does not turn on", func(t *testing.T) {
		ledger := kept(t)
		q := newSessionQueue(t, ledger, func(o *SessionQueueOptions) {
			o.Served = func() (map[int64]admission.Project, error) {
				return map[int64]admission.Project{adapterBucketID: {WatchCompletions: true, ListenCampfires: []int64{77}}}, nil
			}
		})
		assert.Equal(t, map[int64]string{1: "", 2: ""}, withheldReasons(t, q),
			"a mention does not turn on watching completions or listening to a Campfire")
	})

	t.Run("someone else trusted, or the agent caps changed", func(t *testing.T) {
		ledger := kept(t)
		looser := sessionPolicy()
		looser.Trust.AllowlistIDs = []int64{4242}
		looser.Trust.AgentIDs = []int64{4343}
		looser.Trust.AgentDailyCap, looser.Trust.AgentThreadCap = 3, 2
		q := newSessionQueue(t, ledger, func(o *SessionQueueOptions) { o.Policy = looser })
		assert.Equal(t, map[int64]string{1: "", 2: ""}, withheldReasons(t, q),
			"letting someone else in, or another cap, leaves the requests waiting alone")
	})

	t.Run("the trust mode changed", func(t *testing.T) {
		ledger := kept(t)
		changed := sessionPolicy()
		changed.Trust.Mode = admission.TrustAllowlist
		q := newSessionQueue(t, ledger, func(o *SessionQueueOptions) { o.Policy = changed })
		assert.Equal(t, map[int64]string{1: WithheldPolicyChanged, 2: WithheldPolicyChanged}, withheldReasons(t, q))
	})

	t.Run("served projects that cannot be read withhold everything", func(t *testing.T) {
		ledger := kept(t)
		q := newSessionQueue(t, ledger, func(o *SessionQueueOptions) {
			o.Served = func() (map[int64]admission.Project, error) { return nil, errors.New("unreadable") }
		})
		assert.Equal(t, map[int64]string{1: WithheldProjectsUnreadable, 2: WithheldProjectsUnreadable}, withheldReasons(t, q))
		line, err := q.Entry(context.Background(), 2)
		require.NoError(t, err)
		assert.JSONEq(t, `{"type":"withheld","event_id":2,"reason":"projects_unreadable"}`, string(line))
	})

	t.Run("a policy whose served projects are unknown withholds everything", func(t *testing.T) {
		ledger := kept(t)
		unknown := sessionPolicy()
		unknown.ProjectsUnknown = true
		q := newSessionQueue(t, ledger, func(o *SessionQueueOptions) { o.Policy = unknown })
		assert.Equal(t, map[int64]string{1: WithheldProjectsUnreadable, 2: WithheldProjectsUnreadable}, withheldReasons(t, q),
			"even with the projects read and every fingerprint the same")
	})

	t.Run("a verdict from before the ledger kept a fingerprint", func(t *testing.T) {
		ledger := newTestLedger(t)
		admitOn(t, ledger, 1, "recording:1")
		q := newSessionQueue(t, ledger, nil)
		keepForSession(t, ledger, q)
		assert.Equal(t, map[int64]string{1: WithheldPolicyChanged}, withheldReasons(t, q))
	})
}

// serveSessionQueue serves q on a socket in a fresh directory until the
// test ends or stop is called, and returns the socket's path.
func serveSessionQueue(t *testing.T, q *SessionQueue) (path string, stop func()) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	path = filepath.Join(dir, "sock")
	if len(path) > 100 {
		t.Skip("the temporary directory is too deep for a socket address")
	}
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", path)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ServeSessionQueue(ctx, listener, q) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			require.NoError(t, <-done)
		})
	}
	t.Cleanup(stop)
	return path, stop
}

func dialSession(t *testing.T, path string) net.Conn {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(context.Background(), "unix", path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// Over the socket: the lines are the queue's own bytes; a wait the
// connector's stop ends says so; and a caller hanging up ends its wait.
func TestTheSessionQueuesSocket(t *testing.T) {
	ledger := newTestLedger(t)
	admitForSession(t, ledger, 1, "recording:1")
	q := newSessionQueue(t, ledger, nil)
	keepForSession(t, ledger, q)
	path, stop := serveSessionQueue(t, q)
	ctx := context.Background()

	resp, err := CallSessionQueue(ctx, dialSession(t, path), SessionRequest{Op: SessionOpNext, Wait: true})
	require.NoError(t, err)
	entries := nextNow(t, q)
	require.Len(t, entries, 1)
	assert.Equal(t, []string{string(entries[0].Line)}, resp.Lines)

	resp, err = CallSessionQueue(ctx, dialSession(t, path), SessionRequest{Op: SessionOpPending, EventID: 7})
	require.NoError(t, err)
	assert.Equal(t, []string{`{"type":"unknown","event_id":7}`}, resp.Lines)

	// A caller that hangs up mid-wait ends the wait it asked for.
	conn := dialSession(t, path)
	require.NoError(t, json.NewEncoder(conn).Encode(SessionRequest{Op: SessionOpNext, Wait: true, Except: []int64{1}}))
	waitFor(t, func() bool { return q.waiting.Load() == 1 })
	require.NoError(t, conn.Close())
	waitFor(t, func() bool { return q.waiting.Load() == 0 })

	// One still waiting when the connector stops is told it stopped, in so
	// many words on the wire.
	waiting := make(chan SessionResponse, 1)
	go func() {
		conn := dialSession(t, path)
		if !assert.NoError(t, json.NewEncoder(conn).Encode(SessionRequest{Op: SessionOpNext, Wait: true, Except: []int64{1}})) {
			return
		}
		var resp SessionResponse
		assert.NoError(t, json.NewDecoder(conn).Decode(&resp), "an answer, not a closed connection")
		waiting <- resp
	}()
	waitFor(t, func() bool { return q.waiting.Load() == 1 })
	stop()
	select {
	case resp := <-waiting:
		assert.True(t, resp.Stopped)
		assert.Empty(t, resp.Lines)
	case <-time.After(5 * time.Second):
		t.Fatal("the wait did not end with the connector")
	}

	_, err = (&net.Dialer{}).DialContext(ctx, "unix", path)
	assert.Error(t, err, "nothing listens once the connector stopped")
}

// The connector's stop does not wait on a caller that sent half a request:
// it is told the connector stopped, as a whole request waiting is, and the
// stop returns at once rather than at the read's timeout.
func TestAStopDoesNotWaitOnAHalfSentRequest(t *testing.T) {
	q := newSessionQueue(t, newTestLedger(t), nil)
	path, stop := serveSessionQueue(t, q)

	half := dialSession(t, path)
	_, err := half.Write([]byte(`{"op":"next","wa`))
	require.NoError(t, err)
	whole := dialSession(t, path)
	require.NoError(t, json.NewEncoder(whole).Encode(SessionRequest{Op: SessionOpNext, Wait: true}))
	waitFor(t, func() bool { return q.waiting.Load() == 1 })

	stopped := make(chan struct{})
	go func() { stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the stop waited on a request half sent")
	}
	for name, conn := range map[string]net.Conn{"half sent": half, "waiting": whole} {
		var resp SessionResponse
		require.NoError(t, json.NewDecoder(conn).Decode(&resp), name)
		assert.True(t, resp.Stopped, name)
	}
}

// Status's counts come from the running connector without a request line:
// how many it holds, how many it withholds, when the oldest was kept.
func TestTheSessionQueueCountsWithoutLines(t *testing.T) {
	ledger := newTestLedger(t)
	ctx := context.Background()
	q := newSessionQueue(t, ledger, nil)
	counts, err := q.Counts(ctx)
	require.NoError(t, err)
	assert.Equal(t, SessionCounts{}, counts)

	clock := time.Date(2026, 9, 16, 10, 0, 10, 0, time.UTC)
	ledger.now = func() time.Time { return clock }
	admitForSession(t, ledger, 1, "recording:1")
	admitPingForSession(t, ledger, 2)
	keepForSession(t, ledger, q)
	clock = clock.Add(time.Minute)
	admitForSession(t, ledger, 3, "recording:3")
	keepForSession(t, ledger, q)
	// A record with no line to give is withheld, as pending finds it.
	_, err = ledger.db.ExecContext(ctx, `UPDATE events SET snapshot = NULL WHERE id = 3`)
	require.NoError(t, err)

	narrowed := newSessionQueue(t, ledger, func(o *SessionQueueOptions) { o.Pings = false })
	counts, err = narrowed.Counts(ctx)
	require.NoError(t, err)
	reasons := withheldReasons(t, narrowed)
	assert.Equal(t, map[int64]string{1: "", 2: WithheldPingsNotHeard, 3: WithheldUnreadable}, reasons, "pending agrees")
	assert.Equal(t, 3, counts.Pending)
	assert.Equal(t, 2, counts.Withheld)
	require.NotNil(t, counts.OldestQueuedAt)
	assert.Equal(t, time.Date(2026, 9, 16, 10, 0, 10, 0, time.UTC), counts.OldestQueuedAt.UTC())

	path, _ := serveSessionQueue(t, narrowed)
	resp, err := CallSessionQueue(ctx, dialSession(t, path), SessionRequest{Op: SessionOpCounts})
	require.NoError(t, err)
	assert.Empty(t, resp.Lines, "no request line is sent")
	require.NotNil(t, resp.Counts)
	assert.Equal(t, 3, resp.Counts.Pending)
	assert.Equal(t, 2, resp.Counts.Withheld)
}

// A request the socket cannot read is answered, not hung on.
func TestTheSessionQueueRefusesARequestItCannotRead(t *testing.T) {
	q := newSessionQueue(t, newTestLedger(t), nil)
	path, _ := serveSessionQueue(t, q)
	conn := dialSession(t, path)
	_, err := conn.Write([]byte("not json\n"))
	require.NoError(t, err)
	var resp SessionResponse
	require.NoError(t, json.NewDecoder(conn).Decode(&resp))
	assert.False(t, resp.OK)
	assert.True(t, strings.HasPrefix(resp.Error, "the request could not be read"), resp.Error)

	_, err = CallSessionQueue(context.Background(), dialSession(t, path), SessionRequest{Op: "take"})
	assert.ErrorContains(t, err, `unknown operation "take"`)
}

// Status says how deep the queue is and how old its oldest request.
func TestStatusCountsTheSessionQueue(t *testing.T) {
	ledger := newTestLedger(t)
	ctx := context.Background()
	for _, read := range []func(context.Context) (Status, error){ledger.Status, ledger.Glance} {
		s, err := read(ctx)
		require.NoError(t, err)
		assert.Nil(t, s.SessionQueue, "a ledger that never kept a request says nothing of the queue")
	}

	clock := time.Date(2026, 9, 16, 10, 0, 10, 0, time.UTC)
	ledger.now = func() time.Time { return clock }
	admitForSession(t, ledger, 1, "recording:1")
	admitForSession(t, ledger, 2, "recording:2")
	keepForSession(t, ledger, newSessionQueue(t, ledger, nil))
	clock = clock.Add(90 * time.Second)

	for _, read := range []func(context.Context) (Status, error){ledger.Status, ledger.Glance} {
		s, err := read(ctx)
		require.NoError(t, err)
		require.NotNil(t, s.SessionQueue)
		assert.Equal(t, 2, s.SessionQueue.Pending)
		require.NotNil(t, s.SessionQueue.OldestQueuedAt)
		assert.Equal(t, time.Date(2026, 9, 16, 10, 0, 10, 0, time.UTC), s.SessionQueue.OldestQueuedAt.UTC())
		assert.Equal(t, int64(90), s.SessionQueue.OldestAgeSeconds)
	}
	s, err := ledger.Status(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, s.Queues[string(StateSessionPending)])

	recent, err := ledger.RecentRequests(ctx, 10)
	require.NoError(t, err)
	require.Len(t, recent, 2, "the console lists what waits for a session")
	assert.Equal(t, string(StateSessionPending), recent[0].State)
}

// A connector that dies without answering, a crash, reads to the caller as
// one that stopped.
func TestACallTheConnectorNeverAnsweredIsAStop(t *testing.T) {
	server, client := net.Pipe()
	go func() {
		var req SessionRequest
		_ = json.NewDecoder(server).Decode(&req)
		_ = server.Close()
	}()
	resp, err := CallSessionQueue(context.Background(), client, SessionRequest{Op: SessionOpNext, Wait: true})
	require.NoError(t, err)
	assert.True(t, resp.Stopped)
}

// What a start without the queue counts, to say requests wait for a
// session: every one kept and not acked, the oldest first, withheld or not.
func TestSessionWaitingCountsWhatNoOtherStartHandsOver(t *testing.T) {
	ctx := context.Background()
	ledger := newTestLedger(t)
	n, oldest, err := ledger.SessionWaiting(ctx)
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Nil(t, oldest, "nothing kept, nothing to say")

	admitForSession(t, ledger, 1, "recording:1")
	admitForSession(t, ledger, 2, "recording:2")
	keepForSession(t, ledger, newSessionQueue(t, ledger, nil))
	first := getRecord(t, ledger, 1).SessionQueuedAt
	require.NotNil(t, first)

	n, oldest, err = ledger.SessionWaiting(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	require.NotNil(t, oldest)
	assert.True(t, oldest.Equal(*first), "the oldest kept")

	_, err = ledger.AckSession(ctx, 1)
	require.NoError(t, err)
	n, _, err = ledger.SessionWaiting(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "an acked request no longer waits")
}

// A verdict's people are kept with its fingerprint, so the queue checks the
// same people later.
func TestAVerdictsPeopleAreKeptWithIt(t *testing.T) {
	ledger := newTestLedger(t)
	admitForSession(t, ledger, 1, "recording:1")
	d := getRecord(t, ledger, 1).Decision
	assert.Equal(t, []int64{testEvent(1).CreatorID, adapterOperatorID}, d.PolicyPeople)
	assert.NotEmpty(t, d.PolicyFingerprint)
}
