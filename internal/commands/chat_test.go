package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/auth"
	"github.com/basecamp/basecamp-cli/internal/config"
	"github.com/basecamp/basecamp-cli/internal/names"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/richtext"
)

// chatTestTokenProvider is a mock token provider for tests.
type chatTestTokenProvider struct{}

func (t *chatTestTokenProvider) AccessToken(_ context.Context) (string, error) {
	return "test-token", nil
}

// mockChatCreateTransport handles resolver API calls and captures the create request.
type mockChatCreateTransport struct {
	capturedBody []byte
}

func (t *mockChatCreateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	// Handle resolver calls with mock responses
	if req.Method == "GET" {
		var body string
		if strings.Contains(req.URL.Path, "/projects.json") {
			// Projects list - return array
			body = `[{"id": 123, "name": "Test Project"}]`
		} else if strings.Contains(req.URL.Path, "/projects/") {
			// Single project lookup - return project with chat in dock
			body = `{"id": 123, "dock": [{"name": "chat", "id": 789, "enabled": true}]}`
		} else if strings.Contains(req.URL.Path, "/chats/") && strings.Contains(req.URL.Path, "/lines.json") {
			// List lines
			body = `[]`
		} else {
			body = `{}`
		}
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     header,
		}, nil
	}

	// Capture POST request body (the create call)
	if req.Method == "POST" {
		if req.Body != nil {
			body, _ := io.ReadAll(req.Body)
			t.capturedBody = body
			req.Body.Close()
		}
		// Return a mock line response
		mockResp := `{"id": 999, "content": "Test", "created_at": "2024-01-01T00:00:00Z"}`
		return &http.Response{
			StatusCode: 201,
			Body:       io.NopCloser(strings.NewReader(mockResp)),
			Header:     header,
		}, nil
	}

	return nil, errors.New("unexpected request")
}

// mockChatDeleteTransport handles resolver API calls and responds to DELETE requests.
type mockChatDeleteTransport struct {
	capturedMethod string
	capturedPath   string
}

func (t *mockChatDeleteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	if req.Method == "GET" {
		var body string
		if strings.Contains(req.URL.Path, "/projects.json") {
			body = `[{"id": 123, "name": "Test Project"}]`
		} else if strings.Contains(req.URL.Path, "/projects/") {
			body = `{"id": 123, "dock": [{"name": "chat", "id": 789, "enabled": true}]}`
		} else if strings.HasSuffix(req.URL.Path, "/recordings/111.json") {
			body = `{"id": 111, "type": "Chat::Lines::Text", "parent": {"id": 789, "type": "Chat::Transcript"}, "bucket": {"id": 123, "type": "Project"}}`
		} else {
			body = `{}`
		}
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     header,
		}, nil
	}

	if req.Method == "DELETE" {
		t.capturedMethod = req.Method
		t.capturedPath = req.URL.Path
		return &http.Response{
			StatusCode: 204,
			Body:       io.NopCloser(strings.NewReader("")),
			Header:     header,
		}, nil
	}

	return nil, errors.New("unexpected request")
}

func newChatDeleteTestApp(transport http.RoundTripper) (*appctx.App, *bytes.Buffer) {
	buf := &bytes.Buffer{}
	cfg := &config.Config{
		AccountID: "99999",
		ProjectID: "123",
	}

	sdkCfg := &basecamp.Config{BaseURL: "https://3.basecampapi.com"}
	sdkClient := basecamp.NewClient(sdkCfg, &chatTestTokenProvider{},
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

// executeChatCommand executes a cobra command with the given args.
func executeChatCommand(cmd *cobra.Command, app *appctx.App, args ...string) error {
	cmd.SetArgs(args)
	ctx := appctx.WithApp(context.Background(), app)
	cmd.SetContext(ctx)

	// Suppress output during tests
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})

	return cmd.Execute()
}

func TestChatAliases(t *testing.T) {
	cmd := NewChatCmd()
	assert.Equal(t, "chat", cmd.Name())
	assert.Contains(t, cmd.Aliases, "campfire")
}

// TestChatPostContentIsPlainText verifies that chat line content is sent as plain text,
// not wrapped in HTML tags. The Basecamp API forces chat lines to text-only and
// HTML-escapes the content, so sending HTML would display literal tags.
func TestChatPostContentIsPlainText(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatCreateTransport{}
	buf := &bytes.Buffer{}
	cfg := &config.Config{
		AccountID: "99999",
		ProjectID: "123",
	}

	sdkCfg := &basecamp.Config{BaseURL: "https://3.basecampapi.com"}
	sdkClient := basecamp.NewClient(sdkCfg, &chatTestTokenProvider{},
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

	cmd := NewChatCmd()
	plainTextContent := "Hello team!"

	err := executeChatCommand(cmd, app, "post", plainTextContent)
	require.NoError(t, err, "command should succeed with mock transport")
	require.NotEmpty(t, transport.capturedBody, "expected request body to be captured")

	var requestBody map[string]any
	err = json.Unmarshal(transport.capturedBody, &requestBody)
	require.NoError(t, err, "expected valid JSON in request body")

	content, ok := requestBody["content"].(string)
	require.True(t, ok, "expected 'content' field in request body")

	// The content should be exactly what was passed in - plain text, no HTML wrapping
	assert.Equal(t, plainTextContent, content,
		"Chat content should be plain text, not HTML-wrapped")

	// Explicitly verify no HTML tags were added
	assert.NotContains(t, content, "<p>",
		"Chat content should not contain <p> tags")
	assert.NotContains(t, content, "</p>",
		"Chat content should not contain </p> tags")
}

// TestChatPostContentTypeSentInPayload verifies that --content-type is passed through
// to the API request body as content_type.
func TestChatPostContentTypeSentInPayload(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatCreateTransport{}
	buf := &bytes.Buffer{}
	cfg := &config.Config{
		AccountID: "99999",
		ProjectID: "123",
	}

	sdkCfg := &basecamp.Config{BaseURL: "https://3.basecampapi.com"}
	sdkClient := basecamp.NewClient(sdkCfg, &chatTestTokenProvider{},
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

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "post", "<b>Hello</b>", "--content-type", "text/html")
	require.NoError(t, err, "command should succeed with mock transport")
	require.NotEmpty(t, transport.capturedBody, "expected request body to be captured")

	var requestBody map[string]any
	err = json.Unmarshal(transport.capturedBody, &requestBody)
	require.NoError(t, err, "expected valid JSON in request body")

	assert.Equal(t, "text/html", requestBody["content_type"],
		"content_type should be sent when --content-type is specified")
}

// TestChatPostDefaultOmitsContentType verifies that content_type is not sent
// when --content-type is not specified.
func TestChatPostDefaultOmitsContentType(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatCreateTransport{}
	buf := &bytes.Buffer{}
	cfg := &config.Config{
		AccountID: "99999",
		ProjectID: "123",
	}

	sdkCfg := &basecamp.Config{BaseURL: "https://3.basecampapi.com"}
	sdkClient := basecamp.NewClient(sdkCfg, &chatTestTokenProvider{},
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

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "post", "Hello team!")
	require.NoError(t, err, "command should succeed with mock transport")
	require.NotEmpty(t, transport.capturedBody, "expected request body to be captured")

	var requestBody map[string]any
	err = json.Unmarshal(transport.capturedBody, &requestBody)
	require.NoError(t, err, "expected valid JSON in request body")

	_, hasContentType := requestBody["content_type"]
	assert.False(t, hasContentType,
		"content_type should not be sent when --content-type is not specified")
}

// mockMultiChatTransport returns a project with multiple chat dock entries
// and serves individual chat GET requests.
type mockMultiChatTransport struct{}

func (t *mockMultiChatTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	if req.Method != "GET" {
		return &http.Response{
			StatusCode: 405,
			Body:       io.NopCloser(strings.NewReader(`{}`)),
			Header:     header,
		}, nil
	}

	var body string
	switch {
	case strings.Contains(req.URL.Path, "/projects.json"):
		body = `[{"id": 123, "name": "Test Project"}]`
	case strings.Contains(req.URL.Path, "/projects/123"):
		body = `{"id": 123, "dock": [` +
			`{"name": "chat", "id": 1001, "title": "General", "enabled": true},` +
			`{"name": "chat", "id": 1002, "title": "Engineering", "enabled": true}` +
			`]}`
	case strings.HasSuffix(req.URL.Path, "/chats/1001.json"):
		body = `{"id": 1001, "title": "General", "type": "Chat::Transcript", "status": "active",` +
			`"visible_to_clients": false, "inherits_status": true,` +
			`"url": "https://example.com", "app_url": "https://example.com",` +
			`"created_at": "2024-01-01T00:00:00Z", "updated_at": "2024-01-01T00:00:00Z",` +
			`"bucket": {"id": 123, "name": "Test"}, "creator": {"id": 1, "name": "Test"}}`
	case strings.HasSuffix(req.URL.Path, "/chats/1002.json"):
		body = `{"id": 1002, "title": "Engineering", "type": "Chat::Transcript", "status": "active",` +
			`"visible_to_clients": false, "inherits_status": true,` +
			`"url": "https://example.com", "app_url": "https://example.com",` +
			`"created_at": "2024-01-01T00:00:00Z", "updated_at": "2024-01-01T00:00:00Z",` +
			`"bucket": {"id": 123, "name": "Test"}, "creator": {"id": 1, "name": "Test"}}`
	default:
		body = `{}`
	}

	return &http.Response{
		StatusCode: 200,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     header,
	}, nil
}

func newTestAppWithTransport(t *testing.T, transport http.RoundTripper) (*appctx.App, *bytes.Buffer) {
	t.Helper()
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	buf := &bytes.Buffer{}
	cfg := &config.Config{
		AccountID: "99999",
		ProjectID: "123",
	}

	sdkClient := basecamp.NewClient(&basecamp.Config{BaseURL: "https://3.basecampapi.com"}, &chatTestTokenProvider{},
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

// TestChatListMultipleChats verifies that `chat list` succeeds on
// projects with multiple chats (no ambiguous error).
func TestChatListMultipleChats(t *testing.T) {
	app, buf := newTestAppWithTransport(t, &mockMultiChatTransport{})

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "list")
	require.NoError(t, err)

	var envelope struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))
	require.Len(t, envelope.Data, 2)

	titles := []string{envelope.Data[0]["title"].(string), envelope.Data[1]["title"].(string)}
	assert.Contains(t, titles, "General")
	assert.Contains(t, titles, "Engineering")

	// Summary should use "chats" not "campfires"
	assert.Contains(t, buf.String(), "2 chats")
}

// TestChatListWithRoomFlag verifies that `chat list --room <id>` returns
// only the specified chat.
func TestChatListWithRoomFlag(t *testing.T) {
	app, buf := newTestAppWithTransport(t, &mockMultiChatTransport{})

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "list", "--room", "1002")
	require.NoError(t, err)

	var envelope struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))
	require.Len(t, envelope.Data, 1)
	assert.Equal(t, "Engineering", envelope.Data[0]["title"])

	// Summary should use "Chat:" not "Campfire:"
	assert.Contains(t, buf.String(), "Chat: Engineering")
}

// mockChatDockTransport returns a project whose dock payload is configurable.
type mockChatDockTransport struct {
	dockJSON string // JSON array for the dock field
}

func (t *mockChatDockTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	var body string
	switch {
	case strings.Contains(req.URL.Path, "/projects.json"):
		body = `[{"id": 123, "name": "Test Project"}]`
	case strings.Contains(req.URL.Path, "/projects/123"):
		body = `{"id": 123, "dock": ` + t.dockJSON + `}`
	default:
		body = `{}`
	}
	return &http.Response{
		StatusCode: 200,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     header,
	}, nil
}

// TestChatListNoChats verifies the not-found error when a project has
// no chat dock entries at all.
func TestChatListNoChats(t *testing.T) {
	transport := &mockChatDockTransport{
		dockJSON: `[{"name": "todoset", "id": 500, "enabled": true}]`,
	}
	app, _ := newTestAppWithTransport(t, transport)

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "list")
	require.Error(t, err)

	var e *output.Error
	require.ErrorAs(t, err, &e)
	assert.Equal(t, output.CodeNotFound, e.Code)
	assert.Contains(t, e.Hint, "no chat")
}

// TestChatListDisabledChat verifies the not-found error hints that
// chat is disabled when only disabled chat entries exist.
func TestChatListDisabledChat(t *testing.T) {
	transport := &mockChatDockTransport{
		dockJSON: `[{"name": "chat", "id": 900, "title": "Chat", "enabled": false}]`,
	}
	app, _ := newTestAppWithTransport(t, transport)

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "list")
	require.Error(t, err)

	var e *output.Error
	require.ErrorAs(t, err, &e)
	assert.Equal(t, output.CodeNotFound, e.Code)
	assert.Contains(t, e.Hint, "disabled")
}

