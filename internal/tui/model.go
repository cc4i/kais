package tui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/orchestrator"
)

const (
	maxViewHistory     = 50
	drawerOpenMinWidth = 100
	splitMinWidth      = 60
	defaultSplitPct    = 62
	minSplitPct        = 25
	maxSplitPct        = 80
	minSplitPaneCols   = 24
	maxSeenNamespaces  = 128
	mouseWheelStep     = 3
)

// Compile-time check that *Model implements Bubble Tea v2 tea.Model.
var _ tea.Model = (*Model)(nil)

// ViewHistoryEntry preserves complete in-memory navigation state for instant Esc unwinding.
type ViewHistoryEntry struct {
	View           *engine.ViewSpec
	Cursor         int
	ScrollOffset   int
	OriginCmd      string
	OriginTarget   *engine.ResourceRef
	ActiveResource *engine.ResourceRef
}

// Options configures the Bubble Tea v2 root TUI Model.
type Options struct {
	Dispatcher            Dispatcher
	InitialView           string
	RedactionMode         engine.RedactionMode
	S1Label               string
	S2Label               string
	Version               string
	K9sSkinsDir           string
	ViewsDir              string
	StartupNotice         string
	Tier0Timeout          time.Duration
	AsyncEnrichment       bool
	EnrichTimeout         time.Duration
	AutoRefreshInterval   time.Duration
	BaseCtx               context.Context
	MouseEnabled          bool
	InitialSessionID      string
	InitialSessionHistory []engine.SessionMessage
	InitialSessionResumed bool
	Clipboard             ClipboardWriter
	Now                   func() time.Time
}

type pendingInvalidator interface {
	InvalidatePending(reason string)
}

// HeaderRect describes a clickable zero-based terminal coordinate span on a single header row.
type HeaderRect struct {
	X int
	Y int
	W int
}

func (r HeaderRect) contains(x, y int) bool {
	return r.W > 0 && y == r.Y && x >= r.X && x < r.X+r.W
}

// HeaderLayoutInfo exposes pure clickable top-bar hit regions for Context, Policy, Kopilot, and Router.
type HeaderLayoutInfo struct {
	Context    HeaderRect
	HasContext bool
	Policy     HeaderRect
	HasPolicy  bool
	Kopilot    HeaderRect
	HasKopilot bool
	Router     HeaderRect
	HasRouter  bool
}

type toolTraceStep struct {
	name string
	args string
	done bool
}

type chatEntry struct {
	id        string
	role      string
	content   string
	thoughts  string
	tools     []string
	toolSteps []toolTraceStep
	chips     []engine.ActionChip
}

// Model owns the Bubble Tea v2 application state, dual-lane async coordination,
// collision-free modal focus state machine, view history stack, and Kopilot drawer.
type Model struct {
	disp                Dispatcher
	baseCtx             context.Context
	initialView         string
	redactionMode       engine.RedactionMode
	s1Label             string
	s2Label             string
	version             string
	startupNotice       string
	tier0Timeout        time.Duration
	asyncEnrichment     bool
	enrichTimeout       time.Duration
	autoRefreshInterval time.Duration

	theme     Theme
	keyMap    KeyMap
	mdCache   *MarkdownCache
	clipboard ClipboardWriter
	nowFunc   func() time.Time

	width             int
	height            int
	drawerOpen        bool
	userToggledDrawer bool
	mouseEnabled      bool
	wrapLines         bool
	splitPct          int
	draggingDivider   bool

	selection     selectionState
	lastClickAt   time.Time
	lastClickX    int
	lastClickY    int
	lastClickPane SelectionPane
	clickStreak   int

	copyReqID         uint64
	copyCancel        context.CancelFunc
	copyPendingStatus string

	focus         FocusMode
	overlay       OverlayKind
	priorFocus    FocusMode
	overlayScroll int
	viewsDir      string
	columnsDraft  []engine.ColumnOption
	columnsCursor int

	currentView  *engine.ViewSpec
	viewHistory  []ViewHistoryEntry
	cursor       int
	scrollOffset int
	activeFilter string
	originCmd    string
	originTarget *engine.ResourceRef

	cmdInput         textinput.Model
	filterInput      textinput.Model
	chatInput        textarea.Model
	cmdHistory       CommandHistory
	paletteCursor    int
	paletteNavigated bool
	paletteCache     PaletteCacheData
	seenNamespaces   []string

	prevPolicyMode     engine.PolicyMode
	prevKopilotProfile string
	prevKopilotModel   string
	hasPolicyBaseline  bool
	hasKopilotBaseline bool

	chatEntries       []chatEntry
	chatScrollBack    int
	streamingThoughts string
	streamingText     string
	streamTools       []string
	streamToolSteps   []toolTraceStep

	runID              string
	sessionSeq         uint64
	sessionID          string
	hasSessionActivity bool
	sessionLoadReqID   uint64
	sessionLoadCancel  context.CancelFunc

	tier0ReqID   uint64
	tier0Loading bool
	tier0Cancel  context.CancelFunc

	aiReqID                uint64
	aiStreaming            bool
	aiCancel               context.CancelFunc
	aiCh                   <-chan tea.Msg
	confirmInFlight        bool
	confirmCancelRequested bool

	enrichReqID  uint64
	enrichGen    uint64
	enrichCancel context.CancelFunc
	enrichBanner string
	enrichSev    engine.Severity
	enrichMode   string

	livePaused  bool
	liveTickSeq uint64

	statusMsg string
}

// NewModel initializes a Bubble Tea v2 root Model configured with static dark styling,
// bounded 64 KiB SSH-safe composer limits, and collision-free k9s/Kopilot keybindings.
func NewModel(opts Options) *Model {
	baseCtx := opts.BaseCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	t0Timeout := opts.Tier0Timeout
	if t0Timeout <= 0 {
		t0Timeout = DefaultTier0Timeout
	}
	enTimeout := opts.EnrichTimeout
	if enTimeout <= 0 {
		enTimeout = DefaultEnrichTimeout
	}
	initView := strings.TrimSpace(opts.InitialView)
	if initView == "" {
		initView = ":po"
	}
	redMode := opts.RedactionMode
	if !redMode.Valid() {
		redMode = engine.RedactionSafeProjection
	}

	tiDark := textinput.DefaultDarkStyles()
	tiDark.Cursor.Blink = false

	cmdIn := textinput.New()
	cmdIn.Prompt = ":"
	cmdIn.Placeholder = "po, no, deploy, ctx, ns <name>, dash sre|compute|topo|net, topo <target>"
	cmdIn.CharLimit = MaxInputPasteBytes
	cmdIn.SetStyles(tiDark)

	fltIn := textinput.New()
	fltIn.Prompt = "/"
	fltIn.Placeholder = "filter table..."
	fltIn.CharLimit = MaxInputPasteBytes
	fltIn.SetStyles(tiDark)

	pal := DefaultTheme().Palette()
	taDark := textarea.DefaultDarkStyles()
	taDark.Cursor.Blink = false
	cardBg := lipgloss.Color(pal.CardBg)
	surfBg := lipgloss.Color(pal.SurfaceBg)
	taDark.Focused.Base = lipgloss.NewStyle().Background(cardBg)
	taDark.Focused.Text = lipgloss.NewStyle().Foreground(lipgloss.Color("#f8fafc")).Background(cardBg)
	taDark.Focused.CursorLine = lipgloss.NewStyle().Foreground(lipgloss.Color("#f8fafc")).Background(cardBg)
	taDark.Focused.Placeholder = lipgloss.NewStyle().Foreground(lipgloss.Color("#94a3b8")).Background(cardBg)
	taDark.Focused.EndOfBuffer = lipgloss.NewStyle().Background(cardBg)
	taDark.Focused.Prompt = lipgloss.NewStyle().Foreground(lipgloss.Color("#38bdf8")).Background(cardBg)
	taDark.Blurred.Base = lipgloss.NewStyle().Background(surfBg)
	taDark.Blurred.Text = lipgloss.NewStyle().Foreground(lipgloss.Color("#cbd5e1")).Background(surfBg)
	taDark.Blurred.CursorLine = lipgloss.NewStyle().Foreground(lipgloss.Color("#cbd5e1")).Background(surfBg)
	taDark.Blurred.Placeholder = lipgloss.NewStyle().Foreground(lipgloss.Color("#94a3b8")).Background(surfBg)
	taDark.Blurred.EndOfBuffer = lipgloss.NewStyle().Background(surfBg)
	taDark.Blurred.Prompt = lipgloss.NewStyle().Foreground(lipgloss.Color("#64748b")).Background(surfBg)

	ta := textarea.New()
	ta.Placeholder = "Ask Kopilot about pods, errors, diffs..."
	ta.Prompt = "› "
	ta.ShowLineNumbers = false
	ta.CharLimit = MaxChatPasteBytes
	ta.MaxHeight = 0
	ta.KeyMap.InsertNewline = key.NewBinding(
		key.WithKeys("shift+enter", "alt+enter", "ctrl+j"),
		key.WithHelp("shift+enter", "insert newline"),
	)
	ta.KeyMap.Paste.SetEnabled(false)
	ta.SetStyles(taDark)

	runID := newSessionRunID()
	s1 := nonEmpty(SanitizeInline(opts.S1Label), "off")
	s2 := nonEmpty(SanitizeInline(opts.S2Label), "unconfigured")
	var initPolicy engine.PolicyMode
	var initKP string
	initKM := s2
	var hasPol bool
	hasKop := s2 != ""
	if opts.Dispatcher != nil {
		ws := opts.Dispatcher.Workspace()
		if ws.PolicyMode != "" {
			initPolicy = ws.PolicyMode
			hasPol = true
		}
		if ws.ActiveKopilotProfile != "" {
			initKP = SanitizeInline(ws.ActiveKopilotProfile)
			hasKop = true
		}
		if ws.ActiveKopilotModel != "" {
			initKM = SanitizeInline(ws.ActiveKopilotModel)
			hasKop = true
		}
	}

	clip := opts.Clipboard
	if clip == nil {
		clip = NewSystemClipboard()
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	m := &Model{
		disp:                opts.Dispatcher,
		baseCtx:             baseCtx,
		initialView:         initView,
		redactionMode:       redMode,
		s1Label:             s1,
		s2Label:             s2,
		version:             nonEmpty(SanitizeInline(opts.Version), DefaultVersion),
		startupNotice:       SanitizeInline(opts.StartupNotice),
		tier0Timeout:        t0Timeout,
		asyncEnrichment:     opts.AsyncEnrichment,
		enrichTimeout:       enTimeout,
		autoRefreshInterval: opts.AutoRefreshInterval,
		mouseEnabled:        opts.MouseEnabled,
		viewsDir:            SanitizeInline(opts.ViewsDir),
		wrapLines:           true,
		splitPct:            defaultSplitPct,
		theme:               LoadTheme(opts.K9sSkinsDir),
		keyMap:              DefaultKeyMap(),
		mdCache:             NewMarkdownCache(),
		clipboard:           clip,
		nowFunc:             nowFn,
		focus:               FocusCanvas,
		priorFocus:          FocusCanvas,
		cmdInput:            cmdIn,
		filterInput:         fltIn,
		chatInput:           ta,
		runID:               runID,
		sessionSeq:          1,
		sessionID:           formatSessionID(opts.Dispatcher, runID, 1),
		prevPolicyMode:      initPolicy,
		prevKopilotProfile:  initKP,
		prevKopilotModel:    initKM,
		hasPolicyBaseline:   hasPol,
		hasKopilotBaseline:  hasKop,
	}
	if initSID := strings.TrimSpace(opts.InitialSessionID); initSID != "" {
		m.sessionID = initSID
		m.hydrateSessionEntries(initSID, opts.InitialSessionHistory, opts.InitialSessionResumed)
		if opts.InitialSessionResumed || len(opts.InitialSessionHistory) > 0 {
			m.hasSessionActivity = true
		}
	}
	return m
}

var sessionRunCounter atomic.Uint64

func newSessionRunID() string {
	seq := sessionRunCounter.Add(1)
	var rnd [3]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return fmt.Sprintf("r%x-%d", time.Now().UnixNano(), seq)
	}
	return fmt.Sprintf("%s-%d", hex.EncodeToString(rnd[:]), seq)
}

func formatSessionID(disp Dispatcher, runID string, seq uint64) string {
	ctxName := "default"
	if disp != nil {
		if c := strings.TrimSpace(disp.Workspace().ClusterContext); c != "" {
			ctxName = engine.SanitizeSessionIDSegment(SanitizeInline(c), 64)
		}
	}
	if runID == "" {
		return fmt.Sprintf("tui-%s-%d", ctxName, seq)
	}
	return fmt.Sprintf("tui-%s-%s-%d", ctxName, engine.SanitizeSessionIDSegment(runID, 32), seq)
}

func (m *Model) rotateSessionID() {
	m.sessionSeq++
	m.sessionID = formatSessionID(m.disp, m.runID, m.sessionSeq)
	m.hasSessionActivity = false
	if len(m.chatEntries) > 0 {
		m.appendChatEntry(chatEntry{
			id:      fmt.Sprintf("divider-%d", m.sessionSeq),
			role:    "divider",
			content: fmt.Sprintf("── New Kopilot session (%s) ──", SanitizeInline(m.sessionID)),
		})
	}
}

// ResumableSessionID returns the active Kopilot session ID when at least one Kopilot turn
// executed or an existing persisted session was resumed during this TUI run; otherwise "".
func (m *Model) ResumableSessionID() string {
	if !m.hasSessionActivity {
		return ""
	}
	return strings.TrimSpace(m.sessionID)
}

func (m *Model) hydrateSessionEntries(sessionID string, history []engine.SessionMessage, resumed bool) {
	for i, hm := range history {
		role := "assistant"
		switch strings.ToLower(strings.TrimSpace(hm.Role)) {
		case "user":
			role = "user"
		case "summary":
			role = "summary"
		}
		var tools []string
		var steps []toolTraceStep
		for _, tn := range hm.Tools {
			if clean := SanitizeInline(tn); clean != "" {
				tools = append(tools, clean)
				steps = append(steps, toolTraceStep{name: clean, done: true})
			}
		}
		m.appendChatEntry(chatEntry{
			id:        fmt.Sprintf("hist-%s-%d", SanitizeInline(sessionID), i),
			role:      role,
			content:   hm.Content,
			tools:     tools,
			toolSteps: steps,
		})
	}
	label := fmt.Sprintf("── Started Kopilot session (%s) ──", SanitizeInline(sessionID))
	if resumed || len(history) > 0 {
		label = fmt.Sprintf("── Resumed Kopilot session (%s) ──", SanitizeInline(sessionID))
	}
	m.sessionSeq++
	m.appendChatEntry(chatEntry{
		id:      fmt.Sprintf("divider-%d", m.sessionSeq),
		role:    "divider",
		content: label,
	})
}

func (m *Model) invalidatePendingConfirmations(reason string) {
	m.scrubPendingConfirmations()
	if inv, ok := m.disp.(pendingInvalidator); ok && inv != nil {
		inv.InvalidatePending(reason)
	}
}

func (m *Model) cancelSessionLoad() {
	if m.sessionLoadCancel != nil {
		m.sessionLoadCancel()
		m.sessionLoadCancel = nil
	}
	m.sessionLoadReqID++
}

func (m *Model) switchToSession(rawID string) (tea.Model, tea.Cmd) {
	if m.aiStreaming {
		m.statusMsg = "AI stream active — press Ctrl-C to cancel first"
		return m, nil
	}
	sid := strings.TrimSpace(rawID)
	if err := engine.ValidateSessionID(sid); err != nil {
		m.statusMsg = "Invalid session ID: " + SanitizeInline(err.Error())
		return m, nil
	}
	m.cancelSessionLoad()
	m.invalidatePendingConfirmations("session-switched")
	m.sessionID = sid

	if cat, ok := m.disp.(engine.SessionCatalogProvider); ok && cat != nil {
		reqID := m.sessionLoadReqID
		reqCtx, cancel := context.WithTimeout(m.baseCtx, m.tier0Timeout)
		m.sessionLoadCancel = cancel
		m.statusMsg = fmt.Sprintf("Loading Kopilot session %s...", SanitizeInline(sid))
		return m, loadSessionHistoryCmd(reqCtx, cancel, reqID, cat, sid)
	}
	m.applyLoadedSessionHistory(sid, nil, false)
	return m, nil
}

func (m *Model) handleSessionHistoryLoaded(msg sessionHistoryLoadedMsg) (tea.Model, tea.Cmd) {
	if msg.reqID != m.sessionLoadReqID {
		return m, nil
	}
	m.sessionLoadCancel = nil
	if m.aiStreaming {
		return m, nil
	}
	if msg.err != nil {
		m.statusMsg = "Session load error: " + SanitizeInline(msg.err.Error())
		return m, nil
	}
	m.applyLoadedSessionHistory(msg.sessionID, msg.messages, msg.existed)
	return m, nil
}

func (m *Model) applyLoadedSessionHistory(sessionID string, history []engine.SessionMessage, existed bool) {
	m.clearSelection()
	m.resetClickStreak()
	m.sessionID = sessionID
	m.chatEntries = nil
	m.chatScrollBack = 0
	m.hydrateSessionEntries(sessionID, history, existed)
	m.hasSessionActivity = existed || len(history) > 0
	if existed || len(history) > 0 {
		m.statusMsg = fmt.Sprintf("Resumed Kopilot session %s", SanitizeInline(sessionID))
	} else {
		m.statusMsg = fmt.Sprintf("Started Kopilot session %s", SanitizeInline(sessionID))
	}
	if m.currentView != nil && ClassifyDynamicTable(m.currentView) == TableSubModeSessionList {
		cloned := *m.currentView
		rows := make([]engine.TableRow, len(m.currentView.Rows))
		for i, r := range m.currentView.Rows {
			rc := r
			rc.Cells = slices.Clone(r.Cells)
			if len(rc.Cells) > 0 {
				if rc.ID == sessionID {
					rc.Cells[0] = "*"
				} else {
					rc.Cells[0] = ""
				}
			}
			rows[i] = rc
		}
		cloned.Rows = rows
		m.currentView = &cloned
	}
}

// Focus returns the current FocusMode.
func (m *Model) Focus() FocusMode { return m.focus }

// Overlay returns the currently active OverlayKind.
func (m *Model) Overlay() OverlayKind { return m.overlay }

// SessionID returns the active per-context Kopilot SessionID.
func (m *Model) SessionID() string { return m.sessionID }

// DrawerOpen reports whether the Kopilot side drawer is currently visible.
func (m *Model) DrawerOpen() bool { return m.drawerOpen }

// ActiveView returns the current left-canvas ViewSpec (or nil when unset).
func (m *Model) ActiveView() *engine.ViewSpec { return m.currentView }

// HistoryLen returns the number of snapshots stored on the bounded Esc ViewHistory stack.
func (m *Model) HistoryLen() int { return len(m.viewHistory) }

// AIStreaming reports whether an async AI turn or deep chip request is active.
func (m *Model) AIStreaming() bool { return m.aiStreaming }

// Tier0Loading reports whether a synchronous-timeout Tier-0 RPC command is in flight.
func (m *Model) Tier0Loading() bool { return m.tier0Loading }

// AsyncEnrichmentEnabled reports whether background System-1 enrichment is active.
func (m *Model) AsyncEnrichmentEnabled() bool { return m.asyncEnrichment }

// ActiveFilter returns the active live table filter text.
func (m *Model) ActiveFilter() string { return m.activeFilter }

// ChatDraft returns the current unsent text in the Kopilot textarea composer.
func (m *Model) ChatDraft() string { return m.chatInput.Value() }

// StatusMessage returns the latest footer status or flash hint message.
func (m *Model) StatusMessage() string { return m.statusMsg }

