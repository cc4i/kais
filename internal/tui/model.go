package tui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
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
	RemoteExecutor        engine.RemoteExecutor
	PortForwardManager    engine.PortForwardManager
	WatchNotifier         engine.WatchChangeNotifier
	ContextManager        engine.ContextManager
	DefaultDebugImage     string
	SecretIdleTTL         time.Duration
	WatchDebounce         time.Duration
	Airgapped             bool
	// ConfirmReturnDelay is the countdown before an applied/rejected confirmation outcome returns to
	// the previous screen (DefaultConfirmReturnDelay in production). <= 0 disables the countdown;
	// Esc/Enter still return. Failure outcomes never auto-return.
	ConfirmReturnDelay time.Duration
}

type pendingInvalidator interface {
	InvalidatePending(reason string)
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

// Model is the thin Bubble Tea v2 root coordinator composing CanvasModel, KopilotModel,
// CommandPaletteModel, OverlayModel, SelectionController, and a pure Update-managed LayoutMetrics snapshot.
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

	theme             Theme
	keyMap            KeyMap
	mdCache           *MarkdownCache
	clipboard         ClipboardWriter
	nowFunc           func() time.Time
	remoteExecOpt     engine.RemoteExecutor
	pfMgrOpt          engine.PortForwardManager
	watchNotifierOpt  engine.WatchChangeNotifier
	ctxMgr            engine.ContextManager
	defaultDebugImage string
	secretIdleTTL     time.Duration
	watchDebounce     time.Duration
	airgapped         bool

	width              int
	height             int
	drawerOpen         bool
	userToggledDrawer  bool
	mouseEnabled       bool
	wrapLines          bool
	splitPct           int
	draggingDivider    bool
	focus              FocusMode
	viewsDir           string
	activePortForwards int

	// Pure Update-managed geometry & sub-models (strictly read-only inside View()).
	layout      LayoutMetrics
	layoutValid bool
	layoutKey   layoutCacheKey
	canvas      CanvasModel
	kopilot     KopilotModel
	palette     CommandPaletteModel
	overlays    OverlayModel
	sel         SelectionController

	prevPolicyMode     engine.PolicyMode
	prevKopilotProfile string
	prevKopilotModel   string
	hasPolicyBaseline  bool
	hasKopilotBaseline bool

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
	confirmInFlightKind    engine.ConfirmationKind
	confirmCancelRequested bool
	confirmReturn          confirmReturnState
	confirmReturnDelay     time.Duration

	enrichReqID  uint64
	enrichGen    uint64
	enrichCancel context.CancelFunc
	enrichBanner string
	enrichSev    engine.Severity
	enrichMode   string

	livePaused  bool
	liveTickSeq uint64

	watchSeq    uint64
	watchCtx    context.Context
	watchCancel context.CancelFunc
	watchCh     <-chan struct{}
	watchGVR    engine.GVR
	watchNS     string

	logStreamReqID  uint64
	logFollowing    bool
	logStreamCancel context.CancelFunc
	logStreamCh     <-chan engine.LogStreamChunk

	secretReqID   uint64
	secretCancel  context.CancelFunc
	secretIdleSeq uint64

	remotePrepReqID  uint64
	remotePrepCancel context.CancelFunc

	connectReqID      uint64
	connectCancel     context.CancelFunc
	ollamaProbeReqID  uint64
	ollamaProbeCancel context.CancelFunc

	statusMsg string
}

// NewModel initializes a Bubble Tea v2 root Model configured with theme-derived styling
// (loaded from k9s skins before widget initialization), bounded 64 KiB SSH-safe composer
// limits, and collision-free k9s/Kopilot keybindings.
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

	// Load theme first so text inputs, composer textarea, and Glamour markdown all inherit k9s skin tokens.
	theme := LoadTheme(opts.K9sSkinsDir)
	tiStyles := BuildTextInputStyles(theme)
	taStyles := BuildTextAreaStyles(theme)

	cmdIn := textinput.New()
	cmdIn.Prompt = ":"
	cmdIn.Placeholder = "po, no, deploy, ctx, ns <name>, dash sre|compute|topo|net, topo <target>"
	cmdIn.CharLimit = MaxInputPasteBytes
	cmdIn.SetStyles(tiStyles)

	fltIn := textinput.New()
	fltIn.Prompt = "/"
	fltIn.Placeholder = "filter table..."
	fltIn.CharLimit = MaxInputPasteBytes
	fltIn.SetStyles(tiStyles)

	ovSearchIn := textinput.New()
	ovSearchIn.Prompt = "/"
	ovSearchIn.Placeholder = "search overlay..."
	ovSearchIn.CharLimit = MaxInputPasteBytes
	ovSearchIn.SetStyles(tiStyles)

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
	ta.SetStyles(taStyles)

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
		theme:               theme,
		keyMap:              DefaultKeyMap(),
		mdCache:             NewMarkdownCacheForTheme(theme),
		clipboard:           clip,
		nowFunc:             nowFn,
		confirmReturnDelay:  opts.ConfirmReturnDelay,
		remoteExecOpt:       opts.RemoteExecutor,
		pfMgrOpt:            opts.PortForwardManager,
		watchNotifierOpt:    opts.WatchNotifier,
		ctxMgr:              opts.ContextManager,
		defaultDebugImage:   strings.TrimSpace(opts.DefaultDebugImage),
		secretIdleTTL:       opts.SecretIdleTTL,
		watchDebounce:       opts.WatchDebounce,
		airgapped:           opts.Airgapped,
		focus:               FocusCanvas,
		overlays:            OverlayModel{priorFocus: FocusCanvas, searchInput: ovSearchIn},
		palette:             CommandPaletteModel{cmdInput: cmdIn, filterInput: fltIn},
		kopilot:             KopilotModel{chatInput: ta},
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
	m.syncLayoutAndCaches()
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

