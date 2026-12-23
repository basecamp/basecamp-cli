package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/commands"
	"github.com/basecamp/basecamp-cli/internal/config"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/stdinarg"
	"github.com/basecamp/basecamp-cli/internal/version"
)

func TestPostRunNoticesEnabled(t *testing.T) {
	assert.True(t, postRunNoticesEnabled(nil))

	app := &appctx.App{}
	assert.True(t, postRunNoticesEnabled(app))

	app.SuppressPostRunNotices = true
	assert.False(t, postRunNoticesEnabled(app))

	app.SuppressPostRunNotices = false
	app.Flags.JSON = true
	assert.False(t, postRunNoticesEnabled(app))
}

// TestBadLLMEndpointDoesNotBlockUnrelatedCommands is a regression test for
// the startup-validation lockout: llm_endpoint is consumed only by the
// dev-gated TUI's summarize path (which fail-closes via
// summarize.ValidateEndpoint in workspace.NewSession — see TestValidateEndpoint
// there), so PersistentPreRunE must not reject an endpoint that would fail
// that validation. Here the openai provider + API key + plain-http remote
// endpoint is the worst case, and an ordinary command still runs.
func TestBadLLMEndpointDoesNotBlockUnrelatedCommands(t *testing.T) {
	isolateRootTest(t)
	t.Setenv("BASECAMP_LLM_PROVIDER", "openai")
	t.Setenv("BASECAMP_LLM_API_KEY", "secret")
	t.Setenv("BASECAMP_LLM_ENDPOINT", "http://remote-host:1234")

	root := NewRootCmd()
	root.AddCommand(&cobra.Command{
		Use:  "noop",
		RunE: func(cmd *cobra.Command, args []string) error { return nil },
	})
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"noop"})

	require.NoError(t, root.Execute())
}

func TestResolvePreferences(t *testing.T) {
	boolPtr := func(b bool) *bool { return &b }
	intPtr := func(i int) *int { return &i }
	isDev := version.IsDev()

	tests := []struct {
		name        string
		cfg         *config.Config
		setFlags    map[string]string // flags to Set (marks Changed)
		flags       appctx.GlobalFlags
		wantStats   bool
		wantHints   bool
		wantVerbose int
	}{
		{
			name:      "empty config falls back to IsDev",
			cfg:       &config.Config{},
			wantStats: isDev,
			wantHints: isDev,
		},
		{
			name:      "config true overrides dev default",
			cfg:       &config.Config{Stats: boolPtr(true), Hints: boolPtr(true)},
			wantStats: true,
			wantHints: true,
		},
		{
			name:      "config false overrides dev default",
			cfg:       &config.Config{Stats: boolPtr(false), Hints: boolPtr(false)},
			wantStats: false,
			wantHints: false,
		},
		{
			name:      "explicit --stats flag overrides config false",
			cfg:       &config.Config{Stats: boolPtr(false), Hints: boolPtr(false)},
			setFlags:  map[string]string{"stats": "true"},
			flags:     appctx.GlobalFlags{Stats: true},
			wantStats: true,
			wantHints: false,
		},
		{
			name:      "explicit --no-stats overrides config true",
			cfg:       &config.Config{Stats: boolPtr(true), Hints: boolPtr(true)},
			setFlags:  map[string]string{"no-stats": "true"},
			flags:     appctx.GlobalFlags{NoStats: true},
			wantStats: false, // no-stats Changed and true, skip config
			wantHints: true,
		},
		{
			name:      "--no-stats=false does NOT suppress config fallback",
			cfg:       &config.Config{Stats: boolPtr(true), Hints: boolPtr(true)},
			setFlags:  map[string]string{"no-stats": "false"},
			flags:     appctx.GlobalFlags{NoStats: false},
			wantStats: true, // no-stats Changed but value is false, config applies
			wantHints: true,
		},
		{
			name:      "--no-hints=false does NOT suppress config fallback",
			cfg:       &config.Config{Stats: boolPtr(true), Hints: boolPtr(true)},
			setFlags:  map[string]string{"no-hints": "false"},
			flags:     appctx.GlobalFlags{NoHints: false},
			wantStats: true,
			wantHints: true, // no-hints Changed but value is false, config applies
		},
		{
			name:      "explicit --hints overrides config false",
			cfg:       &config.Config{Stats: boolPtr(true), Hints: boolPtr(false)},
			setFlags:  map[string]string{"hints": "true"},
			flags:     appctx.GlobalFlags{Hints: true},
			wantStats: true,
			wantHints: true,
		},
		{
			name:        "config verbose overrides default",
			cfg:         &config.Config{Stats: boolPtr(false), Hints: boolPtr(false), Verbose: intPtr(2)},
			wantStats:   false,
			wantHints:   false,
			wantVerbose: 2,
		},
		{
			name:        "explicit --verbose overrides config",
			cfg:         &config.Config{Stats: boolPtr(false), Hints: boolPtr(false), Verbose: intPtr(2)},
			setFlags:    map[string]string{"verbose": "1"},
			flags:       appctx.GlobalFlags{Verbose: 1},
			wantStats:   false,
			wantHints:   false,
			wantVerbose: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			var stats, noStats, hints, noHints bool
			var verbose int
			cmd.PersistentFlags().BoolVar(&stats, "stats", false, "")
			cmd.PersistentFlags().BoolVar(&noStats, "no-stats", false, "")
			cmd.PersistentFlags().BoolVar(&hints, "hints", false, "")
			cmd.PersistentFlags().BoolVar(&noHints, "no-hints", false, "")
			cmd.PersistentFlags().IntVar(&verbose, "verbose", 0, "")

			for f, v := range tt.setFlags {
				_ = cmd.PersistentFlags().Set(f, v)
			}

			flags := &tt.flags

			resolvePreferences(cmd, tt.cfg, flags)

			assert.Equal(t, tt.wantStats, flags.Stats, "Stats")
			assert.Equal(t, tt.wantHints, flags.Hints, "Hints")
			assert.Equal(t, tt.wantVerbose, flags.Verbose, "Verbose")
		})
	}
}

