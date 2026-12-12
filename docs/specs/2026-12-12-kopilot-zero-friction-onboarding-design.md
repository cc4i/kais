---
slug: kopilot-zero-friction-onboarding
kind: spec
status: approved
parent: docs/intent/2026-12-12-kopilot-zero-friction-onboarding-intent.md
---

# Spec: Zero-Friction Kopilot Onboarding, In-TUI :connect & Safe Credential Store (Milestone 021)

**Linked Intent**: [`docs/intent/2026-12-12-kopilot-zero-friction-onboarding-intent.md`](../intent/2026-12-12-kopilot-zero-friction-onboarding-intent.md)  
**Author**: @cc4i / Antigravity (Stage 2 Design)  
**Date**: 2026-12-12  
**Status**: Approved (2026-12-12)  

---

## 1. Overview & Scope

- **Summary**: Deliver zero-friction Kopilot (System 2) onboarding across all three layers without compromising `kais`'s `0 ms` Tier-0 startup, `CGO_ENABLED=0` static build, `< 35 MiB` `kais-cli` binary budget, or strict security/firewall guarantees:
  1. **Layer 1 — Complete Zero-Config Auto-Bootstrap (`0` steps)**: Register *all* detected ambient providers (`auto-gemini`, `auto-anthropic`, `auto-openai`, `auto-ollama`, `auto-vertex`) into `cfg.AI.Profiles` using deterministic priority (`GEMINI_API_KEY`/`GOOGLE_API_KEY` -> `ANTHROPIC_API_KEY` -> `OPENAI_API_KEY` -> local Ollama -> optional Vertex AI ADC), honor validated loopback/private `OLLAMA_HOST`, filter embedding-only Ollama models before selecting the default chat model, and support GKE/ADC Vertex AI Gemini (`genai.BackendVertexAI`) via `gcp_auth.go`.
  2. **Layer 2 — In-TUI `:connect` (`:setup`) Modal & Live Hot-Activation (`~10s`, zero restart)**: Replace static unconfigured guidance in `internal/tui/kopilot_model.go` with an actionable welcome card; open `OverlayConnect` on `:connect`, `:setup`, or pressing `i` when Kopilot is unconfigured; run a 3-step flow (provider + smart-paste prefix detection, masked `EchoPassword` key or auto-scanned Ollama model + editable model slug, and 3-second SSRF-guarded no-redirect probe) followed by atomic `0600` persistence, exact-secret scrubber registration, and live `ModelManager.UpsertAndActivateKopilot` runtime hot-swap.
  3. **Layer 3 — Pure-Go `0600` Credential Store, Interactive `kais init` & Quickstart Docs**: Persist API keys in a symlink-safe `0600` `~/.config/kais/credentials.yaml` (`FallbackSecrets`, strictly lower precedence than explicit `APIKeys` test/CLI overrides and process `os.Getenv`), keep `kais.yaml` 100% secret-free (`apiKeyEnv` references only), upgrade TTY `kais init` / `kais-cli init` to the same 3-step interactive flow (preserving static output under `--non-interactive` / piped stdin), extend `doctor` (`collectDoctorSecrets` + Vertex probe), and synchronize `README.md` Quickstart/Configure and `docs/FEATURE-MAP.md`.

- **Resolved Product Decisions (Locked 2026-12-12)**:
  - **A1 (Credential Store)**: Pure-Go `0600` `~/.config/kais/credentials.yaml` only (`CGO_ENABLED=0`, SSH-safe, zero OS keychain or `cgo` dependencies).
  - **A2 (Vertex AI ADC Scope)**: Include Vertex AI Gemini (`genai.BackendVertexAI` via `kaiscore/pkg/agent/gcp_auth.go`) in Milestone `021`.
  - **A3 (Delivery Slicing)**: Ship Layers 1, 2, and 3 together in Milestone `021`.
  - **A4 (In-TUI Trigger UX)**: `:connect` (alias `:setup`) AND pressing `i` when Kopilot is unconfigured open `OverlayConnect`; `Tab` (`ActionSwitchFocus`) and `Ctrl+T` (`ActionToggleDrawer`) remain available to focus or toggle the Kopilot drawer.
  - **5.5 (Canonical OpenAI Default Model Slug)**: `gpt-5.4` (`DefaultAutoOpenAIModel = "gpt-5.4"`, `DefaultOpenAIBaseURL = "https://api.openai.com/v1"`).
  - **A5 (Stage 2 Gate)**: Spec remains at `status: draft` for explicit human design approval before Stage 2b planning or Go implementation.

- **Target Users**: Fresh `brew install cc4i/tap/kais` users, SSH/headless operators, daily Kubernetes SREs switching between multiple LLM providers, air-gapped operators running local Ollama, and GKE engineers authenticated via `gcloud auth application-default login`.

- **In Scope**:
  - `kaiscore/pkg/config/`: `DefaultAutoOpenAIModel`, `DefaultOpenAIBaseURL`, `DefaultAutoVertexModel`, `DefaultAutoVertexLocation`, `Config.FallbackSecrets`, `credentials.yaml` (`LoadCredentials`, `SaveCredentials`), `UpsertProfile`, multi-provider `applyAutoBootstrap`, `OLLAMA_HOST` validation + embedding-model denylist, Vertex AI schema additions (`kais.v1alpha1.json` + `validateAirgappedProfiles`).
  - `kaiscore/pkg/engine/`: `ProviderVertex`, `ModelProfile` (`Project`, `Location`), `KopilotUpserter` / `ConnectRequest` / `ConnectResult` contracts.
  - `kaiscore/pkg/agent/`: `FallbackSecrets` precedence in `resolveProfileAPIKey`, `CheckConfiguredModelsWithSecrets` + single-profile `ProbeModelProfileWithSecrets`, `genai.BackendVertexAI` wiring via `cloud.google.com/go/auth.NewCredentials` + `gcpAuthProvider` + `buildGoogleSearchTool` compatibility + Vertex probe spec, and thread-safe `ModelManager.UpsertAndActivateKopilot`.
  - `kaiscore/pkg/redact/`, `kaiscore/pkg/doctor/`, `kaiscore/pkg/orchestrator/`: Non-evicting static credential registration in `Scrubber`, `FallbackSecrets` in `doctor` (`collectDoctorSecrets` + `checkAIProfiles`), and `Orchestrator.ConnectKopilot` / `ProbeOllamaModels`.
  - `internal/tui/` & `cmd/kais-tui/` & `kaiscore/cmd/kais-cli/`: `OverlayConnect` (`:connect`, `:setup`, `i` when unconfigured), actionable unconfigured Kopilot card, async 3s probe `tea.Cmd`, TTY-gated interactive `init` with `--non-interactive` parity, `README.md`, and `docs/FEATURE-MAP.md`.

- **Out of Scope**:
  - OS Keychain / Secret Service integration (`security`, `libsecret`).
  - Browser OAuth login flows for third-party LLM providers.
  - Storing raw API keys or credentials inside `kais.yaml` or Kubernetes `Secret` objects.
  - Modifying user shell dotfiles (`~/.zshrc`, `~/.bashrc`, `config.fish`).
  - Blocking startup on a mandatory first-run setup wizard.
  - Cross-machine credential synchronization.

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: Layer 1 — Complete Zero-Config Auto-Bootstrap (`0` Steps)
**As a** Kubernetes SRE launching `kais` with ambient environment variables, local Ollama, or GKE ADC  
**I want** `kais` to register all detected providers in deterministic priority order while filtering out non-chat Ollama embedding models  
**So that** Kopilot works immediately on first run and `:models` can switch across every available provider without hand-writing `kais.yaml`.