// ResumableSessionID returns the active Kopilot session ID when at least one Kopilot turn
// executed or an existing persisted session was resumed during this TUI run; otherwise "".
func (m *Model) ResumableSessionID() string {
	if !m.hasSessionActivity {
		return ""
	}
	return strings.TrimSpace(m.sessionID)
}

func (m *Model) invalidatePendingConfirmations(reason string) {
	m.scrubPendingConfirmations()
	if inv, ok := m.disp.(pendingInvalidator); ok && inv != nil {
		inv.InvalidatePending(reason)
	}
}

// Focus returns the current FocusMode.
func (m *Model) Focus() FocusMode { return m.focus }

// Overlay returns the currently active OverlayKind.
func (m *Model) Overlay() OverlayKind { return m.overlays.kind }

// SessionID returns the active per-context Kopilot SessionID.
func (m *Model) SessionID() string { return m.sessionID }

// DrawerOpen reports whether the Kopilot side drawer is currently visible.
func (m *Model) DrawerOpen() bool { return m.drawerOpen }

// ActiveView returns the current left-canvas ViewSpec (or nil when unset).
func (m *Model) ActiveView() *engine.ViewSpec { return m.canvas.currentView }

// HistoryLen returns the number of snapshots stored on the bounded Esc ViewHistory stack.
func (m *Model) HistoryLen() int { return len(m.canvas.viewHistory) }

// AIStreaming reports whether an async AI turn or deep chip request is active.
func (m *Model) AIStreaming() bool { return m.aiStreaming }

// Tier0Loading reports whether a synchronous-timeout Tier-0 RPC command is in flight.
func (m *Model) Tier0Loading() bool { return m.tier0Loading }

// AsyncEnrichmentEnabled reports whether background System-1 enrichment is active.
func (m *Model) AsyncEnrichmentEnabled() bool { return m.asyncEnrichment }

// ActiveFilter returns the active live table filter text.
func (m *Model) ActiveFilter() string { return m.canvas.activeFilter }

// ChatDraft returns the current unsent text in the Kopilot textarea composer.
func (m *Model) ChatDraft() string { return m.kopilot.chatInput.Value() }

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
	m.syncLayoutAndCaches()
	return cmd
}

// Update handles terminal resizing, SSH bracketed pastes, dual-lane async results, and keys,
// then refreshes cached LayoutMetrics, widget dimensions, and prepared sub-model render caches
// so View() stays strictly pure and zero-mutation.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.updateInternal(msg)
	m.syncLayoutAndCaches()
	return next, cmd
}

