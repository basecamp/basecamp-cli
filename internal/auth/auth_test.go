package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp/oauth"
	"github.com/basecamp/cli/credstore"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/config"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// syncLogger is a thread-safe log collector for remote-mode login tests.
// It captures all log messages under a mutex and signals authReady when it
// sees the auth URL (a line starting with "http" containing "/authorization/new").
type syncLogger struct {
	mu        sync.Mutex
	logs      []string
	authReady chan string // receives the auth URL once seen
	signaled  bool
}

func newSyncLogger() *syncLogger {
	return &syncLogger{authReady: make(chan string, 1)}
}

func (sl *syncLogger) log(msg string) {
	sl.mu.Lock()
	defer sl.mu.Unlock()
	sl.logs = append(sl.logs, msg)

	if !sl.signaled {
		trimmed := strings.TrimSpace(msg)
		if strings.HasPrefix(trimmed, "http") && strings.Contains(trimmed, "/authorization/new") {
			sl.signaled = true
			sl.authReady <- trimmed
		}
	}
}

func (sl *syncLogger) snapshot() []string {
	sl.mu.Lock()
	defer sl.mu.Unlock()
	cp := make([]string, len(sl.logs))
	copy(cp, sl.logs)
	return cp
}

// newTestStore creates a file-backed credential store for testing.
func newTestStore(t *testing.T, dir string) *Store {
	t.Helper()
	t.Setenv("BASECAMP_NO_KEYRING", "1")
	return NewStore(dir)
}

func TestNewStore(t *testing.T) {
	tmpDir := t.TempDir()
	store := NewStore(tmpDir)

	// Store should be created (may or may not use keyring depending on system)
	require.NotNil(t, store, "NewStore returned nil")
}

func TestStoreFileBackend(t *testing.T) {
	tmpDir := t.TempDir()
	store := newTestStore(t, tmpDir)

	origin := "https://test.example.com"
	creds := &Credentials{
		AccessToken:  "test-access-token",
		RefreshToken: "test-refresh-token",
		ExpiresAt:    time.Now().Unix() + 3600,
		Scope:        "read",
		OAuthType:    "launchpad",
		UserID:       "12345",
	}

	// Save credentials
	err := store.Save(origin, creds)
	require.NoError(t, err, "Save failed")

	// Load credentials
	loaded, err := store.Load(origin)
	require.NoError(t, err, "Load failed")

	// Verify values match
	assert.Equal(t, creds.AccessToken, loaded.AccessToken)
	assert.Equal(t, creds.RefreshToken, loaded.RefreshToken)
	assert.Equal(t, creds.ExpiresAt, loaded.ExpiresAt)
	assert.Equal(t, creds.Scope, loaded.Scope)
	assert.Equal(t, creds.OAuthType, loaded.OAuthType)
	assert.Equal(t, creds.UserID, loaded.UserID)
}

func TestStoreMultipleOrigins(t *testing.T) {
	tmpDir := t.TempDir()
	store := newTestStore(t, tmpDir)

	// Save credentials for two different origins
	origin1 := "https://origin1.example.com"
	origin2 := "https://origin2.example.com"

	creds1 := &Credentials{AccessToken: "token1", ExpiresAt: time.Now().Unix() + 3600}
	creds2 := &Credentials{AccessToken: "token2", ExpiresAt: time.Now().Unix() + 3600}

	require.NoError(t, store.Save(origin1, creds1), "Save origin1 failed")
	require.NoError(t, store.Save(origin2, creds2), "Save origin2 failed")

	// Load and verify each origin
	loaded1, err := store.Load(origin1)
	require.NoError(t, err, "Load origin1 failed")
	assert.Equal(t, "token1", loaded1.AccessToken)

	loaded2, err := store.Load(origin2)
	require.NoError(t, err, "Load origin2 failed")
	assert.Equal(t, "token2", loaded2.AccessToken)
}

func TestStoreDelete(t *testing.T) {
	tmpDir := t.TempDir()
	store := newTestStore(t, tmpDir)

	origin := "https://delete-test.example.com"
	creds := &Credentials{AccessToken: "to-be-deleted", ExpiresAt: time.Now().Unix() + 3600}

	// Save then delete
	require.NoError(t, store.Save(origin, creds), "Save failed")
	require.NoError(t, store.Delete(origin), "Delete failed")

	// Load should fail
	_, err := store.Load(origin)
	assert.Error(t, err, "Load should fail after delete")
}

func TestStoreLoadMissing(t *testing.T) {
	tmpDir := t.TempDir()
	store := newTestStore(t, tmpDir)

	// Load non-existent origin should fail
	_, err := store.Load("https://nonexistent.example.com")
	assert.Error(t, err, "Load should fail for non-existent origin")
}

func TestNewManager(t *testing.T) {
	cfg := &config.Config{
		BaseURL: "https://3.basecampapi.com",
	}

	manager := NewManager(cfg, http.DefaultClient)

	require.NotNil(t, manager, "NewManager returned nil")
	assert.Equal(t, cfg, manager.cfg, "Manager config not set correctly")
	assert.Equal(t, http.DefaultClient, manager.httpClient, "Manager httpClient not set correctly")
	assert.NotNil(t, manager.store, "Manager store not initialized")
}

func TestIsAuthenticatedWithEnvToken(t *testing.T) {
	// Save and restore env var
	original := os.Getenv("BASECAMP_TOKEN")
	defer func() {
		if original == "" {
			os.Unsetenv("BASECAMP_TOKEN")
		} else {
			os.Setenv("BASECAMP_TOKEN", original)
		}
	}()

	tmpDir := t.TempDir()

	cfg := &config.Config{
		BaseURL: "https://3.basecampapi.com",
	}
	manager := NewManager(cfg, http.DefaultClient)
	// Use file backend with empty temp dir to ensure no stored creds
	manager.store = newTestStore(t, tmpDir)

	// Without env token
	os.Unsetenv("BASECAMP_TOKEN")
	assert.False(t, manager.IsAuthenticated(), "Should not be authenticated without token")

	// With env token
	os.Setenv("BASECAMP_TOKEN", "test-env-token")
	assert.True(t, manager.IsAuthenticated(), "Should be authenticated with BASECAMP_TOKEN env var")
}

func TestIsAuthenticatedWithStoredCreds(t *testing.T) {
	// Ensure no env token
	original := os.Getenv("BASECAMP_TOKEN")
	defer func() {
		if original == "" {
			os.Unsetenv("BASECAMP_TOKEN")
		} else {
			os.Setenv("BASECAMP_TOKEN", original)
		}
	}()
	os.Unsetenv("BASECAMP_TOKEN")

	tmpDir := t.TempDir()

	// Override config dir for test
	cfg := &config.Config{
		BaseURL: "https://3.basecampapi.com",
	}
	manager := NewManager(cfg, http.DefaultClient)
	manager.store = newTestStore(t, tmpDir)

	// Without stored creds
	assert.False(t, manager.IsAuthenticated(), "Should not be authenticated without stored credentials")

	// Save credentials
	creds := &Credentials{
		AccessToken:  "test-token",
		RefreshToken: "test-refresh",
		ExpiresAt:    time.Now().Unix() + 3600,
	}
	manager.store.Save("https://3.basecampapi.com", creds)

	// With stored creds
	assert.True(t, manager.IsAuthenticated(), "Should be authenticated with stored credentials")
}

func TestSetUserEmail(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := &config.Config{
		BaseURL: "https://3.basecampapi.com",
	}
	manager := NewManager(cfg, http.DefaultClient)
	manager.store = newTestStore(t, tmpDir)

	// Save initial credentials with a user ID
	creds := &Credentials{
		AccessToken: "test-token",
		ExpiresAt:   time.Now().Unix() + 3600,
		UserID:      "original-id",
	}
	require.NoError(t, manager.store.Save("https://3.basecampapi.com", creds))

	// Set email only
	err := manager.SetUserEmail(context.Background(), "test@example.com")
	require.NoError(t, err)

	// Verify email was saved and UserID was not modified
	loaded, err := manager.store.Load("https://3.basecampapi.com")
	require.NoError(t, err)
	assert.Equal(t, "test@example.com", loaded.UserEmail)
	assert.Equal(t, "original-id", loaded.UserID)
}

// Regression: `basecamp people me` on BASECAMP_TOKEN stored the fetched
// email through SetUserEmail, the one read path with no env-token guard.
// That both mislabeled any stored credentials with the env token's user and
// ran the keyring probe — so a CI host with a locked keychain now warned
// about plaintext credentials it neither stored nor read.
func TestSetUserEmailSkipsStoreOnEnvToken(t *testing.T) {
	t.Setenv("BASECAMP_TOKEN", "bc_at_from_environment")
	swapNewCredStore(t, func(credstore.StoreOptions) credStore {
		t.Error("a token session must not construct the credential store")
		return &fallenBackStore{}
	})
	manager := NewManager(&config.Config{BaseURL: "https://3.basecampapi.com"}, http.DefaultClient)
	manager.store = NewStore(t.TempDir())

	require.NoError(t, manager.SetUserEmail(context.Background(), "someone@example.com"))
}

func TestSetUserIdentity(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := &config.Config{
		BaseURL: "https://3.basecampapi.com",
	}
	manager := NewManager(cfg, http.DefaultClient)
	manager.store = newTestStore(t, tmpDir)

	// Save initial credentials
	creds := &Credentials{
		AccessToken: "test-token",
		ExpiresAt:   time.Now().Unix() + 3600,
	}
	require.NoError(t, manager.store.Save("https://3.basecampapi.com", creds))

	// Set user identity
	err := manager.SetUserIdentity(context.Background(), "67890", "test@example.com")
	require.NoError(t, err)

	// Verify both were saved
	loaded, err := manager.store.Load("https://3.basecampapi.com")
	require.NoError(t, err)
	assert.Equal(t, "67890", loaded.UserID)
	assert.Equal(t, "test@example.com", loaded.UserEmail)
}

func TestLogout(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := &config.Config{
		BaseURL: "https://3.basecampapi.com",
	}
	manager := NewManager(cfg, http.DefaultClient)
	manager.store = newTestStore(t, tmpDir)

	// Save credentials
	creds := &Credentials{
		AccessToken: "test-token",
		ExpiresAt:   time.Now().Unix() + 3600,
	}
	manager.store.Save("https://3.basecampapi.com", creds)

	// Credentials without an OAuth type are Launchpad's: nothing to revoke,
	// but the local copy still goes.
	result, err := manager.Logout(context.Background())
	require.NoError(t, err, "Logout failed")
	assert.Equal(t, &LogoutResult{Skipped: RevokeSkippedLaunchpad}, result)

	// Should no longer be authenticated
	assert.False(t, manager.IsAuthenticated(), "Should not be authenticated after logout")

	_, err = manager.Logout(context.Background())
	assert.ErrorIs(t, err, ErrNoCredential)
}

