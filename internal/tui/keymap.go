package tui

import (
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

// FocusMode selects which UI surface owns keyboard input when no modal overlay is open.
type FocusMode int

const (
	// FocusCanvas delegates navigation and resource hotkeys to the active cluster canvas.
	FocusCanvas FocusMode = iota
	// FocusCommand captures Tier-0 ":" commands via the top command input.
	FocusCommand
	// FocusFilter captures live "/" table filter queries.
	FocusFilter
	// FocusChat focuses the Kopilot drawer composer and transcript.
	FocusChat
)

// OverlayKind selects the active modal overlay rendered over the workspace.
type OverlayKind int

const (
	// OverlayNone indicates no modal overlay is active.
	OverlayNone OverlayKind = iota
	// OverlayPayload displays the Ctrl-V SafeProjection outbound payload inspector.
	OverlayPayload
	// OverlayHelp displays the "?" categorized keybinding cheat sheet.
	OverlayHelp
	// OverlayColumns displays the "c" interactive table column visibility and reorder modal.
	OverlayColumns
	// OverlaySecretDecode displays the ephemeral local-only "x" Secret decode modal.
	OverlaySecretDecode
	// OverlayConnect displays the ":connect" zero-friction Kopilot onboarding modal.
	OverlayConnect
)

// KeyAction identifies the normalized intent resolved from a key press in a given focus/overlay.
type KeyAction int

const (
	// ActionIgnore drops an unhandled key without forwarding to child widgets.
	ActionIgnore KeyAction = iota
	// ActionDelegateInput forwards the key event to the active text widget.
	ActionDelegateInput
	// ActionCtrlC cancels active lanes or quits when both lanes are idle.
	ActionCtrlC
	// ActionOverlayPayload opens the Ctrl-V outbound payload inspector.
	ActionOverlayPayload
	// ActionOverlayHelp opens the "?" keybinding help modal.
	ActionOverlayHelp
	// ActionOverlayClose dismisses the open overlay and restores prior focus.
	ActionOverlayClose
	// ActionToggleDrawer toggles the Kopilot drawer visibility and focus.
	ActionToggleDrawer
	// ActionBlurToCanvas blurs FocusChat back to FocusCanvas without clearing the draft.
	ActionBlurToCanvas
	// ActionCanvasEsc clears an active filter or pops ViewHistory on FocusCanvas.
	ActionCanvasEsc
	// ActionCancelInput exits FocusCommand or FocusFilter back to FocusCanvas.
	ActionCancelInput
	// ActionSubmit submits the active input (Command, Filter, or Chat).
	ActionSubmit
	// ActionCanvasEnter executes contextual Enter on FocusCanvas.
	ActionCanvasEnter
	// ActionInsertNewline inserts a newline into the FocusChat textarea composer.
	ActionInsertNewline
	// ActionSwitchFocus switches focus between FocusCanvas and FocusChat.
	ActionSwitchFocus
	// ActionPageUp scrolls up by a page.
	ActionPageUp
	// ActionPageDown scrolls down by a page.
	ActionPageDown
	// ActionScrollDown moves cursor or scroll offset down one line/row.
	ActionScrollDown
	// ActionScrollUp moves cursor or scroll offset up one line/row.
	ActionScrollUp
	// ActionScrollTop jumps to the top row or scroll offset.
	ActionScrollTop
	// ActionScrollBottom jumps to the bottom row or scroll offset.
	ActionScrollBottom
	// ActionLogs triggers Tier-0 log inspection ("l").
	ActionLogs
	// ActionDescribe triggers Tier-0 SafeProjection describe ("d").
	ActionDescribe
	// ActionYAML triggers Tier-0 SafeProjection YAML ("y").
	ActionYAML
	// ActionDiagnose triggers Tier-0 workload diagnostics ("I" / "shift+i").
	ActionDiagnose
	// ActionToggleTopo toggles topology direction ("t").
	ActionToggleTopo
	// ActionRefresh re-dispatches the current view's origin command/target ("r").
	ActionRefresh
	// ActionToggleLive toggles auto-refresh on live :dash cockpits ("p").
	ActionToggleLive
	// ActionChip1 executes ActionChip[0] ("1").
	ActionChip1
	// ActionChip2 executes ActionChip[1] ("2").
	ActionChip2
	// ActionChip3 executes ActionChip[2] ("3").
	ActionChip3
	// ActionChip4 executes ActionChip[3] ("4").
	ActionChip4
	// ActionAllNamespaces switches workspace scope to all namespaces ("0" in FocusCanvas).
	ActionAllNamespaces
	// ActionOpenCommand opens the ":" Tier-0 command bar.
	ActionOpenCommand
	// ActionOpenFilter opens the "/" live table filter input.
	ActionOpenFilter
	// ActionFocusChat opens the Kopilot drawer and focuses the composer ("i").
	ActionFocusChat
	// ActionQuit cancels active lanes and exits the TUI ("q").
	ActionQuit
	// ActionResizeLeft shrinks the left workspace split pane (Alt+Left in Canvas/Chat, "[" in Canvas).
	ActionResizeLeft
	// ActionResizeRight expands the left workspace split pane (Alt+Right in Canvas/Chat, "]" in Canvas).
	ActionResizeRight
	// ActionResizeReset resets or cycles the workspace split preset ("=" in Canvas).
	ActionResizeReset
	// ActionCommandComplete accepts the active command palette completion candidate ("Tab" in FocusCommand).
	ActionCommandComplete
	// ActionToggleWrap toggles left-pane line wrapping ("w" in FocusCanvas).
	ActionToggleWrap
	// ActionChatArrowUp scrolls the Kopilot transcript up on Bare Up arrow at the top boundary of chatInput.
	ActionChatArrowUp
	// ActionChatArrowDown scrolls the Kopilot transcript down on Bare Down arrow at the bottom boundary of chatInput.
	ActionChatArrowDown
	// ActionOpenColumns opens the "c" column picker modal on customizable tables.
	ActionOpenColumns
	// ActionToggleWide toggles extended Wide columns ("W" / "shift+w" in FocusCanvas).
	ActionToggleWide
	// ActionCycleSort cycles table sorting on sortable views ("s" in FocusCanvas).
	ActionCycleSort
	// ActionColumnsToggle toggles visibility of the selected column inside OverlayColumns ("Space").
	ActionColumnsToggle
	// ActionColumnsMoveUp moves the selected column earlier inside OverlayColumns ("K").
	ActionColumnsMoveUp
	// ActionColumnsMoveDown moves the selected column later inside OverlayColumns ("J").
	ActionColumnsMoveDown
	// ActionColumnsApply applies the column draft to the active session ("Enter" in OverlayColumns).
	ActionColumnsApply
	// ActionColumnsSave applies and saves the column draft to views.yaml ("S" in OverlayColumns).
	ActionColumnsSave
	// ActionColumnsReset resets column customization to defaults ("R" in OverlayColumns).
	ActionColumnsReset
	// ActionCopy copies active selection or focus-aware content to clipboard ("ctrl+y").
	ActionCopy
	// ActionToggleGraphExpand toggles full tier/node unfolding on topology views ("e" in FocusCanvas).
	ActionToggleGraphExpand
	// ActionToggleGraphEdges toggles selected-node vs all Wire Flow edges on topology views ("E" / "shift+e" in FocusCanvas).
	ActionToggleGraphEdges
	// ActionSearchNext jumps to the next "/" search match ("n" in FocusCanvas / OverlayHelp / OverlayPayload).
	ActionSearchNext
	// ActionSearchPrev jumps to the previous "/" search match ("N" / "shift+n" in FocusCanvas / OverlayHelp / OverlayPayload).
	ActionSearchPrev
	// ActionOverlayClearSearch clears an active in-overlay "/" search query before closing the overlay on Esc.
	ActionOverlayClearSearch
	// ActionToggleLogFollow toggles live log follow streaming ("f" in FocusCanvas on log views).
	ActionToggleLogFollow
	// ActionSecretDecode opens the ephemeral local-only Secret decode modal ("x" on v1/secrets rows).
	ActionSecretDecode
	// ActionSecretToggleReveal toggles masked vs revealed values inside OverlaySecretDecode ("Space" / "r").
	ActionSecretToggleReveal
	// ActionExecShell opens an in-process interactive pod/container exec session ("S" / "shift+s").
	ActionExecShell
	// ActionDebugPod injects and attaches an ephemeral debug container ("B" / "shift+b").
	ActionDebugPod
	// ActionPortForward starts or inspects loopback-only port-forwards ("F" / "shift+f").
	ActionPortForward
	// ActionRolloutRestart previews a Tier-0 rollout restart ("R" / "shift+r").
	ActionRolloutRestart
	// ActionDeleteResource previews a Tier-0 delete or stops a port-forward ("D" / "shift+d").
	ActionDeleteResource
	// ActionCordonNode previews a Tier-0 node cordon ("C" / "shift+c").
	ActionCordonNode
	// ActionUncordonNode previews a Tier-0 node uncordon ("U" / "shift+u").
	ActionUncordonNode
	// ActionTriggerCronJob previews a manual Job trigger from a CronJob ("T" / "shift+t").
	ActionTriggerCronJob
	// ActionRedraw clears the terminal buffer and forces a full-screen repaint ("ctrl+l").
	ActionRedraw
)

// KeyMap holds the collision-free keybindings across all canvas, input, and overlay modes.
type KeyMap struct {
	CtrlC             key.Binding
	OverlayPayload    key.Binding
	OverlayHelp       key.Binding
	OverlayEsc        key.Binding
	ToggleDrawer      key.Binding
	CanvasEsc         key.Binding
	ChatEsc           key.Binding
	Enter             key.Binding
	InsertNewline     key.Binding
	SwitchFocus       key.Binding
	PageUp            key.Binding
	PageDown          key.Binding
	ScrollDown        key.Binding
	ScrollUp          key.Binding
	ScrollTop         key.Binding
	ScrollBottom      key.Binding
	Logs              key.Binding
	Describe          key.Binding
	YAML              key.Binding
	Diagnose          key.Binding
	ToggleTopo        key.Binding
	Refresh           key.Binding
	ToggleLive        key.Binding
	Chip1             key.Binding
	Chip2             key.Binding
	Chip3             key.Binding
	Chip4             key.Binding
	AllNamespaces     key.Binding
	OpenCommand       key.Binding
	OpenFilter        key.Binding
	FocusChat         key.Binding
	Quit              key.Binding
	ResizeLeft        key.Binding
	ResizeRight       key.Binding
	CanvasResizeLeft  key.Binding
	CanvasResizeRight key.Binding
	ResizeReset       key.Binding
	CommandComplete   key.Binding
	ToggleWrap        key.Binding
	OpenColumns       key.Binding
	ToggleWide        key.Binding
	CycleSort         key.Binding
	ChatArrowUp       key.Binding
	ChatArrowDown     key.Binding
	Copy              key.Binding
	ToggleGraphExpand key.Binding
	ToggleGraphEdges  key.Binding
	SearchNext        key.Binding
	SearchPrev        key.Binding
	LogFollow         key.Binding
	SecretDecode      key.Binding
	ExecShell         key.Binding
	DebugPod          key.Binding
	PortForward       key.Binding
	RolloutRestart    key.Binding
	DeleteResource    key.Binding
	CordonNode        key.Binding
	UncordonNode      key.Binding
	TriggerCronJob    key.Binding
	Redraw            key.Binding
}

// DefaultKeyMap returns the canonical k9s-compatible keybindings with zero intra-mode collisions.
func DefaultKeyMap() KeyMap {
	return KeyMap{
		CtrlC:             key.NewBinding(key.WithKeys("ctrl+c"), key.WithHelp("ctrl+c", "cancel / quit")),
		OverlayPayload:    key.NewBinding(key.WithKeys("ctrl+v"), key.WithHelp("ctrl+v", "payload inspector")),
		OverlayHelp:       key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "help overlay")),
		OverlayEsc:        key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "close overlay")),
		ToggleDrawer:      key.NewBinding(key.WithKeys("ctrl+t"), key.WithHelp("ctrl+t", "toggle kopilot drawer")),
		CanvasEsc:         key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "clear filter / back")),
		ChatEsc:           key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "blur to canvas")),
		Enter:             key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "open / submit")),
		InsertNewline:     key.NewBinding(key.WithKeys("shift+enter", "alt+enter", "ctrl+j"), key.WithHelp("shift+enter", "newline in chat")),
		SwitchFocus:       key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "switch canvas/chat")),
		PageUp:            key.NewBinding(key.WithKeys("pgup", "ctrl+u"), key.WithHelp("pgup/ctrl+u", "page up")),
		PageDown:          key.NewBinding(key.WithKeys("pgdown", "ctrl+d"), key.WithHelp("pgdown/ctrl+d", "page down")),
		ScrollDown:        key.NewBinding(key.WithKeys("j", "down"), key.WithHelp("j/down", "down")),
		ScrollUp:          key.NewBinding(key.WithKeys("k", "up"), key.WithHelp("k/up", "up")),
		ScrollTop:         key.NewBinding(key.WithKeys("g"), key.WithHelp("g", "top")),
		ScrollBottom:      key.NewBinding(key.WithKeys("G", "shift+g"), key.WithHelp("G", "bottom")),
		Logs:              key.NewBinding(key.WithKeys("l"), key.WithHelp("l", "pod/workload logs")),
		Describe:          key.NewBinding(key.WithKeys("d"), key.WithHelp("d", "describe (redacted)")),
		YAML:              key.NewBinding(key.WithKeys("y"), key.WithHelp("y", "yaml (redacted)")),
		Diagnose:          key.NewBinding(key.WithKeys("I", "shift+i"), key.WithHelp("I", "Tier-0 diagnose")),
		ToggleTopo:        key.NewBinding(key.WithKeys("t"), key.WithHelp("t", "toggle topology dir")),
		Refresh:           key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "refresh view")),
		ToggleLive:        key.NewBinding(key.WithKeys("p"), key.WithHelp("p", "pause/resume live")),
		Chip1:             key.NewBinding(key.WithKeys("1"), key.WithHelp("1", "action chip 1")),
		Chip2:             key.NewBinding(key.WithKeys("2"), key.WithHelp("2", "action chip 2")),
		Chip3:             key.NewBinding(key.WithKeys("3"), key.WithHelp("3", "action chip 3")),
		Chip4:             key.NewBinding(key.WithKeys("4"), key.WithHelp("4", "action chip 4")),
		AllNamespaces:     key.NewBinding(key.WithKeys("0"), key.WithHelp("0", "all namespaces")),
		OpenCommand:       key.NewBinding(key.WithKeys(":"), key.WithHelp(":", "command bar")),
		OpenFilter:        key.NewBinding(key.WithKeys("/"), key.WithHelp("/", "filter / search pane")),
		FocusChat:         key.NewBinding(key.WithKeys("i"), key.WithHelp("i", "focus kopilot chat")),
		Quit:              key.NewBinding(key.WithKeys("q"), key.WithHelp("q", "quit")),
		ResizeLeft:        key.NewBinding(key.WithKeys("alt+left"), key.WithHelp("alt+←", "shrink left pane")),
		ResizeRight:       key.NewBinding(key.WithKeys("alt+right"), key.WithHelp("alt+→", "expand left pane")),
		CanvasResizeLeft:  key.NewBinding(key.WithKeys("["), key.WithHelp("[", "shrink left pane")),
		CanvasResizeRight: key.NewBinding(key.WithKeys("]"), key.WithHelp("]", "expand left pane")),
		ResizeReset:       key.NewBinding(key.WithKeys("="), key.WithHelp("=", "reset split preset")),
		CommandComplete:   key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "complete command")),
		ToggleWrap:        key.NewBinding(key.WithKeys("w"), key.WithHelp("w", "toggle line wrap")),
		OpenColumns:       key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "column picker")),
		ToggleWide:        key.NewBinding(key.WithKeys("W", "shift+w"), key.WithHelp("W", "toggle wide table")),
		CycleSort:         key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "cycle column sort")),
		ChatArrowUp:       key.NewBinding(key.WithKeys("up"), key.WithHelp("up", "scroll transcript up")),
		ChatArrowDown:     key.NewBinding(key.WithKeys("down"), key.WithHelp("down", "scroll transcript down")),
		Copy:              key.NewBinding(key.WithKeys("ctrl+y"), key.WithHelp("ctrl+y", "copy reply / row / view")),
		ToggleGraphExpand: key.NewBinding(key.WithKeys("e"), key.WithHelp("e", "expand/collapse topology")),
		ToggleGraphEdges:  key.NewBinding(key.WithKeys("E", "shift+e"), key.WithHelp("E", "all/selected wire edges")),
		SearchNext:        key.NewBinding(key.WithKeys("n"), key.WithHelp("n", "next search match")),
		SearchPrev:        key.NewBinding(key.WithKeys("N", "shift+n"), key.WithHelp("N", "prev search match")),
		LogFollow:         key.NewBinding(key.WithKeys("f"), key.WithHelp("f", "toggle live log follow")),
		SecretDecode:      key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "decode secret (local)")),
		ExecShell:         key.NewBinding(key.WithKeys("S", "shift+s"), key.WithHelp("S", "pod/container exec")),
		DebugPod:          key.NewBinding(key.WithKeys("B", "shift+b"), key.WithHelp("B", "ephemeral debug pod")),
		PortForward:       key.NewBinding(key.WithKeys("F", "shift+f"), key.WithHelp("F", "loopback port-forward")),
		RolloutRestart:    key.NewBinding(key.WithKeys("R", "shift+r"), key.WithHelp("R", "rollout restart")),
		DeleteResource:    key.NewBinding(key.WithKeys("D", "shift+d"), key.WithHelp("D", "delete / stop pf")),
		CordonNode:        key.NewBinding(key.WithKeys("C", "shift+c"), key.WithHelp("C", "cordon node")),
		UncordonNode:      key.NewBinding(key.WithKeys("U", "shift+u"), key.WithHelp("U", "uncordon node")),
		TriggerCronJob:    key.NewBinding(key.WithKeys("T", "shift+t"), key.WithHelp("T", "trigger cronjob")),
		Redraw:            key.NewBinding(key.WithKeys("ctrl+l"), key.WithHelp("ctrl+l", "redraw screen")),
	}
}

