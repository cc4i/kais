---
slug: tui-pane-selection-clipboard-copy
kind: plan
status: in-progress
parent: docs/specs/2026-12-07-tui-pane-selection-clipboard-copy-design.md
---

# Plan: TUI Pane-Scoped Text Selection & Dual-Transport Clipboard Copy (Milestone 015)

**Linked Spec**: [`docs/specs/2026-12-07-tui-pane-selection-clipboard-copy-design.md`](../specs/2026-12-07-tui-pane-selection-clipboard-copy-design.md)  
**Author**: @engineer  
**Date**: 2026-12-07  
**Status**: In Progress (Approved by @cc4i on 2026-12-07)  

---

## 1. Scope & Strategy

- **Objective**: Implement Milestone 015 entirely within `internal/tui/` (zero edits in `kaiscore/`, `cmd/kais-tui/`, or `go.mod`): dual-transport clipboard delivery (`tea.SetClipboard` OSC 52 + pure-Go `os/exec` local OS fallback behind injectable `ClipboardWriter`), pane-locked mouse drag selection with copy-on-release, double-click K8s/SRE token copy, triple-click logical line copy, soft-wrap continuation tracking across both left canvas and Kopilot transcript (both `wrapPlainLines` and cached Glamour wrap metadata), live-update stability during Kopilot streaming and `:dash` auto-refresh ticks, collision-free `Ctrl+Y` (`ActionCopy`), and `:copy [code|last|all|view]` preserving the exact `40/40` Help overlay ceiling and `<= 34` `RenderHelpCommands` budget.
- **Strategy**: Vertical-slice behavioral TDD (`Red -> Green -> Refactor -> make verify`) ordered strictly bottom-up by dependency layer (clipboard & pure selection primitives -> view/markdown soft-wrap metadata, keymap & `:copy` palette -> `Model` mouse/keyboard/streaming/async-clipboard integration -> docs & verification proof). Internal unit tests (`clipboard_test.go`, `selection_test.go`) use `package tui` directly and `internal/tui/export_test.go` (`package tui`) exposes `*ForTest` seams for external `package tui_test` tests in `views_test.go`, ensuring every execution group compiles and passes `golangci-lint` (`depguard`, `gosec`, `unused`) and `-race` independently without mutating the host OS clipboard.
- **Estimated Execution Groups**: 4 sequential execution groups (each ending with `make verify`).

---