func TestCredentialsJSON(t *testing.T) {
	creds := &Credentials{
		AccessToken:   "access",
		RefreshToken:  "refresh",
		ExpiresAt:     1234567890,
		Scope:         "read",
		OAuthType:     "launchpad",
		TokenEndpoint: "https://example.com/token",
		UserID:        "12345",
	}

	data, err := json.Marshal(creds)
	require.NoError(t, err, "Marshal failed")

	var loaded Credentials
	require.NoError(t, json.Unmarshal(data, &loaded), "Unmarshal failed")

	assert.Equal(t, creds.AccessToken, loaded.AccessToken, "AccessToken mismatch")
	assert.Equal(t, creds.RefreshToken, loaded.RefreshToken, "RefreshToken mismatch")
	assert.Equal(t, creds.ExpiresAt, loaded.ExpiresAt, "ExpiresAt mismatch")
	assert.Equal(t, creds.Scope, loaded.Scope, "Scope mismatch")
	assert.Equal(t, creds.OAuthType, loaded.OAuthType, "OAuthType mismatch")
	assert.Equal(t, creds.TokenEndpoint, loaded.TokenEndpoint, "TokenEndpoint mismatch")
	assert.Equal(t, creds.UserID, loaded.UserID, "UserID mismatch")
}

func TestOAuthConfigJSON(t *testing.T) {
	authz := "https://auth.example.com/authorize"
	register := "https://auth.example.com/register"
	cfg := &oauth.Config{
		Issuer:                "https://issuer.example.com",
		AuthorizationEndpoint: &authz,
		TokenEndpoint:         "https://auth.example.com/token",
		RegistrationEndpoint:  &register,
		ScopesSupported:       []string{"read", "write"},
	}

	data, err := json.Marshal(cfg)
	require.NoError(t, err, "Marshal failed")

	var loaded oauth.Config
	require.NoError(t, json.Unmarshal(data, &loaded), "Unmarshal failed")

	assert.Equal(t, cfg.Issuer, loaded.Issuer, "Issuer mismatch")
	assert.Equal(t, cfg.AuthorizationEndpoint, loaded.AuthorizationEndpoint, "AuthorizationEndpoint mismatch")
	assert.Equal(t, cfg.TokenEndpoint, loaded.TokenEndpoint, "TokenEndpoint mismatch")
	assert.Equal(t, cfg.RegistrationEndpoint, loaded.RegistrationEndpoint, "RegistrationEndpoint mismatch")
	assert.Len(t, loaded.ScopesSupported, 2, "ScopesSupported length mismatch")
}

func TestUsingKeyring(t *testing.T) {
	tmpDir := t.TempDir()

	// With keyring disabled, UsingKeyring returns false
	store := newTestStore(t, tmpDir)
	assert.False(t, store.UsingKeyring(), "UsingKeyring() should be false when BASECAMP_NO_KEYRING is set")
}

func TestLaunchpadURL_InsecureRejected(t *testing.T) {
	m := &Manager{cfg: config.Default()}

	t.Setenv("BASECAMP_LAUNCHPAD_URL", "http://evil.example.com")
	_, err := m.launchpadURL()
	require.Error(t, err, "insecure non-localhost launchpad URL must be rejected")
	assert.Contains(t, err.Error(), "BASECAMP_LAUNCHPAD_URL")
}

func TestLaunchpadURL_LocalhostHTTPAllowed(t *testing.T) {
	m := &Manager{cfg: config.Default()}

	t.Setenv("BASECAMP_LAUNCHPAD_URL", "http://localhost:3000")
	url, err := m.launchpadURL()
	require.NoError(t, err, "localhost http should be allowed")
	assert.Equal(t, "http://localhost:3000", url)
}

func TestLaunchpadURL_DefaultWhenUnset(t *testing.T) {
	m := &Manager{cfg: config.Default()}

	t.Setenv("BASECAMP_LAUNCHPAD_URL", "")
	url, err := m.launchpadURL()
	require.NoError(t, err)
	assert.Equal(t, "https://launchpad.37signals.com", url)
}

func TestDiscoverOAuth_PropagatesInsecureLaunchpadError(t *testing.T) {
	// Server that fails OAuth discovery (404 on .well-known), forcing Launchpad fallback.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()

	cfg := config.Default()
	cfg.BaseURL = srv.URL // discovery will fail (404)

	m := &Manager{cfg: cfg, httpClient: srv.Client()}

	// Set insecure Launchpad URL — should cause hard error, not silent fallback.
	t.Setenv("BASECAMP_LAUNCHPAD_URL", "http://evil.example.com")

	noop := func(string) {}
	_, err := m.discoverOAuth(context.Background(), noop)
	require.Error(t, err, "insecure launchpad URL error must propagate through discoverOAuth")
	assert.Contains(t, err.Error(), "BASECAMP_LAUNCHPAD_URL")
}

func TestResolveOAuthCallback(t *testing.T) {
	tests := []struct {
		name       string
		opts       LoginOptions
		envURI     string
		wantURI    string
		wantAddr   string
		wantErrMsg string
	}{
		{
			name:     "default",
			opts:     LoginOptions{},
			wantURI:  "http://127.0.0.1:8976/callback",
			wantAddr: "127.0.0.1:8976",
		},
		{
			name:     "env var override",
			opts:     LoginOptions{},
			envURI:   "http://localhost:9999/callback",
			wantURI:  "http://localhost:9999/callback",
			wantAddr: "localhost:9999",
		},
		{
			name:     "LoginOptions.RedirectURI overrides env",
			opts:     LoginOptions{RedirectURI: "http://127.0.0.1:4000/callback"},
			envURI:   "http://localhost:9999/callback",
			wantURI:  "http://127.0.0.1:4000/callback",
			wantAddr: "127.0.0.1:4000",
		},
		{
			name:     "CallbackAddr without RedirectURI",
			opts:     LoginOptions{CallbackAddr: "127.0.0.1:5555"},
			wantURI:  "http://127.0.0.1:5555/callback",
			wantAddr: "127.0.0.1:5555",
		},
		{
			name:       "non-loopback host rejected",
			opts:       LoginOptions{RedirectURI: "http://evil.example.com:8976/callback"},
			wantErrMsg: "host must be loopback",
		},
		{
			name:       "https scheme rejected",
			opts:       LoginOptions{RedirectURI: "https://127.0.0.1:8976/callback"},
			wantErrMsg: "scheme must be http",
		},
		{
			name:       "missing port rejected",
			opts:       LoginOptions{RedirectURI: "http://localhost/callback"},
			wantErrMsg: "port is required",
		},
		{
			name:       "userinfo rejected",
			opts:       LoginOptions{RedirectURI: "http://user:pass@127.0.0.1:8976/callback"},
			wantErrMsg: "userinfo not allowed",
		},
		{
			name:       "fragment rejected",
			opts:       LoginOptions{RedirectURI: "http://127.0.0.1:8976/callback#frag"},
			wantErrMsg: "fragment not allowed",
		},
		{
			name:       "query string rejected",
			opts:       LoginOptions{RedirectURI: "http://127.0.0.1:8976/callback?foo=bar"},
			wantErrMsg: "query string not allowed",
		},
		{
			name:     "localhost subdomain accepted",
			opts:     LoginOptions{RedirectURI: "http://app.localhost:3000/callback"},
			wantURI:  "http://app.localhost:3000/callback",
			wantAddr: "app.localhost:3000",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("BASECAMP_OAUTH_REDIRECT_URI", tt.envURI)

			uri, addr, err := resolveOAuthCallback(&tt.opts)
			if tt.wantErrMsg != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErrMsg)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantURI, uri)
			assert.Equal(t, tt.wantAddr, addr)
		})
	}
}

func TestResolveClientCredentials(t *testing.T) {
	noop := func(string) {}

	tests := []struct {
		name       string
		envVars    map[string]string
		wantID     string
		wantSecret string
		wantNil    bool
		wantErrMsg string
	}{
		{
			name:    "no env vars returns nil",
			wantNil: true,
		},
		{
			name:       "both env vars",
			envVars:    map[string]string{"BASECAMP_OAUTH_CLIENT_ID": "my-id", "BASECAMP_OAUTH_CLIENT_SECRET": "my-secret"},
			wantID:     "my-id",
			wantSecret: "my-secret",
		},
		{
			name:       "ID only, no secret",
			envVars:    map[string]string{"BASECAMP_OAUTH_CLIENT_ID": "my-id"},
			wantErrMsg: "BASECAMP_OAUTH_CLIENT_SECRET is required",
		},
		{
			name:       "secret only, no ID",
			envVars:    map[string]string{"BASECAMP_OAUTH_CLIENT_SECRET": "my-secret"},
			wantErrMsg: "BASECAMP_OAUTH_CLIENT_ID is required",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("BASECAMP_OAUTH_CLIENT_ID", "")
			t.Setenv("BASECAMP_OAUTH_CLIENT_SECRET", "")
			for k, v := range tt.envVars {
				t.Setenv(k, v)
			}

			creds, err := resolveClientCredentials(noop)
			if tt.wantErrMsg != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErrMsg)
				assert.Equal(t, ClientEnvHint, output.AsError(err).Hint, "logging in reads the same pair, so it is no remedy")
				return
			}
			require.NoError(t, err)
			if tt.wantNil {
				assert.Nil(t, creds)
				return
			}
			require.NotNil(t, creds)
			assert.Equal(t, tt.wantID, creds.ClientID)
			assert.Equal(t, tt.wantSecret, creds.ClientSecret)
		})
	}
}

// TestRequireSecureOAuthEndpoint_DoesNotEchoSecrets: the refusal names the
// endpoint so the reader can find it in the store, but its userinfo is
// masked whole — a secret can sit in the username as well as the password —
// and an endpoint that does not parse is not echoed at all, since the
// message reaches status output and transcripts.
func TestRequireSecureOAuthEndpoint_DoesNotEchoSecrets(t *testing.T) {
	err := requireSecureOAuthEndpoint("token endpoint", "https://client:s3cret@evil.example/token")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `invalid token endpoint "https://xxxxx@evil.example/token": must be`)
	assert.NotContains(t, err.Error(), "s3cret")
	assert.NotContains(t, err.Error(), "client")

	err = requireSecureOAuthEndpoint("token endpoint", "https://s3cret@evil.example/token")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `invalid token endpoint "https://xxxxx@evil.example/token": must be`)
	assert.NotContains(t, err.Error(), "s3cret")

	err = requireSecureOAuthEndpoint("token endpoint", "https://client:s3cret@evil.example:port/token")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid token endpoint: invalid port")
	assert.NotContains(t, err.Error(), "s3cret")
	assert.NotContains(t, err.Error(), "evil.example")
}