// ResolveKey maps msg under overlay and focus strictly according to the §3.5 collision matrix.
func ResolveKey(overlay OverlayKind, focus FocusMode, msg tea.KeyPressMsg, km KeyMap) KeyAction {
	if key.Matches(msg, km.CtrlC) {
		return ActionCtrlC
	}
	if key.Matches(msg, km.Redraw) {
		return ActionRedraw
	}

	switch overlay {
	case OverlayPayload, OverlayHelp:
		return ResolveOverlayKeyWithSearch(overlay, msg, km, false, false)
	case OverlayColumns:
		return resolveColumnsOverlayKey(msg, km)
	case OverlaySecretDecode:
		return resolveSecretOverlayKey(msg, km)
	case OverlayConnect:
		return resolveConnectOverlayKey(msg, km)
	case OverlayNone:
	}

	if key.Matches(msg, km.OverlayPayload) {
		return ActionOverlayPayload
	}

	switch focus {
	case FocusCommand:
		return resolveSingleLineInputKey(msg, km, true)
	case FocusFilter:
		return resolveSingleLineInputKey(msg, km, false)
	case FocusChat:
		return resolveChatKey(msg, km)
	case FocusCanvas:
		return resolveCanvasKey(msg, km)
	default:
		return ActionIgnore
	}
}

