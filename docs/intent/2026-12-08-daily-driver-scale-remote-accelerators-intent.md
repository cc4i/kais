---
slug: daily-driver-scale-remote-accelerators
kind: intent
status: accepted
---

# Intent: Daily-Driver Kubernetes Scale, Native Remote Exec/Debug, TUI Refactor & Unified GPU/TPU Signals (P0–P1.6)

**Author**: @cc4i  
**Date**: 2026-12-08  
**Status**: Accepted (2026-12-08)  
**Target Milestone**: v0.7–v1.0 (`P0` Credibility Fixes, `P1` Scale/Ergonomics/`pkg/remote`, `P1.5` TUI Refactor, `P1.6` Unified GPU + GKE TPU Signals)

---

## 1. Problem Statement

`kais` v0.6.0 (`91,962` LoC Go) ships a strong architectural foundation (3-rule `depguard` firewall, `< 35 MiB` static `kais-cli`, `SafeProjection` scrubbing, Server-Side `DryRunAll` HITL patches, 4 `:dash` cockpits, and GKE Dataplane V2 eBPF views), yet five concrete gaps block operators from adopting `kais` as their primary daily Kubernetes and AI-infrastructure SRE terminal:

- **Current State**:
  1. **Live-Cluster Credibility & Onboarding Gaps (P0)**:
     - `DirectReader.Metrics()` (`kaiscore/pkg/k8s/direct.go`) queries `metrics.k8s.io/v1beta1` only, leaving `CFSThrottlePct` (`0.0%`) and `MemoryHeadroomPct` (`100.0%`) unpopulated on real clusters despite `pkg/signals` computing them.
     - `quota_limits` (`kaiscore/pkg/health/analyzers_network.go`) uses `strconv.ParseFloat` on Kubernetes quantities (`"500m"`, `"4Gi"` -> `0`), missing CPU and memory quota breaches; `networking_policy` marks every selector Service Critical on `EndpointSlices` RBAC failure; `OOMCount24h` (`kaiscore/pkg/signals/cfs.go`) adds lifetime `restartCount` without checking `finishedAt`; log extraction inspects `spec.containers[0]` exclusively (failing on sidecar-first pods and missing `--previous` crash logs in Tier 0); `kais-cli upgrade-check --target-version` only modifies subtitle text.
     - `defaultConfig()` (`kaiscore/pkg/config/loader.go`) leaves `AI.Profiles` empty, so exporting `GEMINI_API_KEY`/`ANTHROPIC_API_KEY` or running local Ollama fails with `AINotConfiguredError` while the TUI auto-opens the Kopilot drawer displaying `"Kopilot ready"`. `models --check` performs an unauthenticated HTTP `HEAD` treating `401`/`404` as `Healthy: true`. Neither `kais` nor `kais-cli` ships `init` or `doctor`.
     - `isUnsafeMCPTool` (`kaiscore/pkg/agent/mcp_filter.go`) triggers false positives blocking read-only MCP tools such as ArgoCD `get_sync_status` and Prometheus `execute_query`.
     - `:dash sre` (`kaiscore/pkg/orchestrator/dash.go`, `kaiscore/pkg/health/upgrade.go`, `kaiscore/pkg/health/correlator.go`, `kaiscore/pkg/engine/views.go`) mixes cluster-wide static posture/upgrade advisories into namespace-scoped incident triage, flags every sub-rule of benign `failurePolicy: Fail` CRD webhooks (`kueue`, `gmp-operator`, `cert-manager`) as separate warnings with duplicate `Finding.ID`s, lets linear uncapped warning penalties drive `CLUSTER HEALTH` to `0/100`, inflates non-runtime advisories into active `INCIDENTS` and double-counts critical pod findings on the same pod, stamps `time.Now()` instead of real Kubernetes event/condition/termination timestamps in `newFinding()`, and omits an `AGE` column in health/`:dash sre` tables.
  2. **Scale, Real-Time Watch & Daily `k9s` Ergonomics Gaps (P1)**:
     - `InformerReader` (`kaiscore/pkg/k8s/informer.go`) is test-only dead code; production wires `DirectReader` (`kaiscore/pkg/k8s/context.go`). `DirectReader.List` loops all `Continue` tokens into unbounded slices; discovery runs 40–100+ sequential `GET /apis/<gv>` calls using `context.Background()` rather than Kubernetes Aggregated Discovery (`apidiscovery.k8s.io/v2`); `health.Runner.Run()` lacks a shared snapshot cache (re-listing Pods 5+ times and Secrets 3 times, and `:dash net` builds the 18-GVR graph twice per 5-second tick).
     - Operators lack live log follow (`-f`), `--previous` (`-p`), container pickers, multi-pod workload logs, in-pane `/` search inside logs/YAML/describe/overlays/chat, contextual `Enter` drill-down chains (`Deploy -> Pods`, `Node -> Pods`, `Svc/Route -> Pods`, `Pod -> Containers`, `CRD -> Instances`, `Event -> InvolvedObject`, `:topo` node drill-down), live refresh on core resource tables, non-blocking left-pane browsing while Kopilot streams, `:helm` release views, and Tier-0 policy-gated daily actions (`scale`, `rollout restart`, `delete`, `cordon`/`drain`, `cronjob trigger`, local `secret` decode).
     - Milestone `006` (`kaiscore/pkg/remote/`) is unbuilt: zero native `remotecommand` pod `exec`/`attach`, zero `v1.EphemeralContainer` debug (`Shift-B`), zero auto-reconnecting port-forward (leaving Hubble `:flows` reliant on manual `kubectl port-forward` with plaintext gRPC), and zero SSH `ProxyJump`/SOCKS5/IAP/SSM/Tailscale dial hooks.
  3. **TUI Maintainability Ceiling (P1.5)**:
     - `internal/tui/model.go` (`5,120` LoC, `92` struct fields) and `internal/tui/views.go` (`3,372` LoC) couple state, layout/hitbox math, and repeated full re-renders on every scroll tick; `ClassifyDynamicTable` detects table sub-modes via exact column-header string arrays; `?` Help is pinned to an exact `40/40` line ceiling (`internal/tui/keymap_test.go`), blocking new hotkeys and commands.
     - `renderLayeredGraphDiagram` (`internal/tui/views.go:1274-1350`) hardcodes caps of `3` nodes per column (`width >= 88`) and `6` edges in `Wire Flow:` with no expand/unfold toggle and no cursor-following windowing, leaving half the viewport empty while `j`/`k`-selected nodes beyond index `2` remain hidden behind `+N more nodes` and `+M additional edges`.
  4. **AI-Infrastructure Blind Spot — GPUs & GKE TPUs (P1.6)**:
     - `kais` has zero visibility into NVIDIA GPUs/MIG, AMD ROCm GPUs, or GKE TPUs (`google.com/tpu`, single-host and multi-host slices, Dynamic Slicing partitions). Operators cannot detect stranded/idle accelerators, `XID`/ECC/NVLink hardware faults, `TPUUnhealthy` or `DEGRADED` dynamic partitions, incomplete multi-host TPU slices, DRA (`resource.k8s.io/v1`) / Kueue / DWS `ProvisioningRequest` scheduling stalls, `CUDA out of memory` (exit `1`), XLA `RESOURCE_EXHAUSTED` HBM OOM (exit `1`/`134`), `libtpu` lockfile/version crashes, NCCL/ICI timeouts, or vLLM/SGLang/JetStream KV-cache saturation.

