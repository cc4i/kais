---
slug: gke-dataplane-v2-ebpf-observability
kind: plan
status: shipped
shipped: 72e3cb0
parent: docs/specs/2026-12-06-gke-dataplane-v2-ebpf-observability-design.md
---

# Plan: GKE Dataplane V2 (eBPF / Hubble) Observability & Network Telemetry (Milestone 013)

**Linked Spec**: [`docs/specs/2026-12-06-gke-dataplane-v2-ebpf-observability-design.md`](../specs/2026-12-06-gke-dataplane-v2-ebpf-observability-design.md)  
**Author**: @architect  
**Date**: 2026-12-06  
**Status**: Shipped  

---

## 1. Scope & Strategy

- **Objective**: Implement Milestone 013 (GKE Dataplane V2 & Hubble eBPF observability across Phases 1–3) cleanly over existing `kais` module boundaries without breaking existing `ClusterReader` stubs, TUI `40/40` Help ceilings, `.golangci.yml` 3-rule `depguard` firewalls, or the `< 35 MiB` `kais-cli` binary budget.
- **Strategy**: Vertical-slice Test-Driven Development (`Red -> Green -> Refactor & make verify`) staged into 4 dependency-ordered execution groups where Wave 2 parallel workers own strictly disjoint packages and files:
  - **Pre-Flight Promotion**: Promote plan `status: in-progress` and `00-ROADMAP.md` Milestone `013` -> `IN_CONSTRUCTION` upon user/coordinator approval before writing any Go code.
  - **Group 1 (Foundation — Sequential)**: `kaiscore/pkg/engine` + `kaiscore/pkg/config` pure-Go contracts, prebaked DPv2 views, `ServerCapabilities`, `AirgapConfigurable`, `MCPPresetHubble`.
  - **Group 2 (Core Backends — 3 Disjoint Parallel Workers)**: `2A` (`kaiscore/pkg/k8s` + `kaiscore/go.mod`), `2B` (`kaiscore/pkg/signals`), `2C` (`kaiscore/pkg/graph` + `kaiscore/pkg/health`).
  - **Group 3 (Consumers & Surfaces — 3 Disjoint Parallel Workers)**: `3A` (`kaiscore/pkg/orchestrator`), `3B` (`kaiscore/pkg/agent` + `kaiscore/skills`), `3C` (`internal/tui` + `cmd/kais-tui`).
  - **Group 4 (CLI Integration, Docs & Full Proof — Sequential)**: `kaiscore/cmd/kais-cli`, `docs/FEATURE-MAP.md`, `docs/plans/`, `make verify && make eval && make check-bands && make build-cli`.
- **Zero-Decision Settled Defaults**:
  - Primary GVR constants (`contracts.go`): `GVRFQDNNetworkPolicies` (`v1alpha3`), `GVRFQDNNetworkPoliciesV1Alpha1` (`v1alpha1`), `GVRNetworkLoggings` (`v1alpha1`), `GVRServiceNetworkEndpointGroups` (`v1`), `GVRServiceNetworkEndpointGroupsV1Beta1` (`v1beta1`).
  - Health skip error sentinels (`health/runner.go`): `ErrAnalyzerSkippedAPI`, `ErrAnalyzerSkippedRBAC` (evaluated via `errors.Is` alongside `RequiredGVRGroups() [][]engine.GVR`).
  - Scraper bounds (`k8s/dpv2_metrics.go`): `anetdMetricsPort = 9965`, `anetdMaxConcurrency = 4`, `anetdFallbackMaxNodes = 4`, `anetdScrapeTimeout = 2 * time.Second`, `maxAnetdMetricsBytes = 2 << 20`.
  - Hubble gRPC client (`k8s/hubble_flows.go`): manual `protowire` encoding/decoding for `/observer.Observer/GetFlows` over already-present `google.golang.org/grpc` + `google.golang.org/protobuf` (env `KAIS_HUBBLE_RELAY_ADDR` / default `localhost:4245` + injectable dialer hook), `maxFlowLimit = 200`, `defaultFlowLimit = 50`, `hubbleDialTimeout = 3 * time.Second`.
  - Hubble probe interface (`contracts.go`): `type HubbleProbeProvider interface { DetectHubbleRelay(ctx context.Context) (bool, error) }` — implemented by `*DirectReader` (and inherited by `*InformerReader`) in Group `2A` and invoked via type assertion in Group `2C` (`analyzers_dpv2.go`) and Group `3A` (`dash.go`).
  - Analyzer count across Phases 1+2: `17` (`13` existing + `anetd_datapath_health`, `fqdn_network_policy_audit`, `dpv2_observability_readiness`, `dpv2_drop_anomaly`).

---

## 2. File Change Map

