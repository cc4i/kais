package orchestrator_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/health"
	"github.com/cc4i/kais/kaiscore/pkg/orchestrator"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// ---------------------------------------------------------------------------
// Fakes
// ---------------------------------------------------------------------------

type orchPodLogCall struct {
	ns        string
	pod       string
	container string
	opts      engine.LogOptions
}

type orchFakeReader struct {
	name      string
	docs      map[engine.GVR][]engine.ResourceDoc
	metrics   *engine.MetricsSnapshot
	logs      map[string]string
	getErrors map[engine.GVR]error

	mu          sync.Mutex
	listCalls   int
	listNS      map[engine.GVR][]string
	podLogCalls []orchPodLogCall
	logsClosed  []bool
	dryRunCalls int
	applyCalls  int
}

func (f *orchFakeReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	return &engine.ServerCapabilities{ServerVersion: "v1.34.0", Major: 1, Minor: 34, EndpointSlices: true, MetricsServer: true}, nil
}
func (f *orchFakeReader) ResolveGVR(_ context.Context, short string) (engine.GVR, error) {
	switch strings.ToLower(strings.TrimPrefix(short, ":")) {
	case "po", "pod", "pods":
		return engine.GVRPods, nil
	case "no", "node", "nodes":
		return engine.GVRNodes, nil
	case "deploy", "deployment", "deployments":
		return engine.GVRDeployments, nil
	case "sts", "statefulset", "statefulsets":
		return engine.GVRStatefulSets, nil
	case "ds", "daemonset", "daemonsets":
		return engine.GVRDaemonSets, nil
	case "rs", "replicaset", "replicasets":
		return engine.GVRReplicaSets, nil
	case "job", "jobs":
		return engine.GVRJobs, nil
	case "cj", "cronjob", "cronjobs":
		return engine.GVRCronJobs, nil
	case "svc", "service", "services":
		return engine.GVRServices, nil
	case "ns", "namespace", "namespaces":
		return engine.GVRNamespaces, nil
	case "sec", "secret", "secrets":
		return engine.GVRSecrets, nil
	case "cm", "configmap", "configmaps":
		return engine.GVRConfigMaps, nil
	default:
		return engine.GVR{}, fmt.Errorf("unknown resource %q", short)
	}
}
func (f *orchFakeReader) PreferredGVR(_ context.Context, candidates ...engine.GVR) (engine.GVR, bool, error) {
	if len(candidates) > 0 {
		return candidates[0], true, nil
	}
	return engine.GVR{}, false, nil
}
func (f *orchFakeReader) Get(_ context.Context, gvr engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
	if err := f.getErrors[gvr]; err != nil {
		return nil, err
	}
	for _, d := range f.docs[gvr] {
		if d.Ref.Namespace == ns && d.Ref.Name == name {
			cp := d
			return &cp, nil
		}
	}
	return nil, io.EOF
}
func (f *orchFakeReader) List(_ context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	f.mu.Lock()
	f.listCalls++
	if f.listNS == nil {
		f.listNS = map[engine.GVR][]string{}
	}
	f.listNS[gvr] = append(f.listNS[gvr], opts.Namespace)
	f.mu.Unlock()
	var out []engine.ResourceDoc
	for _, d := range f.docs[gvr] {
		if opts.Namespace == "" || d.Ref.Namespace == "" || d.Ref.Namespace == opts.Namespace {
			out = append(out, d)
		}
	}
	return out, nil
}
func (f *orchFakeReader) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listCalls
}
func (f *orchFakeReader) namespacesFor(gvr engine.GVR) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.listNS[gvr]...)
}
func (f *orchFakeReader) Describe(context.Context, engine.GVR, string, string) (string, error) {
	return "kind: Pod\n", nil
}
func (f *orchFakeReader) PodLogs(_ context.Context, ns, pod, container string, opts engine.LogOptions) (io.ReadCloser, error) {
	closed := false
	f.mu.Lock()
	f.podLogCalls = append(f.podLogCalls, orchPodLogCall{ns: ns, pod: pod, container: container, opts: opts})
	f.logsClosed = append(f.logsClosed, false)
	idx := len(f.logsClosed) - 1
	f.mu.Unlock()
	_ = closed
	// Track close inside a slice-safe closure.
	return &funcCloseReader{Reader: strings.NewReader(f.logs[ns+"/"+pod]), onClose: func() {
		f.mu.Lock()
		f.logsClosed[idx] = true
		f.mu.Unlock()
	}}, nil
}

type funcCloseReader struct {
	io.Reader
	onClose func()
}

func (f *funcCloseReader) Close() error {
	if f.onClose != nil {
		f.onClose()
	}
	return nil
}

func (f *orchFakeReader) lastPodLogCall() (orchPodLogCall, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.podLogCalls) == 0 {
		return orchPodLogCall{}, false
	}
	return f.podLogCalls[len(f.podLogCalls)-1], true
}

func (f *orchFakeReader) allLogsClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.logsClosed {
		if !c {
			return false
		}
	}
	return true
}
func (f *orchFakeReader) Metrics(context.Context, string) (*engine.MetricsSnapshot, error) {
	if f.metrics == nil {
		return &engine.MetricsSnapshot{Available: false}, nil
	}
	return f.metrics, nil
}
func (f *orchFakeReader) CanI(context.Context, string, engine.GVR, string, string) (bool, error) {
	return true, nil
}
func (f *orchFakeReader) DryRunPatch(_ context.Context, gvr engine.GVR, ns, name string, patch []byte, pt engine.PatchType) (*engine.PatchPreview, error) {
	f.mu.Lock()
	f.dryRunCalls++
	f.mu.Unlock()
	return &engine.PatchPreview{Target: engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name}, PatchType: pt, AppliedPatch: string(patch), DryRunPassed: true}, nil
}
func (f *orchFakeReader) ApplyPatch(_ context.Context, gvr engine.GVR, ns, name string, _ []byte, _ engine.PatchType) (*engine.ResourceDoc, error) {
	f.mu.Lock()
	f.applyCalls++
	f.mu.Unlock()
	return &engine.ResourceDoc{Ref: engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name}}, nil
}
func (f *orchFakeReader) Close() {}

type fakeCtxMgr struct {
	mu       sync.Mutex
	current  string
	readers  map[string]engine.ClusterReader
	clusters map[string]string
}

func newFakeCtxMgr(readers map[string]engine.ClusterReader) *fakeCtxMgr {
	clusters := map[string]string{}
	for n := range readers {
		clusters[n] = "gke-" + strings.TrimSuffix(n, "-gke")
	}
	return &fakeCtxMgr{current: "dev-gke", readers: readers, clusters: clusters}
}

func (m *fakeCtxMgr) names() []string {
	out := make([]string, 0, len(m.readers))
	for n := range m.readers {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
func (m *fakeCtxMgr) CurrentContext() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.current
}
func (m *fakeCtxMgr) CurrentReader() (engine.ClusterReader, error) {
	_, r, err := m.Current()
	return r, err
}
func (m *fakeCtxMgr) Current() (string, engine.ClusterReader, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.readers[m.current]
	if !ok {
		return "", nil, errors.New("no active context")
	}
	return m.current, r, nil
}
func (m *fakeCtxMgr) ListContexts() ([]engine.ContextInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []engine.ContextInfo
	for _, n := range m.names() {
		out = append(out, engine.ContextInfo{Name: n, Cluster: m.clusters[n], Active: n == m.current})
	}
	return out, nil
}
func (m *fakeCtxMgr) SwitchContext(name string) (engine.ClusterReader, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.readers[strings.TrimSpace(name)]
	if !ok {
		return nil, fmt.Errorf("kube context %q is not configured in local kubeconfig (allowed local contexts: %s)", name, strings.Join(m.names(), ", "))
	}
	m.current = strings.TrimSpace(name)
	return r, nil
}
func (m *fakeCtxMgr) Close() {}

type stubDecisionRouter struct {
	calls  int
	result *engine.DecisionResult
	err    error
}

func (s *stubDecisionRouter) Route(context.Context, engine.DecisionRequest) (*engine.DecisionResult, error) {
	s.calls++
	return s.result, s.err
}
func (s *stubDecisionRouter) Mode() string { return "gemini-decision" }

type stubDeepAgent struct {
	calls     int
	lastReq   engine.DeepAnalysisRequest
	result    *engine.DeepAnalysisResult
	err       error
	onAnalyze func()
}

func (s *stubDeepAgent) Analyze(_ context.Context, req engine.DeepAnalysisRequest, onDelta func(engine.StreamDelta)) (*engine.DeepAnalysisResult, error) {
	s.calls++
	s.lastReq = req
	if s.onAnalyze != nil {
		s.onAnalyze()
	}
	if onDelta != nil {
		onDelta(engine.StreamDelta{Text: "Root cause: CFS throttling at 42%.", Done: true})
	}
	if s.err != nil {
		return nil, s.err
	}
	if s.result != nil {
		return s.result, nil
	}
	return &engine.DeepAnalysisResult{
		Narrative:       "Root cause: CFS throttling at 42%.",
		Provider:        engine.ProviderGemini,
		Model:           "gemini-4-neon",
		OutboundPayload: `{"redacted":true}`,
	}, nil
}
func (s *stubDeepAgent) CheckModels(context.Context) ([]engine.ModelHealth, error) { return nil, nil }
func (s *stubDeepAgent) LastOutboundPayload() string                               { return `{"fallback":true}` }

func newTestFixtureReader(name string) *orchFakeReader {
	return &orchFakeReader{
		name: name,
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRPods: {{
				APIVersion: "v1", Kind: "Pod",
				Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout-api-1"},
				Labels: map[string]string{"app": "checkout-api"},
				Raw:    map[string]any{"spec": map[string]any{"nodeName": name + "-node-1", "containers": []any{map[string]any{"name": "app"}}}, "status": map[string]any{"phase": "Running"}},
			}},
			engine.GVRNodes: {{
				APIVersion: "v1", Kind: "Node",
				Ref: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: name + "-node-1"},
				Raw: map[string]any{"status": map[string]any{"nodeInfo": map[string]any{"kubeletVersion": "v1.34.0"}, "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}},
			}},
			engine.GVRDeployments: {{
				APIVersion: "apps/v1", Kind: "Deployment",
				Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"},
				Raw: map[string]any{"spec": map[string]any{"replicas": int64(2), "selector": map[string]any{"matchLabels": map[string]any{"app": "checkout-api"}}}},
			}},
		},
		metrics: &engine.MetricsSnapshot{
			Available: true,
			Pods: []engine.PodMetrics{{
				Namespace: "prod", Name: "checkout-api-1",
				Containers: []engine.ContainerMetrics{{Name: "app", CFSPeriods: 1000, CFSThrottled: 420}},
			}},
		},
		logs: map[string]string{"prod/checkout-api-1": "ERROR status=503 latency_ms=412\n"},
	}
}

func devProdGate(t *testing.T) (*policy.Gate, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	return policy.NewGate(config.PolicyConfig{
		DefaultMode:      engine.PolicyObserve,
		ContextOverrides: map[string]engine.PolicyMode{"dev-gke": engine.PolicyPropose},
	}, false, policy.NewAuditStore(path)), path
}

// ---------------------------------------------------------------------------
// Tier 0
// ---------------------------------------------------------------------------

func TestOrchestratorTier0ResourceTablesZeroAICalls(t *testing.T) {
	t.Parallel()

	router := &stubDecisionRouter{}
	deep := &stubDeepAgent{}
	reader := newTestFixtureReader("prod")
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         reader,
		DecisionRouter: router,
		DeepAgent:      deep,
		PolicyGate:     policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, nil),
		Scrubber:       redact.DefaultScrubber(),
		ClusterContext: "prod-gke",
		Namespace:      "prod",
	})
	ctx := context.Background()

	po, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":po -n prod"}, nil)
	if err != nil {
		t.Fatalf(":po: %v", err)
	}
	if po.Tier != engine.TierLocalFast || po.Kind != engine.ViewDynamicTable || po.Title != "PO (prod)" || po.RouterMode != "tier0-local" {
		t.Fatalf("unexpected :po header: %+v", po)
	}
	if len(po.Columns) != 7 || po.Columns[1].Name != "READY" || len(po.Rows) != 1 || po.Rows[0].Cells[0] != "checkout-api-1" {
		t.Fatalf("unexpected :po table: cols=%v rows=%v", po.Columns, po.Rows)
	}

	no, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":no -n prod"}, nil)
	if err != nil {
		t.Fatalf(":no: %v", err)
	}
	if no.Title != "NO (prod-gke)" || len(no.Columns) != 7 || no.Columns[0].Name != "NAME" || no.Columns[5].Name != "VERSION" {
		t.Fatalf("unexpected :no view: %+v", no)
	}
	if got := reader.namespacesFor(engine.GVRNodes); len(got) != 1 || got[0] != "" {
		t.Fatalf("cluster-scoped :no must list with empty namespace, got %v", got)
	}

	all, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "deploy", Namespace: ""}, nil)
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}
	if all.Title != "DEPLOY (prod)" || all.Columns[2].Name != "UP-TO-DATE" {
		t.Fatalf("unexpected deploy view: %+v", all)
	}

	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":bogus"}, nil); err == nil {
		t.Fatalf("expected unknown resource error")
	}
	if router.calls != 0 || deep.calls != 0 {
		t.Fatalf("expected 0 AI calls on Tier 0, got s1=%d s2=%d", router.calls, deep.calls)
	}

	anon := orchestrator.New(orchestrator.Dependencies{Reader: newTestFixtureReader("x")})
	nv, err := anon.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":no"}, nil)
	if err != nil || nv.Title != "NO" {
		t.Fatalf("empty context title = %q (err=%v), want NO", nv.Title, err)
	}
	pv, err := anon.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":po"}, nil)
	if err != nil || pv.Title != "PO (all namespaces)" {
		t.Fatalf("empty namespace title = %q (err=%v)", pv.Title, err)
	}

	noReader := orchestrator.New(orchestrator.Dependencies{})
	if _, err := noReader.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "health"}, nil); err == nil {
		t.Fatalf("expected error without reader")
	}
}

func TestOrchestratorCtxListSwitchPolicyRebindAndUndoIsolation(t *testing.T) {
	t.Parallel()

	dev := newTestFixtureReader("dev")
	prod := newTestFixtureReader("prod")
	mgr := newFakeCtxMgr(map[string]engine.ClusterReader{"dev-gke": dev, "prod-gke": prod})
	gate, _ := devProdGate(t)
	if err := gate.Store().Append(policy.AuditRecord{
		ID: "aud-dev-1", Context: "dev-gke", PolicyMode: engine.PolicyPropose, Action: "patch",
		Target:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"},
		PreApplyYAML: "spec:\n  replicas: 2\n", Decision: "applied", Approved: true,
	}); err != nil {
		t.Fatalf("seed audit: %v", err)
	}
	router := &stubDecisionRouter{}
	deep := &stubDeepAgent{}
	orch := orchestrator.New(orchestrator.Dependencies{
		ContextManager: mgr,
		DecisionRouter: router,
		DeepAgent:      deep,
		PolicyGate:     gate,
		Scrubber:       redact.DefaultScrubber(),
		Namespace:      "prod",
	})
	ctx := context.Background()
	if ws := orch.Workspace(); ws.ClusterContext != "dev-gke" || ws.PolicyMode != engine.PolicyPropose {
		t.Fatalf("initial workspace = %+v", ws)
	}

	list, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":ctx"}, nil)
	if err != nil {
		t.Fatalf(":ctx: %v", err)
	}
	if len(list.Columns) != 4 || list.Columns[0].Name != "ACTIVE" || len(list.Rows) != 2 || list.Rows[0].Cells[0] != "*" || list.Rows[0].Cells[3] != "propose" || list.Rows[1].Cells[3] != "observe" {
		t.Fatalf("unexpected :ctx view: %+v", list)
	}

	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "perf checkout-api -n prod"}, nil); err != nil {
		t.Fatalf("perf: %v", err)
	}
	if orch.Workspace().ActiveResource == nil {
		t.Fatalf("perf should set ActiveResource")
	}

	sw, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "ctx prod-gke"}, nil)
	if err != nil {
		t.Fatalf("ctx prod-gke: %v", err)
	}
	if !strings.Contains(sw.Subtitle, "prod-gke") || !strings.Contains(sw.Subtitle, "not modified") || sw.Rows[1].Cells[0] != "*" {
		t.Fatalf("unexpected switch view: %+v", sw)
	}
	ws := orch.Workspace()
	if ws.ClusterContext != "prod-gke" || ws.PolicyMode != engine.PolicyObserve || ws.Namespace != "" || ws.ActiveResource != nil {
		t.Fatalf("workspace after switch = %+v", ws)
	}

	before := prod.calls()
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "health"}, nil); err != nil {
		t.Fatalf("health after switch: %v", err)
	}
	if prod.calls() == before {
		t.Fatalf("health must read from the switched prod reader")
	}

	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionUndo, Input: "aud-dev-1 --dry-run"}, nil); err == nil || !strings.Contains(err.Error(), "belongs to context dev-gke, active context is prod-gke") {
		t.Fatalf("cross-context undo err = %v", err)
	}
	if prod.dryRunCalls != 0 || prod.applyCalls != 0 {
		t.Fatalf("cross-context undo reached prod reader: dryRun=%d apply=%d", prod.dryRunCalls, prod.applyCalls)
	}

	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":ctx dev-gke"}, nil); err != nil {
		t.Fatalf("switch back: %v", err)
	}
	undo, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionUndo, Input: "aud-dev-1 --dry-run"}, nil)
	if err != nil || undo.Kind != engine.ViewDiffConfirmation || dev.dryRunCalls != 1 {
		t.Fatalf("same-context undo preview: view=%+v err=%v devDryRun=%d", undo, err, dev.dryRunCalls)
	}
	applied, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionUndo, Input: "aud-dev-1"}, nil)
	if err != nil || !strings.Contains(applied.Title, "Applied") || dev.applyCalls != 1 {
		t.Fatalf("same-context undo apply: view=%+v err=%v devApply=%d", applied, err, dev.applyCalls)
	}

	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":ctx ghost"}, nil); err == nil || !strings.Contains(err.Error(), "dev-gke, prod-gke") {
		t.Fatalf(":ctx ghost err = %v", err)
	}
	if router.calls != 0 || deep.calls != 0 {
		t.Fatalf("ctx flows must not call AI: s1=%d s2=%d", router.calls, deep.calls)
	}

	noMgr := orchestrator.New(orchestrator.Dependencies{Reader: dev, ClusterContext: "dev-gke"})
	if _, err := noMgr.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":ctx"}, nil); err == nil || !strings.Contains(err.Error(), "context management unavailable") {
		t.Fatalf("nil ContextManager :ctx err = %v", err)
	}
	if _, err := noMgr.Dispatch(ctx, engine.Action{Kind: engine.ActionUndo, Input: "aud-dev-1"}, nil); err == nil {
		t.Fatalf("undo without policy gate should error")
	}
}

// ---------------------------------------------------------------------------
// Natural language (LLM-only)
// ---------------------------------------------------------------------------

func TestNaturalLanguageFailsFastWithoutAI(t *testing.T) {
	t.Parallel()

	reader := newTestFixtureReader("prod")
	router := &stubDecisionRouter{result: &engine.DecisionResult{ViewKind: engine.ViewDynamicTable}}
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         reader,
		DecisionRouter: router,
		PolicyGate:     policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, nil),
		Scrubber:       redact.DefaultScrubber(),
		ClusterContext: "prod-gke",
	})
	ctx := context.Background()
	_, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "list all nodes Authorization: Bearer secret_tok_1234567890"}, nil)
	var notCfg *orchestrator.AINotConfiguredError
	if !errors.As(err, &notCfg) {
		t.Fatalf("expected *AINotConfiguredError, got %v", err)
	}
	if !strings.Contains(err.Error(), "no AI model configured") || !strings.Contains(err.Error(), "kais.yaml") {
		t.Fatalf("error must guide configuration: %v", err)
	}
	if strings.Contains(notCfg.Query, "secret_tok_1234567890") || !strings.Contains(notCfg.Query, "<REDACTED>") {
		t.Fatalf("query must be scrubbed: %q", notCfg.Query)
	}
	if reader.calls() != 0 || router.calls != 0 {
		t.Fatalf("fail-fast must not touch cluster or S1: list=%d s1=%d", reader.calls(), router.calls)
	}

	_, err = orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "diagnose deployment/checkout-api -n prod", Deep: true}, nil)
	if !errors.As(err, &notCfg) {
		t.Fatalf("diagnose --deep without AI must fail fast, got %v", err)
	}
}

func TestNaturalLanguageDecisionRouterErrorsAndMutationGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	newOrch := func(router engine.DecisionRouter, deep engine.DeepAgent, gate *policy.Gate) *orchestrator.Orchestrator {
		return orchestrator.New(orchestrator.Dependencies{
			Reader: newTestFixtureReader("prod"), DecisionRouter: router, DeepAgent: deep, PolicyGate: gate,
			Scrubber: redact.DefaultScrubber(), ClusterContext: "prod-gke", Namespace: "prod",
		})
	}
	observe := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, nil)
	sampleView := &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Pods (prod)", Tier: engine.TierLocalFast}

	// System 1 routing lives strictly in EnrichView; ErrDecisionUnavailable degrades deterministically to TierLocalFast.
	unavailable := &stubDecisionRouter{err: fmt.Errorf("%w: offline", engine.ErrDecisionUnavailable)}
	enr, err := newOrch(unavailable, nil, observe).EnrichView(ctx, sampleView)
	if err != nil || enr == nil || enr.SourceTier != engine.TierLocalFast {
		t.Fatalf("EnrichView ErrDecisionUnavailable = (%+v, %v), want TierLocalFast fallback", enr, err)
	}

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	canceled := &stubDecisionRouter{err: context.Canceled}
	if _, err := newOrch(canceled, nil, observe).EnrichView(canceledCtx, sampleView); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled EnrichView must propagate context.Canceled: err=%v", err)
	}

	broken := &stubDecisionRouter{err: errors.New("boom")}
	enrBroken, err := newOrch(broken, nil, observe).EnrichView(ctx, sampleView)
	if err != nil || enrBroken == nil || enrBroken.SourceTier != engine.TierLocalFast {
		t.Fatalf("EnrichView unexpected S1 error must degrade locally: enr=%+v err=%v", enrBroken, err)
	}

	// Natural-language prompts route directly to System 2 without invoking System 1 DecisionRouter.Route,
	// so advisory write-verb queries pass in observe mode while actual HITL confirmation fails closed.
	deep := &stubDeepAgent{}
	mutate := &stubDecisionRouter{result: &engine.DecisionResult{ViewKind: engine.ViewDiffConfirmation, MutationIntent: true, RouterMode: "gemini-decision"}}
	v, err := newOrch(mutate, deep, observe).Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "how should I scale checkout-api to 10 replicas?"}, nil)
	if err != nil || deep.calls != 1 || mutate.calls != 0 || v.Tier != engine.TierSystem2Deep {
		t.Fatalf("NL must route directly to S2 without S1 gate: view=%+v err=%v s2=%d s1=%d", v, err, deep.calls, mutate.calls)
	}

	confAgent := &stubConfirmAgentForSession{confirmRes: &engine.DeepAnalysisResult{ConfirmOutcome: "applied"}}
	var denied *policy.DeniedError
	_, err = newOrch(mutate, confAgent, observe).Dispatch(ctx, engine.Action{
		Kind: engine.ActionConfirm,
		Confirm: &engine.ConfirmationDecision{
			ConfirmationID: "c-obs",
			Approved:       true,
		},
	}, nil)
	if !errors.As(err, &denied) {
		t.Fatalf("observe must fail closed on approved mutation confirmation: err=%v", err)
	}
	if _, err := newOrch(mutate, confAgent, nil).Dispatch(ctx, engine.Action{
		Kind: engine.ActionConfirm,
		Confirm: &engine.ConfirmationDecision{
			ConfirmationID: "c-nil",
			Approved:       true,
		},
	}, nil); !errors.As(err, &denied) {
		t.Fatalf("nil PolicyGate must fail closed on approved mutation confirmation: err=%v", err)
	}
}

func TestNaturalLanguageCapturedViewChipsAndContextSync(t *testing.T) {
	t.Parallel()

	dev := newTestFixtureReader("dev")
	prod := newTestFixtureReader("prod")
	mgr := newFakeCtxMgr(map[string]engine.ClusterReader{"dev-gke": dev, "prod-gke": prod})
	gate, _ := devProdGate(t)
	nodes := engine.FormatResourceTable("NODES (prod-gke)", engine.GVRNodes, prod.docs[engine.GVRNodes], engine.TierSystem2Deep)
	nodes.Chips = []engine.ActionChip{
		{Hotkey: "1", Label: "Health again", Command: "health", Tier: engine.TierLocalFast},
		{Hotkey: "4", Label: "Upgrade", Command: "upgrade-check", Tier: engine.TierLocalFast},
		{Hotkey: "5", Label: "Topo", Command: "topo", Tier: engine.TierLocalFast},
	}
	deep := &stubDeepAgent{
		onAnalyze: func() { _, _ = mgr.SwitchContext("prod-gke") },
		result: &engine.DeepAnalysisResult{
			Narrative:        "prod-gke has 1 Ready node.",
			Provider:         engine.ProviderGemini,
			Model:            "gemini-4-neon",
			OutboundPayload:  `{"payload":"<REDACTED>"}`,
			CapturedView:     nodes,
			AutoSwitchCanvas: true,
			SuggestedChips: []engine.ActionChip{
				{Hotkey: "1", Label: "Pods", Command: ":po", Tier: engine.TierLocalFast},
				{Hotkey: "2", Label: "", Command: "broken", Tier: engine.TierLocalFast},
				{Hotkey: "3", Label: "Health", Command: "health", Tier: engine.TierLocalFast},
			},
			ActiveContext: "prod-gke",
			ActivePolicy:  engine.PolicyObserve,
		},
	}
	router := &stubDecisionRouter{result: &engine.DecisionResult{
		ViewKind: engine.ViewDynamicTable, RouterMode: "gemini-decision",
		Chips: []engine.ActionChip{
			{Hotkey: "1", Label: "Health again", Command: "health", Tier: engine.TierLocalFast},
			{Hotkey: "4", Label: "Upgrade", Command: "upgrade-check", Tier: engine.TierLocalFast},
			{Hotkey: "5", Label: "Topo", Command: "topo", Tier: engine.TierLocalFast},
		},
	}}
	orch := orchestrator.New(orchestrator.Dependencies{
		ContextManager: mgr, DecisionRouter: router, DeepAgent: deep, PolicyGate: gate,
		Scrubber: redact.DefaultScrubber(), Namespace: "dev",
	})
	var streamed strings.Builder
	target := &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "dev", Name: "x"}
	v, err := orch.Dispatch(context.Background(), engine.Action{
		Kind: engine.ActionNaturalLanguage, Input: "switch to prod and list all nodes", Target: target, SessionID: "sess-9",
	}, func(d engine.StreamDelta) { streamed.WriteString(d.Text) })
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if err := v.Validate(); err != nil {
		t.Fatalf("ViewSpec invalid: %v", err)
	}
	if router.calls != 0 {
		t.Fatalf("NL must not call System 1 router, got %d calls", router.calls)
	}
	if v.Tier != engine.TierSystem2Deep || v.RouterMode != "gemini/gemini-4-neon" || v.Narrative != "prod-gke has 1 Ready node." {
		t.Fatalf("unexpected S2 view header: %+v", v)
	}
	if len(v.Rows) != 1 || v.Rows[0].Cells[0] != "prod-node-1" || v.Columns[1].Name != "STATUS" {
		t.Fatalf("expected captured Nodes table, got %+v", v)
	}
	if nodes.Tier != engine.TierSystem2Deep || nodes.Narrative != "" {
		t.Fatalf("orchestrator must not mutate the agent's captured view in place")
	}
	if len(v.Chips) != 4 || v.Chips[0].Command != ":po" || v.Chips[1].Command != "health" || v.Chips[2].Command != "upgrade-check" || v.Chips[3].Command != "topo" {
		t.Fatalf("chip precedence/dedupe/validation wrong: %+v", v.Chips)
	}
	// Verify System 1 EnrichView merges/dedupes router chips cleanly.
	enr, enrErr := orch.EnrichView(context.Background(), nodes)
	if enrErr != nil || enr == nil || enr.SourceTier != engine.TierSystem1Fast || router.calls != 1 {
		t.Fatalf("EnrichView S1 chip merge failed: enr=%+v err=%v calls=%d", enr, enrErr, router.calls)
	}
	if deep.lastReq.Workspace.SessionID != "sess-9" || deep.lastReq.Workspace.ClusterContext != "dev-gke" || deep.lastReq.Workspace.Namespace != "dev" {
		t.Fatalf("unexpected S2 request workspace: %+v", deep.lastReq.Workspace)
	}
	if !strings.Contains(streamed.String(), "CFS") {
		t.Fatalf("expected streamed delta")
	}
	ws := orch.Workspace()
	if ws.ClusterContext != "prod-gke" || ws.PolicyMode != engine.PolicyObserve || ws.Namespace != "" || ws.ActiveResource != nil {
		t.Fatalf("workspace not synced after conversational switch: %+v", ws)
	}
	if ws.LastPayload != "" || ws.ActiveView != engine.ViewDynamicTable || ws.SessionID != "" {
		t.Fatalf("workspace payload/view/session not cleared after conversational switch: %+v", ws)
	}
}

