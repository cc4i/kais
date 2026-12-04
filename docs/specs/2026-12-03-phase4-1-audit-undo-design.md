---
slug: phase4-1-audit-undo
kind: spec
status: approved
parent: docs/intent/2026-12-03-phase4-1-audit-undo-intent.md
---

# Spec: Phase 4.1 — Structural Audit Sanitization, `:audit` & Safe RFC 7396 `kais undo`

**Linked Intent**: [`docs/intent/2026-12-03-phase4-1-audit-undo-intent.md`](../intent/2026-12-03-phase4-1-audit-undo-intent.md)  
**Author**: @cc4i  
**Date**: 2026-12-03  
**Status**: Approved

---

## 1. Overview & Scope

- **Summary**: Hardens `kaiscore/pkg/policy`, `kaiscore/pkg/redact`, and `kaiscore/pkg/k8s` so all patch proposals, live applications, audit records, and rollbacks block canonical `v1/secrets`, structurally sanitize manifests/patches/diffs, refuse to apply `<REDACTED` placeholders or unredacted secrets, compute conflict-free RFC 7396 rollbacks against live state, and expose `0 ms` Tier-0 `:audit` and `:undo` across Orchestrator, `kais-cli`, and `kais-tui`.
- **Target Users**: Kubernetes SREs and platform engineers auditing recorded mutations or previewing/executing rollbacks via `kais` TUI or `kais-cli`.
- **In Scope**:
  - Fail-closed canonical `v1/secrets` denial and structural secret/`<REDACTED` validation across `PolicyGate` (`ProposePatch`, `ApplyApprovedPatch`, `Undo`, `UndoForContext`).
  - Explicit-pattern and inline key-value redaction helpers in `kaiscore/pkg/redact`, plus structural manifest/patch/diff sanitization in `kaiscore/pkg/policy` wired with the active scrubber in both `kais-cli` and `kais-tui`.
  - Standardized `engine.ErrConflict`, `engine.ErrForbidden`, and `engine.ErrNotFound` error wrapping in `DirectReader` (`kaiscore/pkg/k8s/direct.go:89-307`).
  - Corrupt-line-tolerant `AuditStore.ListWithWarnings` and rollbackability evaluation (`Gate.ListUndoable`) alongside fail-closed `List`/`FindByID` and RFC 7396 `Gate.Undo` / `Gate.UndoForContext`.
  - Tier-0 `:audit`, `kais-cli audit`, `kais-cli undo --list|--dry-run|--yes`, TUI `:undo`, and updated rollback diff rendering in `kais-cli` and `internal/tui`.
- **Out of Scope**:
  - Optional HTTP/`stdio` ADK MCP connectors (`Milestone 005.2`).
  - ADK HITL confirmation bridge (`apply_resource_patch`), PDB blast-radius evaluation, and 60s rollout watch (`Milestone 005.3`).
  - TUI pane resize, header redesign, and `:` command autocomplete palette (`Milestone 005b`).
  - Any changes under `reference/k9s/` or new dependencies in `go.mod` / `kaiscore/go.mod`.

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: Fail-Closed Secret Protection & Structural Audit Sanitization

**As a** security-conscious SRE  
**I want** `PolicyGate` to hard-block `v1/secrets` mutations and structurally sanitize every audit snapshot, patch, and diff  
**So that** plaintext credentials are never persisted to `audit.jsonl` and `<REDACTED` placeholders are never applied to a cluster.

#### Scenario 1.1: Canonical `v1/secrets` denied fail-closed across all PolicyGate operations
```gherkin
Given a PolicyGate in "propose" or "auto-safe" mode and a target GVR matching canonical v1/secrets (empty or "core" group, case-insensitive "secret", "secrets", or "secrets/*" subresource)
When ProposePatch, ApplyApprovedPatch, Undo, or UndoForContext is called for that target
Then the operation returns *policy.DeniedError before invoking DryRunPatch or ApplyPatch
And zero cluster mutations are executed
```

