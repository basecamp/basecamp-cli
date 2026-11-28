package admission

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The fingerprint names the policy a verdict was made under. Taking someone
// out of a Ping, or any other change to who may drive the agent or where,
// changes it; writing the same sets in another order does not.
func TestAPolicyFingerprintChangesWithTheRulesAndNotWithTheirOrder(t *testing.T) {
	const otherPing int64 = 2085958522
	policy := func() Policy {
		p := basePolicy()
		p.Trust = Trust{Mode: TrustAllowlist, OperatorID: operatorID, AllowlistIDs: []int64{allowedID, allowedID + 1}, AgentIDs: []int64{9001, 9002}}
		p.Projects[servedProj] = Project{Class: "internal", ListenCampfires: []int64{11, 12}}
		p.Pings = map[int64]PingTrust{pingID: {Participants: []int64{memberID, memberID + 1}}, otherPing: {Participants: []int64{memberID}}}
		return p
	}
	base := policy().Fingerprint()
	assert.Len(t, base, 64, "sha256, hex")
	assert.Equal(t, base, policy().Fingerprint(), "the same policy, the same fingerprint")

	reordered := policy()
	reordered.Trust.AllowlistIDs = []int64{allowedID + 1, allowedID}
	reordered.Trust.AgentIDs = []int64{9002, 9001}
	reordered.Projects[servedProj] = Project{Class: "internal", ListenCampfires: []int64{12, 11}}
	reordered.Pings[pingID] = PingTrust{Participants: []int64{memberID + 1, memberID}}
	assert.Equal(t, base, reordered.Fingerprint(), "a set written in another order is the same set")
	assert.Equal(t, []int64{allowedID + 1, allowedID}, reordered.Trust.AllowlistIDs, "the policy itself is not sorted in place")

	// What the run adds, and never the file, is no part of it: the scope and
	// the Pings a run hears are checked on their own.
	run := policy()
	run.Buckets, run.HearsPings = []int64{servedProj}, false
	assert.Equal(t, base, run.Fingerprint())

	for name, change := range map[string]func(*Policy){
		"a Ping participant revoked": func(p *Policy) { p.Pings[pingID] = PingTrust{Participants: []int64{memberID}} },
		"a Ping's entry removed":     func(p *Policy) { delete(p.Pings, otherPing) },
		"an operator removed":        func(p *Policy) { p.Trust.AllowlistIDs = []int64{allowedID} },
		"the trust mode":             func(p *Policy) { p.Trust.Mode = TrustProject },
		"an allowed agent removed":   func(p *Policy) { p.Trust.AgentIDs = []int64{9001} },
		"assignments allowed":        func(p *Policy) { p.Trust.AllowAssignments = true },
		"a project unserved":         func(p *Policy) { delete(p.Projects, watchedProj) },
		"a project's settings":       func(p *Policy) { p.Projects[watchedProj] = Project{Class: "internal"} },
		"a Campfire stops listening": func(p *Policy) { p.Projects[servedProj] = Project{Class: "internal", ListenCampfires: []int64{11}} },
	} {
		t.Run(name, func(t *testing.T) {
			p := policy()
			change(&p)
			assert.NotEqual(t, base, p.Fingerprint())
		})
	}
}

// A verdict carries the fingerprint of the policy it was decided under, the
// served projects as they were read for that decision: the one a session
// queue compares against later.
func TestAVerdictCarriesThePolicyItWasDecidedUnder(t *testing.T) {
	live := map[int64]Project{servedProj: {Class: "internal"}}
	f := newFakeReads()
	f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", operatorID, mentionOf(t, agentID))
	a := newAdmitter(t, basePolicy(), f, WithServed(func() (map[int64]Project, error) { return live, nil }))

	v := decide(t, a, Event{ID: eventID, EventType: "card.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
	require.Equal(t, StateAdmitted, v.State)
	decided := basePolicy()
	decided.Projects = map[int64]Project{servedProj: {Class: "internal"}}
	assert.Equal(t, decided.Fingerprint(), v.PolicyFingerprint)
	assert.NotEqual(t, basePolicy().Fingerprint(), v.PolicyFingerprint, "the projects read for the decision, not the ones the admitter started with")
}