## 2. File Change Map

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `internal/tui/clipboard.go` | Create | Export `MaxClipboardBytes` (`256 KiB`), `MaxOSC52Bytes` (`72 KiB`), `DefaultClipboardTimeout` (`2s`), `ErrClipboardUnavailable`, `ClipboardWriter`, and `NewSystemClipboard()`. Implement `systemClipboard` using fixed compile-time string literal `os/exec.CommandContext` calls inside a `GOOS` switch (`darwin`: `"pbcopy"`; `linux`/`freebsd`/`openbsd`/`netbsd`/`dragonfly`: `"wl-copy"` when `WAYLAND_DISPLAY != ""`, else `"xclip"` `"-selection"` `"clipboard"` or `"xsel"` `"--clipboard"` `"--input"` when `DISPLAY != ""`; `windows`: `"clip.exe"`), setting `cmd.Stdin`, `cmd.Stdout = nil`, `cmd.Stderr = nil`, and `cmd.WaitDelay = 250 * time.Millisecond` before invoking injectable `runCmd func(cmd *exec.Cmd) error` (default `func(c *exec.Cmd) error { return c.Run() }`, zero `gosec G204`, zero `#nosec`); add `IsRemote()` (`SSH_TTY` / `SSH_CONNECTION`), `EmitOSC52` (`tea.SetClipboard`), and injectable `getenv`/`lookPath`/`runCmd`/`goos` seams for hermetic tests. |
| `internal/tui/clipboard_test.go` | Create | Internal `package tui` hermetic unit tests for `systemClipboard` OS selection (`darwin`, `linux`, `freebsd`/`openbsd`/`netbsd`/`dragonfly` Wayland/X11/headless, `windows`, unsupported OS), fixed literal `*exec.Cmd` inspection (`Stdout == nil`, `Stderr == nil`, `WaitDelay == 250ms`), `IsRemote()` (`SSH_TTY`/`SSH_CONNECTION`), `SanitizeMultiline` escape stripping, `72 KiB` / `256 KiB` UTF-8 boundary truncation, `ErrClipboardUnavailable`, `P1-I1`, and `I-6` subprocess timeout (`TestSystemClipboardTimeoutAndWaitDelay`). |
| `internal/tui/selection.go` | Create | Export `MultiClickThreshold` (`400ms`), `SelectionPane`, `WrapJoinKind`, `PaneRect`, `SelectableLine`, `HighlightStyledLine`, and `ExtractLastFencedCodeBlock(markdown string, allowUnclosedEOF bool)`. Implement pane coordinate clamping with separate hit rect vs content-origin X (`I-1`), SGR-preserving width-exact cell highlighting (including double-width CJK/emoji), multi-line selection extraction (`extractSelection`: ANSI strip, trailing cell-padding trim, `WrapJoinSpace`/`WrapJoinHard` rejoining & `ContPrefixCols` stripping), K8s/SRE double-click token expansion (preserving `-`, `.`, `/`, `_`, `:`, trimming trailing `.`/`:`, spanning `WrapJoinHard`, whitespace no-op), and triple-click logical line expansion. |
| `internal/tui/selection_test.go` | Create | Internal `package tui` pure unit tests for `PaneRect` clamping & content-origin offset (`I-1`), `HighlightStyledLine` (SGR preservation, `StripNonSGR` clean, exact `lipgloss.Width`, wide CJK/emoji cells), `extractSelection` (padding trim, soft-wrap `WrapJoinSpace`/`WrapJoinHard` rejoining, explicit newline preservation), double-click token boundaries, triple-click logical lines, and `ExtractLastFencedCodeBlock` (triple/quad backticks, tildes, multiple blocks, `allowUnclosedEOF` true vs false). |
| `internal/tui/views.go` | Modify | Keep `RenderCanvas` / `RenderResult` signatures unchanged; add internal wrapped-line metadata helpers (`wrapTextPreserveIndentWithMeta`, `renderCanvasSelectableLines`) emitting `[]SelectableLine` with exact `WrapJoinSpace`/`WrapJoinHard`/`ContPrefixCols` for `renderDetailYAML`, `renderLogAnomaly`, `renderPerformanceCanvas`, degraded banners, and DPv2 cards; add unwrapped scrubbed semantic extractors (`extractCanvasDefaultCopy`, `extractCanvasViewCopy`) across all 5 `engine.ViewKind` types and 7 `TableSubMode`s (guarding `row.Ref != nil && strings.TrimSpace(row.Ref.Name) != ""` per `I-7a`). |
| `internal/tui/export_test.go` | Create | Package `tui` test-only seam file (matching `kaiscore/pkg/agent/export_test.go` convention) exporting `WrapTextPreserveIndentWithMetaForTest`, `RenderCanvasSelectableLinesForTest`, `ExtractCanvasDefaultCopyForTest`, and `ExtractCanvasViewCopyForTest` so external `package tui_test` suites (`views_test.go`) directly exercise every Group 2 internal helper with zero `unused` lint warnings. |
| `internal/tui/markdown.go` | Modify | Extend `MarkdownCache` entries to store source-anchored Glamour paragraph soft-wrap metadata (`[]SelectableLine`) alongside the cached SGR string via `RenderSelectable(entryID, content string, width int) []SelectableLine`, preserving `Render(...)` and zero-re-render cache hit counts. |
| `internal/tui/keymap.go` | Modify | Add `ActionCopy` (`KeyAction`), `Copy key.Binding` (`ctrl+y` in `DefaultKeyMap`), `ResolveKey` routing (`FocusCanvas`/`FocusChat` -> `ActionCopy`; `FocusCommand`/`FocusFilter`/`OverlayHelp`/`OverlayPayload`/`OverlayColumns` -> `ActionIgnore`), and `HelpSections` compaction merging `km.Enter` + `km.InsertNewline` into `"enter/shift+enter"` + adding `km.Copy` to keep exact `40/40` lines (`internal/tui/keymap.go:419-455`). |
| `internal/tui/commands.go` | Modify | Register `{Verb: "copy", Category: CategoryWorkspace, Usage: ":copy [code|last|all|view]", Summary: "Copy pane/reply/code", TakesArgs: true, ArgKind: ArgStatic, StaticArgs: []string{"code", "last", "all", "view"}}` in `commandSpecs` (`internal/tui/commands.go:122-127`), keeping `RenderHelpCommands(theme, 40, 34)` at `31/34` lines (`<= 34`, `<= 40` cols). |
| `internal/tui/stream.go` | Modify | Add `clipboardDoneMsg` and `runLocalClipboardCmd(reqCtx, cancel, reqID, writer, text, truncatedAt256, fallbackOSC52)` for non-blocking `2s`-bounded local clipboard execution; add `isLiveRefresh bool` on `tier0DoneMsg` and `runTier0Cmd` (`I-3`). |
| `internal/tui/model.go` | Modify | Add additive `Options.Clipboard` (nil -> `NewSystemClipboard()`) and `Options.Now` (nil -> `time.Now`); add selection state, multi-click streak state, `copyReqID`/`copyCancel`/`copyPendingStatus` tracking (`I-6`), and `cancelCopy()` inside `cancelBothLanes` (`model.go:1678-1683`); compute pane selectable rects & content-origin X across split/closed/narrow/framed/unframed layouts (`I-1`); add `wrapPlainLinesWithMeta` & `renderTranscriptSelectableLines` (`P1-I3`, covering `model.go:3897,3943,3950,3961,3984,3995,4069-4096` with `2`-col `"  "` / `4`-col `"  ┆ "` continuation prefixes alongside cached Glamour `MarkdownCache.RenderSelectable`); update `handleMouseClick`, `handleMouseMotion`, and add `handleMouseRelease` (replacing inline `MouseReleaseMsg` at `model.go:599-601`: composer/`Session:`/divider/border exclusion, `FocusCommand`/`FocusFilter` dismiss without occluded selection across split/closed/narrow modes `I-2`/`P1-I5`, immediate click-to-focus preservation, multi-click release/streak rules `I-7b`, non-left drag cancel); wire non-keypress selection-clear hooks in `handleMouseWheel` (selected pane only), `WindowSizeMsg`, `BlurMsg` (cancel active drag), `openOverlay()`, `onClusterSwitched()`, `applyLoadedSessionHistory()`, and `applyView(nonInPlace=true)` (`P1-I2`); pin `chatScrollBack` via `oldOff` across `aiDeltaMsg`/`aiDoneMsg`/`aiClosedMsg` without `appendChatEntry` zeroing (`I-5`); defer `handleLiveTick` and tag in-flight live `:dash` `tier0DoneMsg` refreshes (`I-3`); apply `HighlightStyledLine` inside `renderWorkspaceBody`/`renderKopilotInner` before frame/divider joins; enforce `Esc` highlight-clear precedence ahead of pending diff confirmation, filter, history, and chat blur; wire `ActionCopy` (`Ctrl+Y`) and `:copy [code|last|all|view]` in `handleLocalWorkspaceCommand` (`I-4a`, `I-4b`, `I-7a`) plus `handleClipboardDone` dual-transport sizing and fallback comparing `m.statusMsg == m.copyPendingStatus` (`I-6`). |
| `internal/tui/keymap_test.go` | Modify | Add `case "ctrl+y": return tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl}` to shared `keyMsg` (`keymap_test.go:17-81`); verify `ctrl+y` across all **7** overlay/focus modes (`OverlayPayload`, `OverlayHelp`, `OverlayColumns`, `FocusCommand`, `FocusFilter`, `FocusChat`, `FocusCanvas`) via `TestKeyMapZeroCollisionMatrix` + `TestKeyMapCtrlYAllSevenModesIncludingOverlayColumns` (`P1-I4`, preserving `y`, `c`, `w`, `W`, `s`, `ctrl+c`); assert `MarkdownCache.RenderSelectable` caches soft-wrap metadata with zero extra Glamour renders. |
| `internal/tui/commands_test.go` | Modify | Add tests for `:copy` Stage-1 (`"co"` membership, `"copy"` top match), Stage-2 (`":copy "` -> `["code", "last", "all", "view"]`), `ResolveCommandSubmit` (`":copy"`, `":copy "`, `":copy c"`), and `RenderHelpCommands(theme, 40, 34)` `<= 34` lines (`<= 40` cols) including `"copy"` without clipping existing verbs. |
| `internal/tui/views_test.go` | Modify | Assert `TestRenderHelpOverlayExact40LineCeiling` (`TotalLines == 40`, `MaxScroll == 0` at `96x46`) contains `"ctrl+y"`, `"shift+enter"`, `"c/W/s"`; test `WrapTextPreserveIndentWithMetaForTest`, `RenderCanvasSelectableLinesForTest`, `ExtractCanvasDefaultCopyForTest`, and `ExtractCanvasViewCopyForTest` (via `export_test.go`) across logs/YAML/perf/all 5 `ViewKind`s including `I-7a` empty `row.Ref.Name` fallback. |
| `internal/tui/model_test.go` | Modify | Add end-to-end Model tests (all injecting fake `ClipboardWriter` & deterministic `Now` clock) covering Spec Scenarios 1.1–3.5 and all Carry-Over tests (`I-1`, `I-2`, `I-3`, `I-4a`, `I-4b`, `I-5`, `I-6`, `I-7a`, `I-7b`, `P1-I2`, `P1-I3`, `P1-I5`). |
| `docs/FEATURE-MAP.md` | Modify | Document Milestone 015 pane-locked selection, `Ctrl+Y` / `:copy`, and dual-transport clipboard surfaces under Section 4. |
| `docs/plans/00-ROADMAP.md` | Modify | Move Milestone 015 from Upcoming Milestones into Active Release `v0.2-generative-tui-and-sre` linking intent, spec, and plan. |
| `docs/INDEX.md` | Modify | Regenerated via `make docs-index` (`python3 .sdlc/scripts/generate_docs_index.py`). |

