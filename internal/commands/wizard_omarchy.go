package commands

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	omarchyBasecampPluginID     = "37signals.basecamp"
	omarchyBasecampPluginSource = "https://github.com/basecamp/omarchy-basecamp-plugin.git"
	omarchySetupTimeout         = time.Minute
	// omarchyBasecampPluginSection is the bar section a fresh install takes.
	omarchyBasecampPluginSection = "tray"
	// omarchyDiscoveryAttempts bounds the wait for the shell to list a plugin
	// just added, as `omarchy plugin add` does.
	omarchyDiscoveryAttempts = 40
)

// omarchyDiscoveryInterval is the pause between those attempts; a variable so
// tests need not wait it out.
var omarchyDiscoveryInterval = 50 * time.Millisecond

type omarchyPluginOutcome struct {
	Detected bool
	Status   string
	Detail   string
	Manual   string
}

func (o omarchyPluginOutcome) failed() bool {
	return o.Status == "failed"
}

func detectOmarchy() bool {
	if os.Getenv("OMARCHY_PATH") != "" {
		return true
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(home, ".local", "state", "omarchy"))
	return err == nil && info.IsDir()
}

func setupOmarchyPlugin(ctx context.Context) omarchyPluginOutcome {
	if !detectOmarchy() {
		return omarchyPluginOutcome{}
	}
	return ensureOmarchyPlugin(ctx, runOmarchySetupCommand)
}

type omarchySetupRunner func(context.Context, ...string) (string, error)

func ensureOmarchyPlugin(ctx context.Context, run omarchySetupRunner) omarchyPluginOutcome {
	outcome := omarchyPluginOutcome{Detected: true}
	ctx, cancel := context.WithTimeout(ctx, omarchySetupTimeout)
	defer cancel()

	output, err := run(ctx, "plugin", "list", "--json")
	if err != nil {
		outcome.Status = "failed"
		outcome.Detail = "could not inspect installed plugins"
		outcome.Manual = "omarchy plugin list --json"
		return outcome
	}

	var plugins []struct {
		ID string `json:"id"`
	}
	trimmed := strings.TrimSpace(output)
	if !strings.HasPrefix(trimmed, "[") || json.Unmarshal([]byte(trimmed), &plugins) != nil {
		outcome.Status = "failed"
		outcome.Detail = "could not read the installed plugin list"
		outcome.Manual = "omarchy plugin list --json"
		return outcome
	}

	if omarchyPluginListed(trimmed) {
		if _, err := run(ctx, "plugin", "update", omarchyBasecampPluginID, "--yes"); err != nil {
			outcome.Status = "failed"
			outcome.Detail = "could not update the Basecamp plugin"
			outcome.Manual = "omarchy plugin update " + omarchyBasecampPluginID
			return outcome
		}
		outcome.Status = "ready"
		return outcome
	}

	// An Omarchy that takes a placement on add installs and enables the
	// widget in the tray in one call.
	output, err = run(ctx, "plugin", "add", omarchyBasecampPluginSource, "--section", omarchyBasecampPluginSection, "--yes")
	if err == nil {
		outcome.Status = "installed"
		return outcome
	}
	if !strings.Contains(output, "unknown add option") {
		outcome.Status = "failed"
		outcome.Detail = "could not install the Basecamp plugin"
		outcome.Manual = "omarchy plugin add " + omarchyBasecampPluginSource + " --section " + omarchyBasecampPluginSection
		return outcome
	}
	// An older Omarchy refuses the flag before cloning anything.
	return addOmarchyPluginThenEnable(ctx, run, outcome)
}

// addOmarchyPluginThenEnable installs the plugin on an Omarchy whose add takes
// no placement. It adds without --enable, since under --yes add would enable
// the widget in its manifest's default section, then waits for the shell to
// list it and enables it in the tray.
func addOmarchyPluginThenEnable(ctx context.Context, run omarchySetupRunner, outcome omarchyPluginOutcome) omarchyPluginOutcome {
	if _, err := run(ctx, "plugin", "add", omarchyBasecampPluginSource, "--yes"); err != nil {
		outcome.Status = "failed"
		outcome.Detail = "could not install the Basecamp plugin"
		outcome.Manual = "omarchy plugin add " + omarchyBasecampPluginSource + " --enable"
		return outcome
	}

	enableManual := "omarchy plugin enable " + omarchyBasecampPluginID + " --section " + omarchyBasecampPluginSection
	if !waitForOmarchyPlugin(ctx, run) {
		outcome.Status = "failed"
		outcome.Detail = "the Basecamp plugin was added but the shell has not listed it"
		outcome.Manual = enableManual
		return outcome
	}
	if _, err := run(ctx, "plugin", "enable", omarchyBasecampPluginID, "--section", omarchyBasecampPluginSection); err != nil {
		outcome.Status = "failed"
		outcome.Detail = "could not enable the Basecamp plugin"
		outcome.Manual = enableManual
		return outcome
	}
	outcome.Status = "installed"
	return outcome
}

// waitForOmarchyPlugin reports whether the shell lists the Basecamp plugin,
// asking again for a moment after an add while the shell rescans.
func waitForOmarchyPlugin(ctx context.Context, run omarchySetupRunner) bool {
	for attempt := range omarchyDiscoveryAttempts {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(omarchyDiscoveryInterval):
			}
		}
		output, err := run(ctx, "plugin", "list", "--json")
		if err == nil && omarchyPluginListed(output) {
			return true
		}
	}
	return false
}

// omarchyPluginListed reports whether a `plugin list --json` output names the
// Basecamp plugin.
func omarchyPluginListed(output string) bool {
	var plugins []struct {
		ID string `json:"id"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(output)), &plugins) != nil {
		return false
	}
	for _, plugin := range plugins {
		if plugin.ID == omarchyBasecampPluginID {
			return true
		}
	}
	return false
}

func runOmarchySetupCommand(ctx context.Context, args ...string) (string, error) {
	path, err := exec.LookPath("omarchy")
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // executable is resolved from the fixed omarchy command
	output, err := cmd.CombinedOutput()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return string(output), ctxErr
	}
	return string(output), err
}
