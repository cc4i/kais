package tui

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

type overlayPreparedKey struct {
	kind              OverlayKind
	payload           string
	redactionMode     engine.RedactionMode
	policyMode        engine.PolicyMode
	clusterCtx        string
	version           string
	theme             Theme
	width             int
	height            int
	searchQuery       string
	searchMatchIdx    int
	searchInputActive bool
	searchInputView   string
}

// OverlayModel owns modal overlay state (Help, Payload Inspector, Columns Editor, Local Secret Decode),
// in-overlay "/" search state, and Update-managed prepared body caches so scroll ticks slice in O(viewport height).
type OverlayModel struct {
	kind          OverlayKind
	priorFocus    FocusMode
	scroll        int
	columnsDraft  []engine.ColumnOption
	columnsCursor int
	secret        SecretOverlayState
	connect       ConnectOverlayState

	// In-overlay "/" search state (OverlayHelp / OverlayPayload — Carry-Over CO-6).
	searchInput       textinput.Model
	searchInputActive bool
	searchInputView   string
	searchQuery       string
	searchMatchIdx    int
	searchMatches     []int
	searchError       string

	// Update-managed prepared overlay cache (Help & Payload; read-only inside View()).
	preparedValid       bool
	preparedKey         overlayPreparedKey
	preparedTitle       string
	preparedSubtitle    string
	preparedFooter      string
	preparedBodyLines   []string
	preparedMaxScroll   int
	preparedRenderCount uint64
}

func (o *OverlayModel) clearSearch() {
	o.searchInputActive = false
	o.searchInputView = ""
	o.searchQuery = ""
	o.searchMatchIdx = 0
	o.searchMatches = nil
	o.searchError = ""
	o.searchInput.SetValue("")
	o.searchInput.Blur()
	o.preparedValid = false
}

func (o *OverlayModel) syncSearchInputSnapshot() {
	if o.searchInputActive {
		o.searchInputView = SanitizeInline(o.searchInput.View())
	} else {
		o.searchInputView = ""
	}
}

func (o *OverlayModel) open(kind OverlayKind, currentFocus FocusMode) {
	if o.kind == OverlayNone {
		o.priorFocus = currentFocus
	}
	if o.kind == OverlaySecretDecode && kind != OverlaySecretDecode {
		o.secret.Close()
	}
	if o.kind == OverlayConnect && kind != OverlayConnect {
		o.connect.Close()
	}
	o.clearSearch()
	o.kind = kind
	o.scroll = 0
}

func (o *OverlayModel) close() FocusMode {
	o.secret.Close()
	o.connect.Close()
	o.clearSearch()
	o.kind = OverlayNone
	o.scroll = 0
	return o.priorFocus
}

func overlayBodyHeight(width, height int) int {
	innerW := width
	innerH := height
	if width >= 12 && height >= 5 {
		innerW = width - 2
		innerH = height - 2
	}
	if innerH <= 2 {
		return 0
	}
	headerCount := 2
	dividerCount := 0
	footerCount := 1
	if innerH == 3 {
		headerCount = 1
	}
	if innerH >= 6 && innerW >= 8 {
		dividerCount = 1
	}
	return max(innerH-headerCount-dividerCount-footerCount, 1)
}

func (o *OverlayModel) makePreparedKey(ws engine.WorkspaceState, redMode engine.RedactionMode, version string, theme Theme, width, height int) overlayPreparedKey {
	switch o.kind {
	case OverlayPayload:
		return overlayPreparedKey{
			kind:              OverlayPayload,
			payload:           ws.LastPayload,
			redactionMode:     redMode,
			policyMode:        ws.PolicyMode,
			clusterCtx:        ws.ClusterContext,
			theme:             theme,
			width:             width,
			height:            height,
			searchQuery:       o.searchQuery,
			searchMatchIdx:    o.searchMatchIdx,
			searchInputActive: o.searchInputActive,
			searchInputView:   o.searchInputView,
		}
	case OverlayHelp:
		return overlayPreparedKey{
			kind:              OverlayHelp,
			version:           version,
			theme:             theme,
			width:             width,
			height:            height,
			searchQuery:       o.searchQuery,
			searchMatchIdx:    o.searchMatchIdx,
			searchInputActive: o.searchInputActive,
			searchInputView:   o.searchInputView,
		}
	default:
		return overlayPreparedKey{kind: o.kind, width: width, height: height}
	}
}