---

## 3. Micro-Stepped Execution Groups

### Execution Group 1: Dual-Transport Clipboard Writer & Pure Selection Primitives (TDD)

- [x] **Step 1.1 (Red)**: Create internal `package tui` tests in `internal/tui/clipboard_test.go` and `internal/tui/selection_test.go` covering:
  - Spec Scenarios 1.2 (pure soft-wrap rejoining), 1.3 (K8s/SRE double-click token + triple-click logical line), 1.6 (wide CJK/emoji cell alignment & bounds clamping), 2.3 (`ExtractLastFencedCodeBlock` backtick/tilde/unclosed rules), 3.1–3.5 (OS helper dispatch, SSH gating, `SanitizeMultiline`, `72 KiB`/`256 KiB` UTF-8 caps, `ErrClipboardUnavailable`, host isolation).
  - `P1-I1`: `TestSystemClipboardFixedLiteralCmdAndBSDDispatch` (`darwin`, `linux`, `freebsd`, `openbsd`, `netbsd`, `dragonfly` Wayland/X11/headless, `windows`, unsupported OS, inspecting constructed `*exec.Cmd` has `Stdout == nil`, `Stderr == nil`, `WaitDelay == 250ms`).
  - `I-6` (clipboard unit half): `TestSystemClipboardTimeoutAndWaitDelay` (bounded context timeout + `WaitDelay` behavior via injectable `runCmd`).
  - Run `go test -race ./internal/tui -run 'TestSystemClipboard|TestSelection|TestHighlight|TestExtractLastFencedCodeBlock'` and confirm Red failures.
