package commands

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

// nestingServer holds the to-do lists of one project by ID and moves one under
// the parent_id it is sent, as Basecamp does, unless stuck.
type nestingServer struct {
	lists  map[string]map[string]any
	writes []string
	stuck  bool
	status int // a write's status when not 204
	unread int // status of a read after the write, when not 200
}

func nestingList(id int, name, parentType string, parent, project int, extra map[string]any) map[string]any {
	list := map[string]any{
		"id": id, "name": name, "type": "Todolist", "status": "active", "visible_to_clients": false,
		"bucket": map[string]any{"id": project, "name": "P", "type": "Project"},
		"parent": map[string]any{"id": parent, "type": parentType, "title": "Parent"},
	}
	for k, v := range extra {
		list[k] = v
	}
	return list
}

func newNestingServer() *nestingServer {
	return &nestingServer{lists: map[string]map[string]any{
		"1": nestingList(1, "Launch", "Todoset", 10, 777, nil),
		"2": nestingList(2, "Plan", "Todoset", 10, 777, nil),
		"3": nestingList(3, "Phase", "Todolist", 2, 777, nil),
		"4": nestingList(4, "Shared", "Todoset", 10, 777, map[string]any{"visible_to_clients": true}),
		"5": nestingList(5, "Old", "Todoset", 10, 777, map[string]any{"status": "archived"}),
		"6": nestingList(6, "Elsewhere", "Todoset", 20, 888, nil),
		"7": nestingList(7, "Old phase", "Todolist", 2, 777, map[string]any{"status": "archived"}),
	}}
}

