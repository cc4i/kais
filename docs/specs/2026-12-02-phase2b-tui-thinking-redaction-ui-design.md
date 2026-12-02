---
slug: phase2b-tui-thinking-redaction-ui
kind: spec
status: approved
---

# Spec: Live Thinking Trace, Gemini 3 `ThoughtSignature` Unblocking & Mockup-Grade Bubble Tea v2 UI (`Milestone 003b`)

**Linked Intent**: [`docs/intent/2026-12-02-phase2b-tui-thinking-redaction-ui-intent.md`](../intent/2026-12-02-phase2b-tui-thinking-redaction-ui-intent.md)  
**Author**: @cc4i  
**Date**: 2026-12-02  
**Status**: Approved  

---

## 1. Overview & Scope

- **Summary**: Resolve three production usability blockers discovered on GKE (`gke_multi-gke-ops_asia-southeast1_coda-omni`) with `gemini-3.8-flash`: (1) stop `BeforeModelCallback` from falsely rejecting Gemini 3 opaque base64 `Part.ThoughtSignature` fields as high-entropy secrets and isolate TUI sessions across process restarts with a unique per-launch run ID; (2) enable `ThinkingConfig{IncludeThoughts: true}` and ADK `StreamingModeSSE` with deduplicated `Thought`, `ToolArgs`, `ToolDone`, and `Text` streaming deltas rendered in a live Copilot thinking/tool timeline; and (3) upgrade `internal/tui` visual fidelity across `theme.go`, `views.go`, `overlay.go`, and `model.go` to match `docs/references/kais_tui_mockup.html`.
- **Target Users**: Kubernetes SREs and platform engineers triaging live clusters via `kais` TUI and `kais-cli`.
- **In Scope**:
  - Structural inspection in `kaiscore/pkg/agent/callbacks.go` (`collectInspectableStrings`) scanning `Text`, `Thought`, `FunctionCall.Args`, `FunctionResponse.Response`, `ExecutableCode`, and `CodeExecutionResult` while exempting cryptographic `Part.ThoughtSignature` bytes from `HasUnredactedSecret` and masking `"thoughtSignature"` in `Ctrl-V` capture (`<GEMINI_THOUGHT_SIGNATURE:N bytes>`).
  - Gemini `ThinkingConfig{IncludeThoughts: true}` + ADK `StreamingModeSSE` in `kaiscore/pkg/agent/runtime.go`, deduplicated streaming `StreamDelta` fields (`Thought`, `ToolArgs`, `ToolDone`) and `DeepAnalysisResult.Thoughts` in `kaiscore/pkg/engine/contracts.go`.
  - Unique per-launch `SessionID` run token in `internal/tui/model.go` (`tui-<ctx>-<runID>-<seq>`).
  - Mockup-grade visual redesign in `internal/tui/`: 2-row header ribbon + Orchestrator/ViewStack bar, focus-highlighted rounded split panes, priority-weighted table column sizing + semantic cell coloring + `▌` row cursor, KPI card grid + `█░` progress bars (`PerformanceCanvasView`), tree DAG (`TopologyGraphView`), bordered signature table (`LogAnomalyView`), RBAC/PDB card split (`DiffConfirmationView`), styled User/Thinking+Tools/Copilot/Error feed cards, high-contrast framed composer box + `[ Dispatch ↵ ]`, pill ActionChips, and unified footer.
- **Out of Scope**: Proactive async System 1 background enrichment and `:dash` views (Milestone `004`), live HITL writes (Milestone `005`), remote tunnels (Milestone `006`), or any edits under `reference/k9s/`.

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: Unblock Multi-Turn Gemini 3 Tool Calling & Isolate Restarts
**As an** SRE asking Copilot questions backed by `gemini-3.8-flash`  
**I want** Gemini 3 opaque `ThoughtSignature` bytes to pass through ADK session history without triggering false-positive secret blocks and restarts to open fresh sessions  
**So that** follow-up queries after tool calls succeed reliably.

#### Scenario 1.1: Opaque `ThoughtSignature` passes `BeforeModelCallback` while real secrets remain blocked
```gherkin
Given an ADK turn history containing a model Part with opaque base64 ThoughtSignature (>= 200 chars, mixed case/digits) alongside FunctionCall and FunctionResponse parts
When BeforeModelCallback runs prior to the next LLM GenerateContent request
Then BeforeModelCallback preserves the original Part.ThoughtSignature unchanged on req.Contents for Gemini API verification
And HasUnredactedSecret scans Text, Thought text, FunctionCall.Args, FunctionResponse.Response, ExecutableCode.Code, and CodeExecutionResult.Output (exempting ThoughtSignature)
And the model request is permitted cleanly without returning "before-model safety gate blocked outbound request containing unredacted secret"
When the same request contains an unredacted high-entropy token or credential inside Part.Thought text or FunctionCall.Args
Then scrubContentInPlace scrubs it and BeforeModelCallback still blocks if any inspectable field fails HasUnredactedSecret
```

