package commands

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/richtext"
)

func TestIsStorageURL(t *testing.T) {
	tests := []struct {
		input string
		want  bool
	}{
		{"https://storage.3.basecamp.com/123/blobs/abc/download/file.eml", true},
		{"https://storage.3.basecamp.com/99/blobs/def-ghi/download/My%20Doc.pdf", true},
		{"https://3.basecamp.com/0000123/buckets/456/uploads/789", false},
		{"789", false},
		{"", false},
		{"https://storage.3.basecamp.com/123/blobs/abc", false},                  // no /download/
		{"https://evil.com/blobs/abc/download/file.eml", false},                  // wrong host
		{"https://storage.3.basecamp.com/123/uploads/789", false},                // no /blobs/
		{"https://storage.evil.basecamp.com.evil.com/blobs/x/download/y", false}, // wrong TLD
		{"http://storage.3.basecamp.com/123/blobs/abc/download/file.eml", false}, // http not allowed
		{"ftp://storage.3.basecamp.com/123/blobs/abc/download/file.eml", false},  // wrong scheme
		{"storage.3.basecamp.com/123/blobs/abc/download/file.eml", false},        // no scheme
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			assert.Equal(t, tt.want, isStorageURL(tt.input))
		})
	}
}

// TestDocsCreateHasSubscribeFlags tests that docs create has --subscribe and --no-subscribe flags.
func TestDocsCreateHasSubscribeFlags(t *testing.T) {
	cmd := NewFilesCmd()

	// Navigate: files -> documents -> create
	docsCmd, _, err := cmd.Find([]string{"documents", "create"})
	require.NoError(t, err)

	flag := docsCmd.Flags().Lookup("subscribe")
	require.NotNil(t, flag, "expected --subscribe flag on docs create")

	flag = docsCmd.Flags().Lookup("no-subscribe")
	require.NotNil(t, flag, "expected --no-subscribe flag on docs create")
}

// TestDocsCreateSubscribeEmptyIsError tests that --subscribe "" is rejected on docs create.
func TestDocsCreateSubscribeEmptyIsError(t *testing.T) {
	app, _ := setupMessagesTestApp(t)
	app.Config.ProjectID = "123"

	cmd := NewFilesCmd()

	err := executeMessagesCommand(cmd, app, "documents", "create", "Test", "--subscribe", "")
	require.Error(t, err)

	var e *output.Error
	require.True(t, errors.As(err, &e), "expected *output.Error, got %T: %v", err, err)
	assert.Contains(t, e.Message, "at least one person")
}

// TestDocsCreateSubscribeMutualExclusion tests that --subscribe and --no-subscribe are mutually exclusive.
func TestDocsCreateSubscribeMutualExclusion(t *testing.T) {
	app, _ := setupMessagesTestApp(t)
	app.Config.ProjectID = "123"

	cmd := NewFilesCmd()

	err := executeMessagesCommand(cmd, app, "documents", "create", "Test", "--subscribe", "me", "--no-subscribe")
	require.Error(t, err)

	var e *output.Error
	require.True(t, errors.As(err, &e), "expected *output.Error, got %T: %v", err, err)
	assert.Contains(t, e.Message, "mutually exclusive")
}

// TestFilesDownloadStdoutStreamsStorageURL verifies that `files download --out -`
// with a storage URL streams the response body to stdout without writing files.
func TestFilesDownloadStdoutStreamsStorageURL(t *testing.T) {
	fileContent := "PDF-binary-content-here"
	transport := &showTrackingTransport{
		responder: func(path string) (int, string) {
			// DownloadURL rewrites the storage URL to the API host.
			// The path is preserved from the original storage URL.
			if strings.Contains(path, "/blobs/") {
				return 200, fileContent
			}
			return 200, `{}`
		},
	}
	app := showTestApp(t, transport)

	stdout := &bytes.Buffer{}
	cmd := NewFilesCmd()
	cmd.SetArgs([]string{
		"download",
		"https://storage.3.basecamp.com/123/blobs/abc/download/report.pdf",
		"--out", "-",
	})
	ctx := appctx.WithApp(context.Background(), app)
	cmd.SetContext(ctx)
	cmd.SetOut(stdout)
	cmd.SetErr(&bytes.Buffer{})

	err := cmd.Execute()
	require.NoError(t, err)

	assert.Equal(t, fileContent, stdout.String(),
		"storage URL body should be streamed directly to stdout")
}

// TestFilesDownloadStdoutStreamsUploadID verifies that `files download --out -`
// with an upload ID streams the response body to stdout.
func TestFilesDownloadStdoutStreamsUploadID(t *testing.T) {
	fileContent := "spreadsheet-data"
	transport := &showTrackingTransport{
		responder: func(path string) (int, string) {
			if strings.Contains(path, "/projects.json") {
				return 200, `[{"id": 456, "name": "Test Project"}]`
			}
			// Uploads.Get fetches metadata at /{accountId}/uploads/{id}.json
			if strings.Contains(path, "/uploads/789") {
				return 200, `{"id": 789, "filename": "report.xlsx", "download_url": "https://signed.example.com/report.xlsx"}`
			}
			// fetchSignedDownload fetches the signed URL
			if strings.Contains(path, "/report.xlsx") {
				return 200, fileContent
			}
			return 200, `{}`
		},
	}
	app := showTestApp(t, transport)
	app.Config.ProjectID = "456"

	stdout := &bytes.Buffer{}
	cmd := NewFilesCmd()
	cmd.SetArgs([]string{"download", "789", "--out", "-"})
	ctx := appctx.WithApp(context.Background(), app)
	cmd.SetContext(ctx)
	cmd.SetOut(stdout)
	cmd.SetErr(&bytes.Buffer{})

	err := cmd.Execute()
	require.NoError(t, err)

	assert.Equal(t, fileContent, stdout.String(),
		"upload body should be streamed directly to stdout")
}

type mockFilesUpdateTransport struct {
	capturedBody []byte
	requests     []string
}

func (t *mockFilesUpdateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.requests = append(t.requests, req.Method+" "+req.URL.Path)

	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	switch {
	case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/projects.json"):
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(`[{"id":456,"name":"Test Project"}]`)),
			Header:     header,
		}, nil
	case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/documents/999"):
		return &http.Response{
			StatusCode: 200,
			Body: io.NopCloser(strings.NewReader(
				`{"id":999,"title":"Existing title","content":"<div>Existing body</div>","status":"active","bucket":{"id":456,"name":"Test Project","type":"Project"}}`,
			)),
			Header: header,
		}, nil
	case req.Method == http.MethodPut && strings.Contains(req.URL.Path, "/documents/999"):
		if req.Body != nil {
			body, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, fmt.Errorf("reading request body: %w", err)
			}
			t.capturedBody = body
			_ = req.Body.Close()
		}
		return &http.Response{
			StatusCode: 200,
			Body: io.NopCloser(strings.NewReader(
				`{"id":999,"title":"Updated title","content":"<div>Existing body</div>","status":"active","bucket":{"id":456,"name":"Test Project","type":"Project"}}`,
			)),
			Header: header,
		}, nil
	default:
		return nil, fmt.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
	}
}

func TestFilesUpdateDocumentTitlePreservesExistingContent(t *testing.T) {
	transport := &mockFilesUpdateTransport{}
	app := showTestApp(t, transport)
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--type", "document", "--title", "Updated title", "--overwrite")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var body map[string]any
	err = json.Unmarshal(transport.capturedBody, &body)
	require.NoError(t, err)

	assert.Equal(t, "Updated title", body["title"])
	assert.NotContains(t, body, "content", "Basecamp keeps the content the PUT leaves out (bc3#15113)")
}

func TestFilesUpdateDocumentContentPreservesExistingTitle(t *testing.T) {
	transport := &mockFilesUpdateTransport{}
	app := showTestApp(t, transport)
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--content", "Updated **body**", "--overwrite")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var body map[string]any
	err = json.Unmarshal(transport.capturedBody, &body)
	require.NoError(t, err)

	assert.NotContains(t, body, "title", "Basecamp keeps the title the PUT leaves out (bc3#15113)")
	assert.Equal(t, "<p>Updated <strong>body</strong></p>", body["content"])
}

func TestFilesUpdateDocumentEmptyTitleClearsWhilePreservingContent(t *testing.T) {
	transport := &mockFilesUpdateTransport{}
	app := showTestApp(t, transport)
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--type", "document", "--title", "", "--overwrite")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var body map[string]any
	err = json.Unmarshal(transport.capturedBody, &body)
	require.NoError(t, err)

	title, hasTitle := body["title"]
	require.True(t, hasTitle, "the title is cleared by sending it as \"\", not by leaving it out")
	assert.Equal(t, "", title)
	assert.Equal(t, "<div>Existing body</div>", body["content"])
}

func TestFilesUpdateDocumentEmptyContentClearsWhilePreservingTitle(t *testing.T) {
	transport := &mockFilesUpdateTransport{}
	app := showTestApp(t, transport)
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--content", "", "--overwrite")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var body map[string]any
	err = json.Unmarshal(transport.capturedBody, &body)
	require.NoError(t, err)

	assert.Equal(t, "Existing title", body["title"])
	content, hasContent := body["content"]
	require.True(t, hasContent, "the content is cleared by sending it as \"\", not by leaving it out")
	assert.Equal(t, "", content)
}