func (s *nestingServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet {
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/99999/todolists/"), ".json")
		list, ok := s.lists[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if s.unread != 0 && len(s.writes) > 0 {
			w.WriteHeader(s.unread)
			return
		}
		_ = json.NewEncoder(w).Encode(list)
		return
	}
	body, _ := io.ReadAll(r.Body)
	s.writes = append(s.writes, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(body)))
	if s.status != 0 {
		w.WriteHeader(s.status)
		return
	}
	if r.Method == http.MethodDelete { // ungrouping
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var sent struct {
		ParentID int `json:"parent_id"`
	}
	_ = json.Unmarshal(body, &sent)
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/99999/todosets/todolists/"), "/position.json")
	if !s.stuck {
		parentType := "Todoset"
		if holder, ok := s.lists[fmt.Sprint(sent.ParentID)]; ok {
			parentType = "Todolist"
			s.lists[id]["visible_to_clients"] = holder["visible_to_clients"]
		}
		s.lists[id]["parent"] = map[string]any{"id": sent.ParentID, "type": parentType, "title": "Parent"}
	}
	w.WriteHeader(http.StatusNoContent)
}

func runNesting(t *testing.T, s *nestingServer, newCmd func() *cobra.Command, args ...string) (string, error) {
	t.Helper()
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	app, buf := newRequestLevelApp(t, server.URL)
	err := executeCommand(newCmd(), app, args...)
	return buf.String(), err
}

func nestingFollowUps(t *testing.T, out string) []string {
	t.Helper()
	var env struct {
		Breadcrumbs []struct {
			Cmd string `json:"cmd"`
		} `json:"breadcrumbs"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env), out)
	cmds := make([]string, 0, len(env.Breadcrumbs))
	for _, b := range env.Breadcrumbs {
		cmds = append(cmds, b.Cmd)
	}
	return cmds
}

func TestTodolistsToGroup(t *testing.T) {
	for name, tc := range map[string]struct {
		args    []string
		write   string
		summary string
	}{
		"at the end": {
			[]string{"to-group", "1", "--into", "2"},
			`{"parent_id":2,"position":2147483647}`, "Turned to-do list #1 into a group in Plan (#2)",
		},
		"at a position": {
			[]string{"to-group", "1", "--into", "2", "--position", "1"},
			`{"parent_id":2,"position":1}`, "Turned to-do list #1 into a group in Plan (#2)",
		},
		"shown to clients when allowed": {
			[]string{"to-group", "1", "--into", "4", "--visible-to-clients"},
			`{"parent_id":4,"position":2147483647}`, "Turned to-do list #1 into a group in Shared (#4); clients can see it now",
		},
		"hidden from clients": {
			[]string{"to-group", "4", "--into", "2"},
			`{"parent_id":2,"position":2147483647}`, "Turned to-do list #4 into a group in Plan (#2); clients can't see it now",
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newNestingServer()
			out, err := runNesting(t, s, NewTodolistsCmd, tc.args...)
			require.NoError(t, err)

			require.Len(t, s.writes, 1)
			path, body, _ := strings.Cut(strings.TrimPrefix(s.writes[0], "PUT "), " ")
			assert.Equal(t, "/99999/todosets/todolists/"+tc.args[1]+"/position.json", path)
			assert.JSONEq(t, tc.write, body)
			var env struct {
				Summary string         `json:"summary"`
				Data    map[string]any `json:"data"`
			}
			require.NoError(t, json.Unmarshal([]byte(out), &env), out)
			assert.Equal(t, tc.summary, env.Summary)
			assert.Equal(t, "Todolist", env.Data["parent"].(map[string]any)["type"])
			want := []string{"basecamp todolists show " + tc.args[1] + " --in 777", "basecamp todolistgroups to-list " + tc.args[1]}
			if strings.Contains(tc.summary, "can see it") {
				want = append(want, "basecamp recordings visibility "+tc.args[1]+" --hidden")
			}
			assert.Equal(t, want, nestingFollowUps(t, out))
		})
	}
}

func TestTodolistgroupsToList(t *testing.T) {
	s := newNestingServer()
	out, err := runNesting(t, s, NewTodolistgroupsCmd, "to-list", "3")
	require.NoError(t, err)

	require.Len(t, s.writes, 1)
	assert.Equal(t, `PUT /99999/todosets/todolists/3/position.json {"parent_id":10,"position":1}`, s.writes[0])
	assert.Contains(t, out, "Turned group #3 into a to-do list")
	assert.Equal(t, []string{"basecamp todolists show 3 --in 777", "basecamp todolists to-group 3 --into 2"}, nestingFollowUps(t, out))
}

func TestTodolistNestingRefusesBeforeSendingAnything(t *testing.T) {
	for name, tc := range map[string]struct {
		newCmd func() *cobra.Command
		args   []string
		want   string
	}{
		"no destination":               {NewTodolistsCmd, []string{"to-group", "1"}, "--into is required"},
		"a position below 1":           {NewTodolistsCmd, []string{"to-group", "1", "--into", "2", "--position", "0"}, "at least 1"},
		"itself":                       {NewTodolistsCmd, []string{"to-group", "1", "--into", "1"}, "the list itself"},
		"already a group":              {NewTodolistsCmd, []string{"to-group", "3", "--into", "1"}, "already a group"},
		"into a group":                 {NewTodolistsCmd, []string{"to-group", "1", "--into", "3"}, "can't hold another"},
		"into an archived list":        {NewTodolistsCmd, []string{"to-group", "1", "--into", "5"}, "is archived"},
		"an archived list":             {NewTodolistsCmd, []string{"to-group", "5", "--into", "1"}, "is archived"},
		"another project":              {NewTodolistsCmd, []string{"to-group", "1", "--into", "6"}, "only within its project"},
		"hidden into visible":          {NewTodolistsCmd, []string{"to-group", "1", "--into", "4"}, "hidden from clients"},
		"a URL naming another project": {NewTodolistsCmd, []string{"to-group", "1", "--into", "https://3.basecamp.com/0099999/buckets/888/todolists/2"}, "names project 888"},
		"another account's list URL":   {NewTodolistsCmd, []string{"to-group", "1", "--into", "https://3.basecamp.com/0011111/buckets/777/todolists/2"}, "URL is for account 0011111"},
		"another site's list URL":      {NewTodolistsCmd, []string{"to-group", "https://example.com/99999/buckets/777/todolists/1", "--into", "2"}, "Expected a to-do list"},
		"a list that is not a group":   {NewTodolistgroupsCmd, []string{"to-list", "1"}, "already a to-do list"},
		"an archived group":            {NewTodolistgroupsCmd, []string{"to-list", "7"}, "is archived"},
		"a group position below 1":     {NewTodolistgroupsCmd, []string{"to-list", "3", "--position", "0"}, "at least 1"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newNestingServer()
			_, err := runNesting(t, s, tc.newCmd, tc.args...)
			require.Error(t, err)
			assert.Equal(t, output.CodeUsage, output.AsError(err).Code)
			assert.Contains(t, err.Error(), tc.want)
			assert.Empty(t, s.writes)
		})
	}
}

// Basecamp answers 204 when a list archived in between moves nothing.
func TestTodolistNestingReportsAMoveThatDidNotHappen(t *testing.T) {
	s := newNestingServer()
	s.stuck = true
	_, err := runNesting(t, s, NewTodolistsCmd, "to-group", "1", "--into", "2")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "doesn't show it there yet")
	assert.NotContains(t, output.AsError(err).Hint, "Clients")
	assert.Len(t, s.writes, 1)
}

// An unconfirmed move may still have shown a hidden list to clients.
func TestTodolistsToGroupSaysClientsMaySeeAnUnconfirmedMove(t *testing.T) {
	for name, s := range map[string]*nestingServer{"not there yet": {stuck: true}, "unread": {unread: http.StatusNotFound}} {
		t.Run(name, func(t *testing.T) {
			s.lists = newNestingServer().lists
			_, err := runNesting(t, s, NewTodolistsCmd, "to-group", "1", "--into", "4", "--visible-to-clients")
			require.Error(t, err)
			assert.Contains(t, output.AsError(err).Hint, "Clients may be able to see it now")
			assert.True(t, strings.HasSuffix(output.AsError(err).Hint, "basecamp todolists show 1 --in 777"))
		})
	}
}

func TestTodolistNestingSaysWhenTheReadBackFails(t *testing.T) {
	for status, hint := range map[int]string{
		http.StatusNotFound:        "",
		http.StatusTooManyRequests: "", // no "wait, then re-run": the change is made
		http.StatusUnauthorized:    output.DefaultAuthHint + " ",
	} {
		s := newNestingServer()
		s.unread = status
		_, err := runNesting(t, s, NewTodolistsCmd, "to-group", "1", "--into", "2")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "accepted the change to #1, but reading it back failed")
		got := output.AsError(err).Hint
		assert.Equal(t, hint+"Check where it is with: basecamp todolists show 1 --in 777", got)
		assert.False(t, output.AsError(err).Retryable)
	}
}

func TestTodolistsToGroupExplainsAListWithGroups(t *testing.T) {
	s := newNestingServer()
	s.status = http.StatusUnprocessableEntity
	_, err := runNesting(t, s, NewTodolistsCmd, "to-group", "2", "--into", "1")
	require.Error(t, err)
	assert.Contains(t, output.AsError(err).Hint, "has groups of its own")
	assert.Contains(t, output.AsError(err).Hint, "basecamp todolistgroups list --list 2 --in 777")
}
