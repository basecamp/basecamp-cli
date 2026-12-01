package connector

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The ledger half of the session queue. A connector started with
// --session-queue keeps each trusted request as session_pending where a
// plain one prints it and closes it, and the ledger is the queue: a session
// reads the requests from it (SessionQueue, through the running connector)
// and acks each once it has taken it on, which closes it the way printing
// it would have.
//
// policy_fingerprint is the admission.Policy.Fingerprint a verdict was made
// under: where policy_people (its performer, its requester and the author it
// trusted, a JSON list of ids) stood, for its bucket and trigger, written
// with every verdict that has a trigger. A request is
// handed to a session only while that is unchanged: whoever was taken out
// of the Ping or off the allowlist since is not answered, while adding
// someone, serving another project or changing a cap changes nothing.
//
// session_queued_at is when the request was kept, the queue's order (oldest
// first, then by id). It stays once the request is acked, so an ack is told
// apart from a request printed to stdout, which closes the same way.
const migrationSessionQueue = `
ALTER TABLE events ADD COLUMN policy_fingerprint TEXT NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN policy_people      TEXT NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN session_queued_at  TEXT;
CREATE INDEX events_session_queue ON events (state, session_queued_at, id);
`

// enqueueSession keeps an admitted or queued record for a session, if it
// is still at revision: a hold that moved it since, or anything else that
// wrote it, wins, and nothing is kept.
func (l *Ledger) enqueueSession(ctx context.Context, id, revision int64) (bool, error) {
	return l.move(ctx, l.db, transition{
		id: id, state: StateSessionPending, from: []RecordState{StateAdmitted, StateQueued}, revision: &revision,
		set: []assignment{{column: "session_queued_at", value: l.timestamp()}},
	})
}

// ErrNotSessionPending is an ack for an event the session queue does not
// hold: one never kept for a session, or one a person discarded.
var ErrNotSessionPending = errors.New("the session queue does not hold this event")

// SessionAckResult is what an ack did.
type SessionAckResult struct {
	EventID int64 `json:"event_id"`
	// Already says the event was acked before.
	Already bool `json:"already_acked"`
}

// AckSession closes a request the session queue holds as
// discarded(handed_off), as printing it would have, its snapshot with it.
// An event already acked is acked again without a change; any other is
// ErrNotSessionPending, or ErrNoSuchRecord. It writes only the record: it
// boosts nothing and takes no go, both of which were settled before the
// request was kept.
func (l *Ledger) AckSession(ctx context.Context, id int64) (SessionAckResult, error) {
	var out SessionAckResult
	err := retryBusy(func() error {
		var err error
		out, err = l.ackSession(ctx, id)
		return err
	})
	return out, err
}

func (l *Ledger) ackSession(ctx context.Context, id int64) (SessionAckResult, error) {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return SessionAckResult{}, fmt.Errorf("connector: begin ack: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	standing, err := sessionStandingOf(ctx, tx, id)
	if err != nil {
		return SessionAckResult{}, err
	}
	out := SessionAckResult{EventID: id}
	switch standing.Standing {
	case SessionAcked:
		out.Already = true
		return out, nil
	case SessionPending:
	case SessionUnknown:
		if !standing.found {
			return SessionAckResult{}, fmt.Errorf("connector: ack of event %d: %w", id, ErrNoSuchRecord)
		}
		return SessionAckResult{}, fmt.Errorf("connector: ack of event %d: it is %s: %w", id, standing.describe(), ErrNotSessionPending)
	default:
		return SessionAckResult{}, fmt.Errorf("connector: ack of event %d: it is %s: %w", id, standing.describe(), ErrNotSessionPending)
	}
	moved, err := l.move(ctx, tx, transition{id: id, state: StateDiscarded, reason: ReasonHandedOff, from: []RecordState{StateSessionPending}})
	if err != nil {
		return SessionAckResult{}, err
	}
	if !moved {
		return SessionAckResult{}, fmt.Errorf("connector: ack of event %d: %w", id, ErrNotATransition)
	}
	if err := tx.Commit(); err != nil {
		return SessionAckResult{}, fmt.Errorf("connector: commit ack of %d: %w", id, err)
	}
	return out, nil
}

// SessionStanding is where one event stands with the session queue.
type SessionStanding string

const (
	// SessionPending is held for a session, eligible or withheld.
	SessionPending SessionStanding = "pending"
	// SessionAcked was kept for a session and acked.
	SessionAcked SessionStanding = "acked"
	// SessionDiscarded was kept for a session and discarded by a person
	// before any session acked it.
	SessionDiscarded SessionStanding = "discarded"
	// SessionUnknown was never kept for a session, or is not in the ledger.
	SessionUnknown SessionStanding = "unknown"
)

// sessionStanding is one event's standing, and what the ledger holds of it.
type sessionStanding struct {
	Standing SessionStanding
	found    bool
	state    RecordState
	reason   string
}

func (s sessionStanding) describe() string {
	if s.reason != "" {
		return fmt.Sprintf("%s (%s)", s.state, s.reason)
	}
	return string(s.state)
}

// SessionStandingOf is where event id stands with the session queue.
func (l *Ledger) SessionStandingOf(ctx context.Context, id int64) (SessionStanding, error) {
	s, err := sessionStandingOf(ctx, l.db, id)
	return s.Standing, err
}

func sessionStandingOf(ctx context.Context, q rowQuerier, id int64) (sessionStanding, error) {
	var (
		state, reason string
		queued        sql.NullString
	)
	err := q.QueryRowContext(ctx, `SELECT state, reason, session_queued_at FROM events WHERE id = ?`, id).Scan(&state, &reason, &queued)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return sessionStanding{Standing: SessionUnknown}, nil
	case err != nil:
		return sessionStanding{}, fmt.Errorf("connector: read event %d for the session queue: %w", id, err)
	}
	s := sessionStanding{Standing: SessionUnknown, found: true, state: RecordState(state), reason: reason}
	switch {
	case s.state == StateSessionPending:
		s.Standing = SessionPending
	case !queued.Valid:
	case s.state == StateDiscarded && reason == ReasonHandedOff:
		s.Standing = SessionAcked
	case s.state == StateDiscarded:
		s.Standing = SessionDiscarded
	}
	return s, nil
}

