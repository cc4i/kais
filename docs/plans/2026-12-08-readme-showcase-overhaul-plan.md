---
slug: readme-showcase-overhaul
kind: plan
status: shipped
shipped: 5c1f559
parent: none
---

# Plan: `README.md` Audit, Visual Power-Feature Showcase & Community Onboarding Overhaul

**Linked Spec**: none (public `README.md` audit against `v0.6.0`, visual showcase media, and contributor/idea onboarding refresh)  
**Author**: @cc4i  
**Date**: 2026-12-08  
**Status**: Shipped (`5c1f559`)

---

## 1. Scope & Strategy

- **Objective**: Bring `README.md` into full parity with `kais` `v0.6.0`, sharpen first-10-second appeal around its `k9s`-inspired UX and AI-powered SRE engine, add high-impact hero imagery plus an auto-playing animated terminal showcase GIF (and optional MP4 export) covering shipped power features, and welcome community contributions and ideas.
- **Strategy**:
  - Refresh `docs/assets/kais-hero.png` to `v0.6.0` and produce an auto-playing, palette-optimized animated terminal demo GIF (`docs/assets/kais-demo.gif`, <= 4 MiB for instant GitHub rendering) plus focused power-feature showcase visuals (`docs/assets/kais-cockpits-ebpf.png`, `docs/assets/kais-columns-palette.png`) rendered pixel-accurately to `internal/tui/theme.go` and `internal/tui/views.go` via headless Chromium (Playwright) and `ffmpeg`.
  - Rewrite `README.md` for rapid scannability: trust badges, crisp `k9s`-inspired hook, animated hero showcase, 4-pillar feature overview, 60-second zero-config quickstart, schema-verified `kais.yaml` configuration (kept as the first fenced `yaml` block for `TestMarkdownLinksHomePathRegexAndActiveDocsHygiene`), compact keybinding & command cheat sheets, `<details>` deep dives (`kais-cli`, `views.yaml`, custom `SKILL.md` runbooks, MCP presets), updated `v0.6.0` Mermaid architecture diagram (17 analyzers + DPv2/Hubble + Skills/MCP), and an inviting **Contributing & Ideas** section.
  - Add lightweight GitHub Issue Forms under `.github/ISSUE_TEMPLATE/` (`feature_idea.yml`, `sre_skill_idea.yml`, `bug_report.yml`, `config.yml`) so "Share an Idea" and "Propose an SRE Runbook" CTAs open structured forms (GitHub Discussions is currently disabled on `cc4i/kais`).
- **Estimated Execution Groups**: 3 sequential groups (Media Assets -> README & Issue Templates -> Verification & Ship).

---

## 2. File Change Map

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `docs/plans/2026-12-08-readme-showcase-overhaul-plan.md` | Create | Active SDLC execution plan for README overhaul |
| `docs/INDEX.md` | Modify | Auto-regenerated artifact index via `make docs-index` |
| `docs/assets/kais-hero.png` | Modify | Refreshed `v0.6.0` flagship dual-pane TUI hero visual |
| `docs/assets/kais-demo.gif` | Create | Auto-playing 4-scene animated showcase GIF (`k9s` speed -> `:dash net` & eBPF `:flows` -> Kopilot RCA + `Ctrl-V` SafeProjection -> HITL `DryRunAll` + `undo`) |
| `docs/assets/kais-cockpits-ebpf.png` | Create | Power-feature visual: 4 zero-token `:dash` cockpits + GKE Dataplane V2 eBPF/Hubble `:flows` + 2D blast-radius topology |
| `docs/assets/kais-columns-palette.png` | Create | Power-feature visual: interactive `c` column picker / `views.yaml`, prebaked Gateway API views (`:gtw`, `:httproute`), and 2-stage `:` command palette |
| `README.md` | Modify | Attention-grabbing `v0.6.0` README with visual showcase, 60s quickstart, keymap/CLI cheat sheets, updated Mermaid architecture, and welcoming Contributing & Ideas section |
| `.github/ISSUE_TEMPLATE/feature_idea.yml` | Create | Structured GitHub Issue Form for feature ideas & workflow suggestions |
| `.github/ISSUE_TEMPLATE/sre_skill_idea.yml` | Create | Structured GitHub Issue Form for new SRE `SKILL.md` runbook ideas |
| `.github/ISSUE_TEMPLATE/bug_report.yml` | Create | Structured GitHub Issue Form for bug reports |
| `.github/ISSUE_TEMPLATE/config.yml` | Create | Issue chooser links to Roadmap & README |

---

## 3. Micro-Stepped Execution Groups

