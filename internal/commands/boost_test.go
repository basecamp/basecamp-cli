package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/auth"
	"github.com/basecamp/basecamp-cli/internal/config"
	"github.com/basecamp/basecamp-cli/internal/names"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// boostTestTokenProvider is a mock token provider for tests.
type boostTestTokenProvider struct{}

func (t *boostTestTokenProvider) AccessToken(_ context.Context) (string, error) {
	return "test-token", nil
}

// mockBoostTransport handles resolver calls and captures mutating requests.
type mockBoostTransport struct {
	capturedMethod string
	capturedPath   string
	capturedBody   []byte
}

func (t *mockBoostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	if req.Method == "GET" {
		var body string
		switch {
		case strings.Contains(req.URL.Path, "/projects.json"):
			body = `[{"id": 123, "name": "Test Project"}]`
		case strings.Contains(req.URL.Path, "/projects/"):
			body = `{"id": 123, "dock": [{"name": "chat", "id": 789, "enabled": true}]}`
		case strings.Contains(req.URL.Path, "/boosts") && !strings.Contains(req.URL.Path, "/boosts/"):
			body = `[{"id": 1, "content": "🎉", "created_at": "2024-01-01T00:00:00Z", "booster": {"id": 10, "name": "Alice"}}]`
		case strings.Contains(req.URL.Path, "/boosts/"):
			body = `{"id": 1, "content": "👍", "created_at": "2024-01-01T00:00:00Z", "booster": {"id": 10, "name": "Alice"}}`
		default:
			body = `{}`
		}
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     header,
		}, nil
	}

	t.capturedMethod = req.Method
	t.capturedPath = req.URL.Path

	if req.Method == "POST" {
		if req.Body != nil {
			body, _ := io.ReadAll(req.Body)
			t.capturedBody = body
			req.Body.Close()
		}
		mockResp := `{"id": 2, "content": "🎉", "created_at": "2024-01-01T00:00:00Z"}`
		return &http.Response{
			StatusCode: 201,
			Body:       io.NopCloser(strings.NewReader(mockResp)),
			Header:     header,
		}, nil
	}

	if req.Method == "DELETE" {
		return &http.Response{
			StatusCode: 204,
			Body:       io.NopCloser(strings.NewReader("")),
			Header:     header,
		}, nil
	}

	return nil, errors.New("unexpected request")
}

func newBoostTestApp(transport http.RoundTripper) (*appctx.App, *bytes.Buffer) {
	buf := &bytes.Buffer{}
	cfg := &config.Config{
		AccountID: "99999",
		ProjectID: "123",
	}

	sdkCfg := &basecamp.Config{BaseURL: "https://3.basecampapi.com"}
	sdkClient := basecamp.NewClient(sdkCfg, &boostTestTokenProvider{},
		basecamp.WithTransport(transport),
		basecamp.WithMaxRetries(1),
	)
	authMgr := auth.NewManager(cfg, nil)
	nameResolver := names.NewResolver(sdkClient, authMgr, cfg.AccountID)

	app := &appctx.App{
		Config: cfg,
		Auth:   authMgr,
		SDK:    sdkClient,
		Names:  nameResolver,
		Output: output.New(output.Options{
			Format: output.FormatJSON,
			Writer: buf,
		}),
	}
	return app, buf
}

func executeBoostCommand(cmd *cobra.Command, app *appctx.App, args ...string) error {
	cmd.SetArgs(args)
	ctx := appctx.WithApp(context.Background(), app)
	cmd.SetContext(ctx)
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	return cmd.Execute()
}

// TestBoostCreateSendsContent verifies that boost create sends the emoji content
// in the request body via the SDK.
func TestBoostCreateSendsContent(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockBoostTransport{}
	app, _ := newBoostTestApp(transport)

	cmd := NewBoostsCmd()
	err := executeBoostCommand(cmd, app, "create", "456", "🎉")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var requestBody map[string]any
	err = json.Unmarshal(transport.capturedBody, &requestBody)
	require.NoError(t, err)

	assert.Equal(t, "🎉", requestBody["content"],
		"boost content should be the emoji passed as argument")
	assert.Equal(t, "POST", transport.capturedMethod)
}

