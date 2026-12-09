package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// ViewHistoryEntry preserves complete in-memory navigation state for instant Esc unwinding.
type ViewHistoryEntry struct {
	View              *engine.ViewSpec
	Cursor            int
	ScrollOffset      int
	OriginCmd         string
	OriginTarget      *engine.ResourceRef
	ActiveResource    *engine.ResourceRef
	GraphExpanded     bool
	GraphShowAllEdges bool
}

type tableFilterCacheKey struct {
	view     *engine.ViewSpec
	rowCount int
	filter   string
}

type canvasPreparedKey struct {
	view              *engine.ViewSpec
	cursor            int // only included for ViewTopologyGraph (cursor moves selection box & incident edges)
	filter            string
	policyMode        engine.PolicyMode
	framed            bool
	noWrap            bool
	graphExpanded     bool
	graphShowAllEdges bool
	theme             Theme
	width             int
	height            int
}

// CanvasModel owns the active ViewSpec, Esc navigation history, table filter cache,
// Update-managed prepared scrollable canvas cache, and topology unfold/edge toggles.
type CanvasModel struct {
	currentView       *engine.ViewSpec
	viewHistory       []ViewHistoryEntry
	cursor            int
	scrollOffset      int
	activeFilter      string
	originCmd         string
	originTarget      *engine.ResourceRef
	graphExpanded     bool
	graphShowAllEdges bool

	// Update-managed caches (read-only inside View()).
	filterValid        bool
	filterKey          tableFilterCacheKey
	filteredRows       []engine.TableRow
	filterComputeCount uint64

	preparedValid       bool
	preparedKey         canvasPreparedKey
	prepared            preparedScrollCanvas
	preparedRenderCount uint64
}

func (c *CanvasModel) isTableListMode() bool {
	if c.currentView == nil || c.currentView.Kind != engine.ViewDynamicTable {
		return false
	}
	return ClassifyDynamicTable(c.currentView) != TableSubModeDetailYAML
}

func (c *CanvasModel) isGraphNodeSelectMode() bool {
	return c.currentView != nil &&
		c.currentView.Kind == engine.ViewTopologyGraph &&
		c.currentView.Graph != nil &&
		len(c.currentView.Graph.Nodes) > 0
}

func (c *CanvasModel) isLiveDashView() bool {
	if c.currentView == nil {
		return false
	}
	if c.currentView.SubMode != engine.ViewSubModeUnspecified {
		return c.currentView.SubMode.IsLiveDash()
	}
	return c.currentView.Cockpit != nil && isLiveDashCmd(c.originCmd)
}

func (c *CanvasModel) pathBreadcrumb(initialView string) string {
	stackNames := make([]string, 0, len(c.viewHistory)+1)
	for _, h := range c.viewHistory {
		if h.View != nil {
			stackNames = append(stackNames, formatViewBreadcrumb(h.View))
		}
	}
	if c.currentView != nil {
		stackNames = append(stackNames, formatViewBreadcrumb(c.currentView))
	} else {
		stackNames = append(stackNames, nonEmpty(SanitizeInline(initialView), ":po"))
	}
	if len(stackNames) > 4 {
		stackNames = append([]string{"…"}, stackNames[len(stackNames)-3:]...)
	}
	return strings.Join(stackNames, " › ")
}

func (c *CanvasModel) ensureFilteredRows() []engine.TableRow {
	if c.currentView == nil || c.currentView.Kind != engine.ViewDynamicTable {
		c.filterValid = false
		c.filteredRows = nil
		return nil
	}
	key := tableFilterCacheKey{
		view:     c.currentView,
		rowCount: len(c.currentView.Rows),
		filter:   c.activeFilter,
	}
	if c.filterValid && c.filterKey == key {
		return c.filteredRows
	}
	c.filterComputeCount++
	c.filterKey = key
	c.filteredRows = FilterTableRows(c.currentView.Rows, c.activeFilter)
	c.filterValid = true
	return c.filteredRows
}

// filteredRowsReadOnly returns cached filtered rows without mutating CanvasModel (safe inside View()).
func (c *CanvasModel) filteredRowsReadOnly() []engine.TableRow {
	if c.currentView == nil || c.currentView.Kind != engine.ViewDynamicTable {
		return nil
	}
	key := tableFilterCacheKey{
		view:     c.currentView,
		rowCount: len(c.currentView.Rows),
		filter:   c.activeFilter,
	}
	if c.filterValid && c.filterKey == key {
		return c.filteredRows
	}
	return FilterTableRows(c.currentView.Rows, c.activeFilter)
}

func (c *CanvasModel) stateFor(policyMode engine.PolicyMode, framed, wrapLines bool) CanvasState {
	return CanvasState{
		Cursor:            c.cursor,
		ScrollOffset:      c.scrollOffset,
		Filter:            c.activeFilter,
		PolicyMode:        policyMode,
		Framed:            framed,
		NoWrap:            !wrapLines,
		GraphExpanded:     c.graphExpanded,
		GraphShowAllEdges: c.graphShowAllEdges,
	}
}