// TestChatListMultipleChatsBreadcrumbs verifies breadcrumbs use
// --room flag syntax with placeholder for multi-chat projects.
func TestChatListMultipleChatsBreadcrumbs(t *testing.T) {
	app, buf := newTestAppWithTransport(t, &mockMultiChatTransport{})
	app.Flags.Hints = true

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "list")
	require.NoError(t, err)

	var envelope struct {
		Summary     string `json:"summary"`
		Breadcrumbs []struct {
			Cmd string `json:"cmd"`
		} `json:"breadcrumbs"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))

	assert.Contains(t, envelope.Summary, "2 chats")

	require.NotEmpty(t, envelope.Breadcrumbs)
	for _, bc := range envelope.Breadcrumbs {
		assert.Contains(t, bc.Cmd, "--room")
	}
}

// TestChatListSingleChatSummary verifies title-based summary and
// concrete chat ID in breadcrumbs for single-chat projects.
func TestChatListSingleChatSummary(t *testing.T) {
	transport := &mockSingleChatTransport{}
	app, buf := newTestAppWithTransport(t, transport)
	app.Flags.Hints = true

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "list")
	require.NoError(t, err)

	var envelope struct {
		Data        []map[string]any `json:"data"`
		Summary     string           `json:"summary"`
		Breadcrumbs []struct {
			Cmd string `json:"cmd"`
		} `json:"breadcrumbs"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))

	require.Len(t, envelope.Data, 1)
	assert.Contains(t, envelope.Summary, "Team Chat")

	require.NotEmpty(t, envelope.Breadcrumbs)
	for _, bc := range envelope.Breadcrumbs {
		assert.Contains(t, bc.Cmd, "--room 501")
	}
}

type mockPartialChatTransport struct {
	dockJSON string
	statuses map[string]int
}

func (t *mockPartialChatTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	switch {
	case strings.Contains(req.URL.Path, "/projects.json"):
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`[{"id": 123, "name": "Test Project"}]`)),
			Header:     header,
		}, nil
	case strings.Contains(req.URL.Path, "/projects/123"):
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"id": 123, "dock": ` + t.dockJSON + `}`)),
			Header:     header,
		}, nil
	case strings.Contains(req.URL.Path, "/chats/"):
		id := strings.TrimSuffix(req.URL.Path[strings.LastIndex(req.URL.Path, "/")+1:], ".json")
		if status, ok := t.statuses[id]; ok {
			body := fmt.Sprintf(`{"error":"status %d"}`, status)
			return &http.Response{
				StatusCode: status,
				Body:       io.NopCloser(strings.NewReader(body)),
				Header:     header,
			}, nil
		}
		body := fmt.Sprintf(`{"id": %s, "title": "Chat %s", "type": "Chat::Transcript", "status": "active",`+
			`"visible_to_clients": false, "inherits_status": true,`+
			`"url": "https://example.com", "app_url": "https://example.com",`+
			`"created_at": "2024-01-01T00:00:00Z", "updated_at": "2024-01-01T00:00:00Z",`+
			`"bucket": {"id": 123, "name": "Test"}}`, id, id)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     header,
		}, nil
	default:
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{}`)),
			Header:     header,
		}, nil
	}
}

func TestChatListSkipsUnreachableDockChat(t *testing.T) {
	transport := &mockPartialChatTransport{
		dockJSON: `[` +
			`{"name": "chat", "id": 1001, "title": "General", "enabled": true},` +
			`{"name": "chat", "id": 1002, "title": "Moved Chat", "enabled": true},` +
			`{"name": "chat", "id": 1003, "title": "Engineering", "enabled": true}` +
			`]`,
		statuses: map[string]int{"1002": http.StatusNotFound},
	}

	t.Run("json output returns reachable chats with notice", func(t *testing.T) {
		app, buf := newTestAppWithTransport(t, transport)
		app.Flags.Hints = true

		cmd := NewChatCmd()
		err := executeChatCommand(cmd, app, "list")
		require.NoError(t, err)

		var envelope struct {
			Data []struct {
				ID int64 `json:"id"`
			} `json:"data"`
			Summary     string `json:"summary"`
			Notice      string `json:"notice"`
			Breadcrumbs []struct {
				Cmd string `json:"cmd"`
			} `json:"breadcrumbs"`
		}
		require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))

		require.Len(t, envelope.Data, 2)
		assert.Equal(t, int64(1001), envelope.Data[0].ID)
		assert.Equal(t, int64(1003), envelope.Data[1].ID)
		assert.Equal(t, "2 chats in project", envelope.Summary)
		assert.Contains(t, envelope.Notice, "Moved Chat (1002)")
		require.NotEmpty(t, envelope.Breadcrumbs)
	})

	t.Run("quiet output emits diagnostic to stderr", func(t *testing.T) {
		app, _ := newTestAppWithTransport(t, transport)
		var outBuf, errBuf bytes.Buffer
		app.Output = output.New(output.Options{
			Format:    output.FormatQuiet,
			Writer:    &outBuf,
			ErrWriter: &errBuf,
		})

		cmd := NewChatCmd()
		err := executeChatCommand(cmd, app, "list")
		require.NoError(t, err)

		var data []struct {
			ID int64 `json:"id"`
		}
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &data))
		require.Len(t, data, 2)
		assert.Contains(t, errBuf.String(), "Moved Chat (1002)")
	})
}

func TestChatListAllDockChatsUnreachable(t *testing.T) {
	transport := &mockPartialChatTransport{
		dockJSON: `[{"name": "chat", "id": 1002, "title": "Moved Chat", "enabled": true}]`,
		statuses: map[string]int{"1002": http.StatusNotFound},
	}
	app, buf := newTestAppWithTransport(t, transport)
	app.Flags.Hints = true

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "list")
	require.NoError(t, err)

	var envelope struct {
		Data        json.RawMessage `json:"data"`
		Summary     string          `json:"summary"`
		Notice      string          `json:"notice"`
		Breadcrumbs []struct {
			Cmd string `json:"cmd"`
		} `json:"breadcrumbs"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))

	assert.Equal(t, "[]", strings.TrimSpace(string(envelope.Data)))
	assert.Equal(t, "0 chats in project", envelope.Summary)
	assert.Empty(t, envelope.Breadcrumbs)
	assert.Contains(t, envelope.Notice, "Moved Chat (1002)")
}

func TestChatListFailsOnNonNotFoundError(t *testing.T) {
	transport := &mockPartialChatTransport{
		dockJSON: `[` +
			`{"name": "chat", "id": 1001, "title": "General", "enabled": true},` +
			`{"name": "chat", "id": 1002, "title": "Broken", "enabled": true}` +
			`]`,
		statuses: map[string]int{"1002": http.StatusInternalServerError},
	}
	app, _ := newTestAppWithTransport(t, transport)

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "list")
	require.Error(t, err)
	assert.Equal(t, output.CodeAPI, output.AsError(err).Code)
}

func TestChatListRoomFlagStillFailsOn404(t *testing.T) {
	transport := &mockPartialChatTransport{
		dockJSON: `[{"name": "chat", "id": 1002, "title": "Moved Chat", "enabled": true}]`,
		statuses: map[string]int{"1002": http.StatusNotFound},
	}
	app, _ := newTestAppWithTransport(t, transport)

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "list", "--room", "1002")
	require.Error(t, err)
	assert.Equal(t, output.CodeNotFound, output.AsError(err).Code)
}

func TestChatListSkippedChatTitleSanitization(t *testing.T) {
	transport := &mockPartialChatTransport{
		dockJSON: `[` +
			`{"name": "chat", "id": 1001, "title": "General", "enabled": true},` +
			`{"name": "chat", "id": 1002, "title": "", "enabled": true},` +
			`{"name": "chat", "id": 1003, "title": "\u001b[31m\u001b[0m", "enabled": true},` +
			`{"name": "chat", "id": 1004, "title": "Bad\n\u001b[31mTitle\u001b[0m", "enabled": true}` +
			`]`,
		statuses: map[string]int{
			"1002": http.StatusNotFound,
			"1003": http.StatusNotFound,
			"1004": http.StatusNotFound,
		},
	}

	t.Run("json notice", func(t *testing.T) {
		app, buf := newTestAppWithTransport(t, transport)

		cmd := NewChatCmd()
		err := executeChatCommand(cmd, app, "list")
		require.NoError(t, err)

		var envelope struct {
			Notice string `json:"notice"`
		}
		require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))

		assert.Contains(t, envelope.Notice, "#1002")
		assert.Contains(t, envelope.Notice, "#1003")
		assert.Contains(t, envelope.Notice, "Bad Title (1004)")
		assert.NotContains(t, envelope.Notice, "\x1b")
		assert.NotContains(t, envelope.Notice, "\n")
	})

	t.Run("quiet stderr", func(t *testing.T) {
		app, _ := newTestAppWithTransport(t, transport)
		var outBuf, errBuf bytes.Buffer
		app.Output = output.New(output.Options{
			Format:    output.FormatQuiet,
			Writer:    &outBuf,
			ErrWriter: &errBuf,
		})

		cmd := NewChatCmd()
		err := executeChatCommand(cmd, app, "list")
		require.NoError(t, err)

		stderr := strings.TrimSpace(errBuf.String())
		assert.Contains(t, stderr, "#1002")
		assert.Contains(t, stderr, "#1003")
		assert.Contains(t, stderr, "Bad Title (1004)")
		assert.NotContains(t, stderr, "\x1b")
		assert.NotContains(t, stderr, "\n")
	})
}

// mockSingleChatTransport returns a project with one chat dock entry.
type mockSingleChatTransport struct{}

func (t *mockSingleChatTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	var body string
	switch {
	case strings.Contains(req.URL.Path, "/projects.json"):
		body = `[{"id": 123, "name": "Test Project"}]`
	case strings.Contains(req.URL.Path, "/projects/123"):
		body = `{"id": 123, "dock": [{"name": "chat", "id": 501, "title": "Team Chat", "enabled": true}]}`
	case strings.HasSuffix(req.URL.Path, "/chats/501.json"):
		body = `{"id": 501, "title": "Team Chat", "type": "Chat::Transcript", "status": "active",` +
			`"visible_to_clients": false, "inherits_status": true,` +
			`"url": "https://example.com", "app_url": "https://example.com",` +
			`"created_at": "2024-01-01T00:00:00Z", "updated_at": "2024-01-01T00:00:00Z"}`
	default:
		body = `{}`
	}

	return &http.Response{
		StatusCode: 200,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     header,
	}, nil
}

// mockChatListAllTransport handles the account-wide chat list endpoint.
type mockChatListAllTransport struct{}

func (t *mockChatListAllTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	if strings.HasSuffix(req.URL.Path, "/chats.json") {
		body := `[{"id": 789, "title": "General", "type": "Chat::Transcript"}]`
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     header,
		}, nil
	}

	return &http.Response{
		StatusCode: 200,
		Body:       io.NopCloser(strings.NewReader(`{}`)),
		Header:     header,
	}, nil
}

// TestChatListAllBreadcrumbSyntax verifies that --all breadcrumbs use
// --room flag syntax, not the old positional syntax.
func TestChatListAllBreadcrumbSyntax(t *testing.T) {
	app, buf := newTestAppWithTransport(t, &mockChatListAllTransport{})
	app.Flags.Hints = true

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "list", "--all")
	require.NoError(t, err)

	var envelope struct {
		Notice      string `json:"notice"`
		Breadcrumbs []struct {
			Cmd string `json:"cmd"`
		} `json:"breadcrumbs"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))
	require.NotEmpty(t, envelope.Breadcrumbs)

	for _, bc := range envelope.Breadcrumbs {
		assert.Contains(t, bc.Cmd, "--room")
		assert.NotContains(t, bc.Cmd, "chat <id> messages")
	}
	assert.Contains(t, envelope.Notice, "Pings are not listed here")
	assert.Contains(t, envelope.Notice, "basecamp pings list")
}

// mockChatMessagesTransport returns a fixed set of 5 campfire lines (newest-first)
// and captures the query parameters sent on the lines request.
type mockChatMessagesTransport struct {
	capturedSort      string
	capturedDirection string
}

func (t *mockChatMessagesTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	if req.Method == "GET" {
		var body string
		switch {
		case strings.Contains(req.URL.Path, "/projects.json"):
			body = `[{"id": 123, "name": "Test Project"}]`
		case strings.Contains(req.URL.Path, "/projects/") && !strings.Contains(req.URL.Path, "/chats/"):
			body = `{"id": 123, "dock": [{"name": "chat", "id": 789, "enabled": true}]}`
		case strings.Contains(req.URL.Path, "/lines.json"):
			t.capturedSort = req.URL.Query().Get("sort")
			t.capturedDirection = req.URL.Query().Get("direction")
			body = `[
				{"id": 1, "content": "msg1", "created_at": "2026-01-01T00:05:00Z"},
				{"id": 2, "content": "msg2", "created_at": "2026-01-01T00:04:00Z"},
				{"id": 3, "content": "msg3", "created_at": "2026-01-01T00:03:00Z"},
				{"id": 4, "content": "msg4", "created_at": "2026-01-01T00:02:00Z"},
				{"id": 5, "content": "msg5", "created_at": "2026-01-01T00:01:00Z"}
			]`
		default:
			body = `{}`
		}
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     header,
			Request:    req,
		}, nil
	}

	return nil, errors.New("unexpected request")
}

// TestChatMessagesLimitReturnsNewest verifies that --limit returns the
// first N items from the API (newest-first order) rather than the last N,
// and that sort/direction params are sent to request newest-first.
func TestChatMessagesLimitReturnsNewest(t *testing.T) {
	transport := &mockChatMessagesTransport{}
	app, buf := newTestAppWithTransport(t, transport)

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "messages", "--limit", "3", "--room", "789")
	require.NoError(t, err)

	// Verify sort params request newest-first from the API
	assert.Equal(t, "created_at", transport.capturedSort)
	assert.Equal(t, "desc", transport.capturedDirection)

	var envelope struct {
		Data []struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))
	require.Len(t, envelope.Data, 3)

	ids := []int64{envelope.Data[0].ID, envelope.Data[1].ID, envelope.Data[2].ID}
	assert.Equal(t, []int64{3, 2, 1}, ids, "should display in chronological order (oldest to newest)")
}