- [x] **Step 1.2 (Green)**: Implement `internal/tui/clipboard.go` (fixed literal `os/exec.CommandContext` calls per `GOOS` including `*bsd`, `WAYLAND_DISPLAY`/`DISPLAY` guards, `cmd.Stdout = nil`, `cmd.Stderr = nil`, `cmd.WaitDelay = 250 * time.Millisecond`, `runCmd func(*exec.Cmd) error`, `IsRemote()`, `EmitOSC52`, `SanitizeMultiline` + UTF-8 truncation helpers) and `internal/tui/selection.go` (`PaneRect` clamping + content-origin offset, `HighlightStyledLine`, `extractSelection`, K8s/SRE double-click token expansion across `WrapJoinHard`, triple-click logical line expansion, `ExtractLastFencedCodeBlock`).
- [x] **Step 1.3 (Refactor & Verify)**: Confirm zero `gosec G204`, `unused`, or `depguard` issues and zero `"Copilot"`/`"copilot"` strings; run `make verify`.

### Execution Group 2: Soft-Wrap Metadata (`views.go`, `markdown.go`), Keymap (`Ctrl+Y`) & `:copy` Palette (TDD)

- [x] **Step 2.1 (Red)**: Add failing tests across `internal/tui/keymap_test.go`, `internal/tui/commands_test.go`, and `internal/tui/views_test.go` (plus `internal/tui/export_test.go` test seams):
  - `keymap_test.go`: add `case "ctrl+y"` to `keyMsg`, update `TestKeyMapZeroCollisionMatrix`, add `P1-I4` (`TestKeyMapCtrlYAllSevenModesIncludingOverlayColumns` verifying `ctrl+y` across all 7 overlay/focus modes including `OverlayColumns` while preserving `y`, `c`, `w`, `W`, `s`, `ctrl+c`), and verify `MarkdownCache.RenderSelectable` caches Glamour prose soft-wrap vs code-block newline fidelity with zero extra renders.
  - `commands_test.go`: `:copy` Stage-1 (`"co"` membership, `"copy"` top match), Stage-2 (`":copy "` -> `["code", "last", "all", "view"]`), `ResolveCommandSubmit`, and `RenderHelpCommands(theme, 40, 34)` `<= 34` lines (`<= 40` cols) including `"copy"`.
  - `views_test.go`: `TestRenderHelpOverlayExact40LineCeiling` (`40/40` with `"ctrl+y"` & `"shift+enter"`), `WrapTextPreserveIndentWithMetaForTest` / `RenderCanvasSelectableLinesForTest` soft-wrap rejoining across logs/YAML/perf, and `ExtractCanvasDefaultCopyForTest` / `ExtractCanvasViewCopyForTest` across all 5 `ViewKind`s (including `I-7a` empty `row.Ref.Name` fallback). Confirm Red failures.
