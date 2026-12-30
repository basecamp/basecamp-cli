package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/basecamp/basecamp-cli/internal/connector/admission"
	"github.com/basecamp/basecamp-cli/internal/connector/ndjson"
)

// The session queue is the handoff for a session that reads requests when it
// is ready for them rather than watching stdout. A connector started with
// --session-queue keeps each trusted request in its ledger as
// session_pending (handOff), and a session asks for them over the
// connector's socket: `basecamp connect next` waits for one and prints it,
// `pending` says where the queue stands, and `ack` closes one the session has
// taken on. The ledger is the queue, so a request kept survives the
// connector stopping, for any length of time, and is handed over once a
// connector with the queue runs again.
//
// Handing a request over is a read. Nothing is written when a session takes
// a line, so a session that loses one, or two that read at once, read it
// again; the ack is what closes it. Which requests are handed over is decided
// as each is read, by the connector running now: one it would not admit
// under the policy it runs with, or one a hold since tagged, is withheld and
// stays pending, and is handed over as soon as that changes.

// Reasons a pending request is withheld from the session.
const (
	// WithheldHeld: the hold marker stands. Nothing is handed over until
	// `basecamp connect release`.
	WithheldHeld = "held"
	// WithheldReview: a hold tagged the request for review, and no person
	// has authorized it since. A person discards it.
	WithheldReview = "review"
	// WithheldProjectsUnreadable: connect.json's served projects cannot be
	// read, so nothing can say whether any request is still served.
	WithheldProjectsUnreadable = "projects_unreadable"
	// WithheldPingsNotHeard: a Ping's request, and this run does not hear
	// the agent's Pings, or is narrowed to projects.
	WithheldPingsNotHeard = "pings_not_heard"
	// WithheldNotServed: the request's project is not served now.
	WithheldNotServed = "not_served"
	// WithheldOutOfScope: the project is served, and outside this run's
	// --project.
	WithheldOutOfScope = "out_of_scope"
	// WithheldPolicyChanged: where the request's own people stand changed
	// since it was admitted — one was taken off the allowlist, out of the
	// allowed agents or out of the Ping, the trust mode changed, or the
	// project setting its trigger turns on did. Changes about anyone or
	// anything else leave it alone (admission.Policy.Fingerprint).
	WithheldPolicyChanged = "policy_changed"
	// WithheldUnreadable: the record has no request line to give.
	WithheldUnreadable = "unreadable"
)

// QueuedLine is what stdout says of a request kept for a session: which
// event, and nothing of its content, which the session reads with next.
type QueuedLine struct {
	Type        string `json:"type"` // "queued"
	EventID     int64  `json:"event_id"`
	RecordingID int64  `json:"recording_id"`
}

// SessionStatusLine is the line pending writes for a request it does not
// hand over: "withheld" with its reason, or "acked", "discarded" or
// "unknown" for an event the queue does not hold.
type SessionStatusLine struct {
	Type    string `json:"type"`
	EventID int64  `json:"event_id"`
	Reason  string `json:"reason,omitempty"`
}

// SessionQueueOptions configure a SessionQueue: the run's own view of what
// it would admit, which is what decides what it hands over.
type SessionQueueOptions struct {
	Ledger *Ledger
	// Policy is the run's policy: trust and Pings as read at start. Its
	// projects are replaced by Served's at every read.
	Policy admission.Policy
	// Served is connect.json's served projects as they are now.
	Served func() (map[int64]admission.Project, error)
	// Buckets is the run's --project, and Pings whether it hears the
	// agent's Pings, as the handoff has them.
	Buckets []int64
	Pings   bool
	AgentID int64
	// Interval is how often a waiting next looks again with no change to the
	// ledger, for what changes without one: served projects read again, a
	// release by another process. Zero means DefaultSessionQueueInterval.
	Interval time.Duration
	Logger   *slog.Logger
}

// DefaultSessionQueueInterval is how often a waiting next looks again.
const DefaultSessionQueueInterval = time.Second

