---
slug: phase1-kaiscore-engine-cli
kind: spec
status: draft
---

# Spec: Phase 1 — `kaiscore` Engine, Deep Signals, Centralized S1/S2 Orchestrator & Headless `kais-cli`

**Linked Intent**: [`docs/intent/2026-12-01-phase1-kaiscore-engine-cli-intent.md`](../intent/2026-12-01-phase1-kaiscore-engine-cli-intent.md)  
**Author**: Architect Agent  
**Date**: 2026-12-01  
**Status**: Draft

---

## 1. Overview & Scope

- **Summary**: Implement the complete headless `kaiscore` SRE engine and standalone CLI binary (`kaiscore/cmd/kais-cli`) on top of Phase 0's module workspace, firewall, pure domain types, and `kais.yaml` configuration loader. Phase 1 delivers:
  1. Extended pure-domain snapshots, signal reports, health findings, blast-radius graph types, `ViewSpec`, `WorkspaceState`, and core interfaces in `kaiscore/pkg/engine`.
  2. `SafeProjection` allowlist redaction and 50-vector secret/log scrubbing in `kaiscore/pkg/redact`, paired with 3-tier `PolicyGate`, `audit.jsonl`, and rollback (`Undo`) in `kaiscore/pkg/policy`.
  3. Isolated Kubernetes data access in `kaiscore/pkg/k8s` (`DirectReader`, LRU `InformerReader` with `managedFields` stripping, `DiscoveryRegistry`, and context-scoped `MetricsRing`).
  4. K8s-native deep application performance extraction in `kaiscore/pkg/signals` (CPU CFS throttling, OOM/exit-code velocity, HPA/PDB headroom, probe/Ingress/EndpointSlice health, streaming scrubbed log error rate & `p50`/`p95`/`p99` latency).
  5. Top-down and bottom-up `BlastRadiusGraph` (`kaiscore/pkg/graph`) and 13 RBAC/API-isolated deterministic analyzers plus `IncidentCorrelator` (`kaiscore/pkg/health`).
  6. Centralized `kaiscore/pkg/orchestrator` (single `WorkspaceState` + typed `Action` bus + Tier 0/1/2 cascade) backed by encapsulated `kaiscore/pkg/agent` (`gemini-decision-1` System 1 Decisions API router + offline fallback + `google.golang.org/adk/v2` System 2 runtime + 5 embedded `SKILL.md` runbooks + `BeforeModel`/`BeforeTool`/`AfterTool` callbacks + `JSONLSessionService`).
  7. Standalone `<35 MB` headless CLI (`kaiscore/cmd/kais-cli`) with `health`, `upgrade-check`, `perf`, `diagnose`, `ask`, `models --check`, and `undo`.
- **Target Users**: Kubernetes SREs, Platform Engineers, CI pipelines, and Phase 2–5 `kais` developers.
- **In Scope**: All packages under `kaiscore/pkg/{engine,redact,policy,k8s,signals,graph,health,orchestrator,agent}`, embedded `kaiscore/skills/*/SKILL.md`, `kaiscore/cmd/kais-cli`, offline unit/contract tests (`-race`), OSV dependency scan, `Makefile` `build-cli`, `docs/FEATURE-MAP.md`, and `evals/`.
- **Out of Scope**: Bubble Tea TUI (`cmd/kais-tui`, Milestone 003), `:dash` interactive cockpits (Milestone 004), full interactive TUI HITL modal + external `mcptoolset` connectors (Milestone 005), `pkg/remote` SSH/IAP/exec/debug/PF (Milestone 006), and any changes under `reference/k9s/`.

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: Isolated `pkg/k8s` `ClusterReader`, Discovery & Bounded LRU Informers
**As a** `kais` operator running against both large live clusters and RBAC-restricted namespaces  
**I want** `kaiscore/pkg/k8s` to isolate all `k8s.io/*` imports behind `engine.ClusterReader` with fast cold-start direct reads and bounded LRU informers  
**So that** one-shot CLI scans stay fast, TUI memory remains bounded, and K8s API/RBAC gaps degrade cleanly without crashing.

