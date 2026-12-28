package commands

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// todoMentionRoutes serves the people a mention can name (Jane is pingable,
// the agent Quincy is only on project 123), a to-do set to create in, and a
// to-do to update.
func todoMentionRoutes() []stubRoute {
	get := func(path, body string) stubRoute {
		return stubRoute{method: http.MethodGet, path: "/99999" + path, status: http.StatusOK, body: body}
	}
	const (
		jane   = `{"id": 42000, "name": "Jane Smith", "attachable_sgid": "sgid-jane", "personable_type": "User"}`
		quincy = `{"id": 7, "name": "Quincy", "attachable_sgid": "sgid-quincy", "personable_type": "Agent"}`
		todo   = `{"id": 999, "content": "Test", "status": "active", "completed": false}`
	)
	return []stubRoute{
		projectsRoute(),
		looseDockRoute(),
		looseCreateRoute(looseTodosetPath),
		get("/circles/people.json", "["+jane+"]"),
		get("/projects/123/people.json", "["+jane+","+quincy+"]"),
		get("/todos/999.json", todo),
		{method: http.MethodPut, path: "/99999/todos/999.json", status: http.StatusOK, body: todo},
	}
}

// todoDescriptionCommands are the two commands that write a to-do's
// description, each with project 123 in scope.
var todoDescriptionCommands = map[string][]string{
	"create": {"create", "Test", "--in", "123", "--loose"},
	"update": {"update", "https://3.basecamp.com/0099999/buckets/123/todos/999"},
}

func TestTodosDescriptionResolvesMentions(t *testing.T) {
	mentions := map[string]struct{ description, sgid string }{
		"sgid":          {"[@Jane](mention:sgid-direct) hello", "sgid-direct"},
		"person ID":     {"[@Jane](person:42000) hello", "sgid-jane"},
		"name":          {"@Jane.Smith hello", "sgid-jane"},
		"project agent": {"@Quincy hello", "sgid-quincy"},
	}
	for command, args := range todoDescriptionCommands {
		for syntax, tc := range mentions {
			t.Run(command+" "+syntax, func(t *testing.T) {
				app, transport, out := setupPersonalFeedApp(t, todoMentionRoutes()...)

				require.NoError(t, executeRecordingCommand(NewTodosCmd(), app,
					append(append([]string{}, args...), "--description", tc.description)...))

				description := sentTodoDescription(t, transport)
				assert.Contains(t, description, `<bc-attachment sgid="`+tc.sgid+`"`)
				assert.Contains(t, description, "hello")
				assert.NotContains(t, description, "<a ")
				assert.Empty(t, noticeOf(t, out))
			})
		}
	}
}

func TestTodosDescriptionReportsUnresolvedMentions(t *testing.T) {
	for command, args := range todoDescriptionCommands {
		t.Run(command, func(t *testing.T) {
			app, transport, out := setupPersonalFeedApp(t, todoMentionRoutes()...)

			require.NoError(t, executeRecordingCommand(NewTodosCmd(), app,
				append(append([]string{}, args...), "--description", "Hey @Nobody")...))

			description := sentTodoDescription(t, transport)
			assert.Contains(t, description, "@Nobody")
			assert.NotContains(t, description, "bc-attachment")
			assert.Contains(t, noticeOf(t, out), "Unresolved mentions left as text: @Nobody")
		})
	}
}

// A mention that names an unknown person outright is an error, and the to-do
// is not written without it.
func TestTodosDescriptionUnknownPersonIDWritesNothing(t *testing.T) {
	for command, args := range todoDescriptionCommands {
		t.Run(command, func(t *testing.T) {
			app, transport, _ := setupPersonalFeedApp(t, todoMentionRoutes()...)

			require.Error(t, executeRecordingCommand(NewTodosCmd(), app,
				append(append([]string{}, args...), "--description", "[@Nobody](person:404)")...))

			for _, call := range transport.recorded() {
				assert.Equal(t, http.MethodGet, call.Method, "unexpected write to %s", call.Path)
			}
		})
	}
}

// sentTodoDescription returns the description in the last request, which must
// be the write.
func sentTodoDescription(t *testing.T, transport *recordingTransport) string {
	t.Helper()
	call := transport.last(t)
	require.NotEqual(t, http.MethodGet, call.Method)
	require.True(t, strings.HasSuffix(call.Path, "/todos.json") || strings.HasSuffix(call.Path, "/todos/999.json"), call.Path)
	var body struct {
		Description string `json:"description"`
	}
	require.NoError(t, json.Unmarshal([]byte(call.Body), &body))
	return body.Description
}
