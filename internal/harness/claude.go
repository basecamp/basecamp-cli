package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/mod/semver"

	"github.com/basecamp/basecamp-cli/internal/version"
)

func init() {
	RegisterAgent(AgentInfo{
		Name:       "Claude Code",
		ID:         "claude",
		Detect:     DetectClaude,
		FindBinary: FindClaudeBinary,
		Checks:     claudeChecks,
		Diagnostics: func(_ context.Context) []*StatusCheck {
			return append(claudeChecks(), CheckClaudePluginVersion())
		},
	})
}

func claudeChecks() []*StatusCheck {
	checks := []*StatusCheck{CheckClaudePlugin()}
	// Only check the skill link if ~/.claude exists (i.e. Claude is dir-detected)
	home, err := os.UserHomeDir()
	if err == nil {
		if info, statErr := os.Stat(filepath.Join(home, ".claude")); statErr == nil && info.IsDir() {
			checks = append(checks, CheckClaudeSkillLink())
		}
	}
	return checks
}

// ClaudeMarketplaceSource is the marketplace repository for the Basecamp plugin.
// Migrating from basecamp/basecamp-cli → basecamp/claude-plugins.
const ClaudeMarketplaceSource = "basecamp/claude-plugins"

// ClaudePluginName is the plugin identifier to install. It was "basecamp"
// until that name was set aside for the hosted-connector plugin; see
// ClaudeLegacyPluginKey.
const ClaudePluginName = "basecamp-cli"

// ClaudeMarketplaceName is the marketplace name as it appears in plugin keys.
const ClaudeMarketplaceName = "37signals"

// ClaudeExpectedPluginKey is the fully-qualified key for a correctly installed plugin.
const ClaudeExpectedPluginKey = ClaudePluginName + "@" + ClaudeMarketplaceName

// ClaudeLegacyPluginKey is the key this plugin was installed under before the
// rename. During the migration window the 37signals marketplace lists
// "basecamp" only as a deprecated alias of basecamp-cli with the same source,
// so an install under this key is always this CLI's pre-rename plugin and
// setup removes it by key, like any stale entry.
//
// The marketplace may later list the hosted Basecamp connector as "basecamp"
// again. That step has to wait until this key is no longer treated as stale
// here (isStalePluginKey); otherwise setup would uninstall the connector.
const ClaudeLegacyPluginKey = LegacyPluginName + "@" + ClaudeMarketplaceName

// LegacyPluginName is the plugin's pre-rename name.
const LegacyPluginName = "basecamp"

// DetectClaude returns true if Claude Code is installed.
// Checks ~/.claude/ directory first, then falls back to binary on PATH.
func DetectClaude() bool {
	home, err := os.UserHomeDir()
	if err == nil {
		home = filepath.Clean(home)
		info, statErr := os.Stat(filepath.Join(home, ".claude"))
		if statErr == nil && info.IsDir() {
			return true
		}
	}
	return FindClaudeBinary() != ""
}

// IsPluginNeeded returns true if Claude Code is installed but the plugin is not.
func IsPluginNeeded() bool {
	if !DetectClaude() {
		return false
	}
	check := CheckClaudePlugin()
	return check.Status != "pass"
}

