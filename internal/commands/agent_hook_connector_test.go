package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// skillLoadLine is the transcript line Claude Code writes when a skill loads.
func skillLoadLine(t *testing.T, dir string) string {
	t.Helper()
	line, err := json.Marshal(map[string]any{
		"type":   "user",
		"isMeta": true,
		"message": map[string]any{"role": "user", "content": []map[string]string{
			{"type": "text", "text": "Base directory for this skill: " + dir + "\n\n# /basecamp-connect"},
		}},
	})
	require.NoError(t, err)
	return string(line)
}

func connectorSkillDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "skills", "basecamp-connect")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# skill\n"), 0o644))
	return dir
}

func writeTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600))
	return path
}

func sessionStart(t *testing.T, source, transcript string) string {
	t.Helper()
	t.Setenv("CLAUDE_PLUGIN_ROOT", "/home/u/.claude/plugins/cache/37signals/basecamp-cli/0.13.0")
	t.Setenv("CLAUDE_PLUGIN_DATA", t.TempDir())
	payload, err := json.Marshal(map[string]string{
		"hook_event_name": "SessionStart", "session_id": "s", "source": source, "transcript_path": transcript,
	})
	require.NoError(t, err)
	return runAgentHookPreservingHome(t, string(payload))
}

func TestAgentHookConnectorReloadAfterCompaction(t *testing.T) {
	dir := connectorSkillDir(t)
	transcript := writeTranscript(t, `{"type":"user","message":{"content":"hi"}}`, skillLoadLine(t, dir))

	event, context := hookSpecificOutput(t, sessionStart(t, "compact", transcript))
	assert.Equal(t, "SessionStart", event)
	assert.Contains(t, context, "read "+filepath.Join(dir, "SKILL.md")+" in full")
	assert.Less(t, len(context), 10000, "Claude Code caps additionalContext at 10,000 characters")
}

func TestAgentHookConnectorReloadNamesTheLastSkillLoaded(t *testing.T) {
	first, last := connectorSkillDir(t), connectorSkillDir(t)
	transcript := writeTranscript(t, skillLoadLine(t, first), skillLoadLine(t, last))

	_, context := hookSpecificOutput(t, sessionStart(t, "compact", transcript))
	assert.Contains(t, context, filepath.Join(last, "SKILL.md"))
	assert.NotContains(t, context, filepath.Join(first, "SKILL.md"))
}

func TestAgentHookConnectorReloadOnlyAfterCompaction(t *testing.T) {
	transcript := writeTranscript(t, skillLoadLine(t, connectorSkillDir(t)))
	for _, source := range []string{"startup", "resume", "clear", ""} {
		assert.Empty(t, sessionStart(t, source, transcript), source)
	}
}

func TestAgentHookConnectorReloadSilentForOtherSessions(t *testing.T) {
	dir := connectorSkillDir(t)
	other := filepath.Join(filepath.Dir(dir), "basecamp")
	require.NoError(t, os.MkdirAll(other, 0o755))
	// A tool result that quotes a skill load escapes its quotes, so it isn't one.
	quoted, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": []map[string]any{
		{"type": "tool_result", "content": skillLoadLine(t, dir)},
	}}})
	require.NoError(t, err)

	for name, transcript := range map[string]string{
		"no skill":          writeTranscript(t, `{"type":"user","message":{"content":"hi"}}`),
		"another skill":     writeTranscript(t, skillLoadLine(t, other)),
		"quoted skill load": writeTranscript(t, string(quoted)),
		"missing":           filepath.Join(t.TempDir(), "absent.jsonl"),
		"no transcript":     "",
	} {
		assert.Empty(t, sessionStart(t, "compact", transcript), name)
	}
}

func TestAgentHookConnectorReloadSilentWhenSkillFileIsGone(t *testing.T) {
	dir := connectorSkillDir(t)
	transcript := writeTranscript(t, skillLoadLine(t, dir))
	require.NoError(t, os.Remove(filepath.Join(dir, "SKILL.md")))

	assert.Empty(t, sessionStart(t, "compact", transcript))
}

func TestAgentHookConnectorReloadReadsLinesLongerThanTheBuffer(t *testing.T) {
	dir := connectorSkillDir(t)
	long := `{"type":"assistant","message":{"content":"` + strings.Repeat("x", 3<<20) + `"}}`
	transcript := writeTranscript(t, long, skillLoadLine(t, dir), long)

	_, context := hookSpecificOutput(t, sessionStart(t, "compact", transcript))
	assert.Contains(t, context, filepath.Join(dir, "SKILL.md"))
}

