package mcpserver

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/mcp/mcptest"
)

const testToken = "test-token"

type testTokenProvider struct{}

func (testTokenProvider) AccessToken(context.Context) (string, error) {
	return testToken, nil
}

// testUpstream is a fake Basecamp for the client newTestAPI builds.
type testUpstream struct{ *httptest.Server }

// newUpstream serves handler as a fake Basecamp until the test ends. Only
// requests carrying the test client's token reach it: other programs on the
// machine connect to new localhost listeners, and the fakes here count every
// request they see.
func newUpstream(t *testing.T, handler http.Handler) testUpstream {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(upstream.Close)
	return testUpstream{upstream}
}

// newTestAPI returns an account-scoped basecamp-sdk client — the same kind
// the CLI hands the server — pointed at upstream.
func newTestAPI(upstream testUpstream) *basecamp.AccountClient {
	client := basecamp.NewClient(&basecamp.Config{BaseURL: upstream.URL}, testTokenProvider{},
		basecamp.WithMaxRetries(1))
	return client.ForAccount("999")
}

// TestFakeBasecampAnswersOnlyTheClientUnderTest sends what moshi-hook sends
// to every new localhost listener: two bare GET / without credentials. A
// fake that judged those as the server's own requests failed whichever test
// happened to be listening.
func TestFakeBasecampAnswersOnlyTheClientUnderTest(t *testing.T) {
	upstream := newUpstream(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("a request from another program reached the fake: %s %s", r.Method, r.URL.Path)
	}))
	for range 2 {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, upstream.URL+"/", nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
	}
}

func TestServerListsDomainTools(t *testing.T) {
	upstream := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected HTTP request: %s %s", r.Method, r.URL.Path)
	}))

	srv, err := New(newTestAPI(upstream), Config{})
	require.NoError(t, err)
	session := mcptest.Connect(t, srv.BuildMCPServer(slog.New(slog.DiscardHandler)))

	tools := mcptest.ListTools(t, session)
	assert.Len(t, tools, 17)
	require.Contains(t, tools, "basecamp_projects")
	projects := tools["basecamp_projects"]
	assert.Contains(t, projects.Description, "list_projects")
	assert.Contains(t, projects.Description, "create_project")
}

func TestServerDescribeServesSchemas(t *testing.T) {
	upstream := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected HTTP request: %s %s", r.Method, r.URL.Path)
	}))

	srv, err := New(newTestAPI(upstream), Config{})
	require.NoError(t, err)
	session := mcptest.Connect(t, srv.BuildMCPServer(slog.New(slog.DiscardHandler)))

	text, isError := mcptest.CallText(t, session, "basecamp_projects", map[string]any{
		"action": "describe",
		"params": map[string]any{"action": "get_project"},
	})
	require.False(t, isError, "describe failed: %s", text)
	assert.Contains(t, text, "projectId")
	assert.NotContains(t, text, "accountId", "describe must not advertise the account parameter the CLI supplies")
}

func TestServerDispatchesThroughSDKClient(t *testing.T) {
	upstream := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "/999/projects.json", r.URL.Path)
		require.Equal(t, "archived", r.URL.Query().Get("status"))
		require.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":1,"name":"Making a Podcast"}]`))
	}))

	srv, err := New(newTestAPI(upstream), Config{})
	require.NoError(t, err)
	session := mcptest.Connect(t, srv.BuildMCPServer(slog.New(slog.DiscardHandler)))

	text, isError := mcptest.CallText(t, session, "basecamp_projects", map[string]any{
		"action": "list_projects",
		"params": map[string]any{"status": "archived"},
	})
	require.False(t, isError, "list_projects failed: %s", text)
	assert.JSONEq(t, `{"next_page":null,"results":[{"id":1,"name":"Making a Podcast"}]}`, text)
}

