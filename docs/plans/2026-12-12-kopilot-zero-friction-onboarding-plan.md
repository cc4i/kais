---
slug: kopilot-zero-friction-onboarding
kind: plan
status: shipped
shipped: b0271b8
parent: docs/specs/2026-12-12-kopilot-zero-friction-onboarding-design.md
---

# Plan: Milestone 021 — Zero-Friction Kopilot Onboarding, In-TUI :connect & Safe Credential Store

**Linked Spec**: [`docs/specs/2026-12-12-kopilot-zero-friction-onboarding-design.md`](../specs/2026-12-12-kopilot-zero-friction-onboarding-design.md)  
**Author**: @cc4i / Antigravity (Stage 2b Plan)  
**Date**: 2026-12-12  
**Status**: Shipped (`b0271b8`)  

---

## 1. Scope & Strategy

- **Objective**: Implement Milestone `021` end-to-end across all three onboarding layers per the approved Stage 2 spec: (1) complete zero-config multi-provider auto-bootstrap (`auto-gemini`, `auto-anthropic`, `auto-openai` with `gpt-5.4`, `auto-ollama` with `OLLAMA_HOST` & embedding-model filtering, and `auto-vertex` via `gcp_auth.go` ADC), (2) in-TUI `:connect` / `:setup` & `i`-when-unconfigured `OverlayConnect` modal with smart-paste key detection, 3s SSRF-guarded no-redirect probe, and live `ModelManager.UpsertAndActivateKopilot` hot-activation, and (3) pure-Go `0600` `~/.config/kais/credentials.yaml` (`FallbackSecrets`), secret-free `kais.yaml`, TTY-gated interactive `kais init` / `kais-cli init` with `--non-interactive` parity, `doctor` integration, and `README.md` / `docs/FEATURE-MAP.md` synchronization.
- **Strategy**: Vertical-slice Behavioral TDD (`Red -> Green -> Refactor -> make verify`) across 4 sequential Execution Groups with explicit disjoint file ownership so Stage 3 workers can execute parallel sub-slices without collisions:
  - **Group 1 (Foundation — Contracts, Non-Evicting Redaction, `0600` Store, Interactive Wizard Helper & Auto-Bootstrap)**: `kaiscore/pkg/engine/*`, `kaiscore/pkg/redact/*`, `kaiscore/pkg/config/*`.
  - **Group 2 (Core Agent & Diagnostics — Precedence, `ProviderVertex` ADC `BackendVertexAI`, Probe, `ModelManager.UpsertAndActivateKopilot`, `doctor`)**: `kaiscore/go.mod`, `kaiscore/pkg/agent/*`, `kaiscore/pkg/doctor/*` (`pkg/agent` and `pkg/doctor` are disjoint after Group 1).
  - **Group 3 (Orchestrator & TUI — Save-Swap-Rollback Wiring & `OverlayConnect`)**: `kaiscore/pkg/orchestrator/*` and `internal/tui/*` (disjoint once `engine` + `internal/tui/dispatcher.go` seams are locked; `internal/tui` routes solely via `tui.KopilotConnector` -> `*orchestrator.Orchestrator` with zero direct config writes).
  - **Group 4 (CLI Entrypoints, Docs, Cross-Arch Binary Budget & Full Gate)**: `cmd/kais-tui/*`, `kaiscore/cmd/kais-cli/*`, `README.md`, `docs/FEATURE-MAP.md`, `docs/plans/00-ROADMAP.md`, `docs/INDEX.md`.
- **Estimated Execution Groups**: 4 sequential execution groups (with parallelizable disjoint package slices inside Groups 2 and 3).

---