// Init launches the initial Tier-0 view (default ":po" or overridden ":ctx").
func (m *Model) Init() tea.Cmd {
	if m.disp == nil {
		return nil
	}
	_, cmd := m.dispatchTier0(
		engine.Action{Kind: engine.ActionCLI, Input: m.initialView},
		m.initialView,
		nil,
		false,
	)
	return cmd
}

// Update handles terminal resizing, SSH bracketed pastes, dual-lane async results, and keys.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if msg.Width != m.width || msg.Height != m.height {
			m.draggingDivider = false
			m.clearSelection()
			m.resetClickStreak()
		}
		m.width = msg.Width
		m.height = msg.Height
		if !m.userToggledDrawer && msg.Width > 0 {
			m.drawerOpen = msg.Width >= drawerOpenMinWidth
		}
		m.syncChatInputDimensions()
		m.clampAllScrollOffsets()
		return m, nil

	case tea.BlurMsg:
		m.draggingDivider = false
		if m.selection.dragging {
			m.selection.dragging = false
			if !m.selection.hasRange {
				m.clearSelection()
			}
		}
		return m, nil

	case tea.MouseWheelMsg:
		return m.handleMouseWheel(msg)

	case tea.MouseClickMsg:
		return m.handleMouseClick(msg)

	case tea.MouseMotionMsg:
		return m.handleMouseMotion(msg)

	case tea.MouseReleaseMsg:
		return m.handleMouseRelease(msg)

	case clipboardDoneMsg:
		return m.handleClipboardDone(msg)

	case tier0DoneMsg:
		return m.handleTier0Done(msg)

	case aiDeltaMsg:
		return m.handleAIDelta(msg)

	case aiDoneMsg:
		return m.handleAIDone(msg)

	case aiClosedMsg:
		return m.handleAIClosed(msg)

	case enrichDoneMsg:
		return m.handleEnrichDone(msg)

	case liveTickMsg:
		return m.handleLiveTick(msg)

	case sessionHistoryLoadedMsg:
		return m.handleSessionHistoryLoaded(msg)

	case tea.PasteMsg:
		return m.handlePaste(msg)

	case tea.KeyPressMsg:
		return m.handleKeyPress(msg)
	}

	return m, nil
}

func (m *Model) handleTier0Done(msg tier0DoneMsg) (tea.Model, tea.Cmd) {
	if msg.reqID != m.tier0ReqID {
		return m, nil
	}
	m.tier0Loading = false
	m.tier0Cancel = nil

	clusterChanged := m.disp != nil && m.disp.Workspace().ClusterContext != msg.prevCluster
	if clusterChanged {
		m.onClusterSwitched()
		msg.pushHistory = false
	}

	if msg.isLiveRefresh && !clusterChanged && m.selection.active() && m.selection.pane == SelectionPaneCanvas {
		if m.autoRefreshInterval > 0 && !m.livePaused && m.isLiveDashView() {
			m.liveTickSeq++
			return m, scheduleLiveTickCmd(m.liveTickSeq, m.autoRefreshInterval)
		}
		return m, nil
	}

	if msg.err != nil {
		switch {
		case errors.Is(msg.err, context.DeadlineExceeded):
			m.statusMsg = fmt.Sprintf("Tier-0 %q timed out (%v)", SanitizeInline(msg.originCmd), m.tier0Timeout)
		case errors.Is(msg.err, context.Canceled):
			m.statusMsg = "Tier-0 request cancelled"
		default:
			m.statusMsg = "Error: " + SanitizeInline(msg.err.Error())
		}
		return m, nil
	}

	if m.disp != nil {
		m.reconcileWorkspaceState(m.disp.Workspace(), clusterChanged)
	}
	if msg.view != nil {
		m.applyView(msg.view, msg.pushHistory, msg.originCmd, msg.originTarget)
		m.statusMsg = SanitizeInline(msg.view.Title)
	}
	var cmds []tea.Cmd
	curCluster := ""
	if m.disp != nil {
		curCluster = m.disp.Workspace().ClusterContext
	}
	if ec := m.startEnrich(msg.view, curCluster); ec != nil {
		cmds = append(cmds, ec)
	}
	if m.autoRefreshInterval > 0 && !m.livePaused && m.isLiveDashView() {
		m.liveTickSeq++
		if tc := scheduleLiveTickCmd(m.liveTickSeq, m.autoRefreshInterval); tc != nil {
			cmds = append(cmds, tc)
		}
	}
	switch len(cmds) {
	case 0:
		return m, nil
	case 1:
		return m, cmds[0]
	default:
		return m, tea.Batch(cmds...)
	}
}

func (m *Model) cancelEnrich() {
	if m.enrichCancel != nil {
		m.enrichCancel()
		m.enrichCancel = nil
	}
	m.enrichReqID++
}

func (m *Model) clearEnrichState() {
	m.cancelEnrich()
	m.enrichGen++
	m.enrichBanner = ""
	m.enrichSev = ""
	m.enrichMode = ""
}

func (m *Model) startEnrich(view *engine.ViewSpec, prevCluster string) tea.Cmd {
	if !m.asyncEnrichment || m.disp == nil || view == nil {
		return nil
	}
	m.cancelEnrich()
	m.enrichReqID++
	reqID := m.enrichReqID
	gen := m.enrichGen
	reqCtx, cancel := context.WithTimeout(m.baseCtx, m.enrichTimeout)
	m.enrichCancel = cancel
	return runEnrichCmd(reqCtx, cancel, reqID, gen, m.disp, view, prevCluster)
}

func (m *Model) handleEnrichDone(msg enrichDoneMsg) (tea.Model, tea.Cmd) {
	if msg.reqID != m.enrichReqID || msg.gen != m.enrichGen {
		return m, nil
	}
	m.enrichCancel = nil
	if msg.err != nil || msg.result == nil || m.currentView == nil {
		return m, nil
	}
	curCluster := ""
	if m.disp != nil {
		curCluster = m.disp.Workspace().ClusterContext
	}
	if curCluster != msg.prevCluster || (msg.result.ClusterContext != "" && msg.result.ClusterContext != curCluster) {
		return m, nil
	}
	if b := strings.TrimSpace(SanitizeInline(msg.result.Banner)); b != "" {
		m.enrichBanner = b
		m.enrichSev = msg.result.Severity
	}
	if rm := strings.TrimSpace(SanitizeInline(msg.result.RouterMode)); rm != "" {
		m.enrichMode = rm
	}
	if len(msg.result.Chips) > 0 {
		cloned := *m.currentView
		cloned.Chips = mergeEnrichedChips(m.currentView.Chips, msg.result.Chips)
		m.currentView = &cloned
	}
	return m, nil
}

func mergeEnrichedChips(existing, enriched []engine.ActionChip) []engine.ActionChip {
	seen := make(map[string]struct{}, len(existing)+len(enriched))
	out := make([]engine.ActionChip, 0, 4)
	add := func(c engine.ActionChip) {
		if len(out) >= 4 {
			return
		}
		key := strings.ToLower(strings.TrimSpace(c.Command))
		if key == "" {
			key = strings.ToLower(strings.TrimSpace(c.Label))
		}
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		c.Hotkey = fmt.Sprintf("%d", len(out)+1)
		out = append(out, c)
	}
	if hasAuditUndoChips(existing) {
		for _, c := range existing {
			add(c)
		}
		for _, c := range enriched {
			add(c)
		}
		return out
	}
	for _, c := range enriched {
		add(c)
	}
	for _, c := range existing {
		add(c)
	}
	return out
}

func hasAuditUndoChips(chips []engine.ActionChip) bool {
	for _, c := range chips {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(c.Command)), ":undo ") {
			return true
		}
	}
	return false
}

func isLiveDashCmd(cmd string) bool {
	norm := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(cmd), ":"))
	return norm == "dash" || strings.HasPrefix(norm, "dash ") || norm == "dashboard" || strings.HasPrefix(norm, "dashboard ")
}

func (m *Model) isLiveDashView() bool {
	return m.currentView != nil && m.currentView.Cockpit != nil && isLiveDashCmd(m.originCmd)
}

