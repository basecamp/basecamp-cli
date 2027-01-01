package commands

import (
	"fmt"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/output"
)

// anyItemJSON is a recording in project 123 as both the generic read and its
// own type's read answer it.
func anyItemJSON(id int, typ, parentType string, parentID int) string {
	parent := ""
	if parentType != "" {
		parent = fmt.Sprintf(`,"parent":{"id":%d,"type":%q,"title":"Parent"}`, parentID, parentType)
	}
	return fmt.Sprintf(`{"id":%d,"type":%q,"status":"active","title":"Thing","name":"Thing","subject":"Thing","bucket":{"id":123,"name":"Source","type":"Project"}%s}`, id, typ, parent)
}

// anyTransport serves item 5 at the generic read and its own type's path, the
// filed 50 at that path, and project 999 with one enabled tool of each kind.
func anyTransport(typ, path, parentType string) *familyTransport {
	item := anyItemJSON(5, typ, parentType, 70)
	return &familyTransport{gets: map[string]string{
		"/recordings/5":    item,
		"/" + path + "/5":  item,
		"/" + path + "/50": anyItemJSON(50, typ, parentType, 70),
		"/projects":        `[{"id":123,"name":"Source"},{"id":999,"name":"Dest"}]`,
		"/projects/999": `{"id":999,"name":"Dest","dock":[
			{"name":"message_board","id":901,"title":"Board","enabled":true},
			{"name":"kanban_board","id":902,"title":"Table","enabled":true},
			{"name":"vault","id":903,"title":"Docs","enabled":true},
			{"name":"schedule","id":904,"title":"Schedule","enabled":true},
			{"name":"questionnaire","id":905,"title":"Check-ins","enabled":true},
			{"name":"inbox","id":906,"title":"Forwards","enabled":true},
			{"name":"todoset","id":907,"title":"To-dos","enabled":true}]}`,
		"/card_tables/902":        `{"id":902,"title":"Table","type":"Kanban::Board","bucket":{"id":999,"name":"Dest"}}`,
		"/todosets/907/todolists": "[" + filingListJSON(908, "Only", 999, "Todoset", 907) + "]",
		"/todolists/70":           filingListJSON(70, "Home", 123, "Todoset", 7),
	}}
}

// Every type the SDK says Basecamp files on its own is moved and copied into
// its own kind of place, with no type named.
func TestMoveAndCopyFileEveryKindOfItemWithoutItsType(t *testing.T) {
	shortFilingWait(t)
	cases := []struct {
		typ, path, parentType string
		destination           float64
	}{
		{"Message", "messages", "Message::Board", 901},
		{"Kanban::Card", "card_tables/cards", "Kanban::Column", 902},
		{"Kanban::Column", "card_tables/columns", "Kanban::Board", 902},
		{"Document", "documents", "Vault", 903},
		{"Upload", "uploads", "Vault", 903},
		{"CloudFile", "cloud_files", "Vault", 903},
		{"GoogleDocument", "google_documents", "Vault", 903},
		{"Vault", "vaults", "Vault", 903},
		{"Schedule::Entry", "schedule_entries", "Schedule", 904},
		{"Question", "questions", "Questionnaire", 905},
		{"Inbox::Forward", "inbox_forwards", "Inbox", 906},
		{"Todolist", "todolists", "Todoset", 907},
		{"Todolist", "todolists", "Todolist", 908},
		{"Todo", "todos", "Todolist", 908},
	}
	for _, c := range cases {
		_, filable := basecamp.FilingContainerFor(c.typ, c.parentType)
		require.True(t, filable, c.typ)
		for verb, cmd := range map[string]func() *cobra.Command{"moves": NewMoveCmd, "copies": NewCopyCmd} {
			t.Run(verb+" "+c.typ+" in "+c.parentType, func(t *testing.T) {
				transport := anyTransport(c.typ, c.path, c.parentType)
				run := runFamilyCommand(t, transport, cmd(), "5", "--to-project", "Dest")
				require.NoError(t, run.err)
				require.Len(t, transport.posts, 1)
				assert.Contains(t, transport.posts[0], "/recordings/5/"+verb)
				assert.Equal(t, c.destination, transport.bodies[0]["filing_destination_id"])
				assert.EqualValues(t, 50, run.data(t)["id"])
				assert.EqualValues(t, 5, run.data(t)["source_id"])
			})
		}
	}
}

func TestMoveMovesAWholeToolAndCopyRefusesOne(t *testing.T) {
	shortFilingWait(t)
	transport := anyTransport("Message::Board", "dock/tools", "")
	run := runFamilyCommand(t, transport, NewMoveCmd(), "5", "--to-project", "Dest")
	require.NoError(t, run.err)
	require.Len(t, transport.bodies, 1)
	assert.Equal(t, map[string]any{"destination_project_id": float64(999)}, transport.bodies[0])

	transport = anyTransport("Vault", "dock/tools", "")
	e := runFamilyCommand(t, transport, NewCopyCmd(), "5", "--to-project", "Dest").failure(t)
	assert.Equal(t, output.CodeUsage, e.Code)
	assert.Equal(t, "#5 is a whole tool, which cannot be copied", e.Message)
	assert.Empty(t, transport.posts)
}

