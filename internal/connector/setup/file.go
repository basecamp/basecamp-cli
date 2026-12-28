// Package setup is `basecamp connect setup`'s half of the connector (plan
// step 16): connect.json — its schema, where it lives, how it is written
// and how it is refused — and the checks that can run before the connector
// does.
//
// # connect.json
//
// connect.json is the only local authority for which Basecamp projects may
// drive the agent and for who may drive it. It is local policy: nothing read
// from Basecamp serves a project or widens trust. Its admission part (trust
// and projects) is exactly what admission.ParsePolicy reads; the rest belongs
// to dispatch.
//
// No directory is associated with a project. The connector runs where it was
// started, and a task that needs a clone or a directory of its own is the
// agent's business to make.
//
// Because the file is the trust anchor, a copy another user could have
// written is not one to act on. Save writes it owner-only (0600, in 0700
// directories) and atomically; Load refuses a file or directory another
// user owns or can write, a symlink, and anything that is not a regular
// file. A policy the connector would misread is refused at both ends.
//
// # What is not here
//
// The agent's credential. Setup runs on a profile that already holds it
// (connected with `basecamp auth agent connect`, or a bot user logged in
// with `basecamp auth login --expect-identity`), and never stores, replaces
// or removes one. connect.json records only the identity that credential
// proved, so a later run can refuse a profile that has since been pointed at
// someone else.
package setup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/basecamp/basecamp-cli/internal/auth"
	"github.com/basecamp/basecamp-cli/internal/connector/admission"
)

// Version is the connect.json schema version this package writes and reads.
const Version = 1

// FileName is connect.json's name inside its profile directory.
const FileName = "connect.json"

// Credential kinds recorded for the agent.
const (
	// KindAgent is an Agent person holding a client_credentials profile, the
	// connection ceremony's result.
	KindAgent = "agent"
	// KindBotUser is a person login (a device-flow bot user) pinned by
	// --expect-identity: version 1's path.
	KindBotUser = "bot_user"
)

// File is connect.json.
type File struct {
	Version int `json:"version"`

	// Profile is the CLI profile holding the agent's credential.
	Profile string `json:"profile"`
	// AccountID is the account the agent belongs to.
	AccountID string `json:"account_id"`
	// Agent is who the profile's credential proved to be when setup ran.
	Agent Agent `json:"agent"`

	// Trust and Projects are admission's, in admission's own types, so the
	// two cannot drift. Projects is the list of Basecamp projects this agent
	// serves, keyed by project id.
	Trust    admission.Trust             `json:"trust"`
	Projects map[int64]admission.Project `json:"projects"`
	// Pings lets people reach the agent in one Ping alone, as participants
	// there (--allow-in-ping), keyed by the Ping's id. Absent when it lets
	// nobody in, so a file that uses none still opens in a CLI that predates
	// the key.
	Pings map[int64]admission.PingTrust `json:"pings,omitempty"`
	// AckBoost is how the connector acknowledges a request someone made of
	// the agent (--ack-boost, --no-ack-boost). Absent means the default, a
	// DefaultAckContent boost, and setup writes it only when it is not, so a
	// file that keeps the default still opens in a CLI that predates the
	// key.
	AckBoost *AckBoost `json:"ack_boost,omitempty"`
	// CatchUp is how far back a starting connector picks up requests made
	// while it was down (--catch-up). Absent means the default, written only
	// when it is not, for the same reason as AckBoost.
	CatchUp *CatchUp `json:"catch_up,omitempty"`

	// The Legacy fields are the settings of a connector that ran its own
	// workers: which driver and coding agent, how many at once, for how
	// long, and dangerous mode. The connector no longer starts workers
	// (the person's own session does the work), so nothing reads these.
	// They are fields for the same reason LegacyWorktrees is: Parse refuses
	// an unknown key, and a connect.json written before has them. Parse
	// zeroes them, and omitempty keeps them out of anything written from
	// here.
	LegacyDriver      string `json:"driver,omitempty"`
	LegacyWorker      string `json:"worker,omitempty"`
	LegacyConcurrency int    `json:"concurrency,omitempty"`
	LegacyDeadline    string `json:"deadline,omitempty"`
	LegacyDangerous   bool   `json:"dangerous,omitempty"`

	// LegacyWorktrees is the --worktrees setting of a connector that gave
	// each task a git worktree of its own. Worktrees are gone: a task runs
	// where the connector was started, and nothing here reads this. It is
	// still a field
	// because Parse refuses an unknown key, and a connect.json written
	// before they went has "worktrees" in it — accepting it is what lets
	// that file still open. Parse zeroes it, and omitempty keeps it out of
	// everything written from here, so the next `connect setup` writes the
	// key away for good.
	LegacyWorktrees bool `json:"worktrees,omitempty"`
}

