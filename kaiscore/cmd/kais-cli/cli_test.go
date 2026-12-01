package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
)

type cliFakeReader struct {
	docs    map[engine.GVR][]engine.ResourceDoc
	metrics *engine.MetricsSnapshot
	logs    map[string]string
}

func (f *cliFakeReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	return &engine.ServerCapabilities{ServerVersion: "v1.34.0", Major: 1, Minor: 34, EndpointSlices: true}, nil
}
func (f *cliFakeReader) ResolveGVR(_ context.Context, short string) (engine.GVR, error) {
	switch strings.ToLower(strings.TrimPrefix(short, ":")) {
	case "deploy", "deployment", "deployments":
		return engine.GVRDeployments, nil
	default:
		return engine.GVRPods, nil
	}
}
func (f *cliFakeReader) PreferredGVR(_ context.Context, c ...engine.GVR) (engine.GVR, bool, error) {
	if len(c) > 0 {
		return c[0], true, nil
	}
	return engine.GVR{}, false, nil
}
func (f *cliFakeReader) Get(_ context.Context, gvr engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
	for _, d := range f.docs[gvr] {
		if d.Ref.Namespace == ns && d.Ref.Name == name {
			cp := d
			return &cp, nil
		}
	}
	return nil, io.EOF
}
func (f *cliFakeReader) List(_ context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	var out []engine.ResourceDoc
	for _, d := range f.docs[gvr] {
		if opts.Namespace == "" || d.Ref.Namespace == "" || d.Ref.Namespace == opts.Namespace {
			out = append(out, d)
		}
	}
	return out, nil
}
func (f *cliFakeReader) Describe(context.Context, engine.GVR, string, string) (string, error) {
	return "", nil
}
func (f *cliFakeReader) PodLogs(_ context.Context, ns, pod, _ string, _ engine.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(f.logs[ns+"/"+pod])), nil
}
func (f *cliFakeReader) Metrics(context.Context, string) (*engine.MetricsSnapshot, error) {
	if f.metrics == nil {
		return &engine.MetricsSnapshot{Available: false}, nil
	}
	return f.metrics, nil
}
func (f *cliFakeReader) CanI(context.Context, string, engine.GVR, string, string) (bool, error) {
	return true, nil
}
func (f *cliFakeReader) DryRunPatch(_ context.Context, gvr engine.GVR, ns, name string, patch []byte, pt engine.PatchType) (*engine.PatchPreview, error) {
	return &engine.PatchPreview{
		Target:       engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
		PatchType:    pt,
		PreApplyYAML: "spec:\n  replicas: 2\n",
		UnifiedDiff:  "- replicas: 4\n+ replicas: 2\n",
		AppliedPatch: string(patch),
		DryRunPassed: true,
	}, nil
}
func (f *cliFakeReader) ApplyPatch(_ context.Context, gvr engine.GVR, ns, name string, _ []byte, _ engine.PatchType) (*engine.ResourceDoc, error) {
	return &engine.ResourceDoc{Ref: engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name}}, nil
}
func (f *cliFakeReader) Close() {}

func newCLIFixture() *cliFakeReader {
	return &cliFakeReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRPods: {
				{
					APIVersion: "v1", Kind: "Pod",
					Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout-api-1"},
					Labels: map[string]string{"app": "checkout-api"},
					Raw: map[string]any{
						"status": map[string]any{
							"phase": "Running",
							"containerStatuses": []any{
								map[string]any{
									"name":         "app",
									"restartCount": int64(2),
									"lastState":    map[string]any{"terminated": map[string]any{"exitCode": int64(137), "reason": "OOMKilled"}},
								},
							},
						},
					},
				},
			},
			engine.GVRNodes: {
				{
					APIVersion: "v1", Kind: "Node",
					Ref: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "node-1"},
					Raw: map[string]any{"status": map[string]any{"nodeInfo": map[string]any{"kubeletVersion": "v1.34.0"}, "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}},
				},
				{
					APIVersion: "v1", Kind: "Node",
					Ref: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "node-old"},
					Raw: map[string]any{"status": map[string]any{"nodeInfo": map[string]any{"kubeletVersion": "v1.30.1"}, "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}},
				},
			},
		},
		metrics: &engine.MetricsSnapshot{
			Available: true,
			Pods: []engine.PodMetrics{
				{Namespace: "prod", Name: "checkout-api-1", Containers: []engine.ContainerMetrics{{Name: "app", CFSPeriods: 100, CFSThrottled: 35}}},
			},
		},
		logs: map[string]string{"prod/checkout-api-1": "ERROR status=503 latency_ms=310\n"},
	}
}