// sessionRow is a session_pending record with what the queue's
// eligibility reads beside it.
type sessionRow struct {
	record Record
	// review is a hold's tag, and authorized a person's authorization since.
	review, authorized bool
}

// sessionRows reads every record the session queue holds, oldest kept
// first, or only event id when id is not zero, and whether the hold marker
// stands. The ids and the marker are one read; each record is read after,
// and one that has left the queue in between is left out.
func (l *Ledger) sessionRows(ctx context.Context, id int64) ([]sessionRow, bool, error) {
	type tag struct {
		id                 int64
		review, authorized bool
	}
	var (
		tags []tag
		held bool
	)
	err := func() error {
		tx, err := l.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		query := `SELECT id, review, authorized_at IS NOT NULL FROM events WHERE state = ?`
		args := []any{string(StateSessionPending)}
		if id != 0 {
			query += ` AND id = ?`
			args = append(args, id)
		}
		rows, err := tx.QueryContext(ctx, query+` ORDER BY session_queued_at, id`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var t tag
			if err := rows.Scan(&t.id, &t.review, &t.authorized); err != nil {
				_ = rows.Close()
				return err
			}
			tags = append(tags, t)
		}
		// An iteration that failed part-way ends as one that finished:
		// a queue read short would be answered as the whole of it.
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if held, err = isHeld(ctx, tx); err != nil {
			return err
		}
		return tx.Commit()
	}()
	if err != nil {
		return nil, false, fmt.Errorf("connector: read the session queue: %w", err)
	}
	out := make([]sessionRow, 0, len(tags))
	for _, t := range tags {
		record, ok, err := l.Get(ctx, t.id)
		if err != nil {
			return nil, false, err
		}
		if ok && record.State == StateSessionPending {
			out = append(out, sessionRow{record: record, review: t.review, authorized: t.authorized})
		}
	}
	return out, held, nil
}

// SessionQueueStatus is the session queue as status shows it: counts and
// times, no content.
type SessionQueueStatus struct {
	// On says the profile's running connector answers as a session queue,
	// and Unknown that whether one does cannot be told: something is at the
	// queue's socket and did not answer, in time or at all (ProbeError says
	// how). The ledger read leaves them, and Withheld, for the caller: only
	// the running connector can say which of its requests it would hand
	// over.
	On         bool   `json:"on"`
	Unknown    bool   `json:"unknown,omitempty"`
	ProbeError string `json:"probe_error,omitempty"`
	// Pending counts the requests kept for a session and not acked.
	Pending int `json:"pending"`
	// Withheld counts the pending ones the running connector would not hand
	// over now; nil when no connector answered.
	Withheld *int `json:"withheld,omitempty"`
	// OldestQueuedAt is when the oldest pending one was kept, and
	// OldestAgeSeconds how long ago that was when status was read.
	OldestQueuedAt   *time.Time `json:"oldest_queued_at,omitempty"`
	OldestAgeSeconds int64      `json:"oldest_age_seconds,omitempty"`
}

// statusSessionQueue reads the session queue's depth off its index. A
// ledger with nothing pending leaves Status.SessionQueue nil, so a profile
// that never ran the queue reads as it always has.
func (l *Ledger) statusSessionQueue(ctx context.Context, tx *sql.Tx, s *Status) error {
	var (
		pending int
		oldest  sql.NullString
	)
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), MIN(session_queued_at) FROM events WHERE state = ?`, string(StateSessionPending)).
		Scan(&pending, &oldest); err != nil {
		return fmt.Errorf("connector: status session queue: %w", err)
	}
	if pending == 0 {
		return nil
	}
	q := &SessionQueueStatus{Pending: pending}
	if oldest.Valid {
		at, err := parseStamp(oldest.String)
		if err != nil {
			return err
		}
		q.SetOldest(&at, l.now())
	}
	s.SessionQueue = q
	return nil
}

// SessionWaiting is how many requests the ledger keeps for a session and
// has not seen acked, and when the oldest was kept: what a start without
// --session-queue, which never hands them over, says it found.
func (l *Ledger) SessionWaiting(ctx context.Context) (int, *time.Time, error) {
	var (
		pending int
		oldest  sql.NullString
	)
	if err := l.db.QueryRowContext(ctx, `SELECT COUNT(*), MIN(session_queued_at) FROM events WHERE state = ?`, string(StateSessionPending)).
		Scan(&pending, &oldest); err != nil {
		return 0, nil, fmt.Errorf("connector: count the session queue: %w", err)
	}
	if !oldest.Valid {
		return pending, nil, nil
	}
	at, err := parseStamp(oldest.String)
	if err != nil {
		return 0, nil, err
	}
	return pending, &at, nil
}

// SetOldest says when the oldest pending request was kept, and how long
// before now that was.
func (q *SessionQueueStatus) SetOldest(at *time.Time, now time.Time) {
	q.OldestQueuedAt, q.OldestAgeSeconds = at, 0
	if at != nil {
		q.OldestAgeSeconds = int64(max(now.Sub(*at), 0) / time.Second)
	}
}
