---
slug: phase2b-tui-thinking-redaction-ui
kind: intent
status: accepted
---

# Intent: Live Thinking Trace, Gemini 3 `ThoughtSignature` Unblocking & Mockup-Grade Bubble Tea v2 UI (`Milestone 003b`)

**Author**: @cc4i  
**Date**: 2026-12-02  
**Status**: Accepted  
**Target Milestone**: v0.2-generative-tui-and-sre (`003b` — Phase 2b Polish & Unblock before Milestone `004`)  

---

## 1. Problem Statement

Live cluster validation against GKE (`gke_multi-gke-ops_asia-southeast1_coda-omni`) with `gemini-3.8-flash` revealed three high-impact usability and correctness gaps in Milestone `003`:

- **Current State (Blocker 1 — All Follow-Up Copilot Prompts Blocked)**: Every conversational `ask` turn invoking a tool (e.g., `list_kube_contexts`) receives a Gemini 3 model response containing an opaque base64 `Part.ThoughtSignature`. `CallbackGuard.BeforeModelCallback` serializes all of `req.Contents` and feeds every JSON string leaf—including `thoughtSignature`—into `Scrubber.HasUnredactedSecret`, triggering false-positive `<REDACTED:HIGH_ENTROPY>` blocks (`before-model safety gate blocked outbound request containing unredacted secret`). Worse, predictable per-cluster `SessionID` (`tui-<ctx>-1`) reloads the poisoned JSONL session across `kais` restarts, blocking even simple greetings (`"hi"`).
- **Current State (Gap 2 — Invisible Thinking Process & Tool Timeline)**: `Runtime.Analyze` configures neither Gemini `ThinkingConfig{IncludeThoughts: true}` nor ADK `StreamingModeSSE` and drops `part.Thought` chunks. Operators see no live reasoning steps or tool progress during multi-step cluster investigations.
- **Current State (Gap 3 — TUI Visual Fidelity Far Below Design Mockup)**: The live Bubble Tea v2 shell renders unframed dark panes separated by a bare `│`, clipped single-line header (`Copil...`), uniform bright-yellow status rows, truncated headers (`REA..`, `RESTA..`) caused by greedy `NODE` width, invisible dark placeholder text inside an unbordered composer (`█sk`), and plain text next-step lines instead of the bordered panes, KPI cards, semantic colors, and styled composer shown in `docs/references/kais_tui_mockup.html`.
- **Impact & Urgency**: Conversational Copilot mode is unusable with Gemini 3 tool calling, and poor visual hierarchy degrades incident triage speed under real cluster scale (168+ pods).

---

## 2. Proposed Outcome

- Unblock Gemini 3 multi-turn tool calling and restarts: inspect only meaningful user/model/tool text fields in `BeforeModelCallback` (exempting opaque `Part.ThoughtSignature` from `HasUnredactedSecret` while summarizing it cleanly in `Ctrl-V`), and salt TUI `SessionID` per process launch so fresh runs start with a clean session.
- Surface live thinking process & tool timeline during conversations: enable `IncludeThoughts: true` and `StreamingModeSSE` in `kaiscore/pkg/agent`, stream deduplicated thought/tool/text deltas through `engine.StreamDelta`, and render structured live/completed Thinking + Tool Trace blocks above the Copilot Markdown response.
- Upgrade `internal/tui` to mockup-grade Bubble Tea v2 visual quality (`docs/references/kais_tui_mockup.html`): 2-row header ribbon + ViewStack breadcrumb bar, rounded focus-highlighted split panes, priority-aware column widths (`READY`/`STATUS`/`RESTARTS` preserved cleanly) with semantic cell coloring + `▌` row selection, KPI cards & `█░` signal bars on `PerformanceCanvasView`, tree-connector DAG on `TopologyGraphView`, styled Copilot chat cards + high-contrast framed multi-line composer with `[ Dispatch ↵ ]`, bordered `[1..4]` `ActionChip` pills, and a unified status footer.

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Kubernetes SREs and platform engineers operating GKE / Kubernetes clusters via `kais` TUI (`cmd/kais-tui`) and `kais-cli`.
- **Affected Systems / Services**: `kaiscore/pkg/{engine,agent}`, `internal/tui/`, and `docs/FEATURE-MAP.md`.
- **External AI Providers**: Google Gemini 3 (`gemini-3.8-flash`, `gemini-3.5-flash-lite`, `gemini-3.1-pro-preview`), Anthropic (`claude-opus-5`), and OpenAI-compatible local endpoints (`gemma-4-26b-a4b-it`).

---

## 4. Constraints & Boundaries

- **Security & Privacy**: `HasUnredactedSecret` MUST continue blocking real secrets in user prompts, `part.Text`, `part.Thought == true` text, `FunctionCall.Args`, `FunctionResponse.Response`, `ExecutableCode`, and `CodeExecutionResult`. Only opaque cryptographic `Part.ThoughtSignature` bytes are exempt from high-entropy rejection, and `Ctrl-V` replaces long signature base64 strings with `<GEMINI_THOUGHT_SIGNATURE:N bytes>` without mutating the request sent to ADK/Gemini.
- **Architectural Firewalls**: All 3 `depguard` rules plus `tui_boundary` and `cmd_boundary` remain strictly intact; `kaiscore/go.mod` adds zero TUI dependencies; `internal/tui` renders `ViewSpec` / `StreamDelta` only without importing `pkg/agent` or `pkg/k8s`.
- **Performance & Terminal Safety**: `AltScreen=true`, SGR-only ANSI output (`StripNonSGR`, `Sanitize*`), strict `width`/`height` clamping (`>= 80` cols guaranteed, zero panics down to `0x0`), custom `k9s` skin compatibility, and `< 100 ms` 1,000-row full-frame redraw budget remain mandatory.
- **Out of Scope**: Proactive async System 1 Tier-0 enrichment and `:dash {sre,compute,topo,net}` views (Milestone `004`), live HITL writes (Milestone `005`), and remote SSH/exec tunnels (Milestone `006`).

---

## 5. Open Questions & Assumptions

1. Assume ADK-Go v2 `StreamingModeSSE` delivers `Partial: true` incremental `model.LLMResponse` chunks followed by one non-partial aggregated response per model turn; `Runtime.Analyze` must deduplicate incremental text and thoughts against the final non-partial event so no chunk renders twice.
2. Assume `lipgloss/v2` box/border helpers remain sub-100 ms on 1,000-row tables because `renderDynamicTable` only formats visible viewport rows (`O(height)`).

---

## 6. Approval & Handover
- **Product Owner Review**: [x] Accepted from direct user incident report & UI feedback on 2026-12-02
- **Ready for Stage 2 (Design)**: `docs/specs/2026-12-02-phase2b-tui-thinking-redaction-ui-design.md`