## 2. File Change Map

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `kaiscore/go.mod` | Modify | Promote already-linked `cloud.google.com/go/auth v0.24.1` from `// indirect` to direct require for `BackendVertexAI` `auth.NewCredentials` (`0` new external modules). |
| `kaiscore/pkg/engine/types.go` | Modify | Add `ProviderVertex = "vertex"`, update `ValidProvider`, and extend `ModelProfile` with `Project` and `Location`. |
| `kaiscore/pkg/engine/contracts.go` | Modify | Add `ConnectRequest`, `ConnectResult`, and `KopilotUpserter` interface (`ProbeModelProfile`, `UpsertAndActivateKopilot`). |
| `kaiscore/pkg/redact/scrub.go` | Modify | Add mutex-protected non-evicting `staticSecrets` store (`RegisterStaticSecret`) so rotated dynamic tokens in `ExactSecretRing` never evict `credentials.yaml` / `APIKeys` secrets. |
| `kaiscore/pkg/redact/redact_test.go` | Modify | Add `-race` tests verifying `RegisterStaticSecret` survives 20+ `RegisterExactSecret` ring rotations. |
| `kaiscore/pkg/config/config.go` | Modify | Add `DefaultAutoOpenAIModel = "gpt-5.4"`, `DefaultOpenAIBaseURL = "https://api.openai.com/v1"`, `DefaultAutoVertexModel = "gemini-3.8-flash"`, `DefaultAutoVertexLocation = "global"`, `CredentialsFileName = "credentials.yaml"`, `LoadOptions.{FallbackSecrets,VertexProbe}`, and `Config.FallbackSecrets` (`yaml:"-"`). |
| `kaiscore/pkg/config/schema/kais.v1alpha1.json` | Modify | Add `"vertex"` to `ai.profiles.*.provider.enum` and optional `project` / `location` properties (`additionalProperties: false` preserved, zero secret fields). |
| `kaiscore/pkg/config/credentials.go` | Create | Implement symlink-safe `0700`/`0600` `LoadCredentials`, atomic `SaveCredentials`, atomic secret-free `UpsertProfile`, `DetectAPIKeyProvider`, and env-key validation. |
| `kaiscore/pkg/config/init_wizard.go` | Create | Implement shared TTY-only `RunInteractiveInit` 3-step setup wizard using `golang.org/x/term.ReadPassword`, smart-paste prefix detection, injected 3s probe callback, and `0600` `credentials.yaml` + secret-free `kais.yaml` writes. |
| `kaiscore/pkg/config/loader.go` | Modify | Copy `opts.FallbackSecrets` onto `cfg.FallbackSecrets`; upgrade `applyAutoBootstrap` to register all detected providers in priority order (`auto-gemini` -> `auto-anthropic` -> `auto-openai` -> `auto-ollama` -> `auto-vertex`), validate `OLLAMA_HOST`, filter embedding models via `FilterChatOllamaModels`, and block `ProviderVertex` in `validateAirgappedProfiles`. |
| `kaiscore/pkg/config/state.go` | Modify | Ensure persisted `:connect` profiles in `kais.yaml` restore cleanly with `StateStore.KopilotProfile`. |
| `kaiscore/pkg/config/credentials_test.go` | Create | Unit tests for `LoadCredentials` (symlink/wide-perm/malformed YAML fail-closed), atomic `SaveCredentials`, `UpsertProfile` secret-freedom, `DetectAPIKeyProvider`, and `RunInteractiveInit`. |
| `kaiscore/pkg/config/loader_test.go` | Modify | Add tests for multi-provider `applyAutoBootstrap` priority, `gpt-5.4` `auto-openai`, `OLLAMA_HOST` SSRF/normalization, embedding-model denylist, `FallbackSecrets` copying, and `vertex` schema + airgap validation. |
| `kaiscore/pkg/agent/decision.go` | Modify | Add `FallbackSecrets` to `DecisionConfig`, enforce `APIKeys > os.Getenv > FallbackSecrets` in `resolveProfileAPIKey`, add `ProviderVertex` probe support (`buildProviderProbeSpec`) including `global` vs regional endpoints, and scrub errors. |
| `kaiscore/pkg/agent/models.go` | Modify | Wire `ProviderVertex` in `BuildModel` (`genai.BackendVertexAI`, `APIKey: ""`, `gcpAuthProvider` wrapped in `auth.NewCredentials`, dial-guarded `HTTPClient`) and restrict `auto-openai` fallback off local Ollama. |
| `kaiscore/pkg/agent/gcp_auth.go` | Modify | Export `ResolveVertexProjectAndADC` / `NewVertexCredentials` helper on `gcpAuthProvider` (`os.Lstat` ADC + `gcloud` fallback, airgap short-circuit, `Scrubber` registration). |
| `kaiscore/pkg/agent/search.go` | Modify | Support `ProviderVertex` in `buildGoogleSearchTool` without requiring an API key (`I3`). |
| `kaiscore/pkg/agent/runtime.go` | Modify | Add `FallbackSecrets` to `RuntimeConfig`; implement `CheckConfiguredModelsWithSecrets` and `ProbeModelProfileWithSecrets`; ensure `airgapCheck` rejects `ProviderVertex` even with local `BaseURL` (`I1`). |
| `kaiscore/pkg/agent/manager.go` | Modify | Add `FallbackSecrets` to `ModelManagerConfig`; protect `m.cfg.{AIConfig,APIKeys,FallbackSecrets}` with `m.mu` in `ListModels`/`runtimeConfigForProfile`; implement `engine.KopilotUpserter` (`ProbeModelProfile`, `UpsertAndActivateKopilot`) with atomic build-then-swap + busy check. |
| `kaiscore/pkg/agent/agent_test.go` | Modify | Add tests for `FallbackSecrets` precedence (`resolveProfileAPIKey`), `ProbeModelProfileWithSecrets`, `ProviderVertex` `BackendVertexAI` + `global`/regional endpoints (`I2`), `buildGoogleSearchTool` (`I3`), `airgapCheck` rejecting `vertex` (`I1`), and zero `FallbackSecrets` leakage to `mcp_stdio` / `local_exec`. |
| `kaiscore/pkg/agent/manager_test.go` | Modify | Add `-race` tests for `ModelManager.UpsertAndActivateKopilot` (cold unconfigured -> active, live swap, busy/build-failure preservation of `oldRT`, airgap `vertex` rejection `I1`, `ListModels` merging `FallbackSecrets` `I4`). |
| `kaiscore/pkg/doctor/doctor.go` | Modify | Add `FallbackSecrets` and `CredentialsErr` to `doctor.Options`; include `FallbackSecrets` in `collectDoctorSecrets`, pass `FallbackSecrets` to `CheckConfiguredModelsWithSecrets`, and report `ProviderVertex` readiness / corrupt `credentials.yaml` warnings cleanly. |
| `kaiscore/pkg/doctor/doctor_test.go` | Modify | Add tests verifying `collectDoctorSecrets` scrubs `FallbackSecrets` and `checkAIProfiles` probes with `FallbackSecrets` & reports `CredentialsErr` safely without leaking secrets. |
| `kaiscore/pkg/orchestrator/orchestrator.go` | Modify | Add `ConfigDir`, `Airgapped`, `FallbackSecrets`, `OllamaProbe` to `Dependencies`; implement `ProbeOllamaModels` and `ConnectKopilot` (exact save/swap/rollback sequence `I6`, `Scrubber.RegisterStaticSecret`, `StateStore`, `resetAgentOutbound`). |
| `kaiscore/pkg/orchestrator/orchestrator_test.go` | Modify | Add tests for `ConnectKopilot` happy path, airgap block, probe failure (`0` writes), `UpsertAndActivateKopilot` failure rollback, `SaveCredentials`/`UpsertProfile` failure rollback (`I6`), and `ProbeOllamaModels`. |
| `internal/tui/dispatcher.go` | Modify | Add narrow optional `KopilotConnector` interface (`ProbeOllamaModels`, `ConnectKopilot`). |
| `internal/tui/keymap.go` | Modify | Add `OverlayConnect` to `OverlayKind`; route `OverlayConnect` in `ResolveKey` & `ResolveOverlayKeyWithSearch` before focus switching (keeping `Ctrl+C`/`Ctrl+L`). |
| `internal/tui/keymap_test.go` | Modify | Include `OverlayConnect` in `OverlayKind` enumeration tests (`:1544,1667`). |
| `internal/tui/commands.go` | Modify | Register `:connect` (alias `:setup`) in `commandSpecs` (`CategoryAIAndPolicy`), preserving `MatchPalette("co")` ordering and `RenderHelpCommands(theme, 40, 34)` 34-line ceiling (`I7`). |
| `internal/tui/commands_test.go` | Modify | Add tests for `:connect`/`:setup` palette matching, preserving `cols` before `copy` on `"co"`, and keeping `refgrant`/`sneg` within 34 lines (`I7`). |
| `internal/tui/overlay_connect.go` | Create | Implement `ConnectOverlayState` (3-step wizard: provider picker + smart-paste key prefix detection, masked `EchoPassword` `textinput` + Ollama tag picker + editable model slug, step-3 probe/error/progress view, and snapshot rendering for pure `View()`). |
| `internal/tui/overlay_model.go` | Modify | Embed `connect ConnectOverlayState` in `OverlayModel`; integrate `OverlayConnect` into `open`, `close`, `renderReadOnly`, `maxScrollOffset`, and snapshot syncing. |
| `internal/tui/palette_model.go` | Modify | Route `:connect` / `:setup` in `handleLocalWorkspaceCommand` (`m.aiStreaming` guard -> `m.openOverlay(OverlayConnect)` + initial Ollama probe if needed). |
| `internal/tui/canvas_model.go` | Modify | Split `ActionSwitchFocus` (`Tab`) vs `ActionFocusChat` (`i`): `i` opens `OverlayConnect` when `isKopilotLabelUnconfigured(m.activeKopilotLabel())` is true (`A4`), while `Tab`/`Ctrl+T` still focus/toggle the drawer. |
| `internal/tui/kopilot_model.go` | Modify | Replace static unconfigured guidance (`:296-313`) with actionable welcome card referencing `:connect` / `i`, `kais init`, and `kais doctor` within `innerW <= 43` without `…` ellipsis (`I8`). |
| `internal/tui/model.go` | Modify | Track `connectReqID` / `connectCancel`, route `tea.PasteMsg` & keys to `OverlayConnect`, snapshot `OverlayConnect` inputs inside `syncLayoutAndCaches()`, handle `connectProbeDoneMsg` / `ollamaTagsLoadedMsg`, and cancel `connectCancel` in `cancelBothLanes`. |
| `internal/tui/stream.go` | Modify | Add `probeOllamaModelsCmd` (300ms) and `connectKopilotCmd` (3s) async `tea.Cmd`s and typed result messages. |
| `internal/tui/overlay_connect_test.go` | Create | Behavioral + `-race` tests for `OverlayConnect` 3-step keyboard flow, smart-paste prefix auto-detect, `MaxInputPasteBytes` truncation, 3s probe error preservation, `Esc` cancel, and live hot-activation via stub `KopilotConnector`. |
| `internal/tui/model_test.go` | Modify | Update `TestModelUnconfiguredKopilotDrawerRendersWrappedGuidanceWithin43Cols` (`I8`) and add tests for `i`-when-unconfigured opening `OverlayConnect`, `Tab` keeping drawer focus, `:connect`/`:setup`, and streaming guard. |
| `cmd/kais-tui/root.go` | Modify | Load `FallbackSecrets` (downgrading non-`ErrNotExist` errors to `startupNotice`), pass `FallbackSecrets` + context-aware `VertexProbe` (`I5`) into `config.Load`, pass `FallbackSecrets` + `Scrubber.RegisterStaticSecret` into `ModelManagerConfig` & `orchestrator.Dependencies` & `doctor.Options`, and upgrade `kais init` with `--non-interactive` + TTY `config.RunInteractiveInit` (`WriteStarterConfig` unchanged when non-TTY). |
| `cmd/kais-tui/root_test.go` | Modify | Preserve non-TTY `init` stdout/`--force` tests (`I8`), add `--non-interactive` / TTY `init` test, `FallbackSecrets` `doctor`/`runTUI` wiring, and `gke_*` `VertexProbe` auto-bootstrap test (`I5`). |
| `kaiscore/cmd/kais-cli/root.go` | Modify | Load `FallbackSecrets` in `buildOrch`, `modelsCmd`, and `doctorCmd`; pass `FallbackSecrets` + `VertexProbe` into `config.Load` and `Scrubber.RegisterStaticSecret`; upgrade `kais-cli init` with `--non-interactive` + TTY `config.RunInteractiveInit` (`WriteStarterConfig` unchanged when non-TTY). |
| `kaiscore/cmd/kais-cli/cli_test.go` | Modify | Preserve non-TTY `init` parity (`I8`), add `--non-interactive` / TTY `init` test, `models --probe` / `ask` `FallbackSecrets` + Vertex readiness tests (`I4`). |
| `README.md` | Modify | Update Quickstart (`:40-68`) and Configure (`:167-208`) sections for zero-YAML auto-bootstrap (all 5 providers + `OLLAMA_HOST`), in-TUI `:connect` / `i`, interactive `kais init`, `0600` `credentials.yaml`, Vertex AI ADC, and `kais doctor`. |
| `docs/FEATURE-MAP.md` | Modify | Document Milestone `021` onboarding, `:connect`, `credentials.yaml`, and Vertex AI surfaces. |
| `docs/plans/00-ROADMAP.md` | Modify | Stamp Milestone `021` `COMPLETED` upon Stage 5 sign-off. |
| `docs/INDEX.md` | Modify | Regenerate index via `make docs-index`. |

