---
slug: daily-driver-scale-remote-accelerators
kind: plan
status: in-progress
parent: docs/specs/2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-design.md
---

# Plan: S1 (Track A / P0) — Live-Cluster Signal Truth, Analyzer Accuracy, Zero-Friction Onboarding & Dash SRE Hygiene

**Linked Spec**: [`docs/specs/2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-design.md`](../specs/2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-design.md)  
**Spec Validation Report**: [`docs/reviews/2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-spec-validation.md`](../reviews/2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-spec-validation.md)  
**Plan Validation Report**: [`docs/reviews/2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-plan-validation.md`](../reviews/2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-plan-validation.md)  
**Author**: @architect  
**Date**: 2026-12-08  
**Status**: In Progress (Approved 2026-12-08 by @cc4i)  

---

## 1. Scope & Strategy

- **Objective**: Implement Approved Spec S1 (Stories 1–7: live kubelet `/metrics/cadvisor` CFS & memory headroom, deterministic analyzer accuracy, 24h OOM windowing & Tier-0 `:logs` flags, functional `upgrade-check --target-version`, closed-grammar read-only MCP filter, zero-friction auto-bootstrap/`init`/`doctor`/authenticated `models --check`, and runtime-focused `:dash sre` hygiene with `ObservedAt`/`AGE`) while preserving all 5 `.golangci.yml` `depguard` firewalls, existing `ClusterReader` stubs, TUI `40/40` Help ceilings, and the `< 35 MiB` `kais-cli` binary budget.
- **Strategy**: Vertical-slice Test-Driven Development (`Red -> Green -> Refactor & make verify`) staged across 4 dependency-ordered waves with strictly disjoint, compile-independent parallel workers:
  - **Pre-Flight Promotion (Step 0)**: Cut branch `feat/s1-p0-credibility-onboarding-dash-hygiene`, promote this plan to `status: in-progress`, add Milestone `016 (S1 / P0)` to `docs/plans/00-ROADMAP.md` (`IN_CONSTRUCTION`), seed S1 (`P0`) in `docs/FEATURE-MAP.md` (keeping a reachable commit SHA on line 3 so every wave `make verify` passes `check_feature_map.py`), and run `make docs-index && make audit` before editing Go code.
  - **Group 1 (Foundation — Sequential)**: `kaiscore/pkg/redact`, `kaiscore/pkg/engine`, and `kaiscore/pkg/config`.
  - **Group 2 (Core Backends — 3 Disjoint Compile-Independent Parallel Workers)**: `2A` (`kaiscore/pkg/k8s`), `2B` (`kaiscore/pkg/signals`), `2C` (`kaiscore/pkg/health`).
  - **Group 3 (Consumers & Surfaces — 2 Parallel Workers + 1 Sequenced TUI Worker)**: `3A` (`kaiscore/pkg/agent` + new `kaiscore/pkg/doctor`) and `3B` (`kaiscore/pkg/orchestrator`) execute in parallel (zero mutual imports); `3C` (`internal/tui`) executes immediately after `3B` passes `go test ./pkg/orchestrator/...` (since `internal/tui/model.go:22` imports `pkg/orchestrator`).
  - **Group 4 (Binary Entrypoints, Docs & Full Proof — Sequential)**: `cmd/kais-tui`, `kaiscore/cmd/kais-cli`, finalize `docs/FEATURE-MAP.md` + `docs/plans/00-ROADMAP.md` + `docs/INDEX.md`, run `make verify && make eval && make check-bands && make build-cli && make build`.
