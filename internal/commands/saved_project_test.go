package commands

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/names"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/tui/resolve"
)

// savedProjectTransport has project 200, with a to-do set and a message board,
// and no project 100.
type savedProjectTransport struct {
	paths []string
	// pings answers a Ping lookup with this status and body instead of a 404.
	pingStatus int
	pingBody   string
	// vault gives project 200 a Docs & Files folder.
	vault bool
}

func (s *savedProjectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	s.paths = append(s.paths, req.URL.Path)
	status, body := http.StatusNotFound, `{"error":"Not found"}`
	if strings.HasSuffix(req.URL.Path, "/projects/200") || strings.HasSuffix(req.URL.Path, "/projects/200.json") {
		status, body = http.StatusOK, `{"id":200,"name":"Here","dock":[
			{"name":"message_board","id":201,"enabled":true},
			{"name":"todoset","id":202,"enabled":true},
			{"name":"kanban_board","id":203,"enabled":true},
			{"name":"chat","id":204,"enabled":true}]}`
	}
	if status == http.StatusOK && s.vault {
		body = strings.Replace(body, `"dock":[`, `"dock":[{"name":"vault","id":205,"enabled":true},`, 1)
	}
	if strings.Contains(req.URL.Path, "/circles/") && s.pingStatus != 0 {
		status, body = s.pingStatus, s.pingBody
	}
	if strings.Contains(req.URL.Path, "/buckets/200/card_tables/203/wormholes") {
		status, body = http.StatusCreated, `{"id":1,"title":"Elsewhere"}`
	}
	if strings.Contains(req.URL.Path, "/todolists/7") {
		status, body = http.StatusOK, `{"id":7,"name":"Far","bucket":{"id":300}}`
	}
	if strings.Contains(req.URL.Path, "/todolists/8") {
		status, body = http.StatusOK, `{"id":8,"name":"Near","bucket":{"id":200}}`
	}
	if strings.Contains(req.URL.Path, "/todosets/202/todolists") {
		status, body = http.StatusOK, `[]`
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

// savedProjectSetup saves projectID from source, and has the picker answer with
// project 200. The returned slice collects the missing IDs it was shown for.
func savedProjectSetup(t *testing.T, projectID, source string) (*cobra.Command, *appctx.App, *bytes.Buffer, *[]string) {
	t.Helper()
	app := newDockTestApp(t, &savedProjectTransport{})
	app.Config.ProjectID = projectID
	app.Config.TodolistID = "7"
	app.Config.Sources = map[string]string{"project_id": source}

	asked := &[]string{}
	origCan, origPick := canPickProject, pickProjectReplacing
	t.Cleanup(func() { canPickProject, pickProjectReplacing = origCan, origPick })
	canPickProject = func(*appctx.App) bool { return true }
	pickProjectReplacing = func(_ *cobra.Command, _ *appctx.App, missingID string) (*resolve.ResolvedValue, error) {
		*asked = append(*asked, missingID)
		return &resolve.ResolvedValue{Value: "200", Label: "Here", Source: resolve.SourcePrompt}, nil
	}

	cmd := &cobra.Command{Use: "list"}
	cmd.Flags().String("project", "", "")
	cmd.Flags().String("in", "", "")
	cmd.SetContext(t.Context())
	stderr := &bytes.Buffer{}
	cmd.SetErr(stderr)
	return cmd, app, stderr, asked
}

func TestMissingSavedProjectOffersPicker(t *testing.T) {
	lookups := map[string]struct {
		want string
		find func(*cobra.Command, *appctx.App, *string) (string, error)
	}{
		"dock tool": {"201", func(cmd *cobra.Command, app *appctx.App, id *string) (string, error) {
			return getMessageBoardID(cmd, app, id, "")
		}},
		"todoset": {"202", func(cmd *cobra.Command, app *appctx.App, id *string) (string, error) {
			return ensureTodoset(cmd, app, id, "")
		}},
	}
	for name, lookup := range lookups {
		t.Run(name, func(t *testing.T) {
			cmd, app, stderr, asked := savedProjectSetup(t, "100", "local")
			projectID := "100"

			toolID, err := lookup.find(cmd, app, &projectID)
			require.NoError(t, err)
			assert.Equal(t, lookup.want, toolID)
			assert.Equal(t, []string{"100"}, *asked)
			assert.Equal(t, "200", projectID, "the caller must go on with the picked project")
			assert.Equal(t, "200", app.Config.ProjectID)
			assert.Empty(t, app.Config.TodolistID, "a saved list belongs to the missing project")
			assert.Contains(t, stderr.String(), "Using Here for this command.")
			assert.Contains(t, stderr.String(), "basecamp config project")
		})
	}
}

func TestMissingSavedProjectHintNamesWhereItIsSet(t *testing.T) {
	for source, want := range map[string]string{
		"env":     "BASECAMP_PROJECT_ID",
		"profile": `"work" profile`,
		"global":  "basecamp config project",
	} {
		cmd, app, stderr, _ := savedProjectSetup(t, "100", source)
		app.Config.ActiveProfile = "work"
		projectID := "100"
		_, err := getMessageBoardID(cmd, app, &projectID, "")
		require.NoError(t, err)
		assert.Contains(t, stderr.String(), want)
	}
}

func TestMissingProjectKeepsTheErrorWithoutPicker(t *testing.T) {
	cases := map[string]struct {
		saved, source, projectID string
		arrange                  func(*cobra.Command, *appctx.App)
	}{
		"named with --in":        {"100", "local", "100", func(cmd *cobra.Command, _ *appctx.App) { _ = cmd.Flags().Set("in", "100") }},
		"named with global flag": {"100", "flag", "100", func(_ *cobra.Command, app *appctx.App) { app.Flags.Project = "100" }},
		"another project":        {"200", "local", "100", nil},
		"picked, not saved":      {"100", "", "100", nil},
		"no picker possible": {"100", "local", "100", func(*cobra.Command, *appctx.App) {
			canPickProject = func(*appctx.App) bool { return false }
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cmd, app, stderr, asked := savedProjectSetup(t, tc.saved, tc.source)
			if tc.arrange != nil {
				tc.arrange(cmd, app)
			}
			projectID := tc.projectID

			_, err := getMessageBoardID(cmd, app, &projectID, "")
			var e *output.Error
			require.ErrorAs(t, err, &e)
			assert.Equal(t, output.CodeNotFound, e.Code)
			assert.Empty(t, *asked)
			assert.Equal(t, tc.projectID, projectID)
			assert.Empty(t, stderr.String())
		})
	}
}

// A saved project that is there but has no such tool is no reason to leave it.
func TestSavedProjectWithoutToolKeepsTheError(t *testing.T) {
	cmd, app, _, asked := savedProjectSetup(t, "200", "local")
	projectID := "200"

	_, err := getVaultID(cmd, app, &projectID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "vault")
	assert.Empty(t, *asked)
}

func TestMissingSavedProjectForgetsItsSavedTodolist(t *testing.T) {
	cmd, app, _, asked := savedProjectSetup(t, "100", "local")
	app.Names = names.NewResolver(app.SDK, nil, app.Config.AccountID)
	projectID := "100"

	todolist, err := savedTodolist(cmd, app, &projectID)
	require.NoError(t, err)
	assert.Empty(t, todolist)
	assert.Equal(t, "200", projectID)
	assert.Equal(t, []string{"100"}, *asked)
}

// The project a cloud file or Google document is created in must be the picked
// one, as its folder is.
func TestMissingSavedProjectCreatesLinksInThePickedOne(t *testing.T) {
	cmd, app, _, asked := savedProjectSetup(t, "100", "local")
	app.SDK = newDockTestApp(t, &savedProjectTransport{vault: true}).SDK
	app.Names = names.NewResolver(app.SDK, nil, app.Config.AccountID)

	projectID, bucketID, vaultID, err := linkFolder(cmd, app, "", "")
	require.NoError(t, err)
	assert.Equal(t, "200", projectID)
	assert.Equal(t, int64(200), bucketID)
	assert.Equal(t, int64(205), vaultID)
	assert.Equal(t, []string{"100"}, *asked)
}

// A chat lookup tries the ID as a Ping too. Pings being turned off settles that
// it isn't one; a lookup that failed another way leaves it unknown.
func TestMissingSavedProjectWithChatLooksPastPingsTurnedOff(t *testing.T) {
	const off = `{"error":"Pings have been disabled"}`
	cases := map[string]struct {
		status    int
		body      string
		picker    bool
		wantAsked int
		wantErr   string
	}{
		"turned off":              {403, off, true, 1, ""},
		"turned off, no picker":   {403, off, false, 0, "Pings have been disabled"},
		"refused for the account": {403, `{"error":"Nope"}`, true, 0, "Nope"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cmd, app, _, asked := savedProjectSetup(t, "100", "local")
			app.SDK = newDockTestApp(t, &savedProjectTransport{pingStatus: tc.status, pingBody: tc.body}).SDK
			canPickProject = func(*appctx.App) bool { return tc.picker }
			projectID := "100"

			chatID, err := getChatID(cmd, app, &projectID)
			assert.Len(t, *asked, tc.wantAsked)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "204", chatID)
			assert.Equal(t, "200", projectID)
		})
	}
}

