// Package auth provides OAuth 2.1 authentication for Basecamp.
package auth

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp/oauth"
	"github.com/basecamp/cli/pkce"
	surfguard "github.com/basecamp/surfguard/go"

	"github.com/basecamp/basecamp-cli/internal/config"
	"github.com/basecamp/basecamp-cli/internal/hostutil"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/richtext"
)

// ClientCredentials holds OAuth client ID and secret.
type ClientCredentials struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret,omitempty"`
}

// Built-in Launchpad OAuth credentials for production.
// These are public client credentials for the native CLI app, not secrets.
const (
	launchpadClientID     = "5fdd0da8e485ae6f80f4ce0a4938640bb22f1348"
	launchpadClientSecret = "a3dc33d78258e828efd6768ac2cd67f32ec1910a" //nolint:gosec // G101: Public OAuth client secret for native app
)

// bc5ClientID is the pre-registered public client for the BC5 device flow.
// Public client: no secret.
const bc5ClientID = "basecamp-cli"

// OAuth provider types stored in credentials. Legacy "bc3" (the removed
// DCR/PKCE development flow) may still appear in stored credentials.
const (
	oauthTypeBC5       = "bc5"
	oauthTypeLaunchpad = "launchpad"
)

// OAuth scopes the BC5 client is registered for. Launchpad ignores scope
// entirely; its tokens are read-write.
const (
	scopeRead = "read"
	scopeFull = "full"
)

// CredentialSourceToken marks a credential imported from a personal access
// token rather than obtained through an OAuth flow.
const CredentialSourceToken = "token"

// RefreshWindow is how long before its expiry a stored access token stops
// being served as-is: AccessToken refreshes inside this window, and a
// credential with nothing to refresh with (an imported token) is refused
// there instead. Exported so an import can decline a token that would be
// unusable from its first command.
const RefreshWindow = 5 * time.Minute

// Default OAuth callback address and redirect URI.
const (
	defaultCallbackAddr = "127.0.0.1:8976"
	defaultRedirectURI  = "http://127.0.0.1:8976/callback"
)

// Manager handles OAuth authentication.
type Manager struct {
	cfg   *config.Config
	store *Store

	// httpClient is the caller-owned injection seam, used by tests to stub
	// OAuth traffic. When non-nil it carries EVERY OAuth request: it
	// collapses the per-provenance lanes below and bypasses the SDK's
	// address enforcement by design (the SDK's "yours, enforcement
	// included" contract). Production construction (appctx) passes nil and
	// the Manager builds the per-lane policed clients itself.
	httpClient *http.Client

	// Per-provenance OAuth egress lanes (see client.go): BC5 traffic rides a
	// client whose address policy derives from cfg.BaseURL, Launchpad
	// traffic one derived from launchpadURL(). Built lazily so a malformed
	// anchor fails the OAuth operation that needed it, cached for the
	// Manager's lifetime.
	bc5Lane oauthLane
	lpLane  oauthLane

	// proxyEnv is the one construction-time proxy-environment snapshot both
	// lanes share, built under proxyOnce on first lane use.
	proxyOnce sync.Once
	proxyEnv  *proxyEnvState

	// allowPrivate is oauthAllowPrivateEnv as privateOptIn read it, once,
	// under allowPrivateOnce.
	allowPrivateOnce sync.Once
	allowPrivate     bool

	// Warnf receives transport-policy warnings (a proxy ignored for OAuth
	// traffic, a malformed opt-out value). Test seam; nil means stderr.
	Warnf func(format string, args ...any)

	// clock is the time a remembered mint verdict is read and written
	// against (renewal_hold.go). Test seam; nil means time.Now.
	clock func() time.Time

	// firstPartyPolicy is the address policy the lanes' first-party
	// transport enforces (client.go). Test seam, so a test can reach a
	// loopback server through that transport; nil means
	// firstPartyOAuthPolicy.
	firstPartyPolicy func() surfguard.Policy

	mu sync.Mutex

	// kindMu guards kind, which is read while building an error's remedy
	// and so cannot share the lock the credential operations hold.
	kindMu sync.Mutex
	kind   credentialKind
}

// credentialKind is what the credential in play turned out to be, kept so
// an error's remedy can name the right login without going back to the
// store for it.
//
// Rendering an error must not be able to block, and a store read can: it
// is usually the OS keyring, and a keychain that locks after its
// availability probe waits on a person who may never answer, inside a
// child process nothing can cancel. A long-running connector reporting a
// 401 would hang there, building a hint. Every path that raises such an
// error has just had the credential in its hands, so the answer is already
// known and only has to be kept. Nothing secret is: what the credential
// was, and the public client id an agent mints with.
type credentialKind struct {
	agent    bool
	clientID string
	scope    string
}

// NewManager creates a new auth manager.
//
// A nil httpClient is the production configuration: OAuth requests ride
// per-provenance clients that enforce the SDK's address policy at dial time.
// A non-nil httpClient is caller-owned (test-only in this codebase) and
// carries every OAuth request as-is — no address policy is applied on top.
func NewManager(cfg *config.Config, httpClient *http.Client) *Manager {
	return &Manager{
		cfg:        cfg,
		store:      NewStore(config.GlobalConfigDir()),
		httpClient: httpClient,
	}
}

// ProfileCredentialKey is the credential key a named profile's credential
// is stored under, for a caller that must name one profile's credential
// without a manager bound to it.
func ProfileCredentialKey(profile string) string { return "profile:" + profile }

// credentialKey returns the storage key for credentials.
// Profile mode: "profile:<name>", No-profile mode: origin URL.
func (m *Manager) credentialKey() string {
	if m.cfg.ActiveProfile != "" {
		return ProfileCredentialKey(m.cfg.ActiveProfile)
	}
	return config.NormalizeBaseURL(m.cfg.BaseURL)
}

// LoginCommand is the command that re-establishes the active credential:
// addressed to the active profile when there is one, since a bare login
// would store the new credential under the base URL instead. The command
// is meant to be pasted, so every interpolated value is shell-quoted.
func (m *Manager) LoginCommand() string {
	command, _ := m.loginRemedy()
	return command
}

// loginRemedy is the command that re-establishes the active credential and
// the words that introduce it.
//
// An agent profile gets the client-credentials login, not the interactive
// one. `basecamp auth login` signs a PERSON in, so an operator who
// followed it after an agent's credential failed would store their own
// credential under the agent's profile and only find out later — and that
// remedy is what every auth_required error about the credential ends up
// carrying, from the mint's own refusals to a 401 the SDK classified far
// from here.
//
// Deciding it here rather than at each error site is the point: an error
// path added later cannot forget. It reads nothing — the answer comes from
// what the Manager last had in its hands (see credentialKind), because
// this is reached FROM a failure and must not be able to turn one into a
// hang.
func (m *Manager) loginRemedy() (command, lead string) {
	// From what was remembered, never from a fresh read: this is reached
	// FROM a failure, and must not be able to turn one into a hang. See
	// credentialKind. Nothing remembered means the interactive form, which
	// is the right answer for every profile that is not an agent's and a
	// harmless one for an agent nobody has loaded yet.
	if kind := m.rememberedKind(); kind.agent {
		return m.agentLoginCommand(kind.clientID, kind.scope), "Pipe the agent's client secret in:"
	}
	if m.cfg.ActiveProfile != "" {
		return "basecamp auth login -P " + richtext.ShellQuote(m.cfg.ActiveProfile), "Run:"
	}
	return "basecamp auth login", "Run:"
}

// remember records what the credential in play is, for the remedy an
// error will carry. Every Manager path that gets its hands on a
// credential — serving a token, renewing one, storing one, answering
// whether there is one, reporting on one — calls this, because a remedy
// built from nothing names the interactive login, and that is the one
// answer an agent profile must never be given.
//
// See credentialKind.
func (m *Manager) remember(creds *Credentials) {
	m.kindMu.Lock()
	defer m.kindMu.Unlock()
	m.kind = credentialKind{agent: creds.OAuthType == oauthTypeAgent, clientID: creds.ClientID, scope: creds.Scope}
}

// rememberedKind is what the last credential this Manager handled was.
func (m *Manager) rememberedKind() credentialKind {
	m.kindMu.Lock()
	defer m.kindMu.Unlock()
	return m.kind
}

// LoginHint is LoginCommand as an error hint.
func (m *Manager) LoginHint() string {
	command, lead := m.loginRemedy()
	return lead + " " + command
}

// errAuth is an auth_required error whose remedy names the active profile.
func (m *Manager) errAuth(msg string) *output.Error {
	e := output.ErrAuth(msg)
	e.Hint = m.LoginHint()
	return e
}

// hintLogin gives an auth_required error that carries no remedy, or only
// the profile-less default, the login naming the active profile; every
// other error passes through unchanged. The error is copied rather than
// rewritten: a lane client's setup error is cached and returned to every
// later caller.
func (m *Manager) hintLogin(err error) error {
	var e *output.Error
	if !errors.As(err, &e) || e.Code != output.CodeAuth || (e.Hint != "" && e.Hint != output.DefaultAuthHint) {
		return err
	}
	hinted := *e
	hinted.Hint = m.LoginHint()
	return &hinted
}

// AccessToken returns a valid access token, renewing it if needed.
// If BASECAMP_TOKEN env var is set, it's used directly without OAuth.
func (m *Manager) AccessToken(ctx context.Context) (string, error) {
	// Check for BASECAMP_TOKEN environment variable first
	if token := os.Getenv("BASECAMP_TOKEN"); token != "" {
		return token, nil
	}
	return m.storedAccessToken(ctx, "Not authenticated for")
}

// heldOnlyKey marks a request that may use only the credential this process
// already holds (WithHeldCredentialOnly).
type heldOnlyKey struct{}

// errNothingHeld refuses a held-only token when no fresh credential is held.
var errNothingHeld = errors.New("no credential held for a request that may not read or renew one")

// WithHeldCredentialOnly marks ctx so its token comes only from the credential
// this process already read or wrote: no credential-store or keyring read and
// no renewal. With nothing held, or a token due for renewal, the token is
// refused and the request is never sent. It is for requests that ride along
// after a command's own, such as the feedback detection, so they cannot stall
// on a keyring or renew a token for themselves.
func WithHeldCredentialOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, heldOnlyKey{}, true)
}

// StoredAccessToken returns a valid access token from the credential store,
// renewing it if needed. Unlike AccessToken, this ignores the BASECAMP_TOKEN
// environment variable and always uses stored OAuth credentials.
func (m *Manager) StoredAccessToken(ctx context.Context) (string, error) {
	return m.storedAccessToken(ctx, "No stored credentials for")
}

