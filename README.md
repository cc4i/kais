# `kais` — AI-Powered, Model-Agnostic Kubernetes Terminal & SRE Engine

[![SDLC: AI-Native](https://img.shields.io/badge/SDLC-AI--Native-brightgreen.svg)](docs/plans/00-ROADMAP.md)
[![Stack: Go](https://img.shields.io/badge/stack-Go%201.26+-00ADD8.svg)](docs/reference/kais_master_design_plan.md)

`kais` builds a standalone, zero-`k9s`-dependency Kubernetes SRE engine (`github.com/cc4i/kais/kaiscore`) with encapsulated `google.golang.org/adk/v2` agent orchestration, deterministic Tier-1 health/upgrade analyzers, blast-radius graphing, allowlist secret redaction (`SafeProjection`), HITL Server-Side Dry-Run remediation, and pluggable terminal UI shells (Path C thin `k9s` overlay or Path D clean-sheet Bubble Tea TUI).

---

## 🚀 Quickstart & Verification Commands

```bash
# Install local Git SDLC enforcement hooks (.githooks/)
make init

# Run full verification loop (artifacts + syntax + Go vet/lint/test + anti-shortcuts)
make verify

# Run continuous AI SDLC & architecture invariant evals
make eval

# Validate Stage 6 operational control bands
make check-bands

# Scaffold a new Stage 1 intent artifact
make new-intent TITLE="My Feature Name"
```

---

## 📚 Kick-Off References & Architecture

- **Master Architecture & Implementation Plan (v2.1)**: [`docs/reference/kais_master_design_plan.md`](docs/reference/kais_master_design_plan.md)
- **Interactive 5-View TUI Prototype**: [`docs/reference/kais_tui_mockup.html`](docs/reference/kais_tui_mockup.html)
- **v1 `k9s` Codebase Analysis Baseline**: [`docs/reference/kais_architecture_and_roadmap_report.md`](docs/reference/kais_architecture_and_roadmap_report.md)
- **Master Product Roadmap**: [`docs/plans/00-ROADMAP.md`](docs/plans/00-ROADMAP.md)
- **Fresh Upstream `k9s` Reference**: `reference/k9s/` (gitignored, untouched `derailed/k9s` `v0.51.0` checkout)

---

## 📁 AI-Native SDLC Repository Layout

- `docs/intent/`: Stage 1 problem statements, constraints, and scope boundaries.
- `docs/specs/`: Stage 2 Gherkin acceptance specifications and interface contracts.
- `docs/plans/`: Stage 3 micro-stepped TDD execution plans and `00-ROADMAP.md`.
- `docs/reviews/`: Stage 5 PR review audit reports.
- `docs/reference/`: Kick-off architecture plan, UI mockup, and baseline analysis.
- `evals/`: Continuous AI SDLC & architecture invariant regression suite.
- `bands.yaml`: Stage 6 operational, safety, and cost control bands.
- `kaiscore/` *(Phase 0+)*: Standalone zero-`k9s` Go module (`github.com/cc4i/kais/kaiscore`).
