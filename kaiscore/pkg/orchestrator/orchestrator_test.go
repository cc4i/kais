package orchestrator_test

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/orchestrator"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

type orchFakeReader struct {
	docs    map[engine.GVR][]engine.ResourceDoc
	metrics *engine.MetricsSnapshot
	logs    map[string]string
}

func (f *orchFakeReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	return &engine.ServerCapabilities{EndpointSlices: true, MetricsServer: true}, nil
}
func (f *orchFakeReader) ResolveGVR(_ context.Context, short string) (engine.GVR, error) {
	switch strings.ToLower(strings.TrimPrefix(short, ":")) {
	case "po", "pod", "pods":
		return engine.GVRPods, nil
	case "deploy", "deployment", "deployments":
		return engine.GVRDeployments, nil
	case "svc", "service", "services":
		return engine.GVRServices, nil
	default:
		return engine.GVRPods, nil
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
	var out []engine.ResourceDoc
	for _, d := range f.docs[gvr] {
		if opts.Namespace == "" || d.Ref.Namespace == "" || d.Ref.Namespace == opts.Namespace {
			out = append(out, d)
		}
	}
	return out, nil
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
func (f *orchFakeReader) DryRunPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.PatchPreview, error) {
	return nil, nil
}
func (f *orchFakeReader) ApplyPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.ResourceDoc, error) {
	return nil, nil
}
func (f *orchFakeReader) Close() {}

type stubDecisionRouter struct {
	calls  int
	result *engine.DecisionResult
}

func (s *stubDecisionRouter) Route(_ context.Context, _ engine.DecisionRequest) (*engine.DecisionResult, error) {
	s.calls++
	return s.result, nil
}
func (s *stubDecisionRouter) Mode() string { return "gemini-decision" }

type stubDeepAgent struct {
	calls   int
	lastReq engine.DeepAnalysisRequest
}

func (s *stubDeepAgent) Analyze(_ context.Context, req engine.DeepAnalysisRequest, onDelta func(engine.StreamDelta)) (*engine.DeepAnalysisResult, error) {
	s.calls++
	s.lastReq = req
	if onDelta != nil {
		onDelta(engine.StreamDelta{Text: "Root cause: CFS throttling at 42%.", Done: true})
	}
	return &engine.DeepAnalysisResult{
		Narrative:       "Root cause: CFS throttling at 42%.",
		Provider:        engine.ProviderGemini,
		Model:           "gemini-4-neon",
		OutboundPayload: `{"redacted":true}`,
	}, nil
}
func (s *stubDeepAgent) CheckModels(context.Context) ([]engine.ModelHealth, error) { return nil, nil }
func (s *stubDeepAgent) LastOutboundPayload() string                               { return `{"redacted":true}` }

func newTestFixtureReader() *orchFakeReader {
	return &orchFakeReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRPods: {
				{
					APIVersion: "v1", Kind: "Pod",
					Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout-api-1"},
					Labels: map[string]string{"app": "checkout-api"},
					Raw:    map[string]any{"status": map[string]any{"phase": "Running"}},
				},
			},
			engine.GVRDeployments: {
				{
					APIVersion: "apps/v1", Kind: "Deployment",
					Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"},
					Raw: map[string]any{
						"spec": map[string]any{
							"replicas": int64(2),
							"selector": map[string]any{"matchLabels": map[string]any{"app": "checkout-api"}},
						},
					},
				},
			},
		},
		metrics: &engine.MetricsSnapshot{
			Available: true,
			Pods: []engine.PodMetrics{
				{
					Namespace: "prod",
					Name:      "checkout-api-1",
					Containers: []engine.ContainerMetrics{
						{Name: "app", CFSPeriods: 1000, CFSThrottled: 420},
					},
				},
			},
		},
		logs: map[string]string{"prod/checkout-api-1": "ERROR status=503 latency_ms=412\n"},
	}
}

func TestOrchestratorTier0ShortcutZeroAICalls(t *testing.T) {
	t.Parallel()

	router := &stubDecisionRouter{}
	deep := &stubDeepAgent{}
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, nil)
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         newTestFixtureReader(),
		DecisionRouter: router,
		DeepAgent:      deep,
		PolicyGate:     gate,
		Scrubber:       redact.DefaultScrubber(),
		ClusterContext: "prod-gke",
		Namespace:      "prod",
	})

	view, err := orch.Dispatch(context.Background(), engine.Action{
		Kind:  engine.ActionShortcut,
		Input: ":po -n prod",
	}, nil)
	if err != nil {
		t.Fatalf("Dispatch shortcut: %v", err)
	}
	if err := view.Validate(); err != nil {
		t.Fatalf("ViewSpec.Validate: %v", err)
	}
	if view.Tier != engine.TierLocalFast || view.Kind != engine.ViewDynamicTable {
		t.Fatalf("got (tier=%q, kind=%q), want (tier0-local, dynamic-table)", view.Tier, view.Kind)
	}
	if router.calls != 0 || deep.calls != 0 {
		t.Fatalf("expected 0 AI calls on Tier 0 shortcut, got s1=%d s2=%d", router.calls, deep.calls)
	}
	if len(view.Rows) != 1 {
		t.Errorf("expected 1 pod row, got %d", len(view.Rows))
	}
}