func TestServerWrapsBodyAndCreates(t *testing.T) {
	upstream := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/999/todolists/2/todos.json", r.URL.Path)
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		require.Equal(t, "Buy milk", body["content"])
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":3,"content":"Buy milk"}`))
	}))

	srv, err := New(newTestAPI(upstream), Config{})
	require.NoError(t, err)
	session := mcptest.Connect(t, srv.BuildMCPServer(slog.New(slog.DiscardHandler)))

	text, isError := mcptest.CallText(t, session, "basecamp_todos", map[string]any{
		"action": "create_todo",
		"params": map[string]any{"todolistId": "2", "content": "Buy milk"},
	})
	require.False(t, isError, "create_todo failed: %s", text)
	assert.Contains(t, text, `"id":3`)
}

func TestServerSurfacesEmptyBodyStatus(t *testing.T) {
	upstream := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/999/todos/2/completion.json", r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}))

	srv, err := New(newTestAPI(upstream), Config{})
	require.NoError(t, err)
	session := mcptest.Connect(t, srv.BuildMCPServer(slog.New(slog.DiscardHandler)))

	text, isError := mcptest.CallText(t, session, "basecamp_todos", map[string]any{
		"action": "complete_todo",
		"params": map[string]any{"todoId": "2"},
	})
	require.False(t, isError, "complete_todo failed: %s", text)
	assert.Contains(t, text, `"status": 204`)
}

func TestServerSurfacesPagination(t *testing.T) {
	upstream := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Link", `<http://`+r.Host+`/999/projects.json?page=2>; rel="next"`)
		_, _ = w.Write([]byte(`[{"id":1}]`))
	}))

	srv, err := New(newTestAPI(upstream), Config{})
	require.NoError(t, err)
	session := mcptest.Connect(t, srv.BuildMCPServer(slog.New(slog.DiscardHandler)))

	text, isError := mcptest.CallText(t, session, "basecamp_projects", map[string]any{
		"action": "list_projects",
		"params": map[string]any{},
	})
	require.False(t, isError, "list_projects failed: %s", text)
	var wrapped struct {
		NextPage int             `json:"next_page"`
		Results  json.RawMessage `json:"results"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &wrapped))
	assert.Equal(t, 2, wrapped.NextPage, "next_page is a number, matching the page parameter's integer schema")
	assert.JSONEq(t, `[{"id":1}]`, string(wrapped.Results))
}

// TestServerAcceptsSynthesizedPageParam drives the pagination round trip
// through list_webhooks, one of the operations the model marks paginated
// without declaring a page parameter: the next_page a listing returns must
// be acceptable as the follow-up call's page parameter.
func TestServerAcceptsSynthesizedPageParam(t *testing.T) {
	upstream := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/999/buckets/1/webhooks.json", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("page") == "2" {
			_, _ = w.Write([]byte(`[{"id":2}]`))
			return
		}
		w.Header().Set("Link", `<http://`+r.Host+`/999/buckets/1/webhooks.json?page=2>; rel="next"`)
		_, _ = w.Write([]byte(`[{"id":1}]`))
	}))

	srv, err := New(newTestAPI(upstream), Config{})
	require.NoError(t, err)
	session := mcptest.Connect(t, srv.BuildMCPServer(slog.New(slog.DiscardHandler)))

	text, isError := mcptest.CallText(t, session, "basecamp_automation", map[string]any{
		"action": "list_webhooks",
		"params": map[string]any{"bucketId": "1"},
	})
	require.False(t, isError, "list_webhooks failed: %s", text)
	var wrapped struct {
		NextPage int `json:"next_page"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &wrapped))
	require.Equal(t, 2, wrapped.NextPage)

	text, isError = mcptest.CallText(t, session, "basecamp_automation", map[string]any{
		"action": "list_webhooks",
		"params": map[string]any{"bucketId": "1", "page": wrapped.NextPage},
	})
	require.False(t, isError, "passing next_page back must dispatch, got: %s", text)
	assert.JSONEq(t, `{"next_page":null,"results":[{"id":2}]}`, text)
}

// Every page of a listing has the same shape, and only the last one, or one
// past it, has a null next_page.
func TestServerMarksTheLastPage(t *testing.T) {
	upstream := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Total-Count", "2")
		switch r.URL.Query().Get("page") {
		case "":
			w.Header().Set("Link", `<http://`+r.Host+`/999/projects.json?page=2>; rel="next"`)
			_, _ = w.Write([]byte(`[{"id":1}]`))
		case "2":
			_, _ = w.Write([]byte(`[{"id":2}]`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))

	srv, err := New(newTestAPI(upstream), Config{})
	require.NoError(t, err)
	session := mcptest.Connect(t, srv.BuildMCPServer(slog.New(slog.DiscardHandler)))

	for _, tc := range []struct {
		params map[string]any
		want   string
	}{
		{map[string]any{}, `{"next_page":2,"total_count":2,"results":[{"id":1}]}`},
		{map[string]any{"page": 2}, `{"next_page":null,"total_count":2,"results":[{"id":2}]}`},
		{map[string]any{"page": 3}, `{"next_page":null,"total_count":2,"results":[]}`},
	} {
		text, isError := mcptest.CallText(t, session, "basecamp_projects", map[string]any{
			"action": "list_projects",
			"params": tc.params,
		})
		require.False(t, isError, "list_projects failed: %s", text)
		assert.JSONEq(t, tc.want, text)
	}
}

