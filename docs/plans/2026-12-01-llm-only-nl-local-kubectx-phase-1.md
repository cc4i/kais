---
slug: llm-only-nl-local-kubectx
kind: plan
status: shipped
shipped: 3948d64
parent: docs/specs/2026-12-01-llm-only-nl-local-kubectx-design.md
---

# Plan: Clean LLM-Only Natural Language Pipeline & Local-Only `kubectx` Switching (v3.2)

**Linked Spec**: [`docs/specs/2026-12-01-llm-only-nl-local-kubectx-design.md`](../specs/2026-12-01-llm-only-nl-local-kubectx-design.md)  
**Author**: Architect Agent  
**Date**: 2026-12-01  
**Status**: Shipped (`3948d64`)

---

## 1. Scope & Strategy

- **Objective**: Replace heuristic natural-language regex routing (`DeterministicRoute`, `extractTargetWorkload`, silent `default: run_health_scan`) with a clean LLM-only System 2 ADK-Go v2 pipeline across all 3 providers (`gemini`, `anthropic`, `openai-compat`/Ollama), move shared `ViewSpec` builders and resource-aware table formatting into `pkg/engine`, introduce a single-owner atomic `ContextManager` shared by `Orchestrator`, `agent.Runtime`, and `kais-cli` with dynamic `PolicyGate` re-binding and fail-closed cross-context `undo`, close slice/struct/key/tool-arg/`CapturedView` redaction gaps, and harden `.githooks/pre-commit`, `firewall_test.go`, and `evals/`.
- **Strategy**: Vertical-slice behavioral TDD (`.agents/skills/tdd/SKILL.md`: `Red -> Green -> Refactor`) across 5 dependency-ordered execution groups on branch `feat/002b-llm-only-nl-local-kubectx`. Groups 1–4 run targeted Go `-race -cover` + `go vet` inner loops (avoiding premature `check_feature_map.py` and `cmd/kais-cli` failures); Group 5 updates `docs/FEATURE-MAP.md`, `.githooks/pre-commit`, and `evals/`, writes the review artifact, runs full `make verify && make eval && make audit && make check-bands && make build-cli`, and uses a clean 2-commit ship sequence so `.githooks/pre-commit`, `check_docs_chain.py`, and `docs/INDEX.md` stay green at every commit. Zero new Go module dependencies; binary budget `< 35 MB`; zero edits to `reference/k9s/`.
- **Pre-Implementation Activation Gate (Hard Pause)**: Do NOT modify any Go file or script until human approval promotes `docs/specs/2026-12-01-llm-only-nl-local-kubectx-design.md` to `status: approved`, flips this plan to `status: in-progress`, updates `docs/plans/00-ROADMAP.md` (`IN_CONSTRUCTION`), and regenerates `docs/INDEX.md` via `make docs-index`.
- **Estimated Execution Groups**: 5 sequential execution groups.

---

