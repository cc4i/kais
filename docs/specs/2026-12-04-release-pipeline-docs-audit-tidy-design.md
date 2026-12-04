---
slug: release-pipeline-docs-audit-tidy
kind: spec
status: approved
parent: docs/intent/2026-12-04-release-pipeline-docs-audit-tidy-intent.md
---

# Spec: Automated Release Pipeline, Changelog, Homebrew Tap, Markdown Audit & Pre-Publish Repo Tidy-Up (Milestone `007`)

**Linked Intent**: [`docs/intent/2026-12-04-release-pipeline-docs-audit-tidy-intent.md`](../intent/2026-12-04-release-pipeline-docs-audit-tidy-intent.md)  
**Author**: @cc4i  
**Date**: 2026-12-04  
**Status**: Approved (3-of-3 Unanimous Round 2 Validation)

---

## 1. Overview & Scope

- **Summary**: Delivers public-launch readiness for `kais` across three coordinated workstreams: (A) automated semantic versioning, changelog generation, cross-platform static releases, SPDX SBOMs, SLSA build provenance, Homebrew Cask publishing (`cc4i/homebrew-tap`), CI workflow hardening, and runtime version wiring across `kais` and `kais-cli`; (B) an end-to-end audit and cleanup of all active repository `*.md` documentation while keeping historical shipped SDLC records immutable; and (C) pre-publish `.gitignore`/workspace hygiene and linear local branch consolidation onto `main`, terminating at a hard human approval pause prior to any GitHub repository creation or `git push`.
- **Target Users**: `kais` maintainers, open-source adopters installing via Homebrew (`brew install cc4i/tap/kais`) or GitHub Release tarballs, and coding agents reading repository directives and skills.
- **Locked Decisions (from Accepted Intent §5)**:
  1. SPDX license: **`Apache-2.0`** (root `LICENSE` + `.goreleaser.yaml`).
  2. `GEMINI.md`: **thin adapter deferring to `AGENTS.md`** (matching `CLAUDE.md`) retaining the 5 `eval-kais-architectural-firewalls` tokens (`kaiscore`, `SafeProjection`, `observe`, `depguard`, `make verify`), permanently guarded by `.sdlc/scripts/check_agents_md.py`.
  3. Initial public release **`v0.2.0`** and **GitHub App token** primary authentication (`actions/create-github-app-token@v2` via `vars.RELEASE_PLEASE_APP_ID` + `secrets.RELEASE_PLEASE_APP_PRIVATE_KEY`), with Fine-Grained PAT fallback (`secrets.RELEASE_PLEASE_TOKEN` / `secrets.HOMEBREW_TAP_TOKEN`).
  4. `docs/references/kais_architecture_and_roadmap_report.md` stays **archived with an explicit archival banner** at the top.
  5. **Local-first hard pause**: complete all local code, workflow, config, `*.md` audit, hygiene, and local `main` consolidation first, then pause for explicit human approval before creating/pushing `github.com/cc4i/kais` and `github.com/cc4i/homebrew-tap`.
- **In Scope**:
  - Root `LICENSE` (`Apache-2.0`), `release-please-config.json`, `.release-please-manifest.json`, `.goreleaser.yaml`, `.github/workflows/commit-lint.yml`, and `.github/workflows/release.yml`.
  - Existing workflow alignment: `.github/workflows/artifact-integrity.yml` (`golangci-lint-action@v9` + `install-only: true`), `.github/workflows/ai-pr-review.yml` (explicit `permissions: { contents: read }`), and `.github/workflows/ai-evals.yml` (explicit `permissions: { contents: read }` + fixed `paths:` trigger).
  - Runtime version injection fixes in `internal/tui/overlay.go` + `internal/tui/model.go`, `kaiscore/cmd/kais-cli/root.go`, `Makefile`, and `scripts/release.sh`.
  - Exhaustive audit of all `111` `*.md` files (`108` tracked + `3` new/untracked), targeted fixes to all `19` drifted active docs listed in §3.4, `.sdlc/scripts/check_agents_md.py` `GEMINI.md` enforcement, and permanent Milestone `007` checks in `evals/eval-config.json` + `evals/manifest.json`.
  - `.gitignore` symlink tracking fix for `.claude/skills` and `.claude/agents` (staged at mode `120000`), `Makefile` `clean`/`init` hygiene, local fast-forward consolidation of linear `feat/001`..`feat/007` onto `main` + merged branch pruning, and post-pause GitHub bootstrap runbook.
- **Out of Scope**:
  - Submitting to official `Homebrew/homebrew-core` (requires public notability).
  - Apple Developer ID signing and notarization (follow-up replacing the macOS `xattr` post-install step).
  - Removing `replace github.com/cc4i/kais/kaiscore => ./kaiscore` or adding dual `kaiscore/vX.Y.Z` Go module tagging.
  - Modifying `go.mod`, `go.sum`, `kaiscore/go.mod`, `kaiscore/go.sum`, `reference/k9s/`, `.sdlc/scripts/agent_guard.py`, or `docs/intent/2026-12-04-kopilot-live-voice-steering-intent.md` (`status: proposed`).
  - Executing `gh repo create` or `git push` prior to explicit post-consolidation user approval.

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: Automated Semantic Release, Homebrew Cask & Provenance Pipeline

**As a** `kais` maintainer and end user  
**I want** Conventional Commit PR gating, automated `v0.2.0`+ Release PRs (`release-please` v4), verified static cross-platform builds with SPDX SBOMs and SLSA provenance (GoReleaser v2), and automated Homebrew Cask updates (`cc4i/homebrew-tap`)  
**So that** every release is repeatable, cryptographically verifiable, and installable via `brew install cc4i/tap/kais`.

