package tui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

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
	Dispatcher          Dispatcher
	InitialView         string
	RedactionMode       engine.RedactionMode
	S1Label             string
	S2Label             string
	Version             string
	K9sSkinsDir         string
	StartupNotice       string
	Tier0Timeout        time.Duration
	AsyncEnrichment     bool
	EnrichTimeout       time.Duration
	AutoRefreshInterval time.Duration
	BaseCtx             context.Context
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

	theme   Theme
	keyMap  KeyMap
	mdCache *MarkdownCache

	width             int
	height            int
	drawerOpen        bool
	userToggledDrawer bool

	focus         FocusMode
	overlay       OverlayKind
	priorFocus    FocusMode
	overlayScroll int

	currentView  *engine.ViewSpec
	viewHistory  []ViewHistoryEntry
	cursor       int
	scrollOffset int
	activeFilter string
	originCmd    string
	originTarget *engine.ResourceRef

	cmdInput    textinput.Model
	filterInput textinput.Model
	chatInput   textarea.Model

	chatEntries       []chatEntry
	chatScrollBack    int
	streamingThoughts string
	streamingText     string
	streamTools       []string
	streamToolSteps   []toolTraceStep

	runID      string
	sessionSeq uint64
	sessionID  string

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
	m := &Model{
		disp:                opts.Dispatcher,
		baseCtx:             baseCtx,
		initialView:         initView,
		redactionMode:       redMode,
		s1Label:             nonEmpty(SanitizeInline(opts.S1Label), "off"),
		s2Label:             nonEmpty(SanitizeInline(opts.S2Label), "unconfigured"),
		version:             nonEmpty(SanitizeInline(opts.Version), DefaultVersion),
		startupNotice:       SanitizeInline(opts.StartupNotice),
		tier0Timeout:        t0Timeout,
		asyncEnrichment:     opts.AsyncEnrichment,
		enrichTimeout:       enTimeout,
		autoRefreshInterval: opts.AutoRefreshInterval,
		theme:               LoadTheme(opts.K9sSkinsDir),
		keyMap:              DefaultKeyMap(),
		mdCache:             NewMarkdownCache(),
		focus:               FocusCanvas,
		priorFocus:          FocusCanvas,
		cmdInput:            cmdIn,
		filterInput:         fltIn,
		chatInput:           ta,
		runID:               runID,
		sessionSeq:          1,
		sessionID:           formatSessionID(opts.Dispatcher, runID, 1),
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
			ctxName = SanitizeInline(c)
		}
	}
	if runID == "" {
		return fmt.Sprintf("tui-%s-%d", ctxName, seq)
	}
	return fmt.Sprintf("tui-%s-%s-%d", ctxName, runID, seq)
}