## 2. File Change Map

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `kaiscore/pkg/engine/contracts.go` | Modify | Export `ErrDecisionUnavailable`; add `ContextInfo`, single-owner `ContextManager` (`CurrentContext`, `CurrentReader`, `Current`, `ListContexts`, `SwitchContext`, `Close`), and `CapturedView`/`ActiveContext`/`ActivePolicy` on `DeepAnalysisResult` |
| `kaiscore/pkg/engine/{tables.go,views.go,tables_test.go}` | New | Add expanded `IsClusterScopedGVR`, resource-aware `FormatResourceTable` (`Node`, `Pod`, `Deployment`, `Service`, generic), shared `Format{Health,Perf,Graph,LogAnomaly,Contexts}View` builders, and unit tests |
| `kaiscore/pkg/engine/firewall_test.go` | Modify | Extend AST checks with non-test `pkg/k8s/*.go` umbrella-import ban (updating synthetic fixture at `firewall_test.go:190-195` + adding non-test reject & `*_test.go` allow cases in Group 1) and `pkg/agent -> pkg/orchestrator` ban (in Group 2) |
| `kaiscore/pkg/policy/{gate.go,policy_test.go}` | Modify | Add fail-closed `UndoForContext` (rejecting empty/mismatched context even on `dryRunOnly`, enforcing active-context `CheckMutation`) while keeping legacy `Undo` calling shared helper against `orig.Context`; add unit tests |
| `kaiscore/pkg/k8s/{client.go,direct.go,informer.go,context.go,context_test.go}` | New / Modify | Export `ErrNoLocalContexts`; implement atomic allowlist-only `KubeContextManager` (via `clientcmd`, zero `InClusterConfig` fallback on switch, `.Cluster` alias only, eager `initialContext` validation, self-switch no-op, idempotent `Close`) and `StaticContextManager`; add `httpClient` on `DirectReader` via `newDirectReaderFromRESTConfig` in `client.go` (preserving `NewDirectReader` 3-arg signature) and wire `DirectReader.Close()` + `InformerReader.Close()` |
| `kaiscore/pkg/agent/decision.go` | Modify | Alias `ErrDecisionUnavailable = engine.ErrDecisionUnavailable`; remove `pkg/orchestrator` import and `DeterministicRoute` calls; align `isLocalURL` with `netip` private/loopback rules; fix `Mode()` and `selectChips()`; propagate `ctx.Err()` |
| `kaiscore/pkg/agent/models.go` | Modify | Enforce local-only `"ollama"` key and non-local API key validation; serialize ADK `FunctionDeclarations` (including empty-struct `{"type":"object","properties":{}}`) into Anthropic `tools` and OpenAI-compat/Ollama `tools`, coalesce assistant text + `tool_calls`, synthesize non-`"adk-"` call IDs & pair stripped IDs, accept empty `""` zero-arg JSON, error on malformed JSON |
| `kaiscore/pkg/agent/{session_jsonl.go,callbacks.go}` | Modify | Recursive `scrubValue`/`scrubMapInPlace` with `redact.IsSensitiveKey`, typed slices, and structs; scrub `FunctionCall.Args`/`FunctionResponse.Response`; `SetEscapeHTML(false)` in `BeforeModelCallback`; centralized `scrubViewSpec`; fail-closed `BeforeToolCallback` when `gate == nil`; live context read; `tool-denied`/`tool-error` (`Approved: false`) in `AfterToolCallback` |
| `kaiscore/pkg/agent/{tools.go,runtime.go,agent_test.go}` | Modify | Wire single-owner `ContextManager`, per-turn `runMu` + intra-turn `toolMu`, 10 bounded ADK tools (`propose_resource_patch` dry-run `RequireConfirmation: false`, registered only when `gate != nil && initialMode != PolicyObserve`), `adkagent.ErrLLMCallsLimitExceeded` trap, primary+fallback `--airgapped` check, updated instruction, and full unit/wire/multi-turn/parallel `-race` tests |
| `kaiscore/pkg/orchestrator/{router_tier0.go,orchestrator.go,orchestrator_test.go}` | Modify | Delete `DeterministicRoute`, `defaultChipsForQuery`, `extractTargetWorkload`, `containsAny`, `resourceDocsToTable`; export `AINotConfiguredError`; add atomic `ContextManager` delegation, `:ctx`, `UndoForContext`, cluster-scoped tables, `diagnose --deep` fail-fast + sync, and LLM-only `handleNaturalLanguage` |
| `kaiscore/pkg/orchestrator/views.go` | Delete | Replaced by shared `pkg/engine/views.go` (eliminates duplication and `unparam` lint warnings) |
| `kaiscore/cmd/kais-cli/{main.go,root.go,format.go,cli_test.go}` | Modify | Wire `contextManagerFactory` strictly in `main.go` (preserving `cli_test.go` hermeticity and `ErrNoLocalContexts` in-cluster fallback only when `--kubeconfig`/`--context` empty), add `ctx [name]` subcommand (subtitle notice so JSON stays pure), gate S1 on `ProviderGeminiDecision`, enable local Ollama under `ask --airgapped`, fail fast when unconfigured, render `[tier | routerMode]`, `ViewLogAnomaly`, `ViewTopologyGraph`, and Markdown `DiffPreview` |
| `.githooks/pre-commit` | Modify | Enforce active YAML plan (`zero draft`, `>= 1 approved|in-progress`) via Python stdlib leading front-matter parser (checking staged plan contents + unstaged fallback) across `^(kaiscore|cmd|internal|pkg|scripts)/|^(README\.md|AGENTS\.md)$` (`--diff-filter=ACMRD`) |
| `evals/{run_evals.py,eval-config.json,manifest.json}` | Modify | Add `must_not_contain` + non-test `*.go` directory expansion to `eval_directive`, add `ctx` + `no-regex-nlp` evals, add planted-mutant entry in `manifest.json` verified by `scripts/validate_eval_graders.py`, refresh SHA-256 lock via `scripts/audit_eval_integrity.py --update-manifest` |
| `docs/{FEATURE-MAP.md,INDEX.md,plans/00-ROADMAP.md,references/lessons.md,reviews/2026-12-01-llm-only-nl-local-kubectx-review.md}` | Modify / New | Update surface map, index, roadmap, post-mortem lessons, and final adversarial review artifact |