| Path | Change Type | Owner Group | Purpose / Description |
| :--- | :--- | :--- | :--- |
| `kaiscore/pkg/engine/contracts.go` | Modify | Group 1 | Export 5 `networking.gke.io` GVR constants; extend `ServerCapabilities` (`DataplaneV2`, `FQDNNetworkPolicy`, `NetworkLogging`, `HubbleRelay`); add `NetworkSignalsQuery`, `DropReasonCount`, `NetworkSignals`, `NetworkTelemetryProvider`, `FlowQuery`, `NetworkFlow`, `FlowSnapshot`, `NetworkFlowProvider`, `HubbleProbeProvider` (`DetectHubbleRelay(ctx context.Context) (bool, error)`), `AirgapConfigurable`; add `AppPerformanceReport.NetworkSignals` |
| `kaiscore/pkg/engine/tables.go` | Modify | Group 1 | Mark `"networkloggings": true` in `clusterScopedResources`; refresh registry count comments `26 -> 29` |
| `kaiscore/pkg/engine/table_registry.go` | Modify | Group 1 | Register 3 version-agnostic `networking.gke.io/*` `viewRegistry` defs (`fqdnnetworkpolicies`, `networkloggings`, `servicenetworkendpointgroups`) with strict type assertions, `Ready` vs `Error` `NetworkLogging` severity polarity, and nil-`Raw` guard |
| `kaiscore/pkg/engine/views.go` | Modify | Group 1 | Keep 3-arg `FormatDashNetView` backward-compatible; add `FormatDashNetViewWithSignals` (`<= 4` KPIs, `<= 4` Chips including `Trace Drops` when `hubbleAvailable`) and `FormatFlowsView` (`TableMeta{ViewKey: "flows", Customizable: false}`) |
| `kaiscore/pkg/engine/tables_test.go` | Modify | Group 1 | Test `GVRNetworkLoggings` cluster scope, `FormatDashNetViewWithSignals`, `FormatFlowsView`, and `ViewSpec.Validate()` bounds |
| `kaiscore/pkg/engine/table_registry_test.go` | Modify | Group 1 | Add `TestDPv2ViewRegistryNilAndMalformedRawSeverity`, `TestNetworkLoggingConditionPolarity`, and `:fqdnnp`/`:netlog`/`:sneg` sorting/wide tests |
| `kaiscore/pkg/config/config.go` | Modify | Group 1 | Export `MCPPresetHubble = "hubble"` |
| `kaiscore/pkg/config/loader.go` | Modify | Group 1 | Allow `MCPPresetHubble` preset (`presetAuthDefaults` -> `"Authorization", "Bearer "`) |
| `kaiscore/pkg/config/schema/kais.v1alpha1.json` | Modify | Group 1 | Add `"hubble"` to `mcp.servers[].properties.preset.enum` |
| `kaiscore/pkg/config/loader_test.go` | Modify | Group 1 | Verify `MCPPresetHubble` HTTP/stdio config validation, airgap host rules, and credential denylist |
| `kaiscore/go.mod` | Modify | Group 2A | Promote already-present `google.golang.org/grpc` and `google.golang.org/protobuf` to direct `require` (`GOPROXY=off go mod tidy`; zero new modules) |
| `kaiscore/pkg/k8s/client.go` | Modify | Group 2A | Query all deduplicated versions in `g.Versions` inside `ServerGroupsAndResources`; split `resource/subresource` via `strings.Cut` inside `CheckAccess` |
| `kaiscore/pkg/k8s/discovery.go` | Modify | Group 2A | Query `ServerGroupsAndResources()` before `ServerPreferredResources()`; detect DPv2 capabilities (`DataplaneV2`, `FQDNNetworkPolicy`, `NetworkLogging`); register `:fqdnnp`/`:netlog`/`:sneg` + `.networking.gke.io` aliases with `gvrVersionRank` (`v1 > v1beta1 > v1alpha3 > v1alpha1`) |
| `kaiscore/pkg/k8s/direct.go` | Modify | Group 2A | Add `airgapped` field + `SetAirgapped(bool)` (`engine.AirgapConfigurable`), `anetd` sample cache, and `DetectHubbleRelay(ctx context.Context) (bool, error)` (`engine.HubbleProbeProvider`) non-blocking probe |
| `kaiscore/pkg/k8s/context.go` | Modify | Group 2A | Add `airgapped` field + `SetAirgapped(bool)` (`engine.AirgapConfigurable`) propagating to active and newly switched `DirectReader`s |
| `kaiscore/pkg/k8s/dpv2_metrics.go` | Create | Group 2A | Implement `(*DirectReader).NetworkSignals` (`CanI` gated `pods/proxy` scrape on `anetd:9965/metrics`, concurrency `<= 4`, timeout `<= 2s`, `2 MiB` cap, pure-Go Prometheus text parser, monotonic rate clamping, GMP fallback `DegradedReason`) |
| `kaiscore/pkg/k8s/hubble_flows.go` | Create | Group 2A | Implement `(*DirectReader).GetFlows` (`NetworkFlowProvider`) using `google.golang.org/grpc` + `protowire` `/observer.Observer/GetFlows` stubs, `SetAirgapped` host enforcement via `config.IsAllowedAirgappedHost`, ingress URL query/header/body stripping, and `DegradedReason` degradation |
| `kaiscore/pkg/k8s/k8s_test.go` | Modify | Group 2A | Add `TestDiscoveryRegistryMixedVersionNetworkingGKEIO` and `TestRestHelperCheckAccessSubresourceSplit` |
| `kaiscore/pkg/k8s/dpv2_test.go` | Create | Group 2A | Add `TestDirectReaderNetworkSignalsScrapeBoundsAndAutopilot403`, `TestAirgappedHubbleRelayBlocksNonLocalEndpoint`, Prom counter reset/`NaN`/truncation tests, and mock gRPC `observer.GetFlows` scrubbing tests |
| `kaiscore/pkg/signals/collector.go` | Modify | Group 2B | Collect workload pod node names; call `NetworkTelemetryProvider.NetworkSignals`; populate `AppPerformanceReport.NetworkSignals`, scrubbed `DegradedSources`, and summary text |
| `kaiscore/pkg/signals/signals_test.go` | Modify | Group 2B | Verify `NetworkSignals` enrichment, conditional `DNSAvailable`/`HTTPL7Available` flags, and `DegradedSources` propagation |
| `kaiscore/pkg/graph/builder.go` | Modify | Group 2C | Index `FQDNNetworkPolicy -> Pod` and `kube-system` `anetd -> Node` (`datapath-on`) edges; support optional `NetworkFlowProvider` runtime/FQDN overlay (`<= 40` edges, `Broken` on drops); widen `isNetworkNode` / `isNetworkEdge` |
| `kaiscore/pkg/graph/graph_test.go` | Modify | Group 2C | Test `FQDNNetworkPolicy`, `anetd` node outage correlation, `NetworkOverview` filtering, and runtime flow/FQDN overlay edges |
| `kaiscore/pkg/health/runner.go` | Modify | Group 2C | Add `ErrAnalyzerSkippedAPI` / `ErrAnalyzerSkippedRBAC` handling, `RequiredGVRGroups()` candidate version resolution, cluster-scoped `CanI` normalization, and register 4 DPv2 analyzers (`13 -> 17`) |
| `kaiscore/pkg/health/analyzers_dpv2.go` | Create | Group 2C | Implement `anetd_datapath_health`, `fqdn_network_policy_audit`, `dpv2_observability_readiness` (asserting `engine.HubbleProbeProvider.DetectHubbleRelay` when `HubbleRelay == false`), and `dpv2_drop_anomaly` |
| `kaiscore/pkg/health/health_test.go` | Modify | Group 2C | Update `13 -> 17` analyzer count assertions and add `TestDPv2AnalyzersCrossNamespaceAndNonDPv2Skip` + positive finding tests |
| `kaiscore/pkg/orchestrator/orchestrator.go` | Modify | Group 3A / 4.5 | Append `get_dataplane_signals` & `get_network_flows` to `system2ToolNames`; route `:flows` and `:hubble` inside `dispatchActiveClusterCommand` |
| `kaiscore/pkg/orchestrator/router_tier0.go` | Modify | Group 3A | Extend `parsedCommand` and `parseCommand` to parse & validate `--verdict` / `--limit` flags cleanly |
| `kaiscore/pkg/orchestrator/tier0_verbs.go` | Modify | Group 4.5 | Support `:ns -A` / `:ns --all-namespaces` switching to all namespaces and listing `Pods (all namespaces)` |
| `kaiscore/pkg/orchestrator/dash.go` | Modify | Group 3A | Update `case "net"` to run DPv2 analyzers, invoke `engine.NetworkTelemetryProvider` + `engine.HubbleProbeProvider.DetectHubbleRelay`, scrub `DegradedSources`, and call `FormatDashNetViewWithSignals` |
| `kaiscore/pkg/orchestrator/views_state.go` | Modify | Group 3A | Implement `:flows` handler using `NetworkFlowProvider`, `ScrubText` cells, and `cacheFixedSortableView` (`ViewKey: "flows"`, `Customizable: false`) |
| `kaiscore/pkg/orchestrator/views_state_test.go` | Modify | Group 3A | Add `TestFlowsCommandParsingAndTableMeta` and `:fqdnnp`/`:netlog`/`:sneg` cluster-scope + `views.yaml` override tests |
| `kaiscore/pkg/orchestrator/orchestrator_test.go` | Modify | Group 3A / 4.5 | Test upgraded `:dash net` with DPv2 signals/Autopilot degradation, `:flows`/`:hubble` alias routing, and `:ns -A` all-namespaces switch |
| `kaiscore/pkg/agent/mcp.go` | Modify | Group 3B | Add `MCPPresetHubble` case in `defaultPresetAuth` (`"Authorization", "Bearer "`) |
| `kaiscore/pkg/agent/runtime.go` | Modify | Group 3B | Add `MCPPresetHubble` hint in `presetCapabilityHint`; scrub `NetworkSignals` / `NetworkFlow` data in `buildGroundedPrompt` |
| `kaiscore/pkg/agent/tools.go` | Modify | Group 3B | Update `get_cluster_health` description (`13 -> 17`); add read-only `get_dataplane_signals` and `get_network_flows` tools |
| `kaiscore/pkg/agent/callbacks.go` | Modify | Group 3B | Extend `scrubViewSpec` to scrub `Performance.DegradedSources`, `Performance.NetworkSignals`, `Graph`, and `Cockpit` fields via `ScrubInlineKV(ScrubText(...))` |
| `kaiscore/skills/network-policy-blackhole/SKILL.md` | Modify | Group 3B | Extend runbook with DPv2 `get_dataplane_signals`, `get_network_flows`, Autopilot GMP MCP fallback, `FQDNNetworkPolicy` DNS port 53 check, and `DryRunAll` HITL workflow |
| `kaiscore/pkg/agent/mcp_test.go` | Modify | Group 3B | Add `TestHTTPMCPPresetHubbleAuthDefaults` and `TestMCPPresetHubbleSafetyAndToolFiltering` |
| `kaiscore/pkg/agent/agent_test.go` | Modify | Group 3B | Add `TestScrubViewSpecAndPromptRedactsDPv2SignalsAndFlows` and System 2 `get_dataplane_signals` / `get_network_flows` tests |
| `internal/tui/commands.go` | Modify | Group 3C / 4.5 | Add `fqdnnp`, `netlog`, `sneg` (`CategoryResources`) and `flows` (`CategoryInspection`) to `commandSpecs`; export `ResolveCommandSubmit` for Enter-accepting highlighted/prefix palette hints |
| `internal/tui/keymap.go` | Modify | Group 4.5 | Add `ActionAllNamespaces` (`0` hotkey) in `FocusCanvas` and merge `0,1-4` help label to keep `40/40` Help ceiling |
| `internal/tui/keymap_test.go` | Modify | Group 4.5 | Test `0` hotkey resolution across `FocusCanvas`, input modes, and overlays |
| `internal/tui/model.go` | Modify | Group 4.5 | Wire `ResolveCommandSubmit` + `paletteNavigated` in `ActionSubmit`, prepend synthetic `all` row on `:ns` view in `applyView`, guard `d`/`y`/`l`/`I` on `all`, and implement `handleAllNamespaces()` (`0` hotkey) |
| `internal/tui/views.go` | Modify | Group 3C | Strip `.networking.gke.io` and add DPv2/flows cases in `normalizeResourceTitleBase`; extend `shortGraphKind`, `classifyGraphNodeTier`, `classifyColRole`/`styleForCell` (`CONDITION`/`SYNCED`/`ALLOW-LOG`/`DENY-LOG`/`VERDICT` + `Error=False` safe), `renderPerformanceCanvas` eBPF card, and `:dash net` `Cockpit.DegradedSources` banner |
| `internal/tui/commands_test.go` | Modify | Group 3C / 4.5 | Verify `RenderHelpCommands(theme, 40, 34)` fits `fqdnnp`, `netlog`, `sneg`, and `flows` without clipping; test `ResolveCommandSubmit` |
| `internal/tui/model_test.go` | Modify | Group 4.5 | Update `:ns` row-0 test for `all` (`All Namespaces`) and add tests for `:hub` + Enter, multi-hint `Down` + Enter, `:ns` `all`/namespace selection, and `0` hotkey |
| `internal/tui/views_test.go` | Modify | Group 3C | Add `TestDashNetAndPerfDegradedSourcesRendering`, `TestFlowsCommandParsingSortAndPaneTitles`, and preserve `TestRenderHelpOverlayExact40LineCeiling` (`40/40`) |
| `cmd/kais-tui/root.go` | Modify | Group 3C | Propagate `cfg.Airgapped` via `engine.AirgapConfigurable` on `mgr` and `reader` in `resolveTUICluster` consumer |
| `cmd/kais-tui/root_test.go` | Modify | Group 3C | Add `TestTUIAirgapPropagatesToKubeContextManager` |
| `kaiscore/cmd/kais-cli/root.go` | Modify | Group 4 | Propagate `cfg.Airgapped` via `engine.AirgapConfigurable`; update `health` Short (`13 -> 17`); register `fqdnnp`, `netlog`, `sneg` in `resourceSubSpec` and `flows` Cobra command (`--verdict`, `--limit`) |
| `kaiscore/cmd/kais-cli/format.go` | Modify | Group 4 | Render `NetworkSignals` rows in `perf` `table`/`md` (`n/a (L7 off)` when disabled) and `Cockpit.DegradedSources` warnings |
| `kaiscore/cmd/kais-cli/cli_test.go` | Modify | Group 4 | Update `cli_test.go:342` (`13 -> 17`); add `TestHealthAnalyzers17CountAndCLIJSON`, `TestCLIDashNetAndPerfDegradedSources`, `TestCLIAirgapPropagatesToDirectReader`, and `:fqdnnp`/`:netlog`/`:sneg`/`:flows` CLI tests |
| `docs/FEATURE-MAP.md` | Modify | Group 4 | Document Milestone 013 across Sections 3 and 4 (`kaiscore/` and TUI) |
| `docs/plans/00-ROADMAP.md` | Modify | Group 4 | Transition Milestone 013 through `IN_CONSTRUCTION` -> `AUDITED` -> `COMPLETED` |
| `docs/INDEX.md` | Modify | Group 4 | Regenerate via `make docs-index` |

