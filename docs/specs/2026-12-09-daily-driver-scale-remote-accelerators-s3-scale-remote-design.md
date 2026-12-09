---
slug: daily-driver-scale-remote-accelerators
kind: spec
status: approved
---

# Spec S3 (Track C / P1): Scale Data Plane, Daily `k9s` Ergonomics & Phase 5 `kaiscore/pkg/remote`

**Linked Intent**: [`docs/intent/2026-12-08-daily-driver-scale-remote-accelerators-intent.md`](../intent/2026-12-08-daily-driver-scale-remote-accelerators-intent.md)  
**Absorbs Roadmap Milestone**: Milestone `006` (`docs/plans/00-ROADMAP.md` — Private Remote Transport, Native Exec/Debug & Auto-PF)  
**Author**: @s3-architect  
**Date**: 2026-12-09  
**Status**: Approved (2026-12-09)  

---

## 1. Overview & Scope

- **Summary**: Elevate `kais` from an AI-triage companion into a standalone, scale-hardened daily-driver Kubernetes SRE terminal across three tightly scoped pillars:
  1. **Scale & Real-Time Data Plane (`kaiscore/pkg/{engine,k8s,health,graph,orchestrator}`, `cmd/kais-tui`)**:
     - Wire watch-backed, LRU-bounded `InformerReader` (`kaiscore/pkg/k8s/informer.go`) into `cmd/kais-tui` via opt-in `KubeContextManager` options (`kais-cli` remains on fast cold-start `DirectReader`), fixing three production hazards audited in `informer.go`: (a) skipping non-watchable GVRs (`metrics.k8s.io/*` or resources lacking `watch`/`list` verbs), (b) excluding `v1/secrets` from long-lived informer heap residency, and (c) separating cluster-scoped informers from the 8-namespace LRU pool while capping `ListWatch.ListWithContextFunc` initial pagination at `MaxItems: 10000` (aborting informer promotion and falling back to bounded `DirectReader.ListBounded` on truncation so initial sync cannot OOM before `SetTransform`) and stripping both `managedFields` and `kubectl.kubernetes.io/last-applied-configuration` per page and in `SetTransform` (`<= 250 MiB` RSS on 200-node / 5,000-pod load per `.sdlc/bands.yaml`).
     - Enforce bounded pagination caps on `DirectReader.List` (`kaiscore/pkg/k8s/direct.go:134-166`) with `MaxItems` (`5,000` default, `20,000` hard cap) and optional `BoundedListReader` truncation metadata so `Continue` loops never grow unbounded.
     - Upgrade `restHelper` discovery (`kaiscore/pkg/k8s/client.go:109-164`, `discovery.go:20-289`) to propagate caller `ctx` and attempt Kubernetes Aggregated Discovery (`apidiscovery.k8s.io/v2` / `v2beta1` in 2 concurrent requests via lean stdlib JSON structs—zero `k8s.io/client-go/discovery` or `kube-openapi` bloat), falling back to a bounded 8-worker concurrent legacy discovery pool on Kubernetes `< 1.26` or `Stale` freshness.
     - Add an ephemeral, single-run, per-key singleflight `engine.SnapshotCacheReader` (`kaiscore/pkg/engine/snapshot_cache.go`) shared across `health.Runner`, `graph.Builder`, `:dash sre`, `:dash net`, and `:diagnose`—reducing full `:health` `List(pods)` from `6 -> 1`, `List(secrets)` from `4 -> 1`, `List(nodes)` from `3 -> 1`, `List(endpointslices)` from `3 -> 1`, eliminating `:dash net`'s duplicate 18-GVR `graph.Builder.Build` (`2 -> 1`), and deduplicating `NetworkSignals` scrapes (`3 -> 1`).
     - Add `CronJob -> Job -> Pod` graph edges (`kaiscore/pkg/graph/builder.go:319-352`) and owning controller incident collapse (`kaiscore/pkg/health/correlator.go:95-151`) deferred from S1.
  2. **Daily `k9s` Operator Ergonomics (`kaiscore/pkg/{engine,k8s,policy,orchestrator}`, `internal/tui`, `kaiscore/cmd/kais-cli`)**:
     - Live log streaming (`-f`/`--follow`), `--timestamps`, container picker (`Pod -> Containers` sub-view + `-c`/`--all-containers`), bounded multi-pod workload logs (`<= 8` pods, unhealthy prioritized, `[pod/container] ` prefixes, every line scrubbed via `redact.Scrubber.ScrubText`, TUI ring cap `5,000` lines / `4 MiB`), plus `kais-cli logs`.
     - Universal in-pane `/` search with `n`/`N` match jumping across logs, YAML, describe, diff confirmation, overlays, and Kopilot transcript, plus inverse (`!pat`), RE2 regex (`/re/` or `~re`, `<= 256` chars), and column predicates (`col=val`, `col!=val`, `col~re`) on tables.
     - Contextual `Enter` drill-down chains (`Deploy/STS/DS/RS/Job -> Pods`, `CronJob -> Jobs`, `Pod -> Containers -> Logs`, `Node -> Pods`, `Service/Ingress/Gateway/HTTPRoute/GRPCRoute -> Backing Services/Pods`, `CRD -> Live Instances`, `Event -> InvolvedObject`, `:topo`/`:dash topo`/`:dash net` graph node drill-down using S2's cursor, `:helm -> Revision History`), all pushing `viewHistory` for `Esc` unwind.
     - Live auto-refresh across core resource tables (`:po`, `:ev`, `:deploy`, `:sts`, `:ds`, `:rs`, `:job`, `:cj`, `:no`, `:svc`, `:eps`, `:pvc`, `:flows`, `:helm`) using `500ms`-debounced `InformerReader` watch notifications (with `5s` timer fallback on `DirectReader`/`:dash`/`:flows`), `row.ID`-stable cursor preservation, universal `p` pause/resume, and `Esc` live-tick re-arming (`internal/tui/model.go:2509-2526`).
     - Non-blocking left-pane Tier-0 browsing while Kopilot streams (`internal/tui/model.go:2919`), keeping context/model/policy/session/cluster-mutating actions gated while streaming.
     - Pure-stdlib `:helm` releases view (and `kais-cli helm`) reusing the existing double-base64/gzip `helm.sh/release.v1` metadata decoder (`FieldSelector: type=helm.sh/release.v1`, zero Helm SDK dependency, zero `config`/values exposure).
     - Tier-0 policy-gated daily operational actions (`scale`, `rollout restart`, `delete`, node `cordon`/`uncordon`/`drain`, `cronjob trigger`) blocked fail-closed in `observe` and `--readonly`, requiring `propose` + live `CanI` + `EvaluatePDBBlockers` (`--force`/`f` on zero-budget PDBs) + Server-Side `DryRunAll` confirmation + `audit.jsonl` (and `kais undo` rollback for patch verbs).
     - Local-only `secret` decode (`x` on `v1/secrets` rows -> ephemeral `OverlaySecretDecode`), strictly airgapped from `WorkspaceState`, `ViewSpec`, `tableSnapshots`, `EnrichView`, `SafeProjection`, `JSONLSessionService`, `audit.jsonl`, and Kopilot tools.
  3. **Phase 5 `kaiscore/pkg/remote` — Private Transport, Native Exec/Debug & Auto-Reconnecting Port-Forward**:
     - Pluggable `rest.Config.Dial` hooks (`ssh` with multi-hop `ProxyJump` + mandatory `known_hosts`, `socks5` with env-var auth, and zero-SDK subprocess/SOCKS5 adapters for `gcp-iap`, `aws-ssm`, and `tailscale`) guarded by dial-time SSRF/cloud-metadata IP blocks and `--airgapped` enforcement.
     - Native in-process `remotecommand` (`SPDYOverWebSocket` primary on K8s `>= 1.31` with automatic SPDY fallback) powering interactive pod `exec`/`attach` (`Shift-S` / `:exec` / `kais-cli exec`) via Bubble Tea v2 `tea.Exec(tea.ExecCommand, ...)` (zero external `kubectl` binary) and `v1.EphemeralContainer` debugging (`Shift-B` / `:debug` / `kais-cli debug`), both hard-gated on `propose` + `!readonly` + live `CanI` + scrubbed `audit.jsonl`.
     - Auto-reconnecting loopback-only (`127.0.0.1`) port-forward manager (`Shift-F` / `:pf`) with Service-to-Pod re-resolution on eviction, also powering automatic lazy in-cluster Hubble Relay tunneling (`gke-managed-dpv2-observability/hubble-relay` or `kube-system/hubble-relay`) and TLS/mTLS support in `kaiscore/pkg/k8s/hubble_flows.go`.

- **Target Users**: Kubernetes SREs and platform engineers operating medium-to-large clusters (200+ nodes, 5,000+ pods) across GKE (Standard, Autopilot), EKS, AKS, private-endpoint bastions, air-gapped networks, and bare-metal clusters.
- **In Scope**: Track C (P1) + Milestone `006` across `kaiscore/pkg/{engine,config,k8s,remote,policy,health,graph,orchestrator}`, `kaiscore/cmd/kais-cli`, `cmd/kais-tui`, `internal/tui`, `.golangci.yml`, and `docs/FEATURE-MAP.md`.
- **Out of Scope**:
  - Track A / P0 (already shipped in S1, commits `e5f5cb0` / `7364647`).
  - Track B / P1.5 TUI sub-model decomposition, scrollable `?` Help, live CRD palette completion, and `:dash topo`/`:dash net` dynamic unfolding (Spec S2; S3 integrates cleanly with S2's sub-models, typed `ViewSpec.SubMode`, scrollable `?` Help, and `:topo` node cursor).
  - Track D / P1.6 Unified GPU & GKE TPU AI-Accelerator signals (Spec S4).
  - P2 (GitOps PR/Helm diffing, SSA multi-step AI plans, Vertex AI/ADC, `kais-cli mcp` server, SARIF/JUnit), P3 (behavioral LLM evals), Milestone `008` (voice), `kaisd`, `:dash fleet`, SQLite, and `kais share`.

### Alternatives Considered

| Alternative | Decision | Rationale |
| :--- | :--- | :--- |
| **Opt-in `InformerReader` in `cmd/kais-tui` + `DirectReader` in `kais-cli` + exclude `v1/secrets` & non-watchable GVRs** | **Chosen** | Preserves sub-second cold-start CLI latency for `kais-cli`, prevents Reflector error loops on `metrics.k8s.io/v1beta1`, keeps Secrets out of persistent LRU heap, and holds 200-node/5,000-pod RSS under `250 MiB`. |
| **Replace `DirectReader` globally with `k8s.io/client-go/dynamic/dynamicinformer`** | **Rejected** | Violates `firewall_test.go:52-56` (`dynamicinformer` pulls `kubernetes/scheme` adding ~15 MiB and blowing the `35 MiB` `kais-cli` ceiling) and slows single-shot CLI commands waiting on cache sync. |
| **Pure-Go `engine.SnapshotCacheReader` with `As*Provider` unwrap helpers** | **Chosen** | Eliminates duplicate `List`/`NetworkSignals` calls and double 18-GVR `:dash net` builds within one run while preserving exact optional-interface non-satisfaction (`NodeStatsProvider`, `NetworkTelemetryProvider`) on unit-test `ClusterReader` fakes (S1 Scenario 1.3). |
| **Unconditionally implement all optional provider interfaces directly on `SnapshotCacheReader`** | **Rejected** | Breaks Go type-assertion capability checks (`_, ok := r.(engine.NodeStatsProvider)`) on fake `ClusterReader` stubs in existing S1/DPv2 tests, causing false `DegradedSources` or wrong analyzer skip statuses. |
| **Lean stdlib JSON structs for `apidiscovery.k8s.io/v2` + bounded 8-worker legacy fallback** | **Chosen** | Reduces 40–100+ sequential RTTs to 2 concurrent requests on K8s `>= 1.26` with `0 B` third-party dependency overhead (`k8s.io/client-go/discovery` stays banned in `firewall_test.go`). |
| **Pure-stdlib `helm.sh/release.v1` decoder (`FieldSelector: type=helm.sh/release.v1`)** | **Chosen** | Reuses `health/analyzers_cluster.go:85-129`'s proven zero-value decoder, avoids listing non-Helm Secrets, and adds `0 B` third-party deps (`helm.sh/helm/v3` SDK would add `> 12 MiB` and shatter the `35 MiB` budget). |
| **In-process `remotecommand` via Bubble Tea v2 `tea.Exec(tea.ExecCommand, ...)`** | **Chosen** | Bubble Tea v2's `tea.Exec` natively suspends alt-screen/mouse for any `tea.ExecCommand` (not only `*exec.Cmd`), delivering true zero-`kubectl` interactive `exec`/`attach`/`debug` over `SPDYOverWebSocket` + SPDY fallback. |
| **Shell out to external `kubectl exec` / `kubectl port-forward` / `sh -c`** | **Rejected** | Fails in minimal/air-gapped environments lacking `kubectl`, bypasses `rest.Config.Dial` SSH/SOCKS5 tunnels, leaks flags/secrets to process tables, and violates Milestone `006`'s native in-process `pkg/remote` goal. |
| **Local subprocess/SOCKS5 adapters for `gcp-iap` / `aws-ssm` / `tailscale` (strict regex args, zero shell)** | **Chosen** | Delivers full private-cluster tunnel coverage with `0 B` cloud SDK bloat (`cloud.google.com/go/compute` + `aws-sdk-go-v2` would add `15–40 MiB` and break `bin/kais-cli < 35 MiB`). |
| **Isolated `Orchestrator.DecodeSecretLocal` -> ephemeral `OverlaySecretDecode`** | **Chosen** | Bypasses `Dispatch`, `ViewSpec`, `WorkspaceState`, `tableSnapshots`, `EnrichView`, and `JSONLSessionService` structurally so decoded Secret bytes can never enter LLM context, session logs, or audit snapshots. |

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: Watch-Backed Scale Data Plane (`InformerReader`, Bounded Pagination & `apidiscovery.k8s.io/v2`)

**As an** SRE managing a 200-node / 5,000-pod Kubernetes cluster  
**I want** `kais` TUI to use watch-backed `InformerReader` caches, bounded pagination, and `apidiscovery.k8s.io/v2` Aggregated Discovery  
**So that** switching views and refreshing tables stays `< 100 ms` and `< 250 MiB` RSS without hammering the API server.

#### Scenario 1.1: Happy path — TUI watch-backed `InformerReader` & Aggregated Discovery
```gherkin
Given a Kubernetes 1.31 cluster serving apidiscovery.k8s.io/v2 on /api and /apis with 200 Nodes and 5,000 Pods across 10 namespaces
When kais TUI opens via NewKubeContextManagerWithOptions(UseInformers=true) and resolves GVRs then lists Pods in namespace "prod"
Then discovery completes in exactly 2 HTTP requests (GET /api and GET /apis with Accept: application/json;g=apidiscovery.k8s.io;v=v2;as=APIGroupDiscoveryList)
And InformerReader strips both metadata.managedFields and metadata.annotations["kubectl.kubernetes.io/last-applied-configuration"] in SetTransform before caching
And subsequent Lists of Pods in "prod" are served from the local SharedIndexInformer store with 0 API list calls and notify WatchChangeNotifier subscribers on watch add/update/delete events
And RSS across a 200-node / 5,000-pod synthetic load fixture remains <= 250 MiB (control band target in .sdlc/bands.yaml)
And navigating across > 8 namespaces evicts the least-recently-used namespaced informer pool cleanly without tearing down cluster-scoped Node/CRD informers
```

#### Scenario 1.2: Security & RBAC boundary — `v1/secrets` excluded from informer RAM & cluster-wide `403` fallback
```gherkin
Given an InformerReader active in kais TUI where the user lists v1/secrets in "prod" AND separately lacks cluster-wide watch RBAC (403 Forbidden) on all-namespace Pods
When InformerReader.List is called for engine.GVRSecrets in "prod"
Then InformerReader bypasses the long-lived informer pool and executes a direct paginated read so Secret payloads never linger in informer LRU RAM
When InformerReader.List is called for Pods across all namespaces and watch returns 403 Forbidden or SyncTimeout expires
Then InformerReader closes the failed reflector cleanly and falls back to bounded DirectReader.List without spinning background goroutines
```

#### Scenario 1.3: Boundary condition — Non-watchable GVRs, `10,000`-object informer initial-list cap & bounded `MaxItems` pagination
```gherkin
Given a cluster with 12,000 Pods and metrics.k8s.io/v1beta1 pods (which advertise verbs=["get","list"] without "watch")
When InformerReader.List is called for metrics.k8s.io/v1beta1 pods
Then InformerReader skips creating a SharedIndexInformer and delegates directly to DirectReader.List with 0 watch attempts
When InformerReader.ensureInformer executes its initial ListWatch.ListWithContextFunc over the 12,000-Pod namespace/scope with MaxItems=10000
Then pagination stops at 10,000 items on the non-empty Continue token, aborts informer promotion (closing the reflector cleanly so initial sync cannot OOM before SetTransform), marks the scope bypassed, and falls back to bounded DirectReader.ListBounded
When DirectReader.ListBounded is called for Pods with default ListOptions (MaxItems=0 -> effective cap 5,000, PageSize=500)
Then DirectReader fetches at most 10 pages (5,000 items), stops following Continue tokens, and returns ListMeta{Truncated: true, ItemCount: 5000}
And the rendered table subtitle discloses truncation ("showing 5000+ items — narrow namespace or filter")
```

#### Scenario 1.4: Downstream failure & legacy fallback — K8s `< 1.26` discovery & transient startup failure
```gherkin
Given a Kubernetes 1.25 cluster (or proxy) that ignores the apidiscovery.k8s.io/v2 Accept header and returns legacy APIVersions/APIGroupList across 48 API groups
When DiscoveryRegistry resolves capabilities with a caller context carrying a 3-second deadline
Then restHelper automatically falls back to a bounded 8-worker concurrent legacy discovery pool honoring the caller context
And if discovery fails completely on initial startup (network unreachable, 0 resources discovered), DiscoveryRegistry leaves loaded=false so the next user command retries discovery cleanly
```

---

### Story 2: Shared Per-Run `SnapshotCache` & `Job`/`CronJob` Topology Edges

**As an** SRE running `:health`, `:dash sre`, `:dash net`, or `:diagnose` on a busy cluster  
**I want** analyzers, graph builders, and dashboard collectors within one run to share a singleflight snapshot cache and model `CronJob -> Job -> Pod` ownership  
**So that** API server QPS drops by >70% and failed batch jobs correlate cleanly to their owning CronJob.

#### Scenario 2.1: Happy path — Singleflight deduplication across `:health` and `:dash net`
```gherkin
Given a cluster reader instrumented with call counters for List and NetworkSignals
When health.Runner.Run executes all 17 analyzers + BlastRadiusGraph correlation in namespace "prod"
Then List(pods, "prod") executes exactly 1 time (down from 6), List(secrets, "prod") executes 1 time (down from 4), List(nodes, "") executes 1 time (down from 3), and List(endpointslices, "prod") executes 1 time (down from 3)
When orchestrator dispatches :dash net -n prod
Then graph.Builder.Build executes exactly 1 time (reusing Runner.RunAnalyzersWithGraph) and NetworkSignals executes at most 1 time across dpv2_observability_readiness, dpv2_drop_anomaly, and collectDashNetSignals
And SnapshotCacheReader clears its ephemeral cache immediately when the run returns so no stale objects persist to the next tick
```

#### Scenario 2.2: Happy path — `CronJob -> Job -> Pod` graph edges & incident collapse
```gherkin
Given namespace "batch" contains CronJob "nightly-etl", Job "nightly-etl-28901" owned by "nightly-etl", and two failed Pods owned by "nightly-etl-28901" emitting pod_crash_oom findings plus a workload_rollout Failed Job finding
When graph.Builder.Build and health.Correlate run on namespace "batch"
Then BlastRadiusGraph includes edges CronJob("nightly-etl") -[owns]-> Job("nightly-etl-28901") -[owns]-> Pod(...) and CronJob("nightly-etl") -[manages]-> Pod(...)
And health.Correlate collapses all three findings into a single Incident rooted at CronJob "batch/nightly-etl"
And a standalone Job without a CronJob owner collapses child Pod findings under the Job itself
```

#### Scenario 2.3: Capability preservation & write bypass — Fake stubs and mutating verbs
```gherkin
Given a unit-test ClusterReader stub that does NOT implement NodeStatsProvider or NetworkTelemetryProvider
When SnapshotCacheReader wraps that stub during health.Runner.Run or signals.Collector.AnalyzeWorkload
Then engine.AsNodeStatsProvider and engine.AsNetworkTelemetryProvider return (nil, false), preserving S1 Scenario 1.3 (zero spurious kubelet DegradedSources) and dpv2_drop_anomaly ErrAnalyzerSkippedAPI
And any mutating CanI verb (patch, update, create, delete, deletecollection) or DryRunPatch/ApplyPatch call bypasses the cache unconditionally
```

#### Scenario 2.4: Downstream failure — Partial RBAC error isolation inside `SnapshotCacheReader`
```gherkin
Given namespace "batch" where listing batch/v1 CronJobs returns 403 Forbidden while Pods and Jobs succeed
When graph.Builder.Build runs with SnapshotCacheReader
Then SnapshotCacheReader records the 403 error per key without failing unrelated GVR keys
And graph.Builder still builds Job -> Pod edges cleanly with zero panic or nil-map race under -race
```

---

### Story 3: Live Log Streaming (`-f`), Multi-Pod Workload Logs, Container Picker & Universal `/` Search

**As an** on-call SRE triaging a live incident  
**I want** streaming `-f` logs, multi-pod workload log aggregation, container selection, and universal in-pane `/` search with `n`/`N` jumps  
**So that** I can tail live errors across replicas and search YAML/describe/logs/chat without leaving `kais`.

#### Scenario 3.1: Happy path — Live log follow (`-f`), multi-pod fan-in & scrubbing
```gherkin
Given Deployment "checkout-api" in "prod" matches 3 Pods (1 CrashLoopBackOff, 2 Running), emitting log lines including an embedded Bearer token "Bearer secret-tok-999"
When the operator runs :logs deploy/checkout-api -f (or presses l on the Deployment then f in the Log view) or runs kais-cli logs deploy/checkout-api -f
Then restHelper.PodLogs opens HTTP streams with follow=true over a timeout-free streaming HTTP client (cancellation via ctx)
And lines arrive incrementally prefixed with "[<pod>/<container>] " and scrubbed via redact.Scrubber.ScrubText so "secret-tok-999" never reaches TUI or stdout
And TUI auto-scrolls to newest lines, pauses auto-scroll when the operator scrolls up with k/PgUp, and resumes on G
And cancelling (Esc, q, Ctrl-C, or switching views) cancels the stream ctx and closes every underlying HTTP response body with zero goroutine leaks
```

#### Scenario 3.2: Happy path — Universal `/` search with `n`/`N` and table predicates
```gherkin
Given the operator is viewing a Pods table, a Pod's :yaml manifest, a :logs stream, OverlayHelp, or Kopilot chat
When the operator types "/status=CrashLoopBackOff" or "/!Running" or "//checkout-[0-9]+//" in the Pods table
Then rows filter live using column predicates, inverse matching, or RE2 regex safely
When the operator opens "/" inside :yaml, :logs, OverlayHelp, or OverlayPayload and searches "OOMKilled"
Then all matching lines highlight with a "[1/N]" match indicator and pressing n / N jumps forward / backward scrolling the matched line into view
```

#### Scenario 3.3: Boundary condition — Multi-pod cap (`<= 8`), TUI log ring cap & malformed regex/predicate
```gherkin
Given Deployment "web" has 25 matching Pods (3 unhealthy, 22 healthy) and streams > 10,000 log lines
When the operator runs :logs deploy/web -f
Then Orchestrator caps concurrent streams to 8 pods, prioritizing the 3 unhealthy pods first and showing a non-fatal warning "streaming 8 of 25 pods (unhealthy prioritized)"
And TUI retains at most 5,000 lines / 4 MiB in its log ring buffer (evicting oldest lines) so memory stays bounded
When the operator types an invalid regex "//[unclosed//" or regex > 256 characters in "/"
Then TUI displays a non-fatal inline filter error and keeps existing lines visible without panicking
```

#### Scenario 3.4: Downstream failure & RBAC denial — `403` pod logs or mid-stream EOF/disconnect
```gherkin
Given Pod "api-0" in "prod" where pods/log returns 403 Forbidden OR closes mid-stream with an unexpected EOF
When :logs api-0 -f runs
Then 403 surfaces a clear scrubbed RBAC error without spinning reconnects
And mid-stream EOF appends a sanitized "[stream ended: ...]" footer line while preserving all already-buffered log lines for "/" searching and Ctrl-Y copy
```

---

### Story 4: Contextual `Enter` Drill-Downs, Live Core Tables, Non-Blocking Browsing & `:helm` Releases

**As a** daily `k9s` user adopting `kais`  
**I want** contextual `Enter` drill-down chains, live auto-refresh on core tables (surviving `Esc`), non-blocking left-pane browsing while Kopilot streams, and `:helm` release inspection  
**So that** I navigate clusters fluidly at `k9s` speed even during deep Kopilot investigations.

#### Scenario 4.1: Happy path — Contextual `Enter` drill-down chain & `Esc` live-tick preservation
```gherkin
Given the operator starts on live :deploy -n prod, presses Enter on Deployment "api", then presses Enter on Pod "api-7f9b", then presses Enter on container "app"
Then Enter transitions Deploy -> filtered Workload Pods -> Containers sub-view (Init, Regular, Ephemeral containers) -> :logs api-7f9b -c app
And each step pushes onto viewHistory so pressing Esc unwinds Logs -> Containers -> Pods -> Deploy cleanly
And when Esc lands back on live-refreshable :deploy (or :dash sre / :po) while !livePaused, TUI immediately re-arms live auto-refresh (watch subscription or timer tick) instead of freezing
And pressing p toggles LIVE / PAUSED on any core live resource table while preserving the selected row by row.ID across refreshes
```

#### Scenario 4.2: Happy path — Extended drill-downs (`Node`, `Service`, `CRD`, `Event`, `:topo`) & `:helm` view
```gherkin
Given a cluster with Nodes, Services/EndpointSlices, CRDs, Events, a :topo graph, and Helm v3 helm.sh/release.v1 Secrets
When the operator presses Enter on a Node, Service, CRD, Event, or selected :topo GraphNode
Then Node drills to Pods via FieldSelector spec.nodeName=<node>, Service drills to backing Pods via EndpointSlices union selector, CRD drills to live instances of its served storage GVR, Event drills to its involvedObject, and :topo drills into the S2-selected GraphNode
When the operator runs :helm -n prod (or kais-cli helm -n prod)
Then kais lists Secrets with FieldSelector type=helm.sh/release.v1, groups releases by latest revision (NAME, REVISION, UPDATED, STATUS, CHART, APP VERSION), and NEVER decodes or displays release config/values
And pressing Enter on a Helm release displays its revision history and scrubbed manifest kind/name resource inventory
```

#### Scenario 4.3: Happy path — Non-blocking left-pane browsing during active Kopilot stream
```gherkin
Given Kopilot is actively streaming a System 2 response (aiStreaming=true) in the right drawer
When the operator switches focus to FocusCanvas and runs :po, :describe, :logs, :dash sre, :helm, Enter drill-downs, or / search
Then all read-only left-pane navigation executes immediately without "AI stream active — press Ctrl-C to cancel first"
And when the Kopilot stream finishes with a narrative-only answer (AutoSwitchCanvas=false, PendingConfirmation=nil), the operator's currently browsed left-pane view is NOT clobbered
When the operator attempts :ctx other, :model, :policy propose, :undo, or :delete while aiStreaming=true
Then TUI blocks the state-mutating command with a clear status notice until the stream completes or is cancelled
```

#### Scenario 4.4: Unauthorized / malformed / timeout — Missing `involvedObject`, corrupt Helm payload, RBAC denied drill-down
```gherkin
Given an Event whose involvedObject has been deleted (404), a corrupt non-gzipped helm.sh/release.v1 Secret, or a CRD instance GVR denied by RBAC (403)
When the operator drills into each target or opens :helm
Then deleted involvedObject shows a clean sanitized 404 notice keeping the Events view intact
And corrupt Helm release Secrets are skipped with a sanitized count warning (never crashing :helm or echoing raw base64)
And RBAC-denied drill-down shows a sanitized forbidden message without pushing a broken view onto viewHistory
```

---

### Story 5: Tier-0 Policy-Gated Daily Actions & Isolated Local-Only Secret Decode (`x`)

**As a** cluster operator performing day-2 remediation  
**I want** policy-gated `scale`, `rollout restart`, `delete`, `cordon`/`uncordon`/`drain`, and `cronjob trigger` actions plus safe local-only `x` Secret decoding  
**So that** routine ops happen inside `kais` with strict read-only safety defaults, PDB guards, audit trails, and zero Secret leakage to LLMs or disk.

#### Scenario 5.1: Happy path — Tier-0 mutation in `propose` mode (including Tier-0-only mode without `DeepAgent`), PDB check, `DryRunAll`, confirmation & `audit.jsonl`
```gherkin
Given context "staging" is in PolicyMode=propose (--readonly=false) with zero AI profiles configured (DeepAgent=nil) and Deployment "api" in "prod" has 3 replicas and a healthy PDB (disruptionsAllowed=1)
When the operator runs :scale deploy/api 5 (or triggers R for rollout restart, C/U for node cordon/uncordon, T for cronjob trigger, or D for delete)
Then PolicyGate verifies CheckMutation, live non-cached CanI, EvaluatePDBBlockers, and Server-Side DryRunAll preview
And Orchestrator stores a single-use Tier-0 pending confirmation pinned to (contextName, contextEpoch, ResourceVersion, HasPDBBlocker) and presents ViewDiffConfirmation (PendingConfirmation) without mutating the cluster yet
When the operator explicitly approves (a in TUI or --yes in CLI -> Dispatch(ActionConfirm))
Then Orchestrator resolves the Tier-0 confirmation BEFORE checking DeepAgent, executes the mutation, consumes the single-use ID, and writes a scrubbed AuditRecord (Model="tier0-local", Action="tier0:scale") to audit.jsonl
And for patch verbs (scale, restart, cordon, uncordon), PreApplyYAML is captured so `kais undo <audit-id>` cleanly rolls the change back
```

#### Scenario 5.2: Unauthorized / Forbidden — Blocked in `observe`, `--readonly`, stale context/policy, Secret/system-NS deletion, and zero-budget PDB
```gherkin
Given context "prod" is in default PolicyMode=observe OR kais was started with --readonly
When the operator invokes :scale, :restart, :delete, :cordon, :uncordon, :drain, or :trigger
Then PolicyGate fails closed with *policy.DeniedError and executes 0 Kubernetes API mutation calls
Given context "prod" is in propose mode and the operator previews a Tier-0 mutation, then switches context (:ctx other) or switches to :policy observe before confirming
When the operator submits ActionConfirm for the stale confirmation ID
Then Orchestrator rejects the stale confirmation (invalidated by syncContext / handlePolicyCommand with a scrubbed "invalidated" audit record) with 0 cluster writes
Given context "prod" is in propose mode and target is v1/secrets/db-creds OR Namespace object v1/namespaces/{default,kube-system,kube-public,kube-node-lease} OR any resource inside kube-system/kube-public/kube-node-lease
When the operator invokes :delete
Then PolicyGate blocks the deletion fail-closed with 0 API calls (while deleting a normal Pod or Deployment inside the "default" namespace IS permitted under propose + confirmation)
Given a Deployment or Node drain protected by a PDB with disruptionsAllowed=0
When the operator approves without --force (a instead of f)
Then execution is refused with the PDB blocker details until explicit force approval (f / --force) is given
```

#### Scenario 5.3: Happy path & hard isolation — Local-only `x` Secret decode with live `CanI` and `[]byte` wipe
```gherkin
Given the operator selects Secret "prod/app-creds" containing key "api_token" with base64 value encoding canary "KAIS_CANARY_SECRET_991827" and a binary key "keystore.jks" (non-UTF8)
When the operator presses x
Then DirectReader.CanI bypasses its 5-minute read cache for v1/secrets and verifies live SSAR CanI(prod, v1/secrets, app-creds, get)=true before fetching
And OverlaySecretDecode renders "api_token: KAIS_CANARY_SECRET_991827" and "keystore.jks: <binary: N bytes, sha256:...>" locally from mutable []byte entries
And "KAIS_CANARY_SECRET_991827" NEVER appears in WorkspaceState, ViewSpec, tableSnapshots, EnrichView outbound payloads, SafeProjection output, JSONLSessionService files, audit.jsonl (which logs only metadata-only Decision="local-read" with zero key names/values), or any Kopilot tool response
And pressing Esc, q, switching context, losing focus, or 60 seconds of idle invokes LocalSecretDecode.Zero() (clear(e.Value) over every []byte buffer) and closes OverlaySecretDecode
```

#### Scenario 5.4: Malformed input & downstream failure — Out-of-range replicas, drain eviction timeout/429
```gherkin
Given the operator runs :scale deploy/api -1 OR :scale deploy/api 1001 OR :drain worker-1 without --ignore-daemonsets when DaemonSet pods exist
When command validation or drain pre-flight executes
Then out-of-range replicas fail validation before any cluster call
And :drain without --ignore-daemonsets reports DaemonSet pods clearly and refuses partial eviction unless --ignore-daemonsets is passed
And if a pod eviction returns HTTP 429 TooManyRequests (server-side PDB) until --timeout expires, :drain stops cleanly, leaves the node cordoned, and reports evicted vs blocked pods accurately
```

---

### Story 6: Private Cluster Transports (`rest.Config.Dial` for SSH `ProxyJump`, SOCKS5, IAP, SSM & Tailscale)

**As an** SRE accessing private-endpoint Kubernetes clusters behind bastions or cloud tunnels  
**I want** pluggable `rest.Config.Dial` hooks configured per context in `kais.yaml`  
**So that** all API traffic (`List`, `Watch`, `Logs`, `exec`, `debug`, `port-forward`) traverses SSH `ProxyJump`, SOCKS5, GCP IAP, AWS SSM, or Tailscale securely without manual tunnel scripts.

#### Scenario 6.1: Happy path — Multi-hop SSH `ProxyJump` & SOCKS5 `rest.Config.Dial`
```gherkin
Given kais.yaml configures remote.contexts["priv-prod"] with transport="ssh", jumpHosts=["ops@jump1.corp.internal:22"], bastion="ops@bastion.corp.internal:22", knownHostsFile="~/.ssh/known_hosts" (valid host key), and SSH_AUTH_SOCK available
When KubeContextManager builds a reader for "priv-prod"
Then pkg/remote opens a pooled SSH client chain verifying host keys via known_hosts and installs restCfg.Dial = sshDialer.DialContext
And API List, Watch, PodLogs, remotecommand exec, and port-forward all route transparently through the SSH tunnel
And switching to another context or closing KubeContextManager cleanly terminates the pooled SSH client (and any subprocess cloud tunnel) with 0 leaked sockets or child processes
```

#### Scenario 6.2: Unauthorized / Security — SSRF cloud metadata & unspecified IP block, DNS-rebinding pin, missing `known_hosts`, and `--airgapped` enforcement
```gherkin
Given an SSH or SOCKS5 transport attempting to dial 169.254.169.254:80, 0.0.0.0:80, [::]:80, fd00:ec2::254:80, or metadata.google.internal (directly or via DNS resolution)
When DialContext executes
Then config.IsCloudMetadataHost and the guarded DialContext reject the connection before opening any socket (and pin validated resolved IPs directly to prevent DNS rebinding) with a scrubbed SSRF/metadata error
Given an SSH bastion whose host key is absent or mismatched in known_hosts OR an ssh.identityFile / hubble.keyFile that is a symlink or group/world-readable (mode & 0077 != 0)
Then connection setup fails closed (zero silent InsecureIgnoreHostKey fallback)
Given --airgapped is enabled and kais.yaml configures transport="gcp-iap" or transport="aws-ssm" or a public external SSH/SOCKS5 host
Then config validation and dialer fail closed with AirgappedViolationError before spawning any subprocess or socket
```

#### Scenario 6.3: Malformed input — Subprocess flag/SSM parameter injection, remote IMDS SSRF, non-loopback Tailscale SOCKS, inline secrets & unknown YAML fields
```gherkin
Given kais.yaml configures gcp-iap with instance="--malicious-flag" or zone="us-central1-a;rm -rf /", OR awsSSM with remoteHost="10.0.0.1,portNumber=22" or remoteHost="169.254.169.254" or profile="-evil", OR tailscale.socks5Addr="10.20.30.40:1055" (non-loopback), OR ssh.bastion/socks5.address targeting metadata or invalid host:port, OR sets an unknown field / inline password under remote.contexts
When config.Load validates kais.yaml against kais.v1alpha1.json and semantic validators
Then config.Load rejects the config with *config.ValidationError before any cluster or subprocess invocation
And valid gcp-iap / aws-ssm subprocesses execute via exec.CommandContext (never "sh -c") with a minimal allowlisted environment excluding AI API keys (GEMINI_API_KEY, ANTHROPIC_API_KEY, OPENAI_API_KEY)
```

#### Scenario 6.4: Downstream failure & timeout — Broken SSH pipe redial & unreachable cloud CLI
```gherkin
Given an active pooled SSH tunnel whose underlying TCP connection drops (broken pipe) OR a gcp-iap config where the gcloud binary is missing or fails to bind 127.0.0.1:<port> within timeoutSeconds
When the next Kubernetes API request dials through the transport
Then the SSH transport detects the dead client, redials within timeoutSeconds, and recovers transparently
And missing/timed-out gcp-iap/aws-ssm tunnels return a clear scrubbed diagnostic and kill any lingering subprocess group
```

---

### Story 7: Native In-Process `remotecommand` Pod `exec`/`attach` & `v1.EphemeralContainer` Debug (`Shift-B`)

**As an** SRE debugging a failing container or distroless pod  
**I want** native in-process interactive pod shell (`Shift-S` / `:exec`) and ephemeral debug container injection (`Shift-B` / `:debug`)  
**So that** I can inspect live container state directly inside `kais` without needing `kubectl` installed, strictly governed by `propose` policy mode.

#### Scenario 7.1: Happy path — Interactive `exec` via `tea.Exec` (`SPDYOverWebSocket`) & `Shift-B` ephemeral debug
```gherkin
Given context "staging" is in PolicyMode=propose (--readonly=false), cluster version is v1.31 (SPDYOverWebSocket=true, EphemeralContainers=true), and CanI allows pods/exec (create) and pods/ephemeralcontainers (update)
When the operator presses S (or runs :exec pod/api-0 or kais-cli exec api-0)
Then kais invokes tea.Exec with an in-process tea.ExecCommand backed by remotecommand.NewFallbackExecutor(WebSocket, SPDY), switches stdin to raw mode with SIGWINCH resize events, restores terminal state on exit, and appends a scrubbed AuditRecord (Action="exec", Decision="session-started", zero TTY transcript)
When the operator presses B (or runs :debug pod/distroless-0 --image busybox:1.36 --target app)
Then kais patches PATCH /api/v1/namespaces/{ns}/pods/{pod}/ephemeralcontainers with a non-privileged v1.EphemeralContainer targeting "app", waits up to 30s for ephemeralContainerStatuses running, attaches interactively via tea.Exec, and audits the debug metadata
```

#### Scenario 7.2: Unauthorized / Forbidden — Blocked in `observe`, `--readonly`, or missing RBAC
```gherkin
Given context "prod" is in default observe mode OR --readonly is set OR CanI(pods/exec, create) / CanI(pods/ephemeralcontainers, update) is false
When the operator invokes S (:exec), :attach, or B (:debug) in TUI or kais-cli
Then kais fails closed with *policy.DeniedError (or RBAC forbidden error), never suspends the TUI, makes 0 exec/ephemeralcontainer API calls, and records a scrubbed denied AuditRecord when policy-blocked
```

#### Scenario 7.3: Malformed input & capability boundary — Invalid target/image or legacy cluster without ephemeral containers
```gherkin
Given an operator runs :debug pod/api-0 --image "bad image;id" OR targets a cluster where ServerCapabilities.EphemeralContainers is false
When pre-flight validation executes
Then malformed image/pod/container names are rejected by strict RFC 1123 / image-ref regex before any API call
And clusters without pods/ephemeralcontainers return a clear unsupported-capability message without attempting a PATCH
```

#### Scenario 7.4: Downstream failure & timeout — WebSocket upgrade rejection (SPDY fallback) & debug `ImagePullBackOff`
```gherkin
Given an API server or reverse proxy that rejects WebSocket upgrade (HTTP 426 / 400) on /exec
When remotecommand.NewFallbackExecutor executes
Then it transparently falls back to SPDY without failing the operator's shell session
Given an ephemeral debug container whose image fails with ImagePullBackOff or does not reach Running within 30s
When :debug waits for container readiness
Then kais fails fast on ImagePullBackOff (or cancels cleanly at 30s), prints a scrubbed diagnostic, and returns cleanly to the TUI
```

---

### Story 8: Auto-Reconnecting Loopback Port-Forward (`Shift-F` / `:pf`) & Automatic Hubble Relay Tunnel + TLS/mTLS

**As an** SRE inspecting internal services and GKE Dataplane V2 Hubble flows  
**I want** supervised auto-reconnecting loopback port-forwards (`Shift-F` / `:pf`) and automatic TLS/mTLS-capable Hubble Relay tunneling  
**So that** pod restarts never break local tunnels and `:flows` / `:dash net` work out-of-the-box without running manual `kubectl port-forward`.

#### Scenario 8.1: Happy path — Supervised Service port-forward (`127.0.0.1`) with automatic pod-eviction reconnect
```gherkin
Given Service "metrics-svc" in "prod" backed by ready Pod "metrics-0" on port 8080 and CanI(pods/portforward, create)=true
When the operator presses F on Service "metrics-svc" forwarding 18080:8080 (or runs :pf svc/metrics-svc 18080:8080)
Then PortForwardManager binds strictly to 127.0.0.1:18080 (never 0.0.0.0), opens the tunnel via SPDYOverWebsocketDialer (SPDY fallback), and displays it in :pf and header badge "PF:1"
When Pod "metrics-0" is evicted and EndpointSlices updates to ready Pod "metrics-1"
Then PortForwardManager transitions the tunnel to "Reconnecting", backs off exponentially (500ms..10s), re-resolves "metrics-1", and resumes forwarding on the exact same 127.0.0.1:18080 socket with Reconnects incremented
And switching kube context or exiting kais closes all active tunnels cleanly
```

#### Scenario 8.2: Happy path — Automatic Hubble Relay tunnel & TLS/mTLS (`hubble_flows.go`)
```gherkin
Given KAIS_HUBBLE_RELAY_ADDR is unset, nothing listens on localhost:4245, Service gke-managed-dpv2-observability/hubble-relay exists on port 443 (or 80/4245), and CanI(pods/portforward, create)=true
When :flows or :dash net calls DirectReader.GetFlows
Then DirectReader lazily starts a single supervised loopback port-forward (127.0.0.1:0 -> hubble-relay) via PortForwardManager
And when TLS/mTLS is configured (or port 443 with PEM files / in-memory CanI-gated hubble-relay-client-certs Secret), gRPC dials with credentials.NewTLS(MinVersion: TLS 1.2) without writing PEM bytes to disk
And FlowSnapshot returns Available=true with Source="hubble-grpc (auto-pf)" (or "hubble-grpc+tls (auto-pf)")
```

#### Scenario 8.3: Unauthorized / Security — Loopback-only bind enforcement, `403` port-forward & `--airgapped` Hubble host block
```gherkin
Given a port-forward request specifying bind address "0.0.0.0" or invalid port 0 / 70000
When PortForwardManager.Start validates the request
Then non-loopback bind addresses and out-of-range ports are rejected before opening any listener
Given CanI(pods/portforward, create)=false (403 Forbidden) on hubble-relay namespace
When DirectReader.GetFlows runs without manual localhost:4245
Then GetFlows degrades cleanly with Available=false and an actionable RBAC DegradedReason recommending MCPPresetHubble without retrying in a loop
And under --airgapped, a non-local KAIS_HUBBLE_RELAY_ADDR remains blocked before any TCP dial
```

#### Scenario 8.4: Downstream failure & timeout — Local port already in use & TLS certificate verification failure
```gherkin
Given local port 18080 is already bound by another process OR Hubble Relay presents an untrusted TLS certificate when insecureSkipVerify is false (default)
When PortForwardManager.Start or GetFlows executes
Then port conflict returns an immediate sanitized bind error without starting a reconnect loop
And TLS verification failure fails closed with a clear certificate diagnostic (never silently falling back to plaintext or InsecureSkipVerify)
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram (Mermaid)

```mermaid
flowchart TB
  subgraph Entrypoints["Binaries (cmd_boundary: zero k8s.io / adk / genai)"]
    TUI_BIN["cmd/kais-tui (UseInformers=true)"]
    CLI_BIN["kaiscore/cmd/kais-cli (DirectReader, < 35 MiB)"]
  end

  subgraph UI["internal/tui (tui_boundary: zero k8s / agent / remote)"]
    SUBM["CanvasModel / KopilotModel / OverlayModel (S2)"]
    EXEC_ADAPT["tuiExecAdapter (tea.ExecCommand -> tea.Exec)"]
    SEC_OVL["OverlaySecretDecode (ephemeral, 0 LLM/audit/WS)"]
    SEARCH["Universal / Search (n/N, RE2, predicates)"]
  end

  subgraph Core["kaiscore/pkg (Pure-Go Domain — zero k8s.io/*)"]
    ORCH["pkg/orchestrator (Non-blocking Read-Only Lane + Tier-0 Verbs)"]
    ENG["pkg/engine (ClusterReader, ClusterMutator, RemoteExecutor, PortForwardManager, SnapshotCacheReader, Helm Decoder)"]
    POL["pkg/policy (PolicyGate: observe/--readonly fail-closed, PDB, DryRunAll, AuditStore)"]
    HLT["pkg/health + pkg/graph (Shared SnapshotCache, CronJob->Job->Pod)"]
    CFG["pkg/config (kais.v1alpha1.json + remote.contexts + SSRF/Airgap Guards)"]
  end

  subgraph K8sBoundary["Rule 2 k8s.io Boundary (zero client-go/kubernetes umbrella)"]
    K8S["pkg/k8s (InformerReader, Bounded DirectReader, apidiscovery/v2, ClusterMutator, Hubble TLS/mTLS + Auto-PF)"]
    REM["pkg/remote (rest.Config.Dial SSH/SOCKS5/IAP/SSM/Tailscale, remotecommand Exec/Debug, Auto-Reconnecting PF)"]
  end

  TUI_BIN --> UI
  TUI_BIN --> ORCH
  TUI_BIN --> K8S
  TUI_BIN --> REM
  CLI_BIN --> ORCH
  CLI_BIN --> K8S
  CLI_BIN --> REM

  UI --> ORCH
  UI --> ENG
  EXEC_ADAPT --> ENG
  SEC_OVL -. "DecodeSecretLocal (bypass WorkspaceState)" .-> ORCH

  ORCH --> ENG
  ORCH --> POL
  ORCH --> HLT
  ORCH --> CFG
  HLT --> ENG

  K8S -. "implements engine.*" .-> ENG
  REM -. "implements engine.*" .-> ENG
  TUI_BIN -. "wires DialHook & PortForwardManager" .-> K8S
  CLI_BIN -. "wires DialHook & PortForwardManager" .-> K8S
```

> **Zero-Cycle & `cmd_boundary` Layering Invariant**: `kaiscore/pkg/k8s` and `kaiscore/pkg/remote` MUST NOT import each other, and `cmd/` MUST NEVER import `k8s.io/*`. Entrypoints (`cmd/kais-tui`, `kaiscore/cmd/kais-cli`) construct `remote.NewManager(kubeconfigPath, cfg.Remote, cfg.Airgapped, policyGate, scrubber)` using pure-Go args only (`pkg/remote` resolves per-context `*rest.Config` internally via `clientcmd` / `rest.InClusterConfig` under Rule 2 and applies its own `DialContext`), then inject `remoteMgr.DialHook()` (`func(ctxName string) (func(context.Context, string, string) (net.Conn, error), io.Closer, error)`) and `remoteMgr.PortForwardManager()` (`engine.PortForwardManager`) into `k8s.NewKubeContextManagerWithOptions(...)` and `orchestrator.Dependencies`.

### 3.2 Sequence Diagrams (Complex Flows)

#### Flow A: Scale Data Plane (`apidiscovery.k8s.io/v2`, Watch-Backed `InformerReader` & Singleflight `SnapshotCache`)

```mermaid
sequenceDiagram
  autonumber
  participant TUI as internal/tui (Live Table / :dash net)
  participant ORCH as pkg/orchestrator
  participant SNAP as engine.SnapshotCacheReader
  participant INF as k8s.InformerReader
  participant DISC as restHelper (Aggregated Discovery)
  participant API as kube-apiserver

  TUI->>ORCH: Dispatch(":dash net -n prod")
  ORCH->>SNAP: NewSnapshotCacheReader(activeReader)
  ORCH->>SNAP: health.Runner.RunAnalyzersWithGraph(6 net analyzers)
  par Concurrent Analyzers (worker pool = 4)
    SNAP->>INF: List(pods, "prod") [singleflight coalesced]
    INF->>DISC: DiscoverResourcesContext(ctx)
    DISC->>API: GET /api & /apis (Accept: apidiscovery.k8s.io/v2)
    alt K8s >= 1.26 (200 APIGroupDiscoveryList)
      API-->>DISC: 2 responses (groups, versions, verbs, scope)
    else Legacy K8s < 1.26 or Stale
      DISC->>API: 8-worker bounded GET /api/v1 & /apis/<gv>
      API-->>DISC: APIResourceLists
    end
    alt Watchable GVR & !Secret
      INF->>API: SharedIndexInformer List+Watch (strip managedFields & last-applied)
      API-->>INF: Watch events -> WatchChangeNotifier tick
    else Non-watchable or Secret or SyncTimeout
      INF->>API: DirectReader.ListBounded (MaxItems=5000)
    end
    INF-->>SNAP: immutable []ResourceDoc
  end
  SNAP->>SNAP: graph.Builder.Build(ctx, "prod") [100% cache hit on listed GVRs]
  SNAP-->>ORCH: (HealthReport, *graph.Graph) [1 graph build, 1 NetworkSignals scrape]
  ORCH->>SNAP: Clear() [ephemeral per-run cache dropped]
  ORCH-->>TUI: ViewSpec (:dash net)
```

#### Flow B: Policy-Gated Tier-0 Mutation (`scale`/`delete`/`drain`) vs. Isolated Local Secret Decode (`x`)

```mermaid
sequenceDiagram
  autonumber
  actor Operator
  participant TUI as internal/tui
  participant ORCH as pkg/orchestrator
  participant POL as policy.Gate
  participant K8S as pkg/k8s (ClusterMutator + PDB)

  alt Tier-0 Mutation (:scale / :restart / :delete / :drain / :trigger)
    Operator->>TUI: Press D or :scale deploy/api 5
    TUI->>ORCH: Dispatch(ActionCLI, ":scale deploy/api 5")
    ORCH->>POL: CheckMutation(ctxName, "tier0:scale")
    alt observe mode OR --readonly OR Secret/system-NS delete
      POL-->>ORCH: *policy.DeniedError (0 K8s calls)
      ORCH-->>TUI: Sanitized policy denial
    else propose / auto-safe mode
      ORCH->>K8S: Live non-cached CanI + EvaluatePDBBlockers + DryRunAll
      K8S-->>ORCH: PatchPreview + PDBWarnings
      ORCH->>ORCH: Store single-use pendingTier0 (pinned ctx, epoch, RV, PDB)
      ORCH-->>TUI: ViewDiffConfirmation (PendingConfirmation)
      Operator->>TUI: Explicit approve (a or f for PDB force)
      TUI->>ORCH: Dispatch(ActionConfirm, approved=true)
      ORCH->>ORCH: Resolve pendingTier0 BEFORE DeepAgent; check ctx/epoch/policy/PDB
      ORCH->>K8S: Apply mutation (Patch/Delete/Eviction/CreateJob)
      ORCH->>POL: Append scrubbed AuditRecord (PreApplyYAML for undo)
      ORCH-->>TUI: Applied confirmation + optional RolloutStatus
    end
  else Local-Only Secret Decode (x on Secret row)
    Operator->>TUI: Press x on Secret "prod/app-creds"
    TUI->>ORCH: DecodeSecretLocal(ctx, "prod", "app-creds") [bypasses Dispatch/WorkspaceState]
    ORCH->>K8S: Live non-cached CanI(secrets, get) -> Get(Secret)
    K8S-->>ORCH: Raw Secret doc
    ORCH-->>TUI: Ephemeral LocalSecretDecode ([]byte entries; 0 ViewSpec/Enrich/LLM/Session/Audit values)
    TUI->>TUI: Render OverlaySecretDecode (clear(e.Value) on Esc/q/blur/switch/60s)
  end
```

#### Flow C: Private Transport (`rest.Config.Dial`), In-Process `remotecommand` via `tea.Exec` & Auto-PF Hubble TLS/mTLS

```mermaid
sequenceDiagram
  autonumber
  actor Operator
  participant TUI as internal/tui
  participant REM as pkg/remote
  participant POL as policy.Gate
  participant DIAL as rest.Config.Dial (SSH/SOCKS5/IAP/SSM)
  participant API as Private kube-apiserver

  Operator->>TUI: Press S (:exec) or B (:debug) on Pod
  TUI->>POL: CheckMutation(ctxName, "exec"|"debug") + live CanI
  alt observe OR --readonly OR CanI denied
    POL-->>TUI: DeniedError (TUI never suspends)
  else propose + CanI allowed
    TUI->>TUI: tea.Exec(tuiExecAdapter) [suspends alt-screen & mouse]
    TUI->>REM: Exec / DebugAndAttach(ctx, req, ttyStreams)
    REM->>DIAL: DialContext(ctx, "tcp", apiServerAddr)
    DIAL->>DIAL: SSRF metadata IP check + --airgapped guard + known_hosts
    DIAL->>API: Tunneled TLS connection
    alt K8s >= 1.31 WebSocket accepted
      REM->>API: SPDYOverWebSocket /exec (raw TTY + SIGWINCH)
    else Proxy rejects WebSocket
      REM->>API: Automatic SPDY fallback /exec
    end
    API-->>REM: Stream EOF / exit
    REM->>POL: Append scrubbed AuditRecord (metadata only, 0 TTY bytes)
    REM-->>TUI: Restore terminal -> remoteExecDoneMsg
  end
```

---

### 3.3 Data Models, Schemas & Pure-Go Interface Contracts

#### A. Pure-Go Engine Interfaces (`kaiscore/pkg/engine/` — strictly additive, zero breaking changes to `ClusterReader`)

1. **Bounded List & Watch Notification (`kaiscore/pkg/engine/contracts.go`)**:
   ```go
   // ListOptions extended additively (zero breaking changes to existing struct literals):
   type ListOptions struct {
       Namespace     string `json:"namespace,omitempty"`
       LabelSelector string `json:"labelSelector,omitempty"`
       FieldSelector string `json:"fieldSelector,omitempty"`
       Limit         int64  `json:"limit,omitempty"`    // per-page chunk size (default 500)
       MaxItems      int64  `json:"maxItems,omitempty"` // total item ceiling (0 -> default 5000, max 20000)
   }

   type ListMeta struct {
       Truncated bool `json:"truncated,omitempty"`
       ItemCount int  `json:"itemCount"`
   }

   type BoundedListReader interface {
       ListBounded(ctx context.Context, gvr GVR, opts ListOptions) ([]ResourceDoc, ListMeta, error)
   }

   type WatchChangeNotifier interface {
       WatchVersion(gvr GVR, ns string) uint64
       Subscribe(ctx context.Context, gvr GVR, ns string) <-chan struct{}
   }
   ```
2. **Ephemeral Singleflight `SnapshotCacheReader` (`kaiscore/pkg/engine/snapshot_cache.go`)**:
   ```go
   type SnapshotCacheReader struct { /* singleflight maps over base ClusterReader */ }
   func NewSnapshotCacheReader(base ClusterReader) *SnapshotCacheReader
   func (s *SnapshotCacheReader) Underlying() ClusterReader
   func (s *SnapshotCacheReader) Clear()

   // Optional provider unwrappers preserving exact non-satisfaction on unit-test stubs:
   func AsNodeStatsProvider(r ClusterReader) (NodeStatsProvider, bool)
   func AsNetworkTelemetryProvider(r ClusterReader) (NetworkTelemetryProvider, bool)
   func AsNetworkFlowProvider(r ClusterReader) (NetworkFlowProvider, bool)
   func AsHubbleProbeProvider(r ClusterReader) (HubbleProbeProvider, bool)
   ```
   - `AsNetworkTelemetryProvider` returns a snapshot-cached wrapper **only if** `Underlying()` implements `NetworkTelemetryProvider`, deduplicating `NetworkSignals(ctx, q)` within the run while returning `(nil, false)` for stubs that do not implement it.
3. **Log Streaming & Multi-Pod Contracts (`kaiscore/pkg/engine/contracts.go`)**:
   ```go
   // LogOptions extended additively:
   type LogOptions struct {
       Container     string `json:"container,omitempty"`
       TailLines     int64  `json:"tailLines,omitempty"`
       SinceSeconds  int64  `json:"sinceSeconds,omitempty"`
       Previous      bool   `json:"previous,omitempty"`
       Follow        bool   `json:"follow,omitempty"`
       Timestamps    bool   `json:"timestamps,omitempty"`
       AllContainers bool   `json:"allContainers,omitempty"`
   }

   type LogStreamChunk struct {
       Pod       string    `json:"pod"`
       Container string    `json:"container"`
       Line      string    `json:"line"` // ALWAYS scrubbed via redact.Scrubber before emission
       Timestamp time.Time `json:"timestamp,omitempty"`
       EOF       bool      `json:"eof,omitempty"`
       Err       error     `json:"-"`
   }
   ```
4. **Tier-0 Operational Mutations, PDB & Rollout Interfaces (`kaiscore/pkg/engine/contracts.go`)**:
   ```go
   type DeleteOptions struct {
       DryRun             bool
       GracePeriodSeconds *int64
       PropagationPolicy  string // "Background" | "Foreground" | "Orphan"
   }

   type DrainOptions struct {
       DryRun              bool
       IgnoreDaemonSets    bool
       DeleteEmptyDirData  bool
       Force               bool
       GracePeriodSeconds  *int64
       Timeout             time.Duration
   }

   type DrainResult struct {
       Node         string   `json:"node"`
       Cordoned     bool     `json:"cordoned"`
       EvictedPods  []string `json:"evictedPods,omitempty"`
       SkippedPods  []string `json:"skippedPods,omitempty"`
       BlockedPods  []string `json:"blockedPods,omitempty"`
       DryRun       bool     `json:"dryRun"`
   }

   type ClusterMutator interface {
       Delete(ctx context.Context, gvr GVR, ns, name string, opts DeleteOptions) error
       Create(ctx context.Context, gvr GVR, ns string, obj map[string]any, dryRun bool) (*ResourceDoc, error)
       EvictPod(ctx context.Context, ns, pod string, gracePeriodSeconds *int64, dryRun bool) error
   }

   type PDBEvaluator interface {
       EvaluatePDBBlockers(ctx context.Context, gvr GVR, ns, name, postApplyYAML string) ([]string, bool)
   }

   type RolloutWatcher interface {
       WatchRollout(ctx context.Context, gvr GVR, ns, name string, minGen int64, onProgress func(RolloutStatus)) *RolloutStatus
   }
   ```
5. **Local-Only Secret Decode Struct (NEVER embedded in `ViewSpec` or `WorkspaceState`; mutable `[]byte` for deterministic zeroing)**:
   ```go
   type LocalSecretEntry struct {
       Key        string
       Value      []byte // decoded UTF-8 bytes (nil when Binary=true); mutable so Zero() wipes in place
       Binary     bool
       ByteLength int
       SHA256Hex  string // populated for binary blobs
   }

   type LocalSecretDecode struct {
       Ref     ResourceRef
       Type    string
       Entries []LocalSecretEntry
   }

   func (d *LocalSecretDecode) Zero() // calls clear(e.Value) on every entry and nils Entries
   ```
6. **Pure-Go Remote & Port-Forward Contracts (`kaiscore/pkg/engine/remote.go`)**:
   ```go
   type ExecRequest struct {
       ContextName string
       Namespace   string
       Pod         string
       Container   string
       Command     []string
       TTY         bool
       AttachOnly  bool
   }

   type DebugRequest struct {
       ContextName     string
       Namespace       string
       Pod             string
       TargetContainer string
       Image           string
       Profile         string // "restricted" (default) | "general" | "netadmin"
       Command         []string
   }

   type TTYStreams struct {
       Stdin  io.Reader
       Stdout io.Writer
       Stderr io.Writer
   }

   type RemoteExecutor interface {
       Exec(ctx context.Context, req ExecRequest, streams TTYStreams) error
       Debug(ctx context.Context, req DebugRequest, streams TTYStreams) (ephemeralName string, err error)
   }

   type PortForwardRequest struct {
       ContextName string
       Namespace   string
       TargetKind  string // "pods" | "services"
       TargetName  string
       LocalPort   int    // 0 = OS ephemeral port on 127.0.0.1
       RemotePort  int
       Internal    bool   // true for automatic Hubble Relay tunnel
   }

   type PortForwardInfo struct {
       ID         string    `json:"id"`
       Context    string    `json:"context"`
       Namespace  string    `json:"namespace"`
       Target     string    `json:"target"`
       ResolvedPod string   `json:"resolvedPod,omitempty"`
       LocalAddr  string    `json:"localAddr"` // always 127.0.0.1:<port>
       RemotePort int       `json:"remotePort"`
       Status     string    `json:"status"`    // "Active" | "Reconnecting" | "Stopped" | "Error"
       Reconnects int       `json:"reconnects"`
       StartedAt  time.Time `json:"startedAt"`
       LastError  string    `json:"lastError,omitempty"`
       Internal   bool      `json:"internal,omitempty"`
   }

   type PortForwardManager interface {
       Start(ctx context.Context, req PortForwardRequest) (PortForwardInfo, error)
       Stop(id string) error
       List(contextName string) []PortForwardInfo
       CloseContext(contextName string)
       CloseAll()
   }
   ```
7. **Pure-Stdlib Helm Metadata (`kaiscore/pkg/engine/helm.go`)**:
   - Promotes `DecodeHelmReleaseMetadata(secret ResourceDoc) (*HelmReleaseMeta, bool)` from `health/analyzers_cluster.go:85-129`. Struct allowlists strictly `Name`, `Version`, `Namespace`, `Info.{Status, FirstDeployed, LastDeployed, Description}`, `Chart.Metadata.{Name, Version, AppVersion}`, and manifest `kind`/`metadata.name` summary headers (`ManifestResources []ResourceRef`). `config` (values) is never unmarshaled.
8. **Policy Gate Operational, Session Audit & Tier-0 `Orchestrator` Confirmation Store (`kaiscore/pkg/policy/gate.go`, `kaiscore/pkg/orchestrator/orchestrator.go`)**:
   - `DirectReader.CanI` (`kaiscore/pkg/k8s/direct.go:266-309`): bypasses the 5-minute read cache whenever `isMutatingVerb(verb)` **OR** `gvr.Group == "" && strings.EqualFold(gvr.Resource, "secrets")`, guaranteeing live non-cached SSAR on `DecodeSecretLocal` and Hubble mTLS Secret reads.
   - `Orchestrator` Tier-0 Pending Confirmation Store (`pendingTier0 *tier0PendingOp` guarded by `o.mu`):
     - `handleConfirm` (`orchestrator.go:516-537`) checks `o.pendingTier0` **BEFORE** asserting `o.deepAgent().(engine.ConfirmationAgent)`, so Tier-0 mutations work identically in Tier-0-only mode (`DeepAgent == nil`).
     - Each `tier0PendingOp` pins single-use random `ID` (`t0c-<hex>`), `ContextName`, monotonic `ContextEpoch`, target `GVR`/`ResourceRef`, `ResourceVersion`, `HasPDBBlocker`/`PDBWarnings`, and operation payload (`Patch`/`PatchType` or typed `DeleteOptions`/`DrainOptions`/synthesized `Job`).
     - `syncContext()` (`orchestrator.go:449-481`), `handlePolicyCommand` (`orchestrator.go:1005-1007`), `InvalidatePending`, and `InvalidatePendingIfStale` invalidate and clear `pendingTier0` (recording a scrubbed `"invalidated"` audit entry). On confirm, `handleConfirm` re-checks `liveCtx == pending.ContextName && liveEpoch == pending.ContextEpoch`, `PolicyGate.CheckMutation`, and `if pending.HasPDBBlocker && !act.Confirm.Force`, consumes the ID atomically (single-use), and executes via `PolicyGate.ApplyApprovedPatch` (for `scale`/`restart`/`cordon`/`uncordon`, preserving `ResourceVersion` & `PreApplyYAML` for `kais undo`) or `PolicyGate.ExecuteTier0Operation` (for `delete`/`drain`/`trigger`).
   - `PolicyGate.ExecuteTier0Operation(ctx, reader, clusterContext, action, gvr, ns, name, k8sVerb, fn) (*AuditRecord, error)`: enforces `CheckMutation` (fail-closed in `observe` & `--readonly`), blocks `IsSecretGVR`, blocks deleting **Namespace objects** `v1/namespaces/{default,kube-system,kube-public,kube-node-lease}` and **any object inside** system namespaces `{kube-system,kube-public,kube-node-lease}` (while permitting deleting normal workloads/pods inside `default` under `propose` + confirmation), runs live non-cached `CanI(ctx, ns, gvr, name, k8sVerb)`, executes `fn`, and appends a scrubbed `AuditRecord` (`Model: "tier0-local"`, `Decision: "applied"`).
   - `PolicyGate.RecordSessionAudit(clusterContext, action, decision string, target engine.ResourceRef, detail string) (*AuditRecord, error)`: records scrubbed non-patch events (`"exec"`, `"debug"`, `"port-forward"`, `"secret-decode-local"`) using explicit decision allowlist (`"session-started"`, `"local-read"`, `"denied"`), strictly excluding `"local-read"` and `"session-started"` from `ListUndoable` (`gate.go:479-482`) and never recording TTY transcripts or Secret key names/values.

#### B. `kais.yaml` Schema Extension (`kaiscore/pkg/config/schema/kais.v1alpha1.json`)

Additive optional `remote` top-level object (`additionalProperties: false` everywhere; zero inline credentials/keys/passwords):

```json
{
  "remote": {
    "type": "object",
    "additionalProperties": false,
    "properties": {
      "defaultDebugImage": { "type": "string", "minLength": 1, "maxLength": 256 },
      "hubble": {
        "type": "object",
        "additionalProperties": false,
        "properties": {
          "autoPortForward": { "type": "boolean", "default": true },
          "tls": { "type": "boolean", "default": false },
          "autoCerts": { "type": "boolean", "default": false },
          "caFile": { "type": "string" },
          "certFile": { "type": "string" },
          "keyFile": { "type": "string" },
          "serverName": { "type": "string" },
          "insecureSkipVerify": { "type": "boolean", "default": false }
        }
      },
      "contexts": {
        "type": "object",
        "additionalProperties": {
          "type": "object",
          "required": ["transport"],
          "additionalProperties": false,
          "properties": {
            "transport": { "type": "string", "enum": ["direct", "ssh", "socks5", "gcp-iap", "aws-ssm", "tailscale"] },
            "timeoutSeconds": { "type": "integer", "minimum": 1, "maximum": 60, "default": 15 },
            "ssh": {
              "type": "object",
              "additionalProperties": false,
              "required": ["bastion"],
              "properties": {
                "bastion": { "type": "string", "minLength": 1, "maxLength": 320 },
                "jumpHosts": { "type": "array", "maxItems": 4, "items": { "type": "string", "minLength": 1, "maxLength": 320 } },
                "identityFile": { "type": "string" },
                "knownHostsFile": { "type": "string" }
              }
            },
            "socks5": {
              "type": "object",
              "additionalProperties": false,
              "required": ["address"],
              "properties": {
                "address": { "type": "string", "minLength": 1, "maxLength": 260 },
                "usernameEnv": { "type": "string", "pattern": "^[A-Z_][A-Z0-9_]*$" },
                "passwordEnv": { "type": "string", "pattern": "^[A-Z_][A-Z0-9_]*$" }
              }
            },
            "gcpIAP": {
              "type": "object",
              "additionalProperties": false,
              "required": ["project", "zone", "instance", "remotePort"],
              "properties": {
                "project": { "type": "string", "pattern": "^[a-z][a-z0-9-]{4,29}$" },
                "zone": { "type": "string", "pattern": "^[a-z]+-[a-z0-9]+-[a-z]$" },
                "instance": { "type": "string", "pattern": "^[a-z][a-z0-9-]{0,62}$" },
                "remotePort": { "type": "integer", "minimum": 1, "maximum": 65535 }
              }
            },
            "awsSSM": {
              "type": "object",
              "additionalProperties": false,
              "required": ["target", "remoteHost", "remotePort"],
              "properties": {
                "target": { "type": "string", "pattern": "^(i-[0-9a-f]{8,17}|mi-[0-9a-f]{17})$" },
                "remoteHost": { "type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9.:-]{0,252}$" },
                "remotePort": { "type": "integer", "minimum": 1, "maximum": 65535 },
                "region": { "type": "string", "pattern": "^[a-z]{2}-[a-z]+-[0-9]$" },
                "profile": { "type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$" }
              }
            },
            "tailscale": {
              "type": "object",
              "additionalProperties": false,
              "properties": {
                "socks5Addr": { "type": "string", "pattern": "^(127\\.0\\.0\\.1|localhost|\\[::1\\]):[0-9]{1,5}$", "default": "127.0.0.1:1055" }
              }
            }
          }
        }
      }
    }
  }
}
```

> **Semantic Validation in `kaiscore/pkg/config/{config.go,loader.go}`**:
> - Extend `config.IsCloudMetadataHost` (`config.go:280-283,311-328`) to block `0.0.0.0/8` (`ipv4UnspecifiedPrefix`) and `::` (`unmapped.IsUnspecified()`) alongside `169.254.0.0/16`, `fe80::/10`, `fd00:ec2::254`, `metadata.google.internal`, and `metadata.goog`.
> - Validate `ssh.bastion` / `ssh.jumpHosts` (`[user@]host[:port]` with `user` matching `^[A-Za-z0-9._-]+$`, valid hostname/IP, `port` in `1..65535`, `!IsCloudMetadataHost(host)`), `socks5.address` (`host:port`, `port` in `1..65535`, `!IsCloudMetadataHost(host)`), `awsSSM.remoteHost` (`!IsCloudMetadataHost(remoteHost)` preventing remote EC2 IMDS SSRF), and `tailscale.socks5Addr` (strict loopback-only host + `port` in `1..65535`).
> - Validate `ssh.identityFile`, `ssh.knownHostsFile`, and `hubble.{caFile,certFile,keyFile}` via `os.Lstat` (rejecting symlinks and non-regular files) and enforce `mode & 0o077 == 0` (`0600` or stricter) on private keys (`ssh.identityFile` and `hubble.keyFile`).

#### C. File Impact Map

| Action | Path | Responsibility |
| :--- | :--- | :--- |
| **Create** | `kaiscore/pkg/engine/snapshot_cache.go` | Ephemeral singleflight `SnapshotCacheReader` + `As*Provider` unwrappers |
| **Create** | `kaiscore/pkg/engine/helm.go` | Pure-stdlib `helm.sh/release.v1` safe metadata decoder + `:helm` view formatters |
| **Create** | `kaiscore/pkg/engine/remote.go` | Pure-Go `RemoteExecutor`, `PortForwardManager`, `ExecRequest`, `DebugRequest`, `LocalSecretDecode` |
| **Create** | `kaiscore/pkg/remote/{transport.go,ssh.go,socks5.go,cloud_tunnel.go}` | Pluggable `rest.Config.Dial` hooks with dial-time SSRF/metadata & `--airgapped` guards |
| **Create** | `kaiscore/pkg/remote/{exec.go,debug.go,portforward.go,resize_unix.go,resize_other.go}` | Native `remotecommand` (`SPDYOverWebSocket`+SPDY), `v1.EphemeralContainer` debug, auto-reconnecting loopback PF |
| **Create** | `kaiscore/pkg/orchestrator/{tier0_ops.go,drill.go,logs_stream.go,helm.go}` | Tier-0 mutations (`scale`/`restart`/`delete`/`cordon`/`uncordon`/`drain`/`trigger`), contextual drill-down, multi-pod `-f` log fan-in, `:helm`, `DecodeSecretLocal` |
| **Create** | `internal/tui/{overlay_secret.go,remote_exec.go,search.go}` | Ephemeral `OverlaySecretDecode`, Bubble Tea v2 `tea.ExecCommand` adapter, universal in-pane `/` search (`n`/`N`, RE2, predicates) |
| **Modify** | `kaiscore/pkg/engine/{contracts.go,views.go,firewall_test.go}` | Additive interfaces/options; extend `k8sUmbrellaDenied` to `pkg/remote/` + ban Helm/cloud SDKs in `go.mod` |
| **Modify** | `kaiscore/pkg/config/{config.go,loader.go,schema/kais.v1alpha1.json}` | Extend `IsCloudMetadataHost` (`0.0.0.0/8`, `::`); `RemoteConfig` schema, semantic validation, SSRF/airgap & file-perm/symlink checks |
| **Modify** | `kaiscore/pkg/k8s/{informer.go,direct.go,context.go,discovery.go,client.go,hubble_flows.go}` | Prod `InformerReader` hardening (`MaxItems: 10000` initial-list cap + fallback) & `WatchChangeNotifier`, `ListBounded`, bypass `canICache` for `v1/secrets`, `apidiscovery.k8s.io/v2` + 8-worker fallback, `ClusterMutator`/`PDBEvaluator`/`RolloutWatcher`, Hubble TLS/mTLS + auto-PF |
| **Modify** | `kaiscore/pkg/health/{runner.go,correlator.go,analyzers_cluster.go}` | `SnapshotCacheReader` wiring, `RunWithGraph`/`RunAnalyzersWithGraph`, `CronJob`/`Job` incident collapse, shared `engine.DecodeHelmReleaseMetadata` |
| **Modify** | `kaiscore/pkg/graph/builder.go` | `CronJob -> Job -> Pod` edges (`owns`/`manages`) |
| **Modify** | `kaiscore/pkg/policy/{gate.go,audit.go}` | `ExecuteTier0Operation`, `RecordSessionAudit`, exclude `"local-read"` & `"session-started"` from `ListUndoable` |
| **Modify** | `kaiscore/pkg/orchestrator/{orchestrator.go,router_tier0.go,tier0_verbs.go,dash.go,views_state.go}` | Tier-0 `pendingTier0` confirmation store checked before `DeepAgent` + staleness invalidation, non-blocking read-only dispatch, `:dash net` single-graph reuse, Tier-0 ops routing, `:pf`/`:helm`/`:logs -f` |
| **Modify** | `internal/tui/{model.go,keymap.go,commands.go,stream.go,firewall_test.go}` (coordinating with S2 sub-models) | Non-blocking browsing during AI stream, live core tables + `Esc` re-arm, contextual `Enter`, route `/` and `n`/`N` inside `OverlayHelp`/`OverlayPayload` (`keymap.go:254-268`), collision-free hotkeys, add `pkg/remote` to `tui_boundary` |
| **Modify** | `cmd/kais-tui/{main.go,root.go}`, `kaiscore/cmd/kais-cli/root.go`, `.golangci.yml`, `docs/FEATURE-MAP.md` | Wire `UseInformers=true` + `pkg/remote` `DialHook`/executor/PF; add CLI `logs`, `helm`, `scale`, `restart`, `delete`, `cordon`, `uncordon`, `drain`, `trigger`, `exec`, `debug`, `pf`; add `pkg/remote` to `tui_boundary` |

---

### 3.4 Commands, Hotkeys, Drill-Down Matrix & Binary Size Budget

#### Collision-Free Canvas Hotkey Matrix (Zero Overlap with S1/S2 `keymap.go`)

| Key | Context / Guard | Action | Notes |
| :--- | :--- | :--- | :--- |
| `Enter` | Resource / `:topo` / `:helm` row | Contextual drill-down | `Deploy/STS/DS/RS/Job->Pods`, `CJ->Jobs`, `Pod->Containers->Logs`, `Node->Pods`, `Svc/Ing/Gtw/Route->Pods`, `CRD->Instances`, `Ev->InvolvedObject`, `:topo` cursor node, `:helm->History` |
| `n` / `N` | Any view or `OverlayHelp`/`OverlayPayload` with active `/` query | Next / previous match jump | `keymap.go:254-268` routes `/` + `n`/`N` in `OverlayHelp`/`OverlayPayload` (`Esc` clears search before closing overlay; coordinates with S2 `OverlayModel`) |
| `f` | Log view (`ViewLogAnomaly`) | Toggle live follow (`-f`) | Outside `ViewDiffConfirmation` (`f` remains Force Approve on Diff) |
| `x` | `v1/secrets` row only | Local-only Secret decode | Opens `OverlaySecretDecode`; zero collision with Diff Reject (`x` intercepted first when `hasPendingConfirmation()`) |
| `S` (`shift+s`) | Pod / Container row | Interactive `exec` shell | Gated on `propose` + `!readonly` (`s` stays `CycleSort`) |
| `B` (`shift+b`) | Pod row | Ephemeral debug (`:debug`) | Gated on `propose` + `!readonly` |
| `F` (`shift+f`) | Pod / Service row | Port-forward (`:pf`) | Strictly loopback `127.0.0.1` |
| `R` (`shift+r`) | Deploy / STS / DS row | Rollout restart preview | Gated on `propose` + `!readonly` (`r` stays Refresh) |
| `D` (`shift+d`) | Resource / `:pf` row | Delete preview / stop PF | Gated on `propose` + `!readonly` (`d` stays Describe; `ctrl+d` stays PageDown) |
| `C` / `U` | Node row | Cordon / Uncordon preview | Gated on `propose` + `!readonly` (`c` stays Columns) |
| `T` (`shift+t`) | CronJob row | Manual Job trigger preview | Gated on `propose` + `!readonly` (`t` stays ToggleTopo) |
| `:scale` | Command bar / CLI | Scale replicas (`0..1000`) | Gated on `propose` + `!readonly` (`e`/`E` reserved for S2 topo unfold) |

#### Binary Size Budget Analysis (`bin/kais-cli < 35 MiB`, `CGO_ENABLED=0`, `GOWORK=off`)

- **Measured S1 Baseline (`7364647`)**: `bin/kais-cli = 30,096,978 bytes` (**`28.70 MiB`**); hard ceiling `36,700,160 bytes` (`35.00 MiB`); available headroom = **`6.30 MiB`**.
- **Verified Net-New Transitive Dependencies (`go list -mod=readonly`)**:
  - `k8s.io/client-go/tools/remotecommand` + `k8s.io/client-go/tools/portforward` + `golang.org/x/crypto/ssh` + `golang.org/x/net/proxy` (all 4 modules already present in `kaiscore/go.mod`) add **exactly 20 net-new transitive packages** (`k8s.io/api/core/v1`, `k8s.io/streaming/pkg/...`, `github.com/moby/spdystream`, `golang.org/x/crypto/{blowfish,curve25519}`, `golang.org/x/net/websocket`, `k8s.io/client-go/transport/{spdy,websocket}`).
  - Zero `k8s.io/client-go/kubernetes`, zero `k8s.io/client-go/discovery`, zero `dynamicinformer`, zero `helm.sh/helm/v3`, zero cloud SDKs.
- **Projected `bin/kais-cli` Size**: **`31.5–32.5 MiB`** (`2.5–3.5 MiB` headroom below `35 MiB`), verified by `make build-cli` (`CLI_MAX_MB=35`).

---

## 4. Policy, Security, Firewall & Quality Constraints

### Security Threat Model

| Threat / Vector | Mitigation Enforced by Spec S3 |
| :--- | :--- |
| **Unauthorized cluster mutation or shell access** | `observe` (default) and `--readonly` hard-block `scale`, `restart`, `delete`, `cordon`, `uncordon`, `drain`, `trigger`, `exec`, `attach`, and `debug` via `PolicyGate.CheckMutation` with 0 API calls; live non-cached `CanI` precedes every operation; deleting `v1/secrets`, `v1/namespaces/{default,kube-system,kube-public,kube-node-lease}`, or any object inside `{kube-system,kube-public,kube-node-lease}` is blocked fail-closed (normal resources inside `default` remain deletable under `propose` + confirmation); Tier-0 pending confirmations pin `(contextName, contextEpoch, ResourceVersion)` and invalidate on context/policy switch. |
| **Decoded Secret exfiltration to LLM / session / audit / RAM** | `x` decode runs live non-cached `CanI` (`canICache` bypassed for `v1/secrets`) and uses isolated `DecodeSecretLocal` -> `OverlaySecretDecode` (never `Dispatch`/`ViewSpec`/`WorkspaceState`/`EnrichView`/`SafeProjection`/`JSONLSessionService`), records zero key names or values in `audit.jsonl`, wipes mutable `[]byte` entries via `clear(e.Value)` on close/blur/switch/60s idle, and `InformerReader` excludes `v1/secrets` from long-lived LRU RAM. |
| **SSRF / Cloud metadata theft & DNS rebinding via SSH/SOCKS5/IAP/SSM/Tailscale** | Extended `config.IsCloudMetadataHost` blocks `169.254.0.0/16`, `fe80::/10`, `fd00:ec2::254`, `0.0.0.0/8`, `::` (`IsUnspecified`), `metadata.google.internal`, and `metadata.goog`; every `pkg/remote` `DialContext` validates resolved IPs and dials the pinned validated IP literal directly (defeating DNS rebinding); SSH validates both bastion and remote targets; `awsSSM.remoteHost` enforces strict hostname/IP regex + `!IsCloudMetadataHost`; `tailscale.socks5Addr` is loopback-only. |
| **MITM on SSH bastions or Hubble Relay gRPC** | SSH requires `known_hosts` host-key verification (zero silent `InsecureIgnoreHostKey`); `os.Lstat` rejects symlinks/non-regular files on `identityFile`, `knownHostsFile`, and `hubble.{caFile,certFile,keyFile}`, and rejects `mode & 0o077 != 0` on `ssh.identityFile` and `hubble.keyFile`; Hubble TLS enforces `MinVersion: TLS 1.2` and `InsecureSkipVerify: false` default; in-memory mTLS Secret certs are never written to disk. |
| **Command / flag injection & env credential leak in IAP/SSM tunnels** | Subprocess adapters invoke `exec.CommandContext` directly (never `sh -c`), validate every argument against strict regex patterns (forbidding leading `-` and shell metacharacters), and strip AI/unrelated secrets (`GEMINI_API_KEY`, `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`) from child env. |
| **Accidental LAN exposure via Port-Forward** | `PortForwardManager` binds strictly to `127.0.0.1` (rejecting `0.0.0.0` or non-loopback bind addresses) and tears down all tunnels on context switch or exit. |
| **Airgap boundary violation (`--airgapped`)** | `--airgapped` hard-blocks `gcp-iap` and `aws-ssm` at config validation and dial time, and restricts SSH bastions, SOCKS5 proxies, and Hubble Relay endpoints to `config.IsAllowedAirgappedHost`. |
| **Secret leakage in streaming logs or audit records** | Every streamed log line passes through `redact.Scrubber.ScrubText` inside `pkg/orchestrator` before reaching TUI/CLI; `exec`/`debug` audit logs scrub command arguments and never capture TTY stdin/stdout. |

### Verification & Governance Checklist

- [ ] **Authentication & Access Control**: Live non-cached `CanI` verified before every mutation, eviction, `exec`/`attach`, `debug`, `port-forward`, `DecodeSecretLocal`, and Hubble mTLS Secret fetch; `observe` & `--readonly` fail closed.
- [ ] **Input Validation**: Strict JSON Schema (`additionalProperties: false`) for `remote`, strict RFC 1123 / image-ref / replica bounds (`0..1000`) / port bounds (`1..65535`) / RE2 regex length (`<= 256`) validation before any cluster or network call.
- [ ] **PII & Redaction**: Zero decoded Secret values, private keys, SSH passphrases, Hubble PEM bytes, or raw log secrets in `WorkspaceState`, `SafeProjection`, `audit.jsonl`, `sessions/*.jsonl`, or error messages; canary secret test passes with 0 occurrences.
- [ ] **Architectural Firewalls & Binary Budget**: All 5 `.golangci.yml` `depguard` rules intact (extending `tui_boundary` to block `kaiscore/pkg/remote` and extending `firewall_test.go` `k8sUmbrellaDenied` to `pkg/remote/`); `CGO_ENABLED=0` `bin/kais-cli < 35 MiB`.
- [ ] **Performance & Resilience**: `InformerReader` RSS `<= 250 MiB` on 200-node / 5,000-pod load fixture (`.sdlc/bands.yaml`), TUI redraw `< 100 ms`, bounded log ring (`5,000` lines / `4 MiB`), `<= 8` multi-pod log streams, `<= 8` legacy discovery workers, `go test -race` zero races across concurrent left-pane browsing + Kopilot streaming, `make verify` and `make eval` green.

---

## 5. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] PASSED by `spec-validator` (`0 Blocker, 0 Important, 0 Nit`, Round 2 `<= 3` per `docs/REVIEW.md`)
- **Sign-off**: [x] Approved on 2026-12-09 (`status: approved`)
- **Ready for Stage 3 (Build)**: `docs/plans/YYYY-MM-DD-daily-driver-scale-remote-accelerators-s3-scale-remote-plan.md`
