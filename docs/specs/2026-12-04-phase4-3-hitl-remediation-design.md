---
slug: phase4-3-hitl-remediation
kind: spec
status: approved
parent: docs/intent/2026-12-03-phase4-3-hitl-remediation-intent.md
---

# Spec: Phase 4.3 (`005.3`) — ADK HITL Dry-Run Remediation, PDB Guards & Rollout Watch

**Linked Intent**: [`docs/intent/2026-12-03-phase4-3-hitl-remediation-intent.md`](../intent/2026-12-03-phase4-3-hitl-remediation-intent.md)  
**Author**: @cc4i  
**Date**: 2026-12-04  
**Status**: Approved

---

## 1. Overview & Scope

- **Summary**: Completes the closed-loop human-in-the-loop (HITL) SRE remediation workflow across `kaiscore/pkg/{engine,k8s,policy,agent,orchestrator}`, `kaiscore/cmd/kais-cli`, `cmd/kais-tui`, and `internal/tui`. Introduces `apply_resource_patch` on top of ADK-Go v2.8.0 confirmation pause/resume (`ctx.RequestConfirmation` / `ctx.ToolConfirmation`), Server-Side `DryRunAll` previews, live PodDisruptionBudget (`disruptionsAllowed == 0`) blast-radius guards, optimistic-concurrency `resourceVersion` TOCTOU pinning, bounded 60s rollout readiness watching, and TUI (`a`/`f`/`x`/`Esc`) + CLI (`[y/N]`/`[f/N]`/`--yes`/`--no`/`--force`) approval controls backed by Milestone `005.1` `:undo` recovery.
- **Target Users**: Kubernetes SREs executing remediations in opt-in `propose` or `auto-safe` contexts via `kais` TUI or `kais-cli`.
- **In Scope**:
  - Handler-driven ADK-Go v2.8.0 HITL remediation tool (`apply_resource_patch`) alongside read-only `propose_resource_patch`, exposed dynamically via a policy-gated toolset across Gemini, Anthropic, and OpenAI-compatible providers.
  - In-process, single-use, context-bound confirmation bridge (`engine.ConfirmationAgent`) with monotonic context-epoch invalidation (`engine.ContextEpochProvider`) across `KubeContextManager` and `StaticContextManager`.
  - Kubernetes PDB blast-radius evaluator (`disruptionsAllowed == 0`, supporting `matchLabels`, `matchExpressions`, and empty selectors `{}`), live non-cached mutating `CanI` checks, and bounded 60s rollout readiness watcher (`deployments`, `statefulsets`, `daemonsets`) inside `kaiscore/pkg/k8s`.
  - Additive `engine.ActionConfirm`, `PendingConfirmation`, `ConfirmationDecision`, `RolloutStatus`, and `StreamDelta.Status` contracts without breaking existing interfaces.
  - Contextual TUI confirmation controls (`a` Approve, `f` Force, `x`/`Esc` Reject, single `Ctrl-C` cancel preserving persisted `AuditID` + `:undo` chip) and CLI confirmation UX (`kais-cli ask` and `diagnose --deep`).
- **Out of Scope**:
  - Audit sanitization and `kais undo` (shipped in Milestone `005.1`, `a6f13b5`).
  - Optional read-only ADK MCP connectors (shipped in Milestone `005.2`, `cce86ed`).
  - Unsupervised `auto-safe` writes without explicit human confirmation in `v0.2`.
  - Cross-process confirmation resumption from disk (confirmations remain strictly in-process per `docs/references/lessons.md`).
  - Any new dependencies in `go.mod` / `kaiscore/go.mod` or any changes under `reference/k9s/`.

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: In-Process ADK HITL Dry-Run Remediation (`apply_resource_patch`)

**As an** on-call SRE in a `propose` or `auto-safe` context  
**I want** Kopilot to preview mutations with Server-Side `DryRunAll`, pause via ADK-Go v2 confirmation, and apply only after my explicit approval against the pinned `resourceVersion`  
**So that** no cluster mutation runs unsupervised, stale state never overwrites concurrent changes, and all three LLM providers maintain valid tool-call history.

#### Scenario 1.1: Policy isolation, `observe`/`--readonly` hard-block, and `propose_resource_patch` preservation
```gherkin
Given a Runtime backed by PolicyGate (or nil PolicyGate) and an active cluster context
When the active context is in "observe" mode, "--readonly" is enabled, or PolicyGate is nil
Then neither "propose_resource_patch" nor "apply_resource_patch" is declared to the LLM (preserving agent_test.go:641-675)
And if a turn starts in a writable context ("propose" or "auto-safe") and switches mid-turn via "switch_kube_context" into an "observe" context, BeforeToolCallback blocks both patch tools with *policy.DeniedError and records a "tool-denied" audit entry with zero cluster writes (preserving agent_test.go:573-639)
And when an operator switches from an "observe" context to a writable context (without "--readonly"), subsequent turns dynamically expose both patch tools
And "propose_resource_patch" remains strictly read-only (dry-run preview only, zero ApplyPatch calls, preserving agent_test.go:785-833)
And canonical "v1/secrets" targets fail closed with *policy.DeniedError before DryRunPatch or confirmation pause
```

