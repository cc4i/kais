package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	adkagent "google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"
	"google.golang.org/adk/v2/tool/toolconfirmation"
	"google.golang.org/genai"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

const (
	proposeResourcePatchToolName = "propose_resource_patch"
	applyResourcePatchToolName   = "apply_resource_patch"
)

type pendingPatchState struct {
	id                string
	kind              engine.ConfirmationKind
	adkConfirmID      string
	functionCallID    string
	sessionID         string
	contextName       string
	contextEpoch      uint64
	gvr               engine.GVR
	namespace         string
	name              string
	target            engine.ResourceRef
	pinnedPatch       []byte
	patchType         engine.PatchType
	expectedRV        string
	preview           *engine.PatchPreview
	hasPDBBlocker     bool
	pdbWarnings       []string
	hint              string
	auditPreviewID    string
	createdAt         time.Time
	commandPreview    string
	timeoutSeconds    int
	mcpServer         string
	mcpEndpoint       string
	mcpTool           string
	gcpProject        string
	argsSummary       string
	explicitNamespace string
	pinnedLocalCmd    *validatedLocalCmd
	pinnedMCPArgs     map[string]any
	pinnedMCPTool     tool.Tool
}

func (p *pendingPatchState) snapshot() *engine.PendingConfirmation {
	if p == nil {
		return nil
	}
	return &engine.PendingConfirmation{
		ID:              p.id,
		Kind:            engine.NormalizeConfirmationKind(p.kind),
		SessionID:       p.sessionID,
		Context:         p.contextName,
		Target:          p.target,
		ResourceVersion: p.expectedRV,
		HasPDBBlocker:   p.hasPDBBlocker,
		PDBWarnings:     append([]string(nil), p.pdbWarnings...),
		Hint:            p.hint,
		AuditPreviewID:  p.auditPreviewID,
		CreatedAt:       p.createdAt,
		CommandPreview:  p.commandPreview,
		TimeoutSeconds:  p.timeoutSeconds,
		MCPServer:       p.mcpServer,
		MCPEndpoint:     p.mcpEndpoint,
		MCPTool:         p.mcpTool,
		GCPProject:      p.gcpProject,
		ArgsSummary:     p.argsSummary,
	}
}

type turn2ExecState struct {
	pending             *pendingPatchState
	callerCtx           context.Context
	force               bool
	onDelta             func(engine.StreamDelta)
	outcome             string
	auditID             string
	rollout             *engine.RolloutStatus
	narrative           string
	capturedView        *engine.ViewSpec
	suggestedChips      []engine.ActionChip
	canceledBeforeApply bool
	handlerRan          bool
	conflictErr         error
}

type hitlBridge struct {
	mu          sync.Mutex
	pending     *pendingPatchState
	activeTurn2 *turn2ExecState
	gate        *policy.Gate
	modelName   string
	watchOpts   func() k8s.RolloutWatchOptions
}

func newHITLBridge(gate *policy.Gate, modelName string, watchOpts func() k8s.RolloutWatchOptions) *hitlBridge {
	return &hitlBridge{
		gate:      gate,
		modelName: modelName,
		watchOpts: watchOpts,
	}
}

func (b *hitlBridge) hasPending() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.pending != nil
}

func (b *hitlBridge) stage(p *pendingPatchState) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending != nil {
		return false
	}
	b.pending = p
	return true
}

func (b *hitlBridge) bindADKConfirmation(fc *genai.FunctionCall) {
	if b == nil || fc == nil || fc.Name != toolconfirmation.FunctionCallName {
		return
	}
	orig, err := toolconfirmation.OriginalCallFrom(fc)
	if err != nil || orig == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending != nil && (b.pending.functionCallID == "" || b.pending.functionCallID == orig.ID) {
		b.pending.adkConfirmID = fc.ID
	}
}

func (b *hitlBridge) activePendingForSession(sessionID string, scrubber *redact.Scrubber) (*engine.PendingConfirmation, *engine.ViewSpec) {
	if b == nil {
		return nil, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending == nil {
		return nil, nil
	}
	if b.pending.adkConfirmID == "" {
		// Confirmation pause did not emit a resumable ADK wrapper; clear safely.
		b.pending = nil
		return nil, nil
	}
	if b.pending.sessionID == "" {
		b.pending.sessionID = sessionID
	}
	return b.pending.snapshot(), buildPendingView(b.pending, scrubber)
}

func buildPendingView(p *pendingPatchState, scrubber *redact.Scrubber) *engine.ViewSpec {
	if p == nil {
		return nil
	}
	kind := engine.NormalizeConfirmationKind(p.kind)
	target := p.target
	var preview *engine.PatchPreview
	var title, subtitle, narrative string
	switch kind {
	case engine.ConfirmKindLocalCommand:
		title = fmt.Sprintf("Confirm Local Command: %s", p.target.Name)
		subtitle = fmt.Sprintf("Context=%s | Timeout=%ds | PreviewAudit=%s", p.contextName, p.timeoutSeconds, p.auditPreviewID)
		narrative = p.commandPreview
	case engine.ConfirmKindMCPCall:
		title = fmt.Sprintf("Confirm GCP MCP Tool: %s/%s", p.mcpServer, p.mcpTool)
		subtitle = fmt.Sprintf("Context=%s | Project=%s | PreviewAudit=%s", p.contextName, p.gcpProject, p.auditPreviewID)
		narrative = p.argsSummary
	default:
		if p.preview != nil {
			cp := *p.preview
			cp.PDBWarnings = append([]string(nil), p.pdbWarnings...)
			preview = &cp
		}
		title = fmt.Sprintf("Confirm Patch: %s", p.target.FQN())
		subtitle = fmt.Sprintf("Context=%s | RV=%s | PreviewAudit=%s", p.contextName, p.expectedRV, p.auditPreviewID)
	}
	view := &engine.ViewSpec{
		Kind:                engine.ViewDiffConfirmation,
		SubMode:             engine.ViewSubModeDiffConfirm,
		Target:              &target,
		Scope:               strings.TrimSpace(target.Namespace),
		Title:               title,
		Subtitle:            subtitle,
		Narrative:           narrative,
		Tier:                engine.TierSystem2Deep,
		DiffPreview:         preview,
		PendingConfirmation: p.snapshot(),
		AuditID:             p.auditPreviewID,
		ConfirmOutcome:      "pending",
		ConfirmKind:         kind,
	}
	scrubViewSpec(view, scrubber)
	return view
}

func (b *hitlBridge) recordInvalidated(p *pendingPatchState, reason string) string {
	if b == nil || p == nil || b.gate == nil {
		return ""
	}
	return recordDecisionID(b.gate, p, b.modelName, "invalidated", reason)
}

func (b *hitlBridge) latchedGCPMCPTool() tool.Tool {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.activeTurn2 != nil && b.activeTurn2.pending != nil && b.activeTurn2.pending.pinnedMCPTool != nil {
		return b.activeTurn2.pending.pinnedMCPTool
	}
	if b.pending != nil && b.pending.pinnedMCPTool != nil {
		return b.pending.pinnedMCPTool
	}
	return nil
}

func (b *hitlBridge) invalidate(reason string) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	p := b.pending
	b.pending = nil
	b.mu.Unlock()
	if p == nil {
		return false
	}
	b.recordInvalidated(p, reason)
	return true
}