- **User Pain / Friction**: SREs and AI platform engineers hit silent wrong metrics (`0.0%` CFS, `0` quota usage) and YAML setup friction in the first 5 minutes, must quit `kais` for `k9s`/`kubectl` whenever an incident requires `logs -f`, `exec`, `port-forward`, `scale`, or drill-downs, and remain blind to expensive GPU and GKE TPU failures during training and LLM inference incidents.
- **Impact & Urgency**: High urgency. Closing P0–P1.6 elevates `kais` from an AI-triage companion into a standalone daily-driver Kubernetes and AI-cluster SRE terminal ready for `v1.0` adoption across GKE (Standard, Autopilot, GPU, TPU), EKS, AKS, and bare-metal clusters.

---

## 2. Proposed Outcome

Deliver P0 through P1.6 as a cohesive, staged release train with explicit Stage 2 sub-spec boundaries (preventing monolithic spec stalls per `docs/references/lessons.md`):

### Track A — P0: Live-Cluster Truth & Zero-Friction Onboarding
- **Real Compute Signals**: Add `CanI`-gated kubelet `/stats/summary` scraping (bounded concurrency/timeouts) with `pod.spec.containers[*].resources.limits.memory` fallback so `CFSThrottlePct` and `MemoryHeadroomPct` report accurate live values (or explicit `DegradedSources` when denied, never synthetic `0.0%`/`100.0%`).
- **Analyzer & Signal Accuracy Fixes**:
  - Parse Kubernetes quantities in `quota_limits` (`engine.ParseQuantityMilliCPU` / `ParseQuantityBytes`) and add `LimitRange` checks.
  - Handle `EndpointSlices` list/RBAC errors cleanly in `networking_policy` without false Critical alerts on healthy Services.
  - Window `OOMCount24h` by container `finishedAt` (24h), normalize `RestartVelocityPerHr` by pod age, and separate exit code `139` (SIGSEGV) from `OOMKilled`.
  - Support multi-container inspection (preferring failing/non-sidecar containers over `containers[0]`), plus Tier-0 `--previous` (`-p`), `--since`, `--tail`, and container selection.
  - Wire `--target-version` into `upgradeReadinessAnalyzer` logic (kubelet skew vs control plane and version-gated API deprecations).
  - Fix `isUnsafeMCPTool` segment/verb matching so read-only tools (`get_sync_status`, `run_query`, `execute_query`) are allowed while mutations remain fail-closed.
