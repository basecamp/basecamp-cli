package auth

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp/oauth"
	surfguard "github.com/basecamp/surfguard/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/config"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/version"
)

// clearProxyEnv empties every proxy variable httpproxy reads so ambient
// developer/CI configuration cannot leak into lane construction. Tests that
// need a proxy set their own values on top.
func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, v := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy", "REQUEST_METHOD", oauthUseProxyEnv, oauthAllowPrivateEnv} {
		t.Setenv(v, "")
	}
}

// laneManager builds a Manager with no injected client (the production
// configuration) so the per-provenance lanes are exercised for real.
func laneManager(t *testing.T, baseURL string) *Manager {
	t.Helper()
	cfg := config.Default()
	cfg.BaseURL = baseURL
	return &Manager{
		cfg:   cfg,
		store: newTestStore(t, t.TempDir()),
	}
}

// doGet issues a context-carrying GET on the given client — the lane tests'
// one HTTP verb — keeping the request path identical across cases.
func doGet(t *testing.T, client *http.Client, rawURL string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, rawURL, nil)
	require.NoError(t, err)
	return client.Do(req)
}

// TestCheckAuthClientRedirect_StopsLoop verifies the lane clients' redirect
// guard caps idempotent (GET) follows at Go's default 10-hop limit. A looping
// endpoint would otherwise spin until the 30s client timeout instead of
// failing fast, since the guard only blocks non-GET/HEAD redirects.
func TestCheckAuthClientRedirect_StopsLoop(t *testing.T) {
	var hops atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hops.Add(1)
		http.Redirect(w, r, "/", http.StatusFound)
	}))
	defer srv.Close()

	client := &http.Client{CheckRedirect: checkAuthClientRedirect, Timeout: 5 * time.Second}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err, "redirect loop must fail rather than hang")
	assert.Contains(t, err.Error(), "stopped after 10 redirects")
	assert.LessOrEqual(t, hops.Load(), int32(11), "client must give up around the 10-redirect cap")
}

// TestCheckAuthClientRedirect_BlocksCredentialPOST verifies a non-GET/HEAD
// initial request never follows a redirect: the guard returns
// ErrUseLastResponse so a credential-bearing POST body is not replayed to the
// redirect target.
func TestCheckAuthClientRedirect_BlocksCredentialPOST(t *testing.T) {
	post := &http.Request{Method: http.MethodPost}
	err := checkAuthClientRedirect(nil, []*http.Request{post})
	assert.ErrorIs(t, err, http.ErrUseLastResponse)
}

// TestOAuthEndpointPolicy_LoopbackDerivation drives the policy derivation
// through hostutil's host handling: loopback admission must key off the
// lowercased host of a parsed URL, for every spelling of "local".
func TestOAuthEndpointPolicy_LoopbackDerivation(t *testing.T) {
	loopback := netip.MustParseAddr("127.0.0.1")

	cases := []struct {
		name          string
		anchor        string
		wantErr       bool
		allowLoopback bool
	}{
		{"plain localhost", "http://localhost:3001", false, true},
		{"mixed-case localhost", "http://LocalHost:3001", false, true},
		{"dot-localhost subdomain", "http://3.basecamp.localhost:3001", false, true},
		{"uppercase dot-localhost", "http://3.Basecamp.LOCALHOST:3001", false, true},
		{"IPv4 loopback", "http://127.0.0.1:3000", false, true},
		{"bracketed IPv6 loopback", "http://[::1]:3000", false, true},
		{"userinfo does not confuse host extraction", "http://user:pass@localhost:3001", false, true},
		{"production host", "https://3.basecampapi.com", false, false},
		{"production launchpad", "https://launchpad.37signals.com", false, false},
		{"userinfo on production host", "https://user@3.basecampapi.com", false, false},
		{"malformed URL", "http://[::1", true, false},
		{"relative URL", "/not/absolute", true, false},
		{"empty", "", true, false},
		{"opaque form", "https:foo", true, false},
		{"hostless", "https://", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			policy, err := oauthEndpointPolicy(tc.anchor, "base URL")
			if tc.wantErr {
				require.Error(t, err)
				if tc.anchor != "" {
					assert.NotContains(t, err.Error(), tc.anchor, "errors must not echo the anchor value")
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, !tc.allowLoopback, policy.Blocked(loopback),
				"loopback admission for %q", tc.anchor)
		})
	}
}

// TestBC5Lane_LoopbackFollowsBaseURL proves the derived policy at the CLIENT
// level, not just the helper: a local base URL admits loopback OAuth traffic
// on the BC5 lane, a production base URL refuses it before any connection.
func TestBC5Lane_LoopbackFollowsBaseURL(t *testing.T) {
	clearProxyEnv(t)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()

	t.Run("local base URL admits loopback", func(t *testing.T) {
		m := laneManager(t, srv.URL)
		client, err := m.bc5Client()
		require.NoError(t, err)
		resp, err := doGet(t, client, srv.URL)
		require.NoError(t, err)
		_ = resp.Body.Close()
		assert.Equal(t, int32(1), hits.Load())
	})

	t.Run("production base URL refuses loopback", func(t *testing.T) {
		hits.Store(0)
		m := laneManager(t, "https://3.basecampapi.com")
		client, err := m.bc5Client()
		require.NoError(t, err)
		resp, err := doGet(t, client, srv.URL)
		if resp != nil {
			_ = resp.Body.Close()
		}
		require.Error(t, err)
		assert.ErrorIs(t, err, surfguard.ErrBlocked)
		assert.Zero(t, hits.Load(), "the refused target must never be dialed")
	})
}

// TestMixedProvenance_LaunchpadAllowanceDoesNotLeakToBC5 is the negative test
// for the per-lane split: a localhost BASECAMP_LAUNCHPAD_URL grants loopback
// to the LAUNCHPAD lane only. Production BC5 metadata naming a loopback
// endpoint must still be refused — one shared loopback-enabled client would
// have inherited the unrelated Launchpad allowance.
func TestMixedProvenance_LaunchpadAllowanceDoesNotLeakToBC5(t *testing.T) {
	clearProxyEnv(t)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()

	t.Setenv("BASECAMP_LAUNCHPAD_URL", srv.URL)
	m := laneManager(t, "https://3.basecampapi.com")

	bc5, err := m.bc5Client()
	require.NoError(t, err)
	resp, err := doGet(t, bc5, srv.URL)
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err, "the BC5 lane must not inherit the Launchpad loopback allowance")
	assert.ErrorIs(t, err, surfguard.ErrBlocked)
	assert.Zero(t, hits.Load())

	lp, err := m.launchpadClient()
	require.NoError(t, err)
	resp, err = doGet(t, lp, srv.URL)
	require.NoError(t, err, "the Launchpad lane earned loopback from its own anchor")
	_ = resp.Body.Close()
	assert.Equal(t, int32(1), hits.Load())
}

// TestLaunchpadLane_LazyValidation: a malformed Launchpad override surfaces at
// the operation that needs the lane — Manager construction and BC5-lane use
// stay unaffected.
func TestLaunchpadLane_LazyValidation(t *testing.T) {
	clearProxyEnv(t)
	// Survives launchpadURL()'s scheme gate (not an http:// URL) but is no
	// lane anchor: relative, so the policy derivation refuses it.
	t.Setenv("BASECAMP_LAUNCHPAD_URL", "not-a-url")

	m := laneManager(t, "https://3.basecampapi.com")
	_, err := m.bc5Client()
	require.NoError(t, err, "the BC5 lane must not depend on the Launchpad anchor")

	_, err = m.launchpadClient()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Launchpad URL")
}

// countingTransport records round trips so tests can prove a sub-transport
// was, or was never, invoked.
type countingTransport struct {
	calls atomic.Int32
	resp  func() (*http.Response, error)
}

func (c *countingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	c.calls.Add(1)
	if c.resp != nil {
		return c.resp()
	}
	return nil, errors.New("counting transport: no response configured")
}

