package commands

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/output"
)

// clientsTransport has, in Source (123): hidden card table 300 with column 310
// (On hold 312) and card 320 in it; visible card table 301 with column 311,
// Done 315 and card 321; wormhole 330 from 300 to column 311, and 331, which
// doesn't say where it leads. Docs & Files 40 holds hidden folder 41 with
// document 51, and visible folder 43 with document 53. Question 61 is hidden
// with answer 71, question 62 is visible. Dest (999) has visible folder 93.
// Column 310, column 311 and document 51 carry the opposite of what decides.
func clientsTransport() *familyTransport {
	record := func(id int, typ, title string, visible bool, parent int, parentType, extra string) string {
		in := ""
		if parent != 0 {
			in = fmt.Sprintf(`,"parent":{"id":%d,"title":"Parent","type":%q}`, parent, parentType)
		}
		bucket := `{"id":123,"name":"Source","type":"Project"}`
		if id >= 90 && id < 100 {
			bucket = `{"id":999,"name":"Dest","type":"Project"}`
		}
		return fmt.Sprintf(`{"id":%d,"type":%q,"status":"active","title":%q,"visible_to_clients":%t,"bucket":%s%s%s}`, id, typ, title, visible, bucket, in, extra)
	}
	gets := map[string]string{
		"/projects": filingProjects,
		"/projects/123": `{"id":123,"name":"Source","dock":[{"name":"kanban_board","id":300,"title":"Plans","enabled":true},
			{"name":"kanban_board","id":301,"title":"Shared","enabled":true},{"name":"vault","id":40,"title":"Docs","enabled":true}]}`,
		"/projects/999": `{"id":999,"name":"Dest","dock":[{"name":"vault","id":90,"title":"Docs","enabled":true}]}`,
		"/card_tables/300": record(300, "Kanban::Board", "Plans", false, 0, "", `,"lists":[{"id":310,"title":"Doing","type":"Kanban::Column"}],
			"wormholes":[{"id":330,"linked":true,"destination_url":"https://3.basecampapi.com/0099999/buckets/123/card_tables/columns/311.json"},{"id":331,"linked":true,"destination_url":null}]`),
		"/card_tables/301": record(301, "Kanban::Board", "Shared", true, 0, "", `,"lists":[{"id":311,"title":"Next","type":"Kanban::Column","on_hold":{"id":313}},{"id":315,"title":"Done","type":"Kanban::DoneColumn"}]`),
		"/recordings/330":  record(330, "Kanban::Wormhole", "To Shared", false, 300, "Kanban::Board", ""),
		"/recordings/331":  record(331, "Kanban::Wormhole", "Somewhere", false, 300, "Kanban::Board", ""),
	}
	for path, body := range map[string]string{
		"/card_tables/columns/310": record(310, "Kanban::Column", "Doing", true, 300, "Kanban::Board", `,"on_hold":{"id":312}`),
		"/card_tables/columns/311": record(311, "Kanban::Column", "Next", false, 301, "Kanban::Board", `,"on_hold":{"id":313}`),
		"/card_tables/columns/315": record(315, "Kanban::DoneColumn", "Done", true, 301, "Kanban::Board", ""),
		"/card_tables/cards/320":   record(320, "Kanban::Card", "Budget", false, 310, "Kanban::Column", ""),
		"/card_tables/cards/321":   record(321, "Kanban::Card", "Launch", true, 311, "Kanban::Column", ""),
		"/vaults/40":               record(40, "Vault", "Docs", true, 0, "", ""),
		"/vaults/41":               record(41, "Vault", "Internal", false, 40, "Vault", ""),
		"/vaults/43":               record(43, "Vault", "Client", true, 40, "Vault", ""),
		"/vaults/90":               record(90, "Vault", "Docs", true, 0, "", ""),
		"/vaults/93":               record(93, "Vault", "Client", true, 90, "Vault", ""),
		"/documents/51":            record(51, "Document", "Notes", true, 41, "Vault", ""),
		"/documents/53":            record(53, "Document", "Brief", true, 43, "Vault", ""),
		"/questions/61":            record(61, "Question", "Inside?", false, 60, "Questionnaire", ""),
		"/questions/62":            record(62, "Question", "Outside?", true, 60, "Questionnaire", ""),
		"/question_answers/71":     record(71, "Question::Answer", "Answer", false, 61, "Question", ""),
	} {
		gets[path] = body
		// What a filing makes is <id>0; any read of it will do.
		id := path[strings.LastIndex(path, "/")+1:]
		gets[path+"0"] = strings.Replace(body, `"id":`+id, `"id":`+id+"0", 1)
	}
	return &familyTransport{gets: gets}
}

