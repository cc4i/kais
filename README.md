# `kais` — AI-Powered, Model-Agnostic Kubernetes Terminal & SRE Engine

[![SDLC: AI-Native](https://img.shields.io/badge/SDLC-AI--Native-brightgreen.svg)](docs/plans/00-ROADMAP.md)
[![Stack: Go](https://img.shields.io/badge/stack-Go%201.26+-00ADD8.svg)](docs/references/kais_master_design_plan.md)

`kais` builds a standalone, zero-`k9s`-dependency Kubernetes SRE engine (`github.com/cc4i/kais/kaiscore`) with encapsulated `google.golang.org/adk/v2` agent orchestration, deterministic Tier-1 health/upgrade analyzers, blast-radius graphing, allowlist secret redaction (`SafeProjection`), HITL Server-Side Dry-Run remediation, and pluggable terminal UI shells (Path C thin `k9s` overlay or Path D clean-sheet Bubble Tea TUI).

---

## 🚀 Quickstart & Verification Commands

```bash
# Install local Git SDLC enforcement hooks (.githooks/)
make init

# Run full verification loop (docs chain + INDEX + directives + feature map + Go vet/lint/test + anti-shortcuts)
make verify

# Run continuous AI SDLC evals + Tier 3 SHA-256 dataset lock & mutant grader validation
make eval

# Regenerate docs/INDEX.md from YAML front matter
make docs-index

# Run governance audits (docs chain + INDEX + directives + feature map)
make audit

# Validate Stage 6 operational control bands
make check-bands

# Scaffold a new Stage 1 dated YAML intent artifact
make new-intent TITLE="My Feature Name"
```

---

## 📚 Kick-Off References & Architecture

- **Master Architecture & Implementation Plan (v2.1)**: [`docs/references/kais_master_design_plan.md`](docs/references/kais_master_design_plan.md)
- **Interactive 5-View TUI Prototype**: [`docs/references/kais_tui_mockup.html`](docs/references/kais_tui_mockup.html)
- **v1 `k9s` Codebase Analysis Baseline**: [`docs/references/kais_architecture_and_roadmap_report.md`](docs/references/kais_architecture_and_roadmap_report.md)
- **Auto-Generated Artifact Index**: [`docs/INDEX.md`](docs/INDEX.md)
- **Feature & Governance Surface Map**: [`docs/FEATURE-MAP.md`](docs/FEATURE-MAP.md)
- **Master Product Roadmap**: [`docs/plans/00-ROADMAP.md`](docs/plans/00-ROADMAP.md)
- **Lessons & Operational Recipes**: [`docs/references/lessons.md`](docs/references/lessons.md), [`docs/references/operational-recipes.md`](docs/references/operational-recipes.md)
- **Fresh Upstream `k9s` Reference**: `reference/k9s/` (gitignored, untouched `derailed/k9s` `v0.51.0` checkout)

---

## 📁 AI-Native SDLC Repository Layout

- `docs/intent/`: Stage 1 dated YAML intent artifacts (`YYYY-MM-DD-<slug>-intent.md`).
- `docs/specs/`: Stage 2 dated YAML Gherkin specifications (`YYYY-MM-DD-<slug>-design.md`).
- `docs/plans/`: Stage 3 dated YAML TDD plans (`YYYY-MM-DD-<slug>-phase-N.md`) and `docs/plans/00-ROADMAP.md`.
- `docs/reviews/`: Stage 5 PR review audit reports.
- `docs/references/`: Kick-off architecture plan, UI mockup, v1 baseline, `lessons.md`, and `operational-recipes.md`.
- `.sdlc/guard.json` & `.sdlc/surface.json`: Declarative PreToolUse guard & feature-map trigger configs.
- `evals/`: Continuous AI SDLC evals + Tier 3 `evals/manifest.json` integrity lock & mutant grader checks.
- `.sdlc/bands.yaml`: Stage 6 operational, safety, and cost control bands.
- `kaiscore/` *(Phase 0+)*: Standalone zero-`k9s` Go module (`github.com/cc4i/kais/kaiscore`).
