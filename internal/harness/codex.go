package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"

	"golang.org/x/mod/semver"

	"github.com/basecamp/basecamp-cli/internal/version"
)

const (
	// CodexMarketplaceSource is the Git marketplace repository containing Basecamp.
	CodexMarketplaceSource = "basecamp/claude-plugins"
	// CodexPluginName is the plugin identifier to install. It was "basecamp"
	// until that name was set aside for the hosted-connector plugin; see
	// CodexLegacyPluginKey.
	CodexPluginName = "basecamp-cli"
	// CodexMarketplaceName is the marketplace name published by 37signals.
	CodexMarketplaceName = "37signals"
	// CodexExpectedPluginKey is the fully qualified Basecamp plugin ID.
	CodexExpectedPluginKey = CodexPluginName + "@" + CodexMarketplaceName
	// CodexLegacyPluginKey is the pre-rename plugin ID. During the migration
	// window the marketplace lists "basecamp" only as an alias of basecamp-cli,
	// with the same source, so an install under it is always this CLI's (see
	// ClaudeLegacyPluginKey).
	CodexLegacyPluginKey = "basecamp@" + CodexMarketplaceName

	// codexQueryTimeout bounds how long the Codex probe may run.
	codexQueryTimeout = 5 * time.Second
	// codexWaitDelay is the grace period after the group kill before the
	// probe gives up on a pipe some escaped descendant still holds open.
	codexWaitDelay = time.Second
)

var (
	codexLookPath   = exec.LookPath
	runCodexCommand = func(ctx context.Context, path string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // path comes from exec.LookPath
		if codexHome := CodexHomeFromContext(ctx); codexHome != "" {
			cmd.Env = append(os.Environ(), "CODEX_HOME="+codexHome)
		}
		startInOwnProcessGroup(cmd)
		cmd.WaitDelay = codexWaitDelay
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, err
		}

		// `codex` is routinely a wrapper (an npm exec launcher, a mise shim)
		// that exits at once and leaves a descendant holding the inherited
		// stdout. That descendant is why the output is read here rather
		// than through Output: the exec package stops watching the context
		// once the direct child exits, so cmd.Cancel never fires for a
		// deadline that expires after that. The group kill below is the
		// only one, and it runs strictly before Wait on this goroutine: the
		// group ID is the leader's PID, reserved only until the leader is
		// reaped, so a kill issued from cmd.Cancel could race the reap and
		// land on a recycled ID. Once Wait begins, a leader still running
		// is killed alone by the exec package's own cancel.
		read := make(chan codexRead, 1)
		go func() {
			data, err := io.ReadAll(stdout)
			read <- codexRead{data: data, err: err}
		}()

		var out codexRead
		select {
		case out = <-read:
		case <-ctx.Done():
			_ = killProcessGroup(cmd)
			select {
			case out = <-read:
			case <-time.After(codexWaitDelay):
				// A descendant that left the group (setsid) is out of reach
				// and still holds the pipe; closing our end ends the read.
				_ = stdout.Close()
				out = <-read
			}
		}
		waitErr := cmd.Wait()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if waitErr != nil {
			return nil, waitErr
		}
		return out.data, out.err
	}
)

// codexRead is what the stdout reader hands back: everything the probe
// wrote, and the error that ended the read.
type codexRead struct {
	data []byte
	err  error
}

var (
	errCodexBinaryMissing = errors.New("codex executable not found")
	errCodexParse         = errors.New("parse Codex plugin list")
)

type codexPluginState struct {
	PluginID    string `json:"pluginId"`
	Name        string `json:"name"`
	Marketplace string `json:"marketplaceName"`
	Version     string `json:"version"`
	Installed   bool   `json:"installed"`
	Enabled     bool   `json:"enabled"`

	// legacyInstalled is set, on the state queryCodexPlugin returns, when
	// this CLI's plugin is still installed under CodexLegacyPluginKey.
	legacyInstalled bool
}

func init() {
	RegisterAgent(AgentInfo{
		Name:       "Codex",
		ID:         "codex",
		Detect:     DetectCodex,
		FindBinary: FindCodexBinary,
		Checks: func() []*StatusCheck {
			return []*StatusCheck{CheckCodexPlugin()}
		},
		Diagnostics: CheckCodexPluginDiagnosticsContext,
	})
}

// DetectCodex returns true when Codex has a home directory or executable.
func DetectCodex() bool {
	codexHome, err := CodexHome()
	if err == nil {
		info, statErr := os.Stat(codexHome)
		if statErr == nil && info.IsDir() {
			return true
		}
	}
	return FindCodexBinary() != ""
}

// CodexHome resolves CODEX_HOME, including shell-style home aliases.
func CodexHome() (string, error) {
	return resolveAgentConfigDir("CODEX_HOME", ".codex", resolveRelativeConfigPath)
}