- **Zero-Decision Settled Defaults**:
  - **Kubelet cAdvisor scraper (`kaiscore/pkg/k8s/cadvisor_stats.go`)**: Cluster-scoped `CanI("", GVR{Version:"v1", Resource:"nodes/proxy"}, "", "get")`; strict RFC 1123 node-name regex `^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$` (len `1..253`); endpoint `/api/v1/nodes/<escapedNode>/proxy/metrics/cadvisor`; cloned HTTP client refusing all 3xx redirects; bounds `maxCAdvisorNodes = 8`, `maxCAdvisorConcurrency = 4`, `perNodeTimeout = 2s`, `totalScrapeBudget = 5s`, `maxCAdvisorBodyBytes = 2 << 20`; line-by-line streaming prefix filter for `container_cpu_cfs_periods_total`, `container_cpu_cfs_throttled_periods_total`, `container_memory_working_set_bytes`, `container_spec_memory_limit_bytes`; skip `container == ""` or `"POD"`; treat `limitBytes <= 0` as unbounded; delta ratio on repeat scrapes per `(ctx, node, ns, pod, container)` with cumulative ratio fallback on first scrape or counter reset.
  - **Opt-in unavailability flags**: `CFSDataUnavailable bool` and `MemoryHeadroomUnavailable bool` (`omitempty`) on `engine.AppPerformanceReport`, `signals.WorkloadComputeRow`, and `signals.ComputeCockpitReport`; render `"n/a"` strictly when true (and `HasBar: false` in `:dash compute`); forward both flags in `kaiscore/pkg/agent/tools.go` (`get_workload_perf`).
  - **Quantity parsing (`kaiscore/pkg/engine/table_paths.go`)**: Route CPU quota keys (`cpu`, `*.cpu`) -> `ParseQuantityMilliCPU`; memory/storage keys (`memory`, `storage`, `*.memory`, `*.storage`, `*.ephemeral-storage`) -> `ParseQuantityBytes`; count/GPU/TPU keys -> new `ParseQuantityDecimal(raw string) (float64, bool)`.
  - **Target K8s version (`kaiscore/pkg/health/runner.go` & `upgrade.go`)**: Strict regex `^v?1\.([0-9]{1,2})$`, returning error containing `expected "1.XX" or "v1.XX"` verbatim; reject `targetMinor <= currentMinor` when `caps.Minor > 0`; `deprecatedAPIVersions` stores `deprecatedAPIInfo{Replacement string, RemovedMinor int}` covering `extensions/v1beta1` (`16`), `networking.k8s.io/v1beta1` (`22`), `policy/v1beta1` (`25`), `batch/v1beta1` (`25`), `autoscaling/v2beta1` (`25`), `autoscaling/v2beta2` (`26`), `flowcontrol.apiserver.k8s.io/v1beta2` (`29`), `flowcontrol.apiserver.k8s.io/v1beta3` (`32`).
  - **Tier-0 `:logs` & `:dash sre --all` (`kaiscore/pkg/orchestrator/router_tier0.go`)**: `--since` range `1s..168h` (`7*24h`); `--tail` range `1..2000` (default `200`, passed into `buildScrubbedLogTail` under `32 KiB` cap); unknown `-*` tokens fail fast (preserving bare `"-"` for `:ns -`); post-loop `--all` allowed strictly on `dash`/`dashboard` when `target == "" || target == "sre"`.
  - **Sidecar auto-selection (`kaiscore/pkg/signals/collector.go`, `kaiscore/pkg/orchestrator/tier0_verbs.go`)**: Known sidecar set `{"istio-proxy", "linkerd-proxy", "envoy", "cloud-sql-proxy", "datadog-agent", "fluent-bit", "otel-collector"}`; priority: (1) unhealthy/restarting non-sidecar, (2) any unhealthy/restarting container, (3) first non-sidecar container, (4) `spec.containers[0]`.
  - **Auto-bootstrap defaults & hermetic `main.go` wiring (`kaiscore/pkg/config/loader.go`, `cmd/kais-tui/main.go`, `kaiscore/cmd/kais-cli/main.go`)**: `LoadOptions.AutoBootstrap` defaults to `false`; precedence under `AutoBootstrap == true && len(cfg.AI.Profiles) == 0`: (1) `!cfg.Airgapped` + `GEMINI_API_KEY` (sets `APIKeyEnv: "GEMINI_API_KEY"`) or `GOOGLE_API_KEY` (sets `APIKeyEnv: "GOOGLE_API_KEY"`) -> `auto-gemini` (`gemini-3.8-flash`), (2) `!cfg.Airgapped` + `ANTHROPIC_API_KEY` -> `auto-anthropic` (`claude-sonnet-5`), (3) `OllamaProbe` (`GET http://127.0.0.1:11434/api/tags`, loopback IP dialer, zero redirects, `300ms`, `64 KiB`, first sorted model) -> `auto-ollama` (`openai-compat`, `http://127.0.0.1:11434/v1`). Wire `ollamaProbe: config.DefaultOllamaProbe` strictly in `cmd/kais-tui/main.go` and `kaiscore/cmd/kais-cli/main.go`; treat `deps.ollamaProbe == nil` as a noop probe inside `root.go` so all 29 inline `tuiDeps{...}` sites in `cmd/kais-tui/root_test.go` and `cli_test.go` stay hermetic automatically.
  - **Per-provider `models --check` URL determinism (`kaiscore/pkg/agent/decision.go`, `runtime.go`)**: `gemini` -> `<base>/v1beta/models` (or `<base>/models` if ending in `/v1beta` or `/v1`) + `x-goog-api-key`; `gemini-decision` -> if path contains `/v1beta/` or ends with `:decide`, probe `<origin>/v1beta/models`, else `<trimmedBase>/models` + `x-goog-api-key`; `anthropic` -> `<base>/v1/models` (dedup `/v1`) + `x-api-key` + `anthropic-version: 2023-06-01`; `openai-compat` -> `<base>/models` (append `/v1/models` if lacking `/v1` and not ending `/models`) + `Authorization: Bearer <key>` only when key resolved (omitting dummy `"ollama"`); keyless allowed whenever `isLocalURL(ep)` is true (parity with `BuildModel`); refuse all 3xx redirects; dial-time metadata (`169.254.169.254`, `fd00:ec2::254`, link-local) and `airgapped` IP guard; `3s` timeout; discard body (`<= 4 KiB`).
  - **Shared `init` & `doctor` CLI surface (`kaiscore/pkg/config`, `kaiscore/pkg/doctor`, `cmd/kais-tui`, `kaiscore/cmd/kais-cli`)**:
    - `WriteStarterConfig(dir, force)`: `os.Lstat(dir)` rejects symlinked leaf config directory when present; `os.MkdirAll(dir, 0o700)`; `os.Lstat(target)` rejects symlinks/non-regular files even with `--force`; `O_CREATE|O_EXCL` `0600` (`!force`); temp + `Sync` + `Rename` `0600` (`force`); stdout confirmation: `Wrote <path> (0600). Export GEMINI_API_KEY or ANTHROPIC_API_KEY and run 'kais doctor'.`.
    - Shared `doctor.FormatReport(w io.Writer, rep *engine.DoctorReport, format string) error` lives in `kaiscore/pkg/doctor/format.go` (called by both `cmd/kais-tui` and `kaiscore/cmd/kais-cli`, zero cross-`main` import or duplication). `kais-cli doctor` reuses root persistent `--format` (`flags.format`); `kais doctor` registers local `--format` (`table|json|md`, default `table`).
    - `doctor.Options` accepts injectable `ContextManagerFactory`, `ReaderFactory`, `OllamaProbe`, and `HTTPClient` (wired from `tuiDeps`/`cliDeps`). Canonical `DoctorCheck.Name` values: `config`, `kubeconfig`, `cluster-access`, `metrics-server`, `kubelet-proxy`, `ai-profiles`, `mcp-servers`, `skills`. `DeveloperKnowledge` reports `skip` (zero dials) when `airgapped == true` or its API key is unset. `doctor` writes the full formatted report to `deps.stdout` first, then returns a non-nil summary error from `RunE` when any check has `Status == "fail"` (never calling `os.Exit`, keeping JSON stdout pure while `main()` writes the summary error to `stderr` and exits `1`).
  - **Dash SRE runtime scoring & correlation (`kaiscore/pkg/health`, `kaiscore/pkg/orchestrator/dash.go`, `kaiscore/pkg/engine/views.go`)**: `FindingCategory` (`runtime`, `posture`, `upgrade`, empty -> `runtime`); `RunRuntime` skips `k8s_upgrade_readiness`, `security_posture`, `dpv2_observability_readiness`; default `:dash sre` filters mixed posture findings, recomputes `rep.Score = health.ComputeScore(rep.Findings)`, and sets `FormatDashSREView` to delegate with `DashSREOptions{IncludeAll: false, HiddenAdvisories: 0}` (omitting runtime-scope suffix when `opts.IncludeAll == true`, showing `N advisory(ies) hidden (--all to show)` when `> 0`, and `runtime scope (--all for posture/upgrade)` when `0` and `!opts.IncludeAll`); `ComputeScore` keys per-analyzer caps by `(analyzer, isRuntime, severity)` plus `-15` combined posture+upgrade warning cap; `Correlate` walks `BottomUp` strictly for `pods`/`replicasets` to collapse `deployments`/`statefulsets`/`daemonsets` per Approved Spec S1 Scenario 7.3 & §3.3 (preserving `TopDown` `Missing`-dependency and `nodes/*` roots; `Job`/`CronJob` graph edges deferred to `S3`); `AGE` formatting reuses `formatAgeSince(ts, now)` (`kaiscore/pkg/engine/table_paths.go:543-555`).

---

## 2. File Change Map