- **Dash SRE Signal Hygiene, Webhook Precision & Finding Timestamps**:
  - Categorize findings into `runtime`, `posture`, and `upgrade`; default `:dash sre` (and `kais-cli dash sre`) to runtime operational health (skipping `k8s_upgrade_readiness`, `security_posture`, and `dpv2_observability_readiness` on default 5s live ticks while filtering mixed posture advisories with an explicit `:dash sre --all` opt-in), leaving `:health`, `:dash net`, and `upgrade-check` unchanged.
  - Aggregate `k8s_upgrade_readiness` webhook checks once per `WebhookConfiguration` (unique `Finding.ID`) and alert on `failurePolicy: Fail` only when matching core control-plane resources without `kube-system` exclusion, having `< 2` / `0` ready backend endpoints, or carrying an expiring `caBundle`.
  - Calibrate `ComputeScore` with per-analyzer caps and lower posture/upgrade weights so advisories never slam health to `0/100`; restrict active `Incidents` to runtime findings (or any `SeverityCritical`) while collapsing `Deployment`/`StatefulSet`/`DaemonSet -> Pod` chains via `BlastRadiusGraph`; deduplicate unique critical pods in `WORKLOAD PODS`.
  - Extract real Kubernetes timestamps into additive `Finding.ObservedAt` (`*time.Time`, preserving `Finding.Timestamp` as scan time) from `event.lastTimestamp`/`series.lastObservedTime`/`eventTime`, `terminated.finishedAt`, `condition.lastTransitionTime`, and `metadata.creationTimestamp`, rendering an `AGE` column (`12s`/`5m`/`2d`/`static`/`-`, sortable) in `FormatHealthView` / `FormatDashSREView` and balancing TUI `MESSAGE` column weight.