func TestMovesThatWouldShowClientsNeedAnOK(t *testing.T) {
	shortFilingWait(t)
	const card, table = "320 (Budget) is hidden from clients", "301 (Shared) is visible to them"
	for name, tc := range map[string]struct {
		args  string
		says  []string
		posts string
	}{
		"card to a table":          {"cards move 320 --to-card-table 301", []string{card, table, "the card and its comments"}, "/recordings/320/moves"},
		"card to another column":   {"cards move 320 --to 311 --in 123", []string{card, table}, "/card_tables/cards/320/moves"},
		"card to a named column":   {"cards move 320 --to Next --card-table 301 --in 123", []string{card, table}, "/card_tables/cards/320/moves"},
		"card to a position":       {"cards move 320 --to 311 --position 2 --card-table 301 --in 123", []string{card, table}, "/card_tables/301/moves"},
		"card on hold elsewhere":   {"cards move 320 --to 311 --on-hold --in 123", []string{card, table}, "/card_tables/cards/320/moves"},
		"card on hold in a named":  {"cards move 320 --to Next --on-hold --card-table 301 --in 123", []string{card, table}, "/card_tables/cards/320/moves"},
		"card through a wormhole":  {"cards move 320 --to-wormhole 330 --in 123", []string{card, table}, "/card_tables/cards/320/moves"},
		"card to a wormhole's id":  {"cards move 320 --to 330 --in 123", []string{card, table}, "/card_tables/cards/320/moves"},
		"card through an unknown":  {"cards move 320 --to-wormhole 331 --in 123", []string{"does not say where wormhole 331 leads"}, "/card_tables/cards/320/moves"},
		"card copy":                {"cards copy 320 --to-card-table 301", []string{card, table, "the copy"}, "/recordings/320/copies"},
		"card by any id":           {"move 320 --to-card-table 301", []string{card, table}, "/recordings/320/moves"},
		"card copy by any id":      {"copy 320 --to-card-table 301", []string{card, table}, "/recordings/320/copies"},
		"column to a table":        {"cards column move 310 --to-card-table 301", []string{"310 (Doing)", table, "everything in it"}, "/recordings/310/moves"},
		"column to its position":   {"cards column move 310 --position 1 --card-table 301 --in 123", []string{"310 (Doing)", table}, "/card_tables/301/moves"},
		"column copy":              {"cards column copy 310 --to-card-table 301", []string{"310 (Doing)", table}, "/recordings/310/copies"},
		"file within a project":    {"files move 51 --to 43", []string{"51 (Notes)", "43 (Client) is visible"}, "/recordings/51/filing"},
		"folder within a project":  {"files move 41 --to 43", []string{"41 (Internal)", "43 (Client) is visible"}, "/recordings/41/filing"},
		"file to another project":  {"files move 51 --to-folder 93", []string{"51 (Notes)", "93 (Client) is visible"}, "/recordings/51/moves"},
		"file copy":                {"files copy 51 --to-folder 43", []string{"51 (Notes)", "43 (Client) is visible"}, "/recordings/51/copies"},
		"file by any id":           {"move 51 --to-folder 93", []string{"51 (Notes)", "93 (Client) is visible"}, "/recordings/51/moves"},
		"answer to a question":     {"checkins answer move 71 --to-question 62", []string{"71 (Answer)", "62 (Outside?) is visible"}, "/recordings/71/moves"},
		"answer copy":              {"checkins answer copy 71 --to-question 62", []string{"71 (Answer)", "62 (Outside?) is visible"}, "/recordings/71/copies"},
		"answer copied by any id":  {"copy 71 --to-question 62", []string{"71 (Answer)", "62 (Outside?) is visible"}, "/recordings/71/copies"},
		"several, one of them new": {"files copy 53 51 --to-folder 43", []string{"51 (Notes)", "43 (Client) is visible"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			run := func(args string) (*familyTransport, familyRun) {
				transport := clientsTransport()
				return transport, runClientsCommand(t, transport, args)
			}
			for _, flag := range []string{"", " --visible-to-clients=false"} {
				transport, refused := run(tc.args + flag)
				e := refused.failure(t)
				assert.Equal(t, output.CodeUsage, e.Code)
				for _, says := range tc.says {
					assert.Contains(t, e.Message, says)
				}
				assert.Contains(t, e.Hint, "only once the person you work for has agreed")
				assert.Empty(t, transport.posts)
			}

			transport, allowed := run(tc.args + " --visible-to-clients")
			require.NoError(t, allowed.err)
			if tc.posts == "" {
				assert.Len(t, transport.posts, 2)
				assert.Equal(t, 1, strings.Count(allowed.envelope.Summary, clientsSeeItNow))
				return
			}
			require.Len(t, transport.posts, 1)
			assert.Contains(t, transport.posts[0], tc.posts)
			assert.NotContains(t, transport.bodies[0], "visible_to_clients")
			if !strings.Contains(tc.args, "331") {
				assert.Contains(t, allowed.envelope.Summary, "clients can see it")
			}
		})
	}
}

