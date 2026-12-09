package policy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// DeniedError signals that a mutating operation was blocked by PolicyGate.
type DeniedError struct {
	Context string
	Mode    engine.PolicyMode
	Action  string
	Reason  string
}

func (e *DeniedError) Error() string {
	return fmt.Sprintf("policy denied %q on context %q (mode=%s): %s", e.Action, e.Context, e.Mode, e.Reason)
}

// Gate enforces observe/propose/auto-safe policy modes and writes audit records.
type Gate struct {
	mu       sync.RWMutex
	cfg      config.PolicyConfig
	readOnly bool
	store    *AuditStore
	scrubber *redact.Scrubber
}

// NewGate constructs a PolicyGate. When readOnly is true, EffectiveMode is always PolicyObserve.
func NewGate(cfg config.PolicyConfig, readOnly bool, store *AuditStore) *Gate {
	if !cfg.DefaultMode.Valid() {
		cfg.DefaultMode = engine.PolicyObserve
	}
	overrides := make(map[string]engine.PolicyMode, len(cfg.ContextOverrides))
	for k, v := range cfg.ContextOverrides {
		if trimmed := strings.TrimSpace(k); trimmed != "" {
			overrides[trimmed] = v
		}
	}
	cfg.ContextOverrides = overrides
	return &Gate{
		cfg:      cfg,
		readOnly: readOnly,
		store:    store,
		scrubber: redact.DefaultScrubber(),
	}
}

// WithScrubber attaches s to the Gate (defaulting nil to redact.DefaultScrubber()) and returns g.
func (g *Gate) WithScrubber(s *redact.Scrubber) *Gate {
	if s == nil {
		s = redact.DefaultScrubber()
	}
	g.mu.Lock()
	g.scrubber = s
	g.mu.Unlock()
	return g
}

// Scrubber returns the active redaction Scrubber attached to the Gate.
func (g *Gate) Scrubber() *redact.Scrubber {
	return g.activeScrubber()
}

// ReadOnly reports whether the Gate was constructed with --readonly enforcement.
func (g *Gate) ReadOnly() bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.readOnly
}

func (g *Gate) activeScrubber() *redact.Scrubber {
	g.mu.RLock()
	s := g.scrubber
	g.mu.RUnlock()
	if s == nil {
		return redact.DefaultScrubber()
	}
	return s
}

func scrubPolicyError(err error, scrubber *redact.Scrubber) error {
	if err == nil {
		return nil
	}
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	var denied *DeniedError
	if errors.As(err, &denied) {
		cp := *denied
		cp.Reason = scrubber.ScrubText(cp.Reason)
		return &cp
	}
	msg := scrubber.ScrubText(err.Error())
	switch {
	case errors.Is(err, engine.ErrConflict):
		return fmt.Errorf("%w: %s", engine.ErrConflict, msg)
	case errors.Is(err, engine.ErrForbidden):
		return fmt.Errorf("%w: %s", engine.ErrForbidden, msg)
	case errors.Is(err, engine.ErrNotFound):
		return fmt.Errorf("%w: %s", engine.ErrNotFound, msg)
	default:
		return errors.New(msg)
	}
}

func validateIncomingPatch(gvr engine.GVR, ns, name string, patch []byte, patchType engine.PatchType, scrubber *redact.Scrubber, forbidRV bool) error {
	if patchType == engine.PatchJSON {
		ops, err := decodeJSONPatchOps(patch)
		if err != nil {
			return err
		}
		if len(ops) == 0 {
			return errors.New("JSON patch array must contain at least one operation")
		}
		for _, op := range ops {
			opName, _ := op["op"].(string)
			pathStr, _ := op["path"].(string)
			switch opName {
			case "add", "remove", "replace", "test":
			default:
				return fmt.Errorf("unsupported JSON patch op %q (allowed: add, remove, replace, test)", opName)
			}
			if !strings.HasPrefix(pathStr, "/") {
				return fmt.Errorf("JSON patch path %q must start with '/'", pathStr)
			}
			lowPath := strings.ToLower(pathStr)
			switch {
			case lowPath == "/metadata/uid" || strings.HasPrefix(lowPath, "/metadata/uid/"):
				return errors.New("patch must not modify metadata.uid")
			case lowPath == "/metadata/name" || strings.HasPrefix(lowPath, "/metadata/name/"):
				return errors.New("patch must not modify metadata.name")
			case lowPath == "/metadata/namespace" || strings.HasPrefix(lowPath, "/metadata/namespace/"):
				return errors.New("patch must not modify metadata.namespace")
			case lowPath == "/metadata/resourceversion" || strings.HasPrefix(lowPath, "/metadata/resourceversion/"):
				if forbidRV || opName != "test" {
					return errors.New("patch must not mutate metadata.resourceVersion")
				}
			}
		}
		if JSONContainsRedacted(patch) {
			return errors.New("patch must not contain <REDACTED> placeholders")
		}
		hasSecret, err := PatchHasStructuralSecret(gvr, patch, scrubber)
		if err != nil {
			return err
		}
		if hasSecret {
			return errors.New("patch contains unredacted secret data")
		}
		return nil
	}

	obj, err := decodeJSONObject(patch)
	if err != nil {
		return err
	}
	if rawMeta, exists := obj["metadata"]; exists {
		meta, ok := rawMeta.(map[string]any)
		if !ok {
			return errors.New("patch metadata must be a JSON object")
		}
		if _, hasUID := meta["uid"]; hasUID {
			return errors.New("patch must not set metadata.uid")
		}
		if forbidRV {
			if _, hasRV := meta["resourceVersion"]; hasRV {
				return errors.New("patch must not set metadata.resourceVersion")
			}
		}
		if rawNS, hasNS := meta["namespace"]; hasNS {
			metaNS, ok := rawNS.(string)
			if !ok || strings.TrimSpace(metaNS) != strings.TrimSpace(ns) {
				return errors.New("patch metadata.namespace does not match target namespace")
			}
		}
		if rawName, hasName := meta["name"]; hasName {
			metaName, ok := rawName.(string)
			if !ok || strings.TrimSpace(metaName) != strings.TrimSpace(name) {
				return errors.New("patch metadata.name does not match target name")
			}
		}
	}
	if JSONContainsRedacted(patch) {
		return errors.New("patch must not contain <REDACTED> placeholders")
	}
	hasSecret, err := PatchHasStructuralSecret(gvr, patch, scrubber)
	if err != nil {
		return err
	}
	if hasSecret {
		return errors.New("patch contains unredacted secret data")
	}
	return nil
}

