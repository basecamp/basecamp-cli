package commands

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

// To-dos 456 and 457 are in list 310, 458 is in its group 311 and 460 is
// loose. Lists 901 (Launch) and 701 (Only) are in other projects.
func TestTodosHiddenFromClientsNeedAnOKToGoWhereClientsSeeThem(t *testing.T) {
	commands := map[string]func(id string, flags ...string) (*cobra.Command, []string){
		"todos move": func(id string, flags ...string) (*cobra.Command, []string) {
			return NewTodosCmd(), append([]string{"move", id}, flags...)
		},
		"todos copy": func(id string, flags ...string) (*cobra.Command, []string) {
			return NewTodosCmd(), append([]string{"copy", id}, flags...)
		},
		"move": func(id string, flags ...string) (*cobra.Command, []string) {
			return NewMoveCmd(), append([]string{id}, flags...)
		},
		"copy": func(id string, flags ...string) (*cobra.Command, []string) {
			return NewCopyCmd(), append([]string{id}, flags...)
		},
	}
	destinations := map[string][]string{
		"by ID":         {"--to-list", "901"},
		"by name":       {"--to-project", "Dest", "--to-list", "Launch"},
		"the only list": {"--to-project", "Solo"},
	}
	for command, build := range commands {
		for destination, flags := range destinations {
			for where, id := range map[string]string{"in a list": "456", "in a group": "458", "loose": "460"} {
				t.Run(command+" "+destination+" "+where, func(t *testing.T) {
					transport := &mockTodoFilingTransport{visible: []int{901, 701}}
					cmd, args := build(id, flags...)
					e := requireUsageRefusal(t, runTodoFilingCommand(t, transport, cmd, args...), transport)
					assert.Equal(t, output.CodeUsage, e.Code)
					assert.Contains(t, e.Message, id+" (Task "+id+") is hidden from clients")
					assert.Contains(t, e.Hint, "--visible-to-clients")

					transport = &mockTodoFilingTransport{visible: []int{901, 701, 4561, 4581, 4601}}
					cmd, args = build(id, append(flags, "--visible-to-clients")...)
					run := runTodoFilingCommand(t, transport, cmd, args...)
					require.NoError(t, run.err)
					assert.Len(t, transport.posts, 1)
					assert.Contains(t, run.summary, "; clients can see it now")
				})
			}
		}
	}
}

func TestTodosMoveFreelyWhenClientsSeeNoMore(t *testing.T) {
	for name, visible := range map[string][]int{
		"hidden to hidden":   nil,
		"visible to visible": {310, 456, 901, 4561},
		"visible to hidden":  {310, 456},
	} {
		t.Run(name, func(t *testing.T) {
			transport := &mockTodoFilingTransport{visible: visible}
			run := runTodoFilingCommand(t, transport, NewTodosCmd(), "move", "456", "--to-list", "901")
			require.NoError(t, run.err)
			assert.NotContains(t, run.summary, "clients")
		})
	}
}

func TestATodoCountsAsHiddenOnceItsListIs(t *testing.T) {
	transport := &mockTodoFilingTransport{visible: []int{311, 456, 458, 901}}
	for _, id := range []string{"456", "458"} {
		run := runTodoFilingCommand(t, transport, NewTodosCmd(), "move", id, "--to-list", "901")
		assert.Contains(t, requireUsageRefusal(t, run, transport).Message, "hidden from clients")
	}
}

// A hidden to-do after one clients already see stops the whole command before
// any is filed.
func TestSeveralTodosWithOneHiddenFileNothing(t *testing.T) {
	for _, verb := range []string{"move", "copy"} {
		transport := &mockTodoFilingTransport{visible: []int{310, 456, 901}}
		run := runTodoFilingCommand(t, transport, NewTodosCmd(), verb, "456", "460", "--to-list", "901")
		assert.Contains(t, requireUsageRefusal(t, run, transport).Message, "460 (")
	}
}

