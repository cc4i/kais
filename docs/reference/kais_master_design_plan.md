# `kais` Master Architecture & Implementation Plan (v2.1 — Decoupled `kaiscore` + Encapsulated `ADK-Go v2`)

> [!IMPORTANT]
> **Revision v2.1**: Supersedes v2.0 and v1 (`kais_architecture_and_roadmap_report.md`).
> Incorporates all 9 `/grill-me` decisions, resolves all 7 adversarial audit defects, adopts **`google.golang.org/adk/v2` (`adk-go`) strictly encapsulated inside `kaiscore/pkg/agent/`** (native `skilltoolset` `SKILL.md` runbooks, `mcptoolset`, `RequireConfirmation` HITL, lifecycle safety callbacks, pluggable `session.Service`/`memory.Service`, and future `AgentTool`/`ParallelAgent` expansion), aligns with the interactive TUI prototype (`kais_tui_mockup.html`), and defines Day-2 Kubernetes, `client-go`, and ADK upgrade resilience.

---

## 1. Defect Resolution & Decision Traceability Matrix

| Source | Issue / Locked Decision | Resolution in This Design (v2.1) |
|---|---|---|
| **Audit Defect #1** | v1 report retained cut features (`kaisd`, `:dash fleet`, `kais mcp` server, `kais share`, SQLite) | Explicitly removed from v1 scope; local JSONL persistence under `XDG_STATE_HOME/kais/` via `JSONLSessionService` + `audit.jsonl` (§3.4, §3.6, §6) |
| **Audit Defect #2** | Phase-ordering bug: Phase 1 promised `kais health`, `get_health_findings`, and `get_blast_radius` while `health`/`graph` sat in Phase 3 | Tier-1 `health` (13 analyzers) + `graph` (`BlastRadiusGraph`) sit in **Phase 1** ahead of the ADK agent & CLI (§3.2, §6) |
| **Audit Defect #3** | Cold-start CLI trap: `watch.Factory` downloads full namespaces on one-shot CLI; `dao.Resource.List` uses `wait=false` | Dual **`ClusterReader`** (`DirectReader` for fast CLI + bounded LRU `InformerReader` for live TUI) (§3.1) |
| **Audit Defect #4** | `derailed/tview v0.8.5` traps: out-of-order `QueueUpdateDraw`, focus stealing, dropped `EventPaste` over SSH, byte-slice UTF-8 wrap | `FocusCoordinator`, single-actor full-frame drawer renderer, ~15-line `go.mod replace` patch on `derailed/tview` (Path C), and swappable Bubble Tea option (Path D) (§4) |
| **Audit Defect #5** | Hand-rolling 4 SSE streaming/tool wire protocols in Phase 1 risks schedule slip | Delegated to **`google.golang.org/adk/v2` `model.LLM`** (`model/gemini`, `model/anthropicmodel`, `model/openaimodel` covering OpenAI/OpenRouter/Azure/LiteLLM/vLLM/LM Studio/Ollama `/v1`) with multi-provider CI contract tests (§3.4) |
| **Audit Defect #6** | Adding `dao.NewAccessor` alone leaves `k9s` globals (`MetaAccess`, `MetricsDial`, `ImgScanner`, `MxRecorder`) coupled | **Zero imports** from `github.com/derailed/k9s/internal/**` inside `kaiscore`; enforced by `.golangci.yml` `depguard` (§2.3) |
| **Audit Defect #7** | Regex + key-name scrubbing leaves gaps in arbitrary `ConfigMap` YAML, base64 args, and CRDs | Default **`SafeProjection` allowlist** (`metadata`, `status`, `conditions`, `events`, non-secret `spec` skeleton) enforced in ADK `BeforeModelCallbacks` / `AfterToolCallbacks` + `Ctrl-V` payload inspector (§3.3, §3.4) |
| **AI Harness Decision** | Adopt `google.golang.org/adk/v2` for rapid expansion (tools, `SKILL.md` skills, MCP, sessions, memory, multi-agent) without framework lock-in | Strictly encapsulated inside `kaiscore/pkg/agent/` behind `kaiscore/pkg/engine.Engine` with `depguard` firewall + ~120-LOC `JSONLSessionService` + ~80-LOC TUI `RequireConfirmation` bridge (§2.3, §3.4, §5.7) |
| **`/grill-me` #1–#9** | Overlay config coexistence, multi-provider Phase 1, `observe` default, Phase 1→5 order, 4 core dashboards, SSH/native-debug remote scope, MCP Client + Skills, JSONL store, `tview` keymap | Fully embedded across §2–§6 |

---

## 2. System Architecture & Module Topology

### 2.1 High-Level Layered Architecture

