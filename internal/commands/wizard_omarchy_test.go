package commands

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDetectOmarchy(t *testing.T) {
	t.Run("OMARCHY_PATH", func(t *testing.T) {
		t.Setenv("OMARCHY_PATH", t.TempDir())
		assert.True(t, detectOmarchy())
	})

	t.Run("state directory", func(t *testing.T) {
		t.Setenv("OMARCHY_PATH", "")
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		require.NoError(t, os.MkdirAll(filepath.Join(home, ".local", "state", "omarchy"), 0o755))
		assert.True(t, detectOmarchy())
	})

	t.Run("not detected", func(t *testing.T) {
		t.Setenv("OMARCHY_PATH", "")
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		assert.False(t, detectOmarchy())
	})
}

// omarchyAddInTray is the one-call install an Omarchy with add placement takes.
var omarchyAddInTray = "plugin add " + omarchyBasecampPluginSource + " --section tray --yes"

// oldOmarchyAdd answers the one-call install as an Omarchy without add
// placement does: refused at argument parsing, before anything is cloned.
func oldOmarchyAdd(call string) (string, bool, error) {
	if call == omarchyAddInTray {
		return "omarchy-plugin-add: unknown add option: --section\n", true, errors.New("exit status 1")
	}
	return "", false, nil
}

func TestEnsureOmarchyPluginInstallsMissingPluginInTray(t *testing.T) {
	var calls []string
	run := func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		if len(calls) == 1 {
			return `[{"id":"37signals.hey","enabled":true}]`, nil
		}
		return "ok", nil
	}

	outcome := ensureOmarchyPlugin(context.Background(), run)
	assert.Equal(t, "installed", outcome.Status)
	assert.Equal(t, []string{"plugin list --json", omarchyAddInTray}, calls)
}

func TestEnsureOmarchyPluginReportsTrayAddFailure(t *testing.T) {
	outcome := ensureOmarchyPlugin(context.Background(), func(_ context.Context, args ...string) (string, error) {
		if strings.Join(args, " ") == "plugin list --json" {
			return `[]`, nil
		}
		return "omarchy-plugin-add: failed to clone", errors.New("exit status 1")
	})
	assert.True(t, outcome.failed())
	assert.Equal(t, "omarchy plugin add "+omarchyBasecampPluginSource+" --section tray", outcome.Manual)
}

func TestEnsureOmarchyPluginFallsBackOnOlderOmarchy(t *testing.T) {
	var calls []string
	lists := 0
	run := func(_ context.Context, args ...string) (string, error) {
		call := strings.Join(args, " ")
		calls = append(calls, call)
		if output, ok, err := oldOmarchyAdd(call); ok {
			return output, err
		}
		if call == "plugin list --json" {
			lists++
			// The shell lists the plugin only after a rescan following the add.
			if lists < 3 {
				return `[{"id":"37signals.hey","enabled":true}]`, nil
			}
			return `[{"id":"37signals.hey","enabled":true},{"id":"37signals.basecamp","enabled":false}]`, nil
		}
		return "ok", nil
	}

	outcome := ensureOmarchyPlugin(context.Background(), run)
	assert.Equal(t, "installed", outcome.Status)
	assert.Equal(t, []string{
		"plugin list --json",
		omarchyAddInTray,
		"plugin add " + omarchyBasecampPluginSource + " --yes",
		"plugin list --json",
		"plugin list --json",
		"plugin enable " + omarchyBasecampPluginID + " --section tray",
	}, calls)
}

func TestEnsureOmarchyPluginFallbackReportsEnableRemediation(t *testing.T) {
	enableManual := "omarchy plugin enable " + omarchyBasecampPluginID + " --section tray"

	saved := omarchyDiscoveryInterval
	omarchyDiscoveryInterval = time.Millisecond
	t.Cleanup(func() { omarchyDiscoveryInterval = saved })

	t.Run("never listed", func(t *testing.T) {
		outcome := ensureOmarchyPlugin(context.Background(), func(_ context.Context, args ...string) (string, error) {
			if output, ok, err := oldOmarchyAdd(strings.Join(args, " ")); ok {
				return output, err
			}
			switch strings.Join(args, " ") {
			case "plugin list --json":
				return `[]`, nil
			case "plugin add " + omarchyBasecampPluginSource + " --yes":
				return "added", nil
			}
			return "failed", errors.New("exit status 1")
		})
		// An empty list never names the plugin, so this is the discovery miss.
		assert.True(t, outcome.failed())
		assert.Equal(t, enableManual, outcome.Manual)
	})

	t.Run("listed but enable fails", func(t *testing.T) {
		lists := 0
		outcome := ensureOmarchyPlugin(context.Background(), func(_ context.Context, args ...string) (string, error) {
			if output, ok, err := oldOmarchyAdd(strings.Join(args, " ")); ok {
				return output, err
			}
			switch strings.Join(args, " ") {
			case "plugin list --json":
				lists++
				if lists == 1 {
					return `[]`, nil
				}
				return `[{"id":"37signals.basecamp","enabled":false}]`, nil
			case "plugin add " + omarchyBasecampPluginSource + " --yes":
				return "added", nil
			}
			return "failed", errors.New("exit status 1")
		})
		assert.True(t, outcome.failed())
		assert.Equal(t, "could not enable the Basecamp plugin", outcome.Detail)
		assert.Equal(t, enableManual, outcome.Manual)
	})
}

func TestEnsureOmarchyPluginRefreshesInstalledPlugin(t *testing.T) {
	var calls []string
	run := func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		if len(calls) == 1 {
			return `[{"id":"37signals.basecamp","enabled":false}]`, nil
		}
		return "updated", nil
	}

	outcome := ensureOmarchyPlugin(context.Background(), run)
	assert.Equal(t, "ready", outcome.Status)
	assert.Equal(t, []string{
		"plugin list --json",
		"plugin update " + omarchyBasecampPluginID + " --yes",
	}, calls)
}

func TestEnsureOmarchyPluginReportsRemediation(t *testing.T) {
	t.Run("unexpected list", func(t *testing.T) {
		outcome := ensureOmarchyPlugin(context.Background(), func(_ context.Context, _ ...string) (string, error) {
			return `{"plugins":[]}`, nil
		})
		assert.True(t, outcome.failed())
		assert.Equal(t, "omarchy plugin list --json", outcome.Manual)
	})

	t.Run("update failure", func(t *testing.T) {
		calls := 0
		outcome := ensureOmarchyPlugin(context.Background(), func(_ context.Context, _ ...string) (string, error) {
			calls++
			if calls == 1 {
				return `[{"id":"37signals.basecamp","enabled":true}]`, nil
			}
			return "failed", errors.New("exit status 1")
		})
		assert.True(t, outcome.failed())
		assert.Equal(t, "omarchy plugin update "+omarchyBasecampPluginID, outcome.Manual)
	})
}
