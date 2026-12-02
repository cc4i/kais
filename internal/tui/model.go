package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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
	Dispatcher    Dispatcher
	InitialView   string
	RedactionMode engine.RedactionMode
	S1Label       string
	S2Label       string
	K9sSkinsDir   string
	StartupNotice string
	Tier0Timeout  time.Duration
	BaseCtx       context.Context
}

type chatEntry struct {
	id      string
	role    string
	content string
	tools   []string
	chips   []engine.ActionChip
}

// Model owns the Bubble Tea v2 application state, dual-lane async coordination,
// collision-free modal focus state machine, view history stack, and Copilot drawer.
type Model struct {
	disp          Dispatcher
	baseCtx       context.Context
	initialView   string
	redactionMode engine.RedactionMode
	s1Label       string
	s2Label       string
	startupNotice string
	tier0Timeout  time.Duration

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

	chatEntries    []chatEntry
	chatScrollBack int
	streamingText  string
	streamTools    []string

	sessionSeq uint64
	sessionID  string

	tier0ReqID   uint64
	tier0Loading bool
	tier0Cancel  context.CancelFunc

	aiReqID     uint64
	aiStreaming bool
	aiCancel    context.CancelFunc
	aiCh        <-chan tea.Msg

	statusMsg string
}

// NewModel initializes a Bubble Tea v2 root Model configured with static dark styling,
// bounded 64 KiB SSH-safe composer limits, and collision-free k9s/Copilot keybindings.
func NewModel(opts Options) *Model {
	baseCtx := opts.BaseCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	t0Timeout := opts.Tier0Timeout
	if t0Timeout <= 0 {
		t0Timeout = DefaultTier0Timeout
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
	cmdIn.Placeholder = "po, no, deploy, ctx, ns <name>, perf <target>, topo <target>"
	cmdIn.CharLimit = MaxInputPasteBytes
	cmdIn.SetStyles(tiDark)

	fltIn := textinput.New()
	fltIn.Prompt = "/"
	fltIn.Placeholder = "filter table..."
	fltIn.CharLimit = MaxInputPasteBytes
	fltIn.SetStyles(tiDark)

	taDark := textarea.DefaultDarkStyles()
	taDark.Cursor.Blink = false

	ta := textarea.New()
	ta.Placeholder = "Ask Copilot (Enter send, Shift+Enter newline, Esc canvas)..."
	ta.Prompt = ""
	ta.ShowLineNumbers = false
	ta.CharLimit = MaxChatPasteBytes
	ta.MaxHeight = 0
	ta.KeyMap.InsertNewline = key.NewBinding(
		key.WithKeys("shift+enter", "alt+enter", "ctrl+j"),
		key.WithHelp("shift+enter", "insert newline"),
	)
	ta.KeyMap.Paste.SetEnabled(false)
	ta.SetStyles(taDark)

	m := &Model{
		disp:          opts.Dispatcher,
		baseCtx:       baseCtx,
		initialView:   initView,
		redactionMode: redMode,
		s1Label:       nonEmpty(SanitizeInline(opts.S1Label), "off"),
		s2Label:       nonEmpty(SanitizeInline(opts.S2Label), "unconfigured"),
		startupNotice: SanitizeInline(opts.StartupNotice),
		tier0Timeout:  t0Timeout,
		theme:         LoadTheme(opts.K9sSkinsDir),
		keyMap:        DefaultKeyMap(),
		mdCache:       NewMarkdownCache(),
		focus:         FocusCanvas,
		priorFocus:    FocusCanvas,
		cmdInput:      cmdIn,
		filterInput:   fltIn,
		chatInput:     ta,
		sessionSeq:    1,
		sessionID:     formatSessionID(opts.Dispatcher, 1),
	}
	return m
}

func formatSessionID(disp Dispatcher, seq uint64) string {
	ctxName := "default"
	if disp != nil {
		if c := strings.TrimSpace(disp.Workspace().ClusterContext); c != "" {
			ctxName = SanitizeInline(c)
		}
	}
	return fmt.Sprintf("tui-%s-%d", ctxName, seq)
}

func (m *Model) rotateSessionID() {
	m.sessionSeq++
	m.sessionID = formatSessionID(m.disp, m.sessionSeq)
}

// Focus returns the current FocusMode.
func (m *Model) Focus() FocusMode { return m.focus }

// Overlay returns the currently active OverlayKind.
func (m *Model) Overlay() OverlayKind { return m.overlay }

// SessionID returns the active per-context Copilot SessionID.
func (m *Model) SessionID() string { return m.sessionID }

// DrawerOpen reports whether the Copilot side drawer is currently visible.
func (m *Model) DrawerOpen() bool { return m.drawerOpen }

// ActiveView returns the current left-canvas ViewSpec (or nil when unset).
func (m *Model) ActiveView() *engine.ViewSpec { return m.currentView }

// HistoryLen returns the number of snapshots stored on the bounded Esc ViewHistory stack.
func (m *Model) HistoryLen() int { return len(m.viewHistory) }

// AIStreaming reports whether an async AI turn or deep chip request is active.
func (m *Model) AIStreaming() bool { return m.aiStreaming }

// Tier0Loading reports whether a synchronous-timeout Tier-0 RPC command is in flight.
func (m *Model) Tier0Loading() bool { return m.tier0Loading }

// ActiveFilter returns the active live table filter text.
func (m *Model) ActiveFilter() string { return m.activeFilter }

// ChatDraft returns the current unsent text in the Copilot textarea composer.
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
	return m, nil
}

