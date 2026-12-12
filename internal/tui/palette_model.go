package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

type filterTarget uint8

const (
	filterTargetCanvas filterTarget = iota
	filterTargetKopilot
)

// CommandPaletteModel owns the ":" command input, "/" filter input, bounded session
// command history, Stage-1/Stage-2 completion cursor, live CRD palette cache, seen namespaces,
// and Update-managed read-only input view snapshots.
type CommandPaletteModel struct {
	cmdInput       textinput.Model
	filterInput    textinput.Model
	filterTarget   filterTarget
	cmdHistory     CommandHistory
	cursor         int
	navigated      bool
	cache          PaletteCacheData
	seenNamespaces []string

	// Update-managed read-only snapshots consumed by View().
	cmdView    string
	filterView string
}

func (p *CommandPaletteModel) syncInputSnapshots(focus FocusMode) {
	switch focus {
	case FocusCommand:
		p.cmdView = StripNonSGR(strings.ReplaceAll(p.cmdInput.View(), "\r", ""))
	case FocusFilter:
		p.filterView = SanitizeMultiline(p.filterInput.View())
	}
}

func (p *CommandPaletteModel) resetNav() {
	p.cursor = 0
	p.navigated = false
}

func (p *CommandPaletteModel) clearOnClusterSwitch() {
	p.seenNamespaces = nil
	p.cache.Namespaces = nil
	p.cache.Targets = nil
	p.cache.Resources = nil
}

func (p *CommandPaletteModel) addSeenNamespace(raw string) {
	ns := strings.TrimSpace(SanitizeInline(raw))
	if ns == "" || strings.EqualFold(ns, "all") || ns == "-" {
		return
	}
	if slices.Contains(p.seenNamespaces, ns) || len(p.seenNamespaces) >= maxSeenNamespaces {
		return
	}
	p.seenNamespaces = append(p.seenNamespaces, ns)
}

func (p *CommandPaletteModel) recordViewNamespaces(disp Dispatcher, view *engine.ViewSpec) {
	if disp != nil {
		p.addSeenNamespace(disp.Workspace().Namespace)
	}
	if view == nil || view.Kind != engine.ViewDynamicTable {
		return
	}
	if ClassifyDynamicTable(view) != TableSubModeResourceList {
		return
	}
	nsCol := -1
	isNSTable := isNamespacesTableView(view)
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
			p.addSeenNamespace(r.Cells[nsCol])
		}
	}
}

