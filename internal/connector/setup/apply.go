package setup

import (
	"errors"
	"fmt"
	"slices"

	"github.com/basecamp/basecamp-cli/internal/connector/admission"
)

// Changes is what one setup run asks to change. A zero field leaves the
// file's value alone, so setup can be run again to serve another project
// without restating everything else.
type Changes struct {
	// Trust is the trust mode, "" to keep the file's.
	Trust admission.TrustMode
	// Allow replaces the allowlist when non-empty: the people trusted as
	// operators besides the operator. It implies allowlist mode unless the
	// same run asks for project mode, which admits the project's members as
	// participants beside them.
	Allow []int64
	// AllowAssignments turns the allowlist's assignment opt-in on or off.
	// Nil keeps the file's, except in a run that passes Allow, which
	// restates the opt-in with the list it covers: off unless set here.
	// SetOperator drops a kept one that is left covering nobody.
	AllowAssignments *bool

	// AllowAgents adds agents allowed to wake this one by @mentioning it;
	// DisallowAgents removes them. The list is kept across runs, like the
	// served projects.
	AllowAgents    []int64
	DisallowAgents []int64
	// AgentThreadCap and AgentDailyCap set the agent loop caps; nil keeps
	// the file's. Zero restores the default.
	AgentThreadCap *int
	AgentDailyCap  *int

	// AllowInPing lets people reach the agent in one Ping alone, as
	// participants there; DisallowInPing takes them out. Kept across runs,
	// like the allowed agents.
	AllowInPing    []PingPerson
	DisallowInPing []PingPerson

	// Serve are the project (bucket) ids to serve. A project already served
	// keeps its class and watch_completions.
	Serve []int64
	// Classes sets a served project's class; an empty class clears it.
	Classes map[int64]string
	// WatchCompletions turns watch_completions on (true) or off (false) for
	// a served project.
	WatchCompletions map[int64]bool
	// Campfires sets whether a served project's Campfire hears trusted lines
	// without a mention. Omitted Campfires keep their settings.
	Campfires map[Campfire]bool
	// Remove stops serving projects.
	Remove []int64

	// AckBoost sets how the connector acknowledges a request; nil keeps the
	// file's.
	AckBoost *AckBoost
	// CatchUp sets how far back a start catches up; nil keeps what the file
	// says.
	CatchUp *CatchUp
}

// Campfire identifies a Campfire within a served project.
type Campfire struct {
	Project int64
	ID      int64
}

// PingPerson is a person in one Ping.
type PingPerson struct {
	Ping   int64
	Person int64
}