func (m *Model) handleToggleLive() (tea.Model, tea.Cmd) {
	if !m.isLiveDashView() {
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
	if msg.seq != m.liveTickSeq || m.livePaused || !m.isLiveDashView() || m.autoRefreshInterval <= 0 {
		return m, nil
	}
	if m.aiStreaming || m.tier0Loading || m.focus == FocusCommand || m.focus == FocusFilter || m.overlay != OverlayNone ||
		(m.selection.active() && m.selection.pane == SelectionPaneCanvas) {
		m.liveTickSeq++
		return m, scheduleLiveTickCmd(m.liveTickSeq, m.autoRefreshInterval)
	}
	return m.handleRefreshWithLive(true)
}

func (m *Model) handleAIDelta(msg aiDeltaMsg) (tea.Model, tea.Cmd) {
	if msg.reqID != m.aiReqID {
		return m, nil
	}
	pin := m.beginKopilotPin()
	defer m.endKopilotPin(pin)
	if msg.delta.Thought != "" {
		m.streamingThoughts += msg.delta.Thought
	}
	if tool := SanitizeInline(msg.delta.ToolName); tool != "" {
		if !slices.Contains(m.streamTools, tool) {
			m.streamTools = append(m.streamTools, tool)
		}
		m.recordStreamToolDelta(tool, SanitizeInline(msg.delta.ToolArgs), msg.delta.ToolDone)
	} else if msg.delta.ToolDone {
		m.markLatestToolDone()
	}
	if msg.delta.Text != "" {
		m.streamingText += msg.delta.Text
	}
	if status := strings.TrimSpace(SanitizeInline(msg.delta.Status)); status != "" {
		m.statusMsg = status
	}
	return m, waitAIMsg(msg.reqID, m.aiCh)
}

func (m *Model) recordStreamToolDelta(tool, args string, done bool) {
	if done {
		for i := len(m.streamToolSteps) - 1; i >= 0; i-- {
			if m.streamToolSteps[i].name == tool {
				m.streamToolSteps[i].done = true
				if args != "" && m.streamToolSteps[i].args == "" {
					m.streamToolSteps[i].args = args
				}
				return
			}
		}
		m.streamToolSteps = append(m.streamToolSteps, toolTraceStep{name: tool, args: args, done: true})
		return
	}
	for i := len(m.streamToolSteps) - 1; i >= 0; i-- {
		if m.streamToolSteps[i].name == tool && !m.streamToolSteps[i].done {
			if args != "" && m.streamToolSteps[i].args == "" {
				m.streamToolSteps[i].args = args
			}
			return
		}
	}
	m.streamToolSteps = append(m.streamToolSteps, toolTraceStep{name: tool, args: args, done: false})
}

func (m *Model) markLatestToolDone() {
	for i := len(m.streamToolSteps) - 1; i >= 0; i-- {
		if !m.streamToolSteps[i].done {
			m.streamToolSteps[i].done = true
			return
		}
	}
}

func (m *Model) handleAIDone(msg aiDoneMsg) (tea.Model, tea.Cmd) {
	if msg.reqID != m.aiReqID {
		return m, nil
	}
	pin := m.beginKopilotPin()
	defer m.endKopilotPin(pin)
	wasConfirm := m.confirmInFlight
	m.confirmInFlight = false
	m.confirmCancelRequested = false
	m.aiStreaming = false
	m.aiCancel = nil
	m.aiCh = nil
	if wasConfirm {
		m.scrubPendingConfirmations()
	}

	clusterChanged := m.disp != nil && m.disp.Workspace().ClusterContext != msg.prevCluster
	if clusterChanged {
		m.onClusterSwitched()
	}
	if m.disp != nil {
		m.reconcileWorkspaceState(m.disp.Workspace(), clusterChanged)
	}

	tools := append([]string(nil), m.streamTools...)
	steps := append([]toolTraceStep(nil), m.streamToolSteps...)
	thoughts := strings.TrimSpace(m.streamingThoughts)
	partial := m.streamingText
	m.streamingThoughts = ""
	m.streamingText = ""
	m.streamTools = nil
	m.streamToolSteps = nil

	if msg.err != nil {
		var notCfg *orchestrator.AINotConfiguredError
		switch {
		case errors.As(msg.err, &notCfg):
			m.appendChatEntry(chatEntry{
				id:      fmt.Sprintf("turn-%d-err", msg.reqID),
				role:    "system",
				content: notCfg.Error(),
			})
			m.statusMsg = "Kopilot unconfigured (use Tier-0 commands)"
		case errors.Is(msg.err, context.Canceled):
			if wasConfirm {
				m.statusMsg = "Patch confirmation cancelled"
			} else {
				m.statusMsg = "AI stream cancelled"
			}
		default:
			errMsg := SanitizeInline(msg.err.Error())
			if partial != "" {
				errMsg = partial + "\n\nError: " + errMsg
			}
			m.appendChatEntry(chatEntry{
				id:        fmt.Sprintf("turn-%d-err", msg.reqID),
				role:      "system",
				content:   errMsg,
				thoughts:  thoughts,
				tools:     tools,
				toolSteps: steps,
			})
			m.statusMsg = "AI Error: " + SanitizeInline(msg.err.Error())
		}
		if clusterChanged {
			m.clearStaleCanvas()
		}
		return m, nil
	}

	for i := range steps {
		steps[i].done = true
	}

	narrative := partial
	var chips []engine.ActionChip
	var sanitizedWarnings []string
	if msg.view != nil {
		if strings.TrimSpace(msg.view.Narrative) != "" {
			narrative = msg.view.Narrative
		}
		chips = append([]engine.ActionChip(nil), msg.view.Chips...)
		for _, w := range msg.view.Warnings {
			if clean := SanitizeInline(w); clean != "" {
				sanitizedWarnings = append(sanitizedWarnings, clean)
			}
		}
	}
	if narrative != "" || thoughts != "" || len(tools) > 0 || len(steps) > 0 || len(chips) > 0 {
		m.appendChatEntry(chatEntry{
			id:        fmt.Sprintf("turn-%d", msg.reqID),
			role:      "assistant",
			content:   narrative,
			thoughts:  thoughts,
			tools:     tools,
			toolSteps: steps,
			chips:     chips,
		})
	}
	var warnNotice string
	if len(sanitizedWarnings) > 0 {
		warnNotice = "Warning: " + strings.Join(sanitizedWarnings, "; ")
		m.appendChatEntry(chatEntry{
			id:      fmt.Sprintf("turn-%d-warn", msg.reqID),
			role:    "system",
			content: warnNotice,
		})
	}

	shouldApply := msg.view != nil &&
		!isNarrativeOnlyAIView(msg.view) &&
		(msg.view.AutoSwitchCanvas || msg.view.Kind == engine.ViewDiffConfirmation || msg.view.PendingConfirmation != nil)
	if !shouldApply {
		if clusterChanged {
			m.clearStaleCanvas()
		}
		if len(chips) > 0 && m.currentView != nil {
			cloned := *m.currentView
			cloned.Chips = mergeEnrichedChips(m.currentView.Chips, chips)
			m.currentView = &cloned
		}
		if warnNotice != "" {
			m.statusMsg = warnNotice
		} else {
			m.statusMsg = "Kopilot updated"
		}
		return m, nil
	}

	pushHistory := !clusterChanged && !wasConfirm
	m.applyView(msg.view, pushHistory, "", nil)
	if wasConfirm && msg.view.Kind == engine.ViewDiffConfirmation {
		m.scrollOffset = 0
	}
	if msg.view.Kind == engine.ViewDiffConfirmation && msg.view.PendingConfirmation != nil {
		if m.overlay == OverlayNone {
			m.setFocus(FocusCanvas)
		} else {
			m.priorFocus = FocusCanvas
		}
	}
	if warnNotice != "" {
		m.statusMsg = warnNotice
	} else {
		m.statusMsg = SanitizeInline(msg.view.Title)
	}
	return m, nil
}

func (m *Model) handleAIClosed(msg aiClosedMsg) (tea.Model, tea.Cmd) {
	if msg.reqID != m.aiReqID {
		return m, nil
	}
	pin := m.beginKopilotPin()
	defer m.endKopilotPin(pin)
	wasConfirm := m.confirmInFlight
	m.confirmInFlight = false
	m.confirmCancelRequested = false
	if wasConfirm {
		m.scrubPendingConfirmations()
	}
	if m.aiStreaming {
		m.aiStreaming = false
		m.aiCancel = nil
		m.aiCh = nil
		if m.streamingText != "" || m.streamingThoughts != "" || len(m.streamToolSteps) > 0 {
			m.appendChatEntry(chatEntry{
				id:        fmt.Sprintf("turn-%d-closed", msg.reqID),
				role:      "assistant",
				content:   m.streamingText,
				thoughts:  strings.TrimSpace(m.streamingThoughts),
				tools:     append([]string(nil), m.streamTools...),
				toolSteps: append([]toolTraceStep(nil), m.streamToolSteps...),
			})
			m.streamingThoughts = ""
			m.streamingText = ""
			m.streamTools = nil
			m.streamToolSteps = nil
		}
		m.statusMsg = "AI stream closed"
	}
	return m, nil
}

func (m *Model) appendChatEntry(e chatEntry) {
	m.chatEntries = append(m.chatEntries, e)
	if len(m.chatEntries) > maxViewHistory {
		m.chatEntries = append([]chatEntry(nil), m.chatEntries[len(m.chatEntries)-maxViewHistory:]...)
	}
	if !m.selection.active() || m.selection.pane != SelectionPaneKopilot {
		m.chatScrollBack = 0
	}
}

func (m *Model) onClusterSwitched() {
	m.clearSelection()
	m.resetClickStreak()
	m.scrubPendingConfirmations()
	m.viewHistory = nil
	m.seenNamespaces = nil
	m.paletteCache.Namespaces = nil
	m.paletteCache.Targets = nil
	m.clearFilterState()
	m.clearEnrichState()
	m.liveTickSeq++
	m.rotateSessionID()
}

func (m *Model) reconcileWorkspaceState(ws engine.WorkspaceState, clusterChanged bool) {
	if clusterChanged {
		m.prevPolicyMode = ws.PolicyMode
		m.hasPolicyBaseline = ws.PolicyMode != ""
		m.prevKopilotProfile = SanitizeInline(ws.ActiveKopilotProfile)
		m.prevKopilotModel = SanitizeInline(ws.ActiveKopilotModel)
		m.hasKopilotBaseline = m.prevKopilotProfile != "" || m.prevKopilotModel != ""
		if m.prevKopilotModel != "" {
			m.s2Label = m.prevKopilotModel
		}
		if rm := SanitizeInline(ws.ActiveRouterModel); rm != "" {
			m.s1Label = rm
		}
		return
	}

	if ws.PolicyMode != "" {
		if m.hasPolicyBaseline && ws.PolicyMode != m.prevPolicyMode {
			m.scrubPendingConfirmations()
		}
		m.prevPolicyMode = ws.PolicyMode
		m.hasPolicyBaseline = true
	}

	kp := SanitizeInline(ws.ActiveKopilotProfile)
	km := SanitizeInline(ws.ActiveKopilotModel)
	if kp != "" || km != "" {
		if m.hasKopilotBaseline && (kp != m.prevKopilotProfile || km != m.prevKopilotModel) {
			m.rotateSessionID()
			m.scrubPendingConfirmations()
			if !isKopilotLabelUnconfigured(km) {
				lowNotice := strings.ToLower(m.startupNotice)
				if strings.Contains(lowNotice, "tier-0 mode: s2 profile") ||
					strings.Contains(lowNotice, "api key") ||
					strings.Contains(lowNotice, "system 2 disabled") {
					m.startupNotice = ""
				}
			}
		}
		m.prevKopilotProfile = kp
		m.prevKopilotModel = km
		m.hasKopilotBaseline = true
		if km != "" {
			m.s2Label = km
		}
	}
	if rm := SanitizeInline(ws.ActiveRouterModel); rm != "" {
		m.s1Label = rm
	}
}

func (m *Model) hasPendingConfirmation() bool {
	return m.currentView != nil &&
		m.currentView.Kind == engine.ViewDiffConfirmation &&
		m.currentView.PendingConfirmation != nil
}

func clearViewPending(v *engine.ViewSpec) *engine.ViewSpec {
	if v == nil || v.PendingConfirmation == nil {
		return v
	}
	cp := *v
	cp.PendingConfirmation = nil
	if cp.ConfirmOutcome == "" || cp.ConfirmOutcome == "pending" {
		cp.ConfirmOutcome = "invalidated"
	}
	return &cp
}

func (m *Model) scrubPendingConfirmations() {
	m.currentView = clearViewPending(m.currentView)
	for i := range m.viewHistory {
		m.viewHistory[i].View = clearViewPending(m.viewHistory[i].View)
	}
}

func (m *Model) clearStaleCanvas() {
	m.clearEnrichState()
	m.liveTickSeq++
	m.currentView = nil
	m.cursor = 0
	m.scrollOffset = 0
	m.originCmd = ""
	m.originTarget = nil
	if m.disp != nil {
		m.disp.SetActiveResource(nil)
	}
}

func isNarrativeOnlyAIView(v *engine.ViewSpec) bool {
	if v == nil || v.Tier == engine.TierLocalFast {
		return false
	}
	return v.Kind == engine.ViewDynamicTable &&
		len(v.Columns) == 0 &&
		len(v.Rows) == 0 &&
		v.Performance == nil &&
		v.Health == nil &&
		v.Graph == nil &&
		v.LogAnomalies == nil &&
		v.DiffPreview == nil
}

func (m *Model) applyView(view *engine.ViewSpec, pushHistory bool, originCmd string, originTarget *engine.ResourceRef) {
	if pushHistory && m.currentView != nil {
		snap := ViewHistoryEntry{
			View:           m.currentView,
			Cursor:         m.cursor,
			ScrollOffset:   m.scrollOffset,
			OriginCmd:      m.originCmd,
			OriginTarget:   cloneResourceRef(m.originTarget),
			ActiveResource: m.snapshotActiveResource(),
		}
		m.viewHistory = append(m.viewHistory, snap)
		if len(m.viewHistory) > maxViewHistory {
			m.viewHistory = append([]ViewHistoryEntry(nil), m.viewHistory[len(m.viewHistory)-maxViewHistory:]...)
		}
	}

	view = prependAllNamespacesRow(view)

	nonInPlace := pushHistory || (m.currentView == nil) || (view.Kind != m.currentView.Kind) || (originCmd != m.originCmd)
	var prevRowID string
	if !nonInPlace && m.currentView != nil && m.currentView.Kind == engine.ViewDynamicTable {
		prevFiltered := FilterTableRows(m.currentView.Rows, m.activeFilter)
		if idx := clampIndex(m.cursor, len(prevFiltered)); len(prevFiltered) > 0 && idx < len(prevFiltered) {
			prevRowID = prevFiltered[idx].ID
		}
	}

	if nonInPlace {
		m.clearSelection()
		m.clearFilterState()
		m.clearEnrichState()
		m.liveTickSeq++
		if isLiveDashCmd(originCmd) {
			m.livePaused = false
		}
		m.cursor = 0
		m.scrollOffset = 0
	} else {
		if m.selection.pane == SelectionPaneCanvas {
			m.clearSelection()
		}
		m.cursor = m.clampCursorForView(view, m.cursor)
		if prevRowID != "" && view != nil && view.Kind == engine.ViewDynamicTable {
			nextFiltered := FilterTableRows(view.Rows, m.activeFilter)
			for i, r := range nextFiltered {
				if r.ID == prevRowID {
					m.cursor = i
					break
				}
			}
		}
	}

	m.currentView = view
	m.originCmd = originCmd
	m.originTarget = cloneResourceRef(originTarget)
	m.syncActiveResourceForView(view)
	m.recordViewNamespaces(view)
	m.clampAllScrollOffsets()
}

func isNamespacesTableView(view *engine.ViewSpec) bool {
	if view == nil || view.Kind != engine.ViewDynamicTable || len(view.Columns) == 0 {
		return false
	}
	if ClassifyDynamicTable(view) != TableSubModeResourceList {
		return false
	}
	if view.TableMeta != nil && view.TableMeta.GVR == engine.GVRNamespaces {
		return true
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

func (m *Model) recordViewNamespaces(view *engine.ViewSpec) {
	if m.disp != nil {
		m.addSeenNamespace(m.disp.Workspace().Namespace)
	}
	if view == nil || view.Kind != engine.ViewDynamicTable {
		return
	}
	if ClassifyDynamicTable(view) != TableSubModeResourceList {
		return
	}
	nsCol := -1
	isNSTable := strings.EqualFold(strings.TrimSpace(SanitizeInline(view.Title)), "Namespaces") ||
		strings.EqualFold(strings.TrimSpace(SanitizeInline(view.Title)), "NS")
	for i, c := range view.Columns {
		up := strings.ToUpper(strings.TrimSpace(c.Name))
		if up == "NAMESPACE" || up == "NS" || (isNSTable && up == "NAME") {
			nsCol = i
			break
		}
	}
	if nsCol < 0 {
		return
	}
	for _, r := range view.Rows {
		if nsCol < len(r.Cells) {
			m.addSeenNamespace(r.Cells[nsCol])
		}
	}
}

func (m *Model) addSeenNamespace(raw string) {
	ns := strings.TrimSpace(SanitizeInline(raw))
	if ns == "" || strings.EqualFold(ns, "all") || ns == "-" {
		return
	}
	if slices.Contains(m.seenNamespaces, ns) || len(m.seenNamespaces) >= maxSeenNamespaces {
		return
	}
	m.seenNamespaces = append(m.seenNamespaces, ns)
}

func (m *Model) snapshotPaletteCache() {
	cache := PaletteCacheData{
		Namespaces: []string{"all"},
	}
	if m.disp != nil {
		ws := m.disp.Workspace()
		m.addSeenNamespace(ws.Namespace)
		if pcp, ok := m.disp.(engine.PaletteCacheProvider); ok && pcp != nil {
			pc := pcp.CachedPaletteData()
			cache.Contexts = append([]string(nil), pc.Contexts...)
			cache.KopilotProfiles = append([]string(nil), pc.KopilotProfiles...)
			cache.RouterProfiles = append([]string(nil), pc.RouterProfiles...)
		}
	}
	cache.Namespaces = append(cache.Namespaces, m.seenNamespaces...)

	if m.currentView != nil {
		seenTarget := make(map[string]bool)
		addTarget := func(ref *engine.ResourceRef, fallbackName string) {
			var cand string
			switch {
			case ref != nil && ref.Name != "":
				cand = ref.Name
				if short := shortGraphKind(ref.Resource); short != "" && short != "node" {
					cand = short + "/" + ref.Name
				}
			case fallbackName != "":
				cand = fallbackName
			}
			cand = strings.TrimSpace(SanitizeInline(cand))
			if cand == "" || seenTarget[cand] {
				return
			}
			seenTarget[cand] = true
			cache.Targets = append(cache.Targets, cand)
		}
		if ClassifyDynamicTable(m.currentView) == TableSubModeResourceList {
			for _, row := range m.currentView.Rows {
				if row.Ref != nil {
					if row.Ref.Resource == "namespaces" && strings.EqualFold(row.Ref.Name, "all") {
						continue
					}
					addTarget(row.Ref, "")
				}
				if len(cache.Targets) >= 32 {
					break
				}
			}
		}
		if m.currentView.Graph != nil {
			for _, n := range m.currentView.Graph.Nodes {
				ref := n.Ref
				addTarget(&ref, n.ID)
			}
		}
	}
	m.paletteCache = cache
}

func (m *Model) clampCursorForView(view *engine.ViewSpec, cur int) int {
	if view == nil {
		return 0
	}
	switch view.Kind {
	case engine.ViewDynamicTable:
		filtered := FilterTableRows(view.Rows, m.activeFilter)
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
			filtered := FilterTableRows(view.Rows, m.activeFilter)
			ref := TableRowRef(view, filtered, clampIndex(m.cursor, len(filtered)))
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
				idx := clampIndex(m.cursor, len(view.Graph.Nodes))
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
	m.activeFilter = ""
	m.filterInput.SetValue("")
}

func (m *Model) handlePaste(msg tea.PasteMsg) (tea.Model, tea.Cmd) {
	if m.overlay != OverlayNone {
		return m, nil
	}
	m.clearSelection()
	m.resetClickStreak()

	switch m.focus {
	case FocusCanvas:
		m.drawerOpen = true
		m.userToggledDrawer = true
		m.setFocus(FocusChat)
		m.syncChatInputDimensions()
		m.clampAllScrollOffsets()
		m.insertChatPaste(msg.Content)
		return m, nil
	case FocusChat:
		m.insertChatPaste(msg.Content)
		return m, nil
	case FocusCommand:
		m.insertSingleLinePaste(&m.cmdInput, msg.Content)
		m.cmdHistory.ResetBrowse()
		m.resetPaletteNav()
		return m, nil
	case FocusFilter:
		m.insertSingleLinePaste(&m.filterInput, msg.Content)
		m.activeFilter = m.filterInput.Value()
		m.cursor = 0
		m.syncActiveResourceForView(m.currentView)
		return m, nil
	default:
		return m, nil
	}
}

func (m *Model) insertChatPaste(raw string) {
	safe := SanitizeMultiline(raw)
	remaining := MaxChatPasteBytes - len(m.chatInput.Value())
	if remaining <= 0 || safe == "" {
		return
	}
	capped := TruncateUTF8Bytes(safe, remaining, "")
	if capped != "" {
		m.chatInput.InsertString(capped)
	}
}

func (m *Model) insertSingleLinePaste(in *textinput.Model, raw string) {
	safe := SanitizeInline(raw)
	remaining := MaxInputPasteBytes - len(in.Value())
	if remaining <= 0 || safe == "" {
		return
	}
	capped := TruncateUTF8Bytes(safe, remaining, "")
	if capped == "" {
		return
	}
	updated, _ := in.Update(tea.PasteMsg{Content: capped})
	*in = updated
}

func (m *Model) handleKeyPress(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	action := ResolveKey(m.overlay, m.focus, msg, m.keyMap)

	switch action {
	case ActionCtrlC:
		m.clearSelection()
		m.resetClickStreak()
		return m.handleCtrlC()
	case ActionOverlayPayload:
		m.openOverlay(OverlayPayload)
		return m, nil
	case ActionOverlayHelp:
		m.openOverlay(OverlayHelp)
		return m, nil
	case ActionOverlayClose:
		m.closeOverlay()
		return m, nil
	}

	if m.overlay != OverlayNone {
		if m.overlay == OverlayColumns {
			return m.handleColumnsOverlayAction(action)
		}
		if action == ActionIgnore {
			return m, nil
		}
		m.scrollOverlay(action)
		return m, nil
	}

	if m.focus == FocusCanvas && action == ActionCanvasEsc && m.selection.hasSelection() {
		m.clearSelection()
		m.resetClickStreak()
		m.statusMsg = "Selection cleared"
		return m, nil
	}
	if m.focus == FocusChat && action == ActionBlurToCanvas && m.selection.hasSelection() {
		m.clearSelection()
		m.resetClickStreak()
		m.statusMsg = "Selection cleared"
		return m, nil
	}
	if action != ActionCopy {
		m.clearSelection()
		m.resetClickStreak()
	}

	if m.focus == FocusCanvas {
		if handled, next, cmd := m.handlePendingConfirmKey(action, msg); handled {
			return next, cmd
		}
	}

	if action == ActionIgnore {
		return m, nil
	}

	switch m.focus {
	case FocusCommand:
		return m.handleCommandKey(action, msg)
	case FocusFilter:
		return m.handleFilterKey(action, msg)
	case FocusChat:
		return m.handleChatKey(action, msg)
	case FocusCanvas:
		return m.handleCanvasKey(action)
	default:
		return m, nil
	}
}

func (m *Model) handlePendingConfirmKey(action KeyAction, msg tea.KeyPressMsg) (bool, tea.Model, tea.Cmd) {
	k := msg.String()
	if m.confirmInFlight {
		if k == "a" || k == "f" || k == "x" || action == ActionCanvasEsc {
			return true, m, nil
		}
		return false, m, nil
	}
	if !m.hasPendingConfirmation() {
		return false, m, nil
	}
	switch {
	case k == "a":
		if m.currentView.PendingConfirmation.HasPDBBlocker {
			m.statusMsg = "PDB blocker active — press 'f' to force apply or 'x'/Esc to reject"
			return true, m, nil
		}
		next, cmd := m.dispatchConfirm(true, false, "approved in TUI")
		return true, next, cmd
	case k == "f":
		if !m.currentView.PendingConfirmation.HasPDBBlocker {
			return true, m, nil
		}
		next, cmd := m.dispatchConfirm(true, true, "force-approved in TUI")
		return true, next, cmd
	case k == "x":
		next, cmd := m.dispatchConfirm(false, false, "rejected in TUI")
		return true, next, cmd
	case action == ActionCanvasEsc:
		if m.activeFilter != "" {
			m.clearFilterState()
			m.cursor = 0
			m.syncActiveResourceForView(m.currentView)
			m.statusMsg = "Filter cleared"
			return true, m, nil
		}
		next, cmd := m.dispatchConfirm(false, false, "rejected in TUI")
		return true, next, cmd
	default:
		return false, m, nil
	}
}

func (m *Model) dispatchConfirm(approved, force bool, reason string) (tea.Model, tea.Cmd) {
	if !m.hasPendingConfirmation() {
		return m, nil
	}
	pending := m.currentView.PendingConfirmation
	sessID := strings.TrimSpace(pending.SessionID)
	if sessID == "" {
		sessID = m.sessionID
	}
	return m.dispatchAI(engine.Action{
		Kind:      engine.ActionConfirm,
		SessionID: sessID,
		Confirm: &engine.ConfirmationDecision{
			ConfirmationID: pending.ID,
			Approved:       approved,
			Force:          force,
			Reason:         reason,
		},
	})
}

func (m *Model) handleCtrlC() (tea.Model, tea.Cmd) {
	if m.confirmInFlight && m.aiStreaming {
		if !m.confirmCancelRequested {
			m.confirmCancelRequested = true
			if m.aiCancel != nil {
				m.aiCancel()
			}
			m.statusMsg = "Cancelling rollout watch (press Ctrl-C again to force escape)..."
			return m, nil
		}
		m.cancelBothLanes(false)
		m.statusMsg = "Confirmation cancelled (press Ctrl-C again to quit)"
		return m, nil
	}
	hadActive := m.aiStreaming || m.tier0Loading
	if !hadActive {
		m.cancelBothLanes(false)
		return m, tea.Quit
	}
	wasAI := m.aiStreaming
	wasT0 := m.tier0Loading
	m.cancelBothLanes(wasAI)
	if wasAI {
		m.statusMsg = "AI stream cancelled"
	} else if wasT0 {
		m.statusMsg = "Tier-0 request cancelled"
	}
	return m, nil
}

func (m *Model) cancelBothLanes(appendChatCancel bool) {
	m.cancelAI(appendChatCancel)
	m.cancelTier0()
	m.cancelEnrich()
	m.cancelSessionLoad()
	m.cancelCopy()
}

func (m *Model) cancelAI(appendChatNote bool) {
	wasConfirm := m.confirmInFlight
	m.confirmInFlight = false
	m.confirmCancelRequested = false
	if wasConfirm {
		m.scrubPendingConfirmations()
	}
	if !m.aiStreaming && m.aiCancel == nil {
		return
	}
	if m.aiCancel != nil {
		m.aiCancel()
	}
	m.aiReqID++
	m.aiStreaming = false
	m.aiCancel = nil
	m.aiCh = nil

	if appendChatNote {
		content := "[Stream cancelled by user]"
		if m.streamingText != "" {
			content = m.streamingText + "\n\n" + content
		}
		m.appendChatEntry(chatEntry{
			id:        fmt.Sprintf("turn-%d-cancelled", m.aiReqID),
			role:      "assistant",
			content:   content,
			thoughts:  strings.TrimSpace(m.streamingThoughts),
			tools:     append([]string(nil), m.streamTools...),
			toolSteps: append([]toolTraceStep(nil), m.streamToolSteps...),
		})
	}
	m.streamingThoughts = ""
	m.streamingText = ""
	m.streamTools = nil
	m.streamToolSteps = nil
	m.clampAllScrollOffsets()
}

func (m *Model) cancelTier0() {
	if !m.tier0Loading && m.tier0Cancel == nil {
		return
	}
	if m.tier0Cancel != nil {
		m.tier0Cancel()
	}
	m.tier0ReqID++
	m.tier0Loading = false
	m.tier0Cancel = nil
}

func (m *Model) openOverlay(kind OverlayKind) {
	m.draggingDivider = false
	m.clearSelection()
	m.resetClickStreak()
	if m.overlay == OverlayNone {
		m.priorFocus = m.focus
	}
	m.overlay = kind
	m.overlayScroll = 0
}

func (m *Model) closeOverlay() {
	m.overlay = OverlayNone
	m.overlayScroll = 0
	m.setFocus(m.priorFocus)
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
		m.overlayScroll = 0
	case ActionScrollBottom:
		m.overlayScroll = m.overlayMaxScrollOffset()
	}
}

func (m *Model) scrollOverlayDelta(delta int) {
	m.overlayScroll = min(max(m.overlayScroll+delta, 0), m.overlayMaxScrollOffset())
}

func (m *Model) adjustChatScrollBack(delta int) {
	m.chatScrollBack = min(max(m.chatScrollBack+delta, 0), m.kopilotMaxScrollBack())
}

func (m *Model) adjustCanvasScroll(delta int) {
	m.scrollOffset = min(max(m.scrollOffset+delta, 0), m.canvasMaxScrollOffset())
}

func (m *Model) clampAllScrollOffsets() {
	m.chatScrollBack = min(max(m.chatScrollBack, 0), m.kopilotMaxScrollBack())
	m.scrollOffset = min(max(m.scrollOffset, 0), m.canvasMaxScrollOffset())
	m.overlayScroll = min(max(m.overlayScroll, 0), m.overlayMaxScrollOffset())
}

func (m *Model) kopilotMaxScrollBack() int {
	innerW, innerH := m.kopilotInnerDims()
	if innerW <= 0 || innerH <= 0 {
		return 0
	}
	_, transH, _, _, _ := kopilotLayoutMetrics(innerW, innerH)
	totalTrans := len(m.renderTranscriptSelectableLines(innerW))
	return max(totalTrans-transH, 0)
}

func (m *Model) canvasPaneLayout() (innerW, innerH int, framed bool) {
	if m.width <= 0 || m.height <= 0 {
		return 0, 0, false
	}
	ws := m.effectiveHeaderWorkspace()
	bodyStart, bodyEnd := m.bodyRowBounds(ws)
	bodyH := max(bodyEnd-bodyStart, 0)
	if bodyH <= 0 {
		return 0, 0, false
	}
	paneW := m.width
	if m.drawerOpen && m.width >= splitMinWidth {
		paneW, _, _ = m.computeSplitWidths()
	}
	if paneW >= 12 && bodyH >= 5 {
		return paneW - 2, bodyH - 2, true
	}
	return paneW, bodyH, false
}

func (m *Model) canvasMaxScrollOffset() int {
	if m.currentView == nil || m.isTableListMode() || m.isGraphNodeSelectMode() {
		return 0
	}
	iw, ih, framed := m.canvasPaneLayout()
	if iw <= 0 || ih <= 0 {
		return 0
	}
	ws := m.effectiveHeaderWorkspace()
	res := RenderCanvas(m.currentView, CanvasState{
		Cursor:     m.cursor,
		Filter:     m.activeFilter,
		PolicyMode: ws.PolicyMode,
		Framed:     framed,
		NoWrap:     !m.wrapLines,
	}, m.theme, iw, ih)
	return res.MaxScroll
}

func (m *Model) overlayMaxScrollOffset() int {
	if m.width <= 0 || m.height <= 0 || m.overlay == OverlayNone {
		return 0
	}
	ws := m.effectiveHeaderWorkspace()
	bodyStart, bodyEnd := m.bodyRowBounds(ws)
	bodyH := max(bodyEnd-bodyStart, 0)
	if bodyH <= 0 {
		return 0
	}
	switch m.overlay {
	case OverlayPayload:
		return RenderPayloadOverlay(PayloadOverlayData{
			Payload:       ws.LastPayload,
			RedactionMode: m.redactionMode,
			PolicyMode:    ws.PolicyMode,
			ClusterCtx:    ws.ClusterContext,
		}, m.theme, m.width, bodyH).MaxScroll
	case OverlayHelp:
		return RenderHelpOverlayWithVersion(m.keyMap, 0, m.version, m.theme, m.width, bodyH).MaxScroll
	case OverlayColumns:
		title := ""
		if m.currentView != nil {
			title = m.currentView.Title
		}
		return RenderColumnsOverlay(title, m.viewsDir, m.columnsDraft, m.columnsCursor, 0, m.theme, m.width, bodyH).MaxScroll
	default:
		return 0
	}
}

func (m *Model) setFocus(next FocusMode) {
	m.focus = next
	if next == FocusCommand {
		m.cmdInput.Focus()
	} else {
		m.cmdInput.Blur()
	}
	if next == FocusFilter {
		m.filterInput.Focus()
	} else {
		m.filterInput.Blur()
	}
	if next == FocusChat {
		m.syncChatInputDimensions()
		m.chatInput.Focus()
	} else {
		m.chatInput.Blur()
	}
}

func (m *Model) resetPaletteNav() {
	m.paletteCursor = 0
	m.paletteNavigated = false
}

func (m *Model) handleCommandKey(action KeyAction, msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch action {
	case ActionCancelInput:
		m.cmdInput.Reset()
		m.cmdHistory.ResetBrowse()
		m.resetPaletteNav()
		m.setFocus(FocusCanvas)
		return m, nil
	case ActionCommandComplete:
		match := MatchPalette(m.cmdInput.Value(), m.paletteCursor, m.paletteCache)
		if next, ok := AcceptCommandCompletion(m.cmdInput.Value(), match); ok {
			m.cmdInput.SetValue(next)
			m.cmdInput.CursorEnd()
			m.cmdHistory.ResetBrowse()
			m.resetPaletteNav()
		}
		return m, nil
	case ActionSubmit:
		resolved, keepOpen := ResolveCommandSubmit(m.cmdInput.Value(), m.paletteCursor, m.paletteNavigated, m.paletteCache)
		if keepOpen {
			m.cmdInput.SetValue(resolved)
			m.cmdInput.CursorEnd()
			m.cmdHistory.ResetBrowse()
			m.resetPaletteNav()
			return m, nil
		}
		m.cmdInput.Reset()
		m.cmdHistory.ResetBrowse()
		m.resetPaletteNav()
		m.setFocus(FocusCanvas)
		if resolved == "" {
			return m, nil
		}
		m.cmdHistory.Record(resolved)
		return m.dispatchColonCommand(resolved, engine.ActionCLI)
	case ActionDelegateInput:
		keyStr := msg.String()
		switch keyStr {
		case "up", "ctrl+p":
			curVal := m.cmdInput.Value()
			if m.cmdHistory.Idx() >= 0 || curVal == "" {
				if val, ok := m.cmdHistory.StepUp(curVal == ""); ok {
					m.cmdInput.SetValue(val)
					m.cmdInput.CursorEnd()
					m.resetPaletteNav()
					return m, nil
				}
			}
			match := MatchPalette(curVal, m.paletteCursor, m.paletteCache)
			if len(match.Candidates) > 0 {
				m.paletteCursor = clampIndex(m.paletteCursor-1, len(match.Candidates))
				m.paletteNavigated = true
			}
			return m, nil
		case "down", "ctrl+n":
			if m.cmdHistory.Idx() >= 0 {
				if val, _, handled := m.cmdHistory.StepDown(); handled {
					m.cmdInput.SetValue(val)
					m.cmdInput.CursorEnd()
					m.resetPaletteNav()
					return m, nil
				}
			}
			match := MatchPalette(m.cmdInput.Value(), m.paletteCursor, m.paletteCache)
			if len(match.Candidates) > 0 {
				m.paletteCursor = clampIndex(m.paletteCursor+1, len(match.Candidates))
				m.paletteNavigated = true
			}
			return m, nil
		case "right":
			if m.cmdInput.Position() >= len([]rune(m.cmdInput.Value())) {
				match := MatchPalette(m.cmdInput.Value(), m.paletteCursor, m.paletteCache)
				if next, ok := AcceptCommandCompletion(m.cmdInput.Value(), match); ok {
					m.cmdInput.SetValue(next)
					m.cmdInput.CursorEnd()
					m.cmdHistory.ResetBrowse()
					m.resetPaletteNav()
					return m, nil
				}
			}
		}

		beforeVal := m.cmdInput.Value()
		var cmd tea.Cmd
		m.cmdInput, cmd = m.cmdInput.Update(msg)
		afterVal := m.cmdInput.Value()
		isNav := msg.Code == tea.KeyLeft || msg.Code == tea.KeyRight || msg.Code == tea.KeyHome || msg.Code == tea.KeyEnd
		if beforeVal != afterVal || !isNav {
			m.cmdHistory.ResetBrowse()
		}
		if beforeVal != afterVal {
			m.resetPaletteNav()
		}
		return m, cmd
	default:
		return m, nil
	}
}

func (m *Model) dispatchColonCommand(raw string, kind engine.ActionKind) (tea.Model, tea.Cmd) {
	norm := ":" + strings.TrimPrefix(strings.TrimSpace(raw), ":")
	if handled, next, cmd := m.handleLocalWorkspaceCommand(norm); handled {
		return next, cmd
	}
	if fields := strings.Fields(strings.TrimPrefix(norm, ":")); len(fields) > 0 {
		switch strings.ToLower(fields[0]) {
		case "cols", "sort", "wide":
			if m.currentView != nil && m.currentView.TableMeta != nil {
				input := norm
				if !hasExplicitViewScopeFlag(norm) {
					if scope := tableMetaScopeFlags(m.currentView.TableMeta); scope != "" {
						input = ":" + fields[0] + " " + scope
						if len(fields) > 1 {
							input += " " + strings.Join(fields[1:], " ")
						}
					}
				}
				originCmd := m.originCmd
				if originCmd == "" {
					originCmd = norm
				}
				return m.dispatchTier0(
					engine.Action{Kind: kind, Input: input, SessionID: m.sessionID},
					originCmd,
					m.originTarget,
					false,
				)
			}
		}
	}
	originCmd := pickerOriginCommand(norm)
	return m.dispatchTier0(
		engine.Action{Kind: kind, Input: norm, SessionID: m.sessionID},
		originCmd,
		nil,
		true,
	)
}

func pickerOriginCommand(norm string) string {
	fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(norm), ":"))
	if len(fields) == 0 {
		return norm
	}
	switch strings.ToLower(fields[0]) {
	case "model", "models":
		return ":models"
	case "policy", "mode":
		return ":policy"
	case "session", "sessions":
		return ":sessions"
	default:
		return norm
	}
}

func (m *Model) handleLocalWorkspaceCommand(norm string) (bool, tea.Model, tea.Cmd) {
	fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(norm), ":"))
	if len(fields) == 0 {
		return false, m, nil
	}
	switch strings.ToLower(fields[0]) {
	case "new", "clear":
		verb := strings.ToLower(fields[0])
		if len(fields) > 1 {
			m.statusMsg = fmt.Sprintf("Usage: :%s (takes no arguments)", verb)
			return true, m, nil
		}
		if m.aiStreaming {
			m.statusMsg = "AI stream active — press Ctrl-C to cancel first"
			return true, m, nil
		}
		m.cancelSessionLoad()
		reason := "session-reset"
		if verb == "clear" {
			reason = "session-cleared"
			m.clearSelection()
			m.resetClickStreak()
			m.chatEntries = nil
			m.chatScrollBack = 0
		}
		m.invalidatePendingConfirmations(reason)
		m.sessionSeq++
		m.sessionID = formatSessionID(m.disp, m.runID, m.sessionSeq)
		m.hasSessionActivity = false
		m.appendChatEntry(chatEntry{
			id:      fmt.Sprintf("divider-%d", m.sessionSeq),
			role:    "divider",
			content: fmt.Sprintf("── New Kopilot session (%s) ──", SanitizeInline(m.sessionID)),
		})
		if verb == "clear" {
			m.statusMsg = fmt.Sprintf("Cleared drawer & started Kopilot session %s", SanitizeInline(m.sessionID))
		} else {
			m.statusMsg = fmt.Sprintf("Started new Kopilot session %s", SanitizeInline(m.sessionID))
		}
		return true, m, nil

	case "session", "sessions":
		if len(fields) == 2 && !strings.HasPrefix(fields[1], "-") {
			next, cmd := m.switchToSession(fields[1])
			return true, next, cmd
		}
		return false, m, nil

	case "split":
		for _, f := range fields[1:] {
			if strings.HasPrefix(f, "-") {
				m.statusMsg = fmt.Sprintf("Unknown split flag %q (usage: :split <25..80|reset>)", SanitizeInline(f))
				return true, m, nil
			}
		}
		if len(fields) == 1 {
			m.statusMsg = fmt.Sprintf("Split: %d%% / %d%% (usage: :split <25..80|reset>)", m.splitPct, 100-m.splitPct)
			return true, m, nil
		}
		if len(fields) > 2 {
			m.statusMsg = "Usage: :split <25..80|reset>"
			return true, m, nil
		}
		arg := strings.ToLower(strings.TrimSpace(fields[1]))
		if arg == "reset" {
			m.splitPct = defaultSplitPct
			m.clearSelection()
			m.resetClickStreak()
			m.syncChatInputDimensions()
			m.clampAllScrollOffsets()
			m.statusMsg = fmt.Sprintf("Split: %d%% / %d%%", m.splitPct, 100-m.splitPct)
			return true, m, nil
		}
		pct, err := strconv.Atoi(arg)
		if err != nil || pct < minSplitPct || pct > maxSplitPct {
			m.statusMsg = fmt.Sprintf("Invalid split ratio %q: expected 25..80 or reset", SanitizeInline(fields[1]))
			return true, m, nil
		}
		m.splitPct = pct
		m.clearSelection()
		m.resetClickStreak()
		m.syncChatInputDimensions()
		m.clampAllScrollOffsets()
		m.statusMsg = fmt.Sprintf("Split: %d%% / %d%%", m.splitPct, 100-m.splitPct)
		return true, m, nil

	case "mouse":
		for _, f := range fields[1:] {
			if strings.HasPrefix(f, "-") {
				m.statusMsg = fmt.Sprintf("Unknown mouse flag %q (usage: :mouse [on|off])", SanitizeInline(f))
				return true, m, nil
			}
		}
		if len(fields) == 1 {
			m.mouseEnabled = !m.mouseEnabled
			if !m.mouseEnabled {
				m.draggingDivider = false
				m.clearSelection()
				m.resetClickStreak()
			}
			m.statusMsg = fmt.Sprintf("Mouse mode: %s", onOffLabel(m.mouseEnabled))
			return true, m, nil
		}
		if len(fields) > 2 {
			m.statusMsg = "Usage: :mouse [on|off]"
			return true, m, nil
		}
		switch strings.ToLower(strings.TrimSpace(fields[1])) {
		case "on":
			m.mouseEnabled = true
			m.statusMsg = "Mouse mode: on"
		case "off":
			m.mouseEnabled = false
			m.draggingDivider = false
			m.clearSelection()
			m.resetClickStreak()
			m.statusMsg = "Mouse mode: off"
		default:
			m.statusMsg = fmt.Sprintf("Invalid mouse mode %q: expected on or off", SanitizeInline(fields[1]))
		}
		return true, m, nil

	case "copy":
		next, cmd := m.handleCopyCommand(fields[1:])
		return true, next, cmd

	default:
		return false, m, nil
	}
}

