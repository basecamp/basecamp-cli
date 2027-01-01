package commands

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

// projectDeleteAPI answers the account's read with account, or a 403 when it
// is empty, and records what changes the project.
type projectDeleteAPI struct {
	account string
	// accountStatus is the status of the account's read, when set.
	accountStatus int
	// project answers a read of the project; empty is a 404.
	project string
	// noArchive and noTrash refuse those changes.
	noArchive, noTrash bool

	changes []string
}

func (a *projectDeleteAPI) RoundTrip(req *http.Request) (*http.Response, error) {
	status, body := http.StatusForbidden, `{"error": "no"}`
	switch {
	case req.Method != http.MethodGet:
		_, change, _ := strings.Cut(req.URL.Path, "/projects/123")
		change = req.Method + " " + strings.TrimSuffix(change, ".json")
		a.changes = append(a.changes, change)
		refused := change == "PUT /status/archived" && a.noArchive || change == "DELETE " && a.noTrash
		if !refused {
			status, body = http.StatusNoContent, ""
		}
	case strings.Contains(req.URL.Path, "/projects/"):
		status, body = http.StatusNotFound, `{"error": "gone"}`
		if a.project != "" {
			status, body = http.StatusOK, a.project
		}
	case a.accountStatus != 0:
		status = a.accountStatus
	case a.account != "":
		status, body = http.StatusOK, a.account
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func TestProjectsDeleteChecksThePlanHasATrash(t *testing.T) {
	const (
		withTrash    = `{"id": 99999, "limits": {"can_archive_and_trash_projects": true}}`
		withoutTrash = `{"id": 99999, "limits": {"can_archive_and_trash_projects": false}}`
	)
	for name, tt := range map[string]struct {
		account string
		args    []string
		refused bool
		says    string
		status  string
	}{
		"a trash":               {withTrash, nil, false, "Project moved to trash", "trashed"},
		"no trash":              {withoutTrash, nil, true, "no trash for projects", ""},
		"no trash, permanently": {withoutTrash, []string{"--permanent"}, false, "Project permanently deleted", "deleted"},
		"unread, permanently":   {"", []string{"--permanent"}, false, "Project permanently deleted", "deleted"},
	} {
		t.Run(name, func(t *testing.T) {
			api := &projectDeleteAPI{account: tt.account}
			app, out := setupMessagesMockApp(t, api)
			err := executeMessagesCommand(NewProjectsCmd(), app, append([]string{"delete", "123"}, tt.args...)...)
			if tt.refused {
				require.Error(t, err)
				assert.Contains(t, output.AsError(err).Message, tt.says)
				assert.Empty(t, api.changes)
				return
			}
			require.NoError(t, err)
			assertProjectDeleted(t, out.Bytes(), tt.says, tt.status)
			assert.Equal(t, []string{"DELETE "}, api.changes)
		})
	}
}

func assertProjectDeleted(t *testing.T, out []byte, summary, status string) {
	t.Helper()
	var envelope struct {
		Summary string         `json:"summary"`
		Data    map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(out, &envelope), "output: %s", out)
	assert.Equal(t, summary, envelope.Summary)
	assert.Equal(t, map[string]any{"id": float64(123), "status": status}, envelope.Data)
}

// A plan that couldn't be read this time says nothing about the project, so
// nothing is changed.
func TestProjectsDeleteStopsWhenThePlanCheckFails(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusInternalServerError} {
		api := &projectDeleteAPI{project: `{"id": 123, "status": "active"}`, accountStatus: status}
		app, _ := setupMessagesMockApp(t, api)
		app.Config.BaseURL = "https://3.basecampapi.com"
		require.Error(t, executeMessagesCommand(NewProjectsCmd(), app, "delete", "123"), status)
		assert.Empty(t, api.changes, status)
	}
}

// Basecamp archives a project only where the plan has a trash for it, so a
// plan that can't be read is found out by archiving first.
func TestProjectsDeleteArchivesFirstWhenThePlanCannotBeRead(t *testing.T) {
	const active, trashed = `{"id": 123, "status": "active"}`, `{"id": 123, "status": "trashed"}`
	for name, tt := range map[string]struct {
		api     projectDeleteAPI
		changes []string
		refusal string
	}{
		"archived, then trashed":     {projectDeleteAPI{project: active}, []string{"PUT /status/archived", "DELETE "}, ""},
		"an answer that doesn't say": {projectDeleteAPI{project: active, account: `{"id": 99999, "limits": {}}`}, []string{"PUT /status/archived", "DELETE "}, ""},
		"a self-hosted Basecamp":     {projectDeleteAPI{project: active, accountStatus: http.StatusInternalServerError}, []string{"PUT /status/archived", "DELETE "}, ""},
		"already in the trash":       {projectDeleteAPI{project: trashed}, nil, ""},
		"no such project":            {projectDeleteAPI{}, nil, "gone"},
		"refused to archive":         {projectDeleteAPI{project: active, noArchive: true}, []string{"PUT /status/archived"}, "Nothing was deleted"},
		"refused to trash":           {projectDeleteAPI{project: active, noTrash: true}, []string{"PUT /status/archived", "DELETE "}, "The project was archived"},
	} {
		t.Run(name, func(t *testing.T) {
			app, out := setupMessagesMockApp(t, &tt.api)
			app.Config.BaseURL = "https://basecamp.example.com"
			err := executeMessagesCommand(NewProjectsCmd(), app, "delete", "123")
			assert.Equal(t, tt.changes, tt.api.changes)
			if tt.refusal != "" {
				require.Error(t, err)
				assert.Contains(t, output.AsError(err).Message, tt.refusal)
				return
			}
			require.NoError(t, err)
			assertProjectDeleted(t, out.Bytes(), "Project moved to trash", "trashed")
		})
	}
}

// An account whose plan can't be read still says what became of the project.
func TestProjectsDeleteReadsWhatBecameOfTheProject(t *testing.T) {
	app, out := setupMessagesMockApp(t, &projectDeleteAPI{project: `{"id": 123, "status": "trashed"}`})
	require.NoError(t, executeMessagesCommand(NewProjectsCmd(), app, "delete", "123", "--permanent"))
	assertProjectDeleted(t, out.Bytes(), "Project moved to trash", "trashed")

	app, out = setupMessagesMockApp(t, &projectDeleteAPI{project: `{"id": 123, "status": "active"}`})
	require.NoError(t, executeMessagesCommand(NewProjectsCmd(), app, "delete", "123", "--permanent"))
	assertProjectDeleted(t, out.Bytes(), "Project deleted", "unknown")
	var envelope struct {
		Notice string `json:"notice"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
	assert.Contains(t, envelope.Notice, "Couldn't check whether the project went to the trash")
}