// storedAccessToken serves the stored credential's access token, renewing
// it first when it is inside the refresh window. missing is how the absence
// of a credential is phrased for the caller that asked.
//
// Renewal is the cross-process critical section, and it is taken in that
// order deliberately: acquire the credential key's lock, re-load the
// credential UNDER it, and check the expiry AGAIN. The second check is what
// keeps twenty concurrent commands from making twenty token requests — the
// first through renews, the rest find the fresh credential waiting and send
// nothing — and holding the lock across load, renew and save is what keeps
// a rotated refresh token safe, since no other process can be between its
// own load and save while this one holds it.
//
// The fast path — a credential comfortably inside its lifetime, which is
// every command in a normal hour — takes no KEY lock: there is nothing to
// renew, so nothing for it to be exclusive with. The read itself is still
// taken under the store's shared lock on the file backend, because
// replacing credentials.json is not atomic on every platform; readers
// never queue behind each other there, only behind a writer, and no
// network happens under that lock.
func (m *Manager) storedAccessToken(ctx context.Context, missing string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	credKey := m.credentialKey()
	if heldOnly, _ := ctx.Value(heldOnlyKey{}).(bool); heldOnly {
		held := m.store.heldCredential(credKey)
		if held == nil || needsRenewal(held) {
			return "", errNothingHeld
		}
		return m.servableToken(credKey, held)
	}
	creds, err := m.store.LoadContext(ctx, credKey)
	if err != nil {
		if held := m.heldWhileKeyringStalls(ctx, credKey, err); held != nil {
			return m.servableToken(credKey, held)
		}
		return "", m.unreadable(missing, credKey, err)
	}
	m.remember(creds)
	if !needsRenewal(creds) {
		return m.servableToken(credKey, creds)
	}

	var token string
	err = m.store.withKeyLock(ctx, credKey, func() error {
		creds, loadErr := m.store.LoadContext(ctx, credKey)
		if loadErr != nil {
			return m.unreadable(missing, credKey, loadErr)
		}
		m.remember(creds)
		if needsRenewal(creds) {
			// Preserves the renewal's own error type (API, network, auth).
			if renewErr := m.renewLocked(ctx, credKey, creds); renewErr != nil {
				return renewErr
			}
			// Read back what the renewal stored rather than trusting the
			// in-memory copy: a refusal that another process's rotation
			// had already answered leaves the store, not this copy,
			// holding the live credential.
			if creds, loadErr = m.store.LoadContext(ctx, credKey); loadErr != nil {
				// The renewal was saved, and the store holds what it saved:
				// a keyring too slow to read it back still has it.
				if held := m.heldWhileKeyringStalls(ctx, credKey, loadErr); held != nil {
					creds = held
				} else {
					return m.unreadable("Failed to load renewed credentials for", credKey, loadErr)
				}
			}
		}
		var tokenErr error
		token, tokenErr = m.servableToken(credKey, creds)
		return tokenErr
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// heldWhileKeyringStalls is the credential to serve when the store could
// not be read because the OS keyring did not answer: the one the store last
// read or wrote for credKey, while it is still comfortably inside its
// lifetime. Nil otherwise — the store answered, the caller's own wait
// ended, nothing is held, or what is held is due for renewal, which needs
// the store.
//
// The keyring holds the same credential it did a moment ago; it is only
// slow, or restarting. A long-running process — the connector above all —
// would otherwise lose its token to one bad moment of a loaded desktop
// session. Nothing is written: the store remains the record, and the first
// read that succeeds replaces what is held.
func (m *Manager) heldWhileKeyringStalls(ctx context.Context, credKey string, err error) *Credentials {
	if ctx.Err() != nil || !KeyringUnavailable(err) {
		return nil
	}
	held := m.store.heldCredential(credKey)
	if held == nil || needsRenewal(held) {
		return nil
	}
	m.remember(held)
	return held
}

// needsRenewal reports whether a stored access token is inside the refresh
// window and must be renewed before it is served. ExpiresAt==0 means a
// non-expiring token (an imported personal access token, or a server that
// reported no expiry) and is never renewed.
//
// A credential carrying RenewAfter can push the moment LATER than the
// default margin, never earlier: that is for a token whose whole lifetime
// is shorter than the window, which would otherwise be renewed on every
// command.
func needsRenewal(creds *Credentials) bool {
	if creds.ExpiresAt <= 0 {
		return false
	}
	renewAt := creds.ExpiresAt - int64(RefreshWindow.Seconds())
	if creds.RenewAfter > renewAt {
		// Never past the expiry itself: a stale or corrupt RenewAfter must
		// not be able to keep an expired token in service.
		renewAt = min(creds.RenewAfter, creds.ExpiresAt)
	}
	return time.Now().Unix() >= renewAt
}

// unreadable is the error for a credential the store would not give up.
//
// "Not authenticated" is the right answer only when the store SPOKE: it
// has no such credential, or one nothing can read. A store that could not
// be reached — a lock another process is holding, a keyring that would not
// open — is not a statement about the credential, and turning it into one
// would send the operator to a login that fixes nothing and throw away a
// classification (retryable, rate-limited) the caller can act on.
func (m *Manager) unreadable(missing, credKey string, err error) error {
	switch {
	case errors.Is(err, ErrNoCredential), errors.Is(err, ErrInvalidCredentials):
		// The store spoke: nothing is stored, or nothing readable is.
		// That IS "not authenticated", and a login is the remedy.
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded), errors.Is(err, ErrKeyringUnavailable):
		// The caller's own wait ended, or the keyring did not answer.
		// Neither is a statement about the credential, and the error must
		// stay matchable as what it is.
		return err
	default:
		var e *output.Error
		if errors.As(err, &e) && e.Code != output.CodeAuth {
			// Already classified as something other than an auth failure
			// — contention, above all. Keep the class and the remedy it
			// came with.
			return err
		}
	}
	return m.errAuth(fmt.Sprintf("%s %s: %v", missing, credKey, err))
}

// servableToken is creds' access token, or the auth error for a credential
// that holds none.
func (m *Manager) servableToken(credKey string, creds *Credentials) (string, error) {
	if creds.AccessToken == "" {
		return "", m.errAuth(fmt.Sprintf("Stored credentials for %s have empty access token", credKey))
	}
	return creds.AccessToken, nil
}

// IsAuthenticated reports whether a credential is stored, answering false
// for anything it could not read — as it has always done for an unreadable
// keyring. Returns true if BASECAMP_TOKEN env var is set or if OAuth
// credentials exist.
//
// Use CheckAuthenticated where a false STOPS something: this one cannot
// tell "nothing is stored" from "I could not look".
func (m *Manager) IsAuthenticated() bool {
	// Check for BASECAMP_TOKEN environment variable first
	if os.Getenv("BASECAMP_TOKEN") != "" {
		return true
	}

	creds, err := m.store.Load(m.credentialKey())
	if err != nil {
		return false
	}
	m.remember(creds)
	return creds.AccessToken != ""
}

// CheckAuthenticated is IsAuthenticated for a caller that ACTS on the
// answer rather than printing it: whether a credential is stored, and
// separately why it could not tell.
//
// A bool cannot carry "I could not reach the store", and a gate that reads
// that as "you are not logged in" refuses work for a credential that is
// sitting right there — a store lock another process holds for the length
// of one write, a keyring that will not open, a wait the person canceled.
// Anything that stops a command uses this and says which it was; the bool
// form stays for the reports and prompts that only need a hint.
func (m *Manager) CheckAuthenticated(ctx context.Context) (bool, error) {
	if os.Getenv("BASECAMP_TOKEN") != "" {
		return true, nil
	}

	creds, err := m.store.LoadContext(ctx, m.credentialKey())
	switch {
	case errors.Is(err, ErrNoCredential), errors.Is(err, ErrInvalidCredentials):
		// The store spoke: there is nothing stored, or nothing readable.
		// A login is the answer, and the caller may go and get one.
		return false, nil
	case err != nil:
		return false, err
	}
	m.remember(creds)
	if creds.AccessToken == "" {
		// Stored, and unusable. That is NOT the same as nothing being
		// stored: a caller that reads this as "go and log in" would, for
		// an agent profile, sign a person in over it. It is a broken
		// credential, and the remedy is the one for what it is — which
		// errAuth takes from what was just remembered.
		return false, m.errAuth(fmt.Sprintf("Stored credentials for %s have empty access token", m.credentialKey()))
	}
	return true, nil
}

// Refresh forces a token renewal whatever the stored expiry says. The
// credential is loaded under the cross-process lock, so the credential it
// renews is the one it saves.
func (m *Manager) Refresh(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	credKey := m.credentialKey()
	return m.store.withKeyLock(ctx, credKey, func() error {
		creds, err := m.store.LoadContext(ctx, credKey)
		if err != nil {
			return m.unreadable("Not authenticated for", credKey, err)
		}
		m.remember(creds)
		return m.renewLocked(ctx, credKey, creds)
	})
}

// renewLocked produces a fresh access token for creds and stores it. An
// agent credential has no refresh token to rotate — it mints a new
// self-token from its client credentials — and every other kind refreshes.
//
// The caller holds m.mu and the credential key's cross-process lock.
func (m *Manager) renewLocked(ctx context.Context, origin string, creds *Credentials) error {
	if creds.OAuthType == oauthTypeAgent {
		return m.hintLogin(m.mintAgentCredential(ctx, origin, creds))
	}
	return m.refreshLocked(ctx, origin, creds)
}

// localClockLayout is how a wait a person reads at a terminal is stated: the
// local wall clock, with its zone, so "until 4:40 PM PDT" needs no
// conversion.
const localClockLayout = "Jan 2 3:04 PM MST"

// invalidGrant reports whether a refresh was refused with invalid_grant —
// the refresh token is expired, revoked, or reused — and returns the
// server's error_description when it sent one. Both are read off the SDK's
// typed refusal (basecamp.Error.OAuthError), never off the wording of its
// message: whether to delete a stored login is not a decision to hang on
// how an error happens to be phrased.
func invalidGrant(err error) (string, bool) {
	var refusal *basecamp.Error
	if errors.As(err, &refusal) && refusal.OAuthError == "invalid_grant" &&
		(refusal.HTTPStatus == http.StatusBadRequest || refusal.HTTPStatus == http.StatusUnauthorized) {
		return refusal.OAuthErrorDescription, true
	}
	return "", false
}

// refreshFailure is a refresh that failed without a verdict on the login. A
// server fault is one to retry whatever its body says: the SDK reads an
// invalid_grant in it as a refusal, which would end a running connector.
func refreshFailure(err error) error {
	failure := wrapOAuthError("token refresh failed", err)
	var e *output.Error
	if errors.As(failure, &e) && e.HTTPStatus >= http.StatusInternalServerError {
		if e.Code == output.CodeAuth {
			e.Hint = "" // the sign-in remedy
		}
		e.Code, e.Retryable = output.CodeAPI, true
	}
	return failure
}

// invalidClient reports whether a refresh was refused with invalid_client:
// the token endpoint does not accept the client the refresh was sent as.
// Read off the SDK's typed refusal, as invalidGrant is, and only from the
// statuses RFC 6749 §5.2 gives that refusal: a 429 or a server fault naming
// the client is not a verdict on it.
func invalidClient(err error) bool {
	var refusal *basecamp.Error
	return errors.As(err, &refusal) && refusal.OAuthError == "invalid_client" &&
		(refusal.HTTPStatus == http.StatusBadRequest || refusal.HTTPStatus == http.StatusUnauthorized)
}

// errNewerCredential is the refusal for a stored credential whose OAuth type
// this version does not know. The type is quoted, so a damaged store cannot
// put terminal controls into the message.
func (m *Manager) errNewerCredential(oauthType string) *output.Error {
	e := m.errAuth(fmt.Sprintf("These credentials were written by a newer basecamp CLI (OAuth type %q) and this version cannot refresh them", oauthType))
	command, _ := m.loginRemedy()
	e.Hint = "Run: basecamp upgrade (or, to keep this version, log in again with it: " + command + ")"
	return e
}

// ErrLoginRefused marks a BC5 refresh refused with invalid_grant: the
// session expired or was revoked. Launchpad's same error can mean a
// recoverable OAuth-client mismatch, so it does not carry this cause.
var ErrLoginRefused = errors.New("the login's refresh token was refused")

// forgetRefusedGrant deletes the stored credential only while it still
// carries the refresh token the server just refused. Two processes used to
// be able to enter the refresh window together — the first rotating and
// saving, the second refused for reusing the old token — and an
// unconditional delete here would have thrown away the fresh credential the
// first one stored. The cross-process lock (lock.go) now keeps them out of
// each other's refresh entirely, so this re-read no longer has a race to
// close; it is kept because a host where the lock could not be taken at all
// falls back to exactly the unsynchronized behavior it was written for.
//
// It reports whether the store holds a credential other than the refused
// one — another process's rotation, which is a live credential the caller
// can reload rather than a session that has ended.
func (m *Manager) forgetRefusedGrant(origin, refusedToken string) (rotated bool) {
	current, err := m.store.Load(origin)
	if err != nil {
		return false
	}
	if current.RefreshToken != refusedToken {
		return true
	}
	if err := m.store.Delete(origin); err != nil {
		m.warnf("could not forget the refused credential for %s: %v", origin, err)
	}
	return false
}

// RefreshRefusal is the error renewing creds would fail with before
// anything is sent — no refresh token, a grant from the removed bc3
// development flow, a missing or unusable token endpoint, a half-configured
// OAuth client, an agent credential missing the client that mints its
// tokens — or nil when a renewal would be attempted. It runs the same
// preparation the renewal does, on a copy, for a report that must say what
// the next command will do without doing it.
func (m *Manager) RefreshRefusal(creds *Credentials) error {
	// The caller handed over the credential, so this is a chance to learn
	// what it is that costs nothing — and the report this feeds is exactly
	// where naming the wrong login would hurt.
	m.remember(creds)
	prepared := *creds
	if creds.OAuthType == oauthTypeAgent {
		_, err := m.prepareAgentMint(&prepared)
		return err
	}
	_, _, err := m.prepareRefresh(&prepared)
	return err
}

// refreshLocked rotates the stored credential under the manager lock. The
// credential is the active profile's, so whatever auth-class failure the
// refresh hits — an unusable stored endpoint, a half-configured OAuth
// client, a refused grant — the remedy is the login that writes that
// profile's credential, not the bare one.
func (m *Manager) refreshLocked(ctx context.Context, origin string, creds *Credentials) error {
	return m.hintLogin(m.refreshCredential(ctx, origin, creds))
}

// prepareRefresh is the half of a refresh that sends nothing: it migrates
// the credential's missing fields in place, checks what it holds, and
// resolves the client and lane the request would go out through.
func (m *Manager) prepareRefresh(creds *Credentials) (oauth.RefreshRequest, *oauth.Exchanger, error) {
	// Migrate old credentials missing OAuthType
	if creds.OAuthType == "" {
		creds.OAuthType = oauthTypeLaunchpad
	}

	// Only the types this version knows how to refresh go any further. A
	// type it has never heard of was written by a newer CLI, whose client
	// and token endpoint this one cannot know: refreshing it as Launchpad
	// sends Launchpad's client to someone else's token endpoint, which
	// answers invalid_client on every command, forever. Checked before
	// anything the credential holds, since a newer type need not hold what
	// this version's refresh asks for.
	switch creds.OAuthType {
	case "bc3", oauthTypeBC5, oauthTypeLaunchpad:
	default:
		return oauth.RefreshRequest{}, nil, m.errNewerCredential(creds.OAuthType)
	}

	if creds.RefreshToken == "" {
		return oauth.RefreshRequest{}, nil, m.errAuth("No refresh token available")
	}

	// Migrate old credentials missing TokenEndpoint
	if creds.TokenEndpoint == "" {
		if creds.OAuthType == "bc3" || creds.OAuthType == oauthTypeBC5 {
			return oauth.RefreshRequest{}, nil, m.errAuth("Stored credentials are missing their token endpoint and cannot be refreshed")
		}
		lpURL, lpErr := m.launchpadURL()
		if lpErr != nil {
			return oauth.RefreshRequest{}, nil, lpErr
		}
		creds.TokenEndpoint = lpURL + "/authorization/token"
	}

	tokenEndpoint := creds.TokenEndpoint

	// The token endpoint here is a persisted (possibly migrated) value from
	// the credential store and receives the refresh token plus client
	// credentials. A poisoned store could carry userinfo (https://user@evil/),
	// empty-host, or opaque/malformed https forms, so apply the same strict
	// check used for the other OAuth endpoints before any POST.
	if err := requireSecureOAuthEndpoint("token endpoint", tokenEndpoint); err != nil {
		return oauth.RefreshRequest{}, nil, err
	}

	// Resolve client credentials for the refresh request
	var clientID, clientSecret string
	switch creds.OAuthType {
	case "bc3":
		// DCR-era development flow, removed. Its per-install dynamic clients
		// can't be resolved anymore, so the refresh token is unusable.
		return oauth.RefreshRequest{}, nil, m.errAuth("Stored credentials are from a removed development flow and cannot be refreshed")
	case oauthTypeBC5:
		// Pre-registered public client: no secret.
		clientID = bc5ClientID
	case oauthTypeLaunchpad:
		// Launchpad (or old credentials defaulted to launchpad)
		if envCreds, err := resolveClientCredentials(func(string) {}); err != nil {
			return oauth.RefreshRequest{}, nil, err
		} else if envCreds != nil {
			clientID = envCreds.ClientID
			clientSecret = envCreds.ClientSecret
		} else {
			clientID = launchpadClientID
			clientSecret = launchpadClientSecret
		}
	}

	// The refresh lane follows the stored credential's provenance: bc5-typed
	// credentials refresh against a BC5-discovered endpoint, everything else
	// is Launchpad. OAuthType and TokenEndpoint are persisted independently —
	// this selects a policy anchor, it does not validate their binding.
	laneClient, laneErr := m.launchpadClient()
	if creds.OAuthType == oauthTypeBC5 {
		laneClient, laneErr = m.bc5Client()
	}
	if laneErr != nil {
		return oauth.RefreshRequest{}, nil, laneErr
	}

	// A client the token endpoint already refused for this refresh token
	// is refused again here, before anything is sent.
	if err := m.refusedRefreshClient(creds, clientID, clientSecret); err != nil {
		return oauth.RefreshRequest{}, nil, err
	}

	// A rate limit the token endpoint already put on this refresh token is
	// answered last, once everything local has resolved and only the
	// request is left — which is also what lets a report say the next
	// command will not ask (renewal_hold.go). Nothing local can fail after
	// it, so a stored hold never masks a credential that could not be
	// refreshed anyway.
	if err := m.heldRenewal(creds); err != nil {
		return oauth.RefreshRequest{}, nil, err
	}
	exchanger := oauth.NewExchanger(laneClient)

	req := oauth.RefreshRequest{
		TokenEndpoint: tokenEndpoint,
		RefreshToken:  creds.RefreshToken,
		ClientID:      clientID,
		ClientSecret:  clientSecret,
		// Echo the stored RFC 8707 resource indicator (sent only when set):
		// BC5 multi-account refresh tokens are rejected without it.
		Resource:        creds.Resource,
		UseLegacyFormat: creds.OAuthType == oauthTypeLaunchpad,
	}

	return req, exchanger, nil
}

func (m *Manager) refreshCredential(ctx context.Context, origin string, creds *Credentials) error {
	req, exchanger, err := m.prepareRefresh(creds)
	if err != nil {
		return err
	}

	token, err := exchanger.Refresh(ctx, req)
	if err != nil {
		if held := m.holdRateLimitedRefresh(origin, creds, err); held != nil {
			return held
		}
		if invalidClient(err) {
			return m.holdRefusedRefreshClient(origin, creds, req.ClientID, req.ClientSecret, err)
		}
		desc, dead := invalidGrant(err)
		if !dead {
			return refreshFailure(err)
		}
		// The grant is gone for good, so the credential is forgotten now
		// rather than re-tried by every later command: Basecamp's abuse
		// tracker bans the client and address after a handful of
		// invalid_grant failures, which would turn one expired session
		// into a lockout. Only a BC5 credential is forgotten: its client is
		// the fixed public one, so the refusal can only be about the grant.
		// A Launchpad refresh sends whatever client the environment names,
		// and the server answers invalid_grant for a token issued to a
		// different client too, which is not proof the grant is dead. The
		// delete's own outcome cannot change the answer — the session is
		// over either way.
		if creds.OAuthType == oauthTypeBC5 && m.forgetRefusedGrant(origin, creds.RefreshToken) {
			// Another process rotated the credential while this refresh
			// was in flight: the store holds a live one, which the callers
			// reload, so this refresh has succeeded by proxy.
			return nil
		}
		desc = strings.TrimSpace(richtext.SanitizeSingleLine(desc))
		reused := creds.OAuthType == oauthTypeBC5 && revokedForReuse(desc)
		msg := "Your session has expired or was revoked"
		if reused {
			msg = revokedLoginMessage
		}
		if creds.OAuthType != oauthTypeBC5 {
			msg = "The refresh token was refused: the session has expired or was revoked, or BASECAMP_OAUTH_CLIENT_ID/SECRET name a different OAuth client than the one it was issued to"
		}
		if desc != "" {
			msg += " (" + desc + ")"
		}
		if reused && inContainer() {
			msg += ". " + containerLoginAdvice
		}
		refused := m.errAuth(msg)
		if creds.OAuthType == oauthTypeBC5 {
			refused.Cause = ErrLoginRefused
		}
		return refused
	}

	creds.AccessToken = token.AccessToken
	if token.RefreshToken != "" {
		creds.RefreshToken = token.RefreshToken
	}
	// An omitted resource preserves the stored binding (carry-forward, like an
	// omitted rotated refresh token); a present one replaces it.
	if token.Resource != "" {
		creds.Resource = token.Resource
	}
	if !token.ExpiresAt.IsZero() {
		creds.ExpiresAt = token.ExpiresAt.Unix()
	} else {
		// Server didn't return expiry — clear to zero. The existing
		// contract (auth.go:93) treats ExpiresAt==0 as non-expiring,
		// so this won't re-trigger refresh on the next call.
		creds.ExpiresAt = 0
	}
	// A refreshed token takes the default renewal margin; only a minted
	// self-token sets its own, and leaving a stale one here would date the
	// new expiry against the old token's lifetime.
	creds.RenewAfter = 0
	// The refresh was answered, so whatever was held against the old
	// refresh token is over.
	creds.RenewalHold = nil

	if err := m.store.Save(origin, creds); err != nil {
		return err
	}
	m.noticeContainerLogin(creds)
	return nil
}

// deviceLoginRefusal is the error a device login refused with a 429 returns:
// what happened, and until when, on the reader's own clock. Basecamp's abuse
// block covers device authorization along with every other OAuth endpoint,
// so the way back in is closed by the same failures that locked the old
// login out — and "status 429" told a person neither that nor how long.
// Every other failure is returned as it came.
func (m *Manager) deviceLoginRefusal(err error) error {
	var refusal *basecamp.Error
	if !errors.As(err, &refusal) || refusal.HTTPStatus != http.StatusTooManyRequests {
		return err
	}
	msg := "Basecamp is refusing sign-ins from this address for now"
	if refusal.RetryAfter > 0 {
		wait := time.Duration(refusal.RetryAfter) * time.Second
		until := m.now().Add(wait).Local().Format(localClockLayout)
		msg += fmt.Sprintf("; try again after %s (in %s)", until, expiresIn(wait))
	} else {
		msg += "; try again later"
	}
	e := output.ErrRateLimit(refusal.RetryAfter)
	e.Message = msg
	e.HTTPStatus = refusal.HTTPStatus
	e.Hint = "Repeated failed sign-ins from this address cause this, and an old copy of a login causes them: " +
		"another install, container or scheduled job still using a copied credentials.json. Stop it first, or the block starts again."
	e.Cause = err
	if refusal.RetryAfter > 0 {
		e.Cause = errors.Join(retryAfterError(refusal.RetryAfter), err)
	}
	return e
}

// LoginResult holds the outcome of a successful login — Login()'s, or
// LoginClientCredentials()'s. Callers use this to determine the effective
// scope instead of their input.
type LoginResult struct {
	// OAuthType is "bc5", "launchpad", or "agent" for a login that minted
	// an agent's self-token. Stored credentials may also carry legacy
	// "bc3", which no login produces.
	OAuthType string
	// Scope is the effective scope: "read"/"full" for BC5 and for an
	// agent, "" for Launchpad, which has no scopes.
	Scope string
}

// LoginOptions configures the login flow.
type LoginOptions struct {
	Scope     string
	NoBrowser bool // If true, don't auto-open browser, just print URL

	// Remote forces remote/headless mode: skip the loopback listener and
	// prompt the user to paste the callback URL. Auto-detected when SSH
	// env vars are present (unless Local is set).
	Remote bool

	// Local forces local mode, overriding SSH auto-detection.
	// Mutually exclusive with Remote.
	Local bool

	// LoginHint names the account (email address) the user should sign in
	// as. The device flow sends it as Basecamp's login_hint extension to the
	// device authorization request, where it steers the sign-in page and
	// never authenticates on its own; Launchpad's authorization-code flow
	// ignores it.
	LoginHint string

	// Provider, when set, is the authorization server the caller already
	// discovered (DiscoverProvider), used instead of discovering again.
	Provider *Provider

	// Verify, when set, is called with the freshly issued access token and
	// its provider type ("bc5" or "launchpad") before anything is stored. A
	// non-nil error aborts the login and nothing is written: the credential
	// is proven first and persisted second.
	Verify func(ctx context.Context, accessToken, oauthType string) error

	// InputReader is the source for pasted callback URLs in remote mode.
	// If nil, os.Stdin is used.
	InputReader io.Reader

	// RedirectURI overrides the OAuth redirect URI.
	// Takes precedence over BASECAMP_OAUTH_REDIRECT_URI and CallbackAddr.
	RedirectURI string

	// CallbackAddr is the address for the local OAuth callback server.
	// Default: "127.0.0.1:8976"
	CallbackAddr string

	// BrowserLauncher opens the authorization URL in a browser.
	// If nil, uses the default system browser launcher.
	BrowserLauncher func(url string) error

	// Logger receives status messages during the login flow.
	// If nil, messages are suppressed for headless/SDK use.
	Logger func(msg string)

	// Progress, when it is a terminal, carries the live wait line drawn
	// while the device flow polls for approval (spinner and expiry
	// countdown, redrawn in place). Any other writer, or nil, gets a static
	// "Waiting for approval" line through Logger instead.
	Progress io.Writer

	// headlessReason is why defaults() turned the browser launch off on its
	// own ("SSH session", "no display"), so the flow can say so instead of
	// silently printing a link. Empty when the caller asked (NoBrowser) or
	// a launch is going to be tried.
	headlessReason string

	// deviceOptions are appended last to the SDK device-flow options.
	// Test seam: lets tests inject WithDeviceSleep/WithDeviceClock.
	deviceOptions []oauth.DeviceOption
}

// defaults fills in default values for LoginOptions.
func (o *LoginOptions) defaults() {
	// A host that cannot show a browser (SSH, CI, no display) is a remote
	// one whatever else was asked: the link is going to be opened on some
	// other device, so a Launchpad login must take the pasted callback
	// rather than listen on this host's loopback, which that device could
	// never reach. --local is the person's word that the browser is right
	// here and wins over the host heuristics; --no-browser only silences
	// the launch and must not silence this.
	hostReason := ""
	if !o.Local {
		hostReason = hostutil.HeadlessReason()
	}
	autoRemote := !o.Remote && hostReason != ""
	if autoRemote {
		o.Remote = true
	}
	// The launch is turned off when nobody could see the browser, and the
	// reason is kept for the transcript when the CLI decided that on its
	// own: the environment says no one is at this terminal, or the host has
	// nowhere to open one. A caller who asked (--no-browser, --remote,
	// --device-code) gets the link without commentary.
	switch {
	case o.NoBrowser, o.Remote && !autoRemote:
		o.NoBrowser = true
	case config.NonInteractiveEnv():
		o.NoBrowser, o.headlessReason = true, "BASECAMP_NONINTERACTIVE is set"
	case autoRemote:
		o.NoBrowser, o.headlessReason = true, hostReason
	}
	if o.BrowserLauncher == nil && !o.NoBrowser {
		o.BrowserLauncher = openBrowser
	}
}

// announceBrowser tries the launch and says what happened in one line. A
// failed launch is not a failed login — the link is already on screen — so
// the line points back at it. Explicit --no-browser prints nothing: the
// person asked for the link alone.
func (o *LoginOptions) announceBrowser(target string) {
	switch {
	case o.headlessReason != "":
		o.log(fmt.Sprintf("Not opening a browser here (%s). Open the link on any device.", o.headlessReason))
	case o.NoBrowser || o.BrowserLauncher == nil:
	case o.BrowserLauncher(target) != nil:
		o.log("Couldn't open a browser. Open the link above.")
	default:
		o.log("Opening your browser… If nothing appears, open the link above.")
	}
}

// log outputs a message if a logger is configured.
func (o *LoginOptions) log(msg string) {
	if o.Logger != nil {
		o.Logger(msg)
	}
}

// resolveOAuthCallback determines the redirect URI and listener address for
// the OAuth callback. Precedence: LoginOptions.RedirectURI > env var
// BASECAMP_OAUTH_REDIRECT_URI > CallbackAddr-derived > hardcoded default.
func resolveOAuthCallback(opts *LoginOptions) (redirectURI string, listenAddr string, err error) {
	raw := opts.RedirectURI
	if raw == "" {
		raw = os.Getenv("BASECAMP_OAUTH_REDIRECT_URI")
	}
	if raw == "" && opts.CallbackAddr != "" {
		raw = "http://" + opts.CallbackAddr + "/callback"
	}
	if raw == "" {
		return defaultRedirectURI, defaultCallbackAddr, nil
	}

	u, parseErr := url.Parse(raw)
	if parseErr != nil || !u.IsAbs() {
		return "", "", output.ErrAuth(fmt.Sprintf("invalid redirect URI %q: must be an absolute URL", raw))
	}
	if u.Scheme != "http" {
		return "", "", output.ErrAuth(fmt.Sprintf("invalid redirect URI %q: scheme must be http (RFC 8252 loopback)", raw))
	}
	if !hostutil.IsLocalhost(u.Host) {
		return "", "", output.ErrAuth(fmt.Sprintf("invalid redirect URI %q: host must be loopback (localhost, 127.0.0.1, [::1])", raw))
	}
	if u.Port() == "" {
		return "", "", output.ErrAuth(fmt.Sprintf("invalid redirect URI %q: port is required", raw))
	}
	if u.User != nil {
		return "", "", output.ErrAuth(fmt.Sprintf("invalid redirect URI %q: userinfo not allowed", raw))
	}
	if u.RawQuery != "" {
		return "", "", output.ErrAuth(fmt.Sprintf("invalid redirect URI %q: query string not allowed", raw))
	}
	if u.Fragment != "" {
		return "", "", output.ErrAuth(fmt.Sprintf("invalid redirect URI %q: fragment not allowed", raw))
	}

	return raw, u.Host, nil
}

// Login initiates the OAuth login flow. Discovery selects the provider:
// a BC5 issuer runs the RFC 8628 device flow; the Launchpad fallback runs
// the authorization-code flow with a loopback (or pasted) callback.
func (m *Manager) Login(ctx context.Context, opts LoginOptions) (*LoginResult, error) {
	if opts.Remote && opts.Local {
		return nil, output.ErrUsage("--remote and --local are mutually exclusive")
	}

	// Validate scope early (single source of truth)
	if opts.Scope != "" && opts.Scope != scopeRead && opts.Scope != scopeFull {
		return nil, output.ErrUsage("Invalid scope. Use 'read' or 'full'")
	}

	opts.defaults()

	credKey := m.credentialKey()

	disc, err := m.discoverOrUse(ctx, opts.Provider, opts.log)
	if err != nil {
		return nil, err
	}

	if disc.oauthType == oauthTypeBC5 {
		return m.loginDevice(ctx, credKey, disc.config, &opts)
	}
	return m.loginLaunchpad(ctx, credKey, disc.config, &opts)
}

// loginLaunchpad runs the authorization-code flow against Launchpad:
// browser (or printed) auth URL, then a loopback callback or pasted
// callback URL in remote mode.
func (m *Manager) loginLaunchpad(ctx context.Context, credKey string, oauthCfg *oauth.Config, opts *LoginOptions) (*LoginResult, error) {
	// Both Launchpad shapes wait on a person: the loopback callback on a
	// browser someone signs into, the remote one on a pasted redirect URL.
	// Every login entry point converges here, so this is where the
	// environment's word that nobody is at the terminal is final.
	if config.NonInteractiveEnv() {
		return nil, output.ErrUsageHint("Interactive login cannot run under BASECAMP_NONINTERACTIVE",
			"This authorization server signs in through the browser — a loopback callback, or a pasted redirect URL in remote mode — and does not offer the device flow. "+
				"Unset BASECAMP_NONINTERACTIVE to sign in, or import a token headlessly: "+
				"`... | basecamp auth login --with-token -P <profile> --account <id>`.")
	}

	// Resolve redirect URI and listener address
	redirectURI, listenAddr, err := resolveOAuthCallback(opts)
	if err != nil {
		return nil, err
	}
	opts.RedirectURI = redirectURI

	// Log overrides
	if redirectURI != defaultRedirectURI {
		opts.log(fmt.Sprintf("Using custom redirect URI: %s", redirectURI))
	}

	if opts.Scope != "" {
		opts.log("Launchpad does not support OAuth scopes; --scope ignored")
	}
	if opts.LoginHint != "" {
		opts.log("Launchpad does not support login hints; --login-hint ignored")
	}

	clientCreds, err := launchpadClientCredentials(opts.log)
	if err != nil {
		return nil, err
	}

	// Generate state for CSRF protection
	state := pkce.GenerateState()

	if oauthCfg.AuthorizationEndpoint == nil {
		return nil, output.ErrAuth("authorization server did not advertise an authorization endpoint")
	}

	// Build authorization URL
	authURL, err := m.buildAuthURL(*oauthCfg.AuthorizationEndpoint, state, clientCreds.ClientID, opts)
	if err != nil {
		return nil, err
	}

	var code string
	resolve := func(bool) {} // no-op default for remote mode

	if opts.Remote {
		// Remote/headless mode: prompt user to paste callback URL
		opts.log("\nRemote Authentication")
		opts.log("")
		opts.log("  1. Open this URL in a browser on any device:")
		opts.log("     " + authURL)
		opts.log("")
		opts.log("  2. Sign in to Basecamp when prompted.")
		opts.log("")
		opts.log("  3. Your browser will redirect to a URL starting with:")
		opts.log("     " + redirectURI + "?code=...&state=...")
		opts.log("     The page will show a connection error — that's expected.")
		opts.log("")
		opts.log("  4. Copy the full URL from your browser's address bar and")
		opts.log("     paste it below.")
		opts.log("")
		// Remote implies NoBrowser, so this never launches: it says why the
		// CLI chose this flow when the host, not a flag, chose it.
		opts.announceBrowser(authURL)

		reader := opts.InputReader
		if reader == nil {
			reader = os.Stdin
		}
		opts.log("Paste the callback URL: ")

		waitCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()

		code, err = readCallbackInput(waitCtx, reader, state)
		if err != nil {
			return nil, err
		}
	} else {
		// Local mode: start listener and wait for callback
		lc := net.ListenConfig{}
		listener, listenErr := lc.Listen(ctx, "tcp", listenAddr)
		if listenErr != nil {
			return nil, fmt.Errorf("failed to start callback server: %w", listenErr)
		}
		defer func() { _ = listener.Close() }()

		opts.log("\nSign in to Basecamp\n")
		opts.log("  Open this link in your browser")
		opts.log("  " + authURL)
		opts.log("")
		opts.announceBrowser(authURL)
		opts.log("Waiting for you to finish signing in… (times out in 5 minutes)")

		// Wait for OAuth callback with a hard timeout to avoid hanging indefinitely
		waitCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()

		code, resolve, err = waitForCallback(waitCtx, state, listener)
		if err != nil {
			return nil, err
		}
	}
	defer resolve(false) // safety net: signal failure if we return without explicit resolve

	// Exchange code for tokens
	creds, err := m.exchangeCode(ctx, oauthCfg, code, clientCreds, opts)
	if err != nil {
		return nil, err
	}

	creds.OAuthType = oauthTypeLaunchpad
	creds.TokenEndpoint = oauthCfg.TokenEndpoint
	creds.Scope = ""

	if err := m.verifyAndStore(ctx, opts, credKey, creds, oauthTypeLaunchpad); err != nil {
		return nil, err
	}

	resolve(true)
	return &LoginResult{OAuthType: oauthTypeLaunchpad, Scope: ""}, nil
}

// loginDevice runs the RFC 8628 device authorization grant against a
// discovered BC5 issuer as the pre-registered public client. The display
// callback is the trust boundary for the server-controlled device
// authorization response: URIs are validated before launch and all printed
// copies are sanitized.
func (m *Manager) loginDevice(ctx context.Context, credKey string, oauthCfg *oauth.Config, opts *LoginOptions) (*LoginResult, error) {
	// Both endpoints come from the server-controlled discovery document;
	// reject unsafe forms before any POST. A nil device endpoint is left to
	// the SDK's capability guard, which fails without making a request.
	if err := requireSecureOAuthEndpoint("token endpoint", oauthCfg.TokenEndpoint); err != nil {
		return nil, err
	}
	if oauthCfg.DeviceAuthorizationEndpoint != nil {
		if err := requireSecureOAuthEndpoint("device authorization endpoint", *oauthCfg.DeviceAuthorizationEndpoint); err != nil {
			return nil, err
		}
	}

	// Request a scope explicitly rather than letting the server pick. BC5
	// defaults an omitted scope to its least-privilege entry (read), which
	// would silently hand every write command a 403 — Launchpad logins have
	// always been read-write, so an unqualified `auth login` keeps meaning
	// that here. --scope read is how a caller asks for less.
	requestedScope := opts.Scope
	if requestedScope == "" {
		requestedScope = scopeFull
	}

	// The device-authorization POST and the token polling both ride the BC5
	// lane client (the SDK carries them on the one WithDeviceHTTPClient
	// client), so both endpoints the discovery document named are judged by
	// the policy cfg.BaseURL earned.
	deviceClient, err := m.bc5Client()
	if err != nil {
		return nil, err
	}
	devOpts := make([]oauth.DeviceOption, 0, 3+len(opts.deviceOptions))
	devOpts = append(devOpts,
		oauth.WithDeviceHTTPClient(deviceClient),
		oauth.WithDeviceScope(requestedScope),
	)
	if opts.LoginHint != "" {
		devOpts = append(devOpts, oauth.WithDeviceLoginHint(opts.LoginHint))
	}
	devOpts = append(devOpts, opts.deviceOptions...)

	// The SDK display hook can't return an error, and the SDK proceeds into
	// polling regardless. On malformed display data the callback records
	// displayErr and cancels this derived context to abort before polling.
	devCtx, cancelDev := context.WithCancel(ctx)
	defer cancelDev()

	var displayErr error
	var wait *approvalWait
	display := func(devAuth oauth.DeviceAuthorization) {
		// Validate the raw server-supplied URIs before printing or launching
		// anything: browser target is the code-embedding URI when valid,
		// falling back to the plain verification URI.
		target := ""
		if devAuth.VerificationURIComplete != nil {
			target = validVerificationURL(*devAuth.VerificationURIComplete)
		}
		if target == "" {
			target = validVerificationURL(devAuth.VerificationURI)
		}

		// The command logger prints raw to the terminal, so strip
		// ANSI/OSC/control sequences from everything displayed. Trim after
		// sanitizing: a code that reduces to whitespace is as unusable as an
		// empty one — without the trim it would be displayed and polled until
		// expiry.
		userCode := strings.TrimSpace(richtext.SanitizeSingleLine(devAuth.UserCode))
		shownURI := strings.TrimSpace(richtext.SanitizeSingleLine(target))
		if target == "" || userCode == "" || shownURI == "" {
			displayErr = output.ErrAPI(0, "authorization server returned malformed device authorization")
			cancelDev()
			return
		}

		// Link first, code second, each on its own line so a double-click
		// or a triple-click copies exactly one of them; the lifetime is
		// stated where the code is. The warning is RFC 8628 §5.4's remote
		// phishing defense in one sentence: a code someone else handed over
		// approves their device, not this one.
		lifetime := time.Duration(devAuth.ExpiresIn) * time.Second
		codeStep := "  2. Enter this one-time code when asked"
		if lifetime > 0 {
			codeStep += " (expires in " + expiresIn(lifetime) + ")"
		}
		opts.log("\nSign in to Basecamp\n")
		opts.log("  1. Open this link on any device")
		opts.log("     " + shownURI)
		opts.log(codeStep)
		opts.log("     " + userCode)
		opts.log("")
		opts.log("Only continue if you started this login yourself. If a website or another")
		opts.log("person gave you this code, press Ctrl-C now.")
		opts.log("")
		// Flag matrix: default/--local launch the browser; --remote,
		// --device-code, and --no-browser (Remote implies NoBrowser) print
		// only. defaults() leaves BrowserLauncher nil in headless modes, but
		// announceBrowser honors NoBrowser too so an injected launcher can't
		// override it.
		opts.announceBrowser(target)
		if lifetime > 0 {
			if wait = startApprovalWait(opts.Progress, time.Now().Add(lifetime)); wait != nil {
				return
			}
			opts.log("Waiting for approval… (the code expires in " + expiresIn(lifetime) + ")")
			return
		}
		opts.log("Waiting for approval…")
	}

	token, err := oauth.PerformDeviceLogin(devCtx, oauthCfg, bc5ClientID, display, devOpts...)
	wait.Stop()
	if displayErr != nil {
		// The malformed display data — not the cancellation it triggered —
		// is the real cause.
		return nil, displayErr
	}
	if err != nil {
		return nil, m.deviceLoginRefusal(err)
	}

	// The granted scope is whatever the server says it granted; fall back to
	// what was asked for only when the token response omits it.
	effectiveScope := token.Scope
	if effectiveScope == "" {
		effectiveScope = requestedScope
	}

	creds := &Credentials{
		AccessToken:   token.AccessToken,
		RefreshToken:  token.RefreshToken,
		OAuthType:     oauthTypeBC5,
		TokenEndpoint: oauthCfg.TokenEndpoint,
		Issuer:        oauthCfg.Issuer,
		Scope:         effectiveScope,
		// The RFC 8707 account binding: a trusted-client device login mints a
		// multi-account refresh token, and refreshing one without echoing this
		// is rejected (400 invalid_request) — losing it here would strand the
		// login at first token expiry.
		Resource: token.Resource,
	}
	if !token.ExpiresAt.IsZero() {
		creds.ExpiresAt = token.ExpiresAt.Unix()
	}

	if err := m.verifyAndStore(ctx, opts, credKey, creds, oauthTypeBC5); err != nil {
		return nil, err
	}

	return &LoginResult{OAuthType: oauthTypeBC5, Scope: effectiveScope}, nil
}

// verifyAndStore runs the caller's Verify hook, refuses to let a canceled
// login reach the store, and persists the credential it proved.
//
// The token arrives from the flow after the person may already have
// pressed Ctrl-C — the poll or exchange can complete in the same instant —
// and a non-strict verifier answers a canceled request with nil, so
// without these checks a login the person stopped would still be saved and
// announced as a success. The LAST check is made under the credential's
// cross-process lock, because the wait for that lock is itself a window a
// Ctrl-C can land in: the person stops the login, whoever held the lock
// releases a moment later, and an unchecked save would store the
// credential they stopped.
//
// A login replaces the whole credential, which is a mutation like any
// other and has to be exclusive with them. Without the lock a refresh
// already in flight in another process — loaded before this login started
// — would save the OLD credential back over the new one a moment later,
// quietly restoring the identity the person had just replaced.
func (m *Manager) verifyAndStore(ctx context.Context, opts *LoginOptions, credKey string, creds *Credentials, oauthType string) error {
	if err := ctx.Err(); err != nil {
		m.discardGrant(ctx, creds, opts.log)
		return err
	}
	if opts.Verify != nil {
		if err := opts.Verify(ctx, creds.AccessToken, oauthType); err != nil {
			m.discardGrant(ctx, creds, opts.log)
			return err
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	stored := false
	err := m.store.withKeyLock(ctx, credKey, func() error {
		if cancelErr := ctx.Err(); cancelErr != nil {
			return cancelErr
		}
		if saveErr := m.store.SaveContext(ctx, credKey, creds); saveErr != nil {
			return saveErr
		}
		m.remember(creds)
		stored = true
		return nil
	})
	// A grant nothing kept is a grant to hand back, whatever ended the
	// login: the person's Ctrl-C, or a lock this process could not get.
	if err != nil && !stored {
		m.discardGrant(ctx, creds, opts.log)
	}
	return err
}

// storeLoginCredential writes the credential a login just proved, under
// the manager lock and the credential key's cross-process lock. It is
// verifyAndStore without the Verify hook, for the agent login, which has
// no person to verify as and no interactive grant to hand back.
//
// The cancellation check is made under the lock for the reason
// verifyAndStore gives: the wait for it is a window a Ctrl-C can land in.
func (m *Manager) storeLoginCredential(ctx context.Context, credKey string, creds *Credentials) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.store.withKeyLock(ctx, credKey, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := m.store.SaveContext(ctx, credKey, creds); err != nil {
			return err
		}
		m.remember(creds)
		return nil
	})
}

// validVerificationURL validates a server-supplied verification URI with the
// same policy as other OAuth browser URLs (https, or http on loopback, no
// userinfo). Returns the raw URL when valid, "" otherwise.
func validVerificationURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || !isSecureEndpointURL(u) {
		return ""
	}
	return raw
}

// ImportToken stores an externally issued BC5 access token (a personal
// access token) as the current credential, in one write, together with the
// identity it was verified to authenticate as and the expiry the server
// reported for it (zero when it reported none). The token has no refresh
// token and no token endpoint: a zero expiry is the non-expiring path
// AccessToken already takes, and a reported one makes AccessToken refuse
// the token near expiry with "No refresh token available" rather than
// letting requests start failing — either way the remedy is to import
// again. Scope is what the token was verified or declared to carry.
//
// ctx bounds the wait for the credential's cross-process lock, so a
// canceled import stores nothing.
func (m *Manager) ImportToken(ctx context.Context, token, scope, userID, userEmail string, expiresAt time.Time) error {
	if scope != scopeRead && scope != scopeFull {
		return output.ErrUsage("Invalid scope. Use 'read' or 'full'")
	}
	creds := &Credentials{
		AccessToken: token,
		OAuthType:   oauthTypeBC5,
		Scope:       scope,
		UserID:      userID,
		UserEmail:   userEmail,
		Source:      CredentialSourceToken,
	}
	if !expiresAt.IsZero() {
		creds.ExpiresAt = expiresAt.Unix()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	credKey := m.credentialKey()
	// Under the credential's cross-process lock so the import cannot land
	// in the middle of another process's refresh, which would then save
	// the credential this one replaced back over it — and under the
	// caller's context, so a person who stops the import while it waits
	// for that lock does not get the token stored a moment later anyway.
	return m.store.withKeyLock(ctx, credKey, func() error {
		return m.store.SaveContext(ctx, credKey, creds)
	})
}

// Provider is the authorization server OAuth discovery selected, found
// ahead of a login so the caller can decide what to run against it — `auth
// login` asks who this computer connects as only where Basecamp's own server
// can connect an agent — and then hand it to Login or ConnectAgent, which
// use it instead of discovering again.
type Provider struct{ disc *discovery }

// Basecamp reports whether discovery selected Basecamp's own authorization
// server, the one that runs the device flow and connects agents, rather
// than the Launchpad fallback.
func (p *Provider) Basecamp() bool {
	return p != nil && p.disc.oauthType == oauthTypeBC5
}

// DiscoverProvider runs OAuth discovery for the configured base URL, saying
// what it selected through log as a login would.
func (m *Manager) DiscoverProvider(ctx context.Context, log func(string)) (*Provider, error) {
	if log == nil {
		log = func(string) {}
	}
	disc, err := m.discoverOAuth(ctx, log)
	if err != nil {
		return nil, err
	}
	return &Provider{disc: disc}, nil
}

// discoverOrUse is the discovery a flow runs under: the provider its caller
// already found, or a fresh discovery.
func (m *Manager) discoverOrUse(ctx context.Context, p *Provider, log func(string)) (*discovery, error) {
	if p != nil {
		return p.disc, nil
	}
	return m.discoverOAuth(ctx, log)
}

// discovery is the outcome of provider selection: the OAuth config to use
// and which login flow it drives.
type discovery struct {
	config    *oauth.Config
	oauthType string
	issuer    string
}

// discoverOAuth performs resource-first OAuth discovery (RFC 9728 → RFC 8414)
// from the configured base URL's origin. Only the two soft pre-selection
// outcomes fall back to Launchpad; once a BC5 issuer is selected, every
// failure is returned loudly — never converted into a Launchpad attempt.
func (m *Manager) discoverOAuth(ctx context.Context, log func(string)) (*discovery, error) {
	if issuer := os.Getenv(oauthIssuerEnv); issuer != "" {
		return pinnedIssuerDiscovery(issuer, log)
	}

	origin, err := resourceOrigin(m.cfg.BaseURL)
	if err != nil {
		return nil, err
	}

	// Both discovery hops ride the BC5 lane client. Hop 2 (the advertised
	// issuer's metadata) would otherwise ride the SDK's internal default
	// client, whose policy blocks loopback and knows nothing of the CLI's
	// local configuration — a local resource's local advertised issuer would
	// be refused right after hop 1 succeeded. The lane client carries the
	// per-provenance policy (AllowLoopback iff cfg.BaseURL is local), so
	// enforcement is preserved in both modes, and the SDK still adds its own
	// redirect suppression around it.
	discoveryClient, err := m.bc5Client()
	if err != nil {
		return nil, err
	}
	discoverer := oauth.NewDiscoverer(discoveryClient, oauth.WithIssuerHTTPClient(discoveryClient))
	res, err := discoverer.DiscoverFromResource(ctx, origin)
	if err != nil {
		// Hard selection failure: propagate unchanged. output.AsError at the
		// root maps the wrapped *basecamp.Error taxonomy to exit codes.
		return nil, err
	}

	if res.IsFallback() {
		if res.FallbackReason == oauth.FallbackResourceDiscoveryFailed {
			log(fmt.Sprintf("warning: OAuth discovery failed for %s, using Launchpad fallback", origin))
			if hint := m.privateBaseURLHint(ctx, origin); hint != "" {
				log("hint: " + hint)
			}
		}
		lpURL, lpErr := m.launchpadURL()
		if lpErr != nil {
			return nil, lpErr
		}
		authz := lpURL + "/authorization/new"
		fallbackCfg := &oauth.Config{
			AuthorizationEndpoint: &authz,
			TokenEndpoint:         lpURL + "/authorization/token",
		}
		log(fmt.Sprintf("Authenticating via launchpad (%s)", authz))
		return &discovery{config: fallbackCfg, oauthType: oauthTypeLaunchpad}, nil
	}

	log(fmt.Sprintf("Authenticating via %s (device flow)", res.Issuer))
	return &discovery{config: res.Config, oauthType: oauthTypeBC5, issuer: res.Issuer}, nil
}

// oauthIssuerEnv pins the BC5 authorization server, bypassing discovery.
//
// It exists for the production dark pilot: a server whose OAuth surface is
// dark answers discovery with 404 while still serving piloted clients, so the
// only way to reach it is to name it. It is not a configuration surface and
// is removed once the server advertises itself.
const oauthIssuerEnv = "BASECAMP_OAUTH_ISSUER"

// pinnedIssuerDiscovery builds the BC5 device-flow config from a pinned
// issuer origin, deriving the endpoints Basecamp mounts under /oauth. The
// issuer is operator-supplied environment, so it passes the same endpoint
// checks a discovery document would, and the derived endpoints are checked
// again by loginDevice before any POST. A rejected value is never echoed
// (like a base URL, it can carry userinfo or a query string); the accepted
// one is announced, reduced to one line, so the operator sees what was
// pinned — as the discovered issuer is.
func pinnedIssuerDiscovery(issuer string, log func(string)) (*discovery, error) {
	issuer = strings.TrimRight(strings.TrimSpace(issuer), "/")
	u, err := url.Parse(issuer)
	// The delimiters are checked on the raw value: url.Parse reports an
	// empty query or fragment ("https://as.example#") as absent, while the
	// endpoints derived by concatenation below would carry it.
	if err != nil || u.Opaque != "" || !isSecureEndpointURL(u) || u.Path != "" || strings.ContainsAny(issuer, "?#") {
		return nil, output.ErrAuth("invalid " + oauthIssuerEnv + ": must be an origin — an absolute https URL (or http on loopback) with a hostname and no path, userinfo, query, or fragment")
	}
	deviceEndpoint := issuer + "/oauth/device_authorizations"
	cfg := &oauth.Config{
		Issuer:                      issuer,
		TokenEndpoint:               issuer + "/oauth/tokens",
		DeviceAuthorizationEndpoint: &deviceEndpoint,
		GrantTypesSupported:         []string{oauth.DeviceCodeGrantType, "refresh_token"},
	}
	log(fmt.Sprintf("Authenticating via %s (device flow, pinned by %s)", richtext.SanitizeSingleLine(issuer), oauthIssuerEnv))
	return &discovery{config: cfg, oauthType: oauthTypeBC5, issuer: issuer}, nil
}

// resourceOrigin reduces the configured base URL to a bare scheme://host[:port]
// origin for RFC 9728 protected-resource discovery, CANONICALIZED: lowercase
// scheme and host, explicit default ports stripped. The SDK binds the
// protected-resource metadata's resource identifier to this string code-point
// exact, so an equivalent spelling (HTTPS://3.BasecampAPI.com,
// https://3.basecampapi.com:443) would otherwise mismatch the advertised
// identifier and silently soft-fall back to Launchpad. Only the path is
// stripped and case/default-port normalized; every other deviation is rejected
// rather than laundered. Validation failures never echo the raw URL: userinfo,
// query strings, and fragments can carry secrets, and parse errors can
// reproduce their input.
func resourceOrigin(baseURL string) (string, error) {
	fail := func(rule string) (string, error) {
		return "", output.ErrUsage("invalid base URL: " + rule)
	}

	u, err := url.Parse(baseURL)
	if err != nil {
		return fail("not a parseable URL")
	}
	if u.Opaque != "" || !u.IsAbs() {
		return fail("must be an absolute URL")
	}
	if u.Hostname() == "" {
		return fail("must include a hostname")
	}
	// The localhost carve-out checks the LOWERCASED host: DNS names are
	// case-insensitive, so http://LocalHost is as local as http://localhost.
	if u.Scheme != "https" && (u.Scheme != "http" || !hostutil.IsLocalhost(strings.ToLower(u.Host))) {
		return fail("scheme must be https (or http on localhost)")
	}
	if u.User != nil {
		return fail("userinfo is not allowed")
	}
	// ForceQuery catches the bare-"?" form ("https://host?"), which parses
	// with an empty RawQuery but still carries a query component.
	if u.RawQuery != "" || u.ForceQuery {
		return fail("query string is not allowed")
	}
	if u.Fragment != "" {
		return fail("fragment is not allowed")
	}
	// url.Parse lowercases the scheme; the host keeps its input case and must
	// be lowered here (DNS names are case-insensitive, the code-point binding
	// is not). Hostname() strips IPv6 brackets — restore them so the origin
	// stays a parseable URL.
	hostname := strings.ToLower(u.Hostname())
	if strings.Contains(hostname, ":") {
		hostname = "[" + hostname + "]"
	}
	host := hostname
	if port := u.Port(); port != "" {
		// url.Parse requires a numeric port but does not range-check it.
		n, portErr := strconv.Atoi(port)
		if portErr != nil || n < 1 || n > 65535 {
			return fail("port must be between 1 and 65535")
		}
		// Strip an explicit default port (the canonical origin form) and
		// normalize leading zeros; any other port is kept numerically.
		if (u.Scheme != "https" || n != 443) && (u.Scheme != "http" || n != 80) {
			host += ":" + strconv.Itoa(n)
		}
	}

	return u.Scheme + "://" + host, nil
}

func (m *Manager) launchpadURL() (string, error) {
	if u := os.Getenv("BASECAMP_LAUNCHPAD_URL"); u != "" {
		if err := hostutil.RequireSecureURL(u); err != nil {
			return "", fmt.Errorf("BASECAMP_LAUNCHPAD_URL: %w", err)
		}
		return u, nil
	}
	return "https://launchpad.37signals.com", nil
}

// launchpadClientCredentials resolves the Launchpad OAuth client: env var
// overrides first, then the built-in production credentials.
func launchpadClientCredentials(log func(string)) (*ClientCredentials, error) {
	creds, err := resolveClientCredentials(log)
	if err != nil {
		return nil, err
	}
	if creds != nil {
		return creds, nil
	}

	// Use built-in defaults for production Launchpad
	return &ClientCredentials{
		ClientID:     launchpadClientID,
		ClientSecret: launchpadClientSecret,
	}, nil
}

// ClientEnvHint is the remedy for a half-set BASECAMP_OAUTH_CLIENT_ID and
// BASECAMP_OAUTH_CLIENT_SECRET pair. Logging in reads the same pair and
// fails the same way, so the login is no remedy; the environment is.
const ClientEnvHint = "Set both BASECAMP_OAUTH_CLIENT_ID and BASECAMP_OAUTH_CLIENT_SECRET, or unset both to use the built-in client"

// resolveClientCredentials reads OAuth client credentials from environment
// variables BASECAMP_OAUTH_CLIENT_ID and BASECAMP_OAUTH_CLIENT_SECRET.
// Both must be set together. Returns nil, nil when neither is set.
func resolveClientCredentials(log func(string)) (*ClientCredentials, error) {
	clientID := os.Getenv("BASECAMP_OAUTH_CLIENT_ID")
	clientSecret := os.Getenv("BASECAMP_OAUTH_CLIENT_SECRET")

	if clientID == "" && clientSecret == "" {
		return nil, nil
	}
	if clientID == "" {
		return nil, errClientEnv("BASECAMP_OAUTH_CLIENT_ID is required when BASECAMP_OAUTH_CLIENT_SECRET is set")
	}
	if clientSecret == "" {
		return nil, errClientEnv("BASECAMP_OAUTH_CLIENT_SECRET is required when BASECAMP_OAUTH_CLIENT_ID is set")
	}

	log("Using custom OAuth client credentials from BASECAMP_OAUTH_CLIENT_ID/SECRET")
	return &ClientCredentials{ClientID: clientID, ClientSecret: clientSecret}, nil
}

// errClientEnv is an auth_required error whose remedy is the client
// environment, not a login.
func errClientEnv(msg string) *output.Error {
	e := output.ErrAuth(msg)
	e.Hint = ClientEnvHint
	return e
}

// isSecureEndpointURL reports whether u uses a scheme safe for OAuth endpoints
// derived from the server-controlled discovery document: https, or http only on
// loopback for local development. The URL must also be absolute with a hostname —
// url.Parse accepts opaque forms like "https:foo" and port-only authorities like
// "https://:3000/" that carry the right scheme but no hostname, which would
// otherwise slip through to the transport or browser launcher. URLs carrying
// userinfo (user:pass@host) are rejected outright: they enable phishing
// displays in browsers and net/http synthesizes a Basic Authorization header
// from them. Centralizing the rule keeps the authorization, token, device, and
// verification-URI checks consistent.
func isSecureEndpointURL(u *url.URL) bool {
	if u.Hostname() == "" {
		return false
	}
	// Userinfo enables phishing display in browsers ("evil.example@real.host")
	// and Basic-auth synthesis in net/http requests.
	if u.User != nil {
		return false
	}
	// url.Parse requires a numeric port but does not range-check it, so
	// https://host:70000/ parses cleanly yet is undialable and unlaunchable.
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return false
		}
	}
	// IsLocalhost takes the host:port form and strips the port itself. DNS
	// hostnames are case-insensitive: lowercase before matching so a
	// mixed-case loopback (http://LocalHost:3001) is not rejected as
	// insecure — the same normalization resourceOrigin applies.
	return u.Scheme == "https" || (u.Scheme == "http" && hostutil.IsLocalhost(strings.ToLower(u.Host)))
}