// Apply returns f with ch applied. f is not modified. Everything that can
// be refused without the network is refused here; the result still has to
// pass Validate, which Save runs.
func Apply(f File, ch Changes) (File, error) {
	out := f
	out.Projects = make(map[int64]admission.Project, len(f.Projects))
	for id, r := range f.Projects {
		r.ListenCampfires = slices.Clone(r.ListenCampfires)
		out.Projects[id] = r
	}
	out.Trust.AllowlistIDs = slices.Clone(f.Trust.AllowlistIDs)

	var err error
	if err = applyTrust(&out.Trust, ch); err != nil {
		return File{}, err
	}
	if err := applyAssignmentOptIn(&out.Trust, ch); err != nil {
		return File{}, err
	}
	if err := applyAgents(&out.Trust, ch); err != nil {
		return File{}, err
	}
	if out.Pings, err = applyPings(f.Pings, ch); err != nil {
		return File{}, err
	}
	if ch.AckBoost != nil {
		if err := ch.AckBoost.Validate(); err != nil {
			return File{}, fmt.Errorf("--ack-boost: %w", err)
		}
		// The default is written as no key at all, which a CLI that
		// predates the key still reads.
		out.AckBoost = nil
		if *ch.AckBoost != (AckBoost{Content: DefaultAckContent}) {
			ack := *ch.AckBoost
			out.AckBoost = &ack
		}
	}
	if ch.CatchUp != nil {
		if err := ch.CatchUp.Validate(); err != nil {
			return File{}, fmt.Errorf("--catch-up: %w", err)
		}
		// As for the acknowledgement: the default is written as no key.
		out.CatchUp = nil
		if *ch.CatchUp != CatchUp(DefaultCatchUp) {
			window := *ch.CatchUp
			out.CatchUp = &window
		}
	}

	for _, id := range ch.Remove {
		if slices.Contains(ch.Serve, id) {
			return File{}, fmt.Errorf("project %d is both served and removed in one run", id)
		}
		delete(out.Projects, id) // no longer serving a project that was not served is already done
	}
	for _, id := range ch.Serve {
		if id <= 0 {
			return File{}, fmt.Errorf("serve: %d is not a project id", id)
		}
		if _, served := out.Projects[id]; !served {
			// A project already served keeps its class and watch_completions;
			// serving it again is not a reset.
			out.Projects[id] = admission.Project{}
		}
	}
	for id, class := range ch.Classes {
		r, ok := out.Projects[id]
		if !ok {
			return File{}, fmt.Errorf("class for project %d: the project is not served; serve it with --serve %d", id, id)
		}
		if class != "" && !ValidClass(class) {
			return File{}, fmt.Errorf("class %q for project %d: use lowercase letters, digits, - or _, at most 40", class, id)
		}
		r.Class = class
		out.Projects[id] = r
	}
	for id, on := range ch.WatchCompletions {
		r, ok := out.Projects[id]
		if !ok {
			return File{}, fmt.Errorf("watch_completions for project %d: the project is not served; serve it with --serve %d", id, id)
		}
		r.WatchCompletions = on
		out.Projects[id] = r
	}

	for fire, on := range ch.Campfires {
		r, served := out.Projects[fire.Project]
		if !served {
			return File{}, fmt.Errorf("Campfire %d: project %d is not served; serve it with --serve %d", fire.ID, fire.Project, fire.Project)
		}
		if fire.ID <= 0 {
			return File{}, fmt.Errorf("%d is not a Campfire id", fire.ID)
		}
		if on && !slices.Contains(r.ListenCampfires, fire.ID) {
			r.ListenCampfires = append(r.ListenCampfires, fire.ID)
			slices.Sort(r.ListenCampfires)
		} else if !on {
			r.ListenCampfires = slices.DeleteFunc(r.ListenCampfires, func(id int64) bool { return id == fire.ID })
		}
		out.Projects[fire.Project] = r
	}
	return out, nil
}

func applyTrust(t *admission.Trust, ch Changes) error {
	mode := ch.Trust
	if len(ch.Allow) > 0 {
		switch mode {
		case "":
			mode = admission.TrustAllowlist
		case admission.TrustAllowlist, admission.TrustProject:
		default:
			return fmt.Errorf("--allow names operators besides the operator, which trust mode %q does not have", mode)
		}
	}
	if mode == "" {
		return nil
	}
	switch mode {
	case admission.TrustOperator:
		// Leaving allowlist mode drops the list: admission refuses a list
		// outside its mode, and a list kept "for later" is trust nobody
		// can see.
		t.AllowlistIDs = nil
	case admission.TrustProject:
		// Operators named beside the members, optionally: a run that names
		// none keeps the ones named before, as setup keeps whatever a run
		// does not pass.
		if len(ch.Allow) > 0 {
			t.AllowlistIDs = sortedIDs(ch.Allow)
		}
	case admission.TrustAllowlist:
		if len(ch.Allow) > 0 {
			t.AllowlistIDs = sortedIDs(ch.Allow)
		}
		if len(t.AllowlistIDs) == 0 {
			return errors.New("allowlist mode needs at least one --allow <person-id>")
		}
	default:
		return fmt.Errorf("unknown trust mode %q: use operator, allowlist or project", mode)
	}
	t.Mode = mode
	return nil
}

// sortedIDs is ids sorted and deduplicated, or nil for none.
func sortedIDs(ids []int64) []int64 {
	if len(ids) == 0 {
		return nil
	}
	out := slices.Clone(ids)
	slices.Sort(out)
	return slices.Compact(out)
}

