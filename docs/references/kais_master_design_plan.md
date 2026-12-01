# `kais` Master Architecture & Implementation Plan (v3.0 — Centralized System-1/System-2 Orchestrator + Generative Bubble Tea TUI)

> [!IMPORTANT]
> **Revision v3.0 (2026-12-01)**: Supersedes v2.1, v2.0, and v1 (`kais_architecture_and_roadmap_report.md`).
> Incorporates the 2026-12-01 Architecture Grill decisions on top of all 9 initial `/grill-me` decisions and 7 audit fixes:
> 1. **Centralized Middle Layer (`kaiscore/pkg/orchestrator` + single shared `WorkspaceState`)**: Replaces the dual-path split with one unified Action Bus combining **Tier 0 (`0 ms` local fast-path for exact `k9s` shortcuts + non-blocking async System 1 scoring)**, **Tier 1 (System 1 decision model — `gemini-decision-1` via Google Decisions API, zero output tokens, calibrated Binary/Choice/Score routing for tools, `ViewSpec` selection, guardrails, and `[1..4]` guidance chips; local Ollama or deterministic rules offline)**, and **Tier 2 (System 2 deep SRE reasoning — `gemini-4-neon` / `gemini-4-hydrogen` / `claude-opus-5-5` — via encapsulated `google.golang.org/adk/v2` inside `kaiscore/pkg/agent/`)**.
> 2. **Typed Generative TUI (`ViewSpec` Catalog) on Bubble Tea (Path D Locked)**: Locks clean-sheet Bubble Tea (`cmd/kais-tui`) with `k9s`-compatible keybindings as the primary v1 TUI so conversation dynamically reshapes the main terminal canvas (`DynamicTableView`, `PerformanceCanvasView`, `TopologyGraphView`, `LogAnomalyView`, `DiffConfirmationView`). Retires the Path C `k9s`/`tview` fork (`reference/k9s/` remains read-only UX reference).
> 3. **K8s-Native Deep Signals (`kaiscore/pkg/signals`)**: Extracts zero-setup application performance telemetry beyond `metrics-server` CPU/Mem (CPU CFS throttling, OOM/exit codes, HPA/PDB headroom, probe/Ingress edge health, streaming log error velocity & latency percentiles) prior to optional Phase 4 MCP connectors.
> 4. **Proactive Read-Only Autonomy + HITL Safety + Offline Fallback**: System 1 proactively switches read-only views and chains read-only tools; mutations stay hard-blocked in default `observe` mode and HITL-gated in `propose` mode; offline/air-gapped clusters fall back cleanly to local Ollama or deterministic Tier-0 rules.

---

## 1. Defect Resolution & Decision Traceability Matrix

| Source | Issue / Locked Decision | Resolution in This Design (v3.0) |
|---|---|---|
| **Audit Defect #1** | v1 report retained cut features (`kaisd`, `:dash fleet`, `kais mcp` server, `kais share`, SQLite) | Explicitly removed from v1 scope; local JSONL persistence under `XDG_STATE_HOME/kais/` via `JSONLSessionService` + `audit.jsonl` (§3.4, §3.6, §6) |
| **Audit Defect #2** | Phase-ordering bug: Phase 1 promised `kais health`, `get_health_findings`, and `get_blast_radius` while `health`/`graph` sat in Phase 3 | Tier-1 `health` (13 analyzers) + `graph` (`BlastRadiusGraph`) + `pkg/signals` sit in **Phase 1** ahead of the CLI & TUI (§3.2, §6) |
| **Audit Defect #3** | Cold-start CLI trap: `watch.Factory` downloads full namespaces on one-shot CLI; `dao.Resource.List` uses `wait=false` | Dual **`ClusterReader`** (`DirectReader` for fast CLI + bounded LRU `InformerReader` for live TUI) (§3.1) |
| **Audit Defect #4** | `derailed/tview v0.8.5` traps: out-of-order `QueueUpdateDraw`, focus stealing, dropped `EventPaste` over SSH, rigid `ResourceTable` | Path C `k9s`/`tview` fork retired; locked clean-sheet **Bubble Tea (Path D)** with `k9s`-compatible keybindings and typed `ViewSpec` generative canvas (§4, §5.3) |
| **Audit Defect #5** | Hand-rolling 4 SSE streaming/tool wire protocols in Phase 1 risks schedule slip | Delegated to **`google.golang.org/adk/v2` `model.LLM`** (`model/gemini`, `model/anthropicmodel`, `model/openaimodel`) plus `gemini-decision-1` Decisions API adapter with multi-provider CI contract tests (§3.4) |
| **Audit Defect #6** | Adding `dao.NewAccessor` alone leaves `k9s` globals (`MetaAccess`, `MetricsDial`, `ImgScanner`, `MxRecorder`) coupled | **Zero imports** from `github.com/derailed/k9s/internal/**` inside `kaiscore`; enforced by `.golangci.yml` `depguard` (§2.3) |
| **Audit Defect #7** | Regex + key-name scrubbing leaves gaps in arbitrary `ConfigMap` YAML, base64 args, and CRDs | Default **`SafeProjection` allowlist** (`metadata`, `status`, `conditions`, `events`, non-secret `spec` skeleton) enforced in ADK `BeforeModelCallbacks` / `AfterToolCallbacks` + `Ctrl-V` payload inspector (§3.3, §3.4) |
| **AI Harness Decision** | Adopt `google.golang.org/adk/v2` for rapid expansion (tools, `SKILL.md` skills, MCP, sessions, memory, multi-agent) without framework lock-in | Strictly encapsulated inside `kaiscore/pkg/agent/` behind `kaiscore/pkg/orchestrator` & `kaiscore/pkg/engine` with `depguard` firewall + ~120-LOC `JSONLSessionService` + ~80-LOC `RequireConfirmation` bridge (§2.3, §3.4, §5.7) |
| **`/grill-me` #1–#9 + 2026-12-01 v3.0 Grill** | Overlay config coexistence, multi-provider Phase 1, `observe` default, Phase 1→5 order, 4 core views, SSH/native-debug remote scope, MCP Client + Skills, JSONL store, `k9s`-compatible keymap on Bubble Tea Path D, Centralized `pkg/orchestrator`, `gemini-decision-1` System 1 + `gemini-4-neon`/`gemini-4-hydrogen`/`claude-opus-5-5` System 2, K8s-native `pkg/signals` | Fully embedded across §2–§6 |

