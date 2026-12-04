---
name: adversarial-review
description: Conduct multi-perspective adversarial review on specs, plans, and diffs. Categorize findings into Blocker, Important, and Nit per REVIEW.md.
---

# Adversarial Review Skill

Use this skill when auditing specs, plans, or code diffs before human commit sign-off.

## 🎯 Review Posture: Default to Skepticism
Assume the proposed document or code change has hidden defects, missing edge cases, or false assumptions.

## 🔍 Three Review Passes:
1. **Spec / Intent Fidelity Pass**: Does the implementation satisfy all Gherkin acceptance criteria without omitting requirements?
2. **Security & Boundary Pass**: Are there auth bypasses, unvalidated inputs, data leaks, or unhandled errors?
3. **Anti-Shortcut Pass**: Are there hidden `TODO` comments, fake mock implementations in production paths, or disabled tests?

## 📊 Output Format
Generate an audit report adhering strictly to `docs/templates/review.template.md` with explicit severity classifications (`Blocker`, `Important`, `Nit`).

## 🧪 Spec & Plan Validation Rules
Follow the **Pre-Implementation Validation Gate** in `REVIEW.md`:
- Verdict is `APPROVED` when zero confirmed (2-of-3) Blockers remain. Confirmed Importants never block. List each one with a proposed test name for the Plan's `Validation Carry-Over` table.
- Rate as Blocker only security/privacy holes, wrong or unconfirmed cluster writes, data loss, broken existing tests/contracts, firewall breaches, or contradictory/unimplementable requirements. Internal detail (lock order, private names, line numbers) is Important at most.
- Report the round number. After Round 3 with Blockers remaining, recommend a split or scope cut instead of another round.
