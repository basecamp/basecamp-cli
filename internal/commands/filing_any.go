package commands

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/config"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// NewMoveCmd creates the move command, which moves any item Basecamp moves on
// its own, given only its ID or URL.
func NewMoveCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "move <id|url>",
		Short: "Move any item to another project by ID or URL",
		Long: `Move an item to another project, as the web's Move… does, without saying what
kind of item it is: the command reads it first.

  basecamp move 789 --to-project "Marketing"
  basecamp move https://3.basecamp.com/0000123/buckets/456/messages/789 --to-project "Marketing"

It moves cards and card table columns, messages, to-dos, to-do lists and
groups, documents, files and folders, schedule entries, check-in questions and
answers, and email forwards, plus whole tools from a project's dock.

--to-project alone needs a project with one place for the item, such as one
card table for a card. When it has several, name one with the flag for that
kind of place: --to-card-table, --to-list and so on.

An item hidden from clients goes where they can see it, such as into a folder,
list or card table visible to them, only with --visible-to-clients.

To reorder an item, or move it within its project and keep its ID, use its own
command, such as basecamp cards move --to or basecamp files move --to.

The command waits for Basecamp to finish the move and shows the item where it
landed, under a new ID.`,
		Example: `  basecamp move 789 --to-project "Marketing"
  basecamp move 789 --to-project "Marketing" --to-card-table "Roadmap"`,
		Args: cobra.ExactArgs(1),
		Annotations: map[string]string{"agent_notes": "Use it when you have an ID or URL but not the item's type; it behaves as that type's own move does with the same flags. " +
			"--to-project <project> (ID or name) is usually enough; an ambiguous error lists the places to choose from and the flag that names one. A --to-<place> flag of another kind than the item's is refused before anything moves. " +
			"Output is the moved item: data.id is its NEW id and data.source_id the old one. Write to the new id; the old id stops taking changes, and moving it again answers not_found. " +
			"Comments, card steps and replies move only with the item they are on. " +
			anyVisibilityNotes +
			"A tool's ID or URL (a message board, a card table) moves the whole tool with everything in it. " +
			"An in_progress error names its filing: do not move it again; basecamp filings show <filing id> gives its new id once it lands."},
		RunE: func(cmd *cobra.Command, args []string) error {
			return fileAnything(cmd, basecamp.FilingMove, args[0], false)
		},
	}
	addAnyDestinationFlags(cmd, "Move")
	return guardFilingFlags(cmd)
}

// NewCopyCmd creates the copy command, which copies any item Basecamp copies
// on its own, given only its ID or URL.
func NewCopyCmd() *cobra.Command {
	var includeComments bool

	cmd := &cobra.Command{
		Use:   "copy <id|url>",
		Short: "Copy any item by ID or URL",
		Long: `Copy an item, as the web's Copy… does, without saying what kind of item it is:
the command reads it first. The original stays where it is.

With no destination, the copy goes next to the original:
  basecamp copy 789
  basecamp copy 789 --to-project "Marketing" --include-comments
  basecamp copy https://3.basecamp.com/0000123/buckets/456/messages/789 --to-project "Marketing"

It copies cards and card table columns, messages, to-dos, to-do lists and
groups, documents, files and folders, schedule entries, check-in questions and
answers, and email forwards. Whole tools cannot be copied.

--to-project alone needs a project with one place for the item, such as one
card table for a card. When it has several, name one with the flag for that
kind of place: --to-card-table, --to-list and so on.

An item hidden from clients is copied to where they can see it, such as into a
folder, list or card table visible to them, only with --visible-to-clients.

Basecamp makes the copy in the background; the command waits for it and shows
the new item.`,
		Example: `  basecamp copy 789 --to-project "Marketing"
  basecamp copy 789 --to-project "Marketing" --to-card-table "Roadmap"`,
		Args: cobra.ExactArgs(1),
		Annotations: map[string]string{"agent_notes": "Use it when you have an ID or URL but not the item's type; it behaves as that type's own copy does with the same flags. " +
			"With no destination the copy goes next to the original. An ambiguous error lists the places to choose from and the flag that names one. A --to-<place> flag of another kind than the item's is refused before anything is copied. " +
			"Output is the new item; its id is data.id and the original's is data.source_id. " +
			anyVisibilityNotes +
			"Comments, card steps and replies are not copied on their own, and neither are whole tools. " +
			"Never re-run a copy that reported in_progress or a may-have-started error: each run makes another copy; check an in_progress one with basecamp filings show <filing id>."},
		RunE: func(cmd *cobra.Command, args []string) error {
			return fileAnything(cmd, basecamp.FilingCopy, args[0], includeComments)
		},
	}
	addAnyDestinationFlags(cmd, "Copy")
	cmd.Flags().BoolVar(&includeComments, "include-comments", false, "Copy the item's comments too")
	return guardFilingFlags(cmd)
}