#### Scenario 1.2: Turn 1 dry-run pause, Turn 2 terminal outcomes, and 3-provider history hygiene
```gherkin
Given a writable context ("propose" or "auto-safe", never unsupervised in v0.2) and a valid JSON object merge patch for a non-secret resource with non-empty metadata.resourceVersion
When the LLM invokes "apply_resource_patch"
Then Turn 1 rejects any patch that sets metadata.resourceVersion, metadata.uid, or a metadata.namespace/metadata.name mismatching the resolved target, runs PolicyGate.ProposePatch (live uncached CanI "patch", Server-Side DryRunAll, scrubbing, "proposed" audit record), pins non-empty expected resourceVersion (falling back to ClusterReader.Get if PatchPreview.ResourceVersion is empty; failing closed if still empty), evaluates matching PDB blockers, stores a single-use in-process pending record bound to (confirmationID, functionCallID, sessionID, contextName, contextEpoch, target, pinnedPatch, patchType, expectedRV, hasPDBBlocker), and calls ctx.RequestConfirmation with pre-scrubbed hint and payload (avoiding sensitive key names such as "sessionId" and 32-char hex tokens)
And the ADK runner pauses cleanly via "adk_request_confirmation" without emitting raw confirmation wrapper args to StreamDelta tool traces and without AfterToolCallback logging a spurious "tool-read" / approved=true audit record
And JSONLSessionService scrubs ev.Actions.RequestedToolConfirmations even when ev.Content is nil and scrubs confirmation payloads/args while preserving fcID map keys, originalFunctionCall.id, and originalFunctionCall.name so high-entropy Anthropic, OpenAI, and ADK tool-call IDs round-trip cleanly into ADK RequestConfirmationRequestProcessor
When the operator approves via ActionConfirm (and no unforced PDB blocker exists)
Then Turn 2 resumes the paused ADK invocation on the same session, re-runs BeforeToolCallback, executes strictly from the Turn-1-pinned (target, pinnedPatch, expectedRV) rather than replayed session args, performs a live uncached CanI("patch"), verifies live resourceVersion, injects expected resourceVersion via policy.InjectResourceVersion, executes PolicyGate.ApplyApprovedPatch (unchanged 10-arg signature), runs WatchRolloutReadiness, sets SkipSummarization=true so ConfirmPending terminates deterministically without extra LLM calls or chained patch overwrites, and returns ConfirmOutcome="applied", AuditID, RolloutStatus, and a TierLocalFast ":undo <audit-id> --dry-run" recovery chip across Gemini, Anthropic, and OpenAI-compatible providers
When the operator rejects via ActionConfirm
Then ConfirmPending executes zero ApplyPatch calls, records a scrubbed "rejected" AuditRecord via PolicyGate.RecordDecision, resumes ADK with confirmed=false (where functiontool returns ErrConfirmationRejected per adk/v2 tool/functiontool/function.go:204-207 and AfterToolCallback sets SkipSummarization=true without logging "tool-error"), and returns ConfirmOutcome="rejected" with AuditID
And AfterToolCallback suppresses spurious "tool-read" / "tool-error" audit entries for apply_resource_patch pauses and PolicyGate-audited Turn-2 outcomes while preserving "tool-denied" (approved=false) for *policy.DeniedError and setting SkipSummarization=true on all Turn-2 terminal outcomes (applied, rejected, conflict, denied, pre-apply error, and BeforeToolCallback denial)
```

#### Scenario 1.3: Single-use consumption, parallel-call guard, selective invalidation, and TOCTOU conflict detection
```gherkin
Given an active in-process PendingConfirmation
When the LLM emits multiple "apply_resource_patch" calls or sibling tools in one parallel turn
Then at most one confirmation is staged; subsequent parallel apply_resource_patch calls fail cleanly without overwriting the pending record or calling RequestConfirmation, sibling read tools cannot overwrite the captured ViewDiffConfirmation once pending, and a sibling switch_kube_context immediately invalidates the staged confirmation
When a second ActionConfirm arrives for an already consumed, unknown, empty-session, or mismatched-session confirmation ID
Then ConfirmPending fails closed with zero cluster writes
When the active context changes relative to the pending record's pinned (contextName, contextEpoch) (including an A -> B -> A round-trip via ContextEpochProvider), OR a new prompt starts (including System 1 MutationIntent early denials before Analyze), OR the process exits/restarts
Then the pending confirmation is invalidated (recording a scrubbed "invalidated" AuditRecord in-process on context change or new prompt) and any subsequent ActionConfirm fails closed with ConfirmOutcome="invalidated" and zero ApplyPatch calls; a valid confirmation staged after a mid-turn switch_kube_context in Turn 1 is NOT invalidated by post-Analyze syncContext because its pinned (contextName, contextEpoch) matches live state
When the target object's live resourceVersion drifts between Turn 1 preview and Turn 2 apply (detected by live Get pre-check or Kubernetes 409 Conflict wrapped as engine.ErrConflict)
Then Turn 2 fails closed with wrapped engine.ErrConflict, sets SkipSummarization=true, executes zero writes (or records server 409 rejection), appends a scrubbed "invalidated" AuditRecord, and returns ConfirmOutcome="conflict" with AuditID
```

---

### Story 2: PodDisruptionBudget (PDB) Blast-Radius Blocker Guard

**As an** SRE operating high-availability workloads  
**I want** `apply_resource_patch` and `propose_resource_patch` to inspect matching `policy/v1` PodDisruptionBudgets (`disruptionsAllowed == 0`)  
**So that** plain approval cannot accidentally trigger disruptive rollouts against zero-budget workloads unless I explicitly force it.

#### Scenario 2.1: Full Kubernetes selector matching across pods and workload templates
```gherkin
Given a patch target (gvr, ns, name)
When the target is cluster-scoped or not one of pods, deployments, statefulsets, daemonsets, or replicasets
Then EvaluatePDBBlockers immediately returns (nil, false) without listing PodDisruptionBudgets
When the target is a namespaced pod or workload (pods, deployments, statefulsets, daemonsets, replicasets)
Then EvaluatePDBBlockers lists policy/v1 PodDisruptionBudgets in ns and evaluates each PDB's spec.selector (matchLabels, matchExpressions, and explicit empty selector "{}" matching all pods, while nil/absent selector matches nothing) against live target pods, the workload's spec.template.metadata.labels (covering 0-replica or unscheduled workloads), and post-apply template labels when present
And any matching PDB with status.disruptionsAllowed <= 0 sets HasPDBBlocker=true and appends a scrubbed warning including PDB name, disruptionsAllowed=0, and healthy/desired/expected counts to PatchPreview.PDBWarnings and PendingConfirmation.PDBWarnings
And if listing PDBs fails with engine.ErrNotFound (API absent), zero blockers are reported; if listing PDBs fails with engine.ErrForbidden or another API error, OR if a PDB selector has malformed matchExpressions, OR if Get(target)/List(pods) fails while zero-budget PDBs exist (or target is a Pod), EvaluatePDBBlockers fails closed with HasPDBBlocker=true and an explicit degraded-inspection warning
```