// TestChatMessagesLimitPaginates verifies that requesting more than one
// page of results actually follows pagination via Link headers.
func TestChatMessagesLimitPaginates(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	pages := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch {
		case strings.Contains(r.URL.Path, "/projects.json"):
			fmt.Fprint(w, `[{"id": 123, "name": "Test Project"}]`)
		case strings.Contains(r.URL.Path, "/projects/") && !strings.Contains(r.URL.Path, "/chats/"):
			fmt.Fprint(w, `{"id": 123, "dock": [{"name": "chat", "id": 789, "enabled": true}]}`)
		case strings.Contains(r.URL.Path, "/lines.json"):
			pages++
			baseURL := fmt.Sprintf("http://%s%s", r.Host, r.URL.Path)
			page := r.URL.Query().Get("page")
			switch page {
			case "3":
				fmt.Fprint(w, `[
					{"id": 11, "content": "msg11", "created_at": "2026-01-01T00:00:00Z"},
					{"id": 12, "content": "msg12", "created_at": "2025-12-31T23:59:59Z"},
					{"id": 13, "content": "msg13", "created_at": "2025-12-31T23:59:58Z"},
					{"id": 14, "content": "msg14", "created_at": "2025-12-31T23:59:57Z"},
					{"id": 15, "content": "msg15", "created_at": "2025-12-31T23:59:56Z"}
				]`)
			case "2":
				w.Header().Set("Link", `<`+baseURL+`?page=3>; rel="next"`)
				fmt.Fprint(w, `[
					{"id": 6, "content": "msg6", "created_at": "2026-01-01T00:00:05Z"},
					{"id": 7, "content": "msg7", "created_at": "2026-01-01T00:00:04Z"},
					{"id": 8, "content": "msg8", "created_at": "2026-01-01T00:00:03Z"},
					{"id": 9, "content": "msg9", "created_at": "2026-01-01T00:00:02Z"},
					{"id": 10, "content": "msg10", "created_at": "2026-01-01T00:00:01Z"}
				]`)
			default:
				w.Header().Set("Link", `<`+baseURL+`?page=2>; rel="next"`)
				w.Header().Set("X-Total-Count", "15")
				fmt.Fprint(w, `[
					{"id": 1, "content": "msg1", "created_at": "2026-01-01T00:05:00Z"},
					{"id": 2, "content": "msg2", "created_at": "2026-01-01T00:04:00Z"},
					{"id": 3, "content": "msg3", "created_at": "2026-01-01T00:03:00Z"},
					{"id": 4, "content": "msg4", "created_at": "2026-01-01T00:02:00Z"},
					{"id": 5, "content": "msg5", "created_at": "2026-01-01T00:01:00Z"}
				]`)
			}
		default:
			fmt.Fprint(w, `{}`)
		}
	}))
	t.Cleanup(server.Close)

	buf := &bytes.Buffer{}
	cfg := &config.Config{
		AccountID: "99999",
		ProjectID: "123",
	}

	sdkClient := basecamp.NewClient(
		&basecamp.Config{BaseURL: server.URL},
		&chatTestTokenProvider{},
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

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "messages", "--limit", "8", "--room", "789")
	require.NoError(t, err)

	var envelope struct {
		Data []struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))
	require.Len(t, envelope.Data, 8, "should collect 8 messages across two pages")
	// API returns newest-first (id 1 = newest), then slices.Reverse gives chronological
	for i, msg := range envelope.Data {
		assert.Equal(t, int64(8-i), msg.ID, "message %d should have ID %d (chronological order)", i, 8-i)
	}
	// With nil opts (old bug), the SDK default of 100 would exhaust all 3 pages.
	// With Limit: 8, the SDK stops after page 2 (10 items collected >= 8).
	assert.Equal(t, 2, pages, "should stop after 2 pages, not fetch page 3")
}

// TestChatPostViaSubcommandWithRoomFlag verifies the proper way to post
// to a specific chat: `basecamp chat post <msg> --room <id>`.
func TestChatPostViaSubcommandWithRoomFlag(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatCreateTransport{}
	buf := &bytes.Buffer{}
	cfg := &config.Config{
		AccountID: "99999",
		ProjectID: "123",
	}

	sdkCfg := &basecamp.Config{BaseURL: "https://3.basecampapi.com"}
	sdkClient := basecamp.NewClient(sdkCfg, &chatTestTokenProvider{},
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

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "post", "<b>Hello</b>", "--room", "789", "--content-type", "text/html")
	require.NoError(t, err, "post via subcommand with --room flag should succeed")
	require.NotEmpty(t, transport.capturedBody, "expected request body to be captured")

	var requestBody map[string]any
	err = json.Unmarshal(transport.capturedBody, &requestBody)
	require.NoError(t, err, "expected valid JSON in request body")

	assert.Equal(t, "text/html", requestBody["content_type"],
		"content_type should be sent via subcommand path")
	assert.Equal(t, "<b>Hello</b>", requestBody["content"],
		"content should be passed through subcommand path")
}

// mockChatMentionTransport handles resolver API calls for mentions and captures POST body.
type mockChatMentionTransport struct {
	capturedBody []byte
}

func (t *mockChatMentionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	if req.Method == "GET" {
		var body string
		switch {
		case strings.Contains(req.URL.Path, "/projects.json"):
			body = `[{"id": 123, "name": "Test Project"}]`
		case strings.Contains(req.URL.Path, "/projects/"):
			body = `{"id": 123, "dock": [{"name": "chat", "id": 789, "enabled": true}]}`
		case strings.Contains(req.URL.Path, "/circles/people.json") || strings.Contains(req.URL.Path, "/people/pingable.json"):
			body = `[{"id": 42000, "name": "Jane Smith", "email_address": "jane@example.com", "attachable_sgid": "sgid-jane"}]`
		default:
			body = `{}`
		}
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     header,
		}, nil
	}

	if req.Method == "POST" {
		if req.Body != nil {
			body, _ := io.ReadAll(req.Body)
			t.capturedBody = body
			req.Body.Close()
		}
		mockResp := `{"id": 999, "content": "Test", "created_at": "2024-01-01T00:00:00Z"}`
		return &http.Response{
			StatusCode: 201,
			Body:       io.NopCloser(strings.NewReader(mockResp)),
			Header:     header,
		}, nil
	}

	return nil, errors.New("unexpected request")
}

// TestChatPostMentionPromotesToHTML verifies that a chat post with @Name
// auto-promotes content type to text/html when mentions are resolved.
func TestChatPostMentionPromotesToHTML(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatMentionTransport{}
	app, _ := newTestAppWithTransport(t, transport)

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "post", "Hey @Jane.Smith, check this")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var requestBody map[string]any
	err = json.Unmarshal(transport.capturedBody, &requestBody)
	require.NoError(t, err)

	// Content type should be promoted to text/html when mentions are present
	assert.Equal(t, "text/html", requestBody["content_type"],
		"content_type should be promoted to text/html when mentions are resolved")

	content, ok := requestBody["content"].(string)
	require.True(t, ok)
	assert.Contains(t, content, "bc-attachment",
		"content should contain bc-attachment mention tag")
}

// TestChatPostMentionTakesAFullNameWithASpace verifies that "@Jane Smith" is one
// mention, with no last name left behind as text.
func TestChatPostMentionTakesAFullNameWithASpace(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatMentionTransport{}
	app, _ := newTestAppWithTransport(t, transport)

	require.NoError(t, executeChatCommand(NewChatCmd(), app, "post", "Hey @Jane Smith, just testing"))

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.capturedBody, &body))
	content, _ := body["content"].(string)
	assert.Contains(t, content, ">@Jane Smith</bc-attachment>, just testing")
	assert.Equal(t, 1, strings.Count(content, "Smith"))
}

// TestChatPostPlainTextOptOut verifies that --content-type text/plain
// bypasses mention resolution and sends content as-is.
func TestChatPostPlainTextOptOut(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatMentionTransport{}
	app, _ := newTestAppWithTransport(t, transport)

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "post", "Hey @Jane.Smith", "--content-type", "text/plain")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var requestBody map[string]any
	err = json.Unmarshal(transport.capturedBody, &requestBody)
	require.NoError(t, err)

	// Content type should remain text/plain
	assert.Equal(t, "text/plain", requestBody["content_type"],
		"content_type should remain text/plain when explicitly set")

	content, ok := requestBody["content"].(string)
	require.True(t, ok)
	// Mentions should NOT be resolved — raw text preserved
	assert.NotContains(t, content, "bc-attachment",
		"content should not contain bc-attachment when content-type is text/plain")
	assert.Contains(t, content, "@Jane.Smith",
		"@mention should be left as literal text")
}

// mockChatMultiMentionTransport has multiple people but not all — simulating a
// message with valid and invalid @mentions.
type mockChatMultiMentionTransport struct {
	capturedBody []byte
}

func (t *mockChatMultiMentionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	if req.Method == "GET" {
		var body string
		switch {
		case strings.Contains(req.URL.Path, "/projects.json"):
			body = `[{"id": 123, "name": "Test Project"}]`
		case strings.HasSuffix(req.URL.Path, "/projects/123/people.json"):
			// The project's people, where an unpingable agent would be found.
			body = `[{"id": 42000, "name": "Jane Smith", "attachable_sgid": "sgid-jane", "personable_type": "User"}]`
		case strings.Contains(req.URL.Path, "/projects/"):
			body = `{"id": 123, "dock": [{"name": "chat", "id": 789, "enabled": true}]}`
		case strings.Contains(req.URL.Path, "/circles/people.json") || strings.Contains(req.URL.Path, "/people/pingable.json"):
			body = `[
				{"id": 42000, "name": "Jane Smith", "email_address": "jane@example.com", "attachable_sgid": "sgid-jane"},
				{"id": 42001, "name": "John Doe", "email_address": "john@example.com", "attachable_sgid": "sgid-john"}
			]`
		default:
			body = `{}`
		}
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     header,
		}, nil
	}

	if req.Method == "POST" {
		if req.Body != nil {
			body, _ := io.ReadAll(req.Body)
			t.capturedBody = body
			req.Body.Close()
		}
		mockResp := `{"id": 999, "content": "Test", "created_at": "2024-01-01T00:00:00Z"}`
		return &http.Response{
			StatusCode: 201,
			Body:       io.NopCloser(strings.NewReader(mockResp)),
			Header:     header,
		}, nil
	}

	return nil, errors.New("unexpected request")
}

// TestChatPostMixedValidInvalidMentions verifies that a message with both
// valid and invalid @mentions is posted with valid ones resolved and invalid
// ones left as plain text, plus a notice in the response.
func TestChatPostMixedValidInvalidMentions(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatMultiMentionTransport{}
	app, buf := newTestAppWithTransport(t, transport)

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "post", "Hey @Jane.Smith and @Bobby, check this",
		"--room", "789", "--in", "123")
	require.NoError(t, err, "post with mixed mentions should succeed")
	require.NotEmpty(t, transport.capturedBody)

	// The message should have been posted
	var requestBody map[string]any
	err = json.Unmarshal(transport.capturedBody, &requestBody)
	require.NoError(t, err)

	content, ok := requestBody["content"].(string)
	require.True(t, ok)

	// Valid mention should be resolved
	assert.Contains(t, content, "bc-attachment",
		"valid mention should be resolved to bc-attachment")
	assert.Contains(t, content, "sgid-jane",
		"Jane's SGID should be in the content")

	// Invalid mention should be left as plain text
	assert.Contains(t, content, "@Bobby",
		"unresolved mention should remain as plain text")

	// Response should include a notice about unresolved mentions
	var envelope map[string]any
	err = json.Unmarshal(buf.Bytes(), &envelope)
	require.NoError(t, err)
	notice, _ := envelope["notice"].(string)
	assert.Contains(t, notice, "@Bobby",
		"notice should mention the unresolved @Bobby")
}

// TestChatPostAllInvalidMentionsStillPosts verifies that when all @mentions
// are invalid, the message is still posted as HTML with mentions as plain text.
// This catches a regression where all-unresolved mentions would silently fall
// back to plain-text delivery, dropping any markdown-to-HTML conversion.
func TestChatPostAllInvalidMentionsStillPosts(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatMultiMentionTransport{}
	app, _ := newTestAppWithTransport(t, transport)

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "post", "Hey @Nobody and @Ghost",
		"--room", "789", "--in", "123")
	require.NoError(t, err, "post with all invalid mentions should succeed")
	require.NotEmpty(t, transport.capturedBody, "message should still be posted")

	var requestBody map[string]any
	err = json.Unmarshal(transport.capturedBody, &requestBody)
	require.NoError(t, err)

	// Content type must be promoted to text/html even when all mentions are
	// unresolved, because the markdown-to-HTML conversion already happened.
	assert.Equal(t, "text/html", requestBody["content_type"],
		"content_type should be text/html even with all unresolved mentions")
}

// TestChatPostAgentModeWarningOnStderr verifies that in quiet/agent mode,
// the unresolved mention warning appears on stderr while stdout contains
// data-only JSON (no envelope).
func TestChatPostAgentModeWarningOnStderr(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatMultiMentionTransport{}
	app, _ := newTestAppWithTransport(t, transport)

	// Override output to FormatQuiet with separate stdout/stderr buffers
	var stdout, stderr bytes.Buffer
	app.Output = output.New(output.Options{
		Format:    output.FormatQuiet,
		Writer:    &stdout,
		ErrWriter: &stderr,
	})

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "post", "Hey @Jane.Smith and @Bobby, check this",
		"--room", "789", "--in", "123")
	require.NoError(t, err)

	// stdout should contain data-only JSON (no envelope wrapper)
	var data map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &data))
	_, hasOK := data["ok"]
	assert.False(t, hasOK, "quiet mode should not include envelope ok field")

	// stderr should contain the diagnostic warning
	assert.Contains(t, stderr.String(), "notice: Unresolved mentions left as text: @Bobby")
}

