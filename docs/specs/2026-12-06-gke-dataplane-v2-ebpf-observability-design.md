---
slug: gke-dataplane-v2-ebpf-observability
kind: spec
status: approved
---

# Spec: GKE Dataplane V2 (eBPF / Hubble) Observability & Network Telemetry (Milestone 013)

**Linked Intent**: [`docs/intent/2026-12-06-gke-dataplane-v2-ebpf-observability-intent.md`](../intent/2026-12-06-gke-dataplane-v2-ebpf-observability-intent.md)  
**Author**: @architect  
**Date**: 2026-12-06  
**Status**: Approved (2026-12-06)  

---

## 1. Overview & Scope

- **Summary**: Deliver capability-gated GKE Dataplane V2 (and compatible upstream Cilium/Hubble) eBPF observability across three incremental phases inside `kais` (`kaiscore`, `kais-cli`, `internal/tui`, `cmd/kais-tui`):
  - **Phase 1 (Zero-Config DPv2 Awareness)**: Mixed-version API discovery (`ServerGroupsAndResources` scanning all `APIGroup.Versions`), `ServerCapabilities` DPv2 capability detection, version-agnostic pure-Go prebaked views (`:fqdnnp`, `:netlog`, `:sneg`), `BlastRadiusGraph` `FQDNNetworkPolicy` and `anetd` node awareness, and 3 Turn-0 analyzers (`anetd_datapath_health`, `fqdn_network_policy_audit`, `dpv2_observability_readiness`).
  - **Phase 2 (Kernel eBPF Network Signals & `:dash net` Upgrade)**: Optional `engine.NetworkTelemetryProvider` interface, `CheckAccess` subresource splitting (`pods/proxy`), `CanI`-gated bounded node-scoped `anetd:9965/metrics` Prometheus text scraper (with GMP `MCPPresetPrometheus` fallback documentation), `AppPerformanceReport.NetworkSignals`, upgraded `:dash net` 4-KPI cockpit, and `dpv2_drop_anomaly` Turn-0 analyzer.
  - **Phase 3 (Live Hubble Flow Topology & Kopilot Remediation)**: Provider-neutral `engine.NetworkFlowProvider` implemented via lean manual `observer.GetFlows` protobuf stubs over already-linked `google.golang.org/grpc` (decoupled from Milestone 006 `pkg/remote`), plus read-only `MCPPresetHubble` (`preset: "hubble"`), runtime flow and FQDN edges on `BlastRadiusGraph`, `:flows` drilldown view with `Trace Drops` chip, System 2 `get_network_flows` & `get_dataplane_signals` tools, and `network-policy-blackhole/SKILL.md` runbook upgrade.
- **Target Users**: GKE Autopilot, GKE Standard, and Cilium/Hubble Kubernetes SREs and platform/network operators using `kais-tui` or `kais-cli`.
- **In Scope**:
  1. Pure-Go contracts (`kaiscore/pkg/engine/contracts.go`, `tables.go`, `table_registry.go`, `views.go`): `GVR` constants for `networking.gke.io`, extended `ServerCapabilities`, optional `NetworkTelemetryProvider` / `NetworkFlowProvider` interfaces (preserving all existing `ClusterReader` stubs), `NetworkSignals` / `FlowSnapshot` / `NetworkFlow` structs, `clusterScopedResources["networkloggings"] = true`, 3 version-agnostic `viewRegistry` defs (`26 -> 29` built-in views), and updated `FormatPerfView` / `FormatDashNetView` / `FormatFlowsView`.
  2. Discovery, RBAC & Scrapers (`kaiscore/pkg/k8s/client.go`, `discovery.go`, `direct.go`, new `dpv2_metrics.go`, `hubble_flows.go`): query all `g.Versions` in `restHelper.ServerGroupsAndResources` (`client.go:128-145`), split subresources in `restHelper.CheckAccess` (`client.go:187-201`), DPv2 capability detection + aliases (`discovery.go:46-264`), `CanI`-gated node-scoped `anetd:9965/metrics` Prom text parser, and lean gRPC `hubble-relay` flow client.
  3. Health, Signals & Topology (`kaiscore/pkg/health/`, `kaiscore/pkg/signals/`, `kaiscore/pkg/graph/`): candidate-version + cross-namespace RBAC analyzer execution (`runner.go`), 4 deterministic DPv2 analyzers (`anetd_datapath_health`, `fqdn_network_policy_audit`, `dpv2_observability_readiness`, `dpv2_drop_anomaly`, bringing total built-in analyzers from `13` -> `17`), workload `NetworkSignals` enrichment (`signals/collector.go:30-244`), and `FQDNNetworkPolicy` / `anetd` / runtime flow graph integration (`graph/builder.go:44-599`).
  4. Orchestrator, Config, Agent, CLI & TUI (`pkg/orchestrator`, `pkg/config`, `pkg/agent`, `skills`, `cmd/kais-cli`, `internal/tui`): `:flows` handler, `:dash net` live telemetry integration, `MCPPresetHubble` preset (`http` & `stdio`), System 2 read-only tools & `SKILL.md` update, telemetry/query/header scrubbing across `scrubViewSpec` & `buildGroundedPrompt`, CLI subcommands/renderers, and TUI `commands.go` / `views.go` updates preserving the exact `40/40` `HelpSections` ceiling (`keymap.go:414-450`).
- **Out of Scope**:
  - Invoking `gcloud` or cloud APIs to enable `--enable-dataplane-v2-metrics` or `--enable-dataplane-v2-flow-observability`.
  - Auto-creating or mutating `PodMonitoring`, `ClusterPodMonitoring`, `NetworkLogging`, or `FQDNNetworkPolicy` resources (all writes remain strictly gated by `PolicyGate` + `DryRunAll` + HITL).
  - Raw packet capture (`tcpdump` / PCAP export), HTTP payload/body inspection, or collection of URL query strings, cookies, or `Authorization` headers.
  - Direct Google Cloud Logging VPC Flow Logs / GCP `policy-action` API calls outside Kubernetes / MCP boundaries.
  - Importing `github.com/cilium/cilium` or `github.com/prometheus/client_golang` into `go.mod` / `kaiscore/go.mod`.
  - Implementing Milestone 006 (`pkg/remote`) SSH/IAP Auto-PF dialer itself (Milestone 013 provides a clean dialer/endpoint seam without blocking on 006).

### Resolved Design Decisions (Intent Open Questions 1–5)

