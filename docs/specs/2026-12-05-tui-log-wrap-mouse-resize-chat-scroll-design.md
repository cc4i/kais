---
slug: tui-log-wrap-mouse-resize-chat-scroll
kind: spec
status: approved
parent: docs/intent/2026-12-04-tui-log-wrap-mouse-resize-chat-scroll-intent.md
---

# Spec: TUI Log Line Wrapping, Mouse Divider Resize & Kopilot Transcript Scrolling (Milestone `009`)

**Linked Intent**: [`docs/intent/2026-12-04-tui-log-wrap-mouse-resize-chat-scroll-intent.md`](../intent/2026-12-04-tui-log-wrap-mouse-resize-chat-scroll-intent.md)  
**Author**: @cc4i  
**Date**: 2026-12-05  
**Status**: Approved

---

## 1. Overview & Scope

- **Summary**: Improves interactive readability, pointer ergonomics, and scroll responsiveness in `cmd/kais-tui` across four cohesive upgrades: (1) width-aware indentation-preserving line wrapping by default (with `k9s`-style `w` toggle) for left-pane log views, performance log samples, and `d`/`y` detail/YAML manifests; (2) default-enabled `ui.mouse: true` (`--mouse` default `true`, retaining `--mouse=false`, `ui.mouse: false`, `:mouse off`, and `Option`/`Shift`+drag for native selection), rounded divider drag math without right-edge dead zones, and left/right pane click-to-focus; (3) hovered-region `tea.MouseWheelMsg` scrolling (`3` lines/tick) and boundary-aware `Up`/`Down` arrow transcript scrolling inside `FocusChat`; and (4) strict bounds clamping for `chatScrollBack`, `scrollOffset`, and `overlayScroll`, plus a `↑N` Kopilot scroll indicator and `?` Help documentation.
- **Target Users**: Kubernetes SREs and platform engineers inspecting pod logs, resource YAML/describes, and multi-turn Kopilot responses in `cmd/kais-tui`.
- **In Scope**:
  - `wrapTextPreserveIndent(text string, width int) []string` breaking at whitespace first and cell width second (handling long unspaced JSON/URL/path tokens and wide runes) across `renderLogAnomaly` (metrics header, `ERROR CLUSTERS` inside `renderBoxCard`, `Scrubbed Log Tail:`), `renderPerformanceCanvas` (`Summary:` and `Log Samples:`), and `renderDetailYAML` (`Summary:` and `Projected Manifest:`).
  - `CanvasState.NoWrap bool` (`false` = wrap ON default), `Model.wrapLines bool` (`true` default), `w` (`ActionToggleWrap`) in `FocusCanvas`, and inline `[nowrap]` badge indicator when toggled off.
  - Config/CLI default update: `ui.mouse` defaults to `true` across `kaiscore/pkg/config/schema/kais.v1alpha1.json`, `kaiscore/pkg/config/loader.go`, and `cmd/kais-tui/root.go`; explicit `--mouse=false`, `ui.mouse: false`, or `:mouse off` sets `MouseModeNone`.
  - Rounded divider drag formula `(msg.X*100 + avail/2) / avail` in `handleMouseMotion` plus left/right workspace body click-to-focus in `handleMouseClick`.
  - `tea.MouseWheelMsg` dispatch by hovered region (active overlay, Kopilot drawer without stealing focus, or left canvas cursor/scroll) using `mouseWheelStep = 3`.
  - Boundary-aware `Up`/`Down` transcript scrolling (`ActionChatArrowUp` / `ActionChatArrowDown`) in `FocusChat` using `chatInput.Value() == ""` or `chatInput.Line()` + `chatInput.LineInfo()`.
  - Tight clamping of `chatScrollBack`, `scrollOffset`, and `overlayScroll` inside `Model.Update` / helper methods via pure layout/metric functions matching `View()`, plus `Session: <id> · ↑N` indicator and `?` Help entries.
- **Out of Scope**:
  - Horizontal log panning or horizontal scrollbars.
  - Persisting `wrapLines`, `splitPct`, or `:mouse` toggles back to `kais.yaml` on disk.
  - Backend log streaming / live tailing (`tail -f`) changes in `kaiscore/pkg/k8s` or `kaiscore/pkg/orchestrator`.
  - Adding third-party dependencies to `go.mod` or `kaiscore/go.mod`, or touching `reference/k9s/`.

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: Width-Aware Left-Pane Wrapping & `w` Toggle

