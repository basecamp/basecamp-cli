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
//
// Card table 300 is hidden with column 310, its On hold 312 and card 320;
// card table 301 is visible with column 311 and card 321. Wormhole 330 leads
// from 300 to column 311, and 331 doesn't say where. Docs & Files is 40, with
// folder 41 hidden and 43 visible at its top, folder 42 in 41 and 44 in 43.
// Column 310, column 311, folder 42 and folder 44 still carry the opposite.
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
		"/recordings/51":  record(51, "Document", 41, "Vault", false),
		"/recordings/52":  record(52, "Document", 42, "Vault", true),
		"/recordings/53":  record(53, "Document", 40, "Vault", true),
		"/recordings/40":  record(40, "Vault", 0, "", true),
		"/recordings/41":  record(41, "Vault", 40, "Vault", false),
		"/recordings/42":  record(42, "Vault", 41, "Vault", true),
		"/recordings/43":  record(43, "Vault", 40, "Vault", true),
		"/recordings/44":  record(44, "Vault", 43, "Vault", false),
		"/recordings/300": record(300, "Kanban::Board", 0, "", false),
		"/recordings/301": record(301, "Kanban::Board", 0, "", true),
		"/recordings/310": record(310, "Kanban::Column", 300, "Kanban::Board", true),
		"/recordings/311": record(311, "Kanban::Column", 301, "Kanban::Board", false),
		"/recordings/312": record(312, "Kanban::OnHold", 310, "Kanban::Column", false),
		"/recordings/320": record(320, "Kanban::Card", 312, "Kanban::OnHold", true),
		"/recordings/321": record(321, "Kanban::Card", 311, "Kanban::Column", false),
		"/recordings/330": record(330, "Kanban::Wormhole", 300, "Kanban::Board", false),
		"/recordings/331": record(331, "Kanban::Wormhole", 300, "Kanban::Board", false),
		"/card_tables/300": {"id": 300, "type": "Kanban::Board", "title": "Hidden", "wormholes": []map[string]any{
			{"id": 331, "linked": true, "destination_url": nil},
			{"id": 330, "linked": true, "destination_url": "https://3.basecamp.com/1234567/buckets/8/card_tables/columns/311"},
		}},
	}
	// In the trash, hidden, in places shown since; 55 is archived in a folder there.
	records["/recordings/322"] = record(322, "Kanban::Card", 311, "Kanban::Column", false)
	records["/recordings/54"] = record(54, "Document", 43, "Vault", false)
	records["/recordings/223"] = record(223, "Todo", 2, "Todolist", false)
	records["/recordings/55"] = record(55, "Document", 43, "Vault", false)
	records["/recordings/55"]["status"] = "archived"
	records["/todolists/24"] = record(24, "Todolist", 2, "Todolist", false)
	for _, path := range []string{"/recordings/322", "/recordings/54", "/recordings/223", "/todolists/24"} {
		records[path]["status"] = "trashed"
	}
	for _, tool := range []string{"/recordings/40", "/recordings/300", "/recordings/301"} {
		delete(records[tool], "parent")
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
		"group's to-dos out of the trash":        {"ungroup_todolist_group", params{"todolistId": 2, "groupId": 24}, true},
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
			if tc.params["parent_id"] == nil && tc.action != "ungroup_todolist_group" {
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
				assert.Contains(t, checkedMoves, op.ID)
				assert.True(t, takesParam(op, allowClientsParam), op.Action)
			}
		}
	}
}

func TestACatalogMissingACheckedMoveIsRefused(t *testing.T) {
	assert.ErrorContains(t, installAllowClientsParam(&catalog.Catalog{}), "serves 0 of the 7")
}

