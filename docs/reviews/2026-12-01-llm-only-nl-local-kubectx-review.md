# Adversarial Review: Milestone 002b / Phase 1.5 — LLM-Only Natural Language Pipeline & Local-Only `kubectx` Switching

**Branch**: `feat/002b-llm-only-nl-local-kubectx`  
**Implementation Commit**: `3948d64`  
**Linked Spec**: [`docs/specs/2026-12-01-llm-only-nl-local-kubectx-design.md`](../specs/2026-12-01-llm-only-nl-local-kubectx-design.md)  
**Linked Plan**: [`docs/plans/2026-12-01-llm-only-nl-local-kubectx-phase-1.md`](../plans/2026-12-01-llm-only-nl-local-kubectx-phase-1.md)  
**Pre-Build Validation**: [`spec R1`](2026-12-01-llm-only-nl-local-kubectx-spec-validation.md), [`spec R2`](2026-12-01-llm-only-nl-local-kubectx-spec-validation-r2.md), [`plan R1`](2026-12-01-llm-only-nl-local-kubectx-plan-validation.md), [`plan R2`](2026-12-01-llm-only-nl-local-kubectx-plan-validation-r2.md)  
**Date**: 2026-12-01  
**Verdict**: **PASS (0 Blockers, 0 Important, 2 Nits)**

---

## 1. Empirical Verification Summary

| Gate / Check | Observed Result | Status |
| :--- | :--- | :--- |
| `cd kaiscore && go test -count=1 -race -cover ./...` | 11/11 testable packages pass with zero races; 8 pure-Go packages + CLI `>= 80%` (`orchestrator` 94.4%, `redact` 93.4%, `cmd/kais-cli` 93.3%, `engine` 88.9%, `graph` 87.9%, `health` 87.6%, `config` 84.7%, `signals` 84.2%, `policy` 83.0%); `agent` 74.7%, `k8s` 53.6% (outside the pure-Go coverage contract) | PASS |
| Zero regex NLP | `DeterministicRoute`, `extractTargetWorkload`, and the `run_health_scan` fallback are absent from `kaiscore/` (grep + eval `eval-phase1-5-no-regex-nlp`) | PASS |
| Fail fast without AI | `ask` and `diagnose --deep` return `AINotConfiguredError` with zero profiles or System-1-only config; no health report is emitted (`TestNaturalLanguageFailsFastWithoutAI`, `TestCLIAskFailsFastWithoutSystem2Profile`, built-binary smoke run) | PASS |
| 3-provider tool calling | Anthropic and OpenAI-compat/Ollama requests carry lowercase JSON-schema `tools` (including `properties:{}` for parameterless tools), paired `tool_use`/`tool_result` and assistant `tool_calls` -> `role:tool` with synthesized non-`adk-` IDs; Gemini tool call captures a health view | PASS |
| Local-only `kubectx` | `KubeContextManager` lists name + cluster alias only (no server URL, token, or cert data), rejects empty/unknown/URL names with the allowed list, builds before swapping, keeps the old reader on failure, and never falls back to in-cluster config on switch; built binary `ctx` listed the real local kubeconfig contexts | PASS |
| Policy re-binding | `dev-gke (propose) -> switch_kube_context(prod-gke) -> list_resources -> propose_resource_patch` returns the prod Nodes view, `ActivePolicy=observe`, a `tool-denied` audit record, and zero dry-run/apply calls on prod; observe-started runtimes never declare `propose_resource_patch`; cross-context `undo` fails closed | PASS |
| Redaction | Sensitive keys, typed slices, structs, `FunctionCall.Args`, `FunctionResponse.Response`, `CapturedView`, session JSONL, and outbound payload contain zero planted secrets; payload keeps unescaped `<REDACTED>` | PASS |
| Concurrency & step limit | Parallel tool calls in one response run serialized under `-race`; `MaxLLMCalls` exhaustion returns the captured view or a step-limit notice instead of an error | PASS |
| Firewall | Rules 1–3, CLI boundary, lean non-test `pkg/k8s` imports, and zero `pkg/agent -> pkg/orchestrator` imports (`TestArchitecturalFirewallOnKaiscoreSource`, `TestFirewallRejectsProhibitedImports`) | PASS |
| Binary budget | `make build-cli` -> `bin/kais-cli` 27,167,426 bytes (~25.9 MB) under the 35 MB ceiling; `kaiscore/go.mod` unchanged (zero new dependencies) | PASS |
| Pre-commit active-plan guard | Hermetic temporary-repo test: `draft` -> reject, all `shipped` -> reject, `in-progress` -> pass, `approved` -> pass | PASS |
| SDLC governance | `make verify`, `make eval` (11/11 evals, SHA-256 lock valid, 3/3 planted mutants caught), `make audit`, `make check-bands` exit 0 | PASS |

---

## 2. Findings by Severity Ladder (`REVIEW.md`)

- **Blocker**: None.
- **Important**: None.
- **Nit**: `golangci-lint` is not installed on the local PATH, so `make lint` skipped it locally; the offline AST firewall enforces the import rules and CI runs `.golangci.yml`.
- **Nit**: `pkg/agent` (74.7%) and `pkg/k8s` (53.6%) sit below 80%; both are outside the pure-Go coverage contract, and every new security path added in this milestone (context allowlist, policy re-binding, redaction, wire format) has a dedicated test.
