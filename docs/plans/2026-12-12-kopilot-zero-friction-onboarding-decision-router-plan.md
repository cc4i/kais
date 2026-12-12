---
slug: kopilot-zero-friction-onboarding
kind: plan
status: shipped
shipped: c570877
parent: docs/specs/2026-12-12-kopilot-zero-friction-onboarding-design.md
---

# Plan: Milestone 021 Addendum — System 1 Decision Router (`gemini-decision-1`) Onboarding

**Linked Spec**: [`docs/specs/2026-12-12-kopilot-zero-friction-onboarding-design.md`](../specs/2026-12-12-kopilot-zero-friction-onboarding-design.md)  
**Author**: @cc4i / Antigravity (Stage 2b Plan)  
**Date**: 2026-12-12  
**Status**: Shipped (`c570877`)

---

## 1. Scope & Strategy

- **Objective**: Extend Milestone `021` onboarding so System 1 (`gemini-decision-1`) is auto-bootstrapped default-ON whenever `GEMINI_API_KEY` or `GOOGLE_API_KEY` is present (and `!airgapped`), included in `starterKaisYAML`, and interactively configurable in both `kais init` (`RunInteractiveInit`) and `:connect` (`OverlayConnect`), with full atomic persistence/rollback and live hot-activation via `ModelManager.UpsertAndActivateRouter`.
- **Strategy**: Vertical-slice Behavioral TDD (`Red -> Green -> Refactor -> make verify`) across 3 execution groups with disjoint worker ownership after Group 1 locks the `engine` and `config` contracts:
  - **Group 1 (Phase A — Contracts & Config Foundation)**: `kaiscore/pkg/engine/contracts.go` and `kaiscore/pkg/config/{config.go,loader.go,loader_test.go,init_wizard.go,credentials_test.go}`.
  - **Group 2 (Phase B — Core Agent, Orchestrator, CLI & TUI Parallel)**:
    - `core-s1-dev`: `kaiscore/pkg/agent/{manager.go,manager_test.go}`, `kaiscore/pkg/orchestrator/{orchestrator.go,orchestrator_test.go}`, `cmd/kais-tui/{root.go,root_test.go}`, `kaiscore/cmd/kais-cli/{root.go,cli_test.go}`.
    - `tui-s1-dev`: `internal/tui/{overlay_connect.go,overlay_connect_test.go,model.go,model_test.go}`.
  - **Group 3 (Phase C — Feature Map, Verification & Landing)**: `docs/FEATURE-MAP.md`, `README.md` (if needed), `make verify`, `make eval`, `make check-bands`, cross-arch `< 35 MiB` static binary checks.
- **Estimated Execution Groups**: 3 groups (Group 2 runs backend and TUI in parallel once Group 1 unlocks).

---

