---
slug: release-pipeline-docs-audit-tidy
kind: plan
status: shipped
shipped: ee8b193
parent: docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md
---

# Plan: Gemini-Written, adk-python-Style Release Notes

**Linked Spec**: [`docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md`](../specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md)  
**Date**: 2026-12-10  
**Status**: Shipped (`ee8b193`, 2026-12-10)

## 1. Problem

GitHub's generated notes (`.github/release.yml`) list **PR titles**. A release built from one large PR (v0.7.0 = PR #26: 6 `feat`, 6 `fix`) collapses into a single line, so users can't see what changed. The Install/Verify footer then sits after `**Full Changelog**`, which is not the last line.

Target: the [`google/adk-python` releases](https://github.com/google/adk-python/releases) layout. Short, user-facing bullets grouped by section and tagged by component, ending with `**Full Changelog**`.

## 2. Settled Decisions (from Q&A, 2026-12-10)

| Topic | Decision |
| :--- | :--- |
| Where it runs | Release workflow, right after release-please creates the tag; replaces the GitHub-generated body. A plain grouped list is used when Gemini is unavailable, so a release never fails on notes. |
| Input | Conventional commits in `<previous tag>..<tag>` only (subject, body, `BREAKING CHANGE:` footer, `!`, changed paths). Merge commits and `docs:`/`chore:`/`ci:`/`test:`/`build:`/`style:` commits are excluded (no Documentation/Internal sections). |
| Sections (omit when empty) | `Highlights`, `Breaking Changes`, `New Features`, `Bug Fixes`, `Improvements & Performance`, `Security`. |
| Component tags (fixed enum) | `[TUI]`, `[Kopilot/AI]`, `[K8s]`, `[Accelerators]`, `[Remote]`, `[Policy/HITL]`, `[MCP]`, `[CLI]`, `[Docs]`, `[CI]`. |
| Footer | Install & Upgrade + Verify Artifacts folded into `<details>`, placed just above `**Full Changelog**`, which is always the last line. |
| Model | Repo secret `GEMINI_API_KEY`; model from repo variable `KAIS_RELEASE_NOTES_MODEL`, default **`gemini-4-hydrogen`**. |
| Backfill | Regenerate v0.7.0 notes after this ships. |

## 3. Design

- **`scripts/release_notes.py`** (Python 3 stdlib only):
  1. Resolve `prev = git describe --tags --abbrev=0 <tag>^`; collect non-merge commits in `prev..tag` with subject/body/changed files.
  2. Parse conventional commits: `type(scope)!: subject`, `BREAKING CHANGE:` footers. Classify `feat` → New Features, `fix` → Bug Fixes, `perf`/`refactor` → Improvements & Performance, `security` type or `sec`/`security` scope or `fix(...)` touching `pkg/redact`/`pkg/policy` with "secret|redact|CVE|auth" wording → Security, any `!`/footer → Breaking Changes.
  3. Component tag per commit = deterministic path majority (`internal/tui`, `cmd/kais-tui` → `[TUI]`; `kaiscore/pkg/agent` → `[Kopilot/AI]`, unless `mcp*`/`gcp_mcp*` files → `[MCP]`; `kaiscore/pkg/{k8s,graph,health,signals}` → `[K8s]`, `*accel*` → `[Accelerators]`; `kaiscore/pkg/remote` → `[Remote]`; `kaiscore/pkg/policy`, `hitl*` → `[Policy/HITL]`; `kaiscore/cmd/kais-cli` → `[CLI]`; `docs/` → `[Docs]`; `.github/`, `.sdlc/`, `scripts/` → `[CI]`), with the conventional scope used as a hint.
  4. **Gemini call** (`POST https://generativelanguage.googleapis.com/v1beta/interactions`, `Api-Revision: 2026-05-20`, `x-goog-api-key` header) with `response_format: {type: text, mime_type: application/json, schema}`. Schema: `{highlights[], breaking_changes[], features[], fixes[], improvements[], security[]}`, each item `{tag: enum, text: string, commits: [short_sha]}`. Instructions: user-facing outcome wording, ≤ 25 words per bullet, no marketing adjectives, merge related commits, 3–5 highlights, never invent changes, cite only the provided SHAs.
  5. **Validation**: drop items whose tag is outside the enum or whose SHAs are not in the input; fall back for the whole document if the JSON is invalid, any section is missing, or the request fails (60s timeout, 2 retries). The key is never logged.
  6. **Deterministic renderer** (shared by the Gemini and fallback paths): `## Highlights` … `## Security`, bullets `- **[Tag]** text ([abc1234](commit-url))`, then `<details><summary>Install & verify</summary>…</details>`, then `**Full Changelog**: https://github.com/<repo>/compare/<prev>...<tag>` as the last line. Hidden marker `<!-- kais-release-notes: model=<id|fallback> -->`.
  7. Modes: `--dry-run` (print markdown), `--publish` (`gh release edit --notes-file`).
- **`.github/workflows/release.yml`**: replace the "append footer" Python step in `publish` with `python3 scripts/release_notes.py --tag "$TAG" --repo "$REPO" --publish` (full-history checkout already present), passing `GEMINI_API_KEY` and `KAIS_RELEASE_NOTES_MODEL`.
- **`.github/workflows/release-notes.yml`** (new, `workflow_dispatch` with `tag` input, `contents: write`): regenerate notes for an existing tag. Used for the v0.7.0 backfill and future reruns.
- **`Makefile`**: `make release-notes TAG=vX.Y.Z` → `--dry-run` locally (uses `GEMINI_API_KEY` if exported, otherwise the fallback).
- `.github/release.yml` stays as-is; it is the transient body that the script replaces.

## 4. File Change Map

| Path | Change Type | Purpose |
| :--- | :--- | :--- |
| `scripts/release_notes.py` | Create | Collector, classifier, tagger, Gemini client, validator, renderer, CLI. |
| `scripts/tests/test_release_notes.py` | Create | Stdlib `unittest`: conventional-commit parsing, breaking detection, path→tag mapping, schema validation (bad tag / hallucinated SHA dropped), fallback on HTTP error and bad JSON (mocked), renderer ordering (`Full Changelog` last, `<details>` above it, empty sections omitted). |
| `.github/workflows/release.yml` | Modify | Replace footer step with the notes script; pass `GEMINI_API_KEY` secret and `KAIS_RELEASE_NOTES_MODEL` var. |
| `.github/workflows/release-notes.yml` | Create | Manual regenerate for an existing tag. |
| `Makefile` | Modify | `release-notes` target and help line. |
| `cmd/kais-tui/release_pipeline_test.go` | Modify | Update release-pipeline assertions that reference the old footer step. |
| `docs/references/operational-recipes.md` | Modify | Release-notes recipe: secret/variable setup, local dry run, manual regenerate. |
| `docs/FEATURE-MAP.md`, `docs/INDEX.md` | Modify | Surface map + index. |

## 5. Execution Groups (TDD: Red -> Green -> Refactor)

- [x] **Group 1 (Red -> Green -> Refactor)**: `test_release_notes.py` first (Red), then `release_notes.py` collector/classifier/tagger/renderer + fallback (Green), tidy (Refactor). `python3 -m unittest discover -s scripts/tests` and `make verify`.
- [x] **Group 2 (Red -> Green -> Refactor)**: Gemini client + schema validation with mocked HTTP tests (Red → Green). Local `make release-notes TAG=v0.7.0` dry run (fallback verified; no local `GEMINI_API_KEY`, so the Gemini path is covered by mocked tests and validated live on the v0.7.0 backfill).
- [x] **Group 3 (Red -> Green -> Refactor)**: Workflow wiring (`release.yml`, `release-notes.yml`, `Makefile`), update `release_pipeline_test.go` (Red → Green), docs recipe. `make verify && make eval`.
- [x] **Group 4 (Proof & Ship)**: PR → CI green → merge. After you add the `GEMINI_API_KEY` secret: `gh workflow run release-notes.yml -f tag=v0.7.0` and review the published notes.

## 6. Risks & Mitigations

| Risk | Mitigation |
| :--- | :--- |
| Model invents changes or links. | Schema + enum tags; only provided SHAs are linked; unknown SHAs dropped; whole document falls back if invalid. |
| Gemini outage or missing key blocks a release. | Fallback renderer always produces valid notes; the step never fails the job on Gemini errors. |
| Secret exposure in logs. | Key only in a request header; never echoed; errors are scrubbed to status codes. |
| Squash-style PR titles lose detail. | Input is commit-level, not PR titles. |

## 7. Proof Commands

```bash
python3 -m unittest discover -s scripts/tests -v
make release-notes TAG=v0.7.0
make verify
make eval
```