func (c *CanvasModel) makePreparedKey(policyMode engine.PolicyMode, framed, wrapLines bool, theme Theme, width, height int) canvasPreparedKey {
	cur := 0
	if c.currentView != nil && c.currentView.Kind == engine.ViewTopologyGraph {
		cur = c.cursor
	}
	return canvasPreparedKey{
		view:              c.currentView,
		cursor:            cur,
		filter:            c.activeFilter,
		policyMode:        policyMode,
		framed:            framed,
		noWrap:            !wrapLines,
		graphExpanded:     c.graphExpanded,
		graphShowAllEdges: c.graphShowAllEdges,
		theme:             theme,
		width:             width,
		height:            height,
	}
}

func (c *CanvasModel) ensurePrepared(policyMode engine.PolicyMode, framed, wrapLines bool, theme Theme, width, height int) {
	if c.currentView == nil || width <= 0 || height <= 0 {
		c.preparedValid = false
		return
	}
	if c.isTableListMode() {
		c.ensureFilteredRows()
		c.preparedValid = false
		return
	}
	key := c.makePreparedKey(policyMode, framed, wrapLines, theme, width, height)
	if c.preparedValid && c.preparedKey == key {
		return
	}
	prep, ok := prepareScrollableCanvasView(c.currentView, c.stateFor(policyMode, framed, wrapLines), theme, width, height)
	if !ok {
		c.preparedValid = false
		return
	}
	c.preparedRenderCount++
	c.preparedKey = key
	c.prepared = prep
	c.preparedValid = true
}

func (c *CanvasModel) maxScrollOffset(policyMode engine.PolicyMode, framed, wrapLines bool, theme Theme, width, height int) int {
	if c.currentView == nil || c.isTableListMode() || width <= 0 || height <= 0 {
		return 0
	}
	c.ensurePrepared(policyMode, framed, wrapLines, theme, width, height)
	if !c.preparedValid {
		return 0
	}
	return c.prepared.maxScroll
}

// autoFollowSelectedGraphRow adjusts scrollOffset minimally when the selected graph node card
// lies outside the visible viewport, keeping j/k stepping ergonomic on tall unfolded topologies.
func (c *CanvasModel) autoFollowSelectedGraphRow(policyMode engine.PolicyMode, framed, wrapLines bool, theme Theme, width, height int) {
	if !c.isGraphNodeSelectMode() || width <= 0 || height <= 0 {
		return
	}
	c.ensurePrepared(policyMode, framed, wrapLines, theme, width, height)
	if !c.preparedValid || !c.prepared.hasSel || c.prepared.bodyH <= 0 {
		return
	}
	if c.prepared.selTop < c.scrollOffset {
		c.scrollOffset = c.prepared.selTop
	} else if c.prepared.selBot >= c.scrollOffset+c.prepared.bodyH {
		c.scrollOffset = c.prepared.selBot - c.prepared.bodyH + 1
	}
	c.scrollOffset = min(max(c.scrollOffset, 0), c.prepared.maxScroll)
}

// renderSelectableReadOnly slices the prepared canvas cache (or filtered table rows) without mutating
// CanvasModel, guaranteeing strictly pure zero-mutation Model.View().
func (c *CanvasModel) renderSelectableReadOnly(policyMode engine.PolicyMode, framed, wrapLines bool, theme Theme, width, height int) ([]SelectableLine, RenderResult) {
	if width <= 0 || height <= 0 {
		return nil, RenderResult{}
	}
	state := c.stateFor(policyMode, framed, wrapLines)
	if c.currentView == nil {
		return renderCanvasSelectableLines(nil, state, theme, width, height)
	}
	if c.isTableListMode() {
		return renderDynamicTableWithFiltered(c.currentView, c.filteredRowsReadOnly(), state, theme, width, height)
	}
	key := c.makePreparedKey(policyMode, framed, wrapLines, theme, width, height)
	if c.preparedValid && c.preparedKey == key {
		return slicePreparedCanvas(c.prepared, c.scrollOffset, theme, width, height)
	}
	return renderCanvasSelectableLines(c.currentView, state, theme, width, height)
}

func (c *CanvasModel) invalidatePrepared() {
	c.preparedValid = false
}

func (c *CanvasModel) invalidateAllCaches() {
	c.filterValid = false
	c.filteredRows = nil
	c.preparedValid = false
}

func isLiveDashCmd(cmd string) bool {
	norm := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(cmd), ":"))
	return norm == "dash" || strings.HasPrefix(norm, "dash ") || norm == "dashboard" || strings.HasPrefix(norm, "dashboard ")
}

func (m *Model) handleToggleLive() (tea.Model, tea.Cmd) {
	if !m.canvas.isLiveDashView() {
		m.statusMsg = "Live pause ('p') applies to :dash cockpit views"
		return m, nil
	}
	m.livePaused = !m.livePaused
	m.liveTickSeq++
	if m.livePaused {
		m.statusMsg = "Live cockpit refresh PAUSED ('p' to resume)"
		return m, nil
	}
	m.statusMsg = "Live cockpit refresh LIVE"
	return m, scheduleLiveTickCmd(m.liveTickSeq, m.autoRefreshInterval)
}

func (m *Model) handleLiveTick(msg liveTickMsg) (tea.Model, tea.Cmd) {
	if msg.seq != m.liveTickSeq || m.livePaused || !m.canvas.isLiveDashView() || m.autoRefreshInterval <= 0 {
		return m, nil
	}
	if m.aiStreaming || m.tier0Loading || m.focus == FocusCommand || m.focus == FocusFilter || m.overlays.kind != OverlayNone ||
		(m.sel.state.active() && m.sel.state.pane == SelectionPaneCanvas) {
		m.liveTickSeq++
		return m, scheduleLiveTickCmd(m.liveTickSeq, m.autoRefreshInterval)
	}
	return m.handleRefreshWithLive(true)
}