func scrubPreviewForAudit(gvr engine.GVR, preview *engine.PatchPreview, scrubber *redact.Scrubber) *engine.PatchPreview {
	if preview == nil {
		return nil
	}
	cp := *preview
	if strings.TrimSpace(cp.PreApplyYAML) != "" {
		if clean, err := SanitizeYAMLForAudit(gvr, cp.PreApplyYAML, scrubber); err == nil {
			cp.PreApplyYAML = clean
		} else {
			cp.PreApplyYAML = scrubber.ScrubText(scrubber.ScrubInlineKV(cp.PreApplyYAML))
		}
	}
	if strings.TrimSpace(cp.PostApplyYAML) != "" {
		if clean, err := SanitizeYAMLForAudit(gvr, cp.PostApplyYAML, scrubber); err == nil {
			cp.PostApplyYAML = clean
		} else {
			cp.PostApplyYAML = scrubber.ScrubText(scrubber.ScrubInlineKV(cp.PostApplyYAML))
		}
	}
	if strings.TrimSpace(cp.AppliedPatch) != "" {
		cp.AppliedPatch = ScrubPatchForAudit(gvr, []byte(cp.AppliedPatch), scrubber)
	}
	if cp.PreApplyYAML != "" && cp.PostApplyYAML != "" {
		cp.UnifiedDiff = BuildUnifiedDiff(cp.PreApplyYAML, cp.PostApplyYAML, scrubber)
	} else if cp.UnifiedDiff != "" {
		cp.UnifiedDiff = scrubUnifiedDiff(cp.UnifiedDiff, scrubber)
	}
	if len(cp.PDBWarnings) > 0 {
		out := make([]string, len(cp.PDBWarnings))
		for i, w := range cp.PDBWarnings {
			out[i] = scrubber.ScrubText(scrubber.ScrubInlineKV(w))
		}
		cp.PDBWarnings = out
	}
	return &cp
}

// Store returns the backing AuditStore.
func (g *Gate) Store() *AuditStore {
	return g.store
}

// EffectiveMode returns the active PolicyMode for clusterContext, forcing PolicyObserve under --readonly.
func (g *Gate) EffectiveMode(clusterContext string) engine.PolicyMode {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.readOnly {
		return engine.PolicyObserve
	}
	mode := g.cfg.ModeForContext(strings.TrimSpace(clusterContext))
	if !mode.Valid() {
		return engine.PolicyObserve
	}
	return mode
}