| Intent Question | Decision | Rationale & Contract Impact |
| :--- | :--- | :--- |
| **Q1. Incremental Delivery Order** | Ship Phases 1 -> 2 -> 3 behind capability flags (`ServerCapabilities`) and optional `ClusterReader` extension interfaces (`NetworkTelemetryProvider`, `NetworkFlowProvider`). | Phase 1 adds zero network scraping or extra dependencies (`0` breaking changes to existing 11 `ClusterReader` test stubs). Phase 2 adds `NetworkTelemetryProvider` + `DegradedSources` fallback. Phase 3 adds `NetworkFlowProvider` + `MCPPresetHubble`. |
| **Q2. Autopilot RBAC vs GMP MCP** | Fix `restHelper.CheckAccess` (`kaiscore/pkg/k8s/client.go:187-201`) to split `resource/subresource` (enabling accurate `pods/proxy` `CanI`). Gate `anetd:9965/metrics` scrapes on `CanI(kube-system, pods/proxy, get)` + `pods` `list`. On `ErrForbidden` (typical on GKE Autopilot) or disabled port, record clean `DegradedSources` entry and guide operators/Kopilot to `MCPPresetPrometheus` (GMP PromQL). | Prevents noisy `403` scrape storms on Autopilot while preserving direct `0`-setup metrics on GKE Standard and permissive clusters. |
| **Q3. Phase 3 Transport vs Milestone 006** | Decouple completely from unbuilt Milestone 006 (`pkg/remote`, status `PROPOSED`). Define `engine.NetworkFlowProvider` implemented by (a) a lean `google.golang.org/grpc` client in `kaiscore/pkg/k8s` using minimal manual `observer.GetFlows` protobuf types (targeting configured/port-forwarded `hubble-relay` address or an optional dialer hook compatible with future `pkg/remote`), and (b) `MCPPresetHubble` (`preset: "hubble"`, `stdio`/`http`) in `pkg/config` + `pkg/agent`. | `go list -deps ./cmd/kais-cli` already includes `google.golang.org/grpc` and `google.golang.org/protobuf` via ADK/genai; minimal protobuf stubs avoid `github.com/cilium/cilium` bloat and keep `kais-cli < 35 MiB`. `MCPPresetHubble` works immediately with `hubble` CLI (`localhost:4245` / `HUBBLE_SERVER`). |
| **Q4. CRD API Version Skew** | Fix `restHelper.ServerGroupsAndResources` (`kaiscore/pkg/k8s/client.go:128-145`) to query every unique version in `g.Versions` instead of only `g.PreferredVersion`. Index all versions in `DiscoveryRegistry.available` (`discovery.go:177`), rank `v1 > v1beta1 > v1alpha3 > v1alpha1` (`discovery.go:352-372`), resolve via `PreferredGVR` across candidate versions (preferring `GVRServiceNetworkEndpointGroups` `v1` over `GVRServiceNetworkEndpointGroupsV1Beta1`, and `GVRFQDNNetworkPolicies` `v1alpha3` over `v1alpha1`), and register `viewRegistry` keyed version-agnostically (`networking.gke.io/<resource>`). | Mixed-version CRD groups like `networking.gke.io` (`FQDNNetworkPolicy` `v1alpha3`/`v1alpha1`, `NetworkLogging` `v1alpha1`, `ServiceNetworkEndpointGroup` `v1`/`v1beta1`) otherwise drop non-preferred resource kinds from discovery. |
| **Q5. Conditional DNS & `httpV2` Signals** | Track `DNSAvailable bool` and `HTTPL7Available bool` explicitly on `NetworkSignals` separate from zero error counts. Render `"-"` / `"n/a (L7 off)"` when disabled, strip L7 URL query strings/headers/bodies at ingress, apply `ScrubInlineKV(ScrubText(...))` before storage/egress, and emit DNS/HTTP anomalies only when those signals are observed active. | Prevents false-positive "0ms / 0% DNS error" assertions when L7/DNS Hubble visibility is disabled and guarantees zero credential leaks from URLs or headers. |

### Alternatives Considered

| Alternative | Decision | Rationale |
| :--- | :--- | :--- |
| **Optional `NetworkTelemetryProvider` & `NetworkFlowProvider` interfaces (`ContextEpochProvider` pattern) + pure-Go Prom text parser + minimal gRPC `observer.GetFlows` stubs** | **Chosen** | Preserves all 11 existing `ClusterReader` test stubs, honors `depguard` Rules 1–3 (`k8s.io/*` and network transport stay inside `kaiscore/pkg/k8s`), adds `0` heavy dependencies (`< 35 MiB` `kais-cli` budget intact), and does not block on Milestone 006. |
| **Add `NetworkTelemetry` / `GetFlows` methods directly onto `engine.ClusterReader`** | **Rejected** | Breaks every mock/fake `ClusterReader` across `pkg/health`, `pkg/signals`, `pkg/graph`, `pkg/orchestrator`, `pkg/agent`, and `cmd/kais-cli` without architectural benefit; optional interfaces match `ContextEpochProvider` (`contracts.go:739-741`) and `PaletteCacheProvider` (`contracts.go:828-830`). |
| **Import `github.com/cilium/cilium` (`api/v1/observer`) and `github.com/prometheus/client_golang` / `common/expfmt`** | **Rejected** | Pulls massive transitive dependency graphs (`cilium` pulls Envoy/Cilium agent dependencies), jeopardizing the hard `< 35 MiB` `kais-cli` binary limit (`Makefile:9,98-106`) and `CGO_ENABLED=0` clean builds. |
| **Block Phase 3 on Milestone 006 (`pkg/remote` Auto-PF)** | **Rejected** | Milestone 006 is `PROPOSED`; coupling Milestone 013 prevents operators using `kubectl port-forward` or `MCPPresetHubble` from consuming live Hubble flows today. A configurable endpoint + dialer hook cleanly bridges 006 later. |
| **Dynamic CRD `additionalPrinterColumns` / server-side `Table` requests for `:fqdnnp`/`:netlog`/`:sneg`** | **Rejected** | Duplicates the rationale declined in Milestone 012: misses semantic condition coloring (`roleCondition`), `:cols`/wide customization, and offline deterministic extraction over `ResourceDoc.Raw`. |

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1 (Phase 1): Zero-Config DPv2 Discovery, Mixed-Version CRDs & Prebaked Views

**As a** GKE Dataplane V2 cluster operator  
**I want to** list `FQDNNetworkPolicy` (`:fqdnnp`), `NetworkLogging` (`:netlog`), and `ServiceNetworkEndpointGroup` (`:sneg`) across any CRD version skew (`v1alpha1`/`v1alpha3`, `v1beta1`/`v1`)  
**So that** I immediately see DPv2 policy state, logging configuration, and NEG sync status with zero cluster add-ons.

#### Scenario 1.1: Mixed-version `networking.gke.io` discovery & prebaked views
```gherkin
Given a cluster advertising networking.gke.io with FQDNNetworkPolicy in v1alpha3 (while PreferredVersion for another resource in networking.gke.io is v1alpha1), NetworkLogging in v1alpha1, and ServiceNetworkEndpointGroup in v1beta1
When DiscoveryRegistry loads via restHelper.ServerGroupsAndResources and the operator runs ":fqdnnp -n prod", ":netlog -n prod", ":sneg -n prod", or equivalent "kais-cli" subcommands
Then ServerCapabilities sets DataplaneV2=true, FQDNNetworkPolicy=true, and NetworkLogging=true
And DiscoveryRegistry indexes every version in APIGroup.Versions so PreferredGVR resolves each CRD regardless of group PreferredVersion skew
And ":fqdnnp" renders compact columns "[NAMESPACE,] NAME, POD-SELECTOR, FQDNS, PORTS, AGE" (with wide adding "EGRESS-RULES", "LABELS")
And ":netlog" treats "networkloggings" as cluster-scoped (ignoring "-n prod" and "-A" and omitting "NAMESPACE") rendering "NAME, ALLOW-LOG, DENY-LOG, DELEGATE, CONDITION, AGE"
And ":sneg" renders "[NAMESPACE,] NAME, NEGS, ZONES, SYNCED, AGE" (with wide adding "TYPE", "LABELS") and colors "SYNCED" via roleCondition
```

#### Scenario 1.2: Missing CRDs (404), RBAC Forbidden (403), Nil/Malformed `Raw`, and `views.yaml` Override
```gherkin
Given a cluster where networking.gke.io CRDs are absent (404 NotFound), forbidden (403 RBAC), or return malformed/nil Raw fields, OR a user ~/.config/kais/views.yaml overrides columns for "networking.gke.io/v1alpha3/fqdnnetworkpolicies"
When listing ":fqdnnp", ":netlog", or ":sneg" via orchestrator or kais-cli
Then missing/forbidden errors propagate cleanly without panicking or falling back to mock data
And malformed or nil Raw entries render "-" safely with zero panics and normal RowSeverity
And valid views.yaml overrides apply while preserving Secret metadata allowlist rules
```

### Story 2 (Phase 1 & 2): Turn-0 Deterministic DPv2 Analyzers & Topology Correlation

**As a** platform SRE investigating silent connection drops or node datapath issues  
**I want** deterministic Turn-0 health analyzers (`0` LLM tokens) and `BlastRadiusGraph` edges covering `anetd`, `FQDNNetworkPolicy`, DPv2 observability readiness, and eBPF drop anomalies  
**So that** datapath outages, zero-pod policies, missing CoreDNS egress, and active `POLICY_DENIED`/`CT_MAP_FULL` spikes surface automatically in `:health` and `:dash net`.