// Clearing both fields would empty the whole document; the CLI refuses that
// by policy (the server would accept it) and fails fast as a usage error,
// before any request is spent.
func TestFilesUpdateDocumentRejectsClearingBothFields(t *testing.T) {
	transport := &mockFilesUpdateTransport{}
	app := showTestApp(t, transport)
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--type", "document", "--title", "", "--content", "")
	require.Error(t, err)
	var outErr *output.Error
	require.True(t, errors.As(err, &outErr))
	assert.Equal(t, output.CodeUsage, outErr.Code)
	assert.Empty(t, transport.capturedBody, "no write request may reach the wire")
}

func TestFilesUpdateTypeWithoutChangesShowsHelp(t *testing.T) {
	app, _ := setupMessagesTestApp(t)
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--type", "document")
	assert.NoError(t, err)
}

func TestFilesUpdateVaultRejectsContentFlag(t *testing.T) {
	app, _ := setupMessagesTestApp(t)
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--type", "vault", "--content", "desc")
	require.Error(t, err)

	var e *output.Error
	require.True(t, errors.As(err, &e), "expected *output.Error, got %T: %v", err, err)
	assert.Contains(t, e.Message, "--content can only be used with --type document or upload")
}

func TestFilesUpdateVaultWithoutTitleShowsHelp(t *testing.T) {
	app, _ := setupMessagesTestApp(t)
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--type", "vault")
	assert.NoError(t, err)
}

type mockFilesAutodetectVaultTransport struct{}

func (t *mockFilesAutodetectVaultTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	switch {
	case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/projects.json"):
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(`[{"id":456,"name":"Test Project"}]`)),
			Header:     header,
		}, nil
	case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/documents/999"):
		return &http.Response{
			StatusCode: 404,
			Body:       io.NopCloser(strings.NewReader(`{"error":"not found"}`)),
			Header:     header,
		}, nil
	case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/vaults/999"):
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(`{"id":999,"title":"Existing folder"}`)),
			Header:     header,
		}, nil
	case req.Method == http.MethodPut:
		return nil, fmt.Errorf("unexpected update request: %s", req.URL.Path)
	default:
		return nil, fmt.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
	}
}

func TestFilesUpdateAutodetectVaultRejectsContentOnly(t *testing.T) {
	app := showTestApp(t, &mockFilesAutodetectVaultTransport{})
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--content", "desc")
	require.Error(t, err)

	var e *output.Error
	require.True(t, errors.As(err, &e), "expected *output.Error, got %T: %v", err, err)
	assert.Contains(t, e.Message, "detected a folder/vault; use --title to rename it")
}

func TestFilesUpdateTypedVaultEmptyTitleNoChanges(t *testing.T) {
	app, _ := setupMessagesTestApp(t)
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--type", "vault", "--title", "")
	assert.NoError(t, err)
}

func TestFilesUpdateTypedUploadEmptyTitleNoChanges(t *testing.T) {
	app, _ := setupMessagesTestApp(t)
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--type", "upload", "--title", "")
	assert.NoError(t, err)
}

func TestFilesUpdateTypedUploadEmptyContentNoChanges(t *testing.T) {
	app, _ := setupMessagesTestApp(t)
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--type", "upload", "--content", "")
	assert.NoError(t, err)
}

func TestFilesUpdateAutodetectVaultEmptyTitleNoChanges(t *testing.T) {
	app := showTestApp(t, &mockFilesAutodetectVaultTransport{})
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--title", "")
	assert.NoError(t, err)
}

type mockFilesAutodetectUploadTransport struct{}

func (t *mockFilesAutodetectUploadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	switch {
	case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/projects.json"):
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(`[{"id":456,"name":"Test Project"}]`)),
			Header:     header,
		}, nil
	case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/documents/999"):
		return &http.Response{
			StatusCode: 404,
			Body:       io.NopCloser(strings.NewReader(`{"error":"not found"}`)),
			Header:     header,
		}, nil
	case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/vaults/999"):
		return &http.Response{
			StatusCode: 404,
			Body:       io.NopCloser(strings.NewReader(`{"error":"not found"}`)),
			Header:     header,
		}, nil
	case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/uploads/999"):
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(`{"id":999,"filename":"report.pdf"}`)),
			Header:     header,
		}, nil
	case req.Method == http.MethodPut:
		return nil, fmt.Errorf("unexpected update request: %s", req.URL.Path)
	default:
		return nil, fmt.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
	}
}

func TestFilesUpdateAutodetectUploadEmptyContentNoChanges(t *testing.T) {
	app := showTestApp(t, &mockFilesAutodetectUploadTransport{})
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--content", "")
	assert.NoError(t, err)
}

func TestFilesUpdateTypedVaultWhitespaceTitleNoChanges(t *testing.T) {
	app, _ := setupMessagesTestApp(t)
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--type", "vault", "--title", "   ")
	assert.NoError(t, err)
}

func TestFilesUpdateTypedUploadWhitespaceContentNoChanges(t *testing.T) {
	app, _ := setupMessagesTestApp(t)
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--type", "upload", "--content", "   ")
	assert.NoError(t, err)
}

func TestFilesUpdateTypedDocumentWhitespaceTitleNoChanges(t *testing.T) {
	app, _ := setupMessagesTestApp(t)
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--type", "document", "--title", "   ")
	assert.NoError(t, err)
}

// TestFilesUpdateDocumentRealTitleWhitespaceContentPreservesExistingContent verifies
// that a real --title paired with whitespace-only --content writes only the title
// and preserves existing content (whitespace doesn't reach the wire).
func TestFilesUpdateDocumentRealTitleWhitespaceContentPreservesExistingContent(t *testing.T) {
	transport := &mockFilesUpdateTransport{}
	app := showTestApp(t, transport)
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--type", "document", "--title", "Updated title", "--content", "   ", "--overwrite")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var body map[string]any
	err = json.Unmarshal(transport.capturedBody, &body)
	require.NoError(t, err)

	assert.Equal(t, "Updated title", body["title"])
	assert.NotContains(t, body, "content", "Basecamp keeps the content the PUT leaves out (bc3#15113)")
}

// mockFilesUploadUpdateTransport supports typed --type upload PUTs; captures the body.
type mockFilesUploadUpdateTransport struct {
	capturedBody []byte
}

func (t *mockFilesUploadUpdateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	switch {
	case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/projects.json"):
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(`[{"id":456,"name":"Test Project"}]`)),
			Header:     header,
		}, nil
	case req.Method == http.MethodPut && strings.Contains(req.URL.Path, "/uploads/999"):
		if req.Body != nil {
			body, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, fmt.Errorf("reading request body: %w", err)
			}
			t.capturedBody = body
			_ = req.Body.Close()
		}
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader(`{"id":999,"filename":"report.pdf"}`)),
			Header:     header,
		}, nil
	default:
		return nil, fmt.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
	}
}

// TestFilesUpdateUploadRealTitleWhitespaceContentSendsOnlyBaseName verifies that a
// real --title paired with whitespace-only --content sends only base_name on the
// wire (no description), so whitespace doesn't overwrite the existing description.
func TestFilesUpdateUploadRealTitleWhitespaceContentSendsOnlyBaseName(t *testing.T) {
	transport := &mockFilesUploadUpdateTransport{}
	app := showTestApp(t, transport)
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--type", "upload", "--title", "report.pdf", "--content", "   ")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var body map[string]any
	err = json.Unmarshal(transport.capturedBody, &body)
	require.NoError(t, err)

	assert.Equal(t, "report.pdf", body["base_name"])
	_, hasDescription := body["description"]
	assert.False(t, hasDescription, "description must not be sent for whitespace-only --content")
}

// TestFilesUpdateUploadWhitespaceTitleRealContentSendsOnlyDescription verifies the
// inverse: whitespace --title paired with real --content sends only description.
func TestFilesUpdateUploadWhitespaceTitleRealContentSendsOnlyDescription(t *testing.T) {
	transport := &mockFilesUploadUpdateTransport{}
	app := showTestApp(t, transport)
	app.Config.ProjectID = "456"

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "update", "999", "--type", "upload", "--title", "   ", "--content", "Quarterly report")
	require.NoError(t, err)
	require.NotEmpty(t, transport.capturedBody)

	var body map[string]any
	err = json.Unmarshal(transport.capturedBody, &body)
	require.NoError(t, err)

	assert.Equal(t, "<p>Quarterly report</p>", body["description"], "an upload description is rich text, read as Markdown like every other")
	_, hasBaseName := body["base_name"]
	assert.False(t, hasBaseName, "base_name must not be sent for whitespace-only --title")
}

// mockFilesCreateTransport backs the docs/uploads create client-visibility tests.
// It switches on method+path, counts every POST (so tests can prove a rejection
// stages nothing), and records whether the vault-inspection GET fired.
type mockFilesCreateTransport struct {
	vaultParent    bool     // GET /vaults/<id> returns a parent (nested) when true
	vaultGetCalled bool     // set when GET /vaults/<id> is hit
	postPaths      []string // every POST path, in order
	uploadBody     []byte   // captured POST /vaults/<id>/uploads.json body
	docBody        []byte   // captured POST /vaults/<id>/documents.json body
}

