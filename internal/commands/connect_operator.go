package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/config"
	"github.com/basecamp/basecamp-cli/internal/connector"
	"github.com/basecamp/basecamp-cli/internal/connector/admission"
	"github.com/basecamp/basecamp-cli/internal/connector/setup"
	"github.com/basecamp/basecamp-cli/internal/hostutil"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/richtext"
	"github.com/basecamp/basecamp-cli/internal/urlarg"
)

// The operator's commands on a connector's ledger: status, discard, release,
// shadow promote and import. doctor is in connect_doctor.go.
// Each resolves the connector from the profile's connect.json, locally.

// connectProfile is a set-up profile, read without the network.
type connectProfile struct {
	app  *appctx.App
	name string
	path string
	file setup.File
	// fileErr is why connect.json cannot be used, for the commands that
	// report on a profile whose file is broken (loadConnectProfileForReport).
	// file then holds only what says which connector's state is this
	// profile's — its account and agent, from the state directory or the
	// profile's credential — and is no policy: nothing may act on it.
	fileErr error
}

// broken reports whether connect.json could not be used.
func (p connectProfile) broken() bool { return p.fileErr != nil }

// knowsState reports whether p names whose connector state is this profile's.
func (p connectProfile) knowsState() bool {
	return p.file.AccountID != "" && p.file.Agent.PersonID > 0
}

// connectResetHint is how a person recovers a connect.json that cannot be
// used, without editing it.
func connectResetHint(name string) string {
	return "Set it up again: basecamp connect setup -P " + richtext.ShellQuote(name) + " --reset --serve <project-id>, with every other choice it had (--operator-profile, --trust, --allow) given again; the old file is kept beside the new one"
}

func loadConnectProfile(cmd *cobra.Command) (connectProfile, error) {
	app := appctx.FromContext(cmd.Context())
	if app == nil {
		return connectProfile{}, errors.New("app not initialized")
	}
	name := app.Config.ActiveProfile
	if name == "" {
		return connectProfile{}, output.ErrUsageHint("This needs the agent's profile", "Pass -P/--profile <name>, a profile set up with `basecamp connect setup`.")
	}
	if !isValidProfileName(name) {
		return connectProfile{}, output.ErrUsage(fmt.Sprintf("Invalid profile name %q", name))
	}
	path, err := setup.Path(config.GlobalConfigDir(), name)
	if err != nil {
		return connectProfile{}, output.ErrUsage(err.Error())
	}
	file, err := setup.Load(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return connectProfile{}, output.ErrUsageHint(fmt.Sprintf("Profile %q is not set up as a connector", name), "Run: basecamp connect setup -P "+richtext.ShellQuote(name))
	case err != nil:
		return connectProfile{}, output.ErrUsageHint("connect.json cannot be used: "+setup.ErrorText(err), connectResetHint(name))
	}
	return connectProfile{app: app, name: name, path: path, file: file}, nil
}

// loadConnectProfileForReport is loadConnectProfile for the commands that
// report on a connector (doctor, status): a connect.json that cannot be used
// is the first thing they report, not a reason to report nothing. It is
// returned in fileErr, beside the account and agent of the profile's one
// connector state directory, when there is exactly one, so the ledger it
// left can still be read. A profile that was never set up is still refused.
func loadConnectProfileForReport(cmd *cobra.Command) (connectProfile, error) {
	p, err := loadConnectProfile(cmd)
	if err == nil {
		// A file naming another profile is one show and setup refuse: the
		// report says so. The commands that act on the connector still take
		// it, as the connector itself does, so one already running stays
		// under their control.
		if p.file.Profile == p.name {
			return p, nil
		}
		// The refusal is made from the file already read, not a second read
		// that a repair in between could make succeed.
		broken := connectProfile{app: p.app, name: p.name, path: p.path, fileErr: profileMismatch(p.file.Profile, p.name)}
		// The profile's own state is the better witness of whose connector
		// ran here than a file copied from elsewhere; that file's agent is
		// the fallback.
		broken.file = setup.File{Profile: p.name, AccountID: p.file.AccountID, Agent: setup.Agent{PersonID: p.file.Agent.PersonID}}
		if account, person, ok := connectStateIdentity(p.name, false); ok {
			broken.file.AccountID, broken.file.Agent.PersonID = account, person
		}
		return broken, nil
	}
	app := appctx.FromContext(cmd.Context())
	if app == nil || app.Config.ActiveProfile == "" || !isValidProfileName(app.Config.ActiveProfile) {
		return p, err
	}
	name := app.Config.ActiveProfile
	path, pathErr := setup.Path(config.GlobalConfigDir(), name)
	if pathErr != nil {
		return p, err
	}
	_, loadErr := loadConnectFile(path, name)
	if loadErr == nil || errors.Is(loadErr, os.ErrNotExist) {
		return p, err
	}
	p = connectProfile{app: app, name: name, path: path, fileErr: loadErr}
	p.file.Profile = name
	if account, person, ok := connectStateIdentity(name, false); ok {
		p.file.AccountID, p.file.Agent.PersonID = account, person
	}
	return p, nil
}

// loadConnectFile is setup.Load, refusing as well a file that names
// another profile than the directory it sits in: one copied from another
// profile, which show and setup refuse too. Only what reports uses it; the
// commands that act on a running connector take what the connector took.
func loadConnectFile(path, name string) (setup.File, error) {
	file, err := setup.Load(path)
	if err == nil && file.Profile != name {
		return setup.File{}, profileMismatch(file.Profile, name)
	}
	return file, err
}

func profileMismatch(named, name string) error {
	return fmt.Errorf("connect.json names profile %q, and it is profile %q's", named, name)
}

