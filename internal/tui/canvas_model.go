package tui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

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
	searchMatchIdx    int
	logVersion        uint64
	policyMode        engine.PolicyMode
	framed            bool
	noWrap            bool
	graphExpanded     bool
	graphShowAllEdges bool
	theme             Theme
	width             int
	height            int
}

type logRingBuffer struct {
	lines      []string
	totalBytes int
	evicted    int
	maxLines   int
	maxBytes   int
}

func (r *logRingBuffer) reset() {
	r.lines = nil
	r.totalBytes = 0
	r.evicted = 0
	if r.maxLines <= 0 {
		r.maxLines = MaxLogRingLines
	}
	if r.maxBytes <= 0 {
		r.maxBytes = MaxLogRingBytes
	}
}

func (r *logRingBuffer) seed(narrative string) {
	r.reset()
	trimmed := strings.TrimRight(narrative, "\n")
	if trimmed == "" {
		return
	}
	for _, line := range strings.Split(trimmed, "\n") {
		r.appendLine(line)
	}
}

func (r *logRingBuffer) appendLine(raw string) {
	if r.maxLines <= 0 {
		r.maxLines = MaxLogRingLines
	}
	if r.maxBytes <= 0 {
		r.maxBytes = MaxLogRingBytes
	}
	line := SanitizeInline(raw)
	if len(line) > r.maxBytes {
		line = TruncateUTF8Bytes(line, r.maxBytes, "")
	}
	r.lines = append(r.lines, line)
	r.totalBytes += len(line) + 1
	drop := 0
	for len(r.lines)-drop > r.maxLines || (r.totalBytes > r.maxBytes && len(r.lines)-drop > 1) {
		r.totalBytes -= len(r.lines[drop]) + 1
		drop++
		r.evicted++
	}
	if drop > 0 {
		remaining := len(r.lines) - drop
		copy(r.lines[:remaining], r.lines[drop:])
		clear(r.lines[remaining:])
		r.lines = r.lines[:remaining]
	}
	if r.totalBytes < 0 {
		r.totalBytes = 0
	}
}

func (r *logRingBuffer) text() string {
	return strings.Join(r.lines, "\n")
}

// CanvasModel owns the active ViewSpec, Esc navigation history, table filter cache,
// Update-managed prepared scrollable canvas cache, live log ring buffer, and topology toggles.
type CanvasModel struct {
	currentView       *engine.ViewSpec
	viewHistory       []ViewHistoryEntry
	cursor            int
	scrollOffset      int
	activeFilter      string
	searchMatchIdx    int
	originCmd         string
	originTarget      *engine.ResourceRef
	graphExpanded     bool
	graphShowAllEdges bool

	// Live streaming log state.
	logRing          logRingBuffer
	logAutoScroll    bool
	logVersion       uint64
	logStreamOpts    engine.LogStreamOptions
	hasLogStreamOpts bool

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

func isLiveResourceGVR(gvr engine.GVR) bool {
	if !gvr.Valid() {
		return false
	}
	group := strings.ToLower(strings.TrimSpace(gvr.Group))
	res := strings.ToLower(strings.TrimSpace(gvr.Resource))
	if group == "" && res == "secrets" {
		return false // v1/secrets stays excluded from informer RAM and background polling
	}
	if group == "metrics.k8s.io" || strings.Contains(res, "/") {
		return false
	}
	return true
}

func (c *CanvasModel) isLiveCoreTableView() bool {
	if c.currentView == nil || c.currentView.Kind != engine.ViewDynamicTable {
		return false
	}
	sub := ClassifyDynamicTable(c.currentView)
	switch sub {
	case TableSubModePortForwardList, TableSubModeHelmList:
		return true
	case TableSubModeResourceList:
	default:
		return false
	}
	if c.currentView.SubMode == engine.ViewSubModeAccelList ||
		c.currentView.SubMode == engine.ViewSubModeGPUList ||
		c.currentView.SubMode == engine.ViewSubModeTPUList {
		return true
	}
	if c.currentView.TableMeta != nil {
		if c.currentView.TableMeta.IsAudit {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(c.currentView.TableMeta.ViewKey)) {
		case "flows", "accel", "gpu", "tpu":
			return true
		}
		if c.currentView.TableMeta.GVR.Valid() {
			return isLiveResourceGVR(c.currentView.TableMeta.GVR)
		}
	}
	return isCoreLiveTableCmd(c.originCmd)
}

func isCoreLiveTableCmd(cmd string) bool {
	fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(cmd), ":"))
	if len(fields) == 0 {
		return false
	}
	switch strings.ToLower(fields[0]) {
	case "po", "pod", "pods",
		"ev", "event", "events",
		"deploy", "deployment", "deployments", "dp",
		"sts", "statefulset", "statefulsets",
		"ds", "daemonset", "daemonsets",
		"rs", "replicaset", "replicasets",
		"job", "jobs",
		"cj", "cronjob", "cronjobs",
		"no", "node", "nodes",
		"ns", "namespace", "namespaces",
		"svc", "service", "services",
		"eps", "endpointslices",
		"pvc", "persistentvolumeclaims",
		"pv", "persistentvolume", "persistentvolumes",
		"ing", "ingress", "ingresses",
		"cm", "configmap", "configmaps",
		"hpa", "horizontalpodautoscaler", "horizontalpodautoscalers",
		"pdb", "poddisruptionbudget", "poddisruptionbudgets",
		"netpol", "networkpolicy", "networkpolicies",
		"flows", "helm", "pf", "port-forward", "portforward",
		"accel", "accelerators", "gpu", "gpus", "tpu", "tpus":
		return true
	default:
		return false
	}
}

