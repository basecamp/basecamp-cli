// Package appctx provides application context helpers.
package appctx

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/auth"
	"github.com/basecamp/basecamp-cli/internal/config"
	"github.com/basecamp/basecamp-cli/internal/names"
	"github.com/basecamp/basecamp-cli/internal/observability"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/resilience"
	"github.com/basecamp/basecamp-cli/internal/stdinarg"
	"github.com/basecamp/basecamp-cli/internal/tui/resolve"
	"github.com/basecamp/basecamp-cli/internal/urlarg"
	"github.com/basecamp/basecamp-cli/internal/version"
)

// contextKey is a private type for context keys.
type contextKey string

const appKey contextKey = "app"

// App holds the shared application context for all commands.
type App struct {
	Config *config.Config
	Auth   *auth.Manager
	SDK    *basecamp.Client
	Names  *names.Resolver
	Output *output.Writer

	// SuppressPostRunNotices keeps maintenance notices out of a command's
	// intentional final output.
	SuppressPostRunNotices bool

	// Observability
	Collector *observability.SessionCollector
	Hooks     *observability.CLIHooks
	Tracer    *observability.Tracer

	// Flags holds the global flag values
	Flags GlobalFlags

	// SDKOptions are the client options SDK was built with, so a second
	// client — one verifying a credential that is not stored yet — rides
	// the same transport, hooks, and user agent.
	SDKOptions []basecamp.ClientOption
}

// GlobalFlags holds values for global CLI flags.
type GlobalFlags struct {
	// Output format flags
	JSON     bool
	Quiet    bool
	MD       bool // Literal Markdown syntax output
	Styled   bool // Force ANSI styled output (even when piped)
	IDsOnly  bool
	Count    bool
	Agent    bool
	JQFilter string // Built-in jq filter expression (via gojq)

	// Context flags
	Project  string
	Account  string
	Todolist string
	Profile  string // Named profile

	// Behavior flags
	Verbose  int // 0=off, 1=operations, 2=operations+requests (stacks with -v -v or -vv)
	Stats    bool
	NoStats  bool // Explicit disable (overrides --stats and dev default)
	Hints    bool
	NoHints  bool // Explicit disable (overrides --hints and dev default)
	CacheDir string
}

// authAdapter wraps auth.Manager to implement basecamp.TokenProvider.
type authAdapter struct {
	mgr *auth.Manager
}

func (a *authAdapter) AccessToken(ctx context.Context) (string, error) {
	return a.mgr.AccessToken(ctx)
}

// NewApp creates a new App with the given configuration.
func NewApp(cfg *config.Config) *App {
	// nil client: the auth Manager builds its own per-provenance OAuth
	// clients (address-policed, redirect-guarded, 30s timeout) — see
	// internal/auth/client.go. Passing a client here would replace them
	// wholesale, enforcement included.
	authMgr := auth.NewManager(cfg, nil)

	// Create observability components
	// Collector always runs to gather stats; hooks control output verbosity
	// Level 0 initially; ApplyFlags sets the actual level from -v flags
	collector := observability.NewSessionCollector()
	traceWriter := observability.NewTraceWriter()
	cliHooks := observability.NewCLIHooks(0, collector, traceWriter)

	// Create resilience components for cross-process state coordination
	// State is stored in <cacheDir>/resilience/state.json
	// If CacheDir is empty, NewStore uses the default (~/.cache/basecamp/resilience/)
	resilienceDir := resolveResilienceDir(cfg)
	resilienceStore := resilience.NewStore(resilienceDir)
	resilienceCfg := resilience.DefaultConfig()
	gatingHooks := resilience.NewGatingHooksFromConfig(resilienceStore, resilienceCfg)

	// Chain hooks: gating hooks first (to gate requests), then CLI hooks (for observability)
	// Note: resilience.GatingHooks implements basecamp.GatingHooks, while CLIHooks implements basecamp.Hooks
	hooks := basecamp.NewChainHooks(gatingHooks, cliHooks)

	// Create a shared transport for both the SDK and manual HTTP requests.
	// This ensures connection pooling, proxy settings, and custom CA/mTLS
	// are consistent across all HTTP calls.
	transport := http.DefaultTransport

	// Create SDK client with auth adapter and chained hooks
	// Note: AccountID is NOT set here - use app.Account() for account-scoped operations
	sdkCfg := &basecamp.Config{
		BaseURL:      cfg.BaseURL,
		ProjectID:    cfg.ProjectID,
		TodolistID:   cfg.TodolistID,
		CacheDir:     cfg.CacheDir,
		CacheEnabled: cfg.CacheEnabled,
	}
	sdkOptions := []basecamp.ClientOption{
		basecamp.WithHooks(hooks),
		basecamp.WithTransport(gatingHooks.Transport(transport)),
		basecamp.WithUserAgent(version.UserAgent() + " " + basecamp.DefaultUserAgent),
	}
	sdkClient := basecamp.NewClient(sdkCfg, &authAdapter{mgr: authMgr}, sdkOptions...)

	// Pasted URLs on the configured host (staging, beta) read as Basecamp's,
	// as hostutil.IsTrustedBasecampHost already trusts it.
	urlarg.TrustBaseURL(cfg.BaseURL)

	// Create name resolver using SDK client and account ID
	nameResolver := names.NewResolver(sdkClient, authMgr, cfg.AccountID)

	// Determine output format from config (default to auto)
	format := output.FormatAuto
	switch cfg.Format {
	case "json":
		format = output.FormatJSON
	case "markdown", "md":
		format = output.FormatMarkdown
	case "quiet":
		format = output.FormatQuiet
	}

	return &App{
		Config:     cfg,
		Auth:       authMgr,
		SDK:        sdkClient,
		SDKOptions: sdkOptions,
		Names:      nameResolver,
		Collector:  collector,
		Hooks:      cliHooks,
		Output: output.New(output.Options{
			Format: format,
			Writer: os.Stdout,
		}),
	}
}

