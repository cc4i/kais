# `kais` — AI-Powered, Model-Agnostic Kubernetes Terminal & SRE Engine

[![License: Apache-2.0](https://img.shields.io/badge/License-Apache--2.0-blue.svg)](LICENSE)
[![SDLC: AI-Native](https://img.shields.io/badge/SDLC-AI--Native-brightgreen.svg)](docs/plans/00-ROADMAP.md)
[![Stack: Go](https://img.shields.io/badge/stack-Go%201.26+-00ADD8.svg)](docs/references/kais_master_design_plan.md)

`kais` is an AI-native, model-agnostic Kubernetes SRE terminal and headless diagnostic engine built in Go. It pairs a standalone zero-`k9s` core engine (`kaiscore/`, exposing `kais-cli`) with a generative Bubble Tea v2 terminal UI (`cmd/kais-tui/`, installing as `kais`) designed for fast keyboard-driven cluster triage, deterministic health analysis, and policy-gated remediation.

---

## ✨ Shipped Capabilities (Phases 0–4b)

- **Generative Bubble Tea v2 TUI (`kais`) & Headless CLI (`kais-cli`)**: Dual-pane interactive terminal with `k9s`-compatible keybindings, dynamic split resizing (`Alt+←/→`, `[`/`]`/`=`, `:split`, opt-in `--mouse`), tidy 3-row header with lazy `K8s Rev`, 2-stage `:` command palette, live `:models`/`:model` and `:policy`/`:mode` pickers, and a standalone `< 35 MiB` headless CLI (`health`, `upgrade-check`, `perf`, `diagnose`, `ask`, `ctx`, `dash`, `models`, `audit`, `undo`).
- **Four Built-In Zero-Token SRE Cockpits (`:dash`)**: `:dash sre`, `:dash compute`, `:dash topo`, and `:dash net` combining 13 RBAC/API-isolated deterministic analyzers, K8s-native deep performance signals (CFS throttling, OOM velocity, HPA/PDB headroom, scrubbed log 5xx/latency), and a live 2D blast-radius & NetworkPolicy/Gateway topology graph.
- **Model-Agnostic System 1 + Encapsulated `ADK-Go v2` System 2 (`Kopilot`)**: Non-blocking System 1 async view enrichment plus multi-provider System 2 deep reasoning (Gemini, Anthropic Claude, and OpenAI-compatible/local Ollama endpoints) with embedded SRE `SKILL.md` runbooks and optional read-only MCP connectors (Google Developer Knowledge Streamable HTTP and local `stdio` servers).
- **Privacy & Policy Safety by Default**: Mandatory `SafeProjection` allowlist redaction (`Ctrl-V` live outbound payload inspector, structural Secret/Helm/ConfigMap/log scrubbing) and read-only `observe` default mode. Mutations require `propose` mode, Server-Side Dry-Run (`DryRunAll`), PDB blocker checks, explicit human confirmation, rollout readiness watch, and local `audit.jsonl` rollback via `:audit` / `undo`.

---

## 📦 Installation

### Homebrew (macOS & Linuxbrew)

```bash
brew install cc4i/tap/kais
kais --version
kais-cli --version
```

Static cross-platform `tar.gz` archives, SHA-256 `checksums.txt`, SPDX SBOMs (`*.spdx.json`), and GitHub SLSA build provenance attestations are also published on each GitHub Release.

### Build from Source (Go 1.26+)

```bash
make build VERSION=v0.2.0
make build-cli VERSION=v0.2.0
```

---

## ⚙️ Minimal `kais.yaml` Quickstart

`kais` works immediately in Tier-0 deterministic mode with your existing kubeconfig (`observe` read-only default, zero API keys required). To enable Kopilot AI reasoning, create `~/.config/kais/kais.yaml`:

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

Export `GEMINI_API_KEY` and launch `kais` (or `kais-cli health` for headless CI/SRE checks). To run air-gapped with `kais --airgapped`, keep only local/loopback/RFC1918 profiles in `kais.yaml` (for example, set `system2Profile: local-ollama` and remove cloud profiles such as `gemini-prod`).

---

## 🛠️ Developer & AI-Native SDLC Commands

```bash
# Install local Git SDLC enforcement hooks (.githooks/)
make init

# Run full verification loop (docs chain + INDEX + directives + feature map + Go vet/lint/test + anti-shortcuts)
make verify

# Run continuous AI SDLC evals + Tier 3 SHA-256 dataset lock & mutant grader validation
make eval

# Build local GoReleaser v2 snapshot (requires goreleaser >= v2.19; auto-skips SBOM if syft absent)
make release-snapshot

# Regenerate docs/INDEX.md from YAML front matter
make docs-index

# Run governance audits (docs chain + INDEX + directives + feature map)
make audit

# Validate Stage 6 operational control bands
make check-bands

# Scaffold a new Stage 1 dated YAML intent artifact
make new-intent TITLE="My Feature Name"
```

---

## 📚 Architecture & Repository References

- **Master Architecture & Implementation Plan (v3.0)**: [`docs/references/kais_master_design_plan.md`](docs/references/kais_master_design_plan.md)
- **Architecture Decision Record (`kaiscore`)**: [`docs/adr/001-kaiscore-architecture.md`](docs/adr/001-kaiscore-architecture.md)
- **Interactive 5-View TUI Prototype**: [`docs/references/kais_tui_mockup.html`](docs/references/kais_tui_mockup.html)
- **Archived v1 `k9s` Codebase Analysis Baseline**: [`docs/references/kais_architecture_and_roadmap_report.md`](docs/references/kais_architecture_and_roadmap_report.md)
- **Auto-Generated Artifact Index**: [`docs/INDEX.md`](docs/INDEX.md)
- **Feature & Governance Surface Map**: [`docs/FEATURE-MAP.md`](docs/FEATURE-MAP.md)
- **Master Product Roadmap**: [`docs/plans/00-ROADMAP.md`](docs/plans/00-ROADMAP.md)
- **Lessons & Operational Recipes**: [`docs/references/lessons.md`](docs/references/lessons.md), [`docs/references/operational-recipes.md`](docs/references/operational-recipes.md)

---

## 📁 Repository Layout

- `kaiscore/`: Standalone zero-`k9s`, zero-TUI Go module (`github.com/cc4i/kais/kaiscore`) housing `kaiscore/pkg/` (`engine`, `config`, `k8s`, `redact`, `policy`, `signals`, `graph`, `health`, `agent`, `orchestrator`), embedded SRE `kaiscore/skills/`, and `kaiscore/cmd/kais-cli/`.
- `cmd/kais-tui/` & `internal/tui/`: Bubble Tea v2 interactive terminal shell and renderers.
- `docs/{intent,specs,plans,reviews,references,adr,architecture}/`: Dated YAML AI-Native SDLC artifacts (`YYYY-MM-DD-<slug>-<kind>.md`), roadmap, surface map, and references.
- `.sdlc/` & `evals/`: SDLC enforcement scripts, `guard.json`, `surface.json`, `bands.yaml`, and SHA-256-locked regression evals.
- `.agents/`: Shared coding-agent definitions and workflow skills (`AGENTS.md` is the canonical rulebook; `CLAUDE.md` and `GEMINI.md` are thin harness adapters).

---

## 📄 License

Licensed under the Apache License, Version 2.0 (`Apache-2.0`). See [`LICENSE`](LICENSE) for the full text.