func onOffLabel(v bool) string {
	if v {
		return "on"
	}
	return "off"
}

func (m *Model) handleFilterKey(action KeyAction, msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch action {
	case ActionCancelInput:
		m.clearFilterState()
		m.cursor = 0
		m.setFocus(FocusCanvas)
		m.syncActiveResourceForView(m.currentView)
		return m, nil
	case ActionSubmit:
		m.activeFilter = m.filterInput.Value()
		m.cursor = 0
		m.setFocus(FocusCanvas)
		m.syncActiveResourceForView(m.currentView)
		return m, nil
	case ActionDelegateInput:
		var cmd tea.Cmd
		m.filterInput, cmd = m.filterInput.Update(msg)
		m.activeFilter = m.filterInput.Value()
		m.cursor = 0
		m.syncActiveResourceForView(m.currentView)
		return m, cmd
	default:
		return m, nil
	}
}

func (m *Model) handleChatKey(action KeyAction, msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch action {
	case ActionToggleDrawer:
		m.drawerOpen = false
		m.draggingDivider = false
		m.clearSelection()
		m.resetClickStreak()
		m.userToggledDrawer = true
		m.setFocus(FocusCanvas)
		m.clampAllScrollOffsets()
		return m, nil
	case ActionCopy:
		return m.handleCopyAction()
	case ActionBlurToCanvas:
		m.setFocus(FocusCanvas)
		return m, nil
	case ActionSwitchFocus:
		m.setFocus(FocusCanvas)
		return m, nil
	case ActionResizeLeft, ActionResizeRight:
		return m.handleResizeAction(action)
	case ActionPageUp:
		m.adjustChatScrollBack(5)
		return m, nil
	case ActionPageDown:
		m.adjustChatScrollBack(-5)
		return m, nil
	case ActionChatArrowUp:
		if m.canScrollChatArrow(true) {
			m.adjustChatScrollBack(1)
			return m, nil
		}
		var cmd tea.Cmd
		m.chatInput, cmd = m.chatInput.Update(msg)
		return m, cmd
	case ActionChatArrowDown:
		if m.canScrollChatArrow(false) {
			m.adjustChatScrollBack(-1)
			return m, nil
		}
		var cmd tea.Cmd
		m.chatInput, cmd = m.chatInput.Update(msg)
		return m, cmd
	case ActionInsertNewline:
		m.chatInput.InsertString("\n")
		return m, nil
	case ActionSubmit:
		raw := m.chatInput.Value()
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return m, nil
		}
		m.chatInput.Reset()
		if !strings.ContainsRune(trimmed, '\n') && strings.HasPrefix(trimmed, ":") {
			return m.dispatchColonCommand(trimmed, engine.ActionShortcut)
		}
		m.appendChatEntry(chatEntry{
			id:      fmt.Sprintf("user-%d", len(m.chatEntries)+1),
			role:    "user",
			content: trimmed,
		})
		return m.dispatchAI(engine.Action{
			Kind:      engine.ActionNaturalLanguage,
			Input:     trimmed,
			Deep:      true,
			SessionID: m.sessionID,
		})
	case ActionDelegateInput:
		var cmd tea.Cmd
		m.chatInput, cmd = m.chatInput.Update(msg)
		return m, cmd
	default:
		return m, nil
	}
}