func (m *Model) rotateSessionID() {
	m.sessionSeq++
	m.sessionID = formatSessionID(m.disp, m.runID, m.sessionSeq)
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
		m.width = msg.Width
		m.height = msg.Height
		if !m.userToggledDrawer && msg.Width > 0 {
			m.drawerOpen = msg.Width >= drawerOpenMinWidth
		}
		return m, nil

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

	if m.disp != nil && m.disp.Workspace().ClusterContext != msg.prevCluster {
		m.onClusterSwitched()
		msg.pushHistory = false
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
		m.currentView.Chips = mergeEnrichedChips(m.currentView.Chips, msg.result.Chips)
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
	if m.aiStreaming || m.tier0Loading || m.focus == FocusCommand || m.focus == FocusFilter || m.overlay != OverlayNone {
		m.liveTickSeq++
		return m, scheduleLiveTickCmd(m.liveTickSeq, m.autoRefreshInterval)
	}
	return m.handleRefresh()
}

func (m *Model) handleAIDelta(msg aiDeltaMsg) (tea.Model, tea.Cmd) {
	if msg.reqID != m.aiReqID {
		return m, nil
	}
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

	if msg.view == nil || isNarrativeOnlyAIView(msg.view) {
		if clusterChanged {
			m.clearStaleCanvas()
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
	m.chatScrollBack = 0
}

func (m *Model) onClusterSwitched() {
	m.scrubPendingConfirmations()
	m.viewHistory = nil
	m.clearFilterState()
	m.clearEnrichState()
	m.liveTickSeq++
	m.rotateSessionID()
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

	nonInPlace := pushHistory || (m.currentView == nil) || (view.Kind != m.currentView.Kind) || (originCmd != m.originCmd)
	if nonInPlace {
		m.clearFilterState()
		m.clearEnrichState()
		m.liveTickSeq++
		if isLiveDashCmd(originCmd) {
			m.livePaused = false
		}
		m.cursor = 0
		m.scrollOffset = 0
	} else {
		m.cursor = m.clampCursorForView(view, m.cursor)
	}

	m.currentView = view
	m.originCmd = originCmd
	m.originTarget = cloneResourceRef(originTarget)
	m.syncActiveResourceForView(view)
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
		case TableSubModeContextList:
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

	switch m.focus {
	case FocusCanvas:
		m.drawerOpen = true
		m.userToggledDrawer = true
		m.setFocus(FocusChat)
		m.insertChatPaste(msg.Content)
		return m, nil
	case FocusChat:
		m.insertChatPaste(msg.Content)
		return m, nil
	case FocusCommand:
		m.insertSingleLinePaste(&m.cmdInput, msg.Content)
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
		if action == ActionIgnore {
			return m, nil
		}
		m.scrollOverlay(action)
		return m, nil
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
		m.overlayScroll++
	case ActionScrollUp:
		m.overlayScroll = max(m.overlayScroll-1, 0)
	case ActionPageDown:
		m.overlayScroll += max(m.height/2, 5)
	case ActionPageUp:
		m.overlayScroll = max(m.overlayScroll-max(m.height/2, 5), 0)
	case ActionScrollTop:
		m.overlayScroll = 0
	case ActionScrollBottom:
		m.overlayScroll = 1 << 20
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
		m.chatInput.Focus()
	} else {
		m.chatInput.Blur()
	}
}

func (m *Model) handleCommandKey(action KeyAction, msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch action {
	case ActionCancelInput:
		m.cmdInput.Reset()
		m.setFocus(FocusCanvas)
		return m, nil
	case ActionSubmit:
		raw := strings.TrimSpace(m.cmdInput.Value())
		m.cmdInput.Reset()
		m.setFocus(FocusCanvas)
		if raw == "" {
			return m, nil
		}
		norm := ":" + strings.TrimPrefix(raw, ":")
		return m.dispatchTier0(
			engine.Action{Kind: engine.ActionCLI, Input: norm},
			norm,
			nil,
			true,
		)
	case ActionDelegateInput:
		var cmd tea.Cmd
		m.cmdInput, cmd = m.cmdInput.Update(msg)
		return m, cmd
	default:
		return m, nil
	}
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
		m.userToggledDrawer = true
		m.setFocus(FocusCanvas)
		return m, nil
	case ActionBlurToCanvas:
		m.setFocus(FocusCanvas)
		return m, nil
	case ActionSwitchFocus:
		m.setFocus(FocusCanvas)
		return m, nil
	case ActionPageUp:
		m.chatScrollBack += 5
		return m, nil
	case ActionPageDown:
		m.chatScrollBack = max(m.chatScrollBack-5, 0)
		return m, nil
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
			return m.dispatchTier0(
				engine.Action{Kind: engine.ActionShortcut, Input: trimmed, Deep: false},
				trimmed,
				nil,
				true,
			)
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
		if m.width < drawerOpenMinWidth {
			m.drawerOpen = true
			m.setFocus(FocusChat)
		} else {
			m.drawerOpen = !m.drawerOpen
		}
		return m, nil
	case ActionSwitchFocus, ActionFocusChat:
		m.drawerOpen = true
		m.userToggledDrawer = true
		m.setFocus(FocusChat)
		return m, nil
	case ActionOpenCommand:
		m.cmdInput.Reset()
		m.setFocus(FocusCommand)
		return m, nil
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
	case ActionRefresh:
		return m.handleRefresh()
	case ActionToggleLive:
		return m.handleToggleLive()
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
	m.scrollOffset = max(m.scrollOffset+delta, 0)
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
		m.scrollOffset = 1 << 20
	}
	return m, nil
}

func (m *Model) dispatchTier0Target(verb string) (tea.Model, tea.Cmd) {
	target := m.snapshotActiveResource()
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
	return m.dispatchTier0(
		engine.Action{Kind: kind, Input: m.originCmd, Target: target, Deep: false},
		m.originCmd,
		target,
		false,
	)
}

func (m *Model) handleChip(idx int) (tea.Model, tea.Cmd) {
	if m.currentView == nil || idx < 0 || idx >= len(m.currentView.Chips) {
		return m, nil
	}
	chip := m.currentView.Chips[idx]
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
	if m.disp == nil {
		return m, nil
	}
	if m.aiStreaming {
		m.statusMsg = "AI stream active — press Ctrl-C to cancel first"
		return m, nil
	}
	m.cancelTier0()
	m.tier0ReqID++
	reqID := m.tier0ReqID
	m.tier0Loading = true
	reqCtx, cancel := context.WithTimeout(m.baseCtx, m.tier0Timeout)
	m.tier0Cancel = cancel
	prevCluster := m.disp.Workspace().ClusterContext
	m.statusMsg = "Running " + SanitizeInline(originCmd) + "..."

	return m, runTier0Cmd(reqCtx, cancel, reqID, m.disp, act, originCmd, originTarget, pushHistory, prevCluster)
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

// View renders the complete terminal frame with AltScreen=true and SGR-only sanitized lines.
func (m *Model) View() tea.View {
	var v tea.View
	v.AltScreen = true

	if m.width <= 0 || m.height <= 0 {
		v.SetContent("")
		return v
	}

	ws := engine.WorkspaceState{PolicyMode: engine.PolicyObserve}
	if m.disp != nil {
		ws = m.disp.Workspace()
	}

	var topLines []string
	topLines = append(topLines, m.renderPersistentHeader(ws)...)
	if m.enrichBanner != "" && m.height >= 10 {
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
	if m.focus == FocusCommand {
		topLines = append(topLines, clipToWidth(SanitizeMultiline(m.cmdInput.View()), m.width))
	} else if m.focus == FocusFilter {
		topLines = append(topLines, clipToWidth(SanitizeMultiline(m.filterInput.View()), m.width))
	}
	if m.startupNotice != "" && m.height >= 6 {
		topLines = append(topLines, lipgloss.NewStyle().
			Foreground(lipgloss.Color(m.theme.StatusHighlight)).
			Bold(true).
			Render(fitPlainCell("! "+m.startupNotice, m.width)))
	}

	var bottomLines []string
	if m.currentView != nil && len(m.currentView.Chips) > 0 && m.height >= 8 {
		bottomLines = append(bottomLines, m.renderChipsBar(m.currentView.Chips))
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
	if m.overlay == OverlayPayload {
		res := RenderPayloadOverlay(PayloadOverlayData{
			Payload:       ws.LastPayload,
			RedactionMode: m.redactionMode,
			PolicyMode:    ws.PolicyMode,
			ClusterCtx:    ws.ClusterContext,
			ScrollOffset:  m.overlayScroll,
		}, m.theme, m.width, bodyH)
		middleLines = strings.Split(res.Content, "\n")
	} else if m.overlay == OverlayHelp {
		res := RenderHelpOverlay(m.keyMap, m.overlayScroll, m.theme, m.width, bodyH)
		middleLines = strings.Split(res.Content, "\n")
	} else {
		middleLines = m.renderWorkspaceBody(ws, bodyH)
	}

	all := make([]string, 0, m.height)
	all = append(all, topLines...)
	all = append(all, middleLines...)
	all = append(all, bottomLines...)
	v.SetContent(clipLines(all, m.width, m.height))
	return v
}

func (m *Model) renderPersistentHeader(ws engine.WorkspaceState) []string {
	if m.width < 96 || m.height < 16 {
		lines := []string{m.renderTopHeader(ws)}
		if m.height >= 12 {
			lines = append(lines, m.renderViewStackBar(ws))
		}
		return lines
	}

	pal := m.theme.Palette()
	barBg := lipgloss.Color(pal.BadgeBg)
	ctxName := nonEmpty(SanitizeInline(ws.ClusterContext), "none")
	ns := nonEmpty(SanitizeInline(ws.Namespace), "all")
	mode := nonEmpty(SanitizeInline(string(ws.PolicyMode)), string(engine.PolicyObserve))
	red := nonEmpty(SanitizeInline(string(m.redactionMode)), string(engine.RedactionSafeProjection))
	sel := "none"
	if ws.ActiveResource != nil && ws.ActiveResource.Name != "" {
		sel = SanitizeInline(ws.ActiveResource.FQN())
	}
	modeColor, s2Color := m.headerStatusColors(ws.PolicyMode, pal)

	logoLines, logoW := renderKaisHeaderLogo(m.theme, m.version, pal.BadgeBg)
	midSep := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.SubtleFg)).Background(barBg).Render(" │ ")
	sep := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.SubtleFg)).Background(barBg).Render(" │ ")
	leftW := max(m.width-logoW-3, 12)

	nsSeg := lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.Fg)).Background(barBg).Render("ns:" + ns)
	modeSeg := lipgloss.NewStyle().Foreground(lipgloss.Color(modeColor)).Background(barBg).Bold(true).Render("mode:" + mode + " ")
	fixedRow0W := 5 + 3 + lipgloss.Width("ns:"+ns) + 3 + lipgloss.Width("mode:"+mode+" ")
	maxCtxW := max(leftW-fixedRow0W, 8)
	ctxLabel := ctxName
	if lipgloss.Width(ctxLabel) > maxCtxW {
		ctxLabel = strings.TrimRight(fitPlainCell(ctxLabel, maxCtxW), " ")
	}
	row0Left := lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.BorderFocus)).Background(barBg).Bold(true).Render(" ctx:"+ctxLabel) +
		sep + nsSeg + sep + modeSeg

	row1Left := lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.Fg)).Background(barBg).Render(" S1:"+m.s1Label) +
		sep + lipgloss.NewStyle().Foreground(lipgloss.Color(s2Color)).Background(barBg).Bold(true).Render("S2:"+m.s2Label) +
		sep + lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Background(barBg).Render("sel:"+sel) +
		sep + lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Background(barBg).Render("red:"+red+" ")

	row2Left := m.renderViewStackContent(ws, pal.BadgeBg, true)

	leftRows := [3]string{row0Left, row1Left, row2Left}
	out := make([]string, 3)
	for i := range 3 {
		cell := clipToWidth(leftRows[i], leftW)
		if lw := lipgloss.Width(cell); lw < leftW {
			cell += lipgloss.NewStyle().Background(barBg).Render(strings.Repeat(" ", leftW-lw))
		}
		out[i] = clipToWidth(cell+midSep+logoLines[i], m.width)
	}
	return out
}