#### Scenario 1.2: Structural sanitization strips server metadata and scrubs credentials without corrupting non-secrets
```gherkin
Given a Kubernetes manifest containing server-managed metadata (resourceVersion, uid, generation, creationTimestamp, managedFields, selfLink, deletionTimestamp, deletionGracePeriodSeconds), top-level status, last-applied-configuration annotations (top-level or pod template), non-secret schema keys (automountServiceAccountToken, secretName, secretKeyRef), OCI sha256/sha384/sha512 or hex digests, and real credentials inside ConfigMap data/binaryData, pod container env/command/args, annotations, or CRD fields
When PolicyGate sanitizes the manifest, applied patch, and unified diff for audit persistence or preview using the configured Scrubber (including custom redaction patterns)
Then server-managed metadata, top-level status, and last-applied-configuration annotations are stripped (removing an empty annotations map only if stripping that key emptied it)
And real credentials (including split "--token <val>" and inline "--token=<val>" container args and base64-encoded secrets in ConfigMap binaryData) are redacted while non-secret Kubernetes schema keys and hex/OCI digests remain intact
And serialized YAML uses 2-space indentation and serialized JSON disables HTML escaping so "<REDACTED>" is never written as "\u003cREDACTED\u003e"
```

#### Scenario 1.3: Incoming patches carrying invalid JSON, null metadata, unredacted secrets, or redacted placeholders are rejected
```gherkin
Given a PolicyGate in "propose" mode
When ProposePatch or ApplyApprovedPatch receives a patch that is not a JSON object, sets "metadata" to null or a non-object, contains an unredacted structural secret, or contains "<REDACTED" (raw or JSON-escaped) in any leaf value
Then PolicyGate rejects the patch with an explicit validation error before calling DryRunPatch or ApplyPatch
And no "applied" or "proposed" audit record is written
```

---

### Story 2: Safe RFC 7396 Rollback (`Gate.Undo` & `Gate.UndoForContext`)

**As an** on-call engineer  
**I want** `kais undo` to compute an exact RFC 7396 merge patch against live cluster state with optimistic-concurrency `resourceVersion`  
**So that** keys added by a faulty patch are removed via `null` tombstones and stale server fields never trigger spurious conflicts.

#### Scenario 2.1: Full-manifest RFC 7396 rollback removes added keys and records a scrubbed rollback entry
```gherkin
Given an "applied" audit record for the active context whose PreApplyYAML is a valid full Kubernetes manifest (apiVersion and kind present) without structural secrets or "<REDACTED" markers
And the live cluster object fetched via ClusterReader.Get has an added key (e.g., an added annotation or container env entry) and live resourceVersion "99"
When Gate.UndoForContext runs with dryRunOnly=false in a writable context where CanI("patch") returns true
Then Gate symmetrically sanitizes a copy of the live manifest and computes an RFC 7396 merge patch against the sanitized PreApplyYAML, emitting null tombstones for keys added since PreApplyYAML
And Gate injects live metadata.resourceVersion "99" into the rollback patch, runs DryRunPatch followed by ApplyPatch, scrubs the returned PatchPreview, and appends a scrubbed AuditRecord with decision "rollback" and action "undo:<orig-id>"
```

#### Scenario 2.2: Partial snapshot or missing live raw fallback, and equal-state no-op rejection
```gherkin
Given an "applied" audit record for the active context
When live ResourceDoc.Raw is empty or lacks apiVersion/kind OR the sanitized PreApplyYAML lacks apiVersion/kind (partial manifest, as in existing tests policy_test.go:131 and orchestrator_test.go:324,431)
Then Gate bypasses RFC 7396 diffing, converts the sanitized PreApplyYAML directly to JSON (preventing root-level tombstones), rejects the payload if "<REDACTED" is present, injects live resourceVersion when non-empty, and executes DryRunPatch (and ApplyPatch if !dryRunOnly)
When instead both live raw state and PreApplyYAML are full manifests and their sanitized states are identical (diff is "{}")
Then Gate fails closed with a no-op error ("already matches pre-apply state") without calling ApplyPatch or appending a "rollback" record
```