// Basecamp takes a to-do or group for a file here, and puts it in another list.
func TestMovingToAVaultTakesOnlyFiles(t *testing.T) {
	for id, moves := range map[any]bool{111: false, 11: false, 1: false, "111": false, "111x": false, 51: true, 404: true} {
		fake := &visibilityFake{}
		text, isError := mcptest.CallText(t, visibilitySession(t, fake), "basecamp_automation", map[string]any{
			"action": "move_recording_to_vault", "params": map[string]any{"recordingId": id, "parent_id": 42},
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
		"action": "move_recording_to_vault", "params": map[string]any{"recordingId": 111, "parent_id": 42},
	})
	assert.True(t, isError)
	assert.Contains(t, text, "nothing was changed")
	assert.Empty(t, fake.writes)
}

func TestPlacedMovesThatWouldShowClientsNeedAnOK(t *testing.T) {
	type params = map[string]any
	for name, tc := range map[string]struct {
		domain, action string
		params         params
		refused        string
	}{
		"hidden card to a visible table":         {"basecamp_cards", "move_card", params{"cardId": 320, "column_id": 311}, "301 (Item 301)"},
		"IDs as text":                            {"basecamp_cards", "move_card", params{"cardId": "320", "column_id": "311"}, "301 (Item 301)"},
		"hidden card through a wormhole":         {"basecamp_cards", "move_card", params{"cardId": 320, "column_id": 330}, "301 (Item 301)"},
		"hidden column to a visible table":       {"basecamp_cards", "move_card_column", params{"cardTableId": 301, "source_id": 310, "target_id": 301}, "301 (Item 301)"},
		"hidden card sent as a column":           {"basecamp_cards", "move_card_column", params{"cardTableId": 301, "source_id": 320, "target_id": 311}, "301 (Item 301)"},
		"hidden file to a visible folder":        {"basecamp_automation", "move_recording_to_vault", params{"recordingId": 51, "parent_id": 43}, "43 (Item 43)"},
		"into a folder its parent is ahead of":   {"basecamp_automation", "move_recording_to_vault", params{"recordingId": 51, "parent_id": 44}, "43 (Item 43)"},
		"from a folder its parent is ahead of":   {"basecamp_automation", "move_recording_to_vault", params{"recordingId": 52, "parent_id": 43}, "43 (Item 43)"},
		"hidden folder to a visible one":         {"basecamp_automation", "move_recording_to_vault", params{"recordingId": 41, "parent_id": 43}, "43 (Item 43)"},
		"hidden file from the top":               {"basecamp_automation", "move_recording_to_vault", params{"recordingId": 50, "parent_id": 43}, "43 (Item 43)"},
		"card out of the trash":                  {"basecamp_cards", "move_card", params{"cardId": 322, "column_id": 311}, "301 (Item 301)"},
		"file out of the trash":                  {"basecamp_automation", "move_recording_to_vault", params{"recordingId": 54, "parent_id": 43}, "43 (Item 43)"},
		"to-do out of the trash":                 {"basecamp_todos", "reposition_todo", params{"todoId": 223, "parent_id": 2, "position": 1}, "2 (Item 2)"},
		"archived file in something trashed":     {"basecamp_automation", "move_recording_to_vault", params{"recordingId": 55, "parent_id": 43}, "43 (Item 43)"},
		"file out of the trash to the top":       {"basecamp_automation", "move_recording_to_vault", params{"recordingId": 54, "parent_id": 40}, "43 (Item 43)"},
		"card within its hidden table":           {"basecamp_cards", "move_card", params{"cardId": 320, "column_id": 310}, ""},
		"card within its visible table":          {"basecamp_cards", "move_card", params{"cardId": 321, "column_id": 311}, ""},
		"visible card to a hidden table":         {"basecamp_cards", "move_card", params{"cardId": 321, "column_id": 310}, ""},
		"column within its table":                {"basecamp_cards", "move_card_column", params{"cardTableId": 301, "source_id": 311, "target_id": 301}, ""},
		"file to the top, where it stays hidden": {"basecamp_automation", "move_recording_to_vault", params{"recordingId": 51, "parent_id": 40}, ""},
		"visible file to a visible folder":       {"basecamp_automation", "move_recording_to_vault", params{"recordingId": 53, "parent_id": 44}, ""},
		"hidden file to a hidden folder":         {"basecamp_automation", "move_recording_to_vault", params{"recordingId": 51, "parent_id": 42}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &visibilityFake{}
			text, isError := mcptest.CallText(t, visibilitySession(t, fake), tc.domain, params{"action": tc.action, "params": tc.params})
			if tc.refused == "" {
				assert.False(t, isError, text)
				assert.Len(t, fake.writes, 1)
				return
			}
			assert.True(t, isError)
			assert.Empty(t, fake.writes)
			assert.Contains(t, text, "is hidden from clients, and "+tc.refused+" is visible to them")
			assert.Contains(t, text, "Nothing was changed.")

			sent := maps.Clone(tc.params)
			sent[allowClientsParam] = true
			text, isError = mcptest.CallText(t, visibilitySession(t, fake), tc.domain, params{"action": tc.action, "params": sent})
			assert.False(t, isError, text)
			require.Len(t, fake.writes, 1)
			assert.NotContains(t, fake.writes[0], "allow")
		})
	}
}

func TestPlacedMovesRefuseWhatTheyCannotCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		params map[string]any
		failed map[string]int
	}{
		"wormhole that doesn't say where": {map[string]any{"cardId": 320, "column_id": 331}, nil},
		"wormhole's column forbidden":     {map[string]any{"cardId": 320, "column_id": 330}, map[string]int{"/recordings/311": 404}},
		"column missing":                  {map[string]any{"cardId": 320, "column_id": 404}, nil},
		"card table forbidden":            {map[string]any{"cardId": 320, "column_id": 311}, map[string]int{"/recordings/301": 403}},
		"card missing":                    {map[string]any{"cardId": 404, "column_id": 311}, nil},
		"card's table forbidden":          {map[string]any{"cardId": 320, "column_id": 311}, map[string]int{"/recordings/300": 403}},
		"lenient card":                    {map[string]any{"cardId": "320x", "column_id": 311, allowClientsParam: true}, nil},
		"lenient column":                  {map[string]any{"cardId": 320, "column_id": "311x", allowClientsParam: true}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &visibilityFake{failed: tc.failed}
			_, isError := mcptest.CallText(t, visibilitySession(t, fake), "basecamp_cards", map[string]any{"action": "move_card", "params": tc.params})
			assert.True(t, isError)
			assert.Empty(t, fake.writes)
		})
	}
}