func (m *Model) headerStatusColors(policyMode engine.PolicyMode, pal Palette) (string, string) {
	modeColor := m.theme.StatusAdd
	switch policyMode {
	case engine.PolicyPropose:
		modeColor = m.theme.StatusHighlight
	case engine.PolicyAutoSafe:
		modeColor = m.theme.StatusModify
	}
	s2Color := pal.AccentCyan
	if strings.Contains(m.s2Label, "missing") || m.s2Label == "unconfigured" {
		s2Color = m.theme.StatusHighlight
	}
	return modeColor, s2Color
}

func (m *Model) renderTopHeader(ws engine.WorkspaceState) string {
	pal := m.theme.Palette()
	ctxName := nonEmpty(SanitizeInline(ws.ClusterContext), "none")
	ns := nonEmpty(SanitizeInline(ws.Namespace), "all")
	mode := nonEmpty(SanitizeInline(string(ws.PolicyMode)), string(engine.PolicyObserve))
	red := nonEmpty(SanitizeInline(string(m.redactionMode)), string(engine.RedactionSafeProjection))
	sel := "none"
	if ws.ActiveResource != nil && ws.ActiveResource.Name != "" {
		sel = SanitizeInline(ws.ActiveResource.FQN())
	}

	barBg := lipgloss.Color(pal.BadgeBg)
	sep := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.SubtleFg)).Background(barBg).Render("│")
	mutedChip := func(s string) string {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.Fg)).Background(barBg).Render(s)
	}
	modeColor, s2Color := m.headerStatusColors(ws.PolicyMode, pal)

	parts := []string{
		lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.BorderFocus)).Background(barBg).Bold(true).Render(" ctx:" + ctxName + " "),
		mutedChip(" ns:" + ns + " "),
		lipgloss.NewStyle().Foreground(lipgloss.Color(modeColor)).Background(barBg).Bold(true).Render(" mode:" + mode + " "),
		mutedChip(" S1:" + m.s1Label + " "),
		lipgloss.NewStyle().Foreground(lipgloss.Color(s2Color)).Background(barBg).Bold(true).Render(" S2:" + m.s2Label + " "),
		lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Background(barBg).Render(" sel:" + sel + " "),
		lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Background(barBg).Render(" red:" + red + " "),
	}
	leftLine := strings.Join(parts, sep)
	if m.width >= 48 {
		rightBadge := styleTitle(m.theme).Render(" " + m.version + " · " + BrandCredit + " ")
		rw := lipgloss.Width(rightBadge)
		leftW := max(m.width-rw, 8)
		leftClipped := clipToWidth(leftLine, leftW)
		if lw := lipgloss.Width(leftClipped); lw < leftW {
			leftClipped += lipgloss.NewStyle().Background(barBg).Render(strings.Repeat(" ", leftW-lw))
		}
		return clipToWidth(leftClipped+rightBadge, m.width)
	}
	if lw := lipgloss.Width(leftLine); lw < m.width {
		leftLine += lipgloss.NewStyle().Background(barBg).Render(strings.Repeat(" ", m.width-lw))
	}
	return clipToWidth(leftLine, m.width)
}