func (b *hitlBridge) invalidateIfStale(liveContext string, liveEpoch uint64, reason string) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	p := b.pending
	if p == nil || (p.contextName == liveContext && p.contextEpoch == liveEpoch) {
		b.mu.Unlock()
		return false
	}
	b.pending = nil
	b.mu.Unlock()
	b.recordInvalidated(p, reason)
	return true
}

func (b *hitlBridge) setTurn2(exec *turn2ExecState) {
	b.mu.Lock()
	b.activeTurn2 = exec
	b.mu.Unlock()
}

func (b *hitlBridge) currentTurn2() *turn2ExecState {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.activeTurn2
}

func newConfirmationID() string {
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("conf-%d", time.Now().UTC().UnixNano())
	}
	return "conf-" + hex.EncodeToString(buf[:])
}

// policyPatchToolset dynamically exposes propose_resource_patch and apply_resource_patch
// only when PolicyGate is configured, --readonly is false, and either the turn started
// in a writable mode (so mid-turn switches into observe still route to BeforeToolCallback)
// or the live context is currently writable.
type policyPatchToolset struct {
	deps  toolDeps
	tools []tool.Tool
}

func newPolicyPatchToolset(d toolDeps) (*policyPatchToolset, error) {
	proposeTool, err := buildProposePatchTool(d)
	if err != nil {
		return nil, err
	}
	applyTool, err := buildApplyPatchTool(d)
	if err != nil {
		return nil, err
	}
	return &policyPatchToolset{
		deps:  d,
		tools: []tool.Tool{proposeTool, applyTool},
	}, nil
}

func (p *policyPatchToolset) Name() string { return "kais_policy_patch_toolset" }

func (p *policyPatchToolset) Tools(_ adkagent.ReadonlyContext) ([]tool.Tool, error) {
	if p.deps.gate == nil || p.deps.gate.ReadOnly() {
		return nil, nil
	}
	liveCtx := p.deps.sc.ClusterContext()
	if !p.deps.sc.patchToolsLatched() && p.deps.gate.EffectiveMode(liveCtx) == engine.PolicyObserve {
		return nil, nil
	}
	return p.tools, nil
}

func parsePatchToolType(raw string) (engine.PatchType, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "merge", string(engine.PatchMerge):
		return engine.PatchMerge, nil
	case "strategic", "strategic-merge", string(engine.PatchStrategicMerge):
		return engine.PatchStrategicMerge, nil
	case "json", "json-patch", string(engine.PatchJSON):
		return engine.PatchJSON, nil
	default:
		return "", fmt.Errorf("unsupported patchType %q (allowed: merge, strategic, json)", raw)
	}
}

func buildProposePatchTool(d toolDeps) (tool.Tool, error) {
	return functiontool.New(functiontool.Config{
		Name:        proposeResourcePatchToolName,
		Description: "Preview a Kubernetes patch (patchType: merge [default], strategic for array merges like containers/volumes/ports, or json for RFC 6902 arrays) with Server-Side DryRunAll and PDB blast-radius check (read-only; nothing is applied). Blocked in observe mode.",
	}, func(ctx adkagent.Context, args patchToolArgs) (map[string]any, error) {
		d.sc.toolMu.Lock()
		defer d.sc.toolMu.Unlock()
		if d.gate == nil {
			return nil, errors.New("policy gate not configured")
		}
		patchType, err := parsePatchToolType(args.PatchType)
		if err != nil {
			return nil, err
		}
		if !json.Valid([]byte(args.PatchJSON)) {
			return nil, errors.New("patchJson must be a valid JSON document")
		}
		ctxName, reader, err := d.sc.Current()
		if err != nil {
			return nil, err
		}
		gvr, err := reader.ResolveGVR(ctx, args.Resource)
		if err != nil {
			return nil, err
		}
		ns, err := d.scopedNamespace(gvr, args.Namespace, true)
		if err != nil {
			return nil, err
		}
		preview, rec, err := d.gate.ProposePatch(ctx, reader, ctxName, gvr, ns, args.Name, []byte(args.PatchJSON), patchType, "system2")
		if err != nil {
			return nil, err
		}
		pdbWarnings, hasPDB := k8s.EvaluatePDBBlockers(ctx, reader, gvr, ns, args.Name, preview.PostApplyYAML)
		preview.PDBWarnings = mergeScrubbedWarnings(preview.PDBWarnings, pdbWarnings, d.scrubber)
		target := preview.Target
		if target.Name == "" {
			target = engine.ResourceRef{
				Group:     gvr.Group,
				Version:   gvr.Version,
				Resource:  gvr.Resource,
				Namespace: ns,
				Name:      args.Name,
			}
		}
		d.capture(&engine.ViewSpec{
			Kind:        engine.ViewDiffConfirmation,
			SubMode:     engine.ViewSubModeDiffConfirm,
			Target:      &target,
			Scope:       strings.TrimSpace(target.Namespace),
			Title:       fmt.Sprintf("Dry-Run Patch Preview: %s", target.FQN()),
			Subtitle:    fmt.Sprintf("DryRunPassed=%v | audit=%s | read-only preview, nothing applied", preview.DryRunPassed, rec.ID),
			Tier:        engine.TierSystem2Deep,
			DiffPreview: preview,
			AuditID:     rec.ID,
		}, true, nil)
		return map[string]any{
			"auditId":       rec.ID,
			"dryRunPassed":  preview.DryRunPassed,
			"unifiedDiff":   preview.UnifiedDiff,
			"hasPDBBlocker": hasPDB,
			"pdbWarnings":   preview.PDBWarnings,
		}, nil
	})
}

