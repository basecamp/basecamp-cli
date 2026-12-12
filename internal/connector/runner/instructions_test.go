package runner

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/skills"
)

// The orchestrator reads the skill a Claude Code session reads, so the
// preamble has to say which of its mechanisms are not the orchestrator's:
// the session queue above all, whose ack would close a request the
// connector already gave it. The names of the queue's mechanisms the
// preamble maps are checked against the skill as it ships, so a renamed
// section or command fails here rather than leaving the orchestrator a row
// about nothing.
func TestTheOrchestratorIsToldTheSessionQueueIsNotItsOwn(t *testing.T) {
	raw, err := skills.Connect.ReadFile("basecamp-connect/SKILL.md")
	require.NoError(t, err)
	skill := string(raw)

	for _, name := range []string{
		"basecamp connect -P '<profile>' --session-queue",
		"basecamp connect next -P '<profile>' --wait",
		"basecamp connect pending -P '<profile>'",
		"basecamp connect ack -P '<profile>' <event_id>",
		"`--except`",
		"\n## When the waiter exits\n",
		"\n## After a compaction\n",
		"\n## With an older CLI\n",
		"\n## Without this session\n",
	} {
		assert.Contains(t, skill, name, "the skill still names what the preamble maps")
	}

	text := orchestratorInstructions(skill, instructionValues{Profile: "agent", Quoted: "agent", OrchestratorDoc: "/s/orchestrator.md", ConnectorLog: "/s/connector.ndjson", Home: "/home/me"})
	preamble, _, ok := strings.Cut(text, "<basecamp-connect-skill>")
	require.True(t, ok)
	// What the orchestrator is told to do is the right-hand column: the
	// left one names the skill's own mechanisms, next and pending among
	// them, so a prohibition is looked for only where it is written.
	left, right := tableCells(t, preamble, "| The waiter (`basecamp connect next`)")
	for _, want := range []string{"`basecamp connect pending`", "`basecamp connect ack`", "`--except`", "*When the waiter exits*", "*After a compaction*"} {
		assert.Contains(t, left, want)
	}
	for _, want := range []string{"Not yours", "Never run `next`, `pending` or `ack`", "never ack a request"} {
		assert.Contains(t, right, want)
	}
	left, right = tableCells(t, preamble, "| Start the connector in the background")
	for _, want := range []string{"`--session-queue`", "arm the waiter", "*With an older CLI*"} {
		assert.Contains(t, left, want)
	}
	for _, want := range []string{"Already done, and not yours to do", "Never run a bare `basecamp connect -P agent`", "`[basecamp-request]`, once per event id"} {
		assert.Contains(t, right, want)
	}
	left, right = tableCells(t, preamble, "| Stop the waiter and the connector")
	assert.Contains(t, left, "start it again after a setup change", "the skill's restart is mapped as well as its stop")
	assert.Contains(t, right, "`basecamp connect stop -P agent`")
	assert.Contains(t, right, "`basecamp connect restart -P agent`")
}

// tableCells is the two cells of the preamble's table row that starts with
// prefix: what the skill says, and what replaces it here.
func tableCells(t *testing.T, text, prefix string) (left, right string) {
	t.Helper()
	cells := strings.Split(strings.Trim(tableRow(t, text, prefix), "| "), " | ")
	require.Len(t, cells, 2, "a row of two cells")
	return cells[0], cells[1]
}

// tableRow is the line of the preamble's table that starts with prefix.
func tableRow(t *testing.T, text, prefix string) string {
	t.Helper()
	for line := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	require.Failf(t, "no row", "the preamble has no row starting %q", prefix)
	return ""
}