// ResolveOverlayKeyWithSearch resolves msg for an active modal overlay taking in-overlay "/"
// search state into account:
//   - While searchInputActive is true, keys route to the overlay search bar (Enter submits,
//     Esc cancels input without closing the overlay, printable characters delegate to input).
//   - While searchQueryActive is true on OverlayHelp or OverlayPayload, Esc emits
//     ActionOverlayClearSearch before a subsequent Esc emits ActionOverlayClose.
func ResolveOverlayKeyWithSearch(overlay OverlayKind, msg tea.KeyPressMsg, km KeyMap, searchInputActive, searchQueryActive bool) KeyAction {
	if key.Matches(msg, km.CtrlC) {
		return ActionCtrlC
	}
	if key.Matches(msg, km.Redraw) {
		return ActionRedraw
	}
	switch overlay {
	case OverlayPayload, OverlayHelp:
		if searchInputActive {
			return resolveSingleLineInputKey(msg, km, false)
		}
		if searchQueryActive && key.Matches(msg, km.OverlayEsc) {
			return ActionOverlayClearSearch
		}
		if overlay == OverlayPayload && key.Matches(msg, km.OverlayPayload, km.OverlayEsc, km.Quit) {
			return ActionOverlayClose
		}
		if overlay == OverlayHelp && key.Matches(msg, km.OverlayHelp, km.OverlayEsc, km.Quit) {
			return ActionOverlayClose
		}
		if key.Matches(msg, km.OpenFilter) {
			return ActionOpenFilter
		}
		if key.Matches(msg, km.SearchNext) {
			return ActionSearchNext
		}
		if key.Matches(msg, km.SearchPrev) {
			return ActionSearchPrev
		}
		return resolveScrollKey(msg, km)
	case OverlayColumns:
		return resolveColumnsOverlayKey(msg, km)
	case OverlaySecretDecode:
		return resolveSecretOverlayKey(msg, km)
	case OverlayConnect:
		return resolveConnectOverlayKey(msg, km)
	default:
		return ActionIgnore
	}
}