func TestWormholeIsCreatedInThePickedProject(t *testing.T) {
	_, app, _, _ := savedProjectSetup(t, "100", "local")
	transport := &savedProjectTransport{}
	app.SDK = newDockTestApp(t, transport).SDK
	app.Names = names.NewResolver(app.SDK, nil, app.Config.AccountID)

	cmd := NewCardsCmd()
	cmd.SetErr(io.Discard)
	cmd.SetContext(appctx.WithApp(t.Context(), app))
	cmd.SetArgs([]string{"wormholes", "create", "--to-column", "9"})
	require.NoError(t, cmd.Execute())
	last := transport.paths[len(transport.paths)-1]
	assert.Contains(t, last, "/buckets/200/card_tables/203/wormholes")
}

// A list ID says nothing of its project, so once another project is picked the
// list has to be in that one.
func TestListIDMustBeInThePickedProject(t *testing.T) {
	for listID, wantErr := range map[string]string{"7": "is in project 300", "8": ""} {
		cmd, app, _, _ := savedProjectSetup(t, "100", "local")
		app.Names = names.NewResolver(app.SDK, nil, app.Config.AccountID)
		projectID := "100"

		resolved, err := resolveTodolistInTodoset(cmd, app, listID, &projectID, "")
		if wantErr != "" {
			require.ErrorContains(t, err, wantErr)
			assert.Empty(t, resolved)
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, listID, resolved)
	}
}

