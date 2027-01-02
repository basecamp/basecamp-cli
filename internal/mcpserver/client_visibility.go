package mcpserver

import (
	"context"
	"errors"
	"fmt"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/basecamp/mcp/catalog"

	"github.com/basecamp/basecamp-cli/internal/exposure"
)

// A to-do list group or to-do takes on the client visibility of the list it
// goes into, a card or column that of its card table, a document, file or
// folder that of its folder, and a check-in answer that of its question. So a
// move or copy can show clients what was hidden from them.
// Basecamp does that without asking. These actions refuse it unless the call
// sets allow_visible_to_clients, which never reaches Basecamp.
const allowClientsParam = "allow_visible_to_clients"

// allowClientsDescription describes the parameter for an action that moves what.
func allowClientsDescription(what string) string {
	return syntheticSummaryTag + "set to true only once the person you work for has agreed that clients may see it. " +
		"Without it, " + what + " hidden from clients is refused when it would go where they can see it, and nothing is changed. It is checked before the request and not sent to Basecamp."
}

const askBeforeShowingClients = "Nothing was changed. Pick a destination hidden from clients, or ask the person you work for, and pass " + allowClientsParam + " true only once they agree that clients may see it"

// checkedMove is a model operation that puts something somewhere else: the
// parameters naming what moves and where to, and what it moves in words.
type checkedMove struct {
	source, place string
	what          string
	// home names the parameter that stands for place when that is left out.
	home string
	// check returns the refusal for a move that would show clients something.
	check func(ctx context.Context, api API, m checkedMove, sourceID, placeID int64) error
}

// checkedMoves are those operations by ID.
var checkedMoves = map[string]checkedMove{
	"RepositionTodo":          {source: "todoId", place: "parent_id", what: "a to-do", check: refuseShowingTodos},
	"RepositionTodolist":      {source: "todolistId", place: "parent_id", what: "a to-do list or group", check: refuseShowingTodos},
	"RepositionTodolistGroup": {source: "groupId", place: "parent_id", what: "a group", check: refuseShowingTodos},
	"UngroupTodolistGroup":    {source: "groupId", place: "parent_id", what: "a group", check: refuseShowingTodos, home: "todolistId"},
	"MoveCard":                {source: "cardId", place: "column_id", what: "a card", check: refuseShowingPlaced},
	"MoveCardColumn":          {source: "source_id", place: "target_id", what: "a column", check: refuseShowingPlaced},
	"MoveRecordingToVault":    {source: "recordingId", place: "parent_id", what: "a document, file or folder", check: refuseShowingPlaced},
}

// installAllowClientsParam declares allow_visible_to_clients on checkedMoves.
// Each must still be there and take both parameters, so a model sync that
// renames one stops the load instead of leaving it unchecked.
func installAllowClientsParam(cat *catalog.Catalog) error {
	found := 0
	for _, d := range cat.Domains {
		for _, op := range d.Operations {
			m, ok := checkedMoves[op.ID]
			if !ok {
				continue
			}
			found++
			if !takesParam(op, m.source) || !takesParam(op, m.place) || takesParam(op, allowClientsParam) {
				return fmt.Errorf("operation %q must take %q and %q, and not %q", op.ID, m.source, m.place, allowClientsParam)
			}
			if properties, ok := op.Body["properties"].(map[string]any); ok {
				properties[allowClientsParam] = map[string]any{"type": "boolean", "description": allowClientsDescription(m.what)}
				continue
			}
			op.Params = append(op.Params, catalog.Param{
				Name:        allowClientsParam,
				In:          "query",
				Description: allowClientsDescription(m.what),
				Schema:      map[string]any{"type": "boolean"},
			})
		}
	}
	if found != len(checkedMoves) {
		return fmt.Errorf("the model serves %d of the %d operations that need %q", found, len(checkedMoves), allowClientsParam)
	}
	return nil
}

func takesParam(op *catalog.Operation, name string) bool {
	for _, p := range op.Params {
		if p.Name == name {
			return true
		}
	}
	properties, _ := op.Body["properties"].(map[string]any)
	_, ok := properties[name]
	return ok
}

// takeAllowClients reads allow_visible_to_clients and removes it from params.
func takeAllowClients(params map[string]any) (bool, error) {
	raw := params[allowClientsParam]
	delete(params, allowClientsParam)
	if raw == nil {
		return false, nil
	}
	allowed, ok := raw.(bool)
	if !ok {
		return false, fmt.Errorf("parameter %q must be a boolean, got %T", allowClientsParam, raw)
	}
	return allowed, nil
}

// refuseShowingClients stops one of checkedMoves that would show clients what is
// hidden from them, unless the call allows it.
func refuseShowingClients(ctx context.Context, api API, op *catalog.Operation, params map[string]any) error {
	m, ok := checkedMoves[op.ID]
	if !ok {
		return nil
	}
	allowed, err := takeAllowClients(params)
	if err != nil {
		return err
	}
	place := m.place
	if params[place] == nil && m.home != "" {
		place = m.home
	}
	if params[place] == nil {
		if allowed {
			return fmt.Errorf("nothing was changed: %s applies only with a %s to move it to", allowClientsParam, m.place)
		}
		return nil
	}
	// Basecamp reads an ID leniently ("456x"), so one that isn't plain is
	// refused rather than checked as one record and sent on as another.
	placeID, err := recordID(params[place])
	if err != nil {
		return fmt.Errorf("parameter %q: %w", place, err)
	}
	sourceID, err := recordID(params[m.source])
	if err != nil {
		return fmt.Errorf("parameter %q: %w", m.source, err)
	}
	if allowed {
		return nil
	}
	return m.check(ctx, api, m, sourceID, placeID)
}

