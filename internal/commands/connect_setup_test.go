//go:build unix

package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/auth"
	"github.com/basecamp/basecamp-cli/internal/config"
	"github.com/basecamp/basecamp-cli/internal/connector/admission"
	"github.com/basecamp/basecamp-cli/internal/connector/setup"
	"github.com/basecamp/basecamp-cli/internal/output"
)

const (
	setupAgentPerson    int64 = 52007412
	setupOperatorPerson int64 = 26909558
	setupBotPerson      int64 = 51177542
	setupBotIdentity    int64 = 4242
	setupProject        int64 = 48699913
	setupProject2       int64 = 48699914
	setupClientPerson   int64 = 1003
	setupPeerAgent      int64 = 1006

	// Tokens the mock server tells apart. None is shaped like a real one.
	setupAgentToken    = "minted"
	setupOperatorToken = "operator-token"
	setupBotToken      = "bot-token"
	setupTicket        = "not-a-real-ticket"
)

// connectSetupServer is Basecamp for connect setup: the connection ceremony, and
// the account reads setup makes, answered per bearer.
type connectSetupServer struct {
	srv *httptest.Server

	mu      sync.Mutex
	intakes int
	paths   []string

	// agentID is who the agent's token reads back as.
	agentID int64
	// refuseAgentReads answers the project reads with 403 for an Agent token,
	// as bc3 does today.
	refuseAgentReads bool
	// refusePeople answers the people read with 403.
	refusePeople bool
	// agentAsUser answers the agent's identity read as a person, not an Agent.
	agentAsUser bool
	// grantScope is the scope the connection hands over; "" means full.
	grantScope string
	// duringMint runs when the stream ticket is minted, between setup's
	// identity read and its write, as another process's change would land.
	duringMint func()
	// mintFailure, when set, answers the stream ticket mint.
	mintFailure func(w http.ResponseWriter)
	// bodies answers a GET of a path not otherwise served, by path.
	bodies map[string]any
	// boss is who the agent works for, in its own profile; nil for a plain
	// agent, or a Basecamp that does not say.
	boss map[string]any
	// agentProjects is what the agent's project list answers.
	agentProjects []map[string]any
	// refuseSecret answers every mint with invalid_client, as Basecamp does
	// for a connection disconnected or replaced by a newer approval.
	refuseSecret bool
	// rateLimitMints answers every mint with a 429 asking for an hour.
	rateLimitMints bool
	// mints counts the agent token mints.
	mints int
	// connectionSecret is the secret a connection hands over; "" means
	// fakeConnectSecret, shaped like the agent client's own.
	connectionSecret string
}

func startConnectSetupServer(t *testing.T) *connectSetupServer {
	t.Helper()
	s := &connectSetupServer{agentID: setupAgentPerson}
	mux := http.NewServeMux()
	bearer := func(r *http.Request) string { return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") }
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		require.NoError(t, json.NewEncoder(w).Encode(v))
	}

	mux.HandleFunc("/oauth/agent_connections", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		s.intakes++
		s.mu.Unlock()
		writeJSON(w, map[string]any{
			"device_code": "dev-code-1", "user_code": "WDJB-MJHT",
			"verification_uri_complete": s.srv.URL + "/connect?user_code=WDJB-MJHT",
			"token_uri":                 s.srv.URL + "/oauth/agent_connection_tokens",
			"expires_in":                600, "interval": 1,
		})
	})
	mux.HandleFunc("/oauth/agent_connection_tokens", func(w http.ResponseWriter, _ *http.Request) {
		scope := s.grantScope
		if scope == "" {
			scope = "full"
		}
		secret := s.connectionSecret
		if secret == "" {
			secret = fakeConnectSecret
		}
		writeJSON(w, map[string]any{"client_id": "agent-client", "client_secret": secret, "account_id": "999", "scope": scope})
	})
	mux.HandleFunc("/oauth/tokens", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		s.mints++
		rateLimited := s.rateLimitMints
		s.mu.Unlock()
		if rateLimited {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if s.refuseSecret {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
			return
		}
		scope := s.grantScope
		if scope == "" {
			scope = "full"
		}
		writeJSON(w, map[string]any{"access_token": setupAgentToken, "token_type": "bearer", "expires_in": 3600, "resource": "urn:bc:agent:42", "scope": scope})
	})
	mux.HandleFunc("/authorization.json", func(w http.ResponseWriter, r *http.Request) {
		if bearer(r) != setupBotToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeJSON(w, map[string]any{
			"identity": map[string]any{"id": setupBotIdentity, "first_name": "Bot", "last_name": "User"},
			"accounts": []map[string]any{{"id": 999, "name": "Acme", "href": s.srv.URL + "/999", "product": "bc3"}},
		})
	})
	mux.HandleFunc("/999/my/profile.json", func(w http.ResponseWriter, r *http.Request) {
		switch bearer(r) {
		case setupAgentToken:
			personable := "Agent"
			if s.agentAsUser {
				personable = "User"
			}
			profile := map[string]any{"id": s.agentID, "name": "Marie Chef", "personable_type": personable}
			if s.boss != nil {
				profile["boss"] = s.boss
			}
			writeJSON(w, profile)
		case setupOperatorToken:
			writeJSON(w, map[string]any{"id": setupOperatorPerson, "name": "Operator", "personable_type": "User", "client": false})
		case setupBotToken:
			writeJSON(w, map[string]any{"id": setupBotPerson, "name": "Bot", "personable_type": "User", "client": false})
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	})
	mux.HandleFunc(fmt.Sprintf("/999/people/%d.json", setupOperatorPerson), func(w http.ResponseWriter, _ *http.Request) {
		if s.refusePeople {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		writeJSON(w, map[string]any{"id": setupOperatorPerson, "name": "Operator", "personable_type": "User", "client": false})
	})
	mux.HandleFunc(fmt.Sprintf("/999/people/%d.json", setupOperatorPerson+1), func(w http.ResponseWriter, r *http.Request) {
		if bearer(r) != setupOperatorToken {
			w.WriteHeader(http.StatusForbidden) // as bc3 refuses an Agent today
			return
		}
		writeJSON(w, map[string]any{"id": setupOperatorPerson + 1, "name": "Colleague", "personable_type": "User", "client": false})
	})
	mux.HandleFunc(fmt.Sprintf("/999/people/%d.json", setupAgentPerson), func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"id": setupAgentPerson, "name": "Marie Chef", "personable_type": "Agent"})
	})
	mux.HandleFunc(fmt.Sprintf("/999/people/%d.json", setupPeerAgent), func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"id": setupPeerAgent, "name": "Peer (agent)", "personable_type": "Agent"})
	})
	mux.HandleFunc(fmt.Sprintf("/999/people/%d.json", setupClientPerson), func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"id": setupClientPerson, "name": "Client", "personable_type": "User", "client": true})
	})
	mux.HandleFunc("/999/events/stream_ticket.json", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if s.duringMint != nil {
			s.duringMint()
		}
		if s.mintFailure != nil {
			s.mintFailure(w)
			return
		}
		writeJSON(w, map[string]any{"ticket": setupTicket, "expires_in": 120, "url": "wss://example.test/cable?ticket=" + setupTicket})
	})
	projectRead := func(w http.ResponseWriter, r *http.Request, body any) {
		if s.refuseAgentReads && bearer(r) == setupAgentToken {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		writeJSON(w, body)
	}
	mux.HandleFunc("/999/projects.json", func(w http.ResponseWriter, r *http.Request) {
		if bearer(r) != setupAgentToken {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		projects := s.agentProjects
		if projects == nil {
			projects = []map[string]any{}
		}
		writeJSON(w, projects)
	})
	mux.HandleFunc(fmt.Sprintf("/999/projects/%d.json", setupProject), func(w http.ResponseWriter, r *http.Request) {
		projectRead(w, r, map[string]any{"id": setupProject, "name": "Connector"})
	})
	mux.HandleFunc(fmt.Sprintf("/999/projects/%d/people.json", setupProject), func(w http.ResponseWriter, r *http.Request) {
		projectRead(w, r, []any{})
	})
	mux.HandleFunc(fmt.Sprintf("/999/projects/%d.json", setupProject2), func(w http.ResponseWriter, r *http.Request) {
		projectRead(w, r, map[string]any{"id": setupProject2, "name": "Launch"})
	})
	mux.HandleFunc(fmt.Sprintf("/999/projects/%d/people.json", setupProject2), func(w http.ResponseWriter, r *http.Request) {
		projectRead(w, r, []any{})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.paths = append(s.paths, r.Method+" "+r.URL.Path)
		body, ok := s.bodies[r.URL.Path]
		s.mu.Unlock()
		if ok && r.Method == http.MethodGet {
			writeJSON(w, body)
			return
		}
		http.NotFound(w, r)
	})

	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

func (s *connectSetupServer) intakeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.intakes
}

// bareSetupApp is an App for connect setup with nothing connected yet: a
// file credential store and the global config under a temp XDG_CONFIG_HOME,
// and the issuer pinned to the mock server.
func bareSetupApp(t *testing.T, s *connectSetupServer, profile string) *appctx.App {
	t.Helper()
	t.Setenv("BASECAMP_NO_KEYRING", "1")
	t.Setenv("BASECAMP_TOKEN", "")
	t.Setenv("BASECAMP_NONINTERACTIVE", "")
	t.Setenv("BASECAMP_OAUTH_ISSUER", s.srv.URL)
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	return newConnectSetupApp(t, s, profile)
}

// connectSetupApp is bareSetupApp with the profile already holding the
// agent's credential when it is "agent": connected the way an operator
// connects it, with `basecamp auth agent connect`.
func connectSetupApp(t *testing.T, s *connectSetupServer, profile string) *appctx.App {
	t.Helper()
	app := bareSetupApp(t, s, profile)
	if profile != "agent" {
		return app
	}
	out, err := runAgentConnect(t, app)
	require.NoError(t, err, out)
	return newConnectSetupApp(t, s, profile)
}

// newConnectSetupApp builds an App over the environment already set, as a second
// invocation of the CLI would: from the global config file on disk.
func newConnectSetupApp(t *testing.T, s *connectSetupServer, profile string) *appctx.App {
	t.Helper()
	cfg, err := config.Load(config.FlagOverrides{})
	require.NoError(t, err)
	cfg.BaseURL = s.srv.URL
	if _, ok := cfg.Profiles[profile]; ok {
		require.NoError(t, cfg.ApplyProfile(profile))
	} else {
		cfg.ActiveProfile = profile
	}
	authMgr := auth.NewManager(cfg, s.srv.Client())
	authMgr.SetStore(auth.NewStore(config.GlobalConfigDir()))
	return &appctx.App{
		Config: cfg,
		Auth:   authMgr,
		Output: output.New(output.Options{Format: output.FormatStyled, Writer: &bytes.Buffer{}}),
	}
}

func runConnectSetupCmd(t *testing.T, app *appctx.App, args ...string) (string, error) {
	t.Helper()
	return runConnectSetupCmdIn(context.Background(), t, app, args...)
}

// runConnectSetupCmdIn runs the command under ctx, which the command tree
// carries itself (cobra's SetContext), so there is no context to pass on.
//
//nolint:contextcheck // the context is handed to the command, not to a call
func runConnectSetupCmdIn(ctx context.Context, t *testing.T, app *appctx.App, args ...string) (string, error) {
	t.Helper()
	cmd := NewConnectCmd()
	cmd.SetArgs(append([]string{"setup"}, args...))
	cmd.SetContext(appctx.WithApp(ctx, app))
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	err := cmd.Execute()
	return out.String(), err
}

// storeConnectProfile registers a profile in the global config and stores a
// person's token under it, as a completed login would have.
func storeConnectProfile(t *testing.T, s *connectSetupServer, name, token string) {
	t.Helper()
	storeConnectProfileScoped(t, s, name, token, "full")
}

func storeConnectProfileScoped(t *testing.T, s *connectSetupServer, name, token, scope string) {
	t.Helper()
	_, err := registerProfile(name, &config.ProfileConfig{BaseURL: s.srv.URL, AccountID: "999", Scope: scope})
	require.NoError(t, err)
	cfg := config.Default()
	cfg.BaseURL = s.srv.URL
	cfg.ActiveProfile = name
	mgr := auth.NewManager(cfg, s.srv.Client())
	mgr.SetStore(auth.NewStore(config.GlobalConfigDir()))
	require.NoError(t, mgr.ImportToken(context.Background(), token, scope, "", "", time.Now().Add(24*time.Hour)))
}

// serveArg serves the test project.
func serveArg() string {
	return fmt.Sprintf("--serve=%d", setupProject)
}

// firstSetup runs a successful first setup of the agent profile.
func firstSetup(t *testing.T, s *connectSetupServer) {
	t.Helper()
	out, err := runConnectSetupCmd(t, connectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupOperatorPerson), serveArg())
	require.NoError(t, err, out)
}