---

## 3. Micro-Stepped Execution Groups

### Execution Group 1: Foundation — Contracts, Non-Evicting Redaction, `0600` Store, Interactive Wizard & Auto-Bootstrap (TDD)
- [x] **Step 1.1 (Red)**:
  - Write `-race` test in `kaiscore/pkg/redact/redact_test.go` proving `RegisterStaticSecret` secrets are never evicted after 20+ `RegisterExactSecret` rotations.
  - Create `kaiscore/pkg/config/credentials_test.go` testing: `LoadCredentials` fails closed on symlinks (`os.Lstat`), group/world permissions (`0644`/`0640`), invalid env keys, and malformed YAML; atomic `SaveCredentials` (`0700` dir, `0600` regular file); secret-free `UpsertProfile` (`apiKeyEnv` only, rejects raw secrets); `DetectAPIKeyProvider` (`AIza`, `sk-ant-`, `sk-`); and `RunInteractiveInit` (TTY 3-step prompt, masked `ReadPassword` stub, probe failure abort).
  - Add failing tests in `kaiscore/pkg/config/loader_test.go` for multi-provider `applyAutoBootstrap` registration & priority (`auto-gemini` -> `auto-anthropic` -> `auto-openai` `gpt-5.4` -> `auto-ollama` -> `auto-vertex`), `OLLAMA_HOST` normalization & metadata SSRF rejection, `FilterChatOllamaModels` embedding denylist, `LoadOptions.FallbackSecrets` copying, and `vertex` schema + `validateAirgappedProfiles` rejection.