#### Scenario 1.1: `DirectReader` paginated reads and field selector pushdown
```gherkin
Given a fake Kubernetes cluster with 1,200 Pods across multiple namespaces and Events for Pod "payments-api-7f8b"
When a caller invokes DirectReader.List for Pods with Limit 500 and Events with FieldSelector "involvedObject.name=payments-api-7f8b"
Then DirectReader paginates using Continue tokens until all matching objects are projected into engine.ResourceDoc values
And server-side FieldSelector filters Events without transferring unrelated namespace events
And zero k8s.io/* types are returned outside kaiscore/pkg/k8s
```

#### Scenario 1.2: `InformerReader` LRU namespace eviction and `managedFields` stripping
```gherkin
Given an InformerReader configured with maxNamespaces 2
When the caller watches namespaces "ns-a", "ns-b", and then "ns-c"
Then InformerReader evicts the least-recently-used namespace factory ("ns-a") and closes its stop channel cleanly
And cached objects have metadata.managedFields stripped prior to entering the informer store
And List waits up to 500ms for HasSynced before falling back to DirectReader on timeout
```

#### Scenario 1.3: `DiscoveryRegistry` multi-version preference and RBAC degradation
```gherkin
Given a cluster advertising discovery.k8s.io/v1 EndpointSlices and lacking gateway.networking.k8s.io/v1 HTTPRoutes
When DiscoveryRegistry.PreferredGVR queries EndpointSlice candidates and HTTPRoute candidates
Then EndpointSlice resolves to discovery.k8s.io/v1 with found=true
And HTTPRoute returns found=false without raising a fatal error
And CanI caches SubjectAccessReview results for 5 minutes and returns false cleanly on denied verbs
```

---

### Story 2: `SafeProjection` Allowlist, 50-Vector Redaction & 3-Tier `PolicyGate`
**As a** security-conscious platform engineer  
**I want** every cluster manifest and log stream scrubbed through a default-allowlist `SafeProjection` and every write gated by `PolicyGate`  
**So that** secrets never leave the workstation and accidental mutations cannot occur in default `observe` mode.

#### Scenario 2.1: `SafeProjection` strips sensitive fields by default
```gherkin
Given a Kubernetes Secret, a Pod with literal env values and last-applied-configuration annotation, and a ConfigMap containing credentials
When redact.Project runs in engine.RedactionSafeProjection mode
Then Secret data and stringData values are replaced with byte-length placeholders ("<REDACTED:N bytes>")
And Pod metadata strips managedFields and kubectl.kubernetes.io/last-applied-configuration
And Pod spec retains container image, ports, probes, resources, and env key names ONLY while redacting literal env values
And ConfigMap body values are omitted unless allowDeepContext is explicitly enabled
```

#### Scenario 2.2: 50-vector adversarial leak test suite
```gherkin
Given a 50-vector adversarial fixture covering JWTs, PEM private keys, AWS/GCP/GitHub/Slack tokens, Basic-Auth URLs, base64-encoded Secret data, DSNs, bearer headers, custom regexes, and high-entropy secrets embedded across manifests, Helm releases, and container logs
When redact.ScrubText and redact.Project process all 50 vectors
Then zero raw secret substrings survive in any projected struct, JSON payload, or scrubbed log line
And deterministic placeholder markers preserve structural diagnostics
```

#### Scenario 2.3: `observe` hard-block, `propose` DryRunAll preview & `kais undo` rollback
```gherkin
Given a PolicyGate configured with PolicyObserve for context "prod-gke" and PolicyPropose for context "staging-gke"
When a mutating action (patch deployment replicas) is requested on "prod-gke" or under --readonly
Then PolicyGate rejects the action with a structured policy denial error before any write API call executes
When the same mutating action is approved on "staging-gke"
Then PolicyGate runs Server-Side DryRunAll preview, records preApplyYAML, appliedPatch, resourceVersion, model, and timestamp to audit.jsonl
And invoking Undo(auditID) previews and applies a Server-Side DryRun rollback restoring preApplyYAML
```

---

