package commands

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

const pingGroupMatchesPath = "/99999/my/sidebar/circles/group_matches.json"

func pingGroupsRoutes(matches string) []stubRoute {
	return []stubRoute{
		getRoute("/99999/circles/people.json", pingablePeople),
		getRoute("/99999/projects.json", `[]`),
		getRoute(pingGroupMatchesPath, matches),
	}
}

type pingGroupsEnvelope struct {
	Data struct {
		Forkable bool `json:"forkable"`
		Matches  []struct {
			ID int64 `json:"id"`
		} `json:"matches"`
	} `json:"data"`
	Summary     string `json:"summary"`
	Breadcrumbs []struct {
		Cmd string `json:"cmd"`
	} `json:"breadcrumbs"`
}

func TestPingsGroupsAsksForThePeopleNamed(t *testing.T) {
	app, transport, out := setupPersonalFeedApp(t, pingGroupsRoutes(`{"forkable":true,"matches":[`+
		pingJSON(501, 701, "Design crew", true)+`]}`)...)
	app.Flags.Hints = true

	require.NoError(t, executeRecordingCommand(NewPingsCmd(), app, "groups", "Jane", "john@example.com"))

	call := transport.last(t)
	assert.Equal(t, pingGroupMatchesPath, call.Path)
	assert.Contains(t, call.Query, "1002")
	assert.Contains(t, call.Query, "1003")

	var envelope pingGroupsEnvelope
	require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
	assert.True(t, envelope.Data.Forkable)
	require.Len(t, envelope.Data.Matches, 1)
	assert.Equal(t, int64(501), envelope.Data.Matches[0].ID)
	assert.Equal(t, "1 group ping(s) with these people, besides the one with exactly them", envelope.Summary)
	require.Len(t, envelope.Breadcrumbs, 2)
	assert.Equal(t, "basecamp pings start 1002 1003", envelope.Breadcrumbs[0].Cmd)
	assert.Equal(t, "basecamp pings show 501", envelope.Breadcrumbs[1].Cmd)
}

func TestPingsGroupsWithNoMatches(t *testing.T) {
	app, _, out := setupPersonalFeedApp(t, pingGroupsRoutes(`{"forkable":false,"matches":[]}`)...)
	app.Flags.Hints = true

	require.NoError(t, executeRecordingCommand(NewPingsCmd(), app, "groups", "Jane", "John"))

	var envelope pingGroupsEnvelope
	require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
	assert.Equal(t, "0 group ping(s) with these people", envelope.Summary)
	assert.Empty(t, envelope.Breadcrumbs)
}

// One person, however many ways they are named, is a direct ping, not a group.
func TestPingsGroupsNeedsTwoPeople(t *testing.T) {
	app, transport, _ := setupPersonalFeedApp(t, pingGroupsRoutes(`{"forkable":false,"matches":[]}`)...)

	err := executeRecordingCommand(NewPingsCmd(), app, "groups", "Jane", "jane@example.com")
	requireBookmarksUsageError(t, err)
	for _, call := range transport.recorded() {
		assert.NotEqual(t, http.MethodGet+" "+pingGroupMatchesPath, call.Method+" "+call.Path)
	}

	require.Error(t, executeRecordingCommand(NewPingsCmd(), app, "groups", "Jane"))
}

// --ids-only prints the matches' IDs and --count counts them, none included.
func TestPingsGroupsIDsAndCountReadTheMatches(t *testing.T) {
	for _, tc := range []struct {
		format  output.Format
		matches string
		want    string
	}{
		{output.FormatIDs, pingJSON(501, 701, "Design crew", true) + "," + pingJSON(502, 702, "Launch", true), "501\n502\n"},
		{output.FormatCount, pingJSON(501, 701, "Design crew", true) + "," + pingJSON(502, 702, "Launch", true), "2\n"},
		{output.FormatCount, "", "0\n"},
		{output.FormatIDs, "", ""},
	} {
		t.Run(fmt.Sprintf("%v %q", tc.format, tc.want), func(t *testing.T) {
			app, _, _ := setupPersonalFeedApp(t, pingGroupsRoutes(`{"forkable":false,"matches":[`+tc.matches+`]}`)...)
			out := &bytes.Buffer{}
			app.Output = output.New(output.Options{Format: tc.format, Writer: out})

			require.NoError(t, executeRecordingCommand(NewPingsCmd(), app, "groups", "Jane", "John"))

			assert.Equal(t, tc.want, out.String())
		})
	}
}
