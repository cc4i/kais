---
slug: daily-driver-scale-remote-accelerators
kind: plan
status: shipped
shipped: 2b5d9b8
parent: docs/specs/2026-12-09-daily-driver-scale-remote-accelerators-s3-scale-remote-design.md
---

# Plan: Enable Live Watch Refresh for `:ns` and Watchable Resource Tables

**Linked Spec**: [`docs/specs/2026-12-09-daily-driver-scale-remote-accelerators-s3-scale-remote-design.md`](../specs/2026-12-09-daily-driver-scale-remote-accelerators-s3-scale-remote-design.md)  
**Author**: @cc4i  
**Date**: 2026-12-12  
**Status**: Shipped

---

## 1. Problem & Strategy (`Red -> Green -> Refactor -> make verify`)

`coreLiveResources` and `isCoreLiveTableCmd` in `internal/tui/canvas_model.go` whitelist only 12 resource kinds and exclude `v1/namespaces` (`:ns`) plus other watchable tables (`:pv`, `:ing`, `:cm`, `:hpa`, `:pdb`, `:netpol`, CRDs), preventing watch subscriptions and 5s fallback ticks from running after returning from delete confirmation (`Terminating` stays stale until manual refresh or view switch). Additionally, `watchTarget` falls back to `defaultNS` for cluster-scoped GVRs when `TableMeta.Namespace == ""` and `AllNS == false`.

- *Red*: Extend `fakeWatchNotifier` and add `TestS3NamespaceDeleteLiveWatchAndSecretsExcluded` in `internal/tui/s3_tui_test.go`, confirming failure before the fix.
- *Green*: Generalize `isLiveCoreTableView` / `isCoreLiveTableCmd` / `watchTarget` in `internal/tui/canvas_model.go` for all valid watchable non-secret resource tables while forcing `ns == ""` on cluster-scoped GVRs and keeping `v1/secrets` and `metrics.k8s.io/*` excluded.
- *Refactor*: Update `docs/FEATURE-MAP.md` and `docs/INDEX.md`, verify `make verify && make eval && make check-bands`, and ship via PR (`--merge`).

---

## 2. File Change Map

| Target | Change |
| :--- | :--- |
| `internal/tui/canvas_model.go` | Replace narrow `coreLiveResources` whitelist with `isLiveResourceGVR`, expand `isCoreLiveTableCmd`, and force `ns == ""` for cluster-scoped GVRs in `watchTarget` |
| `internal/tui/s3_tui_test.go` | Record watch `(gvr, ns)` targets in `fakeWatchNotifier` and add `TestS3NamespaceDeleteLiveWatchAndSecretsExcluded` |
| `docs/FEATURE-MAP.md` | Update S3 live-refresh surface entry |
| `docs/INDEX.md` | Regenerate index for new plan via `make docs-index` |

---

## 3. Execution Tasks

- [x] Add `TestS3NamespaceDeleteLiveWatchAndSecretsExcluded` to `internal/tui/s3_tui_test.go` (Red)
- [x] Update `internal/tui/canvas_model.go` (`isLiveResourceGVR`, `isCoreLiveTableCmd`, `watchTarget`) (Green)
- [x] Update `docs/FEATURE-MAP.md` and regenerate `docs/INDEX.md`
- [x] Run `make verify && make eval && make check-bands`
