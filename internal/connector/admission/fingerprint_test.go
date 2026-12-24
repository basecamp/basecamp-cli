package admission

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The fingerprint names where one request's people stood, for its bucket and
// trigger. Taking one of them off the allowlist, out of the allowed agents or
// out of the Ping changes it, and so does the trust mode or the one project
// setting the trigger turns on. Writing the same sets in another order does
// not, and neither does anything about anyone or anything else.
func TestAPolicyFingerprintTurnsOnTheRequestsOwnPeopleAndTrigger(t *testing.T) {
	const (
		otherPing int64 = 2085958522
		colleague int64 = 7007
		guest     int64 = 7008
		peer      int64 = 9001
	)
	policy := func() Policy {
		p := basePolicy()
		p.Trust = Trust{Mode: TrustAllowlist, OperatorID: operatorID, AllowlistIDs: []int64{allowedID, allowedID + 1}, AgentIDs: []int64{peer, peer + 1}}
		p.Projects[servedProj] = Project{Class: "internal", ListenCampfires: []int64{11, 12}}
		p.Pings = map[int64]PingTrust{pingID: {Participants: []int64{guest, memberID}}, otherPing: {Participants: []int64{guest}}}
		return p
	}
	type request struct {
		bucket  int64
		trigger Trigger
		people  []int64
	}
	requests := map[string]request{
		"an allowlisted person's mention": {servedProj, TriggerMentioned, []int64{allowedID}},
		"the operator's assignment":       {servedProj, TriggerAssigned, []int64{operatorID}},
		"a completion":                    {watchedProj, TriggerCompleted, []int64{operatorID}},
		"a Campfire line":                 {servedProj, TriggerCampfire, []int64{allowedID}},
		"an allowed agent's mention":      {servedProj, TriggerMentioned, []int64{peer}},
		"a guest's line in a Ping":        {pingID, TriggerMentioned, []int64{guest}},
	}
	base := map[string]string{}
	for name, r := range requests {
		base[name] = policy().Fingerprint(r.bucket, r.trigger, r.people...)
		assert.Len(t, base[name], 64, "sha256, hex")
		assert.Equal(t, base[name], policy().Fingerprint(r.bucket, r.trigger, append(r.people, r.people...)...),
			"%s: a person named twice counts once", name)
	}
	assert.NotEqual(t, base["an allowlisted person's mention"], base["a Campfire line"], "the trigger is part of it")

	reordered := policy()
	reordered.Trust.AllowlistIDs = []int64{allowedID + 1, allowedID}
	reordered.Trust.AgentIDs = []int64{peer + 1, peer}
	reordered.Projects[servedProj] = Project{Class: "internal", ListenCampfires: []int64{12, 11}}
	reordered.Pings[pingID] = PingTrust{Participants: []int64{memberID, guest}}
	for name, r := range requests {
		assert.Equal(t, base[name], reordered.Fingerprint(r.bucket, r.trigger, r.people...), "%s: a set written in another order is the same set", name)
	}
	assert.Equal(t, []int64{allowedID + 1, allowedID}, reordered.Trust.AllowlistIDs, "the policy itself is not sorted in place")

	// What the run adds, and never the file, is no part of it: the scope and
	// the Pings a run hears are checked on their own.
	run := policy()
	run.Buckets, run.HearsPings = []int64{servedProj}, false
	for name, r := range requests {
		assert.Equal(t, base[name], run.Fingerprint(r.bucket, r.trigger, r.people...), name)
	}

	all := func() []string {
		names := make([]string, 0, len(requests))
		for name := range requests {
			names = append(names, name)
		}
		return names
	}()
	for name, tc := range map[string]struct {
		change  func(*Policy)
		changes []string // the requests whose fingerprint it changes; every other one keeps its own
	}{
		"the requester taken off the allowlist": {func(p *Policy) { p.Trust.AllowlistIDs = []int64{allowedID + 1} },
			[]string{"an allowlisted person's mention", "a Campfire line"}},
		"the guest taken out of the Ping": {func(p *Policy) { p.Pings[pingID] = PingTrust{Participants: []int64{memberID}} },
			[]string{"a guest's line in a Ping"}},
		"the agent no longer allowed": {func(p *Policy) { p.Trust.AgentIDs = []int64{peer + 1} },
			[]string{"an allowed agent's mention"}},
		"the trust mode":          {func(p *Policy) { p.Trust.Mode = TrustProject }, all},
		"assignments allowed":     {func(p *Policy) { p.Trust.AllowAssignments = true }, []string{"the operator's assignment"}},
		"completions not watched": {func(p *Policy) { p.Projects[watchedProj] = Project{Class: "internal"} }, []string{"a completion"}},
		"a Campfire stops":        {func(p *Policy) { p.Projects[servedProj] = Project{Class: "internal", ListenCampfires: []int64{11}} }, []string{"a Campfire line"}},
		"the project unserved":    {func(p *Policy) { delete(p.Projects, servedProj) }, []string{"an allowlisted person's mention", "the operator's assignment", "a Campfire line", "an allowed agent's mention"}},
		"the operator handed over, the old one kept on the allowlist": {func(p *Policy) {
			p.Trust.OperatorID, p.Trust.AllowlistIDs = colleague, append(p.Trust.AllowlistIDs, operatorID)
		}, []string{"the operator's assignment", "a completion"}},
		"a colleague allowlisted":  {func(p *Policy) { p.Trust.AllowlistIDs = append(p.Trust.AllowlistIDs, colleague) }, nil},
		"another agent allowed":    {func(p *Policy) { p.Trust.AgentIDs = append(p.Trust.AgentIDs, peer+5) }, nil},
		"someone else out of Ping": {func(p *Policy) { p.Pings[pingID] = PingTrust{Participants: []int64{guest}} }, nil},
		"another Ping's entry":     {func(p *Policy) { delete(p.Pings, otherPing) }, nil},
		"the agent caps":           {func(p *Policy) { p.Trust.AgentDailyCap, p.Trust.AgentThreadCap = 3, 2 }, nil},
		"a project's class":        {func(p *Policy) { p.Projects[servedProj] = Project{Class: "client", ListenCampfires: []int64{11, 12}} }, nil},
		"another project served":   {func(p *Policy) { p.Projects[servedProj+1000] = Project{Class: "internal"} }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			p := policy()
			tc.change(&p)
			for _, req := range all {
				r := requests[req]
				got := p.Fingerprint(r.bucket, r.trigger, r.people...)
				if slices.Contains(tc.changes, req) {
					assert.NotEqual(t, base[req], got, req)
				} else {
					assert.Equal(t, base[req], got, "%s is none of this change's business", req)
				}
			}
		})
	}
}