## 2. File Change Map

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `docs/intent/2026-12-12-kopilot-zero-friction-onboarding-intent.md` | Modify | Remove System 1 router setup from Out of Scope and add System 1 onboarding addendum. |
| `docs/specs/2026-12-12-kopilot-zero-friction-onboarding-design.md` | Modify | Keep `status: approved`; add Section 7 System 1 Decision Router onboarding amendment. |
| `kaiscore/pkg/engine/contracts.go` | Modify | Add `EnableDecisionRouter`, `DecisionModel`, `DecisionAPIKeyEnv`, `DecisionAPIKey` (`json:"-" yaml:"-"`) to `ConnectRequest`; add `RouterProfile *ModelProfile` to `ConnectResult`; add `UpsertAndActivateRouter` to `KopilotUpserter`. |
| `kaiscore/pkg/config/config.go` | Modify | Export `DefaultAutoDecisionModel = "gemini-decision-1"`. |
| `kaiscore/pkg/config/loader.go` | Modify | Register `auto-decision` (`ProviderGeminiDecision`, `DefaultAutoDecisionModel`) and `System1Profile = "auto-decision"` in `applyAutoBootstrap` when `!cfg.Airgapped` and `GEMINI_API_KEY`/`GOOGLE_API_KEY` is found; add `system1Profile: gemini-decision` + `gemini-decision` profile to `starterKaisYAML`. |
| `kaiscore/pkg/config/init_wizard.go` | Modify | Add `RouterProfile *engine.ModelProfile` to `InitResult`; prompt for System 1 router (`[Y/n]` on Gemini, `[y/N]` on non-Gemini when `!Airgapped`), probe `connect-decision` if separate key entered, and atomically write/rollback `connect-decision`. |
| `kaiscore/pkg/config/loader_test.go` | Modify | Test default-ON `auto-decision` (`System1Profile`), `state.yaml` `routerProfile: "off"` override, `--airgapped` block, and `starterKaisYAML` System 1 profile. |
| `kaiscore/pkg/config/credentials_test.go` | Modify | Test `RunInteractiveInit` System 1 prompts (Gemini default ON, non-Gemini default OFF + separate key probe, rollback on failure). |
| `kaiscore/pkg/agent/manager.go` | Modify | Permit `ProviderGeminiDecision` in `ProbeModelProfile`; implement `UpsertAndActivateRouter(profile engine.ModelProfile, fallbackSecrets map[string]string) error`. |
| `kaiscore/pkg/agent/manager_test.go` | Modify | Add `-race` tests for `ProbeModelProfile` (`ProviderGeminiDecision`) and `UpsertAndActivateRouter` (cold start, live swap, airgap reject, `ErrMissingAPIKey`, `FallbackSecrets` + scrubber). |
| `kaiscore/pkg/orchestrator/orchestrator.go` | Modify | Extend `ConnectKopilot` for paired Kopilot + S1 (`connect-decision`) and standalone S1 (`ProviderGeminiDecision`) with probe-first, atomic snapshot rollback (including deleting newly created files), `UpsertAndActivateRouter`, `ActiveRouterModel`, and `StateStore.SetRouterProfile`. |
| `kaiscore/pkg/orchestrator/orchestrator_test.go` | Modify | Add `-race` tests for paired Kopilot + S1, standalone S1, probe failure (`0` writes), `UpsertAndActivateRouter` failure rollback, and `SaveCredentials`/`UpsertProfile` failure rollback. |
| `cmd/kais-tui/root.go` | Modify | Ensure `runTUI` / `init` wiring aligns with default-ON `auto-decision` and interactive S1 prompts while preserving non-TTY `WriteStarterConfig` parity. |
| `cmd/kais-tui/root_test.go` | Modify | Update/add tests for `runTUI` / `init` System 1 onboarding & auto-bootstrap default-ON `auto-decision`. |
| `kaiscore/cmd/kais-cli/root.go` | Modify | Ensure `buildOrch` / `init` wiring aligns with default-ON `auto-decision` and interactive S1 prompts while preserving non-TTY `WriteStarterConfig` parity. |
| `kaiscore/cmd/kais-cli/cli_test.go` | Modify | Update/add tests for `buildOrch` / `init` System 1 onboarding & auto-bootstrap default-ON `auto-decision`. |
| `internal/tui/overlay_connect.go` | Modify | Add 6th provider `Gemini Decision Router (S1)`, Step 2 `decision_toggle`/`decision_model`/`decision_apikey` with pure view snapshots & secret scrubbing, and Step 3 S1 summary. |
| `internal/tui/model.go` | Modify | Pass `routerActive` to `ConnectOverlayState.Open` and reconcile `m.s1Label` / `+ S1 <model>` / drawer open behavior in `handleConnectProbeDone`. |
| `internal/tui/overlay_connect_test.go` | Modify | Add `-race` tests for Gemini default-ON S1, toggle OFF, smart-paste `AIza...`, non-Gemini S1 toggle ON, standalone S1, and `--airgapped` S1 block. |
| `internal/tui/model_test.go` | Modify | Add `-race` tests for live `m.s1Label` update to `gemini-decision-1` and standalone S1 drawer behavior. |
| `docs/FEATURE-MAP.md` | Modify | Document System 1 (`gemini-decision-1`) auto-bootstrap, `kais init`, and `:connect` onboarding surface. |

---

## 3. Micro-Stepped Execution Groups

### Execution Group 1: Phase A — Engine Contracts & Config Foundation (TDD)
- [x] **Step 1.1 (Red — `pkg/engine` & `pkg/config`)**:
  - Update `kaiscore/pkg/config/loader_test.go` and `kaiscore/pkg/config/credentials_test.go` with failing tests for `DefaultAutoDecisionModel`, default-ON `auto-decision` (`System1Profile`), `state.yaml` `routerProfile: "off"` override, `--airgapped` block, `starterKaisYAML` `gemini-decision`, and `RunInteractiveInit` System 1 prompts (`[Y/n]` on Gemini, `[y/N]` on non-Gemini, rollback).
- [x] **Step 1.2 (Green — `pkg/engine` & `pkg/config`)**:
  - Update `kaiscore/pkg/engine/contracts.go` (`ConnectRequest` S1 fields, `ConnectResult.RouterProfile`, `KopilotUpserter.UpsertAndActivateRouter`).
  - Update `kaiscore/pkg/config/{config.go,loader.go,init_wizard.go}` to satisfy all Group 1 tests cleanly.
- [x] **Step 1.3 (Verify & Unlock TUI)**:
  - Run `(cd kaiscore && GOWORK=off go vet ./pkg/engine/... ./pkg/config/... && GOWORK=off go test -race -count=1 ./pkg/engine/... ./pkg/config/...)` and hand off exported contracts to `@tui-s1-dev`.

### Execution Group 2: Phase B — Agent, Orchestrator, CLI & TUI (TDD, Parallel)
- [x] **Step 2.1 (Red — `pkg/agent`, `pkg/orchestrator`, `cmd/*`, `internal/tui`)**:
  - Write failing `-race` tests in `kaiscore/pkg/agent/manager_test.go`, `kaiscore/pkg/orchestrator/orchestrator_test.go`, `cmd/kais-tui/root_test.go`, `kaiscore/cmd/kais-cli/cli_test.go`, `internal/tui/overlay_connect_test.go`, and `internal/tui/model_test.go`.