func assertNotWritten(t *testing.T, profile string) {
	t.Helper()
	_, statErr := os.Stat(connectSetupPath(t, profile))
	assert.True(t, os.IsNotExist(statErr), "nothing was written")
}

func connectSetupPath(t *testing.T, profile string) string {
	t.Helper()
	path, err := setup.Path(config.GlobalConfigDir(), profile)
	require.NoError(t, err)
	return path
}

// On a profile connected to the agent, setup leaves a connect.json with a
// served project that admission reads, and passing token, identity and mint
// checks.
func TestConnectSetupOnAConnectedProfile(t *testing.T) {
	s := startConnectSetupServer(t)
	app := connectSetupApp(t, s, "agent")

	out, err := runConnectSetupCmd(t, app,
		"--operator", fmt.Sprint(setupOperatorPerson),
		"--serve", fmt.Sprint(setupProject),
		"--watch-completions", fmt.Sprint(setupProject),
		"--class", fmt.Sprintf("%d=internal", setupProject))
	require.NoError(t, err, out)

	assert.NotContains(t, out, fakeConnectSecret, "the client secret is never echoed")
	assert.NotContains(t, out, setupTicket, "the stream ticket is never echoed")
	assert.NotContains(t, out, "not ready")
	for _, check := range []string{"Token", "Identity", "Operator", "Stream ticket", fmt.Sprintf("Project %d", setupProject)} {
		assert.Contains(t, out, check)
	}

	data, err := os.ReadFile(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	p, err := admission.ParsePolicy(data)
	require.NoError(t, err)
	p.AgentID = setupAgentPerson
	require.NoError(t, p.Validate())
	assert.Equal(t, setupOperatorPerson, p.Trust.OperatorID)
	assert.Equal(t, admission.Project{Class: "internal", WatchCompletions: true}, p.Projects[setupProject])

	f, err := setup.Load(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	assert.Equal(t, setup.Agent{PersonID: setupAgentPerson, Kind: setup.KindAgent}, f.Agent)
	assert.Equal(t, "999", f.AccountID)
	assert.NotContains(t, string(data), fakeConnectSecret, "connect.json holds no credential")

	// A second run uses the connected profile as it is, and keeps what it
	// is not told to change.
	app = newConnectSetupApp(t, s, "agent")
	out, err = runConnectSetupCmd(t, app, "--trust", "operator")
	require.NoError(t, err, out)
	again, err := setup.Load(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	assert.Equal(t, f.Projects, again.Projects)
	assert.Equal(t, f.Trust, again.Trust)
}

// bc3 refuses admission's reads to an Agent identity today. Setup says so
// in words, and fails: a connector that would block every event is not
// ready, and the exit status says so to a script as the output does to a
// person.
func TestConnectSetupNamesTheAgentReadRefusal(t *testing.T) {
	s := startConnectSetupServer(t)
	s.refuseAgentReads = true
	app := connectSetupApp(t, s, "agent")

	out, err := runConnectSetupCmd(t, app, "--operator", fmt.Sprint(setupOperatorPerson), serveArg())
	require.Error(t, err, out)
	var apiErr *output.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, "not_ready", apiErr.Code)
	assert.Contains(t, apiErr.Message, "Agent identity")
	assert.Contains(t, apiErr.Hint, "--expect-identity")
	assert.Contains(t, out, "Agent identity", "the checks are still shown")
	assertNotWritten(t, "agent")
}

func TestConnectSetupWithNoServedProjectIsNotReady(t *testing.T) {
	s := startConnectSetupServer(t)
	out, err := runConnectSetupCmd(t, connectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupOperatorPerson))
	require.Error(t, err, out)
	var apiErr *output.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, "not_ready", apiErr.Code)
}

// Bad input is refused before anything is read or written.
// Copilot on #765: the operator can turn the agent off through the interface
// that turned it on.
//
// An explicit --unserve of the last project produces a valid empty file, and
// the readiness check used to refuse to write it — so the only way to
// withdraw the agent's last authorization was to edit or delete connect.json
// by hand, which is the trust anchor. It is written now, with a warning that
// says plainly what it leaves behind.
func TestConnectSetupCanWithdrawTheLastServedProject(t *testing.T) {
	s := startConnectSetupServer(t)
	firstSetup(t, s)

	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--unserve", fmt.Sprint(setupProject))
	require.NoError(t, err, out)

	f, err := setup.Load(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	assert.Empty(t, f.Projects, "the withdrawal is on disk, not just reported")

	// And the operator is told what they are now left with.
	assert.Contains(t, out, "only its operators' pings reach this agent")

	// A first setup still has to serve something: that is the other question.
	require.NoError(t, os.Remove(connectSetupPath(t, "agent")))
	out, err = runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupOperatorPerson))
	require.Error(t, err, out)
	var apiErr *output.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, codeNotReady, apiErr.Code)
}

