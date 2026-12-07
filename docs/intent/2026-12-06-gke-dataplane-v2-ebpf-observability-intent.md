---
slug: gke-dataplane-v2-ebpf-observability
kind: intent
status: accepted
---

# Intent: GKE Dataplane V2 (eBPF / Hubble) Observability & Network Telemetry (Milestone 013)

**Author**: @cc4i  
**Date**: 2026-12-06  
**Status**: Accepted  
**Target Milestone**: v0.2-generative-tui-and-sre (`013` — GKE Dataplane V2 eBPF Observability)

---

## 1. Problem Statement

`kais` currently diagnoses Kubernetes networking and workload connectivity exclusively from static control-plane manifests, container logs, and probe failure events, leaving operators blind to kernel-level eBPF packet drops, connection resets, DNS errors, and live pod-to-pod flow topology that GKE Dataplane V2 (Cilium/eBPF) already collects on cluster nodes.

- **Current State**:
  1. `networking_policy` in `kaiscore/pkg/health/analyzers_network.go` checks only static `Service` zero-endpoint conditions, pending `LoadBalancer` ingresses, dangling `Ingress` backends, and empty `ingress: []` / `egress: []` `NetworkPolicy` definitions.
  2. `BlastRadiusGraph` in `kaiscore/pkg/graph/builder.go` models declared control-plane relationships (`Ingress` / `HTTPRoute` -> `Service` -> `EndpointSlice` -> `Pod` and `NetworkPolicy` -> `Pod`) without runtime traffic edges or kernel verdicts.
  3. `Collector.AnalyzeWorkload` in `kaiscore/pkg/signals/collector.go` relies on container logs and Kubernetes probe events (`readiness`/`liveness`) for error rates and latency, missing silent kernel drops or TCP resets that occur before traffic reaches application sockets.
  4. GKE Dataplane V2 runs Cilium eBPF via the `anetd` DaemonSet (`kube-system`) across three availability tiers:
     - **Default on all DPv2 clusters**: `anetd` datapath pods and `networking.gke.io` CRDs (`FQDNNetworkPolicy`, `NetworkLogging`, `ServiceNetworkEndpointGroup`).
     - **DPv2 Metrics (`--enable-dataplane-v2-metrics`, default on Autopilot, opt-in on Standard)**: Prometheus counters on `anetd` port `9965` (`/metrics`) and Managed Service for Prometheus (`pod_flow_egress_flows_count`, `pod_flow_ingress_flows_count`, `hubble_drop_total`, `cilium_drop_count_total`, `hubble_tcp_flags_total`, `hubble_flows_processed_total`, `hubble_port_distribution_total`, `hubble_icmp_total`, plus BPF/conntrack map pressure).
     - **Managed Flow Observability (`--enable-dataplane-v2-flow-observability`, opt-in on Autopilot and Standard)**: `hubble-relay` in `gke-managed-dpv2-observability` (or `kube-system` on older GKE versions) providing cluster-wide live flow streams, policy verdicts, DNS tracking, and L7/HTTP (`httpV2`) telemetry when configured.
- **User Pain / Friction**: When workloads suffer silent connection timeouts from `POLICY_DENIED` eBPF rules, conntrack exhaustion (`CT_MAP_FULL`), TCP `RST` storms, DNS `NXDOMAIN`/`SERVFAIL` failures, or `anetd` datapath restarts on a node, `kais` cannot distinguish kernel packet denials from application hangs or display GKE-specific `FQDNNetworkPolicy` / `NetworkLogging` / `ServiceNetworkEndpointGroup` state without dropping back to external `gcloud`, `kubectl`, or `hubble` CLI commands.
- **Impact & Urgency**: High leverage for GKE Autopilot, GKE Standard, and upstream Cilium operators. Phased delivery gives immediate zero-config value on every DPv2 cluster while progressively unlocking kernel metrics and live Hubble flow graphs behind graceful capability detection.

---

## 2. Proposed Outcome

Deliver GKE Dataplane V2 (and compatible upstream Cilium/Hubble) observability across three incremental, capability-gated phases:

1. **Phase 1: Zero-Config Dataplane V2 Awareness (`0` Extra Infrastructure)**
   - **Capability Discovery (`kaiscore/pkg/engine`, `kaiscore/pkg/k8s/discovery.go`)**: Extend `ServerCapabilities` with `DataplaneV2`, `FQDNNetworkPolicy`, `NetworkLogging`, and `HubbleRelay` flags discovered via `networking.gke.io` API groups and `kube-system`/`gke-managed-dpv2-observability` cluster probes.
   - **Prebaked Pure-Go Views (`kaiscore/pkg/engine/table_registry.go`, `cmd/kais-tui`, `kaiscore/cmd/kais-cli`)**: Add prebaked table views and discovery aliases for `:fqdnnp` (`FQDNNetworkPolicy`), `:netlog` (`NetworkLogging`), and `:sneg` (`ServiceNetworkEndpointGroup`) with full `--wide`, `--sort`, `--cols`, and `views.yaml` parity.
   - **Deterministic Turn-0 Analyzers (`0` LLM Tokens, `kaiscore/pkg/health/analyzers_network.go`)**:
     - `anetd_datapath_health`: Detect unready, crashlooping, or restarted `anetd` DaemonSet pods and correlate node-level datapath outages to scheduled workloads via `BlastRadiusGraph`.
     - `fqdn_network_policy_audit`: Flag `FQDNNetworkPolicy` objects that match zero pods or omit CoreDNS (`UDP/TCP 53`) egress when egress is restricted.
     - `dpv2_observability_readiness`: Surface `NetworkLogging` audit state and whether DPv2 metrics or Hubble Relay flow streams are active vs disabled.

