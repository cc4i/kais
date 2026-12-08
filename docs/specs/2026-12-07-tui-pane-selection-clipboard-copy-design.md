---
slug: tui-pane-selection-clipboard-copy
kind: spec
status: approved
---

# Spec: TUI Pane-Scoped Text Selection & Dual-Transport Clipboard Copy (Milestone 015)

**Linked Intent**: [`docs/intent/2026-12-07-tui-pane-selection-clipboard-copy-intent.md`](../intent/2026-12-07-tui-pane-selection-clipboard-copy-intent.md)  
**Author**: @architect  
**Date**: 2026-12-07  
**Status**: Approved by @cc4i (2026-12-07)  

---

## 1. Overview & Scope

- **Summary**: Deliver pane-scoped text selection and dual-transport clipboard copy inside `internal/tui/` using a two-layer hybrid architecture:
  - **Layer 1 (Pane-Locked Mouse Selection & Multi-Click)**: Left-drag selection strictly bounded to either the left workspace canvas inner viewport or the right Kopilot transcript viewport (excluding frame borders, top header chrome, the `│` split divider, the `Session:` header row, the `Ask Kopilot` composer card, and the `Dispatch` action bar); copy-on-mouse-release with ANSI SGR stripping, trailing cell-padding trimming, soft-wrap continuation rejoining, and footer confirmation (`Copied N chars`); double-click contiguous K8s/SRE token copy; triple-click full logical line copy; preserved single-click focus switching, header hitboxes, divider dragging, and wheel scrolling; and visual stability across background Kopilot streaming deltas and live `:dash` refresh ticks.
  - **Layer 2 (Source-Aware Semantic Keyboard Copy)**: Collision-free `Ctrl+Y` (`ActionCopy`) across `FocusCanvas` and `FocusChat` (preserving `y` YAML, `c` column picker, `w` line wrap, `W` wide mode, `s` sort, and `Ctrl+C` cancel/quit), plus `:copy [code|last|all|view]` command registration with Stage-1/Stage-2 palette completion and Help overlay discoverability preserving the exact `40/40` `HelpSections` ceiling (`internal/tui/views_test.go:1691-1713`) and `<= 34` `RenderHelpCommands` budget (`internal/tui/commands_test.go:482-485`).
  - **Dual-Transport Clipboard Delivery**: Bubble Tea v2 `tea.SetClipboard` (OSC 52, capped at `72 KiB` / `98,304` base64 bytes `< 100,000` byte terminal limit) paired with a pure-Go `os/exec` local OS clipboard writer (`pbcopy`, `wl-copy`, `xclip`, `xsel`, `clip.exe`, capped at `256 KiB`) when `SSH_TTY` and `SSH_CONNECTION` are both unset, exposed behind an injectable `ClipboardWriter` interface (`Options.Clipboard`) so tests never mutate host clipboards.
- **Target Users**: Kubernetes SREs, platform engineers, and cluster operators running `cmd/kais-tui` locally (including macOS Terminal.app, iTerm2, Ghostty, WezTerm, Kitty, Alacritty, Wayland/X11 Linux terminals) and remotely over SSH or tmux.
- **In Scope**:
  1. `internal/tui/clipboard.go` (new): `ClipboardWriter` interface, `SystemClipboard` dual-transport implementation (`tea.SetClipboard` + pure-Go OS clipboard helpers with fixed literal binary dispatch, `Stdout = nil`/`Stderr = nil` pipe-hang immunity, `2s` bounded timeout, SSH detection, `SanitizeMultiline`, `256 KiB` local / `72 KiB` OSC 52 UTF-8-safe caps).
  2. `internal/tui/selection.go` (new): pane-locked coordinate geometry (`PaneRect`), selection state machine (anchor/head/clamping, multi-click streak detector with injectable clock), `SelectableLine` / `WrapJoinKind` soft-wrap continuation rejoining, K8s/SRE double-click token boundaries, triple-click logical line expansion, ANSI-safe cell range highlighting (`HighlightStyledLine`), and CommonMark fenced code block extraction (`ExtractLastFencedCodeBlock`).
  3. `internal/tui/views.go`: soft-wrap continuation tracking from `wrapTextPreserveIndent` (`internal/tui/views.go:2445-2556`) and unwrapped semantic view-text extraction helpers for `:copy` / `:copy view` across all five `engine.ViewKind` types (`ViewDynamicTable`, `ViewPerformanceCanvas`, `ViewTopologyGraph`, `ViewLogAnomaly`, `ViewDiffConfirmation`).
  4. `internal/tui/markdown.go`: cache Glamour-rendered paragraph soft-wrap metadata alongside cached SGR output inside `MarkdownCache` (`internal/tui/markdown.go:26-91`) without adding per-frame re-rendering overhead.
  5. `internal/tui/keymap.go`: `ActionCopy`, `KeyMap.Copy` (`ctrl+y`), collision-free `ResolveKey` routing in `FocusCanvas` and `FocusChat`, and `HelpSections` compaction retaining exact `40/40` lines (`internal/tui/keymap.go:419-455`).
  6. `internal/tui/commands.go`: `:copy` `CommandSpec` in `CategoryWorkspace` (`ArgStatic`: `code`, `last`, `all`, `view`) with Stage-1/Stage-2 completion and `RenderHelpCommands` (`31/34` lines).
  7. `internal/tui/model.go` & `internal/tui/stream.go`: `Options.Clipboard` and `Options.Now` (optional clock injection), mouse press/motion/release selection lifecycle, composer/border/divider exclusion, Kopilot scrollback pinning and `:dash` tick deferral during active selection, `ActionCopy` & `:copy` local command dispatch, async `clipboardDoneMsg` handling, `Esc` selection-clear precedence, and `cancelCopy()` teardown.
  8. `internal/tui/*_test.go` and `docs/FEATURE-MAP.md`.
- **Out of Scope**:
  - Text editing or cutting inside read-only canvas or transcript viewports.
  - Full-width pane zoom mode (`:zoom`).
  - Cross-pane simultaneous selection spanning left canvas and Kopilot drawer.
  - Vim visual-mode keyboard cursor selection inside read-only viewports.
  - Persisting clipboard history to disk or modifying `kais.yaml` / kubeconfig.
  - Any changes inside `kaiscore/` or `cmd/kais-tui/` (`NewModel` defaults `Options.Clipboard == nil` to `NewSystemClipboard()`).