func (c *CanvasModel) watchTarget(defaultNS string) (engine.GVR, string, bool) {
	if c.currentView == nil || c.currentView.Kind != engine.ViewDynamicTable {
		return engine.GVR{}, "", false
	}
	switch c.currentView.SubMode {
	case engine.ViewSubModeAccelList, engine.ViewSubModeGPUList, engine.ViewSubModeTPUList:
		return engine.GVRNodes, "", true
	}
	if c.currentView.TableMeta != nil && c.currentView.TableMeta.GVR.Valid() {
		gvr := c.currentView.TableMeta.GVR
		if !isLiveResourceGVR(gvr) {
			return engine.GVR{}, "", false
		}
		ns := strings.TrimSpace(c.currentView.TableMeta.Namespace)
		if c.currentView.TableMeta.AllNS || engine.IsClusterScopedGVR(gvr) {
			ns = ""
		} else if ns == "" {
			ns = strings.TrimSpace(defaultNS)
		}
		return gvr, ns, true
	}
	fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(c.originCmd), ":"))
	if len(fields) == 0 {
		return engine.GVR{}, "", false
	}
	var gvr engine.GVR
	switch strings.ToLower(fields[0]) {
	case "po", "pod", "pods":
		gvr = engine.GVRPods
	case "ev", "event", "events":
		gvr = engine.GVREvents
	case "deploy", "deployment", "deployments", "dp":
		gvr = engine.GVRDeployments
	case "sts", "statefulset", "statefulsets":
		gvr = engine.GVRStatefulSets
	case "ds", "daemonset", "daemonsets":
		gvr = engine.GVRDaemonSets
	case "rs", "replicaset", "replicasets":
		gvr = engine.GVRReplicaSets
	case "job", "jobs":
		gvr = engine.GVRJobs
	case "cj", "cronjob", "cronjobs":
		gvr = engine.GVRCronJobs
	case "no", "node", "nodes":
		return engine.GVRNodes, "", true
	case "ns", "namespace", "namespaces":
		if len(fields) == 1 {
			return engine.GVRNamespaces, "", true
		}
		targetNS := strings.TrimSpace(fields[1])
		if strings.EqualFold(targetNS, "all") || targetNS == "-A" || strings.EqualFold(targetNS, "--all-namespaces") {
			targetNS = ""
		}
		return engine.GVRPods, targetNS, true
	case "svc", "service", "services":
		gvr = engine.GVRServices
	case "eps", "endpointslices":
		gvr = engine.GVREndpointSlices
	case "pvc", "persistentvolumeclaims":
		gvr = engine.GVRPersistentVolumeClaims
	case "pv", "persistentvolume", "persistentvolumes":
		return engine.GVRPersistentVolumes, "", true
	case "ing", "ingress", "ingresses":
		gvr = engine.GVRIngresses
	case "cm", "configmap", "configmaps":
		gvr = engine.GVRConfigMaps
	case "hpa", "horizontalpodautoscaler", "horizontalpodautoscalers":
		gvr = engine.GVRHorizontalPodAutoscalers
	case "pdb", "poddisruptionbudget", "poddisruptionbudgets":
		gvr = engine.GVRPodDisruptionBudgets
	case "netpol", "networkpolicy", "networkpolicies":
		gvr = engine.GVRNetworkPolicies
	case "helm":
		gvr = engine.GVRSecrets
	case "accel", "accelerators", "gpu", "gpus", "tpu", "tpus":
		return engine.GVRNodes, "", true
	default:
		return engine.GVR{}, "", false
	}
	if engine.IsClusterScopedGVR(gvr) {
		return gvr, "", true
	}
	return gvr, strings.TrimSpace(defaultNS), true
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
	c.filteredRows, _ = FilterTableRowsWithColumns(c.currentView.Columns, c.currentView.Rows, c.activeFilter)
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
	rows, _ := FilterTableRowsWithColumns(c.currentView.Columns, c.currentView.Rows, c.activeFilter)
	return rows
}

