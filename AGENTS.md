# Universal Agent Directives (`AGENTS.md`) — `kais`

Project: **kais** (AI-Powered, Model-Agnostic Kubernetes Terminal & SRE Engine)  
Stack: **Go (`github.com/cc4i/kais` / `github.com/cc4i/kais/kaiscore`)**

---

## 🎯 Universal AI-Native SDLC Lifecycle

All coding agents (Antigravity, Claude Code, DeepSeek Harness, OpenAI Codex, Cursor, GitHub Copilot) MUST follow these non-negotiable rules:

1. **Artifact Chain & Hard Pause Before Code**:
   - Never write non-trivial Go code under `kaiscore/`, `cmd/`, `internal/`, or `pkg/` while any YAML plan sits at `status: draft` or without an active (`approved` / `in-progress`) plan in `docs/plans/`.
   - Every new artifact uses dated naming (`YYYY-MM-DD-<slug>-<kind>.md`) and YAML front matter (`slug`, `kind`, `status`, plus `parent` on plans), validated by `.sdlc/scripts/check_docs_chain.py` and indexed in `docs/INDEX.md`.
   - `.sdlc/scripts/agent_guard.py` (`.sdlc/guard.json`) and `.githooks/pre-commit` enforce branch-first development, explicit staging, merge-commit preservation (`gh pr merge --merge`), and the hard pause before implementation.
2. **Behavioral Test-Driven Development (TDD)**:
   - Follow `.agents/skills/tdd/SKILL.md`: vertical slices testing public seams (`Red -> Green -> Refactor -> make verify`), boundary-only mocking, zero tautological assertions.
   - Never weaken or skip failing tests.
3. **Single-Command Verification & Read-Only Audit**:
   - Run `make verify` and `make eval` before completing any task. Zero test failures, zero race conditions, zero formatting drift, zero anti-shortcuts (`TODO:` / `FIXME:`).
   - Run independent read-only verification (`.agents/agents/verifier.md`) before PR creation.
4. **Surface Map & Knowledge Routing**:
   - Update `docs/FEATURE-MAP.md` whenever modifying paths listed in `.sdlc/surface.json` (or include a `Feature-map: none - <reason>` commit trailer).
   - Route post-mortems and measured failure forensics to `docs/references/lessons.md`, keeping root directives concise.
5. **Read-Only Upstream Reference**:
   - `reference/k9s/` is a gitignored, read-only upstream `derailed/k9s` checkout kept for architectural reference only. Never commit files under `reference/k9s/`.

---

## 🏗️ Non-Negotiable `kais` Architectural Firewalls

Enforced by `.golangci.yml` `depguard` and `evals/run_evals.py`:
1. **Rule 1 (`kaiscore` isolation)**: Zero `github.com/derailed/k9s/...`, `tview`, `tcell`, `charmbracelet`, or `charm.land` imports inside `kaiscore/**`.
2. **Rule 2 (`k8s.io/*` boundary)**: Inside `kaiscore/pkg/**`, only `pkg/k8s` and `pkg/remote` import `k8s.io/api/...` or `k8s.io/client-go/...`.
3. **Rule 3 (`adk/v2` & `genai` encapsulation)**: Across the entire repository, only `kaiscore/pkg/agent/**` imports `google.golang.org/adk/...` or `google.golang.org/genai/...`.
4. **Safety & Privacy Defaults**: `SafeProjection` allowlist is mandatory before LLM transmission; `observe` (read-only) is the mandatory default mode; zero hardcoded model IDs or deprecated model slugs.

---

## 🛠️ Essential Commands

```bash
make verify       # Docs chain + INDEX + directives + feature map + syntax + Go vet/lint/test + anti-shortcuts
make test         # Run Go unit/integration tests with -race
make lint         # Run artifact checks + directive checks + go vet + golangci-lint
make format       # Run gofmt -s -w across kais Go packages
make eval         # Run AI SDLC evals + Tier 3 SHA-256 dataset lock & planted-mutant grader checks
make docs-index   # Regenerate docs/INDEX.md from YAML front matter
make audit        # Run docs-chain, index, directive, and feature-map gates
make check-bands  # Validate Stage 6 control bands (.sdlc/bands.yaml)
```

---

## 📋 Artifact & Reference Locations

- `docs/references/`: Kick-off architecture plan (`docs/references/kais_master_design_plan.md`), TUI prototype (`docs/references/kais_tui_mockup.html`), v1 `k9s` baseline (`docs/references/kais_architecture_and_roadmap_report.md`), `docs/references/lessons.md`, and `docs/references/operational-recipes.md`.
- `reference/k9s/`: Untouched local `derailed/k9s` `v0.51.0` reference checkout (gitignored).
- `docs/INDEX.md`: Auto-generated artifact index (`.sdlc/scripts/generate_docs_index.py`).
- `docs/FEATURE-MAP.md`: Feature & governance surface map (`.sdlc/surface.json`).
- `docs/plans/00-ROADMAP.md`: Release milestones and phase roadmap.
- `docs/REVIEW.md`: PR review severity ladder (`Blocker` / `Important` / `Nit`).