func (m *Model) clearStaleCanvas() {
	m.clearEnrichState()
	m.liveTickSeq++
	m.canvas.currentView = nil
	m.canvas.cursor = 0
	m.canvas.scrollOffset = 0
	m.canvas.originCmd = ""
	m.canvas.originTarget = nil
	m.canvas.graphExpanded = false
	m.canvas.graphShowAllEdges = false
	m.canvas.invalidateAllCaches()
	if m.disp != nil {
		m.disp.SetActiveResource(nil)
	}
}

func (m *Model) applyView(view *engine.ViewSpec, pushHistory bool, originCmd string, originTarget *engine.ResourceRef) {
	if pushHistory && m.canvas.currentView != nil {
		snap := ViewHistoryEntry{
			View:              m.canvas.currentView,
			Cursor:            m.canvas.cursor,
			ScrollOffset:      m.canvas.scrollOffset,
			OriginCmd:         m.canvas.originCmd,
			OriginTarget:      cloneResourceRef(m.canvas.originTarget),
			ActiveResource:    m.snapshotActiveResource(),
			GraphExpanded:     m.canvas.graphExpanded,
			GraphShowAllEdges: m.canvas.graphShowAllEdges,
		}
		m.canvas.viewHistory = append(m.canvas.viewHistory, snap)
		if len(m.canvas.viewHistory) > maxViewHistory {
			m.canvas.viewHistory = append([]ViewHistoryEntry(nil), m.canvas.viewHistory[len(m.canvas.viewHistory)-maxViewHistory:]...)
		}
	}

	view = prependAllNamespacesRow(view)

	nonInPlace := pushHistory || (m.canvas.currentView == nil) || (view.Kind != m.canvas.currentView.Kind) || (originCmd != m.canvas.originCmd)
	var prevRowID string
	var prevNodeID string
	if !nonInPlace && m.canvas.currentView != nil {
		if m.canvas.currentView.Kind == engine.ViewDynamicTable {
			prevFiltered := m.canvas.ensureFilteredRows()
			if idx := clampIndex(m.canvas.cursor, len(prevFiltered)); len(prevFiltered) > 0 && idx < len(prevFiltered) {
				prevRowID = prevFiltered[idx].ID
			}
		} else if m.canvas.currentView.Kind == engine.ViewTopologyGraph && m.canvas.currentView.Graph != nil && len(m.canvas.currentView.Graph.Nodes) > 0 {
			idx := clampIndex(m.canvas.cursor, len(m.canvas.currentView.Graph.Nodes))
			prevNodeID = m.canvas.currentView.Graph.Nodes[idx].ID
		}
	}

	if nonInPlace {
		m.sel.clearSelection()
		m.clearFilterState()
		m.clearEnrichState()
		m.liveTickSeq++
		isLive := false
		if view != nil {
			if view.SubMode != engine.ViewSubModeUnspecified {
				isLive = view.SubMode.IsLiveDash()
			} else {
				isLive = view.Cockpit != nil && isLiveDashCmd(originCmd)
			}
		}
		if isLive {
			m.livePaused = false
		}
		m.canvas.cursor = 0
		m.canvas.scrollOffset = 0
		m.canvas.graphExpanded = false
		m.canvas.graphShowAllEdges = false
	} else {
		if m.sel.state.pane == SelectionPaneCanvas {
			m.sel.clearSelection()
		}
		m.canvas.cursor = m.clampCursorForView(view, m.canvas.cursor)
		if prevRowID != "" && view != nil && view.Kind == engine.ViewDynamicTable {
			nextFiltered := FilterTableRows(view.Rows, m.canvas.activeFilter)
			for i, r := range nextFiltered {
				if r.ID == prevRowID {
					m.canvas.cursor = i
					break
				}
			}
		}
		if prevNodeID != "" && view != nil && view.Kind == engine.ViewTopologyGraph && view.Graph != nil {
			for i, n := range view.Graph.Nodes {
				if n.ID == prevNodeID {
					m.canvas.cursor = i
					break
				}
			}
		}
	}

	m.canvas.currentView = view
	m.canvas.originCmd = originCmd
	m.canvas.originTarget = cloneResourceRef(originTarget)
	m.canvas.invalidateAllCaches()
	m.syncActiveResourceForView(view)
	m.palette.recordViewNamespaces(m.disp, view)
	m.clampAllScrollOffsets()
}

func isNamespacesTableView(view *engine.ViewSpec) bool {
	if view == nil || view.Kind != engine.ViewDynamicTable || len(view.Columns) == 0 {
		return false
	}
	if ClassifyDynamicTable(view) != TableSubModeResourceList {
		return false
	}
	if view.TableMeta != nil && view.TableMeta.GVR.Valid() {
		return view.TableMeta.GVR == engine.GVRNamespaces
	}
	if view.SubMode != engine.ViewSubModeUnspecified {
		return false
	}
	title := strings.TrimSpace(SanitizeInline(view.Title))
	return strings.EqualFold(title, "Namespaces") || strings.EqualFold(title, "NS")
}