```mermaid
flowchart TB
    subgraph SHELLS["Pluggable Presentation Shells (Zero Business Logic, Zero ADK/k8s.io Imports)"]
        CLI["Headless CLI (Phase 1)<br/>kais health | diagnose | ask | upgrade-check | undo"]
        PATHC["Path C: Thin k9s TUI Shell<br/>100% k9s Parity + AI Drawer + :dash + Patched tview"]
        PATHD["Path D: Clean-Sheet Bubble Tea TUI<br/>k9s-Inspired Core + Native Markdown/Paste (~35MB)"]
    end

    subgraph CONTRACT["Engine Boundary (kaiscore/pkg/engine — Pure Domain Types Only)"]
        ENG["Engine Facade: StreamChat() | ResumeApproval() | RunHealth() | BuildGraph() | SnapshotDash() | Undo()"]
    end

    subgraph AGENTBOX["Encapsulated ADK-Go v2 Harness (ONLY package importing adk/v2 & genai)"]
        ADK["pkg/agent (adk/v2 llmagent + runner.Runner + AgentTool/ParallelAgent)"]
        MODELS["model.LLM (gemini | anthropicmodel | openaimodel: OpenAI/vLLM/Ollama/OpenRouter)"]
        SKILLS["tool/skilltoolset (SKILL.md SRE Runbooks: L1 ~100 tok -> L2 on-demand)"]
        MCP["tool/mcptoolset (Phase 4 MCP Client: Prometheus, Loki, ArgoCD, PagerDuty)"]
        HOOKS["Callbacks + HITL Bridge (BeforeModel / BeforeTool / AfterTool + RequireConfirmation)"]
        SESS["JSONLSessionService (adk session.Service -> XDG_STATE_HOME/kais) + future memory.Service"]
    end

    subgraph PURE["Pure-Go SRE & Safety Core (Zero ADK, Zero k9s, Zero k8s.io Imports)"]
        REDACT["pkg/redact (SafeProjection Allowlist + Structural Scrub + Log Regex)"]
        POLICY["pkg/policy (observe / propose+DryRun / auto-safe + CanI + audit.jsonl + Undo)"]
        HEALTH["pkg/health (13 RBAC-Isolated Analyzers incl. Upgrade-Check + Incident Correlator)"]
        GRAPH["pkg/graph (Top-Down + Bottom-Up Blast-Radius DAG)"]
        CFG["pkg/config (kais.yaml apiVersion: kais.io/v1alpha1 + k9s fallback)"]
    end

    subgraph K8S["Isolated Kubernetes & Remote Adapter (ONLY packages importing k8s.io/*)"]
        READER["pkg/k8s ClusterReader Interface"]
        DIRECT["DirectReader (Fast CLI: GET/LIST + FieldSelector + Limit=500)"]
        INF["InformerReader (Live TUI: Bounded LRU Namespace Pool + managedFields strip)"]
        DISC["DiscoveryRegistry (Dynamic PreferredGVR Fallback Chains + ServerCapabilities)"]
        REM["pkg/remote (SSH ProxyJump/SOCKS5, IAP/SSM/Tailscale, remotecommand, EphemeralDebug, Auto-PF)"]
    end

    CLI --> ENG
    PATHC --> ENG
    PATHD --> ENG
    ENG --> ADK
    ENG --> HEALTH
    ENG --> GRAPH
    ENG --> POLICY
    ADK --> MODELS
    ADK --> SKILLS
    ADK --> MCP
    ADK --> HOOKS
    ADK --> SESS
    HOOKS --> REDACT
    HOOKS --> POLICY
    ADK --> HEALTH
    ADK --> GRAPH
    HEALTH --> READER
    GRAPH --> READER
    POLICY --> READER
    REDACT --> READER
    READER --> DIRECT
    READER --> INF
    READER --> DISC
    DIRECT --> REM
    INF --> REM
```

### 2.2 Repository & Go Workspace (`go.work`) Layout

Isolate `kaiscore` as its **own Go module** inside the repository joined via `go.work`:
- `kaiscore` compiles standalone in `<2s` into a ~30–35 MB headless CLI binary (`kais-cli`) with zero `anchore/grype`, `anchore/syft`, `tview`, or `k9s` dependencies.
- **Path C** (`k9s` root module) requires `kaiscore` via a local `replace` in `go.mod#L1-L45`, keeping `github.com/derailed/k9s` internally (avoiding 435-file import churn!) while linking `kaiscore` cleanly into the `kais` binary.
- **Path D** (Bubble Tea shell) mounts `kaiscore` in a sibling `cmd/kais-tui/` module with zero dependency on `k9s` or `tview`.

