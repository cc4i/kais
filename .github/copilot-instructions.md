# GitHub Copilot Instructions (`.github/copilot-instructions.md`) — `kais`

Follow the `kais` AI-Native SDLC workflow:
1. Check `docs/intent/`, `docs/specs/`, and `docs/plans/` before modifying Go code in `kaiscore/`, `cmd/`, `internal/`, or `pkg/`.
2. Follow strict TDD (`go test -race ./...`). Never weaken assertions.
3. Enforce the 3-rule `depguard` firewall (zero `k9s`/TUI in `kaiscore`; `k8s.io/*` only in `kaiscore/pkg/{k8s,remote}`; `adk/v2` + `genai` only in `kaiscore/pkg/agent/**`).
4. Enforce `SafeProjection` redaction and `observe` read-only default.
5. Run `make verify && make eval` before submitting changes.