| Path | Change Type | Owner Group | Purpose / Description |
| :--- | :--- | :--- | :--- |
| `kaiscore/pkg/redact/scrub.go` | Modify | Group 1 | Export shared `SanitizeURLsInText(string) string` stripping credentials/query/fragment from URLs |
| `kaiscore/pkg/redact/redact_test.go` | Modify | Group 1 | Unit tests for `SanitizeURLsInText` across query params, userinfo, and fragments |
| `kaiscore/pkg/engine/contracts.go` | Modify | Group 1 | Add `NodeStatsSnapshot`, `ContainerStatsSample`, `NodeStatsProvider`, `AppPerformanceReport.{CFSDataUnavailable,MemoryHeadroomUnavailable}`, `DoctorStatus`/`DoctorCheck`/`DoctorReport`, `FindingCategory`, `EffectiveFindingCategory`, `Finding.{Category,ObservedAt}`, `DashSREOptions` |
| `kaiscore/pkg/engine/table_paths.go` | Modify | Group 1 | Export `ParseQuantityDecimal(raw string) (float64, bool)` for decimal/SI quota counts |
| `kaiscore/pkg/engine/tables.go` | Modify | Group 1 | Scope `"static"` -> `sortValue{valid: false}` strictly to `colKey == "age"` in `parseDynamicCellSortValue` |
| `kaiscore/pkg/engine/views.go` | Modify | Group 1 | Insert `AGE` column in `FormatHealthView` (`SEVERITY`, `AGE`, `ANALYZER`, `RESOURCE`, `TITLE`, `MESSAGE`) using `formatAgeSince`; preserve `FormatDashSREView` delegating to `FormatDashSREViewWithOptions` with `critPodSet` dedup (guarding empty `Resource.Name`) and runtime/hidden-advisory/`IncludeAll` subtitle logic |
| `kaiscore/pkg/engine/firewall_test.go` | Modify | Group 1 | Prohibit `pkg/orchestrator` from importing `kaiscore/pkg/doctor` (`TestFirewallRejectsOrchestratorImportingDoctor`) |
| `kaiscore/pkg/engine/contracts_test.go` | Modify | Group 1 | Test `EffectiveFindingCategory`, `DoctorReport`, and additive `NodeStatsSnapshot`/`Finding` contracts |
| `kaiscore/pkg/engine/table_paths_test.go` | Modify | Group 1 | Test `ParseQuantityDecimal` across integer, float (`1.5`), SI (`1k`, `500m`), and invalid inputs |
| `kaiscore/pkg/engine/tables_test.go` | Modify | Group 1 | Add `CO-14` AGE sort test (`static`/`-` last in asc/desc without affecting non-AGE columns) and `FormatDashSREViewWithOptions` dedup/subtitle (`IncludeAll`/zero-hidden/hidden-count) tests |
| `kaiscore/pkg/engine/table_registry_test.go` | Modify | Group 1 | Update line `598` (`Cells[2]` -> `Cells[3]`) for inserted `AGE` column |
| `kaiscore/pkg/config/config.go` | Modify | Group 1 | Add `AIConfig.AutoBootstrapped bool` (`yaml:"-"`) and default auto-bootstrap model constants (`gemini-3.8-flash`, `claude-sonnet-5`) |
| `kaiscore/pkg/config/loader.go` | Modify | Group 1 | Add `LoadOptions.{AutoBootstrap,OllamaProbe}`, `DefaultOllamaProbe`, effective-airgap env/Ollama auto-bootstrap (preserving `APIKeyEnv: "GOOGLE_API_KEY"` on fallback), symlink-safe (target + leaf config dir) atomic `WriteStarterConfig`, and delegate URL sanitization to `redact.SanitizeURLsInText` |
| `kaiscore/pkg/config/loader_test.go` | Modify | Group 1 | Add `CO-8` auto-bootstrap airgap/egress/Ollama `/api/tags` tests and `TestWriteStarterConfigRejectsSymlinkTargetAndSymlinkConfigDir` |
| `kaiscore/pkg/k8s/client.go` | Modify | Group 2A | Add `NodeProxyGetter` interface and `*restHelper.NodeProxyGet` (RFC 1123 validation, `url.PathEscape`, `/proxy/metrics/cadvisor`, 3xx redirect refusal) |
| `kaiscore/pkg/k8s/cadvisor_stats.go` | Create | Group 2A | Implement `(*DirectReader).NodeStats` (`CanI("", nodes/proxy, get)`, `<= 8` nodes, `<= 4` concurrency, `2s` per-node / `5s` total, `2 MiB` streaming Prom filter, pause-container/`limit<=0` filtering, cumulative+delta CFS cache) |
| `kaiscore/pkg/k8s/direct.go` | Modify | Group 2A | Add cAdvisor sample cache field to `DirectReader` and wire `NodeStats` support |
| `kaiscore/pkg/k8s/informer.go` | Modify | Group 2A | Add compile-time `var _ engine.NodeStatsProvider = (*InformerReader)(nil)` check (promoted via embedded `*DirectReader`) |
| `kaiscore/pkg/k8s/cadvisor_stats_test.go` | Create | Group 2A | Add `CO-1` Red tests (RFC 1123 SSRF, 3xx refusal, max nodes, `CanI` error vs 403, pause containers, zero limits, cumulative vs delta CFS) |
| `kaiscore/pkg/signals/cfs.go` | Modify | Group 2B | Preserve `ExtractPodLifecycleStats` delegating to `ExtractPodLifecycleStatsAt` (24h `finishedAt` window, `reason=="OOMKilled"`, no `state`+`lastState` double-count); add `ComputeRestartVelocityPerHr` |
| `kaiscore/pkg/signals/collector.go` | Modify | Group 2B | Call optional `NodeStatsProvider.NodeStats` cleanly (zero warning when unimplemented, preserve `Metrics()` counters), Pod-spec memory limit fallback, `CFSDataUnavailable`/`MemoryHeadroomUnavailable`, and smart failing/non-sidecar container pick |
| `kaiscore/pkg/signals/compute.go` | Modify | Group 2B | Add `CFSDataUnavailable`/`MemoryHeadroomUnavailable` on `WorkloadComputeRow` and `ComputeCockpitReport` and integrate `NodeStatsProvider` + Pod-spec limit fallback |
| `kaiscore/pkg/signals/signals_test.go` | Modify | Group 2B | Align legacy `OOMCount24h` fixtures (`lines 121-126,411-414` adding recent RFC 3339 `finishedAt`, updating expectations `line 243: 3->1` and `lines 470,473,482: 6->1`); add `CO-1`/`CO-4` lifecycle, multi-container sidecar, and Pod-limit fallback tests |
| `kaiscore/pkg/health/runner.go` | Modify | Group 2C | Add `RunRuntime`, `RunUpgradeReadinessWithTarget`, `ParseTargetK8sVersion`, `parseK8sTime`, `latestK8sTime`, and `newFindingWithMeta` |
| `kaiscore/pkg/health/analyzers_workload.go` | Modify | Group 2C | Distinguish `SIGSEGV` (`139`), `OOMKilled`, and generic `SIGKILL` (`137`) across `lastState` & `state`; tag `Orphaned Released PV` posture; populate `ObservedAt` |
| `kaiscore/pkg/health/analyzers_network.go` | Modify | Group 2C | Parse CPU/memory/storage/count quantities in `quota_limits` + optional `LimitRange` check (not in `RequiredGVRs`); suppress false Service Criticals on `EndpointSlices` errors; tag posture findings; populate `ObservedAt` |
| `kaiscore/pkg/health/analyzers_cluster.go` | Modify | Group 2C | Populate `ObservedAt` (`event_storm` latest timestamp with `CreatedAt` fallback); tag `security_posture` as `FindingCategoryPosture` |
| `kaiscore/pkg/health/analyzers_dpv2.go` | Modify | Group 2C | Populate `ObservedAt` where K8s timestamps exist (`dpv2_drop_anomaly` `ObservedAt=nil`); tag `dpv2_observability_readiness` as `FindingCategoryPosture` |
| `kaiscore/pkg/health/upgrade.go` | Modify | Group 2C | Implement target-version skew, multi-minor jump, version-gated API removals, exact `(apiGroup, resource)` webhook rules, `LabelSelector` `kube-system` exclusion, per-`svcNS` `CanI` + `EndpointSlices` HA check (never probing `clientConfig.url`), per-config aggregation with `ref.Resource` in `Finding.ID`, and `caBundle` dedup |
| `kaiscore/pkg/health/correlator.go` | Modify | Group 2C | Implement `(analyzer, isRuntime, severity)` capped `ComputeScore` + `-15` posture+upgrade cap; exclude posture/upgrade warning/info from `Correlate` and collapse `pods`/`replicasets` -> `deployments`/`statefulsets`/`daemonsets` preserving node/`Missing` roots |
| `kaiscore/pkg/health/health_test.go` | Modify | Group 2C | Add `CO-3`, `CO-6`, `CO-10`, `CO-11`, `CO-12`, `CO-13`, `CO-14` Red tests while preserving existing 17-analyzer, `gatekeeper-hook`, and `nodes/gke-node-1` assertions |
| `kaiscore/pkg/agent/mcp_filter.go` | Modify | Group 3A | Add optional `mcpPresetMeta` interface (default `MCPPresetCustom`), retain full 98-token denylist (including `"resolve"`), implement closed `sync` noun and PromQL/LogQL/preset-scoped query exemptions rejecting repeated exempted tokens |
| `kaiscore/pkg/agent/mcp.go` | Modify | Group 3A | Implement `mcpPresetMeta` on HTTP MCP tools; export `ProbeHTTPMCPServer(ctx, srv, airgapped)` enforcing `cloneMCPHTTPClient`, `validateRuntimeHTTPURL`, `isBlockedMCPEnv`, `newMCPSecretRedactor`, body discard, and session cleanup |
| `kaiscore/pkg/agent/mcp_stdio.go` | Modify | Group 3A | Implement `mcpPresetMeta` on stdio MCP tools |
| `kaiscore/pkg/agent/callbacks.go` | Modify | Group 3A | Pass preset context (defaulting safely to `MCPPresetCustom`) when evaluating `isUnsafeMCPTool` in `BeforeToolCallback` |
| `kaiscore/pkg/agent/skills.go` | Modify | Group 3A | Export `InspectUserSkills(dir string) ([]engine.SkillInfo, []string)` reusing `os.Root` safe skill loader for `pkg/doctor` |
| `kaiscore/pkg/agent/tools.go` | Modify | Group 3A | Forward `CFSDataUnavailable` / `MemoryHeadroomUnavailable` from `AppPerformanceReport` in `get_workload_perf` (`tools.go:536-564`) |
| `kaiscore/pkg/agent/decision.go` | Modify | Group 3A | Replace unauthenticated `checkEndpointReachable` with hardened per-provider authenticated probe (3xx refused, metadata/airgap dial guard, `isLocalURL` keyless parity, deterministic `gemini-decision` URL, zero body echo, `redact.SanitizeURLsInText` + exact-secret scrub) |
| `kaiscore/pkg/agent/runtime.go` | Modify | Group 3A | Preserve `CheckConfiguredModels` delegating to `CheckConfiguredModelsWithKeys` and forward `r.cfg.APIKeys` in `Runtime.CheckModels` |
| `kaiscore/pkg/agent/manager.go` | Modify | Group 3A | Forward `a.mgr.cfg.APIKeys` in `managedDeepAgent.CheckModels` |
| `kaiscore/pkg/agent/agent_test.go` | Modify | Group 3A | Add `CO-8` provider auth/header/redirect/SSRF/`APIKeys`/`gemini-decision` tests and `TestGetWorkloadPerfToolExposesCFSAndMemoryUnavailableFlags` |
| `kaiscore/pkg/agent/mcp_test.go` | Modify | Group 3A | Add `CO-7` closed-grammar `sync`/query/repeated-token/fallback-callback tests and `ProbeHTTPMCPServer` security tests |
| `kaiscore/pkg/doctor/doctor.go` | Create | Group 3A | Shared `<= 10s` bounded read-only diagnostics runner (`Run(ctx, Options) *engine.DoctorReport`) with injectable factories/probers, enforcing airgap, stdio `LookPath`+`envFrom` non-execution, `DeveloperKnowledge` `skip` when unconfigured/airgapped, `KubeContextManager` isolation, and full secret scrubbing |
| `kaiscore/pkg/doctor/format.go` | Create | Group 3A | Shared `FormatReport(w io.Writer, rep *engine.DoctorReport, format string) error` supporting `table`, `json`, and `md` (called by both `cmd/kais-tui` and `kaiscore/cmd/kais-cli`) |
| `kaiscore/pkg/doctor/doctor_test.go` | Create | Group 3A | Add `CO-9`, `CO-15` doctor airgap, stdio non-exec, `DeveloperKnowledge` skip, timeout, format validation, and short-secret redaction tests |
| `kaiscore/pkg/orchestrator/router_tier0.go` | Modify | Group 3B | Parse `-p`/`--previous`, `--since`, `--tail`, `--target-version`, `--all` (post-loop `dash sre` scoping), and strict unknown `-*` flag rejection preserving bare `"-"` |
| `kaiscore/pkg/orchestrator/tier0_verbs.go` | Modify | Group 3B | Wire `Previous`/`SinceSeconds`/`TailLines` + effective `tailLines` into `buildScrubbedLogTail`; use smart failing/non-sidecar container pick |
| `kaiscore/pkg/orchestrator/orchestrator.go` | Modify | Group 3B | Propagate `--target-version` to `RunUpgradeReadinessWithTarget` (single subtitle prefix) and scrub Tier-0 health/upgrade findings via `redact.SanitizeURLsInText` + `o.deps.Scrubber` |
| `kaiscore/pkg/orchestrator/dash.go` | Modify | Group 3B | Default `:dash sre` to `RunRuntime` + filter mixed posture + recompute `rep.Score` + scrub findings (also reusing finding scrubber in `scrubDashNetView`) + `FormatDashSREViewWithOptions`; update `:dash compute` to render `"n/a"` and `HasBar: false` when unavailable |
| `kaiscore/pkg/orchestrator/orchestrator_test.go` | Modify | Group 3B | Add `CO-2`, `CO-5`, `CO-12`, `CO-14` orchestrator tests |
| `internal/tui/views.go` | Modify | Group 3C | Render `"n/a"` in `renderPerformanceCanvas` & `extractPerformanceCopy` when `*Unavailable` is true; update table column weights (`SEVERITY`/`AGE`/`ANALYZER` weight `1`, `MESSAGE` weight `4`) with safe narrow floors |
| `internal/tui/model.go` | Modify | Group 3C | Render 3-line wrapped unconfigured Kopilot copy fitting `innerW <= 43` when unconfigured or S2 disabled |
| `internal/tui/commands.go` | Modify | Group 3C | Register `--since`, `--tail`, `--target-version` in `filterPositionalArgs` and `--all` Stage-2 completion hint on `:dash sre ` |
| `internal/tui/views_test.go` | Modify | Group 3C | Add `CO-14` 6-column weight/narrow-bounds test and `*Unavailable` `"n/a"` rendering tests (keeping legacy `TestRenderPerformanceCanvas` green) |
| `internal/tui/model_test.go` | Modify | Group 3C | Pass active `S2Label` in `model_test.go:5963-6054` and add test verifying wrapped unconfigured Kopilot copy at 120-col split (`innerW <= 43`) |
| `internal/tui/commands_test.go` | Modify | Group 3C | Add `CO-5` Stage-2 palette target completion test after `:logs --since`/`--tail` and `:dash sre --all` hint test |
| `cmd/kais-tui/main.go` | Modify | Group 4 | Wire `ollamaProbe: config.DefaultOllamaProbe` into production `tuiDeps` |
| `cmd/kais-tui/root.go` | Modify | Group 4 | Promote shared flags to `PersistentFlags()`; wire `AutoBootstrap: true` + `tuiDeps.ollamaProbe` (nil -> noop); add `init [--force]` and `doctor [--format table|json|md]` calling `doctor.Run` + `doctor.FormatReport` |
| `cmd/kais-tui/root_test.go` | Modify | Group 4 | Add `CO-9` & `CO-15` TUI `init`/`doctor` flag inheritance, local `--format` validation, exit-error-after-clean-JSON, fake factories, and hermetic auto-bootstrap tests (existing 29 inline `tuiDeps` sites remain hermetic via nil-probe noop) |
| `kaiscore/cmd/kais-cli/main.go` | Modify | Group 4 | Wire `ollamaProbe: config.DefaultOllamaProbe` into production `cliDeps` |
| `kaiscore/cmd/kais-cli/root.go` | Modify | Group 4 | Pre-validate `--target-version` (removing legacy lines `362-364` duplicate subtitle prefix and passing `--target-version` in `Action.Input`) & `dash --all` before `dispatch`; wire `AutoBootstrap` + `cliDeps.ollamaProbe` (nil -> noop) strictly on `ask`, `diagnose --deep`, `models` (`checkFlag == true`), and `doctor`; add `init [--force]` and `doctor` calling `doctor.Run` + `doctor.FormatReport` |
| `kaiscore/cmd/kais-cli/format.go` | Modify | Group 4 | Render `"n/a"` in `perf` `table`/`md` (adding `Memory Headroom` row in `renderViewMarkdown`) |
| `kaiscore/cmd/kais-cli/cli_test.go` | Modify | Group 4 | Unset `ANTHROPIC_API_KEY` in `TestMain`; add `CO-6`, `CO-9`, `CO-14`, `CO-15` CLI tests |
| `docs/FEATURE-MAP.md` | Modify | Step 0 & Group 4 | Seed S1 (`P0`) surface entry at Step 0 (preserving reachable commit SHA on line 3 so wave `make verify` passes `check_feature_map.py`) and finalize Sections 3 & 4 in Step 4.3 |
| `docs/plans/00-ROADMAP.md` | Modify | Step 0 & Group 4 | Track Milestone `016 (S1 / P0)` `IN_CONSTRUCTION` -> `AUDITED` -> `COMPLETED` |
| `docs/INDEX.md` | Modify | Step 0 & Group 4 | Regenerate via `make docs-index` |

