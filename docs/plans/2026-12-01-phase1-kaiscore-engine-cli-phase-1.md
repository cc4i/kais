---
slug: phase1-kaiscore-engine-cli
kind: plan
status: shipped
shipped: 6999b74
parent: docs/specs/2026-12-01-phase1-kaiscore-engine-cli-design.md
---

# Plan: Phase 1 — `kaiscore` Engine, Deep Signals, Centralized S1/S2 Orchestrator & Headless `kais-cli`

**Linked Spec**: [`docs/specs/2026-12-01-phase1-kaiscore-engine-cli-design.md`](../specs/2026-12-01-phase1-kaiscore-engine-cli-design.md)  
**Author**: Architect Agent  
**Date**: 2026-12-01  
**Status**: Shipped (`6999b74`)

---

## 1. Scope & Strategy

- **Objective**: Build the complete Phase 1 headless `kaiscore` SRE engine (`pkg/engine` contracts, `pkg/redact`, `pkg/policy`, `pkg/k8s`, `pkg/signals`, `pkg/graph`, `pkg/health`, `pkg/orchestrator`, encapsulated `pkg/agent` with `gemini-decision-1` + `ADK-Go v2` + 5 embedded `SKILL.md` packs) and runnable `<35 MB` CLI (`kaiscore/cmd/kais-cli`) while keeping all 3 architectural firewall rules strictly green.
- **Strategy**: Vertical-slice behavioral TDD (`.agents/skills/tdd/SKILL.md`: `Red -> Green -> Refactor -> make verify`) across 7 dependency-ordered execution groups on branch `feat/002-phase1-kaiscore-engine-cli`. Run OSV dependency validation before adding each external Go module. Zero edits to `reference/k9s/`.
- **Estimated Execution Groups**: 7 sequential execution groups (each concluding with `cd kaiscore && go test -race ./...` and `make verify`).

---