#### Scenario 1.1: Multi-provider ambient registration and deterministic priority (Happy Path)
```gherkin
Given no "kais.yaml" AI profiles are configured and "LoadOptions.AutoBootstrap" is true
And "--airgapped" is false
And process environment has "OPENAI_API_KEY" and "ANTHROPIC_API_KEY" set, and local Ollama responds on "127.0.0.1:11434/api/tags" with ["nomic-embed-text:latest", "gemma-4-26b-a4b-it"]
When "config.Load" runs
Then "cfg.AI.Profiles" registers ALL detected providers:
  | profile        | provider      | model            | apiKeyEnv         | baseURL                      |
  | auto-anthropic | anthropic     | claude-sonnet-5  | ANTHROPIC_API_KEY |                              |
  | auto-openai    | openai-compat | gpt-5.4          | OPENAI_API_KEY    | https://api.openai.com/v1    |
  | auto-ollama    | openai-compat | gemma-4-26b-a4b-it |                 | http://127.0.0.1:11434/v1    |
And "cfg.AI.DefaultProfile" and "cfg.AI.System2Profile" are set to "auto-anthropic" (following priority: auto-gemini -> auto-anthropic -> auto-openai -> auto-ollama -> auto-vertex)
And "auto-ollama" skips "nomic-embed-text:latest" and selects "gemma-4-26b-a4b-it"
```

#### Scenario 1.2: `--airgapped` blocks cloud auto-bootstrap and `OLLAMA_HOST` SSRF is rejected (Unauthorized & Forbidden Path)
```gherkin
Given no "kais.yaml" AI profiles exist and "LoadOptions.AutoBootstrap" is true
And "GEMINI_API_KEY", "ANTHROPIC_API_KEY", "OPENAI_API_KEY", and "GOOGLE_CLOUD_PROJECT" are set
And "OLLAMA_HOST" is set to "http://169.254.169.254:11434"
When "config.Load" runs with "Airgapped: true"
Then zero cloud profiles ("auto-gemini", "auto-anthropic", "auto-openai", "auto-vertex") are registered
And "ProbeOllamaTagsURL" rejects the cloud metadata host without dialing "169.254.169.254"
And Kopilot starts cleanly in Tier-0 mode with "0 ms" blocking
```

#### Scenario 1.3: Ollama embedding-only tags and `OLLAMA_HOST` boundary normalization (Malformed / Boundary Path)
```gherkin
Given local Ollama "/api/tags" returns only ["all-minilm:l6-v2", "bge-large:latest", "mxbai-embed-large:latest", "snowflake-arctic-embed:latest"]
When "ProbeOllamaTagsURL" evaluates the model list
Then all embedding-family models are excluded by the denylist
And "ProbeOllamaTagsURL" returns ("", false) rather than selecting an embedding model for chat
When "OLLAMA_HOST" is set to "localhost:11434" (scheme-less) or "http://127.0.0.1:11434/"
Then "ResolveOllamaTagsURL" normalizes it to a validated loopback "/api/tags" URL and sets matching "/v1" "BaseURL" on "auto-ollama"
```

#### Scenario 1.4: Explicit `kais.yaml` profiles disable auto-bootstrap and Ollama timeout degrades silently (Downstream Failure Path)
```gherkin
Given "kais.yaml" defines at least one entry in "ai.profiles"
When "config.Load" runs with "AutoBootstrap: true"
Then "applyAutoBootstrap" performs zero env lookups and zero Ollama HTTP probes
When no profiles exist and local Ollama does not respond within "300 ms"
Then "DefaultOllamaProbe" cancels cleanly at "300 ms", emits no fatal error, and allows Tier-0 startup
```

---

### Story 2: Layer 2 — In-TUI `:connect` (`:setup`) & `i`-When-Unconfigured Modal + Live Hot-Activation
**As a** user who installed `kais` without setting shell environment variables  
**I want** pressing `i` when Kopilot is unconfigured or running `:connect` / `:setup` to guide me through connecting a model and hot-activating Kopilot immediately  
**So that** I can start asking natural-language questions within ~10 seconds without restarting `kais`.

#### Scenario 2.1: `:connect` / `i` opens `OverlayConnect`, smart-detects pasted key, probes in 3s, persists `0600`, and hot-activates Kopilot (Happy Path)
```gherkin
Given Kopilot is unconfigured ("isKopilotLabelUnconfigured(m.activeKopilotLabel())" is true)
And focus is on the resource canvas ("FocusCanvas")
When the operator presses "i" (or runs ":connect" or ":setup" in the command palette)
Then "OverlayConnect" opens on Step 1 showing the provider list (Gemini, Claude, OpenAI / Compatible, Local Ollama, Vertex AI)
When the operator pastes an Anthropic key "sk-ant-api03-example" in Step 1 or Step 2
Then the smart-paste detector selects provider "Claude" and pre-fills the masked "EchoPassword" input with default model "claude-sonnet-5"
When the operator confirms Step 3 ("Test & Connect")
Then the TUI dispatches an async "tea.Cmd" that registers the key in "redact.Scrubber", runs a 3-second SSRF-guarded no-redirect probe, swaps "ModelManager.UpsertAndActivateKopilot" live, persists the secret to "0600" "credentials.yaml" and secret-free profile to "kais.yaml", and updates "StateStore"
And "OverlayConnect" closes, stale startup "missing API key" notices clear, the header badge updates from "Tier-0 Only" to the active model, and focus moves to "FocusChat" ready for natural-language prompts
```

#### Scenario 2.2: Concurrent AI stream, `--airgapped` cloud connect, and SSRF redirect probe are blocked (Unauthorized & Forbidden Path)
```gherkin
Given an active Kopilot stream is running ("m.aiStreaming == true")
When the operator runs ":connect" or ":setup"
Then kais rejects activation with "AI stream active — press Ctrl-C to cancel first"
Given "kais" was started with "--airgapped"
When the operator opens "OverlayConnect"
Then cloud providers ("Gemini", "Claude", "OpenAI", "Vertex AI") and non-loopback/non-private custom OpenAI endpoints are disabled and fail closed if submitted
And any probe HTTP response returning a 3xx redirect ("http.ErrUseLastResponse") or resolving to cloud metadata IPs ("169.254.169.254", "fd00:ec2::254") is aborted immediately
```

#### Scenario 2.3: Empty/oversized paste, pressing `i` when already configured, and `:connect` cancel keep workspace intact (Malformed / Boundary Path)
```gherkin
Given Kopilot is already configured and active
When the operator presses "i" on "FocusCanvas"
Then focus moves directly to "FocusChat" without opening "OverlayConnect"
Given "OverlayConnect" is open on Step 2
When the operator pastes input exceeding "MaxInputPasteBytes" (4096 bytes) or containing newlines/control characters
Then "insertSingleLinePaste" strips newlines/control characters and truncates safely to 4096 bytes
When the operator presses "Esc" at any step (including while a probe is in-flight)
Then any active "connectCancel" context is canceled, zero files are written, and prior focus and Kopilot state remain untouched
```

#### Scenario 2.4: Failed 3s probe or `UpsertAndActivateKopilot` error rolls back cleanly with sanitized feedback (Downstream Timeout / Failure Path)
```gherkin
Given a user enters an invalid API key or an unreachable OpenAI-compatible endpoint in "OverlayConnect"
When Step 3 runs the 3-second probe and receives HTTP 401 or hits the 3-second timeout
Then "OverlayConnect" remains open on Step 2/3 with draft fields preserved and displays a sanitized error (containing zero API key bytes or raw credentials in URLs)
And zero bytes are written to "credentials.yaml" or "kais.yaml"
And any previously active Kopilot runtime inside "ModelManager" continues running undisturbed
```

