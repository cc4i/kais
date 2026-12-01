---
slug: llm-only-nl-local-kubectx
kind: spec
status: approved
---

# Spec: Clean LLM-Only Natural Language Pipeline & Local-Only `kubectx` Switching (v3.2)

**Linked Intent**: [`docs/intent/2026-12-01-llm-only-nl-local-kubectx-intent.md`](../intent/2026-12-01-llm-only-nl-local-kubectx-intent.md)  
**Author**: Architect Agent  
**Date**: 2026-12-01  
**Status**: Approved

---

## 1. Overview & Scope

- **Summary**: Refactor the `kaiscore` natural-language and Kubernetes context-switching pipeline into a clean, concurrency-safe two-track architecture:
  1. **Tier 0 (`0 ms`, zero AI)** handles explicit CLI subcommands (`health`, `upgrade-check`, `perf`, `diagnose`, `undo`, `ctx`) and `k9s` shortcuts (`:ctx`, `:po`, `:no`, `:deploy`, `:svc`) using resource-aware table formatters and shared `ViewSpec` builders in `kaiscore/pkg/engine/`.
  2. **Natural Language (`ask` / chat)** removes all heuristic regex/keyword NLP (`DeterministicRoute`, `extractTargetWorkload`) and the silent `default: run_health_scan` fallback. Queries fail fast with `*orchestrator.AINotConfiguredError` when no System 2 AI profile is configured, optionally pass through System 1 (`gemini-decision-1`, returning `engine.ErrDecisionUnavailable` when offline/unconfigured), and execute strictly through System 2 (`ADK-Go v2` `llmagent`) with native JSON tool calling across all 3 providers (`gemini`, `anthropic`, `openai-compat`/Ollama), a bounded 10-tool Kubernetes surface, comprehensive slice/struct/tool-arg/CapturedView redaction, and structured `CapturedView` propagation.
  3. **Single-Owner Local-Only `kubectx` Switching** makes `engine.ContextManager` (`k8s.KubeContextManager` / `k8s.StaticContextManager`) the single mutex-guarded owner of active context and `ClusterReader` (with atomic `Current() (string, ClusterReader, error)` to eliminate TOCTOU races) shared by `Orchestrator`, `agent.Runtime`, and `kais-cli`. Context switching is restricted strictly to pre-configured local kubeconfig contexts (zero credentials/server URLs exposed, atomic build-then-swap-then-close, immediate `PolicyGate` re-binding, cross-context `undo` blocked fail-closed).
  4. **SDLC Pre-Commit Guard, Firewall & Evals** enforces active-plan status (`zero draft` and `>= 1 approved|in-progress`) in `.githooks/pre-commit`, adds negative-assertion (`must_not_contain`) and directory-target support + planted-mutant validation to `evals/run_evals.py` / `evals/manifest.json` (`scripts/validate_eval_graders.py` & `scripts/audit_eval_integrity.py`), and extends `firewall_test.go` to forbid `pkg/agent -> pkg/orchestrator` and non-test `pkg/k8s` umbrella imports.
- **Target Users**: Kubernetes SREs, Platform Engineers, airgapped Ollama users, and Phase 2 TUI developers.
- **In Scope**: `kaiscore/pkg/{engine,policy,k8s,agent,orchestrator}`, `kaiscore/cmd/kais-cli`, `.githooks/pre-commit`, `evals/{run_evals.py,eval-config.json,manifest.json}`, `docs/FEATURE-MAP.md`, `docs/plans/00-ROADMAP.md`, `docs/INDEX.md`, and `docs/references/lessons.md`.
- **Out of Scope**: Writing or mutating `~/.kube/config` on disk, ad-hoc cluster onboarding from conversation, Bubble Tea TUI (`cmd/kais-tui`, Milestone 003), interactive TUI HITL confirmation modal and live apply tool (`apply_approved_patch`, Milestone 005), and any edits under `reference/k9s/`.

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: Resource-Aware Table Formatting, Shared `ViewSpec` Builders & Cluster-Scoped Handling
**As a** Kubernetes SRE listing resources via Tier-0 shortcuts or natural language  
**I want** `kais` to render resource-appropriate columns (`Node`, `Pod`, `Deployment`, `Service`) and omit namespace filters for cluster-scoped kinds  
**So that** tables display actionable operational fields instead of generic empty columns.

#### Scenario 1.1: Node table renders `NAME / STATUS / ROLES / VERSION` without namespace filter
```gherkin
Given a cluster containing cluster-scoped Nodes:
  - "node-1" (Ready=True, unschedulable=false, label "node-role.kubernetes.io/control-plane"="", kubeletVersion="v1.34.0")
  - "node-2" (Ready=False, unschedulable=true, labels "node-role.kubernetes.io/worker"="" and "node-role.kubernetes.io/edge"="", kubeletVersion="v1.34.0")
  - "node-3" (no Ready condition, no role labels, kubeletVersion="v1.33.2")
When engine.FormatResourceTable formats engine.GVRNodes or Tier-0 dispatches ":no -n prod"
Then engine.IsClusterScopedGVR(engine.GVRNodes) returns true and Reader.List is invoked with Namespace ""
And when ClusterContext is "prod-gke", the Tier-0 title is "NO (prod-gke)"; when ClusterContext is "", the title is "NO" (never "NO ()")
And the resulting ViewSpec has columns ["NAME", "STATUS", "ROLES", "VERSION"]
And row 0 renders ["node-1", "Ready", "control-plane", "v1.34.0"]
And row 1 renders ["node-2", "NotReady,SchedulingDisabled", "edge,worker", "v1.34.0"]
And row 2 renders ["node-3", "Unknown", "<none>", "v1.33.2"]
```

