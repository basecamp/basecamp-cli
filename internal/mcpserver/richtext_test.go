package mcpserver

import (
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/basecamp/mcp/catalog"
	"github.com/basecamp/mcp/mcptest"
)

// plainTextFields are the content and description fields Basecamp stores as
// typed: a to-do's or subtask's title, a boost, and descriptions that are not
// rich text attributes in Basecamp.
var plainTextFields = []string{
	"CreateCampfireLine.content",
	"CreateCardColumn.description",
	"CreateEventBoost.content",
	"CreateProject.description",
	"CreateProjectFromTemplate.project.description",
	"CreateRecordingBoost.content",
	"CreateTemplate.description",
	"CreateTimesheetEntry.description",
	"CreateTodo.content",
	"CreateTodosetTodo.content",
	"ReplaceTodo.content",
	"UpdateBoost.content",
	"UpdateCardColumn.description",
	"UpdateProject.description",
	"UpdateTemplate.description",
	"UpdateTimesheetEntry.description",
}

// textFields lists every content and description string in a body schema.
func textFields(schema map[string]any, prefix string) []string {
	var fields []string
	properties, _ := schema["properties"].(map[string]any)
	for name, value := range properties {
		property, _ := value.(map[string]any)
		if property["type"] == "string" && (name == "content" || name == "description") {
			fields = append(fields, prefix+name)
		}
		fields = append(fields, textFields(property, prefix+name+".")...)
		if items, ok := property["items"].(map[string]any); ok {
			fields = append(fields, textFields(items, prefix+name+"[].")...)
		}
	}
	return fields
}

// The model doesn't say which fields are rich text, so a sync that brings a new
// content or description has to put it on one list or the other.
func TestEveryTextFieldIsDecidedAbout(t *testing.T) {
	var found []string
	for _, d := range loadForTest(t).Domains {
		for _, op := range d.Operations {
			found = append(found, textFields(op.Body, op.ID+".")...)
		}
	}
	decided := slices.Clone(plainTextFields)
	for id, field := range richTextFields {
		decided = append(decided, id+"."+field)
	}
	assert.ElementsMatch(t, decided, found)
}

func operationsByID(t *testing.T) map[string]*catalog.Operation {
	t.Helper()
	ops := map[string]*catalog.Operation{}
	for _, d := range loadForTest(t).Domains {
		for _, op := range d.Operations {
			ops[op.ID] = op
		}
	}
	return ops
}

func TestFormatIsDeclaredWhereThereIsRichTextOnly(t *testing.T) {
	var declared []string
	for id, op := range operationsByID(t) {
		properties, _ := op.Body["properties"].(map[string]any)
		if _, ok := properties["format"]; ok {
			declared = append(declared, id)
		}
	}
	assert.ElementsMatch(t, slices.Collect(maps.Keys(richTextFields)), declared)
}

func TestInstallRichTextFormatStopsOnAModelWithoutTheOperation(t *testing.T) {
	err := installRichTextFormat(&catalog.Catalog{})
	assert.ErrorContains(t, err, "to convert rich text for")
}

// richTextSession records the body of the last write. The account's embeds
// answer with embedStatus and embedBody.
func richTextSession(t *testing.T, embedStatus int, embedBody string) (*mcp.ClientSession, *map[string]any, *upstreamLog) {
	t.Helper()
	var sent map[string]any
	log := &upstreamLog{}
	upstream := newUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.record(r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/999/embeds.json" {
			w.WriteHeader(embedStatus)
			_, _ = io.WriteString(w, embedBody)
			return
		}
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		sent = nil
		assert.NoError(t, json.Unmarshal(body, &sent))
		_, _ = io.WriteString(w, `{"id": 1}`)
	}))
	srv, err := New(newTestAPI(upstream), Config{})
	require.NoError(t, err)
	return mcptest.Connect(t, srv.BuildMCPServer(slog.New(slog.DiscardHandler))), &sent, log
}

func callTool(t *testing.T, session *mcp.ClientSession, tool, action string, params map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      tool,
		Arguments: map[string]any{"action": action, "params": params},
	})
	require.NoError(t, err)
	return result
}

func resultTexts(result *mcp.CallToolResult) []string {
	var texts []string
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			texts = append(texts, text.Text)
		}
	}
	return texts
}

const noEmbed = `{"error":"Basecamp can't embed this URL"}`