---

## 3. Micro-Stepped Execution Groups

### Execution Group 1: `pkg/engine` Contracts & Shared Views, `pkg/policy` Undo Guard, and `pkg/k8s` Single-Owner `ContextManager` (TDD)
- [x] **Step 1.0 (Activate Plan After Approval)**: Flip parent spec to `status: approved`, flip this plan to `status: in-progress`, update `docs/plans/00-ROADMAP.md` to `IN_CONSTRUCTION`, and run `make docs-index`.
- [x] **Step 1.1 (Red)**:
  - Write unit tests in `kaiscore/pkg/engine/tables_test.go` covering `IsClusterScopedGVR`, `FormatResourceTable` (Node Ready/NotReady+SchedulingDisabled/Unknown/sorted roles/`<none>`, Pod `Terminating`/waiting status/`float64`+`int64` restarts/container denominator, Deployment omitted `replicas=1` vs explicit `replicas=0`, Service default `ClusterIP`/`<none>` ports, empty-title fallback, generic fallback), and shared `Format{Health,Perf,Graph,LogAnomaly,Contexts}View` builders.
  - Add fail-closed `UndoForContext` tests (mismatched context on both `dryRunOnly=true` and `dryRunOnly=false`, empty `activeContext`, empty `orig.Context`, and legacy `Undo` backward compatibility) in `kaiscore/pkg/policy/policy_test.go`.
  - Write unit tests in `kaiscore/pkg/k8s/context_test.go` covering `KubeContextManager` allowlist, `.Cluster` alias only (zero tokens/certs/server URLs), `ErrNoLocalContexts` on empty kubeconfig, eager invalid `initialContext` rejection, lazy `Current()`/`CurrentReader()`, atomic build-then-swap-then-close on `SwitchContext`, empty/whitespace rejection before self-switch, self-switch no-op, failed-build rollback preserving old reader, idempotent `Close()`, `DirectReader.Close()` + `InformerReader.Close()`, and `StaticContextManager`. Verify tests fail.
- [x] **Step 1.2 (Green)**: Update `kaiscore/pkg/engine/contracts.go`, create `kaiscore/pkg/engine/{tables.go,views.go}`, add `UndoForContext` in `kaiscore/pkg/policy/gate.go`, implement `kaiscore/pkg/k8s/context.go`, and wire `httpClient` + `Close()` in `kaiscore/pkg/k8s/{client.go,direct.go,informer.go}`. Verify `cd kaiscore && go test -count=1 -race -cover ./pkg/engine/... ./pkg/policy/... ./pkg/k8s/...` passes with `pkg/engine >= 80%` and `pkg/policy >= 80%`.
- [x] **Step 1.3 (Refactor & Firewall — `pkg/k8s` Lean Rule)**: Add the non-test `pkg/k8s/*.go` umbrella-import ban (`kubernetes`, `discovery`, `dynamic/dynamicinformer`) to `kaiscore/pkg/engine/firewall_test.go`, update synthetic fixture `firewall_test.go:190-195` to an allowed lean import (`k8s.io/client-go/dynamic`), add explicit non-test rejection and `*_test.go` allowance cases, and run `cd kaiscore && go test -count=1 -race ./pkg/engine/... && go vet ./pkg/engine/... ./pkg/policy/... ./pkg/k8s/...`.