#### Scenario 1.2: Pod, Deployment, Service, and generic tables render deterministic native columns
```gherkin
Given ResourceDocs for:
  - Pod "prod/api-1" (2 spec containers, 1 ready, waiting reason "CrashLoopBackOff", restartCount 3 as float64, nodeName "node-1")
  - Pod "prod/api-term" (metadata.deletionTimestamp set -> status "Terminating")
  - Deployment "prod/checkout-api" (spec.replicas omitted -> defaults to 1, readyReplicas 1, updatedReplicas 1, availableReplicas 1)
  - Deployment "prod/scaled-zero" (explicit spec.replicas: 0, readyReplicas 0, updatedReplicas 0, availableReplicas 0)
  - Service "prod/checkout" (type omitted -> defaults to "ClusterIP", clusterIP "10.96.0.10", ports 80/TCP and 443:30443/TCP)
  - Service "prod/headless" (clusterIP "None", no ports -> "<none>")
  - CustomResource "prod/widget-1" (Kind "Widget", status.phase "Ready")
When engine.FormatResourceTable formats each GVR
Then Pods render columns ["NAMESPACE", "NAME", "READY", "STATUS", "RESTARTS", "NODE"] with rows ["prod", "api-1", "1/2", "CrashLoopBackOff", "3", "node-1"] and ["prod", "api-term", "0/0", "Terminating", "0", ""]
And Deployments render columns ["NAMESPACE", "NAME", "READY", "UP-TO-DATE", "AVAILABLE"] with rows ["prod", "checkout-api", "1/1", "1", "1"] and ["prod", "scaled-zero", "0/0", "0", "0"]
And Services render columns ["NAMESPACE", "NAME", "TYPE", "CLUSTER-IP", "PORTS"] with rows ["prod", "checkout", "ClusterIP", "10.96.0.10", "80/TCP,443:30443/TCP"] and ["prod", "headless", "ClusterIP", "None", "<none>"]
And unknown GVRs fall back cleanly to ["NAMESPACE", "NAME", "KIND", "STATUS"] with row ["prod", "widget-1", "Widget", "Ready"]
And if FormatResourceTable receives empty title, it falls back to gvr.Resource so ViewSpec.Validate() always passes
```

---

### Story 2: Single-Owner Local-Only `kubectx` Switching & Cross-Context Policy Isolation
**As a** platform engineer managing multiple local kubeconfig contexts (`dev-gke`, `prod-gke`)  
**I want** a single thread-safe `ContextManager` strictly allowlisting pre-configured local kubeconfig contexts across Tier 0 and conversation  
**So that** switching contexts keeps Orchestrator and ADK synchronized with zero TOCTOU race, immediately enforces the target context's `PolicyMode`, blocks cross-context `undo`, and never exposes credentials.

#### Scenario 2.1: Atomic local kubeconfig allowlist switch, zero credential leakage, and reader cleanup
```gherkin
Given a local kubeconfig containing contexts "dev-gke" (current, cluster alias "gke-dev", embedded client-certificate-data and bearer token) and "prod-gke" (cluster alias "gke-prod")
When KubeContextManager.ListContexts is called
Then it returns sorted ContextInfo entries: [{"name":"dev-gke","cluster":"gke-dev","active":true}, {"name":"prod-gke","cluster":"gke-prod","active":false}]
And ContextInfo contains zero server URLs, tokens, certificates, or private key fields
When KubeContextManager.SwitchContext("prod-gke") is called
Then a new DirectReader is built strictly from the named local kubeconfig context without falling back to InClusterConfig
And only after the new reader succeeds does Current() atomically return ("prod-gke", newReader, nil), and the previous DirectReader.Close() closes idle HTTP connections via restHelper's http.Client
When KubeContextManager.SwitchContext("prod-gke") is called again (self-switch)
Then it returns the existing active reader without closing or reconnecting
```

#### Scenario 2.2: Unknown context, empty name, arbitrary URL, or failed reader build leaves state intact
```gherkin
Given a KubeContextManager with allowed local contexts "dev-gke" (current) and "prod-gke"
When a caller invokes SwitchContext(""), SwitchContext("   "), SwitchContext("https://evil.example.com"), or SwitchContext("unknown-cluster")
Then non-empty validation runs before any self-switch check and returns an error naming the invalid context and listing allowed local contexts ("dev-gke, prod-gke")
And Current() remains unchanged on "dev-gke"
When SwitchContext targets a local context whose reader construction fails
Then SwitchContext returns the construction error and keeps "dev-gke" and its existing reader active and unclosed
When NewKubeContextManager is called with a non-empty initialContext override that is not in local kubeconfig
Then NewKubeContextManager fails eagerly with an error listing allowed local contexts
When NewKubeContextManager encounters an empty local kubeconfig (zero contexts)
Then NewKubeContextManager returns k8s.ErrNoLocalContexts
```

