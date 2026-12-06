<div align="center">

# kais

**AI-Powered, Model-Agnostic Kubernetes Terminal & SRE Engine**

[![License: Apache-2.0](https://img.shields.io/badge/License-Apache--2.0-blue.svg)](LICENSE)
[![Go 1.26+](https://img.shields.io/badge/Go-1.26+-00ADD8.svg)](docs/references/kais_master_design_plan.md)

[Quick Install](#quick-install) · [Configure](#configure) · [Build from Source](#build-from-source) · [Capabilities](#capabilities) · [Architecture](#architecture)

<br />

![kais — Dual-Pane Bubble Tea v2 Kubernetes Terminal and Kopilot AI Triage](docs/assets/kais-hero.png)

</div>

`kais` pairs a standalone zero-`k9s` Go diagnostic core ([`kaiscore/`](kaiscore/), shipping headless `kais-cli`) with a generative Bubble Tea v2 terminal UI ([`cmd/kais-tui/`](cmd/kais-tui/), installing as `kais`). It combines instant keyboard-driven cluster navigation, four zero-token SRE cockpits, model-agnostic AI triage (`Kopilot`), and policy-gated remediation with mandatory outbound redaction.

---

## Capabilities

- **Generative Dual-Pane TUI (`kais`) & Headless CLI (`kais-cli`)**: `k9s`-compatible keymap, mutable split resizing (`Alt+←/→`, `[`/`]`/`=`, `:split`, mouse drag/click/wheel enabled by default with `--mouse=false` / `:mouse off` opt-out), default log/YAML line wrapping (`w` toggle), boundary-aware Kopilot transcript scrolling (`Up`/`Down`, `PgUp`/`PgDn`, mouse wheel), tidy 3-row header with lazy `K8s Rev`, progressive 2-stage `:` command palette, live `:models`/`:model` and `:policy`/`:mode` pickers, plus a standalone `< 35 MiB` headless CLI (`health`, `upgrade-check`, `perf`, `diagnose`, `ask`, `ctx`, `dash`, `models`, `audit`, `undo`).
- **Four Zero-Token SRE Cockpits (`:dash`)**: `:dash sre`, `:dash compute`, `:dash topo`, and `:dash net` backed by 13 RBAC/API-isolated deterministic analyzers, deep Kubernetes performance signals (CFS throttling, OOM velocity, HPA/PDB headroom, scrubbed log 5xx/latency), and a live 2D blast-radius & NetworkPolicy/Gateway graph.
- **Model-Agnostic System 1 + `ADK-Go v2` System 2 (`Kopilot`)**: Non-blocking System 1 async view enrichment paired with multi-provider System 2 deep reasoning (Gemini, Anthropic Claude, and OpenAI-compatible/local Ollama endpoints), embedded SRE `SKILL.md` runbooks, and optional read-only MCP connectors (Streamable HTTP & pure-Go `stdio`).
- **Privacy & Policy Safety by Default**: Mandatory `SafeProjection` allowlist redaction (`Ctrl-V` outbound payload inspector, structural Secret/Helm/ConfigMap/log scrubbing) and read-only `observe` default mode. Cluster writes require `propose` mode, Server-Side Dry-Run (`DryRunAll`), PDB blocker checks, explicit human approval, a 60s rollout watch, and local rollback via `:audit` / `undo`.

---

## Quick Install

### Homebrew (macOS & Linuxbrew)

A single cask installs both `kais` (interactive TUI) and `kais-cli` (headless CLI):

```bash
brew install cc4i/tap/kais
kais --version
kais-cli --version
```

> [!NOTE]
> Static cross-platform `tar.gz` archives (`darwin`/`linux` on `amd64`/`arm64`), SHA-256 `checksums.txt`, SPDX SBOMs (`*.spdx.json`), and GitHub SLSA build provenance attestations are attached to every GitHub Release.

### Zero-Config Start (Tier-0 Deterministic Mode)

No LLM API key is required to explore clusters or run deterministic SRE diagnostics in read-only `observe` mode using your active kubeconfig:

```bash
kais
kais-cli health
```

---

## Configure

`kais` reads configuration from `~/.config/kais/kais.yaml` (override via `--config <path>`). To enable Kopilot AI triage alongside local Ollama fallback, create `~/.config/kais/kais.yaml`:

```yaml
apiVersion: kais.io/v1alpha1
policy:
  defaultMode: observe
redaction:
  mode: safe-projection
ai:
  system2Profile: gemini-prod
  profiles:
    gemini-prod:
      provider: gemini
      model: gemini-3.8-flash
      apiKeyEnv: GEMINI_API_KEY
    local-ollama:
      provider: openai-compat
      model: gemma-4-26b-a4b-it
      baseURL: http://127.0.0.1:11434/v1
```

### Provider Credentials & Runtime Modes

- **Cloud Providers**: Export `GEMINI_API_KEY` (or configure a profile with `provider: anthropic` and `apiKeyEnv: ANTHROPIC_API_KEY`), then launch `kais` or `kais-cli ask`.
- **Air-Gapped Environments (`kais --airgapped`)**: `--airgapped` enforces local/loopback/RFC1918 endpoints across **all** profiles declared in `kais.yaml`. Keep only local profiles (for example, set `system2Profile: local-ollama` and remove cloud profiles such as `gemini-prod`).
- **Live Session Controls**:
  - `:models` / `:model [kopilot|router] <profile|off>` — switch AI profiles live without restarting (blocked cleanly during active streams).
  - `:policy` / `:mode [observe|propose|auto-safe]` — toggle session policy mode (`--readonly` stays strictly read-only).
  - `Alt+←/→`, `[` / `]` / `=`, `:split <pct|reset>`, `w`, `--mouse=false` / `:mouse off` — adjust pane split, toggle left-pane line wrapping, or opt out of mouse drag, click-to-focus, header clicks, and wheel scrolling.
  - `Ctrl-V` — inspect the exact redacted JSON payload sent to System 2.

---

## Build from Source

### Prerequisites

- **Go**: `1.26+`
- **Build tools**: `git`, `make` (optional: `goreleaser >= v2.19` for local release snapshots)

### Clone, Build & Install

```bash
git clone https://github.com/cc4i/kais.git
cd kais

# Build both binaries locally into ./bin/ (CGO_ENABLED=0 -trimpath -tags=netgo)
make build VERSION=v0.2.0
make build-cli VERSION=v0.2.0

# Verify version output
./bin/kais --version
./bin/kais-cli --version
```

To install both binaries directly into `$(go env GOPATH)/bin`:

```bash
go install -trimpath -tags=netgo -ldflags="-s -w -X main.version=v0.2.0" ./cmd/kais-tui
(cd kaiscore && GOWORK=off go install -trimpath -tags=netgo -ldflags="-s -w -X main.version=v0.2.0" ./cmd/kais-cli)
```

---

## Architecture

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

- **Strict Module & Firewall Isolation**: Standalone [`kaiscore/`](kaiscore/) compiles independently into `< 35 MiB` `kais-cli` with zero terminal UI dependencies, enforced alongside `k8s.io/*` and `ADK-Go v2` encapsulation boundaries by compile-time `depguard` rules.
- **Three-Tier Latency & Cost Routing**: Exact `k9s` keybindings execute locally in `0 ms` (Tier 0), a low-overhead System 1 router selects live views and tools, and multi-provider `Kopilot` (`ADK-Go v2`) handles deep root-cause diagnosis.
- **Safety & Privacy by Design**: Outbound telemetry passes through mandatory `SafeProjection` redaction before reaching any LLM, while cluster mutations stay disabled under `observe` and require `propose` Dry-Run, PDB verification, and explicit approval.

Read the full [Master Architecture Plan (v3.0)](docs/references/kais_master_design_plan.md) and [ADR-001](docs/adr/001-kaiscore-architecture.md) for module boundaries and design decisions.

---

## Contributing

See [AGENTS.md](AGENTS.md) for the AI-native SDLC workflow, architectural firewalls, and contributor verification gates (`make verify` and `make eval`).

---

## License

Licensed under the Apache License, Version 2.0 (`Apache-2.0`). See [`LICENSE`](LICENSE) for the full text.