// SessionQueue answers a session's reads of the requests kept for it.
type SessionQueue struct {
	opts SessionQueueOptions

	mu sync.Mutex
	// changed is closed, and replaced, whenever the queue keeps a request.
	changed chan struct{}
	// waiting counts next calls blocked waiting for a change, for a test to
	// see one begin and end.
	waiting atomic.Int64
}

// NewSessionQueue checks the options and returns the queue.
func NewSessionQueue(opts SessionQueueOptions) (*SessionQueue, error) {
	switch {
	case opts.Ledger == nil:
		return nil, errors.New("connector: the session queue needs the ledger")
	case opts.Served == nil:
		return nil, errors.New("connector: the session queue needs the served projects")
	case opts.AgentID <= 0:
		return nil, errors.New("connector: the session queue needs the agent's Person id")
	}
	if opts.Interval <= 0 {
		opts.Interval = DefaultSessionQueueInterval
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	return &SessionQueue{opts: opts, changed: make(chan struct{})}, nil
}

// keep moves a record the handoff has acknowledged into the queue, at the
// revision it was read at, says so on lines, and wakes whoever waits.
func (q *SessionQueue) keep(ctx context.Context, lines *ndjson.Writer, record Record) error {
	kept, err := q.opts.Ledger.enqueueSession(ctx, record.ID, record.Revision)
	if err != nil {
		return err
	}
	if !kept {
		q.opts.Logger.Info("connector: a request that changed state while it was acknowledged is not kept for the session", "event_id", record.ID)
		return nil
	}
	q.notify()
	if err := lines.WriteLine(QueuedLine{Type: "queued", EventID: record.ID, RecordingID: record.RecordingID}); err != nil {
		return fmt.Errorf("connector: say event %d is queued: %w", record.ID, err)
	}
	return nil
}

func (q *SessionQueue) notify() {
	q.mu.Lock()
	defer q.mu.Unlock()
	close(q.changed)
	q.changed = make(chan struct{})
}

func (q *SessionQueue) changes() <-chan struct{} {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.changed
}

// SessionEntry is one pending request as the queue sees it now: its request
// line when it would hand it over, or why not.
type SessionEntry struct {
	EventID int64
	// Line is the request line, encoded exactly as the handoff writes it to
	// stdout, without its newline. Nil when withheld.
	Line []byte
	// Withheld is why it is not handed over; empty when it is.
	Withheld string
}

// Pending is every request the queue holds, oldest kept first, each handed
// over or withheld as the connector would decide now.
func (q *SessionQueue) Pending(ctx context.Context) ([]SessionEntry, error) {
	return q.entries(ctx, 0)
}

func (q *SessionQueue) entries(ctx context.Context, id int64) ([]SessionEntry, error) {
	rows, held, err := q.opts.Ledger.sessionRows(ctx, id)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	policy := q.policyNow()
	out := make([]SessionEntry, 0, len(rows))
	for _, row := range rows {
		entry := SessionEntry{EventID: row.record.ID}
		entry.Withheld = q.withheld(row, held, policy)
		if entry.Withheld == "" {
			line, err := q.line(ctx, row.record)
			switch {
			case err != nil:
				return nil, err
			case line == nil:
				entry.Withheld = WithheldUnreadable
			default:
				entry.Line = line
			}
		}
		out = append(out, entry)
	}
	return out, nil
}

// policyNow is the policy the connector would admit under now, as the
// admitter reads it: the run's, with the served projects as they are now,
// or marked unknown when they cannot be read.
func (q *SessionQueue) policyNow() admission.Policy {
	policy := q.opts.Policy
	served, err := q.opts.Served()
	if err != nil {
		policy.Projects, policy.ProjectsUnknown = nil, true
		return policy
	}
	policy.Projects = served
	return policy
}

// withheld is why row is not handed over, in the order a person would fix
// them: the hold, its review, the file, the scope, the policy.
func (q *SessionQueue) withheld(row sessionRow, held bool, policy admission.Policy) string {
	r := row.record
	switch {
	case held:
		return WithheldHeld
	case row.review && !row.authorized:
		return WithheldReview
	case policy.ProjectsUnknown:
		return WithheldProjectsUnreadable
	}
	// As handoffRecords selects: a served project inside --project, or a
	// Ping the run hears.
	ping := admission.IsPingConversation(r.Decision.ConversationKey, r.BucketID)
	_, isServed := policy.Projects[r.BucketID]
	inScope := len(q.opts.Buckets) == 0 || slices.Contains(q.opts.Buckets, r.BucketID)
	switch {
	case ping && (!q.opts.Pings || len(q.opts.Buckets) > 0):
		return WithheldPingsNotHeard
	case !ping && (!r.Decision.Served || !isServed):
		return WithheldNotServed
	case !ping && !inScope:
		return WithheldOutOfScope
	case r.Decision.PolicyFingerprint != policy.Fingerprint(r.BucketID, admission.Trigger(r.Decision.Trigger), r.Decision.PolicyPeople...):
		return WithheldPolicyChanged
	}
	return ""
}

// line is the request line the handoff would have written for record,
// encoded the same way, or nil when it has none.
func (q *SessionQueue) line(ctx context.Context, record Record) ([]byte, error) {
	pending, err := q.opts.Ledger.requestLine(ctx, record, q.opts.AgentID)
	if err != nil {
		return nil, err
	}
	if pending.err != nil {
		q.opts.Logger.Warn("connector: a request kept for the session has no line to give", "event_id", record.ID, "error", pending.err)
		return nil, nil //nolint:nilerr // a record with no line is withheld (unreadable), not a failed read

	}
	ack, err := q.opts.Ledger.recordedAck(ctx, record)
	if err != nil {
		return nil, err
	}
	return ndjson.Marshal(pending.acknowledged(ack))
}

// Next is every request the queue would hand over now that is not in
// except, oldest kept first. With wait it returns only once there is at
// least one, looking again whenever a request is kept and every Interval,
// or ctx's error when ctx ends first. It writes nothing.
func (q *SessionQueue) Next(ctx context.Context, wait bool, except []int64) ([]SessionEntry, error) {
	tick := time.NewTicker(q.opts.Interval)
	defer tick.Stop()
	for {
		// Taken before reading, so a request kept during the read wakes the
		// wait after it.
		changed := q.changes()
		entries, err := q.Pending(ctx)
		if err != nil {
			return nil, err
		}
		entries = slices.DeleteFunc(entries, func(e SessionEntry) bool {
			return e.Line == nil || slices.Contains(except, e.EventID)
		})
		if len(entries) > 0 || !wait {
			return entries, nil
		}
		q.waiting.Add(1)
		select {
		case <-ctx.Done():
			q.waiting.Add(-1)
			return nil, ctx.Err()
		case <-changed:
		case <-tick.C:
		}
		q.waiting.Add(-1)
	}
}

// SessionCounts is the queue as status shows it: how many requests it
// holds, how many of those it would withhold now, and when the oldest was
// kept. It carries nothing of what any request says.
type SessionCounts struct {
	Pending  int `json:"pending"`
	Withheld int `json:"withheld"`
	// OldestQueuedAt is when the oldest pending request was kept; nil when
	// none is.
	OldestQueuedAt *time.Time `json:"oldest_queued_at,omitempty"`
}

// Counts is the queue's depth and what it withholds, decided as Pending
// decides it, without reading anything a request line needs beyond the
// record itself.
func (q *SessionQueue) Counts(ctx context.Context) (SessionCounts, error) {
	rows, held, err := q.opts.Ledger.sessionRows(ctx, 0)
	if err != nil || len(rows) == 0 {
		return SessionCounts{}, err
	}
	policy := q.policyNow()
	out := SessionCounts{Pending: len(rows), OldestQueuedAt: rows[0].record.SessionQueuedAt}
	for _, row := range rows {
		reason := q.withheld(row, held, policy)
		if reason == "" {
			// A record with no line is withheld as unreadable, as line finds;
			// whether it holds a go changes the line, not whether there is one.
			if _, err := handoffLine(row.record, q.opts.AgentID, false); err != nil {
				reason = WithheldUnreadable
			}
		}
		if reason != "" {
			out.Withheld++
		}
	}
	return out, nil
}

// Entry is one event's line for pending <id>: its request line or why it is
// withheld, while the queue holds it, and otherwise whether it was acked,
// discarded by a person, or is unknown to the queue.
func (q *SessionQueue) Entry(ctx context.Context, id int64) ([]byte, error) {
	entries, err := q.entries(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(entries) == 1 {
		return entries[0].Encode()
	}
	standing, err := q.opts.Ledger.SessionStandingOf(ctx, id)
	if err != nil {
		return nil, err
	}
	if standing == SessionPending {
		// Kept again between the two reads; it is read again next time.
		standing = SessionUnknown
	}
	return ndjson.Marshal(SessionStatusLine{Type: string(standing), EventID: id})
}

// Encode is the entry's line for pending: its request line, or a withheld
// line.
func (e SessionEntry) Encode() ([]byte, error) {
	if e.Line != nil {
		return e.Line, nil
	}
	return ndjson.Marshal(SessionStatusLine{Type: "withheld", EventID: e.EventID, Reason: e.Withheld})
}

// The session queue's socket. Each call is one request and one response,
// both JSON; a waiting next answers when it has something, when the
// connector stops, or not at all when the caller hangs up first.

// Operations a SessionRequest names.
const (
	SessionOpNext    = "next"
	SessionOpPending = "pending"
	// SessionOpCounts answers with SessionCounts and no lines: what status
	// and the console show.
	SessionOpCounts = "counts"
)

// SessionRequest is one call on the session queue's socket.
type SessionRequest struct {
	Op      string  `json:"op"`
	Wait    bool    `json:"wait,omitempty"`
	Except  []int64 `json:"except,omitempty"`
	EventID int64   `json:"event_id,omitempty"`
}

// SessionResponse answers a SessionRequest.
type SessionResponse struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	// Stopped says the connector stopped before it had an answer.
	Stopped bool `json:"stopped,omitempty"`
	// Lines are the lines to print, each exactly as encoded, without its
	// newline. A string keeps each byte for byte through this response.
	Lines []string `json:"lines,omitempty"`
	// Counts answers SessionOpCounts.
	Counts *SessionCounts `json:"counts,omitempty"`
}

// sessionRequestTimeout bounds how long a caller has to send its request,
// and sessionResponseTimeout how long one may take to read the answer.
const (
	sessionRequestTimeout  = 30 * time.Second
	sessionResponseTimeout = 10 * time.Second
	maxSessionRequest      = 1 << 20
)

// ServeSessionQueue answers calls on listener until ctx ends, and returns
// once every call it took has been answered or abandoned. A call waiting
// when ctx ends is answered Stopped.
func ServeSessionQueue(ctx context.Context, listener net.Listener, q *SessionQueue) error {
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	var calls sync.WaitGroup
	defer calls.Wait()
	for {
		conn, err := listener.Accept()
		switch {
		case err != nil && (errors.Is(err, net.ErrClosed) || ctx.Err() != nil):
			return nil
		case err != nil:
			// Out of descriptors, say: the socket is still bound, and giving
			// up on it would leave every later call hanging.
			q.opts.Logger.Warn("connector: a call on the session queue could not be accepted; trying again", "error", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(200 * time.Millisecond):
			}
			continue
		}
		calls.Go(func() { q.answer(ctx, conn) })
	}
}

// answer takes one call. Its context is its own: it ends when the caller
// hangs up, which ends a wait nobody is there for, and when the connector
// stops.
func (q *SessionQueue) answer(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var req SessionRequest
	_ = conn.SetReadDeadline(time.Now().Add(sessionRequestTimeout))
	// The connector stopping cuts short a request still being read, so a
	// caller that sent half of one does not hold the stop up until the
	// timeout. A request read whole is answered: a wait is told it stopped.
	interrupt := context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Now()) })
	dec := json.NewDecoder(io.LimitReader(conn, maxSessionRequest))
	err := dec.Decode(&req)
	interrupted := !interrupt()
	switch {
	case err != nil && ctx.Err() != nil:
		q.reply(conn, SessionResponse{Stopped: true, Error: "the connector stopped"})
		return
	case err != nil:
		q.reply(conn, SessionResponse{Error: "the request could not be read: " + err.Error()})
		return
	}
	if !interrupted {
		// Interrupted, the deadline stays past: the read below ends at once,
		// and with it the call, which the stop ends anyway.
		_ = conn.SetReadDeadline(time.Time{})
	}
	// A caller sends nothing after its request, so a read that ends is the
	// caller gone. Whatever it does send is ignored.
	go func() {
		defer cancel()
		_, _ = io.Copy(io.Discard, io.MultiReader(dec.Buffered(), conn))
	}()
	resp := q.handle(callCtx, req)
	switch {
	case ctx.Err() != nil && !resp.OK:
		resp = SessionResponse{Stopped: true, Error: "the connector stopped"}
	case callCtx.Err() != nil && !resp.OK:
		// Nobody is left to answer.
		return
	}
	q.reply(conn, resp)
}