```text
<repo-root>/
├── go.work                          # Workspace joining "." (k9s shell) and "./kaiscore"
├── go.mod                           # Upstream k9s module (+ require kaiscore & replace derailed/tview if Path C)
├── docs/adr/
│   └── 001-kaiscore-architecture.md # Locked architecture, ADK encapsulation & rebase policy
├── kaiscore/                        # STANDALONE ZERO-K9S-DEPENDENCY MODULE
│   ├── go.mod                       # module github.com/cc4i/kais/kaiscore (adk/v2, client-go, helm, ssh)
│   ├── cmd/kais-cli/main.go         # Standalone lightweight headless CLI (~35 MB, zero grype/tview)
│   ├── skills/                      # Built-in SRE SKILL.md bundles (oomkill, crashloop, pending-pvc, upgrade, netpol)
│   └── pkg/
│       ├── engine/                  # Public Engine facade + pure domain types (zero k8s.io/*, zero adk/* leak)
│       ├── config/                  # kais.yaml (apiVersion: kais.io/v1alpha1), JSON schema, k9s fallback loader
│       ├── k8s/                     # ONLY K8s data package importing k8s.io/* (ClusterReader, Direct, Informer, Discovery)
│       ├── remote/                  # SSH ProxyJump/SOCKS5 dialer, IAP/SSM hooks, remotecommand, EphemeralDebug, Auto-PF
│       ├── health/                  # 13 Tier-1 deterministic analyzers + IncidentCorrelator + Upgrade-Check
│       ├── graph/                   # Blast-Radius DAG (Ingress->Svc->EPS->Workload->Pod->Node/PVC/Secret/SA/HPA/PDB)
│       ├── redact/                  # SafeProjection allowlist + Secret/Helm/ConfigMap/Log scrubbers
│       ├── policy/                  # observe / propose (DryRunAll) / auto-safe gate + CanI + audit.jsonl + Undo
│       └── agent/                   # ONLY package importing google.golang.org/adk/v2 & google.golang.org/genai
│           ├── runtime.go           # ADK llmagent + runner.Runner orchestration + Turn-0 deterministic context injection
│           ├── models.go            # ADK model.LLM registry (gemini, anthropicmodel, openaimodel, fallback router)
│           ├── tools.go             # ADK functiontool wrappers over ClusterReader/Health/Graph/Policy (RequireConfirmation)
│           ├── skills.go            # ADK tool/skilltoolset loader (built-in + KAIS_CONFIG_DIR/skills/*/SKILL.md)
│           ├── mcp.go               # Phase 4 ADK tool/mcptoolset loader (Prometheus, Loki, ArgoCD, PagerDuty)
│           ├── callbacks.go         # BeforeModel (SafeProjection, Ctrl-V capture, budget), BeforeTool/AfterTool (policy, redact, audit)
│           ├── hitl_bridge.go       # ~80-LOC TUI/CLI Confirmation Bridge mapping ADK pause events <-> Dry-Run modal
│           └── session_jsonl.go     # ~120-LOC local ADK session.Service persisted as redacted JSONL under XDG_STATE_HOME/kais/
└── internal/kaisglue/               # (Path C ONLY: <500 LOC glue connecting k9s view.App to kaiscore/pkg/engine)
    ├── bridge.go                    # Lifecycle wiring (Init/ContextSwitch/BailOut)
    ├── focus.go                     # FocusCoordinator + IsInputFocused() guard
    ├── ai_drawer.go                 # Single-actor streaming Markdown drawer + custom ChatInput + Dry-Run/Ctrl-V modals
    ├── ai_extender.go               # Universal ResourceViewer extender (Shift-I / Shift-E)
    └── dash_*.go                    # 4 Core Dashboards (:dash sre, compute, topo, net) + 4 shared Box widgets
```

### 2.3 Three-Rule Architectural Firewall (Enforced by `.golangci.yml` `depguard`)

