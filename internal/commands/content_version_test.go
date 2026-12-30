package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/feedback"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// --content-version on messages update and files update (bc3#15108). The
// version sent is only ever the caller's: every read stub below carries a
// different content_version, so a command that sent a version of its own
// reading would fail these.

const (
	documentPath = "/99999/documents/999.json"
	vaultPath    = "/99999/vaults/999.json"
	uploadPath   = "/99999/uploads/999.json"

	callerVersion  = "1069479400"
	fetchedVersion = "1069479999"
	currentVersion = "1069479412"

	contentVersionConflictBody = `{"error":"This changed after you read it, so your changes weren't saved.","content_version":"1069479412"}`
)

func documentGetRoute() stubRoute {
	return stubRoute{method: http.MethodGet, path: documentPath, status: http.StatusOK,
		body: `{"id":999,"title":"Existing title","content":"<div>Existing body</div>","content_version":"` + fetchedVersion + `","status":"active","bucket":{"id":123,"name":"Test Project","type":"Project"}}`}
}

func documentPutRoute(status int, body string) stubRoute {
	return stubRoute{method: http.MethodPut, path: documentPath, status: status, body: body}
}

const documentPutOK = `{"id":999,"title":"Updated","content":"<div>Existing body</div>","status":"active"}`

func setupDocumentUpdateApp(t *testing.T, routes ...stubRoute) (*appctx.App, *recordingTransport) {
	t.Helper()
	app, transport := setupRecordingTestApp(t, append([]stubRoute{projectsRoute()}, routes...)...)
	app.Config.ProjectID = "123"
	return app, transport
}

// requireNoWrite asserts nothing but reads reached the wire.
func requireNoWrite(t *testing.T, transport *recordingTransport) {
	t.Helper()
	for _, call := range transport.recorded() {
		assert.Equal(t, http.MethodGet, call.Method, "no write expected, saw %s %s", call.Method, call.Path)
	}
}

// requireContentVersionConflict asserts the mapped 409: the record and what
// to do next, the version Basecamp holds, and a verdict, not a retry.
func requireContentVersionConflict(t *testing.T, err error, noun, readCmd string) {
	t.Helper()
	require.Error(t, err)
	var e *output.Error
	require.True(t, errors.As(err, &e), "expected *output.Error, got %T: %v", err, err)
	assert.Equal(t, basecamp.CodeAPI, e.Code)
	assert.Equal(t, http.StatusConflict, e.HTTPStatus)
	assert.False(t, e.Retryable)
	assert.Contains(t, e.Message, "The "+noun+" was edited since the read whose content_version was sent, so nothing was saved")
	assert.Contains(t, e.Message, currentVersion)
	assert.Contains(t, e.Hint, "Read it again ("+readCmd+")")
	assert.Contains(t, e.Hint, "pass that read's content_version")
	assert.Equal(t, "req-409", output.RequestID(err), "the request id survives the mapping")
}

func TestMessagesUpdateSendsContentVersion(t *testing.T) {
	app, transport := setupMessageUpdateCategoryApp(t, defaultMessageCategories)

	require.NoError(t, executeRecordingCommand(NewMessagesCmd(), app, "update", "789", "--body", "new", "--content-version", callerVersion))

	body := sentMessageBody(t, transport, http.MethodPut, messageUpdatePath)
	assert.Equal(t, callerVersion, body["content_version"])
}

func TestMessagesUpdateWithoutContentVersionOmitsIt(t *testing.T) {
	app, transport := setupMessageUpdateCategoryApp(t, defaultMessageCategories)

	require.NoError(t, executeRecordingCommand(NewMessagesCmd(), app, "update", "789", "--body", "new", "--overwrite"))

	body := sentMessageBody(t, transport, http.MethodPut, messageUpdatePath)
	assert.NotContains(t, body, "content_version")
}

func TestMessagesUpdateRejectsEmptyContentVersion(t *testing.T) {
	for _, value := range []string{"", "  "} {
		t.Run(value, func(t *testing.T) {
			app, transport := setupMessageUpdateCategoryApp(t, defaultMessageCategories)

			err := executeRecordingCommand(NewMessagesCmd(), app, "update", "789", "--body", "new", "--content-version", value)

			requireUsageError(t, err, "--content-version cannot be empty")
			assert.Empty(t, transport.recorded())
		})
	}
}

