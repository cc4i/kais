// Package main tests the kais CLI entrypoint.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
	"github.com/cc4i/kais/kaiscore/pkg/orchestrator"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
)

func TestMain(m *testing.M) {
	// Isolate offline CLI tests from ambient host Developer Knowledge / Google credentials
	// so parallel tests using default config never attempt live MCP discovery.
	for _, key := range []string{
		"GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY",
		"DEVELOPERKNOWLEDGE_API_KEY",
		"GOOGLE_API_KEY",
		"GEMINI_API_KEY",
		"ANTHROPIC_API_KEY",
	} {
		_ = os.Unsetenv(key)
	}
	os.Exit(m.Run())
}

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
	case "no", "node", "nodes":
		return engine.GVRNodes, nil
	case "svc", "service", "services":
		return engine.GVRServices, nil
	case "ev", "event", "events":
		return engine.GVREvents, nil
	case "pvc", "persistentvolumeclaim", "persistentvolumeclaims":
		return engine.GVRPersistentVolumeClaims, nil
	case "pv", "persistentvolume", "persistentvolumes":
		return engine.GVRPersistentVolumes, nil
	case "netpol", "networkpolicy", "networkpolicies":
		return engine.GVRNetworkPolicies, nil
	case "crd", "crds", "customresourcedefinition", "customresourcedefinitions":
		return engine.GVRCustomResourceDefs, nil
	case "eps", "endpointslice", "endpointslices":
		return engine.GVREndpointSlices, nil
	case "ep", "endpoint", "endpoints":
		return engine.GVREndpoints, nil
	case "sec", "secret", "secrets":
		return engine.GVRSecrets, nil
	case "cm", "configmap", "configmaps":
		return engine.GVRConfigMaps, nil
	case "ns", "namespace", "namespaces":
		return engine.GVRNamespaces, nil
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
			engine.GVRDeployments: {
				{
					APIVersion: "apps/v1", Kind: "Deployment", Version: "42",
					Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"},
					Raw: map[string]any{
						"apiVersion": "apps/v1",
						"kind":       "Deployment",
						"metadata":   map[string]any{"name": "checkout-api", "namespace": "prod", "resourceVersion": "42"},
						"spec":       map[string]any{"replicas": int64(4), "selector": map[string]any{"matchLabels": map[string]any{"app": "checkout-api"}}},
					},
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

// newMockOllama serves HEAD probes and an OpenAI-compatible chat endpoint that first calls
// list_resources(nodes, allNamespaces) and answers once the tool result is present.
func newMockOllama(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusOK)
			return
		}
		var body struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		hasToolResult := false
		for _, m := range body.Messages {
			if m["role"] == "tool" {
				hasToolResult = true
			}
		}
		msg := map[string]any{"role": "assistant", "content": "Two nodes: node-1 and node-old are Ready."}
		if !hasToolResult {
			msg = map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{
				"id": "call_nodes", "type": "function",
				"function": map[string]any{"name": "list_resources", "arguments": `{"resource":"nodes","allNamespaces":true}`},
			}}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": msg}}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func writeKaisYAML(t *testing.T, dir, body string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if body != "" {
		if err := os.WriteFile(filepath.Join(dir, "kais.yaml"), []byte(body), 0o600); err != nil {
			t.Fatalf("write kais.yaml: %v", err)
		}
	}
	return dir
}

type cliHarness struct {
	t          *testing.T
	tmp        string
	auditPath  string
	ctxFactory contextManagerFactoryFunc
	rdFactory  readerFactoryFunc
}

func newHarness(t *testing.T) *cliHarness {
	t.Helper()
	tmp := t.TempDir()
	h := &cliHarness{t: t, tmp: tmp, auditPath: filepath.Join(tmp, "audit.jsonl")}
	h.ctxFactory = func(_, _ string) (engine.ContextManager, error) {
		return k8s.NewStaticContextManager("staging-gke",
			k8s.StaticContext{Name: "staging-gke", Cluster: "gke-staging", Reader: newCLIFixture()},
			k8s.StaticContext{Name: "prod-gke", Cluster: "gke-prod", Reader: newCLIFixture()},
		), nil
	}
	h.rdFactory = func(_, _ string) (engine.ClusterReader, string, error) {
		return newCLIFixture(), "in-cluster", nil
	}
	return h
}

func (h *cliHarness) run(cfgDir string, args ...string) (string, error) {
	var out bytes.Buffer
	cmd := newRootCmd(cliDeps{
		stdout:                &out,
		stderr:                &out,
		auditPath:             h.auditPath,
		sessionDir:            filepath.Join(h.tmp, "sessions"),
		readerFactory:         h.rdFactory,
		contextManagerFactory: h.ctxFactory,
	})
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append([]string{"--config", cfgDir}, args...))
	err := cmd.Execute()
	return out.String(), err
}

func (h *cliHarness) runSplit(cfgDir string, args ...string) (stdout, stderr string, err error) {
	var outBuf, errBuf bytes.Buffer
	deps := cliDeps{
		stdout:                &outBuf,
		stderr:                &errBuf,
		auditPath:             h.auditPath,
		sessionDir:            filepath.Join(h.tmp, "sessions"),
		readerFactory:         h.rdFactory,
		contextManagerFactory: h.ctxFactory,
	}
	err = runMain(context.Background(), deps, append([]string{"--config", cfgDir}, args...))
	return outBuf.String(), errBuf.String(), err
}

func TestCLISubcommandsAndOutputFormats(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	store := policy.NewAuditStore(h.auditPath)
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

	ollama := newMockOllama(t)
	cfgDir := writeKaisYAML(t, filepath.Join(h.tmp, "cfg"), `apiVersion: kais.io/v1alpha1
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
      baseURL: `+ollama.URL+`/v1
    local-s2:
      provider: openai-compat
      model: gemma-4-26b-a4b-it
      baseURL: `+ollama.URL+`/v1
`)

	// 1. health across json, table, and md
	outJSON, err := h.run(cfgDir, "health", "-n", "prod", "--format", "json")
	if err != nil {
		t.Fatalf("health --format json: %v\n%s", err, outJSON)
	}
	var healthView engine.ViewSpec
	if err := json.Unmarshal([]byte(outJSON), &healthView); err != nil {
		t.Fatalf("invalid health JSON: %v\n%s", err, outJSON)
	}
	if healthView.Health == nil || len(healthView.Health.Analyzers) != 21 {
		t.Errorf("expected 21 analyzers in health JSON, got %+v", healthView.Health)
	}
	if strings.Contains(healthView.Subtitle, "[tier0-local") {
		t.Errorf("JSON subtitle must not carry rendered routing metadata: %q", healthView.Subtitle)
	}
	outMD, err := h.run(cfgDir, "health", "-n", "prod", "--format", "md")
	if err != nil || !strings.Contains(outMD, "# Cluster Health Report") || !strings.Contains(outMD, "_[tier0-local]_") {
		t.Fatalf("health --format md unexpected: err=%v out=%s", err, outMD)
	}
	outTable, err := h.run(cfgDir, "health", "-n", "prod", "--format", "table")
	if err != nil || !strings.Contains(outTable, "OOMKilled") || !strings.Contains(outTable, "[tier0-local]") {
		t.Fatalf("health --format table unexpected: err=%v out=%s", err, outTable)
	}
	if _, err := h.run(cfgDir, "health", "--format", "xml"); err == nil {
		t.Fatalf("expected unsupported format error")
	}

	// 2. upgrade-check
	outUp, err := h.run(cfgDir, "upgrade-check", "-n", "prod", "--target-version", "v1.35", "--format", "table")
	if err != nil || !strings.Contains(outUp, "Kubelet Version Skew") || !strings.Contains(outUp, "Target v1.35") {
		t.Fatalf("upgrade-check unexpected: err=%v out=%s", err, outUp)
	}

	// 3. perf
	outPerf, err := h.run(cfgDir, "perf", "checkout-api", "-n", "prod", "--format", "table")
	if err != nil || !strings.Contains(outPerf, "35.0%") {
		t.Fatalf("perf unexpected: err=%v out=%s", err, outPerf)
	}

	// 4. diagnose (Tier 0)
	outDiag, err := h.run(cfgDir, "diagnose", "deployment/checkout-api", "-n", "prod", "--format", "md")
	if err != nil || !strings.Contains(outDiag, "Diagnosis:") {
		t.Fatalf("diagnose unexpected: err=%v out=%s", err, outDiag)
	}

	// 5. ask --airgapped with local Ollama: real Nodes table + narrative, no health fallback
	outAsk, err := h.run(cfgDir, "ask", "list", "all", "nodes", "--airgapped", "--session", "sess-cli-1", "--format", "table")
	if err != nil {
		t.Fatalf("ask --airgapped failed: %v\n%s", err, outAsk)
	}
	for _, want := range []string{"NAME", "STATUS", "ROLES", "VERSION", "node-1", "node-old", "v1.30.1", "Two nodes", "[system2-deep | openai-compat/gemma-4-26b-a4b-it]"} {
		if !strings.Contains(outAsk, want) {
			t.Errorf("ask table output missing %q:\n%s", want, outAsk)
		}
	}
	if strings.Contains(outAsk, "Cluster Health") {
		t.Fatalf("ask must not fall back to a health report:\n%s", outAsk)
	}
	outAskJSON, err := h.run(cfgDir, "ask", "list all nodes", "--format", "json")
	if err != nil {
		t.Fatalf("ask json failed: %v\n%s", err, outAskJSON)
	}
	var askView engine.ViewSpec
	if err := json.Unmarshal([]byte(outAskJSON), &askView); err != nil || askView.Kind != engine.ViewDynamicTable || len(askView.Columns) != 7 || askView.Columns[0].Name != "NAME" || askView.Tier != engine.TierSystem2Deep {
		t.Fatalf("ask JSON unexpected: err=%v view=%+v", err, askView)
	}
	if strings.Contains(askView.Subtitle, "[system2-deep") {
		t.Fatalf("JSON subtitle must stay untouched: %q", askView.Subtitle)
	}

	// 6. models --check (live probe) and --check=false (offline listing)
	outModels, err := h.run(cfgDir, "models", "--check", "--airgapped", "--format", "json")
	if err != nil {
		t.Fatalf("models --check failed: %v\n%s", err, outModels)
	}
	var mh []engine.ModelHealth
	if err := json.Unmarshal([]byte(outModels), &mh); err != nil || len(mh) != 2 || !mh[0].Healthy {
		t.Fatalf("models --check JSON unexpected: err=%v mh=%+v", err, mh)
	}
	outModelsNoCheck, err := h.run(cfgDir, "models", "--check=false", "--airgapped", "--format", "table")
	if err != nil || !strings.Contains(outModelsNoCheck, "configured (not probed)") {
		t.Fatalf("models --check=false unexpected: err=%v out=%s", err, outModelsNoCheck)
	}

	// 7. undo (--dry-run succeeds; without --dry-run/--yes errors; --yes under --readonly denied by PolicyGate)
	outUndoDry, err := h.run(cfgDir, "undo", "aud-test-1", "--dry-run", "--format", "table")
	if err != nil || !strings.Contains(outUndoDry, "Undo Rollback Preview") {
		t.Fatalf("undo --dry-run failed: err=%v out=%s", err, outUndoDry)
	}
	if _, err := h.run(cfgDir, "undo", "aud-test-1"); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("expected undo without --dry-run/--yes to require confirmation, got %v", err)
	}
	if _, err := h.run(cfgDir, "undo", "aud-test-1", "--yes", "--readonly"); err == nil || !strings.Contains(strings.ToLower(err.Error()), "readonly") {
		t.Fatalf("expected undo --yes under --readonly to be denied by PolicyGate, got %v", err)
	}
}

func TestCLIAskFailsFastWithoutSystem2Profile(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	emptyCfg := writeKaisYAML(t, filepath.Join(h.tmp, "empty"), "")
	out, err := h.run(emptyCfg, "ask", "list all nodes")
	if err == nil || !strings.Contains(err.Error(), "no AI model configured") {
		t.Fatalf("ask without AI config err = %v", err)
	}
	if strings.Contains(out, "Cluster Health") {
		t.Fatalf("ask without AI must not emit a health report: %s", out)
	}

	s1Only := writeKaisYAML(t, filepath.Join(h.tmp, "s1only"), `apiVersion: kais.io/v1alpha1
ai:
  system1Profile: s1
  profiles:
    s1:
      provider: gemini-decision
      model: gemini-decision-1
      baseURL: http://127.0.0.1:1
`)
	if _, err := h.run(s1Only, "ask", "list all nodes"); err == nil || !strings.Contains(err.Error(), "no AI model configured") {
		t.Fatalf("ask with S1-only config err = %v", err)
	}
	if _, err := h.run(emptyCfg, "diagnose", "deployment/checkout-api", "--deep"); err == nil || !strings.Contains(err.Error(), "no AI model configured") {
		t.Fatalf("diagnose --deep without AI err = %v", err)
	}
}

func TestCLIAskSurfacesMisconfiguredSystem2Profile(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	h := newHarness(t)
	badCloud := writeKaisYAML(t, filepath.Join(h.tmp, "badcloud"), `apiVersion: kais.io/v1alpha1
ai:
  system2Profile: cloud
  profiles:
    cloud:
      provider: openai-compat
      model: gemma-4-26b-a4b-it
      baseURL: https://api.example.com/v1
      apiKeyEnv: KAIS_TEST_UNSET_KEY_FOR_CLI
`)
	if _, err := h.run(badCloud, "ask", "list all nodes"); err == nil || !strings.Contains(err.Error(), "API key") {
		t.Fatalf("misconfigured System 2 profile must surface init error, got %v", err)
	}
}

func TestCLICtxListSwitchAndFallbackRules(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	cfgDir := writeKaisYAML(t, filepath.Join(h.tmp, "cfg"), `apiVersion: kais.io/v1alpha1
policy:
  defaultMode: observe
  contextOverrides:
    staging-gke: propose
`)

	out, err := h.run(cfgDir, "ctx")
	if err != nil {
		t.Fatalf("ctx: %v\n%s", err, out)
	}
	for _, want := range []string{"ACTIVE", "CONTEXT", "CLUSTER", "POLICY", "staging-gke", "gke-prod", "propose", "observe", "*"} {
		if !strings.Contains(out, want) {
			t.Errorf("ctx output missing %q:\n%s", want, out)
		}
	}

	outJSON, err := h.run(cfgDir, "ctx", "prod-gke", "--format", "json")
	if err != nil {
		t.Fatalf("ctx prod-gke: %v\n%s", err, outJSON)
	}
	var v engine.ViewSpec
	if err := json.Unmarshal([]byte(outJSON), &v); err != nil {
		t.Fatalf("ctx json must be pure JSON: %v\n%s", err, outJSON)
	}
	if !strings.Contains(v.Subtitle, "not modified") || len(v.Rows) != 2 || v.Rows[0].Cells[1] != "prod-gke" || v.Rows[0].Cells[0] != "*" {
		t.Fatalf("unexpected ctx switch view: %+v", v)
	}

	if _, err := h.run(cfgDir, "ctx", "ghost"); err == nil || !strings.Contains(err.Error(), "prod-gke, staging-gke") {
		t.Fatalf("ctx ghost err = %v", err)
	}
	if _, err := h.run(cfgDir, "ctx", "a", "b"); err == nil {
		t.Fatalf("ctx must accept at most one argument")
	}

	unset := newHarness(t)
	unset.ctxFactory = func(_, _ string) (engine.ContextManager, error) {
		return k8s.NewStaticContextManager("", k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: newCLIFixture()}), nil
	}
	if out, err := unset.run(cfgDir, "ctx"); err != nil || !strings.Contains(out, "dev-gke") {
		t.Fatalf("ctx with unset current-context: err=%v out=%s", err, out)
	}

	inCluster := newHarness(t)
	inCluster.ctxFactory = func(_, _ string) (engine.ContextManager, error) { return nil, k8s.ErrNoLocalContexts }
	if out, err := inCluster.run(cfgDir, "health", "--format", "json"); err != nil || !strings.Contains(out, "\"health\"") {
		t.Fatalf("health must fall back to in-cluster reader on ErrNoLocalContexts: err=%v out=%s", err, out)
	}
	if _, err := inCluster.run(cfgDir, "ctx"); !errors.Is(err, k8s.ErrNoLocalContexts) {
		t.Fatalf("ctx must never fall back to in-cluster config, got %v", err)
	}
	if _, err := inCluster.run(cfgDir, "--context", "prod-gke", "health"); !errors.Is(err, k8s.ErrNoLocalContexts) {
		t.Fatalf("explicit --context must not silently fall back to in-cluster config, got %v", err)
	}

	badFlag := newHarness(t)
	badFlag.ctxFactory = func(_, ctxName string) (engine.ContextManager, error) {
		return nil, fmt.Errorf("kube context %q is not configured in local kubeconfig", ctxName)
	}
	if _, err := badFlag.run(cfgDir, "--context", "ghost", "health"); err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("invalid --context must surface error, got %v", err)
	}

	legacy := newHarness(t)
	legacy.ctxFactory = nil
	if out, err := legacy.run(cfgDir, "health", "--format", "json"); err != nil || !strings.Contains(out, "\"health\"") {
		t.Fatalf("legacy readerFactory path: err=%v out=%s", err, out)
	}
	none := newHarness(t)
	none.ctxFactory, none.rdFactory = nil, nil
	if _, err := none.run(cfgDir, "health"); err == nil {
		t.Fatalf("expected error without any cluster access factory")
	}
}