func TestRichTextIsConvertedFromMarkdown(t *testing.T) {
	session, sent, _ := richTextSession(t, http.StatusUnprocessableEntity, noEmbed)

	result := callTool(t, session, "basecamp_todos", "create_todo", map[string]any{
		"todolistId":  1,
		"content":     "**as typed**",
		"description": "**bold** and a [link](https://example.com)\n\n- one\n- two",
	})

	require.False(t, result.IsError, resultTexts(result))
	assert.Equal(t, "**as typed**", (*sent)["content"], "a to-do's title is plain text")
	assert.Equal(t, "<p><strong>bold</strong> and a <a href=\"https://example.com\">link</a></p>\n<p><br></p>\n<ul>\n<li>one</li>\n<li>two</li>\n</ul>",
		(*sent)["description"])
	assert.Len(t, result.Content, 1)
}

func TestNestedRichTextIsConverted(t *testing.T) {
	session, sent, _ := richTextSession(t, http.StatusUnprocessableEntity, noEmbed)

	result := callTool(t, session, "basecamp_account", "update_my_note", map[string]any{
		"note": map[string]any{"content": "**bold**"},
	})

	require.False(t, result.IsError, resultTexts(result))
	assert.Equal(t, map[string]any{"note": map[string]any{"content": "<p><strong>bold</strong></p>"}}, *sent)
}

func TestFormatHTMLSendsRichTextUnconverted(t *testing.T) {
	session, sent, log := richTextSession(t, http.StatusUnprocessableEntity, noEmbed)
	const html = "<div>2 * 3 * 4</div>\n\nhttps://example.com/video"

	result := callTool(t, session, "basecamp_messages", "update_comment", map[string]any{
		"commentId": 1, "content": html, "format": "html",
	})

	require.False(t, result.IsError, resultTexts(result))
	assert.Equal(t, map[string]any{"content": html}, *sent, "format is consumed, never sent")
	assert.NotContains(t, log.seen(), "/999/embeds.json")
	assert.Len(t, result.Content, 1)
}

// Basecamp returns a mention with the person's avatar inside it, which corrupts
// the text around it when it is sent back.
func TestAReturnedMentionIsSentBackBare(t *testing.T) {
	const bare = `<bc-attachment sgid="abc"></bc-attachment>`
	expanded := strings.Replace(bare, "><", `><figure><img src="x"></figure><`, 1)

	for _, format := range []string{"html", "markdown"} {
		session, sent, _ := richTextSession(t, http.StatusUnprocessableEntity, noEmbed)
		result := callTool(t, session, "basecamp_messages", "update_comment", map[string]any{
			"commentId": 1, "content": "<p>Hi " + expanded + "</p>", "format": format,
		})
		require.False(t, result.IsError, resultTexts(result))
		assert.Equal(t, "<p>Hi "+bare+"</p>", (*sent)["content"], format)
	}
}

func TestHTMLReadAsMarkdownSaysSoUnlessFormatIsStated(t *testing.T) {
	session, sent, _ := richTextSession(t, http.StatusUnprocessableEntity, noEmbed)
	params := map[string]any{"commentId": 1, "content": "<div>done</div>"}

	result := callTool(t, session, "basecamp_messages", "update_comment", params)
	require.False(t, result.IsError, resultTexts(result))
	assert.Equal(t, "<div>done</div>", (*sent)["content"])
	texts := resultTexts(result)
	require.Len(t, texts, 2)
	assert.JSONEq(t, `{"id": 1}`, texts[0], "Basecamp's answer stays whole")
	assert.Contains(t, texts[1], "pass format html")

	params["format"] = "markdown"
	assert.Len(t, callTool(t, session, "basecamp_messages", "update_comment", params).Content, 1)
}

func TestAnUnknownFormatSendsNothing(t *testing.T) {
	for _, format := range []any{"rtf", "", 1, true} {
		session, _, log := richTextSession(t, http.StatusUnprocessableEntity, noEmbed)
		result := callTool(t, session, "basecamp_messages", "update_comment", map[string]any{
			"commentId": 1, "content": "x", "format": format,
		})
		assert.True(t, result.IsError, "%v", format)
		assert.Contains(t, resultTexts(result)[0], `"format" must be`)
		assert.Empty(t, log.seen())
	}
}

func TestANullFormatIsUnset(t *testing.T) {
	session, sent, _ := richTextSession(t, http.StatusUnprocessableEntity, noEmbed)
	result := callTool(t, session, "basecamp_messages", "update_comment", map[string]any{
		"commentId": 1, "content": "*x*", "format": nil,
	})
	require.False(t, result.IsError, resultTexts(result))
	assert.Equal(t, map[string]any{"content": "<p><em>x</em></p>"}, *sent)
}

func TestFormatIsRefusedWhereThereIsNoRichText(t *testing.T) {
	session, _, log := richTextSession(t, http.StatusUnprocessableEntity, noEmbed)
	result := callTool(t, session, "basecamp_projects", "update_project", map[string]any{
		"projectId": 1, "name": "x", "format": "markdown",
	})
	assert.True(t, result.IsError)
	assert.Contains(t, resultTexts(result)[0], `unknown parameter "format"`)
	assert.Empty(t, log.seen())
}