---

### Story 3: Layer 3 — Pure-Go `0600` `credentials.yaml`, Precedence, Secret Scrubbing, Isolation & Interactive `kais init`
**As a** security-conscious SRE running `kais` over SSH or in CI  
**I want** saved API keys stored exclusively in a symlink-safe `0600` `credentials.yaml` that loses to explicit env vars, is scrubbed everywhere, never leaks to subprocesses, and can be set up via interactive `kais init` without breaking non-TTY scripts  
**So that** credentials persist across terminals safely with zero supply-chain or regression risk.

#### Scenario 3.1: Interactive TTY `kais init` writes secret-free `kais.yaml` and `0600` `credentials.yaml` (Happy Path)
```gherkin
Given "kais init" (or "kais-cli init") is invoked on an interactive TTY without "--non-interactive"
When the operator selects provider "OpenAI", enters an API key via "golang.org/x/term.ReadPassword" (no echo), accepts or edits model "gpt-5.4", and the 3s probe succeeds
Then "kais" creates "~/.config/kais" with mode "0700"
And writes "credentials.yaml" atomically with mode "0600" containing only "OPENAI_API_KEY: <key>"
And writes secret-free "kais.yaml" with mode "0600" containing "apiKeyEnv: OPENAI_API_KEY" and zero raw key bytes
```

#### Scenario 3.2: Symlink attack on `credentials.yaml` or config dir is rejected and secrets never leak to subprocesses/MCP (Unauthorized & Forbidden Path)
```gherkin
Given "~/.config/kais/credentials.yaml" or "~/.config/kais" is a symlink or has group/other permissions wider than "0600" / "0700"
When "LoadCredentials" or "SaveCredentials" inspects the path via "os.Lstat"
Then it fails closed with a descriptive permission/symlink error and never follows the symlink or overwrites the target
Given "OPENAI_API_KEY" is loaded from "credentials.yaml" into "FallbackSecrets"
When "run_local_command" spawns "kubectl" or a stdio MCP server spawns or "resolveMCPUserSecret" runs
Then "FallbackSecrets" is never injected into "os.Setenv", subprocess env, or MCP headers
And "redact.Scrubber" and "doctor" "collectDoctorSecrets" scrub the saved key even when 20+ rotated GCP OAuth tokens are subsequently registered
```

#### Scenario 3.3: Non-TTY / `--non-interactive` `kais init` parity and strict secret precedence (Boundary & Precedence Path)
```gherkin
Given "kais init" is invoked with piped stdin or "--non-interactive" (non-TTY)
When the command runs
Then it executes "WriteStarterConfig" with exact existing stdout/flag ("--force") behavior and exits 0 without prompting
Given "credentials.yaml" contains "GEMINI_API_KEY=saved-key" and the shell exports "GEMINI_API_KEY=env-key"
When "resolveProfileAPIKey" resolves credentials for a profile with "apiKeyEnv: GEMINI_API_KEY"
Then "APIKeys" override beats "os.Getenv(\"GEMINI_API_KEY\")" ("env-key"), which beats "FallbackSecrets[\"GEMINI_API_KEY\"]" ("saved-key")
```

#### Scenario 3.4: Interactive `kais init` probe failure or corrupt/insecure `credentials.yaml` degrades safely (Downstream Failure Path)
```gherkin
Given "kais init" runs on a TTY and the 3-second credential probe fails
When the user declines to save anyway or aborts with Ctrl-C
Then "credentials.yaml" and "kais.yaml" are not modified
Given an existing "credentials.yaml" is malformed YAML, contains non-env keys, or fails "os.Lstat" permission checks
When "LoadCredentials" runs
Then "LoadCredentials" fails closed returning "(nil, err)"
And startup callers ("runTUI", "buildOrch", "doctor") catch the non-"ErrNotExist" error, emit a scrubbed startup warning, and fall back to Tier-0 mode with empty "FallbackSecrets" without crashing
```

---

### Story 4: Vertex AI Gemini (`genai.BackendVertexAI`) ADC Resolution, Probe & Docs Parity
**As a** GKE engineer authenticated with `gcloud auth application-default login`  
**I want** Kopilot to auto-bootstrap and support `:connect` for Vertex AI Gemini using pure-Go ADC without requiring an API key, and documentation to reflect all onboarding paths  
**So that** I can use enterprise GCP IAM credentials seamlessly.

#### Scenario 4.1: Vertex AI Gemini auto-bootstrap and `:connect` via `gcpAuthProvider` ADC (Happy Path)
```gherkin
Given "--airgapped" is false and no cloud API keys or local Ollama exist
And active kube context is "gke_my-proj_us-central1_prod" (or "GOOGLE_CLOUD_PROJECT=my-proj") with valid local ADC credentials
When "kais" starts with "AutoBootstrap: true" (or operator picks "Vertex AI" in ":connect")
Then "auto-vertex" is registered with "provider: vertex", "model: gemini-3.8-flash", "project: my-proj", "location: global"
And "BuildModel" constructs a "genai.BackendVertexAI" client authenticated via "gcpAuthProvider" wrapped in "cloud.google.com/go/auth.NewCredentials" with "APIKey: \"\"" and dial-guarded "HTTPClient"
And "buildGoogleSearchTool" and "kais doctor" validate Vertex AI cleanly without requiring an API key
```

#### Scenario 4.2: Vertex AI blocked under `--airgapped` and untrusted ADC files rejected (Unauthorized & Forbidden Path)
```gherkin
Given "--airgapped" is true
When a "kais.yaml" profile sets "provider: vertex" or ":connect" attempts Vertex AI
Then "validateAirgappedProfiles" and "ModelManager" reject the profile with "AirgappedViolationError"
And "gcpAuthProvider" rejects symlinked ADC files or non-Google "token_uri" values before issuing any token
```

#### Scenario 4.3: Vertex AI profile validation & project/location boundaries (Boundary Path)
```gherkin
Given a Vertex AI profile in "kais.yaml" omits "location"
When "config.Load" and "BuildModel" process the profile
Then "location" defaults to "global"
And invalid "project" IDs failing "^[a-z][a-z0-9-]{4,28}[a-z0-9]$" or invalid "location" strings fail schema validation at load time
```