---

## 2. System Architecture & Module Topology

### 2.1 High-Level Centralized Architecture (v3.0)

```mermaid
flowchart TD
    TUI["Layer 1: Generative Bubble Tea TUI (cmd/kais-tui, Path D + k9s keymap) and kais-cli"]

    subgraph ORCH["Layer 2: Centralized Middle Layer (pkg/orchestrator + Shared WorkspaceState)"]
        T0["Tier 0: Local Fast-Path (0 ms k9s shortcuts, view pop, kais undo, offline fallback)"]
        T1["Tier 1: System 1 Decision Model (gemini-decision-1 Decisions API — 0 output tokens, Choice/Binary/Score)"]
        T2["Tier 2: System 2 Deep Reasoning (pkg/agent ADK-Go v2: gemini-4-neon / gemini-4-hydrogen / claude-opus-5-5, SKILL.md, HITL)"]
    end

    subgraph PURE["Layer 3: Pure-Go K8s-Native Signals, SRE & Safety Core (Zero ADK, Zero k9s, Zero k8s.io)"]
        SIG["pkg/signals (CFS Throttling, OOM, HPA/PDB, Probes/Ingress, Live Log Err/p95)"]
        HLTH["pkg/health (13 Analyzers) + pkg/graph (Blast-Radius DAG)"]
        SAFE["pkg/redact (SafeProjection + Ctrl-V) + pkg/policy (observe/DryRun/undo) + pkg/config"]
    end

    subgraph K8S["Layer 4: Isolated Kubernetes & Remote Adapter (ONLY packages importing k8s.io/*)"]
        READER["pkg/k8s ClusterReader (DirectReader CLI | LRU InformerReader TUI | DiscoveryRegistry)"]
        REM["pkg/remote (SSH ProxyJump/SOCKS5, IAP/SSM/Tailscale, remotecommand, EphemeralDebug, Auto-PF)"]
    end

    TUI -- "Typed Action (Shortcut / Chip / NL)" --> T0
    TUI -- "NL / Ambiguous / Async Enrich" --> T1
    T0 -- "Instant ViewSpec" --> TUI
    T0 -- "Non-Blocking Async Enrich" --> T1
    T1 -- "Typed ViewSpec + [1..4] Chips" --> TUI
    T1 -- "Escalate Complex Root Cause / Propose" --> T2
    T2 -- "Deep ViewSpec + DiffModal" --> TUI
    T0 --> SIG
    T0 --> HLTH
    T0 --> SAFE
    T1 --> SIG
    T1 --> HLTH
    T1 --> SAFE
    T2 --> SIG
    T2 --> HLTH
    T2 --> SAFE
    SIG --> READER
    HLTH --> READER
    SAFE --> READER
    READER --> REM
```

### 2.2 Repository & Go Workspace (`go.work`) Layout

Isolate `kaiscore` as its **own Go module** inside the repository joined via `go.work`:
- `kaiscore` compiles standalone in `<2s` into a ~30–35 MB headless CLI binary (`kais-cli`) with zero `anchore/grype`, `anchore/syft`, `tview`, `charmbracelet`, or `k9s` dependencies.
- **Path D Locked (`cmd/kais-tui/`)**: Clean-sheet Bubble Tea TUI with `k9s`-compatible keybindings and typed `ViewSpec` rendering mounts `kaiscore` cleanly via `go.work` with zero upstream `k9s` or `tview` coupling. `reference/k9s/` stays untouched and gitignored as a read-only UX reference.

```text
<repo-root>/
├── go.work                          # Workspace joining ./kaiscore (and cmd/kais-tui in Phase 2)
├── docs/adr/
│   └── 001-kaiscore-architecture.md # Locked v3.0 architecture, Centralized S1/S2, ViewSpec & ADK encapsulation
├── reference/k9s/                   # Gitignored read-only upstream derailed/k9s UX reference
├── kaiscore/                        # STANDALONE ZERO-K9S / ZERO-TUI MODULE
│   ├── go.mod                       # module github.com/cc4i/kais/kaiscore (adk/v2, client-go, helm, ssh)
│   ├── cmd/kais-cli/main.go         # Standalone lightweight headless CLI (~35 MB, zero grype/tview/bubbletea)
│   ├── skills/                      # Built-in SRE SKILL.md bundles (oomkill, crashloop, pending-pvc, upgrade, netpol)
│   └── pkg/
│       ├── engine/                  # Pure domain types (PolicyMode, RedactionMode, RoutingTier, ViewKind, ActionChip, ResourceRef, ModelProfile)
│       ├── config/                  # kais.yaml (apiVersion: kais.io/v1alpha1), S1/S2 profiles, JSON schema, read-only k9s fallback
│       ├── orchestrator/            # Centralized Action Bus + WorkspaceState + Tier 0/1/2 routing & ViewSpec emission
│       ├── signals/                 # K8s-native deep perf signals (CFS throttling, OOM, HPA/PDB, probes/Ingress, live log err/p95)
│       ├── k8s/                     # ONLY K8s data package importing k8s.io/* (ClusterReader, Direct, Informer, Discovery)
│       ├── remote/                  # SSH ProxyJump/SOCKS5 dialer, IAP/SSM hooks, remotecommand, EphemeralDebug, Auto-PF
│       ├── health/                  # 13 Tier-1 deterministic analyzers + IncidentCorrelator + Upgrade-Check
│       ├── graph/                   # Blast-Radius DAG (Ingress->Svc->EPS->Workload->Pod->Node/PVC/Secret/SA/HPA/PDB)
│       ├── redact/                  # SafeProjection allowlist + Secret/Helm/ConfigMap/Log scrubbers
│       ├── policy/                  # observe / propose (DryRunAll) / auto-safe gate + CanI + audit.jsonl + Undo
│       └── agent/                   # ONLY package importing google.golang.org/adk/v2 & google.golang.org/genai
│           ├── decision.go          # System 1 DecisionRouter adapter (gemini-decision-1 Decisions API + Ollama/deterministic fallback)
│           ├── runtime.go           # System 2 ADK llmagent/runner orchestration (gemini-4-neon / gemini-4-hydrogen / claude-opus-5-5)
│           ├── models.go            # ADK model.LLM registry (gemini, anthropicmodel, openaimodel/Ollama, fallback router)
│           ├── tools.go             # ADK functiontool wrappers over Signals/Health/Graph/Policy (RequireConfirmation)
│           ├── skills.go            # ADK tool/skilltoolset loader (built-in + KAIS_CONFIG_DIR/skills/*/SKILL.md)
│           ├── mcp.go               # Phase 4 optional ADK tool/mcptoolset loader (Prometheus, Loki, ArgoCD, PagerDuty)
│           ├── callbacks.go         # BeforeModel (SafeProjection, Ctrl-V capture, budget), BeforeTool/AfterTool (policy, redact, audit)
│           ├── hitl_bridge.go       # ~80-LOC Confirmation Bridge mapping ADK pause events <-> DiffConfirmationView
│           └── session_jsonl.go     # ~120-LOC local ADK session.Service persisted as redacted JSONL under XDG_STATE_HOME/kais/
└── cmd/kais-tui/                    # Phase 2 Locked Path D Bubble Tea Generative TUI (k9s keymap + ViewSpec renderer)
```