func (t *mockFilesCreateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	respond := func(code int, body string) (*http.Response, error) {
		return &http.Response{
			StatusCode: code,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     header,
		}, nil
	}
	path := req.URL.Path

	switch {
	case req.Method == http.MethodGet && strings.HasSuffix(path, "/people.json"):
		return respond(200, `[{"id":111,"name":"Ann"},{"id":222,"name":"Bo"}]`)
	case req.Method == http.MethodGet && strings.HasSuffix(path, "/projects.json"):
		return respond(200, `[{"id":123,"name":"Test Project"}]`)
	case req.Method == http.MethodGet && strings.Contains(path, "/projects/"):
		// Dock payload with a single enabled vault tool, consumed by getVaultID
		// on the root/default (no --vault) path.
		return respond(200, `{"id":123,"name":"Test Project","dock":[{"id":555,"name":"vault","title":"Docs & Files","enabled":true}]}`)
	case req.Method == http.MethodGet && strings.Contains(path, "/vaults/"):
		t.vaultGetCalled = true
		if t.vaultParent {
			return respond(200, `{"id":600,"title":"Sub folder","parent":{"id":555,"title":"Docs & Files"}}`)
		}
		return respond(200, `{"id":555,"title":"Docs & Files"}`)
	case req.Method == http.MethodPost && strings.Contains(path, "/attachments.json"):
		t.postPaths = append(t.postPaths, path)
		return respond(201, `{"attachable_sgid":"sgid-abc"}`)
	case req.Method == http.MethodPost && strings.Contains(path, "/uploads.json"):
		t.postPaths = append(t.postPaths, path)
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, fmt.Errorf("reading upload body: %w", err)
		}
		t.uploadBody = body
		return respond(201, `{"id":789,"title":"report","filename":"report.pdf"}`)
	case req.Method == http.MethodPost && strings.Contains(path, "/documents.json"):
		t.postPaths = append(t.postPaths, path)
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, fmt.Errorf("reading document body: %w", err)
		}
		t.docBody = body
		return respond(201, `{"id":999,"title":"For client"}`)
	default:
		return nil, fmt.Errorf("unexpected request: %s %s", req.Method, path)
	}
}

// writeTempUpload creates a real file so richtext.ValidateFile (which runs before
// the visibility gate in runUploadFile) passes.
func writeTempUpload(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "report.pdf")
	require.NoError(t, os.WriteFile(path, []byte("PDF-bytes"), 0o644))
	return path
}

// --- docs create ------------------------------------------------------------

func TestDocsCreateHasVisibleToClientsFlag(t *testing.T) {
	cmd := NewFilesCmd()

	docsCmd, _, err := cmd.Find([]string{"documents", "create"})
	require.NoError(t, err)

	assert.NotNil(t, docsCmd.Flags().Lookup("visible-to-clients"),
		"expected --visible-to-clients flag on docs create")
}

func TestDocsCreateDefaultOmitsVisibleToClients(t *testing.T) {
	transport := &mockFilesCreateTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "documents", "create", "For client", "Body")
	require.NoError(t, err)
	require.NotEmpty(t, transport.docBody)

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.docBody, &body))
	_, present := body["visible_to_clients"]
	assert.False(t, present, "visible_to_clients must be omitted when the flag is not passed")
}

func TestDocsCreateRootVisibleToClientsTrue(t *testing.T) {
	transport := &mockFilesCreateTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "documents", "create", "For client", "Body", "--visible-to-clients")
	require.NoError(t, err)
	require.NotEmpty(t, transport.docBody)

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.docBody, &body))
	assert.Equal(t, true, body["visible_to_clients"])
	assert.False(t, transport.vaultGetCalled, "root target must not inspect the vault")
}

func TestDocsCreateRootVisibleToClientsFalse(t *testing.T) {
	transport := &mockFilesCreateTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "documents", "create", "For client", "Body", "--visible-to-clients=false")
	require.NoError(t, err)
	require.NotEmpty(t, transport.docBody)

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.docBody, &body))
	assert.Equal(t, false, body["visible_to_clients"], "explicit false must reach the wire")
}

func TestDocsCreateExplicitRootVaultVisibleToClientsTrue(t *testing.T) {
	transport := &mockFilesCreateTransport{vaultParent: false}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "documents", "create", "For client", "Body", "--vault", "555", "--visible-to-clients")
	require.NoError(t, err)
	require.True(t, transport.vaultGetCalled, "explicit vault must be inspected")
	require.NotEmpty(t, transport.docBody)

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.docBody, &body))
	assert.Equal(t, true, body["visible_to_clients"])
}

func TestDocsCreateNestedVaultVisibleToClientsRejected(t *testing.T) {
	transport := &mockFilesCreateTransport{vaultParent: true}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "documents", "create", "For client", "Body", "--vault", "600", "--visible-to-clients")
	require.Error(t, err)

	var e *output.Error
	require.True(t, errors.As(err, &e), "expected *output.Error, got %T: %v", err, err)
	assert.Contains(t, e.Message, "root Docs & Files folder")
	assert.Empty(t, transport.postPaths, "a rejected nested target must stage no POSTs")
}

func TestDocsCreateNestedVaultVisibleToClientsFalseRejected(t *testing.T) {
	transport := &mockFilesCreateTransport{vaultParent: true}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "documents", "create", "For client", "Body", "--vault", "600", "--visible-to-clients=false")
	require.Error(t, err)

	var e *output.Error
	require.True(t, errors.As(err, &e), "expected *output.Error, got %T: %v", err, err)
	assert.Empty(t, transport.postPaths, "a nested target is rejected even for false")
}

func TestDocsCreateNestedVaultWithoutFlagSucceeds(t *testing.T) {
	transport := &mockFilesCreateTransport{vaultParent: true}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "documents", "create", "For client", "Body", "--vault", "600")
	require.NoError(t, err)
	assert.False(t, transport.vaultGetCalled, "resolver must short-circuit before inspecting the vault")
	require.NotEmpty(t, transport.docBody)

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.docBody, &body))
	_, present := body["visible_to_clients"]
	assert.False(t, present, "unchanged nested path must omit visible_to_clients")
}

// --- uploads create ---------------------------------------------------------

func TestUploadsCreateHasVisibleToClientsFlag(t *testing.T) {
	cmd := NewFilesCmd()

	upCmd, _, err := cmd.Find([]string{"uploads", "create"})
	require.NoError(t, err)

	assert.NotNil(t, upCmd.Flags().Lookup("visible-to-clients"),
		"expected --visible-to-clients flag on uploads create")
}

func TestUploadsCreateDefaultOmitsVisibleToClients(t *testing.T) {
	transport := &mockFilesCreateTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "uploads", "create", writeTempUpload(t))
	require.NoError(t, err)
	require.NotEmpty(t, transport.uploadBody)

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.uploadBody, &body))
	_, present := body["visible_to_clients"]
	assert.False(t, present, "visible_to_clients must be omitted when the flag is not passed")
}

func TestUploadsCreateRootVisibleToClientsTrue(t *testing.T) {
	transport := &mockFilesCreateTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "uploads", "create", writeTempUpload(t), "--visible-to-clients")
	require.NoError(t, err)
	require.NotEmpty(t, transport.uploadBody)

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.uploadBody, &body))
	assert.Equal(t, true, body["visible_to_clients"])
	assert.False(t, transport.vaultGetCalled, "root target must not inspect the vault")
}

func TestUploadsCreateRootVisibleToClientsFalse(t *testing.T) {
	transport := &mockFilesCreateTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "uploads", "create", writeTempUpload(t), "--visible-to-clients=false")
	require.NoError(t, err)
	require.NotEmpty(t, transport.uploadBody)

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.uploadBody, &body))
	assert.Equal(t, false, body["visible_to_clients"], "explicit false must reach the wire")
}

func TestUploadsCreateExplicitRootVaultVisibleToClientsTrue(t *testing.T) {
	transport := &mockFilesCreateTransport{vaultParent: false}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "uploads", "create", writeTempUpload(t), "--vault", "555", "--visible-to-clients")
	require.NoError(t, err)
	require.True(t, transport.vaultGetCalled, "explicit vault must be inspected")
	require.NotEmpty(t, transport.uploadBody)

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.uploadBody, &body))
	assert.Equal(t, true, body["visible_to_clients"])
}

func TestUploadsCreateNestedVaultVisibleToClientsRejected(t *testing.T) {
	transport := &mockFilesCreateTransport{vaultParent: true}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "uploads", "create", writeTempUpload(t), "--vault", "600", "--visible-to-clients")
	require.Error(t, err)

	var e *output.Error
	require.True(t, errors.As(err, &e), "expected *output.Error, got %T: %v", err, err)
	assert.Contains(t, e.Message, "root Docs & Files folder")
	assert.Empty(t, transport.postPaths, "a rejected nested target must stage no attachment or upload POST")
}

func TestUploadsCreateNestedVaultVisibleToClientsFalseRejected(t *testing.T) {
	transport := &mockFilesCreateTransport{vaultParent: true}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "uploads", "create", writeTempUpload(t), "--vault", "600", "--visible-to-clients=false")
	require.Error(t, err)

	var e *output.Error
	require.True(t, errors.As(err, &e), "expected *output.Error, got %T: %v", err, err)
	assert.Empty(t, transport.postPaths, "a nested target is rejected even for false")
}

func TestUploadsCreateNestedVaultWithoutFlagSucceeds(t *testing.T) {
	transport := &mockFilesCreateTransport{vaultParent: true}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "uploads", "create", writeTempUpload(t), "--vault", "600")
	require.NoError(t, err)
	assert.False(t, transport.vaultGetCalled, "resolver must short-circuit before inspecting the vault")
	require.NotEmpty(t, transport.uploadBody)

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.uploadBody, &body))
	_, present := body["visible_to_clients"]
	assert.False(t, present, "unchanged nested path must omit visible_to_clients")
}

// --- top-level upload shortcut ----------------------------------------------

func TestUploadShortcutHasVisibleToClientsFlag(t *testing.T) {
	cmd := NewUploadCmd()
	assert.NotNil(t, cmd.Flags().Lookup("visible-to-clients"),
		"expected --visible-to-clients flag on the upload shortcut")
}

