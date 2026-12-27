// Package commands implements the CLI commands.
package commands

import (
	"bufio"
	"context"
	"debug/pe"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"
	"github.com/zalando/go-keyring"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/auth"
	"github.com/basecamp/basecamp-cli/internal/config"
	"github.com/basecamp/basecamp-cli/internal/harness"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/version"
)

// Check represents a single diagnostic check result.
type Check struct {
	Name    string `json:"name"`
	Status  string `json:"status"` // "pass", "fail", "skip", "warn"
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

// DoctorResult holds the complete diagnostic results.
type DoctorResult struct {
	Checks  []Check `json:"checks"`
	Passed  int     `json:"passed"`
	Failed  int     `json:"failed"`
	Warned  int     `json:"warned"`
	Skipped int     `json:"skipped"`
}

// Summary returns a human-readable summary of the results.
func (r *DoctorResult) Summary() string {
	if r.Failed == 0 && r.Warned == 0 && r.Passed > 0 {
		if r.Skipped > 0 {
			return fmt.Sprintf("All %d checks passed, %d skipped", r.Passed, r.Skipped)
		}
		return fmt.Sprintf("All %d checks passed", r.Passed)
	}
	parts := []string{}
	if r.Passed > 0 {
		parts = append(parts, fmt.Sprintf("%d passed", r.Passed))
	}
	if r.Failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", r.Failed))
	}
	if r.Warned > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", r.Warned, pluralize(r.Warned, "warning", "warnings")))
	}
	if r.Skipped > 0 {
		parts = append(parts, fmt.Sprintf("%d skipped", r.Skipped))
	}
	return strings.Join(parts, ", ")
}

// NewDoctorCmd creates the doctor command.
func NewDoctorCmd() *cobra.Command {
	var verbose bool

	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check CLI health and diagnose issues",
		Long: `Run diagnostic checks on authentication, configuration, and API connectivity.

The doctor command helps troubleshoot common issues by checking:
  - CLI version (and whether updates are available)
  - Binary signature (Windows: Authenticode presence)
  - Configuration files (existence and validity)
  - Authentication credentials
  - Token validity and expiration
  - API connectivity
  - Cache directory health
  - Shell completion status

If the system keyring stalls, set BASECAMP_NO_KEYRING=1 before running doctor.
This explicitly selects plaintext credential storage (credentials.json, mode
0600); it does not copy credentials out of the keyring. Linux keyring checks
have a 10-second deadline, including the best-effort legacy-install lookup.

Examples:
  basecamp doctor              # Run all diagnostic checks
  basecamp doctor --json       # Output results as JSON
  basecamp doctor --verbose    # Show additional debug information`,
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())
			if app == nil {
				return fmt.Errorf("app not initialized")
			}

			checks := runDoctorChecks(cmd.Context(), app, verbose)
			result := summarizeChecks(checks)

			// For styled/TTY output, render a human-friendly format
			if app.Output.EffectiveFormat() == output.FormatStyled {
				renderDoctorStyled(cmd.OutOrStdout(), result)
				return nil
			}

			// Build breadcrumbs based on failures
			breadcrumbs := buildDoctorBreadcrumbs(checks, app.Auth.LoginCommand())

			opts := []output.ResponseOption{
				output.WithSummary(result.Summary()),
			}
			if len(breadcrumbs) > 0 {
				opts = append(opts, output.WithBreadcrumbs(breadcrumbs...))
			}

			return app.OK(result, opts...)
		},
	}

	cmd.Flags().BoolVar(&verbose, "verbose", false, "Show additional debug information")

	return cmd
}

// runDoctorChecks executes all diagnostic checks.
func runDoctorChecks(ctx context.Context, app *appctx.App, verbose bool) []Check {
	checks := []Check{}

	// 1. Version check
	checks = append(checks, checkVersion(verbose)) //nolint:contextcheck // checkVersion uses fetchLatestVersion which creates its own bounded context intentionally

	// 2. Binary signature (Windows release builds only)
	if sigCheck := checkBinarySignature(); sigCheck != nil {
		checks = append(checks, *sigCheck)
	}

	// 3. SDK provenance
	checks = append(checks, checkSDKProvenance(verbose))

	// 4. Go runtime info (verbose only, always passes)
	if verbose {
		checks = append(checks, checkRuntime())
	}

	// 5. Config files check
	checks = append(checks, checkConfigFiles(app, verbose)...)

	// 6. Credentials check
	credCheck, unreadable := checkStoredCredentials(ctx, app, verbose)
	checks = append(checks, credCheck)

	// 7. Authentication check (only if credentials exist)
	var canTestAPI bool
	if credCheck.Status == "pass" || credCheck.Status == "warn" {
		authCheck := checkAuthentication(ctx, app, verbose)
		checks = append(checks, authCheck)
		canTestAPI = authCheck.Status == "pass" || authCheck.Status == "warn"
	} else if unreadable {
		checks = append(checks, Check{
			Name:    "Authentication",
			Status:  "skip",
			Message: "Skipped (credentials could not be read)",
		})
	} else {
		checks = append(checks, Check{
			Name:    "Authentication",
			Status:  "skip",
			Message: "Skipped (no credentials)",
			// The command that re-establishes THIS credential: a stored
			// agent credential with nothing usable in it is still an
			// agent's, and the interactive login would replace it with a
			// person's.
			Hint: app.Auth.LoginHint(),
		})
	}

	// 8. API connectivity (only if authenticated)
	if canTestAPI {
		checks = append(checks, checkAPIConnectivity(ctx, app, verbose))
	} else {
		checks = append(checks, Check{
			Name:    "API Connectivity",
			Status:  "skip",
			Message: "Skipped (not authenticated)",
		})
	}

	// 9. Account access (only if API works)
	if canTestAPI && app.Config.AccountID != "" {
		checks = append(checks, checkAccountAccess(ctx, app, verbose))
	} else if app.Config.AccountID == "" {
		checks = append(checks, Check{
			Name:    "Account Access",
			Status:  "skip",
			Message: "Skipped (no account configured)",
			Hint:    "Set account_id in config or use --account flag",
		})
	} else {
		checks = append(checks, Check{
			Name:    "Account Access",
			Status:  "skip",
			Message: "Skipped (API not available)",
		})
	}

	// 10. Cache health
	checks = append(checks, checkCacheHealth(app, verbose))

	// 11. Shell completion
	checks = append(checks, checkShellCompletion(verbose))

	// 12. Connector profiles set up on this computer, one line each
	checks = append(checks, checkConnectorProfiles()...)

	// 13. Legacy bcq detection
	if legacyCheck := checkLegacyInstall(ctx); legacyCheck != nil {
		checks = append(checks, *legacyCheck)
	}

	// 14. AI Agent integration (for each detected agent)
	if baselineSkillInstalled() {
		checks = append(checks, checkSkillVersion())
	}
	for _, agent := range harness.DetectedAgents() {
		var agentChecks []*harness.StatusCheck
		if agent.Diagnostics != nil {
			agentChecks = agent.Diagnostics(ctx)
		} else if agent.Checks != nil {
			agentChecks = agent.Checks()
		}
		for _, c := range agentChecks {
			checks = append(checks, Check{
				Name:    c.Name,
				Status:  c.Status,
				Message: c.Message,
				Hint:    c.Hint,
			})
		}
	}

	return checks
}

