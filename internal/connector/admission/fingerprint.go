package admission

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

// Fingerprint names what one verdict's trust rested on: the sha256, in hex,
// of the canonical JSON of where people stand in connect.json for a trigger
// in bucket. The people are the verdict's performer, its requester and the
// author of the words it trusted (Verdict.PolicyPeople). For each it is
// whether they are the operator, their role, whether they are an allowed
// agent, and whether this bucket's Ping entry lets them in; beside that, the
// trust mode, whether the project is served, and the one project setting
// the trigger turns on (allow_assignments for an assignment,
// watch_completions for a completion, listen_campfires for a Campfire line).
// It holds nothing the run adds (the agent's own id, --project, whether it
// hears Pings, whether the projects could be read), which a reader checks
// on its own.
//
// A request kept for a session past the moment it was admitted is let
// through only while the fingerprint for the same people and trigger is
// unchanged: whoever was taken out of the Ping, off the allowlist, or out of
// the allowed agents since is not answered, and neither is a Campfire line
// once the project stops listening to it. Anything about other people, other
// projects, other Pings, other settings or the agent caps leaves a waiting
// request alone, so adding a colleague to the allowlist withholds nothing.
//
// Canonical means a set is written in one order: people and Campfire ids are
// sorted, on a copy, and a person named twice counts once. It is not a
// signature and guards no secret: the ledger it is kept in is the operator's
// own file.
func (p Policy) Fingerprint(bucket int64, trigger Trigger, people ...int64) string {
	type person struct {
		ID int64 `json:"id"`
		// Owner is the operator who approved the connection, whom some
		// rules (an assignment without allow_assignments) trust alone.
		Owner  bool `json:"owner,omitempty"`
		Role   Role `json:"role"`
		Agent  bool `json:"agent,omitempty"`
		InPing bool `json:"in_ping,omitempty"`
	}
	project, served := p.Projects[bucket]
	canonical := struct {
		Mode             TrustMode `json:"mode"`
		Served           bool      `json:"served"`
		People           []person  `json:"people"`
		AllowAssignments *bool     `json:"allow_assignments,omitempty"`
		WatchCompletions *bool     `json:"watch_completions,omitempty"`
		ListenCampfires  *[]int64  `json:"listen_campfires,omitempty"`
	}{Mode: p.Trust.Mode, Served: served}
	for _, id := range sortedIDs(people) {
		canonical.People = append(canonical.People, person{
			ID:     id,
			Owner:  id == p.Trust.OperatorID,
			Role:   p.Trust.roleOf(id),
			Agent:  p.Trust.allowsAgent(id),
			InPing: p.pingParticipant(bucket, id),
		})
	}
	switch trigger {
	case TriggerAssigned:
		canonical.AllowAssignments = &p.Trust.AllowAssignments
	case TriggerCompleted:
		canonical.WatchCompletions = &project.WatchCompletions
	case TriggerCampfire:
		listening := sortedIDs(project.ListenCampfires)
		canonical.ListenCampfires = &listening
	case TriggerMentioned, TriggerSubscribed, TriggerBoosted, TriggerPinged:
		// Each turns on its people alone: no project setting opens it.
	}
	// Every field is a string, a number, a bool or an id list: nothing in it
	// can fail to marshal.
	data, err := json.Marshal(canonical)
	if err != nil {
		panic("admission: a policy that cannot be written as JSON: " + err.Error())
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// sortedIDs is a sorted copy of ids, with repeats taken out: a set.
func sortedIDs(ids []int64) []int64 {
	if len(ids) == 0 {
		return nil
	}
	return slices.Compact(slices.Sorted(slices.Values(ids)))
}