func TestBuildAuthURL_UsesResolvedRedirectURI(t *testing.T) {
	m := &Manager{cfg: config.Default(), httpClient: http.DefaultClient}
	opts := &LoginOptions{RedirectURI: "http://localhost:9999/my-callback"}

	authURL, err := m.buildAuthURL("https://auth.example.com/authorize", "state123", "client-id", opts)
	require.NoError(t, err)
	assert.Contains(t, authURL, "redirect_uri=http%3A%2F%2Flocalhost%3A9999%2Fmy-callback")
}

// TestBuildAuthURL_RejectsUnsafeScheme guards against a hostile discovery
// document handing the OS browser launcher a non-https authorization endpoint
// (e.g. file://). https and http-on-loopback are accepted; everything else
// must error before reaching OpenBrowser.
func TestBuildAuthURL_RejectsUnsafeScheme(t *testing.T) {
	m := &Manager{cfg: config.Default(), httpClient: http.DefaultClient}
	opts := &LoginOptions{RedirectURI: "http://localhost:9999/callback"}

	accepted := []string{
		"https://auth.example.com/authorize",
		"http://localhost:3000/authorize",
		"http://127.0.0.1:3000/authorize",
	}
	for _, endpoint := range accepted {
		t.Run("accepts "+endpoint, func(t *testing.T) {
			_, err := m.buildAuthURL(endpoint, "state", "cid", opts)
			require.NoError(t, err)
		})
	}

	rejected := []string{
		"file:///etc/passwd",
		"http://evil.example.com/authorize",
		"javascript:alert(1)",
		"-flag",
		"https:foo",          // opaque form: right scheme, no host
		"https://",           // absolute form with empty host
		"https://:3000/auth", // non-empty Host (":3000") but empty hostname
		"http://:8080/auth",  // port-only authority is not loopback
		"https://evil.example@auth.example.com/authorize", // userinfo enables phishing display and Basic-auth synthesis
	}
	for _, endpoint := range rejected {
		t.Run("rejects "+endpoint, func(t *testing.T) {
			_, err := m.buildAuthURL(endpoint, "state", "cid", opts)
			require.Error(t, err)
		})
	}
}

// TestBuildAuthURL_RejectsMalformedEndpoint guards the url.Parse failure path:
// a discovery-controlled AuthorizationEndpoint that url.Parse itself rejects
// must surface as an auth-class error (with its exit code and re-auth hint),
// matching the token/registration endpoint parse-error wraps — not leak the
// raw parse error.
func TestBuildAuthURL_RejectsMalformedEndpoint(t *testing.T) {
	m := &Manager{cfg: config.Default(), httpClient: http.DefaultClient}
	opts := &LoginOptions{RedirectURI: "http://localhost:9999/callback"}

	malformed := []string{
		"://bad",       // missing protocol scheme
		"https://\x7f", // control character url.Parse rejects
	}
	for _, endpoint := range malformed {
		t.Run("rejects "+endpoint, func(t *testing.T) {
			_, err := m.buildAuthURL(endpoint, "state", "cid", opts)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid authorization endpoint")

			var outErr *output.Error
			require.ErrorAs(t, err, &outErr)
			assert.Equal(t, output.CodeAuth, outErr.Code)
		})
	}
}

func TestExchangeCode_UsesResolvedRedirectURI(t *testing.T) {
	// Capture the request body sent to the token endpoint
	var receivedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		receivedBody = string(body)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"tok","token_type":"bearer"}`)
	}))
	defer srv.Close()

	m := &Manager{cfg: config.Default(), httpClient: srv.Client()}
	oauthCfg := &oauth.Config{TokenEndpoint: srv.URL + "/token"}
	clientCreds := &ClientCredentials{ClientID: "cid", ClientSecret: "csecret"}
	opts := &LoginOptions{RedirectURI: "http://localhost:7777/cb"}

	_, err := m.exchangeCode(context.Background(), oauthCfg, "code123", clientCreds, opts)
	require.NoError(t, err)
	// Body is URL-encoded form data
	assert.Contains(t, receivedBody, "redirect_uri=http%3A%2F%2Flocalhost%3A7777%2Fcb")
}

// recordingTransport fails every request and records that one was attempted,
// proving an endpoint rejection happened before any network POST.
type recordingTransport struct{ attempted atomic.Bool }

func (t *recordingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	t.attempted.Store(true)
	return nil, fmt.Errorf("unexpected network request")
}

// unsafeTokenEndpoints are forms the SDK's scheme-only RequireSecureEndpoint
// would let through (or that only fail later in the transport), which the CLI
// must reject up front: userinfo smuggling, opaque no-host forms, and plain
// http off loopback.
var unsafeTokenEndpoints = []string{
	"https://legit@evil.com/token", // userinfo enables phishing display and Basic-auth synthesis
	"https:foo",                    // opaque form: right scheme, no host
	"http://evil.com/token",        // http off loopback
}

func TestIsSecureEndpointURL_LoopbackHostIsCaseInsensitive(t *testing.T) {
	// DNS hostnames are case-insensitive: a mixed-case loopback must pass the
	// http-on-loopback carve-out exactly as its lowercase form does — the
	// same normalization resourceOrigin applies.
	for _, raw := range []string{"http://LocalHost:3001/token", "http://LOCALHOST:3001/token", "http://localhost:3001/token"} {
		u, err := url.Parse(raw)
		require.NoError(t, err)
		assert.True(t, isSecureEndpointURL(u), raw)
	}
	u, err := url.Parse("http://Evil.com/token")
	require.NoError(t, err)
	assert.False(t, isSecureEndpointURL(u), "case normalization must not admit non-loopback http")
}

func TestExchangeCode_RejectsUnsafeTokenEndpoint(t *testing.T) {
	clientCreds := &ClientCredentials{ClientID: "cid", ClientSecret: "csecret"}
	opts := &LoginOptions{RedirectURI: "http://localhost:7777/cb"}

	for _, endpoint := range unsafeTokenEndpoints {
		t.Run("rejects "+endpoint, func(t *testing.T) {
			transport := &recordingTransport{}
			m := &Manager{cfg: config.Default(), httpClient: &http.Client{Transport: transport}}
			oauthCfg := &oauth.Config{TokenEndpoint: endpoint}
			_, err := m.exchangeCode(context.Background(), oauthCfg, "code123", clientCreds, opts)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid token endpoint")
			assert.False(t, transport.attempted.Load(), "must reject before any network POST")
		})
	}
}

func TestRefreshLocked_RejectsUnsafeTokenEndpoint(t *testing.T) {
	t.Setenv("BASECAMP_OAUTH_CLIENT_ID", "")
	t.Setenv("BASECAMP_OAUTH_CLIENT_SECRET", "")

	for _, endpoint := range unsafeTokenEndpoints {
		t.Run("rejects "+endpoint, func(t *testing.T) {
			transport := &recordingTransport{}
			m := &Manager{
				cfg:        config.Default(),
				httpClient: &http.Client{Transport: transport},
				store:      newTestStore(t, t.TempDir()),
			}
			creds := &Credentials{
				AccessToken:   "old-token",
				RefreshToken:  "old-refresh",
				OAuthType:     "launchpad",
				TokenEndpoint: endpoint,
			}
			err := m.refreshLocked(context.Background(), "test", creds)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid token endpoint")
			assert.False(t, transport.attempted.Load(), "must reject before any network POST")
		})
	}
}

func TestParseCallbackURL(t *testing.T) {
	const state = "test-state-123"

	tests := []struct {
		name    string
		input   string
		wantErr string
		want    string
	}{
		{
			name:  "valid URL",
			input: "http://127.0.0.1:8976/callback?code=abc123&state=test-state-123",
			want:  "abc123",
		},
		{
			name:  "quoted URL",
			input: `"http://127.0.0.1:8976/callback?code=abc123&state=test-state-123"`,
			want:  "abc123",
		},
		{
			name:  "single-quoted URL",
			input: "'http://127.0.0.1:8976/callback?code=abc123&state=test-state-123'",
			want:  "abc123",
		},
		{
			name:  "backticked URL",
			input: "`http://127.0.0.1:8976/callback?code=abc123&state=test-state-123`",
			want:  "abc123",
		},
		{
			name:  "URL with whitespace",
			input: "  http://127.0.0.1:8976/callback?code=abc123&state=test-state-123  \n",
			want:  "abc123",
		},
		{
			name:    "missing code",
			input:   "http://127.0.0.1:8976/callback?state=test-state-123",
			wantErr: "no authorization code",
		},
		{
			name:    "state mismatch",
			input:   "http://127.0.0.1:8976/callback?code=abc123&state=wrong-state",
			wantErr: "state mismatch",
		},
		{
			name:    "empty input",
			input:   "",
			wantErr: "empty callback URL",
		},
		{
			name:    "OAuth error param",
			input:   "http://127.0.0.1:8976/callback?error=access_denied&error_description=User+denied",
			wantErr: "OAuth error: access_denied",
		},
		{
			name:    "OAuth error without description",
			input:   "http://127.0.0.1:8976/callback?error=server_error",
			wantErr: "OAuth error: server_error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, err := parseCallbackURL(tt.input, state)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, code)
		})
	}
}

func TestReadCallbackInput_Timeout(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err := readCallbackInput(ctx, r, "state")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "timed out")
}

func TestReadCallbackInput_Cancel(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Cancel immediately

	_, err := readCallbackInput(ctx, r, "state")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "canceled")
}

