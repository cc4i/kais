# Project Agent Directives (`GEMINI.md`) — `kais`

Project: **kais** (`github.com/cc4i/kais` / `github.com/cc4i/kais/kaiscore`)  
Stack: **Go (standalone `kaiscore` + encapsulated `google.golang.org/adk/v2`)**

---

## 🎯 Primary Directives & Workflow Loop

1. **Unbroken Artifact Chain**: Never write Go source in `kaiscore/`, `cmd/`, `internal/`, or `pkg/` without approved `docs/intent/NNN-*.md` ➔ `docs/specs/NNN-*.md` ➔ `docs/plans/NNN-*.md`.
2. **Branch-First**: Create `git checkout -b feat/NNN-slug` off `main` before editing. Never commit directly to `main`.
3. **Strict TDD**: Failing test (Red) -> minimal implementation (Green) -> Refactor -> `make verify`. Never weaken failing test assertions.
4. **3-Rule `depguard` Firewall**:
   - Zero `k9s`/`tview`/`tcell`/`bubbletea` imports in `kaiscore/**`.
   - `k8s.io/*` imports ONLY in `kaiscore/pkg/{k8s,remote}`.
   - `google.golang.org/adk/...` & `google.golang.org/genai/...` imports ONLY in `kaiscore/pkg/agent/**`.
5. **Security & Redaction Invariants**:
   - `SafeProjection` allowlist default; structural Secret/Helm/ConfigMap/log scrubbing; zero unredacted secrets in prompts, sessions, or logs.
   - `observe` (read-only) mandatory default mode; mutations require `propose` + Server-Side Dry-Run (`DryRunAll`) + explicit human confirmation + `audit.jsonl` rollback record.
6. **Single-Command Verification**: Run `make verify && make eval` before reporting any task complete.

---

## 🛠️ Essential Commands

| Target | Command | Contract |
| :--- | :--- | :--- |
| **Verify All** | `make verify` | Artifacts + syntax + `gofmt` + `go vet` + `golangci-lint` + `go test -race` + anti-shortcuts. Exit 0. |
| **Run Tests** | `make test` | Runs Go tests with `-race` across `kaiscore/` and root module. |
| **Run Linter** | `make lint` | Artifact check + `go vet` + `golangci-lint` (3-rule `depguard`). |
| **Run Evals** | `make eval` | Runs continuous AI SDLC & architecture invariant checks (`evals/run_evals.py`). |
| **Control Bands** | `make check-bands` | Validates Stage 6 operational guardrails (`bands.yaml`). |
| **Format Code** | `make format` | Runs `gofmt -s -w` on `kais` Go directories. |

---

## 📋 Kick-Off References & Artifacts

- **Master Architecture (v2.1)**: `docs/reference/kais_master_design_plan.md`
- **Interactive UI Mockup**: `docs/reference/kais_tui_mockup.html`
- **v1 `k9s` Baseline Report**: `docs/reference/kais_architecture_and_roadmap_report.md`
- **Fresh Upstream `k9s`**: `reference/k9s/` (read-only, gitignored)
- **Master Roadmap**: `docs/plans/00-ROADMAP.md`
- **CodeGraph Guide**: `docs/architecture/SCALING_AND_CODEGRAPH.md`

---

## 🚨 Gotchas & Rules

- Keep `GEMINI.md` concise (max 1 page of high-signal rules).
- Never stage with `git add -A` / `git add .` or commit with `git commit -a` (`scripts/agent_guard.py` blocks both).
- Never hardcode deprecated LLM model slugs; use active profiles configured in `kais.yaml`.
