---
slug: phase3-async-s1-sre-cockpits
kind: plan
status: in-progress
parent: docs/specs/2026-12-02-phase3-async-s1-sre-cockpits-design.md
---

# Plan: Proactive System-1 Async Enrichment & 4 Built-In SRE Cockpits (`:dash`) (`Milestone 004`)

**Linked Spec**: [`docs/specs/2026-12-02-phase3-async-s1-sre-cockpits-design.md`](../specs/2026-12-02-phase3-async-s1-sre-cockpits-design.md)  
**Author**: @cc4i  
**Date**: 2026-12-02  
**Status**: In Progress (Approved with Live Graph)  

---

## 1. Scope & Strategy

- **Objective**: Deliver non-blocking System-1 async enrichment (`cfg.AI.AsyncEnrichment`) across Tier-0 views and implement all 4 built-in SRE cockpits (`:dash sre`, `:dash compute`, `:dash topo`, `:dash net`) in `kaiscore`, `kais-cli`, `internal/tui`, and `cmd/kais-tui`.
- **Strategy**: Vertical-slice behavioral TDD (`Red -> Green -> Refactor -> make verify`) across 4 sequential execution groups on branch `feat/004-phase3-async-s1-sre-cockpits`. Zero Go code edits occur until the user approves the spec and plan.
- **Estimated Execution Groups**: 4 sequential execution groups.

---

## 2. File Change Map

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `kaiscore/pkg/engine/{contracts.go,views.go,contracts_test.go,tables_test.go}` | Modify | Add `CockpitKPI`, `CockpitSummary`, `EnrichmentResult`, additive `ViewSpec.Cockpit`, and 4 cockpit view formatters (`FormatDash{SRE,Compute,Topo,Net}View`) + unit tests |
| `kaiscore/pkg/health/{runner.go,health_test.go}` | Modify | Add named analyzer subset runner `RunAnalyzers(ctx, ns, names...)` + tests |
| `kaiscore/pkg/signals/{compute.go,signals_test.go}` | New / Modify | Add namespace workload compute cockpit aggregator `AnalyzeNamespaceCompute(ctx, ns)` + degraded metrics-server tests |
| `kaiscore/pkg/graph/{builder.go,graph_test.go}` | Modify | Add `NetworkPolicy -> Pod` & Gateway API `HTTPRoute -> Service` edges, cluster/namespace overview `Overview(ns)`, and `NetworkOverview(ns)` L7/L4/NetPol subgraph + tests |
| `kaiscore/pkg/agent/{decision.go,agent_test.go}` | Modify | Add candidate-chip/summary support on `DecisionRouter` and verify redacted `LastOutboundPayload` bounds |
| `kaiscore/pkg/orchestrator/{dash.go,enrich.go,orchestrator.go,router_tier0.go,orchestrator_test.go}` | New / Modify | Implement `:dash [sre|compute|topo|net]` routing and `EnrichView(ctx, view)` with S1 routing, deterministic local fallback, and context/payload isolation |
| `kaiscore/cmd/kais-cli/{root.go,format.go,cli_test.go}` | Modify | Add `kais-cli dash [sre|compute|topo|net]` (`-n`, `--format`, `--bottom-up`) + CLI contract tests |
| `internal/tui/{dispatcher.go,stream.go,views.go,overlay.go,model.go,keymap.go,keymap_test.go,views_test.go,model_test.go}` | Modify | Extend `Dispatcher` with `EnrichView`, run non-blocking 3rd async enrichment lane with stale-token drop, render 4-card cockpit KPI strip + S1 triage banner, update help/`:` hints, add `⎈ KAIS` badge + `renderKaisLogo` wordmark card, and rename all user-facing `"Copilot"` / `"Copilot...stream"` strings to `"Kopilot"` / `"Kopilot...stream"` |
| `cmd/kais-tui/{root.go,root_test.go}` | Modify | Wire `cfg.AI.AsyncEnrichment` into `tui.Options` + verify default-on and disabled (`asyncEnrichment: false`) startup tests |
| `evals/{eval-config.json,manifest.json}` & `docs/{FEATURE-MAP.md,INDEX.md,plans/00-ROADMAP.md,reviews/2026-12-02-phase3-async-s1-sre-cockpits-review.md}` | Modify / New | Add Milestone `004` architectural eval checks, re-lock `evals/manifest.json`, update surface map, roadmap, index, and adversarial review |

---

## 3. Micro-Stepped Execution Groups