#### Scenario 1.1: Happy-path `v0.2.0` Release PR, verification, publish, and cross-platform smoke test
```gherkin
Given main carries Conventional Commits (feat(...) across Phases 0-4b and Milestone 007, zero breaking commits), zero prior v* tags, .release-please-manifest.json seeded to {".": "0.1.0"}, and release-please-config.json with release-type "go" and bump-minor-pre-major true
When commits are pushed to main on github.repository == "cc4i/kais" with GitHub App credentials (vars.RELEASE_PLEASE_APP_ID and secrets.RELEASE_PLEASE_APP_PRIVATE_KEY) configured
Then .github/workflows/release.yml runs job release-please using a short-lived GitHub App token scoped explicitly to cc4i/kais (permission-contents: write, permission-pull-requests: write)
And release-please opens Release PR "chore(main): release 0.2.0" modifying ONLY CHANGELOG.md and .release-please-manifest.json (zero .go files touched, and docs/chore/ci/test/refactor/style/build commits hidden from CHANGELOG.md)
And .github/workflows/commit-lint.yml ("Semantic PR Title"), .github/workflows/artifact-integrity.yml ("Docs & SDLC Gates (zero-dependency)" and "Verify Artifact Chain, Firewall & Go Suite"), and .github/workflows/ai-pr-review.yml all trigger on the App-authored Release PR and pass cleanly
When a maintainer merges the Release PR onto main via merge commit
Then release-please tags v0.2.0, publishes GitHub Release v0.2.0, and emits release_created="true" and tag_name="v0.2.0"
And verify-release checks out tag v0.2.0 with fetch-depth 0, installs golangci-lint via golangci/golangci-lint-action@v9 (install-only: true, verified on PATH), and passes make verify, make eval, and make check-bands
And publish downloads syft (appending dirname of steps.download-syft.outputs.cmd to $GITHUB_PATH and verifying syft version), mints a tap token scoped explicitly to cc4i/homebrew-tap (permission-contents: write), runs GoReleaser v2 (>= v2.19) to build static (CGO_ENABLED=0, -tags=netgo, -trimpath) kais and kais-cli binaries for darwin/linux x amd64/arm64 (enforcing kais-cli < 36,700,160 bytes via sh -c post hook), uploads tar.gz archives + checksums.txt + *.spdx.json SBOMs to existing Release v0.2.0 (mode: keep-existing, replace_existing_artifacts: true, changelog.disable: true), updates Casks/kais.rb in cc4i/homebrew-tap with binaries [kais, kais-cli] and macOS quarantine xattr install_steps, and publishes a GitHub SLSA build provenance attestation covering dist/*.tar.gz and dist/checksums.txt
And smoke-test installs cc4i/tap/kais via Homebrew on macos-latest and ubuntu-latest (activating Linuxbrew shellenv in the same step on Ubuntu) and asserts exact equality: "$(kais --version)" == "kais version v0.2.0" and "$(kais-cli --version)" == "kais-cli version v0.2.0" (never substring matching)
```

#### Scenario 1.2: Unauthorized / missing credentials, fork safety, non-conventional PR titles, and least-privilege boundaries
```gherkin
Given a pull request is opened against main with a non-conventional title (e.g., "update readme")
When .github/workflows/commit-lint.yml runs on pull_request (never pull_request_target) with permissions contents: read and pull-requests: read and env GITHUB_TOKEN
Then amannn/action-semantic-pull-request@v6 fails job "Semantic PR Title" until the title conforms to Conventional Commits
When .github/workflows/release.yml runs on a fork (github.repository != "cc4i/kais")
Then job release-please is skipped cleanly without failing the fork's push
When .github/workflows/release.yml runs job release-please on cc4i/kais while both the GitHub App token and secrets.RELEASE_PLEASE_TOKEN are empty
Then release-please fails fast with an actionable credential error (never silently falling back to github.token, which suppresses PR CI checks and deadlocks branch protection)
When job publish runs while both the GitHub App tap token and secrets.HOMEBREW_TAP_TOKEN are empty
Then publish fails fast before invoking GoReleaser rather than publishing a partial release without updating Casks/kais.rb
And every workflow under .github/workflows/*.yml declares explicit least-privilege permissions (with release.yml declaring top-level permissions: {})
```

#### Scenario 1.3: Downstream verification, binary-budget, or rerun-recovery failure
```gherkin
Given release-please creates tag vX.Y.Z and GitHub Release vX.Y.Z on main
When verify-release fails make verify, make eval, or make check-bands
Then publish and smoke-test are skipped (zero binaries uploaded and Casks/kais.rb remains at the prior known-good version)
When kais-cli for any target OS/arch is >= 36,700,160 bytes (35 MiB, matching Makefile:102) during GoReleaser build
Then the kais-cli sh -c post-build hook aborts GoReleaser non-zero before archive upload, attestation, or Homebrew tap publication
When a failed publish job is retried after a partial asset upload
Then release.replace_existing_artifacts: true lets GoReleaser overwrite partial assets idempotently instead of failing with HTTP 422 already_exists
```

---

### Story 2: Runtime Version Wiring & Local Release Tooling

**As a** user running `kais` or `kais-cli`  
**I want** both binaries, the TUI top bar, and the `?` Help overlay to display the injected `-ldflags` release version (`vX.Y.Z`) and fall back cleanly to `v0.2.0-dev` in dev builds  
**So that** version output is authoritative across CLI flags, TUI screens, and Homebrew smoke tests.

#### Scenario 2.1: Version injection across `kais`, `kais-cli`, TUI `?` Help overlay, and `Makefile`
```gherkin
Given cmd/kais-tui is built with -ldflags "-w -s -X main.version=v0.2.0" and kaiscore/cmd/kais-cli is built with GOWORK=off -ldflags "-w -s -X main.version=v0.2.0"
When the user runs "kais --version" or "kais-cli --version"
Then stdout prints exact "kais version v0.2.0" or "kais-cli version v0.2.0" respectively, exits 0, and performs zero cluster, kubeconfig, or LLM calls
When the TUI Model is constructed with Options{Version: "v0.2.0"} and the user opens the "?" Help overlay across wide (96x44), medium (80x24), and narrow-logo (76x24) viewports
Then the rendered Help overlay logo displays "v0.2.0" (never hardcoded "v0.2.0-dev") alongside "by CC", while existing RenderHelpOverlay callers without an explicit version retain "v0.2.0-dev" fallback
When a caller injects control or ANSI escape bytes into Options.Version or RenderHelpOverlayWithVersion
Then SanitizeInline neutralizes all unsafe terminal bytes and falls back to DefaultVersion ("v0.2.0-dev") if empty after sanitization
```

#### Scenario 2.2: `scripts/release.sh` verification path and `make release-snapshot` offline handling
```gherkin
Given scripts/release.sh is invoked with a valid semver tag (e.g., "v0.2.0") without --skip-verify on a clean tree
When scripts/release.sh executes its pre-tag verification step
Then it runs "./.sdlc/scripts/verify.sh" (not the nonexistent "./scripts/verify.sh")
And its tag/push messaging accurately states that automated GitHub releases are driven by release-please on main (never falsely claiming manual tag pushes trigger release.yml)
When scripts/release.sh is invoked with "--dry-run" or an invalid version string (e.g., "0.2.0" without leading "v")
Then "--dry-run" exits 0 without mutating git tags, and invalid versions fail fast with exit code 1
When "make release-snapshot" is executed locally
Then if goreleaser is absent from PATH it exits non-zero with an install hint noting GoReleaser >= v2.19
And if goreleaser is present without syft on PATH it prints an explicit notice and runs "goreleaser release --snapshot --clean --skip=sbom" (running full SBOM snapshot when syft is present)
```

---

### Story 3: Exhaustive `*.md` Documentation Audit & Directive Enforcement

