---
slug: daily-driver-scale-remote-accelerators
kind: plan
status: in-progress
parent: docs/specs/2026-12-09-daily-driver-scale-remote-accelerators-s4-accelerators-design.md
---

# Implementation Plan: Milestone 019 — S4 (Track D / P1.6) Unified NVIDIA GPU/MIG, AMD ROCm & GKE TPU/Dynamic Slicing Signals

**Linked Spec**: [`docs/specs/2026-12-09-daily-driver-scale-remote-accelerators-s4-accelerators-design.md`](../specs/2026-12-09-daily-driver-scale-remote-accelerators-s4-accelerators-design.md)  
**Linked Intent**: [`docs/intent/2026-12-08-daily-driver-scale-remote-accelerators-intent.md`](../intent/2026-12-08-daily-driver-scale-remote-accelerators-intent.md)  
**Author**: @s4-architect  
**Date**: 2026-12-09  
**Status**: `in-progress` (promoted per Milestone 019 authorization)

---

## 1. Architectural Alignment & Non-Negotiable Constraints

1. **Zero New External Go Dependencies & Hard `< 35 MiB` Binary Budget**:
   - Post-S3 static `CGO_ENABLED=0` `bin/kais-cli` sits at `35,932,546` bytes (`34.27 MiB`, `767 KiB` headroom under the `36,700,160`-byte `35 MiB` gate in `Makefile` / `.goreleaser.yaml`).
   - Milestone 019 adds **0** new modules to `go.mod` or `kaiscore/go.mod`. All Tier-A accounting, GKE TPU topology/Dynamic Slicing math, RE2 AI log classifiers, streaming Prometheus parsers, and `SKILL.md` runbooks are lean pure-Go stdlib + existing packages (`< 200 KiB` projected binary delta).
2. **All 5 Architectural Firewalls Preserved** (`.golangci.yml`, `kaiscore/pkg/engine/firewall_test.go`, `internal/tui/firewall_test.go`):
   - `kaiscore/**`: zero `derailed/k9s`, `tview`, `tcell`, `charmbracelet`, `charm.land`.
   - `kaiscore/pkg/**`: only `pkg/k8s` and `pkg/remote` import `k8s.io/*`.
   - Repo-wide: only `kaiscore/pkg/agent/**` imports `google.golang.org/{adk,genai}`.
   - Zero `pkg/agent <-> pkg/orchestrator`, zero `pkg/orchestrator -> pkg/doctor`, zero `pkg/k8s`/`pkg/remote`/`pkg/agent` in `internal/tui`, zero `cobra` in `kaiscore/pkg/**`.
3. **Pure-Go Topology Sharing Without Circular Imports**:
   - Place GKE TPU topology/slice & Dynamic Slicing helpers (`ParseTPUTopology`, `ResolveTPUExpectedHosts`, `ParseTPUDynamicPartitions`, `BuildTPUSliceSummaries`, `ComputeNodeAcceleratorInventory`) inside `kaiscore/pkg/engine/accel.go` so `pkg/k8s`, `pkg/signals`, `pkg/health`, and `pkg/graph` all consume one canonical pure-Go implementation with zero duplication or import cycles.
4. **S1/S2/S3 Interop & Single-Flight Guarantee**:
   - Extend S3's `engine.SnapshotCacheReader` (`snapshot_cache.go`) with `AsAcceleratorTelemetryProvider` singleflight coalescing and defensive cloning (preserving stub non-satisfaction — `SnapshotCacheReader` itself still implements only `ClusterReader`).
   - Extend `engine.ViewSubMode` with `dash-accel`, `accel-list`, `gpu-list`, `tpu-list` (registering `dash-accel` in `IsLiveDash()`).
   - Zero fabricated `0.0%` utilization metrics: unavailable Tier-B/Tier-C utilization sets `UtilizationAvailable = false` and renders `"n/a"` (`HasBar = false`).
   - Zero unresolved design decisions remain; all 6 decisions in Spec S4 §1 and all 5 Round-1 carry-overs (`CO-1..CO-5`) are locked below.

---

## 2. File Change Map