Add three strict `depguard` rules to `.golangci.yml#L79-L91`:
1. **Rule 1 (`kaiscore` isolation)**: No file under `kaiscore/**` may import `github.com/derailed/k9s/...`, `github.com/derailed/tview`, `github.com/derailed/tcell`, or `github.com/charmbracelet/...`.
2. **Rule 2 (`k8s.io/*` boundary)**: Inside `kaiscore/pkg/**`, only `pkg/k8s` and `pkg/remote` may import `k8s.io/api/...` or `k8s.io/client-go/...`. All other packages consume version-neutral domain structs (`engine.PodSnapshot`, `engine.NodeSnapshot`, `engine.ResourceDoc`, `engine.EventGroup`).
3. **Rule 3 (`adk/v2` & `genai` boundary)**: Inside the entire repository, **only `kaiscore/pkg/agent/**`** may import `google.golang.org/adk/...` or `google.golang.org/genai/...`. Zero ADK or Gemini wire types may leak into `pkg/engine`, `pkg/health`, `pkg/graph`, `pkg/redact`, `pkg/policy`, CLI, or TUI shells. Swapping or upgrading ADK stays a 1-package blast radius.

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
- **`InformerReader` (Live TUI & Dashboards)**: Context-scoped **LRU-bounded** `DynamicSharedInformerFactory` pool (`maxNamespaces: 8`, closing idle namespace stopChans to fix upstream `internal/watch/factory.go#L285-L307`'s unbounded namespace accumulation) with an informer `SetTransform` stripping `managedFields` pre-cache (cutting RAM 40–60%). Always checks `HasSynced()` with 500ms wait + `DirectReader` fallback (fixing `dao.Resource.List`'s `wait=false` bug in `internal/dao/resource.go#L30-L39`).
- **`DiscoveryRegistry` & `ServerCapabilities`**: Uses `CachedDiscoveryInterface` + `DeferredDiscoveryRESTMapper`, exposes `PreferredGVR(candidates...)` for multi-version APIs, and caches `ServerVersion` + feature probes (`EphemeralContainers`, `EndpointSlices`, `SPDYOverWebSocket`, `ServerSideDryRun`, `MetricsServer`, `GatewayAPI`, `ArgoCD`, `Flux`, `CertManager`).
- **Context-Scoped Metrics Ring Buffer**: Replaces `internal/dao/recorder.go#L60` (`#L230-L263`) with a 60-sample/1h ring buffer auto-reset on context switch, batched `FetchPodsMetricsMap` (zero N+1 calls), and true Node/Quota allocatable denominators (fixing the 100% namespace sparkline bug).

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

### 3.4 `pkg/agent`: Encapsulated `google.golang.org/adk/v2` Runtime

All AI agent orchestration, model adapters, skills, MCP, sessions, and HITL live inside `kaiscore/pkg/agent/` using `google.golang.org/adk/v2`:

| Component in `pkg/agent/` | ADK-Go v2 Primitive Used | `kaiscore` Implementation Details |
|---|---|---|
| **Core Loop (`runtime.go`)** | `llmagent.New` + `runner.Runner` | Injects Turn-0 deterministic Tier-1 health + `BlastRadiusGraph` into session state before LLM Call 1; `context.Context` cancels active streams immediately on `Ctrl-C`. Future specialist agents (`NetworkAgent`, `UpgradeAgent`) attach via **`AgentTool`** or **`ParallelAgent`** (never raw `SubAgents` handoff, preserving root context). |
| **Model-Agnostic Layer (`models.go`)** | `model.LLM` (`model/gemini`, `model/anthropicmodel`, `model/openaimodel`) | Zero hardcoded model IDs; `kais.yaml` maps profiles (`fast` e.g. `gemini-3.8-flash`, `deep` e.g. `claude-sonnet-5`, `local` e.g. Ollama `gemma-4-26b-a4b-it`) to ADK `model.LLM` instances. Wraps `model.LLM` with a thin fallback decorator (switching to `fallbackProfile` on 404/429/529) and `ListModels()` verification. |
| **Tools (`tools.go`)** | `tool/functiontool` | Strongly-typed Go tools backed by `ClusterReader`, `health`, `graph`, and `policy`. Mutating tools declare `RequireConfirmation: true` + dynamic `ConfirmationProvider` wired to `PolicyGate`. |
| **SRE Skills & Runbooks (`skills.go`)** | `tool/skilltoolset` | Loads standard **`SKILL.md`** SRE playbooks from embedded defaults (`kaiscore/skills/`) and user/org directories (`KAIS_CONFIG_DIR/skills/`). Uses native L1 (~100-token metadata) → L2 on-demand progressive disclosure so runbooks never bloat context. |
| **MCP Client (`mcp.go`, Phase 4)** | `tool/mcptoolset` (on `modelcontextprotocol/go-sdk`) | Connects `stdio` or HTTP/SSE MCP servers (Prometheus, Loki, Tempo, ArgoCD, PagerDuty, GitHub) declared in `kais.yaml`, forced read-only by default via `BeforeToolCallbacks`. |
| **Safety & Audit Callbacks (`callbacks.go`)** | `BeforeModelCallbacks`, `BeforeToolCallbacks`, `AfterToolCallbacks` | • `BeforeModel`: enforces token/cost budget, asserts zero unredacted secret patterns, stores exact outbound payload snapshot for TUI `Ctrl-V` inspector.<br>• `BeforeTool`: enforces `observe` ReadOnly hard-block + `CanI` pre-check.<br>• `AfterTool`: runs mandatory `redact.Scrub()` on every tool & MCP response and appends to `audit.jsonl`. |
| **TUI/CLI HITL Bridge (`hitl_bridge.go`)** | ADK Confirmation Event + `runner.Run()` Resume | ~80-LOC adapter catching ADK's confirmation pause event, computing `ClusterReader.DryRunPatch` + PDB blast-radius check, emitting `ApprovalRequiredEvent` to the TUI modal (or CLI `[y/N]` prompt), and resuming `runner.Run()` with the same `SessionID` upon user decision. |
| **Local Sessions & Future Memory (`session_jsonl.go`)** | `session.Service` (+ future `memory.Service`) | ~120-LOC `JSONLSessionService` persisting strictly redacted ADK events per `(cluster, context, sessionID)` under `XDG_STATE_HOME/kais/sessions/` (zero external DB). Leaves `memory.Service` cleanly pluggable for post-v1 cross-incident episodic memory. |