// anyDestinations are the flags that name the place an item goes into, spelled
// as each kind's own move and copy commands spell them, so what those say
// about a flag holds here too.
var anyDestinations = []struct{ flag, place, items string }{
	{"to-board", "message board", "a message"},
	{"to-card-table", "card table", "a card or column"},
	{"to-folder", "folder", "a document, file or folder"},
	{"to-inbox", "Email Forwards", "an email forward"},
	{"to-list", "to-do list", "a to-do or group"},
	{"to-question", "check-in question", "a check-in answer"},
	{"to-questionnaire", "Automatic Check-ins", "a check-in question"},
	{"to-schedule", "schedule", "a schedule entry"},
	{"to-todoset", "To-dos", "a to-do list"},
}

func addAnyDestinationFlags(cmd *cobra.Command, verb string) {
	cmd.Flags().String("to-project", "", verb+" the item into this project (ID or name)")
	for _, d := range anyDestinations {
		cmd.Flags().String(d.flag, "", fmt.Sprintf("For %s: the %s to %s it into (ID, URL, or a name with --to-project)", d.items, d.place, strings.ToLower(verb)))
	}
	cmd.Flags().Bool(visibleToClientsFlag, false, "For a card, column, file, folder, to-do, group or check-in answer: allow one hidden from clients to become visible to them")
}

const anyVisibilityNotes = "A card or column takes on its card table's visibility to clients, a document, file or folder its folder's, a to-do or group its list's and a check-in answer its question's, " +
	"so one hidden from clients is refused when it would go where they can see it. " +
	"Never add --visible-to-clients on your own: it shows the item, its comments and everything in it to clients, so ask the person first. " +
	"A public link on a destination list shows a to-do or group to anyone who has the link, and nothing here detects one. "

// todoGroupNoun names a to-do list group in messages.
const todoGroupNoun = "to-do group"

// anyFiling is how one kind of item moves and copies: the --to-<place> flag it
// takes besides --to-project, and the run its own commands make.
type anyFiling struct {
	noun string
	flag string
	// shows is set when it takes on the visibility to clients of where it goes.
	shows bool
	run   func(cmd *cobra.Command, kind basecamp.FilingType, id, toProject, toPlace string, includeComments bool) error
}

// anyFilingFor picks how a recording is filed from its type and parent. It
// reports false for a recording Basecamp does not file on its own.
func anyFilingFor(recording *basecamp.Recording) (anyFiling, bool) {
	typ := string(recording.Type)
	switch {
	case recording.Parent == nil && (slices.Contains(movableToolTypes, typ) || typ == "Door"):
		return anyFiling{noun: "tool", run: fileAnyTool}, true
	case typ == "Kanban::Card":
		return anyFiling{noun: "card", flag: "to-card-table", shows: true, run: fileAnyCard}, true
	case typ == "Todo":
		return anyFiling{noun: "to-do", flag: "to-list", shows: true, run: func(cmd *cobra.Command, kind basecamp.FilingType, id, toProject, toList string, includeComments bool) error {
			return fileTodos(cmd, kind, []string{id}, toProject, toList, includeComments)
		}}, true
	case typ == "Todolist" && recording.Parent != nil && recording.Parent.Type == "Todolist":
		return anyFiling{noun: todoGroupNoun, flag: "to-list", shows: true, run: func(cmd *cobra.Command, kind basecamp.FilingType, id, toProject, toList string, includeComments bool) error {
			return fileTodolist(cmd, kind, id, "", todolistDestination{toProject: toProject, toList: toList, visibleToClients: flagValue(cmd, visibleToClientsFlag) == "true"}, includeComments)
		}}, true
	case typ == "Todolist":
		return anyFiling{noun: "to-do list", flag: "to-todoset", run: func(cmd *cobra.Command, kind basecamp.FilingType, id, toProject, toTodoset string, includeComments bool) error {
			return fileTodolist(cmd, kind, id, "", todolistDestination{toProject: toProject, toTodoset: toTodoset}, includeComments)
		}}, true
	}
	for _, fam := range []filingFamily{messageFamily(), filesFamily(), columnFamily(), scheduleEntryFamily(), questionFamily(), answerFamily(), forwardFamily()} {
		if slices.Contains(fam.types, typ) {
			return anyFiling{noun: fam.noun, flag: fam.into.flag[len("--"):], shows: fam.follows != "", run: func(cmd *cobra.Command, kind basecamp.FilingType, id, toProject, toPlace string, includeComments bool) error {
				return runFamilyFiling(cmd, fam, kind, []string{id}, toProject, toPlace, includeComments)
			}}, true
		}
	}
	return anyFiling{}, false
}

func fileAnyCard(cmd *cobra.Command, kind basecamp.FilingType, id, toProject, toCardTable string, includeComments bool) error {
	if kind == basecamp.FilingCopy {
		return copyCardToCardTable(cmd, id, "", toProject, toCardTable, includeComments)
	}
	if err := validateFilingFlags(toProject, toCardTable); err != nil {
		return err
	}
	cardID, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid card ID")
	}
	app := appctx.FromContext(cmd.Context())
	return moveCardToCardTable(cmd, app, newFollowUpScope(app), cardID, "", "", toProject, toCardTable)
}

