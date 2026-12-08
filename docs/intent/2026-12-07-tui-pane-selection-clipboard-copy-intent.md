---
slug: tui-pane-selection-clipboard-copy
kind: intent
status: accepted
---

# Intent: TUI Pane-Scoped Text Selection & Dual-Transport Clipboard Copy (Milestone 015)

**Author**: @cc4i  
**Date**: 2026-12-07  
**Status**: Accepted (2026-12-07)  
**Target Milestone**: Post-v0.2 / TUI UX (`015`: Pane-Scoped Text Selection & Clipboard Copy)

---

## 1. Problem Statement

Operators inspecting cluster state on the left canvas and reading diagnostics in the right Kopilot drawer cannot cleanly select and copy text scoped to a single pane.

- **Current State**:
  - `ui.mouse` defaults to `true` (`kaiscore/pkg/config/loader.go`) and `--mouse` defaults to `true` (`cmd/kais-tui/root.go`), causing `Model.View()` (`internal/tui/model.go`) to set `v.MouseMode = tea.MouseModeCellMotion` and suspend native terminal click-drag selection across both panes.
  - `handleMouseClick` and `handleMouseMotion` handle divider drag (`divX ± 1`), header clicks (`:ctx`, `:policy`, `:models`), pane click-to-focus (`FocusCanvas` / `FocusChat`), and wheel scrolling, while ignoring pointer drags inside either pane body.
  - `renderWorkspaceBody` joins both panes on every terminal row (`left + divider + rightLines[i]`), so even when native selection is forced via `:mouse off`, `--mouse=false`, or `Option`/`Shift`+drag, standard linear dragging across multiple lines sweeps across the `│` divider into the adjacent pane and includes box-drawing frame borders.
  - Neither `internal/tui/keymap.go` nor `internal/tui/commands.go` provides an in-app copy binding or `:copy` command.
- **User Pain / Friction**: SREs triaging incidents cannot quickly copy pod names, error signatures, `kubectl` commands, YAML blocks, or Kopilot explanations from a single pane without capturing adjacent pane text, frame glyphs, or broken soft-wrap newlines.
- **Impact & Urgency**: Daily workflow friction across local macOS/Linux terminals (including macOS Terminal.app, which ignores OSC 52) as well as SSH and tmux sessions.

---

## 2. Proposed Outcome

Implement a **two-layer hybrid** selection and clipboard architecture combining pane-locked mouse selection with source-aware semantic keyboard copy over dual clipboard transport:

### Layer 1: Pane-Locked In-App Mouse Selection (Copy-on-Release & Multi-Click)
- **Pane-locked drag bounds**: Left-clicking and dragging inside either pane's inner content area (left workspace canvas or right Kopilot transcript, excluding frame borders, header chrome, the `chatInput` composer box, and the `│` divider) anchors and clamps the selection strictly within that pane's inner bounds (`computeSplitWidths`, `bodyRowBounds`, `kopilotInnerDims`, `kopilotLayoutMetrics`) and highlights only the selected cells in that pane.
- **Copy-on-mouse-release**: Releasing the mouse button after a non-empty drag immediately extracts the selected text, strips ANSI SGR codes, trims trailing cell padding spaces, rejoins tracked soft-wrapped continuation lines, writes to the clipboard, and shows a brief footer confirmation (for example, `Copied 48 chars`). This eliminates the macOS/Linux terminal interception failure mode where `Cmd+C` / `Ctrl+Shift+C` copies the terminal's own empty selection.
- **Double-click token & triple-click line copy**: Double-clicking inside either pane copies the contiguous K8s/SRE token under the cursor (preserving `-`, `.`, `/`, `_`, `:`, such as `payments-api-7d9f8b6c4-x2k9p`); triple-clicking copies the full logical line inside that pane.
- **Preserved pointer ergonomics & live-update stability**: A zero-drag click keeps click-to-focus (`FocusCanvas` / `FocusChat`), header clicks continue opening `:ctx` / `:policy` / `:models`, dragging near `divX ± 1` continues resizing the split ratio, hovered-region wheel scrolling remains intact, and an active selection stays stable during Kopilot streaming deltas or live `:dash` refresh ticks.

### Layer 2: Source-Aware Semantic Keyboard Copy (`Ctrl+Y` & `:copy`)
- **Collision-free keybinding (`Ctrl+Y`)**: Bind `ctrl+y` (`ActionCopy`) in `internal/tui/keymap.go` across both `FocusCanvas` and `FocusChat` (`y` remains YAML, `c` remains column picker, and `Ctrl+C` remains cancel/quit).
- **Focus-aware copy defaults**:
  - When focus is on Kopilot (`FocusChat`): `Ctrl+Y` or `:copy` copies the latest assistant reply verbatim from underlying `chatEntry.content` without soft-wrap line breaks or border artifacts.
  - When focus is on the left canvas (`FocusCanvas`): `Ctrl+Y` or `:copy` copies the selected resource identifier (`namespace/name` or primary row value) on table views, or the full unwrapped scrubbed text on logs (`ViewLogAnomaly`), performance (`ViewPerformanceCanvas`), and detail/YAML (`TableSubModeDetailYAML`) views.
- **`:copy` command subcommands & `?` Help discoverability**: Register `:copy` in `internal/tui/commands.go` and document `Ctrl+Y` / `:copy` in `HelpSections`:
  - `:copy` — focus-aware default copy target
  - `:copy code` — latest fenced code block from Kopilot without markdown fence delimiters
  - `:copy last` — latest Kopilot assistant reply
  - `:copy all` — full scrubbed Kopilot session transcript
  - `:copy view` — full unwrapped scrubbed content of the active left canvas view