### 2.3 Three-Rule Architectural Firewall (Enforced by `.golangci.yml` `depguard`)

Configure three strict `depguard` rules in root `.golangci.yml` and `kaiscore/.golangci.yml` (modeled on `reference/k9s/.golangci.yml#L79-L91`):
1. **Rule 1 (`kaiscore` isolation)**: No file under `kaiscore/**` may import `github.com/derailed/k9s/...`, `github.com/derailed/tview`, `github.com/derailed/tcell`, or `github.com/charmbracelet/...`.
2. **Rule 2 (`k8s.io/*` boundary)**: Inside `kaiscore/pkg/**`, only `pkg/k8s` and `pkg/remote` may import `k8s.io/api/...` or `k8s.io/client-go/...`. All other packages consume version-neutral domain structs (`engine.PodSnapshot`, `engine.NodeSnapshot`, `engine.ResourceDoc`, `engine.EventGroup`).
3. **Rule 3 (`adk/v2` & `genai` boundary)**: Inside the entire repository, **only `kaiscore/pkg/agent/**`** may import `google.golang.org/adk/...` or `google.golang.org/genai/...`. Zero ADK or Gemini wire types may leak into `pkg/engine`, `pkg/orchestrator`, `pkg/signals`, `pkg/health`, `pkg/graph`, `pkg/redact`, `pkg/policy`, CLI, or TUI shells. Swapping or upgrading ADK stays a 1-package blast radius.

---

## 3. Core Engine Subsystems (`kaiscore/pkg/`)

### 3.1 `pkg/k8s`: Dual `ClusterReader`, Dynamic Discovery & Bounded LRU Informers

```go
type ClusterReader interface {
    Capabilities(ctx context.Context) (*ServerCapabilities, error)
    ResolveGVR(ctx context.Context, kindOrShort string) (GVR, error)
    PreferredGVR(ctx context.Context, candidates ...GVR) (GVR, bool, error)
    Get(ctx context.Context, gvr GVR, ns, name string) (*RawObject, error)
    List(ctx context.Context, gvr GVR, opts ListOptions) ([]RawObject, error)
    Describe(ctx context.Context, gvr GVR, ns, name string) (string, error)
    PodLogs(ctx context.Context, ns, pod, container string, opts LogOptions) (io.ReadCloser, error)
    Metrics(ctx context.Context, ns string) (*MetricsSnapshot, error)
    CanI(ctx context.Context, ns string, gvr GVR, name, verb string) (bool, error)
    DryRunPatch(ctx context.Context, gvr GVR, ns, name string, patch []byte, patchType PatchType) (*PatchPreview, error)
    ApplyPatch(ctx context.Context, gvr GVR, ns, name string, patch []byte, patchType PatchType) (*RawObject, error)
    Close()
}
```

- **`DirectReader` (Headless CLI & Cold Queries)**: Direct `dynamic.Interface` / typed `Clientset` calls with server-side `FieldSelector` (`involvedObject.name=...`, `spec.nodeName=...`) and pagination (`Limit: 500`). Eliminates full-namespace informer sync penalty (`<300ms` cold start on large clusters).
- **`InformerReader` (Live TUI & Dashboards)**: Context-scoped **LRU-bounded** `DynamicSharedInformerFactory` pool (`maxNamespaces: 8`, closing idle namespace stopChans to avoid upstream `reference/k9s/internal/watch/factory.go#L285-L307`'s unbounded namespace accumulation) with an informer `SetTransform` stripping `managedFields` pre-cache (cutting RAM 40–60%). Always checks `HasSynced()` with 500ms wait + `DirectReader` fallback (avoiding `dao.Resource.List`'s `wait=false` behavior in `reference/k9s/internal/dao/resource.go#L30-L39`).
- **`DiscoveryRegistry` & `ServerCapabilities`**: Uses `CachedDiscoveryInterface` + `DeferredDiscoveryRESTMapper`, exposes `PreferredGVR(candidates...)` for multi-version APIs, and caches `ServerVersion` + feature probes (`EphemeralContainers`, `EndpointSlices`, `SPDYOverWebSocket`, `ServerSideDryRun`, `MetricsServer`, `GatewayAPI`, `ArgoCD`, `Flux`, `CertManager`).
- **Context-Scoped Metrics Ring Buffer**: Replaces the `reference/k9s/internal/dao/recorder.go#L60` (`reference/k9s/internal/dao/recorder.go#L230-L263`) pattern with a 60-sample/1h ring buffer auto-reset on context switch, batched `FetchPodsMetricsMap` (zero N+1 calls), and true Node/Quota allocatable denominators (avoiding the 100% namespace sparkline bug).