// TestOAuthTransport_ResolverErrorFailsClosed: a proxy-resolver error refuses
// the request BEFORE either sub-transport runs. A malformed proxy
// configuration must not degrade into egress — guarded or proxied — that the
// operator asked to route elsewhere.
func TestOAuthTransport_ResolverErrorFailsClosed(t *testing.T) {
	guarded := &countingTransport{}
	proxied := &countingTransport{}
	tr := &oauthTransport{
		guarded: guarded,
		proxied: proxied,
		resolve: func(*url.URL) (*url.URL, error) { return nil, errors.New("bad proxy config") },
		optOut:  true,
		warnf:   func(string, ...any) {},
		warned:  map[string]bool{},
	}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://public.example/token", nil)
	require.NoError(t, err)
	resp, err := tr.RoundTrip(req)
	require.Nil(t, resp)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "proxy configuration error")
	assert.Zero(t, guarded.calls.Load(), "guarded sub-transport must not run on a resolver error")
	assert.Zero(t, proxied.calls.Load(), "proxied sub-transport must not run on a resolver error")
}

// TestOAuthTransport_CGIRefusesHTTPProxy: in a CGI environment
// (REQUEST_METHOD set) httpproxy refuses to honor HTTP_PROXY, as an ERROR —
// which our fail-closed branch turns into a refused request rather than
// silent egress. This is the one resolver-error path the real environment
// can produce.
func TestOAuthTransport_CGIRefusesHTTPProxy(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTP_PROXY", "http://proxy.corp.example:3128")
	t.Setenv("REQUEST_METHOD", "GET")

	var warnings []string
	m := laneManager(t, "https://3.basecampapi.com")
	m.Warnf = func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }

	client, err := m.bc5Client()
	require.NoError(t, err)
	resp, err := doGet(t, client, "http://203.0.113.5/token")
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err)
	assert.Contains(t, err.Error(), "proxy configuration error")
	assert.Empty(t, warnings, "a refused request is not a proxy-ignored warning")
}

// TestOAuthTransport_MalformedProxyValueStaysEnforced documents httpproxy's
// handling of an unparsable proxy URL: config.init drops it, so the resolver
// reports no proxy and the request stays on the GUARDED direct transport.
// Enforcement is never lost to a broken proxy value — there is no unguarded
// fallback to reach.
func TestOAuthTransport_MalformedProxyValueStaysEnforced(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTP_PROXY", "http://[::1%25en0:8080") // unparsable both raw and http://-prefixed

	m := laneManager(t, "https://3.basecampapi.com")
	client, err := m.bc5Client()
	require.NoError(t, err)
	// 203.0.113.5 is TEST-NET-3 documentation space: IANA special-purpose,
	// refused by the default policy before any socket opens.
	resp, err := doGet(t, client, "http://203.0.113.5/token")
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err)
	assert.ErrorIs(t, err, surfguard.ErrBlocked, "the guarded transport must still enforce")
}

// TestProtectedMode_WarnsWhenProxyIgnored: in the default mode the policy
// applies unconditionally; a proxy the environment would have used for an
// OAuth request is ignored WITH a warning, once per endpoint, and behavior
// stays enforced.
func TestProtectedMode_WarnsWhenProxyIgnored(t *testing.T) {
	for _, envVar := range []string{"HTTP_PROXY", "http_proxy"} {
		t.Run(envVar, func(t *testing.T) {
			clearProxyEnv(t)
			t.Setenv(envVar, "http://proxy.corp.example:3128")

			var warnings []string
			m := laneManager(t, "https://3.basecampapi.com")
			m.Warnf = func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }

			client, err := m.bc5Client()
			require.NoError(t, err)

			// Two requests to the same endpoint: enforcement holds on both
			// (special-purpose space, zero dials), the warning fires once.
			for range 2 {
				resp, reqErr := doGet(t, client, "http://203.0.113.5/token")
				if resp != nil {
					_ = resp.Body.Close()
				}
				require.Error(t, reqErr)
				assert.ErrorIs(t, reqErr, surfguard.ErrBlocked, "protected mode must stay enforced")
			}
			require.Len(t, warnings, 1, "the proxy-ignored warning is deduplicated per endpoint")
			assert.Contains(t, warnings[0], "ignoring proxy")
			assert.Contains(t, warnings[0], oauthUseProxyEnv+"=1")
		})
	}
}

// TestProtectedMode_NoProxyExclusionProducesNoWarning: a host NO_PROXY
// excludes was never going through the proxy, so there is nothing to warn
// about.
func TestProtectedMode_NoProxyExclusionProducesNoWarning(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTP_PROXY", "http://proxy.corp.example:3128")
	t.Setenv("NO_PROXY", "203.0.113.5")

	var warnings []string
	m := laneManager(t, "https://3.basecampapi.com")
	m.Warnf = func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }

	client, err := m.bc5Client()
	require.NoError(t, err)
	resp, err := doGet(t, client, "http://203.0.113.5/token")
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err)
	assert.ErrorIs(t, err, surfguard.ErrBlocked)
	assert.Empty(t, warnings)
}

// TestOptOutMode_RoutesThroughProxyWithoutEnforcement: BASECAMP_OAUTH_USE_PROXY=1
// routes a request the resolver assigns to a proxy through that proxy, with
// address enforcement off for exactly that request and the downgrade logged.
// The proxy owns the connection, so the target host is never resolved or
// dialed directly.
func TestOptOutMode_RoutesThroughProxyWithoutEnforcement(t *testing.T) {
	var proxied atomic.Int32
	var sawAbsoluteURI atomic.Bool
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		// A plain-HTTP proxy request carries the absolute target URI.
		if r.URL.IsAbs() && r.URL.Host == "public.example" {
			sawAbsoluteURI.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer proxy.Close()

	clearProxyEnv(t)
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv(oauthUseProxyEnv, "1")

	var warnings []string
	m := laneManager(t, "https://3.basecampapi.com")
	m.Warnf = func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }

	client, err := m.bc5Client()
	require.NoError(t, err)
	resp, err := doGet(t, client, "http://public.example/token")
	require.NoError(t, err, "the proxy answers; no direct dial happens")
	_ = resp.Body.Close()

	assert.Equal(t, int32(1), proxied.Load())
	assert.True(t, sawAbsoluteURI.Load(), "the request must traverse the proxy, not dial direct")
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "WITHOUT the SSRF address policy")
}

// TestOptOutMode_NoProxyTargetStaysGuarded is the decisive fail-closed
// regression: opt-out mode with a NO_PROXY exclusion covering a private OAuth
// target must NOT fall back to unguarded direct egress — the request rides
// the guarded transport and the address policy refuses it with zero dials.
func TestOptOutMode_NoProxyTargetStaysGuarded(t *testing.T) {
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxied.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer proxy.Close()

	clearProxyEnv(t)
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "203.0.113.5")
	t.Setenv(oauthUseProxyEnv, "1")

	m := laneManager(t, "https://3.basecampapi.com")
	client, err := m.bc5Client()
	require.NoError(t, err)
	resp, err := doGet(t, client, "http://203.0.113.5/token")
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err)
	assert.ErrorIs(t, err, surfguard.ErrBlocked, "resolver-nil requests must ride the guarded transport even in opt-out mode")
	assert.Zero(t, proxied.Load())
}

// TestOptOutMode_MalformedValuesAreOffWithWarning: only the exact value "1"
// opts out. Any other non-empty value is treated as off, with a warning, and
// enforcement stays on. Set-but-empty is off too, but silently — see the
// final subtest.
func TestOptOutMode_MalformedValuesAreOffWithWarning(t *testing.T) {
	for _, v := range []string{"yes", "2"} {
		t.Run(fmt.Sprintf("value %q", v), func(t *testing.T) {
			clearProxyEnv(t)
			t.Setenv("HTTP_PROXY", "http://proxy.corp.example:3128")
			t.Setenv(oauthUseProxyEnv, v)

			var warnings []string
			m := laneManager(t, "https://3.basecampapi.com")
			m.Warnf = func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }

			client, err := m.bc5Client()
			require.NoError(t, err)
			resp, reqErr := doGet(t, client, "http://203.0.113.5/token")
			if resp != nil {
				_ = resp.Body.Close()
			}
			require.Error(t, reqErr)
			assert.ErrorIs(t, reqErr, surfguard.ErrBlocked, "a malformed opt-out must not disable enforcement")

			require.NotEmpty(t, warnings)
			assert.Contains(t, warnings[0], "is not understood")
		})
	}

	// t.Setenv cannot distinguish set-but-empty from unset for the reader,
	// but os.LookupEnv can — and clearProxyEnv sets "" for every variable,
	// so every test above already runs the set-but-empty case for the
	// OTHER variables. Pin the semantics explicitly: empty means unset here
	// (getEnvAny-style), silently off, because "" is what clearing tooling
	// writes and warning on it would fire for every user of direnv-style
	// scrubbing.
	t.Run(`value ""`, func(t *testing.T) {
		clearProxyEnv(t)

		var warnings []string
		m := laneManager(t, "https://3.basecampapi.com")
		m.Warnf = func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }
		_, err := m.bc5Client()
		require.NoError(t, err)
		assert.Empty(t, warnings, "set-but-empty is indistinguishable from cleared; stay silent and off")
	})
}