### Execution Group 1: Pure-Go Cockpit Primitives (`engine`, `health`, `signals`, `graph`) (TDD)
- [x] **Step 1.1 (Red)**:
  - Add failing unit tests across `kaiscore/pkg/engine/`, `kaiscore/pkg/health/health_test.go`, `kaiscore/pkg/signals/signals_test.go`, and `kaiscore/pkg/graph/graph_test.go` covering:
    - `CockpitSummary` validation and `FormatDash{SRE,Compute,Topo,Net}View` formatting (4 bounded KPIs, bounded `[1..4]` chips, worst-first row ordering).
    - `(*health.Runner).RunAnalyzers(ctx, ns, "networking_policy", "tls_cert_expiry")` subset execution with `skipped-rbac` / `skipped-api` preservation.
    - `(*signals.Collector).AnalyzeNamespaceCompute(ctx, ns)` sorting OOM/throttled workloads first and degrading cleanly when `MetricsSnapshot.Available == false`.
    - `(*graph.Graph).Overview(ns)` and `(*graph.Graph).NetworkOverview(ns)` handling empty graphs, zero-endpoint Services, missing dependencies, `NetworkPolicy` default-deny/allow edges, and Gateway API `HTTPRoute -> Service` routes.
  - Verify Red failures against baseline.
- [x] **Step 1.2 (Green)**:
  - Implement types and formatters in `kaiscore/pkg/engine/{contracts.go,views.go}`.
  - Implement `RunAnalyzers`, `AnalyzeNamespaceCompute`, `NetworkPolicy`/`HTTPRoute` edges, `Overview`, and `NetworkOverview` cleanly inside `health`, `signals`, and `graph`.
- [x] **Step 1.3 (Refactor & Verify)**:
  - Run `(cd kaiscore && GOPROXY=off GOWORK=off go test -count=1 -race -cover ./pkg/engine/... ./pkg/health/... ./pkg/signals/... ./pkg/graph/... && GOPROXY=off GOWORK=off go vet ./...)` and confirm `>= 80%` coverage on `engine`, `health`, `signals`, and `graph`.

### Execution Group 2: Orchestrator `:dash`, Non-Blocking `EnrichView`, System-1 `DecisionRouter`, & `kais-cli dash` (TDD)
- [x] **Step 2.1 (Red)**:
  - Add failing tests in `kaiscore/pkg/agent/agent_test.go`, `kaiscore/pkg/orchestrator/orchestrator_test.go`, and `kaiscore/cmd/kais-cli/cli_test.go` covering:
    - `:dash`, `:dash sre`, `:dash compute`, `:dash topo` (overview + targeted + `--bottom-up`), `:dash net`, and invalid `:dash bogus` error handling.
    - `(*Orchestrator).EnrichView` invoking `DecisionRouter` with scrubbed workspace/view metadata + candidate chips, falling back to `TierLocalFast` when `ErrDecisionUnavailable` / offline / `--airgapped`, cancelling cleanly on `ctx.Done()`, and isolating `WorkspaceState.LastPayload` when an active System-2 turn is in flight.
    - `kais-cli dash sre|compute|topo|net --format table|json|md` subcommand outputs and exit codes.
  - Verify Red failures before implementation.
- [x] **Step 2.2 (Green)**:
  - Update `kaiscore/pkg/agent/decision.go` for redacted view summary + candidate chip selection.
  - Implement `kaiscore/pkg/orchestrator/{dash.go,enrich.go}` and wire into `orchestrator.go` + `router_tier0.go`.
  - Implement `dash` Cobra command and markdown/table cockpit formatters in `kaiscore/cmd/kais-cli/{root.go,format.go}`.
- [x] **Step 2.3 (Refactor & Verify)**:
  - Run `(cd kaiscore && GOPROXY=off GOWORK=off go test -count=1 -race -cover ./... && GOPROXY=off GOWORK=off go vet ./...)` and verify `>= 80%` coverage on `orchestrator` and `kais-cli`.

### Execution Group 3: TUI 3rd Async Enrichment Lane, Cockpit KPI Strip, `KAIS` Logo / `Kopilot` Branding, & `cmd/kais-tui` Wiring (TDD)
- [x] **Step 3.1 (Red)**:
  - Add failing tests in `internal/tui/{views_test.go,model_test.go,keymap_test.go}` and `cmd/kais-tui/root_test.go` covering:
    - Cockpit 4-card KPI strip rendering inside `RenderCanvas` and enrichment triage banner across `0x0`, `40x10`, `80x24`, `100x24`, and `120x36` while preserving `StripNonSGR` and `< 100 ms` 1,000-row redraw.
    - Responsive 2D box-and-wire layered graph (`renderLayeredGraphDiagram` horizontal 4-col at `110`, vertical layered at `70`, compact tree at `44`), interactive graph node cursor syncing `ActiveResource`, and 5s `:dash` live auto-refresh ticker (`p` `ActionToggleLive` pause/resume + auto-pause while typing/streaming).
    - `Model` firing non-blocking `EnrichView` after Tier-0 views when `AsyncEnrichment: true`, dropping stale enrichment responses after navigation/context switch/`Ctrl-C`, updating chips/banner without disturbing `HistoryLen()`/`cursor`, and firing zero `EnrichView` calls when `AsyncEnrichment: false`.
    - `cmd/kais-tui` passing `cfg.AI.AsyncEnrichment` and `AutoRefreshInterval` cleanly to `tui.Options`.
    - `⎈ KAIS` emblem + geometric `KAIS` logo card rendering cleanly within width bounds (including custom `#ff00aa` `TitleFg` SGR `255;0;170`) and complete `"Copilot"` -> `"Kopilot"` rename (`"Kopilot"`, `"Kopilot streaming..."`, `"▌ Kopilot · streaming"`, `"Ask Kopilot"`, `"Ctrl-T:Kopilot"`, Help section `"Kopilot"`) with zero case-insensitive `"copilot"` substring remaining in rendered `Model.View()`, Help overlay, Payload overlay, or empty canvas (updating `views_test.go` & `keymap_test.go` section title assertion to `"Kopilot"`).
  - Verify Red failures against baseline.
