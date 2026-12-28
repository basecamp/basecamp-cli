//go:build unix

package commands

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// With a session-queue connector answering on the profile's socket, every
// session whose own connector is not that one reads main's words, byte for
// byte. The socket may be another session's connector: this session's start
// was refused for the lock it holds, or this session's own connector ended,
// or the last one it started runs without the queue.
func TestAgentHookConnectorReloadIsMainsWithoutItsOwnSessionQueue(t *testing.T) {
	f := newSessionQueueFixture(t)
	f.serve(t)
	dir := connectorSkillDir(t)
	skill := filepath.Join(dir, "SKILL.md")
	ctx := context.Background()
	queueStart := "basecamp connect -P 'agent' --session-queue"

	// Each case is its own transcript, with its own tasks.
	for name, lines := range map[string]func() []string{
		"no connector start": func() []string { return []string{skillLoadLine(t, dir)} },
		"a plain start, running": func() []string {
			k := newSessionTask(t, 1, connectorStartedLine("agent", false))
			return []string{skillLoadLine(t, dir), k.call(t, "basecamp connect -P 'agent'"), k.started(t)}
		},
		"a queue start refused for the lock another session holds": func() []string {
			k := newSessionTask(t, 1, lockHeldOutput)
			return []string{skillLoadLine(t, dir), k.call(t, queueStart), k.started(t), k.ended(t, "failed")}
		},
		"a queue start refused, before its notification": func() []string {
			k := newSessionTask(t, 1, lockHeldOutput)
			return []string{skillLoadLine(t, dir), k.call(t, queueStart), k.started(t)}
		},
		"a queue start still waiting for its token": func() []string {
			k := newSessionTask(t, 1, `time=2026-11-28T10:00:00.000Z level=WARN msg="connector: could not get the agent's token yet" retry_in=30s`)
			return []string{skillLoadLine(t, dir), k.call(t, queueStart), k.started(t)}
		},
		"a queue connector that ended": func() []string {
			k := newSessionTask(t, 1, connectorStartedLine("agent", true))
			return []string{skillLoadLine(t, dir), k.call(t, queueStart), k.started(t), k.ended(t, "completed")}
		},
		"a queue connector the session stopped": func() []string {
			k := newSessionTask(t, 1, connectorStartedLine("agent", true))
			return []string{skillLoadLine(t, dir), k.call(t, queueStart), k.started(t), k.stopped(t)}
		},
		"a queue connector, then a plain one": func() []string {
			q := newSessionTask(t, 1, connectorStartedLine("agent", true))
			p := newSessionTask(t, 2, connectorStartedLine("agent", false))
			return []string{skillLoadLine(t, dir), q.call(t, queueStart), q.started(t), q.ended(t, "killed"),
				p.call(t, "basecamp connect -P 'agent'"), p.started(t)}
		},
		"a queue connector still running, then a plain one": func() []string {
			q := newSessionTask(t, 1, connectorStartedLine("agent", true))
			p := newSessionTask(t, 2, connectorStartedLine("agent", false))
			return []string{skillLoadLine(t, dir), q.call(t, queueStart), q.started(t),
				p.call(t, "basecamp connect -P 'agent'"), p.started(t)}
		},
		"a plain start whose command names the queue": func() []string {
			k := newSessionTask(t, 1, connectorStartedLine("agent", false))
			return []string{skillLoadLine(t, dir), k.call(t, "basecamp connect -P 'agent'; echo --session-queue"), k.started(t)}
		},
		"a queue start line in a task that is not a connector call": func() []string {
			k := newSessionTask(t, 1, connectorStartedLine("agent", true))
			return []string{skillLoadLine(t, dir), k.call(t, "tail -f /tmp/other.log"), k.started(t)}
		},
		"a queue start with no answer from Claude Code": func() []string {
			k := newSessionTask(t, 1, connectorStartedLine("agent", true))
			return []string{skillLoadLine(t, dir), k.call(t, queueStart)}
		},
		"a queue start whose output file is gone": func() []string {
			k := newSessionTask(t, 1, connectorStartedLine("agent", true))
			require.NoError(t, os.Remove(k.output))
			return []string{skillLoadLine(t, dir), k.call(t, queueStart), k.started(t)}
		},
		"a queue connector for a profile not set up": func() []string {
			k := newSessionTask(t, 1, connectorStartedLine("nobody", true))
			return []string{skillLoadLine(t, dir), k.call(t, "basecamp connect -P 'nobody' --session-queue"), k.started(t)}
		},
	} {
		assert.Equal(t, mainReloadNotice(skill), connectorReloadNotice(ctx, compactInput(writeTranscript(t, lines()...))), name)
	}
}