### 3.2 `pkg/health` & `pkg/graph`: 13 Deterministic Analyzers + Blast-Radius DAG (Phase 1!)

Running `health` and `graph` in **Phase 1** supplies Turn-0 deterministic grounding to the ADK agent before the first LLM call:

1. **RBAC & API-Availability Isolation**: Each analyzer declares `RequiredGVRs()` and `OptionalGVRs()`. Missing cluster APIs or `403 Forbidden` mark that analyzer `Skipped (API unavailable | RBAC)` while remaining analyzers execute in a bounded worker pool (`concurrency: 4`).
2. **13 Built-In Tier-1 Analyzers (0 LLM Tokens)**:
   1. `pod_crash_oom`: `ContainerStatuses`, `InitContainerStatuses`, `LastTerminationState.Terminated` (`ExitCode 137` OOMKilled, `139`, `143`, `CrashLoopBackOff`, `ImagePullBackOff`, `CreateContainerConfigError`, restart velocity spikes).
   2. `scheduling_storage`: `Pending` pods (`PodScheduled=False`), `FailedScheduling`, `PVC` `Pending`/`Lost`, `WaitForFirstConsumer`, `FailedAttachVolume`/`FailedMount`, orphaned `Released` PVs.
   3. `node_conditions`: All `NodeConditions` (`Ready`, `MemoryPressure`, `DiskPressure`, `PIDPressure`, `NetworkUnavailable`), `Unschedulable`, `NoExecute` taints, CPU/MEM/Pod/GPU allocatable saturation.
   4. `workload_rollout`: `Deployment`/`StatefulSet`/`DaemonSet` progress deadline exceeded, unavailable replicas, failed `Job`/`CronJob` backoff limit.
   5. `networking_policy`: `Service` with 0 ready `EndpointSlice` addresses, `<pending>` LoadBalancer, `Ingress`/`HTTPRoute` dangling backends, **static `NetworkPolicy` reachability evaluator** (detecting default-deny traps & selector mismatches), CoreDNS health.
   6. `autoscaling_pdb`: `HPA` at `maxReplicas` / `ScalingLimited` / `FailedGetResourceMetric`; `PDB` with `DisruptionsAllowed == 0` (drain blocker).
   7. `quota_limits`: `ResourceQuota` >85%, `LimitRange` mismatches, `BestEffort` QoS pods in protected namespaces.
   8. `tls_cert_expiry`: Local x509 `NotAfter` parsing of `kubernetes.io/tls` `tls.crt` (warn `<30d`, crit `<7d`; never reads or transmits `tls.key`) + `cert-manager` `Certificate`/`Challenge` status.
   9. `event_storm`: Time-windowed (`15m`/`1h`) deduplication & clustering of `Warning` events by `(InvolvedObject, Reason)`.
   10. `helm_gitops`: Failed/pending Helm releases (via Helm v3 SDK); optional ArgoCD `Application` & Flux `Kustomization`/`HelmRelease` drift checks.
   11. `security_posture`: Privileged/`hostNetwork`/`hostPID` pods, `automountServiceAccountToken`, over-broad `cluster-admin` bindings.
   12. `control_plane_ns`: API latency, namespaces stuck `Terminating` (reporting blocking finalizers).
   13. `k8s_upgrade_readiness`: Node kubelet minor-version skew (`>2` minors), CRD/workload/Helm deprecated API version scan, `PDB` drain-blocker inventory, admission webhook `failurePolicy: Fail` + CA expiry.
3. **`BlastRadiusGraph` (`pkg/graph`)**: Thread-safe top-down (`Ingress/Gateway -> Service -> EndpointSlice -> Deploy/Sts/Ds -> RS -> Pod -> Node/PVC/PV/SC/Secret/CM/SA/HPA/PDB/NetPol`) and bottom-up (`Node/Secret/PVC -> Consumers`) DAG that preserves 0-pod broken workloads and 0-endpoint Services instead of pruning them.
4. **`IncidentCorrelator`**: Collapses cascading Tier-1 findings via `BlastRadiusGraph` into unified `Incident` records (`0–100` cluster score), reducing LLM alert noise and token spend >10x.

### 3.3 `pkg/redact` & `pkg/policy`: Allowlist Projection, Redaction & Safe Rollback

- **Layer 1 — Default `SafeProjection` Allowlist**: Manifests projected for LLM consumption emit ONLY `apiVersion`, `kind`, `metadata` (name, namespace, labels, ownerRefs, creationTimestamp, finalizers — stripping `managedFields` and `kubectl.kubernetes.io/last-applied-configuration`), `status`, `conditions`, and a safe `spec` skeleton (images, ports, probes, resources, replicas, nodeName, volume/env **key names only**, selectors).
- **Layer 2 — Explicit Opt-In Deep Inspection + Structural Scrubbing**: Full `ConfigMap` bodies, Pod `env` values, Helm `values.yaml`, and container logs require explicit opt-in (`allowDeepContext`) and pass through:
  - `Secret` structural scrubber (`data`/`stringData` replaced with `"<REDACTED:1679 bytes>"`).
  - Key-pattern scrubber (`(?i)(secret|token|pass|pwd|key|auth|cred|dsn|conn|private|cert|cookie|bearer|api_key)`).
  - Stream regex + high-entropy scrubber (JWTs, PEM blocks, Basic-Auth URLs, AWS/GCP/GitHub/Slack credentials, org-custom `redactPatterns`).
  - Pre-send inspection: `Ctrl-V` opens the exact sanitized payload captured in ADK's `BeforeModelCallback`.
