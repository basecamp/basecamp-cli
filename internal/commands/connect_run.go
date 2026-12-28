package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp/eventfeed"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/auth"
	"github.com/basecamp/basecamp-cli/internal/config"
	"github.com/basecamp/basecamp-cli/internal/connector"
	"github.com/basecamp/basecamp-cli/internal/connector/admission"
	"github.com/basecamp/basecamp-cli/internal/connector/ndjson"
	"github.com/basecamp/basecamp-cli/internal/connector/runner"
	"github.com/basecamp/basecamp-cli/internal/connector/setup"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/richtext"
)

// connectRunFlags are the run's flags.
type connectRunFlags struct {
	projects []string
	shadow   bool
	since    int64
	hold     bool
	pings    bool
	noPings  bool
	// pingsSet and noPingsSet say the flag was given, true or false:
	// --pings=false is a choice, not the flag's absence.
	pingsSet   bool
	noPingsSet bool
	// runner turns on the runner: the connector does the work itself.
	runner connectRunnerFlags
	// sessionQueue keeps each request for a session to take with
	// `basecamp connect next`, instead of printing it. It is this start's
	// alone: nothing keeps it for the next.
	sessionQueue bool
}

func addConnectRunFlags(cmd *cobra.Command, f *connectRunFlags) {
	fl := cmd.Flags()
	// --project shadows the global flag of the same name and keeps its type,
	// so the flag reads the same everywhere; here it may be repeated.
	fl.Var((*repeatedString)(&f.projects), "project", "Only hear events in this project id (repeatable; default every project the agent can see, and a run given one hears no Ping)")
	fl.BoolVar(&f.pings, "pings", false, "Answer the agent's Pings, and anything else outside a project, from this connector; only one should (the default for an agent's first connection; kept for the profile)")
	fl.BoolVar(&f.noPings, "no-pings", false, "Leave the agent's Pings to the connector that answers them, and hear only projects (the default for a connection added after the first; kept for the profile)")
	fl.BoolVar(&f.shadow, "shadow", false, "Admit and log in an isolated state directory; dispatch and post nothing")
	fl.Int64Var(&f.since, "since", 0, "Enter the feed just after this event id, whatever the ledger holds")
	fl.BoolVar(&f.hold, "hold", false, "Set this profile's durable hold: intake and admission run, nothing is dispatched or posted until release, and earlier records wait for review")
	fl.BoolVar(&f.sessionQueue, "session-queue", false, "Keep each request for a session to take with basecamp connect next, and ack, instead of printing it; stdout then says only which event is queued")
	addConnectRunnerFlags(cmd, &f.runner)
}

func connectStateHome() (string, error) {
	root, err := connector.StateRoot()
	if err != nil {
		return "", err
	}
	// StateRoot is <home>/basecamp/connect; the chain is created from its
	// grandparent so each directory is made owner-only.
	return filepath.Dir(filepath.Dir(root)), nil
}

// ensurePrivateChain creates each missing directory from root down to dir
// owner-only, and refuses any that someone else could change.
func ensurePrivateChain(root string, parts ...string) (string, error) {
	dir := root
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	for _, p := range parts {
		dir = filepath.Join(dir, p)
		if err := setup.EnsurePrivateDir(dir); err != nil {
			return "", err
		}
	}
	return dir, nil
}

func connectStateDir(profile string, file setup.File, shadow bool) (string, error) {
	dir, _, err := prepareConnectStateDir(profile, file, shadow)
	return dir, err
}

// Only a run that verified the credential may call this: adoption assigns the
// entire legacy ledger (including its hold and every checkpoint) to a profile.
func prepareConnectStateDir(profile string, file setup.File, shadow bool) (string, bool, error) {
	if _, err := setup.Path("", profile); err != nil {
		return "", false, err
	}
	stateHome, err := connectStateHome()
	if err != nil {
		return "", false, err
	}
	parts := connectStateParts(profile, file, shadow)
	parent, err := ensurePrivateChain(stateHome, parts[:len(parts)-1]...)
	if err != nil {
		return "", false, err
	}
	adopted, err := connector.AdoptLegacyStateDir(parent, file.AccountID, file.Agent.PersonID, profile)
	if err != nil {
		return "", false, err
	}
	dir := filepath.Join(parent, parts[len(parts)-1])
	if err := setup.EnsurePrivateDir(dir); err != nil {
		return "", adopted, err
	}
	return dir, adopted, nil
}