- [x] **Step 2.2 (Green)**:
  - Create `internal/tui/export_test.go` (`package tui`) exposing the 4 `*ForTest` seam wrappers for `views.go`.
  - Update `internal/tui/views.go` with internal `wrapTextPreserveIndentWithMeta`, `renderCanvasSelectableLines`, `extractCanvasDefaultCopy`, and `extractCanvasViewCopy` (keeping `RenderCanvas` / `RenderResult` signatures unchanged).
  - Update `internal/tui/markdown.go` to compute and cache source-anchored Glamour paragraph soft-wrap metadata in `MarkdownCache.RenderSelectable` (keeping `Render` intact and preserving `WithStandardStyle("dark")` + `StripNonSGR`).
  - Update `internal/tui/keymap.go` (`ActionCopy`, `KeyMap.Copy`, `ResolveKey`, and `HelpSections` exact `40/40` compaction).
  - Update `internal/tui/commands.go` (`:copy` in `CategoryWorkspace`).
- [x] **Step 2.3 (Refactor & Verify)**: Run `make verify` and confirm zero `unused` lint findings, `TestRenderHelpOverlayExact40LineCeiling`, `TestRenderHelpOverlay`, `TestRenderHelpOverlayTwoColumnNoClipAnd96x12ScrollOverlays`, and all `commands_test.go` assertions pass cleanly.

