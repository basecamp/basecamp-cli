package mcpserver

import (
	"context"
	"errors"
	"fmt"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/basecamp/mcp/catalog"
)

// A to-do list group or to-do takes on the client visibility of the list it
// goes into, so a move or copy can show clients what was hidden from them.
// Basecamp does that without asking. These actions refuse it unless the call
// sets allow_visible_to_clients, which never reaches Basecamp.
const allowClientsParam = "allow_visible_to_clients"

const allowClientsDescription = syntheticSummaryTag + "set to true only once the person you work for has agreed that clients may see it. " +
	"Without it, a to-do, to-do list or group hidden from clients is refused when it would go where they can see it, and nothing is changed. It is checked before the request and not sent to Basecamp."

const askBeforeShowingClients = "Nothing was changed. Use a list hidden from clients, or ask the person you work for, and pass " + allowClientsParam + " true only once they agree that clients may see it"

// parentMoves are the model operations whose parent_id puts a to-do, list or
// group somewhere else, by operation ID, with the parameter naming what moves.
var parentMoves = map[string]string{
	"RepositionTodo":          "todoId",
	"RepositionTodolist":      "todolistId",
	"RepositionTodolistGroup": "groupId",
	"UngroupTodolistGroup":    "groupId",
}

// installAllowClientsParam declares allow_visible_to_clients on parentMoves.
// Each must still be there and take a parent_id, so a model sync that renames
// one stops the load instead of leaving it unchecked.
func installAllowClientsParam(cat *catalog.Catalog) error {
	found := 0
	for _, d := range cat.Domains {
		for _, op := range d.Operations {
			source, ok := parentMoves[op.ID]
			if !ok {
				continue
			}
			found++
			if !takesParam(op, source) || !takesParam(op, "parent_id") || takesParam(op, allowClientsParam) {
				return fmt.Errorf("operation %q must take %q and \"parent_id\", and not %q", op.ID, source, allowClientsParam)
			}
			if properties, ok := op.Body["properties"].(map[string]any); ok {
				properties[allowClientsParam] = map[string]any{"type": "boolean", "description": allowClientsDescription}
				continue
			}
			op.Params = append(op.Params, catalog.Param{
				Name:        allowClientsParam,
				In:          "query",
				Description: allowClientsDescription,
				Schema:      map[string]any{"type": "boolean"},
			})
		}
	}
	if found != len(parentMoves) {
		return fmt.Errorf("the model serves %d of the %d operations that need %q", found, len(parentMoves), allowClientsParam)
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

// refuseShowingClients stops one of parentMoves that would show clients what is
// hidden from them, unless the call allows it.
func refuseShowingClients(ctx context.Context, api API, op *catalog.Operation, params map[string]any) error {
	name, ok := parentMoves[op.ID]
	if !ok {
		return nil
	}
	allowed, err := takeAllowClients(params)
	if err != nil {
		return err
	}
	if params["parent_id"] == nil {
		if allowed {
			return fmt.Errorf("nothing was changed: %s applies only with a parent_id to move it to", allowClientsParam)
		}
		return nil
	}
	// Basecamp reads an ID leniently ("456x"), so one that isn't plain is
	// refused rather than checked as one record and sent on as another.
	parentID, err := recordID(params["parent_id"])
	if err != nil {
		return fmt.Errorf("parameter \"parent_id\": %w", err)
	}
	sourceID, err := recordID(params[name])
	if err != nil {
		return fmt.Errorf("parameter %q: %w", name, err)
	}
	if allowed {
		return nil
	}

	dest, visible, err := clientsSeeInto(ctx, api, parentID)
	if err != nil {
		return fmt.Errorf("nothing was changed: could not read parent_id %d to check whether clients can see it: %w", parentID, err)
	}
	if !visible {
		return nil
	}
	source, err := api.Recordings().Get(ctx, sourceID)
	if err == nil {
		visible, err = clientsSeeRecording(ctx, api, source)
	}
	if err != nil {
		return fmt.Errorf("nothing was changed: could not read %s %d to check whether clients can see it (a move gives a recording a new ID): %w", name, sourceID, err)
	}
	if visible {
		return nil
	}
	return errors.New(wouldShowClients(source.ID, source.Title, dest))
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

func wouldShowClients(id int64, title string, dest *basecamp.Todolist) string {
	return fmt.Sprintf("%d (%s) is hidden from clients, and %d (%s) is visible to them, so this would show it to them with everything in it. %s", id, title, dest.ID, dest.Title, askBeforeShowingClients)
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