### Execution Group 2: `pkg/agent` Wire Parity, Complete Redaction & 10-Tool Single-Owner Runtime (TDD)
- [x] **Step 2.1 (Red)**: Expand `kaiscore/pkg/agent/agent_test.go` to cover:
  - `DecisionRouter.Route` returning `engine.ErrDecisionUnavailable` when airgapped/unreachable, propagating `context.Canceled` untouched, `Mode() == "unavailable"`, and `selectChips` returning `nil`.
  - Anthropic and OpenAI-compat/Ollama request payloads carrying `"tools"` with lowercase JSON schemas, empty-struct `{"type":"object","properties":{}}` on `list_kube_contexts`, coalesced assistant text + `tool_calls`, non-`"adk-"` ID synthesis & pairing across stripped IDs, empty `""` zero-arg acceptance, and explicit error on non-empty malformed JSON args.
  - Sensitive-key (`IsSensitiveKey`), typed-slice (`[]string`, `[]map[string]any`, `[][]string`), struct, `FunctionCall.Args`, `FunctionResponse.Response`, and `CapturedView` redaction across `BeforeModelCallback` (`SetEscapeHTML(false)` so `<REDACTED>` never false-positives), `AfterToolCallback`, `scrubViewSpec`, and `JSONLSessionService`.
  - All 10 tools (`list_kube_contexts`, `switch_kube_context`, `list_resources` 50-row LLM cap + full scrubbed `CapturedView`, `get_resource` `SafeProjection` + 16 KiB UTF-8 cap + cluster-scoped/empty-ns handling, `get_pod_logs` `ViewLogAnomaly` + `tailLines` clamping, `get_workload_perf`, `get_cluster_health`, `get_blast_radius` GVR resolution + cluster-scope clear, `run_upgrade_check`, and `propose_resource_patch` read-only `DryRunAll` preview).
  - Multi-turn `dev-gke (propose) -> switch_kube_context("prod-gke") -> list_resources("nodes") -> propose_resource_patch` (1 tool call per mock turn; verifying `defaultNamespace` reset, `CapturedView` Nodes table, `ActiveContext="prod-gke"`, `ActivePolicy="observe"`, `BeforeToolCallback` `*policy.DeniedError`, `audit.jsonl` `Decision="tool-denied"`/`Approved=false`, zero `DryRunPatch`/`ApplyPatch` calls on `prod-gke`, and per-turn `CapturedView` reset).
  - Parallel tool call `-race` test (multiple `FunctionCall`s in one response) confirming zero data races via `toolMu` + atomic `ContextManager.Current()`.
  - `MaxLLMCalls: 8` exhaustion test confirming `adkagent.ErrLLMCallsLimitExceeded` is trapped cleanly, emitting `StreamDelta{Done:true}` and returning `CapturedView` (or step-limit narrative if empty).
  - Defense-in-depth: `observe`-started runtime never registers `propose_resource_patch`; `PolicyGate == nil` fails closed; `--airgapped` checks both primary and `FallbackProfile` and rejects empty `openai-compat` `BaseURL`; unknown context switch lists allowed local contexts. Verify tests fail.
- [x] **Step 2.2 (Green)**: Update `kaiscore/pkg/agent/{decision.go,models.go,session_jsonl.go,callbacks.go,tools.go,runtime.go}` to satisfy all tests. Verify `cd kaiscore && go test -count=1 -race -cover ./pkg/agent/...` passes cleanly.
- [x] **Step 2.3 (Refactor & Firewall — `pkg/agent` Isolation)**: Add the zero `pkg/agent -> pkg/orchestrator` AST check to `kaiscore/pkg/engine/firewall_test.go` and run `cd kaiscore && go test -count=1 -race ./pkg/engine/... ./pkg/agent/... && go vet ./pkg/agent/...`.

