package commands

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/auth"
	"github.com/basecamp/basecamp-cli/internal/config"
	"github.com/basecamp/basecamp-cli/internal/connector/setup"
)

// A 401 for the fresh token too is Basecamp's answer: the bot is signed out.
func TestABotUsers401ForAFreshTokenIsTheAnswer(t *testing.T) {
	bc := newBotBasecamp(t)
	bc.answerMe(func(string) int { return http.StatusUnauthorized })

	assert.True(t, confirmCredentialRefused(t.Context(), bc.app(t), setup.KindBotUser, "bot"))
	assert.Equal(t, []string{"refresh", "me fresh-1"}, bc.asked(), "asked who the fresh token is, not the old one")
}

// A refused refresh deletes the login, so only the read that met it knows
// why; the run's end still does when another read stopped it.
func TestARefusedRefreshIsKeptAfterTheLoginIsGone(t *testing.T) {
	for name, newTokens := range map[string]func(managerTokens) basecamp.TokenProvider{
		"met by admission or the handoff": func(m managerTokens) basecamp.TokenProvider { return &m },
		"met by the feed or its repair":   func(m managerTokens) basecamp.TokenProvider { return &feedTokens{managerTokens: m} },
	} {
		t.Run(name, func(t *testing.T) {
			bc := newBotBasecamp(t)
			bc.answerRefresh(http.StatusBadRequest, `{"error":"invalid_grant"}`)
			app := bc.app(t)
			creds, err := app.Auth.GetStore().Load("profile:bot")
			require.NoError(t, err)
			creds.ExpiresAt = time.Now().Add(-time.Hour).Unix()
			require.NoError(t, app.Auth.GetStore().Save("profile:bot", creds))
			refusal := &loginRefusal{}
			tokens := newTokens(managerTokens{mgr: app.Auth, refusal: refusal})

			_, err = tokens.AccessToken(t.Context())
			require.Error(t, err)
			require.ErrorIs(t, refusal.get(), auth.ErrLoginRefused)
			first := refusal.get()
			_, err = tokens.AccessToken(t.Context())
			require.Error(t, err)
			require.NotErrorIs(t, err, auth.ErrLoginRefused, "the login is gone, so the next read only finds none")
			assert.Same(t, first, refusal.get())
		})
	}
}

// A 401 that a fresh token clears, an access token turned away before its
// time say, leaves the run going: the bot's login stands.
func TestABotUsers401AFreshTokenClearsRunsOn(t *testing.T) {
	bc := newBotBasecamp(t)
	bc.answerMe(func(token string) int {
		if token == "fresh-1" {
			return http.StatusOK
		}
		return http.StatusUnauthorized
	})

	assert.False(t, confirmCredentialRefused(t.Context(), bc.app(t), setup.KindBotUser, "bot"))
	assert.Equal(t, []string{"refresh", "me fresh-1"}, bc.asked())
}

// A refresh the token endpoint refuses, met by the confirm itself, is
// Basecamp's answer, and nothing more is asked.
func TestABotUsersRefreshRefusedWhileConfirmingIsTheAnswer(t *testing.T) {
	bc := newBotBasecamp(t)
	bc.answerRefresh(http.StatusBadRequest, `{"error":"invalid_grant"}`)

	assert.True(t, confirmCredentialRefused(t.Context(), bc.app(t), setup.KindBotUser, "bot"))
	assert.Equal(t, []string{"refresh"}, bc.asked())
}

// A refresh that is rate-limited or meets a server fault says nothing about
// the login: the confirm answers no, and nothing is asked of a token it
// could not renew.
func TestABotUsersRefreshThatCanPassDoesNotStopTheRun(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		bc := newBotBasecamp(t)
		bc.answerRefresh(status, `{"error":"temporarily_unavailable"}`)
		bc.answerMe(func(string) int { return http.StatusUnauthorized })

		assert.False(t, confirmCredentialRefused(t.Context(), bc.app(t), setup.KindBotUser, "bot"), status)
		assert.Equal(t, []string{"refresh"}, bc.asked(), status)
	}
}

func TestRepeatedUnauthorizedReadsDuringARefreshHoldDoNotSignOut(t *testing.T) {
	bc := newBotBasecamp(t)
	bc.answerRefresh(http.StatusTooManyRequests, `{"error":"temporarily_unavailable"}`)
	bc.answerMe(func(string) int { return http.StatusUnauthorized })
	app := bc.app(t)
	for range 2 {
		assert.False(t, confirmCredentialRefused(t.Context(), app, setup.KindBotUser, "bot"))
	}
	assert.Equal(t, []string{"refresh"}, bc.asked(), "a held refresh must not probe the old token or refresh twice")
}