- **Zero-Friction Setup & Diagnostics**:
  - Auto-bootstrap an active Kopilot profile from ambient `GEMINI_API_KEY`, `ANTHROPIC_API_KEY`, or reachable local Ollama when `kais.yaml` defines no profiles; keep the Kopilot drawer honest when truly unconfigured (`Tier-0 Only` with inline setup hint rather than `"Kopilot ready"`).
  - Add `kais init` / `kais-cli init` (schema-validated config scaffolding) and `kais doctor` / `kais-cli doctor` (kubeconfig, RBAC, `metrics-server`, DPv2/GPU/TPU telemetry, API keys, MCP connectivity, and user `SKILL.md` diagnostics).
  - Upgrade `models --check` to perform lightweight authenticated provider verification rather than unauthenticated HTTP `HEAD`.

### Track B — P1.5: TUI Sub-Model Refactor & View Contract Cleanup (Structural Enabler)
- Decompose `internal/tui/model.go` and `internal/tui/views.go` into focused sub-models (`CanvasModel`, `KopilotModel`, `CommandPaletteModel`, `OverlayModel`, `SelectionController`) sharing one `LayoutMetrics` geometry struct, eliminating `View()` mutation side effects and redundant scroll-tick re-renders.
- Add typed `ViewSpec.SubMode` / metadata fields to eliminate exact column-header string matching (`ClassifyDynamicTable`) and English title-prefix sniffing.
- Convert `?` Help into a scrollable, categorized overlay, removing the `40/40` `HelpSections` and `31/34` right-column ceilings.
- Unify resource alias tables with live server-discovered CRDs in Stage-1 `:` palette completion and apply loaded `k9s` skin tokens consistently across composer and surfaces.
- **Topology Graph Dynamic Unfolding & Cursor-Following Windowing (`:dash topo`, `:dash net`)**: Replace the hardcoded 3-node column and 6-edge `Wire Flow:` caps in `renderLayeredGraphDiagram` with `LayoutMetrics` height-aware limits plus an expand/collapse toggle (`e`) revealing all nodes and edges inside the scrollable canvas; window each tier column around `state.Cursor` so the `j`/`k`-selected node (and unhealthy nodes) stay visible; filter `Wire Flow:` by default to edges incident to the selected node with a toggle to show all edges.

### Track C — P1: Daily-Driver Core (Scale, `k9s` Ergonomics & Phase 5 `pkg/remote`)
- **Scale & Real-Time Data Plane**:
  - Wire watch-backed `InformerReader` (bounded LRU, `managedFields` stripped) into `cmd/kais-tui` with bounded list page caps and K8s Aggregated Discovery (`apidiscovery.k8s.io/v2`) fallback.
  - Add a shared per-run snapshot cache across `health.Runner.Run()` and `graph.Builder.Build()`, eliminating duplicate Pod/Secret lists and double 18-GVR `:dash net` graph builds.
  - Enable live auto-refresh / watch updates across core resource tables (`:po`, `:ev`, `:deploy`, `:flows`, `:accel`) with `p` pause/resume and `Esc` live-tick preservation.
- **Daily Operator Ergonomics**:
  - Live log streaming (`-f`), `--previous` (`-p`), container picker (regular, init, ephemeral), multi-pod workload log aggregation, and in-pane `/` search (`n`/`N` jump, regex/inverse/column predicates) across tables, logs, YAML, describe, overlays, and Kopilot chat.
  - Contextual `Enter` drill-down chains: `Deploy/STS/DS/RS/Job -> Pods`, `CronJob -> Jobs`, `Pod -> Containers`, `Node -> Pods on node`, `Svc/Ingress/Gateway/HTTPRoute -> Backing Pods`, `CRD -> Instances`, `Event -> InvolvedObject`, and `:topo` graph node drill-down.
  - Non-blocking left-pane Tier-0 browsing while Kopilot streams on the right.
  - Tier-0 policy-gated daily actions (blocked in `observe` / `--readonly`; confirmation + PDB check + `audit.jsonl` in `propose`): `scale`, `rollout restart`, `delete`, node `cordon`/`uncordon`/`drain`, `cronjob trigger`, local-only `secret` decode (`x`, never sent to LLMs or persisted to audit logs), and `:helm` releases view.
