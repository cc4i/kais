package orchestrator

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
)

const (
	tier0ConfirmPrefix  = "t0c-"
	maxScaleReplicas    = 1000
	defaultDrainTimeout = 60 * time.Second
)

type tier0OpKind string

const (
	tier0OpPatch   tier0OpKind = "patch"
	tier0OpDelete  tier0OpKind = "delete"
	tier0OpDrain   tier0OpKind = "drain"
	tier0OpTrigger tier0OpKind = "trigger"
)

type tier0PendingOp struct {
	id              string
	kind            tier0OpKind
	action          string
	contextName     string
	contextEpoch    uint64
	gvr             engine.GVR
	target          engine.ResourceRef
	resourceVersion string
	hasPDBBlocker   bool
	pdbWarnings     []string
	preview         *engine.PatchPreview
	patch           []byte
	patchType       engine.PatchType
	deleteOpts      engine.DeleteOptions
	drainOpts       engine.DrainOptions
	drainEvictPods  []engine.ResourceDoc
	drainSkipPods   []string
	triggerJobObj   map[string]any
	createdAt       time.Time
}

func newTier0ConfirmID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%s%d", tier0ConfirmPrefix, time.Now().UTC().UnixNano())
	}
	return tier0ConfirmPrefix + hex.EncodeToString(b[:])
}

func (o *Orchestrator) requireMutationPolicy(ctxName, action string) error {
	if o.deps.PolicyGate == nil {
		return &policy.DeniedError{
			Context: ctxName,
			Mode:    engine.PolicyObserve,
			Action:  action,
			Reason:  "no policy gate configured; mutations fail closed",
		}
	}
	return o.deps.PolicyGate.CheckMutation(ctxName, action)
}

func (o *Orchestrator) hasMatchingTier0Confirm(confirmID string) bool {
	id := strings.TrimSpace(confirmID)
	if id == "" {
		return false
	}
	if strings.HasPrefix(id, tier0ConfirmPrefix) {
		return true
	}
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.pendingTier0 != nil && o.pendingTier0.id == id
}

func (o *Orchestrator) setPendingTier0(op *tier0PendingOp) {
	o.invalidateTier0Pending("superseded-by-new-preview")
	o.mu.Lock()
	o.pendingTier0 = op
	o.mu.Unlock()
}

func (o *Orchestrator) invalidateTier0Pending(reason string) {
	o.mu.Lock()
	prev := o.pendingTier0
	o.pendingTier0 = nil
	o.mu.Unlock()
	if prev == nil {
		return
	}
	o.recordTier0Decision(prev, "invalidated", reason)
}

func (o *Orchestrator) invalidateTier0PendingIfStale(liveCtx string, liveEpoch uint64, reason string) {
	o.mu.Lock()
	prev := o.pendingTier0
	if prev != nil && (prev.contextName != liveCtx || prev.contextEpoch != liveEpoch) {
		o.pendingTier0 = nil
	} else {
		prev = nil
	}
	o.mu.Unlock()
	if prev == nil {
		return
	}
	o.recordTier0Decision(prev, "invalidated", reason)
}

func (o *Orchestrator) recordTier0Decision(op *tier0PendingOp, decision, reason string) {
	if op == nil || o.deps.PolicyGate == nil {
		return
	}
	_, _ = o.deps.PolicyGate.RecordDecision(
		op.contextName,
		op.gvr,
		op.target.Namespace,
		op.target.Name,
		op.patch,
		op.patchType,
		op.resourceVersion,
		tier0Mode,
		decision,
		reason,
	)
}

func (o *Orchestrator) buildTier0PreviewView(op *tier0PendingOp, title, subtitle, narrative string) *engine.ViewSpec {
	targetCopy := op.target
	hint := "Press a to approve, x to reject"
	if op.hasPDBBlocker {
		hint = "PDB blocker detected: press f (--force) to override, x to reject"
	}
	pending := &engine.PendingConfirmation{
		ID:              op.id,
		Context:         op.contextName,
		Target:          op.target,
		ResourceVersion: op.resourceVersion,
		HasPDBBlocker:   op.hasPDBBlocker,
		PDBWarnings:     append([]string(nil), op.pdbWarnings...),
		Hint:            hint,
		CreatedAt:       op.createdAt,
	}
	view := &engine.ViewSpec{
		Kind:                engine.ViewDiffConfirmation,
		SubMode:             engine.ViewSubModeDiffConfirm,
		Target:              &targetCopy,
		Scope:               strings.TrimSpace(op.target.Namespace),
		Title:               title,
		Subtitle:            subtitle,
		Tier:                engine.TierLocalFast,
		RouterMode:          tier0Mode,
		DiffPreview:         op.preview,
		PendingConfirmation: pending,
		Narrative:           narrative,
		Warnings:            mergeScrubbedWarnings(o.deps.Scrubber, op.pdbWarnings),
		AutoSwitchCanvas:    true,
	}
	o.updateWorkspace(view, &targetCopy)
	return view
}

func (o *Orchestrator) evaluatePDB(ctx context.Context, reader engine.ClusterReader, gvr engine.GVR, ns, name, postYAML string, existing []string) ([]string, bool) {
	warnings := append([]string(nil), existing...)
	blocker := false
	if eval, ok := engine.AsPDBEvaluator(reader); ok {
		w, blk := eval.EvaluatePDBBlockers(ctx, gvr, ns, name, postYAML)
		if len(w) > 0 {
			warnings = append(warnings, w...)
		}
		if blk {
			blocker = true
		}
	}
	warnings = mergeScrubbedWarnings(o.deps.Scrubber, warnings)
	return warnings, blocker
}