// TestBoostDeleteCallsDelete verifies that boost delete issues a DELETE request.
func TestBoostDeleteCallsDelete(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockBoostTransport{}
	app, _ := newBoostTestApp(transport)

	cmd := NewBoostsCmd()
	err := executeBoostCommand(cmd, app, "delete", "789")
	require.NoError(t, err)

	assert.Equal(t, "DELETE", transport.capturedMethod)
	assert.Contains(t, transport.capturedPath, "/boosts/")
}

// TestBoostShowNilBoosterSummary verifies that the summary handles a nil booster
// without producing a trailing "by ".
func TestBoostShowNilBoosterSummary(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	// Custom transport that returns a boost with no booster
	transport := &mockBoostNilBoosterTransport{}
	app, buf := newBoostTestApp(transport)

	cmd := NewBoostsCmd()
	err := executeBoostCommand(cmd, app, "show", "1")
	require.NoError(t, err)

	// Parse the JSON output to check the summary
	var envelope map[string]any
	err = json.Unmarshal(buf.Bytes(), &envelope)
	require.NoError(t, err)

	summary, _ := envelope["summary"].(string)
	assert.NotContains(t, summary, "by ", "summary should not contain trailing 'by ' when booster is nil")
}

// TestBoostCreateRejectsLongContent verifies that boost create rejects content over 16 characters.
func TestBoostCreateRejectsLongContent(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockBoostTransport{}
	app, _ := newBoostTestApp(transport)

	cmd := NewBoostsCmd()
	err := executeBoostCommand(cmd, app, "create", "456", "this is way long!")
	require.Error(t, err)

	var e *output.Error
	require.True(t, errors.As(err, &e))
	assert.Contains(t, e.Message, "Boost content too long")
}

// TestBoostCreateAcceptsMaxContent verifies that 16-character content passes validation.
func TestBoostCreateAcceptsMaxContent(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockBoostTransport{}
	app, _ := newBoostTestApp(transport)

	cmd := NewBoostsCmd()
	err := executeBoostCommand(cmd, app, "create", "456", "exactly16chars!!")
	require.NoError(t, err)
	assert.Equal(t, "POST", transport.capturedMethod)
}

// --- item-scoped boost listing ---

// recordingBoostsRoute serves the item-scoped boost listing.
func recordingBoostsRoute() stubRoute {
	return stubRoute{
		method: http.MethodGet,
		path:   "/99999/recordings/456/boosts.json",
		status: http.StatusOK,
		body:   `[{"id":1,"content":"🎉","created_at":"2024-01-01T00:00:00Z"}]`,
	}
}

// setupBoostListTest builds a command and app wired to the boost routes.
func setupBoostListTest(t *testing.T, buf *bytes.Buffer) (*cobra.Command, *appctx.App, *recordingTransport) {
	t.Helper()

	app, transport := setupRecordingTestApp(t, projectsRoute(), recordingBoostsRoute())
	if buf != nil {
		app.Output = output.New(output.Options{Format: output.FormatJSON, Writer: buf})
	}
	return NewBoostsCmd(), app, transport
}

// requireBoostUsageError asserts that err is a usage error mentioning want.
func requireBoostUsageError(t *testing.T, err error, want string) {
	t.Helper()

	require.Error(t, err)
	var e *output.Error
	require.True(t, errors.As(err, &e))
	assert.Contains(t, e.Message, want)
}

// TestBoostListWithIDStaysItemScoped verifies that passing an ID lists that
// item's boosts.
func TestBoostListWithIDStaysItemScoped(t *testing.T) {
	cmd, app, transport := setupBoostListTest(t, nil)

	require.NoError(t, executeBoostCommand(cmd, app, "list", "456", "--project", "123"))
	assert.Equal(t, "/99999/recordings/456/boosts.json", transport.last(t).Path)
}