// A verdict carries the fingerprint of where its people stood in the policy
// it was decided under, the served projects as they were read for that
// decision: the one a session queue compares against later. A verdict with
// no trigger carries none.
func TestAVerdictCarriesThePolicyItWasDecidedUnder(t *testing.T) {
	live := map[int64]Project{servedProj: {Class: "internal", ListenCampfires: []int64{77}}}
	f := newFakeReads()
	f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", operatorID, mentionOf(t, agentID))
	// The admitter starts with the project unserved; the live read serves it.
	started := basePolicy()
	delete(started.Projects, servedProj)
	a := newAdmitter(t, started, f, WithServed(func() (map[int64]Project, error) { return live, nil }))

	v := decide(t, a, Event{ID: eventID, EventType: "card.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
	require.Equal(t, StateAdmitted, v.State)
	decided := basePolicy()
	decided.Projects = live
	assert.Equal(t, decided.Fingerprint(servedProj, v.Trigger, operatorID, v.RequesterID), v.PolicyFingerprint)
	assert.NotEqual(t, started.Fingerprint(servedProj, v.Trigger, operatorID, v.RequesterID), v.PolicyFingerprint,
		"the projects read for the decision, not the ones the admitter started with")

	discarded := decide(t, a, Event{ID: eventID + 1, EventType: "card.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID + 1})
	require.NotEqual(t, StateAdmitted, discarded.State)
	assert.Empty(t, discarded.PolicyFingerprint, "no trigger, nothing to keep for a session")
}

// Words someone else wrote, moved in by the operator, are the author's
// request as much as the operator's: the author is one of the verdict's
// people, so taking them off the allowlist withholds it, though the
// requester named is the operator who moved the words in.
func TestAVerdictsPeopleIncludeTheAuthorItTrusted(t *testing.T) {
	policy := basePolicy()
	policy.Trust = Trust{Mode: TrustAllowlist, OperatorID: operatorID, AllowlistIDs: []int64{allowedID}}
	f := newFakeReads()
	f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", allowedID, mentionOf(t, agentID))
	a := newAdmitter(t, policy, f)

	v := decide(t, a, Event{ID: eventID, EventType: "card.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
	require.Equal(t, StateAdmitted, v.State)
	assert.Equal(t, operatorID, v.RequesterID, "an operator's words stay the operator's request")
	assert.Equal(t, sortedIDs([]int64{operatorID, allowedID}), v.PolicyPeople)
	assert.Equal(t, policy.Fingerprint(servedProj, v.Trigger, v.PolicyPeople...), v.PolicyFingerprint)

	revoked := policy
	revoked.Trust.AllowlistIDs = nil
	assert.NotEqual(t, revoked.Fingerprint(servedProj, v.Trigger, v.PolicyPeople...), v.PolicyFingerprint,
		"the author taken off the allowlist")
}