- [x] **Step 1.2 (Green)**:
  - Update `kaiscore/pkg/engine/types.go` & `contracts.go` (`ProviderVertex`, `ModelProfile.{Project,Location}`, `ConnectRequest`, `ConnectResult`, `KopilotUpserter`).
  - Update `kaiscore/pkg/redact/scrub.go` (`RegisterStaticSecret` non-evicting set).
  - Create `kaiscore/pkg/config/credentials.go` and `kaiscore/pkg/config/init_wizard.go`; update `kaiscore/pkg/config/config.go`, `schema/kais.v1alpha1.json`, `loader.go`, and `state.go`.
- [x] **Step 1.3 (Refactor & Verify)**:
  - Run `gofmt -s -w kaiscore/pkg/engine kaiscore/pkg/redact kaiscore/pkg/config`.
  - Run `(cd kaiscore && GOWORK=off go vet ./pkg/engine/... ./pkg/redact/... ./pkg/config/... && GOWORK=off go test -race -count=1 ./pkg/engine/... ./pkg/redact/... ./pkg/config/...)` and `make verify`.

### Execution Group 2: Core Agent (`FallbackSecrets`, `ProviderVertex` ADC, Probe, Live Hot-Swap) & Doctor (TDD)
*Disjoint parallelizable slices after Group 1: Slice 2A owns `kaiscore/go.mod` + `kaiscore/pkg/agent/*`; Slice 2B owns `kaiscore/pkg/doctor/*`.*
- [x] **Step 2.1 (Red — `kaiscore/pkg/agent/`)**:
  - Add failing tests in `kaiscore/pkg/agent/agent_test.go` for: `resolveProfileAPIKey` strict precedence (`APIKeys > os.Getenv > FallbackSecrets`), `ProbeModelProfileWithSecrets` & `CheckConfiguredModelsWithSecrets` (`3s`, no redirect, dial guard, scrubbed errors), `ProviderVertex` `BuildModel` (`BackendVertexAI`, `APIKey: ""`, `auth.NewCredentials`, no unauthenticated requests), **I1** (`TestAirgapCheckAndModelManagerRejectVertexEvenWithLocalBaseURL`), **I2** (`TestBuildProviderProbeSpecVertexGlobalAndRegionalEndpoints`), **I3** (`TestBuildGoogleSearchToolSupportsProviderVertexWithoutAPIKey`), and zero `FallbackSecrets` leakage to `local_exec`/`mcp_stdio`/`resolveMCPUserSecret`.
  - Add failing `-race` tests in `kaiscore/pkg/agent/manager_test.go` for `UpsertAndActivateKopilot` (cold unconfigured `kopilotKeyMissing` -> active, live hot-swap, busy/build-failure keeping `oldRT` intact, airgap `vertex` rejection **I1**, `ListModels` + `SwitchRouter` merging `FallbackSecrets` **I4**).