func (q *SessionQueue) reply(conn net.Conn, resp SessionResponse) {
	_ = conn.SetWriteDeadline(time.Now().Add(sessionResponseTimeout))
	if err := json.NewEncoder(conn).Encode(resp); err != nil {
		// The caller hung up, or stopped reading. Nothing was taken from the
		// queue, so it asks again.
		q.opts.Logger.Info("connector: a session queue answer could not be sent", "error", err)
	}
}

func (q *SessionQueue) handle(ctx context.Context, req SessionRequest) SessionResponse {
	fail := func(err error) SessionResponse { return SessionResponse{Error: err.Error()} }
	var lines [][]byte
	switch req.Op {
	case SessionOpNext:
		entries, err := q.Next(ctx, req.Wait, req.Except)
		if err != nil {
			return fail(err)
		}
		for _, e := range entries {
			lines = append(lines, e.Line)
		}
	case SessionOpPending:
		if req.EventID != 0 {
			line, err := q.Entry(ctx, req.EventID)
			if err != nil {
				return fail(err)
			}
			lines = append(lines, line)
			break
		}
		entries, err := q.Pending(ctx)
		if err != nil {
			return fail(err)
		}
		for _, e := range entries {
			line, err := e.Encode()
			if err != nil {
				return fail(err)
			}
			lines = append(lines, line)
		}
	case SessionOpCounts:
		counts, err := q.Counts(ctx)
		if err != nil {
			return fail(err)
		}
		return SessionResponse{OK: true, Counts: &counts}
	default:
		return fail(fmt.Errorf("unknown operation %q", req.Op))
	}
	resp := SessionResponse{OK: true}
	for _, line := range lines {
		resp.Lines = append(resp.Lines, string(line))
	}
	return resp
}

// CallSessionQueue makes one call over conn, which it closes when ctx ends.
// A connection that closes before the answer is the connector stopping:
// Stopped, with no error.
func CallSessionQueue(ctx context.Context, conn net.Conn, req SessionRequest) (SessionResponse, error) {
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		if ctx.Err() != nil {
			return SessionResponse{}, ctx.Err()
		}
		return SessionResponse{Stopped: true}, nil
	}
	var resp SessionResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		if ctx.Err() != nil {
			return SessionResponse{}, ctx.Err()
		}
		return SessionResponse{Stopped: true}, nil
	}
	if !resp.OK && !resp.Stopped {
		return resp, errors.New(resp.Error)
	}
	return resp, nil
}