// TestDiscoverOAuth_LocalIssuerChainFollowsBaseURL is the end-to-end
// provenance test for discovery: a local resource advertising a local issuer
// succeeds under a local base URL (the lane's AllowLoopback covers hop 2 via
// WithIssuerHTTPClient), and the same chain is refused under a production
// base URL.
func TestDiscoverOAuth_LocalIssuerChainFollowsBaseURL(t *testing.T) {
	clearProxyEnv(t)

	var hits atomic.Int32
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()

	mux.HandleFunc("/.well-known/oauth-protected-resource", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"resource":%q,"authorization_servers":[%q]}`, srv.URL, srv.URL)
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"issuer":%q,"authorization_endpoint":%q,"token_endpoint":%q,"device_authorization_endpoint":%q,"grant_types_supported":["urn:ietf:params:oauth:grant-type:device_code"]}`,
			srv.URL, srv.URL+"/authorize", srv.URL+"/token", srv.URL+"/device")
	})

	t.Run("local base URL: local advertised issuer is admitted", func(t *testing.T) {
		m := laneManager(t, srv.URL)
		d, err := m.discoverOAuth(context.Background(), func(string) {})
		require.NoError(t, err)
		assert.Equal(t, oauthTypeBC5, d.oauthType)
		assert.Equal(t, srv.URL+"/token", d.config.TokenEndpoint)
		assert.Equal(t, int32(2), hits.Load(), "both hops ride the loopback-admitting lane")
	})

	t.Run("production base URL: the same loopback chain is never dialed", func(t *testing.T) {
		// Build the lane under production provenance, THEN point the flow at
		// the loopback chain: the policy travels with the lane, so hop 1 is
		// refused before any connection. The SDK classifies a failed
		// resource fetch as the soft Launchpad fallback — the observable
		// here is that the loopback chain gets ZERO requests and no BC5
		// device flow is selected from it.
		hits.Store(0)
		m := laneManager(t, "https://3.basecampapi.com")
		_, err := m.bc5Client()
		require.NoError(t, err)
		m.cfg.BaseURL = srv.URL
		d, err := m.discoverOAuth(context.Background(), func(string) {})
		require.NoError(t, err)
		assert.Equal(t, oauthTypeLaunchpad, d.oauthType, "a refused resource fetch falls back to Launchpad, never a BC5 flow from the refused chain")
		assert.Zero(t, hits.Load(), "the loopback chain must never be dialed under production provenance")
	})
}

// TestRefreshLocked_PreservesSDKErrorTaxonomy: the CLI boundary used to
// stringify SDK failures into ErrAPI(0). A policy refusal must survive as
// errors.Is(err, surfguard.ErrBlocked) and errors.As(*basecamp.Error), with
// the SDK's code intact, so callers and exit-code mapping see the real
// verdict.
func TestRefreshLocked_PreservesSDKErrorTaxonomy(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("BASECAMP_OAUTH_CLIENT_ID", "")
	t.Setenv("BASECAMP_OAUTH_CLIENT_SECRET", "")

	m := laneManager(t, "https://3.basecampapi.com")
	creds := &Credentials{
		AccessToken:  "stale",
		RefreshToken: "refresh-token",
		OAuthType:    oauthTypeLaunchpad,
		// TEST-NET-3: refused by the Launchpad lane's policy at dial time.
		TokenEndpoint: "https://203.0.113.5/authorization/token",
	}
	require.NoError(t, m.store.Save("https://3.basecampapi.com", creds))

	err := m.refreshLocked(context.Background(), "https://3.basecampapi.com", creds)
	require.Error(t, err)

	assert.ErrorIs(t, err, surfguard.ErrBlocked, "surfguard verdict must survive the CLI boundary")
	var sdkErr *basecamp.Error
	require.ErrorAs(t, err, &sdkErr, "the SDK's typed error must survive the CLI boundary")
	var cliErr *output.Error
	require.ErrorAs(t, err, &cliErr)
	assert.Equal(t, sdkErr.Code, cliErr.Code, "the SDK's code must not be flattened")
	assert.True(t, strings.HasPrefix(cliErr.Message, "token refresh failed: "), "message keeps the operation prefix: %q", cliErr.Message)
}

// TestExchangeCode_PreservesSDKErrorTaxonomy: same contract on the web-flow
// exchange wrap.
func TestExchangeCode_PreservesSDKErrorTaxonomy(t *testing.T) {
	clearProxyEnv(t)

	m := laneManager(t, "https://3.basecampapi.com")
	cfg := &oauth.Config{TokenEndpoint: "https://203.0.113.5/authorization/token"}
	_, err := m.exchangeCode(context.Background(), cfg, "auth-code",
		&ClientCredentials{ClientID: "id", ClientSecret: "secret"},
		&LoginOptions{RedirectURI: defaultRedirectURI})
	require.Error(t, err)

	assert.ErrorIs(t, err, surfguard.ErrBlocked)
	var sdkErr *basecamp.Error
	require.ErrorAs(t, err, &sdkErr)
	var cliErr *output.Error
	require.ErrorAs(t, err, &cliErr)
	assert.Equal(t, sdkErr.Code, cliErr.Code)
	assert.True(t, strings.HasPrefix(cliErr.Message, "token exchange failed: "))
}

// TestRefreshLocked_RedirectStatusSurvives asserts a refused token-endpoint
// redirect reaches the caller as a typed error carrying the 3xx status.
func TestRefreshLocked_RedirectStatusSurvives(t *testing.T) {
	t.Skip("SDK pin predates token-endpoint redirect classification (basecamp-sdk branch harden-token-exchange); un-skip at the next re-pin")
}

// TestRedactedEndpoint_KeepsEscapesAndDropsSecrets: the endpoint comes from
// a discovery document, so decoded control sequences must stay
// percent-encoded, and query/userinfo must not reach the terminal.
func TestRedactedEndpoint_KeepsEscapesAndDropsSecrets(t *testing.T) {
	u, err := url.Parse("https://user:pw@issuer.example/token%1b%5b31m%0ainjected?code=secret#frag")
	require.NoError(t, err)
	got := redactedEndpoint(u)
	assert.Equal(t, "https://issuer.example/token%1b%5b31m%0ainjected", got)
	assert.NotContains(t, got, "\x1b")
	assert.NotContains(t, got, "\n")
}

// TestRedactedProxy_SchemeAndHostOnly: HTTP(S)_PROXY may carry a token as a
// bare username or a query parameter, which url.URL.Redacted preserves.
func TestRedactedProxy_SchemeAndHostOnly(t *testing.T) {
	u, err := url.Parse("http://token123@proxy.corp.example:3128/?key=abc")
	require.NoError(t, err)
	assert.Equal(t, "http://proxy.corp.example:3128", redactedProxy(u))
}

// TestWarnf_SanitizesRenderedMessage: url.Parse admits UTF-8 C1 controls in
// a host, and EscapedPath only covers the path — so the sink scrubs the
// whole rendered warning, whichever field carried the control.
func TestWarnf_SanitizesRenderedMessage(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTP_PROXY", "http://proxy.corp.example:3128")

	var warnings []string
	m := laneManager(t, "https://3.basecampapi.com")
	m.Warnf = func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }

	client, err := m.bc5Client()
	require.NoError(t, err)
	resp, reqErr := doGet(t, client, "http://evil\u009b31m.example/token%1b%5b31m")
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, reqErr)

	require.NotEmpty(t, warnings, "the ignored-proxy warning fires before the request is refused")
	for _, w := range warnings {
		assert.NotContains(t, w, "\u009b")
		assert.NotContains(t, w, "\x1b")
		assert.NotContains(t, w, "\n")
		assert.Contains(t, w, "evil31m.example", "C1 control stripped, host otherwise intact")
	}
}