### Story 3: K8s-Native Deep Application Performance Signals (`pkg/signals`)
**As an** SRE diagnosing slow application responses without Prometheus or APM installed  
**I want** `pkg/signals` to extract real application performance bottlenecks directly from Kubernetes primitives  
**So that** asking "analyze checkout-api performance" surfaces CFS throttling, OOM velocity, HPA/PDB headroom, probe/Ingress failures, and scrubbed log error/latency percentiles rather than plain CPU/Mem.

#### Scenario 3.1: Deep performance extraction beyond CPU/Mem
```gherkin
Given a workload "checkout-api" in namespace "prod" with kubelet/cAdvisor CPU CFS throttle counters (42% throttled periods), 3 OOMKills in 24h (exit code 137), an HPA at 8/8 maxReplicas, a PDB with DisruptionsAllowed 0, failing readiness probes, and container logs containing HTTP 503 entries and "latency_ms=412" lines alongside an inline bearer token
When signals.Collector.AnalyzeWorkload runs for "prod/checkout-api"
Then it returns an engine.AppPerformanceReport with CFSThrottlePct=42.0, OOMCount24h=3, HPASaturationPct=100.0, PDBDisruptionsAllowed=0, ReadinessFailures>0, computed LogErrorRatePerMin, and latency p50/p95/p99 percentiles
And every extracted log sample passes through redact.ScrubText with zero leaked tokens
And missing optional sources (e.g., metrics-server unavailable) mark the source degraded rather than failing the report
```

---

### Story 4: 13 RBAC-Isolated Analyzers, `k8s_upgrade_readiness` & `BlastRadiusGraph`
**As a** cluster administrator running routine health or pre-upgrade audits  
**I want** 13 deterministic analyzers and a blast-radius dependency graph running with zero LLM tokens  
**So that** cascading incidents collapse into clear root causes and missing RBAC or optional CRDs never abort a scan.

#### Scenario 4.1: All 13 analyzers run in bounded pool with RBAC/API isolation
```gherkin
Given a cluster fixture containing OOMKilled pods, a Pending PVC, a DiskPressure Node, a stalled Deployment rollout, a 0-endpoint Service behind an Ingress and deny-all NetworkPolicy, a maxed HPA, a 0-disruption PDB, a >90% ResourceQuota, a TLS Secret expiring in 5 days (with tls.key present), a Warning event storm, a failed helm.sh/release.v1 Secret, a privileged Pod, a Terminating Namespace with finalizers, and a kubelet minor-version skew of 3
And the caller lacks RBAC permission to list ClusterRoleBindings (security_posture optional/required check)
When health.Runner.Run executes all 13 analyzers with concurrency 4
Then every authorized analyzer produces deterministic typed Finding records with zero LLM API calls
And the unauthorized analyzer records Status="skipped-rbac" without failing the remaining 12 analyzers
And tls_cert_expiry parses tls.crt NotAfter locally while never reading or emitting tls.key
And helm_gitops decodes helm.sh/release.v1 status via stdlib without emitting release values
```

#### Scenario 4.2: `BlastRadiusGraph` preserves broken 0-endpoint resources and correlates incidents
```gherkin
Given an Ingress routing to a Service with 0 ready EndpointSlices backed by a Deployment whose Pod references a missing Secret
When graph.Builder.Build constructs the BlastRadiusGraph and health.Correlate runs
Then the DAG retains the broken Service, 0-pod Deployment, and missing Secret reference as explicit edges instead of pruning them
And both TopDown("Ingress/web") and BottomUp("Secret/db-creds") traversals return deterministic affected resource chains
And IncidentCorrelator collapses cascading findings into a unified Incident and computes a 0-100 cluster health score
```

---

### Story 5: Centralized `pkg/orchestrator` + Encapsulated `gemini-decision-1` S1 & `ADK-Go v2` S2
**As a** `kais` user switching seamlessly between shortcuts, `[1..4]` guidance chips, and natural-language queries  
**I want** one centralized orchestrator over a shared `WorkspaceState` powered by System 1 (`gemini-decision-1`) and System 2 (`ADK-Go v2` with `gemini-4-neon`/`gemini-4-hydrogen`/`claude-opus-5-5`)  
**So that** navigation, deep analysis, view selection, and safety guardrails stay 100% consistent online and offline.

