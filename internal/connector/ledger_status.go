package connector

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/basecamp/basecamp-cli/internal/connector/driver"
)

// OpenLedgerReadOnly opens an existing ledger for reading only: no migration,
// no write to the database, no lock. status uses it beside a running connector
// (invariant 8). SQLite may create the WAL sidecars of a cleanly closed ledger
// to read it; they sit in the ledger's private directory.
//
// The file must already exist, and it is refused unless it is private, as
// OpenLedger refuses it. A ledger an older binary wrote, which the running
// connector has not yet migrated, is refused: its columns are not the ones
// this build reads.
func OpenLedgerReadOnly(ctx context.Context, path string) (*Ledger, error) {
	if path == "" {
		return nil, errors.New("connector: ledger path is required")
	}
	if isInMemory(path) || strings.ContainsAny(path, "?#%") {
		return nil, fmt.Errorf("connector: ledger path %q cannot be opened as a file", path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("connector: ledger path %q: %w", path, err)
	}
	// Vetted as the writer's open vets it, through the same per-file entry and
	// without creating the file: a ledger that vanishes under a reader (a
	// promote renaming it) is not recreated empty. The entry matters even for
	// a reader — the privacy check opens a descriptor and closes it, and that
	// close drops every lock this process holds on the file, including the
	// ones a Ledger open beside it is holding. Going through claimLedger runs
	// the descriptor check once per file per process and verifies every later
	// open with Stat instead.
	file := claimLedger(abs)
	if file.key != abs {
		releaseLedger(file)
		return nil, fmt.Errorf("connector: %s and %s are one file: %w", abs, file.key, ErrLedgerUnderAnotherName)
	}
	if err := checkLedgerFile(file, path, abs, false); err != nil {
		releaseLedger(file)
		return nil, err
	}
	dsn := "file:" + path + "?mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		releaseLedger(file)
		return nil, fmt.Errorf("connector: open ledger: %w", err)
	}
	db.SetMaxOpenConns(1)
	l := &Ledger{db: db, file: file, now: time.Now}
	version, err := l.SchemaVersion(ctx)
	if err != nil {
		_ = l.Close()
		return nil, fmt.Errorf("connector: read the ledger's schema: %w", err)
	}
	switch {
	case version < len(migrations):
		_ = l.Close()
		return nil, fmt.Errorf("connector: the ledger is at schema %d and this build reads %d: %w", version, len(migrations), ErrLedgerOutOfDate)
	case version > len(migrations):
		// A newer build wrote it: its columns are not this build's to read,
		// and no decision of this build's may be written into it.
		_ = l.Close()
		return nil, fmt.Errorf("connector: ledger at schema %d, this basecamp writes %d: %w", version, len(migrations), ErrLedgerSchema)
	}
	return l, nil
}

// ErrLedgerOutOfDate is a ledger an older binary wrote, which this build has
// not migrated. Starting the connector migrates it.
var ErrLedgerOutOfDate = errors.New("the ledger is older than this build; start the connector once to bring it up to date")

// StatusLimit is how many dispatches status lists.
const StatusLimit = 20

// Status is what `basecamp connect status` shows. Every field is ids, states,
// counts and timestamps: no content, no feed position, no token or token hash
// (invariant 8).
type Status struct {
	SchemaVersion int `json:"schema_version"`
	// Connection is the last run's own record, if one ran on this build.
	Connection *ConnectionStatus `json:"connection,omitempty"`
	// Hold is the standing hold marker.
	Hold       *HoldStatus `json:"hold,omitempty"`
	Generation int64       `json:"generation"`

	Positions   []PositionStatus `json:"positions"`
	Gaps        []GapStatus      `json:"gaps"`
	Losses      []LossStatus     `json:"open_losses"`
	Unrecovered int              `json:"unrecovered_ids"`

	// Queues counts records by state; Blocked counts blocked records by reason.
	Queues  map[string]int `json:"queues"`
	Blocked map[string]int `json:"blocked"`
	// Review counts records tagged for review that have not reached a
	// person yet, and Authorized those a person authorized that have not run.
	Review            int `json:"review_tagged"`
	AuthorizedBlocked int `json:"authorized_blocked"`
	RedispatchPending int `json:"redispatch_pending"`

	Tasks         []TaskStatus     `json:"live_tasks"`
	Indeterminate []IntentStatus   `json:"indeterminate_intents"`
	Held          []HeldStatus     `json:"held_records"`
	Dispatches    []DispatchStatus `json:"dispatches"`

	// SessionQueue is the requests kept for a session (--session-queue):
	// nil, and left out, while none is pending and no connector runs the
	// queue.
	SessionQueue *SessionQueueStatus `json:"session_queue,omitempty"`
}