**As a** contributor, user, or coding agent  
**I want** every active Markdown document in the repository to reflect shipped Phases 0–4b and `.sdlc/` paths accurately, with zero broken internal links, zero path/secret leaks, and immutable historical records  
**So that** public onboarding and automated agent execution have zero stale-path traps.

#### Scenario 3.1: Thin `GEMINI.md` adapter, updated `README.md`, and active docs cleanup
```gherkin
Given the full 111-file *.md audit inventory in §3.4
When GEMINI.md is converted to a thin adapter deferring to AGENTS.md
Then GEMINI.md cites zero pre-.sdlc/ paths, retains all 5 firewall tokens (kaiscore, SafeProjection, observe, depguard, make verify) required by eval-kais-architectural-firewalls and evals/manifest.json ref-kais-directives, and is enforced permanently by .sdlc/scripts/check_agents_md.py (PRIMARY_DIRECTIVES and ADAPTER_DIRECTIVES)
And README.md documents shipped Phases 0-4b (Bubble Tea v2 Path D TUI kais, headless kais-cli, 4 :dash cockpits, SafeProjection + Ctrl-V, HITL remediation + audit/undo, optional read-only MCP), Homebrew installation ("brew install cc4i/tap/kais"), minimal kais.yaml quickstart, Apache-2.0 LICENSE link, and verified repo paths with zero "Phase 0+" or "Path C vs Path D" drift and zero backticked bin/* paths that could fail check_agents_md.py on partial local builds
And docs/references/kais_architecture_and_roadmap_report.md retains its historical v1 analysis intact beneath an explicit top-of-file archival banner
And all 19 active docs listed in §3.4 fix every broken link, failing command, src/ starter path, legacy NNN- naming rule, and stale pre-.sdlc/ citation
```

#### Scenario 3.2: Historical immutability, zero leaks, and permanent regression evals
```gherkin
Given all 62 immutable historical and backlog artifacts under docs/{intent,specs,plans,reviews}/ (11 historical intents, 1 untouched backlog intent, 10 approved specs, 12 shipped plans, 28 historical reviews)
When Milestone 007 completes
Then zero of those 62 files have their contents altered
And all tracked *.md files (excluding placeholder template paths in docs/templates/*.template.md) have zero broken relative Markdown links, zero matches for artifact-integrity.yml:45's workstation home-path regex across .claude/.agents/docs, zero local file-URI leaks, and zero deprecated model slugs
And evals/eval-config.json (SHA-256 locked in evals/manifest.json) adds 6 Milestone 007 directive guards with anchored must_not_contain tokens and zero version pinning on .release-please-manifest.json so Release PR bumps (0.1.0 -> 0.2.0) pass make eval cleanly
```

---

### Story 4: Pre-Publish Repo Hygiene, Local `main` Consolidation & GitHub Hard Pause

**As a** repository owner preparing the first public push  
**I want** clean `.gitignore` rules (tracking `.claude/{skills,agents}` symlinks while excluding caches and personal settings), a fast-forward consolidated local `main` preserving every `shipped:` SHA, pruned local branches, and a strict pause before remote GitHub operations  
**So that** the initial public push is clean, auditable, and human-authorized.

#### Scenario 4.1: Hygiene, local linear `main` consolidation, and hard pause before GitHub ops
```gherkin
Given .gitignore tracks .claude/skills and .claude/agents symlinks via "!.claude/skills" and "!.claude/agents" (no trailing slash) and Commit 1 stages both symlinks explicitly (git ls-files -s mode 120000) while ignoring .claude/* (including .claude/settings.local.json), reference/k9s/, bin/, dist/, *.out, and __pycache__/
And Milestone 007 ships its two-commit pair on feat/007-release-pipeline-docs-audit-tidy (including tracking untouched backlog docs/intent/2026-12-04-kopilot-live-voice-steering-intent.md referenced by docs/plans/00-ROADMAP.md and docs/INDEX.md)
When local consolidation fast-forwards main via "git checkout main && git merge --ff-only feat/007-release-pipeline-docs-audit-tidy" and prunes the 9 merged local feat/001..feat/007 branches via "git branch -d"
Then every historical shipped: SHA (78657f2 through Milestone 007) remains a direct ancestor of main
And "make clean && make verify && make eval && make check-bands" exits 0 on main with a clean working tree
Then execution MUST hard-pause and present the verified local main state for explicit human approval; any subsequent "git push -u origin main" is executed directly by the human maintainer outside agent_guard.py hooks (never weakening agent_guard.py)
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram (Mermaid)

```mermaid
flowchart LR
  subgraph Local["Local Repo & Pre-Publish Gate"]
    DEV["feat/007 -> ff-only main\n(Zero GitHub Ops Until Approved)"]
    VER["make verify && make eval\n&& make check-bands"]
    DEV --> VER
  end

  subgraph GH_PR["GitHub PR & Push Gates"]
    CL["commit-lint.yml\n(Semantic PR Title @v6)"]
    AI["artifact-integrity.yml\n(docs + golangci@v9 + Go -race + evals)"]
    APR["ai-pr-review.yml & ai-evals.yml\n(least-privilege contents: read)"]
  end

  subgraph GH_REL["Unified Release Pipeline (.github/workflows/release.yml on main)"]
    APP["GitHub App Token\n(vars.RELEASE_PLEASE_APP_ID +\nsecrets.RELEASE_PLEASE_APP_PRIVATE_KEY;\nPAT fallback, fail-fast if empty)"]
    RP["Job 1: release-please@v4\n(cc4i/kais guard, release-type: go ->\nCHANGELOG.md + manifest; 0 .go edits)"]
    VR["Job 2: verify-release\n(checkout tag, fetch-depth: 0,\ngolangci@v9 install-only, verify/eval/bands)"]
    PUB["Job 3: publish\n(download-syft -> GITHUB_PATH,\nGoReleaser >= v2.19 + attest@v2)"]
    SMK["Job 4: smoke-test\n(macos-latest + ubuntu-latest\nexact --version == tag_name)"]

    APP --> RP
    RP -- "release_created == true\n+ tag_name" --> VR
    VR --> PUB
    PUB --> SMK
  end

  subgraph ART["Published Artifacts & Tap"]
    GHREL["GitHub Release vX.Y.Z\n(tar.gz, checksums.txt,\n*.spdx.json, SLSA Attestation)"]
    TAP["github.com/cc4i/homebrew-tap\n(Casks/kais.rb: kais + kais-cli\n+ macOS xattr install_steps)"]
  end

  Local -. "Hard Pause -> Human Approval -> Human git push" .-> GH_REL
  RP -- "Opens Release PR\nchore(main): release 0.2.0" --> GH_PR
  PUB --> GHREL
  PUB --> TAP
  TAP --> SMK