#### Scenario 4.4: Missing ADC or Vertex IAM 403 error surfaces actionable non-secret guidance (Downstream Failure Path)
```gherkin
Given a user selects "Vertex AI" in ":connect" without valid local ADC or with missing "roles/aiplatform.user"
When the 3-second Vertex AI probe fails
Then ":connect" remains open with a sanitized error guiding the user to run "gcloud auth application-default login" and verify IAM permissions, with zero Bearer token bytes exposed
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram (Mermaid)

```mermaid
flowchart LR
  subgraph Entry["CLI & TUI Layer (internal/tui, cmd/kais-tui, kaiscore/cmd/kais-cli)"]
    CLI["kais init / kais-cli init\n(TTY 3-step prompt or --non-interactive static)"]
    TUI["Bubble Tea v2 TUI\n(OverlayConnect via :connect / :setup / i)"]
    NoteTUI["Firewall: tui_boundary\nNo k8s.io, adk, genai, pkg/agent, pkg/k8s"]
  end

  subgraph Core["Pure-Go Engine, Config, Redact & Orchestrator (kaiscore/pkg/...)"]
    Config["pkg/config\n(Load + AutoBootstrap, LoadCredentials/SaveCredentials,\nUpsertProfile, kais.v1alpha1.json)"]
    Engine["pkg/engine\n(ModelProfile, ModelManager, KopilotUpserter)"]
    Redact["pkg/redact\n(Scrubber: non-evicting StaticSecrets + ExactSecretRing)"]
    Orch["pkg/orchestrator\n(ConnectKopilot, ProbeOllamaModels, WorkspaceState)"]
    Doctor["pkg/doctor\n(collectDoctorSecrets + checkAIProfiles w/ FallbackSecrets)"]
    NoteOrch["Firewall: pkg/orchestrator MUST NOT import pkg/agent or pkg/doctor"]
  end

  subgraph Agent["ADK-Go v2 & GenAI Boundary (kaiscore/pkg/agent)"]
    MM["ModelManager\n(UpsertAndActivateKopilot, swapMu + mu)"]
    Probe["ProbeModelProfileWithSecrets / CheckConfiguredModelsWithSecrets\n(3s, CheckRedirect=ErrUseLastResponse, SSRF dial guard)"]
    Build["BuildModel & resolveProfileAPIKey\n(APIKeys > os.Getenv > FallbackSecrets)"]
    GCPAuth["gcpAuthProvider -> auth.NewCredentials\n(BackendVertexAI w/ APIKey=\"\" + dial guard)"]
    NoteAgent["Firewall: Rule 3 adk_genai_encapsulation\nOnly pkg/agent/** imports adk/* or genai/*"]
  end

  subgraph Store["Local Files & External Endpoints"]
    KaisYAML[("~/.config/kais/kais.yaml\n0600 secret-free profiles")]
    CredYAML[("~/.config/kais/credentials.yaml\n0600 regular non-symlink secrets")]
    Ollama["Local Ollama\n127.0.0.1:11434 / OLLAMA_HOST"]
    Cloud["Gemini / Anthropic / OpenAI /\nVertex AI Endpoints"]
  end

  CLI --> Config
  CLI --> Probe
  TUI --> Orch
  TUI --> Config
  Orch --> Engine
  Orch --> Config
  Orch --> Redact
  Doctor --> Config
  Doctor --> Redact
  Orch -.->|"via engine.KopilotUpserter"| MM
  MM --> Probe
  MM --> Build
  Build --> GCPAuth
  Build --> Redact
  Config --> KaisYAML
  Config --> CredYAML
  Config --> Ollama
  Probe --> Cloud
  Probe --> Ollama
  Build --> Cloud
  Build --> Ollama
```

### 3.2 Sequence Diagrams (Complex Flows)

#### 3.2.1 Zero-Config Auto-Bootstrap, `FallbackSecrets` Precedence & Vertex AI ADC Resolution

```mermaid
sequenceDiagram
  autonumber
  actor User
  participant Main as cmd/kais-tui or kais-cli
  participant Cfg as pkg/config (Load + LoadCredentials)
  participant Ollama as Local Ollama (/api/tags)
  participant Scrubber as pkg/redact.Scrubber
  participant MM as pkg/agent.ModelManager / BuildModel
  participant GCP as gcpAuthProvider (ADC / gcloud)

  User->>Main: Launch kais (no kais.yaml or secret-free kais.yaml)
  Main->>Cfg: LoadCredentials(configDir) [os.Lstat regular 0600 check; fails closed on error]
  alt LoadCredentials succeeds (or ErrNotExist)
    Cfg-->>Main: FallbackSecrets (map[envName]secret)
  else Symlink, wide perms, or malformed YAML
    Cfg-->>Main: Error -> caller logs scrubbed startup warning & uses empty FallbackSecrets
  end
  Main->>Cfg: Load(LoadOptions{AutoBootstrap: true, FallbackSecrets, OllamaProbe, VertexProbe})
  Note over Cfg: Load copies opts.FallbackSecrets -> cfg.FallbackSecrets
  alt len(cfg.AI.Profiles) == 0
    Cfg->>Cfg: Check GEMINI_API_KEY/GOOGLE_API_KEY, ANTHROPIC_API_KEY, OPENAI_API_KEY (os.Getenv or FallbackSecrets if !Airgapped)
    Cfg->>Ollama: Resolve OLLAMA_HOST (loopback/private SSRF-guarded, <=300ms, <=64KiB)
    Ollama-->>Cfg: Model tags -> FilterChatOllamaModels (strip embedding families)
    alt !Airgapped and VertexProbe() returns valid GKE/ADC project
      Cfg->>Cfg: Register auto-vertex (provider: vertex, model: gemini-3.8-flash, location: global)
    end
    Cfg-->>Main: Config with ALL detected providers registered + deterministic DefaultProfile
  end
  Main->>Scrubber: RegisterStaticSecrets(FallbackSecrets) [non-evicting]
  Main->>MM: NewModelManager(AIConfig, APIKeys, FallbackSecrets, Scrubber)
  MM->>MM: resolveProfileAPIKey: APIKeys > os.Getenv > FallbackSecrets
  alt Active profile is ProviderVertex and !Airgapped
    MM->>GCP: Resolve project & ADC TokenProvider (regular file / gcloud, no IMDS under airgap)
    GCP-->>MM: cloud.google.com/go/auth.Credentials (Bearer token registered in Scrubber)
    MM->>MM: genai.ClientConfig{Backend: BackendVertexAI, Project, Location, Credentials, HTTPClient}
  else Missing required secret for cloud profile
    MM-->>Main: Return usable Tier-0 *ModelManager + ErrMissingAPIKey ("unconfigured")
  end
```

#### 3.2.2 In-TUI `:connect` (`:setup` / `i`) 3-Step Flow, 3s Probe & Live Hot-Activation

```mermaid
sequenceDiagram
  autonumber
  actor Operator
  participant TUI as internal/tui (Model + OverlayConnect)
  participant Orch as pkg/orchestrator.Orchestrator
  participant Probe as pkg/agent (ProbeProfile / UpsertAndActivateKopilot)
  participant Cfg as pkg/config (SaveCredentials / UpsertProfile)
  participant MM as pkg/agent.ModelManager

  Operator->>TUI: Press "i" (when unconfigured) or ":connect" / ":setup"
  alt m.aiStreaming == true
    TUI-->>Operator: Status error: "AI stream active — press Ctrl-C to cancel first"
  else Idle
    TUI->>TUI: openOverlay(OverlayConnect) -> Step 1 Provider Picker
    opt Local Ollama selected or inspected
      TUI->>Orch: Async tea.Cmd: ProbeOllamaModels(ctx <=300ms)
      Orch-->>TUI: Filtered chat model list (embedding models removed)
    end
    Operator->>TUI: Paste API key (smart-paste auto-detects AIza/sk-ant-/sk-) or select Ollama/Vertex
    Operator->>TUI: Confirm Step 2 (masked EchoPassword input + editable model) -> Step 3 ("Test & Connect")
    TUI->>Orch: Async tea.Cmd(ctx 3s, connectReqID): ConnectKopilot(req)
    Orch->>Orch: Register secret in redact.Scrubber (if non-empty) + guard airgap
    Orch->>Probe: ProbeModelProfileWithSecrets(ctx 3s, profile, airgapped, nil, secretOverride, httpClient)
    Note over Probe: Returns engine.ModelHealth; no redirects (ErrUseLastResponse), SSRF dial guard, scrubbed error
    alt Probe fails or times out or context canceled
      Probe-->>Orch: Sanitized error (0 secret bytes)
      Orch-->>TUI: connectProbeDoneMsg{Err}
      TUI-->>Operator: Keep OverlayConnect open with error + preserved draft (0 files written)
    else Probe succeeds
      Orch->>MM: UpsertAndActivateKopilot(ctx, profile, secretMap) [acquires swapMu, builds newRT before swap]
      alt newRT build fails or activeRT.IsBusy()
        MM-->>Orch: Error (oldRT remains active & untouched)
        Orch-->>TUI: connectProbeDoneMsg{Err}
        TUI-->>Operator: Keep OverlayConnect open with sanitized error (0 files written)
      else newRT swapped & oldRT closed cleanly
        Orch->>Cfg: SaveCredentials(configDir, envMap) [0700 dir, Lstat non-symlink, temp+Sync+Rename 0600]
        Orch->>Cfg: UpsertProfile(configDir, profile, setDefault=true) [secret-free kais.yaml]
        Orch->>Orch: StateStore.SetKopilotProfile + update workspace + resetAgentOutbound()
        Orch-->>TUI: connectProbeDoneMsg{WorkspaceState}
        TUI->>TUI: reconcileWorkspaceState -> closeOverlay -> drawerOpen=true -> FocusChat
      end
    end
  end