func (m *Model) handleCanvasKey(action KeyAction) (tea.Model, tea.Cmd) {
	switch action {
	case ActionQuit:
		m.cancelBothLanes(false)
		return m, tea.Quit
	case ActionToggleDrawer:
		m.userToggledDrawer = true
		m.clearSelection()
		m.resetClickStreak()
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
		m.cmdInput.Reset()
		m.cmdHistory.ResetBrowse()
		m.resetPaletteNav()
		m.snapshotPaletteCache()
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
		return m.moveCanvasCursorOrScroll(max(m.height/2, 5))
	case ActionPageUp:
		return m.moveCanvasCursorOrScroll(-max(m.height/2, 5))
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
	case ActionToggleWrap:
		m.wrapLines = !m.wrapLines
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

func (m *Model) handleOpenFilter() (tea.Model, tea.Cmd) {
	if m.currentView == nil || m.currentView.Kind != engine.ViewDynamicTable {
		m.statusMsg = "Filter applies to table views only"
		return m, nil
	}
	sub := ClassifyDynamicTable(m.currentView)
	if sub == TableSubModeDetailYAML {
		m.statusMsg = "Filter applies to table views only"
		return m, nil
	}
	m.filterInput.SetValue(m.activeFilter)
	m.filterInput.CursorEnd()
	m.setFocus(FocusFilter)
	return m, nil
}

func (m *Model) handleCanvasEsc() (tea.Model, tea.Cmd) {
	if m.activeFilter != "" {
		m.clearFilterState()
		m.cursor = 0
		m.syncActiveResourceForView(m.currentView)
		m.statusMsg = "Filter cleared"
		return m, nil
	}
	if len(m.viewHistory) == 0 {
		m.statusMsg = "Already at root view"
		return m, nil
	}

	prevView := m.currentView
	snap := m.viewHistory[len(m.viewHistory)-1]
	m.viewHistory = m.viewHistory[:len(m.viewHistory)-1]

	m.clearFilterState()
	m.clearEnrichState()
	m.liveTickSeq++
	m.currentView = snap.View
	m.cursor = snap.Cursor
	m.scrollOffset = snap.ScrollOffset
	m.originCmd = snap.OriginCmd
	m.originTarget = cloneResourceRef(snap.OriginTarget)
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
	if m.currentView == nil || m.currentView.Kind != engine.ViewDynamicTable {
		return m, nil
	}
	filtered := FilterTableRows(m.currentView.Rows, m.activeFilter)
	if len(filtered) == 0 {
		return m, nil
	}
	idx := clampIndex(m.cursor, len(filtered))
	row := filtered[idx]

	switch ClassifyDynamicTable(m.currentView) {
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

func (m *Model) isTableListMode() bool {
	if m.currentView == nil || m.currentView.Kind != engine.ViewDynamicTable {
		return false
	}
	return ClassifyDynamicTable(m.currentView) != TableSubModeDetailYAML
}

func (m *Model) isGraphNodeSelectMode() bool {
	return m.currentView != nil &&
		m.currentView.Kind == engine.ViewTopologyGraph &&
		m.currentView.Graph != nil &&
		len(m.currentView.Graph.Nodes) > 0
}

func (m *Model) moveCanvasCursorOrScroll(delta int) (tea.Model, tea.Cmd) {
	if m.currentView == nil {
		return m, nil
	}
	if m.isTableListMode() {
		filtered := FilterTableRows(m.currentView.Rows, m.activeFilter)
		if len(filtered) == 0 {
			m.cursor = 0
			return m, nil
		}
		m.cursor = clampIndex(m.cursor+delta, len(filtered))
		m.syncActiveResourceForView(m.currentView)
		return m, nil
	}
	if m.isGraphNodeSelectMode() {
		m.cursor = clampIndex(m.cursor+delta, len(m.currentView.Graph.Nodes))
		m.syncActiveResourceForView(m.currentView)
		return m, nil
	}
	m.adjustCanvasScroll(delta)
	return m, nil
}

func (m *Model) jumpCanvasTopOrBottom(top bool) (tea.Model, tea.Cmd) {
	if m.currentView == nil {
		return m, nil
	}
	if m.isTableListMode() {
		filtered := FilterTableRows(m.currentView.Rows, m.activeFilter)
		if top || len(filtered) == 0 {
			m.cursor = 0
		} else {
			m.cursor = len(filtered) - 1
		}
		m.syncActiveResourceForView(m.currentView)
		return m, nil
	}
	if m.isGraphNodeSelectMode() {
		if top {
			m.cursor = 0
		} else {
			m.cursor = len(m.currentView.Graph.Nodes) - 1
		}
		m.syncActiveResourceForView(m.currentView)
		return m, nil
	}
	if top {
		m.scrollOffset = 0
	} else {
		m.scrollOffset = m.canvasMaxScrollOffset()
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
	norm := strings.TrimPrefix(strings.TrimSpace(m.originCmd), ":")
	fields := strings.Fields(norm)
	verb := ""
	if len(fields) > 0 {
		verb = strings.ToLower(fields[0])
	}

	switchToNSAll := m.currentView == nil || m.currentView.Kind == engine.ViewDiffConfirmation || verb == ""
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

	cleaned := stripNamespaceFlags(m.originCmd)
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
	if m.currentView == nil || m.currentView.Kind != engine.ViewTopologyGraph || m.currentView.Graph == nil {
		m.statusMsg = "Direction toggle requires an active topology graph view"
		return m, nil
	}
	cmdText := "topo --bottom-up"
	if strings.EqualFold(strings.TrimSpace(m.currentView.Graph.Direction), "bottom-up") {
		cmdText = "topo"
	}
	rootRef := cloneResourceRef(&m.currentView.Graph.Root)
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
	if m.currentView == nil {
		m.statusMsg = "Nothing to refresh"
		return m, nil
	}
	if m.currentView.Kind == engine.ViewDiffConfirmation || strings.TrimSpace(m.originCmd) == "" {
		m.statusMsg = "Cannot auto-refresh AI or diff views without re-running prompt"
		return m, nil
	}
	kind := engine.ActionCLI
	switch m.originCmd {
	case "describe", "yaml", "logs", "diagnose":
		kind = engine.ActionShortcut
	}
	target := cloneResourceRef(m.originTarget)
	if target == nil {
		target = m.snapshotActiveResource()
	}
	return m.dispatchTier0Internal(
		engine.Action{Kind: kind, Input: m.originCmd, Target: target, Deep: false, SessionID: m.sessionID},
		m.originCmd,
		target,
		false,
		isLiveRefresh,
	)
}

func (m *Model) activeChips() []engine.ActionChip {
	if m.currentView != nil {
		return m.currentView.Chips
	}
	for i := len(m.chatEntries) - 1; i >= 0; i-- {
		e := m.chatEntries[i]
		if e.role == "divider" {
			break
		}
		if e.role == "assistant" && len(e.chips) > 0 {
			return e.chips
		}
	}
	return nil
}

func (m *Model) handleChip(idx int) (tea.Model, tea.Cmd) {
	chips := m.activeChips()
	if idx < 0 || idx >= len(chips) {
		return m, nil
	}
	chip := chips[idx]
	target := m.snapshotActiveResource()
	if chip.Tier == engine.TierLocalFast {
		return m.dispatchTier0(
			engine.Action{
				Kind:   engine.ActionChipClick,
				Input:  chip.Command,
				Target: target,
				Deep:   false,
			},
			chip.Command,
			target,
			true,
		)
	}
	if m.aiStreaming {
		m.statusMsg = "AI stream active — press Ctrl-C to cancel first"
		return m, nil
	}
	m.drawerOpen = true
	m.userToggledDrawer = true
	m.syncChatInputDimensions()
	m.clampAllScrollOffsets()
	m.appendChatEntry(chatEntry{
		id:      fmt.Sprintf("chip-%d", len(m.chatEntries)+1),
		role:    "user",
		content: fmt.Sprintf("[%s] %s", SanitizeInline(chip.Label), SanitizeInline(chip.Command)),
	})
	return m.dispatchAI(engine.Action{
		Kind:      engine.ActionChipClick,
		Input:     chip.Command,
		Target:    target,
		Deep:      true,
		SessionID: m.sessionID,
	})
}

func (m *Model) dispatchTier0(act engine.Action, originCmd string, originTarget *engine.ResourceRef, pushHistory bool) (tea.Model, tea.Cmd) {
	return m.dispatchTier0Internal(act, originCmd, originTarget, pushHistory, false)
}

func (m *Model) dispatchTier0Internal(act engine.Action, originCmd string, originTarget *engine.ResourceRef, pushHistory bool, isLiveRefresh bool) (tea.Model, tea.Cmd) {
	if m.disp == nil {
		return m, nil
	}
	if m.aiStreaming {
		m.statusMsg = "AI stream active — press Ctrl-C to cancel first"
		return m, nil
	}
	if act.SessionID == "" {
		act.SessionID = m.sessionID
	}
	m.cancelTier0()
	m.tier0ReqID++
	reqID := m.tier0ReqID
	m.tier0Loading = true
	reqCtx, cancel := context.WithTimeout(m.baseCtx, m.tier0Timeout)
	m.tier0Cancel = cancel
	prevCluster := m.disp.Workspace().ClusterContext
	m.statusMsg = "Running " + SanitizeInline(originCmd) + "..."

	return m, runTier0Cmd(reqCtx, cancel, reqID, m.disp, act, originCmd, originTarget, pushHistory, prevCluster, isLiveRefresh)
}

func (m *Model) dispatchAI(act engine.Action) (tea.Model, tea.Cmd) {
	if m.disp == nil {
		return m, nil
	}
	if m.aiStreaming {
		m.statusMsg = "AI stream active — press Ctrl-C to cancel first"
		return m, nil
	}
	// Symmetric dual-lane guarantee: launching AI cancels any pending Tier-0 RPC first.
	m.cancelTier0()

	m.aiReqID++
	reqID := m.aiReqID
	m.aiStreaming = true
	m.hasSessionActivity = true
	m.streamingThoughts = ""
	m.streamingText = ""
	m.streamTools = nil
	m.streamToolSteps = nil
	reqCtx, cancel := context.WithCancel(m.baseCtx)
	m.aiCancel = cancel
	prevCluster := m.disp.Workspace().ClusterContext
	if act.Kind == engine.ActionConfirm {
		m.confirmInFlight = true
		m.confirmCancelRequested = false
		if act.Confirm != nil && act.Confirm.Approved {
			m.statusMsg = "Applying approved patch & watching rollout..."
		} else {
			m.statusMsg = "Rejecting pending patch..."
		}
	} else {
		m.confirmInFlight = false
		m.confirmCancelRequested = false
		m.scrubPendingConfirmations()
		m.statusMsg = "Kopilot streaming..."
	}

	ch, cmd := startAIStreamCmd(reqCtx, cancel, reqID, m.disp, act, prevCluster)
	m.aiCh = ch
	return m, cmd
}

// View renders the complete terminal frame with AltScreen=true, mouse reporting state,
// and SGR-only sanitized lines.
func (m *Model) View() tea.View {
	var v tea.View
	v.AltScreen = true
	if m.mouseEnabled {
		v.MouseMode = tea.MouseModeCellMotion
	} else {
		v.MouseMode = tea.MouseModeNone
	}
	v.ReportFocus = m.mouseEnabled

	if m.width <= 0 || m.height <= 0 {
		v.SetContent("")
		return v
	}

	ws := m.effectiveHeaderWorkspace()

	var topLines []string
	topLines = append(topLines, m.renderPersistentHeader(ws)...)
	if m.isAlertEnrichBannerVisible() {
		sevColor := cockpitSeverityColor(m.enrichSev, m.theme)
		prefix := "✦ S1: "
		if m.enrichMode != "" {
			prefix = "✦ S1 (" + m.enrichMode + "): "
		}
		topLines = append(topLines, lipgloss.NewStyle().
			Foreground(lipgloss.Color(sevColor)).
			Bold(true).
			Render(fitPlainCell(prefix+m.enrichBanner, m.width)))
	}
	var cmdMatch PaletteMatch
	switch m.focus {
	case FocusCommand:
		rawCmd := m.cmdInput.Value()
		cmdMatch = MatchPalette(rawCmd, m.paletteCursor, m.paletteCache)
		cmdLine := StripNonSGR(strings.ReplaceAll(m.cmdInput.View(), "\r", ""))
		if cmdMatch.GhostSuffix != "" {
			cmdLine += FormatGhostSuffix(cmdMatch.GhostSuffix, m.theme)
		}
		topLines = append(topLines, clipToWidth(StripNonSGR(cmdLine), m.width))
	case FocusFilter:
		topLines = append(topLines, clipToWidth(SanitizeMultiline(m.filterInput.View()), m.width))
	}
	if m.startupNotice != "" && m.height >= 6 {
		topLines = append(topLines, lipgloss.NewStyle().
			Foreground(lipgloss.Color(m.theme.StatusHighlight)).
			Bold(true).
			Render(fitPlainCell("! "+m.startupNotice, m.width)))
	}

	var bottomLines []string
	if chips := m.activeChips(); len(chips) > 0 && m.height >= 8 {
		bottomLines = append(bottomLines, m.renderChipsBar(chips))
	}
	bottomLines = append(bottomLines, m.renderFooterBar())

	chromeLines := len(topLines) + len(bottomLines)
	if chromeLines >= m.height {
		all := append(topLines, bottomLines...)
		v.SetContent(clipLines(all, m.width, m.height))
		return v
	}

	bodyH := m.height - chromeLines
	var middleLines []string
	switch m.overlay {
	case OverlayPayload:
		res := RenderPayloadOverlay(PayloadOverlayData{
			Payload:       ws.LastPayload,
			RedactionMode: m.redactionMode,
			PolicyMode:    ws.PolicyMode,
			ClusterCtx:    ws.ClusterContext,
			ScrollOffset:  m.overlayScroll,
		}, m.theme, m.width, bodyH)
		middleLines = strings.Split(res.Content, "\n")
	case OverlayHelp:
		res := RenderHelpOverlayWithVersion(m.keyMap, m.overlayScroll, m.version, m.theme, m.width, bodyH)
		middleLines = strings.Split(res.Content, "\n")
	case OverlayColumns:
		title := ""
		if m.currentView != nil {
			title = m.currentView.Title
		}
		res := RenderColumnsOverlay(title, m.viewsDir, m.columnsDraft, m.columnsCursor, m.overlayScroll, m.theme, m.width, bodyH)
		middleLines = strings.Split(res.Content, "\n")
	default:
		middleLines = m.renderWorkspaceBody(ws, bodyH)
		if m.focus == FocusCommand && len(cmdMatch.Candidates) > 0 {
			if popup := RenderCommandPalettePopup(cmdMatch, m.theme, m.width, bodyH); len(popup) > 0 {
				middleLines = padLineSlice(middleLines, m.width, bodyH)
				for i := 0; i < len(popup) && i < len(middleLines); i++ {
					middleLines[i] = clipToWidth(popup[i], m.width)
				}
			}
		}
	}

	all := make([]string, 0, m.height)
	all = append(all, topLines...)
	all = append(all, middleLines...)
	all = append(all, bottomLines...)
	v.SetContent(clipLines(all, m.width, m.height))
	return v
}

func (m *Model) effectiveHeaderWorkspace() engine.WorkspaceState {
	ws := engine.WorkspaceState{PolicyMode: engine.PolicyObserve}
	if m.disp != nil {
		ws = m.disp.Workspace()
	}
	if strings.TrimSpace(ws.ActiveKopilotModel) == "" {
		ws.ActiveKopilotModel = m.s2Label
	}
	if strings.TrimSpace(ws.ActiveRouterModel) == "" {
		ws.ActiveRouterModel = m.s1Label
	}
	return ws
}

func (m *Model) isAlertEnrichBannerVisible() bool {
	return m.enrichBanner != "" &&
		m.height >= 10 &&
		(m.enrichSev == engine.SeverityWarning || m.enrichSev == engine.SeverityCritical)
}

func (m *Model) handleResizeAction(action KeyAction) (tea.Model, tea.Cmd) {
	if !m.drawerOpen || m.width < splitMinWidth {
		m.statusMsg = "Split resize requires open Kopilot drawer (width >= 60)"
		return m, nil
	}
	cur := m.effectiveSplitPct()
	minBoundPct, maxBoundPct := m.splitPctBounds()
	switch action {
	case ActionResizeLeft:
		eff := min(max(cur, minBoundPct), maxBoundPct)
		cur = max(eff-5, minBoundPct)
	case ActionResizeRight:
		eff := min(max(cur, minBoundPct), maxBoundPct)
		cur = min(eff+5, maxBoundPct)
	case ActionResizeReset:
		switch cur {
		case 62:
			cur = 50
		case 50:
			cur = 75
		default:
			cur = 62
		}
	}
	m.splitPct = cur
	m.clearSelection()
	m.resetClickStreak()
	m.syncChatInputDimensions()
	m.clampAllScrollOffsets()
	m.statusMsg = fmt.Sprintf("Split: %d%% / %d%%", m.splitPct, 100-m.splitPct)
	return m, nil
}

func (m *Model) splitPctBounds() (minPct, maxPct int) {
	avail := max(m.width, 1)
	minPct = max(minSplitPct, (minSplitPaneCols*100+avail-1)/avail)
	maxPct = min(maxSplitPct, ((avail-1-minSplitPaneCols)*100)/avail)
	if minPct > maxPct {
		return minSplitPct, maxSplitPct
	}
	return minPct, maxPct
}

func (m *Model) effectiveSplitPct() int {
	if m.splitPct >= minSplitPct && m.splitPct <= maxSplitPct {
		return m.splitPct
	}
	return defaultSplitPct
}

func (m *Model) computeSplitWidths() (leftW, divX, rightW int) {
	if !m.drawerOpen {
		return m.width, -1, 0
	}
	if m.width < splitMinWidth {
		return m.width, -1, m.width
	}
	rawLeft := (m.width * m.effectiveSplitPct()) / 100
	maxLeft := max(m.width-1-minSplitPaneCols, minSplitPaneCols)
	leftW = min(max(rawLeft, minSplitPaneCols), maxLeft)
	divX = leftW
	rightW = max(m.width-leftW-1, 0)
	return leftW, divX, rightW
}

func (m *Model) bodyRowBounds(ws engine.WorkspaceState) (startY, endY int) {
	hl := buildHeaderSpec(ws, m.version, m.redactionMode, m.pathBreadcrumb(), m.theme, m.width, m.height)
	topCount := len(hl.lines)
	if m.isAlertEnrichBannerVisible() {
		topCount++
	}
	if m.focus == FocusCommand || m.focus == FocusFilter {
		topCount++
	}
	if m.startupNotice != "" && m.height >= 6 {
		topCount++
	}
	bottomCount := 1
	if len(m.activeChips()) > 0 && m.height >= 8 {
		bottomCount++
	}
	return topCount, max(m.height-bottomCount, topCount)
}

func (m *Model) now() time.Time {
	if m.nowFunc != nil {
		return m.nowFunc()
	}
	return time.Now()
}

func (m *Model) clearSelection() {
	m.selection.clear()
}

func (m *Model) resetClickStreak() {
	m.lastClickAt = time.Time{}
	m.lastClickX = 0
	m.lastClickY = 0
	m.lastClickPane = SelectionPaneNone
	m.clickStreak = 0
}

func (m *Model) cancelCopy() {
	if m.copyCancel != nil {
		m.copyCancel()
		m.copyCancel = nil
	}
	m.copyReqID++
	m.copyPendingStatus = ""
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
	if !m.selection.active() || m.selection.pane != SelectionPaneKopilot {
		return kopilotPinState{}
	}
	innerW, innerH := m.kopilotInnerDims()
	if innerW <= 0 || innerH <= 0 {
		return kopilotPinState{}
	}
	_, transH, _, _, _ := kopilotLayoutMetrics(innerW, innerH)
	if transH <= 0 {
		return kopilotPinState{}
	}
	oldTotal := len(m.renderTranscriptSelectableLines(innerW))
	maxOldBack := max(oldTotal-transH, 0)
	oldBack := min(max(m.chatScrollBack, 0), maxOldBack)
	oldOff := max(oldTotal-transH-oldBack, 0)
	return kopilotPinState{
		active: true,
		innerW: innerW,
		transH: transH,
		oldOff: oldOff,
	}
}

func (m *Model) endKopilotPin(pin kopilotPinState) {
	if !pin.active || !m.selection.active() || m.selection.pane != SelectionPaneKopilot {
		return
	}
	newTotal := len(m.renderTranscriptSelectableLines(pin.innerW))
	maxNewBack := max(newTotal-pin.transH, 0)
	m.chatScrollBack = min(max(newTotal-pin.transH-pin.oldOff, 0), maxNewBack)
}

func (m *Model) paneSelectableGeometry(ws engine.WorkspaceState) (leftGeom, rightGeom PaneGeometry, hasLeft, hasRight bool) {
	if m.width <= 0 || m.height <= 0 {
		return PaneGeometry{}, PaneGeometry{}, false, false
	}
	bodyStart, bodyEnd := m.bodyRowBounds(ws)
	bodyH := max(bodyEnd-bodyStart, 0)
	if bodyH <= 0 {
		return PaneGeometry{}, PaneGeometry{}, false, false
	}

	buildLeft := func(paneW int, excludeRightDividerCol bool) (PaneGeometry, bool) {
		if paneW <= 0 {
			return PaneGeometry{}, false
		}
		if paneW >= 12 && bodyH >= 5 {
			r := PaneRect{X: 1, Y: bodyStart + 1, W: paneW - 2, H: bodyH - 2}
			g := PaneGeometry{Hit: r, ContentX: r.X, ContentY: r.Y, ContentW: r.W, ContentH: r.H}
			return g, !r.empty()
		}
		w := paneW
		if excludeRightDividerCol {
			w = max(paneW-1, 0)
		}
		r := PaneRect{X: 0, Y: bodyStart, W: w, H: bodyH}
		g := PaneGeometry{Hit: r, ContentX: 0, ContentY: bodyStart, ContentW: w, ContentH: bodyH}
		return g, !r.empty()
	}

	buildKopilot := func(originX, paneW int, excludeLeftDividerCol bool) (PaneGeometry, bool) {
		if paneW <= 0 {
			return PaneGeometry{}, false
		}
		if paneW >= 12 && bodyH >= 5 {
			innerW := paneW - 2
			innerH := bodyH - 2
			sessHeaderH, transH, _, _, _ := kopilotLayoutMetrics(innerW, innerH)
			transY := bodyStart + 1 + sessHeaderH
			visH := min(transH, max((bodyEnd-1)-transY, 0))
			r := PaneRect{X: originX + 1, Y: transY, W: innerW, H: visH}
			g := PaneGeometry{Hit: r, ContentX: r.X, ContentY: r.Y, ContentW: r.W, ContentH: r.H}
			return g, !r.empty()
		}
		innerW := paneW
		innerH := bodyH
		sessHeaderH, transH, _, _, _ := kopilotLayoutMetrics(innerW, innerH)
		transY := bodyStart + 1 + sessHeaderH
		visH := min(transH, max(bodyEnd-transY, 0))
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
		leftGeom, hasLeft = buildLeft(m.width, false)
		return leftGeom, PaneGeometry{}, hasLeft, false
	}

	if m.width < splitMinWidth {
		if m.focus == FocusChat {
			rightGeom, hasRight = buildKopilot(0, m.width, false)
			return PaneGeometry{}, rightGeom, false, hasRight
		}
		leftGeom, hasLeft = buildLeft(m.width, false)
		return leftGeom, PaneGeometry{}, hasLeft, false
	}

	leftW, divX, rightW := m.computeSplitWidths()
	leftGeom, hasLeft = buildLeft(leftW, true)
	rightGeom, hasRight = buildKopilot(divX+1, rightW, true)
	return leftGeom, rightGeom, hasLeft, hasRight
}

func (m *Model) captureCanvasSnapshot(ws engine.WorkspaceState) []SelectableLine {
	iw, ih, framed := m.canvasPaneLayout()
	if iw <= 0 || ih <= 0 {
		return nil
	}
	lines, _ := renderCanvasSelectableLines(m.currentView, CanvasState{
		Cursor:       m.cursor,
		ScrollOffset: m.scrollOffset,
		Filter:       m.activeFilter,
		PolicyMode:   ws.PolicyMode,
		Framed:       framed,
		NoWrap:       !m.wrapLines,
	}, m.theme, iw, ih)
	return lines
}

func (m *Model) captureKopilotSnapshot(geom PaneGeometry) []SelectableLine {
	innerW, innerH := m.kopilotInnerDims()
	if innerW <= 0 || innerH <= 0 || geom.ContentH <= 0 {
		return nil
	}
	_, transH, _, _, _ := kopilotLayoutMetrics(innerW, innerH)
	visible, _ := m.visibleTranscriptSelectableLines(innerW, transH)
	if len(visible) > geom.ContentH {
		visible = visible[:geom.ContentH]
	}
	return visible
}

func (m *Model) handleMouseClick(msg tea.MouseClickMsg) (tea.Model, tea.Cmd) {
	if !m.mouseEnabled || m.overlay != OverlayNone || msg.Button != tea.MouseLeft {
		return m, nil
	}
	ws := m.effectiveHeaderWorkspace()
	bodyStart, bodyEnd := m.bodyRowBounds(ws)
	if m.drawerOpen && m.width >= splitMinWidth {
		_, divX, _ := m.computeSplitWidths()
		if msg.Y >= bodyStart && msg.Y < bodyEnd && msg.X >= divX-1 && msg.X <= divX+1 {
			m.clearSelection()
			m.resetClickStreak()
			m.draggingDivider = true
			return m, nil
		}
	}

	hl := buildHeaderSpec(ws, m.version, m.redactionMode, m.pathBreadcrumb(), m.theme, m.width, m.height).layout
	var targetCmd string
	switch {
	case hl.HasContext && hl.Context.contains(msg.X, msg.Y):
		targetCmd = ":ctx"
	case hl.HasPolicy && hl.Policy.contains(msg.X, msg.Y):
		targetCmd = ":policy"
	case (hl.HasKopilot && hl.Kopilot.contains(msg.X, msg.Y)) || (hl.HasRouter && hl.Router.contains(msg.X, msg.Y)):
		targetCmd = ":models"
	}
	if targetCmd != "" {
		m.clearSelection()
		m.resetClickStreak()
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

	if msg.Y < bodyStart || msg.Y >= bodyEnd || msg.X < 0 || msg.X >= m.width {
		m.clearSelection()
		m.resetClickStreak()
		return m, nil
	}

	// Carry-Over I-2 & P1-I5: clicking body while FocusCommand or FocusFilter is active
	// dismisses input, clears selection, resets streak, sets focus, and suppresses drag/multi-click
	// across all 3 layout modes (Split, Drawer Closed, Narrow Drawer).
	if m.focus == FocusCommand || m.focus == FocusFilter {
		m.clearSelection()
		m.resetClickStreak()
		m.dismissCommandOrFilter()
		if m.drawerOpen && m.width >= splitMinWidth {
			_, divX, _ := m.computeSplitWidths()
			if msg.X > divX+1 && msg.X < m.width {
				m.setFocus(FocusChat)
			} else {
				m.setFocus(FocusCanvas)
			}
		} else {
			m.setFocus(FocusCanvas)
		}
		return m, nil
	}

	leftGeom, rightGeom, hasLeft, hasRight := m.paneSelectableGeometry(ws)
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
		snapshot = m.captureCanvasSnapshot(ws)
	case hasRight && rightGeom.contains(msg.X, msg.Y):
		if m.focus != FocusChat {
			m.setFocus(FocusChat)
		}
		pane = SelectionPaneKopilot
		geom = rightGeom
		snapshot = m.captureKopilotSnapshot(rightGeom)
	default:
		// Body click outside selectable viewport (pane border, Session: header, Ask Kopilot composer, Dispatch bar).
		m.clearSelection()
		m.resetClickStreak()
		if m.drawerOpen && m.width >= splitMinWidth {
			_, divX, _ := m.computeSplitWidths()
			switch {
			case msg.X >= 0 && msg.X < divX-1:
				m.setFocus(FocusCanvas)
			case msg.X > divX+1 && msg.X < m.width:
				m.setFocus(FocusChat)
			}
		}
		return m, nil
	}

	now := m.now()
	sameSpot := m.lastClickPane == pane &&
		!m.lastClickAt.IsZero() &&
		now.Sub(m.lastClickAt) >= 0 &&
		now.Sub(m.lastClickAt) <= MultiClickThreshold &&
		absInt(msg.X-m.lastClickX) <= 1 &&
		msg.Y == m.lastClickY

	streak := 1
	if sameSpot {
		streak = (m.clickStreak % 3) + 1
	}
	m.lastClickAt = now
	m.lastClickX = msg.X
	m.lastClickY = msg.Y
	m.lastClickPane = pane
	m.clickStreak = streak

	row, col := geom.screenToContent(msg.X, msg.Y)
	switch streak {
	case 2:
		r0, c0, r1, c1, ok := doubleClickTokenRange(snapshot, row, col)
		if !ok {
			m.clearSelection()
			return m, nil
		}
		m.selection = selectionState{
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
			m.clearSelection()
			return m, nil
		}
		m.selection = selectionState{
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
		m.selection = selectionState{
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
		m.cmdInput.Reset()
		m.cmdHistory.ResetBrowse()
		m.resetPaletteNav()
		return true
	case FocusFilter:
		m.filterInput.Blur()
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
	if m.overlay != OverlayNone {
		delta := mouseWheelStep
		if up {
			delta = -mouseWheelStep
		}
		m.scrollOverlayDelta(delta)
		return m, nil
	}
	ws := m.effectiveHeaderWorkspace()
	bodyStart, bodyEnd := m.bodyRowBounds(ws)
	if msg.Y < bodyStart || msg.Y >= bodyEnd || msg.X < 0 || msg.X >= m.width {
		return m, nil
	}
	_, divX, _ := m.computeSplitWidths()
	inKopilot := m.drawerOpen && ((m.width >= splitMinWidth && msg.X > divX) || (m.width < splitMinWidth && m.focus == FocusChat))
	if inKopilot {
		if m.selection.pane == SelectionPaneKopilot {
			m.clearSelection()
		}
		m.resetClickStreak()
		if up {
			m.adjustChatScrollBack(mouseWheelStep)
		} else {
			m.adjustChatScrollBack(-mouseWheelStep)
		}
		return m, nil
	}
	if m.drawerOpen && m.width >= splitMinWidth && msg.X == divX {
		return m, nil
	}
	if m.selection.pane == SelectionPaneCanvas {
		m.clearSelection()
	}
	m.resetClickStreak()
	delta := mouseWheelStep
	if up {
		delta = -mouseWheelStep
	}
	return m.moveCanvasCursorOrScroll(delta)
}

func (m *Model) handleMouseMotion(msg tea.MouseMotionMsg) (tea.Model, tea.Cmd) {
	if !m.mouseEnabled {
		m.draggingDivider = false
		if m.selection.dragging {
			m.clearSelection()
		}
		return m, nil
	}
	if m.draggingDivider {
		if m.overlay != OverlayNone || !m.drawerOpen || m.width < splitMinWidth || msg.Button != tea.MouseLeft {
			m.draggingDivider = false
			return m, nil
		}
		avail := max(m.width, 1)
		pct := (msg.X*100 + avail/2) / avail
		minBoundPct, maxBoundPct := m.splitPctBounds()
		m.splitPct = min(max(pct, minBoundPct), maxBoundPct)
		m.syncChatInputDimensions()
		m.clampAllScrollOffsets()
		m.statusMsg = fmt.Sprintf("Split: %d%% / %d%%", m.splitPct, 100-m.splitPct)
		return m, nil
	}
	if !m.selection.dragging {
		return m, nil
	}
	if m.overlay != OverlayNone || msg.Button != tea.MouseLeft {
		m.clearSelection()
		return m, nil
	}
	row, col := m.selection.geom.screenToContent(msg.X, msg.Y)
	if !m.selection.dragMoved && row == m.selection.anchorRow && col == m.selection.anchorCol {
		return m, nil
	}
	if !m.selection.dragMoved {
		m.resetClickStreak()
	}
	m.selection.headRow = row
	m.selection.headCol = col
	m.selection.dragMoved = true
	m.selection.hasRange = true
	return m, nil
}

func (m *Model) handleMouseRelease(_ tea.MouseReleaseMsg) (tea.Model, tea.Cmd) {
	m.draggingDivider = false
	if !m.selection.dragging {
		return m, nil
	}
	if !m.mouseEnabled || m.overlay != OverlayNone {
		m.clearSelection()
		return m, nil
	}
	m.selection.dragging = false
	if !m.selection.dragMoved || !m.selection.hasRange {
		m.clearSelection()
		return m, nil
	}
	r0, c0, r1, c1 := m.selection.normalized()
	text := extractSelection(m.selection.snapshot, r0, c0, r1, c1)
	if SanitizeMultiline(text) == "" {
		m.clearSelection()
		m.statusMsg = "Nothing to copy"
		return m, nil
	}
	return m.triggerCopy(text, "Nothing to copy")
}

func (m *Model) handleCopyAction() (tea.Model, tea.Cmd) {
	if m.selection.hasSelection() {
		r0, c0, r1, c1 := m.selection.normalized()
		text := extractSelection(m.selection.snapshot, r0, c0, r1, c1)
		return m.triggerCopy(text, "Nothing to copy")
	}
	if m.focus == FocusChat {
		return m.copyKopilotLast()
	}
	text, emptyMsg := extractCanvasDefaultCopy(m.currentView, m.cursor, m.activeFilter)
	return m.triggerCopy(text, nonEmpty(emptyMsg, "Nothing to copy"))
}

func (m *Model) handleCopyCommand(args []string) (tea.Model, tea.Cmd) {
	if len(args) == 0 {
		if m.focus == FocusChat {
			return m.copyKopilotLast()
		}
		text, emptyMsg := extractCanvasDefaultCopy(m.currentView, m.cursor, m.activeFilter)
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
		text, emptyMsg := extractCanvasViewCopy(m.currentView, m.activeFilter)
		return m.triggerCopy(text, nonEmpty(emptyMsg, "No active view to copy"))
	default:
		m.statusMsg = "Usage: :copy [code|last|all|view]"
		return m, nil
	}
}

func (m *Model) copyKopilotLast() (tea.Model, tea.Cmd) {
	if m.aiStreaming && strings.TrimSpace(SanitizeMultiline(m.streamingText)) != "" {
		return m.triggerCopy(m.streamingText, "No Kopilot reply to copy")
	}
	for i := len(m.chatEntries) - 1; i >= 0; i-- {
		e := m.chatEntries[i]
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
	if m.aiStreaming && strings.TrimSpace(m.streamingText) != "" {
		if code, ok := ExtractLastFencedCodeBlock(m.streamingText, false); ok && SanitizeMultiline(code) != "" {
			return m.triggerCopy(code, "No fenced code block found in Kopilot transcript")
		}
	}
	for i := len(m.chatEntries) - 1; i >= 0; i-- {
		e := m.chatEntries[i]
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
	for _, e := range m.chatEntries {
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
		if body := strings.TrimRight(SanitizeMultiline(m.streamingText), "\n"); strings.TrimSpace(body) != "" {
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

	m.cancelCopy()
	reqID := m.copyReqID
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
	m.copyPendingStatus = status

	reqCtx, cancel := context.WithTimeout(m.baseCtx, DefaultClipboardTimeout)
	m.copyCancel = cancel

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
	if msg.reqID != m.copyReqID {
		return m, nil
	}
	m.copyCancel = nil
	pendingStatus := m.copyPendingStatus
	m.copyPendingStatus = ""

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

// HeaderLayout computes the pure clickable header hitboxes for ws within a width x height viewport.
func HeaderLayout(ws engine.WorkspaceState, width, height int) HeaderLayoutInfo {
	if width <= 0 || height <= 0 {
		return HeaderLayoutInfo{}
	}
	return buildHeaderSpec(ws, DefaultVersion, engine.RedactionSafeProjection, "", DefaultTheme(), width, height).layout
}

type headerRenderSpec struct {
	lines  []string
	layout HeaderLayoutInfo
}

func (m *Model) pathBreadcrumb() string {
	stackNames := make([]string, 0, len(m.viewHistory)+1)
	for _, h := range m.viewHistory {
		if h.View != nil {
			stackNames = append(stackNames, formatViewBreadcrumb(h.View))
		}
	}
	if m.currentView != nil {
		stackNames = append(stackNames, formatViewBreadcrumb(m.currentView))
	} else {
		stackNames = append(stackNames, nonEmpty(SanitizeInline(m.initialView), ":po"))
	}
	if len(stackNames) > 4 {
		stackNames = append([]string{"…"}, stackNames[len(stackNames)-3:]...)
	}
	return strings.Join(stackNames, " › ")
}

func buildHeaderSpec(
	ws engine.WorkspaceState,
	version string,
	redMode engine.RedactionMode,
	pathText string,
	theme Theme,
	width, height int,
) headerRenderSpec {
	if width <= 0 || height <= 0 {
		return headerRenderSpec{}
	}
	pal := theme.Palette()
	barBg := lipgloss.Color(pal.BadgeBg)
	ctxName := nonEmpty(SanitizeInline(ws.ClusterContext), "none")
	serverVer := nonEmpty(SanitizeInline(ws.ServerVersion), "unknown")
	pathVal := nonEmpty(SanitizeInline(pathText), ":po")
	kopModel := nonEmpty(SanitizeInline(ws.ActiveKopilotModel), "unconfigured")
	rtrModel := nonEmpty(SanitizeInline(ws.ActiveRouterModel), "off")
	modeColor, s2Color := headerStatusColorsFor(ws.PolicyMode, kopModel, theme, pal)
	verStr := nonEmpty(SanitizeInline(version), DefaultVersion)

	if width < 96 || height < 16 {
		return buildCompactHeaderSpec(ctxName, serverVer, pathVal, ws.PolicyMode, kopModel, rtrModel, verStr, modeColor, s2Color, theme, pal, width, height)
	}

	logoLines, logoW := renderKaisHeaderLogo(theme, verStr, pal.BadgeBg)
	midSep := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.SubtleFg)).Background(barBg).Render(" │ ")
	leftW := max(width-logoW-3, 12)
	const gapW = 2
	colGap := lipgloss.NewStyle().Background(barBg).Render("  ")

	col2Cap := 36
	compactCol2 := false
	if width < 110 {
		col2Cap = 28
		compactCol2 = true
	}
	col2W := min(col2Cap, max(leftW/2, 14))
	col1W := max(leftW-col2W-gapW, 8)
	col2X := col1W + gapW

	ctxVal := middleTruncatePlain(ctxName, max(col1W-len("Context: "), 4))
	verVal := clipWithEllipsis(serverVer, max(col1W-len("K8s Rev: "), 4))
	pathValFit := clipWithEllipsis(pathVal, max(col1W-len("Path: "), 4))

	polLabel := formatPolicyHeaderSegment(ws.PolicyMode, redMode, compactCol2)
	kopLabel := "Kopilot: " + kopModel
	rtrLabel := "Router: " + rtrModel

	c1Row0 := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Background(barBg).Bold(true).Render("Context: " + ctxVal)
	c1Row1 := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg)).Background(barBg).Render("K8s Rev: " + verVal)
	c1Row2 := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Background(barBg).Render("Path: " + pathValFit)

	c2Row0 := lipgloss.NewStyle().Foreground(lipgloss.Color(modeColor)).Background(barBg).Bold(true).Render(clipWithEllipsis(polLabel, col2W))
	c2Row1 := lipgloss.NewStyle().Foreground(lipgloss.Color(s2Color)).Background(barBg).Bold(true).Render(clipWithEllipsis(kopLabel, col2W))
	c2Row2 := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg)).Background(barBg).Render(clipWithEllipsis(rtrLabel, col2W))

	padBg := func(s string, targetW int) string {
		clipped := clipToWidth(s, targetW)
		if w := lipgloss.Width(clipped); w < targetW {
			clipped += lipgloss.NewStyle().Background(barBg).Render(strings.Repeat(" ", targetW-w))
		}
		return clipped
	}

	leftRows := [3]string{
		padBg(c1Row0, col1W) + colGap + padBg(c2Row0, col2W),
		padBg(c1Row1, col1W) + colGap + padBg(c2Row1, col2W),
		padBg(c1Row2, col1W) + colGap + padBg(c2Row2, col2W),
	}
	out := make([]string, 3)
	for i := range 3 {
		out[i] = clipToWidth(padBg(leftRows[i], leftW)+midSep+logoLines[i], width)
	}

	return headerRenderSpec{
		lines: out,
		layout: HeaderLayoutInfo{
			Context:    HeaderRect{X: 0, Y: 0, W: min(lipgloss.Width(c1Row0), col1W)},
			HasContext: true,
			Policy:     HeaderRect{X: col2X, Y: 0, W: min(lipgloss.Width(c2Row0), col2W)},
			HasPolicy:  true,
			Kopilot:    HeaderRect{X: col2X, Y: 1, W: min(lipgloss.Width(c2Row1), col2W)},
			HasKopilot: true,
			Router:     HeaderRect{X: col2X, Y: 2, W: min(lipgloss.Width(c2Row2), col2W)},
			HasRouter:  true,
		},
	}
}

func buildCompactHeaderSpec(
	ctxName, serverVer, pathVal string,
	policyMode engine.PolicyMode,
	kopModel, rtrModel, verStr, modeColor, s2Color string,
	theme Theme,
	pal Palette,
	width, height int,
) headerRenderSpec {
	barBg := lipgloss.Color(pal.BadgeBg)
	sepPlain := " │ "
	sep := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.SubtleFg)).Background(barBg).Render(sepPlain)

	var rightBadge string
	rightW := 0
	if width >= 48 {
		rightBadge = styleTitle(theme).Render(" " + verStr + " · " + BrandCredit + " ")
		rightW = lipgloss.Width(rightBadge)
	}
	availLeft := max(width-rightW, 0)

	var layout HeaderLayoutInfo
	polShort := shortPolicyName(policyMode)

	// Row 0 proportionally guarantees Context:, Policy:, Kopilot: visibility at W=80.
	ctxFull := "Context: " + ctxName
	polFull := "Policy: " + polShort
	kopFull := "Kopilot: " + kopModel

	var row0Parts []string
	var row0Rects []HeaderRect
	switch {
	case availLeft >= 48:
		const twoSeps = 6
		budget := max(availLeft-twoSeps, 12)
		pW := min(max(lipgloss.Width(polFull), 13), min(17, budget/3))
		rem := budget - pW
		kNat := lipgloss.Width(kopFull)
		cNat := lipgloss.Width(ctxFull)
		cW := min(cNat, max(rem/2, 12))
		kW := min(kNat, max(rem-cW, 12))
		if cW+kW < rem {
			extra := rem - (cW + kW)
			cAdd := min(max(cNat-cW, 0), extra)
			cW += cAdd
			kW += extra - cAdd
		} else if cW+kW > rem {
			cW = rem / 2
			kW = rem - cW
		}
		cTxt := clipWithEllipsis(ctxFull, cW)
		pTxt := clipWithEllipsis(polFull, pW)
		kTxt := clipWithEllipsis(kopFull, kW)
		row0Parts = []string{
			lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Background(barBg).Bold(true).Render(cTxt),
			lipgloss.NewStyle().Foreground(lipgloss.Color(modeColor)).Background(barBg).Bold(true).Render(pTxt),
			lipgloss.NewStyle().Foreground(lipgloss.Color(s2Color)).Background(barBg).Bold(true).Render(kTxt),
		}
		x := 0
		row0Rects = append(row0Rects, HeaderRect{X: x, Y: 0, W: lipgloss.Width(cTxt)})
		x += lipgloss.Width(cTxt) + 3
		row0Rects = append(row0Rects, HeaderRect{X: x, Y: 0, W: lipgloss.Width(pTxt)})
		x += lipgloss.Width(pTxt) + 3
		row0Rects = append(row0Rects, HeaderRect{X: x, Y: 0, W: lipgloss.Width(kTxt)})
	case availLeft >= 24:
		budget := availLeft - 3
		pW := min(lipgloss.Width(polFull), max(budget/2, 9))
		cW := max(budget-pW, 8)
		cTxt := clipWithEllipsis(ctxFull, cW)
		pTxt := clipWithEllipsis(polFull, pW)
		row0Parts = []string{
			lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Background(barBg).Bold(true).Render(cTxt),
			lipgloss.NewStyle().Foreground(lipgloss.Color(modeColor)).Background(barBg).Bold(true).Render(pTxt),
		}
		x := 0
		row0Rects = append(row0Rects, HeaderRect{X: x, Y: 0, W: lipgloss.Width(cTxt)})
		x += lipgloss.Width(cTxt) + 3
		row0Rects = append(row0Rects, HeaderRect{X: x, Y: 0, W: lipgloss.Width(pTxt)})
	default:
		cTxt := clipWithEllipsis(ctxFull, max(availLeft, 1))
		row0Parts = []string{
			lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Background(barBg).Bold(true).Render(cTxt),
		}
		if availLeft > 0 {
			row0Rects = append(row0Rects, HeaderRect{X: 0, Y: 0, W: lipgloss.Width(cTxt)})
		}
	}
	if len(row0Rects) >= 1 {
		layout.Context = row0Rects[0]
		layout.HasContext = layout.Context.W > 0
	}
	if len(row0Rects) >= 2 {
		layout.Policy = row0Rects[1]
		layout.HasPolicy = layout.Policy.W > 0
	}
	if len(row0Rects) >= 3 {
		layout.Kopilot = row0Rects[2]
		layout.HasKopilot = layout.Kopilot.W > 0
	}

	leftClipped := clipToWidth(strings.Join(row0Parts, sep), availLeft)
	if lw := lipgloss.Width(leftClipped); lw < availLeft {
		leftClipped += lipgloss.NewStyle().Background(barBg).Render(strings.Repeat(" ", availLeft-lw))
	}
	row0 := clipToWidth(leftClipped+rightBadge, width)

	lines := []string{row0}
	if height >= 12 {
		surfBg := lipgloss.Color(pal.SurfaceBg)
		sep2 := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.SubtleFg)).Background(surfBg).Render(sepPlain)
		kvText := "K8s Rev: " + serverVer
		ptText := "Path: " + pathVal
		rtText := "Router: " + rtrModel

		var row1 string
		if width >= 48 {
			budget := max(width-6, 12)
			kvW := min(lipgloss.Width(kvText), max(budget/3, 12))
			rtW := min(lipgloss.Width(rtText), max(budget/3, 12))
			ptW := max(budget-kvW-rtW, 8)
			kvFit := clipWithEllipsis(kvText, kvW)
			ptFit := clipWithEllipsis(ptText, ptW)
			rtFit := clipWithEllipsis(rtText, rtW)
			kvStyled := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg)).Background(surfBg).Render(kvFit)
			ptStyled := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Background(surfBg).Render(ptFit)
			rtStyled := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg)).Background(surfBg).Render(rtFit)
			row1 = kvStyled + sep2 + ptStyled + sep2 + rtStyled
			rtX := lipgloss.Width(kvFit) + 3 + lipgloss.Width(ptFit) + 3
			layout.Router = HeaderRect{X: rtX, Y: 1, W: lipgloss.Width(rtFit)}
			layout.HasRouter = layout.Router.W > 0
		} else {
			rtFit := clipWithEllipsis(kvText+" · "+rtText, width)
			row1 = lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg)).Background(surfBg).Render(rtFit)
		}
		if lw := lipgloss.Width(row1); lw < width {
			row1 += lipgloss.NewStyle().Background(surfBg).Render(strings.Repeat(" ", width-lw))
		}
		lines = append(lines, clipToWidth(row1, width))
	}

	return headerRenderSpec{lines: lines, layout: layout}
}