#### Scenario 2.2: Unambiguous unforced-PDB denial and pre-apply PDB re-check before live write
```gherkin
Given a PendingConfirmation with HasPDBBlocker=true
When the operator presses "a" in TUI
Then TUI refuses plain approval locally (without dispatching ActionConfirm), keeps the pending view active, and updates statusMsg requiring "f" to force or "x"/"Esc" to reject
When ConfirmPending is invoked directly with Approved=true and Force=false while HasPDBBlocker is true
Then ConfirmPending unconditionally consumes and closes the pending confirmation (PendingConfirmation=nil), sets SkipSummarization=true, appends a scrubbed "denied" AuditRecord via PolicyGate.RecordDecision, and returns ConfirmOutcome="denied" + AuditID with zero ApplyPatch calls
When instead HasPDBBlocker was false at Turn 1 preview, ConfirmPending runs with Approved=true and Force=false, and a live pre-apply EvaluatePDBBlockers re-check detects disruptionsAllowed <= 0 (or degraded PDB inspection)
Then Turn 2 fails closed with SkipSummarization=true, appends a scrubbed "denied" AuditRecord, and returns ConfirmOutcome="denied" + AuditID with zero ApplyPatch calls
When ConfirmPending runs with Approved=true and Force=true
Then the PDB blocker guard is explicitly overridden and ApplyApprovedPatch proceeds normally (subject to policy, live CanI, and resourceVersion checks)
```

---

### Story 3: Bounded 60s Post-Apply Rollout Readiness Watch

**As an** SRE who just approved a workload patch  
**I want** `kais` to stream bounded 60s rollout readiness updates after live apply and preserve my rollback Audit ID even if the rollout degrades or I press `Ctrl-C`  
**So that** I immediately know whether the remediation converged and can roll back with one command.

#### Scenario 3.1: Workload readiness states, generation barrier, strategies, and transient errors
```gherkin
Given ApplyApprovedPatch succeeded and persisted an "applied" AuditRecord with AuditID
When the patched target is a Deployment, StatefulSet, or DaemonSet
Then WatchRolloutReadiness polls ClusterReader.Get at a configurable interval (default 1s) up to min(60s, remaining ctx deadline) and streams scrubbed progress via StreamDelta.Status
And WatchRolloutReadiness enforces the generation barrier status.observedGeneration >= max(metadata.generation, minGen) before declaring EITHER "ready" OR condition-based "degraded" (preventing stale pre-patch ProgressDeadlineExceeded conditions from falsely aborting Poll #1 during remediation)
And absent spec.replicas defaults to 1 for Deployments and StatefulSets
And readiness is classified as:
  - Deployment: after generation barrier, Progressing=False or ReplicaFailure=True -> "degraded"; updatedReplicas >= desired AND status.replicas == updatedReplicas (status.replicas == 0 when desired == 0) AND availableReplicas >= desired AND unavailableReplicas == 0 -> "ready"
  - StatefulSet: after generation barrier, OnDelete -> "ready" when readyReplicas >= desired AND (desired > 0 OR status.replicas == 0); RollingUpdate with partition > 0 -> "ready" when readyReplicas >= desired AND updatedReplicas >= max(desired-partition, 0) (without requiring currentRevision == updateRevision); RollingUpdate with partition == 0 -> "ready" when readyReplicas >= desired AND updatedReplicas >= desired AND (desired > 0 OR status.replicas == 0) AND (updateRevision == "" OR currentRevision == updateRevision)
  - DaemonSet: after generation barrier, OnDelete -> "ready" immediately; RollingUpdate -> "ready" when updatedNumberScheduled >= desiredNumberScheduled AND numberAvailable >= desiredNumberScheduled AND numberUnavailable == 0
And transient Get errors (such as 5xx/429) retry until timeout ("timed-out") or cancellation ("cancelled"), while permanent engine.ErrNotFound or engine.ErrForbidden returns "degraded"
When the patched target is any other GVR (such as ConfigMap, Service, Pod, or CRD)
Then RolloutStatus immediately returns State="not-applicable" with zero polling delay
```

#### Scenario 3.2: Decoupled runner context and single `Ctrl-C` cancellation preserving `AuditID` and `:undo` chip
```gherkin
Given ConfirmPending runs ADK runner.Run under context.WithoutCancel(ctx) while threading the caller's cancellable ctx into pre-apply checks and WatchRolloutReadiness
When the caller cancels ctx BEFORE ApplyPatch executes
Then Turn 2 executes zero cluster writes, sets SkipSummarization=true so session history persists a clean closed FunctionResponse, records a scrubbed "invalidated" AuditRecord, and returns context.Canceled
When ApplyApprovedPatch has already persisted the "applied" AuditRecord and the operator cancels WatchRolloutReadiness with a single Ctrl-C
Then WatchRolloutReadiness stops promptly and returns RolloutStatus{State: "cancelled", Message: "rollout watch cancelled; patch remains applied"}
And apply_resource_patch sets SkipSummarization=true so runner.Run persists Turn 2's applied/cancelled FunctionResponse cleanly to JSONLSessionService without invoking the LLM
And ConfirmPending returns (result, nil) carrying ConfirmOutcome="applied", AuditID, RolloutStatus, and the TierLocalFast ActionChip ":undo <audit-id> --dry-run" (hotkey "1")
```

---

### Story 4: TUI & CLI Approval UX

**As a** `kais` TUI and `kais-cli` operator  
**I want** collision-free TUI approval keys (`a`/`f`/`x`/`Esc`) and script-safe CLI flags (`--yes`/`--no`/`--force`) plus interactive `[y/N]`/`[f/N]` prompts  
**So that** interactive sessions feel native alongside `k9s` shortcuts while non-interactive scripts always fail closed.

