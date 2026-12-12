package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-cli/internal/connector"
	"github.com/basecamp/basecamp-cli/internal/connector/runner"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/richtext"
)

// The session queue's commands: a session that reads requests when it is
// ready for them, rather than watching the connector's stdout, takes them
// with next, checks one with pending, and closes one it has taken on with
// ack. A connector started with --session-queue answers next and pending
// over a socket in its state directory, because only the running connector
// can say which of the requests it keeps it would hand over now; ack writes
// the ledger directly, as discard does, so it works whether or not one runs.
//
// The socket is the queue's own, beside the runner's rather than the
// runner's: a connector runs one or the other, and a command for one that
// reaches the other would be answered by something that does not know it.

// connectSessionQueueDir is the session queue's directory inside the
// connector's state directory: its socket is there.
func connectSessionQueueDir(stateDir string) string { return filepath.Join(stateDir, "session-queue") }

// listenConnectSessionQueue opens the session queue's socket for a run that
// holds the profile's instance lock.
func listenConnectSessionQueue(ctx context.Context, stateDir string) (net.Listener, error) {
	if _, err := ensurePrivateChain(stateDir, filepath.Base(connectSessionQueueDir(stateDir))); err != nil {
		return nil, output.ErrUsage("The connector's state directory cannot be used: " + err.Error())
	}
	listener, err := runner.Listen(ctx, connectSessionQueueDir(stateDir))
	if err != nil {
		return nil, fmt.Errorf("connector: the session queue's socket: %w", err)
	}
	return listener, nil
}

// connectSessionQueueExits is what the reading commands' help says of how
// they exit. A session acts on the status, so these numbers do not move.
const connectSessionQueueExits = `Exit status:
  0    answered (without --wait, possibly with no line at all)
  1    a usage error
  11   no connector is running with --session-queue for this profile
  12   the connector stopped before it answered; nothing was taken
  130  interrupted (SIGINT), 143 terminated (SIGTERM)`

func newConnectNextCmd() *cobra.Command {
	var (
		wait   bool
		except repeatedString
	)
	cmd := &cobra.Command{
		Use:   "next",
		Short: "Take the requests a connector keeps for a session",
		Long: `Print each trusted request the connector running with --session-queue for
this profile keeps for a session, oldest first: one "type":"request" line per
request, exactly the line plain basecamp connect prints for it. Taking a line
changes nothing: a request stays until basecamp connect ack closes it, so a
line lost on the way is taken again, and two sessions asking at once are both
given it. --except leaves out the event ids a session already holds.

A request the connector would not hand over now is withheld until it would:
the hold, a hold's review, connect.json unreadable, a project no longer
served or outside --project, a Ping the run does not hear, or a change to
who may drive the agent since it was admitted. basecamp connect pending
lists those too.

Without --wait it prints what there is now, possibly nothing. With --wait it
waits until there is at least one request to print. The lines are NDJSON on
stdout whatever the output format.

` + connectSessionQueueExits,
		Example: `  basecamp connect next -P agent --wait
  basecamp connect next -P agent --wait --except 9876543210,9876543211`,
		Args: connectSessionQueueNoArgs,
		Annotations: map[string]string{
			"agent_notes": "stdout is NDJSON request lines, exactly as plain basecamp connect writes them; errors on stderr; the exit status says why it stopped.",
			"stdout_wire": "connect",
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			ids := make([]int64, 0, len(except))
			for _, raw := range except {
				id, err := parseEventIDArg(raw)
				if err != nil {
					return err
				}
				ids = append(ids, id)
			}
			return runConnectSessionQueue(cmd, connector.SessionRequest{Op: connector.SessionOpNext, Wait: wait, Except: ids})
		},
	}
	cmd.Flags().BoolVar(&wait, "wait", false, "Wait until there is at least one request to print")
	cmd.Flags().Var(&except, "except", "Leave out these event ids, the requests this session already holds (repeatable, or comma-separated)")
	return cmd
}

