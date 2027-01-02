package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ungroupServer answers a group read with the parent it is given and records
// every call with its query.
func ungroupServer(t *testing.T, parentType string) (*httptest.Server, *[]string) {
	t.Helper()
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := r.Method + " " + r.URL.Path
		if r.URL.RawQuery != "" {
			call += "?" + r.URL.RawQuery
		}
		calls = append(calls, call)
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/321.json") {
				_, _ = w.Write([]byte(`{"id": 321, "name": "Launch", "visible_to_clients": true, "bucket": {"id": 777, "name": "P", "type": "Project"}, "parent": {"id": 300, "type": "Todoset"}}`))
				return
			}
			if strings.HasSuffix(r.URL.Path, "/789.json") {
				_, _ = w.Write([]byte(`{"id": 789, "name": "Later", "bucket": {"id": 777, "name": "P", "type": "Project"}, "parent": {"id": 300, "type": "Todoset"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"id": 456, "name": "Phase 1", "bucket": {"id": 777, "name": "P", "type": "Project"}, "parent": {"id": 321, "type": "` + parentType + `"}}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	return server, &calls
}

func TestTodolistgroupsUngroupMovesTheTodosIntoTheHoldingList(t *testing.T) {
	server, calls := ungroupServer(t, "Todolist")
	app, buf := newRequestLevelApp(t, server.URL)

	require.NoError(t, executeCommand(NewTodolistgroupsCmd(), app, "ungroup", "456"))

	assert.Equal(t, []string{
		"GET /99999/todolists/456.json",
		"GET /99999/todolists/321.json",
		"GET /99999/todolists/456.json",
		"GET /99999/todolists/321.json",
		"DELETE /99999/todolists/321/groups/456.json?ungroup=true",
	}, *calls, "the group, its list, which clients see, whether they see the group, then the change")
	var env struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env), buf.String())
	assert.Equal(t, float64(456), env.Data["id"])
	assert.Equal(t, float64(321), env.Data["todolist_id"])
}

func TestTodolistgroupsUngroupIntoAnotherList(t *testing.T) {
	server, calls := ungroupServer(t, "Todolist")
	app, buf := newRequestLevelApp(t, server.URL)

	require.NoError(t, executeCommand(NewTodolistgroupsCmd(), app, "ungroup", "456", "--list", "321", "--into", "789"))

	assert.NotContains(t, *calls, "GET /99999/todolists/456.json", "--list names the holding list, and clients can't see 789, so the group is not read")
	sent := (*calls)[len(*calls)-1]
	assert.Contains(t, sent, "DELETE /99999/todolists/321/groups/456.json?")
	assert.Contains(t, sent, "ungroup=true")
	assert.Contains(t, sent, "parent_id=789")
	var env struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env), buf.String())
	assert.Equal(t, float64(789), env.Data["todolist_id"])
}

func TestTodolistgroupsUngroupIgnoresAStaleDefaultProject(t *testing.T) {
	server, calls := ungroupServer(t, "Todolist")
	app, buf := newRequestLevelApp(t, server.URL)
	app.Config.ProjectID = "A project that is gone"

	require.NoError(t, executeCommand(NewTodolistgroupsCmd(), app, "ungroup", "456", "--list", "321"))

	assert.Contains(t, *calls, "DELETE /99999/todolists/321/groups/456.json?ungroup=true", "the stale project does not block the write")
	assert.NotContains(t, buf.String(), "--in", "an unresolved project drops --in from the follow-up")
}

func TestTodolistgroupsUngroupRefusesATopLevelList(t *testing.T) {
	server, calls := ungroupServer(t, "Todoset")
	app, _ := newRequestLevelApp(t, server.URL)

	err := executeCommand(NewTodolistgroupsCmd(), app, "ungroup", "456")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "not a group")
	assert.Equal(t, []string{"GET /99999/todolists/456.json"}, *calls, "nothing is ungrouped")
}

func TestTodolistgroupsUngroupFollowUpNamesTheProject(t *testing.T) {
	server, _ := ungroupServer(t, "Todolist")
	app, buf := newRequestLevelApp(t, server.URL)

	require.NoError(t, executeCommand(NewTodolistgroupsCmd(), app, "ungroup", "456"))

	var env struct {
		Breadcrumbs []struct {
			Cmd string `json:"cmd"`
		} `json:"breadcrumbs"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env), buf.String())
	require.NotEmpty(t, env.Breadcrumbs)
	assert.Contains(t, env.Breadcrumbs[0].Cmd, "basecamp todos list --list 321 --in 777")
}

func TestTodolistgroupsUngroupRefusesTheGroupItself(t *testing.T) {
	for _, args := range [][]string{
		{"456", "--into", "456"},
		{"456", "--into", "0456"},
		{"456", "--into", "456", "--list", "777"},
	} {
		server, calls := ungroupServer(t, "Todolist")
		app, _ := newRequestLevelApp(t, server.URL)

		err := executeCommand(NewTodolistgroupsCmd(), app, append([]string{"ungroup"}, args...)...)

		require.Error(t, err, args)
		assert.Contains(t, err.Error(), "--into names the group being ungrouped", args)
		assert.Empty(t, *calls, "nothing is sent for %v", args)
	}
}

func TestTodolistgroupsUngroupRefusesANonPositiveInto(t *testing.T) {
	for _, into := range []string{"0", "-5"} {
		server, calls := ungroupServer(t, "Todolist")
		app, _ := newRequestLevelApp(t, server.URL)

		err := executeCommand(NewTodolistgroupsCmd(), app, "ungroup", "456", "--into="+into)

		require.Error(t, err, into)
		assert.Contains(t, err.Error(), "--into", into)
		assert.Empty(t, *calls, "nothing is sent for --into %s", into)
	}
}
