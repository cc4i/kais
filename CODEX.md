# OpenAI Codex Directives (`CODEX.md`) — `kais`

Project: **kais** (`github.com/cc4i/kais` / `github.com/cc4i/kais/kaiscore`)  
Stack: **Go**

## 🎯 Workflow & Guardrails

1. **Artifact Chain First**: Require approved `docs/intent/`, `docs/specs/`, and `docs/plans/` before modifying Go code in `kaiscore/`, `cmd/`, `internal/`, or `pkg/`.
2. **Strict TDD**: Write failing Go tests first; implement minimum code; keep `go test -race ./...` green.
3. **3-Rule Firewall**: Keep `kaiscore` free of `k9s`/TUI imports, isolate `k8s.io/*` to `kaiscore/pkg/{k8s,remote}`, and isolate `google.golang.org/adk/...` + `genai` to `kaiscore/pkg/agent/**`.
4. **Verification**: Run `make verify && make eval` before completion. Zero `TODO:` / `FIXME:` stubs.
5. **Reference Isolation**: Treat `reference/k9s/` as read-only and never commit it.
