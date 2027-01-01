package commands

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

// weeklyOccurrenceJSON is 4 June 2027, a Friday, of weekly event 789: 09:00 in
// Chicago, with everything a change has to send back.
const weeklyOccurrenceJSON = `{"id": 1001, "status": "active", "type": "Schedule::Entry::Occurrence", "summary": "Standup",
	"starts_at": "2027-06-04T14:00:00Z", "ends_at": "2027-06-04T14:30:00Z", "all_day": false,
	"description": "<div>Agenda</div>", "join_url": "https://meet.example.com/x", "url": "https://3.basecampapi.com/api", "highlighted": true,
	"participants": [{"id": 11, "name": "Ann"}, {"id": 12, "name": "Bo"}],
	"recurrence_schedule": {"frequency": "every_week", "days": [5], "hour": 9, "minute": 0, "start_date": "2027-05-07", "end_date": "2027-12-31"},
	"bucket": {"id": 123, "name": "Source", "type": "Project"},
	"parent": {"id": 789, "type": "Schedule::Entry", "title": "Standup"}}`

// lateOccurrenceJSON starts at 20:00 on Friday 4 June in Chicago, which is
// Saturday in UTC, on the first Friday of every month.
const lateOccurrenceJSON = `{"id": 1002, "type": "Schedule::Entry::Occurrence", "summary": "Late", "all_day": false,
	"starts_at": "2027-06-05T01:00:00Z", "ends_at": "2027-06-05T02:00:00Z",
	"recurrence_schedule": {"frequency": "every_month", "days": [5], "week_instance": 1, "hour": 20, "minute": 0, "start_date": "2027-05-07", "end_date": null},
	"bucket": {"id": 123, "name": "Source"}, "parent": {"id": 789, "type": "Schedule::Entry"}}`

const allDayOccurrenceJSON = `{"id": 1003, "type": "Schedule::Entry::Occurrence", "summary": "Payday", "all_day": true,
	"starts_at": "2027-06-04", "ends_at": "2027-06-04",
	"recurrence_schedule": {"frequency": "custom_month", "days": [4], "month_interval": 2, "hour": 0, "minute": 0, "start_date": "2027-04-04"},
	"bucket": {"id": 123, "name": "Source"}, "parent": {"id": 789, "type": "Schedule::Entry"}}`

// occurrenceChangeAPI serves one date of event 789 and records what changes it.
type occurrenceChangeAPI struct {
	read   string
	status int
	answer string
	// subscribers are who is subscribed to event 789 and the date read, a page
	// of two at a time, unless the date has its own in onDate; unreadable and
	// unwritable make a request for them fail.
	subscribers, onDate    []int64
	unreadable, unwritable bool
	// first answers a read of the changed event's first date; empty is a 404.
	first string

	puts       []map[string]any
	subscribed []string
}

