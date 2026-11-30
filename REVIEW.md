# Code Review Policy & Guidelines (`REVIEW.md`) — `kais`

## 🏷️ Severity Classification Tiers

### 🚨 Tier 1: Blocker (Must Fix Before Merge)
- Broken functional behavior or violated Gherkin acceptance criteria in `docs/specs/`.
- Architectural `depguard` firewall breach:
  - `kaiscore/**` importing `derailed/k9s`, `tview`, `tcell`, or `charmbracelet`.
  - `k8s.io/*` imported outside `kaiscore/pkg/{k8s,remote}`.
  - `google.golang.org/adk/...` or `google.golang.org/genai/...` imported outside `kaiscore/pkg/agent/**`.
- Security/privacy failure: bypassing `SafeProjection`, logging or transmitting raw Secret/token/PII values, or allowing mutations in `observe` / `--readonly` mode.
- Missing test coverage on critical paths, data races (`go test -race`), or weakened/skipped tests.
- Hardcoded deprecated LLM model slugs or unverified direct commits to `main`.

### ⚠️ Tier 2: Important (Requires Resolution or Documented Exception)
- Unhandled RBAC `403`, missing API/GVR (`Skipped (API unavailable)`), timeout, or cancellation edge cases.
- Significant deviation from approved `docs/plans/NNN-*.md`.
- Anti-shortcuts (`TODO:`, `FIXME:`, placeholder stubs in production code).

### 💡 Tier 3: Nit / Suggestion (Optional, Non-Blocking)
- Naming clarity, comment improvements, or minor idiomatic Go simplifications.

---

## 🚦 Governance & Gates
- Every PR must pass `make verify`, `make eval`, and `make check-bands`.
- PR audit reports are stored in `docs/reviews/NNN-slug.md` using `docs/templates/review.template.md`.
- Human Code Owner approves all Tier 1 Blocker resolutions and merges.