*Deleted files*: None (`0` files deleted; stray 0-byte `v1beta1` already removed in Wave 1 prep).

---

## 3. Micro-Stepped Execution Groups

### Pre-Flight Promotion (Before Step 1.1 Go Code Edits)
- [x] **Step 0**: Upon user & reviewer approval of this Plan, promote `docs/plans/2026-12-06-gke-dataplane-v2-ebpf-observability-plan.md` to `status: in-progress` (`**Status**: In Progress`), update Milestone `013` in `docs/plans/00-ROADMAP.md` to `IN_CONSTRUCTION`, seed Milestone 013 in `docs/FEATURE-MAP.md`, and run `GOPROXY=off make docs-index && GOPROXY=off make audit`.

### Execution Group 1: Pure-Go Engine Contracts, DPv2 Views & Hubble MCP Config (`kaiscore/pkg/engine`, `kaiscore/pkg/config`)
- [x] **Step 1.1 (Red)**:
  - In `kaiscore/pkg/engine/table_registry_test.go`, add `TestDPv2ViewRegistryNilAndMalformedRawSeverity` (Carry-Over `dpv2-view-registry-nil-malformed-raw`), `TestNetworkLoggingConditionPolarity` (Carry-Over `network-logging-condition-polarity`), and `:fqdnnp`/`:netlog`/`:sneg` column extraction/sorting tests.
  - In `kaiscore/pkg/engine/tables_test.go`, test `IsClusterScopedGVR(GVRNetworkLoggings) == true`, `FormatDashNetViewWithSignals`, and `FormatFlowsView`.
  - In `kaiscore/pkg/config/loader_test.go`, add `MCPPresetHubble` HTTP/stdio schema, `presetAuthDefaults`, airgap, and credential denylist tests. Confirm Red compile/test failures.