func isAllNamespacesRef(row engine.TableRow) bool {
	if strings.EqualFold(strings.TrimSpace(row.ID), "all") {
		return true
	}
	return row.Ref != nil && row.Ref.Resource == "namespaces" && strings.EqualFold(strings.TrimSpace(row.Ref.Name), "all")
}

func prependAllNamespacesRow(view *engine.ViewSpec) *engine.ViewSpec {
	if !isNamespacesTableView(view) {
		return view
	}
	for _, r := range view.Rows {
		if isAllNamespacesRef(r) {
			return view
		}
	}
	cells := make([]string, len(view.Columns))
	for i, col := range view.Columns {
		switch strings.ToUpper(strings.TrimSpace(col.Name)) {
		case "NAME":
			cells[i] = "all"
		case "STATUS":
			cells[i] = "All Namespaces"
		default:
			cells[i] = "-"
		}
	}
	allRow := engine.TableRow{
		ID:    "all",
		Cells: cells,
		Ref:   &engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: "all"},
	}
	cp := *view
	cp.Rows = make([]engine.TableRow, 0, len(view.Rows)+1)
	cp.Rows = append(cp.Rows, allRow)
	cp.Rows = append(cp.Rows, view.Rows...)
	return &cp
}

func (m *Model) clampCursorForView(view *engine.ViewSpec, cur int) int {
	if view == nil {
		return 0
	}
	switch view.Kind {
	case engine.ViewDynamicTable:
		if view == m.canvas.currentView {
			return clampIndex(cur, len(m.canvas.ensureFilteredRows()))
		}
		filtered := FilterTableRows(view.Rows, m.canvas.activeFilter)
		return clampIndex(cur, len(filtered))
	case engine.ViewTopologyGraph:
		if view.Graph != nil && len(view.Graph.Nodes) > 0 {
			return clampIndex(cur, len(view.Graph.Nodes))
		}
	}
	return 0
}

func (m *Model) snapshotActiveResource() *engine.ResourceRef {
	if m.disp == nil {
		return nil
	}
	return cloneResourceRef(m.disp.Workspace().ActiveResource)
}

func (m *Model) syncActiveResourceForView(view *engine.ViewSpec) {
	if m.disp == nil || view == nil {
		return
	}
	switch view.Kind {
	case engine.ViewDynamicTable:
		switch ClassifyDynamicTable(view) {
		case TableSubModeContextList, TableSubModeModelList, TableSubModePolicyList, TableSubModeSkillList, TableSubModeSessionList:
			m.disp.SetActiveResource(nil)
		case TableSubModeResourceList:
			var filtered []engine.TableRow
			if view == m.canvas.currentView {
				filtered = m.canvas.ensureFilteredRows()
			} else {
				filtered = FilterTableRows(view.Rows, m.canvas.activeFilter)
			}
			ref := TableRowRef(view, filtered, clampIndex(m.canvas.cursor, len(filtered)))
			m.disp.SetActiveResource(cloneResourceRef(ref))
		case TableSubModeDetailYAML:
			// Detail/YAML keeps the orchestrator's active resource target.
		}
	case engine.ViewPerformanceCanvas:
		if view.Performance != nil && view.Performance.Target.Name != "" {
			m.disp.SetActiveResource(cloneResourceRef(&view.Performance.Target))
		}
	case engine.ViewTopologyGraph:
		if view.Graph != nil {
			if len(view.Graph.Nodes) > 0 {
				idx := clampIndex(m.canvas.cursor, len(view.Graph.Nodes))
				ref := view.Graph.Nodes[idx].Ref
				if ref.Name != "" {
					m.disp.SetActiveResource(cloneResourceRef(&ref))
					return
				}
			}
			if view.Graph.Root.Name != "" {
				m.disp.SetActiveResource(cloneResourceRef(&view.Graph.Root))
			}
		}
	case engine.ViewLogAnomaly:
		if view.LogAnomalies != nil && view.LogAnomalies.Target.Name != "" {
			m.disp.SetActiveResource(cloneResourceRef(&view.LogAnomalies.Target))
		}
	case engine.ViewDiffConfirmation:
		if view.DiffPreview != nil && view.DiffPreview.Target.Name != "" {
			m.disp.SetActiveResource(cloneResourceRef(&view.DiffPreview.Target))
		}
	}
}

func (m *Model) clearFilterState() {
	m.canvas.activeFilter = ""
	m.canvas.invalidateAllCaches()
	m.palette.filterInput.SetValue("")
}

func (m *Model) adjustCanvasScroll(delta int) {
	m.canvas.scrollOffset = min(max(m.canvas.scrollOffset+delta, 0), m.canvasMaxScrollOffset())
}

func (m *Model) canvasMaxScrollOffset() int {
	if m.canvas.currentView == nil || m.canvas.isTableListMode() {
		return 0
	}
	ws := m.effectiveHeaderWorkspace()
	lm := m.currentLayout(ws)
	if lm.CanvasInnerW <= 0 || lm.CanvasInnerH <= 0 {
		return 0
	}
	return m.canvas.maxScrollOffset(ws.PolicyMode, lm.CanvasFramed, m.wrapLines, m.theme, lm.CanvasInnerW, lm.CanvasInnerH)
}

