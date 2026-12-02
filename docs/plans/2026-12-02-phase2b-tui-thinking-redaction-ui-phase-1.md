---
slug: phase2b-tui-thinking-redaction-ui
kind: plan
status: shipped
shipped: 4893c3b
parent: docs/specs/2026-12-02-phase2b-tui-thinking-redaction-ui-design.md
---

# Plan: Live Thinking Trace, Gemini 3 `ThoughtSignature` Unblocking & Mockup-Grade Bubble Tea v2 UI (`Milestone 003b`)

**Linked Spec**: [`docs/specs/2026-12-02-phase2b-tui-thinking-redaction-ui-design.md`](../specs/2026-12-02-phase2b-tui-thinking-redaction-ui-design.md)  
**Author**: @cc4i  
**Date**: 2026-12-02  
**Status**: Shipped (`4893c3b`)  

---

## 1. Scope & Strategy

- **Objective**: Fix the Gemini 3 `ThoughtSignature` false-positive secret block in `BeforeModelCallback`, isolate TUI sessions across restarts, stream live Gemini thinking + tool progress (`IncludeThoughts: true`, `StreamingModeSSE`), and redesign `internal/tui` visuals to match `docs/references/kais_tui_mockup.html`.
- **Strategy**: Vertical-slice behavioral TDD (`Red -> Green -> Refactor -> make verify`) across 3 dependency-ordered execution groups on branch `feat/003b-tui-thinking-redaction-ui`.
- **Estimated Execution Groups**: 3 sequential execution groups.

---

## 2. File Change Map

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `kaiscore/pkg/engine/contracts.go` | Modify | Extend `StreamDelta` (`Thought`, `ToolArgs`, `ToolDone`) and `DeepAnalysisResult` (`Thoughts`) |
| `kaiscore/pkg/agent/{callbacks.go,runtime.go,agent_test.go}` | Modify | Exempt cryptographic `ThoughtSignature` in `collectInspectableStrings`, mask `"thoughtSignature"` for `Ctrl-V`, enable Gemini `ThinkingConfig{IncludeThoughts: true}` + `StreamingModeSSE`, deduplicate partial/final SSE events, emit `Thought`/`ToolArgs`/`ToolDone`, add `-race` tests |
| `internal/tui/{theme.go,views.go,views_test.go,overlay.go,model.go,model_test.go}` | Modify | Unique per-launch `runID` on `SessionID`, render live/completed Thinking + Tool timeline cards, and execute mockup-grade visual redesign (2-row header + ViewStack strip, focus-highlighted rounded split panes, priority table widths + semantic cell styling + `▌` cursor, KPI card grid + `█░` bars, tree DAG, framed high-contrast composer + `[ Dispatch ↵ ]`, pill ActionChips, unified footer) + comprehensive visual/race/performance tests |
| `docs/{FEATURE-MAP.md,INDEX.md,plans/00-ROADMAP.md,reviews/2026-12-02-phase2b-tui-thinking-redaction-ui-review.md}` | Modify / New | Update surface map, roadmap, index, and adversarial review artifact |

---

## 3. Micro-Stepped Execution Groups

### Execution Group 1: `kaiscore` `ThoughtSignature` Fix & Live SSE Thinking/Tool Streaming (TDD)
- [x] **Step 1.1 (Red)**:
  - Add unit tests in `kaiscore/pkg/agent/agent_test.go` covering:
    - Multi-turn `req.Contents` carrying a high-entropy base64 `Part.ThoughtSignature` passing `BeforeModelCallback` cleanly without mutating `req.Contents`, while verifying `"thoughtSignature"` is masked to `<GEMINI_THOUGHT_SIGNATURE:N bytes>` in `LastOutboundPayload()`.
    - High-entropy or credential strings inside `Part.Thought` text or `FunctionCall.Args` STILL blocked by `BeforeModelCallback`.
    - Gemini `StreamingModeSSE` delivering `Partial: true` `Thought` + `Text` chunks followed by a non-partial aggregated `TurnComplete` event + `FunctionCall` / `FunctionResponse`, verifying zero duplicate text/thought emissions and populated `DeepAnalysisResult.Thoughts`.
    - Non-streaming providers (OpenAI-compat / mock) continuing to emit final `Text` and tool events without duplication.
  - Verify tests fail against baseline.
- [x] **Step 1.2 (Green)**:
  - Extend `engine.StreamDelta` and `engine.DeepAnalysisResult` in `kaiscore/pkg/engine/contracts.go`.
  - Update `kaiscore/pkg/agent/callbacks.go` (`collectInspectableStrings`, `maskThoughtSignaturesForInspector`).
  - Update `kaiscore/pkg/agent/runtime.go` (`GenerateContentConfig` with `ThinkingConfig{IncludeThoughts: true}` for `ProviderGemini`, `StreamingModeSSE`, SSE partial/final deduplication, `Thought`/`ToolArgs`/`ToolDone` emission).
- [x] **Step 1.3 (Refactor & Verify)**:
  - Run `(cd kaiscore && GOPROXY=off GOWORK=off go test -count=1 -race -cover ./... && GOPROXY=off GOWORK=off go vet ./...)`. Confirm `>= 80%` pure-Go coverage and zero regressions.