#### Scenario 2.3: Policy, RBAC, context, duplicate-undo, corrupt-store, and downstream API failure paths
```gherkin
Given an audit.jsonl store and active cluster context
When Undo or UndoForContext runs
Then Gate evaluates checks in strict fail-closed precedence: (1) non-empty ID, fail-closed AuditStore.List() (rejecting corrupt JSONL lines on both preview and live rollback), record lookup, and active/recorded context match; (2) canonical v1/secrets denial (*policy.DeniedError) and, when dryRunOnly=false, CheckMutation (*policy.DeniedError); (3) record eligibility (Decision == "applied", not already rolled back, non-empty valid single-document PreApplyYAML containing zero unredacted structural secrets and zero "<REDACTED" markers before diffing); (4) when dryRunOnly=false, CanI(..., "patch") (*policy.DeniedError); and (5) live Get, diff/fallback, defense-in-depth JSONContainsRedacted check, live RV injection, DryRunPatch, and (when !dryRunOnly) ApplyPatch
And UndoForContext with dryRunOnly=true succeeds in an "observe" or "--readonly" context for a valid active-context "applied" record with zero ApplyPatch calls
When ClusterReader.Get, DryRunPatch, or ApplyPatch encounters a Kubernetes 409 Conflict, 403 Forbidden, or 404 Not Found error from DirectReader
Then DirectReader wraps the error with engine.ErrConflict, engine.ErrForbidden, or engine.ErrNotFound respectively so callers classify it via errors.Is without importing k8s.io packages
```

---

### Story 3: Tier-0 `:audit` & `:undo` Across Orchestrator, CLI & TUI

**As a** `kais` TUI and `kais-cli` operator  
**I want** instant `0 ms` Tier-0 `:audit` and `:undo` commands  
**So that** I can inspect mutation history and preview or apply rollbacks without leaving `kais` or invoking an LLM.

#### Scenario 3.1: Local `:audit`, `kais-cli audit`, and `kais-cli undo --list` work without a live cluster
```gherkin
Given a local audit.jsonl containing mixed decisions (applied, rollback, denied, tool-denied, rejected, invalidated, proposed, tool-read, tool-error) plus one corrupt JSONL line
When the operator runs ":audit", ":undo", "kais-cli audit", or "kais-cli undo --list" (even when no cluster context is active or reachable)
Then Orchestrator returns a TierLocalFast ViewDynamicTable with zero LLM calls and zero ClusterReader calls
And the table excludes noise rows ("tool-read", "tool-error", "proposed") before capping at 50 newest-first rows, renders columns "TIME | ID | CONTEXT | ACTION | TARGET | DECISION | MODEL | UNDO", surfaces corrupt-line warnings in ViewSpec.Subtitle with Narrative empty (preserving browsable table classification in internal/tui/views.go:40-51), and attaches up to 4 TierLocalFast ActionChips (":undo <id> --dry-run") strictly for rollbackable rows
And async view enrichment does not displace those Undo chips
```

#### Scenario 3.2: CLI `kais-cli undo` enforces explicit confirmation and mutually exclusive flags
```gherkin
Given the operator invokes "kais-cli undo"
When "--list" is combined with an audit ID, "--dry-run", or "--yes", OR "--dry-run" and "--yes" are both set, OR neither "--list", "--dry-run", nor "--yes" is provided, OR "--yes" is run with "--readonly"
Then kais-cli returns an explicit validation or policy error (preserving "--yes" and "readonly" error substrings tested in cli_test.go:353-358) and executes zero cluster mutations
```