- [x] **Step 1.2 (Green)**:
  - Update `kaiscore/pkg/engine/contracts.go` (including `HubbleProbeProvider` with `DetectHubbleRelay(ctx context.Context) (bool, error)`, `NetworkTelemetryProvider`, `NetworkFlowProvider`, `AirgapConfigurable`), `tables.go`, `table_registry.go`, and `views.go` per Spec Section 3.3.A–B & E.
  - Update `kaiscore/pkg/config/config.go`, `loader.go`, and `schema/kais.v1alpha1.json` for `MCPPresetHubble`.
- [x] **Step 1.3 (Refactor & Verify)**:
  - Run `(cd kaiscore && GOPROXY=off GOWORK=off go test -race -v ./pkg/engine/... ./pkg/config/...)` and `GOPROXY=off make verify`. Confirm green before fanning out Group 2.

### Execution Group 2: Parallel Core Backends — 3 Disjoint Workers (`pkg/k8s`, `pkg/signals`, `pkg/graph` + `pkg/health`)
*(Wave 2 workers 2A, 2B, and 2C execute concurrently with zero overlapping files.)*

- **Worker 2A (`kaiscore/pkg/k8s` + `kaiscore/go.mod`)**:
  - [x] **Step 2A.1 (Red)**:
    - In `kaiscore/pkg/k8s/k8s_test.go`, add `TestDiscoveryRegistryMixedVersionNetworkingGKEIO` (Carry-Over `discovery-mixed-version-networking-gke-io`) and `TestRestHelperCheckAccessSubresourceSplit` (Carry-Over `rest-helper-check-access-subresource`).
    - In `kaiscore/pkg/k8s/dpv2_test.go`, add `TestDirectReaderNetworkSignalsScrapeBoundsAndAutopilot403` (Carry-Over `direct-reader-network-signals-bounds-403`) covering node scoping, `CanI` `403`, counter reset clamping, `NaN`/`Inf`, `2 MiB` truncation, plus `TestAirgappedHubbleRelayBlocksNonLocalEndpoint` (Carry-Over `airgapped-hubble-relay-non-local-block`) and mock gRPC `observer.GetFlows` ingress query/header stripping. Confirm Red failure.
  - [x] **Step 2A.2 (Green)**:
    - Update `client.go`, `discovery.go`, `direct.go` (implementing `engine.AirgapConfigurable` and `engine.HubbleProbeProvider`), `context.go` (implementing `engine.AirgapConfigurable`), create `dpv2_metrics.go` & `hubble_flows.go`, and run `(cd kaiscore && GOPROXY=off GOWORK=off go mod tidy)` to promote already-cached `google.golang.org/grpc` and `google.golang.org/protobuf` in `kaiscore/go.mod`.
  - [x] **Step 2A.3 (Refactor & Verify)**:
    - Confirm `(cd kaiscore && GOPROXY=off GOWORK=off go test -race -v ./pkg/k8s/...)` passes cleanly with zero firewall violations (`Rule 2` lean imports).