// TestChatPostUnknownHyphenatedNameIsReported verifies that an @mention with a
// hyphen is named whole in the notice, and never mentions whoever has the part
// before the hyphen.
func TestChatPostUnknownHyphenatedNameIsReported(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatMultiMentionTransport{}
	app, out := newTestAppWithTransport(t, transport)

	require.NoError(t, executeChatCommand(NewChatCmd(), app, "post", "Hey @Jane-Roe, check this"))

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.capturedBody, &body))
	assert.Contains(t, body["content"], "Hey @Jane-Roe, check this")
	assert.NotContains(t, body["content"], "bc-attachment")
	assert.Contains(t, out.String(), "Unresolved mentions left as text: @Jane-Roe")
}

// TestChatDeleteReturnsDeletedPayload verifies that delete returns {"deleted": true, "id": "..."}.
// mockChatUpdateTransport handles resolver GETs, a line read (chat line and
// delete use it), and the PUT update, which answers with the line. It also
// serves pingable people for mention-resolution tests.
type mockChatUpdateTransport struct {
	capturedMethod string
	capturedPath   string
	capturedBody   []byte
}

func (t *mockChatUpdateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	if req.Method == "GET" {
		var body string
		switch {
		case strings.Contains(req.URL.Path, "/projects.json"):
			body = `[{"id": 123, "name": "Test Project"}]`
		case strings.Contains(req.URL.Path, "/projects/"):
			body = `{"id": 123, "dock": [{"name": "chat", "id": 789, "enabled": true}]}`
		case strings.Contains(req.URL.Path, "/circles/people.json") || strings.Contains(req.URL.Path, "/people/pingable.json"):
			body = `[{"id": 42000, "name": "Jane Smith", "email_address": "jane@example.com", "attachable_sgid": "sgid-jane"}]`
		case strings.Contains(req.URL.Path, "/lines/"):
			body = `{"id": 111, "content": "Edited!", "type": "Chat::Lines::Text", "creator": {"id": 1, "name": "Tester"}}`
		default:
			body = `{}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: header}, nil
	}

	if req.Method == "PUT" {
		t.capturedMethod = req.Method
		t.capturedPath = req.URL.Path
		if req.Body != nil {
			t.capturedBody, _ = io.ReadAll(req.Body)
			req.Body.Close()
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"id": 111, "content": "Edited!", "type": "Chat::Lines::Text", "creator": {"id": 1, "name": "Tester"}}`)), Header: header}, nil
	}

	return nil, errors.New("unexpected request")
}

func TestChatUpdateSendsPutAndReturnsLine(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatUpdateTransport{}
	app, buf := newChatDeleteTestApp(transport)

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "update", "111", "Edited!")
	require.NoError(t, err)

	assert.Equal(t, "PUT", transport.capturedMethod)
	assert.Contains(t, transport.capturedPath, "/lines/111")

	var requestBody map[string]any
	require.NoError(t, json.Unmarshal(transport.capturedBody, &requestBody))
	// Default mode converts Markdown to HTML unconditionally (edits always render
	// as rich text), so the wire content is the converted HTML, not the raw input.
	assert.Equal(t, richtext.MarkdownToHTML("Edited!"), requestBody["content"])
	_, hasContentType := requestBody["content_type"]
	assert.False(t, hasContentType, "content_type is never sent on the wire — the SDK PUT carries only content")

	var envelope map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))
	data, ok := envelope["data"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, float64(111), data["id"])
}

// TestChatUpdateConvertsMarkdownWithoutMention is the F1 regression: plain
// Markdown with no @mention must still be converted to HTML. The earlier
// implementation only assigned the converted HTML when mention resolution
// changed the string, so "**bold**" with no mention was sent raw to an
// endpoint that always renders rich text.
func TestChatUpdateConvertsMarkdownWithoutMention(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatUpdateTransport{}
	app, _ := newChatDeleteTestApp(transport)

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "update", "111", "**bold**")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var requestBody map[string]any
	require.NoError(t, json.Unmarshal(transport.capturedBody, &requestBody))
	content, ok := requestBody["content"].(string)
	require.True(t, ok)
	assert.Contains(t, content, "<strong>bold</strong>",
		"markdown must be converted to HTML even without a mention")
}

// TestChatUpdateMentionPromotesToHTML verifies that an @mention in content
// auto-promotes to text/html and resolves to a bc-attachment tag, mirroring
// chat post behavior.
func TestChatUpdateMentionPromotesToHTML(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatUpdateTransport{}
	app, _ := newChatDeleteTestApp(transport)

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "update", "111", "Hey @Jane.Smith, see this")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var requestBody map[string]any
	require.NoError(t, json.Unmarshal(transport.capturedBody, &requestBody))

	content, ok := requestBody["content"].(string)
	require.True(t, ok)
	assert.Contains(t, content, "bc-attachment",
		"content should contain bc-attachment mention tag")
}

// TestChatUpdatePlainTextOptOut verifies that --content-type text/plain
// bypasses mention resolution and sends content as-is.
func TestChatUpdatePlainTextOptOut(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatUpdateTransport{}
	app, _ := newChatDeleteTestApp(transport)

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "update", "111", "Hey @Jane.Smith", "--content-type", "text/plain")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var requestBody map[string]any
	require.NoError(t, json.Unmarshal(transport.capturedBody, &requestBody))

	content, ok := requestBody["content"].(string)
	require.True(t, ok)
	assert.NotContains(t, content, "bc-attachment",
		"content should not contain bc-attachment when content-type is text/plain")
	assert.Contains(t, content, "@Jane.Smith",
		"@mention should be left as literal text")
}

// TestChatUpdatePlainTextSerializesLiterally is the F2 literal case: text/plain
// serializes via richtext.PlainToHTML, so HTML-special characters are escaped
// (rendered as typed, not interpreted) and line breaks are preserved as <br>
// inside the paragraph, where Basecamp's editor keeps them.
func TestChatUpdatePlainTextSerializesLiterally(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatUpdateTransport{}
	app, _ := newChatDeleteTestApp(transport)

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "update", "111", "<strong>x</strong>\nline2", "--content-type", "text/plain")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var requestBody map[string]any
	require.NoError(t, json.Unmarshal(transport.capturedBody, &requestBody))

	content, ok := requestBody["content"].(string)
	require.True(t, ok)
	assert.Contains(t, content, "&lt;strong&gt;x&lt;/strong&gt;<br>line2</p>",
		"HTML-special characters should be escaped and the line break kept inline within the paragraph")
	assert.NotContains(t, content, "bc-attachment",
		"text/plain skips mention resolution")
}

// TestChatUpdateRejectsUnknownContentType is the F2 validation case: an
// unsupported --content-type fails fast with a usage error and issues no
// request (replacing the content-type validation lost when UpdateLineOptions
// was dropped).
func TestChatUpdateRejectsUnknownContentType(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatUpdateTransport{}
	app, _ := newChatDeleteTestApp(transport)

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "update", "111", "x", "--content-type", "application/json")
	require.Error(t, err)

	var e *output.Error
	require.ErrorAs(t, err, &e)
	assert.Equal(t, output.CodeUsage, e.Code)
	assert.Empty(t, transport.capturedMethod, "no request should be issued for an invalid content-type")
}

// TestChatUpdateExtractsChatIDFromURL verifies that pasting a chat-line URL
// targets the chat referenced by the URL rather than falling back to --room or
// the project's default chat — important for projects with multiple campfires.
func TestChatUpdateExtractsChatIDFromURL(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatUpdateTransport{}
	app, _ := newChatDeleteTestApp(transport)

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app,
		"update",
		"https://3.basecamp.com/0099999/buckets/123/chats/456@111",
		"Edited via URL")
	require.NoError(t, err)

	// PUT should target /chats/456/lines/111 — the chat ID came from the URL,
	// not from --room or the dock default (789).
	assert.Equal(t, "PUT", transport.capturedMethod)
	assert.Contains(t, transport.capturedPath, "/chats/456/lines/111")
}

// TestChatUpdateRejectsAccountMismatch verifies a chat-line URL whose account
// differs from the configured account is refused rather than silently edited in
// the configured account.
func TestChatUpdateRejectsAccountMismatch(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatUpdateTransport{}
	app, _ := newChatDeleteTestApp(transport) // configured account is 99999

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app,
		"update",
		"https://3.basecamp.com/0088888/buckets/123/chats/456@111",
		"Edited via URL")
	require.Error(t, err)

	var e *output.Error
	require.ErrorAs(t, err, &e)
	assert.Equal(t, output.CodeUsage, e.Code)
	assert.Empty(t, transport.capturedMethod, "no request should be issued on account mismatch")
}

// TestChatUpdateRejectsCollectionURL verifies a room's line-collection URL
// (/chats/{c}/lines, no line ID) is refused rather than misread as line {c}.
func TestChatUpdateRejectsCollectionURL(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatUpdateTransport{}
	app, _ := newChatDeleteTestApp(transport) // configured account is 99999

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app,
		"update",
		"https://3.basecamp.com/0099999/buckets/123/chats/789/lines",
		"Edited via URL")
	require.Error(t, err)

	var e *output.Error
	require.ErrorAs(t, err, &e)
	assert.Equal(t, output.CodeUsage, e.Code)
	assert.Empty(t, transport.capturedMethod, "no request should be issued for a collection URL")
}

// TestChatUpdateRejectsUntrustedHost verifies a chat-line URL on an
// attacker-controlled host is refused even though the host-agnostic router
// would otherwise parse it.
func TestChatUpdateRejectsUntrustedHost(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatUpdateTransport{}
	app, _ := newChatDeleteTestApp(transport)

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app,
		"update",
		"https://evil.example/99999/buckets/123/chats/456/lines/111",
		"Edited via URL")
	require.Error(t, err)

	var e *output.Error
	require.ErrorAs(t, err, &e)
	assert.Equal(t, output.CodeUsage, e.Code)
	assert.Empty(t, transport.capturedMethod, "no request should be issued for an untrusted host")
}

// TestChatUpdateWithRoomNoProject verifies that supplying --room with no
// default/flag project edits directly — project resolution (which would fail
// non-interactively or prompt uselessly) is skipped because the PUT only needs
// the chat and line IDs.
func TestChatUpdateWithRoomNoProject(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatUpdateTransport{}
	buf := &bytes.Buffer{}
	cfg := &config.Config{AccountID: "99999"} // deliberately no ProjectID

	sdkClient := basecamp.NewClient(&basecamp.Config{BaseURL: "https://3.basecampapi.com"}, &chatTestTokenProvider{},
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
		Output: output.New(output.Options{Format: output.FormatJSON, Writer: buf}),
	}

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "update", "111", "fix", "--room", "789")
	require.NoError(t, err)

	assert.Equal(t, "PUT", transport.capturedMethod)
	assert.Contains(t, transport.capturedPath, "/chats/789/lines/111")
}

// mockChatUpdateProjectFailTransport serves the PUT and the line re-fetch but
// fails project resolution (GET /projects...), simulating a stale/inaccessible
// saved default project.
type mockChatUpdateProjectFailTransport struct {
	capturedMethod string
	capturedPath   string
}

func (t *mockChatUpdateProjectFailTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	if req.Method == "GET" {
		if strings.Contains(req.URL.Path, "/projects") {
			return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader(`{"error":"boom"}`)), Header: header}, nil
		}
		if strings.Contains(req.URL.Path, "/lines/") {
			return nil, errors.New("unexpected read of the line: the update answers with it")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{}`)), Header: header}, nil
	}
	if req.Method == "PUT" {
		t.capturedMethod = req.Method
		t.capturedPath = req.URL.Path
		if req.Body != nil {
			io.ReadAll(req.Body)
			req.Body.Close()
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"id": 111, "content": "Edited!", "type": "Chat::Lines::Text", "creator": {"id": 1, "name": "Tester"}}`)), Header: header}, nil
	}
	return nil, errors.New("unexpected request")
}

// TestChatUpdateRoomStaleDefaultProjectStillEdits verifies that when --room is
// supplied, a stale/unreachable saved default project does not fail the edit:
// project resolution (breadcrumb-only) happens best-effort after the PUT.
func TestChatUpdateRoomStaleDefaultProjectStillEdits(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatUpdateProjectFailTransport{}
	app, _ := newChatDeleteTestApp(transport) // config has ProjectID "123"

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "update", "111", "fix", "--room", "789")
	require.NoError(t, err, "a stale/unreachable default project must not fail the edit path")

	assert.Equal(t, "PUT", transport.capturedMethod)
	assert.Contains(t, transport.capturedPath, "/chats/789/lines/111")
}

// TestChatUpdateRejectsMissingIDArg verifies that invoking update with no args
// returns a purpose-specific usage error (not Cobra's generic arg error, which
// root.go would rewrite into a misleading "Todo ID(s) required").
func TestChatUpdateRejectsMissingIDArg(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatUpdateTransport{}
	app, _ := newChatDeleteTestApp(transport)
	app.Flags.Agent = true // structured usage error instead of help text

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "update")
	require.Error(t, err)

	var e *output.Error
	require.ErrorAs(t, err, &e)
	assert.Equal(t, output.CodeUsage, e.Code)
	assert.Contains(t, e.Message, "<id|url>")
	assert.Empty(t, transport.capturedMethod, "no request should be issued when the id/url arg is missing")
}

func TestChatUpdateRejectsEmptyContent(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatUpdateTransport{}
	app, _ := newChatDeleteTestApp(transport)
	app.Flags.Agent = true // forces structured ErrUsageHint instead of help text

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "update", "111", "")
	require.Error(t, err)
	assert.Empty(t, transport.capturedMethod, "no PUT should be issued when content is empty")
}