#### Scenario 2.1: DPv2 analyzers emit correlated findings and extend `BlastRadiusGraph`
```gherkin
Given a DPv2 cluster where:
  - kube-system DaemonSet/Pod "anetd-node1" on node "gke-node-1" is CrashLoopBackOff (hosting workload pod "payments-1")
  - FQDNNetworkPolicy "api-egress" in "prod" restricts egress without allowing UDP/TCP 53 CoreDNS (and no companion NetworkPolicy permits port 53) or matches zero pods
  - NetworkLogging "default" has deny.log=false or DPv2 observability telemetry is partially disabled
  - (Phase 2) anetd:9965/metrics reports active POLICY_DENIED drops (> 0/s) or CT_MAP_FULL pressure on node "gke-node-1"
When health.Runner.Run(ctx, "prod") and graph.Builder.Build(ctx, "prod") execute
Then anetd_datapath_health emits SeverityCritical correlated via BlastRadiusGraph "Pod -> Node <-[datapath-on]- anetd" to affected workloads on "gke-node-1"
And fqdn_network_policy_audit emits SeverityWarning findings for zero-pod selection and missing CoreDNS port 53 egress
And dpv2_observability_readiness surfaces NetworkLogging state and DPv2 metrics/Hubble Relay availability
And (Phase 2) dpv2_drop_anomaly emits SeverityCritical on CT_MAP_FULL or sustained POLICY_DENIED drops and SeverityWarning on elevated TCP RST spikes
```

#### Scenario 2.2: Non-DPv2 clusters & `kube-system` RBAC `403` isolation
```gherkin
Given a non-DPv2 cluster (DataplaneV2=false, no networking.gke.io CRDs) OR a namespace-scoped GKE operator who has list RBAC in "prod" but receives RBAC denied (403) in "kube-system"
When health.Runner.Run(ctx, "prod") executes all built-in analyzers
Then DPv2-only analyzers report AnalyzerSkippedAPI (when CRDs/DPv2 absent) or AnalyzerSkippedRBAC (when kube-system RBAC is denied) cleanly
And existing namespace-scoped analyzers in "prod" complete normally without AnalyzerError or artificial HealthReport.Score penalties
```

### Story 3 (Phase 2): Node-Scoped `anetd:9965/metrics`, `CanI` Subresource Guard & `:dash net` / `perf`

**As an** SRE diagnosing latency or packet drops on a workload  
**I want** `perf` and `:dash net` to collect node-scoped `anetd:9965/metrics` Prometheus counters when permitted by `CanI` and degrade gracefully with GMP guidance on Autopilot  
**So that** kernel drop reasons, TCP `RST` rates, and conntrack health appear alongside container metrics without overloading the cluster.

#### Scenario 3.1: `CanI`-gated node-scoped `anetd` scrape, Prom parser & `:dash net` KPIs
```gherkin
Given a DPv2 cluster where workload "checkout" pods run on node "gke-node-1", CanI(ctx, "kube-system", pods/proxy, "", "get") splits resource="pods" and subresource="proxy" returning allowed=true, and anetd pod on "gke-node-1" serves Prometheus exposition text on port 9965
When running "perf checkout -n prod" or ":dash net -n prod"
Then the scraper fetches /api/v1/namespaces/kube-system/pods/<anetd-pod>:9965/proxy/metrics strictly for node(s) hosting target workload pods (bounded concurrency <= 4, timeout <= 2s, body <= 2 MiB)
And AppPerformanceReport.NetworkSignals populates EgressFlowsPerSec, IngressFlowsPerSec, DropRatePerSec, TopDropReason ("POLICY_DENIED"), TCPRSTRatePerSec, ConntrackUsagePct, and sets DNSAvailable/HTTPL7Available flags accurately
And ":dash net" renders <= 4 CockpitKPIs ("POLICY DROPS/S", "TCP RST/S", "ANETD HEALTH", "ZERO-EP SVCS") and <= 4 ActionChips passing ViewSpec.Validate()
```

#### Scenario 3.2: Autopilot `403`, Disabled Metrics Port, Malformed Text & Timeout Degradation
```gherkin
Given a GKE Autopilot cluster returning CanI=false / 403 Forbidden on kube-system pods/proxy, OR an anetd pod returning 404/timeout (> 2s), OR truncated/malformed/oversized (> 2 MiB) Prometheus exposition text
When running "perf checkout -n prod" or ":dash net -n prod"
Then the scraper does not issue forbidden proxy requests when CanI returns false and does not crash on malformed/oversized metrics
And AppPerformanceReport.DegradedSources and CockpitSummary.DegradedSources record a scrubbed diagnostic note (identifying RBAC/disabled port and suggesting MCPPresetPrometheus / GMP PromQL)
And all other CPU/memory/HPA/PDB/log metrics in "perf" and existing L7/NetPol/TLS checks in ":dash net" continue operating cleanly
```

### Story 4 (Phase 3): Live Hubble Flow Topology, `MCPPresetHubble`, `:flows` & Kopilot Tools

**As an** SRE triaging dropped connections end-to-end  
**I want** live Hubble flow edges in `:dash topo`/`:dash net`, a `:flows` drilldown view, a `MCPPresetHubble` preset, and read-only Kopilot tools backed by an updated `network-policy-blackhole` skill  
**So that** I can pinpoint exact source/destination/FQDN verdicts and remediate safely with `DryRunAll` HITL approval.

#### Scenario 4.1: Lean gRPC `NetworkFlowProvider`, `MCPPresetHubble`, `:flows` & `SKILL.md`
```gherkin
Given a cluster with Hubble Relay reachable over configured/forwarded gRPC endpoint (OR a read-only MCPPresetHubble server configured in kais.yaml)
When the operator invokes ":flows -n prod", clicks the "Trace Drops" chip on ":dash net", opens ":dash topo", or asks Kopilot to diagnose packet drops on "checkout"
Then NetworkFlowProvider.GetFlows streams bounded sanitized flows into ":flows" ("TIME", "VERDICT", "DIRECTION", "SOURCE", "DESTINATION", "L4/L7", "REASON")
And BlastRadiusGraph overlays runtime flow edges and external FQDN nodes (marking DROPPED / POLICY_DENIED edges Broken=true) without blocking on Milestone 006 pkg/remote
And MCPPresetHubble exposes read-only tools (never using unsafe standalone token "drop" in read-only tool names) honoring airgap/env/Setpgid rules
And System 2 tools "get_network_flows" and "get_dataplane_signals" plus updated "network-policy-blackhole/SKILL.md" inspect kernel verdicts before any "propose_resource_patch" DryRunAll HITL flow
```

#### Scenario 4.2: Strict `SafeProjection` Privacy, Conditional L7 & Downstream Failure Handling
```gherkin
Given Hubble L7 flows containing URL paths with sensitive query strings (?token=secret123), Authorization headers, or pod IPs and external FQDNs, OR an unreachable/timed-out hubble-relay endpoint, OR Hubble DNS/httpV2 tracking disabled
When telemetry is projected through NetworkFlowProvider, AppPerformanceReport, System 1, System 2, or audit.jsonl
Then HTTP query strings, headers, cookies, and packet bodies are stripped at ingress and never stored or transmitted
And all flow summaries, warnings, FQDNs, and signals pass `redact.Scrubber` (`ScrubInlineKV` + `ScrubText`) inside `scrubViewSpec` (`kaiscore/pkg/agent/callbacks.go:416-476`, covering `Performance`, `Graph`, and `Cockpit`) and `buildGroundedPrompt`, while CRD `get_resource` uses `Scrubber.Project` respecting `RedactionMode` (`kaiscore/pkg/redact/project.go:185,276`)
And disabled L7/DNS tracking sets DNSAvailable=false / HTTPL7Available=false and renders "-" or "n/a (L7 off)" instead of false 0-error claims
And unreachable hubble-relay or airgap violations degrade gracefully in DegradedSources / ViewSpec.Warnings without aborting Analyze or breaking CLI/TUI
```

### Story 5: TUI Ceilings, Architectural Firewalls & Build Budget

