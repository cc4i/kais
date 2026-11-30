# Project Agent Directives (`GEMINI.md`) — `kais`

Project: **kais** (`github.com/cc4i/kais` / `github.com/cc4i/kais/kaiscore`)  
Stack: **Go (standalone `kaiscore` + encapsulated `google.golang.org/adk/v2`)**

---

## 🎯 Primary Directives & Workflow Loop

1. **Unbroken Artifact Chain & Hard Pause**: Never write Go source in `kaiscore/`, `cmd/`, `internal/`, or `pkg/` without an approved dated YAML chain (`docs/intent/` ➔ `docs/specs/` ➔ `docs/plans/`). New plans start at `status: draft`; `scripts/agent_guard.py` (`sdlc-guard.json`) blocks code edits until human approval.
2. **Branch-First & Merge Commits**: Create `git checkout -b feat/your-slug` off `main` before editing. Never commit or push directly to `main`, and never squash-merge PRs carrying `shipped:` SHAs (use `gh pr merge --merge`).
3. **Behavioral TDD**: Follow `.gemini/skills/tdd/SKILL.md` (vertical slices, public seams, boundary-only mocking, `Red -> Green -> Refactor -> make verify`). Never weaken failing tests.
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
| **Verify All** | `make verify` | Docs chain + `docs/INDEX.md` + directives + feature map + syntax + Go vet/lint/test + anti-shortcuts. Exit 0. |
| **Run Tests** | `make test` | Runs Go tests with `-race` across `kaiscore/` and root module. |
| **Run Linter** | `make lint` | Artifact check + `scripts/check_agents_md.py` + `go vet` + `golangci-lint` (3-rule `depguard`). |
| **Run Evals** | `make eval` | Runs continuous AI SDLC evals + Tier 3 SHA-256 dataset lock & mutant grader checks (`evals/run_evals.py`). |
| **Update Index** | `make docs-index` | Regenerates `docs/INDEX.md` from YAML front matter (`scripts/generate_docs_index.py`). |
| **Control Bands** | `make check-bands` | Validates Stage 6 operational guardrails (`bands.yaml`). |

---

## 📋 Kick-Off References & Artifacts

- **Master Architecture (v2.1)**: `docs/references/kais_master_design_plan.md`
- **Interactive UI Mockup**: `docs/references/kais_tui_mockup.html`
- **v1 `k9s` Baseline Report**: `docs/references/kais_architecture_and_roadmap_report.md`
- **Lessons & Recipes**: `docs/references/lessons.md`, `docs/references/operational-recipes.md`
- **Index & Surface Map**: `docs/INDEX.md`, `docs/FEATURE-MAP.md`
- **Master Roadmap**: `docs/plans/00-ROADMAP.md`
- **Fresh Upstream `k9s`**: `reference/k9s/` (read-only, gitignored)

---

## 🚨 Gotchas & Rules

- Keep `GEMINI.md` concise (`scripts/check_agents_md.py` enforces word ceiling & path existence); log post-mortems in `docs/references/lessons.md`.
- Never stage with `git add -A` / `git add .` or commit with `git commit -a` (`scripts/agent_guard.py` blocks both).
- Never hardcode deprecated LLM model slugs; use active profiles configured in `kais.yaml`.