// What takes on the visibility of a place outside To-dos: each filed where
// clients would see it is refused, and what keeps its own goes unchecked.
func TestFilingPlacedRecordingsWhereClientsWouldSeeNeedsAnOK(t *testing.T) {
	const visibleTable, visibleFolder, visibleQuestion = 700, 701, 702
	places := map[int]map[string]any{
		fakeHomeID:      {"id": fakeHomeID, "title": "Home", "visible_to_clients": false, "parent": map[string]any{"id": 56, "type": "Tool"}},
		56:              {"id": 56, "type": "Tool", "title": "Tool"},
		visibleTable:    {"id": visibleTable, "type": "Kanban::Board", "title": "Place", "visible_to_clients": true},
		visibleFolder:   {"id": visibleFolder, "type": "Vault", "title": "Place", "visible_to_clients": true, "parent": map[string]any{"id": 56, "type": "Vault"}},
		visibleQuestion: {"id": visibleQuestion, "type": "Question", "title": "Place", "visible_to_clients": true, "parent": map[string]any{"id": 56, "type": "Questionnaire"}},
	}
	folder := map[string]any{"container_id": 502, "folder_id": visibleFolder}
	for typ, tc := range map[string]struct {
		parent string
		params map[string]any
	}{
		"Kanban::Card":     {"Kanban::Column", map[string]any{"container_id": visibleTable}},
		"Kanban::Column":   {"Kanban::Board", map[string]any{"container_id": visibleTable}},
		"Document":         {"Vault", folder},
		"Upload":           {"Vault", folder},
		"CloudFile":        {"Vault", folder},
		"GoogleDocument":   {"Vault", folder},
		"Vault":            {"Vault", folder},
		"Question::Answer": {"Question", map[string]any{"container_id": visibleQuestion}},
	} {
		for _, action := range []string{moveAction, copyAction} {
			t.Run(action+" "+typ, func(t *testing.T) {
				params := maps.Clone(tc.params)
				params["recording_id"] = fakeSourceID
				fake := newFake(t, typ, tc.parent)
				fake.places = places
				answer, isError := file(t, filingSession(t, fake, Config{}), action, params)
				require.True(t, isError)
				failure := failureOf(t, answer)
				assert.Equal(t, "clients_would_see", failure["type"])
				assert.Contains(t, failure["message"], "101 (Thing) is hidden from clients, and ")
				assert.Contains(t, failure["message"], "(Place) is visible to them")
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

// What is hidden in the trash stays hidden there when the place it is in is
// shown to clients, and filing takes it out.
func TestFilingOutOfTheTrashWhereClientsWouldSeeNeedsAnOK(t *testing.T) {
	visible := map[int]map[string]any{fakeHomeID: {"id": fakeHomeID, "type": "Kanban::Board", "title": "Home", "visible_to_clients": true}}
	for typ, tc := range map[string]struct {
		parent    string
		container int
	}{
		"Todo":         {"Todolist", fakeListID},
		"Kanban::Card": {"Kanban::Column", fakeHomeID},
	} {
		for status, refused := range map[string]bool{"trashed": true, "active": false} {
			t.Run(typ+" "+status, func(t *testing.T) {
				fake := newFake(t, typ, tc.parent)
				fake.status = status
				fake.places = visible
				fake.visibility = map[int]bool{fakeListID: true, fakeHomeID: true}
				if typ != "Todo" {
					fake.visibility = nil
				}
				_, isError := file(t, filingSession(t, fake, Config{}), moveAction, map[string]any{"recording_id": fakeSourceID, "container_id": tc.container})
				assert.Equal(t, refused, isError)
			})
		}
	}
}

func TestAFilingCheckNamesWhichReadFailed(t *testing.T) {
	const visibleTable = 700
	for id, want := range map[int]string{fakeHomeID: "recording_unreadable", visibleTable: "destination_unreadable"} {
		fake := newFake(t, "Kanban::Card", "Kanban::Column")
		fake.places = map[int]map[string]any{visibleTable: {"id": visibleTable, "type": "Kanban::Board", "title": "Place", "visible_to_clients": true}}
		fake.unreadable = map[string]int{fmt.Sprintf("/999/recordings/%d.json", id): http.StatusForbidden}
		answer, isError := file(t, filingSession(t, fake, Config{}), moveAction, map[string]any{"recording_id": fakeSourceID, "container_id": visibleTable})
		require.True(t, isError)
		assert.Equal(t, want, failureOf(t, answer)["type"])
		assert.Zero(t, fake.starts)
	}
}