### 3.5 `pkg/remote`: Private Cluster Tunneling, Native Exec/Debug & Auto-Reconnect PF (Phase 5)
- **SSH `ProxyJump` / SOCKS5 Dialer**: Injects a custom `DialContext` into `rest.Config.Dial` via `golang.org/x/crypto/ssh` (`go.mod#L389`), reading `~/.ssh/config` jump hosts and SSH agent per context in `kais.yaml`.
- **Cloud Tunnel Hooks**: Declarative per-context tunnel commands (GCP IAP, AWS SSM, Azure Bastion, Tailscale) with readiness probes and clean teardown.
- **Native In-Process Exec & Ephemeral Debug**: Uses `k8s.io/client-go/tools/remotecommand` (`SPDYOverWebSocket` >=1.31 with SPDY fallback) over the tunneled `rest.Config` — zero local `kubectl` binary required — plus native `v1.EphemeralContainer` debugging (`Shift-B` / `kais debug`) with configurable private registry `debugPodImage`.
- **Auto-Reconnecting Workload Port-Forwards**: Resolves Deployment/StatefulSet/Service selectors to Ready pods and auto-reconnects after pod restarts/rollouts (replacing delete-on-failure in `internal/watch/factory.go#L346-L372`).

### 3.6 `pkg/config`: `kais.yaml` & Coexistence
- `KAIS_CONFIG_DIR/kais.yaml` (default `XDG_CONFIG_HOME/kais/kais.yaml`), `apiVersion: kais.io/v1alpha1`, Draft-07 JSON schema validated, hot-reloaded via `fsnotify`.
- Leaves vanilla `k9s` `config.yaml` untouched (`internal/config/json/schemas/k9s.json#L5-L8` `additionalProperties: false`) and reads `~/.config/k9s/{skins,plugins,aliases,views,jumps}` as read-only fallback.

---

## 4. Pluggable UI Shell Layer (Aligned with Interactive Mockup `kais_tui_mockup.html`)

Both UI shells render the identical 5 core views validated in `kais_tui_mockup.html` (`:po` Pods + AI Drawer, `:dash sre`, `:dash compute` Pod-per-Node/GPU, `:dash topo` Top-Down/Bottom-Up Blast-Radius, `:dash net` Traffic + Static `NetworkPolicy` Reachability) plus the Server-Side Dry-Run confirmation modal and `Ctrl-V` `SafeProjection` payload inspector.

### 4.1 Path C — Thin `k9s` Overlay Shell (100% `k9s` Feature Parity)
- **Upstream Touchpoint Budget**: `<500 LOC` in `internal/kaisglue/` and **14 tracked upstream files** (hard caps: `<= 10` upstream `.go` files and `<= 15` total tracked upstream files; `<100` Go diff lines):
  - **6 UI/CLI hook `.go` files**:
    1. `cmd/root.go#L71`: Register `kais` subcommands (`ask`, `diagnose`, `health`, `upgrade-check`, `undo`, `debug`).
    2. `internal/view/app.go#L95-L144` (`Init`), `internal/view/app.go#L166-L183` (`layout`), `internal/view/app.go#L246-L252` (`keyboard`), `internal/view/app.go#L460-L546` (`switchContext` / `BailOut`): Wrap `a.Content` in `a.Workspace` (`Flex`) at `main` slot `1`; add `IsInputFocused()` + `Ctrl-C` stream-cancel check in `App.keyboard`; wire `kaiscore` lifecycle on `Init`, `switchContext`, and `BailOut`.
    3. `internal/view/command.go#L270-L350` (`specialCmd` / `componentFor`): Route `:ai`, `:dash`, `:model` in `specialCmd`; wrap `NewAIExtender(view)` in `componentFor`.
    4. `internal/view/log.go#L248-L273` (`bindKeys`) & `internal/view/live_view.go#L145-L169` (`bindKeys`): Bind `Shift-I` (Diagnose) + coordinate fullscreen toggle with open drawer; `internal/view/xray.go#L140-L146` (`bindKeys`): Bind `Shift-I` (Diagnose).
  - **3 Phase 0 base bug-fix `.go` files**: `internal/view/rs.go#L36-L40` (ReadOnly guard on `Ctrl-L` Rollback), `internal/model/tree.go#L292-L307` (XRay worker-pool mutex), `internal/xray/pod.go#L98-L102` (`EphemeralContainers` loop index bug).
  - **5 tracked upstream build/lint/packaging config files**: `go.mod`, `.golangci.yml`, `Makefile`, `.goreleaser.yml`, `Dockerfile`.