func TestLoginRemoteAndLocalMutuallyExclusive(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := &config.Config{BaseURL: "https://3.basecampapi.com"}
	m := NewManager(cfg, http.DefaultClient)
	m.store = newTestStore(t, tmpDir)

	_, err := m.Login(context.Background(), LoginOptions{
		Remote: true,
		Local:  true,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mutually exclusive")
}

// TestLoginDefaultsNeverOpenABrowserUnderNonInteractiveEnv: whatever flow a
// caller reaches under the variable, no browser is launched for it — the
// device flow prints its code instead, which is the shape the variable's
// callers can relay.
func TestLoginDefaultsNeverOpenABrowserUnderNonInteractiveEnv(t *testing.T) {
	t.Setenv("BASECAMP_NONINTERACTIVE", "1")
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SSH_CLIENT", "")
	t.Setenv("SSH_TTY", "")
	t.Setenv("CI", "")
	t.Setenv("DISPLAY", ":0")
	opts := LoginOptions{Local: true}
	opts.defaults()
	assert.True(t, opts.NoBrowser)
	assert.Nil(t, opts.BrowserLauncher)
}

// TestLoginLaunchpadRefusesNonInteractiveEnv: both Launchpad shapes wait on a
// person — a browser at the loopback callback, or a pasted redirect URL —
// and every login entry point reaches them through loginLaunchpad. Under
// BASECAMP_NONINTERACTIVE they become an actionable error before a browser
// is launched, a listener opened, or a byte of stdin read.
func TestLoginLaunchpadRefusesNonInteractiveEnv(t *testing.T) {
	for name, opts := range map[string]LoginOptions{
		"local":  {Local: true},
		"remote": {Remote: true},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.NotFound(w, r)
			}))
			defer srv.Close()

			tmpDir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", tmpDir)
			t.Setenv("BASECAMP_LAUNCHPAD_URL", srv.URL)
			t.Setenv("BASECAMP_NONINTERACTIVE", "1")

			cfg := &config.Config{BaseURL: srv.URL}
			m := NewManager(cfg, srv.Client())
			m.store = newTestStore(t, tmpDir)

			sl := newSyncLogger()
			pr, pw := io.Pipe()
			defer pr.Close()
			defer pw.Close()
			opts.Logger = sl.log
			opts.InputReader = pr
			opts.BrowserLauncher = func(string) error {
				t.Error("browser launched under BASECAMP_NONINTERACTIVE")
				return nil
			}

			errCh := make(chan error, 1)
			go func() {
				_, err := m.Login(context.Background(), opts)
				errCh <- err
			}()

			select {
			case err := <-errCh:
				require.Error(t, err)
				assert.Contains(t, err.Error(), "BASECAMP_NONINTERACTIVE")
				assert.Contains(t, err.Error(), "--with-token")
			case <-time.After(5 * time.Second):
				t.Fatal("Launchpad login waited on a person under BASECAMP_NONINTERACTIVE")
			}
			for _, line := range sl.snapshot() {
				assert.NotContains(t, line, "Paste the callback URL")
				assert.NotContains(t, line, "Opening browser")
			}
		})
	}
}

func TestLoginRemoteMode(t *testing.T) {
	// No protected-resource metadata (404) => Launchpad fallback, pointed
	// at this server via BASECAMP_LAUNCHPAD_URL.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/authorization/token":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"access_token":"remote-tok","token_type":"bearer","refresh_token":"remote-refresh"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("BASECAMP_LAUNCHPAD_URL", srv.URL)

	cfg := &config.Config{BaseURL: srv.URL}
	m := NewManager(cfg, srv.Client())
	m.store = newTestStore(t, tmpDir)

	sl := newSyncLogger()

	pr, pw := io.Pipe()
	defer pr.Close()

	errCh := make(chan error, 1)
	go func() {
		_, err := m.Login(context.Background(), LoginOptions{
			Remote:      true,
			Logger:      sl.log,
			InputReader: pr,
		})
		errCh <- err
	}()

	// Wait for the auth URL to be logged (deterministic, no sleep)
	var authURL string
	select {
	case authURL = <-sl.authReady:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for auth URL to be logged")
	}

	u, err := url.Parse(authURL)
	require.NoError(t, err)
	state := u.Query().Get("state")
	require.NotEmpty(t, state, "auth URL should contain state parameter")

	// Write callback URL to the pipe
	callbackURL := fmt.Sprintf("http://127.0.0.1:8976/callback?code=test-code&state=%s\n", state)
	_, err = pw.Write([]byte(callbackURL))
	require.NoError(t, err)
	pw.Close()

	select {
	case err := <-errCh:
		require.NoError(t, err, "Login should succeed in remote mode")
	case <-time.After(5 * time.Second):
		t.Fatal("Login timed out")
	}

	// Verify instructions reference the redirectURI (safe snapshot after Login returns)
	var foundRedirectHint bool
	for _, log := range sl.snapshot() {
		if strings.Contains(log, "127.0.0.1:8976") && strings.Contains(log, "?code=") {
			foundRedirectHint = true
			break
		}
	}
	assert.True(t, foundRedirectHint, "instructions should reference redirect URI")

	// Verify credentials were stored
	creds, err := m.store.Load(srv.URL)
	require.NoError(t, err)
	assert.Equal(t, "remote-tok", creds.AccessToken)
}

func TestLoginRemoteMode_PromptWording(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/authorization/token":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"access_token":"tok","token_type":"bearer","refresh_token":"ref"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("BASECAMP_LAUNCHPAD_URL", srv.URL)

	cfg := &config.Config{BaseURL: srv.URL}
	m := NewManager(cfg, srv.Client())
	m.store = newTestStore(t, tmpDir)

	sl := newSyncLogger()
	pr, pw := io.Pipe()
	defer pr.Close()

	errCh := make(chan error, 1)
	go func() {
		_, err := m.Login(context.Background(), LoginOptions{
			Remote:      true,
			Logger:      sl.log,
			InputReader: pr,
		})
		errCh <- err
	}()

	var authURL string
	select {
	case authURL = <-sl.authReady:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for auth URL")
	}

	u, err := url.Parse(authURL)
	require.NoError(t, err)
	state := u.Query().Get("state")
	require.NotEmpty(t, state)

	callbackURL := fmt.Sprintf("http://127.0.0.1:8976/callback?code=c&state=%s\n", state)
	_, _ = pw.Write([]byte(callbackURL))
	pw.Close()

	select {
	case err := <-errCh:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Login timed out")
	}

	logs := sl.snapshot()
	joined := strings.Join(logs, "\n")

	assert.Contains(t, joined, "Remote Authentication", "should show heading")
	assert.Contains(t, joined, "1. Open this URL", "should show step 1")
	assert.Contains(t, joined, "4. Copy the full URL", "should show step 4")
	assert.Contains(t, joined, "Paste the callback URL", "should show updated prompt")
}

func TestLoginRemoteMode_StateMismatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("BASECAMP_LAUNCHPAD_URL", srv.URL)

	cfg := &config.Config{BaseURL: srv.URL}
	m := NewManager(cfg, srv.Client())
	m.store = newTestStore(t, tmpDir)

	sl := newSyncLogger()
	pr, pw := io.Pipe()
	defer pr.Close()

	errCh := make(chan error, 1)
	go func() {
		_, err := m.Login(context.Background(), LoginOptions{
			Remote:      true,
			Logger:      sl.log,
			InputReader: pr,
		})
		errCh <- err
	}()

	// Wait until Login has logged the auth URL (meaning it's now reading from pr)
	select {
	case <-sl.authReady:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for auth URL")
	}

	// Write callback with wrong state
	_, _ = pw.Write([]byte("http://127.0.0.1:8976/callback?code=test-code&state=wrong-state\n"))
	pw.Close()

	select {
	case err := <-errCh:
		require.Error(t, err)
		assert.Contains(t, err.Error(), "state mismatch")
	case <-time.After(5 * time.Second):
		t.Fatal("Login timed out")
	}
}

func TestLoginRemoteMode_EmptyInput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("BASECAMP_LAUNCHPAD_URL", srv.URL)

	cfg := &config.Config{BaseURL: srv.URL}
	m := NewManager(cfg, srv.Client())
	m.store = newTestStore(t, tmpDir)

	sl := newSyncLogger()
	pr, pw := io.Pipe()
	defer pr.Close()

	errCh := make(chan error, 1)
	go func() {
		_, err := m.Login(context.Background(), LoginOptions{
			Remote:      true,
			Logger:      sl.log,
			InputReader: pr,
		})
		errCh <- err
	}()

	select {
	case <-sl.authReady:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for auth URL")
	}

	// Close pipe immediately → EOF / no input
	pw.Close()

	select {
	case err := <-errCh:
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no input received")
	case <-time.After(5 * time.Second):
		t.Fatal("Login timed out")
	}
}

func TestLoginRemoteMode_CustomRedirectURI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/authorization/token":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"access_token":"tok","token_type":"bearer"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("BASECAMP_LAUNCHPAD_URL", srv.URL)

	cfg := &config.Config{BaseURL: srv.URL}
	m := NewManager(cfg, srv.Client())
	m.store = newTestStore(t, tmpDir)

	sl := newSyncLogger()
	pr, pw := io.Pipe()
	defer pr.Close()

	errCh := make(chan error, 1)
	go func() {
		_, err := m.Login(context.Background(), LoginOptions{
			Remote:      true,
			RedirectURI: "http://localhost:9999/my-cb",
			Logger:      sl.log,
			InputReader: pr,
		})
		errCh <- err
	}()

	// Wait for auth URL deterministically
	var authURL string
	select {
	case authURL = <-sl.authReady:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for auth URL")
	}

	u, err := url.Parse(authURL)
	require.NoError(t, err)
	state := u.Query().Get("state")
	require.NotEmpty(t, state)

	// Write callback with custom redirect URI
	callbackURL := fmt.Sprintf("http://localhost:9999/my-cb?code=c&state=%s\n", state)
	_, _ = pw.Write([]byte(callbackURL))
	pw.Close()

	select {
	case err := <-errCh:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Login timed out")
	}

	// Verify instructions reference the custom redirect URI (safe snapshot after Login returns)
	var foundCustomURI bool
	for _, log := range sl.snapshot() {
		if strings.Contains(log, "localhost:9999/my-cb?code=") {
			foundCustomURI = true
			break
		}
	}
	assert.True(t, foundCustomURI, "instructions should show custom redirect URI")
}

func TestDefaults_AutoDetectsSSH(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "10.0.0.1 12345 10.0.0.2 22")

	opts := &LoginOptions{}
	opts.defaults()
	assert.True(t, opts.Remote, "should auto-detect SSH and set Remote")
	assert.True(t, opts.NoBrowser, "Remote should imply NoBrowser")
}

func TestDefaults_LocalOverridesSSHDetection(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "10.0.0.1 12345 10.0.0.2 22")

	opts := &LoginOptions{Local: true}
	opts.defaults()
	assert.False(t, opts.Remote, "Local should prevent SSH auto-detection")
}

func TestCredentialWrite_OverwriteExisting(t *testing.T) {
	tmpDir := t.TempDir()
	store := newTestStore(t, tmpDir)
	origin := "https://test.example.com"

	// Write initial credentials
	creds1 := &Credentials{
		AccessToken:  "token-1",
		RefreshToken: "refresh-1",
		ExpiresAt:    time.Now().Unix() + 3600,
		OAuthType:    "launchpad",
	}
	require.NoError(t, store.Save(origin, creds1))

	// Overwrite with new credentials
	creds2 := &Credentials{
		AccessToken:  "token-2",
		RefreshToken: "refresh-2",
		ExpiresAt:    time.Now().Unix() + 7200,
		OAuthType:    "bc3",
	}
	require.NoError(t, store.Save(origin, creds2), "overwrite of existing credential must succeed")

	// Verify the new value persists
	loaded, err := store.Load(origin)
	require.NoError(t, err)
	assert.Equal(t, "token-2", loaded.AccessToken)
	assert.Equal(t, "bc3", loaded.OAuthType)
}

