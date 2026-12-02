# `kais` Feature & Governance Surface Map

**Verified against `bee4425` (2026-12-02).**

Authoritative inventory of `kais` user-facing and developer-facing surfaces. `scripts/check_feature_map.py` enforces that branches modifying triggered paths in `sdlc-surface.json` update this map or supply a `Feature-map: none - <reason>` git commit trailer.

---

## 1. Developer Lifecycle & Build Commands (`Makefile`)

| Command | Action |
| :--- | :--- |
| `make init` / `make install-hooks` | Initialize workspace folders and configure `.githooks` as `core.hooksPath` |
| `make verify` | Run `scripts/verify.sh` (docs chain, `docs/INDEX.md`, directive check, feature map, shell/Python syntax, Go format/vet/lint/test, hard-fail `TODO:`/`FIXME:` gate) |
| `make test` / `make lint` / `make format` | Run Go `-race` tests, `go vet` + `golangci-lint` (3-rule `depguard`), and `gofmt -s -w` |
| `make build-cli` / `make build` | Build standalone `<35 MB` `bin/kais-cli` (`kaiscore/` with `GOWORK=off`) and full `bin/kais` TUI binary (`./cmd/kais-tui`) |
| `make cover` | Run Go `-race` test coverage across both `kaiscore/` (`GOWORK=off`) and the root module (`./cmd/kais-tui`, `./internal/tui`) |
| `make eval` | Run `evals/run_evals.py` + Tier 3 SHA-256 dataset lock (`audit_eval_integrity.py`) + mutant grader validation (`validate_eval_graders.py`) |
| `make audit` | Run `check-artifacts.sh`, `check_agents_md.py`, and `check_feature_map.py` |
| `make docs-index` | Regenerate `docs/INDEX.md` from YAML front matter |
| `make new-intent TITLE="..."` | Scaffold dated YAML intent `docs/intent/YYYY-MM-DD-<slug>-intent.md` |
| `make check-bands` | Validate Stage 6 operational control bands (`bands.yaml`) |
| `make release VERSION=vX.Y.Z` | Cut annotated semantic release tag after full `verify.sh` |

## 2. AI-Native SDLC Enforcement Gates & Hooks

- **Dual-Harness PreToolUse Guard**: `scripts/agent_guard.py` + `sdlc-guard.json` wired into `.claude/settings.json` (Claude Code) and `.gemini/hooks.json` (Antigravity). Enforces explicit staging, hard pause while any YAML plan is `status: draft`, active-plan requirement for code edits, branch-first commits/pushes, merge-commit preservation (`gh pr merge --merge`), and screenshot containment.
- **Git Hooks**: `.githooks/pre-commit` (branch guard, artifact chain, active-plan hard pause on staged code — zero `draft` plans and `>= 1` `approved`/`in-progress` plan parsed from leading YAML front matter, `scripts/check_docs_chain.py`, `make verify`) and `.githooks/pre-push` (`make eval`).
- **Tier 1 Docs & Directive Gates**: `scripts/check_docs_chain.py`, `scripts/generate_docs_index.py` -> `docs/INDEX.md`, `scripts/check_agents_md.py`, `docs/references/lessons.md`, `docs/references/operational-recipes.md`, `.gitignore` `.claude/*` split, CI home-path leak gate in `.github/workflows/artifact-integrity.yml`, and hard-fail `TODO:`/`FIXME:` stub check in `scripts/verify.sh`.
- **Tier 2 Surface Gate**: `scripts/check_feature_map.py` + `sdlc-surface.json` -> `docs/FEATURE-MAP.md`.
- **Tier 3 Eval Integrity**: `evals/manifest.json` + `scripts/audit_eval_integrity.py` + `scripts/validate_eval_graders.py` integrated into `evals/run_evals.py` (13 checks covering templates, directives, chain, docs hygiene, `kaiscore/`, `internal/tui/`, and `cmd/kais-tui/` boundaries; 3 planted-fault mutants).
- **Agents & Skills**: `.claude/agents/verifier.md`, `.gemini/agents/{product-owner,architect,engineer,auditor}.md`, and 6 skills mirrored across `.gemini/skills/` and `.agents/skills/` (`intent-capture`, `spec-architect`, `secure-api-design`, `verifier-loop`, `adversarial-review`, `tdd`).

