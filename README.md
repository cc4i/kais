<div align="center">

# kais

**AI-Powered, Model-Agnostic Kubernetes Terminal & SRE Engine**

[![License: Apache-2.0](https://img.shields.io/badge/License-Apache--2.0-blue.svg)](LICENSE)
[![Go 1.26+](https://img.shields.io/badge/Go-1.26+-00ADD8.svg)](docs/references/kais_master_design_plan.md)
[![SDLC: AI-Native](https://img.shields.io/badge/SDLC-AI--Native-brightgreen.svg)](docs/plans/00-ROADMAP.md)

[Quick Install](#quick-install) · [Configure](#configure) · [Build from Source](#build-from-source) · [Capabilities](#capabilities) · [Architecture](#architecture)

<br />

![kais — Dual-Pane Bubble Tea v2 Kubernetes Terminal and Kopilot AI Triage](docs/assets/kais-hero.png)

</div>

`kais` pairs a standalone zero-`k9s` Go diagnostic core ([`kaiscore/`](kaiscore/), shipping headless `kais-cli`) with a generative Bubble Tea v2 terminal UI ([`cmd/kais-tui/`](cmd/kais-tui/), installing as `kais`). It combines instant keyboard-driven cluster navigation, four zero-token SRE cockpits, model-agnostic AI triage (`Kopilot`), and policy-gated remediation with mandatory outbound redaction.

---

## Capabilities

- **Generative Dual-Pane TUI (`kais`) & Headless CLI (`kais-cli`)**: `k9s`-compatible keymap, mutable split resizing (`Alt+←/→`, `[`/`]`/`=`, `:split`, opt-in `--mouse`), tidy 3-row header with lazy `K8s Rev`, progressive 2-stage `:` command palette, live `:models`/`:model` and `:policy`/`:mode` pickers, plus a standalone `< 35 MiB` headless CLI (`health`, `upgrade-check`, `perf`, `diagnose`, `ask`, `ctx`, `dash`, `models`, `audit`, `undo`).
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
  - `Alt+←/→`, `[` / `]` / `=`, `:split <pct|reset>`, `--mouse` — adjust pane split or opt into mouse drag and header-picker clicks.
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

### Developer & SDLC Verification Commands

```bash
make init              # Install local Git SDLC enforcement hooks (.githooks/)
make verify            # Run docs chain, INDEX, directives, feature map, Go vet/lint/test & anti-shortcuts
make eval              # Run AI SDLC regression evals + Tier 3 SHA-256 lock & mutant checks
make release-snapshot  # Build local GoReleaser v2 snapshot (auto-skips SBOM if syft absent)
make docs-index        # Regenerate docs/INDEX.md from YAML front matter
make audit             # Run governance audits (docs chain, INDEX, directives, feature map)
make check-bands       # Validate Stage 6 operational control bands
```

---

## Architecture

- **Master Architecture & Implementation Plan (v3.0)**: [`docs/references/kais_master_design_plan.md`](docs/references/kais_master_design_plan.md)
- **Architecture Decision Record (`kaiscore`)**: [`docs/adr/001-kaiscore-architecture.md`](docs/adr/001-kaiscore-architecture.md)
- **Interactive 5-View TUI Prototype**: [`docs/references/kais_tui_mockup.html`](docs/references/kais_tui_mockup.html)
- **Archived v1 `k9s` Codebase Analysis Baseline**: [`docs/references/kais_architecture_and_roadmap_report.md`](docs/references/kais_architecture_and_roadmap_report.md)
- **Governance & Planning**: [`docs/INDEX.md`](docs/INDEX.md), [`docs/FEATURE-MAP.md`](docs/FEATURE-MAP.md), [`docs/plans/00-ROADMAP.md`](docs/plans/00-ROADMAP.md)
- **Lessons & Operational Recipes**: [`docs/references/lessons.md`](docs/references/lessons.md), [`docs/references/operational-recipes.md`](docs/references/operational-recipes.md)

### Repository Layout

- `kaiscore/`: Standalone zero-`k9s`, zero-TUI Go module (`github.com/cc4i/kais/kaiscore`) housing `kaiscore/pkg/` (`engine`, `config`, `k8s`, `redact`, `policy`, `signals`, `graph`, `health`, `agent`, `orchestrator`), embedded SRE `kaiscore/skills/`, and `kaiscore/cmd/kais-cli/`.
- `cmd/kais-tui/` & `internal/tui/`: Bubble Tea v2 interactive terminal shell and renderers.
- `docs/{intent,specs,plans,reviews,references,adr,architecture,assets}/`: Dated YAML AI-Native SDLC artifacts (`YYYY-MM-DD-<slug>-<kind>.md`), roadmap, surface map, visual assets, and references.
- `.sdlc/` & `evals/`: SDLC enforcement scripts, `guard.json`, `surface.json`, `bands.yaml`, and SHA-256-locked regression evals.
- `.agents/`: Shared coding-agent definitions and workflow skills (`AGENTS.md` is the canonical rulebook; `CLAUDE.md` and `GEMINI.md` are thin harness adapters).

---

## License

Licensed under the Apache License, Version 2.0 (`Apache-2.0`). See [`LICENSE`](LICENSE) for the full text.