// SDKClientFor returns a client configured like SDK but authenticating with
// the given provider instead of the stored credential — the way to exercise
// a token before deciding whether to keep it.
func (a *App) SDKClientFor(provider basecamp.TokenProvider) *basecamp.Client {
	cfg := a.SDK.Config()
	// The effective base URL, not the one SDK was built with: a profile
	// being created sets its own in memory before its login runs.
	cfg.BaseURL = a.Config.BaseURL
	return basecamp.NewClient(&cfg, provider, a.SDKOptions...)
}

// ApplyFlags applies global flag values to the app configuration.
func (a *App) ApplyFlags() {
	// Apply output format from flags (order matters: specific modes first)
	if a.Flags.Agent {
		// Agent mode = quiet JSON (data only, no envelope)
		a.Output = output.New(output.Options{
			Format:   output.FormatQuiet,
			Writer:   os.Stdout,
			JQFilter: a.Flags.JQFilter,
		})
	} else if a.Flags.IDsOnly {
		a.Output = output.New(output.Options{
			Format: output.FormatIDs,
			Writer: os.Stdout,
		})
	} else if a.Flags.Count {
		a.Output = output.New(output.Options{
			Format: output.FormatCount,
			Writer: os.Stdout,
		})
	} else if a.Flags.Quiet {
		a.Output = output.New(output.Options{
			Format:   output.FormatQuiet,
			Writer:   os.Stdout,
			JQFilter: a.Flags.JQFilter,
		})
	} else if a.Flags.JSON || a.Flags.JQFilter != "" {
		a.Output = output.New(output.Options{
			Format:   output.FormatJSON,
			Writer:   os.Stdout,
			JQFilter: a.Flags.JQFilter,
		})
	} else if a.Flags.Styled {
		// Force ANSI styled output (even when piped)
		a.Output = output.New(output.Options{
			Format: output.FormatStyled,
			Writer: os.Stdout,
		})
	} else if a.Flags.MD {
		// Literal Markdown syntax (portable, pipeable to glow/bat)
		a.Output = output.New(output.Options{
			Format: output.FormatMarkdown,
			Writer: os.Stdout,
		})
	}

	// Determine verbosity level from flags and BASECAMP_DEBUG env var
	verboseLevel := a.Flags.Verbose
	if debugEnv := os.Getenv("BASECAMP_DEBUG"); debugEnv != "" {
		// BASECAMP_DEBUG can be "1", "2", or "true" (treated as 2 for full debug)
		if level, err := strconv.Atoi(debugEnv); err == nil {
			if level > verboseLevel {
				verboseLevel = level
			}
		} else if debugEnv == "true" {
			verboseLevel = 2 // Full debug output
		}
	}

	// Apply verbose level to hooks for trace output
	if a.Hooks != nil {
		a.Hooks.SetLevel(verboseLevel)
	}

	// Initialize file-based tracer from BASECAMP_TRACE (or BASECAMP_DEBUG backcompat).
	// Pass the resolved cache dir so trace files land alongside other CLI state.
	if t := observability.ParseTraceEnvWithCacheDir(a.Config.CacheDir); t != nil {
		a.Tracer = t
		if a.Hooks != nil {
			a.Hooks.SetTracer(t)
		}
	}
}

// Close releases resources held by the App (e.g. trace file handles).
func (a *App) Close() {
	if a.Tracer != nil {
		a.Tracer.Close()
	}
}