#### Scenario 2.3: Tier-0 `:ctx` / `kais-cli ctx` synchronizes Orchestrator and ADK, re-binds `PolicyMode`, and blocks cross-context `undo`
```gherkin
Given an Orchestrator and ADK Runtime sharing one ContextManager starting on "dev-gke" (PolicyPropose) with "prod-gke" configured as PolicyObserve and an audit record "aud-dev-1" recorded on "dev-gke"
When Dispatch executes ActionShortcut ":ctx" or ActionCLI "ctx"
Then it returns a DynamicTableView with columns ["ACTIVE", "CONTEXT", "CLUSTER", "POLICY"], "*" on "dev-gke", and 0 AI calls
When Dispatch executes ActionShortcut ":ctx prod-gke"
Then Workspace().ClusterContext becomes "prod-gke", Workspace().PolicyMode becomes "observe", Workspace().Namespace resets to "", and Workspace().ActiveResource becomes nil
And both Orchestrator's subsequent "health" command and ADK Runtime's subsequent tools read from the live "prod-gke" reader and context via ContextManager.Current()
When Dispatch executes ActionUndo "aud-dev-1 --dry-run" or "aud-dev-1 --yes" while active context is "prod-gke"
Then PolicyGate.UndoForContext fails closed with a cross-context mismatch error ("belongs to context dev-gke, active context is prod-gke")
And zero DryRunPatch or ApplyPatch calls reach the "prod-gke" reader
When PolicyGate.UndoForContext is called with empty activeContext or an audit record lacking orig.Context
Then UndoForContext fails closed with an error; legacy PolicyGate.Undo continues validating orig.Context cleanly
When Dispatch executes ActionShortcut ":ctx" with ContextManager == nil
Then Dispatch returns a clear non-panicking error ("context management unavailable: no local kubeconfig context manager configured")
```

#### Scenario 2.4: Conversational `switch_kube_context` updates live reader/namespace/policy and blocks subsequent mutations in `observe`
```gherkin
Given an ADK Runtime initialized on "dev-gke" (PolicyPropose) sharing a ContextManager with "prod-gke" (PolicyObserve)
When Turn 1 invokes switch_kube_context(context="prod-gke"), Turn 2 invokes list_resources(resource="nodes", allNamespaces=true), Turn 3 invokes propose_resource_patch(namespace="prod", resource="deployments", name="api", patchJson="{\"spec\":{\"replicas\":3}}"), and Turn 4 emits a text narrative explaining the nodes and policy refusal
Then switch_kube_context swaps ContextManager to "prod-gke", resets sessionContext defaultNamespace to "", clears prior CapturedView, sets a confirmation Contexts ViewSpec, and returns {"switched":true,"activeContext":"prod-gke","policyMode":"observe"}
And list_resources overwrites CapturedView with the live "prod-gke" Nodes ViewSpec (["NAME","STATUS","ROLES","VERSION"])
And when Turn 3 invokes propose_resource_patch, BeforeToolCallback atomically reads live context "prod-gke", returns *policy.DeniedError (which ADK feeds back to the model as tool error JSON), AfterToolCallback records audit.jsonl with Decision="tool-denied" and Approved=false, and zero DryRunPatch or ApplyPatch calls reach "prod-gke"
And Runtime.Analyze returns (res, nil) with res.CapturedView (Nodes table), res.ActiveContext="prod-gke", res.ActivePolicy="observe", and res.Narrative
And Orchestrator synchronizes Workspace().ClusterContext="prod-gke", Workspace().PolicyMode="observe", Workspace().Namespace="", and Workspace().ActiveResource=nil
```

#### Scenario 2.5: Starting in `observe` mode never registers mutating tools; parallel tool calls stay race-free
```gherkin
Given an ADK Runtime initialized on "prod-gke" (PolicyObserve) even when "dev-gke" is configured as PolicyPropose
When NewRuntime constructs the ADK toolset
Then propose_resource_patch is NOT registered in the tool declarations sent to the LLM
And if PolicyGate is nil, propose_resource_patch is NOT registered, BeforeToolCallback fails closed on any mutating tool name, and S1 MutationIntent fails closed with an error
When an LLM emits multiple parallel FunctionCalls in a single response (e.g., list_resources + get_cluster_health) under go test -race
Then intra-turn tool execution is serialized by sessionContext's tool mutex with atomic ContextManager.Current() reads and zero data races
```

---

### Story 3: Clean LLM-Only Natural Language Pipeline, 3-Provider Wire Parity & Redaction
**As a** `kais` user running `kais-cli ask "<query>"`  
**I want** natural-language queries interpreted strictly by the configured LLM using structured Kubernetes tools, with fail-fast errors when unconfigured and complete secret redaction across all payloads  
**So that** `"list all nodes"` renders real cluster nodes across Gemini, Claude, or local Ollama without misleading fallback health scans or secret leaks.

#### Scenario 3.1: Fail fast when no System 2 AI profile is configured (zero profiles or S1-only)
```gherkin
Given an Orchestrator with DeepAgent == nil (zero AI profiles or only system1Profile configured without system2Profile/defaultProfile)
When Dispatch processes ActionNaturalLanguage with Input "list all nodes Bearer secret_tok_123"
Then Dispatch returns a non-nil *orchestrator.AINotConfiguredError whose scrubbed Query contains "<REDACTED>" and omits "secret_tok_123"
And the error message instructs configuring "~/.config/kais/kais.yaml" (cloud key or local Ollama) or running Tier-0 commands
And zero health scans or heuristic routes execute
When Dispatch processes ActionCLI "diagnose deployment/api" with Deep=true and DeepAgent == nil
Then Dispatch returns *orchestrator.AINotConfiguredError instead of silently ignoring --deep
```