### Execution Group 3: `Model` Integration — Layer 1 Mouse Selection, Live-Update Stability, Layer 2 `:copy`/`Ctrl+Y` & Dual-Transport Async Wiring (TDD)

- [x] **Step 3.1 (Red)**: Add failing end-to-end tests in `internal/tui/model_test.go` (all injecting fake `ClipboardWriter` and fake `Now` clock) covering Spec Scenarios 1.1–3.5 and every Carry-Over finding:
  - `I-1`: `TestModelSplitUnframedKopilotColumnAlignment`
  - `I-2` & `P1-I5`: `TestModelClickDismissesCommandOrFilterWithoutSelectingOccludedRows` (split mode) & `TestModelClickDismissesCommandOrFilterDrawerClosedAndNarrow` (drawer-closed and narrow modes)
  - `I-3`: `TestModelSelectionStableWhenInFlightLiveDashRefreshLands`
  - `I-4a` & `I-4b`: `TestModelCopyAllEmptyAfterClearAndResumedSessionLastAndCode` & `TestModelCopyCodeIgnoresUnclosedStreamingFenceFallsBackToPriorReply`
  - `I-5`: `TestModelKopilotSelectionPinningUnderflowToOverflowAndAIDone`
  - `I-6`: `TestSystemClipboardTimeoutWaitDelayAndCancelCopyTeardown` (`cancelCopy()` in `cancelBothLanes` on `q`/`Ctrl-C` + non-clobbering async `copyPendingStatus` completion)
  - `I-7a` & `I-7b`: `TestModelCopyHealthRowWithEmptyResourceRefNameFallback` & `TestModelMultiClickReleaseNoDuplicateCopyAndStreakReset`
  - `P1-I2`: `TestModelSelectionClearOnWheelBlurResizeOverlaySessionAndViewChange` (wheel scroll clears only the selected pane, preserving selection on the opposite pane; `WindowSizeMsg`, `BlurMsg` drag cancel, `openOverlay`, `onClusterSwitched`, `applyLoadedSessionHistory`, and `applyView(nonInPlace=true)` clear selection)
  - `P1-I3`: `TestModelKopilotWrapPlainLinesSoftWrapSelectionRejoin` (wrapped user prompt, system notice, thought block `"  ┆ "`, and live `streamingText` rejoin cleanly without synthetic indent)
  - Plus Scenarios 1.1 (cross-divider clamp, border exclusion, highlight rendering), 1.2 (wrapped log & Glamour Kopilot prose drag vs code block newline preservation), 1.3 (double-click token & triple-click logical line with fake clock), 1.4 (composer exclusion, preserved divider/header/wheel/`:mouse off`), 1.5 (`Esc` precedence on pending diff confirmation), 1.6 (degenerate viewports), 2.1–2.4 (`Ctrl+Y` re-copy active selection vs focus-aware defaults, `:copy code|last|all|view`, invalid args), 3.1–3.4 (local `<= 72 KiB`, local `72..256 KiB` local-first + OSC 52 fallback, SSH OSC 52-only, stale `copyReqID` drop). Confirm Red failures.
- [x] **Step 3.2 (Green)**:
  - Update `internal/tui/stream.go` (`clipboardDoneMsg`, `runLocalClipboardCmd`, `tier0DoneMsg.isLiveRefresh` / `runTier0Cmd`).
  - Update `internal/tui/model.go` (`Options.{Clipboard,Now}`, `paneSelectableRects` with hit rect & content-origin X, `wrapPlainLinesWithMeta` & `renderTranscriptSelectableLines`, `handleMouseClick` / `handleMouseMotion` + new `handleMouseRelease`, `FocusCommand`/`FocusFilter` dismiss across all 3 layout modes, all non-keypress selection-clear hooks in `handleMouseWheel`/`WindowSizeMsg`/`BlurMsg`/`openOverlay`/`onClusterSwitched`/`applyLoadedSessionHistory`/`applyView`, Kopilot `oldOff` scrollback pinning across `aiDeltaMsg`/`aiDoneMsg`/`aiClosedMsg`, `:dash` live-tick deferral + in-flight live-refresh guard, inner-pane SGR highlight rendering, `Esc` precedence, `ActionCopy` + `:copy` local command dispatch, dual-transport async coordinator with `copyPendingStatus`, and `cancelCopy()` in `cancelBothLanes`).
