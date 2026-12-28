package commands

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/richtext"
)

const notesPath = "/99999/my/notes.json"

func notesGetRoute(body string) stubRoute {
	return stubRoute{
		method: http.MethodGet,
		path:   notesPath,
		status: http.StatusOK,
		body:   body,
	}
}

func notesUpdateRoute() stubRoute {
	return stubRoute{
		method: http.MethodPut,
		path:   notesPath,
		status: http.StatusOK,
		body: `{
			"id": 42, "type": "Notebook::Note",
			"created_at": "2026-07-01T10:00:00.000Z",
			"updated_at": "2026-07-31T10:00:00.000Z",
			"content": "<div>hello</div>",
			"content_attachments": [],
			"url": "https://3.basecampapi.com/99999/my/notes.json",
			"app_url": "https://3.basecamp.com/0099999/my/notes"
		}`,
	}
}

// Every account starts here: the note record does not exist until the first
// write, so id and the timestamps are null and content is "". That is an empty
// note, not a missing one, and must render rather than fail.
func TestNotesShowRendersThePreFirstWriteState(t *testing.T) {
	app, _, out := setupPersonalFeedApp(t, notesGetRoute(`{
		"id": null, "type": "Notebook::Note",
		"created_at": null, "updated_at": null,
		"content": "", "content_attachments": [],
		"url": "", "app_url": ""
	}`))

	err := executeRecordingCommand(NewNotesCmd(), app, "show")

	require.NoError(t, err, "an unwritten note is an empty note, not an error")
	var envelope struct {
		OK      bool   `json:"ok"`
		Summary string `json:"summary"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
	assert.True(t, envelope.OK)
	assert.Contains(t, envelope.Summary, "empty")
	assert.Contains(t, envelope.Summary, "nothing written yet")
}

func TestNotesShowRendersAWrittenNote(t *testing.T) {
	app, _, out := setupPersonalFeedApp(t, notesGetRoute(`{
		"id": 42, "type": "Notebook::Note",
		"created_at": "2026-07-01T10:00:00.000Z",
		"updated_at": "2026-07-31T14:30:00.000Z",
		"content": "<div>hello</div>", "content_attachments": [],
		"url": "", "app_url": ""
	}`))

	require.NoError(t, executeRecordingCommand(NewNotesCmd(), app, "show"))

	var envelope struct {
		Summary string `json:"summary"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
	assert.Contains(t, envelope.Summary, "last updated 2026-07-31")
}

// The note is a rich text field, so the body must go over the wire as HTML.
// Sending the raw Markdown would store escaped or malformed markup.
func TestNotesSetSendsMarkdownAsHTML(t *testing.T) {
	app, transport, _ := setupPersonalFeedApp(t, notesUpdateRoute())

	require.NoError(t, executeRecordingCommand(NewNotesCmd(), app, "set", "**bold** and a [link](https://example.com)"))

	call := transport.last(t)
	assert.Equal(t, http.MethodPut, call.Method)
	assert.Equal(t, notesPath, call.Path)

	var body struct {
		Note struct {
			Content string `json:"content"`
		} `json:"note"`
	}
	require.NoError(t, json.Unmarshal([]byte(call.Body), &body))
	assert.Equal(t, richtext.MarkdownToHTML("**bold** and a [link](https://example.com)"), body.Note.Content)
	assert.Contains(t, body.Note.Content, "<strong>bold</strong>")
	assert.NotContains(t, body.Note.Content, "**bold**", "raw Markdown must not reach the wire")
}

func TestNotesSetReadsFromAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "note.md")
	require.NoError(t, os.WriteFile(path, []byte("# Heading\n\nBody text."), 0o600))

	app, transport, _ := setupPersonalFeedApp(t, notesUpdateRoute())

	require.NoError(t, executeRecordingCommand(NewNotesCmd(), app, "set", "--file", path))

	var body struct {
		Note struct {
			Content string `json:"content"`
		} `json:"note"`
	}
	require.NoError(t, json.Unmarshal([]byte(transport.last(t).Body), &body))
	assert.Contains(t, body.Note.Content, "Heading")
	assert.NotContains(t, body.Note.Content, "# Heading", "raw Markdown must not reach the wire")
}

// --file and --file - are the same read, so they agree on the boundary: a file
// of exactly maxStdinContent is content, one byte past it is a usage error.
func TestNotesSetBoundsFileAtTheStdinCap(t *testing.T) {
	dir := t.TempDir()
	atCap := filepath.Join(dir, "at-cap.md")
	require.NoError(t, os.WriteFile(atCap, []byte(strings.Repeat("a", maxStdinContent)), 0o600))
	overCap := filepath.Join(dir, "over-cap.md")
	require.NoError(t, os.WriteFile(overCap, []byte(strings.Repeat("a", maxStdinContent+1)), 0o600))

	app, transport, _ := setupPersonalFeedApp(t, notesUpdateRoute())
	require.NoError(t, executeRecordingCommand(NewNotesCmd(), app, "set", "--file", atCap))
	assert.NotEmpty(t, transport.recorded())

	app, transport, _ = setupPersonalFeedApp(t, notesUpdateRoute())
	err := executeRecordingCommand(NewNotesCmd(), app, "set", "--file", overCap)
	outErr := requireBookmarksUsageError(t, err)
	assert.Contains(t, outErr.Message, "exceeds 1048576 bytes")
	assert.Empty(t, transport.recorded(), "a rejected write must not reach the server")
}

