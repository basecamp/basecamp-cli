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

// projectSettingsTransport serves one project: before until a write, after
// from then on. It keeps the body of the write.
type projectSettingsTransport struct {
	before, after, me string
	failRefetch       bool
	body              map[string]any
	requests          []string
}

func (t *projectSettingsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	header := http.Header{"Content-Type": []string{"application/json"}}
	t.requests = append(t.requests, req.Method)
	switch {
	case strings.Contains(req.URL.Path, "/my/profile"):
		if t.me == "" {
			return jsonResponse(http.StatusForbidden, `{}`, header), nil
		}
		return jsonResponse(http.StatusOK, t.me, header), nil
	case req.Method == http.MethodGet && t.body == nil:
		return jsonResponse(http.StatusOK, t.before, header), nil
	case req.Method == http.MethodGet && t.failRefetch:
		return jsonResponse(http.StatusBadRequest, `{"error":"boom"}`, header), nil
	case req.Method == http.MethodGet:
		return jsonResponse(http.StatusOK, t.after, header), nil
	}
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &t.body); err != nil {
		return nil, err
	}
	status := http.StatusOK
	if req.Method == http.MethodPost {
		status = http.StatusCreated
	}
	return jsonResponse(status, t.after, header), nil
}

const (
	projectInviteOnly = `{"id":123,"name":"Plan","all_access":false}`
	projectOpen       = `{"id":123,"name":"Plan","all_access":true}`
	projectDated      = `{"id":123,"name":"Plan","all_access":false,"start_date":"2027-02-01","end_date":"2027-03-31"}`
	adminPerson       = `{"id":1,"name":"Admin","admin":true}`
	memberPerson      = `{"id":2,"name":"Member","admin":false,"employee":true}`
	outsidePerson     = `{"id":3,"name":"Vendor","admin":false,"employee":false}`
	agentPerson       = `{"id":4,"name":"Agent","admin":false,"employee":false,"personable_type":"Agent"}`
)

func TestProjectsUpdateSendsOnlyTheSettingsGiven(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		before string
		want   map[string]any
	}{
		{"name", []string{"--name", "New"}, projectOpen, map[string]any{"name": "New"}},
		{"description", []string{"--description", "D"}, projectOpen, map[string]any{"name": "Plan", "description": "D"}},
		{"color", []string{"--color", "blue"}, projectOpen, map[string]any{"name": "Plan", "color": "blue"}},
		{"color auto", []string{"--color", "auto"}, projectOpen, map[string]any{"name": "Plan", "color": ""}},
		{"timesheet off", []string{"--timesheet", "off"}, projectOpen, map[string]any{"name": "Plan", "timesheet_enabled": false}},
		{"admissions", []string{"--admissions", "employee"}, projectOpen, map[string]any{"name": "Plan", "admissions": "employee"}},
		{"both dates", []string{"--name", "New", "--start-date", "2027-01-04", "--end-date", "2027-01-05"}, projectInviteOnly,
			map[string]any{"name": "New", "schedule_attributes": map[string]any{"start_date": "2027-01-04", "end_date": "2027-01-05"}}},
		{"end date alone keeps the start", []string{"--name", "New", "--end-date", "2027-04-15"}, projectDated,
			map[string]any{"name": "New", "schedule_attributes": map[string]any{"start_date": "2027-02-01", "end_date": "2027-04-15"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := &projectSettingsTransport{before: tc.before, after: tc.before, me: adminPerson}
			app, _ := setupProjectsMockApp(t, transport)

			require.NoError(t, executeCommand(NewProjectsCmd(), app, append([]string{"update", "123"}, tc.args...)...))
			assert.Equal(t, tc.want, transport.body)
		})
	}
}

func TestProjectsCreateSendsSettings(t *testing.T) {
	transport := &projectSettingsTransport{after: `{"id":123,"name":"Plan","timesheet_enabled":true}`}
	app, _ := setupProjectsMockApp(t, transport)
	require.NoError(t, executeCommand(NewProjectsCmd(), app, "create", "Plan", "--admissions", "team", "--color", "red", "--timesheet", "on"))
	assert.Equal(t, map[string]any{"name": "Plan", "admissions": "team", "color": "red", "timesheet_enabled": true}, transport.body)

	transport = &projectSettingsTransport{after: projectInviteOnly}
	app, _ = setupProjectsMockApp(t, transport)
	require.NoError(t, executeCommand(NewProjectsCmd(), app, "create", "Plan"))
	assert.Equal(t, map[string]any{"name": "Plan"}, transport.body)
}

func TestProjectSettingsRefusedBeforeAnyRequest(t *testing.T) {
	for _, args := range [][]string{
		{"create", "Plan", "--admissions", "everyone"},
		{"create", "Plan", "--admissions", ""},
		{"update", "123", "--admissions", ""},
		{"update", "123", "--color", "chartreuse"},
		{"update", "123", "--color", ""},
		{"update", "123", "--timesheet", "yes"},
		{"update", "123", "--start-date", ""},
		{"update", "123", "--end-date", "someday"},
		{"update", "123", "--start-date", "2027-03-01", "--end-date", "2027-02-01"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			transport := &projectSettingsTransport{before: projectDated, after: projectDated}
			app, out := setupProjectsMockApp(t, transport)

			err := executeCommand(NewProjectsCmd(), app, args...)
			require.Error(t, err)
			require.NoError(t, app.Err(err))
			var envelope struct{ Error, Code string }
			require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
			assert.Equal(t, output.CodeUsage, envelope.Code)
			assert.NotEmpty(t, envelope.Error)
			assert.Empty(t, transport.requests)
		})
	}
}