func TestMessagesUpdateContentVersionConflict(t *testing.T) {
	app, transport := setupRecordingTestApp(t, stubRoute{
		method: http.MethodPut, path: messageUpdatePath, status: http.StatusConflict, body: contentVersionConflictBody,
		header: http.Header{"X-Request-Id": []string{"req-409"}},
	})

	err := executeRecordingCommand(NewMessagesCmd(), app, "update", "789", "--body", "new", "--content-version", callerVersion)

	requireContentVersionConflict(t, err, "message", "basecamp messages show 789 --json")
	assert.Len(t, transport.recorded(), 1, "the conflict is reported, never resent")
}

// The Update path: one field set, one PUT of it.
func TestFilesUpdateDocumentSendsContentVersion(t *testing.T) {
	for name, typeArgs := range map[string][]string{"typed": {"--type", "document"}, "probed": nil} {
		t.Run(name, func(t *testing.T) {
			app, transport := setupDocumentUpdateApp(t, documentGetRoute(), documentPutRoute(http.StatusOK, documentPutOK))

			args := append([]string{"update", "999", "--title", "Updated", "--content-version", callerVersion}, typeArgs...)
			require.NoError(t, executeRecordingCommand(NewFilesCmd(), app, args...))

			body := sentMessageBody(t, transport, http.MethodPut, documentPath)
			assert.Equal(t, map[string]any{"title": "Updated", "content_version": callerVersion}, body)
		})
	}
}

// The Replace path (an explicit clear) reads the document to carry the
// surviving field over. That read supplies the field, never the version.
func TestFilesUpdateDocumentClearSendsCallersContentVersion(t *testing.T) {
	for name, typeArgs := range map[string][]string{"typed": {"--type", "document"}, "probed": nil} {
		t.Run(name, func(t *testing.T) {
			app, transport := setupDocumentUpdateApp(t, documentGetRoute(), documentPutRoute(http.StatusOK, documentPutOK))

			args := append([]string{"update", "999", "--title", "", "--content-version", callerVersion}, typeArgs...)
			require.NoError(t, executeRecordingCommand(NewFilesCmd(), app, args...))

			body := sentMessageBody(t, transport, http.MethodPut, documentPath)
			assert.Equal(t, map[string]any{"title": "", "content": "<div>Existing body</div>", "content_version": callerVersion}, body)
		})
	}
}

// Without the flag neither path sends a version, though every read it makes
// carries one.
func TestFilesUpdateDocumentWithoutContentVersionOmitsIt(t *testing.T) {
	for name, args := range map[string][]string{
		"update typed":  {"update", "999", "--type", "document", "--title", "Updated", "--overwrite"},
		"update probed": {"update", "999", "--title", "Updated", "--overwrite"},
		"clear typed":   {"update", "999", "--type", "document", "--title", "", "--overwrite"},
		"clear probed":  {"update", "999", "--title", "", "--overwrite"},
	} {
		t.Run(name, func(t *testing.T) {
			app, transport := setupDocumentUpdateApp(t, documentGetRoute(), documentPutRoute(http.StatusOK, documentPutOK))

			require.NoError(t, executeRecordingCommand(NewFilesCmd(), app, args...))

			body := sentMessageBody(t, transport, http.MethodPut, documentPath)
			assert.NotContains(t, body, "content_version")
		})
	}
}

func TestFilesUpdateDocumentContentVersionConflict(t *testing.T) {
	for name, args := range map[string][]string{
		"update": {"update", "999", "--type", "document", "--title", "Updated", "--content-version", callerVersion},
		"clear":  {"update", "999", "--title", "", "--content-version", callerVersion},
	} {
		t.Run(name, func(t *testing.T) {
			put := documentPutRoute(http.StatusConflict, contentVersionConflictBody)
			put.header = http.Header{"X-Request-Id": []string{"req-409"}}
			app, transport := setupDocumentUpdateApp(t, documentGetRoute(), put)

			err := executeRecordingCommand(NewFilesCmd(), app, args...)

			requireContentVersionConflict(t, err, "document", "basecamp files show 999 --in 123 --json")
			assert.Len(t, messagesRequestsTo(transport, documentPath), map[string]int{"update": 1, "clear": 2}[name],
				"one PUT, after the probe's GET when there is one: the conflict is never resent")
		})
	}
}