- **Layer 3 — 3-Tier `PolicyGate` + `kais undo`**:
  - `observe` **(Mandatory Default for all contexts & forced under `--readonly` / `Context.ReadOnly`)**: Mutating tools stripped from LLM schemas and rejected in `BeforeToolCallback`.
  - `propose` **(Opt-in per context)**: Mutating tool triggers `DryRunAll` + `BlastRadiusGraph` PDB check -> ADK `RequireConfirmation` pauses -> TUI modal renders unified diff -> applies only on explicit approval -> 60s readiness watch.
  - `auto-safe` **(Explicit opt-in + allowlist + rate limit)**: Bounded low-risk dev actions only.
  - **Rollback (`kais undo <audit-id>`)**: Every approved mutation logs `preApplyYAML`, `appliedPatch`, `resourceVersion`, model, and decision to `audit.jsonl` for Server-Side Dry-Run rollback.

### 3.4 `pkg/agent`: Encapsulated System 1 (`gemini-decision-1`) & System 2 (`google.golang.org/adk/v2`) Runtime

All AI decision routing, deep agent orchestration, model adapters, skills, MCP, sessions, and HITL live inside `kaiscore/pkg/agent/`:

| Component in `pkg/agent/` | Runtime Primitive Used | `kaiscore` Implementation Details |
|---|---|---|
| **System 1 Decision Router (`decision.go`)** | Google Decisions API (`gemini-decision-1`, `provider: gemini-decision`) | Zero-output-token prefill router (~150–250 ms) evaluating closed-set **Binary**, **Choice (2–255)**, and **Score** questions in one round-trip over redacted `WorkspaceState`: selects `ViewKind`, `pkg/signals` tools, `[1..4]` guidance chips, guardrail checks, and System 2 escalation threshold (`p >= threshold`). Falls back cleanly to local Ollama or deterministic Tier-0 rules offline. |
| **System 2 Core Loop (`runtime.go`)** | `llmagent.New` + `runner.Runner` | Invoked when System 1 escalates (`p >= threshold`) or on explicit deep-analysis/remediation turns. Injects Turn-0 `pkg/signals` + `pkg/health` + `BlastRadiusGraph` into session state; `context.Context` cancels active streams immediately on `Ctrl-C`. Future specialist agents attach via **`AgentTool`** or **`ParallelAgent`**. |
| **Model-Agnostic Layer (`models.go`)** | `model.LLM` (`model/gemini`, `model/anthropicmodel`, `model/openaimodel`) | Zero hardcoded model IDs; `kais.yaml` maps `system1Profile` (`gemini-decision-1` via `gemini-decision`) and `system2Profile` (`gemini-4-neon`, `gemini-4-hydrogen`, `claude-opus-5-5`, or local Ollama `gemma-4-26b-a4b-it`). Wraps adapters with a fallback decorator (switching to `fallbackProfile` on 404/429/529) and `ListModels()` verification. |
| **Tools (`tools.go`)** | `tool/functiontool` | Strongly-typed Go tools backed by `ClusterReader`, `health`, `graph`, and `policy`. Mutating tools declare `RequireConfirmation: true` + dynamic `ConfirmationProvider` wired to `PolicyGate`. |
| **SRE Skills & Runbooks (`skills.go`)** | `tool/skilltoolset` | Loads standard **`SKILL.md`** SRE playbooks from embedded defaults (`kaiscore/skills/`) and user/org directories (`KAIS_CONFIG_DIR/skills/`). Uses native L1 (~100-token metadata) → L2 on-demand progressive disclosure so runbooks never bloat context. |
| **MCP Client (`mcp.go`, Phase 4)** | `tool/mcptoolset` (on `modelcontextprotocol/go-sdk`) | Connects `stdio` or HTTP/SSE MCP servers (Prometheus, Loki, Tempo, ArgoCD, PagerDuty, GitHub) declared in `kais.yaml`, forced read-only by default via `BeforeToolCallbacks`. |
| **Safety & Audit Callbacks (`callbacks.go`)** | `BeforeModelCallbacks`, `BeforeToolCallbacks`, `AfterToolCallbacks` | • `BeforeModel`: enforces token/cost budget, asserts zero unredacted secret patterns, stores exact outbound payload snapshot for TUI `Ctrl-V` inspector.<br>• `BeforeTool`: enforces `observe` ReadOnly hard-block + `CanI` pre-check.<br>• `AfterTool`: runs mandatory `redact.Scrub()` on every tool & MCP response and appends to `audit.jsonl`. |
| **TUI/CLI HITL Bridge (`hitl_bridge.go`)** | ADK Confirmation Event + `runner.Run()` Resume | ~80-LOC adapter catching ADK's confirmation pause event, computing `ClusterReader.DryRunPatch` + PDB blast-radius check, emitting `ApprovalRequiredEvent` to the TUI modal (or CLI `[y/N]` prompt), and resuming `runner.Run()` with the same `SessionID` upon user decision. |
| **Local Sessions & Future Memory (`session_jsonl.go`)** | `session.Service` (+ future `memory.Service`) | ~120-LOC `JSONLSessionService` persisting strictly redacted ADK events per `(cluster, context, sessionID)` under `XDG_STATE_HOME/kais/sessions/` (zero external DB). Leaves `memory.Service` cleanly pluggable for post-v1 cross-incident episodic memory. |

### 3.5 `pkg/remote`: Private Cluster Tunneling, Native Exec/Debug & Auto-Reconnect PF (Phase 5)
- **SSH `ProxyJump` / SOCKS5 Dialer**: Injects a custom `DialContext` into `rest.Config.Dial` via `golang.org/x/crypto/ssh` (added to `kaiscore/go.mod` in Phase 5), reading `~/.ssh/config` jump hosts and SSH agent per context in `kais.yaml`.
- **Cloud Tunnel Hooks**: Declarative per-context tunnel commands (GCP IAP, AWS SSM, Azure Bastion, Tailscale) with readiness probes and clean teardown.
- **Native In-Process Exec & Ephemeral Debug**: Uses `k8s.io/client-go/tools/remotecommand` (`SPDYOverWebSocket` >=1.31 with SPDY fallback) over the tunneled `rest.Config` — zero local `kubectl` binary required — plus native `v1.EphemeralContainer` debugging (`Shift-B` / `kais debug`) with configurable private registry `debugPodImage`.
- **Auto-Reconnecting Workload Port-Forwards**: Resolves Deployment/StatefulSet/Service selectors to Ready pods and auto-reconnects after pod restarts/rollouts (replacing delete-on-failure seen in `reference/k9s/internal/watch/factory.go#L346-L372`).