- **4 `derailed/tview v0.8.5` Hardening Fixes**:
  1. `FocusCoordinator` mediating `BufferActive` and `PageStack` focus transitions.
  2. Single-actor idempotent drawer renderer (40ms coalesced buffer + `mattn/go-runewidth` pre-wrap with `SetWrap(false)` + `tview.Escape()` before tags).
  3. ~15-LOC `go.mod replace` patch on `derailed/tview v0.8.5` enabling `screen.EnablePaste()` and routing `*tcell.EventPaste` to the focused primitive (clean multi-line paste over SSH).
  4. Zero-conflict keymap: `Ctrl-T` (AI Drawer), `Shift-I` (Diagnose), `Shift-E` (Explain), `Shift-D` (SRE Dashboard), `Shift-B` (Ephemeral Debug), `Ctrl-V` (Inspect Redacted Payload).

### 4.2 Path D — Clean-Sheet Bubble Tea TUI Shell ("k9s-Inspired", Zero Legacy Debt)
- Built in `cmd/kais-tui/` using Bubble Tea v2 + Lipgloss + Glamour directly over `kaiscore/pkg/engine`.
- **Gains**: Native `textarea`, native bracketed paste, true Markdown, Elm-architecture layout (zero focus wars / `QueueUpdateDraw` races), ~35 MB binary, zero upstream `k9s` rebase burden.
- **Trade-Off**: Drops legacy `k9s` skins, `plugins.yaml`, Grype/Syft scanner, `hey` benchmarks, `views.yaml`/`jumps.yaml`, and niche renderers; implements core ~75% everyday SRE views + AI Drawer + 4 Dashboards.

### 4.3 Zero-Regret Decision Gate (3-Day Spike at End of Phase 1)
Build **Phase 0 + Phase 1 (`kaiscore` + ADK-Go harness + Headless CLI)** first. Then execute a 3-day spike comparing Path C (patched `derailed/tview` over real SSH/tmux) vs Path D (Bubble Tea prototype) before committing Phase 2 UI effort—zero engine code is ever thrown away.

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
- Under Path C, align `kaiscore/go.mod` `k8s.io/*` minor versions with root `go.mod` so Go MVS resolves one unified graph.
- CI runs `pkg/k8s` + `pkg/health` integration suites against a 3-version `kind` / `envtest` matrix (`K8s N-2`, `N-1`, `N`) on every `client-go` bump.

### 5.3 Upstream `derailed/k9s` Rebasing (Path C)
- Weekly automated CI rebase check (`git merge-tree`) against `upstream/master`.
- Upstream edits strictly capped at `<= 10` `.go` files (currently **9**: **6** UI/CLI hooks + **3** Phase 0 base bug fixes) and `<= 15` total tracked upstream files (currently **14**: **9** `.go` files + **5** build/lint/packaging files `go.mod`, `.golangci.yml`, `Makefile`, `.goreleaser.yml`, `Dockerfile`), with `<100` Go diff lines (`internal/kaisglue/` holds all UI logic).

### 5.4 Large Clusters (1,000+ Nodes / 50,000+ Pods) & RBAC-Restricted Users
- `InformerReader` enforces LRU namespace eviction (`maxNamespaces: 8`) and strips `managedFields` via `SetTransform` pre-cache (40–60% lower RSS).
- `DirectReader` enforces `Limit: 500` pagination, `FieldSelector` pushdown, and `QPS=30`/`Burst=60`.
- Per-analyzer & per-tool `CanI` (5m cache) degrades cleanly on `403` without breaking adjacent panels.

