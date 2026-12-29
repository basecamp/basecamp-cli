package commands

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

const backlinksReply = `[
  {"id":11,"type":"Todo","title":"Finalize launch","status":"active","bucket":{"id":5,"name":"Launch","type":"Project"},
   "creator":{"id":1,"name":"Matt"},"referenced_at":"2026-07-19T14:22:11.000Z",
   "excerpt":"check the Research findings and update","excerpt_highlight":"Research findings"},
  {"id":12,"type":"Chat::Lines::RichText","title":"A line","status":"active","bucket":{"id":6,"name":"Ping","type":"Circle"},
   "referenced_at":"2026-07-18T14:22:11.000Z","excerpt":null,"excerpt_highlight":null,"ping_title":"Annie B."}
]`

// backlinksTransport answers every request with one reply and records it.
func backlinksTransport(requests *[]string, status int, body string) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		*requests = append(*requests, req.Method+" "+req.URL.RequestURI())
		return jsonResponse(status, body, http.Header{"Content-Type": {"application/json"}}), nil
	})
}

type backlinksEnvelope struct {
	Data []struct {
		ID           int64   `json:"id"`
		ReferencedAt string  `json:"referenced_at"`
		Excerpt      *string `json:"excerpt"`
		Highlight    *string `json:"excerpt_highlight"`
		PingTitle    *string `json:"ping_title"`
	} `json:"data"`
	Summary     string `json:"summary"`
	Notice      string `json:"notice"`
	Breadcrumbs []struct {
		Cmd string `json:"cmd"`
	} `json:"breadcrumbs"`
}

func TestRecordingsBacklinksListsWhatLinksHere(t *testing.T) {
	var requests []string
	app, out := setupProjectsMockApp(t, backlinksTransport(&requests, http.StatusOK, backlinksReply))

	require.NoError(t, executeCommand(NewRecordingsCmd(), app, "backlinks", "789"))
	assert.Equal(t, []string{"GET /99999/recordings/789/backlinks.json"}, requests)

	var envelope backlinksEnvelope
	require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
	require.Len(t, envelope.Data, 2)
	assert.Equal(t, int64(11), envelope.Data[0].ID)
	assert.Equal(t, "2026-07-19T14:22:11Z", envelope.Data[0].ReferencedAt)
	assert.Equal(t, "check the Research findings and update", *envelope.Data[0].Excerpt)
	assert.Equal(t, "Research findings", *envelope.Data[0].Highlight)
	assert.Nil(t, envelope.Data[1].Excerpt)
	assert.Equal(t, "Annie B.", *envelope.Data[1].PingTitle)
	assert.Equal(t, "2 items link to #789", envelope.Summary)
	assert.Empty(t, envelope.Notice)
}

func TestRecordingsBacklinksWithNone(t *testing.T) {
	var requests []string
	app, out := setupProjectsMockApp(t, backlinksTransport(&requests, http.StatusOK, `[]`))

	require.NoError(t, executeCommand(NewRecordingsCmd(), app, "backlinks", "789"))

	var envelope map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
	assert.Equal(t, []any{}, envelope["data"])
	assert.Equal(t, "0 items link to #789", envelope["summary"])
}

func TestRecordingsBacklinksSaysWhenTheListMayBeCut(t *testing.T) {
	items := make([]string, 0, maxBacklinks)
	for i := range maxBacklinks {
		items = append(items, fmt.Sprintf(`{"id":%d,"type":"Todo","title":"t"}`, i+1))
	}
	var requests []string
	app, out := setupProjectsMockApp(t, backlinksTransport(&requests, http.StatusOK, "["+strings.Join(items, ",")+"]"))

	require.NoError(t, executeCommand(NewRecordingsCmd(), app, "backlinks", "789"))

	var envelope backlinksEnvelope
	require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
	assert.Contains(t, envelope.Notice, "newest 20 links only")
}

