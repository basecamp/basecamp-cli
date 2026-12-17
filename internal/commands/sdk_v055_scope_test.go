package commands

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/config"
)

// Every follow-up the commands for basecamp-sdk's v0.44–v0.55 operations
// advertise names the profile and an account given with --account, so a
// command pasted into another shell acts where this one did.
func TestNewCommandsFollowUpsKeepTheScope(t *testing.T) {
	const groupMatches = `{"forkable":true,"matches":[{"id":501,"title":"Design crew"}]}`
	cases := map[string]struct {
		newCmd func() *cobra.Command
		routes []stubRoute
		args   []string
	}{
		"notifications settings": {
			newCmd: NewNotificationsCmd,
			routes: []stubRoute{notificationSettingsRoute(http.MethodGet, notificationSettingsPath, `{"state":"on"}`)},
			args:   []string{"settings"},
		},
		"pings groups": {
			newCmd: NewPingsCmd,
			routes: pingGroupsRoutes(groupMatches),
			args:   []string{"groups", "Jane", "john@example.com"},
		},
		"people assignable": {
			newCmd: NewPeopleCmd,
			routes: assignableRoutes(),
			args:   []string{"assignable", "--in", "123"},
		},
		"cards reassign": {
			newCmd: NewCardsCmd,
			routes: []stubRoute{cardAssignRoute()},
			args:   []string{"reassign", "789", "--to", "1002"},
		},
		"bubble-up show": {
			newCmd: NewBubbleUpCmd,
			routes: []stubRoute{bubbleUpStatusRoute(42, `{"bubbled":true}`)},
			args:   []string{"show", "42"},
		},
		"assignments by-project": {
			newCmd: NewAssignmentsCmd,
			routes: []stubRoute{getRoute("/99999/my/assignments/buckets.json", assignmentProjectsBody)},
			args:   []string{"by-project"},
		},
		"assignments given --overdue": {
			newCmd: NewAssignmentsCmd,
			routes: []stubRoute{getRoute("/99999/my/assignings/overdue.json", `[{"id":1}]`)},
			args:   []string{"given", "--overdue"},
		},
		"assignments completed --limit": {
			newCmd: NewAssignmentsCmd,
			routes: []stubRoute{getRoute("/99999/my/assignments/completed.json", `[{"id":1}]`)},
			args:   []string{"completed", "--limit", "1"},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			app, _, out := setupPersonalFeedApp(t, c.routes...)
			app.Flags.Hints = true
			app.Config.ActiveProfile = "staging"
			app.Config.Sources = map[string]string{"account_id": string(config.SourceFlag)}

			require.NoError(t, executeRecordingCommand(c.newCmd(), app, c.args...))

			requireScopedFollowUps(t, out.Bytes(), " --profile staging --account 99999")
		})
	}

	t.Run("todolistgroups color", func(t *testing.T) {
		server, _, _ := colorServer(t, "Todolist")
		app, buf := newRequestLevelApp(t, server.URL)
		app.Flags.Hints = true
		app.Config.ActiveProfile = "staging"

		require.NoError(t, executeCommand(NewTodolistgroupsCmd(), app, "color", "456", "blue"))

		requireScopedFollowUps(t, buf.Bytes(), " --profile staging")
		// todolistgroups show needs the project the group is in.
		assert.Contains(t, buf.String(), "basecamp todolistgroups show 456 --in 777 --profile staging")
	})
}

func requireScopedFollowUps(t *testing.T, raw []byte, suffix string) {
	t.Helper()
	var envelope struct {
		Breadcrumbs []struct {
			Cmd string `json:"cmd"`
		} `json:"breadcrumbs"`
	}
	require.NoError(t, json.Unmarshal(raw, &envelope), string(raw))
	require.NotEmpty(t, envelope.Breadcrumbs)
	for _, b := range envelope.Breadcrumbs {
		assert.True(t, strings.HasSuffix(b.Cmd, suffix), "%q should end with %q", b.Cmd, suffix)
	}
}