#### Scenario 3.3: TUI `:undo` defaults to safe dry-run preview while direct `ActionUndo` stays backward compatible
```gherkin
Given the operator enters commands in TUI (dispatched as ActionCLI, ActionShortcut, or ActionChipClick per internal/tui/model.go:1089,1160,1489) or calls Orchestrator.Dispatch(ActionUndo)
When TUI submits ":undo" it renders the audit table; when TUI submits ":undo <id>" or ":undo --dry-run <id>" it previews the rollback without mutating; when TUI submits ":undo <id> --yes" it executes live rollback gated by PolicyGate; when an unknown flag (such as "--force", "-n", or "--bad=1") is passed it fails with a parse error
When a direct caller dispatches ActionUndo with "<id>" (no flags) or "<id> --dry-run"
Then Orchestrator preserves existing direct ActionUndo semantics (live apply on bare "<id>", preview on "--dry-run", verified in orchestrator_test.go:495-502) and sets ViewSpec.AuditID plus ViewSpec.ConfirmOutcome ("rollback-preview" or "rollback-applied")
And rendered rollback views in kais-cli and internal/tui use ConfirmOutcome and AuditID to show the rollback outcome and Audit ID rather than the stale Phase 2 preview copy (internal/tui/views.go:1540,1634) on applied rollbacks
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram (Mermaid)

```mermaid
flowchart LR
    CLI["kais-cli (kaiscore/cmd/kais-cli)\nroot.go, format.go"] --> ORCH["Orchestrator\n(kaiscore/pkg/orchestrator)"]
    TUI["kais-tui (cmd/kais-tui, internal/tui)\nroot.go, model.go, views.go"] --> ORCH
    ORCH --> ENG["Pure Contracts\n(kaiscore/pkg/engine)\nzero k8s.io / TUI / ADK"]
    ORCH --> POL["PolicyGate, AuditStore & Sanitizer\n(kaiscore/pkg/policy)"]
    POL --> RED["Scrubber & Explicit Patterns\n(kaiscore/pkg/redact)"]
    POL --> ENG
    K8S["DirectReader (kaiscore/pkg/k8s)\nsole k8s.io/* boundary"] --> ENG
    ORCH -. "ClusterReader interface" .-> K8S
```

### 3.2 Sequence Diagrams (Complex Flows)

```mermaid
sequenceDiagram
    autonumber
    actor Op as Operator (TUI / CLI)
    participant O as Orchestrator (Tier 0)
    participant G as PolicyGate
    participant S as AuditStore (JSONL)
    participant K as ClusterReader (DirectReader)

    alt Audit Inspection (:audit / kais-cli audit / undo --list)
        Op->>O: Action (":audit" | ":undo" | "--list")
        O->>G: ListUndoable(activeContext, 50)
        G->>S: ListWithWarnings()
        S-->>G: records + line warnings
        G-->>O: []AuditSummaryRow + warnings
        O-->>Op: ViewDynamicTable (0 LLM, 0 K8s calls, <=4 Undo chips)
    else Rollback (:undo <id> [--dry-run|--yes] / ActionUndo)
        Op->>O: Undo Action
        O->>G: UndoForContext(ctx, reader, activeCtx, id, dryRunOnly)
        G->>S: List() (fail-closed on corrupt lines)
        alt Empty ID / Corrupt Log / Not Found / Context Mismatch
            G-->>O: error
            O-->>Op: Sanitized error (0 K8s calls)
        else Canonical v1/secrets OR (!dryRunOnly and CheckMutation Denied)
            G-->>O: *policy.DeniedError
            O-->>Op: Policy denied error (0 K8s calls)
        else Not Applied / Already Rolled Back / Missing or Invalid or Secret/Redacted PreApplyYAML
            G-->>O: error
            O-->>Op: Sanitized error (0 K8s calls)
        else Eligible Record
            opt Live Undo (!dryRunOnly)
                G->>K: CanI(ctx, ns, gvr, name, "patch")
            end
            G->>K: Get(ctx, gvr, ns, name)
            K-->>G: live ResourceDoc (or ErrNotFound / ErrForbidden)
            G->>G: Sanitize + RFC 7396 diff (or partial fallback) + defense-in-depth <REDACTED check + inject live RV
            G->>K: DryRunPatch(ctx, gvr, ns, name, rollbackPatch, PatchMerge)
            K-->>G: PatchPreview (or ErrConflict / error)
            alt dryRunOnly == true
                G-->>O: Scrubbed PatchPreview + orig AuditRecord
                O-->>Op: ViewDiffConfirmation (ConfirmOutcome="rollback-preview", AuditID)
            else dryRunOnly == false
                G->>K: ApplyPatch(ctx, gvr, ns, name, rollbackPatch, PatchMerge)
                K-->>G: Updated ResourceDoc (or ErrConflict / error)
                G->>S: Append(scrubbed "rollback" AuditRecord)
                G-->>O: Scrubbed PatchPreview + rollback AuditRecord
                O-->>Op: ViewDiffConfirmation (ConfirmOutcome="rollback-applied", AuditID)
            end
        end
    end
