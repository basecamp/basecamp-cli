package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProjectsStarAndUnstarCallTheirRoutes(t *testing.T) {
	for _, tc := range []struct {
		action, call, summary, undo string
		starred                     bool
	}{
		{"star", "POST /99999/buckets/123/stars.json", "Project starred", "basecamp projects unstar 123", true},
		{"unstar", "DELETE /99999/buckets/123/stars.json", "Project unstarred", "basecamp projects star 123", false},
	} {
		t.Run(tc.action, func(t *testing.T) {
			var calls []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls = append(calls, r.Method+" "+r.URL.Path)
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(server.Close)
			app, buf := newRequestLevelApp(t, server.URL)

			require.NoError(t, executeCommand(NewProjectsCmd(), app, tc.action, "123"))

			assert.Equal(t, []string{tc.call}, calls)
			var env struct {
				Summary     string         `json:"summary"`
				Data        map[string]any `json:"data"`
				Breadcrumbs []struct {
					Cmd string `json:"cmd"`
				} `json:"breadcrumbs"`
			}
			require.NoError(t, json.Unmarshal(buf.Bytes(), &env), buf.String())
			assert.Equal(t, tc.summary, env.Summary)
			assert.Equal(t, float64(123), env.Data["id"])
			assert.Equal(t, tc.starred, env.Data["starred"])
			require.NotEmpty(t, env.Breadcrumbs)
			assert.Equal(t, tc.undo, env.Breadcrumbs[0].Cmd)
		})
	}
}

func TestProjectsStarRefusesANonNumericID(t *testing.T) {
	app, _ := newRequestLevelApp(t, "http://127.0.0.1:1")
	err := executeCommand(NewProjectsCmd(), app, "star", "abc")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Invalid project ID")
}

func TestProjectsStarReportsAForbiddenAccount(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"forbidden"}`))
	}))
	t.Cleanup(server.Close)
	app, _ := newRequestLevelApp(t, server.URL)

	require.Error(t, executeCommand(NewProjectsCmd(), app, "star", "123"))
}

func TestProjectsStarUndoKeepsAnExplicitAccount(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	app, buf := newRequestLevelApp(t, server.URL)
	app.Config.Sources = map[string]string{"account_id": "flag"}

	require.NoError(t, executeCommand(NewProjectsCmd(), app, "star", "42"))

	var env struct {
		Breadcrumbs []struct {
			Cmd string `json:"cmd"`
		} `json:"breadcrumbs"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env), buf.String())
	require.NotEmpty(t, env.Breadcrumbs)
	assert.Equal(t, "basecamp projects unstar 42 --account 99999", env.Breadcrumbs[0].Cmd)
}