```

### 3.3 Data Models & Schemas

#### 3.3.1 `~/.config/kais/credentials.yaml` Format & Storage Contract
- **Path**: `<configDir>/credentials.yaml` (`~/.config/kais/credentials.yaml`, honoring `KAIS_CONFIG_DIR` / `XDG_CONFIG_HOME`).
- **Permissions & Symlink Safety**:
  - Parent directory `<configDir>` MUST be a real directory (not symlink via `os.Lstat`) created/verified with mode `0700`.
  - `credentials.yaml` MUST be a regular non-symlink file (`os.Lstat`, `mode.IsRegular()`), created atomically via `os.CreateTemp` + `Chmod(0o600)` + `Write` + `Sync` + `Close` + re-`Lstat` + `os.Rename`.
  - `LoadCredentials` itself MUST fail closed (`return nil, err`) on symlinks, non-regular files, malformed YAML, invalid env-var keys, or group/world permission bits (`mode.Perm()&0o077 != 0`, strictly enforced on Unix/macOS/Linux); startup callers (`runTUI`, `buildOrch`, `doctor`) treat `os.ErrNotExist` as empty `FallbackSecrets` and downgrade any other error to a scrubbed startup/doctor warning plus empty `FallbackSecrets`.
- **Schema (`yaml` flat map of `ENV_VAR: secret`)**:
```yaml
# kais credential store (0600, pure-Go, never committed or synced to kais.yaml)
GEMINI_API_KEY: "..."
ANTHROPIC_API_KEY: "..."
OPENAI_API_KEY: "..."
```
- **Key Validation**: Only environment variable names matching `^[A-Z_][A-Z0-9_]*$` are accepted when loading or saving; empty values delete the key or are omitted; unknown non-string YAML nodes fail `LoadCredentials`.

#### 3.3.2 Secret-Free `kais.yaml` Schema Updates (`kaiscore/pkg/config/schema/kais.v1alpha1.json`)
Additive secret-free extensions inside `properties.ai.properties.profiles.additionalProperties` (`kais.yaml` NEVER stores raw keys):
```json
{
  "provider": {
    "type": "string",
    "enum": ["gemini-decision", "gemini", "anthropic", "openai-compat", "vertex"]
  },
  "model": { "type": "string", "minLength": 1 },
  "baseURL": { "type": "string", "format": "uri" },
  "apiKeyEnv": { "type": "string", "pattern": "^[A-Z_][A-Z0-9_]*$" },
  "project": { "type": "string", "pattern": "^[a-z][a-z0-9-]{4,28}[a-z0-9]$" },
  "location": { "type": "string", "pattern": "^[a-z0-9-]+$" },
  "fallbackProfile": { "type": "string" }
}
```
- `additionalProperties: false` remains enforced on `ai.profiles.*` so any accidental `apiKey` or `secret` field in `kais.yaml` fails schema validation immediately.

#### 3.3.3 Public Go Contracts & Package Seams
- **`kaiscore/pkg/engine/types.go`**:
  - Add `ProviderVertex = "vertex"` and update `ValidProvider(provider string) bool`.
  - Extend `ModelProfile` with:
    - `Project string` (`json:"project,omitempty" yaml:"project,omitempty"`)
    - `Location string` (`json:"location,omitempty" yaml:"location,omitempty"`)
- **`kaiscore/pkg/engine/contracts.go`**:
  - Define typed connect request/result structs and optional manager/upserter seam (preserving existing `engine.ModelManager` mocks while allowing compile-time verification on `*agent.ModelManager`):
    - `ConnectRequest{Provider, ProfileName, Model, BaseURL, APIKeyEnv, APIKey, Project, Location string}` (note: `APIKey` is transient in-memory only, never serialized in `ViewSpec` or logs).
    - `ConnectResult{Profile ModelProfile, SavedCredentials bool, SavedConfig bool, Workspace WorkspaceState}`.
    - `KopilotUpserter` interface:
      - `ProbeModelProfile(ctx context.Context, profile ModelProfile, fallbackSecrets map[string]string) error`
      - `UpsertAndActivateKopilot(ctx context.Context, profile ModelProfile, fallbackSecrets map[string]string) error`
- **`kaiscore/pkg/config/` (`config.go`, `credentials.go`, `loader.go`)**:
  - Constants: `DefaultAutoOpenAIModel = "gpt-5.4"`, `DefaultOpenAIBaseURL = "https://api.openai.com/v1"`, `DefaultAutoVertexModel = "gemini-3.8-flash"`, `DefaultAutoVertexLocation = "global"`, `CredentialsFileName = "credentials.yaml"`.
  - Add `FallbackSecrets map[string]string` and `VertexProbe func() (project string, ok bool)` to `LoadOptions` (`config.Load` copies `opts.FallbackSecrets` onto `Config.FallbackSecrets` and `applyAutoBootstrap` consults it alongside `os.Getenv` when `opts.AutoBootstrap && len(cfg.AI.Profiles) == 0`, preserving `Load()` hermeticity without importing `pkg/agent` or `cloud.google.com/go/auth`).
  - `Config.FallbackSecrets map[string]string` (`yaml:"-"` / `json:"-"`).
  - `LoadCredentials(configDir string) (map[string]string, error)` (returns empty map + nil when `credentials.yaml` does not exist; fails closed returning `(nil, err)` on symlinks, wide perms, invalid keys, or malformed YAML; callers `runTUI`, `buildOrch`, and `doctor` surface non-`ErrNotExist` errors as scrubbed startup warnings and continue with empty `FallbackSecrets`).
  - `SaveCredentials(configDir string, updates map[string]string) error` (merges updates into existing validated `credentials.yaml` via symlink-safe `0700`/`0600` atomic write).
  - `UpsertProfile(configDir string, profile engine.ModelProfile, setDefault bool) error` (reads/creates secret-free `kais.yaml`, inserts/updates `ai.profiles[profile.Name]`, sets `defaultProfile` and `system2Profile` if `setDefault`, validates against `kais.v1alpha1.json`, and writes atomically `0600`).
  - `FilterChatOllamaModels(models []string) []string` and `ResolveOllamaTagsURL() (tagsURL string, baseURL string, ok bool)`.
- **`kaiscore/pkg/agent/` (`manager.go`, `runtime.go`, `decision.go`, `models.go`, `gcp_auth.go`, `search.go`)**:
  - Add `FallbackSecrets map[string]string` to `ModelManagerConfig`, `RuntimeConfig`, and `DecisionConfig`, cloned cleanly in `cloneManagerConfig`.
  - Protect `m.cfg.AIConfig`, `m.cfg.APIKeys`, and `m.cfg.FallbackSecrets` reads/writes with `m.mu` inside `ListModels()`, `runtimeConfigForProfile()`, and `UpsertAndActivateKopilot()`.
  - Add in `runtime.go` (alongside `CheckConfiguredModelsWithKeys`):
    - `CheckConfiguredModelsWithSecrets(ctx context.Context, aiCfg config.AIConfig, airgapped bool, apiKeys map[string]string, fallbackSecrets map[string]string, httpClient *http.Client) []engine.ModelHealth`
    - `ProbeModelProfileWithSecrets(ctx context.Context, profile engine.ModelProfile, airgapped bool, apiKeys map[string]string, fallbackSecrets map[string]string, httpClient *http.Client) engine.ModelHealth`
- **`kaiscore/pkg/doctor/doctor.go`**:
  - Add `FallbackSecrets map[string]string` and `CredentialsErr error` (if startup load failed) to `doctor.Options`; merge `FallbackSecrets` into `collectDoctorSecrets` and pass `FallbackSecrets` to `agent.CheckConfiguredModelsWithSecrets` inside `checkAIProfiles`.
- **`kaiscore/pkg/orchestrator/orchestrator.go` & `internal/tui/dispatcher.go`**:
  - Add `ConfigDir string`, `Airgapped bool`, `FallbackSecrets map[string]string`, `OllamaProbe func(context.Context) ([]string, error)` to `orchestrator.Dependencies` (or narrow config callback) and implement `tui.KopilotConnector` on `*orchestrator.Orchestrator`:
    - `ProbeOllamaModels(ctx context.Context) ([]string, error)`
    - `ConnectKopilot(ctx context.Context, req engine.ConnectRequest) (engine.ConnectResult, error)`
- **`internal/tui/` (`keymap.go`, `overlay_model.go`, `overlay_connect.go`, `kopilot_model.go`, `commands.go`, `palette_model.go`, `canvas_model.go`, `model.go`, `stream.go`)**:
  - `OverlayConnect` added to `OverlayKind` (`keymap.go`), routed in `ResolveKey` & `ResolveOverlayKeyWithSearch` before focus switching (preserving global `Ctrl+C` / `Ctrl+L`).
  - `ConnectOverlayState` owned by `OverlayModel`, snapshotting `textinput.Model` views inside `syncLayoutAndCaches()` so `Model.View()` remains strictly pure and race-free.
  - `Model` tracks `connectReqID uint64` and `connectCancel context.CancelFunc` (canceled in `cancelBothLanes` and on `OverlayConnect` close).

### 3.4 Exact Go, CLI, TUI & Security Contracts

#### 3.4.1 Canonical Model Defaults, Provider Priority & Smart-Paste Prefix Rules
1. **Default Provider Priority (`applyAutoBootstrap`)**:
   When `opts.AutoBootstrap == true && len(cfg.AI.Profiles) == 0`, detect and register **all** available providers (never short-circuiting on the first hit), setting `DefaultProfile` and `System2Profile` to the highest-priority detected profile:
   1. `auto-gemini` (`GEMINI_API_KEY` or `GOOGLE_API_KEY` in env or `FallbackSecrets`, if `!Airgapped`): `provider: gemini`, `model: gemini-3.8-flash`.
   2. `auto-anthropic` (`ANTHROPIC_API_KEY` in env or `FallbackSecrets`, if `!Airgapped`): `provider: anthropic`, `model: claude-sonnet-5`.
   3. `auto-openai` (`OPENAI_API_KEY` in env or `FallbackSecrets`, if `!Airgapped`): `provider: openai-compat`, `model: gpt-5.4`, `baseURL: https://api.openai.com/v1`.
   4. `auto-ollama` (local Ollama probe via `OLLAMA_HOST` or `127.0.0.1:11434`, `<= 300 ms`): `provider: openai-compat`, `model: <first sorted non-embedding chat model>`, `baseURL: <resolved /v1 URL>`.
   5. `auto-vertex` (only if `!Airgapped` and `opts.VertexProbe` returns valid GCP project + local ADC): `provider: vertex`, `model: gemini-3.8-flash`, `project: <project>`, `location: global`.
