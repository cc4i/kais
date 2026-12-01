# Lessons

Post-mortems and empirical measurements worth preserving across sessions.

Root agent directives (`AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `DSH.md`, `CODEX.md`) stay concise and navigable. Route knowledge to the container that fits its lifecycle:

| Knowledge Kind | Where It Belongs |
|---|---|
| Must always hold, mechanically decidable | Blocking `PreToolUse` hook (`scripts/agent_guard.py`) or CI gate |
| Recurring judgment or domain invariant | Skill under `.gemini/skills/` + `.agents/skills/` paired with a regression test |
| Historical post-mortems, failure forensics, and measured timings | This file (`docs/references/lessons.md`) |

Order entries newest first. Add new post-mortems at the top with date, root cause, reproduction, and the permanent guard/test added.

---

## 2026-12-01 — Eliminating 79 MB of Go Binary Bloat in `kais-cli` (105 MB -> 25.7 MB)

**2026-12-01.** First `make build-cli` compile of `kaiscore/cmd/kais-cli` produced a 105.3 MB binary, tripping the `<35 MB` budget by 3x.

- **Root cause:** Four transitive imports linked massive unused init trees: `k8s.io/client-go/kubernetes` + `discovery` + `dynamicinformer` pulled `kubernetes/scheme` and `kube-openapi`/`gnostic-models` (~35–40 MB), while ADK's `anthropicmodel` and `openaimodel` wrappers pulled `anthropic-sdk-go` + `aws-sdk-go-v2` + `azure-sdk-go` (+19 MB) and `openai-go` (+27 MB).
- **Why tests missed it:** Unit tests ran per-package without measuring final linked executable size.
- **Permanent guard:** Replaced umbrella `kubernetes`/`discovery`/`dynamicinformer` imports in `kaiscore/pkg/k8s` with `dynamic` + `tools/cache` + `rest.HTTPClientFor` JSON calls, implemented slim pure-Go `model.LLM` adapters for Anthropic and OpenAI-compat alongside ADK `model/gemini`, and enforced `CLI_MAX_MB ?= 35` directly inside `Makefile`'s `build-cli` target (`26,929,858` bytes / `25.7 MB`).

---

## Template Entry

**YYYY-MM-DD.** One-sentence summary of what failed and why it escaped earlier checks.

- **Root cause:** Concrete mechanism (library default, race condition, env mismatch).
- **Why tests missed it:** Explain the gap between test doubles and real behavior.
- **Permanent guard:** Link to the regression test, hook rule, or CI gate that prevents recurrence.
