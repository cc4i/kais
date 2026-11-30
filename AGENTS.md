# Universal Agent Directives (`AGENTS.md`) — `kais`

Project: **kais** (AI-Powered, Model-Agnostic Kubernetes Terminal & SRE Engine)  
Stack: **Go (`github.com/cc4i/kais` / `github.com/cc4i/kais/kaiscore`)**

---

## 🎯 Universal AI-Native SDLC Lifecycle

All coding agents (Antigravity, Claude Code, DeepSeek Harness, OpenAI Codex, Cursor, GitHub Copilot) MUST follow these non-negotiable rules:

1. **Artifact Chain Before Code**:
   - Never write non-trivial Go code under `kaiscore/`, `cmd/`, `internal/`, or `pkg/` without an approved implementation plan in `docs/plans/NNN-*.md`.
   - Every plan traces back to a validated Gherkin spec (`docs/specs/NNN-*.md`) and approved intent (`docs/intent/NNN-*.md`).
   - `.githooks/pre-commit` blocks direct commits on `main` and blocks Go source commits missing the artifact chain.
2. **Strict Test-Driven Development (TDD)**:
   - Features: failing test (Red) -> minimal implementation (Green) -> Refactor -> `make verify`.
   - Bug fixes: failing reproducing test -> fix implementation without weakening assertions -> `make verify`.
3. **Single-Command Verification**:
   - Run `make verify` and `make eval` before completing any task. Zero test failures, zero race conditions, zero formatting drift, zero anti-shortcuts (`TODO:` / `FIXME:`).
4. **Branch-First Development**:
   - Always work on a dedicated feature branch (`git checkout -b feat/NNN-slug`). Direct commits to `main` are forbidden.
5. **Read-Only Upstream Reference**:
   - `reference/k9s/` is a gitignored, read-only upstream `derailed/k9s` checkout used for reference and Path C spike evaluation. Never commit files under `reference/k9s/`.

---

## 🏗️ Non-Negotiable `kais` Architectural Firewalls

Enforced by `.golangci.yml` `depguard` and `evals/run_evals.py`:
1. **Rule 1 (`kaiscore` isolation)**: Zero `github.com/derailed/k9s/...`, `tview`, `tcell`, or `charmbracelet` imports inside `kaiscore/**`.
2. **Rule 2 (`k8s.io/*` boundary)**: Inside `kaiscore/pkg/**`, only `pkg/k8s` and `pkg/remote` import `k8s.io/api/...` or `k8s.io/client-go/...`.
3. **Rule 3 (`adk/v2` & `genai` encapsulation)**: Across the entire repository, only `kaiscore/pkg/agent/**` imports `google.golang.org/adk/...` or `google.golang.org/genai/...`.
4. **Safety & Privacy Defaults**: `SafeProjection` allowlist is mandatory before LLM transmission; `observe` (read-only) is the mandatory default mode; zero hardcoded model IDs or deprecated model slugs.

---

## 🛠️ Essential Commands

```bash
make verify       # Artifact chain + shell/python syntax + gofmt + go vet + golangci-lint + go test -race + anti-shortcut scan
make test         # Run Go unit/integration tests with -race
make lint         # Run artifact checks + go vet + golangci-lint
make format       # Run gofmt -s -w across kais Go packages
make eval         # Run continuous AI SDLC & architecture eval suite
make check-bands  # Validate Stage 6 control bands (bands.yaml)
```

---

## 📋 Artifact & Reference Locations

- `docs/reference/`: Kick-off architecture plan (`kais_master_design_plan.md`), TUI prototype (`kais_tui_mockup.html`), and v1 `k9s` analysis baseline (`kais_architecture_and_roadmap_report.md`).
- `reference/k9s/`: Untouched local `derailed/k9s` `v0.51.0` reference checkout (gitignored).
- `docs/intent/`: Stage 1 problem statements and constraints (`NNN-slug.md`).
- `docs/specs/`: Stage 2 Gherkin specifications and interface contracts (`NNN-slug.md`).
- `docs/plans/`: Stage 3 micro-stepped TDD plans (`NNN-slug.md`) and `00-ROADMAP.md`.
- `docs/reviews/`: Stage 5 PR review audit reports (`NNN-slug.md`).
- `REVIEW.md`: PR review severity ladder (`Blocker` / `Important` / `Nit`).
