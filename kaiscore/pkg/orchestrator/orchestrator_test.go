package orchestrator_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/orchestrator"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// ---------------------------------------------------------------------------
// Fakes
// ---------------------------------------------------------------------------

type orchFakeReader struct {
	name    string
	docs    map[engine.GVR][]engine.ResourceDoc
	metrics *engine.MetricsSnapshot
	logs    map[string]string

	mu          sync.Mutex
	listCalls   int
	listNS      map[engine.GVR][]string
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
	case "svc", "service", "services":
		return engine.GVRServices, nil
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
func (f *orchFakeReader) PodLogs(_ context.Context, ns, pod, _ string, _ engine.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(f.logs[ns+"/"+pod])), nil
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

func newFakeCtxMgr(current string, readers map[string]engine.ClusterReader) *fakeCtxMgr {
	clusters := map[string]string{}
	for n := range readers {
		clusters[n] = "gke-" + strings.TrimSuffix(n, "-gke")
	}
	return &fakeCtxMgr{current: current, readers: readers, clusters: clusters}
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
	if len(po.Columns) != 6 || po.Columns[2].Name != "READY" || len(po.Rows) != 1 || po.Rows[0].Cells[5] != "prod-node-1" {
		t.Fatalf("unexpected :po table: cols=%v rows=%v", po.Columns, po.Rows)
	}

	no, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":no -n prod"}, nil)
	if err != nil {
		t.Fatalf(":no: %v", err)
	}
	if no.Title != "NO (prod-gke)" || no.Columns[0].Name != "NAME" || no.Columns[3].Name != "VERSION" {
		t.Fatalf("unexpected :no view: %+v", no)
	}
	if got := reader.namespacesFor(engine.GVRNodes); len(got) != 1 || got[0] != "" {
		t.Fatalf("cluster-scoped :no must list with empty namespace, got %v", got)
	}

	all, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "deploy", Namespace: ""}, nil)
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}
	if all.Title != "DEPLOY (prod)" || all.Columns[3].Name != "UP-TO-DATE" {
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
	mgr := newFakeCtxMgr("dev-gke", map[string]engine.ClusterReader{"dev-gke": dev, "prod-gke": prod})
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

	deep := &stubDeepAgent{}
	unavailable := &stubDecisionRouter{err: fmt.Errorf("%w: offline", engine.ErrDecisionUnavailable)}
	v, err := newOrch(unavailable, deep, observe).Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "why is checkout slow"}, nil)
	if err != nil || deep.calls != 1 || v.Tier != engine.TierSystem2Deep {
		t.Fatalf("ErrDecisionUnavailable must fall through to S2: view=%+v err=%v calls=%d", v, err, deep.calls)
	}

	deep2 := &stubDeepAgent{}
	canceled := &stubDecisionRouter{err: context.Canceled}
	if _, err := newOrch(canceled, deep2, observe).Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "x"}, nil); !errors.Is(err, context.Canceled) || deep2.calls != 0 {
		t.Fatalf("canceled S1 must abort: err=%v calls=%d", err, deep2.calls)
	}

	deep3 := &stubDeepAgent{}
	broken := &stubDecisionRouter{err: errors.New("boom")}
	if _, err := newOrch(broken, deep3, observe).Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "x"}, nil); err == nil || deep3.calls != 0 {
		t.Fatalf("unexpected S1 errors must propagate: err=%v calls=%d", err, deep3.calls)
	}

	deep4 := &stubDeepAgent{}
	mutate := &stubDecisionRouter{result: &engine.DecisionResult{ViewKind: engine.ViewDiffConfirmation, MutationIntent: true, RouterMode: "gemini-decision"}}
	_, err = newOrch(mutate, deep4, observe).Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "scale checkout-api to 10 replicas"}, nil)
	var denied *policy.DeniedError
	if !errors.As(err, &denied) || deep4.calls != 0 {
		t.Fatalf("observe must block mutation intent before S2: err=%v calls=%d", err, deep4.calls)
	}
	deep5 := &stubDeepAgent{}
	if _, err := newOrch(mutate, deep5, nil).Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: "scale it"}, nil); !errors.As(err, &denied) || deep5.calls != 0 {
		t.Fatalf("nil PolicyGate must fail closed on mutation intent: err=%v calls=%d", err, deep5.calls)
	}
}

func TestNaturalLanguageCapturedViewChipsAndContextSync(t *testing.T) {
	t.Parallel()

	dev := newTestFixtureReader("dev")
	prod := newTestFixtureReader("prod")
	mgr := newFakeCtxMgr("dev-gke", map[string]engine.ClusterReader{"dev-gke": dev, "prod-gke": prod})
	gate, _ := devProdGate(t)
	nodes := engine.FormatResourceTable("NODES (prod-gke)", engine.GVRNodes, prod.docs[engine.GVRNodes], engine.TierSystem2Deep)
	deep := &stubDeepAgent{
		onAnalyze: func() { _, _ = mgr.SwitchContext("prod-gke") },
		result: &engine.DeepAnalysisResult{
			Narrative:       "prod-gke has 1 Ready node.",
			Provider:        engine.ProviderGemini,
			Model:           "gemini-4-neon",
			OutboundPayload: `{"payload":"<REDACTED>"}`,
			CapturedView:    nodes,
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
	if ws.LastPayload != `{"payload":"<REDACTED>"}` || ws.ActiveView != engine.ViewDynamicTable || ws.SessionID != "sess-9" {
		t.Fatalf("workspace payload/view/session not synced: %+v", ws)
	}
}

func TestNaturalLanguageNarrativeOnlyAndAnalyzeErrorStillSyncs(t *testing.T) {
	t.Parallel()

	dev := newTestFixtureReader("dev")
	prod := newTestFixtureReader("prod")
	mgr := newFakeCtxMgr("dev-gke", map[string]engine.ClusterReader{"dev-gke": dev, "prod-gke": prod})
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
	mgr := newFakeCtxMgr("dev-gke", map[string]engine.ClusterReader{"dev-gke": dev, "prod-gke": prod})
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