func TestConnectSetupRefusesBadInput(t *testing.T) {
	op := fmt.Sprint(setupOperatorPerson)
	wantMessage := map[string]string{
		"operator profile unlogged": "holds no credential",
		"missing operator profile":  "does not exist",
		"no operator":               "who the operator is",
		"expect-identity on agent":  "holds an Agent's credential",
	}
	for name, args := range map[string][]string{
		"class without a served project": {"--operator", op, "--class", fmt.Sprintf("%d=internal", setupProject)},
		"bad trust mode":                 {"--operator", op, "--trust", "domain"},
		"allow under operator trust":     {"--operator", op, "--trust", "operator", "--allow", "7"},
		"malformed serve":                {"--operator", op, "--serve", "not-a-number"},
		"zero serve":                     {"--operator", op, "--serve", "0"},
		"no operator":                    {serveArg()},
		"missing operator profile":       {"--operator-profile", "nobody"},
		"operator profile unlogged":      {"--operator-profile", "unlogged"},
		"expect-identity on agent":       {"--operator", op, "--expect-identity", "4242"},
	} {
		t.Run(name, func(t *testing.T) {
			s := startConnectSetupServer(t)
			connectSetupApp(t, s, "agent")
			_, err := registerProfile("unlogged", &config.ProfileConfig{BaseURL: s.srv.URL, AccountID: "999"})
			require.NoError(t, err)
			out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), args...)
			require.Error(t, err, out)
			assertNotWritten(t, "agent")
			if want, ok := wantMessage[name]; ok {
				assert.Contains(t, err.Error(), want)
			}
		})
	}
}

// Setup does not obtain a credential: a profile without one is refused
// with the command that connects it, and nothing is requested or written.
func TestConnectSetupRefusesAProfileWithNoCredential(t *testing.T) {
	s := startConnectSetupServer(t)
	bareSetupApp(t, s, "agent")
	_, err := registerProfile("agent", &config.ProfileConfig{BaseURL: s.srv.URL, AccountID: "999"})
	require.NoError(t, err)

	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupOperatorPerson), serveArg())
	require.Error(t, err, out)
	var apiErr *output.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, output.CodeAuth, apiErr.Code)
	assert.Contains(t, apiErr.Hint, "basecamp auth agent connect -P agent")
	assert.Zero(t, s.intakeCount(), "setup never starts a connection")
	assertNotWritten(t, "agent")

	out, err = runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupOperatorPerson), "--expect-identity", "4242", serveArg())
	require.Error(t, err, out)
	require.ErrorAs(t, err, &apiErr)
	assert.Contains(t, apiErr.Hint, "basecamp auth login -P agent --expect-identity 4242")
}

// Setup works in the account the agent's profile is bound to: never a
// config-wide default, and an explicit --account naming another account is
// refused rather than preferred.
func TestConnectSetupWorksInTheProfilesOwnAccount(t *testing.T) {
	s := startConnectSetupServer(t)
	connectSetupApp(t, s, "agent")

	app := newConnectSetupApp(t, s, "agent")
	app.Config.AccountID = "1000" // a config-wide default, not the profile's
	app.Config.Sources["account_id"] = string(config.SourceGlobal)
	out, err := runConnectSetupCmd(t, app, "--operator", fmt.Sprint(setupOperatorPerson), serveArg())
	require.NoError(t, err, out)
	f, err := setup.Load(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	assert.Equal(t, "999", f.AccountID)

	app = newConnectSetupApp(t, s, "agent")
	app.Config.AccountID = "1000"
	app.Config.Sources["account_id"] = string(config.SourceFlag)
	out, err = runConnectSetupCmd(t, app, "--trust", "operator")
	require.Error(t, err, out)
	assert.Contains(t, err.Error(), "bound to account 999")
}

// A credential that reads back no person id is not the agent.
func TestConnectSetupRefusesAZeroPersonID(t *testing.T) {
	s := startConnectSetupServer(t)
	connectSetupApp(t, s, "agent")
	s.agentID = 0
	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupOperatorPerson), serveArg())
	require.Error(t, err, out)
	var apiErr *output.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, output.CodeAuth, apiErr.Code)
	assert.Contains(t, apiErr.Message, "no person id")
	assertNotWritten(t, "agent")
}

// Every setting setup writes can be reversed by setup: a class is cleared
// with <project-id>=.
func TestConnectSetupClearsAClass(t *testing.T) {
	s := startConnectSetupServer(t)
	out, err := runConnectSetupCmd(t, connectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupOperatorPerson), serveArg(),
		"--class", fmt.Sprintf("%d=internal", setupProject))
	require.NoError(t, err, out)

	out, err = runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--class", fmt.Sprintf("%d=", setupProject))
	require.NoError(t, err, out)
	f, err := setup.Load(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	assert.Empty(t, f.Projects[setupProject].Class)
}

// Setup never changes the credential: a readiness failure, a wrong agent
// or a scope that is too narrow leaves it as it was, and each reports its
// own code.
func TestConnectSetupNeverChangesTheCredential(t *testing.T) {
	credential := func(t *testing.T) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(config.GlobalConfigDir(), "credentials.json"))
		require.NoError(t, err)
		return string(data)
	}
	for name, tc := range map[string]struct {
		prepare func(s *connectSetupServer)
		code    string
	}{
		"a readiness check fails": {prepare: func(s *connectSetupServer) { s.refuseAgentReads = true }, code: codeNotReady},
		"not an Agent":            {prepare: func(s *connectSetupServer) { s.agentAsUser = true }, code: output.CodeAuth},
		"granted read only":       {prepare: func(s *connectSetupServer) { s.grantScope = "read" }, code: codeNotReady},
	} {
		t.Run(name, func(t *testing.T) {
			s := startConnectSetupServer(t)
			tc.prepare(s)
			connectSetupApp(t, s, "agent")
			before := credential(t)

			out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupOperatorPerson), serveArg())
			require.Error(t, err, out)
			var apiErr *output.Error
			require.ErrorAs(t, err, &apiErr)
			assert.Equal(t, tc.code, apiErr.Code)
			assert.Equal(t, before, credential(t))
			assertNotWritten(t, "agent")
		})
	}
}

func TestConnectSetupRefusesAConnectJSONOthersCanWrite(t *testing.T) {
	s := startConnectSetupServer(t)
	firstSetup(t, s)

	path := connectSetupPath(t, "agent")
	require.NoError(t, os.Chmod(path, 0o666))
	before, err := os.ReadFile(path)
	require.NoError(t, err)

	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--trust", "operator")
	require.Error(t, err, out)
	assert.Contains(t, err.Error(), "not private")
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

// A profile re-pointed at another agent does not inherit the first agent's
// trust and routes.
func TestConnectSetupRefusesADifferentAgentUnderTheSameProfile(t *testing.T) {
	s := startConnectSetupServer(t)
	firstSetup(t, s)
	before, err := os.ReadFile(connectSetupPath(t, "agent"))
	require.NoError(t, err)

	s.agentID = 777
	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"))
	require.Error(t, err, out)
	assert.Contains(t, err.Error(), "person 777")
	var apiErr *output.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, output.CodeAuth, apiErr.Code, "a different agent is a wrong credential")
	after, err := os.ReadFile(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

func TestConnectSetupRefusesAnotherAccountUnderTheSameProfile(t *testing.T) {
	s := startConnectSetupServer(t)
	firstSetup(t, s)
	before, err := os.ReadFile(connectSetupPath(t, "agent"))
	require.NoError(t, err)

	configData, configPath, err := loadGlobalConfigFile()
	require.NoError(t, err)
	globalProfileEntry(configData, "agent")["account_id"] = "1000" // the profile rebound elsewhere
	require.NoError(t, atomicWriteJSON(configPath, configData))

	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"))
	require.Error(t, err, out)
	assert.Contains(t, err.Error(), "set up in account 999")
	after, err := os.ReadFile(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

func TestConnectSetupRefusesTheAgentAsItsOwnOperator(t *testing.T) {
	s := startConnectSetupServer(t)
	out, err := runConnectSetupCmd(t, connectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupAgentPerson), serveArg())
	require.Error(t, err, out)
	assert.Contains(t, err.Error(), "never authorizes", "refused by setup, before the file layer's own refusal")
	assertNotWritten(t, "agent")
}

// The trust anchor is verified before it is recorded: an operator id that
// is a client, or that the agent cannot read, is refused and nothing is
// written.
func TestConnectSetupVerifiesTheOperatorBeforeWriting(t *testing.T) {
	s := startConnectSetupServer(t)
	out, err := runConnectSetupCmd(t, connectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupClientPerson), serveArg())
	require.Error(t, err, out)
	assert.Contains(t, err.Error(), "client")
	assertNotWritten(t, "agent")

	s.refusePeople = true
	out, err = runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupOperatorPerson), serveArg())
	require.Error(t, err, out)
	assert.Contains(t, err.Error(), "cannot be verified")
	assertNotWritten(t, "agent")
}