func (c *CanvasModel) stateFor(policyMode engine.PolicyMode, framed, wrapLines bool) CanvasState {
	return CanvasState{
		Cursor:            c.cursor,
		ScrollOffset:      c.scrollOffset,
		Filter:            c.activeFilter,
		SearchQuery:       c.activeFilter,
		ActiveMatchIndex:  c.searchMatchIdx,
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
		searchMatchIdx:    c.searchMatchIdx,
		logVersion:        c.logVersion,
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
func (c *CanvasModel) renderSelectableReadOnly(policyMode engine.PolicyMode, framed, wrapLines bool, theme Theme, width, height int) ([]SelectableLine, RenderResult) { //nolint:unparam // RenderResult kept for parity with the mutating render path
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

func (m *Model) isCurrentViewLive() bool {
	if m.canvas.isLiveDashView() {
		return true
	}
	if m.autoRefreshInterval <= 0 && m.watchNotifier() == nil {
		return false
	}
	return m.canvas.isLiveCoreTableView()
}

func (m *Model) stopWatchSubscription() {
	if m.watchCancel != nil {
		m.watchCancel()
		m.watchCancel = nil
	}
	m.watchCtx = nil
	m.watchCh = nil
	m.watchGVR = engine.GVR{}
	m.watchNS = ""
	m.watchSeq++
}

func (m *Model) armLiveRefreshCmd(preserveMatchingWatch bool) tea.Cmd {
	m.liveTickSeq++
	if m.livePaused || !m.isCurrentViewLive() {
		m.stopWatchSubscription()
		return nil
	}
	var cmds []tea.Cmd
	if wn := m.watchNotifier(); wn != nil {
		defaultNS := ""
		if m.disp != nil {
			defaultNS = m.disp.Workspace().Namespace
		}
		if gvr, ns, ok := m.canvas.watchTarget(defaultNS); ok {
			// Keep an existing matching watch subscription active on in-place refresh.
			if !preserveMatchingWatch || m.watchCancel == nil || m.watchGVR != gvr || m.watchNS != ns {
				m.stopWatchSubscription()
				wCtx, cancel := context.WithCancel(m.baseCtx)
				ch := wn.Subscribe(wCtx, gvr, ns)
				if ch != nil {
					m.watchCtx = wCtx
					m.watchCancel = cancel
					m.watchCh = ch
					m.watchGVR = gvr
					m.watchNS = ns
					if wc := waitWatchNotifyCmd(wCtx, m.watchSeq, ch, m.effectiveWatchDebounce()); wc != nil {
						cmds = append(cmds, wc)
					}
				} else {
					cancel()
				}
			}
		} else {
			m.stopWatchSubscription()
		}
	}
	if m.autoRefreshInterval > 0 {
		if tc := scheduleLiveTickCmd(m.baseCtx, m.liveTickSeq, m.autoRefreshInterval); tc != nil {
			cmds = append(cmds, tc)
		}
	}
	switch len(cmds) {
	case 0:
		return nil
	case 1:
		return cmds[0]
	default:
		return tea.Batch(cmds...)
	}
}

func (m *Model) handleToggleLive() (tea.Model, tea.Cmd) {
	if !m.isCurrentViewLive() {
		m.statusMsg = "Live pause ('p') applies to live tables and :dash views"
		return m, nil
	}
	m.livePaused = !m.livePaused
	if m.livePaused {
		m.liveTickSeq++
		m.stopWatchSubscription()
		m.statusMsg = "Live refresh PAUSED ('p' to resume)"
		return m, nil
	}
	m.statusMsg = "Live refresh LIVE"
	return m, m.armLiveRefreshCmd(false)
}

func (m *Model) handleLiveTick(msg liveTickMsg) (tea.Model, tea.Cmd) {
	if msg.seq != m.liveTickSeq || m.livePaused || !m.isCurrentViewLive() || m.autoRefreshInterval <= 0 {
		return m, nil
	}
	if m.aiStreaming || m.tier0Loading || m.focus == FocusCommand || m.focus == FocusFilter || m.overlays.kind != OverlayNone ||
		(m.sel.state.active() && m.sel.state.pane == SelectionPaneCanvas) {
		m.liveTickSeq++
		return m, scheduleLiveTickCmd(m.baseCtx, m.liveTickSeq, m.autoRefreshInterval)
	}
	return m.handleRefreshWithLive(true)
}

func (m *Model) handleWatchNotify(msg watchNotifyMsg) (tea.Model, tea.Cmd) {
	if msg.seq != m.watchSeq || m.watchCh == nil || m.watchCtx == nil {
		return m, nil
	}
	if m.livePaused || !m.isCurrentViewLive() {
		return m, nil
	}
	nextWait := waitWatchNotifyCmd(m.watchCtx, m.watchSeq, m.watchCh, m.effectiveWatchDebounce())
	if m.aiStreaming || m.tier0Loading || m.focus == FocusCommand || m.focus == FocusFilter || m.overlays.kind != OverlayNone ||
		(m.sel.state.active() && m.sel.state.pane == SelectionPaneCanvas) {
		return m, nextWait
	}
	_, refreshCmd := m.handleRefreshWithLive(true)
	switch {
	case refreshCmd == nil:
		return m, nextWait
	case nextWait == nil:
		return m, refreshCmd
	default:
		return m, tea.Batch(nextWait, refreshCmd)
	}
}

func (m *Model) clearStaleCanvas() {
	m.stopLogStream()
	m.stopWatchSubscription()
	m.clearEnrichState()
	m.liveTickSeq++
	m.canvas.currentView = nil
	m.canvas.cursor = 0
	m.canvas.scrollOffset = 0
	m.canvas.searchMatchIdx = 0
	m.canvas.originCmd = ""
	m.canvas.originTarget = nil
	m.canvas.graphExpanded = false
	m.canvas.graphShowAllEdges = false
	m.canvas.hasLogStreamOpts = false
	m.canvas.logRing.reset()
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
		m.stopLogStream()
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
		m.canvas.searchMatchIdx = 0
		m.canvas.graphExpanded = false
		m.canvas.graphShowAllEdges = false
		m.canvas.hasLogStreamOpts = false
		if view != nil && view.Kind == engine.ViewLogAnomaly {
			m.canvas.logRing.seed(view.Narrative)
			m.canvas.logAutoScroll = false
		} else {
			m.canvas.logRing.reset()
		}
	} else {
		if m.sel.state.pane == SelectionPaneCanvas {
			m.sel.clearSelection()
		}
		m.canvas.cursor = m.clampCursorForView(view, m.canvas.cursor)
		if prevRowID != "" && view != nil && view.Kind == engine.ViewDynamicTable {
			nextFiltered, _ := FilterTableRowsWithColumns(view.Columns, view.Rows, m.canvas.activeFilter)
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
		filtered, _ := FilterTableRowsWithColumns(view.Columns, view.Rows, m.canvas.activeFilter)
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
		case TableSubModeContextList, TableSubModeModelList, TableSubModePolicyList, TableSubModeSkillList, TableSubModeSessionList, TableSubModePortForwardList:
			m.disp.SetActiveResource(nil)
		case TableSubModeResourceList, TableSubModeContainerList, TableSubModeHelmList, TableSubModeHelmHistory:
			var filtered []engine.TableRow
			if view == m.canvas.currentView {
				filtered = m.canvas.ensureFilteredRows()
			} else {
				filtered, _ = FilterTableRowsWithColumns(view.Columns, view.Rows, m.canvas.activeFilter)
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
	m.canvas.searchMatchIdx = 0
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
	case ActionSwitchFocus:
		m.drawerOpen = true
		m.userToggledDrawer = true
		m.setFocus(FocusChat)
		m.syncChatInputDimensions()
		m.clampAllScrollOffsets()
		return m, nil
	case ActionFocusChat:
		if isKopilotLabelUnconfigured(m.activeKopilotLabel()) {
			return m.openConnectOverlay()
		}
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
		return m.handleLogsAction()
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
	case ActionSearchNext:
		return m.handleCanvasSearchJump(1)
	case ActionSearchPrev:
		return m.handleCanvasSearchJump(-1)
	case ActionToggleLogFollow:
		return m.handleToggleLogFollow()
	case ActionSecretDecode:
		return m.handleSecretDecodeAction()
	case ActionExecShell:
		return m.handleExecShellAction()
	case ActionDebugPod:
		return m.handleDebugPodAction()
	case ActionPortForward:
		return m.handlePortForwardAction()
	case ActionRolloutRestart:
		return m.handleRolloutRestartAction()
	case ActionDeleteResource:
		return m.handleDeleteResourceAction()
	case ActionCordonNode:
		return m.handleCordonNodeAction(true)
	case ActionUncordonNode:
		return m.handleCordonNodeAction(false)
	case ActionTriggerCronJob:
		return m.handleTriggerCronJobAction()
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
		if m.logFollowing {
			m.stopLogStream()
			m.statusMsg = "Log stream stopped"
			return m, nil
		}
		m.statusMsg = "Already at root view"
		return m, nil
	}

	m.stopLogStream()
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
	m.canvas.hasLogStreamOpts = false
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
	return m, m.armLiveRefreshCmd(false)
}

func (m *Model) handleCanvasEnter() (tea.Model, tea.Cmd) {
	if m.canvas.currentView == nil {
		return m, nil
	}
	if m.canvas.isGraphNodeSelectMode() {
		idx := clampIndex(m.canvas.cursor, len(m.canvas.currentView.Graph.Nodes))
		node := m.canvas.currentView.Graph.Nodes[idx]
		if strings.TrimSpace(node.Ref.Name) != "" && strings.TrimSpace(node.Ref.Resource) != "" {
			return m.dispatchDrillDown(node.Ref)
		}
		return m, nil
	}
	if m.canvas.currentView.Kind != engine.ViewDynamicTable {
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
		if row.Ref != nil && strings.TrimSpace(row.Ref.Name) != "" && strings.TrimSpace(row.Ref.Resource) != "" {
			if _, ok := m.disp.(DrillDownProvider); ok {
				return m.dispatchDrillDown(*row.Ref)
			}
		}
		return m.dispatchTier0Target("describe")
	case TableSubModeContainerList:
		container := strings.TrimSpace(row.ID)
		if container == "" && len(row.Cells) > 0 {
			container = strings.TrimSpace(row.Cells[0])
		}
		podRef := row.Ref
		if podRef == nil {
			podRef = m.canvas.currentView.Target
		}
		if podRef == nil || strings.TrimSpace(podRef.Name) == "" || container == "" {
			return m, nil
		}
		cmdText := fmt.Sprintf(":logs pod/%s", podRef.Name)
		if ns := strings.TrimSpace(podRef.Namespace); ns != "" {
			cmdText += " -n " + ns
		}
		cmdText += " -c " + container
		return m.dispatchTier0(
			engine.Action{Kind: engine.ActionCLI, Input: cmdText, Target: cloneResourceRef(podRef)},
			cmdText,
			podRef,
			true,
		)
	case TableSubModeHelmList:
		if row.Ref != nil && strings.TrimSpace(row.Ref.Name) != "" {
			if _, ok := m.disp.(DrillDownProvider); ok {
				return m.dispatchDrillDown(*row.Ref)
			}
			cmdText := ":helm " + row.Ref.Name
			if ns := strings.TrimSpace(row.Ref.Namespace); ns != "" {
				cmdText += " -n " + ns
			}
			return m.dispatchTier0(
				engine.Action{Kind: engine.ActionCLI, Input: cmdText, Target: cloneResourceRef(row.Ref)},
				cmdText,
				row.Ref,
				true,
			)
		}
		if id := strings.TrimSpace(row.ID); id != "" {
			cmdText := ":helm " + id
			return m.dispatchTier0(engine.Action{Kind: engine.ActionCLI, Input: cmdText}, cmdText, nil, true)
		}
		return m, nil
	case TableSubModeHelmHistory:
		return m, nil
	case TableSubModePortForwardList:
		if id := strings.TrimSpace(row.ID); id != "" {
			m.statusMsg = fmt.Sprintf("Port-forward %s (press D to stop, F to start new)", SanitizeInline(id))
		}
		return m, nil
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
	if m.canvas.currentView.Kind == engine.ViewLogAnomaly {
		if delta < 0 {
			m.canvas.logAutoScroll = false
		} else if m.canvas.scrollOffset >= m.canvasMaxScrollOffset() {
			m.canvas.logAutoScroll = true
		}
	}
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
	if m.canvas.currentView.Kind == engine.ViewLogAnomaly {
		if delta < 0 {
			m.canvas.logAutoScroll = false
		} else if m.canvas.scrollOffset >= m.canvasMaxScrollOffset() {
			m.canvas.logAutoScroll = true
		}
	}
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
		if m.canvas.currentView.Kind == engine.ViewLogAnomaly {
			m.canvas.logAutoScroll = false
		}
	} else {
		m.canvas.scrollOffset = m.canvasMaxScrollOffset()
		if m.canvas.currentView.Kind == engine.ViewLogAnomaly {
			m.canvas.logAutoScroll = true
		}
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
	case m.logFollowing && m.canvas.currentView != nil && m.canvas.currentView.Kind == engine.ViewLogAnomaly:
		if m.canvas.logAutoScroll {
			parts = append(parts, "● FOLLOW")
		} else {
			parts = append(parts, "⏸ TAIL PAUSED")
		}
	case m.isCurrentViewLive():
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

func (m *Model) handleLogsAction() (tea.Model, tea.Cmd) {
	if m.canvas.currentView != nil && m.canvas.currentView.Kind == engine.ViewDynamicTable &&
		ClassifyDynamicTable(m.canvas.currentView) == TableSubModeContainerList {
		filtered := m.canvas.ensureFilteredRows()
		if len(filtered) > 0 {
			row := filtered[clampIndex(m.canvas.cursor, len(filtered))]
			container := strings.TrimSpace(row.ID)
			podRef := row.Ref
			if podRef == nil {
				podRef = m.canvas.currentView.Target
			}
			if podRef != nil && strings.TrimSpace(podRef.Name) != "" && container != "" {
				cmdText := fmt.Sprintf(":logs pod/%s", podRef.Name)
				if ns := strings.TrimSpace(podRef.Namespace); ns != "" {
					cmdText += " -n " + ns
				}
				cmdText += " -c " + container
				return m.dispatchTier0(
					engine.Action{Kind: engine.ActionCLI, Input: cmdText, Target: cloneResourceRef(podRef)},
					cmdText,
					podRef,
					true,
				)
			}
		}
	}
	return m.dispatchTier0Target("logs")
}

func (m *Model) dispatchDrillDown(target engine.ResourceRef) (tea.Model, tea.Cmd) {
	if m.disp == nil {
		return m, nil
	}
	dd, ok := m.disp.(DrillDownProvider)
	if !ok || dd == nil {
		return m.dispatchTier0Target("describe")
	}
	m.cancelTier0()
	m.tier0ReqID++
	reqID := m.tier0ReqID
	m.tier0Loading = true
	reqCtx, cancel := context.WithTimeout(m.baseCtx, m.tier0Timeout)
	m.tier0Cancel = cancel
	prevCluster := m.disp.Workspace().ClusterContext
	originCmd := formatDrillOriginCmd(target)
	m.statusMsg = "Drilling into " + SanitizeInline(target.FQN()) + "..."
	return m, runDrillDownCmd(reqCtx, cancel, reqID, dd, target, originCmd, prevCluster)
}

func formatDrillOriginCmd(ref engine.ResourceRef) string {
	res := strings.ToLower(strings.TrimSpace(ref.Resource))
	name := strings.TrimSpace(ref.Name)
	ns := strings.TrimSpace(ref.Namespace)
	if res == "helmreleases" {
		if ns != "" {
			return fmt.Sprintf(":helm %s -n %s", name, ns)
		}
		return ":helm " + name
	}
	tok := name
	if res != "" {
		tok = res + "/" + name
	}
	if ns != "" {
		return fmt.Sprintf(":drill %s -n %s", tok, ns)
	}
	return ":drill " + tok
}

func (m *Model) handleCanvasSearchJump(delta int) (tea.Model, tea.Cmd) {
	if m.canvas.currentView == nil {
		return m, nil
	}
	if m.canvas.isTableListMode() {
		filtered := m.canvas.ensureFilteredRows()
		if len(filtered) == 0 {
			return m, nil
		}
		next := (m.canvas.cursor + delta) % len(filtered)
		if next < 0 {
			next += len(filtered)
		}
		m.canvas.cursor = next
		m.syncActiveResourceForView(m.canvas.currentView)
		if strings.TrimSpace(m.canvas.activeFilter) != "" {
			m.statusMsg = fmt.Sprintf("Match %d/%d", next+1, len(filtered))
		}
		return m, nil
	}
	if strings.TrimSpace(m.canvas.activeFilter) == "" {
		return m, nil
	}
	ws := m.effectiveHeaderWorkspace()
	lm := m.currentLayout(ws)
	m.canvas.ensurePrepared(ws.PolicyMode, lm.CanvasFramed, m.wrapLines, m.theme, lm.CanvasInnerW, lm.CanvasInnerH)
	n := len(m.canvas.prepared.searchMatches)
	if n == 0 {
		if m.canvas.prepared.searchError != "" {
			m.statusMsg = SanitizeInline(m.canvas.prepared.searchError)
		} else {
			m.statusMsg = "No matches for " + SanitizeInline(m.canvas.activeFilter)
		}
		return m, nil
	}
	next := (m.canvas.searchMatchIdx + delta) % n
	if next < 0 {
		next += n
	}
	m.canvas.searchMatchIdx = next
	m.canvas.invalidatePrepared()
	m.scrollCanvasToSearchMatch()
	m.statusMsg = fmt.Sprintf("Match %d/%d", next+1, n)
	return m, nil
}

func (m *Model) scrollCanvasToSearchMatch() {
	if m.canvas.currentView == nil || m.canvas.isTableListMode() {
		return
	}
	ws := m.effectiveHeaderWorkspace()
	lm := m.currentLayout(ws)
	if lm.CanvasInnerW <= 0 || lm.CanvasInnerH <= 0 {
		return
	}
	m.canvas.ensurePrepared(ws.PolicyMode, lm.CanvasFramed, m.wrapLines, m.theme, lm.CanvasInnerW, lm.CanvasInnerH)
	if !m.canvas.preparedValid || len(m.canvas.prepared.searchMatches) == 0 {
		return
	}
	idx := clampIndex(m.canvas.searchMatchIdx, len(m.canvas.prepared.searchMatches))
	lineIdx := m.canvas.prepared.searchMatches[idx]
	bodyH := m.canvas.prepared.bodyH
	if bodyH <= 0 {
		return
	}
	target := max(lineIdx-bodyH/3, 0)
	m.canvas.scrollOffset = min(target, m.canvas.prepared.maxScroll)
	if m.canvas.currentView.Kind == engine.ViewLogAnomaly {
		m.canvas.logAutoScroll = false
	}
}

func (m *Model) stopLogStream() {
	if m.logStreamCancel != nil {
		m.logStreamCancel()
		m.logStreamCancel = nil
	}
	m.logStreamCh = nil
	m.logFollowing = false
	m.logStreamReqID++
}

func (m *Model) startLogStreamFromCommand(norm string) (tea.Model, tea.Cmd) {
	lsr, ok := m.disp.(engine.LogStreamReader)
	if !ok || lsr == nil {
		return m.dispatchTier0(
			engine.Action{Kind: engine.ActionCLI, Input: norm, SessionID: m.sessionID},
			norm,
			nil,
			true,
		)
	}
	defaultNS := ""
	if m.disp != nil {
		defaultNS = m.disp.Workspace().Namespace
	}
	opts, err := parseLogStreamCommand(norm, defaultNS, m.snapshotActiveResource())
	if err != nil {
		m.statusMsg = "Logs error: " + SanitizeInline(err.Error())
		return m, nil
	}
	opts.Follow = true

	title := fmt.Sprintf("Logs (follow): %s", opts.Target.FQN())
	if opts.Container != "" {
		title += " (" + opts.Container + ")"
	}
	view := &engine.ViewSpec{
		Kind:       engine.ViewLogAnomaly,
		Title:      title,
		Subtitle:   "Live streaming logs (-f) | f pause | G tail | / search | Esc back",
		Tier:       engine.TierLocalFast,
		RouterMode: "tier0-local",
		Scope:      opts.Target.Namespace,
		Target:     cloneResourceRef(&opts.Target),
		LogAnomalies: &engine.LogAnomalyReport{
			Target: opts.Target,
		},
	}
	m.applyView(view, true, norm, &opts.Target)
	m.canvas.logRing.reset()
	m.canvas.logAutoScroll = true
	m.canvas.logStreamOpts = opts
	m.canvas.hasLogStreamOpts = true
	return m.beginLogStream(lsr, opts)
}

func (m *Model) beginLogStream(lsr engine.LogStreamReader, opts engine.LogStreamOptions) (tea.Model, tea.Cmd) {
	m.stopLogStream()
	reqID := m.logStreamReqID
	streamCtx, cancel := context.WithCancel(m.baseCtx)
	m.logStreamCancel = cancel
	m.logFollowing = true
	m.statusMsg = fmt.Sprintf("Following logs %s ('f' to pause, 'G' to tail)", SanitizeInline(opts.Target.FQN()))
	return m, openLogStreamCmd(streamCtx, reqID, lsr, opts)
}

func (m *Model) handleToggleLogFollow() (tea.Model, tea.Cmd) {
	if m.canvas.currentView == nil || m.canvas.currentView.Kind != engine.ViewLogAnomaly {
		m.statusMsg = "Log follow ('f') applies to log views"
		return m, nil
	}
	if m.logFollowing {
		m.stopLogStream()
		m.statusMsg = "Log follow PAUSED ('f' to resume)"
		return m, nil
	}
	lsr, ok := m.disp.(engine.LogStreamReader)
	if !ok || lsr == nil {
		m.statusMsg = "Live log streaming unavailable"
		return m, nil
	}
	opts := m.resolveCurrentLogStreamOpts()
	if strings.TrimSpace(opts.Target.Name) == "" {
		m.statusMsg = "Cannot determine target for live log follow"
		return m, nil
	}
	opts.Follow = true
	m.canvas.logStreamOpts = opts
	m.canvas.hasLogStreamOpts = true
	m.canvas.logAutoScroll = true
	return m.beginLogStream(lsr, opts)
}

func (m *Model) resolveCurrentLogStreamOpts() engine.LogStreamOptions {
	if m.canvas.hasLogStreamOpts {
		return m.canvas.logStreamOpts
	}
	defaultNS := ""
	if m.disp != nil {
		defaultNS = m.disp.Workspace().Namespace
	}
	var target engine.ResourceRef
	if m.canvas.currentView != nil && m.canvas.currentView.LogAnomalies != nil && m.canvas.currentView.LogAnomalies.Target.Name != "" {
		target = m.canvas.currentView.LogAnomalies.Target
	} else if m.canvas.originTarget != nil && m.canvas.originTarget.Name != "" {
		target = *m.canvas.originTarget
	} else if active := m.snapshotActiveResource(); active != nil {
		target = *active
	}
	if opts, err := parseLogStreamCommand(m.canvas.originCmd, defaultNS, &target); err == nil && opts.Target.Name != "" {
		return opts
	}
	if target.Namespace == "" {
		target.Namespace = defaultNS
	}
	if target.Resource == "" {
		target.Resource = "pods"
		target.Version = "v1"
	}
	return engine.LogStreamOptions{Target: target, Follow: true}
}

func (m *Model) handleLogStreamOpened(msg logStreamOpenedMsg) (tea.Model, tea.Cmd) {
	if msg.reqID != m.logStreamReqID {
		return m, nil
	}
	if msg.err != nil {
		m.stopLogStream()
		m.statusMsg = "Log stream error: " + SanitizeInline(msg.err.Error())
		return m, nil
	}
	if msg.ch == nil {
		m.stopLogStream()
		m.statusMsg = "Log stream returned empty channel"
		return m, nil
	}
	m.logStreamCh = msg.ch
	return m, waitLogChunkCmd(msg.reqID, msg.ch)
}

func (m *Model) handleLogChunk(msg logChunkMsg) (tea.Model, tea.Cmd) {
	if msg.reqID != m.logStreamReqID {
		return m, nil
	}
	if m.canvas.currentView == nil || m.canvas.currentView.Kind != engine.ViewLogAnomaly {
		m.stopLogStream()
		return m, nil
	}
	appended := false
	for _, chunk := range msg.chunks {
		if chunk.Line != "" {
			m.canvas.logRing.appendLine(chunk.Line)
			appended = true
		}
		if chunk.EOF && chunk.Err != nil {
			m.statusMsg = "Log stream warning: " + SanitizeInline(chunk.Err.Error())
		}
	}
	if appended {
		cloned := *m.canvas.currentView
		cloned.Narrative = m.canvas.logRing.text()
		if cloned.LogAnomalies != nil {
			laCopy := *cloned.LogAnomalies
			laCopy.TotalLines = len(m.canvas.logRing.lines)
			cloned.LogAnomalies = &laCopy
		}
		m.canvas.currentView = &cloned
		m.canvas.logVersion++
		m.canvas.invalidatePrepared()
		if m.canvas.logAutoScroll {
			m.canvas.scrollOffset = m.canvasMaxScrollOffset()
		}
	}
	if msg.closed {
		return m.handleLogStreamClosed(logStreamClosedMsg{reqID: msg.reqID})
	}
	return m, waitLogChunkCmd(msg.reqID, m.logStreamCh)
}

func (m *Model) handleLogStreamClosed(msg logStreamClosedMsg) (tea.Model, tea.Cmd) {
	if msg.reqID != m.logStreamReqID {
		return m, nil
	}
	m.logStreamCancel = nil
	m.logStreamCh = nil
	m.logFollowing = false
	if msg.err != nil {
		m.statusMsg = "Log stream ended: " + SanitizeInline(msg.err.Error())
	} else {
		m.statusMsg = "Log stream ended ('f' to follow again)"
	}
	return m, nil
}

func parseLogStreamCommand(raw, defaultNS string, active *engine.ResourceRef) (engine.LogStreamOptions, error) {
	fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(raw), ":"))
	var opts engine.LogStreamOptions
	ns := strings.TrimSpace(defaultNS)
	var targetTok string

	for i := 1; i < len(fields); i++ {
		f := fields[i]
		switch {
		case f == "-f" || f == "--follow":
			opts.Follow = true
		case f == "-p" || f == "--previous":
			opts.Previous = true
		case f == "--timestamps":
			opts.Timestamps = true
		case f == "--all-containers":
			opts.AllContainers = true
		case f == "-n" || f == "--namespace":
			if i+1 < len(fields) {
				ns = strings.TrimSpace(fields[i+1])
				i++
			}
		case strings.HasPrefix(f, "--namespace="):
			ns = strings.TrimSpace(strings.TrimPrefix(f, "--namespace="))
		case f == "-c" || f == "--container":
			if i+1 < len(fields) {
				opts.Container = strings.TrimSpace(fields[i+1])
				i++
			}
		case strings.HasPrefix(f, "--container="):
			opts.Container = strings.TrimSpace(strings.TrimPrefix(f, "--container="))
		case f == "--tail":
			if i+1 < len(fields) {
				if n, err := strconv.ParseInt(fields[i+1], 10, 64); err == nil && n > 0 {
					opts.TailLines = n
				}
				i++
			}
		case strings.HasPrefix(f, "--tail="):
			if n, err := strconv.ParseInt(strings.TrimPrefix(f, "--tail="), 10, 64); err == nil && n > 0 {
				opts.TailLines = n
			}
		case f == "--since":
			if i+1 < len(fields) {
				if d, err := time.ParseDuration(fields[i+1]); err == nil && d > 0 {
					opts.SinceSeconds = int64(d / time.Second)
				}
				i++
			}
		case strings.HasPrefix(f, "--since="):
			if d, err := time.ParseDuration(strings.TrimPrefix(f, "--since=")); err == nil && d > 0 {
				opts.SinceSeconds = int64(d / time.Second)
			}
		case !strings.HasPrefix(f, "-") && targetTok == "":
			targetTok = f
		}
	}

	if targetTok != "" {
		opts.Target = parseTargetTokenRef(targetTok, ns, "pods")
	} else if active != nil && strings.TrimSpace(active.Name) != "" {
		opts.Target = *active
		if opts.Target.Namespace == "" {
			opts.Target.Namespace = ns
		}
	} else {
		return opts, fmt.Errorf("logs requires a pod or workload target")
	}
	if opts.Target.Namespace == "" {
		opts.Target.Namespace = ns
	}
	return opts, nil
}

func parseTargetTokenRef(tok, defaultNS, defaultRes string) engine.ResourceRef {
	tok = strings.TrimSpace(tok)
	res := defaultRes
	name := tok
	if kindPart, namePart, ok := strings.Cut(tok, "/"); ok {
		res = normalizeTargetResourceKind(kindPart, defaultRes)
		name = strings.TrimSpace(namePart)
	}
	ref := engine.ResourceRef{
		Version:   "v1",
		Resource:  res,
		Namespace: strings.TrimSpace(defaultNS),
		Name:      name,
	}
	switch res {
	case "deployments", "statefulsets", "daemonsets", "replicasets":
		ref.Group = "apps"
	case "jobs", "cronjobs":
		ref.Group = "batch"
	}
	return ref
}

func normalizeTargetResourceKind(kind, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "po", "pod", "pods":
		return "pods"
	case "deploy", "deployment", "deployments", "dp":
		return "deployments"
	case "sts", "statefulset", "statefulsets":
		return "statefulsets"
	case "ds", "daemonset", "daemonsets":
		return "daemonsets"
	case "rs", "replicaset", "replicasets":
		return "replicasets"
	case "job", "jobs":
		return "jobs"
	case "cj", "cronjob", "cronjobs":
		return "cronjobs"
	case "svc", "service", "services":
		return "services"
	case "no", "node", "nodes":
		return "nodes"
	case "sec", "secret", "secrets":
		return "secrets"
	default:
		if k := strings.ToLower(strings.TrimSpace(kind)); k != "" {
			return k
		}
		return fallback
	}
}

func (m *Model) handleSecretDecodeAction() (tea.Model, tea.Cmd) {
	if m.disp == nil {
		return m, nil
	}
	target := m.snapshotActiveResource()
	if target == nil || !strings.EqualFold(strings.TrimSpace(target.Resource), "secrets") ||
		strings.TrimSpace(target.Namespace) == "" || strings.TrimSpace(target.Name) == "" {
		m.statusMsg = "Secret decode ('x') requires a selected Secret row"
		return m, nil
	}
	lsd, ok := m.disp.(engine.LocalSecretDecoder)
	if !ok || lsd == nil {
		m.statusMsg = "Local secret decode unavailable"
		return m, nil
	}
	if m.secretCancel != nil {
		m.secretCancel()
		m.secretCancel = nil
	}
	m.secretReqID++
	reqID := m.secretReqID
	reqCtx, cancel := context.WithTimeout(m.baseCtx, m.tier0Timeout)
	m.secretCancel = cancel
	m.statusMsg = fmt.Sprintf("Decoding Secret %s/%s locally...", SanitizeInline(target.Namespace), SanitizeInline(target.Name))
	return m, runSecretDecodeCmd(reqCtx, cancel, reqID, lsd, target.Namespace, target.Name)
}

func (m *Model) handleSecretDecodeDone(msg secretDecodeDoneMsg) (tea.Model, tea.Cmd) {
	if msg.reqID != m.secretReqID {
		if msg.decode != nil {
			msg.decode.Zero()
		}
		return m, nil
	}
	m.secretCancel = nil
	if msg.err != nil {
		if msg.decode != nil {
			msg.decode.Zero()
		}
		m.statusMsg = "Secret decode failed: " + SanitizeInline(msg.err.Error())
		return m, nil
	}
	if msg.decode == nil {
		m.statusMsg = "Secret decode returned empty payload"
		return m, nil
	}
	ttl := m.effectiveSecretIdleTTL()
	m.overlays.secret.idleTTL = ttl
	m.overlays.secret.Open(msg.decode, m.now())
	m.openOverlay(OverlaySecretDecode)
	m.secretIdleSeq++
	m.statusMsg = fmt.Sprintf("Local Secret %s open (masked; Space/r to reveal)", SanitizeInline(msg.decode.Ref.FQN()))
	return m, scheduleSecretIdleTickCmd(m.baseCtx, m.secretIdleSeq, ttl)
}

func (m *Model) handleSecretIdleTick(msg secretIdleTickMsg) (tea.Model, tea.Cmd) {
	if msg.seq != m.secretIdleSeq || m.overlays.kind != OverlaySecretDecode {
		return m, nil
	}
	now := m.now()
	if m.overlays.secret.ExpireIfIdle(now) {
		m.wipeAndCloseSecretOverlay("Local secret view auto-wiped (idle timeout)")
		return m, nil
	}
	ttl := m.effectiveSecretIdleTTL()
	rem := ttl - now.Sub(m.overlays.secret.lastActiveAt)
	if rem < 10*time.Millisecond {
		rem = 10 * time.Millisecond
	}
	m.secretIdleSeq++
	return m, scheduleSecretIdleTickCmd(m.baseCtx, m.secretIdleSeq, rem)
}

func (m *Model) selectedPodAndContainer() (*engine.ResourceRef, string) {
	if m.canvas.currentView != nil && m.canvas.currentView.Kind == engine.ViewDynamicTable &&
		ClassifyDynamicTable(m.canvas.currentView) == TableSubModeContainerList {
		filtered := m.canvas.ensureFilteredRows()
		if len(filtered) > 0 {
			row := filtered[clampIndex(m.canvas.cursor, len(filtered))]
			podRef := row.Ref
			if podRef == nil {
				podRef = m.canvas.currentView.Target
			}
			return cloneResourceRef(podRef), strings.TrimSpace(row.ID)
		}
	}
	return m.snapshotActiveResource(), ""
}

func (m *Model) handleExecShellAction() (tea.Model, tea.Cmd) {
	if m.aiStreaming {
		m.statusMsg = "AI stream active — press Ctrl-C to cancel first"
		return m, nil
	}
	podRef, container := m.selectedPodAndContainer()
	if podRef == nil || !strings.EqualFold(strings.TrimSpace(podRef.Resource), "pods") ||
		strings.TrimSpace(podRef.Namespace) == "" || strings.TrimSpace(podRef.Name) == "" {
		m.statusMsg = "Exec ('S') requires a selected Pod or Container row"
		return m, nil
	}
	return m.launchRemoteExec(engine.ExecRequest{
		Namespace: podRef.Namespace,
		Pod:       podRef.Name,
		Container: container,
		TTY:       true,
	})
}

func (m *Model) handleDebugPodAction() (tea.Model, tea.Cmd) {
	if m.aiStreaming {
		m.statusMsg = "AI stream active — press Ctrl-C to cancel first"
		return m, nil
	}
	podRef, container := m.selectedPodAndContainer()
	if podRef == nil || !strings.EqualFold(strings.TrimSpace(podRef.Resource), "pods") ||
		strings.TrimSpace(podRef.Namespace) == "" || strings.TrimSpace(podRef.Name) == "" {
		m.statusMsg = "Debug ('B') requires a selected Pod or Container row"
		return m, nil
	}
	return m.launchRemoteDebug(engine.DebugRequest{
		Namespace:       podRef.Namespace,
		Pod:             podRef.Name,
		TargetContainer: container,
		Image:           m.defaultDebugImage,
		Profile:         "restricted",
	})
}

func (m *Model) launchRemoteCommand(norm string) (tea.Model, tea.Cmd) {
	fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(norm), ":"))
	if len(fields) == 0 {
		return m, nil
	}
	verb := strings.ToLower(fields[0])
	defaultNS := ""
	if m.disp != nil {
		defaultNS = m.disp.Workspace().Namespace
	}
	activePod, activeContainer := m.selectedPodAndContainer()

	var (
		ns        = defaultNS
		targetTok string
		container string
		debugImg  = m.defaultDebugImage
		debugTgt  string
		debugProf = "restricted"
		cmdArgs   []string
	)
	for i := 1; i < len(fields); i++ {
		f := fields[i]
		if f == "--" {
			cmdArgs = append([]string(nil), fields[i+1:]...)
			break
		}
		switch {
		case f == "-n" || f == "--namespace":
			if i+1 < len(fields) {
				ns = strings.TrimSpace(fields[i+1])
				i++
			}
		case strings.HasPrefix(f, "--namespace="):
			ns = strings.TrimSpace(strings.TrimPrefix(f, "--namespace="))
		case f == "-c" || f == "--container":
			if i+1 < len(fields) {
				container = strings.TrimSpace(fields[i+1])
				i++
			}
		case strings.HasPrefix(f, "--container="):
			container = strings.TrimSpace(strings.TrimPrefix(f, "--container="))
		case f == "--image":
			if i+1 < len(fields) {
				debugImg = strings.TrimSpace(fields[i+1])
				i++
			}
		case strings.HasPrefix(f, "--image="):
			debugImg = strings.TrimSpace(strings.TrimPrefix(f, "--image="))
		case f == "--target":
			if i+1 < len(fields) {
				debugTgt = strings.TrimSpace(fields[i+1])
				i++
			}
		case strings.HasPrefix(f, "--target="):
			debugTgt = strings.TrimSpace(strings.TrimPrefix(f, "--target="))
		case f == "--profile":
			if i+1 < len(fields) {
				debugProf = strings.TrimSpace(fields[i+1])
				i++
			}
		case strings.HasPrefix(f, "--profile="):
			debugProf = strings.TrimSpace(strings.TrimPrefix(f, "--profile="))
		case !strings.HasPrefix(f, "-") && targetTok == "":
			targetTok = f
		}
	}

	var podRef engine.ResourceRef
	if targetTok != "" {
		podRef = parseTargetTokenRef(targetTok, ns, "pods")
	} else if activePod != nil && strings.EqualFold(activePod.Resource, "pods") {
		podRef = *activePod
		if podRef.Namespace == "" {
			podRef.Namespace = ns
		}
		if container == "" {
			container = activeContainer
		}
		if debugTgt == "" {
			debugTgt = activeContainer
		}
	}
	if podRef.Namespace == "" {
		podRef.Namespace = ns
	}
	if verb == "debug" {
		return m.launchRemoteDebug(engine.DebugRequest{
			Namespace:       podRef.Namespace,
			Pod:             podRef.Name,
			TargetContainer: debugTgt,
			Image:           debugImg,
			Profile:         debugProf,
			Command:         cmdArgs,
		})
	}
	return m.launchRemoteExec(engine.ExecRequest{
		Namespace:  podRef.Namespace,
		Pod:        podRef.Name,
		Container:  container,
		Command:    cmdArgs,
		TTY:        true,
		AttachOnly: verb == "attach",
	})
}

func (m *Model) launchRemoteExec(req engine.ExecRequest) (tea.Model, tea.Cmd) {
	prep, ok := m.disp.(RemoteSessionPreparer)
	if !ok || prep == nil {
		m.statusMsg = "Remote exec preparation unavailable"
		return m, nil
	}
	if m.remoteExecutor() == nil {
		m.statusMsg = "Remote executor unavailable"
		return m, nil
	}
	m.cancelRemotePrep()
	reqID := m.remotePrepReqID
	reqCtx, cancel := context.WithTimeout(m.baseCtx, m.tier0Timeout)
	m.remotePrepCancel = cancel
	m.statusMsg = fmt.Sprintf("Authorizing remote session %s/%s...", SanitizeInline(req.Namespace), SanitizeInline(req.Pod))
	return m, runPrepareRemoteExecCmd(reqCtx, cancel, reqID, prep, req)
}

func (m *Model) launchRemoteDebug(req engine.DebugRequest) (tea.Model, tea.Cmd) {
	prep, ok := m.disp.(RemoteSessionPreparer)
	if !ok || prep == nil {
		m.statusMsg = "Remote debug preparation unavailable"
		return m, nil
	}
	if m.remoteExecutor() == nil {
		m.statusMsg = "Remote executor unavailable"
		return m, nil
	}
	m.cancelRemotePrep()
	reqID := m.remotePrepReqID
	reqCtx, cancel := context.WithTimeout(m.baseCtx, m.tier0Timeout)
	m.remotePrepCancel = cancel
	m.statusMsg = fmt.Sprintf("Authorizing ephemeral debug %s/%s...", SanitizeInline(req.Namespace), SanitizeInline(req.Pod))
	return m, runPrepareRemoteDebugCmd(reqCtx, cancel, reqID, prep, req)
}

func (m *Model) cancelRemotePrep() {
	if m.remotePrepCancel != nil {
		m.remotePrepCancel()
		m.remotePrepCancel = nil
	}
	m.remotePrepReqID++
}

func (m *Model) handleRemoteExecPrepared(msg remoteExecPreparedMsg) (tea.Model, tea.Cmd) {
	if msg.reqID != m.remotePrepReqID {
		return m, nil
	}
	m.remotePrepCancel = nil
	if msg.err != nil {
		// Fail closed: NEVER suspend the TUI on policy/RBAC/capability/validation denial.
		m.statusMsg = "Remote session denied: " + SanitizeInline(msg.err.Error())
		return m, nil
	}
	exec := m.remoteExecutor()
	if exec == nil {
		m.statusMsg = "Remote executor unavailable"
		return m, nil
	}
	m.wipeAndCloseSecretOverlay("")
	m.stopLogStream()
	if msg.mode == RemoteExecModeDebug {
		m.statusMsg = fmt.Sprintf("Launching debug container on %s/%s...", SanitizeInline(msg.debugReq.Namespace), SanitizeInline(msg.debugReq.Pod))
		return m, NewRemoteDebugCmd(m.baseCtx, exec, msg.debugReq)
	}
	m.statusMsg = fmt.Sprintf("Connecting %s to %s/%s...", msg.mode, SanitizeInline(msg.execReq.Namespace), SanitizeInline(msg.execReq.Pod))
	return m, NewRemoteExecCmd(m.baseCtx, exec, msg.execReq)
}

func (m *Model) handleRemoteExecDone(msg RemoteExecDoneMsg) (tea.Model, tea.Cmd) {
	target := strings.TrimSpace(msg.Pod)
	if ns := strings.TrimSpace(msg.Namespace); ns != "" && target != "" {
		target = ns + "/" + target
	}
	switch {
	case msg.Err != nil:
		m.statusMsg = fmt.Sprintf("Remote %s ended: %s", msg.Mode, SanitizeInline(msg.Err.Error()))
	case msg.EphemeralName != "":
		m.statusMsg = fmt.Sprintf("Debug session %s (%s) exited", SanitizeInline(target), SanitizeInline(msg.EphemeralName))
	default:
		m.statusMsg = fmt.Sprintf("Remote %s %s exited", msg.Mode, SanitizeInline(target))
	}
	return m, m.armLiveRefreshCmd(false)
}

func (m *Model) handlePortForwardAction() (tea.Model, tea.Cmd) {
	if m.canvas.currentView != nil && m.canvas.currentView.Kind == engine.ViewDynamicTable &&
		ClassifyDynamicTable(m.canvas.currentView) == TableSubModePortForwardList {
		m.openPrefilledCommand("pf ", "Enter :pf <pod|svc>/<name> <local:remote> (127.0.0.1 loopback only)")
		return m, nil
	}
	target := m.snapshotActiveResource()
	if target != nil && strings.TrimSpace(target.Name) != "" {
		res := strings.ToLower(strings.TrimSpace(target.Resource))
		if res == "pods" || res == "services" {
			prefix := "pod"
			if res == "services" {
				prefix = "svc"
			}
			prefill := fmt.Sprintf("pf %s/%s ", prefix, target.Name)
			if ns := strings.TrimSpace(target.Namespace); ns != "" {
				prefill = fmt.Sprintf("pf %s/%s -n %s ", prefix, target.Name, ns)
			}
			m.openPrefilledCommand(prefill, "Enter <localPort:remotePort> (127.0.0.1 loopback only) and press Enter")
			return m, nil
		}
	}
	return m.dispatchColonCommand(":pf", engine.ActionShortcut)
}

func (m *Model) openPrefilledCommand(val, status string) {
	m.palette.cmdInput.SetValue(val)
	m.palette.cmdInput.CursorEnd()
	m.palette.cmdHistory.ResetBrowse()
	m.palette.resetNav()
	m.palette.snapshotCache(m.disp, m.canvas.currentView)
	m.setFocus(FocusCommand)
	if status != "" {
		m.statusMsg = status
	}
}

func (m *Model) handleDeleteResourceAction() (tea.Model, tea.Cmd) {
	if m.aiStreaming {
		m.statusMsg = "AI stream active — press Ctrl-C to cancel first"
		return m, nil
	}
	if m.canvas.currentView != nil && m.canvas.currentView.Kind == engine.ViewDynamicTable &&
		ClassifyDynamicTable(m.canvas.currentView) == TableSubModePortForwardList {
		filtered := m.canvas.ensureFilteredRows()
		if len(filtered) == 0 {
			return m, nil
		}
		row := filtered[clampIndex(m.canvas.cursor, len(filtered))]
		if id := strings.TrimSpace(row.ID); id != "" {
			cmdText := ":pf stop " + id
			return m.dispatchTier0(
				engine.Action{Kind: engine.ActionCLI, Input: cmdText, SessionID: m.sessionID},
				":pf",
				nil,
				false,
			)
		}
		return m, nil
	}
	target := m.snapshotActiveResource()
	if target == nil || strings.TrimSpace(target.Name) == "" ||
		(target.Resource == "namespaces" && strings.EqualFold(target.Name, "all")) {
		m.statusMsg = "Delete ('D') requires a selected resource"
		return m, nil
	}
	cmdText := formatTargetVerbCommand("delete", target)
	return m.dispatchTier0(
		engine.Action{Kind: engine.ActionCLI, Input: cmdText, Target: target, SessionID: m.sessionID},
		cmdText,
		target,
		true,
	)
}

func (m *Model) handleRolloutRestartAction() (tea.Model, tea.Cmd) {
	if m.aiStreaming {
		m.statusMsg = "AI stream active — press Ctrl-C to cancel first"
		return m, nil
	}
	target := m.snapshotActiveResource()
	if target == nil || strings.TrimSpace(target.Name) == "" {
		m.statusMsg = "Rollout restart ('R') requires a selected deployment, statefulset, or daemonset"
		return m, nil
	}
	switch strings.ToLower(strings.TrimSpace(target.Resource)) {
	case "deployments", "statefulsets", "daemonsets":
	default:
		m.statusMsg = "Rollout restart ('R') applies to deployments, statefulsets, or daemonsets"
		return m, nil
	}
	cmdText := formatTargetVerbCommand("restart", target)
	return m.dispatchTier0(
		engine.Action{Kind: engine.ActionCLI, Input: cmdText, Target: target, SessionID: m.sessionID},
		cmdText,
		target,
		true,
	)
}

func (m *Model) handleCordonNodeAction(cordon bool) (tea.Model, tea.Cmd) {
	if m.aiStreaming {
		m.statusMsg = "AI stream active — press Ctrl-C to cancel first"
		return m, nil
	}
	target := m.snapshotActiveResource()
	if target == nil || !strings.EqualFold(strings.TrimSpace(target.Resource), "nodes") || strings.TrimSpace(target.Name) == "" {
		m.statusMsg = "Cordon/Uncordon ('C'/'U') applies to selected nodes"
		return m, nil
	}
	verb := "uncordon"
	if cordon {
		verb = "cordon"
	}
	cmdText := fmt.Sprintf(":%s node/%s", verb, target.Name)
	return m.dispatchTier0(
		engine.Action{Kind: engine.ActionCLI, Input: cmdText, Target: target, SessionID: m.sessionID},
		cmdText,
		target,
		true,
	)
}

func (m *Model) handleTriggerCronJobAction() (tea.Model, tea.Cmd) {
	if m.aiStreaming {
		m.statusMsg = "AI stream active — press Ctrl-C to cancel first"
		return m, nil
	}
	target := m.snapshotActiveResource()
	if target == nil || !strings.EqualFold(strings.TrimSpace(target.Resource), "cronjobs") || strings.TrimSpace(target.Name) == "" {
		m.statusMsg = "Trigger ('T') applies to selected cronjobs"
		return m, nil
	}
	cmdText := formatTargetVerbCommand("trigger", target)
	return m.dispatchTier0(
		engine.Action{Kind: engine.ActionCLI, Input: cmdText, Target: target, SessionID: m.sessionID},
		cmdText,
		target,
		true,
	)
}

func formatTargetVerbCommand(verb string, target *engine.ResourceRef) string {
	res := strings.TrimSpace(target.Resource)
	name := strings.TrimSpace(target.Name)
	ns := strings.TrimSpace(target.Namespace)
	tok := name
	if res != "" {
		tok = res + "/" + name
	}
	if ns != "" {
		return fmt.Sprintf(":%s %s -n %s", verb, tok, ns)
	}
	return fmt.Sprintf(":%s %s", verb, tok)
}