#### Scenario 5.1: Tier 0 local fast-path and Tier 1 System 1 calibrated routing
```gherkin
Given a centralized Orchestrator wired to a mock gemini-decision-1 Decisions API server and a fake ClusterReader
When the user dispatches an exact shortcut Action (":po -n prod")
Then Tier 0 executes locally in <5ms with zero AI network calls and emits a DynamicTableView ViewSpec updating WorkspaceState
When the user dispatches a natural-language Action ("analyze checkout-api performance")
Then System 1 sends a single zero-output-token Decisions request over redacted WorkspaceState
And System 1 selects ViewPerformanceCanvas, triggers pkg/signals.AnalyzeWorkload, populates 1-4 validated ActionChip next steps, and escalates to System 2 only when the calibrated escalation probability meets threshold
```

#### Scenario 5.2: Offline and `--airgapped` deterministic fallback
```gherkin
Given kais.yaml with airgapped=true or an unreachable System 1 Decisions endpoint
When the user dispatches an Action ("check cluster health" or "analyze checkout-api performance")
Then DecisionRouter falls back cleanly to a configured local Ollama profile or deterministic Tier-0 rule router
And Orchestrator returns a valid ViewSpec and ActionChips without crashing or contacting external hosts
```

#### Scenario 5.3: Encapsulated `ADK-Go v2` System 2 with `SKILL.md` runbooks, callbacks, and 3-provider CI contract suite
```gherkin
Given kaiscore/pkg/agent initialized with ADK-Go v2 (v2.8.0), 5 embedded SKILL.md runbooks, BeforeModel/BeforeTool/AfterTool callbacks, and JSONLSessionService
When System 2 handles an escalated RCA query against local httptest mock servers for gemini, anthropic, and openai-compat
Then BeforeModel captures the exact redacted outbound payload snapshot for Ctrl-V inspection and blocks unredacted secrets
And BeforeTool blocks mutating tool invocations when PolicyMode is observe
And AfterTool scrubs every tool output and appends an audit record
And JSONLSessionService persists strictly redacted session events under XDG_STATE_HOME/kais/sessions/
And 3-provider mock-HTTP tests verify streaming deltas, multi-tool calls, tool errors, and fallbackProfile switching on HTTP 429/529
```

---

### Story 6: Runnable Standalone Headless CLI (`kaiscore/cmd/kais-cli`)
**As an** SRE or CI workflow running `kais` headlessly  
**I want** a standalone `<35 MB` `kais-cli` binary supporting structured output formats  
**So that** I can run health checks, upgrade readiness, deep perf analysis, RCA diagnosis, AI queries, model health checks, and audit rollbacks directly from any terminal or CI pipeline.

#### Scenario 6.1: Standalone CLI commands, output formats, size, and firewall compliance
```gherkin
Given the kaiscore module compiled via `make build-cli`
When a user runs `kais-cli health --format json|table|md`, `kais-cli upgrade-check`, `kais-cli perf <workload> -n <ns>`, `kais-cli diagnose <kind/name> -n <ns>`, `kais-cli ask "<query>"`, `kais-cli models --check`, or `kais-cli undo <audit-id>`
Then each subcommand routes through kaiscore/pkg/orchestrator, renders valid output in the requested format, and respects --readonly, --airgapped, --context, and -n/--namespace flags
And the compiled kais-cli binary size is strictly under 35 MB
And `cd kaiscore && go test -race ./...` (including `pkg/engine/firewall_test.go`) exits 0 proving Rules 1, 2, and 3 hold across all Phase 1 packages
```

---

## 3. Architecture & Interface Contracts

### 3.1 Phase 1 Package Topology & Centralized Flow