### Execution Group 1: Visual Showcase Assets (Hero PNG, Animated Demo GIF & Power-Feature Cards)
- [x] **Step 1.1 (Red)**: Verify existing `cmd/kais-tui/release_pipeline_test.go` (`TestMarkdownLinksHomePathRegexAndActiveDocsHygiene` and `TestAgentsMDGeminiPartialBinAndClaudeSymlinks`) baseline behavior and inspect `internal/tui/theme.go` + `internal/tui/views.go` palette/chrome invariants.
- [x] **Step 1.2 (Green)**: Render `docs/assets/kais-hero.png` (`v0.6.0`), `docs/assets/kais-cockpits-ebpf.png`, `docs/assets/kais-columns-palette.png`, and two-pass palette-optimized `docs/assets/kais-demo.gif` (<= 4 MiB) via Playwright headless Chromium + `ffmpeg` from scratch scripts (deleted after render). Visually inspect every generated PNG and key frames of the GIF.
- [x] **Step 1.3 (Refactor)**: Confirm crisp typography, zero clipping/overlap, accurate `v0.6.0` labels, and lean file sizes. Run `make verify`.

### Execution Group 2: `README.md` Overhaul & Community Idea Templates
- [x] **Step 2.1 (Red)**: Verify all README test contracts (`brew install cc4i/tap/kais`, `kais.yaml`, `mode: safe-projection`, `LICENSE`, `Apache-2.0`, `v3.0`, first fenced `yaml` block passing live `config.Load`, zero backticked `bin/` paths, zero stale tokens, zero broken relative links).
- [x] **Step 2.2 (Green)**: Rewrite `README.md` with badges, `k9s`-inspired hook, hero showcase (`kais-demo.gif` + `kais-hero.png`), power-feature visual showcase (`kais-cockpits-ebpf.png`, `kais-columns-palette.png`), 60-second quickstart, schema-valid `kais.yaml`, compact keybindings/commands tables, expandable `<details>` sections for `kais-cli` / `views.yaml` / custom `SKILL.md` / MCP, updated 17-analyzer Mermaid architecture diagram, `v0.6.0` build commands, and welcoming **Contributing & Ideas** section. Add `.github/ISSUE_TEMPLATE/*.yml`.
- [x] **Step 2.3 (Refactor)**: Audit every command, hotkey, CLI subcommand, and relative link against live source code; regenerate `docs/INDEX.md`; run `make verify`.

### Execution Group 3: Full Verification, Proof & Cleanup
- [x] **Step 3.1**: Update `docs/FEATURE-MAP.md` - DROPPED: `README.md`, `docs/assets/*`, and `.github/ISSUE_TEMPLATE/*` are outside `.sdlc/surface.json` triggers.
- [x] **Step 3.2**: Run `make docs-index`, `GOPROXY=off make verify`, `GOPROXY=off make eval`, and `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main`.
- [x] **Step 3.3**: Verify clean git status (zero scratch scripts or untracked artifacts), stage explicitly, and prepare branch for review.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| First fenced `yaml` block in `README.md` breaks `config.Load` schema test | High | Keep the `kais.yaml` (`apiVersion: kais.io/v1alpha1`, `redaction.mode: safe-projection`) snippet as the first fenced `yaml` block; validate via `go test -race -count=1 ./cmd/kais-tui`. |
| Animated GIF exceeds GitHub's ~5 MiB inline rendering budget or looks blurry | Medium | Render crisp 1280x760 frames with high-DPI typography and encode via `ffmpeg` two-pass `palettegen`/`paletteuse` with targeted frame pacing to keep `docs/assets/kais-demo.gif` under 4 MiB. |
| Broken GitHub links (e.g., Discussions disabled on `cc4i/kais`) | Medium | Link idea/feature/runbook CTAs to verified `/issues/new?template=...` URLs backed by `.github/ISSUE_TEMPLATE/*.yml` and `docs/plans/00-ROADMAP.md`. |
| Backticked `bin/` paths or missing relative paths fail `check_agents_md.py` or link audit | Medium | Never backtick `bin/...` paths in `README.md`; verify every relative link and backticked repo path via `make verify`. |

---

## 5. Proof of Correctness & Harness

- [x] **Command**: `make docs-index` exits code 0 with zero drift.
- [x] **Command**: `GOPROXY=off make verify` exits code 0 (`check-artifacts.sh`, `check_agents_md.py`, `check_feature_map.py`, Go vet/lint/test including `TestMarkdownLinksHomePathRegexAndActiveDocsHygiene`).
- [x] **Command**: `GOPROXY=off make eval` exits code 0 (`47/47` checks + SHA-256 dataset lock + `3/3` mutant graders).
- [x] **Visual Proof**: Rendered PNGs and GIF keyframes visually verified for clarity, alignment, and `v0.6.0` accuracy.