*Deleted files*: None (`0` files deleted).

---

## 3. Micro-Stepped Execution Groups

### Pre-Flight Promotion (Before Step 1.1 Go Code Edits)
- [x] **Step 0**: Upon explicit human approval of this Plan, create branch `feat/s1-p0-credibility-onboarding-dash-hygiene`, promote `docs/plans/2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-plan.md` to `status: in-progress`, add Milestone `016 (S1 / P0)` to `docs/plans/00-ROADMAP.md` at `IN_CONSTRUCTION`, seed S1 (`P0`) in `docs/FEATURE-MAP.md` (preserving a reachable commit SHA on line 3), and run `make docs-index && make audit`.

### Execution Group 1: Foundation (`pkg/redact`, `pkg/engine`, `pkg/config`) — Sequential
- [x] **Step 1.1 (Red)**:
  - In `kaiscore/pkg/redact/redact_test.go`, write tests for `SanitizeURLsInText` stripping `?key=`, userinfo, and fragments.
  - In `kaiscore/pkg/engine/{firewall_test.go,contracts_test.go,table_paths_test.go,tables_test.go}`, write failing tests for `TestFirewallRejectsOrchestratorImportingDoctor` (`CO-15`), `NodeStatsProvider` contracts, `CFSDataUnavailable`/`MemoryHeadroomUnavailable`, `DoctorReport`, `FindingCategory`/`ObservedAt`, `ParseQuantityDecimal`, `FormatHealthView` 6-column `AGE` formatting (`static`/`-`/compact durations), `TestFormatDashSREViewWithOptionsSubtitleCoversRuntimeZeroHiddenHiddenCountAndIncludeAll` (`CO-15`), and `TestSortDynamicTableViewAGESortsStaticAndDashLastInAscAndDescWithoutAffectingOtherColumns` (`CO-14`).
  - In `kaiscore/pkg/config/loader_test.go`, write failing tests for `TestAutoBootstrapRespectsAirgapAndExternalEgressIsolation` (`CO-8`), loopback Ollama `/api/tags` probe (`<= 300ms`, `<= 64 KiB`, zero redirects), `GOOGLE_API_KEY` `APIKeyEnv` parity, and `TestWriteStarterConfigRejectsSymlinkTargetAndSymlinkConfigDir` (`CO-15`).
