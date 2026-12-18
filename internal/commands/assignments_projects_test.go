package commands

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/output"
)

func getRoute(path, body string) stubRoute {
	return stubRoute{method: http.MethodGet, path: path, status: http.StatusOK, body: body}
}

// Two pages' worth as one body: project 1 and its list 10 come again, as they
// do when Basecamp's page ends inside them.
const assignmentProjectsBody = `[
	{"id":1,"name":"Alpha","lists":[{"id":10,"type":"Todolist","title":"Launch","assignments":[{"id":100,"content":"Write copy","type":"Todo"}]}]},
	{"id":1,"name":"Alpha","lists":[
		{"id":10,"type":"Todolist","title":"Launch","assignments":[{"id":101,"content":"Ship it","type":"Todo"}]},
		{"id":11,"type":"Kanban::Column","title":"Board: Doing","assignments":[{"id":102,"content":"Card","type":"Kanban::Card"}]}
	]},
	{"id":2,"name":"Beta","lists":[{"id":20,"type":"Todolist","title":"Chores","assignments":[{"id":200,"content":"Sweep","type":"Todo","due_on":"2026-12-20"}]}]}
]`

type assignmentProjectsEnvelope struct {
	Data    []basecamp.MyAssignmentProject `json:"data"`
	Summary string                         `json:"summary"`
}

func TestAssignmentsByProjectMergesWhatAPageBoundarySplit(t *testing.T) {
	app, transport, out := setupPersonalFeedApp(t, getRoute("/99999/my/assignments/buckets.json", assignmentProjectsBody))

	require.NoError(t, executeRecordingCommand(NewAssignmentsCmd(), app, "by-project"))

	assert.Equal(t, "/99999/my/assignments/buckets.json", transport.last(t).Path)

	var envelope assignmentProjectsEnvelope
	require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
	require.Len(t, envelope.Data, 2)
	alpha := envelope.Data[0]
	assert.Equal(t, int64(1), alpha.ID)
	require.Len(t, alpha.Lists, 2)
	assert.Equal(t, int64(10), alpha.Lists[0].ID)
	require.Len(t, alpha.Lists[0].Assignments, 2)
	assert.Equal(t, int64(100), alpha.Lists[0].Assignments[0].ID)
	assert.Equal(t, int64(101), alpha.Lists[0].Assignments[1].ID)
	assert.Equal(t, int64(11), alpha.Lists[1].ID)
	assert.Equal(t, int64(2), envelope.Data[1].ID)
	assert.Equal(t, "4 assignment(s) in 2 project(s)", envelope.Summary)
}

func TestAssignmentsGivenReadsByProject(t *testing.T) {
	app, transport, out := setupPersonalFeedApp(t, getRoute("/99999/my/assignings/buckets.json", assignmentProjectsBody))

	require.NoError(t, executeRecordingCommand(NewAssignmentsCmd(), app, "given"))

	assert.Equal(t, "/99999/my/assignings/buckets.json", transport.last(t).Path)
	var envelope assignmentProjectsEnvelope
	require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
	assert.Equal(t, "4 assignment(s) given to others in 2 project(s)", envelope.Summary)
}

func TestAssignmentsGivenOverdueAndCompleted(t *testing.T) {
	for _, tc := range []struct {
		flag, path, summary string
	}{
		{"--overdue", "/99999/my/assignings/overdue.json", "2 overdue assignment(s) given to others"},
		{"--completed", "/99999/my/assignings/completed.json", "2 completed assignment(s) given to others"},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			app, transport, out := setupPersonalFeedApp(t, getRoute(tc.path, `[{"id":1,"content":"One"},{"id":2,"content":"Two"}]`))

			require.NoError(t, executeRecordingCommand(NewAssignmentsCmd(), app, "given", tc.flag))

			assert.Equal(t, tc.path, transport.last(t).Path)
			var envelope struct {
				Data    []basecamp.MyAssignment `json:"data"`
				Summary string                  `json:"summary"`
			}
			require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
			assert.Len(t, envelope.Data, 2)
			assert.Equal(t, tc.summary, envelope.Summary)
		})
	}
}

func TestAssignmentsGivenCompletedReadsOnePage(t *testing.T) {
	app, transport, _ := setupPersonalFeedApp(t, getRoute("/99999/my/assignings/completed.json", `[{"id":1}]`))

	require.NoError(t, executeRecordingCommand(NewAssignmentsCmd(), app, "given", "--completed", "--page", "3"))

	call := transport.last(t)
	assert.Equal(t, "page=3", call.Query)
	assert.Len(t, transport.recorded(), 1)
}

