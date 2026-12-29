package harness

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/version"
)

func TestClaudeConfigDirUsesAbsoluteOverrideWithoutHome(t *testing.T) {
	configured := filepath.Join(t.TempDir(), "claude-config")
	t.Setenv("HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", configured)

	got, err := ClaudeConfigDir()
	require.NoError(t, err)
	assert.Equal(t, configured, got)
}

func TestClaudeConfigDirPreservesWhitespaceInOverride(t *testing.T) {
	configured := filepath.Join(t.TempDir(), "claude config ")
	t.Setenv("CLAUDE_CONFIG_DIR", configured)

	got, err := ClaudeConfigDir()
	require.NoError(t, err)
	assert.Equal(t, configured, got)
}

func TestClaudeConfigDirRejectsRelativeHome(t *testing.T) {
	t.Setenv("HOME", "relative-home")
	t.Setenv("USERPROFILE", "relative-home")
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	_, err := ClaudeConfigDir()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "home directory: path must be absolute")
}

func TestClaudeChecksReportConfigError(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "relative")

	plugin := CheckClaudePlugin()
	assert.Equal(t, "warn", plugin.Status)
	assert.Contains(t, plugin.Message, "CLAUDE_CONFIG_DIR must be an absolute path")
	assert.Contains(t, plugin.Message, `~/ or ~\`)

	skill := CheckClaudeSkillLink(t.Context())
	assert.Equal(t, "warn", skill.Status)
	assert.Contains(t, skill.Message, "CLAUDE_CONFIG_DIR must be an absolute path")
}

func TestPluginInstalled_ArrayFormat(t *testing.T) {
	data := []byte(`[{"name": "basecamp-cli", "version": "1.0.0"}]`)
	assert.True(t, pluginInstalled(data))
}

func TestPluginInstalled_ArrayFormat_StaleMarketplace(t *testing.T) {
	// basecamp@basecamp is a stale marketplace — should not count as installed
	data := []byte(`[{"package": "basecamp@basecamp", "version": "1.0.0"}]`)
	assert.False(t, pluginInstalled(data))
}

func TestPluginInstalled_ArrayFormat_NotFound(t *testing.T) {
	data := []byte(`[{"name": "other-plugin", "version": "1.0.0"}]`)
	assert.False(t, pluginInstalled(data))
}

func TestPluginInstalled_MapFormat_StaleMarketplace(t *testing.T) {
	// basecamp@basecamp is a stale marketplace — should not count as installed
	data := []byte(`{"basecamp@basecamp": {"version": "1.0.0"}}`)
	assert.False(t, pluginInstalled(data))
}

func TestPluginInstalled_MapFormat_Simple(t *testing.T) {
	data := []byte(`{"basecamp-cli": {"version": "1.0.0"}}`)
	assert.True(t, pluginInstalled(data))
}

func TestPluginInstalled_MapFormat_NotFound(t *testing.T) {
	data := []byte(`{"other-plugin": {"version": "1.0.0"}}`)
	assert.False(t, pluginInstalled(data))
}

func TestPluginInstalled_EmptyArray(t *testing.T) {
	data := []byte(`[]`)
	assert.False(t, pluginInstalled(data))
}

func TestPluginInstalled_EmptyObject(t *testing.T) {
	data := []byte(`{}`)
	assert.False(t, pluginInstalled(data))
}

func TestPluginInstalled_InvalidJSON(t *testing.T) {
	data := []byte(`not json`)
	assert.False(t, pluginInstalled(data))
}

func TestPluginInstalled_EmptyData(t *testing.T) {
	data := []byte(``)
	assert.False(t, pluginInstalled(data))
}

func TestPluginInstalled_V2Envelope_StaleMarketplace(t *testing.T) {
	// basecamp@basecamp is a stale marketplace — should not count as installed
	data := []byte(`{"version":2,"plugins":{"basecamp@basecamp":[{"scope":"user","version":"0.1.0"}]}}`)
	assert.False(t, pluginInstalled(data))
}

func TestPluginInstalled_V2Envelope_AltMarketplace(t *testing.T) {
	data := []byte(`{"version":2,"plugins":{"basecamp-cli@37signals":[{"scope":"user","version":"0.1.0"}]}}`)
	assert.True(t, pluginInstalled(data))
}

func TestPluginInstalled_V2Envelope_NotFound(t *testing.T) {
	data := []byte(`{"version":2,"plugins":{"other-plugin@marketplace":[{"scope":"user","version":"1.0.0"}]}}`)
	assert.False(t, pluginInstalled(data))
}

func TestPluginInstalled_V2Envelope_EmptyPlugins(t *testing.T) {
	data := []byte(`{"version":2,"plugins":{}}`)
	assert.False(t, pluginInstalled(data))
}

func TestPluginInstalled_ArrayFormat_AltMarketplace(t *testing.T) {
	data := []byte(`[{"package": "basecamp-cli@37signals", "version": "0.1.0"}]`)
	assert.True(t, pluginInstalled(data))
}

func TestPluginInstalled_MapFormat_AltMarketplace(t *testing.T) {
	data := []byte(`{"basecamp-cli@37signals": {"version": "0.1.0"}}`)
	assert.True(t, pluginInstalled(data))
}

func TestCheckClaudeSkillLink_Missing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	assert.NoError(t, os.MkdirAll(filepath.Join(home, ".claude"), 0o755))

	check := CheckClaudeSkillLink(t.Context())
	assert.Equal(t, "fail", check.Status)
	assert.Equal(t, "Claude Code Skill", check.Name)
}

func TestCheckClaudeSkillLink_Present(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	skillDir := filepath.Join(home, ".claude", "skills", "basecamp")
	assert.NoError(t, os.MkdirAll(skillDir, 0o755))
	assert.NoError(t, os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("test"), 0o644))

	check := CheckClaudeSkillLink(t.Context())
	assert.Equal(t, "pass", check.Status)
}

func TestCheckClaudeSkillLink_BrokenSymlink(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	symlinkDir := filepath.Join(home, ".claude", "skills")
	assert.NoError(t, os.MkdirAll(symlinkDir, 0o755))
	// Create a symlink pointing to nowhere
	assert.NoError(t, os.Symlink("/nonexistent/path", filepath.Join(symlinkDir, "basecamp")))

	check := CheckClaudeSkillLink(t.Context())
	assert.Equal(t, "fail", check.Status)
}

// installPluginWithSkill records the plugin as installed, puts a claude binary
// on PATH, and has `claude plugin list --json` answer with one entry for the
// plugin. It returns the home directory and the plugin's files.
func installPluginWithSkill(t *testing.T, enabled bool) (home, installPath string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "")
	installPath = filepath.Join(home, ".claude", "plugins", "cache", "37signals", "basecamp-cli", "0.35.0")
	skillDir := filepath.Join(installPath, "skills", "basecamp")
	require.NoError(t, os.MkdirAll(skillDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("test"), 0o644))
	writeInstalledPlugins(t, home, `{"version":2,"plugins":{"basecamp-cli@37signals":[{"scope":"user"}]}}`)

	binDir := filepath.Join(home, ".local", "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(binDir, "claude"), nil, 0o755)) //nolint:gosec // G306: test binary

	listed, err := json.Marshal([]map[string]any{
		{"id": "other@market", "enabled": true, "installPath": installPath},
		{"id": ClaudeExpectedPluginKey, "enabled": enabled, "installPath": installPath},
	})
	require.NoError(t, err)
	stubClaudeCommand(t, listed, nil)
	return home, installPath
}

func stubClaudeCommand(t *testing.T, data []byte, err error) {
	t.Helper()
	original := runClaudeCommand
	t.Cleanup(func() { runClaudeCommand = original })
	runClaudeCommand = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		assert.Equal(t, []string{"plugin", "list", "--json"}, args)
		return data, err
	}
}

func TestCheckClaudeSkillLink_ProvidedByPlugin(t *testing.T) {
	home, _ := installPluginWithSkill(t, true)

	check := CheckClaudeSkillLink(t.Context())
	assert.Equal(t, "pass", check.Status)
	assert.Equal(t, "Provided by the plugin", check.Message)

	// A broken link beside the plugin takes nothing away from it.
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".claude", "skills"), 0o755))
	require.NoError(t, os.Symlink("/nonexistent/path", filepath.Join(home, ".claude", "skills", "basecamp")))
	assert.Equal(t, "pass", CheckClaudeSkillLink(t.Context()).Status)
}

func TestCheckClaudeSkillLink_PluginDisabled(t *testing.T) {
	installPluginWithSkill(t, false)

	assert.Equal(t, "fail", CheckClaudeSkillLink(t.Context()).Status)
}

func TestCheckClaudeSkillLink_PluginFilesMissing(t *testing.T) {
	_, installPath := installPluginWithSkill(t, true)
	require.NoError(t, os.RemoveAll(installPath))

	assert.Equal(t, "fail", CheckClaudeSkillLink(t.Context()).Status)
}

func TestCheckClaudeSkillLink_CannotAskClaude(t *testing.T) {
	home, _ := installPluginWithSkill(t, true)

	stubClaudeCommand(t, nil, errors.New("boom"))
	assert.Equal(t, "warn", CheckClaudeSkillLink(t.Context()).Status)

	stubClaudeCommand(t, []byte("not json"), nil)
	assert.Equal(t, "warn", CheckClaudeSkillLink(t.Context()).Status)

	require.NoError(t, os.Remove(filepath.Join(home, ".local", "bin", "claude")))
	assert.Equal(t, "warn", CheckClaudeSkillLink(t.Context()).Status)
}

func TestDetectClaude_DirOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	// Ensure claude is not on PATH in this test
	t.Setenv("PATH", home) // empty directory, no binaries

	assert.False(t, DetectClaude(), "no ~/.claude and no binary should return false")

	// Create ~/.claude dir
	assert.NoError(t, os.MkdirAll(filepath.Join(home, ".claude"), 0o755))
	assert.True(t, DetectClaude(), "~/.claude dir should make DetectClaude true")
}

func TestDetectClaude_BinaryOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	// No ~/.claude dir, but create a fake claude binary on PATH
	binDir := filepath.Join(home, "bin")
	assert.NoError(t, os.MkdirAll(binDir, 0o755))
	fakeBinary := filepath.Join(binDir, "claude")
	assert.NoError(t, os.WriteFile(fakeBinary, []byte("#!/bin/sh\n"), 0o755)) //nolint:gosec // G306: test helper
	t.Setenv("PATH", binDir)

	assert.True(t, DetectClaude(), "claude binary on PATH should make DetectClaude true")
}

func TestStalePluginKeys_V2_StaleOnly(t *testing.T) {
	data := []byte(`{"version":2,"plugins":{"basecamp@basecamp":[{"scope":"user"}]}}`)
	assert.Equal(t, []StalePlugin{{Key: "basecamp@basecamp", Scopes: []string{"user"}}}, stalePluginKeys(data))
}

func TestStalePluginKeys_V2_Mixed(t *testing.T) {
	data := []byte(`{"version":2,"plugins":{"basecamp-cli@37signals":[{"scope":"user"}],"basecamp@basecamp":[{"scope":"user"}]}}`)
	plugins := stalePluginKeys(data)
	assert.Equal(t, []StalePlugin{{Key: "basecamp@basecamp", Scopes: []string{"user"}}}, plugins)
}

func TestStalePluginKeys_V2_CorrectOnly(t *testing.T) {
	data := []byte(`{"version":2,"plugins":{"basecamp-cli@37signals":[{"scope":"user"}]}}`)
	assert.Empty(t, stalePluginKeys(data))
}

func TestStalePluginKeys_V1_Stale(t *testing.T) {
	data := []byte(`{"basecamp@basecamp":{"version":"1.0.0"}}`)
	assert.Equal(t, []StalePlugin{{Key: "basecamp@basecamp"}}, stalePluginKeys(data))
}

func TestStalePluginKeys_V1_Correct(t *testing.T) {
	data := []byte(`{"basecamp-cli@37signals":{"version":"1.0.0"}}`)
	assert.Empty(t, stalePluginKeys(data))
}

func TestStalePluginKeys_BareKey(t *testing.T) {
	// Bare "basecamp" key (no marketplace) is not stale — it's legacy
	data := []byte(`{"basecamp":{"version":"1.0.0"}}`)
	assert.Empty(t, stalePluginKeys(data))
}

func TestStalePluginKeys_ArrayFormat_Stale(t *testing.T) {
	data := []byte(`[{"package":"basecamp@basecamp","version":"1.0.0"},{"package":"basecamp-cli@37signals","version":"0.1.0"}]`)
	assert.Equal(t, []StalePlugin{{Key: "basecamp@basecamp"}}, stalePluginKeys(data))
}

func TestStalePluginKeys_ArrayFormat_NoneStale(t *testing.T) {
	data := []byte(`[{"name":"basecamp","version":"1.0.0"}]`)
	assert.Empty(t, stalePluginKeys(data))
}

func TestStalePluginKeys_Empty(t *testing.T) {
	assert.Empty(t, stalePluginKeys([]byte(`{}`)))
	assert.Empty(t, stalePluginKeys([]byte(`[]`)))
	assert.Empty(t, stalePluginKeys([]byte(`not json`)))
}

func TestStalePluginKeys_V2_MultiScope(t *testing.T) {
	data := []byte(`{"version":2,"plugins":{"basecamp@basecamp":[{"scope":"user","version":"0.1.0"},{"scope":"project","version":"0.1.0"}]}}`)
	plugins := stalePluginKeys(data)
	require.Len(t, plugins, 1)
	assert.Equal(t, "basecamp@basecamp", plugins[0].Key)
	assert.Equal(t, []string{"user", "project"}, plugins[0].Scopes)
}

func TestStalePluginKeys_ArrayFormat_WithScope(t *testing.T) {
	data := []byte(`[{"package":"basecamp@basecamp","scope":"user","version":"1.0.0"}]`)
	plugins := stalePluginKeys(data)
	require.Len(t, plugins, 1)
	assert.Equal(t, "basecamp@basecamp", plugins[0].Key)
	assert.Equal(t, []string{"user"}, plugins[0].Scopes)
}

func TestIsStalePluginKey(t *testing.T) {
	assert.True(t, isStalePluginKey("basecamp@basecamp"))
	assert.False(t, isStalePluginKey("basecamp@old-marketplace"))
	assert.False(t, isStalePluginKey("basecamp-cli@37signals"))
	assert.False(t, isStalePluginKey("basecamp"))
	assert.False(t, isStalePluginKey("other@basecamp"))
}

func TestInstalledPluginVersion_V2(t *testing.T) {
	data := []byte(`{"version":2,"plugins":{"basecamp-cli@37signals":[{"scope":"user","version":"1.2.3"}]}}`)
	assert.Equal(t, "1.2.3", installedPluginVersion(data))
}

func TestInstalledPluginVersion_V2_BareKey(t *testing.T) {
	data := []byte(`{"version":2,"plugins":{"basecamp-cli":[{"scope":"user","version":"0.5.0"}]}}`)
	assert.Equal(t, "0.5.0", installedPluginVersion(data))
}

func TestInstalledPluginVersion_V2_NotFound(t *testing.T) {
	data := []byte(`{"version":2,"plugins":{"other@marketplace":[{"scope":"user","version":"1.0.0"}]}}`)
	assert.Equal(t, "", installedPluginVersion(data))
}

func TestInstalledPluginVersion_Array(t *testing.T) {
	data := []byte(`[{"name":"basecamp-cli@37signals","version":"2.0.0"}]`)
	assert.Equal(t, "2.0.0", installedPluginVersion(data))
}

func TestInstalledPluginVersion_Array_NotFound(t *testing.T) {
	data := []byte(`[{"name":"other-plugin","version":"1.0.0"}]`)
	assert.Equal(t, "", installedPluginVersion(data))
}

func TestInstalledPluginVersion_V1FlatMap(t *testing.T) {
	data := []byte(`{"basecamp-cli@37signals":{"version":"1.0.0"}}`)
	assert.Equal(t, "1.0.0", installedPluginVersion(data))
}

func TestInstalledPluginVersion_Empty(t *testing.T) {
	assert.Equal(t, "", installedPluginVersion([]byte(`{}`)))
	assert.Equal(t, "", installedPluginVersion([]byte(`[]`)))
	assert.Equal(t, "", installedPluginVersion([]byte(`invalid`)))
}

func TestCheckClaudePluginVersion_UpToDate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	origVersion := version.Version
	version.Version = "1.5.0"
	defer func() { version.Version = origVersion }()

	pluginsDir := filepath.Join(home, ".claude", "plugins")
	require.NoError(t, os.MkdirAll(pluginsDir, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(pluginsDir, "installed_plugins.json"),
		[]byte(`{"version":2,"plugins":{"basecamp-cli@37signals":[{"scope":"user","version":"1.5.0"}]}}`),
		0o644,
	))

	check := CheckClaudePluginVersion()
	assert.Equal(t, "pass", check.Status)
	assert.Contains(t, check.Message, "1.5.0")
}

func TestCheckClaudePluginVersion_Outdated(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	origVersion := version.Version
	version.Version = "2.0.0"
	defer func() { version.Version = origVersion }()

	pluginsDir := filepath.Join(home, ".claude", "plugins")
	require.NoError(t, os.MkdirAll(pluginsDir, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(pluginsDir, "installed_plugins.json"),
		[]byte(`{"version":2,"plugins":{"basecamp-cli@37signals":[{"scope":"user","version":"0.1.0"}]}}`),
		0o644,
	))

	check := CheckClaudePluginVersion()
	assert.Equal(t, "warn", check.Status)
	assert.Contains(t, check.Message, "0.1.0")
	assert.Contains(t, check.Message, "2.0.0")
	assert.Contains(t, check.Hint, "Run: claude plugin update basecamp-cli@37signals, then restart Claude Code")
	assert.Contains(t, check.Hint, "auto-update")
}

func TestCheckClaudePluginVersion_CLIOlderThanPlugin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	origVersion := version.Version
	version.Version = "0.11.0"
	defer func() { version.Version = origVersion }()

	pluginsDir := filepath.Join(home, ".claude", "plugins")
	require.NoError(t, os.MkdirAll(pluginsDir, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(pluginsDir, "installed_plugins.json"),
		[]byte(`{"version":2,"plugins":{"basecamp-cli@37signals":[{"scope":"user","version":"0.13.0"}]}}`),
		0o644,
	))

	check := CheckClaudePluginVersion()
	assert.Equal(t, "warn", check.Status)
	assert.Equal(t, "Run: basecamp upgrade", check.Hint)
}

func TestPluginVersionMismatchHint(t *testing.T) {
	update := "Run: claude plugin update basecamp-cli@37signals, then restart Claude Code. To keep it current: " + AutoUpdateHint
	assert.Equal(t, update, PluginVersionMismatchHint("0.7.2", "0.13.0"))
	assert.Equal(t, update, PluginVersionMismatchHint("v0.12.9", "0.13.0"))
	assert.Equal(t, "Run: basecamp upgrade", PluginVersionMismatchHint("0.13.0", "0.11.0"))
	assert.Equal(t, AutoUpdateHint, PluginVersionMismatchHint("not-a-version", "0.13.0"))
}

func TestCheckClaudePluginVersion_DevBuild(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	origVersion := version.Version
	version.Version = "dev"
	defer func() { version.Version = origVersion }()

	pluginsDir := filepath.Join(home, ".claude", "plugins")
	require.NoError(t, os.MkdirAll(pluginsDir, 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(pluginsDir, "installed_plugins.json"),
		[]byte(`{"version":2,"plugins":{"basecamp-cli@37signals":[{"scope":"user","version":"0.1.0"}]}}`),
		0o644,
	))

	check := CheckClaudePluginVersion()
	assert.Equal(t, "pass", check.Status)
	assert.Contains(t, check.Message, "dev build")
}

func TestCheckClaudePluginVersion_NoFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	check := CheckClaudePluginVersion()
	assert.Equal(t, "pass", check.Status)
	assert.Contains(t, check.Message, "not tracked")
}

func TestIsStalePluginKey_LegacyName(t *testing.T) {
	assert.True(t, isStalePluginKey("basecamp@37signals"))
	assert.False(t, isStalePluginKey("basecamp-cli@37signals"))
}

// The pre-rename key is removed by key at every scope it was installed in,
// whatever the file format.
func TestStalePluginKeys_LegacyName(t *testing.T) {
	data := []byte(`{"version":2,"plugins":{"basecamp@37signals":[{"scope":"user"},{"scope":"project","projectPath":"/x"}],"basecamp-cli@37signals":[{"scope":"user"}]}}`)
	assert.Equal(t, []StalePlugin{{Key: "basecamp@37signals", Scopes: []string{"user", "project"}}}, stalePluginKeys(data))
	assert.Equal(t, []StalePlugin{{Key: "basecamp@37signals"}}, stalePluginKeys([]byte(`{"basecamp@37signals":{"version":"0.11.0"}}`)))
}

func writeInstalledPlugins(t *testing.T, home, data string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".claude", "plugins"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".claude", "plugins", "installed_plugins.json"), []byte(data), 0o644))
}

func TestCheckClaudePlugin_LegacyNameOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeInstalledPlugins(t, home, `{"version":2,"plugins":{"basecamp@37signals":[{"scope":"user","version":"0.11.0"}]}}`)

	check := CheckClaudePlugin()
	assert.Equal(t, "fail", check.Status)
	assert.Contains(t, check.Message, "old name basecamp@37signals")
	assert.Contains(t, check.Hint, "basecamp setup claude")
}

func TestCheckClaudePlugin_BothInstalledWarns(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeInstalledPlugins(t, home, `{"version":2,"plugins":{"basecamp-cli@37signals":[{"scope":"user","version":"0.12.0"}],"basecamp@37signals":[{"scope":"user","version":"0.11.0"}]}}`)

	check := CheckClaudePlugin()
	assert.Equal(t, "warn", check.Status)
	assert.Contains(t, check.Message, "old basecamp@37signals copy")
}

func withInstalledPlugins(t *testing.T, body string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeInstalledPlugins(t, home, body)
}

func TestPluginUpdateNotice_LegacyKeyBehindCLI(t *testing.T) {
	withInstalledPlugins(t, `{"version":2,"plugins":{"basecamp@37signals":[{"scope":"user","version":"0.7.2"}]}}`)

	notice := PluginUpdateNotice("0.13.0")
	assert.Contains(t, notice, "plugin 0.7.2, CLI 0.13.0")
	assert.Contains(t, notice, "Run: basecamp setup claude")
}

func TestPluginUpdateNotice_LegacyKeyInEveryFormat(t *testing.T) {
	for name, body := range map[string]string{
		"array":   `[{"name":"basecamp@37signals","version":"0.7.2"}]`,
		"v1 map":  `{"basecamp@37signals":{"version":"0.7.2"}}`,
		"package": `[{"package":"basecamp@37signals","scope":"user","version":"0.7.2"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			withInstalledPlugins(t, body)
			assert.Contains(t, PluginUpdateNotice("0.13.0"), "Run: basecamp setup claude")
		})
	}
}