- [x] **Step 3.3 (Refactor & Verify)**: Run `make verify` (including root + `kaiscore` `-race` tests and `golangci-lint`) and verify zero regressions across existing mouse/help/palette/HITL/session tests.

### Execution Group 4: Documentation, Surface Map, Roadmap & Final Verification Proof

- [x] **Step 4.1**: Update `docs/FEATURE-MAP.md` (Section 4) and `docs/plans/00-ROADMAP.md` (move Milestone 015 into Active Release table), then run `make docs-index`.
- [x] **Step 4.2**: Run full verification harness: `make verify`, `make eval` (`47/47`), `make audit`, `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main`, `make check-bands`, `make build-cli` (`< 35 MiB`), `make build`, and `make cover` (`>= 80%`).
- [ ] **Step 4.3**: Run independent read-only PR Verifier (`.agents/agents/verifier.md`) and resolve any findings before commit/PR creation.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| **Forked X11/Wayland clipboard helpers (`xclip`, `wl-copy`) hanging `cmd.Wait()` on inherited stdout/stderr pipes** | High | Set `cmd.Stdout = nil`, `cmd.Stderr = nil`, `cmd.WaitDelay = 250ms`, and `context.WithTimeout(baseCtx, 2s)` in `internal/tui/clipboard.go`; execute off the UI thread via `tea.Cmd`; verify via `I-6` & `P1-I1`. |
| **Local OSC 52 truncation clobbering `72..256 KiB` local OS clipboard writes** | High | For local payloads `> 72 KiB`, run async `WriteLocal` first and emit `72 KiB` OSC 52 strictly as a fallback when `WriteLocal` fails (`Scenario 3.1`). |
| **Breaking existing `40/40` Help ceiling, `34`-line command budget, or mouse focus/divider tests** | High | Merge duplicate `km.Enter` + `km.InsertNewline` in `Kopilot` help section (keeping exact `40/40` and literal `"shift+enter"`), keep `:copy` summary `<= 20` chars (`31/34`), switch focus immediately on `MouseClickMsg` before drag motion (`TestModelRoundedDividerDragAndPaneClickFocus`), and gate `make verify` after every group. |
| **Shifted/corrupted selection during live Kopilot streaming or `:dash` refresh ticks** | Medium | Snapshot `SelectableLine` buffer on drag start, pin `chatScrollBack` via `oldOff` across `aiDeltaMsg`/`aiDoneMsg`/`aiClosedMsg` (`I-5`), defer `handleLiveTick` and tag in-flight live `:dash` refreshes (`I-3`). |
| **Accidental host clipboard mutation in automated tests or CI** | High | Expose `Options.Clipboard` (all tests inject fake `ClipboardWriter`) and test `systemClipboard` via injectable `getenv`/`lookPath`/`runCmd`/`goos` seams (`Scenario 3.5`). |
| **Accidental `gosec G204` or `unused` lint failure across execution groups** | Medium | Build every `*exec.Cmd` with compile-time string literals in a `GOOS` switch before calling `runCmd(cmd)` (`P1-I1`, zero `#nosec`); declare `clipboard_test.go`/`selection_test.go` as `package tui` and wire `internal/tui/export_test.go` seams for Group 2 `views_test.go` (`B-1`). |
| **Highlighting corrupting SGR resets or double-width CJK/emoji alignment** | Medium | Track active SGR state across runes, align wide runes inclusively on `[startCol, endCol]`, assert exact `lipgloss.Width` equality and `StripNonSGR` parity in `selection_test.go` (`Scenario 1.6`). |

---

## 5. Proof of Correctness & Harness