func TestFilesUpdateRejectsEmptyContentVersion(t *testing.T) {
	app, transport := setupDocumentUpdateApp(t, documentGetRoute(), documentPutRoute(http.StatusOK, documentPutOK))

	err := executeRecordingCommand(NewFilesCmd(), app, "update", "999", "--title", "Updated", "--content-version", "")

	requireUsageError(t, err, "--content-version cannot be empty")
	assert.Empty(t, transport.recorded())
}

// A typed upload or folder is refused before any request.
func TestFilesUpdateTypedNonDocumentRefusesContentVersion(t *testing.T) {
	for _, itemType := range []string{"vault", "folder", "upload", "file"} {
		t.Run(itemType, func(t *testing.T) {
			app, transport := setupDocumentUpdateApp(t)

			err := executeRecordingCommand(NewFilesCmd(), app, "update", "999", "--type", itemType, "--title", "Renamed", "--content-version", callerVersion)

			requireUsageError(t, err, "--content-version and --overwrite apply only to documents")
			assert.Empty(t, transport.recorded())
		})
	}
}

// An untyped one is refused once the probes find it, before anything is
// written.
func TestFilesUpdateProbedNonDocumentRefusesContentVersion(t *testing.T) {
	for name, routes := range map[string][]stubRoute{
		"vault": {
			{method: http.MethodGet, path: vaultPath, status: http.StatusOK, body: `{"id":999,"title":"Folder"}`},
			{method: http.MethodPut, path: vaultPath, status: http.StatusOK, body: `{"id":999,"title":"Renamed"}`},
		},
		"upload": {
			{method: http.MethodGet, path: uploadPath, status: http.StatusOK, body: `{"id":999,"filename":"report.pdf"}`},
			{method: http.MethodPut, path: uploadPath, status: http.StatusOK, body: `{"id":999,"filename":"report.pdf"}`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			app, transport := setupDocumentUpdateApp(t, routes...)

			err := executeRecordingCommand(NewFilesCmd(), app, "update", "999", "--title", "Renamed", "--content-version", callerVersion)

			requireUsageError(t, err, "--content-version and --overwrite apply only to documents")
			requireNoWrite(t, transport)
		})
	}
}

// docs and vaults are files under other names, so update behaves the same
// under each.
func TestFilesUpdateContentVersionUnderAliases(t *testing.T) {
	for name, newCmd := range map[string]func() *cobra.Command{"docs": NewDocsCmd, "vaults": NewVaultsCmd} {
		t.Run(name, func(t *testing.T) {
			app, transport := setupDocumentUpdateApp(t, documentGetRoute(), documentPutRoute(http.StatusOK, documentPutOK))

			require.NoError(t, executeRecordingCommand(newCmd(), app, "update", "999", "--title", "Updated", "--content-version", callerVersion))
			body := sentMessageBody(t, transport, http.MethodPut, documentPath)
			assert.Equal(t, callerVersion, body["content_version"])

			err := executeRecordingCommand(newCmd(), app, "update", "999", "--type", "upload", "--title", "Renamed", "--content-version", callerVersion)
			requireUsageError(t, err, "--content-version and --overwrite apply only to documents")
		})
	}
}

// A conflict reaching the generic converter still says what happened and what
// to do, rather than a bare 409.
func TestConvertSDKErrorMapsContentVersionConflict(t *testing.T) {
	conflict := &basecamp.ContentVersionConflictError{
		Err:            &basecamp.Error{Code: basecamp.CodeAPI, Message: "This changed", HTTPStatus: http.StatusConflict},
		ContentVersion: currentVersion,
	}

	err := convertSDKError(conflict)

	var e *output.Error
	require.True(t, errors.As(err, &e), "expected *output.Error, got %T: %v", err, err)
	assert.Equal(t, basecamp.CodeAPI, e.Code)
	assert.Equal(t, http.StatusConflict, e.HTTPStatus)
	assert.False(t, e.Retryable)
	assert.Contains(t, e.Message, "It was edited since the read whose content_version was sent, so nothing was saved")
	assert.Contains(t, e.Message, currentVersion)
	assert.Contains(t, e.Hint, "Read it again, reapply your change")

	// The conflict is Basecamp doing its job, so it never carries the
	// feedback hint that other API errors do.
	assert.False(t, feedback.WantsHint(err))
	assert.False(t, feedback.WantsHint(convertUpdateError(conflict, "message", "basecamp messages show 1 --json")))
	assert.True(t, feedback.WantsHint(convertSDKError(basecamp.ErrAPI(http.StatusConflict, "some other conflict"))))
}