### Execution Group 3: `pkg/orchestrator` LLM-Only NL Pipeline & Tier-0 `:ctx` (TDD)
- [x] **Step 3.1 (Red)**: Rewrite `kaiscore/pkg/orchestrator/orchestrator_test.go` to verify:
  - Tier-0 `:no -n prod` (cluster-scoped Node columns, clean title without empty `()`), `:po -n prod` (Pod columns), `:ctx` (list local contexts, 0 AI calls; non-panicking error when `ContextManager == nil`), `:ctx prod-gke` (switches single-owner `ContextManager`, updates `PolicyMode` to `observe`, resets `Namespace` and `ActiveResource`, rejects unknown context), and cross-context `undo` denial via `UndoForContext`.
  - Fail-fast `*orchestrator.AINotConfiguredError` (with scrubbed query) on both `ActionNaturalLanguage` and `diagnose --deep` when `DeepAgent == nil`.
  - `DecisionRouter` `engine.ErrDecisionUnavailable` falling through cleanly to System 2, while `context.Canceled` aborts immediately.
  - System 1 `MutationIntent` blocking writes under `observe` (and failing closed when `PolicyGate == nil`) before System 2 runs.
  - System 2 `CapturedView`, narrative-only fallback `ViewSpec`, chip merge precedence (`deepRes.SuggestedChips` > `dec.Chips` > `CapturedView.Chips`, valid-only, clamped `<= 4`), safe `RouterMode`, `LastPayload` + `ViewStack` (`PushView`), `diagnose --deep` `RouterMode`/target/error-path sync, and `ContextManager` workspace re-sync even when `Analyze` errors after a context switch. Verify tests fail.
- [x] **Step 3.2 (Green)**: Delete `DeterministicRoute`, `defaultChipsForQuery`, `extractTargetWorkload`, `containsAny`, `resourceDocsToTable` from `router_tier0.go`; delete `kaiscore/pkg/orchestrator/views.go`; update `orchestrator.go` to delegate to atomic `ContextManager.Current()`, `engine.Format*View`, `UndoForContext`, and clean LLM-only `handleNaturalLanguage`. Verify `cd kaiscore && go test -count=1 -race -cover ./pkg/orchestrator/...` passes at `>= 80.0%` coverage.
- [x] **Step 3.3 (Refactor & Package Verification)**: Run `cd kaiscore && go test -count=1 -race ./pkg/... && go vet ./pkg/...` (scoped to `./pkg/...` before Group 4 updates `cmd/kais-cli`).

### Execution Group 4: `cmd/kais-cli` `ctx` Subcommand, Airgapped Local Ollama `ask` & Full View Renderers (TDD)
- [x] **Step 4.1 (Red)**: Update `kaiscore/cmd/kais-cli/cli_test.go` to verify:
  - `kais-cli ctx` (including kubeconfig with unset `current-context`) lists local contexts; `kais-cli ctx prod-gke --format json` outputs pure valid JSON with `"*"` and session-scoped notice in `Subtitle`; unknown context fails clearly without falling back to `InClusterConfig`.
  - `kais-cli ask "list all nodes" --airgapped --format table` and `--format json` against a local mock OpenAI-compat/Ollama server returning `list_resources(resource="nodes", allNamespaces=true)` renders the Nodes table, narrative, and deduplicated `[tier | routerMode]` metadata without mutating JSON `Subtitle`.
  - `kais-cli ask "list all nodes"` with an empty config directory fails fast with `no AI model configured` and does NOT emit a Cluster Health Report; S1-only config also fails fast with `AINotConfiguredError`.
  - `format.go` renders `ViewLogAnomaly`, `ViewTopologyGraph`, and `DiffPreview` in both `table` and `md` formats. Verify tests fail.