func TestChatDeleteReturnsDeletedPayload(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatDeleteTransport{}
	app, buf := newChatDeleteTestApp(transport)
	app.Flags.Agent = true // skip confirmation prompt

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "delete", "111", "--force")
	require.NoError(t, err)

	assert.Equal(t, "DELETE", transport.capturedMethod)

	var envelope map[string]any
	err = json.Unmarshal(buf.Bytes(), &envelope)
	require.NoError(t, err)

	data, ok := envelope["data"].(map[string]any)
	require.True(t, ok, "expected data object in envelope")
	assert.Equal(t, true, data["deleted"])
	assert.Equal(t, "111", data["id"])
}

// TestChatDeleteRequiresForceInAgentMode is the inverse of what this test used
// to assert. Agent mode skips the confirmation prompt — that part is unchanged
// and correct — but it used to then delete anyway, so `basecamp chat delete
// <id> --agent` permanently destroyed a message with no statement of intent
// anywhere in the invocation and nobody in a position to object. Skipping the
// prompt is not the same as answering it.
func TestChatDeleteRequiresForceInAgentMode(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &countingChatTransport{inner: &mockChatDeleteTransport{}}
	app, _ := newChatDeleteTestApp(transport)
	app.Flags.Agent = true // machine output — no prompt

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "delete", "111")
	require.Error(t, err)

	outErr := output.AsError(err)
	require.NotNil(t, outErr)
	assert.Equal(t, output.CodeUsage, outErr.Code)
	assert.Contains(t, outErr.Hint, "--force")
	assert.Zero(t, transport.requests, "nothing should have been requested, let alone deleted")
}

// TestChatDeleteForceSkipsPrompt verifies that --force bypasses the confirmation
// prompt even when not in machine-output mode.
func TestChatDeleteForceSkipsPrompt(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockChatDeleteTransport{}
	app, _ := newChatDeleteTestApp(transport)
	// Flags.Agent is false — not in machine mode.
	// Test stdout is *bytes.Buffer (not *os.File), so isMachineOutput TTY check
	// falls through to false. Without --force this would attempt tui.ConfirmDangerous.

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "delete", "111", "--force")
	require.NoError(t, err)

	assert.Equal(t, "DELETE", transport.capturedMethod)
	assert.Contains(t, transport.capturedPath, "/lines/")
}

// TestChatDeleteFindsTheChatFromTheLineID verifies that a line ID is enough on
// its own: with no project named, the line's chat comes from its recording, and
// a configured default project neither redirects nor blocks the delete.
func TestChatDeleteFindsTheChatFromTheLineID(t *testing.T) {
	for _, tc := range []struct {
		name           string
		defaultProject string
		bucketType     string
	}{
		{"no default project", "", "Project"},
		{"default project elsewhere", "123", "Project"},
		{"line in a Ping", "", "Circle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, transport := setupRecordingTestApp(t,
				stubRoute{method: http.MethodGet, path: "/99999/recordings/111.json", status: http.StatusOK,
					body: `{"id":111,"type":"Chat::Lines::RichText","parent":{"id":222,"type":"Chat::Transcript"},"bucket":{"id":333,"type":"` + tc.bucketType + `"}}`},
				stubRoute{method: http.MethodDelete, path: "/99999/chats/222/lines/111.json", status: http.StatusNoContent},
			)
			app.Config.ProjectID = tc.defaultProject
			app.Flags.Hints = true
			buf := &bytes.Buffer{}
			app.Output = output.New(output.Options{Format: output.FormatJSON, Writer: buf})

			require.NoError(t, executeChatCommand(NewChatCmd(), app, "delete", "111", "--force"))

			calls := transport.recorded()
			require.Len(t, calls, 2)
			assert.Equal(t, http.MethodDelete, calls[1].Method)
			assert.Contains(t, buf.String(), "basecamp chat messages --room 222 --in 333")
		})
	}
}

// TestChatDeleteWithRoomNeedsNoProject verifies that --room, which with the line
// ID is all the delete takes, is used as given, without a lookup. The follow-up
// needs a project, so it is left out unless a default will supply one.
func TestChatDeleteWithRoomNeedsNoProject(t *testing.T) {
	for _, tc := range []struct {
		name           string
		defaultProject string
		wantFollowUp   bool
	}{
		{"no default project", "", false},
		{"default project", "123", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, transport := setupRecordingTestApp(t,
				stubRoute{method: http.MethodDelete, path: "/99999/chats/222/lines/111.json", status: http.StatusNoContent},
			)
			app.Config.ProjectID = tc.defaultProject
			app.Flags.Hints = true
			buf := &bytes.Buffer{}
			app.Output = output.New(output.Options{Format: output.FormatJSON, Writer: buf})

			require.NoError(t, executeChatCommand(NewChatCmd(), app, "delete", "111", "--room", "222", "--force"))

			assert.Len(t, transport.recorded(), 1)
			assert.Equal(t, tc.wantFollowUp, strings.Contains(buf.String(), `"basecamp chat messages --room 222"`))
		})
	}
}

// TestChatDeleteKeepsToANamedProject verifies that --in still means that
// project's chat, rather than wherever the line turns out to be.
func TestChatDeleteKeepsToANamedProject(t *testing.T) {
	transport := &mockTwoRoomChatTransport{}
	t.Setenv("BASECAMP_NO_KEYRING", "1")
	app, _ := newChatDeleteTestApp(transport)

	err := executeChatCommand(NewChatCmd(), app, "delete", "111", "--in", "123", "--force")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Multiple chat rooms found")
	assert.Empty(t, transport.linePaths)
}

// TestChatDeleteRefusesAnIDItCannotPlace verifies that nothing is deleted when
// the ID is not a chat line's, is not found, or comes back without its chat.
func TestChatDeleteRefusesAnIDItCannotPlace(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		code   string
	}{
		{"a to-do", http.StatusOK, `{"id":111,"type":"Todo","parent":{"id":222,"type":"Todolist"},"bucket":{"id":333,"type":"Project"}}`, output.CodeUsage},
		{"a line without its chat", http.StatusOK, `{"id":111,"type":"Chat::Lines::Text","bucket":{"id":333,"type":"Project"}}`, output.CodeUsage},
		{"not found", http.StatusNotFound, `{}`, output.CodeNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, transport := setupRecordingTestApp(t,
				stubRoute{method: http.MethodGet, path: "/99999/recordings/111.json", status: tc.status, body: tc.body},
			)

			err := executeChatCommand(NewChatCmd(), app, "delete", "111", "--force")
			require.Error(t, err)
			assert.Equal(t, tc.code, output.AsError(err).Code)
			for _, call := range transport.recorded() {
				assert.Equal(t, http.MethodGet, call.Method)
			}
		})
	}
}

// mockTwoRoomChatTransport serves a project with two chat rooms, so the
// project has no default room, and records the line requests it is sent.
type mockTwoRoomChatTransport struct {
	linePaths []string
}

func (t *mockTwoRoomChatTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	var status int
	var body string
	switch {
	case req.Method == "GET" && strings.Contains(req.URL.Path, "/projects.json"):
		status, body = 200, `[{"id": 123, "name": "Test Project"}]`
	case req.Method == "GET" && strings.Contains(req.URL.Path, "/projects/"):
		status, body = 200, `{"id": 123, "dock": [`+
			`{"name": "chat", "id": 456, "title": "Campfire", "enabled": true},`+
			`{"name": "chat", "id": 789, "title": "Design", "enabled": true}]}`
	case req.Method == "GET" && strings.Contains(req.URL.Path, "/lines/"):
		t.linePaths = append(t.linePaths, req.Method+" "+req.URL.Path)
		status, body = 200, `{"id": 111, "content": "Hello", "type": "Chat::Lines::Text", "creator": {"id": 1, "name": "Tester"}}`
	case req.Method == "DELETE" && strings.Contains(req.URL.Path, "/lines/"):
		t.linePaths = append(t.linePaths, req.Method+" "+req.URL.Path)
		status = 204
	case req.Method == "GET":
		status, body = 200, `{}`
	default:
		return nil, errors.New("unexpected request")
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: header}, nil
}

// TestChatLineURLTargetsItsRoom verifies that a chat-line URL reaches the room
// it names in a project with more than one, where there is no default room to
// fall back on.
func TestChatLineURLTargetsItsRoom(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{
			name: "line with a slash URL",
			args: []string{"line", "https://3.basecamp.com/0099999/buckets/123/chats/789/lines/111"},
			want: "GET /99999/chats/789/lines/111.json",
		},
		{
			name: "line with an @ URL",
			args: []string{"line", "https://3.basecamp.com/0099999/buckets/123/chats/789@111"},
			want: "GET /99999/chats/789/lines/111.json",
		},
		{
			name: "line URL wins over --room",
			args: []string{"line", "https://3.basecamp.com/0099999/buckets/123/chats/789/lines/111", "--room", "456"},
			want: "GET /99999/chats/789/lines/111.json",
		},
		{
			name: "line with a URL from app.basecamp.com",
			args: []string{"line", "https://app.basecamp.com/0099999/buckets/123/chats/789/lines/111"},
			want: "GET /99999/chats/789/lines/111.json",
		},
		{
			name: "delete with a URL",
			args: []string{"delete", "https://3.basecamp.com/0099999/buckets/123/chats/789/lines/111", "--force"},
			want: "DELETE /99999/chats/789/lines/111.json",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BASECAMP_NO_KEYRING", "1")

			transport := &mockTwoRoomChatTransport{}
			app, _ := newChatDeleteTestApp(transport)

			err := executeChatCommand(NewChatCmd(), app, tc.args...)
			require.NoError(t, err)
			assert.Equal(t, []string{tc.want}, transport.linePaths)
		})
	}
}

// TestChatLineRefusesARoomsLinesURL verifies that a room's line-collection URL,
// which parses with the room's ID where a line's belongs, is refused before
// any request rather than read as line {c} (Copilot on #807).
func TestChatLineRefusesARoomsLinesURL(t *testing.T) {
	for _, args := range [][]string{
		{"line", "https://3.basecamp.com/0099999/buckets/123/chats/789/lines"},
		{"delete", "https://3.basecamp.com/0099999/buckets/123/chats/789/lines", "--force"},
	} {
		t.Run(args[0], func(t *testing.T) {
			t.Setenv("BASECAMP_NO_KEYRING", "1")

			transport := &mockTwoRoomChatTransport{}
			app, _ := newChatDeleteTestApp(transport)

			err := executeChatCommand(NewChatCmd(), app, args...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "expected a chat-line ID or URL")
			assert.Empty(t, transport.linePaths)
		})
	}
}

// TestChatLineHoldsAURLToChatUpdatesChecks verifies that chat line and chat
// delete refuse, before any request, a URL from an untrusted host or another
// account, as chat update does (Copilot on #807).
func TestChatLineHoldsAURLToChatUpdatesChecks(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"line from an untrusted host", []string{"line", "https://evil.example.com/99999/buckets/123/chats/789/lines/111"}, "untrusted host"},
		{"delete from an untrusted host", []string{"delete", "https://evil.example.com/99999/buckets/123/chats/789/lines/111", "--force"}, "untrusted host"},
		{"line from another account", []string{"line", "https://3.basecamp.com/0088888/buckets/123/chats/789/lines/111"}, "does not match the configured account 99999"},
		{"delete from another account", []string{"delete", "https://3.basecamp.com/0088888/buckets/123/chats/789/lines/111", "--force"}, "does not match the configured account 99999"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BASECAMP_NO_KEYRING", "1")

			transport := &mockTwoRoomChatTransport{}
			app, _ := newChatDeleteTestApp(transport)

			err := executeChatCommand(NewChatCmd(), app, tc.args...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.Empty(t, transport.linePaths)
		})
	}
}

// TestChatLineBareIDInMultiRoomProjectNeedsRoom verifies that a bare line ID
// still refuses to guess between two rooms: only a URL or --room names one.
func TestChatLineBareIDInMultiRoomProjectNeedsRoom(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	transport := &mockTwoRoomChatTransport{}
	app, _ := newChatDeleteTestApp(transport)

	err := executeChatCommand(NewChatCmd(), app, "line", "111")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Multiple chat rooms found")
	assert.Empty(t, transport.linePaths)
}

// =============================================================================
// Display content helper tests
// =============================================================================

func TestChatLineDisplayContent_HTMLWithAttachments(t *testing.T) {
	line := &basecamp.CampfireLine{
		Content: `<p>Check this out</p><bc-attachment filename="report.pdf">report.pdf</bc-attachment>`,
		Attachments: []basecamp.CampfireLineAttachment{
			{Filename: "report.pdf", ByteSize: 9_100_000},
		},
	}
	got := chatLineDisplayContent(line)
	assert.Contains(t, got, "Check this out")
	assert.Contains(t, got, "📎 report.pdf (9.1mb)")
}

func TestChatLineDisplayContent_PlainTextWithAttachments(t *testing.T) {
	line := &basecamp.CampfireLine{
		Content: "Here's the file",
		Attachments: []basecamp.CampfireLineAttachment{
			{Filename: "notes.txt", ByteSize: 512},
		},
	}
	got := chatLineDisplayContent(line)
	assert.Contains(t, got, "Here's the file")
	assert.Contains(t, got, "📎 notes.txt (512b)")
}

func TestChatLineDisplayContent_EmptyContentWithAttachments(t *testing.T) {
	line := &basecamp.CampfireLine{
		Attachments: []basecamp.CampfireLineAttachment{
			{Filename: "image.png", ByteSize: 2_500_000},
		},
	}
	got := chatLineDisplayContent(line)
	assert.Equal(t, "📎 image.png (2.5mb)", got)
}