- [x] **Step 2.2 (Red — `kaiscore/pkg/doctor/`)**:
  - Add failing tests in `kaiscore/pkg/doctor/doctor_test.go` verifying `collectDoctorSecrets` scrubs `FallbackSecrets` across all check summaries/hints, `checkAIProfiles` probes using `FallbackSecrets` + `ProviderVertex` ADC readiness, and corrupt/insecure `CredentialsErr` emits a scrubbed warning without raw secrets.
- [x] **Step 2.3 (Green)**:
  - Update `kaiscore/go.mod` (promote `cloud.google.com/go/auth` to direct) and `kaiscore/pkg/agent/{decision.go,models.go,gcp_auth.go,search.go,runtime.go,manager.go}` (protecting `m.cfg.{AIConfig,APIKeys,FallbackSecrets}` with `m.mu` and implementing `engine.KopilotUpserter`).
  - Update `kaiscore/pkg/doctor/doctor.go` (`Options.{FallbackSecrets,CredentialsErr}`, `collectDoctorSecrets`, `checkAIProfiles`).
- [x] **Step 2.4 (Refactor & Verify)**:
  - Run `(cd kaiscore && GOWORK=off go vet ./pkg/agent/... ./pkg/doctor/... && GOWORK=off go test -race -count=1 ./pkg/agent/... ./pkg/doctor/... ./pkg/engine/...)` and `make verify` (verifying `firewall_test.go` and zero new external modules).

