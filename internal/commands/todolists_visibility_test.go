package commands

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

// groupFilings is every command that moves or copies a group, as it files
// group 311. Lists 901 (Launch) and 701 (Only) are in other projects.
var groupFilings = map[string]struct {
	newCmd func() *cobra.Command
	verb   string
}{
	"todolistgroups move": {NewTodolistgroupsCmd, "move"},
	"todolistgroups copy": {NewTodolistgroupsCmd, "copy"},
	"todolists move":      {NewTodolistsCmd, "move"},
	"todolists copy":      {NewTodolistsCmd, "copy"},
	"move":                {NewMoveCmd, ""},
	"copy":                {NewCopyCmd, ""},
}

func groupFilingArgs(verb string, flags ...string) []string {
	if verb == "" {
		return append([]string{"311"}, flags...)
	}
	return append([]string{verb, "311"}, flags...)
}

func TestGroupsHiddenFromClientsNeedAnOKToGoWhereClientsSeeThem(t *testing.T) {
	destinations := map[string][]string{
		"by ID":            {"--to-list", "901"},
		"by URL":           {"--to-list", "https://3.basecamp.com/0099999/buckets/999/todolists/901"},
		"by name":          {"--to-project", "Dest", "--to-list", "Launch"},
		"the only list in": {"--to-project", "Solo"},
	}
	for command, c := range groupFilings {
		for destination, flags := range destinations {
			t.Run(command+" "+destination, func(t *testing.T) {
				transport := &mockTodoFilingTransport{visible: []int{901, 701}}
				run := runTodoFilingCommand(t, transport, c.newCmd(), groupFilingArgs(c.verb, flags...)...)
				e := requireUsageRefusal(t, run, transport)
				assert.Equal(t, output.CodeUsage, e.Code)
				assert.Contains(t, e.Message, "311 (Ideas) is hidden from clients")
				assert.Contains(t, e.Hint, "--visible-to-clients")

				transport = &mockTodoFilingTransport{visible: []int{901, 701, 3111}}
				run = runTodoFilingCommand(t, transport, c.newCmd(), groupFilingArgs(c.verb, append(flags, "--visible-to-clients")...)...)
				require.NoError(t, run.err)
				assert.Len(t, transport.posts, 1)
				assert.Contains(t, run.summary, "; clients can see it now")
			})
		}
	}
}

func TestGroupsMoveFreelyWhenClientsSeeNoMore(t *testing.T) {
	for name, visible := range map[string][]int{
		"hidden to hidden":   nil,
		"visible to visible": {310, 311, 901, 3111},
		"visible to hidden":  {311},
	} {
		for command, c := range groupFilings {
			t.Run(command+" "+name, func(t *testing.T) {
				transport := &mockTodoFilingTransport{visible: visible}
				run := runTodoFilingCommand(t, transport, c.newCmd(), groupFilingArgs(c.verb, "--to-list", "901")...)
				require.NoError(t, run.err)
				assert.NotContains(t, run.summary, "clients")
			})
		}
	}
}

// Basecamp hides a list's groups a moment after the list.
func TestAGroupCountsAsHiddenOnceItsListIs(t *testing.T) {
	for command, c := range groupFilings {
		t.Run(command, func(t *testing.T) {
			transport := &mockTodoFilingTransport{visible: []int{311, 901}}
			run := runTodoFilingCommand(t, transport, c.newCmd(), groupFilingArgs(c.verb, "--to-list", "901")...)
			assert.Contains(t, requireUsageRefusal(t, run, transport).Message, "hidden from clients")
		})
	}
}

// A copy next to the original shows clients nothing they can't see already,
// even while a group hasn't caught up with its list.
func TestAGroupCopiedIntoItsOwnListNeedsNoOK(t *testing.T) {
	for name, visible := range map[string][]int{"hidden": nil, "visible": {310, 311}, "list just shared": {310, 3111}} {
		for _, flags := range [][]string{nil, {"--to-list", "310"}} {
			t.Run(name+" "+strings.Join(flags, " "), func(t *testing.T) {
				transport := &mockTodoFilingTransport{visible: visible}
				run := runTodoFilingCommand(t, transport, NewTodolistgroupsCmd(), append([]string{"copy", "311"}, flags...)...)
				require.NoError(t, run.err)
				assert.Equal(t, float64(310), transport.bodies[0]["filing_destination_id"])
				assert.NotContains(t, run.summary, "clients")
			})
		}
	}
}

// A move that isn't confirmed may still have shown the group to clients; one
// Basecamp refused has not.
func TestGroupFilingsSayClientsMaySeeAnUnconfirmedOne(t *testing.T) {
	for name, tc := range map[string]struct {
		verb      string
		transport *mockTodoFilingTransport
		want      string
	}{
		"still moving":     {"move", &mockTodoFilingTransport{stuck: map[string]bool{"311": true}}, "Clients may be able to see it now. "},
		"moved, not read":  {"move", &mockTodoFilingTransport{unreadable: map[string]bool{"3111": true}}, "Clients may be able to see it now. "},
		"copy got no word": {"copy", &mockTodoFilingTransport{drop: map[string]bool{"311": true}}, "Clients may be able to see the copy now. "},
		"refused":          {"move", &mockTodoFilingTransport{refuse: map[string]bool{"311": true}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			transport := tc.transport
			transport.visible = []int{901}
			run := runTodoFilingCommand(t, transport, NewTodolistgroupsCmd(), tc.verb, "311", "--to-list", "901", "--visible-to-clients")
			require.Error(t, run.err)
			hint := output.AsError(run.err).Hint
			if tc.want == "" {
				assert.NotContains(t, hint, "Clients")
			} else {
				assert.Contains(t, hint, tc.want)
			}
		})
	}
}

func TestVisibleToClientsIsRefusedWhereItWouldDoNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		newCmd func() *cobra.Command
		args   []string
		want   string
	}{
		"a list":                  {NewTodolistsCmd, []string{"move", "310", "--to-project", "Dest"}, "310 (Backlog) is a to-do list"},
		"a list by basecamp move": {NewMoveCmd, []string{"310", "--to-project", "Dest"}, "#310 is a to-do list"},
		"reordering a group":      {NewTodolistgroupsCmd, []string{"position", "311", "--position", "1"}, "applies only to a group"},
		"reordering lists":        {NewTodolistsCmd, []string{"position", "310", "--to", "1"}, "applies only to a group"},
	} {
		t.Run(name, func(t *testing.T) {
			transport := &mockTodoFilingTransport{}
			run := runTodoFilingCommand(t, transport, tc.newCmd(), append(tc.args, "--visible-to-clients")...)
			assert.Contains(t, requireUsageRefusal(t, run, transport).Message, tc.want)
		})
	}
}