**As an** SRE reading container stack traces, JSON logs, or projected manifests in a split terminal pane  
**I want** long lines and unspaced tokens to wrap cleanly to the active pane width by default, with a `w` key to toggle unwrap  
**So that** zero log or manifest bytes are lost off the right border while preserving `k9s` toggle workflows.

#### Scenario 1.1: Wrapping long log lines, unspaced tokens, and metrics cards by default
```gherkin
Given a ViewLogAnomaly ViewSpec whose Target metrics header, ERROR CLUSTERS sample, and Scrubbed Log Tail exceed the left canvas inner width W (for example 120-char JSON log lines, 90-char URLs with 4-space indentation, or CJK double-width runes)
And Model.wrapLines is true (CanvasState.NoWrap is false)
When RenderCanvas renders the ViewLogAnomaly inside a pane of inner width W >= 24
Then every rendered line fits strictly within W display columns without horizontal truncation of trailing log bytes
And indented continuation lines preserve the source line's leading whitespace up to floor(W/3)
And long unspaced tokens (URLs, JSON objects, stack paths) split cleanly across multiple lines without overflowing the left pane frame or ERROR CLUSTERS box inner width (W - 4)
And renderPerformanceCanvas wraps Summary and Log Samples lines identically
```

#### Scenario 1.2: Wrapping d/y detail manifests and toggling with `w`
```gherkin
Given the user is on FocusCanvas viewing a log view (ViewLogAnomaly), performance view (ViewPerformanceCanvas), or describe/YAML view (TableSubModeDetailYAML from `d` or `y`)
When the user presses "w"
Then Model.wrapLines toggles to false, statusMsg displays "Line wrap: off", CanvasState.NoWrap becomes true on subsequent renders, and formatLeftPaneBadge includes "nowrap"
And long manifest/log lines clip at W via clipToWidth instead of wrapping across multiple rows
And m.scrollOffset is clamped to the new unwrapped maxOffset so no viewport gap occurs
When the user presses "w" inside FocusChat, FocusCommand, or FocusFilter
Then literal "w" is delegated to the active text input without toggling wrapLines
```

#### Scenario 1.3: Boundary and ANSI/OSC safety on zero, narrow, or hostile inputs
```gherkin
Given raw container logs or manifest strings contain CSI cursor jumps, OSC 8 hyperlinks, OSC 52 clipboard sequences, or C1 controls
And viewport width W is narrow (W = 8) or degenerate (W <= 0)
When renderLogAnomaly or renderDetailYAML sanitizes and wraps the text
Then SanitizeMultiline / SanitizeInline runs strictly before wrapTextPreserveIndent and Lip Gloss styling runs strictly after wrapping per output line
And zero non-SGR control or escape bytes appear in the rendered frame
And W <= 0 returns zero lines cleanly without panicking or looping infinitely on wide runes where W < rune display width
```

---

### Story 2: Default Mouse Mode, Rounded Divider Drag & Pane Click-to-Focus

**As an** SRE opening `kais` in a terminal emulator  
**I want** mouse divider drag, pane click-to-focus, and scroll wheel to work out of the box, with crisp Opt/Shift native selection and `--mouse=false` / `:mouse off` escape hatches  
**So that** pointer resizing works on first launch without discovery friction.

#### Scenario 2.1: Default `ui.mouse = true` with explicit opt-out precedence
```gherkin
Given kais.yaml omits the ui block or omits ui.mouse, and --mouse is not passed on the CLI
When config.Load decodes kais.yaml and cmd/kais-tui builds Model
Then cfg.UI.Mouse is true, Model.mouseEnabled is true, and Model.View() sets View.MouseMode = tea.MouseModeCellMotion and View.ReportFocus = true
When kais.yaml sets "ui: { mouse: false }" and "--mouse" is omitted
Then cfg.UI.Mouse is false and Model.View() sets View.MouseMode = tea.MouseModeNone
When kais.yaml sets "ui: { mouse: true }" and "--mouse=false" is passed on the CLI
Then cmd.Flags().Changed("mouse") overrides config so Model.mouseEnabled is false
When ":mouse off" or ":mouse" is run at runtime
Then mouseEnabled toggles to false, View.MouseMode becomes tea.MouseModeNone, draggingDivider resets to false, and kais.yaml on disk remains untouched
```