func (o *OverlayModel) ensurePrepared(km KeyMap, ws engine.WorkspaceState, redMode engine.RedactionMode, version string, theme Theme, width, height int) {
	if width <= 0 || height <= 0 || (o.kind != OverlayPayload && o.kind != OverlayHelp) {
		o.preparedValid = false
		return
	}
	key := o.makePreparedKey(ws, redMode, version, theme, width, height)
	if o.preparedValid && o.preparedKey == key {
		return
	}
	o.preparedRenderCount++
	o.preparedKey = key

	innerW := width
	if width >= 12 && height >= 5 {
		innerW = width - 2
	}

	var rawBodyLines []string
	switch o.kind {
	case OverlayPayload:
		bodyText, redactedCount := FormatPayloadBody(ws.LastPayload)
		meta := fmt.Sprintf("Redaction: %s | Policy: %s | Context: %s | Redacted markers: %d",
			nonEmpty(SanitizeInline(string(redMode)), string(engine.RedactionSafeProjection)),
			nonEmpty(SanitizeInline(string(ws.PolicyMode)), string(engine.PolicyObserve)),
			nonEmpty(SanitizeInline(ws.ClusterContext), "none"),
			redactedCount,
		)
		if bodyText == "" {
			rawBodyLines = []string{
				"No outbound LLM payload recorded for this cluster context yet.",
				"Tier-0 commands (:po, d, y, l, I) run 100% locally with zero LLM egress.",
				"Submit a natural-language Kopilot query to inspect live SafeProjection JSON.",
			}
		} else {
			rawBodyLines = strings.Split(strings.TrimRight(bodyText, "\n"), "\n")
		}
		o.preparedTitle = "SafeProjection Outbound Payload Inspector (Ctrl-V)"
		o.preparedSubtitle = meta
		o.preparedFooter = "j/k PgUp/PgDn g/G scroll | / search | Esc / Ctrl-V / q close"
	case OverlayHelp:
		o.preparedTitle = "Keyboard Shortcuts (?)"
		o.preparedSubtitle = helpOverlaySubtitle(version)
		o.preparedFooter = "j/k PgUp/PgDn g/G scroll | / search | ? / Esc / q close"
		rawBodyLines = buildHelpOverlayLines(km, theme, innerW)
	}

	q := strings.TrimSpace(o.searchQuery)
	if q != "" {
		hlLines, idx := ApplySearchToLines(rawBodyLines, q, o.searchMatchIdx, theme)
		o.preparedBodyLines = hlLines
		o.searchMatches = idx.Matches
		o.searchError = idx.Query.ErrorMessage()
		if o.searchInputActive {
			o.preparedFooter = o.searchInputView + "  " + idx.Indicator() + " (Enter apply | Esc cancel)"
		} else {
			bar := FormatSearchStatusBar(q, idx, theme, innerW)
			o.preparedFooter = bar + " | n/N jump | Esc clear"
		}
	} else {
		o.preparedBodyLines = rawBodyLines
		o.searchMatches = nil
		o.searchError = ""
		if o.searchInputActive {
			o.preparedFooter = o.searchInputView + "  (Enter apply | Esc cancel)"
		}
	}

	bodyH := overlayBodyHeight(width, height)
	if bodyH <= 0 {
		o.preparedMaxScroll = 0
	} else {
		o.preparedMaxScroll = max(len(o.preparedBodyLines)-bodyH, 0)
	}
	o.preparedValid = true
}

func (o *OverlayModel) maxScrollOffset(km KeyMap, ws engine.WorkspaceState, redMode engine.RedactionMode, version, viewsDir string, currentView *engine.ViewSpec, theme Theme, width, height int) int {
	if width <= 0 || height <= 0 || o.kind == OverlayNone {
		return 0
	}
	switch o.kind {
	case OverlayPayload, OverlayHelp:
		o.ensurePrepared(km, ws, redMode, version, theme, width, height)
		if !o.preparedValid {
			return 0
		}
		return o.preparedMaxScroll
	case OverlayColumns:
		title := ""
		if currentView != nil {
			title = currentView.Title
		}
		return RenderColumnsOverlay(title, viewsDir, o.columnsDraft, o.columnsCursor, 0, theme, width, height).MaxScroll
	case OverlaySecretDecode:
		return RenderSecretDecodeOverlay(o.secret.decode, o.secret.revealed, 0, theme, width, height).MaxScroll
	case OverlayConnect:
		return o.connect.renderReadOnly(theme, width, height, 0).MaxScroll
	default:
		return 0
	}
}