- **Worker 2B (`kaiscore/pkg/signals`)**:
  - [x] **Step 2B.1 (Red)**:
    - In `kaiscore/pkg/signals/signals_test.go`, add failing tests for `Collector.AnalyzeWorkload` invoking `NetworkTelemetryProvider`, passing workload node names, honoring `DNSAvailable`/`HTTPL7Available` flags, and appending scrubbed `DegradedSources`.
  - [x] **Step 2B.2 (Green)**:
    - Update `kaiscore/pkg/signals/collector.go` to query optional `engine.NetworkTelemetryProvider`, populate `rep.NetworkSignals`, scrub and record `DegradedReason`, and update `buildPerformanceSummary`.
  - [x] **Step 2B.3 (Refactor & Verify)**:
    - Confirm `(cd kaiscore && GOPROXY=off GOWORK=off go test -race -v ./pkg/signals/...)` passes cleanly.

- **Worker 2C (`kaiscore/pkg/graph` + `kaiscore/pkg/health`)**:
  - [x] **Step 2C.1 (Red)**:
    - In `kaiscore/pkg/graph/graph_test.go`, add failing tests for `FQDNNetworkPolicy -> Pod`, `anetd -> Node` (`datapath-on`, `Broken: true`), `NetworkOverview` widening, and bounded `NetworkFlowProvider` runtime/FQDN overlay (`<= 40` edges).
    - In `kaiscore/pkg/health/health_test.go`, update expected analyzer count `13 -> 17` and add `TestDPv2AnalyzersCrossNamespaceAndNonDPv2Skip` (Carry-Over `health-dpv2-cross-ns-and-non-dpv2-skip`) plus positive DPv2 finding/correlation tests (`anetd_datapath_health`, `fqdn_network_policy_audit`, `dpv2_observability_readiness`, `dpv2_drop_anomaly`). Confirm Red failure.
  - [x] **Step 2C.2 (Green)**:
    - Update `kaiscore/pkg/graph/builder.go`, `kaiscore/pkg/health/runner.go` (`ErrAnalyzerSkippedAPI`/`ErrAnalyzerSkippedRBAC`, `RequiredGVRGroups()`, cluster-scoped `CanI` ns normalization), and create `kaiscore/pkg/health/analyzers_dpv2.go` (calling `engine.HubbleProbeProvider.DetectHubbleRelay` in `dpv2_observability_readiness`).
  - [x] **Step 2C.3 (Refactor & Verify)**:
    - Confirm `(cd kaiscore && GOPROXY=off GOWORK=off go test -race -v ./pkg/graph/... ./pkg/health/...)` passes cleanly.

