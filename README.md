<div align="center">

# kais

### `k9s` muscle memory. AI-powered SRE terminal engine. Zero-token live cockpits.

[![Latest Release](https://img.shields.io/github/v/release/cc4i/kais?display_name=tag&color=38bdf8)](https://github.com/cc4i/kais/releases)
[![CI](https://github.com/cc4i/kais/actions/workflows/artifact-integrity.yml/badge.svg)](https://github.com/cc4i/kais/actions/workflows/artifact-integrity.yml)
[![Go 1.26+](https://img.shields.io/badge/Go-1.26+-00ADD8.svg)](go.mod)
[![Homebrew](https://img.shields.io/badge/Homebrew-cc4i%2Ftap%2Fkais-FBB040.svg)](#60-second-quickstart)
[![License: Apache-2.0](https://img.shields.io/badge/License-Apache--2.0-blue.svg)](LICENSE)

**Navigate Kubernetes at keyboard speed, spot root causes in 4 live zero-token SRE cockpits, trace eBPF/Hubble drops, and triage with model-agnostic AI (`Kopilot`) under mandatory secret redaction and read-only safety defaults.**

[60s Quickstart](#60-second-quickstart) · [Power Features](#power-features) · [Keybindings & Commands](#everyday-cheatsheet) · [Headless CLI](#headless-cli-kais-cli) · [Configure](#configure) · [Architecture](#architecture) · [Contribute & Ideas](#contributing--ideas)

<br />

![kais — Live Walkthrough: k9s Speed, SRE Cockpits, eBPF Flows, Kopilot AI Triage & Safe HITL Remediation](docs/assets/kais-demo.gif)

<sub><i>Inspired by <a href="https://github.com/derailed/k9s">k9s</a> · Built from scratch in pure Go + Bubble Tea v2 + ADK-Go v2 · Static binaries for macOS &amp; Linux</i></sub>

</div>

---

## Why `kais`?

Modern Kubernetes incidents span pods, CFS throttling, Gateway API routes, eBPF packet drops, and YAML diffs across multiple terminals. `kais` brings deterministic `k9s`-speed navigation and AI-assisted SRE reasoning into a single keyboard-first terminal workspace:

| Pillar | What You Get Out of the Box |
| :--- | :--- |
| **Instant `k9s` Muscle Memory (`0 ms`)** | Familiar `:po`, `:deploy`, `:ctx`, `:ns`, `/` live filter, `l`/`d`/`y` inspection, `0` all-namespaces hotkey, 2-stage fuzzy `:` command palette, plus read-only `k9s` skins and `views.yaml` compatibility. |
| **Zero-Token SRE Cockpits & eBPF** | 4 live auto-refreshing cockpits (`:dash sre`, `compute`, `topo`, `net`), **17 deterministic analyzers**, deep K8s perf signals (CFS throttling, OOM velocity, HPA/PDB headroom, scrubbed log 5xx/p95), Gateway API views, and GKE Dataplane V2 eBPF/Hubble `:flows`. |
| **Model-Agnostic `Kopilot` (`ADK-Go v2`)** | Bring **Gemini**, **Anthropic Claude**, **OpenAI-compatible** APIs, or **100% air-gapped local Ollama** (`--airgapped`). Includes 5 built-in SRE runbooks, custom `~/.config/kais/skills/*/SKILL.md` skills, resumable `--session last` threads, and read-only MCP connectors. |
| **Privacy & Safety by Default** | Mandatory `SafeProjection` allowlist redaction (`Ctrl-V` payload inspector) and read-only `observe` default mode. Writes require `propose` mode, Server-Side `DryRunAll`, PDB blocker checks, explicit human approval, a 60s rollout watch, and `0 ms` `:audit` / `undo` rollback. |

---

## 60-Second Quickstart

### 1. Install (macOS & Linuxbrew)

A single Homebrew Cask installs both **`kais`** (interactive TUI) and **`kais-cli`** (standalone `< 35 MiB` headless CLI):

```bash
brew install cc4i/tap/kais
kais --version
kais-cli --version
```

> [!NOTE]
> Cross-platform static `tar.gz` archives (`darwin`/`linux` on `amd64`/`arm64`), SHA-256 `checksums.txt`, SPDX SBOMs (`*.spdx.json`), and GitHub SLSA build provenance attestations ship on every [GitHub Release](https://github.com/cc4i/kais/releases).

### 2. Run Immediately (Zero Config, Zero API Keys)

Point `kais` at your active kubeconfig to navigate clusters and run all 17 analyzers and 4 SRE cockpits in read-only `observe` mode:

```bash
kais                      # Launch the interactive dual-pane TUI
kais-cli health           # Run all 17 deterministic cluster analyzers (0 LLM tokens)
kais-cli dash sre         # Open the SRE incident & upgrade readiness cockpit
```

### 3. Unlock `Kopilot` AI Triage (Optional — 0s Auto-Bootstrap or ~10s `:connect`)

`kais` works out of the box with zero `kais.yaml`:

- **Automatic Zero-YAML Bootstrap**: Export `GEMINI_API_KEY` (`GOOGLE_API_KEY`), `ANTHROPIC_API_KEY`, or `OPENAI_API_KEY`, run local Ollama (`127.0.0.1:11434` or validated `OLLAMA_HOST`), or authenticate GKE/GCP ADC (`gcloud auth application-default login`). `kais` registers all detected providers automatically in deterministic priority order (`auto-gemini` → `auto-anthropic` → `auto-openai` → `auto-ollama` → `auto-vertex`), and enables the System 1 decision router (`auto-decision`: `gemini-decision-1`) by default whenever `GEMINI_API_KEY`/`GOOGLE_API_KEY` is present (disable anytime with `:model router off`).
- **In-TUI `:connect` (or `i` when unconfigured)**: Launch `kais` and press `i` (or run `:connect` / `:setup` in the palette) to pick a provider (including standalone `Gemini Decision Router (S1)`) or paste an API key, toggle System 1 (`gemini-decision-1`, default ON for Gemini and opt-in for other providers), verify connectivity in 3 seconds, save keys to a `0600` `~/.config/kais/credentials.yaml`, and hot-activate Kopilot/System 1 with zero restart.
- **Interactive Terminal Setup (`kais init`)**: Run `kais init` (or `kais-cli init`) on a TTY for a 3-step guided setup including System 1 (`gemini-decision-1`) prompts (`--non-interactive` writes a static starter `kais.yaml` with `gemini-decision` pre-configured). Run `kais doctor` anytime to verify cluster, credential, and provider readiness, and switch profiles live with `:models` or `:model`.

---

## Power Features

### Dual-Pane Generative TUI + Safe HITL Remediation
Navigate workloads on the left while `Kopilot` streams live reasoning, tool traces, and scrubbed root-cause findings on the right without hijacking your active view. Inspect exact redacted outbound JSON with `Ctrl-V`, verify patches with Server-Side `DryRunAll` + PDB checks, watch rollouts for 60s, and roll back cleanly via `:audit` or `:undo`.

![kais — Dual-Pane TUI with Deep Perf Signals, Kopilot Live Thinking, SafeProjection & HITL Dry-Run Patch](docs/assets/kais-hero.png)

> **Try it:** Select any crashing pod -> press `I` for instant Tier-0 diagnostics, or press `i` and ask *"why is payments-api restarting?"* -> press `Ctrl-V` to verify secret redaction.

---

### 4 Zero-Token SRE Cockpits & GKE Dataplane V2 eBPF / Hubble Flows
Correlate cluster health, node saturation, live 2D blast-radius topology, and L3/L4/L7 eBPF packet drops without spending a single LLM token.

![kais — Zero-Token :dash Cockpits, 2D Blast-Radius Topology & Live Hubble eBPF :flows](docs/assets/kais-cockpits-ebpf.png)

- **`:dash sre`** — 17 RBAC/API-isolated analyzers, correlated root incidents, TLS cert expiry, and K8s upgrade blockers.
- **`:dash compute`** — Node CPU/memory saturation, CFS throttling hotspots, and namespace headroom.
- **`:dash topo [target]`** — Live 2D Top-Down / Bottom-Up blast-radius graph (`t` flips direction, `p` pauses live refresh).
- **`:dash net` & `:flows` (`:hubble`)** — NetworkPolicy, Gateway API, `FQDNNetworkPolicy`, `anetd` datapath drops/conntrack, and bounded Hubble flow inspection (`:flows --verdict DROPPED`).

---

### Customizable Columns, Prebaked Gateway API & 2-Stage Command Palette
Tailor every Kubernetes table interactively, keep your existing `k9s/views.yaml` and skins, and copy cleanly across panes over local or SSH sessions.

![kais — Interactive Column Picker, Prebaked Gateway API Views & 2-Stage Command Palette](docs/assets/kais-columns-palette.png)

- **Interactive Columns & Sorting (`c` / `W` / `s`)** — Toggle, reorder, widen, sort, and persist custom columns to `views.yaml` (`:cols save`), with automatic read-only fallback to `k9s/views.yaml`.
- **Prebaked Views for 30+ Resource Kinds** — Core workloads, storage, RBAC, CRDs, Gateway API (`:gtw`, `:gc`, `:httproute`, `:grpcroute`, `:refgrant`), and GKE Dataplane V2 (`:fqdnnp`, `:netlog`, `:sneg`).
- **Pane-Scoped Selection & Clipboard (`Ctrl+Y` / `:copy`)** — Mouse drag locked to the active pane, double/triple-click expansion, and `:copy [code|last|all|view]` across `pbcopy`/`wl-copy`/`xclip` with automatic SSH OSC 52 fallback.
- **Extensible Skills & Resumable Sessions** — Drop team runbooks into `~/.config/kais/skills/<name>/SKILL.md`, inspect with `:skills`, and resume threads across `kais` and `kais-cli` via `:sessions` or `--session last`.

---

## Everyday Cheatsheet

### Essential Keybindings (`?` opens full overlay)

| Keys | Action | Keys | Action |
| :--- | :--- | :--- | :--- |
| `:` / `/` | 2-stage command palette / live table filter | `i` / `Ctrl-T` / `Tab` | Focus Kopilot / toggle drawer / switch pane |
| `j` `k` / `Enter` / `Esc` | Navigate / drill down / pop view history | `Ctrl-V` | Inspect exact `SafeProjection` outbound JSON |
| `0` | Switch to all namespaces (`:ns all`) | `Ctrl+Y` | Copy selection, Kopilot reply, or active row |
| `l` / `d` / `y` / `I` | Redacted logs / describe / YAML / Tier-0 diagnose | `Alt+←/→`, `[` `]` `=` | Resize or reset pane split (or drag divider) |
| `c` / `W` / `s` | Column picker / wide mode / cycle sort | `w` / `p` / `r` | Toggle line wrap / pause `:dash` live / refresh |
| `1`..`4` | Run suggested next-step action chips | `a` / `f` / `x` | On diff card: Approve / Force PDB / Reject |

### Power `:` Commands

| Category | Commands |
| :--- | :--- |
| **Workloads & APIs** | `:po` `:deploy` `:svc` `:no` `:ns` `:ev` `:ing` `:sts` `:ds` `:job` `:pvc` `:hpa` `:pdb` `:netpol` `:crd` |
| **Gateway & DPv2** | `:gtw` `:gc` `:httproute` `:grpcroute` `:refgrant` `:fqdnnp` `:netlog` `:sneg` `:flows` (`:hubble`) |
| **Cockpits & Diag** | `:dash [sre\|compute\|topo\|net]` `:perf` `:topo` `:diagnose` `:health` `:upgrade-check` |
| **AI, Safety & Layout** | `:connect` (`:setup`) `:models` `:model` `:policy` `:ctx` `:skills` `:sessions` `:new` `:audit` `:undo` `:split` `:cols` `:sort` `:copy` `:mouse` |

---

## Headless CLI (`kais-cli`)

`kais-cli` compiles standalone from [`kaiscore/`](kaiscore/) (`< 35 MiB`, zero TUI dependencies) for CI pipelines, incident scripts, and jump hosts. Every command supports `--format table|json|md`, `-n <ns>`, `-A`, `--readonly`, and `--airgapped`.

<details>
<summary><b>Click to expand common <code>kais-cli</code> commands &amp; automation recipes</b></summary>

```bash
# Deterministic SRE diagnostics (0 LLM tokens)
kais-cli health --format json
kais-cli upgrade-check --target-version 1.34
kais-cli dash sre -n payments
kais-cli perf deploy/payments-api -n payments
kais-cli flows -n payments --verdict DROPPED --limit 50

# Resource tables with k9s-style wide/sort/custom columns
kais-cli po -A --wide --sort %MEM:desc
kais-cli gtw -A
kais-cli get pods -n payments --cols "NAME,STATUS,RESTARTS,IMAGE:.spec.containers[0].image"

# AI root-cause analysis & resumable cross-tool sessions
kais-cli diagnose deploy/payments-api -n payments --deep
kais-cli ask "which pods in payments are OOMKilled or throttled?"
kais-cli ask -s last "generate a safe memory limit patch"
kais-cli sessions

# Offline audit history & safe Server-Side Dry-Run rollback
kais-cli audit --wide
kais-cli undo --list
kais-cli undo <audit-id> --dry-run
kais-cli undo <audit-id> --yes
```

</details>

---

## Configure

`kais` reads optional `~/.config/kais/kais.yaml` (override with `--config <dir>`) for profiles and `~/.config/kais/credentials.yaml` (`0600`, symlink-safe) for saved API keys (`APIKeys` override > `os.Getenv` > `credentials.yaml`). If no profiles are declared in `kais.yaml`, `kais` auto-bootstraps all detected ambient providers (`GEMINI_API_KEY`/`GOOGLE_API_KEY` — also enabling `auto-decision` `gemini-decision-1` by default — `ANTHROPIC_API_KEY`, `OPENAI_API_KEY` → `gpt-5.4`, local Ollama skipping embedding-only models, and Vertex AI ADC).

Run `kais init` (interactive 3-step TTY setup with System 1 `gemini-decision-1` prompt; pass `--non-interactive` for static starter generation) or press `i` / run `:connect` inside the TUI to create both files safely. Below is a schema-validated, secret-free `kais.yaml` covering System 1 (`gemini-decision`), Gemini, Claude, OpenAI, Vertex AI ADC, and air-gapped local Ollama:

```yaml
apiVersion: kais.io/v1alpha1
policy:
  defaultMode: observe
redaction:
  mode: safe-projection
ai:
  system1Profile: gemini-decision
  system2Profile: gemini-prod
  profiles:
    gemini-decision:
      provider: gemini-decision
      model: gemini-decision-1
      apiKeyEnv: GEMINI_API_KEY
    gemini-prod:
      provider: gemini
      model: gemini-3.8-flash
      apiKeyEnv: GEMINI_API_KEY
    claude-prod:
      provider: anthropic
      model: claude-sonnet-5
      apiKeyEnv: ANTHROPIC_API_KEY
    openai-prod:
      provider: openai-compat
      model: gpt-5.4
      baseURL: https://api.openai.com/v1
      apiKeyEnv: OPENAI_API_KEY
    vertex-prod:
      provider: vertex
      model: gemini-3.8-flash
      project: my-gcp-project-id
      location: global
    local-ollama:
      provider: openai-compat
      model: gemma-4-26b-a4b-it
      baseURL: http://127.0.0.1:11434/v1
```

### Runtime Modes & Guardrails
- **Cloud Providers & Credential Store**: Export `GEMINI_API_KEY`, `ANTHROPIC_API_KEY`, or `OPENAI_API_KEY`, save keys via `:connect` / `kais init` into `0600` `~/.config/kais/credentials.yaml`, or use Vertex AI via `gcloud auth application-default login` (`provider: vertex`). Saved keys are scrubbed everywhere, never leak to subprocesses or MCP servers, and never appear inside `kais.yaml`. Verify health anytime with `kais doctor` or `kais-cli models --check`, and switch models live with `:models` or `:model [kopilot|router] <profile|off>`.
- **Air-Gapped Mode (`kais --airgapped`)**: Enforces validated loopback/RFC1918/`.local`/`.internal` endpoints (`OLLAMA_HOST` validated against SSRF/metadata IPs) and blocks all cloud providers including `vertex`. Keep only local profiles such as `local-ollama` when running with `--airgapped`.
- **Policy Modes (`:policy` / `:mode`)**: Defaults to `observe` (strictly read-only). Switch to `propose` for human-approved Dry-Run patches; launch with `--readonly` to lock out all writes for the session.
- **Mouse Opt-Out**: Mouse drag, pane selection, divider resize, and wheel scrolling are enabled by default; disable anytime via `--mouse=false`, `:mouse off`, or `ui.mouse: false`.

<details>
<summary><b>Custom Skills (<code>SKILL.md</code>), Custom Views (<code>views.yaml</code>) &amp; Read-Only MCP Connectors</b></summary>

- **Custom Team Runbooks (`~/.config/kais/skills/<name>/SKILL.md`)**: Add Markdown SRE playbooks with `name` and `description` YAML front matter. User skills override built-in runbooks (`user > devknowledge > builtin`) and appear in `:skills`.
- **Custom Table Columns (`~/.config/kais/views.yaml`)**: Customize columns interactively with `c` and save via `S` / `:cols save`, or reuse your existing read-only `k9s/views.yaml` (`kais@ns > kais > k9s@ns > k9s`).
- **Read-Only MCP Connectors (`mcp.servers[]`)**: Connect external telemetry via Streamable HTTP or pure-Go `stdio` using built-in presets (`prometheus`, `loki`, `argocd`, `pagerduty`, `hubble`, `custom`). `readOnly: true` is schema-enforced. Built-in Google Developer Knowledge MCP activates automatically when `GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY` (or `DEVELOPERKNOWLEDGE_API_KEY`) is set.

</details>

---

## Architecture

```mermaid
flowchart TD
    UI["Terminals & CLI · kais (Bubble Tea v2 TUI) | kais-cli (<35 MiB Headless Binary)"]
    ORCH["Centralized Orchestrator · Tier-0 0ms Keys | Async S1 Enrichment | ADK-Go v2 Kopilot"]
    CORE["Pure Go SRE Core · 4 Cockpits & 17 Analyzers | DPv2 eBPF/Hubble | SafeProjection | HITL + Undo"]
    EXT["Extensible Knowledge · Built-in & User SKILL.md Runbooks | Read-Only HTTP & stdio MCP"]
    K8S["Cluster Layer · Bounded Informer, Direct Reader & anetd/Hubble Telemetry"]
    API["Kubernetes API Server & eBPF Datapath"]

    UI -->|"Keys, Prompts & Chips"| ORCH
    ORCH -->|"Live ViewSpec Panes & Cards"| UI
    ORCH -->|"Redacted Telemetry & Dry-Run Patches"| CORE
    ORCH -.->|"Skills & Read-Only Tools"| EXT
    CORE --> K8S
    K8S --> API
```

- **Strict Module & Firewall Isolation**: Standalone [`kaiscore/`](kaiscore/) compiles independently into `< 35 MiB` `kais-cli` with zero terminal UI dependencies, enforced alongside `k8s.io/*` and `ADK-Go v2` boundaries by compile-time `depguard` rules.
- **Zero-Token Deterministic Core + Model-Agnostic AI**: Exact `k9s` shortcuts and all 4 `:dash` cockpits run locally with zero LLM calls, while `Kopilot` (`ADK-Go v2`) handles multi-step root-cause analysis and safe patch proposals across cloud or local models.
- **Privacy & Safety by Design**: Outbound context passes through `SafeProjection` redaction before reaching any LLM; mutations stay blocked in `observe` mode and require `propose` Dry-Run, PDB verification, explicit approval, and local `audit.jsonl` rollback snapshots.

Read the [Master Architecture Plan (v3.0)](docs/references/kais_master_design_plan.md) and [ADR-001](docs/adr/001-kaiscore-architecture.md) for deep design decisions.

---

## Build from Source

Requires **Go `1.26+`**, `git`, and `make` (optional: `goreleaser >= v2.19` for local snapshots).

```bash
git clone https://github.com/cc4i/kais.git
cd kais

# Build both static binaries locally (CGO_ENABLED=0 -trimpath -tags=netgo)
make build VERSION=v0.6.0
make build-cli VERSION=v0.6.0

./bin/kais --version
./bin/kais-cli --version
```

Or install directly into `$(go env GOPATH)/bin`:

```bash
go install -trimpath -tags=netgo -ldflags="-s -w -X main.version=v0.6.0" ./cmd/kais-tui
(cd kaiscore && GOWORK=off go install -trimpath -tags=netgo -ldflags="-s -w -X main.version=v0.6.0" ./cmd/kais-cli)
```

---

## Contributing & Ideas

**Ideas, SRE workflows, custom runbooks, bug reports, and pull requests are warmly welcome.** Whether you are an on-call SRE with a recurring Kubernetes pain point or a Go engineer who wants to build a new analyzer or CNI integration, we would love to hear from you.

| How You Can Help | Where to Start |
| :--- | :--- |
| **Share a Feature Idea or Workflow Pain Point** | [Open a Feature / Idea issue](https://github.com/cc4i/kais/issues/new?template=feature_idea.yml) — tell us what slows down your incident response. |
| **Propose or Contribute an SRE `SKILL.md` Runbook** | [Suggest a runbook](https://github.com/cc4i/kais/issues/new?template=sre_skill_idea.yml) or add one under [`kaiscore/skills/`](kaiscore/skills/) (great first contribution!). |
| **Add Prebaked Views, MCP Presets, or CNI Support** | Help expand CRD/Gateway/Cilium/Calico/ArgoCD views and read-only MCP presets. |
| **Report a Bug or Terminal Edge Case** | [File a bug report](https://github.com/cc4i/kais/issues/new?template=bug_report.yml) with terminal size, OS, and repro steps. |
| **Explore the Roadmap** | See [`docs/plans/00-ROADMAP.md`](docs/plans/00-ROADMAP.md) for upcoming milestones (SSH/IAP/Tailscale remote transport, native exec/debug, live voice steering). |

### Quick Contributor Loop

```bash
git checkout -b feat/your-idea
# Make your changes (see AGENTS.md for branch, SDLC plan, and firewall rules)
make verify && make eval
```

See [AGENTS.md](AGENTS.md) for architectural firewalls and the AI-native SDLC workflow, and [docs/REVIEW.md](docs/REVIEW.md) for PR review standards.

---

## License & Inspiration

Licensed under the Apache License, Version 2.0 (`Apache-2.0`). See [`LICENSE`](LICENSE) for full terms.

`kais` is inspired by the speed and ergonomics of [k9s](https://github.com/derailed/k9s) and built with [Bubble Tea v2](https://github.com/charmbracelet/bubbletea) and [ADK-Go](https://github.com/google/adk-go).