// newUploadShortcutRoot mounts the top-level `upload` shortcut under a root
// command so its breadcrumb logic (which dereferences cmd.Parent()) matches real
// invocation.
func newUploadShortcutRoot() *cobra.Command {
	root := &cobra.Command{Use: "basecamp"}
	root.AddCommand(NewUploadCmd())
	return root
}

func TestUploadShortcutRootVisibleToClientsTrue(t *testing.T) {
	transport := &mockFilesCreateTransport{}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := newUploadShortcutRoot()
	err := executeMessagesCommand(cmd, app, "upload", writeTempUpload(t), "--visible-to-clients")
	require.NoError(t, err)
	require.NotEmpty(t, transport.uploadBody)

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.uploadBody, &body))
	assert.Equal(t, true, body["visible_to_clients"])
}

func TestUploadShortcutNestedVaultVisibleToClientsRejected(t *testing.T) {
	transport := &mockFilesCreateTransport{vaultParent: true}
	app, _ := setupMessagesMockApp(t, transport)

	cmd := newUploadShortcutRoot()
	err := executeMessagesCommand(cmd, app, "upload", writeTempUpload(t), "--vault", "600", "--visible-to-clients")
	require.Error(t, err)

	var e *output.Error
	require.True(t, errors.As(err, &e), "expected *output.Error, got %T: %v", err, err)
	assert.Empty(t, transport.postPaths, "the shortcut must also stage no POSTs on rejection")
}

// --- files list: account-wide -----------------------------------------------

// filesAccountWideRoute serves the account-wide files feed.
func filesAccountWideRoute(body string) stubRoute {
	return stubRoute{
		method: http.MethodGet,
		path:   "/99999/files.json",
		status: http.StatusOK,
		body:   body,
		// The bounded default walks positive pages until one comes back empty.
		pages: []string{body},
	}
}

// filesProjectScopedRoutes serves everything the project-scoped folder listing
// touches: the dock lookup that finds the root vault, then its three children.
func filesProjectScopedRoutes() []stubRoute {
	return []stubRoute{
		projectsRoute(),
		{method: http.MethodGet, path: "/99999/projects/123.json", status: http.StatusOK,
			body: `{"id":123,"name":"Test Project","dock":[{"id":555,"name":"vault","title":"Docs & Files","enabled":true}]}`},
		{method: http.MethodGet, path: "/99999/vaults/555.json", status: http.StatusOK, body: `{"id":555,"title":"Docs & Files"}`},
		{method: http.MethodGet, path: "/99999/vaults/555/vaults.json", status: http.StatusOK, body: `[]`},
		{method: http.MethodGet, path: "/99999/vaults/555/uploads.json", status: http.StatusOK, body: `[]`},
		{method: http.MethodGet, path: "/99999/vaults/555/documents.json", status: http.StatusOK, body: `[]`},
		{method: http.MethodGet, path: "/99999/vaults/555/cloud_files.json", status: http.StatusOK, body: `[]`},
		{method: http.MethodGet, path: "/99999/vaults/555/google_documents.json", status: http.StatusOK, body: `[]`},
	}
}

func runFilesListCmd(t *testing.T, app *appctx.App, args ...string) error {
	t.Helper()
	return executeRecordingCommand(NewFilesCmd(), app, append([]string{"list"}, args...)...)
}

func requireFilesUsageError(t *testing.T, err error) *output.Error {
	t.Helper()
	require.Error(t, err)
	var e *output.Error
	require.True(t, errors.As(err, &e), "expected *output.Error, got %T: %v", err, err)
	assert.Equal(t, output.CodeUsage, e.Code)
	return e
}

func filesRequestPaths(calls []recordedCall) []string {
	paths := make([]string, 0, len(calls))
	for _, c := range calls {
		paths = append(paths, c.Path)
	}
	return paths
}

func TestFilesListWithConfiguredProjectStaysProjectScoped(t *testing.T) {
	app, transport := setupRecordingTestApp(t, filesProjectScopedRoutes()...)
	app.Config.ProjectID = "123"

	require.NoError(t, runFilesListCmd(t, app))
	paths := filesRequestPaths(transport.recorded())
	assert.NotContains(t, paths, "/99999/files.json")
	assert.Contains(t, paths, "/99999/vaults/555/documents.json")
}

// filesProjectScopedRoutesWith swaps in the given routes for those with the
// same path.
func filesProjectScopedRoutesWith(overrides ...stubRoute) []stubRoute {
	routes := filesProjectScopedRoutes()
	for i, route := range routes {
		for _, override := range overrides {
			if route.path == override.path {
				routes[i] = override
			}
		}
	}
	return routes
}

func runFilesListJSON(t *testing.T, routes []stubRoute) (map[string]any, *recordingTransport) {
	t.Helper()
	buf := &bytes.Buffer{}
	app, transport := setupRecordingTestApp(t, routes...)
	app.Config.ProjectID = "123"
	app.Output = output.New(output.Options{Format: output.FormatJSON, Writer: buf})

	require.NoError(t, runFilesListCmd(t, app))
	var envelope map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))
	return envelope, transport
}

func TestFilesListIncludesTheFoldersCloudFilesAndGoogleDocuments(t *testing.T) {
	envelope, transport := runFilesListJSON(t, filesProjectScopedRoutesWith(
		stubRoute{method: http.MethodGet, path: "/99999/vaults/555/cloud_files.json", status: http.StatusOK,
			body: `[{"id":1,"title":"Brand book","type":"CloudFile"}]`},
		stubRoute{method: http.MethodGet, path: "/99999/vaults/555/google_documents.json", status: http.StatusOK,
			body: `[{"id":4,"title":"Meeting notes","type":"GoogleDocument"}]`},
	))

	assert.Equal(t, []any{
		map[string]any{"id": float64(1), "name": "Brand book", "type": "CloudFile"},
		map[string]any{"id": float64(4), "name": "Meeting notes", "type": "GoogleDocument"},
	}, envelope["data"])
	assert.Equal(t, "0 folders, 0 files, 0 documents, 1 cloud files, 1 Google documents", envelope["summary"])
	assert.NotContains(t, envelope, "notice")

	for _, call := range transport.recorded() {
		assert.NotContains(t, call.Path, "recordings", "the listing reads only the folder")
	}
}

func TestFilesListSaysWhichKindsItCouldNotList(t *testing.T) {
	envelope, _ := runFilesListJSON(t, filesProjectScopedRoutesWith(
		stubRoute{method: http.MethodGet, path: "/99999/vaults/555/uploads.json", status: http.StatusForbidden, body: `{}`},
		stubRoute{method: http.MethodGet, path: "/99999/vaults/555/cloud_files.json", status: http.StatusNotFound, body: ``},
		stubRoute{method: http.MethodGet, path: "/99999/vaults/555/google_documents.json", status: http.StatusNotFound, body: ``},
	))

	assert.Equal(t, "This list may be incomplete: Basecamp couldn't list the folder's uploads, cloud files, Google documents", envelope["notice"])
}

func TestFilesListWithoutProjectListsAccountWide(t *testing.T) {
	app, transport := setupRecordingTestApp(t, filesAccountWideRoute(`[]`))

	require.NoError(t, runFilesListCmd(t, app))
	assert.Equal(t, "/99999/files.json", transport.last(t).Path)
}

func TestFilesListAllProjectsOverridesConfiguredProject(t *testing.T) {
	app, transport := setupRecordingTestApp(t, filesAccountWideRoute(`[]`))
	app.Config.ProjectID = "123"

	require.NoError(t, runFilesListCmd(t, app, "--all-projects"))
	assert.Equal(t, "/99999/files.json", transport.last(t).Path)
}

func TestFilesListAllProjectsConflictsWithExplicitProject(t *testing.T) {
	app, transport := setupRecordingTestApp(t, filesAccountWideRoute(`[]`))

	e := requireFilesUsageError(t, runFilesListCmd(t, app, "--all-projects", "--in", "123"))
	assert.Contains(t, e.Message, "--all-projects conflicts with --project/--in")
	assert.Empty(t, transport.recorded(), "a scope conflict must not reach the network")
}

func TestFilesListAllProjectsConflictsWithRootLevelProject(t *testing.T) {
	app, transport := setupRecordingTestApp(t, filesAccountWideRoute(`[]`))
	app.Flags.Project = "123"

	requireFilesUsageError(t, runFilesListCmd(t, app, "--all-projects"))
	assert.Empty(t, transport.recorded())
}

func TestFilesListAccountWideRejectsVault(t *testing.T) {
	app, transport := setupRecordingTestApp(t, filesAccountWideRoute(`[]`))

	e := requireFilesUsageError(t, runFilesListCmd(t, app, "--vault", "555"))
	assert.Contains(t, e.Message, "--vault/--folder")
	assert.Empty(t, filesRequestPaths(transport.recorded()), "a rejected scope-child flag lists nothing")
}

func TestFilesListAccountWideRejectsFolderAlias(t *testing.T) {
	app, _ := setupRecordingTestApp(t, filesAccountWideRoute(`[]`))

	e := requireFilesUsageError(t, runFilesListCmd(t, app, "--folder", "555"))
	assert.Contains(t, e.Message, "--vault/--folder")
}

func TestFilesListKindRejectedWithExplicitProject(t *testing.T) {
	app, transport := setupRecordingTestApp(t, filesProjectScopedRoutes()...)

	e := requireFilesUsageError(t, runFilesListCmd(t, app, "--in", "123", "--kind", "images"))
	assert.Contains(t, e.Message, "--kind only applies to the account-wide file listing")
	assert.Empty(t, filesRequestPaths(transport.recorded()), "a rejected filter must not list the project")
}