- **Phase 5 (`kaiscore/pkg/remote`) — Native Exec, Ephemeral Debug, Auto-PF & Private Transport** (incorporates Milestone `006`):
  - Pluggable `rest.Config.Dial` hooks for SSH `ProxyJump`/SOCKS5 and cloud tunnels (GCP IAP, AWS SSM, Tailscale).
  - Native in-process `remotecommand` (`SPDYOverWebSocket` with SPDY fallback) powering interactive pod `exec`/`attach` (Bubble Tea `tea.ExecProcess`) and `v1.EphemeralContainer` debugging (`Shift-B` / `kais debug`).
  - Auto-reconnecting port-forward manager (`Shift-F`), also powering automatic in-cluster Hubble Relay tunneling (adding TLS/mTLS support to `hubble_flows.go`) without manual `kubectl port-forward`.

### Track D — P1.6: Unified GPU & GKE TPU AI-Accelerator Signals (P1.6a + P1.6b)
- **Unified Pure-Go Accelerator Contract (`kaiscore/pkg/engine`, `kaiscore/pkg/k8s`)**:
  - Define provider-neutral `AcceleratorTelemetryProvider` and `AcceleratorSignals` (`AcceleratorKind`: `nvidia-gpu`, `nvidia-mig`, `google-tpu`, `amd-gpu`) plus extended `ServerCapabilities` (`NVIDIAGPU`, `GoogleTPU`, `AMDGPU`, `DCGMExporter`, `DRA`, `Kueue`, `JobSet`, `LeaderWorkerSet`, `ProvisioningRequest`, `InferenceExtension`).
  - **Tier A (Zero-RBAC Control Plane — Standard & Autopilot)**:
    - Node capacity/allocatable vs Pod requests for `nvidia.com/gpu`, `nvidia.com/mig-*`, `google.com/tpu`, `amd.com/gpu`, `habana.ai/gaudi`; pending demand and gang-lock waste (`JobSet`/`LWS`/`StatefulSet`).
    - GKE TPU slice & Dynamic Slicing inspection: `cloud.google.com/gke-tpu-accelerator`, `gke-tpu-topology`, `gke-tpu-slice`, `gke-tpu-worker-id`, `gke-tpu-partition-<shape>-{id,state}` (`HEALTHY`/`DEGRADED`), `TPUUnhealthy` conditions, multi-host slice completeness (`ReadyHosts < ExpectedHosts`), Spot/maintenance preemption cascade, and DWS `ProvisioningRequest`.
    - DRA (`resource.k8s.io/v1`: `DeviceClass`, `ResourceSlice`, `ResourceClaim`), Kueue (`ClusterQueue`, `LocalQueue`, `Workload`), and Gateway API Inference Extension (`InferencePool`, `InferenceModel`).
    - AI log/event classifiers: `CUDA out of memory` (exit `1`), `NCCL` timeouts, XLA `RESOURCE_EXHAUSTED` HBM OOM (exit `1`/`134`), `libtpu` init/lockfile collisions (`/tmp/libtpu_lockfile`), ICI/Megascale/MXLA collective timeouts, Orbax checkpoint stalls.
  - **Tier B (Bounded `pods/proxy` Scraping — `<= 4` concurrency, `2s` timeout, `2 MiB` cap, `CanI` pre-check)**:
    - NVIDIA DCGM (`9400/metrics`) & AMD ROCm (`5000/metrics`): `GPU_UTIL`, `PIPE_TENSOR_ACTIVE`, `SM_OCCUPANCY`, `FB_USED`/`FB_FREE`, MIG profile mapping, `XID_ERRORS`, `ECC_DBE`, `ROW_REMAP_FAILURE`, `NVLINK_CRC`, temp/power, decoded `CLOCK_THROTTLE_REASONS`.
    - GKE TPU `libtpu` runtime metrics (port `8431` / annotated metrics port): `duty_cycle`/`tpu_duty_cycle`, `tensorcore_utilization`, HBM `memory_used`/`memory_total`, `memory_bandwidth_utilization`.
    - LLM serving runtime `/metrics` (vLLM, vLLM-TPU, SGLang, JetStream, Triton, NIM): KV-cache usage, waiting queue depth, preemptions, TTFT/TPOT quantiles.
  - **Tier C (Autopilot / Locked-Down RBAC Fallback)**: Explicit `DegradedSources` pointing to GMP / Prometheus MCP (`kubernetes.io/container/accelerator/*`, `kubernetes.io/node/accelerator/duty_cycle`, DCGM PromQL), never fabricating `0.0%` values.