#### Scenario 3.2: System 1 `ErrDecisionUnavailable` proceeds cleanly to System 2; cancellation propagates
```gherkin
Given a DecisionRouter configured with an unreachable or airgapped cloud endpoint
When DecisionRouter.Route is called
Then it returns an error wrapping engine.ErrDecisionUnavailable with zero regex classification
And Orchestrator proceeds directly to DeepAgent.Analyze
When ctx is canceled before DecisionRouter.Route returns
Then DecisionRouter.Route returns context.Canceled (NOT ErrDecisionUnavailable) and Orchestrator aborts without calling DeepAgent.Analyze
```

#### Scenario 3.3: System 1 `MutationIntent` hard-blocks writes in `observe` mode before System 2 runs
```gherkin
Given an Orchestrator in PolicyObserve mode with both DecisionRouter and DeepAgent configured
When DecisionRouter.Route returns MutationIntent=true for "scale checkout-api to 10"
Then Orchestrator checks PolicyGate.CheckMutation and returns *policy.DeniedError
And DeepAgent.Analyze is NOT called
```

#### Scenario 3.4: 3-provider native tool calling (`gemini`, `anthropic`, `openai-compat`/Ollama) and wire invariants
```gherkin
Given ADK Runtime tests against mock HTTP servers for gemini, anthropic, and openai-compat (Ollama)
When Analyze executes a multi-step turn calling list_resources(resource="nodes", allNamespaces=true) then returning a narrative
Then Anthropic outbound JSON includes a non-empty "tools" array containing "list_resources" with lowercase JSON Schema "input_schema" ("type":"object") and parameterless tools ("list_kube_contexts") with {"type":"object","properties":{}}
And OpenAI-compat/Ollama outbound JSON includes "tools" with {"type":"function","function":{"name","description","parameters"}} using lowercase schema types, coalesces assistant text + "tool_calls" (type="function", JSON-string arguments, "{}" for empty args) in one assistant message before role="tool" responses, synthesizes non-"adk-" call IDs when stripped or omitted, treats empty arguments "" on zero-arg tools as {}, and errors cleanly on non-empty malformed JSON arguments
And when MaxLLMCalls (8) is exceeded after a tool populates CapturedView, Runtime.Analyze traps errors.Is(err, adkagent.ErrLLMCallsLimitExceeded), emits StreamDelta{Done:true}, and returns CapturedView cleanly (or a step-limit narrative if both CapturedView and Narrative are empty)
And Orchestrator updates Workspace().LastPayload and ViewStack via PushView
```

#### Scenario 3.5: Complete redaction across sensitive keys, typed slices, structs, tool args/responses, `CapturedView`, and sessions
```gherkin
Given a tool returning nested typed slices ([]string, []map[string]any, [][]string), struct values, a sensitive key {"password":"changeme"}, and a FunctionCall/FunctionResponse or CapturedView containing "Authorization: Bearer super_secret_tok_999"
When AfterToolCallback, BeforeModelCallback (serializing JSON with SetEscapeHTML(false)), scrubViewSpec, and JSONLSessionService process the turn
Then every occurrence of "super_secret_tok_999" and "changeme" is replaced with "<REDACTED>" in tool results, outbound model payloads (without false-positive HTML-escaping of "<REDACTED>"), CapturedView fields, and persisted JSONL session events
```

#### Scenario 3.6: Airgapped local Ollama `kais-cli ask`, unconfigured fail-fast, `kais-cli ctx`, and view formatters
```gherkin
Given a kais.yaml with an openai-compat local profile (http://127.0.0.1:<port>/v1, model gemma-4-26b-a4b-it)
When "kais-cli ask 'list all nodes' --airgapped --format table" and "--format json" run against the local mock server returning list_resources("nodes")
Then kais-cli initializes System 2 without contacting any external host, renders the Nodes table ("NAME", "STATUS", "ROLES", "VERSION"), displays deduplicated [tier | routerMode] metadata in table/md output without mutating ViewSpec.Subtitle in JSON, and prints the narrative
When "kais-cli ask 'list all nodes'" runs with an empty config directory
Then kais-cli exits non-zero with the AINotConfiguredError message and does NOT emit a Cluster Health Report
When "kais-cli ctx" runs against a kubeconfig with unset current-context
Then kais-cli lists all configured local contexts without failing on missing current-context
When "kais-cli ctx prod-gke --format json" runs
Then it validates the context against local kubeconfig, outputs pure valid JSON with "*" on "prod-gke" and the session-scoped non-persistence notice inside ViewSpec.Subtitle
And format.go renders ViewLogAnomaly (TotalLines, ErrorLines, ErrorRatePerMin, P50/P95/P99, clusters), ViewTopologyGraph (Root, Direction, node/edge/affected/PDB counts, affected list, PDBBlockers), and ViewDiffConfirmation (UnifiedDiff) in both table and md formats
```

---

### Story 4: Mechanical SDLC Pre-Commit Gate, Firewall & Evals
**As a** repository maintainer enforcing AI-Native SDLC  
**I want** `.githooks/pre-commit`, `firewall_test.go`, and `evals/` to mechanically enforce active plans, dependency boundaries, and absence of regex NLP  
**So that** regressions are blocked automatically in git commits and CI.

#### Scenario 4.1: Pre-commit hook enforces active YAML plan across all guarded code prefixes
```gherkin
Given a temporary git repository on a feature branch seeded with .githooks/pre-commit, stub dated intent/spec artifacts, and a stub Makefile (verify: @true)
When a file matching ^(kaiscore|cmd|internal|pkg|scripts)/|^(README\.md|AGENTS\.md)$ is staged (added, modified, or deleted via --diff-filter=ACMRD) while docs/plans/ contains any "status: draft" plan OR zero "approved"/"in-progress" YAML plans
Then .githooks/pre-commit parses leading YAML front matter (checking staged plan contents with working-tree fallback for unstaged plans) and exits non-zero with a clear SDLC violation message
When at least one plan has "status: approved" or "status: in-progress" and zero plans have "status: draft"
Then the active-plan check passes
```