// renderReadOnly renders the active overlay without mutating OverlayModel (safe inside View()).
func (o *OverlayModel) renderReadOnly(km KeyMap, ws engine.WorkspaceState, redMode engine.RedactionMode, version, viewsDir string, currentView *engine.ViewSpec, theme Theme, width, height int) RenderResult {
	if width <= 0 || height <= 0 {
		return RenderResult{}
	}
	switch o.kind {
	case OverlayPayload:
		key := o.makePreparedKey(ws, redMode, version, theme, width, height)
		if o.preparedValid && o.preparedKey == key {
			return renderOverlayBox(o.preparedTitle, o.preparedSubtitle, o.preparedBodyLines, o.preparedFooter, o.scroll, theme, width, height)
		}
		return RenderPayloadOverlay(PayloadOverlayData{
			Payload:       ws.LastPayload,
			RedactionMode: redMode,
			PolicyMode:    ws.PolicyMode,
			ClusterCtx:    ws.ClusterContext,
			ScrollOffset:  o.scroll,
		}, theme, width, height)
	case OverlayHelp:
		key := o.makePreparedKey(ws, redMode, version, theme, width, height)
		if o.preparedValid && o.preparedKey == key {
			return renderOverlayBox(o.preparedTitle, o.preparedSubtitle, o.preparedBodyLines, o.preparedFooter, o.scroll, theme, width, height)
		}
		return RenderHelpOverlayWithVersion(km, o.scroll, version, theme, width, height)
	case OverlayColumns:
		title := ""
		if currentView != nil {
			title = currentView.Title
		}
		return RenderColumnsOverlay(title, viewsDir, o.columnsDraft, o.columnsCursor, o.scroll, theme, width, height)
	case OverlaySecretDecode:
		return RenderSecretDecodeOverlay(o.secret.decode, o.secret.revealed, o.scroll, theme, width, height)
	case OverlayConnect:
		return o.connect.renderReadOnly(theme, width, height, o.scroll)
	default:
		return RenderResult{}
	}
}

func (m *Model) openOverlay(kind OverlayKind) {
	m.draggingDivider = false
	m.sel.clearSelection()
	m.sel.resetClickStreak()
	m.overlays.open(kind, m.focus)
}

func (m *Model) closeOverlay() {
	if m.overlays.kind == OverlaySecretDecode {
		m.secretIdleSeq++
	}
	if m.overlays.kind == OverlayConnect {
		m.cancelConnect()
	}
	prior := m.overlays.close()
	m.setFocus(prior)
}

func (m *Model) wipeAndCloseSecretOverlay(status string) {
	if m.secretCancel != nil {
		m.secretCancel()
		m.secretCancel = nil
	}
	m.secretReqID++
	m.secretIdleSeq++
	wasOpen := m.overlays.kind == OverlaySecretDecode
	m.overlays.secret.Close()
	if wasOpen {
		prior := m.overlays.close()
		m.setFocus(prior)
		if status != "" {
			m.statusMsg = status
		}
	}
}

func (m *Model) handleOverlayKey(action KeyAction, msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.overlays.kind == OverlayColumns {
		return m.handleColumnsOverlayAction(action)
	}
	if m.overlays.kind == OverlaySecretDecode {
		return m.handleSecretOverlayAction(action)
	}
	if m.overlays.kind == OverlayConnect {
		return m.handleConnectOverlayAction(action, msg)
	}
	if m.overlays.searchInputActive {
		switch action {
		case ActionCancelInput:
			m.overlays.clearSearch()
			m.statusMsg = "Overlay search cancelled"
			return m, nil
		case ActionSubmit:
			m.overlays.searchInputActive = false
			m.overlays.searchInput.Blur()
			m.overlays.searchQuery = m.overlays.searchInput.Value()
			m.overlays.searchMatchIdx = 0
			m.overlays.preparedValid = false
			m.scrollOverlayToSearchMatch()
			return m, nil
		case ActionDelegateInput:
			var cmd tea.Cmd
			m.overlays.searchInput, cmd = m.overlays.searchInput.Update(msg)
			m.overlays.searchQuery = m.overlays.searchInput.Value()
			m.overlays.searchMatchIdx = 0
			m.overlays.preparedValid = false
			m.scrollOverlayToSearchMatch()
			return m, cmd
		default:
			return m, nil
		}
	}
	switch action {
	case ActionOpenFilter:
		m.overlays.searchInputActive = true
		m.overlays.searchInput.SetValue(m.overlays.searchQuery)
		m.overlays.searchInput.CursorEnd()
		m.overlays.searchInput.Focus()
		m.overlays.preparedValid = false
		return m, nil
	case ActionOverlayClearSearch:
		m.overlays.clearSearch()
		m.statusMsg = "Overlay search cleared"
		return m, nil
	case ActionSearchNext:
		m.jumpOverlaySearchMatch(1)
		return m, nil
	case ActionSearchPrev:
		m.jumpOverlaySearchMatch(-1)
		return m, nil
	case ActionIgnore:
		return m, nil
	default:
		m.scrollOverlay(action)
		return m, nil
	}
}

