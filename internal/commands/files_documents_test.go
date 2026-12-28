package commands

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

func TestFilesDocumentsShowReadsTheDocument(t *testing.T) {
	run := runFamilyCommand(t, filesFilingTransport(), NewFilesCmd(), "doc", "show", "456")
	require.NoError(t, run.err)

	assert.Equal(t, "document: Plan", run.envelope.Summary)
	assert.Equal(t, float64(456), run.data(t)["id"])
}

func TestFilesDocumentsUpdateSendsTheEdit(t *testing.T) {
	app, transport := setupDocumentUpdateApp(t, documentPutRoute(http.StatusOK, documentPutOK))

	require.NoError(t, executeRecordingCommand(NewFilesCmd(), app,
		"doc", "update", "999", "--title", "Updated", "--content-version", callerVersion))

	body := sentMessageBody(t, transport, http.MethodPut, documentPath)
	assert.Equal(t, map[string]any{"title": "Updated", "content_version": callerVersion}, body)
}

// The group already says the item is a document, so the edit guard answers
// before any request, and an upload's ID is never probed for.
func TestFilesDocumentsUpdateIsHeldToDocuments(t *testing.T) {
	app, transport := setupDocumentUpdateApp(t)

	err := executeRecordingCommand(NewFilesCmd(), app, "doc", "update", "999", "--title", "Updated")

	requireUsageError(t, err, "Changing a document's text needs --content-version or --overwrite")

	for _, override := range []string{"--type=vault", "--type="} {
		err = executeRecordingCommand(NewFilesCmd(), app, "doc", "update", "999", "--title", "Updated", override)
		require.ErrorContains(t, err, "unknown flag: --type")
	}
	assert.Empty(t, transport.recorded())
}

// These groups list when run bare, and used to list for any words at all:
// "files doc get 789" printed every document and exited 0.
func TestFilesListingGroupsRefuseUnknownSubcommands(t *testing.T) {
	const url = "https://3.basecamp.com/0099999/buckets/123/documents/789"
	for _, tc := range []struct {
		args []string
		word string
		hint string
	}{
		{[]string{"doc", "get", "789"}, "get", "Did you mean: files documents show 789"},
		{[]string{"doc", "edit", "789"}, "edit", "Did you mean: files documents update 789"},
		{[]string{"doc", "edit", "789", "--content", "x"}, "edit", "Did you mean: files documents update 789 (with the flags you gave)"},
		{[]string{"doc", "789"}, "789", "Did you mean: files documents show 789"},
		{[]string{"doc", url}, url, "Did you mean: files documents show " + url},
		{[]string{"doc", "trash", "789"}, "trash", "Did you mean: files trash 789"},
		{[]string{"doc", "zzz"}, "zzz", "Run: files documents --help"},
		{[]string{"uploads", "get", "789"}, "get", "Did you mean: files show 789"},
		{[]string{"uploads", "update", "789", "--title", "x"}, "update", "Did you mean: files update 789 (with the flags you gave)"},
		{[]string{"folder", "show", "789"}, "show", "Did you mean: files show 789"},
	} {
		t.Run(tc.args[0]+" "+tc.args[1], func(t *testing.T) {
			transport := filesFilingTransport()
			run := runFamilyCommand(t, transport, NewFilesCmd(), tc.args...)

			e := run.failure(t)
			assert.Equal(t, output.CodeUsage, e.Code)
			assert.Contains(t, e.Message, `unknown command "`+tc.word+`"`)
			assert.Equal(t, tc.hint, e.Hint)
		})
	}
}

func TestFilesListingGroupsStillReportTheirOwnUnknownFlags(t *testing.T) {
	for _, args := range [][]string{{"doc", "--bogus"}, {"doc", "show", "456", "--bogus"}} {
		run := runFamilyCommand(t, filesFilingTransport(), NewFilesCmd(), args...)
		require.ErrorContains(t, run.err, "unknown flag: --bogus")
	}
}

func TestDocumentContentRefusesAFileReference(t *testing.T) {
	path := filepath.Join(t.TempDir(), "body.md")
	require.NoError(t, os.WriteFile(path, []byte("Body"), 0o600))

	for name, tc := range map[string]struct {
		args []string
		hint string
	}{
		"files update": {[]string{"update", "999", "--content", "@" + path, "--overwrite"}, "--content - < " + path},
		"doc update":   {[]string{"doc", "update", "999", "--content", "@" + path, "--overwrite"}, "--content - < " + path},
		"doc create":   {[]string{"doc", "create", "Title", "@" + path}, "- < " + path},
	} {
		t.Run(name, func(t *testing.T) {
			app, transport := setupDocumentUpdateApp(t)

			err := executeRecordingCommand(NewFilesCmd(), app, tc.args...)

			requireUsageError(t, err, "would be saved as text")
			assert.Contains(t, output.AsError(err).Hint, tc.hint)
			assert.Empty(t, transport.recorded())
		})
	}
}

func TestDocumentContentKeepsTextThatOnlyLooksLikeAFileReference(t *testing.T) {
	app, transport := setupDocumentUpdateApp(t, documentPutRoute(http.StatusOK, documentPutOK))

	require.NoError(t, executeRecordingCommand(NewFilesCmd(), app,
		"doc", "update", "999", "--content", "@everyone", "--overwrite"))

	assert.Contains(t, sentMessageBody(t, transport, http.MethodPut, documentPath)["content"], "@everyone")
}

func TestShowingADocumentSuggestsTheEditThatBuildsOnThatRead(t *testing.T) {
	transport := &familyTransport{gets: map[string]string{
		"/documents/456": `{"id":456,"type":"Document","title":"Plan","content_version":"1069","bucket":{"id":123,"name":"Source"}}`,
	}}
	run := runFamilyCommand(t, transport, NewFilesCmd(), "show", "456")
	require.NoError(t, run.err)

	crumbs, err := json.Marshal(run.envelope.Breadcrumbs)
	require.NoError(t, err)
	var cmds []struct{ Cmd string }
	require.NoError(t, json.Unmarshal(crumbs, &cmds))
	assert.Contains(t, cmds, struct{ Cmd string }{"basecamp files update 456 --in 123 --content <content> --content-version 1069"})
}