// Boosts hang off a single item, so an ID is required. The account-wide feed
// that used to answer a bare `boost list` was an unlinked easter egg on the
// web side and BC5 has withdrawn it (basecamp/bc3#12464), so there is nothing
// to fall back to. If it returns (basecamp/bc3#12463), this test is the one
// that says so.
//
// A machine-output invocation gets a structured usage error; an interactive one
// gets help. Either way the point is that nothing is fetched — silently listing
// something else is the failure mode worth pinning.
func TestBoostListWithoutIDAsksForAnID(t *testing.T) {
	// missingArg shows help interactively and errors otherwise; pin the
	// non-interactive branch so the assertion is about the contract, not
	// about whether the test process happens to look like a terminal.
	t.Setenv("BASECAMP_NONINTERACTIVE", "1")
	buf := &bytes.Buffer{}
	cmd, app, transport := setupBoostListTest(t, buf)

	err := executeBoostCommand(cmd, app, "list")

	requireBoostUsageError(t, err, "<id|url> required")
	assert.Empty(t, transport.recorded(), "a missing argument must not reach the API")
}

// A configured project cannot scope a per-item listing, so it must not be
// silently promoted into one.
func TestBoostListConfiguredProjectStillNeedsAnID(t *testing.T) {
	// missingArg shows help interactively and errors otherwise; pin the
	// non-interactive branch so the assertion is about the contract, not
	// about whether the test process happens to look like a terminal.
	t.Setenv("BASECAMP_NONINTERACTIVE", "1")
	buf := &bytes.Buffer{}
	cmd, app, transport := setupBoostListTest(t, buf)
	app.Config.ProjectID = "123"

	err := executeBoostCommand(cmd, app, "list")

	requireBoostUsageError(t, err, "<id|url> required")
	assert.Empty(t, transport.recorded())
}

// An explicitly named project cannot stand in for the item ID either, but it
// is a statement of intent: the hint carries it forward into the corrected
// invocation — through --project, its --in alias, and the root-level form
// that lands in app.Flags.Project.
func TestBoostListExplicitProjectWithoutIDCarriesProjectIntoHint(t *testing.T) {
	assertHintCarriesProject := func(t *testing.T, err error, transport *recordingTransport) {
		t.Helper()
		requireBoostUsageError(t, err, "listing them needs one")
		var e *output.Error
		require.True(t, errors.As(err, &e))
		assert.Contains(t, e.Hint, "--project 123")
		assert.Empty(t, transport.recorded(), "a usage error must not reach the API")
	}

	cmd, app, transport := setupBoostListTest(t, nil)
	assertHintCarriesProject(t, executeBoostCommand(cmd, app, "list", "--project", "123"), transport)

	cmd, app, transport = setupBoostListTest(t, nil)
	assertHintCarriesProject(t, executeBoostCommand(cmd, app, "list", "--in", "123"), transport)

	cmd, app, transport = setupBoostListTest(t, nil)
	app.Flags.Project = "123"
	assertHintCarriesProject(t, executeBoostCommand(cmd, app, "list"), transport)

	// --event is explicit intent too: when the structured hint fires, it
	// rides along rather than being silently dropped from the correction.
	cmd, app, transport = setupBoostListTest(t, nil)
	err := executeBoostCommand(cmd, app, "list", "--project", "123", "--event", "5")
	assertHintCarriesProject(t, err, transport)
	var e *output.Error
	require.True(t, errors.As(err, &e))
	assert.Contains(t, e.Hint, "--event 5")
}

// The pagination flags existed only for the account-wide feed. With that gone
// they must not linger: an item's boosts arrive in one unpaginated response,
// and the SDK documents BoostListOptions.Page as not honoring a page number.
func TestBoostListHasNoPaginationFlags(t *testing.T) {
	list, _, err := NewBoostsCmd().Find([]string{"list"})
	require.NoError(t, err)

	for _, name := range []string{"limit", "page", "all", "all-projects"} {
		assert.Nil(t, list.Flags().Lookup(name), "boost list must not carry --%s", name)
	}
}