func resolveScrollKey(msg tea.KeyPressMsg, km KeyMap) KeyAction {
	switch {
	case key.Matches(msg, km.PageUp):
		return ActionPageUp
	case key.Matches(msg, km.PageDown):
		return ActionPageDown
	case key.Matches(msg, km.ScrollDown):
		return ActionScrollDown
	case key.Matches(msg, km.ScrollUp):
		return ActionScrollUp
	case key.Matches(msg, km.ScrollTop):
		return ActionScrollTop
	case key.Matches(msg, km.ScrollBottom):
		return ActionScrollBottom
	default:
		return ActionIgnore
	}
}

func resolveSingleLineInputKey(msg tea.KeyPressMsg, km KeyMap, allowComplete bool) KeyAction {
	switch {
	case key.Matches(msg, km.ChatEsc):
		return ActionCancelInput
	case key.Matches(msg, km.Enter):
		return ActionSubmit
	case allowComplete && key.Matches(msg, km.CommandComplete):
		return ActionCommandComplete
	case key.Matches(msg, km.ToggleDrawer, km.InsertNewline, km.SwitchFocus, km.PageUp, km.PageDown, km.Copy):
		return ActionIgnore
	default:
		return ActionDelegateInput
	}
}

func resolveChatKey(msg tea.KeyPressMsg, km KeyMap) KeyAction {
	switch {
	case key.Matches(msg, km.ToggleDrawer):
		return ActionToggleDrawer
	case key.Matches(msg, km.ChatEsc):
		return ActionBlurToCanvas
	case key.Matches(msg, km.Enter):
		return ActionSubmit
	case key.Matches(msg, km.InsertNewline):
		return ActionInsertNewline
	case key.Matches(msg, km.SwitchFocus):
		return ActionSwitchFocus
	case key.Matches(msg, km.ResizeLeft):
		return ActionResizeLeft
	case key.Matches(msg, km.ResizeRight):
		return ActionResizeRight
	case key.Matches(msg, km.PageUp):
		return ActionPageUp
	case key.Matches(msg, km.PageDown):
		return ActionPageDown
	case key.Matches(msg, km.ChatArrowUp):
		return ActionChatArrowUp
	case key.Matches(msg, km.ChatArrowDown):
		return ActionChatArrowDown
	case key.Matches(msg, km.Copy):
		return ActionCopy
	default:
		return ActionDelegateInput
	}
}

