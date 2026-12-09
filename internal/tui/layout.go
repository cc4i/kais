package tui

import "github.com/cc4i/kais/kaiscore/pkg/engine"

// LayoutMetrics is the single pure geometry snapshot computed in NewModel/Update
// and consumed read-only by View(), mouse hit-testing, and SelectionController.
type LayoutMetrics struct {
	Width                 int
	Height                int
	HeaderHeight          int
	FooterHeight          int
	TopChromeLines        int
	BottomChromeLines     int
	BodyTopY              int
	BodyEndY              int
	BodyHeight            int
	SplitActive           bool
	DividerX              int // -1 when split inactive
	CanvasOuterW          int
	CanvasInnerW          int
	CanvasInnerH          int
	CanvasFramed          bool
	KopilotOuterW         int
	KopilotInnerW         int
	KopilotInnerH         int
	KopilotFramed         bool
	KopilotSessHeaderH    int
	KopilotChatH          int
	KopilotFramedComposer bool
	ChatInputW            int
	ChatInputH            int
	CommandInputW         int
	OverlayW              int
	OverlayH              int
	HeaderInfo            HeaderLayoutInfo
	HeaderLines           []string
}

type layoutCacheKey struct {
	width              int
	height             int
	drawerOpen         bool
	splitPct           int
	focus              FocusMode
	alertBannerVisible bool
	hasStartupNotice   bool
	hasChips           bool
	version            string
	redactionMode      engine.RedactionMode
	pathText           string
	theme              Theme
	clusterContext     string
	serverVersion      string
	policyMode         engine.PolicyMode
	kopilotModel       string
	routerModel        string
	activePortForwards int
}

func splitPctBoundsForWidth(width int) (minPct, maxPct int) {
	avail := max(width, 1)
	minPct = max(minSplitPct, (minSplitPaneCols*100+avail-1)/avail)
	maxPct = min(maxSplitPct, ((avail-1-minSplitPaneCols)*100)/avail)
	if minPct > maxPct {
		return minSplitPct, maxSplitPct
	}
	return minPct, maxPct
}

func effectiveSplitPctVal(splitPct int) int {
	if splitPct >= minSplitPct && splitPct <= maxSplitPct {
		return splitPct
	}
	return defaultSplitPct
}

func computeSplitWidthsPure(width int, drawerOpen bool, splitPct int) (leftW, divX, rightW int) {
	if !drawerOpen {
		return width, -1, 0
	}
	if width < splitMinWidth {
		return width, -1, width
	}
	rawLeft := (width * effectiveSplitPctVal(splitPct)) / 100
	maxLeft := max(width-1-minSplitPaneCols, minSplitPaneCols)
	leftW = min(max(rawLeft, minSplitPaneCols), maxLeft)
	divX = leftW
	rightW = max(width-leftW-1, 0)
	return leftW, divX, rightW
}

func kopilotLayoutMetrics(innerW, innerH int) (sessHeaderH, transH, taW, taH int, framedComposer bool) {
	framedComposer = innerW >= 20 && innerH >= 8
	composerTotalH := 1
	taH = 1
	switch {
	case framedComposer:
		taH = min(max(innerH/5, 1), 2)
		composerTotalH = taH + 3 // top border + taH input lines + bottom border + action bar
	case innerH >= 5:
		taH = 2
		composerTotalH = 3 // 2 input lines + 1 action bar
	}
	if innerH >= 6 {
		sessHeaderH = 1
	}
	transH = max(innerH-sessHeaderH-composerTotalH, 1)
	taW = max(innerW-1, 4)
	if framedComposer {
		taW = max(innerW-4, 4)
	}
	return sessHeaderH, transH, taW, taH, framedComposer
}