func (m *Model) handleCanvasKey(action KeyAction) (tea.Model, tea.Cmd) {
	switch action {
	case ActionQuit:
		m.cancelBothLanes(false)
		return m, tea.Quit
	case ActionToggleDrawer:
		m.userToggledDrawer = true
		m.sel.clearSelection()
		m.sel.resetClickStreak()
		if m.width < drawerOpenMinWidth {
			m.drawerOpen = true
			m.setFocus(FocusChat)
		} else {
			m.drawerOpen = !m.drawerOpen
		}
		if !m.drawerOpen {
			m.draggingDivider = false
		}
		m.syncChatInputDimensions()
		m.clampAllScrollOffsets()
		return m, nil
	case ActionCopy:
		return m.handleCopyAction()
	case ActionSwitchFocus, ActionFocusChat:
		m.drawerOpen = true
		m.userToggledDrawer = true
		m.setFocus(FocusChat)
		m.syncChatInputDimensions()
		m.clampAllScrollOffsets()
		return m, nil
	case ActionOpenCommand:
		m.palette.cmdInput.Reset()
		m.palette.cmdHistory.ResetBrowse()
		m.palette.resetNav()
		m.palette.snapshotCache(m.disp, m.canvas.currentView)
		m.setFocus(FocusCommand)
		return m, nil
	case ActionResizeLeft, ActionResizeRight, ActionResizeReset:
		return m.handleResizeAction(action)
	case ActionOpenFilter:
		return m.handleOpenFilter()
	case ActionCanvasEsc:
		return m.handleCanvasEsc()
	case ActionCanvasEnter:
		return m.handleCanvasEnter()
	case ActionScrollDown:
		return m.moveCanvasCursorOrScroll(1)
	case ActionScrollUp:
		return m.moveCanvasCursorOrScroll(-1)
	case ActionPageDown:
		return m.pageCanvas(max(m.height/2, 5))
	case ActionPageUp:
		return m.pageCanvas(-max(m.height/2, 5))
	case ActionScrollTop:
		return m.jumpCanvasTopOrBottom(true)
	case ActionScrollBottom:
		return m.jumpCanvasTopOrBottom(false)
	case ActionLogs:
		return m.dispatchTier0Target("logs")
	case ActionDescribe:
		return m.dispatchTier0Target("describe")
	case ActionYAML:
		return m.dispatchTier0Target("yaml")
	case ActionDiagnose:
		return m.dispatchTier0Target("diagnose")
	case ActionToggleTopo:
		return m.handleToggleTopo()
	case ActionToggleGraphExpand:
		return m.handleToggleGraphExpand()
	case ActionToggleGraphEdges:
		return m.handleToggleGraphEdges()
	case ActionToggleWrap:
		m.wrapLines = !m.wrapLines
		m.canvas.invalidatePrepared()
		if m.wrapLines {
			m.statusMsg = "Line wrap: on"
		} else {
			m.statusMsg = "Line wrap: off"
		}
		m.clampAllScrollOffsets()
		return m, nil
	case ActionOpenColumns:
		return m.handleOpenColumnsOverlay()
	case ActionToggleWide:
		return m.handleToggleWide()
	case ActionCycleSort:
		return m.handleCycleSort()
	case ActionRefresh:
		return m.handleRefresh()
	case ActionToggleLive:
		return m.handleToggleLive()
	case ActionAllNamespaces:
		return m.handleAllNamespaces()
	case ActionChip1:
		return m.handleChip(0)
	case ActionChip2:
		return m.handleChip(1)
	case ActionChip3:
		return m.handleChip(2)
	case ActionChip4:
		return m.handleChip(3)
	default:
		return m, nil
	}
}

func (m *Model) handleCanvasEsc() (tea.Model, tea.Cmd) {
	if m.canvas.activeFilter != "" {
		m.clearFilterState()
		m.canvas.cursor = 0
		m.syncActiveResourceForView(m.canvas.currentView)
		m.statusMsg = "Filter cleared"
		return m, nil
	}
	if len(m.canvas.viewHistory) == 0 {
		m.statusMsg = "Already at root view"
		return m, nil
	}

	prevView := m.canvas.currentView
	snap := m.canvas.viewHistory[len(m.canvas.viewHistory)-1]
	m.canvas.viewHistory = m.canvas.viewHistory[:len(m.canvas.viewHistory)-1]

	m.clearFilterState()
	m.clearEnrichState()
	m.liveTickSeq++
	m.canvas.currentView = snap.View
	m.canvas.cursor = snap.Cursor
	m.canvas.scrollOffset = snap.ScrollOffset
	m.canvas.originCmd = snap.OriginCmd
	m.canvas.originTarget = cloneResourceRef(snap.OriginTarget)
	m.canvas.graphExpanded = snap.GraphExpanded
	m.canvas.graphShowAllEdges = snap.GraphShowAllEdges
	m.canvas.invalidateAllCaches()
	m.clampAllScrollOffsets()

	if m.disp != nil {
		m.disp.SetActiveResource(cloneResourceRef(snap.ActiveResource))
		if snap.View != nil && (prevView == nil || snap.View.Kind != prevView.Kind) {
			m.disp.PopView()
		}
	}
	if snap.View != nil {
		m.statusMsg = "Returned to " + SanitizeInline(snap.View.Title)
	}
	return m, nil
}