func TestAssignmentsGivenRefusesConflictingFlags(t *testing.T) {
	for _, args := range [][]string{
		{"given", "--overdue", "--completed"},
		{"given", "--page", "2"},
		{"given", "--overdue", "--page", "2"},
		{"given", "--completed", "--page=-1"},
		{"given", "--limit=-1"},
		{"by-project", "--limit=-1"},
		{"completed", "--limit=-1"},
	} {
		t.Run(args[len(args)-1], func(t *testing.T) {
			app, transport, _ := setupPersonalFeedApp(t)

			err := executeRecordingCommand(NewAssignmentsCmd(), app, args...)
			requireBookmarksUsageError(t, err)
			assert.Empty(t, transport.recorded())
		})
	}
}

// With --limit, completed reads the paged list, which stops at the limit;
// without one it keeps the single-request read.
func TestAssignmentsCompletedLimitReadsThePagedList(t *testing.T) {
	app, transport, out := setupPersonalFeedApp(t, getRoute("/99999/my/assignments/completed.json", `[{"id":1},{"id":2},{"id":3}]`))

	require.NoError(t, executeRecordingCommand(NewAssignmentsCmd(), app, "completed", "--limit", "2"))

	assert.Equal(t, "/99999/my/assignments/completed.json", transport.last(t).Path)
	var envelope struct {
		Data    []basecamp.MyAssignment `json:"data"`
		Summary string                  `json:"summary"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
	assert.Len(t, envelope.Data, 2)
	assert.Equal(t, "2 completed assignment(s) (truncated)", envelope.Summary)
}

func TestMergeAssignmentProjectsLeavesTheInputAlone(t *testing.T) {
	entries := []basecamp.MyAssignmentProject{
		{ID: 1, Lists: []basecamp.MyAssignmentProjectList{{ID: 10, Assignments: []basecamp.MyAssignment{{ID: 100}}}}},
		{ID: 1, Lists: []basecamp.MyAssignmentProjectList{{ID: 10, Assignments: []basecamp.MyAssignment{{ID: 101}}}}},
	}

	merged := mergeAssignmentProjects(entries)

	require.Len(t, merged, 1)
	assert.Len(t, merged[0].Lists[0].Assignments, 2)
	assert.Len(t, entries[0].Lists[0].Assignments, 1)
}

// A card listed only because one of its steps is assigned brings the step as
// its child: the display rows carry the step itself, after the card, naming
// it, so --ids-only and the styled output reach what was assigned.
func TestAssignmentProjectRowsIncludeTheAssignedSteps(t *testing.T) {
	items := []basecamp.MyAssignment{
		{ID: 102, Content: "Card", Type: "card", Children: []basecamp.MyAssignment{
			{ID: 103, Content: "Step one", Type: "step", DueOn: "2026-12-16"},
		}},
		{ID: 104, Content: "To-do", Type: "todo"},
	}

	rows := appendAssignmentProjectRows(nil, "Alpha", "Board: Doing", "", items)

	require.Len(t, rows, 3)
	assert.Equal(t, int64(102), rows[0]["id"])
	assert.Equal(t, "", rows[0]["parent_content"])
	assert.Equal(t, int64(103), rows[1]["id"])
	assert.Equal(t, "Card", rows[1]["parent_content"])
	assert.Equal(t, "Alpha", rows[1]["project"])
	assert.Equal(t, "Board: Doing", rows[1]["list"])
	assert.Equal(t, "2026-12-16", rows[1]["due_on"])
	assert.Equal(t, int64(104), rows[2]["id"])
}

// --limit caps projects once a page boundary's repeats are merged: Alpha comes
// twice in the list, and a limit of one keeps all of Alpha.
func TestAssignmentsByProjectLimitsMergedProjects(t *testing.T) {
	for _, tc := range []struct {
		limit, projects, assignments int
		summary                      string
	}{
		{1, 1, 3, "3 assignment(s) in 1 project(s) (truncated)"},
		{2, 2, 4, "4 assignment(s) in 2 project(s)"},
	} {
		for _, args := range [][]string{{"by-project"}, {"given"}} {
			path := "/99999/my/assignments/buckets.json"
			if args[0] == "given" {
				path = "/99999/my/assignings/buckets.json"
			}
			label := "assignment(s)"
			if args[0] == "given" {
				label = "assignment(s) given to others"
			}
			t.Run(fmt.Sprintf("%s --limit %d", args[0], tc.limit), func(t *testing.T) {
				app, _, out := setupPersonalFeedApp(t, getRoute(path, assignmentProjectsBody))

				require.NoError(t, executeRecordingCommand(NewAssignmentsCmd(), app, append(args, "--limit", strconv.Itoa(tc.limit))...))

				var envelope assignmentProjectsEnvelope
				require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
				require.Len(t, envelope.Data, tc.projects)
				n := 0
				for _, list := range envelope.Data[0].Lists {
					n += len(list.Assignments)
				}
				assert.Equal(t, 3, n, "Alpha keeps every assignment")
				assert.Equal(t, strings.Replace(tc.summary, "assignment(s)", label, 1), envelope.Summary)
			})
		}
	}
}

// The rendered tables carry each step and the item it belongs to.
func TestAssignmentsByProjectRendersStepsWithTheirParent(t *testing.T) {
	const body = `[{"id":1,"name":"Alpha","lists":[{"id":11,"type":"Kanban::Column","title":"Doing","assignments":[
		{"id":102,"content":"Plan the launch","type":"card","children":[{"id":103,"content":"Book the venue","type":"step"}]}
	]}]}]`
	for _, format := range []output.Format{output.FormatStyled, output.FormatMarkdown} {
		t.Run(fmt.Sprint(format), func(t *testing.T) {
			app, _, _ := setupPersonalFeedApp(t, getRoute("/99999/my/assignments/buckets.json", body))
			out := &bytes.Buffer{}
			app.Output = output.New(output.Options{Format: format, Writer: out})

			require.NoError(t, executeRecordingCommand(NewAssignmentsCmd(), app, "by-project"))

			var stepLine string
			for _, line := range strings.Split(out.String(), "\n") {
				if strings.Contains(line, "Book the venue") {
					stepLine = line
				}
			}
			assert.Contains(t, stepLine, "Plan the launch", out.String())
		})
	}
}

// given lists what you assigned to others, so its rendered rows name who has
// each one, the steps included.
func TestAssignmentsGivenRendersTheAssignees(t *testing.T) {
	const body = `[{"id":1,"name":"Alpha","lists":[{"id":11,"type":"Kanban::Column","title":"Doing","assignments":[
		{"id":102,"content":"Plan the launch","type":"card","assignees":[{"id":7,"name":"Annie Bryan"}],
		 "children":[{"id":103,"content":"Book the venue","type":"step","assignees":[{"id":8,"name":"Cheryl Walters"}]}]}
	]}]}]`
	for _, format := range []output.Format{output.FormatStyled, output.FormatMarkdown} {
		t.Run(fmt.Sprint(format), func(t *testing.T) {
			app, _, _ := setupPersonalFeedApp(t, getRoute("/99999/my/assignings/buckets.json", body))
			out := &bytes.Buffer{}
			app.Output = output.New(output.Options{Format: format, Writer: out})

			require.NoError(t, executeRecordingCommand(NewAssignmentsCmd(), app, "given"))

			lines := map[string]string{}
			for _, line := range strings.Split(out.String(), "\n") {
				for _, content := range []string{"Plan the launch", "Book the venue"} {
					if strings.Contains(line, content) && !strings.Contains(lines[content], content) {
						lines[content] = line
					}
				}
			}
			assert.Contains(t, lines["Plan the launch"], "Annie Bryan", out.String())
			assert.Contains(t, lines["Book the venue"], "Cheryl Walters", out.String())
		})
	}
}

// Basecamp can list an overdue assignment again on the next page when one is
// completed or rescheduled between requests: repeats are dropped by ID, and
// --limit counts distinct assignments, truncated only when one is left over.
func TestAssignmentsGivenOverdueDropsRepeatsAcrossPages(t *testing.T) {
	const path = "/99999/my/assignings/overdue.json"
	link := http.Header{"Link": []string{`<https://3.basecampapi.com/99999/my/assignings/overdue.json?page=c2>; rel="next"`}}
	for _, tc := range []struct {
		args     []string
		ids      []int64
		requests int
		summary  string
	}{
		{nil, []int64{1, 2, 3}, 2, "3 overdue assignment(s) given to others"},
		{[]string{"--limit", "2"}, []int64{1, 2}, 2, "2 overdue assignment(s) given to others (truncated)"},
		{[]string{"--limit", "3"}, []int64{1, 2, 3}, 2, "3 overdue assignment(s) given to others"},
		{[]string{"--limit", "1"}, []int64{1}, 1, "1 overdue assignment(s) given to others (truncated)"},
	} {
		t.Run(fmt.Sprint(tc.args), func(t *testing.T) {
			route := stubRoute{
				method: http.MethodGet, path: path, status: http.StatusOK,
				bodies:  []string{`[{"id":1,"content":"One"},{"id":2,"content":"Two"}]`, `[{"id":2,"content":"Two"},{"id":3,"content":"Three"}]`},
				headers: []http.Header{link, {}},
			}
			app, transport, out := setupPersonalFeedApp(t, route)

			require.NoError(t, executeRecordingCommand(NewAssignmentsCmd(), app, append([]string{"given", "--overdue"}, tc.args...)...))

			calls := transport.recorded()
			require.Len(t, calls, tc.requests)
			if tc.requests == 2 {
				assert.Equal(t, "page=c2", calls[1].Query)
			}
			var envelope struct {
				Data    []basecamp.MyAssignment `json:"data"`
				Summary string                  `json:"summary"`
			}
			require.NoError(t, json.Unmarshal(out.Bytes(), &envelope))
			ids := make([]int64, 0, len(envelope.Data))
			for _, item := range envelope.Data {
				ids = append(ids, item.ID)
			}
			assert.Equal(t, tc.ids, ids)
			assert.Equal(t, tc.summary, envelope.Summary)
		})
	}
}