### 3.6 `pkg/config`: `kais.yaml` & Coexistence
- `KAIS_CONFIG_DIR/kais.yaml` (default `XDG_CONFIG_HOME/kais/kais.yaml`), `apiVersion: kais.io/v1alpha1`, Draft-07 JSON schema validated, hot-reloaded via `fsnotify`.
- Leaves vanilla `k9s` `config.yaml` untouched (`reference/k9s/internal/config/json/schemas/k9s.json#L5-L8` `additionalProperties: false`) and reads `~/.config/k9s/{skins,plugins,aliases,views,jumps}` as read-only fallback.

---

## 4. Generative Bubble Tea TUI Shell (Path D Locked — `k9s`-Compatible Keymap + Typed `ViewSpec`)

`cmd/kais-tui/` (Bubble Tea v2 + Lipgloss + Glamour directly over `kaiscore/pkg/engine` and `kaiscore/pkg/orchestrator`) is locked as the primary v1 TUI shell. The Path C `k9s`/`tview` fork is retired because dynamic, conversation-driven terminal layout transformation conflicts with `k9s`'s static `tview` `ResourceTable`. `reference/k9s/` remains a read-only reference for keybinding, alias, and skin UX parity.

### 4.1 Typed `ViewSpec` Catalog & Generative Screen Swapping
The centralized Orchestrator emits typed `ViewSpec` directives rendered natively by Bubble Tea while keeping `k9s` navigation keys (`j`/`k`, `Enter`, `l`, `d`, `y`, `Esc` pop view stack, `Ctrl-V` inspect `SafeProjection` payload, `Ctrl-C` cancel stream) active across every view:
1. **`DynamicTableView`**: Standard resource tables (`:po`, `:deploy`, `:nodes`) OR AI-curated columns replacing generic CPU/Mem with performance columns (`CFS_THROTTLE%`, `OOM_24H`, `PROBE_FAIL`, `HPA_SAT%`, `LOG_ERR/m`, `P95_LOG_MS`).
2. **`PerformanceCanvasView`**: Live multi-panel application performance cockpit fed by `pkg/signals` (CPU throttling sparklines, memory working-set headroom, OOM/restart velocity, HPA/PDB saturation, Ingress/EndpointSlice readiness, and streaming log error/latency patterns).
3. **`TopologyGraphView`**: Interactive Top-Down/Bottom-Up Blast-Radius DAG (`Ingress/Gateway -> Service -> EndpointSlice -> Workload -> Pods -> Nodes/PVCs/HPA/PDB`).
4. **`LogAnomalyView`**: Clustered error signatures, stack traces, and correlated Kubernetes Warning events.
5. **`DiffConfirmationView`**: Server-Side `DryRunAll` unified diff modal + PDB blast-radius banner for opt-in `propose` HITL approvals.

Every `ViewSpec` carries `[1..4]` next-step guidance chips (`ActionChip`) generated by System 1 (proactively on conversation turns and asynchronously on Tier-0 shortcut views).

### 4.2 Legacy `k9s` Read-Only Reference & Asset Compatibility
- `reference/k9s/` is untouched and gitignored (`0` upstream Go edits, `0` `derailed/tview` patches, `0` rebase burden).
- `kaiscore/pkg/config` still discovers `~/.config/k9s/{skins,plugins,aliases,views,jumps}` strictly read-only so existing `k9s` users carry over aliases and color themes seamlessly.

---

## 5. Day-2 Lifecycle, Upgrades & Operational Resilience

### 5.1 Kubernetes Cluster Upgrades (`1.28 -> 1.37+` and Future Releases)

| Upgrade Challenge | Architectural Design in `kaiscore` |
|---|---|
| **API Removals & Promotions** (`v1beta1 -> v1`, Gateway API, DRA GPU `resource.k8s.io/v1`) | `DiscoveryRegistry.PreferredGVR(candidates...)` negotiates live server versions at runtime; missing APIs degrade cleanly to `Skipped (API unavailable)` rather than failing scans. |
| **Transport Shifts** (SPDY → SPDY-over-WebSocket in K8s `1.31+`) | `ServerCapabilities` probes K8s server minor version and selects `NewSPDYOverWebsocketDialer` (`>= 1.31`) with automatic legacy SPDY fallback for `remotecommand` and `portforward`. |
| **Spec/Field Evolution** (Sidecar `InitContainers`, DRA `ResourceClaims`, `PodResizeStatus`) | Only `pkg/k8s` imports `k8s.io/api/*` and projects into stable internal domain snapshots (`PodSnapshot`, `NodeSnapshot`). |
| **Proactive Upgrade Assistant (`kais upgrade-check`)** | Tier-1 Analyzer #13 scans live workloads, CRDs, and Helm release manifests for deprecated/removed APIs, flags `PDB` drain blockers (`DisruptionsAllowed == 0`), checks kubelet minor-version skew (`>2`), and audits webhook `failurePolicy: Fail` + CA expiry—paired with an embedded `k8s-upgrade-preflight/SKILL.md` runbook. |

### 5.2 Upgrading `k8s.io/client-go` Dependencies
- `depguard` restricts `k8s.io/*` imports strictly to `kaiscore/pkg/{k8s,remote}` — upgrading `client-go` (`v0.37.2 -> v0.38+`) touches only those two packages.
- CI runs `pkg/k8s` + `pkg/health` + `pkg/signals` integration suites against a 3-version `kind` / `envtest` matrix (`K8s N-2`, `N-1`, `N`) on every `client-go` bump.