### Resolved Open Questions

Every open question from [`docs/intent/2026-12-07-tui-pane-selection-clipboard-copy-intent.md`](../intent/2026-12-07-tui-pane-selection-clipboard-copy-intent.md) is settled below:

| # | Question | Decision | Rationale |
| :--- | :--- | :--- | :--- |
| **OQ1** | Highlight lifetime after copy-on-release | **Persist highlight until cleared by next user interaction** (next click, non-copy keypress including `Esc`, wheel scroll on selected pane, resize, overlay open, drawer toggle, `:mouse off`, or view change); preserve across passive streaming / live ticks. | Gives clear visual confirmation of copied bounds without flickering wall-clock timers and keeps unit tests 100% deterministic. `Esc` clears highlight before rejecting pending confirmations, clearing filters, popping view history, or blurring chat. |
| **OQ2** | Drag past viewport edge | **Clamp strictly to active pane's inner viewport bounds** (no drag-edge auto-scroll in Phase 1). | Prevents runaway scroll acceleration over SSH latency; full unwrapped views and transcripts are one keystroke away via `Ctrl+Y` and `:copy [view\|last\|code\|all]`. |
| **OQ3** | Kopilot composer exclusion | **Exclude `Session:` header row, `Ask Kopilot` composer card (`chatInput`), and `Dispatch` action bar** from right-pane drag selection; allow clicks there to focus `FocusChat` and clear any prior selection. | Preserves `chatInput` typing and `TestModelRoundedDividerDragAndPaneClickFocus` (`internal/tui/model_test.go:2911-2961`) while locking drags solely to transcript lines. |
| **OQ4** | Local clipboard transport under `CGO_ENABLED=0` | **Pure-Go `os/exec` helper inside `internal/tui/clipboard.go`** using fixed literal binaries per OS (`pbcopy`, `wl-copy`, `xclip`, `xsel`, `clip.exe`), zero `go.mod` changes. | Preserves `CGO_ENABLED=0` and zero new direct dependencies, satisfies `gosec G204` without `#nosec`, supports Wayland `wl-copy`, enforces `2s` context timeouts, and sets `Stdout = nil, Stderr = nil` to prevent `xclip`/`wl-copy` child pipe hangs. |
| **OQ5** | Soft-wrap continuation tracking scope | **Track soft-wrap continuations across BOTH left-pane wrapped views (`wrapTextPreserveIndent`) AND Kopilot transcript lines** (`wrapPlainLines` exact tracking + source-anchored Glamour paragraph wrap metadata cached in `MarkdownCache`). | Ensures mouse drags and triple-clicks rejoin wrapped logs, YAML lines, and wrapped Kopilot prose cleanly while preserving explicit newlines in fenced code blocks, list items, and table rows. |

### Alternatives Considered

| Alternative | Decision | Rationale |
| :--- | :--- | :--- |
| **Pure-Go `os/exec` local clipboard with fixed literal commands + Bubble Tea v2 `tea.SetClipboard`** | **Chosen** | Zero `go.mod` changes, full Wayland (`wl-copy`) + X11 (`xclip`/`xsel`) + macOS (`pbcopy`) + Windows (`clip.exe`) + SSH/tmux (`OSC 52`) coverage, `Stdout/Stderr = nil` avoids `xclip` daemon pipe-hangs, and `ClipboardWriter` gives deterministic test isolation. |
| **Promote indirect `github.com/atotto/clipboard` to direct dependency** | **Rejected** | Lacks native Wayland `wl-copy` support, offers no `context.Context` timeout cancellation, and uses `cmd.Output()`/pipes that can hang on forked X11 helpers. |
| **Emit OSC 52 and local OS clipboard unconditionally for all sizes** | **Rejected** | On local terminals supporting OSC 52 (iTerm2, Ghostty, WezTerm, Kitty), emitting a `72 KiB`-truncated OSC 52 concurrently with a `200 KiB` `pbcopy` races and overwrites the full local clipboard with truncated bytes. Local payloads `> 72 KiB` run local OS copy first and emit `72 KiB` OSC 52 only on local failure. |
| **400–600 ms timer flash to auto-clear selection highlight** | **Rejected** | Introduces wall-clock `tea.Tick` flake risk in tests and hides exact selection boundaries before operators verify what was copied. |
| **Add `Ctrl+Y` as a 41st line in `HelpSections`** | **Rejected** | Breaks `TestRenderHelpOverlayExact40LineCeiling` (`internal/tui/views_test.go:1691-1713`, asserting `TotalLines == 40` and `MaxScroll == 0` at `96x46`). Combining duplicate `km.Enter` + `km.InsertNewline` in the `Kopilot` section keeps exact `40/40` lines. |

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1 (Layer 1): Pane-Locked Mouse Selection, Multi-Click & Live-Update Stability

**As a** Kubernetes SRE triaging pods and reading Kopilot analysis side-by-side  
**I want** to drag-select, double-click tokens, and triple-click logical lines inside either pane without crossing the split divider or capturing borders  
**So that** copying from one pane never pulls adjacent pane characters, ANSI escapes, padding spaces, or broken soft-wrap newlines.

#### Scenario 1.1: Pane-locked left-drag copy-on-release excludes divider, borders, and trailing cell padding
```gherkin
Given the TUI is rendered at 120x30 with MouseEnabled=true, drawer open (split 62%/38%), and an injected fake ClipboardWriter
And the left canvas shows a Pods table containing "payments-api-7d9f8b6c4-x2k9p" and the right Kopilot pane shows assistant text
When the operator sends MouseClickMsg(Button=MouseLeft) inside the left canvas inner viewport on row 5 col 4
And sends MouseMotionMsg(Button=MouseLeft) past the split divider into the right pane at X=110 row 6
And sends MouseReleaseMsg(Button=MouseLeft) at X=110 row 6
Then the selection coordinates clamp strictly to the left canvas inner right boundary (X <= leftInnerMaxX)
And the highlighted cells rendered by View() appear solely inside the left canvas inner area with zero border glyphs ("╭", "│", "╰", "╯") or right-pane cells highlighted
And the clipboard receives the selected left-pane plain text with all ANSI SGR codes stripped, trailing cell-padding spaces trimmed, and zero text from the Kopilot pane
And the footer status displays "Copied <N> chars"
And the highlighted cells remain visible until cleared by the next user interaction
```