- **Surfaces, Analyzers, Graph & Kopilot**:
  - Prebaked views: `:accel`, `:gpu`, slice-aware `:tpu`, `:rclaim`, `:rslice`, `:dclass`, `:cq`, `:wl`, `:provreq`, `:jobset`, `:lws`, `:infpool`.
  - 4 deterministic zero-token analyzers (`17 -> 21`, auto-skipped via `ErrAnalyzerSkippedAPI` on CPU-only clusters): `accel_hardware_health`, `accel_utilization_waste`, `accel_scheduling_queue`, `ai_workload_runtime`.
  - Graph edges (`kaiscore/pkg/graph/builder.go`): `JobSet/LWS -> Pod -> GPU/TPU Node -> Slice/Partition`, `Pod -> ResourceClaim -> ResourceSlice -> Node`, `Kueue Workload -> LocalQueue -> ClusterQueue / ProvisioningRequest`, `InferencePool -> Pod`.
  - TUI/CLI & Kopilot: Accelerator KPI card in `PerformanceCanvasView`, `:dash accel` (or GPU/TPU mode inside `:dash compute`), unified `get_accelerator_signals` Kopilot tool, and 3 embedded SRE runbooks (`gpu-xid-nccl-triage`, `gke-tpu-slice-triage`, `llm-inference-latency-triage`).

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Kubernetes SREs, platform engineers, and ML/AI infrastructure engineers operating GKE (Standard, Autopilot, GPU, TPU), EKS, AKS, and bare-metal clusters via `kais` TUI or `kais-cli`.
- **Affected Systems / Services**:
  - `kaiscore/pkg/engine`: `AcceleratorSignals`, `AcceleratorTelemetryProvider`, `ViewSpec.SubMode`, `ServerCapabilities` extensions, prebaked accelerator/DRA/Kueue/TPU/Helm views, typed watch/log-stream contracts, `FindingCategory`, `Finding.ObservedAt`, and `AGE` health/`:dash sre` columns.
  - `kaiscore/pkg/k8s`: `InformerReader` production wiring, Aggregated Discovery, kubelet `/stats/summary` metrics, bounded DCGM/ROCm/`libtpu`/inference scrapers, Hubble TLS/mTLS, `LogOptions` streaming, Tier-0 operational verbs (`Scale`, `Delete`, `Cordon`, `Trigger`).
  - `kaiscore/pkg/remote` (new, permitted by Rule 2 `depguard`): SSH `ProxyJump`/SOCKS5, IAP/SSM/Tailscale dialers, native `remotecommand` exec/attach, `v1.EphemeralContainer` debug, auto-reconnecting port-forward.
  - `kaiscore/pkg/signals`, `kaiscore/pkg/health`, `kaiscore/pkg/graph`: Shared snapshot cache, fixed CFS/quota/OOM/upgrade/EndpointSlice logic, runtime vs posture/upgrade `:dash sre` hygiene, webhook deduplication & `ObservedAt` extraction, capped scoring & workload incident collapse, 4 new accelerator analyzers (`17 -> 21`), AI log classifiers, GPU/TPU slice & DRA/Kueue/InferencePool graph edges.
  - `kaiscore/pkg/config`, `kaiscore/pkg/policy`, `kaiscore/pkg/agent`, `kaiscore/pkg/orchestrator`, `kaiscore/skills/`: Env/Ollama auto-bootstrap, `init`/`doctor`, authenticated `models --check`, fixed MCP filter, `:dash sre --all`, `get_accelerator_signals`, 3 AI SRE `SKILL.md` runbooks, non-blocking Tier-0/AI dispatch, Tier-0 mutation policy gates.
  - `internal/tui`, `cmd/kais-tui`, `kaiscore/cmd/kais-cli`, `docs/FEATURE-MAP.md`, `evals/` (including `dash sre --all` and balanced `MESSAGE` / `AGE` column widths).
