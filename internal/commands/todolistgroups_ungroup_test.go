package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
			_, _ = w.Write([]byte(`{"id": 456, "name": "Phase 1", "parent": {"id": 321, "type": "` + parentType + `"}}`))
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
		"DELETE /99999/todolists/321/groups/456.json?ungroup=true",
	}, *calls)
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

	require.Len(t, *calls, 1, "--list names the holding list, so the group is not read")
	assert.Contains(t, (*calls)[0], "DELETE /99999/todolists/321/groups/456.json?")
	assert.Contains(t, (*calls)[0], "ungroup=true")
	assert.Contains(t, (*calls)[0], "parent_id=789")
	var env struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env), buf.String())
	assert.Equal(t, float64(789), env.Data["todolist_id"])
}

func TestTodolistgroupsUngroupRefusesATopLevelList(t *testing.T) {
	server, calls := ungroupServer(t, "Todoset")
	app, _ := newRequestLevelApp(t, server.URL)

	err := executeCommand(NewTodolistgroupsCmd(), app, "ungroup", "456")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "not a group")
	assert.Equal(t, []string{"GET /99999/todolists/456.json"}, *calls, "nothing is ungrouped")
}
