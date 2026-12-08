---
slug: daily-driver-scale-remote-accelerators
kind: spec
status: approved
---

# Spec S1 (Track A / P0): Live-Cluster Signal Truth, Analyzer Accuracy & Zero-Friction Onboarding

**Linked Intent**: [`docs/intent/2026-12-08-daily-driver-scale-remote-accelerators-intent.md`](../intent/2026-12-08-daily-driver-scale-remote-accelerators-intent.md)  
**Author**: @architect  
**Date**: 2026-12-08  
**Status**: Approved (2026-12-08)  

---

## 1. Overview & Scope

- **Summary**: Eliminate the first-5-minute live-cluster credibility failures and manual YAML setup barriers in `kais` v0.6.0 across seven bounded subsystems:
  1. **Real CFS Throttling & Memory Headroom**: Scrape `CanI(nodes/proxy, get)`-gated kubelet **`/api/v1/nodes/{node}/proxy/metrics/cadvisor`** (Prometheus text format: `container_cpu_cfs_periods_total`, `container_cpu_cfs_throttled_periods_total`, `container_memory_working_set_bytes`, `container_spec_memory_limit_bytes`) with Pod-spec `resources.limits.memory` fallback when kubelet proxy access is denied (`kaiscore/pkg/k8s/direct.go:185-258`, `kaiscore/pkg/signals/collector.go:68-105`, `kaiscore/pkg/signals/compute.go:14-37`, `kaiscore/pkg/orchestrator/dash.go:32-96`). Surface opt-in unavailability flags (`CFSDataUnavailable`, `MemoryHeadroomUnavailable`) rendering `"n/a"` honestly without breaking legacy zero-valued struct literals.
  2. **Deterministic Analyzer Accuracy**: Fix `quota_limits` to parse Kubernetes CPU, memory/storage, and count quantities properly instead of `strconv.ParseFloat` and optionally audit `LimitRange` without adding `limitranges` to `RequiredGVRs()` (`kaiscore/pkg/health/analyzers_network.go:179-233`, `kaiscore/pkg/health/runner.go:312-326`); prevent `networking_policy` from flagging healthy selector Services Critical when `EndpointSlices` listing returns an error (`kaiscore/pkg/health/analyzers_network.go:43-77`); classify `exitCode == 139` (`SIGSEGV`) and generic `exitCode == 137` (`SIGKILL`) distinctly from `OOMKilled` across both `lastState.terminated` and `state.terminated` in `pod_crash_oom` (`kaiscore/pkg/health/analyzers_workload.go:45-55`).
  3. **Accurate Lifecycle, Multi-Container & Tier-0 Log Inspection**: Window `OOMCount24h` by termination `finishedAt` within 24h (counting `reason == "OOMKilled"`), normalize `RestartVelocityPerHr` by pod age (`kaiscore/pkg/signals/cfs.go:44-100`, `kaiscore/pkg/signals/collector.go:62-66`), auto-select failing or non-sidecar containers ahead of `spec.containers[0]` (`kaiscore/pkg/signals/collector.go:205-260`, `kaiscore/pkg/orchestrator/tier0_verbs.go:402-407,510-523`), and wire Tier-0 `:logs` flags (`-p`/`--previous`, `--since`, `--tail`) with strict unknown-flag rejection and TUI Stage-2 palette parity.
  4. **Functional `upgrade-check --target-version`**: Validate `--target-version` strictly before cluster calls and propagate it from CLI and Tier-0 `:upgrade-check` into `upgradeReadinessAnalyzer` (`kaiscore/cmd/kais-cli/root.go:353-368`, `kaiscore/pkg/health/upgrade.go:14-144`) to evaluate control-plane multi-minor jump, kubelet skew against target minor, and version-gated API removals.
  5. **Closed-Grammar Read-Only MCP Filter**: Keep `isUnsafeMCPTool` as a fail-closed ASCII + `ToolAnnotations` + full 98-token `unsafeMCPToolTokens` denylist filter (preserving `resolve` as blocked for PagerDuty and keeping neutral non-denylisted tool names allowed), while carving out two closed, context-safe token exemptions for read-only `sync` inspection (e.g., `get_sync_status`) and read-only PromQL/LogQL/observability queries (`kaiscore/pkg/agent/mcp_filter.go:37-91`).
  6. **Zero-Friction Onboarding, `init`/`doctor` & Authenticated `models --check`**: Keep `config.Load()` pure (`AutoBootstrap: false` default) and enable opt-in ambient env-var / loopback Ollama `/api/tags` profile bootstrap strictly on AI-capable production paths with injectable probe seams (`kaiscore/pkg/config/loader.go:119-194`); surface multi-line unconfigured guidance in the TUI Kopilot drawer fitting default `innerW <= 43` (`internal/tui/model.go:4608-4615`); add symlink-safe atomic `init` and shared `kaiscore/pkg/doctor` subcommands to both `kais` and `kais-cli`; replace unauthenticated HTTP `HEAD` in `models --check` (`kaiscore/pkg/agent/decision.go:337-354`, `kaiscore/pkg/agent/runtime.go:767-802`) with a redirect-refusing, SSRF-guarded, per-provider authenticated probe matrix.
  7. **Dash SRE Signal Hygiene, Webhook Precision, Calibrated Scoring & Finding Timestamps**: Categorize findings (`runtime`, `posture`, `upgrade`) and focus default `:dash sre` / `kais-cli dash sre` on runtime operational health with an explicit `--all` opt-in while leaving `:health`, `:dash net`, and `upgrade-check` unchanged (`kaiscore/pkg/orchestrator/dash.go:20-31`, `kaiscore/pkg/orchestrator/router_tier0.go:20-170`, `kaiscore/cmd/kais-cli/root.go`); deduplicate and risk-gate `k8s_upgrade_readiness` webhook checks (`kaiscore/pkg/health/upgrade.go:106-141`); calibrate `ComputeScore`, collapse workload-to-pod `Correlate` incidents, and deduplicate critical pods (`kaiscore/pkg/health/correlator.go:13-91`, `kaiscore/pkg/engine/views.go:20-62,300-356`); and extract real Kubernetes `ObservedAt` timestamps (`kaiscore/pkg/health/runner.go:54-80,264-276`, `kaiscore/pkg/health/analyzers_workload.go`, `kaiscore/pkg/health/analyzers_network.go`, `kaiscore/pkg/health/analyzers_cluster.go`, `kaiscore/pkg/health/analyzers_dpv2.go`) rendered via a sortable `AGE` column with balanced TUI `MESSAGE` column weighting (`kaiscore/pkg/engine/contracts.go:253-263`, `kaiscore/pkg/engine/tables.go:550-616`, `internal/tui/views.go:444-481`).
- **Target Users**: Kubernetes SREs and platform engineers running `kais` or `kais-cli` on GKE Standard, GKE Autopilot, EKS, AKS, bare-metal, and air-gapped clusters.
- **In Scope**: Track A (P0) across `kaiscore/pkg/{engine,k8s,signals,health,config,agent,orchestrator,doctor,redact}`, `kaiscore/cmd/kais-cli`, `cmd/kais-tui`, and `internal/tui`.
- **Out of Scope**:
  - Track B (P1.5 TUI sub-model refactor, scrollable `?` Help & `:dash topo` dynamic unfolding / cursor-following windowing) — deferred to Spec S2.
  - Track C (P1 `InformerReader` production wiring, Aggregated Discovery, live log `-f`, drill-downs, Tier-0 mutations, `kaiscore/pkg/remote` exec/debug/auto-PF) — deferred to Spec S3.
  - Track D (P1.6 Unified GPU & GKE TPU signals) — deferred to Spec S4.
  - `kais-cli logs` subcommand, P2 (GitOps PR diffing, Vertex AI/ADC, `kais-cli mcp` server), and P3 (behavioral LLM evals).