func (m *Model) renderViewStackBar(ws engine.WorkspaceState) string {
	pal := m.theme.Palette()
	bg := lipgloss.Color(pal.SurfaceBg)
	line := m.renderViewStackContent(ws, pal.SurfaceBg, false)
	if lw := lipgloss.Width(line); lw < m.width {
		line += lipgloss.NewStyle().Background(bg).Render(strings.Repeat(" ", m.width-lw))
	}
	return clipToWidth(line, m.width)
}

func (m *Model) renderViewStackContent(ws engine.WorkspaceState, bgHex string, compactHints bool) string {
	pal := m.theme.Palette()
	bg := lipgloss.Color(bgHex)
	tierBadge := lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.StatusAdd)).Background(bg).Bold(true).Render(" ● Tier-0 Local")
	switch {
	case m.aiStreaming:
		tierBadge = lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.StatusHighlight)).Background(bg).Bold(true).Render(" ◉ System-2 Thinking")
	case m.tier0Loading:
		tierBadge = lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.BorderFocus)).Background(bg).Bold(true).Render(" ◌ Tier-0 Loading")
	case m.currentView != nil && m.currentView.Tier == engine.TierSystem2Deep:
		tierBadge = lipgloss.NewStyle().Foreground(lipgloss.Color(pal.AccentCyan)).Background(bg).Bold(true).Render(" ◉ System-2 Active")
	}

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

	liveText := ""
	if m.isLiveDashView() {
		if m.livePaused {
			liveText = lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.StatusHighlight)).Background(bg).Bold(true).Render("  ⏸ PAUSED")
		} else {
			liveText = lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.StatusAdd)).Background(bg).Bold(true).Render("  ● LIVE")
		}
	}

	stackText := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Background(bg).Render("  ViewStack: ") +
		lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.Fg)).Background(bg).Render(strings.Join(stackNames, " › "))

	drawerLabel := "Ctrl-T:Kopilot"
	if m.drawerOpen {
		drawerLabel = "Tab/Esc:Pane"
	}
	var hints string
	if compactHints {
		hints = fmt.Sprintf("  %s  Ctrl-V  ?:Help", drawerLabel)
	} else {
		hints = fmt.Sprintf("   %s  Ctrl-V:Payload  ?:Help  ns:%s", drawerLabel, nonEmpty(SanitizeInline(ws.Namespace), "all"))
	}
	hintText := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.SubtleFg)).Background(bg).Render(hints)
	return tierBadge + liveText + stackText + hintText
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
	}

	renderCanvasPane := func(w, h int) []string {
		useFrame := w >= 12 && h >= 5
		iw, ih := w, h
		if useFrame {
			iw = w - 2
			ih = h - 2
		}
		res := RenderCanvas(m.currentView, state, m.theme, iw, ih)
		inner := strings.Split(res.Content, "\n")
		if !useFrame {
			return padLineSlice(inner, w, h)
		}
		title := "Workspace"
		badge := ""
		if m.currentView != nil {
			title = string(m.currentView.Kind)
			if m.currentView.Kind == engine.ViewDynamicTable && len(m.currentView.Rows) > 0 {
				badge = fmt.Sprintf("%d rows", len(FilterTableRows(m.currentView.Rows, m.activeFilter)))
			} else if m.currentView.Kind == engine.ViewTopologyGraph && m.currentView.Graph != nil {
				badge = fmt.Sprintf("%d nodes", len(m.currentView.Graph.Nodes))
			}
		}
		return renderFramedPanel(title, badge, inner, m.focus != FocusChat, m.theme, w, h)
	}

	if !m.drawerOpen {
		return renderCanvasPane(m.width, bodyH)
	}

	if m.width < splitMinWidth {
		if m.focus == FocusChat {
			return m.renderKopilotPane(m.width, bodyH)
		}
		return renderCanvasPane(m.width, bodyH)
	}

	leftW := (m.width * 60) / 100
	if m.width >= drawerOpenMinWidth {
		leftW = (m.width * 62) / 100
	}
	rightW := m.width - leftW - 1
	leftLines := padLineSlice(renderCanvasPane(leftW, bodyH), leftW, bodyH)
	rightLines := padLineSlice(m.renderKopilotPane(rightW, bodyH), rightW, bodyH)

	joined := make([]string, bodyH)
	for i := range bodyH {
		left := leftLines[i]
		if lw := lipgloss.Width(left); lw < leftW {
			left += strings.Repeat(" ", leftW-lw)
		}
		joined[i] = left + " " + rightLines[i]
	}
	return joined
}

