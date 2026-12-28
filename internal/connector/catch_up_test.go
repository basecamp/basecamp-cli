package connector

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/connector/admission"
)

// askedAt is when testEvent's requests were made.
var askedAt = time.Date(2026, 9, 16, 10, 0, 0, 0, time.UTC)

const catchUpColleague int64 = 5150

func catchUpPolicy(allowlist ...int64) admission.Policy {
	return admission.Policy{
		AgentID: 999,
		Trust:   admission.Trust{Mode: admission.TrustAllowlist, OperatorID: adapterOperatorID, AllowlistIDs: allowlist},
	}
}

// catchUpOptions is a run that started after the request was made, catching up
// on four hours.
func catchUpOptions(ledger *Ledger, out *bytes.Buffer, after time.Duration) HandoffOptions {
	opts := handoffOptions(ledger, out)
	opts.Started = askedAt.Add(after)
	opts.CatchUp = 4 * time.Hour
	opts.Policy = catchUpPolicy(catchUpColleague)
	return opts
}

// admitAt admits a colleague's request at a moment, under a policy.
func admitAt(t *testing.T, ledger *Ledger, id int64, at time.Time, policy admission.Policy) {
	t.Helper()
	seenRecord(t, ledger, id)
	policy.Projects = map[int64]admission.Project{adapterBucketID: {}}
	v := admittedVerdict(id, 0, "recording:1")
	v.RequesterID = catchUpColleague
	v.PolicyPeople = []int64{catchUpColleague}
	v.PolicyFingerprint = policy.Fingerprint(adapterBucketID, v.Trigger, v.PolicyPeople...)
	now := ledger.now
	ledger.now = func() time.Time { return at }
	_, err := ledger.Admission().Commit(context.Background(), v)
	ledger.now = now
	require.NoError(t, err)
}

func assertHandedOff(t *testing.T, ledger *Ledger, out *bytes.Buffer, want bool) {
	t.Helper()
	lines := handedOffLines(t, out)
	reason := ReasonBeforeThisRun
	if want {
		reason = ReasonHandedOff
		require.Len(t, lines, 1)
		assert.True(t, askedAt.Equal(lines[0].AskedAt), "the line says when it was asked: %s", lines[0].AskedAt)
	} else {
		assert.Empty(t, lines)
	}
	r := getRecord(t, ledger, 1)
	assert.Equal(t, StateDiscarded, r.State)
	assert.Equal(t, reason, r.Reason)
}

// What was asked while the connector was down is handed off by the run that
// starts next, up to its catch-up and not a second past it.
func TestARequestMadeWhileTheConnectorWasDownIsHandedOff(t *testing.T) {
	for name, tc := range map[string]struct {
		after   time.Duration
		catchUp time.Duration
		want    bool
	}{
		"two minutes before":                {2 * time.Minute, 4 * time.Hour, true},
		"exactly the catch-up":              {4 * time.Hour, 4 * time.Hour, true},
		"a second past it":                  {4*time.Hour + time.Second, 4 * time.Hour, false},
		"overnight, set to a day":           {14 * time.Hour, 24 * time.Hour, true},
		"turned off, within the grace":      {time.Minute, 0, true},
		"turned off, past the grace":        {time.Minute + time.Second, 0, false},
		"shorter than the grace, within it": {time.Minute, 10 * time.Second, true},
	} {
		t.Run(name, func(t *testing.T) {
			ledger := newTestLedger(t)
			var out bytes.Buffer
			opts := catchUpOptions(ledger, &out, tc.after)
			opts.CatchUp = tc.catchUp
			admitAt(t, ledger, 1, opts.Started.Add(time.Second), opts.Policy)
			require.NoError(t, handOffReady(context.Background(), opts))
			assertHandedOff(t, ledger, &out, tc.want)
		})
	}
}