// connectStatePath is connectStateDir's path, created nothing: for commands
// that only read the connector's state, and must not make a directory to do
// it.
func connectStatePath(profile string, file setup.File, shadow bool) (string, error) {
	if _, err := setup.Path("", profile); err != nil {
		return "", err
	}
	stateHome, err := connectStateHome()
	if err != nil {
		return "", err
	}
	parts := connectStateParts(profile, file, shadow)
	dir := filepath.Join(append([]string{stateHome}, parts...)...)
	legacy := filepath.Join(filepath.Dir(dir), connector.LegacyStateDirName(file.AccountID, file.Agent.PersonID))
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		if _, err := os.Lstat(legacy); err == nil {
			return legacy, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	return dir, nil
}

// A fresh profile never borrows another profile's ledger. Name where earlier
// work lives so an upgrade does not silently look like it lost that work.
func warnConnectSiblingState(logger *slog.Logger, dir string, file setup.File, profile string) {
	entries, err := os.ReadDir(filepath.Dir(dir))
	if err != nil {
		logger.Warn("connector: could not inspect sibling state", "error", err)
		return
	}
	prefix := strings.TrimSuffix(connector.StateDirName(file.AccountID, file.Agent.PersonID, ""), "-")
	legacyName := connector.LegacyStateDirName(file.AccountID, file.Agent.PersonID)
	for _, entry := range entries {
		if entry.Name() == filepath.Base(dir) || (entry.Name() != prefix && entry.Name() != legacyName && !strings.HasPrefix(entry.Name(), prefix+"-")) {
			continue
		}
		sibling := filepath.Join(filepath.Dir(dir), entry.Name())
		if _, err := os.Lstat(filepath.Join(sibling, connector.LedgerFile)); err == nil {
			logger.Warn("connector: this profile has no ledger; earlier cursor, hold and records remain in sibling state; entering at the present unless --since selects an earlier event",
				"profile", profile, "sibling", sibling)
		}
	}
}

func connectStateParts(profile string, file setup.File, shadow bool) []string {
	group := "connect"
	if shadow {
		// An isolated ledger, lock and checkpoint: a shadow never shares a
		// position or a record with the connector it watches beside.
		group = "connect-shadow"
	}
	return []string{"basecamp", group, connector.StateDirName(file.AccountID, file.Agent.PersonID, profile)}
}

func runConnect(cmd *cobra.Command, f *connectRunFlags) error {
	f.pingsSet, f.noPingsSet = cmd.Flags().Changed("pings"), cmd.Flags().Changed("no-pings")
	if !connectSupportedOS(runtime.GOOS) {
		return connectUnsupportedOSError(runtime.GOOS)
	}
	app := appctx.FromContext(cmd.Context())
	ctx := cmd.Context()

	name := app.Config.ActiveProfile
	if name == "" {
		return output.ErrUsageHint("The connector needs the agent's profile", "Pass -P/--profile <name>, a profile set up with `basecamp connect setup`.")
	}
	if !isValidProfileName(name) {
		return output.ErrUsage(fmt.Sprintf("Invalid profile name %q", name))
	}
	if os.Getenv("BASECAMP_TOKEN") != "" {
		return errEnvTokenShadows("the connector acts only as the agent its profile holds, and BASECAMP_TOKEN would override it")
	}
	buckets, err := parseProjectIDs(f.projects)
	if err != nil {
		return err
	}
	// Before the account is read or the feed is touched: a flag that cannot
	// mean anything is a mistake to say so about, not one to act around.
	since, err := connectSinceOverride(f.since)
	if err != nil {
		return err
	}
	pingsFlag, err := connectPingsFlag(f, len(buckets) > 0, name)
	if err != nil {
		return err
	}

	path, err := setup.Path(config.GlobalConfigDir(), name)
	if err != nil {
		return output.ErrUsage(err.Error())
	}
	file, err := setup.Load(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return output.ErrUsageHint(fmt.Sprintf("Profile %q is not set up as a connector", name), "Run: basecamp connect setup -P "+shellQuote(name))
	case err != nil:
		return output.ErrUsageHint("connect.json cannot be used: "+setup.ErrorText(err), connectResetHint(name))
	}
	// Which coding agents do the work, when the run does it itself: settled
	// before anything is read from Basecamp, so a mistyped agent or one that
	// is not installed ends the start rather than the first request.
	if f.sessionQueue {
		// A shadow keeps nothing for anyone, and a runner takes the requests
		// itself: a queue beside either would never be read, or be read
		// twice.
		switch {
		case f.shadow:
			return output.ErrUsage("A shadow run hands nothing off, so it keeps no session queue: drop --shadow or --session-queue")
		case f.runner.requested():
			return output.ErrUsage("--session-queue keeps requests for a session, and the flags that have the connector do the work give them to an orchestrator: pass one or the other (--orchestrator and --worker, their -model and -effort, --permissions, --max-workers, --run)")
		}
	}
	var start connectRunnerStart
	if f.runner.requested() {
		if f.shadow {
			return output.ErrUsage("A shadow run hands nothing off, so it has no orchestrator: drop --shadow, or the flags that have the connector do the work (--orchestrator and --worker, their -model and -effort, --permissions, --max-workers, --run)")
		}
		if start, err = connectRunnerSettle(f.runner, connectRunnerConfigPath(path)); err != nil {
			return err
		}
	}

	account, err := connectAccount(app, name)
	if err != nil {
		return err
	}
	if !accountIDsEqual(account, file.AccountID) {
		return output.ErrUsage(fmt.Sprintf("connect.json was set up in account %s, and profile %q is bound to account %s", file.AccountID, name, account))
	}
	// A look at the lock first, under the agent connect.json names: a
	// second connector for an agent already running says so now, not after
	// waiting out a silent keyring or a rate limit for a credential it would never use. Only a look:
	// until the credential is proven to be that agent, holding its lock
	// through the wait could keep the agent's real connector from starting.
	// The lock is taken for the run once the identity is verified.
	stateDir, err := connectStatePath(name, file, f.shadow)
	if err != nil {
		return output.ErrUsage("The connector's state directory cannot be used: " + err.Error())
	}
	if err := connectLockFree(stateDir, file.AccountID, file.Agent.PersonID); err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), nil))
	// The first credential read waits out a keyring that does not answer,
	// as the token wait below does: a slow keyring says nothing about the
	// credential, and the connector starts once the keyring answers.
	var kind string
	var creds *auth.Credentials
	readSignals, stopReadSignals := connector.NotifyShutdown()
	err = awaitConnectToken(ctx, keyringBoundedStartRead(time.Now, func(ctx context.Context) error {
		var err error
		if kind, err = connectCredentialKind(ctx, app); err != nil || kind == "" {
			return err
		}
		creds, err = app.Auth.GetStore().LoadContext(ctx, app.Auth.CredentialKey())
		if err != nil && !auth.KeyringUnavailable(err) {
			return output.ErrAuth("The stored credential could not be read: " + setup.ErrorText(err))
		}
		return err
	}), connectStartWait{Log: func(line string) { logger.Warn(line) }, Signals: readSignals, Waiting: "the agent's credential from the system keyring"})
	stopReadSignals()
	select {
	case sig, ok := <-readSignals:
		// Delivered after the wait had finished, before the stop took.
		if ok {
			return connectStoppedBySignal(sig)
		}
	default:
	}
	if err != nil {
		return err
	}
	if kind == "" {
		return output.ErrAuth(fmt.Sprintf("Profile %q holds no credential", name))
	}

	tokens := &managerTokens{mgr: app.Auth, refusal: &loginRefusal{}}
	// Every read below needs a token first. One the running feed would
	// wait for is waited for here too, rather than ending the start.
	startSignals, stopStartSignals := connector.NotifyShutdown()
	err = awaitConnectToken(ctx, tokens, connectStartWait{Log: func(line string) { logger.Warn(line) }, Signals: startSignals})
	stopStartSignals()
	select {
	case sig, ok := <-startSignals:
		// Delivered after the wait had finished, before the stop took.
		if ok {
			return connectStoppedBySignal(sig)
		}
	default:
	}
	who := connectRunAs{Kind: kind, Profile: name, IdentityID: file.Agent.IdentityID}
	if err != nil {
		return connectStartFailure(ctx, who, err)
	}
	client := connectSDKClient(app, tokens)
	accountClient := client.ForAccount(account)
	me, err := (setup.SDKReader{Client: accountClient}).Me(ctx)
	if err != nil {
		return connectStartFailure(ctx, who, err)
	}
	who.Name = me.Name
	if err := checkConnectAgent(ctx, app, client, kind, creds.OAuthType, me, name, file); err != nil {
		return err
	}
	agentID := me.ID
	stateDir, adopted, err := prepareConnectStateDir(name, file, f.shadow)
	if adopted {
		logger.Warn("connector: adopted legacy state; cursor, hold and held records belong to this profile now",
			"profile", name, "from", filepath.Join(filepath.Dir(stateDir), connector.LegacyStateDirName(file.AccountID, agentID)), "to", stateDir)
	}
	switch {
	case errors.Is(err, connector.ErrAlreadyRunning):
		return &output.Error{Code: output.CodeLockUnavailable, Message: err.Error()}
	case err != nil:
		return output.ErrUsage("The connector's state directory cannot be used: " + err.Error())
	}
	lock, err := acquireConnectLock(stateDir, account, agentID)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release() }()
	if f.runner.requested() {
		// Under the lock, the identity verified: what this start named is
		// kept for the profile only now that the start is going ahead.
		if err := start.keep(connectRunnerConfigPath(path)); err != nil {
			return err
		}
	}
	pings, savePings, err := connectRunPings(lock, name, file, f.shadow, pingsFlag, len(buckets) > 0, creds)
	if err != nil {
		return err
	}
	policy, err := file.Policy(agentID)
	if err != nil {
		return output.ErrUsage(err.Error())
	}
	policy.Buckets = buckets
	policy.HearsPings = pings.Hears
	// Admission, the handoff, the lock and the start line all read whether
	// the run hears Pings from the policy, so the line says what admission
	// was given.
	heard := connectPings{Hears: policy.HearsPings, Because: pings.Because}
	lock.NotePings(heard.Hears, heard.Because)
	if savePings {
		// Under the lock: no other start of this profile writes it at once.
		if err := connector.SavePingsChoice(stateDir, connector.PingsChoice{Hears: pings.Hears, Because: pings.Because, At: time.Now().UTC()}); err != nil {
			return output.ErrUsageHint("Whether this connector hears Pings could not be saved, so a restart would not keep it: "+setup.ErrorText(err),
				connectPingsRemedy(filepath.Join(stateDir, connector.PingsFile), name))
		}
	}

	if _, err := os.Lstat(filepath.Join(stateDir, connector.LedgerFile)); errors.Is(err, os.ErrNotExist) {
		warnConnectSiblingState(logger, stateDir, file, name)
	}
	ledger, err := connector.OpenLedger(filepath.Join(stateDir, connector.LedgerFile))
	if err != nil {
		return err
	}
	defer func() { _ = ledger.Close() }()

	if f.hold {
		// Before intake starts: nothing this run admits may dispatch ahead of
		// the marker.
		held, err := ledger.SetHold(ctx, operatorName(), connector.HoldByOperator)
		if err != nil {
			return err
		}
		logger.Info("connector: held", "generation", held.Hold.Generation, "tagged_for_review", held.Tagged, "held", held.Held)
	}
	if hold, ok, err := ledger.HoldMarker(ctx); err != nil {
		return err
	} else if ok {
		logger.Warn("connector: the hold stands; nothing is dispatched or posted until `basecamp connect release`",
			"since", hold.HeldAt, "by", richtext.SanitizeSingleLine(hold.HeldBy))
	}
	if !f.sessionQueue {
		// Only a start with the queue hands these over. Said at every other
		// start, so a request someone was told is being looked at does not
		// wait on in silence.
		waiting, oldest, err := ledger.SessionWaiting(ctx)
		if err != nil {
			return err
		}
		if waiting > 0 {
			logger.Warn("connector: requests are waiting for a session, and only a start with --session-queue hands them over; `basecamp connect status` counts them",
				"waiting", waiting, "oldest_queued_at", oldest)
		}
	}
	lines := ndjson.NewWriter(cmd.OutOrStdout())
	var connectorLog *os.File
	if f.runner.requested() {
		// The orchestrator searches the connector's output the way the skill
		// searches the output file of a connector it started, so the lines
		// are kept as well as printed.
		if _, err := ensurePrivateChain(stateDir, filepath.Base(connectRunnerDir(stateDir))); err != nil {
			return output.ErrUsage("The connector's state directory cannot be used: " + err.Error())
		}
		if connectorLog, err = openConnectorLog(connectRunnerDir(stateDir)); err != nil {
			return err
		}
		defer func() { _ = connectorLog.Close() }()
		lines = ndjson.NewWriter(io.MultiWriter(cmd.OutOrStdout(), connectorLog))
	}

	queue, err := connector.NewQueue(connector.DefaultBacklogWarn, connector.DefaultBacklogPause)
	if err != nil {
		return err
	}
	live, err := eventfeed.NewLive(&basecamp.Config{BaseURL: app.Config.BaseURL}, &feedTokens{managerTokens: *tokens, log: func(line string) { logger.Warn(line) }}, account, eventfeed.AccountLane, connectSDKOptions()...)
	if err != nil {
		return err
	}
	intakeOpts := connector.LiveOptions(live)
	intakeOpts.AccountID = account
	intakeOpts.ConsumerNamespace = connectConsumerNamespace(agentID, f.shadow)
	intakeOpts.Filters = eventfeed.Filters{Buckets: buckets, ExcludePerformers: []int64{agentID}, ActorTypes: connectActorTypes(policy)}
	intakeOpts.SinceEventID = since
	// Taken before anything is read or judged, so nothing this run admits is
	// taken for an earlier run's.
	started, catchUp := time.Now(), time.Duration(file.CatchingUp())
	intakeOpts.CatchUpSince = started.Add(-max(catchUp, connector.HandoffGrace))
	intakeOpts.Ledger = ledger
	intakeOpts.Queue = queue
	intakeOpts.Lines = lines
	intakeOpts.Logger = logger
	intakeOpts.Membership = connector.SDKMembership{Client: accountClient}
	intake, err := connector.New(intakeOpts)
	if err != nil {
		return err
	}

	// connect.json's served projects as they are now, for admission and the
	// handoff alike: both reload from the same place and share one cache, so
	// a setup change reaches the next decision without a restart. A reading
	// is at most connectServedTTL old — see TestConnectServedTTLStaysSmall.
	served := newConnectServed(path, file, logger)

	reads := admission.NewSDKReads(&basecamp.Config{BaseURL: app.Config.BaseURL}, tokens, account, connectSDKOptions()...)
	admitter, err := admission.NewAdmitter(policy, reads, admission.WithServed(served.Current))
	if err != nil {
		return output.ErrUsage(err.Error())
	}

	signals, stopSignals := connector.NotifyShutdown()
	defer stopSignals()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		received os.Signal
		mu       sync.Mutex
	)
	go func() {
		select {
		case sig := <-signals:
			mu.Lock()
			received = sig
			mu.Unlock()
			logger.Info("connector: shutting down", "signal", sig.String())
			cancel()
		case <-runCtx.Done():
			return
		}
		// A second signal is a person who has waited long enough: the
		// settlement each live attempt is in the middle of may be waiting on
		// Basecamp, and this leaves it for the next start to recover rather
		// than making them wait.
		sig := <-signals
		logger.Error("connector: stopping now; live attempts are left for the next start to settle", "signal", sig.String())
		os.Exit(connector.ExitCodeForSignal(sig))
	}()

	// The session queue, when a session takes the requests itself. Its
	// socket is open before anything is kept, so a session asking as the
	// connector starts finds it.
	var (
		session         *connector.SessionQueue
		sessionListener net.Listener
	)
	if f.sessionQueue {
		session, err = connector.NewSessionQueue(connector.SessionQueueOptions{
			Ledger: ledger, Policy: policy, Served: served.Current, Buckets: buckets, Pings: policy.HearsPings, AgentID: agentID, Logger: logger,
		})
		if err != nil {
			return err
		}
		if sessionListener, err = listenConnectSessionQueue(runCtx, stateDir); err != nil {
			return err
		}
		defer sessionListener.Close()
	}

	// The runner, when the run does the work itself. Its stop is the one the
	// orchestrator or the person asks for with `basecamp connect stop`.
	var (
		work    *runner.Runner
		restart atomic.Bool
		deliver func(context.Context, connector.HandoffLine) error
	)
	if f.runner.requested() {
		startLine := fmt.Sprintf("It runs as profile %s; pings=%t (%s).", name, heard.Hears, heard.Describe())
		work, err = newConnectRunner(name, stateDir, path, start, connectorLog, startLine, reads.Summaries, connectOnHoldAbove(accountClient, logger), ledger.Held,
			func(again bool) {
				restart.Store(again)
				logger.Info("connector: stopping, asked through its runner", "restart", again)
				cancel()
			}, logger)
		if err != nil {
			return output.ErrUsage("The runner cannot start: " + err.Error())
		}
		deliver = work.Deliver
	}

	stopState, stopDetail := connector.ConnectionStopped, ""
	defer func() {
		// Whatever ended the run, status says it is not running any more.
		_ = ledger.NoteConnection(context.WithoutCancel(ctx), stopState, stopDetail)
	}()
	if !f.shadow {
		warnConnectPingsPeers(logger, heard, name, file)
	}
	attrs := connectRunningAttrs(name, account, agentID, f.shadow, len(file.Projects), buckets, heard, stateDir)
	if f.sessionQueue {
		attrs = append(attrs, "session_queue", true)
	}
	if !f.shadow {
		attrs = append(attrs, "catch_up", file.CatchingUp().String())
	}
	logger.Info("connector: running", attrs...)

	var (
		wg       sync.WaitGroup
		errOnce  sync.Once
		firstErr error
	)
	runPart := func(part string, fn func(context.Context) error) {
		wg.Go(func() {
			err := fn(runCtx)
			if runCtx.Err() == nil {
				// Whether it failed or simply returned, this part has stopped
				// while the rest were still running: the connector is not
				// doing its job, and must not exit as though it were.
				errOnce.Do(func() {
					if err == nil {
						err = errors.New("stopped on its own")
					}
					firstErr = fmt.Errorf("%s: %w", part, err)
				})
			}
			// One part ending ends the connector: intake without admission,
			// or dispatch without intake, is a connector silently doing half
			// its job.
			cancel()
		})
	}
	if err := ledger.NoteConnection(ctx, connector.ConnectionRunning, ""); err != nil {
		logger.Warn("connector: could not record that it runs, for status", "error", err)
	}
	runPart("intake", intake.Run)
	runPart("admission", func(ctx context.Context) error {
		return connector.RunAdmission(ctx, connector.AdmissionOptions{Ledger: ledger, Queue: queue, Admitter: admitter, Lines: lines, Logger: logger})
	})
	if !f.shadow {
		// Each trusted request someone made of the agent is acknowledged
		// with a boost, unless connect.json turns that off, then goes to
		// stdout for the session that started the connector, and the
		// connector is done with it. A shadow runs no handoff, so it posts
		// nothing; a hold hands nothing off, so it boosts nothing.
		runPart("handoff", func(ctx context.Context) error {
			return connector.RunHandoff(ctx, connector.HandoffOptions{
				Ledger: ledger, Served: served.Current, Buckets: buckets, Pings: policy.HearsPings, AgentID: agentID,
				Lines: lines, Logger: logger, Started: started, CatchUp: catchUp, Policy: policy,
				AckContent: file.Ack().Content, Booster: connector.SDKBooster{Client: accountClient},
				Deliver: deliver, Session: session,
			})
		})
	}
	if session != nil {
		runPart("session queue", func(ctx context.Context) error {
			return connector.ServeSessionQueue(ctx, sessionListener, session)
		})
	}
	if work != nil {
		runPart("runner", work.Run)
	}
	wg.Wait()

	mu.Lock()
	sig := received
	mu.Unlock()
	switch {
	case sig != nil:
		return connectStoppedBySignal(sig)
	case firstErr != nil:
		// A refused refresh deletes the login, so when another read met it
		// first, the part that stopped the run only found no credential.
		if refusal := tokens.refusal.get(); refusal != nil {
			firstErr = refusal
		}
		var err error
		refused := func() bool { return confirmCredentialRefused(context.WithoutCancel(ctx), app, kind, name) }
		stopState, stopDetail, err = connectorStoppedBy(firstErr, who, refused)
		if err != firstErr { //nolint:errorlint // identity: was firstErr put in the person's words
			logger.Error("connector: Basecamp refused the agent's credential", "error", firstErr)
		}
		return err
	case ctx.Err() != nil:
		return ctx.Err()
	case restart.Load():
		return errConnectRestart
	}
	return nil
}

