package admission

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

// Fingerprint names the rules a verdict in bucket was made under: the
// sha256, in hex, of the canonical JSON of what connect.json decides that
// bucket's requests from — Trust, the bucket's own project entry, and the
// bucket's own Ping entry — and nothing the run adds (the agent's own id,
// --project, whether it hears Pings, whether the projects could be read),
// which a reader of the fingerprint checks on its own.
//
// A request kept for a session past the moment it was admitted is let
// through only while the policy it is read under still has this fingerprint
// for its bucket: someone taken out of the Ping, or off the allowlist, or a
// Campfire the project stopped listening to, since the verdict is not handed
// what they asked for. Another project, or another Ping, is none of its
// business: serving one more project, or changing another's settings, leaves
// a waiting request alone. A Ping's participants reach the agent there and
// nowhere else (PingTrust), so no other bucket's request turns on them.
//
// Canonical means a set is written in one order: every id list is sorted,
// on a copy. So rewriting connect.json with the same people in another order
// changes nothing, and any real change to who or where changes it. An entry
// that is absent is written as absent, not as an empty one, so removing a
// project's entry changes it too. It is not a signature and guards no
// secret: the ledger it is kept in is the operator's own file.
func (p Policy) Fingerprint(bucket int64) string {
	canonical := struct {
		Trust   Trust      `json:"trust"`
		Project *Project   `json:"project,omitempty"`
		Ping    *PingTrust `json:"ping,omitempty"`
	}{Trust: p.Trust}
	canonical.Trust.AllowlistIDs = sortedIDs(p.Trust.AllowlistIDs)
	canonical.Trust.AgentIDs = sortedIDs(p.Trust.AgentIDs)
	if project, ok := p.Projects[bucket]; ok {
		project.ListenCampfires = sortedIDs(project.ListenCampfires)
		canonical.Project = &project
	}
	if entry, ok := p.Pings[bucket]; ok {
		entry.Participants = sortedIDs(entry.Participants)
		canonical.Ping = &entry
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