func TestFilesListKindRejectedWithRootLevelProject(t *testing.T) {
	app, _ := setupRecordingTestApp(t, filesProjectScopedRoutes()...)
	app.Flags.Project = "123"

	e := requireFilesUsageError(t, runFilesListCmd(t, app, "--kind", "images"))
	assert.Contains(t, e.Message, "--kind")
}

func TestFilesListKindRejectedWithConfiguredProject(t *testing.T) {
	app, _ := setupRecordingTestApp(t, filesProjectScopedRoutes()...)
	app.Config.ProjectID = "123"

	e := requireFilesUsageError(t, runFilesListCmd(t, app, "--kind", "images"))
	assert.Contains(t, e.Message, "--kind")
}

func TestFilesListPersonRejectedWithConfiguredProject(t *testing.T) {
	app, _ := setupRecordingTestApp(t, filesProjectScopedRoutes()...)
	app.Config.ProjectID = "123"

	e := requireFilesUsageError(t, runFilesListCmd(t, app, "--person", "me"))
	assert.Contains(t, e.Message, "--person only applies to the account-wide file listing")
}

func TestFilesListInvalidKindListsAcceptedValues(t *testing.T) {
	app, transport := setupRecordingTestApp(t, filesAccountWideRoute(`[]`))

	e := requireFilesUsageError(t, runFilesListCmd(t, app, "--kind", "spreadsheets"))
	assert.Contains(t, e.Message, "spreadsheets")
	assert.Contains(t, e.Hint, "all, images, pdfs, documents, videos")
	assert.Empty(t, filesRequestPaths(transport.recorded()))
}

func TestFilesListKindReachesTheQuery(t *testing.T) {
	app, transport := setupRecordingTestApp(t, filesAccountWideRoute(`[]`))

	require.NoError(t, runFilesListCmd(t, app, "--kind", "IMAGES"))
	assert.Contains(t, transport.last(t).Query, "kind=images")
}

func TestFilesListPersonResolvesAndReachesTheQuery(t *testing.T) {
	app, transport := setupRecordingTestApp(t,
		filesAccountWideRoute(`[]`),
		stubRoute{method: http.MethodGet, path: "/99999/people.json", status: http.StatusOK, body: `[{"id":77,"name":"Ann Perkins"},{"id":88,"name":"Bo Diaz"}]`},
	)

	require.NoError(t, runFilesListCmd(t, app, "--person", "Ann Perkins", "--person", "88"))
	query := transport.last(t).Query
	assert.Contains(t, query, "77")
	assert.Contains(t, query, "88")
}

// The old default asked for page 0 — the full-account crawl — and that is the
// request that returned a 500 mid-listing with no flag available to step around
// it. The default is now a bounded walk over positive pages.
func TestFilesListAccountWideDefaultWalksBoundedPages(t *testing.T) {
	app, transport := setupRecordingTestApp(t, filesAccountWideRoute(`[]`))

	require.NoError(t, runFilesListCmd(t, app))
	assert.Equal(t, []string{"page=1"}, transport.queriesFor("/99999/files.json"),
		"an empty first page ends the walk immediately")
}

// --all is the one spelling that still asks for the whole account.
func TestFilesListAccountWideAllFollowsEveryPage(t *testing.T) {
	app, transport := setupRecordingTestApp(t, filesAccountWideRoute(`[]`))

	require.NoError(t, runFilesListCmd(t, app, "--all"))
	assert.Equal(t, []string{""}, transport.queriesFor("/99999/files.json"),
		"the endpoint spells the full crawl as an absent page")
}

func TestFilesListAccountWidePageAsksForExactlyThatPage(t *testing.T) {
	app, transport := setupRecordingTestApp(t, filesAccountWideRoute(`[]`))

	require.NoError(t, runFilesListCmd(t, app, "--page", "4"))
	assert.Equal(t, []string{"page=4"}, transport.queriesFor("/99999/files.json"))
}

// Every account-wide listing needs a bounded default and a way to ask for more.
// files list had neither, so a 500 mid-crawl left no way to step around the bad
// page. The three group constructors share newFilesListCmd, so the flags have
// to be present under all six spellings, not just the one they were added for.
func TestFilesListHasPaginationFlagsUnderEverySpelling(t *testing.T) {
	spellings := map[string]func() *cobra.Command{
		"files":  NewFilesCmd,
		"vaults": NewVaultsCmd,
		"docs":   NewDocsCmd,
	}

	for spelling, ctor := range spellings {
		t.Run(spelling, func(t *testing.T) {
			listCmd, _, err := ctor().Find([]string{"list"})
			require.NoError(t, err)

			for _, name := range []string{"limit", "page", "all"} {
				assert.NotNil(t, listCmd.Flags().Lookup(name), "%s list must carry --%s", spelling, name)
			}
			assert.Equal(t, "n", listCmd.Flags().Lookup("limit").Shorthand)
		})
	}
}

// The flags are account-wide only: a project's folder listing is three
// unpaginated SDK calls with nowhere to put a page number. Accepting a cap and
// then ignoring it is precisely the defect the contract forbids.
func TestFilesListProjectScopedRejectsPaginationFlags(t *testing.T) {
	for _, flag := range []string{"--limit=5", "--page=2", "--all"} {
		t.Run(flag, func(t *testing.T) {
			app, _ := setupMessagesTestApp(t)
			cmd := NewFilesCmd()

			err := executeMessagesCommand(cmd, app, "list", "--in", "123", flag)

			require.Error(t, err, "a project-scoped folder listing has no pagination to thread")
			assert.Contains(t, err.Error(), "does not apply to a project's folder listing")
		})
	}
}

func TestFilesListMachineFormatKeepsRawPayload(t *testing.T) {
	buf := &bytes.Buffer{}
	app, _ := setupRecordingTestApp(t, filesAccountWideRoute(filesAccountWideFixture))
	app.Output = output.New(output.Options{Format: output.FormatJSON, Writer: buf})

	require.NoError(t, runFilesListCmd(t, app))
	assert.Contains(t, buf.String(), "attachable_sgid", "machine output keeps the SDK payload")
}

func TestFilesListStyledFormatFlattensRows(t *testing.T) {
	buf := &bytes.Buffer{}
	app, _ := setupRecordingTestApp(t, filesAccountWideRoute(filesAccountWideFixture))
	app.Output = output.New(output.Options{Format: output.FormatStyled, Writer: buf})

	require.NoError(t, runFilesListCmd(t, app))
	rendered := buf.String()
	assert.NotContains(t, rendered, "attachable_sgid", "styled output renders flattened rows")
	assert.Contains(t, rendered, "Test Project")
	assert.Contains(t, rendered, "report.pdf")
}

// filesAccountWideFixture carries one file per wire variant: a full upload, a
// document with no blob metadata, and a bare attachment with no title.
const filesAccountWideFixture = `[
  {"id":1,"title":"report.pdf","type":"Upload","byte_size":2048,"filename":"report.pdf","created_at":"2026-07-01T10:00:00.000Z","bucket":{"id":123,"name":"Test Project","type":"Project"}},
  {"id":2,"title":"Spec","type":"Document","content":"<div>hi</div>","bucket":{"id":123,"name":"Test Project","type":"Project"}},
  {"type":"Attachment","attachable_sgid":"sgid-abc","filename":"pasted.png","byte_size":17}
]`

func TestFlattenAccountWideFilesNilChecksEveryField(t *testing.T) {
	rows := flattenAccountWideFiles([]basecamp.EverythingFile{{}})

	require.Len(t, rows, 1)
	assert.Empty(t, rows[0], "an all-nil file must fabricate no columns")
}

func TestFlattenAccountWideFilesFallsBackToFilename(t *testing.T) {
	name := "pasted.png"
	size := int64(17)
	rows := flattenAccountWideFiles([]basecamp.EverythingFile{{Filename: &name, ByteSize: &size}})

	require.Len(t, rows, 1)
	assert.Equal(t, "pasted.png", rows[0]["name"])
	assert.Equal(t, "17b", rows[0]["size"])
}

// vaults/folders and docs/documents share files list's leaf, but the
// account-wide feed carries no folder variant, so the folder spellings must
// say so rather than return a folder-less listing under a folder name.
func TestFilesGroupSpellingsGetHonestAccountWideSemantics(t *testing.T) {
	t.Run("folders refuse account-wide", func(t *testing.T) {
		for _, args := range [][]string{{"list", "--all-projects"}, {"list"}} {
			app, transport := setupRecordingTestApp(t)
			err := executeRecordingCommand(NewVaultsCmd(), app, args...)
			require.Error(t, err)

			var e *output.Error
			require.True(t, errors.As(err, &e), "expected *output.Error, got %T", err)
			assert.Contains(t, e.Message, "folders have no account-wide listing")
			assert.Empty(t, transport.recorded(), "must refuse before any request")
		}
	})

	t.Run("docs pin the documents kind", func(t *testing.T) {
		app, transport := setupRecordingTestApp(t, stubRoute{
			method: http.MethodGet, path: "/99999/files.json", status: http.StatusOK, body: `[]`,
		})
		require.NoError(t, executeRecordingCommand(NewDocsCmd(), app, "list", "--all-projects"))
		assert.Contains(t, transport.last(t).Query, "kind=documents")
	})

	t.Run("docs reject a contradicting kind", func(t *testing.T) {
		app, _ := setupRecordingTestApp(t)
		err := executeRecordingCommand(NewDocsCmd(), app, "list", "--all-projects", "--kind", "images")
		require.Error(t, err)

		var e *output.Error
		require.True(t, errors.As(err, &e), "expected *output.Error, got %T", err)
		assert.Contains(t, e.Message, "--kind cannot narrow an account-wide document listing")
	})

	t.Run("files stays unfiltered", func(t *testing.T) {
		app, transport := setupRecordingTestApp(t, stubRoute{
			method: http.MethodGet, path: "/99999/files.json", status: http.StatusOK, body: `[]`,
		})
		require.NoError(t, executeRecordingCommand(NewFilesCmd(), app, "list", "--all-projects"))
		assert.NotContains(t, transport.last(t).Query, "kind=")
	})
}