func TestAgentHookConnectorSkillDirReadsWindowsPaths(t *testing.T) {
	line := skillLoadLine(t, `C:\Users\u\.claude\plugins\cache\37signals\basecamp-cli\0.13.0\skills\basecamp-connect`)
	assert.Equal(t, `C:\Users\u\.claude\plugins\cache\37signals\basecamp-cli\0.13.0\skills\basecamp-connect`,
		connectorSkillDirIn([]byte(line)))
}

func TestAgentHookConnectorSkillDirIgnoresQuotedLoads(t *testing.T) {
	dir := "/home/u/skills/basecamp-connect"
	assistant, err := json.Marshal(map[string]any{"type": "assistant", "message": map[string]any{"content": []map[string]string{
		{"type": "text", "text": "Base directory for this skill: " + dir + "\n"},
	}}})
	require.NoError(t, err)
	assert.Empty(t, connectorSkillDirIn(assistant), "an assistant message quoting a load")
	pasted, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": []map[string]string{
		{"type": "text", "text": "Base directory for this skill: " + dir + "\n"},
	}}})
	require.NoError(t, err)
	assert.Empty(t, connectorSkillDirIn(pasted), "a person's message quoting a load")
	assert.Equal(t, dir, connectorSkillDirIn([]byte(skillLoadLine(t, dir))))
}

// A skill load longer than the reader's buffer: the record carries the
// whole skill text after the base-directory line, so its head, which holds
// the directory, must survive the read of its tail.
func TestAgentHookConnectorReloadReadsALoadLongerThanTheBuffer(t *testing.T) {
	dir := connectorSkillDir(t)
	var body strings.Builder
	for i := 0; body.Len() < 3<<20; i++ {
		fmt.Fprintf(&body, "line %d of the skill\n", i)
	}
	line, err := json.Marshal(map[string]any{
		"type": "user", "isMeta": true,
		"message": map[string]any{"role": "user", "content": []map[string]string{
			{"type": "text", "text": "Base directory for this skill: " + dir + "\n\n" + body.String()},
		}},
	})
	require.NoError(t, err)
	transcript := writeTranscript(t, string(line))

	_, context := hookSpecificOutput(t, sessionStart(t, "compact", transcript))
	assert.Contains(t, context, filepath.Join(dir, "SKILL.md"))
}

// mainReloadNotice is the reload notice exactly as origin/main writes it
// (d8583ae0), for a skill at skill. A session that did not start its
// connector with the session queue, an older skill's included, must go on
// reading these words and no others.
func mainReloadNotice(skill string) string {
	return "This session ran the Basecamp connector skill (basecamp-connect), and the compaction that just finished cut that skill to its first 5,000 tokens, which drops the handoff steps and the subagent's instructions. If this session is still the connector's orchestrator, read " +
		skill + " in full with the Read tool now, before you go on with anything, a request in hand included, then carry on from the step you were on. The connector, its monitor and any subagents in flight kept running through the compaction: don't start them again."
}

// bashLine is the transcript line Claude Code writes when the session runs
// command with the Bash tool.
func bashLine(t *testing.T, command string) string {
	t.Helper()
	line, err := json.Marshal(map[string]any{
		"type": "assistant",
		"message": map[string]any{"role": "assistant", "content": []map[string]any{
			{"type": "tool_use", "id": "toolu_1", "name": "Bash", "input": map[string]any{"command": command, "run_in_background": true}},
		}},
	})
	require.NoError(t, err)
	return string(line)
}

func compactInput(transcript string) agentHookInput {
	return agentHookInput{HookEventName: "SessionStart", Source: "compact", TranscriptPath: transcript}
}