func (m *Model) handleSecretOverlayAction(action KeyAction) (tea.Model, tea.Cmd) {
	switch action {
	case ActionSecretToggleReveal:
		rev := m.overlays.secret.ToggleReveal(m.now())
		m.secretIdleSeq++
		if rev {
			m.statusMsg = "Local secret values REVEALED (auto-wipes on Esc/q/blur/idle)"
		} else {
			m.statusMsg = "Local secret values MASKED"
		}
		return m, scheduleSecretIdleTickCmd(m.baseCtx, m.secretIdleSeq, m.effectiveSecretIdleTTL())
	case ActionScrollDown, ActionScrollUp, ActionPageDown, ActionPageUp, ActionScrollTop, ActionScrollBottom:
		m.scrollOverlay(action)
		m.overlays.secret.SetScrollOffset(m.overlays.scroll, m.now())
		m.secretIdleSeq++
		return m, scheduleSecretIdleTickCmd(m.baseCtx, m.secretIdleSeq, m.effectiveSecretIdleTTL())
	default:
		return m, nil
	}
}

func (m *Model) jumpOverlaySearchMatch(delta int) {
	if strings.TrimSpace(m.overlays.searchQuery) == "" {
		return
	}
	ws := m.effectiveHeaderWorkspace()
	lm := m.currentLayout(ws)
	m.overlays.ensurePrepared(m.keyMap, ws, m.redactionMode, m.version, m.theme, lm.OverlayW, lm.OverlayH)
	n := len(m.overlays.searchMatches)
	if n == 0 {
		if m.overlays.searchError != "" {
			m.statusMsg = SanitizeInline(m.overlays.searchError)
		} else {
			m.statusMsg = "No matches in overlay"
		}
		return
	}
	next := (m.overlays.searchMatchIdx + delta) % n
	if next < 0 {
		next += n
	}
	m.overlays.searchMatchIdx = next
	m.overlays.preparedValid = false
	m.scrollOverlayToSearchMatch()
	m.statusMsg = fmt.Sprintf("Overlay match %d/%d", next+1, n)
}

func (m *Model) scrollOverlayToSearchMatch() {
	ws := m.effectiveHeaderWorkspace()
	lm := m.currentLayout(ws)
	m.overlays.ensurePrepared(m.keyMap, ws, m.redactionMode, m.version, m.theme, lm.OverlayW, lm.OverlayH)
	if len(m.overlays.searchMatches) == 0 {
		return
	}
	idx := clampIndex(m.overlays.searchMatchIdx, len(m.overlays.searchMatches))
	lineIdx := m.overlays.searchMatches[idx]
	bodyH := overlayBodyHeight(lm.OverlayW, lm.OverlayH)
	if bodyH <= 0 {
		return
	}
	target := max(lineIdx-bodyH/3, 0)
	m.overlays.scroll = min(target, m.overlays.preparedMaxScroll)
}

func (m *Model) scrollOverlay(action KeyAction) {
	switch action {
	case ActionScrollDown:
		m.scrollOverlayDelta(1)
	case ActionScrollUp:
		m.scrollOverlayDelta(-1)
	case ActionPageDown:
		m.scrollOverlayDelta(max(m.height/2, 5))
	case ActionPageUp:
		m.scrollOverlayDelta(-max(m.height/2, 5))
	case ActionScrollTop:
		m.overlays.scroll = 0
	case ActionScrollBottom:
		m.overlays.scroll = m.overlayMaxScrollOffset()
	}
}

func (m *Model) scrollOverlayDelta(delta int) {
	m.overlays.scroll = min(max(m.overlays.scroll+delta, 0), m.overlayMaxScrollOffset())
}

func (m *Model) overlayMaxScrollOffset() int {
	if m.overlays.kind == OverlayNone {
		return 0
	}
	ws := m.effectiveHeaderWorkspace()
	lm := m.currentLayout(ws)
	return m.overlays.maxScrollOffset(m.keyMap, ws, m.redactionMode, m.version, m.viewsDir, m.canvas.currentView, m.theme, lm.OverlayW, lm.OverlayH)
}