func TestCLISubcommandsAndOutputFormats(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	auditPath := filepath.Join(tmpDir, "audit.jsonl")
	store := policy.NewAuditStore(auditPath)
	_ = store.Append(policy.AuditRecord{
		ID:           "aud-test-1",
		Context:      "staging-gke",
		PolicyMode:   engine.PolicyPropose,
		Action:       "patch",
		Target:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"},
		PreApplyYAML: "spec:\n  replicas: 2\n",
		Decision:     "applied",
		Approved:     true,
		DryRunPassed: true,
	})

	// Local mock endpoint for models --check
	localSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer localSrv.Close()

	cfgDir := filepath.Join(tmpDir, "cfg")
	_ = os.MkdirAll(cfgDir, 0o700)
	kaisYAML := `apiVersion: kais.io/v1alpha1
policy:
  defaultMode: observe
  contextOverrides:
    staging-gke: propose
ai:
  system1Profile: local-s1
  system2Profile: local-s2
  profiles:
    local-s1:
      provider: openai-compat
      model: gemma-4-26b-a4b-it
      baseURL: ` + localSrv.URL + `/v1
    local-s2:
      provider: openai-compat
      model: gemma-4-26b-a4b-it
      baseURL: ` + localSrv.URL + `/v1
`
	if err := os.WriteFile(filepath.Join(cfgDir, "kais.yaml"), []byte(kaisYAML), 0o600); err != nil {
		t.Fatalf("write kais.yaml: %v", err)
	}

	runCLI := func(args ...string) (string, error) {
		var out bytes.Buffer
		deps := cliDeps{
			stdout:     &out,
			stderr:     &out,
			auditPath:  auditPath,
			sessionDir: filepath.Join(tmpDir, "sessions"),
			readerFactory: func(_, _ string) (engine.ClusterReader, string, error) {
				return newCLIFixture(), "staging-gke", nil
			},
		}
		cmd := newRootCmd(deps)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{"--config", cfgDir}, args...))
		err := cmd.Execute()
		return out.String(), err
	}

	// 1. health across json, table, and md
	outJSON, err := runCLI("health", "-n", "prod", "--format", "json")
	if err != nil {
		t.Fatalf("health --format json: %v\n%s", err, outJSON)
	}
	var healthView engine.ViewSpec
	if err := json.Unmarshal([]byte(outJSON), &healthView); err != nil {
		t.Fatalf("invalid health JSON: %v\n%s", err, outJSON)
	}
	if healthView.Health == nil || len(healthView.Health.Analyzers) != 13 {
		t.Errorf("expected 13 analyzers in health JSON, got %+v", healthView.Health)
	}

	outMD, err := runCLI("health", "-n", "prod", "--format", "md")
	if err != nil || !strings.Contains(outMD, "# Cluster Health Report") {
		t.Fatalf("health --format md unexpected: err=%v out=%s", err, outMD)
	}

	outTable, err := runCLI("health", "-n", "prod", "--format", "table")
	if err != nil || !strings.Contains(outTable, "OOMKilled") {
		t.Fatalf("health --format table unexpected: err=%v out=%s", err, outTable)
	}

	// 2. upgrade-check
	outUp, err := runCLI("upgrade-check", "-n", "prod", "--format", "table")
	if err != nil || !strings.Contains(outUp, "Kubelet Version Skew") {
		t.Fatalf("upgrade-check unexpected: err=%v out=%s", err, outUp)
	}

	// 3. perf
	outPerf, err := runCLI("perf", "checkout-api", "-n", "prod", "--format", "table")
	if err != nil || !strings.Contains(outPerf, "35.0%") {
		t.Fatalf("perf unexpected: err=%v out=%s", err, outPerf)
	}

	// 4. diagnose
	outDiag, err := runCLI("diagnose", "deployment/checkout-api", "-n", "prod", "--format", "md")
	if err != nil || !strings.Contains(outDiag, "Diagnosis:") {
		t.Fatalf("diagnose unexpected: err=%v out=%s", err, outDiag)
	}

	// 5. ask (offline/airgapped deterministic Tier-0 routing with --session)
	outAsk, err := runCLI("ask", "analyze checkout-api performance", "-n", "prod", "--airgapped", "--session", "sess-cli-1", "--format", "json")
	if err != nil {
		t.Fatalf("ask --airgapped failed: %v\n%s", err, outAsk)
	}
	var askView engine.ViewSpec
	if err := json.Unmarshal([]byte(outAsk), &askView); err != nil || askView.Kind != engine.ViewPerformanceCanvas {
		t.Fatalf("ask JSON unexpected: err=%v view=%+v", err, askView)
	}

	// 6. models --check (live probe) and --check=false (offline listing)
	outModels, err := runCLI("models", "--check", "--airgapped", "--format", "json")
	if err != nil {
		t.Fatalf("models --check failed: %v\n%s", err, outModels)
	}
	var mh []engine.ModelHealth
	if err := json.Unmarshal([]byte(outModels), &mh); err != nil || len(mh) != 2 || !mh[0].Healthy {
		t.Fatalf("models --check JSON unexpected: err=%v mh=%+v", err, mh)
	}
	outModelsNoCheck, err := runCLI("models", "--check=false", "--airgapped", "--format", "table")
	if err != nil || !strings.Contains(outModelsNoCheck, "configured (not probed)") {
		t.Fatalf("models --check=false unexpected: err=%v out=%s", err, outModelsNoCheck)
	}

	// 7. undo (--dry-run succeeds; without --dry-run/--yes errors; --yes under --readonly denied by PolicyGate)
	outUndoDry, err := runCLI("undo", "aud-test-1", "--dry-run", "--format", "table")
	if err != nil || !strings.Contains(outUndoDry, "Undo Rollback Preview") {
		t.Fatalf("undo --dry-run failed: err=%v out=%s", err, outUndoDry)
	}
	if _, err := runCLI("undo", "aud-test-1"); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("expected undo without --dry-run/--yes to require confirmation, got %v", err)
	}
	if _, err := runCLI("undo", "aud-test-1", "--yes", "--readonly"); err == nil || !strings.Contains(strings.ToLower(err.Error()), "readonly") {
		t.Fatalf("expected undo --yes under --readonly to be denied by PolicyGate, got %v", err)
	}
	_ = config.APIVersionV1Alpha1
}