### Alternatives Considered

| Alternative | Decision | Rationale |
| :--- | :--- | :--- |
| **Opportunistic `CanI(nodes/proxy, get)` kubelet `/metrics/cadvisor` Prom scraper + Pod-spec memory limit fallback + optional `NodeStatsProvider` interface** | **Chosen** | Upstream Kubernetes kubelet `/stats/summary` omits raw CFS period/throttled counters (`k8s.io/kubelet/pkg/apis/stats/v1alpha1.CPUStats`); `/metrics/cadvisor` exposes CFS periods/throttled, working set, and memory limit in one bounded Prometheus text scrape (reusing `dpv2_metrics.go`'s pure-Go parser pattern) while preserving all existing `ClusterReader` stubs. |
| **Scrape kubelet `/stats/summary` JSON with `nodes/stats` RBAC** | **Rejected** | `/stats/summary` exposes zero CFS throttling counters, and kube-apiserver authorizes `/api/v1/nodes/{node}/proxy/*` strictly via `nodes/proxy` (`get`), not `nodes/stats`. |
| **Positive-boolean `CFSDataAvailable` / `MemoryHeadroomAvailable` fields on `AppPerformanceReport`** | **Rejected** | Zero-valued `false` breaks legacy struct literals in `internal/tui/views_test.go:288-324` (`TestRenderPerformanceCanvas`) and coupling to `len(DegradedSources) > 0` fails to show `"n/a"` on healthy Pods without memory limits. Opt-in `CFSDataUnavailable` / `MemoryHeadroomUnavailable` defaults cleanly to `false`. |
| **Default `AutoBootstrap=true` inside `config.Load()`** | **Rejected** | Injects unsolicited loopback HTTP probes into offline commands (`audit`, `sessions`, `undo --list`, `models --check=false`) and breaks hermetic CLI/TUI/config tests when `ANTHROPIC_API_KEY` or local Ollama is present on the host. |
| **Allowlist-only MCP tool filter or unguarded `resolve` / `execute_query` relaxation** | **Rejected** | Allowlist-only breaks 11 existing neutral test tools (`compute_metrics`, `dump_env`); allowing `resolve` exposes PagerDuty `resolve_incident`; allowing unscoped `execute_query` on `MCPPresetCustom` exposes SQL DML/DDL writes. |
| **Write `~/.config/kais/kais.yaml` automatically on first launch** | **Rejected** | Unexpected disk mutation on a read-only CLI/TUI launch violates least surprise; ephemeral in-memory bootstrap has zero disk side effects while explicit `init` writes symlink-safe `0600` config. |
| **Additive `Finding.ObservedAt *time.Time` + `Finding.Category` (default `""` -> `runtime`) + runtime-focused `:dash sre` (`--all` opt-in)** | **Chosen** | Preserves `Finding.Timestamp` JSON compatibility, keeps legacy zero-value test fixtures intact, avoids fabricating `"0s"` ages on static posture checks (renders `"static"`/`"-"`), and avoids wasting cluster-wide webhook/CRB/Hubble API calls on every 5s `:dash sre` tick while leaving `:health`, `:dash net`, and `upgrade-check` untouched. |
| **Replace `Finding.Timestamp` in-place or remove `k8s_upgrade_readiness`/`dpv2_observability_readiness` from `health.Runner.Run()`** | **Rejected** | Replacing `Timestamp` breaks scan-time JSON consumers and makes static posture checks show zero-epoch or fake `"0s"`; removing analyzers from `Runner.Run()` breaks full `:health` audits and `kaiscore/pkg/health/health_test.go:370,1029`. |

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: Real CFS Throttling & Memory Headroom Telemetry (cAdvisor + Pod Limits)

**As an** SRE running `:perf`, `:dash compute`, or `kais-cli perf` on a live cluster  
**I want** genuine CPU CFS throttling and container memory headroom metrics with honest `"n/a"` degradation  
**So that** I never make scaling decisions based on silent `0.0%` CFS or `100.0%` headroom placeholders.

#### Scenario 1.1: Happy path — kubelet `/metrics/cadvisor` available
```gherkin
Given a cluster where cluster-scoped CanI(ns="", resource="nodes/proxy", verb="get") is allowed and GET /api/v1/nodes/{node}/proxy/metrics/cadvisor returns Prometheus text with container_cpu_cfs_periods_total=100, container_cpu_cfs_throttled_periods_total=25, container_memory_working_set_bytes=805306368 (768 MiB), and container_spec_memory_limit_bytes=1073741824 (1 GiB) for a target Pod
When Collector.AnalyzeWorkload or Collector.AnalyzeNamespaceCompute runs
Then AppPerformanceReport and WorkloadComputeRow report CFSDataUnavailable=false with CFSThrottlePct=25.00
And MemoryHeadroomUnavailable=false with MemoryHeadroomPct=25.00
And on a subsequent scrape on the same node with periods=200 and throttled=75, CFSThrottlePct reflects the windowed delta (50/100 = 50.00%) while falling back to cumulative ratio on counter reset or single-shot CLI runs
And DegradedSources contains no kubelet cAdvisor warning
```

#### Scenario 1.2: RBAC forbidden (`nodes/proxy` denied on GKE Autopilot) + Pod-spec memory limit fallback + unbounded Pods
```gherkin
Given a cluster where CanI(ns="", resource="nodes/proxy", verb="get") returns allowed=false (or HTTP 403 Forbidden), metrics.k8s.io/v1beta1 reports container memory usage 768 MiB, Pod A sets spec.containers[0].resources.limits.memory="1Gi", and Pod B sets no memory limit
When Collector.AnalyzeWorkload and AnalyzeNamespaceCompute run
Then CFSDataUnavailable is true and DegradedSources records a scrubbed kubelet nodes/proxy RBAC notice recommending MCPPresetPrometheus
And Pod A reports MemoryHeadroomUnavailable=false with MemoryHeadroomPct=25.00 computed from metrics-server usage against Pod spec memory limits
And Pod B reports MemoryHeadroomUnavailable=true (even if DegradedSources is empty)
And TUI PerformanceCanvasView, TUI extractPerformanceCopy, :dash compute (suppressing HasBar), and CLI table/md renderers display "n/a" for unavailable CFS or memory headroom
```

#### Scenario 1.3: Backward compatibility with `Metrics()`-supplied counters & non-`NodeStatsProvider` stubs
```gherkin
Given a ClusterReader that does NOT implement NodeStatsProvider (such as unit-test fakes) OR populates ContainerMetrics.{CFSPeriods,CFSThrottled,WorkingSetBytes,MemoryLimitBytes} directly in Metrics()
When Collector.AnalyzeWorkload runs
Then pre-populated Metrics() CFS and memory headroom values are preserved with CFSDataUnavailable=false and MemoryHeadroomUnavailable=false
And no kubelet cAdvisor DegradedSources entry is appended when ClusterReader does not implement NodeStatsProvider
```

#### Scenario 1.4: Invalid node name (SSRF guard), timeout, oversized payload, redirect, or transient `CanI` error
```gherkin
Given a call to NodeStats with an invalid node name (e.g. "http:worker-1:2379", "worker-1:10255", or ".."), OR a node whose /metrics/cadvisor times out (> 2s), exceeds 2 MiB, returns HTTP 302 redirect, or fails when CanI returns a transient 5xx error
When DirectReader.NodeStats executes with bounded limits (<= 8 unique nodes, <= 4 concurrent scrapes, <= 2s per-node timeout, <= 5s total budget, <= 2 MiB body cap)
Then invalid node names are rejected before URL construction with zero HTTP requests
And 3xx redirects are refused, transient CanI errors are reported separately from RBAC denial, failing nodes do not cancel healthy nodes, and DegradedSources records a bounded scrubbed diagnostic
```

---

### Story 2: Deterministic Analyzer Accuracy (`quota_limits`, `networking_policy`, `pod_crash_oom`)

**As a** platform operator running `:health` or `kais-cli health`  
**I want** accurate quota utilization math, clean `EndpointSlices` error handling, and distinct `SIGSEGV` vs `OOMKilled` diagnostics  
**So that** real quota exhaustion is caught and RBAC errors never trigger false-positive Service outages.

#### Scenario 2.1: `quota_limits` parses CPU, memory/storage, and count quantities plus optional `LimitRange`
```gherkin
Given a namespace with a ResourceQuota where hard/used include limits.cpu ("1800m"/"2"), limits.memory ("3600Mi"/"4Gi"), requests.storage ("900Gi"/"1Ti"), and pods ("9"/"10"), plus a LimitRange whose Container max memory ("512Mi") is below a Pod container request ("1Gi")
When quota_limits analyzes the namespace
Then quota_limits emits SeverityWarning findings for each >= 85% resource showing original Kubernetes quantities (e.g. "1800m/2", "3600Mi/4Gi", "900Gi/1Ti", "9/10")
And quota_limits emits a finding for the LimitRange violation when listing limitranges succeeds
And when listing limitranges returns 403 Forbidden or 404 NotFound, quota_limits still executes ResourceQuota and BestEffort Pod checks cleanly (GVRLimitRanges is NOT in RequiredGVRs())
```

#### Scenario 2.2: `networking_policy` distinguishes `EndpointSlices` error from legitimate empty slice
```gherkin
Given a namespace with 5 selector Services where listing discovery.k8s.io/v1 EndpointSlices returns 403 Forbidden or API error
When networking_policy analyzes the namespace
Then networking_policy does NOT emit "Service Zero Ready Endpoints" Critical findings for those Services
And emits a single SeverityInfo diagnostic noting EndpointSlices inspection was unavailable
When listing EndpointSlices succeeds (err == nil) with 0 ready endpoints for a selector Service
Then networking_policy still emits "Service Zero Ready Endpoints" SeverityCritical
```

#### Scenario 2.3: `pod_crash_oom` distinguishes `SIGSEGV` (`139`), `OOMKilled`, and generic `SIGKILL` (`137`) across `lastState` and `state`
```gherkin
Given Pods with container terminations in either lastState.terminated OR state.terminated (e.g. restartPolicy: Never / Job pods): exitCode=139 (reason="Error"), exitCode=137 (reason="OOMKilled"), and exitCode=137 (reason="Error")
When pod_crash_oom analyzes the namespace
Then exitCode=139 emits "Container Segmentation Fault (SIGSEGV)" (not "OOMKilled")
And reason="OOMKilled" emits "OOMKilled"
And exitCode=137 with reason!="OOMKilled" emits "Container Killed (SIGKILL / Possible OOM)" with accurate remediation guidance
```

---

### Story 3: 24h-Windowed OOMs, Multi-Container Selection & Tier-0 Log Flags

**As an** on-call engineer inspecting CrashLooping or Istio-injected Pods  
**I want** accurate 24h OOM counts, automatic selection of the failing app container over sidecars, and Tier-0 `--previous` / `--since` / `--tail` log controls  
**So that** I see real crash logs immediately instead of healthy Envoy sidecar logs.

#### Scenario 3.1: 24h `finishedAt` OOM windowing, `OOMKilled`-only counting, and pod-age restart velocity
```gherkin
Given Pod A created 2 hours ago with 4 restarts whose container lastState.terminated has reason="OOMKilled" and finishedAt 10 minutes ago, Pod B created 30 days ago with 10 restarts whose last OOMKilled finishedAt was 10 days ago, and Pod C whose terminated state has exitCode=137 and reason="Error" (non-OOM SIGKILL)
When ExtractPodLifecycleStatsAt(pods, now) and Collector.AnalyzeWorkload run
Then Pod A contributes 1 OOM event within the 24h window and RestartVelocityPerHr is normalized by pod age (restarts / max(podAgeHours, 1.0))
And Pod B's 10-day-old OOM and Pod C's non-OOM SIGKILL do NOT increment OOMCount24h
And when legacy fixtures omit finishedAt or CreatedAt, ExtractPodLifecycleStats preserves its exported signature, counts OOMKilled containers without finishedAt conservatively as 1 (or updated fixtures carry explicit RFC3339 timestamps), and falls back to /24.0 when CreatedAt is zero
```

#### Scenario 3.2: Multi-container priority selection (failing & non-sidecar first)
```gherkin
Given a Pod whose spec.containers order is ["istio-proxy", "payments-api"] where "istio-proxy" is Ready and "payments-api" is in CrashLoopBackOff
When ":logs <pod>" (without -c) or Collector.AnalyzeWorkload fetches container logs
Then container selection prefers unhealthy/restarting non-sidecar containers ("payments-api") ahead of healthy known sidecars ("istio-proxy", "linkerd-proxy", "envoy", "cloud-sql-proxy", "datadog-agent", "fluent-bit", "otel-collector")
And falls back cleanly to spec.containers[0] when all containers are healthy and no sidecar heuristic applies
```

#### Scenario 3.3: Tier-0 `:logs` flags (`-p`/`--previous`, `--since`, `--tail`), strict unknown-flag rejection & TUI palette
```gherkin
Given a CrashLoopBackOff Pod "api-1" in namespace "prod"
When the operator runs ":logs api-1 -p --since 10m --tail 500"
Then Orchestrator passes LogOptions{Previous: true, SinceSeconds: 600, TailLines: 500} to ClusterReader.PodLogs
And scrubbed log tail retains up to the requested 500 lines (subject to the 32 KiB scrubbed byte cap), while omitting --tail preserves the 200-line default
And typing ":logs --since 10m <Tab>" or ":logs --tail 500 <Tab>" in the TUI command palette preserves Stage-2 pod target completion
When the operator runs ":logs api-1 --since 500ms", ":logs api-1 --since 999h", ":logs api-1 --tail 0", ":logs api-1 --tail 5000", or ":logs api-1 --bogus"
Then Orchestrator rejects the command immediately with a clear validation error and zero API calls (while keeping bare "-" valid for ":ns -")
```

---

### Story 4: Functional `upgrade-check --target-version`

**As a** cluster administrator planning a Kubernetes upgrade  
**I want** `kais-cli upgrade-check --target-version 1.34` and `:upgrade-check --target-version 1.34` to evaluate skew and API removals against `1.34`  
**So that** I catch blockers specific to the target release before starting the upgrade.

#### Scenario 4.1: Target version skew, multi-minor jump, and version-gated API removal evaluation
```gherkin
Given a cluster running control-plane v1.32 with a node pool at kubelet v1.31 and a Helm release using an API removed at or before minor 34
When the operator runs "kais-cli upgrade-check --target-version 1.34" or ":upgrade-check --target-version v1.34"
Then upgradeReadinessAnalyzer validates kubelet minor skew against target minor 34 (flagging v1.31 -> v1.34 skew=3 > 2 as SeverityCritical)
And flags multi-minor control-plane jump (1.32 -> 1.34 jump=2 > 1) as SeverityCritical
And flags deprecated APIs whose removal minor <= target minor 34 (while evaluating against current+1 when --target-version is omitted)
And ViewSpec.Subtitle displays "Target v1.34" exactly once (no double prefixing)
```

#### Scenario 4.2: Invalid or downgrade `--target-version` rejected before cluster calls
```gherkin
Given the operator runs "kais-cli upgrade-check --target-version not-a-version", "--target-version v1.34.2", "--target-version 2.0", or "--target-version 1.30" against a v1.32 cluster
When CLI or Tier-0 parser validates syntax upfront (before cluster dispatch) and analyzer checks targetMinor > currentMinor
Then malformed versions fail fast with expected format "1.XX" or "v1.XX" and zero cluster calls
And targetMinor <= currentMinor fails cleanly with an explicit non-upgrade validation finding/error
```

---

### Story 5: Closed-Grammar Read-Only MCP Filter

**As an** SRE connecting Prometheus, Loki, ArgoCD, or PagerDuty read-only MCP servers  
**I want** legitimate read-only tools like `get_sync_status` and `prometheus_execute_query` to work while all mutating tools stay unconditionally blocked  
**So that** Kopilot can query external observability systems with zero read-only security regression.

#### Scenario 5.1: Closed exemptions pass while `resolve`, write compounds, and unscoped SQL queries stay blocked
```gherkin
Given MCP servers exposing tools with nil ToolAnnotations:
  - ArgoCD / generic: "get_sync_status", "list_sync_history", "compute_metrics", "dump_env", "sync_application", "get_and_sync", "get_sync_and_delete", "resolve_incident", "get_and_restart"
  - Prometheus / Loki preset: "execute_query", "run_query", "prometheus_execute_query", "run_promql_query", "execute_query_write", "run_query_delete", "execute_shell"
  - Custom preset: "execute_query", "run_promql_query"
When MCP discovery and BeforeToolCallback evaluate isUnsafeMCPTool with server preset context
Then "get_sync_status", "list_sync_history", "compute_metrics", "dump_env", "prometheus_execute_query", and "run_promql_query" are permitted
And "execute_query" / "run_query" are permitted on Prometheus/Loki/Hubble presets (or when ToolAnnotations.ReadOnlyHint=true and DestructiveHint!=true) and BLOCKED on Custom presets with nil annotations
And "sync_application", "get_and_sync", "get_sync_and_delete", "resolve_incident", "get_and_restart", "execute_query_write", "run_query_delete", and "execute_shell" are unconditionally BLOCKED
```

#### Scenario 5.2: Explicit `ToolAnnotations` and ASCII hygiene always take fail-closed precedence
```gherkin
Given any MCP tool (including "get_sync_status" or "run_promql_query") whose ToolAnnotations set readOnlyHint=false OR destructiveHint=true, OR whose name contains non-ASCII/control characters
When isUnsafeMCPTool evaluates the tool
Then the tool is unconditionally blocked regardless of its name or server preset
```

---

### Story 6: Zero-Friction AI Onboarding, `init`/`doctor` & Authenticated `models --check`

**As a** new `kais` user with `GEMINI_API_KEY`, `ANTHROPIC_API_KEY`, or local Ollama already running  
**I want** Kopilot to work out of the box, clear `init` / `doctor` commands, and truthful authenticated `models --check` diagnostics  
**So that** I can start triaging clusters in 30 seconds without hand-debugging `kais.yaml`.

#### Scenario 6.1: Opt-in ambient env-var / loopback Ollama `/api/tags` auto-bootstrap (zero disk writes, pure offline commands)
```gherkin
Given no ~/.config/kais/kais.yaml exists (or kais.yaml declares zero ai.profiles)
When an AI-capable production entrypoint calls config.Load with AutoBootstrap=true (never on offline commands audit, sessions, undo --list, models --check=false, or Tier-0-only CLI commands):
  - If effective cfg.Airgapped is false and GEMINI_API_KEY or GOOGLE_API_KEY is set -> synthesize ephemeral "auto-gemini" (model "gemini-3.8-flash")
  - Else if effective cfg.Airgapped is false and ANTHROPIC_API_KEY is set -> synthesize ephemeral "auto-anthropic" (model "claude-sonnet-5")
  - Else if loopback Ollama probe (GET http://127.0.0.1:11434/api/tags, loopback IP dialer, zero redirects, <= 300ms, <= 64 KiB) returns >= 1 installed model -> synthesize ephemeral "auto-ollama" (first sorted installed model)
Then zero files are written to disk, effective cfg.Airgapped (YAML airgapped: true OR --airgapped) strictly blocks cloud env-var synthesis, and unit tests using default LoadOptions.AutoBootstrap=false or injectable probe stubs remain 100% hermetic
```

#### Scenario 6.2: Honest wrapped unconfigured TUI Kopilot drawer
```gherkin
Given no configured or auto-bootstrapped AI profile (S2Label == "" or "unconfigured") or a disabled S2 profile due to missing API key
When "kais" renders the empty Kopilot transcript at default 120-col split width (right innerW ~ 43)
Then the TUI does NOT display "Kopilot ready. Press 'i' to ask a cluster question"
And renders concise multi-line wrapped copy fitting <= 43 cols without clipping ("Tier-0 mode (no AI model configured).", "Set GEMINI_API_KEY / ANTHROPIC_API_KEY", "or run 'kais init'. Press ':' for cmds.")
And when an active S2Label is configured, the existing "Kopilot ready..." copy remains intact
```

#### Scenario 6.3: Symlink-safe `init` and bounded, redacted `doctor` across `kais` and `kais-cli`
```gherkin
Given a user runs "kais init [--config <dir>] [--force]" or "kais-cli init [--config <dir>] [--force]"
When target config dir is created with mode 0700 and target kais.yaml is checked via os.Lstat
Then symlinks or non-regular files at the target path are unconditionally rejected (even with --force)
And without --force, kais.yaml is created exclusively via O_CREATE|O_EXCL at mode 0600 (failing non-destructively if it already exists); with --force, atomic temp-file + Sync + Rename writes schema-valid v1alpha1 YAML containing apiKeyEnv names only (zero raw keys)
When a user runs "kais doctor [--format table|json|md]" or "kais-cli doctor [--format table|json|md]"
Then doctor executes within a <= 10s overall timeout, checks kubeconfig/context via KubeContextManager (zero server URL/token/cert leakage), cluster RBAC/metrics-server/kubelet-proxy capability, configured/bootstrapped AI profile auth, HTTP MCP via hardened redirect/SSRF-guarded client, stdio MCP via binary LookPath + envFrom presence (without spawning unsandboxed shells), and user SKILL.md via os.Root loader, returning exit 1 if any check is "fail" (exit 0 on pass/warn/skip)
```

#### Scenario 6.4: Hardened per-provider authenticated `models --check`
```gherkin
Given configured profiles across gemini, gemini-decision, anthropic, and openai-compat
When CheckConfiguredModels / CheckConfiguredModelsWithKeys probes each profile with a hardened HTTP client (3xx redirects refused, metadata IPs 169.254.169.254/fd00:ec2::254 blocked at dial time, non-local IPs blocked under airgapped, 3s timeout, header-only auth with zero ?key= query params)
Then unset API keys on non-local profiles fail immediately with Healthy=false ("missing <ENV_VAR>") and zero network calls
And HTTP 401/403/404/405/429/5xx/3xx return Healthy=false with sanitized diagnostics (never echoing raw upstream bodies or API keys)
And HTTP 200 (including empty-body 200 on keyless loopback openai-compat) returns Healthy=true with measured LatencyMs
```

---

### Story 7: Dash SRE Signal Hygiene, Webhook Precision, Calibrated Scoring & Finding Timestamps

**As an** on-call SRE triaging an active namespace incident with `:dash sre` or `kais-cli dash sre`  
**I want** `:dash sre` to surface real runtime outages without benign webhook or static posture noise, accurate calibrated health/incident/pod counts, and real Kubernetes `AGE` timestamps  
**So that** one failing deployment never gets buried under 56 webhook warnings at `0/100` health with zero idea when the failure began.

#### Scenario 7.1: Runtime-focused `:dash sre` default vs `:dash sre --all`, `:health`, `:dash net`, and `upgrade-check`
```gherkin
Given a cluster with 1 crashing Deployment/Pod in namespace "chaos-boss", cluster-wide k8s_upgrade_readiness webhooks, security_posture findings, dpv2_observability_readiness NetworkLogging posture, and mixed-analyzer posture findings (BestEffort QoS Pod, Orphaned Released PV, NetworkPolicy Default-Deny Ingress/Egress)
When the operator runs ":dash sre -n chaos-boss" or "kais-cli dash sre -n chaos-boss"
Then Orchestrator executes Runner.RunRuntime(ctx, "chaos-boss") skipping k8s_upgrade_readiness, security_posture, and dpv2_observability_readiness
And mixed-analyzer posture findings are filtered from the default runtime table while ViewSpec.Subtitle displays the hidden advisory count and ":dash sre --all" hint
When the operator runs ":dash sre --all -n chaos-boss" or "kais-cli dash sre --all -n chaos-boss"
Then Orchestrator executes full Runner.Run(ctx, "chaos-boss") displaying runtime, posture, and upgrade findings
And ":health", "kais-cli health", ":dash net" (including dpv2_observability_readiness), and "upgrade-check" preserve their full existing analyzer coverage
```

#### Scenario 7.2: Deduplicated, risk-accurate `k8s_upgrade_readiness` webhook inspection
```gherkin
Given a MutatingWebhookConfiguration or ValidatingWebhookConfiguration with 20 failurePolicy="Fail" sub-rules targeting non-core CRDs (such as kueue.x-k8s.io, monitoring.googleapis.com, or cert-manager.io) OR explicitly excluding kube-system via namespaceSelector
When upgradeReadinessAnalyzer inspects Admission Webhooks
Then zero "Admission Webhook Fail-Closed" warnings are emitted for those benign rules
And if a webhook's clientConfig.service has 0 ready endpoints or an expiring caBundle (< 30d), upgradeReadinessAnalyzer still emits SeverityCritical
Given a WebhookConfiguration with multiple failurePolicy="Fail" sub-rules matching core control-plane resources — apiGroups "" or "*" covering pods, nodes, namespaces, endpoints, services, events, secrets, configmaps, or "*"; "apps" or "*" covering deployments, daemonsets, replicasets, statefulsets, or "*"; "discovery.k8s.io" or "*" covering endpointslices or "*"; "coordination.k8s.io" or "*" covering leases or "*" (stripping "/subresource" suffixes; or omitted rules on minimal legacy fixtures) — without kube-system exclusion
When upgradeReadinessAnalyzer inspects the configuration
Then it emits at most ONE aggregated "Admission Webhook Fail-Closed" finding per WebhookConfiguration with a unique Finding.ID (including ref.Resource to disambiguate same-name Validating vs Mutating configurations) listing the risky rule count and up to 3 sub-webhook names
And at most ONE "Webhook CA Bundle Expiring" finding per WebhookConfiguration using the earliest expiring notAfter
And when EndpointSlices listing fails with 403 Forbidden or API error during backend HA inspection, upgradeReadinessAnalyzer degrades cleanly without emitting false-positive zero-endpoint Critical alerts
```

#### Scenario 7.3: Capped scoring, runtime-only incident correlation, workload root collapse & unique critical pods
```gherkin
Given a HealthReport containing 1 broken Deployment (ProgressDeadlineExceeded) owning 1 CrashLoopBackOff Pod (with Warning Event Storm) plus 50 posture/upgrade warnings
When ComputeScore and Correlate execute
Then ComputeScore enforces per-analyzer deduction caps (runtime: Critical -15 cap -45, Warning -5 cap -15, Info -1 cap -3; posture/upgrade: Critical -10 cap -20, Warning -2 cap -6 with -15 combined posture+upgrade warning cap, Info 0), clamped to [0, 100], preventing posture warnings from collapsing CLUSTER HEALTH to 0/100
And Correlate excludes posture and upgrade warning/info findings from active Incidents, retains all runtime findings and any SeverityCritical findings, and walks BlastRadiusGraph.BottomUp strictly for pods/replicasets findings to collapse the owning Deployment/StatefulSet/DaemonSet controller and child Pod findings into 1 correlated incident rooted at the controller (preserving node-rooted and Missing-dependency roots)
And FormatDashSREView deduplicates critical pod findings by Resource.FQN() so 1 pod with both event_storm and pod_crash_oom counts as "1 critical" pod (not "2 critical")
```

#### Scenario 7.4: Real Kubernetes `ObservedAt` timestamps, sortable `AGE` column & graceful fallback
```gherkin
Given Kubernetes resources carrying real lifecycle timestamps (Event series.lastObservedTime / lastTimestamp / eventTime / firstTimestamp, Container lastState.terminated.finishedAt / running.startedAt / status.startTime, condition.lastTransitionTime / lastUpdateTime, and metadata.creationTimestamp) alongside static posture/upgrade checks
When deterministic analyzers emit findings and FormatHealthView or FormatDashSREView renders the table
Then runtime findings populate additive Finding.ObservedAt (*time.Time, keeping Finding.Timestamp as scan time) while static posture/upgrade checks leave ObservedAt=nil
And table columns are ["SEVERITY", "AGE", "ANALYZER", "RESOURCE", "TITLE", "MESSAGE"] where AGE formats relative to rep.GeneratedAt (fallback time.Now().UTC()) as compact durations (clamped to "0s" on future skew, "12s", "5m", "3h", "2d"), "static" when ObservedAt is nil on posture/upgrade findings, and "-" when ObservedAt is nil on legacy/runtime fixtures
And ":sort --view dash-sre AGE asc|desc" and ":sort --view health AGE asc|desc" sort timed durations numerically ahead of "static" and "-", while TUI table layout keeps SEVERITY/AGE/ANALYZER compact (weight 1) and prioritizes MESSAGE expansion (weight 4)
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram (Mermaid)

```mermaid
flowchart TD
  CLI["cmd/kais-tui & kaiscore/cmd/kais-cli\n(init, doctor, models --check, upgrade-check --target-version, dash sre --all)"]
  TUI["internal/tui\n(Wrapped Unconfigured Copy, n/a CFS/Headroom, AGE & MESSAGE Weight Balance, Palette Flags)"]
  DOC["kaiscore/pkg/doctor\n(Shared Bounded Read-Only Diagnostics — No orchestrator->agent Edge)"]
  ORCH["kaiscore/pkg/orchestrator\n(Tier-0 :logs -p/--since/--tail, :upgrade-check --target-version, :dash sre --all, :dash compute n/a)"]
  CFG["kaiscore/pkg/config\n(Pure Load + Opt-In AutoBootstrap Seam + Symlink-Safe init Writer)"]
  SIG["kaiscore/pkg/signals\n(cAdvisor CFS/Headroom, 24h OOM Window, Smart Container Pick)"]
  HLT["kaiscore/pkg/health\n(Categorized Runtime/Posture/Upgrade, Webhook Dedup, Capped Score, Workload Collapse, ObservedAt)"]
  AGT["kaiscore/pkg/agent\n(Per-Provider Auth Probe Matrix, Closed-Grammar Read-Only MCP Filter)"]
  K8S["kaiscore/pkg/k8s\n(DirectReader + Optional NodeStatsProvider via /proxy/metrics/cadvisor)"]
  API["Kubernetes API Server & Kubelet /metrics/cadvisor"]
  LLM["AI Providers (Gemini / Anthropic / OpenAI-Compat / Local Ollama)"]

  CLI --> CFG
  CLI --> DOC
  CLI --> ORCH
  CLI --> AGT
  DOC --> CFG
  DOC --> K8S
  DOC --> AGT
  TUI --> ORCH
  ORCH --> SIG
  ORCH --> HLT
  ORCH --> K8S
  SIG --> K8S
  HLT --> K8S
  K8S --> API
  AGT --> LLM
```

### 3.2 Sequence Diagrams (Complex Flows)

#### Flow A: Bounded Kubelet `/metrics/cadvisor` & Memory Headroom Collection
```mermaid
sequenceDiagram
  autonumber
  actor Operator
  participant SIG as signals.Collector
  participant K8S as k8s.DirectReader (NodeStatsProvider)
  participant API as K8s API / Kubelet cAdvisor

  Operator->>SIG: perf <workload> / :dash compute
  SIG->>K8S: List(Pods) + Metrics(ns)
  K8S->>API: GET metrics.k8s.io/v1beta1 pods & nodes
  API-->>K8S: Pod/Node CPU & Memory usage
  alt Reader implements NodeStatsProvider
    SIG->>K8S: NodeStats(ctx, uniqueTargetNodes)
    K8S->>K8S: Validate RFC 1123 nodeNames (reject : / ..) & cap <= 8 nodes
    K8S->>API: SelfSubjectAccessReview (ns="", nodes/proxy, get)
    alt RBAC Allowed
      K8S->>API: Bounded GET /api/v1/nodes/{node}/proxy/metrics/cadvisor (<=4, 2s, 2MiB, no 3xx)
      alt 200 OK
        API-->>K8S: Prom text (cfs_periods, cfs_throttled, working_set, memory_limit)
        K8S-->>SIG: NodeStatsSnapshot (Available=true; delta on repeat, cumulative on 1st)
        SIG-->>Operator: Exact CFSThrottlePct + MemoryHeadroomPct
      else Timeout / 5xx / Malformed / 3xx
        API-->>K8S: Error
        K8S-->>SIG: Partial snapshot + scrubbed DegradedReason
        SIG-->>Operator: Fallback headroom via Pod spec limits + DegradedSources
      end
    else RBAC Denied (403 / Autopilot) or Transient CanI Error
      K8S-->>SIG: Available=false (distinct RBAC vs transient reason)
      SIG-->>Operator: CFSDataUnavailable=true ("n/a") + Pod-spec headroom fallback + GMP MCP hint
    end
  else Legacy/Test Reader (no NodeStatsProvider)
    SIG-->>Operator: Preserve Metrics() counters; zero kubelet DegradedSources warning
  end
```

#### Flow B: Opt-In Onboarding & Hardened Per-Provider `models --check`
```mermaid
sequenceDiagram
  autonumber
  actor User
  participant CFG as config.Load (AutoBootstrap=true)
  participant AGT as agent.CheckConfiguredModelsWithKeys
  participant PROV as Provider API / Loopback Ollama

  User->>CFG: Launch AI-capable command (0 configured profiles)
  alt !cfg.Airgapped and GEMINI_API_KEY / GOOGLE_API_KEY set
    CFG-->>User: Ephemeral auto-gemini (gemini-3.8-flash, zero disk writes)
  else !cfg.Airgapped and ANTHROPIC_API_KEY set
    CFG-->>User: Ephemeral auto-anthropic (claude-sonnet-5, zero disk writes)
  else Loopback Ollama GET 127.0.0.1:11434/api/tags (<=300ms, <=64KiB, no 3xx)
    CFG-->>User: Ephemeral auto-ollama (first sorted pulled model)
  else No credentials / no Ollama models
    CFG-->>User: Empty profiles (Tier-0 Only, wrapped setup hint)
  end

  User->>AGT: kais-cli models --check / kais doctor
  alt Non-local profile missing API key
    AGT-->>User: Healthy=false ("missing <ENV_VAR>", zero network calls)
  else Key present or local loopback endpoint
    AGT->>PROV: Per-provider header-auth GET (no 3xx, metadata/airgap dial guard, 3s)
    alt HTTP 200
      PROV-->>AGT: 200 OK
      AGT-->>User: Healthy=true + LatencyMs
    else HTTP 401 / 403 / 429 / 404 / 5xx / 3xx / Network error
      PROV-->>AGT: Error status
      AGT-->>User: Healthy=false + sanitized diagnostic (zero key/body echo)
    end
  end
```

#### Flow C: Runtime-Focused `:dash sre` Triage, Deduplicated Correlation & Timestamped `AGE` Rendering
```mermaid
sequenceDiagram
  autonumber
  actor Operator
  participant ORCH as orchestrator.handleDash
  participant HLT as health.Runner
  participant COR as Correlate & ComputeScore
  participant ENG as engine.FormatDashSREViewWithOptions

  Operator->>ORCH: :dash sre [-n ns] [--all]
  alt --all omitted (default live cockpit)
    ORCH->>HLT: RunRuntime(ctx, ns) (skips upgrade, security_posture, dpv2_obs)
  else --all specified
    ORCH->>HLT: Run(ctx, ns) (all 17 analyzers)
  end
  HLT->>HLT: Extract real K8s timestamps into Finding.ObservedAt + Finding.Category
  HLT->>COR: Correlate(findings, graph) & capped ComputeScore(findings)
  COR-->>ORCH: HealthReport (controller-collapsed incidents, calibrated score)
  alt --all omitted
    ORCH->>ORCH: Filter mixed posture findings & count HiddenAdvisories
  end
  ORCH->>ENG: FormatDashSREViewWithOptions(rep, podCount, opts, routerMode)
  ENG-->>Operator: ViewSpec (AGE column, deduplicated critical pods, hidden advisory hint)
```

### 3.3 Data Models & Contracts

- **`kaiscore/pkg/engine/contracts.go`** (additive, zero breaking changes to existing struct literals or mocks):
  - `NodeStatsProvider` optional interface (`*k8s.DirectReader` and `*k8s.InformerReader` implement it):
    ```go
    type NodeStatsSnapshot struct {
        Timestamp      time.Time              `json:"timestamp"`
        Available      bool                   `json:"available"`
        Containers     []ContainerStatsSample `json:"containers,omitempty"`
        DegradedReason string                 `json:"degradedReason,omitempty"`
    }

    type ContainerStatsSample struct {
        Namespace        string  `json:"namespace"`
        Pod              string  `json:"pod"`
        Container        string  `json:"container"`
        CFSPeriods       uint64  `json:"cfsPeriods,omitempty"`
        CFSThrottled     uint64  `json:"cfsThrottled,omitempty"`
        CFSThrottlePct   float64 `json:"cfsThrottlePct,omitempty"`
        WorkingSetBytes  int64   `json:"workingSetBytes,omitempty"`
        MemoryLimitBytes int64   `json:"memoryLimitBytes,omitempty"`
    }

    type NodeStatsProvider interface {
        NodeStats(ctx context.Context, nodeNames []string) (*NodeStatsSnapshot, error)
    }
    ```
  - `AppPerformanceReport`, `signals.WorkloadComputeRow`, and `signals.ComputeCockpitReport`: add opt-in `CFSDataUnavailable bool` and `MemoryHeadroomUnavailable bool` (`json:"...,omitempty"`). Renderers display `"n/a"` strictly when the corresponding `*Unavailable` flag is `true` (and `:dash compute` sets `HasBar: false`).
  - `DoctorReport` / `DoctorCheck` (`Name`, `Status` `pass|warn|fail|skip`, `Summary`, `Hint`) in `kaiscore/pkg/engine`, rendered in `table`, `json`, and `md`; shared runner in new `kaiscore/pkg/doctor` package (preserving zero `orchestrator -> agent` imports and `.golangci.yml` `cmd_boundary`).
  - `FindingCategory` (`FindingCategoryRuntime = "runtime"`, `FindingCategoryPosture = "posture"`, `FindingCategoryUpgrade = "upgrade"`), `EffectiveFindingCategory(Finding) FindingCategory` (defaulting empty `""` to `"runtime"`), additive `Finding.Category` and `Finding.ObservedAt *time.Time` (`json:"observedAt,omitempty"`, preserving `Finding.Timestamp` as scan time), and `DashSREOptions{IncludeAll bool, HiddenAdvisories int}`.
- **`kaiscore/pkg/engine/views.go` & `tables.go`**:
  - Update `FormatHealthView` columns to `tableColumns("SEVERITY", "AGE", "ANALYZER", "RESOURCE", "TITLE", "MESSAGE")` (updating `kaiscore/pkg/engine/table_registry_test.go:598` from `Cells[2]` to `Cells[3]`); format `AGE` relative to `rep.GeneratedAt` (fallback `time.Now().UTC()`) using compact durations (`0s` clamped on future skew, `12s`, `5m`, `3h`, `2d`), `"static"` for `posture`/`upgrade` findings with `ObservedAt == nil`, and `"-"` for legacy/runtime findings with `ObservedAt == nil`.
  - Preserve `FormatDashSREView(rep, podCount, routerMode)` delegating to additive `FormatDashSREViewWithOptions(rep, podCount, opts, routerMode)`; deduplicate `critPodSet` by `Resource.FQN()` for `WORKLOAD PODS`; append `N advisory(ies) hidden (--all to show)` to `Subtitle` when `opts.HiddenAdvisories > 0`.
  - Update `parseDynamicCellSortValue` in `tables.go` so `"static"` and `"-"` on `AGE` return non-timed `sortValue{valid: false}` sorting deterministically after timed durations.
- **`kaiscore/pkg/health/runner.go`, `upgrade.go`, `correlator.go`, `analyzers_*.go`**:
  - Add `(*Runner).RunRuntime(ctx, ns)` excluding `k8s_upgrade_readiness`, `security_posture`, and `dpv2_observability_readiness`; add `parseK8sTime`, `latestK8sTime`, and `newFindingWithMeta(analyzer, category, sev, ref, observedAt, title, msg, evidence, remediation)` populating real K8s timestamps in `analyzers_workload.go`, `analyzers_network.go`, `analyzers_cluster.go`, and `analyzers_dpv2.go`.
  - In `upgrade.go`, aggregate webhook checks per `WebhookConfiguration` (unique `Finding.ID`), alert on `failurePolicy: Fail` only when intercepting core control-plane resources without `kube-system` exclusion or when backing `clientConfig.service` has `0` ready endpoints (degrading cleanly without false-positive Critical alerts when `EndpointSlices` returns `403`/error), and deduplicate `caBundle` expiry per configuration.
  - Apply per-analyzer deduction caps in `ComputeScore` (`runtime`: Critical `-15` cap `-45`, Warning `-5` cap `-15`, Info `-1` cap `-3`; `posture`/`upgrade`: Critical `-10` cap `-20`, Warning `-2` cap `-6` with `-15` combined posture+upgrade warning cap, Info `0`), clamped to `[0, 100]`.
  - Exclude `posture`/`upgrade` `warning`/`info` findings from `Correlate` active `Incidents`, retain all `runtime` and `SeverityCritical` findings, and walk `BlastRadiusGraph.BottomUp` strictly for `pods`/`replicasets` findings to collapse owning workload controller (`deployments`, `statefulsets`, `daemonsets`) + child `Pod` findings into one correlated incident without re-rooting node or `Missing`-dependency incidents (`Job`/`CronJob` graph edges are deferred to `S3`).
  - Recompute `rep.Score = health.ComputeScore(rep.Findings)` after filtering mixed-analyzer posture findings in default `:dash sre` so displayed `CLUSTER HEALTH` matches displayed runtime findings.
- **`internal/tui/views.go` (`444-481`)**: Keep `SEVERITY`/`SEV`, `AGE`, and `ANALYZER` compact (`weight = 1`) and assign `MESSAGE` expansion priority (`weight = 4`).
- **`kaiscore/pkg/signals/cfs.go`**: Preserve `ExtractPodLifecycleStats(pods []engine.ResourceDoc) (int, int, map[int32]int)` and add `ExtractPodLifecycleStatsAt(pods []engine.ResourceDoc, now time.Time) (int, int, map[int32]int)`.
- **`kaiscore/pkg/health/runner.go` & `upgrade.go`**: Preserve `(*Runner).RunUpgradeReadiness(ctx, ns)` and add `(*Runner).RunUpgradeReadinessWithTarget(ctx, ns, targetVersion string)`. Each deprecated API entry maps `(apiVersion -> {replacement, removedMinor})`.
- **`kaiscore/pkg/config`**:
  - `LoadOptions.AutoBootstrap bool` (default `false` so `config.Load` stays pure and tests stay hermetic) + `LoadOptions.OllamaProbe func(context.Context) (string, bool)` (injectable loopback `/api/tags` seam).
  - `Config.AI.AutoBootstrapped bool` (ephemeral, `yaml:"-"`) + `WriteStarterConfig(dir string, force bool) (string, error)` (`0700` dir, `os.Lstat` symlink/non-regular refusal, `O_CREATE|O_EXCL` `0600` when `!force`, temp+`Sync`+`Rename` `0600` when `force`).
- **`kaiscore/pkg/agent`**: Preserve `CheckConfiguredModels(ctx, aiCfg, airgapped, httpClient)` delegating to new `CheckConfiguredModelsWithKeys(ctx, aiCfg, airgapped, apiKeys map[string]string, httpClient)` and forward `r.cfg.APIKeys` from `Runtime.CheckModels` / `managedDeepAgent.CheckModels`.
- **`kaiscore/pkg/redact`**: Promote a single shared `SanitizeURLsInText(string) string` helper so `pkg/config`, `pkg/agent`, `pkg/k8s`, and `pkg/doctor` share one URL-credential sanitizer.

### 3.4 Per-Provider Probe Matrix, CLI/Tier-0 Flags & MCP Filter Grammar

#### Per-Provider `models --check` Probe Matrix

| Provider | Probe URL Normalization | Auth & Required Headers | Keyless Local Allowed? |
| :--- | :--- | :--- | :--- |
| `gemini` | Default `https://generativelanguage.googleapis.com` -> `<base>/v1beta/models` (or `<base>/models` if path ends in `/v1beta` or `/v1`) | `x-goog-api-key: <key>` (never `?key=`) | Only if loopback `baseURL` |
| `gemini-decision` | If default Gemini host ending in `:decide`, probe origin `https://generativelanguage.googleapis.com/v1beta/models`; if custom `baseURL`, probe normalized base `/models` or origin `/v1beta/models` | `x-goog-api-key: <key>` (never `?key=`) | Only if loopback `baseURL` |
| `anthropic` | Default `https://api.anthropic.com` -> `<base>/v1/models` (or `<base>/models` if path ends in `/v1`) | `x-api-key: <key>` AND `anthropic-version: 2023-06-01` | Only if loopback `baseURL` |
| `openai-compat` | Default `http://127.0.0.1:11434/v1` -> `<base>/models` (append `/v1/models` if path lacks `/v1` and does not end in `/models`) | `Authorization: Bearer <key>` ONLY when a real key is resolved (omit dummy `"ollama"`) | Yes (empty-body HTTP `200` -> `Healthy=true`) |

#### Tier-0, CLI & TUI Command Contracts
- **Tier-0 `:logs` flags** (`router_tier0.go`, `tier0_verbs.go`, `internal/tui/commands.go`):
  - `-p` / `--previous` (bool)
  - `--since <duration>` (Go duration via `time.ParseDuration`; reject `< 1s` or `> 7*24h` with zero API calls)
  - `--tail <N>` (positive int `1..2000`; default `200` when omitted; reject `<= 0` or `> 2000` with zero API calls; passed through to `buildScrubbedLogTail` under the 32 KiB scrubbed cap)
  - `-c` / `--container <name>` (overrides smart container pick)
  - Strict unknown `-*` flag rejection in `parseCommand` (preserving bare `"-"` for `:ns -`); register `--since`, `--tail`, `--target-version` in `internal/tui/commands.go` `filterPositionalArgs`.
- **CLI & Tier-0 `upgrade-check`**:
  - Validate `--target-version` against `^v?1\.([0-9]{1,2})$` **before** cluster dispatch (zero API calls on malformed input); pass normalized `v1.XX` into `Orchestrator` / `RunUpgradeReadinessWithTarget` with single-prefix subtitle `"Target v1.XX | ..."`.
- **Binary Subcommands (`kais` and `kais-cli`) & `:dash sre`**:
  - `init [--force]` and `doctor [--format table|json|md]` registered as Cobra subcommands only (not `:` TUI verbs, preserving `HelpSections` 40/40 and `RenderHelpCommands` 31/34).
  - Support `:dash sre [--all]` (`router_tier0.go`, `dash.go`) and `kais-cli dash sre [--all]` (`kaiscore/cmd/kais-cli/root.go`), scoping `--all` parsing strictly to `dash sre` so `--all` on unrelated Tier-0 verbs and unknown `-*` flags remain rejected with zero cluster calls.
  - Promote shared flags (`--config`, `--kubeconfig`, `--context`, `--namespace`, `--readonly`, `--airgapped`) to `PersistentFlags()` on `cmd/kais-tui/root.go` while keeping TUI-only flags (`--mouse`, `--view`, `--session`) local on `root.Flags()`.

#### Closed-Grammar Read-Only MCP Filter (`kaiscore/pkg/agent/mcp_filter.go`)
1. Always block fail-closed on empty/non-ASCII/control names, empty `SanitizeMCPIdentifier`, `ToolAnnotations.DestructiveHint == true`, or `ToolAnnotations.ReadOnlyHint == false`.
2. Retain the full 98-token `unsafeMCPToolTokens` denylist (including `"resolve"`) as the default baseline across all token positions (so neutral non-denylisted names like `compute_metrics` and `dump_env` stay allowed).
3. Apply ONLY two closed exemptions when ZERO other `unsafeMCPToolTokens` and ZERO SQL/write tokens (`mutation`, `mutate`, `write`, `insert`, `alter`, `grant`, `revoke`, `ddl`, `dml`) appear anywhere in the tokenized name:
   - **Read-only `sync` noun exemption**: `sync` is NOT token `0`, token `0` is in strict read-leading verbs (`get`, `list`, `read`, `show`, `describe`, `fetch`, `check`, `inspect`, `view`, `diff`, `status`, `history`, `explain` — never `resolve`), the token immediately preceding `sync` is NOT a conjunction (`and`, `then`, `or`), and the token immediately following `sync` is a read-only noun (`status`, `state`, `history`, `diff`, `policy`, `window`, `windows`, `info`, `result`, `summary`).
   - **Read-only observability query compound exemption**: `run` or `execute` followed by optional read-only query qualifiers (`promql`, `logql`, `instant`, `range`, `metric`, `metrics`, `log`, `logs`) and `query`, OR `(run|execute)_(promql|logql)`, with optional safe non-denylisted vendor prefix (e.g., `prometheus_execute_query`, `run_promql_query`). Generic `run_query` / `execute_query` (lacking explicit `promql`/`logql` tokens) is permitted ONLY on observability presets (`MCPPresetPrometheus`, `MCPPresetLoki`, `MCPPresetHubble`) OR when `ToolAnnotations.ReadOnlyHint == true` (and `DestructiveHint != true`).

---

## 4. Policy, Security & Quality Constraints

- [ ] **Authentication & Access Control**: Kubelet `/metrics/cadvisor` scraping pre-checks strictly cluster-scoped `CanI("", nodes/proxy, get)`; `models --check` uses header-only auth, refuses all 3xx redirects, blocks cloud metadata IPs (`169.254.169.254`, `fd00:ec2::254`) at dial time, enforces `airgapped` IP checks, and never reports `Healthy: true` on `401`/`403` or missing keys; `init` rejects symlinks via `os.Lstat` and writes `0600` files in `0700` dirs with `apiKeyEnv` names only.
- [ ] **Input Validation**: Strict RFC 1123 DNS-subdomain validation on every `nodeName` (rejecting `:`, `/`, `\`, `..`, `%`, `?`, `#`, whitespace, control chars); strict validation on `--since` (`1s..7d`), `--tail` (`1..2000`), `--target-version` (`^v?1\.[0-9]{1,2}$`), and unknown Tier-0 `-*` flags (zero cluster calls on invalid input).
- [ ] **PII & Redaction**: All kubelet errors, `doctor` diagnostics, `models --check` errors, and extracted event/condition/webhook details (`ObservedAt`, messages, and evidence) pass through exact-secret redaction + shared `redact.SanitizeURLsInText` + `redact.Scrubber`; zero raw provider bodies, API keys, Bearer tokens, kubeconfig credentials, webhook `caBundle` PEM bytes, or Secret values appear in stdout/stderr/JSON. Webhook backend `EndpointSlices` inspection fails closed on `403 Forbidden` without false-positive Critical findings.
- [ ] **Architectural Firewalls & Binary Budget**: Preserve all `.golangci.yml` `depguard` rules (`kaiscore_isolation`, `k8s_boundary`, `adk_genai_encapsulation`, `tui_boundary`, `cmd_boundary`), keep `orchestrator` decoupled from `agent` (via `kaiscore/pkg/doctor`), and keep `bin/kais-cli < 35 MiB` with `CGO_ENABLED=0`.
- [ ] **Performance & Resilience**: Kubelet `/metrics/cadvisor` enforces `<= 8` nodes, `<= 4` concurrency, `<= 2s` per-node timeout, `<= 5s` total budget, and `<= 2 MiB` body cap; Ollama `/api/tags` probe enforces loopback-only IP dialer, zero redirects, `<= 300ms` timeout, and `<= 64 KiB` body cap; `models --check` enforces `<= 3s` per profile; `doctor` enforces `<= 10s` overall timeout.
- [ ] **Verification & Compatibility**: Hermetic `go test -race` across all packages, updating `internal/tui/model_test.go:5963-6054`, `kaiscore/cmd/kais-cli/cli_test.go:TestMain`, and `kaiscore/pkg/engine/table_registry_test.go:598` (`Cells[2]` -> `Cells[3]` for the inserted `AGE` column) cleanly while preserving all existing test contracts (`views_test.go:899`, `tables_test.go:365`, `views_state_test.go:198-230`, `orchestrator_test.go:1511-1540`, `mcp_test.go`, `signals_test.go`, `health_test.go:340-418,1029` keeping 17 analyzers, `gatekeeper-hook` detection, and `dpv2_observability_readiness`, `keymap_test.go`, `evals/eval-config.json:150`, `evals/run_evals.py`), plus `make verify` and `make eval` green.

---

## 5. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] PASSED by `spec-validator` (Stories 1–6: 3-of-3 unanimous `APPROVED` on Round 2; Story 7 delta: 2-of-3 majority `APPROVED` on Round 3 <= 3 with 0 confirmed Blockers and both 1-vote factual corrections folded in; report at [`docs/reviews/2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-spec-validation.md`](../reviews/2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-spec-validation.md))
- **Sign-off**: [x] Tech Lead / Architect approval on 2026-12-08 by @cc4i (`status: approved`)
- **Ready for Stage 3 (Build)**: [`docs/plans/2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-plan.md`](../plans/2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-plan.md)