func runClientsCommand(t *testing.T, transport *familyTransport, args string) familyRun {
	t.Helper()
	words := strings.Fields(args)
	switch words[0] {
	case "cards":
		return runFamilyCommand(t, transport, NewCardsCmd(), words[1:]...)
	case "files":
		return runFamilyCommand(t, transport, NewFilesCmd(), words[1:]...)
	case "checkins":
		return runFamilyCommand(t, transport, NewCheckinsCmd(), words[1:]...)
	case "move":
		return runFamilyCommand(t, transport, NewMoveCmd(), words[1:]...)
	}
	return runFamilyCommand(t, transport, NewCopyCmd(), words[1:]...)
}

func TestMovesThatShowClientsNothingNewGoAhead(t *testing.T) {
	shortFilingWait(t)
	for _, args := range []string{
		"cards move 320 --to 310 --in 123",
		"cards move 320 --on-hold --in 123",
		"cards move 321 --to 310 --in 123",
		"cards move 321 --to 315 --in 123",
		"cards done 321 --in 123",
		"cards copy 320",
		"cards column copy 310",
		"cards column move 311 --position 1 --card-table 301 --in 123",
		"files move 51 --to 40",
		"files move 53 --to 41",
		"files move 51 --to-project Dest",
		"files copy 51",
		"files copy 53 --to-folder 93",
		"checkins answer copy 71",
	} {
		t.Run(args, func(t *testing.T) {
			transport := clientsTransport()
			run := runClientsCommand(t, transport, args)
			require.NoError(t, run.err)
			assert.Len(t, transport.posts, 1)
			assert.NotContains(t, run.envelope.Summary, "clients")
		})
	}
}

// What is hidden in the trash stays hidden there when its card table, folder or
// question is shown to clients. Moving or copying it takes it out.
func TestMovesOutOfTheTrashThatWouldShowClientsNeedAnOK(t *testing.T) {
	shortFilingWait(t)
	for args, path := range map[string]string{
		"cards move 321 --to 311 --in 123":         "/card_tables/cards/321",
		"cards move 321 --on-hold --in 123":        "/card_tables/cards/321",
		"cards done 321 --in 123":                  "/card_tables/cards/321",
		"cards copy 321":                           "/card_tables/cards/321",
		"copy 321":                                 "/card_tables/cards/321",
		"files copy 53":                            "/documents/53",
		"files copy 53 --to-project 123":           "/documents/53",
		"files move 53 --to-folder 93":             "/documents/53",
		"cards column copy 311":                    "/card_tables/columns/311",
		"checkins answer copy 72":                  "/question_answers/72",
		"checkins answer move 72 --to-question 63": "/question_answers/72",
	} {
		for _, status := range []string{"trashed", "archived", "drafted"} {
			t.Run(args+" "+status, func(t *testing.T) {
				transport := clientsTransport()
				transport.gets["/questions/63"] = strings.Replace(transport.gets["/questions/62"], `"id":62`, `"id":63`, 1)
				transport.gets["/question_answers/72"] = strings.NewReplacer(`"id":71`, `"id":72`, `"id":61`, `"id":62`).Replace(transport.gets["/question_answers/71"])
				trashed := strings.NewReplacer(`"active"`, fmt.Sprintf("%q", status), `"visible_to_clients":true`, `"visible_to_clients":false`).Replace(transport.gets[path])
				transport.gets[path] = trashed
				e := runClientsCommand(t, transport, args).failure(t)
				assert.Contains(t, e.Message, "is hidden from clients")
				assert.Contains(t, e.Hint, "--visible-to-clients")
				assert.Empty(t, transport.posts)
			})
		}
	}
}