### Wave 1 — Foundation (`kaiscore/pkg/engine` + `kaiscore/skills/`) — Owner: `@s4-architect`

| Action | File | Responsibility |
| :--- | :--- | :--- |
| Modify | `kaiscore/pkg/engine/types.go` | Add `ViewSubModeDashAccel`, `ViewSubModeAccelList`, `ViewSubModeGPUList`, `ViewSubModeTPUList` to constants, `Valid()`, and add `ViewSubModeDashAccel` to `IsLiveDash()`. |
| Modify | `kaiscore/pkg/engine/contracts.go` | Add 23 multi-version AI CRD GVR constants (DRA, Kueue, JobSet, LWS, DWS, Inference Extension); extend `ServerCapabilities` (+10 JSON fields: `NVIDIAGPU`, `GoogleTPU`, `AMDGPU`, `DCGMExporter`, `DRA`, `Kueue`, `JobSet`, `LeaderWorkerSet`, `ProvisioningRequest`, `InferenceExtension`); add `AppPerformanceReport.{AcceleratorSignals,AILogSignals}`; export `AcceleratorKind`, `AcceleratorSignalsQuery`, `AcceleratorKindTotals`, `AcceleratorFleetSummary`, `TPUDynamicPartition`, `TPUSliceSummary`, `AcceleratorNodeSummary`, `AcceleratorDeviceTelemetry`, `InferenceServingMetrics`, `AILogSignal`, `AcceleratorSignals`, `AcceleratorTelemetryProvider`, and `CloneAcceleratorSignals`. |
| Create | `kaiscore/pkg/engine/accel.go` | Pure-Go GKE TPU topology/slice & Dynamic Slicing resolver (`v4`/`v5e`/`v5lite`/`v5p`/`v6e`/`7x` + unknown-shape `ExpectedHosts=0` fallback), node accelerator capacity/label extraction helpers, and `FormatDashAccelView`, `FormatDashComputeViewWithAccel`, `FormatAccelListView`, `FormatGPUListView`, `FormatTPUListView` (`ViewSpec.Validate()`-clean, `"n/a"` on unavailable telemetry). |
| Modify | `kaiscore/pkg/engine/snapshot_cache.go` | Add `accelSignals map[string]*sfCall[*AcceleratorSignals]` + `AsAcceleratorTelemetryProvider(r ClusterReader)` with singleflight coalescing and defensive cloning (preserving stub non-satisfaction). |
| Modify | `kaiscore/pkg/engine/tables.go` | Add `"deviceclasses"`, `"resourceslices"`, `"clusterqueues"` to `clusterScopedResources`; add all 11 AI CRD canonical names & short aliases to `canonicalResourceDisplayNames` (`ResourceDisplayName`). |
| Modify | `kaiscore/pkg/engine/table_registry.go` | Register 11 prebaked AI CRD view definitions (`29 -> 40`: `:rclaim`, `:rslice`, `:dclass`, `:cq`, `:lq`, `:wl`, `:provreq`, `:jobset`, `:lws`, `:infpool` for both `inference.networking.k8s.io` and `inference.networking.x-k8s.io`, `:infmodel`) with strict nil/type guards and `RowSeverity`. |
| Create | `kaiscore/pkg/engine/accel_test.go` | Full behavioral TDD coverage for Wave 1 contracts, `ViewSubMode`, `SnapshotCacheReader` singleflight + `-race` copy safety (`CO-2`), TPU topology/Dynamic Slicing/unknown-shape fallback, cluster-scoped GVRs, `ResourceDisplayName`, all 11 prebaked CRD views (compact/wide/severity/nil-safe), and all 5 accelerator view formatters. |
| Create | `kaiscore/skills/gpu-xid-nccl-triage/SKILL.md` | Lean SRE runbook for NVIDIA GPU/MIG & AMD ROCm hardware faults (`XID`, `ECC_DBE`, NVLink/XGMI, throttling), CUDA/HIP OOM, NCCL/RCCL timeout, gang-lock waste, DRA/Kueue stalls. |
| Create | `kaiscore/skills/gke-tpu-slice-triage/SKILL.md` | Lean SRE runbook for GKE TPU `v4`/`v5e`/`v5p`/`v6e`/`7x` single/multi-host slices, Dynamic Slicing `DEGRADED`, `TPUUnhealthy`/Spot preemption, DWS/Kueue stalls, XLA HBM OOM, `libtpu` lockfile, ICI/Megascale, Orbax stalls. |
| Create | `kaiscore/skills/llm-inference-latency-triage/SKILL.md` | Lean SRE runbook for vLLM/vLLM-TPU/SGLang/JetStream/Triton/NIM TTFT/TPOT/ITL spikes, KV-cache saturation, preemptions, `InferencePool`/`InferenceModel` EPP routing, and `LeaderWorkerSet` faults. |
| Modify | `kaiscore/skills/embed.go` | Add the 3 new `SKILL.md` files to `BuiltinFS` (`5 -> 8`). |
| Create | `kaiscore/skills/embed_test.go` | Verify `BuiltinFS` embeds all 8 runbooks with valid YAML frontmatter and canonical sections. |