func buildApplyPatchTool(d toolDeps) (tool.Tool, error) {
	return functiontool.New(functiontool.Config{
		Name:        applyResourcePatchToolName,
		Description: "Preview a Kubernetes patch (patchType: merge [default], strategic for containers/volumes/ports merges, or json for RFC 6902 arrays) with Server-Side DryRunAll and PDB checks, pause for explicit human approval, apply with optimistic-concurrency resourceVersion pinning, and watch rollout readiness up to 60s. Only ONE confirmation may be staged per turn (never call in parallel). Blocked in observe mode and on v1/secrets.",
	}, func(ctx adkagent.Context, args patchToolArgs) (map[string]any, error) {
		d.sc.toolMu.Lock()
		defer d.sc.toolMu.Unlock()

		if ctx.ToolConfirmation() != nil {
			return handleApplyPatchTurn2(ctx, d), nil
		}
		return handleApplyPatchTurn1(ctx, d, args)
	})
}

func handleApplyPatchTurn1(ctx adkagent.Context, d toolDeps, args patchToolArgs) (map[string]any, error) {
	if d.gate == nil {
		return nil, errors.New("policy gate not configured")
	}
	if d.hitl == nil {
		return nil, errors.New("HITL confirmation bridge not configured")
	}
	if d.hitl.hasPending() {
		return nil, errors.New("another confirmation is already pending in this turn; stage only one mutating action per turn and wait for operator approval")
	}
	patchType, err := parsePatchToolType(args.PatchType)
	if err != nil {
		return nil, err
	}
	if !json.Valid([]byte(args.PatchJSON)) {
		return nil, errors.New("patchJson must be a valid JSON document")
	}

	ctxName, reader, err := d.sc.Current()
	if err != nil {
		return nil, err
	}
	gvr, err := reader.ResolveGVR(ctx, args.Resource)
	if err != nil {
		return nil, err
	}
	ns, err := d.scopedNamespace(gvr, args.Namespace, true)
	if err != nil {
		return nil, err
	}

	rawPatch := []byte(args.PatchJSON)
	preview, proposedRec, err := d.gate.ProposePatch(ctx, reader, ctxName, gvr, ns, args.Name, rawPatch, patchType, d.hitl.modelName)
	if err != nil {
		return nil, err
	}

	expectedRV := strings.TrimSpace(preview.ResourceVersion)
	if expectedRV == "" {
		if liveDoc, gErr := reader.Get(ctx, gvr, ns, args.Name); gErr == nil && liveDoc != nil {
			expectedRV = strings.TrimSpace(liveDoc.Version)
		}
	}
	if expectedRV == "" {
		return nil, errors.New("refusing patch confirmation: target resourceVersion is empty (optimistic concurrency required)")
	}
	preview.ResourceVersion = expectedRV

	pdbWarnings, hasPDBBlocker := k8s.EvaluatePDBBlockers(ctx, reader, gvr, ns, args.Name, preview.PostApplyYAML)
	cleanWarnings := mergeScrubbedWarnings(preview.PDBWarnings, pdbWarnings, d.scrubber)
	preview.PDBWarnings = cleanWarnings

	target := engine.ResourceRef{
		Group:     gvr.Group,
		Version:   gvr.Version,
		Resource:  gvr.Resource,
		Namespace: ns,
		Name:      args.Name,
	}
	hint := scrubTextFull(fmt.Sprintf("Apply patch to %s in context %s (RV %s)", target.FQN(), ctxName, expectedRV), d.scrubber)
	// Avoid sensitive key names (such as "sessionId") and >=32-char hex tokens in confirmation payload.
	payload := map[string]any{
		"target":          target.FQN(),
		"context":         ctxName,
		"resourceVersion": expectedRV,
		"hasPDBBlocker":   hasPDBBlocker,
	}
	if err := ctx.RequestConfirmation(hint, payload); err != nil {
		return nil, fmt.Errorf("request tool confirmation: %w", err)
	}

	staged := &pendingPatchState{
		id:             newConfirmationID(),
		functionCallID: ctx.FunctionCallID(),
		sessionID:      ctx.SessionID(),
		contextName:    ctxName,
		contextEpoch:   d.sc.ContextEpoch(),
		gvr:            gvr,
		namespace:      ns,
		name:           args.Name,
		target:         target,
		pinnedPatch:    append([]byte(nil), rawPatch...),
		patchType:      patchType,
		expectedRV:     expectedRV,
		preview:        preview,
		hasPDBBlocker:  hasPDBBlocker,
		pdbWarnings:    cleanWarnings,
		hint:           hint,
		auditPreviewID: proposedRec.ID,
		createdAt:      time.Now().UTC(),
	}
	if !d.hitl.stage(staged) {
		return nil, errors.New("another patch confirmation is already pending")
	}

	d.sc.capture(buildPendingView(staged, d.scrubber), true, nil)

	return map[string]any{
		"status":         "awaiting_confirmation",
		"confirmationId": staged.id,
		"target":         target.FQN(),
		"auditPreviewId": proposedRec.ID,
		"hasPDBBlocker":  hasPDBBlocker,
		"pdbWarnings":    cleanWarnings,
	}, nil
}