- [x] **Step 2.4 (Group 2 Integration Verify)**:
  - Run `GOPROXY=off make verify` across the repository once Workers 2A, 2B, and 2C complete (`0 issues.`).

### Execution Group 3: Parallel Consumers & UI — 3 Disjoint Workers (`pkg/orchestrator`, `pkg/agent`+`skills`, `internal/tui`+`cmd/kais-tui`)
*(Wave 2 workers 3A, 3B, and 3C execute concurrently with zero overlapping files.)*

- **Worker 3A (`kaiscore/pkg/orchestrator`)**:
  - [x] **Step 3A.1 (Red)**:
    - In `kaiscore/pkg/orchestrator/views_state_test.go`, add `TestFlowsCommandParsingAndTableMeta` (Carry-Over `flows-cmd-parse-sort-pane-titles` orchestrator slice) and `:fqdnnp`/`:netlog`/`:sneg` cluster-scope + `views.yaml` override tests.
    - In `kaiscore/pkg/orchestrator/orchestrator_test.go`, test upgraded `:dash net` with live DPv2 KPIs / `Trace Drops` chip / Autopilot `DegradedSources` fallback. Confirm Red failure.
  - [x] **Step 3A.2 (Green)**:
    - Update `orchestrator.go`, `router_tier0.go`, `dash.go` (asserting `engine.NetworkTelemetryProvider` and `engine.HubbleProbeProvider.DetectHubbleRelay`), and `views_state.go` per Spec Section 3.3.E.3.
  - [x] **Step 3A.3 (Refactor & Verify)**:
    - Confirm `(cd kaiscore && GOPROXY=off GOWORK=off go test -race -v ./pkg/orchestrator/...)` passes cleanly.

- **Worker 3B (`kaiscore/pkg/agent` + `kaiscore/skills`)**:
  - [x] **Step 3B.1 (Red)**:
    - In `kaiscore/pkg/agent/mcp_test.go`, add `TestHTTPMCPPresetHubbleAuthDefaults` (Carry-Over `default-preset-auth-hubble`) and `TestMCPPresetHubbleSafetyAndToolFiltering` (Carry-Over `mcp-preset-hubble-safety-tool-filtering` checking `"drop"` block vs `list_dropped_flows`/`get_network_flows` allow).
    - In `kaiscore/pkg/agent/agent_test.go`, add `TestScrubViewSpecAndPromptRedactsDPv2SignalsAndFlows` (Carry-Over `scrub-view-spec-and-prompt-dpv2`) and System 2 `get_dataplane_signals` / `get_network_flows` tool tests. Confirm Red failure.
  - [x] **Step 3B.2 (Green)**:
    - Update `mcp.go`, `runtime.go`, `tools.go`, `callbacks.go`, and `kaiscore/skills/network-policy-blackhole/SKILL.md`.
  - [x] **Step 3B.3 (Refactor & Verify)**:
    - Confirm `(cd kaiscore && GOPROXY=off GOWORK=off go test -race -v ./pkg/agent/...) && python3 ./evals/run_evals.py` passes cleanly (`evals/run_evals.py` verifies `SKILL.md` frontmatter).

- **Worker 3C (`internal/tui` + `cmd/kais-tui`)**:
  - [x] **Step 3C.1 (Red)**:
    - In `internal/tui/commands_test.go`, test `RenderHelpCommands(theme, 40, 34)` includes `fqdnnp`, `netlog`, `sneg`, `flows` within `<= 34` lines.
    - In `internal/tui/views_test.go`, add `TestDashNetAndPerfDegradedSourcesRendering` (Carry-Over `dash-net-perf-degraded-sources`), `TestFlowsCommandParsingSortAndPaneTitles` (Carry-Over `flows-cmd-parse-sort-pane-titles` TUI slice, including `CONDITION`, `SYNCED`, `ALLOW-LOG`, `DENY-LOG`, `VERDICT`, `Error=False`), and verify `TestRenderHelpOverlayExact40LineCeiling` (`40/40`).
    - In `cmd/kais-tui/root_test.go`, add `TestTUIAirgapPropagatesToKubeContextManager` (Carry-Over `airgapped-hubble-relay-non-local-block` TUI slice). Confirm Red failure.
  - [x] **Step 3C.2 (Green)**:
    - Update `internal/tui/commands.go`, `internal/tui/views.go`, and `cmd/kais-tui/root.go`.
  - [x] **Step 3C.3 (Refactor & Verify)**:
    - Confirm `GOPROXY=off go test -race -v ./internal/tui/... ./cmd/kais-tui/...` passes cleanly.

- [x] **Step 3.4 (Group 3 Integration Verify)**:
  - Run `GOPROXY=off make verify` across both Go modules (`0 issues.`).