func (m *Model) updateInternal(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if msg.Width != m.width || msg.Height != m.height {
			m.draggingDivider = false
			m.sel.clearSelection()
			m.sel.resetClickStreak()
		}
		m.width = msg.Width
		m.height = msg.Height
		if !m.userToggledDrawer && msg.Width > 0 {
			m.drawerOpen = msg.Width >= drawerOpenMinWidth
		}
		m.syncLayoutAndCaches()
		return m, nil

	case tea.BlurMsg:
		m.draggingDivider = false
		if m.sel.state.dragging {
			m.sel.state.dragging = false
			if !m.sel.state.hasRange {
				m.sel.clearSelection()
			}
		}
		if m.overlays.kind == OverlaySecretDecode || m.overlays.secret.Active() {
			m.wipeAndCloseSecretOverlay("Local secret view wiped on terminal blur")
		}
		return m, nil

	case tea.MouseWheelMsg:
		return m.handleMouseWheel(msg)

	case tea.MouseClickMsg:
		m.pinConfirmReturn()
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

	case confirmReturnTickMsg:
		return m.handleConfirmReturnTick(msg)

	case watchNotifyMsg:
		return m.handleWatchNotify(msg)

	case logStreamOpenedMsg:
		return m.handleLogStreamOpened(msg)

	case logChunkMsg:
		return m.handleLogChunk(msg)

	case logStreamClosedMsg:
		return m.handleLogStreamClosed(msg)

	case secretDecodeDoneMsg:
		return m.handleSecretDecodeDone(msg)

	case secretIdleTickMsg:
		return m.handleSecretIdleTick(msg)

	case remoteExecPreparedMsg:
		return m.handleRemoteExecPrepared(msg)

	case RemoteExecDoneMsg:
		return m.handleRemoteExecDone(msg)

	case sessionHistoryLoadedMsg:
		return m.handleSessionHistoryLoaded(msg)

	case ollamaTagsLoadedMsg:
		return m.handleOllamaTagsLoaded(msg)

	case connectProbeDoneMsg:
		return m.handleConnectProbeDone(msg)

	case tea.PasteMsg:
		return m.handlePaste(msg)

	case tea.KeyPressMsg:
		return m.handleKeyPress(msg)
	}

	return m, nil
}

func (m *Model) syncLayoutAndCaches() {
	ws := m.effectiveHeaderWorkspace()
	m.activePortForwards = m.countActivePortForwards(ws.ClusterContext)
	key := m.makeLayoutCacheKey(ws)
	if !m.layoutValid || m.layoutKey != key {
		m.layout = computeLayoutMetrics(key, ws)
		m.layoutKey = key
		m.layoutValid = true
	}
	lm := m.layout
	if m.drawerOpen && lm.ChatInputW > 0 && lm.ChatInputH > 0 {
		m.kopilot.syncComposerSnapshot(lm.ChatInputW, lm.ChatInputH, m.focus == FocusChat, m.theme)
	}
	m.palette.syncInputSnapshots(m.focus)
	if lm.CanvasInnerW > 0 && lm.CanvasInnerH > 0 {
		m.canvas.ensurePrepared(ws.PolicyMode, lm.CanvasFramed, m.wrapLines, m.theme, lm.CanvasInnerW, lm.CanvasInnerH)
		if !m.canvas.isTableListMode() {
			maxS := m.canvas.maxScrollOffset(ws.PolicyMode, lm.CanvasFramed, m.wrapLines, m.theme, lm.CanvasInnerW, lm.CanvasInnerH)
			m.canvas.scrollOffset = min(max(m.canvas.scrollOffset, 0), maxS)
		}
	}
	if m.drawerOpen && lm.KopilotInnerW > 0 && lm.KopilotChatH > 0 {
		maxB := m.kopilot.maxScrollBack(m.aiStreaming, m.activeKopilotLabel(), lm.KopilotInnerW, lm.KopilotChatH, m.theme, m.mdCache)
		m.kopilot.scrollBack = min(max(m.kopilot.scrollBack, 0), maxB)
	}
	if m.overlays.kind != OverlayNone && lm.OverlayW > 0 && lm.OverlayH > 0 {
		if m.overlays.kind == OverlayConnect {
			m.overlays.connect.syncInputSnapshots(lm.OverlayW)
		}
		m.overlays.syncSearchInputSnapshot()
		m.overlays.ensurePrepared(m.keyMap, ws, m.redactionMode, m.version, m.theme, lm.OverlayW, lm.OverlayH)
		maxO := m.overlays.maxScrollOffset(m.keyMap, ws, m.redactionMode, m.version, m.viewsDir, m.canvas.currentView, m.theme, lm.OverlayW, lm.OverlayH)
		m.overlays.scroll = min(max(m.overlays.scroll, 0), maxO)
	}
}