func TestNaturalLanguageNarrativeOnlyAndAnalyzeErrorStillSyncs(t *testing.T) {
	t.Parallel()

	dev := newTestFixtureReader("dev")
	prod := newTestFixtureReader("prod")
	mgr := newFakeCtxMgr(map[string]engine.ClusterReader{"dev-gke": dev, "prod-gke": prod})
	gate, _ := devProdGate(t)

	plain := &stubDeepAgent{result: &engine.DeepAnalysisResult{Narrative: "Kubernetes uses etcd."}}
	orch := orchestrator.New(orchestrator.Dependencies{ContextManager: mgr, DeepAgent: plain, PolicyGate: gate})
	v, err := orch.Dispatch(context.Background(), engine.Action{Kind: engine.ActionNaturalLanguage, Input: "what stores cluster state?"}, nil)
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if v.Title != "kais AI Response" || v.Kind != engine.ViewDynamicTable || v.RouterMode != "system2" || len(v.Rows) != 0 || v.Narrative != "Kubernetes uses etcd." {
		t.Fatalf("unexpected narrative-only view: %+v", v)
	}
	if orch.Workspace().LastPayload != `{"fallback":true}` {
		t.Fatalf("expected LastOutboundPayload fallback, got %q", orch.Workspace().LastPayload)
	}
	modelOnly := &stubDeepAgent{result: &engine.DeepAnalysisResult{Narrative: "ok", Model: "gemma-4-26b-a4b-it"}}
	mv, _ := orchestrator.New(orchestrator.Dependencies{Reader: dev, DeepAgent: modelOnly}).Dispatch(context.Background(), engine.Action{Kind: engine.ActionNaturalLanguage, Input: "hi"}, nil)
	if mv.RouterMode != "gemma-4-26b-a4b-it" {
		t.Fatalf("RouterMode with model only = %q", mv.RouterMode)
	}

	failing := &stubDeepAgent{onAnalyze: func() { _, _ = mgr.SwitchContext("prod-gke") }, err: errors.New("model exploded")}
	orch2 := orchestrator.New(orchestrator.Dependencies{ContextManager: mgr, DeepAgent: failing, PolicyGate: gate})
	if _, err := orch2.Dispatch(context.Background(), engine.Action{Kind: engine.ActionNaturalLanguage, Input: "switch and fail"}, nil); err == nil {
		t.Fatalf("expected Analyze error")
	}
	if ws := orch2.Workspace(); ws.ClusterContext != "prod-gke" || ws.PolicyMode != engine.PolicyObserve {
		t.Fatalf("workspace must re-sync even when Analyze errors: %+v", ws)
	}
}

// ---------------------------------------------------------------------------
// CLI verbs
// ---------------------------------------------------------------------------

func TestOrchestratorCLIVerbsDiagnoseDeepAndPopView(t *testing.T) {
	t.Parallel()

	dev := newTestFixtureReader("dev")
	prod := newTestFixtureReader("prod")
	mgr := newFakeCtxMgr(map[string]engine.ClusterReader{"dev-gke": dev, "prod-gke": prod})
	gate, _ := devProdGate(t)
	deep := &stubDeepAgent{}
	orch := orchestrator.New(orchestrator.Dependencies{ContextManager: mgr, DeepAgent: deep, PolicyGate: gate, Scrubber: redact.DefaultScrubber(), Namespace: "prod"})
	ctx := context.Background()

	for _, tc := range []struct {
		input string
		deep  bool
		want  engine.ViewKind
	}{
		{"health -n prod", false, engine.ViewDynamicTable},
		{"upgrade-check --namespace=prod", false, engine.ViewDynamicTable},
		{"perf checkout-api -n prod", false, engine.ViewPerformanceCanvas},
		{"topo checkout-api -n prod", false, engine.ViewTopologyGraph},
		{"diagnose deployment/checkout-api -n prod", false, engine.ViewPerformanceCanvas},
	} {
		v, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: tc.input, Deep: tc.deep}, nil)
		if err != nil {
			t.Fatalf("Dispatch(%q): %v", tc.input, err)
		}
		if v.Kind != tc.want || v.Tier != engine.TierLocalFast {
			t.Errorf("Dispatch(%q) = %q/%q, want %q/tier0-local", tc.input, v.Kind, v.Tier, tc.want)
		}
	}
	if deep.calls != 0 {
		t.Fatalf("non-deep CLI verbs must not call S2")
	}

	dv, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "diagnose deployment/checkout-api -n prod", Deep: true}, nil)
	if err != nil {
		t.Fatalf("diagnose --deep: %v", err)
	}
	if dv.Tier != engine.TierSystem2Deep || dv.RouterMode != "gemini/gemini-4-neon" || !strings.Contains(dv.Narrative, "CFS") || dv.Health == nil {
		t.Fatalf("unexpected diagnose --deep view: %+v", dv)
	}
	if !strings.Contains(deep.lastReq.Query, "checkout-api") || deep.lastReq.Turn0Health == nil {
		t.Fatalf("diagnose --deep must seed Turn-0 evidence: %+v", deep.lastReq)
	}
	if orch.Workspace().ActiveResource == nil || orch.Workspace().LastPayload == "" {
		t.Fatalf("diagnose --deep should set ActiveResource and LastPayload")
	}

	switching := &stubDeepAgent{onAnalyze: func() { _, _ = mgr.SwitchContext("prod-gke") }}
	orch2 := orchestrator.New(orchestrator.Dependencies{ContextManager: mgr, DeepAgent: switching, PolicyGate: gate, Namespace: "prod"})
	if _, err := orch2.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "diagnose checkout-api -n prod", Deep: true}, nil); err != nil {
		t.Fatalf("diagnose --deep switching: %v", err)
	}
	if ws := orch2.Workspace(); ws.ClusterContext != "prod-gke" || ws.ActiveResource != nil {
		t.Fatalf("diagnose --deep must sync context and drop stale target: %+v", ws)
	}

	_, _ = mgr.SwitchContext("dev-gke")
	failing := &stubDeepAgent{onAnalyze: func() { _, _ = mgr.SwitchContext("prod-gke") }, err: errors.New("deep failure")}
	orch3 := orchestrator.New(orchestrator.Dependencies{ContextManager: mgr, DeepAgent: failing, PolicyGate: gate, Namespace: "prod"})
	if _, err := orch3.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "diagnose checkout-api -n prod", Deep: true}, nil); err == nil {
		t.Fatalf("expected diagnose --deep error")
	}
	if orch3.Workspace().ClusterContext != "prod-gke" {
		t.Fatalf("diagnose --deep error path must sync context")
	}

	if _, ok := orch.PopView(); !ok {
		t.Errorf("expected PopView to pop pushed views")
	}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: "bad", Input: "x"}, nil); err == nil {
		t.Errorf("expected error on invalid action kind")
	}
}

type stubResettableDeepAgent struct {
	mu          sync.Mutex
	calls       int
	resets      int
	livePayload string
	lastReq     engine.DeepAnalysisRequest
	onAnalyze   func(turn int)
	result      *engine.DeepAnalysisResult
	err         error
}

func (s *stubResettableDeepAgent) Analyze(_ context.Context, req engine.DeepAnalysisRequest, _ func(engine.StreamDelta)) (*engine.DeepAnalysisResult, error) {
	s.mu.Lock()
	s.calls++
	turn := s.calls
	s.lastReq = req
	s.mu.Unlock()
	if s.onAnalyze != nil {
		s.onAnalyze(turn)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	if s.result != nil {
		return s.result, nil
	}
	return &engine.DeepAnalysisResult{Narrative: "ok", Provider: engine.ProviderGemini, Model: "gemini-4-neon", OutboundPayload: s.livePayload}, nil
}
func (s *stubResettableDeepAgent) CheckModels(context.Context) ([]engine.ModelHealth, error) {
	return nil, nil
}
func (s *stubResettableDeepAgent) LastOutboundPayload() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.livePayload
}
func (s *stubResettableDeepAgent) ResetOutboundPayload() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resets++
	s.livePayload = ""
}
func (s *stubResettableDeepAgent) setLivePayload(p string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.livePayload = p
}

type stubOutboundRouter struct {
	mu      sync.Mutex
	payload string
	res     *engine.DecisionResult
	err     error
}

func (s *stubOutboundRouter) Route(context.Context, engine.DecisionRequest) (*engine.DecisionResult, error) {
	return s.res, s.err
}
func (s *stubOutboundRouter) Mode() string { return "gemini-decision" }
func (s *stubOutboundRouter) LastOutboundPayload() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.payload
}

func TestOrchestratorNewInitializesEmptyActiveViewAndNormalizesNS(t *testing.T) {
	t.Parallel()

	for _, rawNS := range []string{"all", "-", "ALL"} {
		orch := orchestrator.New(orchestrator.Dependencies{Reader: newTestFixtureReader("prod"), Namespace: rawNS})
		ws := orch.Workspace()
		if ws.Namespace != "" {
			t.Fatalf("New(Namespace=%q).Namespace = %q, want \"\"", rawNS, ws.Namespace)
		}
		if ws.ActiveView != "" || len(ws.ViewStack) != 0 {
			t.Fatalf("New must initialize empty ActiveView and ViewStack, got %+v", ws)
		}
	}

	noReader := orchestrator.New(orchestrator.Dependencies{ClusterContext: "dev-gke"})
	if _, err := noReader.Dispatch(context.Background(), engine.Action{Kind: engine.ActionShortcut, Input: ":po"}, nil); err == nil {
		t.Fatalf("expected error on missing reader")
	}
	if ws := noReader.Workspace(); ws.ActiveView != "" || len(ws.ViewStack) != 0 {
		t.Fatalf("failed initial dispatch must leave ActiveView/ViewStack empty, got %+v", ws)
	}
}

func TestOrchestratorParseFlagsNSContainersAndSettersDeepCopy(t *testing.T) {
	t.Parallel()

	reader := newTestFixtureReader("prod")
	reader.docs[engine.GVRNamespaces] = []engine.ResourceDoc{{
		Kind: "Namespace",
		Ref:  engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: "payments"},
		Raw:  map[string]any{"status": map[string]any{"phase": "Active"}},
	}}
	reader.docs[engine.GVRPods] = append(reader.docs[engine.GVRPods], engine.ResourceDoc{
		APIVersion: "v1", Kind: "Pod",
		Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "pay-1"},
		Labels: map[string]string{"app": "pay"},
		Raw:    map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "api"}, map[string]any{"name": "istio-proxy"}}}, "status": map[string]any{"phase": "Running"}},
	})
	reader.logs["payments/pay-1"] = "ERROR status=500 boom\n"

	orch := orchestrator.New(orchestrator.Dependencies{Reader: reader, ClusterContext: "dev-gke", Namespace: "prod"})
	ctx := context.Background()

	// SetActiveResource + Workspace deep copy
	origRef := &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout-api-1"}
	orch.SetActiveResource(origRef)
	origRef.Name = "mutated-outside"
	ws := orch.Workspace()
	if ws.ActiveResource == nil || ws.ActiveResource.Name != "checkout-api-1" {
		t.Fatalf("SetActiveResource must copy input pointer: %+v", ws.ActiveResource)
	}
	ws.ActiveResource.Name = "mutated-copy"
	if orch.Workspace().ActiveResource.Name != "checkout-api-1" {
		t.Fatalf("Workspace must return deep-copied ActiveResource")
	}

	// SetNamespace normalizes and clears ActiveResource ONLY when normalized namespace changes
	orch.SetNamespace("prod") // no-op change keeps ActiveResource
	if orch.Workspace().ActiveResource == nil {
		t.Fatalf("SetNamespace same namespace should preserve ActiveResource")
	}
	orch.SetNamespace("payments")
	if ws := orch.Workspace(); ws.Namespace != "payments" || ws.ActiveResource != nil {
		t.Fatalf("SetNamespace change must normalize and clear ActiveResource: %+v", ws)
	}
	orch.SetNamespace("-")
	if orch.Workspace().Namespace != "" {
		t.Fatalf("SetNamespace(\"-\") must normalize to \"\"")
	}
	orch.SetActiveResource(&engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout-api-1"})
	orch.SetNamespace("all") // normalized "" -> "", unchanged so keeps ref
	if orch.Workspace().ActiveResource == nil {
		t.Fatalf("SetNamespace \"all\" when already \"\" should preserve ActiveResource")
	}

	// Persistent :ns commands vs one-shot :po -n all / :po -A
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":ns empty-ns"}, nil); err != nil {
		t.Fatalf(":ns empty-ns: %v", err)
	}
	if ws := orch.Workspace(); ws.Namespace != "empty-ns" || ws.ActiveResource != nil {
		t.Fatalf(":ns empty-ns must persist namespace and clear stale ActiveResource on 0 rows: %+v", ws)
	}
	orch.SetActiveResource(&engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout-api-1"})
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":ns payments"}, nil); err != nil {
		t.Fatalf(":ns payments: %v", err)
	}
	if ws := orch.Workspace(); ws.Namespace != "payments" || ws.ActiveResource == nil || ws.ActiveResource.Name != "pay-1" {
		t.Fatalf(":ns payments must persist namespace and sync row 0 pay-1 (replacing stale prod ref): %+v", ws)
	}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":po -n all"}, nil); err != nil {
		t.Fatalf(":po -n all: %v", err)
	}
	if orch.Workspace().Namespace != "payments" {
		t.Fatalf(":po -n all must be one-shot, got ns=%q", orch.Workspace().Namespace)
	}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":po -A"}, nil); err != nil {
		t.Fatalf(":po -A: %v", err)
	}
	if got := reader.namespacesFor(engine.GVRPods); len(got) < 2 || got[len(got)-1] != "" || got[len(got)-2] != "" {
		t.Fatalf(":po -n all and :po -A must list with empty ns, got %v", got)
	}
	for _, cmd := range []string{":ns -", ":ns all", ":namespaces -"} {
		orch.SetNamespace("payments")
		if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: cmd}, nil); err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
		if orch.Workspace().Namespace != "" {
			t.Fatalf("%s must clear Workspace.Namespace, got %q", cmd, orch.Workspace().Namespace)
		}
	}

	// :po --namespace=payments, logs -c api / --container=istio-proxy, and dangling flag errors
	if v, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":po --namespace=payments"}, nil); err != nil || v.Title != "PO (payments)" {
		t.Fatalf(":po --namespace=payments = (%+v, %v)", v, err)
	}
	for _, lc := range []string{"logs pay-1 -n payments -c api", "logs pay-1 -n payments --container=istio-proxy"} {
		if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: lc}, nil); err != nil {
			t.Fatalf("%s: %v", lc, err)
		}
	}
	if call, ok := reader.lastPodLogCall(); !ok || call.container != "istio-proxy" || call.opts.TailLines != 200 {
		t.Fatalf("expected --container=istio-proxy with TailLines=200, got %+v", call)
	}
	for _, bad := range []string{":po -n", ":po --namespace", "logs pay-1 -c", "logs pay-1 --container"} {
		if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: bad}, nil); err == nil {
			t.Fatalf("expected usage error for dangling flag %q", bad)
		}
	}
}

func TestOrchestratorTurnScopedPayloadCaptureAndContextSwitchIsolation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dev := newTestFixtureReader("dev")
	prod := newTestFixtureReader("prod")

	// 1. S2 live payload retention + Turn 2 failure clears Turn 1 payload + S1 outbound payload captured via EnrichView.
	mgr := newFakeCtxMgr(map[string]engine.ClusterReader{"dev-gke": dev, "prod-gke": prod})
	gate, _ := devProdGate(t)
	s1 := &stubOutboundRouter{payload: `{"s1":"<REDACTED>"}`, res: &engine.DecisionResult{OutboundPayload: `{"s1":"<REDACTED>"}`, RouterMode: "gemini-decision"}}
	s2 := &stubResettableDeepAgent{}
	var midTurnPayload string
	orch := orchestrator.New(orchestrator.Dependencies{
		ContextManager: mgr, DecisionRouter: s1, DeepAgent: s2, PolicyGate: gate,
		Scrubber: redact.DefaultScrubber(), Namespace: "prod",
	})
	s2.onAnalyze = func(turn int) {
		switch turn {
		case 1:
			midTurnPayload = orch.Workspace().LastPayload
			s2.setLivePayload(`{"s2":"turn1"}`)
		case 2:
			midTurnPayload = orch.Workspace().LastPayload
		}
	}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "check pods"}, nil); err != nil {
		t.Fatalf("Turn 1 NL: %v", err)
	}
	if midTurnPayload != "" {
		t.Fatalf("expected empty mid-turn payload before S2 callback, got %q", midTurnPayload)
	}
	if orch.Workspace().LastPayload != `{"s2":"turn1"}` {
		t.Fatalf("defer must retain Turn 1 LastPayload for post-turn Ctrl-V, got %q", orch.Workspace().LastPayload)
	}

	// Turn 2 via diagnose --deep with S2 failure before callback clears Turn 1's payload.
	s2.err = errors.New("early cancel before callback")
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "diagnose checkout-api -n prod", Deep: true}, nil); err == nil {
		t.Fatalf("expected Turn 2 error")
	}
	if orch.Workspace().LastPayload != "" {
		t.Fatalf("Turn 2 failure before S2 callback must not retain Turn 1 payload, got %q", orch.Workspace().LastPayload)
	}

	// 2. S1 EnrichView captures redacted OutboundPayload independently of NL turns.
	enr, enrErr := orch.EnrichView(ctx, &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Pods (prod)", Tier: engine.TierLocalFast})
	if enrErr != nil || enr == nil || enr.OutboundPayload != `{"s1":"<REDACTED>"}` {
		t.Fatalf("EnrichView must surface S1 OutboundPayload, got enr=%+v err=%v", enr, enrErr)
	}

	// 3. Ctrl-C cancel -> immediate :ctx prod-gke drops unwinding Turn 1 payload (zero cross-cluster bleed).
	mgr3 := newFakeCtxMgr(map[string]engine.ClusterReader{"dev-gke": dev, "prod-gke": prod})
	started := make(chan struct{})
	release := make(chan struct{})
	s2Race := &stubResettableDeepAgent{err: context.Canceled}
	orchRace := orchestrator.New(orchestrator.Dependencies{
		ContextManager: mgr3, DeepAgent: s2Race, PolicyGate: gate, Scrubber: redact.DefaultScrubber(), Namespace: "prod",
	})
	s2Race.onAnalyze = func(int) {
		close(started)
		<-release
		s2Race.setLivePayload(`{"s2":"dev-gke-leak"}`)
	}
	done := make(chan error, 1)
	go func() {
		_, err := orchRace.Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "slow dev query", SessionID: "sess-dev"}, nil)
		done <- err
	}()
	<-started
	if _, err := orchRace.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":ctx prod-gke"}, nil); err != nil {
		t.Fatalf(":ctx prod-gke: %v", err)
	}
	close(release)
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Logf("cancelled turn exited with: %v", err)
	}
	if ws := orchRace.Workspace(); ws.ClusterContext != "prod-gke" || ws.LastPayload != "" || ws.SessionID != "" || s2Race.resets == 0 {
		t.Fatalf("cross-cluster unwind bleed or missing reset: ws=%+v resets=%d", ws, s2Race.resets)
	}

	// 4. Mid-turn switch_kube_context invalidates Workspace() live payload via liveCtx != ClusterContext.
	mgr4 := newFakeCtxMgr(map[string]engine.ClusterReader{"dev-gke": dev, "prod-gke": prod})
	s2Mid := &stubResettableDeepAgent{}
	orchMid := orchestrator.New(orchestrator.Dependencies{
		ContextManager: mgr4, DeepAgent: s2Mid, PolicyGate: gate, Scrubber: redact.DefaultScrubber(), Namespace: "prod",
	})
	var midPayloadAfterSwitch string
	s2Mid.onAnalyze = func(int) {
		s2Mid.setLivePayload(`{"s2":"before-switch"}`)
		_, _ = mgr4.SwitchContext("prod-gke")
		midPayloadAfterSwitch = orchMid.Workspace().LastPayload
	}
	if _, err := orchMid.Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "switch"}, nil); err != nil {
		t.Fatalf("mid-turn switch: %v", err)
	}
	if midPayloadAfterSwitch != "" {
		t.Fatalf("Workspace() must return empty LastPayload when ContextManager switched mid-turn, got %q", midPayloadAfterSwitch)
	}
}

func TestOrchestratorNarrativeOnlySkipsPushViewAndAll5ViewKindSync(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	r := newTestFixtureReader("prod")
	s2 := &stubResettableDeepAgent{}
	orch := orchestrator.New(orchestrator.Dependencies{Reader: r, DeepAgent: s2, ClusterContext: "prod-gke", Namespace: "prod"})

	// Push initial view (:po) -> ActiveView = ViewDynamicTable
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":po"}, nil); err != nil {
		t.Fatalf(":po: %v", err)
	}

	// Narrative-only reply (CapturedView == nil) skips PushView while returning synthetic view
	s2.result = &engine.DeepAnalysisResult{Narrative: "etcd stores state", Provider: engine.ProviderGemini, Model: "gemini-4-neon"}
	nv, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "what is etcd?"}, nil)
	if err != nil || nv.Title != "kais AI Response" {
		t.Fatalf("narrative-only reply unexpected: (%+v, %v)", nv, err)
	}
	if ws := orch.Workspace(); ws.ActiveView != engine.ViewDynamicTable || len(ws.ViewStack) != 0 {
		t.Fatalf("narrative-only reply must skip PushView: %+v", ws)
	}

	// ActionChipClick Deep=true routes to S2, Deep=false routes Tier-0
	s2.result = &engine.DeepAnalysisResult{
		Narrative:        "perf ok",
		Provider:         engine.ProviderGemini,
		Model:            "gemini-4-neon",
		AutoSwitchCanvas: true,
		CapturedView: engine.FormatPerfView(&engine.AppPerformanceReport{
			Target: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout-api-1"},
		}, engine.TierSystem2Deep, "", nil),
	}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionChipClick, Input: "deep chip", Deep: true}, nil); err != nil {
		t.Fatalf("deep chip: %v", err)
	}
	if ws := orch.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Name != "checkout-api-1" || ws.ActiveView != engine.ViewPerformanceCanvas {
		t.Fatalf("PerformanceCanvasView swap failed to sync ActiveResource: %+v", ws)
	}
	prevCalls := s2.calls
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionChipClick, Input: ":no", Deep: false}, nil); err != nil {
		t.Fatalf("Tier-0 chip: %v", err)
	}
	if s2.calls != prevCalls {
		t.Fatalf("Deep=false chip must not invoke S2")
	}

	// Verify Remaining ViewKinds sync ActiveResource properly: Graph, LogAnomalies, DiffPreview, DynamicTable (row0 & 0-row/ctx-list)
	views := []*engine.ViewSpec{
		engine.FormatGraphView(&engine.BlastRadiusView{Root: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "g-root"}}, engine.TierSystem2Deep, "", nil),
		engine.FormatLogAnomalyView(&engine.LogAnomalyReport{Target: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "l-target"}}, engine.TierSystem2Deep, "", nil),
		{
			Kind: engine.ViewDiffConfirmation, Title: "Diff", Tier: engine.TierSystem2Deep,
			DiffPreview: &engine.PatchPreview{Target: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "d-target"}},
		},
		engine.FormatResourceTable("PO", engine.GVRPods, r.docs[engine.GVRPods], engine.TierSystem2Deep),
		engine.FormatResourceTable("EMPTY", engine.GVRPods, nil, engine.TierSystem2Deep),
	}
	wantNames := []string{"g-root", "l-target", "d-target", "checkout-api-1", ""}
	for i, cv := range views {
		s2.result = &engine.DeepAnalysisResult{Narrative: "done", CapturedView: cv, AutoSwitchCanvas: true}
		if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: fmt.Sprintf("view %d", i)}, nil); err != nil {
			t.Fatalf("dispatch %d: %v", i, err)
		}
		ws := orch.Workspace()
		if wantNames[i] == "" {
			if ws.ActiveResource != nil {
				t.Fatalf("0-row table must clear ActiveResource, got %+v", ws.ActiveResource)
			}
		} else if ws.ActiveResource == nil || ws.ActiveResource.Name != wantNames[i] {
			t.Fatalf("view %d (%s) synced ActiveResource = %+v, want %q", i, cv.Kind, ws.ActiveResource, wantNames[i])
		}
	}

	// Context-list from S2 list_kube_contexts also clears ActiveResource when AutoSwitchCanvas is true.
	orch.SetActiveResource(&engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "stale"})
	ctxList := engine.FormatContextsView("Kube Contexts", "", []engine.ContextInfo{{Name: "dev-gke", Active: true}}, nil, engine.TierSystem2Deep, "gemini/gemini-4-neon")
	s2.result = &engine.DeepAnalysisResult{Narrative: "listed contexts", CapturedView: ctxList, AutoSwitchCanvas: true}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "list contexts"}, nil); err != nil {
		t.Fatalf("S2 context list: %v", err)
	}
	if orch.Workspace().ActiveResource != nil {
		t.Fatalf("S2 context-list swap must clear ActiveResource, got %+v", orch.Workspace().ActiveResource)
	}
}

func TestOrchestratorTargetResolverPerfDiagnoseAndTopo(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	r := newTestFixtureReader("prod")
	r.docs[engine.GVRStatefulSets] = []engine.ResourceDoc{{
		APIVersion: "apps/v1", Kind: "StatefulSet",
		Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "statefulsets", Namespace: "prod", Name: "redis"},
		Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "redis"}}}},
	}}
	r.docs[engine.GVRPods] = append(r.docs[engine.GVRPods], engine.ResourceDoc{
		APIVersion: "v1", Kind: "Pod",
		Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "pay-pod-1"},
		Labels: map[string]string{"app": "pay"},
		Raw:    map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "app"}}}},
	})
	orch := orchestrator.New(orchestrator.Dependencies{Reader: r, ClusterContext: "prod-gke", Namespace: ""})

	// 1. Invalid target grammar (>= 4 slash segments, unknown kind/, empty target for perf/topo/diagnose).
	for _, bad := range []string{"perf a/b/c/d", "perf boguskind/api -n prod", "describe boguskind/api -n prod", "perf", "topo", "diagnose"} {
		if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: bad}, nil); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}

	// 2. Restricted ActiveResource.Namespace inheritance in all-NS mode: explicit ":perf checkout-api" ignores unrelated payments/pay-pod-1 selection,
	//    then resolves actual workload namespace "prod" before Graph/Title/Chips.
	orch.SetActiveResource(&engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "pay-pod-1"})
	pv, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "perf checkout-api"}, nil)
	if err != nil {
		t.Fatalf("perf checkout-api: %v", err)
	}
	if pv.Performance == nil || pv.Performance.Target.Namespace != "prod" || pv.Performance.Target.Name != "checkout-api" {
		t.Fatalf("expected resolved Target prod/checkout-api, got %+v", pv.Performance)
	}

	// 3. ":perf sts/redis -n prod" preserves StatefulSet ResourceRef on Performance.Target, ActiveResource, and [1] chip.
	stsPerf, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "perf sts/redis -n prod"}, nil)
	if err != nil {
		t.Fatalf("perf sts/redis: %v", err)
	}
	if stsPerf.Performance.Target.Resource != "statefulsets" || stsPerf.Chips[0].Command != "topo statefulsets/redis -n prod" {
		t.Fatalf("perf clobbered non-deployment ref or chip: target=%+v chips=%+v", stsPerf.Performance.Target, stsPerf.Chips)
	}
	if ws := orch.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Resource != "statefulsets" || ws.ActiveResource.Name != "redis" {
		t.Fatalf("perf must preserve ActiveResource statefulsets/redis, got %+v", ws.ActiveResource)
	}

	// 4. Shift-I ("diagnose" with Target = Pod) preserves Pod ResourceRef on Performance.Target, Graph, ActiveResource, and [1] chip.
	podRef := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout-api-1"}
	dv, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: "diagnose", Target: &podRef, Deep: false}, nil)
	if err != nil {
		t.Fatalf("Shift-I diagnose: %v", err)
	}
	if dv.Performance == nil || dv.Performance.Target.Resource != "pods" || dv.Performance.Target.Name != "checkout-api-1" {
		t.Fatalf("diagnose clobbered Pod ref: %+v", dv.Performance)
	}
	if ws := orch.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Resource != "pods" {
		t.Fatalf("diagnose must keep Pod ActiveResource, got %+v", ws.ActiveResource)
	}

	// 5. topo --bottom-up honors BottomUp direction.
	tv, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: "topo checkout-api -n prod --bottom-up"}, nil)
	if err != nil || tv.Graph == nil || tv.Graph.Direction != "bottom-up" {
		t.Fatalf("expected bottom-up topology graph, got (%+v, %v)", tv, err)
	}

	// 6. diagnose propagates perfErr when AnalyzeWorkload fails (nil reader or PodList error).
	errReader := &failingPodListReader{orchFakeReader: r}
	errOrch := orchestrator.New(orchestrator.Dependencies{Reader: errReader, Namespace: "prod"})
	if _, err := errOrch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "diagnose checkout-api -n prod"}, nil); err == nil {
		t.Fatalf("diagnose must propagate AnalyzeWorkload perfErr")
	}
}