func handleApplyPatchTurn2(ctx adkagent.Context, d toolDeps) map[string]any {
	if actions := ctx.Actions(); actions != nil {
		actions.SkipSummarization = true
	}
	tc := ctx.ToolConfirmation()
	if tc == nil || !tc.Confirmed {
		return map[string]any{"status": "rejected", "message": "operator rejected patch confirmation"}
	}
	exec := d.hitl.currentTurn2()
	if exec == nil || exec.pending == nil || engine.NormalizeConfirmationKind(exec.pending.kind) != engine.ConfirmKindPatch {
		return map[string]any{"status": "invalidated", "message": "no active confirmation execution context"}
	}
	if exec.pending.functionCallID != "" && ctx.FunctionCallID() != "" && exec.pending.functionCallID != ctx.FunctionCallID() {
		return map[string]any{"status": "invalidated", "message": "confirmation function call ID mismatch"}
	}
	exec.handlerRan = true
	p := exec.pending
	callerCtx := exec.callerCtx

	recordCanceledBeforeApply := func() map[string]any {
		auditID := d.hitl.recordInvalidated(p, "cancelled before live apply")
		exec.canceledBeforeApply = true
		exec.outcome = "invalidated"
		exec.auditID = auditID
		exec.narrative = "Patch confirmation cancelled before live apply; zero cluster writes executed."
		return map[string]any{"status": "cancelled_before_apply", "auditId": auditID}
	}

	if callerCtx.Err() != nil {
		return recordCanceledBeforeApply()
	}

	ctxName, reader, err := d.sc.Current()
	if err != nil {
		auditID := d.hitl.recordInvalidated(p, err.Error())
		exec.outcome = "invalidated"
		exec.auditID = auditID
		exec.narrative = scrubTextFull(fmt.Sprintf("Patch invalidated: %v", err), d.scrubber)
		exec.capturedView = buildConfirmOutcomeView(p, "invalidated", auditID, nil, exec.narrative, nil, d.scrubber)
		return map[string]any{"status": "invalidated", "auditId": auditID}
	}
	if ctxName != p.contextName || d.sc.ContextEpoch() != p.contextEpoch {
		auditID := d.hitl.recordInvalidated(p, "active kube context changed before apply")
		exec.outcome = "invalidated"
		exec.auditID = auditID
		exec.narrative = "Pending patch invalidated because active kube context changed before apply."
		exec.capturedView = buildConfirmOutcomeView(p, "invalidated", auditID, nil, exec.narrative, nil, d.scrubber)
		return map[string]any{"status": "invalidated", "auditId": auditID}
	}

	// Live uncached RBAC CanI("patch") check before live write.
	allowed, cErr := reader.CanI(callerCtx, p.namespace, p.gvr, p.name, "patch")
	if callerCtx.Err() != nil {
		return recordCanceledBeforeApply()
	}
	if cErr != nil || !allowed {
		reason := fmt.Sprintf("RBAC denied patch on %s %s/%s", p.gvr.String(), p.namespace, p.name)
		if cErr != nil {
			reason = fmt.Sprintf("RBAC CanI check failed: %v", cErr)
		}
		auditID := recordDecisionID(d.gate, p, d.hitl.modelName, "denied", reason)
		exec.outcome = "denied"
		exec.auditID = auditID
		exec.narrative = scrubTextFull("Patch denied: "+reason, d.scrubber)
		exec.capturedView = buildConfirmOutcomeView(p, "denied", auditID, nil, exec.narrative, nil, d.scrubber)
		return map[string]any{"status": "denied", "auditId": auditID}
	}

	// Optimistic-concurrency live resourceVersion pre-check.
	liveDoc, gErr := reader.Get(callerCtx, p.gvr, p.namespace, p.name)
	if callerCtx.Err() != nil {
		return recordCanceledBeforeApply()
	}
	if gErr != nil {
		if errors.Is(gErr, engine.ErrConflict) {
			return failTurn2Conflict(exec, d, p, gErr)
		}
		auditID := d.hitl.recordInvalidated(p, fmt.Sprintf("pre-apply live get failed: %v", gErr))
		exec.outcome = "invalidated"
		exec.auditID = auditID
		exec.narrative = scrubTextFull(fmt.Sprintf("Patch invalidated: failed to verify live object state: %v", gErr), d.scrubber)
		exec.capturedView = buildConfirmOutcomeView(p, "invalidated", auditID, nil, exec.narrative, nil, d.scrubber)
		return map[string]any{"status": "invalidated", "auditId": auditID}
	}
	liveRV := ""
	if liveDoc != nil {
		liveRV = strings.TrimSpace(liveDoc.Version)
	}
	if liveRV == "" || liveRV != p.expectedRV {
		cErr := fmt.Errorf("%w: target %s resourceVersion drifted from %q to %q", engine.ErrConflict, p.target.FQN(), p.expectedRV, liveRV)
		return failTurn2Conflict(exec, d, p, cErr)
	}
	preGen := extractResourceGeneration(liveDoc)

	// Live pre-apply PDB re-check when Force is false.
	if !exec.force {
		postYAML := ""
		if p.preview != nil {
			postYAML = p.preview.PostApplyYAML
		}
		livePDBWarnings, liveBlocked := k8s.EvaluatePDBBlockers(callerCtx, reader, p.gvr, p.namespace, p.name, postYAML)
		if callerCtx.Err() != nil {
			return recordCanceledBeforeApply()
		}
		if liveBlocked {
			cleanPDB := mergeScrubbedWarnings(p.pdbWarnings, livePDBWarnings, d.scrubber)
			if p.preview != nil {
				p.preview.PDBWarnings = cleanPDB
			}
			p.pdbWarnings = cleanPDB
			reason := "blocked by live PodDisruptionBudget check before apply (explicit force required)"
			if len(cleanPDB) > 0 {
				reason = cleanPDB[0]
			}
			auditID := recordDecisionID(d.gate, p, d.hitl.modelName, "denied", reason)
			exec.outcome = "denied"
			exec.auditID = auditID
			exec.narrative = scrubTextFull("Patch denied before apply: "+reason, d.scrubber)
			exec.capturedView = buildConfirmOutcomeView(p, "denied", auditID, nil, exec.narrative, nil, d.scrubber)
			return map[string]any{"status": "denied", "auditId": auditID}
		}
	}

	// Inject pinned resourceVersion into Turn-1-pinned patch bytes (never replayed session args).
	injectedPatch, injErr := policy.InjectResourceVersion(p.pinnedPatch, p.expectedRV)
	if injErr != nil {
		auditID := d.hitl.recordInvalidated(p, fmt.Sprintf("inject resourceVersion: %v", injErr))
		exec.outcome = "invalidated"
		exec.auditID = auditID
		exec.narrative = scrubTextFull(fmt.Sprintf("Patch invalidated: %v", injErr), d.scrubber)
		exec.capturedView = buildConfirmOutcomeView(p, "invalidated", auditID, nil, exec.narrative, nil, d.scrubber)
		return map[string]any{"status": "invalidated", "auditId": auditID}
	}

	if callerCtx.Err() != nil {
		return recordCanceledBeforeApply()
	}

	appliedDoc, appliedRec, applyErr := d.gate.ApplyApprovedPatch(
		callerCtx, reader, ctxName, p.gvr, p.namespace, p.name,
		injectedPatch, p.patchType, p.preview, d.hitl.modelName,
	)
	if applyErr != nil {
		if errors.Is(applyErr, engine.ErrConflict) {
			return failTurn2Conflict(exec, d, p, applyErr)
		}
		if callerCtx.Err() != nil && errors.Is(applyErr, context.Canceled) {
			return recordCanceledBeforeApply()
		}
		var denied *policy.DeniedError
		dec := "invalidated"
		if errors.As(applyErr, &denied) {
			dec = "denied"
		}
		auditID := recordDecisionID(d.gate, p, d.hitl.modelName, dec, applyErr.Error())
		exec.outcome = dec
		exec.auditID = auditID
		exec.narrative = scrubTextFull(fmt.Sprintf("Patch %s: %v", dec, applyErr), d.scrubber)
		exec.capturedView = buildConfirmOutcomeView(p, dec, auditID, nil, exec.narrative, nil, d.scrubber)
		return map[string]any{"status": dec, "auditId": auditID}
	}

	// Live apply succeeded and persisted "applied" AuditRecord!
	minGen := max(preGen, extractResourceGeneration(appliedDoc))
	var watchOpts k8s.RolloutWatchOptions
	if d.hitl.watchOpts != nil {
		watchOpts = d.hitl.watchOpts()
	}
	rollout := k8s.WatchRolloutReadiness(callerCtx, reader, p.gvr, p.namespace, p.name, minGen, watchOpts, func(st engine.RolloutStatus) {
		if exec.onDelta != nil && st.Message != "" {
			exec.onDelta(engine.StreamDelta{Status: scrubTextFull(st.Message, d.scrubber)})
		}
	})
	if rollout != nil {
		rollout.Message = scrubTextFull(rollout.Message, d.scrubber)
	}

	undoChip := engine.ActionChip{
		Hotkey:  "1",
		Label:   "Undo Dry-Run",
		Command: fmt.Sprintf(":undo %s --dry-run", appliedRec.ID),
		Tier:    engine.TierLocalFast,
	}
	narrative := fmt.Sprintf("Applied patch to %s (audit=%s).", p.target.FQN(), appliedRec.ID)
	if rollout != nil && rollout.Message != "" {
		narrative += " " + rollout.Message
	}
	narrative = scrubTextFull(narrative, d.scrubber)

	exec.outcome = "applied"
	exec.auditID = appliedRec.ID
	exec.rollout = rollout
	exec.narrative = narrative
	exec.suggestedChips = []engine.ActionChip{undoChip}
	exec.capturedView = buildConfirmOutcomeView(p, "applied", appliedRec.ID, rollout, narrative, exec.suggestedChips, d.scrubber)

	rolloutState := "not-applicable"
	if rollout != nil {
		rolloutState = rollout.State
	}
	return map[string]any{
		"status":       "applied",
		"auditId":      appliedRec.ID,
		"rolloutState": rolloutState,
	}
}