// connectRunAs is who a connector runs as, for the words its refusals use:
// the kind of credential, the name Basecamp gave (empty until it is read),
// the profile, and a bot user's pinned identity.
type connectRunAs struct {
	Kind       string
	Name       string
	Profile    string
	IdentityID int64
}

// connectorStoppedBy is what the connector exits with when one of its parts
// stopped it with err, and the connection state status keeps for that. The
// stop people meet, Basecamp refusing the agent's credential, is said in
// their words (errCredentialRefused); anything else is returned as it is.
// The feed's authorization_failed counts forbidden answers too, so it is
// called a refusal only when refused, asking Basecamp, confirms it; a
// refused token renewal is already Basecamp's answer.
func connectorStoppedBy(err error, who connectRunAs, refused func() bool) (state, detail string, exit error) {
	credentialRefused := errors.Is(err, auth.ErrAgentCredentialRefused) || errors.Is(err, auth.ErrLoginRefused) ||
		(feedAuthorizationFailed(err) && refused())
	if !credentialRefused {
		return connector.ConnectionStopped, "", err
	}
	state, e := errCredentialRefused(who)
	return state, e.Message, e
}

// errCredentialRefused says Basecamp refused whose credential in the words
// for its kind, with the connection state status keeps for it: an Agent was
// disconnected and is reconnected; a bot user's login was refused and the
// bot signs in again.
func errCredentialRefused(who connectRunAs) (state string, e *output.Error) {
	if who.Kind == setup.KindBotUser {
		return connector.ConnectionSignedOut, errBotSignedOut(who.Name, who.Profile, who.IdentityID)
	}
	return connector.ConnectionDisconnected, errAgentDisconnected(who.Name, who.Profile)
}

