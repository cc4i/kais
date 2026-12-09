package policy_test

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
)

type tier0FakeReader struct {
	canICalls atomic.Int32
	canIAllow bool
	canIErr   error
	lastVerb  string
	lastGVR   engine.GVR
	lastNS    string
	lastName  string
}

func (f *tier0FakeReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	return &engine.ServerCapabilities{}, nil
}
func (f *tier0FakeReader) ResolveGVR(context.Context, string) (engine.GVR, error) {
	return engine.GVR{}, nil
}
func (f *tier0FakeReader) PreferredGVR(context.Context, ...engine.GVR) (engine.GVR, bool, error) {
	return engine.GVR{}, false, nil
}
func (f *tier0FakeReader) Get(context.Context, engine.GVR, string, string) (*engine.ResourceDoc, error) {
	return &engine.ResourceDoc{}, nil
}
func (f *tier0FakeReader) List(context.Context, engine.GVR, engine.ListOptions) ([]engine.ResourceDoc, error) {
	return nil, nil
}
func (f *tier0FakeReader) Describe(context.Context, engine.GVR, string, string) (string, error) {
	return "", nil
}
func (f *tier0FakeReader) PodLogs(context.Context, string, string, string, engine.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}
func (f *tier0FakeReader) Metrics(context.Context, string) (*engine.MetricsSnapshot, error) {
	return &engine.MetricsSnapshot{}, nil
}
func (f *tier0FakeReader) CanI(_ context.Context, ns string, gvr engine.GVR, name, verb string) (bool, error) {
	f.canICalls.Add(1)
	f.lastNS = ns
	f.lastGVR = gvr
	f.lastName = name
	f.lastVerb = verb
	return f.canIAllow, f.canIErr
}
func (f *tier0FakeReader) DryRunPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.PatchPreview, error) {
	return &engine.PatchPreview{}, nil
}
func (f *tier0FakeReader) ApplyPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.ResourceDoc, error) {
	return &engine.ResourceDoc{}, nil
}
func (f *tier0FakeReader) Close() {}

func TestPolicyGateProtectedNamespaceDeleteGuard(t *testing.T) {
	t.Parallel()

	store := policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl"))
	gate := policy.NewGate(config.PolicyConfig{
		DefaultMode: engine.PolicyPropose,
	}, false, store)

	blockedCases := []struct {
		name string
		gvr  engine.GVR
		ns   string
		obj  string
	}{
		{"v1/secrets in prod", engine.GVRSecrets, "prod", "db-creds"},
		{"v1/secrets in default", engine.GVRSecrets, "default", "app-token"},
		{"Namespace default", engine.GVRNamespaces, "", "default"},
		{"Namespace kube-system", engine.GVRNamespaces, "", "kube-system"},
		{"Namespace kube-public", engine.GVRNamespaces, "", "kube-public"},
		{"Namespace kube-node-lease", engine.GVRNamespaces, "", "kube-node-lease"},
		{"Pod inside kube-system", engine.GVRPods, "kube-system", "coredns-0"},
		{"Deployment inside kube-public", engine.GVRDeployments, "kube-public", "pub-app"},
		{"Lease inside kube-node-lease", engine.GVR{Group: "coordination.k8s.io", Version: "v1", Resource: "leases"}, "kube-node-lease", "node-1"},
	}

	for _, tc := range blockedCases {
		t.Run("blocked_"+tc.name, func(t *testing.T) {
			t.Parallel()
			if blocked, _ := policy.IsProtectedDeleteTarget(tc.gvr, tc.ns, tc.obj); !blocked {
				t.Fatalf("IsProtectedDeleteTarget(%s, %q, %q) = false, want true", tc.gvr, tc.ns, tc.obj)
			}
			reader := &tier0FakeReader{canIAllow: true}
			fnCalled := false
			_, err := gate.ExecuteTier0Operation(context.Background(), reader, "staging", "tier0:delete", tc.gvr, tc.ns, tc.obj, "delete", func(context.Context) error {
				fnCalled = true
				return nil
			})
			var denied *policy.DeniedError
			if !errors.As(err, &denied) {
				t.Fatalf("expected *policy.DeniedError, got %T (%v)", err, err)
			}
			if reader.canICalls.Load() != 0 || fnCalled {
				t.Fatalf("protected delete must fail closed with 0 API/fn calls (canI=%d fnCalled=%v)", reader.canICalls.Load(), fnCalled)
			}
		})
	}

	// Deleting normal workloads or pods inside "default" IS permitted under propose + CanI=true.
	allowedCases := []struct {
		name string
		gvr  engine.GVR
		ns   string
		obj  string
	}{
		{"Pod inside default", engine.GVRPods, "default", "debug-pod-1"},
		{"Deployment inside default", engine.GVRDeployments, "default", "sample-api"},
		{"Namespace staging", engine.GVRNamespaces, "", "staging-ephemeral"},
	}
	for _, tc := range allowedCases {
		t.Run("allowed_"+tc.name, func(t *testing.T) {
			if blocked, reason := policy.IsProtectedDeleteTarget(tc.gvr, tc.ns, tc.obj); blocked {
				t.Fatalf("IsProtectedDeleteTarget(%s, %q, %q) = true (%s), want false", tc.gvr, tc.ns, tc.obj, reason)
			}
			reader := &tier0FakeReader{canIAllow: true}
			fnCalled := false
			rec, err := gate.ExecuteTier0Operation(context.Background(), reader, "staging", "tier0:delete", tc.gvr, tc.ns, tc.obj, "delete", func(context.Context) error {
				fnCalled = true
				return nil
			})
			if err != nil {
				t.Fatalf("ExecuteTier0Operation allowed case failed: %v", err)
			}
			if !fnCalled || reader.canICalls.Load() != 1 {
				t.Fatalf("expected fnCalled=true and 1 live CanI call, got fnCalled=%v canI=%d", fnCalled, reader.canICalls.Load())
			}
			if rec == nil || rec.Model != "tier0-local" || rec.Decision != "applied" || rec.Action != "tier0:delete" {
				t.Fatalf("unexpected audit record: %+v", rec)
			}
		})
	}
}