## 3. `kaiscore` Engine & Headless CLI

- **Shipped (Milestone 001 / Phase 0)**:
  - `docs/adr/001-kaiscore-architecture.md`: Locked v3.0 ADR (Centralized System-1/System-2 Orchestrator, `gemini-decision-1` Decisions API, Bubble Tea Path D + typed `ViewSpec`, K8s-native `pkg/signals`, encapsulated `ADK-Go v2`, 3-rule `depguard`).
  - `go.work`, `kaiscore/go.mod`, `.golangci.yml`, `kaiscore/.golangci.yml`: Standalone zero-TUI Go `1.26` module with 3-rule `depguard` firewall.
  - `kaiscore/pkg/engine`: Pure-domain types (`PolicyMode`, `RedactionMode`, `RoutingTier`, `ViewKind`, `ActionChip`, `ResourceRef`, `ModelProfile`) + offline `go/parser` AST firewall test (`firewall_test.go`, `100%` statement coverage).
  - `kaiscore/pkg/config`: Embedded Draft-07 JSON Schema (`schema/kais.v1alpha1.json`), `Load(opts)`, `gemini-decision`/System 1 & System 2 profile reference checks, `--readonly` override, `--airgapped` host validator, and read-only `k9s` fallback discovery.
- **Shipped (Milestone 002 / Phase 1)**:
  - `kaiscore/pkg/engine`: Extended pure-domain contracts (`GVR`, `ResourceDoc`, `ClusterReader`, `AppPerformanceReport`, `HealthReport`, `BlastRadiusView`, `ViewSpec`, `WorkspaceState`, `Action`, `DecisionRouter`, `DeepAgent`) plus CLI `cobra` boundary enforcement in `firewall_test.go`.
  - `kaiscore/pkg/redact` & `kaiscore/pkg/policy`: Default `SafeProjection` allowlist, 50-vector adversarial secret/log scrubbing suite, 3-tier `PolicyGate` (`observe` default, `--readonly` hard-block, `propose` Server-Side `DryRunAll`), `audit.jsonl`, and `Undo` rollback.
  - `kaiscore/pkg/k8s`: Lean `k8s.io/*`-isolated `ClusterReader` (`DirectReader` with `Limit: 500` + `FieldSelector` pushdown, LRU `InformerReader` over `tools/cache` with `managedFields` stripping, REST `DiscoveryRegistry`, 5m `CanI` cache, context-scoped `MetricsRing`).
  - `kaiscore/pkg/signals` & `kaiscore/pkg/graph`: Zero-setup K8s-native deep performance extractor (CFS throttling, OOM velocity, HPA/PDB headroom, probe/EndpointSlice health, scrubbed streaming log 5xx & `p50`/`p95`/`p99` latency) and thread-safe Top-Down/Bottom-Up `BlastRadiusGraph` preserving 0-endpoint Services and missing references.
  - `kaiscore/pkg/health`: 13 RBAC/API-isolated deterministic analyzers (`concurrency: 4`, 0 LLM tokens, `tls_cert_expiry` without reading `tls.key`, stdlib `helm_gitops`, `k8s_upgrade_readiness`) plus `IncidentCorrelator` (`0-100` score).
  - `kaiscore/pkg/orchestrator`, `kaiscore/skills/`, `kaiscore/pkg/agent`: Centralized Action Bus + `WorkspaceState` (Tier 0/1/2), 5 embedded `SKILL.md` runbooks (`skilltoolset`), `gemini-decision-1` Decisions API router with offline fallback, encapsulated `ADK-Go v2` System 2 (`gemini-4-neon`, `gemini-4-hydrogen`, `claude-opus-5-5`, local `gemma-4-26b-a4b-it`) with `BeforeModel`/`BeforeTool`/`AfterTool` callbacks, `JSONLSessionService`, and 3-provider mock-HTTP CI contract suite.
  - `kaiscore/cmd/kais-cli`: Standalone `<35 MB` (`~25.7 MB`) headless CLI (`health`, `upgrade-check`, `perf`, `diagnose`, `ask`, `models --check`, `undo`) supporting `table`, `json`, and `md` output formats.