func resolveCanvasKey(msg tea.KeyPressMsg, km KeyMap) KeyAction {
	canvasBindings := []struct {
		binding key.Binding
		action  KeyAction
	}{
		{km.ToggleDrawer, ActionToggleDrawer},
		{km.CanvasEsc, ActionCanvasEsc},
		{km.Enter, ActionCanvasEnter},
		{km.SwitchFocus, ActionSwitchFocus},
		{km.Logs, ActionLogs},
		{km.LogFollow, ActionToggleLogFollow},
		{km.Describe, ActionDescribe},
		{km.YAML, ActionYAML},
		{km.SecretDecode, ActionSecretDecode},
		{km.Diagnose, ActionDiagnose},
		{km.ToggleTopo, ActionToggleTopo},
		{km.ToggleGraphExpand, ActionToggleGraphExpand},
		{km.ToggleGraphEdges, ActionToggleGraphEdges},
		{km.ToggleWrap, ActionToggleWrap},
		{km.OpenColumns, ActionOpenColumns},
		{km.ToggleWide, ActionToggleWide},
		{km.CycleSort, ActionCycleSort},
		{km.Refresh, ActionRefresh},
		{km.ToggleLive, ActionToggleLive},
		{km.AllNamespaces, ActionAllNamespaces},
		{km.Chip1, ActionChip1},
		{km.Chip2, ActionChip2},
		{km.Chip3, ActionChip3},
		{km.Chip4, ActionChip4},
		{km.OpenCommand, ActionOpenCommand},
		{km.OpenFilter, ActionOpenFilter},
		{km.SearchNext, ActionSearchNext},
		{km.SearchPrev, ActionSearchPrev},
		{km.FocusChat, ActionFocusChat},
		{km.OverlayHelp, ActionOverlayHelp},
		{km.Quit, ActionQuit},
		{km.ResizeLeft, ActionResizeLeft},
		{km.CanvasResizeLeft, ActionResizeLeft},
		{km.ResizeRight, ActionResizeRight},
		{km.CanvasResizeRight, ActionResizeRight},
		{km.ResizeReset, ActionResizeReset},
		{km.Copy, ActionCopy},
		{km.ExecShell, ActionExecShell},
		{km.DebugPod, ActionDebugPod},
		{km.PortForward, ActionPortForward},
		{km.RolloutRestart, ActionRolloutRestart},
		{km.DeleteResource, ActionDeleteResource},
		{km.CordonNode, ActionCordonNode},
		{km.UncordonNode, ActionUncordonNode},
		{km.TriggerCronJob, ActionTriggerCronJob},
	}
	for _, entry := range canvasBindings {
		if key.Matches(msg, entry.binding) {
			return entry.action
		}
	}
	return resolveScrollKey(msg, km)
}

