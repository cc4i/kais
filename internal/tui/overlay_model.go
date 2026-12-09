package tui

import (
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

type overlayPreparedKey struct {
	kind          OverlayKind
	payload       string
	redactionMode engine.RedactionMode
	policyMode    engine.PolicyMode
	clusterCtx    string
	version       string
	theme         Theme
	width         int
	height        int
}

// OverlayModel owns modal overlay state (Help, Payload Inspector, Columns Editor) and
// caches formatted overlay body lines in Update() so scroll ticks slice in O(viewport height).
type OverlayModel struct {
	kind          OverlayKind
	priorFocus    FocusMode
	scroll        int
	columnsDraft  []engine.ColumnOption
	columnsCursor int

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

func (o *OverlayModel) open(kind OverlayKind, currentFocus FocusMode) {
	if o.kind == OverlayNone {
		o.priorFocus = currentFocus
	}
	o.kind = kind
	o.scroll = 0
}

func (o *OverlayModel) close() FocusMode {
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
			kind:          OverlayPayload,
			payload:       ws.LastPayload,
			redactionMode: redMode,
			policyMode:    ws.PolicyMode,
			clusterCtx:    ws.ClusterContext,
			theme:         theme,
			width:         width,
			height:        height,
		}
	case OverlayHelp:
		return overlayPreparedKey{
			kind:    OverlayHelp,
			version: version,
			theme:   theme,
			width:   width,
			height:  height,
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

	switch o.kind {
	case OverlayPayload:
		bodyText, redactedCount := FormatPayloadBody(ws.LastPayload)
		meta := fmt.Sprintf("Redaction: %s | Policy: %s | Context: %s | Redacted markers: %d",
			nonEmpty(SanitizeInline(string(redMode)), string(engine.RedactionSafeProjection)),
			nonEmpty(SanitizeInline(string(ws.PolicyMode)), string(engine.PolicyObserve)),
			nonEmpty(SanitizeInline(ws.ClusterContext), "none"),
			redactedCount,
		)
		var bodyLines []string
		if bodyText == "" {
			bodyLines = []string{
				"No outbound LLM payload recorded for this cluster context yet.",
				"Tier-0 commands (:po, d, y, l, I) run 100% locally with zero LLM egress.",
				"Submit a natural-language Kopilot query to inspect live SafeProjection JSON.",
			}
		} else {
			bodyLines = strings.Split(strings.TrimRight(bodyText, "\n"), "\n")
		}
		o.preparedTitle = "SafeProjection Outbound Payload Inspector (Ctrl-V)"
		o.preparedSubtitle = meta
		o.preparedFooter = "j/k PgUp/PgDn g/G scroll | Esc / Ctrl-V / q close"
		o.preparedBodyLines = bodyLines
	case OverlayHelp:
		innerW := width
		if width >= 12 && height >= 5 {
			innerW = width - 2
		}
		o.preparedTitle = "Keyboard Shortcuts (?)"
		o.preparedSubtitle = "Mode-aware zero-collision k9s + Kopilot keybindings"
		o.preparedFooter = "j/k PgUp/PgDn g/G scroll | ? / Esc / q close"
		o.preparedBodyLines = buildHelpOverlayLines(km, version, theme, innerW, height)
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
	prior := m.overlays.close()
	m.setFocus(prior)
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
