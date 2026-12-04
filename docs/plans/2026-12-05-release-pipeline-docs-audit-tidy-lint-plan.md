---
slug: release-pipeline-docs-audit-tidy
kind: plan
status: shipped
shipped: 2de8794
parent: docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md
---

# Plan: Fix Linux CI `golangci-lint v2` Findings & Unblock PR #7 / `v0.2.0` Release

**Linked Spec**: [`docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md`](../specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md)  
**Author**: @cc4i  
**Date**: 2026-12-05  
**Status**: Shipped

---

## 1. Problem & Strategy (`Red -> Green -> Refactor -> make verify`)

Linux CI (`SDLC Artifact Chain & Go Quality Gate`, run `47373869716` on PR #7) resolved the `docs/INDEX.md` check cleanly and ran `golangci-lint` (`v2.13.2` on Go `1.26`; also scanned locally on Go `1.27.4` with `v2.15.0`) against `.golangci.yml` and `kaiscore/.golangci.yml` (`run.tests: true`), surfacing **50 issues in `kaiscore/`** and **20 issues in root (`cmd/`, `internal/`)**:

- *Red*: Reproducible failures in `(cd kaiscore && golangci-lint run)` (`50` issues: `errcheck: 8`, `errorlint: 1`, `gosec: 15`, `ineffassign: 1`, `revive: 18`, `staticcheck: 5`, `unparam: 2`) and root `golangci-lint run` (`20` issues: `gosec: 5`, `revive: 3`, `staticcheck: 7`, `unparam: 4`, `unused: 1`).
- *Green*: Resolve every lint finding cleanly with zero rule weakening in `.golangci.yml` or `kaiscore/.golangci.yml` and zero `go.mod`/`go.sum` edits.
- *Refactor*: Verify `golangci-lint run` reports `0` issues across both modules (`v2.13.2` in CI + `v2.15.0` locally), run `GOPROXY=off make verify && GOPROXY=off make eval && make check-bands && GOOS=windows go vet`, ship Two-Commit on PR #7, merge PR #7 (`--merge`), and verify `main` + `chore(main): release 0.2.0` Release PR CI pass.

---

## 2. File Change Map & Fix Categories

| Module / Area | Files | Exact Fixes |
| :--- | :--- | :--- |
| **`kaiscore` Correctness, Safety & Deprecation** | `kaiscore/cmd/kais-cli/{format.go,root.go}`, `kaiscore/pkg/k8s/{client.go,informer.go}`, `kaiscore/pkg/signals/{cfs.go,collector.go,compute.go}`, `kaiscore/pkg/orchestrator/orchestrator.go` | Handle or aggregate `errcheck` returns on `fmt.Fprintf`/`fmt.Fprintln` in `format.go` (`errWriter`) & `writeCLIPrompt` (`root.go`); replace `%v` with `%w` (`errorlint`) in `client.go:51`; replace deprecated `ListFunc`/`WatchFunc` with `ListWithContextFunc`/`WatchFuncWithContext` (`SA1019`) in `informer.go:182,185`; add `clampInt32` bounds helper (`G115`) in `cfs.go:67,79`, `collector.go:116`, & `compute.go:188,189,205`; fix `SA4004` unconditional return inside `for range` loop in `orchestrator.go:826`. |
| **`kaiscore` `revive`, `unparam`, `ineffassign` & Test Cleanups** | `kaiscore/cmd/kais-cli/cli_test.go`, `kaiscore/pkg/engine/{contracts.go,types.go,views.go}`, `kaiscore/pkg/agent/{agent_test.go,hitl_test.go,manager_test.go}`, `kaiscore/pkg/k8s/{context_test.go,direct_test.go,hitl_k8s_test.go,k8s_test.go}`, `kaiscore/pkg/orchestrator/orchestrator_test.go` | Add block doc comments (`revive` `exported`) on const blocks in `contracts.go` & `types.go` + package doc in `cli_test.go`; unexport internal-only `EngineSeverityCarrier` -> `severityCarrier` in `views.go`; tighten `os.Mkdir` mode `0o755` -> `0o750` (`G301`) in `loader_test.go:392`; fix `_ = <-done` (`errcheck`), `invBefore` (`ineffassign`), `ST1008` error return last, `QF1003` tagged `switch`, `unparam`, and unused `_` parameters across tests. |
| **Root Module (`cmd/`, `internal/`) Fixes** | `cmd/kais-tui/{main.go,root_test.go}`, `internal/tui/{commands.go,model.go,views.go,model_test.go,sanitize_test.go}` | Add package comment in `cmd/kais-tui/main.go`; convert `if/else` & tagless `switch` chains to tagged switches (`QF1002`/`QF1003`) in `model.go` & `views.go`, simplify slice `append` (`S1011`) in `model.go:3190`, apply De Morgan (`QF1001`) in `sanitize_test.go:32`; remove unused `needsSpace`, nil `tea.Cmd`, `typeCommand`/`typeChatAndSubmit` unused bools, unused `snapshotActiveCalls`, and unused `act` test params (`unparam`/`unused`/`revive`). |
| **Targeted `//nolint:gosec` Annotations** | `kaiscore/pkg/config/{loader.go,loader_test.go}`, `kaiscore/pkg/engine/firewall_test.go`, `kaiscore/pkg/health/health_test.go`, `kaiscore/pkg/policy/{policy_test.go,sanitize_test.go}`, `kaiscore/pkg/redact/redact_test.go`, `kaiscore/pkg/agent/{agent_test.go,manager_test.go,mcp_stdio_test.go,mcp_test.go,session_jsonl.go}`, `kaiscore/pkg/orchestrator/orchestrator_test.go`, `kaiscore/cmd/kais-cli/cli_test.go`, `cmd/kais-tui/root_test.go` | Annotate intentional user-config `os.ReadFile(cfgPath)` in `loader.go:125`, SHA-256 session file open in `session_jsonl.go:131`, and synthetic test fixtures/tempdir paths (`G101`/`G304`/`G703` in `*_test.go`) with explicit `//nolint:gosec // <reason>` comments without altering `.golangci.yml`. |
| **SDLC Governance & Feature Map** | `docs/FEATURE-MAP.md`, `docs/INDEX.md`, `docs/plans/2026-12-05-release-pipeline-docs-audit-tidy-lint-plan.md` | Document Go lint hardening under `docs/FEATURE-MAP.md` (retaining `5d2b42a` in Commit 1; stamping `<commit1-sha>` in Commit 2) and regenerate `docs/INDEX.md`. |

---

## 3. Execution Tasks

- [x] Fix all 50 `kaiscore/` `golangci-lint` issues (`errcheck`, `errorlint`, `gosec`, `ineffassign`, `revive`, `staticcheck`, `unparam`)
- [x] Fix all 20 root module (`cmd/`, `internal/`) `golangci-lint` issues (`gosec`, `revive`, `staticcheck`, `unparam`, `unused`)
- [x] Update `docs/FEATURE-MAP.md` for modified Go surface paths (retain `5d2b42a` for Commit 1; stamp `<commit1-sha>` in Commit 2)
- [x] Verify `golangci-lint run` exits `0` across both modules, `GOPROXY=off make verify` exits `0`, `GOPROXY=off make eval` (`47/47`), `make check-bands`, and `GOOS=windows go vet ./...` exit `0`
- [x] Ship Commit 1 + Commit 2 on `docs/add-009-backlog-intent` (PR #7), verify all GitHub Actions checks on PR #7 pass, merge PR #7 (`--merge`), sync local `main`, and verify `chore(main): release 0.2.0` Release PR CI passes
