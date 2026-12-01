---
slug: llm-only-nl-local-kubectx
kind: intent
status: accepted
---

# Intent: Clean LLM-Only Natural Language Pipeline & Local-Only `kubectx` Switching (v3.2)

**Author**: @cc4i / Antigravity  
**Date**: 2026-12-01  
**Status**: Accepted  
**Target Milestone**: v0.1-foundation (Milestone 002b / Phase 1.5 — Pre-TUI Hardening)

---

## 1. Problem Statement

- **Current State**: During live testing of Milestone 002 (`./bin/kais-cli ask "list all nodes"`), the CLI emitted a `Cluster Health & Diagnostics` report instead of listing cluster nodes. Two root causes produced this behavior:
  1. `kaiscore/pkg/orchestrator/handleNaturalLanguage` routed natural-language queries through a local regex/keyword fallback (`DeterministicRoute` + `extractTargetWorkload`) and silently fell back to `default: run_health_scan` whenever no keyword matched or no AI profile was configured.
  2. `kaiscore/pkg/agent` exposed only 4 coarse tools (`get_cluster_health`, `get_workload_perf`, `get_blast_radius`, `propose_resource_patch`), lacked general resource listing/inspection/log/upgrade/context tools (`list_resources`, `get_resource`, `get_pod_logs`, `run_upgrade_check`, `list_kube_contexts`, `switch_kube_context`), did not serialize ADK `FunctionDeclarations` on the slim Anthropic and OpenAI-compat/Ollama HTTP adapters, and did not return tool-generated structured `ViewSpec` tables back to the CLI/TUI.
  3. Switching Kubernetes contexts was only possible via the startup `--context` flag, with no Tier-0 `:ctx` / `kais-cli ctx` command or conversational `switch_kube_context` tool constrained to pre-configured local kubeconfig contexts.
- **User Pain / Friction**:
  - Natural-language queries without a configured LLM silently produce misleading health scans instead of failing fast with actionable configuration guidance.
  - Even with an LLM configured (cloud or local Ollama), natural-language requests like `"list all nodes"` or `"switch to prod-gke and list all nodes"` cannot execute structured Kubernetes queries or render resource-aware columns (`NAME / STATUS / ROLES / VERSION`).
  - Maintaining heuristic regex NLP (`DeterministicRoute`, `extractTargetWorkload`) duplicates and distorts LLM intent parsing and violates clean architectural separation between deterministic Tier-0 commands and AI-interpreted natural language.
- **Impact & Urgency**: Must be resolved before Milestone 003 (Bubble Tea TUI, `cmd/kais-tui`) because both CLI and TUI share `pkg/orchestrator` and `pkg/agent` as their single execution core.

---

## 2. Proposed Outcome

- **Strict Two-Track Input Separation**:
  - **Track A — Clear Commands & Shortcuts (Tier 0, `0 ms`, zero AI)**: Explicit CLI subcommands (`health`, `upgrade-check`, `perf`, `diagnose`, `undo`, `ctx`) and `k9s` shortcuts (`:ctx`, `:po`, `:no`, `:deploy`, `:svc`) execute deterministically with zero LLM calls and resource-aware table columns (`Node`, `Pod`, `Deployment`, `Service`, and generic fallback).
  - **Track B — Natural Language (`ask` / chat) -> LLM Only (Zero Regex NLP)**:
    - Delete `DeterministicRoute`, `extractTargetWorkload`, and the silent `default: run_health_scan` fallback completely.
    - Fail fast with a typed `*orchestrator.AINotConfiguredError` whenever no System 2 AI model is configured (instructing the user to configure `~/.config/kais/kais.yaml` with a cloud key or local Ollama `gemma-4-26b-a4b-it`, or use Tier-0 commands).
    - Keep System 1 (`gemini-decision-1`) as an optional fast zero-output-token prefill router that returns `agent.ErrDecisionUnavailable` when offline/unconfigured so execution proceeds directly to System 2 without regex heuristics.
    - Make System 2 (`ADK-Go v2` `llmagent`) the sole natural-language interpreter with native JSON tool calling across all 3 providers (`gemini`, `anthropic`, and `openai-compat`/Ollama) and a complete structured Kubernetes toolset that captures typed `ViewSpec` outputs (`CapturedView`) alongside the LLM narrative.
- **Local-Only `kubectx` Switching (Tier 0 + Conversation)**:
  - Introduce `engine.ContextManager` backed by `k8s.KubeContextManager`, strictly allowlisting contexts already defined in the local kubeconfig (`~/.kube/config` or `--kubeconfig`).
  - Support both Tier-0 (`kais-cli ctx [name]` / `:ctx [name]`) and conversational (`list_kube_contexts` / `switch_kube_context`) switching.
  - Reject unknown context names with the list of valid pre-configured local contexts; forbid arbitrary URLs, tokens, or ad-hoc cluster creation from conversation; never expose kubeconfig credentials or certificates to the LLM.
  - On every context switch, close the previous `ClusterReader`, swap the live `ClusterReader`, re-bind `PolicyGate.EffectiveMode(newContext)` immediately (for example switching from `dev` to `prod` immediately enforces `observe` mode), and clear `ActiveResource`.
