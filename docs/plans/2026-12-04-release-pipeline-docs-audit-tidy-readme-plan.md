---
slug: release-pipeline-docs-audit-tidy
kind: plan
status: shipped
shipped: e40dab8
parent: docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md
---

# Plan: `README.md` Hero Image, Quick Install, Configure & Build from Source

**Linked Spec**: [`docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md`](../specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md)  
**Author**: @cc4i  
**Date**: 2026-12-04  
**Status**: Shipped (`e40dab8`)

---

## Tasks (`Red -> Green -> Refactor -> make verify`)

1. *Red*: Rely on existing `CO-7` (`TestAgentsMDGeminiPartialBinAndClaudeSymlinks`) and `CO-8` (`TestMarkdownLinksHomePathRegexAndActiveDocsHygiene` including live `config.Load(...)` schema verification of `README.md`'s quickstart `kais.yaml`) in `cmd/kais-tui/release_pipeline_test.go`.
2. *Green*: Render `docs/assets/kais-hero.png` and rewrite `README.md` with hero image, Quick Install, Configure, and Build from Source.
3. *Refactor*: Verify links, zero path leaks, `check_agents_md.py`, and uncached `GOPROXY=off make verify && GOPROXY=off make eval`.

- [x] Render and visually verify docs/assets/kais-hero.png
- [x] Rewrite README.md with hero image, Quick Install, Configure, and Build from Source
- [x] Update docs/FEATURE-MAP.md - DROPPED: README.md and docs/assets/kais-hero.png are outside .sdlc/surface.json triggers
- [x] Run make docs-index, GOPROXY=off make verify, and GOPROXY=off make eval
- [x] Ship Commit 1 and stamp Commit 2 shipped, then consolidate via --ff-only onto main