func (o *Orchestrator) handleScale(ctx context.Context, act engine.Action, cmd parsedCommand, ns, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	// Parse target and replica count BEFORE any cluster call so invalid replica counts fail immediately.
	targetTok := strings.TrimSpace(cmd.target)
	replicaTok := ""
	switch len(cmd.extraTargets) {
	case 0:
		// Allow ":scale <replicas>" when active/action target is selected.
		if _, err := strconv.Atoi(targetTok); err == nil {
			replicaTok = targetTok
			targetTok = ""
		} else {
			return nil, errors.New("usage: :scale <target> <replicas> (0..1000)")
		}
	case 1:
		replicaTok = strings.TrimSpace(cmd.extraTargets[0])
	default:
		return nil, errors.New("usage: :scale <target> <replicas> (0..1000)")
	}
	replicas, err := strconv.Atoi(replicaTok)
	if err != nil {
		return nil, fmt.Errorf("invalid replica count %q (must be an integer between 0 and %d)", replicaTok, maxScaleReplicas)
	}
	if replicas < 0 || replicas > maxScaleReplicas {
		return nil, fmt.Errorf("replica count %d out of range [0, %d]", replicas, maxScaleReplicas)
	}

	if err := o.requireMutationPolicy(ctxName, "tier0:scale"); err != nil {
		return nil, err
	}

	scaleCmd := cmd
	scaleCmd.target = targetTok
	scaleCmd.extraTargets = nil
	ref, _, err := o.resolveTarget(ctx, reader, act, scaleCmd, ns, "deployments", true)
	if err != nil {
		return nil, err
	}
	gvr := gvrOf(ref)
	switch strings.ToLower(gvr.Resource) {
	case "deployments", "statefulsets", "replicasets":
	default:
		return nil, fmt.Errorf("scale is only supported on deployments, statefulsets, and replicasets (got %q)", gvr.Resource)
	}

	patchBytes, err := json.Marshal(map[string]any{
		"spec": map[string]any{"replicas": replicas},
	})
	if err != nil {
		return nil, err
	}
	preview, _, err := o.deps.PolicyGate.ProposePatch(ctx, reader, ctxName, gvr, ref.Namespace, ref.Name, patchBytes, engine.PatchStrategicMerge, tier0Mode)
	if err != nil {
		return nil, err
	}
	pdbWarnings, hasBlocker := o.evaluatePDB(ctx, reader, gvr, ref.Namespace, ref.Name, preview.PostApplyYAML, preview.PDBWarnings)
	preview.PDBWarnings = pdbWarnings

	op := &tier0PendingOp{
		id:              newTier0ConfirmID(),
		kind:            tier0OpPatch,
		action:          "tier0:scale",
		contextName:     ctxName,
		contextEpoch:    o.liveContextEpoch(),
		gvr:             gvr,
		target:          ref,
		resourceVersion: preview.ResourceVersion,
		hasPDBBlocker:   hasBlocker,
		pdbWarnings:     pdbWarnings,
		preview:         preview,
		patch:           patchBytes,
		patchType:       engine.PatchStrategicMerge,
		createdAt:       time.Now().UTC(),
	}
	o.setPendingTier0(op)
	return o.buildTier0PreviewView(
		op,
		fmt.Sprintf("Confirm Scale: %s -> %d replicas", ref.FQN(), replicas),
		fmt.Sprintf("Context %s | DryRunPassed=%v | Confirm %s", ctxName, preview.DryRunPassed, op.id),
		fmt.Sprintf("Scale %s/%s to %d replica(s).", ref.Resource, ref.FQN(), replicas),
	), nil
}

func (o *Orchestrator) handleRestart(ctx context.Context, act engine.Action, cmd parsedCommand, ns, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	if cmd.verb == "rollout" {
		if !strings.EqualFold(strings.TrimSpace(cmd.target), "restart") {
			return nil, fmt.Errorf("unsupported rollout subcommand %q (supported: restart)", cmd.target)
		}
		if len(cmd.extraTargets) > 0 {
			cmd.target = cmd.extraTargets[0]
			cmd.extraTargets = cmd.extraTargets[1:]
		} else {
			cmd.target = ""
		}
		cmd.verb = "restart"
	}

	if err := o.requireMutationPolicy(ctxName, "tier0:restart"); err != nil {
		return nil, err
	}

	ref, _, err := o.resolveTarget(ctx, reader, act, cmd, ns, "deployments", true)
	if err != nil {
		return nil, err
	}
	gvr := gvrOf(ref)
	switch strings.ToLower(gvr.Resource) {
	case "deployments", "statefulsets", "daemonsets":
	default:
		return nil, fmt.Errorf("restart is only supported on deployments, statefulsets, and daemonsets (got %q)", gvr.Resource)
	}

	ts := time.Now().UTC().Format(time.RFC3339)
	patchBytes, err := json.Marshal(map[string]any{
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{
					"annotations": map[string]any{
						"kubectl.kubernetes.io/restartedAt": ts,
					},
				},
			},
		},
	})
	if err != nil {
		return nil, err
	}

	preview, _, err := o.deps.PolicyGate.ProposePatch(ctx, reader, ctxName, gvr, ref.Namespace, ref.Name, patchBytes, engine.PatchStrategicMerge, tier0Mode)
	if err != nil {
		return nil, err
	}
	pdbWarnings, hasBlocker := o.evaluatePDB(ctx, reader, gvr, ref.Namespace, ref.Name, preview.PostApplyYAML, preview.PDBWarnings)
	preview.PDBWarnings = pdbWarnings

	op := &tier0PendingOp{
		id:              newTier0ConfirmID(),
		kind:            tier0OpPatch,
		action:          "tier0:restart",
		contextName:     ctxName,
		contextEpoch:    o.liveContextEpoch(),
		gvr:             gvr,
		target:          ref,
		resourceVersion: preview.ResourceVersion,
		hasPDBBlocker:   hasBlocker,
		pdbWarnings:     pdbWarnings,
		preview:         preview,
		patch:           patchBytes,
		patchType:       engine.PatchStrategicMerge,
		createdAt:       time.Now().UTC(),
	}
	o.setPendingTier0(op)
	return o.buildTier0PreviewView(
		op,
		fmt.Sprintf("Confirm Rollout Restart: %s", ref.FQN()),
		fmt.Sprintf("Context %s | DryRunPassed=%v | Confirm %s", ctxName, preview.DryRunPassed, op.id),
		fmt.Sprintf("Trigger rolling restart on %s/%s (restartedAt=%s).", ref.Resource, ref.FQN(), ts),
	), nil
}