// Agent is the identity the agent profile authenticated as at setup.
type Agent struct {
	// PersonID is the agent's Person id in AccountID. Admission takes the
	// agent's id from the profile's verified identity at run time; this is
	// what that identity is checked against.
	PersonID int64 `json:"person_id"`
	// Kind is KindAgent or KindBotUser.
	Kind string `json:"kind"`
	// IdentityID is the bot user's account-independent identity, the value
	// --expect-identity pins. Zero for an Agent person, which has none.
	IdentityID int64 `json:"identity_id,omitempty"`
}

// AckBoost is the connector's acknowledgement of a request: a boost on the
// request's recording with Content, given before the request is handed off,
// or none at all when Off, which leaves acknowledging to the session.
type AckBoost struct {
	Off     bool   `json:"off,omitempty"`
	Content string `json:"content,omitempty"`
}

// DefaultAckContent is the boost the connector acknowledges with unless
// connect.json says otherwise.
const DefaultAckContent = "👀"

// AckContentMax is the longest boost Basecamp takes, counted in runes as
// `basecamp boost create` counts it.
const AckContentMax = 16

// Ack is the acknowledgement this file asks for, the default when it names
// none.
func (f File) Ack() AckBoost {
	if f.AckBoost == nil {
		return AckBoost{Content: DefaultAckContent}
	}
	return *f.AckBoost
}

// Validate refuses an acknowledgement the connector could not give: one
// both off and with content, or a boost Basecamp would refuse.
func (a AckBoost) Validate() error {
	if a.Off {
		if a.Content != "" {
			return errors.New("the acknowledgement boost is off and has content")
		}
		return nil
	}
	if strings.TrimSpace(a.Content) == "" {
		return errors.New("the acknowledgement boost is empty; turn it off with --no-ack-boost instead")
	}
	if n := utf8.RuneCountInString(a.Content); n > AckContentMax {
		return fmt.Errorf("the acknowledgement boost is %d characters, and a boost holds at most %d", n, AckContentMax)
	}
	return nil
}

// CatchUp is a length of time written as people type it ("4h", "30m", "0").
type CatchUp time.Duration

// DefaultCatchUp is how far back a starting connector catches up unless
// connect.json says otherwise.
const DefaultCatchUp = 4 * time.Hour

// MaxCatchUp is the longest a connector can be set to catch up on. A start
// reads everything the agent can see since then before it hears anything new.
const MaxCatchUp = 7 * 24 * time.Hour

// CatchingUp is how far back this file's connector catches up, the default
// when it names nothing.
func (f File) CatchingUp() CatchUp {
	if f.CatchUp == nil {
		return CatchUp(DefaultCatchUp)
	}
	return *f.CatchUp
}

// ParseCatchUp reads a duration such as "4h" or "90m"; "0" turns catching up
// off.
func ParseCatchUp(s string) (CatchUp, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("%q is not a length of time such as 4h or 30m", s)
	}
	return CatchUp(d), CatchUp(d).Validate()
}

// Validate refuses a length of time no connector can catch up on.
func (c CatchUp) Validate() error {
	if c < 0 || time.Duration(c) > MaxCatchUp {
		return fmt.Errorf("%s is not between 0 (off) and %s", c, CatchUp(MaxCatchUp))
	}
	return nil
}