// The operator named by their own profile is who that credential proves
// they are, read in the agent's account.
func TestConnectSetupResolvesTheOperatorFromTheirProfile(t *testing.T) {
	s := startConnectSetupServer(t)
	s.refusePeople = true // the agent need not read the operator: their own credential did
	connectSetupApp(t, s, "agent")
	storeConnectProfile(t, s, "me", setupOperatorToken)
	app := newConnectSetupApp(t, s, "agent")

	out, err := runConnectSetupCmd(t, app, "--operator-profile", "me", serveArg())
	require.NoError(t, err, out)
	f, err := setup.Load(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	assert.Equal(t, setupOperatorPerson, f.Trust.OperatorID)
	assert.Contains(t, out, `profile "me"`)
}

// A person's login under the agent profile could be the operator's own, so
// the bot-user path is pinned by identity.
func TestConnectSetupOnTheBotUserPath(t *testing.T) {
	s := startConnectSetupServer(t)
	connectSetupApp(t, s, "bot")
	storeConnectProfile(t, s, "bot", setupBotToken)

	_, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "bot"), "--operator", fmt.Sprint(setupOperatorPerson), serveArg())
	require.Error(t, err, "a person's login without --expect-identity could be the operator's own")
	assert.Contains(t, err.Error(), "a person's login, not an Agent's credential")
	assertNotWritten(t, "bot")

	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "bot"), "--operator", fmt.Sprint(setupOperatorPerson), "--expect-identity", "1", serveArg())
	require.Error(t, err, out)
	assert.Contains(t, err.Error(), "not the 1 --expect-identity names")
	assertNotWritten(t, "bot")

	out, err = runConnectSetupCmd(t, newConnectSetupApp(t, s, "bot"),
		"--operator", fmt.Sprint(setupOperatorPerson),
		"--expect-identity", fmt.Sprint(setupBotIdentity),
		serveArg())
	require.NoError(t, err, out)
	assert.NotContains(t, out, setupTicket)
	f, err := setup.Load(connectSetupPath(t, "bot"))
	require.NoError(t, err)
	assert.Equal(t, setup.Agent{PersonID: setupBotPerson, Kind: setup.KindBotUser, IdentityID: setupBotIdentity}, f.Agent)

	// The pinned identity is remembered: a rerun need not restate it.
	out, err = runConnectSetupCmd(t, newConnectSetupApp(t, s, "bot"), "--trust", "operator")
	require.NoError(t, err, out)
}

// A read-only credential cannot reply or acknowledge, so it is not ready.
func TestConnectSetupReadOnlyCredentialIsNotReady(t *testing.T) {
	s := startConnectSetupServer(t)
	connectSetupApp(t, s, "bot")
	storeConnectProfileScoped(t, s, "bot", setupBotToken, "read")

	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "bot"),
		"--operator", fmt.Sprint(setupOperatorPerson), "--expect-identity", fmt.Sprint(setupBotIdentity), serveArg())
	require.Error(t, err, out)
	var apiErr *output.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, "not_ready", apiErr.Code)
	assert.Contains(t, apiErr.Message, `granted "read"`)
}

func TestConnectSetupRefusesExpectIdentityForAnAgent(t *testing.T) {
	s := startConnectSetupServer(t)
	app := connectSetupApp(t, s, "agent")

	// The credential alone says it: an Agent has no identity to pin.
	out, err := runConnectSetupCmd(t, app, "--operator", fmt.Sprint(setupOperatorPerson), "--expect-identity", "4242", serveArg())
	require.Error(t, err, out)
	assert.Contains(t, err.Error(), "holds an Agent's credential")
	assert.Contains(t, err.Error(), "Drop --expect-identity")
	assertNotWritten(t, "agent")

	// And once connect.json says it, the file is what the remediation
	// talks about, since a bot login would not satisfy it either.
	out, err = runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupOperatorPerson), serveArg())
	require.NoError(t, err, out)
	before, err := os.ReadFile(connectSetupPath(t, "agent"))
	require.NoError(t, err)

	out, err = runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--expect-identity", "4242")
	require.Error(t, err, out)
	assert.Contains(t, err.Error(), "connect.json was set up for an Agent")
	assert.Contains(t, err.Error(), "basecamp auth agent connect -P agent")
	after, err := os.ReadFile(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

// Every credential conflict names a command that fixes it.
func TestConnectSetupConflictsNameACommandToRun(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare func(t *testing.T, s *connectSetupServer)
		args    []string
		want    string
	}{
		"no credential": {
			prepare: func(t *testing.T, s *connectSetupServer) {
				_, err := registerProfile("agent", &config.ProfileConfig{BaseURL: s.srv.URL, AccountID: "999"})
				require.NoError(t, err)
			},
			want: "basecamp auth agent connect -P agent",
		},
		"no credential, bot path": {
			prepare: func(t *testing.T, s *connectSetupServer) {
				_, err := registerProfile("agent", &config.ProfileConfig{BaseURL: s.srv.URL, AccountID: "999"})
				require.NoError(t, err)
			},
			args: []string{"--expect-identity", "4242"},
			want: "basecamp auth login -P agent --expect-identity 4242",
		},
		"a person's login with nothing pinning it": {
			prepare: func(t *testing.T, s *connectSetupServer) { storeConnectProfile(t, s, "agent", setupBotToken) },
			want:    "--expect-identity",
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := startConnectSetupServer(t)
			bareSetupApp(t, s, "agent")
			tc.prepare(t, s)
			out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), append(tc.args, "--operator", fmt.Sprint(setupOperatorPerson), serveArg())...)
			require.Error(t, err, out)
			assert.Contains(t, err.Error(), tc.want)
			assertNotWritten(t, "agent")
		})
	}
}

// The operator profile is read under the CLI's own precedence: the
// environment wins over what the profile's entry stores, as it does for the
// agent's own profile.
func TestConnectSetupOperatorProfileFollowsEnvironmentPrecedence(t *testing.T) {
	for name, tc := range map[string]struct {
		stored  string // the operator profile entry's base_url
		env     string // BASECAMP_BASE_URL
		refused bool
	}{
		"stored matches, no environment":     {stored: "server"},
		"environment supplies the match":     {stored: "https://elsewhere.example", env: "server"},
		"environment moves both to the same": {stored: "server", env: "server"},
		"stored differs, no environment":     {stored: "https://elsewhere.example", refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := startConnectSetupServer(t)
			connectSetupApp(t, s, "agent")
			stored := tc.stored
			if stored == "server" {
				stored = s.srv.URL
			}
			_, err := registerProfile("me", &config.ProfileConfig{BaseURL: stored, AccountID: "999", Scope: "full"})
			require.NoError(t, err)
			cfg := config.Default()
			cfg.BaseURL = s.srv.URL
			cfg.ActiveProfile = "me"
			mgr := auth.NewManager(cfg, s.srv.Client())
			mgr.SetStore(auth.NewStore(config.GlobalConfigDir()))
			require.NoError(t, mgr.ImportToken(context.Background(), setupOperatorToken, "full", "", "", time.Now().Add(24*time.Hour)))
			if tc.env != "" {
				t.Setenv("BASECAMP_BASE_URL", s.srv.URL)
			}

			out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator-profile", "me", serveArg())
			if tc.refused {
				require.Error(t, err, out)
				assert.Contains(t, err.Error(), "is on")
				return
			}
			require.NoError(t, err, out)
			f, err := setup.Load(connectSetupPath(t, "agent"))
			require.NoError(t, err)
			assert.Equal(t, setupOperatorPerson, f.Trust.OperatorID)
		})
	}
}

// shortSetupLockWait keeps a test that means to see contention from sitting
// out the production wait to see it: Lock waits for a holder now, and a test
// that inherits that bound measures the clock rather than the refusal
// (Copilot on #771). The bound itself is asserted where it lives, in setup.
func shortSetupLockWait(t *testing.T) {
	t.Helper()
	was := setup.LockWait
	setup.LockWait = 20 * time.Millisecond
	t.Cleanup(func() { setup.LockWait = was })
}

// A profile another setup is working on is busy, not broken.
func TestConnectSetupReportsAnotherSetupAsBusy(t *testing.T) {
	shortSetupLockWait(t)
	s := startConnectSetupServer(t)
	connectSetupApp(t, s, "agent")
	unlock, err := setup.Lock(t.Context(), connectSetupPath(t, "agent"))
	require.NoError(t, err)
	t.Cleanup(unlock)

	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupOperatorPerson), serveArg())
	require.Error(t, err, out)
	var apiErr *output.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, output.CodeBusy, apiErr.Code)
	assert.Contains(t, apiErr.Hint, "Run setup again")
}

// A credential removed while the checks run is an auth failure, not a
// usage error, and nothing is written.
func TestConnectSetupReportsACredentialRemovedMidRunAsAuth(t *testing.T) {
	s := startConnectSetupServer(t)
	connectSetupApp(t, s, "agent")
	s.duringMint = func() {
		cfg := config.Default()
		cfg.ActiveProfile = "agent"
		require.NoError(t, auth.NewStore(config.GlobalConfigDir()).Delete(auth.NewManager(cfg, nil).CredentialKey()))
	}

	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupOperatorPerson), serveArg())
	require.Error(t, err, out)
	var apiErr *output.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, output.CodeAuth, apiErr.Code)
	assert.Contains(t, apiErr.Hint, "basecamp auth agent connect -P agent")
	assertNotWritten(t, "agent")
}

