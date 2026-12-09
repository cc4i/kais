---
slug: daily-driver-scale-remote-accelerators
kind: report
status: final
---

# Spec Validation Report: S1 (Track A / P0) — Live-Cluster Signal Truth, Analyzer Accuracy, Onboarding & Dash SRE Signal Hygiene

**Target Spec**: [`docs/specs/2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-design.md`](../specs/2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-design.md)  
**Linked Intent**: [`docs/intent/2026-12-08-daily-driver-scale-remote-accelerators-intent.md`](../intent/2026-12-08-daily-driver-scale-remote-accelerators-intent.md)  
**Panel**: 3 Independent Read-Only Skeptics (Skeptic 1: Security, Privacy, Airgap & RBAC; Skeptic 2: Go Contracts, Signals, Analyzers & Existing-Test Compatibility; Skeptic 3: CLI, Orchestrator, TUI UX & Provider Protocols)  
**Date**: 2026-12-08  
**Verdict**: **PASSED (Stories 1–6: 3-of-3 unanimous APPROVED on Round 2; Story 7 delta: 2-of-3 majority APPROVED on Round 3 <= 3, 0 confirmed Blockers, both 1-vote factual corrections folded in)**

---

## 1. Round-by-Round Vote Summary

| Round | Scope | Skeptic 1 (Security) | Skeptic 2 (Contracts & Signals) | Skeptic 3 (CLI, TUI & Providers) | Confirmed Blockers (2-of-3) | Outcome |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| Round 1 | Stories 1–6 | REJECTED (6) | REJECTED (5) | REJECTED (5) | 7 deduplicated | Revised spec |
| Round 2 | Stories 1–6 | **APPROVED** (0) | **APPROVED** (0) | **APPROVED** (0) | **0** | **PASSED (3/3 unanimous)** |
| Round 3 | Story 7 Delta (Dash SRE Hygiene & `ObservedAt`/`AGE`) | **APPROVED** (0) | REJECTED (2 1-vote factual corrections folded in) | **APPROVED** (0) | **0** | **PASSED (2/3 majority, Round 3 <= 3)** |

---

## 2. Resolved Blockers & Folded Factual Corrections (Rounds 1–3)