// SetContextMode updates the in-memory session PolicyMode override for clusterContext.
// Under --readonly, any attempt to elevate above PolicyObserve fails closed with *DeniedError.
func (g *Gate) SetContextMode(clusterContext string, mode engine.PolicyMode) error {
	ctxName := strings.TrimSpace(clusterContext)
	if ctxName == "" {
		return errors.New("policy mode update requires a non-empty cluster context")
	}
	if !mode.Valid() {
		return fmt.Errorf("invalid policy mode %q (expected observe, propose, or auto-safe)", mode)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.readOnly && mode != engine.PolicyObserve {
		return &DeniedError{
			Context: ctxName,
			Mode:    engine.PolicyObserve,
			Action:  "set-policy-mode",
			Reason:  "--readonly flag enforces read-only observe mode",
		}
	}
	if g.cfg.ContextOverrides == nil {
		g.cfg.ContextOverrides = make(map[string]engine.PolicyMode)
	}
	g.cfg.ContextOverrides[ctxName] = mode
	return nil
}

// CheckMutation rejects writes whenever EffectiveMode is PolicyObserve.
func (g *Gate) CheckMutation(clusterContext, action string) error {
	mode := g.EffectiveMode(clusterContext)
	if mode == engine.PolicyObserve {
		reason := "context is in read-only observe mode"
		if g.readOnly {
			reason = "--readonly flag enforces read-only observe mode"
		}
		return &DeniedError{
			Context: clusterContext,
			Mode:    mode,
			Action:  action,
			Reason:  reason,
		}
	}
	return nil
}

// ProposePatch validates policy & RBAC CanI, runs Server-Side DryRunAll preview, and appends a proposed audit record.
func (g *Gate) ProposePatch(
	ctx context.Context,
	reader engine.ClusterReader,
	clusterContext string,
	gvr engine.GVR,
	ns, name string,
	patch []byte,
	patchType engine.PatchType,
	model string,
) (*engine.PatchPreview, *AuditRecord, error) {
	scrubber := g.activeScrubber()
	if IsSecretGVR(gvr) {
		return nil, nil, &DeniedError{
			Context: clusterContext,
			Mode:    g.EffectiveMode(clusterContext),
			Action:  "patch",
			Reason:  "direct mutations to v1/secrets are blocked",
		}
	}
	if err := g.CheckMutation(clusterContext, "patch"); err != nil {
		return nil, nil, err
	}
	if err := validateIncomingPatch(gvr, ns, name, patch, patchType, scrubber, true); err != nil {
		return nil, nil, scrubPolicyError(err, scrubber)
	}
	if reader == nil {
		return nil, nil, errors.New("cluster reader is nil")
	}
	allowed, err := reader.CanI(ctx, ns, gvr, name, "patch")
	if err != nil {
		return nil, nil, scrubPolicyError(fmt.Errorf("rbac CanI check failed: %w", err), scrubber)
	}
	if !allowed {
		return nil, nil, &DeniedError{
			Context: clusterContext,
			Mode:    g.EffectiveMode(clusterContext),
			Action:  "patch",
			Reason:  fmt.Sprintf("RBAC denied patch on %s %s/%s", gvr.String(), ns, name),
		}
	}

	preview, err := reader.DryRunPatch(ctx, gvr, ns, name, patch, patchType)
	if err != nil {
		return nil, nil, scrubPolicyError(fmt.Errorf("server-side dry-run failed: %w", err), scrubber)
	}
	preview = scrubPreviewForAudit(gvr, preview, scrubber)

	rec := AuditRecord{
		APIVersion:      AuditAPIVersion,
		ID:              newAuditID(),
		Timestamp:       time.Now().UTC(),
		Context:         clusterContext,
		PolicyMode:      g.EffectiveMode(clusterContext),
		Action:          "patch",
		Target:          preview.Target,
		PatchType:       patchType,
		AppliedPatch:    ScrubPatchForAudit(gvr, patch, scrubber),
		PreApplyYAML:    preview.PreApplyYAML,
		ResourceVersion: preview.ResourceVersion,
		Model:           model,
		Decision:        "proposed",
		Approved:        false,
		DryRunPassed:    preview.DryRunPassed,
	}
	if err := g.store.Append(rec); err != nil {
		return nil, nil, err
	}
	return preview, &rec, nil
}

// ApplyApprovedPatch executes an explicitly approved patch and logs rollback metadata to audit.jsonl.
func (g *Gate) ApplyApprovedPatch(
	ctx context.Context,
	reader engine.ClusterReader,
	clusterContext string,
	gvr engine.GVR,
	ns, name string,
	patch []byte,
	patchType engine.PatchType,
	preview *engine.PatchPreview,
	model string,
) (*engine.ResourceDoc, *AuditRecord, error) {
	scrubber := g.activeScrubber()
	if IsSecretGVR(gvr) {
		return nil, nil, &DeniedError{
			Context: clusterContext,
			Mode:    g.EffectiveMode(clusterContext),
			Action:  "apply-patch",
			Reason:  "direct mutations to v1/secrets are blocked",
		}
	}
	if err := g.CheckMutation(clusterContext, "apply-patch"); err != nil {
		return nil, nil, err
	}
	if err := validateIncomingPatch(gvr, ns, name, patch, patchType, scrubber, false); err != nil {
		return nil, nil, scrubPolicyError(err, scrubber)
	}
	if reader == nil {
		return nil, nil, errors.New("cluster reader is nil")
	}

	preYAML := ""
	rv := ""
	dryPassed := false
	if preview != nil {
		if strings.TrimSpace(preview.PreApplyYAML) != "" {
			sanitizedPre, err := SanitizeYAMLForAudit(gvr, preview.PreApplyYAML, scrubber)
			if err != nil {
				return nil, nil, scrubPolicyError(fmt.Errorf("sanitize preApplyYAML before apply: %w", err), scrubber)
			}
			preYAML = sanitizedPre
		}
		if preview.ResourceVersion != "" {
			rv = preview.ResourceVersion
		}
		dryPassed = preview.DryRunPassed
	}

	doc, err := reader.ApplyPatch(ctx, gvr, ns, name, patch, patchType)
	if err != nil {
		return nil, nil, scrubPolicyError(fmt.Errorf("apply patch failed: %w", err), scrubber)
	}
	if rv == "" && doc != nil {
		rv = doc.Version
	}

	rec := AuditRecord{
		APIVersion:      AuditAPIVersion,
		ID:              newAuditID(),
		Timestamp:       time.Now().UTC(),
		Context:         clusterContext,
		PolicyMode:      g.EffectiveMode(clusterContext),
		Action:          "patch",
		Target:          engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
		PatchType:       patchType,
		AppliedPatch:    ScrubPatchForAudit(gvr, patch, scrubber),
		PreApplyYAML:    preYAML,
		ResourceVersion: rv,
		Model:           model,
		Decision:        "applied",
		Approved:        true,
		DryRunPassed:    dryPassed,
	}
	if err := g.store.Append(rec); err != nil {
		return nil, nil, err
	}
	return doc, &rec, nil
}

// RecordDecision appends a scrubbed non-approved HITL audit decision ("rejected", "invalidated", or "denied").
func (g *Gate) RecordDecision(
	clusterContext string,
	gvr engine.GVR,
	ns, name string,
	patch []byte,
	patchType engine.PatchType,
	rv, model, decision, reason string,
) (*AuditRecord, error) {
	switch decision {
	case "rejected", "invalidated", "denied":
	default:
		return nil, fmt.Errorf("unsupported audit decision %q", decision)
	}
	scrubber := g.activeScrubber()
	appliedPatch := ""
	if len(bytes.TrimSpace(patch)) > 0 {
		appliedPatch = ScrubPatchForAudit(gvr, patch, scrubber)
	}
	cleanReason := scrubber.ScrubText(scrubber.ScrubInlineKV(reason))
	rec := AuditRecord{
		APIVersion:      AuditAPIVersion,
		ID:              newAuditID(),
		Timestamp:       time.Now().UTC(),
		Context:         clusterContext,
		PolicyMode:      g.EffectiveMode(clusterContext),
		Action:          "patch",
		Target:          engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
		PatchType:       patchType,
		AppliedPatch:    appliedPatch,
		ResourceVersion: strings.TrimSpace(rv),
		Model:           model,
		Decision:        decision,
		Approved:        false,
		DryRunPassed:    false,
		Error:           cleanReason,
	}
	if err := g.store.Append(rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// RecordActionDecision appends a scrubbed non-patch HITL or policy audit decision
// ("proposed", "applied", "rejected", "denied", "invalidated", or "error") for local CLI
// commands ("local-exec:<binary>") and managed MCP calls ("mcp-call:<server>/<tool>").
// PreApplyYAML is intentionally omitted so :audit displays the record with Rollbackable=false
// (Reason="no-snapshot" for applied records) and UndoForContext refuses rollback.
func (g *Gate) RecordActionDecision(
	clusterContext, action string,
	target engine.ResourceRef,
	detail, modelName, decision, reason string,
) (*AuditRecord, error) {
	act := strings.TrimSpace(action)
	if act == "" {
		return nil, errors.New("action decision action must not be empty")
	}
	switch decision {
	case "proposed", "applied", "rejected", "denied", "invalidated", "error":
	default:
		return nil, fmt.Errorf("unsupported action audit decision %q", decision)
	}
	scrubber := g.activeScrubber()
	scrub := func(s string) string {
		s = strings.TrimSpace(redact.StripANSI(s))
		if s == "" {
			return ""
		}
		return scrubber.ScrubText(scrubber.ScrubInlineKV(s))
	}
	cleanDetail := scrub(detail)
	if len(cleanDetail) > 4096 {
		cleanDetail = cleanDetail[:4096] + "...(truncated)"
	}
	cleanReason := scrub(reason)
	cleanTarget := target
	cleanTarget.Namespace = scrub(cleanTarget.Namespace)
	cleanTarget.Name = scrub(cleanTarget.Name)
	rec := AuditRecord{
		APIVersion:   AuditAPIVersion,
		ID:           newAuditID(),
		Timestamp:    time.Now().UTC(),
		Context:      strings.TrimSpace(clusterContext),
		PolicyMode:   g.EffectiveMode(clusterContext),
		Action:       scrub(act),
		Target:       cleanTarget,
		AppliedPatch: cleanDetail,
		Model:        strings.TrimSpace(modelName),
		Decision:     decision,
		Approved:     decision == "applied" || decision == "error",
		DryRunPassed: false,
		Error:        cleanReason,
	}
	if err := g.store.Append(rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// IsProtectedDeleteTarget reports whether deleting (gvr, ns, name) is blocked fail-closed.
// It blocks v1/secrets, protected Namespace objects (default, kube-system, kube-public,
// kube-node-lease), and any resource inside system namespaces (kube-system, kube-public,
// kube-node-lease), while permitting normal workloads/pods inside the "default" namespace.
func IsProtectedDeleteTarget(gvr engine.GVR, ns, name string) (bool, string) {
	if IsSecretGVR(gvr) {
		return true, "direct deletions of v1/secrets are blocked"
	}
	normNS := strings.ToLower(strings.TrimSpace(ns))
	normName := strings.ToLower(strings.TrimSpace(name))
	if gvr.Group == "" && strings.EqualFold(strings.TrimSpace(gvr.Resource), "namespaces") {
		switch normName {
		case "default", "kube-system", "kube-public", "kube-node-lease":
			return true, fmt.Sprintf("deletion of protected namespace %q is blocked", normName)
		}
	}
	switch normNS {
	case "kube-system", "kube-public", "kube-node-lease":
		return true, fmt.Sprintf("deletion of resources inside protected system namespace %q is blocked", normNS)
	}
	return false, ""
}

// ExecuteTier0Operation enforces CheckMutation (fail-closed in observe/--readonly), blocks
// v1/secrets and protected-namespace deletions, verifies live RBAC CanI for k8sVerb, executes fn,
// and writes a scrubbed tier0-local audit record.
func (g *Gate) ExecuteTier0Operation(
	ctx context.Context,
	reader engine.ClusterReader,
	clusterContext, action string,
	gvr engine.GVR,
	ns, name, k8sVerb string,
	fn func(context.Context) error,
) (*AuditRecord, error) {
	scrubber := g.activeScrubber()
	act := strings.TrimSpace(action)
	if act == "" {
		return nil, errors.New("tier-0 operation action must not be empty")
	}
	verb := strings.ToLower(strings.TrimSpace(k8sVerb))
	if verb == "" {
		return nil, errors.New("tier-0 operation k8sVerb must not be empty")
	}
	if fn == nil {
		return nil, errors.New("tier-0 operation callback is nil")
	}
	if IsSecretGVR(gvr) {
		return nil, &DeniedError{
			Context: clusterContext,
			Mode:    g.EffectiveMode(clusterContext),
			Action:  act,
			Reason:  "direct mutations to v1/secrets are blocked",
		}
	}
	if verb == "delete" || verb == "deletecollection" || strings.EqualFold(act, "delete") || strings.EqualFold(act, "tier0:delete") {
		if blocked, reason := IsProtectedDeleteTarget(gvr, ns, name); blocked {
			return nil, &DeniedError{
				Context: clusterContext,
				Mode:    g.EffectiveMode(clusterContext),
				Action:  act,
				Reason:  reason,
			}
		}
	}
	if err := g.CheckMutation(clusterContext, act); err != nil {
		return nil, err
	}
	if reader == nil {
		return nil, errors.New("cluster reader is nil")
	}
	allowed, err := reader.CanI(ctx, ns, gvr, name, verb)
	if err != nil {
		return nil, scrubPolicyError(fmt.Errorf("rbac CanI check failed: %w", err), scrubber)
	}
	if !allowed {
		return nil, &DeniedError{
			Context: clusterContext,
			Mode:    g.EffectiveMode(clusterContext),
			Action:  act,
			Reason:  fmt.Sprintf("RBAC denied %s on %s %s/%s", verb, gvr.String(), ns, name),
		}
	}
	if err := fn(ctx); err != nil {
		return nil, scrubPolicyError(err, scrubber)
	}

	rec := AuditRecord{
		APIVersion:   AuditAPIVersion,
		ID:           newAuditID(),
		Timestamp:    time.Now().UTC(),
		Context:      clusterContext,
		PolicyMode:   g.EffectiveMode(clusterContext),
		Action:       act,
		Target:       engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
		Model:        "tier0-local",
		Decision:     "applied",
		Approved:     true,
		DryRunPassed: true,
	}
	if err := g.store.Append(rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// RecordSessionAudit records a scrubbed non-patch audit event ("exec", "attach", "debug",
// "port-forward", or "secret-decode-local") using an explicit decision allowlist
// ("session-started", "local-read", "denied"). Zero TTY transcripts or Secret key names/values
// are persisted.
func (g *Gate) RecordSessionAudit(
	clusterContext, action, decision string,
	target engine.ResourceRef,
	detail string,
) (*AuditRecord, error) {
	act := strings.TrimSpace(action)
	if act == "" {
		return nil, errors.New("session audit action must not be empty")
	}
	switch decision {
	case "session-started", "local-read", "denied":
	default:
		return nil, fmt.Errorf("unsupported session audit decision %q", decision)
	}
	scrubber := g.activeScrubber()
	cleanDetail := ""
	targetGVR := engine.GVR{Group: target.Group, Version: target.Version, Resource: target.Resource}
	if decision != "local-read" && !IsSecretGVR(targetGVR) && !strings.EqualFold(act, "secret-decode-local") {
		cleanDetail = scrubber.ScrubText(scrubber.ScrubInlineKV(strings.TrimSpace(detail)))
	}
	rec := AuditRecord{
		APIVersion:   AuditAPIVersion,
		ID:           newAuditID(),
		Timestamp:    time.Now().UTC(),
		Context:      clusterContext,
		PolicyMode:   g.EffectiveMode(clusterContext),
		Action:       act,
		Target:       target,
		Model:        "tier0-local",
		Decision:     decision,
		Approved:     decision == "session-started",
		DryRunPassed: false,
		Error:        cleanDetail,
	}
	if err := g.store.Append(rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// ListUndoable inspects audit.jsonl via ListWithWarnings, excludes non-mutation noise
// before applying the newest-first limit (default/max 50), and evaluates rollbackability
// against activeContext using the same preconditions as UndoForContext.
func (g *Gate) ListUndoable(activeContext string, limit int) ([]engine.AuditSummaryRow, []string, error) {
	if g.store == nil {
		return nil, nil, errors.New("audit store not configured")
	}
	records, warnings, err := g.store.ListWithWarnings()
	if err != nil {
		return nil, warnings, err
	}
	if limit <= 0 || limit > 50 {
		limit = 50
	}

	rolledBack := make(map[string]bool)
	for _, r := range records {
		if r.Decision == "rollback" && strings.HasPrefix(r.Action, "undo:") {
			rolledBack[strings.TrimPrefix(r.Action, "undo:")] = true
		}
	}

	active := strings.TrimSpace(activeContext)
	scrubber := g.activeScrubber()
	rows := make([]engine.AuditSummaryRow, 0, min(len(records), limit))
	for i := len(records) - 1; i >= 0 && len(rows) < limit; i-- {
		rec := records[i]
		switch rec.Decision {
		case "tool-read", "tool-error", "proposed", "local-read", "session-started":
			continue
		}
		rollbackable, reason := evaluateUndoEligibility(rec, active, rolledBack, scrubber)
		rows = append(rows, engine.AuditSummaryRow{
			ID:           rec.ID,
			Timestamp:    rec.Timestamp,
			Context:      rec.Context,
			Action:       rec.Action,
			Target:       rec.Target,
			Decision:     rec.Decision,
			Model:        rec.Model,
			Rollbackable: rollbackable,
			Reason:       reason,
		})
	}
	return rows, warnings, nil
}

func evaluateUndoEligibility(rec AuditRecord, activeContext string, rolledBack map[string]bool, scrubber *redact.Scrubber) (bool, string) {
	if rec.Decision != "applied" {
		return false, "not-applied"
	}
	id := strings.TrimSpace(rec.ID)
	if id == "" {
		return false, "invalid-snapshot"
	}
	if rolledBack[id] {
		return false, "already-rolled-back"
	}
	recorded := strings.TrimSpace(rec.Context)
	if activeContext == "" || recorded == "" {
		return false, "no-context"
	}
	if recorded != activeContext {
		return false, "context-mismatch"
	}
	gvr := engine.GVR{Group: rec.Target.Group, Version: rec.Target.Version, Resource: rec.Target.Resource}
	if IsSecretGVR(gvr) {
		return false, "secret-blocked"
	}
	if strings.TrimSpace(rec.PreApplyYAML) == "" {
		return false, "no-snapshot"
	}
	hasSecret, err := YAMLHasStructuralSecret(gvr, rec.PreApplyYAML, scrubber)
	if err != nil {
		return false, "invalid-snapshot"
	}
	if hasSecret {
		return false, "secret-in-snapshot"
	}
	if yamlContainsRedacted(rec.PreApplyYAML) {
		return false, "redacted-snapshot"
	}
	sanitized, err := SanitizeYAMLForAudit(gvr, rec.PreApplyYAML, scrubber)
	if err != nil || strings.TrimSpace(sanitized) == "" {
		return false, "invalid-snapshot"
	}
	if yamlContainsRedacted(sanitized) {
		return false, "redacted-snapshot"
	}
	return true, ""
}

// Undo previews and optionally applies a Server-Side Dry-Run rollback for a prior applied AuditRecord,
// evaluating policy against the context recorded on the audit entry.
func (g *Gate) Undo(
	ctx context.Context,
	reader engine.ClusterReader,
	auditID string,
	dryRunOnly bool,
) (*engine.PatchPreview, *AuditRecord, error) {
	records, orig, err := g.findAuditWithHistory(auditID)
	if err != nil {
		return nil, nil, err
	}
	return g.undoWithTarget(ctx, reader, orig.Context, records, orig, dryRunOnly)
}

// UndoForContext is the context-aware rollback entry point used by the Orchestrator. It fails
// closed when the active context is empty, the audit record carries no context, or the active
// context differs from the record's context (on both preview and apply), so a rollback recorded
// on one cluster can never be replayed against another.
func (g *Gate) UndoForContext(
	ctx context.Context,
	reader engine.ClusterReader,
	activeContext, auditID string,
	dryRunOnly bool,
) (*engine.PatchPreview, *AuditRecord, error) {
	active := strings.TrimSpace(activeContext)
	if active == "" {
		return nil, nil, errors.New("undo requires an active context; none is selected")
	}
	records, orig, err := g.findAuditWithHistory(auditID)
	if err != nil {
		return nil, nil, err
	}
	recorded := strings.TrimSpace(orig.Context)
	if recorded == "" {
		return nil, nil, fmt.Errorf("audit record %q has no recorded context; refusing rollback", auditID)
	}
	if recorded != active {
		return nil, nil, fmt.Errorf("audit record %q belongs to context %s, active context is %s; switch context before undo", auditID, recorded, active)
	}
	return g.undoWithTarget(ctx, reader, active, records, orig, dryRunOnly)
}

func (g *Gate) findAuditWithHistory(auditID string) ([]AuditRecord, *AuditRecord, error) {
	trimmed := strings.TrimSpace(auditID)
	if trimmed == "" {
		return nil, nil, errors.New("audit ID must not be empty")
	}
	if g.store == nil {
		return nil, nil, errors.New("audit store not configured")
	}
	records, err := g.store.List()
	if err != nil {
		return nil, nil, err
	}
	for i := len(records) - 1; i >= 0; i-- {
		if records[i].ID == trimmed {
			rec := records[i]
			return records, &rec, nil
		}
	}
	return nil, nil, fmt.Errorf("audit record %q not found", trimmed)
}

func hasRollbackRecord(records []AuditRecord, origID string) bool {
	wantAction := "undo:" + origID
	for _, r := range records {
		if r.Decision == "rollback" && r.Action == wantAction {
			return true
		}
	}
	return false
}

func (g *Gate) undoWithTarget(
	ctx context.Context,
	reader engine.ClusterReader,
	targetContext string,
	records []AuditRecord,
	orig *AuditRecord,
	dryRunOnly bool,
) (*engine.PatchPreview, *AuditRecord, error) {
	scrubber := g.activeScrubber()
	auditID := orig.ID
	gvr := engine.GVR{
		Group:    orig.Target.Group,
		Version:  orig.Target.Version,
		Resource: orig.Target.Resource,
	}

	// Step 2: Canonical v1/secrets denial and (for live undo) CheckMutation BEFORE eligibility checks.
	if IsSecretGVR(gvr) {
		return nil, nil, &DeniedError{
			Context: targetContext,
			Mode:    g.EffectiveMode(targetContext),
			Action:  "undo",
			Reason:  "direct rollbacks on v1/secrets are blocked",
		}
	}
	if !dryRunOnly {
		if err := g.CheckMutation(targetContext, "undo"); err != nil {
			return nil, nil, err
		}
	}

	// Step 3: Record eligibility & pre-diff snapshot validation.
	if orig.Decision != "applied" {
		return nil, nil, fmt.Errorf("audit record %q has decision %q (only applied records can be rolled back)", auditID, orig.Decision)
	}
	if hasRollbackRecord(records, auditID) {
		return nil, nil, fmt.Errorf("audit record %q has already been rolled back", auditID)
	}
	if strings.TrimSpace(orig.PreApplyYAML) == "" {
		return nil, nil, fmt.Errorf("audit record %q has no preApplyYAML snapshot for rollback", auditID)
	}
	hasSecret, err := YAMLHasStructuralSecret(gvr, orig.PreApplyYAML, scrubber)
	if err != nil {
		return nil, nil, scrubPolicyError(fmt.Errorf("invalid preApplyYAML snapshot for audit %q: %w", auditID, err), scrubber)
	}
	if hasSecret {
		return nil, nil, fmt.Errorf("audit record %q preApplyYAML contains unredacted secrets; refusing rollback", auditID)
	}
	if yamlContainsRedacted(orig.PreApplyYAML) {
		return nil, nil, fmt.Errorf("audit record %q preApplyYAML contains redacted placeholders; refusing rollback", auditID)
	}
	sanitizedBefore, err := SanitizeYAMLForAudit(gvr, orig.PreApplyYAML, scrubber)
	if err != nil || strings.TrimSpace(sanitizedBefore) == "" {
		return nil, nil, fmt.Errorf("audit record %q preApplyYAML could not be sanitized for rollback", auditID)
	}
	if yamlContainsRedacted(sanitizedBefore) {
		return nil, nil, fmt.Errorf("audit record %q preApplyYAML requires redaction; refusing rollback", auditID)
	}

	// Step 4: Reader presence & RBAC CanI("patch") on live rollback.
	if reader == nil {
		return nil, nil, errors.New("cluster reader is nil")
	}
	if !dryRunOnly {
		allowed, cErr := reader.CanI(ctx, orig.Target.Namespace, gvr, orig.Target.Name, "patch")
		if cErr != nil {
			return nil, nil, scrubPolicyError(fmt.Errorf("rbac CanI check failed: %w", cErr), scrubber)
		}
		if !allowed {
			return nil, nil, &DeniedError{
				Context: targetContext,
				Mode:    g.EffectiveMode(targetContext),
				Action:  "undo",
				Reason:  fmt.Sprintf("RBAC denied patch on %s %s/%s", gvr.String(), orig.Target.Namespace, orig.Target.Name),
			}
		}
	}

	// Step 5: Live Get, symmetric RFC 7396 diff (or partial fallback), defense-in-depth check, live RV, DryRunPatch, ApplyPatch.
	liveDoc, err := reader.Get(ctx, gvr, orig.Target.Namespace, orig.Target.Name)
	if err != nil {
		return nil, nil, scrubPolicyError(fmt.Errorf("fetch live target for rollback: %w", err), scrubber)
	}
	if liveDoc == nil {
		return nil, nil, errors.New("fetch live target for rollback: nil resource")
	}

	beforeMap, err := parseSingleYAMLMap(sanitizedBefore)
	if err != nil || len(beforeMap) == 0 {
		return nil, nil, fmt.Errorf("parse sanitized preApplyYAML for audit %q", auditID)
	}

	var rollbackPatch []byte
	if len(liveDoc.Raw) > 0 && isFullManifest(liveDoc.Raw) && isFullManifest(beforeMap) {
		sanitizedLiveYAML, lErr := SanitizeManifestForAudit(gvr, liveDoc.Raw, scrubber)
		if lErr != nil {
			return nil, nil, scrubPolicyError(fmt.Errorf("sanitize live target: %w", lErr), scrubber)
		}
		liveMap, pErr := parseSingleYAMLMap(sanitizedLiveYAML)
		if pErr != nil {
			return nil, nil, scrubPolicyError(fmt.Errorf("parse sanitized live target: %w", pErr), scrubber)
		}
		rollbackPatch, err = ComputeRFC7396RollbackPatch(liveMap, beforeMap)
		if err != nil {
			return nil, nil, scrubPolicyError(fmt.Errorf("compute RFC 7396 rollback patch: %w", err), scrubber)
		}
		if bytes.Equal(bytes.TrimSpace(rollbackPatch), []byte("{}")) {
			return nil, nil, fmt.Errorf("resource %s already matches pre-apply state; no changes to roll back", orig.Target.FQN())
		}
	} else {
		rollbackPatch, err = encodeJSONNoEscape(beforeMap)
		if err != nil {
			return nil, nil, scrubPolicyError(fmt.Errorf("encode fallback rollback patch: %w", err), scrubber)
		}
	}

	if JSONContainsRedacted(rollbackPatch) {
		return nil, nil, fmt.Errorf("rollback patch for audit %q contains redacted placeholders; refusing rollback", auditID)
	}

	rollbackPatch, err = InjectResourceVersion(rollbackPatch, liveDoc.Version)
	if err != nil {
		return nil, nil, scrubPolicyError(fmt.Errorf("inject live resourceVersion: %w", err), scrubber)
	}

	preview, err := reader.DryRunPatch(ctx, gvr, orig.Target.Namespace, orig.Target.Name, rollbackPatch, engine.PatchMerge)
	if err != nil {
		return nil, nil, scrubPolicyError(fmt.Errorf("rollback dry-run failed: %w", err), scrubber)
	}
	preview = scrubPreviewForAudit(gvr, preview, scrubber)
	if dryRunOnly {
		return preview, orig, nil
	}

	if _, err := reader.ApplyPatch(ctx, gvr, orig.Target.Namespace, orig.Target.Name, rollbackPatch, engine.PatchMerge); err != nil {
		return nil, nil, scrubPolicyError(fmt.Errorf("apply rollback failed: %w", err), scrubber)
	}
	rec := AuditRecord{
		APIVersion:      AuditAPIVersion,
		ID:              newAuditID(),
		Timestamp:       time.Now().UTC(),
		Context:         targetContext,
		PolicyMode:      g.EffectiveMode(targetContext),
		Action:          "undo:" + orig.ID,
		Target:          orig.Target,
		PatchType:       engine.PatchMerge,
		AppliedPatch:    ScrubPatchForAudit(gvr, rollbackPatch, scrubber),
		PreApplyYAML:    preview.PreApplyYAML,
		ResourceVersion: preview.ResourceVersion,
		Model:           "tier0-local",
		Decision:        "rollback",
		Approved:        true,
		DryRunPassed:    preview.DryRunPassed,
	}
	if err := g.store.Append(rec); err != nil {
		return nil, nil, err
	}
	return preview, &rec, nil
}

func newAuditID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("aud-%d", time.Now().UTC().UnixNano())
	}
	return fmt.Sprintf("aud-%s-%s", time.Now().UTC().Format("20060102-150405"), hex.EncodeToString(b[:]))
}