- [x] **Step 1.2 (Green)**:
  - Implement changes in `kaiscore/pkg/redact/scrub.go`, `kaiscore/pkg/engine/{contracts.go,table_paths.go,tables.go,views.go}`, and `kaiscore/pkg/config/{config.go,loader.go}`; update `kaiscore/pkg/engine/table_registry_test.go:598` (`Cells[2]` -> `Cells[3]`).
- [x] **Step 1.3 (Refactor & Verify)**:
  - Run `(cd kaiscore && GOWORK=off go test -race -v ./pkg/redact/... ./pkg/engine/... ./pkg/config/...)` and `make verify`.

### Execution Group 2: Core Backends — 3 Disjoint Compile-Independent Parallel Workers (`pkg/k8s`, `pkg/signals`, `pkg/health`)

#### Worker 2A: Kubelet cAdvisor Stats (`kaiscore/pkg/k8s`)
- [x] **Step 2A.1 (Red)**: Create `kaiscore/pkg/k8s/cadvisor_stats_test.go` with `TestDirectReaderNodeStatsBoundsMaxNodesRejectsRedirectsAndScrubsErrors`, `TestDirectReaderNodeStatsDistinguishesCanIErrorFromRBACDenied`, `TestParseCAdvisorMetricsSkipsPauseContainersAndZeroLimits` (`CO-1`), RFC 1123 SSRF node-name rejection, and cumulative-vs-delta CFS ratio tests.
- [x] **Step 2A.2 (Green)**: Implement `NodeProxyGetter` / `NodeProxyGet` in `kaiscore/pkg/k8s/client.go`, `cadvisor_stats.go`, wire `DirectReader`, and add compile-time `var _ engine.NodeStatsProvider = (*InformerReader)(nil)` in `informer.go`.
- [x] **Step 2A.3 (Verify)**: Run `(cd kaiscore && GOWORK=off go test -race -v ./pkg/k8s/...)`.