// CodexInstalledPluginKeys returns the IDs this CLI's plugin is installed under
// in Codex: the current one, the pre-rename one, both or neither.
func CodexInstalledPluginKeys(ctx context.Context) ([]string, error) {
	state, found, err := queryCodexPlugin(ctx)
	if err != nil {
		return nil, err
	}
	var keys []string
	if found && state.Installed {
		keys = append(keys, CodexExpectedPluginKey)
	}
	if state.legacyInstalled {
		keys = append(keys, CodexLegacyPluginKey)
	}
	return keys, nil
}

// CodexConfigRecordsPlugin reports whether the config.toml in a Codex home has
// a table for this CLI's plugin, for when there is no codex executable to ask.
// Codex adds [plugins."<id>"] when it installs a plugin and drops it on removal.
func CodexConfigRecordsPlugin(codexHome string) (bool, error) {
	data, err := os.ReadFile(filepath.Join(codexHome, "config.toml")) //nolint:gosec // G304: Codex's own configuration path
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return codexPluginTable.Match(data), nil
}

// codexPluginTable matches the header of a table for this CLI's plugin, in any
// spelling TOML allows for it.
var codexPluginTable = regexp.MustCompile(`(?m)^[ \t]*\[[ \t]*["']?plugins["']?[ \t]*\.[ \t]*["'](?:` +
	regexp.QuoteMeta(CodexExpectedPluginKey) + `|` + regexp.QuoteMeta(CodexLegacyPluginKey) + `)["'][ \t]*[\].]`)

type codexHomeContextKey struct{}

// WithCodexHome makes Codex commands run with ctx use codexHome instead of the
// environment's CODEX_HOME.
func WithCodexHome(ctx context.Context, codexHome string) context.Context {
	return context.WithValue(ctx, codexHomeContextKey{}, codexHome)
}

// CodexHomeFromContext returns the home set by WithCodexHome, or "".
func CodexHomeFromContext(ctx context.Context) string {
	codexHome, _ := ctx.Value(codexHomeContextKey{}).(string)
	return codexHome
}

