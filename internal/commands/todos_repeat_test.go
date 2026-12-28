package commands

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

const weeklyUntilJune = `{"frequency": "every_week", "days": [5], "hour": 0, "minute": 0, "start_date": "2027-01-08", "end_date": "2027-06-30"}`

// repeatTodoAPI holds one todo and answers a write with it repeating as saved.
type repeatTodoAPI struct {
	startsOn, dueOn string
	repeats, saved  string // repetition_schedule JSON; "" is none

	method string
	body   map[string]any
}

func (a *repeatTodoAPI) RoundTrip(req *http.Request) (*http.Response, error) {
	repeats, status := a.repeats, http.StatusOK
	if req.Method != http.MethodGet {
		a.method = req.Method
		if err := json.NewDecoder(req.Body).Decode(&a.body); err != nil {
			return nil, err
		}
		repeats = a.saved
		if req.Method == http.MethodPost {
			status = http.StatusCreated
		}
	}
	todo := map[string]any{"id": 999, "content": "Send invoices", "status": "active", "due_on": nil, "starts_on": nil}
	if a.dueOn != "" {
		todo["due_on"] = a.dueOn
	}
	if a.startsOn != "" {
		todo["starts_on"] = a.startsOn
	}
	if repeats != "" {
		todo["repetition_schedule"] = json.RawMessage(repeats)
	}
	payload, err := json.Marshal(todo)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(req.URL.Path, "/projects.json") {
		payload = []byte(`[{"id": 123, "name": "Test Project"}]`)
	} else if strings.HasSuffix(req.URL.Path, "/todolists.json") {
		payload = []byte(`[{"id": 456, "name": "Test List"}]`)
	} else if strings.Contains(req.URL.Path, "/projects/") {
		payload = []byte(`{"id": 123, "dock": [{"name": "todoset", "id": 789, "enabled": true}]}`)
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(bytes.NewReader(payload))}, nil
}

func (a *repeatTodoAPI) run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	app := setupTodoUpdateApp(t, a)
	app.Config.ProjectID, app.Config.TodolistID = "123", "456"
	var out bytes.Buffer
	app.Output = output.New(output.Options{Format: output.FormatJSON, Writer: &out})
	err := executeTodosCommand(NewTodosCmd(), app, args...)
	return out.String(), err
}

func (a *repeatTodoAPI) sentRepeat(t *testing.T) string {
	t.Helper()
	sent, err := json.Marshal(a.body["repetition_schedule_attributes"])
	require.NoError(t, err)
	return string(sent)
}

func TestTodosCreateRepeats(t *testing.T) {
	api := &repeatTodoAPI{saved: weeklyUntilJune}
	out, err := api.run(t, "create", "Send invoices", "--due", "2027-01-08", "--repeat", "every friday", "--repeat-until", "2027-06-30")
	require.NoError(t, err)
	assert.Equal(t, http.MethodPost, api.method)
	assert.JSONEq(t, `{"schedule": {"frequency": "every_week"}, "repeats_until": "2027-06-30"}`, api.sentRepeat(t))
	assert.Contains(t, out, `"repetition_schedule"`)
}

func TestTodosCreateRefusesARepeatItCannotMake(t *testing.T) {
	for name, args := range map[string][]string{
		"no due date":       {"--repeat", "every week"},
		"an end alone":      {"--due", "2027-01-08", "--repeat-until", "2027-06-30"},
		"another weekday":   {"--due", "2027-01-08", "--repeat", "every monday"},
		"an end too early":  {"--due", "2027-01-08", "--repeat", "every week", "--repeat-until", "2027-01-14"},
		"an unreadable end": {"--due", "2027-01-08", "--repeat", "every week", "--repeat-until", "someday"},
	} {
		t.Run(name, func(t *testing.T) {
			api := &repeatTodoAPI{saved: weeklyUntilJune}
			_, err := api.run(t, append([]string{"create", "Send invoices"}, args...)...)
			require.Error(t, err)
			assert.Empty(t, api.method, "nothing is written")
		})
	}
}

func TestTodosCreateReportsARepeatBasecampDropped(t *testing.T) {
	_, err := (&repeatTodoAPI{}).run(t, "create", "Send invoices", "--due", "2027-01-08", "--repeat", "every week")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Todo #999 was saved, but Basecamp did not make it repeat")
}

