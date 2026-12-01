# `kais` Feature & Governance Surface Map

**Verified against `6999b74` (2026-12-01).**

Authoritative inventory of `kais` user-facing and developer-facing surfaces. `scripts/check_feature_map.py` enforces that branches modifying triggered paths in `sdlc-surface.json` update this map or supply a `Feature-map: none - <reason>` git commit trailer.

---

## 1. Developer Lifecycle & Build Commands (`Makefile`)

| Command | Action |
| :--- | :--- |
| `make init` / `make install-hooks` | Initialize workspace folders and configure `.githooks` as `core.hooksPath` |
| `make verify` | Run `scripts/verify.sh` (docs chain, `docs/INDEX.md`, directive check, feature map, shell/Python syntax, Go format/vet/lint/test, anti-shortcut scan) |
| `make test` / `make lint` / `make format` | Run Go `-race` tests, `go vet` + `golangci-lint` (3-rule `depguard`), and `gofmt -s -w` |
| `make build-cli` / `make build` | Build standalone `<35 MB` `bin/kais-cli` (`kaiscore/`) with size gate and full `kais` TUI binary (Phase 2+) |
| `make eval` | Run `evals/run_evals.py` + Tier 3 SHA-256 dataset lock (`audit_eval_integrity.py`) + mutant grader validation (`validate_eval_graders.py`) |
| `make audit` | Run `check-artifacts.sh`, `check_agents_md.py`, and `check_feature_map.py` |
| `make docs-index` | Regenerate `docs/INDEX.md` from YAML front matter |
| `make new-intent TITLE="..."` | Scaffold dated YAML intent `docs/intent/YYYY-MM-DD-<slug>-intent.md` |
| `make check-bands` | Validate Stage 6 operational control bands (`bands.yaml`) |
| `make release VERSION=vX.Y.Z` | Cut annotated semantic release tag after full `verify.sh` |

## 2. AI-Native SDLC Enforcement Gates & Hooks

- **Dual-Harness PreToolUse Guard**: `scripts/agent_guard.py` + `sdlc-guard.json` wired into `.claude/settings.json` (Claude Code) and `.gemini/hooks.json` (Antigravity). Enforces explicit staging, hard pause while any YAML plan is `status: draft`, active-plan requirement for code edits, branch-first commits/pushes, merge-commit preservation (`gh pr merge --merge`), and screenshot containment.
- **Git Hooks**: `.githooks/pre-commit` (branch guard, artifact chain, `scripts/check_docs_chain.py`, `make verify`) and `.githooks/pre-push` (`make eval`).
- **Tier 1 Docs & Directive Gates**: `scripts/check_docs_chain.py`, `scripts/generate_docs_index.py` -> `docs/INDEX.md`, `scripts/check_agents_md.py`, `docs/references/lessons.md`, `docs/references/operational-recipes.md`, `.gitignore` `.claude/*` split, and CI home-path leak gate in `.github/workflows/artifact-integrity.yml`.
- **Tier 2 Surface Gate**: `scripts/check_feature_map.py` + `sdlc-surface.json` -> `docs/FEATURE-MAP.md`.
- **Tier 3 Eval Integrity**: `evals/manifest.json` + `scripts/audit_eval_integrity.py` + `scripts/validate_eval_graders.py` integrated into `evals/run_evals.py`.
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

## 4. Generative Terminal UI Shell (Bubble Tea Path D)

- Locked to clean-sheet Bubble Tea (`cmd/kais-tui`, Milestone 003 / Phase 2) with `k9s`-compatible keybindings and typed `ViewSpec` rendering (`DynamicTableView`, `PerformanceCanvasView`, `TopologyGraphView`, `LogAnomalyView`, `DiffConfirmationView`); `reference/k9s/` stays untouched as read-only UX reference.