func TestProjectsUpdateRefusesADateItCannotComplete(t *testing.T) {
	for _, tc := range []struct{ name, before, date string }{
		{"no dates yet", projectInviteOnly, "2027-02-01"},
		{"after the end it keeps", projectDated, "2027-05-01"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := &projectSettingsTransport{before: tc.before}
			app, _ := setupProjectsMockApp(t, transport)

			err := executeCommand(NewProjectsCmd(), app, "update", "123", "--start-date", tc.date)
			require.Error(t, err)
			assert.Equal(t, output.CodeUsage, output.AsError(err).Code)
			assert.Nil(t, transport.body, "nothing was written")
		})
	}
}

// Basecamp answers success when it ignores an admissions change, so a project
// someone meant to close must never be reported as closed on that alone.
func TestProjectsUpdateChecksTheAdmissionsChange(t *testing.T) {
	const noAnswer = `{"id":123,"name":"Plan"}`
	for _, tc := range []struct {
		name, want, before, after, me string
		fails, warns                  bool
	}{
		{"closed", "invite", projectOpen, projectInviteOnly, memberPerson, false, false},
		{"opened", "team", projectInviteOnly, projectOpen, memberPerson, false, false},
		{"close ignored", "invite", projectOpen, projectOpen, memberPerson, true, false},
		{"open ignored", "team", projectInviteOnly, projectInviteOnly, memberPerson, true, false},
		{"open to employees ignored", "employee", projectInviteOnly, projectInviteOnly, memberPerson, true, false},
		{"open to employees ignored from an agent", "employee", projectInviteOnly, projectInviteOnly, agentPerson, true, false},
		{"opened to employees by an outside creator", "employee", projectInviteOnly, projectInviteOnly, outsidePerson, false, true},
		{"narrowed to employees by an outside creator", "employee", projectOpen, projectInviteOnly, outsidePerson, false, false},
		{"narrowed by an admin", "employee", projectOpen, projectOpen, adminPerson, false, false},
		{"narrowed by a member", "employee", projectOpen, projectOpen, memberPerson, false, true},
		{"already closed, for a member", "invite", projectInviteOnly, projectInviteOnly, memberPerson, false, true},
		{"opened to a group the admin isn't in", "employee", projectInviteOnly, projectInviteOnly, adminPerson, false, false},
		{"profile unreadable", "team", projectInviteOnly, projectInviteOnly, "", false, true},
		{"no all_access", "invite", noAnswer, noAnswer, memberPerson, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := &projectSettingsTransport{before: tc.before, after: tc.after, me: tc.me}
			app, out := setupProjectsMockApp(t, transport)

			err := executeCommand(NewProjectsCmd(), app, "update", "123", "--name", "Plan", "--admissions", tc.want)
			assert.Equal(t, tc.want, transport.body["admissions"])
			if tc.fails {
				require.Error(t, err)
				assert.Equal(t, output.CodeForbidden, output.AsError(err).Code)
				return
			}
			require.NoError(t, err)
			var envelope projectUpdateEnvelope
			require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
			if tc.warns {
				assert.Contains(t, envelope.Notice, "Couldn't confirm who can join")
			} else {
				assert.Empty(t, envelope.Notice)
			}
		})
	}
}

func TestProjectsWarnWhenTheTimesheetIsIgnored(t *testing.T) {
	for _, args := range [][]string{
		{"create", "Plan", "--timesheet", "on"},
		{"update", "123", "--timesheet", "on"},
	} {
		transport := &projectSettingsTransport{before: projectInviteOnly, after: projectInviteOnly}
		app, out := setupProjectsMockApp(t, transport)
		require.NoError(t, executeCommand(NewProjectsCmd(), app, args...))

		var envelope projectUpdateEnvelope
		require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
		assert.Equal(t, int64(123), envelope.Data.ID)
		assert.Contains(t, envelope.Notice, "ignored the timesheet setting")
	}
}

func TestProjectsUpdateSaysEverythingBasecampIgnored(t *testing.T) {
	transport := &projectSettingsTransport{before: projectOpen, after: projectOpen, me: memberPerson}
	app, _ := setupProjectsMockApp(t, transport)

	err := executeCommand(NewProjectsCmd(), app, "update", "123", "--admissions", "invite", "--timesheet", "on")
	require.Error(t, err)
	assert.Contains(t, output.AsError(err).Message, "Basecamp ignored --admissions")
	assert.Contains(t, output.AsError(err).Hint, "ignored the timesheet setting")
}

// The update's answer can still show the project as it was.
func TestProjectsUpdateDoesNotJudgeSettingsByTheUpdatesAnswer(t *testing.T) {
	transport := &projectSettingsTransport{before: projectOpen, after: projectOpen, me: memberPerson, failRefetch: true}
	app, out := setupProjectsMockApp(t, transport)
	require.NoError(t, executeCommand(NewProjectsCmd(), app, "update", "123", "--admissions", "invite", "--timesheet", "on"))

	var envelope projectUpdateEnvelope
	require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
	assert.Contains(t, envelope.Notice, "fetching the latest project state failed")
	assert.Contains(t, envelope.Notice, "Couldn't confirm who can join")
	assert.NotContains(t, envelope.Notice, "ignored the timesheet setting")
}