### Execution Group 4: `kais-cli` Parity, Docs Surface & End-to-End Verification (`kaiscore/cmd/kais-cli`, `docs/`)
- [x] **Step 4.1 (Red)**:
  - In `kaiscore/cmd/kais-cli/cli_test.go`, update `cli_test.go:342` (`13 -> 17`) and add `TestHealthAnalyzers17CountAndCLIJSON` (Carry-Over `health-analyzers-17-count-cli-json`), `TestCLIDashNetAndPerfDegradedSources` (Carry-Over `dash-net-perf-degraded-sources` CLI slice), `TestCLIAirgapPropagatesToDirectReader` (Carry-Over `airgapped-hubble-relay-non-local-block` CLI slice), and `fqdnnp`/`netlog`/`sneg`/`flows` CLI rendering tests. Confirm Red failure.
- [x] **Step 4.2 (Green)**:
  - Update `kaiscore/cmd/kais-cli/root.go` and `kaiscore/cmd/kais-cli/format.go` per Spec Section 3.3.E.3 & `AirgapConfigurable` wiring.
- [x] **Step 4.3 (Refactor, Docs & Full Verification Proof)**:
  - Update `docs/FEATURE-MAP.md` (Sections 3 & 4), stamp `docs/plans/2026-12-06-gke-dataplane-v2-ebpf-observability-plan.md` `status: in-progress -> shipped` with `shipped: <sha>`, update `docs/plans/00-ROADMAP.md` (`IN_CONSTRUCTION -> COMPLETED`), tick all Carry-Over and Plan checkboxes, regenerate `docs/INDEX.md` (`make docs-index`), and verify every Section 5 command exits `0` including `CGO_ENABLED=0 make build-cli` (`< 35 MiB`).

### Execution Group 4.5: Post-PR Live UX Fixes (Command Palette Enter-Accept, `:hubble` Alias, All-Namespaces)
- [x] **Step 4.5.1 (Orchestrator Red -> Green)**:
  - Add `:hubble` alias routing alongside `:flows` inside `kaiscore/pkg/orchestrator/orchestrator.go` and support `:ns -A` / `:ns --all-namespaces` in `kaiscore/pkg/orchestrator/tier0_verbs.go` with tests in `kaiscore/pkg/orchestrator/orchestrator_test.go`.
- [x] **Step 4.5.2 (TUI Red -> Green)**:
  - Export `ResolveCommandSubmit` in `internal/tui/commands.go`, add `ActionAllNamespaces` (`0` hotkey) in `internal/tui/keymap.go`, wire `ResolveCommandSubmit` + `paletteNavigated`, `:ns` row-0 `all` (`All Namespaces`) injection, `d`/`y`/`l`/`I` guard, and `handleAllNamespaces()` in `internal/tui/model.go` with full TDD coverage in `commands_test.go`, `keymap_test.go`, and `model_test.go`.
- [x] **Step 4.5.3 (Docs, Full Proof & Two-Commit Push)**:
  - Update `docs/FEATURE-MAP.md`, run full Section 5 verification matrix + `check_docs_chain.py --require-plan-for-code --base main`, commit fix, re-stamp `status: shipped`, and verify PR #17 CI passes.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| Adding `google.golang.org/grpc` usage or Cilium types inflates `bin/kais-cli` past `35 MiB` | High | Use manual `protowire` stubs over `google.golang.org/grpc` + `google.golang.org/protobuf` already linked via ADK/genai; zero `github.com/cilium/cilium` imports; enforce `make build-cli` `< 35 MiB` size check in Group 4 |
| `NetworkLogging` `Error=False` colored critical red or `FQDNNetworkPolicy` nil-`Raw` escalates severity | High | Map `Ready` vs `Error` explicitly (`Error=False` renders `"Error=False"`, not `"False"`); gate `FQDNNetworkPolicy` empty-egress warning on `strictSliceAt` `ok && len == 0` |
| Unauthenticated or Autopilot `kube-system` `pods/proxy` scrape causes noisy `403` errors or stalls CLI | High | Split subresource inside `CheckAccess`, gate scrapes with `CanI(kube-system, pods/proxy, get)` first, bound concurrency (`<= 4`) & timeout (`<= 2s`), and degrade cleanly into `DegradedSources` with GMP MCP hint |
| L7 query strings / auth headers / FQDNs leak to LLM or `audit.jsonl`, or `mcp_filter.go` blocks Hubble read-only tools | High | Strip query strings/headers/bodies at ingress, apply `ScrubInlineKV(ScrubText(...))` across `scrubViewSpec` (`Performance`, `Graph`, `Cockpit`, `:flows`) & `buildGroundedPrompt`, and name read-only tools without standalone `"drop"` token (`get_network_flows`, `list_dropped_flows`) |
| Cross-namespace `anetd` analyzer fails namespace-scoped `:health -n prod`, or TUI Help breaks `40/40` ceiling | Medium | Use `ErrAnalyzerSkippedAPI`/`ErrAnalyzerSkippedRBAC` + `IsClusterScopedGVR` `CanI` normalization in `runner.go`; keep `HelpSections` untouched at `40/40` and put new verbs in `commandSpecs` (`RenderHelpCommands` `<= 34` lines) |
| Remote `KAIS_HUBBLE_RELAY_ADDR` bypasses `--airgapped` flag | Medium | Propagate `cfg.Airgapped` via `engine.AirgapConfigurable` (`SetAirgapped`) in `kais-cli` and `kais-tui` onto both `KubeContextManager` and `DirectReader`, enforced inside `GetFlows` via `config.IsAllowedAirgappedHost` |

---

## 5. Proof of Correctness & Harness