// mockUploadVersionsTransport serves the versions listing for upload 789 and
// records every path it is asked for, so a stray call to the wrong endpoint
// fails the test instead of passing on a lucky response.
type mockUploadVersionsTransport struct {
	requests []string
}

func (t *mockUploadVersionsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.requests = append(t.requests, req.Method+" "+req.URL.Path)

	header := make(http.Header)
	header.Set("Content-Type", "application/json")

	if req.Method != http.MethodGet || !strings.HasSuffix(req.URL.Path, "/uploads/789/versions.json") {
		return nil, fmt.Errorf("unexpected request: %s %s", req.Method, req.URL.Path)
	}

	// The body is the shape production serves (captured from a live canary of
	// bc3's versions partial): reverse-chronological version EVENTS, the file
	// each one recorded nested under "upload", exactly one of them current.
	return &http.Response{
		StatusCode: 200,
		Body: io.NopCloser(strings.NewReader(
			`[{"id":791,"recording_id":789,"action":"blob_changed","created_at":"2026-08-11T21:11:00Z","creator":{"id":1,"name":"Clawdito"},"upload":{"filename":"report-v2.pdf","content_type":"application/pdf","byte_size":109,"download_url":"https://example.test/v2","app_download_url":"https://example.test/app/v2","current":true}},{"id":790,"recording_id":789,"action":"created","created_at":"2026-08-11T21:10:00Z","creator":{"id":1,"name":"Clawdito"},"upload":{"filename":"report.pdf","content_type":"application/pdf","byte_size":73,"download_url":"https://example.test/v1","app_download_url":"https://example.test/app/v1","current":false}}]`,
		)),
		Header: header,
	}, nil
}

// TestFilesVersionsListsUploadVersions verifies the command reaches the
// account-level versions endpoint — no project scope, no extra lookups.
func TestFilesVersionsListsUploadVersions(t *testing.T) {
	transport := &mockUploadVersionsTransport{}
	app := showTestApp(t, transport)

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "versions", "789")
	require.NoError(t, err)

	assert.Equal(t, []string{"GET /99999/uploads/789/versions.json"}, transport.requests)
}

// TestFilesVersionsAcceptsURL verifies a pasted upload URL resolves to the
// same request as the bare ID.
func TestFilesVersionsAcceptsURL(t *testing.T) {
	transport := &mockUploadVersionsTransport{}
	app := showTestApp(t, transport)

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "versions", "https://3.basecamp.com/0099999/buckets/456/uploads/789")
	require.NoError(t, err)

	assert.Equal(t, []string{"GET /99999/uploads/789/versions.json"}, transport.requests)
}

// TestFlattenUploadVersionsCarriesTheRecordedFile pins the display contract
// for version events: the file each event recorded surfaces from the nested
// upload, exactly one row is current, and the row id is the event's — there
// is deliberately no row field carrying an id that `files show` would 404 on.
func TestFlattenUploadVersionsCarriesTheRecordedFile(t *testing.T) {
	byteSize := int64(73)
	rows := flattenUploadVersions([]basecamp.UploadVersion{
		{
			ID: 791, Action: "blob_changed",
			Creator: basecamp.Person{Name: "Clawdito"},
			Upload: &basecamp.UploadVersionFile{
				Filename: "report-v2.pdf", Current: true,
				DownloadURL: "https://example.test/v2",
			},
		},
		{
			ID: 790, Action: "created",
			Creator: basecamp.Person{Name: "Clawdito"},
			Upload: &basecamp.UploadVersionFile{
				Filename: "report.pdf", ByteSize: &byteSize, Current: false,
				DownloadURL: "https://example.test/v1",
			},
		},
		// A deleted recordable leaves the event behind with no upload at all.
		{ID: 780, Action: "created", Creator: basecamp.Person{Name: "Clawdito"}},
	})

	require.Len(t, rows, 3)
	assert.Equal(t, int64(791), rows[0]["id"], "row id is the version event's id")
	assert.Equal(t, "report-v2.pdf", rows[0]["filename"])
	assert.Equal(t, "Clawdito", rows[0]["creator"], "creator flattens to the name")

	currents := 0
	for _, row := range rows {
		if cur, ok := row["current"].(bool); ok && cur {
			currents++
		}
	}
	assert.Equal(t, 1, currents, "exactly one version is current")

	assert.Equal(t, int64(73), rows[1]["byte_size"])
	assert.NotContains(t, rows[2], "filename", "an upload-less event gets no file columns")
	assert.NotContains(t, rows[2], "current", "an upload-less event gets no file columns")
}

// mockFilesReplaceTransport serves the two-step replace flow: staging the
// attachment, then POSTing the new version to upload 789. Any other request
// fails the test.
type mockFilesReplaceTransport struct {
	postPaths   []string
	versionBody []byte
}

func (t *mockFilesReplaceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	respond := func(status int, body string) (*http.Response, error) {
		return &http.Response{
			StatusCode: status,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     header,
		}, nil
	}

	path := req.URL.Path
	switch {
	case req.Method == http.MethodPost && strings.Contains(path, "/attachments.json"):
		t.postPaths = append(t.postPaths, path)
		return respond(201, `{"attachable_sgid":"sgid-v2"}`)
	case req.Method == http.MethodPost && strings.HasSuffix(path, "/uploads/789/versions.json"):
		t.postPaths = append(t.postPaths, path)
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, fmt.Errorf("reading version body: %w", err)
		}
		t.versionBody = body
		return respond(201, `{"id":789,"title":"report","filename":"report-v2.pdf","byte_size":9}`)
	default:
		return nil, fmt.Errorf("unexpected request: %s %s", req.Method, path)
	}
}

// TestFilesReplaceStagesAndCreatesVersion pins the two-step flow and the
// carry-forward default: no --description means no description key on the
// wire, which the server reads as "keep the current one".
func TestFilesReplaceStagesAndCreatesVersion(t *testing.T) {
	transport := &mockFilesReplaceTransport{}
	app := showTestApp(t, transport)

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "replace", "789", writeTempUpload(t))
	require.NoError(t, err)

	require.Len(t, transport.postPaths, 2)
	assert.Contains(t, transport.postPaths[0], "/attachments.json")
	assert.Contains(t, transport.postPaths[1], "/uploads/789/versions.json")

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.versionBody, &body))
	assert.Equal(t, "sgid-v2", body["attachable_sgid"])
	_, hasDescription := body["description"]
	assert.False(t, hasDescription, "omitted --description must not reach the wire")
	_, hasNotify := body["notify"]
	assert.False(t, hasNotify, "no notify field means notify nobody")
	_, hasBaseName := body["base_name"]
	assert.False(t, hasBaseName, "omitted --base-name keeps the uploaded filename")
}

// TestFilesReplaceAcceptsURL verifies a pasted upload URL resolves to the
// same versions endpoint as the bare ID.
func TestFilesReplaceAcceptsURL(t *testing.T) {
	transport := &mockFilesReplaceTransport{}
	app := showTestApp(t, transport)

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "replace", "https://3.basecamp.com/0099999/buckets/456/uploads/789", writeTempUpload(t))
	require.NoError(t, err)
	require.Len(t, transport.postPaths, 2)
	assert.Contains(t, transport.postPaths[1], "/uploads/789/versions.json")
}

// TestFilesReplaceRejectsBeforeStaging pins that every locally-detectable
// problem — a URL for a different account, a non-positive ID, a description
// whose local image reference doesn't resolve — fails before ANY request is
// made, so a large replacement is never transferred toward a doomed call.
func TestFilesReplaceRejectsBeforeStaging(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
	}{
		"foreign-account URL": {
			args: []string{"replace", "https://3.basecamp.com/0012345/buckets/456/uploads/789", ""},
		},
		"zero upload ID": {
			args: []string{"replace", "0", ""},
		},
		"unresolvable description image": {
			args: []string{"replace", "789", "", "--description", "![preview](missing-image-file.png)"},
		},
		"same-account URL of another recording type": {
			args: []string{"replace", "https://3.basecamp.com/0099999/buckets/456/todos/789", ""},
		},
		"uploads collection URL (vault-scoped)": {
			args: []string{"replace", "https://3.basecamp.com/0099999/buckets/456/vaults/555/uploads", ""},
		},
		"untrusted host with matching account and path": {
			args: []string{"replace", "https://evil.example/99999/buckets/456/uploads/789", ""},
		},
		"description mixing a valid and a missing image": {
			// The valid image must NOT upload before the missing one is
			// discovered — resolveLocalImages preflights every reference.
			args: []string{"replace", "789", "", "--description", "![gone](missing-image-file.png) and ![ok](VALID_IMAGE)"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			transport := &mockFilesReplaceTransport{}
			app := showTestApp(t, transport)

			args := tc.args
			args[2] = writeTempUpload(t)
			for i, a := range args {
				if strings.Contains(a, "VALID_IMAGE") {
					img := filepath.Join(t.TempDir(), "ok.png")
					require.NoError(t, os.WriteFile(img, []byte("png-bytes"), 0o644))
					args[i] = strings.ReplaceAll(a, "VALID_IMAGE", img)
				}
			}
			cmd := NewFilesCmd()
			err := executeMessagesCommand(cmd, app, args...)
			require.Error(t, err)
			assert.Empty(t, transport.postPaths, "nothing may be staged or mutated")
		})
	}
}