func TestClearingRichTextStillClearsIt(t *testing.T) {
	for _, cleared := range []any{"", nil} {
		session, sent, _ := richTextSession(t, http.StatusUnprocessableEntity, noEmbed)
		result := callTool(t, session, "basecamp_files", "update_upload", map[string]any{
			"uploadId": 1, "description": cleared,
		})
		require.False(t, result.IsError, resultTexts(result))
		assert.Equal(t, map[string]any{"description": cleared}, *sent)
	}
}

func TestAURLAloneOnItsLineBecomesAnEmbed(t *testing.T) {
	session, sent, _ := richTextSession(t, http.StatusCreated,
		`{"url":"https://example.com/video","status":"active","sgid":"abc","content_type":"embed/youtube-video"}`)
	result := callTool(t, session, "basecamp_messages", "update_comment", map[string]any{
		"commentId": 1, "content": "https://example.com/video",
	})
	require.False(t, result.IsError, resultTexts(result))
	assert.Contains(t, (*sent)["content"], `<bc-attachment sgid="abc" content-type="embed/youtube-video"></bc-attachment>`)
	assert.Len(t, result.Content, 1)
}

func TestAFailedEmbedStaysALinkAndSaysSo(t *testing.T) {
	session, sent, _ := richTextSession(t, http.StatusForbidden, `{"error":"no"}`)
	result := callTool(t, session, "basecamp_messages", "update_comment", map[string]any{
		"commentId": 1, "content": "https://example.com/video",
	})
	require.False(t, result.IsError, resultTexts(result))
	assert.Equal(t, "<p>https://example.com/video</p>", (*sent)["content"], "Basecamp links a bare URL itself")
	texts := resultTexts(result)
	require.Len(t, texts, 2)
	assert.Contains(t, texts[1], "stays a link")
}

func TestChatLines(t *testing.T) {
	session, sent, log := richTextSession(t, http.StatusUnprocessableEntity, noEmbed)

	callTool(t, session, "basecamp_campfires", "create_campfire_line", map[string]any{
		"campfireId": 1, "content": "**as typed**",
	})
	assert.Equal(t, map[string]any{"content": "**as typed**"}, *sent, "a new line is plain text")

	callTool(t, session, "basecamp_campfires", "update_campfire_line", map[string]any{
		"campfireId": 1, "lineId": 2, "content": "**bold**\n\nhttps://example.com/video",
	})
	assert.Contains(t, (*sent)["content"], "<strong>bold</strong>", "an edited line is always rich text")
	assert.NotContains(t, log.seen(), "/999/embeds.json", "a URL in a chat line stays a link")
}

func TestMentionsGoInsideTheConvertedText(t *testing.T) {
	const personID = 1049715915
	var posted map[string]any
	session, _ := compositeSession(t, map[string]http.HandlerFunc{
		"/999/people/": serveJSON(t, http.StatusOK,
			`{"id": 1049715915, "name": "Ann", "attachable_sgid": "`+personSGID(personID)+`"}`),
		"/999/recordings/2001/comments.json": func(w http.ResponseWriter, r *http.Request) {
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&posted))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id": 3002}`)
		},
	})

	text, isError := createComment(t, session, map[string]any{
		"recordingId": 2001, "content": "**on it**", "mentions": []any{float64(personID)},
	})
	require.False(t, isError, text)
	content, _ := posted["content"].(string)
	assert.True(t, strings.HasPrefix(content, `<p><bc-attachment sgid="`), content)
	assert.True(t, strings.HasSuffix(content, "<strong>on it</strong></p>"), content)
}

// A tag built from a value that wasn't there would post as a broken mention.
func TestAnUnusableSGIDSendsNothing(t *testing.T) {
	const tag = `<p>Hi <bc-attachment sgid="null"></bc-attachment></p>`
	for name, call := range map[string]struct {
		action string
		params map[string]any
	}{
		"markdown":  {"update_comment", map[string]any{"commentId": 1, "content": tag}},
		"html":      {"update_comment", map[string]any{"commentId": 1, "content": tag, "format": "html"}},
		"chat line": {"create_campfire_line", map[string]any{"campfireId": 1, "content": tag, "content_type": "text/html"}},
	} {
		session, _, log := richTextSession(t, http.StatusUnprocessableEntity, noEmbed)
		tool := "basecamp_messages"
		if name == "chat line" {
			tool = "basecamp_campfires"
		}
		result := callTool(t, session, tool, call.action, call.params)
		assert.True(t, result.IsError, name)
		assert.Contains(t, resultTexts(result)[0], "no usable sgid", name)
		assert.Empty(t, log.seen(), name)
	}
}
