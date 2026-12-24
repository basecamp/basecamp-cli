//go:build unix

package runner

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/basecamp/basecamp-cli/internal/connector/driver"
)

// A leftover that cannot be confirmed ended stops the start, whichever
// session it was: a worker that was only set aside could be told more, or
// take a later request on its thread, beside the process nobody ended.
func TestALeftoverThatCannotBeConfirmedEndedStopsTheStart(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep command to stand in for a process")
	}
	for name, crashed := range map[string]func(dir string, p *driver.Process) *state{
		"a worker that had already been stopped": func(dir string, p *driver.Process) *state {
			return &state{
				Version: stateVersion, WorkerSeq: 1, Requests: map[int64]request{},
				Orchestrator: sessionState{Spec: Spec{Adapter: "claude"}, Dir: filepath.Join(dir, "orchestrator")},
				Workers: []*workerState{{
					ID: "w1", State: workerStopped, Prompts: []prompt{{Text: "the handoff", Fresh: "the handoff"}},
					Session: sessionState{Spec: Spec{Adapter: "codex"}, ID: "44444444-4444-4444-8444-444444444444", Dir: dir, Process: p},
				}},
			}
		},
		"the orchestrator": func(dir string, p *driver.Process) *state {
			return &state{
				Version: stateVersion, Requests: map[int64]request{},
				Orchestrator: sessionState{Spec: Spec{Adapter: "claude"}, ID: "old", Dir: filepath.Join(dir, "orchestrator"), Process: p},
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel() // each waits out the grace a group is given to go
			var stranger *driver.Worker
			h := unstartedHarness(t, func(o *Options) {
				started, err := driver.StartWorker(context.Background(), driver.SessionConfig{Scope: driver.Scope{WorkDir: o.Dir}},
					driver.Command{Path: sleep, Args: []string{"600"}})
				require.NoError(t, err)
				stranger = started
				// The recorded pid, since given to another process: one that
				// started at another time. Whose group it is cannot be
				// established, so it is neither signaled nor called gone.
				process := stranger.Process()
				process.StartedAt = process.StartedAt.Add(-time.Hour)
				require.NoError(t, crashed(o.Dir, &process).save(filepath.Join(o.Dir, StateFile)))
			})
			t.Cleanup(func() { stranger.Terminate(time.Second) })

			r, err := New(h.opts)
			require.NoError(t, err)
			err = r.Run(t.Context())
			require.ErrorIs(t, err, driver.ErrGroupOutlivedLeader)
			assert.Contains(t, err.Error(), "could not be confirmed ended")
			assert.Empty(t, h.invocations(), "no agent is started beside it")
			select {
			case <-stranger.Done():
				t.Fatal("a process that is not provably the recorded one was ended")
			default:
			}
			kept, err := loadState(filepath.Join(h.opts.Dir, StateFile))
			require.NoError(t, err)
			if len(kept.Workers) > 0 {
				assert.NotNil(t, kept.Workers[0].Session.Process, "its record is kept for the next start")
			} else {
				assert.NotNil(t, kept.Orchestrator.Process, "its record is kept for the next start")
			}
		})
	}
}