// A pasted URL's account is the one acted in: adopted when none is
// configured, and named in the follow-ups so they act there too.
func TestURLTakingNewCommandsAdoptTheURLAccount(t *testing.T) {
	cases := map[string]struct {
		newCmd   func() *cobra.Command
		route    stubRoute
		args     []string
		followUp string
	}{
		"cards reassign": {
			newCmd: NewCardsCmd,
			route: func() stubRoute {
				r := cardAssignRoute()
				r.path = urlAccountPath(r.path)
				return r
			}(),
			args:     []string{"reassign", "https://3.basecamp.com/0099999/buckets/89/card_tables/cards/789", "--to", "1002"},
			followUp: "basecamp cards show 789 --account 0099999",
		},
		"bubble-up show": {
			newCmd: NewBubbleUpCmd,
			route: func() stubRoute {
				r := bubbleUpStatusRoute(42, `{"bubbled":true}`)
				r.path = urlAccountPath(r.path)
				return r
			}(),
			args:     []string{"show", "https://3.basecamp.com/0099999/buckets/89/todos/42"},
			followUp: "basecamp bubble-up remove 42 --account 0099999",
		},
		"bubble-up remove": {
			newCmd: NewBubbleUpCmd,
			route: func() stubRoute {
				r := bubbleUpRoute(42, http.MethodDelete)
				r.path = urlAccountPath(r.path)
				return r
			}(),
			args:     []string{"remove", "https://3.basecamp.com/0099999/buckets/89/todos/42"},
			followUp: "basecamp bubble-up add 42 --account 0099999",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			app, transport, out := setupPersonalFeedApp(t, c.route)
			app.Flags.Hints = true
			app.Config.AccountID = ""

			require.NoError(t, executeRecordingCommand(c.newCmd(), app, c.args...))

			calls := transport.recorded()
			require.Len(t, calls, 1)
			assert.Equal(t, c.route.path, calls[0].Path)
			assert.Contains(t, followUpCmds(t, out), c.followUp)
		})
	}
}

// A URL from another account than the configured one is refused before any
// request: acting on it would reach a same-numbered item in the wrong account.
func TestURLTakingNewCommandsRefuseAnotherAccount(t *testing.T) {
	for name, args := range map[string]struct {
		newCmd func() *cobra.Command
		args   []string
	}{
		"cards reassign":   {NewCardsCmd, []string{"reassign", "https://3.basecamp.com/1234567/buckets/89/card_tables/cards/789", "--to", "1002"}},
		"bubble-up show":   {NewBubbleUpCmd, []string{"show", "https://3.basecamp.com/1234567/buckets/89/todos/42"}},
		"bubble-up add":    {NewBubbleUpCmd, []string{"add", "https://3.basecamp.com/1234567/buckets/89/todos/42"}},
		"bubble-up remove": {NewBubbleUpCmd, []string{"remove", "https://3.basecamp.com/1234567/buckets/89/todos/42"}},
	} {
		t.Run(name, func(t *testing.T) {
			app, transport, _ := setupPersonalFeedApp(t)

			err := executeRecordingCommand(args.newCmd(), app, args.args...)

			e := requireBookmarksUsageError(t, err)
			assert.Contains(t, e.Message, "does not match the configured account")
			assert.Empty(t, transport.recorded())
		})
	}
}

func followUpCmds(t *testing.T, out *bytes.Buffer) []string {
	t.Helper()
	var envelope struct {
		Breadcrumbs []struct {
			Cmd string `json:"cmd"`
		} `json:"breadcrumbs"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
	cmds := make([]string, 0, len(envelope.Breadcrumbs))
	for _, b := range envelope.Breadcrumbs {
		cmds = append(cmds, b.Cmd)
	}
	return cmds
}

// With no --in or --project, the project in .basecamp/config.json is read.
func TestPeopleAssignableReadsTheConfiguredProject(t *testing.T) {
	app, transport, _ := setupPersonalFeedApp(t, assignableRoutes()...)
	app.Config.ProjectID = "123"

	require.NoError(t, executeRecordingCommand(NewPeopleCmd(), app, "assignable"))

	assert.Equal(t, projectAutocompletablesPath, transport.last(t).Path)
}