func TestATodoStillReadingHiddenIsReportedAsShown(t *testing.T) {
	for _, verb := range []string{"move", "copy"} {
		transport := &mockTodoFilingTransport{visible: []int{901}}
		run := runTodoFilingCommand(t, transport, NewTodosCmd(), verb, "456", "457", "--to-list", "901", "--visible-to-clients")
		require.NoError(t, run.err)
		assert.Equal(t, 2, strings.Count(run.summary, "(clients can see it now)"))
	}
}

func TestVisibleToClientsNeedsAListToGoTo(t *testing.T) {
	for name, args := range map[string][]string{
		"copy in place": {"copy", "456", "--visible-to-clients"},
		"into To-dos":   {"move", "456", "--to", "1", "--list", "300", "--visible-to-clients"},
	} {
		transport := &mockTodoFilingTransport{}
		run := runTodoFilingCommand(t, transport, NewTodosCmd(), args...)
		require.Error(t, run.err, name)
		assert.Contains(t, output.AsError(run.err).Message, "--visible-to-clients", name)
		assert.Empty(t, transport.posts, name)
		assert.Empty(t, transport.puts, name)
	}
}

func TestSeveralTodosSayWhichClientsCanSee(t *testing.T) {
	args := []string{"move", "456", "457", "--to-list", "901", "--visible-to-clients"}
	transport := &mockTodoFilingTransport{visible: []int{901, 4561, 4571}}
	run := runTodoFilingCommand(t, transport, NewTodosCmd(), args...)
	require.NoError(t, run.err)
	assert.Equal(t, 2, strings.Count(run.summary, "(clients can see it now)"))

	transport = &mockTodoFilingTransport{visible: []int{901, 4561}, unreadable: map[string]bool{"4571": true}}
	run = runTodoFilingCommand(t, transport, NewTodosCmd(), args...)
	require.Error(t, run.err)
	e := output.AsError(run.err)
	assert.Contains(t, e.Message, "(clients can see it now)")
	assert.Contains(t, e.Hint, "#457 is #4571 now (basecamp todos show 4571), and clients may be able to see it")

	transport = &mockTodoFilingTransport{visible: []int{901, 4561}, stuck: map[string]bool{"457": true}}
	run = runTodoFilingCommand(t, transport, NewTodosCmd(), args...)
	require.Error(t, run.err)
	assert.Contains(t, output.AsError(run.err).Hint, "#457: Clients may be able to see it now.")

	transport = &mockTodoFilingTransport{visible: []int{901, 4561}, drop: map[string]bool{"457": true}}
	run = runTodoFilingCommand(t, transport, NewTodosCmd(), args...)
	require.Error(t, run.err)
	assert.Contains(t, output.AsError(run.err).Hint, "Do not move #457 again yet. Clients may be able to see it now. Check it with: basecamp todos show 457")
}

func TestATodoStillReadingVisibleIsReportedAsShown(t *testing.T) {
	transport := &mockTodoFilingTransport{visible: []int{456, 901, 4561}}
	run := runTodoFilingCommand(t, transport, NewTodosCmd(), "move", "456", "--to-list", "901", "--visible-to-clients")
	require.NoError(t, run.err)
	assert.Contains(t, run.summary, "; clients can see it now")
}

func TestAFailedMoveToAnotherListSaysClientsMaySeeTheTodo(t *testing.T) {
	for status, says := range map[int]bool{502: true, 403: false} {
		transport := &mockTodoFilingTransport{visible: []int{310}, putStatus: status}
		run := runTodoFilingCommand(t, transport, NewTodosCmd(), "move", "460", "--to", "1", "--list", "310", "--visible-to-clients")
		require.Error(t, run.err)
		assert.Equal(t, says, strings.Contains(output.AsError(run.err).Hint, "Clients may be able to see it now"), status)
	}
}

func TestAFailedUngroupSaysClientsMaySeeTheTodos(t *testing.T) {
	for status, says := range map[int]bool{502: true, 403: false} {
		s := newNestingServer()
		s.status = status
		_, err := runNesting(t, s, NewTodolistgroupsCmd, "ungroup", "3", "--into", "4", "--visible-to-clients")
		require.Error(t, err)
		assert.Equal(t, says, strings.Contains(output.AsError(err).Hint, "Clients may be able to see the group's to-dos now"), status)
	}
}

