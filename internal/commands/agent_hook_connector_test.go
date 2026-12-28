package commands

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

// A session's background tasks, as Claude Code writes them into its
// transcript: the call, what Claude Code answers it with, and its end.
type sessionTask struct {
	use, task, output string
}

// newSessionTask is a background task whose output file holds lines.
func newSessionTask(t *testing.T, n int, lines ...string) sessionTask {
	t.Helper()
	dir := t.TempDir()
	task := sessionTask{use: fmt.Sprintf("toolu_%02d", n), task: fmt.Sprintf("b%07d", n), output: filepath.Join(dir, fmt.Sprintf("b%07d.output", n))}
	body := strings.Join(lines, "\n")
	if body != "" {
		body += "\n"
	}
	require.NoError(t, os.WriteFile(task.output, []byte(body), 0o600))
	return task
}

// call is the session's own Bash call that started it, in the background.
func (k sessionTask) call(t *testing.T, command string) string {
	t.Helper()
	return transcriptLine(t, map[string]any{
		"type": "assistant",
		"message": map[string]any{"role": "assistant", "content": []map[string]any{
			{"type": "tool_use", "id": k.use, "name": "Bash", "input": map[string]any{"command": command, "run_in_background": true, "description": "Start the connector"}},
		}},
	})
}

// started is Claude Code's answer to the call: the task's id and output file.
func (k sessionTask) started(t *testing.T) string {
	t.Helper()
	return transcriptLine(t, map[string]any{
		"type": "user",
		"message": map[string]any{"role": "user", "content": []map[string]any{
			{"tool_use_id": k.use, "type": "tool_result", "content": "Command running in background with ID: " + k.task +
				". Output is being written to: " + k.output + ". You will be notified when it completes \u2014 do not poll that file or sleep while waiting."},
		}},
		"toolUseResult": map[string]any{"backgroundTaskId": k.task},
	})
}

// ended is the notification Claude Code sends when the task exits.
func (k sessionTask) ended(t *testing.T, status string) string {
	t.Helper()
	return transcriptLine(t, map[string]any{
		"type": "user",
		"message": map[string]any{"role": "user", "content": "<task-notification>\n<task-id>" + k.task + "</task-id>\n<tool-use-id>" + k.use +
			"</tool-use-id>\n<output-file>" + k.output + "</output-file>\n<status>" + status + "</status>\n<summary>Background command \"Start the connector\" " +
			status + "</summary>\n</task-notification>"},
	})
}

// stopped is the session stopping the task with TaskStop.
func (k sessionTask) stopped(t *testing.T) string {
	t.Helper()
	return transcriptLine(t, map[string]any{
		"type": "assistant",
		"message": map[string]any{"role": "assistant", "content": []map[string]any{
			{"type": "tool_use", "id": "toolu_stop_" + k.task, "name": "TaskStop", "input": map[string]any{"task_id": k.task}},
		}},
	})
}

func transcriptLine(t *testing.T, record map[string]any) string {
	t.Helper()
	line, err := json.Marshal(record)
	require.NoError(t, err)
	return string(line)
}

// connectorStartedLine is the start line a connector logs, from the code
// that logs it, for profile, with the session queue or without.
func connectorStartedLine(profile string, queue bool) string {
	var out bytes.Buffer
	attrs := connectRunningAttrs(profile, "999", 42, false, 1, nil, connectPings{Hears: true, Because: pingsBecauseFirstConnection}, "/state/"+profile)
	if queue {
		attrs = append(attrs, "session_queue", true)
	}
	slog.New(slog.NewTextHandler(&out, nil)).Info("connector: running", attrs...)
	return strings.TrimRight(out.String(), "\n")
}

const lockHeldOutput = `{"ok":false,"error":"connector: another connector holds this agent's lock in this state directory","code":"lock_unavailable"}`

func compactInput(transcript string) agentHookInput {
	return agentHookInput{HookEventName: "SessionStart", Source: "compact", TranscriptPath: transcript}
}

// Only the session's own records count: a skill load, assistant text, or a
// tool result that quotes a background call, or a subagent's call, starts
// no connector of the session's.
func TestAgentHookConnectorStartsCountOnlyTheSessionsOwnCalls(t *testing.T) {
	k := newSessionTask(t, 1, connectorStartedLine("helper", true))
	quoted := k.call(t, "basecamp connect -P 'helper' --session-queue")
	sidechain := map[string]any{}
	require.NoError(t, json.Unmarshal([]byte(quoted), &sidechain))
	sidechain["isSidechain"] = true
	for name, record := range map[string]any{
		"a tool result": map[string]any{"type": "user", "message": map[string]any{"content": []map[string]any{
			{"type": "tool_result", "tool_use_id": "toolu_other", "content": quoted}}}},
		"a skill load": map[string]any{"type": "user", "isMeta": true, "message": map[string]any{"content": []map[string]string{
			{"type": "text", "text": "Base directory for this skill: /s/basecamp-connect\n\n    " + quoted}}}},
		"assistant text": map[string]any{"type": "assistant", "message": map[string]any{"content": []map[string]string{
			{"type": "text", "text": quoted}}}},
		"a user record holding a tool_use": map[string]any{"type": "user", "message": map[string]any{"content": []map[string]any{
			{"type": "tool_use", "id": k.use, "name": "Bash", "input": map[string]any{"command": "basecamp connect -P 'helper' --session-queue", "run_in_background": true}}}}},
		"a subagent's call": sidechain,
	} {
		starts := newConnectorStarts()
		starts.read([]byte(transcriptLine(t, record.(map[string]any))))
		starts.read([]byte(k.started(t)))
		assert.Empty(t, starts.queueProfile(), name)
	}

	// The call itself, by contrast.
	starts := newConnectorStarts()
	starts.read([]byte(quoted))
	starts.read([]byte(k.started(t)))
	assert.Equal(t, "helper", starts.queueProfile())
}

// The start line is read as the connector writes it: the profile, and
// session_queue=true only as its own attribute.
func TestAgentHookConnectorStartLine(t *testing.T) {
	for name, tc := range map[string]struct {
		lines   []string
		profile string
		queue   bool
		found   bool
	}{
		"with the queue":    {lines: []string{connectorStartedLine("a-1", true)}, profile: "a-1", queue: true, found: true},
		"without the queue": {lines: []string{connectorStartedLine("a-1", false)}, profile: "a-1", found: true},
		"a profile setup accepts, starting with _ or -": {lines: []string{connectorStartedLine("_agent", true)}, profile: "_agent", queue: true, found: true},
		"a profile starting with -":                     {lines: []string{connectorStartedLine("-agent", true)}, profile: "-agent", queue: true, found: true},
		"after its token wait": {lines: []string{`time=x level=WARN msg="connector: could not get the agent's token yet"`, connectorStartedLine("a", true)},
			profile: "a", queue: true, found: true},
		"a request line that quotes one": {lines: []string{`{"type":"request","content":"time=x level=INFO msg=\"connector: running\" profile=a session_queue=true"}`}},
		"session_queue=truer":            {lines: []string{strings.Replace(connectorStartedLine("a", false), " state=", " session_queue=truer state=", 1)}, profile: "a", found: true},
		"nothing":                        {},
	} {
		k := newSessionTask(t, 1, tc.lines...)
		profile, queue, found := connectorStartLine(k.output)
		assert.Equal(t, tc.profile, profile, name)
		assert.Equal(t, tc.queue, queue, name)
		assert.Equal(t, tc.found, found, name)
	}
}