// requireSecureOAuthEndpoint parses and validates a server-controlled OAuth
// endpoint URL with isSecureEndpointURL, returning an auth-class error naming
// the endpoint when it fails. The endpoint is echoed with its userinfo
// masked, and not at all when it does not parse: the error reaches status
// output and transcripts, and a stored endpoint is exactly where a secret
// in userinfo would sit.
func requireSecureOAuthEndpoint(name, endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return output.ErrAuth(fmt.Sprintf("invalid %s: %v", name, err))
	}
	if !isSecureEndpointURL(u) {
		if u.User != nil {
			u.User = url.User("xxxxx")
		}
		return output.ErrAuth(fmt.Sprintf("invalid %s %q: must be an absolute https URL (or http on loopback) with a hostname, no userinfo, and a valid port", name, u.String()))
	}
	return nil
}

func (m *Manager) buildAuthURL(authorizationEndpoint, state, clientID string, opts *LoginOptions) (string, error) {
	u, err := url.Parse(authorizationEndpoint)
	if err != nil {
		return "", output.ErrAuth(fmt.Sprintf("invalid authorization endpoint %q: %v", authorizationEndpoint, err))
	}

	// The authorization endpoint comes from the server-controlled discovery
	// document and is later dispatched to the OS browser handler (xdg-open /
	// open). Restrict it to https (or http on loopback for local development)
	// so a hostile discovery doc can't hand the OS a file:// (or other) URL.
	if !isSecureEndpointURL(u) {
		return "", output.ErrAuth(fmt.Sprintf("invalid authorization endpoint %q: must be an absolute https URL (or http on loopback)", authorizationEndpoint))
	}

	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", opts.RedirectURI)
	q.Set("state", state)
	q.Set("type", "web_server")

	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (m *Manager) exchangeCode(ctx context.Context, cfg *oauth.Config, code string, clientCreds *ClientCredentials, opts *LoginOptions) (*Credentials, error) {
	// The token endpoint comes from the server-controlled discovery document
	// and receives the authorization code plus client credentials. The SDK's
	// RequireSecureEndpoint only checks scheme==https, which lets userinfo
	// (https://legit@evil.com/token) and empty-host forms through. Apply the
	// same strict check used for the other OAuth endpoints.
	if err := requireSecureOAuthEndpoint("token endpoint", cfg.TokenEndpoint); err != nil {
		return nil, err
	}

	// The web-flow code exchange is Launchpad-provenance traffic (BC5 logins
	// go through the device flow), so it rides the Launchpad lane client.
	laneClient, laneErr := m.launchpadClient()
	if laneErr != nil {
		return nil, laneErr
	}
	exchanger := oauth.NewExchanger(laneClient)

	req := oauth.ExchangeRequest{
		TokenEndpoint:   cfg.TokenEndpoint,
		Code:            code,
		RedirectURI:     opts.RedirectURI,
		ClientID:        clientCreds.ClientID,
		ClientSecret:    clientCreds.ClientSecret,
		UseLegacyFormat: true,
	}

	token, err := exchanger.Exchange(ctx, req)
	if err != nil {
		return nil, wrapOAuthError("token exchange failed", err)
	}

	creds := &Credentials{
		AccessToken:  token.AccessToken,
		RefreshToken: token.RefreshToken,
	}
	if !token.ExpiresAt.IsZero() {
		creds.ExpiresAt = token.ExpiresAt.Unix()
	}
	return creds, nil
}

// parseCallbackURL extracts the authorization code from a pasted callback URL.
// It trims whitespace, strips surrounding quotes/backticks, validates the state
// parameter, and checks for OAuth error responses.
func parseCallbackURL(rawURL, expectedState string) (string, error) {
	// Trim whitespace and surrounding quotes/backticks
	rawURL = strings.TrimSpace(rawURL)
	rawURL = strings.Trim(rawURL, "\"'`")
	rawURL = strings.TrimSpace(rawURL)

	if rawURL == "" {
		return "", fmt.Errorf("empty callback URL")
	}

	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("invalid callback URL: %w", err)
	}

	q := u.Query()

	// Check for OAuth error response
	if errParam := q.Get("error"); errParam != "" {
		desc := q.Get("error_description")
		if desc != "" {
			return "", fmt.Errorf("OAuth error: %s — %s", errParam, desc)
		}
		return "", fmt.Errorf("OAuth error: %s", errParam)
	}

	code := q.Get("code")
	if code == "" {
		return "", fmt.Errorf("no authorization code in callback URL")
	}

	state := q.Get("state")
	if state != expectedState {
		return "", fmt.Errorf("state mismatch: expected %q, got %q", expectedState, state)
	}

	return code, nil
}