func (o *Orchestrator) handleCordonUncordon(ctx context.Context, act engine.Action, cmd parsedCommand, ctxName string, reader engine.ClusterReader, cordon bool) (*engine.ViewSpec, error) {
	actionName := "tier0:cordon"
	verbLabel := "Cordon"
	if !cordon {
		actionName = "tier0:uncordon"
		verbLabel = "Uncordon"
	}
	if err := o.requireMutationPolicy(ctxName, actionName); err != nil {
		return nil, err
	}

	ref, _, err := o.resolveTarget(ctx, reader, act, cmd, "", "nodes", false)
	if err != nil {
		return nil, err
	}
	gvr := gvrOf(ref)
	if gvr != engine.GVRNodes {
		return nil, fmt.Errorf("%s is only supported on nodes (got %q)", strings.ToLower(verbLabel), gvr.Resource)
	}
	ref.Namespace = ""

	patchBytes, err := json.Marshal(map[string]any{
		"spec": map[string]any{"unschedulable": cordon},
	})
	if err != nil {
		return nil, err
	}
	preview, _, err := o.deps.PolicyGate.ProposePatch(ctx, reader, ctxName, gvr, "", ref.Name, patchBytes, engine.PatchStrategicMerge, tier0Mode)
	if err != nil {
		return nil, err
	}
	pdbWarnings, hasBlocker := o.evaluatePDB(ctx, reader, gvr, "", ref.Name, preview.PostApplyYAML, preview.PDBWarnings)
	preview.PDBWarnings = pdbWarnings

	op := &tier0PendingOp{
		id:              newTier0ConfirmID(),
		kind:            tier0OpPatch,
		action:          actionName,
		contextName:     ctxName,
		contextEpoch:    o.liveContextEpoch(),
		gvr:             gvr,
		target:          ref,
		resourceVersion: preview.ResourceVersion,
		hasPDBBlocker:   hasBlocker,
		pdbWarnings:     pdbWarnings,
		preview:         preview,
		patch:           patchBytes,
		patchType:       engine.PatchStrategicMerge,
		createdAt:       time.Now().UTC(),
	}
	o.setPendingTier0(op)
	return o.buildTier0PreviewView(
		op,
		fmt.Sprintf("Confirm %s Node: %s", verbLabel, ref.Name),
		fmt.Sprintf("Context %s | DryRunPassed=%v | Confirm %s", ctxName, preview.DryRunPassed, op.id),
		fmt.Sprintf("Set spec.unschedulable=%v on node %s.", cordon, ref.Name),
	), nil
}

func (o *Orchestrator) handleDelete(ctx context.Context, act engine.Action, cmd parsedCommand, ns, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	if err := o.requireMutationPolicy(ctxName, "tier0:delete"); err != nil {
		return nil, err
	}
	ref, _, err := o.resolveTarget(ctx, reader, act, cmd, ns, "", true)
	if err != nil {
		return nil, err
	}
	gvr := gvrOf(ref)
	if blocked, reason := policy.IsProtectedDeleteTarget(gvr, ref.Namespace, ref.Name); blocked {
		return nil, &policy.DeniedError{
			Context: ctxName,
			Mode:    o.policyFor(ctxName),
			Action:  "tier0:delete",
			Reason:  reason,
		}
	}

	allowed, err := reader.CanI(ctx, ref.Namespace, gvr, ref.Name, "delete")
	if err != nil {
		return nil, fmt.Errorf("rbac CanI check failed: %s", o.scrubInline(err.Error()))
	}
	if !allowed {
		return nil, &policy.DeniedError{
			Context: ctxName,
			Mode:    o.policyFor(ctxName),
			Action:  "tier0:delete",
			Reason:  fmt.Sprintf("RBAC denied delete on %s %s", gvr.String(), ref.FQN()),
		}
	}

	doc, err := reader.Get(ctx, gvr, ref.Namespace, ref.Name)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, fmt.Errorf("%w: %s %s", engine.ErrNotFound, gvr.String(), ref.FQN())
	}

	delOpts := engine.DeleteOptions{
		DryRun:             true,
		GracePeriodSeconds: cmd.gracePeriod,
		PropagationPolicy:  cmd.propagation,
	}
	if mut, ok := engine.AsClusterMutator(reader); ok {
		if dErr := mut.Delete(ctx, gvr, ref.Namespace, ref.Name, delOpts); dErr != nil {
			return nil, fmt.Errorf("server-side dry-run delete failed: %s", o.scrubInline(dErr.Error()))
		}
	}

	projected := o.deps.Scrubber.Project(*doc)
	preYAMLBytes, _ := yaml.Marshal(projected)
	preYAML := strings.TrimSpace(string(preYAMLBytes))
	pdbWarnings, hasBlocker := o.evaluatePDB(ctx, reader, gvr, ref.Namespace, ref.Name, "", nil)

	preview := &engine.PatchPreview{
		Target:          ref,
		PreApplyYAML:    preYAML,
		UnifiedDiff:     fmt.Sprintf("--- %s/%s\n+++ /dev/null\n-DELETE %s %s (propagation=%s)", ref.Resource, ref.FQN(), gvr.String(), ref.FQN(), nonEmptyProp(cmd.propagation)),
		ResourceVersion: doc.Version,
		PDBWarnings:     pdbWarnings,
		DryRunPassed:    true,
	}

	op := &tier0PendingOp{
		id:              newTier0ConfirmID(),
		kind:            tier0OpDelete,
		action:          "tier0:delete",
		contextName:     ctxName,
		contextEpoch:    o.liveContextEpoch(),
		gvr:             gvr,
		target:          ref,
		resourceVersion: doc.Version,
		hasPDBBlocker:   hasBlocker,
		pdbWarnings:     pdbWarnings,
		preview:         preview,
		deleteOpts:      delOpts,
		createdAt:       time.Now().UTC(),
	}
	o.setPendingTier0(op)
	return o.buildTier0PreviewView(
		op,
		fmt.Sprintf("Confirm Delete: %s/%s", ref.Resource, ref.FQN()),
		fmt.Sprintf("Context %s | DryRunPassed=true | Confirm %s", ctxName, op.id),
		fmt.Sprintf("Delete %s %s (gracePeriod=%s, propagation=%s).", gvr.String(), ref.FQN(), formatGraceOpt(cmd.gracePeriod), nonEmptyProp(cmd.propagation)),
	), nil
}

