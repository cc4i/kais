---
slug: kopilot-zero-friction-onboarding
kind: intent
status: accepted
---

# Intent: Zero-Friction Kopilot Onboarding, In-TUI :connect & Safe Credential Store (Milestone 021)

**Author**: @cc4i  
**Date**: 2026-12-12  
**Status**: Accepted (2026-12-12)  
**Target Milestone**: Post-v0.8 / Kopilot Onboarding (`021` — Zero-Friction Kopilot Setup, `:connect` & Safe Credential Store)

---

## 1. Problem Statement

- **Current State**: `kais` launches immediately in Tier-0 deterministic mode with zero configuration and supports opt-in ambient bootstrap (`applyAutoBootstrap` in `kaiscore/pkg/config/loader.go`), a static `kais init` writer (`WriteStarterConfig`), and `kais doctor`.
- **User Pain / Friction**: Five concrete gaps block a fast, low-friction post-install Kopilot setup after `brew install cc4i/tap/kais`:
  1. **No in-TUI setup or live reload**: When Kopilot is unconfigured, `internal/tui/kopilot_model.go` displays static muted guidance. Users must quit `kais`, edit shell dotfiles or `kais.yaml`, and relaunch because `ModelManager` (`kaiscore/pkg/agent/manager.go`) loads profiles only at startup.
  2. **Incomplete auto-bootstrap**: `applyAutoBootstrap` (`kaiscore/pkg/config/loader.go`) returns on the first env var match (hiding other available providers from `:models`), skips `OPENAI_API_KEY`, ignores `OLLAMA_HOST`, and picks Ollama's lexicographically first model (`names[0]`), risking selection of embedding-only models (`all-minilm`, `nomic-embed-text`, `bge-*`).
  3. **No durable credential store**: `kais init` writes `apiKeyEnv`-only YAML, so exported API keys vanish in every new terminal tab unless users manually edit `~/.zshrc` or `~/.bashrc`.
  4. **Unused GCP ADC for Vertex AI**: `kaiscore/pkg/agent/gcp_auth.go` already handles pure-Go ADC and `gcloud` token exchange for GCP MCPs, while `BuildModel` (`kaiscore/pkg/agent/models.go`) hardcodes `genai.BackendGeminiAPI` with an API key, forcing GKE engineers who already ran `gcloud auth application-default login` to provision a separate key.
  5. **Quickstart docs lag behind auto-bootstrap**: `README.md` implies users must hand-write `~/.config/kais/kais.yaml` and omits zero-YAML auto-bootstrap, `kais init`, and `kais doctor`.
- **Impact & Urgency**: Backlog UX improvement that drops post-install Kopilot activation to `0` steps when ambient credentials or local Ollama exist, or `~10s` inside the running TUI with zero restart.

---

## 2. Proposed Outcome

- **Layer 1 — Complete Zero-Config Auto-Bootstrap (`0` steps)**:
  - Register all detected ambient providers into `cfg.AI.Profiles` so `:models` can switch between them immediately, using deterministic default priority (`GEMINI_API_KEY`/`GOOGLE_API_KEY` -> `ANTHROPIC_API_KEY` -> `OPENAI_API_KEY` -> local Ollama -> optional Vertex AI ADC).
  - Add `OPENAI_API_KEY` -> `auto-openai` with explicit `baseURL: https://api.openai.com/v1` (avoiding the local Ollama fallback in `kaiscore/pkg/agent/models.go`).
  - Honor loopback/private `OLLAMA_HOST` and filter out embedding-only model families (`*embed*`, `bge-*`, `all-minilm*`, `mxbai-*`, `snowflake-arctic-embed*`) before selecting the default Ollama chat model.
  - Optional GKE zero-key path: Vertex AI Gemini (`genai.BackendVertexAI`) reusing `kaiscore/pkg/agent/gcp_auth.go` ADC when a `gke_*` context or `GOOGLE_CLOUD_PROJECT` + ADC exist.
  - Keep `LoadOptions.AutoBootstrap = false` by default for hermetic tests and offline CLI commands; keep `--airgapped` blocking all cloud providers.