- [x] **Command**: `make verify` exits code `0` (docs chain, index, directives, feature map, `gofmt`, `go vet`, `golangci-lint` with `depguard` + `gosec` + `unused`, `-race` tests across root & `kaiscore`, zero `TODO:`/`FIXME:`).
- [x] **Command**: `make eval` exits code `0` (`47/47` Passed, SHA-256 dataset lock valid, `3/3` planted mutants caught).
- [x] **Command**: `make audit` exits code `0`.
- [x] **Command**: `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main` and `make check-bands` exit code `0`.
- [x] **Command**: `make build-cli` (`bin/kais-cli < 35 MiB`, `CGO_ENABLED=0`) and `make build` (`bin/kais`) exit code `0`.
- [x] **Command**: `make cover` confirms `>= 80%` statement coverage on both modules.
- [x] **Zero Host Clipboard Mutation**: `go test -race ./internal/tui/...` executes zero host OS clipboard binaries.
- [x] **Zero `kaiscore/` or `go.mod` Changes**: `git diff` for Milestone 015 stays strictly inside `internal/tui/` and `docs/`.

---

## 6. Validation Carry-Over (Confirmed Importants -> Tests)

Per `docs/REVIEW.md` Pre-Implementation Validation Gate. Every confirmed Important from Spec and Plan validation maps to a named Red test that must pass before `status: shipped`.

| Finding ID | Review Round | Step | Test Name | Status |
| :--- | :--- | :--- | :--- | :--- |
| `I-1` | Spec R1 | Step 3.1 / 3.2 | `TestModelSplitUnframedKopilotColumnAlignment` | [x] |
| `I-2` | Spec R1 | Step 3.1 / 3.2 | `TestModelClickDismissesCommandOrFilterWithoutSelectingOccludedRows` | [x] |
| `I-3` | Spec R1 | Step 3.1 / 3.2 | `TestModelSelectionStableWhenInFlightLiveDashRefreshLands` | [x] |
| `I-4a` | Spec R1 | Step 3.1 / 3.2 | `TestModelCopyAllEmptyAfterClearAndResumedSessionLastAndCode` | [x] |
| `I-4b` | Spec R1 | Step 3.1 / 3.2 | `TestModelCopyCodeIgnoresUnclosedStreamingFenceFallsBackToPriorReply` | [x] |
| `I-5` | Spec R1 | Step 3.1 / 3.2 | `TestModelKopilotSelectionPinningUnderflowToOverflowAndAIDone` | [x] |
| `I-6a` | Spec R1 | Step 1.1 / 1.2 | `TestSystemClipboardTimeoutAndWaitDelay` | [x] |
| `I-6b` | Spec R1 | Step 3.1 / 3.2 | `TestSystemClipboardTimeoutWaitDelayAndCancelCopyTeardown` | [x] |
| `I-7a` | Spec R1 | Step 2.1 / 3.1 / 3.2 | `TestModelCopyHealthRowWithEmptyResourceRefNameFallback` | [x] |
| `I-7b` | Spec R1 | Step 3.1 / 3.2 | `TestModelMultiClickReleaseNoDuplicateCopyAndStreakReset` | [x] |
| `P1-I1` | Plan R1 | Step 1.1 / 1.2 | `TestSystemClipboardFixedLiteralCmdAndBSDDispatch` | [x] |
| `P1-I2` | Plan R1 | Step 3.1 / 3.2 | `TestModelSelectionClearOnWheelBlurResizeOverlaySessionAndViewChange` | [x] |
| `P1-I3` | Plan R1 | Step 3.1 / 3.2 | `TestModelKopilotWrapPlainLinesSoftWrapSelectionRejoin` | [x] |
| `P1-I4` | Plan R1 | Step 2.1 / 2.2 | `TestKeyMapCtrlYAllSevenModesIncludingOverlayColumns` | [x] |
| `P1-I5` | Plan R1 | Step 3.1 / 3.2 | `TestModelClickDismissesCommandOrFilterDrawerClosedAndNarrow` | [x] |