### Execution Group 3: Orchestrator Save-Swap-Rollback & In-TUI `:connect` Modal (TDD)
*Disjoint parallelizable slices after Group 2: Slice 3A owns `kaiscore/pkg/orchestrator/*`; Slice 3B owns `internal/tui/*`.*
- [x] **Step 3.1 (Red — `kaiscore/pkg/orchestrator/`)**:
  - Add failing tests in `kaiscore/pkg/orchestrator/orchestrator_test.go` covering `ProbeOllamaModels`, `ConnectKopilot` happy path (state rotation, `StateStore`, `PaletteCache`), airgap cloud block, probe failure (`0` disk writes), `UpsertAndActivateKopilot` failure rollback (restores prior `credentials.yaml`/`kais.yaml` snapshot), and **I6** (`TestConnectKopilotSaveFailureReportsErrorWithoutCorruptingFiles` when `SaveCredentials` or `UpsertProfile` fails).
- [x] **Step 3.2 (Red — `internal/tui/`)**:
  - Update `internal/tui/keymap_test.go` (`OverlayConnect` enum), `internal/tui/commands_test.go` (**I7** `TestCommandPaletteConnectPreservesCoOrderAndHelpCeiling`), and `internal/tui/model_test.go` (**I8** `TestModelUnconfiguredKopilotDrawerRendersWrappedGuidanceWithin43Cols` + `i`-when-unconfigured opening `OverlayConnect` + `Tab` preserving drawer focus + `:connect`/`:setup` + streaming guard).
  - Create `internal/tui/overlay_connect_test.go` testing 3-step keyboard flow, smart-paste key prefix detection, `MaxInputPasteBytes` (4096) truncation, 3s probe error preservation, `Esc` cancellation of `connectCancel`, `Model.View()` `-race` purity, and live hot-activation.
- [x] **Step 3.3 (Green)**:
  - Implement `Orchestrator.ProbeOllamaModels` & `Orchestrator.ConnectKopilot` in `kaiscore/pkg/orchestrator/orchestrator.go` with locked **I6** order:
    1. Validate request & enforce `!Airgapped` for cloud providers (`gemini`, `anthropic`, non-local `openai-compat`, `vertex`).
    2. Pre-register transient secret in `Scrubber.RegisterStaticSecret` so probe errors never leak keys.
    3. Probe first via `upserter.ProbeModelProfile` (`3s` timeout, `0` disk writes on failure).
    4. Snapshot existing `credentials.yaml` and `kais.yaml`, write `SaveCredentials` (`0600`) then secret-free `UpsertProfile` (`0600`), rolling back `credentials.yaml` if `UpsertProfile` fails.
    5. Call `upserter.UpsertAndActivateKopilot`; on failure restore both `credentials.yaml` and `kais.yaml` snapshots cleanly.
    6. Commit `o.deps.FallbackSecrets`, `o.workspace`, `PaletteCache`, `resetAgentOutbound()`, and `StateStore.SetKopilotProfile`.
  - Implement `internal/tui/{dispatcher.go,keymap.go,commands.go,overlay_connect.go,overlay_model.go,palette_model.go,canvas_model.go,kopilot_model.go,model.go,stream.go}` (routing all `:connect` actions strictly via `tui.KopilotConnector`, zero direct config I/O in `internal/tui`, snapshotting `textinput.View()` inside `syncLayoutAndCaches()`).
- [x] **Step 3.4 (Refactor & Verify)**:
  - Run `(cd kaiscore && GOWORK=off go test -race -count=1 ./pkg/orchestrator/...)`, `go test -race -count=1 ./internal/tui/...`, and `make verify`.

### Execution Group 4: CLI Entrypoints, Docs Sync, Cross-Arch Binary Gate & Stage 5 Prep (TDD)
- [x] **Step 4.1 (Red — `cmd/kais-tui` & `kaiscore/cmd/kais-cli`)**:
  - Update `cmd/kais-tui/root_test.go` preserving non-TTY `init` exact stdout/`--force` tests (**I8**), and adding tests for `--non-interactive` / TTY `init` wizard, startup `LoadCredentials` warning downgrade, `FallbackSecrets` wiring into `ModelManager`/`Orchestrator`/`doctor`, and **I5** (`TestRunTUIVertexAutoBootstrapDetectsGKEContext` passing resolved active/restored kube context into `VertexProbe`).
  - Update `kaiscore/cmd/kais-cli/cli_test.go` preserving non-TTY `init` parity (**I8**), and adding tests for `--non-interactive` / TTY `init` and **I4** (`TestModelManagerAndCLIMergeFallbackSecretsAndVertexReadiness` covering `kais-cli models --probe`, `ask`, and `doctor` with `FallbackSecrets` + Vertex).
