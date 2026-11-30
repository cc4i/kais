# DeepSeek Harness Directives (`DSH.md`) — `kais`

Project: **kais** (`github.com/cc4i/kais` / `github.com/cc4i/kais/kaiscore`)  
Stack: **Go**

## 🎯 Primary Directives

1. Follow `docs/intent/` ➔ `docs/specs/` ➔ `docs/plans/` before modifying `kaiscore/`, `cmd/`, `internal/`, or `pkg/`.
2. Work on a feature branch (`feat/NNN-slug`); never commit directly to `main`.
3. Enforce strict TDD (`Red -> Green -> Refactor`) and run `make verify && make eval` before completion.
4. Respect the 3-rule `depguard` firewall (zero `k9s`/TUI in `kaiscore`, `k8s.io/*` only in `pkg/{k8s,remote}`, `adk/v2` + `genai` only in `pkg/agent`).
5. Never touch `reference/k9s/` (read-only upstream reference).

## ⚡ Native Skills

- `.agents/skills/`: `intent-capture`, `spec-architect`, `secure-api-design`, `adversarial-review`, `verifier-loop`.
