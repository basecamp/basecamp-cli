package mcpserver

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/mcp/catalog"
	"github.com/basecamp/mcp/mcptest"
)

// The to-dos behind these tests: list 1 is hidden from clients with group 11
// and to-do 111 in it; list 2 is visible with group 22 and to-do 222; to-do 99
// is directly in To-dos (9), which is not a list. Groups 12 and 23 still carry
// the visibility their lists had a moment ago.
type visibilityFake struct {
	t      *testing.T
	failed map[string]int

	mu     sync.Mutex
	reads  int
	writes []string
}

func (f *visibilityFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/999"), ".json")
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodGet {
		body, _ := io.ReadAll(r.Body)
		f.writes = append(f.writes, strings.TrimSpace(fmt.Sprintf("%s?%s %s", path, r.URL.RawQuery, body)))
		w.WriteHeader(http.StatusNoContent)
		return
	}
	f.reads++
	if status, ok := f.failed[path]; ok {
		w.WriteHeader(status)
		return
	}
	record := func(id int, typ string, parent int, parentType string, visible bool) map[string]any {
		return map[string]any{
			"id": id, "type": typ, "title": fmt.Sprintf("Item %d", id), "visible_to_clients": visible,
			"parent": map[string]any{"id": parent, "type": parentType, "title": "Parent"},
		}
	}
	records := map[string]map[string]any{
		"/todolists/1":    record(1, "Todolist", 9, "Todoset", false),
		"/todolists/2":    record(2, "Todolist", 9, "Todoset", true),
		"/todolists/11":   record(11, "Todolist", 1, "Todolist", false),
		"/todolists/12":   record(12, "Todolist", 1, "Todolist", true),
		"/todolists/22":   record(22, "Todolist", 2, "Todolist", true),
		"/todolists/23":   record(23, "Todolist", 2, "Todolist", false),
		"/recordings/111": record(111, "Todo", 1, "Todolist", false),
		"/recordings/121": record(121, "Todo", 12, "Todolist", true),
		"/recordings/222": record(222, "Todo", 2, "Todolist", true),
		"/recordings/99":  record(99, "Todo", 9, "Todoset", false),
		"/recordings/50":  record(50, "Document", 40, "Vault", false),
	}
	if id, ok := strings.CutPrefix(path, "/recordings/"); ok && records[path] == nil {
		path = "/todolists/" + id
	}
	found, ok := records[path]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	require.NoError(f.t, json.NewEncoder(w).Encode(found))
}

func visibilitySession(t *testing.T, fake *visibilityFake) *mcp.ClientSession {
	t.Helper()
	fake.t = t
	srv, err := New(newTestAPI(newUpstream(t, fake)), Config{})
	require.NoError(t, err)
	return mcptest.Connect(t, srv.BuildMCPServer(slog.New(slog.DiscardHandler)))
}

func moveTodos(t *testing.T, fake *visibilityFake, action string, params map[string]any) (string, bool) {
	t.Helper()
	return mcptest.CallText(t, visibilitySession(t, fake), "basecamp_todos", map[string]any{"action": action, "params": params})
}