// acquireConnectLock takes the connector's instance lock for the run, or
// says another connector for this profile already holds it.
func acquireConnectLock(stateDir, account string, agentID int64) (*connector.InstanceLock, error) {
	lock, err := connector.AcquireInstanceLock(stateDir, account, agentID, time.Now())
	if errors.Is(err, connector.ErrAlreadyRunning) {
		return nil, &output.Error{Code: output.CodeLockUnavailable, Message: err.Error()}
	}
	return lock, err
}

// connectLockFree reports, by taking and at once releasing it, whether the
// instance lock is free: the start's look before it waits for a token.
func connectLockFree(stateDir, account string, agentID int64) error {
	if _, err := os.Lstat(stateDir); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	var lock *connector.InstanceLock
	var err error
	if filepath.Base(stateDir) == connector.LegacyStateDirName(account, agentID) {
		lock, err = connector.AcquireLegacyInstanceLock(stateDir, account, agentID)
		if errors.Is(err, connector.ErrAlreadyRunning) {
			return &output.Error{Code: output.CodeLockUnavailable, Message: err.Error()}
		}
		if err != nil {
			return err
		}
	} else {
		lock, err = acquireConnectLock(stateDir, account, agentID)
		if err != nil {
			return err
		}
	}
	return lock.Release()
}