// FindClaudeBinary returns the path to the claude binary, or "" if not found.
func FindClaudeBinary() string {
	if p, err := exec.LookPath("claude"); err == nil {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	candidate := filepath.Join(filepath.Clean(home), ".local", "bin", "claude")
	if _, err := os.Stat(candidate); err == nil {
		return candidate
	}
	return ""
}

// CheckClaudePlugin checks whether the basecamp plugin is installed in Claude Code.
func CheckClaudePlugin() *StatusCheck {
	home, err := os.UserHomeDir()
	if err != nil {
		return &StatusCheck{
			Name:    "Claude Code Plugin",
			Status:  "warn",
			Message: "Cannot determine home directory",
		}
	}

	pluginsPath := filepath.Join(filepath.Clean(home), ".claude", "plugins", "installed_plugins.json")
	data, err := os.ReadFile(pluginsPath) //nolint:gosec // G304: trusted path
	if err != nil {
		if os.IsNotExist(err) {
			return &StatusCheck{
				Name:    "Claude Code Plugin",
				Status:  "fail",
				Message: "Plugin not installed",
				Hint:    "Run: basecamp setup claude",
			}
		}
		return &StatusCheck{
			Name:    "Claude Code Plugin",
			Status:  "warn",
			Message: "Cannot check Claude Code integration",
			Hint:    "Unable to read " + pluginsPath,
		}
	}

	// Parse the plugins file — schema may vary, so be resilient.
	// Try as array of objects with "name" or "package" fields,
	// or as a map with plugin keys.
	if pluginInstalled(data) {
		if hasLegacyPluginKey(data) {
			return &StatusCheck{
				Name:    "Claude Code Plugin",
				Status:  "warn",
				Message: "Installed, but the old " + ClaudeLegacyPluginKey + " copy is still installed too",
				Hint:    "Run: basecamp setup claude",
			}
		}
		return &StatusCheck{
			Name:    "Claude Code Plugin",
			Status:  "pass",
			Message: "Installed",
		}
	}

	if hasLegacyPluginKey(data) {
		return &StatusCheck{
			Name:    "Claude Code Plugin",
			Status:  "fail",
			Message: "Installed under the old name " + ClaudeLegacyPluginKey,
			Hint:    "Run: basecamp setup claude (reinstalls it as " + ClaudeExpectedPluginKey + ")",
		}
	}

	return &StatusCheck{
		Name:    "Claude Code Plugin",
		Status:  "fail",
		Message: "Plugin not installed",
		Hint:    "Run: basecamp setup claude",
	}
}

// CheckClaudeSkillLink checks whether Claude Code can load the basecamp skill,
// from ~/.claude/skills/basecamp or from the installed plugin, which carries
// its own copy.
func CheckClaudeSkillLink() *StatusCheck {
	home, err := os.UserHomeDir()
	if err != nil {
		return &StatusCheck{
			Name:    "Claude Code Skill",
			Status:  "warn",
			Message: "Cannot determine home directory",
		}
	}

	skillPath := filepath.Join(filepath.Clean(home), ".claude", "skills", "basecamp", "SKILL.md")
	if _, err := os.Stat(skillPath); err != nil {
		if pluginProvidesSkill(filepath.Join(filepath.Clean(home), ".claude")) {
			return &StatusCheck{
				Name:    "Claude Code Skill",
				Status:  "pass",
				Message: "Provided by the plugin",
			}
		}
		if os.IsNotExist(err) {
			return &StatusCheck{
				Name:    "Claude Code Skill",
				Status:  "fail",
				Message: "Skill not linked",
				Hint:    "Run: basecamp setup claude",
			}
		}
		return &StatusCheck{
			Name:    "Claude Code Skill",
			Status:  "warn",
			Message: "Cannot check skill link",
			Hint:    "Unable to stat " + skillPath,
		}
	}

	return &StatusCheck{
		Name:    "Claude Code Skill",
		Status:  "pass",
		Message: "Linked",
	}
}

// pluginProvidesSkill reports whether the installed plugin gives Claude Code
// the basecamp skill in the current directory: it is enabled, it is installed
// for the user or for this project, and its files hold the skill. Only the v2
// installed_plugins.json records where a plugin's files are, so older formats
// report false.
func pluginProvidesSkill(claudeDir string) bool {
	data, err := os.ReadFile(filepath.Join(claudeDir, "plugins", "installed_plugins.json")) //nolint:gosec // G304: trusted path
	if err != nil {
		return false
	}
	var installed struct {
		Plugins map[string][]struct {
			InstallPath string `json:"installPath"`
			ProjectPath string `json:"projectPath"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(data, &installed); err != nil {
		return false
	}
	cwd, _ := os.Getwd()
	if !pluginEnabled(claudeDir, cwd) {
		return false
	}
	for _, entry := range installed.Plugins[ClaudeExpectedPluginKey] {
		if entry.InstallPath == "" || (entry.ProjectPath != "" && !sameDir(entry.ProjectPath, cwd)) {
			continue
		}
		if _, err := os.Stat(filepath.Join(entry.InstallPath, "skills", "basecamp", "SKILL.md")); err == nil {
			return true
		}
	}
	return false
}

// pluginEnabled reports whether Claude Code's settings turn the plugin on in
// cwd. Disabling a plugin leaves it in installed_plugins.json and changes only
// these files. The project's settings override the user's, and its local ones
// override both.
func pluginEnabled(claudeDir, cwd string) bool {
	paths := []string{filepath.Join(claudeDir, "settings.json")}
	if cwd != "" {
		paths = append(paths,
			filepath.Join(cwd, ".claude", "settings.json"),
			filepath.Join(cwd, ".claude", "settings.local.json"))
	}
	enabled := false
	for _, path := range paths {
		data, err := os.ReadFile(path) //nolint:gosec // G304: Claude Code's own settings paths
		if err != nil {
			continue
		}
		var settings struct {
			EnabledPlugins map[string]any `json:"enabledPlugins"`
		}
		if err := json.Unmarshal(data, &settings); err != nil {
			continue
		}
		if value, ok := settings.EnabledPlugins[ClaudeExpectedPluginKey]; ok {
			enabled = value != false
		}
	}
	return enabled
}

// sameDir reports whether two paths name the same existing directory, however
// they are spelled.
func sameDir(a, b string) bool {
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

// AutoUpdateHint is the user-facing instruction for enabling plugin auto-update.
const AutoUpdateHint = "In Claude Code: /plugins → Marketplaces → 37signals → Enable auto-update"

// CheckClaudePluginVersion compares the installed plugin version against the
// running CLI version. Returns a warn check when they differ.
func CheckClaudePluginVersion() *StatusCheck {
	installed := InstalledPluginVersion()
	if installed == "" {
		// Can't determine version — don't nag.
		return &StatusCheck{
			Name:    "Claude Code Plugin Version",
			Status:  "pass",
			Message: "Version not tracked",
		}
	}

	cliVersion := version.Version
	if cliVersion == "dev" {
		return &StatusCheck{
			Name:    "Claude Code Plugin Version",
			Status:  "pass",
			Message: fmt.Sprintf("Installed (%s, dev build)", installed),
		}
	}

	if SameVersion(installed, cliVersion) {
		return &StatusCheck{
			Name:    "Claude Code Plugin Version",
			Status:  "pass",
			Message: fmt.Sprintf("Up to date (%s)", installed),
		}
	}

	return &StatusCheck{
		Name:    "Claude Code Plugin Version",
		Status:  "warn",
		Message: fmt.Sprintf("Mismatched (plugin %s, CLI %s)", installed, cliVersion),
		Hint:    PluginVersionMismatchHint(installed, cliVersion),
	}
}

// PluginVersionMismatchHint says which side of a plugin/CLI mismatch to
// bring forward. A plugin behind the CLI is missing skills the CLI's
// commands expect (basecamp-connect arrived in 0.12), and only takes
// effect after a restart, so the hint names the update and the restart. A
// CLI behind the plugin lacks commands the plugin's skills run, so the hint
// is the upgrade. Versions that don't parse get the auto-update advice.
func PluginVersionMismatchHint(installed, cli string) string {
	plugin, current := normalizeSemver(installed), normalizeSemver(cli)
	if !semver.IsValid(plugin) || !semver.IsValid(current) {
		return AutoUpdateHint
	}
	if semver.Compare(current, plugin) < 0 {
		return "Run: basecamp upgrade"
	}
	return "Run: claude plugin update " + ClaudeExpectedPluginKey + ", then restart Claude Code. To keep it current: " + AutoUpdateHint
}

// SameVersion reports whether two version strings name the same release,
// however they are spelled ("v0.13.0" and "0.13.0" are one release).
// Strings that don't parse as versions are compared as written.
func SameVersion(a, b string) bool {
	na, nb := normalizeSemver(a), normalizeSemver(b)
	if semver.IsValid(na) && semver.IsValid(nb) {
		return semver.Compare(na, nb) == 0
	}
	return a == b
}

// LegacyPluginUpdateHint is the remedy for a plugin still installed under
// its pre-rename key: setup reinstalls it as basecamp-cli, at its newest.
const LegacyPluginUpdateHint = "Run: basecamp setup claude (reinstalls it as " + ClaudeExpectedPluginKey + "), then restart Claude Code"

// PluginUpdateNotice is the one-line notice shown after the CLI changes
// version, or "" when the Claude Code plugin matches it, isn't installed,
// or this is a dev build. A copy still under the pre-rename key is named
// first, whatever its version and whether or not the current key is there
// too: that copy is where a plugin old enough to lack the connect skill
// lives, updating it keeps the old name, and setup is what moves it.
func PluginUpdateNotice(cli string) string {
	if cli == "dev" {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(filepath.Clean(home), ".claude", "plugins", "installed_plugins.json")) //nolint:gosec // G304: trusted path
	if err != nil {
		return ""
	}
	if hasLegacyPluginKey(data) {
		versions := ""
		if pv := installedPluginVersionMatching(data, isLegacyPluginKey); pv != "" {
			versions = fmt.Sprintf(" (plugin %s, CLI %s)", pv, cli)
		}
		return fmt.Sprintf("Basecamp plugin is installed under its old name %s%s — %s", ClaudeLegacyPluginKey, versions, LegacyPluginUpdateHint)
	}
	if pv := installedPluginVersion(data); pv != "" && !SameVersion(pv, cli) {
		return fmt.Sprintf("Basecamp plugin version mismatch (plugin %s, CLI %s) — %s", pv, cli, PluginVersionMismatchHint(pv, cli))
	}
	return ""
}

// InstalledPluginVersion reads the installed plugin version from
// ~/.claude/plugins/installed_plugins.json. Returns "" if unreadable.
func InstalledPluginVersion() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(filepath.Clean(home), ".claude", "plugins", "installed_plugins.json")) //nolint:gosec // G304: trusted path
	if err != nil {
		return ""
	}
	return installedPluginVersion(data)
}

// installedPluginVersion extracts the version of the basecamp plugin from
// the installed_plugins.json data. Handles v2, v1 flat map, and array formats.
func installedPluginVersion(data []byte) string {
	return installedPluginVersionMatching(data, matchesPluginKey)
}

func isLegacyPluginKey(key string) bool {
	return key == ClaudeLegacyPluginKey
}

// installedPluginVersionMatching extracts the version of the first plugin
// whose key matches, in any of the formats installedPluginVersion reads.
func installedPluginVersionMatching(data []byte, match func(string) bool) string {
	// v2 format: {"version": 2, "plugins": {"basecamp@37signals": [{"version": "1.0.0", ...}]}}
	var pluginMap map[string]any
	if err := json.Unmarshal(data, &pluginMap); err == nil {
		if inner, ok := pluginMap["plugins"]; ok {
			if innerMap, ok := inner.(map[string]any); ok {
				for key, val := range innerMap {
					if !match(key) {
						continue
					}
					if arr, ok := val.([]any); ok {
						for _, entry := range arr {
							if obj, ok := entry.(map[string]any); ok {
								if v, ok := obj["version"].(string); ok {
									return v
								}
							}
						}
					}
				}
			}
		}

		// v1 flat map: {"basecamp@37signals": {"version": "1.0.0"}}
		for key, val := range pluginMap {
			if !match(key) {
				continue
			}
			if obj, ok := val.(map[string]any); ok {
				if v, ok := obj["version"].(string); ok {
					return v
				}
			}
		}
	}

	// Array format: [{"name": "basecamp@37signals", "version": "1.0.0", ...}]
	var plugins []map[string]any
	if err := json.Unmarshal(data, &plugins); err == nil {
		for _, p := range plugins {
			if pluginEntryMatches(p, match) {
				if v, ok := p["version"].(string); ok {
					return v
				}
			}
		}
	}

	return ""
}

func normalizeSemver(v string) string {
	v = strings.TrimSpace(v)
	if v != "" && !strings.HasPrefix(v, "v") {
		v = "v" + v
	}
	return v
}

// pluginInstalled checks if "basecamp" appears as an installed plugin.
// Handles multiple possible JSON schemas without panicking.
func pluginInstalled(data []byte) bool {
	// Try as array of objects
	var plugins []map[string]any
	if err := json.Unmarshal(data, &plugins); err == nil {
		for _, p := range plugins {
			if matchesBasecamp(p) {
				return true
			}
		}
		return false
	}

	// Try as map (key = plugin identifier, or v2 envelope with "plugins" key)
	var pluginMap map[string]any
	if err := json.Unmarshal(data, &pluginMap); err == nil {
		// v2 format: {"version": 2, "plugins": {"basecamp@marketplace": [...]}}
		if inner, ok := pluginMap["plugins"]; ok {
			if innerMap, ok := inner.(map[string]any); ok {
				for key := range innerMap {
					if matchesPluginKey(key) {
						return true
					}
				}
				return false
			}
		}
		// v1 flat map: {"basecamp@37signals": {...}}
		for key := range pluginMap {
			if matchesPluginKey(key) {
				return true
			}
		}
		return false
	}

	// Try as raw JSON and search for the string
	return jsonContainsBasecamp(data)
}

func matchesBasecamp(p map[string]any) bool {
	return pluginEntryMatches(p, matchesPluginKey)
}

// pluginEntryMatches reports whether an array-format entry names a plugin
// key that match accepts, under any of the fields that format uses.
func pluginEntryMatches(p map[string]any, match func(string) bool) bool {
	for _, field := range []string{"name", "package", "id"} {
		if s, ok := p[field].(string); ok && match(s) {
			return true
		}
	}
	return false
}

// matchesPluginKey returns true if the key identifies a correctly installed
// plugin — either the bare name or the expected marketplace-qualified key
// "basecamp-cli@37signals". The pre-rename "basecamp" names deliberately do
// not match: they now belong to the hosted-connector plugin.
func matchesPluginKey(key string) bool {
	return key == ClaudePluginName || key == ClaudeExpectedPluginKey
}

func jsonContainsBasecamp(data []byte) bool {
	// Fallback: raw string search for the expected plugin key or bare name.
	// Note: `"basecamp-cli"` (with quotes) won't match `"basecamp-cli@old"`
	// since the closing quote requires an exact boundary.
	s := string(data)
	return len(s) > 0 && (contains(s, `"`+ClaudeExpectedPluginKey+`"`) || contains(s, `"`+ClaudePluginName+`"`))
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && indexOf(s, substr) >= 0
}

func indexOf(s, substr string) int {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return i
		}
	}
	return -1
}

// StalePlugin carries a stale plugin key along with the scopes it was found in.
type StalePlugin struct {
	Key    string
	Scopes []string // empty = unknown, fall back to unscoped uninstall
}

// StalePluginKeys returns stale plugin entries from installed_plugins.json:
// entries from old/dead marketplaces, and this plugin still installed under
// its pre-rename key. Setup uninstalls each and reinstalls
// ClaudeExpectedPluginKey at the scopes it removed.
func StalePluginKeys() []StalePlugin {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(filepath.Clean(home), ".claude", "plugins", "installed_plugins.json")) //nolint:gosec // G304: trusted path
	if err != nil {
		return nil
	}
	return stalePluginKeys(data)
}

// stalePluginKeys extracts known stale plugin entries (e.g. basecamp@basecamp from
// the marketplace rename), including per-scope information when the format provides it.
func stalePluginKeys(data []byte) []StalePlugin {
	// Try as array of objects: [{"package": "basecamp@basecamp", "scope": "user", ...}]
	var plugins []map[string]any
	if err := json.Unmarshal(data, &plugins); err == nil {
		byKey := map[string][]string{}
		var order []string
		for _, p := range plugins {
			var key string
			for _, field := range []string{"package", "id", "name"} {
				if v, ok := p[field]; ok {
					if s, ok := v.(string); ok && isStalePluginKey(s) {
						key = s
						break
					}
				}
			}
			if key == "" {
				continue
			}
			if _, exists := byKey[key]; !exists {
				order = append(order, key)
				byKey[key] = nil
			}
			if s, ok := p["scope"].(string); ok && s != "" {
				byKey[key] = appendUnique(byKey[key], s)
			}
		}
		stale := make([]StalePlugin, 0, len(order))
		for _, k := range order {
			stale = append(stale, StalePlugin{Key: k, Scopes: byKey[k]})
		}
		return stale
	}

	var pluginMap map[string]any
	if err := json.Unmarshal(data, &pluginMap); err != nil {
		return nil
	}

	// v2 format: {"version": 2, "plugins": {"basecamp@old": [{"scope":"user"}, ...]}}
	if inner, ok := pluginMap["plugins"]; ok {
		if innerMap, ok := inner.(map[string]any); ok {
			var stale []StalePlugin
			for key, val := range innerMap {
				if !isStalePluginKey(key) {
					continue
				}
				var scopes []string
				if arr, ok := val.([]any); ok {
					for _, entry := range arr {
						if obj, ok := entry.(map[string]any); ok {
							if s, ok := obj["scope"].(string); ok && s != "" {
								scopes = appendUnique(scopes, s)
							}
						}
					}
				}
				stale = append(stale, StalePlugin{Key: key, Scopes: scopes})
			}
			return stale
		}
	}

	// v1 flat map — no scope info available
	var stale []StalePlugin
	for key := range pluginMap {
		if isStalePluginKey(key) {
			stale = append(stale, StalePlugin{Key: key})
		}
	}
	return stale
}

// claudeStalePluginKey is the known stale key from the basecamp → 37signals marketplace rename.
const claudeStalePluginKey = "basecamp@basecamp"

// isStalePluginKey returns true for the known stale keys: the old marketplace
// name, and this plugin's pre-rename key (see ClaudeLegacyPluginKey).
func isStalePluginKey(key string) bool {
	return key == claudeStalePluginKey || key == ClaudeLegacyPluginKey
}

// hasLegacyPluginKey reports whether this plugin is still installed under
// ClaudeLegacyPluginKey.
func hasLegacyPluginKey(data []byte) bool {
	for _, p := range stalePluginKeys(data) {
		if p.Key == ClaudeLegacyPluginKey {
			return true
		}
	}
	return false
}

func appendUnique(ss []string, s string) []string {
	for _, existing := range ss {
		if existing == s {
			return ss
		}
	}
	return append(ss, s)
}
