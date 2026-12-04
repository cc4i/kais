---
slug: release-pipeline-docs-audit-tidy
kind: plan
status: shipped
shipped: a80c3c6
parent: docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md
---

# Plan: `README.md` Architecture Diagram & Public Polish

**Linked Spec**: [`docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md`](../specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md)  
**Author**: @cc4i  
**Date**: 2026-12-04  
**Status**: Shipped (`a80c3c6`)

---

## Tasks (`Red -> Green -> Refactor -> make verify`)

1. *Red*: Existing `CO-7` (`TestAgentsMDGeminiPartialBinAndClaudeSymlinks`) and `CO-8` (`TestMarkdownLinksHomePathRegexAndActiveDocsHygiene`) in `cmd/kais-tui/release_pipeline_test.go` verify `README.md` paths, links, required tokens (`v3.0`, `Apache-2.0`, `LICENSE`, `brew install cc4i/tap/kais`, `mode: safe-projection`), and live schema loading.
2. *Green*: Update `README.md` by removing Repository Layout and internal SDLC contributor clutter, and replacing Architecture with a high-level Mermaid `flowchart TD` diagram and concise description referencing the v3.0 architecture plan.
3. *Refactor*: Run `make docs-index`, uncached `cmd/kais-tui` tests, `GOPROXY=off make verify`, and `GOPROXY=off make eval`.

```mermaid
flowchart TD
    UI["Terminals & CLI · kais (Bubble Tea v2 TUI) | kais-cli (Headless Binary)"]
    ORCH["Centralized Orchestrator · Tier 0 Shortcuts | System 1 Router | ADK-Go v2 Kopilot"]
    CORE["Pure Go SRE Core · 4 Cockpits & 13 Analyzers | SafeProjection | observe/propose HITL"]
    K8S["Cluster Layer · Bounded Informer & Direct Reader"]
    API["Kubernetes API Server"]

    UI -->|"Keys, Prompts & Chips"| ORCH
    ORCH -->|"Live ViewSpec Panes & Cards"| UI
    ORCH -->|"Redacted Telemetry & Dry-Run Patches"| CORE
    CORE --> K8S
    K8S --> API
```

- [x] Update README.md: remove Repository Layout and internal SDLC contributor clutter, replace Architecture with high-level Mermaid diagram and concise description
- [x] Update docs/FEATURE-MAP.md - DROPPED: README.md is outside .sdlc/surface.json triggers
- [x] Run make docs-index, GOPROXY=off go test -race -count=1 ./cmd/kais-tui, GOPROXY=off make verify, and GOPROXY=off make eval
- [x] Ship Commit 1 and stamp Commit 2 shipped, then consolidate via --ff-only onto main