// Machine output carries the result, and neither the client secret nor the
// stream ticket.
func TestConnectSetupJSONOutput(t *testing.T) {
	s := startConnectSetupServer(t)
	firstSetup(t, s)

	app := newConnectSetupApp(t, s, "agent")
	var buf bytes.Buffer
	app.Output = output.New(output.Options{Format: output.FormatJSON, Writer: &buf})
	out, err := runConnectSetupCmd(t, app, "--trust", "operator")
	require.NoError(t, err, out)

	var envelope struct {
		OK   bool `json:"ok"`
		Data struct {
			Ready         bool  `json:"ready"`
			Written       bool  `json:"written"`
			AgentPersonID int64 `json:"agent_person_id"`
			OperatorID    int64 `json:"operator_id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope), buf.String())
	assert.True(t, envelope.OK)
	assert.True(t, envelope.Data.Ready)
	assert.True(t, envelope.Data.Written)
	assert.Equal(t, setupAgentPerson, envelope.Data.AgentPersonID)
	assert.Equal(t, setupOperatorPerson, envelope.Data.OperatorID)
	assert.NotContains(t, buf.String(), setupTicket)
	assert.NotContains(t, buf.String(), fakeConnectSecret)
}

// A credential store that cannot be read is not "no credential": setup must
// not run a new connection over a credential it only failed to load.
func TestConnectSetupRefusesAnUnreadableCredentialStore(t *testing.T) {
	s := startConnectSetupServer(t)
	app := connectSetupApp(t, s, "agent")
	require.NoError(t, os.MkdirAll(config.GlobalConfigDir(), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(config.GlobalConfigDir(), "credentials.json"), []byte("{not json"), 0o600))

	out, err := runConnectSetupCmd(t, app, "--operator", fmt.Sprint(setupOperatorPerson), serveArg())
	require.Error(t, err, out)
	assertNotWritten(t, "agent")
}

// An operator proven by their own profile stays proven: a later run that
// changes only a route keeps it, even though the agent cannot read people.
func TestConnectSetupKeepsARecordedOperatorTheAgentCannotRead(t *testing.T) {
	s := startConnectSetupServer(t)
	s.refusePeople = true
	connectSetupApp(t, s, "agent")
	storeConnectProfile(t, s, "me", setupOperatorToken)

	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator-profile", "me", serveArg())
	require.NoError(t, err, out)

	out, err = runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), serveArg())
	require.NoError(t, err, out)
	assert.Contains(t, out, "could not be re-read")
	f, err := setup.Load(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	assert.Equal(t, setupOperatorPerson, f.Trust.OperatorID)

	// A different id is a new trust anchor, verified as one: here it reads
	// back as a client and is refused.
	s.refusePeople = false
	out, err = runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupClientPerson))
	require.Error(t, err, out)
	assert.Contains(t, err.Error(), "client")
}

// Everyone connect.json trusts is verified before it is written, the
// allowlist included: an id nobody can read, or one that is a client, is
// refused and nothing is written.
func TestConnectSetupVerifiesTheAllowlistBeforeWriting(t *testing.T) {
	for name, id := range map[string]int64{"unknown person": 424242, "client": setupClientPerson, "the agent": setupAgentPerson} {
		t.Run(name, func(t *testing.T) {
			s := startConnectSetupServer(t)
			connectSetupApp(t, s, "agent")
			storeConnectProfile(t, s, "me", setupOperatorToken)

			out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator-profile", "me", "--allow", fmt.Sprint(id), serveArg())
			require.Error(t, err, out)
			assert.Contains(t, err.Error(), fmt.Sprintf("Allowlist %d", id))
			assertNotWritten(t, "agent")
		})
	}

	s := startConnectSetupServer(t)
	connectSetupApp(t, s, "agent")
	storeConnectProfile(t, s, "me", setupOperatorToken)
	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator-profile", "me", "--allow", fmt.Sprint(setupOperatorPerson+1), serveArg())
	require.NoError(t, err, out)
	f, err := setup.Load(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	assert.Equal(t, []int64{setupOperatorPerson + 1}, f.Trust.AllowlistIDs)
}

// Named operators beside the project's members: the same verification, and
// the file says both.
func TestConnectSetupNamesOperatorsAlongsideProjectTrust(t *testing.T) {
	for name, id := range map[string]int64{"unknown person": 424242, "client": setupClientPerson} {
		t.Run(name, func(t *testing.T) {
			s := startConnectSetupServer(t)
			connectSetupApp(t, s, "agent")
			storeConnectProfile(t, s, "me", setupOperatorToken)

			out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator-profile", "me", "--trust", "project", "--allow", fmt.Sprint(id), serveArg())
			require.Error(t, err, out)
			assert.Contains(t, err.Error(), fmt.Sprintf("Allowlist %d", id))
			assertNotWritten(t, "agent")
		})
	}

	s := startConnectSetupServer(t)
	connectSetupApp(t, s, "agent")
	storeConnectProfile(t, s, "me", setupOperatorToken)
	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator-profile", "me", "--trust", "project", "--allow", fmt.Sprint(setupOperatorPerson+1), serveArg())
	require.NoError(t, err, out)
	f, err := setup.Load(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	assert.Equal(t, admission.TrustProject, f.Trust.Mode)
	assert.Equal(t, []int64{setupOperatorPerson + 1}, f.Trust.AllowlistIDs)
}

// --allow-assignments-from-authorized opts the named people in to assigning
// the agent work; =false takes it back, and leaving it out keeps it.
func TestConnectSetupOptsNamedOperatorsInToAssignments(t *testing.T) {
	s := startConnectSetupServer(t)
	connectSetupApp(t, s, "agent")
	storeConnectProfile(t, s, "me", setupOperatorToken)
	run := func(args ...string) *setup.File {
		t.Helper()
		out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), append([]string{"--operator-profile", "me", serveArg()}, args...)...)
		require.NoError(t, err, out)
		f, err := setup.Load(connectSetupPath(t, "agent"))
		require.NoError(t, err)
		return &f
	}

	assert.True(t, run("--allow", fmt.Sprint(setupOperatorPerson+1), "--allow-assignments-from-authorized").Trust.AllowAssignments)
	assert.True(t, run().Trust.AllowAssignments, "kept when not passed")
	assert.False(t, run("--allow-assignments-from-authorized=false").Trust.AllowAssignments)

	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator-profile", "me", "--trust", "operator", "--allow-assignments-from-authorized")
	require.Error(t, err, out, "an opt-in with nobody named is refused")
	f, err := setup.Load(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	assert.False(t, f.Trust.AllowAssignments, "and nothing was written")
	assert.Equal(t, []int64{setupOperatorPerson + 1}, f.Trust.AllowlistIDs)
}

// The scope that decides readiness is the one the credential was granted,
// not the one the profile's configuration names.
func TestConnectSetupReadsTheGrantedScopeNotTheProfiles(t *testing.T) {
	s := startConnectSetupServer(t)
	connectSetupApp(t, s, "bot")
	storeConnectProfile(t, s, "bot", setupBotToken) // configured full
	cfg := config.Default()
	cfg.BaseURL = s.srv.URL
	cfg.ActiveProfile = "bot"
	mgr := auth.NewManager(cfg, s.srv.Client())
	mgr.SetStore(auth.NewStore(config.GlobalConfigDir()))
	require.NoError(t, mgr.ImportToken(context.Background(), setupBotToken, "read", "", "", time.Now().Add(24*time.Hour))) // granted read

	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "bot"),
		"--operator", fmt.Sprint(setupOperatorPerson), "--expect-identity", fmt.Sprint(setupBotIdentity), serveArg())
	require.Error(t, err, out)
	var apiErr *output.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, "not_ready", apiErr.Code)
	assert.Contains(t, apiErr.Message, `"read"`)
}

// The stream ticket is a bearer credential. When the mint fails with a body
// that carries one, as a malformed error response can, that body reaches no
// output: not the checks, not the error, not connect.json.
func TestConnectSetupNeverPrintsATicketFromAFailedMint(t *testing.T) {
	const canary = "CANARY-bearer-ticket-7f3a"
	s := startConnectSetupServer(t)
	s.mintFailure = func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprintf(w, `{"error":%q,"message":%q,"ticket":%q,"url":"wss://example.test/cable?ticket=%s"}`, canary, "ticket "+canary, canary, canary)
	}
	connectSetupApp(t, s, "agent")
	storeConnectProfile(t, s, "me", setupOperatorToken)

	app := newConnectSetupApp(t, s, "agent")
	var envelope bytes.Buffer
	app.Output = output.New(output.Options{Format: output.FormatStyled, Writer: &envelope})
	out, err := runConnectSetupCmd(t, app, "--operator-profile", "me", serveArg())
	require.Error(t, err, out)

	assert.NotContains(t, out, canary, "command output")
	assert.NotContains(t, err.Error(), canary, "the error")
	assert.NotContains(t, envelope.String(), canary, "the app's output")
	assertNotWritten(t, "agent")
	assert.Contains(t, err.Error(), "HTTP 422", "the failure is still reported, by status")
}

// A command setup suggests is meant to be pasted, so a config-derived
// profile name in it is shell-quoted.
func TestConnectSetupQuotesProfileNamesInSuggestedCommands(t *testing.T) {
	s := startConnectSetupServer(t)
	connectSetupApp(t, s, "agent")
	_, err := registerProfile("my profile;rm", &config.ProfileConfig{BaseURL: s.srv.URL, AccountID: "999"})
	require.NoError(t, err)

	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator-profile", "my profile;rm")
	require.Error(t, err, out)
	assert.Contains(t, err.Error(), `basecamp auth login -P 'my profile;rm'`)
}

// connect.json's path comes from the environment, and reaches one-line
// terminal sinks: control characters in it must not break those lines.
func TestConnectSetupSanitizesThePathItPrints(t *testing.T) {
	s := startConnectSetupServer(t)
	bareSetupApp(t, s, "bot")
	home := filepath.Join(t.TempDir(), "evil\nFAKE ✓ line")
	require.NoError(t, os.Mkdir(home, 0o700))
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("USERPROFILE", home)
	storeConnectProfile(t, s, "bot", setupBotToken)

	args := []string{"--operator", fmt.Sprint(setupOperatorPerson), "--expect-identity", fmt.Sprint(setupBotIdentity)}
	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "bot"), args...) // no route: not ready, and the error names the path
	require.Error(t, err, out)
	assert.NotContains(t, err.Error(), "evil\nFAKE")

	out, err = runConnectSetupCmd(t, newConnectSetupApp(t, s, "bot"), append(args, serveArg())...)
	require.NoError(t, err, out)
	assert.Contains(t, out, "connect.json written")
	assert.NotContains(t, out, "evil\nFAKE")
}

// A profile whose credential changed kind since connect.json was written is
// a wrong credential, refused as auth with connect.json untouched.
func TestConnectSetupRefusesACredentialOfAnotherKind(t *testing.T) {
	s := startConnectSetupServer(t)
	bareSetupApp(t, s, "agent")
	storeConnectProfile(t, s, "agent", setupBotToken)
	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"),
		"--operator", fmt.Sprint(setupOperatorPerson), "--expect-identity", fmt.Sprint(setupBotIdentity), serveArg())
	require.NoError(t, err, out)
	before, err := os.ReadFile(connectSetupPath(t, "agent"))
	require.NoError(t, err)

	// The profile is now connected to an Agent instead.
	app := newConnectSetupApp(t, s, "agent")
	out, err = runAgentConnect(t, app)
	require.NoError(t, err, out)

	out, err = runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"))
	require.Error(t, err, out)
	var apiErr *output.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, output.CodeAuth, apiErr.Code)
	after, err := os.ReadFile(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

// Setup checks one credential: when another process stores a different one
// under the profile while the checks run, nothing is written for either.
func TestConnectSetupRefusesACredentialReplacedDuringTheChecks(t *testing.T) {
	s := startConnectSetupServer(t)
	bareSetupApp(t, s, "bot")
	storeConnectProfile(t, s, "bot", setupBotToken)
	s.duringMint = func() {
		cfg := config.Default()
		cfg.BaseURL = s.srv.URL
		cfg.ActiveProfile = "bot"
		mgr := auth.NewManager(cfg, s.srv.Client())
		mgr.SetStore(auth.NewStore(config.GlobalConfigDir()))
		require.NoError(t, mgr.ImportToken(context.Background(), setupOperatorToken, "full", "", "", time.Now().Add(24*time.Hour)))
	}

	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "bot"),
		"--operator", fmt.Sprint(setupOperatorPerson), "--expect-identity", fmt.Sprint(setupBotIdentity), serveArg())
	require.Error(t, err, out)
	var apiErr *output.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, output.CodeAuth, apiErr.Code)
	assert.Contains(t, apiErr.Message, "changed while setup was checking it")
	assertNotWritten(t, "bot")
}

// What setup writes names the identity the profile's credential
// authenticates as, and connect.json's own check refuses any other. That is
// what makes a credential replaced after setup harmless: the connector
// stops instead of acting as the wrong agent.
func TestConnectSetupWritesAPolicyBoundToTheCredential(t *testing.T) {
	s := startConnectSetupServer(t)
	out, err := runConnectSetupCmd(t, connectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupOperatorPerson), serveArg())
	require.NoError(t, err, out)

	f, err := setup.Load(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	require.NoError(t, f.VerifyAgent(setup.KindAgent, setupAgentPerson, 0))

	// The profile is pointed at someone else afterwards.
	assert.Error(t, f.VerifyAgent(setup.KindBotUser, setupBotPerson, setupBotIdentity))
	assert.Error(t, f.VerifyAgent(setup.KindAgent, 777, 0))

	// And setup itself refuses the next run for the same reason.
	storeConnectProfile(t, s, "agent", setupBotToken)
	out, err = runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--expect-identity", fmt.Sprint(setupBotIdentity))
	require.Error(t, err, out)
	var apiErr *output.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, output.CodeAuth, apiErr.Code)
}

// A host that cannot lock the credential at all is refused: setup never
// runs its last check and its write unsynchronized, and changes nothing.
func TestConnectSetupRefusesWhenTheHostCannotLock(t *testing.T) {
	s := startConnectSetupServer(t)
	connectSetupApp(t, s, "agent")
	locks := filepath.Join(config.GlobalConfigDir(), "locks")
	require.NoError(t, os.MkdirAll(locks, 0o700))
	entries, err := os.ReadDir(locks)
	require.NoError(t, err)
	for _, e := range entries {
		require.NoError(t, os.Remove(filepath.Join(locks, e.Name())))
	}
	require.NoError(t, os.Chmod(locks, 0o500))
	t.Cleanup(func() { _ = os.Chmod(locks, 0o700) })

	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupOperatorPerson), serveArg())
	require.Error(t, err, out)
	assert.Contains(t, err.Error(), "cannot lock")
	var apiErr *output.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, output.CodeLockUnavailable, apiErr.Code)
	assertNotWritten(t, "agent")
}

// A rerun does not rebind connect.json to another bot because a flag says
// so: that is a deliberate act, and setup says how to make it.
func TestConnectSetupRefusesToRebindToAnotherIdentity(t *testing.T) {
	s := startConnectSetupServer(t)
	bareSetupApp(t, s, "bot")
	storeConnectProfile(t, s, "bot", setupBotToken)
	args := []string{"--operator", fmt.Sprint(setupOperatorPerson), "--expect-identity", fmt.Sprint(setupBotIdentity)}
	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "bot"), append(args, serveArg())...)
	require.NoError(t, err, out)
	before, err := os.ReadFile(connectSetupPath(t, "bot"))
	require.NoError(t, err)

	out, err = runConnectSetupCmd(t, newConnectSetupApp(t, s, "bot"), "--expect-identity", "999999")
	require.Error(t, err, out)
	var apiErr *output.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, output.CodeAuth, apiErr.Code)
	assert.Contains(t, apiErr.Message, "--reset")
	after, err := os.ReadFile(connectSetupPath(t, "bot"))
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

// Contention is retryable, and named as busy wherever it comes from.
func TestConnectSetupBusyIsRetryable(t *testing.T) {
	shortSetupLockWait(t)
	s := startConnectSetupServer(t)
	connectSetupApp(t, s, "agent")
	unlock, err := setup.Lock(t.Context(), connectSetupPath(t, "agent"))
	require.NoError(t, err)
	t.Cleanup(unlock)

	out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupOperatorPerson), serveArg())
	require.Error(t, err, out)
	var apiErr *output.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, output.CodeBusy, apiErr.Code)
	assert.True(t, apiErr.Retryable, "machine consumers read retryable, not the code")
}

// A host that cannot take the setup lock is lock_unavailable, not usage.
func TestConnectSetupClassifiesAnUnlockableHost(t *testing.T) {
	s := startConnectSetupServer(t)
	out, err := runConnectSetupCmd(t, connectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupOperatorPerson), serveArg())
	require.NoError(t, err, out)
	// A lock file this user cannot open at all: setup must not fall back to
	// running without it.
	lockPath := filepath.Join(filepath.Dir(connectSetupPath(t, "agent")), ".connect.lock")
	require.NoError(t, os.WriteFile(lockPath, nil, 0o600))
	require.NoError(t, os.Chmod(lockPath, 0o000))
	t.Cleanup(func() { _ = os.Chmod(lockPath, 0o600) })

	out, err = runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), "--trust", "operator")
	require.Error(t, err, out)
	var apiErr *output.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, output.CodeLockUnavailable, apiErr.Code)
}

// A person who stops setup gets the interruption, not a verdict on the
// connector's readiness.
func TestConnectSetupPropagatesCancellation(t *testing.T) {
	s := startConnectSetupServer(t)
	connectSetupApp(t, s, "agent")
	ctx, cancel := context.WithCancel(context.Background())
	s.duringMint = cancel

	out, err := runConnectSetupCmdIn(ctx, t, newConnectSetupApp(t, s, "agent"), "--operator", fmt.Sprint(setupOperatorPerson), serveArg())
	require.Error(t, err, out)
	assert.ErrorIs(t, err, context.Canceled)
	assertNotWritten(t, "agent")
}

// Stopping setup while it waits for the credential lock is an
// interruption, not a usage error.
func TestConnectSetupClassifiesCancellationUnderTheLock(t *testing.T) {
	for name, err := range map[string]error{
		"canceled": context.Canceled,
		"deadline": context.DeadlineExceeded,
	} {
		t.Run(name, func(t *testing.T) {
			got := classifyWriteError("agent", fmt.Errorf("under the lock: %w", err))
			assert.ErrorIs(t, got, err)
			var apiErr *output.Error
			if errors.As(got, &apiErr) {
				assert.NotEqual(t, output.CodeUsage, apiErr.Code)
			}
		})
	}
}

func runConnectShowCmd(t *testing.T, app *appctx.App, args ...string) (string, error) {
	t.Helper()
	cmd := NewConnectCmd()
	cmd.SetArgs(append([]string{"show"}, args...))
	cmd.SetContext(appctx.WithApp(context.Background(), app))
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	err := cmd.Execute()
	return out.String(), err
}

// Show prints what setup recorded, and changes nothing.
func TestConnectShowPrintsWhatSetupRecorded(t *testing.T) {
	s := startConnectSetupServer(t)
	firstSetup(t, s)
	path := connectSetupPath(t, "agent")
	before, err := os.ReadFile(path)
	require.NoError(t, err)

	app := newConnectSetupApp(t, s, "agent")
	var buf bytes.Buffer
	app.Output = output.New(output.Options{Format: output.FormatJSON, Writer: &buf})
	out, err := runConnectShowCmd(t, app)
	require.NoError(t, err, out)

	var envelope struct {
		OK   bool `json:"ok"`
		Data struct {
			Path     string                      `json:"path"`
			Profile  string                      `json:"profile"`
			Agent    setup.Agent                 `json:"agent"`
			Trust    admission.Trust             `json:"trust"`
			Projects map[int64]admission.Project `json:"projects"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope), buf.String())
	assert.True(t, envelope.OK)
	assert.Equal(t, path, envelope.Data.Path)
	assert.Equal(t, "agent", envelope.Data.Profile)
	assert.Equal(t, setup.Agent{PersonID: setupAgentPerson, Kind: setup.KindAgent}, envelope.Data.Agent)
	assert.Equal(t, setupOperatorPerson, envelope.Data.Trust.OperatorID)
	assert.Contains(t, envelope.Data.Projects, setupProject)
	assert.NotContains(t, buf.String(), fakeConnectSecret)

	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, before, after, "show changes nothing")
}