func TestLoginLaunchpadClearsScope(t *testing.T) {
	// Server that fails OAuth discovery (404 on .well-known), forcing Launchpad fallback.
	var tokenCalled atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			http.NotFound(w, r) // force Launchpad fallback
		case "/authorization/token":
			tokenCalled.Store(true)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"access_token":"lp-tok","token_type":"bearer","refresh_token":"lp-ref"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	// Point Launchpad URL at our test server
	t.Setenv("BASECAMP_LAUNCHPAD_URL", srv.URL)

	cfg := &config.Config{BaseURL: srv.URL}
	m := NewManager(cfg, srv.Client())
	m.store = newTestStore(t, tmpDir)

	// Custom logger that detects Launchpad auth URL (/authorization/new)
	authReady := make(chan string, 1)
	var logMu sync.Mutex
	signaled := false
	logger := func(msg string) {
		logMu.Lock()
		defer logMu.Unlock()
		if !signaled {
			trimmed := strings.TrimSpace(msg)
			if strings.HasPrefix(trimmed, "http") && strings.Contains(trimmed, "/authorization/new") {
				signaled = true
				authReady <- trimmed
			}
		}
	}

	pr, pw := io.Pipe()
	defer pr.Close()

	type loginOut struct {
		result *LoginResult
		err    error
	}
	ch := make(chan loginOut, 1)
	go func() {
		result, err := m.Login(context.Background(), LoginOptions{
			Scope:       "read", // explicit scope should be cleared for Launchpad
			Remote:      true,
			Logger:      logger,
			InputReader: pr,
		})
		ch <- loginOut{result, err}
	}()

	// Wait for auth URL
	var authURL string
	select {
	case authURL = <-authReady:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for auth URL")
	}

	u, err := url.Parse(authURL)
	require.NoError(t, err)
	state := u.Query().Get("state")

	// Write callback
	callbackURL := fmt.Sprintf("http://127.0.0.1:8976/callback?code=test-code&state=%s\n", state)
	_, _ = pw.Write([]byte(callbackURL))
	pw.Close()

	out := <-ch
	require.NoError(t, out.err)
	require.True(t, tokenCalled.Load(), "token endpoint should have been called")

	// Result scope should be empty for Launchpad
	assert.Equal(t, "", out.result.Scope, "Launchpad login should clear scope")
	assert.Equal(t, "launchpad", out.result.OAuthType)

	// Stored credentials should have empty scope
	creds, err := m.store.Load(srv.URL)
	require.NoError(t, err)
	assert.Equal(t, "", creds.Scope, "stored scope should be empty for Launchpad")
}

func TestRefreshLocked_LaunchpadSendsClientID(t *testing.T) {
	t.Setenv("BASECAMP_OAUTH_CLIENT_ID", "")
	t.Setenv("BASECAMP_OAUTH_CLIENT_SECRET", "")

	var mu sync.Mutex
	var capturedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		capturedBody = string(body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"new-token","refresh_token":"new-refresh"}`)
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	cfg := config.Default()
	cfg.BaseURL = srv.URL

	m := &Manager{
		cfg:        cfg,
		httpClient: srv.Client(),
		store:      newTestStore(t, tmpDir),
	}

	creds := &Credentials{
		AccessToken:   "old-token",
		RefreshToken:  "old-refresh",
		OAuthType:     "launchpad",
		TokenEndpoint: srv.URL + "/authorization/token",
		ExpiresAt:     time.Now().Add(-1 * time.Hour).Unix(),
	}
	require.NoError(t, m.store.Save(srv.URL, creds))

	err := m.refreshLocked(context.Background(), srv.URL, creds)
	require.NoError(t, err)

	mu.Lock()
	body := capturedBody
	mu.Unlock()
	assert.Contains(t, body, "client_id="+launchpadClientID)
	assert.Contains(t, body, "client_secret="+launchpadClientSecret)
}

// guardedClient mirrors the CheckRedirect guard the Manager installs on its
// per-provenance lane clients (checkAuthClientRedirect in client.go):
// non-GET/HEAD redirects are refused so the client never replays a
// credential-bearing POST body to a redirect target. Injected here so these
// tests exercise the guard against live httptest redirects without the lane
// policy refusing the loopback servers.
func guardedClient() *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) > 0 && via[0].Method != http.MethodGet && via[0].Method != http.MethodHead {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
}

// TestRefreshLocked_GuardBlocksCredentialPOSTRedirect proves the guarded client
// refuses to follow a 307/308 redirect on the token-refresh POST. The token
// endpoint sets GetBody (the body is a *strings.Reader), so without the guard
// Go would replay the refresh_token to the redirect target — which is only
// origin-validated on the initial endpoint, not on redirect hops. The guard
// must turn the redirect into the last response so refreshLocked errors out and
// the second handler never sees the credential body.
func TestRefreshLocked_GuardBlocksCredentialPOSTRedirect(t *testing.T) {
	t.Setenv("BASECAMP_OAUTH_CLIENT_ID", "")
	t.Setenv("BASECAMP_OAUTH_CLIENT_SECRET", "")

	for name, status := range map[string]int{
		"307 temporary": http.StatusTemporaryRedirect,
		"308 permanent": http.StatusPermanentRedirect,
	} {
		t.Run(name, func(t *testing.T) {
			var replayed atomic.Bool
			mux := http.NewServeMux()
			mux.HandleFunc("/authorization/token", func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "/stolen", status)
			})
			mux.HandleFunc("/stolen", func(w http.ResponseWriter, r *http.Request) {
				// If the guard ever fails, the credential POST lands here.
				replayed.Store(true)
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"access_token":"leaked","refresh_token":"leaked"}`)
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()

			tmpDir := t.TempDir()
			cfg := config.Default()
			cfg.BaseURL = srv.URL

			m := &Manager{
				cfg:        cfg,
				httpClient: guardedClient(),
				store:      newTestStore(t, tmpDir),
			}

			creds := &Credentials{
				AccessToken:   "old-token",
				RefreshToken:  "secret-refresh",
				OAuthType:     "launchpad",
				TokenEndpoint: srv.URL + "/authorization/token",
				ExpiresAt:     time.Now().Add(-1 * time.Hour).Unix(),
			}
			require.NoError(t, m.store.Save(srv.URL, creds))

			err := m.refreshLocked(context.Background(), srv.URL, creds)
			require.Error(t, err, "refresh must fail rather than follow the credential POST redirect")
			assert.False(t, replayed.Load(),
				"guard must block the redirect: the refresh_token POST must not reach the redirect target")
		})
	}
}

func TestRefreshLocked_ClearsExpiresAtWhenServerOmits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// No expires_in in response
		fmt.Fprint(w, `{"access_token":"new-token","refresh_token":"new-refresh"}`)
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	cfg := config.Default()
	cfg.BaseURL = srv.URL

	m := &Manager{
		cfg:        cfg,
		httpClient: srv.Client(),
		store:      newTestStore(t, tmpDir),
	}

	creds := &Credentials{
		AccessToken:   "old-token",
		RefreshToken:  "old-refresh",
		OAuthType:     "launchpad",
		TokenEndpoint: srv.URL + "/authorization/token",
		ExpiresAt:     time.Now().Add(-1 * time.Hour).Unix(),
	}
	require.NoError(t, m.store.Save(srv.URL, creds))

	err := m.refreshLocked(context.Background(), srv.URL, creds)
	require.NoError(t, err)

	// Reload and verify ExpiresAt is 0 (non-expiring)
	reloaded, err := m.store.Load(srv.URL)
	require.NoError(t, err)
	assert.Equal(t, int64(0), reloaded.ExpiresAt,
		"ExpiresAt should be 0 when server omits expires_in")
}

