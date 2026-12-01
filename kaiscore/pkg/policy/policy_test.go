package policy_test

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
)

type stubReader struct {
	canIAllowed bool
	dryRunCalls int
	applyCalls  int
	lastPatch   []byte
	preYAML     string
}

func (s *stubReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	return &engine.ServerCapabilities{ServerSideDryRun: true}, nil
}
func (s *stubReader) ResolveGVR(context.Context, string) (engine.GVR, error) {
	return engine.GVRDeployments, nil
}
func (s *stubReader) PreferredGVR(context.Context, ...engine.GVR) (engine.GVR, bool, error) {
	return engine.GVRDeployments, true, nil
}
func (s *stubReader) Get(_ context.Context, _ engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
	return &engine.ResourceDoc{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
		Version:    "42",
		Ref:        engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: ns, Name: name},
	}, nil
}
func (s *stubReader) List(context.Context, engine.GVR, engine.ListOptions) ([]engine.ResourceDoc, error) {
	return nil, nil
}
func (s *stubReader) Describe(context.Context, engine.GVR, string, string) (string, error) {
	return "", nil
}
func (s *stubReader) PodLogs(context.Context, string, string, string, engine.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}
func (s *stubReader) Metrics(context.Context, string) (*engine.MetricsSnapshot, error) {
	return &engine.MetricsSnapshot{Available: false}, nil
}
func (s *stubReader) CanI(context.Context, string, engine.GVR, string, string) (bool, error) {
	return s.canIAllowed, nil
}
func (s *stubReader) DryRunPatch(_ context.Context, gvr engine.GVR, ns, name string, patch []byte, pt engine.PatchType) (*engine.PatchPreview, error) {
	s.dryRunCalls++
	s.lastPatch = append([]byte(nil), patch...)
	return &engine.PatchPreview{
		Target:          engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
		PatchType:       pt,
		PreApplyYAML:    s.preYAML,
		PostApplyYAML:   "spec:\n  replicas: 4\n",
		UnifiedDiff:     "- replicas: 2\n+ replicas: 4\n",
		AppliedPatch:    string(patch),
		ResourceVersion: "42",
		DryRunPassed:    true,
	}, nil
}
func (s *stubReader) ApplyPatch(_ context.Context, gvr engine.GVR, ns, name string, patch []byte, _ engine.PatchType) (*engine.ResourceDoc, error) {
	s.applyCalls++
	s.lastPatch = append([]byte(nil), patch...)
	return &engine.ResourceDoc{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
		Version:    "43",
		Ref:        engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
	}, nil
}
func (s *stubReader) Close() {}

func TestPolicyGateObserveBlocksAndReadOnlyOverridesPropose(t *testing.T) {
	t.Parallel()

	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	store := policy.NewAuditStore(auditPath)
	cfg := config.PolicyConfig{
		DefaultMode: engine.PolicyObserve,
		ContextOverrides: map[string]engine.PolicyMode{
			"staging-gke": engine.PolicyPropose,
		},
	}

	gate := policy.NewGate(cfg, false, store)
	reader := &stubReader{canIAllowed: true, preYAML: "spec:\n  replicas: 2\n"}

	// prod-gke defaults to observe -> hard-blocked BEFORE any API call
	_, _, err := gate.ProposePatch(context.Background(), reader, "prod-gke", engine.GVRDeployments, "prod", "checkout-api", []byte(`{"spec":{"replicas":4}}`), engine.PatchMerge, "gemini-4-neon")
	var denied *policy.DeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("expected *policy.DeniedError on observe context, got %v", err)
	}
	if reader.dryRunCalls != 0 || reader.applyCalls != 0 {
		t.Fatalf("expected zero K8s write/dry-run calls when denied, got dryRun=%d apply=%d", reader.dryRunCalls, reader.applyCalls)
	}

	// --readonly forces observe even on staging-gke (propose)
	roGate := policy.NewGate(cfg, true, store)
	if got := roGate.EffectiveMode("staging-gke"); got != engine.PolicyObserve {
		t.Fatalf("EffectiveMode under --readonly = %q, want %q", got, engine.PolicyObserve)
	}
	if err := roGate.CheckMutation("staging-gke", "patch"); !errors.As(err, &denied) {
		t.Fatalf("expected DeniedError under --readonly, got %v", err)
	}
}