// A profile that exists and has never been set up is not found. A profile
// that does not exist at all never reaches this command: the root refuses an
// unknown -P for every command, which is what tells a typo from a profile
// with no connector policy.
func TestConnectShowOnAProfileNeverSetUpIsNotFound(t *testing.T) {
	s := startConnectSetupServer(t)
	app := connectSetupApp(t, s, "agent")
	out, err := runConnectShowCmd(t, app)
	var apiErr *output.Error
	require.ErrorAs(t, err, &apiErr, out)
	assert.Equal(t, output.CodeNotFound, apiErr.Code)
	assert.Contains(t, apiErr.Hint, "basecamp connect setup -P agent")
}

// A connect.json that is a symlink, or that someone else could have written,
// is refused before any of it is shown: show is not a way to print an
// arbitrary local file.
func TestConnectShowRefusesAnUnsafeConnectJSON(t *testing.T) {
	for _, tc := range []struct {
		name  string
		plant func(t *testing.T, path string)
	}{
		{"a symlink to another file", func(t *testing.T, path string) {
			// A well-formed policy, so only the refusal to follow the link
			// stops it being shown.
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			target := filepath.Join(t.TempDir(), "elsewhere.json")
			require.NoError(t, os.WriteFile(target, data, 0o600))
			require.NoError(t, os.Remove(path))
			require.NoError(t, os.Symlink(target, path))
		}},
		{"a file others can write", func(t *testing.T, path string) {
			require.NoError(t, os.Chmod(path, 0o666))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := startConnectSetupServer(t)
			firstSetup(t, s)
			tc.plant(t, connectSetupPath(t, "agent"))

			app := newConnectSetupApp(t, s, "agent")
			var buf bytes.Buffer
			app.Output = output.New(output.Options{Format: output.FormatJSON, Writer: &buf})
			out, err := runConnectShowCmd(t, app)
			var apiErr *output.Error
			require.ErrorAs(t, err, &apiErr, out)
			assert.Equal(t, output.CodeUsage, apiErr.Code)
			assert.NotContains(t, out+buf.String()+apiErr.Message+apiErr.Hint, `"projects"`, "nothing of the file is shown")
		})
	}
}

