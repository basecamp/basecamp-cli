package commands

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

const stackJSON = `{"id": 789, "name": "Client work", "type": "Stack", "bucket_ids": [1, 2], "projects": [{"id": 1, "name": "Acme Site"}, {"id": 2, "name": "Acme App"}]}`

// stacksServer answers the stack routes and the project list names resolve
// against, and records each request as "METHOD path body".
func stacksServer(t *testing.T, calls *[]string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		call := r.Method + " " + r.URL.Path
		if len(body) > 0 {
			call += " " + string(body)
		}
		*calls = append(*calls, call)

		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/99999/projects.json":
			_, _ = w.Write([]byte(`[{"id": 1, "name": "Acme Site"}, {"id": 2, "name": "Acme App"}]`))
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(stackJSON))
		case r.URL.Path == "/99999/stacks.json":
			_, _ = w.Write([]byte("[" + stackJSON + "]"))
		default:
			_, _ = w.Write([]byte(stackJSON))
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestStacksCallTheirRoutes(t *testing.T) {
	for _, tc := range []struct {
		name, summary string
		args, calls   []string
	}{
		{"list", "1 stack", []string{"list"}, []string{"GET /99999/stacks.json"}},
		{"show", "Client work: 2 projects", []string{"show", "789"}, []string{"GET /99999/stacks/789.json"}},
		{"show by URL", "Client work: 2 projects", []string{"show", "https://3.basecamp.com/0099999/stacks/789"}, []string{"GET /99999/stacks/789.json"}},
		{"update", "Renamed stack #789: Client work", []string{"update", "789", "Client work"}, []string{`PUT /99999/stacks/789.json {"name":"Client work"}`}},
		{"delete", "Deleted stack #789", []string{"delete", "789", "--force"}, []string{"DELETE /99999/stacks/789.json"}},
		{"create empty", "Created stack #789: Client work (2 projects)", []string{"create", "Client work"}, []string{`POST /99999/stacks.json {"name":"Client work"}`}},
		{
			"create with projects by ID, URL and name, once each", "Created stack #789: Client work (2 projects)",
			[]string{"create", "Client work", "--projects", "2, https://3.basecamp.com/0099999/projects/1", "--projects", "Acme App"},
			[]string{"GET /99999/projects.json", `POST /99999/stacks.json {"name":"Client work","project_ids":[2,1]}`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			app, buf := newRequestLevelApp(t, stacksServer(t, &calls))

			require.NoError(t, executeCommand(NewStacksCmd(), app, tc.args...))

			assert.Equal(t, tc.calls, calls)
			var env struct {
				Summary string `json:"summary"`
			}
			require.NoError(t, json.Unmarshal(buf.Bytes(), &env), buf.String())
			assert.Equal(t, tc.summary, env.Summary)
		})
	}
}

func TestStacksRefuseBeforeAnyRequest(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		args       []string
	}{
		{"delete without --force", "--force", []string{"delete", "789"}},
		{"delete a project's URL", "not a stack's URL", []string{"delete", "https://3.basecamp.com/0099999/projects/1", "--force"}},
		{"show another account's URL", "does not match the configured account", []string{"show", "https://3.basecamp.com/1234567/stacks/789"}},
		{"delete another account's URL", "does not match the configured account", []string{"delete", "https://3.basecamp.com/1234567/stacks/789", "--force"}},
		{"show another site's URL", "untrusted host", []string{"show", "https://example.com/0099999/stacks/789"}},
		{"create with another account's project", "does not match the configured account", []string{"create", "Client work", "--projects", "https://3.basecamp.com/1234567/projects/1"}},
		{"create with a URL of no project", "does not name a project", []string{"create", "Client work", "--projects", "https://3.basecamp.com/0099999/stacks/789"}},
		{"show a name", "not a stack ID or URL", []string{"show", "Client work"}},
		{"update without a name", "<name> required", []string{"update", "789"}},
		{"update with a blank name", "<name> required", []string{"update", "789", " "}},
		{"create without a name", "<name> required", []string{"create"}},
		{"create with an empty project", "--projects has an empty value", []string{"create", "Client work", "--projects", "1,"}},
		{"create with an empty --projects", "--projects has an empty value", []string{"create", "Client work", "--projects", "1", "--projects", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			app, _ := newRequestLevelApp(t, stacksServer(t, &calls))
			app.Flags.JSON = true

			err := executeCommand(NewStacksCmd(), app, tc.args...)

			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, output.CodeUsage, output.AsError(err).Code)
			assert.Empty(t, calls)
		})
	}
}

func TestStacksCreateRefusesTheProjectFlag(t *testing.T) {
	var calls []string
	app, _ := newRequestLevelApp(t, stacksServer(t, &calls))
	cmd := NewStacksCmd()
	cmd.PersistentFlags().String("in", "", "")

	err := executeCommand(cmd, app, "create", "Client work", "--in", "1")

	require.ErrorContains(t, err, "takes --projects")
	assert.Empty(t, calls)
}

func TestStacksCreateExplainsAProjectItCannotFile(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	app, _ := newRequestLevelApp(t, server.URL)

	err := executeCommand(NewStacksCmd(), app, "create", "Client work", "--projects", "1,2")

	require.ErrorContains(t, err, "No stack was created")
	assert.Equal(t, output.CodeNotFound, output.AsError(err).Code)
}

func TestStacksShowNamesItsProjects(t *testing.T) {
	var calls []string
	app, buf := newRequestLevelApp(t, stacksServer(t, &calls))
	app.Output = output.New(output.Options{Format: output.FormatMarkdown, Writer: buf})

	require.NoError(t, executeCommand(NewStacksCmd(), app, "show", "789"))

	assert.Contains(t, buf.String(), "- **Projects:** Acme Site, Acme App\n")
}

func TestStacksAdoptTheURLAccount(t *testing.T) {
	for _, args := range [][]string{
		{"show", "https://3.basecamp.com/1234567/stacks/789"},
		{"create", "Client work", "--projects", "https://3.basecamp.com/1234567/projects/1"},
	} {
		t.Run(args[0], func(t *testing.T) {
			var calls []string
			app, _ := newRequestLevelApp(t, stacksServer(t, &calls))
			app.Config.AccountID = ""

			require.NoError(t, executeCommand(NewStacksCmd(), app, args...))

			require.Len(t, calls, 1)
			assert.Contains(t, calls[0], " /1234567/stacks")
		})
	}
}

func TestStacksCreateSaysHowToNameAProjectNotJoined(t *testing.T) {
	var calls []string
	app, _ := newRequestLevelApp(t, stacksServer(t, &calls))

	err := executeCommand(NewStacksCmd(), app, "create", "Client work", "--projects", "Open House")

	require.ErrorContains(t, err, "Open House")
	assert.Contains(t, output.AsError(err).Hint, "basecamp projects directory")
	assert.Equal(t, []string{"GET /99999/projects.json"}, calls)
}