2. **Ollama Embedding-Model Denylist & `OLLAMA_HOST` Validation**:
   - `FilterChatOllamaModels` sorts candidate model names lexicographically and excludes any name (case-insensitive, stripping `:tag` suffix as well as checking full string) matching:
     - Contains `embed` (`*embed*`, e.g., `nomic-embed-text`, `qwen3-embedding`, `mxbai-embed-large`)
     - Prefix `bge-` (`bge-large`, `bge-m3`)
     - Prefix `all-minilm` (`all-minilm:l6-v2`)
     - Prefix `mxbai-`
     - Prefix `snowflake-arctic-embed`
   - `OLLAMA_HOST`: if set, parse host/port (prepending `http://` when scheme-less), validate host via `IsAllowedAirgappedHost` (loopback or RFC1918/ULA private host, rejecting `IsCloudMetadataHost` and non-http/https schemes), and perform dial-time IP validation inside `ProbeOllamaTagsURL` (`<= 300 ms`, `<= 64 KiB` body, `CheckRedirect` returning `http.ErrUseLastResponse`).
3. **Smart-Paste Key-Prefix Auto-Detector (UI & CLI)**:
   - `sk-ant-` -> `anthropic` (`ANTHROPIC_API_KEY`, default `claude-sonnet-5`)
   - `AIza` -> `gemini` (`GEMINI_API_KEY`, default `gemini-3.8-flash`)
   - `sk-` (when not `sk-ant-`) -> `openai-compat` (`OPENAI_API_KEY`, default `gpt-5.4`, `baseURL: https://api.openai.com/v1`)
   - Users can always manually override provider, `baseURL` (for OpenAI-compatible endpoints like Groq/Together/vLLM), `apiKeyEnv`, and model slug before Step 3.

#### 3.4.2 Secret Precedence, Redaction & Process Isolation
- **Strict 3-Tier Precedence (`resolveProfileAPIKey`)**:
  1. Explicit `APIKeys` map (CLI/test overrides) — highest precedence.
  2. Live process environment `os.Getenv(envName)` (plus `GOOGLE_API_KEY` fallback when `envName == "GEMINI_API_KEY"`).
  3. `FallbackSecrets[envName]` (from `0600` `credentials.yaml`, plus `GOOGLE_API_KEY` fallback when `envName == "GEMINI_API_KEY"`) — lowest precedence.
- **Non-Evicting Scrubber Protection (`kaiscore/pkg/redact/scrub.go`)**:
  - `ExactSecretRing` currently caps at `maxExactSecretRingSize = 16` FIFO slots, which could evict static `credentials.yaml` API keys when rotating GCP OAuth tokens call `RegisterExactSecret`. Add a dedicated mutex-protected `staticSecrets` slice/set (e.g. `RegisterStaticSecret(secret string)` called for `APIKeys` and `FallbackSecrets` with `len >= 8`) that is never evicted by dynamic token ring rotations, while preserving built-in regex scrubbing (`AIza...`, `sk-ant-...`, `sk-...`).