// TestFirstPartyOAuthPolicy_AdmitsTheFakeIPRangeAndNoInternalSpace takes the
// first address of every block in surfguard's IANA special-purpose snapshot
// (the table DefaultIssuerPolicy applies and firstPartyOAuthPolicy leaves
// out). The strict policy must refuse every one. The first-party policy may
// admit only the fake-IP range and the globally reachable anycast service
// blocks. The NAT64 prefix, whose meaning is the IPv4 address it embeds, is
// covered by TestFirstPartyOAuthPolicy_JudgesTranslatedIPv4ByItsEmbeddedAddress.
func TestFirstPartyOAuthPolicy_AdmitsTheFakeIPRangeAndNoInternalSpace(t *testing.T) {
	ianaSpecialUse := []string{
		"0.0.0.0/8", "0.0.0.0/32", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8",
		"169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24", "192.0.0.0/29",
		"192.0.0.8/32", "192.0.0.9/32", "192.0.0.10/32", "192.0.0.170/32",
		"192.0.0.171/32", "192.0.2.0/24", "192.31.196.0/24", "192.52.193.0/24",
		"192.88.99.0/24", "192.88.99.2/32", "192.168.0.0/16", "192.175.48.0/24",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"255.255.255.255/32",
		"::1/128", "::/128", "::ffff:0:0/96", "64:ff9b::/96", "64:ff9b:1::/48",
		"100::/64", "100:0:0:1::/64", "2001::/23", "2001::/32", "2001:1::1/128",
		"2001:1::2/128", "2001:1::3/128", "2001:2::/48", "2001:3::/32",
		"2001:4:112::/48", "2001:10::/28", "2001:20::/28", "2001:30::/28",
		"2001:db8::/32", "2002::/16", "2620:4f:8000::/48", "3fff::/20",
		"5f00::/16", "fc00::/7", "fe80::/10",
	}
	admitted := map[string]bool{
		"198.18.0.0/15": true,
		// AS112 and AMT: anycast services on the public internet.
		"192.31.196.0/24":   true,
		"192.52.193.0/24":   true,
		"192.175.48.0/24":   true,
		"2001:3::/32":       true,
		"2001:4:112::/48":   true,
		"2620:4f:8000::/48": true,
	}

	strict := oauth.DefaultIssuerPolicy()
	firstParty := firstPartyOAuthPolicy()
	for _, block := range ianaSpecialUse {
		addr := netip.MustParsePrefix(block).Addr()
		assert.True(t, strict.Blocked(addr), "strict policy must refuse %s (%s)", addr, block)
		assert.Equal(t, !admitted[block], firstParty.Blocked(addr), "first-party policy on %s (%s)", addr, block)
	}
}

// TestFirstPartyOAuthPolicy_StillRefusesInternalTargets names the targets an
// SSRF is after, including their IPv6 and NAT64 spellings, and checks both
// ends of the fake-IP range are admitted.
func TestFirstPartyOAuthPolicy_StillRefusesInternalTargets(t *testing.T) {
	firstParty := firstPartyOAuthPolicy()
	for _, a := range []string{
		"10.0.0.1", "172.16.0.1", "192.168.1.1", "127.0.0.1", "100.64.0.1",
		"169.254.169.254", "168.63.129.16", "0.0.0.0", "224.0.0.1", "255.255.255.255",
		"::1", "fe80::1", "fc00::1", "fd00:ec2::254",
		"::ffff:10.0.0.1", "64:ff9b::a00:1",
	} {
		assert.True(t, firstParty.Blocked(netip.MustParseAddr(a)), "first-party policy must refuse %s", a)
	}
	for _, a := range []string{"198.18.0.0", "198.18.0.1", "198.19.255.255"} {
		assert.False(t, firstParty.Blocked(netip.MustParseAddr(a)), "first-party policy must admit %s", a)
	}
}

// TestFirstPartyOAuthPolicy_JudgesTranslatedIPv4ByItsEmbeddedAddress: the
// strict policy refuses the NAT64 well-known prefix whole, because it is in
// the IANA table. Without that table, surfguard decodes the embedded IPv4
// address and judges that instead, as both policies already do for SIIT. So a
// first-party host on an IPv6-only network with DNS64 is reachable through
// NAT64 at its real public address or a fake-IP one, while an embedded private
// address is still refused.
func TestFirstPartyOAuthPolicy_JudgesTranslatedIPv4ByItsEmbeddedAddress(t *testing.T) {
	strict := oauth.DefaultIssuerPolicy()
	firstParty := firstPartyOAuthPolicy()
	cases := []struct {
		addr     string
		admitted bool
	}{
		{"64:ff9b::808:808", true},    // NAT64 of 8.8.8.8
		{"64:ff9b::c612:1", true},     // NAT64 of 198.18.0.1
		{"64:ff9b::a00:1", false},     // NAT64 of 10.0.0.1
		{"64:ff9b::a9fe:a9fe", false}, // NAT64 of 169.254.169.254
		{"64:ff9b::7f00:1", false},    // NAT64 of 127.0.0.1
		{"::ffff:0:a00:1", false},     // SIIT of 10.0.0.1
		{"64:ff9b:1::808:808", false}, // local-use NAT64, refused whole
	}
	for _, tc := range cases {
		addr := netip.MustParseAddr(tc.addr)
		assert.True(t, strict.Blocked(addr), "strict policy must refuse %s", tc.addr)
		assert.Equal(t, !tc.admitted, firstParty.Blocked(addr), "first-party policy on %s", tc.addr)
	}
}

// TestFirstPartyOAuthPolicy_DialGate drives the check surfguard runs as the
// socket connects: the fake-IP address is reachable on 443 only under the
// first-party policy, and the strict policy still refuses it, which is the
// failure #849 reports.
func TestFirstPartyOAuthPolicy_DialGate(t *testing.T) {
	firstParty := firstPartyOAuthPolicy()
	require.NoError(t, firstParty.Control("tcp4", "198.18.0.1:443", nil))
	assert.ErrorIs(t, firstParty.Control("tcp4", "198.18.0.1:80", nil), surfguard.ErrBlocked, "443 only")
	assert.ErrorIs(t, firstParty.Control("tcp4", "10.0.0.1:443", nil), surfguard.ErrBlocked)
	assert.ErrorIs(t, firstParty.Control("tcp4", "169.254.169.254:443", nil), surfguard.ErrBlocked)

	assert.ErrorIs(t, oauth.DefaultIssuerPolicy().Control("tcp4", "198.18.0.1:443", nil), surfguard.ErrBlocked)
}

func TestIsFirstPartyOAuthURL(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"https://app.basecamp.com/oauth/tokens", true},
		{"https://3.basecamp.com/oauth/tokens", true},
		{"https://3.basecampapi.com/.well-known/oauth-protected-resource", true},
		{"https://api.basecamp.com/.well-known/oauth-protected-resource", true},
		{"https://launchpad.37signals.com/authorization/token", true},
		{"https://APP.Basecamp.com/oauth/tokens", true},
		{"https://app.basecamp.com:443/oauth/tokens", true},
		{"https://app.basecamp.com:/oauth/tokens", true},
		{"https://user@app.basecamp.com/oauth/tokens", true},

		{"http://app.basecamp.com/oauth/tokens", false},
		{"https://app.basecamp.com:8443/oauth/tokens", false},
		{"https://app.basecamp.com:0443/oauth/tokens", false},
		{"https://app.basecamp.com@issuer.example/oauth/tokens", false},
		{"https://аpp.basecamp.com/oauth/tokens", false},
		{"https://xn--pp-6kc.basecamp.com/oauth/tokens", false},
		{"https://[::ffff:198.18.0.1]/oauth/tokens", false},
		{"https://[64:ff9b::c612:1]/oauth/tokens", false},
		{"https://app.basecamp.com./oauth/tokens", false},
		{"https://evil.app.basecamp.com/oauth/tokens", false},
		{"https://app.basecamp.com.evil.example/oauth/tokens", false},
		{"https://basecamp.com/oauth/tokens", false},
		{"https://3.basecamp.localhost/oauth/tokens", false},
		{"https://198.18.0.1/oauth/tokens", false},
		{"https://issuer.example/oauth/tokens", false},
	}
	for _, tc := range cases {
		u, err := url.Parse(tc.url)
		require.NoError(t, err)
		assert.Equal(t, tc.want, isFirstPartyOAuthURL(u), tc.url)
	}
}

