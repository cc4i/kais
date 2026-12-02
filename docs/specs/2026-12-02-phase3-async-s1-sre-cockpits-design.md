---
slug: phase3-async-s1-sre-cockpits
kind: spec
status: approved
---

# Spec: Proactive System-1 Async Enrichment & 4 Built-In SRE Cockpits (`:dash`) (`Milestone 004`)

**Linked Intent**: [`docs/intent/2026-12-02-phase3-async-s1-sre-cockpits-intent.md`](../intent/2026-12-02-phase3-async-s1-sre-cockpits-intent.md)  
**Author**: @cc4i  
**Date**: 2026-12-02  
**Status**: Approved  

---

## 1. Overview & Scope

- **Summary**: Implement Milestone `004` (Phase 3) across `kaiscore`, `kais-cli`, `internal/tui`, and `cmd/kais-tui`: (1) add non-blocking System-1 (`gemini-decision-1`) async anomaly & `[1..4]` chip enrichment layered onto Tier-0 shortcut/CLI views whenever `cfg.AI.AsyncEnrichment` is enabled; and (2) deliver the 4 built-in K8s-native SRE cockpits (`:dash sre`, `:dash compute`, `:dash topo`, `:dash net`) driven by `pkg/signals`, `pkg/health`, and `pkg/graph` over additive `ViewSpec.Cockpit` metadata.
- **Target Users**: Kubernetes SREs, on-call incident responders, and platform engineers running `kais` TUI or headless `kais-cli`.
- **In Scope**:
  - `kaiscore/pkg/engine`: `CockpitKPI`, `CockpitSummary`, optional `ViewSpec.Cockpit`, `EnrichmentResult`, and 4 cockpit view formatters (`FormatDashSREView`, `FormatDashComputeView`, `FormatDashTopoView`, `FormatDashNetView`).
  - `kaiscore/pkg/health`: Named analyzer subset execution `(*Runner).RunAnalyzers(ctx, ns, names...)`.
  - `kaiscore/pkg/signals`: Namespace workload compute aggregator `(*Collector).AnalyzeNamespaceCompute(ctx, ns)` (CFS throttle %, memory headroom %, OOM kills, HPA saturation %, PDB headroom, sorted worst-first).
  - `kaiscore/pkg/graph`: `NetworkPolicy -> Pod` (`allows-traffic`/`default-deny-ingress`/`default-deny-egress`) & Gateway API `HTTPRoute -> Service` (`routes-to`) edges, targetless namespace/cluster DAG summary `(*Graph).Overview(ns)`, and filtered L7/L4/NetPol subgraph `(*Graph).NetworkOverview(ns)`.
  - `kaiscore/pkg/agent`: Candidate chip ID/command wiring and redacted cockpit summary counters in `DecisionRouter.Route`.
  - `kaiscore/pkg/orchestrator`: Tier-0 `:dash [sre|compute|topo|net]` routing + `(*Orchestrator).EnrichView(ctx, view)`.
  - `kaiscore/cmd/kais-cli`: `kais-cli dash [sre|compute|topo|net]` (`-n`, `--format`, `--bottom-up`).
  - `internal/tui` + `cmd/kais-tui`: Non-blocking 3rd async enrichment lane (`tier0` / `ai` / `enrich`), stale-token & context-switch drop guards, responsive 2D Unicode box-and-wire layered graph (`renderLayeredGraphDiagram` with interactive node cursor + 5s live `:dash` refresh ticker pauseable via `p`), 4-card `ViewSpec.Cockpit` KPI strip in canvas rendering, S1 triage banner, `Options.AsyncEnrichment` / `Options.AutoRefreshInterval` wiring, `⎈ KAIS` header badge + compact geometric `KAIS` wordmark card (`renderKaisLogo`), and complete `"Copilot"` -> `"Kopilot"` branding rename (`"Kopilot streaming..."`, `"▌ Kopilot · streaming"`, `"▌ Kopilot"`, `"Ask Kopilot"`, `"Ctrl-T:Kopilot"`, Help section `"Kopilot"`).