func resolveColumnsOverlayKey(msg tea.KeyPressMsg, km KeyMap) KeyAction {
	switch {
	case key.Matches(msg, km.OverlayEsc, km.OpenColumns, km.Quit):
		return ActionOverlayClose
	case key.Matches(msg, km.Enter):
		return ActionColumnsApply
	case msg.Code == tea.KeySpace || msg.String() == " " || msg.String() == "space":
		return ActionColumnsToggle
	case msg.String() == "K" || msg.String() == "shift+k":
		return ActionColumnsMoveUp
	case msg.String() == "J" || msg.String() == "shift+j":
		return ActionColumnsMoveDown
	case msg.String() == "S" || msg.String() == "shift+s":
		return ActionColumnsSave
	case msg.String() == "R" || msg.String() == "shift+r":
		return ActionColumnsReset
	default:
		return resolveScrollKey(msg, km)
	}
}

func resolveSecretOverlayKey(msg tea.KeyPressMsg, km KeyMap) KeyAction {
	switch {
	case key.Matches(msg, km.OverlayEsc, km.Quit, km.SecretDecode):
		return ActionOverlayClose
	case msg.Code == tea.KeySpace || msg.String() == " " || msg.String() == "space" || key.Matches(msg, km.Refresh):
		return ActionSecretToggleReveal
	default:
		return resolveScrollKey(msg, km)
	}
}