#### Scenario 4.1: TUI `DiffConfirmationView` contextual keys, history hygiene, single `Ctrl-C`, and `StreamDelta.Status`
```gherkin
Given the Bubble Tea v2 TUI Model receives a ViewDiffConfirmation with PendingConfirmation != nil from handleAIDone
When the pending view arrives
Then if overlay is OverlayNone, TUI moves focus to FocusCanvas so confirmation keys work immediately; if OverlayPayload or OverlayHelp is open, TUI sets priorFocus=FocusCanvas so closing the overlay lands in FocusCanvas
And global ResolveKey(OverlayNone, FocusCanvas, "a", km) continues returning ActionIgnore, FocusCanvas retains zero duplicate bindings ("y" remains ActionYAML, "r" on diff views does not re-dispatch per model_test.go:581-586), and HelpSections(km) retains exact length 4 (preserving keymap_test.go:78-84,275,293)
When FocusCanvas has an active PendingConfirmation and overlay is OverlayNone
Then "a" dispatches ActionConfirm{Approved: true} if !HasPDBBlocker (or updates statusMsg refusing plain approve when HasPDBBlocker is true), "f" dispatches ActionConfirm{Approved: true, Force: true} only when HasPDBBlocker is true, and "x" or "Esc" dispatches ActionConfirm{Approved: false} (after clearing any active filter); every TUI ActionConfirm propagates PendingConfirmation.SessionID (falling back to m.sessionID only if empty) so mid-turn switch_kube_context + onClusterSwitched session rotation does not cause false session mismatches
And ActionConfirm results replace the pending ViewDiffConfirmation in-place (pushHistory=false), and completing ActionConfirm, starting a new AI prompt, or switching contexts clears PendingConfirmation across currentView and all viewHistory snapshots so Esc never restores a zombie pending confirmation
And while ActionConfirm is in-flight, "a", "f", "x", and "Esc" are ignored; stream.go forwards StreamDelta.Status into sanitized statusMsg without mutating Narrative and guarantees reliable aiDoneMsg delivery even when reqCtx is cancelled; 1st Ctrl-C cancels reqCtx without bumping aiReqID so the incoming aiDoneMsg renders persisted AuditID, RolloutStatus, and ":undo <id> --dry-run" (or pre-apply cancel notice), while a 2nd Ctrl-C while still draining escapes via cancelAI/quit and idle Ctrl-C keeps single-press quit
And RenderDiffConfirmation renders outcome-specific policy banners, footers, PDBWarnings (falling back to PendingConfirmation.PDBWarnings), and RolloutStatus cards (even if DiffPreview is nil) with all dynamic text sanitized via SanitizeInline/SanitizeMultiline while preserving views_test.go:475-527,945-1010
```

#### Scenario 4.2: CLI `kais-cli ask` & `diagnose --deep` flags, interactive prompts, scope guards, and exit codes
```gherkin
Given the operator invokes "kais-cli ask <query>" (optional --session) or "kais-cli diagnose <target> --deep" (ephemeral session; ActionConfirm propagates PendingConfirmation.SessionID)
When invalid or conflicting flags are supplied ("--yes" with "--no", "--force" with "--no", "--force" without "--yes", "--yes" with "--readonly", "--yes/--no/--force" on "diagnose" without "--deep", or unsupported "--format")
Then kais-cli returns an explicit validation or policy error before invoking the LLM or cluster
When a PendingConfirmation is returned and "--no" is set
Then kais-cli dispatches ActionConfirm{Approved: false}, renders the rejected ViewSpec to stdout, and exits 0 with zero cluster writes
When a PendingConfirmation is returned and "--yes" is set
Then kais-cli fails closed (rejecting the confirmation and exiting non-zero) if PendingConfirmation.Context differs from the command's starting context, OR if explicit "-n/--namespace" (normalized with "all"/"-" -> "" matching orchestrator.go:83,141) is non-empty and PendingConfirmation.Target.Namespace != normalizedNS (including cluster-scoped targets where Namespace == ""), OR if HasPDBBlocker is true without "--force"
And otherwise kais-cli dispatches ActionConfirm{Approved: true, Force: forceFlag}
When neither "--yes" nor "--no" is set AND (stdin is non-TTY OR "--format json" is set)
Then kais-cli fails closed by dispatching ActionConfirm{Approved: false} and exiting non-zero without blocking on stdin or polluting stdout JSON (preserving cli_test.go:340-362)
When neither "--yes" nor "--no" is set on an interactive TTY with table/md format
Then kais-cli prints the scrubbed diff preview, PDB warnings, and prompt ("[y/N]" when clear; "[f/N]" when HasPDBBlocker is true, where plain "y" rejects!) to stderr, reads one line from stdin using an interrupt-safe context read (1st SIGINT via signal.NotifyContext rejects cleanly and exits non-zero; EOF dispatches ActionConfirm{Approved: false} and exits non-zero), streams sanitized StreamDelta.Status rollout progress to stderr (suppressed under "--format json"), and renders the final ViewSpec (Outcome, AuditID, PDBWarnings, RolloutStatus, and ":undo <audit-id> --dry-run" hint) to stdout
And kais-cli exits 0 on ConfirmOutcome=="applied" with Rollout.State in {"ready","not-applicable","cancelled"} (1st SIGINT during watch stops only watch and prints AuditID + undo hint; 2nd SIGINT restores default termination) and on explicit "--no" or interactive "n"/"no"/empty rejection, and exits non-zero (after rendering ViewSpec to stdout) on ConfirmOutcome in {"conflict","denied","invalidated"} or Rollout.State in {"degraded","timed-out"}
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram (Mermaid)

```mermaid
flowchart LR
    CLI["kais-cli (kaiscore/cmd/kais-cli)\nroot.go, format.go, main.go"] --> ORCH["Orchestrator\n(kaiscore/pkg/orchestrator)\nActionConfirm, view promotion,\nselective invalidation"]
    TUI["kais-tui (cmd/kais-tui, internal/tui)\nmodel.go, views.go, stream.go, keymap.go"] --> ORCH
    ORCH --> ENG["Pure Contracts\n(kaiscore/pkg/engine)\nActionConfirm, PendingConfirmation,\nRolloutStatus, ConfirmationAgent,\nContextEpochProvider"]
    ORCH --> POL["PolicyGate & AuditStore\n(kaiscore/pkg/policy)\nProposePatch, ApplyApprovedPatch,\nRecordDecision, InjectResourceVersion"]
    ORCH -. "DeepAgent + ConfirmationAgent" .-> AGT["ADK-Go v2.8.0 Agent\n(kaiscore/pkg/agent)\nsole adk/v2 & genai boundary\napply_resource_patch + HITL bridge"]
    AGT --> POL
    AGT --> K8S["K8s Helpers & Contexts\n(kaiscore/pkg/k8s)\nsole k8s.io/* boundary\nPDB guard, Rollout watch,\nuncached mutating CanI, ContextEpoch"]
    AGT --> ENG
    K8S --> ENG
    ORCH -. "ClusterReader + ContextManager" .-> K8S