- **Layer 2 — In-TUI `:connect` (alias `:setup`) Overlay & Live Hot-Activation (`~10s`, zero restart)**:
  - Replace dead unconfigured copy in `internal/tui/kopilot_model.go` with an actionable welcome card (`i` or `:connect` opens `OverlayConnect` in `internal/tui/overlay_model.go`).
  - Minimal 3-step keyboard flow:
    1. Provider picker (`Gemini`, `Claude`, `OpenAI / Compatible`, `Local Ollama`, optional `Vertex AI`) with smart-paste key-prefix auto-detection (`AIza...`, `sk-ant-...`, `sk-...`) and manual override.
    2. Masked `textinput.EchoPassword` credential input or auto-scanned Ollama `/api/tags` model picker plus editable default model (`gemini-3.8-flash`, `claude-sonnet-5`, etc.).
    3. Live 3-second SSRF-guarded authenticated probe (`CheckConfiguredModelsWithKeys`), atomic persistence, and runtime hot-swap via a new `ModelManager.UpsertAndActivateKopilot` seam so Kopilot activates live without restarting `kais`.

- **Layer 3 — Interactive `kais init` Parity, Secret-Free `kais.yaml` & `0600` Credential Store**:
  - Separate symlink-safe `0600` `~/.config/kais/credentials.yaml` inside the `0700` config directory (`os.Lstat` regular-file verification, atomic temp+`Sync`+`Rename`, mirroring `WriteStarterConfig`). Stores `ENV_NAME: secret` pairs while `kais.yaml` stays 100% secret-free (`apiKeyEnv` names only under `kais.v1alpha1.json`).
  - Strict precedence: `explicit test/CLI APIKeys overrides` > `process env vars` > `credentials.yaml` (`FallbackSecrets`, separate from `APIKeys` overrides in `kaiscore/pkg/agent/decision.go` so shell `export` always overrides saved keys).
  - Register all loaded secrets in `redact.Scrubber.RegisterExactSecret` and `doctor` `collectDoctorSecrets`, and keep them excluded from `run_local_command` and stdio MCP subprocess environments.
  - Upgrade `kais init` and `kais-cli init` to run the same 3-step interactive prompt via `golang.org/x/term.ReadPassword` on a TTY, preserving static starter YAML under `--non-interactive` or piped stdin.
  - Update `README.md` Quickstart and Configure sections to document zero-YAML auto-bootstrap, `:connect`, interactive `kais init`, and `kais doctor`.

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Fresh `brew install cc4i/tap/kais` users, daily Kubernetes SREs, air-gapped operators, and GKE engineers using `gcloud` ADC.
- **Affected Systems / Services**: `kaiscore/pkg/config/` (`loader.go`, `config.go`, new `credentials.go`), `kaiscore/pkg/engine/contracts.go`, `kaiscore/pkg/agent/` (`models.go`, `decision.go`, `manager.go`, `gcp_auth.go`), `kaiscore/pkg/doctor/doctor.go`, `kaiscore/pkg/orchestrator/`, `kaiscore/cmd/kais-cli/root.go`, `internal/tui/` (`kopilot_model.go`, `overlay_model.go`, new `overlay_connect.go`, `keymap.go`, `palette_model.go`), `cmd/kais-tui/root.go`, `README.md`, and `docs/FEATURE-MAP.md`.
- **Third-Party Dependencies**: Zero new external dependencies required for pure-Go `0600` credential store (`golang.org/x/term` and `charm.land/bubbles/v2/textinput` are already in `go.mod`); optional future OS keyring backend if chosen in Stage 2.

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - Zero raw API keys stored in `kais.yaml`.
  - Zero automatic edits to shell dotfiles (`~/.zshrc`, `~/.bashrc`, `config.fish`).
  - `0700` config dir and `0600` regular non-symlink `credentials.yaml`; immediate `RegisterExactSecret` registration in `redact.Scrubber`; zero leakage to `run_local_command` or stdio MCP subprocesses.
  - SSRF-guarded no-redirect 3-second probe before persisting credentials; `--airgapped` strictly blocks cloud providers; `--readonly` and `observe` default policy remain unchanged.
- **Architectural & Build Firewalls**:
  - Preserve all `.golangci.yml` `depguard` rules (`kaiscore_isolation`, `k8s_boundary`, `adk_genai_encapsulation`).
  - Preserve `CGO_ENABLED=0` static builds and `< 35 MB` `kais-cli` binary budget.
  - Keep `config.Load()` pure (`AutoBootstrap: false` default) so tests and offline CLI commands remain hermetic.