```mermaid
flowchart TD
    CLI["kaiscore/cmd/kais-cli (Cobra Headless CLI)"]
    ORCH["kaiscore/pkg/orchestrator (Action Bus + WorkspaceState + Tier 0/1/2)"]
    AGENT["kaiscore/pkg/agent (ONLY adk/v2 & genai pkg: S1 gemini-decision-1 + S2 ADK + 5 SKILL.md + JSONL)"]
    CORE["Pure Go SRE Core: pkg/signals, pkg/health (13), pkg/graph, pkg/redact, pkg/policy, pkg/config"]
    ENG["kaiscore/pkg/engine (Zero-Dependency Domain Types & Interfaces)"]
    K8S["kaiscore/pkg/k8s (ONLY k8s.io/* pkg: DirectReader, LRU InformerReader, Discovery, MetricsRing)"]

    CLI --> ORCH
    CLI --> ENG
    ORCH --> AGENT
    ORCH --> CORE
    ORCH --> ENG
    AGENT --> CORE
    AGENT --> ENG
    CORE --> ENG
    K8S --> ENG
    CORE -. "engine.ClusterReader interface" .-> K8S
```

### 3.2 Core Pure-Domain Contracts (`kaiscore/pkg/engine`)

All cross-package contracts live in `kaiscore/pkg/engine` with **zero** `k8s.io/*`, `adk/*`, `genai/*`, or TUI imports:

```go
// ResourceDoc is a version-neutral Kubernetes object representation.
type ResourceDoc struct {
    Ref        ResourceRef            `json:"ref"`
    APIVersion string                 `json:"apiVersion"`
    Kind       string                 `json:"kind"`
    UID        string                 `json:"uid,omitempty"`
    Version    string                 `json:"resourceVersion,omitempty"`
    Labels     map[string]string      `json:"labels,omitempty"`
    Annotations map[string]string     `json:"annotations,omitempty"`
    OwnerRefs  []OwnerRef             `json:"ownerRefs,omitempty"`
    Finalizers []string               `json:"finalizers,omitempty"`
    CreatedAt  time.Time              `json:"createdAt,omitempty"`
    Raw        map[string]any         `json:"raw,omitempty"`
}

// ClusterReader isolates all k8s.io/* access strictly inside kaiscore/pkg/k8s.
type ClusterReader interface {
    Capabilities(ctx context.Context) (*ServerCapabilities, error)
    ResolveGVR(ctx context.Context, kindOrShort string) (GVR, error)
    PreferredGVR(ctx context.Context, candidates ...GVR) (GVR, bool, error)
    Get(ctx context.Context, gvr GVR, ns, name string) (*ResourceDoc, error)
    List(ctx context.Context, gvr GVR, opts ListOptions) ([]ResourceDoc, error)
    Describe(ctx context.Context, gvr GVR, ns, name string) (string, error)
    PodLogs(ctx context.Context, ns, pod, container string, opts LogOptions) (io.ReadCloser, error)
    Metrics(ctx context.Context, ns string) (*MetricsSnapshot, error)
    CanI(ctx context.Context, ns string, gvr GVR, name, verb string) (bool, error)
    DryRunPatch(ctx context.Context, gvr GVR, ns, name string, patch []byte, patchType PatchType) (*PatchPreview, error)
    ApplyPatch(ctx context.Context, gvr GVR, ns, name string, patch []byte, patchType PatchType) (*ResourceDoc, error)
    Close()
}

// ViewSpec is the typed generative presentation directive consumed by CLI and Phase 2 Bubble Tea TUI.
type ViewSpec struct {
    Kind         ViewKind            `json:"kind"`
    Title        string              `json:"title"`
    Subtitle     string              `json:"subtitle,omitempty"`
    Tier         RoutingTier         `json:"tier"`
    Columns      []TableColumn       `json:"columns,omitempty"`
    Rows         []TableRow          `json:"rows,omitempty"`
    Performance  *AppPerformanceReport `json:"performance,omitempty"`
    Health       *HealthReport       `json:"health,omitempty"`
    Graph        *BlastRadiusView    `json:"graph,omitempty"`
    LogAnomalies *LogAnomalyReport   `json:"logAnomalies,omitempty"`
    DiffPreview  *PatchPreview       `json:"diffPreview,omitempty"`
    Narrative    string              `json:"narrative,omitempty"`
    Chips        []ActionChip        `json:"chips,omitempty"`
}

// WorkspaceState is the single source of truth shared across shortcuts, chips, CLI, and conversation.
type WorkspaceState struct {
    ClusterContext string        `json:"clusterContext"`
    Namespace      string        `json:"namespace"`
    PolicyMode     PolicyMode    `json:"policyMode"`
    ActiveResource *ResourceRef  `json:"activeResource,omitempty"`
    ActiveView     ViewKind      `json:"activeView"`
    ViewStack      []ViewKind    `json:"viewStack,omitempty"`
    LastPayload    string        `json:"lastPayload,omitempty"` // exact redacted outbound snapshot (Ctrl-V)
    SessionID      string        `json:"sessionId,omitempty"`
}

// Action is the unified input event dispatched into the centralized Orchestrator.
type Action struct {
    Kind      ActionKind     `json:"kind"` // shortcut | chip | cli | natural-language | undo
    Input     string         `json:"input"`
    Namespace string         `json:"namespace,omitempty"`
    Target    *ResourceRef   `json:"target,omitempty"`
    Format    string         `json:"format,omitempty"`
}
```