- **Out of Scope**:
  - Live cluster write/HITL remediation workflows (`RequireConfirmation`, `DiffConfirmationView` mutations), `kais undo` UX expansion, and MCP client integration (Milestone `005`).
  - Private SSH/IAP/SSM/Tailscale transport, native exec/ephemeral debug containers, and auto-reconnecting port-forward (Milestone `006`).
  - Cut v1 items (`:dash fleet`, `:dash storage`, `:dash sec`, `:dash cap`, `kaisd`, SQLite, edits to `reference/k9s/`).

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: Non-Blocking System-1 Async Enrichment on Tier-0 Views
**As an** SRE navigating cluster views (`:po`, `:deploy`, `:no`, `:dash sre`)  
**I want** non-blocking background System-1 enrichment to highlight critical anomalies and surface context-aware `[1..4]` action chips without stalling keyboard navigation  
**So that** Tier-0 views load instantaneously while relevant follow-up diagnostics appear automatically.

#### Scenario 1.1: Happy Path with `gemini-decision-1` Async Enrichment & Zero Tier-0 Stall
```gherkin
Given cfg.AI.AsyncEnrichment is true and DecisionRouter is configured with gemini-decision-1
When the operator dispatches a Tier-0 command such as ":po" or ":dash sre"
Then RenderCanvas displays the local Tier-0 ViewSpec immediately without waiting on any LLM round-trip
And the TUI launches a background EnrichView request on the dedicated enrich lane bound to the active view generation and cluster context
When DecisionRouter.Route returns calibrated ActionChips and anomaly triage state
Then the active view updates its [1..4] ActionChips and triage banner non-destructively without pushing onto ViewHistory or resetting cursor/scrollOffset
```

#### Scenario 1.2: Stale Result Isolation, `AsyncEnrichment=false`, and `Ctrl-V` Payload Isolation
```gherkin
Given an in-flight async EnrichView call for view generation V1 on context "dev-gke"
When the operator navigates to view V2, switches cluster context via ":ctx prod-gke", or presses Ctrl-C before V1 enrichment completes
Then V1 enrichment is cancelled and any late response from V1 is silently dropped without overwriting V2 chips, triage banner, or LastPayload
When cfg.AI.AsyncEnrichment is false
Then the TUI dispatches zero EnrichView calls on Tier-0 transitions
When DecisionRouter.Mode() is "unavailable" or DecisionRouter returns ErrDecisionUnavailable (--airgapped or offline)
Then EnrichView falls back deterministically using local ViewSpec health, performance, log, and severity signals (zero regex NLP on user queries) without touching an active System-2 Ctrl-V payload
```

---

### Story 2: `:dash sre` and `:dash net` Built-In Cockpits
**As an** SRE triaging cluster-wide reliability or networking incidents  
**I want** `:dash sre` and `:dash net` cockpits aggregating health analyzers, correlated incidents, ingress/endpoints, network policies, and TLS certificate expiry  
**So that** I can inspect service/TLS/incident posture in one screen with RBAC and missing-API safety.

#### Scenario 2.1: `:dash sre` Happy Path & RBAC/API Graceful Degradation
```gherkin
Given a cluster containing failing pods, OOM events, correlated incidents, or degraded nodes in namespace "payments" (or all namespaces)
When the operator runs ":dash sre" (TUI) or "kais-cli dash sre -n payments" (CLI)
Then Orchestrator returns a ViewSpec with 4 CockPitKPI cards (Score, Critical/Warning count, Incidents, Impacted Pods), prioritized findings/incident rows, and bounded [1..4] ActionChips (e.g., ":dash compute", ":dash net", "upgrade-check")
When RBAC CanI denies listing a resource or an optional API such as Gateway API HTTPRoute is absent
Then analyzers report skipped-rbac or skipped-api cleanly in ViewSpec.Cockpit and Health.Analyzers without failing the cockpit render
```