// A run can stop between admitting a request and handing it off. The next one
// picks it up, unless whoever asked no longer stands where they did: the
// verdict was made under trust that has changed since.
func TestARequestAnEarlierRunAdmittedIsHandedOffOnlyUnderTheSameTrust(t *testing.T) {
	for name, tc := range map[string]struct {
		after  time.Duration
		change func(*HandoffOptions)
		want   bool
	}{
		"nothing changed":            {time.Hour, func(*HandoffOptions) {}, true},
		"somebody else was let in":   {time.Hour, func(o *HandoffOptions) { o.Policy = catchUpPolicy(catchUpColleague, 7) }, true},
		"the requester was removed":  {time.Hour, func(o *HandoffOptions) { o.Policy = catchUpPolicy(7) }, false},
		"removed, but only just now": {30 * time.Second, func(o *HandoffOptions) { o.Policy = catchUpPolicy(7) }, true},
		"past the catch-up":          {5 * time.Hour, func(*HandoffOptions) {}, false},
	} {
		t.Run(name, func(t *testing.T) {
			ledger := newTestLedger(t)
			var out bytes.Buffer
			opts := catchUpOptions(ledger, &out, tc.after)
			admitAt(t, ledger, 1, askedAt.Add(time.Second), opts.Policy)
			tc.change(&opts)
			require.NoError(t, handOffReady(context.Background(), opts))
			assertHandedOff(t, ledger, &out, tc.want)
		})
	}
}

// A record from before verdicts kept what they rested on can't be checked
// against today's trust, so it keeps the one-minute rule it had.
func TestARequestAdmittedBeforeVerdictsKeptTheirTrustIsNotCaughtUpOn(t *testing.T) {
	ledger := newTestLedger(t)
	var out bytes.Buffer
	ledger.now = func() time.Time { return askedAt }
	admitOn(t, ledger, 1, "recording:1")
	require.NoError(t, handOffReady(context.Background(), catchUpOptions(ledger, &out, time.Hour)))
	assertHandedOff(t, ledger, &out, false)
}

// What this run admits was judged under the trust that holds now: a project's
// settings changing between the verdict and the handoff does not lose it.
func TestARequestThisRunAdmittedIsJudgedByItsAgeAlone(t *testing.T) {
	ledger := newTestLedger(t)
	var out bytes.Buffer
	opts := catchUpOptions(ledger, &out, time.Hour)
	admitAt(t, ledger, 1, opts.Started.Add(time.Second), opts.Policy)
	opts.Policy = catchUpPolicy(7)
	require.NoError(t, handOffReady(context.Background(), opts))
	assertHandedOff(t, ledger, &out, true)
}

// A second start does not hand off again what the first one did.
func TestACaughtUpRequestIsHandedOffOnceAcrossStarts(t *testing.T) {
	ledger := newTestLedger(t)
	var out bytes.Buffer
	first := catchUpOptions(ledger, &out, time.Hour)
	admitAt(t, ledger, 1, first.Started.Add(time.Second), first.Policy)
	require.NoError(t, handOffReady(context.Background(), first))
	second := catchUpOptions(ledger, &out, 2*time.Hour)
	fresh, err := ledger.RecordSeen(context.Background(), testEvent(1), LanePoll)
	require.NoError(t, err)
	assert.False(t, fresh, "the feed serves it again, and the ledger knows it")
	require.NoError(t, handOffReady(context.Background(), second))
	assertHandedOff(t, ledger, &out, true)
}

// The skill tells people how far back a start goes, and its workers to look
// before they answer a late request.
func TestTheSkillSaysWhatAStartPicksUp(t *testing.T) {
	skill := readConnectSkill(t, "SKILL.md")
	assert.Contains(t, skill, "made at most 4 hours before (`--catch-up`")
	assert.NotContains(t, skill, "not picked up later")
	assert.NotContains(t, skill, "starts from the present")
	assert.Contains(t, readConnectSkill(t, "subagent.md"), "When `asked_at` is more than a few minutes ago")

	file, err := os.ReadFile(filepath.Join("setup", "file.go"))
	require.NoError(t, err)
	assert.Contains(t, string(file), "const DefaultCatchUp = 4 * time.Hour", "a changed default is changed in the skill too")
}
