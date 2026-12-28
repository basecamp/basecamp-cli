package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProjectsHomeShowsStarredAndRecentProjectsAndFolders(t *testing.T) {
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"projects": [{"id": 1, "name": "Launch"}, {"id": 2, "name": "Ops"}], "stacks": [{"id": 3, "name": "Clients", "bookmarked": true}], "ordered_root_bucket_ids": [3, 1, 2]}`))
	}))
	t.Cleanup(server.Close)
	app, buf := newRequestLevelApp(t, server.URL)

	require.NoError(t, executeCommand(NewProjectsCmd(), app, "home"))

	assert.Equal(t, []string{"GET /99999/home.json"}, calls)
	var env struct {
		Summary string `json:"summary"`
		Data    struct {
			Projects []struct {
				ID int64 `json:"id"`
			} `json:"projects"`
			Stacks []struct {
				ID int64 `json:"id"`
			} `json:"stacks"`
			Order []int64 `json:"ordered_root_bucket_ids"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env), buf.String())
	assert.Equal(t, "2 projects, 1 folders", env.Summary)
	assert.Len(t, env.Data.Projects, 2)
	assert.Len(t, env.Data.Stacks, 1)
	assert.Equal(t, []int64{3, 1, 2}, env.Data.Order)
}

func TestProjectsDirectorySendsItsFilters(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want url.Values
	}{
		{"name", []string{"directory", "--name", "launch"}, url.Values{"name_filter": {"launch"}}},
		{"inactive", []string{"directory", "--inactive", "--include-inactive"}, url.Values{"view": {"inactive"}, "show_archived_and_trashed": {"true"}}},
		{"include inactive", []string{"directory", "--include-inactive"}, url.Values{"show_archived_and_trashed": {"true"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var queries []url.Values
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/99999/projects/directory.json", r.URL.Path)
				queries = append(queries, r.URL.Query())
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`[{"id": 1, "name": "Launch", "status": "active", "can_join": true, "bookmarked": false}]`))
			}))
			t.Cleanup(server.Close)
			app, buf := newRequestLevelApp(t, server.URL)

			require.NoError(t, executeCommand(NewProjectsCmd(), app, tc.args...))

			require.Len(t, queries, 1)
			for key, want := range tc.want {
				assert.Equal(t, want, queries[0][key], key)
			}
			for _, key := range []string{"name_filter", "view", "show_archived_and_trashed"} {
				if _, ok := tc.want[key]; !ok {
					assert.Empty(t, queries[0].Get(key), key)
				}
			}
			var env struct {
				Data []struct {
					ID      int64 `json:"id"`
					CanJoin bool  `json:"can_join"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal(buf.Bytes(), &env), buf.String())
			require.Len(t, env.Data, 1)
			assert.True(t, env.Data[0].CanJoin)
		})
	}
}