**As a** `kais` maintainer  
**I want** all new commands, views, and gRPC/Prometheus additions to preserve TUI Help ceilings, `depguard` firewalls, and binary size budgets  
**So that** `make verify`, `make eval`, and `make build-cli` stay green.

#### Scenario 5.1: `40/40` Help Ceiling, `depguard` Rules 1–3 & `< 35 MiB` `kais-cli` Budget
```gherkin
Given the full Milestone 013 implementation across kaiscore/, internal/tui/, and cmd/kais-tui/
When running "make verify", "make eval", and "CGO_ENABLED=0 make build-cli"
Then RenderHelpOverlay stays at exact TotalLines == 40 (96x44) and RenderHelpCommands(theme, 40, 34) includes "fqdnnp", "netlog", "sneg", and "flows" without clipping
And go.mod / kaiscore/go.mod import zero cilium or prometheus client packages, 3-rule depguard + firewall_test.go pass with 0 violations, and bin/kais-cli remains strictly < 35 MiB
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram (Mermaid)

```mermaid
flowchart LR
  TUI["cmd/kais-tui & internal/tui\n(:fqdnnp/:netlog/:sneg/:flows, :dash net,\nperf NetworkSignals, 40/40 Help)"] --> Orch["kaiscore/pkg/orchestrator\n(ResolveGVR, :flows, :dash net, views_state)"]
  CLI["kaiscore/cmd/kais-cli\n(fqdnnp, netlog, sneg, flows, perf, dash)"] --> Orch
  Agent["kaiscore/pkg/agent\n(get_network_flows, get_dataplane_signals,\nMCPPresetHubble + scrubViewSpec)"] --> Engine["kaiscore/pkg/engine\n(ServerCapabilities, NetworkTelemetryProvider,\nNetworkFlowProvider, 29-view registry)"]
  Orch --> Health["kaiscore/pkg/health\n(17 Analyzers incl. 4 DPv2)"]
  Orch --> Signals["kaiscore/pkg/signals\n(NetworkSignals enrichment)"]
  Orch --> Graph["kaiscore/pkg/graph\n(anetd/FQDN/Flow edges)"]
  Orch --> Engine
  Health --> Engine
  Signals --> Engine
  Graph --> Engine
  Agent --> Signals
  Agent --> Graph
  Agent --> Redact["kaiscore/pkg/redact\n(SafeProjection + ScrubInlineKV)"]
  Orch --> K8s["kaiscore/pkg/k8s\n(Multi-Ver Discovery, pods/proxy CanI,\nNode-Scoped anetd:9965 Parser,\nLean gRPC Hubble Client)"]
  Agent --> K8s
  Agent --> Cfg["kaiscore/pkg/config\n(MCPPresetHubble + views.yaml)"]
  K8s --> Cluster["GKE DPv2 Cluster\n(networking.gke.io CRDs, anetd:9965, hubble-relay)"]
  Agent --> ExtMCP["Optional MCP\n(GMP Prometheus / Hubble stdio|http)"]
