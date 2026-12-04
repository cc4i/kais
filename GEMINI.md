# Google Gemini / Antigravity Directives (`GEMINI.md`) — `kais`

Thin Gemini / Antigravity adapter deferring to [`AGENTS.md`](AGENTS.md) (single rulebook).

## Gemini Harness Notes

- PreToolUse enforcement runs via `.sdlc/scripts/agent_guard.py` (`.sdlc/guard.json`) and `.githooks/pre-commit`.
- Shared skills live under `.agents/skills/` (`intent-capture`, `spec-architect`, `plan-author`, `secure-api-design`, `adversarial-review`, `tdd`, `verifier-loop`, `pr-review`, `drift-report`) and agent definitions under `.agents/agents/` (including read-only `.agents/agents/verifier.md`).
- Architectural firewalls (`kaiscore` isolation, `k8s.io/*` boundary, `adk`/`genai` encapsulation via `depguard`), `SafeProjection` allowlist redaction, `observe` read-only default mode, and the `make verify` / `make eval` verification contract are defined authoritatively in `AGENTS.md`.
