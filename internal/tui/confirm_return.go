package tui

import (
	"fmt"
	"math"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// DefaultConfirmReturnDelay is the countdown before a successful confirmation outcome returns to
// the previous screen. Failure outcomes never auto-return.
const DefaultConfirmReturnDelay = 3 * time.Second

// confirmReturnTickMsg drives the success-outcome countdown; stale seq values are dropped.
type confirmReturnTickMsg struct {
	seq uint64
}

// confirmReturnState tracks the outcome view shown after a HITL confirmation.
type confirmReturnState struct {
	seq      uint64
	view     *engine.ViewSpec
	counting bool
	deadline time.Time
	label    string
}

func (s *confirmReturnState) active(current *engine.ViewSpec) bool {
	return s.view != nil && s.view == current
}

func (s *confirmReturnState) clear() {
	s.seq++
	s.view = nil
	s.counting = false
	s.label = ""
}

func isTimedConfirmOutcome(outcome string) bool {
	switch outcome {
	case "applied", "rejected":
		return true
	}
	return false
}

func isStickyConfirmOutcome(outcome string) bool {
	switch outcome {
	case "error", "denied", "invalidated", "conflict":
		return true
	}
	return false
}

func confirmOutcomeLabel(outcome string) string {
	switch outcome {
	case "applied":
		return "Applied ✓"
	case "rejected":
		return "Rejected"
	case "denied":
		return "Denied ✗"
	case "invalidated":
		return "Invalidated ✗"
	case "conflict":
		return "Conflict ✗"
	default:
		return "Failed ✗"
	}
}

const stickyConfirmHint = "Esc/Enter back · ctrl+y copy · i ask Kopilot"

// armConfirmReturn starts the success countdown or the sticky-failure hint for the current outcome
// view. It never arms on a follow-up PendingConfirmation or when there is no screen to return to.
func (m *Model) armConfirmReturn() tea.Cmd {
	m.confirmReturn.clear()
	v := m.canvas.currentView
	if v == nil || v.Kind != engine.ViewDiffConfirmation || v.PendingConfirmation != nil || len(m.canvas.viewHistory) == 0 {
		return nil
	}
	outcome := strings.ToLower(strings.TrimSpace(v.ConfirmOutcome))
	label := confirmOutcomeLabel(outcome)
	switch {
	case isTimedConfirmOutcome(outcome):
		m.confirmReturn.view = v
		m.confirmReturn.label = label
		if m.confirmReturnDelay <= 0 {
			m.statusMsg = label + " · Esc back"
			return nil
		}
		m.confirmReturn.counting = true
		m.confirmReturn.deadline = m.nowFunc().Add(m.confirmReturnDelay)
		m.statusMsg = m.confirmCountdownStatus(m.confirmReturnDelay)
		return m.confirmReturnTick(m.confirmReturnDelay)
	case isStickyConfirmOutcome(outcome):
		m.confirmReturn.view = v
		m.confirmReturn.label = label
		m.statusMsg = label + " · " + stickyConfirmHint
	}
	return nil
}

func (m *Model) confirmCountdownStatus(remaining time.Duration) string {
	secs := int(math.Ceil(remaining.Seconds()))
	if secs < 1 {
		secs = 1
	}
	return fmt.Sprintf("%s · back in %ds · any key to stay · Esc now", m.confirmReturn.label, secs)
}

func (m *Model) confirmReturnTick(remaining time.Duration) tea.Cmd {
	seq := m.confirmReturn.seq
	step := min(remaining, time.Second)
	if step <= 0 {
		step = time.Millisecond
	}
	return tea.Tick(step, func(time.Time) tea.Msg { return confirmReturnTickMsg{seq: seq} })
}

func (m *Model) handleConfirmReturnTick(msg confirmReturnTickMsg) (tea.Model, tea.Cmd) {
	st := &m.confirmReturn
	if msg.seq != st.seq || !st.counting || !st.active(m.canvas.currentView) {
		return m, nil
	}
	remaining := st.deadline.Sub(m.nowFunc())
	if remaining <= 0 {
		return m.returnFromConfirmOutcome()
	}
	m.statusMsg = m.confirmCountdownStatus(remaining)
	return m, m.confirmReturnTick(remaining)
}

// pinConfirmReturn stops the success countdown (user is reading or copying) but keeps Esc/Enter return.
func (m *Model) pinConfirmReturn() {
	if !m.confirmReturn.counting {
		return
	}
	m.confirmReturn.counting = false
	m.confirmReturn.seq++
	m.statusMsg = "Auto-return cancelled · Esc to go back"
}

// handleConfirmReturnKey returns to the previous screen on Esc/Enter over an outcome view and pins
// the countdown on any other key. It reports whether the key was consumed.
func (m *Model) handleConfirmReturnKey(msg tea.KeyPressMsg) (bool, tea.Model, tea.Cmd) {
	if !m.confirmReturn.active(m.canvas.currentView) {
		if m.confirmReturn.view != nil {
			m.confirmReturn.clear()
		}
		return false, m, nil
	}
	k := msg.String()
	if m.overlays.kind == OverlayNone && m.focus == FocusCanvas && (k == "esc" || k == "enter") {
		next, cmd := m.returnFromConfirmOutcome()
		return true, next, cmd
	}
	m.pinConfirmReturn()
	return false, m, nil
}

// returnFromConfirmOutcome pops to the screen before the proposal and refreshes it.
func (m *Model) returnFromConfirmOutcome() (tea.Model, tea.Cmd) {
	m.confirmReturn.clear()
	if len(m.canvas.viewHistory) == 0 {
		return m, nil
	}
	next, escCmd := m.handleCanvasEsc()
	if m.canvas.currentView == nil || strings.TrimSpace(m.canvas.originCmd) == "" || m.canvas.currentView.Kind == engine.ViewDiffConfirmation {
		return next, escCmd
	}
	_, refreshCmd := m.handleRefresh()
	return m, tea.Batch(escCmd, refreshCmd)
}

// canvasErrorOutcome turns a failed confirmation turn into a visible "error" outcome on the canvas.
func (m *Model) canvasErrorOutcome(err error) {
	v := m.canvas.currentView
	if v == nil || v.Kind != engine.ViewDiffConfirmation || err == nil {
		return
	}
	cp := *v
	cp.PendingConfirmation = nil
	cp.ConfirmOutcome = "error"
	cp.Warnings = append([]string{"Error: " + SanitizeInline(err.Error())}, v.Warnings...)
	m.canvas.currentView = &cp
	m.canvas.invalidateAllCaches()
}