- [x] **Step 4.2 (Green)**:
  - Update `cmd/kais-tui/root.go` and `kaiscore/cmd/kais-cli/root.go` (`--non-interactive` flag on `init`, TTY-gated `config.RunInteractiveInit` with `agent.ProbeModelProfileWithSecrets`, `WriteStarterConfig` preserved on non-TTY/CI, `LoadCredentials` + `RegisterStaticSecret` + context-aware `VertexProbe` wired into `config.Load`, `ModelManagerConfig`, `orchestrator.Dependencies`, `doctor.Options`, `modelsCmd`, and `buildOrch`).
- [x] **Step 4.3 (Documentation & Surface Map)**:
  - Update `README.md` Quickstart and Configure sections (zero-YAML auto-bootstrap, `:connect` / `i`, interactive `kais init`, `0600` `credentials.yaml`, Vertex AI ADC, `kais doctor`).
  - Update `docs/FEATURE-MAP.md` with Milestone `021` onboarding, `:connect`, `credentials.yaml`, and Vertex AI surfaces.
  - Update `docs/plans/00-ROADMAP.md` Milestone `021` row upon completion (`docs/INDEX.md` regenerated via `make docs-index`).
- [x] **Step 4.4 (Full Proof & Binary Budget Verification)**:
  - Run `make format && make docs-index && make verify && make eval && make check-bands`.
  - Run `make build-cli` (`darwin/arm64`) and `GOOS=linux GOARCH=amd64 CGO_ENABLED=0` static `kais-cli` build, confirming both binaries are strictly `< 36,700,160` bytes (`35 MiB`), plus `make build`.
  - Run `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main`.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| `.golangci.yml` `depguard` or package-cycle violation (`Rule 1/2/3`, `tui_boundary`, `cmd_boundary`, `orchestrator <-> agent`) | High | Keep `internal/tui` decoupled behind `tui.KopilotConnector` -> `*orchestrator.Orchestrator`; keep `Orchestrator` decoupled from `pkg/agent` behind `engine.KopilotUpserter`; keep `pkg/config` decoupled from `pkg/agent` behind `LoadOptions.VertexProbe` and `InitOptions.Probe`; enforce `firewall_test.go` + `make lint`. |
| `bin/kais-cli` exceeds `35 MiB` (`36,700,160` bytes) or breaks `CGO_ENABLED=0` | High | Zero new external Go modules (only promote already-linked `cloud.google.com/go/auth` in `kaiscore/go.mod`; `golang.org/x/term` is already direct); verify both `darwin/arm64` (`make build-cli`) and `linux/amd64` static builds stay `< 35 MiB`. |
| `OverlayConnect` `bubbles/v2` `textinput.View()` causes `-race` data race inside `Model.View()` | High | Snapshot all `textinput.View()` strings inside `syncLayoutAndCaches()` during `Model.Update`, keeping `Model.View()` strictly pure and verified under `go test -race`. |
| Symlink / TOCTOU / wide-permission attack on `credentials.yaml` or `~/.config/kais` | Critical | Replicate `WriteStarterConfig` `os.Lstat` regular-file/dir checks before and after `CreateTemp + Chmod(0600) + Sync + Close + Rename`; fail closed in `LoadCredentials` on symlinks or `mode.Perm()&0o077 != 0`. |
| Dynamic GCP OAuth tokens evict saved API keys from `ExactSecretRing` (`16` slots) | Critical | Add non-evicting `Scrubber.RegisterStaticSecret` for `APIKeys` and `FallbackSecrets` (`len >= 8`), plus `doctor.collectDoctorSecrets` merging `FallbackSecrets`. |
| `--airgapped` bypassed by `ProviderVertex` with local `BaseURL` or `OLLAMA_HOST` pointing to metadata IP | Critical | Reject `ProviderVertex` unconditionally in `validateAirgappedProfiles` and `airgapCheck` regardless of `BaseURL` (**I1**); validate `OLLAMA_HOST` via `IsAllowedAirgappedHost` + dial-time IP guard (`169.254.169.254` blocked). |
| `genai@v1.79.1` Vertex AI sends unauthenticated HTTP or rejects `Credentials != nil && APIKey != ""` | High | Explicitly clear `APIKey: ""` and inject `auth.NewCredentials` wrapping `gcpAuthProvider` alongside dial-guarded `HTTPClient`; handle `location: "global"` (`aiplatform.googleapis.com`) vs regional (`<loc>-aiplatform.googleapis.com`) in probe (**I2**) and `buildGoogleSearchTool` (**I3**). |
| Partial disk state on `:connect` save/swap failure or secret leak to subprocess/MCP | High | Probe before writing; snapshot-and-restore `credentials.yaml` + `kais.yaml` on `UpsertProfile`/`UpsertAndActivateKopilot` failure (**I6**); never `os.Setenv` `FallbackSecrets` and exclude from `buildMinimalLocalExecEnv`, `buildBaselineStdioEnv`, and `resolveMCPUserSecret`. |
| Regressing existing `RenderHelpCommands` 34-line ceiling, `MatchPalette("co")`, or non-TTY `kais init` tests | Medium | Preserve exact `cols`-before-`copy` ranking and compact `CategoryAIAndPolicy` help lines (**I7**); gate interactive `init` strictly on `isTTY() && !nonInteractive` (**I8**). |