```

### 3.2 Sequence Diagrams (Complex Flows)

```mermaid
sequenceDiagram
    autonumber
    actor Op as Operator (TUI / CLI)
    participant O as Orchestrator
    participant A as Agent Runtime (ADK v2.8.0)
    participant G as PolicyGate & AuditStore
    participant K as K8s (DirectReader, PDB, Rollout)

    Op->>O: ActionNaturalLanguage / diagnose --deep
    O->>A: InvalidatePending("superseded-by-new-prompt") + Analyze(ctx, req, onDelta)
    A->>A: BeforeToolCallback(apply_resource_patch) checks live policy
    A->>G: ProposePatch(uncached CanI "patch", DryRunAll, scrub, "proposed" audit)
    A->>K: EvaluatePDBBlockers(gvr, ns, name, postApplyYAML)
    A->>A: Pin single-use pending (ID, callID, session, ctx, epoch, RV, pinnedPatch, PDB)
    A->>A: ctx.RequestConfirmation(scrubbedHint, scrubbedPayload)
    A-->>O: DeepAnalysisResult(PendingConfirmation, DiffPreview)
    O->>O: syncContext (invalidates only if live ctx/epoch != pinned) + promote ViewDiffConfirmation
    O-->>Op: ViewDiffConfirmation (TUI a/f/x/Esc or CLI [y/N]/[f/N])

    alt Context Switched (A->B->A epoch bump) OR New Prompt
        O->>A: InvalidatePendingIfStale / InvalidatePending(reason)
        A->>G: RecordDecision("invalidated")
        A-->>Op: ConfirmOutcome="invalidated" (0 ApplyPatch)
    else Operator Rejects (x / Esc / n / --no / EOF / non-TTY / scope mismatch)
        Op->>O: ActionConfirm(approved=false, sessionID)
        O->>A: ConfirmPending(ctx, sessionID, decision)
        A->>G: RecordDecision("rejected")
        A->>A: ADK runner.Run(WithoutCancel) resumes confirmed=false -> ErrConfirmationRejected + SkipSummarization=true
        A-->>O: ConfirmOutcome="rejected", AuditID (0 LLM calls)
        O-->>Op: ViewDiffConfirmation (0 ApplyPatch)
    else Operator Approves (a / y / --yes) or Forces (f / --yes --force)
        Op->>O: ActionConfirm(approved=true, force, sessionID)
        O->>O: syncContext() + CheckMutation()
        O->>A: ConfirmPending(ctx, sessionID, decision, onDelta)
        A->>A: Verify ID, non-empty sessionID, context, epoch, single-use
        alt HasPDBBlocker && !force
            A->>G: RecordDecision("denied")
            A->>A: Consume pending + close ADK turn (SkipSummarization=true)
            A-->>O: ConfirmOutcome="denied", AuditID (0 ApplyPatch)
        else Resume ADK Turn 2 (runner on WithoutCancel(ctx); pre-apply & watch on ctx)
            A->>A: BeforeToolCallback re-checks live policy
            A->>K: Live uncached CanI("patch"), live Get RV, live PDB re-check (if !force)
            alt Live RV Drift OR 409 Conflict
                A->>G: RecordDecision("invalidated", ErrConflict)
                A-->>Op: ConfirmOutcome="conflict", AuditID (SkipSummarization=true, 0 writes)
            else Live PDB Blocker Appeared (!force)
                A->>G: RecordDecision("denied", pdbReason)
                A-->>Op: ConfirmOutcome="denied", AuditID (SkipSummarization=true, 0 writes)
            else Checks Passed
                A->>G: ApplyApprovedPatch(InjectResourceVersion(pinnedPatch, expectedRV))
                G->>K: ApplyPatch -> updated ResourceDoc
                G->>G: Append scrubbed "applied" AuditRecord (AuditID)
                A->>K: WatchRolloutReadiness(ctx, <=60s, minGen, onProgress -> StreamDelta.Status)
                Note over Op,K: Single Ctrl-C cancels watch only; WithoutCancel persists Turn 2 & preserves AuditID + :undo chip
                K-->>A: RolloutStatus (ready | degraded | timed-out | cancelled | not-applicable)
                A-->>O: ConfirmOutcome="applied", AuditID, Rollout, ":undo <id> --dry-run" chip (SkipSummarization=true)
                O-->>Op: ViewDiffConfirmation (in-place replace) with Rollout card & Undo chip
            end
        end
    end