// TestOAuthTransport_PicksTheDirectTransportByRequestHost: the first-party
// transport carries only first-party URLs, whatever the proxy settings say
// about other requests. A foreign host, including a fake-IP literal or a
// look-alike name, stays on the lane's own transport, and opting out to a
// proxy still sends everything through the proxy.
func TestOAuthTransport_PicksTheDirectTransportByRequestHost(t *testing.T) {
	noProxy := func(*url.URL) (*url.URL, error) { return nil, nil }
	proxy := func(*url.URL) (*url.URL, error) { return url.Parse("http://proxy.corp.example:3128") }

	send := func(t *testing.T, tr *oauthTransport, rawURL string) {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, rawURL, nil)
		require.NoError(t, err)
		_, _ = tr.RoundTrip(req)
	}
	build := func(resolve func(*url.URL) (*url.URL, error), optOut bool) (*oauthTransport, *countingTransport, *countingTransport, *countingTransport) {
		guarded, firstParty, proxied := &countingTransport{}, &countingTransport{}, &countingTransport{}
		return &oauthTransport{
			guarded:    guarded,
			firstParty: firstParty,
			proxied:    proxied,
			resolve:    resolve,
			optOut:     optOut,
			warnf:      func(string, ...any) {},
			warned:     map[string]bool{},
		}, guarded, firstParty, proxied
	}

	t.Run("no proxy", func(t *testing.T) {
		tr, guarded, firstParty, _ := build(noProxy, false)
		send(t, tr, "https://app.basecamp.com/oauth/tokens")
		send(t, tr, "https://launchpad.37signals.com/authorization/token")
		assert.Equal(t, int32(2), firstParty.calls.Load())
		assert.Zero(t, guarded.calls.Load())

		send(t, tr, "https://issuer.example/oauth/tokens")
		send(t, tr, "https://198.18.0.1/oauth/tokens")
		send(t, tr, "https://app.basecamp.com.evil.example/oauth/tokens")
		send(t, tr, "http://app.basecamp.com/oauth/tokens")
		assert.Equal(t, int32(4), guarded.calls.Load())
		assert.Equal(t, int32(2), firstParty.calls.Load())
	})

	t.Run("proxy ignored in protected mode", func(t *testing.T) {
		tr, guarded, firstParty, proxied := build(proxy, false)
		send(t, tr, "https://app.basecamp.com/oauth/tokens")
		send(t, tr, "https://issuer.example/oauth/tokens")
		assert.Equal(t, int32(1), firstParty.calls.Load())
		assert.Equal(t, int32(1), guarded.calls.Load())
		assert.Zero(t, proxied.calls.Load())
	})

	t.Run("opt-out sends first-party traffic through the proxy too", func(t *testing.T) {
		tr, guarded, firstParty, proxied := build(proxy, true)
		send(t, tr, "https://app.basecamp.com/oauth/tokens")
		assert.Equal(t, int32(1), proxied.calls.Load())
		assert.Zero(t, firstParty.calls.Load())
		assert.Zero(t, guarded.calls.Load())
	})
}

// TestFirstPartyRedirectToAForeignHostIsJudgedByTheLanePolicy: a first-party
// endpoint that redirects elsewhere does not carry its allowance along. The
// next hop is chosen by its own URL and lands on the production lane's strict
// transport, which refuses a fake-IP literal with zero dials.
func TestFirstPartyRedirectToAForeignHostIsJudgedByTheLanePolicy(t *testing.T) {
	clearProxyEnv(t)

	m := laneManager(t, "https://3.basecampapi.com")
	client, err := m.bc5Client()
	require.NoError(t, err)
	tr, ok := client.Transport.(*oauthTransport)
	require.True(t, ok)
	require.NotNil(t, tr.firstParty, "the lane must wire the first-party transport")

	firstParty := &countingTransport{resp: func() (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": {"https://198.18.0.1/.well-known/oauth-authorization-server"}},
			Body:       http.NoBody,
		}, nil
	}}
	tr.firstParty = firstParty

	resp, err := doGet(t, client, "https://app.basecamp.com/.well-known/oauth-authorization-server")
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err)
	assert.ErrorIs(t, err, surfguard.ErrBlocked)
	assert.Equal(t, int32(1), firstParty.calls.Load(), "only the first-party hop rides the first-party transport")
}

// TestLanes_InstallTheFirstPartyPolicy drives the first-party transport each
// lane actually builds, not the policy helper, so wiring the wrong policy into
// buildLaneClient fails here. Every case is decided by surfguard's dial-time
// check before connect, so nothing touches the network: a fake-IP address on
// port 80 is refused for its port, which means its address was admitted, and
// loopback and private targets are refused for their address. The local-anchor
// case shows a local base URL's loopback allowance does not reach the
// first-party transport.
func TestLanes_InstallTheFirstPartyPolicy(t *testing.T) {
	clearProxyEnv(t)

	refusal := func(t *testing.T, rt http.RoundTripper, rawURL string) surfguard.Reason {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, rawURL, nil)
		require.NoError(t, err)
		resp, err := rt.RoundTrip(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		var violation *surfguard.Violation
		require.ErrorAs(t, err, &violation, "%s must be refused by the address policy", rawURL)
		return violation.Reason
	}
	check := func(t *testing.T, client *http.Client) {
		t.Helper()
		tr, ok := client.Transport.(*oauthTransport)
		require.True(t, ok)
		assert.Equal(t, surfguard.ReasonPort, refusal(t, tr.firstParty, "https://198.18.0.1:80/oauth/tokens"))
		assert.Equal(t, surfguard.ReasonBlockedAddr, refusal(t, tr.firstParty, "https://127.0.0.1:80/oauth/tokens"))
		assert.Equal(t, surfguard.ReasonBlockedAddr, refusal(t, tr.firstParty, "https://10.0.0.1/oauth/tokens"))
		assert.Equal(t, surfguard.ReasonBlockedAddr, refusal(t, tr.firstParty, "https://169.254.169.254/oauth/tokens"))
	}

	for _, baseURL := range []string{"https://3.basecampapi.com", "http://3.basecamp.localhost:3001"} {
		t.Run(baseURL, func(t *testing.T) {
			m := laneManager(t, baseURL)
			bc5, err := m.bc5Client()
			require.NoError(t, err)
			check(t, bc5)
			lp, err := m.launchpadClient()
			require.NoError(t, err)
			check(t, lp)
		})
	}
}

// TestLanes_FirstPartyTransportVerifiesCertificates pins the premise the
// first-party policy rests on: a connection that lands anywhere but the real
// host fails its TLS handshake before a credential is sent. It drives the
// first-party transport each lane builds against a local server presenting a
// certificate no system root trusts, so a TLSClientConfig that skips
// verification, on that transport or under it, fails here. The policy seam
// admits loopback only so the dial can reach that server. Everything else is
// the lane as buildLaneClient wires it.
func TestLanes_FirstPartyTransportVerifiesCertificates(t *testing.T) {
	clearProxyEnv(t)

	var reached atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
	}))
	t.Cleanup(srv.Close)

	m := laneManager(t, "https://3.basecampapi.com")
	m.firstPartyPolicy = func() surfguard.Policy { return firstPartyOAuthPolicy().AllowLoopback() }

	check := func(t *testing.T, client *http.Client) {
		t.Helper()
		tr, ok := client.Transport.(*oauthTransport)
		require.True(t, ok)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+"/oauth/tokens",
			strings.NewReader("grant_type=refresh_token&refresh_token=secret"))
		require.NoError(t, err)
		resp, err := tr.firstParty.RoundTrip(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		var unverified *tls.CertificateVerificationError
		require.ErrorAs(t, err, &unverified, "the handshake must fail on the certificate, not before the dial")
	}

	bc5, err := m.bc5Client()
	require.NoError(t, err)
	check(t, bc5)
	lp, err := m.launchpadClient()
	require.NoError(t, err)
	check(t, lp)

	assert.Zero(t, reached.Load(), "no request may reach a server whose certificate failed verification")
}