#### Scenario 2.2: Rounded divider drag math and left/right pane click-to-focus
```gherkin
Given mouseEnabled is true, OverlayNone is active, drawerOpen is true, and width >= 60
When the user left-clicks (tea.MouseLeft) in the workspace body at x within divX +/- 1 and drags via MouseMotionMsg
Then splitPct updates using rounded integer math (msg.X*100 + avail/2) / avail clamped to splitPctBounds() so rightward dragging moves immediately at every step without a truncation dead zone
When the user left-clicks inside the left pane body (x < divX - 1, y in [bodyStart..bodyEnd)) while FocusChat is active
Then m.setFocus(FocusCanvas) switches keyboard focus to the left pane (preserving any unsent chatInput draft and closing active command/filter inputs if open)
When the user left-clicks inside the right pane body (x > divX + 1, y in [bodyStart..bodyEnd)) while FocusCanvas is active
Then m.setFocus(FocusChat) switches keyboard focus to Kopilot
When the user left-clicks on a top-bar hitbox (Context, Policy, Kopilot, Router) or opens an overlay (OverlayHelp or OverlayPayload)
Then top-bar clicks dispatch the corresponding header command (without falling through to pane focus) and overlay clicks ignore workspace divider/pane/wheel hits cleanly
```

---

### Story 3: Universal Mouse Wheel & `FocusChat` Boundary-Aware Arrow Scrolling

**As an** SRE scrolling long logs, overlays, or multi-turn Kopilot diagnoses with trackpad or keyboard  
**I want** wheel gestures in any pane/overlay and `Up`/`Down` keys at Kopilot composer boundaries to scroll immediately  
**So that** both mouse-reporting terminals and macOS AltScreen wheel-to-arrow terminals work seamlessly.

#### Scenario 3.1: Hover-region `tea.MouseWheelMsg` routing
```gherkin
Given mouseEnabled is true and a MouseWheelMsg (Button == tea.MouseWheelUp or tea.MouseWheelDown) arrives
When OverlayPayload or OverlayHelp is open
Then overlayScroll decreases or increases by 3 lines per tick clamped to [0..overlayMaxScrollOffset()]
When OverlayNone is active, the pointer is inside the workspace body [bodyStart..bodyEnd), and (drawerOpen && width >= 60 && x > divX) OR (drawerOpen && width < 60 && focus == FocusChat)
Then chatScrollBack adjusts by +3 (MouseWheelUp) or -3 (MouseWheelDown) clamped to [0..chatMaxScrollBack()] without altering m.focus
When OverlayNone is active and the pointer is inside the left canvas body region
Then scrolling dispatches moveCanvasCursorOrScroll(-3 / +3) for tables, graph node lists, or scrollable detail/log views clamped strictly within valid bounds
When mouseEnabled is false OR a wheel event falls in top chrome / footer outside body bounds
Then MouseWheelMsg is ignored cleanly with zero state mutation
```

#### Scenario 3.2: Boundary-aware `Up`/`Down` arrow scrolling in `FocusChat`
```gherkin
Given FocusChat is active with OverlayNone and a multi-line Kopilot transcript (maxBack > 0)
When the composer is completely empty (chatInput.Value() == "") and the user presses Up or Down
Then bare Up increments chatScrollBack by 1 (clamped <= maxBack) and bare Down decrements chatScrollBack by 1 (clamped >= 0) without moving into an empty textarea
When the composer contains a multi-line or soft-wrapped draft and the cursor is in an interior visual row (neither the first visual row of line 0 nor the last visual row of line N-1)
Then Up and Down delegate directly to m.chatInput.Update(msg) to move the cursor between composer lines
When the composer contains a multi-line draft and the cursor is on the top visual row (Line() == 0 && LineInfo().RowOffset == 0) and the user presses Up
Then the Kopilot transcript scrolls up 1 line
When the composer cursor is on the bottom visual row (Line() == LineCount()-1 && LineInfo().RowOffset >= max(LineInfo().Height-1, 0)) and the user presses Down
Then the Kopilot transcript scrolls down 1 line
When the user presses "j" or "k" in FocusChat
Then literal "j" and "k" are always typed into chatInput cleanly
```

---

### Story 4: Tight Bounds Clamping, Scroll Position Indicator & `?` Help Visibility

**As an** SRE paging to the top or bottom of long outputs  
**I want** scroll offsets to stop at the exact content boundary and show my scroll position in Kopilot  
**So that** reversing scroll direction responds on the very first keypress with zero dead-key overshoot.

