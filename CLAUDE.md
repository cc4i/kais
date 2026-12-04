# Anthropic Claude Code Directives (`CLAUDE.md`) — `kais`

Thin Claude Code adapter deferring to [`AGENTS.md`](AGENTS.md) (single rulebook).

## Claude Code Harness Notes

- PreToolUse enforcement runs via `.claude/settings.json` -> `.sdlc/scripts/agent_guard.py` (`.sdlc/guard.json`).
- Shared skills live under `.agents/skills/` (`intent-capture`, `spec-architect`, `plan-author`, `secure-api-design`, `adversarial-review`, `tdd`, `verifier-loop`, `pr-review`, `drift-report`).
- Read-only verification agent definition: `.agents/agents/verifier.md`.
- Follow all workflow, firewall, security, and verification mandates defined in `AGENTS.md`.