### 5.3 Upstream `derailed/k9s` Read-Only UX Reference (Path C Retired)
- With Path D (Bubble Tea Generative TUI) locked in v3.0, `kais` carries zero upstream `derailed/k9s` Go dependency and zero `derailed/tview` patches.
- `reference/k9s/` stays gitignored and untouched solely as a read-only reference for `k9s` keymap parity, resource aliases, and skin format compatibility.

### 5.4 Large Clusters (1,000+ Nodes / 50,000+ Pods) & RBAC-Restricted Users
- `InformerReader` enforces LRU namespace eviction (`maxNamespaces: 8`) and strips `managedFields` via `SetTransform` pre-cache (40–60% lower RSS).
- `DirectReader` enforces `Limit: 500` pagination, `FieldSelector` pushdown, and `QPS=30`/`Burst=60`.
- Per-analyzer & per-tool `CanI` (5m cache) degrades cleanly on `403` without breaking adjacent panels.

### 5.5 LLM Deprecation, Cost Caps & Air-Gapped Mode (`--airgapped`)
- Zero hardcoded model slugs; `kais.yaml` maps `system1Profile` (`gemini-decision-1` via `gemini-decision`), `system2Profile` (`gemini-4-neon`, `gemini-4-hydrogen`, `claude-opus-5-5`), and local profiles (Ollama `gemma-4-26b-a4b-it`) with `fallbackProfile` on 404/429/529 and `kais models --check`.
- `--airgapped` (or `airgapped: true`) blocks non-localhost/non-VPC endpoints across both System 1 and System 2 profiles, falls back to local Ollama/vLLM or deterministic Tier-0 rule routing, uses private `debugPodImage` mirrors, and runs 100% locally with embedded `SKILL.md` runbooks.

### 5.6 Config & Audit Schema Evolution + Rollback (`kais undo`)
- `apiVersion: kais.io/v1alpha1` on `kais.yaml`, `SKILL.md` frontmatter, and `audit.jsonl` with deterministic `.bak` migrators.
- Every approved mutation records `preApplyYAML`, `appliedPatch`, and `resourceVersion` in `audit.jsonl` so `kais undo <audit-id>` previews and applies a Server-Side Dry-Run rollback.

### 5.7 `ADK-Go v2` SDK Upgrade & Multi-Provider Translation Hygiene *(New)*
- **Single-Package Blast Radius**: Rule 3 (`depguard`) confines `google.golang.org/adk/v2` and `google.golang.org/genai` strictly to `kaiscore/pkg/agent/`. Breaking ADK v2 point releases never touch `pkg/k8s`, `pkg/health`, `pkg/graph`, `pkg/redact`, or UI shells.
- **Multi-Provider CI Contract Suite**: Because ADK's `model.LLM` translates non-Gemini providers through `genai.Content`, CI runs a recorded mock-HTTP contract suite across **Gemini (`model/gemini`), Anthropic (`model/anthropicmodel`), and OpenAI-compat/Ollama (`model/openaimodel`)** validating streaming deltas, multi-tool calls, tool error returns, and `RequireConfirmation` pause/resume on every ADK version bump.

---

## 6. Dependency-Ordered Implementation Plan (14–16 Weeks)

```mermaid
flowchart LR
    P0["Phase 0 (Wk 1-2): go.work, 3-Rule Firewall, ViewSpec Types & S1/S2 Config"] --> P1["Phase 1 (Wk 3-6): pkg/signals, Health/Graph, Centralized Orchestrator + ADK-Go S1/S2 & CLI"]
    P1 --> P2["Phase 2 (Wk 7-9): Generative Bubble Tea TUI (Path D) + k9s Keymap + ViewSpec Canvas"]
    P2 --> P3["Phase 3 (Wk 10-12): Async System-1 Enrichment & 4 Built-In SRE Cockpits (:dash)"]
    P3 --> P4["Phase 4 (Wk 13-14): HITL Dry-Run, Undo & Optional ADK mcptoolset"]
    P4 --> P5["Phase 5 (Wk 15-16): SSH/Cloud Tunneling, Native Exec/Debug & Auto-PF"]
```

### Phase 0 — Module Workspace, 3-Rule Firewall, `ViewSpec` Types & S1/S2 Config (Weeks 1–2)
- **Deliverables**:
  - `docs/adr/001-kaiscore-architecture.md` (v3.0) + `go.work` + standalone `kaiscore/go.mod`.
  - `.golangci.yml` & `kaiscore/.golangci.yml` 3-rule `depguard` firewall + `firewall_test.go`.
  - `kaiscore/pkg/engine`: pure domain types (`PolicyMode`, `RedactionMode`, `RoutingTier`, `ViewKind`, `ActionChip`, `ResourceRef`, `ModelProfile`).
  - `kaiscore/pkg/config`: `kais.yaml` (`apiVersion: kais.io/v1alpha1`), Draft-07 schema (`system1Profile`, `system2Profile`, `asyncEnrichment`), `KAIS_CONFIG_DIR` + read-only `~/.config/k9s/` fallback, `--airgapped`.
- **Exit Gate**: `cd kaiscore && go test -race ./...` + `make verify && make eval` exit `0`.