func (o *Orchestrator) handleDrain(ctx context.Context, act engine.Action, cmd parsedCommand, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	if err := o.requireMutationPolicy(ctxName, "tier0:drain"); err != nil {
		return nil, err
	}
	ref, _, err := o.resolveTarget(ctx, reader, act, cmd, "", "nodes", false)
	if err != nil {
		return nil, err
	}
	gvr := gvrOf(ref)
	if gvr != engine.GVRNodes {
		return nil, fmt.Errorf("drain is only supported on nodes (got %q)", gvr.Resource)
	}
	ref.Namespace = ""

	allowed, err := reader.CanI(ctx, "", engine.GVRNodes, ref.Name, "patch")
	if err != nil {
		return nil, fmt.Errorf("rbac CanI check failed: %s", o.scrubInline(err.Error()))
	}
	if !allowed {
		return nil, &policy.DeniedError{
			Context: ctxName,
			Mode:    o.policyFor(ctxName),
			Action:  "tier0:drain",
			Reason:  fmt.Sprintf("RBAC denied patch on node %s", ref.Name),
		}
	}

	nodeDoc, err := reader.Get(ctx, engine.GVRNodes, "", ref.Name)
	if err != nil {
		return nil, err
	}
	if nodeDoc == nil {
		return nil, fmt.Errorf("%w: node %s", engine.ErrNotFound, ref.Name)
	}

	pods, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{FieldSelector: "spec.nodeName=" + ref.Name})
	if err != nil {
		return nil, err
	}
	var (
		evictPods      []engine.ResourceDoc
		skipPods       []string
		daemonSetPods  []string
		emptyDirPods   []string
		standalonePods []string
	)
	for _, p := range pods {
		if podNodeName(p.Raw) != ref.Name {
			continue
		}
		fqn := p.Ref.FQN()
		if isMirrorPod(p) || isTerminalPod(p.Raw) {
			skipPods = append(skipPods, fqn)
			continue
		}
		if hasOwnerKind(p, "DaemonSet") {
			if !cmd.ignoreDaemonSets {
				daemonSetPods = append(daemonSetPods, fqn)
			} else {
				skipPods = append(skipPods, fqn)
			}
			continue
		}
		if podUsesEmptyDir(p.Raw) && !cmd.deleteEmptyDir && !cmd.force {
			emptyDirPods = append(emptyDirPods, fqn)
			continue
		}
		if len(p.OwnerRefs) == 0 && !cmd.force {
			standalonePods = append(standalonePods, fqn)
			continue
		}
		evictPods = append(evictPods, p)
	}
	sort.Strings(daemonSetPods)
	sort.Strings(emptyDirPods)
	sort.Strings(standalonePods)
	sort.Strings(skipPods)
	sortResourceDocs(evictPods)

	if len(daemonSetPods) > 0 {
		return nil, fmt.Errorf("cannot drain node %q: %d DaemonSet-managed pod(s) present (%s); re-run with --ignore-daemonsets",
			ref.Name, len(daemonSetPods), strings.Join(daemonSetPods, ", "))
	}
	if len(emptyDirPods) > 0 {
		return nil, fmt.Errorf("cannot drain node %q: %d pod(s) use local emptyDir storage (%s); re-run with --delete-emptydir-data",
			ref.Name, len(emptyDirPods), strings.Join(emptyDirPods, ", "))
	}
	if len(standalonePods) > 0 {
		return nil, fmt.Errorf("cannot drain node %q: %d unmanaged standalone pod(s) present (%s); re-run with --force",
			ref.Name, len(standalonePods), strings.Join(standalonePods, ", "))
	}

	cordonPatch := []byte(`{"spec":{"unschedulable":true}}`)
	preview, err := reader.DryRunPatch(ctx, engine.GVRNodes, "", ref.Name, cordonPatch, engine.PatchStrategicMerge)
	if err != nil {
		return nil, fmt.Errorf("dry-run cordon failed for node %s: %s", ref.Name, o.scrubInline(err.Error()))
	}

	var pdbWarnings []string
	hasBlocker := false
	if eval, ok := engine.AsPDBEvaluator(reader); ok {
		for _, p := range evictPods {
			w, blk := eval.EvaluatePDBBlockers(ctx, engine.GVRPods, p.Ref.Namespace, p.Ref.Name, "")
			if len(w) > 0 {
				pdbWarnings = append(pdbWarnings, w...)
			}
			if blk {
				hasBlocker = true
			}
		}
	}
	pdbWarnings = mergeScrubbedWarnings(o.deps.Scrubber, preview.PDBWarnings, pdbWarnings)
	preview.PDBWarnings = pdbWarnings

	timeout := cmd.drainTimeout
	if timeout <= 0 {
		timeout = defaultDrainTimeout
	}
	drainOpts := engine.DrainOptions{
		DryRun:             true,
		IgnoreDaemonSets:   cmd.ignoreDaemonSets,
		DeleteEmptyDirData: cmd.deleteEmptyDir,
		Force:              cmd.force,
		GracePeriodSeconds: cmd.gracePeriod,
		Timeout:            timeout,
	}

	evictNames := make([]string, 0, len(evictPods))
	for _, p := range evictPods {
		evictNames = append(evictNames, p.Ref.FQN())
	}
	plan := fmt.Sprintf("Drain plan for node %s:\n- Cordon node (spec.unschedulable=true)\n- Evict %d pod(s): %s\n- Skip %d pod(s): %s\n- Timeout: %s",
		ref.Name, len(evictNames), joinOrNone(evictNames), len(skipPods), joinOrNone(skipPods), timeout)

	op := &tier0PendingOp{
		id:              newTier0ConfirmID(),
		kind:            tier0OpDrain,
		action:          "tier0:drain",
		contextName:     ctxName,
		contextEpoch:    o.liveContextEpoch(),
		gvr:             engine.GVRNodes,
		target:          ref,
		resourceVersion: nodeDoc.Version,
		hasPDBBlocker:   hasBlocker,
		pdbWarnings:     pdbWarnings,
		preview:         preview,
		patch:           cordonPatch,
		patchType:       engine.PatchStrategicMerge,
		drainOpts:       drainOpts,
		drainEvictPods:  evictPods,
		drainSkipPods:   skipPods,
		createdAt:       time.Now().UTC(),
	}
	o.setPendingTier0(op)
	return o.buildTier0PreviewView(
		op,
		fmt.Sprintf("Confirm Drain Node: %s (%d pod(s))", ref.Name, len(evictPods)),
		fmt.Sprintf("Context %s | DryRunPassed=%v | Confirm %s", ctxName, preview.DryRunPassed, op.id),
		plan,
	), nil
}