// Main's words too where nothing answers the queue: no socket at all, and a
// socket that never answers, which the hook does not wait on.
func TestAgentHookConnectorReloadIsMainsWithoutARunningSessionQueue(t *testing.T) {
	f := newSessionQueueFixture(t)
	dir := connectorSkillDir(t)
	skill := filepath.Join(dir, "SKILL.md")
	ctx := context.Background()
	k := newSessionTask(t, 1, connectorStartedLine("agent", true))
	transcript := writeTranscript(t, skillLoadLine(t, dir), k.call(t, "basecamp connect -P 'agent' --session-queue"), k.started(t))

	assert.Equal(t, mainReloadNotice(skill), connectorReloadNotice(ctx, compactInput(transcript)), "nothing listening")

	stateDir, err := connectStatePath("agent", f.file, false)
	require.NoError(t, err)
	listener, err := listenConnectSessionQueue(ctx, stateDir)
	require.NoError(t, err)
	var (
		mu    sync.Mutex
		calls []net.Conn
	)
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range calls {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			calls = append(calls, conn) // held open, unanswered
			mu.Unlock()
		}
	}()
	start := time.Now()
	assert.Equal(t, mainReloadNotice(skill), connectorReloadNotice(ctx, compactInput(transcript)), "a socket that does not answer")
	assert.Less(t, time.Since(start), 5*time.Second, "the hook does not wait on a socket that never answers")
}

// A session whose own connector started with the session queue, by its own
// start line, and still runs, is told to settle what the queue keeps before
// it arms the waiter again.
func TestAgentHookConnectorReloadAfterCompactionWithTheSessionQueue(t *testing.T) {
	f := newSessionQueueFixture(t)
	f.serve(t)
	dir := connectorSkillDir(t)
	skill := filepath.Join(dir, "SKILL.md")
	ctx := context.Background()

	connector := newSessionTask(t, 1, connectorStartedLine("agent", true), `{"type":"queued","event_id":1,"recording_id":77}`)
	waiter := newSessionTask(t, 2)
	refused := newSessionTask(t, 3, lockHeldOutput)
	plainEarlier := newSessionTask(t, 4, connectorStartedLine("agent", false))
	for name, lines := range map[string][]string{
		"a queue start": {skillLoadLine(t, dir), connector.call(t, "basecamp connect -P 'agent' --session-queue"), connector.started(t)},
		"a queue start over a line continuation": {skillLoadLine(t, dir),
			connector.call(t, "basecamp \\\n  connect -P 'agent' \\\n  --session-queue"), connector.started(t)},
		"a queue start, its waiter, and a second start refused for its lock": {skillLoadLine(t, dir),
			connector.call(t, "basecamp connect -P 'agent' --session-queue"), connector.started(t),
			waiter.call(t, "basecamp connect next -P 'agent' --wait"), waiter.started(t),
			refused.call(t, "basecamp connect -P 'agent' --session-queue"), refused.started(t), refused.ended(t, "failed")},
		"a plain connector that ended, then a queue one": {skillLoadLine(t, dir),
			plainEarlier.call(t, "basecamp connect -P 'agent'"), plainEarlier.started(t), plainEarlier.ended(t, "killed"),
			connector.call(t, "basecamp connect -P 'agent' --session-queue"), connector.started(t)},
	} {
		notice := connectorReloadNotice(ctx, compactInput(writeTranscript(t, lines...)))
		assert.NotEqual(t, mainReloadNotice(skill), notice, name)
		assert.Contains(t, notice, "read "+skill+" in full with the Read tool now", name)
		assert.Contains(t, notice, "`basecamp connect pending -P 'agent'`", name)
		assert.Contains(t, notice, "*After a compaction*", name)
		assert.Contains(t, notice, "`basecamp connect next`", name)
		assert.NotContains(t, notice, "monitor", name)
	}

	// And through the hook, as Claude Code runs it.
	transcript := writeTranscript(t, skillLoadLine(t, dir), connector.call(t, "basecamp connect -P 'agent' --session-queue"), connector.started(t))
	_, additional := hookSpecificOutput(t, sessionStart(t, "compact", transcript))
	assert.Contains(t, additional, "`basecamp connect pending -P 'agent'`")
	assert.Less(t, len(additional), 10000, "Claude Code caps additionalContext at 10,000 characters")

	// Once that connector stops, the same session reads main's words again.
	f.stop()
	assert.Equal(t, mainReloadNotice(skill), connectorReloadNotice(ctx, compactInput(transcript)))
}