#### Scenario 1.2: Soft-wrap continuation rejoining across left-pane logs/YAML and Kopilot prose
```gherkin
Given the left canvas renders ViewLogAnomaly or TableSubModeDetailYAML with wrapLines=true so a 140-character log line wraps across 3 visual rows (with synthetic continuation indent)
And the Kopilot transcript displays an assistant reply containing a wrapped multi-line prose paragraph AND a two-line fenced bash code block
When the operator drags across all 3 wrapped visual rows in the left canvas and releases the mouse
Then the copied text rejoins the 3 rows into the single unwrapped 140-character log line without synthetic continuation indent or stray newlines
When the operator drags across the wrapped Kopilot prose lines and releases the mouse
Then the copied text rejoins the wrapped prose with single spaces and strips Glamour left-margin continuation indent
When the operator drags across the two separate lines inside the Kopilot fenced code block and releases the mouse
Then the explicit newline between the two code lines is preserved in the copied text
```

#### Scenario 1.3: Double-click K8s/SRE token copy and triple-click logical line copy
```gherkin
Given a pane displays "Inspect pod payments/payments-api-7d9f8b6c4-x2k9p using gcr.io/org/app:v1.4.2."
When the operator clicks twice within 400 ms on any cell inside "payments/payments-api-7d9f8b6c4-x2k9p"
Then the selection highlights and immediately copies "payments/payments-api-7d9f8b6c4-x2k9p" (preserving "-", ".", "/", "_", ":")
When the operator double-clicks on "gcr.io/org/app:v1.4.2."
Then the trailing sentence period "." is trimmed and the clipboard receives "gcr.io/org/app:v1.4.2"
When the operator double-clicks on whitespace or empty padding past the end of a line
Then no selection is created and the clipboard is not written
When the operator triple-clicks within 400 ms on the second wrapped visual row of a 2-row logical line
Then both visual rows of that logical line are highlighted and the full rejoined logical line is copied to the clipboard
When two clicks at the same coordinate occur more than 400 ms apart
Then they are treated as two independent single clicks rather than a double-click
```

#### Scenario 1.4: Preserved pointer ergonomics, composer exclusion, and `:mouse off` escape hatch
```gherkin
Given MouseEnabled=true, drawer open at 120x30, and an active selection highlight in the left canvas
When the operator performs a single zero-drag click inside the Kopilot "Ask Kopilot" composer box or "Session:" header row
Then focus switches to FocusChat, the prior selection highlight clears, no drag selection begins, and the clipboard is untouched
When the operator clicks a header hitbox (Context, Policy, Kopilot/Router), drags the divider at divX ± 1, or scrolls the mouse wheel over either pane
Then header commands dispatch, divider resizing updates splitPct, and hovered-pane wheel scrolling operates identically to Milestone 009
When the operator clicks inside either pane while OverlayHelp, OverlayPayload, or OverlayColumns is open, or after running ":mouse off"
Then no selection begins and View().MouseMode reflects MouseModeNone when mouse is disabled
```

#### Scenario 1.5: Live-update stability during Kopilot streaming and `:dash` ticks, plus `Esc` precedence
```gherkin
Given Kopilot is actively streaming tokens into the right transcript (aiStreaming=true)
When the operator starts dragging across lines 2..4 of the visible Kopilot transcript and new aiDeltaMsg chunks arrive appending 5 new lines before MouseReleaseMsg
Then chatScrollBack is automatically adjusted to pin the visible transcript viewport so the highlighted lines do not shift on screen
And MouseReleaseMsg copies the exact text of lines 2..4 that the operator dragged over, with zero dropped streaming tokens
Given the left canvas is displaying a live :dash sre cockpit with an active left-pane selection highlight
When a liveTickMsg fires while the left-pane selection is active
Then handleLiveTick defers the refresh tick (rescheduling liveTickCmd) so the highlighted cells do not churn under the operator's selection
Given a ViewDiffConfirmation with PendingConfirmation != nil has an active mouse selection highlight on FocusCanvas
When the operator presses Esc
Then the selection highlight clears FIRST without rejecting the pending confirmation, clearing the filter, or popping viewHistory
```

#### Scenario 1.6: Wide Unicode (CJK/emoji) cell boundaries and degenerate viewport clamping
```gherkin
Given a pane line contains double-width CJK or emoji runes (display width 2) alongside ASCII text
When the operator drags starting or ending on either column of a double-width rune
Then the full rune is included without splitting UTF-8 bytes or shifting rendered line width beyond innerW
And HighlightStyledLine preserves exact display width and SGR-only safety (StripNonSGR(line) == line)
Given the terminal viewport is resized to 0x0, 20x6, or 59x20 (narrow single-pane drawer mode)
When mouse click, motion, or release events arrive at arbitrary or out-of-range coordinates (e.g., X=-5, Y=999)
Then the model never panics and safely clamps or ignores out-of-bounds coordinates
```

---

### Story 2 (Layer 2): Source-Aware Semantic Keyboard Copy (`Ctrl+Y` & `:copy`)

**As a** keyboard-centric Kubernetes SRE  
**I want** collision-free `Ctrl+Y` and `:copy [code|last|all|view]` commands with `?` Help discoverability  
**So that** I can copy exact resource IDs, full unwrapped logs/YAML, Kopilot answers, or fenced `kubectl` snippets in one keystroke without touching the mouse.

#### Scenario 2.1: Collision-free `Ctrl+Y` (`ActionCopy`) across modes
```gherkin
Given DefaultKeyMap() is loaded
When ResolveKey evaluates "ctrl+y" under OverlayNone in FocusCanvas or FocusChat
Then it returns ActionCopy
When ResolveKey evaluates "ctrl+y" under FocusCommand, FocusFilter, OverlayHelp, OverlayPayload, or OverlayColumns
Then it returns ActionIgnore
And existing single-key bindings ("y" -> ActionYAML, "c" -> ActionOpenColumns, "w" -> ActionToggleWrap, "W" -> ActionToggleWide, "s" -> ActionCycleSort, "ctrl+c" -> ActionCtrlC) remain unchanged with zero intra-mode collisions
When an active mouse selection highlight exists and the operator presses Ctrl+Y before pressing any other key
Then Model re-copies the active selection text instead of discarding it
```