- [x] **Command**: `GOPROXY=off make verify` exits code `0` (`0 issues.` across both Go modules, `-race` tests green, `check_docs_chain.py`, `check_feature_map.py`, zero `TODO:`/`FIXME:` stubs).
- [x] **Command**: `GOPROXY=off make eval && make check-bands` exits code `0` (`47/47` checks, SHA-256 dataset lock verified, mutant graders caught).
- [x] **Command**: `GOPROXY=off CGO_ENABLED=0 make build-cli && GOPROXY=off make build` exits code `0` with `bin/kais-cli` strictly `< 35 MiB`.
- [x] **Command**: `(cd kaiscore && GOPROXY=off GOWORK=off GOOS=windows go vet ./... && golangci-lint run --max-issues-per-linter=0 --max-same-issues=0 ./...) && GOPROXY=off GOOS=windows go vet ./... && golangci-lint run --max-issues-per-linter=0 --max-same-issues=0 ./...` exits code `0`.
- [x] **Command**: `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main` exits code `0`.

---

## 6. Validation Carry-Over (Confirmed Importants -> Tests)

Per `REVIEW.md` Pre-Implementation Validation Gate. Every confirmed Important (and Round 2 test requirement) from Spec Review maps to a named Red -> Green test that must pass before `status: shipped`.

| Finding ID | Review Round | Step | Test Name | Status |
| :--- | :--- | :--- | :--- | :--- |
| `default-preset-auth-hubble` | R1 (Spec `I-1`) | Step 3B.1 | `TestHTTPMCPPresetHubbleAuthDefaults` (`kaiscore/pkg/agent/mcp_test.go`) | [x] |
| `discovery-mixed-version-networking-gke-io` | R1 (Spec `I-2`) | Step 2A.1 | `TestDiscoveryRegistryMixedVersionNetworkingGKEIO` (`kaiscore/pkg/k8s/k8s_test.go`) | [x] |
| `dpv2-view-registry-nil-malformed-raw` | R1 (Spec `I-3`) | Step 1.1 | `TestDPv2ViewRegistryNilAndMalformedRawSeverity` (`kaiscore/pkg/engine/table_registry_test.go`) | [x] |
| `health-dpv2-cross-ns-and-non-dpv2-skip` | R1 (Spec `I-4`) | Step 2C.1 | `TestDPv2AnalyzersCrossNamespaceAndNonDPv2Skip` (`kaiscore/pkg/health/health_test.go`) | [x] |
| `health-analyzers-17-count-cli-json` | R1 (Spec `I-4`) | Step 4.1 | `TestHealthAnalyzers17CountAndCLIJSON` (`kaiscore/cmd/kais-cli/cli_test.go`) | [x] |
| `dash-net-perf-degraded-sources-tui` | R1 (Spec `I-5`) | Step 3C.1 | `TestDashNetAndPerfDegradedSourcesRendering` (`internal/tui/views_test.go`) | [x] |
| `dash-net-perf-degraded-sources-cli` | R1 (Spec `I-5`) | Step 4.1 | `TestCLIDashNetAndPerfDegradedSources` (`kaiscore/cmd/kais-cli/cli_test.go`) | [x] |
| `flows-cmd-parse-tablemeta` | R1 (Spec `I-6`) | Step 3A.1 | `TestFlowsCommandParsingAndTableMeta` (`kaiscore/pkg/orchestrator/views_state_test.go`) | [x] |
| `flows-cmd-sort-pane-titles-tui` | R1 (Spec `I-6`) | Step 3C.1 | `TestFlowsCommandParsingSortAndPaneTitles` (`internal/tui/views_test.go`) | [x] |
| `rest-helper-check-access-subresource` | R1 (Spec `I-7`) | Step 2A.1 | `TestRestHelperCheckAccessSubresourceSplit` (`kaiscore/pkg/k8s/k8s_test.go`) | [x] |
| `direct-reader-network-signals-bounds-403` | R1 (Spec `I-7`) | Step 2A.1 | `TestDirectReaderNetworkSignalsScrapeBoundsAndAutopilot403` (`kaiscore/pkg/k8s/dpv2_test.go`) | [x] |
| `scrub-view-spec-and-prompt-dpv2` | R1 (Spec `I-8`) | Step 3B.1 | `TestScrubViewSpecAndPromptRedactsDPv2SignalsAndFlows` (`kaiscore/pkg/agent/agent_test.go`) | [x] |
| `mcp-preset-hubble-safety-tool-filtering` | R1 (Spec `I-8`) | Step 3B.1 | `TestMCPPresetHubbleSafetyAndToolFiltering` (`kaiscore/pkg/agent/mcp_test.go`) | [x] |
| `airgapped-hubble-relay-non-local-block` | R2 (Spec `B-2`) | Step 2A.1 | `TestAirgappedHubbleRelayBlocksNonLocalEndpoint` (`kaiscore/pkg/k8s/dpv2_test.go`) | [x] |
| `airgapped-tui-context-manager-wiring` | R2 (Spec `B-2`) | Step 3C.1 | `TestTUIAirgapPropagatesToKubeContextManager` (`cmd/kais-tui/root_test.go`) | [x] |
| `airgapped-cli-direct-reader-wiring` | R2 (Spec `B-2`) | Step 4.1 | `TestCLIAirgapPropagatesToDirectReader` (`kaiscore/cmd/kais-cli/cli_test.go`) | [x] |
| `network-logging-condition-polarity` | R2 (Spec `B-1`) | Step 1.1 | `TestNetworkLoggingConditionPolarity` (`kaiscore/pkg/engine/table_registry_test.go`) | [x] |