func (m *Model) handleAIDelta(msg aiDeltaMsg) (tea.Model, tea.Cmd) {
	if msg.reqID != m.aiReqID {
		return m, nil
	}
	if tool := SanitizeInline(msg.delta.ToolName); tool != "" {
		if !slices.Contains(m.streamTools, tool) {
			m.streamTools = append(m.streamTools, tool)
		}
	}
	if msg.delta.Text != "" {
		m.streamingText += msg.delta.Text
	}
	return m, waitAIMsg(msg.reqID, m.aiCh)
}

func (m *Model) handleAIDone(msg aiDoneMsg) (tea.Model, tea.Cmd) {
	if msg.reqID != m.aiReqID {
		return m, nil
	}
	m.aiStreaming = false
	m.aiCancel = nil
	m.aiCh = nil

	clusterChanged := m.disp != nil && m.disp.Workspace().ClusterContext != msg.prevCluster
	if clusterChanged {
		m.onClusterSwitched()
	}

	tools := append([]string(nil), m.streamTools...)
	partial := m.streamingText
	m.streamingText = ""
	m.streamTools = nil

	if msg.err != nil {
		var notCfg *orchestrator.AINotConfiguredError
		switch {
		case errors.As(msg.err, &notCfg):
			m.appendChatEntry(chatEntry{
				id:      fmt.Sprintf("turn-%d-err", msg.reqID),
				role:    "system",
				content: notCfg.Error(),
			})
			m.statusMsg = "Copilot unconfigured (use Tier-0 commands)"
		case errors.Is(msg.err, context.Canceled):
			m.statusMsg = "AI stream cancelled"
		default:
			errMsg := SanitizeInline(msg.err.Error())
			if partial != "" {
				errMsg = partial + "\n\nError: " + errMsg
			}
			m.appendChatEntry(chatEntry{
				id:      fmt.Sprintf("turn-%d-err", msg.reqID),
				role:    "system",
				content: errMsg,
				tools:   tools,
			})
			m.statusMsg = "AI Error: " + SanitizeInline(msg.err.Error())
		}
		if clusterChanged {
			m.clearStaleCanvas()
		}
		return m, nil
	}

	narrative := partial
	var chips []engine.ActionChip
	if msg.view != nil {
		if strings.TrimSpace(msg.view.Narrative) != "" {
			narrative = msg.view.Narrative
		}
		chips = append([]engine.ActionChip(nil), msg.view.Chips...)
	}
	if narrative != "" || len(tools) > 0 || len(chips) > 0 {
		m.appendChatEntry(chatEntry{
			id:      fmt.Sprintf("turn-%d", msg.reqID),
			role:    "assistant",
			content: narrative,
			tools:   tools,
			chips:   chips,
		})
	}

	if msg.view == nil || isNarrativeOnlyAIView(msg.view) {
		if clusterChanged {
			m.clearStaleCanvas()
		}
		m.statusMsg = "Copilot updated"
		return m, nil
	}

	m.applyView(msg.view, !clusterChanged, "", nil)
	m.statusMsg = SanitizeInline(msg.view.Title)
	return m, nil
}

