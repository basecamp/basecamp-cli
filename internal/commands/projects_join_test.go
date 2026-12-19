package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func joinServer(t *testing.T, status int, calls *[]string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls = append(*calls, r.Method+" "+r.URL.Path)
		if status == http.StatusFound {
			w.Header().Set("Location", "/99999/projects/123")
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestProjectsJoinPostsAnAdmission(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        int
		summary       string
		alreadyJoined bool
	}{
		{"joins", http.StatusCreated, "Joined the project", false},
		// Basecamp answers someone already on the project with a 302 to it.
		{"already on it", http.StatusFound, "Already on the project", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			server := joinServer(t, tc.status, &calls)
			app, buf := newRequestLevelApp(t, server.URL)

			require.NoError(t, executeCommand(NewProjectsCmd(), app, "join", "123"))

			assert.Equal(t, []string{"POST /99999/buckets/123/admissions.json"}, calls)
			var env struct {
				Summary string         `json:"summary"`
				Data    map[string]any `json:"data"`
			}
			require.NoError(t, json.Unmarshal(buf.Bytes(), &env), buf.String())
			assert.Equal(t, tc.summary, env.Summary)
			assert.Equal(t, true, env.Data["joined"])
			assert.Equal(t, tc.alreadyJoined, env.Data["already_joined"])
		})
	}
}

func TestProjectsJoinReportsAProjectThatDoesNotAdmit(t *testing.T) {
	var calls []string
	server := joinServer(t, http.StatusNotFound, &calls)
	app, _ := newRequestLevelApp(t, server.URL)

	require.Error(t, executeCommand(NewProjectsCmd(), app, "join", "123"))
}

func TestProjectsJoinRefusesANonNumericID(t *testing.T) {
	app, _ := newRequestLevelApp(t, "http://127.0.0.1:1")
	err := executeCommand(NewProjectsCmd(), app, "join", "abc")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Invalid project ID")
}