func (m *Model) renderPersistentHeader(ws engine.WorkspaceState) []string {
	return buildHeaderSpec(ws, m.version, m.redactionMode, m.pathBreadcrumb(), m.theme, m.width, m.height).lines
}

func formatPolicyHeaderSegment(policyMode engine.PolicyMode, redMode engine.RedactionMode, compact bool) string {
	modeTxt := shortPolicyName(policyMode)
	if !compact && policyMode == engine.PolicyObserve {
		modeTxt = "Observe (RO)"
	}
	priv := "Safe"
	if redMode == engine.RedactionDeepScrubbed {
		priv = "Deep"
	}
	if compact {
		return "Policy: " + modeTxt + " · " + priv
	}
	return "Policy: " + modeTxt + " · Privacy: " + priv
}

func shortPolicyName(mode engine.PolicyMode) string {
	switch mode {
	case engine.PolicyPropose:
		return "Propose"
	case engine.PolicyAutoSafe:
		return "Auto-Safe"
	default:
		return "Observe"
	}
}

func middleTruncatePlain(s string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	clean := SanitizeInline(s)
	if lipgloss.Width(clean) <= maxW {
		return clean
	}
	if maxW <= 4 {
		return clipWithEllipsis(clean, maxW)
	}
	runes := []rune(clean)
	keepLeft := (maxW - 1) / 2
	keepRight := maxW - 1 - keepLeft
	if keepLeft+keepRight >= len(runes) {
		return clean
	}
	return string(runes[:keepLeft]) + "…" + string(runes[len(runes)-keepRight:])
}