#### Scenario 4.1: Zero overshoot accumulation on `chatScrollBack`, `scrollOffset`, and `overlayScroll`
```gherkin
Given a ViewLogAnomaly or OverlayPayload with total body height > viewport body height so maxOffset = 40
When the user presses G (ScrollBottom) followed immediately by a single k / Up (ScrollUp)
Then G clamps scrollOffset/overlayScroll to 40 (never 1 << 20), and the single Up press immediately moves offset to 39
When FocusChat is active with maxBack = 25 and the user presses PgUp 20 times in a row
Then chatScrollBack stops at 25, and the very first subsequent PgDn press moves chatScrollBack to 20 (immediate viewport movement)
When terminal resize (tea.WindowSizeMsg) or drawer toggle changes viewport geometry so a previous scroll offset exceeds the new maximum
Then Model.Update clamps scrollOffset, chatScrollBack, and overlayScroll to their new bounds
```

#### Scenario 4.2: Concise Kopilot scroll indicator and `?` Help documentation
```gherkin
Given FocusChat or split view is open with Kopilot transcript scrolled above the bottom (back > 0)
When renderKopilotInner renders the session status row
Then the session row displays "Session: <id> · ↑<back>" (returning to "Session: <id>" once back == 0)
And HelpSections in internal/tui/keymap.go documents "pgup/ctrl+u,↑" / "pgdown/ctrl+d,↓" (scroll chat) under Kopilot and "w" (toggle line wrap) under Inspection while keeping total Help lines compatible with compact 96x12 viewports
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram (Mermaid)

```mermaid
flowchart LR
  Schema["kais.v1alpha1.json<br/>ui.mouse default: true"] --> Loader["kaiscore/pkg/config/loader.go<br/>defaultConfig()"]
  Loader --> CLI["cmd/kais-tui/root.go<br/>--mouse (default true / explicit override)"]
  CLI -->|tui.Options.MouseEnabled| Model["internal/tui/model.go<br/>Update / Mouse / Clamp / Wrap State"]

  Keymap["internal/tui/keymap.go<br/>w: ActionToggleWrap<br/>↑/↓: ActionChatArrowUp/Down"] --> Model
  Model -->|CanScrollArrow check| Textarea["bubbles/v2 textarea<br/>Line(), LineInfo(), LineCount()"]
  Model -->|CanvasState{NoWrap, ScrollOffset}| Views["internal/tui/views.go<br/>wrapTextPreserveIndent()"]
  Model -->|ScrollOffset clamped| Overlay["internal/tui/overlay.go<br/>OverlayPayload & OverlayHelp"]

  subgraph Boundary["Depguard Isolation Firewalls Preserved"]
    direction TB
    FW1["kaiscore/ zero TUI imports"]
    FW2["internal/tui/ zero k8s/adk/genai imports"]
  end
```

### 3.2 Sequence Diagrams (Complex Flows)

#### A. Mouse Event Routing (`MouseClick`, `MouseMotion`, `MouseWheel`)
```mermaid
sequenceDiagram
  autonumber
  actor User
  participant Term as Bubble Tea v2 Screen
  participant Model as internal/tui/model.go
  participant Layout as Shared Layout Helpers
  participant Target as Active Pane / Overlay

  User->>Term: Mouse event (Click / Motion / Wheel)
  Term->>Model: tea.MouseMsg
  alt !m.mouseEnabled
    Model-->>Term: No-op (m, nil)
  else tea.MouseWheelMsg
    Model->>Layout: bodyRowBounds + computeSplitWidths
    alt m.overlay != OverlayNone
      Model->>Target: m.scrollOverlayDelta(+3/-3) + clamp overlayMaxScrollOffset()
    else Hover in Kopilot pane
      Model->>Target: adjustChatScrollBack(+3/-3) + clamp kopilotViewportMetrics()
    else Hover in Left Canvas pane
      Model->>Target: moveCanvasCursorOrScroll(-3/+3) + clamp canvasMaxScrollOffset()
    else Outside body bounds
      Model-->>Term: Ignore cleanly
    end
  else tea.MouseClickMsg (Left Button, OverlayNone)
    Model->>Layout: check divider [divX-1..divX+1] then buildHeaderSpec hitboxes
    alt Divider hit
      Model->>Model: draggingDivider = true
    else Top-bar hitbox hit
      Model->>Target: dispatchTier0(:ctx / :policy / :models)
    else Workspace body Left/Right pane hit
      Model->>Model: setFocus(FocusCanvas | FocusChat)
    end
  else tea.MouseMotionMsg (draggingDivider == true)
    Model->>Model: pct = (msg.X*100 + avail/2) / avail; clamp splitPctBounds()
  end