func TestPluginUpdateNotice_LegacyKeyAtAnyVersion(t *testing.T) {
	for name, body := range map[string]string{
		"legacy only, current version": `{"version":2,"plugins":{"basecamp@37signals":[{"scope":"user","version":"0.13.0"}]}}`,
		"both keys, current matches":   `{"version":2,"plugins":{"basecamp-cli@37signals":[{"scope":"user","version":"0.13.0"}],"basecamp@37signals":[{"scope":"user","version":"0.7.2"}]}}`,
		"legacy without a version":     `{"version":2,"plugins":{"basecamp@37signals":[{"scope":"user"}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			withInstalledPlugins(t, body)
			assert.Contains(t, PluginUpdateNotice("0.13.0"), "Run: basecamp setup claude")
		})
	}
}

func TestPluginUpdateNotice_PluginBehindCLI(t *testing.T) {
	withInstalledPlugins(t, `{"version":2,"plugins":{"basecamp-cli@37signals":[{"scope":"user","version":"0.12.0"}]}}`)

	assert.Contains(t, PluginUpdateNotice("0.13.0"), "claude plugin update basecamp-cli@37signals, then restart Claude Code")
}

func TestPluginUpdateNotice_SameVersionSpelledDifferently(t *testing.T) {
	withInstalledPlugins(t, `{"version":2,"plugins":{"basecamp-cli@37signals":[{"scope":"user","version":"v0.13.0"}]}}`)

	assert.Empty(t, PluginUpdateNotice("0.13.0"))
}

func TestPluginUpdateNotice_DevBuildAndNoPlugin(t *testing.T) {
	withInstalledPlugins(t, `{"version":2,"plugins":{}}`)
	assert.Empty(t, PluginUpdateNotice("0.13.0"))

	withInstalledPlugins(t, `{"version":2,"plugins":{"basecamp-cli@37signals":[{"scope":"user","version":"0.1.0"}]}}`)
	assert.Empty(t, PluginUpdateNotice("dev"))
}

func TestCheckClaudePluginVersion_SameVersionSpelledDifferently(t *testing.T) {
	withInstalledPlugins(t, `{"version":2,"plugins":{"basecamp-cli@37signals":[{"scope":"user","version":"v1.5.0"}]}}`)
	origVersion := version.Version
	version.Version = "1.5.0"
	defer func() { version.Version = origVersion }()

	assert.Equal(t, "pass", CheckClaudePluginVersion().Status)
}