// connectSessionQueueNoArgs refuses any argument as the usage error the
// help's exit status promises. cobra.NoArgs says "unknown command", which
// the CLI does not read as one.
func connectSessionQueueNoArgs(cmd *cobra.Command, args []string) error {
	if len(args) > 0 {
		return output.ErrUsageHint(fmt.Sprintf("%s takes no arguments, and was given %q", cmd.CommandPath(), args[0]),
			"Run: "+cmd.CommandPath()+" --help")
	}
	return nil
}

func newConnectPendingCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "pending [event_id]",
		Short: "Say where the session queue stands, or one request in it",
		Long: `Print one NDJSON line for each request the connector running with
--session-queue keeps for a session: its "type":"request" line when it would
hand it over now, as next prints it, and otherwise
{"type":"withheld","event_id":N,"reason":"..."}. It does not wait.

Given an event id, print one line for that event: its request line, or
withheld with the reason, while the queue keeps it; {"type":"acked"} once a
session acked it; {"type":"discarded"} when a person discarded it first; and
{"type":"unknown"} for an event the queue never kept. A session checks this
before it acts on a request it took earlier.

Reasons: held, review, projects_unreadable, not_served, out_of_scope,
pings_not_heard, policy_changed, unreadable.

` + connectSessionQueueExits,
		Example: `  basecamp connect pending -P agent
  basecamp connect pending -P agent 9876543210`,
		Args: cobra.MaximumNArgs(1),
		Annotations: map[string]string{
			"agent_notes": "stdout is NDJSON; errors on stderr; the exit status says why it stopped.",
			"stdout_wire": "connect",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			req := connector.SessionRequest{Op: connector.SessionOpPending}
			if len(args) == 1 {
				id, err := parseEventIDArg(args[0])
				if err != nil {
					return err
				}
				req.EventID = id
			}
			return runConnectSessionQueue(cmd, req)
		},
	}
}

func newConnectAckCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ack <event_id>",
		Short: "Close a request a session took from the queue",
		Long: `Close a request the connector kept for a session, once the session has taken
it on, as plain basecamp connect closes a request it prints: the record is
done with, and next no longer gives it. Acking a request again is no error.
An event the queue does not keep (one never kept, one still being decided,
one a person discarded) is refused.

It boosts nothing and takes no go: both were settled when the request was
kept. It writes the connector's ledger directly, so it works whether or not
the connector is running.`,
		Example: `  basecamp connect ack -P agent 9876543210`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseEventIDArg(args[0])
			if err != nil {
				return err
			}
			p, err := loadConnectProfile(cmd)
			if err != nil {
				return err
			}
			ledger, done, err := openConnectLedger(cmd.Context(), p, false)
			if err != nil {
				return err
			}
			defer done()
			res, err := ledger.AckSession(cmd.Context(), id)
			if errors.Is(err, connector.ErrNotSessionPending) {
				return output.ErrUsage(trimConnectorPrefix(err))
			}
			if err != nil {
				return decisionError(err)
			}
			summary := fmt.Sprintf("Event %d acked", id)
			if res.Already {
				summary = fmt.Sprintf("Event %d was already acked", id)
			}
			return p.app.OK(res, output.WithSummary(summary))
		},
	}
}

func trimConnectorPrefix(err error) string {
	return strings.TrimPrefix(err.Error(), "connector: ")
}