func (m *Model) handleCanvasEnter() (tea.Model, tea.Cmd) {
	if m.canvas.currentView == nil || m.canvas.currentView.Kind != engine.ViewDynamicTable {
		return m, nil
	}
	filtered := m.canvas.ensureFilteredRows()
	if len(filtered) == 0 {
		return m, nil
	}
	idx := clampIndex(m.canvas.cursor, len(filtered))
	row := filtered[idx]

	switch ClassifyDynamicTable(m.canvas.currentView) {
	case TableSubModeContextList:
		if strings.TrimSpace(row.ID) == "" {
			return m, nil
		}
		cmdText := "ctx " + row.ID
		return m.dispatchTier0(
			engine.Action{Kind: engine.ActionCLI, Input: cmdText},
			cmdText,
			nil,
			false,
		)
	case TableSubModeResourceList:
		if row.Ref != nil && row.Ref.Resource == "namespaces" {
			nsName := row.Ref.Name
			if nsName == "" {
				nsName = row.ID
			}
			cmdText := "ns " + nsName
			return m.dispatchTier0(
				engine.Action{Kind: engine.ActionCLI, Input: cmdText},
				cmdText,
				nil,
				true,
			)
		}
		return m.dispatchTier0Target("describe")
	case TableSubModeModelList:
		var profile, role string
		if len(row.Cells) >= 3 {
			profile = strings.TrimSpace(row.Cells[1])
			role = strings.ToLower(strings.TrimSpace(row.Cells[2]))
		} else if r, p, ok := strings.Cut(row.ID, ":"); ok {
			role = strings.ToLower(strings.TrimSpace(r))
			profile = strings.TrimSpace(p)
		}
		if profile == "" {
			return m, nil
		}
		cmdText := ":model kopilot " + profile
		if role == engine.ModelRoleRouter {
			cmdText = ":model router " + profile
		}
		return m.dispatchTier0(
			engine.Action{Kind: engine.ActionCLI, Input: cmdText},
			":models",
			nil,
			false,
		)
	case TableSubModePolicyList:
		mode := strings.TrimSpace(row.ID)
		if mode == "" && len(row.Cells) >= 2 {
			mode = strings.TrimSpace(row.Cells[1])
		}
		if mode == "" {
			return m, nil
		}
		cmdText := ":policy " + mode
		return m.dispatchTier0(
			engine.Action{Kind: engine.ActionCLI, Input: cmdText},
			":policy",
			nil,
			false,
		)
	case TableSubModeSessionList:
		sid := strings.TrimSpace(row.ID)
		if sid == "" && len(row.Cells) >= 2 {
			sid = strings.TrimSpace(row.Cells[1])
		}
		if sid == "" {
			return m, nil
		}
		return m.switchToSession(sid)
	case TableSubModeSkillList:
		name := strings.TrimSpace(row.ID)
		var src, desc string
		if len(row.Cells) >= 1 && name == "" {
			name = strings.TrimSpace(row.Cells[0])
		}
		if len(row.Cells) >= 2 {
			src = strings.TrimSpace(row.Cells[1])
		}
		if len(row.Cells) >= 3 {
			desc = strings.TrimSpace(row.Cells[2])
		}
		summary := fmt.Sprintf("Skill %s", name)
		if src != "" {
			summary += fmt.Sprintf(" (%s)", src)
		}
		if desc != "" {
			summary += ": " + desc
		}
		m.statusMsg = SanitizeInline(summary)
		return m, nil
	case TableSubModeDetailYAML:
		return m, nil
	default:
		return m, nil
	}
}

func (m *Model) moveCanvasCursorOrScroll(delta int) (tea.Model, tea.Cmd) {
	if m.canvas.currentView == nil {
		return m, nil
	}
	if m.canvas.isTableListMode() {
		filtered := m.canvas.ensureFilteredRows()
		if len(filtered) == 0 {
			m.canvas.cursor = 0
			return m, nil
		}
		m.canvas.cursor = clampIndex(m.canvas.cursor+delta, len(filtered))
		m.syncActiveResourceForView(m.canvas.currentView)
		return m, nil
	}
	if m.canvas.isGraphNodeSelectMode() {
		m.canvas.cursor = clampIndex(m.canvas.cursor+delta, len(m.canvas.currentView.Graph.Nodes))
		m.syncActiveResourceForView(m.canvas.currentView)
		ws := m.effectiveHeaderWorkspace()
		lm := m.currentLayout(ws)
		m.canvas.autoFollowSelectedGraphRow(ws.PolicyMode, lm.CanvasFramed, m.wrapLines, m.theme, lm.CanvasInnerW, lm.CanvasInnerH)
		return m, nil
	}
	m.adjustCanvasScroll(delta)
	return m, nil
}

// pageCanvas handles PgUp/PgDn/Ctrl-U/Ctrl-D and Canvas mouse wheel.
// On ViewTopologyGraph, viewport scroll is decoupled from node cursor so users can inspect
// unfolded tiers, Wire Flow, and Prioritized Findings without losing the selected node.
func (m *Model) pageCanvas(delta int) (tea.Model, tea.Cmd) {
	if m.canvas.currentView == nil {
		return m, nil
	}
	if m.canvas.isTableListMode() {
		filtered := m.canvas.ensureFilteredRows()
		if len(filtered) == 0 {
			m.canvas.cursor = 0
			return m, nil
		}
		m.canvas.cursor = clampIndex(m.canvas.cursor+delta, len(filtered))
		m.syncActiveResourceForView(m.canvas.currentView)
		return m, nil
	}
	m.adjustCanvasScroll(delta)
	return m, nil
}