// checkVersion checks the CLI version.
func checkVersion(verbose bool) Check {
	check := Check{
		Name:   "CLI Version",
		Status: "pass",
	}

	v := version.Version
	if v == "dev" {
		check.Message = "dev (built from source)"
		if verbose {
			check.Message += fmt.Sprintf(" [commit: %s, date: %s]", version.Commit, version.Date)
		}
		return check
	}

	check.Message = v

	// Try to check for latest version (non-blocking, best effort)
	latest, err := versionChecker()
	if err == nil && isUpdateAvailable(v, latest) {
		check.Status = "warn"
		check.Message = fmt.Sprintf("%s (update available: %s)", v, latest)
		check.Hint = "Run: basecamp upgrade"
	}

	return check
}

// checkBinarySignature reports whether the running Windows executable carries
// an Authenticode signature. It is a signing-regression canary for pipeline
// drift (a release that shipped unsigned), not a validity check: if doctor
// runs at all, Smart App Control didn't block this binary, and Windows — not
// this probe — enforces signature validity and expiry.
func checkBinarySignature() *Check {
	return binarySignatureCheck(runtime.GOOS)
}

// binarySignatureCheck is the platform-injectable core of
// checkBinarySignature. Nil off-Windows and for dev builds (built from
// source; never signed, and a warn there would be pure noise).
func binarySignatureCheck(goos string) *Check {
	if goos != "windows" || version.IsDev() {
		return nil
	}

	var check Check
	exe, err := os.Executable()
	if err == nil {
		var signed bool
		if signed, err = hasAuthenticodeSignature(exe); err == nil {
			check = signatureCheck(signed)
		}
	}
	if err != nil {
		check = Check{
			Name:    "Binary Signature",
			Status:  "warn",
			Message: fmt.Sprintf("Could not inspect executable for a signature: %v", err),
		}
	}
	return &check
}

// signatureCheck composes the Binary Signature result. Presence-only wording:
// never claim the signature is valid or unexpired — the probe cannot see that.
func signatureCheck(signed bool) Check {
	if signed {
		return Check{
			Name:    "Binary Signature",
			Status:  "pass",
			Message: "Authenticode signature present",
		}
	}
	return Check{
		Name:    "Binary Signature",
		Status:  "warn",
		Message: "No Authenticode signature (unsigned executable)",
		Hint:    "Windows can block unsigned executables (Smart App Control, SmartScreen). Run: basecamp upgrade",
	}
}

// hasAuthenticodeSignature reports whether the PE file at path has a
// WIN_CERTIFICATE overlay, i.e. a nonzero security data directory
// (IMAGE_DIRECTORY_ENTRY_SECURITY). Pure debug/pe — works on any platform.
func hasAuthenticodeSignature(path string) (bool, error) {
	f, err := pe.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()

	var dirs []pe.DataDirectory
	switch oh := f.OptionalHeader.(type) {
	case *pe.OptionalHeader32:
		dirs = oh.DataDirectory[:]
	case *pe.OptionalHeader64:
		dirs = oh.DataDirectory[:]
	default:
		return false, fmt.Errorf("unrecognized PE optional header type %T", f.OptionalHeader)
	}

	if len(dirs) <= pe.IMAGE_DIRECTORY_ENTRY_SECURITY {
		return false, nil
	}
	sec := dirs[pe.IMAGE_DIRECTORY_ENTRY_SECURITY]
	return sec.VirtualAddress != 0 && sec.Size != 0, nil
}

// checkSDKProvenance reports the embedded SDK version and revision.
func checkSDKProvenance(verbose bool) Check {
	return formatSDKProvenance(version.GetSDKProvenance(), verbose)
}

