package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// SelectionController owns pane-scoped mouse drag/multi-click selection state
// and dual-transport clipboard copy lifecycle.
type SelectionController struct {
	state             selectionState
	lastClickAt       time.Time
	lastClickX        int
	lastClickY        int
	lastClickPane     SelectionPane
	clickStreak       int
	copyReqID         uint64
	copyCancel        context.CancelFunc
	copyPendingStatus string
}

func (s *SelectionController) clearSelection() {
	s.state.clear()
}

func (s *SelectionController) resetClickStreak() {
	s.lastClickAt = time.Time{}
	s.lastClickX = 0
	s.lastClickY = 0
	s.lastClickPane = SelectionPaneNone
	s.clickStreak = 0
}

func (s *SelectionController) cancelCopy() {
	if s.copyCancel != nil {
		s.copyCancel()
		s.copyCancel = nil
	}
	s.copyReqID++
	s.copyPendingStatus = ""
}

func (s *SelectionController) nextClickStreak(now time.Time, pane SelectionPane, x, y int) int {
	sameSpot := s.lastClickPane == pane &&
		!s.lastClickAt.IsZero() &&
		now.Sub(s.lastClickAt) >= 0 &&
		now.Sub(s.lastClickAt) <= MultiClickThreshold &&
		absInt(x-s.lastClickX) <= 1 &&
		y == s.lastClickY

	streak := 1
	if sameSpot {
		streak = (s.clickStreak % 3) + 1
	}
	s.lastClickAt = now
	s.lastClickX = x
	s.lastClickY = y
	s.lastClickPane = pane
	s.clickStreak = streak
	return streak
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

type kopilotPinState struct {
	active bool
	innerW int
	transH int
	oldOff int
}

func (m *Model) beginKopilotPin() kopilotPinState {
	if !m.sel.state.active() || m.sel.state.pane != SelectionPaneKopilot {
		return kopilotPinState{}
	}
	lm := m.currentLayout(m.effectiveHeaderWorkspace())
	if lm.KopilotInnerW <= 0 || lm.KopilotChatH <= 0 {
		return kopilotPinState{}
	}
	oldTotal := len(m.kopilot.ensurePrepared(m.aiStreaming, m.activeKopilotLabel(), lm.KopilotInnerW, m.theme, m.mdCache))
	maxOldBack := max(oldTotal-lm.KopilotChatH, 0)
	oldBack := min(max(m.kopilot.scrollBack, 0), maxOldBack)
	oldOff := max(oldTotal-lm.KopilotChatH-oldBack, 0)
	return kopilotPinState{
		active: true,
		innerW: lm.KopilotInnerW,
		transH: lm.KopilotChatH,
		oldOff: oldOff,
	}
}

func (m *Model) endKopilotPin(pin kopilotPinState) {
	if !pin.active || !m.sel.state.active() || m.sel.state.pane != SelectionPaneKopilot {
		return
	}
	newTotal := len(m.kopilot.ensurePrepared(m.aiStreaming, m.activeKopilotLabel(), pin.innerW, m.theme, m.mdCache))
	maxNewBack := max(newTotal-pin.transH, 0)
	m.kopilot.scrollBack = min(max(newTotal-pin.transH-pin.oldOff, 0), maxNewBack)
}

func (m *Model) paneSelectableGeometry(lm LayoutMetrics) (leftGeom, rightGeom PaneGeometry, hasLeft, hasRight bool) {
	if lm.Width <= 0 || lm.Height <= 0 || lm.BodyHeight <= 0 {
		return PaneGeometry{}, PaneGeometry{}, false, false
	}

	buildLeft := func(paneW int, excludeRightDividerCol bool) (PaneGeometry, bool) {
		if paneW <= 0 {
			return PaneGeometry{}, false
		}
		if paneW >= 12 && lm.BodyHeight >= 5 {
			r := PaneRect{X: 1, Y: lm.BodyTopY + 1, W: paneW - 2, H: lm.BodyHeight - 2}
			g := PaneGeometry{Hit: r, ContentX: r.X, ContentY: r.Y, ContentW: r.W, ContentH: r.H}
			return g, !r.empty()
		}
		w := paneW
		if excludeRightDividerCol {
			w = max(paneW-1, 0)
		}
		r := PaneRect{X: 0, Y: lm.BodyTopY, W: w, H: lm.BodyHeight}
		g := PaneGeometry{Hit: r, ContentX: 0, ContentY: lm.BodyTopY, ContentW: w, ContentH: lm.BodyHeight}
		return g, !r.empty()
	}

	buildKopilot := func(originX, paneW int, excludeLeftDividerCol bool) (PaneGeometry, bool) {
		if paneW <= 0 {
			return PaneGeometry{}, false
		}
		if paneW >= 12 && lm.BodyHeight >= 5 {
			innerW := paneW - 2
			innerH := lm.BodyHeight - 2
			sessHeaderH, transH, _, _, _ := kopilotLayoutMetrics(innerW, innerH)
			transY := lm.BodyTopY + 1 + sessHeaderH
			visH := min(transH, max((lm.BodyEndY-1)-transY, 0))
			r := PaneRect{X: originX + 1, Y: transY, W: innerW, H: visH}
			g := PaneGeometry{Hit: r, ContentX: r.X, ContentY: r.Y, ContentW: r.W, ContentH: r.H}
			return g, !r.empty()
		}
		innerW := paneW
		innerH := lm.BodyHeight
		sessHeaderH, transH, _, _, _ := kopilotLayoutMetrics(innerW, innerH)
		transY := lm.BodyTopY + 1 + sessHeaderH
		visH := min(transH, max(lm.BodyEndY-transY, 0))
		hitX := originX
		hitW := paneW
		if excludeLeftDividerCol {
			hitX = originX + 1
			hitW = max(paneW-1, 0)
		}
		r := PaneRect{X: hitX, Y: transY, W: hitW, H: visH}
		g := PaneGeometry{Hit: r, ContentX: originX, ContentY: transY, ContentW: paneW, ContentH: visH}
		return g, !r.empty() && g.ContentW > 0 && g.ContentH > 0
	}

	if !m.drawerOpen {
		leftGeom, hasLeft = buildLeft(lm.Width, false)
		return leftGeom, PaneGeometry{}, hasLeft, false
	}

	if !lm.SplitActive {
		if m.focus == FocusChat {
			rightGeom, hasRight = buildKopilot(0, lm.Width, false)
			return PaneGeometry{}, rightGeom, false, hasRight
		}
		leftGeom, hasLeft = buildLeft(lm.Width, false)
		return leftGeom, PaneGeometry{}, hasLeft, false
	}

	leftGeom, hasLeft = buildLeft(lm.CanvasOuterW, true)
	rightGeom, hasRight = buildKopilot(lm.DividerX+1, lm.KopilotOuterW, true)
	return leftGeom, rightGeom, hasLeft, hasRight
}

func (m *Model) captureCanvasSnapshot(ws engine.WorkspaceState, lm LayoutMetrics) []SelectableLine {
	if lm.CanvasInnerW <= 0 || lm.CanvasInnerH <= 0 {
		return nil
	}
	lines, _ := m.canvas.renderSelectableReadOnly(ws.PolicyMode, lm.CanvasFramed, m.wrapLines, m.theme, lm.CanvasInnerW, lm.CanvasInnerH)
	return lines
}

func (m *Model) captureKopilotSnapshot(lm LayoutMetrics, geom PaneGeometry) []SelectableLine {
	if lm.KopilotInnerW <= 0 || lm.KopilotChatH <= 0 || geom.ContentH <= 0 {
		return nil
	}
	visible, _ := m.kopilot.visibleTranscriptReadOnly(m.aiStreaming, m.activeKopilotLabel(), lm.KopilotInnerW, lm.KopilotChatH, m.theme, m.mdCache)
	if len(visible) > geom.ContentH {
		visible = visible[:geom.ContentH]
	}
	return visible
}

func (m *Model) handleCopyAction() (tea.Model, tea.Cmd) {
	if m.overlays.kind == OverlaySecretDecode {
		m.statusMsg = "Clipboard copy disabled for local Secret view"
		return m, nil
	}
	if m.sel.state.hasSelection() {
		r0, c0, r1, c1 := m.sel.state.normalized()
		text := extractSelection(m.sel.state.snapshot, r0, c0, r1, c1)
		return m.triggerCopy(text, "Nothing to copy")
	}
	if m.focus == FocusChat {
		return m.copyKopilotLast()
	}
	text, emptyMsg := extractCanvasDefaultCopy(m.canvas.currentView, m.canvas.cursor, m.canvas.activeFilter)
	return m.triggerCopy(text, nonEmpty(emptyMsg, "Nothing to copy"))
}

func (m *Model) handleCopyCommand(args []string) (tea.Model, tea.Cmd) {
	if len(args) == 0 {
		if m.focus == FocusChat {
			return m.copyKopilotLast()
		}
		text, emptyMsg := extractCanvasDefaultCopy(m.canvas.currentView, m.canvas.cursor, m.canvas.activeFilter)
		return m.triggerCopy(text, nonEmpty(emptyMsg, "Nothing to copy"))
	}
	if len(args) > 1 || strings.HasPrefix(args[0], "-") {
		m.statusMsg = "Usage: :copy [code|last|all|view]"
		return m, nil
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "code":
		return m.copyKopilotCode()
	case "last":
		return m.copyKopilotLast()
	case "all":
		return m.copyKopilotAll()
	case "view":
		text, emptyMsg := extractCanvasViewCopy(m.canvas.currentView, m.canvas.activeFilter)
		return m.triggerCopy(text, nonEmpty(emptyMsg, "No active view to copy"))
	default:
		m.statusMsg = "Usage: :copy [code|last|all|view]"
		return m, nil
	}
}

func (m *Model) copyKopilotLast() (tea.Model, tea.Cmd) {
	if m.aiStreaming && strings.TrimSpace(SanitizeMultiline(m.kopilot.streamingText)) != "" {
		return m.triggerCopy(m.kopilot.streamingText, "No Kopilot reply to copy")
	}
	for i := len(m.kopilot.entries) - 1; i >= 0; i-- {
		e := m.kopilot.entries[i]
		if e.role != "assistant" {
			continue
		}
		if strings.TrimSpace(SanitizeMultiline(e.content)) == "" {
			continue
		}
		return m.triggerCopy(e.content, "No Kopilot reply to copy")
	}
	m.statusMsg = "No Kopilot reply to copy"
	return m, nil
}

func (m *Model) copyKopilotCode() (tea.Model, tea.Cmd) {
	if m.aiStreaming && strings.TrimSpace(m.kopilot.streamingText) != "" {
		if code, ok := ExtractLastFencedCodeBlock(m.kopilot.streamingText, false); ok && SanitizeMultiline(code) != "" {
			return m.triggerCopy(code, "No fenced code block found in Kopilot transcript")
		}
	}
	for i := len(m.kopilot.entries) - 1; i >= 0; i-- {
		e := m.kopilot.entries[i]
		if e.role != "assistant" || strings.TrimSpace(e.content) == "" {
			continue
		}
		if code, ok := ExtractLastFencedCodeBlock(e.content, true); ok && SanitizeMultiline(code) != "" {
			return m.triggerCopy(code, "No fenced code block found in Kopilot transcript")
		}
	}
	m.statusMsg = "No fenced code block found in Kopilot transcript"
	return m, nil
}

func (m *Model) copyKopilotAll() (tea.Model, tea.Cmd) {
	var sections []string
	for _, e := range m.kopilot.entries {
		if e.role == "divider" {
			continue
		}
		header := "Kopilot:"
		switch e.role {
		case "user":
			header = "You:"
		case "system":
			header = "System:"
		case "summary":
			header = "Summary:"
		}
		body := strings.TrimRight(SanitizeMultiline(e.content), "\n")
		if strings.TrimSpace(body) == "" {
			continue
		}
		sections = append(sections, header+"\n"+body)
	}
	if m.aiStreaming {
		if body := strings.TrimRight(SanitizeMultiline(m.kopilot.streamingText), "\n"); strings.TrimSpace(body) != "" {
			sections = append(sections, "Kopilot:\n"+body)
		}
	}
	if len(sections) == 0 {
		m.statusMsg = "Kopilot transcript is empty"
		return m, nil
	}
	return m.triggerCopy(strings.Join(sections, "\n\n"), "Kopilot transcript is empty")
}

func (m *Model) triggerCopy(raw, emptyMsg string) (tea.Model, tea.Cmd) {
	text, truncated256 := sanitizeAndCapClipboard(raw, MaxClipboardBytes)
	if text == "" {
		m.statusMsg = nonEmpty(emptyMsg, "Nothing to copy")
		return m, nil
	}

	m.sel.cancelCopy()
	reqID := m.sel.copyReqID
	writer := m.clipboard
	if writer == nil {
		writer = NewSystemClipboard()
	}

	if writer.IsRemote() {
		oscText := TruncateUTF8Bytes(text, MaxOSC52Bytes, "")
		truncated := truncated256 || len(oscText) < len(text)
		n := utf8.RuneCountInString(oscText)
		if truncated {
			m.statusMsg = fmt.Sprintf("Copied %d chars (OSC 52, truncated)", n)
		} else {
			m.statusMsg = fmt.Sprintf("Copied %d chars (OSC 52)", n)
		}
		return m, writer.EmitOSC52(oscText)
	}

	n := utf8.RuneCountInString(text)
	status := fmt.Sprintf("Copied %d chars", n)
	if truncated256 {
		status = fmt.Sprintf("Copied %d chars (truncated)", n)
	}
	m.statusMsg = status
	m.sel.copyPendingStatus = status

	reqCtx, cancel := context.WithTimeout(m.baseCtx, DefaultClipboardTimeout)
	m.sel.copyCancel = cancel

	if len(text) <= MaxOSC52Bytes {
		localCmd := runLocalClipboardCmd(reqCtx, cancel, reqID, writer, text, truncated256, false)
		oscCmd := writer.EmitOSC52(text)
		if oscCmd == nil {
			return m, localCmd
		}
		return m, tea.Batch(oscCmd, localCmd)
	}

	// Local payload > 72 KiB: execute local OS clipboard first so a 72 KiB OSC 52
	// sequence does not race and overwrite the full local clipboard (Scenario 3.1).
	return m, runLocalClipboardCmd(reqCtx, cancel, reqID, writer, text, truncated256, true)
}

func (m *Model) handleClipboardDone(msg clipboardDoneMsg) (tea.Model, tea.Cmd) {
	if msg.reqID != m.sel.copyReqID {
		return m, nil
	}
	m.sel.copyCancel = nil
	pendingStatus := m.sel.copyPendingStatus
	m.sel.copyPendingStatus = ""

	if msg.err == nil {
		return m, nil
	}

	canUpdateStatus := pendingStatus != "" && m.statusMsg == pendingStatus

	if msg.fallbackOSC52 {
		writer := m.clipboard
		if writer == nil {
			writer = NewSystemClipboard()
		}
		oscText := TruncateUTF8Bytes(msg.text, MaxOSC52Bytes, "")
		if canUpdateStatus {
			m.statusMsg = fmt.Sprintf("Copied %d chars (OSC 52 fallback, truncated)", utf8.RuneCountInString(oscText))
		}
		return m, writer.EmitOSC52(oscText)
	}

	if canUpdateStatus {
		n := utf8.RuneCountInString(msg.text)
		truncNote := ""
		if msg.truncated {
			truncNote = ", truncated"
		}
		if errors.Is(msg.err, ErrClipboardUnavailable) {
			m.statusMsg = fmt.Sprintf("Copied %d chars (OSC 52%s)", n, truncNote)
		} else {
			m.statusMsg = fmt.Sprintf("Copied %d chars (OSC 52%s; local clipboard failed)", n, truncNote)
		}
	}
	return m, nil
}

func (m *Model) handleMouseClick(msg tea.MouseClickMsg) (tea.Model, tea.Cmd) {
	if !m.mouseEnabled || m.overlays.kind != OverlayNone || msg.Button != tea.MouseLeft {
		return m, nil
	}
	ws := m.effectiveHeaderWorkspace()
	lm := m.currentLayout(ws)
	if lm.SplitActive && msg.Y >= lm.BodyTopY && msg.Y < lm.BodyEndY && msg.X >= lm.DividerX-1 && msg.X <= lm.DividerX+1 {
		m.sel.clearSelection()
		m.sel.resetClickStreak()
		m.draggingDivider = true
		return m, nil
	}

	hl := lm.HeaderInfo
	var targetCmd string
	switch {
	case hl.HasContext && hl.Context.contains(msg.X, msg.Y):
		targetCmd = ":ctx"
	case hl.HasPolicy && hl.Policy.contains(msg.X, msg.Y):
		targetCmd = ":policy"
	case (hl.HasKopilot && hl.Kopilot.contains(msg.X, msg.Y)) || (hl.HasRouter && hl.Router.contains(msg.X, msg.Y)):
		targetCmd = ":models"
	case hl.HasPortForwards && hl.PortForwards.contains(msg.X, msg.Y):
		targetCmd = ":pf"
	}
	if targetCmd != "" {
		m.sel.clearSelection()
		m.sel.resetClickStreak()
		if m.dismissCommandOrFilter() {
			m.setFocus(FocusCanvas)
		}
		if m.aiStreaming {
			m.statusMsg = "AI stream active — press Ctrl-C to cancel first"
			return m, nil
		}
		return m.dispatchTier0(
			engine.Action{Kind: engine.ActionCLI, Input: targetCmd},
			targetCmd,
			nil,
			true,
		)
	}

	if msg.Y < lm.BodyTopY || msg.Y >= lm.BodyEndY || msg.X < 0 || msg.X >= lm.Width {
		m.sel.clearSelection()
		m.sel.resetClickStreak()
		return m, nil
	}

	// Clicking body while FocusCommand or FocusFilter is active dismisses input, clears selection,
	// resets streak, sets focus, and suppresses drag/multi-click across all 3 layout modes.
	if m.focus == FocusCommand || m.focus == FocusFilter {
		m.sel.clearSelection()
		m.sel.resetClickStreak()
		m.dismissCommandOrFilter()
		if lm.SplitActive && msg.X > lm.DividerX+1 && msg.X < lm.Width {
			m.setFocus(FocusChat)
		} else {
			m.setFocus(FocusCanvas)
		}
		return m, nil
	}

	leftGeom, rightGeom, hasLeft, hasRight := m.paneSelectableGeometry(lm)
	var (
		pane     SelectionPane
		geom     PaneGeometry
		snapshot []SelectableLine
	)
	switch {
	case hasLeft && leftGeom.contains(msg.X, msg.Y):
		if m.focus != FocusCanvas {
			m.setFocus(FocusCanvas)
		}
		pane = SelectionPaneCanvas
		geom = leftGeom
		snapshot = m.captureCanvasSnapshot(ws, lm)
	case hasRight && rightGeom.contains(msg.X, msg.Y):
		if m.focus != FocusChat {
			m.setFocus(FocusChat)
		}
		pane = SelectionPaneKopilot
		geom = rightGeom
		snapshot = m.captureKopilotSnapshot(lm, rightGeom)
	default:
		// Body click outside selectable viewport (pane border, Session: header, Ask Kopilot composer, Dispatch bar).
		m.sel.clearSelection()
		m.sel.resetClickStreak()
		if lm.SplitActive {
			switch {
			case msg.X >= 0 && msg.X < lm.DividerX-1:
				m.setFocus(FocusCanvas)
			case msg.X > lm.DividerX+1 && msg.X < lm.Width:
				m.setFocus(FocusChat)
			}
		}
		return m, nil
	}

	streak := m.sel.nextClickStreak(m.now(), pane, msg.X, msg.Y)
	row, col := geom.screenToContent(msg.X, msg.Y)
	switch streak {
	case 2:
		r0, c0, r1, c1, ok := doubleClickTokenRange(snapshot, row, col)
		if !ok {
			m.sel.clearSelection()
			return m, nil
		}
		m.sel.state = selectionState{
			pane:      pane,
			geom:      geom,
			anchorRow: r0,
			anchorCol: c0,
			headRow:   r1,
			headCol:   c1,
			hasRange:  true,
			dragging:  false,
			dragMoved: false,
			snapshot:  snapshot,
		}
		text := extractSelection(snapshot, r0, c0, r1, c1)
		return m.triggerCopy(text, "Nothing to copy")

	case 3:
		r0, c0, r1, c1, ok := tripleClickLineRange(snapshot, row)
		if !ok {
			m.sel.clearSelection()
			return m, nil
		}
		m.sel.state = selectionState{
			pane:      pane,
			geom:      geom,
			anchorRow: r0,
			anchorCol: c0,
			headRow:   r1,
			headCol:   c1,
			hasRange:  true,
			dragging:  false,
			dragMoved: false,
			snapshot:  snapshot,
		}
		text := extractSelection(snapshot, r0, c0, r1, c1)
		return m.triggerCopy(text, "Nothing to copy")

	default:
		m.sel.state = selectionState{
			pane:      pane,
			geom:      geom,
			anchorRow: row,
			anchorCol: col,
			headRow:   row,
			headCol:   col,
			hasRange:  false,
			dragging:  true,
			dragMoved: false,
			snapshot:  snapshot,
		}
		return m, nil
	}
}

func (m *Model) dismissCommandOrFilter() bool {
	switch m.focus {
	case FocusCommand:
		m.palette.cmdInput.Reset()
		m.palette.cmdHistory.ResetBrowse()
		m.palette.resetNav()
		return true
	case FocusFilter:
		m.palette.filterInput.Blur()
		return true
	default:
		return false
	}
}

func (m *Model) handleMouseWheel(msg tea.MouseWheelMsg) (tea.Model, tea.Cmd) {
	if !m.mouseEnabled {
		return m, nil
	}
	var up bool
	switch msg.Button {
	case tea.MouseWheelUp:
		up = true
	case tea.MouseWheelDown:
		up = false
	default:
		return m, nil
	}
	if m.overlays.kind != OverlayNone {
		delta := mouseWheelStep
		if up {
			delta = -mouseWheelStep
		}
		m.scrollOverlayDelta(delta)
		return m, nil
	}
	ws := m.effectiveHeaderWorkspace()
	lm := m.currentLayout(ws)
	if msg.Y < lm.BodyTopY || msg.Y >= lm.BodyEndY || msg.X < 0 || msg.X >= lm.Width {
		return m, nil
	}
	inKopilot := m.drawerOpen && ((lm.SplitActive && msg.X > lm.DividerX) || (!lm.SplitActive && m.focus == FocusChat))
	if inKopilot {
		if m.sel.state.pane == SelectionPaneKopilot {
			m.sel.clearSelection()
		}
		m.sel.resetClickStreak()
		if up {
			m.adjustChatScrollBack(mouseWheelStep)
		} else {
			m.adjustChatScrollBack(-mouseWheelStep)
		}
		return m, nil
	}
	if lm.SplitActive && msg.X == lm.DividerX {
		return m, nil
	}
	if m.sel.state.pane == SelectionPaneCanvas {
		m.sel.clearSelection()
	}
	m.sel.resetClickStreak()
	delta := mouseWheelStep
	if up {
		delta = -mouseWheelStep
	}
	return m.pageCanvas(delta)
}

func (m *Model) handleMouseMotion(msg tea.MouseMotionMsg) (tea.Model, tea.Cmd) {
	if !m.mouseEnabled {
		m.draggingDivider = false
		if m.sel.state.dragging {
			m.sel.clearSelection()
		}
		return m, nil
	}
	if m.draggingDivider {
		if m.overlays.kind != OverlayNone || !m.drawerOpen || m.width < splitMinWidth || msg.Button != tea.MouseLeft {
			m.draggingDivider = false
			return m, nil
		}
		avail := max(m.width, 1)
		pct := (msg.X*100 + avail/2) / avail
		minBoundPct, maxBoundPct := splitPctBoundsForWidth(m.width)
		m.splitPct = min(max(pct, minBoundPct), maxBoundPct)
		m.syncChatInputDimensions()
		m.clampAllScrollOffsets()
		m.statusMsg = fmt.Sprintf("Split: %d%% / %d%%", m.splitPct, 100-m.splitPct)
		return m, nil
	}
	if !m.sel.state.dragging {
		return m, nil
	}
	if m.overlays.kind != OverlayNone || msg.Button != tea.MouseLeft {
		m.sel.clearSelection()
		return m, nil
	}
	row, col := m.sel.state.geom.screenToContent(msg.X, msg.Y)
	if !m.sel.state.dragMoved && row == m.sel.state.anchorRow && col == m.sel.state.anchorCol {
		return m, nil
	}
	if !m.sel.state.dragMoved {
		m.sel.resetClickStreak()
	}
	m.sel.state.headRow = row
	m.sel.state.headCol = col
	m.sel.state.dragMoved = true
	m.sel.state.hasRange = true
	return m, nil
}

func (m *Model) handleMouseRelease(_ tea.MouseReleaseMsg) (tea.Model, tea.Cmd) {
	m.draggingDivider = false
	if !m.sel.state.dragging {
		return m, nil
	}
	if !m.mouseEnabled || m.overlays.kind != OverlayNone {
		m.sel.clearSelection()
		return m, nil
	}
	m.sel.state.dragging = false
	if !m.sel.state.dragMoved || !m.sel.state.hasRange {
		m.sel.clearSelection()
		return m, nil
	}
	r0, c0, r1, c1 := m.sel.state.normalized()
	text := extractSelection(m.sel.state.snapshot, r0, c0, r1, c1)
	if SanitizeMultiline(text) == "" {
		m.sel.clearSelection()
		m.statusMsg = "Nothing to copy"
		return m, nil
	}
	return m.triggerCopy(text, "Nothing to copy")
}