// connectStartFailure is what a start that could not learn who it is exits
// with. Stopped by a signal, or because ctx itself ended, it says so as it
// is; a request's own timeout is not the connector stopping.
// Refused while the connector wasn't running, it is said the way a running
// connector says it, with no name, since reading it failed.
// Anything else is a failure to read who the profile is.
func connectStartFailure(ctx context.Context, who connectRunAs, err error) error {
	var e *output.Error
	switch {
	case ctx.Err() != nil,
		errors.As(err, &e) && (e.Code == output.CodeTerminated || e.Code == output.CodeInterrupted):
		return err
	case agentDisconnectedAtStart(who.Kind, err), botSignedOutAtStart(who.Kind, err):
		_, refused := errCredentialRefused(who)
		return refused
	}
	return output.ErrAuth(fmt.Sprintf("Could not read who profile %q is: %s", who.Profile, setup.ErrorText(err)))
}

// agentDisconnectedAtStart reports whether the connector's first read of who
// it is failed because Basecamp refused an Agent's credential: a token
// renewal it refused, or a token minted before the disconnect that it no
// longer takes (disconnecting doesn't revoke tokens, so one can still be
// cached).
func agentDisconnectedAtStart(kind string, err error) bool {
	if kind != setup.KindAgent || err == nil {
		return false
	}
	var apiErr *basecamp.Error
	return errors.Is(err, auth.ErrAgentCredentialRefused) ||
		(errors.As(err, &apiErr) && apiErr.HTTPStatus == http.StatusUnauthorized)
}

