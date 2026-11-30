---
description: Audit branch diff against REVIEW.md and produce a PR review report in docs/reviews/
---

Run `make verify && make eval && make audit && make check-bands` and conduct a multi-pass adversarial review of the branch diff against `REVIEW.md`:
1. Pass 1: Architectural 3-rule `depguard` firewall compliance (zero `k9s`/TUI in `kaiscore`; `k8s.io/*` only in `kaiscore/pkg/{k8s,remote}`; `adk/v2` + `genai` only in `kaiscore/pkg/agent/**`).
2. Pass 2: Security, redaction & safety checks (`SafeProjection` allowlist default, zero secret/PII leakage, `observe` read-only default).
3. Pass 3: Spec acceptance compliance (all Gherkin criteria in `docs/specs/NNN-*.md` covered by race-free tests).
4. Pass 4: Anti-shortcut audit (zero `TODO:` / `FIXME:` stubs, zero weakened assertions).

Save the audit report to `docs/reviews/NNN-slug.md` using `docs/templates/review.template.md` with verdict (`PASS`, `CHANGES REQUESTED`, `BLOCKED`) and findings categorized by severity (`Blocker`, `Important`, `Nit`).