- **SDLC Guard Hardening**:
  - Strengthen `.githooks/pre-commit` so staging Go production code under `kaiscore/` without an `approved` or `in-progress` plan (or while any `draft` plan exists) fails at commit time as well as in `scripts/agent_guard.py`.

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Kubernetes SREs and platform engineers using `kais-cli` (Phase 1) and the upcoming `kais-tui` (Phase 2), including airgapped environments running local Ollama (`gemma-4-26b-a4b-it`).
- **Affected Systems / Services**:
  - `kaiscore/pkg/engine/` (`contracts.go`, `tables.go`, `tables_test.go`)
  - `kaiscore/pkg/k8s/` (`context.go`, `context_test.go`)
  - `kaiscore/pkg/agent/` (`decision.go`, `models.go`, `tools.go`, `callbacks.go`, `runtime.go`, `agent_test.go`)
  - `kaiscore/pkg/orchestrator/` (`router_tier0.go`, `orchestrator.go`, `views.go`, `orchestrator_test.go`)
  - `kaiscore/cmd/kais-cli/` (`main.go`, `root.go`, `format.go`, `cli_test.go`)
  - `.githooks/pre-commit`, `docs/FEATURE-MAP.md`, `docs/references/lessons.md`, `evals/eval-config.json`, `evals/manifest.json`
- **Third-Party Dependencies**: Zero new Go module dependencies. Reuses existing OSV-verified `k8s.io/client-go v0.37.3`, `google.golang.org/adk/v2 v2.8.0`, `google.golang.org/genai v1.79.1`, and `github.com/spf13/cobra v1.10.2`.

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - Local kubeconfig allowlist only: zero credentials, client keys, certificates, or bearer tokens exposed via `list_kube_contexts` or tool outputs.
  - Dynamic `PolicyGate` re-evaluation on every context switch: switching to an `observe` context blocks mutations immediately in both `BeforeToolCallback` and tool handlers.
  - `SafeProjection` and `BeforeModel` / `AfterTool` secret scrubbing remain mandatory on every LLM call and tool response.
  - `--airgapped` blocks all non-local AI endpoints while allowing local Ollama (`http://127.0.0.1:11434/v1`) for `kais-cli ask`.
- **Architectural Firewalls & Binary Budget**:
  - All 3 `depguard` + AST firewall rules remain green (zero `k9s`/`tview`/`tcell`/`charmbracelet` in `kaiscore/**`; `k8s.io/*` only in `pkg/k8s`; `adk/v2` & `genai` only in `pkg/agent`; zero `cobra` in `kaiscore/pkg/**`).
  - Removing `pkg/agent -> pkg/orchestrator` dependency eliminates the reverse edge previously needed only for `DeterministicRoute`.
  - `bin/kais-cli` remains strictly under `35 MB` (no umbrella `kubernetes`/`discovery`/`dynamicinformer` or heavy provider SDK imports).
- **Quality & Coverage**:
  - All 8 pure-Go packages (`engine`, `config`, `redact`, `policy`, `signals`, `graph`, `health`, `orchestrator`) and `cmd/kais-cli` remain `>= 80.0%` statement coverage under `go test -count=1 -race -cover ./...`.
- **Out of Scope**:
  - Creating or mutating `~/.kube/config` files on disk (`ctx` switching is session-scoped in memory; `kubectl config use-context` remains the user's explicit kubeconfig editor).
  - Arbitrary cluster URL/token onboarding from chat prompts.
  - Interactive Bubble Tea TUI rendering (`cmd/kais-tui`, Milestone 003).
  - Any edits to `reference/k9s/`.

---

## 5. Open Questions & Assumptions

1. **Assumption — Session-Scoped Context Switching**: Switching kube context via `:ctx <name>` or `switch_kube_context` updates the active in-memory `ClusterReader`, `WorkspaceState.ClusterContext`, and `WorkspaceState.PolicyMode` for the current session/invocation without mutating the user's `~/.kube/config` file on disk.
2. **Assumption — `kais-cli ask` With `--airgapped`**: `--airgapped` initializes System 2 whenever a local AI profile (for example Ollama `http://127.0.0.1:11434/v1`) is configured in `kais.yaml`, and rejects non-local endpoints at config load / runtime init.
3. **Assumption — Zero Regex Fallback**: Removing `DeterministicRoute` intentionally changes unconfigured `kais-cli ask` from returning a synthetic health table to returning a clear `*orchestrator.AINotConfiguredError`. Deterministic CLI commands (`health`, `upgrade-check`, `perf`, `diagnose`, `ctx`, `undo`) continue working offline with zero AI configuration.

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Approved by @cc4i on 2026-12-01 ("LGTM, follow this start to fix before move into next milestone" / "reverse, and Fix SDLC chain, and then continiue the task")
- **Ready for Stage 2 (Design)**: `docs/specs/2026-12-01-llm-only-nl-local-kubectx-design.md`
