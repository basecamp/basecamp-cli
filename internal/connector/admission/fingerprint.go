package admission

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

// Fingerprint names the rules a verdict was made under: the sha256, in hex,
// of the policy's canonical JSON. That is what connect.json decides from —
// Trust, Projects and Pings — and nothing the run adds (the agent's own id,
// --project, whether it hears Pings, whether the projects could be read),
// which a reader of the fingerprint checks on its own.
//
// A request kept for a session past the moment it was admitted is let
// through only while the policy it is read under still has this fingerprint:
// someone taken out of a Ping, or off the allowlist, since the verdict is not
// handed what they asked for.
//
// Canonical means a set is written in one order: every id list is sorted,
// on a copy, and maps marshal with their keys sorted already. So rewriting
// connect.json with the same people in another order changes nothing, and
// any real change to who or where changes it. It is not a signature and
// guards no secret: the ledger it is kept in is the operator's own file.
func (p Policy) Fingerprint() string {
	canonical := struct {
		Trust    Trust               `json:"trust"`
		Projects map[int64]Project   `json:"projects,omitempty"`
		Pings    map[int64]PingTrust `json:"pings,omitempty"`
	}{Trust: p.Trust, Projects: map[int64]Project{}, Pings: map[int64]PingTrust{}}
	canonical.Trust.AllowlistIDs = sortedIDs(p.Trust.AllowlistIDs)
	canonical.Trust.AgentIDs = sortedIDs(p.Trust.AgentIDs)
	for bucket, project := range p.Projects {
		project.ListenCampfires = sortedIDs(project.ListenCampfires)
		canonical.Projects[bucket] = project
	}
	for ping, entry := range p.Pings {
		entry.Participants = sortedIDs(entry.Participants)
		canonical.Pings[ping] = entry
	}
	// Every field is a string, a number, a bool, an id list or a map keyed
	// by id: nothing in it can fail to marshal.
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