func TestTodolistGroupsForgetTheMissingProjectsSavedList(t *testing.T) {
	for _, args := range [][]string{{"list"}, {"create", "Group"}} {
		_, app, _, asked := savedProjectSetup(t, "100", "local")
		transport := &savedProjectTransport{}
		app.SDK = newDockTestApp(t, transport).SDK
		app.Names = names.NewResolver(app.SDK, nil, app.Config.AccountID)

		cmd := NewTodolistgroupsCmd()
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		cmd.SetErr(io.Discard)
		cmd.SetContext(appctx.WithApp(t.Context(), app))
		cmd.SetArgs(args)
		require.ErrorContains(t, cmd.Execute(), "--list is required")
		assert.Len(t, *asked, 1)
		assert.NotContains(t, strings.Join(transport.paths, " "), "/todolists/7")
	}
}

// Canceling ends the command: the lookups nest, and none may ask again.
func TestCanceledPickerIsNotShownAgain(t *testing.T) {
	cmd, app, _, _ := savedProjectSetup(t, "100", "local")
	shown := 0
	pickProjectReplacing = func(*cobra.Command, *appctx.App, string) (*resolve.ResolvedValue, error) {
		shown++
		return nil, output.ErrUsage("project selection canceled")
	}
	projectID := "100"

	err := withSavedProjectFallback(cmd, app, &projectID, func(projectID string) error {
		_, err := getMessageBoardID(cmd, app, &projectID, "")
		return err
	})
	require.ErrorContains(t, err, "canceled")
	assert.Equal(t, 1, shown)
}

// Sweep acts on everything it finds, so it never picks a project mid-flow.
func TestSweepNeverPicksAnotherProject(t *testing.T) {
	cmd, app, _, asked := savedProjectSetup(t, "100", "local")

	_, err := getTodosForSweep(cmd, app, "100", "", "", true)
	require.Error(t, err)
	assert.Empty(t, *asked)
}

func TestCanPickProjectRefusesMachineOutput(t *testing.T) {
	app := newDockTestApp(t, &savedProjectTransport{})
	app.Flags.JSON = true
	assert.False(t, canPickProject(app))
}