// connectStateIdentity is the account and agent of the one connector state
// directory a profile has, read from its name (StateDirName): the identity
// a connect.json that can no longer be read once named. shadow looks among
// the shadow connector's, which a shadow-only profile has alone. None, or
// more than one, says nothing.
func connectStateIdentity(profile string, shadow bool) (string, int64, bool) {
	home, err := connectStateHome()
	if err != nil {
		return "", 0, false
	}
	parts := connectStateParts(profile, setup.File{}, shadow)
	entries, err := os.ReadDir(filepath.Join(append([]string{home}, parts[:len(parts)-1]...)...))
	if err != nil {
		return "", 0, false
	}
	var account string
	var person int64
	found := 0
	for _, entry := range entries {
		rest, ok := strings.CutSuffix(entry.Name(), "-"+profile)
		if !ok || !entry.IsDir() {
			continue
		}
		a, p, ok := strings.Cut(rest, "-")
		id, err := strconv.ParseInt(p, 10, 64)
		if !ok || err != nil || id <= 0 || connector.StateDirName(a, id, profile) != entry.Name() {
			continue
		}
		account, person = a, id
		found++
	}
	return account, person, found == 1
}

// operatorName is who a decision is recorded as: the local user who ran it.
func operatorName() string {
	name := ""
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	if name == "" {
		name = os.Getenv("USER")
	}
	if name == "" {
		name = "unknown"
	}
	return "local:" + richtext.SanitizeSingleLine(name)
}

func parseEventIDArg(raw string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		return 0, output.ErrUsage(fmt.Sprintf("Invalid event id %q: expected a positive number", raw))
	}
	return id, nil
}

// openConnectLedger opens the connector's ledger for a decision. It must
// already exist: a decision is about records the connector wrote. The returned
// func releases whatever the open holds, and is never nil.
//
// requireStopped takes the instance lock for the whole command, for the work
// that cannot run beside a connector (an import). Otherwise the lock is taken
// only when the ledger is older than this build, because opening it then
// migrates it, and a connector running on the older schema must not have its
// triggers replaced underneath it. Either way the lock is the authority: the
// metadata beside it is written best-effort and says nothing on its own.
func openConnectLedger(ctx context.Context, p connectProfile, requireStopped bool) (*connector.Ledger, func(), error) {
	done := func() {}
	dir, err := connectStatePath(p.name, p.file, false)
	if err != nil {
		return nil, done, err
	}
	path := filepath.Join(dir, connector.LedgerFile)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, done, output.ErrUsageHint(fmt.Sprintf("Profile %q's connector has no ledger yet", p.name), "Run the connector first: basecamp connect -P "+richtext.ShellQuote(p.name))
	}
	// Opening for a decision migrates the ledger, and a connector running on
	// an older binary's schema must not have its triggers replaced under it.
	// The instance lock is what says no connector is running — the metadata
	// beside it is diagnostic — so it is taken before the migration and held
	// until the ledger is closed.
	outOfDate := false
	if reader, err := connector.OpenLedgerReadOnly(ctx, path); err == nil {
		_ = reader.Close()
	} else if errors.Is(err, connector.ErrLedgerOutOfDate) {
		outOfDate = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, done, err
	}
	if requireStopped || outOfDate {
		lock, lockErr := connector.AcquireInstanceLock(dir, p.file.AccountID, p.file.Agent.PersonID, time.Now())
		switch {
		case errors.Is(lockErr, connector.ErrAlreadyRunning) && outOfDate:
			return nil, done, output.ErrUsageHint(
				"The connector is running on a ledger older than this build, and this command would migrate it underneath it: "+lockErr.Error(),
				"Stop the connector, run this command, and start it again.")
		case errors.Is(lockErr, connector.ErrAlreadyRunning):
			return nil, done, &output.Error{Code: output.CodeLockUnavailable, Message: lockErr.Error(),
				Hint: "Stop the connector before this command."}
		case lockErr != nil:
			return nil, done, lockErr
		}
		done = func() { _ = lock.Release() }
		if _, err := os.Lstat(path); err != nil {
			done()
			return nil, func() {}, output.ErrUsageHint(fmt.Sprintf("Profile %q's connector state moved while this command started", p.name), "Run the command again.")
		}
	}
	var ledger *connector.Ledger
	if requireStopped || outOfDate {
		ledger, err = connector.OpenLedger(path) //nolint:contextcheck // OpenLedger migrates on its own context
	} else {
		ledger, err = connector.OpenExistingLedger(ctx, path)
	}
	if err != nil {
		done()
		return nil, func() {}, err
	}
	return ledger, func() {
		_ = ledger.Close()
		done()
	}, nil
}

func decisionError(err error) error {
	if errors.Is(err, connector.ErrDecisionRefused) || errors.Is(err, connector.ErrNoSuchRecord) {
		msg := strings.TrimPrefix(err.Error(), "connector: ")
		return output.ErrUsage(strings.TrimSuffix(msg, ": "+connector.ErrDecisionRefused.Error()))
	}
	return err
}

// --- status ---------------------------------------------------------------