#### Scenario 4.2: Eval runner enforces negative assertions, directory targets, and planted-mutant detection
```gherkin
Given evals/run_evals.py supporting "must_not_contain" and non-test *.go directory expansion on eval_directive
When make eval executes (invoking scripts/audit_eval_integrity.py and scripts/validate_eval_graders.py)
Then eval-phase1-cli-commands verifies "ctx" is present alongside existing subcommands
And eval-phase1-5-no-regex-nlp verifies "DeterministicRoute" and "extractTargetWorkload" are absent across kaiscore/pkg/orchestrator/ non-test *.go files
And scripts/validate_eval_graders.py confirms the planted mutant for must_not_contain fails as expected and evals/manifest.json SHA-256 lock verifies cleanly
```

---

## 3. Architecture & Interface Contracts

### 3.1 `kaiscore/pkg/engine` Contracts, Resource Tables & Shared View Builders
- **`contracts.go`**:
  - `var ErrDecisionUnavailable = errors.New("system1 decision router unavailable")`
  - `type ContextInfo struct { Name string \`json:"name"\`; Cluster string \`json:"cluster,omitempty"\`; Active bool \`json:"active"\` }`
  - `type ContextManager interface`:
    - `CurrentContext() string`
    - `CurrentReader() (ClusterReader, error)`
    - `Current() (string, ClusterReader, error)` (atomic single-lock read eliminating context/reader TOCTOU races)
    - `ListContexts() ([]ContextInfo, error)`
    - `SwitchContext(name string) (ClusterReader, error)`
    - `Close()`
  - `DeepAnalysisResult` adds `CapturedView *ViewSpec`, `ActiveContext string`, `ActivePolicy PolicyMode`.
- **`tables.go`**:
  - `IsClusterScopedGVR(gvr GVR) bool` covering `nodes`, `namespaces`, `persistentvolumes`, `clusterroles`, `clusterrolebindings`, `storageclasses`, `ingressclasses`, `priorityclasses`, `customresourcedefinitions`, `validatingwebhookconfigurations`, `mutatingwebhookconfigurations`, `apiservices`, `csidrivers`, `csinodes`, `runtimeclasses`, `volumeattachments`.
  - `FormatResourceTable(title string, gvr GVR, docs []ResourceDoc, tier RoutingTier) *ViewSpec`:
    - Defaults empty `title` to `gvr.Resource`.
    - Node: `["NAME", "STATUS", "ROLES", "VERSION"]`; `Ready`/`NotReady`/`Unknown` + `,SchedulingDisabled` when `spec.unschedulable == true`; sorted `node-role.kubernetes.io/<role>` labels or `"<none>"`; `kubeletVersion`.
    - Pod: `["NAMESPACE", "NAME", "READY", "STATUS", "RESTARTS", "NODE"]`; `Terminating` when `metadata.deletionTimestamp != ""`, else container waiting/terminated reason, else `status.phase`; `ready/total` using `max(len(spec.containers), len(status.containerStatuses))`; `int64`/`float64` restart count sum.
    - Deployment: `["NAMESPACE", "NAME", "READY", "UP-TO-DATE", "AVAILABLE"]`; explicit `spec.replicas: 0` renders `0/0`, omitted `spec.replicas` defaults to `1`.
    - Service: `["NAMESPACE", "NAME", "TYPE", "CLUSTER-IP", "PORTS"]`; type defaults to `ClusterIP`; empty ports render `"<none>"`.
    - Generic fallback: `["NAMESPACE", "NAME", "KIND", "STATUS"]`.
- **`views.go`**:
  - Shared pure-Go builders used by both `pkg/orchestrator` and `pkg/agent` (replacing `pkg/orchestrator/views.go`):
    - `FormatHealthView(rep *HealthReport, title string, tier RoutingTier, routerMode string, chips []ActionChip) *ViewSpec`
    - `FormatPerfView(rep *AppPerformanceReport, tier RoutingTier, routerMode string, chips []ActionChip) *ViewSpec`
    - `FormatGraphView(bv *BlastRadiusView, tier RoutingTier, routerMode string, chips []ActionChip) *ViewSpec`
    - `FormatLogAnomalyView(rep *LogAnomalyReport, tier RoutingTier, routerMode string, chips []ActionChip) *ViewSpec`
    - `FormatContextsView(title, subtitle string, ctxs []ContextInfo, policyLookup func(string) PolicyMode, tier RoutingTier, routerMode string) *ViewSpec`
- **`firewall_test.go`**:
  - AST assertions for: (1) zero `github.com/cc4i/kais/kaiscore/pkg/orchestrator` imports inside `kaiscore/pkg/agent/**`; (2) zero non-test `k8s.io/client-go/kubernetes`, `k8s.io/client-go/discovery`, or `k8s.io/client-go/dynamic/dynamicinformer` imports inside `kaiscore/pkg/k8s/*.go` (excluding `*_test.go`), updating the existing synthetic fixture at `firewall_test.go:190-195` to an allowed lean import plus explicit pass/fail test cases.