#### Scenario 2.2: `:dash net` Isolation & Zero Private-Key Exposure
```gherkin
Given Services with zero ready EndpointSlices, dangling Ingress/HTTPRoute backends, NetworkPolicy default-deny conflicts, and kubernetes.io/tls Secrets containing both tls.crt and tls.key
When the operator runs ":dash net" or "kais-cli dash net"
Then Orchestrator executes only network/TLS analyzers ("networking_policy", "tls_cert_expiry") alongside ingress/service topology checks
And tls.key material is never read, stored in ViewSpec, or transmitted in any LastPayload or cockpit output
```

---

### Story 3: `:dash compute` and `:dash topo` Built-In Cockpits
**As an** SRE diagnosing CPU throttling, memory saturation, OOM storms, or dependency blast radius  
**I want** `:dash compute` and `:dash topo` cockpits built on `pkg/signals` and `pkg/graph`  
**So that** throttled or OOM-prone workloads surface sorted worst-first and dependency topology works both cluster-wide and per-target.

#### Scenario 3.1: `:dash compute` Worst-First Metrics & Metrics-Server Fallback
```gherkin
Given multiple workloads in a namespace with varying CFS throttle percentages, working-set memory headroom, 24h OOM counts, HPA saturation, and PDB disruptions allowed
When the operator runs ":dash compute" or "kais-cli dash compute"
Then Orchestrator renders DynamicTableView columns "WORKLOAD", "CFS_THROTTLE%", "MEM_HEADROOM%", "OOM_24H", "HPA_SAT%", "PDB" sorted worst-first by severity and CFS/OOM risk alongside 4 CockpitKPI cards
When MetricsSnapshot.Available is false
Then DegradedSources notes metrics-server unavailability while lifecycle OOM counts, exit codes, HPA, and PDB telemetry still populate cleanly
```

#### Scenario 3.2: `:dash topo` Overview vs Targeted DAG & Invalid Sub-Command Rejection
```gherkin
Given a cluster topology graph with broken edges, missing ConfigMaps/Services, zero-endpoint Services, and PDB blockers
When the operator runs ":dash topo" with no explicit target
Then Graph.Overview(ns) produces a ViewTopologyGraph summarizing root/critical components, edges, and PDB blockers
When the operator runs ":dash topo <target>" (with optional "--bottom-up" or TUI "t" direction toggle)
Then Orchestrator builds TopDown or BottomUp blast-radius traversal for the resolved target
When an operator supplies an unknown dashboard name such as ":dash unknown"
Then Orchestrator returns a clear validation error naming supported cockpits (sre, compute, topo, net)
```

---

### Story 4: Headless CLI Parity & TUI Visual/Performance Contracts
**As an** operator automating reports or viewing live dashboards in 80x24+ terminals  
**I want** `kais-cli dash` formatting (`table`, `json`, `md`) and TUI cockpit KPI cards  
**So that** automation outputs stay structured and TUI frames remain fast, bounded, and SGR-clean.

#### Scenario 4.1: `kais-cli dash` & TUI Cockpit Rendering Invariants
```gherkin
Given any of the 4 cockpits at terminal viewports 0x0, 40x10, 80x24, 100x24, or 120x36 (or CLI "--format json|table|md")
When View() renders the canvas and enrichment banner or CLI formats stdout
Then TUI maintains AltScreen=true, StripNonSGR (zero non-SGR/OSC 8/C1/DEL bytes), lipgloss.Width(line) <= W (W >= 80), len(lines) <= H, and < 100 ms full redraw on 1,000-row tables
And kais-cli compiles standalone with GOWORK=off under the 35 MB size budget
```

---

### Story 5: `KAIS` Logo/Badge & `Kopilot` Branding Parity
**As a** `kais` user launching the terminal interface  
**I want** a distinctive `⎈ KAIS` emblem/logo and unambiguous `Kopilot` assistant naming  
**So that** the product brand is immediately recognizable and never confused with Microsoft Copilot.