func failTurn2Conflict(exec *turn2ExecState, d toolDeps, p *pendingPatchState, err error) map[string]any {
	wrapped := err
	if !errors.Is(wrapped, engine.ErrConflict) {
		wrapped = fmt.Errorf("%w: %w", engine.ErrConflict, err)
	}
	auditID := d.hitl.recordInvalidated(p, wrapped.Error())
	exec.outcome = "conflict"
	exec.auditID = auditID
	exec.conflictErr = wrapped
	exec.narrative = scrubTextFull(fmt.Sprintf("Optimistic concurrency conflict on %s: %v", p.target.FQN(), wrapped), d.scrubber)
	exec.capturedView = buildConfirmOutcomeView(p, "conflict", auditID, nil, exec.narrative, nil, d.scrubber)
	return map[string]any{"status": "conflict", "auditId": auditID}
}

func recordDecisionID(gate *policy.Gate, p *pendingPatchState, model, decision, reason string) string {
	if gate == nil || p == nil {
		return ""
	}
	switch engine.NormalizeConfirmationKind(p.kind) {
	case engine.ConfirmKindLocalCommand:
		rec, err := gate.RecordActionDecision(
			p.contextName,
			"local-exec:"+p.target.Name,
			p.target,
			p.commandPreview,
			model,
			decision,
			reason,
		)
		if err != nil || rec == nil {
			return ""
		}
		return rec.ID
	case engine.ConfirmKindMCPCall:
		rec, err := gate.RecordActionDecision(
			p.contextName,
			"mcp-call:"+p.mcpServer+"/"+p.mcpTool,
			p.target,
			p.argsSummary,
			model,
			decision,
			reason,
		)
		if err != nil || rec == nil {
			return ""
		}
		return rec.ID
	default:
		rec, err := gate.RecordDecision(
			p.contextName, p.gvr, p.namespace, p.name,
			p.pinnedPatch, p.patchType, p.expectedRV, model,
			decision, reason,
		)
		if err != nil || rec == nil {
			return ""
		}
		return rec.ID
	}
}