// TestExplicitPreferenceFlagsOnSubcommand pins #954: --hints, --stats and
// --verbose given on a subcommand must win over config and the release
// default. resolvePreferences used to read the subcommand's own persistent
// flag set, where the root's persistent flags carry no Changed bit, so in a
// release build an explicit flag was overwritten (a dev build masked it
// because version.IsDev() defaults both to true).
func TestExplicitPreferenceFlagsOnSubcommand(t *testing.T) {
	isolateRootTest(t)
	origVersion := version.Version
	version.Version = "0.17.1"
	t.Cleanup(func() { version.Version = origVersion })

	cfgDir := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "basecamp")
	require.NoError(t, os.MkdirAll(cfgDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cfgDir, "config.json"),
		[]byte(`{"hints": false, "stats": false, "verbose": 2}`), 0o644))

	root := NewRootCmd()
	var got appctx.GlobalFlags
	root.AddCommand(&cobra.Command{
		Use: "probe",
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			require.NotNil(t, app)
			got = app.Flags
			return nil
		},
	})
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"probe", "--hints", "--stats", "--verbose", "1"})
	require.NoError(t, root.Execute())

	assert.True(t, got.Hints, "--hints on a subcommand must reach the app")
	assert.True(t, got.Stats, "--stats on a subcommand must reach the app")
	assert.Equal(t, 1, got.Verbose, "--verbose on a subcommand must reach the app")
}

// isolateRootTest sets env vars for hermetic root tests.
func isolateRootTest(t *testing.T) {
	t.Helper()
	t.Setenv("BASECAMP_NO_KEYRING", "1")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
}

func TestIsInteractiveTTYWithNonInteractiveEnv(t *testing.T) {
	stubTerminalStdio(t)

	t.Setenv("BASECAMP_NONINTERACTIVE", "")
	require.True(t, isInteractiveTTY(appctx.GlobalFlags{}))

	t.Setenv("BASECAMP_NONINTERACTIVE", "1")
	assert.False(t, isInteractiveTTY(appctx.GlobalFlags{}))
}

func TestJQInvalidExpressionRejectedBeforeRunE(t *testing.T) {
	isolateRootTest(t)

	root := NewRootCmd()
	root.AddCommand(commands.NewConfigCmd())
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"config", "show", "--jq", ".[invalid"})

	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid --jq expression")
}

func TestJQCompileErrorRejectedBeforeRunE(t *testing.T) {
	isolateRootTest(t)

	root := NewRootCmd()
	root.AddCommand(commands.NewConfigCmd())
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"config", "show", "--jq", "$__loc__"})

	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid --jq expression")
}