func TestPolicyGateProposeApplyAuditAndUndoRollback(t *testing.T) {
	t.Parallel()

	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	store := policy.NewAuditStore(auditPath)
	cfg := config.PolicyConfig{
		DefaultMode: engine.PolicyObserve,
		ContextOverrides: map[string]engine.PolicyMode{
			"staging-gke": engine.PolicyPropose,
		},
	}
	gate := policy.NewGate(cfg, false, store)
	reader := &stubReader{
		canIAllowed: true,
		preYAML:     "spec:\n  replicas: 2\n",
	}

	patch := []byte(`{"spec":{"replicas":4}}`)
	preview, proposedRec, err := gate.ProposePatch(context.Background(), reader, "staging-gke", engine.GVRDeployments, "staging", "checkout-api", patch, engine.PatchMerge, "gemini-4-neon")
	if err != nil {
		t.Fatalf("ProposePatch failed: %v", err)
	}
	if !preview.DryRunPassed || reader.dryRunCalls != 1 || reader.applyCalls != 0 {
		t.Fatalf("unexpected dry-run preview state: dryRun=%d apply=%d passed=%v", reader.dryRunCalls, reader.applyCalls, preview.DryRunPassed)
	}
	if proposedRec.Decision != "proposed" || proposedRec.ID == "" {
		t.Fatalf("unexpected proposed audit record: %+v", proposedRec)
	}

	// Apply approved patch -> writes audit.jsonl with preApplyYAML & resourceVersion
	doc, appliedRec, err := gate.ApplyApprovedPatch(context.Background(), reader, "staging-gke", engine.GVRDeployments, "staging", "checkout-api", patch, engine.PatchMerge, preview, "gemini-4-neon")
	if err != nil {
		t.Fatalf("ApplyApprovedPatch failed: %v", err)
	}
	if doc.Version != "43" || reader.applyCalls != 1 {
		t.Fatalf("unexpected apply result: doc=%+v applyCalls=%d", doc, reader.applyCalls)
	}
	if appliedRec.PreApplyYAML != "spec:\n  replicas: 2\n" || appliedRec.ResourceVersion != "42" || !appliedRec.Approved {
		t.Fatalf("applied audit record missing rollback metadata: %+v", appliedRec)
	}

	// Verify audit.jsonl persisted and reloadable from disk
	records, err := store.List()
	if err != nil {
		t.Fatalf("store.List: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 audit records on disk, got %d", len(records))
	}

	// Undo dry-run preview first
	undoPreview, _, err := gate.Undo(context.Background(), reader, appliedRec.ID, true)
	if err != nil {
		t.Fatalf("Undo dryRun failed: %v", err)
	}
	if !undoPreview.DryRunPassed || reader.applyCalls != 1 {
		t.Fatalf("Undo dryRun should not apply: applyCalls=%d", reader.applyCalls)
	}

	// Undo live rollback
	_, undoRec, err := gate.Undo(context.Background(), reader, appliedRec.ID, false)
	if err != nil {
		t.Fatalf("Undo apply failed: %v", err)
	}
	if reader.applyCalls != 2 || undoRec.Decision != "rollback" {
		t.Fatalf("unexpected rollback result: applyCalls=%d rec=%+v", reader.applyCalls, undoRec)
	}
	if !strings.Contains(string(reader.lastPatch), `"replicas":2`) {
		t.Errorf("expected rollback patch to restore replicas:2, got %s", string(reader.lastPatch))
	}
}

func TestPolicyEdgeCasesRBACDenialAndAuditLookup(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	defPath := policy.DefaultAuditPath()
	if !strings.HasSuffix(defPath, filepath.Join("kais", "audit.jsonl")) {
		t.Errorf("DefaultAuditPath = %q, expected kais/audit.jsonl suffix", defPath)
	}

	store := policy.NewAuditStore(defPath)
	if store.Path() != defPath {
		t.Errorf("store.Path() = %q, want %q", store.Path(), defPath)
	}
	// Missing file returns empty list without error
	if recs, err := store.List(); err != nil || len(recs) != 0 {
		t.Fatalf("empty store.List() = (%d, %v), want (0, nil)", len(recs), err)
	}
	if _, err := store.FindByID("missing-id"); err == nil {
		t.Errorf("expected error for missing audit ID")
	}

	cfg := config.PolicyConfig{DefaultMode: engine.PolicyPropose}
	gate := policy.NewGate(cfg, false, store)
	if gate.Store() != store {
		t.Errorf("gate.Store() mismatch")
	}

	// RBAC denied CanI blocks ProposePatch
	deniedReader := &stubReader{canIAllowed: false}
	var deniedErr *policy.DeniedError
	if _, _, err := gate.ProposePatch(context.Background(), deniedReader, "dev", engine.GVRDeployments, "dev", "app", []byte(`{}`), engine.PatchMerge, "m"); !errors.As(err, &deniedErr) {
		t.Fatalf("expected DeniedError when CanI=false, got %v", err)
	}
	if deniedErr.Error() == "" {
		t.Errorf("DeniedError.Error() should be non-empty")
	}

	// Nil reader errors cleanly
	if _, _, err := gate.ProposePatch(context.Background(), nil, "dev", engine.GVRDeployments, "dev", "app", []byte(`{}`), engine.PatchMerge, "m"); err == nil {
		t.Errorf("expected error for nil reader on ProposePatch")
	}
	if _, _, err := gate.ApplyApprovedPatch(context.Background(), nil, "dev", engine.GVRDeployments, "dev", "app", []byte(`{}`), engine.PatchMerge, nil, "m"); err == nil {
		t.Errorf("expected error for nil reader on ApplyApprovedPatch")
	}

	// Undo on record with empty PreApplyYAML fails cleanly
	_ = store.Append(policy.AuditRecord{ID: "aud-no-pre", Context: "dev", Decision: "applied"})
	if _, _, err := gate.Undo(context.Background(), deniedReader, "aud-no-pre", true); err == nil {
		t.Errorf("expected Undo error when PreApplyYAML is empty")
	}
	if _, _, err := policy.NewGate(cfg, false, nil).Undo(context.Background(), deniedReader, "aud-no-pre", true); err == nil {
		t.Errorf("expected Undo error when audit store is nil")
	}
	// Undo live apply blocked when readOnly=true or reader is nil
	_ = store.Append(policy.AuditRecord{ID: "aud-with-pre", Context: "dev", PreApplyYAML: "spec:\n  replicas: 1\n", Decision: "applied"})
	if _, _, err := policy.NewGate(cfg, true, store).Undo(context.Background(), deniedReader, "aud-with-pre", false); !errors.As(err, &deniedErr) {
		t.Errorf("expected DeniedError for live Undo under --readonly, got %v", err)
	}
	if _, _, err := gate.Undo(context.Background(), nil, "aud-with-pre", false); err == nil {
		t.Errorf("expected error for Undo with nil reader")
	}
	// Invalid PolicyMode defaults safely to observe
	if got := policy.NewGate(config.PolicyConfig{DefaultMode: "bad"}, false, store).EffectiveMode("any"); got != engine.PolicyObserve {
		t.Errorf("invalid DefaultMode = %q, want observe", got)
	}
}