- [x] **Step 4.2 (Green)**: Update `kaiscore/cmd/kais-cli/{main.go,root.go,format.go}` (wire `contextManagerFactory: k8s.NewKubeContextManager` only in `main.go`, guard in-cluster fallback strictly on `errors.Is(err, k8s.ErrNoLocalContexts) && kubeconfig == "" && context == ""`, register `ctx [name]` with `MaximumNArgs(1)`, gate S1 on `ProviderGeminiDecision`, pass `needDeep=true` on `ask` even under `--airgapped`, propagate System 2 init errors, complete `format.go` renderers). Verify `cd kaiscore && go test -count=1 -race -cover ./...` passes across ALL 11 packages with `>= 80.0%` in all 8 pure-Go packages and `cmd/kais-cli`.
- [x] **Step 4.3 (Refactor & Binary Budget)**: Run `make format && make build-cli` and verify `bin/kais-cli` stays strictly `< 35 MB` and `make lint` passes cleanly with zero `unparam` or firewall warnings.

### Execution Group 5: SDLC Hook Hardening, Docs, Evals, 2-Commit Ship & Audit
- [x] **Step 5.1 (Pre-Commit Active-Plan Guard + Hermetic Test)**:
  - Update `.githooks/pre-commit` to inspect `git diff --cached --name-only --diff-filter=ACMRD` against `^(kaiscore|cmd|internal|pkg|scripts)/|^(README\.md|AGENTS\.md)$` and parse leading YAML front matter (via Python stdlib reading staged index via `git show :path` with working-tree fallback for unstaged plans) across `docs/plans/*.md`, rejecting whenever any plan is `status: draft` or zero plans are `approved`/`in-progress`.
  - Verify in a hermetic `mktemp -d` git repo seeded on branch `feat/test` with stub dated `docs/{intent,specs,plans}` and stub `Makefile` (`verify:\n\t@true`) covering all 3 cases (`draft` -> reject, all `shipped` -> reject, `in-progress` -> pass), then delete the temp directory.
- [x] **Step 5.2 (Feature Map, Evals & Post-Mortem)**:
  - Update `docs/FEATURE-MAP.md` documenting Milestone 002b (`ContextManager`, `FormatResourceTable`, shared `pkg/engine/views.go`, `UndoForContext`, LLM-only NL pipeline, `kais-cli ctx`, and `.githooks/pre-commit` active-plan guard).
  - Add `must_not_contain` and non-test `*.go` directory expansion to `evals/run_evals.py` (`eval_directive`), add `"ctx"` to `eval-phase1-cli-commands`, add `eval-phase1-5-no-regex-nlp` in `evals/eval-config.json`, add a planted-mutant entry in `evals/manifest.json` verified by `python3 scripts/validate_eval_graders.py`, and refresh SHA-256 locks via `python3 scripts/audit_eval_integrity.py --update-manifest`.
  - Update `docs/references/lessons.md` if any new empirical findings emerge during implementation.
- [x] **Step 5.3 (Commit 1 — Verified Implementation)**:
  - Write adversarial review artifact `docs/reviews/2026-12-01-llm-only-nl-local-kubectx-review.md`.
  - Tick Steps 1.0–5.2 and Step 5.3 while keeping Step 5.4 unticked (`status: in-progress`), run `make docs-index && make verify && make eval && make audit && make check-bands && make build-cli`, and commit all code, Step 1.0 activated spec/roadmap/index, hooks, evals, feature map, and review cleanly (explicit `git add` paths only) -> produces `<commit1-sha>`.
