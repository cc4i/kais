---
slug: daily-driver-scale-remote-accelerators
kind: spec
status: approved
---

# Spec S4 (Track D / P1.6): Unified NVIDIA GPU/MIG, AMD ROCm & GKE TPU/Dynamic Slicing AI-Accelerator Signals

**Linked Intent**: [`docs/intent/2026-12-08-daily-driver-scale-remote-accelerators-intent.md`](../intent/2026-12-08-daily-driver-scale-remote-accelerators-intent.md)  
**Author**: @s4-architect  
**Date**: 2026-12-09  
**Status**: Approved (2026-12-09)  

---

## 1. Overview & Scope

- **Summary**: Deliver provider-neutral, zero-dependency AI-accelerator observability across NVIDIA GPUs/MIG, AMD ROCm GPUs, and GKE Cloud TPUs (single-host, multi-host slices, and Dynamic Slicing partitions) in two tightly scoped incremental phases (`P1.6a` + `P1.6b`) inside `kaiscore`, `kais-cli`, `internal/tui`, and `cmd/kais-tui`:
  - **Phase P1.6a (Tier A Zero-RBAC Control Plane, Prebaked Views, Graph & Core Analyzers)**:
    1. **Pure-Go Accelerator Contracts (`kaiscore/pkg/engine/`)**: Provider-neutral `AcceleratorKind`, `AcceleratorSignals`, `AcceleratorTelemetryProvider` (optional interface preserving all existing `ClusterReader` stubs), extended `ServerCapabilities` (`16 -> 26` additive JSON fields), multi-version GVR constants for DRA (`resource.k8s.io`), Kueue (`kueue.x-k8s.io`), `JobSet` (`jobset.x-k8s.io`), `LeaderWorkerSet` (`leaderworkerset.x-k8s.io`), DWS `ProvisioningRequest` (`autoscaling.x-k8s.io`), and Gateway API Inference Extension (`inference.networking.k8s.io` / `inference.networking.x-k8s.io`).
    2. **Tier A Control-Plane Engine (`kaiscore/pkg/signals/`, `kaiscore/pkg/k8s/discovery.go`, `kaiscore/pkg/k8s/accel_metrics.go`)**: Pure-Go Node capacity/allocatable vs Pod request accounting (`nvidia.com/gpu`, `nvidia.com/mig-*`, `google.com/tpu`, `amd.com/gpu`, `habana.ai/gaudi` + DRA `ResourceClaim` refs), gang-lock waste detection (`JobSet`/`LWS`/`Kueue`/`StatefulSet`/TPU slices), GKE TPU slice completeness & topology engine (`v4`, `v5e`/`v5lite`, `v5p`, `v6e`, `7x`, plus unknown-shape fallback), Dynamic Slicing partition inspection (`gke-tpu-partition-<shape>-{id,state}`), `TPUUnhealthy`/Spot preemption cascade correlation, DRA/Kueue/DWS/InferencePool auditing, and post-scrub RE2 AI log & Kubernetes event classifiers (`cuda_oom`, `nccl_timeout`, `xla_hbm_oom`, `libtpu_init_crash`, `ici_megascale_timeout`, `orbax_checkpoint_stall`).
    3. **Prebaked Views, Synthesized Fleet Tables, Graph & 4 Analyzers (`17 -> 21`)**: Three fixed sortable fleet tables (`:accel`, `:gpu`, slice-aware `:tpu`), `11` prebaked customizable CRD views in `viewRegistry` (`29 -> 40`: `:rclaim`, `:rslice`, `:dclass`, `:cq`, `:lq`, `:wl`, `:provreq`, `:jobset`, `:lws`, `:infpool` `v1`/`v1alpha2`, `:infmodel`), capability-gated `BlastRadiusGraph` accelerator edges + `Graph.AcceleratorOverview(ns)` + `Correlate` controller expansion (`jobsets`, `leaderworkersets`, `jobs`), and `4` deterministic zero-token analyzers (`accel_hardware_health`, `accel_utilization_waste`, `accel_scheduling_queue`, `ai_workload_runtime`) that auto-skip cleanly on CPU-only clusters via `ErrAnalyzerSkippedAPI`.
  - **Phase P1.6b (Hardened Tier B `pods/proxy` Scrapers, Tier C Autopilot Fallback, `:dash accel`, Kopilot Tool & Runbooks)**:
    1. **Hardened `restHelper.ProxyGet` & Streaming `ProxyGetStream` (`kaiscore/pkg/k8s/client.go`)**: Upgrade pod-proxy execution with strict RFC 1123 `ns`/`pod` validation, numeric `port` validation, strict `metrics`-ending relative `subPath` allowlist, `CheckRedirect` `3xx` refusal, `2 MiB` streaming cap, and `scrubK8sErrorText` sanitization before adding any Tier-B scraper.
    2. **Tier B Bounded `pods/proxy` Scrapers (`kaiscore/pkg/k8s/accel_metrics.go`)**: `CanI`-gated, bounded (`<= 4` concurrency, `<= 8` targets/scrape, `2s` per-pod timeout, `5s` total budget, `2 MiB` streaming body cap) pure-Go Prometheus parsers for NVIDIA DCGM (`9400`), AMD ROCm (`5000`), GKE TPU `libtpu` (`8431` or validated annotation/named port), and LLM serving `/metrics` (vLLM, vLLM-TPU, SGLang, JetStream, Triton, NIM).
    3. **Tier C Honest Autopilot / `403` Fallback**: Never issue forbidden proxy calls on `CanI == false`; never fabricate `0.0%` utilization or KV-cache usage; render `"n/a"` with scrubbed `DegradedSources` pointing operators/Kopilot to `MCPPresetPrometheus` / GMP metrics (`kubernetes.io/container/accelerator/*`, `kubernetes.io/node/accelerator/duty_cycle`, `DCGM_FI_DEV_*`).
    4. **Cockpits, TUI/CLI, `doctor`, Kopilot & Embedded Runbooks**: Dedicated `:dash accel` cockpit (`<= 4` KPIs, `<= 4` chips), compact accelerator summary link on `:dash compute` when `Detected == true`, `AI ACCELERATOR SIGNALS` card in `PerformanceCanvasView` & `kais-cli perf`, 9th `accelerators` check in `kais doctor` (skipped on CPU-only clusters), read-only `get_accelerator_signals` System 2 tool, and `3` new embedded SRE runbooks (`5 -> 8`: `gpu-xid-nccl-triage`, `gke-tpu-slice-triage`, `llm-inference-latency-triage`).
- **Target Users**: Kubernetes SREs, AI/ML platform engineers, and inference reliability engineers operating GKE Standard, GKE Autopilot (GPU/TPU), EKS, AKS, and bare-metal GPU clusters via `kais` TUI or `kais-cli`.
- **In Scope**: Track D (`P1.6a` + `P1.6b`) across `kaiscore/pkg/{engine,k8s,signals,health,graph,orchestrator,agent,doctor}`, `kaiscore/skills/`, `kaiscore/cmd/kais-cli/`, `internal/tui/`, `evals/eval-config.json`, and `docs/FEATURE-MAP.md`.
- **Out of Scope**:
  - Direct host-device access, NVML/ROCm CGO libraries, `nvidia-smi`/`rocm-smi` shell execution, or importing `github.com/prometheus/client_golang` / vendor GPU SDKs.
  - Invoking cloud APIs (`gcloud`, GCP Cloud Monitoring API, AWS CloudWatch) directly outside Kubernetes API / configured `MCPPresetPrometheus` MCP boundaries.
  - Collecting LLM inference prompts, completions, request/response bodies, cookies, user IDs, or HTTP headers.
  - Auto-cordoning, draining, rebooting nodes, or mutating workloads/queues/claims without explicit `PolicyGate` + `DryRunAll` + HITL approval.
  - Multi-cluster `:dash fleet` aggregation, P2 GitOps PR diffing / Vertex AI ADC / `kais-cli mcp` server, or P3 behavioral LLM eval harnesses.

### Resolved Design Decisions (Aligned with Intent §5 Decisions #4, #5, #6)