## 2. File Change Map

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `kaiscore/go.mod` & `kaiscore/go.sum` | Modify | Add OSV-verified `k8s.io/{client-go,api,apimachinery} v0.37.3`, `google.golang.org/adk/v2 v2.8.0`, `google.golang.org/genai v1.79.1`, `github.com/spf13/cobra v1.10.2` |
| `kaiscore/pkg/engine/contracts.go` & `contracts_test.go` | New | Pure-domain contracts (`ResourceDoc`, `GVR`, `ClusterReader`, `ServerCapabilities`, `AppPerformanceReport`, `Finding`, `HealthReport`, `BlastRadiusView`, `ViewSpec`, `WorkspaceState`, `Action`, `DecisionRouter`, `DeepAgent`) |
| `kaiscore/pkg/engine/firewall_test.go` | Modify | Extend AST checks to assert zero `cobra` imports inside `kaiscore/pkg/**` and keep Rules 1–3 green across all new packages |
| `kaiscore/pkg/redact/{project.go,scrub.go,redact_test.go}` | New | `SafeProjection` allowlist, structural Secret/Helm/ConfigMap/log scrubbing, and 50-vector adversarial leak test suite |
| `kaiscore/pkg/policy/{gate.go,audit.go,policy_test.go}` | New | 3-tier `PolicyGate` (`observe`/`propose`/`auto-safe`), `--readonly` enforcement, `audit.jsonl` append/read, and `Undo` Server-Side DryRun rollback |
| `kaiscore/pkg/k8s/{client.go,direct.go,informer.go,discovery.go,metrics.go,k8s_test.go}` | New | ONLY package importing `k8s.io/*`: `DirectReader`, bounded LRU `InformerReader` (`maxNamespaces: 8`, `managedFields` strip), `DiscoveryRegistry`, `CanI` 5m cache, context-scoped `MetricsRing` |
| `kaiscore/pkg/signals/{collector.go,cfs.go,logs.go,signals_test.go}` | New | K8s-native deep performance extractor (CFS throttling, OOM/exit velocity, HPA/PDB headroom, probes/Ingress/EndpointSlice, scrubbed streaming log error rate & `p50`/`p95`/`p99` latency) |
| `kaiscore/pkg/graph/{builder.go,graph_test.go}` | New | Thread-safe Top-Down & Bottom-Up `BlastRadiusGraph` preserving 0-endpoint Services and broken/missing references |
| `kaiscore/pkg/health/{runner.go,analyzers_workload.go,analyzers_network.go,analyzers_cluster.go,upgrade.go,correlator.go,health_test.go}` | New | All 13 RBAC/API-isolated Tier-1 analyzers (including `tls_cert_expiry`, stdlib `helm_gitops`, and `k8s_upgrade_readiness`) + bounded worker pool (`concurrency: 4`) + `IncidentCorrelator` |
| `kaiscore/pkg/orchestrator/{orchestrator.go,router_tier0.go,views.go,orchestrator_test.go}` | New | Centralized Action Bus, shared `WorkspaceState`, Tier 0 fast-path, Tier 1 System-1 dispatch, Tier 2 escalation, and typed `ViewSpec` + `[1..4]` `ActionChip` builders |
| `kaiscore/skills/{embed.go,*/SKILL.md}` | New | 5 embedded SRE `SKILL.md` runbooks (`oomkill-triage`, `crashloop-backoff`, `pending-pvc-scheduling`, `k8s-upgrade-preflight`, `network-policy-blackhole`) |
| `kaiscore/pkg/agent/{decision.go,models.go,tools.go,skills.go,callbacks.go,session_jsonl.go,runtime.go,agent_test.go}` | New | ONLY package importing `google.golang.org/adk/v2` & `google.golang.org/genai`: `gemini-decision-1` Decisions API + offline fallback, ADK `llmagent`/`runner.Runner`, 3-provider `model.LLM` adapters + fallback, `BeforeModel`/`BeforeTool`/`AfterTool` callbacks, `JSONLSessionService`, and 3-provider mock-HTTP contract suite |
| `kaiscore/cmd/kais-cli/{main.go,root.go,format.go,cli_test.go}` | New | Standalone headless Cobra CLI (`health`, `upgrade-check`, `perf`, `diagnose`, `ask`, `models --check`, `undo`) with `table`/`json`/`md` renderers |
| `Makefile` | Modify | Wire `make build-cli` to compile `kaiscore/cmd/kais-cli` into `bin/kais-cli` and assert `<35 MB` binary budget |
| `docs/FEATURE-MAP.md` | Modify | Document shipped Phase 1 `kaiscore` packages and `kais-cli` commands with commit stamp |
| `evals/eval-config.json` & `evals/manifest.json` | Modify | Add Phase 1 regression checks (embedded `SKILL.md` runbooks, `kais-cli` command presence, firewall compliance) and refresh SHA-256 lock |

---

## 3. Micro-Stepped Execution Groups

### Execution Group 1: Extended `pkg/engine` Domain Contracts & Interfaces (TDD)
- [x] **Step 1.1 (Red)**: Write unit tests in `kaiscore/pkg/engine/contracts_test.go` covering `ResourceDoc`, `GVR`, `ViewSpec` validation, `WorkspaceState` view stack push/pop, `Action` validation, and `AppPerformanceReport`/`HealthReport` invariants. Verify tests fail.
- [x] **Step 1.2 (Green)**: Implement `kaiscore/pkg/engine/contracts.go` with pure-domain structs and interfaces (`ClusterReader`, `DecisionRouter`, `DeepAgent`) using zero external SDK imports. Verify `cd kaiscore && go test -race ./pkg/engine/...` passes.
- [x] **Step 1.3 (Refactor)**: Ensure `firewall_test.go` stays green with `0` forbidden imports and run `make verify`.