// botSignedOutAtStart reports whether the connector's first read of who it
// is failed because Basecamp refused a bot user's refresh. A 401 alone is
// not that answer for a bot user, whose access token can be turned away
// while its login stands; it keeps its own error.
func botSignedOutAtStart(kind string, err error) bool {
	return kind == setup.KindBotUser && errors.Is(err, auth.ErrLoginRefused)
}

// confirmCredentialRefused asks Basecamp whether it still takes the
// profile's credential, and reports true when Basecamp says it does not.
// Anything short of that answer, a rate limit, a server fault, the network,
// a timeout, reports false, and the stop keeps its own error.
func confirmCredentialRefused(ctx context.Context, app *appctx.App, kind, name string) bool {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if kind == setup.KindBotUser {
		return botLoginRefused(ctx, app, name)
	}
	refused, _ := agentCredentialRefused(ctx, app, name)
	return refused
}

// botLoginRefused reports whether Basecamp refuses the profile's bot-user
// login. A 401 for the token in hand cannot say: it may only have been
// turned away before its time, which a refresh repairs. So the login is
// refreshed first, and a refresh the token endpoint refuses is Basecamp's
// answer; then who the fresh token is is read, and a 401 for it is the
// answer too. A login that cannot be refreshed at all, one stored from a
// bare token, is asked about with the token it has, the only one it will
// ever have.
func botLoginRefused(ctx context.Context, app *appctx.App, name string) bool {
	creds, err := app.Auth.GetStore().LoadContext(ctx, app.Auth.CredentialKey())
	if err != nil {
		return false
	}
	if creds.RefreshToken != "" {
		if app.Auth.RefreshRefusal(creds) != nil {
			return false
		}
		if err := app.Auth.Refresh(ctx); err != nil {
			return errors.Is(err, auth.ErrLoginRefused)
		}
	}
	token, err := app.Auth.AccessToken(ctx)
	if err != nil {
		return errors.Is(err, auth.ErrLoginRefused)
	}
	accountID, err := connectAccount(app, name)
	if err != nil {
		return false
	}
	client := connectSDKClient(app, &basecamp.StaticTokenProvider{Token: token}).ForAccount(accountID)
	_, err = client.People().Me(ctx)
	var apiErr *basecamp.Error
	return errors.As(err, &apiErr) && apiErr.HTTPStatus == http.StatusUnauthorized
}

// feedAuthorizationFailed reports whether err is the event feed ending on
// repeated authorization failures.
func feedAuthorizationFailed(err error) bool {
	var terminal *eventfeed.TerminalError
	return errors.As(err, &terminal) && terminal.Reason == eventfeed.ReasonAuthorizationFailed
}