// TestPrivateNetworkAdmits pins what BASECAMP_OAUTH_ALLOW_PRIVATE=1 admits:
// RFC 1918 space, and nothing else the issuer policy refuses: no IPv6 unique
// local space, which holds several clouds' metadata services.
func TestPrivateNetworkAdmits(t *testing.T) {
	for _, a := range []string{"10.20.5.229", "172.16.0.1", "192.168.1.1", "::ffff:10.20.5.229"} {
		assert.True(t, privateNetworkAdmits(netip.MustParseAddr(a)), a)
	}
	for _, a := range []string{
		"127.0.0.1", "169.254.169.254", "100.64.0.1", "fe80::1", "::1",
		"fd00:ec2::254",      // EC2 IPv6 instance metadata
		"fd00:ec2::23",       // EC2 IPv6 DNS
		"fd20:ce::254",       // GCP IPv6 metadata
		"fd00:c1::a9fe:a9fe", // OCI IPv6 metadata
		"fd00::1",
		"192.52.193.1",     // AMT: IANA special use, not private
		"192.31.196.1",     // AS112
		"2001:3::1",        // AMT v6
		"64:ff9b::a14:5e5", // NAT64 of 10.20.5.229
		"8.8.8.8",
	} {
		assert.False(t, privateNetworkAdmits(netip.MustParseAddr(a)), a)
	}
}

// TestBC5Lane_PrivateNetworkOptIn: a beta preview's API host resolves to a
// private address. The opt-in admits private space on the BC5 lane of a
// non-production base URL, and nowhere else.
func TestBC5Lane_PrivateNetworkOptIn(t *testing.T) {
	const preview = "https://main-api.3.bc4-beta.com"

	t.Run("off by default", func(t *testing.T) {
		clearProxyEnv(t)
		assert.False(t, laneManager(t, preview).allowPrivateFor(preview))
	})

	t.Run("on for a non-production base URL", func(t *testing.T) {
		clearProxyEnv(t)
		t.Setenv(oauthAllowPrivateEnv, "1")
		assert.True(t, laneManager(t, preview).allowPrivateFor(preview))
	})

	for _, prod := range []string{"https://3.basecampapi.com", "https://API.basecamp.com.", "https://app.basecamp.com"} {
		t.Run("ignored for "+prod, func(t *testing.T) {
			clearProxyEnv(t)
			t.Setenv(oauthAllowPrivateEnv, "1")
			var warnings []string
			m := laneManager(t, prod)
			m.Warnf = func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }
			assert.False(t, m.allowPrivateFor(prod))
			require.NotEmpty(t, warnings)
			assert.Contains(t, warnings[0], "production base URL")
		})
	}

	t.Run("malformed value is off, with a warning", func(t *testing.T) {
		clearProxyEnv(t)
		t.Setenv(oauthAllowPrivateEnv, "yes")
		var warnings []string
		m := laneManager(t, preview)
		m.Warnf = func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }
		assert.False(t, m.allowPrivateFor(preview))
		require.NotEmpty(t, warnings)
		assert.Contains(t, warnings[0], "is not understood")
	})

	// At the client, every case here is refused before a connection is
	// made, so none depends on the network around the test.
	t.Run("lanes refuse what the opt-in does not admit", func(t *testing.T) {
		clearProxyEnv(t)
		get := func(client *http.Client, target string) error {
			resp, err := doGet(t, client, target)
			if resp != nil {
				_ = resp.Body.Close()
			}
			return err
		}

		m := laneManager(t, preview)
		bc5, err := m.bc5Client()
		require.NoError(t, err)
		assert.ErrorIs(t, get(bc5, "http://10.20.5.229/"), surfguard.ErrBlocked, "off: private refused")

		t.Setenv(oauthAllowPrivateEnv, "1")
		m = laneManager(t, preview)
		bc5, err = m.bc5Client()
		require.NoError(t, err)
		for _, target := range []string{
			"http://169.254.169.254/latest/meta-data/",
			"http://[fd00:ec2::254]/latest/meta-data/",
			"http://192.52.193.1/",
			"http://[64:ff9b::a14:5e5]/",
			"http://127.0.0.1/",
		} {
			assert.ErrorIs(t, get(bc5, target), surfguard.ErrBlocked, "on: %s stays refused", target)
		}

		lp, err := m.launchpadClient()
		require.NoError(t, err)
		assert.ErrorIs(t, get(lp, "http://10.20.5.229/"), surfguard.ErrBlocked, "the Launchpad lane never takes the opt-in")
	})
}

// TestPrivateNetworkControl: the opted-in lane's dial check lets a private
// address through and still refuses the rest, including on a lane whose
// local anchor admits loopback.
func TestPrivateNetworkControl(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv(oauthAllowPrivateEnv, "1")
	m := laneManager(t, "https://main-api.3.bc4-beta.com")
	bc5, err := m.bc5Client()
	require.NoError(t, err)
	_, ok := bc5.Transport.(*oauthTransport).guarded.(privateNetworkRoundTripper)
	require.True(t, ok, "an opted-in BC5 lane rides the private-network transport")

	policy, err := oauthEndpointPolicy("https://main-api.3.bc4-beta.com", "base URL")
	require.NoError(t, err)
	check := privateNetworkControl(policy)
	dial := func(network, address string) error { return check(context.Background(), network, address, nil) }

	assert.NoError(t, dial("tcp4", "10.20.5.229:443"))
	assert.ErrorIs(t, dial("tcp6", "[fd00::1]:443"), surfguard.ErrBlocked, "no IPv6 unique local space")
	assert.ErrorIs(t, dial("tcp6", "[fd20:ce::254]:80"), surfguard.ErrBlocked, "GCP metadata")
	assert.NoError(t, dial("tcp4", "8.8.8.8:443"), "public addresses keep the lane's verdict")
	for _, a := range []string{"169.254.169.254:80", "192.52.193.1:443", "127.0.0.1:443"} {
		assert.ErrorIs(t, dial("tcp4", a), surfguard.ErrBlocked, a)
	}
	assert.ErrorIs(t, dial("tcp6", "[fd00:ec2::254]:80"), surfguard.ErrBlocked)
	assert.ErrorIs(t, dial("tcp6", "[64:ff9b::a14:5e5]:443"), surfguard.ErrBlocked)
	assert.ErrorIs(t, dial("udp", "10.20.5.229:443"), surfguard.ErrBlocked, "the network gate still applies")
}

// TestPrivateBaseURLHint: a failed discovery against a base URL that resolves
// to a private address names the opt-in; one that is public, loopback,
// metadata, special use, or already opted in does not.
func TestPrivateBaseURLHint(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		origin string
		optIn  string
		want   bool
	}{
		{"https://10.20.5.229", "", true},
		{"https://[fd00::1]", "", false},
		{"https://10.20.5.229", "1", false},
		{"https://127.0.0.2", "", false},
		{"https://169.254.169.254", "", false},
		{"https://[fd00:ec2::254]", "", false},
		{"https://192.52.193.1", "", false},
		{"https://8.8.8.8", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.origin+" opt-in="+tc.optIn, func(t *testing.T) {
			clearProxyEnv(t)
			t.Setenv(oauthAllowPrivateEnv, tc.optIn)
			m := laneManager(t, tc.origin)
			hint := m.privateBaseURLHint(ctx, tc.origin)
			if tc.want {
				assert.Contains(t, hint, oauthAllowPrivateEnv+"=1")
			} else {
				assert.Empty(t, hint)
			}
		})
	}
}

// TestPrivateNetworkTransport_RefusesLegacyNumericHosts: the opted-in lane's
// dialer does not canonicalize numeric spellings as surfguard's does, so
// they are refused before it runs.
func TestPrivateNetworkTransport_RefusesLegacyNumericHosts(t *testing.T) {
	for _, h := range []string{"0x0a1405e5", "012.024.5.229", "167036389", "10.0x14.5.229", "0X0A1405E5", "0x"} {
		assert.True(t, isLegacyNumericHost(h), h)
	}
	for _, h := range []string{"10.20.5.229", "fd00::1", "main-api.3.bc4-beta.com", "cafe", "cafe.beef", "example.com", "a..b", ""} {
		assert.False(t, isLegacyNumericHost(h), h)
	}

	clearProxyEnv(t)
	t.Setenv(oauthAllowPrivateEnv, "1")
	m := laneManager(t, "https://main-api.3.bc4-beta.com")
	bc5, err := m.bc5Client()
	require.NoError(t, err)
	resp, err := doGet(t, bc5, "http://0x0a1405e5/")
	if resp != nil {
		_ = resp.Body.Close()
	}
	assert.ErrorIs(t, err, surfguard.ErrBlocked)
}