func (o *Orchestrator) handleTrigger(ctx context.Context, act engine.Action, cmd parsedCommand, ns, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	if err := o.requireMutationPolicy(ctxName, "tier0:trigger"); err != nil {
		return nil, err
	}
	ref, _, err := o.resolveTarget(ctx, reader, act, cmd, ns, "cronjobs", true)
	if err != nil {
		return nil, err
	}
	gvr := gvrOf(ref)
	if gvr != engine.GVRCronJobs {
		return nil, fmt.Errorf("trigger is only supported on cronjobs (got %q)", gvr.Resource)
	}

	allowed, err := reader.CanI(ctx, ref.Namespace, engine.GVRJobs, "", "create")
	if err != nil {
		return nil, fmt.Errorf("rbac CanI check failed: %s", o.scrubInline(err.Error()))
	}
	if !allowed {
		return nil, &policy.DeniedError{
			Context: ctxName,
			Mode:    o.policyFor(ctxName),
			Action:  "tier0:trigger",
			Reason:  fmt.Sprintf("RBAC denied create on batch/v1/jobs in namespace %s", ref.Namespace),
		}
	}

	cjDoc, err := reader.Get(ctx, engine.GVRCronJobs, ref.Namespace, ref.Name)
	if err != nil {
		return nil, err
	}
	if cjDoc == nil {
		return nil, fmt.Errorf("%w: cronjob %s", engine.ErrNotFound, ref.FQN())
	}

	jobName := synthesizeManualJobName(ref.Name)
	jobObj, err := buildJobFromCronJob(cjDoc, ref.Namespace, jobName)
	if err != nil {
		return nil, err
	}
	if mut, ok := engine.AsClusterMutator(reader); ok {
		if _, cErr := mut.Create(ctx, engine.GVRJobs, ref.Namespace, jobObj, true); cErr != nil {
			return nil, fmt.Errorf("server-side dry-run job create failed: %s", o.scrubInline(cErr.Error()))
		}
	}

	jobRef := engine.ResourceRef{
		Group:     "batch",
		Version:   "v1",
		Resource:  "jobs",
		Namespace: ref.Namespace,
		Name:      jobName,
	}
	projectedJob := o.deps.Scrubber.Project(engine.ResourceDoc{
		APIVersion: "batch/v1",
		Kind:       "Job",
		Ref:        jobRef,
		Raw:        jobObj,
	})
	postYAMLBytes, _ := yaml.Marshal(projectedJob)
	postYAML := strings.TrimSpace(string(postYAMLBytes))

	preview := &engine.PatchPreview{
		Target:          jobRef,
		PostApplyYAML:   postYAML,
		UnifiedDiff:     fmt.Sprintf("--- /dev/null\n+++ batch/v1/jobs %s\n+%s", jobRef.FQN(), strings.ReplaceAll(postYAML, "\n", "\n+")),
		ResourceVersion: cjDoc.Version,
		DryRunPassed:    true,
	}

	op := &tier0PendingOp{
		id:              newTier0ConfirmID(),
		kind:            tier0OpTrigger,
		action:          "tier0:trigger",
		contextName:     ctxName,
		contextEpoch:    o.liveContextEpoch(),
		gvr:             engine.GVRJobs,
		target:          jobRef,
		resourceVersion: cjDoc.Version,
		preview:         preview,
		triggerJobObj:   jobObj,
		createdAt:       time.Now().UTC(),
	}
	o.setPendingTier0(op)
	return o.buildTier0PreviewView(
		op,
		fmt.Sprintf("Confirm CronJob Trigger: %s -> %s", ref.FQN(), jobName),
		fmt.Sprintf("Context %s | DryRunPassed=true | Confirm %s", ctxName, op.id),
		fmt.Sprintf("Create manual Job %s from CronJob %s.", jobRef.FQN(), ref.FQN()),
	), nil
}