func TestRecordingsBacklinksReadsPastedURLs(t *testing.T) {
	for name, tc := range map[string]struct{ url, want string }{
		"an item":             {"https://3.basecamp.com/0099999/buckets/456/messages/789", "GET /99999/recordings/789/backlinks.json"},
		"a hill chart update": {"https://3.basecamp.com/0099999/todosets/123/hills/versions/789", "GET /99999/recordings/789/backlinks.json"},
		// bc3 counts a link to a comment for the item it sits on.
		"a comment": {"https://3.basecamp.com/0099999/buckets/456/messages/789#__recording_1011", "GET /99999/recordings/789/backlinks.json"},
	} {
		t.Run(name, func(t *testing.T) {
			var requests []string
			app, _ := setupProjectsMockApp(t, backlinksTransport(&requests, http.StatusOK, `[]`))
			require.NoError(t, executeCommand(NewRecordingsCmd(), app, "backlinks", tc.url))
			assert.Equal(t, []string{tc.want}, requests)
		})
	}
}

func TestRecordingsBacklinksRefusesBeforeAnyRequest(t *testing.T) {
	for name, arg := range map[string]string{
		"another account": "https://3.basecamp.com/7654321/buckets/456/messages/789",
		"another host":    "https://evil.example/0099999/buckets/456/messages/789",
		"a project":       "https://3.basecamp.com/0099999/projects/456",
		"a person":        "https://3.basecamp.com/0099999/people/456",
		"a subtask":       "https://3.basecamp.com/0099999/subtasks/789",
		"a chat line":     "https://3.basecamp.com/0099999/buckets/456/chats/7/lines/789",
		"a folder":        "https://3.basecamp.com/0099999/buckets/456/vaults/789",
		"an occurrence":   "https://3.basecamp.com/0099999/buckets/456/schedule_entries/789/occurrences/20261229",
		"not an ID":       "launch",
		"zero":            "0",
	} {
		t.Run(name, func(t *testing.T) {
			var requests []string
			app, _ := setupProjectsMockApp(t, backlinksTransport(&requests, http.StatusOK, `[]`))

			err := executeCommand(NewRecordingsCmd(), app, "backlinks", arg)

			var outErr *output.Error
			require.ErrorAs(t, err, &outErr)
			assert.Equal(t, output.CodeUsage, outErr.Code)
			assert.Empty(t, requests)
		})
	}
}

func TestRecordingsBacklinksAdoptsTheURLsAccount(t *testing.T) {
	var requests []string
	app, out := setupProjectsMockApp(t, backlinksTransport(&requests, http.StatusOK, `[]`))
	app.Config.AccountID = ""
	app.Config.ActiveProfile = "staging"
	app.Flags.Hints = true

	require.NoError(t, executeCommand(NewRecordingsCmd(), app, "backlinks", "https://3.basecamp.com/7654321/buckets/456/messages/789"))
	assert.Equal(t, []string{"GET /7654321/recordings/789/backlinks.json"}, requests)

	var envelope backlinksEnvelope
	require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
	require.Len(t, envelope.Breadcrumbs, 1)
	assert.Equal(t, "basecamp show <id> --profile staging --account 7654321", envelope.Breadcrumbs[0].Cmd)
}

func TestRecordingsBacklinksReportsNotFound(t *testing.T) {
	var requests []string
	app, _ := setupProjectsMockApp(t, backlinksTransport(&requests, http.StatusNotFound, `{}`))

	var outErr *output.Error
	require.ErrorAs(t, executeCommand(NewRecordingsCmd(), app, "backlinks", "789"), &outErr)
	assert.Equal(t, output.CodeNotFound, outErr.Code)
}

func TestRecordingsBacklinksTableShowsTheExcerptAndPing(t *testing.T) {
	var requests []string
	app, out := setupProjectsMockApp(t, backlinksTransport(&requests, http.StatusOK, backlinksReply))
	app.Output = output.New(output.Options{Format: output.FormatMarkdown, Writer: out})

	require.NoError(t, executeCommand(NewRecordingsCmd(), app, "backlinks", "789"))
	for _, want := range []string{"Research findings", "Launch", "Annie B.", "11", "12"} {
		assert.Contains(t, out.String(), want)
	}
}