// TestScopeProject pins breadcrumb scope sourcing: the group flag wins, the
// root-level --project (app.Flags.Project) fills in behind it, and the config
// default is deliberately absent — a copier's own config supplies that one.
func TestScopeProject(t *testing.T) {
	app := &appctx.App{Flags: appctx.GlobalFlags{Project: "root-flag"}}
	assert.Equal(t, "group-flag", scopeProject(app, "group-flag"))
	assert.Equal(t, "root-flag", scopeProject(app, ""))
	app.Flags.Project = ""
	assert.Equal(t, "", scopeProject(app, ""))
}

// TestBreadcrumbsQuoteTheProjectTheyCarry pins the breadcrumb encoding at
// the caller. This package used to hold its own copy of the quoting and
// this test called it directly; the copy is richtext.ShellQuote now, so the
// test asks the breadcrumb itself instead — inert names pass bare, and
// everything else is single-quoted so no shell syntax survives. Quoting is
// an encoding, not a metacharacter list.
func TestBreadcrumbsQuoteTheProjectTheyCarry(t *testing.T) {
	for input, want := range map[string]string{
		"789":                " --project 789",
		"release;id":         ` --project 'release;id'`,
		"$(command) project": ` --project '$(command) project'`,
		"My Project":         ` --project 'My Project'`,
		"O'Brien's":          ` --project 'O'\''Brien'\''s'`,
		"":                   "",
	} {
		assert.Equal(t, want, breadcrumbScope(input), "breadcrumbScope(%q)", input)
	}
}

// And the upload reference a breadcrumb echoes back gets the same treatment:
// a plain ID or URL stays readable, a URL carrying shell syntax does not
// survive as shell syntax.
func TestABreadcrumbReferenceIsQuotedLikeTheProject(t *testing.T) {
	for input, want := range map[string]string{
		"789": "789",
		"https://3.basecamp.com/0099999/buckets/456/uploads/789":                  "https://3.basecamp.com/0099999/buckets/456/uploads/789",
		"https://3.basecamp.com/0099999/buckets/456/uploads/789?x=$(touch pwned)": `'https://3.basecamp.com/0099999/buckets/456/uploads/789?x=$(touch pwned)'`,
		"": `''`,
	} {
		assert.Equal(t, want, richtext.ShellQuote(input), "richtext.ShellQuote(%q)", input)
	}
}

// TestFilesReplaceBaseNameReachesTheWire pins --base-name: the rename travels
// as base_name (the server keeps the staged file's extension), and omitting
// the flag keeps the field off the wire so the uploaded name stands.
func TestFilesReplaceBaseNameReachesTheWire(t *testing.T) {
	transport := &mockFilesReplaceTransport{}
	app := showTestApp(t, transport)

	cmd := NewFilesCmd()
	err := executeMessagesCommand(cmd, app, "replace", "789", writeTempUpload(t), "--base-name", "build-v2")
	require.NoError(t, err)

	var body map[string]any
	require.NoError(t, json.Unmarshal(transport.versionBody, &body))
	assert.Equal(t, "build-v2", body["base_name"])
}

// TestFilesReplaceDescriptionTriState pins the presence-aware description:
// a provided value is sent as HTML, an explicit empty string is sent (and
// clears server-side), and omission stays off the wire (covered above).
func TestFilesReplaceDescriptionTriState(t *testing.T) {
	for name, tc := range map[string]struct {
		flagValue string
		expect    func(t *testing.T, desc any)
	}{
		"markdown value becomes HTML": {
			flagValue: "New **build**",
			expect: func(t *testing.T, desc any) {
				assert.Contains(t, desc, "<strong>build</strong>")
			},
		},
		"explicit empty clears": {
			flagValue: "",
			expect: func(t *testing.T, desc any) {
				assert.Equal(t, "", desc)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			transport := &mockFilesReplaceTransport{}
			app := showTestApp(t, transport)

			cmd := NewFilesCmd()
			err := executeMessagesCommand(cmd, app, "replace", "789", writeTempUpload(t), "--description", tc.flagValue)
			require.NoError(t, err)

			var body map[string]any
			require.NoError(t, json.Unmarshal(transport.versionBody, &body))
			desc, hasDescription := body["description"]
			require.True(t, hasDescription, "--description must reach the wire")
			tc.expect(t, desc)
		})
	}
}

// TestFilesVersionsRejectsConflictingPagination pins the same pagination
// contract the other bounded listings use: --page disables the walk, so it
// cannot be combined with --all or --limit, and only page 1 is reachable.
func TestFilesVersionsRejectsConflictingPagination(t *testing.T) {
	for name, args := range map[string][]string{
		"--all with --limit": {"versions", "789", "--all", "--limit", "5"},
		"--page with --all":  {"versions", "789", "--page", "1", "--all"},
		"--page beyond 1":    {"versions", "789", "--page", "2"},
	} {
		t.Run(name, func(t *testing.T) {
			transport := &mockUploadVersionsTransport{}
			app := showTestApp(t, transport)

			err := executeMessagesCommand(NewFilesCmd(), app, args...)
			require.Error(t, err)
			assert.Empty(t, transport.requests, "must refuse before any request")
		})
	}
}

// --- files move -------------------------------------------------------------

// mockFilesMoveTransport answers the filing POST with moveStatus/moveBody and
// the best-effort title lookups that follow a successful move: the folder by
// its vault ID, and the item as a document (the vault and upload probes 404).
type mockFilesMoveTransport struct {
	itemType   string // what recording 123 is; not found when empty
	itemStatus int
	moveStatus int
	moveBody   string
	movePaths  []string
	moveBodies []string
	getPaths   []string
}

func (t *mockFilesMoveTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	respond := func(code int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: header}, nil
	}
	path := req.URL.Path
	if req.Method == http.MethodGet {
		t.getPaths = append(t.getPaths, path)
	}

	switch {
	case req.Method == http.MethodPost && strings.HasSuffix(path, "/filing.json"):
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		t.movePaths = append(t.movePaths, path)
		t.moveBodies = append(t.moveBodies, string(body))
		status := t.moveStatus
		if status == 0 {
			status = http.StatusNoContent
		}
		return respond(status, t.moveBody)
	case strings.HasSuffix(path, "/recordings/123.json") && (t.itemType != "" || t.itemStatus != 0):
		return respond(cmp.Or(t.itemStatus, 200), fmt.Sprintf(`{"id":123,"type":%q}`, t.itemType))
	case req.Method == http.MethodGet && strings.Contains(path, "/vaults/456"):
		return respond(200, `{"id":456,"title":"Designs","bucket":{"id":77,"name":"Launch","type":"Project"}}`)
	case req.Method == http.MethodGet && strings.Contains(path, "/uploads/123"):
		return respond(200, `{"id":123,"filename":"spec.pdf","bucket":{"id":77,"name":"Launch","type":"Project"}}`)
	case req.Method == http.MethodGet && strings.Contains(path, "/documents/123"):
		return respond(200, `{"id":123,"title":"Spec","bucket":{"id":77,"name":"Launch","type":"Project"}}`)
	case req.Method == http.MethodGet && (strings.HasSuffix(path, "/recordings/456.json") || strings.HasSuffix(path, "/recordings/654.json")):
		return respond(200, `{"id":456,"type":"Vault","parent":{"id":400,"type":"Vault"}}`)
	case req.Method == http.MethodGet && strings.HasSuffix(path, "/recordings/400.json"):
		return respond(200, `{"id":400,"type":"Vault"}`)
	case req.Method == http.MethodGet:
		return respond(404, `{"error":"Not found"}`)
	default:
		return nil, fmt.Errorf("unexpected request: %s %s", req.Method, path)
	}
}

func runFilesMove(t *testing.T, transport http.RoundTripper, args ...string) (map[string]any, error) {
	t.Helper()
	stdout := &bytes.Buffer{}
	app := showTestAppWithOutput(t, transport, output.FormatJSON, stdout, &bytes.Buffer{})
	app.Flags.Hints = true // keep breadcrumbs in the envelope

	cmd := NewFilesCmd()
	err := executeCommand(cmd, app, append([]string{"move"}, args...)...)
	if err != nil || stdout.Len() == 0 {
		return nil, err
	}
	var envelope map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &envelope))
	return envelope, nil
}

func TestFilesMovePostsTheFiling(t *testing.T) {
	transport := &mockFilesMoveTransport{}
	envelope, err := runFilesMove(t, transport, "123", "--to", "456", "--position", "2")
	require.NoError(t, err)

	require.Equal(t, []string{"/99999/recordings/123/filing.json"}, transport.movePaths)
	assert.JSONEq(t, `{"parent_id":456,"position":2}`, transport.moveBodies[0])

	assert.Equal(t, map[string]any{"id": float64(123), "status": "moved", "folder_id": float64(456), "position": float64(2)}, envelope["data"])
	assert.Equal(t, "Moved Spec into Designs at position 2", envelope["summary"])
	assertMoveBreadcrumbs(t, envelope, "basecamp files show 123 --in 77", "basecamp files list --vault 456 --in 77")
}