// readCallbackInput reads one line from reader and parses it as a callback URL.
// It respects context cancellation for timeout support.
//
// On context cancellation the blocked read goroutine is orphaned. This is
// acceptable for a CLI process that exits shortly after Login returns. Callers
// in long-lived processes should pass an io.ReadCloser and close it on error
// to unblock the goroutine.
func readCallbackInput(ctx context.Context, reader io.Reader, expectedState string) (string, error) {
	type result struct {
		line string
		err  error
	}
	ch := make(chan result, 1)

	go func() {
		scanner := bufio.NewScanner(reader)
		if scanner.Scan() {
			ch <- result{line: scanner.Text()}
		} else if err := scanner.Err(); err != nil {
			ch <- result{err: err}
		} else {
			ch <- result{err: fmt.Errorf("no input received")}
		}
	}()

	select {
	case <-ctx.Done():
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("timed out waiting for callback URL: %w", ctx.Err())
		}
		return "", fmt.Errorf("canceled waiting for callback URL: %w", ctx.Err())
	case r := <-ch:
		if r.err != nil {
			return "", r.err
		}
		return parseCallbackURL(r.line, expectedState)
	}
}

// openBrowser opens the specified URL in the default browser.
func openBrowser(url string) error {
	return hostutil.OpenBrowser(url)
}