// Basecamp updates a list's groups a moment after the list, so the list
// answers for its groups.
func TestUngroupAsksTheListsOfGroups(t *testing.T) {
	s := newNestingServer()
	s.lists["3"]["visible_to_clients"] = true // its list 2 is hidden
	_, err := runNesting(t, s, NewTodolistgroupsCmd, "ungroup", "3", "--into", "4")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "3 (Phase) is hidden from clients")

	s = newNestingServer()
	s.lists["8"] = nestingList(8, "Shared phase", "Todolist", 4, 777, nil) // its list 4 is visible
	_, err = runNesting(t, s, NewTodolistgroupsCmd, "ungroup", "3", "--into", "8")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "3 (Phase) is hidden from clients")
	assert.Empty(t, s.writes)
}

func TestTodosMoveIntoAnotherListOfTheProjectNeedsAnOK(t *testing.T) {
	for name, tc := range map[string]struct {
		todo, list string
		visible    []int
		refused    bool
	}{
		"a loose to-do into a list":              {"460", "310", []int{310}, true},
		"a loose to-do into a group":             {"460", "311", []int{310, 311}, true},
		"a group its list has not reached yet":   {"460", "311", []int{310}, true},
		"a group still visible after its list":   {"458", "312", []int{311, 312, 458}, true},
		"a loose to-do into a hidden list":       {"460", "310", nil, false},
		"into the list clients see it in":        {"458", "310", []int{310, 311, 458}, false},
		"out of a list clients see, into To-dos": {"456", "300", []int{310, 456}, false},
	} {
		t.Run(name, func(t *testing.T) {
			transport := &mockTodoFilingTransport{visible: tc.visible}
			run := runTodoFilingCommand(t, transport, NewTodosCmd(), "move", tc.todo, "--to", "1", "--list", tc.list)
			if !tc.refused {
				require.NoError(t, run.err)
				assert.Len(t, transport.puts, 1)
				assert.NotContains(t, run.summary, "clients")
				return
			}
			assert.Contains(t, requireUsageRefusal(t, run, transport).Message, "hidden from clients")
			run = runTodoFilingCommand(t, transport, NewTodosCmd(), "move", tc.todo, "--to", "1", "--list", tc.list, "--visible-to-clients")
			require.NoError(t, run.err)
			assert.Len(t, transport.puts, 1)
			assert.Contains(t, run.summary, "; clients can see it now")
		})
	}
}

func TestVisibleToClientsNeedsAnotherListForATodo(t *testing.T) {
	transport := &mockTodoFilingTransport{}
	run := runTodoFilingCommand(t, transport, NewTodosCmd(), "move", "456", "--to", "1", "--visible-to-clients")
	assert.Contains(t, requireUsageRefusal(t, run, transport).Message, "applies only to a to-do moved to another list")
}

func TestUngroupIntoAListClientsSeeNeedsAnOK(t *testing.T) {
	// nestingServer: group 3 is in hidden list 2; list 4 is visible to clients.
	s := newNestingServer()
	_, err := runNesting(t, s, NewTodolistgroupsCmd, "ungroup", "3", "--into", "4")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "3 (Phase) is hidden from clients")
	_, err = runNesting(t, s, NewTodolistgroupsCmd, "ungroup", "3", "--into", "4", "--list", "2")
	require.Error(t, err)
	assert.Empty(t, s.writes)

	out, err := runNesting(t, s, NewTodolistgroupsCmd, "ungroup", "3", "--into", "4", "--visible-to-clients")
	require.NoError(t, err)
	assert.Len(t, s.writes, 1)
	assert.Contains(t, out, "clients can see them now")

	for name, args := range map[string][]string{
		"into its own list": {"ungroup", "3"},
		"into a hidden one": {"ungroup", "3", "--into", "1"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newNestingServer()
			out, err := runNesting(t, s, NewTodolistgroupsCmd, args...)
			require.NoError(t, err)
			assert.Len(t, s.writes, 1)
			assert.NotContains(t, out, "clients")
		})
	}

	_, err = runNesting(t, newNestingServer(), NewTodolistgroupsCmd, "ungroup", "3", "--visible-to-clients")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "applies only with --into")
}