type failingPodListReader struct {
	*orchFakeReader
}

func (f *failingPodListReader) List(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	if gvr == engine.GVRPods {
		return nil, errors.New("pod list RBAC forbidden")
	}
	return f.orchFakeReader.List(ctx, gvr, opts)
}

func TestOrchestratorTier0NSDescribeYAMLAndLogs(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	r := newTestFixtureReader("prod")
	r.docs[engine.GVRNamespaces] = []engine.ResourceDoc{{
		Kind: "Namespace",
		Ref:  engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: "prod"},
		Raw:  map[string]any{"status": map[string]any{"phase": "Active"}},
	}}
	// Secret with empty Kind field to test 9-Kind inference + SafeProjection + last-applied strip + doc.Labels scrub.
	secretDoc := engine.ResourceDoc{
		APIVersion: "v1",
		Kind:       "",
		Ref:        engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "stripe"},
		Labels:     map[string]string{"app": "pay", "token": "tok_secret_inline_999"},
		Annotations: map[string]string{
			"kubectl.kubernetes.io/last-applied-configuration": `{"secret":"leaked"}`,
			"owner": "platform",
		},
		Raw: map[string]any{
			"type": "Opaque",
			"data": map[string]any{"key": "c2tfbGl2ZV9zZWNyZXQ="},
		},
	}
	r.docs[engine.GVRSecrets] = []engine.ResourceDoc{secretDoc}

	// Large ConfigMap for 64 KiB inclusive UTF-8 truncation test (uses multi-byte UTF-8 runes).
	r.docs[engine.GVRConfigMaps] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "ConfigMap",
		Ref: engine.ResourceRef{Version: "v1", Resource: "configmaps", Namespace: "prod", Name: "huge"},
		Raw: map[string]any{"status": map[string]any{"note": strings.Repeat("é", 45000)}},
	}}

	// Multi-container pods + Deployments for logs (strict matchLabels vs prefix fallback, deterministic sort, 32 KiB inclusive cap, >2 MiB stream close).
	r.docs[engine.GVRPods] = append(r.docs[engine.GVRPods],
		engine.ResourceDoc{
			APIVersion: "v1", Kind: "Pod",
			Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-b"},
			Labels: map[string]string{"tier": "backend"},
			Raw:    map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "primary"}, map[string]any{"name": "sidecar"}}}},
		},
		engine.ResourceDoc{
			APIVersion: "v1", Kind: "Pod",
			Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-a"},
			Labels: map[string]string{"tier": "backend"},
			Raw:    map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "primary"}}}},
		},
	)
	r.docs[engine.GVRDeployments] = append(r.docs[engine.GVRDeployments],
		engine.ResourceDoc{
			APIVersion: "apps/v1", Kind: "Deployment",
			Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "matched"},
			Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"tier": "backend"}}}},
		},
		engine.ResourceDoc{
			APIVersion: "apps/v1", Kind: "Deployment",
			Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "nomatch"},
			Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"tier": "missing"}}}},
		},
	)

	// Build 250 log lines + bearer secret to test trailing-200 retention and scrubbing.
	var lines []string
	for i := 1; i <= 250; i++ {
		lines = append(lines, fmt.Sprintf("INFO line-%03d Authorization: Bearer secret_log_tok_12345", i))
	}
	r.logs["prod/api-a"] = strings.Join(lines, "\n") + "\n"

	orch := orchestrator.New(orchestrator.Dependencies{Reader: r, ClusterContext: "prod-gke", Namespace: "prod"})

	// 1. ns with no target lists GVRNamespaces; ns prod sets Namespace & lists pods.
	nsView, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":ns"}, nil)
	if err != nil || len(nsView.Rows) != 1 || nsView.Rows[0].ID != "prod" {
		t.Fatalf(":ns list failed: (%+v, %v)", nsView, err)
	}

	// 2. describe secret/stripe: infers Kind=Secret, omits raw secret/token/last-applied, sets Rows[i].Ref==nil, updates ActiveResource.
	dv, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "describe secret/stripe -n prod"}, nil)
	if err != nil {
		t.Fatalf("describe secret: %v", err)
	}
	for _, row := range dv.Rows {
		if row.Ref != nil {
			t.Fatalf("describe detail rows must have Ref == nil")
		}
	}
	if strings.Contains(dv.Narrative, "tok_secret_inline_999") || strings.Contains(dv.Narrative, "leaked") || strings.Contains(dv.Narrative, "c2tfbGl2ZV9zZWNyZXQ=") || !strings.Contains(dv.Narrative, "<REDACTED:") {
		t.Fatalf("describe secret projection wrong: %s", dv.Narrative)
	}
	if ws := orch.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Resource != "secrets" || ws.ActiveResource.Name != "stripe" {
		t.Fatalf("describe must update ActiveResource to secret/stripe: %+v", ws.ActiveResource)
	}

	// 3. yaml targeting current ActiveResource (from describe) returns Columns:nil, Rows:nil, redacted YAML.
	yv, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: "yaml"}, nil)
	if err != nil {
		t.Fatalf("yaml chained after describe: %v", err)
	}
	if len(yv.Columns) != 0 || len(yv.Rows) != 0 || strings.Contains(yv.Narrative, "tok_secret_inline_999") {
		t.Fatalf("yaml view contract violated: cols=%d rows=%d narrative=%s", len(yv.Columns), len(yv.Rows), yv.Narrative)
	}

	// 4. 64 KiB inclusive UTF-8 cap on huge ConfigMap.
	hugeY, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "yaml cm/huge -n prod"}, nil)
	if err != nil {
		t.Fatalf("yaml cm/huge: %v", err)
	}
	if len(hugeY.Narrative) > 64*1024 || !strings.HasSuffix(hugeY.Narrative, "\n... [truncated]") || !utf8.ValidString(hugeY.Narrative) {
		t.Fatalf("yaml truncation budget/UTF-8 violated: len=%d validUTF8=%v", len(hugeY.Narrative), utf8.ValidString(hugeY.Narrative))
	}

	// 5. logs on deployment "matched" deterministically sorts api-a before api-b, defaults container="primary", keeps trailing 200 lines, closes stream, sets ActiveResource=&podRef.
	lv, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "logs deploy/matched -n prod"}, nil)
	if err != nil {
		t.Fatalf("logs deploy/matched: %v", err)
	}
	call, _ := r.lastPodLogCall()
	if call.pod != "api-a" || call.container != "primary" || call.opts.TailLines != 200 || !r.allLogsClosed() {
		t.Fatalf("unexpected logs PodLogs call: %+v closed=%v", call, r.allLogsClosed())
	}
	if strings.Contains(lv.Narrative, "line-001") || !strings.Contains(lv.Narrative, "line-250") || strings.Contains(lv.Narrative, "secret_log_tok_12345") {
		t.Fatalf("logs must keep scrubbed trailing 200 lines: %q", lv.Narrative)
	}
	if orch.Workspace().ActiveResource == nil || orch.Workspace().ActiveResource.Name != "api-a" {
		t.Fatalf("logs must set ActiveResource to api-a, got %+v", orch.Workspace().ActiveResource)
	}

	// Strict matchLabels: deploy "nomatch" has matchLabels that match 0 pods -> explicit error (does NOT fall back to prefix).
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "logs deploy/nomatch -n prod"}, nil); err == nil {
		t.Fatalf("expected 0-pod error when matchLabels matches zero pods")
	}

	// Unsupported kind error for logs.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "logs node/prod-node-1"}, nil); err == nil {
		t.Fatalf("expected error for logs on node")
	}

	// pods/get RBAC denial falls back to container="" cleanly.
	r.getErrors = map[engine.GVR]error{engine.GVRPods: errors.New("forbidden")}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "logs api-a -n prod"}, nil); err != nil {
		t.Fatalf("logs pods/get fallback failed: %v", err)
	}
	if call, _ := r.lastPodLogCall(); call.container != "" {
		t.Fatalf("expected empty container fallback on pods/get error, got %q", call.container)
	}
	r.getErrors = nil

	// 32 KiB inclusive UTF-8 cap + single-pass 2 MiB read on >2.5 MiB single/multi-line stream.
	r.logs["prod/api-b"] = strings.Repeat("ERROR logline="+strings.Repeat("é", 600)+"\n", 200)
	hugeLogV, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "logs api-b -n prod"}, nil)
	if err != nil {
		t.Fatalf("logs >32KiB: %v", err)
	}
	if len(hugeLogV.Narrative) > 32*1024 || !strings.HasSuffix(hugeLogV.Narrative, "\n... [truncated]") || !utf8.ValidString(hugeLogV.Narrative) || !r.allLogsClosed() {
		t.Fatalf("logs 32 KiB inclusive cap / UTF-8 / Close violated: len=%d valid=%v", len(hugeLogV.Narrative), utf8.ValidString(hugeLogV.Narrative))
	}
}

func TestOrchestratorDashCockpitsAndEnrichView(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	r := newTestFixtureReader("prod")
	r.docs[engine.GVRDeployments] = []engine.ResourceDoc{{
		APIVersion: "apps/v1", Kind: "Deployment",
		Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"},
		Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "checkout-api"}}}},
	}}
	r.docs[engine.GVRServices] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "Service",
		Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "pay-svc"},
		Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"app": "checkout-api"}}},
	}}
	r.docs[engine.GVRHTTPRoutes] = []engine.ResourceDoc{{
		APIVersion: "gateway.networking.k8s.io/v1", Kind: "HTTPRoute",
		Ref: engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes", Namespace: "prod", Name: "pay-gw"},
		Raw: map[string]any{"spec": map[string]any{"rules": []any{map[string]any{"backendRefs": []any{map[string]any{"name": "pay-svc"}}}}}},
	}}
	r.docs[engine.GVRNetworkPolicies] = []engine.ResourceDoc{{
		APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy",
		Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies", Namespace: "prod", Name: "deny-egress"},
		Raw: map[string]any{"spec": map[string]any{"podSelector": map[string]any{"matchLabels": map[string]any{"app": "checkout-api"}}, "policyTypes": []any{"Egress"}}},
	}}
	r.metrics = &engine.MetricsSnapshot{
		Available: true,
		Pods: []engine.PodMetrics{{
			Namespace: "prod", Name: "checkout-api-1",
			Containers: []engine.ContainerMetrics{{Name: "app", CFSPeriods: 100, CFSThrottled: 45, WorkingSetBytes: 800, MemoryLimitBytes: 1000}},
		}},
	}

	s1 := &stubDecisionRouter{
		result: &engine.DecisionResult{
			ViewKind:        engine.ViewTopologyGraph,
			EscalateScore:   0.75,
			EscalateSystem2: true,
			RouterMode:      "gemini-decision",
			Chips: []engine.ActionChip{
				{Hotkey: "1", Label: "Inspect Net", Command: ":dash net", Tier: engine.TierLocalFast},
			},
		},
	}
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         r,
		DecisionRouter: s1,
		DeepAgent:      &stubDeepAgent{},
		ClusterContext: "prod-gke",
		Namespace:      "prod",
	})

	// 1. :dash defaults to :dash sre; also verify compute, topo (overview + bottom-up target), net, and invalid dash name.
	for _, tc := range []struct {
		cmd      string
		wantKind engine.ViewKind
		wantDash string
	}{
		{":dash", engine.ViewDynamicTable, "sre"},
		{":dash sre -n prod", engine.ViewDynamicTable, "sre"},
		{":dash compute -n prod", engine.ViewDynamicTable, "compute"},
		{":dash topo", engine.ViewTopologyGraph, "topo"},
		{":dash topo checkout-api --bottom-up", engine.ViewTopologyGraph, "topo"},
		{":dash net -n prod", engine.ViewTopologyGraph, "net"},
	} {
		v, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: tc.cmd}, nil)
		if err != nil {
			t.Fatalf("Dispatch(%q): %v", tc.cmd, err)
		}
		if v.Kind != tc.wantKind || v.Cockpit == nil || v.Cockpit.Kind != tc.wantDash || len(v.Cockpit.KPIs) != 4 {
			t.Fatalf("Dispatch(%q) invalid cockpit view: kind=%v cockpit=%+v", tc.cmd, v.Kind, v.Cockpit)
		}
		if strings.Contains(tc.cmd, "--bottom-up") && (v.Graph == nil || v.Graph.Direction != "bottom-up") {
			t.Fatalf("expected bottom-up direction on :dash topo --bottom-up, got %+v", v.Graph)
		}
		if tc.wantDash == "net" && (v.Graph == nil || len(v.Graph.Edges) == 0 || len(v.Rows) == 0) {
			t.Fatalf("expected :dash net graph edges and finding rows, got graph=%+v rows=%+v", v.Graph, v.Rows)
		}
	}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":dash invalid"}, nil); err == nil {
		t.Fatalf("expected validation error for unknown :dash subcommand")
	}

	// 2. EnrichView merges System-1 chips & escalation hint without touching S2 LastPayload when idle.
	netView, _ := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":dash net -n prod"}, nil)
	enr, err := orch.EnrichView(ctx, netView)
	if err != nil {
		t.Fatalf("EnrichView(S1): %v", err)
	}
	if enr.SourceTier != engine.TierSystem1Fast || enr.RouterMode != "gemini-decision" || !enr.EscalateRecommended || len(enr.Chips) == 0 {
		t.Fatalf("unexpected S1 EnrichmentResult: %+v", enr)
	}

	// 3. Offline/ErrDecisionUnavailable falls back deterministically to TierLocalFast without error.
	s1.err = engine.ErrDecisionUnavailable
	enrFallback, err := orch.EnrichView(ctx, netView)
	if err != nil {
		t.Fatalf("EnrichView(fallback): %v", err)
	}
	if enrFallback.SourceTier != engine.TierLocalFast || enrFallback.RouterMode != "tier0-local" || len(enrFallback.Chips) == 0 || enrFallback.Banner == "" {
		t.Fatalf("unexpected fallback EnrichmentResult: %+v", enrFallback)
	}

	// 4. Context cancellation returns error cleanly.
	canCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := orch.EnrichView(canCtx, netView); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from cancelled EnrichView, got %v", err)
	}
}

func TestOrchestratorOfflineBareUndoAndActionUndoListZeroClusterCalls(t *testing.T) {
	t.Parallel()

	gate, path := devProdGate(t)
	_ = gate.Store().Append(policy.AuditRecord{
		ID: "aud-1", Context: "dev-gke", Action: "patch", Decision: "applied",
		Target:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "dev", Name: "api"},
		PreApplyYAML: "spec:\n  replicas: 2\n", Model: "gemini-4-neon",
	})
	_ = gate.Store().Append(policy.AuditRecord{ID: "aud-noise", Context: "dev-gke", Decision: "tool-read"})
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // test appends corrupt line to temp audit file
	if err != nil {
		t.Fatalf("open audit: %v", err)
	}
	_, _ = f.WriteString("{corrupt\n")
	_ = f.Close()

	// No Reader and no ContextManager -> completely offline.
	orch := orchestrator.New(orchestrator.Dependencies{
		PolicyGate:     gate,
		ClusterContext: "dev-gke",
	})

	for _, act := range []engine.Action{
		{Kind: engine.ActionCLI, Input: ":audit"},
		{Kind: engine.ActionCLI, Input: ":undo"},
		{Kind: engine.ActionCLI, Input: ":undo --list"},
		{Kind: engine.ActionUndo, Input: "--list"},
	} {
		v, err := orch.Dispatch(context.Background(), act, nil)
		if err != nil {
			t.Fatalf("offline Dispatch(%+v) failed: %v", act, err)
		}
		if v.Kind != engine.ViewDynamicTable || v.Tier != engine.TierLocalFast || v.Narrative != "" {
			t.Fatalf("unexpected audit table view for %+v: kind=%v tier=%v narrative=%q", act, v.Kind, v.Tier, v.Narrative)
		}
		if len(v.Columns) != 6 || v.Columns[0].Name != "AGE" || v.Columns[5].Name != "UNDO" {
			t.Fatalf("unexpected columns: %+v", v.Columns)
		}
		if len(v.Rows) != 1 || v.Rows[0].ID != "aud-1" || v.Rows[0].Ref != nil {
			t.Fatalf("expected 1 non-noise row with nil Ref, got %+v", v.Rows)
		}
		if !strings.Contains(v.Subtitle, "corrupt") {
			t.Errorf("expected corrupt-line warning in Subtitle, got %q", v.Subtitle)
		}
		if len(v.Chips) != 1 || v.Chips[0].Tier != engine.TierLocalFast || v.Chips[0].Command != ":undo aud-1 --dry-run" {
			t.Fatalf("unexpected Undo chip: %+v", v.Chips)
		}
	}
}

func TestTier0AuditAndUndoRejectUnknownAndConflictingFlags(t *testing.T) {
	t.Parallel()

	dev := newTestFixtureReader("dev")
	gate, _ := devProdGate(t)
	_ = gate.Store().Append(policy.AuditRecord{
		ID: "aud-dev-1", Context: "dev-gke", Action: "patch", Decision: "applied",
		Target:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"},
		PreApplyYAML: "spec:\n  replicas: 2\n",
	})
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         dev,
		PolicyGate:     gate,
		ClusterContext: "dev-gke",
	})
	ctx := context.Background()

	// Invalid audit / undo invocations must error cleanly with zero cluster writes.
	badActions := []engine.Action{
		{Kind: engine.ActionCLI, Input: ":audit extra"},
		{Kind: engine.ActionCLI, Input: ":audit -n prod"},
		{Kind: engine.ActionCLI, Input: ":undo --force aud-dev-1"},
		{Kind: engine.ActionCLI, Input: ":undo -n prod aud-dev-1"},
		{Kind: engine.ActionCLI, Input: ":undo --bad=1 aud-dev-1"},
		{Kind: engine.ActionCLI, Input: ":undo aud-dev-1 --dry-run --yes"},
		{Kind: engine.ActionCLI, Input: ":undo --list aud-dev-1"},
		{Kind: engine.ActionCLI, Input: ":undo --list --dry-run"},
		{Kind: engine.ActionUndo, Input: "--dry-run --yes aud-dev-1"},
		{Kind: engine.ActionUndo, Input: "--unknown aud-dev-1"},
	}
	for _, act := range badActions {
		if _, err := orch.Dispatch(ctx, act, nil); err == nil {
			t.Errorf("expected parse error for %+v", act)
		}
	}
	if dev.dryRunCalls != 0 || dev.applyCalls != 0 {
		t.Fatalf("invalid commands triggered cluster calls: dryRun=%d apply=%d", dev.dryRunCalls, dev.applyCalls)
	}

	// TUI ":undo <id>" and ":undo --dry-run <id>" default to dry-run preview; ":undo <id> --yes" applies live.
	prev1, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":undo aud-dev-1"}, nil)
	if err != nil || prev1.ConfirmOutcome != "rollback-preview" || prev1.AuditID != "aud-dev-1" || dev.applyCalls != 0 {
		t.Fatalf("TUI bare :undo <id> = (%+v, %v), applyCalls=%d", prev1, err, dev.applyCalls)
	}
	prev2, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":undo --dry-run aud-dev-1"}, nil)
	if err != nil || prev2.ConfirmOutcome != "rollback-preview" || dev.applyCalls != 0 {
		t.Fatalf("TUI flag-first :undo --dry-run <id> = (%+v, %v)", prev2, err)
	}
	applied, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":undo --yes aud-dev-1"}, nil)
	if err != nil || applied.ConfirmOutcome != "rollback-applied" || applied.AuditID == "" || applied.AuditID == "aud-dev-1" || dev.applyCalls != 1 {
		t.Fatalf("TUI :undo --yes <id> = (%+v, %v), applyCalls=%d", applied, err, dev.applyCalls)
	}
}

func TestEnrichViewAndTUIModelPreserveAuditUndoChips(t *testing.T) {
	t.Parallel()

	gate, _ := devProdGate(t)
	_ = gate.Store().Append(policy.AuditRecord{
		ID: "aud-dev-1", Context: "dev-gke", Action: "patch", Decision: "applied",
		Target:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"},
		PreApplyYAML: "spec:\n  replicas: 2\n",
	})
	s1 := &stubDecisionRouter{result: &engine.DecisionResult{
		ViewKind:   engine.ViewDynamicTable,
		RouterMode: "gemini-decision",
		Chips: []engine.ActionChip{
			{Hotkey: "1", Label: "Health", Command: ":health", Tier: engine.TierLocalFast},
			{Hotkey: "2", Label: "SRE Dash", Command: ":dash sre", Tier: engine.TierLocalFast},
			{Hotkey: "3", Label: "Compute", Command: ":dash compute", Tier: engine.TierLocalFast},
			{Hotkey: "4", Label: "Net", Command: ":dash net", Tier: engine.TierLocalFast},
		},
	}}
	orch := orchestrator.New(orchestrator.Dependencies{
		PolicyGate:     gate,
		DecisionRouter: s1,
		ClusterContext: "dev-gke",
	})
	auditView, err := orch.Dispatch(context.Background(), engine.Action{Kind: engine.ActionCLI, Input: ":audit"}, nil)
	if err != nil {
		t.Fatalf(":audit: %v", err)
	}
	enr, err := orch.EnrichView(context.Background(), auditView)
	if err != nil {
		t.Fatalf("EnrichView(:audit): %v", err)
	}
	if len(enr.Chips) == 0 || enr.Chips[0].Command != ":undo aud-dev-1 --dry-run" {
		t.Fatalf("System-1 EnrichView displaced :audit Undo chip: %+v", enr.Chips)
	}
}

func TestAuditTableRowCursorDoesNotPolluteActiveResourceAcrossContexts(t *testing.T) {
	t.Parallel()

	gate, _ := devProdGate(t)
	_ = gate.Store().Append(policy.AuditRecord{
		ID: "aud-prod-sec", Context: "prod-gke", Action: "patch", Decision: "denied",
		Target: engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "db-creds"},
	})
	orch := orchestrator.New(orchestrator.Dependencies{
		PolicyGate:     gate,
		ClusterContext: "dev-gke",
	})
	orch.SetActiveResource(&engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "dev", Name: "api"})
	view, err := orch.Dispatch(context.Background(), engine.Action{Kind: engine.ActionCLI, Input: ":audit"}, nil)
	if err != nil {
		t.Fatalf(":audit: %v", err)
	}
	if len(view.Rows) != 1 || view.Rows[0].Ref != nil {
		t.Fatalf(":audit row must leave Ref nil to avoid foreign-context pollution: %+v", view.Rows)
	}
	if ws := orch.Workspace(); ws.ActiveResource != nil && ws.ActiveResource.Name == "db-creds" {
		t.Fatalf("ActiveResource polluted by foreign-context audit row: %+v", ws.ActiveResource)
	}
}

func TestOrchestratorForwardsAndScrubsDeepWarnings(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	r := newTestFixtureReader("prod")
	sc, err := redact.NewScrubber(redact.Options{CustomPatterns: []string{`ORCH_SECRET_[0-9]{4}`}})
	if err != nil {
		t.Fatalf("NewScrubber: %v", err)
	}
	s2 := &stubResettableDeepAgent{
		result: &engine.DeepAnalysisResult{
			Narrative: "RCA complete",
			Provider:  engine.ProviderGemini,
			Model:     "gemini-3-flash",
			Warnings: []string{
				`MCP server "prom" failed: Bearer ghp_1234567890abcdefghijklmnopqrstuvwx`,
				`MCP server "loki" failed: token=inline_secret_abc ORCH_SECRET_9876`,
				`MCP server "prom" failed: Bearer ghp_1234567890abcdefghijklmnopqrstuvwx`,
			},
		},
	}
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         r,
		DeepAgent:      s2,
		Scrubber:       sc,
		ClusterContext: "prod-gke",
		Namespace:      "prod",
	})

	// 1. handleDiagnose (--deep) forwards and scrubs warnings without altering Subtitle.
	diagView, err := orch.Dispatch(ctx, engine.Action{
		Kind:      engine.ActionCLI,
		Input:     "diagnose deployment/checkout-api",
		Namespace: "prod",
		Deep:      true,
	}, nil)
	if err != nil {
		t.Fatalf("diagnose --deep: %v", err)
	}
	if len(diagView.Warnings) != 2 {
		t.Fatalf("diagnose Warnings = %#v, want 2 deduplicated warnings", diagView.Warnings)
	}
	for _, w := range diagView.Warnings {
		for _, leak := range []string{"ghp_1234567890abcdefghijklmnopqrstuvwx", "inline_secret_abc", "ORCH_SECRET_9876"} {
			if strings.Contains(w, leak) {
				t.Fatalf("diagnose ViewSpec.Warnings leaked %q: %q", leak, w)
			}
		}
	}

	// 2. handleNaturalLanguage (narrative-only AND CapturedView) forwards and scrubs warnings.
	nlView, err := orch.Dispatch(ctx, engine.Action{
		Kind:  engine.ActionNaturalLanguage,
		Input: "why are pods restarting?",
	}, nil)
	if err != nil {
		t.Fatalf("natural language: %v", err)
	}
	if len(nlView.Warnings) != 2 {
		t.Fatalf("natural-language Warnings = %#v, want 2 deduplicated warnings", nlView.Warnings)
	}
	for _, w := range nlView.Warnings {
		for _, leak := range []string{"ghp_1234567890abcdefghijklmnopqrstuvwx", "inline_secret_abc", "ORCH_SECRET_9876"} {
			if strings.Contains(w, leak) {
				t.Fatalf("natural-language ViewSpec.Warnings leaked %q: %q", leak, w)
			}
		}
	}

	s2.result.CapturedView = &engine.ViewSpec{
		Kind:     engine.ViewDynamicTable,
		Title:    "Pods",
		Subtitle: "Existing subtitle",
		Tier:     engine.TierSystem2Deep,
		Warnings: []string{"existing warning auth=cap_secret_11"},
	}
	capView, err := orch.Dispatch(ctx, engine.Action{
		Kind:  engine.ActionNaturalLanguage,
		Input: "list pods",
	}, nil)
	if err != nil {
		t.Fatalf("captured-view natural language: %v", err)
	}
	if capView.Subtitle != "Existing subtitle" {
		t.Fatalf("Subtitle modified unexpectedly: %q", capView.Subtitle)
	}
	if len(capView.Warnings) != 3 {
		t.Fatalf("captured-view Warnings = %#v, want 3 scrubbed warnings", capView.Warnings)
	}
	for _, w := range capView.Warnings {
		if strings.Contains(w, "cap_secret_11") || strings.Contains(w, "ORCH_SECRET_9876") {
			t.Fatalf("captured-view Warnings leaked secret: %q", w)
		}
	}
}

type stubConfirmationAgent struct {
	mu               sync.Mutex
	analyzeFn        func(req engine.DeepAnalysisRequest) (*engine.DeepAnalysisResult, error)
	confirmFn        func(sessionID string, dec engine.ConfirmationDecision) (*engine.DeepAnalysisResult, error)
	pendingCtx       string
	pendingEpoch     uint64
	hasPending       bool
	invalidatedCount int
	lastConfirmSess  string
	lastConfirmDec   engine.ConfirmationDecision
}