func TestParentMovesThatWouldShowClientsNeedAnOK(t *testing.T) {
	type params = map[string]any
	for name, tc := range map[string]struct {
		action  string
		params  params
		refused bool
	}{
		"hidden to-do into a visible list":       {"reposition_todo", params{"todoId": 111, "parent_id": 2}, true},
		"IDs as text":                            {"reposition_todo", params{"todoId": "111", "parent_id": "2"}, true},
		"hidden to-do into a visible group":      {"reposition_todo", params{"todoId": 111, "parent_id": 22}, true},
		"into a group its list is ahead of":      {"reposition_todo", params{"todoId": 111, "parent_id": 23}, true},
		"to-do of a group its list is ahead of":  {"reposition_todo", params{"todoId": 121, "parent_id": 2}, true},
		"loose to-do into a visible list":        {"reposition_todo", params{"todoId": 99, "parent_id": 2}, true},
		"hidden list under a visible one":        {"reposition_todolist", params{"todolistId": 1, "parent_id": 2}, true},
		"hidden group, moved as a list":          {"reposition_todolist", params{"todolistId": 12, "parent_id": 2}, true},
		"hidden group into a visible list":       {"reposition_todolist_group", params{"groupId": 11, "parent_id": 2}, true},
		"group its list is ahead of":             {"reposition_todolist_group", params{"groupId": 12, "parent_id": 2}, true},
		"hidden group's to-dos to visible list":  {"ungroup_todolist_group", params{"todolistId": 1, "groupId": 11, "parent_id": 2}, true},
		"visible to-do into another list":        {"reposition_todo", params{"todoId": 222, "parent_id": 22}, false},
		"visible to-do into a hidden list":       {"reposition_todo", params{"todoId": 222, "parent_id": 1}, false},
		"hidden to-do into a hidden group":       {"reposition_todo", params{"todoId": 111, "parent_id": 12}, false},
		"to-do into To-dos":                      {"reposition_todo", params{"todoId": 222, "parent_id": 9}, false},
		"to-do in place":                         {"reposition_todo", params{"todoId": 111}, false},
		"to-do in place, with a null parent":     {"reposition_todo", params{"todoId": 111, "parent_id": nil}, false},
		"list into To-dos":                       {"reposition_todolist", params{"todolistId": 11, "parent_id": 9}, false},
		"group within its visible list":          {"reposition_todolist_group", params{"groupId": 23, "parent_id": 2}, false},
		"visible group's to-dos to another list": {"ungroup_todolist_group", params{"todolistId": 2, "groupId": 23, "parent_id": 22}, false},
		"ungroup in place":                       {"ungroup_todolist_group", params{"todolistId": 1, "groupId": 11}, false},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.action != "ungroup_todolist_group" {
				tc.params["position"] = 1
			}
			for _, allow := range []any{nil, false} {
				fake := &visibilityFake{}
				sent := maps.Clone(tc.params)
				if allow != nil {
					sent[allowClientsParam] = allow
				}
				text, isError := moveTodos(t, fake, tc.action, sent)
				assert.Equal(t, tc.refused, isError, text)
				if tc.refused {
					assert.Empty(t, fake.writes)
					assert.Contains(t, text, "is hidden from clients, and ")
					assert.Contains(t, text, "Nothing was changed.")
					assert.Contains(t, text, "pass allow_visible_to_clients true only once they agree")
				} else {
					assert.Len(t, fake.writes, 1)
				}
			}

			fake := &visibilityFake{}
			sent := maps.Clone(tc.params)
			sent[allowClientsParam] = true
			text, isError := moveTodos(t, fake, tc.action, sent)
			if tc.params["parent_id"] == nil {
				assert.True(t, isError)
				assert.Contains(t, text, "applies only with a parent_id")
				assert.Empty(t, fake.writes)
				return
			}
			require.False(t, isError, text)
			require.Len(t, fake.writes, 1)
			assert.NotContains(t, fake.writes[0], "allow")
			assert.Zero(t, fake.reads)
		})
	}
}

func TestParentMovesRefuseWhatTheyCannotCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		params map[string]any
		failed map[string]int
		says   string
	}{
		"allowed in words":        {map[string]any{"todoId": 111, "parent_id": 2, allowClientsParam: "true"}, nil, "must be a boolean"},
		"lenient parent":          {map[string]any{"todoId": 111, "parent_id": "2x"}, nil, `"parent_id": must be an ID`},
		"parent in a list":        {map[string]any{"todoId": 111, "parent_id": []any{2}}, nil, `"parent_id"`},
		"lenient to-do":           {map[string]any{"todoId": "111x", "parent_id": 2}, nil, `"todoId": must be an ID`},
		"lenient to-do, allowed":  {map[string]any{"todoId": "111x", "parent_id": 2, allowClientsParam: true}, nil, `"todoId": must be an ID`},
		"lenient parent, allowed": {map[string]any{"todoId": 111, "parent_id": "2x", allowClientsParam: true}, nil, `"parent_id": must be an ID`},
		"unreadable to-do":        {map[string]any{"todoId": 5, "parent_id": 2}, nil, "nothing was changed"},
		"destination forbidden":   {map[string]any{"todoId": 111, "parent_id": 2}, map[string]int{"/todolists/2": 403}, "nothing was changed"},
		"its list forbidden":      {map[string]any{"todoId": 111, "parent_id": 2}, map[string]int{"/todolists/1": 403}, "nothing was changed"},
		"group's list missing":    {map[string]any{"todoId": 111, "parent_id": 23}, map[string]int{"/todolists/2": 404}, "nothing was changed"},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &visibilityFake{failed: tc.failed}
			text, isError := moveTodos(t, fake, "reposition_todo", tc.params)
			assert.True(t, isError)
			assert.Contains(t, text, tc.says)
			assert.Empty(t, fake.writes)
		})
	}
}