| Design Question | Decision | Rationale & Contract Impact |
| :--- | :--- | :--- |
| **Q1. Dedicated Cockpit vs `:dash compute` Embedding** *(Intent Decision #4)* | Ship dedicated **`:dash accel`** (`kais-cli dash accel`) alongside `:accel`, `:gpu`, and slice-aware `:tpu`, AND surface a compact accelerator summary + chip #4 link (`:dash accel`) inside `:dash compute` strictly when `AcceleratorSignals.Detected == true` using **Tier-A only (`IncludeTierB: false`)**. | Keeps `:dash compute` crisp (`<= 4` KPIs, `<= 4` chips), adds zero `pods/proxy` scrape latency on 5s `:dash compute` live ticks, and leaves CPU-only clusters completely unchanged while giving AI operators instant discovery from `:dash compute` and a full fleet cockpit on `:dash accel`. |
| **Q2. `ServerCapabilities` Cold-Start Purity vs Hardware Detection** | Populate the 6 API-group flags (`DRA`, `Kueue`, `JobSet`, `LeaderWorkerSet`, `ProvisioningRequest`, `InferenceExtension`) plus opportunistic `nvidia.com`/`amd.com` CRD hints in `DiscoveryRegistry.ensureLoaded()`. Populate `NVIDIAGPU`, `GoogleTPU`, `AMDGPU`, and `DCGMExporter` lazily via a `60s`-TTL cache on `DirectReader` guarded by a dedicated `accelCapsMu sync.RWMutex` after Tier-A scans, merging cached flags onto the freshly copied `*ServerCapabilities` returned by `DiscoveryRegistry.Capabilities()` (`discovery.go:298`). | Preserves zero-Node-list cold-start latency, avoids `403` RBAC failures on `Capabilities()` for namespace-scoped operators (matching `HubbleRelay` in Milestone 013), guarantees `go test -race` safety during concurrent reads/writes, and honors pre-populated `ServerCapabilities` structs in unit tests. |
| **Q3. Optional `AcceleratorTelemetryProvider` vs Modifying `ClusterReader`** | Define optional `engine.AcceleratorTelemetryProvider` implemented by `*k8s.DirectReader` (and inherited automatically by `*k8s.InformerReader` via embedded `*DirectReader` at `kaiscore/pkg/k8s/informer.go:45-46`). | Zero breaking changes to existing `ClusterReader` mocks/fakes across `pkg/{health,signals,graph,orchestrator,agent}` and `cmd/kais-cli`; follows `NodeStatsProvider` (`contracts.go:227-229`) and `NetworkTelemetryProvider` (`contracts.go:979-981`). |
| **Q4. Autopilot RBAC & `pods/proxy` Hardening** *(Intent Decision #5)* | Harden `restHelper.ProxyGet` (`client.go:279-325`) and add streaming `ProxyGetStream` with RFC 1123 `ns`/`pod`, numeric `port`, `metrics`-only relative `subPath`, `3xx` refusal, `2 MiB` cap, and `CanI` pre-checks. On `CanI == false` / `403`, retain Tier A `100%`, set `UtilizationAvailable = false` (`"n/a"`), and point `DegradedSources` to `MCPPresetPrometheus` (GMP). | Prevents `403` storms on GKE Autopilot, closes SSRF/path-traversal vectors from untrusted Pod annotations (`prometheus.io/port`, `prometheus.io/path`), and guarantees zero fabricated `0.0%` utilization metrics. |
| **Q5. GKE TPU Multi-Host Topology & Unknown-Shape Fallback** *(Intent Decision #6)* | Derive `ExpectedHosts = ceil(totalChips / chipsPerHost)` using observed node `status.capacity["google.com/tpu"]` first, then machine-type suffix (`-1t`/`-4t`/`-8t`), then a canonical generation table (`v4`, `v5e`/`v5lite`, `v5p`, `v6e`, `7x`). Unknown/unparseable shapes set `ExpectedHosts = 0` (`"unknown"`) and suppress false-positive `Incomplete TPU Slice` alerts. | Accurately disambiguates 4-chip (`ct5lp-hightpu-4t`/`ct6e-standard-4t`) vs 8-chip (`ct5lp-hightpu-8t`/`ct6e-standard-8t`) multi-host pools and remains forward-compatible with future TPU generations (`7x` and beyond). |
| **Q6. Namespace-Scoped Operators Without Cluster `nodes` List RBAC** | When `List(Nodes)` returns `ErrForbidden`, Tier-A inventory and analyzers degrade cleanly to namespace-scoped `List(Pods, ns)` + CRD inspection and append a scrubbed `DegradedSources` note rather than failing with `AnalyzerError`. | Enables ML engineers restricted to a single training/serving namespace to still get Pod-level GPU/TPU requests, gang-lock, AI log/event fault classification, DRA/Kueue/InferencePool checks, and `libtpu`/inference Tier-B scraping. |

### Alternatives Considered

| Alternative | Decision | Rationale |
| :--- | :--- | :--- |
| **Optional `AcceleratorTelemetryProvider` + Pure-Go streaming Prom parsers + Hardened `pods/proxy` + Tier-A control-plane engine** | **Chosen** | Zero new external Go dependencies (`< 200 KiB` binary delta, preserving `bin/kais-cli < 35 MiB` alongside S3's `~31.5–32.5 MiB` projection), full `depguard` Rules 1–5 compliance, zero `ClusterReader` churn, and 100% Tier-A coverage even on locked-down GKE Autopilot. |
| **Add `AcceleratorSignals` directly onto `engine.ClusterReader`** | **Rejected** | Breaks every mock/fake `ClusterReader` across the repository without architectural benefit; contradicts established `NodeStatsProvider` / `NetworkTelemetryProvider` optional-provider pattern. |
| **Import `github.com/prometheus/client_golang`, `github.com/NVIDIA/go-nvml`, or Cloud Monitoring SDK** | **Rejected** | `go-nvml` requires CGO (violating `CGO_ENABLED=0` static build mandate) and host device mounts; `prometheus/client_golang` and Cloud Monitoring SDKs jeopardize the hard `< 35 MiB` `bin/kais-cli` budget and bypass `--airgapped` / Kubernetes RBAC boundaries. |
| **Hardcode a static `topology -> hosts` lookup map without checking node `google.com/tpu` capacity** | **Rejected** | Fails on GKE `v5e`/`v6e` where identical `4x4` (16-chip) slices can run on either 4-chip hosts (`4` hosts) or 8-chip hosts (`2` hosts), and breaks on future TPU generations (`7x` / `8x`). |
| **Run `List(Nodes)` inside `DiscoveryRegistry.Capabilities(ctx)`** | **Rejected** | Adds an extra cluster-wide API round-trip to every cold-start CLI command (`kais-cli po`, `kais-cli ctx`) and triggers `403` warnings for namespace-scoped operators. |
| **Embed GPU/TPU fleet tables directly inside `:dash compute` without `:dash accel`** | **Rejected** | Overcrowds `:dash compute`'s `<= 4` KPI / `<= 4` chip contract (`ViewSpec.Validate()` at `contracts.go:658-680`) and mixes multi-host TPU slice topology with CPU CFS/HPA workload rows; Resolved Decision #4 mandates dedicated `:dash accel` with a compact summary link on `:dash compute`. |

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1 (P1.6a): Tier-A Multi-Vendor Inventory, GKE TPU Slice Completeness & Dynamic Slicing

**As an** AI infrastructure SRE operating GKE GPU/TPU, EKS, or bare-metal clusters  
**I want** zero-RBAC Tier-A visibility into NVIDIA GPU/MIG, AMD ROCm, and GKE TPU capacity, gang-lock waste, multi-host TPU slice completeness, Dynamic Slicing partitions, and Spot/DWS state  
**So that** I immediately see stranded accelerators, broken TPU slices, and hardware faults in `:accel`, `:gpu`, `:tpu`, and `:dash accel` without installing any cluster add-ons.

#### Scenario 1.1: Happy path — unified Tier-A fleet inventory across NVIDIA GPU/MIG, AMD ROCm, and GKE TPU slices
```gherkin
Given a cluster containing:
  - Node "gpu-h100-1" with capacity nvidia.com/gpu=8, allocatable=8, label nvidia.com/gpu.product="NVIDIA-H100-80GB-HBM3", hosting Running pods requesting 6 GPUs
  - Node "gpu-mig-1" with capacity nvidia.com/mig-3g.40gb=2, allocatable=2, hosting Running pods requesting 2 MIG instances
  - Node "amd-mi300-1" with capacity amd.com/gpu=8, allocatable=8, label amd.com/gpu.product-name="Instinct-MI300X"
  - Four GKE TPU nodes with cloud.google.com/gke-tpu-accelerator="tpu-v5p-slice", cloud.google.com/gke-tpu-topology="2x2x4", cloud.google.com/gke-tpu-slice="slice-alpha", capacity google.com/tpu=4, all Ready
  - One GKE TPU v6e node with topology="2x4", capacity google.com/tpu=8, Dynamic Slicing labels cloud.google.com/gke-tpu-partition-2x2-id="p0" and cloud.google.com/gke-tpu-partition-2x2-state="HEALTHY"
When the operator runs ":accel", ":gpu", ":tpu", or "kais-cli accel --format json"
Then AcceleratorSignals.Detected is true and Summary totals match 8 NVIDIA GPU, 2 MIG, 8 AMD GPU, and 24 TPU chips with accurate requested vs allocatable counts
And ":accel" renders fixed sortable columns "NODE, KIND, MODEL/TOPOLOGY, ALLOC/CAP, UTIL%, MEM%, HEALTH/SLICE, ZONE"
And ":gpu" filters strictly to nvidia-gpu, nvidia-mig, and amd-gpu nodes
And ":tpu" groups "slice-alpha" showing ExpectedHosts=4, ReadyHosts=4, Chips=16, Status="HEALTHY", and displays Dynamic Slicing partition "2x2:HEALTHY" on the v6e node
And when Tier-B scraping is unavailable, UTIL%, MEM%, and DUTY/HBM display "n/a" (never "0.0%")
```

#### Scenario 1.2: Multi-host GKE TPU incomplete slice, `DEGRADED` Dynamic Slicing partition & Spot preemption cascade
```gherkin
Given a GKE TPU slice "slice-train-01" with gke-tpu-accelerator="tpu-v6e-slice", gke-tpu-topology="4x4", capacity google.com/tpu=4 per node (ExpectedHosts=4), where:
  - Only 3 of 4 hosts are Ready and host-3 reports condition TPUUnhealthy=True and Spot TerminationNotice
  - A second v6e node reports cloud.google.com/gke-tpu-partition-2x2-state="DEGRADED"
When accel_hardware_health and ":tpu" execute
Then "slice-train-01" reports ReadyHosts=3, ExpectedHosts=4, Status="INCOMPLETE", and PreemptingHosts=1
And accel_hardware_health emits SeverityCritical findings with real Kubernetes ObservedAt timestamps for:
  - Incomplete / preempting multi-host TPU slice "slice-train-01" (3/4 hosts ready, slice-wide ICI restart impact)
  - Node TPUUnhealthy=True condition on host-3
  - Degraded Dynamic Slicing partition "2x2" on the affected node
And BlastRadiusGraph marks "Node -> TPUSlice" and "Node -> TPUPartition" edges Broken=true
```

#### Scenario 1.3: Boundary condition — unknown future TPU generation/topology & 8-chip vs 4-chip disambiguation
```gherkin
Given GKE TPU Pool A with gke-tpu-accelerator="tpu-v6e-slice", gke-tpu-topology="4x4", and observed node status.capacity["google.com/tpu"]="8" (2 hosts Ready)
And GKE TPU Pool B with future label gke-tpu-accelerator="tpu-9x-slice" and unparseable topology "custom-mesh" (or empty topology)
When Tier-A topology resolution runs
Then Pool A resolves ExpectedHosts=2 (16 chips / 8 chips-per-host from observed capacity) and reports Status="HEALTHY" with zero false Incomplete alerts
And Pool B sets ExpectedHosts=0 (rendered as "?/1" or "unknown") and emits zero false-positive "Incomplete TPU Slice" findings without panicking
```

#### Scenario 1.4: Namespace-scoped RBAC `403` on cluster-scoped `nodes` list
```gherkin
Given an ML engineer scoped to namespace "ml-train" whose RBAC returns 403 Forbidden on List(nodes) but allows List(pods, "ml-train")
And "ml-train" contains 4 Running pods requesting nvidia.com/gpu=1 and 2 Pending pods requesting nvidia.com/gpu=1
When ":accel -n ml-train", ":dash accel -n ml-train", or health.Runner.Run(ctx, "ml-train") executes
Then Tier-A falls back cleanly to Pod-level accelerator demand accounting in "ml-train" without crashing or emitting AnalyzerError
And DegradedSources records a scrubbed note explaining cluster-scoped nodes list RBAC is required for node-level inventory
```

---

### Story 2 (P1.6a): Multi-Version AI Ecosystem CRD Views (DRA, Kueue, DWS, JobSet, LWS, Inference Extension)

**As a** Kubernetes AI platform operator  
**I want** prebaked, version-agnostic, customizable table views (`:rclaim`, `:rslice`, `:dclass`, `:cq`, `:lq`, `:wl`, `:provreq`, `:jobset`, `:lws`, `:infpool`, `:infmodel`)  
**So that** I can inspect DRA allocations, Kueue queues, DWS reservations, gang training jobs, and LLM inference pools with semantic condition coloring and `--wide`/`--cols`/`--sort` support.

#### Scenario 2.1: Multi-version discovery & prebaked views across DRA, Kueue, DWS, JobSet, LWS & InferencePool
```gherkin
Given a cluster advertising resource.k8s.io/v1 (and v1beta1), kueue.x-k8s.io/v1beta1, jobset.x-k8s.io/v1alpha2, leaderworkerset.x-k8s.io/v1, autoscaling.x-k8s.io/v1beta1, and inference.networking.k8s.io/v1 (or fallback inference.networking.x-k8s.io/v1alpha2)
When DiscoveryRegistry loads and the operator invokes ":dclass", ":rslice", ":rclaim -n ml", ":cq", ":lq -n ml", ":wl -n ml", ":provreq -n ml", ":jobset -n ml", ":lws -n ml", ":infpool -n serve" (or equivalent kais-cli subcommands)
Then ServerCapabilities sets DRA=true, Kueue=true, JobSet=true, LeaderWorkerSet=true, ProvisioningRequest=true, and InferenceExtension=true
And DiscoveryRegistry prefers GA/higher-ranked versions (v1 > v1beta2 > v1beta1 > v1alpha2 > v1alpha1) via PreferredGVR
And across API groups, DiscoveryRegistry registers inference.networking.x-k8s.io before inference.networking.k8s.io so GA inference.networking.k8s.io/v1 unconditionally wins short aliases ("infpool", "inferencepool", "inferencepools") regardless of server discovery slice order (while "inferencepools.inference.networking.x-k8s.io" remains directly addressable)
And cluster-scoped views (":dclass", ":rslice", ":cq") clear "-n ml"/"-A" and omit the NAMESPACE column
And namespaced views render semantic columns, support "--wide", "--cols", "--sort", and ~/.config/kais/views.yaml overrides, and highlight unhealthy/unadmitted/failed rows via RowSeverity
```

#### Scenario 2.2: Missing CRDs (`404`), RBAC `403`, and nil/malformed `Raw` CRD payloads
```gherkin
Given a cluster where DRA/Kueue/DWS/JobSet/LWS/InferencePool CRDs are absent (404), forbidden (403), or return malformed/nil Raw status fields
When listing any of the 11 prebaked AI CRD views
Then 404 and 403 errors propagate cleanly without panicking or fabricating rows
And malformed or nil Raw entries render "-" safely with zero panics and empty RowSeverity
```

---

### Story 3 (P1.6a + P1.6b): Deterministic Zero-Token Analyzers (`17 -> 21`), AI Log Classifiers & CPU-Only Zero Regression

**As an** SRE running `:health`, `:dash sre`, or `kais-cli health`  
**I want** 4 deterministic AI-accelerator analyzers (`accel_hardware_health`, `accel_utilization_waste`, `accel_scheduling_queue`, `ai_workload_runtime`) that surface hardware faults, gang-lock waste, queue stalls, and CUDA/XLA/NCCL/libtpu/ICI/Orbax crashes while auto-skipping on CPU-only clusters  
**So that** AI clusters catch silent exit-1 GPU/TPU failures at Turn-0 (`0` LLM tokens) and CPU-only clusters experience zero latency or score regression.

#### Scenario 3.1: CPU-only cluster auto-skip invariant (`ErrAnalyzerSkippedAPI`)
```gherkin
Given a CPU-only cluster with 0 GPU/MIG/TPU/AMD/Gaudi nodes, 0 accelerator-requesting pods, and 0 DRA/Kueue/DWS/InferencePool CRDs
When health.Runner.Run(ctx, "prod") and health.Runner.RunRuntime(ctx, "prod") execute
Then all 4 new analyzers ("accel_hardware_health", "accel_utilization_waste", "accel_scheduling_queue", "ai_workload_runtime") report Status=AnalyzerSkippedAPI
And Runner.AnalyzerNames() returns all 21 canonical analyzer names
And HealthReport.Score, Findings, Incidents, and ":dash compute" remain 100% unchanged compared to S1 on CPU-only clusters
```

#### Scenario 3.2: Gang-lock waste, scheduling/queue stalls & AI log/event fault classification
```gherkin
Given a cluster in namespace "ml-train" where:
  - JobSet "llama-pretrain" has 2 Running pods holding 8 GPUs each (16 GPUs) while 2 sibling pods have been Pending > 10m with FailedScheduling ("Insufficient nvidia.com/gpu")
  - DRA ResourceClaim "claim-h100" has been Pending > 5m referencing missing DeviceClass "gpu-missing"
  - Kueue Workload "wl-tpu-1" has Admitted=False and linked DWS ProvisioningRequest "prov-tpu-1" has condition Failed=True
  - Running/restarting GPU pod "train-worker-0" exited with code 1 and scrubbed logs contain "torch.cuda.OutOfMemoryError: CUDA out of memory" and "NCCL WARN Watchdog caught collective operation timeout"
  - TPU pod "tpu-worker-0" exited with code 134 and scrubbed logs contain "XlaRuntimeError: RESOURCE_EXHAUSTED: Out of memory in HBM" and "/tmp/libtpu_lockfile"
  - InferencePool "vllm-pool" in "ml-train" has 0 ready matching model-server pods
When health.Runner.Run(ctx, "ml-train") executes
Then accel_utilization_waste emits a FindingCategoryRuntime warning for 16 gang-locked GPUs on JobSet "llama-pretrain" (and does NOT emit false stranded-utilization warnings when Tier-B metrics are unavailable)
And accel_scheduling_queue emits findings for Pending GPU pods, missing DeviceClass on "claim-h100", unadmitted Kueue Workload "wl-tpu-1", and Failed DWS ProvisioningRequest "prov-tpu-1"
And ai_workload_runtime classifies CUDA OOM (exit 1), NCCL timeout, XLA HBM OOM (exit 134), libtpu lockfile crash, and 0-ready InferencePool "vllm-pool" as SeverityCritical findings with real ObservedAt timestamps
And Correlate collapses sibling Pod findings under owning JobSet "llama-pretrain" via BlastRadiusGraph
```

#### Scenario 3.3: Bounded log inspection & secret redaction before AI log regex matching
```gherkin
Given 20 CrashLoopBackOff GPU pods in "ml-train" whose logs contain "CUDA out of memory token=sk-live-secret1234567890" and "https://user:pass@storage.example.com/ckpt"
When ai_workload_runtime and signals.Collector.AnalyzeWorkload inspect failing accelerator pods
Then ai_workload_runtime bounds log reads to at most 4 failing accelerator pods (<= 100 lines each)
And every log line passes redact.Scrubber (ScrubInlineKV + ScrubText + SanitizeURLsInText) BEFORE regex classification, evidence storage, or ViewSpec emission
And zero raw tokens, credentials, or URL passwords appear in Findings, AppPerformanceReport.LogSamples, or audit logs
```

---

### Story 4 (P1.6b): Hardened Tier-B `pods/proxy` Scrapers (DCGM, ROCm, `libtpu`, LLM Serving) & Tier-C Autopilot Fallback

**As an** ML SRE diagnosing low GPU/TPU utilization, XID/ECC faults, or LLM tail-latency spikes  
**I want** bounded, `CanI`-gated, SSRF-hardened `pods/proxy` scraping of NVIDIA DCGM (`9400`), AMD ROCm (`5000`), GKE TPU `libtpu` (`8431`/annotated port), and vLLM/SGLang/JetStream/Triton/NIM `/metrics` with honest Tier-C GMP fallback on Autopilot  
**So that** I see live hardware health and KV-cache saturation safely without overloading the API server or seeing fake `0.0%` metrics.

#### Scenario 4.1: Happy path — DCGM, ROCm, `libtpu`, and vLLM/SGLang/JetStream streaming Prometheus scrape
```gherkin
Given CanI(ns, pods, list)=true and CanI(ns, pods/proxy, get)=true
And DCGM exporter (:9400/metrics) reports GPU_UTIL=92, PIPE_TENSOR_ACTIVE=0.78, FB_USED=70000, FB_FREE=10000, XID_ERRORS=79, ECC_DBE_VOL_TOTAL=2, CLOCK_THROTTLE_REASONS=0x40 (HW_THERMAL_SLOWDOWN)
And AMD ROCm exporter (:5000/metrics) reports gpu_gfx_activity=84, gpu_used_vram=120000000000, gpu_total_vram=192000000000, gpu_ecc_uncorrect_total=1
And GKE TPU pod (:8431/metrics) reports tpu_duty_cycle=88, tpu_tensorcore_utilization=74, tpu_hbm_memory_used_bytes=28000000000, tpu_hbm_memory_total_bytes=34359738368
And vLLM serving pod (:8000/metrics) reports vllm:gpu_cache_usage_perc=0.94, vllm:num_requests_waiting=35, vllm:num_preemptions_total=12, and vllm:time_to_first_token_seconds_bucket histogram buckets
When DirectReader.AcceleratorSignals(ctx, q) runs with IncludeTierB=true (<=4 concurrent, <=8 targets, 2s/pod timeout, 5s total budget, 2 MiB streaming cap)
Then DirectReader checks CanI(candidateNS, pods, list) per candidate exporter namespace and CanI(pod.Ref.Namespace, pods/proxy, get) per target pod's actual namespace (never passing cluster-wide ns="" SSAR on all-namespace scans or reusing q.Namespace for cross-namespace exporters)
And named container ports ("metrics", "tpu-metrics") resolve to their numeric spec.containers[*].ports[*].containerPort validated in 1024..65535 before calling ProxyGetStream
And AcceleratorSignals sets Summary.UtilizationAvailable=true with exact parsed GPU/MIG/ROCm/TPU compute & HBM utilization, XID=79, ECC DBE=2, decoded ThrottleReasons=["HW_THERMAL_SLOWDOWN"] (excluding benign idle bits), and vLLM KV-cache=94.0%, waiting=35, TTFT p95 ms
And when accel_hardware_health, accel_utilization_waste, and ai_workload_runtime execute concurrently inside a single health.Runner.Run or RunRuntime call, single-flight/per-run memoization coalesces Tier-B scraping to at most 1 scrape (<=4 goroutines, <=8 targets, <=5s total)
And accel_hardware_health flags XID=79, ECC DBE, and HW thermal throttling, while ai_workload_runtime flags vLLM KV-cache >= 90% Critical and queue/preemption pressure
```

#### Scenario 4.2: Tier-C GKE Autopilot `403` RBAC denial (zero proxy storms, zero fabricated `0.0%`)
```gherkin
Given a GKE Autopilot cluster where CanI(ns, pods/proxy, get) returns allowed=false (or ProxyGet returns 403 Forbidden)
When ":dash accel", ":perf vllm-server -n serve", or get_accelerator_signals executes
Then DirectReader issues ZERO pod proxy HTTP requests for denied namespaces
And Tier-A inventory, TPU slice status, Dynamic Slicing health, and DRA/Kueue/InferencePool checks succeed cleanly
And Summary.UtilizationAvailable is false (rendering "n/a" in TUI/CLI/cockpit KPIs with HasBar=false, never "0.0%")
And DegradedSources records a scrubbed GMP fallback hint naming MCPPresetPrometheus and kubernetes.io/container/accelerator/* / kubernetes.io/node/accelerator/duty_cycle / DCGM_FI_DEV_*
```

#### Scenario 4.3: Security hardening — SSRF/traversal via malicious Pod annotations, 3xx redirect, timeout & `> 2 MiB` cap
```gherkin
Given accelerator pods carrying malicious annotations:
  - Pod A: prometheus.io/port="9400/../../secrets", prometheus.io/path="metrics"
  - Pod B: prometheus.io/port="22" (privileged port < 1024)
  - Pod C: prometheus.io/port="8431", prometheus.io/path="../../admin/shutdown" or "/metrics?token=abc"
  - Pod D: returns HTTP 302 redirect to http://169.254.169.254/computeMetadata/v1/
  - Pod E: streams 3 MiB (> 2 MiB cap) or times out (> 2s)
  - Pod F: healthy pod returning valid Prometheus metrics
When DirectReader.AcceleratorSignals executes Tier-B scraping
Then Pods A, B, and C are rejected BEFORE URL construction with zero HTTP requests and scrubbed diagnostics in DegradedSources
And Pod D's 302 redirect is refused immediately (http.ErrUseLastResponse) with zero outbound follow
And Pod E fails closed at 2 MiB / 2s without canceling healthy Pod F's metrics
And ZERO direct out-of-band pod-IP HTTP dials occur (100% --airgapped compliant)
```

---

### Story 5 (P1.6b): `:dash accel`, `:dash compute` Summary Link, `PerformanceCanvasView`, CLI & `kais doctor`

**As an** SRE triaging cluster saturation in `kais` TUI or `kais-cli`  
**I want** a dedicated `:dash accel` cockpit, a compact accelerator link inside `:dash compute`, an `AI ACCELERATOR SIGNALS` card inside `:perf` / `kais-cli perf`, and an `accelerators` check in `kais doctor`  
**So that** AI fleet health is integrated seamlessly across all daily surfaces.

#### Scenario 5.1: `:dash accel` cockpit, `:dash compute` summary link & `PerformanceCanvasView` card
```gherkin
Given a cluster with detected GPU/TPU accelerators and a workload "vllm-llama" requesting 4 GPUs
When the operator runs ":dash accel", ":dash compute", ":perf vllm-llama -n serve", or "kais-cli dash accel --format table|json|md"
Then ":dash accel" renders <= 4 CockpitKPI cards ("ACCEL FLEET", "UTILIZATION", "HARDWARE / SLICES", "QUEUE / WASTE") and <= 4 ActionChips passing ViewSpec.Validate()
And ":dash compute" queries AcceleratorSignals with IncludeTierB=false (Tier-A only, zero pods/proxy calls on 5s live ticks), appends a compact accelerator summary to Subtitle, and exposes ActionChip #4 ("Accel" -> ":dash accel") when Detected=true (remaining unchanged on CPU-only clusters)
And PerformanceCanvasView and "kais-cli perf" render the "AI ACCELERATOR SIGNALS" card/rows displaying device allocation, compute/HBM util ("n/a" on Tier C), hardware faults, AI log tags, and LLM serving KV-cache/TTFT/TPOT when present
```

#### Scenario 5.2: `kais doctor` `accelerators` pre-flight check
```gherkin
Given the operator runs "kais doctor" or "kais-cli doctor --format json"
When running against a CPU-only cluster
Then the 9th check "accelerators" reports Status="skip" ("no GPU/TPU accelerators detected") and does not affect exit code 0
When running against a GKE TPU/GPU Autopilot cluster where pods/proxy is denied
Then "accelerators" reports Status="warn" summarizing detected hardware/CRDs and hinting at MCPPresetPrometheus (GMP), with zero credential or URL leakage
```

---

### Story 6 (P1.6b): Kopilot `get_accelerator_signals` Tool, 3 Embedded SRE Runbooks & `SafeProjection` Privacy

**As an** SRE asking Kopilot why a GPU/TPU training job or vLLM pool is failing  
**I want** a read-only `get_accelerator_signals` System 2 tool and 3 embedded SRE runbooks (`gpu-xid-nccl-triage`, `gke-tpu-slice-triage`, `llm-inference-latency-triage`) enforced by `SafeProjection` and `observe` / HITL policy gates  
**So that** Kopilot follows deterministic GPU/TPU/LLM triage workflows safely with zero secret leakage or unauthorized mutations.

#### Scenario 6.1: `get_accelerator_signals` tool & 3 embedded runbooks (`5 -> 8`)
```gherkin
Given Kopilot initializes its ADK-Go v2 SkillToolset and function tools
When inspecting embedded skills and invoking get_accelerator_signals(namespace="ml-train", kind="google-tpu")
Then BuiltinFS loads 8 validated SRE runbooks including "gpu-xid-nccl-triage", "gke-tpu-slice-triage", and "llm-inference-latency-triage" (with valid name/description frontmatter passing evals/eval-config.json)
And get_accelerator_signals returns bounded, fully scrubbed JSON (<=20 slices, <=25 nodes, <=32 devices, <=20 inference rows), captures a scrubbed ViewSpec + ":dash accel" ActionChip, and executes strictly read-only in observe mode
And any remediation proposed by the runbook flows strictly through propose_resource_patch (DryRunAll) and HITL apply_resource_patch
```

#### Scenario 6.2: Strict `SafeProjection` scrubbing across `scrubViewSpec`, `cloneScrubbedPerf` & zero prompt collection
```gherkin
Given AcceleratorSignals containing an error/degraded string or metric label with an inline token ("token=secret_xyz") or URL credential ("https://admin:pw@prom.internal/metrics")
When projected via signals.Collector, orchestrator, agent/tools.go, scrubViewSpec (callbacks.go), or buildUserMessage/cloneScrubbedPerf (runtime.go)
Then all free-text fields across AcceleratorSignals, TPUSlices, Nodes, Devices, Inference, AILogSignals, and DegradedSources pass ScrubInlineKV + ScrubText + SanitizeURLsInText
And zero inference prompts, completions, HTTP headers, or unredacted tokens ever leave kaiscore or enter audit.jsonl
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram (Mermaid)

```mermaid
flowchart LR
  TUI["cmd/kais-tui & internal/tui\n(:accel/:gpu/:tpu, 11 AI CRD views,\n:dash accel, :dash compute link,\nPerf AI Accel Card)"] --> Orch["kaiscore/pkg/orchestrator\n(:accel/:gpu/:tpu, :dash accel,\n:dash compute accel summary)"]
  CLI["kaiscore/cmd/kais-cli\n(accel, gpu, tpu, dash accel,\n11 CRD cmds, perf, doctor)"] --> Orch
  CLI --> Doc["kaiscore/pkg/doctor\n(#9 accelerators check)"]
  Agent["kaiscore/pkg/agent\n(get_accelerator_signals,\nscrubViewSpec + cloneScrubbedPerf,\n8 embedded SKILL.md runbooks)"] --> Engine["kaiscore/pkg/engine\n(AcceleratorSignals, AcceleratorTelemetryProvider,\nServerCapabilities +10, 40-view registry,\nFormatAccel/GPU/TPU/DashAccelView)"]
  Orch --> Health["kaiscore/pkg/health\n(21 Analyzers incl. 4 AI Accel,\nJobSet/LWS Correlate)"]
  Orch --> Signals["kaiscore/pkg/signals\n(Tier-A Inventory, TPU Topology,\nAI Log Classifiers, Perf Enrichment)"]
  Orch --> Graph["kaiscore/pkg/graph\n(JobSet/LWS/Slice/DRA/Kueue/\nDWS/InferencePool Edges)"]
  Orch --> Engine
  Health --> Engine
  Health --> Signals
  Signals --> Engine
  Graph --> Engine
  Agent --> Signals
  Agent --> Health
  Agent --> Graph
  Agent --> Redact["kaiscore/pkg/redact\n(SafeProjection + ScrubInlineKV +\nSanitizeURLsInText)"]
  Orch --> K8s["kaiscore/pkg/k8s\n(Multi-Ver Discovery +10 Caps,\nHardened ProxyGet/ProxyGetStream,\nTier-B DCGM/ROCm/libtpu/LLM Parsers)"]
  Doc --> K8s
  Agent --> K8s
  K8s --> Cluster["K8s / GKE / EKS / AKS Cluster\n(Nodes/Pods/DRA/Kueue/DWS/InfPool,\nDCGM:9400, ROCm:5000, libtpu:8431, LLM /metrics)"]
  Agent --> ExtMCP["Tier-C Fallback MCP\n(MCPPresetPrometheus / GMP PromQL)"]
```

Architectural firewall invariants preserved (`.golangci.yml`, `kaiscore/pkg/engine/firewall_test.go:26-99`, `internal/tui/firewall_test.go`):
- **Rule 1 (`kaiscore_isolation`)**: Zero `derailed/k9s`, `tview`, `tcell`, `charmbracelet`, or `charm.land` imports inside `kaiscore/**`.
- **Rule 2 (`k8s_boundary`)**: Zero `k8s.io/*` imports outside `kaiscore/pkg/{k8s,remote}`. All `pods/proxy` HTTP execution and Tier-B streaming Prom scrapers stay inside `kaiscore/pkg/k8s/accel_metrics.go`; all Tier-A quantity accounting, TPU topology math, and AI log classifiers live in pure-Go `kaiscore/pkg/{engine,signals,health}`.
- **Rule 3 (`adk_genai_encapsulation`)**: Zero `google.golang.org/{adk,genai}` imports outside `kaiscore/pkg/agent/**`.
- **Layering (`tui_boundary`, `cmd_boundary`, `firewall_test.go:59-74`)**: Zero `pkg/agent <-> pkg/orchestrator` or `pkg/orchestrator -> pkg/doctor` imports; zero `pkg/k8s`, `pkg/remote`, or `pkg/agent` imports in `internal/tui`; zero `k8s.io/client-go/{kubernetes,discovery,dynamic/dynamicinformer}`, `prometheus/client_golang`, `go-nvml`, or CGO imports.
- **Binary Size Budget (`Makefile`)**: `0` new external Go modules in `go.mod` / `kaiscore/go.mod`; pure-Go additions total `< 200 KiB`, keeping `CGO_ENABLED=0` static `bin/kais-cli` strictly `< 35 MiB` (on top of S1's measured `28.70 MiB` baseline and S3's `~31.5–32.5 MiB` projection).
- **Cross-Spec Interop (S1, S2, S3)**:
  - Uses S1's `FindingCategory`, `Finding.ObservedAt`, `newFindingWithMeta`, `ParseQuantityBytes`, `isValidNodeName`, `scrubK8sErrorText`, and `"n/a"` unavailability contract.
  - Uses S2's typed `ViewSpec.SubMode` / `TableMeta.ViewKey` (never adding column-header string sniffing in `ClassifyDynamicTable`), scrollable `?` Help (zero `40/40` ceiling conflict for new `commandSpecs`), and dynamic graph unfolding.
  - Inherits S3's production `InformerReader` transparently via `*DirectReader` embedding (`informer.go:45-46`) and shares S3's per-run `SnapshotCache` across `health.Runner` + `graph.Builder` (while remaining 100% functional if S4 runs standalone).

### 3.2 Sequence Diagrams (Complex Flows)

#### Flow A: Tier-A Zero-RBAC Inventory + Hardened Tier-B `pods/proxy` Scrape vs Tier-C Autopilot Fallback
```mermaid
sequenceDiagram
  autonumber
  actor Operator
  participant Surface as TUI / kais-cli
  participant Orch as pkg/orchestrator
  participant K8s as pkg/k8s (DirectReader / InformerReader)
  participant API as K8s API Server (Nodes/Pods/CRDs & pods/proxy)
  participant MCP as MCPPresetPrometheus (GMP)

  Operator->>Surface: :dash accel -n ml OR :perf vllm -n serve
  Surface->>Orch: Dispatch(Action)
  Orch->>K8s: AcceleratorSignals(ctx, Query{Namespace, IncludeTierB: true})
  K8s->>API: Tier A: List Nodes (graceful 403 degrade) + List Pods(ns) + PreferredGVR CRDs
  API-->>K8s: Nodes, Pods, DRA/Kueue/DWS/JobSet/LWS/InferencePool
  K8s->>K8s: Pure-Go capacity/allocatable, gang-lock, TPU topology & Dynamic Slicing
  alt !Detected
    K8s-->>Orch: AcceleratorSignals{Detected: false}
    Orch-->>Surface: Empty-state banner (0 Tier-B calls)
  else Detected && IncludeTierB
    K8s->>API: CanI(candidateNS, pods, list) per exporter NS & CanI(pod.Ref.Namespace, pods/proxy, get) per target pod NS
    alt CanI allowed == true
      K8s->>K8s: Validate RFC1123 ns/pod, numeric port 1024..65535 (resolving named ports), metrics-only subPath (<=8 pods)
      K8s->>API: Single-flight bounded ProxyGetStream (<=4 conc, 2s/pod, 5s total, no 3xx, 2 MiB cap)
      alt 200 OK valid Prom text
        API-->>K8s: DCGM(:9400) / ROCm(:5000) / libtpu(:8431) / LLM /metrics
        K8s-->>Orch: AcceleratorSignals{UtilizationAvailable: true, Devices, Inference}
      else 3xx / 404 / Timeout / >2 MiB / Malformed
        API-->>K8s: Partial or error
        K8s-->>Orch: Tier-A preserved + scrubbed DegradedSources (healthy targets intact)
      end
    else CanI denied (GKE Autopilot / 403)
      K8s-->>Orch: Tier-A preserved, UtilizationAvailable=false ("n/a"), GMP MCP hint
    end
  end
  Orch-->>Surface: ViewSpec (<=4 KPIs, <=4 Chips, scrubbed)
  opt Kopilot follow-up when Tier-B degraded on Autopilot
    Operator->>Surface: Ask Kopilot for HBM / duty cycle trend
    Surface->>MCP: PromQL via MCPPresetPrometheus (GMP)
  end
```

#### Flow B: GKE TPU Multi-Host Slice Completeness, Dynamic Slicing & Preemption Cascade Correlation
```mermaid
sequenceDiagram
  autonumber
  participant Runner as health.Runner (21 Analyzers)
  participant AccelH as accel_hardware_health
  participant Graph as graph.Builder
  participant Corr as health.Correlate
  participant API as K8s API (Nodes, Pods, Events, JobSets, ProvReqs)

  Runner->>AccelH: Analyze(ctx, reader, ns)
  AccelH->>API: List Nodes + List Pods(ns) + List Events(ns)
  API-->>AccelH: TPU Nodes (gke-tpu-slice, topology, partition-*-state, TPUUnhealthy, Spot)
  AccelH->>AccelH: Group nodes by slice; compute ExpectedHosts (obs capacity -> SKU -> table)
  alt Unknown/unparseable topology
    AccelH->>AccelH: ExpectedHosts=0 ("unknown"), skip incomplete-slice alert
  else ReadyHosts < ExpectedHosts OR any host TPUUnhealthy/Preempting
    AccelH->>AccelH: Emit slice-level SeverityCritical (real ObservedAt from condition/event)
  end
  alt Any gke-tpu-partition-<shape>-state != HEALTHY
    AccelH->>AccelH: Emit partition SeverityCritical per degraded partition
  end
  Runner->>Graph: Build(ctx, ns) [capability-gated JobSet/LWS/DRA/Kueue/TPU Slices]
  Graph-->>Runner: BlastRadiusGraph (JobSet -> Pod -> Node -> TPUSlice/TPUPartition Broken=true)
  Runner->>Corr: Correlate(findings, graph)
  Corr-->>Runner: Unified Incident collapsing worker Pod faults under owning JobSet/TPUSlice
```

#### Flow C: Kopilot `get_accelerator_signals`, Embedded AI Runbooks & `SafeProjection` HITL Gate
```mermaid
sequenceDiagram
  autonumber
  actor Operator
  participant Agent as pkg/agent (Kopilot + SkillToolset)
  participant Tool as get_accelerator_signals
  participant Guard as CallbackGuard (SafeProjection)
  participant K8s as pkg/k8s AcceleratorTelemetryProvider
  participant Policy as pkg/policy (DryRunAll + HITL)

  Operator->>Agent: "Why is my GKE TPU v6e training job hanging?"
  Agent->>Agent: load_skill("gke-tpu-slice-triage") [8 embedded runbooks]
  Agent->>Guard: BeforeToolCallback(get_accelerator_signals) [read-only allowed in observe]
  Agent->>Tool: get_accelerator_signals(namespace="ml", kind="google-tpu")
  Tool->>K8s: AcceleratorSignals(ctx, Query{Namespace:"ml", Kind:"google-tpu", IncludeTierB:true})
  K8s-->>Tool: Tier-A slice/Dynamic Slicing + Tier-B libtpu (or Tier-C GMP hint)
  Tool->>Guard: scrubViewSpec + cloneScrubbedAcceleratorSignals + AfterToolCallback
  Guard-->>Agent: Bounded scrubbed JSON (<=20 slices, <=25 nodes, <=32 devices, <=20 inference)
  opt Operator approves remediation in propose mode
    Agent->>Policy: propose_resource_patch (Server-Side DryRunAll)
    Policy-->>Operator: DiffConfirmationView (explicit keyboard/flag HITL approval)
  end
```

### 3.3 Data Models & Public Contracts

#### A. Pure-Go Engine Contracts (`kaiscore/pkg/engine/contracts.go`)
1. **New GVR Constants** (alongside `contracts.go:34-76`):
   ```go
   // DRA (Dynamic Resource Allocation — K8s 1.32–1.35+)
   GVRDeviceClasses               = GVR{Group: "resource.k8s.io", Version: "v1", Resource: "deviceclasses"}
   GVRDeviceClassesV1Beta2        = GVR{Group: "resource.k8s.io", Version: "v1beta2", Resource: "deviceclasses"}
   GVRDeviceClassesV1Beta1        = GVR{Group: "resource.k8s.io", Version: "v1beta1", Resource: "deviceclasses"}
   GVRResourceSlices              = GVR{Group: "resource.k8s.io", Version: "v1", Resource: "resourceslices"}
   GVRResourceSlicesV1Beta2       = GVR{Group: "resource.k8s.io", Version: "v1beta2", Resource: "resourceslices"}
   GVRResourceSlicesV1Beta1       = GVR{Group: "resource.k8s.io", Version: "v1beta1", Resource: "resourceslices"}
   GVRResourceClaims              = GVR{Group: "resource.k8s.io", Version: "v1", Resource: "resourceclaims"}
   GVRResourceClaimsV1Beta2       = GVR{Group: "resource.k8s.io", Version: "v1beta2", Resource: "resourceclaims"}
   GVRResourceClaimsV1Beta1       = GVR{Group: "resource.k8s.io", Version: "v1beta1", Resource: "resourceclaims"}
   // Kueue
   GVRClusterQueues               = GVR{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "clusterqueues"}
   GVRClusterQueuesV1Beta2        = GVR{Group: "kueue.x-k8s.io", Version: "v1beta2", Resource: "clusterqueues"}
   GVRLocalQueues                 = GVR{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "localqueues"}
   GVRLocalQueuesV1Beta2          = GVR{Group: "kueue.x-k8s.io", Version: "v1beta2", Resource: "localqueues"}
   GVRKueueWorkloads              = GVR{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "workloads"}
   GVRKueueWorkloadsV1Beta2       = GVR{Group: "kueue.x-k8s.io", Version: "v1beta2", Resource: "workloads"}
   // AI Gang & Multi-Node Serving Controllers
   GVRJobSets                     = GVR{Group: "jobset.x-k8s.io", Version: "v1alpha2", Resource: "jobsets"}
   GVRLeaderWorkerSets            = GVR{Group: "leaderworkerset.x-k8s.io", Version: "v1", Resource: "leaderworkersets"}
   GVRLeaderWorkerSetsV1Alpha1    = GVR{Group: "leaderworkerset.x-k8s.io", Version: "v1alpha1", Resource: "leaderworkersets"}
   // GKE Dynamic Workload Scheduler (DWS)
   GVRProvisioningRequests        = GVR{Group: "autoscaling.x-k8s.io", Version: "v1beta1", Resource: "provisioningrequests"}
   GVRProvisioningRequestsV1Alpha1 = GVR{Group: "autoscaling.x-k8s.io", Version: "v1alpha1", Resource: "provisioningrequests"}
   // Gateway API Inference Extension
   GVRInferencePools              = GVR{Group: "inference.networking.k8s.io", Version: "v1", Resource: "inferencepools"}
   GVRInferencePoolsV1Alpha2      = GVR{Group: "inference.networking.x-k8s.io", Version: "v1alpha2", Resource: "inferencepools"}
   GVRInferenceModelsV1Alpha2     = GVR{Group: "inference.networking.x-k8s.io", Version: "v1alpha2", Resource: "inferencemodels"}
   ```
2. **Extended `ServerCapabilities`** (`contracts.go:143-160`, preserving all 16 existing fields):
   ```go
   NVIDIAGPU           bool `json:"nvidiaGPU"`
   GoogleTPU           bool `json:"googleTPU"`
   AMDGPU              bool `json:"amdGPU"`
   DCGMExporter        bool `json:"dcgmExporter"`
   DRA                 bool `json:"dra"`
   Kueue               bool `json:"kueue"`
   JobSet              bool `json:"jobSet"`
   LeaderWorkerSet     bool `json:"leaderWorkerSet"`
   ProvisioningRequest bool `json:"provisioningRequest"`
   InferenceExtension  bool `json:"inferenceExtension"`
   ```
3. **Pure-Go Accelerator Telemetry Contracts & Optional Provider** (`contracts.go`, preserving `ClusterReader` unchanged):
   ```go
   type AcceleratorKind string

   const (
       AccelNVIDIAGPU AcceleratorKind = "nvidia-gpu"
       AccelNVIDIAMIG AcceleratorKind = "nvidia-mig"
       AccelGoogleTPU AcceleratorKind = "google-tpu"
       AccelAMDGPU    AcceleratorKind = "amd-gpu"
       AccelGaudi     AcceleratorKind = "habana-gaudi"
   )

   func (k AcceleratorKind) Valid() bool // returns true for the 5 constants above

   type AcceleratorSignalsQuery struct {
       Namespace    string          `json:"namespace,omitempty"`
       Kind         AcceleratorKind `json:"kind,omitempty"`
       Workload     string          `json:"workload,omitempty"`
       NodeNames    []string        `json:"nodeNames,omitempty"`
       PodNames     []string        `json:"podNames,omitempty"`
       IncludeTierB bool            `json:"includeTierB,omitempty"`
   }

   type AcceleratorKindTotals struct {
       Capacity    int64    `json:"capacity"`
       Allocatable int64    `json:"allocatable"`
       Requested   int64    `json:"requested"`
       Pending     int64    `json:"pending"`
       Unhealthy   int64    `json:"unhealthy,omitempty"`
       Models      []string `json:"models,omitempty"`
   }

   type AcceleratorFleetSummary struct {
       TotalCapacity         int64                                     `json:"totalCapacity"`
       TotalAllocatable      int64                                     `json:"totalAllocatable"`
       TotalRequested        int64                                     `json:"totalRequested"`
       PendingRequested      int64                                     `json:"pendingRequested"`
       IdleAllocatable       int64                                     `json:"idleAllocatable"`
       UnhealthyCapacity     int64                                     `json:"unhealthyCapacity,omitempty"`
       ByKind                map[AcceleratorKind]AcceleratorKindTotals `json:"byKind,omitempty"`
       HealthySlices         int                                       `json:"healthySlices,omitempty"`
       DegradedSlices        int                                       `json:"degradedSlices,omitempty"`
       IncompleteSlices      int                                       `json:"incompleteSlices,omitempty"`
       ActiveXIDErrors       int                                       `json:"activeXidErrors,omitempty"`
       ECCDoubleBitErrors    uint64                                    `json:"eccDoubleBitErrors,omitempty"`
       ThermalThrottleCount  int                                       `json:"thermalThrottleCount,omitempty"`
       UtilizationAvailable  bool                                      `json:"utilizationAvailable"`
       AvgComputeUtilPct     float64                                   `json:"avgComputeUtilPct,omitempty"`
       AvgMemoryUtilPct      float64                                   `json:"avgMemoryUtilPct,omitempty"`
       StrandedDeviceCount   int                                       `json:"strandedDeviceCount,omitempty"`
       GangLockWastedDevices int64                                     `json:"gangLockWastedDevices,omitempty"`
   }

   type TPUDynamicPartition struct {
       Shape       string   `json:"shape"`
       PartitionID string   `json:"partitionId,omitempty"`
       State       string   `json:"state"` // HEALTHY | DEGRADED | UNKNOWN
       Nodes       []string `json:"nodes,omitempty"`
   }

   type TPUSliceSummary struct {
       Slice               string                `json:"slice"`
       Accelerator         string                `json:"accelerator"`
       Topology            string                `json:"topology,omitempty"`
       ExpectedHosts       int                   `json:"expectedHosts"` // 0 = unknown future/unparseable shape
       ReadyHosts          int                   `json:"readyHosts"`
       UnhealthyHosts      int                   `json:"unhealthyHosts,omitempty"`
       PreemptingHosts     int                   `json:"preemptingHosts,omitempty"`
       TotalChips          int64                 `json:"totalChips"`
       DynamicPartitions   []TPUDynamicPartition `json:"dynamicPartitions,omitempty"`
       ProvisioningRequest string                `json:"provisioningRequest,omitempty"`
       DutyCycleAvailable  bool                  `json:"dutyCycleAvailable"`
       AvgDutyCyclePct     float64               `json:"avgDutyCyclePct,omitempty"`
       AvgHBMUtilPct       float64               `json:"avgHbmUtilPct,omitempty"`
       Status              string                `json:"status"` // HEALTHY | DEGRADED | INCOMPLETE | TPU_UNHEALTHY | PREEMPTING
   }

   type AcceleratorNodeSummary struct {
       Name                 string                `json:"name"`
       Zone                 string                `json:"zone,omitempty"`
       Kind                 AcceleratorKind       `json:"kind"`
       Model                string                `json:"model,omitempty"`
       MIGProfiles          map[string]int64      `json:"migProfiles,omitempty"`
       TPUSlice             string                `json:"tpuSlice,omitempty"`
       TPUTopology          string                `json:"tpuTopology,omitempty"`
       TPUWorkerID          string                `json:"tpuWorkerId,omitempty"`
       DynamicPartitions    []TPUDynamicPartition `json:"dynamicPartitions,omitempty"`
       Capacity             int64                 `json:"capacity"`
       Allocatable          int64                 `json:"allocatable"`
       Requested            int64                 `json:"requested"`
       TPUUnhealthy         bool                  `json:"tpuUnhealthy,omitempty"`
       SpotPreempting       bool                  `json:"spotPreempting,omitempty"`
       Ready                bool                  `json:"ready"`
       UtilizationAvailable bool                  `json:"utilizationAvailable"`
       ComputeUtilPct       float64               `json:"computeUtilPct,omitempty"`
       MemoryUtilPct        float64               `json:"memoryUtilPct,omitempty"`
       TempC                float64               `json:"tempC,omitempty"`
       PowerWatts           float64               `json:"powerWatts,omitempty"`
       HealthSummary        string                `json:"healthSummary,omitempty"`
   }

   type AcceleratorDeviceTelemetry struct {
       Node                string          `json:"node,omitempty"`
       Namespace           string          `json:"namespace,omitempty"`
       Pod                 string          `json:"pod,omitempty"`
       Container           string          `json:"container,omitempty"`
       Kind                AcceleratorKind `json:"kind"`
       DeviceID            string          `json:"deviceId,omitempty"`
       MIGProfile          string          `json:"migProfile,omitempty"`
       ComputeUtilPct      float64         `json:"computeUtilPct,omitempty"`
       TensorActivePct     float64         `json:"tensorActivePct,omitempty"`
       SMOccupancyPct      float64         `json:"smOccupancyPct,omitempty"`
       DutyCyclePct        float64         `json:"dutyCyclePct,omitempty"`
       MemUsedBytes        int64           `json:"memUsedBytes,omitempty"`
       MemTotalBytes       int64           `json:"memTotalBytes,omitempty"`
       MemBandwidthUtilPct float64         `json:"memBandwidthUtilPct,omitempty"`
       TempC               float64         `json:"tempC,omitempty"`
       PowerWatts          float64         `json:"powerWatts,omitempty"`
       ThrottleReasons     []string        `json:"throttleReasons,omitempty"`
       XIDError            int             `json:"xidError,omitempty"`
       ECCDBECount         uint64          `json:"eccDbeCount,omitempty"`
       RowRemapFailure     bool            `json:"rowRemapFailure,omitempty"`
       NVLinkCRCErrors     uint64          `json:"nvlinkCrcErrors,omitempty"`
       Source              string          `json:"source"` // dcgm-proxy | rocm-proxy | libtpu-proxy
   }

   type InferenceServingMetrics struct {
       Namespace        string  `json:"namespace"`
       Pod              string  `json:"pod"`
       Runtime          string  `json:"runtime"` // vllm | vllm-tpu | sglang | jetstream | triton | nim
       Available        bool    `json:"available"`
       KVCacheUsagePct  float64 `json:"kvCacheUsagePct,omitempty"`
       RequestsRunning  int     `json:"requestsRunning,omitempty"`
       RequestsWaiting  int     `json:"requestsWaiting,omitempty"`
       PreemptionsTotal uint64  `json:"preemptionsTotal,omitempty"`
       TTFTP95Ms        float64 `json:"ttftP95Ms,omitempty"`
       TPOTP95Ms        float64 `json:"tpotP95Ms,omitempty"`
       ITLP95Ms         float64 `json:"itlP95Ms,omitempty"`
   }

   type AILogSignal struct {
       Category string   `json:"category"` // cuda_oom | nccl_timeout | xla_hbm_oom | libtpu_init_crash | ici_megascale_timeout | orbax_checkpoint_stall
       Severity Severity `json:"severity"`
       Count    int      `json:"count"`
       ExitCode int32    `json:"exitCode,omitempty"`
       Sample   string   `json:"sample,omitempty"`
   }

   type AcceleratorSignals struct {
       Detected        bool                         `json:"detected"`
       Timestamp       time.Time                    `json:"timestamp"`
       Namespace       string                       `json:"namespace,omitempty"`
       Source          string                       `json:"source,omitempty"` // control-plane-only | dcgm-proxy | rocm-proxy | libtpu-proxy | mixed-proxy | gmp-mcp-recommended
       Summary         AcceleratorFleetSummary      `json:"summary"`
       Nodes           []AcceleratorNodeSummary     `json:"nodes,omitempty"`
       TPUSlices       []TPUSliceSummary            `json:"tpuSlices,omitempty"`
       Devices         []AcceleratorDeviceTelemetry `json:"devices,omitempty"`
       Inference       []InferenceServingMetrics    `json:"inference,omitempty"`
       AILogSignals    []AILogSignal                `json:"aiLogSignals,omitempty"`
       DegradedSources []string                     `json:"degradedSources,omitempty"`
   }

   type AcceleratorTelemetryProvider interface {
       AcceleratorSignals(ctx context.Context, q AcceleratorSignalsQuery) (*AcceleratorSignals, error)
   }
   ```
4. **Extend `AppPerformanceReport` (`contracts.go:414-442`)**:
   - Add `AcceleratorSignals *AcceleratorSignals` (`json:"acceleratorSignals,omitempty"`) and `AILogSignals []AILogSignal` (`json:"aiLogSignals,omitempty"`).

#### B. Hardened `PodProxyGetter` / `PodProxyStreamGetter` (`kaiscore/pkg/k8s/client.go`)
- Upgrade `restHelper.ProxyGet` (`client.go:279-325`) AND add optional `PodProxyStreamGetter`:
  ```go
  type PodProxyStreamGetter interface {
      ProxyGetStream(ctx context.Context, ns, pod, port, subPath string) (io.ReadCloser, int, error)
  }
  ```
- Both `ProxyGet` and `ProxyGetStream` enforce identically:
  1. `isValidDNSLabel(ns)` (`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`) and `isValidNodeName(pod)` (RFC 1123 DNS subdomain, `1..253` chars).
  2. Strict base-10 numeric `port` (`1..65535`, zero non-digit characters; Tier-B annotation and named-port discovery resolves named container ports `metrics`/`tpu-metrics` via `spec.containers[*].ports[*].containerPort` and enforces `1024..65535` numeric strings before invoking `ProxyGetStream`).
  3. Strict `subPath` allowlist: trim leading `/`; reject empty, `len > 64`, `..`, `?`, `#`, `\`, `%`, `//`, whitespace, or control chars; require `^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$` where final segment equals `"metrics"`.
  4. Clone `*h.client` with `CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }`, returning `"pod proxy redirect refused (HTTP 3xx)"` on any `3xx` response.
  5. Drain/close error bodies (capped at `4096` bytes) and wrap all errors via `scrubK8sErrorText(...)` while preserving `engine.ErrForbidden` (`403`) and `engine.ErrNotFound` (`404`).

#### C. Discovery Precedence, Single-Flight Memoization & Race-Safe Capability Merge (`kaiscore/pkg/k8s/`, `kaiscore/pkg/health/runner.go`)
- **Cross-Group `InferencePool` Alias Precedence (`discovery.go:270-284`)**: Because `inference.networking.k8s.io/v1` and `inference.networking.x-k8s.io/v1alpha2` reside in different API groups (`bestByGroupRes` indexes by `group/resource`), `DiscoveryRegistry.ensureLoaded()` registers `inference.networking.x-k8s.io` entries BEFORE `inference.networking.k8s.io` entries (mirroring the existing Istio vs `gateway.networking.k8s.io` two-pass pattern at `discovery.go:270-283`). GA `inference.networking.k8s.io/v1` therefore unconditionally owns short aliases (`infpool`, `inferencepool`, `inferencepools`) regardless of server discovery slice ordering, while `inferencepools.inference.networking.x-k8s.io` remains explicitly addressable.
- **Per-Namespace `CanI` Scoping (`accel_metrics.go`, `client.go:204-224`)**: Because `restHelper.CheckAccess` forwards `ns` literally in `SelfSubjectAccessReview` (`""` = cluster-wide), Tier-B exporter discovery checks `CanI(candidateNS, GVRPods, "", "list")` individually for each candidate namespace (`{gpu-operator, kube-system, monitoring, gke-managed-system, q.Namespace}`), skipping RBAC-denied system namespaces without aborting allowed namespaces. Before any `ProxyGetStream` call, Tier-B checks `CanI(pod.Ref.Namespace, GVR{Version: "v1", Resource: "pods/proxy"}, "", "get")` using **each target pod's actual `pod.Ref.Namespace`** (never passing `""` on cluster-wide `:dash accel` queries and never substituting `q.Namespace` for a cross-namespace exporter pod), reusing `DirectReader`'s 5-minute read-only `canICache`.
- **Single-Flight & Per-Run Tier-B Coalescing (`accel_metrics.go`, `health/runner.go`)**:
  - `health.Runner.runSubset` wraps `r.reader` in a lightweight per-run memoizing adapter when `r.reader` implements `engine.AcceleratorTelemetryProvider` (caching `AcceleratorSignals` by `(namespace, kind, includeTierB)` for the duration of that run), AND `DirectReader.AcceleratorSignals` coalesces concurrent identical `(contextName, namespace, kind, includeTierB)` calls via an in-process single-flight + short `2s` TTL bounded cache (`<= 16` entries, mutex-guarded). Consequently, running all 21 analyzers (`accel_hardware_health`, `accel_utilization_waste`, `ai_workload_runtime` concurrently) triggers at most **1** Tier-B scrape (`<= 4` goroutines, `<= 8` targets, `<= 5s` total).
  - `:dash compute` (`orchestrator/dash.go`) always invokes `AcceleratorSignals` with `IncludeTierB: false` (Tier-A only) to keep 5s live compute ticks fast.
- **Race-Safe `ServerCapabilities` Merge (`direct.go`)**: `DirectReader` stores its `60s`-TTL cached hardware/exporter flags (`NVIDIAGPU`, `GoogleTPU`, `AMDGPU`, `DCGMExporter`) under a dedicated `accelCapsMu sync.RWMutex` and merges them strictly onto the freshly copied `*engine.ServerCapabilities` returned by `d.discovery.Capabilities(ctx)` (`discovery.go:298`), guaranteeing zero data races under `go test -race`.

---

### 3.4 GKE TPU Topology Matrix, Prebaked Views, Analyzers, Runbooks & File Impact Map

#### A. GKE TPU Multi-Host Topology & Dynamic Slicing Resolution Table (`kaiscore/pkg/signals/accel_tpu.go`)

| Accelerator Label (`cloud.google.com/gke-tpu-accelerator`) | Generation | Topology Format | Single-Host Shapes (`ExpectedHosts=1`) | Default Multi-Host `chipsPerHost` (Overridden by Node `google.com/tpu` Cap or `-1t`/`-4t`/`-8t` SKU) |
| :--- | :--- | :--- | :--- | :--- |
| `tpu-v4-podslice` | `v4` | `AxBxC` (3D) | `2x2x1` (4 chips) | `4` (`ct4p-hightpu-4t`) |
| `tpu-v5-lite-podslice`, `tpu-v5-lite-device` | `v5e` / `v5lite` | `AxB` (2D) | `1x1` (1), `2x2` (4), `2x4` (8) | `4` (`ct5lp-hightpu-4t`; `8` if observed cap=8 or `-8t`) |
| `tpu-v5p-slice` | `v5p` | `AxBxC` (3D) | `2x2x1` (4 chips) | `4` (`ct5p-hightpu-4t`) |
| `tpu-v6e-slice` | `v6e` (Trillium) | `AxB` (2D) | `1x1` (1), `2x2` (4), `2x4` (8) | `4` (`ct6e-standard-4t`; `8` if observed cap=8 or `-8t`) |
| `tpu7x`, `tpu-7x-slice` | `7x` (Ironwood) | `AxBxC` (3D) | `2x2x1` (4 chips) | `4` (overridden dynamically by observed `status.capacity["google.com/tpu"]`) |
| *(Any unknown future label or unparseable topology)* | `unknown` | Any | If observed `cap > 0` & parseable `AxB`/`AxBxC`, `ceil(totalChips/cap)` | Else `ExpectedHosts = 0` (`"unknown"`, zero false Incomplete alerts) |

- **Dynamic Slicing Label Grammar**: Pair node labels `cloud.google.com/gke-tpu-partition-<shape>-id` and `cloud.google.com/gke-tpu-partition-<shape>-state` by `<shape>`; any state `!= "HEALTHY"` (notably `"DEGRADED"`) flags `SeverityCritical`.

#### B. Tier-B Bounded Prometheus Metric Extraction Table (`kaiscore/pkg/k8s/accel_metrics.go`)

| Scraper | Pod Discovery Scope & Port | Parsed Metric Prefixes (Streaming Line Prefix Filter, `2 MiB` Cap) |
| :--- | :--- | :--- |
| **NVIDIA DCGM** | `app=nvidia-dcgm-exporter`, `app.kubernetes.io/name=dcgm-exporter`, `k8s-app=nvidia-dcgm-exporter` in `{gpu-operator, kube-system, monitoring, gke-managed-system, q.Namespace}`; port `9400` | `DCGM_FI_DEV_GPU_UTIL`, `DCGM_FI_PROF_PIPE_TENSOR_ACTIVE`, `DCGM_FI_PROF_SM_OCCUPANCY`, `DCGM_FI_DEV_FB_USED`, `DCGM_FI_DEV_FB_FREE`, `DCGM_FI_DEV_XID_ERRORS`, `DCGM_FI_DEV_ECC_DBE_VOL_TOTAL`, `DCGM_FI_DEV_ECC_DBE_AGG_TOTAL`, `DCGM_FI_DEV_ROW_REMAP_FAILURE`, `DCGM_FI_DEV_NVLINK_CRC_FLIT_ERROR_COUNT_TOTAL`, `DCGM_FI_DEV_NVLINK_CRC_DATA_ERROR_COUNT_TOTAL`, `DCGM_FI_DEV_GPU_TEMP`, `DCGM_FI_DEV_POWER_USAGE`, `DCGM_FI_DEV_CLOCK_THROTTLE_REASONS` |
| **AMD ROCm** | `app.kubernetes.io/name=amd-gpu-metrics-exporter`, `app=amd-device-metrics-exporter` in `{kube-system, monitoring, amd-gpu-operator, q.Namespace}`; port `5000` | `gpu_gfx_activity`, `amd_gpu_use_percent`, `gpu_used_vram`, `gpu_total_vram`, `gpu_free_vram`, `gpu_edge_temperature`, `gpu_junction_temperature`, `gpu_package_power`, `gpu_ecc_uncorrect_total`, `gpu_ecc_uncorrect_umc`, `gpu_xgmi_link_errors`, `gpu_clock_throttle_status` |
| **GKE TPU `libtpu`** | Running pods requesting `google.com/tpu` in `q.Namespace`; port `8431` (or validated annotation `prometheus.io/port` in `1024..65535`, or named container port `metrics`\|`tpu-metrics` resolved to its numeric `spec.containers[*].ports[*].containerPort` validated in `1024..65535`) | `tpu_duty_cycle`, `libtpu_duty_cycle`, `duty_cycle`, `tpu_tensorcore_utilization`, `tensorcore_utilization`, `tpu_hbm_memory_used_bytes`, `tpu_hbm_memory_total_bytes`, `memory_used`, `memory_total`, `tpu_memory_bandwidth_utilization`, `memory_bandwidth_utilization` |
| **LLM Serving** | Running accelerator or `InferencePool`-selected pods matching `vllm`/`sglang`/`jetstream`/`triton`/`nim` image/name or `prometheus.io/scrape=true`; validated port (`8000`/`30000`/`8002`/`9000` or annotation `1024..65535`) | `vllm:gpu_cache_usage_perc`, `vllm:kv_cache_usage_perc`, `vllm:num_requests_running`, `vllm:num_requests_waiting`, `vllm:num_preemptions_total`, `vllm:time_to_first_token_seconds_bucket`, `vllm:time_per_output_token_seconds_bucket`, `vllm:inter_token_latency_seconds_bucket`, `sglang:token_usage`, `sglang:num_running_reqs`, `sglang:num_queue_reqs`, `sglang:time_to_first_token_seconds_bucket`, `sglang:inter_token_latency_seconds_bucket`, `jetstream_slots_used_percentage`, `jetstream_kv_cache_usage`, `jetstream_prefill_backlog_size`, `jetstream_time_to_first_token_seconds_bucket`, `jetstream_time_per_output_token_seconds_bucket`, `nv_trt_llm_kv_cache_utilization`, `trtllm:kv_cache_utilization`, `nv_inference_pending_request_count` |

#### C. Prebaked Views & Synthesized Fleet Tables (`29 -> 40` CRD Registry + `3` Fleet Views)

1. **Synthesized Fleet Tables** (`kaiscore/pkg/engine/views.go`, `TableMeta.Customizable = false`, sortable via `cacheFixedSortableView`):
   - **`:accel`** (`ViewKey: "accel"`): `NODE, KIND, MODEL/TOPOLOGY, ALLOC/CAP, UTIL%, MEM%, HEALTH/SLICE, ZONE`
   - **`:gpu`** (`ViewKey: "gpu"`): `NODE, VENDOR, MODEL/MIG, REQ/ALLOC, UTIL%, MEM_USED/TOT, TEMP/PWR, XID/ECC/THROTTLE`
   - **`:tpu`** (`ViewKey: "tpu"`): `SLICE, ACCELERATOR, TOPOLOGY, HOSTS, CHIPS, PARTITIONS, DUTY/HBM, STATUS`
2. **Prebaked CRD Views in `viewRegistry`** (`kaiscore/pkg/engine/table_registry.go`, customizable `--wide`/`--cols`/`--sort`/`views.yaml`; cluster-scoped marked `*`):

| Command / Alias | Registry Key (`group/resource`) | Default Columns (`Wide` Additions) | `RowSeverity` Trigger |
| :--- | :--- | :--- | :--- |
| `:rclaim` | `resource.k8s.io/resourceclaims` | `[NS,] NAME, CLASS, STATE, RESERVED-BY, AGE` (`DRIVER, LABELS`) | `Warning` if `STATE == "Pending"` |
| `:rslice`* | `resource.k8s.io/resourceslices` | `NAME, NODE, DRIVER, POOL, DEVICES, AGE` (`GENERATION, LABELS`) | `Warning` if `DEVICES == 0` |
| `:dclass`* | `resource.k8s.io/deviceclasses` | `NAME, SELECTORS, AGE` (`LABELS`) | `""` |
| `:cq`* | `kueue.x-k8s.io/clusterqueues` | `NAME, COHORT, ADMITTED, PENDING, ACCEL-QUOTA, ACTIVE, AGE` (`FLAVORS, LABELS`) | `Critical` if `ACTIVE == "False"`, `Warning` if `PENDING > 0` |
| `:lq` | `kueue.x-k8s.io/localqueues` | `[NS,] NAME, CLUSTER-QUEUE, ADMITTED, PENDING, AGE` (`LABELS`) | `Warning` if `PENDING > 0` |
| `:wl` | `kueue.x-k8s.io/workloads` | `[NS,] NAME, QUEUE, ADMITTED, CONDITION, WAIT, AGE` (`PRIORITY, OWNER, LABELS`) | `Critical` if `Evicted`, `Warning` if `ADMITTED == "False"` |
| `:provreq` | `autoscaling.x-k8s.io/provisioningrequests` | `[NS,] NAME, CLASS, PROVISIONED, ACCEPTED, CONDITION, AGE` (`PODSETS, LABELS`) | `Critical` if `Failed`/`CapacityRevoked`/`BookingExpired`, `Warning` if `PROVISIONED == "False"` |
| `:jobset` | `jobset.x-k8s.io/jobsets` | `[NS,] NAME, REPLICATED-JOBS, READY, CONDITION, AGE` (`SUSPENDED, LABELS`) | `Critical` if `Failed`, `Warning` if `READY` incomplete |
| `:lws` | `leaderworkerset.x-k8s.io/leaderworkersets` | `[NS,] NAME, READY, SIZE, CONDITION, AGE` (`LABELS`) | `Critical` if `0` ready of `>0`, `Warning` if partial |
| `:infpool` | `inference.networking.k8s.io/inferencepools` & `inference.networking.x-k8s.io/inferencepools` | `[NS,] NAME, SELECTOR, TARGET-PORT, EPP, ACCEPTED, AGE` (`LABELS`) | `Critical` if `ACCEPTED == "False"` or EPP missing |
| `:infmodel` | `inference.networking.x-k8s.io/inferencemodels` | `[NS,] NAME, MODEL, POOL, CRITICALITY, AGE` (`TARGETS, LABELS`) | `""` |

#### D. 4 New Deterministic Analyzers (`17 -> 21`, `kaiscore/pkg/health/analyzers_accel.go`)

| # | Canonical Name | Category & `RunRuntime` | Auto-Skip Condition (`ErrAnalyzerSkippedAPI`) | Core Deterministic Checks (Unique `Finding.ID` + Real `ObservedAt`) |
| :--- | :--- | :--- | :--- | :--- |
| 18 | `accel_hardware_health` | `runtime` (included in `:dash sre`) | 0 accel nodes AND 0 accel pods | `TPUUnhealthy=True`, unhealthy accel Node conditions, Dynamic Slicing `DEGRADED`, incomplete/preempting multi-host TPU slice, Tier-B fatal `XID` (31/48/63/64/74/79/94/95), `ECC_DBE > 0`, `ROW_REMAP_FAILURE`, NVLink/XGMI CRC, HW thermal/power-brake throttling |
| 19 | `accel_utilization_waste` | `runtime` (gang-lock) + `posture` (idle/stranded) | 0 accel nodes AND 0 accel pods | Tier-A gang-lock waste (`JobSet`/`LWS`/`Kueue`/`StatefulSet`/TPU slice holding GPUs/TPUs while siblings Pending `>5m` or Failed); Tier-B ONLY stranded allocated devices (`< 5%` compute/duty cycle on Running pod `> 15m`, `FindingCategoryPosture`, NEVER emitted on Tier C); unallocated idle capacity `SeverityInfo` (`FindingCategoryPosture`, `0` score penalty) |
| 20 | `accel_scheduling_queue` | `runtime` (included in `:dash sre`) | 0 accel nodes/pods AND 0 DRA/Kueue/DWS CRDs | Pending GPU/MIG/TPU/ROCm pods (`FailedScheduling`), Pending DRA `ResourceClaim > 2m` or missing `DeviceClass`, unadmitted/evicted Kueue `Workload` / inactive `ClusterQueue`, `Failed`/`CapacityRevoked`/`BookingExpired`/stalled DWS `ProvisioningRequest` |
| 21 | `ai_workload_runtime` | `runtime` (included in `:dash sre`) | 0 accel pods AND 0 `InferencePool` CRDs | Post-scrub AI log/event fault classifiers (`cuda_oom`, `nccl_timeout`, `xla_hbm_oom`, `libtpu_init_crash`, `ici_megascale_timeout`, `orbax_checkpoint_stall`, bounded `<= 4` failing pods x `100` lines), `InferencePool` `0`-ready model pods or missing EPP Service, Tier-B LLM KV-cache `>= 90%` Critical / `>= 80%` Warning, preemption/queue depth storms |

#### E. 3 New Embedded SRE `SKILL.md` Runbooks (`5 -> 8`, `kaiscore/skills/embed.go`)
1. `kaiscore/skills/gpu-xid-nccl-triage/SKILL.md` (`name: gpu-xid-nccl-triage`): Triage NVIDIA GPU/MIG & AMD ROCm hardware faults (`XID`, `ECC_DBE`, `ROW_REMAP_FAILURE`, NVLink/XGMI CRC, thermal throttling), `CUDA`/`HIP` OOM (exit `1`), `NCCL`/`RCCL` watchdog timeouts, gang-lock waste, and DRA/Kueue stalls via `get_accelerator_signals`, `get_cluster_health`, `get_pod_logs`, `get_blast_radius`, GMP MCP fallback, and `propose_resource_patch` HITL.
2. `kaiscore/skills/gke-tpu-slice-triage/SKILL.md` (`name: gke-tpu-slice-triage`): Triage GKE TPU `v4`/`v5e`/`v5p`/`v6e`/`7x` single-host & multi-host slices, Dynamic Slicing `DEGRADED` partitions, `TPUUnhealthy`/Spot preemption cascades, DWS `ProvisioningRequest` & Kueue admission stalls, XLA `RESOURCE_EXHAUSTED` HBM OOM, `/tmp/libtpu_lockfile`/version collisions, ICI/Megascale/MXLA timeouts, and Orbax checkpoint stalls.
3. `kaiscore/skills/llm-inference-latency-triage/SKILL.md` (`name: llm-inference-latency-triage`): Triage LLM serving TTFT/TPOT/ITL latency spikes, KV-cache saturation & request preemptions across vLLM, vLLM-TPU, SGLang, JetStream, Triton, and NVIDIA NIM, plus `InferencePool`/`InferenceModel` EPP routing failures and `LeaderWorkerSet` multi-node disaggregated serving faults.

#### F. Concrete File Impact Map
- **Create**:
  - `kaiscore/pkg/k8s/accel_metrics.go` (+ `accel_metrics_test.go`): `DirectReader.AcceleratorSignals`, Tier-B bounded DCGM/ROCm/`libtpu`/LLM streaming scrapers, `ProxyGetStream` integration, `60s` capability cache.
  - `kaiscore/pkg/signals/accel.go`, `accel_tpu.go`, `ai_logs.go` (+ `accel_test.go`): Pure-Go Tier-A inventory/gang-lock engine, GKE TPU topology & Dynamic Slicing resolver, post-scrub RE2 AI log & event classifiers.
  - `kaiscore/pkg/health/analyzers_accel.go` (+ `analyzers_accel_test.go`): Analyzers #18–21 (`accel_hardware_health`, `accel_utilization_waste`, `accel_scheduling_queue`, `ai_workload_runtime`).
  - `kaiscore/skills/gpu-xid-nccl-triage/SKILL.md`, `kaiscore/skills/gke-tpu-slice-triage/SKILL.md`, `kaiscore/skills/llm-inference-latency-triage/SKILL.md`.
- **Modify**:
  - `kaiscore/pkg/engine/{contracts.go,tables.go,table_registry.go,views.go}` (+ tests): GVRs, `ServerCapabilities`, `AcceleratorSignals`/`AcceleratorTelemetryProvider`, `clusterScopedResources`, `11` prebaked CRD views (`29 -> 40`), `FormatAccelView`/`FormatGPUView`/`FormatTPUView`/`FormatDashAccelView`, `FormatDashComputeViewWithAccel`.
  - `kaiscore/pkg/k8s/{client.go,discovery.go,direct.go,informer.go}` (+ tests): Hardened `ProxyGet` + `ProxyGetStream`, multi-version AI CRD aliases & cross-group `inference.networking.k8s.io > inference.networking.x-k8s.io` precedence, race-safe `accelCapsMu` `Capabilities()` merge, and `AcceleratorTelemetryProvider` compile-time checks on `*DirectReader` and `*InformerReader`.
  - `kaiscore/pkg/signals/{collector.go,logs.go}`: Enrich `AnalyzeWorkload` with workload-scoped `AcceleratorSignals` & `AILogSignals`.
  - `kaiscore/pkg/health/{runner.go,correlator.go,health_test.go}`: Register 4 analyzers (`17 -> 21`), add per-run `AcceleratorSignals` memoization wrapper in `runSubset` (coalescing Tier-B scrapes across concurrent analyzers), extend `isWorkloadControllerResource` with `jobsets`/`leaderworkersets`/`jobs`.
  - `kaiscore/pkg/graph/builder.go` (+ tests): Capability-gated `JobSet`/`LWS`/`TPUSlice`/`TPUPartition`/DRA/Kueue/DWS/`InferencePool` nodes/edges + `Graph.AcceleratorOverview(ns)`.
  - `kaiscore/pkg/orchestrator/{orchestrator.go,dash.go,views_state.go,router_tier0.go}` (+ tests): Dispatch `:accel`, `:gpu`, `:tpu`, `:dash accel`; `:dash compute` Tier-A-only (`IncludeTierB: false`) accelerator summary link; append `get_accelerator_signals` to `system2ToolNames`.
  - `kaiscore/pkg/agent/{tools.go,callbacks.go,runtime.go,skills.go,agent_test.go}`: Add `get_accelerator_signals`, extend `scrubViewSpec` & `cloneScrubbedPerf`, update `kopilotSkillSystemInstruction` & `5 -> 8` skill counts.
  - `kaiscore/skills/embed.go`: Embed all 8 built-in runbooks.
  - `kaiscore/pkg/doctor/doctor.go` (+ tests): Add 9th `accelerators` check (`DoctorStatusSkip` on CPU-only).
  - `kaiscore/cmd/kais-cli/{root.go,format.go,cli_test.go}`: Register `accel`, `gpu`, `tpu`, `dash accel`, 11 CRD subcommands, `perf` accelerator rows, `17 -> 21` help/tests.
  - `internal/tui/{commands.go,views.go}` (+ tests, respecting S2 sub-model files when landed): Add 14 `commandSpecs` + `dash accel`, `renderPerformanceAccelCard`, `FormatPaneTitle` for `"dash accel"`, `normalizeResourceTitleBase` suffixes, `classifyColRole`, `classifyGraphNodeTier` / `shortGraphKind`.
  - `evals/eval-config.json` (add 3 new `SKILL.md` paths to `eval-phase1-embedded-skills`), `evals/manifest.json` (regenerated SHA-256 lock via `.sdlc/scripts/audit_eval_integrity.py --update-manifest`), and `docs/FEATURE-MAP.md`.

---

## 4. Policy, Security & Quality Constraints

- [ ] **Authentication & Access Control**: All Tier-B `pods/proxy` scrapers pre-check `CanI(candidateNS, pods, list)` per candidate exporter namespace and `CanI(pod.Ref.Namespace, pods/proxy, get)` per target pod's actual namespace (never passing cluster-wide `""` on all-namespace queries or reusing `q.Namespace` for cross-namespace exporters, using S1/M13 split subresource `CheckAccess`); Autopilot `403` degrades honestly via Tier C without issuing proxy HTTP requests. `observe` remains the mandatory default `PolicyMode`; `get_accelerator_signals` is strictly read-only; all remediations require `propose` + `DryRunAll` + HITL.
- [ ] **Input Validation & SSRF Defense**: Hardened `restHelper.ProxyGet` and `ProxyGetStream` validate RFC 1123 `ns`/`pod`, numeric `port` (`1..65535`; Tier-B annotations and resolved named ports `metrics`/`tpu-metrics` restricted to numeric `1024..65535`), and strict `metrics`-ending relative `subPath` (zero `..`, `?`, `#`, `%`, `\`, control chars); refuse all `3xx` redirects (`http.ErrUseLastResponse`); execute zero direct out-of-band pod-IP dials (100% `--airgapped` compliant).
- [ ] **PII, Redaction & Zero Prompt Collection**: Zero LLM prompts, completions, HTTP headers, cookies, or request bodies are ever collected or logged. Every log line, error message, metric label, TPU/GPU health summary, and `DegradedSources` note passes `redact.Scrubber` (`ScrubInlineKV` + `ScrubText` + `SanitizeURLsInText`) inside `pkg/k8s`, `pkg/signals`, `pkg/orchestrator`, `agent/callbacks.go` (`scrubViewSpec`), and `agent/runtime.go` (`cloneScrubbedPerf`).
- [ ] **Performance & Resilience SLA**: Single-flight + per-run `health.Runner.runSubset` memoization guarantees at most `1` Tier-B scrape per `:health`/`:dash sre` run (`<= 4` concurrent goroutines, `<= 8` target pods per scrape, `<= 2s` per-pod timeout, `<= 5s` total Tier-B budget, `<= 2 MiB` streaming body cap, `<= 256` bounded delta-cache entries); `:dash compute` queries Tier-A only (`IncludeTierB: false`); `ai_workload_runtime` bounds log reads to `<= 4` failing accelerator pods (`<= 100` lines each); CPU-only clusters incur zero Tier-B scrapes and auto-skip all 4 analyzers via `ErrAnalyzerSkippedAPI`.
- [ ] **Architectural Firewalls & Binary Budget**: Preserve all 5 `.golangci.yml` `depguard` rules and `firewall_test.go`; zero `prometheus/client_golang`, `go-nvml`, CGO, or umbrella `client-go` imports; keep `bin/kais-cli < 35 MiB` with `CGO_ENABLED=0`; zero workstation path leaks or deprecated model slugs; update `evals/manifest.json` SHA-256 lock alongside `evals/eval-config.json`; `make verify`, `make eval`, and `make check-bands` green.

---

## 5. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] PASSED by `spec-validator` (Round 2, 0 confirmed Blockers, 0 confirmed Importants, 0 Nit per `docs/REVIEW.md`)
- **Sign-off**: [x] Tech Lead / Architect approval on 2026-12-09 (`status: approved`)
- **Ready for Stage 2b (Plan)**: `docs/plans/YYYY-MM-DD-daily-driver-scale-remote-accelerators-s4-accelerators-plan.md`