// errAgentDisconnected says the connector stopped because its agent was
// disconnected, in the words guided setup uses for the same thing, and how to
// reconnect.
func errAgentDisconnected(agent, profile string) *output.Error {
	who := richtext.SanitizeSingleLine(agent)
	if who == "" {
		who = "your agent"
	}
	e := output.ErrAuth(fmt.Sprintf("Profile %q's connection to %s was disconnected in Basecamp, or replaced by a newer connection", richtext.SanitizeSingleLine(profile), who))
	e.Hint = agentReconnectHint(profile)
	return e
}

// errBotSignedOut says the connector stopped because Basecamp refused its
// bot user's login, and how to sign the bot in again: the login setup's own
// refusal names, pinned to the identity connect.json records.
func errBotSignedOut(bot, profile string, identity int64) *output.Error {
	who := richtext.SanitizeSingleLine(bot)
	if who == "" {
		who = "Your bot user"
	}
	e := output.ErrAuth(who + " is no longer signed in: Basecamp refused its login")
	e.Hint = botSignInHint(profile, identity)
	return e
}

// agentReconnectHint is the command that connects a connector's Agent again.
func agentReconnectHint(profile string) string {
	return "Reconnect it: basecamp connect setup -P " + richtext.ShellQuote(profile)
}

// connectRecoveryHint is how the agent gets back in after a run that ended
// in state, and empty for a state that is not a refused credential.
func connectRecoveryHint(state, profile string, identity int64) string {
	switch state {
	case connector.ConnectionDisconnected:
		return agentReconnectHint(profile)
	case connector.ConnectionSignedOut:
		return botSignInHint(profile, identity)
	}
	return ""
}

// botSignInHint is the command that signs a connector's bot user in again,
// pinned to its identity unless a connect.json that cannot be read leaves
// that unknown.
func botSignInHint(profile string, identity int64) string {
	hint := "Sign it in again: basecamp auth login -P " + richtext.ShellQuote(profile)
	if identity > 0 {
		hint += fmt.Sprintf(" --expect-identity %d", identity)
	}
	return hint
}

// connectSinceOverride is the feed position --since asks for. Zero is the
// default and means "resume from the ledger"; intake takes only a positive
// value as an override (connector.Options.SinceEventID), so a negative one
// would be accepted here and then quietly ignored there — the run would
// resume from the ledger while the person who typed it believes they moved
// the position.
func connectSinceOverride(since int64) (int64, error) {
	if since < 0 {
		return 0, output.ErrUsage("--since takes the event id to enter the feed just after; the default, 0, resumes from the ledger")
	}
	return since, nil
}

// connectConsumerNamespace names a run's checkpoint lineage. It stays keyed
// by agent so adopted checkpoints retain their keys; each profile's separate
// ledger isolates that lineage. The server never sees this namespace. A shadow run
// gets its own: it has its own state directory, ledger, lock and checkpoint
// already (connectStateDir), and intake's contract is that two connectors in
// one account never share a lineage (connector.Options.ConsumerNamespace) —
// a shadow running beside the connector it watches is two.
func connectConsumerNamespace(agentID int64, shadow bool) string {
	name := "basecamp-connect-" + strconv.FormatInt(agentID, 10)
	if shadow {
		return name + "-shadow"
	}
	return name
}

// connectSupportedOS is where the connector runs: Linux and macOS, the
// platforms it has been tested on.
func connectSupportedOS(goos string) bool {
	return goos == "linux" || goos == "darwin"
}

// connectSupportedOSReason is why, in one place: the run command's refusal and
// doctor's Platform check say the same thing, so a person who meets one and
// then the other is not told two different stories about their machine.
const connectSupportedOSReason = "it has only been tested there"

// connectUnsupportedOSError is the refusal on a platform the connector does
// not run on, given by the run command and by `service install`, which would
// otherwise write a unit that supervises a process that cannot start.
//
// It opens on the connector rather than on "basecamp connect ..." because a
// refusal is prose, not a command to run, and a hint that begins like a
// command is read as one — by a person, and by TestHintCommandsResolve.
func connectUnsupportedOSError(goos string) error {
	return output.ErrUsage(fmt.Sprintf("The connector runs on Linux and macOS only, not %s: %s", goos, connectSupportedOSReason))
}

// connectServed is connect.json's served projects as they are now, not as
// they were at start: a project removed by `connect setup --unserve` stops
// being handed off without a restart. A file that no longer loads, or
// that now names another agent or account, authorizes nothing.
type connectServed struct {
	path     string
	agent    setup.Agent
	account  string
	log      *slog.Logger
	now      func() time.Time
	mu       sync.Mutex
	loadedAt time.Time
	projects map[int64]admission.Project
	// err is why the last reload could not answer. It is kept apart from an
	// empty map on purpose: "the operator serves no projects" and "nothing
	// could read the file" are different answers, and only the first is
	// safe to tell a person on a card (Copilot on #765).
	err     error
	failing bool
}

// connectServedTTL is how long a read of connect.json is reused.
const connectServedTTL = 2 * time.Second

func newConnectServed(path string, file setup.File, log *slog.Logger) *connectServed {
	return &connectServed{path: path, agent: file.Agent, account: file.AccountID, log: log, now: time.Now}
}

