# Adversarial Review: Milestone 003 / Phase 2 — Generative Bubble Tea v2 TUI Shell (`cmd/kais-tui`, Path D) + `k9s` Keymap

**Branch**: `feat/003-phase2-generative-bubbletea-tui`  
**Implementation Commit**: `pending Commit 1`  
**Linked Spec**: [`docs/specs/2026-12-02-phase2-generative-bubbletea-tui-design.md`](../specs/2026-12-02-phase2-generative-bubbletea-tui-design.md)  
**Linked Plan**: [`docs/plans/2026-12-02-phase2-generative-bubbletea-tui-phase-1.md`](../plans/2026-12-02-phase2-generative-bubbletea-tui-phase-1.md)  
**Pre-Build Validation**: [`spec R1`](2026-12-02-phase2-generative-bubbletea-tui-spec-validation.md), [`spec R2`](2026-12-02-phase2-generative-bubbletea-tui-spec-validation-r2.md), [`spec R3`](2026-12-02-phase2-generative-bubbletea-tui-spec-validation-r3.md), [`plan R1`](2026-12-02-phase2-generative-bubbletea-tui-plan-validation.md), [`plan R2`](2026-12-02-phase2-generative-bubbletea-tui-plan-validation-r2.md), [`plan R3`](2026-12-02-phase2-generative-bubbletea-tui-plan-validation-r3.md)  
**Date**: 2026-12-02  
**Verdict**: **PASS (0 Blockers, 0 Important, 2 Nits)**

---

## 1. Empirical Verification Summary

| Gate / Check | Observed Result | Status |
| :--- | :--- | :--- |
| Root module `-race` test & coverage (`GOPROXY=off go test -count=1 -race -cover`) | `internal/tui` **87.4%** (`-count=5 -race` flake-free), `cmd/kais-tui` **81.2%**, root total **87.0%** (`<= 100 ms` 1,000-row redraw verified) | PASS |
| Standalone `kaiscore` (`cd kaiscore && GOWORK=off go test -count=1 -race -cover ./...`) | **11/11** testable packages pass under `-race`, total **80.8%**: `cmd/kais-cli` 93.3%, `redact` 93.6%, `engine` 89.7%, `graph` 87.9%, `health` 87.6%, `orchestrator` **86.0%**, `signals` 85.4%, `config` 84.7%, `policy` 83.0%, `agent` 76.1%, `k8s` 53.6%; `GOWORK=off go list ./...` resolves root module cleanly | PASS |
| Architectural Firewalls (Rules 1–3, `tui_boundary`, `cmd_boundary`) | `kaiscore/pkg/engine/firewall_test.go` denies `charm.land` and `github.com/charmbracelet`; `internal/tui/firewall_test.go` scans both `internal/` and `cmd/` (`scannedInternal > 0`, `scannedCmd > 0`) enforcing zero `k8s.io/*`, `adk`, `genai`, `derailed`, `kaiscore/pkg/k8s`, or `kaiscore/pkg/agent`; `kaiscore/go.mod` unchanged | PASS |
| Vulnerability Scan (`gemini-cli-security_osvScanner`) | `go.mod`-scoped scan (`recursive=false`, `ignore_glob_patterns=["reference/**"]`) after `go mod tidy`: **No issues found** | PASS |
| Startup Matrix & Graceful Degradation (`cmd/kais-tui/root_test.go`) | Hermetic tests pass for `-n all`/`-n -`, `cfg.Fallback.SkinsDir -> K9sSkinsDir`, `agent.ErrMissingAPIKey` (`StartupNotice` surviving `:po` + `"S2:key missing"`), unset `current-context` overriding `--view -> :ctx`, `k8s.ErrNoLocalContexts` in-cluster fallback guard, initial RPC error recovery, fail-fast pre-AltScreen errors, and `defer cleanup()` on `Ctrl-C`/`q`/errors | PASS |
| Pure-Go `kaiscore` Extensions | Verified `DecisionResult.OutboundPayload`, FIFO-50 `ViewStack`, `-n <ns>` chips, `doc.Labels` `map[string]string` scrubbing, `ErrMissingAPIKey`, monotonic `turnGen`/`activeTurnGen` + `agentCtx.Err()` S1/S2 payload isolation, `> 1 MiB` single-line log reading, all-ns multi-container `PodLogs`, strict per-verb target resolver, and Tier-0 `ns`/`logs`/`describe`/`yaml`/`topo --bottom-up` | PASS |
| Terminal Security, Paste & Dual-Lane Async | `SanitizeMultiline`, `SanitizeInline`, `StripNonSGR` (OSC 8 removal + post-`json.Indent` C1/DEL scrub), cached static `WithStandardStyle` Glamour v2, `os.DirFS` `(64<<10)+1` `LoadTheme`, SSH `tea.PasteMsg` (`64 KiB`/`4 KiB` UTF-8 caps), `> 64`-delta `Ctrl-C` cancel, `Tier0Timeout`, and `Ctrl-V` cross-cluster isolation pass under `-race` | PASS |
| Binary Budget (`make build`, `make build-cli`) | `bin/kais` compiles cleanly (`36,767,618` bytes); `bin/kais-cli` (`GOWORK=off`) **27,217,314 bytes** (~25.9 MB) under the 35 MB limit | PASS |
| SDLC Governance, Evals & Anti-Shortcuts | `make verify` (with hard-fail `TODO:`/`FIXME:` gate in `scripts/verify.sh`), `make eval` (**13/13** evals incl. root TUI/CLI directives, SHA-256 lock valid, **3/3** planted mutants caught), `make audit`, and `make check-bands` all exit `0`; `reference/k9s/` untouched | PASS |

---

## 2. Findings by Severity Ladder (`REVIEW.md`)

- **Blocker**: None.
- **Important**: None.
- **Nit**: `golangci-lint` is absent on the local `PATH`, so `make verify`/`make lint` skipped it locally; offline AST firewall tests (`kaiscore/pkg/engine/firewall_test.go`, `internal/tui/firewall_test.go`) plus a manual 14-linter audit (`bodyclose`, `copyloopvar`, `depguard`, `errcheck`, `errorlint`, `gosec`, `govet`, `ineffassign`, `misspell`, `revive`, `staticcheck`, `unconvert`, `unparam`, `unused`) across `cmd/kais-tui/` and changed Go packages were completed, and CI enforces `.golangci.yml`.
- **Nit**: `pkg/agent` (`76.1%`) and `pkg/k8s` (`53.6%`) remain below `80%` outside the pure-Go Tier-0/TUI coverage contract; every new pure-Go/TUI invariant (`internal/tui` `87.4%`, `cmd/kais-tui` `81.2%`, `orchestrator` `86.0%`) exceeds `80.0%`.