// bc3TokenPrefix is the prefix for tokens issued by Basecamp 3's OAuth server.
const bc3TokenPrefix = "bc_at_"

// AuthorizationEndpoint returns the authorization info endpoint URL for the
// current authentication context. BASECAMP_TOKEN takes precedence over stored
// credentials (mirroring AccessToken), with the token prefix used to determine
// the issuer. When no env token is set, stored OAuth type drives selection.
func (m *Manager) AuthorizationEndpoint(ctx context.Context) (string, error) {
	// BASECAMP_TOKEN wins — match AccessToken() precedence (auth.go line 75).
	if envToken := os.Getenv("BASECAMP_TOKEN"); envToken != "" {
		if strings.HasPrefix(envToken, bc3TokenPrefix) {
			// The same origin-level document a stored BC5 credential asks
			// for: a pathful base URL must not turn it into /api/v1/...
			return m.AuthorizationEndpointFor(oauthTypeBC5)
		}
		lpURL, err := m.launchpadURL()
		if err != nil {
			return "", err
		}
		return strings.TrimSuffix(lpURL, "/") + "/authorization.json", nil
	}

	return m.AuthorizationEndpointFor(m.GetOAuthType())
}

// AuthorizationEndpointFor returns the authorization info endpoint for a
// credential of the given OAuth type, whether or not it is stored yet.
func (m *Manager) AuthorizationEndpointFor(oauthType string) (string, error) {
	switch oauthType {
	case "bc3", oauthTypeBC5, oauthTypeAgent:
		// An agent self-token is minted by Basecamp's own authorization
		// server, so it asks the same origin-level document a bc5
		// credential does.
		//
		// resourceOrigin, not NormalizeBaseURL: the latter only trims a
		// trailing slash, so a pathful BaseURL (https://host/api/v1 —
		// explicitly supported by resourceOrigin) would yield a misrouted
		// https://host/api/v1/authorization.json.
		origin, err := resourceOrigin(m.cfg.BaseURL)
		if err != nil {
			return "", err
		}
		return origin + "/authorization.json", nil
	case oauthTypeLaunchpad, "":
		// "launchpad" = stored credentials; "" = no stored credentials and
		// no env token (shouldn't normally reach here since IsAuthenticated
		// would have caught it, but handle gracefully).
		lpURL, err := m.launchpadURL()
		if err != nil {
			return "", err
		}
		return strings.TrimSuffix(lpURL, "/") + "/authorization.json", nil
	default:
		return "", output.ErrAuth("Unknown OAuth type: " + oauthType)
	}
}

