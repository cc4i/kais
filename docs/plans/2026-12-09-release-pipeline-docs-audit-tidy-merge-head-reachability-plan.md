---
slug: release-pipeline-docs-audit-tidy
kind: plan
status: shipped
shipped: cb2b56f
parent: docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md
---

# Plan: Accept `MERGE_HEAD`-Reachable SHAs in Docs-Chain & Feature-Map Gates During Merges

**Linked Spec**: [`docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md`](../specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md)  
**Date**: 2026-12-09  
**Status**: Shipped (`cb2b56f`, 2026-12-09)

## 1. Problem

Merging `origin/main` (release `v0.6.1` + `3a5e694` release-notes plan) into `feat/s1-p0-credibility-onboarding-dash-hygiene` is blocked at the merge commit:

- `check_shipped_commits` (`.sdlc/scripts/check_docs_chain.py`) requires every plan `shipped:` SHA to satisfy `git merge-base --is-ancestor <sha> HEAD`.
- `check_feature_map.py` requires the `Verified against <sha>` stamp to be an ancestor of `HEAD`.

While a merge is in progress, the incoming side's commits are reachable from `MERGE_HEAD`, not yet from `HEAD`, so both gates report a false `not reachable from HEAD` and the pre-tool hook and `.githooks/pre-commit` reject the merge commit. Any feature branch that falls behind `main` hits this.

## 2. Settled Design

- Add a shared rule in both scripts: a SHA is reachable when it is an ancestor of `HEAD`, **or** when `git rev-parse -q --verify MERGE_HEAD` succeeds and the SHA is an ancestor of `MERGE_HEAD`.
- No other relaxation: non-commit values, unknown SHAs, and SHAs reachable from neither side still fail with the same messages.
- Feature-map summary when the stamp is reachable only via `MERGE_HEAD`: `stamped <sha> (<date>), reachable via in-progress merge`.
- Update the `.sdlc/manifest.json` SHA-256 entry for `.sdlc/scripts/check_docs_chain.py` (`ownership: managed`; the divergence from the upstream template is recorded here).
- Conflict resolution for the `docs/FEATURE-MAP.md` stamp line keeps the branch stamp (the newer branch-shipped commit).

## 3. File Change Map

| Path | Change Type | Purpose |
| :--- | :--- | :--- |
| `.sdlc/scripts/check_docs_chain.py` | Modify | `_reachable(repo, sha)` = ancestor of `HEAD` or of in-progress `MERGE_HEAD`; used by `check_shipped_commits`. |
| `.sdlc/scripts/check_feature_map.py` | Modify | Same rule for the `Verified against` stamp, with the `reachable via in-progress merge` summary. |
| `.sdlc/tests/test_merge_head_reachability.py` | Create | Stdlib `unittest` that builds a temp git repo with diverged branches, starts a conflicting merge, and asserts both checkers accept `MERGE_HEAD`-reachable SHAs and still reject unrelated SHAs. |
| `.sdlc/manifest.json` | Modify | Refresh SHA-256 for `check_docs_chain.py`. |
| `docs/FEATURE-MAP.md`, `docs/INDEX.md` | Modify | Surface map + index. |

## 4. Execution Groups (TDD: Red -> Green -> Refactor)

- [x] **Group 1 (Red -> Green -> Refactor)**: Write `test_merge_head_reachability.py` (Red against current scripts), implement `MERGE_HEAD` reachability in both scripts (Green), share naming/messages (Refactor). Run `python3 -m unittest discover -s .sdlc/tests` and `make verify`.
- [x] **Group 2 (Proof & Ship)**: commit; `git merge origin/main` resolving the stamp line; `make verify && make eval`; push the branch; `gh pr create`; wait for CI; `gh pr merge --merge`; merge the release-please PR to cut the release.

## 5. Risks & Mitigations

| Risk | Mitigation |
| :--- | :--- |
| Gate weakened outside merges. | `MERGE_HEAD` only exists during an in-progress merge; normal commits keep the `HEAD`-only rule. |
| Managed script diverges from the upstream SDLC template. | Manifest hash updated; change is small and documented here for upstreaming. |

## 6. Proof Commands

```bash
python3 -m unittest discover -s .sdlc/tests -v
make verify
make eval
```