- [x] **Step 2.2 (Green — Backend & CLI)**:
  - Implement `ProbeModelProfile` (`ProviderGeminiDecision`) + `UpsertAndActivateRouter` in `kaiscore/pkg/agent/manager.go`.
  - Implement paired + standalone S1 `ConnectKopilot` with probe-first and full snapshot rollback in `kaiscore/pkg/orchestrator/orchestrator.go`.
  - Update `cmd/kais-tui/root.go` and `kaiscore/cmd/kais-cli/root.go` for S1 interactive init & auto-bootstrap parity.
- [x] **Step 2.3 (Green — TUI `OverlayConnect`)**:
  - Implement `OverlayConnect` 6th provider + Step 2 S1 toggle/inputs + Step 3 review + `handleConnectProbeDone` reconciliation in `internal/tui/{overlay_connect.go,model.go}`.
- [x] **Step 2.4 (Verify Group 2)**:
  - Run `gofmt -s -w kaiscore cmd internal/tui`, `(cd kaiscore && GOWORK=off go vet ./... && GOWORK=off go test -race -count=1 ./...)`, `go test -race -count=1 ./cmd/kais-tui/... ./internal/tui/...`.

### Execution Group 3: Phase C — Surface Map, Full Verification & Binary Budget
- [x] **Step 3.1 (Docs & Feature Map)**:
  - Update `docs/FEATURE-MAP.md` (and `README.md` if applicable) and run `make docs-index`.
- [x] **Step 3.2 (Full Gates & Binary Budget)**:
  - Run `GOTOOLCHAIN=go1.26.11 make verify`, `make eval`, `make check-bands`, `make build-cli` + Linux `CGO_ENABLED=0` `< 35 MiB` static build check, `make build`, and `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main`.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| Auto-bootstrapping `auto-decision` alters `System2Profile` priority when `GEMINI_API_KEY` is absent or present | High | Never append `auto-decision` to the System 2 `priority` slice; set `cfg.AI.System1Profile = "auto-decision"` independently. |
| Paired `:connect` or `RunInteractiveInit` fails partway after writing `credentials.yaml` or Kopilot `kais.yaml` | Critical | Probe both Kopilot and S1 before any disk write; snapshot prior `credentials.yaml` and `kais.yaml` bytes/existence and restore (or `os.Remove` newly created files) on any save or activation failure. |
| TUI `Model.View()` data race on new `decisionModelInput` / `decisionKeyInput` | High | Snapshot both `textinput.View()` strings inside `syncInputSnapshots` (`syncLayoutAndCaches()`), wipe `decisionKeyInput` on `Close()`, and scrub `decisionKeyInput` in `sanitizeErrorText`. |
| Breaking non-TTY `kais init` stdout or `--airgapped` cloud-block invariant | High | Gate S1 prompts strictly on `!opts.Airgapped` and `isTTY() && !nonInteractive`; reject `ProviderGeminiDecision` in `UpsertAndActivateRouter` and `ConnectKopilot` under `--airgapped`. |

---

## 5. Proof of Correctness & Harness

- [x] **Docs & Chain**: `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main` exits `0`.
- [x] **Full Verification**: `GOTOOLCHAIN=go1.26.11 make verify` exits `0`.
- [x] **AI Evals & Bands**: `make eval` and `make check-bands` exit `0`.
- [x] **Cross-Arch Binary Budget**: `make build-cli` (`darwin/arm64`) and `GOOS=linux GOARCH=amd64 CGO_ENABLED=0` static build stay `< 36,700,160` bytes (`35 MiB`), and `make build` exits `0`.

---

## 6. Validation Carry-Over (Confirmed Importants → Tests)

| Finding ID | Review Round | Step | Test Name | Status |
| :--- | :--- | :--- | :--- | :--- |
| `S1-R1` | Spec Amendment | Step 1.1 | `TestAutoBootstrapDecisionRouterDefaultOnAndStateOffOverride` (`kaiscore/pkg/config/loader_test.go`) | [x] |
| `S1-R2` | Spec Amendment | Step 1.1 | `TestRunInteractiveInitDecisionRouterPromptsAndRollback` (`kaiscore/pkg/config/credentials_test.go`) | [x] |
| `S1-R3` | Spec Amendment | Step 2.1 | `TestModelManagerUpsertAndActivateRouterRaceAndAirgap` (`kaiscore/pkg/agent/manager_test.go`) | [x] |
| `S1-R4` | Spec Amendment | Step 2.1 | `TestOrchestratorConnectKopilotPairedAndStandaloneDecisionRouter` (`kaiscore/pkg/orchestrator/orchestrator_test.go`) | [x] |