func (o *Orchestrator) confirmTier0Pending(ctx context.Context, act engine.Action) (*engine.ViewSpec, error) {
	id := strings.TrimSpace(act.Confirm.ConfirmationID)
	liveCtx := o.liveContext()
	liveEpoch := o.liveContextEpoch()

	o.mu.Lock()
	pending := o.pendingTier0
	if pending == nil {
		o.mu.Unlock()
		return nil, fmt.Errorf("tier-0 confirmation %q is no longer active (invalidated, expired, or already consumed)", id)
	}
	if pending.id != id {
		o.mu.Unlock()
		return nil, fmt.Errorf("tier-0 confirmation %q does not match active pending confirmation", id)
	}
	if pending.contextName != liveCtx || pending.contextEpoch != liveEpoch {
		o.pendingTier0 = nil
		o.mu.Unlock()
		o.recordTier0Decision(pending, "invalidated", "context-switched")
		return nil, fmt.Errorf("tier-0 confirmation %q invalidated: active context changed from %q to %q", id, pending.contextName, liveCtx)
	}
	if !act.Confirm.Approved {
		o.pendingTier0 = nil
		o.mu.Unlock()
		reason := strings.TrimSpace(act.Confirm.Reason)
		if reason == "" {
			reason = "user-rejected"
		}
		o.recordTier0Decision(pending, "rejected", reason)
		targetCopy := pending.target
		view := &engine.ViewSpec{
			Kind:           engine.ViewDiffConfirmation,
			SubMode:        engine.ViewSubModeDiffConfirm,
			Target:         &targetCopy,
			Scope:          strings.TrimSpace(pending.target.Namespace),
			Title:          fmt.Sprintf("Cancelled: %s %s", pending.action, pending.target.FQN()),
			Subtitle:       fmt.Sprintf("Context %s | Rejected by operator", liveCtx),
			Tier:           engine.TierLocalFast,
			RouterMode:     tier0Mode,
			ConfirmOutcome: "rejected",
			Narrative:      fmt.Sprintf("Rejected %s on %s.", pending.action, pending.target.FQN()),
		}
		o.syncWorkspaceView(view)
		return view, nil
	}

	if err := o.requireMutationPolicy(liveCtx, pending.action); err != nil {
		o.pendingTier0 = nil
		o.mu.Unlock()
		o.recordTier0Decision(pending, "invalidated", err.Error())
		return nil, err
	}

	if pending.hasPDBBlocker && !act.Confirm.Force {
		o.mu.Unlock()
		return nil, fmt.Errorf("PDB disruption blocker prevents %s on %s (%s); re-confirm with --force to override",
			pending.action, pending.target.FQN(), strings.Join(pending.pdbWarnings, "; "))
	}

	// Atomically consume single-use confirmation and mark confirmation in-flight.
	o.pendingTier0 = nil
	o.confirmInFlight++
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		o.confirmInFlight--
		o.mu.Unlock()
	}()

	ctxName, reader, err := o.active()
	if err != nil {
		return nil, err
	}
	if ctxName != pending.contextName {
		o.recordTier0Decision(pending, "invalidated", "context-switched")
		return nil, fmt.Errorf("tier-0 confirmation %q invalidated: context changed to %q", id, ctxName)
	}

	switch pending.kind {
	case tier0OpPatch:
		doc, rec, err := o.deps.PolicyGate.ApplyApprovedPatch(
			ctx, reader, ctxName, pending.gvr, pending.target.Namespace, pending.target.Name,
			pending.patch, pending.patchType, pending.preview, tier0Mode,
		)
		if err != nil {
			return nil, err
		}
		var rollout *engine.RolloutStatus
		if rw, ok := engine.AsRolloutWatcher(reader); ok && isRolloutWorkload(pending.gvr) {
			var minGen int64
			if doc != nil {
				minGen = docGeneration(doc.Raw)
			}
			rollout = rw.WatchRollout(ctx, pending.gvr, pending.target.Namespace, pending.target.Name, minGen, nil)
		}
		targetCopy := pending.target
		view := &engine.ViewSpec{
			Kind:             engine.ViewDiffConfirmation,
			SubMode:          engine.ViewSubModeDiffConfirm,
			Target:           &targetCopy,
			Scope:            strings.TrimSpace(pending.target.Namespace),
			Title:            fmt.Sprintf("Applied: %s %s", pending.action, pending.target.FQN()),
			Subtitle:         fmt.Sprintf("Context %s | Audit %s", ctxName, rec.ID),
			Tier:             engine.TierLocalFast,
			RouterMode:       tier0Mode,
			DiffPreview:      pending.preview,
			Rollout:          rollout,
			AuditID:          rec.ID,
			ConfirmOutcome:   "applied",
			Narrative:        fmt.Sprintf("Applied %s on %s (audit=%s).", pending.action, pending.target.FQN(), rec.ID),
			AutoSwitchCanvas: true,
		}
		o.updateWorkspace(view, &targetCopy)
		return view, nil

	case tier0OpDelete:
		mut, ok := engine.AsClusterMutator(reader)
		if !ok {
			return nil, errors.New("active cluster reader does not support delete mutations")
		}
		opts := pending.deleteOpts
		opts.DryRun = false
		rec, err := o.deps.PolicyGate.ExecuteTier0Operation(ctx, reader, ctxName, pending.action, pending.gvr, pending.target.Namespace, pending.target.Name, "delete", func(execCtx context.Context) error {
			return mut.Delete(execCtx, pending.gvr, pending.target.Namespace, pending.target.Name, opts)
		})
		if err != nil {
			return nil, err
		}
		targetCopy := pending.target
		view := &engine.ViewSpec{
			Kind:             engine.ViewDiffConfirmation,
			SubMode:          engine.ViewSubModeDiffConfirm,
			Target:           &targetCopy,
			Scope:            strings.TrimSpace(pending.target.Namespace),
			Title:            fmt.Sprintf("Deleted: %s/%s", pending.target.Resource, pending.target.FQN()),
			Subtitle:         fmt.Sprintf("Context %s | Audit %s", ctxName, rec.ID),
			Tier:             engine.TierLocalFast,
			RouterMode:       tier0Mode,
			AuditID:          rec.ID,
			ConfirmOutcome:   "applied",
			Narrative:        fmt.Sprintf("Deleted %s %s (audit=%s).", pending.gvr.String(), pending.target.FQN(), rec.ID),
			AutoSwitchCanvas: true,
		}
		o.updateWorkspace(view, &targetCopy)
		return view, nil

	case tier0OpTrigger:
		mut, ok := engine.AsClusterMutator(reader)
		if !ok {
			return nil, errors.New("active cluster reader does not support job creation")
		}
		rec, err := o.deps.PolicyGate.ExecuteTier0Operation(ctx, reader, ctxName, pending.action, engine.GVRJobs, pending.target.Namespace, pending.target.Name, "create", func(execCtx context.Context) error {
			_, cErr := mut.Create(execCtx, engine.GVRJobs, pending.target.Namespace, pending.triggerJobObj, false)
			return cErr
		})
		if err != nil {
			return nil, err
		}
		targetCopy := pending.target
		view := &engine.ViewSpec{
			Kind:             engine.ViewDiffConfirmation,
			SubMode:          engine.ViewSubModeDiffConfirm,
			Target:           &targetCopy,
			Scope:            strings.TrimSpace(pending.target.Namespace),
			Title:            fmt.Sprintf("Triggered Job: %s", pending.target.FQN()),
			Subtitle:         fmt.Sprintf("Context %s | Audit %s", ctxName, rec.ID),
			Tier:             engine.TierLocalFast,
			RouterMode:       tier0Mode,
			AuditID:          rec.ID,
			ConfirmOutcome:   "applied",
			Narrative:        fmt.Sprintf("Created manual Job %s (audit=%s).", pending.target.FQN(), rec.ID),
			AutoSwitchCanvas: true,
		}
		o.updateWorkspace(view, &targetCopy)
		return view, nil

	case tier0OpDrain:
		mut, ok := engine.AsClusterMutator(reader)
		if !ok {
			return nil, errors.New("active cluster reader does not support node drain evictions")
		}
		result := engine.DrainResult{
			Node:        pending.target.Name,
			SkippedPods: append([]string(nil), pending.drainSkipPods...),
			DryRun:      false,
		}
		var warnings []string
		rec, err := o.deps.PolicyGate.ExecuteTier0Operation(ctx, reader, ctxName, pending.action, engine.GVRNodes, "", pending.target.Name, "patch", func(execCtx context.Context) error {
			if _, pErr := reader.ApplyPatch(execCtx, engine.GVRNodes, "", pending.target.Name, pending.patch, engine.PatchStrategicMerge); pErr != nil {
				return fmt.Errorf("cordon node %s failed: %w", pending.target.Name, pErr)
			}
			result.Cordoned = true

			timeout := pending.drainOpts.Timeout
			if timeout <= 0 {
				timeout = defaultDrainTimeout
			}
			drainCtx, cancel := context.WithTimeout(execCtx, timeout)
			defer cancel()

			for _, pod := range pending.drainEvictPods {
				fqn := pod.Ref.FQN()
				evicted, evictErr := evictPodWithRetry(drainCtx, mut, pod.Ref.Namespace, pod.Ref.Name, pending.drainOpts.GracePeriodSeconds)
				if evicted {
					result.EvictedPods = append(result.EvictedPods, fqn)
					continue
				}
				result.BlockedPods = append(result.BlockedPods, fqn)
				if evictErr != nil {
					warnings = append(warnings, fmt.Sprintf("pod %s eviction blocked: %s", fqn, o.scrubInline(evictErr.Error())))
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		outcome := "applied"
		title := fmt.Sprintf("Drained Node: %s", result.Node)
		if len(result.BlockedPods) > 0 {
			outcome = "partial"
			title = fmt.Sprintf("Node Drain Partial (Cordoned): %s", result.Node)
		}
		narrative := fmt.Sprintf(
			"Drain %s complete (cordoned=%v, audit=%s):\n- Evicted (%d): %s\n- Skipped (%d): %s\n- Blocked (%d): %s",
			result.Node, result.Cordoned, rec.ID,
			len(result.EvictedPods), joinOrNone(result.EvictedPods),
			len(result.SkippedPods), joinOrNone(result.SkippedPods),
			len(result.BlockedPods), joinOrNone(result.BlockedPods),
		)
		targetCopy := pending.target
		view := &engine.ViewSpec{
			Kind:             engine.ViewDiffConfirmation,
			SubMode:          engine.ViewSubModeDiffConfirm,
			Target:           &targetCopy,
			Title:            title,
			Subtitle:         fmt.Sprintf("Context %s | Cordoned=%v | Evicted=%d Blocked=%d | Audit %s", ctxName, result.Cordoned, len(result.EvictedPods), len(result.BlockedPods), rec.ID),
			Tier:             engine.TierLocalFast,
			RouterMode:       tier0Mode,
			AuditID:          rec.ID,
			ConfirmOutcome:   outcome,
			Narrative:        narrative,
			Warnings:         mergeScrubbedWarnings(o.deps.Scrubber, warnings),
			AutoSwitchCanvas: true,
		}
		o.updateWorkspace(view, &targetCopy)
		return view, nil

	default:
		return nil, fmt.Errorf("unsupported tier-0 operation kind %q", pending.kind)
	}
}

func evictPodWithRetry(ctx context.Context, mut engine.ClusterMutator, ns, pod string, grace *int64) (bool, error) {
	backoff := 25 * time.Millisecond
	var lastErr error
	for {
		err := mut.EvictPod(ctx, ns, pod, grace, false)
		if err == nil {
			return true, nil
		}
		lastErr = err
		if !isRetryableEvictionErr(err) {
			return false, err
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false, lastErr
		case <-timer.C:
		}
		if backoff < 150*time.Millisecond {
			backoff *= 2
		}
	}
}

func isRetryableEvictionErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "429") ||
		strings.Contains(msg, "toomanyrequests") ||
		strings.Contains(msg, "too many requests") ||
		strings.Contains(msg, "disruption budget")
}

func synthesizeManualJobName(cronJobName string) string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	suffix := "-manual-" + hex.EncodeToString(b[:])
	base := strings.ToLower(strings.TrimSpace(cronJobName))
	maxBase := 63 - len(suffix)
	if len(base) > maxBase {
		base = strings.TrimRight(base[:maxBase], "-")
	}
	if base == "" {
		base = "job"
	}
	return base + suffix
}

