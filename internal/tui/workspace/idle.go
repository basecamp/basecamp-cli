package workspace

import (
	"time"

	tea "charm.land/bubbletea/v2"
)

// idleAfter is how long the TUI goes without a key, mouse or paste event
// before its pools poll at data.IdlePollInterval.
const idleAfter = 5 * time.Minute

// idleCheckMsg fires when idleAfter may have passed since the last input.
type idleCheckMsg struct{}

func isUserInput(msg tea.Msg) bool {
	switch msg.(type) {
	case tea.KeyPressMsg, tea.MouseMsg, tea.PasteMsg:
		return true
	default:
		return false
	}
}

// recordInput notes user input. Waking from idle restores normal poll
// intervals and refreshes what's on screen.
func (w *Workspace) recordInput() tea.Cmd {
	w.lastInput = time.Now()
	wasIdle := w.idle
	w.setIdle(false)
	cmds := []tea.Cmd{w.scheduleIdleCheck(idleAfter)}
	if wasIdle {
		cmds = append(cmds, w.forwardOnScreen(TerminalFocusMsg{})...)
		cmds = append(cmds, w.forwardOnScreen(RefreshMsg{})...)
		cmds = append(cmds, w.restartDigestPoll())
	}
	return tea.Batch(cmds...)
}

// checkIdle goes idle once idleAfter has passed since the last input,
// or checks again when it will have.
func (w *Workspace) checkIdle() tea.Cmd {
	w.idleCheckPending = false
	if remaining := idleAfter - time.Since(w.lastInput); remaining > 0 {
		return w.scheduleIdleCheck(remaining)
	}
	w.setIdle(true)
	return nil
}

func (w *Workspace) setIdle(idle bool) {
	if idle != w.idle {
		w.idle = idle
		if hub := w.session.Hub(); hub != nil {
			hub.SetIdle(idle)
		}
	}
}

// scheduleIdleCheck arms one idle check at a time; checkIdle re-arms it
// for whatever is left after the latest input.
func (w *Workspace) scheduleIdleCheck(after time.Duration) tea.Cmd {
	if w.idleCheckPending {
		return nil
	}
	w.idleCheckPending = true
	return tea.Tick(after, func(time.Time) tea.Msg { return idleCheckMsg{} })
}