func (m *Model) renderKopilotPane(width, height int) []string {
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
	case m.s2Label == "unconfigured" || strings.Contains(m.s2Label, "missing"):
		badge = "○ Tier-0 Only"
	}

	innerLines := m.renderKopilotInner(innerW, innerH, pal)
	if useFrame {
		return renderFramedPanel("KOPILOT · ORCHESTRATOR", badge, innerLines, m.focus == FocusChat, m.theme, width, height)
	}
	titlePrefix := "Kopilot [" + SanitizeInline(m.sessionID) + "]"
	hdr := styleTitle(m.theme).Render(fitPlainCell(titlePrefix, width))
	out := append([]string{hdr}, innerLines...)
	return padLineSlice(out, width, height)
}

func (m *Model) renderKopilotInner(innerW, innerH int, pal Palette) []string {
	if innerW <= 0 || innerH <= 0 {
		return nil
	}

	framedComposer := innerW >= 20 && innerH >= 8
	composerTotalH := 1
	taH := 1
	switch {
	case framedComposer:
		taH = min(max(innerH/5, 1), 2)
		composerTotalH = taH + 3 // top border + taH input lines + bottom border + action bar
	case innerH >= 5:
		taH = 2
		composerTotalH = 3 // 2 input lines + 1 action bar
	}

	sessHeaderH := 0
	if innerH >= 6 {
		sessHeaderH = 1
	}
	transH := max(innerH-sessHeaderH-composerTotalH, 1)

	transLines := m.renderTranscriptLines(innerW)
	totalTrans := len(transLines)
	maxBack := max(totalTrans-transH, 0)
	back := min(max(m.chatScrollBack, 0), maxBack)
	off := max(totalTrans-transH-back, 0)
	visibleTrans, _ := viewportSlice(transLines, off, transH)

	out := make([]string, 0, innerH)
	if sessHeaderH > 0 {
		sessLine := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Render(
			fitPlainCell("Session: "+SanitizeInline(m.sessionID), innerW),
		)
		out = append(out, sessLine)
	}
	out = append(out, padLineSlice(visibleTrans, innerW, transH)...)

	taW := max(innerW-1, 4)
	if framedComposer {
		taW = max(innerW-4, 4)
	}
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

func (m *Model) renderTranscriptLines(width int) []string {
	pal := m.theme.Palette()
	if len(m.chatEntries) == 0 && !m.aiStreaming && m.streamingText == "" && m.streamingThoughts == "" && len(m.streamTools) == 0 && len(m.streamToolSteps) == 0 {
		return []string{
			lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Render(fitPlainCell("Kopilot ready. Press 'i' to ask a cluster question,", width)),
			lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Render(fitPlainCell("':' for Tier-0 commands, or 'Ctrl-V' to inspect egress.", width)),
		}
	}

	wrapW := max(width-3, 10)
	thoughtStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.AccentCyan)).Bold(true)
	thoughtBodyStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg))
	toolActiveStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.StatusHighlight)).Bold(true)
	toolDoneStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.StatusAdd))

	renderThoughtBlock := func(raw string, label string) []string {
		clean := strings.TrimSpace(SanitizeMultiline(raw))
		if clean == "" {
			return nil
		}
		block := []string{thoughtStyle.Render("  " + label)}
		wrapped := wrapPlainLines(clean, max(wrapW-2, 8))
		const maxThoughtLines = 6
		if len(wrapped) > maxThoughtLines {
			wrapped = append([]string{"… (earlier reasoning omitted) …"}, wrapped[len(wrapped)-maxThoughtLines+1:]...)
		}
		for _, wl := range wrapped {
			block = append(block, thoughtBodyStyle.Render("  ┆ "+wl))
		}
		return block
	}

	renderToolStepLines := func(steps []toolTraceStep, fallbackTools []string, allDone bool) []string {
		var out []string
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
				out = append(out, style.Render(clipToWidth("  "+mark+" "+label, width)))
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
			out = append(out, style.Render(clipToWidth("  "+mark+" "+strings.Join(fallbackTools, ", "), width)))
		}
		return out
	}

	lines := make([]string, 0, len(m.chatEntries)*5)
	for _, entry := range m.chatEntries {
		switch entry.role {
		case "user", "system":
			label, color := "▌ You", m.theme.BorderFocus
			if entry.role == "system" {
				label, color = "▌ System", m.theme.StatusError
			}
			lines = append(lines, lipgloss.NewStyle().Foreground(lipgloss.Color(color)).Bold(true).Render(label))
			lines = append(lines, renderThoughtBlock(entry.thoughts, "Thinking")...)
			lines = append(lines, renderToolStepLines(entry.toolSteps, entry.tools, true)...)
			for _, wl := range wrapPlainLines(SanitizeMultiline(entry.content), wrapW) {
				if entry.role == "system" {
					lines = append(lines, lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.StatusError)).Render("  "+wl))
				} else {
					lines = append(lines, "  "+wl)
				}
			}
		default:
			lines = append(lines, lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.StatusAdd)).Bold(true).Render("▌ Kopilot"))
			lines = append(lines, renderThoughtBlock(entry.thoughts, "Thinking")...)
			lines = append(lines, renderToolStepLines(entry.toolSteps, entry.tools, true)...)
			if strings.TrimSpace(entry.content) != "" {
				rendered := m.mdCache.Render(entry.id, entry.content, max(width-1, 20))
				for _, rl := range strings.Split(strings.TrimRight(rendered, "\n "), "\n") {
					lines = append(lines, rl)
				}
			}
			if len(entry.chips) > 0 {
				var chipLabels []string
				for i, c := range entry.chips {
					if i >= 4 {
						break
					}
					chipLabels = append(chipLabels, fmt.Sprintf("[%d] %s", i+1, SanitizeInline(c.Label)))
				}
				lines = append(lines, wrapPlainLines("  next: "+strings.Join(chipLabels, "  "), wrapW)...)
			}
		}
		lines = append(lines, "")
	}

	if m.aiStreaming {
		lines = append(lines, lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.StatusHighlight)).Bold(true).Render("▌ Kopilot · streaming"))
		lines = append(lines, renderThoughtBlock(m.streamingThoughts, "Thinking...")...)
		lines = append(lines, renderToolStepLines(m.streamToolSteps, m.streamTools, false)...)
		if m.streamingText != "" {
			for _, wl := range wrapPlainLines(SanitizeMultiline(m.streamingText), wrapW) {
				lines = append(lines, "  "+wl)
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

	// Build top border cleanly without overflowing width: ╭─ <title> ─...─ <badge> ─╮
	maxTitleW := max(innerW-4, 1)
	if cleanRight != "" && innerW >= 20 {
		maxTitleW = max(innerW-lipgloss.Width(cleanRight)-7, 4)
	} else {
		cleanRight = ""
	}
	tClip := clipToWidth(cleanTitle, maxTitleW)
	tw := lipgloss.Width(tClip)

	var top strings.Builder
	top.WriteString(bStyle.Render("╭─ "))
	top.WriteString(tStyle.Render(tClip))
	used := 2 + tw // inside innerW: "─ "(2) + tClip(tw)
	if cleanRight != "" {
		rw := lipgloss.Width(cleanRight)
		fill := max(innerW-used-rw-4, 1) // " "(1) + fill + " "(1) + cleanRight(rw) + " ─"(2)
		top.WriteString(bStyle.Render(" " + strings.Repeat("─", fill) + " "))
		top.WriteString(rStyle.Render(cleanRight))
		top.WriteString(bStyle.Render(" ─╮"))
	} else {
		fill := max(innerW-used-1, 1)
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

func wrapPlainLines(text string, width int) []string {
	if width <= 0 {
		return nil
	}
	var out []string
	for _, raw := range strings.Split(text, "\n") {
		if lipgloss.Width(raw) <= width {
			out = append(out, raw)
			continue
		}
		words := strings.Fields(raw)
		if len(words) == 0 {
			out = append(out, "")
			continue
		}
		cur := words[0]
		for _, w := range words[1:] {
			if lipgloss.Width(cur)+1+lipgloss.Width(w) <= width {
				cur += " " + w
			} else {
				out = append(out, clipToWidth(cur, width))
				cur = w
			}
		}
		out = append(out, clipToWidth(cur, width))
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