// --event names an event inside the item, so it still needs that item's ID.
func TestBoostListEventWithoutIDAsksForAnID(t *testing.T) {
	// missingArg shows help interactively and errors otherwise; pin the
	// non-interactive branch so the assertion is about the contract, not
	// about whether the test process happens to look like a terminal.
	t.Setenv("BASECAMP_NONINTERACTIVE", "1")
	buf := &bytes.Buffer{}
	cmd, app, transport := setupBoostListTest(t, buf)

	err := executeBoostCommand(cmd, app, "list", "--event", "999")

	requireBoostUsageError(t, err, "<id|url> required")
	assert.Empty(t, transport.recorded())
}

// A comment's link is its parent's URL plus #__recording_<comment id>, on the
// host app_url actually returns. Boosting or listing through it must reach the
// comment; the parent's own link must still reach the parent.
func TestBoostCommentLinkTargetsTheComment(t *testing.T) {
	const card = "https://app.basecamp.com/0099999/buckets/123/card_tables/cards/456"
	boost := `{"id":2,"content":"👍","created_at":"2024-01-01T00:00:00Z"}`

	cases := []struct {
		name  string
		args  []string
		route stubRoute
	}{
		{
			name:  "create on a comment link boosts the comment",
			args:  []string{"create", card + "#__recording_789", "👍"},
			route: stubRoute{method: http.MethodPost, path: "/99999/recordings/789/boosts.json", status: http.StatusCreated, body: boost},
		},
		{
			name:  "create on the card link boosts the card",
			args:  []string{"create", card, "👍"},
			route: stubRoute{method: http.MethodPost, path: "/99999/recordings/456/boosts.json", status: http.StatusCreated, body: boost},
		},
		{
			name:  "list on a comment link lists the comment's boosts",
			args:  []string{"list", card + "#__recording_789"},
			route: stubRoute{method: http.MethodGet, path: "/99999/recordings/789/boosts.json", status: http.StatusOK, body: "[" + boost + "]"},
		},
		{
			name:  "list on the card link lists the card's boosts",
			args:  []string{"list", card},
			route: stubRoute{method: http.MethodGet, path: "/99999/recordings/456/boosts.json", status: http.StatusOK, body: "[" + boost + "]"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app, transport := setupRecordingTestApp(t, projectsRoute(), tc.route)

			require.NoError(t, executeBoostCommand(NewBoostsCmd(), app, tc.args...))

			var boostCalls []string
			for _, call := range transport.recorded() {
				if strings.Contains(call.Path, "/recordings/") {
					boostCalls = append(boostCalls, call.Method+" "+call.Path)
				}
			}
			assert.Equal(t, []string{tc.route.method + " " + tc.route.path}, boostCalls)
		})
	}
}

// mockBoostNilBoosterTransport returns a boost with no booster field.
type mockBoostNilBoosterTransport struct{}

func (t *mockBoostNilBoosterTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	var body string
	switch {
	case strings.Contains(req.URL.Path, "/projects.json"):
		body = `[{"id": 123, "name": "Test Project"}]`
	case strings.Contains(req.URL.Path, "/projects/"):
		body = `{"id": 123, "dock": [{"name": "chat", "id": 789, "enabled": true}]}`
	case strings.Contains(req.URL.Path, "/boosts/"):
		body = `{"id": 1, "content": "👍", "created_at": "2024-01-01T00:00:00Z"}`
	default:
		body = `{}`
	}
	return &http.Response{
		StatusCode: 200,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     header,
	}, nil
}

// --- boost update ---

const boostUpdatePath = "/99999/boosts/789.json"

func boostUpdateRoute(status int, body string) stubRoute {
	return stubRoute{method: http.MethodPut, path: boostUpdatePath, status: status, body: body}
}

func requireBoostUpdateSent(t *testing.T, transport *recordingTransport, content string) {
	t.Helper()

	call := transport.last(t)
	assert.Equal(t, http.MethodPut, call.Method)
	assert.Equal(t, boostUpdatePath, call.Path)
	var sent map[string]any
	require.NoError(t, json.Unmarshal([]byte(call.Body), &sent))
	assert.Equal(t, content, sent["content"])
}