#### Worker 2B: Signals, 24h OOM Window & Smart Container Pick (`kaiscore/pkg/signals`)
- [x] **Step 2B.1 (Red)**: In `kaiscore/pkg/signals/signals_test.go`, add `TestExtractPodLifecycleStatsAtWindowingAndNoDoubleCount` (`CO-4`), Pod-spec memory limit fallback & `CFSDataUnavailable`/`MemoryHeadroomUnavailable` tests (`CO-1`), and multi-container failing/non-sidecar selection tests; align legacy fixtures (`lines 121-126,411-414` adding recent RFC 3339 `finishedAt`, updating `line 243: 3->1` and `lines 470,473,482: 6->1`).
- [x] **Step 2B.2 (Green)**: Update `kaiscore/pkg/signals/{cfs.go,collector.go,compute.go}` preserving `Metrics()`-supplied counters and silent non-`NodeStatsProvider` readers.
- [x] **Step 2B.3 (Verify)**: Run `(cd kaiscore && GOWORK=off go test -race -v ./pkg/signals/...)`.

#### Worker 2C: Health Analyzers, Target Upgrade, Webhooks, Scoring & Correlation (`kaiscore/pkg/health`)
- [x] **Step 2C.1 (Red)**: In `kaiscore/pkg/health/health_test.go`, add `TestQuotaLimitsMixedQuantitiesAndOptionalLimitRangeRBAC`, `TestNetworkingPolicyEndpointSlicesErrorVsEmptySlice`, `TestPodCrashOOMAndSignalsDistinguish139And137AcrossStates` (`CO-3`), `TestUpgradeCheckTargetVersionFailsBeforeClusterNoDoubleSubtitleAndGuardsDowngrade` (`CO-6`), `TestUpgradeWebhookBackendHACrossNamespaceRBAC403AndClientConfigURLAirgap`, `TestUpgradeReadinessWebhookUniqueIDAcrossKindsAndServiceNamespaceLookup` (`CO-10`), `TestUpgradeWebhookNamespaceSelectorExactKubeSystemExclusionSemantics` (`CO-11`), `TestComputeScoreMixedAnalyzerCapsAndCombinedPostureCap` (`CO-12`), `TestCorrelateControllerCollapsePreservesNodeAndMissingDependencyRoots` (`CO-13`), and `TestAnalyzerObservedAtEventStormLatestAndDPv2NilFallback` (`CO-14`).
- [x] **Step 2C.2 (Green)**: Update `kaiscore/pkg/health/{runner.go,analyzers_workload.go,analyzers_network.go,analyzers_cluster.go,analyzers_dpv2.go,upgrade.go,correlator.go}`.
- [x] **Step 2C.3 (Join & Verify)**: Run `(cd kaiscore && GOWORK=off go test -race -v ./pkg/health/...)` and `make verify` after Group 2 joins.

### Execution Group 3: Consumers & Surfaces — Parallel (`3A` || `3B`), Then Sequenced `3C` (`internal/tui`)

#### Worker 3A (Parallel with 3B): MCP Filter, Provider Auth Probes & Shared `pkg/doctor` (`kaiscore/pkg/agent`, `kaiscore/pkg/doctor`)
- [x] **Step 3A.1 (Red)**:
  - In `kaiscore/pkg/agent/mcp_test.go`, add `TestIsUnsafeMCPToolRejectsRepeatedTokensAndFallbackCustomExecuteQuery`, `TestMCPFilterClosedGrammarSyncAndPresetScopedQueries` (`CO-7`), and `TestProbeHTTPMCPServerEnforcesEnvDenylistExactSecretRedactionAndDoctorSkipsUnconfiguredDK` (`CO-15`).
  - In `kaiscore/pkg/agent/agent_test.go`, add `TestCheckConfiguredModelsKeylessLocalParityWithIsLocalURL`, `TestCheckConfiguredModelsGeminiDecisionDefaultAndCustomBaseURL`, `TestRuntimeCheckModelsHonorsAPIKeyOverridesAndGoogleAPIKeyFallback` (`CO-8`), and `TestGetWorkloadPerfToolExposesCFSAndMemoryUnavailableFlags` (`CO-15`).
  - Create `kaiscore/pkg/doctor/doctor_test.go` with `TestDoctorEnforcesAirgapSkipsStdioExecAndRedactsAllSecrets` (`CO-9`) and `doctor.FormatReport` `table`/`json`/`md`/invalid-format tests.
- [x] **Step 3A.2 (Green)**: Update `kaiscore/pkg/agent/{mcp_filter.go,mcp.go,mcp_stdio.go,callbacks.go,skills.go,tools.go,decision.go,runtime.go,manager.go}` and create `kaiscore/pkg/doctor/{doctor.go,format.go}`.
- [x] **Step 3A.3 (Verify)**: Run `(cd kaiscore && GOWORK=off go test -race -v ./pkg/agent/... ./pkg/doctor/...)`.