#### Scenario 1.2: `Ctrl-V` masks `thoughtSignature` readability & TUI restarts start fresh sessions
```gherkin
Given a captured outbound req.Contents payload containing a base64 "thoughtSignature" field
When BeforeModelCallback saves LastOutboundPayload for Ctrl-V inspection
Then Ctrl-V displays "<GEMINI_THOUGHT_SIGNATURE:N bytes>" in place of raw base64 noise while preserving req.Contents verbatim for the model
When an operator restarts the kais TUI binary against the same cluster context
Then Model generates a unique per-launch runID suffix in SessionID ("tui-<ctx>-<runID>-<seq>") so poisoned historical JSONL files from prior crashes never block the new session
```

---

### Story 2: Live Thinking Process & Tool Execution Timeline in Conversation
**As an** operator troubleshooting a Kubernetes incident  
**I want to** see Copilot's live reasoning steps and tool calls as they execute  
**So that** I can track progress and verify which cluster tools informed the answer.

#### Scenario 2.1: Gemini SSE streams deduplicated thoughts, tool steps, and answer text
```gherkin
Given a configured Gemini System 2 profile ("gemini-3.8-flash")
When Runtime.Analyze runs with StreamingModeSSE and ThinkingConfig{IncludeThoughts: true}
Then incremental partial thought chunks emit StreamDelta{Thought: scrubbedThought} and final aggregated events do NOT duplicate text or thoughts already emitted during partial chunks
And FunctionCall parts emit StreamDelta{ToolName, ToolArgs: scrubbedCompactSummary} while FunctionResponse parts emit StreamDelta{ToolName, ToolDone: true}
And DeepAnalysisResult.Thoughts records the complete scrubbed reasoning trace alongside Narrative
```

#### Scenario 2.2: Copilot pane renders live & completed thinking + tool trace cleanly
```gherkin
Given an active AI turn in the Copilot drawer receiving Thought, ToolName/ToolArgs/ToolDone, and Text deltas
When Model.Update processes each delta and finalizes aiDoneMsg
Then the live transcript displays a formatted Thinking trace section and tool progress markers ("▸ tool(args)" transitioning to "✓ tool") above streamed answer text
And the completed turn retains a concise scrubbed Thinking/Tool summary header above the Glamour-rendered Markdown answer within bounded viewport scrolling
```

---

### Story 3: Mockup-Grade Bubble Tea v2 Visual Polish
**As an** SRE comparing the terminal UI to the design specification  
**I want** clear panel framing, readable tables without mangled headers, semantic status colors, and a visible high-contrast chat composer matching `docs/references/kais_tui_mockup.html`  
**So that** cluster faults and AI insights stand out at a glance at any terminal size (`>= 80x24`).

#### Scenario 3.1: 2-Row header ribbon, rounded split panes, priority table columns, and visible composer
```gherkin
Given a terminal viewport of 120x36 with a 168-pod table containing READY ("1/1", "0/1"), STATUS ("Running", "Completed", "Pending", "CrashLoopBackOff"), RESTARTS, NAME, and NODE columns
When Model.View() renders the split layout
Then Row 1 displays the [ KAIS ] badge, cluster context, ns, sel, mode, redaction, S1, and S2 pills (retaining "ctx:", "ns:", "mode:", "S1:", "S2:" tokens and configurable TitleFg styling)
And Row 2 displays the Orchestrator tier badge and live ViewStack breadcrumb strip ("<pods> › ...")
And the left canvas and right Copilot drawer render inside rounded borders ("╭─╮│╰─╯") highlighting the focused pane with BorderFocus
And READY, STATUS, and RESTARTS headers/values render untruncated ("READY", "STATUS", "RESTARTS") with per-cell semantic colors (Running green, Completed cyan, Pending amber, faults red bold, NAMESPACE/NODE muted) and a left "▌" selection accent
And the Copilot composer renders inside a visible bordered card with readable placeholder text and a "[ Dispatch ↵ ]" action bar
```

#### Scenario 3.2: Upgraded Performance, Topology, LogAnomaly, Diff views & safety invariants
```gherkin
Given PerformanceCanvasView, TopologyGraphView, LogAnomalyView, or DiffConfirmationView at 80x24 or 120x36 (plus 0x0 and 40x10 resilience)
When Model.View() renders
Then PerformanceCanvasView displays 4 bordered KPI cards and block progress bars ("█"/"░"), TopologyGraphView displays tree connectors ("●"/"├──"/"└──"), and DiffConfirmationView displays side-by-side policy/blast-radius panels above the colored diff
And every output maintains AltScreen=true, StripNonSGR (zero non-SGR/OSC 8/C1/DEL bytes), lipgloss.Width(line) <= W (W >= 80), len(lines) <= H, and < 100 ms redraw on 1,000-row tables
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram

```mermaid
flowchart TB
  TUI["internal/tui (2-Row Header Ribbon, Framed Canvas/Copilot, Thinking/Tool Cards, Styled Composer)"] -->|"Dispatch + StreamDelta{Thought,Text,ToolName,ToolArgs,ToolDone}"| ORCH["kaiscore/pkg/orchestrator"]
  ORCH -->|"DeepAgent.Analyze"| AGT["kaiscore/pkg/agent (StreamingModeSSE + IncludeThoughts)"]
  AGT -->|"collectInspectableStrings (skip ThoughtSignature)"| RED["kaiscore/pkg/redact (Scrubber + HasUnredactedSecret)"]
  AGT -->|"Summary mask thoughtSignature -> Ctrl-V"| ENG["kaiscore/pkg/engine (StreamDelta + DeepAnalysisResult.Thoughts)"]