func TestNotesSetReadsDashFromStdin(t *testing.T) {
	app, transport, _ := setupPersonalFeedApp(t, notesUpdateRoute())

	cmd := NewNotesCmd()
	cmd.SetIn(strings.NewReader("piped note body"))

	require.NoError(t, executeRecordingCommand(cmd, app, "set", "-"))

	var body struct {
		Note struct {
			Content string `json:"content"`
		} `json:"note"`
	}
	require.NoError(t, json.Unmarshal([]byte(transport.last(t).Body), &body))
	assert.Contains(t, body.Note.Content, "piped note body")
}

func TestNotesSetReadsDashFileFromStdin(t *testing.T) {
	app, transport, _ := setupPersonalFeedApp(t, notesUpdateRoute())

	cmd := NewNotesCmd()
	cmd.SetIn(strings.NewReader("piped note body"))

	require.NoError(t, executeRecordingCommand(cmd, app, "set", "--file", "-"))

	var body struct {
		Note struct {
			Content string `json:"content"`
		} `json:"note"`
	}
	require.NoError(t, json.Unmarshal([]byte(transport.last(t).Body), &body))
	assert.Contains(t, body.Note.Content, "piped note body")
}

// A pipe without "-" is not consumed. With no other source named, the error
// teaches the explicit placeholder instead of silently reading the pipe.
func TestNotesSetBarePipeErrorsWithDashHint(t *testing.T) {
	app, transport, _ := setupPersonalFeedApp(t, notesUpdateRoute())

	cmd := NewNotesCmd()
	cmd.SetIn(strings.NewReader("piped note body"))

	err := executeRecordingCommand(cmd, app, "set")

	outErr := requireBookmarksUsageError(t, err)
	assert.Contains(t, outErr.Hint, "notes set -")
	assert.Empty(t, transport.recorded(), "a rejected write must not reach the server")
}

// set replaces the whole note, so the failure modes that would silently erase
// it are rejected before the request rather than written through.
func TestNotesSetRejectsAmbiguousOrEmptyInput(t *testing.T) {
	emptyFile := filepath.Join(t.TempDir(), "empty.md")
	require.NoError(t, os.WriteFile(emptyFile, []byte("   \n"), 0o600))

	populated := filepath.Join(t.TempDir(), "note.md")
	require.NoError(t, os.WriteFile(populated, []byte("content"), 0o600))

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"argument and --file together", []string{"set", "inline", "--file", populated}},
		{"an empty file", []string{"set", "--file", emptyFile}},
		{"a missing file", []string{"set", "--file", filepath.Join(t.TempDir(), "nope.md")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, transport, _ := setupPersonalFeedApp(t, notesUpdateRoute())

			err := executeRecordingCommand(NewNotesCmd(), app, tc.args...)

			requireBookmarksUsageError(t, err)
			assert.Empty(t, transport.recorded(), "a rejected write must not reach the server")
		})
	}
}

// A pipe is only ever a source through an explicit "-". When another source is
// named, the unclaimed pipe is ignored — the CLI-wide rule since bare-pipe
// reads were removed — rather than triggering the old ambiguity error.
func TestNotesSetIgnoresUnclaimedPipeWhenSourceIsNamed(t *testing.T) {
	populated := filepath.Join(t.TempDir(), "note.md")
	require.NoError(t, os.WriteFile(populated, []byte("from the file"), 0o600))

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"pipe and --file together", []string{"set", "--file", populated}, "from the file"},
		{"pipe and an argument together", []string{"set", "inline"}, "inline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, transport, _ := setupPersonalFeedApp(t, notesUpdateRoute())

			cmd := NewNotesCmd()
			cmd.SetIn(strings.NewReader("piped note body"))

			require.NoError(t, executeRecordingCommand(cmd, app, tc.args...))

			var body struct {
				Note struct {
					Content string `json:"content"`
				} `json:"note"`
			}
			require.NoError(t, json.Unmarshal([]byte(transport.last(t).Body), &body))
			assert.Contains(t, body.Note.Content, tc.want)
			assert.NotContains(t, body.Note.Content, "piped note body")
		})
	}
}

// Naming both explicit sources is still an ambiguity error.
func TestNotesSetRejectsArgumentAndFileTogether(t *testing.T) {
	populated := filepath.Join(t.TempDir(), "note.md")
	require.NoError(t, os.WriteFile(populated, []byte("from the file"), 0o600))

	app, transport, _ := setupPersonalFeedApp(t, notesUpdateRoute())

	err := executeRecordingCommand(NewNotesCmd(), app, "set", "inline", "--file", populated)

	requireBookmarksUsageError(t, err)
	assert.Empty(t, transport.recorded(), "a rejected write must not reach the server")
}

// An empty pipe carries no body to lose, so it must not turn an otherwise valid
// --file call into an ambiguity error.
func TestNotesSetIgnoresAnEmptyPipeAlongsideAFile(t *testing.T) {
	populated := filepath.Join(t.TempDir(), "note.md")
	require.NoError(t, os.WriteFile(populated, []byte("from the file"), 0o600))

	app, transport, _ := setupPersonalFeedApp(t, notesUpdateRoute())

	cmd := NewNotesCmd()
	cmd.SetIn(strings.NewReader("   \n"))

	require.NoError(t, executeRecordingCommand(cmd, app, "set", "--file", populated))

	var body struct {
		Note struct {
			Content string `json:"content"`
		} `json:"note"`
	}
	require.NoError(t, json.Unmarshal([]byte(transport.last(t).Body), &body))
	assert.Contains(t, body.Note.Content, "from the file")
}
