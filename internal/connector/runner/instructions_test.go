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
// connector already gave it. Each name the preamble maps is checked against
// the skill as it ships, so a renamed section or command fails here rather
// than leaving the orchestrator a row about nothing.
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
	row := tableRow(t, preamble, "| The waiter (`basecamp connect next`)")
	for _, want := range []string{"`basecamp connect pending`", "`basecamp connect ack`", "`--except`", "*When the waiter exits*", "*After a compaction*", "Not yours", "never ack a request"} {
		assert.Contains(t, row, want)
	}
	start := tableRow(t, preamble, "| Start the connector in the background")
	for _, want := range []string{"`--session-queue`", "arm the waiter", "*With an older CLI*", "Never run a bare `basecamp connect -P agent`", "`[basecamp-request]`, once per event id"} {
		assert.Contains(t, start, want)
	}
	assert.Contains(t, tableRow(t, preamble, "| Stop the waiter and the connector"), "`basecamp connect stop -P agent`")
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