---

## 5. Proof of Correctness & Harness

- [x] **Docs & Chain**: `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main` exits `0`.
- [x] **Full Verification**: `make verify` exits `0` (docs chain, `INDEX.md`, directives, feature map, syntax, `go vet`, `golangci-lint`, `go test -race`, zero `TODO:`/`FIXME:`).
- [x] **Race-Clean Tests**: `make test` exits `0` (`-race` across all root and `kaiscore` packages).
- [x] **AI Evals**: `make eval` exits `0` (`47+` evals passing, Tier 3 SHA-256 lock valid, zero deprecated model slugs or path leaks).
- [x] **Cross-Arch Static Build & Binary Budget**: `make build-cli` (`darwin/arm64`), `GOOS=linux GOARCH=amd64 CGO_ENABLED=0` `kais-cli` (both `< 36,700,160` bytes / `35 MiB`), and `make build` all exit `0`.

---

## 6. Validation Carry-Over (Confirmed Importants → Tests)

Per `docs/REVIEW.md` Pre-Implementation Validation Gate, every confirmed `Important` finding from Stage 2 Spec Validation (`#11`) maps to a named Red -> Green test that must pass before `status: shipped`:

| Finding ID | Review Round | Step | Test Name | Status |
| :--- | :--- | :--- | :--- | :--- |
| `I1` | R2 (`spec-reviewer`) | Step 2.1 | `TestAirgapCheckAndModelManagerRejectVertexEvenWithLocalBaseURL` (`kaiscore/pkg/agent/agent_test.go`, `manager_test.go`) | [x] |
| `I2` | R2 (`spec-reviewer`) | Step 2.1 | `TestBuildProviderProbeSpecVertexGlobalAndRegionalEndpoints` (`kaiscore/pkg/agent/agent_test.go`) | [x] |
| `I3` | R2 (`spec-reviewer`) | Step 2.1 | `TestBuildGoogleSearchToolSupportsProviderVertexWithoutAPIKey` (`kaiscore/pkg/agent/agent_test.go`) | [x] |
| `I4` | R2 (`spec-reviewer`) | Step 2.1 / 4.1 | `TestModelManagerAndCLIMergeFallbackSecretsAndVertexReadiness` (`kaiscore/pkg/agent/manager_test.go`, `kaiscore/cmd/kais-cli/cli_test.go`) | [x] |
| `I5` | R2 (`spec-reviewer`) | Step 4.1 | `TestRunTUIVertexAutoBootstrapDetectsGKEContext` (`cmd/kais-tui/root_test.go`) | [x] |
| `I6` | R2 (`spec-reviewer`) | Step 3.1 | `TestConnectKopilotSaveFailureReportsErrorWithoutCorruptingFiles` (`kaiscore/pkg/orchestrator/orchestrator_test.go`) | [x] |
| `I7` | R2 (`spec-reviewer`) | Step 3.2 | `TestCommandPaletteConnectPreservesCoOrderAndHelpCeiling` (`internal/tui/commands_test.go`) | [x] |
| `I8` | R2 (`spec-reviewer`) | Step 3.2 / 4.1 | `TestUnconfiguredWelcomeCardAndNonInteractiveInitParity` (`internal/tui/model_test.go`, `cmd/kais-tui/root_test.go`, `kaiscore/cmd/kais-cli/cli_test.go`) | [x] |
| `I9` | R1 Plan (`spec-reviewer`) | Step 3.1 | `TestConnectKopilotActivationFailureRemovesNewlyCreatedFiles` (`kaiscore/pkg/orchestrator/orchestrator_test.go`) | [x] |
| `I10` | R1 Plan (`spec-reviewer`) | Step 2.1 | `TestModelManagerCloneAndUpsertFallbackSecretsRaceFree` (`kaiscore/pkg/agent/manager_test.go`) | [x] |