```

### 3.3 Public Go Contracts & Data Models

Additive exports only; existing interfaces (`engine.ClusterReader` at `kaiscore/pkg/engine/contracts.go:190-203`, `engine.ContextManager` at `contracts.go:629-637`, `engine.DeepAgent` at `contracts.go:669-673`, `tui.Dispatcher` at `internal/tui/dispatcher.go:13-20`, and 10-arg `(*policy.Gate).ApplyApprovedPatch` at `kaiscore/pkg/policy/gate.go:274-284`) remain unchanged.

- **`kaiscore/pkg/engine/contracts.go`**:
  - `ActionConfirm ActionKind = "confirm"` added to `ActionKind` (`contracts.go:371-387`). `Action.Validate()` (`contracts.go:401-409`) exempts `Kind == ActionConfirm` from non-empty `Input` (requiring `Confirm != nil`, non-empty `strings.TrimSpace(Confirm.ConfirmationID)`, and `!(Confirm.Force && !Confirm.Approved)`), while preserving non-empty `Input` for all other 5 `ActionKind`s (`contracts_test.go:38-68`).
  - `Action.Confirm *ConfirmationDecision` (`json:"confirm,omitempty"`).
  - `ConfirmationDecision`: `ConfirmationID string`, `Approved bool`, `Force bool`, `Reason string`.
  - `PendingConfirmation`: `ID string`, `SessionID string`, `Context string`, `Target ResourceRef`, `ResourceVersion string`, `HasPDBBlocker bool`, `PDBWarnings []string`, `Hint string`, `AuditPreviewID string`, `CreatedAt time.Time`.
  - `RolloutStatus`: `State string` (`"ready"` | `"degraded"` | `"timed-out"` | `"cancelled"` | `"not-applicable"`), `Target ResourceRef`, `DesiredReplicas`, `UpdatedReplicas`, `ReadyReplicas`, `AvailableReplicas` (`int32`), `Generation`, `ObservedGen` (`int64`), `ElapsedMs int64`, `Message string`.
  - Additive fields on `DeepAnalysisResult` (`contracts.go:640-654`): `PendingConfirmation *PendingConfirmation`, `Rollout *RolloutStatus`, `ConfirmOutcome string` (`"pending"` | `"applied"` | `"rejected"` | `"invalidated"` | `"conflict"` | `"denied"`).
  - Additive fields on `ViewSpec` (`contracts.go:472-491`): `PendingConfirmation *PendingConfirmation`, `Rollout *RolloutStatus` (reusing existing `AuditID` and `ConfirmOutcome` at `contracts.go:488-489`).
  - Additive field on `StreamDelta` (`contracts.go:588-595`): `Status string` (`json:"status,omitempty"`).
  - Optional additive interface `ContextEpochProvider`: `ContextEpoch() uint64`.
  - Optional additive interface `ConfirmationAgent`:
    - `ConfirmPending(ctx context.Context, sessionID string, decision ConfirmationDecision, onDelta func(StreamDelta)) (*DeepAnalysisResult, error)`
    - `InvalidatePending(reason string) bool`
    - `InvalidatePendingIfStale(liveContext string, liveEpoch uint64, reason string) bool`
- **`kaiscore/pkg/k8s`**:
  - `(*DirectReader).CanI` (`direct.go:222-248`): bypasses `canICache` for mutating verbs (`"patch"`, `"update"`, `"create"`, `"delete"`, `"deletecollection"`), retaining 5-minute caching for read-only verbs (`k8s_test.go:174-191`).
  - `(*KubeContextManager).ContextEpoch() uint64` (`context.go:29,128-155`) and `(*StaticContextManager).ContextEpoch() uint64` (`context.go:193,254-270`), incrementing atomically on every successful context switch where `name != m.current`.
  - `EvaluatePDBBlockers(ctx context.Context, reader engine.ClusterReader, gvr engine.GVR, ns, name string, postApplyYAML string) (warnings []string, blocked bool)`.
  - `RolloutWatchOptions{Timeout time.Duration, PollInterval time.Duration}` (defaults `60s` / `1s`) and `WatchRolloutReadiness(ctx context.Context, reader engine.ClusterReader, gvr engine.GVR, ns, name string, minGen int64, opts RolloutWatchOptions, onProgress func(engine.RolloutStatus)) *engine.RolloutStatus`.
- **`kaiscore/pkg/policy/gate.go`**:
  - `(*Gate).RecordDecision(clusterContext string, gvr engine.GVR, ns, name string, patch []byte, patchType engine.PatchType, rv, model, decision, reason string) (*AuditRecord, error)`: allowlists `decision` in `{"rejected", "invalidated", "denied"}`, forces `Approved: false`, and scrubs `patch` (`ScrubPatchForAudit`) and `reason` (`scrubber.ScrubText` + `scrubber.ScrubInlineKV`, matching `gate.go:160`).
  - `validateIncomingPatch` (`gate.go:107-128`) rejects `metadata.uid` while continuing to allow `metadata.resourceVersion` for Turn-2 `ApplyApprovedPatch` (`gate.go:297`) after `policy.InjectResourceVersion`; `ProposePatch` (`gate.go:203-271`) and Turn-1 `apply_resource_patch` reject caller-supplied `metadata.resourceVersion`, and `ProposePatch`, `ApplyApprovedPatch`, and Turn-1 `apply_resource_patch` reject `metadata.namespace`/`metadata.name` mismatching the resolved `(ns, name)` target.
- **`kaiscore/pkg/agent`**:
  - `*Runtime` implements `engine.ConfirmationAgent`; `RuntimeConfig` adds optional `RolloutWatchTimeout` / `RolloutPollInterval` (`time.Duration`, defaulting to `60s` / `1s` when zero) for hermetic fast tests.
  - `apply_resource_patch` registered alongside `propose_resource_patch` in a policy-gated dynamic `tool.Toolset` (omitted when `PolicyGate == nil`, `--readonly`, or `observe`-started turn; kept available mid-turn after `propose -> observe` switch so `BeforeToolCallback` records `"tool-denied"`).
  - `JSONLSessionService` (`session_jsonl.go:213-239`) scrubs `ev.Actions.RequestedToolConfirmations` even when `ev.Content == nil` while preserving `fcID` map keys and `originalFunctionCall.{id,name}`. `scrubViewSpec` (`callbacks.go:396-444`) scrubs `DiffPreview.PDBWarnings`, `PendingConfirmation.{Hint,PDBWarnings}`, and `Rollout.Message`.
- **`kaiscore/pkg/orchestrator`**:
  - `system2ToolNames` (`orchestrator.go:32-35`) adds `"apply_resource_patch"`; `:audit` (`orchestrator.go:368`) maps `"invalidated"` alongside `"denied"|"tool-denied"|"rejected"` to `SeverityWarning`.
  - Both `handleDiagnose` (`orchestrator.go:604-642`) and `handleNaturalLanguage` (`orchestrator.go:696-727`) promote `ViewDiffConfirmation` when `deepRes.PendingConfirmation != nil` (or `CapturedView.Kind == ViewDiffConfirmation`) and propagate `DiffPreview`, `PendingConfirmation`, `Rollout`, `AuditID`, `ConfirmOutcome`, and `SuggestedChips` (preserving `005.2` `Warnings`).
  - `Dispatch` handles `engine.ActionConfirm` (calling `syncContext()` and `CheckMutation` when `Approved == true`, never silently overriding a non-empty caller `act.SessionID`); `beginAITurn` calls `InvalidatePending("superseded-by-new-prompt")`; `syncContext` calls `InvalidatePendingIfStale(liveCtx, liveEpoch, "context-switched")`.
- **`kaiscore/cmd/kais-cli`**:
  - `main.go` (`main.go:22-43`, already wrapped in `signal.NotifyContext` + `runMain` in Milestone `005.2`) passes `stdin: os.Stdin` and a signal-stop hook on `cliDeps` so a 1st `SIGINT` cancels prompts/rollout watches cleanly while restoring default OS termination for a 2nd `SIGINT`; `cliDeps` adds optional `stdin io.Reader`, `isTTY func() bool`, and `stopSignal func()`; `format.go` renders `PDBWarnings`, `Rollout`, and `:undo <audit-id> --dry-run` in `table`/`md` while keeping `--format json` stdout pure JSON.

### 3.4 CLI & TUI Approval Matrix

| Surface | Condition | Input / Flags | Behavior & Exit Code |
| :--- | :--- | :--- | :--- |
| TUI (`FocusCanvas`, pending) | `HasPDBBlocker == false` | `a` | Dispatches `ActionConfirm{Approved: true}` |
| TUI (`FocusCanvas`, pending) | `HasPDBBlocker == true` | `a` | Blocked locally (`statusMsg` requires `f` or `x`/`Esc`) |
| TUI (`FocusCanvas`, pending) | `HasPDBBlocker == true` | `f` | Dispatches `ActionConfirm{Approved: true, Force: true}` |
| TUI (`FocusCanvas`, pending) | Any pending | `x` or `Esc` | Dispatches `ActionConfirm{Approved: false}` (in-place replace) |
| TUI (`ActionConfirm` active) | Applying or watching | `a`/`f`/`x`/`Esc`; 1st `Ctrl-C` | Keys ignored; 1st `Ctrl-C` cancels watch & keeps `AuditID`/`:undo` chip; 2nd escapes |
| `kais-cli ask` / `diagnose --deep` | `--no` | `--no` | Rejects (`ConfirmOutcome="rejected"`), prints view, exits `0` |
| `kais-cli ask` / `diagnose --deep` | `--yes` (no `--force`) | Clear & in-scope / Blocked or scope drift | Applies if clear & in-scope; rejects + exits `1` on PDB blocker or ctx/ns mismatch |
| `kais-cli ask` / `diagnose --deep` | `--yes --force` | Clear or PDB-blocked & in-scope | Applies (blocked with `--readonly` or ctx/ns mismatch) |
| `kais-cli ask` / `diagnose --deep` | No `--yes`/`--no` | Non-TTY or `--format json` | Fail-closed: rejects pending, exits `1`, clean stdout |
| `kais-cli ask` / `diagnose --deep` | No `--yes`/`--no` | Interactive TTY (`table`/`md`) | Prompts `[y/N]` or `[f/N]` (`y` rejects!) on `stderr`; `n`/empty exits `0`, `EOF`/`SIGINT` rejects + exits `1` |
| `kais-cli` post-confirm outcomes | Applied (`ready`/`not-applicable`/`cancelled`) vs Failed (`conflict`/`denied`/`invalidated`/`degraded`/`timed-out`) | Any mode | Renders final `ViewSpec` to `stdout`; exits `0` on applied-clean/watch-cancelled, exits `1` on failures |

---

## 4. Alternatives Considered & Trade-Offs

1. **ADK-Go v2 Confirmation Mechanism — Handler-Driven `ctx.RequestConfirmation` vs. `functiontool.Config{RequireConfirmation: true}`**
   - *Option A (Rejected)*: Set `functiontool.Config{RequireConfirmation: true}`. Verified in ADK-Go v2.8.0 (`tool/functiontool/function.go:204-228`), `RequireConfirmation: true` halts **before** the handler executes on Turn 1, preventing Server-Side `DryRunAll`, PDB evaluation, and `resourceVersion` pinning before pausing for operator review.
   - *Option B (Chosen)*: Keep `RequireConfirmation: false` and call `ctx.RequestConfirmation(scrubbedHint, scrubbedPayload)` inside `apply_resource_patch` on Turn 1 (official ADK-Go v2 advanced pattern). On Turn 2, `Confirmed == true` invokes the handler against the Turn-1-pinned payload while `Confirmed == false` triggers `functiontool`'s `ErrConfirmationRejected` (`function.go:204-207`), which `ConfirmPending` and `AfterToolCallback` audit cleanly as `"rejected"` with `SkipSummarization = true`.
2. **Turn-2 Post-Action LLM Summarization — `SkipSummarization = true` vs. Extra LLM Round-Trip**
   - *Option A (Rejected)*: Allow ADK `base_flow.go:904-932` to re-invoke the LLM after Turn 2 returns. Risks spurious LLM errors/latency on rejection, lets the model chain a second `apply_resource_patch` that overwrites patch #1's `AuditID`/`:undo` chip, and breaks deterministic `ConfirmPending`.
   - *Option B (Chosen)*: Set `SkipSummarization = true` on all Turn-2 terminal outcomes (`applied`, `rejected`, `conflict`, `denied`, pre-apply error, watch cancel). Guarantees deterministic 0-extra-LLM-token confirmation completion, preserves `AuditID`/`:undo` unconditionally, and keeps session history cleanly paired for future user turns across all 3 providers (`contents_processor.go:588-698`).
3. **Pending Confirmation Lifetime — In-Process Bridge vs. Cross-Process Disk Resumption**
   - *Option A (Rejected)*: Persist pending confirmation tokens on disk under `XDG_STATE_HOME`. Expands attack surface for stale/replayed approvals across kubeconfig edits and contradicts `docs/references/lessons.md`.
   - *Option B (Chosen)*: Scope pending confirmations strictly to in-process memory inside `pkg/agent`, bound to `(confirmationID, functionCallID, sessionID, contextName, contextEpoch, expectedRV)`.
4. **Core Interface Evolution & TUI Keybinding Strategy — Additive Contracts & Contextual Routing vs. Breaking Interfaces & Global Keys**
   - *Option A (Rejected)*: Mutate `engine.ContextManager`, `engine.DeepAgent`, or `tui.Dispatcher`, or bind `a`/`f`/`x` globally in `tui.ResolveKey(..., FocusCanvas, ...)`. Breaks existing test mocks and `internal/tui/keymap_test.go:78-84,275`.
   - *Option B (Chosen)*: Keep existing interfaces unchanged; add `engine.ContextEpochProvider`, `engine.ConfirmationAgent`, `engine.ActionConfirm`, and contextual confirmation key interception inside `Model.handleKeyPress` strictly when `ViewDiffConfirmation` has an active `PendingConfirmation`.

---

## 5. Policy, Security & Quality Constraints

- **Authorization & Policy Isolation**:
  - `observe` remains the mandatory default `PolicyMode`; `--readonly` overrides all contexts to `observe` and omits/blocks `apply_resource_patch` and `propose_resource_patch`.
  - Both `propose` and `auto-safe` require explicit human confirmation in `v0.2` (zero unsupervised writes).
  - Canonical `v1/secrets` fail closed before `DryRunPatch` or confirmation pause.
  - Both Turn 1 and Turn 2 enforce `BeforeToolCallback` (`CheckMutation`), live uncached `CanI(..., "patch")`, and `PolicyGate` validation; direct `ActionConfirm` runs `syncContext()` and `CheckMutation` in `Orchestrator`.
- **TOCTOU, Replay & Invalidation Guarantees**:
  - Pending confirmations are single-use, in-process only, execute strictly from Turn-1-pinned `(target, pinnedPatch, expectedRV)`, and fail closed on context/epoch drift (`A -> B -> A`), new prompt, empty/mismatched `sessionID`, unknown ID, `patchJson` identity/RV injection, CLI `--yes` context/namespace drift, or `resourceVersion` drift (live `Get` pre-check + `policy.InjectResourceVersion` + Kubernetes `409 Conflict` wrapped as `engine.ErrConflict`).
- **Privacy & Secret Hygiene**:
  - Confirmation hints, payloads, `PatchPreview`, `PDBWarnings`, `RolloutStatus.Message`, `StreamDelta.Status`, `AuditRecord`, and `ev.Actions.RequestedToolConfirmations` are scrubbed via `*redact.Scrubber` / `PolicyGate`.
  - All TUI rendered strings pass through `SanitizeInline` / `SanitizeMultiline` (zero OSC/CSI terminal injection).
  - `BeforeModelCallback` (`callbacks.go:129-151`) and `contents_processor` ensure `adk_request_confirmation` events never leak into outbound LLM payloads and every tool call/response stays paired across Gemini, Anthropic, and OpenAI-compatible providers.
- **Architectural Firewalls & Binary Budget**:
  - Enforce all 3 `depguard` rules (`.golangci.yml:27-101`, `kaiscore/pkg/engine/firewall_test.go:26-92`): zero TUI in `kaiscore/**`; `k8s.io/*` only in `kaiscore/pkg/{k8s,remote}` (no umbrella `k8s.io/client-go/kubernetes`, `discovery`, or `dynamicinformer`); `adk/v2` and `genai` only in `kaiscore/pkg/agent/**`.
  - Zero new dependencies in `go.mod` / `kaiscore/go.mod`; `bin/kais-cli` remains `< 35 MB`.
  - Preserves shipped Milestone `005.2` surfaces (`Warnings`, `Runtime.Close()`, `StartupWarnings()`, `MCPWarnings()`, `signal.NotifyContext`, `mcpToolMeta`) without symbol conflicts.
- **Existing Test Preservation & Coverage**:
  - Preserve `kaiscore/pkg/agent/agent_test.go:573-675,785-833`, `kaiscore/pkg/engine/contracts_test.go:38-68`, `kaiscore/pkg/k8s/k8s_test.go:174-191`, `kaiscore/pkg/policy/policy_test.go:105-210`, `kaiscore/cmd/kais-cli/cli_test.go:226-255,340-389`, `internal/tui/keymap_test.go:78-84,275,293`, `internal/tui/model_test.go:581-586,978-982`, and `internal/tui/views_test.go:475-527,945-1010`.
  - Target `>= 80%` package-wide statement coverage on `pkg/engine`, `pkg/policy`, `pkg/agent`, `pkg/orchestrator`, `cmd/kais-cli`, `cmd/kais-tui`, and `internal/tui`, and `>= 80%` statement coverage on all modified/new functions in `pkg/k8s` (`65.9%` baseline at `6b3ef26`); pass `make verify`, `make eval`, `make check-bands`, and `make build-cli`.

---

## 6. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] PASSED by 3-skeptic independent read-only validation panel (3-of-3 unanimous APPROVED, 0 Blockers, 0 remaining Importants/Nits, Round 3 <= 3 per `docs/REVIEW.md`; see [`docs/reviews/2026-12-04-phase4-3-hitl-remediation-spec-validation.md`](../reviews/2026-12-04-phase4-3-hitl-remediation-spec-validation.md))
- **Sign-off**: [x] Human approval on 2026-12-04 (reconciled against post-`005.2` `HEAD` `6b3ef26`)
- **Ready for Stage 2b (Plan)**: `docs/plans/2026-12-04-phase4-3-hitl-remediation-plan.md`