#### Scenario 5.1: `⎈ KAIS` Header Badge & Geometric `KAIS` Wordmark
```gherkin
Given the TUI is initialized at any terminal size (>= 80x24) with DefaultTheme or a custom k9s skin (e.g. TitleFg "#ff00aa")
When Model.View() renders the header ribbon, empty Kopilot welcome state, empty canvas splash, or "?" Help overlay
Then the top header displays the styled "⎈ KAIS" emblem/badge retaining configurable TitleFg/TitleBg SGR attributes (e.g. "255;0;170" for "#ff00aa")
And the empty canvas splash, empty Kopilot welcome pane, and "?" Help header render a crisp multi-line geometric KAIS logo block within pane width
And every logo line passes StripNonSGR, lipgloss.Width(line) <= W, and len(lines) <= H cleanly
```

#### Scenario 5.2: Complete `Kopilot` Rename (Zero `Copilot` Leakage)
```gherkin
Given an idle, streaming, completed, cancelled, or error assistant turn, plus Help ("?") and Payload ("Ctrl-V") overlays
When Model.View(), RenderHelpOverlay, RenderPayloadOverlay, or RenderCanvas(nil) renders output
Then streaming status and transcript banners use "Kopilot streaming..." and "▌ Kopilot · streaming"
And drawer hints, composer chrome, Help section title, and ready prompt use "Ctrl-T:Kopilot", "Ask Kopilot", "▌ Kopilot", and "Kopilot"
And case-insensitive search for "copilot" across rendered plain text returns zero matches
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram

```mermaid
flowchart TB
  TUI["internal/tui (3 Async Lanes: tier0 / ai / enrich + Cockpit KPI Cards)"] -->|"Dispatch(:dash *) & EnrichView(SafeProjection)"| ORCH["kaiscore/pkg/orchestrator"]
  CLI["kaiscore/cmd/kais-cli (dash sre|compute|topo|net)"] -->|"Dispatch(:dash *)"| ORCH
  ORCH -->|"Run / RunAnalyzers"| HLT["kaiscore/pkg/health (13 Analyzers + Correlator)"]
  ORCH -->|"AnalyzeNamespaceCompute / AnalyzeWorkload"| SIG["kaiscore/pkg/signals (CFS / Mem / HPA / PDB / Logs)"]
  ORCH -->|"Build / Overview / TopDown / BottomUp"| GRP["kaiscore/pkg/graph (BlastRadiusGraph)"]
  ORCH -->|"Optional S1 Prefill (SafeProjection)"| S1["kaiscore/pkg/agent/decision.go (gemini-decision-1)"]
  S1 -->|"ErrDecisionUnavailable / offline fallback"| ORCH
  ORCH -->|"ViewSpec + CockpitSummary + EnrichmentResult"| ENG["kaiscore/pkg/engine (Pure-Domain Types & Formatters)"]
```

### 3.2 Sequence Diagrams

```mermaid
sequenceDiagram
  autonumber
  actor SRE
  participant TUI as Bubble Tea Model (3-Lane)
  participant Orch as Orchestrator
  participant S1 as DecisionRouter (System 1)

  SRE->>TUI: Press ':po' or ':dash sre'
  TUI->>Orch: Dispatch(tier0Ctx, ActionCLI)
  Orch-->>TUI: ViewSpec (TierLocalFast, 0ms local data)
  TUI-->>SRE: Render Canvas immediately + start enrichReqID (if AsyncEnrichment)
  TUI->>Orch: EnrichView(enrichCtx, viewSnapshot)
  Orch->>S1: Route(SafeProjection WorkspaceState + ViewSummary + CandidateChips)
  alt S1 succeeds before navigation/cancel
    S1-->>Orch: DecisionResult (ViewKind, EscalateScore, Chips[1..4], Summary)
    Orch-->>TUI: EnrichmentResult (System1Fast)
    TUI-->>SRE: Merge [1..4] Chips & Triage Banner (viewGen matches)
  else View changes / Ctrl-C / S1 offline
    S1-->>Orch: ErrDecisionUnavailable or context.Canceled
    Orch-->>TUI: Deterministic Tier-0 signal chips (or drop if cancelled/stale)
  end