```

Architectural firewall invariants preserved (`.golangci.yml:29-101`, `kaiscore/pkg/engine/firewall_test.go:26-96`, `internal/tui/firewall_test.go:36-87`):
- **Rule 1**: Zero `derailed/k9s`, `tview`, `tcell`, `charmbracelet`, or `charm.land` imports inside `kaiscore/**`.
- **Rule 2**: Zero `k8s.io/*` imports outside `kaiscore/pkg/{k8s,remote}` (pure-Go Prometheus exposition parser and lean gRPC/protobuf Hubble client live strictly inside `kaiscore/pkg/k8s`, leaving `pkg/engine`, `pkg/health`, `pkg/signals`, `pkg/graph`, `pkg/orchestrator`, and `internal/tui` free of `k8s.io/*` and network transport imports).
- **Rule 3**: Zero `google.golang.org/{adk,genai}` imports outside `kaiscore/pkg/agent/**`.
- **Layering**: Zero `pkg/agent <-> pkg/orchestrator` cross-imports; zero `pkg/k8s` or `pkg/agent` imports in `internal/tui`.

### 3.2 Sequence Diagrams (Complex Flows)

#### 3.2.1 Phase 1 & 2: Capability Detection, `CanI` Subresource Check & Node-Scoped `anetd` Scrape vs Autopilot Fallback

```mermaid
sequenceDiagram
  autonumber
  actor Operator
  participant Surface as TUI / kais-cli
  participant Orch as pkg/orchestrator
  participant Signals as pkg/signals Collector
  participant K8s as pkg/k8s (DirectReader + restHelper)
  participant Cluster as K8s API / anetd:9965
  participant MCP as MCPPresetPrometheus (GMP)

  Operator->>Surface: perf <workload> -n prod OR :dash net -n prod
  Surface->>Orch: Dispatch(Action)
  Orch->>Signals: AnalyzeWorkload(ctx, "prod", workload)
  Signals->>K8s: Capabilities(ctx) [multi-version APIGroup.Versions scan]
  K8s-->>Signals: ServerCapabilities{DataplaneV2: true, ...}
  alt Reader implements engine.NetworkTelemetryProvider
    Signals->>K8s: NetworkSignals(ctx, NetworkSignalsQuery{Namespace, NodeNames})
    K8s->>K8s: CanI(ctx, "kube-system", GVR{Resource:"pods/proxy"}, "", "get")
    Note over K8s: CheckAccess splits "pods/proxy" -> resource="pods", subresource="proxy"
    alt CanI allowed == true
      K8s->>Cluster: List kube-system pods (fieldSelector spec.nodeName=<targetNode>, labelSelector k8s-app=anetd)
      K8s->>Cluster: GET /api/v1/namespaces/kube-system/pods/<anetd>:9965/proxy/metrics (timeout <= 2s, cap 2 MiB)
      alt 200 OK valid Prometheus text
        Cluster-->>K8s: Exposition counters (hubble_drop_total, hubble_tcp_flags_total, pod_flow_*)
        K8s-->>Signals: NetworkSignals{Available: true, ...}
      else 404 / Timeout / Malformed text
        Cluster-->>K8s: Error
        K8s-->>Signals: NetworkSignals{Available: false, DegradedReason: "anetd metrics unavailable..."}
      end
    else CanI allowed == false (GKE Autopilot RBAC)
      K8s-->>Signals: NetworkSignals{Available: false, DegradedReason: "kube-system pods/proxy denied; use GMP Prometheus MCP"}
    end
  end
  Signals-->>Orch: AppPerformanceReport{NetworkSignals, DegradedSources}
  Orch-->>Surface: ViewSpec (<=4 KPIs, <=4 Chips)
  opt Kopilot deep follow-up when direct scrape degraded
    Operator->>Surface: Ask Kopilot about drops
    Surface->>MCP: PromQL via MCPPresetPrometheus (GMP)
  end
```

#### 3.2.2 Phase 3: Live Hubble Flow Retrieval, `SafeProjection` Scrubbing & Kopilot Remediation

```mermaid
sequenceDiagram
  autonumber
  actor Operator
  participant Surface as TUI (:flows / Kopilot) / CLI
  participant Orch as pkg/orchestrator
  participant K8s as pkg/k8s NetworkFlowProvider
  participant Relay as hubble-relay (gRPC / MCPPresetHubble)
  participant Agent as pkg/agent (Kopilot + CallbackGuard)
  participant Policy as pkg/policy (DryRunAll + HITL)

  Operator->>Surface: :flows <target> -n prod OR click "Trace Drops" chip
  Surface->>Orch: Dispatch(":flows ...")
  Orch->>K8s: GetFlows(ctx, FlowQuery{Namespace, Pod, Verdict, Limit})
  K8s->>Relay: gRPC observer.GetFlows (or MCPPresetHubble via Kopilot)
  alt Relay reachable
    Relay-->>K8s: Bounded flow batch (L3/L4/DNS/HTTP metadata)
    Note over K8s: Strip L7 query strings, headers & packet bodies at ingress
    K8s-->>Orch: FlowSnapshot{Flows, DNSAvailable, HTTPL7Available}
    Orch->>Orch: Scrub cells via Redact.Scrubber -> ViewDynamicTable
    Orch-->>Surface: Render ":flows" table
  else Relay unreachable / disabled / airgap-blocked
    Relay-->>K8s: Error / Unavailable
    K8s-->>Orch: FlowSnapshot{Available: false, DegradedReason}
    Orch-->>Surface: Graceful degraded banner + DegradedSources (no panic)
  end
  opt Kopilot Remediation ("Fix policy drop on checkout")
    Operator->>Agent: Ask Kopilot
    Agent->>K8s: get_network_flows / get_dataplane_signals (read-only)
    Agent->>Agent: BeforeToolCallback + scrubViewSpec + network-policy-blackhole SKILL.md
    Agent->>Policy: propose_resource_patch (Server-Side DryRunAll + HITL)
    Policy-->>Operator: DiffConfirmationView (approve/reject keyboard HITL)
  end
```

### 3.3 Data Models & Public Contracts

#### A. Pure-Go Engine Contracts (`kaiscore/pkg/engine/contracts.go`)
1. **New GVR Constants** (alongside existing constants at `contracts.go:33-70`):
   - `GVRFQDNNetworkPolicies = GVR{Group: "networking.gke.io", Version: "v1alpha3", Resource: "fqdnnetworkpolicies"}`
   - `GVRFQDNNetworkPoliciesV1Alpha1 = GVR{Group: "networking.gke.io", Version: "v1alpha1", Resource: "fqdnnetworkpolicies"}`
   - `GVRNetworkLoggings = GVR{Group: "networking.gke.io", Version: "v1alpha1", Resource: "networkloggings"}`
   - `GVRServiceNetworkEndpointGroups = GVR{Group: "networking.gke.io", Version: "v1", Resource: "servicenetworkendpointgroups"}`
   - `GVRServiceNetworkEndpointGroupsV1Beta1 = GVR{Group: "networking.gke.io", Version: "v1beta1", Resource: "servicenetworkendpointgroups"}`
2. **Extend `ServerCapabilities`** (`contracts.go:137-150`, keeping existing 12 JSON fields intact):
   - `DataplaneV2 bool` (`json:"dataplaneV2"`) — set when `networking.gke.io` CRDs (`FQDNNetworkPolicy` / `NetworkLogging` / `ServiceNetworkEndpointGroup`) are discovered.
   - `FQDNNetworkPolicy bool` (`json:"fqdnNetworkPolicy"`)
   - `NetworkLogging bool` (`json:"networkLogging"`)
   - `HubbleRelay bool` (`json:"hubbleRelay"`) — set lazily or via explicit probe when `hubble-relay` service/port-forward or configured relay endpoint is detected (never blocks cold-start `DiscoveryRegistry.Capabilities()` with `kube-system` / `gke-managed-dpv2-observability` RBAC errors).
3. **Optional Provider Interfaces** (following `ContextEpochProvider` at `contracts.go:739-741` and `PaletteCacheProvider` at `contracts.go:828-830`; `ClusterReader` at `contracts.go:195-208` stays unchanged):
   ```go
   type NetworkSignalsQuery struct {
       Namespace string
       NodeNames []string // Bounded set of nodes hosting target workload pods; empty => bounded sample (<= 4 nodes)
       PodNames  []string // Optional target pod filter
   }

   type DropReasonCount struct {
       Reason    string  `json:"reason"`
       Direction string  `json:"direction,omitempty"` // ingress | egress | unknown
       RatePerS  float64 `json:"ratePerSec,omitempty"`
       Total     uint64  `json:"total"`
   }

   type NetworkSignals struct {
       Available         bool              `json:"available"`
       Source            string            `json:"source,omitempty"` // anetd-metrics | gmp-mcp | unavailable
       EgressFlowsPerS   float64           `json:"egressFlowsPerSec,omitempty"`
       IngressFlowsPerS  float64           `json:"ingressFlowsPerSec,omitempty"`
       DropRatePerS      float64           `json:"dropRatePerSec,omitempty"`
       TCPRSTRatePerS    float64           `json:"tcpRstRatePerSec,omitempty"`
       ICMPRatePerS      float64           `json:"icmpRatePerSec,omitempty"`
       ConntrackUsagePct float64           `json:"conntrackUsagePct,omitempty"`
       BPFMapPressurePct float64           `json:"bpfMapPressurePct,omitempty"`
       TopDropReasons    []DropReasonCount `json:"topDropReasons,omitempty"`
       DNSAvailable      bool              `json:"dnsAvailable"`
       DNSErrorRatePerS  float64           `json:"dnsErrorRatePerSec,omitempty"`
       HTTPL7Available   bool              `json:"httpL7Available"`
       HTTP5xxRatePerS   float64           `json:"http5xxRatePerSec,omitempty"`
       HTTPP95Ms         float64           `json:"httpP95Ms,omitempty"`
       HealthyAnetdPods  int               `json:"healthyAnetdPods,omitempty"`
       TotalAnetdPods    int               `json:"totalAnetdPods,omitempty"`
       ScrapedNodes      int               `json:"scrapedNodes,omitempty"`
       DegradedReason    string            `json:"degradedReason,omitempty"`
   }

   type NetworkTelemetryProvider interface {
       NetworkSignals(ctx context.Context, q NetworkSignalsQuery) (*NetworkSignals, error)
   }

   type FlowQuery struct {
       Namespace string `json:"namespace,omitempty"`
       Workload  string `json:"workload,omitempty"`
       Pod       string `json:"pod,omitempty"`
       Verdict   string `json:"verdict,omitempty"` // "" (all) | DROPPED | FORWARDED | ERROR
       Limit     int    `json:"limit,omitempty"`   // bounded <= 200
   }

   type NetworkFlow struct {
       Timestamp   time.Time `json:"timestamp"`
       Verdict     string    `json:"verdict"`     // FORWARDED | DROPPED | AUDIT | ERROR
       Direction   string    `json:"direction"`   // INGRESS | EGRESS | UNKNOWN
       Source      string    `json:"source"`      // ns/pod or IP/CIDR or external
       Destination string    `json:"destination"` // ns/pod, svc, FQDN, or IP
       Protocol    string    `json:"protocol"`    // TCP | UDP | ICMPv4 | DNS | HTTP
       Port        int       `json:"port,omitempty"`
       L7Summary   string    `json:"l7Summary,omitempty"` // scrubbed method+path (no query/headers) or DNS qname/rcode
       DropReason  string    `json:"dropReason,omitempty"`
   }

   type FlowSnapshot struct {
       Available       bool          `json:"available"`
       Source          string        `json:"source,omitempty"` // hubble-grpc | hubble-mcp | unavailable
       DNSAvailable    bool          `json:"dnsAvailable"`
       HTTPL7Available bool          `json:"httpL7Available"`
       Flows           []NetworkFlow `json:"flows,omitempty"`
       DegradedReason  string        `json:"degradedReason,omitempty"`
   }

   type NetworkFlowProvider interface {
       GetFlows(ctx context.Context, q FlowQuery) (*FlowSnapshot, error)
   }

   // AirgapConfigurable optionally propagates --airgapped runtime policy to ClusterReader
   // and ContextManager implementations without altering existing 2-arg test factory signatures.
   type AirgapConfigurable interface {
       SetAirgapped(airgapped bool)
   }
   ```
4. **Extend `AppPerformanceReport`** (`contracts.go:348-373`): Add `NetworkSignals *NetworkSignals` (`json:"networkSignals,omitempty"`).

#### B. Prebaked `viewRegistry` & Cluster Scope (`kaiscore/pkg/engine/tables.go`, `table_registry.go`)
1. `clusterScopedResources` (`tables.go:38-56`): Add `"networkloggings": true`. `fqdnnetworkpolicies` and `servicenetworkendpointgroups` remain namespaced (`false`).
2. `viewRegistry` (`table_registry.go:244-271`): Register 3 version-agnostic `networking.gke.io/<resource>` entries (`26 -> 29` built-in views) using strict type assertions (`strictStringAt`, `strictSliceAt`, `strictConditionStatus` at `table_registry.go:1875-1955`):

| Registry Key | Columns (`Name` / `Align` / `Default` / `Wide` / `Sort`) | Extraction & `RowSeverity` Contract |
| :--- | :--- | :--- |
| `"networking.gke.io/fqdnnetworkpolicies"` | `NAMESPACE` (default, hidden single-NS), `NAME` (fixed, default), `POD-SELECTOR` (default), `FQDNS` (default), `PORTS` (default), `AGE` (right, default), `EGRESS-RULES` (right/int, wide), `LABELS` (wide). Default sort: `NAME:asc`. | `POD-SELECTOR`: sorted `k=v` from `spec.podSelector.matchLabels` + compact `matchExpressions` (`-` if empty). `FQDNS`: distinct declaration-ordered strings across `spec.egress[*].to[*].fqdns[*]` (`-` if none). `PORTS`: distinct `<proto>:<port>` across `spec.egress[*].ports[*]` (`-` if none). `EGRESS-RULES`: `len(spec.egress)` integer (`-` if absent/empty). `RowSeverity`: `SeverityWarning` only when `egress, ok := strictSliceAt(d.Raw, "spec", "egress"); ok && len(egress) == 0` (nil/malformed `Raw` returns `""`). |
| `"networking.gke.io/networkloggings"` | `NAME` (fixed, default), `ALLOW-LOG` (default), `DENY-LOG` (default), `DELEGATE` (default), `CONDITION` (default), `AGE` (right, default), `LABELS` (wide). Default sort: `NAME:asc`. *(Cluster-scoped: omits `colNS()`).* | `ALLOW-LOG` / `DENY-LOG`: strict boolean formatting `"true"` / `"false"` from `spec.cluster.{allow,deny}.log` (`-` if unset). `DELEGATE`: `"allow+deny"`, `"allow"`, `"deny"`, `"none"`, or `"-"`. `CONDITION`: check `Ready` condition first (`"True"` / `"False"` / `"Unknown"` for `roleCondition` green/red/yellow); if `Ready` is absent and `Error` condition exists, format `"Error=True"` / `"Error=False"` / `"Error=Unknown"` (preventing healthy `Error=False` from coloring red under `roleCondition`). `RowSeverity`: `SeverityCritical` when `Ready == "False"` or `Error == "True"`; `SeverityWarning` when `Ready == "Unknown"`, `Error == "Unknown"`, or `DENY-LOG == "false"`; `""` otherwise. |
| `"networking.gke.io/servicenetworkendpointgroups"` | `NAMESPACE` (default, hidden single-NS), `NAME` (fixed, default), `NEGS` (right/int, default), `ZONES` (default), `SYNCED` (default), `AGE` (right, default), `TYPE` (wide), `LABELS` (wide). Default sort: `NAME:asc`. | `NEGS`: count of `status.networkEndpointGroups[*]` (`-` if absent). `ZONES`: distinct short zone names from `status.networkEndpointGroups[*].zones` (or parsed zone segment from `selfLink`, `-` if none). `SYNCED`: strict condition status checking `Synced` / `Initialized` / `Ready` (`-` if none). `TYPE`: distinct `networkEndpointType` strings (`-` if none). `RowSeverity`: `SeverityCritical` if `SYNCED == "False"`, `SeverityWarning` if `SYNCED == "Unknown"`, else `""`. |

#### C. K8s Discovery, RBAC & Scrapers (`kaiscore/pkg/k8s/`)
1. **Multi-Version API Discovery Fix (`kaiscore/pkg/k8s/client.go:113-147`, `discovery.go:158-161`)**:
   - In `restHelper.ServerGroupsAndResources()`, iterate over every `APIGroupVersion` in `g.Versions` (falling back to `g.PreferredVersion` if `g.Versions` is empty, deduplicating `gv` strings per group) so mixed-version groups like `networking.gke.io` populate all available CRD versions into `lists`.
   - In `DiscoveryRegistry.ensureLoaded` (`discovery.go:158-161`), query `ServerGroupsAndResources()` first (falling back to `ServerPreferredResources()` when empty) so `DiscoverySource` implementations that expose mixed versions only in `ServerGroupsAndResources()` index all CRD versions reliably.
2. **`CanI` Subresource Splitting (`kaiscore/pkg/k8s/client.go:187-201`)**:
   - Inside `restHelper.CheckAccess`, split `gvr.Resource` via `res, sub, hasSub := strings.Cut(gvr.Resource, "/")`; populate `"resource": res` and conditionally `"subresource": sub` when `hasSub`.
3. **DPv2 Aliases & Capabilities (`kaiscore/pkg/k8s/discovery.go:46-264`)**:
   - Add offline and live discovery entries (preserving `gvrVersionRank` where `v1 > v1beta1 > v1alpha3 > v1alpha1` at `discovery.go:352-372`):
     - `"fqdnnp"`, `"fqdnnetworkpolicy"`, `"fqdnnetworkpolicies"`, `"fqdnnetworkpolicies.networking.gke.io"` -> `engine.GVRFQDNNetworkPolicies`
     - `"netlog"`, `"networklogging"`, `"networkloggings"`, `"networkloggings.networking.gke.io"` -> `engine.GVRNetworkLoggings`
     - `"sneg"`, `"servicenetworkendpointgroup"`, `"servicenetworkendpointgroups"`, `"servicenetworkendpointgroups.networking.gke.io"` -> `engine.GVRServiceNetworkEndpointGroups`
   - In `ensureLoaded`, set `caps.FQDNNetworkPolicy`, `caps.NetworkLogging`, and `caps.DataplaneV2 = true` when `gv.Group == "networking.gke.io"` is present.
   - Expose a non-blocking Hubble Relay probe helper (`DetectHubbleRelay` / service probe on `gke-managed-dpv2-observability` & `kube-system` or configured endpoint) that never blocks `Capabilities()` on RBAC failures.
4. **Pure-Go Prometheus Text Parser & `anetd:9965/metrics` Scraper (`kaiscore/pkg/k8s/`)**:
   - Implement `(*DirectReader).NetworkSignals(ctx, q)` (inherited by `InformerReader` via embedded `*DirectReader` at `informer.go:45-46`):
     1. Check `CanI(ctx, "kube-system", engine.GVR{Version: "v1", Resource: "pods"}, "", "list")` and `CanI(ctx, "kube-system", engine.GVR{Version: "v1", Resource: "pods/proxy"}, "", "get")`. If denied or error, return `NetworkSignals{Available: false, Source: "unavailable", DegradedReason: "kube-system pods/proxy denied (Autopilot RBAC); configure MCPPresetPrometheus for GMP PromQL"}` without issuing proxy HTTP requests.
     2. List `kube-system` `anetd` pods (`labelSelector: "k8s-app=anetd"` or fallback `"app.kubernetes.io/name=anetd"`), filtering strictly to `q.NodeNames` (or capping at 4 nodes when `q.NodeNames` is empty). Count `HealthyAnetdPods` and `TotalAnetdPods`.
     3. Scrape `/api/v1/namespaces/kube-system/pods/<anetdPod>:9965/proxy/metrics` with bounded concurrency (`<= 4`), per-node `2s` timeout, and `io.LimitReader(..., 2<<20)` (`2 MiB` cap; fail-closed on truncation/malformed lines without panicking).
     4. Parse standard Prometheus text exposition format (`metric{label="val",...} value`, handling escaped quotes/backslashes, `# TYPE`/`# HELP` comments, scientific notation, `NaN`/`+Inf` guards) for `pod_flow_egress_flows_count`, `pod_flow_ingress_flows_count`, `hubble_drop_total`, `cilium_drop_count_total`, `hubble_tcp_flags_total`, `hubble_flows_processed_total`, `hubble_port_distribution_total`, `hubble_icmp_total`, `cilium_bpf_map_pressure`, and conntrack map metrics.
     5. Keep an LRU/bounded previous-sample cache on `DirectReader` (keyed by node+context) to compute per-second rates (`DropRatePerS`, `TCPRSTRatePerS`, `EgressFlowsPerS`, `IngressFlowsPerS`) cleanly when multiple scrapes occur, falling back safely to cumulative drop/RST detection when only 1 sample exists (never reporting `NaN` or negative rates across pod restarts).
5. **Lean gRPC `NetworkFlowProvider` & End-to-End `--airgapped` Wiring (`kaiscore/pkg/k8s/`, `kaiscore/cmd/kais-cli/root.go:129-154`, `cmd/kais-tui/root.go:101-112`)**:
   - Implement `(*DirectReader).SetAirgapped(bool)` (`direct.go:44-54`) and `(*KubeContextManager).SetAirgapped(bool)` (`context.go:30-39`, propagating to any current reader and newly built readers in `Current()`/`SwitchContext()`), both satisfying `engine.AirgapConfigurable`.
   - Call `SetAirgapped(cfg.Airgapped)` on resolved `mgr` and `reader` inside `kais-cli` `buildOrch` (`kaiscore/cmd/kais-cli/root.go:129-154`) and `kais-tui` (`cmd/kais-tui/root.go:101-112`), preserving all existing 2-arg `contextManagerFactory` and `readerFactory` signatures.
   - Implement `(*DirectReader).GetFlows(ctx, q)` using minimal manual `google.golang.org/protobuf` structs for `observer.GetFlowsRequest` / `observer.GetFlowsResponse` over `google.golang.org/grpc` (with optional injectable dialer / `KAIS_HUBBLE_RELAY_ADDR` / `localhost:4245` config seam compatible with future Milestone 006 Auto-PF).
   - Clamp `q.Limit` (`default 50, max 200`), enforce per-call timeout (`<= 3s`), reject non-local/non-private `hubble-relay` endpoints via `config.IsAllowedAirgappedHost` whenever `d.airgapped == true` (returning clean `DegradedReason` without dialing), and strip query strings, HTTP headers, and packet payloads at ingress before constructing `NetworkFlow`.

#### D. Deterministic Analyzers, Signals & Graph (`kaiscore/pkg/health/`, `pkg/signals/`, `pkg/graph/`)
1. **Analyzer Runner Enhancements (`kaiscore/pkg/health/runner.go:88-176`)**:
   - Support an optional analyzer capability interface allowing:
     - Multi-version GVR candidate groups (`PreferredGVR(ctx, candidates...)`) so `fqdnnetworkpolicies` (`v1alpha3` vs `v1alpha1`) resolves on both old and new GKE releases.
     - Explicit namespace overrides on cross-namespace checks (e.g., `kube-system` for `anetd` vs caller `ns`) plus structured skip sentinel errors (`AnalyzerSkippedAPI` / `AnalyzerSkippedRBAC`) so `kube-system` RBAC `403` never converts a namespace-scoped scan (`:health -n prod`) into `AnalyzerError`.
   - Register 4 new analyzers (Phase 1 adds #14–16, Phase 2 adds #17; update hardcoded `13` -> `17` across `runner.go`, `health_test.go:349`, `cli_test.go:342`, `tools.go:472`, and `root.go:280`):
     - `anetd_datapath_health`: When `DataplaneV2` is active (or `anetd` DaemonSet exists in `kube-system`), checks `anetd` DaemonSet/Pods in `kube-system` for unready, CrashLoopBackOff, or `restartCount > 3`, emitting `SeverityCritical` / `SeverityWarning` correlated via `BlastRadiusGraph` `Node` -> `Pod` relationships.
     - `fqdn_network_policy_audit`: Checks `FQDNNetworkPolicy` objects (`v1alpha3` / `v1alpha1`) for (a) zero matching pods in namespace (`SeverityWarning`), and (b) non-empty `spec.egress` rules missing CoreDNS (`UDP/TCP 53`) allowance when neither the policy nor a companion `NetworkPolicy` targeting those pods allows port 53 (`SeverityWarning`).
     - `dpv2_observability_readiness`: Evaluates `NetworkLogging` CRs (`deny.log == false && allow.log == false` or error condition -> `SeverityWarning`) and `ServerCapabilities` (`DataplaneV2` with both metrics and Hubble Relay disabled -> single `SeverityInfo` advisory gap; healthy/active -> `AnalyzerPassed` with summary in `AnalyzerSummary.Reason`).
     - `dpv2_drop_anomaly` (Phase 2): Uses optional `NetworkTelemetryProvider` when available; emits `SeverityCritical` on `CT_MAP_FULL` or active `POLICY_DENIED` drops, and `SeverityWarning` on elevated TCP `RST` or DNS drop/error signals (cleanly reports `AnalyzerSkippedAPI` when telemetry provider is absent or `DataplaneV2 == false`).
2. **Signals (`kaiscore/pkg/signals/collector.go:30-244`)**:
   - In `AnalyzeWorkload`, collect distinct non-empty `spec.nodeName` values from `matchedPods`, invoke `NetworkTelemetryProvider.NetworkSignals` if implemented by `c.reader`, populate `rep.NetworkSignals`, append non-empty `DegradedReason` into `rep.DegradedSources` (scrubbed), and update `buildPerformanceSummary`.
3. **Graph (`kaiscore/pkg/graph/builder.go:44-388,469-599`)**:
   - Index `FQDNNetworkPolicy -> Pod` (`allows-fqdn-egress` / `missing-coredns-egress`) and `kube-system` `anetd` pod -> `Node` (`datapath-on`, `Broken: true` when unready/crashlooping).
   - Optionally overlay `NetworkFlowProvider.GetFlows` runtime flow edges (`observed-flow`, `dropped-flow` with `Broken: true`, external `fqdn` nodes with `Resource: "fqdns"`) with bounded count (`<= 40` aggregated `(src, dst, verdict)` edges) so `renderLayeredGraphDiagram` stays crisp.
   - Widen `isNetworkNode` (`builder.go:485-498`) and `isNetworkEdge` (`builder.go:593-599`) for `fqdnnetworkpolicies`, `anetd` nodes, and runtime flow/FQDN nodes.

#### E. Config, MCP, Agent, CLI & TUI Interfaces
1. **Hubble MCP Preset (`kaiscore/pkg/config/config.go:29-33`, `loader.go:334-338,514-523`, `schema/kais.v1alpha1.json:92`, `agent/mcp.go:255-264`, `agent/runtime.go:116-129`)**:
   - Add `MCPPresetHubble = "hubble"` across `config.go`, `loader.go` (`presetAuthDefaults` -> `"Authorization", "Bearer "` for HTTP), `agent/mcp.go:255-264` (`defaultPresetAuth` parity -> `"Authorization", "Bearer "`), JSON Schema `enum` (`["custom", "prometheus", "loki", "argocd", "pagerduty", "hubble"]`), and `presetCapabilityHint`.
   - Enforce all Phase 4.2 security invariants (`readOnly: true`, `IsForbiddenMCPEnvVar`, `Setpgid`, `stdio` baseline env omitting `HOME`/`KUBECONFIG`, airgap IP checks).
   - Ensure read-only tool naming avoids standalone unsafe token `"drop"` in `unsafeMCPToolTokens` (`mcp_filter.go:41`); e.g. `list_dropped_flows` tokenizes to `["list", "dropped", "flows"]`, whereas `get_network_flows` and `get_flow_summary` never collide with SQL `"drop"`.
2. **System 2 Tools & Skill (`kaiscore/pkg/agent/tools.go`, `callbacks.go`, `runtime.go`, `orchestrator.go:34-38`, `skills/network-policy-blackhole/SKILL.md`)**:
   - Add read-only `get_dataplane_signals` (Phase 2/3) and `get_network_flows` (Phase 3) function tools in `tools.go`, append them to `system2ToolNames` (`orchestrator.go:34-38`), extend `scrubViewSpec` (`callbacks.go:416-476`) to scrub `Performance.DegradedSources`, `Performance.NetworkSignals` (`DegradedReason`, `TopDropReasons[*].Reason`), `Graph` (`Nodes[*].Status`, `Nodes[*].Ref.Name`, `Edges[*].Relation`), `Cockpit` (`Banner`, `DegradedSources`, `KPIs`), and `:flows` rows, and scrub `NetworkSignals` / `NetworkFlow` serialized fields inside `buildGroundedPrompt` (`runtime.go:648-678`).
   - Update `kaiscore/skills/network-policy-blackhole/SKILL.md` (preserving `name:` / `description:` YAML frontmatter required by `evals/eval-config.json:76-87`) with DPv2 workflow: inspect `get_dataplane_signals` -> inspect `get_network_flows` (or GMP `MCPPresetPrometheus` / `MCPPresetHubble` if `pods/proxy` is RBAC-denied on Autopilot) -> check `FQDNNetworkPolicy` & CoreDNS port 53 -> propose fix via `propose_resource_patch` HITL.
3. **Orchestrator, CLI & TUI (`kaiscore/pkg/orchestrator/`, `kaiscore/pkg/engine/views.go`, `kaiscore/cmd/kais-cli/`, `internal/tui/`)**:
   - **`:dash net`** (`dash.go:133-148`, `views.go:428-501`): Keep `FormatDashNetView(rep, bv, routerMode)` backward-compatible (`views.go:428`) and add `FormatDashNetViewWithSignals(rep, bv, sig, hubbleAvailable, routerMode)`. Run `networking_policy`, `tls_cert_expiry`, `anetd_datapath_health`, `fqdn_network_policy_audit`, `dpv2_observability_readiness`, and `dpv2_drop_anomaly`; enrich with `NetworkTelemetryProvider` when present. Surface `Cockpit.DegradedSources` (e.g., Autopilot `pods/proxy` fallback guidance to GMP PromQL) in `:dash net` `Subtitle` and TUI/CLI renderers (`internal/tui/views.go:1013-1086`, `kaiscore/cmd/kais-cli/format.go:91-100,226-235`). Retain strict `<= 4` `CockpitKPI` cards (`POLICY DROPS/S`, `TCP RST/S`, `ANETD HEALTH`, `ZERO-EP SVCS` when DPv2 signals are available, cleanly preserving existing static NetPol/TLS KPIs when DPv2 is absent!) and `<= 4` `ActionChip`s (including `{Hotkey: "4", Label: "Trace Drops", Command: ":flows --verdict DROPPED"}` when `HubbleRelay` is available, else `{Label: "Services", Command: ":svc"}`).
   - **`:flows`** (`orchestrator.go`, `router_tier0.go:19-127`, `views_state.go:273-296`, `views.go`, `commands.go`, `root.go`): Extend `parseCommand` (`router_tier0.go:36-127`) to recognize and validate `--verdict`/`--verdict=` and `--limit`/`--limit=` so `DROPPED` is never misparsed as `cmd.target`. Dispatch `:flows [target] [-n ns] [--verdict DROPPED|FORWARDED] [--limit N]` returning `FormatFlowsView` (`ViewDynamicTable` with `TIME`, `VERDICT`, `DIRECTION`, `SOURCE`, `DESTINATION`, `L4/L7`, `REASON` columns, `TableMeta: &TableMetadata{ViewKey: "flows", Customizable: false}` so `:sort` works while `:cols`/`:wide` fail cleanly, and `VERDICT` semantic coloring in `internal/tui/views.go`).
   - **CLI (`kaiscore/cmd/kais-cli/root.go:533-563`, `format.go:102-117,236-245`)**: Register `fqdnnp`, `netlog`, `sneg` in `resourceSubSpec`, add `flows` Cobra command (`--verdict`, `--limit`), and print `NetworkSignals` rows in `perf` `table` & `md` outputs (`json` emits `AppPerformanceReport.NetworkSignals` automatically).
   - **TUI (`internal/tui/commands.go:65-103`, `keymap.go:414-450`, `views.go`)**: Add `fqdnnp`, `netlog`, `sneg` (`CategoryResources`) and `flows` (`CategoryInspection`) in `commandSpecs`. **Do NOT add new lines to `HelpSections` (`keymap.go:414-450`)** so `TestRenderHelpOverlayExact40LineCeiling` (`views_test.go:1691-1713`) stays at exact `40/40`; verify `RenderHelpCommands(theme, 40, 34)` fits cleanly inside `<= 34` lines (`~27/34`). Extend `renderPerformanceCanvas` (`views.go:785-909`) with a compact eBPF/DPv2 card when `p.NetworkSignals != nil`, extend `classifyGraphNodeTier` / `shortGraphKind` (`views.go:1243-1294`) for `anetd`, `fqdnnetworkpolicies`, and external `fqdns`, extend `classifyColRole` / `styleForCell` (`views.go:292-321,610-742`) for `CONDITION`, `SYNCED`, `ALLOW-LOG`, `DENY-LOG`, `VERDICT`, and add `.networking.gke.io` stripping in `normalizeResourceTitleBase` (`views.go:2153-2219`).

---

## 4. Policy, Security & Quality Constraints

- **Data Privacy, `SafeProjection` & Ingress Stripping**:
  - Zero packet payloads, HTTP request/response bodies, cookies, `Authorization` headers, or URL query strings (`?token=...`) may ever be collected, cached, displayed, persisted in `audit.jsonl`, or sent to System 1 / System 2. Strip URL paths to path-only (`u.Path`) and redact sensitive key/value pairs at ingress inside `NetworkFlowProvider` before returning `FlowSnapshot`.
  - Scrub all telemetry strings (`DegradedSources`, `TopDropReasons`, `L7Summary`, `DropReason`, `Destination`, `Source`, `Graph`, `Cockpit`, `Warnings`) with `redact.Scrubber.ScrubText` + `ScrubInlineKV` across `signals.Collector`, `orchestrator`, `agent/callbacks.go` (`scrubViewSpec`), and `agent/runtime.go` (`buildGroundedPrompt`). Meanwhile, CRD `get_resource` projections continue using `Scrubber.Project` respecting `RedactionMode` (`kaiscore/pkg/redact/project.go:185,276`; `ScrubText`/`ScrubInlineKV` in `kaiscore/pkg/redact/scrub.go:142-201` remain mode-invariant).
  - Apply strict resource bounds: node-scoped `anetd` scrape concurrency `<= 4`, per-scrape timeout `<= 2s`, max Prometheus response body `2 MiB`, max `FlowQuery.Limit <= 200`, max runtime graph flow edges `<= 40`.
- **RBAC & Read-Only Safety**:
  - `observe` remains the default `PolicyMode`; all remediation patches remain gated by `PolicyGate` Server-Side `DryRunAll` + explicit HITL keyboard/flag confirmation.
  - `CanI` probes `kube-system` `pods` (`list`) and `pods/proxy` (`get`, split subresource) before issuing `anetd:9965` proxy HTTP requests; Autopilot `403` / `CanI == false` records clean `DegradedSources` guidance without error-looping.
  - `MCPPresetHubble` enforces `readOnly: true` (`loader.go:326-328`), `buildBaselineStdioEnv` omitting `HOME`/`KUBECONFIG`, and `IsAllowedAirgappedHost` for remote endpoints.
- **Architectural Firewalls & Binary Budget**:
  - Zero violations of `.golangci.yml` `depguard` Rules 1–3 and `firewall_test.go`; zero `github.com/cilium/cilium` or `github.com/prometheus/client_golang` imports; `CGO_ENABLED=0` static build with `bin/kais-cli < 35 MiB` (`Makefile:9,98-106`); zero `TODO:`/`FIXME:` stubs.

---

## 5. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] PASSED by `spec-validator` (Round 2, 0 confirmed Blockers, 8 confirmed Importants mapped to Plan Validation Carry-Over per `REVIEW.md`)
- **Sign-off**: [x] Tech Lead / Architect approval on 2026-12-06
- **Ready for Stage 2b (Plan)**: [`docs/plans/2026-12-06-gke-dataplane-v2-ebpf-observability-plan.md`](../plans/2026-12-06-gke-dataplane-v2-ebpf-observability-plan.md)