// The model doesn't mark these paginated, because their pages are objects, but
// they take a page and Basecamp links to the next one all the same.
func TestServerMarksTheLastPageOfGroupedListings(t *testing.T) {
	upstream := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Total-Count", "2")
		if r.URL.Query().Get("page") != "2" {
			w.Header().Set("Link", `<http://`+r.Host+r.URL.Path+`?page=2>; rel="next"`)
		}
		_, _ = w.Write([]byte(`{"reads":[]}`))
	}))

	srv, err := New(newTestAPI(upstream), Config{})
	require.NoError(t, err)
	session := mcptest.Connect(t, srv.BuildMCPServer(slog.New(slog.DiscardHandler)))

	for _, tc := range []struct {
		tool, action string
		params       map[string]any
		first, last  string
	}{
		{
			"basecamp_people", "get_subscription", map[string]any{"recordingId": 1},
			`{"next_page":2,"total_count":2,"results":{"reads":[]}}`,
			`{"next_page":null,"total_count":2,"results":{"reads":[]}}`,
		},
		{
			"basecamp_reports", "get_overdue_todos", map[string]any{},
			`{"next_page":2,"total_count":2,"results":{"reads":[]}}`,
			`{"next_page":null,"total_count":2,"results":{"reads":[]}}`,
		},
		{
			// Its total counts only the read notifications, so it is left out.
			"basecamp_account", "get_my_notifications", map[string]any{},
			`{"next_page":2,"results":{"reads":[]}}`,
			`{"next_page":null,"results":{"reads":[]}}`,
		},
	} {
		text, isError := mcptest.CallText(t, session, tc.tool, map[string]any{"action": tc.action, "params": tc.params})
		require.False(t, isError, text)
		assert.JSONEq(t, tc.first, text)
		tc.params["page"] = 2
		text, isError = mcptest.CallText(t, session, tc.tool, map[string]any{"action": tc.action, "params": tc.params})
		require.False(t, isError, text)
		assert.JSONEq(t, tc.last, text)
	}
}

// Fields beside params used to be dropped, so this move reached Basecamp
// without a column and came back as "not found" (issue 908).
func TestServerRefusesFieldsBesideParams(t *testing.T) {
	upstream := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected HTTP request: %s %s", r.Method, r.URL.Path)
	}))

	srv, err := New(newTestAPI(upstream), Config{})
	require.NoError(t, err)
	session := mcptest.Connect(t, srv.BuildMCPServer(slog.New(slog.DiscardHandler)))

	text, isError := mcptest.CallText(t, session, "basecamp_cards", map[string]any{
		"action": "move_card",
		"params": map[string]any{"cardId": 1},
		"body":   map[string]any{"column_id": 2},
	})
	assert.True(t, isError, "a call with fields beside params must be refused, got: %s", text)
	assert.Contains(t, text, `unknown argument "body" beside params`)
	assert.Contains(t, text, "directly in params")
}