### 3.3 AI Encapsulation Interfaces (`pkg/orchestrator` -> `pkg/agent`)

`pkg/orchestrator` depends ONLY on pure-Go interfaces defined in `pkg/engine`, never on ADK or GenAI types:

```go
// DecisionRouter evaluates closed-set Binary/Choice/Score routing questions (System 1).
type DecisionRouter interface {
    Route(ctx context.Context, req DecisionRequest) (*DecisionResult, error)
    Mode() string // "gemini-decision" | "ollama-local" | "deterministic-tier0"
}

// DeepAgent runs multi-step SRE reasoning with tools, SKILL.md runbooks, and callbacks (System 2).
type DeepAgent interface {
    Analyze(ctx context.Context, req DeepAnalysisRequest, onDelta func(StreamDelta)) (*DeepAnalysisResult, error)
    CheckModels(ctx context.Context) ([]ModelHealth, error)
    LastOutboundPayload() string
}
```

### 3.4 System 1 (`gemini-decision-1`) Decisions API Contract

- **Provider**: `gemini-decision` (`model: gemini-decision-1`), invoked with **zero output tokens** in a single prefill pass over redacted `WorkspaceState` + user query.
- **Closed-Set Questions Evaluated in One Round-Trip**:
  1. `view_kind` (**Choice**, 5 options): `dynamic-table`, `performance-canvas`, `topology-graph`, `log-anomaly`, `diff-confirmation`.
  2. `signal_tools` (**Binary** per tool): `run_health_scan`, `run_perf_signals`, `run_blast_radius`, `run_upgrade_check`, `run_log_anomalies`.
  3. `escalate_system2` (**Binary** / **Score** `0.0-1.0`): Escalate to System 2 (`gemini-4-neon` / `gemini-4-hydrogen` / `claude-opus-5-5`) when `p >= escalateThreshold` (default `0.60`).
  4. `next_chips` (**Choice** / ranked top-4 from safe catalog): Emits 1–4 validated `engine.ActionChip` entries.
  5. `mutation_intent` (**Binary**): Flags write/remediation requests for immediate `PolicyGate` check (`observe` hard-block).
- **Offline Fallback Chain**: `gemini-decision-1` -> configured local `ollama` (`openai-compat` on loopback/VPC) -> deterministic keyword/intent Tier-0 rule table (`0 ms`, zero network).

### 3.5 Embedded `SKILL.md` SRE Runbooks (`kaiscore/skills/`)

Embedded via `//go:embed` and loaded alongside user runbooks from `KAIS_CONFIG_DIR/skills/*/SKILL.md` via ADK `tool/skilltoolset`:
1. `kaiscore/skills/oomkill-triage/SKILL.md`
2. `kaiscore/skills/crashloop-backoff/SKILL.md`
3. `kaiscore/skills/pending-pvc-scheduling/SKILL.md`
4. `kaiscore/skills/k8s-upgrade-preflight/SKILL.md`
5. `kaiscore/skills/network-policy-blackhole/SKILL.md`

### 3.6 `kais-cli` Command Contract (`kaiscore/cmd/kais-cli`)