// OK outputs a success response, automatically including stats if --stats flag is set.
func (a *App) OK(data any, opts ...output.ResponseOption) error {
	if a.Flags.Stats && !a.Flags.NoStats && a.Collector != nil {
		stats := a.Collector.Summary()
		opts = append(opts, output.WithStats(&stats))
	}
	if !a.Flags.Hints || a.Flags.NoHints {
		opts = append(opts, output.WithoutBreadcrumbs())
	}
	return a.Output.OK(data, opts...)
}

// Err outputs an error response, including stats in the envelope for JSON/Markdown
// or printing to stderr for styled output.
func (a *App) Err(err error) error {
	// Determine if we should include stats
	var opts []output.ErrorResponseOption
	var carrier output.ErrorMetaProvider
	if errors.As(err, &carrier) {
		opts = append(opts, output.WithErrorMeta(carrier.ErrorMetadata()))
	}
	if a.shouldIncludeStatsInError() {
		stats := a.Collector.Summary()
		opts = append(opts, output.WithErrorStats(&stats))
	}

	// Print the error response
	if outputErr := a.Output.Err(a.WithAuthRemedy(err), opts...); outputErr != nil {
		return outputErr
	}

	// Print stats to stderr for styled output only
	if a.shouldPrintStatsToStderr() {
		stats := a.Collector.Summary()
		a.printStatsToStderr(&stats)
	}
	return nil
}

// WithAuthRemedy replaces the generic login hint on an API 401 with one that
// fits the credential the request actually sent. The SDK classifies a 401
// far from the profile and the environment, so its conversion can only say
// "basecamp auth login": under an active profile that command would store
// the new credential somewhere the failing command never reads, and under
// BASECAMP_TOKEN — which every request sends ahead of any stored login — no
// login changes anything. Only errors carrying an SDK error are rewritten:
// the credential manager's own failures name the profile themselves, and
// come from stored-credential operations (auth refresh, auth token
// --stored) that ignore the environment token by design.
func (a *App) WithAuthRemedy(err error) error {
	var sdkErr *basecamp.Error
	e := output.AsError(err)
	if e.Code != output.CodeAuth || !errors.As(err, &sdkErr) || (e.Hint != "" && !strings.HasPrefix(e.Hint, output.DefaultAuthHint)) {
		return err
	}
	var remedy string
	switch {
	case os.Getenv("BASECAMP_TOKEN") != "":
		remedy = "BASECAMP_TOKEN is set and every request uses it instead of a stored login; unset it, or export a token the server accepts"
	case a.Auth != nil:
		remedy = a.Auth.LoginHint()
	default:
		return err
	}
	// A command may have appended guidance of its own to the default hint
	// (a partial reorder's rerun note); the remedy replaces the default
	// and keeps the rest.
	hinted := *e
	hinted.Hint = remedy + strings.TrimPrefix(e.Hint, output.DefaultAuthHint)
	return &hinted
}

// shouldIncludeStatsInError returns true if stats should be included in the error envelope.
func (a *App) shouldIncludeStatsInError() bool {
	if !a.Flags.Stats || a.Flags.NoStats || a.Collector == nil {
		return false
	}
	// Include stats in JSON/Markdown error envelopes (not for machine output modes)
	if a.IsMachineOutput() {
		return false
	}
	if a.Output != nil {
		switch a.Output.EffectiveFormat() {
		case output.FormatJSON, output.FormatMarkdown:
			return true
		default:
			return false
		}
	}
	return false
}

func (a *App) shouldPrintStatsToStderr() bool {
	if !a.Flags.Stats || a.Flags.NoStats || a.Collector == nil {
		return false
	}
	if a.IsMachineOutput() {
		return false
	}
	if a.Output != nil {
		switch a.Output.EffectiveFormat() {
		case output.FormatJSON, output.FormatMarkdown, output.FormatQuiet, output.FormatIDs, output.FormatCount:
			return false
		default:
			return true
		}
	}
	return true
}

// IsMachineOutput returns true if the output mode is intended for programmatic consumption.
// Checks both flags and config-driven format settings.
// Use this to suppress human-friendly notices (like truncation warnings) in machine output.
func (a *App) IsMachineOutput() bool {
	// Flag-driven machine output modes
	if a.Flags.Agent || a.Flags.Quiet || a.Flags.IDsOnly || a.Flags.Count || a.Flags.JSON || a.Flags.JQFilter != "" {
		return true
	}
	// An explicit --styled/--md is what ApplyFlags honors over a configured
	// machine format; this predicate must agree, or the same invocation is
	// human to the renderer and machine to every gate.
	if a.Flags.Styled || a.Flags.MD {
		return false
	}
	// Config-driven machine output formats
	if a.Config != nil {
		switch a.Config.Format {
		case "quiet", "json":
			return true
		}
	}
	return false
}