#### Scenario 2.2: Focus-aware `Ctrl+Y` and `:copy` default targets
```gherkin
Given no active mouse selection range exists
When focus is FocusChat and Kopilot has an assistant reply (including after resuming a persisted session via --session)
And the operator presses Ctrl+Y or submits ":copy" in the composer
Then the clipboard receives the latest Kopilot assistant reply verbatim from underlying chatEntry.content (or active streamingText if non-empty while streaming), scrubbed via SanitizeMultiline with zero Glamour soft-wrap breaks or frame glyphs
When focus is FocusCanvas on a ViewDynamicTable resource list with cursor on pod "checkout-0" in namespace "payments"
And the operator presses Ctrl+Y or executes ":copy"
Then the clipboard receives "payments/checkout-0" (or "<name>" for cluster-scoped resources such as Nodes, or the primary ID/profile/mode/skill/session value on picker tables)
When focus is FocusCanvas on ViewLogAnomaly, ViewPerformanceCanvas, TableSubModeDetailYAML, or ViewDiffConfirmation
And the operator presses Ctrl+Y or executes ":copy"
Then the clipboard receives the full unwrapped scrubbed text of that view (log tail, performance report, summary + projected YAML, or unified diff)
When focus is FocusCanvas on ViewTopologyGraph with a selected graph node
And the operator presses Ctrl+Y or executes ":copy"
Then the clipboard receives the selected node identifier ("namespace/name" or node ID)
```

#### Scenario 2.3: `:copy` subcommands (`code`, `last`, `all`, `view`) & command palette completion
```gherkin
Given the Kopilot transcript contains a user turn and an assistant reply with two fenced code blocks ("yaml" followed by "bash")
When the operator types ":co" in FocusCommand
Then Stage-1 palette lists "cols" and "copy" with prefix-safe ghost text
When the operator types ":copy " in FocusCommand
Then Stage-2 palette suggests ["code", "last", "all", "view"]
When the operator executes ":copy code"
Then the clipboard receives only the body of the latest fenced code block (the "bash" block) without opening/closing fence delimiters ("```" or "~~~"), preserving inner indentation and newlines
When the operator executes ":copy last"
Then the clipboard receives the latest Kopilot assistant reply verbatim from chatEntry.content
When the operator executes ":copy all"
Then the clipboard receives the full scrubbed Kopilot transcript formatted cleanly with role headers and zero border glyphs
When the operator executes ":copy view" on a filtered Pods table (activeFilter="pay")
Then the clipboard receives the header and matching filtered rows of the active left canvas view (respecting activeFilter) with zero frame borders or ANSI codes
```

#### Scenario 2.4: Empty targets, invalid arguments, and exact Help overlay ceilings
```gherkin
Given no assistant replies or fenced code blocks exist in the Kopilot transcript
When the operator executes ":copy last", ":copy code", or ":copy all"
Then the clipboard is NOT written and the footer reports a descriptive status ("No Kopilot reply to copy", "No fenced code block found in Kopilot transcript", or "Kopilot transcript is empty")
When the operator executes ":copy bogus", ":copy --flag", or ":copy code extra"
Then the clipboard is NOT written, zero Tier-0/LLM calls are dispatched, and the footer displays "Usage: :copy [code|last|all|view]"
When RenderHelpOverlay(DefaultKeyMap(), 0, DefaultTheme(), 96, 44) and RenderHelpCommands(DefaultTheme(), 40, 34) are rendered
Then HelpOverlay TotalLines equals exact 40/40 (MaxScroll == 0 at 96x46), includes "ctrl+y" and "shift+enter" and "c/W/s"
And RenderHelpCommands(theme, 40, 34) has <= 34 lines, max width <= 40, and includes "copy" without clipping existing verbs ("new / clear", "skills", "sessions", "refgrant", "sneg")
```

---

### Story 3 (Dual-Transport Clipboard): OSC 52, Local OS Fallback, Security & Failure Degradation

**As a** security-conscious operator running `kais` on macOS Terminal.app, Linux Wayland/X11, or over SSH/tmux  
**I want** clipboard writes to succeed across both local and remote terminals, strip hostile terminal escapes, respect size ceilings, and degrade gracefully without blocking the UI  
**So that** copying never leaks secrets, injects OSC/CSI escapes, hangs on dead X11 daemons, or mutates host clipboards during automated tests.

#### Scenario 3.1: Local session dual-transport sizing and clobber prevention
```gherkin
Given SSH_TTY and SSH_CONNECTION are both unset (IsRemote() == false)
When the operator copies a 4 KiB payload (<= 72 KiB MaxOSC52Bytes)
Then Model emits OSC 52 via ClipboardWriter.EmitOSC52(payload) AND dispatches an async local OS clipboard write via ClipboardWriter.WriteLocal(ctx, payload) with exact identical bytes
When the operator copies a 150 KiB payload (> 72 KiB and <= 256 KiB MaxClipboardBytes)
Then Model dispatches ONLY async ClipboardWriter.WriteLocal(ctx, payload) first (no concurrent 72 KiB OSC 52 that would clobber the full local clipboard)
And when WriteLocal succeeds, the footer shows "Copied <N> chars" and EmitOSC52 is not called
And if WriteLocal returns an error or ErrClipboardUnavailable, Model falls back to EmitOSC52(TruncateUTF8Bytes(payload, 72 KiB, "")) and updates the footer to note OSC 52 truncation
```

#### Scenario 3.2: Remote SSH session (`SSH_TTY` or `SSH_CONNECTION` set) skips local OS helper
```gherkin
Given SSH_TTY="/dev/pts/1" or SSH_CONNECTION="10.0.0.1 54321 10.0.0.2 22" (IsRemote() == true)
When the operator copies a 100 KiB payload
Then ClipboardWriter.WriteLocal is NEVER called (zero local subprocesses spawned on the remote host)
And ClipboardWriter.EmitOSC52 receives the payload truncated UTF-8-safely to <= 72 KiB (MaxOSC52Bytes = 73,728 bytes, base64 <= 98,304 bytes < 100,000 byte OSC 52 limit)
And the footer displays "Copied <N> chars (OSC 52, truncated)"
```

#### Scenario 3.3: Escape-sequence sanitization, `SafeProjection` boundary, and `256 KiB` ceiling
```gherkin
Given a log line contains hostile escape sequences ("\x1b]52;c;cHduZWQ=\x07", "\x1b[2J", "\x1b]8;;https://evil\x1b\\", "\x1bP1$r\x1b\\", C1 controls, and "\r\n")
And a view contains 300 KiB of redacted text (including multi-byte UTF-8 runes at the 256 KiB boundary)
When the operator copies the view via mouse drag, Ctrl+Y, or ":copy view"
Then SanitizeMultiline strips all ANSI/CSI/OSC/DCS/APC/C1/C0 escape sequences before clipboard delivery
And the payload is truncated to <= 256 KiB (MaxClipboardBytes) on a valid UTF-8 rune boundary
And the copied text originates exclusively from already-redacted ViewSpec / chatEntries data (zero Secret data reads or k8s/agent imports)
```

#### Scenario 3.4: Local OS clipboard missing binary, timeout, and pipe-hang safety
```gherkin
Given SSH_TTY and SSH_CONNECTION are unset and ClipboardWriter.WriteLocal returns ErrClipboardUnavailable or exceeds DefaultClipboardTimeout (2s)
When the operator copies a 1 KiB payload
Then the Bubble Tea Update() loop never blocks synchronously on subprocess execution
And because EmitOSC52 was dispatched alongside WriteLocal, the copy degrades cleanly to OSC 52 with a sanitized footer message ("Copied <N> chars (OSC 52)") and zero raw stderr/stack-trace leakage
And stale clipboardDoneMsg completions from superseded copy requests (msg.reqID != m.copyReqID) are ignored
And SystemClipboard sets cmd.Stdout = nil and cmd.Stderr = nil on all OS clipboard subprocesses so forked X11/Wayland helpers (xclip, wl-copy) return immediately on stdin EOF
```

#### Scenario 3.5: Automated test host-clipboard isolation
```gherkin
Given automated unit or integration tests instantiate Model with Options{Clipboard: fakeClipboard}
When tests exercise mouse drags, double-clicks, triple-clicks, Ctrl+Y, and all :copy subcommands
Then zero real OS clipboard binaries (pbcopy, wl-copy, xclip, xsel, clip.exe) are executed and the host clipboard is never mutated
And SystemClipboard unit tests inject command-lookup/runner/getenv seams rather than spawning host clipboard tools
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram (Mermaid)