func TestBoostUpdateSendsNewContent(t *testing.T) {
	app, transport := setupRecordingTestApp(t,
		boostUpdateRoute(http.StatusOK, `{"id":789,"content":"✅ done","created_at":"2024-01-01T00:00:00Z"}`))
	buf := &bytes.Buffer{}
	app.Output = output.New(output.Options{Format: output.FormatJSON, Writer: buf})

	require.NoError(t, executeBoostCommand(NewBoostsCmd(), app, "update", "789", "✅ done"))

	requireBoostUpdateSent(t, transport, "✅ done")
	assert.Len(t, transport.recorded(), 1, "a boost is addressed by its own ID: no project or item lookup")

	var envelope struct {
		Summary string `json:"summary"`
		Data    struct {
			ID      int    `json:"id"`
			Content string `json:"content"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))
	assert.Equal(t, "Updated boost #789 to ✅ done", envelope.Summary)
	assert.Equal(t, 789, envelope.Data.ID)
	assert.Equal(t, "✅ done", envelope.Data.Content)
}

func TestBoostsAliasUpdates(t *testing.T) {
	app, transport := setupRecordingTestApp(t,
		boostUpdateRoute(http.StatusOK, `{"id":789,"content":"👍","created_at":"2024-01-01T00:00:00Z"}`))

	root := &cobra.Command{Use: "basecamp"}
	root.AddCommand(NewBoostsCmd())
	require.NoError(t, executeBoostCommand(root, app, "boosts", "update", "789", "👍"))

	requireBoostUpdateSent(t, transport, "👍")
}

func TestBoostUpdateAcceptsBoostURL(t *testing.T) {
	app, transport := setupRecordingTestApp(t,
		boostUpdateRoute(http.StatusOK, `{"id":789,"content":"👍","created_at":"2024-01-01T00:00:00Z"}`))

	url := "https://3.basecamp.com/0099999/buckets/123/boosts/789"
	require.NoError(t, executeBoostCommand(NewBoostsCmd(), app, "update", url, "👍"))

	requireBoostUpdateSent(t, transport, "👍")
}

func TestBoostUpdateReadsContentFromStdin(t *testing.T) {
	app, transport := setupRecordingTestApp(t,
		boostUpdateRoute(http.StatusOK, `{"id":789,"content":"🎉","created_at":"2024-01-01T00:00:00Z"}`))

	cmd := NewBoostsCmd()
	cmd.SetIn(strings.NewReader("🎉\n"))
	require.NoError(t, executeBoostCommand(cmd, app, "update", "789", "-"))

	requireBoostUpdateSent(t, transport, "🎉")
}

func TestBoostUpdateRefusesLongContentBeforeAnyRequest(t *testing.T) {
	app, transport := setupRecordingTestApp(t, boostUpdateRoute(http.StatusOK, `{}`))

	err := executeBoostCommand(NewBoostsCmd(), app, "update", "789", "this is way long!")

	requireBoostUsageError(t, err, "Boost content too long (17 characters, max 16)")
	assert.Empty(t, transport.recorded(), "an oversize boost must not reach the API")
}

func TestBoostUpdateAcceptsMaxContent(t *testing.T) {
	app, transport := setupRecordingTestApp(t,
		boostUpdateRoute(http.StatusOK, `{"id":789,"content":"exactly16chars!!","created_at":"2024-01-01T00:00:00Z"}`))

	require.NoError(t, executeBoostCommand(NewBoostsCmd(), app, "update", "789", "exactly16chars!!"))

	requireBoostUpdateSent(t, transport, "exactly16chars!!")
}

func TestBoostUpdateCountsCharactersNotBytes(t *testing.T) {
	app, transport := setupRecordingTestApp(t,
		boostUpdateRoute(http.StatusOK, `{"id":789,"content":"x","created_at":"2024-01-01T00:00:00Z"}`))

	sixteenEmoji := strings.Repeat("🎉", 16)
	require.NoError(t, executeBoostCommand(NewBoostsCmd(), app, "update", "789", sixteenEmoji))
	requireBoostUpdateSent(t, transport, sixteenEmoji)
}

func TestBoostUpdateRefusesEmptyContentBeforeAnyRequest(t *testing.T) {
	for _, content := range []string{"", "   "} {
		app, transport := setupRecordingTestApp(t, boostUpdateRoute(http.StatusOK, `{}`))

		err := executeBoostCommand(NewBoostsCmd(), app, "update", "789", content)

		requireBoostUsageError(t, err, "Boost content required")
		assert.Empty(t, transport.recorded(), "blank content %q must not reach the API", content)
	}
}

func TestBoostUpdateRefusesBadIDBeforeAnyRequest(t *testing.T) {
	app, transport := setupRecordingTestApp(t, boostUpdateRoute(http.StatusOK, `{}`))

	err := executeBoostCommand(NewBoostsCmd(), app, "update", "nope", "👍")

	requireBoostUsageError(t, err, "Invalid boost ID")
	assert.Empty(t, transport.recorded())
}

func TestBoostUpdateMapsServerRefusals(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		code   string
	}{
		{"not the creator", http.StatusForbidden, ``, output.CodeForbidden},
		{"no such boost", http.StatusNotFound, ``, output.CodeNotFound},
		{"rejected content", http.StatusUnprocessableEntity, `{"error":"Content can't be blank"}`, output.CodeValidation},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app, _ := setupRecordingTestApp(t, boostUpdateRoute(tc.status, tc.body))

			err := executeBoostCommand(NewBoostsCmd(), app, "update", "789", "👍")

			require.Error(t, err)
			var e *output.Error
			require.True(t, errors.As(err, &e))
			assert.Equal(t, tc.status, e.HTTPStatus)
			assert.Equal(t, tc.code, e.Code)
		})
	}
}

// A URL is held to one boost in the configured account, on a Basecamp host,
// before anything is sent: a URL naming another account, another kind of
// thing, or a list of boosts would otherwise update the wrong boost.
func TestBoostUpdateRefusesAURLThatIsNotOneBoostHere(t *testing.T) {
	for _, tc := range []struct {
		name, url, want string
	}{
		{"another account", "https://3.basecamp.com/0088888/buckets/123/boosts/789", "does not match the configured account"},
		{"an untrusted host", "https://evil.example.com/99999/buckets/123/boosts/789", "untrusted host"},
		{"a to-do", "https://3.basecamp.com/0099999/buckets/123/todos/789", "expected a boost ID or a boost URL"},
		{"a recording's boosts", "https://3.basecamp.com/0099999/buckets/123/recordings/789/boosts", "expected a boost ID or a boost URL"},
		{"a project's boosts", "https://3.basecamp.com/0099999/buckets/123/boosts", "expected a boost ID or a boost URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, transport := setupRecordingTestApp(t, boostUpdateRoute(http.StatusOK, `{"id":789,"content":"👍"}`))

			err := executeBoostCommand(NewBoostsCmd(), app, "update", tc.url, "👍")

			require.Error(t, err)
			var e *output.Error
			require.True(t, errors.As(err, &e), "a usage error: %v", err)
			assert.Equal(t, output.CodeUsage, e.Code)
			assert.Contains(t, e.Message, tc.want)
			assert.Empty(t, transport.recorded(), "nothing is sent")
		})
	}
}

// The show breadcrumb keeps a project name with a space as one argument.
func TestBoostUpdateQuotesTheProjectInItsBreadcrumb(t *testing.T) {
	app, _ := setupRecordingTestApp(t,
		boostUpdateRoute(http.StatusOK, `{"id":789,"content":"👍","created_at":"2024-01-01T00:00:00Z"}`))
	buf := &bytes.Buffer{}
	app.Output = output.New(output.Options{Format: output.FormatJSON, Writer: buf})
	app.Flags.Hints = true

	require.NoError(t, executeBoostCommand(NewBoostsCmd(), app, "update", "789", "👍", "--project", "My Project"))

	var envelope struct {
		Breadcrumbs []struct {
			Cmd string `json:"cmd"`
		} `json:"breadcrumbs"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))
	require.NotEmpty(t, envelope.Breadcrumbs)
	assert.Equal(t, "basecamp boost show 789 --project 'My Project'", envelope.Breadcrumbs[0].Cmd)
}