```

```mermaid
sequenceDiagram
  autonumber
  actor SRE
  participant Orch as Orchestrator (:dash compute / :dash net)
  participant Sig as pkg/signals
  participant Hlt as pkg/health
  participant Grp as pkg/graph

  SRE->>Orch: Dispatch(":dash compute" or ":dash net")
  alt :dash compute
    Orch->>Sig: AnalyzeNamespaceCompute(ctx, ns)
    Sig-->>Orch: WorkloadComputeRows + DegradedSources
    Orch-->>SRE: ViewDynamicTable + 4 CockpitKPIs + [1..4] ActionChips
  else :dash net
    par Networking Analyzers & Graph
      Orch->>Hlt: RunAnalyzers(ctx, ns, "networking_policy", "tls_cert_expiry")
      Orch->>Grp: Build(ctx, ns)
    end
    Hlt-->>Orch: Network/TLS Findings (no tls.key read)
    Grp-->>Orch: Zero-Endpoint Services & Broken Edges
    Orch-->>SRE: ViewDynamicTable + 4 CockpitKPIs + [1..4] ActionChips
  end
```

### 3.3 Interface Contracts

- `kaiscore/pkg/engine/contracts.go`:
  - `CockpitKPI`: `Label string`, `Value string`, `Detail string`, `Severity Severity` (`json:"..."`).
  - `CockpitSummary`: `Kind string` (`sre | compute | topo | net`), `KPIs []CockpitKPI`, `Banner string`, `DegradedSources []string`.
  - `EnrichmentResult`: `ClusterContext string`, `ViewTitle string`, `ViewKind ViewKind`, `Banner string`, `Severity Severity`, `EscalateScore float64`, `Chips []ActionChip`, `RouterMode string`, `SourceTier RoutingTier`.
  - `ViewSpec`: add additive field `Cockpit *CockpitSummary \`json:"cockpit,omitempty"\`` (preserving all 5 `ViewKind`s).
- `kaiscore/pkg/engine/views.go`:
  - Add `FormatDashSREView(rep *HealthReport, podCount int, routerMode string) *ViewSpec`
  - Add `FormatDashComputeView(ns string, rows []TableRow, kpis []CockpitKPI, degraded []string, routerMode string) *ViewSpec`
  - Add `FormatDashTopoView(bv *BlastRadiusView, routerMode string) *ViewSpec`
  - Add `FormatDashNetView(rep *HealthReport, bv *BlastRadiusView, routerMode string) *ViewSpec`
- `kaiscore/pkg/health/runner.go`:
  - Add `func (r *Runner) RunAnalyzers(ctx context.Context, ns string, names ...string) (*engine.HealthReport, error)` retaining RBAC `CanI` and API `PreferredGVR` isolation plus `Correlate` & `ComputeScore`.
- `kaiscore/pkg/signals/compute.go`:
  - Add `WorkloadComputeRow` (`Target engine.ResourceRef`, `CFSThrottlePct float64`, `MemoryHeadroomPct float64`, `OOMCount24h int`, `HPACurrent int32`, `HPAMax int32`, `HPASaturationPct float64`, `HasPDB bool`, `PDBDisruptionsAllowed int32`, `Severity engine.Severity`), `ComputeCockpitReport` (`Namespace string`, `Rows []WorkloadComputeRow`, `AvgCFSThrottlePct float64`, `MinMemoryHeadroomPct float64`, `TotalOOM24h int`, `MaxHPASaturationPct float64`, `DegradedSources []string`), and `func (c *Collector) AnalyzeNamespaceCompute(ctx context.Context, ns string) (*ComputeCockpitReport, error)`.