func buildConfirmOutcomeView(
	p *pendingPatchState,
	outcome, auditID string,
	rollout *engine.RolloutStatus,
	narrative string,
	chips []engine.ActionChip,
	scrubber *redact.Scrubber,
) *engine.ViewSpec {
	kind := engine.ConfirmKindPatch
	titleTarget := ""
	var target *engine.ResourceRef
	scope := ""
	var preview *engine.PatchPreview
	if p != nil {
		kind = engine.NormalizeConfirmationKind(p.kind)
		titleTarget = p.target.FQN()
		targetCopy := p.target
		target = &targetCopy
		scope = strings.TrimSpace(targetCopy.Namespace)
		if kind == engine.ConfirmKindPatch && p.preview != nil {
			cp := *p.preview
			cp.PDBWarnings = append([]string(nil), p.pdbWarnings...)
			preview = &cp
		}
	}
	var title string
	switch kind {
	case engine.ConfirmKindLocalCommand:
		label := titleTarget
		if p != nil && strings.TrimSpace(p.target.Name) != "" {
			label = p.target.Name
		}
		title = fmt.Sprintf("Command %s: %s", strings.ToUpper(outcome), label)
	case engine.ConfirmKindMCPCall:
		label := titleTarget
		if p != nil && p.mcpServer != "" && p.mcpTool != "" {
			label = p.mcpServer + "/" + p.mcpTool
		}
		title = fmt.Sprintf("MCP Call %s: %s", strings.ToUpper(outcome), label)
	default:
		title = fmt.Sprintf("Patch %s: %s", strings.ToUpper(outcome), titleTarget)
	}
	sub := fmt.Sprintf("Outcome=%s", outcome)
	if auditID != "" {
		sub += fmt.Sprintf(" | audit=%s", auditID)
	}
	if rollout != nil && rollout.State != "" {
		sub += fmt.Sprintf(" | rollout=%s", rollout.State)
	}
	v := &engine.ViewSpec{
		Kind:                engine.ViewDiffConfirmation,
		SubMode:             engine.ViewSubModeDiffConfirm,
		Target:              target,
		Scope:               scope,
		Title:               title,
		Subtitle:            sub,
		Tier:                engine.TierSystem2Deep,
		DiffPreview:         preview,
		PendingConfirmation: nil,
		Rollout:             rollout,
		Narrative:           narrative,
		Chips:               chips,
		AuditID:             auditID,
		ConfirmOutcome:      outcome,
		ConfirmKind:         kind,
	}
	scrubViewSpec(v, scrubber)
	return v
}

func mergeScrubbedWarnings(existing, added []string, scrubber *redact.Scrubber) []string {
	var out []string
	seen := make(map[string]bool, len(existing)+len(added))
	for _, list := range [][]string{existing, added} {
		for _, w := range list {
			clean := strings.TrimSpace(scrubTextFull(w, scrubber))
			if clean == "" || seen[clean] {
				continue
			}
			seen[clean] = true
			out = append(out, clean)
		}
	}
	return out
}

func extractResourceGeneration(doc *engine.ResourceDoc) int64 {
	if doc == nil || doc.Raw == nil {
		return 0
	}
	meta, ok := doc.Raw["metadata"].(map[string]any)
	if !ok {
		return 0
	}
	switch v := meta["generation"].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	default:
		return 0
	}
}

// InvalidatePending clears any active in-process confirmation and logs an "invalidated" audit entry.
func (r *Runtime) InvalidatePending(reason string) bool {
	if r == nil || r.hitl == nil {
		return false
	}
	return r.hitl.invalidate(reason)
}

// InvalidatePendingIfStale clears the active confirmation only when liveContext or liveEpoch
// differs from the confirmation's pinned (contextName, contextEpoch).
func (r *Runtime) InvalidatePendingIfStale(liveContext string, liveEpoch uint64, reason string) bool {
	if r == nil || r.hitl == nil {
		return false
	}
	return r.hitl.invalidateIfStale(liveContext, liveEpoch, reason)
}