// A person reading show in a terminal or as Markdown sees what matters: the
// agent, the operator, the trust and every served project, which the generic
// object renderer would drop, through the same output pipeline as every
// command.
func TestConnectShowTellsAPersonEverySetting(t *testing.T) {
	s := startConnectSetupServer(t)
	firstSetup(t, s)

	for _, format := range []output.Format{output.FormatStyled, output.FormatMarkdown} {
		app := newConnectSetupApp(t, s, "agent")
		var buf bytes.Buffer
		app.Output = output.New(output.Options{Format: format, Writer: &buf})
		out, err := runConnectShowCmd(t, app)
		require.NoError(t, err, out)
		shown := buf.String()
		for _, want := range []string{
			fmt.Sprintf("person %d (agent)", setupAgentPerson),
			fmt.Sprintf("person %d", setupOperatorPerson),
			"operator",
			fmt.Sprintf("Project %d", setupProject),
			"1 served",
		} {
			assert.Contains(t, shown, want, "format %v", format)
		}
	}
}

// A valid policy copied in from another profile is not this profile's: show
// refuses it rather than label it as this profile's setup.
func TestConnectShowRefusesAnotherProfilesPolicy(t *testing.T) {
	s := startConnectSetupServer(t)
	firstSetup(t, s)
	data, err := os.ReadFile(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	other := connectSetupPath(t, "other")
	require.NoError(t, os.MkdirAll(filepath.Dir(other), 0o700))
	require.NoError(t, os.WriteFile(other, data, 0o600))

	app := newConnectSetupApp(t, s, "other")
	var buf bytes.Buffer
	app.Output = output.New(output.Options{Format: output.FormatJSON, Writer: &buf})
	out, err := runConnectShowCmd(t, app)
	var apiErr *output.Error
	require.ErrorAs(t, err, &apiErr, out)
	assert.Equal(t, output.CodeUsage, apiErr.Code)
	assert.Contains(t, apiErr.Message, `names profile "agent", not "other"`)
	assert.NotContains(t, out+buf.String(), `"projects"`)
}

// connect.json's own path is the one path show still prints, and it may hold
// control characters or what looks like markup: human output shows them
// escaped, never raw.
func TestConnectShowEscapesControlsInTheFilePath(t *testing.T) {
	path := "/home/me/Q3 \x1b[31mred\u009b $launch/<b>/connect.json"
	f := setup.New("agent")
	f.AccountID = "999"
	f.Agent = setup.Agent{PersonID: 4001, Kind: setup.KindAgent}
	f.Trust.OperatorID = 1001
	for _, markdown := range []bool{false, true} {
		shown := connectShowDisplay(path, f, markdown)["file"].(string)
		assert.NotContains(t, shown, "\x1b", "markdown %v", markdown)
		assert.NotContains(t, shown, "\u009b", "markdown %v", markdown)
		assert.NotContains(t, shown, "<b>", "markdown %v", markdown)
		assert.Contains(t, shown, `Q3 \x1b[31mred\u009b $launch`, "markdown %v", markdown)
	}
}

// The file's own path is shown literally: a configuration
// directory holding Markdown syntax or a backslash does not render as a link
// or read as an escape.
func TestConnectShowShowsTheFilePathLiterally(t *testing.T) {
	f := setup.New("agent")
	file := connectShowDisplay("/home/[me](x)/`cfg`/a\\x1b/connect.json", f, true)["file"]
	assert.Equal(t, "`` /home/[me](x)/`cfg`/a\\\\x1b/connect.json ``", file)
}

func TestMarkdownCodeKeepsBackticksInside(t *testing.T) {
	assert.Equal(t, "` /a/b `", markdownCode("/a/b"))
	assert.Equal(t, "``` /a``b ```", markdownCode("/a``b"))
}

// --allow-agent names another agent whose mentions wake this one; the list
// is kept across runs, --disallow-agent removes one, and the caps keep what
// connect.json has unless passed. show tells a person all of it.
func TestConnectSetupAllowsAgentsToMention(t *testing.T) {
	s := startConnectSetupServer(t)
	firstSetup(t, s)
	run := func(args ...string) (setup.File, error) {
		t.Helper()
		out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), args...)
		if err != nil {
			return setup.File{}, fmt.Errorf("%w: %s", err, out)
		}
		f, err := setup.Load(connectSetupPath(t, "agent"))
		require.NoError(t, err)
		return f, nil
	}

	f, err := run("--allow-agent", fmt.Sprint(setupPeerAgent), "--agent-thread-cap", "5")
	require.NoError(t, err)
	assert.Equal(t, []int64{setupPeerAgent}, f.Trust.AgentIDs)
	assert.Equal(t, 5, f.Trust.AgentThreadCap)
	assert.Zero(t, f.Trust.AgentDailyCap, "the default stays implicit")
	assert.Equal(t, admission.TrustOperator, f.Trust.Mode, "allowing an agent trusts no person")

	app := newConnectSetupApp(t, s, "agent")
	var buf bytes.Buffer
	app.Output = output.New(output.Options{Format: output.FormatStyled, Writer: &buf})
	out, err := runConnectShowCmd(t, app)
	require.NoError(t, err, out)
	assert.Contains(t, buf.String(), fmt.Sprintf("%d may mention; caps 5 per thread, %d per agent, per 24h", setupPeerAgent, admission.DefaultAgentDailyCap))

	f, err = run("--agent-daily-cap", "7")
	require.NoError(t, err)
	assert.Equal(t, []int64{setupPeerAgent}, f.Trust.AgentIDs, "kept when not passed")
	assert.Equal(t, 5, f.Trust.AgentThreadCap)
	assert.Equal(t, 7, f.Trust.AgentDailyCap)

	_, err = run("--allow-agent", fmt.Sprint(setupOperatorPerson))
	require.Error(t, err, "a person is not an agent")
	_, err = run("--allow-agent", fmt.Sprint(setupAgentPerson))
	require.Error(t, err, "the agent never wakes itself")
	_, err = run("--agent-thread-cap", "0x5")
	require.Error(t, err)
	_, err = run("--agent-thread-cap", "101")
	require.Error(t, err)
	f, err = setup.Load(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	assert.Equal(t, []int64{setupPeerAgent}, f.Trust.AgentIDs, "a refused run wrote nothing")

	f, err = run("--disallow-agent", fmt.Sprint(setupPeerAgent))
	require.NoError(t, err)
	assert.Nil(t, f.Trust.AgentIDs, "back to the default: no agent")
}

