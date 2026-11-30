# DeepSeek Harness Directives (`DSH.md`) — `kais`

Project: **kais** (`github.com/cc4i/kais` / `github.com/cc4i/kais/kaiscore`)  
Stack: **Go**

## 🎯 Primary Directives

1. Follow dated YAML artifacts (`docs/intent/` ➔ `docs/specs/` ➔ `docs/plans/`) and respect the hard pause while plans sit at `status: draft`.
2. Work on a feature branch (`feat/your-slug`); never commit directly to `main`; preserve merge commits (`gh pr merge --merge`).
3. Enforce behavioral TDD (`.agents/skills/tdd/SKILL.md`) and run `make verify && make eval` before completion.
4. Respect the 3-rule `depguard` firewall (zero `k9s`/TUI in `kaiscore`, `k8s.io/*` only in `pkg/{k8s,remote}`, `adk/v2` + `genai` only in `pkg/agent`).
5. Keep `docs/INDEX.md`, `docs/FEATURE-MAP.md`, and `docs/references/lessons.md` current; never touch `reference/k9s/`.

## ⚡ Native Skills

- `.agents/skills/`: `intent-capture`, `spec-architect`, `secure-api-design`, `adversarial-review`, `verifier-loop`, `tdd`.