// formatSDKProvenance formats SDK provenance into a doctor check result.
func formatSDKProvenance(p *version.SDKProvenance, verbose bool) Check {
	check := Check{
		Name:   "SDK",
		Status: "pass",
	}

	if p == nil {
		check.Status = "warn"
		check.Message = "Provenance data unavailable"
		return check
	}

	if p.SDK.Version == "" {
		check.Status = "warn"
		check.Message = "Provenance data incomplete (missing version)"
		return check
	}

	if verbose {
		parts := []string{p.SDK.Version}

		metaParts := []string{}
		if p.SDK.Revision != "" {
			metaParts = append(metaParts, fmt.Sprintf("revision: %s", p.SDK.Revision))
		}
		if p.SDK.UpdatedAt != "" {
			// Show just the date portion
			date := p.SDK.UpdatedAt
			if len(date) >= 10 {
				date = date[:10]
			}
			metaParts = append(metaParts, fmt.Sprintf("updated: %s", date))
		}

		if len(metaParts) > 0 {
			parts = append(parts, fmt.Sprintf("[%s]", strings.Join(metaParts, ", ")))
		}
		check.Message = strings.Join(parts, " ")
	} else {
		if p.SDK.Revision != "" {
			check.Message = fmt.Sprintf("%s (%s)", p.SDK.Version, p.SDK.Revision)
		} else {
			check.Message = p.SDK.Version
		}
	}

	return check
}

// releaseAsset is a downloadable file attached to a GitHub release.
type releaseAsset struct {
	Name        string `json:"name"`
	DownloadURL string `json:"browser_download_url"`
}

// releaseInfo describes the latest GitHub release: its version (tag without
// the "v" prefix) and downloadable assets.
type releaseInfo struct {
	Version string
	Assets  []releaseAsset
}

// asset returns the release asset with the given exact name.
func (r releaseInfo) asset(name string) (releaseAsset, bool) {
	for _, a := range r.Assets {
		if a.Name == name {
			return a, true
		}
	}
	return releaseAsset{}, false
}

// releasesLatestURL is swappable so tests can point release fetching at a
// local httptest server.
var releasesLatestURL = "https://api.github.com/repos/basecamp/basecamp-cli/releases/latest"