- **Shipped (Milestone 002b / Phase 1.5 — LLM-Only Natural Language & Local-Only `kubectx`)**:
  - `kaiscore/pkg/engine`: `ErrDecisionUnavailable`, single-owner `ContextManager` (`Current`, `CurrentContext`, `CurrentReader`, `ListContexts`, `SwitchContext`, `Close`), `ContextInfo` (name + cluster alias only), `DeepAnalysisResult.CapturedView`/`ActiveContext`/`ActivePolicy`, resource-aware `FormatResourceTable` (`Node`, `Pod`, `Deployment`, `Service`, generic) + `IsClusterScopedGVR`, and shared `Format{Health,Perf,Graph,LogAnomaly,Contexts}View` builders; `firewall_test.go` adds lean non-test `pkg/k8s` imports and zero `pkg/agent -> pkg/orchestrator` rules.
  - `kaiscore/pkg/k8s`: Allowlist-only `KubeContextManager` (local kubeconfig snapshot, atomic build-then-swap-then-close, zero `InClusterConfig` fallback on switch, `ErrNoLocalContexts`) and hermetic `StaticContextManager`; `DirectReader`/`InformerReader` `Close()` release idle HTTP connections.
  - `kaiscore/pkg/policy`: Fail-closed `UndoForContext` rejecting empty or cross-context rollbacks.
  - `kaiscore/pkg/agent`: System 1 returns `ErrDecisionUnavailable` (no heuristics); System 2 is the sole natural-language interpreter with 10 bounded tools (`list_kube_contexts`, `switch_kube_context`, `list_resources`, `get_resource`, `get_pod_logs`, `get_workload_perf`, `get_cluster_health`, `get_blast_radius`, `run_upgrade_check`, observe-gated dry-run `propose_resource_patch`), 3-provider tool-schema/`tool_calls` wire parity, intra-turn tool serialization, live-context `BeforeToolCallback` policy, `tool-denied` audit records, `ErrLLMCallsLimitExceeded` trap, and sensitive-key/typed-slice/struct/tool-arg/`CapturedView` redaction.
  - `kaiscore/pkg/orchestrator`: `DeterministicRoute`/`extractTargetWorkload` removed; natural language fails fast with `AINotConfiguredError` when no System 2 profile exists; Tier-0 `:ctx [name]`, cluster-scoped resource tables, context-aware `undo`, and workspace context/policy re-sync after every System 2 turn.
  - `kaiscore/cmd/kais-cli`: `ctx [name]` subcommand (session-scoped, local kubeconfig only), `ask` runs System 2 under `--airgapped` with local Ollama, in-cluster fallback only on `ErrNoLocalContexts` without `--kubeconfig`/`--context`, `[tier | routerMode]` metadata, and `LogAnomaly`/`TopologyGraph`/`DiffPreview` renderers.