```

### 3.3 Public Go Contracts & Data Models

Additive exports only; existing interfaces (`engine.ClusterReader` at `kaiscore/pkg/engine/contracts.go:190`, `engine.ContextManager` at `contracts.go:605`, `engine.DeepAgent` at `contracts.go:644`, and 10-arg `(*policy.Gate).ApplyApprovedPatch` at `kaiscore/pkg/policy/gate.go:144`) remain unchanged.

- **`kaiscore/pkg/engine/contracts.go`**:
  - Sentinel errors: `ErrConflict`, `ErrForbidden`, `ErrNotFound`.
  - `AuditSummaryRow` (camelCase JSON tags): `ID`, `Timestamp` (`time.Time`), `Context`, `Action`, `Target` (`ResourceRef`), `Decision`, `Model` (`omitempty`), `Rollbackable` (`bool`), `Reason` (`string`, `omitempty`).
  - `ViewSpec` additive fields: `AuditID string` (`json:"auditId,omitempty"`), `ConfirmOutcome string` (`json:"confirmOutcome,omitempty"`, values `"rollback-preview"` | `"rollback-applied"` in Phase 4.1).
- **`kaiscore/pkg/redact/scrub.go`**:
  - `(*Scrubber).ScrubExplicitPatterns(in string) string`: applies explicit credential regexes and custom patterns without high-entropy token scrubbing.
  - `(*Scrubber).HasExplicitSecret(in string) bool`: reports whether `ScrubExplicitPatterns` detects a credential.
  - `(*Scrubber).ScrubInlineKV(in string) string`: scrubs inline `key=value` / `key: value` credential pairs (including TLS/signing/auth/bearer keys) without high-entropy token scrubbing.
  - High-entropy scrubbing in `ScrubText` (`kaiscore/pkg/redact/scrub.go:158`) preserves `sha384:` and `sha512:` digests alongside `sha256:`.
- **`kaiscore/pkg/policy`**:
  - `IsSecretGVR(gvr engine.GVR) bool`: canonical core `v1` secret detector (`Group` empty or `"core"`, case-insensitive `secret`, `secrets`, or `secrets/*`).
  - `SanitizeManifestForAudit(gvr engine.GVR, raw map[string]any, scrubber *redact.Scrubber) (string, error)` and `SanitizeYAMLForAudit(gvr engine.GVR, yamlText string, scrubber *redact.Scrubber) (string, error)`: return `("", nil)` on empty input, 2-space YAML output, rejecting multi-document YAML.
  - `ScrubPatchForAudit(gvr engine.GVR, patch []byte, scrubber *redact.Scrubber) string`: JSON-preserving patch scrubber (`SetEscapeHTML(false)`); normalizes malformed or non-object JSON to `"{}"`.
  - `PatchHasStructuralSecret(gvr engine.GVR, patch []byte, scrubber *redact.Scrubber) (bool, error)` and `YAMLHasStructuralSecret(gvr engine.GVR, yamlText string, scrubber *redact.Scrubber) (bool, error)`.
  - `JSONContainsRedacted(data []byte) bool`: inspects decoded JSON string leaves (catching both raw `<REDACTED` and `\u003cREDACTED` escapes).
  - `ComputeRFC7396RollbackPatch(live, before map[string]any) ([]byte, error)` and `InjectResourceVersion(patch []byte, expectedRV string) ([]byte, error)`.
  - `BuildUnifiedDiff(before, after string, scrubber *redact.Scrubber) string`.
  - `(*AuditStore).ListWithWarnings() ([]AuditRecord, []string, error)`.
  - `(*Gate).WithScrubber(s *redact.Scrubber) *Gate` (defaulting `nil` to `redact.DefaultScrubber()`), `(*Gate).ReadOnly() bool`, and `(*Gate).ListUndoable(activeContext string, limit int) ([]engine.AuditSummaryRow, []string, error)`.
  - `ProposePatch` and `ApplyApprovedPatch` validate JSON-object patches (`PatchMerge` / `PatchStrategicMerge`); non-object patches (including RFC 6902 arrays and YAML apply bodies) are rejected fail-closed.
  - Canonical `AuditSummaryRow.Reason` values when `Rollbackable == false`: `"not-applied"`, `"already-rolled-back"`, `"context-mismatch"`, `"no-context"`, `"secret-blocked"`, `"no-snapshot"`, `"secret-in-snapshot"`, `"redacted-snapshot"`, `"invalid-snapshot"`.

### 3.4 CLI & Tier-0 Command Matrix

| Entrypoint | Invocation | Behavior | Cluster Required |
| :--- | :--- | :--- | :--- |
| `kais-cli` | `kais-cli audit` | Renders local audit table (`table` / `json` / `md`); rejects extra args | No |
| `kais-cli` | `kais-cli undo --list` | Renders local audit table; rejects `<id>`, `--dry-run`, or `--yes` | No |
| `kais-cli` | `kais-cli undo <id> --dry-run` | Server-Side Dry-Run rollback preview (allowed in `observe`/`--readonly`) | Yes |
| `kais-cli` | `kais-cli undo <id> --yes` | Live RFC 7396 rollback (denied under `observe`/`--readonly`) | Yes |
| `kais-cli` | `kais-cli undo <id>` (no flags) | Errors requiring `--dry-run` or `--yes` (`cli_test.go:353`) | No |
| TUI (`:`) | `:audit` | Renders local audit table; rejects extra args/flags | No |
| TUI (`:`) | `:undo` or `:undo --list` | Renders local audit table | No |
| TUI (`:`) | `:undo <id>` or `:undo <id> --dry-run` (or flag-first `--dry-run <id>`) | Server-Side Dry-Run rollback preview | Yes |
| TUI (`:`) | `:undo <id> --yes` (or flag-first `--yes <id>`) | Live RFC 7396 rollback gated by `PolicyGate` | Yes |
| Orchestrator | `ActionUndo` with `<id>` / `<id> --yes` | Live rollback (preserves `orchestrator_test.go:499`) | Yes |
| Orchestrator | `ActionUndo` with `<id> --dry-run` / `--dry-run <id>` | Dry-run rollback preview (`orchestrator_test.go:495`) | Yes |
| Orchestrator | `ActionUndo` with `--list` | Renders local audit table | No |

All `undo` entrypoints reject `--dry-run` combined with `--yes` and reject unknown `-flags` or `--flag=value` tokens.

---

## 4. Alternatives Considered & Trade-Offs

1. **Rollback Patch Generation — RFC 7396 Diff Against Live State vs. Raw `PreApplyYAML` Replay**
   - *Option A (Rejected)*: Keep existing `yamlToJSON(orig.PreApplyYAML)` (`kaiscore/pkg/policy/gate.go:270`) and only strip server metadata. Simple, but fails to remove keys that the original patch added (RFC 7396 merge patch ignores absent keys rather than deleting them).
   - *Option B (Rejected)*: Full `kubectl replace` / PUT of the sanitized manifest. Removes added keys, but overwrites concurrent controller updates (HPA replicas, admission-injected sidecars, annotations) outside the patch diff.
   - *Option C (Chosen)*: Compute a recursive RFC 7396 merge patch between symmetrically sanitized live state and sanitized `PreApplyYAML`, emitting `null` tombstones for added keys, injecting live `metadata.resourceVersion`, and falling back to sanitized JSON directly when live raw state is empty or `PreApplyYAML` is a partial snapshot. Minimizes blast radius while preserving existing partial-manifest fixtures.
2. **Redacted Values in Rollback Snapshots — Fail-Closed vs. Strip-and-Apply**
   - *Option A (Rejected)*: Strip keys holding `<REDACTED>` and apply remaining fields. Risks silently dropping required config/env keys or leaving half-rolled-back workloads.
   - *Option B (Chosen)*: Fail closed before diffing whenever `PreApplyYAML` itself contains `<REDACTED` or an unredacted structural secret (plus post-diff `JSONContainsRedacted` defense-in-depth), and surface `Reason` (`"redacted-snapshot"` / `"secret-in-snapshot"`) in `:audit`. Prevents silent half-rollbacks and guarantees zero secret leakage.
3. **Corrupt `audit.jsonl` Lines — Global Failure vs. Split Read/Write Tolerance**
   - *Option A (Rejected)*: Make `AuditStore.List()` silently skip corrupt lines everywhere. Masks audit tampering or truncated rollback records during `Undo`.
   - *Option B (Chosen)*: Keep `AuditStore.List()` and `FindByID()` fail-closed across rollback preview and live rollback while adding `ListWithWarnings()` for read-only `:audit` / `undo --list` inspection so operators can diagnose a damaged log in the TUI/CLI without trusting it for rollback.

---

## 5. Policy, Security & Quality Constraints

- **Authorization & Policy Isolation**:
  - `observe` remains the mandatory default `PolicyMode`; `--readonly` overrides all context modes to `observe`.
  - Live rollbacks check `PolicyGate.CheckMutation` and `ClusterReader.CanI(..., "patch")` before `ApplyPatch`; context mismatches fail closed on both preview and apply (`kaiscore/pkg/policy/gate.go:225-240`).
- **Input Validation & Fail-Closed Defaults**:
  - Reject empty audit IDs, malformed/multi-document YAML, non-object JSON patches, explicit `"metadata": null`, unknown CLI/Tier-0 flags, and canonical `v1/secrets` targets.
- **Privacy & Secret Hygiene**:
  - Both `kaiscore/cmd/kais-cli/root.go:123` and `cmd/kais-tui/root.go:109` must wire the configured `*redact.Scrubber` onto `policy.NewGate(...).WithScrubber(scrubber)` so `redaction.customPatterns` apply uniformly to audit records and previews.
  - Zero plaintext secrets in `audit.jsonl`, `PatchPreview`, or error messages; zero `<REDACTED` tokens patched onto live clusters.
- **Architectural Firewalls & Footprint**:
  - Enforce all 3 `depguard` rules (`kaiscore` zero TUI; `k8s.io/*` only in `kaiscore/pkg/{k8s,remote}`; `adk/v2` and `genai` only in `kaiscore/pkg/agent`).
  - Zero new dependencies in `go.mod` or `kaiscore/go.mod`; `bin/kais-cli` remains `< 35 MB`.
- **Backward Compatibility & Existing Test Preservation**:
  - Preserve `policy_test.go:117-187` (10-arg `ApplyApprovedPatch`, 2-space `PreApplyYAML`, partial-snapshot `Undo`), `undo_context_test.go:45-102` (context-mismatch before `CheckMutation`, `--readonly` `*policy.DeniedError` before duplicate-rollback), `orchestrator_test.go:421-518` (cross-context denial, direct `ActionUndo`), `cli_test.go:349-358` (`--yes` / `readonly` error substrings; update `newCLIFixture()` at `cli_test.go:95-138` to seed `engine.GVRDeployments` `prod/checkout-api` for live `reader.Get`), and `agent_test.go:573-639,801-833`.
- **Performance & Verification**:
  - `:audit` and `:undo` run at Tier-0 local speed (`0 ms` LLM overhead).
  - Target `>= 80%` statement coverage on modified packages; pass `make verify`, `make eval`, `make check-bands`, and `make build-cli`.

---

## 6. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] PASSED by `spec-validator` (3-of-3 unanimous APPROVED, 0 confirmed Blockers, Round 2 <= 3 per `docs/REVIEW.md`; see [`docs/reviews/2026-12-03-phase4-1-audit-undo-spec-validation.md`](../reviews/2026-12-03-phase4-1-audit-undo-spec-validation.md))
- **Sign-off**: [x] Human approval on 2026-12-03
- **Ready for Stage 2b (Plan)**: `docs/plans/2026-12-03-phase4-1-audit-undo-plan.md`