func buildJobFromCronJob(cj *engine.ResourceDoc, ns, jobName string) (map[string]any, error) {
	spec, _ := cj.Raw["spec"].(map[string]any)
	jobTmpl, _ := spec["jobTemplate"].(map[string]any)
	if jobTmpl == nil {
		return nil, fmt.Errorf("cronjob %s has no spec.jobTemplate", cj.Ref.FQN())
	}
	tmplSpec, _ := jobTmpl["spec"].(map[string]any)
	if tmplSpec == nil {
		return nil, fmt.Errorf("cronjob %s has no spec.jobTemplate.spec", cj.Ref.FQN())
	}
	labels := map[string]any{}
	annotations := map[string]any{
		"cronjob.kubernetes.io/instantiate": "manual",
	}
	if tmplMeta, ok := jobTmpl["metadata"].(map[string]any); ok {
		if m, ok := tmplMeta["labels"].(map[string]any); ok {
			for k, v := range m {
				labels[k] = v
			}
		}
		if m, ok := tmplMeta["annotations"].(map[string]any); ok {
			for k, v := range m {
				annotations[k] = v
			}
		}
	}
	meta := map[string]any{
		"name":        jobName,
		"namespace":   ns,
		"annotations": annotations,
	}
	if len(labels) > 0 {
		meta["labels"] = labels
	}
	if strings.TrimSpace(cj.UID) != "" {
		meta["ownerReferences"] = []any{
			map[string]any{
				"apiVersion":         "batch/v1",
				"kind":               "CronJob",
				"name":               cj.Ref.Name,
				"uid":                cj.UID,
				"controller":         true,
				"blockOwnerDeletion": true,
			},
		}
	}
	return map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata":   meta,
		"spec":       deepCloneMap(tmplSpec),
	}, nil
}