// printStatsToStderr outputs a compact stats line to stderr.
func (a *App) printStatsToStderr(stats *observability.SessionMetrics) {
	if stats == nil {
		return
	}

	parts := stats.FormatParts()
	if len(parts) > 0 {
		fmt.Fprintf(os.Stderr, "\n%s\n", strings.Join(parts, " · "))
	}
}

// IsInteractive returns true if the terminal supports interactive TUI.
func (a *App) IsInteractive() bool {
	// Explicit escape hatch: BASECAMP_NONINTERACTIVE forces non-interactive mode
	// even under a PTY, without changing the output format.
	if config.NonInteractiveEnv() {
		return false
	}

	// Not interactive if any non-interactive output mode is set
	if a.Flags.Agent || a.Flags.JSON || a.Flags.Quiet || a.Flags.IDsOnly || a.Flags.Count || a.Flags.JQFilter != "" {
		return false
	}

	// Both stdout and stdin must be terminals: a TUI draws to stdout and reads
	// keystrokes from stdin, so a pipe on either end can never drive one — and
	// when the command is consuming piped content (a "-" stdin input), a TUI
	// would eat that content as key events. A character device is not enough;
	// /dev/null is one and delivers nothing. See stdinarg.InteractiveStdio.
	return stdinarg.InteractiveStdio()
}

// WithApp stores the app in the context.
func WithApp(ctx context.Context, app *App) context.Context {
	return context.WithValue(ctx, appKey, app)
}

// FromContext retrieves the app from the context.
func FromContext(ctx context.Context) *App {
	app, _ := ctx.Value(appKey).(*App)
	return app
}

// Account returns an account-scoped client for the configured account.
// This is the preferred way to access the SDK for operations that require
// an account context (projects, todos, people, etc.).
//
// Call RequireAccount() first to validate the account is properly configured.
// ForAccount() will panic if accountID is empty or non-numeric.
//
// For account-agnostic operations (like Authorization().GetInfo()),
// use app.SDK directly. Resolve the authorization endpoint via
// app.Auth.AuthorizationEndpoint() rather than passing nil options.
func (a *App) Account() *basecamp.AccountClient {
	return a.SDK.ForAccount(a.Config.AccountID)
}

// RequireAccount validates that an account is configured and is a valid numeric ID.
// Returns an error if no account ID is set or if it contains non-digit characters.
// Commands that perform account-scoped operations should call this
// before using Account().
//
// Note: ForAccount() panics on invalid account IDs, so this validation must
// match exactly - only ASCII digits 0-9 are allowed (no signs, spaces, etc.).
func (a *App) RequireAccount() error {
	if a.Config == nil || a.Config.AccountID == "" {
		return output.ErrUsage("Account ID required. Set via --account flag, BASECAMP_ACCOUNT_ID env, or config file.")
	}

	// Validate that account ID contains only digits (matches ForAccount requirements)
	for _, c := range a.Config.AccountID {
		if c < '0' || c > '9' {
			return output.ErrUsage(fmt.Sprintf("Invalid account ID %q: must contain only digits", a.Config.AccountID))
		}
	}

	return nil
}

// Resolve returns a Resolver for interactive prompts when CLI options are missing.
// The resolver uses the app's SDK, auth manager, and config to fetch available
// options and prompt the user to select interactively.
//
// Usage:
//
//	accountID, err := app.Resolve().Account(ctx)
//	if err != nil {
//	    return err
//	}
func (a *App) Resolve() *resolve.Resolver {
	return resolve.New(
		a.SDK,
		a.Auth,
		a.Config,
		resolve.WithFlags(&resolve.Flags{
			Account:  a.Flags.Account,
			Project:  a.Flags.Project,
			Todolist: a.Flags.Todolist,
			// Machine output flags - disable interactive prompts
			Agent:   a.Flags.Agent,
			JSON:    a.Flags.JSON || a.Flags.JQFilter != "",
			Quiet:   a.Flags.Quiet,
			IDsOnly: a.Flags.IDsOnly,
			Count:   a.Flags.Count,
		}),
	)
}

// resolveResilienceDir determines the resilience state directory.
// When cache_dir was explicitly overridden (via flag, env, or config file —
// any source tracked in cfg.Sources["cache_dir"]), resilience state co-locates
// under the cache tree for backward compatibility. Otherwise, NewStore("")
// calls defaultStateDir() which uses XDG_STATE_HOME on Linux/BSD.
func resolveResilienceDir(cfg *config.Config) string {
	if cfg.Sources["cache_dir"] != "" {
		return filepath.Join(cfg.CacheDir, resilience.DefaultDirName)
	}
	return ""
}