### Wave 2 — Core Engine Data, Signals, Analyzers & Graph (4 Strictly Disjoint Parallel Workers)

| Worker | Owned Package | Action & Files | Responsibility |
| :--- | :--- | :--- | :--- |
| **2A** | `kaiscore/pkg/k8s` | Modify `kaiscore/pkg/k8s/client.go`, `kaiscore/pkg/k8s/discovery.go`, `kaiscore/pkg/k8s/direct.go`, `kaiscore/pkg/k8s/informer.go`; Create `kaiscore/pkg/k8s/accel_metrics.go`, `kaiscore/pkg/k8s/accel_metrics_test.go` | Harden `restHelper.ProxyGet` & add `PodProxyStreamGetter.ProxyGetStream` (RFC 1123 `ns`/`pod`, numeric `port`, strict `metrics`-ending relative `subPath`, `3xx` refusal, `2 MiB` cap, `scrubK8sErrorText`, `CO-1`). Add multi-version AI CRD aliases + cross-group `inference.networking.k8s.io > inference.networking.x-k8s.io` precedence (`CO-3`) + 6 API capabilities in `discovery.go`. Add race-safe `accelCapsMu` `60s` hardware/exporter cache merged onto copied `*ServerCapabilities` in `direct.go` (`CO-5`). Implement `DirectReader.AcceleratorSignals` (compile-time check on `*DirectReader` and `*InformerReader`): Tier-A inventory + TPU slices + graceful `403` `nodes` fallback; Tier-B `CanI(candidateNS, pods, list)` + per-pod `CanI(pod.Ref.Namespace, pods/proxy, get)` + numeric named-port `metrics`/`tpu-metrics` resolution in `1024..65535` (`CO-4`); single-flight `2s` cache (`<= 4` conc, `<= 8` targets, `2s`/pod, `5s` total, `2 MiB` streaming cap); pure-Go DCGM (`9400`), AMD ROCm (`5000`), `libtpu` (`8431`), and LLM `/metrics` parsers; Tier-C honest Autopilot GMP MCP fallback hint. |
| **2B** | `kaiscore/pkg/signals` | Create `kaiscore/pkg/signals/accel.go`, `kaiscore/pkg/signals/ai_logs.go`, `kaiscore/pkg/signals/accel_test.go`; Modify `kaiscore/pkg/signals/collector.go`, `kaiscore/pkg/signals/logs.go` | Pure-Go Tier-A fleet inventory + gang-lock waste calculator (`JobSet`/`LWS`/`Kueue`/`StatefulSet`/TPU slices), post-scrub RE2 AI log & K8s event classifiers (`cuda_oom`, `nccl_timeout`, `xla_hbm_oom`, `libtpu_init_crash`, `ici_megascale_timeout`, `orbax_checkpoint_stall`, zero secret leaks), and `Collector.AnalyzeWorkload` enrichment with workload-scoped `AcceleratorSignals` + `AILogSignals` via `engine.AsAcceleratorTelemetryProvider`. |
| **2C** | `kaiscore/pkg/health` | Create `kaiscore/pkg/health/analyzers_accel.go`, `kaiscore/pkg/health/analyzers_accel_test.go`; Modify `kaiscore/pkg/health/runner.go`, `kaiscore/pkg/health/correlator.go`, `kaiscore/pkg/health/health_test.go` | Implement Analyzers #18–21 (`accel_hardware_health`, `accel_utilization_waste`, `accel_scheduling_queue`, `ai_workload_runtime`) using `engine.AsAcceleratorTelemetryProvider` (automatic per-run singleflight coalescing via `SnapshotCacheReader`, `CO-2`), auto-skipping on CPU-only clusters via `ErrAnalyzerSkippedAPI`, real Kubernetes `ObservedAt`, bounded `<= 4` failing pod logs x `100` lines scrubbed prior to regex. Register all 4 in `runner.go` (`17 -> 21`), extend `isWorkloadControllerResource` (`jobsets`, `leaderworkersets`, `jobs`) in `correlator.go`, and update count assertions in `health_test.go`. |
| **2D** | `kaiscore/pkg/graph` | Modify `kaiscore/pkg/graph/builder.go`; Create `kaiscore/pkg/graph/accel_graph_test.go` | Add capability-gated `JobSet -> Job -> Pod`, `LeaderWorkerSet -> StatefulSet/Pod`, `Node -> TPUSlice` / `Node -> TPUPartition` (marking `Broken: true` on incomplete/unhealthy/preempting slices & `DEGRADED` partitions), `ResourceClaim -> DeviceClass` / `Pod -> ResourceClaim`, `Kueue Workload -> LocalQueue -> ClusterQueue` / `ProvisioningRequest`, and `InferenceModel -> InferencePool -> Pod` edges, plus `Graph.AcceleratorOverview(ns)`. |