func deepCloneMap(in map[string]any) map[string]any {
	raw, err := json.Marshal(in)
	if err != nil {
		out := make(map[string]any, len(in))
		for k, v := range in {
			out[k] = v
		}
		return out
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return in
	}
	return out
}

func podNodeName(raw map[string]any) string {
	spec, _ := raw["spec"].(map[string]any)
	if spec == nil {
		return ""
	}
	s, _ := spec["nodeName"].(string)
	return strings.TrimSpace(s)
}

func isMirrorPod(doc engine.ResourceDoc) bool {
	if doc.Annotations["kubernetes.io/config.mirror"] != "" {
		return true
	}
	meta, _ := doc.Raw["metadata"].(map[string]any)
	ann, _ := meta["annotations"].(map[string]any)
	return strings.TrimSpace(stringField(ann, "kubernetes.io/config.mirror")) != ""
}

func isTerminalPod(raw map[string]any) bool {
	status, _ := raw["status"].(map[string]any)
	phase := strings.TrimSpace(stringField(status, "phase"))
	return phase == "Succeeded" || phase == "Failed"
}

func hasOwnerKind(doc engine.ResourceDoc, kind string) bool {
	for _, ref := range doc.OwnerRefs {
		if strings.EqualFold(strings.TrimSpace(ref.Kind), kind) {
			return true
		}
	}
	return false
}

func podUsesEmptyDir(raw map[string]any) bool {
	spec, _ := raw["spec"].(map[string]any)
	vols, _ := spec["volumes"].([]any)
	for _, item := range vols {
		vm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if _, has := vm["emptyDir"]; has && vm["emptyDir"] != nil {
			return true
		}
	}
	return false
}

func isRolloutWorkload(gvr engine.GVR) bool {
	return gvr == engine.GVRDeployments || gvr == engine.GVRStatefulSets || gvr == engine.GVRDaemonSets
}

func docGeneration(raw map[string]any) int64 {
	meta, _ := raw["metadata"].(map[string]any)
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

func formatGraceOpt(grace *int64) string {
	if grace == nil {
		return "default"
	}
	return fmt.Sprintf("%ds", *grace)
}

func nonEmptyProp(prop string) string {
	if strings.TrimSpace(prop) == "" {
		return "Background"
	}
	return prop
}

func joinOrNone(items []string) string {
	if len(items) == 0 {
		return "none"
	}
	return strings.Join(items, ", ")
}