// ConfirmPending resumes a paused in-process ADK confirmation on sessionID, enforcing
// single-use consumption, context/epoch parity, PDB guards, live uncached CanI, optimistic-concurrency
// resourceVersion pinning, bounded rollout watching, and SkipSummarization=true.
func (r *Runtime) ConfirmPending(
	ctx context.Context,
	sessionID string,
	decision engine.ConfirmationDecision,
	onDelta func(engine.StreamDelta),
) (*engine.DeepAnalysisResult, error) {
	if strings.TrimSpace(decision.ConfirmationID) == "" {
		return nil, errors.New("confirmation ID must not be empty")
	}
	if decision.Force && !decision.Approved {
		return nil, errors.New("confirmation decision cannot set force without approved")
	}
	sessID := strings.TrimSpace(sessionID)
	if sessID == "" {
		return nil, errors.New("session ID must not be empty")
	}

	r.beginOp()
	defer r.endOp()

	r.runMu.Lock()
	defer r.runMu.Unlock()

	activeCtx := r.session.ClusterContext()
	activeEpoch := r.session.ContextEpoch()
	activePolicy := engine.PolicyObserve
	if r.cfg.PolicyGate != nil {
		activePolicy = r.cfg.PolicyGate.EffectiveMode(activeCtx)
	}

	r.hitl.mu.Lock()
	p := r.hitl.pending
	if p == nil {
		r.hitl.mu.Unlock()
		return r.invalidatedResult(nil, "", "No active pending confirmation (already consumed, invalidated, or expired).", activeCtx, activePolicy), nil
	}
	if p.id != strings.TrimSpace(decision.ConfirmationID) {
		r.hitl.mu.Unlock()
		return nil, fmt.Errorf("unknown confirmation ID %q", decision.ConfirmationID)
	}
	if p.sessionID != "" && p.sessionID != sessID {
		r.hitl.mu.Unlock()
		return nil, fmt.Errorf("confirmation %q belongs to a different session", decision.ConfirmationID)
	}
	// Atomically consume pending confirmation for single-use semantics.
	r.hitl.pending = nil
	r.hitl.mu.Unlock()

	if p.adkConfirmID == "" {
		auditID := r.hitl.recordInvalidated(p, "missing ADK confirmation call ID")
		return r.invalidatedResult(p, auditID, "Pending confirmation was not resumable and has been invalidated.", activeCtx, activePolicy), nil
	}
	if activeCtx != p.contextName || activeEpoch != p.contextEpoch {
		auditID := r.hitl.recordInvalidated(p, "active kube context changed before confirmation")
		return r.invalidatedResult(p, auditID, "Pending confirmation invalidated because active kube context changed.", activeCtx, activePolicy), nil
	}

	r.guard.ResetTurn()
	_, _, _ = r.session.takeCaptured()
	r.session.setPatchLatched(r.cfg.PolicyGate != nil && !r.cfg.PolicyGate.ReadOnly())
	defer r.session.setPatchLatched(false)

	kind := engine.NormalizeConfirmationKind(p.kind)

	// Branch 1: Explicit rejection.
	if !decision.Approved {
		reason := strings.TrimSpace(decision.Reason)
		if reason == "" {
			switch kind {
			case engine.ConfirmKindLocalCommand:
				reason = "operator rejected local command confirmation"
			case engine.ConfirmKindMCPCall:
				reason = "operator rejected GCP MCP confirmation"
			default:
				reason = "operator rejected patch confirmation"
			}
		}
		auditID := recordDecisionID(r.cfg.PolicyGate, p, r.activeProfile.Model, "rejected", reason)
		// Temporarily expose latched MCP tool (if any) during confirmation closure; Turn-2 sees Confirmed=false -> 0 exec.
		r.hitl.setTurn2(&turn2ExecState{pending: p})
		_ = r.resumeADKConfirmation(context.WithoutCancel(ctx), sessID, p.adkConfirmID, false)
		r.hitl.setTurn2(nil)
		if onDelta != nil {
			onDelta(engine.StreamDelta{Done: true})
		}
		var narrative string
		switch kind {
		case engine.ConfirmKindLocalCommand:
			narrative = scrubTextFull(fmt.Sprintf("Rejected command `%s` (audit=%s).", p.commandPreview, auditID), r.cfg.Scrubber)
		case engine.ConfirmKindMCPCall:
			narrative = scrubTextFull(fmt.Sprintf("Rejected GCP MCP tool %s/%s (audit=%s).", p.mcpServer, p.mcpTool, auditID), r.cfg.Scrubber)
		default:
			narrative = scrubTextFull(fmt.Sprintf("Rejected patch for %s (audit=%s).", p.target.FQN(), auditID), r.cfg.Scrubber)
		}
		view := buildConfirmOutcomeView(p, "rejected", auditID, nil, narrative, nil, r.cfg.Scrubber)
		return &engine.DeepAnalysisResult{
			Narrative:      narrative,
			Provider:       r.activeProfile.Provider,
			Model:          r.activeProfile.Model,
			ToolCalls:      r.guard.ToolCalls(),
			AuditID:        auditID,
			CapturedView:   view,
			ActiveContext:  activeCtx,
			ActivePolicy:   activePolicy,
			ConfirmOutcome: "rejected",
			Warnings:       r.MCPWarnings(),
		}, nil
	}

	// Branch 1.5: Live policy gate check — if context policy downgraded to observe or --readonly before approval,
	// invalidate cleanly without executing any mutation.
	if r.cfg.PolicyGate == nil || r.cfg.PolicyGate.ReadOnly() || activePolicy == engine.PolicyObserve {
		auditID := r.hitl.recordInvalidated(p, "policy is observe or --readonly before confirmation execution")
		r.hitl.setTurn2(&turn2ExecState{pending: p})
		_ = r.resumeADKConfirmation(context.WithoutCancel(ctx), sessID, p.adkConfirmID, false)
		r.hitl.setTurn2(nil)
		if onDelta != nil {
			onDelta(engine.StreamDelta{Done: true})
		}
		return r.invalidatedResult(p, auditID, "Pending confirmation invalidated because active policy is read-only/observe.", activeCtx, activePolicy), nil
	}

	// Branch 2: Unforced PDB blocker detected at Turn 1 (patch kind only) -> consume, audit "denied", close ADK cleanly.
	if kind == engine.ConfirmKindPatch && p.hasPDBBlocker && !decision.Force {
		reason := "blocked by PodDisruptionBudget (disruptionsAllowed=0); explicit force required"
		if len(p.pdbWarnings) > 0 {
			reason = p.pdbWarnings[0]
		}
		auditID := recordDecisionID(r.cfg.PolicyGate, p, r.activeProfile.Model, "denied", reason)
		_ = r.resumeADKConfirmation(context.WithoutCancel(ctx), sessID, p.adkConfirmID, false)
		if onDelta != nil {
			onDelta(engine.StreamDelta{Done: true})
		}
		narrative := scrubTextFull("Patch denied: "+reason, r.cfg.Scrubber)
		view := buildConfirmOutcomeView(p, "denied", auditID, nil, narrative, nil, r.cfg.Scrubber)
		return &engine.DeepAnalysisResult{
			Narrative:      narrative,
			Provider:       r.activeProfile.Provider,
			Model:          r.activeProfile.Model,
			ToolCalls:      r.guard.ToolCalls(),
			AuditID:        auditID,
			CapturedView:   view,
			ActiveContext:  activeCtx,
			ActivePolicy:   activePolicy,
			ConfirmOutcome: "denied",
			Warnings:       r.MCPWarnings(),
		}, nil
	}

	// Branch 3: Approved (or Force-approved for patch) -> resume ADK Turn 2 under context.WithoutCancel(ctx)
	// while threading cancellable ctx into pre-apply checks and execution.
	exec := &turn2ExecState{
		pending:   p,
		callerCtx: ctx,
		force:     kind == engine.ConfirmKindPatch && decision.Force,
		onDelta:   onDelta,
	}
	r.hitl.setTurn2(exec)
	defer r.hitl.setTurn2(nil)

	runErr := r.resumeADKConfirmation(context.WithoutCancel(ctx), sessID, p.adkConfirmID, true)
	if onDelta != nil {
		onDelta(engine.StreamDelta{Done: true})
	}
	if exec.canceledBeforeApply {
		return nil, context.Canceled
	}
	if !exec.handlerRan {
		// Turn-2 BeforeToolCallback denied execution before handler ran (or ADK failed before dispatch).
		if runErr != nil {
			return nil, runErr
		}
		var narrative string
		switch kind {
		case engine.ConfirmKindLocalCommand:
			narrative = scrubTextFull(fmt.Sprintf("Local command denied by policy before execution: `%s`.", p.commandPreview), r.cfg.Scrubber)
		case engine.ConfirmKindMCPCall:
			narrative = scrubTextFull(fmt.Sprintf("GCP MCP tool denied by policy before execution: %s/%s.", p.mcpServer, p.mcpTool), r.cfg.Scrubber)
		default:
			narrative = scrubTextFull(fmt.Sprintf("Patch denied by policy before live apply for %s.", p.target.FQN()), r.cfg.Scrubber)
		}
		view := buildConfirmOutcomeView(p, "denied", "", nil, narrative, nil, r.cfg.Scrubber)
		return &engine.DeepAnalysisResult{
			Narrative:      narrative,
			Provider:       r.activeProfile.Provider,
			Model:          r.activeProfile.Model,
			ToolCalls:      r.guard.ToolCalls(),
			CapturedView:   view,
			ActiveContext:  activeCtx,
			ActivePolicy:   activePolicy,
			ConfirmOutcome: "denied",
			Warnings:       r.MCPWarnings(),
		}, nil
	}

	res := &engine.DeepAnalysisResult{
		Narrative:        exec.narrative,
		Provider:         r.activeProfile.Provider,
		Model:            r.activeProfile.Model,
		UsedSkills:       r.guard.UsedSkills(),
		LoadedSkills:     append([]string(nil), r.skillNames...),
		ToolCalls:        r.guard.ToolCalls(),
		SuggestedChips:   exec.suggestedChips,
		AuditID:          exec.auditID,
		CapturedView:     exec.capturedView,
		AutoSwitchCanvas: true,
		ActiveContext:    r.session.ClusterContext(),
		ActivePolicy:     activePolicy,
		Rollout:          exec.rollout,
		ConfirmOutcome:   exec.outcome,
		Warnings:         r.MCPWarnings(),
	}
	if exec.conflictErr != nil {
		return res, exec.conflictErr
	}
	return res, nil
}