func (m *Model) handleOpenColumnsOverlay() (tea.Model, tea.Cmd) {
	if m.canvas.currentView == nil || m.canvas.currentView.Kind != engine.ViewDynamicTable ||
		m.canvas.currentView.TableMeta == nil || !m.canvas.currentView.TableMeta.Customizable ||
		len(m.canvas.currentView.TableMeta.Available) == 0 {
		return m, nil
	}
	m.overlays.columnsDraft = slices.Clone(m.canvas.currentView.TableMeta.Available)
	m.overlays.columnsCursor = 0
	m.openOverlay(OverlayColumns)
	return m, nil
}

func (m *Model) handleColumnsOverlayAction(action KeyAction) (tea.Model, tea.Cmd) {
	switch action {
	case ActionScrollDown:
		if len(m.overlays.columnsDraft) > 0 {
			m.overlays.columnsCursor = clampIndex(m.overlays.columnsCursor+1, len(m.overlays.columnsDraft))
			m.syncColumnsOverlayScroll()
		}
		return m, nil
	case ActionScrollUp:
		if len(m.overlays.columnsDraft) > 0 {
			m.overlays.columnsCursor = clampIndex(m.overlays.columnsCursor-1, len(m.overlays.columnsDraft))
			m.syncColumnsOverlayScroll()
		}
		return m, nil
	case ActionPageDown:
		if len(m.overlays.columnsDraft) > 0 {
			m.overlays.columnsCursor = clampIndex(m.overlays.columnsCursor+max(m.height/3, 4), len(m.overlays.columnsDraft))
			m.syncColumnsOverlayScroll()
		}
		return m, nil
	case ActionPageUp:
		if len(m.overlays.columnsDraft) > 0 {
			m.overlays.columnsCursor = clampIndex(m.overlays.columnsCursor-max(m.height/3, 4), len(m.overlays.columnsDraft))
			m.syncColumnsOverlayScroll()
		}
		return m, nil
	case ActionScrollTop:
		m.overlays.columnsCursor = 0
		m.overlays.scroll = 0
		return m, nil
	case ActionScrollBottom:
		if len(m.overlays.columnsDraft) > 0 {
			m.overlays.columnsCursor = len(m.overlays.columnsDraft) - 1
			m.overlays.scroll = m.overlayMaxScrollOffset()
		}
		return m, nil
	case ActionColumnsToggle:
		m.overlays.columnsDraft = toggleColumnDraft(m.overlays.columnsDraft, m.overlays.columnsCursor)
		return m, nil
	case ActionColumnsMoveUp:
		m.overlays.columnsDraft, m.overlays.columnsCursor = moveColumnDraft(m.overlays.columnsDraft, m.overlays.columnsCursor, -1)
		m.syncColumnsOverlayScroll()
		return m, nil
	case ActionColumnsMoveDown:
		m.overlays.columnsDraft, m.overlays.columnsCursor = moveColumnDraft(m.overlays.columnsDraft, m.overlays.columnsCursor, 1)
		m.syncColumnsOverlayScroll()
		return m, nil
	case ActionColumnsApply:
		specs := visibleColumnSpecs(m.overlays.columnsDraft)
		if len(specs) == 0 {
			m.statusMsg = "Select at least one column"
			return m, nil
		}
		m.closeOverlay()
		return m.dispatchColonCommand(":cols set "+strings.Join(specs, ","), engine.ActionShortcut)
	case ActionColumnsSave:
		specs := visibleColumnSpecs(m.overlays.columnsDraft)
		if len(specs) == 0 {
			m.statusMsg = "Select at least one column"
			return m, nil
		}
		m.closeOverlay()
		return m.dispatchColonCommand(":cols save --columns "+strings.Join(specs, ","), engine.ActionShortcut)
	case ActionColumnsReset:
		m.closeOverlay()
		return m.dispatchColonCommand(":cols reset", engine.ActionShortcut)
	default:
		return m, nil
	}
}

func (m *Model) syncColumnsOverlayScroll() {
	maxScroll := m.overlayMaxScrollOffset()
	if maxScroll <= 0 || len(m.overlays.columnsDraft) == 0 {
		m.overlays.scroll = 0
		return
	}
	visibleRows := max(len(m.overlays.columnsDraft)-maxScroll, 1)
	if m.overlays.columnsCursor < m.overlays.scroll {
		m.overlays.scroll = m.overlays.columnsCursor
	} else if m.overlays.columnsCursor >= m.overlays.scroll+visibleRows {
		m.overlays.scroll = m.overlays.columnsCursor - visibleRows + 1
	}
	m.overlays.scroll = min(max(m.overlays.scroll, 0), maxScroll)
}