// String is c without the zero units time.Duration writes after it: 4h, not
// 4h0m0s.
func (c CatchUp) String() string {
	if c == 0 {
		return "0"
	}
	s := time.Duration(c).String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// MarshalJSON implements json.Marshaler.
func (c CatchUp) MarshalJSON() ([]byte, error) { return json.Marshal(c.String()) }

// UnmarshalJSON implements json.Unmarshaler.
func (c *CatchUp) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("catch_up must be a length of time in quotes, such as \"4h\": %w", err)
	}
	v, err := ParseCatchUp(s)
	if err != nil {
		return fmt.Errorf("catch_up: %w", err)
	}
	*c = v
	return nil
}

// Duration is a time.Duration written as Go's duration string ("45m0s").
type Duration time.Duration

// MarshalJSON implements json.Marshaler.
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

// UnmarshalJSON implements json.Unmarshaler.
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("deadline must be a duration string such as \"45m\": %w", err)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("deadline: %w", err)
	}
	*d = Duration(v)
	return nil
}

// New is an empty connect.json for a profile, with the spec's defaults.
func New(profile string) File {
	return File{
		Version:  Version,
		Profile:  profile,
		Trust:    admission.Trust{Mode: admission.TrustOperator},
		Projects: map[int64]admission.Project{},
	}
}

// Path is where a profile's connect.json lives: under the CLI's config
// directory, one directory per profile, since a connector runs as one
// profile's agent.
func Path(configDir, profile string) (string, error) {
	if !validProfile.MatchString(profile) {
		return "", fmt.Errorf("connect.json needs a profile name of letters, numbers, hyphens and underscores, got %q", profile)
	}
	return filepath.Join(configDir, "connect", profile, FileName), nil
}

var (
	validProfile = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	validClass   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)
)

// ValidClass reports whether a class is one connect.json can carry: it is
// written onto every stdout pointer line, so it stays a short plain token.
func ValidClass(class string) bool { return validClass.MatchString(class) }

// Policy is the admission policy this file yields for the agent, obtained
// the way the connector obtains it: by serializing the file and parsing it
// with admission.ParsePolicy, then validating. A file whose policy does not
// validate is one admission would refuse, so setup refuses to write it.
func (f File) Policy(agentID int64) (admission.Policy, error) {
	data, err := json.Marshal(f)
	if err != nil {
		return admission.Policy{}, err
	}
	p, err := admission.ParsePolicy(data)
	if err != nil {
		return admission.Policy{}, err
	}
	p.AgentID = agentID
	if err := p.Validate(); err != nil {
		return admission.Policy{}, err
	}
	return p, nil
}

// Validate refuses a file the connector could misread. It covers everything
// Policy does and the dispatch settings besides.
func (f File) Validate() error {
	switch {
	case f.Version != Version:
		return fmt.Errorf("connect.json version %d is not %d", f.Version, Version)
	case !validProfile.MatchString(f.Profile):
		return fmt.Errorf("connect.json names no valid profile (%q)", f.Profile)
	case !isAccountID(f.AccountID):
		return fmt.Errorf("connect.json account_id %q is not a numeric account id", f.AccountID)
	case f.Agent.PersonID <= 0:
		return errors.New("connect.json records no agent person id")
	case f.Trust.Mode == "":
		return errors.New("connect.json names no trust mode")
	}
	switch f.Agent.Kind {
	case KindAgent:
		if f.Agent.IdentityID != 0 {
			return errors.New("connect.json records an identity id for an Agent person, which has none")
		}
	case KindBotUser:
		if f.Agent.IdentityID <= 0 {
			return errors.New("connect.json records a bot user without the identity id that pins it")
		}
	default:
		return fmt.Errorf("connect.json agent kind %q is not %q or %q", f.Agent.Kind, KindAgent, KindBotUser)
	}
	if _, err := f.Policy(f.Agent.PersonID); err != nil {
		return err
	}
	for bucket, project := range f.Projects {
		if project.Class != "" && !ValidClass(project.Class) {
			return fmt.Errorf("served project %d: class %q must be lowercase letters, digits, - or _, at most 40", bucket, project.Class)
		}
	}
	if err := f.Ack().Validate(); err != nil {
		return fmt.Errorf("connect.json ack_boost: %w", err)
	}
	if err := f.CatchingUp().Validate(); err != nil {
		return fmt.Errorf("connect.json catch_up: %w", err)
	}
	return nil
}

