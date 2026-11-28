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
// A session that started its connector with --session-queue, for a profile
// whose connector answers on the queue's socket now, is told what that flow
// needs after a compaction: the queue, not its memory, says which requests it
// still holds. Every other session, an older skill's included, gets the text
// it always has, word for word.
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

// The connector start the skill runs for the session queue, as a Bash
// command in the transcript: basecamp connect, then --session-queue and the
// profile among its words, before anything that ends the command.
var (
	connectorQueueStart   = regexp.MustCompile(`(?:^|[\s/;&|(])basecamp\s+connect\s[^;&|\n]*`)
	connectorQueueFlag    = regexp.MustCompile(`\s--session-queue(?:\s|$)`)
	connectorQueueProfile = regexp.MustCompile(`\s(?:-P|--profile)[ =](?:'([a-zA-Z0-9][a-zA-Z0-9_-]*)'|"([a-zA-Z0-9][a-zA-Z0-9_-]*)"|([a-zA-Z0-9][a-zA-Z0-9_-]*))(?:\s|$)`)
)

// scanConnectorTranscript returns the directory of the last basecamp-connect
// skill load in the transcript, or "" for none or an unreadable transcript,
// and the profile of the last session-queue connector the session started,
// or "". Transcripts of long-lived sessions run to hundreds of megabytes, so
// it streams them a line at a time.
func scanConnectorTranscript(path string) (dir, queueProfile string) {
	f, err := os.Open(path) //nolint:gosec // G304: the transcript path Claude Code hands its own hook
	if err != nil {
		return "", ""
	}
	defer f.Close()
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
		if bytes.Contains(line, connectorQueuePrefilter) {
			if found := connectorQueueProfileIn(line); found != "" {
				queueProfile = found
			}
		}
		if err == io.EOF {
			return dir, queueProfile
		}
		if err != nil {
			return "", ""
		}
	}
}

// connectorQueuePrefilter skips decoding transcript lines that can't hold a
// session-queue start.
var connectorQueuePrefilter = []byte("--session-queue")

// connectorQueueProfileIn returns the profile a Bash command in an assistant
// transcript line starts a session-queue connector for, or "". Only the
// session's own tool call counts: a skill load or a tool result that quotes
// the command is not one.
func connectorQueueProfileIn(line []byte) string {
	var record transcriptRecord
	if json.Unmarshal(line, &record) != nil || record.Type != "assistant" {
		return ""
	}
	var blocks []struct {
		Type  string `json:"type"`
		Name  string `json:"name"`
		Input struct {
			Command string `json:"command"`
		} `json:"input"`
	}
	if json.Unmarshal(record.Message.Content, &blocks) != nil {
		return ""
	}
	var profile string
	for _, block := range blocks {
		if block.Type != "tool_use" || block.Name != "Bash" {
			continue
		}
		for _, start := range connectorQueueStart.FindAllString(block.Input.Command, -1) {
			if !connectorQueueFlag.MatchString(start) {
				continue
			}
			// The last -P wins, as it does for the CLI; one name in its
			// quotes, or bare.
			if m := connectorQueueProfile.FindAllStringSubmatch(start, -1); len(m) > 0 {
				last := m[len(m)-1]
				profile = last[1] + last[2] + last[3]
			}
		}
	}
	return profile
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