// FindCodexBinary returns the Codex executable path, or an empty string.
func FindCodexBinary() string {
	if path, err := codexLookPath("codex"); err == nil {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	candidate := filepath.Join(filepath.Clean(home), ".local", "bin", "codex")
	if _, err := os.Stat(candidate); err == nil {
		return candidate
	}
	return ""
}

// CheckCodexPlugin verifies that Basecamp is installed and enabled in Codex.
func CheckCodexPlugin() *StatusCheck {
	return CheckCodexPluginContext(context.Background())
}

// CheckCodexPluginContext verifies the plugin using the caller's context.
func CheckCodexPluginContext(ctx context.Context) *StatusCheck {
	state, found, err := queryCodexPlugin(ctx)
	return codexPluginCheck(state, found, err)
}

// CheckCodexPluginDiagnosticsContext checks plugin health and version from one Codex query.
func CheckCodexPluginDiagnosticsContext(ctx context.Context) []*StatusCheck {
	state, found, err := queryCodexPlugin(ctx)
	return []*StatusCheck{
		codexPluginCheck(state, found, err),
		codexPluginVersionCheck(state, found, err),
	}
}

func codexPluginCheck(state codexPluginState, found bool, err error) *StatusCheck {
	if err != nil {
		return codexQueryFailure("Codex Plugin", err)
	}
	if !found || !state.Installed {
		if state.legacyInstalled {
			return &StatusCheck{
				Name:    "Codex Plugin",
				Status:  "fail",
				Message: "Installed under the old name " + CodexLegacyPluginKey,
				Hint:    "Run: basecamp setup codex (reinstalls it as " + CodexExpectedPluginKey + ")",
			}
		}
		return &StatusCheck{
			Name:    "Codex Plugin",
			Status:  "fail",
			Message: "Plugin not installed",
			Hint:    "Run: basecamp setup codex",
		}
	}
	if !state.Enabled {
		message := "Installed but disabled"
		if state.legacyInstalled {
			message += "; the old " + CodexLegacyPluginKey + " copy is still installed too"
		}
		return &StatusCheck{
			Name:    "Codex Plugin",
			Status:  "fail",
			Message: message,
			Hint:    "Run: basecamp setup codex",
		}
	}
	if state.legacyInstalled {
		return &StatusCheck{
			Name:    "Codex Plugin",
			Status:  "warn",
			Message: "Installed, but the old " + CodexLegacyPluginKey + " copy is still installed too",
			Hint:    "Run: basecamp setup codex",
		}
	}
	return &StatusCheck{
		Name:    "Codex Plugin",
		Status:  "pass",
		Message: "Installed and enabled",
	}
}

// CheckCodexPluginVersion compares the installed plugin and CLI versions.
func CheckCodexPluginVersion() *StatusCheck {
	return CheckCodexPluginVersionContext(context.Background())
}

// CheckCodexPluginVersionContext compares plugin and CLI versions using the caller's context.
func CheckCodexPluginVersionContext(ctx context.Context) *StatusCheck {
	state, found, err := queryCodexPlugin(ctx)
	return codexPluginVersionCheck(state, found, err)
}

func codexPluginVersionCheck(state codexPluginState, found bool, err error) *StatusCheck {
	if err != nil {
		return codexQueryFailure("Codex Plugin Version", err)
	}
	if !found || !state.Installed {
		return &StatusCheck{
			Name:    "Codex Plugin Version",
			Status:  "skip",
			Message: "Skipped (plugin not installed)",
		}
	}
	if state.Version == "" {
		return &StatusCheck{
			Name:    "Codex Plugin Version",
			Status:  "fail",
			Message: "Installed plugin version unavailable",
			Hint:    "Run: basecamp setup codex",
		}
	}
	if version.Version == "dev" {
		return &StatusCheck{
			Name:    "Codex Plugin Version",
			Status:  "pass",
			Message: fmt.Sprintf("Installed (%s, dev build)", state.Version),
		}
	}
	if state.Version == version.Version {
		return &StatusCheck{
			Name:    "Codex Plugin Version",
			Status:  "pass",
			Message: fmt.Sprintf("Up to date (%s)", state.Version),
		}
	}
	return &StatusCheck{
		Name:    "Codex Plugin Version",
		Status:  "warn",
		Message: fmt.Sprintf("Mismatched (plugin %s, CLI %s)", state.Version, version.Version),
		Hint:    codexPluginVersionMismatchHint(state.Version, version.Version),
	}
}

// codexPluginVersionMismatchHint says which side of a mismatch to bring
// forward: setup upgrades a plugin behind the CLI, and only an upgrade
// brings a CLI behind the plugin the commands its skills run.
func codexPluginVersionMismatchHint(installed, cli string) string {
	plugin, current := normalizeSemver(installed), normalizeSemver(cli)
	if semver.IsValid(plugin) && semver.IsValid(current) && semver.Compare(current, plugin) < 0 {
		return "Run: basecamp upgrade"
	}
	return "Run: basecamp setup codex"
}

func queryCodexPlugin(parent context.Context) (codexPluginState, bool, error) {
	path := FindCodexBinary()
	if path == "" {
		return codexPluginState{}, false, errCodexBinaryMissing
	}
	ctx, cancel := context.WithTimeout(parent, codexQueryTimeout)
	defer cancel()
	// Unscoped, a signed-in Codex first fetches the remote openai-curated
	// catalog, about 35s on a cold cache. The deadline kills it before the
	// cache is written, so every later probe would time out too.
	data, err := runCodexCommand(ctx, path, "plugin", "list", "--available", "--json", "--marketplace", CodexMarketplaceName)
	if err != nil {
		return codexPluginState{}, false, fmt.Errorf("query Codex plugins: %w", err)
	}

	var envelope struct {
		Installed *[]codexPluginState `json:"installed"`
		Available *[]codexPluginState `json:"available"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return codexPluginState{}, false, fmt.Errorf("%w: %w", errCodexParse, err)
	}
	if envelope.Installed == nil && envelope.Available == nil {
		return codexPluginState{}, false, fmt.Errorf("%w: missing installed and available fields", errCodexParse)
	}
	legacy := false
	if envelope.Installed != nil {
		for _, plugin := range *envelope.Installed {
			if plugin.PluginID == CodexLegacyPluginKey && plugin.Installed {
				legacy = true
			}
		}
		for _, plugin := range *envelope.Installed {
			if plugin.PluginID == CodexExpectedPluginKey {
				plugin.legacyInstalled = legacy
				return plugin, true, nil
			}
		}
	}
	if envelope.Available != nil {
		for _, plugin := range *envelope.Available {
			if plugin.PluginID == CodexExpectedPluginKey {
				plugin.legacyInstalled = legacy
				return plugin, true, nil
			}
		}
	}
	return codexPluginState{legacyInstalled: legacy}, false, nil
}

// CodexLegacyReplaced reports whether this CLI's plugin is still installed in
// Codex under CodexLegacyPluginKey while CodexExpectedPluginKey is installed
// and enabled, so removing the old ID leaves a working plugin behind. A
// disabled replacement (Codex keeps those installed) doesn't count.
func CodexLegacyReplaced(ctx context.Context) bool {
	state, found, err := queryCodexPlugin(ctx)
	return err == nil && found && state.Installed && state.Enabled && state.legacyInstalled
}

func codexQueryFailure(name string, err error) *StatusCheck {
	if errors.Is(err, errCodexBinaryMissing) {
		return &StatusCheck{
			Name:    name,
			Status:  "fail",
			Message: "Codex executable not found",
			Hint:    "Install Codex, then run: basecamp setup codex",
		}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return &StatusCheck{
			Name:    name,
			Status:  "fail",
			Message: "Cannot query Codex plugins",
			Hint:    "Run `codex plugin list --available --json --marketplace " + CodexMarketplaceName + "`, then: basecamp setup codex",
		}
	}
	message := "Cannot query Codex plugins"
	if errors.Is(err, errCodexParse) {
		message = "Cannot parse Codex plugin list"
	}
	return &StatusCheck{
		Name:    name,
		Status:  "fail",
		Message: message,
		Hint:    "Run `codex plugin list --available --json --marketplace " + CodexMarketplaceName + "`, then: basecamp setup codex",
	}
}