```

### 3.2 Sequence Diagrams (Complex Flows)

#### Flow A: Automated Release Lifecycle (`release.yml`) & Failure Abort Branches

```mermaid
sequenceDiagram
  autonumber
  actor Maintainer
  participant Main as cc4i/kais (main)
  participant RP as Job 1: release-please@v4
  participant PRCI as commit-lint + artifact-integrity + ai-pr-review
  participant VR as Job 2: verify-release
  participant PUB as Job 3: publish (GoReleaser v2 + Syft + Attest)
  participant Tap as cc4i/homebrew-tap
  participant SMK as Job 4: smoke-test (macOS + Ubuntu)

  Maintainer->>Main: Merge feat/fix PRs (Conventional Commits)
  Main->>RP: Trigger release.yml (push main on cc4i/kais)
  RP->>RP: Mint scoped App token (or PAT fallback; fail fast if empty)
  RP->>PRCI: Open/update Release PR "chore(main): release 0.2.0" (0 .go files)
  PRCI-->>Maintainer: Semantic PR Title + docs/Go/evals green
  Maintainer->>Main: Merge Release PR (--merge)
  Main->>RP: Trigger release.yml (push main)
  RP->>Main: Tag v0.2.0 + create GitHub Release v0.2.0
  RP->>VR: Output release_created=true, tag_name=v0.2.0
  VR->>VR: Checkout tag v0.2.0 (fetch-depth: 0), install golangci@v9, run verify/eval/bands
  alt Verification fails
    VR-->>Maintainer: Abort pipeline (0 binaries uploaded, tap untouched)
  else Verification passes
    VR->>PUB: Proceed to publish
    PUB->>PUB: Check tap token non-empty; download syft -> GITHUB_PATH -> syft version
    alt Tap token missing or kais-cli >= 35 MiB
      PUB-->>Maintainer: Fail fast (abort before upload/tap push)
    else Builds within budget
      PUB->>Main: Upload tar.gz, checksums.txt, *.spdx.json (keep-existing + replace_existing_artifacts)
      PUB->>Tap: Push Casks/kais.rb (kais + kais-cli + xattr install_steps)
      PUB->>Main: attest-build-provenance@v2 (dist/*.tar.gz + dist/checksums.txt)
      PUB->>SMK: Trigger cross-platform smoke test
      SMK->>Tap: brew install --cask cc4i/tap/kais (macOS + Linuxbrew)
      SMK->>SMK: Assert exact kais --version == "kais version v0.2.0" & kais-cli --version == "kais-cli version v0.2.0"
      SMK-->>Maintainer: Release verified end-to-end
    end
  end
```

#### Flow B: Local Consolidation & Hard Pause Before Human GitHub Bootstrap

```mermaid
sequenceDiagram
  autonumber
  actor User as Maintainer (@cc4i)
  participant Agent as Stage 3 Builder
  participant Git as Local Git Repo
  participant GH as GitHub (cc4i/kais & cc4i/homebrew-tap)

  Agent->>Git: Two-commit ship on feat/007-release-pipeline-docs-audit-tidy
  Agent->>Git: git checkout main && git merge --ff-only feat/007-...
  Agent->>Git: make clean && make verify && make eval && make check-bands
  alt Any check fails or shipped SHA unreachable
    Git-->>Agent: Abort consolidation; fix before pause
  else All checks exit 0 on main
    Agent->>Git: git branch -d feat/001..feat/007 (safe merged prune of 9 feature branches)
    Agent-->>User: HARD PAUSE — report local main SHA & verification proof; request explicit approval
    User-->>User: Human executes GitHub repo creation, secrets/vars setup & git push -u origin main (outside agent_guard.py)
    User->>GH: gh repo create + git push -u origin main
  end
```

### 3.3 Configuration Schemas & Code Contracts

#### 1. `release-please-config.json` & `.release-please-manifest.json`
- **`.release-please-manifest.json`**: `{ ".": "0.1.0" }`. Combined with existing `feat(...)` commits on `main` (verified zero breaking commits across all `47` commits `f608495..a90122d`), `release-please` treats `feat` as a minor bump pre-1.0 by default and cleanly proposes **`v0.2.0`** (`chore(main): release 0.2.0`) while updating the manifest to `"0.2.0"`. Setting `"bump-minor-pre-major": true` additionally ensures any pre-1.0 breaking change bumps minor rather than jumping prematurely to `v1.0.0`.
- **`release-please-config.json`**:
  - `"$schema": "https://raw.githubusercontent.com/googleapis/release-please/main/schemas/config.json"`
  - `"release-type": "go"`, `"include-v-in-tag": true`, `"bump-minor-pre-major": true`
  - `"packages": { ".": { "changelog-path": "CHANGELOG.md" } }` (zero `extra-files`, guaranteeing zero `.go` modifications in Release PRs)
  - `"changelog-sections"`: visible `feat` (`Features`), `fix` (`Bug Fixes`), `perf` (`Performance Improvements`), `revert` (`Reverts`); hidden (`"hidden": true`): `docs`, `chore`, `ci`, `test`, `refactor`, `style`, `build`.

#### 2. `.goreleaser.yaml` (GoReleaser v2.19+ Schema)
- `version: 2`, `project_name: kais`.
- `release: { github: { owner: cc4i, name: kais }, mode: keep-existing, replace_existing_artifacts: true }`; `changelog: { disable: true }`.
- `builds`:
  - `id: kais`: `dir: .`, `main: ./cmd/kais-tui`, `binary: kais`, `env: [CGO_ENABLED=0]`, `flags: [-trimpath]`, `tags: [netgo]`, `ldflags: ["-s -w -X main.version=v{{.Version}}"]`, `goos: [darwin, linux]`, `goarch: [amd64, arm64]`.
  - `id: kais-cli`: `dir: kaiscore`, `main: ./cmd/kais-cli`, `binary: kais-cli`, `env: [CGO_ENABLED=0, GOWORK=off]`, `flags: [-trimpath]`, `tags: [netgo]`, `ldflags: ["-s -w -X main.version=v{{.Version}}"]`, `goos: [darwin, linux]`, `goarch: [amd64, arm64]`, with `hooks.post` invoking an explicit POSIX shell (`sh -c 'size=$(wc -c < "$1" | tr -d " "); test "$size" -lt 36700160 || { echo "kais-cli ($size bytes) >= 35 MiB budget" >&2; exit 1; }' _ "{{ .Path }}"`) because GoReleaser parses hook commands with `shlex` (no implicit shell) and passes the absolute built binary path via `{{ .Path }}`.
- `archives`: `id: default`, `ids: [kais, kais-cli]`, `formats: [tar.gz]`, `name_template: "{{ .ProjectName }}_{{ .Version }}_{{ .Os }}_{{ .Arch }}"`, `files: [LICENSE, README.md]`.
- `checksum: { name_template: checksums.txt }`.
- `sboms`: `id: archive-sbom`, `artifacts: archive`, `cmd: syft`, `args: ["$artifact", "--output", "spdx-json=$document"]`, `documents: ["${artifact}.spdx.json"]`.
- `homebrew_casks`:
  - `name: kais`, `ids: [default]`, `binaries: [kais, kais-cli]`, `homepage: https://github.com/cc4i/kais`, `description: "AI-powered, model-agnostic Kubernetes SRE terminal and headless engine"`, `license: Apache-2.0` *(accepted by GoReleaser `config.HomebrewCask` metadata; Homebrew Cask DSL emits no `license` stanza)*, `directory: Casks`.
  - `repository: { owner: cc4i, name: homebrew-tap, branch: main, token: "{{ .Env.HOMEBREW_TAP_TOKEN }}" }`.
  - `hooks.post.install_steps` (GoReleaser `>= v2.19` declarative string DSL matching Homebrew `postflight_steps`, clearing macOS quarantine on BOTH binaries; `/usr/bin/xattr -dr` exits `0` even when the attribute is absent):
    ```yaml
    hooks:
      post:
        install_steps: |
          on_macos do
            run "/usr/bin/xattr", args: ["-dr", "com.apple.quarantine", "{{ .StagedPath }}/kais"]
            run "/usr/bin/xattr", args: ["-dr", "com.apple.quarantine", "{{ .StagedPath }}/kais-cli"]
          end
    ```

#### 3. GitHub Actions Workflows
- **`.github/workflows/commit-lint.yml`**:
  - `on: pull_request: types: [opened, edited, synchronize, reopened]` (never `pull_request_target`)
  - `permissions: { contents: read, pull-requests: read }`
  - Single job `name: Semantic PR Title` invoking `amannn/action-semantic-pull-request@v6` with `env: { GITHUB_TOKEN: ${{ secrets.GITHUB_TOKEN }} }` (default Conventional Commit types natively allow `chore(main): release X.Y.Z`).
- **`.github/workflows/release.yml`**:
  - `on: push: branches: [main]`; `concurrency: { group: release-${{ github.ref }}, cancel-in-progress: false }`; top-level `permissions: {}`.
  - **Job `release-please`** (`if: github.repository == 'cc4i/kais'`, `permissions: { contents: write, pull-requests: write }`):
    - Step `id: app-token` (`if: ${{ vars.RELEASE_PLEASE_APP_ID != '' }}`): `actions/create-github-app-token@v2` with `app-id: ${{ vars.RELEASE_PLEASE_APP_ID }}`, `private-key: ${{ secrets.RELEASE_PLEASE_APP_PRIVATE_KEY }}`, `repositories: kais`, `permission-contents: write`, `permission-pull-requests: write`.
    - Step fail-fast token check (via `env: RP_TOKEN: ${{ steps.app-token.outputs.token || secrets.RELEASE_PLEASE_TOKEN }}`): exits `1` with actionable setup guidance when `RP_TOKEN` is empty (zero silent `github.token` fallback).
    - Step `id: release`: `googleapis/release-please-action@v4` with `token: ${{ steps.app-token.outputs.token || secrets.RELEASE_PLEASE_TOKEN }}`, `config-file: release-please-config.json`, `manifest-file: .release-please-manifest.json`, exposing `release_created`, `tag_name`, `version`.
  - **Job `verify-release`** (`needs: release-please`, `if: ${{ needs.release-please.outputs.release_created == 'true' }}`, `permissions: { contents: read }`):
    - Checks out `ref: ${{ needs.release-please.outputs.tag_name }}` (`fetch-depth: 0`), installs Go via `go-version-file: go.mod` (`1.26.11`), Python `3.12`, and `golangci/golangci-lint-action@v9` (`version: v2.13.2`, `install-only: true`), asserts `command -v golangci-lint`, and runs `make verify && make eval && make check-bands`.
  - **Job `publish`** (`needs: [release-please, verify-release]`, `if: ${{ needs.release-please.outputs.release_created == 'true' }}`, `permissions: { contents: write, id-token: write, attestations: write }`):
    - Checks out `tag_name` (`fetch-depth: 0`), sets up Go via `go-version-file: go.mod`.
    - Step `id: download-syft`: `anchore/sbom-action/download-syft@v0`, followed by a shell step exporting `SYFT_DIR=$(dirname "${{ steps.download-syft.outputs.cmd }}")` to `$GITHUB_PATH` and verifying `PATH="$SYFT_DIR:$PATH" syft version` (since GitHub Actions applies `$GITHUB_PATH` starting in subsequent steps).
    - Step `id: tap-token` (`if: ${{ vars.RELEASE_PLEASE_APP_ID != '' }}`): `actions/create-github-app-token@v2` with `owner: cc4i`, `repositories: homebrew-tap`, `permission-contents: write`.
    - Fail-fast check ensuring `steps.tap-token.outputs.token || secrets.HOMEBREW_TAP_TOKEN` is non-empty before running GoReleaser.
    - Runs `goreleaser/goreleaser-action@v6` (`version: '~> v2'`, `args: release --clean`) with `GITHUB_TOKEN: ${{ secrets.GITHUB_TOKEN }}` and `HOMEBREW_TAP_TOKEN: ${{ steps.tap-token.outputs.token || secrets.HOMEBREW_TAP_TOKEN }}`.
    - Runs `actions/attest-build-provenance@v2` with multiline `subject-path` covering `dist/*.tar.gz` and `dist/checksums.txt`.
  - **Job `smoke-test`** (`needs: [release-please, publish]`, `if: ${{ needs.release-please.outputs.release_created == 'true' }}`, `permissions: { contents: read }`):
    - Matrix `[macos-latest, ubuntu-latest]` (`fail-fast: false`).
    - On `ubuntu-latest`, activates Linuxbrew via its standard runner `brew shellenv` prefix in the install/verify step (or exports it to `$GITHUB_PATH`), runs `brew update && brew install --cask cc4i/tap/kais`.
    - On `macos-latest`, runs `brew update && brew install --cask cc4i/tap/kais`.
    - Asserts exact output equality: `[ "$(kais --version)" = "kais version ${TAG}" ]` and `[ "$(kais-cli --version)" = "kais-cli version ${TAG}" ]`.
- **Existing Workflows Hardening**:
  - `.github/workflows/artifact-integrity.yml:70-74`: upgrade `golangci/golangci-lint-action@v7` + invalid `skip-build: true` to `golangci/golangci-lint-action@v9` + `install-only: true` (`version: v2.13.2`), asserting `command -v golangci-lint` before `make verify`.
  - `.github/workflows/ai-pr-review.yml:1-21`: add explicit top-level `permissions: { contents: read }`.
  - `.github/workflows/ai-evals.yml:1-21`: add explicit top-level `permissions: { contents: read }` and fix stale `paths:` (`L5`: replace `'REVIEW.md'` with `'docs/REVIEW.md'` and remove deleted `'.gemini/**'`).

#### 4. Runtime Version Injection, Build & Governance Contracts
- **`internal/tui/overlay.go` (`L82, L109, L127, L135`) & `internal/tui/model.go` (`L2317`)**:
  - Export `RenderHelpOverlayWithVersion(km KeyMap, scrollOffset int, version string, theme Theme, width, height int) RenderResult` passing `version` (sanitized and defaulted via `renderKaisLogo` at `internal/tui/views.go:1434`) to all 3 `renderKaisLogo(...)` branches (`overlay.go:109, 127, 135`).
  - Keep `RenderHelpOverlay(km KeyMap, scrollOffset int, theme Theme, width, height int) RenderResult` delegating to `RenderHelpOverlayWithVersion(km, scrollOffset, DefaultVersion, theme, width, height)` so zero existing `internal/tui/views_test.go` signatures break.
  - Update `internal/tui/model.go:2317` to call `RenderHelpOverlayWithVersion(m.keyMap, m.overlayScroll, m.version, m.theme, m.width, bodyH)`.
- **`kaiscore/cmd/kais-cli/root.go` (`L72-84`)**:
  - Add `var version = "v0.2.0-dev"` (standalone in `kaiscore`, zero `internal/tui` import, preserving `depguard` Rule 1).
  - Set `Version: version` on the root `*cobra.Command`, and wire `if deps.stdout != nil { root.SetOut(deps.stdout) }` and `if deps.stderr != nil { root.SetErr(deps.stderr) }` (matching `cmd/kais-tui/root.go:63-68`) so `--version` outputs deterministically to `deps.stdout` across both `main()` and `runMain()` tests.
- **`Makefile` (`L15, L38-46, L97, L113, L169`) & `scripts/release.sh` (`L83, L94, L97-98`)**:
  - `build-cli` (`Makefile:97`) adds `-trimpath` and `-ldflags "-w -s -X main.version=$(VERSION)"` (matching `build` at `Makefile:113`, which also adds `-trimpath`).
  - Add `release-snapshot` target (`.PHONY`, `help`): checks `command -v goreleaser` (exiting non-zero with an install hint noting `>= v2.19` when absent), and runs `goreleaser release --snapshot --clean --skip=sbom` with a notice when `syft` is absent (or `goreleaser release --snapshot --clean` when `syft` is present).
  - Clean `init` (`Makefile:44-45`) to create only canonical directories (`.agents/skills`, `.agents/agents`, `.githooks`, `docs/*`, `evals`, `scripts` — removing legacy `.gemini/*`, `.claude/commands`, `.claude/agents`, `.cursor/rules`) and `chmod +x` `.sdlc/scripts/*.{sh,py}` + `scripts/*.sh` + `evals/*.py` + `.githooks/*`.
  - Clean `clean` (`Makefile:169`) to also remove nested `__pycache__` directories under `.sdlc/`, `scripts/`, and `evals/`.
  - Fix `scripts/release.sh:83` from `bash ./scripts/verify.sh` to `bash ./.sdlc/scripts/verify.sh`, and update `L94, L97-98` so it does not falsely claim manual tag pushes trigger `release.yml`.
- **`.sdlc/scripts/check_agents_md.py` (`L12, L37-39`)**:
  - Add `"GEMINI.md"` to `PRIMARY_DIRECTIVES` and `ADAPTER_DIRECTIVES` (and update the docstring at `L12`) so `GEMINI.md` path validity, word ceiling, `AGENTS.md` deferral, and exact uppercase git case tracking are permanently enforced by `make verify` and `artifact-integrity.yml`.
- **`.gitignore` (`L32-37`)**:
  - Replace `!.claude/skills/` and `!.claude/agents/` with `!.claude/skills` and `!.claude/agents` (removing trailing slashes so Git tracks the two symlinks pointing to `../.agents/{skills,agents}` at mode `120000`), while continuing to ignore `.claude/*` (including `.claude/settings.local.json`).
- **Permanent Milestone `007` Evals (`evals/eval-config.json` + `evals/manifest.json`)**:
  - Add 6 focused directive checks raising the suite from `41` to `47` checks (respecting `evals/run_evals.py:56-91` per-target `must_contain` and raw-substring `must_not_contain` semantics, and NEVER pinning `"0.1.0"` inside `.release-please-manifest.json`):
    1. `eval-release-goreleaser` (`targets: [".goreleaser.yaml"]`): `version: 2`, `homebrew_casks`, `keep-existing`, `replace_existing_artifacts: true`, `CGO_ENABLED=0`, `GOWORK=off`, `kais-cli`, `36700160`, `Apache-2.0`, `com.apple.quarantine`, `spdx-json`.
    2. `eval-release-please` (`targets: ["release-please-config.json"]`): `"release-type": "go"`, `bump-minor-pre-major`, `CHANGELOG.md`.
    3. `eval-release-workflows` (`targets: [".github/workflows/release.yml"]`): `googleapis/release-please-action@v4`, `goreleaser/goreleaser-action@v6`, `golangci/golangci-lint-action@v9`, `install-only: true`, `actions/attest-build-provenance@v2`, `actions/create-github-app-token@v2`, `GITHUB_PATH`, `github.repository == 'cc4i/kais'`, `make verify`, `make eval`, `make check-bands`; `must_not_contain`: `skip-build`, `|| github.token`.
    4. `eval-release-commit-lint` (`targets: [".github/workflows/commit-lint.yml"]`): `amannn/action-semantic-pull-request@v6`, `Semantic PR Title`, `GITHUB_TOKEN`, `pull-requests: read`; `must_not_contain`: `pull_request_target`.
    5. `eval-release-version-wiring` (`targets: ["kaiscore/cmd/kais-cli/root.go"]`): `Version:`, `var version`, `SetOut(deps.stdout)`.
    6. `eval-release-docs-hygiene` (`targets: ["GEMINI.md", "README.md", "docs/architecture/SCALING_AND_CODEGRAPH.md", ".agents/skills/verifier-loop/SKILL.md", ".agents/skills/pr-review/SKILL.md"]`, `must_contain: []`): anchored `must_not_contain` tokens ``"`scripts/agent_guard.py`"``, ``"`scripts/check_agents_md.py`"``, ``"`scripts/generate_docs_index.py`"``, `"./scripts/verify.sh"`, `"../../scripts/verify.sh"`, `"sdlc-guard.json"`, `".gemini/skills/"`, `"make review-pr"`, `"src.cli"`.
  - Refresh `evals/manifest.json` SHA-256 via `python3 .sdlc/scripts/audit_eval_integrity.py --update-manifest`.

### 3.4 Complete `*.md` Documentation Audit Matrix (All 111 Disk Files)

Verified on 2026-12-04 (`108` tracked + `3` untracked `*.md` = `111` total; exact partition `62 + 19 + 29 + 1 = 111`; `0` workstation path leaks, `0` local file-URI leaks, `0` deprecated model slugs across all `111` files):

| Category | Count | Files & Verified Audit Findings / Actions |
| :--- | :---: | :--- |
| **Immutable Historical & Backlog Records (Read-Only, Zero Edits)** | 62 | `docs/intent/`: `11` historical intents (`10` accepted + `1` superseded) + `1` untouched backlog intent (`2026-12-04-kopilot-live-voice-steering-intent.md`, `status: proposed`, staged untouched in git so `00-ROADMAP.md:39` & `INDEX.md:14` resolve in CI); `docs/specs/`: `10` approved specs; `docs/plans/`: `12` shipped plans; `docs/reviews/`: `28` historical reports. Verified: 0 broken links, 0 leaks, 0 deprecated models. |
| **Active Docs Requiring Edits** | 19 | 1. `GEMINI.md` (`L10,12,30,32,33,51,52`): thin adapter deferring to `AGENTS.md`, retaining all 5 firewall tokens.<br>2. `README.md` (`L6,39,60`): public-launch rewrite reflecting shipped Phases 0–4b, `v3.0` ref, `brew install cc4i/tap/kais`, `kais.yaml` quickstart, `LICENSE`, avoiding backticked `bin/*` paths.<br>3. `AGENTS.md` (`L26,33`): remove `"and Path C spike evaluation"`; add `charm.land` to Rule 1.<br>4. `docs/architecture/SCALING_AND_CODEGRAPH.md` (`L13,76,77,91`): fix broken link `../../scripts/verify.sh` -> `../../.sdlc/scripts/verify.sh`; replace Python `src/`/`ReviewAgent.review_files` and legacy `NNN-title.md` with `kais` Go packages & dated plans.<br>5. `docs/references/kais_architecture_and_roadmap_report.md` (`L1-6`): prepend explicit archival banner; preserve v1 `k9s` body intact.<br>6. `docs/references/README.md` (`L7,8,12`): update `v2.1` -> `v3.0`, retire Path C toggle/spike wording.<br>7. `docs/references/lessons.md` (`L5`): align `CLAUDE.md and DSH.md` -> `CLAUDE.md and GEMINI.md`.<br>8. `docs/reviews/README.md` (`L2`): align bare `REVIEW.md` -> `docs/REVIEW.md`.<br>9. `docs/REVIEW.md` (`L17,27`): align `docs/plans/NNN-*.md` / `docs/reviews/NNN-slug.md` -> dated `YYYY-MM-DD-*.md` (retaining all 5 firewall tokens).<br>10. `docs/FEATURE-MAP.md`: document Milestone `007` surfaces, `47 checks`, and stamp `<commit1-sha>` in Commit 2.<br>11. `docs/plans/00-ROADMAP.md`: track Milestone `007` `IN_CONSTRUCTION` -> `COMPLETED`.<br>12. `docs/INDEX.md`: auto-regenerated via `make docs-index`.<br>13. `.agents/agents/verifier.md` (`L29`): remove mandatory `agent_surfaces.py check` line (fails on intentionally retained `GEMINI.md` per Q2).<br>14. `.agents/agents/architect.md` (`L19`): replace `src/` with `kaiscore/`, `cmd/`, `internal/`, `pkg/`.<br>15. `.agents/skills/verifier-loop/SKILL.md` (`L11`): `./scripts/verify.sh` -> `./.sdlc/scripts/verify.sh`.<br>16. `.agents/skills/pr-review/SKILL.md` (`L3,12`): replace nonexistent `make review-pr` & `python3 -m src.cli review-pr` with `make verify`, `make audit`, `make eval`, and `.github/workflows/ai-pr-review.yml`.<br>17. `.agents/skills/intent-capture/SKILL.md` (`L18`): replace legacy `docs/intent/NNN-[feature-slug].md` -> `docs/intent/YYYY-MM-DD-[feature-slug]-intent.md`.<br>18. `.agents/skills/spec-architect/SKILL.md` (`L8,23`): replace legacy `docs/specs/NNN-[feature-slug].md` -> `docs/specs/YYYY-MM-DD-[feature-slug]-design.md` (so new specs never bypass `check_docs_chain.py:572-574` `check_spec_alternatives()`).<br>19. `.agents/skills/drift-report/SKILL.md` (`L3,8`): replace `src/` -> `kaiscore/`, `cmd/`, `internal/`, `pkg/`. |
| **Active Pre-Spec Docs Audited Clean (Zero Edits)** | 29 | `CLAUDE.md`, `.github/copilot-instructions.md`, `docs/adr/001-kaiscore-architecture.md`, `docs/{intent,specs,plans}/README.md`, `docs/references/{kais_master_design_plan,operational-recipes,companion-plugins}.md`, `docs/templates/*.template.md` (`5` templates), `.agents/agents/{engineer,product-owner}.md`, `.agents/skills/{adversarial-review,plan-author,secure-api-design,tdd}/SKILL.md` + `tdd/{mocking,tests}.md`, `evals/README.md`, `kaiscore/skills/*/SKILL.md` (`5` runbooks), and Milestone `007` intent (`docs/intent/2026-12-04-release-pipeline-docs-audit-tidy-intent.md`). |
| **New Milestone `007` Spec** | 1 | `docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md` (this file). |

*(Note: `.sdlc/scripts/agent_surfaces.py` is an upstream multi-tool utility whose Rule 1 flags `GEMINI.md` for removal; `kais` intentionally retains `GEMINI.md` as a thin adapter per Intent Q2 and `evals/eval-config.json:49` / `evals/manifest.json:46`, while adopting Rule 2's `.claude/{skills,agents}` symlink tracking fix.)*

---

## 4. Alternatives Considered & Trade-Offs

1. **Homebrew Formula (`brews`) vs. Homebrew Cask (`homebrew_casks` with `install_steps`)**:
   - *Declined*: Legacy GoReleaser `brews` and raw Ruby `hooks.post.install` (`postflight`) blocks are deprecated upstream in GoReleaser v2 and modern Homebrew (`Calling postflight is deprecated!`).
   - *Chosen*: GoReleaser `>= v2.19` `homebrew_casks` writing `Casks/kais.rb` with `binaries: [kais, kais-cli]` and declarative `hooks.post.install_steps` (`on_macos` + `run "/usr/bin/xattr"` for both binaries), which supports both macOS and Linuxbrew and eliminates deprecation warnings.
2. **Default `GITHUB_TOKEN` vs. Scoped GitHub App Token (`actions/create-github-app-token@v2`)**:
   - *Declined*: Using `secrets.GITHUB_TOKEN` for `release-please` prevents GitHub Actions from triggering PR checks (`artifact-integrity.yml`, `commit-lint.yml`) on Release PRs (deadlocking branch protection) and cannot push across repositories to `cc4i/homebrew-tap`.
   - *Chosen*: Short-lived GitHub App installation tokens with explicit repo & permission scopes (`kais`: `contents: write`, `pull-requests: write`; `homebrew-tap`: `contents: write`) gated via non-secret `vars.RELEASE_PLEASE_APP_ID`, with Fine-Grained PAT fallback (`secrets.RELEASE_PLEASE_TOKEN` / `secrets.HOMEBREW_TAP_TOKEN`) and fail-fast checks when neither credential is configured.
3. **Sticky `"release-as": "0.2.0"` vs. Seeded `.release-please-manifest.json` (`"0.1.0"`)**:
   - *Declined*: Setting `"release-as": "0.2.0"` in `release-please-config.json` requires a manual follow-up PR to remove it after `v0.2.0` ships; seeding `"0.2.0"` directly in the manifest causes `release-please` to skip `v0.2.0` and propose `v0.3.0`.
   - *Chosen*: Seed `.release-please-manifest.json` to `{".": "0.1.0"}` with `"bump-minor-pre-major": true`. Existing `feat(...)` commits on `main` (verified zero breaking commits) automatically produce `chore(main): release 0.2.0` as the inaugural Release PR and advance the manifest cleanly to `0.2.0`.
4. **Standalone `GEMINI.md` Rewrite vs. Thin Adapter Deferring to `AGENTS.md`**:
   - *Declined*: Maintaining a second standalone 53-line directive copy caused the exact pre-`.sdlc/` drift found in Gap 3 and diverges from `CLAUDE.md`.
   - *Chosen*: Thin `GEMINI.md` adapter deferring to `AGENTS.md` (per Q2), preserving the 5 firewall tokens checked by `evals/eval-config.json:46-57` and `evals/manifest.json:42-55`, and adding `"GEMINI.md"` to `.sdlc/scripts/check_agents_md.py`.
5. **Squash/Rebase Branch Consolidation vs. `--ff-only` Linear Consolidation onto `main`**:
   - *Declined*: Squashing or rebasing `feat/001`..`feat/007` rewrites commit SHAs and orphans every `shipped: <sha>` stamp in `docs/plans/*.md`, breaking `check_docs_chain.py`.
   - *Chosen*: Verified all `10` local branches (`main` `f608495` + `9` `feat/*` branches through `feat/007`) form a strict linear ancestor chain; `git checkout main && git merge --ff-only feat/007-...` preserves every `shipped:` SHA with zero merge conflicts, followed by safe `git branch -d` pruning of the `9` merged `feat/*` branches.

---

## 5. Policy, Security, Risks & Existing Test Preservation

- **Least-Privilege CI & Supply Chain**: Explicit `permissions:` across all `.github/workflows/*.yml` (top-level `permissions: {}` in `release.yml`), `pull_request` (never `pull_request_target`) in `commit-lint.yml`, short-lived repo-and-permission-scoped GitHub App tokens with fail-fast missing-token guards, fork guard (`github.repository == 'cc4i/kais'`), static `-trimpath` builds, SHA-256 `checksums.txt`, Syft SPDX SBOMs, and Sigstore-backed SLSA attestations (`actions/attest-build-provenance@v2`).
- **Architectural Firewalls Preserved**: Zero `internal/tui` imports in `kaiscore/cmd/kais-cli/root.go` (Rule 1); zero `k8s.io/*` or `adk`/`genai` boundary changes (Rules 2 & 3); zero `SafeProjection` or `observe` default changes; zero `go.mod`/`go.sum` modifications.
- **Offline Verification & Rerun Recovery**: Neither `goreleaser` nor `syft` is required locally on `PATH` for `make verify`, `make eval`, or `make check-bands`. Local Stage 3 proofs validate `.goreleaser.yaml` and GitHub workflow YAML structure via stdlib/Python checks, Go `-ldflags` compilation (`make build` & `make build-cli` with `< 35 MiB` budget check), and exact `--version` output. In CI, `release.replace_existing_artifacts: true` allows safe reruns of `publish` after partial uploads; if `verify-release` fails after `release-please` created an empty release/tag, delete the empty GitHub Release + tag (or fix on `main` and re-run) before cutting the replacement release.
- **Existing Test Preservation**: Zero existing assertions weakened or deleted across `internal/tui/views_test.go`, `internal/tui/model_test.go`, `cmd/kais-tui/root_test.go`, `kaiscore/cmd/kais-cli/cli_test.go`, or `evals/manifest.json` reference/mutant graders.
- **Human GitHub Bootstrap Runbook (Post-Pause Only — Executed Directly by Maintainer Outside `agent_guard.py`)**: After explicit human approval on consolidated local `main`, the maintainer runs:
  1. `gh repo create cc4i/kais --public --source=. --remote=origin` (or `git remote add origin git@github.com:cc4i/kais.git`) and `gh repo create cc4i/homebrew-tap --public --add-readme`.
  2. Configure GitHub App installed on `cc4i/kais` (`contents: write`, `pull-requests: write`) and `cc4i/homebrew-tap` (`contents: write`), setting `vars.RELEASE_PLEASE_APP_ID` and `secrets.RELEASE_PLEASE_APP_PRIVATE_KEY` on `cc4i/kais` (or Fine-Grained PAT fallback `secrets.RELEASE_PLEASE_TOKEN` + `secrets.HOMEBREW_TAP_TOKEN`).
  3. Enable branch protection on `main` requiring exact job checks: **`Docs & SDLC Gates (zero-dependency)`**, **`Verify Artifact Chain, Firewall & Go Suite`**, and **`Semantic PR Title`**, with merge commits only (disallowing squash/rebase to preserve `shipped:` SHAs).
  4. Execute `git push -u origin main` directly (outside agent hooks so `.sdlc/scripts/agent_guard.py:628-633` remains intact). Inspect the auto-opened `chore(main): release 0.2.0` Release PR (cleaning any `compare/v0.1.0...v0.2.0` link in the inaugural `CHANGELOG.md` if generated without a `v0.1.0` tag), and merge via `gh pr merge --merge` to publish `v0.2.0`.

---

## 6. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] PASSED by 3-of-3 unanimous independent read-only skeptics on Round 2 ≤ 3 (`s07-skeptic-rel`, `s07-skeptic-docs`, `s07-skeptic-gov`; 0 confirmed Blockers; [`docs/reviews/2026-12-04-release-pipeline-docs-audit-tidy-spec-validation.md`](../reviews/2026-12-04-release-pipeline-docs-audit-tidy-spec-validation.md)).
- **Sign-off**: [x] Approved on 2026-12-04 (ready for Stage 2b Plan authoring at `status: draft`)
- **Ready for Stage 2b (Plan)**: `docs/plans/YYYY-MM-DD-release-pipeline-docs-audit-tidy-plan.md`