- **Zero Leakage to Subprocesses & MCP**:
  - `credentials.yaml` secrets MUST NEVER be passed to `os.Setenv`.
  - `run_local_command` (`buildMinimalLocalExecEnv`) and stdio MCP (`buildBaselineStdioEnv` / `isBlockedMCPEnv`) continue using strict minimal allowlists, and `resolveMCPUserSecret` (`kaiscore/pkg/agent/mcp.go`) MUST NOT read `FallbackSecrets`.

#### 3.4.3 Vertex AI Gemini (`genai.BackendVertexAI`) Contract
- **`BuildModel` (`kaiscore/pkg/agent/models.go`)**:
  - For `ProviderVertex`, require `!airgapped`, valid `profile.Project` (`IsValidGCPProjectID`), and `location` (default `"global"` if empty).
  - Reuse `gcpAuthProvider` (`kaiscore/pkg/agent/gcp_auth.go`) wrapped in `cloud.google.com/go/auth.NewCredentials(&auth.CredentialsOptions{TokenProvider: ...})` so all tokens come through `gcpAuthProvider`'s `os.Lstat` non-symlink ADC check, `gcloud` fallback, singleflight + 30s cooldown, no-redirect dial guard, and `Scrubber.RegisterExactSecret`—and never dial GCE metadata when `--airgapped` is true.
  - Set `genai.ClientConfig{Backend: genai.BackendVertexAI, Project: project, Location: location, Credentials: creds, HTTPClient: guardedClient, APIKey: ""}` (explicitly leaving `APIKey == ""` because `google.golang.org/genai@v1.79.1` rejects `Credentials != nil && APIKey != ""`, and providing `Credentials` ensures `genai` attaches OAuth middleware even when custom `HTTPClient` is non-nil).
- **Google Search & Probe Compatibility**:
  - `buildGoogleSearchTool` (`kaiscore/pkg/agent/search.go`) treats `ProviderVertex` alongside `ProviderGemini` without failing on missing `APIKey`.
  - `buildProviderProbeSpec` (`kaiscore/pkg/agent/decision.go`) probes `ProviderVertex` against the Vertex AI models/publisher endpoint using `gcpAuthProvider` Bearer auth (`<= 3s`, no redirects, SSRF dial guard, scrubbed errors).
  - `validateAirgappedProfiles` (`kaiscore/pkg/config/loader.go`) explicitly rejects `ProviderVertex` with `AirgappedViolationError` whenever `Airgapped == true`.

#### 3.4.4 TUI `OverlayConnect`, Palette & Key Routing Contracts
- **Command Palette & Help (`internal/tui/commands.go`)**:
  - Register `connect` (aliases `["setup"]`, `CategoryAIAndPolicy`) in `commandSpecs`.
  - Preserve `MatchPalette("co", ...)` ranking (`cols` ahead of `copy`) and keep `RenderHelpCommands(theme, 40, 34)` compact enough that `refgrant` and `sneg` remain within the 34-line ceiling asserted by `commands_test.go`.
- **`i` When Unconfigured & Unconfigured Card (`canvas_model.go`, `kopilot_model.go`)**:
  - Split `case ActionSwitchFocus, ActionFocusChat:` in `canvas_model.go`: `ActionFocusChat` (`i`) opens `OverlayConnect` when `isKopilotLabelUnconfigured(m.activeKopilotLabel())` is true, and focuses `FocusChat` otherwise. `ActionSwitchFocus` (`Tab`) and `ActionToggleDrawer` (`Ctrl+T`) always toggle/focus the drawer normally.
  - Replace static 3-line unconfigured guidance in `kopilot_model.go` with a crisp wrapped welcome card mentioning `:connect` / `i`, `kais init`, and `kais doctor` cleanly within `innerW <= 43` without `…` ellipsis truncation.
- **TUI Lifecycle & Purity (`internal/tui/overlay_connect.go`, `model.go`, `stream.go`)**:
  - `OverlayConnect` supports 3 keyboard-driven steps (`Up`/`Down`/`j`/`k` provider selection, `Tab`/`Shift+Tab` field navigation, `Enter` advance/submit, `Esc` cancel/back, `tea.PasteMsg` routed via `insertSingleLinePaste` capped at `MaxInputPasteBytes`).
  - Input snapshots (`textinput.View()`) are computed in `syncLayoutAndCaches()`, keeping `Model.View()` strictly pure and `-race` clean.
  - All async probes use `connectReqID` + `connectCancel` with a 3-second timeout (300 ms for Ollama tag discovery), guarded on receipt by `msg.reqID == m.connectReqID && m.overlays.kind == OverlayConnect`.

#### 3.4.5 Interactive `kais init` & Documentation Parity
- **`cmd/kais-tui/root.go` & `kaiscore/cmd/kais-cli/root.go`**:
  - Add `--non-interactive` bool flag on `init`.
  - Run interactive 3-step terminal setup (provider -> `term.ReadPassword` masked secret or Ollama tag selection + model -> 3s probe -> write `0600` `credentials.yaml` + secret-free `0600` `kais.yaml`) **only** when `isTTY()` is true AND `--non-interactive` is false.
  - Under non-TTY / piped stdin / `--non-interactive`, execute `config.WriteStarterConfig(flags.configDir, initForce)` verbatim, preserving exact stdout (`"Wrote %s (0600). Export GEMINI_API_KEY or ANTHROPIC_API_KEY and run 'kais doctor'.\n"`) and `--force` behavior.
- **Docs (`README.md`, `docs/FEATURE-MAP.md`)**:
  - Update `README.md` Quickstart and Configure sections to document zero-YAML auto-bootstrap (all 5 providers + priority + `OLLAMA_HOST`), in-TUI `:connect` / `i`, interactive `kais init`, `0600` `credentials.yaml`, Vertex AI ADC, and `kais doctor`.
  - Update `docs/FEATURE-MAP.md` with Milestone `021` onboarding and credential surfaces.

---

## 4. Alternatives Considered

| Decision | Chosen Approach | Rejected Alternative(s) | Why Chosen |
| :--- | :--- | :--- | :--- |
| **Credential persistence backend (A1)** | Pure-Go `0600` `~/.config/kais/credentials.yaml` with `os.Lstat` symlink checks and atomic rename | OS Keychain (`security` CLI / Secret Service / `cgo` keyring) | Preserves `CGO_ENABLED=0` static builds, works seamlessly over SSH/headless Linux without D-Bus/macOS codesign prompts, and adds zero external dependencies. |
| **Secret storage separation** | Separate `0600` `credentials.yaml` (`FallbackSecrets`) + secret-free `kais.yaml` (`apiKeyEnv` only) | Storing raw API keys inline inside `kais.yaml` | Keeps `kais.yaml` safe for dotfiles repos, screen sharing, and support dumps while preventing `apiKey` schema violations. |
| **Shell environment persistence** | Never touch `~/.zshrc`, `~/.bashrc`, or `config.fish`; load `FallbackSecrets` at runtime below `os.Getenv` | Auto-appending `export *_API_KEY=...` lines to user shell rc files | Avoids corrupting user dotfiles, works across all shells (`zsh`, `bash`, `fish`, `nu`), and lets explicit shell exports override saved keys. |
| **Vertex AI Gemini scope (A2)** | Include `ProviderVertex` (`genai.BackendVertexAI`) reusing `gcp_auth.go` ADC in Milestone `021` | Deferring Vertex AI ADC to a later milestone | Reuses already-shipped `gcp_auth.go` + `cloud.google.com/go/auth` (`0` new modules) and unblocks GKE engineers who already run `gcloud auth application-default login`. |
| **Delivery slicing (A3)** | Ship Layers 1, 2, and 3 together in Milestone `021` | Shipping Layer 1+2 first and deferring interactive `kais init` | Guarantees CLI-first and TUI-first users share one unified `0600` `credentials.yaml` store and consistent docs from day one. |
| **First-run onboarding UX** | `0 ms` Tier-0 startup + non-blocking actionable Kopilot welcome card | Mandatory blocking first-run setup modal on `kais` launch | Preserves `kais`'s core `0 ms` instant `k9s`-grade cluster inspection workflow for users who only want Tier-0 views or are offline. |
| **`i` key behavior when unconfigured (A4)** | Pressing `i` on `FocusCanvas` opens `OverlayConnect` when Kopilot is unconfigured (`Tab`/`Ctrl+T` keep drawer access) | Keeping `i` on the disabled chat composer with a separate action chip | Eliminates a dead-end input focus when Kopilot cannot answer prompts, cutting activation down to a single keystroke. |