### Wave 3 — Orchestrator, Kopilot/Doctor & TUI Surfaces (3 Strictly Disjoint Parallel Workers)

| Worker | Owned Packages | Action & Files | Responsibility |
| :--- | :--- | :--- | :--- |
| **3A** | `kaiscore/pkg/orchestrator` | Modify `kaiscore/pkg/orchestrator/orchestrator.go`, `kaiscore/pkg/orchestrator/dash.go`, `kaiscore/pkg/orchestrator/views_state.go`, `kaiscore/pkg/orchestrator/router_tier0.go`, `kaiscore/pkg/orchestrator/orchestrator_test.go` | Dispatch `:accel`, `:gpu`, `:tpu`, `:dash accel` (sortable via `cacheFixedSortableView`); wire `:dash compute` to query `AcceleratorSignals` strictly with `IncludeTierB: false` (`CO-2`) and call `FormatDashComputeViewWithAccel`; wire `:rclaim`/`:rslice`/`:dclass`/`:cq`/`:lq`/`:wl`/`:provreq`/`:jobset`/`:lws`/`:infpool`/`:infmodel` (cluster-scoped `-n`/`-A` stripping via `IsClusterScopedGVR`); append `get_accelerator_signals` to `system2ToolNames`. |
| **3B** | `kaiscore/pkg/agent`, `kaiscore/pkg/doctor` | Modify `kaiscore/pkg/agent/tools.go`, `kaiscore/pkg/agent/callbacks.go`, `kaiscore/pkg/agent/runtime.go`, `kaiscore/pkg/agent/skills.go`, `kaiscore/pkg/agent/agent_test.go`, `kaiscore/pkg/doctor/doctor.go`, `kaiscore/pkg/doctor/doctor_test.go` | Add read-only `get_accelerator_signals` System 2 tool (bounded `<= 20` slices, `<= 25` nodes, `<= 32` devices, `<= 20` inference rows, scrubbed ViewSpec + `:dash accel` chip); extend `scrubViewSpec` (`callbacks.go`) and `cloneScrubbedPerf` (`runtime.go`) for `AcceleratorSignals` & `AILogSignals`; update `kopilotSkillSystemInstruction`, `get_cluster_health` `17 -> 21` descriptions, and `agent_test.go` (`5 -> 8` skills). Add 9th `accelerators` pre-flight check to `doctor/doctor.go` (`DoctorStatusSkip` on CPU-only, `DoctorStatusWarn` with GMP hint on Autopilot `403`, zero URL/credential leaks). |
| **3C** | `internal/tui` | Modify `internal/tui/commands.go`, `internal/tui/views.go`, `internal/tui/views_test.go`, `internal/tui/commands_test.go` | Register 14 new `commandSpecs` (`:accel`, `:gpu`, `:tpu`, `:rclaim`, `:rslice`, `:dclass`, `:cq`, `:lq`, `:wl`, `:provreq`, `:jobset`, `:lws`, `:infpool`, `:infmodel`) + Stage-2 `:dash accel`; update `FormatPaneTitle` (`ViewSubModeDashAccel`, `ViewSubModeAccelList`, `ViewSubModeGPUList`, `ViewSubModeTPUList`), `normalizeResourceTitleBase` (`.resource.k8s.io`, `.kueue.x-k8s.io`, `.jobset.x-k8s.io`, `.leaderworkerset.x-k8s.io`, `.autoscaling.x-k8s.io`, `.inference.networking.k8s.io`, `.inference.networking.x-k8s.io`), `classifyColRole` (`STATE`/`ADMITTED`/`PROVISIONED`/`ACTIVE`/`UTIL%`/`MEM%`/`DUTY/HBM`/`HEALTH/SLICE`), `classifyGraphNodeTier`/`shortGraphKind`, and `renderPerformanceAccelCard` (`AI ACCELERATOR SIGNALS` card in `PerformanceCanvasView` + `extractPerformanceCopy`, rendering `"n/a"` on Tier C). |