// Current returns a copy of the projects connect.json serves as of the last
// read, or the reason it could not be read. "As of the last read" is the
// honest span: a reading is reused for connectServedTTL, and no lock is
// taken, so a `connect setup --unserve` can complete between any read and
// whatever the caller goes on to do with it — for the handoff, a boost and a
// line later (#952; #771 closed the same window for the dispatcher, under the
// lock). The handoff treats an error as authorizing nothing; admission holds
// the record as a configuration error rather than answering that the project
// is not served.
func (r *connectServed) Current() (map[int64]admission.Project, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// A failure is cached for the TTL exactly as an answer is. Reloading on
	// every call while the file is broken would read it once per event in
	// admission and once per tick in the handoff (Copilot on #765); the answer
	// would not change, and the log line is written once either way.
	if (r.projects == nil && r.err == nil) || r.now().Sub(r.loadedAt) >= connectServedTTL {
		r.reload()
	}
	return r.answer()
}

// answer is the reader's answer from whatever the last reload left: a copy of
// the served projects, or the reason there is none. r.mu is held.
func (r *connectServed) answer() (map[int64]admission.Project, error) {
	if r.err != nil {
		return nil, r.err
	}
	out := make(map[int64]admission.Project, len(r.projects))
	for k, v := range r.projects {
		out[k] = v
	}
	return out, nil
}

func (r *connectServed) reload() {
	r.loadedAt = r.now()
	file, err := setup.Load(r.path)
	switch {
	case err != nil:
		err = fmt.Errorf("connect.json cannot be read: %w", err)
	case file.Agent != r.agent || file.AccountID != r.account:
		err = errors.New("connect.json now names another agent or account")
	}
	if err != nil {
		if !r.failing {
			r.log.Error("connector: handing off nothing until connect.json is usable again", "error", err)
		}
		r.failing = true
		r.projects, r.err = nil, err
		return
	}
	if r.failing {
		r.log.Info("connector: connect.json is usable again")
	}
	r.failing = false
	r.err = nil
	r.projects = make(map[int64]admission.Project, len(file.Projects))
	for bucket, project := range file.Projects {
		r.projects[bucket] = project
	}
}

func parseProjectIDs(raw []string) ([]int64, error) {
	var out []int64
	for _, r := range raw {
		id, err := parsePositiveID("--project", r)
		if err != nil {
			return nil, err
		}
		if id == 0 {
			return nil, output.ErrUsage("Invalid --project \"\": expected a numeric id")
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out, nil
}

// repeatedString is a string flag that may be given more than once, or as a
// comma-separated list.
type repeatedString []string

func (r *repeatedString) String() string { return strings.Join(*r, ",") }

func (r *repeatedString) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		*r = append(*r, strings.TrimSpace(part))
	}
	return nil
}

func (r *repeatedString) Type() string { return "string" }

// connectRunningAttrs is what the connector logs as it starts. It says how
// many projects the agent serves, and, only when --project narrowed the run,
// which ones this run is limited to: a bare count of the narrowing read as
// "serving nothing" when there was none.
func connectRunningAttrs(profile, account string, agentID int64, shadow bool, served int, only []int64, pings connectPings, stateDir string) []any {
	attrs := []any{"profile", richtext.SanitizeSingleLine(profile), "account", account,
		"agent_person_id", agentID, "shadow", shadow, "served_projects", served}
	if len(only) > 0 {
		attrs = append(attrs, "only_projects", only)
	}
	attrs = append(attrs, "pings", pings.Hears, "pings_because", pings.Describe())
	return append(attrs, "state", richtext.SanitizeSingleLine(stateDir))
}

// connectActorTypes is the feed's actor filter. People only, as always,
// unless connect.json allows other agents to mention this one: then agents'
// events are asked for too, and admission's gate discards every one but an
// allowed agent's mention. A change of filter re-enters the feed under a new
// lineage, resuming after the last event served, so nothing is replayed.
func connectActorTypes(policy admission.Policy) []string {
	if len(policy.Trust.AgentIDs) > 0 {
		return []string{"agent", "person"}
	}
	return []string{"person"}
}

// connectStartRead is a start-up credential read in the shape the start's
// token wait takes, so a keyring that does not answer is waited out on the
// same rule (tokenRetry) rather than ending the start.
type connectStartRead func(ctx context.Context) error

func (r connectStartRead) AccessToken(ctx context.Context) (string, error) { return "", r(ctx) }

// keyringBoundedStartRead is read as a connectStartRead that waits out a
// keyring that does not answer for connectKeyringOutageLimit, as the
// running feed does, and then ends the start with the reason rather than
// waiting unseen for a keyring that may never answer again.
func keyringBoundedStartRead(now func() time.Time, read func(context.Context) error) connectStartRead {
	var downSince time.Time
	return func(ctx context.Context) error {
		err := read(ctx)
		if ctx.Err() != nil || !auth.KeyringUnavailable(err) {
			downSince = time.Time{}
			return err
		}
		if downSince.IsZero() {
			downSince = now()
		}
		if down := now().Sub(downSince); down >= connectKeyringOutageLimit {
			return &output.Error{
				Code:    output.CodeKeyringUnavailable,
				Message: fmt.Sprintf("The system keyring has not given up the agent's credential for %s, so the connector cannot start: %s", down.Round(time.Second), output.AsError(err).Message),
				Hint: "Nothing was changed, and the credential is still in the keyring: start the connector again. " +
					"If this keeps happening, check that the desktop keyring (the Secret Service: gnome-keyring or KeePassXC) is running and unlocked.",
				// Neither retryable nor wrapping the outage: the start's
				// wait must end on it (tokenRetry), not wait again.
			}
		}
		return err
	}
}