func TestChatLineDisplayContent_EmptyContentWithTitle(t *testing.T) {
	line := &basecamp.CampfireLine{
		Title: "A sound clip",
	}
	got := chatLineDisplayContent(line)
	assert.Equal(t, "A sound clip", got)
}

func TestChatLineDisplayContent_PlainTextOnly(t *testing.T) {
	line := &basecamp.CampfireLine{
		Content: "Just a message",
	}
	got := chatLineDisplayContent(line)
	assert.Equal(t, "Just a message", got)
}

func TestChatLineDisplayContent_Embed(t *testing.T) {
	figure := `<figure data-embed-url="https://www.youtube.com/watch?v=a_b&amp;t=1" dir="auto">
    <iframe src="https://www.youtube.com/embed/a_b?feature=oembed" class="embed"></iframe>
</figure>`
	for name, tc := range map[string]struct{ content, want string }{
		"in code":    {"`" + figure + "`", "`" + figure + "`"},
		"in a fence": {"```\n" + figure + "\n```", "```\n" + figure + "\n```"},
		"alone":      {figure, "https://www.youtube.com/watch?v=a_b&t=1"},
		"amid words": {"<div>watch this<br>" + figure + "<br>after</div>", "watch this\n\nhttps://www.youtube.com/watch?v=a_b&t=1\n\nafter"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, chatLineDisplayContent(&basecamp.CampfireLine{Content: tc.content}))
		})
	}
}

func TestInjectAttachmentSizes_MidLineNotRewritten(t *testing.T) {
	// User-authored text containing 📎 filename mid-line should not be rewritten
	text := "I renamed the file to 📎 report.pdf yesterday"
	attachments := []basecamp.CampfireLineAttachment{
		{Filename: "report.pdf", ByteSize: 1_000},
	}
	got := injectAttachmentSizes(text, attachments)
	assert.Equal(t, text, got)
}

func TestFormatChatAttachments_ZeroByteSize(t *testing.T) {
	attachments := []basecamp.CampfireLineAttachment{
		{Filename: "mystery.dat", ByteSize: 0},
	}
	got := formatChatAttachments(attachments)
	assert.Equal(t, "📎 mystery.dat", got)
	assert.NotContains(t, got, "(")
}

func TestFormatChatAttachments_TitleFallback(t *testing.T) {
	attachments := []basecamp.CampfireLineAttachment{
		{Title: "My Document", ByteSize: 5_000},
	}
	got := formatChatAttachments(attachments)
	assert.Equal(t, "📎 My Document (5.0kb)", got)
}

func TestInjectAttachmentSizes_DuplicateFilenames(t *testing.T) {
	text := "📎 doc.pdf\nsome text\n📎 doc.pdf"
	attachments := []basecamp.CampfireLineAttachment{
		{Filename: "doc.pdf", ByteSize: 1_000},
		{Filename: "doc.pdf", ByteSize: 2_000},
	}
	got := injectAttachmentSizes(text, attachments)
	lines := strings.Split(got, "\n")
	assert.Equal(t, "📎 doc.pdf (1.0kb)", lines[0])
	assert.Equal(t, "some text", lines[1])
	assert.Equal(t, "📎 doc.pdf (2.0kb)", lines[2])
}

func TestInjectAttachmentSizes_InlineAttachment(t *testing.T) {
	// HTMLToMarkdown for inline attachments produces "content\n📎 filename\n"
	// where the marker follows non-empty content — must still be annotated.
	text := "See \n📎 report.pdf\nreport.pdf"
	attachments := []basecamp.CampfireLineAttachment{
		{Filename: "report.pdf", ByteSize: 9_000},
	}
	got := injectAttachmentSizes(text, attachments)
	assert.Contains(t, got, "📎 report.pdf (9.0kb)")
}

func TestChatLinesDisplayData_ReplacesContent(t *testing.T) {
	lines := []basecamp.CampfireLine{
		{
			ID:      1,
			Content: `<bc-attachment filename="file.pdf">file.pdf</bc-attachment>`,
			Attachments: []basecamp.CampfireLineAttachment{
				{Filename: "file.pdf", ByteSize: 5_000},
			},
		},
	}
	result := chatLinesDisplayData(lines)
	items, ok := result.([]map[string]any)
	require.True(t, ok, "expected []map[string]any, got %T", result)
	require.Len(t, items, 1)
	assert.Contains(t, items[0]["content"], "📎 file.pdf (5.0kb)")
}

func TestChatDownloadBreadcrumbs(t *testing.T) {
	upload := func(id int64) basecamp.CampfireLine {
		return basecamp.CampfireLine{ID: id, Type: "Chat::Lines::Upload", Attachments: []basecamp.CampfireLineAttachment{
			{Filename: "a.png", DownloadURL: "https://3.basecampapi.com/1/blobs/a/download/a.png"},
		}}
	}
	text := basecamp.CampfireLine{ID: 1, Type: "Chat::Lines::Text", Content: "hi"}
	richText := basecamp.CampfireLine{ID: 4, Type: "Chat::Lines::RichText",
		Content: `<div><bc-attachment filename="b.pdf" href="https://3.basecampapi.com/1/blobs/b/download/b.pdf"></bc-attachment></div>`}

	assert.Empty(t, chatDownloadBreadcrumbs(text))

	for _, line := range []basecamp.CampfireLine{upload(2), richText} {
		one := chatDownloadBreadcrumbs(text, line)
		require.Len(t, one, 1)
		assert.Equal(t, fmt.Sprintf("basecamp attachments download %d", line.ID), one[0].Cmd)
	}

	several := chatDownloadBreadcrumbs(upload(2), text, upload(3))
	require.Len(t, several, 1)
	assert.Equal(t, "basecamp attachments download <id>", several[0].Cmd)
}

// =============================================================================
// Upload command-level test
// =============================================================================

// mockChatUploadTransport handles the multipart upload and returns a line with attachments.
type mockChatUploadTransport struct{}

func (t *mockChatUploadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	if req.Method == "GET" {
		var body string
		switch {
		case strings.Contains(req.URL.Path, "/projects.json"):
			body = `[{"id": 123, "name": "Test Project"}]`
		case strings.Contains(req.URL.Path, "/projects/123"):
			body = `{"id": 123, "dock": [{"name": "chat", "id": 789, "enabled": true}]}`
		default:
			body = `{}`
		}
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     header,
		}, nil
	}

	if req.Method == "POST" {
		// Drain the body
		if req.Body != nil {
			io.ReadAll(req.Body)
			req.Body.Close()
		}
		mockResp := `{
			"id": 555,
			"content": "",
			"created_at": "2024-01-01T00:00:00Z",
			"attachments": [{"filename": "photo.jpg", "byte_size": 3500000, "content_type": "image/jpeg"}]
		}`
		return &http.Response{
			StatusCode: 201,
			Body:       io.NopCloser(strings.NewReader(mockResp)),
			Header:     header,
		}, nil
	}

	return nil, errors.New("unexpected request")
}

func TestChatUploadSummaryIncludesFileSize(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	app, buf := newTestAppWithTransport(t, &mockChatUploadTransport{})

	// Create a temp file to upload
	tmp := t.TempDir()
	filePath := tmp + "/photo.jpg"
	require.NoError(t, os.WriteFile(filePath, []byte("fake image data"), 0644))

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "upload", filePath)
	require.NoError(t, err)

	var envelope struct {
		Data    map[string]any `json:"data"`
		Summary string         `json:"summary"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))

	assert.Contains(t, envelope.Summary, "photo.jpg")
	assert.Contains(t, envelope.Summary, "3.5mb")
}

func TestChatUploadStyledOutputIncludesFileSize(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	buf := &bytes.Buffer{}
	cfg := &config.Config{
		AccountID: "99999",
		ProjectID: "123",
	}
	sdkClient := basecamp.NewClient(&basecamp.Config{BaseURL: "https://3.basecampapi.com"}, &chatTestTokenProvider{},
		basecamp.WithTransport(&mockChatUploadTransport{}),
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
			Format: output.FormatStyled,
			Writer: buf,
		}),
	}

	tmp := t.TempDir()
	filePath := tmp + "/photo.jpg"
	require.NoError(t, os.WriteFile(filePath, []byte("fake image data"), 0644))

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "upload", filePath)
	require.NoError(t, err)

	assert.Contains(t, buf.String(), "📎 photo.jpg (3.5mb)")
}

// TestChatRoomShorthandFlag verifies that -r works as shorthand for --room.
func TestChatRoomShorthandFlag(t *testing.T) {
	app, buf := newTestAppWithTransport(t, &mockMultiChatTransport{})

	cmd := NewChatCmd()
	err := executeChatCommand(cmd, app, "list", "-r", "1002")
	require.NoError(t, err)

	var envelope struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))
	require.Len(t, envelope.Data, 1)
	assert.Equal(t, "Engineering", envelope.Data[0]["title"])
}

// TestChatPostRejectsPositionalWithContentFlag verifies that a positional
// message and --content are rejected together instead of one silently
// winning — with "-" in play, the losing source would discard piped
// content unread.
func TestChatPostRejectsPositionalWithContentFlag(t *testing.T) {
	app := &appctx.App{Config: &config.Config{}}

	err := executeChatCommand(NewChatCmd(), app, "post", "literal", "--content", "other")
	require.Error(t, err)
	require.Contains(t, err.Error(), "cannot combine")

	err = executeChatCommand(NewChatCmd(), app, "update", "123", "literal", "--content", "other")
	require.Error(t, err)
	require.Contains(t, err.Error(), "cannot combine")
}

// TestChatDeleteConfirmationMatrix pins the whole invariant: a permanent delete
// happens only with --force, or with a confirmation that will be shown and can
// be answered. Every other shape refuses, names --force, and issues nothing.
//
// Each row starts from an invocation that would genuinely prompt — styled
// output, and stdin/stderr on a pty — and then removes exactly one thing. That
// setup is the whole point of the test: with the fixture's default JSON output,
// or with go test's non-terminal stdio, every row refuses through a condition it
// was not testing, and the table passes with any single guard deleted.
//
// The format field is what production would actually render for that input, so
// the flag and config rows exercise the path from their input to the audience
// decision rather than asserting it in the fixture.
func TestChatDeleteConfirmationMatrix(t *testing.T) {
	for _, tc := range []struct {
		name    string
		format  output.Format // what this invocation renders; Styled = a person reads it
		apply   func(t *testing.T, app *appctx.App)
		args    []string
		deletes bool
	}{
		{
			name:   "agent mode renders quiet, which is parsed",
			format: output.FormatQuiet,
			apply:  func(_ *testing.T, app *appctx.App) { app.Flags.Agent = true },
		},
		{
			name:   "json mode is parsed",
			format: output.FormatJSON,
			apply:  func(_ *testing.T, app *appctx.App) { app.Flags.JSON = true },
		},
		{
			name:   "quiet mode is parsed",
			format: output.FormatQuiet,
			apply:  func(_ *testing.T, app *appctx.App) { app.Flags.Quiet = true },
		},
		{
			name:   "config-driven json is parsed",
			format: output.FormatJSON,
			apply:  func(_ *testing.T, app *appctx.App) { app.Config.Format = "json" },
		},
		{
			// Styled output: only the env var disqualifies this one, so
			// deleting the NonInteractiveEnv clause must fail exactly here.
			name:   "noninteractive env, despite human output",
			format: output.FormatStyled,
			apply: func(t *testing.T, _ *appctx.App) {
				t.Setenv("BASECAMP_NONINTERACTIVE", "1")
			},
		},
		{
			// Styled output and no env var: only stdin disqualifies these.
			name:   "piped stdin, despite human output",
			format: output.FormatStyled,
			apply:  func(t *testing.T, _ *appctx.App) { nonInteractiveStdin(t, "pipe") },
		},
		{
			name:   "stdin on /dev/null, despite human output",
			format: output.FormatStyled,
			apply:  func(t *testing.T, _ *appctx.App) { nonInteractiveStdin(t, "devnull") },
		},
		{
			name:    "forced in agent mode",
			format:  output.FormatQuiet,
			apply:   func(_ *testing.T, app *appctx.App) { app.Flags.Agent = true },
			args:    []string{"--force"},
			deletes: true,
		},
		{
			name:    "forced with stdin on /dev/null",
			format:  output.FormatStyled,
			apply:   func(t *testing.T, _ *appctx.App) { nonInteractiveStdin(t, "devnull") },
			args:    []string{"--force"},
			deletes: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BASECAMP_NO_KEYRING", "1")
			t.Setenv("BASECAMP_NONINTERACTIVE", "") // rows opt in; no leakage between them
			promptableStdio(t)

			transport := &countingChatTransport{inner: &mockChatDeleteTransport{}}
			buf := &bytes.Buffer{}
			app, _ := newChatDeleteTestApp(transport)
			// Override the fixture's JSON writer: it would otherwise refuse
			// every row through the audience clause, whatever the row is about.
			app.Output = output.New(output.Options{Format: tc.format, Writer: buf})
			tc.apply(t, app)

			cmd := NewChatCmd()
			// Bounded, because promptableStdio hands the process a real pty:
			// if a regression lets one of these rows reach the confirmation,
			// huh waits for a keystroke that never comes and the suite hangs
			// instead of failing. A hung CI job is a much worse signal than a
			// red one — it looks like infrastructure, not like this test.
			err := executeChatWithin(t, cmd, app, 10*time.Second,
				append([]string{"delete", "111"}, tc.args...)...)

			if tc.deletes {
				require.NoError(t, err)
				assert.Equal(t, "DELETE", transport.inner.(*mockChatDeleteTransport).capturedMethod)
				return
			}

			require.Error(t, err, "a delete nobody can confirm must not succeed")
			outErr := output.AsError(err)
			require.NotNil(t, outErr)
			assert.Equal(t, output.CodeUsage, outErr.Code)
			assert.Contains(t, outErr.Hint, "--force")
			assert.Zero(t, transport.requests,
				"the refusal belongs before the account and project lookups, not after them")
		})
	}
}

// countingChatTransport counts every request that reaches the wire.
type countingChatTransport struct {
	inner    http.RoundTripper
	requests int
}

func (t *countingChatTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.requests++
	return t.inner.RoundTrip(req)
}

// chatLineDeleteBreadcrumb runs `chat line` and returns its delete breadcrumb
// out of the rendered envelope. JSON only — the point is to prove the breadcrumb
// really reaches the wire, and the other formats do not emit parseable output.
func chatLineDeleteBreadcrumb(t *testing.T, app *appctx.App, buf *bytes.Buffer) string {
	t.Helper()

	app.Flags.Hints = true // breadcrumbs are stripped from the envelope without this

	cmd := NewChatCmd()
	require.NoError(t, executeChatCommand(cmd, app, "line", "111"))

	var envelope struct {
		Breadcrumbs []struct {
			Action string `json:"action"`
			Cmd    string `json:"cmd"`
		} `json:"breadcrumbs"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))

	for _, b := range envelope.Breadcrumbs {
		if b.Action == "delete" {
			return b.Cmd
		}
	}
	t.Fatal("expected a delete breadcrumb")
	return ""
}

