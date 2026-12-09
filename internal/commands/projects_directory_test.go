package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// directoryServer answers every directory read with two projects and the
// total count it is given.
func directoryServer(t *testing.T, total string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if total != "" {
			w.Header().Set("X-Total-Count", total)
		}
		_, _ = w.Write([]byte(`[{"id": 1, "name": "One"}, {"id": 2, "name": "Two"}]`))
	}))
	t.Cleanup(server.Close)
	return server
}

func directoryEnvelope(t *testing.T, raw []byte) (summary, notice string) {
	t.Helper()
	var env struct {
		Summary string `json:"summary"`
		Notice  string `json:"notice"`
	}
	require.NoError(t, json.Unmarshal(raw, &env), string(raw))
	return env.Summary, env.Notice
}

func TestProjectsDirectorySaysWhenAPageIsPartOfIt(t *testing.T) {
	app, buf := newRequestLevelApp(t, directoryServer(t, "250").URL)

	require.NoError(t, executeCommand(NewProjectsCmd(), app, "directory", "--page", "1"))

	summary, notice := directoryEnvelope(t, buf.Bytes())
	assert.Equal(t, "2 of 250 projects", summary)
	assert.Contains(t, notice, "Showing 2 of 250 projects")
	assert.Contains(t, notice, "omit --page and --limit")
	assert.NotContains(t, notice, "--all", "directory has no --all")
}

func TestProjectsDirectorySaysMoreRemainWithoutATotal(t *testing.T) {
	app, buf := newRequestLevelApp(t, directoryServer(t, "").URL)

	require.NoError(t, executeCommand(NewProjectsCmd(), app, "directory", "--limit", "1"))

	summary, notice := directoryEnvelope(t, buf.Bytes())
	assert.Equal(t, "1 projects", summary)
	assert.Contains(t, notice, "Showing 1 projects; more remain")
	assert.Contains(t, notice, "omit --page and --limit")
}

func TestProjectsDirectoryWholeHasNoNotice(t *testing.T) {
	app, buf := newRequestLevelApp(t, directoryServer(t, "2").URL)

	require.NoError(t, executeCommand(NewProjectsCmd(), app, "directory"))

	summary, notice := directoryEnvelope(t, buf.Bytes())
	assert.Equal(t, "2 projects", summary)
	assert.Empty(t, notice)
}