2. **Phase 2: Kernel eBPF Network Signals & `:dash net` Upgrade**
   - **Pure-Go Contracts (`kaiscore/pkg/engine`)**: Define pure-domain `NetworkSignals` and `NetworkTelemetryProvider` interfaces without importing `k8s.io/*` or Cilium dependencies into `kaiscore/pkg/engine`, `pkg/signals`, `pkg/health`, or `pkg/orchestrator`.
   - **Dual Metrics Acquisition (`kaiscore/pkg/k8s` & Phase 4.2 MCP)**:
     - Implement a `CanI`-gated, node-scoped `anetd:9965/metrics` scraper with a lightweight pure-Go Prometheus text exposition parser inside `kaiscore/pkg/k8s`.
     - Provide a companion Google Cloud Managed Service for Prometheus (GMP) / Prometheus Phase 4.2 MCP PromQL recipe for clusters without `kube-system` `pods/proxy` RBAC.
     - Collect `pod_flow_egress_flows_count`, `pod_flow_ingress_flows_count`, `hubble_drop_total`, `cilium_drop_count_total` (grouped by `reason` such as `POLICY_DENIED` or `CT_MAP_FULL`, and `traffic_direction`), `hubble_tcp_flags_total`, `hubble_flows_processed_total`, `hubble_port_distribution_total`, `hubble_icmp_total`, and BPF/conntrack map pressure signals.
   - **Workload, Cockpit & Analyzer Surfacing**:
     - Extend `AppPerformanceReport` with an optional `NetworkSignals` block (drop rate, top drop reason, TCP `RST` rate, DNS error rate, and `DegradedSources` reason when unavailable).
     - Upgrade `:dash net` KPI cards in `kaiscore/pkg/orchestrator/dash.go` with live `POLICY DROPS/S`, `TCP RST/S`, `ANETD HEALTH`, and `ZERO-EP SVCS` indicators.
     - Add `dpv2_drop_anomaly` Turn-0 findings (`SeverityCritical` / `SeverityWarning`) on active `POLICY_DENIED`, `CT_MAP_FULL`, or TCP `RST` spikes.

3. **Phase 3: Live Hubble Flow Topology & Kopilot Remediation**
   - **Hubble Relay Integration (`gke-managed-dpv2-observability` / `kube-system`)**: Connect to `hubble-relay` either via Milestone 006 Auto-PF gRPC tunneling inside `kaiscore/pkg/k8s` (`pkg/remote`) or via a Phase 4.2 read-only `hubble` stdio MCP connector (`mcp.servers[]`).
   - **Runtime Flow Graph & Drilldown (`kaiscore/pkg/graph`, `internal/tui`, `kaiscore/cmd/kais-cli`)**:
     - Overlay observed `src -> dst` runtime flow edges (including external FQDNs and dropped flow edges) onto `BlastRadiusGraph` for `:dash topo` and `:dash net`.
     - Add a `:flows` drilldown view and `Trace Drops` action chip scoped to the active namespace, workload, or pod.
   - **Kopilot Read-Only Tool & Runbook Upgrade (`kaiscore/pkg/agent`, `kaiscore/skills/network-policy-blackhole`)**:
     - Expose a read-only `get_network_flows` / `get_dataplane_signals` System 2 tool.
     - Update `kaiscore/skills/network-policy-blackhole/SKILL.md` so Kopilot inspects live kernel drop reasons and verdicts before proposing a Server-Side `DryRunAll` HITL policy patch.

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Kubernetes SREs, network/platform engineers, and GKE Autopilot/Standard operators using `cmd/kais-tui` or `kaiscore/cmd/kais-cli` (with shared benefit for upstream Cilium/Hubble users via provider-neutral contracts).
- **Affected Systems / Services**:
  - `kaiscore/pkg/engine` (`contracts.go`, `table_registry.go`, view formatters)
  - `kaiscore/pkg/k8s` (`discovery.go`, `direct.go`, node-scoped `anetd` metrics scraper, future `hubble-relay` client)
  - `kaiscore/pkg/signals` (`collector.go` `NetworkSignals` enrichment)
  - `kaiscore/pkg/health` (`analyzers_network.go` DPv2 analyzers)
  - `kaiscore/pkg/graph` (`builder.go` `anetd`-node correlation and runtime flow edges)
  - `kaiscore/pkg/orchestrator` (`dash.go` `:dash net` KPIs, `:flows` / `:fqdnnp` / `:netlog` / `:sneg` handlers)
  - `kaiscore/pkg/agent` (`tools.go` read-only network flow/signal tool) & `kaiscore/skills/network-policy-blackhole/SKILL.md`
  - `kaiscore/cmd/kais-cli`, `internal/tui`, and `docs/FEATURE-MAP.md`