### 3.2 `kaiscore/pkg/k8s` Local Context Manager & Reader Cleanup
- **`context.go`**:
  - Export `var ErrNoLocalContexts = errors.New("no local kubeconfig contexts configured")`.
  - `NewKubeContextManager(kubeconfigPath, initialContext string) (*KubeContextManager, error)`:
    - Snapshots local kubeconfig via `clientcmd.NewDefaultClientConfigLoadingRules()` (`ExplicitPath = kubeconfigPath`) + `RawConfig()`.
    - Returns `ErrNoLocalContexts` if `len(rawCfg.Contexts) == 0`.
    - Eagerly validates non-empty `initialContext` against `rawCfg.Contexts`; otherwise defaults `current = rawCfg.CurrentContext` (permitting `""` so `ListContexts()` works even with unset `current-context`).
  - `KubeContextManager` implements `engine.ContextManager` under `sync.Mutex`: atomic `Current() (string, ClusterReader, error)`, `ListContexts()` exposing `.Cluster` alias only (zero credentials/server URLs), `SwitchContext(name)` validating non-empty trimmed `name` before self-switch check, atomic build-then-swap-then-close using strict named kubeconfig loading (zero `InClusterConfig` fallback), idempotent `Close()`.
  - `StaticContextManager` implements `engine.ContextManager` under `sync.Mutex` for hermetic offline tests.
- **`client.go`, `direct.go`, `informer.go`**:
  - Keep `NewDirectReader(dyn, disc, rest)` 3-arg signature intact; add `httpClient *http.Client` field on `DirectReader` populated via a shared unexported `newDirectReaderFromRESTConfig(cfg *rest.Config)` helper in `client.go`; `DirectReader.Close()` calls `d.httpClient.CloseIdleConnections()` when non-nil; `InformerReader.Close()` also invokes `r.DirectReader.Close()`.

### 3.3 `kaiscore/pkg/policy` Cross-Context Undo Guard
- **`gate.go`**:
  - Add `UndoForContext(ctx context.Context, reader engine.ClusterReader, activeContext, auditID string, dryRunOnly bool) (*engine.PatchPreview, *AuditRecord, error)`:
    - Fails closed if `strings.TrimSpace(activeContext) == ""` or `strings.TrimSpace(orig.Context) == ""` or `activeContext != orig.Context` (on both `dryRunOnly=true` and `dryRunOnly=false`).
    - When `!dryRunOnly`, calls `g.CheckMutation(activeContext, "undo")` and stamps `Context: activeContext` on the rollback audit record.
  - Keep legacy `Undo(ctx, reader, auditID, dryRunOnly)` calling a shared unexported `undoWithTarget(ctx, reader, orig.Context, orig, dryRunOnly)` so existing callers/tests (`policy_test.go:177`) preserve exact behavior while `Orchestrator.handleUndo` always calls `UndoForContext`.

### 3.4 `kaiscore/pkg/agent` Encapsulated ADK-Go v2 Runtime & 10-Tool Surface
- **`decision.go`**:
  - Remove `pkg/orchestrator` import completely; alias `var ErrDecisionUnavailable = engine.ErrDecisionUnavailable`.
  - Unify `isLocalURL` with `config.isAllowedAirgappedHost` semantics (`localhost`, `netip.ParseAddr` `IsLoopback() || IsPrivate()`, `.local`, `.internal`).
  - `Mode()` returns `"unavailable"` when blocked by airgap without local fallback; `selectChips()` returns `nil` when no candidate matches; `Route()` propagates `ctx.Err()` directly and wraps unreachable/non-2xx/decode errors with `engine.ErrDecisionUnavailable`.
- **`models.go`**:
  - Restrict dummy `"ollama"` key strictly to local URLs (`isLocalURL`); require non-empty API key for non-local endpoints.
  - Serialize `req.Config.Tools` (`ParametersJsonSchema` and `Parameters` with lowercased `genai.Schema.Type`; empty structs and parameterless tools ALWAYS serialize `{"type":"object","properties":{}}`; omit `"tools"` when empty) on both `anthropicHTTPModel` and `openaiCompatHTTPModel`.
  - Coalesce text and `FunctionCall` parts into one assistant message on OpenAI-compat; serialize nil `FunctionCall.Args` as `{}` / `"{}"`; synthesize non-`"adk-"` tool call IDs (`call_1`, ...) and pair empty stripped IDs in order across `FunctionCall` and `FunctionResponse`; treat empty `arguments: ""` on zero-arg tools as `{}` and return explicit error on non-empty malformed JSON.
- **`session_jsonl.go` & `callbacks.go`**:
  - Recursive `scrubValue`/`scrubMapInPlace` checking `redact.IsSensitiveKey(key)` on maps and recursively scrubbing typed slices (`[]string`, `[]map[string]any`, `[][]string`, reflected slices/maps/structs).
  - Scrub `FunctionCall.Args` and `FunctionResponse.Response` in both `scrubEventInPlace` and `BeforeModelCallback`.
  - `BeforeModelCallback` marshals `req.Contents` via `json.NewEncoder(&buf)` with `enc.SetEscapeHTML(false)` before `HasUnredactedSecret` so `<REDACTED>` is never HTML-escaped.
  - `BeforeToolCallback` reads atomic live context via `sessionContext.ClusterContext()`, fails closed when `gate == nil` on any mutating tool name (`patch`/`apply`/`delete`/`scale`), and enforces `gate.CheckMutation(liveCtx, name)`.
  - `AfterToolCallback` records `Decision: "tool-denied"` / `Approved: false` on `*policy.DeniedError`, `"tool-error"` / `Approved: false` on other tool errors, and `"tool-read"` / `Approved: true` on success.
  - Centralized `scrubViewSpec(v *engine.ViewSpec, s *redact.Scrubber)` scrubs `Title`, `Subtitle`, `Narrative`, `Rows[].Cells`, `Health.Findings`, `LogAnomalies.Clusters`, and `DiffPreview` before returning `CapturedView`.