// fetchLatestRelease fetches the latest release metadata from GitHub.
// Uses its own context since version checks are best-effort and independent of caller lifecycle.
func fetchLatestRelease() (releaseInfo, error) { //nolint:contextcheck // intentionally creates bounded context for best-effort check
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, "GET", releasesLatestURL, nil)
	if err != nil {
		return releaseInfo{}, err
	}
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	req.Header.Set("User-Agent", version.UserAgent())
	attachGitHubAuth(req)

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return releaseInfo{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return releaseInfo{}, fmt.Errorf("unexpected status: %d", resp.StatusCode)
	}

	var release struct {
		TagName string         `json:"tag_name"`
		Assets  []releaseAsset `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&release); err != nil { // 1 MB limit
		return releaseInfo{}, err
	}

	// Strip "v" prefix if present
	return releaseInfo{
		Version: strings.TrimPrefix(release.TagName, "v"),
		Assets:  release.Assets,
	}, nil
}

// attachGitHubAuth adds a bearer token to api.github.com requests when the
// environment carries one (GH_TOKEN, then GITHUB_TOKEN — the gh CLI's
// precedence). Anonymous requests are rate-limited per source IP, which
// bites shared CI runner egress. Host-guarded so a token is never sent to
// any other host (tests point releasesLatestURL at local servers).
func attachGitHubAuth(req *http.Request) {
	if req.URL.Host != "api.github.com" {
		return
	}
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if token := os.Getenv(name); token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
			return
		}
	}
}

// fetchLatestVersion returns just the latest release version, for callers
// that don't need asset metadata.
func fetchLatestVersion() (string, error) {
	release, err := releaseFetcher()
	if err != nil {
		return "", err
	}
	return release.Version, nil
}

// checkRuntime returns Go runtime information.
func checkRuntime() Check {
	return Check{
		Name:    "Runtime",
		Status:  "pass",
		Message: fmt.Sprintf("Go %s (%s/%s)", runtime.Version(), runtime.GOOS, runtime.GOARCH),
	}
}

// checkConfigFiles checks for configuration file existence and validity.
func checkConfigFiles(app *appctx.App, verbose bool) []Check {
	checks := []Check{}

	// Global config
	globalPath := config.GlobalConfigDir()
	configPath := filepath.Join(globalPath, "config.json")

	if _, err := os.Stat(configPath); err == nil {
		// File exists, try to parse it
		data, readErr := os.ReadFile(configPath)
		if readErr != nil {
			checks = append(checks, Check{
				Name:    "Global Config",
				Status:  "fail",
				Message: fmt.Sprintf("Cannot read: %s", configPath),
				Hint:    fmt.Sprintf("Check file permissions: %v", readErr),
			})
		} else {
			var cfg map[string]any
			if jsonErr := json.Unmarshal(data, &cfg); jsonErr != nil {
				checks = append(checks, Check{
					Name:    "Global Config",
					Status:  "fail",
					Message: fmt.Sprintf("Invalid JSON: %s", configPath),
					Hint:    fmt.Sprintf("JSON error: %v", jsonErr),
				})
			} else {
				msg := configPath
				if verbose {
					msg = fmt.Sprintf("%s (%d keys)", configPath, len(cfg))
				}
				checks = append(checks, Check{
					Name:    "Global Config",
					Status:  "pass",
					Message: msg,
				})
			}
		}
	} else {
		checks = append(checks, Check{
			Name:    "Global Config",
			Status:  "warn",
			Message: "Not found (using defaults)",
			Hint:    fmt.Sprintf("Create %s to persist settings", configPath),
		})
	}

	// Repo config (at git root)
	repoConfigPath := findRepoConfig()
	if repoConfigPath != "" {
		check := validateConfigFile(repoConfigPath, "Repo Config", verbose)
		checks = append(checks, check)
	} else if verbose {
		checks = append(checks, Check{
			Name:    "Repo Config",
			Status:  "skip",
			Message: "Not found",
			Hint:    "Create .basecamp/config.json at repo root for team settings",
		})
	}

	// Local config (in current directory or parents, excluding repo config)
	localConfigPath := findLocalConfig(repoConfigPath)
	if localConfigPath != "" {
		check := validateConfigFile(localConfigPath, "Local Config", verbose)
		checks = append(checks, check)
	} else if verbose {
		checks = append(checks, Check{
			Name:    "Local Config",
			Status:  "skip",
			Message: "Not found",
			Hint:    "Create .basecamp/config.json for directory-specific settings",
		})
	}

	// Show effective config values in verbose mode
	if verbose && app.Config != nil {
		details := []string{}
		if app.Config.BaseURL != "" {
			src := app.Config.Sources["base_url"]
			if src == "" {
				src = "default"
			}
			details = append(details, fmt.Sprintf("base_url=%s [%s]", app.Config.BaseURL, src))
		}
		if app.Config.AccountID != "" {
			src := app.Config.Sources["account_id"]
			if src == "" {
				src = "default"
			}
			details = append(details, fmt.Sprintf("account_id=%s [%s]", app.Config.AccountID, src))
		}
		if app.Config.ProjectID != "" {
			src := app.Config.Sources["project_id"]
			if src == "" {
				src = "default"
			}
			details = append(details, fmt.Sprintf("project_id=%s [%s]", app.Config.ProjectID, src))
		}
		if len(details) > 0 {
			checks = append(checks, Check{
				Name:    "Effective Config",
				Status:  "pass",
				Message: strings.Join(details, ", "),
			})
		}
	}

	return checks
}

// findRepoConfig looks for .basecamp/config.json at the git root.
func findRepoConfig() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}

	for {
		gitPath := filepath.Join(dir, ".git")
		if _, err := os.Stat(gitPath); err == nil {
			cfgPath := filepath.Join(dir, ".basecamp", "config.json")
			if _, err := os.Stat(cfgPath); err == nil {
				return cfgPath
			}
			return ""
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// findLocalConfig looks for .basecamp/config.json in current directory or parents.
func findLocalConfig(excludePath string) string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}

	for {
		cfgPath := filepath.Join(dir, ".basecamp", "config.json")
		if _, err := os.Stat(cfgPath); err == nil && cfgPath != excludePath {
			return cfgPath
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// validateConfigFile checks if a config file is valid JSON.
func validateConfigFile(path, name string, verbose bool) Check {
	data, err := os.ReadFile(path)
	if err != nil {
		return Check{
			Name:    name,
			Status:  "fail",
			Message: fmt.Sprintf("Cannot read: %s", path),
			Hint:    fmt.Sprintf("Check file permissions: %v", err),
		}
	}

	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Check{
			Name:    name,
			Status:  "fail",
			Message: fmt.Sprintf("Invalid JSON: %s", path),
			Hint:    fmt.Sprintf("JSON error: %v", err),
		}
	}

	msg := path
	if verbose {
		msg = fmt.Sprintf("%s (%d keys)", path, len(cfg))
	}
	return Check{
		Name:    name,
		Status:  "pass",
		Message: msg,
	}
}

// checkCredentials checks for stored credentials.
func checkCredentials(ctx context.Context, app *appctx.App, verbose bool) Check {
	check, _ := checkStoredCredentials(ctx, app, verbose)
	return check
}

// checkStoredCredentials is checkCredentials that also reports whether the
// failure was a store that could not be read, as opposed to a missing or
// unusable credential that a login would repair.
func checkStoredCredentials(ctx context.Context, app *appctx.App, verbose bool) (Check, bool) {
	check := Check{
		Name: "Credentials",
	}

	// Check for BASECAMP_TOKEN env var first
	if envToken := os.Getenv("BASECAMP_TOKEN"); envToken != "" {
		check.Status = "pass"
		check.Message = "Using BASECAMP_TOKEN environment variable"
		return check, false
	}

	// An unreadable store is not a missing login: preserve a keyring timeout
	// and its explicit file-storage workaround instead of asking for OAuth.
	authenticated, authErr := app.Auth.CheckAuthenticated(ctx)
	if authErr != nil {
		problem := output.AsError(authErr)
		check.Status = "fail"
		check.Message = "Could not read stored credentials: " + problem.Message
		check.Hint = problem.Hint
		if problem.Code == output.CodeAuth {
			// A stored but unusable credential already carries the remedy
			// for its kind; it is not a failure to read the store.
			check.Message = problem.Message
			return check, false
		}
		return check, true
	}
	if !authenticated {
		check.Status = "fail"
		check.Message = "No credentials found"
		check.Hint = app.Auth.LoginHint()
		return check, false
	}

	// Try to load credentials for details
	credKey := app.Auth.CredentialKey()
	store := app.Auth.GetStore()
	creds, err := store.LoadContext(ctx, credKey)
	if err != nil {
		check.Status = "fail"
		check.Message = "Could not read stored credentials: " + err.Error()
		return check, true
	}

	check.Status = "pass"
	if store.UsingKeyring() {
		if verbose {
			if creds.OAuthType == "launchpad" || creds.Scope == "" {
				check.Message = fmt.Sprintf("Stored in keyring (type: %s)", creds.OAuthType)
			} else {
				check.Message = fmt.Sprintf("Stored in keyring (scope: %s, type: %s)", creds.Scope, creds.OAuthType)
			}
		} else {
			check.Message = "Stored in system keyring"
		}
	} else {
		credsPath := filepath.Join(config.GlobalConfigDir(), "credentials.json")
		if verbose {
			if creds.OAuthType == "launchpad" || creds.Scope == "" {
				check.Message = fmt.Sprintf("%s (type: %s)", credsPath, creds.OAuthType)
			} else {
				check.Message = fmt.Sprintf("%s (scope: %s, type: %s)", credsPath, creds.Scope, creds.OAuthType)
			}
		} else {
			check.Message = credsPath
		}
	}
	return check, false
}

// checkAuthentication checks token validity.
func checkAuthentication(ctx context.Context, app *appctx.App, verbose bool) Check {
	return checkAuthenticationWith(ctx, app, verbose, app.Auth.GetStore().LoadContext, app.Auth.Refresh)
}

func checkAuthenticationWith(ctx context.Context, app *appctx.App, verbose bool,
	load func(context.Context, string) (*auth.Credentials, error), refresh func(context.Context) error,
) Check {
	check := Check{
		Name: "Authentication",
	}

	// Using env token - can't check expiration
	if envToken := os.Getenv("BASECAMP_TOKEN"); envToken != "" {
		check.Status = "pass"
		check.Message = "Valid (via BASECAMP_TOKEN)"
		return check
	}

	// Load credentials to check expiration
	credKey := app.Auth.CredentialKey()
	creds, err := load(ctx, credKey)
	if err != nil {
		problem := output.AsError(err)
		check.Status = "fail"
		check.Message = "Could not read stored credentials: " + problem.Message
		check.Hint = problem.Hint
		if errors.Is(err, auth.ErrNoCredential) || errors.Is(err, auth.ErrInvalidCredentials) {
			check.Hint = app.Auth.LoginHint()
		}
		return check
	}

	// Check token expiration
	if creds.ExpiresAt > 0 {
		expiresIn := time.Until(time.Unix(creds.ExpiresAt, 0))

		if expiresIn < 0 {
			// Token expired - try to refresh
			if err := refresh(ctx); err != nil {
				problem := output.AsError(err)
				check.Status = "fail"
				check.Message = "Token expired and refresh failed: " + problem.Message
				check.Hint = problem.Hint
				// Only a refused credential calls for login. A storage or
				// network failure must retain its own cause and remedy.
				if problem.Code == output.CodeAuth {
					check.Hint = remedyFor(app, err)
				}
				return check
			}
			check.Status = "pass"
			check.Message = "Valid (auto-refreshed)"
			return check
		}

		if expiresIn < 5*time.Minute {
			check.Status = "warn"
			check.Message = fmt.Sprintf("Token expires in %s", expiresIn.Round(time.Second))
			check.Hint = "Token will auto-refresh on next API call"
			return check
		}

		check.Status = "pass"
		msg := "Valid"
		if verbose {
			msg = fmt.Sprintf("Valid (expires in %s)", expiresIn.Round(time.Minute))
		}
		check.Message = msg
		return check
	}

	// No expiration info
	check.Status = "pass"
	check.Message = "Valid"
	return check
}

// checkAPIConnectivity tests API connectivity via the authorization endpoint,
// or for an agent profile via its person record (see agentProfile).
func checkAPIConnectivity(ctx context.Context, app *appctx.App, verbose bool) Check {
	check := Check{
		Name: "API Connectivity",
	}

	endpoint, epErr := app.Auth.AuthorizationEndpoint(ctx)
	if epErr != nil {
		check.Status = "fail"
		check.Message = "Cannot determine authorization endpoint"
		check.Hint = fmt.Sprintf("Error: %v", epErr)
		return check
	}

	start := time.Now()
	var err error
	if agentProfile(app) {
		if err = app.RequireAccount(); err == nil {
			_, err = app.Account().People().Me(ctx)
		}
	} else {
		_, err = app.SDK.Authorization().GetInfo(ctx, &basecamp.GetInfoOptions{
			Endpoint: endpoint,
		})
	}
	latency := time.Since(start)

	if err != nil {
		check.Status = "fail"
		check.Message = "Cannot connect to Basecamp API"
		check.Hint = fmt.Sprintf("Error: %v", err)
		return check
	}

	check.Status = "pass"
	if verbose {
		check.Message = fmt.Sprintf("Basecamp API reachable (%dms)", latency.Milliseconds())
	} else {
		check.Message = "Basecamp API reachable"
	}
	return check
}

// checkAccountAccess verifies access to the configured account.
func checkAccountAccess(ctx context.Context, app *appctx.App, verbose bool) Check {
	check := Check{
		Name: "Account Access",
	}

	// Validate account ID before calling Account() which panics on non-numeric IDs
	if err := app.RequireAccount(); err != nil {
		check.Status = "fail"
		check.Message = "Invalid account configuration"
		check.Hint = err.Error()
		return check
	}

	// Try to list projects (simple account-scoped operation)
	start := time.Now()
	result, err := app.Account().Projects().List(ctx, nil)
	latency := time.Since(start)

	if err != nil {
		check.Status = "fail"
		check.Message = fmt.Sprintf("Cannot access account %s", app.Config.AccountID)
		check.Hint = fmt.Sprintf("Error: %v", err)
		return check
	}

	check.Status = "pass"
	msg := fmt.Sprintf("Account %s accessible", app.Config.AccountID)
	if verbose {
		msg = fmt.Sprintf("Account %s accessible (%d projects, %dms)", app.Config.AccountID, len(result.Projects), latency.Milliseconds())
	}
	check.Message = msg
	return check
}

// checkCacheHealth checks the cache directory.
func checkCacheHealth(app *appctx.App, verbose bool) Check {
	check := Check{
		Name: "Cache",
	}

	cacheDir := app.Config.CacheDir
	if cacheDir == "" {
		check.Status = "warn"
		check.Message = "Cache directory not configured"
		return check
	}

	if !app.Config.CacheEnabled {
		check.Status = "pass"
		check.Message = "Disabled"
		return check
	}

	info, err := os.Stat(cacheDir)
	if err != nil {
		if os.IsNotExist(err) {
			if probeErr := probeCacheWritable(cacheDir); probeErr != nil {
				return cacheNotWritable(check, cacheDir, probeErr)
			}
			check.Status = "pass"
			check.Message = fmt.Sprintf("%s (will be created on first use)", cacheDir)
			return check
		}
		check.Status = "warn"
		check.Message = fmt.Sprintf("Cannot access: %s", cacheDir)
		check.Hint = fmt.Sprintf("Error: %v", err)
		return check
	}

	if !info.IsDir() {
		check.Status = "fail"
		check.Message = fmt.Sprintf("%s exists but is not a directory", cacheDir)
		return check
	}

	if probeErr := probeCacheWritable(cacheDir); probeErr != nil {
		return cacheNotWritable(check, cacheDir, probeErr)
	}

	// Count cache entries and size
	var totalSize int64
	var entryCount int
	_ = filepath.WalkDir(cacheDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // Best-effort counting, continue on errors
		}
		if !d.IsDir() {
			if info, err := d.Info(); err == nil {
				totalSize += info.Size()
			}
			entryCount++
		}
		return nil
	})

	check.Status = "pass"
	msg := cacheDir
	if verbose || entryCount > 0 {
		sizeMB := float64(totalSize) / (1024 * 1024)
		msg = fmt.Sprintf("%s (%.1f MB, %d entries)", cacheDir, sizeMB, entryCount)
	}
	check.Message = msg
	return check
}

// probeCacheWritable reports whether the SDK's HTTP cache can write under
// cacheDir. The SDK writes each response to cacheDir/responses/days/<UTC day>,
// creating the directories on first use, and when it can't write there it skips
// caching without a word: no ETags are kept, so every read is a full response
// instead of a 304. The probe creates a file in the deepest of those
// directories that exists, which needs the same permission as creating the rest
// beneath it, and removes it, so doctor creates no directory itself.
func probeCacheWritable(cacheDir string) error {
	dir := filepath.Join(cacheDir, "responses", "days", time.Now().UTC().Format(time.DateOnly))
	for {
		info, err := os.Stat(dir)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("%s is not a directory", dir)
			}
			break
		}
		if !os.IsNotExist(err) {
			return err
		}
		if _, lerr := os.Lstat(dir); lerr == nil {
			return fmt.Errorf("%s is a symbolic link to nothing", dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return err
		}
		dir = parent
	}

	probe, err := os.CreateTemp(dir, ".doctor-probe-*")
	if err != nil {
		return err
	}
	name := probe.Name()
	closeErr := probe.Close()
	if removeErr := os.Remove(name); removeErr != nil {
		return removeErr
	}
	return closeErr
}

// cacheNotWritable is the Cache check's warning when the HTTP cache can't write.
func cacheNotWritable(check Check, cacheDir string, err error) Check {
	check.Status = "warn"
	check.Message = fmt.Sprintf("Not writable: %s (responses aren't cached, so every read is a full download)", cacheDir)
	check.Hint = fmt.Sprintf("%v. Make the directory yours and writable (chown, chmod u+w), or set BASECAMP_CACHE_DIR or --cache-dir to one that is", err)
	return check
}

// checkShellCompletion checks if shell completion is installed.
func checkShellCompletion(verbose bool) Check {
	check := Check{
		Name: "Shell Completion",
	}

	shell := detectShell()
	if shell == "" {
		check.Status = "skip"
		check.Message = "Could not detect shell"
		return check
	}

	// Check if completion is likely installed based on shell
	var completionInstalled bool
	var completionPath string

	home := os.Getenv("HOME")
	if home != "" {
		home = filepath.Clean(home)
	}

	switch shell {
	case "bash":
		// Check common bash completion paths
		paths := []string{
			"/opt/homebrew/etc/bash_completion.d/basecamp",
			"/usr/local/etc/bash_completion.d/basecamp",
			"/etc/bash_completion.d/basecamp",
		}
		if home != "" {
			paths = append(paths, filepath.Join(home, ".local/share/bash-completion/completions/basecamp"))
		}
		for _, p := range paths {
			if _, err := os.Stat(p); err == nil {
				completionInstalled = true
				completionPath = p
				break
			}
		}
	case "zsh":
		// Check common zsh completion paths
		paths := []string{
			"/opt/homebrew/share/zsh/site-functions/_basecamp",
			"/usr/local/share/zsh/site-functions/_basecamp",
		}
		if home != "" {
			paths = append(paths, filepath.Join(home, ".zsh/completions/_basecamp"))
		}
		for _, p := range paths {
			if _, err := os.Stat(p); err == nil {
				completionInstalled = true
				completionPath = p
				break
			}
		}
		// Check for eval-based installation in .zshrc
		if !completionInstalled {
			if zshrcHasCompletionEval() {
				completionInstalled = true
				completionPath = "~/.zshrc (via eval)"
			}
		}
	case "fish":
		if home != "" {
			completionPath = filepath.Join(home, ".config/fish/completions/basecamp.fish")
			if _, err := os.Stat(completionPath); err == nil {
				completionInstalled = true
			}
		}
	}

	if completionInstalled {
		check.Status = "pass"
		msg := fmt.Sprintf("%s (installed)", shell)
		if verbose && completionPath != "" {
			msg = fmt.Sprintf("%s (%s)", shell, completionPath)
		}
		check.Message = msg
	} else {
		check.Status = "warn"
		check.Message = fmt.Sprintf("%s (not installed)", shell)
		check.Hint = fmt.Sprintf("Run: basecamp completion %s --help", shell)
	}

	return check
}

// detectShell returns the user's shell from $SHELL env var.
func detectShell() string {
	shell := os.Getenv("SHELL")
	if shell == "" {
		return ""
	}
	base := filepath.Base(shell)
	switch base {
	case "bash", "zsh", "fish":
		return base
	}
	return ""
}

// zshrcHasCompletionEval checks if ~/.zshrc contains an eval-based
// basecamp completion install (e.g., eval "$(basecamp completion zsh)").
func zshrcHasCompletionEval() bool {
	home := os.Getenv("HOME")
	if home == "" {
		return false
	}
	home = filepath.Clean(home)
	f, err := os.Open(filepath.Join(home, ".zshrc")) //nolint:gosec // G304: trusted path
	if err != nil {
		return false
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, "basecamp completion zsh") {
			return true
		}
	}
	return false
}

// summarizeChecks counts results by status.
func summarizeChecks(checks []Check) *DoctorResult {
	result := &DoctorResult{Checks: checks}
	for _, c := range checks {
		switch c.Status {
		case "pass":
			result.Passed++
		case "fail":
			result.Failed++
		case "warn":
			result.Warned++
		case "skip":
			result.Skipped++
		}
	}
	return result
}

// buildDoctorBreadcrumbs creates helpful next-step suggestions based on
// failures. login is the command that re-establishes the active
// credential — an agent profile's is not the interactive one, and doctor
// is read by people (and agents) looking for exactly the command to run.
func buildDoctorBreadcrumbs(checks []Check, login string) []output.Breadcrumb {
	var breadcrumbs []output.Breadcrumb

	for _, c := range checks {
		if c.Status != "fail" && c.Status != "warn" {
			continue
		}

		switch c.Name {
		case "Credentials", "Authentication":
			// Both checks must name login as the remedy before offering it
			// as a next step. Do not invent it for storage or network errors.
			if !strings.Contains(c.Hint, login) {
				continue
			}
			breadcrumbs = append(breadcrumbs, output.Breadcrumb{
				Action:      "login",
				Cmd:         login,
				Description: "Authenticate with Basecamp",
			})
		case "API Connectivity":
			breadcrumbs = append(breadcrumbs, output.Breadcrumb{
				Action:      "status",
				Cmd:         "basecamp auth status",
				Description: "Check authentication status",
			})
		case "Account Access":
			breadcrumbs = append(breadcrumbs, output.Breadcrumb{
				Action:      "config",
				Cmd:         "basecamp config show",
				Description: "Review configuration",
			})
		case "Skill Version":
			breadcrumbs = append(breadcrumbs, output.Breadcrumb{
				Action:      "install",
				Cmd:         "basecamp skill install",
				Description: "Update installed skill",
			})
		case "Binary Signature":
			breadcrumbs = append(breadcrumbs, output.Breadcrumb{
				Action:      "upgrade",
				Cmd:         "basecamp upgrade",
				Description: "Upgrade to a signed release",
			})
		case "Codex Plugin", "Codex Plugin Version":
			breadcrumbs = append(breadcrumbs, output.Breadcrumb{
				Action:      "setup_codex",
				Cmd:         "basecamp setup codex",
				Description: "Install or update the Codex plugin",
			})
		default:
			if agent, ok := skillAgentForCheck(c.Name); ok {
				breadcrumbs = append(breadcrumbs, output.Breadcrumb{
					Action:      "setup_" + agent.ID,
					Cmd:         "basecamp setup " + agent.ID,
					Description: "Install the shared Basecamp skill for " + agent.Name,
				})
			}
		}
	}

	// Deduplicate breadcrumbs
	seen := make(map[string]bool)
	unique := []output.Breadcrumb{}
	for _, b := range breadcrumbs {
		if !seen[b.Cmd] {
			seen[b.Cmd] = true
			unique = append(unique, b)
		}
	}

	return unique
}

// skillAgentForCheck returns the shared-skill agent whose check is named, so
// its remediation reads the harness table rather than a case per agent.
func skillAgentForCheck(name string) (harness.SkillAgent, bool) {
	for _, agent := range harness.SkillAgents() {
		if name == agent.Name+" Skill" {
			return agent, true
		}
	}
	return harness.SkillAgent{}, false
}

// pluralize returns singular or plural form based on count.
func pluralize(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}

// renderDoctorStyled outputs a human-friendly styled format for TTY.
func renderDoctorStyled(w io.Writer, result *DoctorResult) {
	renderChecksStyled(w, "Basecamp CLI Doctor", result)
}

// renderChecksStyled renders a titled list of checks and their summary, for
// every command that reports checks the way doctor does.
func renderChecksStyled(w io.Writer, title string, result *DoctorResult) {
	r := output.NewRenderer(w, false)

	// Status icon styles
	iconPass := r.Success
	iconFail := r.Error
	iconWarn := r.Warning
	iconSkip := r.Muted

	nameStyle := lipgloss.NewStyle().Bold(true)
	hintStyle := r.Hint

	statusIcon := map[string]func(string) string{
		"pass": func(_ string) string { return iconPass.Render("✓") },
		"fail": func(_ string) string { return iconFail.Render("✗") },
		"warn": func(_ string) string { return iconWarn.Render("!") },
		"skip": func(_ string) string { return iconSkip.Render("○") },
	}

	statusMsg := map[string]lipgloss.Style{
		"pass": r.Success,
		"fail": r.Error,
		"warn": r.Warning,
		"skip": r.Muted,
	}

	fmt.Fprintln(w)
	fmt.Fprintln(w, r.Summary.Render(title))
	fmt.Fprintln(w)

	for _, check := range result.Checks {
		icon := statusIcon[check.Status]("")
		msgStyle := statusMsg[check.Status]

		fmt.Fprintf(w, "  %s %s %s\n",
			icon,
			nameStyle.Render(check.Name),
			msgStyle.Render(check.Message),
		)

		if check.Hint != "" && (check.Status == "fail" || check.Status == "warn") {
			fmt.Fprintf(w, "      %s\n", hintStyle.Render("↳ "+check.Hint))
		}
	}

	fmt.Fprintln(w)

	var summaryParts []string
	if result.Passed > 0 {
		summaryParts = append(summaryParts, r.Success.Render(fmt.Sprintf("%d passed", result.Passed)))
	}
	if result.Failed > 0 {
		summaryParts = append(summaryParts, r.Error.Render(fmt.Sprintf("%d failed", result.Failed)))
	}
	if result.Warned > 0 {
		summaryParts = append(summaryParts, r.Warning.Render(fmt.Sprintf("%d %s", result.Warned, pluralize(result.Warned, "warning", "warnings"))))
	}
	if result.Skipped > 0 {
		summaryParts = append(summaryParts, r.Muted.Render(fmt.Sprintf("%d skipped", result.Skipped)))
	}

	fmt.Fprintf(w, "  %s\n", strings.Join(summaryParts, "  "))
	fmt.Fprintln(w)
}

// checkSkillVersion reports whether the installed skill matches the current CLI version.
func checkSkillVersion() Check {
	check := Check{
		Name: "Skill Version",
	}

	installed := installedSkillVersion()

	if installed == "" {
		check.Status = "pass"
		check.Message = "Installed (version not tracked)"
		return check
	}

	if version.IsDev() {
		check.Status = "pass"
		check.Message = fmt.Sprintf("Installed (%s, dev build)", installed)
		return check
	}

	if installed == version.Version {
		check.Status = "pass"
		check.Message = fmt.Sprintf("Up to date (%s)", installed)
		return check
	}

	check.Status = "warn"
	check.Message = fmt.Sprintf("Stale (installed: %s, current: %s)", installed, version.Version)
	check.Hint = "Run: basecamp skill install"
	return check
}

// checkLegacyInstall detects stale bcq artifacts and suggests migration.
// Returns nil if no legacy artifacts are found (to avoid noisy output).
func checkLegacyInstall(ctx context.Context) *Check {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	home = filepath.Clean(home)

	// Check marker first — if already migrated, skip
	configBase := os.Getenv("XDG_CONFIG_HOME")
	if configBase == "" {
		configBase = filepath.Join(home, ".config")
	} else {
		configBase = filepath.Clean(configBase)
	}
	markerPath := filepath.Join(configBase, "basecamp", ".migrated")
	if _, err := os.Stat(markerPath); err == nil {
		return nil // Already migrated
	}

	cacheBase := os.Getenv("XDG_CACHE_HOME")
	if cacheBase == "" {
		cacheBase = filepath.Join(home, ".cache")
	} else {
		cacheBase = filepath.Clean(cacheBase)
	}

	var found []string

	// Check for legacy cache dir
	legacyCache := filepath.Join(cacheBase, "bcq")
	if info, err := os.Stat(legacyCache); err == nil && info.IsDir() {
		found = append(found, legacyCache)
	}

	// Check for legacy theme dir
	legacyTheme := filepath.Join(configBase, "bcq", "theme")
	if info, err := os.Stat(legacyTheme); err == nil && info.IsDir() {
		found = append(found, legacyTheme)
	}

	// Check for legacy keyring entries (best-effort, probe all known origins)
	// Skip when BASECAMP_NO_KEYRING is set (headless/CI environments)
	if os.Getenv("BASECAMP_NO_KEYRING") == "" {
		configDir := filepath.Join(configBase, "basecamp")
		if legacyKeyringEntryExists(ctx, collectKnownOrigins(configDir), legacyKeyringTimeout) {
			found = append(found, "keyring(bcq::*)")
		}
	}

	if len(found) == 0 {
		return nil
	}

	return &Check{
		Name:    "Legacy Install",
		Status:  "warn",
		Message: fmt.Sprintf("Found legacy bcq data: %s", strings.Join(found, ", ")),
		Hint:    "Run: basecamp migrate",
	}
}

var legacyKeyringGet = keyring.Get

// legacyKeyringEntryExists is best-effort: doctor must not hang in its legacy
// probe after the active credential store has already timed out. A single
// budget covers all origins, and a late read never starts the next lookup.
func legacyKeyringEntryExists(ctx context.Context, origins []string, timeout time.Duration) bool {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	get := legacyKeyringGet
	lookup := func() bool {
		for _, origin := range origins {
			if ctx.Err() != nil {
				return false
			}
			legacyKey := "bcq::" + origin
			if _, err := get("bcq", legacyKey); err == nil {
				return true
			}
		}
		return false
	}
	if timeout <= 0 {
		return lookup()
	}
	done := make(chan bool, 1)
	go func() { done <- lookup() }()
	select {
	case found := <-done:
		return found
	case <-ctx.Done():
		return false
	}
}
