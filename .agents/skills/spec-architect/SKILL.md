---
name: spec-architect
description: Transform an approved intent.md into an unambiguous, testable technical spec.md with Mermaid architecture/sequence diagrams, Gherkin acceptance criteria, API contracts, and edge cases.
---

# Spec Architect Skill

Use this skill to convert `docs/intent/YYYY-MM-DD-[feature-slug]-intent.md` into a formal `docs/specs/YYYY-MM-DD-[feature-slug]-design.md`.

## 🎯 Process
1. **Read Intent**: Parse problem, constraints, and open questions from the linked intent artifact.
2. **Apply Architectural & Security Standards**:
   - Apply `secure-api-design` skill rules.
   - Enforce authentication, rate limiting, and zero-PII logging.
3. **Author Mermaid Diagrams**:
   - Always include a Mermaid architecture diagram (`flowchart` / `graph`) in Section 3.1 depicting components, dependencies, and trust/module boundaries.
   - For any complicated, stateful, asynchronous, or multi-component flow (e.g., streaming, cancellation, retries, approval gates, or fallback paths), include Mermaid sequence diagram(s) (`sequenceDiagram`) in Section 3.2 showing exact call ordering and error branches.
4. **Draft Gherkin Scenarios**: Every feature requirement MUST contain testable `Given / When / Then` acceptance criteria covering:
   - Happy path flow.
   - Unauthorized / forbidden access flow.
   - Malformed input / boundary condition flow.
   - Downstream failure / timeout flow.
5. **Format & Commit**: Format using `docs/templates/spec.template.md` and save to `docs/specs/YYYY-MM-DD-[feature-slug]-design.md`.