// GetOAuthType returns the OAuth type for the current credential key
// ("bc5", "launchpad", or legacy "bc3").
func (m *Manager) GetOAuthType() string {
	credKey := m.credentialKey()
	creds, err := m.store.Load(credKey)
	if err != nil {
		return ""
	}
	m.remember(creds)
	return creds.OAuthType
}

// accountResourceURNPrefix is the RFC 8707 resource indicator BC5 binds an
// account-scoped token to. The trailing segment is the account's public ID —
// the same one that appears in Basecamp URLs.
const accountResourceURNPrefix = "urn:bc:account:"

// AccountID returns the account a BC5 token is bound to, derived from its
// stored RFC 8707 resource indicator, or "" when the credentials carry no
// account binding (Launchpad tokens, or a resource naming the service
// origin rather than one account).
//
// The binding is authoritative: the token grants access to exactly this
// account, so there is nothing to discover over the network and no picker to
// show. It also works where account discovery cannot — /authorization.json
// is served only on the API host, which beta deployments don't route.
//
// BASECAMP_TOKEN wins — match AccessToken() precedence. Requests carry the
// environment token, which is bound to whatever the operator issued it for;
// answering with a stored token's account would silently address the wrong
// one. Fall through to discovery, which asks using the token in play.
func (m *Manager) AccountID() string {
	if os.Getenv("BASECAMP_TOKEN") != "" {
		return ""
	}

	creds, err := m.store.Load(m.credentialKey())
	if err != nil {
		return ""
	}
	m.remember(creds)

	id := strings.TrimPrefix(creds.Resource, accountResourceURNPrefix)
	if id == creds.Resource || id == "" {
		return ""
	}

	// Digits only: this feeds URL construction, and a resource indicator is
	// server-controlled data.
	for _, r := range id {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return id
}

// GetUserEmail returns the stored user email for the current credential key.
func (m *Manager) GetUserEmail() string {
	credKey := m.credentialKey()
	creds, err := m.store.Load(credKey)
	if err != nil {
		return ""
	}
	m.remember(creds)
	return creds.UserEmail
}

// SetUserEmail stores the user email for the current credential key
// without modifying the stored user ID.
//
// BASECAMP_TOKEN wins — match AccessToken() precedence. The email was
// fetched with the environment token, so it names that token's user, not
// whoever the stored credentials belong to; writing it there would
// mislabel them. Skipping the store also keeps a token session off the
// keyring probe and the fallback warning it can raise.
//
// An empty email is an omission, not a value: an in-house (bc3) token's
// authorization document carries only the identity id, and a caller
// relaying that must not blank what a login stored.
func (m *Manager) SetUserEmail(ctx context.Context, email string) error {
	if os.Getenv("BASECAMP_TOKEN") != "" || email == "" {
		return nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	credKey := m.credentialKey()
	// Load and save are one read-modify-write, so they are taken under the
	// credential's cross-process lock: without it this write would put the
	// whole credential back as it was read, undoing a token another process
	// rotated in between.
	//
	// Under the caller's context too. This is a best-effort writeback its
	// callers do not even check, so it must not be able to hold a finished
	// or canceled command for the length of another process's refresh.
	return m.store.withKeyLock(ctx, credKey, func() error {
		creds, err := m.store.LoadContext(ctx, credKey)
		if err != nil {
			return err
		}
		creds.UserEmail = email
		return m.store.SaveContext(ctx, credKey, creds)
	})
}

// SetUserIdentity stores the user ID and email for the current credential
// key. As with SetUserEmail, an empty value leaves the stored field alone.
// Unlike it, BASECAMP_TOKEN does not suppress the write: a login stores
// its new credential and then records who it verified as, whatever the
// environment holds, so the caller decides whose identity this is.
func (m *Manager) SetUserIdentity(ctx context.Context, userID, email string) error {
	if userID == "" && email == "" {
		return nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	credKey := m.credentialKey()
	// One read-modify-write, under the credential's cross-process lock and
	// the caller's context, for the reasons SetUserEmail gives.
	return m.store.withKeyLock(ctx, credKey, func() error {
		creds, err := m.store.LoadContext(ctx, credKey)
		if err != nil {
			return err
		}
		if userID != "" {
			creds.UserID = userID
		}
		if email != "" {
			creds.UserEmail = email
		}
		return m.store.SaveContext(ctx, credKey, creds)
	})
}

// CredentialKey returns the current credential storage key.
// This is exported for use in commands that need to display or lookup credentials.
func (m *Manager) CredentialKey() string {
	return m.credentialKey()
}

// GetStore returns the credential store.
func (m *Manager) GetStore() *Store {
	return m.store
}

// SetStore replaces the credential store. Used in tests to inject
// a file-backed store rooted in a temp directory.
func (m *Manager) SetStore(s *Store) {
	m.store = s
}

// SetClock sets the time a remembered mint verdict is read and written
// against, for a caller that drives time itself; nil means time.Now.
func (m *Manager) SetClock(clock func() time.Time) {
	m.clock = clock
}