// Reads carry content_version through to --json, so a caller has the version
// to send back.
func TestShowCarriesContentVersion(t *testing.T) {
	for name, tc := range map[string]struct {
		newCmd func() *cobra.Command
		route  stubRoute
		id     string
	}{
		"messages show": {NewMessagesCmd, stubRoute{method: http.MethodGet, path: messageUpdatePath, status: http.StatusOK,
			body: `{"id":789,"subject":"Hello","content":"<div>Hi</div>","content_version":"` + fetchedVersion + `"}`}, "789"},
		"files show": {NewFilesCmd, documentGetRoute(), "999"},
		"comments show": {NewCommentsCmd, stubRoute{method: http.MethodGet, path: commentUpdatePath, status: http.StatusOK,
			body: `{"id":789,"content":"<div>Hi</div>","content_version":"` + fetchedVersion + `"}`}, "789"},
	} {
		t.Run(name, func(t *testing.T) {
			app, _ := setupDocumentUpdateApp(t, tc.route)
			var buf bytes.Buffer
			app.Output = output.New(output.Options{Format: output.FormatJSON, Writer: &buf})

			require.NoError(t, executeRecordingCommand(tc.newCmd(), app, "show", tc.id))

			var envelope struct {
				Data map[string]any `json:"data"`
			}
			require.NoError(t, json.Unmarshal(buf.Bytes(), &envelope))
			assert.Equal(t, fetchedVersion, envelope.Data["content_version"])
		})
	}
}

// A text change must say which read it is built on (--content-version) or that
// it means to replace what is there (--overwrite). Without either it would
// silently replace an edit someone saved after the read, so it is refused
// before anything is read from stdin or sent.
func TestMessagesUpdateTextNeedsContentVersionOrOverwrite(t *testing.T) {
	for name, args := range map[string][]string{
		"title":               {"update", "789", "--title", "New"},
		"body":                {"update", "789", "--body", "new"},
		"body from stdin":     {"update", "789", "--body", "-"},
		"title with category": {"update", "789", "--title", "New", "--category", "Announcement"},
	} {
		t.Run(name, func(t *testing.T) {
			app, transport := setupMessageUpdateCategoryApp(t, defaultMessageCategories)

			err := executeRecordingCommand(NewMessagesCmd(), app, args...)

			requireUsageError(t, err, "Changing a message's text needs --content-version or --overwrite")
			requireUsageError(t, err, "the read your new text is built from (basecamp messages show 789 --json)")
			requireUsageError(t, err, "use that read's version, not a new one")
			assert.Empty(t, transport.recorded())
		})
	}
}

// A category change touches no text, so it needs neither flag.
func TestMessagesUpdateCategoryAloneNeedsNoGuard(t *testing.T) {
	app, transport := setupMessageUpdateCategoryApp(t, defaultMessageCategories)

	require.NoError(t, executeRecordingCommand(NewMessagesCmd(), app, "update", "789", "--category", "Announcement"))

	body := sentMessageBody(t, transport, http.MethodPut, messageUpdatePath)
	assert.NotContains(t, body, "content_version")
}

func TestUpdateRefusesContentVersionWithOverwrite(t *testing.T) {
	for name, tc := range map[string]struct {
		newCmd func() *cobra.Command
		args   []string
	}{
		"message":  {NewMessagesCmd, []string{"update", "789", "--body", "new", "--content-version", callerVersion, "--overwrite"}},
		"document": {NewFilesCmd, []string{"update", "999", "--title", "Updated", "--content-version", callerVersion, "--overwrite"}},
	} {
		t.Run(name, func(t *testing.T) {
			app, transport := setupMessageUpdateCategoryApp(t, defaultMessageCategories)

			err := executeRecordingCommand(tc.newCmd(), app, tc.args...)

			requireUsageError(t, err, "--content-version and --overwrite cannot be used together")
			assert.Empty(t, transport.recorded())
		})
	}
}