---

## 5. Policy, Security & Quality Constraints

- [ ] **Symlink-Safe `0700`/`0600` Atomic Persistence**: Config dir (`0700`) and `credentials.yaml`/`kais.yaml` (`0600`) MUST verify `os.Lstat` non-symlink regular file/dir before read and before/after temp+`Sync`+`Rename`, failing closed on wider group/other permissions (`mode.Perm()&0o077 != 0`).
- [ ] **Strict Secret Precedence & Non-Evicting Redaction**: `APIKeys` > `os.Getenv` > `FallbackSecrets`; `credentials.yaml` values MUST NEVER call `os.Setenv`, MUST register in a non-evicting static secret set in `redact.Scrubber`, and MUST be included in `doctor.collectDoctorSecrets`.
- [ ] **Subprocess & MCP Isolation**: `run_local_command` (`buildMinimalLocalExecEnv`), stdio MCP (`buildBaselineStdioEnv`), and `resolveMCPUserSecret` MUST NEVER read or forward `FallbackSecrets`.
- [ ] **SSRF-Guarded 3s No-Redirect Probe & Airgap Enforcement**: Credential validation probes MUST complete within `3s`, refuse all `3xx` redirects (`http.ErrUseLastResponse`), block cloud metadata IPs via `wrapMCPDialContext`, scrub all errors, and block cloud providers (including `vertex` and remote `openai-compat`) under `--airgapped`.
- [ ] **Architectural Firewalls & Static Binary Budget**: Preserve all `.golangci.yml` `depguard` rules (`kaiscore_isolation`, `k8s_boundary`, `adk_genai_encapsulation`, `tui_boundary`, `orchestrator <-> agent` isolation), `CGO_ENABLED=0` static build, zero new `go.mod` dependencies, and `< 35 MiB` `kais-cli` binary budget.
- [ ] **Latency & Startup SLAs**: `0 ms` Tier-0 startup (never gate launch behind setup); `<= 300 ms` bounded loopback/private Ollama tag probe (`<= 64 KiB` response); `config.Load()` keeps `AutoBootstrap: false` by default for hermetic tests.

---

## 6. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] PASSED — Round 2 (`spec-reviewer`: 0 confirmed Blockers, Round <= 3 per `REVIEW.md`; `I1`–`I8` Validation Carry-Over queued in Stage 2b Plan)
- **Sign-off**: [x] Approved by @cc4i on 2026-12-12
- **Ready for Stage 3 (Build)**: [`docs/plans/2026-12-12-kopilot-zero-friction-onboarding-plan.md`](../plans/2026-12-12-kopilot-zero-friction-onboarding-plan.md)

---

## 7. Amendment — System 1 Decision Router (`gemini-decision-1`) Onboarding (2026-12-12)

- **Scope Extension**: Extends Milestone `021` onboarding so System 1 (`gemini-decision-1`) is configured automatically alongside Gemini API keys and interactively inside `kais init` and `:connect` (`OverlayConnect`).
- **Engine Contracts (`kaiscore/pkg/engine/contracts.go`)**:
  - Extend `ConnectRequest` with `EnableDecisionRouter bool`, `DecisionModel string`, `DecisionAPIKeyEnv string`, and `DecisionAPIKey string` (`json:"-" yaml:"-"`, never serialized).
  - Extend `ConnectResult` with `RouterProfile *ModelProfile` (`json:"routerProfile,omitempty"`).
  - Extend `KopilotUpserter` with `UpsertAndActivateRouter(profile ModelProfile, fallbackSecrets map[string]string) error`.
- **Config & Interactive Wizard (`kaiscore/pkg/config/`)**:
  - Export `DefaultAutoDecisionModel = "gemini-decision-1"`.
  - `applyAutoBootstrap`: when `!cfg.Airgapped` and `GEMINI_API_KEY` or `GOOGLE_API_KEY` is detected (env or `FallbackSecrets`), register `auto-decision` (`ProviderGeminiDecision`, `DefaultAutoDecisionModel`, matching `APIKeyEnv`) and set `cfg.AI.System1Profile = "auto-decision"` without adding `auto-decision` to `System2Profile` priority. `state.yaml` `routerProfile: "off"` and `--airgapped` continue to override/block it.
  - `starterKaisYAML`: include `system1Profile: gemini-decision` and `gemini-decision` profile (`ProviderGeminiDecision`, `DefaultAutoDecisionModel`, `GEMINI_API_KEY`) while preserving exact `WriteStarterConfig` stdout.
  - `RunInteractiveInit`: add `RouterProfile *engine.ModelProfile` to `InitResult`; when `!opts.Airgapped`, prompt `Enable System 1 decision router (gemini-decision-1)? [Y/n]: ` (default ON) for Gemini and `[y/N]: ` (default OFF) for non-Gemini providers, reusing detected `GEMINI_API_KEY`/`GOOGLE_API_KEY` or prompting hidden for `GEMINI_API_KEY`, probing `connect-decision` if a separate key was entered, allowing editable model slug `[gemini-decision-1]`, and persisting `connect-decision` via `UpsertProfile(..., true)` with full rollback of both `kais.yaml` and `credentials.yaml` on error.
- **Agent, Orchestrator & TUI (`pkg/agent`, `pkg/orchestrator`, `internal/tui`)**:
  - `agent.ProbeModelProfile` permits `ProviderGeminiDecision`; `ModelManager.UpsertAndActivateRouter` atomically activates or swaps the live System 1 router (`swapMu`/`m.mu`, airgap check, `FallbackSecrets` merge, `Scrubber.RegisterStaticSecrets`, `ErrMissingAPIKey` guard).
  - `Orchestrator.ConnectKopilot` handles both paired Kopilot + S1 (`EnableDecisionRouter: true` -> `connect-decision`) and standalone S1 (`req.Provider == engine.ProviderGeminiDecision`), probing before disk writes, persisting `SaveCredentials` + `UpsertProfile` with snapshot rollback (removing newly created files on failure), calling `UpsertAndActivateRouter`, and syncing `WorkspaceState.ActiveRouterModel` and `StateStore.SetRouterProfile`.
  - `OverlayConnect` (`internal/tui/overlay_connect.go`, `model.go`) adds standalone `Gemini Decision Router (S1)` (6th provider) and Step 2 `decision_toggle` (default ON on first-time Gemini / `AIza...` smart-paste, default OFF on other providers, hidden under `--airgapped`) with Step 3 review and `m.s1Label` / `+ S1 <model>` status reconciliation.