// runConnectSessionQueue makes one call on the profile's session queue and
// prints its lines, as they came, on stdout.
func runConnectSessionQueue(cmd *cobra.Command, req connector.SessionRequest) error {
	// A connect.json broken while the connector runs is the running
	// connector's to report: it withholds what it keeps until the file is
	// mended. So the call still reaches it, by the profile's one state
	// directory, and the file's refusal stands only when nothing answers.
	p, fileErr := loadConnectProfile(cmd)
	if fileErr != nil {
		var err error
		if p, err = loadConnectProfileForReport(cmd); err != nil || !p.broken() || !p.knowsState() {
			return fileErr
		}
	}
	stateDir, err := connectStatePath(p.name, p.file, false)
	if err != nil {
		return output.ErrUsage("The connector's state directory cannot be used: " + err.Error())
	}

	// A signal ends the call, which hangs up on the connector and ends any
	// wait there. Nothing was taken, so that is all it has to do.
	ctx, cancel := context.WithCancel(cmd.Context())
	defer cancel()
	signals, stopSignals := connector.NotifyShutdown()
	defer stopSignals()
	var (
		mu       sync.Mutex
		received os.Signal
	)
	go func() {
		select {
		case sig := <-signals:
			mu.Lock()
			received = sig
			mu.Unlock()
			cancel()
		case <-ctx.Done():
		}
	}()
	resp, err := callConnectSessionQueue(ctx, stateDir, req)
	mu.Lock()
	sig := received
	mu.Unlock()
	switch {
	case sig == syscall.SIGTERM:
		return output.ErrTerminated("terminated")
	case sig != nil:
		return output.ErrInterrupted("interrupted")
	case errors.Is(err, runner.ErrNoListener) && fileErr != nil:
		return fileErr
	case errors.Is(err, runner.ErrNoListener):
		return &output.Error{
			Code:    output.CodeSessionQueueNotRunning,
			Message: fmt.Sprintf("No connector is running with the session queue for profile %q", p.name),
			Hint:    "Start one: basecamp connect -P " + richtext.ShellQuote(p.name) + " --session-queue",
		}
	case err != nil:
		return fmt.Errorf("the session queue: %w", err)
	case resp.Stopped:
		return &output.Error{
			Code:    output.CodeSessionQueueStopped,
			Message: "The connector stopped before it answered; nothing was taken from the queue",
			Hint:    "Start it again, then ask again: basecamp connect -P " + richtext.ShellQuote(p.name) + " --session-queue",
		}
	}
	var out bytes.Buffer
	for _, line := range resp.Lines {
		out.WriteString(line)
		out.WriteByte('\n')
	}
	_, err = cmd.OutOrStdout().Write(out.Bytes())
	return err
}

// callConnectSessionQueue makes one call on the session queue of the
// connector whose state is in stateDir. Nothing listening is
// runner.ErrNoListener.
func callConnectSessionQueue(ctx context.Context, stateDir string, req connector.SessionRequest) (connector.SessionResponse, error) {
	conn, err := runner.Dial(ctx, runner.SocketPath(connectSessionQueueDir(stateDir)))
	if err != nil {
		return connector.SessionResponse{}, err
	}
	defer conn.Close()
	return connector.CallSessionQueue(ctx, conn, req)
}

// How long a reader waits for the running connector to count its queue:
// status, read once, the longer; the console, which reads about once a
// second, briefly, so a socket held but not answering cannot stall it.
const (
	connectSessionQueueProbeTimeout        = 2 * time.Second
	connectConsoleSessionQueueProbeTimeout = 250 * time.Millisecond
)

// probeConnectSessionQueue asks the profile's running connector, briefly,
// for its session queue's counts, and says what status shows of the queue
// given what the ledger read (queue, nil when nothing is pending). Nothing
// listening is off: the ledger's read as it is. An answer is on, with the
// connector's own counts. Anything else, a call that failed or did not
// answer in time, is unknown and never off: something holds the queue's
// socket. The result is nil when there is nothing to show: off, and
// nothing pending.
func probeConnectSessionQueue(ctx context.Context, stateDir string, queue *connector.SessionQueueStatus, timeout time.Duration) *connector.SessionQueueStatus {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := callConnectSessionQueue(ctx, stateDir, connector.SessionRequest{Op: connector.SessionOpCounts})
	if errors.Is(err, runner.ErrNoListener) {
		return queue
	}
	if queue == nil {
		queue = &connector.SessionQueueStatus{}
	}
	switch {
	case err != nil:
		queue.Unknown, queue.ProbeError = true, err.Error()
	case resp.Stopped:
		queue.Unknown, queue.ProbeError = true, "the connector closed the call without answering"
	case resp.Counts == nil:
		queue.Unknown, queue.ProbeError = true, "the connector answered without its counts"
	default:
		counts := *resp.Counts
		queue.On, queue.Pending, queue.Withheld = true, counts.Pending, &counts.Withheld
		queue.SetOldest(counts.OldestQueuedAt, time.Now())
	}
	return queue
}
