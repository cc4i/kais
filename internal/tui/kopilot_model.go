package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/orchestrator"
)

type kopilotPreparedKey struct {
	entryVersion   uint64
	streamVersion  uint64
	aiStreaming    bool
	kopilotLabel   string
	searchQuery    string
	searchMatchIdx int
	width          int
	theme          Theme
}

type kopilotComposerKey struct {
	width   int
	height  int
	focused bool
	value   string
	line    int
	rowOff  int
	colOff  int
	theme   Theme
}

// KopilotModel owns the Kopilot drawer transcript entries, active streaming buffers,
// composer textarea widget, and Update-managed prepared transcript & composer caches.
type KopilotModel struct {
	entries           []chatEntry
	entryVersion      uint64
	chatInput         textarea.Model
	scrollBack        int
	streamingThoughts string
	streamingText     string
	streamTools       []string
	streamToolSteps   []toolTraceStep
	streamVersion     uint64

	// Universal "/" transcript search state.
	searchQuery    string
	searchMatchIdx int
	searchMatches  []int
	searchError    string

	// Update-managed transcript & composer caches (strictly read-only inside View()).
	preparedValid       bool
	preparedKey         kopilotPreparedKey
	preparedLines       []SelectableLine
	preparedRenderCount uint64

	composerValid bool
	composerKey   kopilotComposerKey
	composerView  string
}

func (k *KopilotModel) appendEntry(e chatEntry) {
	k.entries = append(k.entries, e)
	if len(k.entries) > maxViewHistory {
		k.entries = append([]chatEntry(nil), k.entries[len(k.entries)-maxViewHistory:]...)
	}
	k.entryVersion++
	k.preparedValid = false
}

func (k *KopilotModel) clearEntries() {
	k.entries = nil
	k.scrollBack = 0
	k.searchQuery = ""
	k.searchMatchIdx = 0
	k.searchMatches = nil
	k.searchError = ""
	k.entryVersion++
	k.preparedValid = false
}

func (k *KopilotModel) clearSearch() {
	k.searchQuery = ""
	k.searchMatchIdx = 0
	k.searchMatches = nil
	k.searchError = ""
	k.preparedValid = false
}

func (k *KopilotModel) resetStreamBuffers() {
	k.streamingThoughts = ""
	k.streamingText = ""
	k.streamTools = nil
	k.streamToolSteps = nil
	k.streamVersion++
	k.preparedValid = false
}

func (k *KopilotModel) appendStreamDelta(thought, text, tool, toolArgs string, toolDone bool) {
	changed := false
	if thought != "" {
		k.streamingThoughts += thought
		changed = true
	}
	if tool != "" {
		if !slices.Contains(k.streamTools, tool) {
			k.streamTools = append(k.streamTools, tool)
		}
		k.recordStreamToolDelta(tool, toolArgs, toolDone)
		changed = true
	} else if toolDone {
		k.markLatestToolDone()
		changed = true
	}
	if text != "" {
		k.streamingText += text
		changed = true
	}
	if changed {
		k.streamVersion++
		k.preparedValid = false
	}
}

func (k *KopilotModel) recordStreamToolDelta(tool, args string, done bool) {
	if done {
		for i := len(k.streamToolSteps) - 1; i >= 0; i-- {
			if k.streamToolSteps[i].name == tool {
				k.streamToolSteps[i].done = true
				if args != "" && k.streamToolSteps[i].args == "" {
					k.streamToolSteps[i].args = args
				}
				return
			}
		}
		k.streamToolSteps = append(k.streamToolSteps, toolTraceStep{name: tool, args: args, done: true})
		return
	}
	for i := len(k.streamToolSteps) - 1; i >= 0; i-- {
		if k.streamToolSteps[i].name == tool && !k.streamToolSteps[i].done {
			if args != "" && k.streamToolSteps[i].args == "" {
				k.streamToolSteps[i].args = args
			}
			return
		}
	}
	k.streamToolSteps = append(k.streamToolSteps, toolTraceStep{name: tool, args: args, done: false})
}

func (k *KopilotModel) markLatestToolDone() {
	for i := len(k.streamToolSteps) - 1; i >= 0; i-- {
		if !k.streamToolSteps[i].done {
			k.streamToolSteps[i].done = true
			return
		}
	}
}

