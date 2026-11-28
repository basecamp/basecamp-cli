package admission

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The fingerprint names the rules a bucket's verdict was made under. Taking
// someone out of that Ping, or any other change to who may drive the agent
// there, changes it; writing the same sets in another order does not, and
// neither does a change that belongs to another bucket.
func TestAPolicyFingerprintChangesWithTheRulesAndNotWithTheirOrder(t *testing.T) {
	const otherPing int64 = 2085958522
	policy := func() Policy {
		p := basePolicy()
		p.Trust = Trust{Mode: TrustAllowlist, OperatorID: operatorID, AllowlistIDs: []int64{allowedID, allowedID + 1}, AgentIDs: []int64{9001, 9002}}
		p.Projects[servedProj] = Project{Class: "internal", ListenCampfires: []int64{11, 12}}
		p.Pings = map[int64]PingTrust{pingID: {Participants: []int64{memberID, memberID + 1}}, otherPing: {Participants: []int64{memberID}}}
		return p
	}
	buckets := []int64{servedProj, watchedProj, pingID, otherPing}
	base := map[int64]string{}
	for _, b := range buckets {
		base[b] = policy().Fingerprint(b)
		assert.Len(t, base[b], 64, "sha256, hex")
		assert.Equal(t, base[b], policy().Fingerprint(b), "the same policy, the same fingerprint")
	}
	assert.NotEqual(t, base[servedProj], base[watchedProj], "each bucket's own entry is in its fingerprint")
	assert.NotEqual(t, base[pingID], base[otherPing])

	reordered := policy()
	reordered.Trust.AllowlistIDs = []int64{allowedID + 1, allowedID}
	reordered.Trust.AgentIDs = []int64{9002, 9001}
	reordered.Projects[servedProj] = Project{Class: "internal", ListenCampfires: []int64{12, 11}}
	reordered.Pings[pingID] = PingTrust{Participants: []int64{memberID + 1, memberID}}
	for _, b := range buckets {
		assert.Equal(t, base[b], reordered.Fingerprint(b), "a set written in another order is the same set")
	}
	assert.Equal(t, []int64{allowedID + 1, allowedID}, reordered.Trust.AllowlistIDs, "the policy itself is not sorted in place")

	// What the run adds, and never the file, is no part of it: the scope and
	// the Pings a run hears are checked on their own.
	run := policy()
	run.Buckets, run.HearsPings = []int64{servedProj}, false
	for _, b := range buckets {
		assert.Equal(t, base[b], run.Fingerprint(b))
	}

	everywhere := buckets
	for name, tc := range map[string]struct {
		change  func(*Policy)
		changes []int64 // the buckets whose fingerprint it changes; every other one keeps its own
	}{
		"a Ping participant revoked": {func(p *Policy) { p.Pings[pingID] = PingTrust{Participants: []int64{memberID}} }, []int64{pingID}},
		"a Ping's entry removed":     {func(p *Policy) { delete(p.Pings, otherPing) }, []int64{otherPing}},
		"an operator removed":        {func(p *Policy) { p.Trust.AllowlistIDs = []int64{allowedID} }, everywhere},
		"the trust mode":             {func(p *Policy) { p.Trust.Mode = TrustProject }, everywhere},
		"an allowed agent removed":   {func(p *Policy) { p.Trust.AgentIDs = []int64{9001} }, everywhere},
		"assignments allowed":        {func(p *Policy) { p.Trust.AllowAssignments = true }, everywhere},
		"a project unserved":         {func(p *Policy) { delete(p.Projects, watchedProj) }, []int64{watchedProj}},
		"a project's settings":       {func(p *Policy) { p.Projects[watchedProj] = Project{Class: "internal"} }, []int64{watchedProj}},
		"a Campfire stops listening": {func(p *Policy) { p.Projects[servedProj] = Project{Class: "internal", ListenCampfires: []int64{11}} }, []int64{servedProj}},
		"another project served":     {func(p *Policy) { p.Projects[servedProj+1000] = Project{Class: "internal"} }, nil},
		"another Ping allowed":       {func(p *Policy) { p.Pings[otherPing+1] = PingTrust{Participants: []int64{memberID}} }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			p := policy()
			tc.change(&p)
			for _, b := range buckets {
				if slices.Contains(tc.changes, b) {
					assert.NotEqual(t, base[b], p.Fingerprint(b), "bucket %d", b)
				} else {
					assert.Equal(t, base[b], p.Fingerprint(b), "bucket %d is none of this change's business", b)
				}
			}
		})
	}
}

// A verdict carries the fingerprint of the policy it was decided under, the
// served projects as they were read for that decision: the one a session
// queue compares against later.
func TestAVerdictCarriesThePolicyItWasDecidedUnder(t *testing.T) {
	live := map[int64]Project{servedProj: {Class: "internal", ListenCampfires: []int64{77}}}
	f := newFakeReads()
	f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", operatorID, mentionOf(t, agentID))
	a := newAdmitter(t, basePolicy(), f, WithServed(func() (map[int64]Project, error) { return live, nil }))

	v := decide(t, a, Event{ID: eventID, EventType: "card.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
	require.Equal(t, StateAdmitted, v.State)
	decided := basePolicy()
	decided.Projects = map[int64]Project{servedProj: {Class: "internal", ListenCampfires: []int64{77}}}
	assert.Equal(t, decided.Fingerprint(servedProj), v.PolicyFingerprint)
	assert.NotEqual(t, basePolicy().Fingerprint(servedProj), v.PolicyFingerprint, "the projects read for the decision, not the ones the admitter started with")
}