- [x] **Step 3.2 (Green)**:
  - Update `internal/tui/dispatcher.go`, `internal/tui/stream.go`, `internal/tui/views.go`, `internal/tui/overlay.go`, `internal/tui/model.go`, and `internal/tui/keymap.go` (async enrich lane, cockpit KPI strip, responsive 2D box-and-wire graph + node selection, live `:dash` refresh ticker/`p` toggle, `⎈ KAIS` emblem, `renderKaisLogo` wordmark card, and complete `"Copilot"` -> `"Kopilot"` rename).
  - Update `cmd/kais-tui/root.go` (`AsyncEnrichment: cfg.AI.AsyncEnrichment`, `AutoRefreshInterval: 5 * time.Second`).
- [x] **Step 3.3 (Refactor & Verify)**:
  - Run `GOPROXY=off go test -count=5 -race ./internal/tui/... ./cmd/kais-tui/... && GOPROXY=off go test -count=1 -race -cover ./internal/tui/... ./cmd/kais-tui/... && GOPROXY=off go vet ./...` and perform manual 14-linter audit across all changed Go files.

### Execution Group 4: Evals, Surface Map, Binaries, Review & 2-Commit Ship
- [x] **Step 4.1**: Add Milestone `004` directive/contract checks (including zero `"Copilot"` user-facing TUI branding check) to `evals/eval-config.json` and update SHA-256 dataset lock in `evals/manifest.json` (plus mutant validation check).
- [x] **Step 4.2**: Update `docs/FEATURE-MAP.md` Sections 3 & 4, rebuild `bin/kais` and `bin/kais-cli` (`make build && make build-cli`), run full `make docs-index && make format && make verify && make eval && make audit && make check-bands && make cover`.
- [ ] **Step 4.3**: Write `docs/reviews/2026-12-02-phase3-async-s1-sre-cockpits-review.md`, create **Commit 1** (verified code + docs with plan at `status: in-progress`), then stamp `status: shipped` + `<commit1-sha>` across plan, roadmap, feature map, and review in docs-only **Commit 2**.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| Async enrichment overwrites new view chips after rapid `j`/`k`/`:po`/`:deploy` navigation or context switch | High | Bind every `startEnrichCmd` call to monotonic `enrichReqID` + `enrichGen` + `ClusterContext`; cancel prior `enrichCancel` on every navigation/`ctx` change/`Ctrl-C` and discard mismatched responses |
| Async S1 outbound call clobbers active System-2 `Ctrl-V` payload or leaks Secret data | High | Transmit only scrubbed `SafeProjection` summary + candidate chips; isolate enrichment capture from System-2 `turnGen`-guarded `LastOutboundPayload` |
| Cockpit 4-card KPI strip compresses table rows or breaks `80x24` / `< 100 ms` 1,000-row budget | Medium | Render compact 3-line KPI cards only when `height >= 12` (collapsing to 1-line summary on tight viewports) and preserve `O(height)` table viewport sampling |
| Missing optional cluster APIs (`HTTPRoute`, `metrics-server`, `cert-manager`) crash `:dash` cockpits | Medium | Enforce `PreferredGVR` + `CanI` isolation in `RunAnalyzers` and explicit `DegradedSources` reporting in `AnalyzeNamespaceCompute` |

---

## 5. Proof of Correctness & Harness

- [ ] **Command**: `make verify && make eval && make audit && make check-bands && make build && make build-cli && make cover` exits code `0`.
- [ ] **Unit & Race Tests**: `(cd kaiscore && GOWORK=off go test -count=1 -race -cover ./...)` and `go test -count=5 -race ./internal/tui/... ./cmd/kais-tui/...` pass with zero races/flakes and `>= 80.0%` coverage on `orchestrator`, `health`, `signals`, `internal/tui`, and `cmd/kais-tui`.
- [ ] **CLI & TUI Contract Checks**: `bin/kais-cli dash sre|compute|topo|net` works offline (< 35 MB binary) and `AsyncEnrichment` non-blocking / stale-drop tests pass.
- [ ] **Zero Anti-Shortcuts**: Zero `TODO:`, `FIXME:`, or edits under `reference/k9s/`.