// A typed document is held to the guard before any request; a probed one
// once the probe finds it, before anything is written.
func TestFilesUpdateDocumentTextNeedsContentVersionOrOverwrite(t *testing.T) {
	for name, args := range map[string][]string{
		"title typed":         {"update", "999", "--type", "document", "--title", "Updated"},
		"content typed":       {"update", "999", "--type", "doc", "--content", "new"},
		"clear typed":         {"update", "999", "--type", "document", "--title", ""},
		"content stdin typed": {"update", "999", "--type", "document", "--content", "-"},
		"title probed":        {"update", "999", "--title", "Updated"},
		"clear probed":        {"update", "999", "--content", ""},
	} {
		t.Run(name, func(t *testing.T) {
			app, transport := setupDocumentUpdateApp(t, documentGetRoute(), documentPutRoute(http.StatusOK, documentPutOK))

			err := executeRecordingCommand(NewFilesCmd(), app, args...)

			requireUsageError(t, err, "Changing a document's text needs --content-version or --overwrite")
			requireUsageError(t, err, "(basecamp files show 999 --in 123 --json)")
			requireNoWrite(t, transport)
			if strings.Contains(name, "typed") {
				assert.Empty(t, transport.recorded(), "a typed document is refused before any request")
			}
		})
	}
}

// --overwrite is a document's flag too: an upload or folder refuses it.
func TestFilesUpdateNonDocumentRefusesOverwrite(t *testing.T) {
	for _, itemType := range []string{"vault", "upload"} {
		t.Run(itemType, func(t *testing.T) {
			app, transport := setupDocumentUpdateApp(t)

			err := executeRecordingCommand(NewFilesCmd(), app, "update", "999", "--type", itemType, "--title", "Renamed", "--overwrite")

			requireUsageError(t, err, "--content-version and --overwrite apply only to documents")
			assert.Empty(t, transport.recorded())
		})
	}
}

// The read command a hint suggests runs in a fresh process, so it names the
// profile and an account given this run, as other follow-ups do
// (newFollowUpScope). Without them it could read another account.
func TestContentVersionHintsCarryTheProfileAndAccount(t *testing.T) {
	const scope = " --profile work --account 99999"
	scoped := func(app *appctx.App) {
		app.Config.ActiveProfile = "work"
		app.Config.Sources = map[string]string{"account_id": "flag"}
	}

	t.Run("message conflict", func(t *testing.T) {
		app, _ := setupRecordingTestApp(t, stubRoute{
			method: http.MethodPut, path: messageUpdatePath, status: http.StatusConflict, body: contentVersionConflictBody,
			header: http.Header{"X-Request-Id": []string{"req-409"}},
		})
		scoped(app)
		err := executeRecordingCommand(NewMessagesCmd(), app, "update", "789", "--body", "new", "--content-version", callerVersion)
		requireContentVersionConflict(t, err, "message", "basecamp messages show 789 --json"+scope)
	})
	t.Run("message guard", func(t *testing.T) {
		app, _ := setupMessageUpdateCategoryApp(t, defaultMessageCategories)
		scoped(app)
		err := executeRecordingCommand(NewMessagesCmd(), app, "update", "789", "--body", "new")
		requireUsageError(t, err, "(basecamp messages show 789 --json"+scope+")")
	})
	t.Run("document conflict", func(t *testing.T) {
		put := documentPutRoute(http.StatusConflict, contentVersionConflictBody)
		put.header = http.Header{"X-Request-Id": []string{"req-409"}}
		app, _ := setupDocumentUpdateApp(t, documentGetRoute(), put)
		scoped(app)
		err := executeRecordingCommand(NewFilesCmd(), app, "update", "999", "--type", "document", "--title", "Updated", "--content-version", callerVersion)
		requireContentVersionConflict(t, err, "document", "basecamp files show 999 --in 123 --json"+scope)
	})
	for name, typeArgs := range map[string][]string{"document guard typed": {"--type", "document"}, "document guard probed": nil} {
		t.Run(name, func(t *testing.T) {
			app, _ := setupDocumentUpdateApp(t, documentGetRoute())
			scoped(app)
			err := executeRecordingCommand(NewFilesCmd(), app, append([]string{"update", "999", "--title", "Updated"}, typeArgs...)...)
			requireUsageError(t, err, "(basecamp files show 999 --in 123 --json"+scope+")")
		})
	}
}