// Every session but one whose session-queue connector answers now reads
// main's words, byte for byte: no connector, one started without the
// queue, a queue start whose connector is gone, and one whose socket does
// not answer in time.
func TestAgentHookConnectorReloadIsMainsWithoutARunningSessionQueue(t *testing.T) {
	f := newSessionQueueFixture(t)
	dir := connectorSkillDir(t)
	skill := filepath.Join(dir, "SKILL.md")
	ctx := context.Background()

	for name, lines := range map[string][]string{
		"no connector start": {skillLoadLine(t, dir)},
		"a plain start":      {skillLoadLine(t, dir), bashLine(t, "basecamp connect -P 'agent'")},
		"a queue start, nothing listening": {skillLoadLine(t, dir),
			bashLine(t, "basecamp connect -P 'agent' --session-queue")},
		"a queue start for a profile not set up": {skillLoadLine(t, dir),
			bashLine(t, "basecamp connect -P 'nobody' --session-queue")},
	} {
		assert.Equal(t, mainReloadNotice(skill), connectorReloadNotice(ctx, compactInput(writeTranscript(t, lines...))), name)
	}

	// A plain connector running: its socket is the runner's, if any, never
	// the queue's, so the queue's is not there.
	transcript := writeTranscript(t, skillLoadLine(t, dir), bashLine(t, "basecamp connect -P 'agent' --session-queue"))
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

// A session that started its connector with the session queue, while that
// connector answers, is told to settle what the queue keeps before it arms
// the waiter again.
func TestAgentHookConnectorReloadAfterCompactionWithTheSessionQueue(t *testing.T) {
	f := newSessionQueueFixture(t)
	f.serve(t)
	dir := connectorSkillDir(t)
	skill := filepath.Join(dir, "SKILL.md")
	transcript := writeTranscript(t, skillLoadLine(t, dir),
		bashLine(t, "basecamp connect -P 'agent' --session-queue"),
		bashLine(t, "basecamp connect next -P 'agent' --wait"))

	ctx := context.Background()
	notice := connectorReloadNotice(ctx, compactInput(transcript))
	assert.NotEqual(t, mainReloadNotice(skill), notice)
	assert.Contains(t, notice, "read "+skill+" in full with the Read tool now")
	assert.Contains(t, notice, "`basecamp connect pending -P 'agent'`")
	assert.Contains(t, notice, "*After a compaction*")
	assert.Contains(t, notice, "`basecamp connect next`")
	assert.NotContains(t, notice, "monitor")

	// And through the hook, as Claude Code runs it.
	_, additional := hookSpecificOutput(t, sessionStart(t, "compact", transcript))
	assert.Contains(t, additional, "`basecamp connect pending -P 'agent'`")
	assert.Less(t, len(additional), 10000, "Claude Code caps additionalContext at 10,000 characters")

	// Once that connector stops, the same session reads main's words again.
	f.stop()
	assert.Equal(t, mainReloadNotice(skill), connectorReloadNotice(ctx, compactInput(transcript)))
}

// Which Bash commands start a session-queue connector, and for which
// profile. Only the session's own tool call counts.
func TestAgentHookConnectorQueueProfileIn(t *testing.T) {
	for command, want := range map[string]string{
		"basecamp connect -P 'helper' --session-queue":                        "helper",
		"basecamp connect --session-queue -P helper":                          "helper",
		"basecamp connect --profile=helper --session-queue":                   "helper",
		`basecamp connect --profile "helper" --session-queue`:                 "helper",
		"cd /tmp && /usr/local/bin/basecamp connect -P 'a-1' --session-queue": "a-1",
		"basecamp connect -P 'helper'":                                        "",
		"basecamp connect next -P 'helper' --wait":                            "",
		"basecamp connect --help | grep -c -- --session-queue":                "",
		"basecamp connect -P 'helper'; echo --session-queue":                  "",
		"basecamp connect --session-queue":                                    "",
		"basecamp connect -P 'bad name' --session-queue":                      "",
		"echo basecamp connect -P helper --session-queue-ish":                 "",
	} {
		assert.Equal(t, want, connectorQueueProfileIn([]byte(bashLine(t, command))), command)
	}

	// The command quoted anywhere but in the session's own Bash call.
	command := "basecamp connect -P 'helper' --session-queue"
	for name, record := range map[string]any{
		"a tool result": map[string]any{"type": "user", "message": map[string]any{"content": []map[string]any{
			{"type": "tool_result", "content": bashLine(t, command)}}}},
		"a skill load": map[string]any{"type": "user", "isMeta": true, "message": map[string]any{"content": []map[string]string{
			{"type": "text", "text": "Base directory for this skill: /s/basecamp-connect\n\n    " + command}}}},
		"assistant text": map[string]any{"type": "assistant", "message": map[string]any{"content": []map[string]string{
			{"type": "text", "text": command}}}},
		"another tool": map[string]any{"type": "assistant", "message": map[string]any{"content": []map[string]any{
			{"type": "tool_use", "name": "Monitor", "input": map[string]any{"command": command}}}}},
	} {
		line, err := json.Marshal(record)
		require.NoError(t, err)
		assert.Empty(t, connectorQueueProfileIn(line), name)
	}
}