#### Worker 3B (Parallel with 3A): Orchestrator Tier-0 Flags, Dash Hygiene & Scrubbing (`kaiscore/pkg/orchestrator`)
- [x] **Step 3B.1 (Red)**: In `kaiscore/pkg/orchestrator/orchestrator_test.go`, add `TestDashComputeRendersNAAndSuppressesBarsWhenCFSAndHeadroomUnavailable` (`CO-2`), `TestTier0LogsTail500PreservesRequestedLinesUnder32KiBCap`, `TestTier0ParserRejectsUnknownFlagsSubSecondSinceAndInvalidTailBounds` (`CO-5`), `TestDashSREDefaultRecomputesRuntimeScoreAndCountsHiddenMixedPostureAdvisories`, `TestDashSRESubtitleIndicatesRuntimeScopeEvenWhenHiddenAdvisoriesZero` (`CO-12`), `TestDashSREAndHealthScrubFindingMessagesURLsAndNeverLeakCABundlePEM`, and `TestDashAllFlagScopedStrictlyToDashSREWithZeroClusterCallsOnCLIMismatchAndOtherVerbs` (`CO-14`).
- [x] **Step 3B.2 (Green)**: Update `kaiscore/pkg/orchestrator/{router_tier0.go,tier0_verbs.go,orchestrator.go,dash.go}`.
- [x] **Step 3B.3 (Verify)**: Run `(cd kaiscore && GOWORK=off go test -race -v ./pkg/orchestrator/...)`.

#### Worker 3C (Sequenced After Step 3B.3 Passes): TUI Rendering & Palette (`internal/tui`)
- [x] **Step 3C.1 (Red)**:
  - In `internal/tui/{views_test.go,model_test.go,commands_test.go}`, add `TestRenderHealthAndDashSRESixColumnWeightsAndNarrowWidthBounds` (`CO-14`), `*Unavailable` `"n/a"` rendering tests, wrapped unconfigured Kopilot copy test (aligning `model_test.go:5963-6054` to pass an active `S2Label`), and `TestCommandPaletteLogsSinceAndTailFlagsPreserveStage2TargetCompletion` (`CO-5`).
- [x] **Step 3C.2 (Green)**: Update `internal/tui/{views.go,model.go,commands.go}`.
- [x] **Step 3C.3 (Join & Verify)**: Run `go test -race -v ./internal/tui/...` and `make verify` after Group 3 joins.

### Execution Group 4: Binary Entrypoints (`cmd/kais-tui`, `kaiscore/cmd/kais-cli`), Docs & Full Proof — Sequential
- [x] **Step 4.1 (Red)**:
  - In `cmd/kais-tui/root_test.go`, add `TestTUIRootAutoBootstrapHermeticWithInjectedOllamaProbe`, `TestTUIAndCLIInitDoctorFlagInheritanceAndFormatValidation` (`CO-9`), `TestDoctorExitCodeReturnsErrorAfterRenderingCleanJSONStdoutAndValidatesFormatLocallyOnTUI`, and `TestCLIAndTUIDoctorInjectFakeFactoriesAndNeverDialRealKubeconfigOrOllama` (`CO-15`).
  - In `kaiscore/cmd/kais-cli/cli_test.go`, unset `ANTHROPIC_API_KEY` in `TestMain`, and add CLI tests for `TestCLIUpgradeCheckTargetVersionPropagatesNormalizedTargetWithoutDoubleSubtitlePrefix` (`CO-6`/`CO-15`), `dash <compute|topo|net> --all` pre-cluster rejection (`CO-14`), `init`/`doctor` flag inheritance, formatting & exit codes (`CO-9`/`CO-15`), `models --check` vs `--check=false` auto-bootstrap isolation, and `perf` `"n/a"` table/Markdown rendering.
- [x] **Step 4.2 (Green)**: Update `cmd/kais-tui/{main.go,root.go}` and `kaiscore/cmd/kais-cli/{main.go,root.go,format.go}` (explicitly removing legacy `kaiscore/cmd/kais-cli/root.go:362-364` duplicate subtitle prefixing).
- [x] **Step 4.3 (Docs & Surface Map)**: Finalize `docs/FEATURE-MAP.md` (Sections 3 & 4), update `docs/plans/00-ROADMAP.md`, and run `make docs-index`.
- [ ] **Step 4.4 (Full Proof)**: Run `make verify && make eval && make check-bands && make build-cli && make build` plus `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main`.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| Kubelet `/metrics/cadvisor` SSRF or 3xx redirect bypass via `nodeName` | High | Strict RFC 1123 DNS-subdomain regex validation before URL assembly, `url.PathEscape`, hardcoded `/proxy/metrics/cadvisor`, and cloned HTTP client refusing all 3xx redirects (`CO-1`). |
| `models --check` credential exfiltration via redirects or raw error bodies | High | Header-only auth (zero `?key=`), refuse all 3xx redirects, dial-time metadata & airgap IP validation, discard response body (`<= 4 KiB`), and scrub via `redact.SanitizeURLsInText` + exact-secret redactor (`CO-8`). |
| `kais init` symlink overwrite (CWE-59) or secret write | High | `os.Lstat(dir)` leaf config dir symlink check, `0700` dir creation, `os.Lstat(target)` rejecting symlinks/non-regular files even with `--force`, `O_CREATE|O_EXCL` `0600` (`!force`), temp + `Sync` + `Rename` (`force`), writing `apiKeyEnv` names only (`CO-15`). |
| `config.Load` auto-bootstrap flaking hermetic CI/dev tests | High | Default `LoadOptions.AutoBootstrap = false`; wire `DefaultOllamaProbe` strictly in `main.go` with nil-probe noop in `root.go` (protecting all 29 inline `tuiDeps` sites in `cmd/kais-tui/root_test.go`); unset `ANTHROPIC_API_KEY` in `cli_test.go:TestMain` (`CO-8`, `CO-9`). |
| `Correlate` controller collapse re-rooting node incidents (`health_test.go:1010-1024`) | Medium | Restrict `BottomUp` controller-root promotion strictly to `pods`/`replicasets` findings (`deployments`/`statefulsets`/`daemonsets`), preserving `nodes/*` and `TopDown` `Missing` roots (`CO-13`). |
| Breaking `internal/tui` `40/40` Help ceiling or `depguard` firewalls | Medium | Keep `init`/`doctor` as binary Cobra subcommands only; isolate shared diagnostics & formatter inside `kaiscore/pkg/doctor` and add `TestFirewallRejectsOrchestratorImportingDoctor` (`CO-15`). |
| Wave `make verify` failing on `check_feature_map.py` or Group 3 compile race | Medium | Seed `docs/FEATURE-MAP.md` at Step 0; sequence `3C` (`internal/tui`) strictly after `3B` (`pkg/orchestrator`) passes tests. |
| `bin/kais-cli` exceeding `35 MiB` static binary budget | Medium | Pure-Go stdlib + existing packages only (`0` new `go.mod` modules); verified directly by `make build-cli`. |