```mermaid
flowchart TB
  subgraph Firewall["Strict Architectural Firewall"]
    Core["kaiscore/ (Zero Changes, Zero TUI or Clipboard Imports)"]
  end

  subgraph TUI["internal/tui/ (100% Isolated)"]
    Input["Mouse & Key Events (model.go, keymap.go)"]
    Cmds["Command Palette :copy (commands.go)"]
    Sel["Pane Selection Engine (selection.go)"]
    Views["Canvas & Soft-Wrap Meta (views.go)"]
    MD["Glamour & Wrap Cache (markdown.go)"]
    Clip["Dual-Transport Clipboard (clipboard.go)"]
  end

  subgraph Outputs["Host & Terminal Sinks"]
    OSC["Bubble Tea v2 tea.SetClipboard (OSC 52 <= 72 KiB)"]
    OS["Local OS Helper (pbcopy / wl-copy / xclip / xsel / clip.exe <= 256 KiB)"]
    Screen["Highlighted Pane Frame (SGR-Only View)"]
  end

  Core -.->|"Redacted ViewSpec & StreamDelta"| Views
  Core -.->|"Scrubbed chatEntries"| MD
  Input --> Sel
  Input --> Cmds
  Views --> Sel
  MD --> Sel
  Sel --> Screen
  Sel -->|"Drag Release / Multi-Click"| Clip
  Input -->|"Ctrl+Y (ActionCopy)"| Clip
  Cmds -->|":copy code, last, all, view"| Clip
  Clip -->|"SSH or <= 72 KiB or Local Fallback"| OSC
  Clip -->|"Local Only (SSH unset, async 2s timeout)"| OS
```

### 3.2 Sequence Diagrams (Complex Flows)

#### Flow 1: Pane-Locked Mouse Drag, Live-Update Stability & Copy-on-Release

```mermaid
sequenceDiagram
  autonumber
  actor SRE as Operator
  participant Model as TUI Model (model.go)
  participant Sel as Selection Engine (selection.go)
  participant Clip as ClipboardWriter (clipboard.go)

  SRE->>Model: MouseClickMsg (Left) inside pane inner rect
  Model->>Model: Switch focus (FocusCanvas or FocusChat)
  Model->>Sel: Capture pane rect and SelectableLine snapshot
  alt Rapid click streak within 400ms on same cell
    Sel-->>Model: Double-click token or triple-click logical line range
    Model->>Clip: Trigger dual-transport copy (sanitized text)
    Model-->>SRE: Highlight range + footer Copied N chars
  else Single click (start drag)
    par Background streaming or live tick mid-drag
      Model->>Model: aiDeltaMsg adjusts chatScrollBack to pin visible rows
      Model->>Model: liveTickMsg deferred while left selection active
    and Pointer drag motion
      SRE->>Model: MouseMotionMsg (Left) at any X,Y
      Model->>Sel: Clamp (X,Y) strictly to locked pane rect
      Model-->>SRE: Render highlighted cells inside locked pane only
    end
    SRE->>Model: MouseReleaseMsg (Left)
    alt Drag moved (non-empty span)
      Model->>Sel: Extract text from snapshot (strip SGR, trim pad, rejoin soft wraps)
      Model->>Clip: Trigger dual-transport copy (sanitized text)
      Model-->>SRE: Keep highlight visible + footer Copied N chars
    else Zero-drag single click
      Model->>Sel: End drag without copy (focus switch preserved)
    end
  end
```

#### Flow 2: Dual-Transport Clipboard Delivery & Graceful Degradation

