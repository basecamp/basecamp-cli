package commands

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
)

func repeatDate(t *testing.T, date string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.DateOnly, date)
	require.NoError(t, err)
	return parsed
}

func TestRepeatPatterns(t *testing.T) {
	n := func(v int) *int { return &v }

	for _, tt := range []struct {
		repeat, start string
		want          basecamp.TodoRepetitionPattern
	}{
		{"every day", "2027-01-08", basecamp.TodoRepetitionPattern{Frequency: "every_day"}},
		{"Daily", "2027-01-08", basecamp.TodoRepetitionPattern{Frequency: "every_day"}},
		{"every weekday", "2027-01-08", basecamp.TodoRepetitionPattern{Frequency: "every_weekday"}},
		{"every-week", "2027-01-08", basecamp.TodoRepetitionPattern{Frequency: "every_week"}},
		{"every friday", "2027-01-08", basecamp.TodoRepetitionPattern{Frequency: "every_week"}},
		{"every week on fri", "2027-01-08", basecamp.TodoRepetitionPattern{Frequency: "every_week"}},
		{"every other friday", "2027-01-08", basecamp.TodoRepetitionPattern{Frequency: "every_other_week"}},
		{"every 2 weeks", "2027-01-08", basecamp.TodoRepetitionPattern{Frequency: "every_other_week"}},
		{"every 3 weeks on friday", "2027-01-08", basecamp.TodoRepetitionPattern{Frequency: "custom_week", WeekInterval: n(3)}},
		{"monthly", "2027-01-08", basecamp.TodoRepetitionPattern{Frequency: "every_day_of_month"}},
		{"every month on the 8th", "2027-01-08", basecamp.TodoRepetitionPattern{Frequency: "every_day_of_month"}},
		{"every month on the second friday", "2027-01-08", basecamp.TodoRepetitionPattern{Frequency: "every_month", WeekInstance: n(2)}},
		{"every month on the last friday", "2027-01-29", basecamp.TodoRepetitionPattern{Frequency: "every_month", WeekInstance: n(-1)}},
		{"every other month", "2027-01-08", basecamp.TodoRepetitionPattern{Frequency: "custom_month", MonthInterval: n(2), Days: []int{8}}},
		{"every 3 months on the last friday", "2027-01-29", basecamp.TodoRepetitionPattern{Frequency: "custom_month", MonthInterval: n(3), WeekInstance: n(-1)}},
		{"every year", "2027-01-08", basecamp.TodoRepetitionPattern{Frequency: "every_year"}},
	} {
		t.Run(tt.repeat, func(t *testing.T) {
			rule, err := parseRepeat(tt.repeat)
			require.NoError(t, err)
			got, err := rule.startingOn(repeatDate(t, tt.start))
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestRepeatRefusesWhatItCannotRead(t *testing.T) {
	for _, repeat := range []string{
		"", "sometimes", "every_month", "every monday and wednesday", "every 3 days", "every 1 weeks", "every 13 weeks",
		"every 3 fridays", "every day on friday", "every week on the 15th", "every month on friday", "every month on the 32nd",
	} {
		_, err := parseRepeat(repeat)
		assert.Error(t, err, repeat)
	}
}

func TestRepeatRefusesADayTheStartIsNotOn(t *testing.T) {
	for _, repeat := range []string{
		"every monday", "every 3 weeks on monday", "every month on the 15th", "every month on the first friday", "every month on the last friday",
	} {
		rule, err := parseRepeat(repeat)
		require.NoError(t, err)
		_, err = rule.startingOn(repeatDate(t, "2027-01-08"))
		require.Error(t, err, repeat)
		assert.Contains(t, err.Error(), "the repeating starts on Friday, 2027-01-08")
	}
}

func TestRepeatUntilLeavesSomethingToRepeat(t *testing.T) {
	for _, tt := range []struct{ repeat, start, next string }{
		{"every day", "2027-01-08", "2027-01-09"},
		{"every weekday", "2027-01-08", "2027-01-11"},
		{"every friday", "2027-01-08", "2027-01-15"},
		{"every other week", "2027-01-08", "2027-01-22"},
		{"every 3 weeks", "2027-01-08", "2027-01-29"},
		{"every month", "2027-01-31", "2027-03-31"},
		{"every month on the second friday", "2027-01-08", "2027-02-12"},
		{"every month on the last friday", "2027-01-29", "2027-02-26"},
		{"every 3 months", "2027-01-08", "2027-04-08"},
		{"every 2 months on the second friday", "2027-01-08", "2027-03-12"},
		{"every year", "2027-01-08", "2028-01-08"},
	} {
		t.Run(tt.repeat, func(t *testing.T) {
			rule, err := parseRepeat(tt.repeat)
			require.NoError(t, err)
			start, next := repeatDate(t, tt.start), repeatDate(t, tt.next)
			pattern, err := rule.startingOn(start)
			require.NoError(t, err)

			assert.NoError(t, checkRepeatUntil(pattern, start, next))
			assert.Error(t, checkRepeatUntil(pattern, start, next.AddDate(0, 0, -1)))
		})
	}
}