func TestRefreshLocked_EmptyOAuthTypeDefaultsToLaunchpad(t *testing.T) {
	t.Setenv("BASECAMP_OAUTH_CLIENT_ID", "")
	t.Setenv("BASECAMP_OAUTH_CLIENT_SECRET", "")

	var mu sync.Mutex
	var capturedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		capturedBody = string(body)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"new-token","refresh_token":"new-refresh"}`)
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	cfg := config.Default()
	cfg.BaseURL = srv.URL

	m := &Manager{
		cfg:        cfg,
		httpClient: srv.Client(),
		store:      newTestStore(t, tmpDir),
	}

	creds := &Credentials{
		AccessToken:   "old-token",
		RefreshToken:  "old-refresh",
		OAuthType:     "", // Old credentials with no OAuthType
		TokenEndpoint: srv.URL + "/authorization/token",
		ExpiresAt:     time.Now().Add(-1 * time.Hour).Unix(),
	}
	require.NoError(t, m.store.Save(srv.URL, creds))

	err := m.refreshLocked(context.Background(), srv.URL, creds)
	require.NoError(t, err)

	mu.Lock()
	body := capturedBody
	mu.Unlock()
	// Should have used launchpad legacy format (type=refresh, not grant_type=refresh_token)
	assert.Contains(t, body, "type=refresh")
	assert.Contains(t, body, "client_id="+launchpadClientID)
}

func TestLoginRejectsInvalidScope(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := &config.Config{BaseURL: "https://3.basecampapi.com"}
	m := NewManager(cfg, http.DefaultClient)
	m.store = newTestStore(t, tmpDir)

	_, err := m.Login(context.Background(), LoginOptions{
		Scope: "admin",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Invalid scope")
}

// --- AuthorizationEndpoint tests ---

func TestAuthorizationEndpoint_StoredBC3(t *testing.T) {
	t.Setenv("BASECAMP_TOKEN", "")

	tmpDir := t.TempDir()
	cfg := &config.Config{BaseURL: "https://3.basecampapi.com"}
	m := NewManager(cfg, nil)
	m.store = newTestStore(t, tmpDir)

	// Store bc3-type credentials
	origin := config.NormalizeBaseURL(cfg.BaseURL)
	require.NoError(t, m.store.Save(origin, &Credentials{
		AccessToken: "tok",
		OAuthType:   "bc3",
	}))

	ep, err := m.AuthorizationEndpoint(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "https://3.basecampapi.com/authorization.json", ep)
}

func TestAuthorizationEndpoint_PathfulBaseURLUsesOrigin(t *testing.T) {
	// resourceOrigin supports pathful BaseURLs; the authorization-info URL
	// must come from the ORIGIN, never host/path/authorization.json.
	t.Setenv("BASECAMP_TOKEN", "")

	tmpDir := t.TempDir()
	cfg := &config.Config{BaseURL: "https://3.basecampapi.com/api/v1"}
	m := NewManager(cfg, nil)
	m.store = newTestStore(t, tmpDir)

	origin := config.NormalizeBaseURL(cfg.BaseURL)
	require.NoError(t, m.store.Save(origin, &Credentials{
		AccessToken: "tok",
		OAuthType:   "bc3",
	}))

	ep, err := m.AuthorizationEndpoint(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "https://3.basecampapi.com/authorization.json", ep)
}

func TestAuthorizationEndpoint_StoredLaunchpad(t *testing.T) {
	t.Setenv("BASECAMP_TOKEN", "")

	tmpDir := t.TempDir()
	cfg := &config.Config{BaseURL: "https://3.basecampapi.com"}
	m := NewManager(cfg, nil)
	m.store = newTestStore(t, tmpDir)

	origin := config.NormalizeBaseURL(cfg.BaseURL)
	require.NoError(t, m.store.Save(origin, &Credentials{
		AccessToken: "tok",
		OAuthType:   "launchpad",
	}))

	ep, err := m.AuthorizationEndpoint(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "https://launchpad.37signals.com/authorization.json", ep)
}

func TestAuthorizationEndpoint_StoredLaunchpadOverrideURL(t *testing.T) {
	t.Setenv("BASECAMP_TOKEN", "")
	t.Setenv("BASECAMP_LAUNCHPAD_URL", "https://custom-lp.example.com")

	tmpDir := t.TempDir()
	cfg := &config.Config{BaseURL: "https://3.basecampapi.com"}
	m := NewManager(cfg, nil)
	m.store = newTestStore(t, tmpDir)

	origin := config.NormalizeBaseURL(cfg.BaseURL)
	require.NoError(t, m.store.Save(origin, &Credentials{
		AccessToken: "tok",
		OAuthType:   "launchpad",
	}))

	ep, err := m.AuthorizationEndpoint(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "https://custom-lp.example.com/authorization.json", ep)
}

func TestAuthorizationEndpoint_TokenWithBC3Prefix(t *testing.T) {
	t.Setenv("BASECAMP_TOKEN", "bc_at_abc123")

	// Isolate from real credential store
	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)

	cfg := &config.Config{BaseURL: "https://3.basecampapi.com"}
	m := NewManager(cfg, nil)
	m.store = newTestStore(t, tmpDir)

	ep, err := m.AuthorizationEndpoint(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "https://3.basecampapi.com/authorization.json", ep)
}

func TestAuthorizationEndpoint_TokenWithoutBC3Prefix(t *testing.T) {
	t.Setenv("BASECAMP_TOKEN", "some-launchpad-token")

	// Isolate from real credential store
	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)

	cfg := &config.Config{BaseURL: "https://3.basecampapi.com"}
	m := NewManager(cfg, nil)
	m.store = newTestStore(t, tmpDir)

	ep, err := m.AuthorizationEndpoint(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "https://launchpad.37signals.com/authorization.json", ep)
}

func TestAuthorizationEndpoint_UnknownStoredType(t *testing.T) {
	t.Setenv("BASECAMP_TOKEN", "")

	tmpDir := t.TempDir()
	cfg := &config.Config{BaseURL: "https://3.basecampapi.com"}
	m := NewManager(cfg, nil)
	m.store = newTestStore(t, tmpDir)

	origin := config.NormalizeBaseURL(cfg.BaseURL)
	require.NoError(t, m.store.Save(origin, &Credentials{
		AccessToken: "tok",
		OAuthType:   "unknown",
	}))

	_, err := m.AuthorizationEndpoint(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Unknown OAuth type")
}

// Regression: BASECAMP_TOKEN must override conflicting stored credentials.
// A user may export BASECAMP_TOKEN=bc_at_... while stale launchpad creds
// remain on disk. The endpoint must follow the token, not the stored type.

func TestAuthorizationEndpoint_BC3TokenOverridesStoredLaunchpad(t *testing.T) {
	t.Setenv("BASECAMP_TOKEN", "bc_at_override_test")

	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)

	cfg := &config.Config{BaseURL: "https://3.basecampapi.com"}
	m := NewManager(cfg, nil)
	m.store = newTestStore(t, tmpDir)

	// Stale stored credentials say "launchpad"
	origin := config.NormalizeBaseURL(cfg.BaseURL)
	require.NoError(t, m.store.Save(origin, &Credentials{
		AccessToken: "stale-lp-token",
		OAuthType:   "launchpad",
	}))

	ep, err := m.AuthorizationEndpoint(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "https://3.basecampapi.com/authorization.json", ep,
		"bc_at_ env token must route to BC3, not stored launchpad")
}

func TestAuthorizationEndpoint_LaunchpadTokenOverridesStoredBC3(t *testing.T) {
	t.Setenv("BASECAMP_TOKEN", "plain-launchpad-token")

	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)

	cfg := &config.Config{BaseURL: "https://3.basecampapi.com"}
	m := NewManager(cfg, nil)
	m.store = newTestStore(t, tmpDir)

	// Stale stored credentials say "bc3"
	origin := config.NormalizeBaseURL(cfg.BaseURL)
	require.NoError(t, m.store.Save(origin, &Credentials{
		AccessToken: "stale-bc3-token",
		OAuthType:   "bc3",
	}))

	ep, err := m.AuthorizationEndpoint(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "https://launchpad.37signals.com/authorization.json", ep,
		"non-bc_at_ env token must route to launchpad, not stored bc3")
}

// TestLoginLaunchpadIgnoresLoginHint: the authorization-code flow has no
// login_hint; the option is acknowledged as ignored, not silently dropped.
func TestLoginLaunchpadIgnoresLoginHint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("BASECAMP_LAUNCHPAD_URL", srv.URL)
	t.Setenv("BASECAMP_OAUTH_ISSUER", "")

	cfg := &config.Config{BaseURL: srv.URL}
	m := NewManager(cfg, srv.Client())
	m.store = newTestStore(t, tmpDir)

	var logs []string
	_, err := m.Login(context.Background(), LoginOptions{
		Remote:      true,
		LoginHint:   "bot@example.com",
		Logger:      func(msg string) { logs = append(logs, msg) },
		InputReader: strings.NewReader(""),
	})
	require.Error(t, err, "EOF on the paste prompt aborts the login")
	assert.Contains(t, strings.Join(logs, "\n"), "--login-hint ignored")
}

// TestLoginLaunchpadVerifyRunsBeforeStore: the authorization-code flow
// honors the same pre-store hook as the device flow.
func TestLoginLaunchpadVerifyRunsBeforeStore(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/authorization/token":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"access_token":"remote-tok","token_type":"bearer","refresh_token":"remote-refresh"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("BASECAMP_LAUNCHPAD_URL", srv.URL)
	t.Setenv("BASECAMP_OAUTH_ISSUER", "")

	cfg := &config.Config{BaseURL: srv.URL}
	m := NewManager(cfg, srv.Client())
	m.store = newTestStore(t, tmpDir)
	credKey := config.NormalizeBaseURL(srv.URL)

	sl := newSyncLogger()
	pr, pw := io.Pipe()
	defer pr.Close()

	var seenToken, seenType string
	errCh := make(chan error, 1)
	go func() {
		_, err := m.Login(context.Background(), LoginOptions{
			Remote:      true,
			Logger:      sl.log,
			InputReader: pr,
			Verify: func(_ context.Context, token, oauthType string) error {
				seenToken, seenType = token, oauthType
				return output.ErrAuth("not you")
			},
		})
		errCh <- err
	}()

	var authURL string
	select {
	case authURL = <-sl.authReady:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for auth URL to be logged")
	}
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	_, err = fmt.Fprintf(pw, "http://127.0.0.1:8976/callback?code=test-code&state=%s\n", u.Query().Get("state"))
	require.NoError(t, err)
	pw.Close()

	select {
	case err := <-errCh:
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not you")
	case <-time.After(5 * time.Second):
		t.Fatal("Login timed out")
	}
	assert.Equal(t, "remote-tok", seenToken)
	assert.Equal(t, "launchpad", seenType)
	_, loadErr := m.store.Load(credKey)
	assert.Error(t, loadErr, "a rejected token is never stored")
}

// refreshRefusedBy is a token endpoint that answers every refresh with the
// given RFC 6749 error body, and a Manager whose active profile's credential
// refreshes against it.
func refreshRefusedBy(t *testing.T, status int, body string) (*Manager, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)

	cfg := config.Default()
	cfg.ActiveProfile = "work"
	m := &Manager{cfg: cfg, httpClient: srv.Client(), store: newTestStore(t, t.TempDir())}
	key := m.credentialKey()
	require.NoError(t, m.store.Save(key, &Credentials{
		AccessToken:   "old-tok",
		RefreshToken:  "old-ref",
		OAuthType:     "bc5",
		TokenEndpoint: srv.URL + "/oauth/tokens",
		Scope:         "full",
		ExpiresAt:     time.Now().Add(-time.Hour).Unix(),
	}))
	return m, key
}

// TestRefresh_InvalidGrantForgetsTheCredential: a refresh token the server
// no longer honors is an auth failure with the login to run, and the dead
// credential is deleted so later commands do not keep re-trying it.
func TestRefresh_InvalidGrantForgetsTheCredential(t *testing.T) {
	m, key := refreshRefusedBy(t, http.StatusBadRequest,
		`{"error":"invalid_grant","error_description":"The refresh token was revoked\u001b[31m"}`)

	err := m.Refresh(context.Background())
	require.Error(t, err)

	var cliErr *output.Error
	require.ErrorAs(t, err, &cliErr)
	assert.Equal(t, output.CodeAuth, cliErr.Code)
	assert.True(t, strings.HasPrefix(cliErr.Message, "Your session has expired or was revoked (The refresh token was revoked"), cliErr.Message)
	assert.NotContains(t, cliErr.Message, "\x1b", "the server's description is sanitized for the terminal")
	assert.Equal(t, "Run: basecamp auth login -P work", cliErr.Hint)
	assert.ErrorIs(t, err, ErrLoginRefused, "a connector tells this refusal from every other failure by its cause")

	_, loadErr := m.store.Load(key)
	assert.Error(t, loadErr, "the dead credential must be forgotten")
	assert.False(t, m.IsAuthenticated())
}

// TestRefresh_InvalidGrantWithoutDescription: the server may send the bare
// error code; that is still the session-over answer.
func TestRefresh_InvalidGrantWithoutDescription(t *testing.T) {
	m, key := refreshRefusedBy(t, http.StatusBadRequest, `{"error":"invalid_grant"}`)

	err := m.Refresh(context.Background())
	var cliErr *output.Error
	require.ErrorAs(t, err, &cliErr)
	assert.Equal(t, output.CodeAuth, cliErr.Code)
	assert.Equal(t, "Your session has expired or was revoked", cliErr.Message)
	_, loadErr := m.store.Load(key)
	assert.Error(t, loadErr)
}

// TestRefresh_InvalidRequestKeepsTheCredential: any other refusal keeps its
// existing class and leaves the credential in place — a malformed request
// or a server fault says nothing about the grant.
func TestRefresh_InvalidRequestKeepsTheCredential(t *testing.T) {
	m, key := refreshRefusedBy(t, http.StatusBadRequest,
		`{"error":"invalid_request","error_description":"resource is required"}`)

	err := m.Refresh(context.Background())
	require.Error(t, err)

	var cliErr *output.Error
	require.ErrorAs(t, err, &cliErr)
	assert.Equal(t, output.CodeAPI, cliErr.Code)
	assert.True(t, strings.HasPrefix(cliErr.Message, "token refresh failed: "), cliErr.Message)
	assert.NotErrorIs(t, err, ErrLoginRefused)

	creds, loadErr := m.store.Load(key)
	require.NoError(t, loadErr)
	assert.Equal(t, "old-ref", creds.RefreshToken)
}

// TestAccessToken_InvalidGrantHintsTheProfile: the automatic refresh on an
// ordinary command takes the same path as `auth refresh`.
func TestAccessToken_InvalidGrantHintsTheProfile(t *testing.T) {
	m, key := refreshRefusedBy(t, http.StatusBadRequest, `{"error":"invalid_grant"}`)
	t.Setenv("BASECAMP_TOKEN", "")

	_, err := m.AccessToken(context.Background())
	var cliErr *output.Error
	require.ErrorAs(t, err, &cliErr)
	assert.Equal(t, output.CodeAuth, cliErr.Code)
	assert.Equal(t, "Run: basecamp auth login -P work", cliErr.Hint)
	assert.ErrorIs(t, err, ErrLoginRefused)
	_, loadErr := m.store.Load(key)
	assert.Error(t, loadErr)
}

// TestRefresh_ARefusalThatCanPassIsNotTheLoginRefused: a rate limit or a
// server fault at the token endpoint says nothing about the login, so it
// never carries the cause that says Basecamp refused it.
func TestRefresh_ARefusalThatCanPassIsNotTheLoginRefused(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		m, key := refreshRefusedBy(t, status, `{"error":"temporarily_unavailable"}`)

		err := m.Refresh(context.Background())
		require.Error(t, err, status)
		assert.NotErrorIs(t, err, ErrLoginRefused, status)
		_, loadErr := m.store.Load(key)
		assert.NoError(t, loadErr, status)
	}
}

func TestInvalidGrantOnAServerFaultDoesNotForgetTheLogin(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			m, key := refreshRefusedBy(t, status, `{"error":"invalid_grant"}`)
			err := m.Refresh(t.Context())
			require.Error(t, err)
			assert.NotErrorIs(t, err, ErrLoginRefused)
			var cliErr *output.Error
			require.ErrorAs(t, err, &cliErr)
			assert.True(t, cliErr.Retryable, "a running connector waits it out")
			assert.NotEqual(t, output.CodeAuth, cliErr.Code)
			assert.NotContains(t, cliErr.Hint, "auth login", "signing in again does not fix a server fault")
			creds, loadErr := m.store.Load(key)
			require.NoError(t, loadErr, "a server fault is not proof that the refresh token is dead")
			assert.Equal(t, "old-ref", creds.RefreshToken)
		})
	}
}

// TestRefresh_PreservesIdentityAndBinding: a rotation replaces the tokens
// and nothing else — the stored user, scope, and account binding survive a
// token response that does not repeat them.
func TestRefresh_PreservesIdentityAndBinding(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"new-tok","refresh_token":"new-ref","expires_in":3600}`)
	}))
	defer srv.Close()

	m := &Manager{cfg: config.Default(), httpClient: srv.Client(), store: newTestStore(t, t.TempDir())}
	key := m.credentialKey()
	require.NoError(t, m.store.Save(key, &Credentials{
		AccessToken:   "old-tok",
		RefreshToken:  "old-ref",
		OAuthType:     "bc5",
		TokenEndpoint: srv.URL + "/oauth/tokens",
		Scope:         "full",
		UserID:        "51177542",
		UserEmail:     "bot@example.com",
		Resource:      "urn:bc:account:999",
		ExpiresAt:     time.Now().Add(-time.Hour).Unix(),
	}))

	require.NoError(t, m.Refresh(context.Background()))

	creds, err := m.store.Load(key)
	require.NoError(t, err)
	assert.Equal(t, "new-tok", creds.AccessToken)
	assert.Equal(t, "new-ref", creds.RefreshToken)
	assert.Equal(t, "51177542", creds.UserID)
	assert.Equal(t, "bot@example.com", creds.UserEmail)
	assert.Equal(t, "full", creds.Scope)
	assert.Equal(t, "urn:bc:account:999", creds.Resource)
	assert.Equal(t, "bc5", creds.OAuthType)
}