### Dual-Transport Clipboard Output
- **OSC 52 (`tea.SetClipboard`)**: Emit Bubble Tea v2 `tea.SetClipboard(text)` so copying works seamlessly over SSH, inside tmux (`set-clipboard on`), and in OSC 52-capable terminals (iTerm2, Ghostty, WezTerm, Kitty, Alacritty, VS Code).
- **Local OS clipboard fallback**: When running locally (not over SSH, i.e., `SSH_TTY` and `SSH_CONNECTION` unset), also write to the native OS clipboard (`pbcopy` / `wl-copy` / `xclip` / `xsel` or `github.com/atotto/clipboard` under `CGO_ENABLED=0`) so macOS Terminal.app and similar terminals work out of the box.
- **Testable clipboard abstraction**: Expose an injectable clipboard writer interface inside `internal/tui/` so automated unit tests verify payloads deterministically without touching the host OS clipboard.

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Kubernetes SREs, platform engineers, and cluster operators using `cmd/kais-tui` both locally (including macOS Terminal.app) and over SSH/tmux.
- **Affected Systems / Services**:
  - `internal/tui/model.go` (mouse selection lifecycle, focus-aware `ActionCopy`, footer confirmation feedback)
  - `internal/tui/views.go` (pane inner cell highlight rendering, soft-wrap line tracking)
  - `internal/tui/keymap.go` (`ActionCopy` / `Ctrl+Y` binding and `?` Help documentation)
  - `internal/tui/commands.go` (`:copy` command palette specification and subcommands: `code`, `last`, `all`, `view`)
  - `internal/tui/clipboard.go` and `internal/tui/selection.go` (new files for dual-transport clipboard writer and pane-locked selection state/extraction)
  - `internal/tui/*_test.go` and `docs/FEATURE-MAP.md`
- **Third-Party Dependencies**: Zero new external dependencies required (`charm.land/bubbletea/v2` `tea.SetClipboard` and `github.com/atotto/clipboard` are already in `go.mod`; `CGO_ENABLED=0` preserved).

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - Copy strictly from already-redacted `SafeProjection` views and scrubbed `chatEntries`; never bypass redaction or access raw `Secret` fields.
  - Strip non-SGR/control escape sequences (`SanitizeMultiline`) and enforce a bounded clipboard payload limit (e.g., `<= 256 KiB` / OSC 52 safe threshold) so hostile log lines cannot inject terminal escape sequences or overflow OSC 52 buffers.
- **Architectural & Build Firewalls**:
  - Isolate all selection and clipboard code inside `internal/tui/`; zero TUI or clipboard logic may enter `kaiscore/`.
  - Preserve all `.golangci.yml` `depguard` boundaries, `CGO_ENABLED=0`, and `bin/kais-cli < 35 MB`.
  - Unit and integration tests must mock or inject the clipboard writer and never mutate the developer's or CI runner's host clipboard.
- **Backward Compatibility**:
  - Preserve the Milestone `009` `ui.mouse: true` default (`docs/specs/2026-12-05-tui-log-wrap-mouse-resize-chat-scroll-design.md`) and all native selection escape hatches (`Option`/`Shift`+drag, `:mouse off`, `--mouse=false`, `ui.mouse: false`).
  - Keep all existing `k9s` hotkeys (`y`, `d`, `c`, `w`, `Ctrl+C`) and zero disk writes to `kais.yaml` or kubeconfig.
- **Out of Scope**:
  - Text editing or cutting inside read-only canvas or transcript panes.
  - Full-width pane zoom mode (`:zoom`).
  - Cross-pane simultaneous selection spanning both the left canvas and Kopilot drawer.
  - Vim-style keyboard visual cursor selection mode inside read-only viewports.
  - Persisting clipboard history to disk.

---

## 5. Open Questions & Assumptions

1. **Selection highlight lifetime after copy-on-release**: Keep the dragged cell highlight visible until the next click, key press, scroll, or `Esc` vs auto-clear after a brief visual flash (e.g., `400–600 ms`).
2. **Drag past viewport edge**: Clamp drag selection strictly to the currently visible rows in Phase 1, or auto-scroll the pane when dragging above/below the inner viewport bounds.
3. **Kopilot composer exclusion**: Confirm whether mouse selection in the right pane should be restricted solely to the transcript viewport (leaving clicks inside the `Ask Kopilot` composer box focused on `chatInput`).
4. **Local clipboard transport under `CGO_ENABLED=0`**: Choose between a lightweight pure-Go `os/exec` helper (`pbcopy`, `wl-copy`, `xclip`, `xsel`) inside `internal/tui/clipboard.go` or promoting the already-present indirect `github.com/atotto/clipboard` dependency to direct in `go.mod`.
5. **Soft-wrap continuation tracking scope**: Track soft-wrap metadata via `wrapTextPreserveIndent` on left-pane logs/YAML only, or also mark soft-wrapped Glamour markdown output in Kopilot so mouse drags across wrapped Kopilot prose rejoin lines cleanly.

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Accepted by @cc4i (2026-12-07)
- **Ready for Stage 2 (Design)**: [`docs/specs/2026-12-07-tui-pane-selection-clipboard-copy-design.md`](../specs/2026-12-07-tui-pane-selection-clipboard-copy-design.md)
