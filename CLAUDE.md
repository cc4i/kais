# Anthropic Claude Code Directives (`CLAUDE.md`) — `kais`

Project: **kais** (`github.com/cc4i/kais` / `github.com/cc4i/kais/kaiscore`)  
Stack: **Go**

---

## 🎯 Primary Directives

1. Follow `docs/intent/` ➔ `docs/specs/` ➔ `docs/plans/` before editing Go source under `kaiscore/`, `cmd/`, `internal/`, or `pkg/`.
2. Branch off `main` (`git checkout -b feat/NNN-slug`); never commit directly to `main`.
3. Strict TDD (`Red -> Green -> Refactor`); never weaken failing test assertions.
4. Enforce the 3-rule `depguard` firewall (zero `k9s`/TUI in `kaiscore`; `k8s.io/*` only in `pkg/{k8s,remote}`; `adk/v2` + `genai` only in `pkg/agent`).
5. Preserve `SafeProjection` allowlist redaction and `observe` read-only default.
6. Run `make verify && make eval` before finishing any task.

## ⚡ Slash Commands (`.claude/commands/`)

- `/grill-me`: Requirements interview into `docs/intent/NNN-*.md`
- `/new-intent`: Scaffold new intent from `docs/templates/intent.template.md`
- `/spec-architect`: Convert intent into Gherkin `docs/specs/NNN-*.md`
- `/verify`: Execute `make verify`
- `/review-pr`: Audit branch diff against `REVIEW.md`
