# Reference Bundle & Operational Knowledge (`docs/references/`)

This directory holds the locked `kais` kick-off design references alongside persistent engineering lessons and operational recipes from the AI-Native SDLC template:

| Reference | Path | Role |
| :--- | :--- | :--- |
| **Authoritative Master Design Plan (v2.1)** | [`kais_master_design_plan.md`](kais_master_design_plan.md) | Locked architecture: standalone zero-`k9s` `github.com/cc4i/kais/kaiscore`, encapsulated `google.golang.org/adk/v2` inside `pkg/agent/`, 3-rule `depguard` firewall, Day-2 upgrade resilience, and 14–16 week Phase 0–5 plan. |
| **Interactive 5-View TUI Mockup** | [`kais_tui_mockup.html`](kais_tui_mockup.html) | Browser-openable terminal UI prototype covering `:po` + AI Drawer, `:dash sre`, `:dash compute`, `:dash topo`, `:dash net`, Path C vs Path D toggle, Server-Side Dry-Run approval modal, and `Ctrl-V` `SafeProjection` inspector. |
| **v1 `k9s` Deep-Dive Analysis Baseline** | [`kais_architecture_and_roadmap_report.md`](kais_architecture_and_roadmap_report.md) | Superseded v1 roadmap retained for its line-by-line audit of `derailed/k9s` `v0.51.0` (`263322f6`) internals, singletons, keymap occupancy, and `tview` constraints (paths normalized to `reference/k9s/...`). |
| **Lessons Ledger** | [`lessons.md`](lessons.md) | Post-mortems, root causes, and permanent guards (newest first). |
| **Operational Recipes** | [`operational-recipes.md`](operational-recipes.md) | Reusable hardening patterns (env parity, concurrent test locks, offline credential isolation). |
| **Fresh Upstream `k9s` Checkout** | `reference/k9s/` *(gitignored, repo root)* | Untouched local `derailed/k9s` `v0.51.0` (`263322f6`) Git clone preserved read-only as architectural reference and Path C spike upstream baseline. |