```

#### B. Boundary-Aware `Up`/`Down` & Clamped Kopilot Scroll
```mermaid
sequenceDiagram
  autonumber
  actor User
  participant Keymap as resolveChatKey()
  participant Model as handleChatKey()
  participant Input as chatInput (textarea)
  participant Metrics as kopilotViewportMetrics()

  User->>Keymap: Press Up or Down in FocusChat
  Keymap-->>Model: ActionChatArrowUp / ActionChatArrowDown
  Model->>Input: Value(), Line(), LineInfo(), LineCount()
  alt At top/bottom visual row OR empty composer
    Model->>Metrics: compute (transH, maxBack) matching View()
    alt ActionChatArrowUp
      Model->>Model: chatScrollBack = min(chatScrollBack + 1, maxBack)
    else ActionChatArrowDown
      Model->>Model: chatScrollBack = max(chatScrollBack - 1, 0)
    end
  else Interior draft line
    Model->>Input: chatInput.Update(msg)
  end
```

### 3.3 Data Models & Schemas

#### JSON Schema & Go Config (`kaiscore/pkg/config`)
- `kaiscore/pkg/config/schema/kais.v1alpha1.json`:
```json
"ui": {
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "mouse": { "type": "boolean", "default": true }
  }
}
```
- `kaiscore/pkg/config/loader.go`: `defaultConfig()` sets `UI: UIConfig{Mouse: true}`. `parseAndValidateYAML` continues overriding only when `raw.UI.Mouse != nil`.
- `cmd/kais-tui/root.go`: `--mouse` CLI flag registers `BoolVar(&flags.mouse, "mouse", true, ...)` and preserves `if cmd.Flags().Changed("mouse") { mouseEnabled = flags.mouse }`.

#### TUI Contracts (`internal/tui`)
- `internal/tui/views.go`:
```go
type CanvasState struct {
	Cursor       int
	ScrollOffset int
	Filter       string
	PolicyMode   engine.PolicyMode
	Framed       bool
	NoWrap       bool
}
```
- `internal/tui/keymap.go`:
```go
// New KeyActions:
ActionToggleWrap    // "w" in FocusCanvas
ActionChatArrowUp   // bare "up" in FocusChat
ActionChatArrowDown // bare "down" in FocusChat