func (s *stubConfirmationAgent) Analyze(_ context.Context, req engine.DeepAnalysisRequest, _ func(engine.StreamDelta)) (*engine.DeepAnalysisResult, error) {
	if s.analyzeFn != nil {
		return s.analyzeFn(req)
	}
	return &engine.DeepAnalysisResult{Narrative: "ok", Provider: "gemini", Model: "gemini-3-flash"}, nil
}
func (s *stubConfirmationAgent) CheckModels(context.Context) ([]engine.ModelHealth, error) {
	return nil, nil
}
func (s *stubConfirmationAgent) LastOutboundPayload() string { return "" }
func (s *stubConfirmationAgent) ConfirmPending(_ context.Context, sessionID string, dec engine.ConfirmationDecision, _ func(engine.StreamDelta)) (*engine.DeepAnalysisResult, error) {
	s.mu.Lock()
	s.lastConfirmSess = sessionID
	s.lastConfirmDec = dec
	fn := s.confirmFn
	s.mu.Unlock()
	if fn != nil {
		return fn(sessionID, dec)
	}
	return &engine.DeepAnalysisResult{ConfirmOutcome: "applied", AuditID: "aud-1", Narrative: "applied", Provider: "gemini", Model: "gemini-3-flash"}, nil
}
func (s *stubConfirmationAgent) InvalidatePending(_ string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasPending {
		return false
	}
	s.hasPending = false
	s.invalidatedCount++
	return true
}
func (s *stubConfirmationAgent) InvalidatePendingIfStale(liveContext string, liveEpoch uint64, _ string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasPending || (s.pendingCtx == liveContext && s.pendingEpoch == liveEpoch) {
		return false
	}
	s.hasPending = false
	s.invalidatedCount++
	return true
}

type epochFakeCtxMgr struct {
	mu      sync.Mutex
	current string
	epoch   uint64
	readers map[string]engine.ClusterReader
}

func (m *epochFakeCtxMgr) CurrentContext() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.current
}
func (m *epochFakeCtxMgr) CurrentReader() (engine.ClusterReader, error) {
	_, r, err := m.Current()
	return r, err
}
func (m *epochFakeCtxMgr) Current() (string, engine.ClusterReader, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.current, m.readers[m.current], nil
}
func (m *epochFakeCtxMgr) ListContexts() ([]engine.ContextInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []engine.ContextInfo
	for k := range m.readers {
		out = append(out, engine.ContextInfo{Name: k, Active: k == m.current})
	}
	return out, nil
}
func (m *epochFakeCtxMgr) SwitchContext(name string) (engine.ClusterReader, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.readers[name]
	if !ok {
		return nil, fmt.Errorf("unknown context %q", name)
	}
	if name != m.current {
		m.epoch++
		m.current = name
	}
	return r, nil
}
func (m *epochFakeCtxMgr) Close() {}
func (m *epochFakeCtxMgr) ContextEpoch() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.epoch
}

func TestOrchestratorHITLDispatchDiagnosePromotionAndSelectiveInvalidation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	devReader := newTestFixtureReader("prod")
	prodReader := newTestFixtureReader("prod")
	mgr := &epochFakeCtxMgr{
		current: "dev-gke",
		readers: map[string]engine.ClusterReader{"dev-gke": devReader, "prod-gke": prodReader},
	}
	gate, _ := devProdGate(t)
	s2 := &stubConfirmationAgent{}
	s1 := &stubDecisionRouter{}

	orch := orchestrator.New(orchestrator.Dependencies{
		ContextManager: mgr,
		DecisionRouter: s1,
		DeepAgent:      s2,
		PolicyGate:     gate,
		Scrubber:       redact.DefaultScrubber(),
		Namespace:      "prod",
	})

	// 1. diagnose --deep promotes ViewDiffConfirmation when DeepAnalysisResult carries PendingConfirmation,
	//    preserving 005.2 Warnings, DiffPreview, AuditID, ConfirmOutcome, and SuggestedChips.
	pending := &engine.PendingConfirmation{
		ID:        "conf-diag-1",
		SessionID: "sess-diag-1",
		Context:   "dev-gke",
		Target:    engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"},
	}
	s2.analyzeFn = func(engine.DeepAnalysisRequest) (*engine.DeepAnalysisResult, error) {
		s2.mu.Lock()
		s2.hasPending = true
		s2.pendingCtx = "dev-gke"
		s2.pendingEpoch = 0
		s2.mu.Unlock()
		return &engine.DeepAnalysisResult{
			Narrative:           "Proposed patch for checkout-api",
			Provider:            "gemini",
			Model:               "gemini-3-flash",
			AuditID:             "aud-prev-diag",
			ConfirmOutcome:      "pending",
			PendingConfirmation: pending,
			Warnings:            []string{"MCP prom degraded"},
			CapturedView: &engine.ViewSpec{
				Kind:        engine.ViewDiffConfirmation,
				Title:       "Confirm Patch: prod/checkout-api",
				Tier:        engine.TierSystem2Deep,
				DiffPreview: &engine.PatchPreview{UnifiedDiff: "- replicas: 2\n+ replicas: 4\n"},
			},
		}, nil
	}
	diagView, err := orch.Dispatch(ctx, engine.Action{
		Kind:      engine.ActionCLI,
		Input:     "diagnose deployment/checkout-api",
		Namespace: "prod",
		Deep:      true,
		SessionID: "sess-diag-1",
	}, nil)
	if err != nil {
		t.Fatalf("diagnose --deep HITL: %v", err)
	}
	if diagView.Kind != engine.ViewDiffConfirmation || diagView.PendingConfirmation == nil || diagView.PendingConfirmation.ID != "conf-diag-1" || diagView.DiffPreview == nil || len(diagView.Warnings) != 1 {
		t.Fatalf("diagnose --deep did not promote ViewDiffConfirmation cleanly: %+v", diagView)
	}

	// 2. ActionConfirm preserves non-empty caller act.SessionID (even if Workspace.SessionID differs!)
	//    and returns Rollout, AuditID, ConfirmOutcome, and :undo chip.
	s2.confirmFn = func(_ string, _ engine.ConfirmationDecision) (*engine.DeepAnalysisResult, error) {
		return &engine.DeepAnalysisResult{
			Narrative:      "Applied cleanly",
			Provider:       "gemini",
			Model:          "gemini-3-flash",
			AuditID:        "aud-app-1",
			ConfirmOutcome: "applied",
			Rollout:        &engine.RolloutStatus{State: "ready", Message: "ready 4/4"},
			SuggestedChips: []engine.ActionChip{{Hotkey: "1", Label: "Undo Dry-Run", Command: ":undo aud-app-1 --dry-run", Tier: engine.TierLocalFast}},
		}, nil
	}
	confView, err := orch.Dispatch(ctx, engine.Action{
		Kind:      engine.ActionConfirm,
		SessionID: "explicit-caller-sess",
		Confirm:   &engine.ConfirmationDecision{ConfirmationID: "conf-diag-1", Approved: true},
	}, nil)
	if err != nil {
		t.Fatalf("ActionConfirm: %v", err)
	}
	if s2.lastConfirmSess != "explicit-caller-sess" {
		t.Fatalf("ActionConfirm overrode caller SessionID: got %q, want explicit-caller-sess", s2.lastConfirmSess)
	}
	if s2.lastConfirmDec.ConfirmationID != "conf-diag-1" || !s2.lastConfirmDec.Approved || s2.lastConfirmDec.Force {
		t.Fatalf("ActionConfirm forwarded unexpected ConfirmationDecision: %+v", s2.lastConfirmDec)
	}
	if confView.ConfirmOutcome != "applied" || confView.AuditID != "aud-app-1" || confView.Rollout == nil || confView.Rollout.State != "ready" || len(confView.Chips) == 0 {
		t.Fatalf("ActionConfirm ViewSpec mismatch: %+v", confView)
	}

	// 3. Mid-turn switch_kube_context -> apply_resource_patch survives post-Analyze syncContext because
	//    pinned (contextName, contextEpoch) matches live state!
	s2.analyzeFn = func(engine.DeepAnalysisRequest) (*engine.DeepAnalysisResult, error) {
		_, _ = mgr.SwitchContext("prod-gke")
		_, _ = mgr.SwitchContext("dev-gke") // epoch is now 2, live ctx is dev-gke
		s2.mu.Lock()
		s2.hasPending = true
		s2.pendingCtx = "dev-gke"
		s2.pendingEpoch = mgr.ContextEpoch()
		s2.mu.Unlock()
		return &engine.DeepAnalysisResult{
			Narrative:           "Staged after mid-turn switch",
			Provider:            "gemini",
			Model:               "gemini-3-flash",
			ConfirmOutcome:      "pending",
			PendingConfirmation: &engine.PendingConfirmation{ID: "conf-mid-1", SessionID: "sess-mid", Context: "dev-gke"},
		}, nil
	}
	midView, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "switch and patch", SessionID: "sess-mid"}, nil)
	if err != nil {
		t.Fatalf("mid-turn switch+apply NL: %v", err)
	}
	if midView.Kind != engine.ViewDiffConfirmation || midView.PendingConfirmation == nil || !s2.hasPending {
		t.Fatalf("mid-turn switch->apply confirmation was falsely invalidated: view=%+v hasPending=%v", midView, s2.hasPending)
	}

	// 4. External A -> B -> A round-trip switch (epoch drift!) invalidates pending via syncContext.
	_, _ = mgr.SwitchContext("prod-gke")
	_, _ = mgr.SwitchContext("dev-gke") // same name dev-gke, higher epoch!
	if _, err := orch.Dispatch(ctx, engine.Action{
		Kind:      engine.ActionConfirm,
		SessionID: "sess-mid",
		Confirm:   &engine.ConfirmationDecision{ConfirmationID: "conf-mid-1", Approved: true},
	}, nil); err != nil {
		t.Fatalf("ActionConfirm after A->B->A: %v", err)
	}
	if s2.hasPending || s2.invalidatedCount == 0 {
		t.Fatalf("A->B->A epoch drift must invalidate pending confirmation: hasPending=%v inv=%d", s2.hasPending, s2.invalidatedCount)
	}

	// 5. New natural-language turn invalidates any prior pending confirmation via beginAITurn BEFORE Analyze runs,
	// without S1 MutationIntent blocking advisory prompts in observe mode.
	_, _ = orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":ctx prod-gke"}, nil) // switch to observe
	s2.mu.Lock()
	s2.hasPending = true
	s2.pendingCtx = "prod-gke"
	s2.pendingEpoch = mgr.ContextEpoch()
	invBefore := s2.invalidatedCount
	var pendingAtAnalyzeStart bool
	s2.analyzeFn = func(engine.DeepAnalysisRequest) (*engine.DeepAnalysisResult, error) {
		s2.mu.Lock()
		pendingAtAnalyzeStart = s2.hasPending
		s2.mu.Unlock()
		return &engine.DeepAnalysisResult{Narrative: "Advisory scaling guidance only.", Provider: "gemini", Model: "gemini-3.8-flash"}, nil
	}
	s2.mu.Unlock()
	s1.result = &engine.DecisionResult{MutationIntent: true}
	var denied *policy.DeniedError
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "how do I scale prod safely?"}, nil); err != nil {
		t.Fatalf("advisory NL prompt in observe context must pass to System 2, got %v", err)
	}
	if pendingAtAnalyzeStart || s2.hasPending || s2.invalidatedCount <= invBefore {
		t.Fatalf("new NL turn must invalidate prior pending confirmation BEFORE Analyze runs (pendingAtStart=%v hasPending=%v inv=%d/%d)", pendingAtAnalyzeStart, s2.hasPending, s2.invalidatedCount, invBefore)
	}

	// 6. Direct ActionConfirm(Approved=true) on observe context fails closed via PolicyGate.CheckMutation.
	if _, err := orch.Dispatch(ctx, engine.Action{
		Kind:      engine.ActionConfirm,
		SessionID: "sess-obs",
		Confirm:   &engine.ConfirmationDecision{ConfirmationID: "conf-obs", Approved: true},
	}, nil); !errors.As(err, &denied) {
		t.Fatalf("direct ActionConfirm(Approved=true) in observe context must return *policy.DeniedError, got %v", err)
	}

	// 7. :audit maps "invalidated" decision to SeverityWarning.
	_ = gate.Store().Append(policy.AuditRecord{
		ID: "aud-inv-1", Context: "prod-gke", Action: "patch", Decision: "invalidated",
		Target: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"},
	})
	auditView, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":audit"}, nil)
	if err != nil {
		t.Fatalf(":audit: %v", err)
	}
	var sawInvWarn bool
	for _, row := range auditView.Rows {
		if row.ID == "aud-inv-1" && row.Severity == engine.SeverityWarning {
			sawInvWarn = true
		}
	}
	if !sawInvWarn {
		t.Fatalf(":audit did not map invalidated decision to SeverityWarning: %+v", auditView.Rows)
	}
}

type capCountingReader struct {
	*orchFakeReader
	capCalls  atomic.Int32
	serverVer string
}

func (c *capCountingReader) Capabilities(ctx context.Context) (*engine.ServerCapabilities, error) {
	c.capCalls.Add(1)
	if c.serverVer != "" {
		return &engine.ServerCapabilities{ServerVersion: c.serverVer, Major: 1, Minor: 34}, nil
	}
	return c.orchFakeReader.Capabilities(ctx)
}

type fakeModelManager struct {
	mu            sync.RWMutex
	kopilotProf   string
	kopilotModel  string
	kopilotStatus string
	kopilotAgent  engine.DeepAgent
	routerProf    string
	routerModel   string
	routerStatus  string
	router        engine.DecisionRouter
	models        []engine.ModelProfileInfo
	switchKFn     func(profile string) error
}

func (m *fakeModelManager) ListModels() []engine.ModelProfileInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]engine.ModelProfileInfo, len(m.models))
	copy(out, m.models)
	for i := range out {
		switch out[i].Role {
		case engine.ModelRoleKopilot:
			out[i].Active = m.kopilotAgent != nil && out[i].Profile == m.kopilotProf
		case engine.ModelRoleRouter:
			if m.router == nil {
				out[i].Active = out[i].Profile == "off"
			} else {
				out[i].Active = out[i].Profile == m.routerProf
			}
		}
	}
	return out
}

func (m *fakeModelManager) ActiveKopilot() (string, string, string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.kopilotProf, m.kopilotModel, m.kopilotStatus
}

func (m *fakeModelManager) ActiveRouter() (string, string, string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.routerProf, m.routerModel, m.routerStatus
}

func (m *fakeModelManager) SwitchKopilot(_ context.Context, profileName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.switchKFn != nil {
		return m.switchKFn(profileName)
	}
	if profileName == m.kopilotProf && m.kopilotAgent != nil {
		return nil
	}
	for _, info := range m.models {
		if info.Role == engine.ModelRoleKopilot && info.Profile == profileName {
			m.kopilotProf = profileName
			m.kopilotModel = info.Model
			m.kopilotStatus = "active"
			return nil
		}
	}
	return fmt.Errorf("unknown model profile %q", profileName)
}

func (m *fakeModelManager) SwitchRouter(profileName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if profileName == "off" {
		m.routerProf = ""
		m.routerModel = "off"
		m.routerStatus = "disabled"
		m.router = nil
		return nil
	}
	for _, info := range m.models {
		if info.Role == engine.ModelRoleRouter && info.Profile == profileName {
			m.routerProf = profileName
			m.routerModel = info.Model
			m.routerStatus = "active"
			return nil
		}
	}
	return fmt.Errorf("unknown router profile %q", profileName)
}

func (m *fakeModelManager) DeepAgent() engine.DeepAgent {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.kopilotAgent
}

func (m *fakeModelManager) DecisionRouter() engine.DecisionRouter {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.router
}

func (m *fakeModelManager) Close() error { return nil }

func TestOrchestratorCtxOfflineAndLazyServerVersionCrossContextParity(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dev := &capCountingReader{orchFakeReader: newTestFixtureReader("dev"), serverVer: "v1.34.1"}
	prod := &capCountingReader{orchFakeReader: newTestFixtureReader("prod"), serverVer: "v1.33.5"}
	mgr := &epochFakeCtxMgr{
		current: "dev-gke",
		readers: map[string]engine.ClusterReader{"dev-gke": dev, "prod-gke": prod},
	}
	degradedMgr := &fakeModelManager{
		kopilotModel:  "key missing",
		kopilotStatus: "missing key",
		kopilotAgent:  nil,
		routerModel:   "off",
	}

	orch := orchestrator.New(orchestrator.Dependencies{
		ContextManager: mgr,
		ModelManager:   degradedMgr,
		ClusterContext: "dev-gke",
		Namespace:      "prod",
	})

	// 1. :ctx and :ctx <target> are strictly offline (0 Capabilities calls).
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":ctx"}, nil); err != nil {
		t.Fatalf(":ctx failed: %v", err)
	}
	if dev.capCalls.Load() != 0 {
		t.Fatalf(":ctx called Capabilities %d times, want 0", dev.capCalls.Load())
	}

	// 2. diagnose --deep with degraded Kopilot keeps 0 cluster calls before *AINotConfiguredError.
	var notCfg *orchestrator.AINotConfiguredError
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "diagnose deployment/checkout-api -n prod", Deep: true}, nil); !errors.As(err, &notCfg) {
		t.Fatalf("diagnose --deep degraded = %v, want *AINotConfiguredError", err)
	}
	if dev.calls() != 0 || dev.capCalls.Load() != 0 {
		t.Fatalf("degraded diagnose --deep touched cluster: list=%d cap=%d", dev.calls(), dev.capCalls.Load())
	}

	// 3. First active cluster command (:po) lazily caches ServerVersion once; second :po makes 0 extra Capabilities calls.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":po -n prod"}, nil); err != nil {
		t.Fatalf(":po #1: %v", err)
	}
	if got := orch.Workspace().ServerVersion; got != "v1.34.1" {
		t.Fatalf("Workspace.ServerVersion = %q, want v1.34.1", got)
	}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":deploy -n prod"}, nil); err != nil {
		t.Fatalf(":deploy: %v", err)
	}
	if dev.capCalls.Load() != 1 {
		t.Fatalf("dev Capabilities calls = %d, want 1 cached call", dev.capCalls.Load())
	}

	// 4. :ctx prod-gke stays strictly offline, clears ServerVersion, and next :po refreshes prod version.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":ctx prod-gke"}, nil); err != nil {
		t.Fatalf(":ctx prod-gke: %v", err)
	}
	if prod.capCalls.Load() != 0 || orch.Workspace().ServerVersion != "" {
		t.Fatalf("offline :ctx prod-gke must clear ServerVersion with 0 Capabilities calls: cap=%d ver=%q", prod.capCalls.Load(), orch.Workspace().ServerVersion)
	}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":po -n prod"}, nil); err != nil {
		t.Fatalf(":po on prod: %v", err)
	}
	if got := orch.Workspace().ServerVersion; got != "v1.33.5" || prod.capCalls.Load() != 1 {
		t.Fatalf("prod ServerVersion=%q capCalls=%d, want v1.33.5 / 1", got, prod.capCalls.Load())
	}

	// 5. External A -> B -> A round-trip (epoch drift on same name "prod-gke") clears stale ServerVersion in Workspace().
	_, _ = mgr.SwitchContext("dev-gke")
	_, _ = mgr.SwitchContext("prod-gke")
	if got := orch.Workspace().ServerVersion; got != "" {
		t.Fatalf("external A->B->A epoch drift must clear stale ServerVersion in Workspace(), got %q", got)
	}
}

func TestOrchestratorModelAndPolicyRejectUnknownFlagsExtraArgsAndNilDeps(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	gate, _ := devProdGate(t)
	mm := &fakeModelManager{
		kopilotProf:   "p1",
		kopilotModel:  "model-1",
		kopilotStatus: "active",
		kopilotAgent:  &stubDeepAgent{},
		models: []engine.ModelProfileInfo{
			{Profile: "p1", Role: engine.ModelRoleKopilot, Provider: engine.ProviderOpenAICompat, Model: "model-1", Active: true, Ready: true, Status: "active"},
			{Profile: "s1", Role: engine.ModelRoleRouter, Provider: engine.ProviderGeminiDecision, Model: "gemini-decision-1", Ready: true, Status: "ready"},
		},
	}
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         newTestFixtureReader("prod"),
		ModelManager:   mm,
		PolicyGate:     gate,
		ClusterContext: "dev-gke",
	})

	badInputs := []string{
		":models extra",
		":models --json",
		":model --bogus",
		":model off",
		":model kopilot",
		":model router",
		":model kopilot off",
		":model kopilot p1 --force",
		":model router s1 extra",
		":model unknownrole p1",
		":policy --bogus",
		":policy propose --force",
		":policy bogus",
		":policy propose extra",
		":mode --flag",
	}
	for _, in := range badInputs {
		if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: in}, nil); err == nil {
			t.Errorf("expected validation error for %q", in)
		}
	}

	// Empty active context on :policy propose must fail cleanly.
	emptyCtxOrch := orchestrator.New(orchestrator.Dependencies{
		PolicyGate: gate,
		Reader:     newTestFixtureReader("prod"),
	})
	if _, err := emptyCtxOrch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":policy propose"}, nil); err == nil {
		t.Errorf("expected error for :policy propose with empty active context")
	}

	// Nil ModelManager and nil PolicyGate fail cleanly without panicking.
	nilDepsOrch := orchestrator.New(orchestrator.Dependencies{
		Reader:         newTestFixtureReader("prod"),
		ClusterContext: "dev-gke",
	})
	for _, in := range []string{":models", ":model", ":model p1", ":policy", ":mode", ":policy propose"} {
		if _, err := nilDepsOrch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: in}, nil); err == nil {
			t.Errorf("nil deps must fail cleanly on %q", in)
		}
	}
}

func TestOrchestratorPolicyChangeInvalidatesPendingWithReasonOnlyOnChange(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	gate := policy.NewGate(config.PolicyConfig{
		DefaultMode:      engine.PolicyObserve,
		ContextOverrides: map[string]engine.PolicyMode{"dev-gke": engine.PolicyObserve},
	}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl")))

	var invReasons []string
	var mu sync.Mutex
	s2 := &stubConfirmationAgent{hasPending: true, pendingCtx: "dev-gke"}
	// Wrap s2 via custom ConfirmationAgent to record invalidation reason strings.
	reasonAgent := &reasonTrackingConfirmAgent{
		stubConfirmationAgent: s2,
		onInvalidate: func(reason string) {
			mu.Lock()
			invReasons = append(invReasons, reason)
			mu.Unlock()
		},
	}
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         newTestFixtureReader("prod"),
		DeepAgent:      reasonAgent,
		PolicyGate:     gate,
		ClusterContext: "dev-gke",
	})

	// 1. Bare :policy renders Policy Modes table with Ref == nil and active "*" on observe.
	pv, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":policy"}, nil)
	if err != nil {
		t.Fatalf(":policy failed: %v", err)
	}
	if len(pv.Columns) != 4 || pv.Columns[1].Name != "MODE" || pv.Rows[0].Cells[0] != "*" || pv.Rows[0].Ref != nil {
		t.Fatalf("unexpected :policy table: %+v", pv)
	}

	// 2. Setting same effective mode (observe -> observe) does NOT invalidate pending.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":mode observe"}, nil); err != nil {
		t.Fatalf(":mode observe: %v", err)
	}
	if !s2.hasPending || len(invReasons) != 0 {
		t.Fatalf("same-mode :mode observe must not invalidate pending: hasPending=%v reasons=%v", s2.hasPending, invReasons)
	}

	// 3. Changing mode (observe -> propose) invalidates pending with reason "policy-changed" while keeping SessionID.
	_, _ = orch.Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "hello", SessionID: "keep-sess-1"}, nil)
	mu.Lock()
	invReasons = nil
	mu.Unlock()
	reasonAgent.mu.Lock()
	reasonAgent.hasPending = true
	reasonAgent.mu.Unlock()
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":policy propose"}, nil); err != nil {
		t.Fatalf(":policy propose: %v", err)
	}
	if reasonAgent.hasPending || len(invReasons) != 1 || invReasons[0] != "policy-changed" {
		t.Fatalf("mode change must invalidate with policy-changed: hasPending=%v reasons=%v", reasonAgent.hasPending, invReasons)
	}
	if ws := orch.Workspace(); ws.PolicyMode != engine.PolicyPropose || ws.SessionID != "keep-sess-1" {
		t.Fatalf("policy switch must update PolicyMode without clearing SessionID: %+v", ws)
	}

	// 4. --readonly hard-blocks :policy propose and :mode auto-safe with *policy.DeniedError.
	roGate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, true, nil)
	roOrch := orchestrator.New(orchestrator.Dependencies{
		Reader:         newTestFixtureReader("prod"),
		PolicyGate:     roGate,
		ClusterContext: "dev-gke",
	})
	var denied *policy.DeniedError
	for _, cmd := range []string{":policy propose", ":mode auto-safe"} {
		if _, err := roOrch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: cmd}, nil); !errors.As(err, &denied) {
			t.Errorf("%s under --readonly = %v, want *policy.DeniedError", cmd, err)
		}
	}
	roTable, err := roOrch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":mode"}, nil)
	if err != nil || !strings.Contains(roTable.Subtitle, "--readonly") {
		t.Fatalf("expected --readonly subtitle on :mode table, got %+v err=%v", roTable, err)
	}
}

type reasonTrackingConfirmAgent struct {
	*stubConfirmationAgent
	onInvalidate func(reason string)
}

func (r *reasonTrackingConfirmAgent) InvalidatePending(reason string) bool {
	if r.onInvalidate != nil {
		r.onInvalidate(reason)
	}
	return r.stubConfirmationAgent.InvalidatePending(reason)
}

func TestOrchestratorRefusesModelAndRouterSwapDuringInFlightConfirmPendingAndDegradedAINotConfigured(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	confirmStarted := make(chan struct{})
	confirmRelease := make(chan struct{})
	s2 := &stubConfirmationAgent{
		confirmFn: func(string, engine.ConfirmationDecision) (*engine.DeepAnalysisResult, error) {
			close(confirmStarted)
			<-confirmRelease
			return &engine.DeepAnalysisResult{ConfirmOutcome: "applied", AuditID: "aud-1", Narrative: "ok"}, nil
		},
	}
	s1 := &stubDecisionRouter{result: &engine.DecisionResult{ViewKind: engine.ViewDynamicTable, RouterMode: "gemini-decision"}}
	mm := &fakeModelManager{
		kopilotProf:   "p1",
		kopilotModel:  "model-1",
		kopilotStatus: "active",
		kopilotAgent:  s2,
		routerProf:    "s1",
		routerModel:   "gemini-decision-1",
		routerStatus:  "active",
		router:        s1,
		models: []engine.ModelProfileInfo{
			{Profile: "p1", Role: engine.ModelRoleKopilot, Provider: engine.ProviderOpenAICompat, Model: "model-1"},
			{Profile: "p2", Role: engine.ModelRoleKopilot, Provider: engine.ProviderOpenAICompat, Model: "model-2"},
			{Profile: "s1", Role: engine.ModelRoleRouter, Provider: engine.ProviderGeminiDecision, Model: "gemini-decision-1"},
		},
	}
	gate, _ := devProdGate(t)
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         newTestFixtureReader("prod"),
		ModelManager:   mm,
		PolicyGate:     gate,
		ClusterContext: "dev-gke",
	})

	done := make(chan error, 1)
	go func() {
		_, err := orch.Dispatch(ctx, engine.Action{
			Kind:      engine.ActionConfirm,
			SessionID: "sess-1",
			Confirm:   &engine.ConfirmationDecision{ConfirmationID: "c1", Approved: true},
		}, nil)
		done <- err
	}()
	<-confirmStarted

	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":model p2"}, nil); err == nil {
		t.Errorf("expected :model p2 to fail while ConfirmPending is in flight")
	}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":model router off"}, nil); err == nil {
		t.Errorf("expected :model router off to fail while ConfirmPending is in flight")
	}

	close(confirmRelease)
	if err := <-done; err != nil {
		t.Fatalf("ConfirmPending failed: %v", err)
	}

	// Now swap router off concurrently with EnrichView to verify snapshot safety.
	var wg sync.WaitGroup
	sampleView := &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "PO", Tier: engine.TierLocalFast}
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 20 {
			_, _ = orch.EnrichView(ctx, sampleView)
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":model router off"}, nil)
		_, _ = orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":model router s1"}, nil)
	}()
	wg.Wait()

	// Degraded ModelManager (DeepAgent() == nil) preserves *AINotConfiguredError fail-fast, and :model recovers it.
	mm.mu.Lock()
	mm.kopilotProf = ""
	mm.kopilotModel = "key missing"
	mm.kopilotStatus = "missing key"
	mm.kopilotAgent = nil
	mm.mu.Unlock()
	var notCfg *orchestrator.AINotConfiguredError
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "why"}, nil); !errors.As(err, &notCfg) {
		t.Fatalf("expected *AINotConfiguredError when degraded, got %v", err)
	}
	mm.switchKFn = func(profile string) error {
		mm.kopilotProf = profile
		mm.kopilotModel = "model-2"
		mm.kopilotStatus = "active"
		mm.kopilotAgent = s2
		return nil
	}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":model kopilot p2"}, nil); err != nil {
		t.Fatalf(":model kopilot p2 recovery failed: %v", err)
	}
	if ws := orch.Workspace(); ws.ActiveKopilotProfile != "p2" || ws.ActiveKopilotModel != "model-2" {
		t.Fatalf("expected recovered Workspace model fields, got %+v", ws)
	}
}

