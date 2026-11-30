# OpenAI Codex Directives (`CODEX.md`) — `kais`

Project: **kais** (`github.com/cc4i/kais` / `github.com/cc4i/kais/kaiscore`)  
Stack: **Go**

## 🎯 Workflow & Guardrails

1. **Artifact Chain & Hard Pause**: Require approved dated YAML artifacts (`docs/intent/`, `docs/specs/`, `docs/plans/`) verified by `scripts/check_docs_chain.py` before modifying Go code in `kaiscore/`, `cmd/`, `internal/`, or `pkg/`.
2. **Behavioral TDD**: Write failing Go tests at public seams first; keep `go test -race ./...` green.
3. **3-Rule Firewall**: Keep `kaiscore` free of `k9s`/TUI imports, isolate `k8s.io/*` to `kaiscore/pkg/{k8s,remote}`, and isolate `google.golang.org/adk/...` + `genai` to `kaiscore/pkg/agent/**`.
4. **Verification & Surface Map**: Run `make verify && make eval` before completion; keep `docs/INDEX.md` and `docs/FEATURE-MAP.md` current; log post-mortems in `docs/references/lessons.md`.
5. **Reference Isolation**: Treat `reference/k9s/` as read-only and never commit it.