### Phase 1 — `ClusterReader`, `pkg/signals` (K8s-Native Deep Perf), Health/Graph, Centralized `pkg/orchestrator` + `ADK-Go v2` (S1/S2) & `kais-cli` (Weeks 3–6)
- **Deliverables**:
  - `pkg/k8s`: `ClusterReader` (`DirectReader` + LRU `InformerReader` with `managedFields` strip + `DiscoveryRegistry` version fallback chains + context-scoped `MetricsRing`).
  - `pkg/signals`: Zero-setup K8s-native application performance extractor (kubelet/cAdvisor CFS throttling, OOM/exit codes, HPA/PDB headroom, probe/Ingress/EndpointSlice health, streaming log error velocity & latency percentiles).
  - `pkg/redact` + `pkg/policy`: `SafeProjection` allowlist, structural Secret/Helm/ConfigMap/log redactors + 50-vector adversarial leak suite, `observe` default `PolicyGate`, `audit.jsonl`.
  - `pkg/health` + `pkg/graph`: All 13 RBAC/API-isolated deterministic analyzers (incl. `k8s_upgrade_readiness`), `BlastRadiusGraph`, `IncidentCorrelator`.
  - `pkg/orchestrator` + `pkg/agent` (`gemini-decision-1` + `ADK-Go v2`): Unified Action Bus + shared `WorkspaceState`, Tier-0 local fast-path + non-blocking async System 1 scoring, Tier-1 System 1 decision router (`gemini-decision-1` Decisions API, zero output tokens, Choice/Binary/Score probabilities; local Ollama or deterministic rules offline), Tier-2 System 2 deep reasoning (`gemini-4-neon` / `gemini-4-hydrogen` / `claude-opus-5-5`), `tool/skilltoolset` with 5 embedded `SKILL.md` packs, `BeforeModel`/`BeforeTool`/`AfterTool` callbacks, and `JSONLSessionService`.
  - `kaiscore/cmd/kais-cli`: Standalone headless CLI (`kais health --format table|json|md`, `kais upgrade-check`, `kais diagnose <kind/name> -n <ns>`, `kais ask "<query>"`, `kais models --check`).
- **Exit Gate**: Multi-version `kind` matrix (`N-1`, `N`) + 3-provider ADK mock-HTTP contract tests (`gemini`/`anthropic`/`openai-compat`) + offline fallback tests pass; standalone CLI compiles `<35 MB` with zero `k9s`/`tview`/`charmbracelet` imports.

### Phase 2 — Generative Bubble Tea TUI (`cmd/kais-tui`, Path D Locked) + `k9s` Keymap (Weeks 7–9)
- **Deliverables** *(wired to `kaiscore/pkg/orchestrator` + `kaiscore/pkg/engine`)*:
  - Bubble Tea v2 + Lipgloss + Glamour TUI shell with `k9s`-compatible keybindings (`j`/`k`, `Enter`, `:po`, `l`, `d`, `y`, `Esc` pop view stack, `Ctrl-V` inspect `SafeProjection` payload, `Ctrl-C` cancel stream).
  - Typed `ViewSpec` renderer supporting `DynamicTableView`, `PerformanceCanvasView`, `TopologyGraphView`, `LogAnomalyView`, and `DiffConfirmationView`.
  - Live conversational canvas swapping (e.g. `"analyze payment-api performance"` transforms the viewport from CPU/Mem to `PerformanceCanvasView` backed by `pkg/signals`) + `[1..4]` hotkey next-step guidance chips.
- **Exit Gate**: Zero keybinding collisions; multi-line paste over SSH verified; `go test -race ./...` green.

### Phase 3 — Proactive System-1 Async Enrichment & 4 Built-In SRE Cockpits (`:dash`) (Weeks 10–12)
- **Deliverables**:
  - Non-blocking System-1 anomaly & chip enrichment layered onto Tier-0 shortcut views (`:po`, `:deploy`, `:nodes`) with zero navigation stall.
  - 4 built-in `ViewSpec` SRE cockpits (`:dash sre`, `:dash compute`, `:dash topo`, `:dash net`) driven by `pkg/signals`, `pkg/health`, and `pkg/graph`.
- **Exit Gate**: 200-node / 5,000-pod load fixture (`<100ms` UI draw, `<250 MB` informer RSS, zero races).

### Phase 4 — HITL Dry-Run Remediation, `kais undo` & Optional ADK `mcptoolset` (Weeks 13–14)
- **Deliverables**:
  - ADK `RequireConfirmation` + ~80-LOC `hitl_bridge.go` rendering `DiffConfirmationView` (Server-Side `DryRunAll` + PDB check) -> explicit confirm -> apply -> 60s readiness watch + `0 ms` Tier-0 `kais undo <audit-id>`.
  - Optional ADK `tool/mcptoolset` connecting external Prometheus, Loki, Tempo, ArgoCD, and PagerDuty MCP servers (forced read-only & redacted via `BeforeTool`/`AfterTool` callbacks).
- **Exit Gate**: Dry-run diff accuracy tests, `observe` hard-block tests, `audit.jsonl` rollback round-trip, and mock MCP server tests pass.

### Phase 5 — Private Remote Transport, Native Exec/Debug & Auto-Reconnect PF (Weeks 15–16)
- **Deliverables**:
  - `pkg/remote`: SSH `ProxyJump`/SOCKS5 dialer in `rest.Config.Dial`, cloud tunnel hooks (GCP IAP, AWS SSM, Tailscale).
  - Native in-process `remotecommand` exec/attach (`SPDYOverWebSocket` + SPDY fallback; zero `kubectl` binary) + `v1.EphemeralContainer` debugger (`Shift-B` / `kais debug`) with private image mirror config.
  - Workload-aware auto-reconnecting port-forward manager surviving pod restarts.
- **Exit Gate**: Verified over real SSH jump-host container + distroless crashing pod ephemeral debug + pod-kill PF recovery test.

---

## 7. Immediate Next Steps (Sprint 1 — Phase 0 Execution)

1. Approve Milestone 001 `draft` spec & plan (`2026-11-30-phase0-kaiscore-foundation-*`).
2. Commit `docs/adr/001-kaiscore-architecture.md` locking v3.0 (Centralized S1/S2 Orchestrator, `ViewSpec` Bubble Tea Path D, K8s-native `pkg/signals`, encapsulated `adk/v2`, 3-rule `depguard`).
3. Initialize `go.work`, `kaiscore/go.mod`, and `.golangci.yml` `depguard` rules.
4. Build `kaiscore/pkg/engine` pure domain types (`PolicyMode`, `RedactionMode`, `RoutingTier`, `ViewKind`, `ActionChip`, `ResourceRef`, `ModelProfile`) + AST `firewall_test.go`.
5. Build `kaiscore/pkg/config` (`kais.yaml v1alpha1` with System 1 / System 2 profiles, `--airgapped`, and read-only `k9s` fallback).
