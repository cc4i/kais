# Anthropic Claude Code Directives (`CLAUDE.md`) — `kais`

Project: **kais** (`github.com/cc4i/kais` / `github.com/cc4i/kais/kaiscore`)  
Stack: **Go**

---

## 🎯 Primary Directives

1. Follow dated YAML artifacts (`docs/intent/` ➔ `docs/specs/` ➔ `docs/plans/`) and respect the hard pause enforced by `.claude/settings.json` -> `scripts/agent_guard.py` (`sdlc-guard.json`) while any plan sits at `status: draft`.
2. Branch off `main` (`git checkout -b feat/your-slug`); never commit/push directly to `main`; merge PRs with `gh pr merge --merge`.
3. Follow behavioral TDD (`.gemini/skills/tdd/SKILL.md`: `Red -> Green -> Refactor`); never weaken failing test assertions.
4. Enforce the 3-rule `depguard` firewall (zero `k9s`/TUI in `kaiscore`; `k8s.io/*` only in `pkg/{k8s,remote}`; `adk/v2` + `genai` only in `pkg/agent`).
5. Preserve `SafeProjection` allowlist redaction and `observe` read-only default.
6. Run `make verify && make eval` and invoke the read-only verifier (`.claude/agents/verifier.md`) before PR creation; log post-mortems in `docs/references/lessons.md`.

## ⚡ Slash Commands (`.claude/commands/`)

- `/grill-me`: Requirements interview into `docs/intent/`
- `/new-intent`: Scaffold dated YAML intent from `docs/templates/intent.template.md`
- `/spec-architect`: Convert intent into Gherkin spec in `docs/specs/`
- `/verify`: Execute `make verify`
- `/review-pr`: Audit branch diff against `REVIEW.md`
