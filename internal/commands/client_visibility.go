package commands

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/exposure"
	"github.com/basecamp/basecamp-cli/internal/output"
)

// A card or column takes on the client visibility of the card table it goes
// into, a document, file or folder that of its folder, and a check-in answer
// that of its question. Basecamp shows clients what was hidden from them that
// way without asking, so these commands refuse it without --visible-to-clients.

func addVisibleToClientsFlag(cmd *cobra.Command, noun string) {
	cmd.Flags().Bool(visibleToClientsFlag, false, "Allow a "+noun+" hidden from clients to become visible to them")
}

// clientVisibilityNotes tells an agent that noun follows place, and when to
// pass --visible-to-clients.
func clientVisibilityNotes(noun, place string) string {
	return fmt.Sprintf("A %s takes on its %s's visibility to clients, so one hidden from clients is refused when it would go into a %s they can see. ", noun, place, place) +
		"Never add --visible-to-clients on your own: it shows the " + noun + " and its comments to clients, so ask the person first."
}

func (fam filingFamily) visibilityNotes() string {
	return clientVisibilityNotes(fam.noun, fam.follows)
}

func visibleToClientsNeedsDestination(flags ...string) error {
	return output.ErrUsageHint("--visible-to-clients needs a destination",
		"Name where it goes with "+strings.Join(flags, " or ")+", or drop --visible-to-clients")
}

// shownBy names what filing a recording would show to clients.
func shownBy(kind basecamp.FilingType, noun string) string {
	switch {
	case kind == basecamp.FilingCopy:
		return "the copy"
	case noun == "column" || noun == "file":
		return "it and everything in it"
	}
	return "the " + noun + " and its comments"
}

// checkShowsClients reports whether putting a recording in a card table,
// column, folder or question shows it to clients who can't see it now, and
// refuses that without --visible-to-clients. what names what they would see.
func checkShowsClients(cmd *cobra.Command, app *appctx.App, sourceID, placeID int64, what string) (bool, error) {
	allowed := flagValue(cmd, visibleToClientsFlag) == "true"
	shown, err := exposure.Check(cmd.Context(), app.Account(), sourceID, placeID)
	if errors.Is(err, exposure.ErrUnknownDestination) {
		if allowed {
			return false, nil
		}
		return false, output.ErrUsageHint(
			fmt.Sprintf("Basecamp does not say where wormhole %d leads, so whether clients can see the card there is unknown", placeID),
			"Pass --visible-to-clients only once the person you work for has agreed that clients may see it")
	}
	if err != nil {
		return false, err
	}
	if shown == nil {
		return false, nil
	}
	if !allowed {
		return false, showsClientsError(shown.Source.ID, shown.Source.Title, shown.Place.ID, shown.Place.Title, clientPlaceNoun(shown.Place), what)
	}
	return true, nil
}

// showsClientsError refuses to put something hidden from clients where they can
// see it. what names what would be shown to them.
func showsClientsError(id int64, name string, placeID int64, placeName, placeNoun, what string) error {
	return output.ErrUsageHint(
		fmt.Sprintf("%d (%s) is hidden from clients, and %d (%s) is visible to them, so %s would be too", id, name, placeID, placeName, what),
		"Pick a "+placeNoun+" hidden from clients. Pass --visible-to-clients only once the person you work for has agreed that clients may see it",
	)
}

func clientPlaceNoun(place *basecamp.Recording) string {
	switch string(place.Type) {
	case "Kanban::Board":
		return "card table"
	case "Vault":
		return "folder"
	case "Question":
		return "question"
	}
	return "place"
}

// mayShowClients adds to the error of a move that wasn't confirmed that clients
// may see what moved.
func mayShowClients(err error, exposes bool) error {
	if err == nil || !exposes || refusedBeforeFiling(output.AsError(err)) {
		return err
	}
	return sayClientsMaySee(err, "it")
}

// refuseDoneShowingClients refuses to complete a card where clients would newly
// see it: in another card table's Done, or out of the trash.
func refuseDoneShowingClients(cmd *cobra.Command, app *appctx.App, cardID, columnID int64) error {
	_, err := checkShowsClients(cmd, app, cardID, columnID, "the card and its comments")
	if refusal, ok := errors.AsType[*output.Error](err); ok && refusal.Code == output.CodeUsage {
		refusal.Hint = fmt.Sprintf("Once the person you work for has agreed that clients may see it, use: basecamp cards move %d --to %d --visible-to-clients", cardID, columnID)
	}
	return err
}