### Execution Group 2: `pkg/redact` (`SafeProjection` + 50-Vector Suite) & `pkg/policy` (`PolicyGate` + `Undo`) (TDD)
- [x] **Step 2.1 (Red)**: Write table-driven tests in `kaiscore/pkg/redact/redact_test.go` covering `SafeProjection` (Secret/Pod/ConfigMap/managedFields/last-applied stripping) and all 50 adversarial leak vectors (JWT, PEM, AWS/GCP/GitHub/Slack, Basic-Auth URLs, base64 Secrets, DSNs, bearer headers, custom regexes, high-entropy strings, Helm secrets). Write tests in `kaiscore/pkg/policy/policy_test.go` covering `observe` hard-block, `--readonly` override, `propose` `DryRunAll`, `audit.jsonl` persistence, and `Undo` rollback. Verify tests fail.
- [x] **Step 2.2 (Green)**: Implement `kaiscore/pkg/redact/{project.go,scrub.go}` and `kaiscore/pkg/policy/{gate.go,audit.go}`. Verify all 50 vectors leak zero raw secrets and all policy tests pass with `-race`.
- [x] **Step 2.3 (Refactor)**: Benchmark regex compilation (compile once at init/constructor), confirm zero allocations on clean fast-paths, and run `make verify`.

### Execution Group 3: Isolated `pkg/k8s` (`DirectReader`, LRU `InformerReader`, `DiscoveryRegistry`, `MetricsRing`) (TDD)
- [x] **Step 3.1 (Deps & OSV)**: Validate `k8s.io/client-go v0.37.3`, `k8s.io/api v0.37.3`, and `k8s.io/apimachinery v0.37.3` via OSV vulnerability scan before adding to `kaiscore/go.mod`.
- [x] **Step 3.2 (Red)**: Write offline tests in `kaiscore/pkg/k8s/k8s_test.go` using `kubernetes/fake` and `dynamic/fake` for `DirectReader` pagination (`Limit: 500`) + `FieldSelector`, `InformerReader` LRU namespace eviction (`maxNamespaces: 2` test fixture) + `managedFields` strip + 500ms `HasSynced` fallback, `DiscoveryRegistry.PreferredGVR` fallback chains, `CanI` 5m TTL cache, and context-scoped `MetricsRing` reset. Verify tests fail.
- [x] **Step 3.3 (Green)**: Implement `kaiscore/pkg/k8s/{client.go,direct.go,informer.go,discovery.go,metrics.go}` implementing `engine.ClusterReader`. Verify tests pass with `-race`.
- [x] **Step 3.4 (Refactor)**: Run `firewall_test.go` verifying Rule 2 (`k8s.io/*` strictly confined to `pkg/k8s`) and run `make verify`.

### Execution Group 4: `pkg/signals` (K8s-Native Deep Perf) & `pkg/graph` (`BlastRadiusGraph`) (TDD)
- [x] **Step 4.1 (Red)**: Write tests in `kaiscore/pkg/signals/signals_test.go` verifying CFS throttling percentage computation, 24h OOM/exit-code velocity, HPA/PDB headroom and saturation, readiness/liveness probe and Ingress/EndpointSlice health, streaming log 5xx error rate and `p50`/`p95`/`p99` latency extraction with mandatory `redact.ScrubText`, and graceful partial-source degradation. Write tests in `kaiscore/pkg/graph/graph_test.go` verifying Top-Down and Bottom-Up traversal preserving 0-endpoint Services, 0-pod workloads, and missing Secret edges. Verify tests fail.
- [x] **Step 4.2 (Green)**: Implement `kaiscore/pkg/signals/{collector.go,cfs.go,logs.go}` and `kaiscore/pkg/graph/builder.go` consuming only `engine.ClusterReader` and `pkg/redact`. Verify tests pass with `-race`.
- [x] **Step 4.3 (Refactor)**: Ensure deterministic sorting of graph nodes/edges and log anomaly clusters for stable JSON/table output; run `make verify`.