// TestChatLineDeleteBreadcrumbMatchesItsReader pins which invocations get a
// pre-forced delete suggestion. Breadcrumbs are not machine-only — they render
// in styled and Markdown output too — and the string outlives the invocation
// that produced it, so the only sound basis is what this output *is*, not how
// this process happens to be wired.
//
// Getting it wrong in one direction hands a machine a command that can only
// fail. In the other it hands a person a command that permanently deletes
// without the confirmation they were owed. Three predicates were tried and
// discarded before this one; each row below is a shape that defeated an earlier
// attempt, so they are regression cases, not enumeration for its own sake.
func TestChatLineDeleteBreadcrumbMatchesItsReader(t *testing.T) {
	for _, tc := range []struct {
		name      string
		format    output.Format
		configFmt string
		flags     func(app *appctx.App)
		wire      func(t *testing.T)
		wantForce bool
		wantFlag  string // an override the suggestion must carry forward
	}{
		{name: "json is parsed by a program", format: output.FormatJSON, wantForce: true},
		{name: "quiet is parsed", format: output.FormatQuiet, wantForce: true},
		{name: "ids-only is parsed", format: output.FormatIDs, wantForce: true},
		{
			name:      "auto off a tty resolves to json",
			format:    output.FormatAuto,
			wantForce: true,
		},
		{name: "styled is read by a person", format: output.FormatStyled, wantForce: false},
		{
			// The flag is what makes this human; a fresh process re-reads the
			// config, renders json again, and would refuse the bare command.
			name:      "styled overriding a json config carries the flag",
			format:    output.FormatStyled,
			configFmt: "json",
			flags:     func(app *appctx.App) { app.Flags.Styled = true },
			wantForce: false,
			wantFlag:  "--styled",
		},
		{
			name:      "md overriding a quiet config carries the flag",
			format:    output.FormatMarkdown,
			configFmt: "quiet",
			flags:     func(app *appctx.App) { app.Flags.MD = true },
			wantForce: false,
			wantFlag:  "--md",
		},
		{
			// No configured machine format to fight, so nothing to carry.
			name:      "styled with no configured format stays bare",
			format:    output.FormatStyled,
			flags:     func(app *appctx.App) { app.Flags.Styled = true },
			wantForce: false,
		},
		{
			name:      "markdown redirected to a file is still read by a person",
			format:    output.FormatMarkdown,
			wantForce: false,
		},
		{
			// The redirection ends with the show command; the reader pastes
			// into whatever terminal they are sitting at.
			name:   "styled with this invocation's stdin redirected",
			format: output.FormatStyled,
			wire:   func(t *testing.T) { nonInteractiveStdin(t, "devnull") },
		},
		{
			// A one-shot env assignment likewise ends with the command, and
			// does not change what the output looks like.
			name:   "styled under BASECAMP_NONINTERACTIVE",
			format: output.FormatStyled,
			wire:   func(t *testing.T) { t.Setenv("BASECAMP_NONINTERACTIVE", "1") },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BASECAMP_NO_KEYRING", "1")
			if tc.wire != nil {
				tc.wire(t)
			}

			buf := &bytes.Buffer{}
			app, _ := newChatDeleteTestApp(&mockChatUpdateTransport{})
			// A *bytes.Buffer writer is not a TTY — the shape a redirect or a
			// pipe produces, which is exactly what misled the earlier predicate.
			app.Output = output.New(output.Options{Format: tc.format, Writer: buf})
			app.Config.Format = tc.configFmt
			if tc.flags != nil {
				tc.flags(app)
			}

			cmd := NewChatCmd()
			cmd.SetContext(appctx.WithApp(context.Background(), app))
			cmd.SetOut(&bytes.Buffer{})
			cmd.SetErr(&bytes.Buffer{})

			got := deleteLineCmd(cmd, "111", "789", "123")

			if tc.wantFlag != "" {
				assert.Contains(t, got, tc.wantFlag,
					"%s: the override must travel with the suggestion, or a fresh process "+
						"re-reads the config and refuses this command", tc.name)
			} else {
				assert.NotContains(t, got, "--styled")
				assert.NotContains(t, got, "--md")
			}

			if tc.wantForce {
				assert.Contains(t, got, "--force",
					"%s: no confirmation is shown, so the bare command could only fail", tc.name)
			} else {
				assert.NotContains(t, got, "--force",
					"%s: the reader will be asked to confirm; the hint must not spend that for them", tc.name)
			}
		})
	}
}

// TestChatLineDeleteBreadcrumbReachesTheEnvelope proves the suggestion actually
// ships, and that a machine consumer's copy survives the guard it would hit.
// The table above tests the decision; this tests that the decision is wired in.
func TestChatLineDeleteBreadcrumbReachesTheEnvelope(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")

	app, buf := newChatDeleteTestApp(&mockChatUpdateTransport{})
	app.Flags.JSON = true

	deleteCmd := chatLineDeleteBreadcrumb(t, app, buf)
	assert.Contains(t, deleteCmd, "--force")

	require.NoError(t, ensureDeleteConfirmable(deleteGuard(app), strings.Contains(deleteCmd, "--force")),
		"the breadcrumb %q is rejected by the very guard it would hit", deleteCmd)
}

// executeChatWithin runs a chat command and fails if it has not returned within
// the timeout, converting a blocked prompt into a legible failure.
func executeChatWithin(t *testing.T, cmd *cobra.Command, app *appctx.App, timeout time.Duration, args ...string) error {
	t.Helper()

	done := make(chan error, 1)
	go func() { done <- executeChatCommand(cmd, app, args...) }()

	select {
	case err := <-done:
		return err
	case <-time.After(timeout):
		t.Fatalf("chat %v blocked instead of returning; it reached a prompt nothing will answer", args)
		return nil
	}
}

// promptableStdio points stdin and stderr at a pseudo-terminal — the pair
// stdinarg.InteractivePrompt asks about — so a confirmation could really be
// shown and answered. Tests that want to prove some *other* condition refuses
// start here, then remove only that condition.
func promptableStdio(t *testing.T) {
	t.Helper()

	if runtime.GOOS == "windows" {
		t.Skip("no /dev/ptmx on Windows")
	}
	pty, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("open /dev/ptmx: %v", err)
	}
	origIn, origErr := os.Stdin, os.Stderr
	os.Stdin, os.Stderr = pty, pty
	t.Cleanup(func() {
		os.Stdin, os.Stderr = origIn, origErr
		pty.Close()
	})
}

// deleteGuard builds the command the suggested delete would actually run as.
// It mirrors executeChatCommand's wiring, including SetOut — isMachineOutput
// inspects cmd.OutOrStdout(), so a guard left on the real os.Stdout would read
// go test's pipe as a machine consumer and disagree with the command that
// produced the breadcrumb.
func deleteGuard(app *appctx.App) *cobra.Command {
	guard := NewChatCmd()
	guard.SetContext(appctx.WithApp(context.Background(), app))
	guard.SetOut(&bytes.Buffer{})
	guard.SetErr(&bytes.Buffer{})
	return guard
}

// TestDeleteConfirmableFollowsTheAudienceNotTheDevice pins the guard directly,
// without running a delete — these shapes would reach a real prompt on a pty and
// block, which is the point: they are the cases where a confirmation *can* be
// shown, so demanding --force there contradicts the invariant.
//
// The distinction is between "stdout is redirected" and "a program is reading
// this". `chat delete … --md >report.md` with terminal stdin and stderr writes a
// document to a file while asking a person, on their terminal, whether to go
// ahead. That is confirmable, and was being refused.
func TestDeleteConfirmableFollowsTheAudienceNotTheDevice(t *testing.T) {
	for _, tc := range []struct {
		name       string
		format     output.Format
		env        string
		wantsForce bool
	}{
		{name: "markdown to a file is read by a person", format: output.FormatMarkdown},
		{name: "styled to a pager is read by a person", format: output.FormatStyled},
		{name: "json is parsed, so no prompt is shown", format: output.FormatJSON, wantsForce: true},
		{name: "quiet is parsed", format: output.FormatQuiet, wantsForce: true},
		{name: "ids-only is parsed", format: output.FormatIDs, wantsForce: true},
		{
			name:       "the escape hatch still wins over a human format",
			format:     output.FormatStyled,
			env:        "1",
			wantsForce: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BASECAMP_NO_KEYRING", "1")
			t.Setenv("BASECAMP_NONINTERACTIVE", tc.env)
			promptableStdio(t) // a confirmation could genuinely be shown and answered

			buf := &bytes.Buffer{}
			app, _ := newChatDeleteTestApp(&mockChatDeleteTransport{})
			// Not a TTY — the shape a redirect or pipe produces, and the thing
			// the old predicate mistook for "a machine is reading this".
			app.Output = output.New(output.Options{Format: tc.format, Writer: buf})

			err := ensureDeleteConfirmable(deleteGuard(app), false)

			if tc.wantsForce {
				require.Error(t, err, "%s: nothing will ask, so --force must be required", tc.name)
				assert.Contains(t, output.AsError(err).Hint, "--force")
			} else {
				require.NoError(t, err,
					"%s: the confirmation can be shown on stderr and answered on stdin", tc.name)
			}
		})
	}
}

// A message that is HTML from end to end, with no --content-type, is refused
// before anything is posted: as plain text it would show its tags, and as rich
// text a literal one ("<p> pairs with </p>") would lose them. With a content
// type, or as prose that only names a tag, it posts exactly as written.
func TestChatPostRefusesHTMLWithoutAContentType(t *testing.T) {
	const mentionTagInProse = `Hey <bc-attachment sgid="sgid-jane" content-type="application/vnd.basecamp.mention"></bc-attachment>, build is green`
	tests := []struct {
		name            string
		args            []string
		refused         bool
		wantContentType string
		wantContent     string
	}{
		{name: "HTML from end to end", args: []string{"<p>Build is green</p><ul><li>#913</li></ul>"}, refused: true},
		{name: "HTML through --content", args: []string{"--content", "<p>Build is green</p>"}, refused: true},
		{name: "tags meant literally", args: []string{"<p> pairs with </p>"}, refused: true},
		{name: "a mention tag inside prose", args: []string{mentionTagInProse}, refused: true},
		{name: "a mention tag through --content", args: []string{"--content", mentionTagInProse}, refused: true},
		{
			name:            "a mention tag sent as rich text",
			args:            []string{mentionTagInProse, "--content-type", "text/html"},
			wantContentType: "text/html",
			wantContent:     mentionTagInProse,
		},
		{
			name:            "a mention tag sent as typed",
			args:            []string{mentionTagInProse, "--content-type", "text/plain"},
			wantContentType: "text/plain",
			wantContent:     mentionTagInProse,
		},
		{name: "a mention tag in a code span", args: []string{"write `<bc-attachment sgid=\"x\">` yourself"}, wantContent: "write `<bc-attachment sgid=\"x\">` yourself"},
		{
			name:            "HTML sent as rich text",
			args:            []string{"<p>Build is green</p><ul><li>#913</li></ul>", "--content-type", "text/html"},
			wantContentType: "text/html",
			wantContent:     "<p>Build is green</p><ul><li>#913</li></ul>",
		},
		{
			name:            "HTML sent as typed",
			args:            []string{"<p> pairs with </p>", "--content-type", "text/plain"},
			wantContentType: "text/plain",
			wantContent:     "<p> pairs with </p>",
		},
		{name: "prose that names a tag", args: []string{"use <br> for a line break"}, wantContent: "use <br> for a line break"},
		{name: "inline markup leading prose", args: []string{"<b>Note:</b> the build is green"}, wantContent: "<b>Note:</b> the build is green"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("BASECAMP_NO_KEYRING", "1")
			transport := &mockChatMentionTransport{}
			app, _ := newTestAppWithTransport(t, transport)

			err := executeChatCommand(NewChatCmd(), app, append([]string{"post"}, tt.args...)...)

			if tt.refused {
				require.Error(t, err)
				var e *output.Error
				require.True(t, errors.As(err, &e), "a usage error: %v", err)
				assert.Equal(t, output.CodeUsage, e.Code)
				assert.Contains(t, e.Hint, "--content-type text/html")
				assert.Contains(t, e.Hint, "--content-type text/plain")
				assert.Empty(t, transport.capturedBody, "nothing is posted")
				return
			}
			require.NoError(t, err)
			var body map[string]any
			require.NoError(t, json.Unmarshal(transport.capturedBody, &body))
			contentType, sent := body["content_type"]
			if tt.wantContentType == "" {
				assert.False(t, sent, "plain text sends no content_type")
			} else {
				assert.Equal(t, tt.wantContentType, contentType)
			}
			assert.Equal(t, tt.wantContent, body["content"], "the message is sent as written")
		})
	}
}