func (k *KopilotModel) syncInputDims(taW, taH int) {
	if taW <= 0 || taH <= 0 {
		return
	}
	if k.chatInput.Width() != taW {
		k.chatInput.SetWidth(taW)
		k.composerValid = false
	}
	if k.chatInput.Height() != taH {
		k.chatInput.SetHeight(taH)
		k.composerValid = false
	}
}

// syncComposerSnapshot refreshes the cached rendered composer string inside NewModel/Update
// so View() stays strictly pure and race-free even though bubbles/v2 textarea.View() mutates
// its internal viewport pointer.
func (k *KopilotModel) syncComposerSnapshot(taW, taH int, focused bool, theme Theme) {
	if taW <= 0 || taH <= 0 {
		k.composerValid = false
		k.composerView = ""
		return
	}
	k.syncInputDims(taW, taH)
	li := k.chatInput.LineInfo()
	key := kopilotComposerKey{
		width:   taW,
		height:  taH,
		focused: focused,
		value:   k.chatInput.Value(),
		line:    k.chatInput.Line(),
		rowOff:  li.RowOffset,
		colOff:  li.ColumnOffset,
		theme:   theme,
	}
	if k.composerValid && k.composerKey == key {
		return
	}
	k.composerKey = key
	k.composerView = StripNonSGR(strings.ReplaceAll(k.chatInput.View(), "\r", ""))
	k.composerValid = true
}

func (k *KopilotModel) makePreparedKey(aiStreaming bool, kopilotLabel string, width int, theme Theme) kopilotPreparedKey {
	return kopilotPreparedKey{
		entryVersion:   k.entryVersion,
		streamVersion:  k.streamVersion,
		aiStreaming:    aiStreaming,
		kopilotLabel:   kopilotLabel,
		searchQuery:    k.searchQuery,
		searchMatchIdx: k.searchMatchIdx,
		width:          width,
		theme:          theme,
	}
}

func (k *KopilotModel) ensurePrepared(aiStreaming bool, kopilotLabel string, width int, theme Theme, mdCache *MarkdownCache) []SelectableLine {
	if width <= 0 {
		k.preparedValid = false
		k.preparedLines = nil
		return nil
	}
	key := k.makePreparedKey(aiStreaming, kopilotLabel, width, theme)
	if k.preparedValid && k.preparedKey == key {
		return k.preparedLines
	}
	k.preparedRenderCount++
	k.preparedKey = key
	lines := k.renderTranscriptLines(aiStreaming, kopilotLabel, width, theme, mdCache)
	if q := strings.TrimSpace(k.searchQuery); q != "" {
		hlLines, idx := ApplySearchToSelectableLines(lines, q, k.searchMatchIdx, theme)
		k.preparedLines = hlLines
		k.searchMatches = idx.Matches
		k.searchError = idx.Query.ErrorMessage()
	} else {
		k.preparedLines = lines
		k.searchMatches = nil
		k.searchError = ""
	}
	k.preparedValid = true
	return k.preparedLines
}

// preparedLinesReadOnly returns the cached transcript slice without mutating KopilotModel (safe inside View()).
func (k *KopilotModel) preparedLinesReadOnly(aiStreaming bool, kopilotLabel string, width int, theme Theme, mdCache *MarkdownCache) []SelectableLine {
	if width <= 0 {
		return nil
	}
	key := k.makePreparedKey(aiStreaming, kopilotLabel, width, theme)
	if k.preparedValid && k.preparedKey == key {
		return k.preparedLines
	}
	lines := k.renderTranscriptLines(aiStreaming, kopilotLabel, width, theme, mdCache)
	if q := strings.TrimSpace(k.searchQuery); q != "" {
		hlLines, _ := ApplySearchToSelectableLines(lines, q, k.searchMatchIdx, theme)
		return hlLines
	}
	return lines
}

func (k *KopilotModel) maxScrollBack(aiStreaming bool, kopilotLabel string, innerW, transH int, theme Theme, mdCache *MarkdownCache) int {
	if innerW <= 0 || transH <= 0 {
		return 0
	}
	total := len(k.ensurePrepared(aiStreaming, kopilotLabel, innerW, theme, mdCache))
	return max(total-transH, 0)
}

