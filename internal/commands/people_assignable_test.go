package commands

import (
	"bytes"
	"encoding/json"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

const projectAutocompletablesPath = "/99999/autocompletables/buckets/123/people.json"

func assignableRoutes() []stubRoute {
	return []stubRoute{
		projectsRoute(),
		getRoute("/99999/projects/123.json", `{"id":123,"name":"Test Project"}`),
		getRoute(projectAutocompletablesPath, `[{"value":1002,"name":"Jane Smith","type":"person"},{"value":"1002,1003","name":"Designers (2)","type":"group"}]`),
	}
}

func TestPeopleAssignableReadsTheProjectPicker(t *testing.T) {
	app, transport, out := setupPersonalFeedApp(t, assignableRoutes()...)

	require.NoError(t, executeRecordingCommand(NewPeopleCmd(), app, "assignable", "--in", "123"))

	call := transport.last(t)
	assert.Equal(t, projectAutocompletablesPath, call.Path)
	assert.Empty(t, call.Query)

	var envelope struct {
		Data    []map[string]any `json:"data"`
		Summary string           `json:"summary"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
	assert.Len(t, envelope.Data, 2)
	assert.Equal(t, "2 assignable on the project", envelope.Summary)
}

func TestPeopleAssignableFlagsNarrowTheList(t *testing.T) {
	app, transport, out := setupPersonalFeedApp(t, assignableRoutes()...)

	require.NoError(t, executeRecordingCommand(NewPeopleCmd(), app, "assignable", "--in", "123",
		"--mentionable", "--groups", "--no-agents", "--no-clients"))

	query, err := url.ParseQuery(transport.last(t).Query)
	require.NoError(t, err)
	assert.Equal(t, "true", query.Get("mentionable"))
	assert.Equal(t, "true", query.Get("include_groups"))
	assert.Equal(t, "true", query.Get("exclude_agents"))
	assert.Equal(t, "team_users", query.Get("people_scope"))

	var envelope struct {
		Summary string `json:"summary"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
	assert.Equal(t, "2 mentionable on the project", envelope.Summary)
}

func TestPeopleAssignableNeedsAProject(t *testing.T) {
	app, transport, _ := setupPersonalFeedApp(t)

	err := executeRecordingCommand(NewPeopleCmd(), app, "assignable")
	requireBookmarksUsageError(t, err)
	assert.Empty(t, transport.recorded())
}

// The picker names a person by value, not id: --ids-only prints the people's
// IDs from it, and a group, whose value lists its members, prints nothing.
func TestPeopleAssignableIDsOnlyPrintsThePeople(t *testing.T) {
	app, _, _ := setupPersonalFeedApp(t, assignableRoutes()...)
	out := &bytes.Buffer{}
	app.Output = output.New(output.Options{Format: output.FormatIDs, Writer: out})

	require.NoError(t, executeRecordingCommand(NewPeopleCmd(), app, "assignable", "--in", "123", "--groups"))

	assert.Equal(t, "1002\n", out.String())
}