### Execution Group 2: Bubble Tea v2 Mockup-Grade UI Overhaul, Thinking Timeline & Session Isolation (TDD)
- [x] **Step 2.1 (Red)**:
  - Add/update tests in `internal/tui/{views_test.go,model_test.go}` covering:
    - Two `NewModel(...)` calls generating distinct initial `SessionID()` values (`tui-<ctx>-<runID>-<seq>`) while still rotating on context switch.
    - Live `aiDeltaMsg` handling for `Thought`, `ToolName`/`ToolArgs`, and `ToolDone`, rendering live + completed Thinking/Tool timeline blocks above the Markdown answer.
    - Visual fidelity assertions across `80x24`, `100x24`, `120x36`, `0x0`, `40x10`: 2-row header ribbon (`KAIS`, `ctx:`, `ns:`, `mode:`, `S1:`, `S2:`, `ViewStack:`), rounded split pane borders, priority column preservation (`READY`, `STATUS`, `RESTARTS` not truncated to `REA..`/`RESTA..` on 120-col pod tables), semantic status SGR coloring (`Running` green vs `CrashLoopBackOff` red), `PerformanceCanvasView` KPI cards + `█` bars, `TopologyGraphView` tree connectors (`●`/`├──`/`└──`), framed composer box with readable text & `[ Dispatch ↵ ]`, styled ActionChip pills, `< 100 ms` 1,000-row redraw, zero non-SGR/OSC 8 bytes, and strict `lipgloss.Width <= W` / `len(lines) <= H`.
  - Verify tests fail before implementation.
- [x] **Step 2.2 (Green)**:
  - Upgrade `internal/tui/theme.go` (semantic surface/card/muted/selection palette tokens, keeping `LoadTheme` + custom `#ff00aa` `TitleFg` support).
  - Upgrade `internal/tui/views.go` (smart priority column width allocator preserving `READY`/`STATUS`/`RESTARTS`/`ACTIVE`, semantic cell styling + `▌` selected row accent, KPI cards & `█░` bars, tree DAG, bordered signature table, RBAC/PDB card split, and rounded framed view canvas).
  - Upgrade `internal/tui/{overlay.go,model.go}` (unique per-launch `runID`, live & completed Thinking + Tool trace cards, 2-row header ribbon + ViewStack breadcrumb bar, rounded focus-aware dual pane layout, framed multi-line composer card + `[ Dispatch ↵ ]`, pill ActionChips, unified bottom footer).
- [x] **Step 2.3 (Refactor & Verify)**:
  - Run `GOPROXY=off go test -count=5 -race ./internal/tui/... ./cmd/kais-tui/... && GOPROXY=off go vet ./...` confirming `>= 80%` coverage and zero flakiness.

### Execution Group 3: Feature Map, Binary Builds, Evals & 2-Commit Ship
- [x] **Step 3.1**: Update `docs/FEATURE-MAP.md` for `kaiscore/pkg/{engine,agent}` and `internal/tui` changes, rebuild `bin/kais` and `bin/kais-cli` (`make build && make build-cli`), and run `make docs-index && make format && make verify && make eval && make audit && make check-bands && make cover`.
- [x] **Step 3.2**: Write `docs/reviews/2026-12-02-phase2b-tui-thinking-redaction-ui-review.md` and create Commit 1 (verified code + updated docs while plan remains `status: in-progress`).
- [x] **Step 3.3**: Tick remaining plan checkboxes, stamp `status: shipped` and `shipped: 4893c3b`, update `docs/plans/00-ROADMAP.md` (`COMPLETED`), `docs/FEATURE-MAP.md`, and review doc, run `make docs-index && make verify && make eval && make audit`, and create docs-only Commit 2.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| Exempting `ThoughtSignature` weakens secret redaction | High | Exempt ONLY the `Part.ThoughtSignature` byte field in `collectInspectableStrings`; `part.Text` (including `Thought: true`), tool args, and tool responses remain strictly scanned by `HasUnredactedSecret` |
| Gemini `StreamingModeSSE` duplicates partial + final text/thoughts | High | Track per-step streamed thought/text accumulators inside `Runtime.Analyze` and emit only unstreamed suffixes on `!ev.Partial` events while keeping non-streaming providers working identically |
| Rounded borders or 2-row header break `80x24` / `40x10` wrapping or `< 100 ms` budget | High | Compute exact inner box dimensions before `lipgloss.Width` border wrapping, clip strictly to `(W, H)`, preserve `O(height)` viewport sampling on 1,000-row tables, and assert bounds under `-race` |

---

## 5. Proof of Correctness & Harness

- [x] **Command**: `make verify && make eval && make audit && make check-bands && make build && make build-cli && make cover` exits code `0`.
- [x] **Unit & Race Tests**: `(cd kaiscore && GOWORK=off go test -count=1 -race -cover ./...)` and `go test -count=5 -race ./internal/tui/... ./cmd/kais-tui/...` pass with zero races or flakes and `>= 80.0%` coverage on `orchestrator`, `internal/tui`, and `cmd/kais-tui`.
- [x] **Live UX & Bug Reproduction Tests**: Multi-turn Gemini `ThoughtSignature` pass-through + SSE thinking/tool streaming tests pass; `bin/kais` compiles cleanly and `bin/kais-cli < 35 MB`.
- [x] **Zero Anti-Shortcuts**: Zero `TODO:`, `FIXME:`, or edits under `reference/k9s/`.