func TestPolicyGateExecuteTier0OperationObserveReadOnlyAndRBAC(t *testing.T) {
	t.Parallel()

	t.Run("observe mode fails closed with 0 API calls", func(t *testing.T) {
		t.Parallel()
		store := policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl"))
		gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, store)
		reader := &tier0FakeReader{canIAllow: true}
		fnCalled := false
		_, err := gate.ExecuteTier0Operation(context.Background(), reader, "prod", "tier0:drain", engine.GVRNodes, "", "node-1", "update", func(context.Context) error {
			fnCalled = true
			return nil
		})
		var denied *policy.DeniedError
		if !errors.As(err, &denied) || reader.canICalls.Load() != 0 || fnCalled {
			t.Fatalf("observe mode did not fail closed cleanly: err=%v canI=%d fnCalled=%v", err, reader.canICalls.Load(), fnCalled)
		}
	})

	t.Run("readonly overrides propose and fails closed with 0 API calls", func(t *testing.T) {
		t.Parallel()
		store := policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl"))
		gate := policy.NewGate(config.PolicyConfig{
			DefaultMode:      engine.PolicyPropose,
			ContextOverrides: map[string]engine.PolicyMode{"staging": engine.PolicyPropose},
		}, true, store)
		reader := &tier0FakeReader{canIAllow: true}
		_, err := gate.ExecuteTier0Operation(context.Background(), reader, "staging", "tier0:trigger", engine.GVRJobs, "prod", "nightly-manual", "create", func(context.Context) error {
			return nil
		})
		var denied *policy.DeniedError
		if !errors.As(err, &denied) || reader.canICalls.Load() != 0 {
			t.Fatalf("--readonly did not fail closed cleanly: err=%v canI=%d", err, reader.canICalls.Load())
		}
	})

	t.Run("RBAC CanI false blocks execution", func(t *testing.T) {
		t.Parallel()
		store := policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl"))
		gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, store)
		reader := &tier0FakeReader{canIAllow: false}
		fnCalled := false
		_, err := gate.ExecuteTier0Operation(context.Background(), reader, "staging", "tier0:delete", engine.GVRPods, "prod", "api-0", "delete", func(context.Context) error {
			fnCalled = true
			return nil
		})
		var denied *policy.DeniedError
		if !errors.As(err, &denied) || fnCalled {
			t.Fatalf("RBAC denied did not block fn: err=%v fnCalled=%v", err, fnCalled)
		}
	})

	t.Run("fn error scrubs embedded secrets", func(t *testing.T) {
		t.Parallel()
		store := policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl"))
		gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, store)
		reader := &tier0FakeReader{canIAllow: true}
		_, err := gate.ExecuteTier0Operation(context.Background(), reader, "staging", "tier0:delete", engine.GVRPods, "prod", "api-0", "delete", func(context.Context) error {
			return errors.New("upstream error Authorization: Bearer ghp_1234567890abcdef1234567890abcdef1234")
		})
		if err == nil || strings.Contains(err.Error(), "ghp_1234567890") {
			t.Fatalf("expected scrubbed error without token, got: %v", err)
		}
	})
}

