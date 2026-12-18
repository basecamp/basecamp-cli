package commands

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// colorServer answers the group read with parentType as its parent, and the
// color write with the group, recording each call and the write's body.
func colorServer(t *testing.T, parentType string) (*httptest.Server, *[]string, *map[string]any) {
	t.Helper()
	var calls []string
	body := map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodPut {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id": 456, "name": "Phase 1", "color": "blue", "bucket": {"id": 777, "name": "P", "type": "Project"}, "parent": {"id": 321, "type": "` + parentType + `"}}`))
	}))
	t.Cleanup(server.Close)
	return server, &calls, &body
}

func TestTodolistgroupsColorWritesOnlyTheColor(t *testing.T) {
	server, calls, body := colorServer(t, "Todolist")
	app, buf := newRequestLevelApp(t, server.URL)

	require.NoError(t, executeCommand(NewTodolistgroupsCmd(), app, "color", "456", "Blue"))

	assert.Equal(t, []string{
		"GET /99999/todolists/456.json",
		"PUT /99999/buckets/777/todolists/321/groups/456.json",
	}, *calls)
	// No name: sending one would erase the group's description.
	assert.Equal(t, map[string]any{"color": "blue"}, *body)

	var env struct {
		Summary string `json:"summary"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env), buf.String())
	assert.Equal(t, "Colored Phase 1 blue", env.Summary)
}

func TestTodolistgroupsColorNoneClears(t *testing.T) {
	server, _, body := colorServer(t, "Todolist")
	app, _ := newRequestLevelApp(t, server.URL)

	require.NoError(t, executeCommand(NewTodolistgroupsCmd(), app, "color", "456", "none"))

	assert.Equal(t, map[string]any{"color": ""}, *body)
}

func TestTodolistgroupsColorRefusesAList(t *testing.T) {
	server, calls, _ := colorServer(t, "Todoset")
	app, _ := newRequestLevelApp(t, server.URL)

	err := executeCommand(NewTodolistgroupsCmd(), app, "color", "456", "blue")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not a todolist group")
	assert.Equal(t, []string{"GET /99999/todolists/456.json"}, *calls)
}

func TestTodolistgroupsColorRefusesAnUnknownColor(t *testing.T) {
	app, _ := newRequestLevelApp(t, "http://127.0.0.1:1")

	err := executeCommand(NewTodolistgroupsCmd(), app, "color", "456", "teal")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"teal" is not a group color`)
}

// A moved group gets a new ID, and the read at its old one answers it at the
// new one: the write and the follow-up name the ID the read answered.
func TestTodolistgroupsColorWritesToTheIDTheReadAnswered(t *testing.T) {
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id": 789, "name": "Phase 1", "color": "blue", "bucket": {"id": 888, "name": "Q", "type": "Project"}, "parent": {"id": 654, "type": "Todolist"}}`))
	}))
	t.Cleanup(server.Close)
	app, buf := newRequestLevelApp(t, server.URL)

	require.NoError(t, executeCommand(NewTodolistgroupsCmd(), app, "color", "456", "blue"))

	assert.Equal(t, []string{
		"GET /99999/todolists/456.json",
		"PUT /99999/buckets/888/todolists/654/groups/789.json",
	}, calls)
	var env struct {
		Breadcrumbs []struct {
			Cmd string `json:"cmd"`
		} `json:"breadcrumbs"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env), buf.String())
	require.NotEmpty(t, env.Breadcrumbs, buf.String())
	assert.Contains(t, env.Breadcrumbs[0].Cmd, "todolistgroups show 789 --in 888")
}