func TestALocalRefreshPreflightFailureDoesNotProveRevocation(t *testing.T) {
	bc := newBotBasecamp(t)
	bc.answerMe(func(string) int { return http.StatusUnauthorized })
	app := bc.app(t)
	creds, err := app.Auth.GetStore().Load("profile:bot")
	require.NoError(t, err)
	creds.TokenEndpoint = "ftp://invalid.example/tokens"
	require.Error(t, app.Auth.RefreshRefusal(creds))
	require.NoError(t, app.Auth.GetStore().Save("profile:bot", creds))
	assert.False(t, confirmCredentialRefused(t.Context(), app, setup.KindBotUser, "bot"))
	assert.Empty(t, bc.asked(), "a configuration fault is not proof from the old token")
}

// A bot login stored from a bare token has no refresh to try; the token it
// has is the only one it will ever have, so a 401 for it is the answer.
func TestABotLoginWithNoRefreshIsAskedAboutWithItsOwnToken(t *testing.T) {
	bc := newBotBasecamp(t)
	bc.answerMe(func(string) int { return http.StatusUnauthorized })
	app := bc.app(t)
	creds, err := app.Auth.GetStore().Load("profile:bot")
	require.NoError(t, err)
	creds.RefreshToken, creds.ExpiresAt = "", 0
	require.NoError(t, app.Auth.GetStore().Save("profile:bot", creds))

	assert.True(t, confirmCredentialRefused(t.Context(), app, setup.KindBotUser, "bot"))
	assert.Equal(t, []string{"me old-tok"}, bc.asked())
}

// botBasecamp is a Basecamp that a bot user's profile refreshes against and
// reads who it is from, recording what it was asked.
type botBasecamp struct {
	srv           *httptest.Server
	mu            sync.Mutex
	log           []string
	refreshStatus int
	refreshBody   string
	refreshes     int
	me            func(token string) int
}

func newBotBasecamp(t *testing.T) *botBasecamp {
	t.Helper()
	bc := &botBasecamp{refreshStatus: http.StatusOK, me: func(string) int { return http.StatusOK }}
	bc.srv = httptest.NewServer(http.HandlerFunc(bc.serve))
	t.Cleanup(bc.srv.Close)
	return bc
}

func (bc *botBasecamp) serve(w http.ResponseWriter, r *http.Request) {
	bc.mu.Lock()
	defer bc.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/oauth/tokens":
		bc.log = append(bc.log, "refresh")
		if bc.refreshStatus != http.StatusOK {
			w.WriteHeader(bc.refreshStatus)
			fmt.Fprint(w, bc.refreshBody)
			return
		}
		bc.refreshes++
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": fmt.Sprintf("fresh-%d", bc.refreshes), "refresh_token": "ref-next", "expires_in": 3600,
		})
	case "/555/my/profile.json":
		token := r.Header.Get("Authorization")[len("Bearer "):]
		bc.log = append(bc.log, "me "+token)
		status := bc.me(token)
		w.WriteHeader(status)
		if status == http.StatusOK {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 777, "name": "Triage Bot"})
		}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (bc *botBasecamp) answerRefresh(status int, body string) {
	bc.mu.Lock()
	defer bc.mu.Unlock()
	bc.refreshStatus, bc.refreshBody = status, body
}

func (bc *botBasecamp) answerMe(status func(token string) int) {
	bc.mu.Lock()
	defer bc.mu.Unlock()
	bc.me = status
}

func (bc *botBasecamp) asked() []string {
	bc.mu.Lock()
	defer bc.mu.Unlock()
	return append([]string(nil), bc.log...)
}

// app is an App whose profile "bot", bound to account 555, holds a bot
// user's BC5 login that refreshes against bc, with an access token still
// inside its lifetime.
func (bc *botBasecamp) app(t *testing.T) *appctx.App {
	t.Helper()
	t.Setenv("BASECAMP_NO_KEYRING", "1")
	t.Setenv("BASECAMP_TOKEN", "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	cfg := &config.Config{
		BaseURL: bc.srv.URL, ActiveProfile: "bot", Sources: map[string]string{},
		Profiles: map[string]*config.ProfileConfig{"bot": {BaseURL: bc.srv.URL, AccountID: "555"}},
	}
	mgr := auth.NewManager(cfg, bc.srv.Client())
	store := auth.NewStore(config.GlobalConfigDir())
	mgr.SetStore(store)
	require.NoError(t, store.Save("profile:bot", &auth.Credentials{
		AccessToken:   "old-tok",
		RefreshToken:  "old-ref",
		OAuthType:     "bc5",
		TokenEndpoint: bc.srv.URL + "/oauth/tokens",
		Scope:         "full",
		ExpiresAt:     time.Now().Add(time.Hour).Unix(),
	}))
	return &appctx.App{
		Config: cfg,
		Auth:   mgr,
		SDK:    basecamp.NewClient(&basecamp.Config{BaseURL: bc.srv.URL}, mgr),
	}
}