- **Performance & Startup UX**:
  - Never gate `kais` startup behind a setup screen; Tier-0 views and `:dash` cockpits remain `0 ms` instant.
  - Keep loopback Ollama probe bounded at `<= 300 ms`.
- **Out of Scope**:
  - Browser OAuth login flows for third-party providers.
  - Storing raw credentials in `kais.yaml` or Kubernetes Secrets.
  - Auto-editing shell rc files.
  - Mandatory first-run setup gates.
  - Cross-machine credential sync.

### Addendum — System 1 Decision Router (`gemini-decision-1`) Onboarding (2026-12-12)

- **Auto-Bootstrap Default-ON**: When `!cfg.Airgapped` and `GEMINI_API_KEY` or `GOOGLE_API_KEY` is detected (process env or `FallbackSecrets`), `applyAutoBootstrap` automatically registers `auto-decision` (`provider: gemini-decision`, `model: gemini-decision-1`, matching `apiKeyEnv`) and sets `cfg.AI.System1Profile = "auto-decision"` (without altering `System2Profile` priority). Users can disable it via `state.yaml` (`routerProfile: "off"`) or `:model router off`.
- **Starter Config Parity**: `starterKaisYAML` (`kais init --non-interactive` / piped stdin) includes `system1Profile: gemini-decision` and a `gemini-decision` profile (`gemini-decision-1`, `GEMINI_API_KEY`).
- **Interactive Setup (`kais init` & `:connect`)**: Both `RunInteractiveInit` and in-TUI `OverlayConnect` support System 1 (`gemini-decision-1`) when `!airgapped` — defaulting **ON** (`[Y/n]`) for Gemini (including `AIza...` smart-paste) and **OFF** (`[y/N]`) for non-Gemini providers, plus a standalone `Gemini Decision Router (S1)` option in `:connect`. If enabled without an existing Gemini key, users can enter a masked `GEMINI_API_KEY` (probed and saved to `0600` `credentials.yaml` + `connect-decision` in `kais.yaml` with full atomic rollback on error) and hot-activate it live via `UpsertAndActivateRouter`.

---

## 5. Open Questions & Assumptions (Resolved 2026-12-12)

1. **Credential persistence backend [RESOLVED — A1]**: Pure-Go `0600` `~/.config/kais/credentials.yaml` only (`CGO_ENABLED=0`, SSH-safe, zero macOS re-sign keychain prompts or Linux D-Bus dependencies).
2. **Vertex AI ADC auto-auth scope [RESOLVED — A2]**: Include Vertex AI Gemini (`genai.BackendVertexAI` reusing `kaiscore/pkg/agent/gcp_auth.go` ADC) in Milestone `021`.
3. **Delivery slicing [RESOLVED — A3]**: Ship all three layers together (Layer 1 expanded auto-bootstrap, Layer 2 in-TUI `:connect` + live hot-activation, Layer 3 interactive `kais init` + `credentials.yaml` + `README.md` Quickstart/Configure sync).
4. **In-TUI trigger UX [RESOLVED — A4]**: Both `:connect` (with `:setup` alias) AND pressing `i` when Kopilot is unconfigured open `OverlayConnect`; `Tab` (`ActionSwitchFocus`) and `Ctrl+T` (`ActionToggleDrawer`) remain available to focus/toggle the Kopilot drawer.
5. **Default OpenAI model slug [RESOLVED — 5.5]**: Use canonical active flagship slug `gpt-5.4` (`DefaultAutoOpenAIModel = "gpt-5.4"`) with `DefaultOpenAIBaseURL = "https://api.openai.com/v1"` when auto-bootstrapping `OPENAI_API_KEY` (verified permitted by `evals/run_evals.py` `DEPRECATED_MODEL_RE`).
6. **Stage 2 handoff gate [RESOLVED — A5]**: Stop at Stage 2 spec (`status: draft`) for explicit human design approval before creating any `docs/plans/*` artifact or modifying Go code.

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Approved (2026-12-12 by @cc4i — Locked Decisions A1–A5 and 5.5)
- **Ready for Stage 2 (Design)**: [`docs/specs/2026-12-12-kopilot-zero-friction-onboarding-design.md`](../specs/2026-12-12-kopilot-zero-friction-onboarding-design.md)