// applyAssignmentOptIn sets the opt-in that lets the allowlist's people
// assign the agent work. It rides with the --allow that names them: a run
// that passes --allow restates it, off unless this run sets it, so whoever a
// new list names gains assignments only when asked, with no comparison to
// what the file held before. Setting it needs someone named.
func applyAssignmentOptIn(t *admission.Trust, ch Changes) error {
	switch {
	case ch.AllowAssignments != nil:
		t.AllowAssignments = *ch.AllowAssignments
	case len(ch.Allow) > 0:
		t.AllowAssignments = false
	}
	if len(t.AllowlistIDs) == 0 {
		if ch.AllowAssignments != nil && *ch.AllowAssignments {
			return errors.New("--allow-assignments-from-authorized opts in the people the allowlist names, and after this run it names nobody")
		}
		t.AllowAssignments = false
	}
	return nil
}

// applyAgents adds and removes allowed agents and sets the loop caps. A cap
// is held to 0 (the default) through admission.MaxAgentCap: there is no
// setting that turns the loop protection off.
func applyAgents(t *admission.Trust, ch Changes) error {
	ids := slices.Clone(t.AgentIDs)
	for _, id := range ch.AllowAgents {
		if id <= 0 {
			return fmt.Errorf("--allow-agent: %d is not a Person id", id)
		}
		if slices.Contains(ch.DisallowAgents, id) {
			return fmt.Errorf("agent %d is both allowed and disallowed in one run", id)
		}
		ids = append(ids, id)
	}
	ids = slices.DeleteFunc(ids, func(id int64) bool { return slices.Contains(ch.DisallowAgents, id) })
	t.AgentIDs = sortedIDs(ids)
	for _, c := range []struct {
		flag  string
		value *int
		field *int
	}{
		{"--agent-thread-cap", ch.AgentThreadCap, &t.AgentThreadCap},
		{"--agent-daily-cap", ch.AgentDailyCap, &t.AgentDailyCap},
	} {
		if c.value == nil {
			continue
		}
		if *c.value < 0 || *c.value > admission.MaxAgentCap {
			return fmt.Errorf("%s %d: use 1 to %d, or 0 for the default", c.flag, *c.value, admission.MaxAgentCap)
		}
		*c.field = *c.value
	}
	return nil
}

// applyPings returns the Ping entries with ch's people let in and taken out,
// a fresh map that shares nothing with pings. A Ping nobody is let into is no
// entry, and none at all is nil, so the key stays out of the file.
func applyPings(pings map[int64]admission.PingTrust, ch Changes) (map[int64]admission.PingTrust, error) {
	people := map[int64][]int64{}
	for id, entry := range pings {
		people[id] = slices.Clone(entry.Participants)
	}
	for _, pp := range ch.AllowInPing {
		switch {
		case pp.Ping <= 0 || pp.Person <= 0:
			return nil, fmt.Errorf("--allow-in-ping %d:%d: expected <ping-id>:<person-id>", pp.Ping, pp.Person)
		case slices.Contains(ch.DisallowInPing, pp):
			return nil, fmt.Errorf("person %d is both let into Ping %d and taken out in one run", pp.Person, pp.Ping)
		}
		people[pp.Ping] = append(people[pp.Ping], pp.Person)
	}
	for _, pp := range ch.DisallowInPing {
		people[pp.Ping] = slices.DeleteFunc(people[pp.Ping], func(id int64) bool { return id == pp.Person })
	}
	var out map[int64]admission.PingTrust
	for id, ids := range people {
		if len(ids) == 0 {
			continue
		}
		if out == nil {
			out = map[int64]admission.PingTrust{}
		}
		out[id] = admission.PingTrust{Participants: sortedIDs(ids)}
	}
	return out, nil
}

// SetOperator records the operator. When the allowlist then names nobody
// besides them, the assignment opt-in has nobody left to cover. Kept from an
// earlier run, it is dropped: the operator assigns without one, and keeping
// it would make the file refuse to validate over a change setup itself made.
// Asked for in this run (requested), it is refused, so the person learns it
// does nothing rather than finding it quietly off.
func SetOperator(t *admission.Trust, id int64, requested bool) error {
	t.OperatorID = id
	if !t.AllowAssignments || slices.ContainsFunc(t.AllowlistIDs, func(a int64) bool { return a != id }) {
		return nil
	}
	if requested {
		return errors.New("--allow-assignments-from-authorized covers the people the allowlist names besides the operator, and it names nobody else")
	}
	t.AllowAssignments = false
	return nil
}