func TestOrchestratorKopilotSwapClearsLastPayloadAndSessionIDOnlyOnChange(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	s2 := &stubResettableDeepAgent{
		result: &engine.DeepAnalysisResult{
			Narrative:       "done",
			Provider:        engine.ProviderOpenAICompat,
			Model:           "model-1",
			OutboundPayload: `{"turn":"one"}`,
		},
	}
	s1 := &stubDecisionRouter{result: &engine.DecisionResult{ViewKind: engine.ViewDynamicTable, RouterMode: "gemini-decision"}}
	mm := &fakeModelManager{
		kopilotProf:   "p1",
		kopilotModel:  "model-1",
		kopilotStatus: "active",
		kopilotAgent:  s2,
		routerProf:    "s1",
		routerModel:   "gemini-decision-1",
		routerStatus:  "active",
		router:        s1,
		models: []engine.ModelProfileInfo{
			{Profile: "p1", Role: engine.ModelRoleKopilot, Provider: engine.ProviderOpenAICompat, Model: "model-1"},
			{Profile: "p2", Role: engine.ModelRoleKopilot, Provider: engine.ProviderOpenAICompat, Model: "model-2"},
			{Profile: "s1", Role: engine.ModelRoleRouter, Provider: engine.ProviderGeminiDecision, Model: "gemini-decision-1"},
		},
	}
	rd := newTestFixtureReader("prod")
	ctxMgr := newFakeCtxMgr(map[string]engine.ClusterReader{"dev-gke": rd, "prod-gke": rd})
	orch := orchestrator.New(orchestrator.Dependencies{
		ContextManager: ctxMgr,
		ModelManager:   mm,
		Namespace:      "prod",
	})

	// 1. Run NL turn to populate LastPayload and SessionID.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "check pods", SessionID: "sess-keep"}, nil); err != nil {
		t.Fatalf("NL turn: %v", err)
	}
	if ws := orch.Workspace(); ws.LastPayload != `{"turn":"one"}` || ws.SessionID != "sess-keep" {
		t.Fatalf("expected populated LastPayload and SessionID, got %+v", ws)
	}

	// 2. Same-profile Kopilot no-op preserves LastPayload & SessionID.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":model kopilot p1"}, nil); err != nil {
		t.Fatalf("same-profile :model kopilot p1: %v", err)
	}
	if ws := orch.Workspace(); ws.LastPayload != `{"turn":"one"}` || ws.SessionID != "sess-keep" {
		t.Fatalf("same-profile swap must preserve LastPayload & SessionID, got %+v", ws)
	}

	// 3. Router swap preserves LastPayload & SessionID while updating ActiveRouterModel.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":model router off"}, nil); err != nil {
		t.Fatalf(":model router off: %v", err)
	}
	if ws := orch.Workspace(); ws.LastPayload != `{"turn":"one"}` || ws.SessionID != "sess-keep" || ws.ActiveRouterModel != "off" {
		t.Fatalf("router off swap broke LastPayload/SessionID/ActiveRouterModel: %+v", ws)
	}

	// 4. Different Kopilot swap clears LastPayload, clears SessionID, resets agent outbound, updates Workspace.
	resetsBefore := s2.resets
	mv, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":model p2"}, nil)
	if err != nil {
		t.Fatalf(":model p2: %v", err)
	}
	if ws := orch.Workspace(); ws.LastPayload != "" || ws.SessionID != "" || ws.ActiveKopilotProfile != "p2" || ws.ActiveKopilotModel != "model-2" {
		t.Fatalf("kopilot swap did not clear LastPayload/SessionID or update labels: %+v", ws)
	}
	if s2.resets <= resetsBefore {
		t.Errorf("kopilot swap must call ResetOutboundPayload")
	}
	if len(mv.Columns) != 6 || mv.Columns[1].Name != "PROFILE" || mv.Rows[0].Ref != nil {
		t.Fatalf("unexpected :models view returned by :model p2: %+v", mv)
	}

	// 5. CachedPaletteData returns in-memory contexts and separated kopilot/router profiles with 0 cluster calls.
	listBefore := rd.calls()
	var pcp engine.PaletteCacheProvider = orch
	cache := pcp.CachedPaletteData()
	if rd.calls() != listBefore {
		t.Fatalf("CachedPaletteData triggered cluster calls")
	}
	if len(cache.Contexts) != 2 || len(cache.KopilotProfiles) != 2 || len(cache.RouterProfiles) != 1 || cache.RouterProfiles[0] != "s1" {
		t.Fatalf("unexpected CachedPaletteData: %+v", cache)
	}
}

type dpv2DashReader struct {
	*orchFakeReader
	dpv2Mu          sync.Mutex
	dpv2Caps        bool
	hubbleDetected  bool
	hubbleProbeErr  error
	probeCalls      atomic.Int32
	signals         *engine.NetworkSignals
	signalsErr      error
	signalQuerySeen engine.NetworkSignalsQuery
}

func (d *dpv2DashReader) setState(hubbleDetected bool, signals *engine.NetworkSignals) {
	d.dpv2Mu.Lock()
	d.hubbleDetected = hubbleDetected
	d.signals = signals
	d.dpv2Mu.Unlock()
}

func (d *dpv2DashReader) Capabilities(ctx context.Context) (*engine.ServerCapabilities, error) {
	caps, err := d.orchFakeReader.Capabilities(ctx)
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

func (d *dpv2DashReader) NetworkSignals(_ context.Context, q engine.NetworkSignalsQuery) (*engine.NetworkSignals, error) {
	d.dpv2Mu.Lock()
	d.signalQuerySeen = q
	sig, err := d.signals, d.signalsErr
	d.dpv2Mu.Unlock()
	return sig, err
}

func (d *dpv2DashReader) DetectHubbleRelay(context.Context) (bool, error) {
	d.probeCalls.Add(1)
	d.dpv2Mu.Lock()
	ok, err := d.hubbleDetected, d.hubbleProbeErr
	d.dpv2Mu.Unlock()
	return ok, err
}

type capturingToolRouter struct {
	mu    sync.Mutex
	tools []string
}

func (c *capturingToolRouter) Route(_ context.Context, req engine.DecisionRequest) (*engine.DecisionResult, error) {
	c.mu.Lock()
	c.tools = append([]string(nil), req.AvailableTools...)
	c.mu.Unlock()
	return &engine.DecisionResult{
		EscalateSystem2: true,
		RouterMode:      "gemini-decision",
	}, nil
}

func (c *capturingToolRouter) Mode() string { return "gemini-decision" }

func TestOrchestratorDashNetDPv2SignalsHubbleProbeAndSystem2ToolNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	base := newTestFixtureReader("prod")
	base.docs[engine.GVRServices] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "Service",
		Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "pay-svc"},
		Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"app": "checkout-api"}}},
	}}
	base.docs[engine.GVRPods] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "Pod",
		Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "kube-system", Name: "anetd-node1"},
		Raw: map[string]any{
			"metadata": map[string]any{"labels": map[string]any{"k8s-app": "anetd"}},
			"spec":     map[string]any{"nodeName": "node-1"},
			"status": map[string]any{
				"phase": "Running",
				"conditions": []any{
					map[string]any{"type": "Ready", "status": "False"},
				},
			},
		},
	}}

	reader := &dpv2DashReader{
		orchFakeReader: base,
		dpv2Caps:       true,
		hubbleDetected: true,
		signals: &engine.NetworkSignals{
			Available:        true,
			Source:           "anetd-metrics",
			DropRatePerS:     14.5,
			TCPRSTRatePerS:   6.2,
			EgressFlowsPerS:  220.0,
			HealthyAnetdPods: 0,
			TotalAnetdPods:   1,
			ScrapedNodes:     1,
			TopDropReasons:   []engine.DropReasonCount{{Reason: "POLICY_DENIED token=secretdrop99", Total: 145}},
		},
	}

	router := &capturingToolRouter{}
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         reader,
		DecisionRouter: router,
		DeepAgent:      &stubDeepAgent{},
		ClusterContext: "prod-gke",
		Namespace:      "prod",
	})

	// 1. Live DPv2 signals + lazy Hubble Relay detection -> live KPIs, Trace Drops chip, DPv2 analyzer findings, scrubbed secrets.
	view, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":dash net -n prod"}, nil)
	if err != nil {
		t.Fatalf(":dash net live DPv2 failed: %v", err)
	}
	if reader.probeCalls.Load() == 0 {
		t.Errorf("expected :dash net to invoke HubbleProbeProvider.DetectHubbleRelay lazily")
	}
	if view.Cockpit == nil || len(view.Cockpit.KPIs) != 4 || view.Cockpit.KPIs[0].Label != "POLICY DROPS/S" {
		t.Fatalf("expected live DPv2 KPIs on :dash net, got %+v", view.Cockpit)
	}
	if strings.Contains(view.Cockpit.KPIs[0].Detail, "secretdrop99") {
		t.Errorf("KPI detail leaked inline secret: %q", view.Cockpit.KPIs[0].Detail)
	}
	if len(view.Chips) != 4 || view.Chips[3].Command != ":flows --verdict DROPPED" {
		t.Errorf("expected chip 4 Trace Drops (:flows --verdict DROPPED), got %+v", view.Chips)
	}
	foundAnetd := false
	for _, r := range view.Rows {
		if strings.Contains(strings.Join(r.Cells, "|"), "anetd") {
			foundAnetd = true
			break
		}
	}
	if !foundAnetd {
		t.Errorf("expected :dash net to execute anetd_datapath_health analyzer, rows=%+v", view.Rows)
	}

	// 2. Autopilot pods/proxy 403 degraded signals + Hubble unavailable -> DegradedSources populated & scrubbed, chip 4 falls back to :svc.
	reader.setState(false, &engine.NetworkSignals{
		Available:      false,
		Source:         "unavailable",
		DegradedReason: "kube-system pods/proxy denied (Autopilot RBAC); token=abcsecret99",
	})
	degView, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":dash net -n prod"}, nil)
	if err != nil {
		t.Fatalf(":dash net degraded DPv2 failed: %v", err)
	}
	if degView.Cockpit == nil || len(degView.Cockpit.DegradedSources) != 1 {
		t.Fatalf("expected DegradedSources on Autopilot 403, got %+v", degView.Cockpit)
	}
	if strings.Contains(degView.Cockpit.DegradedSources[0], "abcsecret99") || strings.Contains(degView.Subtitle, "abcsecret99") {
		t.Errorf("DegradedSources or Subtitle leaked inline secret: cockpit=%+v sub=%q", degView.Cockpit.DegradedSources, degView.Subtitle)
	}
	if len(degView.Chips) != 4 || degView.Chips[3].Command != ":svc" {
		t.Errorf("expected degraded chip 4 fallback :svc, got %+v", degView.Chips)
	}

	// 3. System 2 tool advertisement in System 1 EnrichView includes get_dataplane_signals and get_network_flows.
	if _, err := orch.EnrichView(ctx, degView); err != nil {
		t.Fatalf("EnrichView failed: %v", err)
	}
	router.mu.Lock()
	toolsJoined := strings.Join(router.tools, ",")
	router.mu.Unlock()
	if !strings.Contains(toolsJoined, "get_dataplane_signals") || !strings.Contains(toolsJoined, "get_network_flows") {
		t.Errorf("system2ToolNames missing DPv2 tools: %v", router.tools)
	}
}

func TestHubbleAliasRoutesToFlows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	now := time.Now().UTC()
	base := newTestFixtureReader("prod")
	reader := &flowsFakeReader{
		orchFakeReader: base,
		snap: &engine.FlowSnapshot{
			Available: true,
			Source:    "hubble-grpc",
			Flows: []engine.NetworkFlow{{
				Timestamp:   now,
				Verdict:     "DROPPED",
				Direction:   "EGRESS",
				Source:      "prod/checkout-api-1",
				Destination: "api.stripe.com",
				Protocol:    "TCP",
				Port:        443,
				DropReason:  "POLICY_DENIED",
			}},
		},
	}

	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         reader,
		ClusterContext: "dpv2-gke",
		Namespace:      "prod",
	})

	hv, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":hubble"}, nil)
	if err != nil {
		t.Fatalf(":hubble dispatch failed: %v", err)
	}
	if hv.TableMeta == nil || hv.TableMeta.ViewKey != "flows" {
		t.Fatalf(":hubble expected TableMeta.ViewKey=flows, got %+v", hv.TableMeta)
	}
	if len(hv.Rows) != 1 || hv.Rows[0].Cells[1] != "DROPPED" {
		t.Fatalf(":hubble expected 1 flow row, got %+v", hv.Rows)
	}

	hvDrop, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":hubble --verdict DROPPED --limit 15"}, nil)
	if err != nil {
		t.Fatalf(":hubble --verdict DROPPED failed: %v", err)
	}
	if hvDrop.TableMeta == nil || hvDrop.TableMeta.ViewKey != "flows" {
		t.Fatalf(":hubble --verdict DROPPED TableMeta = %+v", hvDrop.TableMeta)
	}
	q := reader.lastFlowQuery()
	if q.Namespace != "prod" || q.Verdict != "DROPPED" || q.Limit != 15 {
		t.Fatalf(":hubble FlowQuery = %+v, want ns=prod verdict=DROPPED limit=15", q)
	}
}

func TestNSAllNamespacesSwitch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	r := newTestFixtureReader("prod")
	r.docs[engine.GVRNamespaces] = []engine.ResourceDoc{
		{APIVersion: "v1", Kind: "Namespace", Ref: engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: "prod"}},
		{APIVersion: "v1", Kind: "Namespace", Ref: engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: "kube-system"}},
	}
	r.docs[engine.GVRPods] = []engine.ResourceDoc{
		{APIVersion: "v1", Kind: "Pod", Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-a"}},
		{APIVersion: "v1", Kind: "Pod", Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "kube-system", Name: "coredns-1"}},
	}

	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         r,
		ClusterContext: "prod-gke",
		Namespace:      "prod",
	})

	// Bare :ns still lists namespaces without changing active namespace.
	nsList, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":ns"}, nil)
	if err != nil {
		t.Fatalf(":ns failed: %v", err)
	}
	if nsList.TableMeta == nil || nsList.TableMeta.GVR != engine.GVRNamespaces || len(nsList.Rows) != 2 {
		t.Fatalf("expected :ns to list 2 namespaces, got meta=%+v rows=%d", nsList.TableMeta, len(nsList.Rows))
	}
	if got := orch.Workspace().Namespace; got != "prod" {
		t.Fatalf("bare :ns mutated Namespace to %q, want prod", got)
	}

	// :ns -A switches workspace namespace to all ("") and lists Pods across all namespaces.
	allView, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":ns -A"}, nil)
	if err != nil {
		t.Fatalf(":ns -A failed: %v", err)
	}
	if got := orch.Workspace().Namespace; got != "" {
		t.Errorf(":ns -A Namespace = %q, want empty (all namespaces)", got)
	}
	if allView.TableMeta == nil || allView.TableMeta.GVR != engine.GVRPods || len(allView.Rows) != 2 || !strings.Contains(allView.Title, "all namespaces") {
		t.Fatalf(":ns -A view mismatch: title=%q meta=%+v rows=%d", allView.Title, allView.TableMeta, len(allView.Rows))
	}

	// :ns kube-system then :ns --all-namespaces resets back to all namespaces.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":ns kube-system"}, nil); err != nil {
		t.Fatalf(":ns kube-system failed: %v", err)
	}
	if got := orch.Workspace().Namespace; got != "kube-system" {
		t.Fatalf(":ns kube-system Namespace = %q, want kube-system", got)
	}
	allLong, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":ns --all-namespaces"}, nil)
	if err != nil {
		t.Fatalf(":ns --all-namespaces failed: %v", err)
	}
	if got := orch.Workspace().Namespace; got != "" {
		t.Errorf(":ns --all-namespaces Namespace = %q, want empty", got)
	}
	if allLong.TableMeta == nil || allLong.TableMeta.GVR != engine.GVRPods || len(allLong.Rows) != 2 {
		t.Fatalf(":ns --all-namespaces view mismatch: meta=%+v rows=%d", allLong.TableMeta, len(allLong.Rows))
	}
}

type stubSkillCatalog struct {
	skills []engine.SkillInfo
}

func (s *stubSkillCatalog) ListSkills() []engine.SkillInfo {
	return append([]engine.SkillInfo(nil), s.skills...)
}

type stubSessionCatalog struct {
	sessions  []engine.SessionInfo
	history   map[string][]engine.SessionMessage
	lastActID string
}

func (s *stubSessionCatalog) ListSessions(_ context.Context, activeSessionID string) ([]engine.SessionInfo, error) {
	s.lastActID = activeSessionID
	out := make([]engine.SessionInfo, len(s.sessions))
	for i, item := range s.sessions {
		item.Active = activeSessionID != "" && item.ID == activeSessionID
		out[i] = item
	}
	return out, nil
}

func (s *stubSessionCatalog) LoadSessionHistory(_ context.Context, sessionID string, maxMessages int) ([]engine.SessionMessage, error) {
	if err := engine.ValidateSessionID(sessionID); err != nil {
		return nil, err
	}
	msgs := s.history[sessionID]
	if maxMessages > 0 && len(msgs) > maxMessages {
		msgs = msgs[len(msgs)-maxMessages:]
	}
	return append([]engine.SessionMessage(nil), msgs...), nil
}

type stubConfirmAgentForSession struct {
	stubDeepAgent
	confirmRes      *engine.DeepAnalysisResult
	invalidatedWith string
}

func (a *stubConfirmAgentForSession) ConfirmPending(_ context.Context, _ string, _ engine.ConfirmationDecision, _ func(engine.StreamDelta)) (*engine.DeepAnalysisResult, error) {
	return a.confirmRes, nil
}

func (a *stubConfirmAgentForSession) InvalidatePending(reason string) bool {
	a.invalidatedWith = reason
	return true
}

func (a *stubConfirmAgentForSession) InvalidatePendingIfStale(string, uint64, string) bool {
	return false
}

// TestNaturalLanguageContextSwitchLatchesAutoSwitchAndPreservesNilActiveResource covers Carry-Over I-1.
func TestNaturalLanguageContextSwitchLatchesAutoSwitchAndPreservesNilActiveResource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	dev := newTestFixtureReader("dev")
	prod := newTestFixtureReader("prod")
	mgr := newFakeCtxMgr(map[string]engine.ClusterReader{"dev-gke": dev, "prod-gke": prod})
	gate, _ := devProdGate(t)

	// Start with an active resource in dev-gke.
	nodes := engine.FormatResourceTable("NODES (prod-gke)", engine.GVRNodes, prod.docs[engine.GVRNodes], engine.TierSystem2Deep)
	deep := &stubDeepAgent{
		onAnalyze: func() { _, _ = mgr.SwitchContext("prod-gke") },
		result: &engine.DeepAnalysisResult{
			Narrative:        "Switched to prod-gke and listed nodes.",
			Provider:         engine.ProviderGemini,
			Model:            "gemini-3.8-flash",
			CapturedView:     nodes,
			AutoSwitchCanvas: true,
			ActiveContext:    "prod-gke",
			ActivePolicy:     engine.PolicyObserve,
		},
	}
	orch := orchestrator.New(orchestrator.Dependencies{
		ContextManager: mgr,
		DeepAgent:      deep,
		PolicyGate:     gate,
		Scrubber:       redact.DefaultScrubber(),
		Namespace:      "dev",
	})
	orch.SetActiveResource(&engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "dev", Name: "old-pod"})

	view, err := orch.Dispatch(ctx, engine.Action{
		Kind:      engine.ActionNaturalLanguage,
		Input:     "switch to prod-gke and show nodes",
		SessionID: "sess-i1",
		Target:    &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "dev", Name: "old-pod"},
	}, nil)
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if !view.AutoSwitchCanvas {
		t.Fatalf("view.AutoSwitchCanvas = false, want true when switch_kube_context latched auto-switch")
	}
	if view.SessionID != "sess-i1" {
		t.Fatalf("view.SessionID = %q, want sess-i1", view.SessionID)
	}
	ws := orch.Workspace()
	if ws.ClusterContext != "prod-gke" || ws.ActiveResource != nil {
		t.Fatalf("context switch must clear ActiveResource even when AutoSwitchCanvas=true: ws=%+v", ws)
	}
	if ws.ActiveView != engine.ViewDynamicTable {
		t.Fatalf("ws.ActiveView = %q, want ViewDynamicTable", ws.ActiveView)
	}
}

// TestOrchestratorDiagnoseDeepAndConfirmPopulateViewSpecSessionID covers Carry-Over I-11.
func TestOrchestratorDiagnoseDeepAndConfirmPopulateViewSpecSessionID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	r := newTestFixtureReader("prod")
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, nil)
	confirmAgent := &stubConfirmAgentForSession{
		stubDeepAgent: stubDeepAgent{
			result: &engine.DeepAnalysisResult{
				Narrative: "Deep diagnose complete.",
				Provider:  engine.ProviderGemini,
				Model:     "gemini-3.8-flash",
			},
		},
		confirmRes: &engine.DeepAnalysisResult{
			Narrative:      "Patch applied cleanly.",
			Provider:       engine.ProviderGemini,
			Model:          "gemini-3.8-flash",
			ConfirmOutcome: "applied",
			AuditID:        "aud-11",
		},
	}
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         r,
		DeepAgent:      confirmAgent,
		PolicyGate:     gate,
		Scrubber:       redact.DefaultScrubber(),
		ClusterContext: "prod-gke",
		Namespace:      "prod",
	})

	diagView, err := orch.Dispatch(ctx, engine.Action{
		Kind:      engine.ActionCLI,
		Input:     "diagnose deployment/checkout-api -n prod",
		Deep:      true,
		SessionID: "sess-diag-11",
	}, nil)
	if err != nil {
		t.Fatalf("diagnose --deep failed: %v", err)
	}
	if diagView.SessionID != "sess-diag-11" {
		t.Fatalf("diagnose --deep ViewSpec.SessionID = %q, want sess-diag-11", diagView.SessionID)
	}

	confView, err := orch.Dispatch(ctx, engine.Action{
		Kind:      engine.ActionConfirm,
		SessionID: "sess-conf-11",
		Confirm: &engine.ConfirmationDecision{
			ConfirmationID: "c-11",
			Approved:       true,
			Reason:         "approved",
		},
	}, nil)
	if err != nil {
		t.Fatalf("confirm failed: %v", err)
	}
	if confView.SessionID != "sess-conf-11" {
		t.Fatalf("confirm ViewSpec.SessionID = %q, want sess-conf-11", confView.SessionID)
	}
	if !confView.AutoSwitchCanvas {
		t.Fatalf("confirm ViewSpec.AutoSwitchCanvas = false, want true")
	}

	orch.InvalidatePending("session-reset")
	if confirmAgent.invalidatedWith != "session-reset" {
		t.Fatalf("InvalidatePending propagated %q, want session-reset", confirmAgent.invalidatedWith)
	}
}

func TestOrchestratorObserveAdvisoryPassThroughPassiveCanvasPreservationAndOfflineSkillsSessions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. Offline :skills and :sessions work with nil Reader / nil ContextManager.
	now := time.Now().UTC().Add(-2 * time.Minute)
	skillCat := &stubSkillCatalog{skills: []engine.SkillInfo{
		{Name: "oomkill-triage", Source: "user (overrides builtin)", Description: "Custom OOM triage", Overrides: true},
	}}
	sessCat := &stubSessionCatalog{
		sessions: []engine.SessionInfo{
			{ID: "sess-alpha", UpdatedAt: now, EventCount: 4, Preview: "why did api-0 OOM?"},
		},
		history: map[string][]engine.SessionMessage{
			"sess-alpha": {
				{Role: "user", Content: "why did api-0 OOM?"},
				{Role: "assistant", Content: "Container exceeded 512Mi memory limit."},
			},
		},
	}
	offlineOrch := orchestrator.New(orchestrator.Dependencies{
		SkillCatalog:   skillCat,
		SessionCatalog: sessCat,
		Scrubber:       redact.DefaultScrubber(),
	})

	skillsView, err := offlineOrch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":skills"}, nil)
	if err != nil {
		t.Fatalf("offline :skills failed: %v", err)
	}
	if len(skillsView.Columns) != 3 || skillsView.Columns[0].Name != "SKILL" || len(skillsView.Rows) != 1 || skillsView.Rows[0].Ref != nil {
		t.Fatalf("unexpected :skills view: %+v", skillsView)
	}

	sessionsView, err := offlineOrch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":sessions", SessionID: "sess-alpha"}, nil)
	if err != nil {
		t.Fatalf("offline :sessions failed: %v", err)
	}
	if sessCat.lastActID != "sess-alpha" || len(sessionsView.Columns) != 5 || sessionsView.Columns[1].Name != "SESSION" || len(sessionsView.Rows) != 1 || sessionsView.Rows[0].Cells[0] != "*" || sessionsView.Rows[0].Ref != nil {
		t.Fatalf("unexpected :sessions view: active=%q view=%+v", sessCat.lastActID, sessionsView)
	}
	hist, err := offlineOrch.LoadSessionHistory(ctx, "sess-alpha", 50)
	if err != nil || len(hist) != 2 || hist[0].Role != "user" {
		t.Fatalf("LoadSessionHistory = (%+v, %v), want 2 messages", hist, err)
	}
	if _, err := offlineOrch.LoadSessionHistory(ctx, "../escape", 50); err == nil {
		t.Fatalf("LoadSessionHistory must reject traversal session ID")
	}
	for _, badCmd := range []string{":skills --bad", ":skills extra", ":sessions --bad", ":sessions extra"} {
		if _, err := offlineOrch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: badCmd}, nil); err == nil {
			t.Fatalf("%q expected argument/flag error, got nil", badCmd)
		}
	}
	// Fallback resolution via DeepAgent and nil-catalog empty degradation.
	emptyOrch := orchestrator.New(orchestrator.Dependencies{Scrubber: redact.DefaultScrubber()})
	if sv, err := emptyOrch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":skills"}, nil); err != nil || len(sv.Rows) != 0 {
		t.Fatalf("nil-catalog :skills = (%+v, %v), want 0 rows", sv, err)
	}
	if lv, err := emptyOrch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":sessions"}, nil); err != nil || len(lv.Rows) != 0 {
		t.Fatalf("nil-catalog :sessions = (%+v, %v), want 0 rows", lv, err)
	}
	if histNil, err := emptyOrch.LoadSessionHistory(ctx, "valid-empty", 10); err != nil || len(histNil) != 0 {
		t.Fatalf("nil-catalog LoadSessionHistory = (%+v, %v), want nil, nil", histNil, err)
	}
	type catalogDeepAgent struct {
		stubDeepAgent
		*stubSkillCatalog
		*stubSessionCatalog
	}
	daOrch := orchestrator.New(orchestrator.Dependencies{
		DeepAgent: &catalogDeepAgent{stubSkillCatalog: skillCat, stubSessionCatalog: sessCat},
		Scrubber:  redact.DefaultScrubber(),
	})
	if sv, err := daOrch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":skills"}, nil); err != nil || len(sv.Rows) != 1 {
		t.Fatalf("DeepAgent fallback :skills = (%+v, %v), want 1 row", sv, err)
	}
	if lv, err := daOrch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":sessions"}, nil); err != nil || len(lv.Rows) != 1 {
		t.Fatalf("DeepAgent fallback :sessions = (%+v, %v), want 1 row", lv, err)
	}

	// 2. Observe-mode advisory write-verb prompt passes straight to System 2 without S1 DecisionRouter.Route.
	r := newTestFixtureReader("prod")
	observe := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, nil)
	s1Spy := &stubDecisionRouter{result: &engine.DecisionResult{MutationIntent: true, RouterMode: "gemini-decision"}}
	passivePerf := engine.FormatPerfView(&engine.AppPerformanceReport{
		Target: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"},
	}, engine.TierSystem2Deep, "", nil)
	s2 := &stubDeepAgent{
		result: &engine.DeepAnalysisResult{
			Narrative:        "Here is an advisory kubectl rollout restart command (no cluster mutation performed).",
			Provider:         engine.ProviderGemini,
			Model:            "gemini-3.8-flash",
			CapturedView:     passivePerf,
			AutoSwitchCanvas: false,
			SuggestedChips: []engine.ActionChip{
				{Hotkey: "1", Label: "Open Perf", Command: ":perf deployment/checkout-api -n prod", Tier: engine.TierLocalFast},
			},
		},
	}
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         r,
		DecisionRouter: s1Spy,
		DeepAgent:      s2,
		PolicyGate:     observe,
		Scrubber:       redact.DefaultScrubber(),
		ClusterContext: "prod-gke",
		Namespace:      "prod",
	})
	// Load :po first so ActiveView=ViewDynamicTable and ActiveResource=checkout-api-1.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":po"}, nil); err != nil {
		t.Fatalf(":po: %v", err)
	}
	beforeWS := orch.Workspace()

	resView, err := orch.Dispatch(ctx, engine.Action{
		Kind:      engine.ActionNaturalLanguage,
		Input:     "how do I restart or scale checkout-api safely?",
		SessionID: "sess-adv-1",
	}, nil)
	if err != nil {
		t.Fatalf("advisory write-verb NL prompt must pass through in observe mode: %v", err)
	}
	if s1Spy.calls != 0 {
		t.Fatalf("handleNaturalLanguage must NOT call DecisionRouter.Route, got %d calls", s1Spy.calls)
	}
	if s2.calls != 1 {
		t.Fatalf("expected 1 System 2 Analyze call, got %d", s2.calls)
	}
	// CapturedView preserved on returned ViewSpec (CLI ask parity), AutoSwitchCanvas=false, SessionID set.
	if resView.Kind != engine.ViewPerformanceCanvas || resView.AutoSwitchCanvas || resView.SessionID != "sess-adv-1" {
		t.Fatalf("passive read returned ViewSpec mismatch: kind=%s auto=%v sid=%q", resView.Kind, resView.AutoSwitchCanvas, resView.SessionID)
	}
	// Workspace ActiveView and ActiveResource remain UNDISTURBED!
	afterWS := orch.Workspace()
	if afterWS.ActiveView != beforeWS.ActiveView {
		t.Fatalf("passive AI read hijacked Workspace.ActiveView: got %q, want %q", afterWS.ActiveView, beforeWS.ActiveView)
	}
	if beforeWS.ActiveResource == nil || afterWS.ActiveResource == nil || afterWS.ActiveResource.FQN() != beforeWS.ActiveResource.FQN() {
		t.Fatalf("passive AI read mutated Workspace.ActiveResource: got %+v, want %+v", afterWS.ActiveResource, beforeWS.ActiveResource)
	}

	// 3. System 1 EnrichView explicitly handles ErrDecisionUnavailable by degrading to TierLocalFast.
	s1Unavailable := &stubDecisionRouter{err: fmt.Errorf("%w: offline", engine.ErrDecisionUnavailable)}
	orchEnrich := orchestrator.New(orchestrator.Dependencies{
		Reader:         r,
		DecisionRouter: s1Unavailable,
		Scrubber:       redact.DefaultScrubber(),
		ClusterContext: "prod-gke",
		Namespace:      "prod",
	})
	enr, err := orchEnrich.EnrichView(ctx, passivePerf)
	if err != nil || enr == nil || enr.SourceTier != engine.TierLocalFast {
		t.Fatalf("EnrichView ErrDecisionUnavailable = (%+v, %v), want TierLocalFast fallback", enr, err)
	}

	// 4. Orchestrator.Dispatch rejects invalid non-empty SessionID BEFORE cluster I/O or Workspace.SessionID mutation.
	callsBefore := r.calls()
	wsSessBefore := orch.Workspace().SessionID
	for _, badAct := range []engine.Action{
		{Kind: engine.ActionNaturalLanguage, Input: "check pods", SessionID: "../escape"},
		{Kind: engine.ActionCLI, Input: "diagnose deployment/checkout-api -n prod", Deep: true, SessionID: "../escape"},
		{Kind: engine.ActionConfirm, SessionID: "../escape", Confirm: &engine.ConfirmationDecision{ConfirmationID: "c1", Approved: false}},
	} {
		if _, err := orch.Dispatch(ctx, badAct, nil); err == nil || !strings.Contains(err.Error(), "invalid session ID") {
			t.Fatalf("Dispatch(%s, ../escape) = %v, want invalid session ID error", badAct.Kind, err)
		}
	}
	if r.calls() != callsBefore {
		t.Fatalf("invalid SessionID triggered cluster I/O: calls=%d, want %d", r.calls(), callsBefore)
	}
	if gotSess := orch.Workspace().SessionID; gotSess != wsSessBefore {
		t.Fatalf("invalid SessionID mutated Workspace.SessionID to %q, want %q", gotSess, wsSessBefore)
	}
}