// The fields a refused call left out are named, and only those.
func TestServerNamesTheFieldsARefusedCallLeftOut(t *testing.T) {
	status := http.StatusNotFound
	upstream := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
	}))

	srv, err := New(newTestAPI(upstream), Config{})
	require.NoError(t, err)
	session := mcptest.Connect(t, srv.BuildMCPServer(slog.New(slog.DiscardHandler)))
	move := func(params map[string]any) string {
		text, isError := mcptest.CallText(t, session, "basecamp_cards", map[string]any{"action": "move_card", "params": params})
		require.True(t, isError, text)
		return text
	}

	assert.Contains(t, move(map[string]any{"cardId": 1}), "The call left out column_id, which move_card requires")
	assert.NotContains(t, move(map[string]any{"cardId": 1, "column_id": 2}), "left out")

	status = http.StatusForbidden
	assert.NotContains(t, move(map[string]any{"cardId": 1}), "left out")
}

func TestServerSurfacesAPIErrorsInBand(t *testing.T) {
	upstream := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"Record not found"}`, http.StatusNotFound)
	}))

	srv, err := New(newTestAPI(upstream), Config{})
	require.NoError(t, err)
	session := mcptest.Connect(t, srv.BuildMCPServer(slog.New(slog.DiscardHandler)))

	text, isError := mcptest.CallText(t, session, "basecamp_projects", map[string]any{
		"action": "get_project",
		"params": map[string]any{"projectId": "12345"},
	})
	assert.True(t, isError, "a 404 must come back in-band, got: %s", text)
	assert.NotEmpty(t, text)
}

func TestServerReadOnlyDropsWrites(t *testing.T) {
	upstream := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected HTTP request: %s %s", r.Method, r.URL.Path)
	}))

	srv, err := New(newTestAPI(upstream), Config{ReadOnly: true})
	require.NoError(t, err)
	session := mcptest.Connect(t, srv.BuildMCPServer(slog.New(slog.DiscardHandler)))

	tools := mcptest.ListTools(t, session)
	require.Contains(t, tools, "basecamp_projects")
	projects := tools["basecamp_projects"]
	assert.Contains(t, projects.Description, "list_projects")
	assert.NotContains(t, projects.Description, "create_project")
	require.NotNil(t, projects.Annotations)
	assert.True(t, projects.Annotations.ReadOnlyHint)

	text, isError := mcptest.CallText(t, session, "basecamp_projects", map[string]any{
		"action": "create_project",
		"params": map[string]any{"name": "Nope"},
	})
	assert.True(t, isError, "write dispatch must be refused in read-only mode, got: %s", text)
}

func TestServerDomainNarrowing(t *testing.T) {
	upstream := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected HTTP request: %s %s", r.Method, r.URL.Path)
	}))

	srv, err := New(newTestAPI(upstream), Config{Domains: []string{"projects", "todos"}})
	require.NoError(t, err)
	session := mcptest.Connect(t, srv.BuildMCPServer(slog.New(slog.DiscardHandler)))

	tools := mcptest.ListTools(t, session)
	assert.Len(t, tools, 2)
	assert.Contains(t, tools, "basecamp_projects")
	assert.Contains(t, tools, "basecamp_todos")
}

func TestServerUnknownDomainFailsClosed(t *testing.T) {
	upstream := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected HTTP request: %s %s", r.Method, r.URL.Path)
	}))

	_, err := New(newTestAPI(upstream), Config{Domains: []string{"projects", "nonsense"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `unknown domain "nonsense"`)
}

func TestServerRequiresAPI(t *testing.T) {
	_, err := New(nil, Config{})
	assert.Error(t, err)
}