- `kaiscore/pkg/graph/builder.go`:
  - List `engine.GVRNetworkPolicies` and `engine.GVRHTTPRoutes` safely (degrading cleanly when optional APIs are absent) to emit `HTTPRoute -> Service` (`routes-to`) and `NetworkPolicy -> Pod` (`allows-traffic`/`default-deny-ingress`/`default-deny-egress`) edges.
  - Add `func (g *Graph) Overview(ns string) *engine.BlastRadiusView` selecting the highest-impact root (prioritizing nodes with `ZeroEndpoints`, `Missing`, `PDBBlockers`, or highest edge degree) or an empty synthetic root when a cluster has zero workloads.
  - Add `func (g *Graph) NetworkOverview(ns string) *engine.BlastRadiusView` returning a deterministic L7/L4/NetPol/Pod reachability subgraph for `:dash net`.
- `kaiscore/pkg/agent/decision.go`:
  - Add optional redacted summary metadata (`ViewKind`, sanitized issue counts, `CandidateChips`) to `decisionWireRequest` so System-1 scores live Tier-0 snapshots cleanly with zero secret/PII leakage.
- `kaiscore/pkg/orchestrator/`:
  - `dash.go`: `:dash [sre|compute|topo|net]` (defaulting `:dash` to `sre`, validating invalid names, supporting `-n <ns>`, `--bottom-up`, and target arguments on `:dash topo`).
  - `enrich.go`: `(*Orchestrator).EnrichView(ctx context.Context, view *engine.ViewSpec) (*engine.EnrichmentResult, error)` querying `DecisionRouter` over scrubbed `WorkspaceState` + view summary + candidate chips, with deterministic local Tier-0 fallback (`SourceTier: TierLocalFast`) when System-1 is unavailable or fails transiently, never clobbering `WorkspaceState.LastPayload` during active System-2 turns.
- `kaiscore/cmd/kais-cli/`:
  - `root.go`: add `dash` Cobra command (`dash [sre|compute|topo|net]`, `-n/--namespace`, `--format table|json|md`, `--bottom-up`) validated offline in `eval-phase1-cli-commands` and unit tests.
- `internal/tui/` & `cmd/kais-tui/`:
  - `dispatcher.go`: extend `Dispatcher` with `EnrichView(ctx context.Context, view *engine.ViewSpec) (*engine.EnrichmentResult, error)`.
  - `model.go` + `stream.go`: add `Options.AsyncEnrichment bool`, `Options.AutoRefreshInterval time.Duration`, `enrichReqID uint64`, `enrichCancel context.CancelFunc`, `enrichGen uint64`, non-blocking `startEnrichCmd`, stale drop on view/context switch, non-destructive chip + triage banner application (zero `ViewHistory` push, zero cursor/scroll reset), `Ctrl-C` cancellation alongside active lanes, `:dash` live ticker (`p` `ActionToggleLive` pause/resume + auto-pause during text input/AI stream, `● LIVE` / `⏸ PAUSED`), interactive node selection (`j`/`k` -> `ActiveResource`) in `ViewTopologyGraph`, `:dash` help/command hints, `⎈ KAIS` header emblem (`styleTitle`), and `Kopilot` branding across all status/stream/composer/header strings (`"Kopilot streaming..."`, `"▌ Kopilot · streaming"`, `"▌ Kopilot"`, `"Ask Kopilot"`, `"Ctrl-T:Kopilot"`).
  - `views.go` + `overlay.go` + `keymap.go`: render compact horizontal KPI card strip (`renderCockpitStrip`) when `view.Cockpit != nil && len(view.Cockpit.KPIs) > 0` inside bounded `(W, H)` budgets, render responsive 2D Unicode box-and-wire layered graph (`renderLayeredGraphDiagram`: horizontal 4-col at `>= 88`, vertical layered boxes at `52..87`, compact tree `< 52`) for `:dash net` and `:dash topo`, add `renderKaisLogo(theme Theme, maxWidth int) []string` used on empty canvas splash / empty Kopilot welcome / Help header, add `ActionToggleLive` (`p`) on `FocusCanvas`, and rename all user-facing `"Copilot"` strings (`overlay.go` hints, `keymap.go` `"Kopilot"` Help section and descriptions) to `"Kopilot"`.
  - `cmd/kais-tui/root.go`: wire `AsyncEnrichment: cfg.AI.AsyncEnrichment` and `AutoRefreshInterval: 5 * time.Second` into `tui.Options`.