- **`tools.go` & `runtime.go`**:
  - `RuntimeConfig` adds `ContextManager engine.ContextManager`; defaults `cfg.ClusterContext` from `cfg.ContextManager.CurrentContext()` when empty; enforces `cfg.Airgapped` on BOTH primary `profile` and `profile.FallbackProfile` (rejecting empty `BaseURL` on `openai-compat` when `Airgapped == true`, matching `config.Load`).
  - `Runtime.Analyze` serializes invocations with `runMu sync.Mutex`, resets per-turn `capturedView`, `toolCalls`, and `defaultNamespace = req.Workspace.Namespace`, and uses `sessionContext.toolMu` to serialize intra-turn tool execution cleanly under `-race` with atomic `ContextManager.Current()` lookups.
  - Intercepts `errors.Is(err, adkagent.ErrLLMCallsLimitExceeded)` cleanly, emits `StreamDelta{Done: true}`, preserves `CapturedView`/partial `Narrative`, and sets a step-limit notice if both are empty.
  - Updated `llmagent.Config.Instruction` guides all 10 tools and states context switching is strictly limited to pre-configured local kubeconfig contexts.
  - **10-Tool Parameter & Bounds Contract**:

| Tool | Parameters (JSON) | Bounds & Namespace Rules | Captured `ViewSpec` |
| :--- | :--- | :--- | :--- |
| `list_kube_contexts` | `{}` | Local allowlist only; zero creds | `engine.FormatContextsView` |
| `switch_kube_context` | `{"context": string}` | Local allowlist only; resets `defaultNamespace = ""` and clears prior `capturedView`, then sets confirmation Contexts view (overwritten by any subsequent view tool) | `engine.FormatContextsView` |
| `list_resources` | `{"resource": string, "namespace"?: string, "allNamespaces"?: bool, "labelSelector"?: string}` | `IsClusterScopedGVR` or `allNamespaces` clears `ns`; else `args.Namespace` or turn `defaultNamespace`; LLM summary capped at 50 rows (`totalCount`, `truncated`); `CapturedView` keeps full scrubbed rows | `engine.FormatResourceTable` |
| `get_resource` | `{"resource": string, "namespace"?: string, "name": string}` | `IsClusterScopedGVR` clears `ns`; else `args.Namespace` or `defaultNamespace` (error if empty for namespaced resource); `SafeProjection` JSON UTF-8-safely capped at `16 KiB` (`truncated: bool`) | none |
| `get_pod_logs` | `{"namespace"?: string, "pod": string, "container"?: string, "tailLines"?: int64, "previous"?: bool}` | Inherits `defaultNamespace` (error if empty); `tailLines` `<= 0` -> `200`, `> 2000` -> `2000`; scrubbed logs | `engine.FormatLogAnomalyView` |
| `get_workload_perf` | `{"namespace"?: string, "workload": string}` | Inherits turn `defaultNamespace` if omitted | `engine.FormatPerfView` |
| `get_cluster_health` | `{"namespace"?: string}` | Inherits turn `defaultNamespace` if omitted | `engine.FormatHealthView` |
| `get_blast_radius` | `{"namespace"?: string, "resource": string, "name": string, "direction"?: string}` | Resolves `resource` via `ResolveGVR`; clears `ns` if `IsClusterScopedGVR`, else inherits `defaultNamespace` | `engine.FormatGraphView` |
| `run_upgrade_check` | `{"namespace"?: string}` | Inherits turn `defaultNamespace` if omitted | `engine.FormatHealthView` ("Kubernetes Upgrade Readiness") |
| `propose_resource_patch` | `{"namespace"?: string, "resource": string, "name": string, "patchJson": string}` | Registered ONLY when `gate != nil && gate.EffectiveMode(initialContext) != PolicyObserve`; read-only Server-Side `DryRunAll` preview (`RequireConfirmation: false` in Phase 1; live apply deferred to Milestone 005 with `RequireConfirmation: true`); clears `ns` if `IsClusterScopedGVR`, else inherits `defaultNamespace` (error if empty); `BeforeToolCallback` + `ProposePatch` enforce live-context `CheckMutation` | `ViewDiffConfirmation` |

  - **Capture Precedence**: Last successful view-producing tool wins; failed tools never overwrite an existing `capturedView`.