func TestCopyWithNoDestinationGoesNextToTheOriginal(t *testing.T) {
	shortFilingWait(t)
	transport := anyTransport("Message", "messages", "Message::Board")
	transport.gets["/message_boards/70"] = `{"id":70,"title":"Home","bucket":{"id":123,"name":"Source"}}`
	run := runFamilyCommand(t, transport, NewCopyCmd(), "5", "--include-comments")
	require.NoError(t, run.err)
	require.Len(t, transport.bodies, 1)
	assert.Equal(t, map[string]any{"filing_destination_id": float64(70), "include_comments": true}, transport.bodies[0])
}

func TestMoveTakesTheItemsURL(t *testing.T) {
	shortFilingWait(t)
	for name, url := range map[string]string{
		"its own":   "https://3.basecamp.com/0099999/buckets/123/messages/5",
		"a comment": "https://3.basecamp.com/0099999/buckets/123/messages/5#__recording_8",
		"generic":   "https://3.basecamp.com/0099999/buckets/123/recordings/5",
	} {
		t.Run(name, func(t *testing.T) {
			transport := anyTransport("Message", "messages", "Message::Board")
			run := runFamilyCommand(t, transport, NewMoveCmd(), url, "--to-board", "https://3.basecamp.com/0099999/buckets/999/message_boards/901", "--to-project", "Dest")
			require.NoError(t, run.err)
			require.Len(t, transport.posts, 1)
			assert.Contains(t, transport.posts[0], "/recordings/5/moves")
		})
	}
}

func TestMoveRefusesBeforeFilingAnything(t *testing.T) {
	for name, c := range map[string]struct {
		typ, parentType string
		args            []string
		code            string
		message, hint   string
	}{
		"two places":           {"Message", "Message::Board", []string{"5", "--to-board", "1", "--to-list", "2"}, output.CodeUsage, "--to-board and --to-list cannot be combined", ""},
		"another kind's place": {"Message", "Message::Board", []string{"5", "--to-list", "2"}, output.CodeUsage, "#5 is a message, which --to-list does not apply to", "--to-board"},
		"a place for a tool":   {"Schedule", "", []string{"5", "--to-list", "2"}, output.CodeUsage, "#5 is a tool, which --to-list does not apply to", "--to-project"},
		"a comment":            {"Comment", "Message", []string{"5", "--to-project", "Dest"}, output.CodeUsage, "#5 is a Comment, which Basecamp does not move on its own", "Message #70 (Parent)"},
		"another project's URL": {"Message", "Message::Board", []string{"https://3.basecamp.com/0099999/buckets/999/messages/5", "--to-project", "Dest"},
			output.CodeUsage, "The message is in project 123", ""},
		"another account's URL": {"Message", "Message::Board", []string{"https://3.basecamp.com/0088888/buckets/123/messages/5", "--to-project", "Dest"},
			output.CodeUsage, "URL is for account", ""},
		"a person's URL": {"Message", "Message::Board", []string{"https://3.basecamp.com/0099999/people/5", "--to-project", "Dest"},
			output.CodeUsage, "Expected a recording ID or URL", ""},
		"an item that is gone": {"Message", "Message::Board", []string{"6", "--to-project", "Dest"}, output.CodeNotFound, "Item not found: 6", "may have been moved"},
	} {
		t.Run(name, func(t *testing.T) {
			transport := anyTransport(c.typ, "messages", c.parentType)
			e := runFamilyCommand(t, transport, NewMoveCmd(), c.args...).failure(t)
			assert.Equal(t, c.code, e.Code)
			assert.Contains(t, e.Message, c.message)
			assert.Contains(t, e.Hint, c.hint)
			assert.Empty(t, transport.posts)
		})
	}
}

// Every destination flag belongs to a kind of item, and every kind's flag is
// there to be used.
func TestAnyDestinationsAreTheFlagsTheItemsTake(t *testing.T) {
	taken := map[string]bool{}
	for typ, parentType := range map[string]string{"Message": "", "Kanban::Card": "", "Document": "", "Schedule::Entry": "", "Question": "", "Question::Answer": "", "Inbox::Forward": "", "Todolist": "", "Todo": ""} {
		filing, ok := anyFilingFor(&basecamp.Recording{Type: basecamp.RecordingType(typ), Parent: &basecamp.Parent{Type: basecamp.RecordingType(parentType)}})
		require.True(t, ok, typ)
		taken[filing.flag] = true
	}
	offered := map[string]bool{}
	for _, d := range anyDestinations {
		offered[d.flag] = true
	}
	assert.Equal(t, offered, taken)
}