### Wave 4 — CLI Wiring, Evals Lock, Docs & Full Verification — Owner: Integration Worker / `@s4-architect`

| Action | File | Responsibility |
| :--- | :--- | :--- |
| Modify | `kaiscore/cmd/kais-cli/root.go`, `kaiscore/cmd/kais-cli/format.go`, `kaiscore/cmd/kais-cli/cli_test.go` | Register `accel`, `gpu`, `tpu`, `dash accel`, and 11 AI CRD subcommands; render `AI ACCELERATOR SIGNALS` & `"n/a"` rows in `kais-cli perf` (`table`/`md`, preserving JSON); update `17 -> 21` analyzer help/test expectations. |
| Modify | `evals/eval-config.json`, `evals/manifest.json` | Add the 3 new embedded `SKILL.md` paths to `eval-phase1-embedded-skills` and regenerate `evals/manifest.json` via `.sdlc/scripts/audit_eval_integrity.py --update-manifest` (`CO-5`). |
| Modify | `docs/FEATURE-MAP.md`, `docs/plans/00-ROADMAP.md`, `docs/plans/2026-12-09-daily-driver-scale-remote-accelerators-s4-accelerators-plan.md` | Finalize shipped descriptions, verify `make verify`, `make eval`, `make check-bands`, and `make build-cli` (`bin/kais-cli < 35 MiB`). |

---

## 3. Execution Waves & TDD Checklist (`Red -> Green -> Refactor`)

Every wave follows strict Behavioral TDD (`Red -> Green -> Refactor -> make verify`) with boundary-only mocking and zero weakened assertions.

### Wave 1: Pure-Go Engine Contracts, TPU Topology, Prebaked CRD Views & Embedded Runbooks
- [x] **1.1 (Red)**: Author failing tests in `kaiscore/pkg/engine/accel_test.go` covering `AcceleratorKind.Valid()`, `ViewSubMode` (+4 constants & `IsLiveDash()`), `ServerCapabilities` (+10 JSON fields), `AppPerformanceReport.{AcceleratorSignals,AILogSignals}`, `SnapshotCacheReader` `AsAcceleratorTelemetryProvider` singleflight coalescing & defensive `-race` copy safety (`CO-2`), GKE TPU topology/Dynamic Slicing/unknown-shape fallback, `IsClusterScopedGVR`, `ResourceDisplayName`, all 11 prebaked AI CRD views (compact/wide/`RowSeverity`/nil-safe `Raw`), and `FormatDashAccelView`/`FormatDashComputeViewWithAccel`/`FormatAccelListView`/`FormatGPUListView`/`FormatTPUListView`.
- [x] **1.2 (Green — `pkg/engine`)**: Implement `types.go`, `contracts.go`, `accel.go`, `snapshot_cache.go`, `tables.go`, and `table_registry.go` (`29 -> 40` views).
- [x] **1.3 (Green — `skills/`)**: Author concise `gpu-xid-nccl-triage/SKILL.md`, `gke-tpu-slice-triage/SKILL.md`, `llm-inference-latency-triage/SKILL.md` and wire into `kaiscore/skills/embed.go` (`5 -> 8`) + `embed_test.go`.
- [x] **1.4 (Verify Wave 1)**: Run `gofmt -s -w kaiscore/pkg/engine kaiscore/skills` and `(cd kaiscore && GOWORK=off go vet ./pkg/engine/... ./skills/... && GOWORK=off go test -race -count=1 ./pkg/engine/... ./skills/...)`.