// The feed asks for agents' events only when connect.json allows an agent.
func TestConnectFeedAsksForAgentsOnlyWhenOneIsAllowed(t *testing.T) {
	p := admission.Policy{Trust: admission.Trust{Mode: admission.TrustOperator, OperatorID: setupOperatorPerson}}
	assert.Equal(t, []string{"person"}, connectActorTypes(p), "the default, exactly as before")
	p.Trust.AgentIDs = []int64{setupPeerAgent}
	assert.Equal(t, []string{"agent", "person"}, connectActorTypes(p))
}

// --allow-in-ping lets a person into one Ping the agent is in, checked as the
// agent reads that Ping; --disallow-in-ping takes them out, and the entries
// are kept across runs. show tells a person all of it.
func TestConnectSetupLetsAPersonIntoOnePing(t *testing.T) {
	const ping int64 = 2085958513
	const guest int64 = 1007
	s := startConnectSetupServer(t)
	s.bodies = map[string]any{fmt.Sprintf("/999/circles/%d.json", ping): map[string]any{
		"id": ping, "title": "Launch",
		"people": []map[string]any{
			{"id": setupOperatorPerson, "name": "Operator", "personable_type": "User", "client": false},
			{"id": guest, "name": "Jorge", "personable_type": "User", "client": false},
			{"id": setupClientPerson, "name": "Client", "personable_type": "User", "client": true},
			{"id": setupPeerAgent, "name": "Peer (agent)", "personable_type": "Agent"},
		},
	}}
	firstSetup(t, s)
	run := func(args ...string) (setup.File, error) {
		t.Helper()
		out, err := runConnectSetupCmd(t, newConnectSetupApp(t, s, "agent"), args...)
		if err != nil {
			return setup.File{}, fmt.Errorf("%w: %s", err, out)
		}
		f, err := setup.Load(connectSetupPath(t, "agent"))
		require.NoError(t, err)
		return f, nil
	}

	f, err := run("--allow-in-ping", fmt.Sprintf("%d:%d", ping, guest))
	require.NoError(t, err)
	assert.Equal(t, map[int64]admission.PingTrust{ping: {Participants: []int64{guest}}}, f.Pings)
	assert.Equal(t, admission.TrustOperator, f.Trust.Mode, "trusts nobody anywhere else")
	assert.Nil(t, f.Trust.AllowlistIDs)

	app := newConnectSetupApp(t, s, "agent")
	var buf bytes.Buffer
	app.Output = output.New(output.Options{Format: output.FormatStyled, Writer: &buf})
	out, err := runConnectShowCmd(t, app)
	require.NoError(t, err, out)
	assert.Contains(t, buf.String(), fmt.Sprintf("%d by mention, as participants", guest))

	f, err = run("--serve", fmt.Sprint(setupProject2))
	require.NoError(t, err)
	assert.Equal(t, []int64{guest}, f.Pings[ping].Participants, "kept when not passed")

	for name, arg := range map[string]string{
		"an agent":            fmt.Sprintf("%d:%d", ping, setupPeerAgent),
		"the agent itself":    fmt.Sprintf("%d:%d", ping, setupAgentPerson),
		"a client":            fmt.Sprintf("%d:%d", ping, setupClientPerson),
		"someone not in it":   fmt.Sprintf("%d:%d", ping, setupOperatorPerson+1),
		"a Ping it is not in": fmt.Sprintf("%d:%d", ping+1, guest),
		"no person":           fmt.Sprint(ping),
		"not ids":             "launch:jorge",
	} {
		_, err := run("--allow-in-ping", arg)
		require.Error(t, err, name)
	}
	f, err = setup.Load(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	assert.Equal(t, map[int64]admission.PingTrust{ping: {Participants: []int64{guest}}}, f.Pings, "a refused run wrote nothing")

	f, err = run("--disallow-in-ping", fmt.Sprintf("%d:%d", ping, guest))
	require.NoError(t, err)
	assert.Nil(t, f.Pings)
}

func TestConnectSetupCampfireOptIn(t *testing.T) {
	s := startConnectSetupServer(t)
	s.bodies = map[string]any{"/999/chats/8000.json": map[string]any{"id": 8000, "bucket": map[string]any{"id": setupProject}}}
	app := connectSetupApp(t, s, "agent")
	fire := fmt.Sprintf("%d:8000", setupProject)
	out, err := runConnectSetupCmd(t, app, "--operator", fmt.Sprint(setupOperatorPerson), "--serve", fmt.Sprint(setupProject), "--listen-campfire", fire)
	require.NoError(t, err, out)
	f, err := setup.Load(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	assert.Equal(t, []int64{8000}, f.Projects[setupProject].ListenCampfires)
	assert.Contains(t, connectShowDisplay("", f, false)[fmt.Sprintf("project_%d", setupProject)], "listens to Campfire 8000 without mentions")
	out, err = runConnectSetupCmd(t, app, "--serve", fmt.Sprint(setupProject))
	require.NoError(t, err, out)
	f, err = setup.Load(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	assert.Equal(t, []int64{8000}, f.Projects[setupProject].ListenCampfires)
	s.mu.Lock()
	delete(s.bodies, "/999/chats/8000.json")
	s.mu.Unlock()
	out, err = runConnectSetupCmd(t, app, "--no-listen-campfire", fire)
	require.NoError(t, err, out)
	f, err = setup.Load(connectSetupPath(t, "agent"))
	require.NoError(t, err)
	assert.Empty(t, f.Projects[setupProject].ListenCampfires)
}

func TestConnectSetupCampfireFlagsRefuseBadInput(t *testing.T) {
	for _, raw := range []string{"", "123", "0:8000", "123:0", "123:-1", "123:8000:9", "abc:8000"} {
		_, err := (&connectSetupFlags{listenCampfires: []string{raw}}).changes()
		require.Error(t, err, raw)
	}
	_, err := (&connectSetupFlags{listenCampfires: []string{"123:8000"}, unlistenCampfires: []string{"123:8000"}}).changes()
	require.ErrorContains(t, err, "both")
}

func TestConnectSetupRefusesAnUnverifiedCampfire(t *testing.T) {
	for name, body := range map[string]any{
		"missing":         nil,
		"another project": map[string]any{"id": 8000, "bucket": map[string]any{"id": setupProject2}},
		"no project":      map[string]any{"id": 8000},
		"another id":      map[string]any{"id": 9000, "bucket": map[string]any{"id": setupProject}},
	} {
		t.Run(name, func(t *testing.T) {
			s := startConnectSetupServer(t)
			if body != nil {
				s.bodies = map[string]any{"/999/chats/8000.json": body}
			}
			app := connectSetupApp(t, s, "agent")
			out, err := runConnectSetupCmd(t, app, "--operator", fmt.Sprint(setupOperatorPerson), "--serve", fmt.Sprint(setupProject))
			require.NoError(t, err, out)
			path := connectSetupPath(t, "agent")
			before, err := os.ReadFile(path)
			require.NoError(t, err)
			out, err = runConnectSetupCmd(t, app, "--listen-campfire", fmt.Sprintf("%d:8000", setupProject))
			require.Error(t, err, out)
			assert.Contains(t, err.Error(), "Campfire 8000")
			if body != nil {
				assert.Contains(t, err.Error(), "was not returned in project")
			} else {
				assert.Contains(t, err.Error(), "HTTP 404")
			}
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, before, after)
		})
	}
}