func (m *Model) syncChatInputDimensions() {
	ws := m.effectiveHeaderWorkspace()
	lm := m.currentLayout(ws)
	if m.drawerOpen && lm.ChatInputW > 0 && lm.ChatInputH > 0 {
		m.kopilot.syncInputDims(lm.ChatInputW, lm.ChatInputH)
	}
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

	if msg.isLiveRefresh && !clusterChanged && m.sel.state.active() && m.sel.state.pane == SelectionPaneCanvas {
		return m, m.armLiveRefreshCmd(true)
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
		if msg.isLiveRefresh && !m.livePaused && m.isCurrentViewLive() {
			return m, m.armLiveRefreshCmd(true)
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
	if liveCmd := m.armLiveRefreshCmd(msg.isLiveRefresh && !clusterChanged); liveCmd != nil {
		cmds = append(cmds, liveCmd)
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
	if msg.err != nil || msg.result == nil || m.canvas.currentView == nil {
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
		cloned := *m.canvas.currentView
		cloned.Chips = mergeEnrichedChips(m.canvas.currentView.Chips, msg.result.Chips)
		m.canvas.currentView = &cloned
		m.canvas.invalidateAllCaches()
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

func (m *Model) onClusterSwitched() {
	m.wipeAndCloseSecretOverlay("")
	m.stopLogStream()
	m.stopWatchSubscription()
	m.cancelRemotePrep()
	m.sel.clearSelection()
	m.sel.resetClickStreak()
	m.scrubPendingConfirmations()
	m.canvas.viewHistory = nil
	m.canvas.invalidateAllCaches()
	m.palette.clearOnClusterSwitch()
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
					strings.Contains(lowNotice, "missing") ||
					strings.Contains(lowNotice, "credentials.yaml") ||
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
	return m.canvas.currentView != nil &&
		m.canvas.currentView.Kind == engine.ViewDiffConfirmation &&
		m.canvas.currentView.PendingConfirmation != nil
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
	m.canvas.currentView = clearViewPending(m.canvas.currentView)
	for i := range m.canvas.viewHistory {
		m.canvas.viewHistory[i].View = clearViewPending(m.canvas.viewHistory[i].View)
	}
	m.canvas.invalidatePrepared()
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

func (m *Model) handlePaste(msg tea.PasteMsg) (tea.Model, tea.Cmd) {
	if m.overlays.kind != OverlayNone {
		if m.overlays.kind == OverlayConnect {
			return m.handleConnectOverlayPaste(msg.Content)
		}
		if m.overlays.searchInputActive {
			m.insertSingleLinePaste(&m.overlays.searchInput, msg.Content)
			m.overlays.searchQuery = m.overlays.searchInput.Value()
			m.overlays.searchMatchIdx = 0
			m.overlays.preparedValid = false
			m.scrollOverlayToSearchMatch()
		}
		return m, nil
	}
	m.sel.clearSelection()
	m.sel.resetClickStreak()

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
		m.insertSingleLinePaste(&m.palette.cmdInput, msg.Content)
		m.palette.cmdHistory.ResetBrowse()
		m.palette.resetNav()
		return m, nil
	case FocusFilter:
		m.insertSingleLinePaste(&m.palette.filterInput, msg.Content)
		if m.palette.filterTarget == filterTargetKopilot {
			m.applyKopilotSearchValue(m.palette.filterInput.Value())
		} else {
			m.applyCanvasSearchValue(m.palette.filterInput.Value())
			m.syncActiveResourceForView(m.canvas.currentView)
		}
		return m, nil
	default:
		return m, nil
	}
}

func (m *Model) handleKeyPress(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if handled, next, cmd := m.handleConfirmReturnKey(msg); handled {
		return next, cmd
	}
	var action KeyAction
	if m.overlays.kind != OverlayNone {
		action = ResolveOverlayKeyWithSearch(
			m.overlays.kind,
			msg,
			m.keyMap,
			m.overlays.searchInputActive,
			strings.TrimSpace(m.overlays.searchQuery) != "",
		)
	} else {
		action = ResolveKey(m.overlays.kind, m.focus, msg, m.keyMap)
	}

	switch action {
	case ActionCtrlC:
		m.sel.clearSelection()
		m.sel.resetClickStreak()
		return m.handleCtrlC()
	case ActionRedraw:
		m.layoutValid = false
		m.canvas.invalidatePrepared()
		m.overlays.preparedValid = false
		return m, tea.Batch(tea.ClearScreen, tea.RequestWindowSize)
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

	if m.overlays.kind != OverlayNone {
		return m.handleOverlayKey(action, msg)
	}

	if m.focus == FocusCanvas && action == ActionCanvasEsc && m.sel.state.hasSelection() {
		m.sel.clearSelection()
		m.sel.resetClickStreak()
		m.statusMsg = "Selection cleared"
		return m, nil
	}
	if m.focus == FocusChat && action == ActionBlurToCanvas && m.sel.state.hasSelection() {
		m.sel.clearSelection()
		m.sel.resetClickStreak()
		m.statusMsg = "Selection cleared"
		return m, nil
	}
	if action != ActionCopy {
		m.sel.clearSelection()
		m.sel.resetClickStreak()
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
		if m.canvas.currentView.PendingConfirmation.HasPDBBlocker {
			m.statusMsg = "PDB blocker active — press 'f' to force apply or 'x'/Esc to reject"
			return true, m, nil
		}
		next, cmd := m.dispatchConfirm(true, false, "approved in TUI")
		return true, next, cmd
	case k == "f":
		pending := m.canvas.currentView.PendingConfirmation
		if engine.NormalizeConfirmationKind(pending.Kind) != engine.ConfirmKindPatch || !pending.HasPDBBlocker {
			return true, m, nil
		}
		next, cmd := m.dispatchConfirm(true, true, "force-approved in TUI")
		return true, next, cmd
	case k == "x":
		next, cmd := m.dispatchConfirm(false, false, "rejected in TUI")
		return true, next, cmd
	case action == ActionCanvasEsc:
		if m.canvas.activeFilter != "" {
			m.clearFilterState()
			m.canvas.cursor = 0
			m.syncActiveResourceForView(m.canvas.currentView)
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
	pending := m.canvas.currentView.PendingConfirmation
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
			switch m.confirmInFlightKind {
			case engine.ConfirmKindLocalCommand:
				m.statusMsg = "Cancelling local command (press Ctrl-C again to force escape)..."
			case engine.ConfirmKindMCPCall:
				m.statusMsg = "Cancelling GCP MCP call (press Ctrl-C again to force escape)..."
			default:
				m.statusMsg = "Cancelling rollout watch (press Ctrl-C again to force escape)..."
			}
			return m, nil
		}
		m.cancelBothLanes(false)
		m.statusMsg = "Confirmation cancelled (press Ctrl-C again to quit)"
		return m, nil
	}
	hadActive := m.aiStreaming || m.tier0Loading || m.logFollowing || m.connectCancel != nil
	if !hadActive {
		m.cancelBothLanes(false)
		return m, tea.Quit
	}
	wasAI := m.aiStreaming
	wasT0 := m.tier0Loading
	wasLog := m.logFollowing
	wasConnect := m.connectCancel != nil
	m.cancelBothLanes(wasAI)
	switch {
	case wasAI:
		m.statusMsg = "AI stream cancelled"
	case wasT0:
		m.statusMsg = "Tier-0 request cancelled"
	case wasLog:
		m.statusMsg = "Log stream cancelled"
	case wasConnect:
		m.statusMsg = "Kopilot connection probe cancelled"
	}
	return m, nil
}

func (m *Model) cancelBothLanes(appendChatCancel bool) {
	m.cancelAI(appendChatCancel)
	m.cancelTier0()
	m.cancelEnrich()
	m.cancelSessionLoad()
	m.stopLogStream()
	m.stopWatchSubscription()
	m.cancelRemotePrep()
	m.cancelConnect()
	m.wipeAndCloseSecretOverlay("")
	m.sel.cancelCopy()
}

func (m *Model) cancelConnect() {
	if m.connectCancel != nil {
		m.connectCancel()
		m.connectCancel = nil
	}
	m.connectReqID++
	if m.ollamaProbeCancel != nil {
		m.ollamaProbeCancel()
		m.ollamaProbeCancel = nil
	}
	m.ollamaProbeReqID++
	m.overlays.connect.probing = false
	m.overlays.connect.ollamaLoading = false
}

func (m *Model) startOllamaProbe(conn KopilotConnector) tea.Cmd {
	if m.ollamaProbeCancel != nil {
		m.ollamaProbeCancel()
	}
	m.ollamaProbeReqID++
	reqCtx, cancel := context.WithTimeout(m.baseCtx, DefaultOllamaProbeTimeout)
	m.ollamaProbeCancel = cancel
	m.overlays.connect.ollamaLoading = true
	return probeOllamaModelsCmd(reqCtx, cancel, m.ollamaProbeReqID, conn)
}

func (m *Model) startConnectProbe(conn KopilotConnector, req engine.ConnectRequest) tea.Cmd {
	if m.connectCancel != nil {
		m.connectCancel()
	}
	m.connectReqID++
	reqCtx, cancel := context.WithTimeout(m.baseCtx, DefaultConnectProbeTimeout)
	m.connectCancel = cancel
	m.overlays.connect.probing = true
	m.overlays.connect.errMsg = ""
	return connectKopilotCmd(reqCtx, cancel, m.connectReqID, conn, req)
}

func (m *Model) handleOllamaTagsLoaded(msg ollamaTagsLoadedMsg) (tea.Model, tea.Cmd) {
	if msg.reqID != m.ollamaProbeReqID || m.overlays.kind != OverlayConnect {
		return m, nil
	}
	m.ollamaProbeCancel = nil
	m.overlays.connect.setOllamaModels(msg.models, msg.err)
	return m, nil
}

func (m *Model) handleConnectProbeDone(msg connectProbeDoneMsg) (tea.Model, tea.Cmd) {
	if msg.reqID != m.connectReqID || m.overlays.kind != OverlayConnect {
		return m, nil
	}
	m.connectCancel = nil
	m.overlays.connect.probing = false
	if msg.err != nil {
		errText := m.overlays.connect.sanitizeErrorText(msg.err.Error())
		m.overlays.connect.errMsg = errText
		m.statusMsg = "Connect failed: " + errText
		return m, nil
	}

	ws := msg.result.Workspace
	if m.disp != nil {
		dispWS := m.disp.Workspace()
		if strings.TrimSpace(ws.ClusterContext) == "" {
			ws.ClusterContext = dispWS.ClusterContext
		}
		if strings.TrimSpace(ws.Namespace) == "" {
			ws.Namespace = dispWS.Namespace
		}
		if ws.PolicyMode == "" {
			ws.PolicyMode = dispWS.PolicyMode
		}
		if strings.TrimSpace(ws.ActiveKopilotProfile) == "" {
			ws.ActiveKopilotProfile = dispWS.ActiveKopilotProfile
		}
		if strings.TrimSpace(ws.ActiveKopilotModel) == "" {
			ws.ActiveKopilotModel = dispWS.ActiveKopilotModel
		}
		if rm := strings.TrimSpace(dispWS.ActiveRouterModel); rm != "" &&
			(strings.TrimSpace(ws.ActiveRouterModel) == "" || (strings.EqualFold(strings.TrimSpace(ws.ActiveRouterModel), "off") && !strings.EqualFold(rm, "off"))) {
			ws.ActiveRouterModel = dispWS.ActiveRouterModel
		}
	}

	standaloneS1 := msg.result.Profile.Provider == engine.ProviderGeminiDecision ||
		(strings.TrimSpace(msg.result.Profile.Model) == "" && msg.result.RouterProfile != nil)
	if !standaloneS1 {
		if strings.TrimSpace(ws.ActiveKopilotModel) == "" && strings.TrimSpace(msg.result.Profile.Model) != "" {
			ws.ActiveKopilotModel = msg.result.Profile.Model
		}
		if strings.TrimSpace(ws.ActiveKopilotProfile) == "" && strings.TrimSpace(msg.result.Profile.Name) != "" {
			ws.ActiveKopilotProfile = msg.result.Profile.Name
		}
	}
	if strings.TrimSpace(ws.ActiveRouterModel) == "" || strings.EqualFold(strings.TrimSpace(ws.ActiveRouterModel), "off") {
		switch {
		case msg.result.RouterProfile != nil && strings.TrimSpace(msg.result.RouterProfile.Model) != "":
			ws.ActiveRouterModel = msg.result.RouterProfile.Model
		case standaloneS1 && strings.TrimSpace(msg.result.Profile.Model) != "":
			ws.ActiveRouterModel = msg.result.Profile.Model
		}
	}

	m.reconcileWorkspaceState(ws, false)
	if !isKopilotLabelUnconfigured(m.activeKopilotLabel()) {
		lowNotice := strings.ToLower(m.startupNotice)
		if strings.Contains(lowNotice, "tier-0 mode: s2 profile") ||
			strings.Contains(lowNotice, "api key") ||
			strings.Contains(lowNotice, "missing") ||
			strings.Contains(lowNotice, "credentials.yaml") ||
			strings.Contains(lowNotice, "system 2 disabled") {
			m.startupNotice = ""
		}
	}
	prior := m.overlays.close()
	if standaloneS1 && isKopilotLabelUnconfigured(m.activeKopilotLabel()) {
		m.setFocus(prior)
	} else {
		m.drawerOpen = true
		m.userToggledDrawer = true
		m.setFocus(FocusChat)
		m.syncChatInputDimensions()
	}
	m.clampAllScrollOffsets()
	if standaloneS1 {
		s1Model := msg.result.Profile.Model
		if msg.result.RouterProfile != nil && strings.TrimSpace(msg.result.RouterProfile.Model) != "" {
			s1Model = msg.result.RouterProfile.Model
		}
		m.statusMsg = fmt.Sprintf("Decision Router (S1) connected: + S1 %s", SanitizeInline(s1Model))
	} else {
		m.statusMsg = fmt.Sprintf("Kopilot connected: %s (%s)", SanitizeInline(msg.result.Profile.Model), SanitizeInline(msg.result.Profile.Provider))
		if msg.result.RouterProfile != nil && strings.TrimSpace(msg.result.RouterProfile.Model) != "" {
			m.statusMsg += " + S1 " + SanitizeInline(msg.result.RouterProfile.Model)
		}
	}
	return m, nil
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

func (m *Model) clampAllScrollOffsets() {
	m.kopilot.scrollBack = min(max(m.kopilot.scrollBack, 0), m.kopilotMaxScrollBack())
	m.canvas.scrollOffset = min(max(m.canvas.scrollOffset, 0), m.canvasMaxScrollOffset())
	m.overlays.scroll = min(max(m.overlays.scroll, 0), m.overlayMaxScrollOffset())
}

func (m *Model) setFocus(next FocusMode) {
	if next != FocusCanvas {
		m.pinConfirmReturn()
	}
	m.focus = next
	if next == FocusCommand {
		m.palette.cmdInput.Focus()
	} else {
		m.palette.cmdInput.Blur()
	}
	if next == FocusFilter {
		m.palette.filterInput.Focus()
	} else {
		m.palette.filterInput.Blur()
	}
	if next == FocusChat {
		m.syncChatInputDimensions()
		m.kopilot.chatInput.Focus()
	} else {
		m.kopilot.chatInput.Blur()
	}
}

func (m *Model) activeChips() []engine.ActionChip {
	if m.canvas.currentView != nil {
		return m.canvas.currentView.Chips
	}
	return m.kopilot.activeChipsFromHistory()
}

func (m *Model) handleChip(idx int) (tea.Model, tea.Cmd) {
	chips := m.activeChips()
	if idx < 0 || idx >= len(chips) {
		return m, nil
	}
	chip := chips[idx]
	target := m.snapshotActiveResource()
	// Live-target chips (Deep RCA) resolve against the current cursor row at click time.
	chip.Command = engine.ExpandSelectedTargetCommand(chip.Command, target)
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
		id:      fmt.Sprintf("chip-%d", len(m.kopilot.entries)+1),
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
	if m.aiStreaming && isStateMutatingTier0Command(act.Input) {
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
	if !isLiveRefresh || !m.aiStreaming {
		m.statusMsg = "Running " + SanitizeInline(originCmd) + "..."
	}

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
	m.kopilot.resetStreamBuffers()
	reqCtx, cancel := context.WithCancel(m.baseCtx)
	m.aiCancel = cancel
	prevCluster := m.disp.Workspace().ClusterContext
	if act.Kind == engine.ActionConfirm {
		m.confirmInFlight = true
		m.confirmCancelRequested = false
		kind := engine.ConfirmKindPatch
		if m.canvas.currentView != nil && m.canvas.currentView.PendingConfirmation != nil {
			kind = engine.NormalizeConfirmationKind(m.canvas.currentView.PendingConfirmation.Kind)
		}
		m.confirmInFlightKind = kind
		if act.Confirm != nil && act.Confirm.Approved {
			switch kind {
			case engine.ConfirmKindLocalCommand:
				m.statusMsg = "Running approved local command..."
			case engine.ConfirmKindMCPCall:
				m.statusMsg = "Executing approved GCP MCP tool..."
			default:
				m.statusMsg = "Applying approved patch & watching rollout..."
			}
		} else {
			switch kind {
			case engine.ConfirmKindLocalCommand:
				m.statusMsg = "Rejecting pending local command..."
			case engine.ConfirmKindMCPCall:
				m.statusMsg = "Rejecting pending GCP MCP tool..."
			default:
				m.statusMsg = "Rejecting pending patch..."
			}
		}
	} else {
		m.confirmInFlight = false
		m.confirmInFlightKind = ""
		m.confirmCancelRequested = false
		m.scrubPendingConfirmations()
		m.statusMsg = "Kopilot streaming..."
	}

	ch, cmd := startAIStreamCmd(reqCtx, cancel, reqID, m.disp, act, prevCluster)
	m.aiCh = ch
	return m, cmd
}

// View renders the complete terminal frame with AltScreen=true, mouse reporting state,
// and SGR-only sanitized lines. Strictly pure: performs zero mutations on Model or widgets.
func (m *Model) View() tea.View {
	var v tea.View
	v.AltScreen = true
	if m.mouseEnabled {
		v.MouseMode = tea.MouseModeCellMotion
	} else {
		v.MouseMode = tea.MouseModeNone
	}
	v.ReportFocus = m.mouseEnabled || m.overlays.kind == OverlaySecretDecode

	if m.width <= 0 || m.height <= 0 {
		v.SetContent("")
		return v
	}

	ws := m.effectiveHeaderWorkspace()
	lm := m.currentLayout(ws)

	topLines := make([]string, 0, lm.TopChromeLines)
	topLines = append(topLines, lm.HeaderLines...)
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
		rawCmd := m.palette.cmdInput.Value()
		cmdMatch = MatchPalette(rawCmd, m.palette.cursor, m.palette.cache)
		cmdLine := m.palette.cmdView
		if cmdMatch.GhostSuffix != "" {
			cmdLine += FormatGhostSuffix(cmdMatch.GhostSuffix, m.theme)
		}
		topLines = append(topLines, clipToWidth(StripNonSGR(cmdLine), m.width))
	case FocusFilter:
		topLines = append(topLines, clipToWidth(m.palette.filterView, m.width))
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
	if m.overlays.kind != OverlayNone {
		res := m.overlays.renderReadOnly(m.keyMap, ws, m.redactionMode, m.version, m.viewsDir, m.canvas.currentView, m.theme, m.width, bodyH)
		middleLines = strings.Split(res.Content, "\n")
	} else {
		middleLines = m.renderWorkspaceBody(ws, lm, bodyH)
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

func (m *Model) pathBreadcrumb() string {
	return m.canvas.pathBreadcrumb(m.initialView)
}

func (m *Model) effectiveSplitPct() int {
	return effectiveSplitPctVal(m.splitPct)
}

func (m *Model) handleResizeAction(action KeyAction) (tea.Model, tea.Cmd) {
	if !m.drawerOpen || m.width < splitMinWidth {
		m.statusMsg = "Split resize requires open Kopilot drawer (width >= 60)"
		return m, nil
	}
	cur := m.effectiveSplitPct()
	minBoundPct, maxBoundPct := splitPctBoundsForWidth(m.width)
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
	m.sel.clearSelection()
	m.sel.resetClickStreak()
	m.syncChatInputDimensions()
	m.clampAllScrollOffsets()
	m.statusMsg = fmt.Sprintf("Split: %d%% / %d%%", m.splitPct, 100-m.splitPct)
	return m, nil
}

func (m *Model) now() time.Time {
	if m.nowFunc != nil {
		return m.nowFunc()
	}
	return time.Now()
}

func (m *Model) remoteExecutor() engine.RemoteExecutor {
	if m.remoteExecOpt != nil {
		return m.remoteExecOpt
	}
	if p, ok := m.disp.(RemoteExecutorProvider); ok && p != nil {
		return p.RemoteExecutor()
	}
	return nil
}

func (m *Model) portForwardManager() engine.PortForwardManager {
	if m.pfMgrOpt != nil {
		return m.pfMgrOpt
	}
	if p, ok := m.disp.(PortForwardProvider); ok && p != nil {
		return p.PortForwardManager()
	}
	return nil
}

func (m *Model) watchNotifier() engine.WatchChangeNotifier {
	if m.watchNotifierOpt != nil {
		return m.watchNotifierOpt
	}
	if m.ctxMgr != nil {
		if r, err := m.ctxMgr.CurrentReader(); err == nil && r != nil {
			if wn, ok := r.(engine.WatchChangeNotifier); ok {
				return wn
			}
		}
	}
	if wn, ok := m.disp.(engine.WatchChangeNotifier); ok {
		return wn
	}
	return nil
}

func (m *Model) effectiveSecretIdleTTL() time.Duration {
	if m.secretIdleTTL > 0 {
		return m.secretIdleTTL
	}
	return DefaultSecretOverlayIdleTTL
}

func (m *Model) effectiveWatchDebounce() time.Duration {
	if m.watchDebounce > 0 {
		return m.watchDebounce
	}
	return DefaultWatchDebounce
}

func (m *Model) countActivePortForwards(ctxName string) int {
	pfMgr := m.portForwardManager()
	if pfMgr == nil {
		return 0
	}
	count := 0
	for _, info := range pfMgr.List(ctxName) {
		if info.Internal || strings.EqualFold(strings.TrimSpace(info.Status), "stopped") {
			continue
		}
		count++
	}
	return count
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

func (m *Model) renderWorkspaceBody(ws engine.WorkspaceState, lm LayoutMetrics, bodyH int) []string {
	renderCanvasPane := func(w, h int) []string {
		useFrame := w >= 12 && h >= 5
		iw, ih := w, h
		if useFrame {
			iw = w - 2
			ih = h - 2
		}
		selLines, _ := m.canvas.renderSelectableReadOnly(ws.PolicyMode, useFrame, m.wrapLines, m.theme, iw, ih)
		applyHL := m.sel.state.hasSelection() && m.sel.state.pane == SelectionPaneCanvas
		spanW := iw
		if applyHL && m.sel.state.geom.ContentW > 0 {
			spanW = min(iw, m.sel.state.geom.ContentW)
		}
		inner := make([]string, len(selLines))
		for i, sl := range selLines {
			if applyHL {
				if startCol, endCol, ok := m.sel.state.rowSpan(i, spanW); ok {
					inner[i] = HighlightStyledLine(sl.Styled, startCol, endCol, iw, m.theme)
					continue
				}
			}
			inner[i] = sl.Styled
		}
		if !useFrame {
			return padLineSlice(inner, w, h)
		}
		title := FormatPaneTitle(m.canvas.currentView, ws)
		badge := m.formatLeftPaneBadge()
		return renderFramedPanel(title, badge, inner, m.focus != FocusChat, m.theme, w, h)
	}

	if !m.drawerOpen {
		return renderCanvasPane(m.width, bodyH)
	}

	if !lm.SplitActive {
		if m.focus == FocusChat {
			return m.renderKopilotPane(ws, m.width, bodyH)
		}
		return renderCanvasPane(m.width, bodyH)
	}

	leftW := lm.CanvasOuterW
	rightW := lm.KopilotOuterW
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
