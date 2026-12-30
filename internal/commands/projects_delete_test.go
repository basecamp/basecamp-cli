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
	deletes int
}

func (a *projectDeleteAPI) RoundTrip(req *http.Request) (*http.Response, error) {
	status, body := http.StatusForbidden, `{"error": "no"}`
	switch {
	case req.Method == http.MethodDelete:
		a.deletes++
		status, body = http.StatusNoContent, ""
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
		"an answer that doesn't say": {`{"id": 99999, "limits": {}}`, nil, false, "Project moved to trash"},
		"an account it can't read":   {"", nil, false, "Couldn't check"},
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