func (r *Runtime) resumeADKConfirmation(runCtx context.Context, sessionID, adkConfirmID string, confirmed bool) error {
	confirmMsg := &genai.Content{
		Role: genai.RoleUser,
		Parts: []*genai.Part{{
			FunctionResponse: &genai.FunctionResponse{
				ID:   adkConfirmID,
				Name: toolconfirmation.FunctionCallName,
				Response: map[string]any{
					"confirmed": confirmed,
				},
			},
		}},
	}
	runCfg := adkagent.RunConfig{
		MaxLLMCalls:   maxLLMCallsPerTurn,
		StreamingMode: adkagent.StreamingModeSSE,
	}
	for _, err := range r.runner.Run(runCtx, "sre", sessionID, confirmMsg, runCfg) {
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) invalidatedResult(p *pendingPatchState, auditID, narrative, activeCtx string, activePolicy engine.PolicyMode) *engine.DeepAnalysisResult {
	cleanNarrative := scrubTextFull(narrative, r.cfg.Scrubber)
	var view *engine.ViewSpec
	if p != nil {
		view = buildConfirmOutcomeView(p, "invalidated", auditID, nil, cleanNarrative, nil, r.cfg.Scrubber)
	}
	return &engine.DeepAnalysisResult{
		Narrative:      cleanNarrative,
		Provider:       r.activeProfile.Provider,
		Model:          r.activeProfile.Model,
		AuditID:        auditID,
		CapturedView:   view,
		ActiveContext:  activeCtx,
		ActivePolicy:   activePolicy,
		ConfirmOutcome: "invalidated",
		Warnings:       r.MCPWarnings(),
	}
}

var _ engine.ConfirmationAgent = (*Runtime)(nil)