---

## 5. Proof of Correctness & Harness

- [ ] **Command**: `make verify` exits code `0` (docs chain, `INDEX.md`, directives, feature map, `gofmt`, `go vet`, `golangci-lint` 5-rule `depguard`, `go test -race`, zero `TODO:`/`FIXME:`).
- [ ] **Command**: `make eval` exits code `0` (`47/47` regression evals + SHA-256 dataset lock + mutant graders).
- [ ] **Command**: `make check-bands && make build-cli && make build` exit code `0` (`bin/kais-cli < 35 MiB`, `CGO_ENABLED=0`).
- [ ] **Command**: `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main` exits code `0`.
- [ ] **Zero Anti-Shortcuts**: Zero `TODO:`, `FIXME:`, skipped tests, or stubbed production paths.

---

## 6. Validation Carry-Over (Confirmed Importants -> Named Red Tests)

Per `docs/REVIEW.md`, every confirmed Important from Spec Rounds 1–3 (`CO-1`..`CO-14`) and Plan Round 1 (`CO-15`) maps to a named failing (Red) test executed during TDD and required green before `status: shipped`:

| Carry-Over ID | Review Round | Step | Named Behavioral Red Test | Status |
| :--- | :--- | :--- | :--- | :--- |
| `CO-1` | Spec R1/R2 | Step 2A.1 | `TestDirectReaderNodeStatsBoundsMaxNodesRejectsRedirectsAndScrubsErrors`, `TestDirectReaderNodeStatsDistinguishesCanIErrorFromRBACDenied`, `TestParseCAdvisorMetricsSkipsPauseContainersAndZeroLimits` | [x] |
| `CO-2` | Spec R1 | Step 3B.1 | `TestDashComputeRendersNAAndSuppressesBarsWhenCFSAndHeadroomUnavailable` | [x] |
| `CO-3` | Spec R1 | Step 2C.1 | `TestQuotaLimitsMixedQuantitiesAndOptionalLimitRangeRBAC`, `TestNetworkingPolicyEndpointSlicesErrorVsEmptySlice`, `TestPodCrashOOMAndSignalsDistinguish139And137AcrossStates` | [x] |
| `CO-4` | Spec R2 | Step 2B.1 | `TestExtractPodLifecycleStatsAtWindowingAndNoDoubleCount` | [x] |
| `CO-5` | Spec R1 | Step 3B.1, 3C.1 | `TestTier0LogsTail500PreservesRequestedLinesUnder32KiBCap`, `TestTier0ParserRejectsUnknownFlagsSubSecondSinceAndInvalidTailBounds`, `TestCommandPaletteLogsSinceAndTailFlagsPreserveStage2TargetCompletion` | [x] |
| `CO-6` | Spec R1 | Step 2C.1, 4.1 | `TestUpgradeCheckTargetVersionFailsBeforeClusterNoDoubleSubtitleAndGuardsDowngrade` | [x] |
| `CO-7` | Spec R2 | Step 3A.1 | `TestIsUnsafeMCPToolRejectsRepeatedTokensAndFallbackCustomExecuteQuery`, `TestMCPFilterClosedGrammarSyncAndPresetScopedQueries` | [x] |
| `CO-8` | Spec R1/R2 | Step 1.1, 3A.1 | `TestAutoBootstrapRespectsAirgapAndExternalEgressIsolation`, `TestCheckConfiguredModelsKeylessLocalParityWithIsLocalURL`, `TestCheckConfiguredModelsGeminiDecisionDefaultAndCustomBaseURL`, `TestRuntimeCheckModelsHonorsAPIKeyOverridesAndGoogleAPIKeyFallback` | [x] |
| `CO-9` | Spec R1/R2 | Step 3A.1, 4.1 | `TestDoctorEnforcesAirgapSkipsStdioExecAndRedactsAllSecrets`, `TestTUIRootAutoBootstrapHermeticWithInjectedOllamaProbe`, `TestTUIAndCLIInitDoctorFlagInheritanceAndFormatValidation` | [x] |
| `CO-10` | Spec R3 | Step 2C.1 | `TestUpgradeWebhookBackendHACrossNamespaceRBAC403AndClientConfigURLAirgap`, `TestUpgradeReadinessWebhookUniqueIDAcrossKindsAndServiceNamespaceLookup` | [x] |
| `CO-11` | Spec R3 | Step 2C.1 | `TestUpgradeWebhookNamespaceSelectorExactKubeSystemExclusionSemantics` | [x] |
| `CO-12` | Spec R3 | Step 2C.1, 3B.1 | `TestDashSREDefaultRecomputesRuntimeScoreAndCountsHiddenMixedPostureAdvisories`, `TestDashSRESubtitleIndicatesRuntimeScopeEvenWhenHiddenAdvisoriesZero`, `TestComputeScoreMixedAnalyzerCapsAndCombinedPostureCap` | [x] |
| `CO-13` | Spec R3 | Step 2C.1 | `TestCorrelateControllerCollapsePreservesNodeAndMissingDependencyRoots` | [x] |
| `CO-14` | Spec R3 | Step 1.1, 2C.1, 3B.1, 3C.1, 4.1 | `TestDashSREAndHealthScrubFindingMessagesURLsAndNeverLeakCABundlePEM`, `TestAnalyzerObservedAtEventStormLatestAndDPv2NilFallback`, `TestDashAllFlagScopedStrictlyToDashSREWithZeroClusterCallsOnCLIMismatchAndOtherVerbs`, `TestSortDynamicTableViewAGESortsStaticAndDashLastInAscAndDescWithoutAffectingOtherColumns`, `TestRenderHealthAndDashSRESixColumnWeightsAndNarrowWidthBounds` | [x] |
| `CO-15` | Plan R1 | Step 1.1, 3A.1, 4.1 | `TestWriteStarterConfigRejectsSymlinkTargetAndSymlinkConfigDir`, `TestProbeHTTPMCPServerEnforcesEnvDenylistExactSecretRedactionAndDoctorSkipsUnconfiguredDK`, `TestGetWorkloadPerfToolExposesCFSAndMemoryUnavailableFlags`, `TestFirewallRejectsOrchestratorImportingDoctor`, `TestFormatDashSREViewWithOptionsSubtitleCoversRuntimeZeroHiddenHiddenCountAndIncludeAll`, `TestDoctorExitCodeReturnsErrorAfterRenderingCleanJSONStdoutAndValidatesFormatLocallyOnTUI`, `TestCLIAndTUIDoctorInjectFakeFactoriesAndNeverDialRealKubeconfigOrOllama`, `TestCLIUpgradeCheckTargetVersionPropagatesNormalizedTargetWithoutDoubleSubtitlePrefix` | [x] |
