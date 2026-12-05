package harness

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRegisterAndFindAgent(t *testing.T) {
	resetRegistry()
	defer resetRegistry()

	RegisterAgent(AgentInfo{
		Name:   "Test Agent",
		ID:     "test",
		Detect: func() bool { return true },
	})

	found := FindAgent("test")
	require.NotNil(t, found)
	assert.Equal(t, "Test Agent", found.Name)
	assert.Equal(t, "test", found.ID)
}

func TestFindAgent_NotFound(t *testing.T) {
	resetRegistry()
	defer resetRegistry()

	assert.Nil(t, FindAgent("nonexistent"))
}

func TestDetectedAgents(t *testing.T) {
	resetRegistry()
	defer resetRegistry()

	RegisterAgent(AgentInfo{ID: "yes", Detect: func() bool { return true }})
	RegisterAgent(AgentInfo{ID: "no", Detect: func() bool { return false }})
	RegisterAgent(AgentInfo{ID: "also-yes", Detect: func() bool { return true }})

	detected := DetectedAgents()
	assert.Len(t, detected, 2)
	assert.Equal(t, "yes", detected[0].ID)
	assert.Equal(t, "also-yes", detected[1].ID)
}

func TestDetectedAgentsSkipsAgentMissingItsBinary(t *testing.T) {
	resetRegistry()
	defer resetRegistry()

	present := func() bool { return true }
	RegisterAgent(AgentInfo{ID: "plugin-gone", Detect: present, NeedsBinary: true, FindBinary: func() string { return "" }})
	RegisterAgent(AgentInfo{ID: "plugin-here", Detect: present, NeedsBinary: true, FindBinary: func() string { return "/bin/agent" }})
	RegisterAgent(AgentInfo{ID: "skill-only", Detect: present, FindBinary: func() string { return "" }})

	detected := DetectedAgents()
	ids := make([]string, 0, len(detected))
	for _, a := range detected {
		ids = append(ids, a.ID)
	}
	assert.Equal(t, []string{"plugin-here", "skill-only"}, ids)
}

// The ~/.local/bin fallback of a plugin agent's binary lookup is held to the
// PATH lookup's standard: something merely named claude or codex there is not
// the CLI, and must not count a leftover home as an agent to set up.
func TestPluginAgentFindBinaryFallbackRequiresExecutable(t *testing.T) {
	finders := map[string]func() string{"claude": FindClaudeBinary, "codex": FindCodexBinary}
	for name, find := range finders {
		t.Run(name, func(t *testing.T) {
			if name == "codex" {
				stubCodexLookPath(t, "", exec.ErrNotFound)
			}
			t.Run("directory", func(t *testing.T) {
				home := isolatePluginAgentHome(t)
				require.NoError(t, os.MkdirAll(filepath.Join(home, ".local", "bin", name), 0o755))
				assert.Empty(t, find())
			})
			t.Run("non-executable file", func(t *testing.T) {
				if runtime.GOOS == "windows" {
					t.Skip("Windows has no execute bit; the extension decides")
				}
				home := isolatePluginAgentHome(t)
				stub := filepath.Join(home, ".local", "bin", name)
				require.NoError(t, os.MkdirAll(filepath.Dir(stub), 0o755))
				require.NoError(t, os.WriteFile(stub, []byte("not a program"), 0o644))
				assert.Empty(t, find())
			})
			t.Run("executable", func(t *testing.T) {
				if runtime.GOOS == "windows" {
					t.Skip("Windows resolves the binary through PATHEXT")
				}
				home := isolatePluginAgentHome(t)
				stub := filepath.Join(home, ".local", "bin", name)
				require.NoError(t, os.MkdirAll(filepath.Dir(stub), 0o755))
				require.NoError(t, os.WriteFile(stub, []byte("#!/bin/sh\n"), 0o755)) //nolint:gosec // G306: test stub must be executable
				assert.Equal(t, stub, find())
			})
		})
	}
}

// isolatePluginAgentHome points the home directory and PATH at empty temp
// dirs, so only what a test puts there can be found.
func isolatePluginAgentHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PATH", filepath.Join(home, "empty-bin"))
	return home
}

func TestAllAgents(t *testing.T) {
	resetRegistry()
	defer resetRegistry()

	RegisterAgent(AgentInfo{ID: "a"})
	RegisterAgent(AgentInfo{ID: "b"})

	all := AllAgents()
	assert.Len(t, all, 2)
}

func TestDetectedAgents_Empty(t *testing.T) {
	resetRegistry()
	defer resetRegistry()

	assert.Empty(t, DetectedAgents())
}

func TestRegisterAgent_EmptyID(t *testing.T) {
	resetRegistry()
	defer resetRegistry()

	assert.Panics(t, func() {
		RegisterAgent(AgentInfo{Name: "Bad Agent"})
	})
}

func TestRegisterAgent_DuplicateID(t *testing.T) {
	resetRegistry()
	defer resetRegistry()

	RegisterAgent(AgentInfo{ID: "dup", Name: "First"})
	assert.Panics(t, func() {
		RegisterAgent(AgentInfo{ID: "dup", Name: "Second"})
	})
}

func TestClaudeAgentInfoWiring(t *testing.T) {
	// Verifies the Claude AgentInfo registration contract: DetectClaude and
	// check functions are correctly wired up.
	resetRegistry()
	defer resetRegistry()

	RegisterAgent(AgentInfo{
		Name:       "Claude Code",
		ID:         "claude",
		Detect:     DetectClaude,
		FindBinary: FindClaudeBinary,
		Checks:     func() []*StatusCheck { return []*StatusCheck{CheckClaudePlugin()} },
	})

	found := FindAgent("claude")
	require.NotNil(t, found)
	assert.Equal(t, "Claude Code", found.Name)
	assert.NotNil(t, found.Detect)
	assert.NotNil(t, found.FindBinary)
	assert.NotNil(t, found.Checks)
}