func TestRenderViewSpecLogGraphAndDiffViews(t *testing.T) {
	t.Parallel()

	logView := engine.FormatLogAnomalyView(&engine.LogAnomalyReport{
		Target: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-1"}, TotalLines: 120, ErrorLines: 6,
		ErrorRatePerMin: 1.5, P50Ms: 20, P95Ms: 412, P99Ms: 900,
		Clusters: []engine.LogAnomalyCluster{{Signature: "status=503", Count: 6, SampleLine: "ERROR status=503 latency_ms=412"}},
	}, engine.TierSystem2Deep, "anthropic/claude-opus-5-5", nil)
	logView.Narrative = "5xx spike"
	graphView := engine.FormatGraphView(&engine.BlastRadiusView{
		Root:        engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"},
		Direction:   "top-down",
		Nodes:       []engine.GraphNode{{ID: "a"}, {ID: "b"}},
		Edges:       []engine.GraphEdge{{From: "a", To: "b", Relation: "owns"}},
		Affected:    []engine.ResourceRef{{Version: "v1", Resource: "services", Namespace: "prod", Name: "api-svc"}},
		PDBBlockers: []engine.ResourceRef{{Group: "policy", Version: "v1", Resource: "poddisruptionbudgets", Namespace: "prod", Name: "api-pdb"}},
	}, engine.TierLocalFast, "tier0-local", nil)
	diffView := &engine.ViewSpec{
		Kind: engine.ViewDiffConfirmation, Title: "Dry-Run Patch Preview", Tier: engine.TierSystem2Deep,
		DiffPreview: &engine.PatchPreview{UnifiedDiff: "- replicas: 2\n+ replicas: 3\n"},
	}

	for _, format := range []string{"table", "md"} {
		var buf bytes.Buffer
		for _, v := range []*engine.ViewSpec{logView, graphView, diffView} {
			if err := renderViewSpec(&buf, v, format); err != nil {
				t.Fatalf("render %s: %v", format, err)
			}
		}
		out := buf.String()
		for _, want := range []string{"120", "412", "status=503", "ERROR status=503 latency_ms=412", "top-down", "prod/api-svc", "prod/api-pdb", "+ replicas: 3", "5xx spike", "anthropic/claude-opus-5-5"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s render missing %q:\n%s", format, want, out)
			}
		}
		if !strings.Contains(out, "[tier0-local]") || strings.Contains(out, "[tier0-local | tier0-local]") {
			t.Errorf("%s render must deduplicate routing metadata:\n%s", format, out)
		}
	}
	if got := routingMeta(&engine.ViewSpec{}); got != "" {
		t.Errorf("routingMeta for empty view = %q", got)
	}
	if err := renderModelHealth(&bytes.Buffer{}, nil, "xml"); err == nil {
		t.Errorf("expected unsupported format error from renderModelHealth")
	}
}

func TestCLIDashCockpitsAndFormats(t *testing.T) {
	t.Parallel()

	rd := newCLIFixture()
	rd.docs[engine.GVRServices] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "Service",
		Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "pay-svc"},
		Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"app": "checkout-api"}}},
	}}
	rd.docs[engine.GVRNetworkPolicies] = []engine.ResourceDoc{{
		APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy",
		Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies", Namespace: "prod", Name: "deny-all"},
		Raw: map[string]any{"spec": map[string]any{"podSelector": map[string]any{"matchLabels": map[string]any{"app": "checkout-api"}}, "policyTypes": []any{"Egress"}}},
	}}

	h := newHarness(t)
	h.ctxFactory = func(_, _ string) (engine.ContextManager, error) {
		return k8s.NewStaticContextManager("staging-gke",
			k8s.StaticContext{Name: "staging-gke", Cluster: "gke-staging", Reader: rd},
		), nil
	}

	cfgDir := writeKaisYAML(t, filepath.Join(t.TempDir(), "cfg"), "apiVersion: kais.io/v1alpha1\n")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"dash", "sre", "--format", "json"}, `"kind": "sre"`},
		{[]string{"dash", "compute", "-n", "prod", "--format", "table"}, "WORKLOAD"},
		{[]string{"dash", "topo", "--bottom-up", "--format", "md"}, "## Cockpit KPIs"},
		{[]string{"dash", "net", "-n", "prod", "--format", "json"}, `"kind": "net"`},
	} {
		out, err := h.run(cfgDir, tc.args...)
		if err != nil {
			t.Fatalf("kais-cli %v failed: %v\nout=%s", tc.args, err, out)
		}
		if !strings.Contains(out, tc.want) {
			t.Errorf("kais-cli %v missing %q:\n%s", tc.args, tc.want, out)
		}
	}

	if _, err := h.run(cfgDir, "dash", "bogus"); err == nil {
		t.Fatalf("expected error on unknown dash subcommand")
	}
}

func TestCLIAuditAndUndoListSucceedOfflineWithoutKubeconfig(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	// Force cluster resolution failure (no kubeconfig and no in-cluster fallback).
	h.ctxFactory = func(string, string) (engine.ContextManager, error) {
		return nil, errors.New("no kubeconfig available")
	}
	h.rdFactory = func(string, string) (engine.ClusterReader, string, error) {
		return nil, "", errors.New("in-cluster unavailable")
	}

	store := policy.NewAuditStore(h.auditPath)
	_ = store.Append(policy.AuditRecord{
		ID: "aud-offline-1", Context: "staging-gke", Action: "patch", Decision: "applied",
		Target:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"},
		PreApplyYAML: "spec:\n  replicas: 2\n", Model: "gemini-4-neon",
	})
	cfgDir := writeKaisYAML(t, filepath.Join(h.tmp, "cfg-offline"), "apiVersion: kais.io/v1alpha1\n")

	for _, args := range [][]string{
		{"audit", "--format", "table"},
		{"audit", "--format", "json"},
		{"undo", "--list", "--format", "table"},
		{"undo", "--list", "--format", "md"},
	} {
		out, err := h.run(cfgDir, args...)
		if err != nil {
			t.Fatalf("offline kais-cli %v failed: %v\nout=%s", args, err, out)
		}
		if !strings.Contains(out, "aud-offline-1") {
			t.Errorf("offline kais-cli %v missing aud-offline-1:\n%s", args, out)
		}
	}

	// Reject extra args on audit and invalid undo flag combos / argument smuggling.
	for _, bad := range [][]string{
		{"audit", "extra"},
		{"undo"},
		{"undo", "--list", "aud-offline-1"},
		{"undo", "--list", "--dry-run"},
		{"undo", "--list", "--yes"},
		{"undo", "aud-offline-1", "--dry-run", "--yes"},
		{"undo", "--", "-flag-id", "--yes"},
		{"undo", "aud-1 --dry-run", "--yes"},
		{"undo", "   ", "--yes"},
	} {
		if _, err := h.run(cfgDir, bad...); err == nil {
			t.Errorf("expected validation error for kais-cli %v", bad)
		}
	}
}

func TestCLIWithScrubberAndUndoFormatOutcome(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	store := policy.NewAuditStore(h.auditPath)
	_ = store.Append(policy.AuditRecord{
		ID: "aud-custom-1", Context: "staging-gke", Action: "patch", Decision: "applied",
		Target:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"},
		PreApplyYAML: "spec:\n  replicas: 2\n  note: CORP_TOK_998877\n",
	})
	_ = store.Append(policy.AuditRecord{
		ID: "aud-clean-1", Context: "staging-gke", Action: "patch", Decision: "applied",
		Target:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"},
		PreApplyYAML: "spec:\n  replicas: 2\n",
	})
	cfgDir := writeKaisYAML(t, filepath.Join(h.tmp, "cfg-scrub"), `apiVersion: kais.io/v1alpha1
policy:
  defaultMode: observe
  contextOverrides:
    staging-gke: propose
redaction:
  customPatterns:
    - "CORP_TOK_[0-9]{6}"
`)

	// Custom pattern must cause PolicyGate to reject aud-custom-1 snapshot as secret-in-snapshot!
	if _, err := h.run(cfgDir, "undo", "aud-custom-1", "--dry-run"); err == nil {
		t.Fatalf("expected PolicyGate wired with custom Scrubber to reject custom secret snapshot")
	}

	// Clean undo --dry-run (md) and undo --yes (table) render Outcome and Audit ID cleanly.
	mdOut, err := h.run(cfgDir, "undo", "aud-clean-1", "--dry-run", "--format", "md")
	if err != nil {
		t.Fatalf("undo --dry-run --format md failed: %v\nout=%s", err, mdOut)
	}
	if !strings.Contains(mdOut, "**Outcome**: `rollback-preview`") || !strings.Contains(mdOut, "**Audit ID**: `aud-clean-1`") {
		t.Errorf("undo --dry-run md output missing Outcome/Audit ID:\n%s", mdOut)
	}

	out, err := h.run(cfgDir, "undo", "aud-clean-1", "--yes", "--format", "table")
	if err != nil {
		t.Fatalf("undo --yes failed: %v\nout=%s", err, out)
	}
	if !strings.Contains(out, "Outcome:") || !strings.Contains(out, "rollback-applied") || !strings.Contains(out, "Audit ID:") {
		t.Errorf("undo --yes table output missing Outcome/Audit ID:\n%s", out)
	}
}

// TestHelperCLIMCPStdioServer runs as a hermetic local stdio MCP server subprocess when
// GO_WANT_CLI_MCP_HELPER=1 is passed via envFrom. Calls os.Exit(0) in helper mode so
// Go's test runner never pollutes JSON-RPC stdout.
func TestHelperCLIMCPStdioServer(_ *testing.T) {
	if os.Getenv("GO_WANT_CLI_MCP_HELPER") != "1" {
		return
	}
	go func() {
		time.Sleep(20 * time.Second)
		os.Exit(0)
	}()

	var pidFile string
	for i := 0; i < len(os.Args); i++ {
		if os.Args[i] == "--pid-file" && i+1 < len(os.Args) {
			pidFile = os.Args[i+1]
		}
	}
	if pidFile != "" {
		_ = os.WriteFile(pidFile, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o600) //nolint:gosec // test helper writes pid file from explicit test arg
	}

	writeJSON := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = os.Stdout.Write(append(b, '\n'))
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(scanner.Bytes(), &msg) != nil {
			continue
		}
		switch msg.Method {
		case "initialize":
			writeJSON(map[string]any{
				"jsonrpc": "2.0", "id": msg.ID,
				"result": map[string]any{"protocolVersion": "2025-03-26"},
			})
		case "tools/list":
			writeJSON(map[string]any{
				"jsonrpc": "2.0", "id": msg.ID,
				"result": map[string]any{
					"tools": []any{map[string]any{"name": "query_range", "description": "PromQL query"}},
				},
			})
		}
	}
	os.Exit(0)
}

func TestCLIMCPWarningsToStderrKeepJSONCleanAndFormatWarnings(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	ollama := newMockOllama(t)
	badMCP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("mcp upstream error"))
	}))
	defer badMCP.Close()

	// 1. Default unconfigured DeveloperKnowledge emits zero stderr warnings and valid JSON stdout.
	cleanDir := writeKaisYAML(t, filepath.Join(h.tmp, "clean-mcp"), `apiVersion: kais.io/v1alpha1
ai:
  system2Profile: local
  profiles:
    local:
      provider: openai-compat
      model: gemma-4-26b-a4b-it
      baseURL: `+ollama.URL+`
mcp:
  developerKnowledge:
    enabled: true
    apiKeyEnv: TEST_UNSET_DK_CLI_KEY
`)
	cleanOut, cleanErr, err := h.runSplit(cleanDir, "ask", "list all nodes", "--format", "json")
	if err != nil {
		t.Fatalf("clean ask json failed: %v\nstderr=%s", err, cleanErr)
	}
	if strings.TrimSpace(cleanErr) != "" {
		t.Fatalf("default unconfigured DeveloperKnowledge must emit empty stderr, got %q", cleanErr)
	}
	var cleanView engine.ViewSpec
	if err := json.Unmarshal([]byte(cleanOut), &cleanView); err != nil {
		t.Fatalf("clean stdout must be valid JSON: %v\nout=%s", err, cleanOut)
	}

	// 2. Explicit user MCP startup + discovery warnings route startup warning to stderr, keep JSON stdout valid with "warnings", and render in table/md.
	warnDir := writeKaisYAML(t, filepath.Join(h.tmp, "warn-mcp"), `apiVersion: kais.io/v1alpha1
ai:
  system2Profile: local
  profiles:
    local:
      provider: openai-compat
      model: gemma-4-26b-a4b-it
      baseURL: `+ollama.URL+`
mcp:
  developerKnowledge:
    enabled: false
  servers:
    - name: pd-missing
      preset: pagerduty
      url: http://127.0.0.1:19992/mcp
      apiKeyEnv: TEST_UNSET_PD_CLI_KEY
    - name: prom-down
      preset: prometheus
      url: `+badMCP.URL+`
`)
	jsonOut, stderrOut, err := h.runSplit(warnDir, "ask", "list all nodes", "--format", "json")
	if err != nil {
		t.Fatalf("warn ask json failed: %v\nstderr=%s", err, stderrOut)
	}
	if !strings.Contains(stderrOut, "pd-missing") {
		t.Fatalf("expected explicit MCP startup warning on stderr, got %q", stderrOut)
	}
	var warnView engine.ViewSpec
	if err := json.Unmarshal([]byte(jsonOut), &warnView); err != nil {
		t.Fatalf("JSON stdout must remain valid when MCP warnings exist: %v\nout=%s", err, jsonOut)
	}
	if len(warnView.Warnings) < 2 {
		t.Fatalf("expected startup + discovery warnings in JSON ViewSpec.Warnings, got %v", warnView.Warnings)
	}

	tableOut, _, err := h.runSplit(warnDir, "ask", "list all nodes", "--format", "table")
	if err != nil {
		t.Fatalf("warn ask table failed: %v", err)
	}
	if !strings.Contains(tableOut, "Warnings:") || !strings.Contains(tableOut, "pd-missing") {
		t.Fatalf("table output missing Warnings section:\n%s", tableOut)
	}

	mdOut, _, err := h.runSplit(warnDir, "ask", "list all nodes", "--format", "md")
	if err != nil {
		t.Fatalf("warn ask md failed: %v", err)
	}
	if !strings.Contains(mdOut, "## Warnings") || !strings.Contains(mdOut, "pd-missing") {
		t.Fatalf("markdown output missing Warnings section:\n%s", mdOut)
	}
}