### Execution Group 5: `pkg/health` (13 RBAC/API-Isolated Analyzers + `IncidentCorrelator`) (TDD)
- [x] **Step 5.1 (Red)**: Write comprehensive table-driven tests in `kaiscore/pkg/health/health_test.go` covering all 13 analyzers (`pod_crash_oom`, `scheduling_storage`, `node_conditions`, `workload_rollout`, `networking_policy` incl. static default-deny `NetworkPolicy` check, `autoscaling_pdb`, `quota_limits`, `tls_cert_expiry` without reading `tls.key`, `event_storm`, stdlib `helm_gitops` without leaking values, `security_posture`, `control_plane_ns`, `k8s_upgrade_readiness`), RBAC `403`/missing-API `skipped` isolation, bounded concurrency (`4`), and `IncidentCorrelator` `0-100` scoring. Verify tests fail.
- [x] **Step 5.2 (Green)**: Implement `kaiscore/pkg/health/{runner.go,analyzers_workload.go,analyzers_network.go,analyzers_cluster.go,upgrade.go,correlator.go}`. Verify tests pass with `-race`.
- [x] **Step 5.3 (Refactor)**: Verify zero `k8s.io/*` imports in `pkg/health` via `firewall_test.go` and run `make verify`.

### Execution Group 6: Centralized `pkg/orchestrator` & Encapsulated `pkg/agent` (`gemini-decision-1` S1 + `ADK-Go v2` S2 + 5 `SKILL.md`) (TDD)
- [x] **Step 6.1 (Deps & OSV)**: Validate `google.golang.org/adk/v2 v2.8.0` and `google.golang.org/genai v1.79.1` via OSV vulnerability scan before adding to `kaiscore/go.mod`.
- [x] **Step 6.2 (Red)**:
  - Write tests in `kaiscore/pkg/orchestrator/orchestrator_test.go` covering Tier-0 local fast-path (`<5ms`, 0 AI calls), Tier-1 System-1 view/tool/chip routing (`ViewPerformanceCanvas` on `"analyze checkout-api performance"`), Tier-2 escalation threshold, `WorkspaceState` view stack, and `observe` write blocking.
  - Write tests in `kaiscore/pkg/agent/agent_test.go` covering: (a) `gemini-decision-1` Decisions API mock HTTP request/response (zero output tokens, Binary/Choice/Score parsing) + offline/airgapped fallback to local Ollama (`gemma-4-26b-a4b-it`) or Tier-0; (b) 5 embedded `SKILL.md` discovery via `skilltoolset`; (c) `BeforeModel` `Ctrl-V` payload capture & unredacted secret block, `BeforeTool` `observe` block, `AfterTool` `redact.ScrubText` + audit append; (d) `JSONLSessionService` redacted round-trip; (e) 3-provider mock-HTTP contract suite (`gemini` with `gemini-4-neon`/`gemini-4-hydrogen`, `anthropic` with `claude-opus-5-5`, and `openai-compat` with `gemma-4-26b-a4b-it`) covering streaming deltas, tool calls, tool errors, and `fallbackProfile` switching on HTTP 429/529.
- [x] **Step 6.3 (Green)**: Implement `kaiscore/skills/{embed.go,*/SKILL.md}`, `kaiscore/pkg/orchestrator/{orchestrator.go,router_tier0.go,views.go}`, and `kaiscore/pkg/agent/{decision.go,models.go,tools.go,skills.go,callbacks.go,session_jsonl.go,runtime.go}`. Verify all tests pass with `-race`.
- [x] **Step 6.4 (Refactor)**: Verify Rule 3 (`google.golang.org/adk` & `google.golang.org/genai` strictly confined to `kaiscore/pkg/agent/**`) via `firewall_test.go` and run `make verify`.

