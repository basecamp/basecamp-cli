package commands

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

// projectDeleteAPI answers the account's read with account, or a 403 when it
// is empty, and counts the projects deleted.
type projectDeleteAPI struct {
	account string
	// after answers a read of the deleted project; empty is a 404.
	after   string
	deletes int
}

func (a *projectDeleteAPI) RoundTrip(req *http.Request) (*http.Response, error) {
	status, body := http.StatusForbidden, `{"error": "no"}`
	switch {
	case req.Method == http.MethodDelete:
		a.deletes++
		status, body = http.StatusNoContent, ""
	case strings.Contains(req.URL.Path, "/projects/"):
		status, body = http.StatusNotFound, `{"error": "gone"}`
		if a.after != "" {
			status, body = http.StatusOK, a.after
		}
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
	}{
		"a trash":                    {withTrash, nil, false, "Project moved to trash"},
		"no trash":                   {withoutTrash, nil, true, "no trash for projects"},
		"no trash, permanently":      {withoutTrash, []string{"--permanent"}, false, "Project permanently deleted"},
		"an answer that doesn't say": {`{"id": 99999, "limits": {}}`, nil, true, "Couldn't check"},
		"an account it can't read":   {"", nil, true, "Couldn't check"},
		"unread, permanently":        {"", []string{"--permanent"}, false, "Project permanently deleted"},
	} {
		t.Run(name, func(t *testing.T) {
			api := &projectDeleteAPI{account: tt.account}
			app, out := setupMessagesMockApp(t, api)
			err := executeMessagesCommand(NewProjectsCmd(), app, append([]string{"delete", "123"}, tt.args...)...)
			if tt.refused {
				require.Error(t, err)
				assert.Contains(t, output.AsError(err).Message, tt.says)
				assert.Zero(t, api.deletes)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, out.String(), tt.says)
			assert.Equal(t, 1, api.deletes)
		})
	}
}

// An account whose plan can't be read still says what became of the project.
func TestProjectsDeleteReadsWhatBecameOfTheProject(t *testing.T) {
	for after, says := range map[string]string{
		`{"id": 123, "status": "trashed"}`: "Project moved to trash",
		`{"id": 123, "status": "active"}`:  "Couldn't check whether the project went to the trash",
	} {
		app, out := setupMessagesMockApp(t, &projectDeleteAPI{after: after})
		require.NoError(t, executeMessagesCommand(NewProjectsCmd(), app, "delete", "123", "--permanent"))
		assert.Contains(t, out.String(), says)
		assert.NotContains(t, out.String(), `"status": "deleted"`)
	}
}