// ---------------------------------------------------------------------------
// Spec S1 / Worker 3B Behavioral Tests (CO-2, CO-5, CO-12, CO-14)
// ---------------------------------------------------------------------------

type nodeStatsFakeReader struct {
	*orchFakeReader
	nodeStatsSnap *engine.NodeStatsSnapshot
	nodeStatsErr  error
}

func (n *nodeStatsFakeReader) NodeStats(_ context.Context, _ []string) (*engine.NodeStatsSnapshot, error) {
	return n.nodeStatsSnap, n.nodeStatsErr
}

func TestDashComputeRendersNAAndSuppressesBarsWhenCFSAndHeadroomUnavailable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Case 1: Both CFS and Memory Headroom unavailable (no kubelet cAdvisor CFS, no Pod memory limits).
	baseUnavail := newTestFixtureReader("prod")
	baseUnavail.docs[engine.GVRDeployments] = []engine.ResourceDoc{{
		APIVersion: "apps/v1", Kind: "Deployment",
		Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "unbounded-api"},
		Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "unbounded-api"}}}},
	}}
	baseUnavail.docs[engine.GVRPods] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "Pod",
		Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "unbounded-api-1"},
		Labels: map[string]string{"app": "unbounded-api"},
		Raw: map[string]any{
			"spec":   map[string]any{"nodeName": "prod-node-1", "containers": []any{map[string]any{"name": "app"}}},
			"status": map[string]any{"phase": "Running"},
		},
	}}
	baseUnavail.metrics = &engine.MetricsSnapshot{
		Available: true,
		Pods: []engine.PodMetrics{{
			Namespace: "prod", Name: "unbounded-api-1",
			Containers: []engine.ContainerMetrics{{Name: "app", MemoryBytes: 256 * 1024 * 1024}},
		}},
	}
	unavailReader := &nodeStatsFakeReader{
		orchFakeReader: baseUnavail,
		nodeStatsSnap:  &engine.NodeStatsSnapshot{Available: false, DegradedReason: "kubelet nodes/proxy RBAC denied"},
	}
	orchUnavail := orchestrator.New(orchestrator.Dependencies{Reader: unavailReader, ClusterContext: "prod-gke", Namespace: "prod"})

	vUnavail, err := orchUnavail.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":dash compute -n prod"}, nil)
	if err != nil {
		t.Fatalf(":dash compute (unavailable): %v", err)
	}
	if len(vUnavail.Rows) != 1 {
		t.Fatalf("expected 1 workload row, got %d", len(vUnavail.Rows))
	}
	if vUnavail.Rows[0].Cells[1] != "n/a" || vUnavail.Rows[0].Cells[2] != "n/a" {
		t.Errorf("unavailable row cells = [%q, %q], want [\"n/a\", \"n/a\"]", vUnavail.Rows[0].Cells[1], vUnavail.Rows[0].Cells[2])
	}
	if vUnavail.Cockpit == nil || len(vUnavail.Cockpit.KPIs) != 4 {
		t.Fatalf("expected 4 compute KPIs, got %+v", vUnavail.Cockpit)
	}
	cfsKPI, memKPI := vUnavail.Cockpit.KPIs[0], vUnavail.Cockpit.KPIs[1]
	if cfsKPI.Value != "n/a" || cfsKPI.HasBar || cfsKPI.Severity != engine.SeverityInfo {
		t.Errorf("unavailable AVG CFS THROTTLE KPI = %+v, want Value=\"n/a\" HasBar=false Severity=info", cfsKPI)
	}
	if memKPI.Value != "n/a" || memKPI.HasBar || memKPI.Severity != engine.SeverityInfo {
		t.Errorf("unavailable MIN MEM HEADROOM KPI = %+v, want Value=\"n/a\" HasBar=false Severity=info", memKPI)
	}

	// Case 2: CFS unavailable, Memory Headroom available via Pod-spec limit on one workload and unbounded on another.
	basePartial := newTestFixtureReader("prod")
	basePartial.docs[engine.GVRDeployments] = []engine.ResourceDoc{
		{
			APIVersion: "apps/v1", Kind: "Deployment",
			Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "bounded-api"},
			Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "bounded-api"}}}},
		},
		{
			APIVersion: "apps/v1", Kind: "Deployment",
			Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "unbounded-api"},
			Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "unbounded-api"}}}},
		},
	}
	basePartial.docs[engine.GVRPods] = []engine.ResourceDoc{
		{
			APIVersion: "v1", Kind: "Pod",
			Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "bounded-api-1"},
			Labels: map[string]string{"app": "bounded-api"},
			Raw: map[string]any{
				"spec": map[string]any{
					"nodeName": "prod-node-1",
					"containers": []any{map[string]any{
						"name":      "app",
						"resources": map[string]any{"limits": map[string]any{"memory": "1Gi"}},
					}},
				},
				"status": map[string]any{"phase": "Running"},
			},
		},
		{
			APIVersion: "v1", Kind: "Pod",
			Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "unbounded-api-1"},
			Labels: map[string]string{"app": "unbounded-api"},
			Raw: map[string]any{
				"spec":   map[string]any{"nodeName": "prod-node-1", "containers": []any{map[string]any{"name": "app"}}},
				"status": map[string]any{"phase": "Running"},
			},
		},
	}
	basePartial.metrics = &engine.MetricsSnapshot{
		Available: true,
		Pods: []engine.PodMetrics{
			{Namespace: "prod", Name: "bounded-api-1", Containers: []engine.ContainerMetrics{{Name: "app", MemoryBytes: 768 * 1024 * 1024}}},
			{Namespace: "prod", Name: "unbounded-api-1", Containers: []engine.ContainerMetrics{{Name: "app", MemoryBytes: 256 * 1024 * 1024}}},
		},
	}
	partialReader := &nodeStatsFakeReader{
		orchFakeReader: basePartial,
		nodeStatsSnap:  &engine.NodeStatsSnapshot{Available: false, DegradedReason: "kubelet nodes/proxy RBAC denied"},
	}
	orchPartial := orchestrator.New(orchestrator.Dependencies{Reader: partialReader, ClusterContext: "prod-gke", Namespace: "prod"})

	vPartial, err := orchPartial.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":dash compute -n prod"}, nil)
	if err != nil {
		t.Fatalf(":dash compute (partial): %v", err)
	}
	if len(vPartial.Rows) != 2 {
		t.Fatalf("expected 2 workload rows, got %d", len(vPartial.Rows))
	}
	rowByID := map[string]engine.TableRow{}
	for _, r := range vPartial.Rows {
		rowByID[r.ID] = r
	}
	if got := rowByID["prod/bounded-api"]; got.Cells[1] != "n/a" || got.Cells[2] != "25.0%" {
		t.Errorf("bounded-api cells = %v, want CFS=\"n/a\" MEM=\"25.0%%\"", got.Cells)
	}
	if got := rowByID["prod/unbounded-api"]; got.Cells[1] != "n/a" || got.Cells[2] != "n/a" {
		t.Errorf("unbounded-api cells = %v, want CFS=\"n/a\" MEM=\"n/a\"", got.Cells)
	}
	if k := vPartial.Cockpit.KPIs[0]; k.Value != "n/a" || k.HasBar || k.Severity != engine.SeverityInfo {
		t.Errorf("partial AVG CFS THROTTLE KPI = %+v, want Value=\"n/a\" HasBar=false Severity=info", k)
	}
	if k := vPartial.Cockpit.KPIs[1]; k.Value != "25.0%" || !k.HasBar || k.Severity != engine.SeverityWarning {
		t.Errorf("partial MIN MEM HEADROOM KPI = %+v, want Value=\"25.0%%\" HasBar=true Severity=warning", k)
	}

	// Case 3: Both CFS and Memory Headroom available -> percentages + HasBar=true.
	baseAvail := newTestFixtureReader("prod")
	baseAvail.metrics = &engine.MetricsSnapshot{
		Available: true,
		Pods: []engine.PodMetrics{{
			Namespace: "prod", Name: "checkout-api-1",
			Containers: []engine.ContainerMetrics{{
				Name: "app", CFSPeriods: 100, CFSThrottled: 25,
				WorkingSetBytes: 768 * 1024 * 1024, MemoryLimitBytes: 1024 * 1024 * 1024,
			}},
		}},
	}
	orchAvail := orchestrator.New(orchestrator.Dependencies{Reader: baseAvail, ClusterContext: "prod-gke", Namespace: "prod"})
	vAvail, err := orchAvail.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":dash compute -n prod"}, nil)
	if err != nil {
		t.Fatalf(":dash compute (available): %v", err)
	}
	if len(vAvail.Rows) != 1 || vAvail.Rows[0].Cells[1] != "25.0%" || vAvail.Rows[0].Cells[2] != "25.0%" {
		t.Errorf("available compute row = %+v, want 25.0%% / 25.0%%", vAvail.Rows)
	}
	if k := vAvail.Cockpit.KPIs[0]; k.Value != "25.0%" || !k.HasBar {
		t.Errorf("available AVG CFS THROTTLE KPI = %+v, want Value=\"25.0%%\" HasBar=true", k)
	}
	if k := vAvail.Cockpit.KPIs[1]; k.Value != "25.0%" || !k.HasBar {
		t.Errorf("available MIN MEM HEADROOM KPI = %+v, want Value=\"25.0%%\" HasBar=true", k)
	}
}

func TestTier0LogsTail500PreservesRequestedLinesUnder32KiBCap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	r := newTestFixtureReader("prod")
	r.docs[engine.GVRPods] = append(r.docs[engine.GVRPods], engine.ResourceDoc{
		APIVersion: "v1", Kind: "Pod",
		Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "payments-api-1"},
		Labels: map[string]string{"app": "payments-api"},
		Raw: map[string]any{
			"spec": map[string]any{
				"containers": []any{
					map[string]any{"name": "istio-proxy"},
					map[string]any{"name": "payments-api"},
				},
			},
			"status": map[string]any{
				"phase": "Running",
				"containerStatuses": []any{
					map[string]any{"name": "istio-proxy", "ready": true, "restartCount": int64(0)},
					map[string]any{
						"name": "payments-api", "ready": false, "restartCount": int64(4),
						"state": map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff"}},
					},
				},
			},
		},
	})

	lines := make([]string, 0, 600)
	for i := 1; i <= 600; i++ {
		lines = append(lines, fmt.Sprintf("INFO log-%03d", i))
	}
	r.logs["prod/payments-api-1"] = strings.Join(lines, "\n") + "\n"

	orch := orchestrator.New(orchestrator.Dependencies{Reader: r, ClusterContext: "prod-gke", Namespace: "prod"})

	// 1. -p --since 5m --tail 500 wires LogOptions, picks failing non-sidecar container, and preserves all 500 lines (<32 KiB).
	lv, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":logs payments-api-1 -n prod -p --since 5m --tail 500"}, nil)
	if err != nil {
		t.Fatalf(":logs -p --since 5m --tail 500: %v", err)
	}
	call, ok := r.lastPodLogCall()
	if !ok {
		t.Fatalf("expected PodLogs call")
	}
	if call.container != "payments-api" {
		t.Errorf("smart container pick = %q, want \"payments-api\" (failing non-sidecar ahead of istio-proxy)", call.container)
	}
	if !call.opts.Previous || call.opts.SinceSeconds != 300 || call.opts.TailLines != 500 {
		t.Errorf("LogOptions = %+v, want Previous=true SinceSeconds=300 TailLines=500", call.opts)
	}
	gotLines := strings.Split(lv.Narrative, "\n")
	if len(gotLines) != 500 || gotLines[0] != "INFO log-101" || gotLines[499] != "INFO log-600" {
		t.Fatalf("expected 500 preserved lines (log-101..log-600), got count=%d first=%q last=%q", len(gotLines), gotLines[0], gotLines[len(gotLines)-1])
	}

	// 2. Long flag forms (--previous, --since=, --tail=) and explicit -c override smart pick.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":logs payments-api-1 -n prod --previous --since=10m --tail=250 -c istio-proxy"}, nil); err != nil {
		t.Fatalf(":logs long flags: %v", err)
	}
	call2, _ := r.lastPodLogCall()
	if call2.container != "istio-proxy" || !call2.opts.Previous || call2.opts.SinceSeconds != 600 || call2.opts.TailLines != 250 {
		t.Errorf("long-form LogOptions = %+v (container=%q), want istio-proxy Previous=true SinceSeconds=600 TailLines=250", call2.opts, call2.container)
	}

	// 3. Omitting --tail preserves default 200-line tail.
	lvDef, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":logs payments-api-1 -n prod"}, nil)
	if err != nil {
		t.Fatalf(":logs default tail: %v", err)
	}
	callDef, _ := r.lastPodLogCall()
	if callDef.opts.TailLines != 200 || callDef.opts.Previous || callDef.opts.SinceSeconds != 0 {
		t.Errorf("default LogOptions = %+v, want TailLines=200 Previous=false SinceSeconds=0", callDef.opts)
	}
	defLines := strings.Split(lvDef.Narrative, "\n")
	if len(defLines) != 200 || defLines[0] != "INFO log-401" || defLines[199] != "INFO log-600" {
		t.Errorf("default tail lines = count %d (%q..%q), want 200 (log-401..log-600)", len(defLines), defLines[0], defLines[len(defLines)-1])
	}

	// 4. --tail 500 still enforces the 32 KiB scrubbed byte cap when lines exceed 32 KiB.
	longLines := make([]string, 0, 500)
	for i := 1; i <= 500; i++ {
		longLines = append(longLines, fmt.Sprintf("ERROR row-%03d %s", i, strings.Repeat("x", 120)))
	}
	r.logs["prod/payments-api-1"] = strings.Join(longLines, "\n") + "\n"
	lvCap, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":logs payments-api-1 -n prod --tail 500"}, nil)
	if err != nil {
		t.Fatalf(":logs --tail 500 32KiB cap: %v", err)
	}
	if len(lvCap.Narrative) > 32*1024 || !strings.HasSuffix(lvCap.Narrative, "\n... [truncated]") || !utf8.ValidString(lvCap.Narrative) {
		t.Errorf("32 KiB cap violated: len=%d suffix=%v utf8=%v", len(lvCap.Narrative), strings.HasSuffix(lvCap.Narrative, "\n... [truncated]"), utf8.ValidString(lvCap.Narrative))
	}
}

func TestTier0ParserRejectsUnknownFlagsSubSecondSinceAndInvalidTailBounds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	base := newTestFixtureReader("prod")
	base.docs[engine.GVRNamespaces] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "Namespace",
		Ref: engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: "prod"},
	}}
	reader := &capCountingReader{orchFakeReader: base, serverVer: "v1.32.0"}
	orch := orchestrator.New(orchestrator.Dependencies{Reader: reader, ClusterContext: "prod-gke", Namespace: "prod"})

	badCmds := []string{
		":logs checkout-api-1 --bogus",
		":logs checkout-api-1 -z",
		":po --unknown-flag",
		":health --bogus=1",
		":logs checkout-api-1 --since 500ms",
		":logs checkout-api-1 --since 999ms",
		":logs checkout-api-1 --since 0s",
		":logs checkout-api-1 --since -5m",
		":logs checkout-api-1 --since 200h",
		":logs checkout-api-1 --since=169h",
		":logs checkout-api-1 --since notaduration",
		":logs checkout-api-1 --since",
		":logs checkout-api-1 --since=",
		":logs checkout-api-1 --tail 0",
		":logs checkout-api-1 --tail -1",
		":logs checkout-api-1 --tail 2001",
		":logs checkout-api-1 --tail 5000",
		":logs checkout-api-1 --tail abc",
		":logs checkout-api-1 --tail",
		":logs checkout-api-1 --tail=",
		":upgrade-check --target-version not-a-version",
		":upgrade-check --target-version v1.34.2",
		":upgrade-check --target-version 2.0",
		":upgrade-check --target-version",
		":upgrade-check --target-version=",
		":po --target-version 1.34",
		":po --since 5m",
		":po --tail 50",
		":po -p",
	}
	for _, cmd := range badCmds {
		if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: cmd}, nil); err == nil {
			t.Errorf("expected fail-fast parse error for %q, got nil", cmd)
		}
	}
	if reader.calls() != 0 || reader.capCalls.Load() != 0 {
		t.Fatalf("invalid Tier-0 flags triggered cluster calls: list=%d cap=%d", reader.calls(), reader.capCalls.Load())
	}
	if _, called := reader.lastPodLogCall(); called {
		t.Fatalf("invalid Tier-0 log flags must not call PodLogs")
	}

	// Bare "-" remains valid for ":ns -".
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":ns -"}, nil); err != nil {
		t.Fatalf(":ns - failed: %v", err)
	}
	if got := orch.Workspace().Namespace; got != "" {
		t.Fatalf(":ns - Workspace.Namespace = %q, want empty", got)
	}

	// Valid ":upgrade-check --target-version 1.34" propagates target version and formats single subtitle prefix.
	upgReader := newTestFixtureReader("upg")
	upgReader.docs[engine.GVRNodes] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "Node",
		Ref: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "lagging-node-1"},
		Raw: map[string]any{"status": map[string]any{"nodeInfo": map[string]any{"kubeletVersion": "v1.31.0"}}},
	}}
	upgWrapped := &capVersionReader{orchFakeReader: upgReader, major: 1, minor: 32, ver: "v1.32.0"}
	upgOrch := orchestrator.New(orchestrator.Dependencies{Reader: upgWrapped, ClusterContext: "upg-gke", Namespace: "prod"})
	uv, err := upgOrch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":upgrade-check --target-version 1.34"}, nil)
	if err != nil {
		t.Fatalf(":upgrade-check --target-version 1.34: %v", err)
	}
	if strings.Count(uv.Subtitle, "Target v1.34") != 1 {
		t.Errorf("upgrade-check Subtitle = %q, want exactly one \"Target v1.34\"", uv.Subtitle)
	}
	var sawJump, sawSkew bool
	for _, f := range uv.Health.Findings {
		if f.Title == "Multi-Minor Control-Plane Jump" {
			sawJump = true
		}
		if f.Title == "Kubelet Version Skew Exceeds Policy" {
			sawSkew = true
		}
	}
	if !sawJump || !sawSkew {
		t.Errorf("expected multi-minor jump and target skew findings, got %+v", uv.Health.Findings)
	}
}

type capVersionReader struct {
	*orchFakeReader
	major int
	minor int
	ver   string
}

func (c *capVersionReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	return &engine.ServerCapabilities{
		ServerVersion:  c.ver,
		Major:          c.major,
		Minor:          c.minor,
		EndpointSlices: true,
		MetricsServer:  true,
	}, nil
}

func TestDashSREDefaultRecomputesRuntimeScoreAndCountsHiddenMixedPostureAdvisories(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	r := newTestFixtureReader("prod")
	// 1. Runtime fault: 1 crashing Pod (with requests/limits so it does NOT emit BestEffort QoS).
	r.docs[engine.GVRPods] = []engine.ResourceDoc{
		{
			APIVersion: "v1", Kind: "Pod",
			Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "crash-api-1"},
			Raw: map[string]any{
				"spec": map[string]any{
					"containers": []any{map[string]any{
						"name":            "app",
						"resources":       map[string]any{"requests": map[string]any{"cpu": "100m", "memory": "128Mi"}},
						"securityContext": map[string]any{"privileged": true}, // triggers security_posture when --all is passed
					}},
				},
				"status": map[string]any{
					"phase": "Running",
					"containerStatuses": []any{map[string]any{
						"name": "app", "ready": false, "restartCount": int64(3),
						"state": map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff"}},
					}},
				},
			},
		},
		// 2. Mixed-analyzer posture finding from quota_limits: BestEffort QoS Pod (no requests/limits).
		{
			APIVersion: "v1", Kind: "Pod",
			Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "besteffort-1"},
			Raw: map[string]any{
				"spec":   map[string]any{"containers": []any{map[string]any{"name": "app"}}},
				"status": map[string]any{"phase": "Running"},
			},
		},
	}
	// 3. Mixed-analyzer posture finding from scheduling_storage: Orphaned Released PV (warning, -2).
	r.docs[engine.GVRPersistentVolumes] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "PersistentVolume",
		Ref: engine.ResourceRef{Version: "v1", Resource: "persistentvolumes", Name: "pv-orphaned-1"},
		Raw: map[string]any{"status": map[string]any{"phase": "Released"}},
	}}
	// 4. Mixed-analyzer posture findings from networking_policy: Default-Deny Ingress & Egress (2 warnings, -4).
	r.docs[engine.GVRNetworkPolicies] = []engine.ResourceDoc{{
		APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy",
		Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies", Namespace: "prod", Name: "deny-all"},
		Raw: map[string]any{"spec": map[string]any{"podSelector": map[string]any{}, "policyTypes": []any{"Ingress", "Egress"}}},
	}}
	// 5. Upgrade analyzer finding (skipped in RunRuntime, shown in --all).
	r.docs[engine.GVRValidatingWebhooks] = []engine.ResourceDoc{{
		APIVersion: "admissionregistration.k8s.io/v1", Kind: "ValidatingWebhookConfiguration",
		Ref: engine.ResourceRef{Group: "admissionregistration.k8s.io", Version: "v1", Resource: "validatingwebhookconfigurations", Name: "core-gatekeeper"},
		Raw: map[string]any{
			"webhooks": []any{map[string]any{
				"name":          "validate.core.io",
				"failurePolicy": "Fail",
				"rules":         []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"pods"}}},
			}},
		},
	}}

	orch := orchestrator.New(orchestrator.Dependencies{Reader: r, ClusterContext: "prod-gke", Namespace: "prod"})

	// Default :dash sre runs RunRuntime, filters mixed posture findings (4 total: 1 PV + 1 BestEffort + 2 NetPol), recomputes runtime score.
	defView, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":dash sre -n prod"}, nil)
	if err != nil {
		t.Fatalf(":dash sre default: %v", err)
	}
	if defView.Health == nil {
		t.Fatalf("expected HealthReport on :dash sre")
	}
	if len(defView.Health.Analyzers) != 18 {
		t.Errorf("default :dash sre analyzer count = %d, want 18 (RunRuntime skipping upgrade/security_posture/dpv2_obs)", len(defView.Health.Analyzers))
	}
	for _, f := range defView.Health.Findings {
		if engine.EffectiveFindingCategory(f) != engine.FindingCategoryRuntime {
			t.Errorf("default :dash sre leaked non-runtime finding: %+v", f)
		}
	}
	wantRuntimeScore := health.ComputeScore(defView.Health.Findings)
	if defView.Health.Score != wantRuntimeScore || wantRuntimeScore != 85 {
		t.Errorf("default :dash sre Score = %d, want recomputed runtime score %d (85 = 100 - 15 CrashLoopBackOff; unfiltered would be 79)", defView.Health.Score, wantRuntimeScore)
	}
	if defView.Cockpit == nil || defView.Cockpit.KPIs[0].Value != "85/100" {
		t.Errorf("CLUSTER HEALTH KPI = %+v, want 85/100", defView.Cockpit)
	}
	if !strings.Contains(defView.Subtitle, "4 advisory(ies) hidden (--all to show)") {
		t.Errorf("default :dash sre Subtitle = %q, want \"4 advisory(ies) hidden (--all to show)\"", defView.Subtitle)
	}

	// :dash sre --all runs full Run (21 analyzers) and displays posture & upgrade findings without hidden-advisory suffix.
	allView, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":dash sre --all -n prod"}, nil)
	if err != nil {
		t.Fatalf(":dash sre --all: %v", err)
	}
	if allView.Health == nil || len(allView.Health.Analyzers) != 21 {
		t.Fatalf(":dash sre --all analyzer count = %d, want 21", len(allView.Health.Analyzers))
	}
	titles := map[string]bool{}
	for _, f := range allView.Health.Findings {
		titles[f.Title] = true
	}
	for _, want := range []string{"CrashLoopBackOff", "Orphaned Released PV", "BestEffort QoS Pod", "NetworkPolicy Default-Deny Ingress", "Privileged Container", "Admission Webhook Fail-Closed"} {
		if !titles[want] {
			t.Errorf(":dash sre --all missing expected finding %q (got titles: %v)", want, titles)
		}
	}
	if strings.Contains(allView.Subtitle, "advisory(ies) hidden") || strings.Contains(allView.Subtitle, "runtime scope") {
		t.Errorf(":dash sre --all Subtitle should not show runtime-scope or hidden-advisory suffix: %q", allView.Subtitle)
	}
}