### Execution Group 7: Standalone Headless `kais-cli`, Binary Size Check, Docs & Evals (TDD)
- [x] **Step 7.1 (Deps & OSV)**: Validate `github.com/spf13/cobra v1.10.2` via OSV vulnerability scan before adding to `kaiscore/go.mod`.
- [x] **Step 7.2 (Red)**: Write CLI behavioral tests in `kaiscore/cmd/kais-cli/cli_test.go` exercising `health`, `upgrade-check`, `perf`, `diagnose`, `ask`, `models --check`, and `undo` across `table`, `json`, and `md` formats, plus `--readonly` and `--airgapped` flag propagation. Verify tests fail.
- [x] **Step 7.3 (Green)**: Implement `kaiscore/cmd/kais-cli/{main.go,root.go,format.go}` wired cleanly to `pkg/config`, `pkg/k8s`, `pkg/orchestrator`, and `pkg/agent`. Update `Makefile` `build-cli` target to build `bin/kais-cli` and verify binary size `< 35 MB`.
- [x] **Step 7.4 (Refactor)**: Clean up CLI flag binding and table/markdown formatters, confirm zero `cobra` imports inside `kaiscore/pkg/**` via `firewall_test.go`, and run `make verify`.
- [x] **Step 7.5 (Docs, Evals & Audit)**:
  - Update `docs/FEATURE-MAP.md` (Section 3: shipped Milestone 002 packages and `kais-cli` subcommands).
  - Add Phase 1 eval checks to `evals/eval-config.json` and refresh `evals/manifest.json` SHA-256 lock.
  - Write adversarial review artifact `docs/reviews/2026-12-01-phase1-kaiscore-engine-cli-review.md`.
  - Run `make verify && make eval && make audit && make check-bands && make build-cli` and stamp `status: shipped` + `shipped: <sha>` upon completion.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| `helm.sh/helm/v3` bloats `kais-cli` past 35 MB and imports containerd/docker CVEs | High | Decode `helm.sh/release.v1` Secrets directly with Go stdlib `base64`/`gzip`/`json`, reading only status/chart/manifest API headers and discarding values |
| Transitive CVEs in `k8s.io/client-go` or `google.golang.org/adk/v2` dependencies | High | Run OSV Scanner before committing `go.mod` updates and pin patched minor/patch versions cleanly |
| `ADK-Go v2` API surface differences across `model/gemini`, `anthropic`, and `openai-compat` | Medium | Confine ADK strictly to `kaiscore/pkg/agent/` (Rule 3) and validate all 3 providers with recorded `httptest.Server` contract tests |
| `gemini-decision-1` preprod/API unavailability in local dev or CI | Medium | Abstract behind `engine.DecisionRouter` with tested mock-HTTP Decisions tests plus automatic fallback to local Ollama or deterministic Tier-0 rules |
| Non-deterministic race conditions in parallel analyzers or LRU informer cache | High | Run every execution group with `go test -race ./...` and use explicit mutex guards + bounded worker pools (`concurrency: 4`) |
| Accidental secret leakage via logs, Helm secrets, TLS keys, or ADK session files | High | Enforce `SafeProjection` default, 50-vector adversarial leak test suite, `BeforeModel`/`AfterTool` callbacks, and strict `JSONLSessionService` redaction |

---

## 5. Proof of Correctness & Harness

- [x] **Command**: `make verify && make eval && make audit && make check-bands` all exit code `0`.
- [x] **Firewall**: `cd kaiscore && go test -race -v ./pkg/engine -run TestArchitecturalFirewall` passes Rules 1, 2, and 3 across all Phase 1 packages.
- [x] **Redaction**: 50-vector adversarial leak test suite passes with `0` leaked secret substrings.
- [x] **Analyzers & Signals**: All 13 analyzers (incl. `k8s_upgrade_readiness`), `BlastRadiusGraph`, `IncidentCorrelator`, and `pkg/signals` deep perf tests pass with `-race`.
- [x] **Orchestrator & ADK Multi-Provider**: Tier 0/1/2 routing tests, `gemini-decision-1` Decisions mock tests, offline fallback tests, `SKILL.md` loader tests, and 3-provider ADK mock-HTTP tests pass with `-race`.
- [x] **Binary Budget**: `make build-cli` succeeds and `bin/kais-cli` is `< 35 MB` with zero `k9s`/`tview`/`tcell`/`charmbracelet` imports.
- [x] **Zero Anti-Shortcuts**: Zero `TODO:`, `FIXME:`, skipped tests, or unapproved placeholder stubs in `kaiscore/`.
