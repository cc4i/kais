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
- Significant deviation from approved `docs/plans/YYYY-MM-DD-*.md`.
- Anti-shortcuts (`TODO:`, `FIXME:`, placeholder stubs in production code).

### 💡 Tier 3: Nit / Suggestion (Optional, Non-Blocking)
- Naming clarity, comment improvements, or minor idiomatic Go simplifications.

---

## 🚦 Governance & Gates
- Every PR must pass `make verify`, `make eval`, and `make check-bands`.
- PR audit reports are stored in `docs/reviews/YYYY-MM-DD-<slug>-review.md` using `docs/templates/review.template.md`.
- Human Code Owner approves all Tier 1 Blocker resolutions and merges.

---

## 🧪 Pre-Implementation Validation Gate (Spec & Plan)

Applies to `spec-validator` and `plan-validator` rounds before a Spec is promoted to `status: approved` and a Plan to `status: in-progress`.

1. **Panel**: 3 independent skeptics, default-to-reject. A finding is *confirmed* only with 2-of-3 votes.
2. **Promotion gate**: promote when **zero confirmed Blockers** remain (plus explicit human approval).
3. **Confirmed Importants become tests, not spec rounds**: each one is added to the Plan's `Validation Carry-Over` table as a named failing (Red) test in a specific step. It must pass before the Plan is stamped `status: shipped`.
4. **Nits and 1-vote FYIs**: fold in if trivial, otherwise dismiss with a one-line reason. They never gate.
5. **Round cap**: at most **3 rounds** per Spec/Plan. If confirmed Blockers remain after Round 3, stop. Split the milestone or cut scope. There is no Round 4 on the same document.
6. **What counts as a Blocker at spec/plan stage**: security/privacy hole, wrong or unconfirmed cluster write, data loss, breaking an existing test or public contract, `depguard` firewall breach, or a contradictory/unimplementable requirement. Internal implementation detail (lock order, private field or helper names, line numbers) is **not** a Blocker unless it causes one of these.
7. **Authoring rules**:
   - Specs state behavior (Given/When/Then) and public contracts only. Internals are settled in TDD.
   - Each rule lives in exactly one place. Plans reference spec scenarios instead of restating them.
   - Every claim about existing code cites `file:line` verified by reading the file in the same session.