// A whitespace-only title or body changes nothing, so it is never sent: a
// category change beside it must not carry it past the guard and blank the
// message unchecked.
func TestMessagesUpdateWhitespaceTextBesideACategoryIsNotSent(t *testing.T) {
	for name, args := range map[string][]string{
		"body, no category": {"update", "789", "--no-category", "--body", "   ", "--format", "html"},
		"title, category":   {"update", "789", "--category", "Announcement", "--title", "  "},
		"both, no category": {"update", "789", "--no-category", "--title", " ", "--body", "\t"},
	} {
		t.Run(name, func(t *testing.T) {
			app, transport := setupMessageUpdateCategoryApp(t, defaultMessageCategories)

			require.NoError(t, executeRecordingCommand(NewMessagesCmd(), app, args...))

			body := sentMessageBody(t, transport, http.MethodPut, messageUpdatePath)
			assert.NotContains(t, body, "content", "a whitespace body is never sent")
			assert.NotContains(t, body, "subject", "a whitespace title is never sent")
			assert.Contains(t, body, "category_id")
		})
	}
}

// --in can be a project's name, which a pasted read command must keep whole
// and inert.
func TestDocumentGuardHintQuotesAProjectName(t *testing.T) {
	app, transport := setupDocumentUpdateApp(t)

	err := executeRecordingCommand(NewFilesCmd(), app, "update", "999", "--type", "document", "--title", "Updated", "--in", "Q4 plans; rm -rf ~")

	requireUsageError(t, err, "(basecamp files show 999 --in 'Q4 plans; rm -rf ~' --json)")
	assert.Empty(t, transport.recorded())
}

const commentUpdatePath = "/99999/comments/789.json"

func setupCommentUpdateApp(t *testing.T, status int, body string) (*appctx.App, *recordingTransport) {
	t.Helper()
	return setupRecordingTestApp(t, stubRoute{
		method: http.MethodPut, path: commentUpdatePath, status: status, body: body,
		header: http.Header{"X-Request-Id": []string{"req-409"}},
	})
}

func TestCommentsUpdateSendsTheVersionOnlyWhenGiven(t *testing.T) {
	for name, tc := range map[string]struct {
		flags []string
		want  any
	}{
		"content version": {[]string{"--content-version", callerVersion}, callerVersion},
		"overwrite":       {[]string{"--overwrite"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			app, transport := setupCommentUpdateApp(t, http.StatusOK, `{"id":789,"content":"new"}`)

			require.NoError(t, executeRecordingCommand(NewCommentsCmd(), app, append([]string{"update", "789", "new"}, tc.flags...)...))

			assert.Equal(t, tc.want, sentMessageBody(t, transport, http.MethodPut, commentUpdatePath)["content_version"])
		})
	}
}

func TestCommentsUpdateContentVersionConflict(t *testing.T) {
	app, transport := setupCommentUpdateApp(t, http.StatusConflict, contentVersionConflictBody)

	err := executeRecordingCommand(NewCommentsCmd(), app, "update", "789", "new", "--content-version", callerVersion)

	requireContentVersionConflict(t, err, "comment", "basecamp comments show 789 --json")
	assert.Len(t, transport.recorded(), 1, "the conflict is reported, never resent")
}

func TestCommentsUpdateNeedsOneOfTheGuardFlags(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"neither":       {[]string{"update", "789", "new"}, "Changing a comment's text needs --content-version or --overwrite"},
		"stdin":         {[]string{"update", "789", "-"}, "Changing a comment's text needs --content-version or --overwrite"},
		"both":          {[]string{"update", "789", "new", "--content-version", callerVersion, "--overwrite"}, "cannot be used together"},
		"empty version": {[]string{"update", "789", "new", "--content-version", " "}, "--content-version cannot be empty"},
	} {
		t.Run(name, func(t *testing.T) {
			app, transport := setupCommentUpdateApp(t, http.StatusOK, `{}`)

			requireUsageError(t, executeRecordingCommand(NewCommentsCmd(), app, tc.args...), tc.want)
			assert.Empty(t, transport.recorded())
		})
	}
}

// The edit a read suggests carries that read's version, so following it is safe.
func TestCommentUpdateSuggestionCarriesTheReadsVersion(t *testing.T) {
	assert.Equal(t, "basecamp comments update 789 <text> --content-version "+fetchedVersion,
		commentUpdateCmd(&basecamp.Comment{ID: 789, ContentVersion: fetchedVersion}))
	assert.Equal(t, "basecamp comments update 789 <text> --content-version <content_version>",
		commentUpdateCmd(&basecamp.Comment{ID: 789}))
}
