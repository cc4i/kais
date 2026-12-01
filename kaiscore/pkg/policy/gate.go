package policy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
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
	cfg      config.PolicyConfig
	readOnly bool
	store    *AuditStore
}

// NewGate constructs a PolicyGate. When readOnly is true, EffectiveMode is always PolicyObserve.
func NewGate(cfg config.PolicyConfig, readOnly bool, store *AuditStore) *Gate {
	if !cfg.DefaultMode.Valid() {
		cfg.DefaultMode = engine.PolicyObserve
	}
	return &Gate{
		cfg:      cfg,
		readOnly: readOnly,
		store:    store,
	}
}

// Store returns the backing AuditStore.
func (g *Gate) Store() *AuditStore {
	return g.store
}

// EffectiveMode returns the active PolicyMode for clusterContext, forcing PolicyObserve under --readonly.
func (g *Gate) EffectiveMode(clusterContext string) engine.PolicyMode {
	if g.readOnly {
		return engine.PolicyObserve
	}
	mode := g.cfg.ModeForContext(clusterContext)
	if !mode.Valid() {
		return engine.PolicyObserve
	}
	return mode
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
	if err := g.CheckMutation(clusterContext, "patch"); err != nil {
		return nil, nil, err
	}
	if reader == nil {
		return nil, nil, errors.New("cluster reader is nil")
	}
	allowed, err := reader.CanI(ctx, ns, gvr, name, "patch")
	if err != nil {
		return nil, nil, fmt.Errorf("rbac CanI check failed: %w", err)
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
		return nil, nil, fmt.Errorf("server-side dry-run failed: %w", err)
	}

	rec := AuditRecord{
		APIVersion:      AuditAPIVersion,
		ID:              newAuditID(),
		Timestamp:       time.Now().UTC(),
		Context:         clusterContext,
		PolicyMode:      g.EffectiveMode(clusterContext),
		Action:          "patch",
		Target:          preview.Target,
		PatchType:       patchType,
		AppliedPatch:    string(patch),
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
	if err := g.CheckMutation(clusterContext, "apply-patch"); err != nil {
		return nil, nil, err
	}
	if reader == nil {
		return nil, nil, errors.New("cluster reader is nil")
	}
	doc, err := reader.ApplyPatch(ctx, gvr, ns, name, patch, patchType)
	if err != nil {
		return nil, nil, fmt.Errorf("apply patch failed: %w", err)
	}

	preYAML := ""
	rv := doc.Version
	dryPassed := false
	if preview != nil {
		preYAML = preview.PreApplyYAML
		if preview.ResourceVersion != "" {
			rv = preview.ResourceVersion
		}
		dryPassed = preview.DryRunPassed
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
		AppliedPatch:    string(patch),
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

// Undo previews and optionally applies a Server-Side Dry-Run rollback for a prior applied AuditRecord,
// evaluating policy against the context recorded on the audit entry.
func (g *Gate) Undo(
	ctx context.Context,
	reader engine.ClusterReader,
	auditID string,
	dryRunOnly bool,
) (*engine.PatchPreview, *AuditRecord, error) {
	orig, err := g.findAudit(auditID)
	if err != nil {
		return nil, nil, err
	}
	return g.undoWithTarget(ctx, reader, orig.Context, orig, dryRunOnly)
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
	orig, err := g.findAudit(auditID)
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
	return g.undoWithTarget(ctx, reader, active, orig, dryRunOnly)
}

func (g *Gate) findAudit(auditID string) (*AuditRecord, error) {
	if g.store == nil {
		return nil, errors.New("audit store not configured")
	}
	return g.store.FindByID(auditID)
}

func (g *Gate) undoWithTarget(
	ctx context.Context,
	reader engine.ClusterReader,
	targetContext string,
	orig *AuditRecord,
	dryRunOnly bool,
) (*engine.PatchPreview, *AuditRecord, error) {
	auditID := orig.ID
	if orig.PreApplyYAML == "" {
		return nil, nil, fmt.Errorf("audit record %q has no preApplyYAML snapshot for rollback", auditID)
	}
	if !dryRunOnly {
		if err := g.CheckMutation(targetContext, "undo"); err != nil {
			return nil, nil, err
		}
	}
	if reader == nil {
		return nil, nil, errors.New("cluster reader is nil")
	}

	rollbackPatch, err := yamlToJSON(orig.PreApplyYAML)
	if err != nil {
		return nil, nil, fmt.Errorf("convert preApplyYAML to rollback patch: %w", err)
	}
	gvr := engine.GVR{
		Group:    orig.Target.Group,
		Version:  orig.Target.Version,
		Resource: orig.Target.Resource,
	}
	preview, err := reader.DryRunPatch(ctx, gvr, orig.Target.Namespace, orig.Target.Name, rollbackPatch, engine.PatchMerge)
	if err != nil {
		return nil, nil, fmt.Errorf("rollback dry-run failed: %w", err)
	}
	if dryRunOnly {
		return preview, orig, nil
	}

	if _, err := reader.ApplyPatch(ctx, gvr, orig.Target.Namespace, orig.Target.Name, rollbackPatch, engine.PatchMerge); err != nil {
		return nil, nil, fmt.Errorf("apply rollback failed: %w", err)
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
		AppliedPatch:    string(rollbackPatch),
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

func yamlToJSON(yamlText string) ([]byte, error) {
	var raw any
	if err := yaml.Unmarshal([]byte(yamlText), &raw); err != nil {
		return nil, err
	}
	return json.Marshal(raw)
}

func newAuditID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("aud-%d", time.Now().UTC().UnixNano())
	}
	return fmt.Sprintf("aud-%s-%s", time.Now().UTC().Format("20060102-150405"), hex.EncodeToString(b[:]))
}