- [x] **Step 5.4 (Commit 2 — Docs-Only Ship Stamp & Black-Hat Gate)**:
  - Tick Step 5.4 and all Section 5 proof boxes, stamp `status: shipped` and `shipped: <commit1-sha>` in this plan, update `docs/plans/00-ROADMAP.md` (`COMPLETED` + `<commit1-sha>`), run `make docs-index && make verify && make eval && make audit`, commit docs-only stamp, and execute the 2-Stage Black-Hat Critic Gate (`black-hat-goldfish` -> `black-hat-judge`) with `DISCREPANCY_COUNT: 0` and `CRITIC_VERDICT: APPROVED`.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| Switching context mid-conversation leaves stale `PolicyMode` or stale `ClusterReader` or causes TOCTOU across parallel tool calls | High | Make `engine.ContextManager` the single mutex-guarded owner with atomic `Current() (string, ClusterReader, error)` plus `sessionContext.toolMu` intra-turn serialization; re-sync `WorkspaceState` even when `Analyze` errors |
| Cross-context `undo` applies a `dev-gke` rollback onto a live `prod-gke` cluster | High | Add fail-closed `PolicyGate.UndoForContext` verifying non-empty `activeContext == orig.Context` (even on `dryRunOnly`) and enforcing `CheckMutation(activeContext, "undo")` |
| Prompt injection escalates from `prod-gke` (`observe`) to `dev-gke` (`propose`) mid-turn | High | Never register `propose_resource_patch` when `gate == nil` or initial context is `PolicyObserve`; fail closed in `BeforeToolCallback` when `gate == nil`; enforce live-context `BeforeToolCallback` + `ProposePatch` when starting in `propose` mode |
| Typed slices, structs, sensitive keys, `FunctionCall.Args`, `CapturedView`, or HTML-escaped `<REDACTED>` break redaction | High | Upgrade `scrubValue`/`scrubMapInPlace` with `IsSensitiveKey` + slice/struct recursion, scrub tool args/responses + `CapturedView` (`scrubViewSpec`), and serialize `BeforeModelCallback` with `SetEscapeHTML(false)` |
| OpenAI-compat/Ollama wire mismatch or ADK `"adk-"` ID stripping breaks multi-step tool chains | High | Serialize lowercase JSON schemas (incl. empty-struct `properties:{}`), coalesce assistant text + `tool_calls`, synthesize/pair non-`"adk-"` call IDs, accept empty `""` zero-arg JSON, validate malformed JSON, and verify with multi-turn mock server |
| `KubeContextManager` inflates `bin/kais-cli` past 35 MB | High | Import only `k8s.io/client-go/tools/clientcmd` (already linked by `kaiscore/pkg/k8s/client.go:18`); enforce non-test umbrella-import AST rule and `CLI_MAX_MB=35` via `make build-cli` |
| Pre-commit active-plan check deadlocks the final ship-stamp commit | Medium | Split shipping into Commit 1 (code/hooks/evals while `in-progress`) and Commit 2 (docs-only `status: shipped` + `make docs-index`) |

---

## 5. Proof of Correctness & Harness

- [x] **Command**: `make verify && make eval && make audit && make check-bands && make build-cli` all exit code `0`.
- [x] **Coverage**: `cd kaiscore && go test -count=1 -race -cover ./...` passes across all packages with `>= 80.0%` in all 8 pure-Go packages and `cmd/kais-cli`.
- [x] **Firewall**: `TestArchitecturalFirewallOnKaiscoreSource` enforces Rules 1–3, CLI boundary, zero `pkg/agent -> pkg/orchestrator`, and zero non-test `pkg/k8s` umbrella imports.
- [x] **Binary Budget**: `bin/kais-cli` builds strictly `< 35 MB`.
- [x] **Zero Regex NLP & Local-Only `kubectx`**: `DeterministicRoute` and `extractTargetWorkload` are absent; `kais-cli ask "list all nodes"` fails fast without AI config and renders a real Nodes table against a local mock Ollama server; `switch_kube_context` / `:ctx` allowlist local contexts only and fail closed on cross-context `undo`.
- [x] **Pre-Commit Guard**: Hermetic seeded `mktemp -d` test confirms `.githooks/pre-commit` rejects staged code under `draft` / zero-active-plan states and allows under `in-progress`.
- [x] **Zero Anti-Shortcuts**: Zero `TODO:`, `FIXME:`, or weakened tests.