func (m *Model) jumpCanvasTopOrBottom(top bool) (tea.Model, tea.Cmd) {
	if m.canvas.currentView == nil {
		return m, nil
	}
	if m.canvas.isTableListMode() {
		filtered := m.canvas.ensureFilteredRows()
		if top || len(filtered) == 0 {
			m.canvas.cursor = 0
		} else {
			m.canvas.cursor = len(filtered) - 1
		}
		m.syncActiveResourceForView(m.canvas.currentView)
		return m, nil
	}
	if m.canvas.isGraphNodeSelectMode() {
		if top {
			m.canvas.scrollOffset = 0
			m.canvas.cursor = 0
			m.syncActiveResourceForView(m.canvas.currentView)
		} else {
			m.canvas.scrollOffset = m.canvasMaxScrollOffset()
		}
		return m, nil
	}
	if top {
		m.canvas.scrollOffset = 0
	} else {
		m.canvas.scrollOffset = m.canvasMaxScrollOffset()
	}
	return m, nil
}

func (m *Model) handleToggleGraphExpand() (tea.Model, tea.Cmd) {
	if m.canvas.currentView == nil || m.canvas.currentView.Kind != engine.ViewTopologyGraph || m.canvas.currentView.Graph == nil {
		m.statusMsg = "Expand ('e') applies to topology graph views"
		return m, nil
	}
	m.canvas.graphExpanded = !m.canvas.graphExpanded
	m.canvas.invalidatePrepared()
	if m.canvas.graphExpanded {
		m.statusMsg = "Topology unfolded (e:collapse)"
	} else {
		m.statusMsg = "Topology compact (e:expand)"
	}
	ws := m.effectiveHeaderWorkspace()
	lm := m.currentLayout(ws)
	m.canvas.autoFollowSelectedGraphRow(ws.PolicyMode, lm.CanvasFramed, m.wrapLines, m.theme, lm.CanvasInnerW, lm.CanvasInnerH)
	return m, nil
}

func (m *Model) handleToggleGraphEdges() (tea.Model, tea.Cmd) {
	if m.canvas.currentView == nil || m.canvas.currentView.Kind != engine.ViewTopologyGraph || m.canvas.currentView.Graph == nil {
		m.statusMsg = "Edge toggle ('E') applies to topology graph views"
		return m, nil
	}
	m.canvas.graphShowAllEdges = !m.canvas.graphShowAllEdges
	m.canvas.invalidatePrepared()
	if m.canvas.graphShowAllEdges {
		m.statusMsg = "Wire Flow: showing all edges (E:sel-edges)"
	} else {
		m.statusMsg = "Wire Flow: showing selected node edges (E:all-edges)"
	}
	return m, nil
}

func (m *Model) dispatchTier0Target(verb string) (tea.Model, tea.Cmd) {
	target := m.snapshotActiveResource()
	if target != nil && target.Resource == "namespaces" && strings.EqualFold(target.Name, "all") {
		m.statusMsg = fmt.Sprintf("Action %q is not available on All Namespaces (press Enter to select)", SanitizeInline(verb))
		return m, nil
	}
	return m.dispatchTier0(
		engine.Action{
			Kind:   engine.ActionShortcut,
			Input:  verb,
			Target: target,
			Deep:   false,
		},
		verb,
		target,
		true,
	)
}

func (m *Model) handleAllNamespaces() (tea.Model, tea.Cmd) {
	if m.disp == nil {
		return m, nil
	}
	if m.aiStreaming {
		m.statusMsg = "AI stream active — press Ctrl-C to cancel first"
		return m, nil
	}
	norm := strings.TrimPrefix(strings.TrimSpace(m.canvas.originCmd), ":")
	fields := strings.Fields(norm)
	verb := ""
	if len(fields) > 0 {
		verb = strings.ToLower(fields[0])
	}

	switchToNSAll := m.canvas.currentView == nil || m.canvas.currentView.Kind == engine.ViewDiffConfirmation || verb == ""
	pushHistory := false
	switch verb {
	case "ns", "namespace", "namespaces", "describe", "yaml", "logs", "diagnose", "perf", "topo", "graph":
		switchToNSAll = true
		pushHistory = true
	case "ctx", "context", "contexts", "models", "model", "policy", "mode", "undo", "skills", "sessions", "session":
		switchToNSAll = true
	}

	m.disp.SetNamespace("all")
	m.reconcileWorkspaceState(m.disp.Workspace(), false)

	if switchToNSAll {
		return m.dispatchTier0(
			engine.Action{Kind: engine.ActionCLI, Input: ":ns all"},
			":ns all",
			nil,
			pushHistory,
		)
	}

	cleaned := stripNamespaceFlags(m.canvas.originCmd)
	return m.dispatchTier0(
		engine.Action{Kind: engine.ActionCLI, Input: cleaned},
		cleaned,
		nil,
		false,
	)
}

func stripNamespaceFlags(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	out := make([]string, 0, len(fields))
	for i := 0; i < len(fields); i++ {
		tok := fields[i]
		low := strings.ToLower(tok)
		switch {
		case tok == "-A" || low == "--all-namespaces":
			continue
		case tok == "-n" || low == "--namespace":
			if i+1 < len(fields) {
				i++
			}
			continue
		case strings.HasPrefix(tok, "-n=") || strings.HasPrefix(low, "--namespace="):
			continue
		default:
			out = append(out, tok)
		}
	}
	if len(out) == 0 {
		return ":po"
	}
	joined := strings.Join(out, " ")
	if !strings.HasPrefix(joined, ":") {
		joined = ":" + joined
	}
	return joined
}