func (p *CommandPaletteModel) snapshotCache(disp Dispatcher, currentView *engine.ViewSpec) {
	cache := PaletteCacheData{
		Namespaces: []string{"all"},
	}
	if disp != nil {
		ws := disp.Workspace()
		p.addSeenNamespace(ws.Namespace)
		if pcp, ok := disp.(engine.PaletteCacheProvider); ok && pcp != nil {
			pc := pcp.CachedPaletteData()
			cache.Contexts = append([]string(nil), pc.Contexts...)
			cache.KopilotProfiles = append([]string(nil), pc.KopilotProfiles...)
			cache.RouterProfiles = append([]string(nil), pc.RouterProfiles...)
			if len(pc.Resources) > 0 {
				limit := min(len(pc.Resources), engine.MaxDiscoveredPaletteResources)
				cache.Resources = make([]engine.DiscoveredResource, limit)
				for i := range limit {
					cp := pc.Resources[i]
					if len(cp.ShortNames) > 0 {
						cp.ShortNames = append([]string(nil), cp.ShortNames...)
					}
					cache.Resources[i] = cp
				}
			}
		}
	}
	cache.Namespaces = append(cache.Namespaces, p.seenNamespaces...)

	if currentView != nil {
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
		if ClassifyDynamicTable(currentView) == TableSubModeResourceList {
			for _, row := range currentView.Rows {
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
		if currentView.Graph != nil {
			for _, n := range currentView.Graph.Nodes {
				ref := n.Ref
				addTarget(&ref, n.ID)
			}
		}
	}
	p.cache = cache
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

func (m *Model) handleCommandKey(action KeyAction, msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch action {
	case ActionCancelInput:
		m.palette.cmdInput.Reset()
		m.palette.cmdHistory.ResetBrowse()
		m.palette.resetNav()
		m.setFocus(FocusCanvas)
		return m, nil
	case ActionCommandComplete:
		match := MatchPalette(m.palette.cmdInput.Value(), m.palette.cursor, m.palette.cache)
		if next, ok := AcceptCommandCompletion(m.palette.cmdInput.Value(), match); ok {
			m.palette.cmdInput.SetValue(next)
			m.palette.cmdInput.CursorEnd()
			m.palette.cmdHistory.ResetBrowse()
			m.palette.resetNav()
		}
		return m, nil
	case ActionSubmit:
		resolved, keepOpen := ResolveCommandSubmit(m.palette.cmdInput.Value(), m.palette.cursor, m.palette.navigated, m.palette.cache)
		if keepOpen {
			m.palette.cmdInput.SetValue(resolved)
			m.palette.cmdInput.CursorEnd()
			m.palette.cmdHistory.ResetBrowse()
			m.palette.resetNav()
			return m, nil
		}
		m.palette.cmdInput.Reset()
		m.palette.cmdHistory.ResetBrowse()
		m.palette.resetNav()
		m.setFocus(FocusCanvas)
		if resolved == "" {
			return m, nil
		}
		m.palette.cmdHistory.Record(resolved)
		return m.dispatchColonCommand(resolved, engine.ActionCLI)
	case ActionDelegateInput:
		keyStr := msg.String()
		switch keyStr {
		case "up", "ctrl+p":
			curVal := m.palette.cmdInput.Value()
			if m.palette.cmdHistory.Idx() >= 0 || curVal == "" {
				if val, ok := m.palette.cmdHistory.StepUp(curVal == ""); ok {
					m.palette.cmdInput.SetValue(val)
					m.palette.cmdInput.CursorEnd()
					m.palette.resetNav()
					return m, nil
				}
			}
			match := MatchPalette(curVal, m.palette.cursor, m.palette.cache)
			if len(match.Candidates) > 0 {
				m.palette.cursor = clampIndex(m.palette.cursor-1, len(match.Candidates))
				m.palette.navigated = true
			}
			return m, nil
		case "down", "ctrl+n":
			if m.palette.cmdHistory.Idx() >= 0 {
				if val, _, handled := m.palette.cmdHistory.StepDown(); handled {
					m.palette.cmdInput.SetValue(val)
					m.palette.cmdInput.CursorEnd()
					m.palette.resetNav()
					return m, nil
				}
			}
			match := MatchPalette(m.palette.cmdInput.Value(), m.palette.cursor, m.palette.cache)
			if len(match.Candidates) > 0 {
				m.palette.cursor = clampIndex(m.palette.cursor+1, len(match.Candidates))
				m.palette.navigated = true
			}
			return m, nil
		case "right":
			if m.palette.cmdInput.Position() >= len([]rune(m.palette.cmdInput.Value())) {
				match := MatchPalette(m.palette.cmdInput.Value(), m.palette.cursor, m.palette.cache)
				if next, ok := AcceptCommandCompletion(m.palette.cmdInput.Value(), match); ok {
					m.palette.cmdInput.SetValue(next)
					m.palette.cmdInput.CursorEnd()
					m.palette.cmdHistory.ResetBrowse()
					m.palette.resetNav()
					return m, nil
				}
			}
		}

		beforeVal := m.palette.cmdInput.Value()
		var cmd tea.Cmd
		m.palette.cmdInput, cmd = m.palette.cmdInput.Update(msg)
		afterVal := m.palette.cmdInput.Value()
		isNav := msg.Code == tea.KeyLeft || msg.Code == tea.KeyRight || msg.Code == tea.KeyHome || msg.Code == tea.KeyEnd
		if beforeVal != afterVal || !isNav {
			m.palette.cmdHistory.ResetBrowse()
		}
		if beforeVal != afterVal {
			m.palette.resetNav()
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
	if m.aiStreaming && isStateMutatingTier0Command(norm) {
		m.statusMsg = "AI stream active — press Ctrl-C to cancel first"
		return m, nil
	}
	if fields := strings.Fields(strings.TrimPrefix(norm, ":")); len(fields) > 0 {
		switch strings.ToLower(fields[0]) {
		case "logs":
			if hasFollowLogFlag(fields[1:]) {
				if _, ok := m.disp.(engine.LogStreamReader); ok {
					return m.startLogStreamFromCommand(norm)
				}
			}
		case "exec", "attach", "debug":
			if m.remoteExecutor() != nil {
				if _, ok := m.disp.(RemoteSessionPreparer); ok {
					return m.launchRemoteCommand(norm)
				}
			}
		case "cols", "sort", "wide":
			if m.canvas.currentView != nil && m.canvas.currentView.TableMeta != nil {
				input := norm
				if !hasExplicitViewScopeFlag(norm) {
					if scope := tableMetaScopeFlags(m.canvas.currentView.TableMeta); scope != "" {
						input = ":" + fields[0] + " " + scope
						if len(fields) > 1 {
							input += " " + strings.Join(fields[1:], " ")
						}
					}
				}
				originCmd := m.canvas.originCmd
				if originCmd == "" {
					originCmd = norm
				}
				return m.dispatchTier0(
					engine.Action{Kind: kind, Input: input, SessionID: m.sessionID},
					originCmd,
					m.canvas.originTarget,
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

func isStateMutatingTier0Command(input string) bool {
	fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(input), ":"))
	if len(fields) == 0 {
		return false
	}
	verb := strings.ToLower(fields[0])
	switch verb {
	case "ctx", "context", "contexts",
		"model", "policy", "mode",
		"undo", "new", "clear",
		"scale", "restart", "delete",
		"cordon", "uncordon", "drain", "trigger",
		"exec", "attach", "debug":
		return true
	case "ns", "namespace", "namespaces", "session", "sessions":
		return len(fields) >= 2 && !strings.HasPrefix(fields[1], "-")
	case "pf", "port-forward", "portforward":
		return len(fields) >= 2
	default:
		return false
	}
}

func hasFollowLogFlag(args []string) bool {
	for _, a := range args {
		if a == "-f" || a == "--follow" {
			return true
		}
	}
	return false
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
			m.sel.clearSelection()
			m.sel.resetClickStreak()
			m.kopilot.clearEntries()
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
			m.sel.clearSelection()
			m.sel.resetClickStreak()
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
		m.sel.clearSelection()
		m.sel.resetClickStreak()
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
				m.sel.clearSelection()
				m.sel.resetClickStreak()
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
			m.sel.clearSelection()
			m.sel.resetClickStreak()
			m.statusMsg = "Mouse mode: off"
		default:
			m.statusMsg = fmt.Sprintf("Invalid mouse mode %q: expected on or off", SanitizeInline(fields[1]))
		}
		return true, m, nil

	case "copy":
		next, cmd := m.handleCopyCommand(fields[1:])
		return true, next, cmd

	case "connect", "setup":
		if len(fields) > 1 {
			m.statusMsg = "Usage: :connect"
			return true, m, nil
		}
		next, cmd := m.openConnectOverlay()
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
	if m.palette.filterTarget == filterTargetKopilot {
		switch action {
		case ActionCancelInput:
			m.kopilot.clearSearch()
			m.palette.filterInput.SetValue("")
			m.palette.filterTarget = filterTargetCanvas
			m.setFocus(FocusChat)
			return m, nil
		case ActionSubmit:
			m.applyKopilotSearchValue(m.palette.filterInput.Value())
			m.palette.filterTarget = filterTargetCanvas
			m.setFocus(FocusChat)
			return m, nil
		case ActionDelegateInput:
			var cmd tea.Cmd
			m.palette.filterInput, cmd = m.palette.filterInput.Update(msg)
			m.applyKopilotSearchValue(m.palette.filterInput.Value())
			return m, cmd
		default:
			return m, nil
		}
	}

	switch action {
	case ActionCancelInput:
		m.clearFilterState()
		m.canvas.cursor = 0
		m.setFocus(FocusCanvas)
		m.syncActiveResourceForView(m.canvas.currentView)
		return m, nil
	case ActionSubmit:
		m.applyCanvasSearchValue(m.palette.filterInput.Value())
		m.setFocus(FocusCanvas)
		m.syncActiveResourceForView(m.canvas.currentView)
		return m, nil
	case ActionDelegateInput:
		var cmd tea.Cmd
		m.palette.filterInput, cmd = m.palette.filterInput.Update(msg)
		m.applyCanvasSearchValue(m.palette.filterInput.Value())
		m.syncActiveResourceForView(m.canvas.currentView)
		return m, cmd
	default:
		return m, nil
	}
}

func (m *Model) applyCanvasSearchValue(val string) {
	m.canvas.activeFilter = val
	m.canvas.cursor = 0
	m.canvas.searchMatchIdx = 0
	m.canvas.invalidateAllCaches()
	if sq := ParseSearchQuery(val); !sq.Valid() && sq.ErrorMessage() != "" {
		m.statusMsg = SanitizeInline(sq.ErrorMessage())
	}
	if !m.canvas.isTableListMode() && strings.TrimSpace(val) != "" {
		m.scrollCanvasToSearchMatch()
	}
}

func (m *Model) applyKopilotSearchValue(val string) {
	m.kopilot.searchQuery = val
	m.kopilot.searchMatchIdx = 0
	m.kopilot.preparedValid = false
	if sq := ParseSearchQuery(val); !sq.Valid() && sq.ErrorMessage() != "" {
		m.statusMsg = SanitizeInline(sq.ErrorMessage())
	}
	if strings.TrimSpace(val) != "" {
		lm := m.currentLayout(m.effectiveHeaderWorkspace())
		if lm.KopilotInnerW > 0 && lm.KopilotChatH > 0 {
			lines := m.kopilot.ensurePrepared(m.aiStreaming, m.activeKopilotLabel(), lm.KopilotInnerW, m.theme, m.mdCache)
			m.scrollKopilotToSearchMatch(len(lines), lm.KopilotChatH)
		}
	}
}

func (m *Model) handleOpenFilter() (tea.Model, tea.Cmd) {
	if m.canvas.currentView == nil {
		m.statusMsg = "Nothing to search"
		return m, nil
	}
	m.palette.filterTarget = filterTargetCanvas
	if m.canvas.isTableListMode() {
		m.palette.filterInput.Placeholder = "filter table (col=val, !pat, /re/)..."
	} else {
		m.palette.filterInput.Placeholder = "search view (/re/, !pat)..."
	}
	m.palette.filterInput.SetValue(m.canvas.activeFilter)
	m.palette.filterInput.CursorEnd()
	m.setFocus(FocusFilter)
	return m, nil
}

func (m *Model) handleOpenKopilotSearch() (tea.Model, tea.Cmd) {
	m.palette.filterTarget = filterTargetKopilot
	m.palette.filterInput.Placeholder = "search Kopilot transcript (/re/, !pat)..."
	m.palette.filterInput.SetValue(m.kopilot.searchQuery)
	m.palette.filterInput.CursorEnd()
	m.setFocus(FocusFilter)
	return m, nil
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