// TestPrivateNetworkRoundTripper_RefusesMalformedURLs: the opted-in lane
// refuses a malformed URL before dialing, as surfguard's RoundTripper does.
// Each URL is built by hand so net/url's own parsing cannot refuse it first.
func TestPrivateNetworkRoundTripper_RefusesMalformedURLs(t *testing.T) {
	policy, err := oauthEndpointPolicy("https://main-api.3.bc4-beta.com", "base URL")
	require.NoError(t, err)
	rt := privateNetworkTransport(policy, privateScope("https://main-api.3.bc4-beta.com")).(privateNetworkRoundTripper)

	for _, u := range []*url.URL{
		{Scheme: "ftp", Host: "main.3.bc4-beta.com"},
		{Scheme: "http", Host: "10.20.5.229"},
		{Scheme: "http", Host: "[example.com]"},
		{Scheme: "http", Host: "\u24dbocalhost"}, // IDNA-normalizes to localhost
		{Scheme: "http", Host: ""},
	} {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://placeholder/", nil)
		require.NoError(t, err)
		req.URL = u
		_, err = rt.RoundTrip(req)
		assert.ErrorIs(t, err, surfguard.ErrBlocked, "%q", u.Host)
	}
}

// TestNoLookup_ShapeOnly: under noLookup, CheckURL never resolves a name: a
// well-formed one comes back unresolvable rather than judged.
func TestNoLookup_ShapeOnly(t *testing.T) {
	err := surfguard.Policy{}.WithResolver(noLookup{}).CheckURL(context.Background(), "https://main-api.3.bc4-beta.com/")
	assert.ErrorIs(t, err, surfguard.ErrUnresolvable)
	assert.NotErrorIs(t, err, surfguard.ErrBlocked)
}

// TestPrivateScope: an opted-in lane reaches a private address only for the
// base URL's host and hosts under its parent domain.
func TestPrivateScope(t *testing.T) {
	in := privateScope("https://main-api.3.bc4-beta.com")
	for _, h := range []string{"main-api.3.bc4-beta.com", "main.3.bc4-beta.com", "MAIN.3.bc4-beta.com.", "pr-1-p01.3.bc4-beta.com"} {
		assert.True(t, in(h), h)
	}
	for _, h := range []string{"bc4-beta.com", "evil3.bc4-beta.com", "intranet.37signals.internal", "10.20.5.229", "3.bc4-beta.com.evil.com"} {
		assert.False(t, in(h), h)
	}

	short := privateScope("https://api.internal")
	assert.True(t, short("api.internal"))
	assert.False(t, short("db.internal"), "a single-label parent admits only the host itself")

	for anchor, other := range map[string]string{
		"https://customer.co.uk":    "probe.attacker.co.uk",
		"https://someone.github.io": "attacker.github.io",
	} {
		in := privateScope(anchor)
		assert.True(t, in(strings.TrimPrefix(anchor, "https://")), anchor)
		assert.False(t, in(other), "a public-suffix parent (%s) admits only the host itself", anchor)
	}

	literal := privateScope("https://10.20.5.229")
	assert.True(t, literal("10.20.5.229"))
	assert.False(t, literal("10.20.5.230"))
}

// TestBC5Lane_PrivateOutOfScopeIsRefused: with the opt-in on, a private
// address under a host outside the base URL's domain (where a discovery
// document or redirect might point) is refused before any dial.
func TestBC5Lane_PrivateOutOfScopeIsRefused(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv(oauthAllowPrivateEnv, "1")
	m := laneManager(t, "https://main-api.3.bc4-beta.com")
	bc5, err := m.bc5Client()
	require.NoError(t, err)
	resp, err := doGet(t, bc5, "http://10.20.5.229/")
	if resp != nil {
		_ = resp.Body.Close()
	}
	assert.ErrorIs(t, err, surfguard.ErrBlocked, "an address literal outside the base URL's domain keeps the strict policy")
}

// TestBC5Lane_PrivateNeedsHTTPS: with the opt-in on, an in-scope host reached
// over plain HTTP keeps the strict policy: no certificate vouches for it.
func TestBC5Lane_PrivateNeedsHTTPS(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv(oauthAllowPrivateEnv, "1")
	policy, err := oauthEndpointPolicy("https://main-api.3.bc4-beta.com", "base URL")
	require.NoError(t, err)
	// The scope admits the literal, so only the scheme decides.
	rt := privateNetworkTransport(policy, func(string) bool { return true }).(privateNetworkRoundTripper)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://10.20.5.229:8080/action", nil)
	require.NoError(t, err)
	_, err = rt.RoundTrip(req)
	assert.ErrorIs(t, err, surfguard.ErrBlocked)
}

// sentinelRoundTripper records that a request reached it and answers with a
// fixed error, standing in for the strict transport.
type sentinelRoundTripper struct{ hits *atomic.Int32 }

var errSentinel = errors.New("strict transport")

func (s sentinelRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	s.hits.Add(1)
	return nil, errSentinel
}

// TestPrivateNetworkRoundTripper_Routing exercises the in-scope HTTPS path
// itself, with the strict transport replaced by a sentinel so each case shows
// which path it took. None makes a connection.
func TestPrivateNetworkRoundTripper_Routing(t *testing.T) {
	policy, err := oauthEndpointPolicy("https://main-api.3.bc4-beta.com", "base URL")
	require.NoError(t, err)
	newRT := func(inScope func(string) bool) (privateNetworkRoundTripper, *atomic.Int32) {
		var hits atomic.Int32
		rt := privateNetworkTransport(policy, inScope).(privateNetworkRoundTripper)
		rt.strict = sentinelRoundTripper{&hits}
		return rt, &hits
	}
	do := func(rt privateNetworkRoundTripper, ctx context.Context, u *url.URL) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://placeholder/", nil)
		require.NoError(t, err)
		req.URL = u
		_, err = rt.RoundTrip(req)
		return err
	}
	all := func(string) bool { return true }

	t.Run("malformed and numeric HTTPS hosts are refused on the private path", func(t *testing.T) {
		rt, hits := newRT(all)
		// A refusal comes before any dial; the deadline only makes a
		// regression fail quickly instead of waiting on the network.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		for _, host := range []string{"0x0a1405e5", "012.024.5.229", "[example.com]", "ⓛocalhost", ""} {
			err := do(rt, ctx, &url.URL{Scheme: "https", Host: host})
			assert.ErrorIs(t, err, surfguard.ErrBlocked, "%q", host)
		}
		assert.Zero(t, hits.Load(), "every case was judged on the private path")
	})

	t.Run("a well-formed in-scope HTTPS host goes to the private transport", func(t *testing.T) {
		rt, hits := newRT(all)
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // the transport gives up before dialing
		err := do(rt, ctx, &url.URL{Scheme: "https", Host: "10.20.5.229", Path: "/"})
		assert.ErrorIs(t, err, context.Canceled)
		assert.NotErrorIs(t, err, surfguard.ErrBlocked)
		assert.Zero(t, hits.Load())
	})

	t.Run("out of scope or plain HTTP goes to the strict transport", func(t *testing.T) {
		rt, hits := newRT(privateScope("https://main-api.3.bc4-beta.com"))
		assert.ErrorIs(t, do(rt, context.Background(), &url.URL{Scheme: "https", Host: "intranet.example.com"}), errSentinel)
		assert.ErrorIs(t, do(rt, context.Background(), &url.URL{Scheme: "http", Host: "main.3.bc4-beta.com"}), errSentinel)
		assert.Equal(t, int32(2), hits.Load())
	})
}

type captureTransport struct {
	req *http.Request
}

func (c *captureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	c.req = req
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
}