// Basecamp moves a to-do or group into another list through the same request,
// where clients may see it.
func TestFilesMoveTakesOnlyDocumentsFilesAndFolders(t *testing.T) {
	for typ, moves := range map[string]bool{
		"Document": true, "Upload": true, "Vault": true, "CloudFile": true, "GoogleDocument": true,
		"Todo": false, "Todolist": false, "Kanban::Card": false,
	} {
		transport := &mockFilesMoveTransport{itemType: typ}
		_, err := runFilesMove(t, transport, "123", "--to", "456")
		if moves {
			require.NoError(t, err, typ)
			assert.Len(t, transport.movePaths, 1)
			continue
		}
		require.Error(t, err, typ)
		assert.Contains(t, err.Error(), "#123 is a "+typ+", not a document, file or folder")
		assert.Empty(t, transport.movePaths)
	}

	transport := &mockFilesMoveTransport{itemStatus: http.StatusForbidden}
	_, err := runFilesMove(t, transport, "123", "--to", "456")
	require.Error(t, err)
	assert.Empty(t, transport.movePaths)
}

func assertMoveBreadcrumbs(t *testing.T, envelope map[string]any, want ...string) {
	t.Helper()
	crumbs := envelope["breadcrumbs"].([]any)
	got := make([]string, 0, len(crumbs))
	for _, b := range crumbs {
		got = append(got, b.(map[string]any)["cmd"].(string))
	}
	assert.Equal(t, want, got)
}

func TestFilesMoveAcceptsURLsAndOmitsAnUnsetPosition(t *testing.T) {
	transport := &mockFilesMoveTransport{}
	envelope, err := runFilesMove(t, transport,
		"https://3.basecamp.com/0099999/buckets/77/uploads/123",
		"--to", "https://3.basecamp.com/0099999/buckets/77/vaults/456")
	require.NoError(t, err)

	require.Equal(t, []string{"/99999/recordings/123/filing.json"}, transport.movePaths)
	assert.JSONEq(t, `{"parent_id":456}`, transport.moveBodies[0])
	assert.Equal(t, map[string]any{"id": float64(123), "status": "moved", "folder_id": float64(456)}, envelope["data"])
	// The URL says it is an upload, so the title comes from the one upload
	// lookup, not from probing documents first (the mock has a document 123 too).
	assert.Equal(t, "Moved spec.pdf into Designs", envelope["summary"])
	assert.Len(t, transport.getPaths, 5, "the item's type, whether clients see the folder (itself and Docs & Files), then one lookup for the item and one for the folder: %v", transport.getPaths)
}

// An account ID is a number, so a zero-padded spelling of the session's
// account is the same account, not another one.
func TestFilesMoveAcceptsAZeroPaddedAccountInAURL(t *testing.T) {
	transport := &mockFilesMoveTransport{}
	_, err := runFilesMove(t, transport,
		"https://3.basecamp.com/0099999/buckets/77/uploads/123",
		"--to", "https://3.basecamp.com/0099999/buckets/77/vaults/456")
	require.NoError(t, err)
	require.Equal(t, []string{"/99999/recordings/123/filing.json"}, transport.movePaths)
}

// A zero-padded bucket is no spelling bc3 writes; the resolver refuses it,
// where the hand-written parser read it as the same project.
func TestFilesMoveRefusesZeroPaddedProjectsInURLs(t *testing.T) {
	transport := &mockFilesMoveTransport{}
	_, err := runFilesMove(t, transport,
		"https://3.basecamp.com/0099999/buckets/077/uploads/123",
		"--to", "https://3.basecamp.com/0099999/buckets/77/vaults/456")
	require.Error(t, err)
	assert.Empty(t, transport.movePaths)
}

func TestFilesMoveFallsBackToIDsWhenTitlesAreUnavailable(t *testing.T) {
	transport := &mockFilesMoveTransport{}
	envelope, err := runFilesMove(t, transport, "321", "--to", "654")
	require.NoError(t, err)

	require.Equal(t, []string{"/99999/recordings/321/filing.json"}, transport.movePaths)
	assert.Equal(t, "Moved #321 into folder #654", envelope["summary"])
	assertMoveBreadcrumbs(t, envelope, "basecamp files show 321")
}

// Without --to there is nothing to do, so an interactive run shows help (as
// cards move does) and posts nothing.
func TestFilesMoveWithoutDestinationShowsHelp(t *testing.T) {
	transport := &mockFilesMoveTransport{}
	_, err := runFilesMove(t, transport, "123")
	require.NoError(t, err)
	assert.Empty(t, transport.movePaths)
}

func TestFilesMoveRefusesBadArgumentsBeforeTheWire(t *testing.T) {
	cases := map[string][]string{
		"zero position":             {"123", "--to", "456", "--position", "0"},
		"negative position":         {"123", "--to", "456", "--position", "-1"},
		"non-numeric destination":   {"123", "--to", "Designs"},
		"non-folder destination":    {"123", "--to", "https://3.basecamp.com/0099999/buckets/77/documents/456"},
		"non-file item URL":         {"https://3.basecamp.com/0099999/buckets/77/messages/123", "--to", "456"},
		"folder listing item URL":   {"https://3.basecamp.com/0099999/buckets/77/vaults/456/documents", "--to", "789"},
		"zero item ID":              {"0", "--to", "456"},
		"zero folder ID":            {"123", "--to", "0"},
		"folder listing --to":       {"123", "--to", "https://3.basecamp.com/0099999/buckets/77/vaults/456/vaults"},
		"untrusted item host":       {"https://evil.example/99999/buckets/77/documents/123", "--to", "456"},
		"untrusted folder host":     {"123", "--to", "https://evil.example/99999/buckets/77/vaults/456"},
		"item in another account":   {"https://3.basecamp.com/0011111/buckets/77/documents/123", "--to", "456"},
		"folder in another account": {"123", "--to", "https://3.basecamp.com/0011111/buckets/77/vaults/456"},
		"another project":           {"https://3.basecamp.com/0099999/buckets/77/documents/123", "--to", "https://3.basecamp.com/0099999/buckets/88/vaults/456"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			transport := &mockFilesMoveTransport{}
			_, err := runFilesMove(t, transport, args...)

			var e *output.Error
			require.True(t, errors.As(err, &e), "expected *output.Error, got %T: %v", err, err)
			assert.Equal(t, output.CodeUsage, e.Code)
			assert.Empty(t, transport.movePaths, "nothing should be posted")
		})
	}
}

func TestFilesMoveExplainsRefusals(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		code     string
		contains string
		message  string
	}{
		{"vault into its own subfolder", 422, `{"error":"Parent must not be self or descendant"}`, output.CodeValidation, "", "Basecamp refused the move: Parent must not be self or descendant"},
		{"inactive destination or item", 422, ``, output.CodeValidation, "active folder", "Basecamp refused the move"},
		{"moves restricted", 403, ``, output.CodeForbidden, "permission", ""},
		{"destination elsewhere", 404, `{"error":"Not found"}`, output.CodeNotFound, "basecamp files move 123 --to-folder 456", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			transport := &mockFilesMoveTransport{moveStatus: tc.status, moveBody: tc.body}
			_, err := runFilesMove(t, transport, "123", "--to", "456")

			var e *output.Error
			require.True(t, errors.As(err, &e), "expected *output.Error, got %T: %v", err, err)
			assert.Equal(t, tc.code, e.Code)
			assert.Equal(t, tc.status, e.HTTPStatus)
			assert.Contains(t, e.Message+"\n"+e.Hint, tc.contains)
			if tc.message != "" {
				assert.Equal(t, tc.message, e.Message)
			}
		})
	}
}

func TestUploadChoosesWhoIsNotified(t *testing.T) {
	for name, tt := range map[string]struct {
		args          []string
		notify        any
		subscriptions any
	}{
		"nobody by default": {nil, nil, nil},
		"nobody":            {[]string{"--no-subscribe"}, nil, []any{}},
		"the usual people":  {[]string{"--notify", "default"}, "default", nil},
		"everyone":          {[]string{"--notify", "everyone"}, "everyone", nil},
		"some people":       {[]string{"--subscribe", "111,222"}, nil, []any{float64(111), float64(222)}},
	} {
		t.Run(name, func(t *testing.T) {
			transport := &mockFilesCreateTransport{}
			app, _ := setupMessagesMockApp(t, transport)
			require.NoError(t, executeMessagesCommand(NewFilesCmd(), app, append([]string{"uploads", "create", writeTempUpload(t)}, tt.args...)...))

			var body map[string]any
			require.NoError(t, json.Unmarshal(transport.uploadBody, &body))
			assert.Equal(t, tt.notify, body["notify"])
			assert.Equal(t, tt.subscriptions, body["subscriptions"])
		})
	}
}

func TestUploadRefusesAnUnclearNotifyBeforeAnyRequest(t *testing.T) {
	for _, args := range [][]string{
		{"--notify", "custom"}, {"--notify", ""}, {"--notify", "everyone", "--subscribe", "me"},
		{"--notify", "everyone", "--no-subscribe"}, {"--subscribe", ""}, {"--subscribe", "me", "--no-subscribe"},
	} {
		transport := &mockFilesCreateTransport{}
		app, _ := setupMessagesMockApp(t, transport)
		err := executeMessagesCommand(NewFilesCmd(), app, append([]string{"uploads", "create", writeTempUpload(t)}, args...)...)
		require.Error(t, err, "%v", args)
		assert.Equal(t, output.CodeUsage, output.AsError(err).Code, "%v", args)
		assert.Empty(t, transport.postPaths, "%v", args)
	}
}