func TestTodosUpdateChangesHowATodoRepeats(t *testing.T) {
	const customMonth = `{"frequency": "custom_month", "days": [8], "month_interval": 3, "start_date": "2027-01-08", "end_date": null}`

	for name, tt := range map[string]struct {
		startsOn, repeats string
		args              []string
		want              string
	}{
		"makes it repeat": {"", "", []string{"--repeat", "every week"},
			`{"schedule": {"frequency": "every_week"}}`},
		"repeats from the start date": {"2027-01-04", "", []string{"--repeat", "every monday"},
			`{"schedule": {"frequency": "every_week"}}`},
		"repeats from the new due date": {"", "", []string{"--repeat", "every monday", "--due", "2027-01-11"},
			`{"schedule": {"frequency": "every_week"}}`},
		"repeats from the due date once the start is cleared": {"2027-01-04", "", []string{"--repeat", "every friday", "--no-starts-on"},
			`{"schedule": {"frequency": "every_week"}}`},
		"repeats from a new due date before the start date": {"2027-01-08", "", []string{"--repeat", "every monday", "--due", "2027-01-04"},
			`{"schedule": {"frequency": "every_week"}}`},
		"keeps the end": {"", weeklyUntilJune, []string{"--repeat", "every month"},
			`{"schedule": {"frequency": "every_day_of_month"}, "repeats_until": "2027-06-30"}`},
		"changes the end alone": {"", customMonth, []string{"--repeat-until", "2027-12-31"},
			`{"schedule": {"frequency": "custom_month", "days": [8], "month_interval": 3}, "repeats_until": "2027-12-31"}`},
		"takes the end off": {"", weeklyUntilJune, []string{"--repeat-until", ""},
			`{"schedule": {"frequency": "every_week"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			api := &repeatTodoAPI{startsOn: tt.startsOn, dueOn: "2027-01-08", repeats: tt.repeats, saved: weeklyUntilJune}
			_, err := api.run(t, append([]string{"update", "999"}, tt.args...)...)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, api.sentRepeat(t))
		})
	}
}

func TestTodosUpdateStopsATodoRepeating(t *testing.T) {
	for _, args := range [][]string{{"--no-repeat"}, {"--repeat", ""}} {
		api := &repeatTodoAPI{dueOn: "2027-01-08", repeats: weeklyUntilJune}
		_, err := api.run(t, append([]string{"update", "999"}, args...)...)
		require.NoError(t, err)
		assert.JSONEq(t, `{"schedule": {"frequency": ""}}`, api.sentRepeat(t))
	}
}

// Basecamp keeps a schedule an update leaves out, so one that isn't about
// repeating must not mention it.
func TestTodosUpdateLeavesTheRepeatAlone(t *testing.T) {
	for _, args := range [][]string{{"--title", "Send the invoices"}, {"--description", "New notes"}, {"--due", "2027-01-15"}} {
		api := &repeatTodoAPI{dueOn: "2027-01-08", repeats: weeklyUntilJune, saved: weeklyUntilJune}
		out, err := api.run(t, append([]string{"update", "999"}, args...)...)
		require.NoError(t, err)
		assert.Equal(t, http.MethodPut, api.method)
		assert.NotContains(t, api.body, "repetition_schedule_attributes")
		assert.NotContains(t, out, "no longer repeats")
	}
}

func TestTodosUpdateSaysWhenNewDatesEndTheRepeat(t *testing.T) {
	api := &repeatTodoAPI{dueOn: "2027-01-08", repeats: weeklyUntilJune}
	out, err := api.run(t, "update", "999", "--due", "2027-08-06")
	require.NoError(t, err)
	assert.Contains(t, out, "This todo no longer repeats")
}

func TestTodosUpdateRefusesARepeatItCannotMake(t *testing.T) {
	for name, tt := range map[string]struct {
		dueOn string
		args  []string
	}{
		"no date":            {"", []string{"--repeat", "every week"}},
		"nothing to end":     {"2027-01-08", []string{"--repeat-until", "2027-06-30"}},
		"both ways":          {"2027-01-08", []string{"--repeat", "every week", "--no-repeat"}},
		"stopped and ended":  {"2027-01-08", []string{"--repeat", "", "--repeat-until", "2027-06-30"}},
		"dates cleared":      {"2027-01-08", []string{"--repeat", "every week", "--no-due"}},
		"an unreadable rule": {"2027-01-08", []string{"--repeat", "now and then"}},
	} {
		t.Run(name, func(t *testing.T) {
			api := &repeatTodoAPI{dueOn: tt.dueOn, saved: weeklyUntilJune}
			_, err := api.run(t, append([]string{"update", "999"}, tt.args...)...)
			require.Error(t, err)
			assert.Empty(t, api.method, "nothing is written")
		})
	}
}
