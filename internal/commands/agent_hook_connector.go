package commands

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/basecamp/basecamp-cli/internal/config"
	"github.com/basecamp/basecamp-cli/internal/connector"
	"github.com/basecamp/basecamp-cli/internal/connector/setup"
)

// After a compaction Claude Code re-attaches each invoked skill cut to its
// first 5,000 tokens, oldest dropped once they pass 25,000 together
// (code.claude.com/docs/en/skills, "Skill content lifecycle"). The
// basecamp-connect skill is longer than that, and what falls past the cut is
// what its orchestrating session needs on every request: the handoff steps
// and the subagent's instructions. A hook's additionalContext is capped at
// 10,000 characters, too small for the skill, so the hook names the file to
// read instead. It runs on every compaction, so unlike a reminder written
// into the skill it can't be dropped with it.

// skillLoadPrefix opens the text block Claude Code writes into the
// transcript when a skill loads; the rest of its first line is the skill's
// own directory, whichever copy of basecamp-connect the session ran.
const skillLoadPrefix = "Base directory for this skill: "

// connectorSkillPrefilter skips decoding transcript lines that can't hold a
// skill load.
var connectorSkillPrefilter = []byte(skillLoadPrefix)

// transcriptRecord is the part of a transcript line a skill load lives in.
type transcriptRecord struct {
	Type    string `json:"type"`
	IsMeta  bool   `json:"isMeta"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// connectorReloadNotice tells a session that ran basecamp-connect, right after
// it compacts, to read the skill again in full. Any other session, a
// SessionStart for any other reason, or a skill file no longer on disk, gets
// "".
//
// A session whose own connector started with the session queue, by that
// task's own start line, and still runs, answering on the queue's socket
// now, is told what that flow needs after a compaction: the queue, not its
// memory, says which requests it still holds. Every other session, an older
// skill's included, gets the text it always has, word for word.
func connectorReloadNotice(ctx context.Context, input agentHookInput) string {
	if input.Source != "compact" || input.TranscriptPath == "" {
		return ""
	}
	dir, queueProfile := scanConnectorTranscript(input.TranscriptPath)
	if dir == "" {
		return ""
	}
	skill := filepath.Join(dir, "SKILL.md")
	if info, err := os.Stat(skill); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	if queueProfile != "" && connectorSessionQueueOn(ctx, queueProfile) {
		return connectorQueueReloadNotice(skill, queueProfile)
	}
	return "This session ran the Basecamp connector skill (basecamp-connect), and the compaction that just " +
		"finished cut that skill to its first 5,000 tokens, which drops the handoff steps and the subagent's " +
		"instructions. If this session is still the connector's orchestrator, read " + skill + " in full with " +
		"the Read tool now, before you go on with anything, a request in hand included, then carry on from the " +
		"step you were on. The connector, its monitor and any subagents in flight kept running through the " +
		"compaction: don't start them again."
}

// connectorQueueReloadNotice is the reload notice for a session whose
// connector keeps its requests (--session-queue). profile is a valid profile
// name, so it needs no quoting beyond the skill's own single quotes.
func connectorQueueReloadNotice(skill, profile string) string {
	return "This session ran the Basecamp connector skill (basecamp-connect), and the compaction that just " +
		"finished cut that skill to its first 5,000 tokens, which drops the handoff steps and the subagent's " +
		"instructions. If this session is still the connector's orchestrator, read " + skill + " in full with " +
		"the Read tool now, before you go on with anything, a request in hand included. The connector " +
		"(started with --session-queue) and any subagents in flight kept running through the compaction, and " +
		"so did its waiter (`basecamp connect next`) unless that task has ended: don't start a second of any. " +
		"Which requests this session still holds went with the compaction, so before you arm the waiter again " +
		"or act on any request, run `basecamp connect pending -P '" + profile + "'` and settle each request it " +
		"lists as the skill's *After a compaction* says, then carry on from the step you were on."
}

// connectorQueueProbeTimeout bounds how long the hook waits on a connector's
// socket. A hook must not hold up the session it starts; a connector that
// does not answer in time gets the notice for a connector without the queue.
const connectorQueueProbeTimeout = time.Second

// connectorSessionQueueOn reports whether profile's connector is running
// with the session queue now: it answers the queue's socket with its counts.
// Anything that keeps it from being asked (no connect.json, no state
// directory, nothing listening, no answer in time) is false. It reads
// connect.json and dials the socket, and opens no ledger.
func connectorSessionQueueOn(ctx context.Context, profile string) bool {
	path, err := setup.Path(config.GlobalConfigDir(), profile)
	if err != nil {
		return false
	}
	file, err := setup.Load(path)
	if err != nil {
		return false
	}
	stateDir, err := connectStatePath(profile, file, false)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, connectorQueueProbeTimeout)
	defer cancel()
	resp, err := callConnectSessionQueue(ctx, stateDir, connector.SessionRequest{Op: connector.SessionOpCounts})
	return err == nil && !resp.Stopped && resp.Counts != nil
}

// scanConnectorTranscript returns the directory of the last basecamp-connect
// skill load in the transcript, or "" for none or an unreadable transcript,
// and the profile of the session-queue connector this session started and
// still runs, or "" (connectorStarts.queueProfile). Transcripts of
// long-lived sessions run to hundreds of megabytes, so it streams them a
// line at a time.
func scanConnectorTranscript(path string) (dir, queueProfile string) {
	f, err := os.Open(path) //nolint:gosec // G304: the transcript path Claude Code hands its own hook
	if err != nil {
		return "", ""
	}
	defer f.Close()
	starts := newConnectorStarts()
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			// A line longer than the buffer: read the rest of it whole. The
			// fragment is a view into the reader's buffer, which the next
			// read reuses, so it is copied first.
			head := append([]byte(nil), line...)
			rest, err2 := r.ReadBytes('\n')
			line = append(head, rest...)
			err = err2
		}
		if bytes.Contains(line, connectorSkillPrefilter) {
			if found := connectorSkillDirIn(line); found != "" {
				dir = found
			}
		}
		starts.read(line)
		if err == io.EOF {
			return dir, starts.queueProfile()
		}
		if err != nil {
			return "", ""
		}
	}
}

// connectorStarts follows the background Bash tasks a session ran that
// could be its connector, from the session's own records in its transcript:
// the call (an assistant tool_use), the output file Claude Code gave it (the
// tool_result), and its end (a task notification, or the session's own
// TaskStop). A command line says what was asked, not what happened, so
// which connector a task is, and whether it runs the queue, is read from
// the task's own output: the connector's start line.
type connectorStarts struct {
	order   []string          // tool_use ids, in the order the session ran them
	output  map[string]string // tool_use id → its output file
	taskUse map[string]string // background task id → tool_use id
	ended   map[string]bool   // tool_use ids whose task ended
}

func newConnectorStarts() *connectorStarts {
	return &connectorStarts{output: map[string]string{}, taskUse: map[string]string{}, ended: map[string]bool{}}
}

// What a transcript line has to hold to be worth decoding for a task.
var (
	connectorCallPrefilter         = []byte("connect")
	connectorBackgroundPrefilter   = []byte("run_in_background")
	connectorOutputPrefilter       = []byte("Output is being written to: ")
	connectorNotificationPrefilter = []byte("task-notification") // "<" may be written escaped
	connectorTaskStopPrefilter     = []byte(`"TaskStop"`)
	connectorKillShellPrefilter    = []byte(`"KillShell"`)
)

var (
	// A basecamp connect invocation in a command, its line continuations
	// joined first.
	connectorCall = regexp.MustCompile(`(?:^|[\s/;&|(])basecamp\s+connect(?:\s|$)`)
	// What Claude Code answers a background Bash call with.
	connectorBackgroundID     = regexp.MustCompile(`Command running in background with ID: ([A-Za-z0-9_-]+)`)
	connectorBackgroundOutput = regexp.MustCompile(`Output is being written to: (\S+?)\.?(?:\s|$)`)
	connectorNotifiedUse      = regexp.MustCompile(`<tool-use-id>([A-Za-z0-9_-]+)</tool-use-id>`)
)

// connectorRecord is the part of a transcript line a task lives in.
type connectorRecord struct {
	Type        string `json:"type"`
	IsSidechain bool   `json:"isSidechain"`
	Message     struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// connectorBlock is one content block of a record, as far as a task needs.
type connectorBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Text      string          `json:"text"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	Input     struct {
		Command         string `json:"command"`
		RunInBackground bool   `json:"run_in_background"`
		TaskID          string `json:"task_id"`
		ShellID         string `json:"shell_id"`
	} `json:"input"`
}

func (s *connectorStarts) read(line []byte) {
	call := bytes.Contains(line, connectorCallPrefilter) && bytes.Contains(line, connectorBackgroundPrefilter)
	stop := bytes.Contains(line, connectorTaskStopPrefilter) || bytes.Contains(line, connectorKillShellPrefilter)
	result := bytes.Contains(line, connectorOutputPrefilter)
	notified := bytes.Contains(line, connectorNotificationPrefilter)
	if !call && !stop && !result && !notified {
		return
	}
	var record connectorRecord
	if json.Unmarshal(line, &record) != nil || record.IsSidechain {
		return
	}
	switch record.Type {
	case "assistant":
		var blocks []connectorBlock
		if json.Unmarshal(record.Message.Content, &blocks) != nil {
			return
		}
		for _, b := range blocks {
			if b.Type != "tool_use" || b.ID == "" {
				continue
			}
			switch b.Name {
			case "Bash":
				command := strings.ReplaceAll(b.Input.Command, "\\\n", " ")
				if b.Input.RunInBackground && connectorCall.MatchString(command) {
					s.order = append(s.order, b.ID)
				}
			case "TaskStop", "KillShell":
				if use, ok := s.taskUse[b.Input.TaskID+b.Input.ShellID]; ok {
					s.ended[use] = true
				}
			}
		}
	case "user":
		var text string
		if json.Unmarshal(record.Message.Content, &text) == nil {
			s.notified(text)
			return
		}
		var blocks []connectorBlock
		if json.Unmarshal(record.Message.Content, &blocks) != nil {
			return
		}
		for _, b := range blocks {
			switch b.Type {
			case "text":
				s.notified(b.Text)
			case "tool_result":
				s.started(b.ToolUseID, blockText(b.Content))
			}
		}
	}
}

// started records what Claude Code answered a background call with: its
// task id and its output file.
func (s *connectorStarts) started(use, text string) {
	if use == "" {
		return
	}
	if m := connectorBackgroundOutput.FindStringSubmatch(text); m != nil {
		s.output[use] = m[1]
	}
	if m := connectorBackgroundID.FindStringSubmatch(text); m != nil {
		s.taskUse[m[1]] = use
	}
}

// notified records the end of each task a notification names.
func (s *connectorStarts) notified(text string) {
	if !strings.Contains(text, "<task-notification>") {
		return
	}
	for _, m := range connectorNotifiedUse.FindAllStringSubmatch(text, -1) {
		s.ended[m[1]] = true
	}
}

// blockText is a tool_result's content as text: a string, or its text
// blocks joined.
func blockText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []connectorBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// queueProfile is the profile of the connector this session started last
// and has not seen end, when that connector started with the session
// queue: its own start line says session_queue=true. A task with no start
// line (one still waiting for its token, or one refused because another
// connector holds the profile's lock) started no connector, so an earlier
// one may still be the session's. The last connector the session started,
// plain or with the queue, decides; any doubt is "".
func (s *connectorStarts) queueProfile() string {
	for i := len(s.order) - 1; i >= 0; i-- {
		use := s.order[i]
		path, ok := s.output[use]
		if !ok || s.ended[use] {
			continue
		}
		profile, queue, found := connectorStartLine(path)
		if !found {
			continue
		}
		if !queue {
			return ""
		}
		return profile
	}
	return ""
}

// connectorStartReadLimit bounds how much of a task's output the hook reads
// for the connector's start line, which comes before anything the
// connector hears.
const connectorStartReadLimit = 8 << 20

// The connector's start line, as its log handler writes it. A profile name
// is the alphabet setup accepts (setup.validProfile), any character first.
var (
	connectorStartProfile = regexp.MustCompile(` profile=([A-Za-z0-9_-]+)(?: |$)`)
	connectorStartQueue   = regexp.MustCompile(` session_queue=true(?: |$)`)
)

// connectorStartLine reads the first connector start line in a task's
// output file: the profile it runs as, and whether it runs the session
// queue. found is false for an output with no start line, or one that
// cannot be read.
func connectorStartLine(path string) (profile string, queue, found bool) {
	f, err := os.Open(path) //nolint:gosec // G304: an output file Claude Code named in the session's own transcript
	if err != nil {
		return "", false, false
	}
	defer f.Close()
	scanner := bufio.NewScanner(io.LimitReader(f, connectorStartReadLimit))
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "time=") || !strings.Contains(line, ` msg="connector: running" `) {
			continue
		}
		m := connectorStartProfile.FindStringSubmatch(line)
		if m == nil {
			return "", false, false
		}
		return m[1], connectorStartQueue.MatchString(line), true
	}
	return "", false, false
}

// connectorSkillDirIn returns the basecamp-connect directory a transcript
// line loads, or "". Only a user record's own text block counts: a tool
// result or a message that quotes a skill load is not one.
func connectorSkillDirIn(line []byte) string {
	var record transcriptRecord
	if json.Unmarshal(line, &record) != nil || record.Type != "user" || !record.IsMeta {
		return ""
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(record.Message.Content, &blocks) != nil {
		return ""
	}
	var dir string
	for _, block := range blocks {
		rest, ok := strings.CutPrefix(block.Text, skillLoadPrefix)
		if block.Type != "text" || !ok {
			continue
		}
		first, _, _ := strings.Cut(rest, "\n")
		first = strings.TrimSpace(first)
		// Both separators: the transcript holds the path native to the
		// machine that wrote it.
		if strings.HasSuffix(first, "/basecamp-connect") || strings.HasSuffix(first, `\basecamp-connect`) {
			dir = first
		}
	}
	return dir
}