func clipWithEllipsis(s string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	clean := SanitizeInline(s)
	if lipgloss.Width(clean) <= maxW {
		return clean
	}
	if maxW == 1 {
		return clipToWidth(clean, 1)
	}
	return clipToWidth(clean, maxW-1) + "…"
}

func headerStatusColorsFor(policyMode engine.PolicyMode, kopModel string, theme Theme, pal Palette) (string, string) {
	modeColor := theme.StatusAdd
	switch policyMode {
	case engine.PolicyPropose:
		modeColor = theme.StatusHighlight
	case engine.PolicyAutoSafe:
		modeColor = theme.StatusModify
	}
	s2Color := pal.AccentCyan
	if isKopilotLabelUnconfigured(kopModel) {
		s2Color = theme.StatusHighlight
	}
	return modeColor, s2Color
}

func formatViewBreadcrumb(v *engine.ViewSpec) string {
	if v == nil {
		return "view"
	}
	if t := strings.TrimSpace(SanitizeInline(v.Title)); t != "" {
		return t
	}
	return string(v.Kind)
}

func (m *Model) renderChipsBar(chips []engine.ActionChip) string {
	pal := m.theme.Palette()
	parts := make([]string, 0, min(len(chips), 4))
	keyStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.TableCursorFg)).Background(lipgloss.Color(m.theme.BorderFocus)).Bold(true)
	lblStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.Fg)).Background(lipgloss.Color(pal.BadgeBg))
	for i, c := range chips {
		if i >= 4 {
			break
		}
		parts = append(parts, keyStyle.Render(fmt.Sprintf("[%d]", i+1))+lblStyle.Render(" "+SanitizeInline(c.Label)+" "))
	}
	prefix := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Bold(true).Render("Chips: ")
	return clipToWidth(prefix+strings.Join(parts, " "), m.width)
}

func (m *Model) renderFooterBar() string {
	pal := m.theme.Palette()
	bg := lipgloss.Color(pal.SurfaceBg)
	lane := ""
	laneColor := m.theme.BorderFocus
	switch {
	case m.aiStreaming:
		lane = "[AI STREAMING] "
		laneColor = m.theme.StatusHighlight
	case m.tier0Loading:
		lane = "[T0 LOADING] "
		laneColor = m.theme.BorderFocus
	}
	msg := SanitizeInline(m.statusMsg)
	if msg == "" {
		msg = "?:help  ::cmd  /:filter  i:chat  Ctrl-T:drawer  Ctrl-V:payload  Ctrl-C:cancel/quit  q:quit"
	}
	lanePart := lipgloss.NewStyle().Foreground(lipgloss.Color(laneColor)).Background(bg).Bold(true).Render(lane)
	msgColor := pal.MutedFg
	if strings.HasPrefix(msg, "AI Error:") || strings.Contains(msg, "failed") || strings.Contains(msg, "timed out") {
		msgColor = m.theme.StatusError
	}
	msgPart := lipgloss.NewStyle().Foreground(lipgloss.Color(msgColor)).Background(bg).Render(msg)
	line := lanePart + msgPart
	if lw := lipgloss.Width(line); lw < m.width {
		line += lipgloss.NewStyle().Background(bg).Render(strings.Repeat(" ", m.width-lw))
	}
	return clipToWidth(line, m.width)
}

func (m *Model) renderWorkspaceBody(ws engine.WorkspaceState, bodyH int) []string {
	state := CanvasState{
		Cursor:       m.cursor,
		ScrollOffset: m.scrollOffset,
		Filter:       m.activeFilter,
		PolicyMode:   ws.PolicyMode,
		NoWrap:       !m.wrapLines,
	}

	renderCanvasPane := func(w, h int) []string {
		useFrame := w >= 12 && h >= 5
		paneState := state
		paneState.Framed = useFrame
		iw, ih := w, h
		if useFrame {
			iw = w - 2
			ih = h - 2
		}
		selLines, _ := renderCanvasSelectableLines(m.currentView, paneState, m.theme, iw, ih)
		applyHL := m.selection.hasSelection() && m.selection.pane == SelectionPaneCanvas
		spanW := iw
		if applyHL && m.selection.geom.ContentW > 0 {
			spanW = min(iw, m.selection.geom.ContentW)
		}
		inner := make([]string, len(selLines))
		for i, sl := range selLines {
			if applyHL {
				if startCol, endCol, ok := m.selection.rowSpan(i, spanW); ok {
					inner[i] = HighlightStyledLine(sl.Styled, startCol, endCol, iw, m.theme)
					continue
				}
			}
			inner[i] = sl.Styled
		}
		if !useFrame {
			return padLineSlice(inner, w, h)
		}
		title := FormatPaneTitle(m.currentView, ws)
		badge := m.formatLeftPaneBadge()
		return renderFramedPanel(title, badge, inner, m.focus != FocusChat, m.theme, w, h)
	}

	if !m.drawerOpen {
		return renderCanvasPane(m.width, bodyH)
	}

	if m.width < splitMinWidth {
		if m.focus == FocusChat {
			return m.renderKopilotPane(ws, m.width, bodyH)
		}
		return renderCanvasPane(m.width, bodyH)
	}

	leftW, _, rightW := m.computeSplitWidths()
	leftLines := padLineSlice(renderCanvasPane(leftW, bodyH), leftW, bodyH)
	rightLines := padLineSlice(m.renderKopilotPane(ws, rightW, bodyH), rightW, bodyH)

	pal := m.theme.Palette()
	divStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.SubtleFg))
	if m.draggingDivider {
		divStyle = lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.BorderFocus)).Bold(true)
	}
	divider := divStyle.Render("│")

	joined := make([]string, bodyH)
	for i := range bodyH {
		left := leftLines[i]
		if lw := lipgloss.Width(left); lw < leftW {
			left += strings.Repeat(" ", leftW-lw)
		}
		joined[i] = left + divider + rightLines[i]
	}
	return joined
}

func (m *Model) formatLeftPaneBadge() string {
	var parts []string
	switch {
	case m.isLiveDashView():
		if m.livePaused {
			parts = append(parts, "⏸ PAUSED")
		} else {
			parts = append(parts, "● LIVE")
		}
	case m.tier0Loading:
		parts = append(parts, "◌ Loading")
	case m.currentView != nil && m.currentView.Tier == engine.TierSystem2Deep:
		parts = append(parts, "✦ AI")
	}
	if m.currentView != nil {
		if m.currentView.Kind == engine.ViewDynamicTable && len(m.currentView.Rows) > 0 && ClassifyDynamicTable(m.currentView) != TableSubModeDetailYAML {
			parts = append(parts, fmt.Sprintf("%d rows", len(FilterTableRows(m.currentView.Rows, m.activeFilter))))
		} else if m.currentView.Kind == engine.ViewTopologyGraph && m.currentView.Graph != nil {
			parts = append(parts, fmt.Sprintf("%d nodes", len(m.currentView.Graph.Nodes)))
		}
	}
	if !m.wrapLines {
		parts = append(parts, "nowrap")
	}
	return strings.Join(parts, " · ")
}

func (m *Model) renderKopilotPane(ws engine.WorkspaceState, width, height int) []string {
	if width <= 0 || height <= 0 {
		return nil
	}
	useFrame := width >= 12 && height >= 5
	innerW, innerH := width, height
	if useFrame {
		innerW = width - 2
		innerH = height - 2
	}

	pal := m.theme.Palette()
	kopModel := nonEmpty(SanitizeInline(ws.ActiveKopilotModel), m.s2Label)
	badge := "● Ready"
	switch {
	case m.aiStreaming && len(m.streamToolSteps) > 0:
		last := m.streamToolSteps[len(m.streamToolSteps)-1]
		if !last.done {
			badge = "▸ " + last.name
		} else {
			badge = "◉ Streaming"
		}
	case m.aiStreaming:
		badge = "◉ Thinking"
	case isKopilotLabelUnconfigured(kopModel):
		badge = "○ Tier-0 Only"
	}

	innerLines := m.renderKopilotInner(innerW, innerH, pal)
	if useFrame {
		return renderFramedPanel("Kopilot", badge, innerLines, m.focus == FocusChat, m.theme, width, height)
	}
	titlePrefix := "Kopilot [" + SanitizeInline(m.sessionID) + "]"
	hdr := styleTitle(m.theme).Render(fitPlainCell(titlePrefix, width))
	out := append([]string{hdr}, innerLines...)
	return padLineSlice(out, width, height)
}