func resolveConnectOverlayKey(msg tea.KeyPressMsg, km KeyMap) KeyAction {
	switch {
	case key.Matches(msg, km.OverlayEsc):
		return ActionOverlayClose
	case key.Matches(msg, km.Enter):
		return ActionSubmit
	default:
		return ActionDelegateInput
	}
}

// HelpSection groups related keybindings for display in OverlayHelp.
type HelpSection struct {
	Title    string
	Bindings []key.Binding
}

// HelpSections returns the categorized keybinding groups rendered by the scrollable OverlayHelp.
func HelpSections(km KeyMap) []HelpSection {
	return []HelpSection{
		{
			Title: "Navigation",
			Bindings: []key.Binding{
				km.ScrollDown, km.ScrollUp, km.PageDown, km.PageUp,
				km.ScrollTop, km.ScrollBottom, km.Enter, km.CanvasEsc,
				km.OpenCommand, km.OpenFilter,
				key.NewBinding(key.WithKeys("n", "N", "shift+n"), key.WithHelp("n/N", "next / prev search match")),
			},
		},
		{
			Title: "Inspection & Topology",
			Bindings: []key.Binding{
				km.Logs, km.Describe, km.YAML, km.Diagnose,
				km.ToggleTopo, km.ToggleGraphExpand, km.ToggleGraphEdges,
				km.ToggleWrap,
				key.NewBinding(key.WithKeys("r", "ctrl+l"), key.WithHelp("r/ctrl+l", "refresh view / redraw screen")),
				km.ToggleLive,
				km.OpenColumns, km.ToggleWide, km.CycleSort,
				km.AllNamespaces,
				key.NewBinding(key.WithKeys("1", "2", "3", "4"), key.WithHelp("1-4", "action chips 1-4")),
			},
		},
		{
			Title: "Kopilot",
			Bindings: []key.Binding{
				km.FocusChat, km.ToggleDrawer, km.SwitchFocus,
				key.NewBinding(key.WithKeys("enter", "shift+enter", "alt+enter", "ctrl+j"), key.WithHelp("enter/shift+enter", "send / newline in chat")),
				km.ChatEsc, km.Copy,
				key.NewBinding(key.WithKeys("up", "down", "pgup", "pgdown"), key.WithHelp("↑/↓,pgup/dn", "scroll transcript")),
				key.NewBinding(key.WithKeys("a", "f", "x", "esc"), key.WithHelp("a/f/x,esc", "diff: approve / force / reject")),
				key.NewBinding(key.WithKeys("alt+left", "alt+right", "[", "]", "="), key.WithHelp("alt+←/→,[/],=", "resize / reset split")),
			},
		},
		{
			Title: "Operations & Remote",
			Bindings: []key.Binding{
				km.LogFollow, km.SecretDecode,
				key.NewBinding(key.WithKeys("S", "B"), key.WithHelp("S/B", "pod exec / ephemeral debug")),
				km.PortForward,
				key.NewBinding(key.WithKeys("R", "D"), key.WithHelp("R/D", "rollout restart / delete")),
				key.NewBinding(key.WithKeys("C", "U", "T"), key.WithHelp("C/U/T", "cordon / uncordon / trigger")),
			},
		},
		{
			Title: "Overlays",
			Bindings: []key.Binding{
				km.OverlayPayload, km.OverlayHelp, km.CtrlC, km.Quit,
			},
		},
	}
}