```mermaid
sequenceDiagram
  autonumber
  participant Model as TUI Model (model.go)
  participant San as SanitizeMultiline & Cap
  participant Clip as ClipboardWriter (clipboard.go)
  participant OSC as tea.SetClipboard (OSC 52)
  participant OS as Local OS Helper (2s timeout)

  Model->>San: SanitizeMultiline + UTF-8 cap at 256 KiB
  alt Empty sanitized payload
    San-->>Model: Empty string
    Model-->>Model: Footer Nothing to copy (no clipboard write)
  else Remote SSH session (SSH_TTY or SSH_CONNECTION set)
    Model->>Clip: IsRemote() == true
    Model->>OSC: EmitOSC52(UTF-8 cap at 72 KiB)
    Model-->>Model: Footer Copied N chars (OSC 52)
  else Local session and len <= 72 KiB
    Model->>OSC: EmitOSC52(payload)
    Model->>OS: Async WriteLocal(ctx 2s, payload) with Stdout/Stderr nil
    alt Local write succeeds
      OS-->>Model: clipboardDoneMsg (err == nil)
      Model-->>Model: Footer Copied N chars
    else Local helper unavailable or timeout
      OS-->>Model: clipboardDoneMsg (err != nil)
      Model-->>Model: Footer Copied N chars (OSC 52)
    end
  else Local session and 72 KiB < len <= 256 KiB
    Model->>OS: Async WriteLocal(ctx 2s, payload) first (no OSC 52 race)
    alt Local write succeeds
      OS-->>Model: clipboardDoneMsg (err == nil)
      Model-->>Model: Footer Copied N chars (full local payload preserved)
    else Local helper unavailable or timeout
      OS-->>Model: clipboardDoneMsg (err != nil)
      Model->>OSC: Fallback EmitOSC52(UTF-8 cap at 72 KiB)
      Model-->>Model: Footer Copied M chars (OSC 52 fallback, truncated)
    end
  end
```

### 3.3 Data Models & Public Go Contracts

All new types live strictly inside package `tui` (`internal/tui/`). Zero types are added to `kaiscore/`.

#### 1. `internal/tui/clipboard.go` (New File)

```go
package tui

const (
	// MaxClipboardBytes bounds local OS clipboard payloads inclusively (256 KiB).
	MaxClipboardBytes = 256 * 1024
	// MaxOSC52Bytes bounds OSC 52 payloads inclusively (72 KiB raw -> 98,304 base64 bytes < 100,000 byte terminal ceiling).
	MaxOSC52Bytes = 72 * 1024
	// DefaultClipboardTimeout bounds asynchronous local OS clipboard subprocess execution.
	DefaultClipboardTimeout = 2 * time.Second
)

// ErrClipboardUnavailable reports that no supported local OS clipboard helper exists on this host.
var ErrClipboardUnavailable = errors.New("local clipboard helper unavailable")

// ClipboardWriter abstracts dual-transport clipboard delivery (OSC 52 + optional local OS clipboard)
// so automated tests can inject a deterministic recorder without mutating the host clipboard.
type ClipboardWriter interface {
	// WriteLocal writes sanitized text to the local host OS clipboard (pbcopy/wl-copy/xclip/xsel/clip.exe).
	WriteLocal(ctx context.Context, text string) error
	// EmitOSC52 returns a Bubble Tea v2 command that emits an OSC 52 clipboard sequence.
	EmitOSC52(text string) tea.Cmd
	// IsRemote reports whether SSH_TTY or SSH_CONNECTION is set in the environment.
	IsRemote() bool
}

// NewSystemClipboard returns the default dual-transport ClipboardWriter using Bubble Tea v2
// tea.SetClipboard for OSC 52 and pure-Go fixed-binary os/exec helpers for local sessions.
func NewSystemClipboard() ClipboardWriter
```

Local OS clipboard selection order in `SystemClipboard.WriteLocal(ctx, text)` (pure Go, `CGO_ENABLED=0`, `cmd.Stdout = nil`, `cmd.Stderr = nil`, fixed literal binary names for zero `gosec G204` findings):
- `darwin`: `pbcopy`
- `linux` / `*bsd`:
  1. If `WAYLAND_DISPLAY != ""` and `wl-copy` is on `PATH`: `exec.CommandContext(ctx, "wl-copy")`
  2. Else if `DISPLAY != ""` and `xclip` is on `PATH`: `exec.CommandContext(ctx, "xclip", "-selection", "clipboard")`
  3. Else if `DISPLAY != ""` and `xsel` is on `PATH`: `exec.CommandContext(ctx, "xsel", "--clipboard", "--input")`
  4. Else return `ErrClipboardUnavailable`
- `windows`: `exec.CommandContext(ctx, "clip.exe")` (if on `PATH`, else `ErrClipboardUnavailable`)
- Other `GOOS`: `ErrClipboardUnavailable`

#### 2. `internal/tui/selection.go` (New File)