func TestPolicyGateRecordSessionAuditAndListUndoableExclusions(t *testing.T) {
	t.Parallel()

	store := policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl"))
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, store)

	// Reject unsupported decision values.
	if _, err := gate.RecordSessionAudit("staging", "exec", "applied", engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-0"}, ""); err == nil {
		t.Fatalf("expected RecordSessionAudit to reject decision=\"applied\"")
	}

	// Secret local-read MUST suppress detail completely (zero key names or values).
	secRec, err := gate.RecordSessionAudit(
		"staging",
		"secret-decode-local",
		"local-read",
		engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "app-creds"},
		"api_token=KAIS_CANARY_SECRET_991827",
	)
	if err != nil {
		t.Fatalf("RecordSessionAudit local-read failed: %v", err)
	}
	if secRec.Error != "" || secRec.AppliedPatch != "" || secRec.PreApplyYAML != "" {
		t.Fatalf("local-read secret audit must record zero detail/patch/yaml: %+v", secRec)
	}

	// Exec session-started scrubs command args.
	execRec, err := gate.RecordSessionAudit(
		"staging",
		"exec",
		"session-started",
		engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-0"},
		"cmd=/bin/sh -c curl -H 'Authorization: Bearer ghp_1234567890abcdef1234567890abcdef1234'",
	)
	if err != nil {
		t.Fatalf("RecordSessionAudit exec failed: %v", err)
	}
	if strings.Contains(execRec.Error, "ghp_1234567890") {
		t.Fatalf("exec session audit leaked token in detail: %q", execRec.Error)
	}

	// Denied exec record IS visible in ListUndoable (with Rollbackable=false), while local-read & session-started are excluded.
	if _, err := gate.RecordSessionAudit(
		"staging",
		"exec",
		"denied",
		engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-0"},
		"blocked in observe mode",
	); err != nil {
		t.Fatalf("RecordSessionAudit denied failed: %v", err)
	}

	// Applied Tier-0 delete has no PreApplyYAML -> visible in ListUndoable with Reason="no-snapshot".
	reader := &tier0FakeReader{canIAllow: true}
	if _, err := gate.ExecuteTier0Operation(context.Background(), reader, "staging", "tier0:delete", engine.GVRPods, "prod", "api-0", "delete", func(context.Context) error {
		return nil
	}); err != nil {
		t.Fatalf("ExecuteTier0Operation failed: %v", err)
	}

	rows, warnings, err := gate.ListUndoable("staging", 50)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("ListUndoable failed: warnings=%v err=%v", warnings, err)
	}
	if len(rows) != 2 {
		t.Fatalf("ListUndoable returned %d rows (%+v), want 2 (excluding local-read and session-started)", len(rows), rows)
	}
	for _, r := range rows {
		if r.Decision == "local-read" || r.Decision == "session-started" {
			t.Fatalf("ListUndoable must exclude %q records: %+v", r.Decision, r)
		}
	}
	if rows[0].Action != "tier0:delete" || rows[0].Rollbackable || rows[0].Reason != "no-snapshot" {
		t.Fatalf("unexpected newest audit row: %+v", rows[0])
	}
}