- **Third-Party Dependencies**: Minimal pure-Go additions only where unavoidable (`golang.org/x/crypto/ssh` / `x/net/proxy` for `pkg/remote` if not already transitive; `k8s.io/client-go/tools/remotecommand` and `portforward` already inside `k8s.io/client-go`). `bin/kais-cli` must remain `CGO_ENABLED=0` and `< 35 MiB`.

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - `observe` (read-only) remains the mandatory default `PolicyMode`; `--readonly` hard-blocks all Tier-0 mutations (`scale`, `restart`, `delete`, `cordon`/`drain`, `cronjob trigger`), `exec`/`debug`, and AI patches.
  - Local `secret` decode (`x`) is strictly local-terminal display only: decoded values must never enter `WorkspaceState`, `SafeProjection` outbound LLM payloads, `JSONLSessionService`, `audit.jsonl`, or Kopilot tool responses.
  - All kubelet, DCGM, ROCm, `libtpu`, inference `/metrics`, and TPU/GPU log/event telemetry must pass through `SafeProjection` and `redact.Scrubber` before reaching any LLM or audit log; zero inference prompts, request payloads, or HTTP headers are collected.
  - All `pods/proxy` scrapes (`kubelet`, `anetd`, `dcgm-exporter`, `libtpu`, inference runtimes) must run `CanI` pre-checks, enforce `--airgapped` host constraints, and degrade cleanly via `DegradedSources` on `403 Forbidden`.
- **Architectural & Build Firewalls**:
  - Preserve all `.golangci.yml` `depguard` rules (`kaiscore_isolation`, `k8s_boundary` allowing `k8s.io/*` strictly in `kaiscore/pkg/{k8s,remote}`, `adk_genai_encapsulation`, `tui_boundary`, `cmd_boundary`).
  - Maintain `CGO_ENABLED=0` static builds and `bin/kais-cli < 35 MiB`.
  - `reference/k9s/` remains untouched and gitignored.
- **Performance & Scale**:
  - Shared per-run snapshot caching and watch-backed `InformerReader` must target `< 100 ms` TUI frame redraw and `< 250 MiB` RSS on 200-node / 5,000-pod clusters (`.sdlc/bands.yaml`), with bounded scrape concurrency (`<= 4`), `2s` scrape timeouts, and `2 MiB` body caps.
- **Backward Compatibility**:
  - CPU-only clusters, non-GKE clusters, and GKE Autopilot clusters must experience zero regressions and zero spurious GPU/TPU findings (`ErrAnalyzerSkippedAPI`).
  - Existing `kais.yaml`, `views.yaml`, `k9s` skins/views fallbacks, CLI flags, and `--format json` contracts remain backward-compatible.
- **Out of Scope (Deferred to Subsequent Intents)**:
  - **P2**: GitOps-aware PR/Helm diffing, SSA/multi-step AI remediation plans, post-patch agentic verification loop, prompt caching, Vertex AI / ADC backend, `UsageMetadata` telemetry, `kais-cli mcp` server mode, SARIF/JUnit CI gates, offline PR manifest scanning.
  - **P3**: Behavioral LLM incident eval harness and indirect prompt-injection test suite.
  - **Milestone 008**: Kopilot Live Voice Steering (`docs/intent/2026-12-04-kopilot-live-voice-steering-intent.md`).
  - Background daemon (`kaisd`), multi-cluster `:dash fleet`, SQLite persistence, or live web sharing (`kais share`).

