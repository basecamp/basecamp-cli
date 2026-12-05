package commands

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

// nudgeOutput runs printAgentNudge against a non-styled renderer and returns
// the plain text written for the login hint.
func nudgeOutput(t *testing.T) string {
	t.Helper()
	buf := &bytes.Buffer{}
	printAgentNudge(buf, output.NewRenderer(io.Discard, false))
	return buf.String()
}

// TestPrintAgentNudgeNoneDetected: no detected agent → no nudge.
func TestPrintAgentNudgeNoneDetected(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", filepath.Join(home, "empty-bin"))

	assert.Empty(t, nudgeOutput(t))
}

// TestPrintAgentNudgeSingle: one detected-unhealthy agent → its `setup <id>`.
func TestPrintAgentNudgeSingle(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", filepath.Join(home, "empty-bin"))
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".codex"), 0o755))
	stubAgentBinaries(t, home, "codex")

	out := nudgeOutput(t)

	assert.Contains(t, out, "Codex detected")
	assert.Contains(t, out, "basecamp setup codex")
	assert.NotContains(t, out, "basecamp setup claude")
}

// TestPrintAgentNudgeIgnoresLeftoverHome: a Codex home with no Codex binary is
// not an agent to set up, so login says nothing about it.
func TestPrintAgentNudgeIgnoresLeftoverHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", filepath.Join(home, "empty-bin"))
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".codex"), 0o755))

	assert.Empty(t, nudgeOutput(t))
}

// TestPrintAgentNudgeMultiple: ≥2 detected-unhealthy → every choice printed
// directly (never Claude-first, never routed to `setup agents`).
func TestPrintAgentNudgeMultiple(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", filepath.Join(home, "empty-bin"))
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".claude"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".codex"), 0o755))
	stubAgentBinaries(t, home, "claude", "codex")

	out := nudgeOutput(t)

	assert.Contains(t, out, "Multiple coding agents detected")
	assert.Contains(t, out, "basecamp setup claude")
	assert.Contains(t, out, "basecamp setup codex")
	assert.NotContains(t, out, "basecamp setup agents")
}