### 5.5 LLM Deprecation, Cost Caps & Air-Gapped Mode (`--airgapped`)
- Zero hardcoded model slugs; `kais.yaml` profiles (`fast`/`deep`/`local`) support `fallbackProfile` on 404/429/529 and `kais models --check`.
- `--airgapped` (or `airgapped: true`) blocks non-localhost/non-VPC LLM endpoints, sets `SkipLatestRevCheck = true`, disables Grype DB auto-update, uses private `debugPodImage` mirrors, and runs 100% locally via Ollama/vLLM + embedded `SKILL.md` runbooks.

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
    P0["Phase 0 (Wk 1-2)<br/>go.work, 3-Rule Firewall, Base Pre-Fixes"] --> P1["Phase 1 (Wk 3-6)<br/>kaiscore + Health/Graph + ADK-Go + Skills + CLI"]
    P1 --> GATE{"3-Day TUI Spike<br/>Path C vs Path D"}
    GATE --> P2["Phase 2 (Wk 7-9)<br/>Split-Pane AI Copilot Drawer + Extender"]
    P2 --> P3["Phase 3 (Wk 10-12)<br/>4 Core Native-K8s Dashboards (:dash)"]
    P3 --> P4["Phase 4 (Wk 13-14)<br/>HITL Dry-Run, Undo & ADK mcptoolset"]
    P4 --> P5["Phase 5 (Wk 15-16)<br/>SSH/Cloud Tunneling, Native Exec/Debug & Auto-PF"]