---

## 5. Resolved Decisions & Assumptions

1. **Stage 2 Split Strategy (Resolved — 4 Sequential Specs)**: Per `docs/references/lessons.md`, keep this single accepted umbrella intent (`slug: daily-driver-scale-remote-accelerators`) and execute Stage 2 sequentially as 4 focused specs (`S1: P0 Credibility & Onboarding`, `S2: P1.5 TUI Sub-Model Refactor`, `S3: P1 Scale, Ergonomics & pkg/remote`, `S4: P1.6 Unified GPU & GKE TPU Signals`) so each spec validates within `<= 3` rounds and ships independently without blocking code edits.
2. **Milestone `006` Consolidation (Resolved — Absorbed)**: Track C (`S3`: `kaiscore/pkg/remote` exec/debug/auto-PF/SSH/IAP/SSM) formally absorbs proposed Milestone `006` in `docs/plans/00-ROADMAP.md`.
3. **Exec/Debug Policy Gate (Resolved — `propose` Required)**: Interactive pod `exec` and ephemeral `debug` remain blocked in default `observe` mode and under `--readonly`, requiring `propose` mode (with audit logging) to preserve strict read-only safety defaults.
4. **Accelerator Cockpit Surface (Resolved — Dedicated `:dash accel`)**: GPU and GKE TPU fleet telemetry ships as a dedicated `:dash accel` cockpit alongside `:accel` / `:gpu` / `:tpu` views, with a compact accelerator summary link on `:dash compute` when accelerators are detected.
5. **Kubelet `/stats/summary` vs GMP/Prometheus on Autopilot (Resolved)**: Kubelet `/stats/summary` (`nodes/proxy` or `nodes/stats`) and `pods/proxy` (`9400`/`5000`/`8431`) run opportunistically behind `CanI` pre-checks and fall back honestly via `DegradedSources` to `MCPPresetPrometheus` (GMP) when cluster RBAC denies proxy access.
6. **GKE TPU Multi-Host Topology Mapping (Assumption)**: Expected host count per TPU slice is derived from `cloud.google.com/gke-tpu-accelerator` + `cloud.google.com/gke-tpu-topology` (covering `v4`, `v5e`/`v5lite`, `v5p`, `v6e`, and `7x` single-host, multi-host, and Dynamic Slicing partitions) with graceful fallback when unknown future shapes appear.
7. **Topology Graph Unfolding Track Placement (Resolved — S2 / P1.5)**: Dynamic unfolding, cursor-following column windowing, and selected-node `Wire Flow:` filtering belong in `S2` (Track B / P1.5) alongside `CanvasModel`/`LayoutMetrics` and scrollable `?` Help so `renderLayeredGraphDiagram` is refactored once before `S3` adds `:topo` `Enter` drill-down.

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Accepted on 2026-12-08 by @cc4i
- **Ready for Stage 2 (Design — Sequential S1–S4)**:
  - **S1 (P0 Credibility & Onboarding)**: `docs/specs/2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-design.md`
  - **S2 (P1.5 TUI Sub-Model Refactor)**: `docs/specs/YYYY-MM-DD-daily-driver-scale-remote-accelerators-s2-tui-refactor-design.md`
  - **S3 (P1 Scale, Ergonomics & `pkg/remote`)**: `docs/specs/YYYY-MM-DD-daily-driver-scale-remote-accelerators-s3-scale-remote-design.md`
  - **S4 (P1.6 Unified GPU & GKE TPU Signals)**: `docs/specs/YYYY-MM-DD-daily-driver-scale-remote-accelerators-s4-accelerators-design.md`