func TestFilingWhereClientsWouldSeeNeedsAnOK(t *testing.T) {
	for _, action := range []string{moveAction, copyAction} {
		for typ, parents := range map[string][]string{"Todo": {"Todolist", "Todoset"}, "Todolist": {"Todolist"}} {
			for _, parent := range parents {
				for destination, params := range map[string]map[string]any{
					"container_id": {"container_id": fakeListID},
					"project_id":   {"project_id": fakeProjectID},
				} {
					t.Run(strings.Join([]string{action, typ, parent, destination}, " "), func(t *testing.T) {
						params := maps.Clone(params)
						params["recording_id"] = fakeSourceID

						fake := newFake(t, typ, parent)
						fake.visibility = map[int]bool{fakeListID: true}
						answer, isError := file(t, filingSession(t, fake, Config{}), action, params)
						require.True(t, isError)
						failure := failureOf(t, answer)
						assert.Equal(t, "clients_would_see", failure["type"])
						assert.Equal(t, true, failure["retry_safe"])
						assert.Contains(t, failure["message"], "101 (Thing) is hidden from clients, and 600 (List) is visible to them")
						assert.Zero(t, fake.starts)

						params[allowClientsParam] = true
						_, isError = file(t, filingSession(t, fake, Config{}), action, params)
						assert.False(t, isError)
						assert.Equal(t, 1, fake.starts)
						assert.NotContains(t, fake.started, allowClientsParam)
					})
				}
			}
		}
	}
}

func TestFilingChecksOnlyWhatClientsWouldNewlySee(t *testing.T) {
	params := map[string]any{"recording_id": fakeSourceID, "container_id": fakeListID}

	fake := newFake(t, "Todo", "Todolist")
	fake.visibility = map[int]bool{fakeListID: true, fakeHomeID: true}
	_, isError := file(t, filingSession(t, fake, Config{}), moveAction, params)
	assert.False(t, isError, "clients saw it already")

	for _, path := range []string{"/999/todolists/600.json", "/999/todolists/55.json"} {
		fake = newFake(t, "Todo", "Todolist")
		fake.visibility = map[int]bool{fakeListID: true}
		fake.unreadable = map[string]int{path: http.StatusForbidden}
		answer, isError := file(t, filingSession(t, fake, Config{}), moveAction, params)
		require.True(t, isError)
		assert.Contains(t, failureOf(t, answer)["message"], "nothing was filed")
		assert.Zero(t, fake.starts)
	}

	params[allowClientsParam] = "yes"
	fake = newFake(t, "Todo", "Todolist")
	answer, isError := file(t, filingSession(t, fake, Config{}), moveAction, params)
	assert.True(t, isError)
	assert.Contains(t, answer["text"], "must be a boolean")
	assert.Zero(t, fake.starts)
}

// Every action that puts a to-do, list or group under a parent of the caller's
// choosing is checked, so one a model sync adds has to be added here too.
func TestEveryTodoParentMoveIsChecked(t *testing.T) {
	cat, err := loadCatalog()
	require.NoError(t, err)
	for _, d := range cat.Domains {
		if d.Key != "todos" {
			continue
		}
		for _, op := range d.Operations {
			if takesParam(op, "parent_id") {
				assert.Contains(t, parentMoves, op.ID)
				assert.True(t, takesParam(op, allowClientsParam), op.Action)
			}
		}
	}
}

func TestACatalogMissingACheckedMoveIsRefused(t *testing.T) {
	assert.ErrorContains(t, installAllowClientsParam(&catalog.Catalog{}), "serves 0 of the 4")
}

// Basecamp takes a to-do or group for a file here, and puts it in another list.
func TestMovingToAVaultTakesOnlyFiles(t *testing.T) {
	for id, moves := range map[any]bool{111: false, 11: false, 1: false, "111": false, "111x": false, 50: true, 404: true} {
		fake := &visibilityFake{}
		text, isError := mcptest.CallText(t, visibilitySession(t, fake), "basecamp_automation", map[string]any{
			"action": "move_recording_to_vault", "params": map[string]any{"recordingId": id, "parent_id": 2},
		})
		assert.Equal(t, !moves, isError, text)
		if moves {
			assert.Len(t, fake.writes, 1)
		} else {
			assert.Empty(t, fake.writes)
		}
	}

	fake := &visibilityFake{failed: map[string]int{"/recordings/111": 403}}
	text, isError := mcptest.CallText(t, visibilitySession(t, fake), "basecamp_automation", map[string]any{
		"action": "move_recording_to_vault", "params": map[string]any{"recordingId": 111, "parent_id": 2},
	})
	assert.True(t, isError)
	assert.Contains(t, text, "nothing was changed")
	assert.Empty(t, fake.writes)
}