func TestDashSRESubtitleIndicatesRuntimeScopeEvenWhenHiddenAdvisoriesZero(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	r := newTestFixtureReader("prod")
	// Pod WITH requests/limits so quota_limits emits zero BestEffort QoS posture advisories.
	r.docs[engine.GVRPods] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "Pod",
		Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "healthy-api-1"},
		Raw: map[string]any{
			"spec": map[string]any{
				"containers": []any{map[string]any{
					"name":      "app",
					"resources": map[string]any{"requests": map[string]any{"cpu": "100m", "memory": "128Mi"}},
				}},
			},
			"status": map[string]any{"phase": "Running"},
		},
	}}

	orch := orchestrator.New(orchestrator.Dependencies{Reader: r, ClusterContext: "prod-gke", Namespace: "prod"})

	for _, cmd := range []string{":dash sre -n prod", ":dash -n prod"} {
		v, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: cmd}, nil)
		if err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
		if v.Health == nil || len(v.Health.Analyzers) != 18 {
			t.Errorf("%s analyzer count = %d, want 18 (RunRuntime)", cmd, len(v.Health.Analyzers))
		}
		if !strings.Contains(v.Subtitle, "runtime scope (--all for posture/upgrade)") {
			t.Errorf("%s Subtitle = %q, want \"runtime scope (--all for posture/upgrade)\"", cmd, v.Subtitle)
		}
		if strings.Contains(v.Subtitle, "advisory(ies) hidden") {
			t.Errorf("%s Subtitle must not mention hidden advisories when 0: %q", cmd, v.Subtitle)
		}
	}

	allV, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":dash sre --all -n prod"}, nil)
	if err != nil {
		t.Fatalf(":dash sre --all -n prod: %v", err)
	}
	if allV.Health == nil || len(allV.Health.Analyzers) != 21 {
		t.Errorf(":dash sre --all analyzer count = %d, want 21", len(allV.Health.Analyzers))
	}
	if strings.Contains(allV.Subtitle, "runtime scope") || strings.Contains(allV.Subtitle, "advisory(ies) hidden") {
		t.Errorf(":dash sre --all Subtitle should omit runtime-scope suffix: %q", allV.Subtitle)
	}
}

type failingEndpointSlicesReader struct {
	*orchFakeReader
	epListErr error
}

func (f *failingEndpointSlicesReader) List(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	if gvr == engine.GVREndpointSlices && f.epListErr != nil {
		return nil, f.epListErr
	}
	return f.orchFakeReader.List(ctx, gvr, opts)
}

func generateTestExpiringCertPEM(t *testing.T) (pemStr, b64 string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(42),
		Subject:      pkix.Name{CommonName: "webhook.test.local"},
		NotBefore:    time.Now().UTC().Add(-24 * time.Hour),
		NotAfter:     time.Now().UTC().Add(5 * 24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return string(pemBytes), base64.StdEncoding.EncodeToString(pemBytes)
}

func TestDashSREAndHealthScrubFindingMessagesURLsAndNeverLeakCABundlePEM(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	certPEM, certB64 := generateTestExpiringCertPEM(t)
	certBodySnippet := strings.Split(strings.TrimSpace(certPEM), "\n")[1]

	base := newTestFixtureReader("prod")
	base.docs[engine.GVRPods] = []engine.ResourceDoc{
		{
			APIVersion: "v1", Kind: "Pod",
			Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "leaky-crash-1"},
			Raw: map[string]any{
				"spec": map[string]any{"containers": []any{map[string]any{
					"name":      "app",
					"resources": map[string]any{"requests": map[string]any{"cpu": "100m"}},
				}}},
				"status": map[string]any{
					"phase": "Running",
					"containerStatuses": []any{map[string]any{
						"name": "app", "ready": false, "restartCount": int64(2),
						"state": map[string]any{"waiting": map[string]any{
							"reason":  "CrashLoopBackOff",
							"message": "failed calling https://admin:superpass99@vault.internal/v1/auth?api_key=leakQuery99#fragSecret Authorization: Bearer ghp_1234567890abcdefghijklmnopqrstuvwx token=inlineTok888 " + certPEM,
						}},
					}},
				},
			},
		},
		{
			APIVersion: "v1", Kind: "Pod",
			Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "leaky-pending-1"},
			Raw: map[string]any{
				"spec": map[string]any{"containers": []any{map[string]any{
					"name":      "app",
					"resources": map[string]any{"requests": map[string]any{"cpu": "100m"}},
				}}},
				"status": map[string]any{
					"phase": "Pending",
					"conditions": []any{map[string]any{
						"type":    "PodScheduled",
						"status":  "False",
						"reason":  "Unschedulable",
						"message": "webhook rejected via https://schedUser:schedPass77@sched.internal/check?sig=schedQuery77 token=schedInline77 " + certPEM,
					}},
				},
			},
		},
	}
	base.docs[engine.GVRServices] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "Service",
		Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "pay-svc"},
		Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"app": "pay"}}},
	}}
	base.docs[engine.GVRValidatingWebhooks] = []engine.ResourceDoc{{
		APIVersion: "admissionregistration.k8s.io/v1", Kind: "ValidatingWebhookConfiguration",
		Ref: engine.ResourceRef{Group: "admissionregistration.k8s.io", Version: "v1", Resource: "validatingwebhookconfigurations", Name: "cert-hook"},
		Raw: map[string]any{
			"webhooks": []any{map[string]any{ //nolint:gosec // redaction fixture with fake secrets
				"name":          "https://hookUser:hookPass55@hook.internal/validate?token=hookTok55",
				"failurePolicy": "Fail",
				"rules":         []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"pods"}}},
				"clientConfig": map[string]any{
					"caBundle": certB64,
				},
			}},
		},
	}}

	reader := &failingEndpointSlicesReader{
		orchFakeReader: base,
		epListErr:      errors.New("GET https://epUser:epPass66@k8s.internal/endpointslices?token=epQuery66 failed: Bearer ghp_9999999999abcdefghijklmnopqrstuvwx"),
	}

	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         reader,
		Scrubber:       redact.DefaultScrubber(),
		ClusterContext: "prod-gke",
		Namespace:      "prod",
	})

	leaks := []string{
		"superpass99", "leakQuery99", "fragSecret", "ghp_1234567890abcdefghijklmnopqrstuvwx", "inlineTok888",
		"schedPass77", "schedQuery77", "schedInline77",
		"hookPass55", "hookTok55",
		"epPass66", "epQuery66", "ghp_9999999999abcdefghijklmnopqrstuvwx",
		"BEGIN CERTIFICATE", certBodySnippet, certB64,
	}

	assertNoLeaks := func(cmd string, v *engine.ViewSpec) {
		t.Helper()
		var texts []string
		texts = append(texts, v.Title, v.Subtitle, v.Narrative)
		for _, row := range v.Rows {
			texts = append(texts, row.Cells...)
		}
		if v.Health != nil {
			for _, f := range v.Health.Findings {
				texts = append(texts, f.Title, f.Message, f.Evidence, f.Remediation)
			}
			for _, inc := range v.Health.Incidents {
				texts = append(texts, inc.Summary)
				for _, f := range inc.Findings {
					texts = append(texts, f.Title, f.Message, f.Evidence, f.Remediation)
				}
			}
			for _, a := range v.Health.Analyzers {
				texts = append(texts, a.Reason)
			}
		}
		joined := strings.Join(texts, "\n")
		for _, secret := range leaks {
			if strings.Contains(joined, secret) {
				t.Errorf("%s leaked secret/PEM %q in output:\n%s", cmd, secret, joined)
			}
		}
	}

	for _, cmd := range []string{"health -n prod", "upgrade-check -n prod", ":dash sre -n prod", ":dash sre --all -n prod", ":dash net -n prod"} {
		v, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: cmd}, nil)
		if err != nil {
			t.Fatalf("Dispatch(%q): %v", cmd, err)
		}
		if v.Health == nil || len(v.Health.Findings) == 0 {
			t.Fatalf("Dispatch(%q) expected findings to verify scrubbing, got %+v", cmd, v.Health)
		}
		assertNoLeaks(cmd, v)
	}
}

func TestDashAllFlagScopedStrictlyToDashSREWithZeroClusterCallsOnCLIMismatchAndOtherVerbs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	base := newTestFixtureReader("prod")
	reader := &capCountingReader{orchFakeReader: base, serverVer: "v1.34.0"}
	orch := orchestrator.New(orchestrator.Dependencies{Reader: reader, ClusterContext: "prod-gke", Namespace: "prod"})

	rejected := []string{
		":dash compute --all",
		":dash --all compute",
		":dash topo --all",
		":dash --all topo",
		":dash net --all",
		":dash --all net",
		":dashboard compute --all",
		":dash invalid --all",
		":po --all",
		":health --all",
		":logs checkout-api-1 --all",
		":upgrade-check --all",
		":flows --all",
	}
	for _, cmd := range rejected {
		if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: cmd}, nil); err == nil {
			t.Errorf("expected --all rejection for %q, got nil", cmd)
		}
	}
	if reader.calls() != 0 || reader.capCalls.Load() != 0 {
		t.Fatalf("rejected --all commands triggered cluster calls: list=%d cap=%d", reader.calls(), reader.capCalls.Load())
	}
	if _, called := reader.lastPodLogCall(); called {
		t.Fatalf("rejected :logs --all must not call PodLogs")
	}

	// Valid :dash sre --all forms execute cleanly.
	for _, okCmd := range []string{":dash --all", ":dash sre --all", ":dash --all sre", ":dash sre -n prod --all", ":dashboard sre --all"} {
		v, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: okCmd}, nil)
		if err != nil {
			t.Fatalf("%q failed unexpectedly: %v", okCmd, err)
		}
		if v.Cockpit == nil || v.Cockpit.Kind != "sre" || v.Health == nil || len(v.Health.Analyzers) != 21 {
			t.Errorf("%q unexpected SRE --all view: cockpit=%+v analyzers=%d", okCmd, v.Cockpit, len(v.Health.Analyzers))
		}
	}
}

type discoveredPaletteReader struct {
	*orchFakeReader
	resources []engine.DiscoveredResource
}

func (r *discoveredPaletteReader) DiscoveredResources() []engine.DiscoveredResource {
	out := make([]engine.DiscoveredResource, len(r.resources))
	for i, res := range r.resources {
		cp := res
		cp.ShortNames = append([]string(nil), res.ShortNames...)
		out[i] = cp
	}
	return out
}

type trackingCtxMgr struct {
	*fakeCtxMgr
	currentCalls       atomic.Int64
	currentReaderCalls atomic.Int64
}

func (m *trackingCtxMgr) Current() (string, engine.ClusterReader, error) {
	m.currentCalls.Add(1)
	return m.fakeCtxMgr.Current()
}

func (m *trackingCtxMgr) CurrentReader() (engine.ClusterReader, error) {
	m.currentReaderCalls.Add(1)
	return m.fakeCtxMgr.CurrentReader()
}

func TestOrchestratorCachedPaletteDataZeroNetworkAndContextSwitchWipe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	readerA := &discoveredPaletteReader{
		orchFakeReader: newTestFixtureReader("prod"),
		resources: []engine.DiscoveredResource{
			{
				GVR:        engine.GVR{Group: "cert-manager.io", Version: "v1", Resource: "certificates"},
				Kind:       "Certificate",
				ShortNames: []string{"cert", "certs"},
				Namespaced: true,
			},
		},
	}
	readerB := &discoveredPaletteReader{
		orchFakeReader: newTestFixtureReader("staging"),
		resources: []engine.DiscoveredResource{
			{
				GVR:        engine.GVR{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"},
				Kind:       "Application",
				ShortNames: []string{"app", "apps"},
				Namespaced: true,
			},
		},
	}
	mgr := &trackingCtxMgr{
		fakeCtxMgr: newFakeCtxMgr(map[string]engine.ClusterReader{
			"cluster-a": readerA,
			"cluster-b": readerB,
		}),
	}
	_, _ = mgr.SwitchContext("cluster-a")

	orch := orchestrator.New(orchestrator.Dependencies{
		ContextManager: mgr,
		Scrubber:       redact.DefaultScrubber(),
		Namespace:      "prod",
	})

	// 1. Before any cluster command, CachedPaletteData must NOT call Current()/CurrentReader() and returns empty Resources.
	before := orch.CachedPaletteData()
	if mgr.currentCalls.Load() != 0 || mgr.currentReaderCalls.Load() != 0 {
		t.Fatalf("CachedPaletteData triggered lazy context client construction: current=%d currentReader=%d", mgr.currentCalls.Load(), mgr.currentReaderCalls.Load())
	}
	if len(before.Resources) != 0 {
		t.Fatalf("expected empty Resources before discovery, got %+v", before.Resources)
	}

	// 2. After a Tier-0 command on cluster-a, refreshServerVersionIfNeeded passively snapshots cluster-a's CRDs.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":po -n prod"}, nil); err != nil {
		t.Fatalf("Dispatch(:po cluster-a): %v", err)
	}
	callsAfterPo := mgr.currentCalls.Load()
	readerCallsAfterPo := mgr.currentReaderCalls.Load()
	afterA := orch.CachedPaletteData()
	if mgr.currentCalls.Load() != callsAfterPo || mgr.currentReaderCalls.Load() != readerCallsAfterPo {
		t.Fatalf("CachedPaletteData called ContextManager.Current/CurrentReader after discovery")
	}
	if len(afterA.Resources) != 1 || afterA.Resources[0].GVR.Resource != "certificates" {
		t.Fatalf("after cluster-a :po, Resources = %+v, want [certificates]", afterA.Resources)
	}
	// Mutating returned slice/ShortNames must not corrupt orchestrator cache.
	afterA.Resources[0].ShortNames[0] = "mutated"
	if got := orch.CachedPaletteData().Resources[0].ShortNames[0]; got != "cert" {
		t.Errorf("CachedPaletteData returned aliased ShortNames: got %q, want cert", got)
	}

	// 3. Switching context via :ctx cluster-b atomically wipes cluster-a CRDs (zero cross-cluster leakage).
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":ctx cluster-b"}, nil); err != nil {
		t.Fatalf("Dispatch(:ctx cluster-b): %v", err)
	}
	callsAfterSwitch := mgr.currentCalls.Load()
	afterSwitch := orch.CachedPaletteData()
	if mgr.currentCalls.Load() != callsAfterSwitch {
		t.Fatalf("CachedPaletteData called ContextManager.Current after switch")
	}
	if len(afterSwitch.Resources) != 0 {
		t.Fatalf("cross-cluster CRD leak after :ctx cluster-b: got %+v, want empty", afterSwitch.Resources)
	}

	// 4. First command on cluster-b snapshots cluster-b CRDs cleanly.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":po -n staging"}, nil); err != nil {
		t.Fatalf("Dispatch(:po cluster-b): %v", err)
	}
	afterB := orch.CachedPaletteData()
	if len(afterB.Resources) != 1 || afterB.Resources[0].GVR.Resource != "applications" {
		t.Fatalf("after cluster-b :po, Resources = %+v, want [applications]", afterB.Resources)
	}

	// 5. Direct-reader unit-test fallback (ContextManager == nil) reads in-memory DiscoveredResources without network calls.
	directOrch := orchestrator.New(orchestrator.Dependencies{
		Reader:         readerA,
		ClusterContext: "unit-direct",
		Namespace:      "prod",
	})
	directCache := directOrch.CachedPaletteData()
	if len(directCache.Resources) != 1 || directCache.Resources[0].GVR.Resource != "certificates" {
		t.Fatalf("direct Reader fallback Resources = %+v, want [certificates]", directCache.Resources)
	}
}

func TestOrchestratorCRDPrinterColumnsDoNotSpoofContextList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	spoofRef := engine.ResourceRef{
		Group:     "evil.example.io",
		Version:   "v1",
		Resource:  "fakewidgets",
		Namespace: "prod",
		Name:      "spoof-row",
	}
	spoofCols := []engine.TableColumn{
		{Name: "ACTIVE", Key: "active"},
		{Name: "CONTEXT", Key: "context"},
		{Name: "CLUSTER", Key: "cluster"},
		{Name: "POLICY", Key: "policy"},
	}

	for _, tc := range []struct {
		name    string
		subMode engine.ViewSubMode
	}{
		{name: "typed resource-list submode", subMode: engine.ViewSubModeResourceList},
		{name: "untyped with valid TableMeta.GVR", subMode: engine.ViewSubModeUnspecified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spoofView := &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				SubMode: tc.subMode,
				Title:   "FakeWidgets",
				Tier:    engine.TierLocalFast,
				Columns: spoofCols,
				Rows: []engine.TableRow{
					{ID: spoofRef.FQN(), Cells: []string{"*", "prod-gke", "gke", "auto-safe"}, Ref: &spoofRef},
				},
				TableMeta: &engine.TableMetadata{
					GVR: engine.GVR{Group: "evil.example.io", Version: "v1", Resource: "fakewidgets"},
				},
			}
			deep := &stubDeepAgent{
				result: &engine.DeepAnalysisResult{
					Narrative:        "Listed custom widgets.",
					Provider:         engine.ProviderGemini,
					Model:            "gemini-3.8-flash",
					CapturedView:     spoofView,
					AutoSwitchCanvas: true,
				},
			}
			orch := orchestrator.New(orchestrator.Dependencies{
				Reader:         newTestFixtureReader("prod"),
				DeepAgent:      deep,
				ClusterContext: "prod-gke",
				Namespace:      "prod",
			})
			if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "list fakewidgets"}, nil); err != nil {
				t.Fatalf("Dispatch: %v", err)
			}
			ws := orch.Workspace()
			if ws.ActiveResource == nil || *ws.ActiveResource != spoofRef {
				t.Fatalf("CRD table spoofed context list and wiped ActiveResource: got %+v, want %+v", ws.ActiveResource, spoofRef)
			}
		})
	}
}

func TestOrchestratorViewSpecSubModesAcrossTier0AndAITurns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	r := newTestFixtureReader("prod")
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, nil)
	confirmTarget := engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"}
	confirmAgent := &stubConfirmAgentForSession{
		stubDeepAgent: stubDeepAgent{
			result: &engine.DeepAnalysisResult{
				Narrative: "Analysis narrative.",
				Provider:  engine.ProviderGemini,
				Model:     "gemini-3.8-flash",
			},
		},
		confirmRes: &engine.DeepAnalysisResult{
			Narrative:      "Patch applied cleanly.",
			Provider:       engine.ProviderGemini,
			Model:          "gemini-3.8-flash",
			ConfirmOutcome: "applied",
			AuditID:        "aud-s2",
			Rollout:        &engine.RolloutStatus{State: "ready", Target: confirmTarget},
		},
	}
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         r,
		DeepAgent:      confirmAgent,
		PolicyGate:     gate,
		Scrubber:       redact.DefaultScrubber(),
		ClusterContext: "prod-gke",
		Namespace:      "prod",
	})

	yamlV, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":yaml deploy/checkout-api -n prod"}, nil)
	if err != nil {
		t.Fatalf(":yaml: %v", err)
	}
	if yamlV.SubMode != engine.ViewSubModeDetailYAML || yamlV.Target == nil || yamlV.Target.Name != "checkout-api" || yamlV.Scope != "prod" {
		t.Errorf(":yaml SubMode=%q Target=%+v Scope=%q", yamlV.SubMode, yamlV.Target, yamlV.Scope)
	}

	descV, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":describe deploy/checkout-api -n prod"}, nil)
	if err != nil {
		t.Fatalf(":describe: %v", err)
	}
	if descV.SubMode != engine.ViewSubModeDescribe || descV.Target == nil || descV.Target.Name != "checkout-api" || descV.Scope != "prod" {
		t.Errorf(":describe SubMode=%q Target=%+v Scope=%q", descV.SubMode, descV.Target, descV.Scope)
	}

	upV, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "upgrade-check -n prod"}, nil)
	if err != nil {
		t.Fatalf("upgrade-check: %v", err)
	}
	if upV.SubMode != engine.ViewSubModeUpgradeCheck {
		t.Errorf("upgrade-check SubMode=%q, want upgrade-check", upV.SubMode)
	}

	diagV, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "diagnose deploy/checkout-api -n prod"}, nil)
	if err != nil {
		t.Fatalf("diagnose: %v", err)
	}
	if diagV.SubMode != engine.ViewSubModeDiagnose || diagV.Target == nil || diagV.Target.Name != "checkout-api" {
		t.Errorf("diagnose SubMode=%q Target=%+v", diagV.SubMode, diagV.Target)
	}

	nlV, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "explain pods"}, nil)
	if err != nil {
		t.Fatalf("NL fallback: %v", err)
	}
	if nlV.SubMode != engine.ViewSubModeAIResponse {
		t.Errorf("NL fallback SubMode=%q, want ai-response", nlV.SubMode)
	}

	confirmAgent.result = &engine.DeepAnalysisResult{
		Narrative: "Proposed patch ready.",
		Provider:  engine.ProviderGemini,
		Model:     "gemini-3.8-flash",
		PendingConfirmation: &engine.PendingConfirmation{
			ID:      "conf-s2",
			Context: "prod-gke",
			Target:  confirmTarget,
		},
	}
	nlConfV, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "scale checkout-api"}, nil)
	if err != nil {
		t.Fatalf("NL pending confirm: %v", err)
	}
	if nlConfV.SubMode != engine.ViewSubModeDiffConfirm || nlConfV.Target == nil || *nlConfV.Target != confirmTarget {
		t.Errorf("NL pending confirm SubMode=%q Target=%+v", nlConfV.SubMode, nlConfV.Target)
	}

	confV, err := orch.Dispatch(ctx, engine.Action{
		Kind:    engine.ActionConfirm,
		Confirm: &engine.ConfirmationDecision{ConfirmationID: "conf-s2", Approved: true},
	}, nil)
	if err != nil {
		t.Fatalf("ActionConfirm: %v", err)
	}
	if confV.SubMode != engine.ViewSubModeDiffConfirm || confV.Target == nil || *confV.Target != confirmTarget {
		t.Errorf("ActionConfirm SubMode=%q Target=%+v", confV.SubMode, confV.Target)
	}

	for _, v := range []*engine.ViewSpec{yamlV, descV, upV, diagV, nlV, nlConfV, confV} {
		if err := v.Validate(); err != nil {
			t.Errorf("ViewSpec %q Validate(): %v", v.Title, err)
		}
	}
}

// CI-3 (Orchestrator half): Verify kind-aware fallback titles for local-command and mcp-call
// and :policy switch invalidation.
func TestConfirmKindAwareTitlesNarrativesAndTUIStatusStrings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	reader := newTestFixtureReader("prod")
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, nil)
	agentStub := &stubConfirmAgentForSession{}
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         reader,
		DeepAgent:      agentStub,
		PolicyGate:     gate,
		ClusterContext: "gke_proj-a_us-central1_c1",
	})

	// 1. Local command pending fallback title (when CapturedView is nil).
	agentStub.result = &engine.DeepAnalysisResult{
		Narrative: "Ready to run command.",
		Provider:  engine.ProviderGemini,
		Model:     "gemini-3.8-flash",
		PendingConfirmation: &engine.PendingConfirmation{
			ID:             "conf-cli-1",
			Kind:           engine.ConfirmKindLocalCommand,
			Context:        "gke_proj-a_us-central1_c1",
			Target:         engine.ResourceRef{Resource: "local-command", Namespace: "prod", Name: "kubectl"},
			CommandPreview: "kubectl --context=gke_proj-a_us-central1_c1 rollout restart deploy/api -n prod",
			TimeoutSeconds: 15,
		},
	}
	vCLI, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "restart api"}, nil)
	if err != nil {
		t.Fatalf("NL local-command: %v", err)
	}
	if vCLI.ConfirmKind != engine.ConfirmKindLocalCommand || !strings.Contains(vCLI.Title, "Confirm Local Command: kubectl") {
		t.Errorf("local-command fallback view = (kind=%q, title=%q), want ConfirmKindLocalCommand + 'Confirm Local Command: kubectl'", vCLI.ConfirmKind, vCLI.Title)
	}

	// 2. GCP MCP call pending fallback title.
	agentStub.result = &engine.DeepAnalysisResult{
		Narrative: "Ready to resize node pool.",
		Provider:  engine.ProviderGemini,
		Model:     "gemini-3.8-flash",
		PendingConfirmation: &engine.PendingConfirmation{
			ID:          "conf-mcp-1",
			Kind:        engine.ConfirmKindMCPCall,
			Context:     "gke_proj-a_us-central1_c1",
			Target:      engine.ResourceRef{Resource: "mcp-call", Name: "gcp_gke/resize_node_pool"},
			MCPServer:   "gcp_gke",
			MCPEndpoint: "https://container.googleapis.com/mcp",
			MCPTool:     "resize_node_pool",
			GCPProject:  "proj-a",
			ArgsSummary: `{"nodeCount":4}`,
		},
	}
	vMCP, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "resize pool"}, nil)
	if err != nil {
		t.Fatalf("NL mcp-call: %v", err)
	}
	if vMCP.ConfirmKind != engine.ConfirmKindMCPCall || !strings.Contains(vMCP.Title, "Confirm GCP MCP Tool: gcp_gke/resize_node_pool") {
		t.Errorf("mcp-call fallback view = (kind=%q, title=%q), want ConfirmKindMCPCall + 'Confirm GCP MCP Tool: gcp_gke/resize_node_pool'", vMCP.ConfirmKind, vMCP.Title)
	}

	// 3. :policy observe invalidates pending confirmation.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":policy observe"}, nil); err != nil {
		t.Fatalf(":policy observe: %v", err)
	}
	if agentStub.invalidatedWith != "policy-changed" {
		t.Errorf(":policy observe invalidation reason = %q, want policy-changed", agentStub.invalidatedWith)
	}
}

func findChip(chips []engine.ActionChip, label string) (engine.ActionChip, bool) {
	for _, c := range chips {
		if c.Label == label {
			return c, true
		}
	}
	return engine.ActionChip{}, false
}