func fileAnyTool(cmd *cobra.Command, kind basecamp.FilingType, id, toProject, _ string, _ bool) error {
	if kind == basecamp.FilingCopy {
		return output.ErrUsageHint(
			fmt.Sprintf("#%s is a whole tool, which cannot be copied", id),
			"Copy the items in it one at a time, or move the tool with: basecamp move "+id+" --to-project <project>",
		)
	}
	if toProject == "" {
		return output.ErrUsage("--to-project needs a project ID or name")
	}
	return moveToolToProject(cmd, "", id, toProject)
}

// anyFilingURLKinds are the kinds of URL that name a recording. The other
// kinds name something with IDs of its own (a person, a project, a webhook),
// which could be another recording's. Those Basecamp does not file on their
// own are here so that the refusal can say what the item is.
func anyFilingURLKinds() []string {
	kinds := []string{"recordings", "cards", "todos", "todolists",
		"comments", "steps", "replies", "lines", "doors"}
	for _, fam := range []filingFamily{messageFamily(), filesFamily(), columnFamily(), scheduleEntryFamily(), questionFamily(), answerFamily(), forwardFamily()} {
		kinds = append(kinds, fam.urlKinds...)
	}
	return append(kinds, toolURLKinds...)
}

// fileAnything moves or copies the item arg names. It reads the item to learn
// its type, then hands over to what that type's own command runs, which reads
// and checks it again: the generic read has no moved item's new ID, and not
// every field a filing needs.
func fileAnything(cmd *cobra.Command, kind basecamp.FilingType, arg string, includeComments bool) error {
	var places []string
	for _, d := range anyDestinations {
		if cmd.Flags().Changed(d.flag) {
			places = append(places, d.flag)
		}
	}
	if len(places) > 1 {
		return output.ErrUsage(fmt.Sprintf("--%s and --%s cannot be combined: an item goes into one place", places[0], places[1]))
	}
	if kind == basecamp.FilingMove && len(places) == 0 && !cmd.Flags().Changed("to-project") {
		return missingArg(cmd, "--to-project")
	}

	app := appctx.FromContext(cmd.Context())
	accountGiven := app.Config.AccountID != ""
	if err := ensureAccount(cmd, app); err != nil {
		return err
	}
	if !accountGiven {
		// The type's own run reads its follow-up scope after this, when the
		// account no longer reads as one only this process knows.
		if app.Config.Sources == nil {
			app.Config.Sources = map[string]string{}
		}
		app.Config.Sources["account_id"] = string(config.SourcePrompt)
	}

	ref, err := parseFilingRefOf(app, arg, "recording", "such as …/messages/<id> or …/card_tables/cards/<id>", anyFilingURLKinds())
	if err != nil {
		return err
	}
	id := strconv.FormatInt(ref.id, 10)
	recording, err := app.Account().Recordings().Get(cmd.Context(), ref.id)
	if err != nil {
		if sdkErr := basecamp.AsError(err); sdkErr.Code == basecamp.CodeNotFound {
			return output.ErrNotFoundHint("Item", id,
				"It may have been moved, which gives an item a new ID, or deleted. If it moved, open it in Basecamp and pass its current URL")
		}
		return convertSDKError(err)
	}

	filing, ok := anyFilingFor(recording)
	if !ok {
		verb := "move"
		if kind == basecamp.FilingCopy {
			verb = "copy"
		}
		refusal := output.ErrUsage(fmt.Sprintf("#%s is a %s, which Basecamp does not %s on its own", id, recording.Type, verb))
		if parent := recording.Parent; parent != nil {
			refusal.Hint = fmt.Sprintf("It goes with what it is in: %s #%d (%s)", parent.Type, parent.ID, parent.Title)
		}
		return refusal
	}
	if len(places) == 1 && places[0] != filing.flag {
		hint := "Use --to-project <project>"
		if filing.flag != "" {
			hint += " or --" + filing.flag + " <id|url>"
		}
		return output.ErrUsageHint(fmt.Sprintf("#%s is a %s, which --%s does not apply to", id, filing.noun, places[0]), hint)
	}
	if cmd.Flags().Changed(visibleToClientsFlag) && !filing.shows {
		return output.ErrUsage(fmt.Sprintf("#%s is a %s, which keeps its own visibility to clients, so --visible-to-clients does not apply to it", id, filing.noun))
	}
	if ref.project != "" && recording.Bucket != nil {
		if err := rejectProjectConflict(cmd, app, filing.noun, "", ref.project, recording.Bucket.ID); err != nil {
			return err
		}
	}

	var toPlace string
	if filing.flag != "" {
		toPlace = flagValue(cmd, filing.flag)
	}
	return filing.run(cmd, kind, id, flagValue(cmd, "to-project"), toPlace, includeComments)
}