- **Shipped (Milestone 003 / Phase 2 Pure-Go TUI Backend Extensions)**:
  - `.golangci.yml` & `kaiscore/.golangci.yml`: Extended Rule 1 (`kaiscore_isolation`) with `charm.land`; added exact full-prefix `tui_boundary` (`**/internal/tui/**.go` banning `k8s.io/*`, `adk`, `genai`, `github.com/derailed`, `kaiscore/pkg/k8s`, `kaiscore/pkg/agent`) and `cmd_boundary` (`**/cmd/**.go`).
  - `kaiscore/pkg/engine`: `DecisionResult.OutboundPayload`, 50-entry FIFO `WorkspaceState.ViewStack` eviction inside `PushView`, `-n <ns>` chips in `FormatPerfView`/`FormatGraphView`, and `charm.land` firewall test checks.
  - `kaiscore/pkg/redact`: Added `case map[string]string:` in `(*Scrubber).scrubValue` and `doc.Labels` scrubbing when `doc.Raw` omits `metadata.labels`.
  - `kaiscore/pkg/agent`: Exported `ErrMissingAPIKey` (naming `profile.APIKeyEnv` or provider default), monotonic `turnGen`/`activeTurnGen` + `agentCtx.Err()` guards in `CallbackGuard` (`ResetTurn()`, `(*Runtime).ResetOutboundPayload()`), and `DecisionRouter` S1 outbound wire capture (`SetEscapeHTML(false)`, cleared on entry, preserved across 5xx/timeout/early returns).
  - `kaiscore/pkg/signals`: Resolved per-pod `p.Ref.Namespace` + `firstContainerName(p)` in `AnalyzeWorkload` and replaced `bufio.Scanner` `64 KiB` limit in `logs.go` to handle `> 1 MiB` lines cleanly.
  - `kaiscore/pkg/orchestrator`: Normalized initial `deps.Namespace`, `:ns -`/`all`, `-A`, `-c <container>`, `--bottom-up`, `SetActiveResource`/`SetNamespace`, deep-copied `Workspace()` with S1 fallback preservation, full `syncContext()` reset, turn-scoped S1/S2 `LastPayload` isolation (`inFlightTurnID`/`startedCtx`), strict per-verb target resolver (`name | kind/name | kind/ns/name`, `ActiveResource.Namespace` restricted inheritance, resolved namespace on `perf`/`diagnose`/`topo`), and Tier-0 `ns`/`logs` (`TailLines: 200`, deterministic sort, trailing-200 `<= 32 KiB` cap)/`describe`/`yaml` (`SafeProjection`-only `<= 64 KiB` cap)/`topo --bottom-up`.

## 4. Generative Terminal UI Shell (Bubble Tea Path D)

- **Shipped (Milestone 003 / Phase 2 — Root Module `github.com/cc4i/kais` + `go.work`)**:
  - `cmd/kais-tui` (`bin/kais`): Cobra CLI (`-n/--namespace`, `--context`, `--kubeconfig`, `--config`, `--readonly`, `--airgapped`, `--view`), testable `tuiDeps` DI seam, `cfg.Fallback.SkinsDir -> K9sSkinsDir` wiring, graceful Tier-0 degradation when System 2 is unconfigured or returns `agent.ErrMissingAPIKey` (persistent `StartupNotice` naming profile and env var), unset `current-context` overriding `--view` -> `:ctx`, `k8s.ErrNoLocalContexts` in-cluster fallback only without `--kubeconfig`/`--context`, fail-fast validation before `AltScreen`, and `defer cleanup()` closing `ContextManager` on `Ctrl-C`, `q`, or errors.
  - `internal/tui`: Narrow `Dispatcher` interface and root `internal/`+`cmd/` AST firewall (`firewall_test.go`), Bubble Tea v2 `Model` (`AltScreen: true`), symmetric dual-lane async coordination (`aiStreaming` cancelling active `tier0Cancel`, non-blocking/channel-close `aiClosedMsg` fallback, `Tier0Timeout` direct `tea.Cmd`, `Ctrl-C` cancelling active lanes without quitting, overlapping-dispatch guard, `q` cleanup), zero-collision `k9s`/Copilot keymap (`?` Help, `:` Command, `/` live filter + active-resource sync, FIFO-50 in-memory `ViewHistory` `Esc` pop, `[1..4]` `ActionChip` routing across Tier-0 and AI lanes, per-context `SessionID` rotation), all 5 nil-safe scrollable `ViewSpec` renderers (`DynamicTableView` with 3 explicit sub-modes, `PerformanceCanvasView`, `TopologyGraphView`, `LogAnomalyView`, `DiffConfirmationView`), `Ctrl-V` `OverlayPayload` (`<= 128 KiB` UTF-8 cap + post-`json.Indent` `SanitizeMultiline`), cached static Glamour v2 `WithStandardStyle("dark")` + `StripNonSGR` (OSC 8 removal, banning `WithAutoStyle`/`WithEnvironmentConfig`), `SanitizeMultiline`/`SanitizeInline`/`TruncateUTF8Bytes`, read-only `os.DirFS` `LoadTheme` (`(64<<10)+1` cap, non-fallthrough `default.yaml`), and SSH `tea.PasteMsg` safety (`64 KiB` composer / `4 KiB` inputs). `reference/k9s/` remains untouched and gitignored.