// TestRefresh_InvalidGrantKeepsAConcurrentlyRotatedCredential: two
// processes can refresh at once; when the other one has already saved the
// rotated token, the refusal this one gets for reusing the old token must
// not delete the fresh credential, and is not a failure: the store holds a
// live credential for the caller to reload.
func TestRefresh_InvalidGrantKeepsAConcurrentlyRotatedCredential(t *testing.T) {
	var m *Manager
	var key string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The other process wins the race while this request is in flight.
		require.NoError(t, m.store.Save(key, &Credentials{
			AccessToken: "rotated-tok", RefreshToken: "rotated-ref", OAuthType: "bc5",
			TokenEndpoint: "http://" + r.Host + "/oauth/tokens", ExpiresAt: time.Now().Add(time.Hour).Unix(),
		}))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"invalid_grant"}`)
	}))
	defer srv.Close()

	m = &Manager{cfg: config.Default(), httpClient: srv.Client(), store: newTestStore(t, t.TempDir())}
	key = m.credentialKey()
	require.NoError(t, m.store.Save(key, &Credentials{
		AccessToken: "old-tok", RefreshToken: "old-ref", OAuthType: "bc5",
		TokenEndpoint: srv.URL + "/oauth/tokens", ExpiresAt: time.Now().Add(-time.Hour).Unix(),
	}))

	require.NoError(t, m.Refresh(context.Background()), "the other process's rotation is this refresh's success")

	creds, loadErr := m.store.Load(key)
	require.NoError(t, loadErr, "the rotated credential must survive")
	assert.Equal(t, "rotated-ref", creds.RefreshToken)

	t.Setenv("BASECAMP_TOKEN", "")
	token, err := m.AccessToken(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "rotated-tok", token, "the caller reloads the live credential")
}

// TestRefresh_InvalidGrantOnLaunchpadKeepsTheCredential: a Launchpad
// refresh sends whichever client the environment names, and the server
// also answers invalid_grant for a token issued to another client, so the
// refusal is reported but the credential is not deleted.
func TestRefresh_InvalidGrantOnLaunchpadKeepsTheCredential(t *testing.T) {
	t.Setenv("BASECAMP_OAUTH_CLIENT_ID", "custom-id")
	t.Setenv("BASECAMP_OAUTH_CLIENT_SECRET", "custom-secret")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"invalid_grant"}`)
	}))
	defer srv.Close()

	m := &Manager{cfg: config.Default(), httpClient: srv.Client(), store: newTestStore(t, t.TempDir())}
	key := m.credentialKey()
	require.NoError(t, m.store.Save(key, &Credentials{
		AccessToken: "old-tok", RefreshToken: "old-ref", OAuthType: oauthTypeLaunchpad,
		TokenEndpoint: srv.URL + "/authorization/token", ExpiresAt: time.Now().Add(-time.Hour).Unix(),
	}))

	err := m.Refresh(context.Background())
	var cliErr *output.Error
	require.ErrorAs(t, err, &cliErr)
	assert.Equal(t, output.CodeAuth, cliErr.Code)
	assert.Contains(t, cliErr.Message, "BASECAMP_OAUTH_CLIENT_ID/SECRET name a different OAuth client", "the message names the client mismatch the refusal may mean")
	assert.NotErrorIs(t, err, ErrLoginRefused, "a client mismatch must not stop the connector as a revoked login")
	assert.Equal(t, "Run: basecamp auth login", cliErr.Hint)

	creds, loadErr := m.store.Load(key)
	require.NoError(t, loadErr, "a Launchpad refusal is not proof the grant is dead")
	assert.Equal(t, "old-ref", creds.RefreshToken)
}

// TestLoginCommand_QuotesTheProfile: the remedy is pasted into a shell, and
// profile names loaded from configuration are not checked at load time.
func TestLoginCommand_QuotesTheProfile(t *testing.T) {
	for name, want := range map[string]string{
		"":             "basecamp auth login",
		"work":         "basecamp auth login -P work",
		"work profile": "basecamp auth login -P 'work profile'",
		"it's":         `basecamp auth login -P 'it'\''s'`,
		"$(rm -rf x)":  "basecamp auth login -P '$(rm -rf x)'",
	} {
		cfg := config.Default()
		cfg.ActiveProfile = name
		m := &Manager{cfg: cfg}
		assert.Equal(t, want, m.LoginCommand(), "profile %q", name)
	}
}

// profiledRefresh is a Manager whose active profile holds the given
// credential, for refresh failures that never reach a token endpoint.
func profiledRefresh(t *testing.T, creds *Credentials) (*Manager, string) {
	t.Helper()
	cfg := config.Default()
	cfg.ActiveProfile = "work"
	m := &Manager{cfg: cfg, httpClient: &http.Client{}, store: newTestStore(t, t.TempDir())}
	key := m.credentialKey()
	creds.ExpiresAt = time.Now().Add(-time.Hour).Unix()
	require.NoError(t, m.store.Save(key, creds))
	return m, key
}