func TestJQWithIDsOnlyConflict(t *testing.T) {
	isolateRootTest(t)

	root := NewRootCmd()
	root.AddCommand(commands.NewConfigCmd())
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"config", "show", "--jq", ".data", "--ids-only"})

	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot use --jq with --ids-only")
}

func TestJQWithCountConflict(t *testing.T) {
	isolateRootTest(t)

	root := NewRootCmd()
	root.AddCommand(commands.NewConfigCmd())
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"config", "show", "--jq", ".data", "--count"})

	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot use --jq with --count")
}

func TestIsMachineConsumerWithJQ(t *testing.T) {
	root := NewRootCmd()
	_ = root.PersistentFlags().Set("jq", ".data")

	assert.True(t, isMachineConsumer(root))
}

func TestIsMachineConsumerWithoutJQ(t *testing.T) {
	// Without any flags and with stdout as a terminal (in tests it's not a terminal),
	// the piped stdout should make this return true in test context.
	root := NewRootCmd()

	// isMachineConsumer checks stdout which in tests is not a TTY.
	// This is fine — it returns true because stdout is piped.
	assert.True(t, isMachineConsumer(root))
}

func TestVersionSubcommand(t *testing.T) {
	orig := version.Version
	version.Version = "1.2.3"
	t.Cleanup(func() { version.Version = orig })

	root := NewRootCmd()
	root.AddCommand(commands.NewVersionCmd())

	buf := &bytes.Buffer{}
	root.SetOut(buf)
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"version"})

	err := root.Execute()
	require.NoError(t, err)
	assert.Equal(t, "basecamp version 1.2.3\n", buf.String())
}

func TestVersionWithJQReturnsUsageError(t *testing.T) {
	root := NewRootCmd()
	root.AddCommand(commands.NewVersionCmd())
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"version", "--jq", ".x"})

	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--jq is not supported by the version command")
}

// The profile picker runs from PersistentPreRunE, before any command reads its
// own input. Piped stdin can never drive a TUI, and when the invocation is
// feeding a "-" content input the picker would eat that body as keystrokes —
// so a terminal stdout is not on its own enough to open one.
func TestIsInteractiveTTYRequiresUnpipedStdin(t *testing.T) {
	stubTerminalStdio(t)
	t.Setenv("BASECAMP_NONINTERACTIVE", "")

	require.True(t, isInteractiveTTY(appctx.GlobalFlags{}), "terminal stdio is interactive")

	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	origStdin := os.Stdin
	os.Stdin = reader
	t.Cleanup(func() {
		os.Stdin = origStdin
		reader.Close()
		writer.Close()
	})

	assert.False(t, isInteractiveTTY(appctx.GlobalFlags{}),
		"piped stdin must not open the profile picker")
}

// The root's dash guard hangs off the front of its persistent pre-run (its Args
// must stay nil for cobra's unknown-command handling), so quick-start's own
// interactive paths sit behind it. The e2e suite always has a piped stdout,
// which takes the machine-output branch and never reaches them — this covers
// the other side: a terminal stdout with a piped stdin. The root carries a subcommand so InstallDashGuard takes the
// pre-run branch production uses, not the Args branch for a childless root.
func TestRootDashGuardWithTerminalStdout(t *testing.T) {
	isolateRootTest(t)

	stubTerminalStdio(t)
	t.Setenv("BASECAMP_NONINTERACTIVE", "")

	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	origStdin := os.Stdin
	os.Stdin = reader
	t.Cleanup(func() {
		os.Stdin = origStdin
		reader.Close()
		writer.Close()
	})
	_, _ = writer.WriteString("piped body")
	writer.Close()

	// Terminal stdout plus piped stdin: no TUI may open, and the stray "-"
	// must be rejected rather than quietly quick-starting.
	assert.False(t, stdinarg.InteractiveStdio(),
		"piped stdin must close every TUI gate even with a terminal stdout")

	root := NewRootCmd()
	root.AddCommand(commands.NewConfigCmd())
	commands.InstallDashGuard(root)
	require.Nil(t, root.Args, "the root must keep nil Args for cobra's unknown-command lookup")
	root.SetIn(reader)
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	root.SetArgs([]string{"-"})

	err = root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not read stdin")
}

