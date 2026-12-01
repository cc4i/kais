package policy_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
)

func newUndoFixture(t *testing.T) (*policy.Gate, *policy.AuditStore) {
	t.Helper()
	store := policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl"))
	cfg := config.PolicyConfig{
		DefaultMode: engine.PolicyObserve,
		ContextOverrides: map[string]engine.PolicyMode{
			"dev-gke":     engine.PolicyPropose,
			"staging-gke": engine.PolicyPropose,
		},
	}
	gate := policy.NewGate(cfg, false, store)
	for _, rec := range []policy.AuditRecord{
		{
			ID: "aud-dev-1", Context: "dev-gke", PolicyMode: engine.PolicyPropose, Action: "patch",
			Target:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "dev", Name: "api"},
			PreApplyYAML: "spec:\n  replicas: 2\n", Decision: "applied", Approved: true, DryRunPassed: true,
		},
		{
			ID: "aud-untagged", Context: "", PolicyMode: engine.PolicyPropose, Action: "patch",
			Target:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "dev", Name: "api"},
			PreApplyYAML: "spec:\n  replicas: 2\n", Decision: "applied", Approved: true,
		},
	} {
		if err := store.Append(rec); err != nil {
			t.Fatalf("seed audit: %v", err)
		}
	}
	return gate, store
}

func TestUndoForContextRejectsCrossContextAndUntaggedRecords(t *testing.T) {
	t.Parallel()
	gate, _ := newUndoFixture(t)
	ctx := context.Background()

	for _, tc := range []struct {
		name          string
		activeContext string
		auditID       string
		dryRun        bool
		wantSubstr    string
	}{
		{"mismatch dry-run", "prod-gke", "aud-dev-1", true, "belongs to context dev-gke, active context is prod-gke"},
		{"mismatch apply", "prod-gke", "aud-dev-1", false, "belongs to context dev-gke, active context is prod-gke"},
		{"empty active context", "  ", "aud-dev-1", true, "active context"},
		{"untagged audit record", "dev-gke", "aud-untagged", true, "no recorded context"},
	} {
		reader := &stubReader{canIAllowed: true, preYAML: "spec:\n  replicas: 4\n"}
		_, _, err := gate.UndoForContext(ctx, reader, tc.activeContext, tc.auditID, tc.dryRun)
		if err == nil || !strings.Contains(err.Error(), tc.wantSubstr) {
			t.Errorf("%s: err = %v, want substring %q", tc.name, err, tc.wantSubstr)
		}
		if reader.dryRunCalls != 0 || reader.applyCalls != 0 {
			t.Errorf("%s: expected zero cluster calls, got dryRun=%d apply=%d", tc.name, reader.dryRunCalls, reader.applyCalls)
		}
	}

	if _, _, err := gate.UndoForContext(ctx, &stubReader{}, "dev-gke", "missing-id", true); err == nil {
		t.Errorf("expected missing audit id error")
	}
}

func TestUndoForContextMatchingContextPreviewsAndAppliesWithPolicyCheck(t *testing.T) {
	t.Parallel()
	gate, _ := newUndoFixture(t)
	ctx := context.Background()

	reader := &stubReader{canIAllowed: true, preYAML: "spec:\n  replicas: 4\n"}
	preview, _, err := gate.UndoForContext(ctx, reader, "dev-gke", "aud-dev-1", true)
	if err != nil || preview == nil || reader.dryRunCalls != 1 || reader.applyCalls != 0 {
		t.Fatalf("matching dry-run: preview=%v err=%v dryRun=%d apply=%d", preview, err, reader.dryRunCalls, reader.applyCalls)
	}

	_, rec, err := gate.UndoForContext(ctx, reader, "dev-gke", "aud-dev-1", false)
	if err != nil {
		t.Fatalf("matching apply: %v", err)
	}
	if rec.Context != "dev-gke" || rec.Decision != "rollback" || reader.applyCalls != 1 {
		t.Fatalf("unexpected rollback record: %+v applyCalls=%d", rec, reader.applyCalls)
	}

	roGate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, true, gate.Store())
	_, _, err = roGate.UndoForContext(ctx, &stubReader{canIAllowed: true}, "dev-gke", "aud-dev-1", false)
	var denied *policy.DeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("expected DeniedError under --readonly, got %v", err)
	}
}