func (k *KopilotModel) visibleTranscriptReadOnly(aiStreaming bool, kopilotLabel string, innerW, transH int, theme Theme, mdCache *MarkdownCache) ([]SelectableLine, int) {
	transLines := k.preparedLinesReadOnly(aiStreaming, kopilotLabel, innerW, theme, mdCache)
	totalTrans := len(transLines)
	maxBack := max(totalTrans-transH, 0)
	back := min(max(k.scrollBack, 0), maxBack)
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

func (k *KopilotModel) renderTranscriptLines(aiStreaming bool, kopilotLabel string, width int, theme Theme, mdCache *MarkdownCache) []SelectableLine {
	pal := theme.Palette()
	if len(k.entries) == 0 && !aiStreaming && k.streamingText == "" && k.streamingThoughts == "" && len(k.streamTools) == 0 && len(k.streamToolSteps) == 0 {
		mutedStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg))
		if isKopilotLabelUnconfigured(kopilotLabel) {
			headStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Bold(true)
			rawLines := []string{
				"Kopilot not connected (Tier-0 mode).",
				"Press 'i' or run :connect to add",
				"Gemini, Claude, OpenAI, Ollama, ADC.",
				"Or run 'kais init' / 'kais doctor'.",
			}
			out := make([]SelectableLine, 0, len(rawLines))
			for i, raw := range rawLines {
				st := mutedStyle
				if i == 0 {
					st = headStyle
				}
				for _, wl := range wrapPlainLinesWithMeta(raw, width) {
					out = append(out, SelectableLine{
						Styled:         st.Render(fitPlainCell(wl.Styled, width)),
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
	toolActiveStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Bold(true)
	toolDoneStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusAdd))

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

	lines := make([]SelectableLine, 0, len(k.entries)*5)
	for _, entry := range k.entries {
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
			label, color := "▌ You", theme.BorderFocus
			if entry.role == "system" {
				label, color = "▌ System", theme.StatusError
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
					styled = lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Render(styled)
				}
				lines = append(lines, SelectableLine{
					Styled:         styled,
					WrapJoin:       wl.WrapJoin,
					ContPrefixCols: 2 + wl.ContPrefixCols,
				})
			}
		default:
			lines = append(lines, SelectableLine{
				Styled:   lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusAdd)).Bold(true).Render("▌ Kopilot"),
				WrapJoin: WrapJoinNewline,
			})
			lines = append(lines, renderThoughtBlock(entry.thoughts, "Thinking")...)
			lines = append(lines, renderToolStepLines(entry.toolSteps, entry.tools, true)...)
			if strings.TrimSpace(entry.content) != "" && mdCache != nil {
				lines = append(lines, mdCache.RenderSelectable(entry.id, entry.content, max(width-1, 20))...)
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

	if aiStreaming {
		lines = append(lines, SelectableLine{
			Styled:   lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Bold(true).Render("▌ Kopilot · streaming"),
			WrapJoin: WrapJoinNewline,
		})
		lines = append(lines, renderThoughtBlock(k.streamingThoughts, "Thinking...")...)
		lines = append(lines, renderToolStepLines(k.streamToolSteps, k.streamTools, false)...)
		if k.streamingText != "" {
			for _, wl := range wrapPlainLinesWithMeta(SanitizeMultiline(k.streamingText), wrapW) {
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

func (k *KopilotModel) activeChipsFromHistory() []engine.ActionChip {
	for i := len(k.entries) - 1; i >= 0; i-- {
		e := k.entries[i]
		if e.role == "divider" {
			break
		}
		if e.role == "assistant" && len(e.chips) > 0 {
			return e.chips
		}
	}
	return nil
}

func (m *Model) rotateSessionID() {
	m.sessionSeq++
	m.sessionID = formatSessionID(m.disp, m.runID, m.sessionSeq)
	m.hasSessionActivity = false
	if len(m.kopilot.entries) > 0 {
		m.appendChatEntry(chatEntry{
			id:      fmt.Sprintf("divider-%d", m.sessionSeq),
			role:    "divider",
			content: fmt.Sprintf("── New Kopilot session (%s) ──", SanitizeInline(m.sessionID)),
		})
	}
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
	m.sel.clearSelection()
	m.sel.resetClickStreak()
	m.sessionID = sessionID
	m.kopilot.clearEntries()
	m.hydrateSessionEntries(sessionID, history, existed)
	m.hasSessionActivity = existed || len(history) > 0
	if existed || len(history) > 0 {
		m.statusMsg = fmt.Sprintf("Resumed Kopilot session %s", SanitizeInline(sessionID))
	} else {
		m.statusMsg = fmt.Sprintf("Started Kopilot session %s", SanitizeInline(sessionID))
	}
	if m.canvas.currentView != nil && ClassifyDynamicTable(m.canvas.currentView) == TableSubModeSessionList {
		cloned := *m.canvas.currentView
		rows := make([]engine.TableRow, len(m.canvas.currentView.Rows))
		for i, r := range m.canvas.currentView.Rows {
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
		m.canvas.currentView = &cloned
		m.canvas.invalidateAllCaches()
	}
}

func (m *Model) handleAIDelta(msg aiDeltaMsg) (tea.Model, tea.Cmd) {
	if msg.reqID != m.aiReqID {
		return m, nil
	}
	pin := m.beginKopilotPin()
	defer m.endKopilotPin(pin)
	m.kopilot.appendStreamDelta(
		msg.delta.Thought,
		msg.delta.Text,
		SanitizeInline(msg.delta.ToolName),
		SanitizeInline(msg.delta.ToolArgs),
		msg.delta.ToolDone,
	)
	if status := strings.TrimSpace(SanitizeInline(msg.delta.Status)); status != "" {
		m.statusMsg = status
	}
	return m, waitAIMsg(msg.reqID, m.aiCh)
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

	tools := append([]string(nil), m.kopilot.streamTools...)
	steps := append([]toolTraceStep(nil), m.kopilot.streamToolSteps...)
	thoughts := strings.TrimSpace(m.kopilot.streamingThoughts)
	partial := m.kopilot.streamingText
	m.kopilot.resetStreamBuffers()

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
			if wasConfirm && !clusterChanged {
				m.canvasErrorOutcome(msg.err)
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
			return m, nil
		}
		if wasConfirm && !errors.Is(msg.err, context.Canceled) {
			return m, m.armConfirmReturn()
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
		if len(chips) > 0 && m.canvas.currentView != nil {
			cloned := *m.canvas.currentView
			cloned.Chips = mergeEnrichedChips(m.canvas.currentView.Chips, chips)
			m.canvas.currentView = &cloned
			m.canvas.invalidateAllCaches()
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
		m.canvas.scrollOffset = 0
	}
	if msg.view.Kind == engine.ViewDiffConfirmation && msg.view.PendingConfirmation != nil {
		if m.overlays.kind == OverlayNone {
			m.setFocus(FocusCanvas)
		} else {
			m.overlays.priorFocus = FocusCanvas
		}
	}
	if warnNotice != "" {
		m.statusMsg = warnNotice
	} else {
		m.statusMsg = SanitizeInline(msg.view.Title)
	}
	if wasConfirm && !clusterChanged {
		return m, m.armConfirmReturn()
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
		if m.kopilot.streamingText != "" || m.kopilot.streamingThoughts != "" || len(m.kopilot.streamToolSteps) > 0 {
			m.appendChatEntry(chatEntry{
				id:        fmt.Sprintf("turn-%d-closed", msg.reqID),
				role:      "assistant",
				content:   m.kopilot.streamingText,
				thoughts:  strings.TrimSpace(m.kopilot.streamingThoughts),
				tools:     append([]string(nil), m.kopilot.streamTools...),
				toolSteps: append([]toolTraceStep(nil), m.kopilot.streamToolSteps...),
			})
			m.kopilot.resetStreamBuffers()
		}
		m.statusMsg = "AI stream closed"
	}
	return m, nil
}

func (m *Model) appendChatEntry(e chatEntry) {
	m.kopilot.appendEntry(e)
	if !m.sel.state.active() || m.sel.state.pane != SelectionPaneKopilot {
		m.kopilot.scrollBack = 0
	}
}

func (m *Model) insertChatPaste(raw string) {
	safe := SanitizeMultiline(raw)
	remaining := MaxChatPasteBytes - len(m.kopilot.chatInput.Value())
	if remaining <= 0 || safe == "" {
		return
	}
	capped := TruncateUTF8Bytes(safe, remaining, "")
	if capped != "" {
		m.kopilot.chatInput.InsertString(capped)
	}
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
		if m.kopilot.streamingText != "" {
			content = m.kopilot.streamingText + "\n\n" + content
		}
		m.appendChatEntry(chatEntry{
			id:        fmt.Sprintf("turn-%d-cancelled", m.aiReqID),
			role:      "assistant",
			content:   content,
			thoughts:  strings.TrimSpace(m.kopilot.streamingThoughts),
			tools:     append([]string(nil), m.kopilot.streamTools...),
			toolSteps: append([]toolTraceStep(nil), m.kopilot.streamToolSteps...),
		})
	}
	m.kopilot.resetStreamBuffers()
	m.clampAllScrollOffsets()
}

func (m *Model) adjustChatScrollBack(delta int) {
	m.kopilot.scrollBack = min(max(m.kopilot.scrollBack+delta, 0), m.kopilotMaxScrollBack())
}

func (m *Model) kopilotMaxScrollBack() int {
	if !m.drawerOpen {
		return 0
	}
	lm := m.currentLayout(m.effectiveHeaderWorkspace())
	if lm.KopilotInnerW <= 0 || lm.KopilotChatH <= 0 {
		return 0
	}
	return m.kopilot.maxScrollBack(m.aiStreaming, m.activeKopilotLabel(), lm.KopilotInnerW, lm.KopilotChatH, m.theme, m.mdCache)
}

func (m *Model) handleChatKey(action KeyAction, msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch action {
	case ActionToggleDrawer:
		m.drawerOpen = false
		m.draggingDivider = false
		m.sel.clearSelection()
		m.sel.resetClickStreak()
		m.userToggledDrawer = true
		m.setFocus(FocusCanvas)
		m.clampAllScrollOffsets()
		return m, nil
	case ActionCopy:
		return m.handleCopyAction()
	case ActionBlurToCanvas:
		if strings.TrimSpace(m.kopilot.searchQuery) != "" {
			m.kopilot.clearSearch()
			m.statusMsg = "Kopilot search cleared"
			return m, nil
		}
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
		m.kopilot.chatInput, cmd = m.kopilot.chatInput.Update(msg)
		return m, cmd
	case ActionChatArrowDown:
		if m.canScrollChatArrow(false) {
			m.adjustChatScrollBack(-1)
			return m, nil
		}
		var cmd tea.Cmd
		m.kopilot.chatInput, cmd = m.kopilot.chatInput.Update(msg)
		return m, cmd
	case ActionInsertNewline:
		m.kopilot.chatInput.InsertString("\n")
		return m, nil
	case ActionSubmit:
		raw := m.kopilot.chatInput.Value()
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return m, nil
		}
		m.kopilot.chatInput.Reset()
		if !strings.ContainsRune(trimmed, '\n') && strings.HasPrefix(trimmed, ":") {
			return m.dispatchColonCommand(trimmed, engine.ActionShortcut)
		}
		m.appendChatEntry(chatEntry{
			id:      fmt.Sprintf("user-%d", len(m.kopilot.entries)+1),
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
		if m.kopilot.chatInput.Value() == "" {
			keyStr := msg.String()
			if keyStr == "/" && len(m.kopilot.entries) > 0 {
				return m.handleOpenKopilotSearch()
			}
			if strings.TrimSpace(m.kopilot.searchQuery) != "" {
				switch keyStr {
				case "n":
					m.jumpKopilotSearchMatch(1)
					return m, nil
				case "N", "shift+n":
					m.jumpKopilotSearchMatch(-1)
					return m, nil
				}
			}
		}
		var cmd tea.Cmd
		m.kopilot.chatInput, cmd = m.kopilot.chatInput.Update(msg)
		return m, cmd
	default:
		return m, nil
	}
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
	case m.aiStreaming && len(m.kopilot.streamToolSteps) > 0:
		last := m.kopilot.streamToolSteps[len(m.kopilot.streamToolSteps)-1]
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

func (m *Model) canScrollChatArrow(up bool) bool {
	if m.kopilot.chatInput.Value() == "" {
		return true
	}
	m.syncChatInputDimensions()
	li := m.kopilot.chatInput.LineInfo()
	if up {
		return m.kopilot.chatInput.Line() == 0 && li.RowOffset == 0
	}
	lastLine := max(m.kopilot.chatInput.LineCount()-1, 0)
	return m.kopilot.chatInput.Line() >= lastLine && li.RowOffset >= max(li.Height-1, 0)
}

func (m *Model) renderKopilotInner(innerW, innerH int, pal Palette) []string {
	if innerW <= 0 || innerH <= 0 {
		return nil
	}

	sessHeaderH, transH, taW, taH, framedComposer := kopilotLayoutMetrics(innerW, innerH)

	visibleSel, back := m.kopilot.visibleTranscriptReadOnly(m.aiStreaming, m.activeKopilotLabel(), innerW, transH, m.theme, m.mdCache)
	applyHL := m.sel.state.hasSelection() && m.sel.state.pane == SelectionPaneKopilot
	spanW := innerW
	if applyHL && m.sel.state.geom.ContentW > 0 {
		spanW = min(innerW, m.sel.state.geom.ContentW)
	}
	visibleTrans := make([]string, len(visibleSel))
	for i, sl := range visibleSel {
		if applyHL {
			if startCol, endCol, ok := m.sel.state.rowSpan(i, spanW); ok {
				visibleTrans[i] = HighlightStyledLine(sl.Styled, startCol, endCol, innerW, m.theme)
				continue
			}
		}
		visibleTrans[i] = sl.Styled
	}

	out := make([]string, 0, innerH)
	if sessHeaderH > 0 {
		prefix := "Session: " + SanitizeInline(m.sessionID)
		var suffix string
		if q := strings.TrimSpace(m.kopilot.searchQuery); q != "" {
			idx := SearchIndex{
				Query:   ParseSearchQuery(q),
				Matches: m.kopilot.searchMatches,
				Current: m.kopilot.searchMatchIdx,
			}
			suffix = fmt.Sprintf(" · /%s %s", clipWithEllipsis(SanitizeInline(q), max(innerW/4, 6)), idx.Indicator())
		}
		if back > 0 {
			suffix += fmt.Sprintf(" · ↑%d", back)
		}
		var text string
		if suffix != "" {
			if sufW := lipgloss.Width(suffix); sufW >= innerW {
				text = fitPlainCell(strings.TrimPrefix(suffix, " · "), innerW)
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

	// Pure zero-mutation read of cached composer snapshot (refreshed exclusively in NewModel/Update).
	compRaw := strings.Split(m.kopilot.composerView, "\n")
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

func (m *Model) jumpKopilotSearchMatch(delta int) {
	if strings.TrimSpace(m.kopilot.searchQuery) == "" {
		return
	}
	lm := m.currentLayout(m.effectiveHeaderWorkspace())
	if lm.KopilotInnerW <= 0 || lm.KopilotChatH <= 0 {
		return
	}
	lines := m.kopilot.ensurePrepared(m.aiStreaming, m.activeKopilotLabel(), lm.KopilotInnerW, m.theme, m.mdCache)
	n := len(m.kopilot.searchMatches)
	if n == 0 {
		if m.kopilot.searchError != "" {
			m.statusMsg = SanitizeInline(m.kopilot.searchError)
		} else {
			m.statusMsg = "No matches in Kopilot transcript"
		}
		return
	}
	next := (m.kopilot.searchMatchIdx + delta) % n
	if next < 0 {
		next += n
	}
	m.kopilot.searchMatchIdx = next
	m.kopilot.preparedValid = false
	m.scrollKopilotToSearchMatch(len(lines), lm.KopilotChatH)
	m.statusMsg = fmt.Sprintf("Kopilot match %d/%d", next+1, n)
}

func (m *Model) scrollKopilotToSearchMatch(totalLines, transH int) {
	if len(m.kopilot.searchMatches) == 0 || transH <= 0 {
		return
	}
	idx := clampIndex(m.kopilot.searchMatchIdx, len(m.kopilot.searchMatches))
	lineIdx := m.kopilot.searchMatches[idx]
	maxBack := max(totalLines-transH, 0)
	targetTop := max(lineIdx-transH/3, 0)
	targetBack := max(totalLines-transH-targetTop, 0)
	m.kopilot.scrollBack = min(max(targetBack, 0), maxBack)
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