func (m *Model) kopilotInnerDims() (innerW, innerH int) {
	if !m.drawerOpen || m.width <= 0 || m.height <= 0 {
		return 0, 0
	}
	ws := m.effectiveHeaderWorkspace()
	bodyStart, bodyEnd := m.bodyRowBounds(ws)
	bodyH := max(bodyEnd-bodyStart, 0)
	if bodyH <= 0 {
		return 0, 0
	}
	paneW := m.width
	if m.width >= splitMinWidth {
		_, _, paneW = m.computeSplitWidths()
	}
	if paneW <= 0 {
		return 0, 0
	}
	if paneW >= 12 && bodyH >= 5 {
		return paneW - 2, bodyH - 2
	}
	return paneW, bodyH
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

func (m *Model) syncChatInputDimensions() {
	innerW, innerH := m.kopilotInnerDims()
	if innerW <= 0 || innerH <= 0 {
		return
	}
	_, _, taW, taH, _ := kopilotLayoutMetrics(innerW, innerH)
	if m.chatInput.Width() != taW {
		m.chatInput.SetWidth(taW)
	}
	if m.chatInput.Height() != taH {
		m.chatInput.SetHeight(taH)
	}
}

func (m *Model) canScrollChatArrow(up bool) bool {
	if m.chatInput.Value() == "" {
		return true
	}
	m.syncChatInputDimensions()
	li := m.chatInput.LineInfo()
	if up {
		return m.chatInput.Line() == 0 && li.RowOffset == 0
	}
	lastLine := max(m.chatInput.LineCount()-1, 0)
	return m.chatInput.Line() >= lastLine && li.RowOffset >= max(li.Height-1, 0)
}

func (m *Model) renderKopilotInner(innerW, innerH int, pal Palette) []string {
	if innerW <= 0 || innerH <= 0 {
		return nil
	}

	sessHeaderH, transH, taW, taH, framedComposer := kopilotLayoutMetrics(innerW, innerH)

	visibleSel, back := m.visibleTranscriptSelectableLines(innerW, transH)
	applyHL := m.selection.hasSelection() && m.selection.pane == SelectionPaneKopilot
	spanW := innerW
	if applyHL && m.selection.geom.ContentW > 0 {
		spanW = min(innerW, m.selection.geom.ContentW)
	}
	visibleTrans := make([]string, len(visibleSel))
	for i, sl := range visibleSel {
		if applyHL {
			if startCol, endCol, ok := m.selection.rowSpan(i, spanW); ok {
				visibleTrans[i] = HighlightStyledLine(sl.Styled, startCol, endCol, innerW, m.theme)
				continue
			}
		}
		visibleTrans[i] = sl.Styled
	}

	out := make([]string, 0, innerH)
	if sessHeaderH > 0 {
		prefix := "Session: " + SanitizeInline(m.sessionID)
		var text string
		if back > 0 {
			suffix := fmt.Sprintf(" · ↑%d", back)
			if sufW := lipgloss.Width(suffix); sufW >= innerW {
				text = fitPlainCell(fmt.Sprintf("↑%d", back), innerW)
			} else {
				head := clipWithEllipsis(prefix, innerW-sufW)
				text = fitPlainCell(head+suffix, innerW)
			}
		} else {
			text = fitPlainCell(prefix, innerW)
		}
		sessLine := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Render(text)
		out = append(out, sessLine)
	}
	out = append(out, padLineSlice(visibleTrans, innerW, transH)...)

	m.chatInput.SetWidth(taW)
	m.chatInput.SetHeight(taH)
	compRaw := strings.Split(StripNonSGR(strings.ReplaceAll(m.chatInput.View(), "\r", "")), "\n")
	compPadded := padLineSlice(compRaw, taW, taH)

	compBorderColor := m.theme.BorderFg
	if m.focus == FocusChat {
		compBorderColor = m.theme.BorderFocus
	}

	if framedComposer {
		out = append(out, renderBoxCard("Ask Kopilot (i:focus · Esc:canvas)", compPadded, compBorderColor, m.theme, innerW)...)
	} else {
		out = append(out, compPadded...)
	}

	if innerH >= 5 {
		btnStyle := lipgloss.NewStyle().
			Foreground(lipgloss.Color(m.theme.TitleFg)).
			Background(lipgloss.Color(pal.PrimaryBg)).
			Bold(true)
		btn := btnStyle.Render(" Dispatch ↵ ")
		hints := "Enter:Send · ⇧Enter:Newline"
		if innerW < 40 {
			hints = "Enter:Send"
		}
		hintW := max(innerW-lipgloss.Width(btn)-1, 0)
		hintStr := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Render(fitPlainCell(hints, hintW))
		if hintW > 0 {
			out = append(out, clipToWidth(hintStr+" "+btn, innerW))
		} else {
			out = append(out, clipToWidth(btn, innerW))
		}
	}

	return padLineSlice(out, innerW, innerH)
}

func (m *Model) visibleTranscriptSelectableLines(innerW, transH int) ([]SelectableLine, int) {
	transLines := m.renderTranscriptSelectableLines(innerW)
	totalTrans := len(transLines)
	maxBack := max(totalTrans-transH, 0)
	back := min(max(m.chatScrollBack, 0), maxBack)
	off := max(totalTrans-transH-back, 0)
	sliced, _ := viewportSliceSelectable(transLines, off, transH)
	out := make([]SelectableLine, len(sliced))
	for i, line := range sliced {
		line.Styled = clipToWidth(line.Styled, innerW)
		if i == 0 {
			line.WrapJoin = WrapJoinNewline
		}
		out[i] = line
	}
	return out, back
}

func isKopilotLabelUnconfigured(label string) bool {
	lower := strings.ToLower(strings.TrimSpace(SanitizeInline(label)))
	return lower == "" ||
		lower == "unconfigured" ||
		lower == "disabled" ||
		lower == "off" ||
		strings.Contains(lower, "missing") ||
		strings.Contains(lower, "disabled") ||
		strings.Contains(lower, "airgap-blocked")
}

func (m *Model) activeKopilotLabel() string {
	if m.disp != nil {
		if km := strings.TrimSpace(SanitizeInline(m.disp.Workspace().ActiveKopilotModel)); km != "" {
			return km
		}
	}
	return strings.TrimSpace(SanitizeInline(m.s2Label))
}

func (m *Model) renderTranscriptSelectableLines(width int) []SelectableLine {
	pal := m.theme.Palette()
	if len(m.chatEntries) == 0 && !m.aiStreaming && m.streamingText == "" && m.streamingThoughts == "" && len(m.streamTools) == 0 && len(m.streamToolSteps) == 0 {
		mutedStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg))
		if isKopilotLabelUnconfigured(m.activeKopilotLabel()) {
			rawLines := []string{
				"Tier-0 mode (no AI model configured).",
				"Set GEMINI_API_KEY / ANTHROPIC_API_KEY",
				"or Ollama; run 'kais init'/'kais doctor'.",
			}
			out := make([]SelectableLine, 0, len(rawLines))
			for _, raw := range rawLines {
				for _, wl := range wrapPlainLinesWithMeta(raw, width) {
					out = append(out, SelectableLine{
						Styled:         mutedStyle.Render(fitPlainCell(wl.Styled, width)),
						WrapJoin:       wl.WrapJoin,
						ContPrefixCols: wl.ContPrefixCols,
					})
				}
			}
			return out
		}
		return []SelectableLine{
			{Styled: mutedStyle.Render(fitPlainCell("Kopilot ready. Press 'i' to ask a cluster question,", width)), WrapJoin: WrapJoinNewline},
			{Styled: mutedStyle.Render(fitPlainCell("':' for Tier-0 commands, or 'Ctrl-V' to inspect egress.", width)), WrapJoin: WrapJoinNewline},
		}
	}

	wrapW := max(width-3, 10)
	thoughtStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.AccentCyan)).Bold(true)
	thoughtBodyStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg))
	toolActiveStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.StatusHighlight)).Bold(true)
	toolDoneStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.StatusAdd))

	renderThoughtBlock := func(raw string, label string) []SelectableLine {
		clean := strings.TrimSpace(SanitizeMultiline(raw))
		if clean == "" {
			return nil
		}
		block := []SelectableLine{{
			Styled:   thoughtStyle.Render("  " + label),
			WrapJoin: WrapJoinNewline,
		}}
		wrapped := wrapPlainLinesWithMeta(clean, max(wrapW-2, 8))
		const maxThoughtLines = 6
		if len(wrapped) > maxThoughtLines {
			tail := slices.Clone(wrapped[len(wrapped)-maxThoughtLines+1:])
			if len(tail) > 0 {
				tail[0].WrapJoin = WrapJoinNewline
			}
			wrapped = append([]SelectableLine{{Styled: "… (earlier reasoning omitted) …", WrapJoin: WrapJoinNewline}}, tail...)
		}
		for _, wl := range wrapped {
			block = append(block, SelectableLine{
				Styled:         thoughtBodyStyle.Render("  ┆ " + wl.Styled),
				WrapJoin:       wl.WrapJoin,
				ContPrefixCols: 4 + wl.ContPrefixCols,
			})
		}
		return block
	}

	renderToolStepLines := func(steps []toolTraceStep, fallbackTools []string, allDone bool) []SelectableLine {
		var out []SelectableLine
		if len(steps) > 0 {
			for _, st := range steps {
				mark := "▸"
				style := toolActiveStyle
				if st.done || allDone {
					mark = "✓"
					style = toolDoneStyle
				}
				label := st.name
				if st.args != "" {
					label += "(" + st.args + ")"
				}
				out = append(out, SelectableLine{
					Styled:   style.Render(clipToWidth("  "+mark+" "+label, width)),
					WrapJoin: WrapJoinNewline,
				})
			}
			return out
		}
		if len(fallbackTools) > 0 {
			mark := "▸"
			style := toolActiveStyle
			if allDone {
				mark = "✓"
				style = toolDoneStyle
			}
			out = append(out, SelectableLine{
				Styled:   style.Render(clipToWidth("  "+mark+" "+strings.Join(fallbackTools, ", "), width)),
				WrapJoin: WrapJoinNewline,
			})
		}
		return out
	}

	lines := make([]SelectableLine, 0, len(m.chatEntries)*5)
	for _, entry := range m.chatEntries {
		switch entry.role {
		case "divider":
			divStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg))
			for _, wl := range wrapPlainLinesWithMeta(SanitizeInline(entry.content), wrapW) {
				lines = append(lines, SelectableLine{
					Styled:         divStyle.Render(clipToWidth("  "+wl.Styled, width)),
					WrapJoin:       wl.WrapJoin,
					ContPrefixCols: 2 + wl.ContPrefixCols,
				})
			}
		case "summary":
			sumHead := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Bold(true).Render("▌ Earlier Summary")
			sumBody := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg))
			lines = append(lines, SelectableLine{Styled: sumHead, WrapJoin: WrapJoinNewline})
			for _, wl := range wrapPlainLinesWithMeta(SanitizeMultiline(entry.content), wrapW) {
				lines = append(lines, SelectableLine{
					Styled:         sumBody.Render("  " + wl.Styled),
					WrapJoin:       wl.WrapJoin,
					ContPrefixCols: 2 + wl.ContPrefixCols,
				})
			}
		case "user", "system":
			label, color := "▌ You", m.theme.BorderFocus
			if entry.role == "system" {
				label, color = "▌ System", m.theme.StatusError
			}
			lines = append(lines, SelectableLine{
				Styled:   lipgloss.NewStyle().Foreground(lipgloss.Color(color)).Bold(true).Render(label),
				WrapJoin: WrapJoinNewline,
			})
			lines = append(lines, renderThoughtBlock(entry.thoughts, "Thinking")...)
			lines = append(lines, renderToolStepLines(entry.toolSteps, entry.tools, true)...)
			for _, wl := range wrapPlainLinesWithMeta(SanitizeMultiline(entry.content), wrapW) {
				styled := "  " + wl.Styled
				if entry.role == "system" {
					styled = lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.StatusError)).Render(styled)
				}
				lines = append(lines, SelectableLine{
					Styled:         styled,
					WrapJoin:       wl.WrapJoin,
					ContPrefixCols: 2 + wl.ContPrefixCols,
				})
			}
		default:
			lines = append(lines, SelectableLine{
				Styled:   lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.StatusAdd)).Bold(true).Render("▌ Kopilot"),
				WrapJoin: WrapJoinNewline,
			})
			lines = append(lines, renderThoughtBlock(entry.thoughts, "Thinking")...)
			lines = append(lines, renderToolStepLines(entry.toolSteps, entry.tools, true)...)
			if strings.TrimSpace(entry.content) != "" {
				lines = append(lines, m.mdCache.RenderSelectable(entry.id, entry.content, max(width-1, 20))...)
			}
			if len(entry.chips) > 0 {
				var chipLabels []string
				for i, c := range entry.chips {
					if i >= 4 {
						break
					}
					chipLabels = append(chipLabels, fmt.Sprintf("[%d] %s", i+1, SanitizeInline(c.Label)))
				}
				lines = append(lines, wrapPlainLinesWithMeta("  next: "+strings.Join(chipLabels, "  "), wrapW)...)
			}
		}
		lines = append(lines, SelectableLine{Styled: "", WrapJoin: WrapJoinNewline})
	}

	if m.aiStreaming {
		lines = append(lines, SelectableLine{
			Styled:   lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.StatusHighlight)).Bold(true).Render("▌ Kopilot · streaming"),
			WrapJoin: WrapJoinNewline,
		})
		lines = append(lines, renderThoughtBlock(m.streamingThoughts, "Thinking...")...)
		lines = append(lines, renderToolStepLines(m.streamToolSteps, m.streamTools, false)...)
		if m.streamingText != "" {
			for _, wl := range wrapPlainLinesWithMeta(SanitizeMultiline(m.streamingText), wrapW) {
				lines = append(lines, SelectableLine{
					Styled:         "  " + wl.Styled,
					WrapJoin:       wl.WrapJoin,
					ContPrefixCols: 2 + wl.ContPrefixCols,
				})
			}
		}
	}
	return lines
}

func renderFramedPanel(title, rightBadge string, bodyLines []string, focused bool, theme Theme, width, height int) []string {
	if width < 12 || height < 5 {
		return padLineSlice(bodyLines, width, height)
	}
	pal := theme.Palette()
	borderColor := theme.BorderFg
	titleColor := pal.MutedFg
	if focused {
		borderColor = theme.BorderFocus
		titleColor = theme.TitleFg
	}
	bStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(borderColor))
	tStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(titleColor)).Bold(focused)
	rStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.AccentCyan)).Bold(true)

	innerW := width - 2
	innerH := height - 2
	cleanTitle := SanitizeInline(title)
	cleanRight := SanitizeInline(rightBadge)

	// Fit both title and right badge safely inside width so the right corner "─╮" never clips.
	const minTitleReserve = 6
	if cleanRight != "" && innerW >= 16 {
		availRight := innerW - 7 - minTitleReserve
		if availRight < 4 {
			cleanRight = ""
		} else if lipgloss.Width(cleanRight) > availRight {
			cleanRight = clipWithEllipsis(cleanRight, availRight)
		}
	} else {
		cleanRight = ""
	}

	var top strings.Builder
	if cleanRight != "" {
		rw := lipgloss.Width(cleanRight)
		maxTitleW := max(innerW-rw-7, 1)
		tClip := clipWithEllipsis(cleanTitle, maxTitleW)
		tw := lipgloss.Width(tClip)
		fill := max(width-8-tw-rw, 1)
		top.WriteString(bStyle.Render("╭─ "))
		top.WriteString(tStyle.Render(tClip))
		top.WriteString(bStyle.Render(" " + strings.Repeat("─", fill) + " "))
		top.WriteString(rStyle.Render(cleanRight))
		top.WriteString(bStyle.Render(" ─╮"))
	} else {
		maxTitleW := max(innerW-4, 1)
		tClip := clipWithEllipsis(cleanTitle, maxTitleW)
		tw := lipgloss.Width(tClip)
		fill := max(width-5-tw, 1)
		top.WriteString(bStyle.Render("╭─ "))
		top.WriteString(tStyle.Render(tClip))
		top.WriteString(bStyle.Render(" " + strings.Repeat("─", fill) + "╮"))
	}

	out := make([]string, 0, height)
	out = append(out, clipToWidth(top.String(), width))
	paddedBody := padLineSlice(bodyLines, innerW, innerH)
	for _, line := range paddedBody {
		cell := fitANSICell(line, innerW)
		out = append(out, bStyle.Render("│")+cell+bStyle.Render("│"))
	}
	out = append(out, bStyle.Render("╰"+strings.Repeat("─", innerW)+"╯"))
	return out
}

func wrapPlainLinesWithMeta(text string, width int) []SelectableLine {
	if width <= 0 {
		return nil
	}
	var out []SelectableLine
	for _, raw := range strings.Split(text, "\n") {
		if lipgloss.Width(raw) <= width {
			out = append(out, SelectableLine{Styled: raw, WrapJoin: WrapJoinNewline})
			continue
		}
		words := strings.Fields(raw)
		if len(words) == 0 {
			out = append(out, SelectableLine{Styled: "", WrapJoin: WrapJoinNewline})
			continue
		}
		cur := ""
		curW := 0
		curJoin := WrapJoinNewline
		hasWord := false
		for _, w := range words {
			ww := lipgloss.Width(w)
			if hasWord {
				if curW+1+ww <= width {
					cur += " " + w
					curW += 1 + ww
					continue
				}
				out = append(out, SelectableLine{Styled: cur, WrapJoin: curJoin})
				cur = ""
				curW = 0
				curJoin = WrapJoinSpace
				hasWord = false
			}
			if ww <= width {
				cur = w
				curW = ww
				hasWord = true
				continue
			}
			rem := w
			for rem != "" {
				head, rest, headW := takeWidthPrefix(rem, width)
				if head == "" {
					for _, r := range rem {
						head = string(r)
						rest = rem[len(head):]
						headW = lipgloss.Width(head)
						break
					}
				}
				cur = head
				curW = headW
				hasWord = true
				rem = rest
				if rem != "" {
					out = append(out, SelectableLine{Styled: cur, WrapJoin: curJoin})
					cur = ""
					curW = 0
					curJoin = WrapJoinHard
					hasWord = false
				}
			}
		}
		if hasWord {
			out = append(out, SelectableLine{Styled: cur, WrapJoin: curJoin})
		}
	}
	return out
}

func padLineSlice(lines []string, width, target int) []string {
	out := make([]string, target)
	for i := range target {
		if i < len(lines) {
			out[i] = clipToWidth(lines[i], width)
		} else {
			out[i] = ""
		}
	}
	return out
}

func (m *Model) handleOpenColumnsOverlay() (tea.Model, tea.Cmd) {
	if m.currentView == nil || m.currentView.Kind != engine.ViewDynamicTable ||
		m.currentView.TableMeta == nil || !m.currentView.TableMeta.Customizable ||
		len(m.currentView.TableMeta.Available) == 0 {
		return m, nil
	}
	m.columnsDraft = slices.Clone(m.currentView.TableMeta.Available)
	m.columnsCursor = 0
	m.openOverlay(OverlayColumns)
	return m, nil
}

func (m *Model) handleToggleWide() (tea.Model, tea.Cmd) {
	if m.currentView == nil || m.currentView.Kind != engine.ViewDynamicTable ||
		m.currentView.TableMeta == nil || !m.currentView.TableMeta.Customizable {
		return m, nil
	}
	return m.dispatchColonCommand(":wide", engine.ActionShortcut)
}

func (m *Model) handleCycleSort() (tea.Model, tea.Cmd) {
	if m.currentView == nil || m.currentView.Kind != engine.ViewDynamicTable ||
		m.currentView.TableMeta == nil || len(m.currentView.Columns) == 0 {
		return m, nil
	}
	cols := m.currentView.Columns
	firstSortCol := cols[0].Name
	for _, c := range cols {
		if !strings.EqualFold(c.Name, "NAMESPACE") && !strings.EqualFold(c.Key, "namespace") {
			firstSortCol = c.Name
			break
		}
	}
	nextCol := firstSortCol
	dir := "asc"
	cur := m.currentView.TableMeta.Sort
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

func (m *Model) handleColumnsOverlayAction(action KeyAction) (tea.Model, tea.Cmd) {
	switch action {
	case ActionScrollDown:
		if len(m.columnsDraft) > 0 {
			m.columnsCursor = clampIndex(m.columnsCursor+1, len(m.columnsDraft))
			m.syncColumnsOverlayScroll()
		}
		return m, nil
	case ActionScrollUp:
		if len(m.columnsDraft) > 0 {
			m.columnsCursor = clampIndex(m.columnsCursor-1, len(m.columnsDraft))
			m.syncColumnsOverlayScroll()
		}
		return m, nil
	case ActionPageDown:
		if len(m.columnsDraft) > 0 {
			m.columnsCursor = clampIndex(m.columnsCursor+max(m.height/3, 4), len(m.columnsDraft))
			m.syncColumnsOverlayScroll()
		}
		return m, nil
	case ActionPageUp:
		if len(m.columnsDraft) > 0 {
			m.columnsCursor = clampIndex(m.columnsCursor-max(m.height/3, 4), len(m.columnsDraft))
			m.syncColumnsOverlayScroll()
		}
		return m, nil
	case ActionScrollTop:
		m.columnsCursor = 0
		m.overlayScroll = 0
		return m, nil
	case ActionScrollBottom:
		if len(m.columnsDraft) > 0 {
			m.columnsCursor = len(m.columnsDraft) - 1
			m.overlayScroll = m.overlayMaxScrollOffset()
		}
		return m, nil
	case ActionColumnsToggle:
		m.columnsDraft = toggleColumnDraft(m.columnsDraft, m.columnsCursor)
		return m, nil
	case ActionColumnsMoveUp:
		m.columnsDraft, m.columnsCursor = moveColumnDraft(m.columnsDraft, m.columnsCursor, -1)
		m.syncColumnsOverlayScroll()
		return m, nil
	case ActionColumnsMoveDown:
		m.columnsDraft, m.columnsCursor = moveColumnDraft(m.columnsDraft, m.columnsCursor, 1)
		m.syncColumnsOverlayScroll()
		return m, nil
	case ActionColumnsApply:
		specs := visibleColumnSpecs(m.columnsDraft)
		if len(specs) == 0 {
			m.statusMsg = "Select at least one column"
			return m, nil
		}
		m.closeOverlay()
		return m.dispatchColonCommand(":cols set "+strings.Join(specs, ","), engine.ActionShortcut)
	case ActionColumnsSave:
		specs := visibleColumnSpecs(m.columnsDraft)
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
	if maxScroll <= 0 || len(m.columnsDraft) == 0 {
		m.overlayScroll = 0
		return
	}
	visibleRows := max(len(m.columnsDraft)-maxScroll, 1)
	if m.columnsCursor < m.overlayScroll {
		m.overlayScroll = m.columnsCursor
	} else if m.columnsCursor >= m.overlayScroll+visibleRows {
		m.overlayScroll = m.columnsCursor - visibleRows + 1
	}
	m.overlayScroll = min(max(m.overlayScroll, 0), maxScroll)
}

func tableMetaScopeFlags(meta *engine.TableMetadata) string {
	if meta == nil {
		return ""
	}
	if vk := strings.TrimSpace(meta.ViewKey); vk != "" {
		return "--view " + vk
	}
	if meta.IsAudit {
		return "--audit"
	}
	res := strings.TrimSpace(meta.GVR.Resource)
	if res == "" {
		return ""
	}
	var gvrToken string
	if grp := strings.TrimSpace(meta.GVR.Group); grp != "" {
		if ver := strings.TrimSpace(meta.GVR.Version); ver != "" {
			gvrToken = grp + "/" + ver + "/" + res
		} else {
			gvrToken = grp + "/" + res
		}
	} else if ver := strings.TrimSpace(meta.GVR.Version); ver != "" {
		gvrToken = ver + "/" + res
	} else {
		gvrToken = res
	}
	scope := "--gvr " + gvrToken
	if meta.AllNS {
		scope += " -A"
	} else if ns := strings.TrimSpace(meta.Namespace); ns != "" {
		scope += " -n " + ns
	}
	return scope
}

func hasExplicitViewScopeFlag(input string) bool {
	fields := strings.Fields(strings.TrimSpace(input))
	for i := 1; i < len(fields); i++ {
		f := fields[i]
		switch {
		case f == "--view" || strings.HasPrefix(f, "--view="):
			return true
		case f == "--gvr" || strings.HasPrefix(f, "--gvr="):
			return true
		case f == "--audit":
			return true
		case f == "-n" || f == "--ns" || strings.HasPrefix(f, "--ns=") || f == "--namespace" || strings.HasPrefix(f, "--namespace="):
			return true
		case f == "-A" || f == "--all-ns" || f == "--all-namespaces":
			return true
		}
	}
	return false
}