### 3.5 `kaiscore/pkg/orchestrator` Clean Dispatch Bus
- Delete `DeterministicRoute`, `defaultChipsForQuery`, `extractTargetWorkload`, `containsAny`, `resourceDocsToTable`, and `views.go`.
- Export `AINotConfiguredError`.
- Add `ContextManager engine.ContextManager` to `Dependencies`; use atomic `o.activeContextAndReader()` across `health`, `upgrade-check`, `perf`, `topo`, `diagnose`, `undo`, `ctx`, and default GVR shortcuts.
- `handleUndo` calls `PolicyGate.UndoForContext(ctx, reader, activeCtx, auditID, dryOnly)`.
- `handleDiagnose --deep`: returns `*AINotConfiguredError` if `DeepAgent == nil`; syncs `Workspace()` from `ContextManager` even on `Analyze` error; clears `ActiveResource` if context changed; sets `view.RouterMode = formatRouterMode(deepRes.Provider, deepRes.Model)`.
- `handleNaturalLanguage`:
  1. Scrubs `act.Input` immediately; persists `act.SessionID`.
  2. Fails fast with `*AINotConfiguredError` when `DeepAgent == nil`.
  3. Calls optional `DecisionRouter.Route`; ignores ONLY `errors.Is(err, engine.ErrDecisionUnavailable)` (propagating `ctx.Err()` and unexpected errors); fails closed on `MutationIntent` if `PolicyGate == nil` or `PolicyObserve`.
  4. Calls `DeepAgent.Analyze`; always re-syncs `Workspace().ClusterContext` / `PolicyMode` (and clears `Namespace` + `ActiveResource` whenever context changed) even if `Analyze` returns an error.
  5. Builds returned `ViewSpec` from `CapturedView` or narrative-only `ViewDynamicTable` (`Title: "kais AI Response"`), formats `RouterMode` safely (`provider/model`, never stray `"/"`), merges valid chips (`deepRes.SuggestedChips` > `dec.Chips` > `CapturedView.Chips`, filtered by `c.Validate() == nil`, clamped `<= 4`), persists `LastPayload`, and calls `PushView`.

### 3.6 `kaiscore/cmd/kais-cli`
- Add `contextManagerFactory` on `cliDeps`, wired ONLY in `main.go` to `k8s.NewKubeContextManager` (leaving `newRootCmd` hermetic for `cli_test.go`).
- In `buildOrch`: fall back to `readerFactory` (in-cluster `rest.InClusterConfig()`) ONLY when `errors.Is(err, k8s.ErrNoLocalContexts) && flags.kubeconfig == "" && flags.context == ""` (never on `ctx` subcommand, never masking invalid `--context`/`--kubeconfig`); single cleanup owner (`ctxMgr.Close()` or `reader.Close()`).
- Wire System 1 `DecisionRouter` ONLY when `p.Provider == engine.ProviderGeminiDecision`.
- Wire System 2 `agent.Runtime` on `ask` even under `--airgapped` (enabling local Ollama); leave `s2 = nil` when neither `System2Profile` nor `DefaultProfile` is set (triggering `AINotConfiguredError`); propagate explicit `NewRuntime` errors when a System 2 profile exists but is misconfigured.
- Add `kais-cli ctx [name]` (`cobra.MaximumNArgs(1)`) working even when `current-context` is unset, embedding the session-scoped non-persistence notice inside `ViewSpec.Subtitle` so `--format json` stays valid JSON.
- Update `format.go`:
  - Render deduplicated `[tier | routerMode]` metadata line in `renderViewTable` and `renderViewMarkdown` ONLY (never mutating `view.Subtitle` JSON).
  - Render `ViewLogAnomaly` (TotalLines, ErrorLines, ErrorRatePerMin, P50/P95/P99, cluster signature/count/sample) and `ViewTopologyGraph` (Root, Direction, node/edge/affected/PDB counts, affected list, PDBBlockers) in both `table` and `md`, plus `DiffPreview.UnifiedDiff` in `renderViewMarkdown`.

---

## 4. Policy, Security & Quality Constraints

- [ ] **Local-Only Kubeconfig Allowlist**: `switch_kube_context` and `:ctx` reject unknown contexts/URLs, never fall back to `InClusterConfig`, and expose zero credentials or server URLs.
- [ ] **Dynamic Policy Re-Binding, Zero Escalation & Atomic Reads**: `observe`-started sessions never register `propose_resource_patch`; `dev -> prod` switches block writes immediately via atomic `ContextManager.Current()` + `BeforeToolCallback` + `ProposePatch`; cross-context `undo` fails closed in `PolicyGate.UndoForContext`.
- [ ] **Complete Redaction**: Sensitive keys (`IsSensitiveKey`), typed slices, structs, `FunctionCall.Args`, `FunctionResponse.Response`, `CapturedView`, and `act.Input` are scrubbed; `BeforeModelCallback` uses `SetEscapeHTML(false)`.
- [ ] **Zero Regex NLP / Fail Fast**: `DeterministicRoute` and `extractTargetWorkload` are absent; unconfigured `ask` and `diagnose --deep` return `*orchestrator.AINotConfiguredError`.
- [ ] **3-Rule Firewall + New Boundaries**: `TestArchitecturalFirewallOnKaiscoreSource` enforces Rules 1–3, CLI boundary, zero `pkg/agent -> pkg/orchestrator`, and zero non-test `pkg/k8s` umbrella imports.
- [ ] **Binary Budget**: `bin/kais-cli` builds strictly `< 35 MB`.
- [ ] **Coverage & Concurrency**: `go test -count=1 -race -cover ./...` passes across all packages with `>= 80.0%` in all 8 pure-Go packages and `cmd/kais-cli`, plus parallel-tool `-race` tests and full unit coverage of new `pkg/k8s` and `pkg/agent` security/tool paths.

---

## 5. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] Two rounds of `spec-validator` (R1: `docs/reviews/2026-12-01-llm-only-nl-local-kubectx-spec-validation.md`, R2: `docs/reviews/2026-12-01-llm-only-nl-local-kubectx-spec-validation-r2.md`); all confirmed findings integrated into this revision
- **Sign-off**: [x] Approved by @cc4i on 2026-12-01 ("approved")
- **Ready for Stage 3 (Build)**: `docs/plans/2026-12-01-llm-only-nl-local-kubectx-phase-1.md`