func newConnectStatusCmd() *cobra.Command {
	var shadow bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show what the connector heard, holds and ran",
		Long: `Show the connector's ledger: what its instance lock file says, the hold, the
feed position (whether one is held, never the position), the last poll-served id,
gaps and losses, queue depths, live tasks, lifecycle
messages waiting for a person, held records, and the last 20 dispatches with
their outcomes. It also says whether the profile's connector answers the
agent's Pings and why, and which other connectors on this computer answer
them too: only one should.

It reads the ledger read-only and takes no lock, so it works while the
connector runs. It shows no content, no feed position and no token; a held
record's recording URL is shown so a person can open what was asked.`,
		Example: `  basecamp connect status -P agent
  basecamp connect status -P agent --shadow --json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runConnectStatus(cmd, shadow)
		},
	}
	cmd.Flags().BoolVar(&shadow, "shadow", false, "Show the shadow run's ledger")
	return cmd
}

// connectStatusReport is status's output.
type connectStatusReport struct {
	Profile string `json:"profile"`
	Shadow  bool   `json:"shadow"`
	// Config is present when connect.json cannot be used: the ledger is
	// still shown, from the profile's connector state.
	Config     *connectStatusConfig `json:"config,omitempty"`
	LockHolder *connectLockHolder   `json:"lock_holder,omitempty"`
	Pings      connectStatusPings   `json:"pings"`
	Status     connector.Status     `json:"status"`
	// identity is a bot user's pinned identity, which the command that
	// signs it in again names; zero for an Agent, or when connect.json can't
	// be read.
	identity int64
}

// connectStatusConfig is a connect.json that cannot be used, as status
// reports it: why, how to recover, and how much work a running connector is
// holding until it can be read again.
type connectStatusConfig struct {
	Error string `json:"error"`
	Hint  string `json:"hint"`
	// HeldUnreadable counts records the ledger holds as config_unreadable:
	// requests held because the file couldn't be read, which a running
	// connector retries until it can. It says nothing of whether one runs.
	HeldUnreadable int `json:"held_config_unreadable"`
}

// connectStatusPings is whether the profile's connector hears the agent's
// Pings: the choice its starts keep, the connector running now, and the
// other connectors on this computer that hear them. It is the profile's,
// read the same with --shadow: a shadow uses the profile's choice and
// answers nothing.
type connectStatusPings struct {
	// Saved is the choice the profile's starts keep; nil before one has.
	Saved *connector.PingsChoice `json:"saved,omitempty"`
	// Error is why the saved choice can't be read, when it can't, and Hint
	// how to recover.
	Error string `json:"error,omitempty"`
	Hint  string `json:"hint,omitempty"`
	// Running is the profile's connector running now, as its lock says; nil
	// when none runs.
	Running *connectStatusRunning `json:"running,omitempty"`
	// Others are the connectors running on this computer for the same agent,
	// under other profiles, that hear its Pings, or may.
	Others []connectPingsPeer `json:"others,omitempty"`
	// Twice says two connectors on this computer answer them.
	Twice bool `json:"twice,omitempty"`
}

// connectStatusRunning is the profile's connector running now. Hears is nil
// when an older build runs it, which doesn't say.
type connectStatusRunning struct {
	Hears   *bool  `json:"hears,omitempty"`
	Because string `json:"because,omitempty"`
}

// connectLockHolder is what a connector wrote beside its instance lock. It is
// diagnostic, not an answer: the metadata is written best effort after the
// lock is taken, it stays behind after a crash, and a pid may since belong to
// another process. Status never takes the lock, so it cannot say more.
type connectLockHolder struct {
	PID       int    `json:"pid"`
	StartedAt string `json:"started_at"`
	// PID is present, absent or unknown — signal 0's answer, where the
	// platform can give one. Present says a process has that pid, not that it
	// is that connector.
	PIDStatus string `json:"pid_status"`
	// Pings is whether that connector hears the agent's Pings, as it wrote,
	// and PingsBecause why; absent when an older build wrote the file.
	Pings        *bool  `json:"pings,omitempty"`
	PingsBecause string `json:"pings_because,omitempty"`
}

func runConnectStatus(cmd *cobra.Command, shadow bool) error {
	p, err := loadConnectProfileForReport(cmd)
	if err != nil {
		return err
	}
	if p.broken() && shadow {
		// A shadow's state is its own: a profile may have only that.
		p.file.AccountID, p.file.Agent.PersonID = "", 0
		if account, person, ok := connectStateIdentity(p.name, true); ok {
			p.file.AccountID, p.file.Agent.PersonID = account, person
		}
	}
	// brokenAnd is the refusal when connect.json can't be used and there is
	// no ledger to show instead: the file is what to fix, so it leads.
	brokenAnd := func(why string) error {
		return output.ErrUsageHint("connect.json cannot be used: "+setup.ErrorText(p.fileErr)+"; and "+why, connectResetHint(p.name))
	}
	if p.broken() && !p.knowsState() {
		// Status reads no credential, so with connect.json unreadable only
		// the state directory can say whose ledger this is, and it doesn't.
		return brokenAnd("no one connector state for profile " + strconv.Quote(p.name) + " was found to show instead")
	}
	dir, err := connectStatePath(p.name, p.file, shadow)
	if err != nil {
		return err
	}
	ledger, err := connector.OpenLedgerReadOnly(cmd.Context(), filepath.Join(dir, connector.LedgerFile))
	if err != nil && p.broken() {
		if errors.Is(err, os.ErrNotExist) {
			return brokenAnd("its connector has no ledger to show")
		}
		return brokenAnd("its ledger can't be read either: " + errorMessage(err))
	}
	if errors.Is(err, os.ErrNotExist) {
		if shadow {
			return output.ErrUsageHint(fmt.Sprintf("Profile %q has no shadow ledger", p.name), "Run the shadow connector first: basecamp connect -P "+richtext.ShellQuote(p.name)+" --shadow")
		}
		return output.ErrUsageHint(fmt.Sprintf("Profile %q's connector has no ledger yet", p.name), "Run the connector first: basecamp connect -P "+richtext.ShellQuote(p.name))
	}
	if err != nil {
		return err
	}
	defer func() { _ = ledger.Close() }()
	status, err := ledger.Status(cmd.Context())
	if err != nil && p.broken() {
		return brokenAnd("its ledger can't be read either: " + errorMessage(err))
	}
	if err != nil {
		return err
	}
	for i, t := range status.Tasks {
		status.Tasks[i].Worker = recordedWorkerState(t)
		status.Tasks[i].Taker = recordedTakerState(t)
	}
	if !shadow {
		// Only the running connector can say what it would hand a session.
		status.SessionQueue = probeConnectSessionQueue(cmd.Context(), dir, status.SessionQueue, connectSessionQueueProbeTimeout)
	}
	report := connectStatusReport{Profile: p.name, Shadow: shadow, Status: status, identity: p.file.Agent.IdentityID}
	if p.broken() {
		report.Config = &connectStatusConfig{Error: setup.ErrorText(p.fileErr), Hint: connectResetHint(p.name),
			HeldUnreadable: status.Blocked[string(admission.ReasonConfigUnreadable)]}
	}
	if holder, ok := connector.InstanceHolder(dir, p.file.AccountID, p.file.Agent.PersonID); ok {
		report.LockHolder = &connectLockHolder{PID: holder.PID, StartedAt: holder.StartedAt, PIDStatus: processPresence(holder.PID), Pings: holder.Pings, PingsBecause: holder.PingsBecause}
	}
	// Status reads no credential, so a profile that has saved no choice has
	// none to show.
	pings := readConnectPingsView(cmd.Context(), nil, p.name, p.file)
	report.Pings = connectStatusPings{Saved: pings.Saved, Others: pings.Others, Twice: pings.Twice()}
	if pings.SavedErr != nil {
		report.Pings.Error, report.Pings.Hint = errorMessage(pings.SavedErr), pings.Remedy(p.name)
	}
	if r := pings.Running; r.Running {
		report.Pings.Running = &connectStatusRunning{}
		if r.Pings != nil {
			report.Pings.Running.Hears, report.Pings.Running.Because = &r.Pings.Hears, r.Pings.Because
		}
	}
	if p.app.Output.EffectiveFormat() == output.FormatStyled {
		renderConnectStatus(cmd.OutOrStdout(), report)
		return nil
	}
	return p.app.OK(report, output.WithSummary(connectStatusSummary(report)))
}

func connectStatusSummary(r connectStatusReport) string {
	parts := []string{}
	if r.Config != nil {
		parts = append(parts, fmt.Sprintf("connect.json can't be used (%d held until it can)", r.Config.HeldUnreadable))
	}
	if c := r.Status.Connection; c != nil {
		switch c.State {
		case connector.ConnectionDisconnected:
			parts = append(parts, "disconnected")
		case connector.ConnectionSignedOut:
			parts = append(parts, "signed out; "+botSignInHint(r.name(), r.identity))
		}
	}
	if r.Status.Hold != nil {
		parts = append(parts, "held")
	}
	parts = append(parts,
		fmt.Sprintf("%d live tasks", len(r.Status.Tasks)),
		fmt.Sprintf("%d held records", len(r.Status.Held)),
		fmt.Sprintf("%d indeterminate messages", len(r.Status.Indeterminate)))
	return strings.Join(parts, ", ")
}

func renderConnectStatus(w io.Writer, r connectStatusReport) {
	s := r.Status
	clean := richtext.SanitizeSingleLine
	stamp := func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05Z") }
	title := "Connector status for profile " + strconv.Quote(r.name())
	if r.Shadow {
		title += " (shadow)"
	}
	fmt.Fprintf(w, "%s\n\n", title)
	if c := r.Config; c != nil {
		fmt.Fprintf(w, "  connect.json can't be used: %s\n", clean(c.Error))
		if c.HeldUnreadable > 0 {
			fmt.Fprintf(w, "  %d request(s) are held because it couldn't be read; a running connector retries them until it can.\n", c.HeldUnreadable)
		}
		fmt.Fprintf(w, "  %s\n\n", clean(c.Hint))
	}
	if c := s.Connection; c != nil {
		switch c.State {
		case connector.ConnectionDisconnected:
			fmt.Fprintf(w, "  Disconnected: %s. %s\n\n", clean(c.Detail), agentReconnectHint(r.name()))
		case connector.ConnectionSignedOut:
			fmt.Fprintf(w, "  Signed out: %s. %s\n\n", clean(c.Detail), botSignInHint(r.name(), r.identity))
		}
	}

	switch {
	case r.LockHolder == nil:
		fmt.Fprintf(w, "  Lock file      none beside the ledger\n")
	case r.LockHolder.PIDStatus == pidPresent:
		fmt.Fprintf(w, "  Lock file      pid %d since %s, and a process with that pid is there (diagnostic: status takes no lock)\n",
			r.LockHolder.PID, clean(r.LockHolder.StartedAt))
	case r.LockHolder.PIDStatus == pidAbsent:
		fmt.Fprintf(w, "  Lock file      pid %d since %s, and no process has that pid (left behind by a crash, or ended)\n",
			r.LockHolder.PID, clean(r.LockHolder.StartedAt))
	default:
		fmt.Fprintf(w, "  Lock file      pid %d since %s; whether that process exists cannot be said here\n",
			r.LockHolder.PID, clean(r.LockHolder.StartedAt))
	}
	if s.Connection != nil {
		fmt.Fprintf(w, "  Last run       %s at %s", clean(s.Connection.State), stamp(s.Connection.ChangedAt))
		if s.Connection.Detail != "" {
			fmt.Fprintf(w, " (%s)", clean(s.Connection.Detail))
		}
		fmt.Fprintln(w)
	}
	renderConnectStatusPings(w, r)
	if s.Hold != nil {
		fmt.Fprintf(w, "  Hold           set by %s at %s (%s, generation %d): nothing dispatches or posts until release\n",
			clean(s.Hold.HeldBy), stamp(s.Hold.HeldAt), clean(s.Hold.Cause), s.Hold.Generation)
	} else {
		fmt.Fprintf(w, "  Hold           none\n")
	}
	for _, pos := range s.Positions {
		held := "no position"
		if pos.HasPosition {
			held = "position held"
		}
		fmt.Fprintf(w, "  Feed           %s; last poll-served id %d; updated %s\n", held, pos.LastPollServedID, stamp(pos.UpdatedAt))
	}
	for _, g := range s.Gaps {
		epoch := ""
		if g.EpochAfterID != nil {
			epoch = fmt.Sprintf(", epoch after %d", *g.EpochAfterID)
		}
		fmt.Fprintf(w, "  Gap            %s at %s%s\n", clean(g.Class), stamp(g.DetectedAt), epoch)
	}
	for _, l := range s.Losses {
		fmt.Fprintf(w, "  Loss           %d dropped, %d still missing, window ends %s\n", l.Dropped, l.Missing, stamp(l.DeadlineAt))
	}
	if s.Unrecovered > 0 {
		fmt.Fprintf(w, "  Unrecovered    %d event ids\n", s.Unrecovered)
	}

	fmt.Fprintf(w, "\n  Queues        ")
	states := []string{"seen", "admitted", "queued", "blocked", "dispatched", "held"}
	if s.SessionQueue != nil {
		// Only where the queue runs or holds something: a profile that never
		// ran it reads as it always has.
		states = append(states, "session_pending")
	}
	for _, state := range states {
		fmt.Fprintf(w, " %s %d", state, s.Queues[state])
	}
	fmt.Fprintln(w)
	for reason, n := range s.Blocked {
		fmt.Fprintf(w, "  Blocked        %s: %d\n", clean(reason), n)
	}
	if q := s.SessionQueue; q != nil {
		fmt.Fprintf(w, "  Session queue  %s\n", connectSessionQueueWords(*q))
	}
	if s.Review > 0 || s.AuthorizedBlocked > 0 || s.RedispatchPending > 0 {
		fmt.Fprintf(w, "  Review         %d tagged, %d authorized and blocked, %d redispatches waiting for their task\n", s.Review, s.AuthorizedBlocked, s.RedispatchPending)
	}

	fmt.Fprintf(w, "\n  Live tasks     %d\n", len(s.Tasks))
	for _, t := range s.Tasks {
		fmt.Fprintf(w, "    task %d  %s  %s  pid %d (%s)  token taker pid %d (%s)  since %s  events %v\n",
			t.TaskID, clean(t.AttemptID), clean(t.State), t.PID, clean(t.Worker), t.TakerPID, clean(t.Taker), stamp(t.LaunchedAt), t.EventIDs)
	}
	fmt.Fprintf(w, "  Indeterminate  %d lifecycle messages wait for a person\n", len(s.Indeterminate))
	for _, in := range s.Indeterminate {
		fmt.Fprintf(w, "    intent %d  %s  event %d  %s on %d\n", in.ID, clean(in.Kind), in.EventID, clean(in.MessageKind), in.RecordingID)
	}
	fmt.Fprintf(w, "  Held records   %d (discard each)\n", len(s.Held))
	for _, h := range s.Held {
		fmt.Fprintf(w, "    event %d  %s  %s  %s\n", h.EventID, clean(h.EventType), clean(h.Trigger), clean(h.RecordingURL))
	}

	fmt.Fprintf(w, "\n  Last dispatches\n")
	if len(s.Dispatches) == 0 {
		fmt.Fprintf(w, "    none\n")
	}
	for _, d := range s.Dispatches {
		outcomes := make([]string, 0, len(d.Events))
		for _, e := range d.Events {
			o := e.Outcome
			if o == "" {
				o = e.Delivery
			}
			if e.Withdrawn {
				o = "withdrawn"
			}
			outcomes = append(outcomes, fmt.Sprintf("%d:%s", e.EventID, clean(o)))
		}
		fmt.Fprintf(w, "    %s  task %d  %s %s  %s\n", stamp(d.LaunchedAt), d.TaskID, clean(d.State), clean(d.StopReason), strings.Join(outcomes, " "))
	}
	fmt.Fprintln(w)
}

func (r connectStatusReport) name() string { return r.Profile }

// connectSessionQueueWords is the session queue as a person reads it.
func connectSessionQueueWords(q connector.SessionQueueStatus) string {
	words := "off"
	switch {
	case q.On:
		words = "on"
	case q.Unknown:
		words = "unknown (the connector's socket did not answer: " + richtext.SanitizeSingleLine(q.ProbeError) + ")"
	}
	words += fmt.Sprintf(": %d pending", q.Pending)
	if q.Withheld != nil {
		words += fmt.Sprintf(", %d withheld", *q.Withheld)
	}
	if q.OldestQueuedAt != nil {
		words += fmt.Sprintf(", the oldest kept %s ago", (time.Duration(q.OldestAgeSeconds) * time.Second).String())
	}
	if !q.On && !q.Unknown && q.Pending > 0 {
		words += "; they wait for a connector started with --session-queue"
	}
	return words
}

// connectAgent is the agent a profile's credential proved to be, checked
// against connect.json.
type connectAgent struct {
	account  string
	personID int64
	tokens   basecamp.TokenProvider
	client   *basecamp.Client
	reader   setup.SDKReader
	kind     string
}

func verifiedConnectAgent(ctx context.Context, p connectProfile) (connectAgent, error) {
	app := p.app
	if os.Getenv("BASECAMP_TOKEN") != "" {
		return connectAgent{}, errEnvTokenShadows("the connector acts only as the agent its profile holds, and BASECAMP_TOKEN would override it")
	}
	account, err := connectAccount(app, p.name)
	if err != nil {
		return connectAgent{}, err
	}
	// A connect.json that cannot be used names no account to hold the
	// profile to; the one its state directory names, if any, is no policy.
	if !p.broken() && !accountIDsEqual(account, p.file.AccountID) {
		return connectAgent{}, output.ErrUsage(fmt.Sprintf("connect.json was set up in account %s, and profile %q is bound to account %s", p.file.AccountID, p.name, account))
	}
	kind, err := connectCredentialKind(ctx, app)
	if err != nil {
		return connectAgent{}, err
	}
	if kind == "" {
		return connectAgent{}, output.ErrAuth(fmt.Sprintf("Profile %q holds no credential", p.name))
	}
	creds, err := app.Auth.GetStore().LoadContext(ctx, app.Auth.CredentialKey())
	if err != nil {
		return connectAgent{}, output.ErrAuth("The stored credential could not be read: " + setup.ErrorText(err))
	}
	tokens := &managerTokens{mgr: app.Auth}
	client := connectSDKClient(app, tokens)
	reader := setup.SDKReader{Client: client.ForAccount(account)}
	me, err := reader.Me(ctx)
	if err != nil {
		return connectAgent{}, output.ErrAuth(fmt.Sprintf("Could not read who profile %q is: %s", p.name, setup.ErrorText(err)))
	}
	switch {
	case p.broken() && kind != setup.KindAgent:
		// A bot user is proved by the identity connect.json pins, and there
		// is no connect.json to read it from: say who it is, prove nothing.
		if me.ID <= 0 {
			return connectAgent{}, output.ErrAuth(fmt.Sprintf("The profile's credential read back no person id (%d); it cannot be the agent", me.ID))
		}
	case p.broken():
		if _, err := checkConnectIdentity(ctx, app, client, kind, creds.OAuthType, me, 0); err != nil {
			return connectAgent{}, err
		}
	default:
		if _, err := checkConnectIdentity(ctx, app, client, kind, creds.OAuthType, me, p.file.Agent.IdentityID); err != nil {
			return connectAgent{}, err
		}
		if err := p.file.VerifyAgent(kind, me.ID, p.file.Agent.IdentityID); err != nil {
			return connectAgent{}, output.ErrAuth(err.Error())
		}
	}
	return connectAgent{account: account, personID: me.ID, tokens: tokens, client: client, reader: reader, kind: kind}, nil
}

// --- discard --------------------------------------------------------------

func newConnectDiscardCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "discard <event_id>",
		Short: "Close a held, blocked or unknown record without running it",
		Long: `Close a record without running it, as discarded(by_operator), and record who
decided. Accepted for a held record, a blocked one, a completed one whose
outcome is unknown, and a request a connector started with --session-queue
keeps for a session. A lifecycle message still pending for it is not sent.`,
		Example: `  basecamp connect discard -P agent 9876543210`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := parseEventIDArg(args[0])
			if err != nil {
				return err
			}
			p, err := loadConnectProfile(cmd)
			if err != nil {
				return err
			}
			ledger, done, err := openConnectLedger(cmd.Context(), p, false)
			if err != nil {
				return err
			}
			defer done()
			res, err := ledger.Discard(cmd.Context(), id, operatorName())
			if err != nil {
				return decisionError(err)
			}
			summary := fmt.Sprintf("Event %d discarded", id)
			if res.Already {
				summary = fmt.Sprintf("Event %d was already discarded by a person", id)
			}
			return p.app.OK(res, output.WithSummary(summary))
		},
	}
}

// --- ask ------------------------------------------------------------------

func newConnectAskCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ask <url>",
		Short: "Declare a post of the agent's as asking the operator for a go",
		Long: `Declare a comment, line or post the agent just wrote as an ask: a request for
the operator's go on exactly what it names. The operator's boost on it is then
handed off with "go": true, once. Any other boost on it, and the operator's
second, is an ordinary boosted reply. Only the operator's boost counts, in
every trust mode.

Run it right after posting the ask, with the app_url the post returned
(--json). It reads the post once, as the agent, and refuses one the agent did
not write. The post's content is fingerprinted then: if the post is edited
afterwards, the ask is void and its boosts are only replies. Post a new ask
instead of editing one. A boost decided before the declaration is not a go.
Nothing reads the post's text to decide it is an ask: this declaration is the
only way to make one.`,
		Example: `  basecamp connect ask -P agent 'https://3.basecamp.com/0000999/buckets/456/todos/789#__recording_1011'`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := loadConnectProfile(cmd)
			if err != nil {
				return err
			}
			ref, err := askRef(args[0], p)
			if err != nil {
				return err
			}
			agent, err := verifiedConnectAgent(cmd.Context(), p)
			if err != nil {
				return err
			}
			// The same read admission makes of the boosted recording, so an
			// unedited post fingerprints the same at both ends.
			post, err := agent.client.ForAccount(agent.account).Recordings().Summarize(cmd.Context(), ref)
			if err != nil {
				return fmt.Errorf("could not read the ask: %w", err)
			}
			switch {
			case post.Creator == nil || post.Creator.ID != agent.personID:
				return output.ErrUsage(fmt.Sprintf("Recording %d is not the agent's own post; only a post the agent wrote can be an ask", ref.RecordingID))
			case post.Status != "active":
				return output.ErrUsage(fmt.Sprintf("Recording %d is %s; only a published post can be an ask", ref.RecordingID, post.Status))
			}
			// The boosts already on the post: only one Basecamp gives after
			// these, which has a higher id, can be the go. Ids, not times, so
			// no clock on this machine is compared with Basecamp's.
			boosts, err := agent.client.ForAccount(agent.account).Boosts().ListRecording(cmd.Context(), ref.RecordingID, &basecamp.BoostListOptions{Limit: -1})
			if err != nil {
				return fmt.Errorf("could not read the ask's boosts: %w", err)
			}
			var floor int64
			for _, b := range boosts.Boosts {
				floor = max(floor, b.ID)
			}
			ledger, done, err := openConnectLedger(cmd.Context(), p, false)
			if err != nil {
				return err
			}
			defer done()
			res, err := ledger.DeclareAsk(cmd.Context(), ref.RecordingID, admission.AskFingerprint(post.Type, post.Title, post.Content), floor, operatorName())
			if err != nil {
				return err
			}
			summary := fmt.Sprintf("Recording %d is an ask: the operator's boost on it is the go", ref.RecordingID)
			switch {
			case res.GoEventID > 0:
				summary = fmt.Sprintf("Recording %d was already an ask, and event %d took its go", ref.RecordingID, res.GoEventID)
			case res.Edited:
				summary = fmt.Sprintf("Recording %d was edited since it was declared: the ask is void. Post a new ask", ref.RecordingID)
			case res.Already:
				summary = fmt.Sprintf("Recording %d was already an ask", ref.RecordingID)
			}
			return p.app.OK(res, output.WithSummary(summary))
		},
	}
}

// askRecordingTypes are the posts an ask can be, by the URL's path type, as
// the summary read names them. A chat line's subtype does not matter to the
// read: every Chat::Lines:: type routes to the same one.
var askRecordingTypes = map[string]string{
	"lines":            "Chat::Lines::Text",
	"messages":         "Message",
	"todos":            "Todo",
	"cards":            "Kanban::Card",
	"documents":        "Document",
	"question_answers": "Question::Answer",
}

// askRef is the post an ask URL names. A declaration that names the wrong
// recording fails silently later — the operator's boost on the real post is
// then only a reply — so a URL is refused unless it plainly names one post:
// a trusted host, the profile's account, and a single recording (the comment
// a #__recording_ fragment names), never a listing whose id is its parent's.
// A URL, not a bare id: the read routes by the type the URL names.
func askRef(arg string, p connectProfile) (basecamp.RecordingRef, error) {
	raw := strings.TrimSpace(arg)
	if !urlarg.IsURL(raw) {
		return basecamp.RecordingRef{}, output.ErrUsageHint(fmt.Sprintf("No post URL in %q", arg), "Pass the app_url the post returned with --json")
	}
	if !hostutil.IsTrustedBasecampHost(raw, p.app.Config.BaseURL) {
		return basecamp.RecordingRef{}, output.ErrUsage("refusing untrusted host in URL — expected a Basecamp URL")
	}
	parsed := urlarg.Parse(raw)
	var ref basecamp.RecordingRef
	var id string
	switch {
	case parsed == nil:
		return ref, output.ErrUsage(fmt.Sprintf("No recording in %q", arg))
	case parsed.AccountID != "" && !accountIDsEqual(parsed.AccountID, p.file.AccountID):
		return ref, output.ErrUsage(fmt.Sprintf("URL is for account %s, but this agent is in account %s", parsed.AccountID, p.file.AccountID))
	case parsed.CommentID != "":
		id, ref.RecordingType = parsed.CommentID, "Comment"
	case parsed.RecordingID == "":
		return ref, output.ErrUsage("URL names a listing, not the one post the ask is")
	default:
		typ, ok := askRecordingTypes[parsed.Type]
		if !ok {
			return ref, output.ErrUsage(fmt.Sprintf("URL names a %s, which cannot be an ask: declare a comment, line, message, to-do, card, document or check-in answer", parsed.Type))
		}
		id, ref.RecordingType = parsed.RecordingID, typ
	}
	recording, err := strconv.ParseInt(id, 10, 64)
	bucket, bucketErr := strconv.ParseInt(parsed.ProjectID, 10, 64)
	if err != nil || recording <= 0 || bucketErr != nil || bucket <= 0 {
		return ref, output.ErrUsage(fmt.Sprintf("No project and recording in %q", arg))
	}
	ref.BucketID, ref.RecordingID = bucket, recording
	return ref, nil
}

// --- release --------------------------------------------------------------

func newConnectReleaseCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "release",
		Short: "Clear the hold: requests are handed off again",
		Long: `Clear this profile's durable hold that basecamp connect --hold or shadow promote set.
Eligible requests from this run are handed off; held records stay held until
each is discarded. Restarting does not replay older requests: the existing
handoff age guard closes them with reason before_this_run.`,
		Example: `  basecamp connect release -P agent`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			p, err := loadConnectProfile(cmd)
			if err != nil {
				return err
			}
			ledger, done, err := openConnectLedger(cmd.Context(), p, false)
			if err != nil {
				return err
			}
			defer done()
			res, err := ledger.Release(cmd.Context(), operatorName())
			if err != nil {
				return err
			}
			summary := "No hold stood"
			if res.Released {
				summary = fmt.Sprintf("Released; %d held records stay held", res.StillHeld)
			}
			return p.app.OK(res, output.WithSummary(summary))
		},
	}
}

// --- shadow promote -------------------------------------------------------

func newConnectShadowCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "shadow",
		Short: "Work with a shadow run's state",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "promote",
		Short: "Make the shadow ledger the connector's, held",
		Long: `Turn the shadow run's ledger into the connector's under the hold.

Both the shadow connector and the connector must be stopped: promote takes
both instance locks. In one transaction it sets the hold and tags every
non-terminal shadow record for review, then moves the ledger into the
connector's state directory. A crash at any point leaves either the untouched
shadow or a held ledger; run promote again to finish.

Start the connector afterwards: intake continues from the promoted position,
nothing is handed off until basecamp connect release, and held records wait
to be discarded. The hold and records belong to the selected profile.

An old, agent-wide shadow ledger must first be adopted by a verified run:
basecamp connect --shadow -P <profile>. Stop that run before promoting.`,
		Example: `  basecamp connect shadow promote -P agent`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			p, err := loadConnectProfile(cmd)
			if err != nil {
				return err
			}
			stateHome, err := connectStateHome()
			if err != nil {
				return err
			}
			shadowDir, err := connectStatePath(p.name, p.file, true)
			if err != nil {
				return err
			}
			if filepath.Base(shadowDir) == connector.LegacyStateDirName(p.file.AccountID, p.file.Agent.PersonID) {
				return output.ErrUsageHint(fmt.Sprintf("Profile %q has not verified ownership of the legacy shadow ledger", p.name),
					"Run basecamp connect --shadow -P "+richtext.ShellQuote(p.name)+" first, then stop it before promoting.")
			}
			parent, err := ensurePrivateChain(stateHome, "basecamp", "connect")
			if err != nil {
				return output.ErrUsage("The connector's state directory cannot be used: " + err.Error())
			}
			var res connector.PromoteResult
			release, err := lockLegacyStateWithoutLedger(filepath.Join(parent, connector.LegacyStateDirName(p.file.AccountID, p.file.Agent.PersonID)), p.file)
			if err == nil {
				defer release()
				res, err = connector.PromoteShadow(cmd.Context(), connector.PromoteOptions{
					ShadowDir: shadowDir,
					StateDir:  filepath.Join(parent, connector.StateDirName(p.file.AccountID, p.file.Agent.PersonID, p.name)),
					AccountID: p.file.AccountID,
					AgentID:   p.file.Agent.PersonID,
					By:        operatorName(),
				})
			}
			switch {
			case errors.Is(err, connector.ErrAlreadyRunning):
				return &output.Error{Code: output.CodeLockUnavailable, Message: err.Error(),
					Hint: "Stop the shadow connector and the connector first; promote never stops a process itself."}
			case errors.Is(err, connector.ErrNoShadowLedger), errors.Is(err, connector.ErrLedgerExists):
				return output.ErrUsage(strings.TrimPrefix(err.Error(), "connector: "))
			case err != nil:
				return err
			}
			summary := fmt.Sprintf("Promoted under the hold: %d records tagged for review, %d held", res.Tagged, res.Held)
			if res.Already {
				summary = "Already promoted; the ledger is held"
			}
			return p.app.OK(res, output.WithSummary(summary))
		},
	})
	return cmd
}

func lockLegacyStateWithoutLedger(legacy string, file setup.File) (func(), error) {
	switch _, err := os.Lstat(legacy); {
	case errors.Is(err, os.ErrNotExist):
		return func() {}, nil
	case err != nil:
		return nil, err
	}
	lock, err := connector.AcquireLegacyInstanceLock(legacy, file.AccountID, file.Agent.PersonID)
	if err != nil {
		return nil, err
	}
	ledger := filepath.Join(legacy, connector.LedgerFile)
	switch _, err := os.Lstat(ledger); {
	case err == nil:
		err = fmt.Errorf("connector: %s: %w", ledger, connector.ErrLedgerExists)
		_ = lock.Release()
		return nil, err
	case !errors.Is(err, os.ErrNotExist):
		_ = lock.Release()
		return nil, err
	}
	return func() { _ = lock.Release() }, nil
}

// --- import ---------------------------------------------------------------

// maxReconciliationBytes bounds a reconciliation file.
const maxReconciliationBytes = 16 << 20

func newConnectImportCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "import <file>",
		Short: "Apply a cutover reconciliation file to the ledger",
		Long: `Apply a reconciliation file in one transaction: a tombstone for every entry
decided done, and the review tag on every other non-terminal record, each
keeping its state and blocking reason. A file with an entry that cannot be
applied changes nothing. The connector must be stopped.

The file is JSON:
  {"version": 1, "entries": [{"event_id": 123, "decision": "done"},
                             {"event_id": 456, "decision": "held"}]}`,
		Example: `  basecamp connect import -P agent reconciliation.json`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := loadConnectProfile(cmd)
			if err != nil {
				return err
			}
			data, err := readReconciliation(args[0])
			if err != nil {
				return err
			}
			r, err := connector.ParseReconciliation(data)
			if err != nil {
				return output.ErrUsage(strings.TrimPrefix(err.Error(), "connector: "))
			}
			dir, err := connectStatePath(p.name, p.file, false)
			if err != nil {
				return err
			}
			if _, err := os.Lstat(filepath.Join(dir, connector.LedgerFile)); errors.Is(err, os.ErrNotExist) {
				return output.ErrUsageHint(fmt.Sprintf("Profile %q's connector has no ledger yet", p.name), "Promote the shadow first: basecamp connect shadow promote -P "+richtext.ShellQuote(p.name))
			}
			// The connector must be stopped: the open takes the instance lock
			// and holds it for the import.
			ledger, done, err := openConnectLedger(cmd.Context(), p, true)
			if err != nil {
				return err
			}
			defer done()
			res, err := ledger.Import(cmd.Context(), r, operatorName())
			if err != nil {
				return decisionError(err)
			}
			return p.app.OK(res, output.WithSummary(fmt.Sprintf("Imported %d entries: %d tombstoned, %d tombstones added, %d records tagged for review",
				len(r.Entries), res.Tombstoned, res.Inserted, res.Tagged)))
		},
	}
}

func readReconciliation(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, output.ErrUsage(fmt.Sprintf("Cannot read %s: %v", richtext.SanitizeSingleLine(path), err))
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxReconciliationBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReconciliationBytes {
		return nil, output.ErrUsage("The reconciliation file is larger than 16 MB")
	}
	return data, nil
}

// renderConnectStatusPings is status's Pings lines: whether the profile's
// connector hears them and why, what the running one does when that differs,
// and who else on this computer hears them.
func renderConnectStatusPings(w io.Writer, r connectStatusReport) {
	p := r.Pings
	switch {
	case p.Error != "":
		fmt.Fprintf(w, "  Pings          the saved choice can't be read (%s), so the next start without a flag refuses. %s\n", richtext.SanitizeSingleLine(p.Error), p.Hint)
	case p.Saved == nil:
		fmt.Fprintf(w, "  Pings          not chosen yet: the first start without --project chooses (an agent's first connection hears them, a connection added after it doesn't)\n")
	default:
		fmt.Fprintf(w, "  Pings          %s\n", connectPingsWords(connectPings{Hears: p.Saved.Hears, Because: p.Saved.Because}))
	}
	if run := p.Running; run != nil {
		switch {
		case run.Hears == nil:
			fmt.Fprintf(w, "                 the connector running now may hear them: %s\n", connectRunning{Running: true}.Describe())
		case p.Saved == nil || *run.Hears != p.Saved.Hears:
			now := connectPings{Hears: *run.Hears, Because: run.Because}
			heard := "hears none"
			if now.Hears {
				heard = "hears them"
			}
			fmt.Fprintf(w, "                 the connector running now %s: %s\n", heard, now.Describe())
		}
	}
	for _, other := range p.Others {
		if p.Twice {
			fmt.Fprintf(w, "  Pings          heard by %s (pid %d) on this computer too: only one connector should answer them\n", other.Words(), other.PID)
		} else {
			fmt.Fprintf(w, "  Pings          answered on this computer by %s (pid %d)\n", other.Words(), other.PID)
		}
	}
}

// connectPingsWords is whether a connector hears Pings, and why, for a line.
func connectPingsWords(p connectPings) string {
	if p.Hears {
		return "heard: " + p.Describe()
	}
	return "not heard: " + p.Describe() + "; start with --pings to answer them from here"
}