func TestCLIClosesStdioMCPSubprocessOnExit(t *testing.T) {
	// Non-parallel because we set GO_WANT_CLI_MCP_HELPER via t.Setenv.
	t.Setenv("GO_WANT_CLI_MCP_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	h := newHarness(t)
	ollama := newMockOllama(t)
	pidFile := filepath.Join(h.tmp, "cli-mcp.pid")
	t.Cleanup(func() {
		if raw, err := os.ReadFile(pidFile); err == nil { //nolint:gosec // test cleans up helper pid file
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 0 {
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
			}
		}
	})

	cfgDir := writeKaisYAML(t, filepath.Join(h.tmp, "stdio-cli"), fmt.Sprintf(`apiVersion: kais.io/v1alpha1
ai:
  system2Profile: local
  profiles:
    local:
      provider: openai-compat
      model: gemma-4-26b-a4b-it
      baseURL: %s
mcp:
  developerKnowledge:
    enabled: false
  servers:
    - name: prom-stdio
      preset: prometheus
      transport: stdio
      command: %q
      args: ["-test.run=^TestHelperCLIMCPStdioServer$", "--", "--pid-file", %q]
      envFrom: ["GO_WANT_CLI_MCP_HELPER"]
`, ollama.URL, exe, pidFile))

	stdout, stderr, err := h.runSplit(cfgDir, "ask", "list all nodes", "--format", "json")
	if err != nil {
		t.Fatalf("kais-cli ask with stdio MCP failed: %v\nstderr=%s\nstdout=%s", err, stderr, stdout)
	}
	rawPID, err := os.ReadFile(pidFile) //nolint:gosec // test reads temp helper pid file
	if err != nil {
		t.Fatalf("expected stdio helper subprocess to spawn and write %s: %v", pidFile, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid helper pid %q: %v", string(rawPID), err)
	}

	deadline := time.Now().Add(2 * time.Second)
	alive := true
	for time.Now().Before(deadline) {
		proc, fErr := os.FindProcess(pid)
		if fErr != nil {
			alive = false
			break
		}
		if sigErr := proc.Signal(syscall.Signal(0)); sigErr != nil {
			alive = false
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if alive {
		t.Fatalf("stdio MCP subprocess pid=%d was NOT reaped when kais-cli exited", pid)
	}
}

type cliHITLReader struct {
	*cliFakeReader
	mu             sync.Mutex
	rv             string
	hasPDB         bool
	pdbDisruptions int64
	rolloutReady   bool
	applyCalls     atomic.Int32
	watchBlocks    chan struct{}
	onWatchPoll    func(poll int)
	watchPolls     atomic.Int32
}

func newCLIHITLReader() *cliHITLReader {
	return &cliHITLReader{
		cliFakeReader: newCLIFixture(),
		rv:            "42",
		rolloutReady:  true,
	}
}

func (r *cliHITLReader) Get(ctx context.Context, gvr engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
	r.mu.Lock()
	rv := r.rv
	ready := r.rolloutReady
	blockCh := r.watchBlocks
	onPoll := r.onWatchPoll
	applied := r.applyCalls.Load() > 0
	r.mu.Unlock()

	if applied && gvr == engine.GVRDeployments {
		n := int(r.watchPolls.Add(1))
		if onPoll != nil {
			onPoll(n)
		}
		if blockCh != nil {
			select {
			case <-blockCh:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	if gvr == engine.GVRDeployments {
		avail := int64(2)
		if !ready {
			avail = 0
		}
		return &engine.ResourceDoc{
			APIVersion: "apps/v1",
			Kind:       "Deployment",
			Version:    rv,
			Ref:        engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: ns, Name: name},
			Labels:     map[string]string{"app": name},
			Raw: map[string]any{
				"apiVersion": "apps/v1",
				"kind":       "Deployment",
				"metadata":   map[string]any{"name": name, "namespace": ns, "resourceVersion": rv, "generation": int64(2)},
				"spec": map[string]any{
					"replicas": int64(2),
					"selector": map[string]any{"matchLabels": map[string]any{"app": name}},
					"template": map[string]any{"metadata": map[string]any{"labels": map[string]any{"app": name}}},
				},
				"status": map[string]any{
					"observedGeneration":  int64(2),
					"replicas":            int64(2),
					"updatedReplicas":     int64(2),
					"readyReplicas":       avail,
					"availableReplicas":   avail,
					"unavailableReplicas": int64(2) - avail,
				},
			},
		}, nil
	}
	return r.cliFakeReader.Get(ctx, gvr, ns, name)
}

func (r *cliHITLReader) List(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	if gvr == engine.GVRPodDisruptionBudgets {
		r.mu.Lock()
		hasPDB := r.hasPDB
		disruptions := r.pdbDisruptions
		r.mu.Unlock()
		if !hasPDB {
			return nil, nil
		}
		return []engine.ResourceDoc{{
			Ref:  engine.ResourceRef{Group: "policy", Version: "v1", Resource: "poddisruptionbudgets", Namespace: opts.Namespace, Name: "checkout-pdb"},
			Kind: "PodDisruptionBudget",
			Raw: map[string]any{
				"metadata": map[string]any{"name": "checkout-pdb", "namespace": opts.Namespace},
				"spec":     map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "checkout-api"}}},
				"status": map[string]any{
					"disruptionsAllowed": disruptions,
					"currentHealthy":     int64(2),
					"desiredHealthy":     int64(2),
					"expectedPods":       int64(2),
				},
			},
		}}, nil
	}
	return r.cliFakeReader.List(ctx, gvr, opts)
}

func (r *cliHITLReader) ApplyPatch(_ context.Context, gvr engine.GVR, ns, name string, _ []byte, _ engine.PatchType) (*engine.ResourceDoc, error) {
	r.applyCalls.Add(1)
	r.mu.Lock()
	r.rv = "43"
	r.mu.Unlock()
	return &engine.ResourceDoc{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
		Version:    "43",
		Ref:        engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
		Raw:        map[string]any{"metadata": map[string]any{"name": name, "namespace": ns, "resourceVersion": "43", "generation": int64(2)}},
	}, nil
}

func newMockHITLOpenAI(t *testing.T) *httptest.Server {
	t.Helper()
	const patchArgsJSON = `{"namespace":"prod","resource":"deployments","name":"checkout-api","patchJson":"{\"spec\":{\"replicas\":4}}"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chat-hitl",
			"choices": []any{map[string]any{
				"index":         0,
				"finish_reason": "stop",
				"message": map[string]any{
					"role":    "assistant",
					"content": "",
					"tool_calls": []any{map[string]any{
						"id":   "call_cli_patch_1",
						"type": "function",
						"function": map[string]any{
							"name":      "apply_resource_patch",
							"arguments": patchArgsJSON,
						},
					}},
				},
			}},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCLIHITLFlagsScopeGuardPromptsSIGINTFormatAndExitCodes(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	patchSrv := newMockHITLOpenAI(t)
	cfgDir := writeKaisYAML(t, filepath.Join(tmp, "cfg"), `apiVersion: kais.io/v1alpha1
policy:
  defaultMode: observe
  contextOverrides:
    staging-gke: propose
ai:
  system2Profile: local
  profiles:
    local:
      provider: openai-compat
      model: gemma-4-26b-a4b-it
      baseURL: `+patchSrv.URL+`/v1
`)

	runHITL := func(
		ctx context.Context,
		rd *cliHITLReader,
		in io.Reader,
		tty bool,
		stopFn func(),
		args ...string,
	) (string, string, error) {
		var outBuf, errBuf bytes.Buffer
		deps := cliDeps{
			stdin:               in,
			stdout:              &outBuf,
			stderr:              &errBuf,
			auditPath:           filepath.Join(tmp, fmt.Sprintf("audit-%d.jsonl", time.Now().UnixNano())),
			sessionDir:          filepath.Join(tmp, fmt.Sprintf("sess-%d", time.Now().UnixNano())),
			isTTY:               func() bool { return tty },
			stopSignal:          stopFn,
			rolloutWatchTimeout: 50 * time.Millisecond,
			rolloutPollInterval: 5 * time.Millisecond,
			contextManagerFactory: func(_, _ string) (engine.ContextManager, error) {
				return k8s.NewStaticContextManager("staging-gke",
					k8s.StaticContext{Name: "staging-gke", Cluster: "gke-staging", Reader: rd},
					k8s.StaticContext{Name: "prod-gke", Cluster: "gke-prod", Reader: rd},
				), nil
			},
		}
		err := runMain(ctx, deps, append([]string{"--config", cfgDir}, args...))
		return outBuf.String(), errBuf.String(), err
	}

	// 1. Flag validation errors fail BEFORE invoking LLM or cluster.
	badCombos := [][]string{
		{"ask", "scale", "--yes", "--no"},
		{"ask", "scale", "--force", "--no"},
		{"ask", "scale", "--force"},
		{"ask", "scale", "--yes", "--readonly"},
		{"ask", "scale", "--format", "xml"},
		{"diagnose", "deployment/checkout-api", "--yes"},
		{"diagnose", "deployment/checkout-api", "--no"},
		{"diagnose", "deployment/checkout-api", "--force"},
	}
	for _, args := range badCombos {
		rd := newCLIHITLReader()
		if _, _, err := runHITL(context.Background(), rd, nil, false, nil, args...); err == nil {
			t.Errorf("expected validation error for args %v", args)
		}
		if rd.applyCalls.Load() != 0 {
			t.Errorf("invalid args %v must execute 0 applies", args)
		}
	}

	// 2. --no rejects cleanly and exits 0 with 0 ApplyPatch calls.
	rdNo := newCLIHITLReader()
	outNo, _, err := runHITL(context.Background(), rdNo, nil, false, nil, "ask", "scale checkout-api", "-n", "prod", "--no", "--format", "table")
	if err != nil || rdNo.applyCalls.Load() != 0 || !strings.Contains(outNo, "rejected") {
		t.Fatalf("--no failed: err=%v apply=%d out=%s", err, rdNo.applyCalls.Load(), outNo)
	}

	// 3. Non-TTY and --format json without --yes/--no fail closed with 0 writes and valid JSON stdout.
	rdJSON := newCLIHITLReader()
	outJSON, _, err := runHITL(context.Background(), rdJSON, nil, true, nil, "ask", "scale checkout-api", "-n", "prod", "--format", "json")
	if err == nil || rdJSON.applyCalls.Load() != 0 {
		t.Fatalf("--format json without --yes/--no must fail closed: err=%v apply=%d", err, rdJSON.applyCalls.Load())
	}
	var rejView engine.ViewSpec
	if jErr := json.Unmarshal([]byte(outJSON), &rejView); jErr != nil || rejView.ConfirmOutcome != "rejected" {
		t.Fatalf("--format json fail-closed must keep stdout pure ViewSpec JSON: jErr=%v view=%+v out=%s", jErr, rejView, outJSON)
	}

	// 4. --yes namespace scope guard: explicit -n other rejects target in prod; -n all allows!
	rdScope := newCLIHITLReader()
	if _, _, err := runHITL(context.Background(), rdScope, nil, false, nil, "ask", "scale checkout-api", "-n", "other", "--yes"); err == nil || rdScope.applyCalls.Load() != 0 {
		t.Fatalf("--yes with mismatched -n must fail closed: err=%v apply=%d", err, rdScope.applyCalls.Load())
	}
	rdAll := newCLIHITLReader()
	outAll, _, err := runHITL(context.Background(), rdAll, nil, false, nil, "ask", "scale checkout-api", "-n", "all", "--yes", "--format", "table")
	if err != nil || rdAll.applyCalls.Load() != 1 || !strings.Contains(outAll, ":undo ") {
		t.Fatalf("--yes with -n all failed: err=%v apply=%d out=%s", err, rdAll.applyCalls.Load(), outAll)
	}

	// 5. --yes refuses PDB blocker without --force, succeeds with --yes --force, and works on diagnose --deep!
	rdPDB := newCLIHITLReader()
	rdPDB.hasPDB = true
	rdPDB.pdbDisruptions = 0
	if _, _, err := runHITL(context.Background(), rdPDB, nil, false, nil, "ask", "scale checkout-api", "-n", "prod", "--yes"); err == nil || rdPDB.applyCalls.Load() != 0 {
		t.Fatalf("--yes without --force must reject PDB blocker: err=%v apply=%d", err, rdPDB.applyCalls.Load())
	}
	outForce, _, err := runHITL(context.Background(), rdPDB, nil, false, nil, "diagnose", "deployment/checkout-api", "-n", "prod", "--deep", "--yes", "--force", "--format", "table")
	if err != nil || rdPDB.applyCalls.Load() != 1 || !strings.Contains(outForce, "applied") {
		t.Fatalf("diagnose --deep --yes --force failed: err=%v apply=%d out=%s", err, rdPDB.applyCalls.Load(), outForce)
	}

	// 6. Interactive TTY with PDB blocker: prompt [f/N] on stderr; plain "y" REJECTS! "f" approves!
	rdTTYPDB := newCLIHITLReader()
	rdTTYPDB.hasPDB = true
	rdTTYPDB.pdbDisruptions = 0
	outY, errY, err := runHITL(context.Background(), rdTTYPDB, strings.NewReader("y\n"), true, nil, "ask", "scale checkout-api", "-n", "prod", "--format", "table")
	if err != nil || rdTTYPDB.applyCalls.Load() != 0 || !strings.Contains(errY, "[f/N]") || !strings.Contains(outY, "rejected") {
		t.Fatalf("plain y on [f/N] must reject: err=%v apply=%d stderr=%s stdout=%s", err, rdTTYPDB.applyCalls.Load(), errY, outY)
	}
	outF, _, err := runHITL(context.Background(), rdTTYPDB, strings.NewReader("f\n"), true, nil, "ask", "scale checkout-api", "-n", "prod", "--format", "table")
	if err != nil || rdTTYPDB.applyCalls.Load() != 1 || !strings.Contains(outF, "applied") {
		t.Fatalf("f on [f/N] must apply: err=%v apply=%d stdout=%s", err, rdTTYPDB.applyCalls.Load(), outF)
	}

	// 7. Interactive TTY EOF fails closed (exits non-zero, 0 applies).
	rdEOF := newCLIHITLReader()
	if _, _, err := runHITL(context.Background(), rdEOF, strings.NewReader(""), true, nil, "ask", "scale checkout-api", "-n", "prod"); err == nil || rdEOF.applyCalls.Load() != 0 {
		t.Fatalf("interactive EOF must fail closed: err=%v apply=%d", err, rdEOF.applyCalls.Load())
	}

	// 8. Interactive TTY 1st SIGINT at prompt rejects cleanly and exits non-zero (pipe closed in t.Cleanup).
	pr, pw := io.Pipe()
	t.Cleanup(func() {
		_ = pr.Close()
		_ = pw.Close()
	})
	promptCtx, promptCancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(30 * time.Millisecond)
		promptCancel()
	}()
	rdSigPrompt := newCLIHITLReader()
	if _, _, err := runHITL(promptCtx, rdSigPrompt, pr, true, nil, "ask", "scale checkout-api", "-n", "prod"); err == nil || rdSigPrompt.applyCalls.Load() != 0 {
		t.Fatalf("SIGINT at prompt must reject & exit non-zero: err=%v apply=%d", err, rdSigPrompt.applyCalls.Load())
	}

	// 9. 1st SIGINT during rollout watch cancels ONLY watch, triggers stopSignal, prints AuditID + :undo hint, and exits 0!
	watchCtx, watchCancel := context.WithCancel(context.Background())
	var stopCalled atomic.Bool
	rdWatchCancel := newCLIHITLReader()
	rdWatchCancel.rolloutReady = false
	rdWatchCancel.watchBlocks = make(chan struct{})
	rdWatchCancel.onWatchPoll = func(poll int) {
		if poll == 1 {
			watchCancel()
		}
	}
	outWC, _, err := runHITL(watchCtx, rdWatchCancel, nil, false, func() { stopCalled.Store(true) }, "ask", "scale checkout-api", "-n", "prod", "--yes", "--format", "table")
	if err != nil || rdWatchCancel.applyCalls.Load() != 1 || !stopCalled.Load() || !strings.Contains(outWC, "cancelled") || !strings.Contains(outWC, ":undo ") {
		t.Fatalf("1st SIGINT during watch must exit 0 with AuditID+:undo and call stopSignal: err=%v apply=%d stop=%v out=%s",
			err, rdWatchCancel.applyCalls.Load(), stopCalled.Load(), outWC)
	}

	// 10. Timed-out rollout renders ViewSpec to stdout AND exits non-zero.
	rdTO := newCLIHITLReader()
	rdTO.rolloutReady = false
	outTO, errTO, err := runHITL(context.Background(), rdTO, nil, false, nil, "ask", "scale checkout-api", "-n", "prod", "--yes", "--format", "table")
	if err == nil || !strings.Contains(outTO, "timed-out") {
		t.Fatalf("timed-out rollout must render ViewSpec and exit non-zero: err=%v out=%s", err, outTO)
	}
	if !strings.Contains(errTO, "rolling out deployment prod/checkout-api") {
		t.Errorf("expected StreamDelta.Status rollout progress on stderr in table mode, got %q", errTO)
	}
	rdJSONApply := newCLIHITLReader()
	outJSONApply, errJSONApply, err := runHITL(context.Background(), rdJSONApply, nil, false, nil, "ask", "scale checkout-api", "-n", "prod", "--yes", "--format", "json")
	if err != nil || strings.Contains(errJSONApply, "rolling out") {
		t.Fatalf("--yes --format json must succeed and suppress rollout status on stderr: err=%v stderr=%q", err, errJSONApply)
	}
	var appliedJSONView engine.ViewSpec
	if jErr := json.Unmarshal([]byte(outJSONApply), &appliedJSONView); jErr != nil || appliedJSONView.ConfirmOutcome != "applied" || appliedJSONView.Rollout == nil || appliedJSONView.Rollout.State != "ready" {
		t.Fatalf("--yes --format json stdout must be pure ViewSpec JSON: jErr=%v view=%+v", jErr, appliedJSONView)
	}

	// 11. Interactive TTY without PDB blocker: "y" approves and "n" rejects cleanly (exit 0).
	rdTTYY := newCLIHITLReader()
	outClearY, errClearY, err := runHITL(context.Background(), rdTTYY, strings.NewReader("y\n"), true, nil, "ask", "scale checkout-api", "-n", "prod", "--format", "table")
	if err != nil || rdTTYY.applyCalls.Load() != 1 || !strings.Contains(errClearY, "[y/N]") || !strings.Contains(outClearY, "applied") {
		t.Fatalf("interactive y when clear failed: err=%v apply=%d stderr=%s stdout=%s", err, rdTTYY.applyCalls.Load(), errClearY, outClearY)
	}
	rdTTYN := newCLIHITLReader()
	outClearN, _, err := runHITL(context.Background(), rdTTYN, strings.NewReader("n\n"), true, nil, "ask", "scale checkout-api", "-n", "prod", "--format", "table")
	if err != nil || rdTTYN.applyCalls.Load() != 0 || !strings.Contains(outClearN, "rejected") {
		t.Fatalf("interactive n when clear failed: err=%v apply=%d stdout=%s", err, rdTTYN.applyCalls.Load(), outClearN)
	}

	// 12. Non-TTY in table format without --yes/--no fails closed with 0 applies.
	rdNonTTY := newCLIHITLReader()
	if _, _, err := runHITL(context.Background(), rdNonTTY, nil, false, nil, "ask", "scale checkout-api", "-n", "prod", "--format", "table"); err == nil || rdNonTTY.applyCalls.Load() != 0 {
		t.Fatalf("non-TTY table without --yes/--no must fail closed: err=%v apply=%d", err, rdNonTTY.applyCalls.Load())
	}

	// 13. --yes starting-context guard: model switches context staging-gke -> prod-gke mid-turn then proposes patch -> --yes refuses!
	var swCalls atomic.Int32
	swSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		step := swCalls.Add(1)
		if step == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "chat-sw-1",
				"choices": []any{map[string]any{
					"index": 0, "finish_reason": "stop",
					"message": map[string]any{
						"role": "assistant", "content": "",
						"tool_calls": []any{map[string]any{
							"id": "call_sw_1", "type": "function",
							"function": map[string]any{"name": "switch_kube_context", "arguments": `{"context":"prod-gke"}`},
						}},
					},
				}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chat-sw-2",
			"choices": []any{map[string]any{
				"index": 0, "finish_reason": "stop",
				"message": map[string]any{
					"role": "assistant", "content": "",
					"tool_calls": []any{map[string]any{
						"id": "call_sw_2", "type": "function",
						"function": map[string]any{"name": "apply_resource_patch", "arguments": `{"namespace":"prod","resource":"deployments","name":"checkout-api","patchJson":"{\"spec\":{\"replicas\":4}}"}`},
					}},
				},
			}},
		})
	}))
	t.Cleanup(swSrv.Close)
	swCfgDir := writeKaisYAML(t, filepath.Join(tmp, "cfg-sw"), `apiVersion: kais.io/v1alpha1
policy:
  defaultMode: observe
  contextOverrides:
    staging-gke: propose
    prod-gke: propose
ai:
  system2Profile: local
  profiles:
    local:
      provider: openai-compat
      model: gemma-4-26b-a4b-it
      baseURL: `+swSrv.URL+`/v1
`)
	rdSw := newCLIHITLReader()
	var swOut, swErr bytes.Buffer
	errSw := runMain(context.Background(), cliDeps{
		stdout:     &swOut,
		stderr:     &swErr,
		auditPath:  filepath.Join(tmp, "audit-sw.jsonl"),
		sessionDir: filepath.Join(tmp, "sess-sw"),
		contextManagerFactory: func(_, _ string) (engine.ContextManager, error) {
			return k8s.NewStaticContextManager("staging-gke",
				k8s.StaticContext{Name: "staging-gke", Cluster: "gke-staging", Reader: rdSw},
				k8s.StaticContext{Name: "prod-gke", Cluster: "gke-prod", Reader: rdSw},
			), nil
		},
	}, []string{"--config", swCfgDir, "ask", "switch and scale", "-n", "prod", "--yes", "--format", "table"})
	if errSw == nil || rdSw.applyCalls.Load() != 0 || !strings.Contains(errSw.Error(), "starting context") {
		t.Fatalf("--yes starting-context drift must refuse: err=%v apply=%d out=%s", errSw, rdSw.applyCalls.Load(), swOut.String())
	}

	// 14. sanitizeCLIStatus strips ANSI CSI/OSC escapes and control chars.
	if got := sanitizeCLIStatus("\x1b[31mrollout\x1b[0m \x1b]0;evil\x07ok\tnow\r\n"); got != "rollout ok now" {
		t.Errorf("sanitizeCLIStatus unexpected: %q", got)
	}
}

func TestCLIFormatRendersRolloutPDBWarningsAndUndoHintAcrossFormats(t *testing.T) {
	t.Parallel()

	view := &engine.ViewSpec{
		Kind:           engine.ViewDiffConfirmation,
		Title:          "Patch APPLIED: prod/checkout-api",
		Subtitle:       "Outcome=applied | audit=aud-fmt-1",
		Tier:           engine.TierSystem2Deep,
		RouterMode:     "gemini/gemini-3-flash",
		AuditID:        "aud-fmt-1",
		ConfirmOutcome: "applied",
		DiffPreview: &engine.PatchPreview{
			UnifiedDiff: "- replicas: 2\n+ replicas: 4\n",
			PDBWarnings: []string{"PDB prod/checkout-pdb blocks disruptions (disruptionsAllowed=0)"},
		},
		Rollout: &engine.RolloutStatus{
			State:             "ready",
			Target:            engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"},
			DesiredReplicas:   4,
			UpdatedReplicas:   4,
			ReadyReplicas:     4,
			AvailableReplicas: 4,
			Generation:        3,
			ObservedGen:       3,
			ElapsedMs:         420,
			Message:           "deployment prod/checkout-api ready (4/4 available)",
		},
		Chips: []engine.ActionChip{{
			Hotkey:  "1",
			Label:   "Undo Dry-Run",
			Command: ":undo aud-fmt-1 --dry-run",
			Tier:    engine.TierLocalFast,
		}},
	}

	for _, format := range []string{"table", "md"} {
		var buf bytes.Buffer
		if err := renderViewSpec(&buf, view, format); err != nil {
			t.Fatalf("renderViewSpec(%s): %v", format, err)
		}
		out := buf.String()
		for _, want := range []string{"checkout-pdb", "disruptionsAllowed=0", "ready", "4/4", ":undo aud-fmt-1 --dry-run"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s format missing %q:\n%s", format, want, out)
			}
		}
	}

	var jsonBuf bytes.Buffer
	if err := renderViewSpec(&jsonBuf, view, "json"); err != nil {
		t.Fatalf("renderViewSpec(json): %v", err)
	}
	var rt engine.ViewSpec
	if err := json.Unmarshal(jsonBuf.Bytes(), &rt); err != nil || rt.Rollout == nil || rt.Rollout.State != "ready" {
		t.Fatalf("json format must stay pure ViewSpec JSON: err=%v rt=%+v", err, rt)
	}
}

func TestCLIVersionFlagAndDepsStdout(t *testing.T) {
	origVersion := version
	t.Cleanup(func() { version = origVersion })

	for _, tc := range []struct {
		name string
		ver  string
		want string
	}{
		{name: "default dev version", ver: origVersion, want: "kais-cli version v0.2.0-dev\n"},
		{name: "injected release version", ver: "v0.2.0", want: "kais-cli version v0.2.0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			version = tc.ver
			var stdout, stderr bytes.Buffer
			err := runMain(context.Background(), cliDeps{
				stdout: &stdout,
				stderr: &stderr,
				contextManagerFactory: func(string, string) (engine.ContextManager, error) {
					t.Fatal("contextManagerFactory must not run on --version")
					return nil, nil
				},
				readerFactory: func(string, string) (engine.ClusterReader, string, error) {
					t.Fatal("readerFactory must not run on --version")
					return nil, "", nil
				},
			}, []string{"--version"})
			if err != nil {
				t.Fatalf("--version returned error: %v", err)
			}
			if stdout.String() != tc.want {
				t.Fatalf("stdout = %q, want %q", stdout.String(), tc.want)
			}
			if stderr.Len() != 0 {
				t.Fatalf("unexpected stderr: %q", stderr.String())
			}
		})
	}
}

func TestCLINSAllAndDashMirrorAllNamespacesColumnVisibility(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	fix := newCLIFixture()
	fix.docs[engine.GVRPods] = append(fix.docs[engine.GVRPods], engine.ResourceDoc{
		APIVersion: "v1", Kind: "Pod",
		Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "staging", Name: "web-2"},
		Raw: map[string]any{"status": map[string]any{"phase": "Running"}},
	})
	h.ctxFactory = func(_, _ string) (engine.ContextManager, error) {
		return k8s.NewStaticContextManager("staging-gke",
			k8s.StaticContext{Name: "staging-gke", Cluster: "gke-staging", Reader: fix},
		), nil
	}
	cfgDir := writeKaisYAML(t, filepath.Join(h.tmp, "cli-ns-scope"), "")

	// Single-NS (-n prod) hides NAMESPACE column.
	outProdJSON, err := h.run(cfgDir, "po", "-n", "prod", "--format", "json")
	if err != nil {
		t.Fatalf("po -n prod failed: %v\n%s", err, outProdJSON)
	}
	var prodView engine.ViewSpec
	if err := json.Unmarshal([]byte(outProdJSON), &prodView); err != nil {
		t.Fatalf("unmarshal po -n prod: %v", err)
	}
	if prodView.Columns[0].Name == "NAMESPACE" {
		t.Errorf("po -n prod must hide NAMESPACE, got %+v", prodView.Columns)
	}

	// -A, -n all, -n -, and omitted -n all show NAMESPACE column.
	for _, args := range [][]string{
		{"po", "-A", "--format", "json"},
		{"po", "-n", "all", "--format", "json"},
		{"po", "-n", "-", "--format", "json"},
		{"po", "--format", "json"},
	} {
		out, err := h.run(cfgDir, args...)
		if err != nil {
			t.Fatalf("%v failed: %v\n%s", args, err, out)
		}
		var v engine.ViewSpec
		if err := json.Unmarshal([]byte(out), &v); err != nil {
			t.Fatalf("unmarshal %v: %v", args, err)
		}
		if len(v.Columns) == 0 || v.Columns[0].Name != "NAMESPACE" {
			t.Errorf("%v must show NAMESPACE column first, got %+v", args, v.Columns)
		}
		if len(v.Rows) != 2 {
			t.Errorf("%v expected 2 pods across namespaces, got %d", args, len(v.Rows))
		}
	}

	// -A combined with explicit -n must fail fast.
	if _, err := h.run(cfgDir, "po", "-A", "-n", "prod"); err == nil {
		t.Errorf("expected -A combined with -n prod to fail")
	}
}

func TestCLITableRightAlignmentSortHeaderAndMarkdownAlignment(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	fix := newCLIFixture()
	fix.docs[engine.GVRServices] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "Service",
		Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "checkout"},
		Raw: map[string]any{"spec": map[string]any{"type": "ClusterIP", "clusterIP": "10.96.0.5"}},
	}}
	fix.docs[engine.GVRPersistentVolumeClaims] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "PersistentVolumeClaim",
		Ref: engine.ResourceRef{Version: "v1", Resource: "persistentvolumeclaims", Namespace: "prod", Name: "data-pvc"},
		Raw: map[string]any{"status": map[string]any{"phase": "Bound", "capacity": map[string]any{"storage": "20Gi"}}},
	}}
	h.ctxFactory = func(_, _ string) (engine.ContextManager, error) {
		return k8s.NewStaticContextManager("staging-gke",
			k8s.StaticContext{Name: "staging-gke", Cluster: "gke-staging", Reader: fix},
		), nil
	}
	cfgDir := writeKaisYAML(t, filepath.Join(h.tmp, "cli-align"), "")
	if err := os.WriteFile(filepath.Join(cfgDir, "views.yaml"), []byte("views:\n  v1/pods:\n    columns:\n      - NAME\n      - RESTARTS\n      - AGE\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Subcommands & get <kind> with --wide --sort --cols
	outTable, err := h.run(cfgDir, "po", "-n", "prod", "--sort", "restarts:desc", "--format", "table")
	if err != nil {
		t.Fatalf("po --sort restarts:desc table failed: %v\n%s", err, outTable)
	}
	if !strings.Contains(outTable, "RESTARTS ▼") {
		t.Errorf("table output missing descending sort indicator 'RESTARTS ▼':\n%s", outTable)
	}
	// Right-aligned numeric value "2" in "RESTARTS ▼" (width 10) must be left-padded with spaces.
	lines := strings.Split(strings.TrimSpace(outTable), "\n")
	var foundPadded bool
	for _, ln := range lines {
		if strings.Contains(ln, "checkout-api-1") && strings.Contains(ln, "         2") {
			foundPadded = true
		}
	}
	if !foundPadded {
		t.Errorf("expected right-aligned space padding for RESTARTS in table:\n%s", outTable)
	}

	// 2. Markdown emits ---: for Align=="right" columns and sort header indicator.
	outMD, err := h.run(cfgDir, "po", "-n", "prod", "--sort", "name:asc", "--format", "md")
	if err != nil {
		t.Fatalf("po md failed: %v\n%s", err, outMD)
	}
	if !strings.Contains(outMD, "NAME ▲") || !strings.Contains(outMD, "| :--- | ---: | ---: |") {
		t.Errorf("markdown missing 'NAME ▲' or ---: right alignment separator:\n%s", outMD)
	}

	// 3. JSON output remains pure ViewSpec JSON without mutating Column.Name with arrows.
	outJSON, err := h.run(cfgDir, "po", "-n", "prod", "--sort", "name:asc", "--format", "json")
	if err != nil {
		t.Fatalf("po json failed: %v", err)
	}
	var jView engine.ViewSpec
	if err := json.Unmarshal([]byte(outJSON), &jView); err != nil {
		t.Fatalf("unmarshal po json: %v", err)
	}
	if jView.Columns[0].Name != "NAME" || jView.TableMeta == nil || jView.TableMeta.Sort == nil || jView.TableMeta.Sort.Column != "NAME" {
		t.Errorf("json ViewSpec corrupted or missing TableMeta.Sort: %+v", jView)
	}

	// 4. Other resource subcommands + get + audit flags.
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"svc", "-n", "prod", "--wide"}, "SELECTOR"},
		{[]string{"pvc", "-n", "prod"}, "data-pvc"},
		{[]string{"get", "deploy", "-n", "prod", "--cols", "NAME,READY"}, "checkout-api"},
		{[]string{"audit", "--wide", "--sort", "action:asc"}, "MODEL"},
	} {
		out, err := h.run(cfgDir, tc.args...)
		if err != nil {
			t.Fatalf("%v failed: %v\n%s", tc.args, err, out)
		}
		if !strings.Contains(out, tc.want) {
			t.Errorf("%v output missing %q:\n%s", tc.args, tc.want, out)
		}
	}
}

type gatewayCLIFakeReader struct {
	*cliFakeReader
	reg *k8s.DiscoveryRegistry
}

func (g *gatewayCLIFakeReader) ResolveGVR(ctx context.Context, short string) (engine.GVR, error) {
	if gvr, err := g.reg.ResolveGVR(ctx, short); err == nil {
		return gvr, nil
	}
	return g.cliFakeReader.ResolveGVR(ctx, short)
}

func TestCLIGatewayAPISubcommandsWideSortColsAndClusterScope(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	fix := newCLIFixture()
	fix.docs[engine.GVRGateways] = []engine.ResourceDoc{{
		APIVersion: "gateway.networking.k8s.io/v1", Kind: "Gateway",
		Ref: engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways", Namespace: "codahive", Name: "codahive"},
		Raw: map[string]any{
			"spec": map[string]any{
				"gatewayClassName": "cilium",
				"listeners":        []any{map[string]any{"name": "https", "protocol": "HTTPS", "port": 443, "hostname": "codahive.io"}},
			},
			"status": map[string]any{
				"addresses":  []any{map[string]any{"value": "34.1.2.3"}},
				"listeners":  []any{map[string]any{"name": "https", "attachedRoutes": 7}},
				"conditions": []any{map[string]any{"type": "Programmed", "status": "True"}},
			},
		},
	}}
	fix.docs[engine.GVRGatewayClasses] = []engine.ResourceDoc{{
		APIVersion: "gateway.networking.k8s.io/v1", Kind: "GatewayClass",
		Ref: engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gatewayclasses", Name: "cilium"},
		Raw: map[string]any{"spec": map[string]any{"controllerName": "io.cilium/gateway-controller"}},
	}}
	fix.docs[engine.GVRHTTPRoutes] = []engine.ResourceDoc{{
		APIVersion: "gateway.networking.k8s.io/v1", Kind: "HTTPRoute",
		Ref: engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes", Namespace: "codahive", Name: "api"},
		Raw: map[string]any{
			"spec": map[string]any{"rules": []any{map[string]any{"matches": []any{}}}},
		},
	}}
	fix.docs[engine.GVRGRPCRoutes] = []engine.ResourceDoc{{
		APIVersion: "gateway.networking.k8s.io/v1", Kind: "GRPCRoute",
		Ref: engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "grpcroutes", Namespace: "codahive", Name: "grpc-svc"},
	}}
	fix.docs[engine.GVRReferenceGrants] = []engine.ResourceDoc{{
		APIVersion: "gateway.networking.k8s.io/v1beta1", Kind: "ReferenceGrant",
		Ref: engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1beta1", Resource: "referencegrants", Namespace: "shared", Name: "allow"},
		Raw: map[string]any{
			"spec": map[string]any{
				"from": []any{map[string]any{"namespace": "codahive", "kind": "HTTPRoute"}},
				"to":   []any{map[string]any{"kind": "Service", "name": "auth"}},
			},
		},
	}}
	gwReader := &gatewayCLIFakeReader{cliFakeReader: fix, reg: k8s.NewDiscoveryRegistry(nil)}
	h.ctxFactory = func(_, _ string) (engine.ContextManager, error) {
		return k8s.NewStaticContextManager("prod-gke", k8s.StaticContext{Name: "prod-gke", Cluster: "gke-prod", Reader: gwReader}), nil
	}
	cfgDir := writeKaisYAML(t, filepath.Join(h.tmp, "cli-gw"), "")

	outGW, err := h.run(cfgDir, "gtw", "-n", "codahive", "--wide", "--sort", "attached-routes:desc")
	if err != nil {
		t.Fatalf("gtw --wide failed: %v\n%s", err, outGW)
	}
	for _, want := range []string{"CLASS", "34.1.2.3", "HTTPS:443", "ATTACHED-ROUTES ▼", "codahive.io"} {
		if !strings.Contains(outGW, want) {
			t.Errorf("gtw output missing %q:\n%s", want, outGW)
		}
	}

	outGC, err := h.run(cfgDir, "gc", "-n", "codahive", "--format", "json")
	if err != nil {
		t.Fatalf("gc json failed: %v\n%s", err, outGC)
	}
	var gcView engine.ViewSpec
	if err := json.Unmarshal([]byte(outGC), &gcView); err != nil {
		t.Fatalf("unmarshal gc json: %v", err)
	}
	if len(gcView.Columns) != 4 || gcView.Columns[0].Name != "NAME" || gcView.Columns[1].Name != "CONTROLLER" {
		t.Errorf("gc -n codahive columns = %+v, want cluster-scoped [NAME CONTROLLER ACCEPTED AGE]", gcView.Columns)
	}

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"httproute", "-n", "codahive", "--format", "md"}, "RULES"},
		{[]string{"grpcroute", "-n", "codahive"}, "grpc-svc"},
		{[]string{"refgrant", "-A"}, "codahive/HTTPRoute"},
		{[]string{"get", "gateways.gateway.networking.k8s.io", "-n", "codahive"}, "codahive"},
	} {
		out, err := h.run(cfgDir, tc.args...)
		if err != nil {
			t.Fatalf("%v failed: %v\n%s", tc.args, err, out)
		}
		if !strings.Contains(out, tc.want) {
			t.Errorf("%v output missing %q:\n%s", tc.args, tc.want, out)
		}
	}
}

type dpv2CLIFakeReader struct {
	*gatewayCLIFakeReader
	dpv2Mu         sync.Mutex
	dpv2Caps       bool
	hubbleDetected bool
	hubbleErr      error
	signals        *engine.NetworkSignals
	signalsErr     error
	flowsSnap      *engine.FlowSnapshot
	flowsErr       error
	lastFlowQuery  engine.FlowQuery
}

func (d *dpv2CLIFakeReader) setSignals(hubbleDetected bool, signals *engine.NetworkSignals) {
	d.dpv2Mu.Lock()
	d.hubbleDetected = hubbleDetected
	d.signals = signals
	d.dpv2Mu.Unlock()
}

func (d *dpv2CLIFakeReader) lastQuery() engine.FlowQuery {
	d.dpv2Mu.Lock()
	defer d.dpv2Mu.Unlock()
	return d.lastFlowQuery
}

func (d *dpv2CLIFakeReader) Capabilities(ctx context.Context) (*engine.ServerCapabilities, error) {
	caps, err := d.gatewayCLIFakeReader.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	d.dpv2Mu.Lock()
	dpv2 := d.dpv2Caps
	d.dpv2Mu.Unlock()
	caps.DataplaneV2 = dpv2
	caps.FQDNNetworkPolicy = dpv2
	caps.NetworkLogging = dpv2
	return caps, nil
}

func (d *dpv2CLIFakeReader) NetworkSignals(context.Context, engine.NetworkSignalsQuery) (*engine.NetworkSignals, error) {
	d.dpv2Mu.Lock()
	sig, err := d.signals, d.signalsErr
	d.dpv2Mu.Unlock()
	if err != nil {
		return nil, err
	}
	if sig != nil {
		return sig, nil
	}
	return &engine.NetworkSignals{Available: false, Source: "unavailable"}, nil
}

func (d *dpv2CLIFakeReader) DetectHubbleRelay(context.Context) (bool, error) {
	d.dpv2Mu.Lock()
	ok, err := d.hubbleDetected, d.hubbleErr
	d.dpv2Mu.Unlock()
	return ok, err
}

func (d *dpv2CLIFakeReader) GetFlows(_ context.Context, q engine.FlowQuery) (*engine.FlowSnapshot, error) {
	d.dpv2Mu.Lock()
	d.lastFlowQuery = q
	snap, err := d.flowsSnap, d.flowsErr
	d.dpv2Mu.Unlock()
	if err != nil {
		return nil, err
	}
	if snap != nil {
		return snap, nil
	}
	return &engine.FlowSnapshot{Available: false, Source: "unavailable"}, nil
}

func TestHealthAnalyzers21CountAndCLIJSON(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	fix := newCLIFixture()
	fix.docs[engine.GVRPods] = append(fix.docs[engine.GVRPods], engine.ResourceDoc{
		APIVersion: "v1", Kind: "Pod",
		Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "kube-system", Name: "anetd-node1"},
		Raw: map[string]any{
			"metadata": map[string]any{"labels": map[string]any{"k8s-app": "anetd"}},
			"spec":     map[string]any{"nodeName": "node-1"},
			"status": map[string]any{
				"phase":      "Running",
				"conditions": []any{map[string]any{"type": "Ready", "status": "True"}},
			},
		},
	})
	rd := &dpv2CLIFakeReader{
		gatewayCLIFakeReader: &gatewayCLIFakeReader{cliFakeReader: fix, reg: k8s.NewDiscoveryRegistry(nil)},
		dpv2Caps:             true,
		hubbleDetected:       true,
	}
	h.ctxFactory = func(_, _ string) (engine.ContextManager, error) {
		return k8s.NewStaticContextManager("prod-gke", k8s.StaticContext{Name: "prod-gke", Cluster: "gke-prod", Reader: rd}), nil
	}
	cfgDir := writeKaisYAML(t, filepath.Join(h.tmp, "cli-h21"), "")

	outJSON, err := h.run(cfgDir, "health", "-n", "prod", "--format", "json")
	if err != nil {
		t.Fatalf("health --format json failed: %v\n%s", err, outJSON)
	}
	var hv engine.ViewSpec
	if err := json.Unmarshal([]byte(outJSON), &hv); err != nil {
		t.Fatalf("unmarshal health JSON: %v", err)
	}
	if hv.Health == nil || len(hv.Health.Analyzers) != 21 {
		t.Fatalf("expected 21 analyzers in health JSON, got %+v", hv.Health)
	}
	seen := make(map[string]bool)
	for _, a := range hv.Health.Analyzers {
		seen[a.Name] = true
	}
	for _, wantName := range []string{
		"anetd_datapath_health", "fqdn_network_policy_audit", "dpv2_observability_readiness", "dpv2_drop_anomaly",
		"accel_hardware_health", "accel_utilization_waste", "accel_scheduling_queue", "ai_workload_runtime",
	} {
		if !seen[wantName] {
			t.Errorf("health JSON missing analyzer %q: %+v", wantName, hv.Health.Analyzers)
		}
	}

	outHelp, err := h.run(cfgDir, "--help")
	if err != nil {
		t.Fatalf("--help failed: %v", err)
	}
	if !strings.Contains(outHelp, "21") {
		t.Errorf("CLI help should advertise 21 health analyzers:\n%s", outHelp)
	}
}

func TestCLIDashNetAndPerfDegradedSources(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	fix := newCLIFixture()
	rd := &dpv2CLIFakeReader{
		gatewayCLIFakeReader: &gatewayCLIFakeReader{cliFakeReader: fix, reg: k8s.NewDiscoveryRegistry(nil)},
		dpv2Caps:             true,
		signals: &engine.NetworkSignals{
			Available:      false,
			Source:         "unavailable",
			DegradedReason: "kube-system pods/proxy denied (Autopilot RBAC); configure MCPPresetPrometheus for GMP PromQL",
		},
	}
	h.ctxFactory = func(_, _ string) (engine.ContextManager, error) {
		return k8s.NewStaticContextManager("autopilot-gke", k8s.StaticContext{Name: "autopilot-gke", Cluster: "gke-auto", Reader: rd}), nil
	}
	cfgDir := writeKaisYAML(t, filepath.Join(h.tmp, "cli-dash-perf"), "")

	for _, fmtName := range []string{"table", "md", "json"} {
		outDash, err := h.run(cfgDir, "dash", "net", "-n", "prod", "--format", fmtName)
		if err != nil {
			t.Fatalf("dash net --format %s failed: %v\n%s", fmtName, err, outDash)
		}
		if !strings.Contains(outDash, "pods/proxy") || !strings.Contains(outDash, "GMP") {
			t.Errorf("dash net (%s) missing Autopilot DegradedSources warning:\n%s", fmtName, outDash)
		}
		outPerf, err := h.run(cfgDir, "perf", "checkout-api", "-n", "prod", "--format", fmtName)
		if err != nil {
			t.Fatalf("perf --format %s failed: %v\n%s", fmtName, err, outPerf)
		}
		if !strings.Contains(outPerf, "pods/proxy") {
			t.Errorf("perf (%s) missing Autopilot DegradedSources:\n%s", fmtName, outPerf)
		}
	}

	// Live eBPF signals with L7 off -> perf renders n/a (L7 off) in table & md, JSON embeds NetworkSignals.
	rd.setSignals(true, &engine.NetworkSignals{
		Available:         true,
		Source:            "anetd-metrics",
		EgressFlowsPerS:   120.5,
		IngressFlowsPerS:  95.0,
		DropRatePerS:      11.2,
		TCPRSTRatePerS:    6.4,
		ConntrackUsagePct: 45.0,
		BPFMapPressurePct: 45.0,
		HealthyAnetdPods:  3,
		TotalAnetdPods:    3,
		ScrapedNodes:      2,
		DNSAvailable:      false,
		HTTPL7Available:   false,
		TopDropReasons:    []engine.DropReasonCount{{Reason: "POLICY_DENIED", Total: 112}},
	})
	for _, fmtName := range []string{"table", "md"} {
		outPerf, err := h.run(cfgDir, "perf", "checkout-api", "-n", "prod", "--format", fmtName)
		if err != nil {
			t.Fatalf("live perf --format %s failed: %v\n%s", fmtName, err, outPerf)
		}
		if !strings.Contains(outPerf, "n/a (L7 off)") || !strings.Contains(outPerf, "11.2/s") {
			t.Errorf("live perf (%s) missing n/a (L7 off) or live drop rate:\n%s", fmtName, outPerf)
		}
	}
	outPerfJSON, err := h.run(cfgDir, "perf", "checkout-api", "-n", "prod", "--format", "json")
	if err != nil || !strings.Contains(outPerfJSON, `"networkSignals"`) || !strings.Contains(outPerfJSON, `"POLICY_DENIED"`) {
		t.Fatalf("live perf json mismatch: err=%v out=%s", err, outPerfJSON)
	}
}

func TestCLIAirgapPropagatesToDirectReader(t *testing.T) {
	t.Setenv("KAIS_HUBBLE_RELAY_ADDR", "hubble.external.example.com:4245")

	// 1. DirectReader in-cluster fallback path (ErrNoLocalContexts triggers rdFactory).
	h := newHarness(t)
	dr := k8s.NewDirectReader(nil, nil, "in-cluster")
	h.ctxFactory = func(_, _ string) (engine.ContextManager, error) {
		return nil, k8s.ErrNoLocalContexts
	}
	h.rdFactory = func(_, _ string) (engine.ClusterReader, string, error) {
		return dr, "in-cluster", nil
	}
	cfgDir := writeKaisYAML(t, filepath.Join(h.tmp, "cli-airgap"), "")

	out, err := h.run(cfgDir, "flows", "--airgapped", "--format", "json")
	if err != nil {
		t.Fatalf("flows --airgapped failed: %v\n%s", err, out)
	}
	var fv engine.ViewSpec
	if err := json.Unmarshal([]byte(out), &fv); err != nil {
		t.Fatalf("unmarshal flows json: %v", err)
	}
	if len(fv.Warnings) == 0 || !strings.Contains(strings.ToLower(fv.Warnings[0]), "airgap") {
		t.Errorf("expected airgap block propagated to DirectReader, got warnings=%+v sub=%q", fv.Warnings, fv.Subtitle)
	}

	// 2. KubeContextManager path propagates cfg.Airgapped from kais.yaml airgapped: true as well.
	kubePath := filepath.Join(h.tmp, "airgap-kubeconfig")
	kubeBody := `apiVersion: v1
kind: Config
current-context: dev
clusters:
- name: dev-c
  cluster:
    server: https://127.0.0.1:6443
    insecure-skip-tls-verify: true
contexts:
- name: dev
  context:
    cluster: dev-c
    user: u
users:
- name: u
  user:
    token: tok
`
	if err := os.WriteFile(kubePath, []byte(kubeBody), 0o600); err != nil {
		t.Fatalf("write kubeconfig: %v", err)
	}
	h2 := newHarness(t)
	h2.ctxFactory = func(kc, ctxOverride string) (engine.ContextManager, error) {
		return k8s.NewKubeContextManager(kc, ctxOverride)
	}
	cfgAirgapYAML := writeKaisYAML(t, filepath.Join(h.tmp, "cli-airgap-yaml"), "apiVersion: kais.io/v1alpha1\nairgapped: true\n")
	out2, err := h2.run(cfgAirgapYAML, "flows", "--kubeconfig", kubePath, "--format", "json")
	if err != nil {
		t.Fatalf("flows airgapped yaml via KubeContextManager failed: %v\n%s", err, out2)
	}
	var fv2 engine.ViewSpec
	if err := json.Unmarshal([]byte(out2), &fv2); err != nil {
		t.Fatalf("unmarshal flows2 json: %v", err)
	}
	if len(fv2.Warnings) == 0 || !strings.Contains(strings.ToLower(fv2.Warnings[0]), "airgap") {
		t.Errorf("expected kais.yaml airgapped:true to propagate through KubeContextManager, got warnings=%+v", fv2.Warnings)
	}
}

func TestCLIDPv2ResourceSubcommandsAndFlowsCLI(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	fix := newCLIFixture()
	fix.docs[engine.GVRFQDNNetworkPolicies] = []engine.ResourceDoc{{
		APIVersion: "networking.gke.io/v1alpha3", Kind: "FQDNNetworkPolicy",
		Ref: engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha3", Resource: "fqdnnetworkpolicies", Namespace: "prod", Name: "allow-stripe"},
		Raw: map[string]any{
			"spec": map[string]any{
				"podSelector": map[string]any{"matchLabels": map[string]any{"app": "checkout"}},
				"egress": []any{
					map[string]any{
						"to":    []any{map[string]any{"fqdns": []any{"api.stripe.com"}}},
						"ports": []any{map[string]any{"protocol": "TCP", "port": 443}},
					},
				},
			},
		},
	}}
	fix.docs[engine.GVRNetworkLoggings] = []engine.ResourceDoc{{
		APIVersion: "networking.gke.io/v1alpha1", Kind: "NetworkLogging",
		Ref: engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha1", Resource: "networkloggings", Name: "default"},
		Raw: map[string]any{
			"spec":   map[string]any{"cluster": map[string]any{"allow": map[string]any{"log": true}, "deny": map[string]any{"log": true}}},
			"status": map[string]any{"conditions": []any{map[string]any{"type": "Error", "status": "False"}}},
		},
	}}
	fix.docs[engine.GVRServiceNetworkEndpointGroups] = []engine.ResourceDoc{{
		APIVersion: "networking.gke.io/v1", Kind: "ServiceNetworkEndpointGroup",
		Ref: engine.ResourceRef{Group: "networking.gke.io", Version: "v1", Resource: "servicenetworkendpointgroups", Namespace: "prod", Name: "pay-neg"},
		Raw: map[string]any{
			"status": map[string]any{
				"networkEndpointGroups": []any{map[string]any{"zones": []any{"us-central1-a"}, "networkEndpointType": "GCE_VM_IP_PORT"}},
				"conditions":            []any{map[string]any{"type": "Synced", "status": "True"}},
			},
		},
	}}
	now := time.Now().UTC()
	rd := &dpv2CLIFakeReader{
		gatewayCLIFakeReader: &gatewayCLIFakeReader{cliFakeReader: fix, reg: k8s.NewDiscoveryRegistry(nil)},
		dpv2Caps:             true,
		flowsSnap: &engine.FlowSnapshot{
			Available: true,
			Source:    "hubble-grpc",
			Flows: []engine.NetworkFlow{
				{Timestamp: now.Add(-2 * time.Second), Verdict: "DROPPED", Direction: "EGRESS", Source: "prod/checkout-api-1", Destination: "api.stripe.com", Protocol: "TCP", Port: 443, DropReason: "POLICY_DENIED"},
			},
		},
	}
	h.ctxFactory = func(_, _ string) (engine.ContextManager, error) {
		return k8s.NewStaticContextManager("prod-gke", k8s.StaticContext{Name: "prod-gke", Cluster: "gke-prod", Reader: rd}), nil
	}
	cfgDir := writeKaisYAML(t, filepath.Join(h.tmp, "cli-dpv2"), "")

	outFQDN, err := h.run(cfgDir, "fqdnnp", "-n", "prod", "--wide")
	if err != nil || !strings.Contains(outFQDN, "api.stripe.com") || !strings.Contains(outFQDN, "EGRESS-RULES") {
		t.Fatalf("fqdnnp --wide unexpected: err=%v out=%s", err, outFQDN)
	}
	outNetlog, err := h.run(cfgDir, "netlog", "-n", "prod", "--format", "json")
	if err != nil {
		t.Fatalf("netlog json failed: %v\n%s", err, outNetlog)
	}
	var nlView engine.ViewSpec
	if err := json.Unmarshal([]byte(outNetlog), &nlView); err != nil {
		t.Fatalf("unmarshal netlog: %v", err)
	}
	if len(nlView.Columns) != 6 || nlView.Columns[0].Name != "NAME" || nlView.Rows[0].Cells[4] != "Error=False" {
		t.Errorf("netlog cluster-scoped columns/row mismatch: cols=%+v row=%+v", nlView.Columns, nlView.Rows)
	}
	outSNEG, err := h.run(cfgDir, "sneg", "-n", "prod", "--cols", "NAME,NEGS,ZONES")
	if err != nil || !strings.Contains(outSNEG, "us-central1-a") {
		t.Fatalf("sneg --cols unexpected: err=%v out=%s", err, outSNEG)
	}
	outFlows, err := h.run(cfgDir, "flows", "checkout-api", "-n", "prod", "--verdict", "DROPPED", "--limit", "10", "--sort", "VERDICT:asc", "--format", "table")
	if err != nil || !strings.Contains(outFlows, "POLICY_DENIED") || !strings.Contains(outFlows, "VERDICT ▲") {
		t.Fatalf("flows CLI unexpected: err=%v query=%+v out=%s", err, rd.lastQuery(), outFlows)
	}
	if q := rd.lastQuery(); q.Verdict != "DROPPED" || q.Limit != 10 || q.Pod != "checkout-api" {
		t.Errorf("flows FlowQuery = %+v", q)
	}
}

func seedCLITestSessionJSONL(t *testing.T, sessDir, sessionID string, ts time.Time, userText, assistantText string) {
	t.Helper()
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		t.Fatalf("mkdir sessions: %v", err)
	}
	meta := map[string]string{"appName": "kais", "userId": "sre", "sessionId": sessionID}
	lines := []map[string]any{
		{
			"meta": meta,
			"event": map[string]any{
				"id":           "ev-u1",
				"timestamp":    ts.UTC().Format(time.RFC3339Nano),
				"invocationId": "inv-1",
				"author":       "user",
				"content": map[string]any{
					"role":  "user",
					"parts": []map[string]any{{"text": userText}},
				},
			},
		},
		{
			"meta": meta,
			"event": map[string]any{
				"id":           "ev-m1",
				"timestamp":    ts.Add(time.Second).UTC().Format(time.RFC3339Nano),
				"invocationId": "inv-1",
				"author":       "kais_kopilot",
				"content": map[string]any{
					"role":  "model",
					"parts": []map[string]any{{"text": assistantText}},
				},
			},
		},
	}
	var buf bytes.Buffer
	for _, line := range lines {
		b, err := json.Marshal(line)
		if err != nil {
			t.Fatalf("marshal jsonl: %v", err)
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	path := filepath.Join(sessDir, "kais__sre__"+sessionID+".jsonl")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write jsonl %s: %v", path, err)
	}
}

// TestCLISessionsOfflineWithoutClusterOrAPIKeyAndAskSharesLazySessionService covers Carry-Over I-13.
func TestCLISessionsOfflineWithoutClusterOrAPIKeyAndAskSharesLazySessionService(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	sessDir := filepath.Join(tmp, "sessions")
	cfgDir := filepath.Join(tmp, "cfg-no-yaml")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	seedCLITestSessionJSONL(t, sessDir, "cli-offline-1", now.Add(-2*time.Minute), "why did billing-0 crash?", "CrashLoopBackOff from missing env var.")

	// Offline `kais-cli sessions` works with failing cluster factories and ZERO API keys across table, json, and md.
	runOffline := func(format string) (string, string, error) {
		var outBuf, errBuf bytes.Buffer
		cmd := newRootCmd(cliDeps{
			stdout:     &outBuf,
			stderr:     &errBuf,
			auditPath:  filepath.Join(tmp, "audit.jsonl"),
			sessionDir: sessDir,
			contextManagerFactory: func(string, string) (engine.ContextManager, error) {
				return nil, errors.New("no kubeconfig available")
			},
			readerFactory: func(string, string) (engine.ClusterReader, string, error) {
				return nil, "", errors.New("no in-cluster config")
			},
		})
		cmd.SetOut(&outBuf)
		cmd.SetErr(&errBuf)
		cmd.SetArgs([]string{"--config", cfgDir, "--format", format, "sessions"})
		err := cmd.Execute()
		return outBuf.String(), errBuf.String(), err
	}

	outTbl, errTbl, err := runOffline("table")
	if err != nil || !strings.Contains(outTbl, "cli-offline-1") || !strings.Contains(outTbl, "why did billing-0 crash?") {
		t.Fatalf("offline sessions table failed: err=%v out=%s stderr=%s", err, outTbl, errTbl)
	}
	if strings.Contains(errTbl, "Resume Kopilot session") {
		t.Fatalf("Tier-0 sessions must not emit resume command: %s", errTbl)
	}

	outJSON, errJSON, err := runOffline("json")
	if err != nil {
		t.Fatalf("offline sessions json failed: %v stderr=%s", err, errJSON)
	}
	var sessView engine.ViewSpec
	if err := json.Unmarshal([]byte(outJSON), &sessView); err != nil || len(sessView.Rows) != 1 || sessView.Rows[0].ID != "cli-offline-1" {
		t.Fatalf("offline sessions JSON invalid: err=%v view=%+v raw=%s", err, sessView, outJSON)
	}

	outMD, _, err := runOffline("md")
	if err != nil || !strings.Contains(outMD, "cli-offline-1") {
		t.Fatalf("offline sessions md failed: err=%v out=%s", err, outMD)
	}
}

// TestSessionResumeCLIAndTUIScrubbedHydrationTraversalRejectionAndFullExitCmd covers CLI side of Carry-Over I-10.
func TestSessionResumeCLIAndTUIScrubbedHydrationTraversalRejectionAndFullExitCmd(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	ollama := newMockOllama(t)
	cfgDir := writeKaisYAML(t, filepath.Join(h.tmp, "cfg-resume"), `apiVersion: kais.io/v1alpha1
policy:
  defaultMode: observe
ai:
  system2Profile: local-s2
  profiles:
    local-s2:
      provider: openai-compat
      model: gemma-4-26b-a4b-it
      baseURL: `+ollama.URL+`/v1
`)
	// Verify cfg.ConfigDir/skills warning propagation when broken skill exists alongside valid kais.yaml.
	brokenSkillDir := filepath.Join(cfgDir, "skills", "broken-cli-skill")
	if err := os.MkdirAll(brokenSkillDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brokenSkillDir, "SKILL.md"), []byte("---\nname: [broken\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Traversal rejection fails fast BEFORE cluster/runtime initialization on all session aliases.
	for _, flagName := range []string{"--session", "-s", "--session-id", "--session_id"} {
		t.Run("ask_traversal_"+flagName, func(t *testing.T) {
			clusterCalled := false
			var outBuf, errBuf bytes.Buffer
			cmd := newRootCmd(cliDeps{
				stdout:     &outBuf,
				stderr:     &errBuf,
				auditPath:  h.auditPath,
				sessionDir: filepath.Join(h.tmp, "sessions"),
				contextManagerFactory: func(string, string) (engine.ContextManager, error) {
					clusterCalled = true
					return nil, errors.New("must not be called")
				},
			})
			cmd.SetArgs([]string{"--config", cfgDir, "ask", flagName, "../escape", "list all nodes"})
			if err := cmd.Execute(); err == nil || !strings.Contains(strings.ToLower(err.Error()), "invalid --session") {
				t.Fatalf("expected invalid --session traversal rejection for ask %s, got %v", flagName, err)
			}
			if clusterCalled {
				t.Fatalf("ask %s traversal must reject before cluster init", flagName)
			}
		})
	}

	// 2. ask without --session generates concrete cli-<ctx>-<rand> ID, prints full kais-cli + kais exit commands on stderr for table/md.
	stdoutTbl, stderrTbl, err := h.runSplit(cfgDir, "--context", "staging-gke", "-n", "prod", "--airgapped", "ask", "list all nodes")
	if err != nil {
		t.Fatalf("ask table failed: %v\nstdout=%s\nstderr=%s", err, stdoutTbl, stderrTbl)
	}
	for _, want := range []string{
		"Resume Kopilot session: kais-cli ",
		"ask --session cli-staging-gke-",
		`"<follow-up>"`,
		"Open in TUI:",
		"kais ",
		"--context staging-gke",
		"-n prod",
		"--airgapped",
		"broken-cli-skill",
	} {
		if !strings.Contains(stderrTbl, want) {
			t.Errorf("ask table stderr missing %q:\n%s", want, stderrTbl)
		}
	}

	// 3. ask --format json keeps output 100% pure JSON with populated "sessionId" and zero stderr resume hints.
	stdoutJSON, stderrJSON, err := h.runSplit(cfgDir, "--format", "json", "ask", "--session_id", "last", "list all nodes")
	if err != nil {
		t.Fatalf("ask json --session_id last failed: %v\nstdout=%s\nstderr=%s", err, stdoutJSON, stderrJSON)
	}
	var askView engine.ViewSpec
	if err := json.Unmarshal([]byte(stdoutJSON), &askView); err != nil {
		t.Fatalf("ask --format json invalid JSON: %v\n%s", err, stdoutJSON)
	}
	if !strings.HasPrefix(askView.SessionID, "cli-staging-gke-") {
		t.Fatalf("ask --session_id last ViewSpec.SessionID = %q, want previously created cli-staging-gke-*", askView.SessionID)
	}
	if strings.Contains(stderrJSON, "Resume Kopilot session") || strings.Contains(stderrJSON, "Open in TUI") {
		t.Fatalf("ask --format json must NOT print human resume hints to stderr:\n%s", stderrJSON)
	}

	// 4. diagnose --deep --session-id <id> persists session, populates JSON sessionId, and emits exit commands in md format.
	stdoutDiag, stderrDiag, err := h.runSplit(cfgDir, "-n", "prod", "--format", "md", "diagnose", "deployment/checkout-api", "--deep", "--session-id", "diag-sess-42")
	if err != nil {
		t.Fatalf("diagnose --deep --session-id failed: %v\nstdout=%s\nstderr=%s", err, stdoutDiag, stderrDiag)
	}
	if !strings.Contains(stderrDiag, "Resume Kopilot session: kais-cli ") || !strings.Contains(stderrDiag, "--session diag-sess-42") || !strings.Contains(stderrDiag, "Open in TUI:") {
		t.Fatalf("diagnose --deep md stderr missing resume commands:\n%s", stderrDiag)
	}

	// 5. Tier-0 diagnose (without --deep) and health print ZERO resume hints on stderr.
	_, stderrHealth, err := h.runSplit(cfgDir, "health", "-n", "prod")
	if err != nil {
		t.Fatalf("health failed: %v", err)
	}
	if strings.Contains(stderrHealth, "Resume Kopilot session") {
		t.Fatalf("Tier-0 health must not print resume command:\n%s", stderrHealth)
	}

	// 6. kais-cli -A ask emits -A for kais-cli resume and valid -n all (never unsupported -A) for Open in TUI.
	_, stderrAllNS, err := h.runSplit(cfgDir, "-A", "ask", "--session", "sess-allns-1", "list all nodes")
	if err != nil {
		t.Fatalf("kais-cli -A ask failed: %v\nstderr=%s", err, stderrAllNS)
	}
	if !strings.Contains(stderrAllNS, "Resume Kopilot session: kais-cli ") || !strings.Contains(stderrAllNS, " -A ") {
		t.Fatalf("kais-cli -A ask missing -A on CLI resume hint:\n%s", stderrAllNS)
	}
	if !strings.Contains(stderrAllNS, "Open in TUI:") || !strings.Contains(stderrAllNS, "-n all") {
		t.Fatalf("kais-cli -A ask Open in TUI must translate -A to -n all:\n%s", stderrAllNS)
	}
	if strings.Contains(stderrAllNS, "kais -A") || strings.Contains(stderrAllNS, "kais --config "+cfgDir+" -A") {
		t.Fatalf("Open in TUI must never emit unsupported -A flag for kais binary:\n%s", stderrAllNS)
	}
}

func TestCLIUpgradeCheckTargetVersionPropagatesNormalizedTargetWithoutDoubleSubtitlePrefix(t *testing.T) {
	t.Parallel()

	cfgDir := writeKaisYAML(t, t.TempDir(), "apiVersion: kais.io/v1alpha1\n")

	// 1. Valid --target-version 1.35 -> normalized Target v1.35 appearing ONCE (zero double prefix).
	h := newHarness(t)
	out, err := h.run(cfgDir, "upgrade-check", "-n", "prod", "--target-version", "1.35", "--format", "json")
	if err != nil {
		t.Fatalf("upgrade-check --target-version 1.35 failed: %v\n%s", err, out)
	}
	var view engine.ViewSpec
	if err := json.Unmarshal([]byte(out), &view); err != nil {
		t.Fatalf("decode upgrade-check JSON: %v", err)
	}
	if strings.Count(view.Subtitle, "Target ") != 1 || !strings.Contains(view.Subtitle, "Target v1.35") {
		t.Fatalf("upgrade-check Subtitle = %q, want exactly one 'Target v1.35' prefix", view.Subtitle)
	}

	// 2. Malformed --target-version fails BEFORE calling contextManagerFactory or readerFactory.
	var clusterCalls atomic.Int32
	var stdout, stderr bytes.Buffer
	cmdBad := newRootCmd(cliDeps{
		stdin:  strings.NewReader(""),
		stdout: &stdout,
		stderr: &stderr,
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			clusterCalls.Add(1)
			return nil, errors.New("must not be called")
		},
		readerFactory: func(string, string) (engine.ClusterReader, string, error) {
			clusterCalls.Add(1)
			return nil, "", errors.New("must not be called")
		},
	})
	cmdBad.SetArgs([]string{"--config", cfgDir, "upgrade-check", "--target-version", "bad"})
	if err := cmdBad.Execute(); err == nil || !strings.Contains(err.Error(), `expected "1.XX" or "v1.XX"`) {
		t.Fatalf("malformed --target-version err = %v, want expected \"1.XX\" or \"v1.XX\"", err)
	}
	if clusterCalls.Load() != 0 {
		t.Fatalf("malformed --target-version made %d cluster calls, want 0", clusterCalls.Load())
	}

	// 3. Downgrade --target-version 1.33 against v1.34.0 cluster fails cleanly.
	if _, err := h.run(cfgDir, "upgrade-check", "--target-version", "1.33"); err == nil {
		t.Fatalf("expected downgrade --target-version 1.33 to fail against v1.34.0 cluster")
	}
}

func TestCLIDashAllScopedStrictlyToSREWithZeroClusterCallsOnMismatch(t *testing.T) {
	t.Parallel()

	cfgDir := writeKaisYAML(t, t.TempDir(), "apiVersion: kais.io/v1alpha1\n")

	for _, kind := range []string{"compute", "topo", "net"} {
		t.Run("reject_"+kind, func(t *testing.T) {
			var clusterCalls atomic.Int32
			cmd := newRootCmd(cliDeps{
				stdin:  strings.NewReader(""),
				stdout: io.Discard,
				stderr: io.Discard,
				contextManagerFactory: func(string, string) (engine.ContextManager, error) {
					clusterCalls.Add(1)
					return nil, errors.New("must not dial")
				},
				readerFactory: func(string, string) (engine.ClusterReader, string, error) {
					clusterCalls.Add(1)
					return nil, "", errors.New("must not dial")
				},
			})
			cmd.SetArgs([]string{"--config", cfgDir, "dash", kind, "--all"})
			if err := cmd.Execute(); err == nil {
				t.Fatalf("expected dash %s --all to fail", kind)
			}
			if clusterCalls.Load() != 0 {
				t.Fatalf("dash %s --all made %d cluster calls, want 0", kind, clusterCalls.Load())
			}
		})
	}

	// dash sre --all succeeds and omits runtime-scope/hidden suffix.
	h := newHarness(t)
	outAll, err := h.run(cfgDir, "dash", "sre", "--all", "--format", "json")
	if err != nil {
		t.Fatalf("dash sre --all failed: %v\n%s", err, outAll)
	}
	var view engine.ViewSpec
	if err := json.Unmarshal([]byte(outAll), &view); err != nil {
		t.Fatalf("decode dash sre --all JSON: %v", err)
	}
	if strings.Contains(view.Subtitle, "runtime scope") || strings.Contains(view.Subtitle, "hidden") {
		t.Fatalf("dash sre --all Subtitle = %q, should omit runtime/hidden suffix", view.Subtitle)
	}
}

func TestCLIInitDoctorFlagInheritanceFormattingExitCodeAndFakeFactories(t *testing.T) {
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "nonexistent-kubeconfig.yaml"))

	cfgDir := filepath.Join(t.TempDir(), "cli-init-cfg")
	var out bytes.Buffer
	cmdInit := newRootCmd(cliDeps{stdin: strings.NewReader(""), stdout: &out, stderr: io.Discard})
	cmdInit.SetArgs([]string{"--config", cfgDir, "init"})
	if err := cmdInit.Execute(); err != nil {
		t.Fatalf("kais-cli init failed: %v", err)
	}
	wantLine := fmt.Sprintf("Wrote %s (0600). Export GEMINI_API_KEY or ANTHROPIC_API_KEY and run 'kais doctor'.", filepath.Join(cfgDir, "kais.yaml"))
	if !strings.Contains(out.String(), wantLine) {
		t.Fatalf("kais-cli init stdout = %q, want %q", out.String(), wantLine)
	}

	// doctor with healthy injected fake factory + ollamaProbe on an airgap-clean config dir passes without touching real kubeconfig/Ollama.
	doctorCfgDir := t.TempDir()
	var factoryCalls, probeCalls atomic.Int32
	var docOut bytes.Buffer
	cmdDoc := newRootCmd(cliDeps{
		stdin:  strings.NewReader(""),
		stdout: &docOut,
		stderr: io.Discard,
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			factoryCalls.Add(1)
			return k8s.NewStaticContextManager("fake-cli", k8s.StaticContext{Name: "fake-cli", Cluster: "c", Reader: newCLIFixture()}), nil
		},
		ollamaProbe: func(context.Context) (string, bool) {
			probeCalls.Add(1)
			return "", false
		},
	})
	cmdDoc.SetArgs([]string{"--config", doctorCfgDir, "--airgapped", "--format", "json", "doctor"})
	if err := cmdDoc.Execute(); err != nil {
		t.Fatalf("kais-cli doctor failed: %v\n%s", err, docOut.String())
	}
	if factoryCalls.Load() != 1 || probeCalls.Load() != 1 {
		t.Fatalf("factoryCalls=%d probeCalls=%d, want 1 and 1", factoryCalls.Load(), probeCalls.Load())
	}
	var rep engine.DoctorReport
	if err := json.Unmarshal(docOut.Bytes(), &rep); err != nil || len(rep.Checks) != 10 || rep.HasFailures() {
		t.Fatalf("unexpected healthy CLI doctor report: err=%v rep=%+v", err, rep)
	}

	// Failing doctor check renders pure JSON stdout first AND returns non-nil error.
	var failOut bytes.Buffer
	cmdFail := newRootCmd(cliDeps{
		stdin:  strings.NewReader(""),
		stdout: &failOut,
		stderr: io.Discard,
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			return nil, errors.New("fake kubeconfig failure")
		},
	})
	cmdFail.SetArgs([]string{"--config", cfgDir, "--airgapped", "--format", "json", "doctor"})
	if err := cmdFail.Execute(); err == nil {
		t.Fatalf("expected non-nil error on failing doctor checks")
	}
	var failRep engine.DoctorReport
	if err := json.Unmarshal(failOut.Bytes(), &failRep); err != nil || !failRep.HasFailures() {
		t.Fatalf("expected clean JSON stdout with failure on failing doctor: err=%v out=%q", err, failOut.String())
	}
}

func TestCLIModelsCheckVsNoCheckAutoBootstrapIsolation(t *testing.T) {
	cfgDir := t.TempDir()
	var probeCalls atomic.Int32

	// --check=false must NOT invoke ollamaProbe or auto-bootstrap.
	var outNoCheck bytes.Buffer
	cmdNoCheck := newRootCmd(cliDeps{
		stdin:  strings.NewReader(""),
		stdout: &outNoCheck,
		stderr: io.Discard,
		ollamaProbe: func(context.Context) (string, bool) {
			probeCalls.Add(1)
			return "gemma-4-26b-a4b-it", true
		},
	})
	cmdNoCheck.SetArgs([]string{"--config", cfgDir, "--airgapped", "--format", "json", "models", "--check=false"})
	if err := cmdNoCheck.Execute(); err != nil {
		t.Fatalf("models --check=false failed: %v", err)
	}
	if probeCalls.Load() != 0 {
		t.Fatalf("models --check=false called ollamaProbe %d times, want 0", probeCalls.Load())
	}
	var mhNoCheck []engine.ModelHealth
	if err := json.Unmarshal(outNoCheck.Bytes(), &mhNoCheck); err != nil || len(mhNoCheck) != 0 {
		t.Fatalf("models --check=false on empty config should return 0 profiles, got err=%v mh=%+v", err, mhNoCheck)
	}

	// --check=true invokes ollamaProbe and reports auto-ollama.
	var outCheck bytes.Buffer
	cmdCheck := newRootCmd(cliDeps{
		stdin:  strings.NewReader(""),
		stdout: &outCheck,
		stderr: io.Discard,
		ollamaProbe: func(context.Context) (string, bool) {
			probeCalls.Add(1)
			return "gemma-4-26b-a4b-it", true
		},
	})
	cmdCheck.SetArgs([]string{"--config", cfgDir, "--airgapped", "--format", "json", "models", "--check=true"})
	if err := cmdCheck.Execute(); err != nil {
		t.Fatalf("models --check=true failed: %v", err)
	}
	if probeCalls.Load() != 1 {
		t.Fatalf("models --check=true called ollamaProbe %d times, want 1", probeCalls.Load())
	}
	var mhCheck []engine.ModelHealth
	if err := json.Unmarshal(outCheck.Bytes(), &mhCheck); err != nil || len(mhCheck) != 1 || mhCheck[0].Profile != "auto-ollama" {
		t.Fatalf("models --check=true expected auto-ollama profile, got err=%v mh=%+v", err, mhCheck)
	}
}

func TestCLIPerfRendersNAInTableAndMarkdownWhenUnavailable(t *testing.T) {
	t.Parallel()

	view := &engine.ViewSpec{
		Kind:       engine.ViewPerformanceCanvas,
		Title:      "Performance: prod/checkout-api",
		Tier:       engine.TierLocalFast,
		RouterMode: "tier0-local",
		Performance: &engine.AppPerformanceReport{
			Target:                    engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"},
			CFSDataUnavailable:        true,
			MemoryHeadroomUnavailable: true,
		},
	}

	var tblBuf, mdBuf bytes.Buffer
	if err := renderViewSpec(&tblBuf, view, "table"); err != nil {
		t.Fatalf("renderViewSpec table: %v", err)
	}
	var sawCFS, sawMem bool
	for _, line := range strings.Split(tblBuf.String(), "\n") {
		if strings.HasPrefix(line, "CFS Throttle") {
			sawCFS = true
			if !strings.Contains(line, "n/a") || strings.Contains(line, "%") {
				t.Errorf("CFS Throttle line = %q, want n/a without %%", line)
			}
		}
		if strings.HasPrefix(line, "Memory Headroom") {
			sawMem = true
			if !strings.Contains(line, "n/a") || strings.Contains(line, "%") {
				t.Errorf("Memory Headroom line = %q, want n/a without %%", line)
			}
		}
	}
	if !sawCFS || !sawMem {
		t.Errorf("perf table missing CFS Throttle (%v) or Memory Headroom (%v):\n%s", sawCFS, sawMem, tblBuf.String())
	}
	if err := renderViewSpec(&mdBuf, view, "md"); err != nil {
		t.Fatalf("renderViewSpec md: %v", err)
	}
	if !strings.Contains(mdBuf.String(), "| CFS Throttle | n/a |") || !strings.Contains(mdBuf.String(), "| Memory Headroom | n/a |") {
		t.Errorf("perf markdown should render CFS Throttle and Memory Headroom as n/a:\n%s", mdBuf.String())
	}
}

// R2-I2 + CLI kind-aware confirmation prompt, --yes -n fail-closed, error non-zero exit,
// rejected exit 0, and :undo suppression on non-patch kinds.
func TestCLIConfirmYesNamespaceFailsClosedWhenLocalCommandOmitsNamespace(t *testing.T) {
	t.Parallel()

	// 1. writeCLIPrompt renders local-command and mcp-call previews cleanly.
	var cliPromptBuf bytes.Buffer
	writeCLIPrompt(&cliPromptBuf, &engine.ViewSpec{
		ConfirmKind: engine.ConfirmKindLocalCommand,
		PendingConfirmation: &engine.PendingConfirmation{
			ID:             "c-cli-1",
			Kind:           engine.ConfirmKindLocalCommand,
			Context:        "gke_proj_us-central1_c1",
			CommandPreview: "kubectl --context=gke_proj_us-central1_c1 rollout restart deploy/api -n prod",
			TimeoutSeconds: 15,
		},
	})
	if !strings.Contains(cliPromptBuf.String(), "Pending Local Command Confirmation") || !strings.Contains(cliPromptBuf.String(), "Run local command? [y/N]:") {
		t.Errorf("unexpected local-command prompt: %q", cliPromptBuf.String())
	}

	var mcpPromptBuf bytes.Buffer
	writeCLIPrompt(&mcpPromptBuf, &engine.ViewSpec{
		ConfirmKind: engine.ConfirmKindMCPCall,
		PendingConfirmation: &engine.PendingConfirmation{
			ID:          "c-mcp-1",
			Kind:        engine.ConfirmKindMCPCall,
			Context:     "gke_proj_us-central1_c1",
			MCPServer:   "gcp_gke",
			MCPEndpoint: "https://container.googleapis.com/mcp",
			MCPTool:     "resize_node_pool",
			GCPProject:  "proj",
			ArgsSummary: `{"nodeCount":4}`,
		},
	})
	if !strings.Contains(mcpPromptBuf.String(), "Pending GCP MCP Confirmation: gcp_gke/resize_node_pool") || !strings.Contains(mcpPromptBuf.String(), "Execute GCP MCP tool gcp_gke/resize_node_pool? [y/N]:") {
		t.Errorf("unexpected mcp-call prompt: %q", mcpPromptBuf.String())
	}

	// 2. checkConfirmExitError: "error" returns non-nil error; "rejected" (approved=false) returns nil (exit 0).
	if err := checkConfirmExitError(&engine.ViewSpec{ConfirmKind: engine.ConfirmKindLocalCommand, ConfirmOutcome: "error", AuditID: "aud-e1"}, true); err == nil {
		t.Errorf("ConfirmOutcome=error must return non-nil exit error")
	}
	if err := checkConfirmExitError(&engine.ViewSpec{ConfirmKind: engine.ConfirmKindLocalCommand, ConfirmOutcome: "rejected", AuditID: "aud-r1"}, false); err != nil {
		t.Errorf("ConfirmOutcome=rejected (approved=false) must exit 0, got %v", err)
	}

	// 3. viewUndoCommand suppresses :undo on non-patch outcomes while preserving it on patch.
	if got := viewUndoCommand(&engine.ViewSpec{ConfirmKind: engine.ConfirmKindLocalCommand, ConfirmOutcome: "applied", AuditID: "aud-cli-1"}); got != "" {
		t.Errorf("local-command must suppress :undo hint, got %q", got)
	}
	if got := viewUndoCommand(&engine.ViewSpec{ConfirmKind: engine.ConfirmKindMCPCall, ConfirmOutcome: "applied", AuditID: "aud-mcp-1"}); got != "" {
		t.Errorf("mcp-call must suppress :undo hint, got %q", got)
	}
	if got := viewUndoCommand(&engine.ViewSpec{ConfirmKind: engine.ConfirmKindPatch, ConfirmOutcome: "applied", AuditID: "aud-patch-1"}); got != ":undo aud-patch-1 --dry-run" {
		t.Errorf("patch undo hint = %q, want :undo aud-patch-1 --dry-run", got)
	}

	// 4. R2-I2: handleCLIPendingConfirmation with --yes and -n prod MUST fail closed when local-command omitted -n (empty Target.Namespace).
	var approvedSeen atomic.Bool
	confirmStub := &cliStubConfirmAgent{
		onConfirm: func(_ context.Context, _ string, dec engine.ConfirmationDecision) (*engine.DeepAnalysisResult, error) {
			if dec.Approved {
				approvedSeen.Store(true)
			}
			return &engine.DeepAnalysisResult{
				ConfirmOutcome: "rejected",
				AuditID:        "aud-rej-ns",
				CapturedView: &engine.ViewSpec{
					Kind:           engine.ViewDiffConfirmation,
					ConfirmKind:    engine.ConfirmKindLocalCommand,
					ConfirmOutcome: "rejected",
					AuditID:        "aud-rej-ns",
				},
			}, nil
		},
	}
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, nil)
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         newCLIFixture(),
		DeepAgent:      confirmStub,
		PolicyGate:     gate,
		ClusterContext: "gke_proj_us-central1_c1",
	})
	var outBuf, errBuf bytes.Buffer
	pendingNoNS := &engine.ViewSpec{
		Kind:        engine.ViewDiffConfirmation,
		ConfirmKind: engine.ConfirmKindLocalCommand,
		PendingConfirmation: &engine.PendingConfirmation{
			ID:             "conf-no-ns",
			Kind:           engine.ConfirmKindLocalCommand,
			Context:        "gke_proj_us-central1_c1",
			Target:         engine.ResourceRef{Resource: "local-command", Namespace: "", Name: "kubectl"},
			CommandPreview: "kubectl --context=gke_proj_us-central1_c1 cordon node-1",
			TimeoutSeconds: 15,
		},
	}
	err := handleCLIPendingConfirmation(
		context.Background(),
		orch,
		cliDeps{stdin: strings.NewReader(""), stdout: &outBuf, stderr: &errBuf},
		globalFlags{namespace: "prod", format: "table"},
		"gke_proj_us-central1_c1",
		pendingNoNS,
		hitlFlags{yes: true},
		false,
		nil,
	)
	if err == nil || !strings.Contains(err.Error(), "does not match requested namespace") {
		t.Fatalf("R2-I2: --yes -n prod must fail closed when local-command omits namespace, got err=%v", err)
	}
	if approvedSeen.Load() {
		t.Fatalf("R2-I2: handleCLIPendingConfirmation approved out-of-scope local-command!")
	}
}

type cliStubConfirmAgent struct {
	onConfirm func(ctx context.Context, sessionID string, decision engine.ConfirmationDecision) (*engine.DeepAnalysisResult, error)
}

func (s *cliStubConfirmAgent) Analyze(context.Context, engine.DeepAnalysisRequest, func(engine.StreamDelta)) (*engine.DeepAnalysisResult, error) {
	return &engine.DeepAnalysisResult{}, nil
}
func (s *cliStubConfirmAgent) CheckModels(context.Context) ([]engine.ModelHealth, error) {
	return nil, nil
}
func (s *cliStubConfirmAgent) LastOutboundPayload() string { return "" }
func (s *cliStubConfirmAgent) Close() error                { return nil }
func (s *cliStubConfirmAgent) ConfirmPending(ctx context.Context, sessionID string, decision engine.ConfirmationDecision, _ func(engine.StreamDelta)) (*engine.DeepAnalysisResult, error) {
	return s.onConfirm(ctx, sessionID, decision)
}
func (s *cliStubConfirmAgent) InvalidatePending(string) bool                        { return false }
func (s *cliStubConfirmAgent) InvalidatePendingIfStale(string, uint64, string) bool { return false }

func TestUnconfiguredWelcomeCardAndNonInteractiveInitParity(t *testing.T) {
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "nonexistent-kubeconfig.yaml"))

	// 1. --non-interactive preserves exact static WriteStarterConfig output even when isTTY is true.
	cfgDir := filepath.Join(t.TempDir(), "cli-non-interactive")
	var out bytes.Buffer
	cmdNonInt := newRootCmd(cliDeps{
		stdin:  strings.NewReader(""),
		stdout: &out,
		stderr: io.Discard,
		isTTY:  func() bool { return true },
	})
	cmdNonInt.SetArgs([]string{"--config", cfgDir, "init", "--non-interactive"})
	if err := cmdNonInt.Execute(); err != nil {
		t.Fatalf("kais-cli init --non-interactive failed: %v", err)
	}
	wantLine := fmt.Sprintf("Wrote %s (0600). Export GEMINI_API_KEY or ANTHROPIC_API_KEY and run 'kais doctor'.", filepath.Join(cfgDir, "kais.yaml"))
	if !strings.Contains(out.String(), wantLine) {
		t.Fatalf("non-interactive stdout = %q, want %q", out.String(), wantLine)
	}

	// 2. TTY init without --non-interactive runs interactive wizard, probes, and writes 0600 credentials.yaml + secret-free kais.yaml.
	probeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-proj-cli-tty-init-999" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4"}]}`))
	}))
	defer probeSrv.Close()

	ttyDir := filepath.Join(t.TempDir(), "cli-tty-init")
	var ttyOut, ttyErr bytes.Buffer
	cmdTTY := newRootCmd(cliDeps{
		stdin:        strings.NewReader("3\n" + probeSrv.URL + "/v1\n\nn\n"),
		stdout:       &ttyOut,
		stderr:       &ttyErr,
		isTTY:        func() bool { return true },
		readPassword: func() ([]byte, error) { return []byte("sk-proj-cli-tty-init-999"), nil },
		httpClient:   probeSrv.Client(),
	})
	cmdTTY.SetArgs([]string{"--config", ttyDir, "init"})
	if err := cmdTTY.Execute(); err != nil {
		t.Fatalf("TTY kais-cli init failed: %v (stderr=%s)", err, ttyErr.String())
	}
	creds, err := config.LoadCredentials(ttyDir)
	if err != nil || creds["OPENAI_API_KEY"] != "sk-proj-cli-tty-init-999" {
		t.Fatalf("TTY init credentials mismatch: creds=%+v err=%v", creds, err)
	}
	rawKais, err := os.ReadFile(filepath.Join(ttyDir, "kais.yaml"))
	if err != nil || strings.Contains(string(rawKais), "sk-proj-cli-tty-init-999") {
		t.Fatalf("kais.yaml invalid or leaked key: err=%v content=%s", err, rawKais)
	}

	// 3. TTY Gemini init defaults S1 ON (connect-decision: gemini-decision-1), and auto-bootstrap enables auto-decision.
	gemDir := filepath.Join(t.TempDir(), "cli-tty-gemini-s1")
	var gemOut, gemErr bytes.Buffer
	gemProbeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != "AIzaCliGeminiInitS1Key12345" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-3.8-flash"}]}`))
	}))
	defer gemProbeSrv.Close()
	cmdGemTTY := newRootCmd(cliDeps{
		stdin:        strings.NewReader("1\n\n\n\n"),
		stdout:       &gemOut,
		stderr:       &gemErr,
		isTTY:        func() bool { return true },
		readPassword: func() ([]byte, error) { return []byte("AIzaCliGeminiInitS1Key12345"), nil },
		httpClient: &http.Client{
			Transport: cliRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				req := r.Clone(r.Context())
				u, _ := url.Parse(gemProbeSrv.URL + r.URL.Path)
				req.URL = u
				return gemProbeSrv.Client().Transport.RoundTrip(req)
			}),
		},
	})
	cmdGemTTY.SetArgs([]string{"--config", gemDir, "init"})
	if err := cmdGemTTY.Execute(); err != nil {
		t.Fatalf("TTY Gemini kais-cli init failed: %v (stderr=%s)", err, gemErr.String())
	}
	loadedGem, err := config.Load(config.LoadOptions{ConfigDir: gemDir, K9sConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Load after TTY Gemini init: %v", err)
	}
	if loadedGem.AI.System2Profile != "connect-gemini" || loadedGem.AI.System1Profile != "connect-decision" {
		t.Fatalf("expected connect-gemini + connect-decision, got %+v", loadedGem.AI)
	}
}