func (m *Model) handleToggleTopo() (tea.Model, tea.Cmd) {
	if m.canvas.currentView == nil || m.canvas.currentView.Kind != engine.ViewTopologyGraph || m.canvas.currentView.Graph == nil {
		m.statusMsg = "Direction toggle requires an active topology graph view"
		return m, nil
	}
	cmdText := "topo --bottom-up"
	if strings.EqualFold(strings.TrimSpace(m.canvas.currentView.Graph.Direction), "bottom-up") {
		cmdText = "topo"
	}
	rootRef := cloneResourceRef(&m.canvas.currentView.Graph.Root)
	return m.dispatchTier0(
		engine.Action{Kind: engine.ActionCLI, Input: cmdText, Target: rootRef},
		cmdText,
		rootRef,
		false,
	)
}

func (m *Model) handleRefresh() (tea.Model, tea.Cmd) {
	return m.handleRefreshWithLive(false)
}

func (m *Model) handleRefreshWithLive(isLiveRefresh bool) (tea.Model, tea.Cmd) {
	if m.canvas.currentView == nil {
		m.statusMsg = "Nothing to refresh"
		return m, nil
	}
	if m.canvas.currentView.Kind == engine.ViewDiffConfirmation || strings.TrimSpace(m.canvas.originCmd) == "" {
		m.statusMsg = "Cannot auto-refresh AI or diff views without re-running prompt"
		return m, nil
	}
	kind := engine.ActionCLI
	switch m.canvas.originCmd {
	case "describe", "yaml", "logs", "diagnose":
		kind = engine.ActionShortcut
	}
	target := cloneResourceRef(m.canvas.originTarget)
	if target == nil {
		target = m.snapshotActiveResource()
	}
	return m.dispatchTier0Internal(
		engine.Action{Kind: kind, Input: m.canvas.originCmd, Target: target, Deep: false, SessionID: m.sessionID},
		m.canvas.originCmd,
		target,
		false,
		isLiveRefresh,
	)
}

func (m *Model) formatLeftPaneBadge() string {
	var parts []string
	switch {
	case m.canvas.isLiveDashView():
		if m.livePaused {
			parts = append(parts, "⏸ PAUSED")
		} else {
			parts = append(parts, "● LIVE")
		}
	case m.tier0Loading:
		parts = append(parts, "◌ Loading")
	case m.canvas.currentView != nil && m.canvas.currentView.Tier == engine.TierSystem2Deep:
		parts = append(parts, "✦ AI")
	}
	if m.canvas.currentView != nil {
		if m.canvas.currentView.Kind == engine.ViewDynamicTable && len(m.canvas.currentView.Rows) > 0 && ClassifyDynamicTable(m.canvas.currentView) != TableSubModeDetailYAML {
			parts = append(parts, fmt.Sprintf("%d rows", len(m.canvas.filteredRowsReadOnly())))
		} else if m.canvas.currentView.Kind == engine.ViewTopologyGraph && m.canvas.currentView.Graph != nil {
			parts = append(parts, fmt.Sprintf("%d nodes", len(m.canvas.currentView.Graph.Nodes)))
			if m.canvas.graphExpanded {
				parts = append(parts, "expanded")
			}
		}
	}
	if !m.wrapLines {
		parts = append(parts, "nowrap")
	}
	return strings.Join(parts, " · ")
}

func (m *Model) handleToggleWide() (tea.Model, tea.Cmd) {
	if m.canvas.currentView == nil || m.canvas.currentView.Kind != engine.ViewDynamicTable ||
		m.canvas.currentView.TableMeta == nil || !m.canvas.currentView.TableMeta.Customizable {
		return m, nil
	}
	return m.dispatchColonCommand(":wide", engine.ActionShortcut)
}

func (m *Model) handleCycleSort() (tea.Model, tea.Cmd) {
	if m.canvas.currentView == nil || m.canvas.currentView.Kind != engine.ViewDynamicTable ||
		m.canvas.currentView.TableMeta == nil || len(m.canvas.currentView.Columns) == 0 {
		return m, nil
	}
	cols := m.canvas.currentView.Columns
	firstSortCol := cols[0].Name
	for _, c := range cols {
		if !strings.EqualFold(c.Name, "NAMESPACE") && !strings.EqualFold(c.Key, "namespace") {
			firstSortCol = c.Name
			break
		}
	}
	nextCol := firstSortCol
	dir := "asc"
	cur := m.canvas.currentView.TableMeta.Sort
	if cur != nil && strings.TrimSpace(cur.Column) != "" {
		idx := -1
		for i, c := range cols {
			if strings.EqualFold(c.Name, cur.Column) || strings.EqualFold(c.Key, cur.Column) {
				idx = i
				break
			}
		}
		if idx >= 0 {
			if cur.Ascending {
				nextCol = cols[idx].Name
				dir = "desc"
			} else {
				nextCol = cols[(idx+1)%len(cols)].Name
				dir = "asc"
			}
		}
	}
	return m.dispatchColonCommand(fmt.Sprintf(":sort %s %s", nextCol, dir), engine.ActionShortcut)
}
