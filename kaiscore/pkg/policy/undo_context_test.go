package policy_test

import (
	"context"
	"errors"
	"os"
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

func TestUndoForContextPreDiffRedactedSecretAndCorruptLogFailClosed(t *testing.T) {
	t.Parallel()

	gate, store := newUndoFixture(t)
	ctx := context.Background()

	// Seed a ConfigMap snapshot whose DB_PASSWORD was redacted to <REDACTED> while LOG_LEVEL also changed.
	// Symmetric diffing would cancel <REDACTED>==<REDACTED> and silently half-rollback LOG_LEVEL unless blocked pre-diff.
	_ = store.Append(policy.AuditRecord{
		ID:           "aud-cm-redacted",
		Context:      "dev-gke",
		Decision:     "applied",
		Target:       engine.ResourceRef{Version: "v1", Resource: "configmaps", Namespace: "dev", Name: "app-cm"},
		PreApplyYAML: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app-cm\n  namespace: dev\ndata:\n  DB_PASSWORD: \"<REDACTED>\"\n  LOG_LEVEL: info\n",
	})
	cmReader := &stubReader{
		canIAllowed: true,
		liveDoc: &engine.ResourceDoc{
			APIVersion: "v1", Kind: "ConfigMap", Version: "10",
			Ref: engine.ResourceRef{Version: "v1", Resource: "configmaps", Namespace: "dev", Name: "app-cm"},
			Raw: map[string]any{
				"apiVersion": "v1", "kind": "ConfigMap",
				"metadata": map[string]any{"name": "app-cm", "namespace": "dev", "resourceVersion": "10"},
				"data":     map[string]any{"DB_PASSWORD": "new-secret", "LOG_LEVEL": "debug"},
			},
		},
	}
	if _, _, err := gate.UndoForContext(ctx, cmReader, "dev-gke", "aud-cm-redacted", false); err == nil {
		t.Fatalf("redacted PreApplyYAML must fail closed before diffing")
	}
	if cmReader.dryRunCalls != 0 || cmReader.applyCalls != 0 {
		t.Fatalf("redacted PreApplyYAML must execute zero cluster calls, got dryRun=%d apply=%d", cmReader.dryRunCalls, cmReader.applyCalls)
	}

	// Canonical v1/secrets undo returns *policy.DeniedError even on dryRunOnly=true.
	_ = store.Append(policy.AuditRecord{
		ID:           "aud-sec-1",
		Context:      "dev-gke",
		Decision:     "applied",
		Target:       engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "dev", Name: "creds"},
		PreApplyYAML: "apiVersion: v1\nkind: Secret\nmetadata:\n  name: creds\ndata:\n  k: dmFs\n",
	})
	var denied *policy.DeniedError
	if _, _, err := gate.UndoForContext(ctx, cmReader, "dev-gke", "aud-sec-1", true); !errors.As(err, &denied) {
		t.Fatalf("v1/secrets undo err = %v, want *policy.DeniedError", err)
	}

	// Preview allowed in observe / --readonly mode for valid active-context applied record.
	roGate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, true, store)
	if _, _, err := roGate.UndoForContext(ctx, &stubReader{canIAllowed: false, preYAML: "spec:\n  replicas: 2\n"}, "dev-gke", "aud-dev-1", true); err != nil {
		t.Fatalf("dry-run preview under observe/--readonly should succeed, got %v", err)
	}
	// Live apply checks CanI("patch") and returns *policy.DeniedError when RBAC denies.
	if _, _, err := gate.UndoForContext(ctx, &stubReader{canIAllowed: false}, "dev-gke", "aud-dev-1", false); !errors.As(err, &denied) {
		t.Fatalf("RBAC denied live undo err = %v, want *policy.DeniedError", err)
	}

	// Corrupt audit.jsonl fails closed on both preview and live undo.
	f, err := os.OpenFile(store.Path(), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open audit: %v", err)
	}
	_, _ = f.WriteString("{broken-line\n")
	_ = f.Close()
	if _, _, err := gate.UndoForContext(ctx, cmReader, "dev-gke", "aud-dev-1", true); err == nil {
		t.Errorf("corrupt audit.jsonl must fail closed on preview")
	}
	if _, _, err := gate.UndoForContext(ctx, cmReader, "dev-gke", "aud-dev-1", false); err == nil {
		t.Errorf("corrupt audit.jsonl must fail closed on live undo")
	}
}