// Parse decodes connect.json strictly. It refuses what encoding/json would
// quietly accept: an unknown key (a misspelled "watch_completion" ignored is
// a project the operator believes is driven and is not), a key given twice
// (only the last would count, so the file would not say what it reads as),
// and anything after the object.
func Parse(data []byte) (File, error) {
	// admission's, not setup's own: one walk, so the reader that authorizes
	// and the reader that refuses cannot disagree about what a key says.
	if err := admission.CheckCanonicalKeys(data); err != nil {
		return File{}, fmt.Errorf("parse connect.json: %w", suggestKey(data, locate(data, err)))
	}
	// admission.Project refuses a malformed entry itself, so both readers
	// fail closed. This runs first only to name the project in the message:
	// a map value's own error cannot say which key it came from, and a
	// person may have typed into the file.
	if err := refuseMalformedProjects(data); err != nil {
		return File{}, fmt.Errorf("parse connect.json: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f File
	if err := dec.Decode(&f); err != nil {
		return File{}, fmt.Errorf("parse connect.json: %w", suggestKey(data, locate(data, err)))
	}
	end := dec.InputOffset()
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		// What follows the object starts at its first byte that is not space.
		rest := bytes.TrimLeft(data[end:], " \t\r\n")
		return File{}, fmt.Errorf("parse connect.json: %w", positioned(data, len(data)-len(rest), errors.New("trailing data after the object")))
	}
	// Read, and forgotten: see LegacyWorktrees and admission.Project's
	// LegacyPath. Both keys are in every connect.json written before the
	// directories went, and DisallowUnknownFields would refuse the file
	// outright without a field to decode them into.
	f.LegacyWorktrees = false
	f.LegacyDriver, f.LegacyWorker, f.LegacyConcurrency, f.LegacyDeadline, f.LegacyDangerous = "", "", 0, "", false
	if f.Projects == nil {
		f.Projects = map[int64]admission.Project{}
	}
	for id, project := range f.Projects {
		project.LegacyPath = ""
		f.Projects[id] = project
	}
	if err := f.Validate(); err != nil {
		return File{}, err
	}
	return f, nil
}

// refuseMalformedProjects names the project an entry belongs to when the
// entry is one admission.Project refuses. It decodes each entry through that
// type, so it refuses everything the type refuses — a null entry, an unknown
// field, a value of the wrong type, a legacy path that is not the absolute
// POSIX path the old writer wrote — and not a null entry alone. The strict
// decode in Parse refuses the same file; what it cannot say is which of the
// served projects carried the entry. A malformed trust anchor withholds
// authorization either way; this only makes the refusal findable.
func refuseMalformedProjects(data []byte) error {
	var shape struct {
		Projects map[string]json.RawMessage `json:"projects"`
	}
	// A document this cannot read is not this check's to report: the strict
	// decode that follows says it better. This exists only to name a
	// project, so it stands aside rather than competing.
	if json.Unmarshal(data, &shape) != nil {
		return nil //nolint:nilerr // the strict decode below reports it better
	}
	ids := make([]string, 0, len(shape.Projects))
	for id := range shape.Projects {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		entry := shape.Projects[id]
		if string(bytes.TrimSpace(entry)) == "null" {
			return fmt.Errorf("project %s: its entry is null, which is not a served project; write {} for one with no settings, or take the project out", id)
		}
		var p admission.Project
		if err := json.Unmarshal(entry, &p); err != nil {
			// The entry's own offsets count from the entry: place them in
			// the file, by the entry's path.
			path := []string{"projects", id}
			return fmt.Errorf("project %s: %w", id, suggestKey(data, locateIn(data, path, err), path...))
		}
	}
	return nil
}

// VerifyAgent refuses a connect.json that does not describe the identity a
// profile's credential authenticates as. It is the check that makes a
// credential replaced behind setup's back harmless: whoever acts on
// connect.json — setup before it writes, the connector before it runs —
// proves the file and the credential name one agent, and refuses otherwise.
func (f File) VerifyAgent(kind string, personID, identityID int64) error {
	switch {
	case personID <= 0:
		return fmt.Errorf("connect.json names agent person %d, and the credential authenticates as no person", f.Agent.PersonID)
	case f.Agent.PersonID != personID:
		return fmt.Errorf("connect.json names agent person %d, and the credential authenticates as person %d", f.Agent.PersonID, personID)
	case f.Agent.Kind != kind:
		return fmt.Errorf("connect.json names a %s credential, and the profile holds a %s one", f.Agent.Kind, kind)
	case f.Agent.Kind == KindBotUser && f.Agent.IdentityID != identityID:
		return fmt.Errorf("connect.json names identity %d, and the login is identity %d", f.Agent.IdentityID, identityID)
	}
	return nil
}

// Load reads and validates the connect.json at path. A file that does not
// exist is reported as os.ErrNotExist (use errors.Is). A file this user does
// not solely control is refused before a byte of it is believed.
func Load(path string) (File, error) {
	data, err := readPrivate(path)
	if err != nil {
		return File{}, err
	}
	return Parse(data)
}

// Save validates f and writes it to path atomically, owner-only, while the
// caller holds the lock on the credential the file is about to name. The
// proof is auth.HeldCredential, and auth.Held is what reads it: a value
// this package could fabricate — a struct embedding the interface — is not
// one auth made, and is refused.
//
// The proof must name this file's own profile: a lock held on another
// profile's credential is not a lock on this one. The proof says the lock
// was held when Save checked it. What happens after
// that is the write's own: one atomic rename, so a connect.json exists
// whole or not at all.
//
// held is only proof; what is written comes from f, which the caller has
// already checked against the credential (see File.VerifyAgent).
func Save(held auth.HeldCredential, path string, f File) error {
	_, key, ok := auth.Held(held)
	if !ok {
		return errors.New("connect.json is written only while the profile's credential is locked")
	}
	if want := auth.ProfileCredentialKey(f.Profile); key != want {
		// A lock on somebody else's credential is not a lock on this one.
		return fmt.Errorf("connect.json for profile %q is written only under that profile's credential lock, and %q is held", f.Profile, key)
	}
	return save(path, f)
}

// save is Save without the proof, for this package's own tests.
func save(path string, f File) error {
	if err := f.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return writePrivate(path, append(data, '\n'))
}

// isAccountID accepts an account id only in its canonical spelling, the one
// the connector's instance lock is keyed on.
func isAccountID(s string) bool {
	n, err := strconv.ParseUint(s, 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == s
}

// MoveAside renames the connect.json at path to connect.json.broken-<time>
// beside it, and returns the new path: how setup sets a profile up afresh
// without deleting what was there. The caller holds the profile's setup lock.
// A name already taken (two resets in one second) is never overwritten.
func MoveAside(path string, now time.Time) (string, error) {
	base := path + ".broken-" + now.UTC().Format("20060102T150405Z")
	aside := base
	for i := 2; ; i++ {
		if _, err := os.Lstat(aside); errors.Is(err, os.ErrNotExist) {
			break
		} else if err != nil {
			return "", fmt.Errorf("could not move %s aside: %w", path, err)
		}
		aside = fmt.Sprintf("%s-%d", base, i)
	}
	if err := os.Rename(path, aside); err != nil {
		return "", fmt.Errorf("could not move %s aside: %w", path, err)
	}
	return aside, nil
}