func (m *Model) handleAIClosed(msg aiClosedMsg) (tea.Model, tea.Cmd) {
	if msg.reqID != m.aiReqID {
		return m, nil
	}
	if m.aiStreaming {
		m.aiStreaming = false
		m.aiCancel = nil
		m.aiCh = nil
		if m.streamingText != "" {
			m.appendChatEntry(chatEntry{
				id:      fmt.Sprintf("turn-%d-closed", msg.reqID),
				role:    "assistant",
				content: m.streamingText,
				tools:   append([]string(nil), m.streamTools...),
			})
			m.streamingText = ""
			m.streamTools = nil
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
	m.viewHistory = nil
	m.clearFilterState()
	m.rotateSessionID()
}

func (m *Model) clearStaleCanvas() {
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
	}

	m.currentView = view
	m.cursor = 0
	m.scrollOffset = 0
	m.originCmd = originCmd
	m.originTarget = cloneResourceRef(originTarget)
	m.syncActiveResourceForView(view)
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
		if view.Graph != nil && view.Graph.Root.Name != "" {
			m.disp.SetActiveResource(cloneResourceRef(&view.Graph.Root))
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
	case ActionIgnore:
		return m, nil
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
		m.scrollOverlay(action)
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

func (m *Model) handleCtrlC() (tea.Model, tea.Cmd) {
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
}

func (m *Model) cancelAI(appendChatNote bool) {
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
			id:      fmt.Sprintf("turn-%d-cancelled", m.aiReqID),
			role:    "assistant",
			content: content,
			tools:   append([]string(nil), m.streamTools...),
		})
	}
	m.streamingText = ""
	m.streamTools = nil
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
	m.streamingText = ""
	m.streamTools = nil
	reqCtx, cancel := context.WithCancel(m.baseCtx)
	m.aiCancel = cancel
	prevCluster := m.disp.Workspace().ClusterContext
	m.statusMsg = "Copilot streaming..."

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
	topLines = append(topLines, m.renderTopHeader(ws))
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

func (m *Model) renderTopHeader(ws engine.WorkspaceState) string {
	ctxName := nonEmpty(SanitizeInline(ws.ClusterContext), "none")
	ns := nonEmpty(SanitizeInline(ws.Namespace), "all")
	mode := nonEmpty(SanitizeInline(string(ws.PolicyMode)), string(engine.PolicyObserve))
	sel := "none"
	if ws.ActiveResource != nil && ws.ActiveResource.Name != "" {
		sel = SanitizeInline(ws.ActiveResource.FQN())
	}
	drawerHint := "Copilot:hidden(Ctrl-T)"
	if m.drawerOpen {
		drawerHint = "Copilot:open(Ctrl-T)"
	}
	text := fmt.Sprintf("kais | ctx:%s | ns:%s | mode:%s | red:%s | S1:%s | S2:%s | sel:%s | %s",
		ctxName, ns, mode, SanitizeInline(string(m.redactionMode)), m.s1Label, m.s2Label, sel, drawerHint)
	return styleTitle(m.theme).Render(fitPlainCell(text, m.width))
}

func (m *Model) renderChipsBar(chips []engine.ActionChip) string {
	parts := make([]string, 0, len(chips))
	for i, c := range chips {
		if i >= 4 {
			break
		}
		parts = append(parts, fmt.Sprintf("[%d] %s", i+1, SanitizeInline(c.Label)))
	}
	line := "Chips: " + strings.Join(parts, "  ")
	return lipgloss.NewStyle().
		Foreground(lipgloss.Color(m.theme.BorderFocus)).
		Render(fitPlainCell(line, m.width))
}

func (m *Model) renderFooterBar() string {
	lane := ""
	switch {
	case m.aiStreaming:
		lane = "[AI STREAMING] "
	case m.tier0Loading:
		lane = "[T0 LOADING] "
	}
	msg := SanitizeInline(m.statusMsg)
	if msg == "" {
		msg = "?:help  ::cmd  /:filter  i:chat  Ctrl-V:payload  Ctrl-C:cancel/quit  q:quit"
	}
	return lipgloss.NewStyle().
		Foreground(lipgloss.Color(m.theme.TableHeaderFg)).
		Render(fitPlainCell(lane+msg, m.width))
}

func (m *Model) renderWorkspaceBody(ws engine.WorkspaceState, bodyH int) []string {
	state := CanvasState{
		Cursor:       m.cursor,
		ScrollOffset: m.scrollOffset,
		Filter:       m.activeFilter,
		PolicyMode:   ws.PolicyMode,
	}

	if !m.drawerOpen {
		res := RenderCanvas(m.currentView, state, m.theme, m.width, bodyH)
		return padLineSlice(strings.Split(res.Content, "\n"), m.width, bodyH)
	}

	if m.width < splitMinWidth {
		if m.focus == FocusChat {
			return m.renderCopilotPane(m.width, bodyH)
		}
		res := RenderCanvas(m.currentView, state, m.theme, m.width, bodyH)
		return padLineSlice(strings.Split(res.Content, "\n"), m.width, bodyH)
	}

	leftW := (m.width * 60) / 100
	if m.width >= drawerOpenMinWidth {
		leftW = (m.width * 62) / 100
	}
	rightW := m.width - leftW - 1
	leftLines := padLineSlice(strings.Split(RenderCanvas(m.currentView, state, m.theme, leftW, bodyH).Content, "\n"), leftW, bodyH)
	rightLines := padLineSlice(m.renderCopilotPane(rightW, bodyH), rightW, bodyH)
	sepColor := m.theme.BorderFg
	if m.focus == FocusChat {
		sepColor = m.theme.BorderFocus
	}
	sep := lipgloss.NewStyle().Foreground(lipgloss.Color(sepColor)).Render("│")

	joined := make([]string, bodyH)
	for i := range bodyH {
		left := leftLines[i]
		if lw := lipgloss.Width(left); lw < leftW {
			left += strings.Repeat(" ", leftW-lw)
		}
		joined[i] = left + sep + rightLines[i]
	}
	return joined
}

func (m *Model) renderCopilotPane(width, height int) []string {
	if width <= 0 || height <= 0 {
		return nil
	}
	titlePrefix := "Copilot [" + SanitizeInline(m.sessionID) + "]"
	if m.focus == FocusChat {
		titlePrefix = "* " + titlePrefix + " (focused)"
	}
	header := styleTitle(m.theme).Render(fitPlainCell(titlePrefix, width))
	if m.focus == FocusChat {
		header = lipgloss.NewStyle().
			Foreground(lipgloss.Color(m.theme.TableCursorFg)).
			Background(lipgloss.Color(m.theme.BorderFocus)).
			Bold(true).
			Render(fitPlainCell(titlePrefix, width))
	}

	composerH := min(max(height/4, 2), 4)
	if height <= 4 {
		composerH = 1
	}
	transH := max(height-1-composerH, 1)

	transLines := m.renderTranscriptLines(width)
	totalTrans := len(transLines)
	maxBack := max(totalTrans-transH, 0)
	back := min(max(m.chatScrollBack, 0), maxBack)
	off := max(totalTrans-transH-back, 0)
	visibleTrans, _ := viewportSlice(transLines, off, transH)

	out := make([]string, 0, height)
	out = append(out, header)
	out = append(out, padLineSlice(visibleTrans, width, transH)...)

	m.chatInput.SetWidth(max(width-1, 4))
	m.chatInput.SetHeight(composerH)
	compRaw := strings.Split(StripNonSGR(strings.ReplaceAll(m.chatInput.View(), "\r", "")), "\n")
	out = append(out, padLineSlice(compRaw, width, composerH)...)
	return padLineSlice(out, width, height)
}

func (m *Model) renderTranscriptLines(width int) []string {
	if len(m.chatEntries) == 0 && !m.aiStreaming && m.streamingText == "" && len(m.streamTools) == 0 {
		return []string{
			"Copilot ready. Press 'i' to ask questions, ':' for Tier-0 commands, or 'Ctrl-V' to inspect redacted egress.",
		}
	}
	lines := make([]string, 0, len(m.chatEntries)*4)
	for _, entry := range m.chatEntries {
		wrapW := max(width-1, 12)
		switch entry.role {
		case "user", "system":
			label, color := "You:", m.theme.BorderFocus
			if entry.role == "system" {
				label, color = "System:", m.theme.StatusError
			}
			lines = append(lines, lipgloss.NewStyle().Foreground(lipgloss.Color(color)).Bold(true).Render(label))
			lines = append(lines, wrapPlainLines(SanitizeMultiline(entry.content), wrapW)...)
		default:
			lines = append(lines, lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.StatusAdd)).Bold(true).Render("Copilot:"))
			if len(entry.tools) > 0 {
				lines = append(lines, lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.StatusHighlight)).Render(
					"  tools: "+strings.Join(entry.tools, ", "),
				))
			}
			if strings.TrimSpace(entry.content) != "" {
				rendered := m.mdCache.Render(entry.id, entry.content, max(width-1, 20))
				lines = append(lines, strings.Split(rendered, "\n")...)
			}
			if len(entry.chips) > 0 {
				var chipLabels []string
				for i, c := range entry.chips {
					if i >= 4 {
						break
					}
					chipLabels = append(chipLabels, fmt.Sprintf("[%d] %s", i+1, SanitizeInline(c.Label)))
				}
				lines = append(lines, wrapPlainLines("next: "+strings.Join(chipLabels, "  "), wrapW)...)
			}
		}
		lines = append(lines, "")
	}

	if m.aiStreaming {
		lines = append(lines, lipgloss.NewStyle().Foreground(lipgloss.Color(m.theme.StatusHighlight)).Bold(true).Render("Copilot (streaming):"))
		if len(m.streamTools) > 0 {
			lines = append(lines, "  tools: "+strings.Join(m.streamTools, ", "))
		}
		if m.streamingText != "" {
			lines = append(lines, strings.Split(SanitizeMultiline(m.streamingText), "\n")...)
		}
	}
	return lines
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