### Wave 2: Parallel Core Data Plane, Signals, Analyzers & Graph
- [x] **2A (`pkg/k8s`)**: Hardened `ProxyGet`/`ProxyGetStream` (`CO-1`), multi-version AI CRD discovery + cross-group `InferencePool` precedence (`CO-3`), per-NS `CanI` + numeric named-port resolution (`CO-4`), `accelCapsMu` race-safe merge (`CO-5`), Tier-B bounded DCGM/ROCm/`libtpu`/LLM streaming scrapers, Tier-C Autopilot fallback.
- [x] **2B (`pkg/signals`)**: Tier-A inventory + gang-lock waste, post-scrub RE2 AI log/event classifiers (`6` categories), `AnalyzeWorkload` accelerator enrichment.
- [x] **2C (`pkg/health`)**: 4 analyzers (`17 -> 21`), CPU-only `ErrAnalyzerSkippedAPI`, singleflight Tier-B coalescing verification (`CO-2`), `JobSet`/`LWS`/`Job` correlator collapse.
- [x] **2D (`pkg/graph`)**: Capability-gated AI accelerator nodes/edges + `Broken: true` TPU slice/partition propagation + `Graph.AcceleratorOverview(ns)`.

### Wave 3: Parallel Orchestrator, Kopilot/Doctor & TUI Integration
- [x] **3A (`pkg/orchestrator`)**: `:accel`, `:gpu`, `:tpu`, `:dash accel`, `:dash compute` Tier-A-only summary link (`CO-2`), 11 AI CRD views, `system2ToolNames`.
- [x] **3B (`pkg/agent` + `pkg/doctor`)**: `get_accelerator_signals`, `scrubViewSpec` & `cloneScrubbedPerf` scrubbing, `5 -> 8` skill counts in `agent_test.go`, 9th `accelerators` check in `doctor`.
- [x] **3C (`internal/tui`)**: 14 `commandSpecs` + `:dash accel`, `FormatPaneTitle` + `normalizeResourceTitleBase`, cell roles, graph tiers, `renderPerformanceAccelCard` + `extractPerformanceCopy`.

### Wave 4: CLI, Eval Manifest Lock, Binary Budget & Final Gate
- [ ] **4.1 (`cmd/kais-cli`)**: `accel`, `gpu`, `tpu`, `dash accel`, 11 AI CRD subcommands, `perf` accel rows, `cli_test.go` (`17 -> 21`).
- [ ] **4.2 (`evals/`)**: Update `evals/eval-config.json` + regenerate `evals/manifest.json` (`CO-5`).
- [ ] **4.3 (Full Gate)**: `make verify && make eval && make check-bands && make build-cli` (verify `bin/kais-cli < 36,700,160` bytes) + independent read-only verifier audit.

---

## 4. Risks & Mitigations