| Command | Global Flags | Output Formats | Tier Used |
| :--- | :--- | :--- | :--- |
| `kais-cli health` | `-n`, `--context`, `--config`, `--readonly`, `--airgapped`, `--format` | `table`, `json`, `md` | Tier 0 (0 LLM tokens) |
| `kais-cli upgrade-check` | `--target-version`, `-n`, `--format` | `table`, `json`, `md` | Tier 0 (0 LLM tokens) |
| `kais-cli perf <workload>` | `-n`, `--format` | `table`, `json`, `md` | Tier 0 / Tier 1 (`pkg/signals`) |
| `kais-cli diagnose <kind/name>` | `-n`, `--format`, `--deep` | `table`, `json`, `md` | Tier 0 + Tier 1 (+ Tier 2 if `--deep` or escalated) |
| `kais-cli ask "<query>"` | `-n`, `--format`, `--session` | `table`, `json`, `md` | Centralized Tier 0 -> Tier 1 -> Tier 2 |
| `kais-cli models --check` | `--config`, `--airgapped`, `--format` | `table`, `json` | Live/configured endpoint probe |
| `kais-cli undo <audit-id>` | `--dry-run`, `--yes`, `--context` | `table`, `json` | Tier 0 (`0 ms` local audit + Server-Side DryRun) |

### 3.7 Verified Go Module Dependencies (`kaiscore/go.mod`)

| Module | Verified Version | Permitted Package Scope (Firewall Rule) |
| :--- | :--- | :--- |
| `k8s.io/client-go` | `v0.37.3` | `kaiscore/pkg/k8s` ONLY (Rule 2) |
| `k8s.io/api` | `v0.37.3` | `kaiscore/pkg/k8s` ONLY (Rule 2) |
| `k8s.io/apimachinery` | `v0.37.3` | `kaiscore/pkg/k8s` ONLY (Rule 2) |
| `google.golang.org/adk/v2` | `v2.8.0` | `kaiscore/pkg/agent` ONLY (Rule 3) |
| `google.golang.org/genai` | `v1.79.1` | `kaiscore/pkg/agent` ONLY (Rule 3) |
| `github.com/spf13/cobra` | `v1.10.2` | `kaiscore/cmd/kais-cli` ONLY |

---

## 4. Policy, Security & Quality Constraints

- [ ] **3-Rule Firewall**: `kaiscore/pkg/engine/firewall_test.go` and `.golangci.yml` verify Rules 1, 2, and 3 across every Phase 1 package.
- [ ] **Zero Secret Leaks**: All 50 adversarial leak vectors pass with 0 raw secret leaks; `tls_cert_expiry` never reads `tls.key`; `helm_gitops` never reads or emits release values; `BeforeModel` rejects unredacted outbound payloads.
- [ ] **Mandatory `observe` Default & Auditability**: Mutations are blocked by default and under `--readonly`; `audit.jsonl` records every proposed/applied action and supports `kais-cli undo` rollback.
- [ ] **Dependency Vulnerability Hygiene**: OSV Scanner verifies newly added Go modules before commit with zero unmitigated high/critical vulnerabilities.
- [ ] **Race-Free Hermetic Testing**: `cd kaiscore && go test -race ./...` passes 100% offline with `>= 80%` statement coverage on pure-Go packages (`redact`, `policy`, `signals`, `graph`, `health`, `orchestrator`).
- [ ] **Binary Size Budget**: Compiled `kais-cli` binary is `< 35 MB` with zero `k9s`, `tview`, `tcell`, or `charmbracelet` imports.
- [ ] **Model Hygiene**: Active defaults use `gemini-decision-1` (System 1) and `gemini-4-neon` / `gemini-4-hydrogen` / `claude-opus-5-5` / `gemma-4-26b-a4b-it` (System 2); zero deprecated model slugs exist anywhere in source, tests, or docs.

---

## 5. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [ ] PASSED review against `kais_master_design_plan.md` v3.0 & `docs/adr/001-kaiscore-architecture.md`
- **Sign-off**: [ ] Human approval on 2026-12-01 (Hard Pause before Phase 1 code)
- **Ready for Stage 3 (Build)**: `docs/plans/2026-12-01-phase1-kaiscore-engine-cli-phase-1.md`