```

### 3.2 Sequence Diagrams

```mermaid
sequenceDiagram
  autonumber
  actor SRE
  participant TUI as Bubble Tea Model
  participant Agent as ADK Runtime (Gemini 3)
  participant Guard as CallbackGuard
  participant Gemini as Gemini 3 API

  SRE->>TUI: Submit "show me all pods under chaos-lab"
  TUI->>Agent: Analyze(req, SessionID="tui-ctx-runID-1", onDelta)
  Agent->>Guard: BeforeModelCallback(turn 1)
  Guard->>Guard: collectInspectableStrings (skip ThoughtSignature), mask Ctrl-V summary
  Agent->>Gemini: GenerateContent(IncludeThoughts=true, StreamingModeSSE)
  loop SSE Partial Chunks
    Gemini-->>Agent: Part{Thought:true, Text:"Checking chaos-lab pods..."}
    Agent-->>TUI: StreamDelta{Thought: scrubbed}
  end
  Gemini-->>Agent: FunctionCall{list_resources} + ThoughtSignature
  Agent-->>TUI: StreamDelta{ToolName:"list_resources", ToolArgs:"ns=chaos-lab"}
  Agent-->>Agent: Execute list_resources -> FunctionResponse
  Agent-->>TUI: StreamDelta{ToolName:"list_resources", ToolDone:true}
  Agent->>Guard: BeforeModelCallback(turn 2 w/ ThoughtSignature in history)
  Guard-->>Agent: Pass (ThoughtSignature preserved for API, excluded from secret block)
  Gemini-->>Agent: Final SSE answer chunks (deduplicated)
  Agent-->>TUI: StreamDelta{Text: ...} + ViewSpec (CapturedView) + Thoughts
  TUI-->>SRE: Render Thinking/Tool trace card + Markdown answer + updated Pods canvas
```

### 3.3 Interface Contracts
- `kaiscore/pkg/engine/contracts.go`:
  - `StreamDelta`: `Thought string`, `Text string`, `ToolName string`, `ToolArgs string`, `ToolDone bool`, `Done bool`.
  - `DeepAnalysisResult`: add `Thoughts string \`json:"thoughts,omitempty"\``.
- `kaiscore/pkg/agent/callbacks.go`:
  - `collectInspectableStrings(contents []*genai.Content) []string`: inspects `part.Text` (including `part.Thought == true`), `part.FunctionCall.Args`, `part.FunctionResponse.Response`, `part.ExecutableCode.Code`, and `part.CodeExecutionResult.Output`.
  - `maskThoughtSignaturesForInspector(rawJSON string) string`: rewrites `"thoughtSignature":"..."` into `"thoughtSignature":"<GEMINI_THOUGHT_SIGNATURE:N bytes>"` solely in `lastOutboundPayload` (never mutating `req.Contents`).
- `kaiscore/pkg/agent/runtime.go`:
  - Set `GenerateContentConfig: &genai.GenerateContentConfig{ThinkingConfig: &genai.ThinkingConfig{IncludeThoughts: true}}` when `profile.Provider == engine.ProviderGemini`.
  - Set `StreamingMode: adkagent.StreamingModeSSE` in `RunConfig` with incremental partial-vs-final deduplication.
- `internal/tui/`:
  - `Theme`: additive tokens (`MutedFg`, `SurfaceBg`, `CardBg`, `SelectedBg`, `CyanAccent`) initialized in `DefaultTheme()` with zero breakage to existing `k9s` skin fields.
  - `Model`: unique `runID` field seeded per `NewModel`, `streamingThoughts`, `streamToolSteps`, and mockup-faithful layout in `views.go` + `model.go`.

---

## 4. Policy, Security & Quality Constraints

- [ ] **No Secret Egress Weakening**: Real secrets in text, thoughts, tool args, or tool responses still trip `BeforeModelCallback`; only opaque `Part.ThoughtSignature` is exempted from entropy blocking.
- [ ] **All 3 Firewall Rules & Boundaries Preserved**: Zero new dependencies in `kaiscore/go.mod`; `internal/tui` imports zero `pkg/agent` or `pkg/k8s`.
- [ ] **Terminal & Performance Guarantees**: Zero non-SGR escapes, `StripNonSGR`, `lipgloss.Width <= W` (`W >= 80`), `len(lines) <= H`, and `< 100 ms` 1,000-row table redraw.

---

## 5. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] Reviewed & approved directly by @cc4i on 2026-12-02
- **Sign-off**: [x] Approved by @cc4i on 2026-12-02
- **Ready for Stage 3 (Build)**: `docs/plans/2026-12-02-phase2b-tui-thinking-redaction-ui-phase-1.md`
