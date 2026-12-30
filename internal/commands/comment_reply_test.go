package commands

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

const (
	replyOriginal = `{"id":456,"type":"Comment","status":"active",` +
		`"content":"<div>Can we ship on <strong>Friday</strong>?<br>Tom &amp; Ann asked.</div>",` +
		`"parent":{"id":123,"type":"Todo","title":"Ship it"},"bucket":{"id":1,"name":"P","type":"Project"},"creator":{"id":7,"name":"Jane"}}`
	replyCreated = `{"id":999,"type":"Comment","status":"active","content":"ok","original_id":456}`
)

// commentReplyTransport serves one comment, and answers a reply to it.
type commentReplyTransport struct {
	original     string
	getStatus    int
	createStatus int
	requests     []string
	bodies       []map[string]any
}

func (tr *commentReplyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	tr.requests = append(tr.requests, req.Method+" "+req.URL.Path)
	status, body := http.StatusOK, tr.original
	if tr.getStatus != 0 {
		status, body = tr.getStatus, ""
	}
	if req.Method == http.MethodPost {
		var sent map[string]any
		if err := json.NewDecoder(req.Body).Decode(&sent); err != nil {
			return nil, err
		}
		tr.bodies = append(tr.bodies, sent)
		status, body = http.StatusCreated, replyCreated
		if tr.createStatus != 0 {
			status, body = tr.createStatus, ""
		}
	}
	header := make(http.Header)
	header.Set("Content-Type", "application/json")
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func runCommentsReply(t *testing.T, transport *commentReplyTransport, stdin io.Reader, args ...string) (string, error) {
	t.Helper()
	if transport.original == "" {
		transport.original = replyOriginal
	}
	app, buf := setupCommentsWriteTestApp(t, transport)
	cmd := NewCommentsCmd()
	if stdin != nil {
		cmd.SetIn(stdin)
	}
	err := executeCommand(cmd, app, append([]string{"reply"}, args...)...)
	return buf.String(), err
}

func TestCommentsReplyPostsOnTheItemOfTheCommentItAnswers(t *testing.T) {
	for _, ref := range []string{
		"456",
		"https://3.basecamp.com/0099999/buckets/1/todos/123#__recording_456",
	} {
		t.Run(ref, func(t *testing.T) {
			transport := &commentReplyTransport{}
			out, err := runCommentsReply(t, transport, nil, ref, "**Yes**")
			require.NoError(t, err)

			assert.Equal(t, []string{"GET /99999/comments/456.json", "POST /99999/recordings/123/comments.json"}, transport.requests)
			require.Len(t, transport.bodies, 1)
			assert.EqualValues(t, 456, transport.bodies[0]["original_id"])
			assert.Contains(t, transport.bodies[0]["content"], "<strong>Yes</strong>")
			assert.NotContains(t, transport.bodies[0], "excerpt")
			assert.Contains(t, out, "Replied to comment #456")
		})
	}
}

func TestCommentsReplyReadsStdin(t *testing.T) {
	transport := &commentReplyTransport{}
	_, err := runCommentsReply(t, transport, strings.NewReader("From stdin"), "456", "-")
	require.NoError(t, err)
	require.Len(t, transport.bodies, 1)
	assert.Contains(t, transport.bodies[0]["content"], "From stdin")
}

func TestCommentsReplyQuotesWordsOfTheComment(t *testing.T) {
	for _, quote := range []string{"ship on Friday?", "Friday?\nTom & Ann", "  Tom & Ann asked.  "} {
		t.Run(quote, func(t *testing.T) {
			transport := &commentReplyTransport{}
			_, err := runCommentsReply(t, transport, nil, "456", "Yes", "--quote", quote)
			require.NoError(t, err)
			require.Len(t, transport.bodies, 1)
			assert.Equal(t, strings.TrimSpace(quote), transport.bodies[0]["excerpt"])
		})
	}
}

// Basecamp stores any excerpt, and answers a reply to a trashed comment with a
// bare 404, so both are refused here with what to do instead.
func TestCommentsReplyRefusals(t *testing.T) {
	trashed := strings.Replace(replyOriginal, `"active"`, `"trashed"`, 1)
	for name, tc := range map[string]struct {
		transport commentReplyTransport
		args      []string
		code      string
		message   string
		hint      string
		requests  int
	}{
		"words nobody wrote": {args: []string{"456", "Yes", "--quote", "ship on Monday"}, code: output.CodeUsage,
			message: "--quote is not in comment #456", hint: "basecamp comments show 456", requests: 1},
		"blank quote": {args: []string{"456", "Yes", "--quote", " "}, code: output.CodeUsage, message: "--quote is empty"},
		"trashed": {transport: commentReplyTransport{original: trashed}, args: []string{"456", "Yes"}, code: output.CodeUsage,
			message: "Comment #456 is in the trash or deleted, so nothing was posted", hint: "basecamp comments create 123 <text>", requests: 1},
		"trashed meanwhile": {transport: commentReplyTransport{createStatus: 404}, args: []string{"456", "Yes"}, code: output.CodeUsage,
			message: "Comment #456 is in the trash or deleted, so nothing was posted", hint: "basecamp comments create 123 <text>", requests: 2},
		"not a comment": {transport: commentReplyTransport{getStatus: 404}, args: []string{"123", "Yes"}, code: output.CodeNotFound,
			message: "Comment #123 not found", hint: "not of the item it is on", requests: 1},
		"item URL": {args: []string{"https://3.basecamp.com/0099999/buckets/1/todos/123", "Yes"}, code: output.CodeUsage,
			message: "That URL points to a recording, not a comment"},
	} {
		t.Run(name, func(t *testing.T) {
			transport := tc.transport
			_, err := runCommentsReply(t, &transport, nil, tc.args...)

			var e *output.Error
			require.ErrorAs(t, err, &e)
			assert.Equal(t, tc.code, e.Code)
			assert.Equal(t, tc.message, e.Message)
			assert.Contains(t, e.Hint, tc.hint)
			assert.Len(t, transport.requests, tc.requests)
			if name != "trashed meanwhile" {
				assert.Empty(t, transport.bodies, "nothing may be posted")
			}
		})
	}
}

func TestCommentsReplyWithoutContentPostsNothing(t *testing.T) {
	for _, args := range [][]string{{"456"}, {"456", " "}} {
		transport := &commentReplyTransport{}
		_, _ = runCommentsReply(t, transport, nil, args...)
		assert.Empty(t, transport.requests, "it is refused before anything is read")
	}
}

func TestCommentContainsKeepsWordsApart(t *testing.T) {
	mention := "<div>Thanks <bc-attachment sgid=\"x\"><figure>\n <img src=\"x\">\n <figcaption>\n  Jane\n </figcaption>\n</figure></bc-attachment>, ship it</div>"
	for _, tc := range []struct {
		content, quote string
		want           bool
	}{
		{"<div>We are now here.</div>", "We are now  here.", true},
		{"<div>We are now here.</div>", "We are nowhere.", false},
		{"<div>We are nowhere.</div>", "We are now here.", false},
		{"<div>We are now&nbsp;here.</div>", "now here", true},
		{"<div>Not<strong>able</strong> work</div>", "Notable work", true},
		{"<div>Not<strong>able</strong> work</div>", "Not able", false},
		{"<div>One</div><div>Two</div>", "One\nTwo", true},
		{"<div>One<br>Two</div>", "One Two", true},
		{mention, "Thanks Jane, ship it", true},
		{"<div>Cost (US$5)? *Yes*</div>", "(US$5)? *Yes*", true},
		{"<div>Cost 55</div>", "5.", false},
	} {
		assert.Equal(t, tc.want, commentContains(tc.content, tc.quote), "%q in %q", tc.quote, tc.content)
	}
}