func TestModelManagerAndCLIMergeFallbackSecretsAndVertexReadiness(t *testing.T) {
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "nonexistent-kubeconfig.yaml"))
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("CLOUDSDK_CORE_PROJECT", "")

	// Fake OpenAI endpoint checking FallbackSecrets Authorization header (models + chat/completions).
	oaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-proj-cli-fallback-777" {
			http.Error(w, "bad key", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"fallback-secret-ask-ok"},"finish_reason":"stop"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4"}]}`))
	}))
	defer oaSrv.Close()

	// Hermetic HTTP client routing oauth2/aiplatform to in-memory responses and localhost to oaSrv.
	hermeticClient := &http.Client{
		Timeout: 3 * time.Second,
		Transport: cliRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Hostname() {
			case "oauth2.googleapis.com":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"access_token":"ya29.hermetic-cli-vertex-tok","expires_in":3600,"token_type":"Bearer"}`)),
					Request:    req,
				}, nil
			case "aiplatform.googleapis.com":
				if req.Header.Get("Authorization") != "Bearer ya29.hermetic-cli-vertex-tok" {
					return &http.Response{
						StatusCode: http.StatusUnauthorized,
						Body:       io.NopCloser(strings.NewReader(`{"error":"missing bearer"}`)),
						Request:    req,
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"models":[]}`)),
					Request:    req,
				}, nil
			default:
				return oaSrv.Client().Transport.RoundTrip(req)
			}
		}),
	}

	// Valid local ADC file for Vertex readiness.
	adcPath := filepath.Join(t.TempDir(), "adc.json")
	adcJSON := `{"type":"authorized_user","client_id":"cid","client_secret":"csec","refresh_token":"rtok","token_uri":"https://oauth2.googleapis.com/token"}`
	if err := os.WriteFile(adcPath, []byte(adcJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adcPath)
	t.Setenv("GOOGLE_CLOUD_PROJECT", "my-cli-vertex-proj-1")

	cfgDir := filepath.Join(t.TempDir(), "cli-fb-vertex")
	if err := config.SaveCredentials(cfgDir, map[string]string{
		"OPENAI_API_KEY": "sk-proj-cli-fallback-777",
	}); err != nil {
		t.Fatal(err)
	}
	if err := config.UpsertProfile(cfgDir, engine.ModelProfile{
		Name:      "saved-openai",
		Provider:  engine.ProviderOpenAICompat,
		Model:     "gpt-5.4",
		BaseURL:   oaSrv.URL + "/v1",
		APIKeyEnv: "OPENAI_API_KEY",
	}, true); err != nil {
		t.Fatal(err)
	}
	if err := config.UpsertProfile(cfgDir, engine.ModelProfile{
		Name:     "saved-vertex",
		Provider: engine.ProviderVertex,
		Model:    config.DefaultAutoVertexModel,
		Project:  "my-cli-vertex-proj-1",
		Location: config.DefaultAutoVertexLocation,
	}, false); err != nil {
		t.Fatal(err)
	}

	// 1. kais-cli models --check=true probes using FallbackSecrets + Vertex readiness.
	var modelsOut, modelsErr bytes.Buffer
	cmdModels := newRootCmd(cliDeps{
		stdin:      strings.NewReader(""),
		stdout:     &modelsOut,
		stderr:     &modelsErr,
		httpClient: hermeticClient,
	})
	cmdModels.SetArgs([]string{"--config", cfgDir, "--format", "json", "models", "--check"})
	if err := cmdModels.Execute(); err != nil {
		t.Fatalf("kais-cli models --check failed: %v\n%s", err, modelsErr.String())
	}
	var healthList []engine.ModelHealth
	if err := json.Unmarshal(modelsOut.Bytes(), &healthList); err != nil {
		t.Fatalf("decode models JSON: %v\n%s", err, modelsOut.String())
	}
	byProf := map[string]engine.ModelHealth{}
	for _, h := range healthList {
		byProf[h.Profile] = h
	}
	if !byProf["saved-openai"].Healthy {
		t.Fatalf("I4: expected saved-openai healthy via FallbackSecrets, got %+v", byProf["saved-openai"])
	}
	if !byProf["saved-vertex"].Healthy {
		t.Fatalf("I4: expected saved-vertex healthy via ADC, got %+v", byProf["saved-vertex"])
	}

	// 2. kais-cli ask uses FallbackSecrets from credentials.yaml cleanly without os.Getenv.
	var askOut, askErr bytes.Buffer
	cmdAsk := newRootCmd(cliDeps{
		stdin:      strings.NewReader(""),
		stdout:     &askOut,
		stderr:     &askErr,
		sessionDir: t.TempDir(),
		auditPath:  filepath.Join(t.TempDir(), "audit.jsonl"),
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			return k8s.NewStaticContextManager("gke_my-cli-vertex-proj-1_us-central1_c",
				k8s.StaticContext{Name: "gke_my-cli-vertex-proj-1_us-central1_c", Cluster: "gke", Reader: newCLIFixture()}), nil
		},
		httpClient: hermeticClient,
	})
	cmdAsk.SetArgs([]string{"--config", cfgDir, "ask", "check status"})
	if err := cmdAsk.Execute(); err != nil {
		t.Fatalf("kais-cli ask with FallbackSecrets failed: %v\n%s", err, askErr.String())
	}
	if !strings.Contains(askOut.String(), "fallback-secret-ask-ok") {
		t.Fatalf("expected ask reply using FallbackSecrets, got:\n%s", askOut.String())
	}

	// 3. kais-cli doctor --format json probes with FallbackSecrets and scrubs secrets.
	var docOut bytes.Buffer
	cmdDoc := newRootCmd(cliDeps{
		stdin:  strings.NewReader(""),
		stdout: &docOut,
		stderr: io.Discard,
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			return k8s.NewStaticContextManager("gke_my-cli-vertex-proj-1_us-central1_c",
				k8s.StaticContext{Name: "gke_my-cli-vertex-proj-1_us-central1_c", Cluster: "gke", Reader: newCLIFixture()}), nil
		},
		ollamaProbe: func(context.Context) (string, bool) { return "", false },
		httpClient:  hermeticClient,
	})
	cmdDoc.SetArgs([]string{"--config", cfgDir, "--format", "json", "doctor"})
	_ = cmdDoc.Execute()
	if strings.Contains(docOut.String(), "sk-proj-cli-fallback-777") || strings.Contains(docOut.String(), "ya29.hermetic-cli-vertex-tok") {
		t.Fatalf("doctor leaked secret: %s", docOut.String())
	}
	var docRep engine.DoctorReport
	if err := json.Unmarshal(docOut.Bytes(), &docRep); err != nil {
		t.Fatalf("decode doctor JSON: %v\n%s", err, docOut.String())
	}
	foundAI := false
	for _, c := range docRep.Checks {
		if c.Name == "ai-profiles" {
			foundAI = true
			if c.Status != engine.DoctorStatusPass || !strings.Contains(c.Summary, "2/2 AI profile(s) healthy") {
				t.Errorf("doctor ai-profiles expected 2/2 healthy pass, got %+v", c)
			}
		}
	}
	if !foundAI {
		t.Fatalf("doctor report missing ai-profiles check: %+v", docRep)
	}
}

type cliRoundTripFunc func(*http.Request) (*http.Response, error)

func (f cliRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}