func computeLayoutMetrics(key layoutCacheKey, ws engine.WorkspaceState) LayoutMetrics {
	if key.width <= 0 || key.height <= 0 {
		return LayoutMetrics{Width: key.width, Height: key.height, DividerX: -1}
	}

	hl := buildHeaderSpec(ws, key.version, key.redactionMode, key.pathText, key.activePortForwards, key.theme, key.width, key.height)
	topCount := len(hl.lines)
	if key.alertBannerVisible {
		topCount++
	}
	if key.focus == FocusCommand || key.focus == FocusFilter {
		topCount++
	}
	if key.hasStartupNotice && key.height >= 6 {
		topCount++
	}

	bottomCount := 1
	if key.hasChips && key.height >= 8 {
		bottomCount++
	}

	bodyTop := topCount
	bodyEnd := max(key.height-bottomCount, bodyTop)
	bodyH := max(bodyEnd-bodyTop, 0)

	leftW, divX, rightW := computeSplitWidthsPure(key.width, key.drawerOpen, key.splitPct)
	splitActive := key.drawerOpen && key.width >= splitMinWidth

	canvasOuterW := leftW
	canvasFramed := canvasOuterW >= 12 && bodyH >= 5
	canvasInnerW := canvasOuterW
	canvasInnerH := bodyH
	if canvasFramed {
		canvasInnerW = max(canvasOuterW-2, 0)
		canvasInnerH = max(bodyH-2, 0)
	}

	kopOuterW := 0
	if key.drawerOpen {
		kopOuterW = rightW
	}
	kopFramed := kopOuterW >= 12 && bodyH >= 5
	kopInnerW := kopOuterW
	kopInnerH := bodyH
	if kopFramed {
		kopInnerW = max(kopOuterW-2, 0)
		kopInnerH = max(bodyH-2, 0)
	}

	var sessH, chatH, taW, taH int
	var framedComp bool
	if kopInnerW > 0 && kopInnerH > 0 {
		sessH, chatH, taW, taH, framedComp = kopilotLayoutMetrics(kopInnerW, kopInnerH)
	}

	return LayoutMetrics{
		Width:                 key.width,
		Height:                key.height,
		HeaderHeight:          len(hl.lines),
		FooterHeight:          bottomCount,
		TopChromeLines:        topCount,
		BottomChromeLines:     bottomCount,
		BodyTopY:              bodyTop,
		BodyEndY:              bodyEnd,
		BodyHeight:            bodyH,
		SplitActive:           splitActive,
		DividerX:              divX,
		CanvasOuterW:          canvasOuterW,
		CanvasInnerW:          canvasInnerW,
		CanvasInnerH:          canvasInnerH,
		CanvasFramed:          canvasFramed,
		KopilotOuterW:         kopOuterW,
		KopilotInnerW:         kopInnerW,
		KopilotInnerH:         kopInnerH,
		KopilotFramed:         kopFramed,
		KopilotSessHeaderH:    sessH,
		KopilotChatH:          chatH,
		KopilotFramedComposer: framedComp,
		ChatInputW:            taW,
		ChatInputH:            taH,
		CommandInputW:         max(key.width-2, 4),
		OverlayW:              key.width,
		OverlayH:              bodyH,
		HeaderInfo:            hl.layout,
		HeaderLines:           hl.lines,
	}
}

func (m *Model) makeLayoutCacheKey(ws engine.WorkspaceState) layoutCacheKey {
	return layoutCacheKey{
		width:              m.width,
		height:             m.height,
		drawerOpen:         m.drawerOpen,
		splitPct:           m.effectiveSplitPct(),
		focus:              m.focus,
		alertBannerVisible: m.isAlertEnrichBannerVisible(),
		hasStartupNotice:   m.startupNotice != "",
		hasChips:           len(m.activeChips()) > 0,
		version:            m.version,
		redactionMode:      m.redactionMode,
		pathText:           m.pathBreadcrumb(),
		theme:              m.theme,
		clusterContext:     ws.ClusterContext,
		serverVersion:      ws.ServerVersion,
		policyMode:         ws.PolicyMode,
		kopilotModel:       ws.ActiveKopilotModel,
		routerModel:        ws.ActiveRouterModel,
		activePortForwards: m.activePortForwards,
	}
}

// currentLayout returns the cached LayoutMetrics when inputs match or computes a stack-local
// pure LayoutMetrics without mutating Model (safe inside concurrent read-only View()).
func (m *Model) currentLayout(ws engine.WorkspaceState) LayoutMetrics {
	key := m.makeLayoutCacheKey(ws)
	if m.layoutValid && m.layoutKey == key {
		return m.layout
	}
	return computeLayoutMetrics(key, ws)
}