func TestVisibleToClientsNeedsADestination(t *testing.T) {
	for args, says := range map[string]string{
		"cards copy 320 --visible-to-clients":            "needs a destination",
		"cards move 320 --on-hold --visible-to-clients":  "needs a destination",
		"cards column copy 310 --visible-to-clients":     "needs a destination",
		"files copy 51 --visible-to-clients":             "needs a destination",
		"checkins answer copy 71 --visible-to-clients":   "needs a destination",
		"copy 61 --to-project Dest --visible-to-clients": "keeps its own visibility",
	} {
		t.Run(args, func(t *testing.T) {
			transport := clientsTransport()
			assert.Contains(t, runClientsCommand(t, transport, args).failure(t).Message, says)
			assert.Empty(t, transport.posts)
		})
	}
}

func TestCompletingACardOnAnotherTableThatShowsItIsRefused(t *testing.T) {
	transport := clientsTransport()
	e := runClientsCommand(t, transport, "cards done 320 --card-table 301 --in 123").failure(t)
	assert.Contains(t, e.Message, "320 (Budget) is hidden from clients, and 301 (Shared) is visible to them")
	assert.Contains(t, e.Hint, "basecamp cards move 320 --to 315 --visible-to-clients")
	assert.Empty(t, transport.posts)
}

func TestAMoveThatMayHaveShownClientsSaysSo(t *testing.T) {
	shortFilingWait(t)
	for _, args := range []string{"cards move 320 --to-card-table 301", "files copy 51 --to-folder 43"} {
		transport := clientsTransport()
		transport.stuck = map[int64]bool{320: true, 51: true}
		e := runClientsCommand(t, transport, args+" --visible-to-clients").failure(t)
		assert.Equal(t, output.CodeInProgress, e.Code)
		assert.Contains(t, e.Hint, "Clients may be able to see")
	}
}

func TestTodosAndGroupsOutOfTheTrashNeedAnOKToShow(t *testing.T) {
	shortFilingWait(t)
	for typ, path := range map[string]string{"Todo": "todos", "Todolist": "todolists"} {
		for _, args := range []string{"move 5 --to-list 80", "copy 5 --to-list 80", "copy 5"} {
			for status, refused := range map[string]bool{"trashed": true, "archived": true, "active": false} {
				t.Run(typ+" "+args+" "+status, func(t *testing.T) {
					transport := anyTransport(typ, path, "Todolist")
					visible := func(list string) string { return strings.Replace(list, "{", `{"visible_to_clients":true,`, 1) }
					transport.gets["/todolists/70"] = visible(filingListJSON(70, "Home", 123, "Todoset", 7))
					transport.gets["/todolists/80"] = visible(filingListJSON(80, "Shared", 123, "Todoset", 7))
					for _, item := range []string{"/recordings/5", "/" + path + "/5"} {
						transport.gets[item] = strings.Replace(transport.gets[item], `"active"`, fmt.Sprintf("%q", status), 1)
					}
					run := runClientsCommand(t, transport, args)
					if refused {
						assert.Contains(t, run.failure(t).Message, "5 (Thing) is hidden from clients")
						assert.Empty(t, transport.posts)
						return
					}
					require.NoError(t, run.err)
					assert.Len(t, transport.posts, 1)
				})
			}
		}
	}
}

func TestAGroupHiddenInTheTrashNeedsAnOKToUngroupIntoItsVisibleList(t *testing.T) {
	for _, args := range [][]string{{"ungroup", "8"}, {"ungroup", "8", "--list", "4"}} {
		s := newNestingServer()
		s.lists["8"] = nestingList(8, "Binned", "Todolist", 4, 777, map[string]any{"status": "trashed"})
		_, err := runNesting(t, s, NewTodolistgroupsCmd, args...)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "8 (Binned) is hidden from clients, and 4 (Shared) is visible")
		assert.Empty(t, s.writes)

		out, err := runNesting(t, s, NewTodolistgroupsCmd, append(args, "--visible-to-clients")...)
		require.NoError(t, err)
		assert.Len(t, s.writes, 1)
		assert.Contains(t, out, "clients can see them now")
	}
}

func TestAFailedColumnMoveSaysClientsMaySeeIt(t *testing.T) {
	transport := clientsTransport()
	transport.refuse = map[int64]int{301: 500}
	e := runClientsCommand(t, transport, "cards column move 310 --position 1 --card-table 301 --in 123 --visible-to-clients").failure(t)
	assert.Contains(t, e.Hint, "Clients may be able to see it now")

	transport.refuse[301] = 404
	e = runClientsCommand(t, transport, "cards column move 310 --position 1 --card-table 301 --in 123 --visible-to-clients").failure(t)
	assert.Equal(t, output.CodeNotFound, e.Code)
	assert.NotContains(t, e.Hint, "Clients")
}