// KeyMap additions:
ToggleWrap     key.Binding // key.WithKeys("w"), key.WithHelp("w", "toggle line wrap")
ChatScrollUp   key.Binding // key.WithKeys("up")
ChatScrollDown key.Binding // key.WithKeys("down")
```
- `internal/tui/model.go`: adds `wrapLines bool` initialized to `true` in `NewModel` and `const mouseWheelStep = 3`.

### 3.4 Internal Go Interface & Helper Contracts

- `wrapTextPreserveIndent(text string, width int) []string` (`internal/tui/views.go`):
  - Precondition: input `text` has already passed `SanitizeMultiline` or `SanitizeInline` (zero non-SGR escape sequences).
  - Returns `nil` when `width <= 0`.
  - Splits on `\n`; preserves empty lines (`""`).
  - Extracts leading spaces/tabs (`leadingIndent` normalized tabs -> 2 spaces or existing spaces) capped to `max(width/3, 0)` display columns so narrow panes still leave >= 2/3 width for content.
  - Wraps at whitespace boundaries where words fit; splits single unspaced tokens strictly by cumulative display cell width (`lipgloss.Width` per rune, guaranteeing termination even on wide CJK runes when `width < 2`).
- `renderDetailYAML`, `renderPerformanceCanvas`, `renderLogAnomaly` (`internal/tui/views.go`):
  - Wrap plain text BEFORE applying `lipgloss.Style.Render`, and pass `max(width-4, 8)` to `wrapTextPreserveIndent` for `ERROR CLUSTERS` lines wrapped inside `renderBoxCard` when `width >= 24`.
- Scroll Bounds Helpers (`internal/tui/model.go`):
  - `(m *Model) canvasViewportDims() (innerW, innerH int)` & `(m *Model) canvasMaxScrollOffset() int`
  - `(m *Model) kopilotViewportMetrics() (transH, maxBack int)` (shared between `renderKopilotInner` and `adjustChatScrollBack`)
  - `(m *Model) overlayMaxScrollOffset() int` (matching `renderOverlayBox` body height computation across `OverlayPayload` and `OverlayHelp`)
  - `(m *Model) clampAllScrollOffsets()` called after `tea.WindowSizeMsg`, drawer toggles, `w` wrap toggles, view transitions, and chat entry updates.

### 3.5 Alternatives Considered

| Choice | Chosen Approach | Alternative Rejected | Rationale |
| :--- | :--- | :--- | :--- |
| Line-wrap helper | New `wrapTextPreserveIndent(text, width)` preserving indent and breaking long tokens by rune display width | Reuse `wrapPlainLines` | `wrapPlainLines` calls `strings.Fields` (destroying log indentation) and `clipToWidth` on single tokens (losing JSON/URL tails). |
| Default wrap signal | `CanvasState.NoWrap bool` (`false` default = wrapped ON) | `CanvasState.Wrap bool` (`false` default = unwrapped) | Go zero-value `CanvasState{}` in existing direct `RenderCanvas` callers and tests immediately gets wrapped log rendering without changing struct literal call sites. |
| `tui.Options` mouse API | Keep `Options.MouseEnabled bool`; default `ui.mouse = true` in config & `--mouse` flag | Change `Options.MouseEnabled` to `*bool` | Changing `Options.MouseEnabled` breaks struct compatibility and conflicts with `eval-phase4b-cmd-tui-wiring` + `AsyncEnrichment bool` convention. Explicit `bool` keeps `model_test.go` isolated and deterministic. |
| `FocusChat` `Up`/`Down` behavior | Scroll transcript when `Value() == ""` OR cursor sits on first/last visual row | Scroll only when composer is completely empty | Users editing a multi-line prompt still need one-key access to scroll upward to inspect Kopilot output and return back down into the composer. |
| Initial `ui.mouse` state | Default `true` (opt out via `--mouse=false`, `ui.mouse: false`, `:mouse off`, or `Option`/`Shift`+drag) | Keep opt-in `false` | Out-of-the-box divider drag, click-to-focus, and wheel scroll match modern split-pane TUI expectations while preserving terminal modifier selection and explicit opt-out. |

---

## 4. Policy, Security & Quality Constraints

- **Terminal Escape Sequence & Redaction Integrity**: `SanitizeMultiline`, `SanitizeInline`, and `StripNonSGR` MUST execute on all logs, cluster signatures, and projected YAML BEFORE `wrapTextPreserveIndent` and Lip Gloss styling so multi-byte escapes cannot split across wrap boundaries or inject raw ANSI/OSC queries. `SafeProjection` allowlist redaction and `observe` read-only policy defaults remain unchanged.
- **Depguard Architectural Firewalls**: Zero TUI imports inside `kaiscore/**`; zero `k8s.io/*`, `adk`, `genai`, `kaiscore/pkg/k8s`, or `kaiscore/pkg/agent` imports inside `internal/tui/**`.
- **Zero Disk Persistence**: Session-scoped toggles (`w` wrapLines, `:mouse`, `:split`, scroll positions) remain strictly in memory on `Model`.
- **Intentional Test Expectation Updates**: Flipping `ui.mouse` and `--mouse` defaults to `true` updates existing Milestone `005b` default assertions in `kaiscore/pkg/config/loader_test.go` (`TestLoadUIConfigMouseMode`), `cmd/kais-tui/root_test.go` (`TestRootMouseFlagAndConfigPrecedence`), and `internal/tui/model_test.go` (default-off mouse test + explicit `MouseWheelMsg` assertions). `ui.mouse: false` and `--mouse=false` test coverage remains explicit.
- **Performance Budget**: Line wrapping and scroll clamping run strictly on demand within `< 1ms` per render/event cycle at `240x80` terminal dimensions.

---

## 5. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] Approved (`status: approved`)
- **Sign-off**: [x] Product Owner / Tech Lead approval from @cc4i on 2026-12-05
- **Ready for Stage 3 (Plan)**: [`docs/plans/2026-12-05-tui-log-wrap-mouse-resize-chat-scroll-plan.md`](../plans/2026-12-05-tui-log-wrap-mouse-resize-chat-scroll-plan.md)