### Round 1 -> Round 2 (Stories 1–6)
1. **B1 (`2/3` overlap — Skeptic 1 #5, Skeptic 2 B1: Kubelet `/stats/summary` Has Zero CFS Counters + Invalid `nodes/stats` RBAC + Node-Name SSRF)**: Replaced `/stats/summary` JSON with `GET /api/v1/nodes/{node}/proxy/metrics/cadvisor` (Prometheus text exposition for `container_cpu_cfs_periods_total`, `container_cpu_cfs_throttled_periods_total`, `container_memory_working_set_bytes`, `container_spec_memory_limit_bytes`), gated strictly on cluster-scoped `CanI("", "nodes/proxy", "get")`, added RFC 1123 DNS-subdomain `nodeName` validation rejecting `:`, `/`, `..`, etc., refused 3xx redirects, defined cumulative (1st scrape) vs windowed-delta (repeat scrape) CFS semantics, and enforced `<= 8` nodes / `<= 4` concurrency / `<= 2s` per-node / `<= 5s` total / `<= 2 MiB` caps.
2. **B2 (`2/3` overlap — Skeptic 2 B2, Skeptic 3 #2: `CFSDataAvailable` Zero-Value Breaks `views_test.go` & Omits `:dash compute`)**: Replaced positive availability bools with opt-in `CFSDataUnavailable` / `MemoryHeadroomUnavailable` (zero-value `false` preserves legacy struct literals in `internal/tui/views_test.go:288-324,2380-2396,2651-2685`), decoupled `"n/a"` rendering from `len(DegradedSources) > 0`, preserved `Metrics()`-supplied counters and silent non-`NodeStatsProvider` readers (`signals_test.go:759,778,788`), and mirrored fields across `WorkloadComputeRow`, `ComputeCockpitReport`, `:dash compute` (`HasBar: false`), `extractPerformanceCopy`, and CLI formatters.
3. **B3 (`3/3` unanimous — Skeptic 1 #1/#2, Skeptic 2 B4, Skeptic 3 #4: MCP Filter `resolve` Bypass & Denylist Contradiction)**: Removed `"resolve"` from read-only verbs (keeping PagerDuty `resolve_incident` blocked per `mcp_filter.go:49`), retained the full 98-token `unsafeMCPToolTokens` denylist as baseline (preserving all 11 neutral MCP test tools such as `compute_metrics` and `dump_env`), and restricted exemptions to two closed token grammars: non-leading `sync` preceded by a strict read verb (no `and`/`then`/`or`) + read noun (`status`/`history`/`diff`/etc.), and PromQL/LogQL or observability-preset-scoped (`MCPPresetPrometheus`/`MCPPresetLoki`/`MCPPresetHubble` or `ReadOnlyHint=true`) query compounds with zero other unsafe/SQL-write tokens.
4. **B4 (`3/3` unanimous — Skeptic 1 #3, Skeptic 2 B3, Skeptic 3 #5: `config.Load` Auto-Bootstrap Breaks Hermeticity & Offline Commands)**: Inverted default to `LoadOptions.AutoBootstrap = false` (keeping `config.Load` and offline commands `audit`, `sessions`, `undo --list`, `models --check=false` pure), wired opt-in bootstrap strictly on AI-capable production entrypoints with an injectable loopback `/api/tags` `OllamaProbe` seam (`<= 300ms`, `<= 64 KiB`, zero redirects), enforced effective `cfg.Airgapped`, pinned non-deprecated slugs (`gemini-3.8-flash`, `claude-sonnet-5`), and required unsetting `ANTHROPIC_API_KEY` in `cli_test.go:TestMain`.
5. **B5 (`2/3` overlap — Skeptic 1 #4, Skeptic 3 #1, Skeptic 2 I1: `models --check` & `doctor` Provider Protocol, Redirect Exfiltration & SSRF)**: Added an explicit per-provider probe matrix for `gemini`, `gemini-decision`, `anthropic` (`x-api-key` + `anthropic-version: 2023-06-01`), and `openai-compat` (`/v1` dedup, keyless loopback empty-body HTTP 200, omitting dummy `"ollama"` header), refused all 3xx redirects, added dial-time metadata (`169.254.169.254`, `fd00:ec2::254`) and airgap IP guards, prohibited raw body echo, added `CheckConfiguredModelsWithKeys` forwarding `r.cfg.APIKeys`, isolated `doctor` in `kaiscore/pkg/doctor` (preserving zero `orchestrator -> agent` imports and `.golangci.yml` `cmd_boundary`), and required `LookPath` + `envFrom` validation for stdio MCP servers within a `<= 10s` timeout.
6. **B6 (`1/3` Security Blocker — Skeptic 1 #6: `init` Symlink Overwrite & Atomic Write Safety)**: Mandated `0700` config dir creation, `os.Lstat` symlink and non-regular file refusal (even under `--force`), `O_CREATE|O_EXCL` `0600` creation when `!force`, atomic temp + `Sync` + `Rename` `0600` when `force`, and promoting shared flags to `PersistentFlags()` on `cmd/kais-tui/root.go`.
7. **B7 (`2/3` overlap — Skeptic 2 B5, Skeptic 3 #3: `OOMCount24h` Semantics & Unconfigured Kopilot Copy Width/Test Compatibility)**: Preserved `ExtractPodLifecycleStats` + added `ExtractPodLifecycleStatsAt`, restricted OOM counting to `reason == "OOMKilled"` within 24h `finishedAt` with pod-age `RestartVelocityPerHr`, specified multi-line unconfigured Kopilot copy fitting `innerW <= 43` without clipping `kais init`, and explicitly accounted for aligning `internal/tui/model_test.go:5963-6054`.

### Round 3 Folded Factual Corrections (Story 7 Delta — 1-Vote Findings Folded Per `docs/REVIEW.md`)
8. **R3-F1 (`S2-R3-B1` + `2/3` overlap `S2-R3-I1`/`S3-R3-I3` — `BlastRadiusGraph.BottomUp` Controller Scope)**: Verified `kaiscore/pkg/graph/builder.go:68-72` lists `deployments`, `statefulSets`, `daemonSets`, `replicaSets`, and `pods` (zero `GVRJobs`/`GVRCronJobs`). Aligned Scenario 7.3 and §3.3 with the accepted intent (`deployments`, `statefulsets`, `daemonsets`, deferring `Job`/`CronJob` graph edges to `S3`) and restricted `BottomUp` controller-root collapse strictly to `pods`/`replicasets` findings so `nodes/gke-node-1` and `Missing`-dependency roots are preserved (`health_test.go:1010-1024`).
9. **R3-F2 (`S2-R3-B2` — Exact Kubernetes `(apiGroup, resource)` Tuples for Core Webhooks & Disambiguated `Finding.ID`)**: Fixed Scenario 7.2 to match accurate Kubernetes API groups (`""` for core pods/nodes/namespaces/endpoints/services/events/secrets/configmaps, `"apps"` for deployments/daemonsets/replicasets/statefulsets, `"discovery.k8s.io"` for endpointslices, `"coordination.k8s.io"` for leases, plus `"*"` and `/subresource` stripping) and included `ref.Resource` in webhook `Finding.ID` to prevent same-name Validating/Mutating collisions; also added post-filter `rep.Score = health.ComputeScore(rep.Findings)` recomputation (`3/3` overlap `S1-R3-N1`/`S2-R3-I3`/`S3-R3-I2`).

---

## 3. Validation Carry-Over Red Tests for Stage 2b Plan

Per `docs/REVIEW.md`, all confirmed Importants from Rounds 1–3 carry into the Stage 2b TDD Plan as named Red tests:

| Carry-Over ID | Source | Package(s) | Required Behavioral Red Test |
| :--- | :--- | :--- | :--- |
| `CO-1` | S1-R1-I1/I2, S2-R2-I2 | `pkg/k8s`, `pkg/signals` | `TestDirectReaderNodeStatsBoundsMaxNodesRejectsRedirectsAndScrubsErrors` + `TestDirectReaderNodeStatsDistinguishesCanIErrorFromRBACDenied` + `TestParseCAdvisorMetricsSkipsPauseContainersAndZeroLimits` |
| `CO-2` | S3-R1-I2 | `pkg/signals`, `pkg/orchestrator` | `TestDashComputeRendersNAAndSuppressesBarsWhenCFSAndHeadroomUnavailable` |
| `CO-3` | S2-R1-I3/I4/I6 | `pkg/health` | `TestQuotaLimitsMixedQuantitiesAndOptionalLimitRangeRBAC` + `TestNetworkingPolicyEndpointSlicesErrorVsEmptySlice` + `TestPodCrashOOMAndSignalsDistinguish139And137AcrossStates` |
| `CO-4` | S2-R2-I1 | `pkg/signals` | `TestExtractPodLifecycleStatsAtWindowingAndNoDoubleCount` (plus aligning legacy `signals_test.go:243,470,473,482` fixtures to explicit 24h `finishedAt` timestamps) |
| `CO-5` | S3-R1-I3/I4/I5 | `pkg/orchestrator`, `internal/tui` | `TestTier0LogsTail500PreservesRequestedLinesUnder32KiBCap` + `TestTier0ParserRejectsUnknownFlagsSubSecondSinceAndInvalidTailBounds` + `TestCommandPaletteLogsSinceAndTailFlagsPreserveStage2TargetCompletion` |
| `CO-6` | S2-R1-I2, S3-R1-I6 | `pkg/health`, `cmd/kais-cli` | `TestUpgradeCheckTargetVersionFailsBeforeClusterNoDoubleSubtitleAndGuardsDowngrade` |
| `CO-7` | S1-R2-I3, S2-R2-I4 | `pkg/agent` | `TestIsUnsafeMCPToolRejectsRepeatedTokensAndFallbackCustomExecuteQuery` + `TestMCPFilterClosedGrammarSyncAndPresetScopedQueries` |
| `CO-8` | S1-R2-I1/I2, S2-R1-I7, S3-R2-I1 | `pkg/config`, `pkg/agent` | `TestAutoBootstrapRespectsAirgapAndExternalEgressIsolation` + `TestCheckConfiguredModelsKeylessLocalParityWithIsLocalURL` + `TestCheckConfiguredModelsGeminiDecisionDefaultAndCustomBaseURL` + `TestRuntimeCheckModelsHonorsAPIKeyOverridesAndGoogleAPIKeyFallback` |
| `CO-9` | S1-R2-I4, S2-R2-I3, S3-R1-I1 | `pkg/doctor`, `cmd/kais-tui`, `cmd/kais-cli` | `TestDoctorEnforcesAirgapSkipsStdioExecAndRedactsAllSecrets` + `TestTUIRootAutoBootstrapHermeticWithInjectedOllamaProbe` + `TestTUIAndCLIInitDoctorFlagInheritanceAndFormatValidation` |
| `CO-10` | S1-R3-I1, S2-R3-I2 | `pkg/health` | `TestUpgradeWebhookBackendHACrossNamespaceRBAC403AndClientConfigURLAirgap` + `TestUpgradeReadinessWebhookUniqueIDAcrossKindsAndServiceNamespaceLookup` |
| `CO-11` | S1-R3-I2, S2-R3-N2 | `pkg/health` | `TestUpgradeWebhookNamespaceSelectorExactKubeSystemExclusionSemantics` |
| `CO-12` | S1-R3-I4/N1, S2-R3-I3/I4, S3-R3-I2 | `pkg/health`, `pkg/orchestrator` | `TestDashSREDefaultRecomputesRuntimeScoreAndCountsHiddenMixedPostureAdvisories` + `TestDashSRESubtitleIndicatesRuntimeScopeEvenWhenHiddenAdvisoriesZero` + `TestComputeScoreMixedAnalyzerCapsAndCombinedPostureCap` |
| `CO-13` | S2-R3-I1, S3-R3-I3 | `pkg/health` | `TestCorrelateControllerCollapsePreservesNodeAndMissingDependencyRoots` |
| `CO-14` | S1-R3-I3, S2-R3-I5, S3-R3-I1/I4/I5 | `pkg/orchestrator`, `pkg/engine`, `pkg/health`, `internal/tui`, `cmd/kais-cli` | `TestDashSREAndHealthScrubFindingMessagesURLsAndNeverLeakCABundlePEM` + `TestAnalyzerObservedAtEventStormLatestAndDPv2NilFallback` + `TestDashAllFlagScopedStrictlyToDashSREWithZeroClusterCallsOnCLIMismatchAndOtherVerbs` + `TestSortDynamicTableViewAGESortsStaticAndDashLastInAscAndDescWithoutAffectingOtherColumns` + `TestRenderHealthAndDashSRESixColumnWeightsAndNarrowWidthBounds` |

---

## 4. Gate Decision

- **Round 3 Panel Verdicts**: Skeptic 1 (Security) `APPROVED` · Skeptic 2 (Contracts & Signals) `REJECTED` (both 1-vote factual corrections folded directly into Spec S1) · Skeptic 3 (CLI, TUI & Providers) `APPROVED` (**2-of-3 majority APPROVED, 0 confirmed Blockers, Round 3 <= 3**).
- **Next Gate**: Present [`docs/specs/2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-design.md`](../specs/2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-design.md) for explicit human approval (`status: approved`) before Stage 2b Plan authoring (`plan-author`).