// TestRefresh_UnsafeTokenEndpointHintsTheProfile: a stored endpoint the
// refresh refuses to POST to is an auth failure of the profile's
// credential, and its remedy names the profile like the refused-grant path
// does; the credential is kept, since nothing was learned about the grant.
func TestRefresh_UnsafeTokenEndpointHintsTheProfile(t *testing.T) {
	m, key := profiledRefresh(t, &Credentials{
		AccessToken: "old-tok", RefreshToken: "old-ref", OAuthType: "bc5",
		TokenEndpoint: "https://user@evil.example/oauth/tokens",
	})

	err := m.Refresh(context.Background())
	var cliErr *output.Error
	require.ErrorAs(t, err, &cliErr)
	assert.Equal(t, output.CodeAuth, cliErr.Code)
	assert.Contains(t, cliErr.Message, "invalid token endpoint")
	assert.Equal(t, "Run: basecamp auth login -P work", cliErr.Hint)

	creds, loadErr := m.store.Load(key)
	require.NoError(t, loadErr)
	assert.Equal(t, "old-ref", creds.RefreshToken)
}

// TestRefresh_HalfConfiguredClientNamesTheEnvironment: a Launchpad refresh
// with only one of the OAuth client variables set fails before any request,
// and since the profile's login reads the same pair, the remedy it names is
// the environment.
func TestRefresh_HalfConfiguredClientNamesTheEnvironment(t *testing.T) {
	t.Setenv("BASECAMP_OAUTH_CLIENT_ID", "custom-id")
	t.Setenv("BASECAMP_OAUTH_CLIENT_SECRET", "")
	m, _ := profiledRefresh(t, &Credentials{
		AccessToken: "old-tok", RefreshToken: "old-ref", OAuthType: oauthTypeLaunchpad,
		TokenEndpoint: "https://launchpad.example/authorization/token",
	})

	err := m.Refresh(context.Background())
	var cliErr *output.Error
	require.ErrorAs(t, err, &cliErr)
	assert.Equal(t, output.CodeAuth, cliErr.Code)
	assert.Contains(t, cliErr.Message, "BASECAMP_OAUTH_CLIENT_SECRET is required")
	assert.Equal(t, ClientEnvHint, cliErr.Hint)
}

// TestSetUserIdentity_EmptyValuesAreOmissions: an authorization document
// that names only an identity id must not blank the name a login stored.
func TestSetUserIdentity_EmptyValuesAreOmissions(t *testing.T) {
	t.Setenv("BASECAMP_TOKEN", "")
	m := &Manager{cfg: config.Default(), store: newTestStore(t, t.TempDir())}
	key := m.credentialKey()
	require.NoError(t, m.store.Save(key, &Credentials{
		AccessToken: "tok", OAuthType: "bc5", UserID: "1", UserEmail: "kept@example.com",
	}))

	require.NoError(t, m.SetUserEmail(context.Background(), ""))
	require.NoError(t, m.SetUserIdentity(context.Background(), "", ""))
	creds, err := m.store.Load(key)
	require.NoError(t, err)
	assert.Equal(t, "1", creds.UserID)
	assert.Equal(t, "kept@example.com", creds.UserEmail)

	require.NoError(t, m.SetUserIdentity(context.Background(), "2", ""))
	creds, err = m.store.Load(key)
	require.NoError(t, err)
	assert.Equal(t, "2", creds.UserID)
	assert.Equal(t, "kept@example.com", creds.UserEmail, "an omitted email leaves the stored one")

	require.NoError(t, m.SetUserEmail(context.Background(), "new@example.com"))
	assert.Equal(t, "new@example.com", m.GetUserEmail())
}

// TestSetUserIdentity_WritesUnderEnvToken: a login records who its new
// credential verified as whatever BASECAMP_TOKEN holds; the environment
// token is the caller's concern (me skips the write), not this method's.
func TestSetUserIdentity_WritesUnderEnvToken(t *testing.T) {
	t.Setenv("BASECAMP_TOKEN", "bc_at_env")
	m := &Manager{cfg: config.Default(), store: newTestStore(t, t.TempDir())}
	key := m.credentialKey()
	require.NoError(t, m.store.Save(key, &Credentials{AccessToken: "tok", OAuthType: "bc5"}))

	require.NoError(t, m.SetUserIdentity(context.Background(), "2", "who@example.com"))
	creds, err := m.store.Load(key)
	require.NoError(t, err)
	assert.Equal(t, "2", creds.UserID)
	assert.Equal(t, "who@example.com", creds.UserEmail)
}

// TestLoginLaunchpad_HeadlessHostTakesThePastedCallback: a host that cannot
// show a browser (here a CI runner) is also one whose loopback the browser
// on another device could never reach, so the Launchpad flow must ask for
// the pasted callback URL rather than listen.
func TestLoginLaunchpad_HeadlessHostTakesThePastedCallback(t *testing.T) {
	t.Setenv("BASECAMP_NONINTERACTIVE", "")
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SSH_CLIENT", "")
	t.Setenv("SSH_TTY", "")
	t.Setenv("DISPLAY", ":0")
	t.Setenv("CI", "true")

	opts := LoginOptions{}
	opts.defaults()
	assert.True(t, opts.Remote, "a headless host pastes the callback")
	assert.True(t, opts.NoBrowser)
	assert.Equal(t, "CI environment", opts.headlessReason)

	local := LoginOptions{Local: true}
	local.defaults()
	assert.False(t, local.Remote, "--local keeps the loopback listener")
	assert.False(t, local.NoBrowser)

	quiet := LoginOptions{NoBrowser: true}
	quiet.defaults()
	assert.True(t, quiet.Remote, "--no-browser silences the launch, not the headless routing")
	assert.True(t, quiet.NoBrowser)
	assert.Empty(t, quiet.headlessReason, "the person asked for the link alone; no commentary")
}

// TestLoginLaunchpad_RemoteTranscriptSaysWhyWhenTheHostChose: the pasted
// callback flow announces the headless reason when the CLI selected it,
// and stays silent when --remote asked for it.
func TestLoginLaunchpad_RemoteTranscriptSaysWhyWhenTheHostChose(t *testing.T) {
	t.Setenv("BASECAMP_NONINTERACTIVE", "")
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SSH_CLIENT", "")
	t.Setenv("SSH_TTY", "")
	t.Setenv("DISPLAY", ":0")
	t.Setenv("CI", "")

	// newDeviceTestManager pins the interactive host, so the CI variable
	// is set after it; both cases select remote mode, so a loopback
	// listener (and its five-minute wait) never starts.
	run := func(t *testing.T, ci string, opts LoginOptions) string {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }))
		t.Cleanup(srv.Close)
		t.Setenv("BASECAMP_LAUNCHPAD_URL", srv.URL)
		m := newDeviceTestManager(t, srv.URL)
		t.Setenv("CI", ci)
		cl := &collectLogger{}
		opts.Logger = cl.log
		opts.InputReader = strings.NewReader("")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := m.Login(ctx, opts)
		require.Error(t, err, "EOF on the paste prompt ends the login")
		return cl.joined()
	}

	t.Run("host chose", func(t *testing.T) {
		out := run(t, "true", LoginOptions{})
		assert.Contains(t, out, "Paste the callback URL")
		assert.Contains(t, out, "Not opening a browser here (CI environment). Open the link on any device.")
	})
	t.Run("--remote asked", func(t *testing.T) {
		out := run(t, "", LoginOptions{Remote: true})
		assert.Contains(t, out, "Paste the callback URL")
		assert.NotContains(t, out, "Not opening a browser")
	})
}

// TestAuthorizationEndpoint_EnvBC3TokenUsesTheOrigin: a bc_at_ environment
// token asks the same origin-level /authorization.json a stored BC5
// credential does, even when the base URL carries a path.
func TestAuthorizationEndpoint_EnvBC3TokenUsesTheOrigin(t *testing.T) {
	t.Setenv("BASECAMP_TOKEN", "bc_at_env")
	cfg := config.Default()
	cfg.BaseURL = "https://3.basecampapi.com/api/v1"
	m := &Manager{cfg: cfg, store: newTestStore(t, t.TempDir())}

	endpoint, err := m.AuthorizationEndpoint(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "https://3.basecampapi.com/authorization.json", endpoint)
}

// TestRefreshRefusal: the refusals a refresh makes before sending anything,
// as a report can state them without a request — and without the migration
// a real refresh writes into the credential.
func TestRefreshRefusal(t *testing.T) {
	t.Setenv("BASECAMP_OAUTH_CLIENT_ID", "")
	t.Setenv("BASECAMP_OAUTH_CLIENT_SECRET", "")
	t.Setenv("BASECAMP_LAUNCHPAD_URL", "")
	m := NewManager(&config.Config{BaseURL: "https://3.basecampapi.com"}, http.DefaultClient)
	for name, tc := range map[string]struct {
		creds    Credentials
		clientID string
		want     string
	}{
		"launchpad with a refresh token":    {creds: Credentials{OAuthType: "launchpad", RefreshToken: "ref"}},
		"bc5 with its token endpoint":       {creds: Credentials{OAuthType: "bc5", RefreshToken: "ref", TokenEndpoint: "https://3.basecamp.com/oauth/tokens"}},
		"loopback endpoint for development": {creds: Credentials{OAuthType: "bc5", RefreshToken: "ref", TokenEndpoint: "http://localhost:3000/oauth/tokens"}},
		"no refresh token":                  {creds: Credentials{OAuthType: "bc5", TokenEndpoint: "https://3.basecamp.com/oauth/tokens"}, want: "No refresh token available"},
		"legacy bc3":                        {creds: Credentials{OAuthType: "bc3", RefreshToken: "ref", TokenEndpoint: "https://example.com/token"}, want: "Stored credentials are from a removed development flow and cannot be refreshed"},
		"bc5 without its token endpoint":    {creds: Credentials{OAuthType: "bc5", RefreshToken: "ref"}, want: "Stored credentials are missing their token endpoint and cannot be refreshed"},
		"endpoint carrying userinfo":        {creds: Credentials{OAuthType: "bc5", RefreshToken: "ref", TokenEndpoint: "https://user@evil.example/oauth/tokens"}, want: "invalid token endpoint"},
		"plain http endpoint off loopback":  {creds: Credentials{OAuthType: "launchpad", RefreshToken: "ref", TokenEndpoint: "http://launchpad.example/authorization/token"}, want: "invalid token endpoint"},
		"endpoint with an undialable port":  {creds: Credentials{OAuthType: "launchpad", RefreshToken: "ref", TokenEndpoint: "https://host:70000/token"}, want: "invalid token endpoint"},
		"half-configured OAuth client":      {creds: Credentials{OAuthType: "launchpad", RefreshToken: "ref"}, clientID: "only-the-id", want: "BASECAMP_OAUTH_CLIENT_SECRET is required when BASECAMP_OAUTH_CLIENT_ID is set"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("BASECAMP_OAUTH_CLIENT_ID", tc.clientID)
			before := tc.creds
			err := m.RefreshRefusal(&tc.creds)
			assert.Equal(t, before, tc.creds, "the caller's credential is left as stored")
			if tc.want == "" {
				assert.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.want)
			}
		})
	}
}