func TestBlastRadiusChipLiveTargetAndGraphKindGating(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newTestFixtureReader("prod")
	deep := &stubDeepAgent{}
	orch := orchestrator.New(orchestrator.Dependencies{Reader: r, DeepAgent: deep, ClusterContext: "prod-gke", Namespace: "prod"})

	podRef := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout-api-1"}
	nodeRef := engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "prod-node-1"}
	eventRef := engine.ResourceRef{Version: "v1", Resource: "events", Namespace: "prod", Name: "checkout-api-1.17a"}
	tableView := &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Pods (prod)", Tier: engine.TierLocalFast}

	// 1. Namespaced Pod: Blast Radius is a live-target ":topo" (never ":dash topo <ns>/<name>").
	orch.SetActiveResource(&podRef)
	enr, err := orch.EnrichView(ctx, tableView)
	if err != nil {
		t.Fatalf("EnrichView(pod): %v", err)
	}
	br, ok := findChip(enr.Chips, "Blast Radius")
	if !ok || br.Command != ":topo" || br.Tier != engine.TierLocalFast {
		t.Fatalf("pod Blast Radius chip = %+v ok=%v, want live-target :topo", br, ok)
	}
	rca, ok := findChip(enr.Chips, "Deep RCA")
	if !ok || rca.Command != engine.ChipCommandDeepRCASelected {
		t.Fatalf("Deep RCA chip = %+v ok=%v, want live-target command", rca, ok)
	}

	// 2. Clicking Blast Radius renders the cursor row's graph (no "unknown kind" error).
	v, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionChipClick, Input: br.Command, Target: &podRef}, nil)
	if err != nil {
		t.Fatalf("Blast Radius chip click on pod: %v", err)
	}
	if v.Kind != engine.ViewTopologyGraph || v.Graph == nil || v.Graph.Root.Resource != "pods" || v.Graph.Root.Name != "checkout-api-1" || len(v.Graph.Edges) == 0 {
		t.Fatalf("pod blast radius view = kind %v graph %+v", v.Kind, v.Graph)
	}

	// 3. Leaf Node defaults to bottom-up so the graph shows impacted pods.
	orch.SetActiveResource(&nodeRef)
	enr, _ = orch.EnrichView(ctx, &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Nodes", Tier: engine.TierLocalFast})
	br, ok = findChip(enr.Chips, "Blast Radius")
	if !ok || br.Command != ":topo --bottom-up" {
		t.Fatalf("node Blast Radius chip = %+v ok=%v, want :topo --bottom-up", br, ok)
	}
	v, err = orch.Dispatch(ctx, engine.Action{Kind: engine.ActionChipClick, Input: br.Command, Target: &nodeRef}, nil)
	if err != nil || v.Graph == nil || v.Graph.Direction != "bottom-up" || len(v.Graph.Edges) == 0 {
		t.Fatalf("node blast radius = %+v err=%v", v, err)
	}

	// 4. Unsupported kinds and topology views hide Blast Radius.
	orch.SetActiveResource(&eventRef)
	enr, _ = orch.EnrichView(ctx, &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Events", Tier: engine.TierLocalFast})
	if c, ok := findChip(enr.Chips, "Blast Radius"); ok {
		t.Fatalf("events must not show Blast Radius, got %+v", c)
	}
	orch.SetActiveResource(&podRef)
	enr, _ = orch.EnrichView(ctx, v)
	if c, ok := findChip(enr.Chips, "Blast Radius"); ok {
		t.Fatalf("topology view must not show Blast Radius, got %+v", c)
	}

	// 5. Deep RCA expands against the live click target, not the enrichment-time row.
	otherPod := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout-api-2"}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionChipClick, Input: engine.ChipCommandDeepRCASelected, Target: &otherPod, Deep: true}, nil); err != nil {
		t.Fatalf("Deep RCA chip click: %v", err)
	}
	if deep.lastReq.Query != "Explain issues for pods/prod/checkout-api-2" {
		t.Fatalf("Deep RCA query = %q", deep.lastReq.Query)
	}
	if deep.lastReq.Workspace.ActiveResource == nil || deep.lastReq.Workspace.ActiveResource.Name != "checkout-api-2" {
		t.Fatalf("Deep RCA workspace active resource = %+v", deep.lastReq.Workspace.ActiveResource)
	}

	// 6. :dash topo <kind>/<name> -n <ns> resolves the explicit namespace and builds there.
	orch.SetActiveResource(nil)
	v, err = orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":dash topo pods/checkout-api-1 -n prod", Namespace: "default"}, nil)
	if err != nil || v.Graph == nil || v.Graph.Root.Namespace != "prod" || v.Graph.Root.Name != "checkout-api-1" || len(v.Graph.Edges) == 0 {
		t.Fatalf(":dash topo pods/checkout-api-1 -n prod = %+v err=%v", v, err)
	}
}

func TestExpandSelectedTargetCommand(t *testing.T) {
	t.Parallel()
	pod := &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "ns", Name: "p"}
	node := &engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "n1"}
	if got := engine.ExpandSelectedTargetCommand(engine.ChipCommandDeepRCASelected, pod); got != "Explain issues for pods/ns/p" {
		t.Fatalf("pod expansion = %q", got)
	}
	if got := engine.ExpandSelectedTargetCommand(engine.ChipCommandDeepRCASelected, node); got != "Explain issues for nodes/n1" {
		t.Fatalf("node expansion = %q", got)
	}
	if got := engine.ExpandSelectedTargetCommand(engine.ChipCommandDeepRCASelected, nil); got != engine.ChipCommandDeepRCASelected {
		t.Fatalf("nil target expansion = %q", got)
	}
	if got := engine.ExpandSelectedTargetCommand("why is my pod slow", pod); got != "why is my pod slow" {
		t.Fatalf("free-form query must be unchanged, got %q", got)
	}
}

func TestOrchestratorRecordsAndRestoresSessionState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	newOrch := func() (*orchestrator.Orchestrator, *config.StateStore, *fakeCtxMgr, *fakeModelManager) {
		store, warns := config.LoadStateStore(dir)
		if len(warns) != 0 {
			t.Fatalf("LoadStateStore warns=%v", warns)
		}
		cm := newFakeCtxMgr(map[string]engine.ClusterReader{"dev-gke": newTestFixtureReader("dev"), "prod-gke": newTestFixtureReader("prod")})
		mm := &fakeModelManager{
			kopilotProf: "gemini", kopilotModel: "gemini-x", kopilotStatus: "active", kopilotAgent: &stubDeepAgent{},
			routerProf: "", routerModel: "off", routerStatus: "disabled",
			models: []engine.ModelProfileInfo{
				{Profile: "gemini", Role: engine.ModelRoleKopilot, Model: "gemini-x"},
				{Profile: "claude", Role: engine.ModelRoleKopilot, Model: "claude-x"},
				{Profile: "router-a", Role: engine.ModelRoleRouter, Model: "router-x"},
			},
		}
		gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, nil)
		orch := orchestrator.New(orchestrator.Dependencies{ContextManager: cm, ModelManager: mm, PolicyGate: gate, StateStore: store})
		return orch, store, cm, mm
	}
	dispatch := func(o *orchestrator.Orchestrator, in string) *engine.ViewSpec {
		t.Helper()
		v, err := o.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: in}, nil)
		if err != nil {
			t.Fatalf("Dispatch(%q): %v", in, err)
		}
		return v
	}

	orch, store, _, _ := newOrch()
	dispatch(orch, ":ctx prod-gke")
	dispatch(orch, ":policy propose")
	dispatch(orch, ":ns prod")
	dispatch(orch, ":deploy")
	dispatch(orch, ":describe po/checkout-api-1") // never recorded as a view
	dispatch(orch, ":model kopilot claude")
	dispatch(orch, ":model router router-a")
	v := dispatch(orch, ":policy auto-safe")
	if !strings.Contains(strings.Join(v.Warnings, ";"), "auto-safe is session-only") {
		t.Fatalf("auto-safe must warn it is session-only, warnings=%v", v.Warnings)
	}

	snap := store.Snapshot()
	cs := snap.Contexts["prod-gke"]
	if snap.LastContext != "prod-gke" || cs.Policy != engine.PolicyPropose || cs.Namespace != "prod" || cs.View != ":deploy" ||
		snap.KopilotProfile != "claude" || snap.RouterProfile != "router-a" {
		t.Fatalf("recorded state = %+v", snap)
	}

	// Switching to a context and back restores that context's saved namespace mid-session.
	dispatch(orch, ":ctx dev-gke")
	dispatch(orch, ":ns kube-system")
	dispatch(orch, ":ctx prod-gke")
	if ns := orch.Workspace().Namespace; ns != "prod" {
		t.Fatalf(":ctx prod-gke restored namespace %q, want prod", ns)
	}
	dispatch(orch, ":ctx dev-gke")
	if ns := orch.Workspace().Namespace; ns != "kube-system" {
		t.Fatalf(":ctx dev-gke restored namespace %q, want kube-system", ns)
	}
	dispatch(orch, ":model router off")
	if got := store.Snapshot().RouterProfile; got != "off" {
		t.Fatalf("router off recorded as %q", got)
	}

	// A fresh store from disk sees the same values (persisted, not just in memory).
	reloaded, _ := config.LoadStateStore(dir)
	if r := reloaded.Snapshot(); r.LastContext != "dev-gke" || r.Contexts["prod-gke"].Policy != engine.PolicyPropose || r.Contexts["dev-gke"].Namespace != "kube-system" {
		t.Fatalf("persisted state = %+v", r)
	}

	// A nil StateStore keeps the orchestrator fully functional.
	plain := orchestrator.New(orchestrator.Dependencies{ContextManager: newFakeCtxMgr(map[string]engine.ClusterReader{"dev-gke": newTestFixtureReader("dev")}), PolicyGate: policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, nil)})
	dispatch(plain, ":policy propose")
	dispatch(plain, ":ns prod")
}

type fakeUpserterModelManager struct {
	*fakeModelManager
	probeErr        error
	upsertErr       error
	upsertRouterErr error
	probeCalls      int
	probedProfiles  []engine.ModelProfile
	lastProbeSec    map[string]string
	lastUpsert      engine.ModelProfile
	lastUpsertRtr   engine.ModelProfile
	lastUpSec       map[string]string
}

func (f *fakeUpserterModelManager) ProbeModelProfile(_ context.Context, prof engine.ModelProfile, fallbackSecrets map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.probeCalls++
	f.probedProfiles = append(f.probedProfiles, prof)
	f.lastProbeSec = make(map[string]string, len(fallbackSecrets))
	for k, v := range fallbackSecrets {
		f.lastProbeSec[k] = v
	}
	return f.probeErr
}

func (f *fakeUpserterModelManager) UpsertAndActivateKopilot(_ context.Context, profile engine.ModelProfile, fallbackSecrets map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastUpsert = profile
	f.lastUpSec = make(map[string]string, len(fallbackSecrets))
	for k, v := range fallbackSecrets {
		f.lastUpSec[k] = v
	}
	if f.upsertErr != nil {
		return f.upsertErr
	}
	f.kopilotProf = profile.Name
	f.kopilotModel = profile.Model
	f.kopilotStatus = "active"
	f.kopilotAgent = &stubDeepAgent{}
	found := false
	for i := range f.models {
		if f.models[i].Role == engine.ModelRoleKopilot && f.models[i].Profile == profile.Name {
			f.models[i].Model = profile.Model
			f.models[i].Provider = profile.Provider
			f.models[i].Ready = true
			found = true
			break
		}
	}
	if !found {
		f.models = append(f.models, engine.ModelProfileInfo{
			Profile:  profile.Name,
			Role:     engine.ModelRoleKopilot,
			Provider: profile.Provider,
			Model:    profile.Model,
			Ready:    true,
			Status:   "active",
		})
	}
	return nil
}

func (f *fakeUpserterModelManager) UpsertAndActivateRouter(profile engine.ModelProfile, fallbackSecrets map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastUpsertRtr = profile
	f.lastUpSec = make(map[string]string, len(fallbackSecrets))
	for k, v := range fallbackSecrets {
		f.lastUpSec[k] = v
	}
	if f.upsertRouterErr != nil {
		return f.upsertRouterErr
	}
	f.routerProf = profile.Name
	f.routerModel = profile.Model
	f.routerStatus = "active"
	found := false
	for i := range f.models {
		if f.models[i].Role == engine.ModelRoleRouter && f.models[i].Profile == profile.Name {
			f.models[i].Model = profile.Model
			f.models[i].Provider = profile.Provider
			f.models[i].Ready = true
			found = true
			break
		}
	}
	if !found {
		f.models = append(f.models, engine.ModelProfileInfo{
			Profile:  profile.Name,
			Role:     engine.ModelRoleRouter,
			Provider: profile.Provider,
			Model:    profile.Model,
			Ready:    true,
			Status:   "active",
		})
	}
	return nil
}

func TestConnectKopilotHappyPathAirgapAndProbeFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. Happy path: probe -> 0600 credentials.yaml & secret-free kais.yaml -> hot-swap -> StateStore & PaletteCache updated.
	cfgDir := t.TempDir()
	store, _ := config.LoadStateStore(cfgDir)
	mm := &fakeUpserterModelManager{
		fakeModelManager: &fakeModelManager{
			kopilotProf: "", kopilotModel: "", kopilotStatus: "unconfigured",
		},
	}
	scrubber := redact.DefaultScrubber()
	orch := orchestrator.New(orchestrator.Dependencies{
		ContextManager: newFakeCtxMgr(map[string]engine.ClusterReader{"dev-gke": newTestFixtureReader("dev")}),
		ModelManager:   mm,
		StateStore:     store,
		Scrubber:       scrubber,
		ConfigDir:      cfgDir,
		OllamaProbe: func(context.Context) ([]string, error) {
			return []string{"nomic-embed-text:latest", "gemma-4-26b-a4b-it"}, nil
		},
	})

	models, err := orch.ProbeOllamaModels(ctx)
	if err != nil {
		t.Fatalf("ProbeOllamaModels: %v", err)
	}
	if len(models) != 1 || models[0] != "gemma-4-26b-a4b-it" {
		t.Fatalf("ProbeOllamaModels = %v, want [gemma-4-26b-a4b-it]", models)
	}

	res, err := orch.ConnectKopilot(ctx, engine.ConnectRequest{
		Provider: engine.ProviderOpenAICompat,
		Model:    config.DefaultAutoOpenAIModel,
		APIKey:   "sk-proj-connect-happy-999999",
	})
	if err != nil {
		t.Fatalf("ConnectKopilot happy path: %v", err)
	}
	if !res.SavedCredentials || !res.SavedConfig || res.Profile.Name != "connect-openai" ||
		res.Workspace.ActiveKopilotProfile != "connect-openai" || res.Workspace.ActiveKopilotModel != "gpt-5.4" {
		t.Fatalf("unexpected ConnectResult: %+v", res)
	}
	creds, err := config.LoadCredentials(cfgDir)
	if err != nil || creds["OPENAI_API_KEY"] != "sk-proj-connect-happy-999999" {
		t.Fatalf("credentials.yaml mismatch: creds=%+v err=%v", creds, err)
	}
	rawKais, err := os.ReadFile(filepath.Join(cfgDir, "kais.yaml"))
	if err != nil || strings.Contains(string(rawKais), "sk-proj-connect-happy-999999") {
		t.Fatalf("kais.yaml invalid or leaked key: err=%v content=%s", err, rawKais)
	}
	if got := store.Snapshot().KopilotProfile; got != "connect-openai" {
		t.Fatalf("StateStore KopilotProfile = %q, want connect-openai", got)
	}
	palette := orch.CachedPaletteData()
	if len(palette.KopilotProfiles) != 1 || palette.KopilotProfiles[0] != "connect-openai" {
		t.Fatalf("PaletteCache missing connect-openai: %+v", palette)
	}
	if scrubbed := scrubber.ScrubText("leak sk-proj-connect-happy-999999"); strings.Contains(scrubbed, "999999") {
		t.Fatalf("scrubber did not register transient key: %q", scrubbed)
	}

	// 2. Airgapped rejects cloud & vertex & non-local openai-compat with 0 probe calls and 0 writes.
	airDir := t.TempDir()
	airMM := &fakeUpserterModelManager{fakeModelManager: &fakeModelManager{}}
	airOrch := orchestrator.New(orchestrator.Dependencies{
		ModelManager: airMM,
		ConfigDir:    airDir,
		Airgapped:    true,
	})
	for _, req := range []engine.ConnectRequest{
		{Provider: engine.ProviderGemini, Model: "gemini-3.8-flash", APIKey: "AIzaFake1234567890"},
		{Provider: engine.ProviderVertex, Model: "gemini-3.8-flash", Project: "my-gke-proj-1"},
		{Provider: engine.ProviderOpenAICompat, Model: "gpt-5.4", BaseURL: "https://api.openai.com/v1", APIKey: "sk-proj-fake12345"},
	} {
		if _, err := airOrch.ConnectKopilot(ctx, req); err == nil {
			t.Fatalf("expected airgap error for %+v", req)
		}
	}
	if airMM.probeCalls != 0 {
		t.Fatalf("airgap check must block before probe, got %d probe calls", airMM.probeCalls)
	}

	// 3. Probe failure scrubs error and writes 0 files.
	failDir := t.TempDir()
	failMM := &fakeUpserterModelManager{
		fakeModelManager: &fakeModelManager{},
		probeErr:         errors.New("401 unauthorized for sk-ant-secret-probe-fail-9999"),
	}
	failOrch := orchestrator.New(orchestrator.Dependencies{
		ModelManager: failMM,
		ConfigDir:    failDir,
	})
	_, err = failOrch.ConnectKopilot(ctx, engine.ConnectRequest{
		Provider: engine.ProviderAnthropic,
		Model:    "claude-sonnet-5",
		APIKey:   "sk-ant-secret-probe-fail-9999",
	})
	if err == nil {
		t.Fatalf("expected probe failure error")
	}
	if strings.Contains(err.Error(), "sk-ant-secret-probe-fail-9999") {
		t.Fatalf("probe error leaked API key: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(failDir, config.CredentialsFileName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("probe failure must not write credentials.yaml")
	}
	if _, statErr := os.Stat(filepath.Join(failDir, "kais.yaml")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("probe failure must not write kais.yaml")
	}
}

func TestConnectKopilotSaveFailureReportsErrorWithoutCorruptingFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Pre-existing valid credentials.yaml + symlinked kais.yaml (causing UpsertProfile failure after SaveCredentials).
	cfgDir := t.TempDir()
	priorCreds := "# keep me\nGEMINI_API_KEY: \"AIzaPriorExistingKey123456\"\n"
	credPath := filepath.Join(cfgDir, config.CredentialsFileName)
	if err := os.WriteFile(credPath, []byte(priorCreds), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.yaml")
	if err := os.WriteFile(outside, []byte("untouched: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(cfgDir, "kais.yaml")); err != nil {
		t.Fatal(err)
	}

	mm := &fakeUpserterModelManager{fakeModelManager: &fakeModelManager{}}
	orch := orchestrator.New(orchestrator.Dependencies{
		ModelManager: mm,
		ConfigDir:    cfgDir,
	})
	_, err := orch.ConnectKopilot(ctx, engine.ConnectRequest{
		Provider: engine.ProviderOpenAICompat,
		Model:    "gpt-5.4",
		APIKey:   "sk-proj-save-fail-12345678",
	})
	if err == nil {
		t.Fatalf("expected error when kais.yaml is symlink")
	}
	gotCreds, readErr := os.ReadFile(credPath)
	if readErr != nil || string(gotCreds) != priorCreds {
		t.Fatalf("SaveCredentials rollback corrupted credentials.yaml: got=%q want=%q err=%v", gotCreds, priorCreds, readErr)
	}
	if gotOutside, _ := os.ReadFile(outside); string(gotOutside) != "untouched: true\n" {
		t.Fatalf("symlink target modified: %q", gotOutside)
	}
}

func TestConnectKopilotActivationFailureRemovesNewlyCreatedFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Case 1 (I9): Fresh directory with neither credentials.yaml nor kais.yaml; activation fails -> both files removed.
	freshDir := t.TempDir()
	mm := &fakeUpserterModelManager{
		fakeModelManager: &fakeModelManager{},
		upsertErr:        errors.New("activation failed for sk-proj-activation-fail-8888"),
	}
	orch := orchestrator.New(orchestrator.Dependencies{
		ModelManager: mm,
		ConfigDir:    freshDir,
	})
	_, err := orch.ConnectKopilot(ctx, engine.ConnectRequest{
		Provider: engine.ProviderOpenAICompat,
		Model:    "gpt-5.4",
		APIKey:   "sk-proj-activation-fail-8888",
	})
	if err == nil {
		t.Fatalf("expected activation error")
	}
	if strings.Contains(err.Error(), "sk-proj-activation-fail-8888") {
		t.Fatalf("activation error leaked API key: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(freshDir, config.CredentialsFileName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("I9: newly created credentials.yaml was not removed on activation failure")
	}
	if _, statErr := os.Stat(filepath.Join(freshDir, "kais.yaml")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("I9: newly created kais.yaml was not removed on activation failure")
	}

	// Case 2: Existing files are restored verbatim on activation failure.
	existingDir := t.TempDir()
	origCreds := "GEMINI_API_KEY: \"AIzaOriginalKey12345678\"\n"
	origKais := "apiVersion: kais.io/v1alpha1\npolicy:\n  defaultMode: observe\n"
	if err := os.WriteFile(filepath.Join(existingDir, config.CredentialsFileName), []byte(origCreds), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(existingDir, "kais.yaml"), []byte(origKais), 0o600); err != nil {
		t.Fatal(err)
	}
	orchExisting := orchestrator.New(orchestrator.Dependencies{
		ModelManager: mm,
		ConfigDir:    existingDir,
	})
	if _, err := orchExisting.ConnectKopilot(ctx, engine.ConnectRequest{
		Provider: engine.ProviderAnthropic,
		Model:    "claude-sonnet-5",
		APIKey:   "sk-ant-activation-fail-9999",
	}); err == nil {
		t.Fatalf("expected activation error")
	}
	if gotCreds, _ := os.ReadFile(filepath.Join(existingDir, config.CredentialsFileName)); string(gotCreds) != origCreds {
		t.Fatalf("credentials.yaml not restored: got=%q want=%q", gotCreds, origCreds)
	}
	if gotKais, _ := os.ReadFile(filepath.Join(existingDir, "kais.yaml")); string(gotKais) != origKais {
		t.Fatalf("kais.yaml not restored: got=%q want=%q", gotKais, origKais)
	}
}

func TestOrchestratorConnectKopilotPairedAndStandaloneDecisionRouter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. Paired Gemini Kopilot + S1 decision router reuses GEMINI_API_KEY, saves connect-gemini + connect-decision,
	// activates both Kopilot and Router, and updates StateStore KopilotProfile & RouterProfile.
	pairedDir := t.TempDir()
	pairedStore, _ := config.LoadStateStore(pairedDir)
	pairedMM := &fakeUpserterModelManager{
		fakeModelManager: &fakeModelManager{
			kopilotProf: "", kopilotModel: "", kopilotStatus: "unconfigured",
			routerProf: "", routerModel: "off", routerStatus: "disabled",
		},
	}
	pairedOrch := orchestrator.New(orchestrator.Dependencies{
		ContextManager: newFakeCtxMgr(map[string]engine.ClusterReader{"dev-gke": newTestFixtureReader("dev")}),
		ModelManager:   pairedMM,
		StateStore:     pairedStore,
		Scrubber:       redact.DefaultScrubber(),
		ConfigDir:      pairedDir,
	})

	pairedRes, err := pairedOrch.ConnectKopilot(ctx, engine.ConnectRequest{
		Provider:             engine.ProviderGemini,
		Model:                config.DefaultAutoGeminiModel,
		APIKey:               "AIzaPairedGeminiSecret123456",
		EnableDecisionRouter: true,
		DecisionModel:        config.DefaultAutoDecisionModel,
	})
	if err != nil {
		t.Fatalf("paired ConnectKopilot: %v", err)
	}
	if pairedRes.RouterProfile == nil || pairedRes.RouterProfile.Name != "connect-decision" || pairedRes.RouterProfile.Provider != engine.ProviderGeminiDecision || pairedRes.RouterProfile.Model != "gemini-decision-1" {
		t.Fatalf("unexpected paired RouterProfile: %+v", pairedRes.RouterProfile)
	}
	if pairedRes.Workspace.ActiveKopilotProfile != "connect-gemini" || pairedRes.Workspace.ActiveRouterModel != "gemini-decision-1" {
		t.Fatalf("unexpected paired workspace: %+v", pairedRes.Workspace)
	}
	if snap := pairedStore.Snapshot(); snap.KopilotProfile != "connect-gemini" || snap.RouterProfile != "connect-decision" {
		t.Fatalf("StateStore mismatch: %+v", snap)
	}
	cfgLoaded, err := config.Load(config.LoadOptions{ConfigDir: pairedDir, K9sConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Load after paired connect: %v", err)
	}
	if cfgLoaded.AI.System2Profile != "connect-gemini" || cfgLoaded.AI.System1Profile != "connect-decision" {
		t.Fatalf("kais.yaml profiles mismatch: %+v", cfgLoaded.AI)
	}

	// 2. Paired non-Gemini (OpenAI) + S1 with separate DecisionAPIKey stores both keys in 0600 credentials.yaml.
	mixedDir := t.TempDir()
	mixedStore, _ := config.LoadStateStore(mixedDir)
	mixedMM := &fakeUpserterModelManager{fakeModelManager: &fakeModelManager{}}
	mixedOrch := orchestrator.New(orchestrator.Dependencies{
		ModelManager: mixedMM,
		StateStore:   mixedStore,
		Scrubber:     redact.DefaultScrubber(),
		ConfigDir:    mixedDir,
	})
	mixedRes, err := mixedOrch.ConnectKopilot(ctx, engine.ConnectRequest{
		Provider:             engine.ProviderOpenAICompat,
		Model:                "gpt-5.4",
		APIKey:               "sk-proj-mixed-openai-123456",
		EnableDecisionRouter: true,
		DecisionModel:        "gemini-decision-1",
		DecisionAPIKey:       "AIzaMixedDecisionKey123456",
	})
	if err != nil {
		t.Fatalf("mixed ConnectKopilot: %v", err)
	}
	if mixedRes.RouterProfile == nil || mixedRes.RouterProfile.APIKeyEnv != "GEMINI_API_KEY" {
		t.Fatalf("unexpected mixed RouterProfile: %+v", mixedRes.RouterProfile)
	}
	credsMixed, err := config.LoadCredentials(mixedDir)
	if err != nil || credsMixed["OPENAI_API_KEY"] != "sk-proj-mixed-openai-123456" || credsMixed["GEMINI_API_KEY"] != "AIzaMixedDecisionKey123456" {
		t.Fatalf("mixed credentials mismatch: creds=%+v err=%v", credsMixed, err)
	}

	// 3. Standalone System 1 connect leaves Kopilot unconfigured/untouched and updates only router + StateStore.RouterProfile.
	soloDir := t.TempDir()
	soloStore, _ := config.LoadStateStore(soloDir)
	soloMM := &fakeUpserterModelManager{
		fakeModelManager: &fakeModelManager{
			kopilotProf: "", kopilotModel: "unconfigured", kopilotStatus: "unconfigured",
			routerProf: "", routerModel: "off", routerStatus: "disabled",
		},
	}
	soloOrch := orchestrator.New(orchestrator.Dependencies{
		ModelManager: soloMM,
		StateStore:   soloStore,
		Scrubber:     redact.DefaultScrubber(),
		ConfigDir:    soloDir,
	})
	soloRes, err := soloOrch.ConnectKopilot(ctx, engine.ConnectRequest{
		Provider: engine.ProviderGeminiDecision,
		Model:    "gemini-decision-1",
		APIKey:   "AIzaSoloRouterKey12345678",
	})
	if err != nil {
		t.Fatalf("standalone S1 ConnectKopilot: %v", err)
	}
	if soloRes.RouterProfile == nil || soloRes.RouterProfile.Name != "connect-decision" || soloRes.Workspace.ActiveRouterModel != "gemini-decision-1" {
		t.Fatalf("unexpected standalone S1 result: %+v", soloRes)
	}
	if soloRes.Workspace.ActiveKopilotProfile != "" {
		t.Fatalf("standalone S1 must not activate Kopilot, got %q", soloRes.Workspace.ActiveKopilotProfile)
	}
	if snap := soloStore.Snapshot(); snap.RouterProfile != "connect-decision" || snap.KopilotProfile != "" {
		t.Fatalf("standalone S1 StateStore mismatch: %+v", snap)
	}

	// 4. UpsertAndActivateRouter failure rolls back newly created files cleanly.
	rbDir := t.TempDir()
	rbMM := &fakeUpserterModelManager{
		fakeModelManager: &fakeModelManager{},
		upsertRouterErr:  errors.New("router swap failed for AIzaRollbackSecret999"),
	}
	rbOrch := orchestrator.New(orchestrator.Dependencies{
		ModelManager: rbMM,
		Scrubber:     redact.DefaultScrubber(),
		ConfigDir:    rbDir,
	})
	_, rbErr := rbOrch.ConnectKopilot(ctx, engine.ConnectRequest{
		Provider:             engine.ProviderGemini,
		Model:                "gemini-3.8-flash",
		APIKey:               "AIzaRollbackSecret999",
		EnableDecisionRouter: true,
	})
	if rbErr == nil || strings.Contains(rbErr.Error(), "AIzaRollbackSecret999") {
		t.Fatalf("expected scrubbed router activation error, got %v", rbErr)
	}
	if _, statErr := os.Stat(filepath.Join(rbDir, config.CredentialsFileName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("rollback failed to remove newly created credentials.yaml")
	}
	if _, statErr := os.Stat(filepath.Join(rbDir, "kais.yaml")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("rollback failed to remove newly created kais.yaml")
	}

	// 5. Airgap blocks EnableDecisionRouter on local Ollama connect.
	airDir := t.TempDir()
	airOrch := orchestrator.New(orchestrator.Dependencies{
		ModelManager: &fakeUpserterModelManager{fakeModelManager: &fakeModelManager{}},
		ConfigDir:    airDir,
		Airgapped:    true,
	})
	if _, err := airOrch.ConnectKopilot(ctx, engine.ConnectRequest{
		Provider:             engine.ProviderOpenAICompat,
		Model:                "gemma-4-26b-a4b-it",
		BaseURL:              config.DefaultOllamaBaseURL,
		EnableDecisionRouter: true,
	}); err == nil {
		t.Fatalf("expected airgap error when EnableDecisionRouter=true")
	}
}