```

### Phase 0 — Module Workspace, 3-Rule Firewall & Base Pre-Fixes (Weeks 1–2)
- **Deliverables**:
  - `docs/adr/001-kaiscore-architecture.md` + `go.work` + standalone `kaiscore/go.mod`.
  - `.golangci.yml` 3-rule `depguard` firewall (zero `k9s` in `kaiscore`; `k8s.io/*` only in `pkg/{k8s,remote}`; `adk/v2` + `genai` only in `pkg/agent`).
  - `kaiscore/pkg/config`: `kais.yaml` (`apiVersion: kais.io/v1alpha1`), Draft-07 schema, `KAIS_CONFIG_DIR` + `~/.config/k9s/` fallback, `--airgapped`.
  - Rebrand build targets (`Makefile`, `.goreleaser.yml`, `Dockerfile`, Apache-2.0 notices) + 3 base-repo pre-fixes (`internal/view/rs.go#L36-L40` ReadOnly check, `internal/model/tree.go#L292-L307` XRay mutex, `internal/xray/pod.go#L98-L102` `EphemeralContainers` index).
- **Exit Gate**: `go test -race ./...` + `cd kaiscore && go test -race ./...` + `golangci-lint run` exit `0`.

### Phase 1 — Standalone `kaiscore`, Tier-1 Health/Graph, Encapsulated `ADK-Go v2` + `SKILL.md` & Headless CLI (Weeks 3–6)
- **Deliverables**:
  - `pkg/k8s`: `ClusterReader` (`DirectReader` + LRU `InformerReader` with `managedFields` strip + `DiscoveryRegistry` version fallback chains + context-scoped `MetricsRing`).
  - `pkg/redact` + `pkg/policy`: `SafeProjection` allowlist, structural Secret/Helm/ConfigMap/log redactors + 50-vector adversarial leak suite, `observe` default `PolicyGate`, `audit.jsonl`.
  - `pkg/health` + `pkg/graph`: All 13 RBAC/API-isolated deterministic analyzers (incl. `k8s_upgrade_readiness`), `BlastRadiusGraph`, `IncidentCorrelator`.
  - `pkg/agent` (ADK-Go v2): `llmagent` + `runner.Runner`, `model.LLM` adapters (`gemini`, `anthropicmodel`, `openaimodel`/Ollama) + fallback router, `functiontool` K8s toolset, **`tool/skilltoolset`** with 5 embedded SRE `SKILL.md` packs (`oomkill`, `crashloop`, `pending-pvc`, `netpol-debug`, `k8s-upgrade-preflight`) + user `KAIS_CONFIG_DIR/skills/`, `BeforeModel`/`BeforeTool`/`AfterTool` safety/redaction/budget callbacks, and ~120-LOC `JSONLSessionService`.
  - `kaiscore/cmd/kais-cli`: Standalone headless CLI (`kais health --format table|json|md`, `kais upgrade-check`, `kais diagnose <kind/name> -n <ns>`, `kais ask "<query>"`, `kais models --check`).
- **Exit Gate**: Multi-version `kind` matrix (`N-1`, `N`) + 3-provider ADK mock-HTTP contract tests (`gemini`/`anthropic`/`openai-compat`) pass; standalone CLI compiles `<35 MB` with zero `k9s`/`tview` imports.

### Decision Gate (3 Days at End of Phase 1) — Path C vs Path D Spike
- Benchmark Path C (patched `derailed/tview` `EventPaste` + `FocusCoordinator` + `a.Workspace` over real SSH/tmux) vs Path D (Bubble Tea prototype) and lock the UI shell before Phase 2.

### Phase 2 — Native Split-Pane AI Copilot Drawer & Context Hooks (Weeks 7–9)
- **Deliverables** *(wired to `kaiscore/pkg/engine`)*:
  - Toggleable split-pane AI Copilot Drawer (`Ctrl-T`), single-actor 40ms streaming Markdown (`runewidth` pre-wrap), interactive action chips (`[Jump]`, `[Prev Logs]`, `[Copy OSC52]`, `[Ctrl-V Redacted Payload]`), custom multi-line `ChatInput`, and `Ctrl-C` stream cancellation.
  - Universal `AIExtender` (`Shift-I` Diagnose, `Shift-E` Explain) across all resource views & CRDs + `Log`/`LiveView`/`Xray` hooks + `:ai`, `:model` commands.
- **Exit Gate**: Zero keybinding collisions; multi-line paste over SSH verified; `go test -race ./...` green.

### Phase 3 — 4 Core Native-K8s SRE Dashboards (Weeks 10–12)
- **Deliverables**:
  - 4 shared widgets (`StackedBar`, `NodeHeatGrid`, `RingSparkLine`, `FlowGraphView`) matching `kais_tui_mockup.html`.
  - `:dash` / `Shift-D` cockpit delivering `:dash sre`, `:dash compute` (AZ Pod-per-Node + CPU/MEM/GPU), `:dash topo` (Top-Down/Bottom-Up Blast-Radius), and `:dash net` (Traffic Path + Static `NetworkPolicy` Reachability Matrix).
- **Exit Gate**: 200-node / 5,000-pod load fixture (`<100ms` UI draw, `<250 MB` informer RSS, zero races).

### Phase 4 — HITL Dry-Run Remediation, `kais undo` & ADK `mcptoolset` (Weeks 13–14)
- **Deliverables**:
  - ADK `RequireConfirmation` + ~80-LOC `hitl_bridge.go` wiring Server-Side Dry-Run (`DryRunAll`) diff + PDB check modal -> explicit confirm -> apply -> 60s readiness watch + `kais undo <audit-id>`.
  - ADK `tool/mcptoolset` connecting external Prometheus, Loki, Tempo, ArgoCD, and PagerDuty MCP servers (forced read-only & redacted via `BeforeTool`/`AfterTool` callbacks) + optional `:dash` telemetry enrichment.
- **Exit Gate**: Dry-run diff accuracy tests, `observe` hard-block tests, `audit.jsonl` rollback round-trip, and mock MCP server tests pass.

### Phase 5 — Private Remote Transport, Native Exec/Debug & Auto-Reconnect PF (Weeks 15–16)
- **Deliverables**:
  - `pkg/remote`: SSH `ProxyJump`/SOCKS5 dialer in `rest.Config.Dial`, cloud tunnel hooks (GCP IAP, AWS SSM, Tailscale).
  - Native in-process `remotecommand` exec/attach (`SPDYOverWebSocket` + SPDY fallback; zero `kubectl` binary) + `v1.EphemeralContainer` debugger (`Shift-B` / `kais debug`) with private image mirror config.
  - Workload-aware auto-reconnecting port-forward manager surviving pod restarts.
- **Exit Gate**: Verified over real SSH jump-host container + distroless crashing pod ephemeral debug + pod-kill PF recovery test.

---

## 7. Immediate Next Steps (Sprint 1 — Phase 0 Execution)

1. Commit `docs/adr/001-kaiscore-architecture.md` locking v2.1 (standalone `kaiscore` + encapsulated `adk-go v2` + 3-rule `depguard`).
2. Initialize `go.work`, `kaiscore/go.mod`, and `.golangci.yml` `depguard` rules.
3. Land the 3 base-repo pre-fixes (`internal/view/rs.go#L36-L40`, `internal/model/tree.go#L292-L307`, `internal/xray/pod.go#L98-L102`) with unit tests.
4. Build `kaiscore/pkg/config` (`kais.yaml` v1alpha1) and `kaiscore/pkg/redact` (`SafeProjection` + 50-vector leak suite).
5. Build `kaiscore/pkg/k8s` (`ClusterReader` + `DirectReader` + `DiscoveryRegistry`) + `kaiscore/pkg/agent` ADK-Go v2 skeleton (`JSONLSessionService` + `skilltoolset` + `callbacks`) and run the first `kais-cli health` + `kais-cli upgrade-check` + `kais-cli diagnose` vertical slice.