// refuseShowingPlaced checks a card, column or file going into a column, card
// table or folder.
func refuseShowingPlaced(ctx context.Context, api API, m checkedMove, sourceID, placeID int64) error {
	shown, err := exposure.Check(ctx, api, sourceID, placeID)
	if err != nil {
		return fmt.Errorf("nothing was changed: could not check whether clients would see %s %d in %s %d (a move to another project gives a recording a new ID): %w. "+
			"Pass %s true only once the person you work for agrees that clients may see it", m.source, sourceID, m.place, placeID, err, allowClientsParam)
	}
	if shown == nil {
		return nil
	}
	return errors.New(wouldShowClients(shown.Source.ID, shown.Source.Title, shown.Place.ID, shown.Place.Title))
}

// refuseShowingTodos checks a to-do, list or group going into a list or group.
func refuseShowingTodos(ctx context.Context, api API, m checkedMove, sourceID, parentID int64) error {
	dest, visible, err := clientsSeeInto(ctx, api, parentID)
	if err != nil {
		return fmt.Errorf("nothing was changed: could not read to-do list %d to check whether clients can see it: %w", parentID, err)
	}
	if !visible {
		return nil
	}
	source, err := api.Recordings().Get(ctx, sourceID)
	if err == nil {
		visible, err = clientsSeeRecording(ctx, api, source)
	}
	if err != nil {
		return fmt.Errorf("nothing was changed: could not read %s %d to check whether clients can see it (a move gives a recording a new ID): %w", m.source, sourceID, err)
	}
	if visible {
		return nil
	}
	return errors.New(wouldShowClients(source.ID, source.Title, dest.ID, dest.Title))
}

// refuseMovingAsFile stops move_recording_to_vault from moving anything but a
// document, file or folder. Basecamp would: a to-do goes into another list this
// way, and clients may see it there, unchecked. What can't be found is left to
// Basecamp's answer.
func refuseMovingAsFile(ctx context.Context, api API, op *catalog.Operation, params map[string]any) error {
	if op.ID != "MoveRecordingToVault" {
		return nil
	}
	id, err := recordID(params["recordingId"])
	if err != nil {
		return fmt.Errorf("parameter \"recordingId\": %w", err)
	}
	recording, err := api.Recordings().Get(ctx, id)
	if apiErr, ok := errors.AsType[*basecamp.Error](err); ok && apiErr.Code == basecamp.CodeNotFound {
		return nil
	}
	if err != nil {
		return fmt.Errorf("nothing was changed: could not read recordingId %d: %w", id, err)
	}
	switch string(recording.Type) {
	case "Document", "Upload", "Vault", "CloudFile", "GoogleDocument":
		return nil
	}
	return fmt.Errorf("nothing was changed: %d is a %s, and this action moves only documents, files and folders. "+
		"Use basecamp_recordings move, or for a to-do, to-do list or group within its project, the reposition actions of basecamp_todos", id, recording.Type)
}

func wouldShowClients(id int64, title string, placeID int64, placeTitle string) string {
	return fmt.Sprintf("%d (%s) is hidden from clients, and %d (%s) is visible to them, so this would show it to them with everything in it. %s", id, title, placeID, placeTitle, askBeforeShowingClients)
}

// clientsSeeInto reads the to-do list or group a move or copy names as its
// destination, and whether clients see what goes there. A to-do set shows them
// nothing new: a to-do directly in it is hidden, and a list keeps its own
// visibility. It and anything else that isn't a list answer not found here,
// and are left to Basecamp.
func clientsSeeInto(ctx context.Context, api API, id int64) (*basecamp.Todolist, bool, error) {
	dest, err := api.Todolists().Get(ctx, id)
	if apiErr, ok := errors.AsType[*basecamp.Error](err); ok && apiErr.Code == basecamp.CodeNotFound {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	visible, err := clientsSeeList(ctx, api, dest)
	return dest, visible, err
}

// clientsSeeList reports whether clients can see what is in a to-do list or
// group. A group follows its list, and Basecamp updates it a moment after the
// list, so a group's list answers for it.
func clientsSeeList(ctx context.Context, api API, list *basecamp.Todolist) (bool, error) {
	if list.Parent != nil && list.Parent.Type == "Todolist" {
		return clientsSeeUnder(ctx, api, list.Parent)
	}
	return list.VisibleToClients, nil
}

// clientsSeeRecording reports whether clients can see a to-do, to-do list or
// group.
func clientsSeeRecording(ctx context.Context, api API, recording *basecamp.Recording) (bool, error) {
	if exposure.KeptHidden(recording.Status, recording.VisibleToClients) {
		return false, nil
	}
	if recording.Type == "Todolist" && (recording.Parent == nil || recording.Parent.Type != "Todolist") {
		return recording.VisibleToClients, nil
	}
	return clientsSeeUnder(ctx, api, recording.Parent)
}

// clientsSeeUnder reports whether clients can see what is under a to-do's or
// group's parent: a to-do directly in the to-do set is always hidden.
func clientsSeeUnder(ctx context.Context, api API, parent *basecamp.Parent) (bool, error) {
	if parent == nil || parent.Type != "Todolist" {
		return false, nil
	}
	list, err := api.Todolists().Get(ctx, parent.ID)
	if err != nil {
		return false, err
	}
	return clientsSeeList(ctx, api, list)
}