```go
package tui

const (
	// MultiClickThreshold defines the maximum interval between clicks for double- and triple-click detection.
	MultiClickThreshold = 400 * time.Millisecond
)

// SelectionPane identifies which workspace pane owns an active mouse selection.
type SelectionPane int

const (
	SelectionPaneNone SelectionPane = iota
	SelectionPaneCanvas
	SelectionPaneKopilot
)

// WrapJoinKind describes how a visual line joins to its immediately preceding visual line.
type WrapJoinKind uint8

const (
	// WrapJoinNewline indicates an explicit newline boundary (starts a new logical line).
	WrapJoinNewline WrapJoinKind = iota
	// WrapJoinSpace indicates a word-boundary soft wrap (rejoin with " " after stripping ContPrefixCols).
	WrapJoinSpace
	// WrapJoinHard indicates a mid-token forced wrap (rejoin with "" after stripping ContPrefixCols).
	WrapJoinHard
)

// PaneRect represents an inclusive-origin, exclusive-extent zero-based terminal rectangle.
type PaneRect struct {
	X, Y, W, H int
}

// SelectableLine pairs an SGR-styled visual line with soft-wrap continuation metadata.
type SelectableLine struct {
	Styled         string
	WrapJoin       WrapJoinKind
	ContPrefixCols int
}

// HighlightStyledLine applies a high-contrast SGR selection highlight over display columns
// [startCol, endCol] inclusive while preserving exact display width, double-width runes,
// and surrounding SGR colors (SGR-only output).
func HighlightStyledLine(styledLine string, startCol, endCol, maxWidth int, theme Theme) string

// ExtractLastFencedCodeBlock extracts the body of the most recent CommonMark fenced code block
// (``` or ~~~) from raw Markdown text. When allowUnclosedEOF is false (active streaming),
// unclosed trailing fences are ignored.
func ExtractLastFencedCodeBlock(markdown string, allowUnclosedEOF bool) (string, bool)
```

#### 3. Additive `Options` Fields (`internal/tui/model.go:50-69`)

```go
type Options struct {
	// ... existing fields preserved verbatim ...
	Clipboard ClipboardWriter // nil defaults to NewSystemClipboard()
	Now       func() time.Time // nil defaults to time.Now (used for deterministic multi-click timing tests)
}
```

#### 4. Keybinding & Command Additions (`internal/tui/keymap.go`, `internal/tui/commands.go`)

- `internal/tui/keymap.go`:
  - Add `ActionCopy` to `KeyAction` enum (`internal/tui/keymap.go:39-144`).
  - Add `Copy key.Binding` to `KeyMap` (`internal/tui/keymap.go:147-192`), initialized in `DefaultKeyMap()` as `key.NewBinding(key.WithKeys("ctrl+y"), key.WithHelp("ctrl+y", "copy reply / row / view"))`.
  - Route `km.Copy` -> `ActionCopy` in `resolveCanvasKey` (`internal/tui/keymap.go:347-389`) and `resolveChatKey` (`internal/tui/keymap.go:318-345`).
  - Route `km.Copy` -> `ActionIgnore` in `resolveSingleLineInputKey` (`internal/tui/keymap.go:303-316`) and all overlay resolvers.
  - Update `HelpSections(km)` (`internal/tui/keymap.go:419-455`) `Kopilot` section: merge `km.Enter` + `km.InsertNewline` into a single combined binding (`"enter/shift+enter"`, `"send / newline in chat"`) and include `km.Copy` so total rendered lines remain **exact `40/40`** (`Navigation` 11 + blank 1 + `Inspection` 11 + blank 1 + `Kopilot` 10 + blank 1 + `Overlays` 5 = 40).
- `internal/tui/commands.go`:
  - Register `{Verb: "copy", Category: CategoryWorkspace, Usage: ":copy [code|last|all|view]", Summary: "Copy pane/reply/code", TakesArgs: true, ArgKind: ArgStatic, StaticArgs: []string{"code", "last", "all", "view"}}` in `commandSpecs` (`internal/tui/commands.go:122-127`).
  - `RenderHelpCommands(theme, 40, 34)` increases from 30 to **31 / 34 lines**, fitting all verbs without truncation.

### 3.4 TUI Surface, Layout & Compatibility Contracts

#### Exact Pane Inner Content Bounds (Verified Against `internal/tui/model.go`)

Let `bodyStart, bodyEnd := m.bodyRowBounds(ws)` (`model.go:3053-3070`) and `bodyH := max(bodyEnd-bodyStart, 0)`:

| Layout Mode | Selectable Left Canvas Rect | Selectable Kopilot Transcript Rect |
| :--- | :--- | :--- |
| **Split (`drawerOpen && width >= 60`)** (`leftW, divX, rightW := computeSplitWidths()`, `model.go:3038-3051`) | Framed (`leftW >= 12 && bodyH >= 5`): `X: 1`, `Y: bodyStart+1`, `W: leftW-2`, `H: bodyH-2`. Unframed: `X: 0`, `Y: bodyStart`, `W: max(leftW-1, 0)`, `H: bodyH` (excluding divider zone `divX ± 1`). | Framed (`rightW >= 12 && bodyH >= 5`): `X: divX+2`, `Y: bodyStart+1+sessHeaderH`, `W: rightW-2`, `H: transH` (`kopilotLayoutMetrics`, `model.go:3754-3775`). Unframed: hit rect `X: divX+2`, `Y: bodyStart+1+sessHeaderH`, `W: max(rightW-1, 0)`, `H: min(transH, max(bodyEnd-(bodyStart+1+sessHeaderH), 0))` with content column origin at `divX+1` (note `internal/tui/model.go:3725-3728` prepends 1 header line when unframed). |
| **Drawer Closed (`!drawerOpen`)** | Framed (`width >= 12 && bodyH >= 5`): `X: 1`, `Y: bodyStart+1`, `W: width-2`, `H: bodyH-2`. Unframed: `X: 0`, `Y: bodyStart`, `W: width`, `H: bodyH`. | None (`W: 0, H: 0`). |
| **Narrow Drawer (`drawerOpen && width < 60`)** (`model.go:3637-3642`) | When `focus != FocusChat`: same as Drawer Closed. When `focus == FocusChat`: None. | When `focus == FocusChat`: Framed (`width >= 12 && bodyH >= 5`): `X: 1`, `Y: bodyStart+1+sessHeaderH`, `W: width-2`, `H: transH`; Unframed: `X: 0`, `Y: bodyStart+1+sessHeaderH`, `W: width`, `H: min(transH, max(bodyEnd-(bodyStart+1+sessHeaderH), 0))`. |

#### `Esc` Precedence & Selection Clearing Rules

- **Selection cleared immediately on**:
  - Next left mouse click anywhere (starting a new click/drag, header click, divider drag, or composer click).
  - Any key press except `ActionCopy` (`Ctrl+Y`).
  - Mouse wheel scroll targeting the pane that currently holds the selection.
  - `tea.WindowSizeMsg` (dimensions changed), `tea.BlurMsg` (cancels active drag; completed highlight cleared or preserved safely — active drag MUST cancel on `BlurMsg` just like `draggingDivider` at `model.go:586-588`), `openOverlay()`, drawer toggle (`ActionToggleDrawer`), `:mouse off`, split resize (`ActionResizeLeft`/`Right`/`Reset`, `:split`), `:clear`, `:sessions` switch, cluster switch, or non-in-place view navigation (`applyView` with `nonInPlace == true`).
- **Selection preserved across**:
  - `aiDeltaMsg`, `aiDoneMsg`, `aiClosedMsg` (when selection is on Kopilot, `chatScrollBack` pins the visible rows and `appendChatEntry` does not reset `chatScrollBack = 0` while Kopilot selection is active).
  - `liveTickMsg` (deferred when selection is active on left canvas) and `enrichDoneMsg`.
- **`Esc` precedence**:
  1. `Overlay != OverlayNone`: close overlay (existing behavior, selection was already cleared on `openOverlay`).
  2. `FocusCanvas` with active selection highlight (`HasRange()`): clear selection highlight and return (BEFORE `handlePendingConfirmKey` rejection, `activeFilter` clear, or `viewHistory` pop!).
  3. `FocusChat` with active selection highlight (`HasRange()`): clear selection highlight and stay in `FocusChat` (second `Esc` blurs to `FocusCanvas`).
  4. Otherwise: existing `Esc` behavior unchanged.

#### `:copy` and `Ctrl+Y` Semantic Target Matrix

| Context / Invocation | Extracted Copy Target (all passed through `SanitizeMultiline`) | Empty / Missing Status |
| :--- | :--- | :--- |
| `Ctrl+Y` with active mouse selection highlight | Active highlighted selection text (soft-wraps rejoined, padding trimmed) | `"Nothing to copy"` |
| `Ctrl+Y` or `:copy` in `FocusChat` | Same as `:copy last` | `"No Kopilot reply to copy"` |
| `Ctrl+Y` or `:copy` in `FocusCanvas` (`ViewDynamicTable`, list submodes) | Highlighted row identifier: `namespace/name` (or `name` if cluster-scoped) from `row.Ref`, else primary ID/cell (`context`, `profile`, `mode`, `skill`, `sessionID`, or `NAME` cell) | `"No table row selected to copy"` |
| `Ctrl+Y` or `:copy` in `FocusCanvas` (`TableSubModeDetailYAML`) | Unwrapped Summary key-values + unwrapped `view.Narrative` YAML | `"Nothing to copy"` |
| `Ctrl+Y` or `:copy` in `FocusCanvas` (`ViewLogAnomaly`) | Unwrapped `view.Narrative` log tail (when `TierLocalFast` and non-empty), else unwrapped anomaly metrics & cluster signatures | `"Nothing to copy"` |
| `Ctrl+Y` or `:copy` in `FocusCanvas` (`ViewPerformanceCanvas`) | Unwrapped performance metrics, DPv2 signals (if present), summary, and log samples | `"Nothing to copy"` |
| `Ctrl+Y` or `:copy` in `FocusCanvas` (`ViewTopologyGraph`) | Selected node identifier (`namespace/name`, `name`, or `ID`) if nodes present, else root FQN | `"Nothing to copy"` |
| `Ctrl+Y` or `:copy` in `FocusCanvas` (`ViewDiffConfirmation`) | Unwrapped `DiffPreview.UnifiedDiff` (fallback: target + outcome + rollout summary) | `"Nothing to copy"` |
| `:copy code` | Latest CommonMark fenced code block body: checks active `streamingText` (`allowUnclosedEOF=false`) while streaming, then scans finalized assistant `chatEntries` (`allowUnclosedEOF=true`) backward across session dividers (no fence lines) | `"No fenced code block found in Kopilot transcript"` |
| `:copy last` | Active `streamingText` (if streaming and non-empty), else latest visible `role == "assistant"` entry's `content` | `"No Kopilot reply to copy"` |
| `:copy all` | Full visible Kopilot transcript (`chatEntries` + active `streamingText`) with role headers (`You:`, `Kopilot:`, `System:`, `Summary:`), zero frame chrome | `"Kopilot transcript is empty"` |
| `:copy view` | Full unwrapped scrubbed textual export of active `currentView` (tables respect `activeFilter`) | `"No active view to copy"` |

---

## 4. Policy, Security & Quality Constraints

- [ ] **Redaction & Zero Secret Exposure**: Copy strictly from already-redacted `SafeProjection` `ViewSpec` structures and scrubbed `chatEntries`; zero direct access to raw Kubernetes `Secret` objects, `pkg/k8s`, or `pkg/agent`.
- [ ] **Terminal & Clipboard Injection Defense**: Unconditionally run `SanitizeMultiline` before writing to OSC 52 or local OS clipboard so hostile pod logs or resource labels cannot smuggle OSC 52 spoofing, OSC 8 hyperlinks, DCS/APC sequences, CSI cursor attacks, or C1/C0 controls. Enforce strict UTF-8-safe ceilings (`MaxOSC52Bytes = 72 KiB`, `MaxClipboardBytes = 256 KiB`).
- [ ] **Subprocess Safety (`gosec G204` & Pipe-Hang Immunity)**: All `os/exec` calls in `internal/tui/clipboard.go` use fixed constant literal command names in a `GOOS` switch (zero shell invocation, zero user-controlled arguments, zero `#nosec`), `cmd.Stdout = nil` and `cmd.Stderr = nil`, and `context.WithTimeout(baseCtx, DefaultClipboardTimeout)`.
- [ ] **3-Rule `depguard` & Module Isolation**: All Milestone 015 production code lives solely inside `internal/tui/`; zero edits in `kaiscore/`, zero new dependencies in `go.mod`, `CGO_ENABLED=0` preserved, `bin/kais-cli < 35 MiB`, and zero `"Copilot"` / `"copilot"` / `"⎈ KAIS"` strings in `internal/tui/`.
- [ ] **Zero Host Clipboard Mutation in Tests**: Every automated test injects a fake `ClipboardWriter` via `Options.Clipboard` or uses `SystemClipboard` seam overrides; `go test -race ./...` never invokes host clipboard binaries.
- [ ] **Backward Compatibility & UX Ceilings**: Preserve `ui.mouse: true` default (`kaiscore/pkg/config/loader.go:191`), `--mouse=true` (`cmd/kais-tui/root.go:78`), native escape hatches (`Option`/`Shift`+drag, `:mouse off`, `--mouse=false`), zero disk writes, exact `40/40` `HelpSections` ceiling (`internal/tui/views_test.go:1691-1713`), and `<= 34` `RenderHelpCommands` budget (`internal/tui/commands_test.go:482-485`).
- [ ] **Performance**: Per-frame highlighting runs in `O(visible_rows * innerW)` with zero Glamour re-renders (wrap metadata cached in `MarkdownCache`); local OS clipboard writes execute off the UI goroutine via `tea.Cmd`.

---

## 5. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] PASSED by `spec-validator` (Round 1, 2026-12-07: 2-of-3 skeptic panel, `0` confirmed Blockers, `7` confirmed Importants `I-1..I-7` captured for Plan `Validation Carry-Over`, `21/21` `file:line` claims & `3/3` Mermaid v10 diagrams verified)
- **Sign-off**: [x] Product Owner / Architect approval by @cc4i (2026-12-07)
- **Ready for Stage 2b (Plan)**: [`docs/plans/2026-12-07-tui-pane-selection-clipboard-copy-plan.md`](../plans/2026-12-07-tui-pane-selection-clipboard-copy-plan.md)