func (a *occurrenceChangeAPI) RoundTrip(req *http.Request) (*http.Response, error) {
	status, body := http.StatusNotFound, `{"error": "not found"}`
	if strings.HasPrefix(req.URL.Path, "/99999/schedule_entries/789/occurrences/2027-06-04") {
		status, body = http.StatusOK, a.read
		if req.Method == http.MethodPut {
			sent := map[string]any{}
			if err := json.NewDecoder(req.Body).Decode(&sent); err != nil {
				return nil, err
			}
			a.puts = append(a.puts, sent)
			status, body = a.status, a.answer
		}
	}
	if strings.HasPrefix(req.URL.Path, "/99999/schedule_entries/2000/occurrences/2027-06-07") && a.first != "" {
		status, body = http.StatusOK, a.first
	}
	if recording, ok := strings.CutSuffix(strings.TrimPrefix(req.URL.Path, "/99999/recordings/"), "/subscription.json"); ok {
		switch {
		case req.Method == http.MethodPut && a.unwritable, req.Method == http.MethodGet && a.unreadable:
			status, body = http.StatusForbidden, `{"error": "no"}`
		case req.Method == http.MethodPut:
			sent, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			a.subscribed = append(a.subscribed, recording+" "+strings.TrimSpace(string(sent)))
			status, body = http.StatusOK, `{"count": 0, "subscribers": []}`
		default:
			page, _ := strconv.Atoi(req.URL.Query().Get("page"))
			subscribers := a.subscribers
			if recording == "1001" && a.onDate != nil {
				subscribers = a.onDate
			}
			start := min(max(page-1, 0)*2, len(subscribers))
			var people []string
			for _, id := range subscribers[start:min(start+2, len(subscribers))] {
				people = append(people, fmt.Sprintf(`{"id": %d, "name": "P"}`, id))
			}
			status, body = http.StatusOK, fmt.Sprintf(`{"count": %d, "subscribers": [%s]}`, len(subscribers), strings.Join(people, ","))
		}
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func changeOccurrence(t *testing.T, api *occurrenceChangeAPI, args ...string) (string, error) {
	t.Helper()
	if api.status == 0 {
		api.status = http.StatusOK
	}
	if api.answer == "" {
		api.answer = `{"id": 2000, "type": "Schedule::Entry", "summary": "Standup", "recurrence_schedule": {"frequency": "every_week", "start_date": "2027-06-07"}, "bucket": {"id": 123, "name": "Source"}, "parent": {"id": 55, "type": "Schedule"}}`
	}
	app, out := setupMessagesMockApp(t, api)
	err := executeMessagesCommand(NewScheduleCmd(), app, append([]string{"update"}, args...)...)
	return out.String(), err
}

func TestScheduleUpdateOneDateSendsBackWhatItDoesNotChange(t *testing.T) {
	for name, args := range map[string][]string{
		"by flag":         {"789", "--date", "2027-06-04"},
		"by compact date": {"789", "--occurrence", "20270604"},
		"by URL":          {"https://3.basecamp.com/0099999/buckets/123/schedule_entries/789/occurrences/20270604"},
	} {
		t.Run(name, func(t *testing.T) {
			api := &occurrenceChangeAPI{read: weeklyOccurrenceJSON}
			out, err := changeOccurrence(t, api, append(args, "--summary", "Longer standup", "--ends-at", "2027-06-04T10:00:00-05:00")...)
			require.NoError(t, err)
			assert.Equal(t, []map[string]any{{
				"summary": "Longer standup", "starts_at": "2027-06-04T14:00:00Z", "ends_at": "2027-06-04T10:00:00-05:00",
				"description": "<div>Agenda</div>", "url": "https://meet.example.com/x", "highlighted": true,
				"participant_ids": []any{float64(11), float64(12)},
			}}, api.puts)
			assert.Contains(t, occurrenceNotice(t, out), "now an event of its own, #2000")
		})
	}
}

func TestScheduleUpdateFutureKeepsOrChangesTheRepeating(t *testing.T) {
	for name, tt := range map[string]struct {
		read  string
		args  []string
		want  map[string]any
		until any
	}{
		"kept": {weeklyOccurrenceJSON, []string{"--summary", "X"},
			map[string]any{"frequency": "every_week"}, "2027-12-31"},
		"moved to another weekday": {weeklyOccurrenceJSON, []string{"--starts-at", "2027-06-07T09:00:00-05:00", "--ends-at", "2027-06-07T09:30:00-05:00"},
			map[string]any{"frequency": "every_week"}, "2027-12-31"},
		"new pattern": {weeklyOccurrenceJSON, []string{"--repeat", "every other week"},
			map[string]any{"frequency": "every_other_week"}, "2027-12-31"},
		"new end": {weeklyOccurrenceJSON, []string{"--repeat-until", "2027-07-31"},
			map[string]any{"frequency": "every_week"}, "2027-07-31"},
		"the event's own day, not UTC's": {lateOccurrenceJSON, []string{"--repeat", "every month on the first Friday"},
			map[string]any{"frequency": "every_month", "week_instance": float64(1)}, nil},
		"all day": {allDayOccurrenceJSON, []string{"--summary", "X"},
			map[string]any{"frequency": "custom_month", "month_interval": float64(2), "days": []any{float64(4)}}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			api := &occurrenceChangeAPI{read: tt.read}
			_, err := changeOccurrence(t, api, append([]string{"789", "--date", "2027-06-04", "--future"}, tt.args...)...)
			require.NoError(t, err)
			require.Len(t, api.puts, 1)
			assert.Equal(t, true, api.puts[0]["apply_edits_to_future"])
			assert.Equal(t, tt.want, api.puts[0]["recurrence_schedule"])
			assert.Equal(t, tt.until, api.puts[0]["recurs_until"])
		})
	}
}

func TestScheduleUpdateOccurrenceRefusesBeforeItChangesAnything(t *testing.T) {
	on := []string{"789", "--date", "2027-06-04"}
	future := []string{"789", "--date", "2027-06-04", "--future"}
	for name, tt := range map[string]struct {
		read    string
		args    []string
		message string
	}{
		"a zone for an all-day event": {allDayOccurrenceJSON, append(on[:3:3], "--future", "--summary", "X", "--time-zone", "America/Chicago"), "--time-zone doesn't apply to an all-day event"},
		"future without a date":       {"", []string{"789", "--future", "--summary", "X"}, "--future needs a date"},
		"repeat without future":       {"", append(on[:3:3], "--repeat", "every week"), "--repeat needs --future"},
		"bad date":                    {"", []string{"789", "--date", "whenever", "--summary", "X"}, "Invalid --date"},
		"notify":                      {"", append(on[:3:3], "--notify", "--summary", "X"), "--notify doesn't apply"},
		"no such date":                {"", []string{"789", "--date", "2027-06-05", "--summary", "X"}, "No date 2027-06-05 in schedule entry #789"},
		"doesn't repeat":              {movedEntryJSON, append(on[:3:3], "--summary", "X"), "Schedule entry #789 doesn't repeat"},
		"start after the end":         {weeklyOccurrenceJSON, append(on[:3:3], "--starts-at", "2027-06-04T15:00:00Z"), "before it starts"},
		"all-day without its dates":   {weeklyOccurrenceJSON, append(on[:3:3], "--all-day"), "--all-day needs --starts-at and --ends-at"},
		"dates on a timed event":      {weeklyOccurrenceJSON, append(on[:3:3], "--starts-at", "2027-06-04", "--ends-at", "2027-06-04"), "needs times"},
		"a day it doesn't repeat on": {allDayOccurrenceJSON, append(future[:4:4], "--starts-at", "2027-06-05", "--ends-at", "2027-06-05"),
			"doesn't repeat on Saturday, 2027-06-05"},
		"past its last date": {weeklyOccurrenceJSON, append(future[:4:4], "--repeat-until", "2027-06-01"), "after the last date"},
	} {
		t.Run(name, func(t *testing.T) {
			api := &occurrenceChangeAPI{read: tt.read}
			_, err := changeOccurrence(t, api, tt.args...)
			require.Error(t, err)
			assert.Contains(t, output.AsError(err).Message, tt.message)
			assert.Empty(t, api.puts)
		})
	}
}

func TestScheduleUpdateOccurrenceRefusesAURLOfAnotherDate(t *testing.T) {
	const url = "https://3.basecamp.com/0099999/buckets/123/schedule_entries/789/occurrences/20270604"
	api := &occurrenceChangeAPI{read: weeklyOccurrenceJSON}
	_, err := changeOccurrence(t, api, url, "--date", "2027-06-11", "--summary", "X")
	require.Error(t, err)
	assert.Contains(t, output.AsError(err).Message, "The URL names another date")
	assert.Empty(t, api.puts)

	_, err = changeOccurrence(t, api, url, "--date", "2027-06-04", "--summary", "X")
	require.NoError(t, err)
	assert.Len(t, api.puts, 1)
}

func occurrenceNotice(t *testing.T, out string) string {
	t.Helper()
	var envelope struct {
		Notice string `json:"notice"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &envelope), "output: %s", out)
	return envelope.Notice
}

// Basecamp leaves only the participants subscribed after a change to every
// later date. Someone taken off the participants goes with that, as asked.
func TestScheduleUpdateFutureKeepsTheOtherSubscribers(t *testing.T) {
	future := []string{"789", "--date", "2027-06-04", "--future", "--summary", "X", "--participants", "11,13"}
	subscribers := []int64{11, 12, 13, 21, 22}

	// The date has the ID it got from the change, which 1001 may no longer be.
	const first = `{"id": 1500, "type": "Schedule::Entry::Occurrence"}`
	api := &occurrenceChangeAPI{read: weeklyOccurrenceJSON, subscribers: subscribers, first: first}
	out, err := changeOccurrence(t, api, future...)
	require.NoError(t, err)
	assert.Equal(t, []string{`1500 {"subscriptions":[21,22]}`, `2000 {"subscriptions":[21,22]}`}, api.subscribed)
	assert.Contains(t, occurrenceNotice(t, out), "Later dates someone has already opened keep only the participants")

	api = &occurrenceChangeAPI{read: weeklyOccurrenceJSON, subscribers: subscribers, first: first, unwritable: true}
	out, err = changeOccurrence(t, api, future...)
	require.NoError(t, err)
	assert.Contains(t, occurrenceNotice(t, out), "basecamp subscriptions add 2000 21,22")

	api = &occurrenceChangeAPI{read: weeklyOccurrenceJSON, subscribers: subscribers}
	out, err = changeOccurrence(t, api, future...)
	require.NoError(t, err)
	assert.Contains(t, occurrenceNotice(t, out), "subscribed to the date itself (21,22) no longer are. To subscribe them again, get its ID with basecamp schedule show 2000 --date 2027-06-07")
	assert.Equal(t, []string{`2000 {"subscriptions":[21,22]}`}, api.subscribed)

	// With no later date left, the date's own subscribers are the event's.
	api = &occurrenceChangeAPI{read: weeklyOccurrenceJSON, subscribers: subscribers, onDate: []int64{23, 21},
		answer: `{"id": 2000, "type": "Schedule::Entry", "summary": "Standup", "bucket": {"id": 123}}`}
	_, err = changeOccurrence(t, api, "789", "--date", "2027-06-04", "--future", "--repeat-until", "2027-06-04")
	require.NoError(t, err)
	assert.Equal(t, []string{`2000 {"subscriptions":[13,21,22,23]}`}, api.subscribed)

	api = &occurrenceChangeAPI{read: weeklyOccurrenceJSON, unreadable: true}
	_, err = changeOccurrence(t, api, future...)
	require.Error(t, err)
	assert.Contains(t, output.AsError(err).Message, "Nothing was changed")
	assert.Empty(t, api.puts)

	api = &occurrenceChangeAPI{read: weeklyOccurrenceJSON, subscribers: subscribers}
	_, err = changeOccurrence(t, api, "789", "--date", "2027-06-04", "--summary", "X")
	require.NoError(t, err)
	assert.Empty(t, api.subscribed)
}

// A change whose answer was lost may be saved, and saving it again can split
// the event twice.
func TestScheduleUpdateOccurrenceIsSentOnceAndSaysItMayBeSaved(t *testing.T) {
	for name, tt := range map[string]struct {
		status int
		answer string
		saved  bool
	}{
		"server failed": {http.StatusServiceUnavailable, `{}`, true},
		"empty":         {http.StatusOK, " ", true},
		"no content":    {http.StatusNoContent, " ", true},
		"cut short":     {http.StatusOK, `{"id": 2000, "summ`, true},
		"refused":       {http.StatusUnprocessableEntity, `{"error": "no"}`, false},
		"redirected":    {http.StatusFound, `{}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			api := &occurrenceChangeAPI{read: weeklyOccurrenceJSON, status: tt.status, answer: tt.answer}
			_, err := changeOccurrence(t, api, "789", "--date", "2027-06-04", "--summary", "X")
			require.Error(t, err)
			assert.Len(t, api.puts, 1)
			if !tt.saved {
				assert.NotContains(t, output.AsError(err).Hint, "may have been saved")
				return
			}
			assert.Contains(t, output.AsError(err).Hint, "may have been saved")
			assert.Contains(t, output.AsError(err).Hint, "basecamp schedule entries --project 123")
			assert.False(t, output.AsError(err).Retryable)
		})
	}
}

func TestScheduleUpdateOccurrenceSaysWhenItStoppedRepeating(t *testing.T) {
	api := &occurrenceChangeAPI{read: weeklyOccurrenceJSON, answer: `{"id": 2000, "type": "Schedule::Entry", "summary": "Standup", "bucket": {"id": 123}}`}
	out, err := changeOccurrence(t, api, "789", "--date", "2027-06-04", "--future", "--repeat-until", "2027-06-04")
	require.NoError(t, err)
	assert.Contains(t, occurrenceNotice(t, out), "It no longer repeats")
}

func TestScheduleUpdateOccurrenceRefusesAnotherAccountsEvent(t *testing.T) {
	for _, target := range []string{
		"https://3.basecamp.com/0000123/buckets/123/schedule_entries/789/occurrences/20270604",
		"https://3.basecamp.com/0000123/buckets/123/schedule_entries/789",
	} {
		api := &occurrenceChangeAPI{read: weeklyOccurrenceJSON}
		_, err := changeOccurrence(t, api, target, "--summary", "X")
		require.Error(t, err)
		assert.Contains(t, output.AsError(err).Message, "URL is for account 0000123")
		assert.Empty(t, api.puts)
	}
}

func TestScheduleUpdateOccurrenceTurnsATimedDateIntoAnAllDayOne(t *testing.T) {
	api := &occurrenceChangeAPI{read: weeklyOccurrenceJSON}
	_, err := changeOccurrence(t, api, "789", "--date", "2027-06-04", "--all-day", "--starts-at", "2027-06-04", "--ends-at", "2027-06-04")
	require.NoError(t, err)
	require.Len(t, api.puts, 1)
	assert.Equal(t, true, api.puts[0]["all_day"])
	assert.Equal(t, "2027-06-04", api.puts[0]["starts_at"])
}

// How far an event is from UTC in December isn't told by a date in June, and
// near midnight the day depends on it.
func TestScheduleUpdateOccurrenceNeedsTheZoneWhenItDecidesTheDay(t *testing.T) {
	phoenix := strings.ReplaceAll(weeklyOccurrenceJSON, "T14:", "T16:")
	chicagoDecember := []string{"--starts-at", "2027-12-03T23:30:00-06:00", "--ends-at", "2027-12-03T23:45:00-06:00"}
	// Troll station's clocks change by two hours: +02:00 in June, UTC in December.
	troll := strings.ReplaceAll(weeklyOccurrenceJSON, "T14:", "T07:")
	trollDecember := []string{"--starts-at", "2027-12-03T23:30:00Z", "--ends-at", "2027-12-03T23:45:00Z"}
	phoenixDecember := []string{"--starts-at", "2027-12-03T00:30:00-07:00", "--ends-at", "2027-12-03T00:45:00-07:00"}
	for name, tt := range map[string]struct {
		read, zone string
		times      []string
		refusal    string
	}{
		"not named":                  {weeklyOccurrenceJSON, "", chicagoDecember, "Can't tell whether it would start on 2027-12-04 or 2027-12-03"},
		"named":                      {weeklyOccurrenceJSON, "America/Chicago", chicagoDecember, ""},
		"named, starts at seconds":   {strings.Replace(weeklyOccurrenceJSON, "14:00:00Z", "14:00:42.5Z", 1), "America/Chicago", chicagoDecember, ""},
		"not named, no change":       {phoenix, "", phoenixDecember, "Can't tell whether it would start on 2027-12-03 or 2027-12-02"},
		"named, no change":           {phoenix, "America/Phoenix", phoenixDecember, ""},
		"two-hour change":            {troll, "", trollDecember, "Can't tell"},
		"two-hour change, named":     {troll, "Antarctica/Troll", trollDecember, ""},
		"all-day given times":        {allDayOccurrenceJSON, "", chicagoDecember, "Can't give a repeating all-day event times"},
		"all-day given times, named": {allDayOccurrenceJSON, "America/Chicago", chicagoDecember, "Can't give a repeating all-day event times"},
		"named wrong":                {phoenix, "Europe/London", phoenixDecember, "--time-zone Europe/London isn't the event's"},
		"midday":                     {weeklyOccurrenceJSON, "", []string{"--starts-at", "2027-12-03T12:00:00-06:00", "--ends-at", "2027-12-03T13:00:00-06:00"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			api := &occurrenceChangeAPI{read: tt.read}
			args := append([]string{"789", "--date", "2027-06-04", "--future", "--all-day=false", "--repeat", "every 2 months", "--repeat-until", "2028-12-31"}, tt.times...)
			if tt.zone != "" {
				args = append(args, "--time-zone", tt.zone)
			}
			_, err := changeOccurrence(t, api, args...)
			if tt.refusal != "" {
				require.Error(t, err)
				assert.Contains(t, output.AsError(err).Message, tt.refusal)
				assert.Empty(t, api.puts)
				return
			}
			require.NoError(t, err)
			require.Len(t, api.puts, 1)
			assert.Equal(t, []any{float64(3)}, api.puts[0]["recurrence_schedule"].(map[string]any)["days"])
		})
	}
}