// A mention makes a message rich text before the refusal is considered, so
// HTML with a mention posts as it did, the mention resolved.
func TestChatPostPostsHTMLWithAMention(t *testing.T) {
	t.Setenv("BASECAMP_NO_KEYRING", "1")
	transport := &mockChatMentionTransport{}
	app, _ := newTestAppWithTransport(t, transport)

	require.NoError(t, executeChatCommand(NewChatCmd(), app, "post", "<p>Hey @Jane.Smith</p><ul><li>one</li></ul>"))

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.capturedBody, &body))
	assert.Equal(t, "text/html", body["content_type"])
	content, _ := body["content"].(string)
	assert.Equal(t, 1, strings.Count(content, `sgid="sgid-jane"`), "one mention of Jane: %s", content)
	assert.Contains(t, content, "<ul><li>one</li></ul>")
	assert.NotContains(t, content, "&lt;")
}

// mockChatCreatorTransport serves one line whose creator is creatorJSON.
type mockChatCreatorTransport struct {
	creatorJSON string
}

func (t *mockChatCreatorTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	if req.Method != "GET" || !strings.Contains(req.URL.Path, "/lines/") {
		return nil, errors.New("unexpected request " + req.Method + " " + req.URL.Path)
	}
	body := `{"id": 111, "content": "Hello", "type": "Chat::Lines::Text", "creator": ` + t.creatorJSON + `}`
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: header}, nil
}

// TestChatLineKeepsTheCreatorsClientFlag verifies that a line's creator keeps
// what Basecamp said about being a client. A non-client author used to come
// out with no client key at all, so the local agent connector's project
// trust, which requires client == false, refused every Campfire mention from
// anyone but its operator.
func TestChatLineKeepsTheCreatorsClientFlag(t *testing.T) {
	for _, tc := range []struct {
		name    string
		creator string
		want    string // the client key's raw JSON; "" for no key
	}{
		{"not a client", `{"id": 1, "name": "Tester", "client": false, "employee": true}`, "false"},
		{"a client", `{"id": 1, "name": "Tester", "client": true}`, "true"},
		{"not said", `{"id": 1, "name": "Tester"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BASECAMP_NO_KEYRING", "1")

			app, buf := newChatDeleteTestApp(&mockChatCreatorTransport{creatorJSON: tc.creator})
			err := executeChatCommand(NewChatCmd(), app, "line", "https://3.basecamp.com/0099999/buckets/123/chats/456/lines/111")
			require.NoError(t, err)

			var out struct {
				Data struct {
					ID      int64                      `json:"id"`
					Creator map[string]json.RawMessage `json:"creator"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal(buf.Bytes(), &out), buf.String())
			require.EqualValues(t, 111, out.Data.ID, "the line was printed")
			require.NotNil(t, out.Data.Creator, "the line carries its creator")

			got, present := out.Data.Creator["client"]
			if tc.want == "" {
				assert.False(t, present, "client = %s, want no key", got)
				return
			}
			assert.Equal(t, tc.want, string(got))
		})
	}
}

const chatReplyPost = "POST /99999/chats/700/lines.json"

const chatReplyJSON = `{"id":112,"content":"On it","created_at":"2026-10-19T15:15:25.688Z","original_id":111,` +
	`"original":{"id":111,"title":"Ship it?","creator":{"id":1001,"name":"Jason Fried"}}}`

// A line ID is enough to reply: the chat is looked up from it, and --in only
// has to agree with where the line is.
func TestChatReplyFindsTheChatFromTheLineID(t *testing.T) {
	for _, args := range [][]string{
		{"reply", "111", "On it"},
		{"reply", "111", "--content", "On it"},
		{"reply", "111", "On it", "--in", "333"},
		{"reply", "111", "On it", "--room", "700"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			f := newPingsFakeWithPeople()
			f.on("GET", "/99999/projects.json", 200, `[{"id":333,"name":"Launch"}]`)
			f.on("GET", "/99999/recordings/111.json", 200, `{"id":111,"type":"Chat::Lines::Text","parent":{"id":700},"bucket":{"id":333,"type":"Project"}}`)
			f.on("POST", "/99999/chats/700/lines.json", 201, chatReplyJSON)

			env, err := runPings(t, f, NewChatCmd, args...)
			require.NoError(t, err)

			require.True(t, f.asked(chatReplyPost), f.requests)
			assert.Equal(t, map[string]any{"content": "On it", "original_id": float64(111)}, f.body(chatReplyPost))
			assert.Equal(t, "Posted reply #112 to #111", env.Summary)
			assert.Contains(t, env.crumbs(), "basecamp chat messages --room 700 --in 333")
			assert.EqualValues(t, 111, dataMap(t, env)["original_id"])
		})
	}
}

// A chat line URL names the chat, so nothing is looked up, and it wins over
// --in and --room as it does for the other line commands.
func TestChatReplyUsesTheURLsChat(t *testing.T) {
	f := newPingsFakeWithPeople()
	f.on("POST", "/99999/chats/700/lines.json", 201, chatReplyJSON)

	_, err := runPings(t, f, NewChatCmd, "reply", "https://3.basecamp.com/0099999/buckets/333/chats/700@111", "On it", "--room", "456", "--in", "444")
	require.NoError(t, err)

	assert.EqualValues(t, 111, f.body(chatReplyPost)["original_id"])
	assert.False(t, f.askedAbout("/recordings/"), f.requests)
}

// In a Ping, by line ID or URL, only the Ping's people can be mentioned and the
// follow-ups are the Ping's.
func TestChatReplyInAPing(t *testing.T) {
	for _, args := range [][]string{
		{"111"},
		{"111", "--room", "700"},
		{"https://app.basecamp.com/0099999/circles/500@111"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			f := newPingsFakeWithPeople()
			f.on("GET", "/99999/recordings/111.json", 200, `{"id":111,"type":"Chat::Lines::Text","parent":{"id":700},"bucket":{"id":500,"type":"Circle"}}`)
			f.on("GET", "/99999/circles/500.json", 200, pingJSON(500, 700, "Jason Fried", false, pingPersonJSON(1001, "Jason Fried", "jason@example.com")))
			f.on("POST", "/99999/chats/700/lines.json", 201, chatReplyJSON)

			env, err := runPings(t, f, NewChatCmd, append([]string{"reply", "--content", "thanks @Jason and @Jane.Smith"}, args...)...)
			require.NoError(t, err)

			body := f.body(chatReplyPost)
			assert.EqualValues(t, 111, body["original_id"])
			assert.Equal(t, "text/html", body["content_type"])
			assert.Contains(t, body["content"], "sgid-1001")
			assert.Contains(t, env.Notice, "@Jane.Smith")
			assert.Contains(t, env.Notice, "only people in this ping")
			assert.Contains(t, env.crumbs(), "basecamp pings messages 500")
		})
	}
}

func TestChatReplyRefusesALineItCannotPlace(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"not an ID", []string{"reply", "abc", "On it"}, "Invalid chat line ID"},
		{"a to-do", []string{"reply", "222", "On it"}, "#222 is not a chat line"},
		{"another project", []string{"reply", "111", "On it", "--in", "444"}, "Chat line #111 is not in project 444"},
		{"another project, right room", []string{"reply", "111", "On it", "--in", "444", "--room", "700"}, "Chat line #111 is not in project 444"},
		{"another room", []string{"reply", "111", "On it", "--room", "456"}, "Chat line #111 is not in chat room 456"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPingsFakeWithPeople()
			f.on("GET", "/99999/projects.json", 200, `[{"id":444,"name":"Elsewhere"}]`)
			f.on("GET", "/99999/recordings/111.json", 200, `{"id":111,"type":"Chat::Lines::Text","parent":{"id":700},"bucket":{"id":333,"type":"Project"}}`)
			f.on("GET", "/99999/recordings/222.json", 200, `{"id":222,"type":"Todo","parent":{"id":700},"bucket":{"id":333,"type":"Project"}}`)

			_, err := runPings(t, f, NewChatCmd, tc.args...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
			assert.False(t, f.askedAbout("POST"), f.requests)
		})
	}
}

// Basecamp refuses a reply to a line that isn't in the chat, or is gone, without
// saying why.
func TestChatReplyRefusalSaysWhatToCheck(t *testing.T) {
	f := newPingsFakeWithPeople()
	f.on("POST", "/99999/chats/456/lines.json", 422, `{}`)

	_, err := runPings(t, f, NewChatCmd, "reply", "https://3.basecamp.com/0099999/buckets/333/chats/456@111", "On it")
	require.Error(t, err)
	assert.Contains(t, pingsErrorHint(t, err), "line #111 is in this chat")
}

func TestChatLineReplyTo(t *testing.T) {
	jason := &basecamp.Person{Name: "Jason Fried"}
	for _, tc := range []struct {
		name string
		line basecamp.CampfireLine
		want string
	}{
		{"not a reply", basecamp.CampfireLine{ID: 1}, ""},
		{"quotes the title", basecamp.CampfireLine{OriginalID: 111, Original: &basecamp.CampfireLineOriginal{ID: 111, Title: "Ship it?", Creator: jason}}, "#111 Jason Fried: Ship it?"},
		{"prefers the excerpt", basecamp.CampfireLine{OriginalID: 111, Original: &basecamp.CampfireLineOriginal{ID: 111, Title: "Ship it?", Excerpt: "Ship\nit", Creator: jason}}, "#111 Jason Fried: Ship it"},
		{"cuts a long excerpt", basecamp.CampfireLine{OriginalID: 111, Original: &basecamp.CampfireLineOriginal{ID: 111, Excerpt: strings.Repeat("é", 101)}}, "#111: " + strings.Repeat("é", 100) + "…"},
		{"keeps a name on one line", basecamp.CampfireLine{OriginalID: 111, Original: &basecamp.CampfireLineOriginal{ID: 111, Title: "Hi", Creator: &basecamp.Person{Name: "Eve\n- **Id:** 5"}}}, "#111 Eve - **Id:** 5: Hi"},
		{"quoted line deleted", basecamp.CampfireLine{OriginalID: 111}, "#111, since deleted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, chatLineReplyTo(&tc.line))
		})
	}
}

// People reading a chat see which line a reply answers; JSON readers get the
// API's own fields, with nothing added to content.
func TestChatReadsShowTheLineAReplyAnswers(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"messages", []string{"messages", "--room", "700", "--in", "333"}, "On it (reply to #111 Jason Fried: Ship it?)"},
		{"line", []string{"line", "112", "--room", "700", "--in", "333"}, "**Reply To:** #111 Jason Fried: Ship it?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, format := range []output.Format{output.FormatMarkdown, output.FormatJSON} {
				f := newPingsFakeWithPeople()
				f.on("GET", "/99999/projects.json", 200, `[{"id":333,"name":"Launch"}]`)
				f.on("GET", "/99999/chats/700/lines.json", 200, "["+chatReplyJSON+"]")
				f.on("GET", "/99999/chats/700/lines/112.json", 200, chatReplyJSON)
				f.on("GET", "/99999/recordings/112/comments.json", 200, `[]`)
				app, _ := newTestAppWithTransport(t, f)
				buf := &bytes.Buffer{}
				app.Output = output.New(output.Options{Format: format, Writer: buf})

				require.NoError(t, executeChatCommand(NewChatCmd(), app, tc.args...))
				if format == output.FormatMarkdown {
					assert.Contains(t, buf.String(), tc.want)
				} else {
					assert.Contains(t, buf.String(), `"content": "On it"`)
					assert.Contains(t, buf.String(), `"original_id": 111`)
					assert.NotContains(t, buf.String(), "reply_to")
				}
			}
		})
	}
}

// A quote is plain text, so tags in it are words, and they don't get the
// reply's own text read as HTML either.
func TestChatReadsKeepTagsInAQuote(t *testing.T) {
	const line = `{"id":112,"content":"<p>On it</p>","created_at":"2026-10-19T15:15:25.688Z","original_id":111,` +
		`"original":{"id":111,"title":"Use <span> here","creator":{"id":1001,"name":"Jason Fried"}}}`
	for _, args := range [][]string{
		{"messages", "--room", "700", "--in", "333"},
		{"line", "112", "--room", "700", "--in", "333"},
	} {
		t.Run(args[0], func(t *testing.T) {
			for _, format := range []output.Format{output.FormatMarkdown, output.FormatStyled} {
				f := newPingsFakeWithPeople()
				f.on("GET", "/99999/projects.json", 200, `[{"id":333,"name":"Launch"}]`)
				f.on("GET", "/99999/chats/700/lines.json", 200, "["+line+"]")
				f.on("GET", "/99999/chats/700/lines/112.json", 200, line)
				f.on("GET", "/99999/recordings/112/comments.json", 200, `[]`)
				app, _ := newTestAppWithTransport(t, f)
				buf := &bytes.Buffer{}
				app.Output = output.New(output.Options{Format: format, Writer: buf})

				require.NoError(t, executeChatCommand(NewChatCmd(), app, args...))
				assert.Contains(t, buf.String(), "#111 Jason Fried: Use <span> here")
			}
		})
	}
}