func TestOAuthTransport_UserAgent(t *testing.T) {
	noProxy := func(*url.URL) (*url.URL, error) { return nil, nil }
	proxy := func(*url.URL) (*url.URL, error) { return url.Parse("http://proxy.corp.example:3128") }

	newTransport := func(resolve func(*url.URL) (*url.URL, error), optOut bool) (*oauthTransport, *captureTransport, *captureTransport) {
		direct, proxied := &captureTransport{}, &captureTransport{}
		return &oauthTransport{
			guarded:    direct,
			firstParty: direct,
			proxied:    proxied,
			resolve:    resolve,
			optOut:     optOut,
			warnf:      func(string, ...any) {},
			warned:     map[string]bool{},
		}, direct, proxied
	}

	t.Run("direct egress sets version.UserAgent() without mutating caller request", func(t *testing.T) {
		tr, direct, _ := newTransport(noProxy, false)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://app.basecamp.com/oauth/tokens", nil)
		require.NoError(t, err)

		resp, err := tr.RoundTrip(req)
		require.NoError(t, err)
		_ = resp.Body.Close()

		require.NotNil(t, direct.req)
		assert.NotSame(t, req, direct.req)
		assert.Equal(t, version.UserAgent(), direct.req.Header.Get("User-Agent"))
		assert.Empty(t, req.Header.Values("User-Agent"), "caller request header must not be mutated")
	})

	t.Run("proxied opt-out egress sets version.UserAgent()", func(t *testing.T) {
		tr, _, proxied := newTransport(proxy, true)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://app.basecamp.com/oauth/tokens", nil)
		require.NoError(t, err)

		resp, err := tr.RoundTrip(req)
		require.NoError(t, err)
		_ = resp.Body.Close()

		require.NotNil(t, proxied.req)
		assert.Equal(t, version.UserAgent(), proxied.req.Header.Get("User-Agent"))
	})

	t.Run("nil request header sets version.UserAgent() without panicking", func(t *testing.T) {
		tr, direct, _ := newTransport(noProxy, false)
		u, err := url.Parse("https://app.basecamp.com/oauth/tokens")
		require.NoError(t, err)
		req := &http.Request{Method: http.MethodPost, URL: u}

		resp, err := tr.RoundTrip(req)
		require.NoError(t, err)
		_ = resp.Body.Close()

		require.NotNil(t, direct.req)
		assert.Equal(t, version.UserAgent(), direct.req.Header.Get("User-Agent"))
		assert.Nil(t, req.Header, "caller nil header must stay nil")
	})

	t.Run("explicit custom User-Agent passes through without cloning", func(t *testing.T) {
		tr, direct, _ := newTransport(noProxy, false)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://app.basecamp.com/oauth/tokens", nil)
		require.NoError(t, err)
		req.Header.Set("User-Agent", "custom/1.0")

		resp, err := tr.RoundTrip(req)
		require.NoError(t, err)
		_ = resp.Body.Close()

		assert.Same(t, req, direct.req)
		assert.Equal(t, "custom/1.0", direct.req.Header.Get("User-Agent"))
	})

	t.Run("explicit empty User-Agent passes through without cloning", func(t *testing.T) {
		tr, direct, _ := newTransport(noProxy, false)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://app.basecamp.com/oauth/tokens", nil)
		require.NoError(t, err)
		req.Header.Set("User-Agent", "")

		resp, err := tr.RoundTrip(req)
		require.NoError(t, err)
		_ = resp.Body.Close()

		assert.Same(t, req, direct.req)
		assert.Equal(t, []string{""}, direct.req.Header.Values("User-Agent"))
	})
}

func TestOAuthLanes_SendUserAgent(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("BASECAMP_TOKEN", "")

	var mu sync.Mutex
	seen := map[string][]string{}
	record := func(flow, ua string) {
		mu.Lock()
		seen[flow] = append(seen[flow], ua)
		mu.Unlock()
	}

	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-protected-resource", func(w http.ResponseWriter, r *http.Request) {
		record("discovery:resource", r.Header.Get("User-Agent"))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"resource":%q,"authorization_servers":[%q]}`, srv.URL, srv.URL)
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		record("discovery:as", r.Header.Get("User-Agent"))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{
			"issuer":%q,
			"token_endpoint":%q,
			"device_authorization_endpoint":%q,
			"revocation_endpoint":%q,
			"revocation_endpoint_auth_methods_supported":["none","client_secret_post"],
			"grant_types_supported":["urn:ietf:params:oauth:grant-type:device_code","refresh_token"]
		}`, srv.URL, srv.URL+"/oauth/token", srv.URL+"/oauth/device", srv.URL+"/oauth/revocations")
	})
	mux.HandleFunc("/oauth/device", func(w http.ResponseWriter, r *http.Request) {
		record("device:auth", r.Header.Get("User-Agent"))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"device_code":"dc-1","user_code":"ABCD-EFGH","verification_uri":%q,"expires_in":600,"interval":1}`, srv.URL+"/verify")
	})
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		grantType := r.PostForm.Get("grant_type")
		record("bc5:token:"+grantType, r.Header.Get("User-Agent"))
		w.Header().Set("Content-Type", "application/json")
		if grantType == "client_credentials" {
			fmt.Fprint(w, `{"access_token":"tok-1","token_type":"bearer","expires_in":3600,"scope":"full"}`)
			return
		}
		fmt.Fprint(w, `{"access_token":"tok-1","refresh_token":"ref-1","token_type":"bearer","expires_in":3600,"scope":"full"}`)
	})
	mux.HandleFunc("/oauth/revocations", func(w http.ResponseWriter, r *http.Request) {
		record("bc5:revoke", r.Header.Get("User-Agent"))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{}`)
	})
	mux.HandleFunc("/authorization/token", func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		kind := r.PostForm.Get("type")
		if kind == "" {
			kind = r.PostForm.Get("grant_type")
		}
		record("launchpad:token:"+kind, r.Header.Get("User-Agent"))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"lp-tok","refresh_token":"lp-ref","expires_in":3600}`)
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	t.Setenv("BASECAMP_LAUNCHPAD_URL", srv.URL)
	t.Setenv("BASECAMP_OAUTH_CLIENT_ID", "lp-cid")
	t.Setenv("BASECAMP_OAUTH_CLIENT_SECRET", "lp-csec")

	cfg := config.Default()
	cfg.BaseURL = srv.URL
	m := NewManager(cfg, nil)
	m.SetStore(newTestStore(t, t.TempDir()))
	ctx := context.Background()

	// 1. Discovery (both hops)
	disc, err := m.discoverOAuth(ctx, func(string) {})
	require.NoError(t, err)

	// 2. Device authorization + token poll
	_, err = m.loginDevice(ctx, m.credentialKey(), disc.config, &LoginOptions{
		NoBrowser: true,
		Logger:    func(string) {},
		deviceOptions: []oauth.DeviceOption{
			oauth.WithDeviceSleep(func(context.Context, time.Duration) error { return nil }),
		},
	})
	require.NoError(t, err)

	// 3. BC5 refresh
	require.NoError(t, m.Refresh(ctx))

	// 4. Revocation (metadata GET + RFC 7009 token POST)
	creds, err := m.store.Load(m.credentialKey())
	require.NoError(t, err)
	require.NoError(t, m.Revoke(ctx, creds))

	// 5. Agent self-token mint
	require.NoError(t, m.store.Save(m.credentialKey(), agentCredential(srv.URL+"/oauth/token", time.Now().Add(-time.Minute))))
	_, err = m.AccessToken(ctx)
	require.NoError(t, err)

	// 6. Launchpad code exchange
	lpCfg := &oauth.Config{TokenEndpoint: srv.URL + "/authorization/token"}
	_, err = m.exchangeCode(ctx, lpCfg, "code-1", &ClientCredentials{ClientID: "lp-cid", ClientSecret: "lp-csec"}, &LoginOptions{RedirectURI: "http://localhost/cb"})
	require.NoError(t, err)

	// 7. Launchpad refresh
	require.NoError(t, m.store.Save(m.credentialKey(), &Credentials{
		AccessToken:   "lp-old",
		RefreshToken:  "lp-ref",
		OAuthType:     oauthTypeLaunchpad,
		TokenEndpoint: srv.URL + "/authorization/token",
		ExpiresAt:     time.Now().Add(-time.Minute).Unix(),
	}))
	require.NoError(t, m.Refresh(ctx))

	want := version.UserAgent()
	expectedFlows := []string{
		"discovery:resource",
		"discovery:as",
		"device:auth",
		"bc5:token:urn:ietf:params:oauth:grant-type:device_code",
		"bc5:token:refresh_token",
		"bc5:revoke",
		"bc5:token:client_credentials",
		"launchpad:token:web_server",
		"launchpad:token:refresh",
	}
	for _, flow := range expectedFlows {
		uas := seen[flow]
		require.NotEmpty(t, uas, "expected flow %q to be exercised", flow)
		for _, ua := range uas {
			assert.Equal(t, want, ua, "flow %q sent wrong User-Agent", flow)
		}
	}
	assert.GreaterOrEqual(t, len(seen["discovery:as"]), 2, "expected AS metadata GET for both discovery and revocation")
}