func TestOrchestratorSystem1PerfViewAndSystem2Escalation(t *testing.T) {
	t.Parallel()

	router := &stubDecisionRouter{
		result: &engine.DecisionResult{
			ViewKind:        engine.ViewPerformanceCanvas,
			ViewConfidence:  0.94,
			Tools:           []string{"run_perf_signals"},
			EscalateSystem2: true,
			EscalateScore:   0.82,
			RouterMode:      "gemini-decision",
			Chips: []engine.ActionChip{
				{Hotkey: "1", Label: "Inspect Topology", Command: "topo checkout-api", Tier: engine.TierLocalFast},
				{Hotkey: "2", Label: "Scan Health", Command: "health", Tier: engine.TierLocalFast},
			},
		},
	}
	deep := &stubDeepAgent{}
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, nil)
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         newTestFixtureReader(),
		DecisionRouter: router,
		DeepAgent:      deep,
		PolicyGate:     gate,
		Scrubber:       redact.DefaultScrubber(),
		ClusterContext: "prod-gke",
		Namespace:      "prod",
	})

	var streamed strings.Builder
	view, err := orch.Dispatch(context.Background(), engine.Action{
		Kind:      engine.ActionNaturalLanguage,
		Input:     "analyze checkout-api performance",
		Namespace: "prod",
	}, func(d engine.StreamDelta) { streamed.WriteString(d.Text) })
	if err != nil {
		t.Fatalf("Dispatch NL: %v", err)
	}
	if err := view.Validate(); err != nil {
		t.Fatalf("ViewSpec.Validate: %v", err)
	}
	if view.Kind != engine.ViewPerformanceCanvas || view.Performance == nil {
		t.Fatalf("expected PerformanceCanvasView with report, got kind=%q perf=%v", view.Kind, view.Performance)
	}
	if view.Performance.CFSThrottlePct != 42.0 {
		t.Errorf("CFSThrottlePct = %.1f, want 42.0", view.Performance.CFSThrottlePct)
	}
	if router.calls != 1 || deep.calls != 1 {
		t.Fatalf("expected 1 S1 call and 1 S2 escalation, got s1=%d s2=%d", router.calls, deep.calls)
	}
	if !strings.Contains(streamed.String(), "CFS throttling") {
		t.Errorf("expected streamed System 2 delta, got %q", streamed.String())
	}
	ws := orch.Workspace()
	if ws.ActiveView != engine.ViewPerformanceCanvas || ws.LastPayload == "" {
		t.Errorf("WorkspaceState not synchronized: %+v", ws)
	}
}

func TestOrchestratorObserveBlocksMutationIntent(t *testing.T) {
	t.Parallel()

	router := &stubDecisionRouter{
		result: &engine.DecisionResult{
			ViewKind:       engine.ViewDiffConfirmation,
			MutationIntent: true,
			RouterMode:     "gemini-decision",
		},
	}
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, nil)
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         newTestFixtureReader(),
		DecisionRouter: router,
		PolicyGate:     gate,
		Scrubber:       redact.DefaultScrubber(),
		ClusterContext: "prod-gke",
		Namespace:      "prod",
	})

	_, err := orch.Dispatch(context.Background(), engine.Action{
		Kind:  engine.ActionNaturalLanguage,
		Input: "scale checkout-api to 10 replicas",
	}, nil)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "observe") {
		t.Fatalf("expected observe policy denial for mutation intent, got %v", err)
	}
}

func TestOrchestratorCLIVerbsDeterministicRoutingAndPopView(t *testing.T) {
	t.Parallel()

	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, nil)
	deep := &stubDeepAgent{}
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         newTestFixtureReader(),
		DeepAgent:      deep,
		PolicyGate:     gate,
		Scrubber:       redact.DefaultScrubber(),
		ClusterContext: "prod-gke",
		Namespace:      "prod",
	})
	ctx := context.Background()

	// CLI verbs: health, upgrade-check, perf, topo, diagnose (--deep)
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
		{"diagnose deployment/checkout-api -n prod", true, engine.ViewPerformanceCanvas},
	} {
		v, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: tc.input, Deep: tc.deep}, nil)
		if err != nil {
			t.Fatalf("Dispatch(%q, deep=%v): %v", tc.input, tc.deep, err)
		}
		if v.Kind != tc.want {
			t.Errorf("Dispatch(%q) view = %q, want %q", tc.input, v.Kind, tc.want)
		}
	}

	// PopView restores prior views on stack
	if _, ok := orch.PopView(); !ok {
		t.Errorf("expected PopView to pop pushed views")
	}

	// Natural-language fallback via DeterministicRoute when DecisionRouter is nil
	for _, tc := range []struct {
		query string
		want  engine.ViewKind
	}{
		{"show topology blast radius for checkout-api", engine.ViewTopologyGraph},
		{"show error logs for checkout-api-1", engine.ViewLogAnomaly},
		{"check upgrade readiness for cluster", engine.ViewDynamicTable},
		{"check overall cluster health", engine.ViewDynamicTable},
	} {
		v, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionNaturalLanguage, Input: tc.query, Namespace: "prod"}, nil)
		if err != nil {
			t.Fatalf("Dispatch NL(%q): %v", tc.query, err)
		}
		if v.Kind != tc.want {
			t.Errorf("Dispatch NL(%q) view = %q, want %q", tc.query, v.Kind, tc.want)
		}
	}

	// DeterministicRoute flags mutation intent
	mutDec := orchestrator.DeterministicRoute(engine.DecisionRequest{Query: "scale checkout-api to 5"})
	if !mutDec.MutationIntent {
		t.Errorf("expected DeterministicRoute to detect mutation intent")
	}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: "bad", Input: "x"}, nil); err == nil {
		t.Errorf("expected error on invalid action kind")
	}
}