- **Third-Party Dependencies**: None in Phase 1 or Phase 2 (pure-Go Prometheus text exposition parser). Phase 3 will rely on either minimal protobuf stubs over gRPC (preserving the `< 35 MiB` `kais-cli` binary budget) or external read-only `hubble` CLI via Phase 4.2 stdio MCP; never import the full `github.com/cilium/cilium` module tree.

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - All telemetry (external FQDNs, internal pod/service IPs, and any DNS/L7 path or header metadata) must pass through `SafeProjection` and `redact.Scrubber` (`kaiscore/pkg/redact`) before reaching System 1, System 2, or audit logs; zero packet payloads, HTTP bodies, or query strings are collected or transmitted.
  - `observe` (read-only) remains the mandatory default mode; any policy fix continues through existing `PolicyGate` Server-Side `DryRunAll` and keyboard HITL approval.
  - Probe RBAC via `CanI` before scraping `kube-system` `pods/proxy`, and record missing permissions or disabled cluster flags cleanly in `DegradedSources` without breaking existing `:dash net` or `perf` flows.
- **Architectural & Build Firewalls**:
  - Preserve `.golangci.yml` 3-rule `depguard` boundaries: zero TUI imports in `kaiscore/**`; all `k8s.io/*` and network transport code isolated inside `kaiscore/pkg/k8s` (and future `pkg/remote`); all `adk`/`genai` imports confined to `kaiscore/pkg/agent/**`.
  - Keep `CGO_ENABLED=0` static builds and `kais-cli` strictly under the `35 MiB` binary size limit.
- **Performance & Cardinality**:
  - Scope node `anetd:9965/metrics` scrapes strictly to the node(s) hosting the inspected workload (or bounded concurrency) with short timeouts so cluster-wide scraping never stalls CLI cold starts or TUI frames.
- **Backward Compatibility**:
  - Non-GKE clusters and GKE clusters without DPv2 metrics or Hubble Relay must degrade gracefully with zero regressions to existing analyzers, views, or tests.
- **Out of Scope**:
  - Running `gcloud` commands to mutate cluster flags (`--enable-dataplane-v2-metrics` or `--enable-dataplane-v2-flow-observability`).
  - Auto-installing or mutating `PodMonitoring` / `ClusterPodMonitoring` or `NetworkLogging` resources.
  - Raw packet capture (`tcpdump` / PCAP export) or L7 payload/body inspection.
  - Direct integration with Google Cloud Logging VPC Flow Logs / `policy-action` APIs outside Kubernetes cluster / MCP boundaries.

---

## 5. Open Questions & Assumptions

1. **Incremental Delivery Order**: Assumes Phase 1 (capability detection, prebaked `:fqdnnp`/`:netlog`/`:sneg` views, and Turn-0 `anetd` / `FQDNNetworkPolicy` analyzers) ships first as a standalone, zero-dependency increment before Phase 2 metrics scraping and Phase 3 Hubble Relay streaming.
2. **Autopilot RBAC vs GMP MCP**: Verify whether GKE Autopilot restricts `pods/proxy` RBAC in `kube-system` for standard operator roles, making the Phase 4.2 GMP/Prometheus MCP path the primary metrics source on Autopilot when direct `anetd:9965` scraping returns `ErrForbidden`.
3. **Phase 3 Transport Choice**: Decide during Stage 2 design whether Phase 3 should ship a read-only `hubble` stdio MCP preset first (usable immediately once `hubble-relay` is port-forwarded) or couple directly with Milestone 006 Auto-PF gRPC tunneling (`kaiscore/pkg/k8s` / `pkg/remote`).
4. **CRD API Version Skew**: Verify `FQDNNetworkPolicy` (`networking.gke.io/v1alpha1` vs `v1alpha3`) and `NetworkLogging` / `ServiceNetworkEndpointGroup` preferred versions across GKE minor releases using `ClusterReader.PreferredGVR`.
5. **Conditional DNS & HTTP `httpV2` Signals**: Assumes DNS (`NXDOMAIN`, `SERVFAIL`, latency) and HTTP (`httpV2` 4xx/5xx and latency) metrics are surfaced opportunistically only when L7/DNS tracking is active in Hubble, rather than assumed present on baseline Dataplane V2 clusters.

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Accepted (2026-12-06 — /swarm Milestone 013 prioritization by @cc4i)
- **Ready for Stage 2 (Design)**: `docs/specs/YYYY-MM-DD-gke-dataplane-v2-ebpf-observability-design.md`