---

## 4. Policy, Security & Quality Constraints

- **3-Rule `depguard` & Boundary Firewalls**: Zero `k8s.io/*` outside `kaiscore/pkg/{k8s,remote}`; zero `adk/genai` outside `kaiscore/pkg/agent`; zero `charm.land`/`k9s`/`tview` in `kaiscore/**`; zero `pkg/k8s` or `pkg/agent` in `internal/tui/**`. Zero changes to `kaiscore/go.mod`.
- **SafeProjection & Zero Key Exposure**: `tls_cert_expiry` analyzes certificate expiry only (`tls.crt`), never reading `tls.key`. `EnrichView` sends only scrubbed `WorkspaceState` + redacted aggregate counts/titles (`CandidateChips`) to System 1.
- **No Regex NLP & Fail-Closed Airgap**: Offline System-1 fallback summarizes strictly deterministic local `HealthReport`/`ComputeCockpitReport`/`ViewSpec` metrics and severity counts; `--airgapped` still blocks non-local System-1 URLs.
- **Terminal & Performance Guarantees**: Preserve `AltScreen=true`, `StripNonSGR`, `lipgloss.Width(line) <= W` (`W >= 80`), `len(lines) <= H`, and `< 100 ms` 1,000-row redraw; `>= 80%` statement coverage on `orchestrator`, `internal/tui`, `cmd/kais-tui`, `signals`, and `health`.

---

## 5. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] Reviewed & approved with live 2D box-and-wire graph by @cc4i on 2026-12-02
- **Sign-off**: [x] Approved by @cc4i on 2026-12-02
- **Next Stage (After Approval)**: Promoted to `status: approved`; build proceeds per `docs/plans/2026-12-02-phase3-async-s1-sre-cockpits-phase-1.md`

---

## 6. Post-Approval Addendum (Phase 3 Follow-Up Refinements)

- **Clean Top-Right Logo (`renderKaisHeaderLogo` / `renderKaisLogo`)**: Remove the `"⎈ KAIS"` pill/title text (`*kais`) from the geometric logo and remove logo display from the left side (empty canvas and left side of compact header). Keep only the geometric wordmark, build version (`v0.2.0-dev`), and `by CC` anchored on the top right of the persistent header (and right column of `?` Help overlay).
- **Natural Kopilot + ADK `google_search` Tool (`ai.googleSearch`)**: Allow Kopilot to answer general/conceptual Kubernetes and SRE questions naturally in plain text without requiring cluster tool calls on every query, and wire an ADK `agenttool`-wrapped `geminitool.GoogleSearch{}` sub-agent (`google_search`, enabled by default when `!Airgapped` and `ai.googleSearch: true`) with secret-scrubbing `BeforeModelCallback` isolation.
- **Google Cloud Developer Knowledge MCP (`mcp.developerKnowledge` & `mcp.servers`)**: Connect System 2 to `https://developerknowledge.googleapis.com/mcp` via a pure-Go Streamable HTTP ADK `tool.Toolset` (zero new `go.mod` dependencies), passing `X-Goog-Api-Key` (default env `GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY` -> `GOOGLE_API_KEY` -> active Gemini key), enforcing read-only tool exposure by default, scrubbing outputs via `AfterToolCallback`, and degrading gracefully when unauthenticated or airgapped.
