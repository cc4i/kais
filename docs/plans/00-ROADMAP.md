# Master Product Roadmap (`docs/plans/00-ROADMAP.md`)

Project: **kais** (`github.com/cc4i/kais` / `github.com/cc4i/kais/kaiscore`)  
Authoritative Architecture Reference: [`docs/references/kais_master_design_plan.md`](../references/kais_master_design_plan.md)  
Interactive UI Prototype: [`docs/references/kais_tui_mockup.html`](../references/kais_tui_mockup.html)  
Generated Artifact Index: [`docs/INDEX.md`](../INDEX.md)  
Active Release: **v0.1-foundation (Phase 0–1 Core Engine & Headless CLI)**

---

## 🚀 Active Release: v0.1-foundation (Phase 0–1)

| Milestone | Phase Mapping | Linked Intent | Linked Spec | Linked Plan | Status | Shipped Commit | Owner |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| **001: `kaiscore` Workspace, 3-Rule Firewall & Config Foundation** | Phase 0 (Wk 1–2) | [`2026-11-30-phase0-kaiscore-foundation-intent.md`](../intent/2026-11-30-phase0-kaiscore-foundation-intent.md) | [`2026-11-30-phase0-kaiscore-foundation-design.md`](../specs/2026-11-30-phase0-kaiscore-foundation-design.md) | [`2026-11-30-phase0-kaiscore-foundation-phase-1.md`](2026-11-30-phase0-kaiscore-foundation-phase-1.md) | PLAN_DRAFT | - | @cc4i |
| **002: `ClusterReader`, `SafeProjection`, 13 Tier-1 Analyzers, `BlastRadiusGraph`, Encapsulated `ADK-Go v2` + `SKILL.md` & `kais-cli`** | Phase 1 (Wk 3–6) | - | - | - | PROPOSED | - | @cc4i |

---

## 🧭 Upcoming Decision Gate & Release: v0.2-tui-and-sre (Phase 2–5)

| Milestone | Phase Mapping | Status | Scope Summary |
| :--- | :--- | :--- | :--- |
| **Gate: 3-Day TUI Shell Spike (Path C vs Path D)** | End of Phase 1 | PROPOSED | Benchmark patched `derailed/tview` overlay against `reference/k9s/` vs clean-sheet Bubble Tea v2 shell over real SSH/tmux before locking Phase 2 UI shell. |
| **003: Split-Pane AI Copilot Drawer & Context Hooks** | Phase 2 (Wk 7–9) | PROPOSED | `Ctrl-T` AI Drawer, 40ms streaming Markdown, `Shift-I`/`Shift-E` context actions, `Ctrl-V` `SafeProjection` inspector, `Ctrl-C` cancellation (plus 3 `k9s` pre-fixes only if Path C wins). |
| **004: 4 Core Native-K8s SRE Dashboards (`:dash`)** | Phase 3 (Wk 10–12) | PROPOSED | `:dash sre`, `:dash compute` (Pod-per-Node/GPU), `:dash topo` (Top-Down/Bottom-Up Blast-Radius), `:dash net` (Traffic + Static `NetworkPolicy` Reachability). |
| **005: HITL Dry-Run Remediation, `kais undo` & ADK `mcptoolset`** | Phase 4 (Wk 13–14) | PROPOSED | ADK `RequireConfirmation` + `hitl_bridge.go` Server-Side Dry-Run modal, 60s readiness watch, `audit.jsonl` rollback, read-only Prometheus/Loki/ArgoCD/PagerDuty MCP client. |
| **006: Private Remote Transport, Native Exec/Debug & Auto-PF** | Phase 5 (Wk 15–16) | PROPOSED | SSH `ProxyJump`/SOCKS5 in `rest.Config.Dial`, IAP/SSM/Tailscale hooks, native `remotecommand` (`SPDYOverWebSocket`), `v1.EphemeralContainer` (`Shift-B`), auto-reconnecting PF. |

---

## 🚫 Explicitly Out of Scope for v1

- Background daemon (`kaisd`)
- Multi-cluster fleet dashboard (`:dash fleet`)
- `kais mcp` server mode
- Live web / `xterm.js` sharing (`kais share`)
- SQLite persistence (local JSONL under `XDG_STATE_HOME/kais/` only)
- Secondary dashboards (`:dash storage`, `:dash sec`, `:dash cap`)

---

## 📊 Milestone Lifecycle State Machine

```text
[PROPOSED] ──► [SPEC_DRAFT] ──► [SPEC_VALIDATED] ──► [PLAN_DRAFT] ──► [PLAN_VALIDATED] ──► [IN_CONSTRUCTION] ──► [AUDITED] ──► [COMPLETED]
```