// ConnectionStatus is the run command's own record of its last run: running
// as its parts start, stopped when it exited. It is not the feed
// socket's state, which intake does not report.
type ConnectionStatus struct {
	State     string    `json:"state"`
	PID       int       `json:"pid"`
	ChangedAt time.Time `json:"changed_at"`
	Detail    string    `json:"detail,omitempty"`
}

// HoldStatus is the hold marker.
type HoldStatus struct {
	Generation int64     `json:"generation"`
	Cause      string    `json:"cause"`
	HeldBy     string    `json:"held_by"`
	HeldAt     time.Time `json:"held_at"`
}

// PositionStatus is one feed checkpoint: whether a position is held, never
// the position itself, which resumes the account's feed.
type PositionStatus struct {
	Filters          string    `json:"filters"`
	HasPosition      bool      `json:"has_position"`
	LastPollServedID int64     `json:"last_poll_served_id"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// GapStatus is one recorded 410.
type GapStatus struct {
	ID           int64     `json:"id"`
	DetectedAt   time.Time `json:"detected_at"`
	Class        string    `json:"class"`
	EpochAfterID *int64    `json:"epoch_after_id,omitempty"`
	EntryClass   string    `json:"entry_class,omitempty"`
}

// LossStatus is an overflow still being reconciled.
type LossStatus struct {
	ID         int64     `json:"id"`
	DetectedAt time.Time `json:"detected_at"`
	Dropped    int       `json:"dropped"`
	Missing    int       `json:"missing"`
	DeadlineAt time.Time `json:"deadline_at"`
}

// TaskStatus is a live task and its attempt.
type TaskStatus struct {
	TaskID    int64  `json:"task_id"`
	AttemptID string `json:"attempt_id"`
	State     string `json:"state"`
	Driver    string `json:"driver"`
	PID       int    `json:"pid,omitempty"`
	PGID      int    `json:"pgid,omitempty"`
	// ProcessStartedAt is the start time recorded with the pid: with it, the
	// pid is an identity (driver.OwnsWorker).
	ProcessStartedAt *time.Time `json:"process_started_at,omitempty"`
	// TakerPID, TakerPGID and TakerStartedAt are the process the task token
	// went to, where one took it: a worker's MCP server, which lives in a
	// process group of its own.
	TakerPID       int        `json:"taker_pid,omitempty"`
	TakerPGID      int        `json:"taker_pgid,omitempty"`
	TakerStartedAt *time.Time `json:"taker_started_at,omitempty"`
	// TakerUnaccounted is the case the zero taker cannot express: the token
	// was delivered and the connector could not name the process that took
	// it, or the kernel stopped answering whether it is gone. The attempt is
	// held for it, and a person reading this status is the one who settles
	// it, so it is never shown as nothing having taken the token.
	TakerUnaccounted bool `json:"taker_unaccounted,omitempty"`
	// Worker and Taker are whether each recorded process is still this task's,
	// as the caller established it; the ledger read leaves them empty.
	Worker     string     `json:"worker,omitempty"`
	Taker      string     `json:"taker,omitempty"`
	LaunchedAt time.Time  `json:"launched_at"`
	DeadlineAt *time.Time `json:"deadline_at,omitempty"`
	EventIDs   []int64    `json:"event_ids"`
}

// WorkerIdentity is the attempt's recorded worker, for the one-owner rule.
func (t TaskStatus) WorkerIdentity() driver.Process {
	return statusIdentity(t.PID, t.PGID, t.ProcessStartedAt)
}

// TakerIdentity is the process the task token went to, for the same rule.
// It says nothing about TakerUnaccounted, which is a fact of the ledger and
// not a question for the kernel: a caller asks that first.
func (t TaskStatus) TakerIdentity() driver.Process {
	return statusIdentity(t.TakerPID, t.TakerPGID, t.TakerStartedAt)
}

func statusIdentity(pid, pgid int, started *time.Time) driver.Process {
	if started == nil {
		return driver.Process{PID: pid, PGID: pgid}
	}
	return recordedIdentity(pid, pgid, *started)
}

// IntentStatus is a lifecycle message waiting for a person. The body is not
// shown.
type IntentStatus struct {
	ID          int64      `json:"id"`
	Kind        string     `json:"kind"`
	EventID     int64      `json:"event_id,omitempty"`
	AttemptID   string     `json:"attempt_id,omitempty"`
	BucketID    int64      `json:"bucket_id"`
	MessageKind string     `json:"message_kind"`
	RecordingID int64      `json:"recording_id"`
	SendingAt   *time.Time `json:"sending_at,omitempty"`
	Note        string     `json:"note,omitempty"`
}

// HeldStatus is a held record.
type HeldStatus struct {
	EventID      int64     `json:"event_id"`
	EventType    string    `json:"event_type"`
	Trigger      string    `json:"trigger,omitempty"`
	BucketID     int64     `json:"bucket_id"`
	RecordingURL string    `json:"recording_url,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	Generation   int64     `json:"generation"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// DispatchStatus is one attempt and the outcomes of the events on its task.
type DispatchStatus struct {
	TaskID     int64             `json:"task_id"`
	AttemptID  string            `json:"attempt_id"`
	State      string            `json:"state"`
	StopReason string            `json:"stop_reason,omitempty"`
	LaunchedAt time.Time         `json:"launched_at"`
	EndedAt    *time.Time        `json:"ended_at,omitempty"`
	Events     []DispatchedEvent `json:"events"`
}

// DispatchedEvent is one event's delivery and outcome on a task.
type DispatchedEvent struct {
	EventID  int64  `json:"event_id"`
	Delivery string `json:"delivery"`
	Outcome  string `json:"outcome,omitempty"`
	ReplyID  *int64 `json:"reply_id,omitempty"`
	// Withdrawn is an exposure taken back after a start that ran nothing.
	Withdrawn bool `json:"withdrawn,omitempty"`
}

// Status reads everything the ledger's own status shows in one read
// transaction, so the numbers agree with each other.
func (l *Ledger) Status(ctx context.Context) (Status, error) {
	return l.status(ctx)
}

func (l *Ledger) status(ctx context.Context) (Status, error) {
	tx, err := l.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Status{}, fmt.Errorf("connector: begin status: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	s := Status{Queues: map[string]int{}, Blocked: map[string]int{}}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&s.SchemaVersion); err != nil {
		return Status{}, fmt.Errorf("connector: status schema: %w", err)
	}
	if err := statusConnection(ctx, tx, &s); err != nil {
		return Status{}, err
	}
	if err := statusHold(ctx, tx, &s); err != nil {
		return Status{}, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM generations`).Scan(&s.Generation); err != nil {
		return Status{}, fmt.Errorf("connector: status generation: %w", err)
	}
	for _, step := range []func(context.Context, *sql.Tx, *Status) error{
		statusPositions, statusGaps, statusQueues, statusTasks, statusIntents, statusHeld, statusDispatches, l.statusSessionQueue,
	} {
		if err := step(ctx, tx, &s); err != nil {
			return Status{}, err
		}
	}
	return s, nil
}

// Glance is the part of Status that someone watching a connector reads
// again and again: its own record of itself, its hold, and the records
// waiting for a person, and the session queue's depth. Each is a read of a
// row, of the held records alone or off an index. Status's counts and diagnostics read the whole of the ledger's
// history, which only grows, and are for when a person asks.
func (l *Ledger) Glance(ctx context.Context) (Status, error) {
	tx, err := l.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Status{}, fmt.Errorf("connector: begin glance: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var s Status
	for _, step := range []func(context.Context, *sql.Tx, *Status) error{statusConnection, statusHold, statusHeld, l.statusSessionQueue} {
		if err := step(ctx, tx, &s); err != nil {
			return Status{}, err
		}
	}
	return s, nil
}

func statusHold(ctx context.Context, tx *sql.Tx, s *Status) error {
	hold, ok, err := readHold(ctx, tx)
	if err != nil {
		return err
	}
	if ok {
		s.Hold = &HoldStatus{Generation: hold.Generation, Cause: string(hold.Cause), HeldBy: hold.HeldBy, HeldAt: hold.HeldAt}
	}
	return nil
}

func statusConnection(ctx context.Context, tx *sql.Tx, s *Status) error {
	var (
		c       ConnectionStatus
		changed string
	)
	err := tx.QueryRowContext(ctx, `SELECT state, pid, changed_at, detail FROM connection WHERE id = 1`).Scan(&c.State, &c.PID, &changed, &c.Detail)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("connector: status connection: %w", err)
	}
	if c.ChangedAt, err = parseStamp(changed); err != nil {
		return err
	}
	s.Connection = &c
	return nil
}

func statusPositions(ctx context.Context, tx *sql.Tx, s *Status) error {
	rows, err := tx.QueryContext(ctx, `SELECT flat_key, position <> '', last_poll_served_id, updated_at FROM checkpoints ORDER BY updated_at DESC`)
	if err != nil {
		return fmt.Errorf("connector: status positions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	s.Positions = []PositionStatus{}
	for rows.Next() {
		var (
			p       PositionStatus
			updated string
		)
		if err := rows.Scan(&p.Filters, &p.HasPosition, &p.LastPollServedID, &updated); err != nil {
			return err
		}
		if p.UpdatedAt, err = parseStamp(updated); err != nil {
			return err
		}
		s.Positions = append(s.Positions, p)
	}
	return rows.Err()
}

func statusGaps(ctx context.Context, tx *sql.Tx, s *Status) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, detected_at, class, epoch_after_id, entry_class FROM gaps ORDER BY id`)
	if err != nil {
		return fmt.Errorf("connector: status gaps: %w", err)
	}
	s.Gaps = []GapStatus{}
	for rows.Next() {
		var (
			g        GapStatus
			detected string
			epoch    sql.NullInt64
		)
		if err := rows.Scan(&g.ID, &detected, &g.Class, &epoch, &g.EntryClass); err != nil {
			_ = rows.Close()
			return err
		}
		if g.DetectedAt, err = parseStamp(detected); err != nil {
			_ = rows.Close()
			return err
		}
		if epoch.Valid {
			id := epoch.Int64
			g.EpochAfterID = &id
		}
		s.Gaps = append(s.Gaps, g)
	}
	if err := rows.Close(); err != nil {
		return err
	}

	rows, err = tx.QueryContext(ctx, `
SELECT l.id, l.detected_at, l.dropped_count, l.deadline_at,
       (SELECT COUNT(*) FROM loss_ids i WHERE i.loss_id = l.id AND i.state = 'missing')
FROM losses l WHERE l.resolved_at IS NULL ORDER BY l.id`)
	if err != nil {
		return fmt.Errorf("connector: status losses: %w", err)
	}
	s.Losses = []LossStatus{}
	for rows.Next() {
		var (
			loss               LossStatus
			detected, deadline string
		)
		if err := rows.Scan(&loss.ID, &detected, &loss.Dropped, &deadline, &loss.Missing); err != nil {
			_ = rows.Close()
			return err
		}
		if loss.DetectedAt, err = parseStamp(detected); err != nil {
			_ = rows.Close()
			return err
		}
		if loss.DeadlineAt, err = parseStamp(deadline); err != nil {
			_ = rows.Close()
			return err
		}
		s.Losses = append(s.Losses, loss)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	return tx.QueryRowContext(ctx, `SELECT COUNT(DISTINCT event_id) FROM loss_ids WHERE state = 'unrecovered'`).Scan(&s.Unrecovered)
}

func statusQueues(ctx context.Context, tx *sql.Tx, s *Status) error {
	rows, err := tx.QueryContext(ctx, `SELECT state, reason, COUNT(*) FROM events WHERE state <> 'discarded' AND state <> 'completed' GROUP BY state, reason`)
	if err != nil {
		return fmt.Errorf("connector: status queues: %w", err)
	}
	for rows.Next() {
		var (
			state, reason string
			n             int
		)
		if err := rows.Scan(&state, &reason, &n); err != nil {
			_ = rows.Close()
			return err
		}
		s.Queues[state] += n
		if state == string(StateBlocked) {
			s.Blocked[reason] += n
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	return tx.QueryRowContext(ctx, `
SELECT
  (SELECT COUNT(*) FROM events WHERE review = 1 AND state IN ('seen', 'blocked', 'dispatched', 'session_pending')
     AND NOT (authorized_at IS NOT NULL AND (state <> 'blocked' OR authorized_at >= blocked_at))),
  (SELECT COUNT(*) FROM events WHERE state = 'blocked' AND authorized_at >= blocked_at),
  (SELECT COUNT(*) FROM events WHERE redispatch_decision IS NOT NULL)`).Scan(&s.Review, &s.AuthorizedBlocked, &s.RedispatchPending)
}

func statusTasks(ctx context.Context, tx *sql.Tx, s *Status) error {
	rows, err := tx.QueryContext(ctx, `
SELECT t.id, a.id, a.state, a.driver, COALESCE(a.pid, 0), COALESCE(a.pgid, 0), a.process_started,
       COALESCE(a.taker_pid, 0), COALESCE(a.taker_pgid, 0), a.taker_started, a.taker_unaccounted, a.launched_at, t.deadline_at
FROM attempts a JOIN tasks t ON t.id = a.task_id
WHERE a.state <> 'ended' ORDER BY a.launched_at, a.id`)
	if err != nil {
		return fmt.Errorf("connector: status tasks: %w", err)
	}
	s.Tasks = []TaskStatus{}
	for rows.Next() {
		var (
			t        TaskStatus
			launched string
			deadline sql.NullString
			started  sql.NullString
			taken    sql.NullString
		)
		if err := rows.Scan(&t.TaskID, &t.AttemptID, &t.State, &t.Driver, &t.PID, &t.PGID, &started,
			&t.TakerPID, &t.TakerPGID, &taken, &t.TakerUnaccounted, &launched, &deadline); err != nil {
			_ = rows.Close()
			return err
		}
		for _, stamped := range []struct {
			raw sql.NullString
			to  **time.Time
		}{{started, &t.ProcessStartedAt}, {taken, &t.TakerStartedAt}} {
			if !stamped.raw.Valid {
				continue
			}
			at, err := parseStamp(stamped.raw.String)
			if err != nil {
				_ = rows.Close()
				return err
			}
			*stamped.to = &at
		}
		if t.LaunchedAt, err = parseStamp(launched); err != nil {
			_ = rows.Close()
			return err
		}
		if deadline.Valid {
			at, err := parseStamp(deadline.String)
			if err != nil {
				_ = rows.Close()
				return err
			}
			t.DeadlineAt = &at
		}
		s.Tasks = append(s.Tasks, t)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for i := range s.Tasks {
		ids, err := taskEventIDs(ctx, tx, s.Tasks[i].TaskID)
		if err != nil {
			return err
		}
		s.Tasks[i].EventIDs = ids
	}
	return nil
}

func taskEventIDs(ctx context.Context, tx *sql.Tx, taskID int64) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT event_id FROM task_events WHERE task_id = ? AND withdrawn_at IS NULL ORDER BY event_id`, taskID)
	if err != nil {
		return nil, fmt.Errorf("connector: status task %d: %w", taskID, err)
	}
	defer func() { _ = rows.Close() }()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func statusIntents(ctx context.Context, tx *sql.Tx, s *Status) error {
	rows, err := tx.QueryContext(ctx, selectIntents+` WHERE state = 'indeterminate' ORDER BY id`)
	if err != nil {
		return fmt.Errorf("connector: status intents: %w", err)
	}
	intents, err := scanIntents(rows)
	if err != nil {
		return err
	}
	s.Indeterminate = make([]IntentStatus, 0, len(intents))
	for _, in := range intents {
		s.Indeterminate = append(s.Indeterminate, IntentStatus{
			ID: in.ID, Kind: string(in.Kind), EventID: in.EventID, AttemptID: in.AttemptID,
			BucketID: in.Destination.BucketID, MessageKind: string(in.Destination.Kind), RecordingID: in.Destination.RecordingID,
			SendingAt: in.SendingAt, Note: in.Note,
		})
	}
	return nil
}

func statusHeld(ctx context.Context, tx *sql.Tx, s *Status) error {
	rows, err := tx.QueryContext(ctx, `
SELECT id, event_type, trigger_name, bucket_id, recording_url, reason, generation, updated_at
FROM events WHERE state = 'held' ORDER BY id`)
	if err != nil {
		return fmt.Errorf("connector: status held records: %w", err)
	}
	defer func() { _ = rows.Close() }()
	s.Held = []HeldStatus{}
	for rows.Next() {
		var (
			h       HeldStatus
			updated string
		)
		if err := rows.Scan(&h.EventID, &h.EventType, &h.Trigger, &h.BucketID, &h.RecordingURL, &h.Reason, &h.Generation, &updated); err != nil {
			return err
		}
		if h.UpdatedAt, err = parseStamp(updated); err != nil {
			return err
		}
		s.Held = append(s.Held, h)
	}
	return rows.Err()
}

func statusDispatches(ctx context.Context, tx *sql.Tx, s *Status) error {
	rows, err := tx.QueryContext(ctx, `
SELECT task_id, id, state, stop_reason, launched_at, ended_at FROM attempts
ORDER BY launched_at DESC, id DESC LIMIT ?`, StatusLimit)
	if err != nil {
		return fmt.Errorf("connector: status dispatches: %w", err)
	}
	s.Dispatches = []DispatchStatus{}
	for rows.Next() {
		var (
			d        DispatchStatus
			launched string
			ended    sql.NullString
		)
		if err := rows.Scan(&d.TaskID, &d.AttemptID, &d.State, &d.StopReason, &launched, &ended); err != nil {
			_ = rows.Close()
			return err
		}
		if d.LaunchedAt, err = parseStamp(launched); err != nil {
			_ = rows.Close()
			return err
		}
		if ended.Valid {
			at, err := parseStamp(ended.String)
			if err != nil {
				_ = rows.Close()
				return err
			}
			d.EndedAt = &at
		}
		s.Dispatches = append(s.Dispatches, d)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for i := range s.Dispatches {
		events, err := dispatchedEvents(ctx, tx, s.Dispatches[i].TaskID)
		if err != nil {
			return err
		}
		s.Dispatches[i].Events = events
	}
	return nil
}

func dispatchedEvents(ctx context.Context, tx *sql.Tx, taskID int64) ([]DispatchedEvent, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT event_id, delivery, outcome, COALESCE(reply_id, adopted_reply_id), withdrawn_at IS NOT NULL
FROM task_events WHERE task_id = ? ORDER BY event_id`, taskID)
	if err != nil {
		return nil, fmt.Errorf("connector: status task %d events: %w", taskID, err)
	}
	defer func() { _ = rows.Close() }()
	out := []DispatchedEvent{}
	for rows.Next() {
		var (
			e     DispatchedEvent
			reply sql.NullInt64
		)
		if err := rows.Scan(&e.EventID, &e.Delivery, &e.Outcome, &reply, &e.Withdrawn); err != nil {
			return nil, err
		}
		if reply.Valid {
			id := reply.Int64
			e.ReplyID = &id
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// UnfinishedFromOthers counts the records not yet finished that someone other
// than operatorID asked for: admitted, queued, held, dispatched or kept for a
// session, or blocked
// after its worker failed to start, by the person admission trusted at the
// gate (the performer, else the creator). A record only seen, or blocked on
// any other reason, is judged again under the trust the connector runs with
// now, so it isn't counted: one stuck request from someone else would
// otherwise keep dangerous mode off for good.
func (l *Ledger) UnfinishedFromOthers(ctx context.Context, operatorID int64) (int, error) {
	var n int
	err := l.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM events
WHERE (state IN (?, ?, ?, ?, ?) OR (state = ? AND reason = ?))
  AND COALESCE(performed_by_id, creator_id) <> ?`,
		string(StateAdmitted), string(StateQueued), string(StateHeld), string(StateDispatched), string(StateSessionPending),
		string(StateBlocked), ReasonSpawnFailed, operatorID).Scan(&n)
	return n, err
}

// RequestStatus is one request the connector let in and what became of it:
// ids, states and timestamps, as the rest of status is. The recording's URL
// is shown so a person can open what was asked.
type RequestStatus struct {
	EventID      int64     `json:"event_id"`
	EventType    string    `json:"event_type"`
	Trigger      string    `json:"trigger,omitempty"`
	BucketID     int64     `json:"bucket_id"`
	RecordingURL string    `json:"recording_url,omitempty"`
	State        string    `json:"state"`
	Reason       string    `json:"reason,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// recentRequestsReach is how many of the latest discarded records
// RecentRequests looks through for the requests among them.
const recentRequestsReach = 10000

// RecentRequests lists the latest requests that passed admission, newest
// first: those handed to a session, those waiting (for a session too), held or blocked, those a
// start found too old to run and those a person closed without running.
// What admission turned away is not a request and is not listed.
//
// It is read by someone watching, again and again, so what it costs must
// not grow with the ledger's history. Nearly every record of a busy account
// is discarded, and nearly all of those were never requests: each state's
// latest records are read off the index, newest first, and for the
// discarded ones the search for requests stops recentRequestsReach records
// back. A request discarded longer ago than that is not listed.
func (l *Ledger) RecentRequests(ctx context.Context, limit int) ([]RequestStatus, error) {
	return l.recentRequests(ctx, limit, recentRequestsReach)
}

func (l *Ledger) recentRequests(ctx context.Context, limit, reach int) ([]RequestStatus, error) {
	const columns = `id, event_type, trigger_name, bucket_id, recording_url, state, reason, updated_at`
	states := []RecordState{StateAdmitted, StateQueued, StateDispatched, StateHeld, StateBlocked, StateCompleted, StateSessionPending}
	var query strings.Builder
	args := make([]any, 0, 2*len(states)+8)
	query.WriteString(`SELECT ` + columns + ` FROM (`)
	for _, state := range states {
		query.WriteString(`
SELECT * FROM (SELECT ` + columns + ` FROM events WHERE state = ? ORDER BY id DESC LIMIT ?) UNION ALL`)
		args = append(args, string(state), limit)
	}
	query.WriteString(`
SELECT * FROM (SELECT ` + columns + ` FROM (SELECT ` + columns + ` FROM events WHERE state = ? ORDER BY id DESC LIMIT ?)
  WHERE reason IN (?, ?, ?, ?) ORDER BY id DESC LIMIT ?)
) ORDER BY id DESC LIMIT ?`)
	args = append(args, string(StateDiscarded), reach, ReasonHandedOff, ReasonBeforeThisRun, ReasonUnreadable, ReasonByOperator, limit, limit)
	rows, err := l.db.QueryContext(ctx, query.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("connector: recent requests: %w", err)
	}
	defer func() { _ = rows.Close() }()
	requests := []RequestStatus{}
	for rows.Next() {
		var (
			r       RequestStatus
			updated string
		)
		if err := rows.Scan(&r.EventID, &r.EventType, &r.Trigger, &r.BucketID, &r.RecordingURL, &r.State, &r.Reason, &updated); err != nil {
			return nil, err
		}
		if r.UpdatedAt, err = parseStamp(updated); err != nil {
			return nil, err
		}
		requests = append(requests, r)
	}
	return requests, rows.Err()
}