// stubCharDeviceStdio points both stdout and stdin at /dev/null, a character
// device, so interactivity assertions do not depend on how `go test` itself was
// invoked — a piped stdin on the test runner would otherwise fail the
// interactive baseline now that both streams are checked.
// stubTerminalStdio points stdio at a pseudo-terminal, the only stand-in
// isInteractiveTTY accepts. /dev/null used to serve here — it is a character
// device — but a character device is not a terminal, and treating it as one is
// how `cmd < /dev/null` ended up launching prompts that wait on /dev/tty.
func stubTerminalStdio(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("no /dev/ptmx on Windows")
	}
	pty, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("open /dev/ptmx: %v", err)
	}
	origStdout, origStdin := os.Stdout, os.Stdin
	os.Stdout, os.Stdin = pty, pty
	t.Cleanup(func() {
		os.Stdout, os.Stdin = origStdout, origStdin
		pty.Close()
	})
}

// TestReportWireError pins the error rendering for wire commands (see the
// stdout_wire annotation): plain lines suitable for an MCP client's stderr
// log, with the structured error's hint when it has one, and the same exit
// code the envelope path would produce. A hint the message already carries
// (ErrAuth bakes its own into the message) is not repeated.
func TestReportWireError(t *testing.T) {
	var buf bytes.Buffer
	code := reportWireError(&buf, output.ErrAuth("Not authenticated. Run: basecamp auth login"))
	assert.Equal(t, "Error: Not authenticated. Run: basecamp auth login\n", buf.String())
	assert.Equal(t, output.ExitCodeFor(output.CodeAuth), code)

	buf.Reset()
	code = reportWireError(&buf, output.ErrUsageHint("subcommand required", "Usage: basecamp mcp"))
	assert.Equal(t, "Error: subcommand required\nUsage: basecamp mcp\n", buf.String())
	assert.Equal(t, output.ExitCodeFor(output.CodeUsage), code)

	// Server- or transport-controlled text is sanitized to a single
	// terminal-safe line, like the styled error renderer does.
	buf.Reset()
	reportWireError(&buf, output.ErrAPI(502, "bad\x1b[31mgateway\r\ninjected"))
	assert.Equal(t, "Error: badgateway injected\n", buf.String())
}

// TestResolveProfileMayCreatePassesUnknownName: a command that registers the
// named profile itself (auth login --with-token) receives the name; every
// other command is still refused an unknown --profile / BASECAMP_PROFILE.
func TestResolveProfileMayCreatePassesUnknownName(t *testing.T) {
	t.Setenv("BASECAMP_PROFILE", "")
	cfg := &config.Config{Profiles: map[string]*config.ProfileConfig{"human": {}}}

	name, err := resolveProfile(cfg, appctx.GlobalFlags{Profile: "bot"}, true)
	require.NoError(t, err)
	assert.Equal(t, "bot", name)

	_, err = resolveProfile(cfg, appctx.GlobalFlags{Profile: "bot"}, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `unknown profile "bot"`)

	name, err = resolveProfile(cfg, appctx.GlobalFlags{Profile: "human"}, false)
	require.NoError(t, err)
	assert.Equal(t, "human", name)

	// With no profiles configured at all, the may-create name still passes.
	empty := &config.Config{}
	name, err = resolveProfile(empty, appctx.GlobalFlags{Profile: "bot"}, true)
	require.NoError(t, err)
	assert.Equal(t, "bot", name)
	_, err = resolveProfile(empty, appctx.GlobalFlags{Profile: "bot"}, false)
	require.Error(t, err)

	t.Setenv("BASECAMP_PROFILE", "bot")
	name, err = resolveProfile(cfg, appctx.GlobalFlags{}, true)
	require.NoError(t, err)
	assert.Equal(t, "bot", name)
	_, err = resolveProfile(cfg, appctx.GlobalFlags{}, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "BASECAMP_PROFILE")
}

// TestUnknownProfileNameIsNotACachePath: a may-create command can name a
// profile that does not exist yet; that unvalidated name must not become a
// cache directory component before the command has vetted it.
func TestUnknownProfileNameIsNotACachePath(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")
	t.Setenv("BASECAMP_PROFILE", "")
	t.Setenv("BASECAMP_CACHE_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	var cacheDir string
	root := NewRootCmd()
	root.AddCommand(&cobra.Command{
		Use:         "probe",
		Annotations: map[string]string{commands.AnnotationProfileMayCreate: "true"},
		RunE: func(cmd *cobra.Command, args []string) error {
			cacheDir = appctx.FromContext(cmd.Context()).Config.CacheDir
			return nil
		},
	})
	root.SetArgs([]string{"probe", "--profile", "../../outside"})
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	require.NoError(t, root.Execute())
	assert.NotContains(t, cacheDir, "outside")
}