| Risk | Likelihood | Impact | Mitigation |
| :--- | :--- | :--- | :--- |
| `bin/kais-cli` breaches `35 MiB` (`767 KiB` headroom after S3) | Medium | High | Zero new external Go dependencies; concise pure-Go parsers & lean `< 25`-line `SKILL.md` files; measure `stat -f%z bin/kais-cli` in Wave 4. |
| Tier-B scrape amplification across concurrent analyzers or 5s `:dash compute` ticks | Medium | High | Singleflight `AsAcceleratorTelemetryProvider` on `SnapshotCacheReader` + `DirectReader` `2s` singleflight cache (`CO-2`); `:dash compute` passes `IncludeTierB: false`. |
| Untrusted Pod annotations causing SSRF or redirect leak on `pods/proxy` | Low | Critical | Hardened `ProxyGet`/`ProxyGetStream` validates RFC 1123 `ns`/`pod`, numeric `port` (`1024..65535` on annotations/named ports), `metrics`-ending relative `subPath`, and refuses `3xx` (`CO-1`). |
| GKE Autopilot `403` proxy loops or fabricated `0.0%` utilization | Medium | High | Per-NS `CanI(candidateNS, pods, list)` + per-pod `CanI(pod.Ref.Namespace, pods/proxy, get)` (`CO-4`); on denial emit `0` proxy calls, `UtilizationAvailable: false` (`"n/a"`), and GMP MCP hint. |
| Data race on lazy hardware capabilities cache in `DirectReader` | Low | High | Guard hardware flags with `accelCapsMu sync.RWMutex` and merge strictly onto a freshly copied `*ServerCapabilities` (`CO-5`). |

---

## 5. Rollback Strategy

- All S4 additions are additive optional interfaces (`AcceleratorTelemetryProvider`), additive JSON fields (`omitempty`), capability-gated graph edges, and CPU-only auto-skipped analyzers (`ErrAnalyzerSkippedAPI`).
- Rolling back any wave or the entire milestone requires only `git revert` of the S4 commit(s) and regenerating `evals/manifest.json` + `docs/INDEX.md`; zero persisted user schema migrations or destructive config changes occur.

---

## 6. Verification & Proof Matrix (Including Round-1 Carry-Overs `CO-1..CO-5`)

| ID / Gate | Target Requirement | Planned Automated Test / Proof Command | Wave |
| :--- | :--- | :--- | :--- |
| **CO-1** | Hardened `ProxyGet`/`ProxyGetStream` RFC 1123, numeric port, `metrics`-only relative `subPath`, `3xx` refusal, `2 MiB` cap, annotation rejection | `TestProxyGetHardeningAndAnnotationValidation` (`kaiscore/pkg/k8s`) | Wave 2A |
| **CO-2** | Single-flight Tier-B coalescing (`<= 1` scrape across concurrent analyzers) + `:dash compute` `IncludeTierB: false` | `TestSnapshotCacheAcceleratorTelemetrySingleflight` (`pkg/engine`), `TestHealthRunnerSingleTierBScrape` (`pkg/health`), `TestDashComputeTierAOnly` (`pkg/orchestrator`) | Waves 1, 2C, 3A |
| **CO-3** | Cross-group `inference.networking.k8s.io > inference.networking.x-k8s.io` alias precedence regardless of discovery slice order | `TestDiscoveryInferencePoolCrossGroupPrecedence` (`kaiscore/pkg/k8s`) | Wave 2A |
| **CO-4** | Per-namespace `CanI(candidateNS, pods, list)` + per-pod `CanI(pod.Ref.Namespace, pods/proxy, get)` + named-port `metrics`/`tpu-metrics` numeric resolution (`1024..65535`) | `TestAcceleratorCanIPerNamespaceAndNamedPortResolution` (`kaiscore/pkg/k8s`) | Wave 2A |
| **CO-5** | Race-safe `accelCapsMu` `Capabilities()` merge + `evals/manifest.json` SHA-256 lock synced with `evals/eval-config.json` | `TestDirectReaderCapabilitiesAccelMergeRace` (`kaiscore/pkg/k8s`) + `make eval` | Waves 2A, 4 |
| **Wave 1 Gate** | Engine contracts, TPU topology/Dynamic Slicing, 40-view registry, 8 embedded skills | `(cd kaiscore && GOWORK=off go vet ./pkg/engine/... ./skills/... && GOWORK=off go test -race -count=1 ./pkg/engine/...)` | Wave 1 |
| **Full Gate** | Repo-wide verification, firewalls, eval integrity, control bands, `< 35 MiB` static CLI | `make verify && make eval && make check-bands && make build-cli` | Wave 4 |
