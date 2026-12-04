package k8s_test

import (
	"context"
	"errors"
	"io"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
)

func TestDirectReaderCanIBypassesCacheForMutatingVerbsAndCachesReads(t *testing.T) {
	t.Parallel()

	var allowPatch atomic.Bool
	allowPatch.Store(true)
	var sarCalls atomic.Int32

	typed := k8sfake.NewClientset()
	typed.PrependReactor("create", "selfsubjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		sarCalls.Add(1)
		ca := action.(k8stesting.CreateAction)
		sar := ca.GetObject().(*authv1.SelfSubjectAccessReview).DeepCopy()
		if sar.Spec.ResourceAttributes.Verb == "patch" {
			sar.Status.Allowed = allowPatch.Load()
		} else {
			sar.Status.Allowed = true
		}
		return true, sar, nil
	})

	scheme := newTestScheme()
	gvrListKinds := map[schema.GroupVersionResource]string{
		{Group: "", Version: "v1", Resource: "pods"}: "PodList",
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, gvrListKinds)

	reader := k8s.NewDirectReader(&fakeClusterHelper{typed: typed}, dyn, "staging-gke")
	defer reader.Close()

	// Read-only verbs remain cached across repeated calls.
	for i := range 2 {
		ok, err := reader.CanI(context.Background(), "prod", engine.GVRDeployments, "api", "get")
		if err != nil || !ok {
			t.Fatalf("read CanI call %d = (%v, %v), want (true, nil)", i, ok, err)
		}
	}
	if got := sarCalls.Load(); got != 1 {
		t.Fatalf("expected read-only verb to hit CanI cache (1 SAR call), got %d", got)
	}

	// Mutating verbs must bypass cache on every call so live RBAC revocation takes effect immediately.
	ok1, err := reader.CanI(context.Background(), "prod", engine.GVRDeployments, "api", "patch")
	if err != nil || !ok1 {
		t.Fatalf("first patch CanI = (%v, %v), want (true, nil)", ok1, err)
	}
	allowPatch.Store(false)
	ok2, err := reader.CanI(context.Background(), "prod", engine.GVRDeployments, "api", "patch")
	if err != nil || ok2 {
		t.Fatalf("second patch CanI after revocation = (%v, %v), want (false, nil)", ok2, err)
	}
	for _, verb := range []string{"update", "create", "delete", "deletecollection"} {
		before := sarCalls.Load()
		if _, err := reader.CanI(context.Background(), "prod", engine.GVRDeployments, "api", verb); err != nil {
			t.Fatalf("CanI(%s) err = %v", verb, err)
		}
		if _, err := reader.CanI(context.Background(), "prod", engine.GVRDeployments, "api", verb); err != nil {
			t.Fatalf("second CanI(%s) err = %v", verb, err)
		}
		if got := sarCalls.Load() - before; got != 2 {
			t.Errorf("mutating verb %q made %d SAR calls for 2 checks, want 2 (no cache)", verb, got)
		}
	}

	// InformerReader embeds *DirectReader and must inherit uncached mutating CanI.
	infReader := k8s.NewInformerReader(&fakeClusterHelper{typed: typed}, dyn, "staging-gke", k8s.InformerOptions{
		MaxNamespaces: 2,
		SyncTimeout:   50 * time.Millisecond,
	})
	defer infReader.Close()

	allowPatch.Store(true)
	beforeInf := sarCalls.Load()
	infOK1, err := infReader.CanI(context.Background(), "prod", engine.GVRDeployments, "api", "patch")
	if err != nil || !infOK1 {
		t.Fatalf("InformerReader patch CanI #1 = (%v, %v), want (true, nil)", infOK1, err)
	}
	allowPatch.Store(false)
	infOK2, err := infReader.CanI(context.Background(), "prod", engine.GVRDeployments, "api", "patch")
	if err != nil || infOK2 {
		t.Fatalf("InformerReader patch CanI #2 = (%v, %v), want (false, nil)", infOK2, err)
	}
	if got := sarCalls.Load() - beforeInf; got != 2 {
		t.Fatalf("InformerReader patch CanI made %d SAR calls, want 2", got)
	}
}

func TestContextManagerEpochIncrementsAcrossRoundTripSwitch(t *testing.T) {
	t.Parallel()

	// KubeContextManager: A -> B -> A increments epoch twice; same-context & failed switches do not.
	km, err := k8s.NewKubeContextManager(writeKubeconfig(t, testKubeconfig), "dev-gke")
	if err != nil {
		t.Fatalf("NewKubeContextManager: %v", err)
	}
	defer km.Close()
	k8s.SetReaderBuilderForTest(km, func(name string) (engine.ClusterReader, error) {
		if name == "broken" {
			return nil, errors.New("synthetic broken build")
		}
		return &trackingReader{name: name}, nil
	})

	var kmEpoch engine.ContextEpochProvider = km
	if got := kmEpoch.ContextEpoch(); got != 0 {
		t.Fatalf("initial KubeContextManager epoch = %d, want 0", got)
	}
	// Same-context switch (even before lazy reader init) must NOT increment epoch.
	if _, err := km.SwitchContext("dev-gke"); err != nil {
		t.Fatalf("same-context SwitchContext(dev-gke): %v", err)
	}
	if got := kmEpoch.ContextEpoch(); got != 0 {
		t.Fatalf("same-context switch changed epoch to %d, want 0", got)
	}
	// Unknown & failed switches must NOT increment epoch.
	if _, err := km.SwitchContext("nonexistent"); err == nil {
		t.Fatalf("expected error on unknown context")
	}
	if _, err := km.SwitchContext("broken"); err == nil {
		t.Fatalf("expected error on broken context")
	}
	if got := kmEpoch.ContextEpoch(); got != 0 {
		t.Fatalf("failed switches changed epoch to %d, want 0", got)
	}
	// A -> B -> A increments epoch twice.
	if _, err := km.SwitchContext("prod-gke"); err != nil {
		t.Fatalf("SwitchContext(prod-gke): %v", err)
	}
	if got := kmEpoch.ContextEpoch(); got != 1 {
		t.Fatalf("epoch after A->B = %d, want 1", got)
	}
	if _, err := km.SwitchContext("dev-gke"); err != nil {
		t.Fatalf("SwitchContext(dev-gke): %v", err)
	}
	if got := kmEpoch.ContextEpoch(); got != 2 {
		t.Fatalf("epoch after A->B->A = %d, want 2", got)
	}

	// StaticContextManager: same monotonic epoch invariants.
	sm := k8s.NewStaticContextManager("dev-gke",
		k8s.StaticContext{Name: "dev-gke", Reader: &trackingReader{name: "dev"}},
		k8s.StaticContext{Name: "prod-gke", Reader: &trackingReader{name: "prod"}},
	)
	defer sm.Close()

	var smEpoch engine.ContextEpochProvider = sm
	if got := smEpoch.ContextEpoch(); got != 0 {
		t.Fatalf("initial StaticContextManager epoch = %d, want 0", got)
	}
	if _, err := sm.SwitchContext("dev-gke"); err != nil {
		t.Fatalf("static same-context switch: %v", err)
	}
	if got := smEpoch.ContextEpoch(); got != 0 {
		t.Fatalf("static same-context switch changed epoch to %d, want 0", got)
	}
	if _, err := sm.SwitchContext("ghost"); err == nil {
		t.Fatalf("expected error on unknown static context")
	}
	if got := smEpoch.ContextEpoch(); got != 0 {
		t.Fatalf("static unknown switch changed epoch to %d, want 0", got)
	}
	if _, err := sm.SwitchContext("prod-gke"); err != nil {
		t.Fatalf("static A->B: %v", err)
	}
	if _, err := sm.SwitchContext("dev-gke"); err != nil {
		t.Fatalf("static B->A: %v", err)
	}
	if got := smEpoch.ContextEpoch(); got != 2 {
		t.Fatalf("static epoch after A->B->A = %d, want 2", got)
	}
}

type hitlFakeReader struct {
	mu        sync.Mutex
	getFn     func(ctx context.Context, gvr engine.GVR, ns, name string) (*engine.ResourceDoc, error)
	listFn    func(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error)
	getCalls  int
	listCalls int
}

func (f *hitlFakeReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	return &engine.ServerCapabilities{ServerSideDryRun: true}, nil
}
func (f *hitlFakeReader) ResolveGVR(context.Context, string) (engine.GVR, error) {
	return engine.GVRDeployments, nil
}
func (f *hitlFakeReader) PreferredGVR(context.Context, ...engine.GVR) (engine.GVR, bool, error) {
	return engine.GVRDeployments, true, nil
}
func (f *hitlFakeReader) Get(ctx context.Context, gvr engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
	f.mu.Lock()
	f.getCalls++
	fn := f.getFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, gvr, ns, name)
	}
	return nil, engine.ErrNotFound
}
func (f *hitlFakeReader) List(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	f.mu.Lock()
	f.listCalls++
	fn := f.listFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, gvr, opts)
	}
	return nil, nil
}
func (f *hitlFakeReader) Describe(context.Context, engine.GVR, string, string) (string, error) {
	return "", nil
}
func (f *hitlFakeReader) PodLogs(context.Context, string, string, string, engine.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}
func (f *hitlFakeReader) Metrics(context.Context, string) (*engine.MetricsSnapshot, error) {
	return &engine.MetricsSnapshot{}, nil
}
func (f *hitlFakeReader) CanI(context.Context, string, engine.GVR, string, string) (bool, error) {
	return true, nil
}
func (f *hitlFakeReader) DryRunPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.PatchPreview, error) {
	return nil, nil
}
func (f *hitlFakeReader) ApplyPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.ResourceDoc, error) {
	return nil, nil
}
func (f *hitlFakeReader) Close() {}

func makePDBDoc(name string, selector any, hasSelector bool, disruptionsAllowed, currentHealthy, desiredHealthy, expectedPods int64) engine.ResourceDoc {
	const ns = "prod"
	spec := map[string]any{}
	if hasSelector {
		spec["selector"] = selector
	}
	return engine.ResourceDoc{
		Ref:  engine.ResourceRef{Group: "policy", Version: "v1", Resource: "poddisruptionbudgets", Namespace: ns, Name: name},
		Kind: "PodDisruptionBudget",
		Raw: map[string]any{
			"apiVersion": "policy/v1",
			"kind":       "PodDisruptionBudget",
			"metadata":   map[string]any{"name": name, "namespace": ns},
			"spec":       spec,
			"status": map[string]any{
				"disruptionsAllowed": disruptionsAllowed,
				"currentHealthy":     currentHealthy,
				"desiredHealthy":     desiredHealthy,
				"expectedPods":       expectedPods,
			},
		},
	}
}

func makeDeployDoc(ns, name string, matchLabels, tmplLabels map[string]any) *engine.ResourceDoc {
	return &engine.ResourceDoc{
		Ref:  engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: ns, Name: name},
		Kind: "Deployment",
		Raw: map[string]any{
			"apiVersion": "apps/v1",
			"kind":       "Deployment",
			"metadata":   map[string]any{"name": name, "namespace": ns},
			"spec": map[string]any{
				"selector": map[string]any{"matchLabels": matchLabels},
				"template": map[string]any{
					"metadata": map[string]any{"labels": tmplLabels},
				},
			},
		},
	}
}

func TestEvaluatePDBBlockersNonPodSkipAndFailClosedErrors(t *testing.T) {
	t.Parallel()

	// 1. Non-pod GVRs and cluster-scoped GVRs must fast-skip with zero List calls.
	skipReader := &hitlFakeReader{}
	for _, tc := range []struct {
		gvr engine.GVR
		ns  string
	}{
		{engine.GVRConfigMaps, "prod"},
		{engine.GVRServices, "prod"},
		{engine.GVRNodes, ""},
		{engine.GVRDeployments, ""}, // empty namespace -> cluster-scoped fast-skip
	} {
		warnings, blocked := k8s.EvaluatePDBBlockers(context.Background(), skipReader, tc.gvr, tc.ns, "target", "")
		if blocked || len(warnings) != 0 {
			t.Errorf("fast-skip %v ns=%q = (%v, %v), want (nil, false)", tc.gvr, tc.ns, warnings, blocked)
		}
	}
	if skipReader.listCalls != 0 || skipReader.getCalls != 0 {
		t.Fatalf("fast-skip must execute zero API calls, got list=%d get=%d", skipReader.listCalls, skipReader.getCalls)
	}

	// 2. ErrNotFound on PDB list -> API absent, zero blockers.
	notFoundReader := &hitlFakeReader{
		listFn: func(context.Context, engine.GVR, engine.ListOptions) ([]engine.ResourceDoc, error) {
			return nil, engine.ErrNotFound
		},
	}
	if w, b := k8s.EvaluatePDBBlockers(context.Background(), notFoundReader, engine.GVRDeployments, "prod", "api", ""); b || len(w) != 0 {
		t.Fatalf("ErrNotFound PDB list = (%v, %v), want (nil, false)", w, b)
	}

	// 3. ErrForbidden or generic API error on PDB list -> fail closed.
	for _, listErr := range []error{engine.ErrForbidden, errors.New("apiserver timeout")} {
		errReader := &hitlFakeReader{
			listFn: func(context.Context, engine.GVR, engine.ListOptions) ([]engine.ResourceDoc, error) {
				return nil, listErr
			},
		}
		w, b := k8s.EvaluatePDBBlockers(context.Background(), errReader, engine.GVRDeployments, "prod", "api", "")
		if !b || len(w) == 0 {
			t.Fatalf("PDB list error %v = (%v, %v), want blocked=true with degraded warning", listErr, w, b)
		}
	}

	// 4. matchLabels, matchExpressions, empty selector {}, nil/absent selector, and disruptionsAllowed > 0.
	selectorReader := &hitlFakeReader{
		getFn: func(_ context.Context, gvr engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
			return makeDeployDoc(ns, name,
				map[string]any{"app": "checkout"},
				map[string]any{"app": "checkout", "tier": "backend"},
			), nil
		},
		listFn: func(_ context.Context, gvr engine.GVR, _ engine.ListOptions) ([]engine.ResourceDoc, error) {
			if gvr == engine.GVRPodDisruptionBudgets {
				return []engine.ResourceDoc{
					// Matches via matchLabels + disruptionsAllowed == 0 -> BLOCK
					makePDBDoc("pdb-match-labels", map[string]any{
						"matchLabels": map[string]any{"app": "checkout"},
					}, true, 0, 2, 2, 2),
					// Matches via matchExpressions + disruptionsAllowed == 0 -> BLOCK
					makePDBDoc("pdb-match-expr", map[string]any{
						"matchExpressions": []any{
							map[string]any{"key": "tier", "operator": "In", "values": []any{"backend", "edge"}},
						},
					}, true, 0, 1, 1, 1),
					// Explicit empty selector {} matches all pods -> BLOCK
					makePDBDoc("pdb-empty-all", map[string]any{}, true, 0, 3, 3, 3),
					// Nil/absent selector matches nothing -> ignore
					makePDBDoc("pdb-nil-selector", nil, false, 0, 0, 0, 0),
					// Matching selector but disruptionsAllowed > 0 -> non-blocking
					makePDBDoc("pdb-healthy", map[string]any{
						"matchLabels": map[string]any{"app": "checkout"},
					}, true, 1, 3, 2, 3),
					// Non-matching selector -> ignore
					makePDBDoc("pdb-other-app", map[string]any{
						"matchLabels": map[string]any{"app": "billing"},
					}, true, 0, 1, 1, 1),
				}, nil
			}
			// Live pods empty (0-replica workload): must still match via spec.template.metadata.labels!
			return nil, nil
		},
	}
	warnings, blocked := k8s.EvaluatePDBBlockers(context.Background(), selectorReader, engine.GVRDeployments, "prod", "checkout", "")
	if !blocked || len(warnings) != 3 {
		t.Fatalf("expected 3 blocking PDB warnings on 0-replica template, got blocked=%v warnings=%v", blocked, warnings)
	}
	joined := strings.Join(warnings, "\n")
	for _, want := range []string{"pdb-match-labels", "pdb-match-expr", "pdb-empty-all", "disruptionsAllowed=0"} {
		if !strings.Contains(joined, want) {
			t.Errorf("warnings missing %q:\n%s", want, joined)
		}
	}
	for _, unwanted := range []string{"pdb-nil-selector", "pdb-healthy", "pdb-other-app"} {
		if strings.Contains(joined, unwanted) {
			t.Errorf("warnings unexpectedly contained %q:\n%s", unwanted, joined)
		}
	}

	// 5. Post-apply template labels trigger matching PDB even when pre-apply template lacked the label.
	postApplyReader := &hitlFakeReader{
		getFn: func(_ context.Context, _ engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
			return makeDeployDoc(ns, name, map[string]any{"app": "web"}, map[string]any{"app": "web"}), nil
		},
		listFn: func(_ context.Context, gvr engine.GVR, _ engine.ListOptions) ([]engine.ResourceDoc, error) {
			if gvr == engine.GVRPodDisruptionBudgets {
				return []engine.ResourceDoc{
					makePDBDoc("pdb-canary", map[string]any{
						"matchLabels": map[string]any{"canary": "true"},
					}, true, 0, 1, 1, 1),
				}, nil
			}
			return nil, nil
		},
	}
	postYAML := "apiVersion: apps/v1\nkind: Deployment\nspec:\n  template:\n    metadata:\n      labels:\n        app: web\n        canary: \"true\"\n"
	wPost, bPost := k8s.EvaluatePDBBlockers(context.Background(), postApplyReader, engine.GVRDeployments, "prod", "web", postYAML)
	if !bPost || len(wPost) != 1 || !strings.Contains(wPost[0], "pdb-canary") {
		t.Fatalf("postApplyYAML template label should match pdb-canary, got blocked=%v warnings=%v", bPost, wPost)
	}

	// 6. Live Pod match for Pod GVR and Pod Get failure fail-closed.
	podReader := &hitlFakeReader{
		getFn: func(_ context.Context, _ engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
			if name == "broken-pod" {
				return nil, errors.New("get pod failed")
			}
			return &engine.ResourceDoc{
				Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: ns, Name: name},
				Labels: map[string]string{"app": "db"},
			}, nil
		},
		listFn: func(_ context.Context, _ engine.GVR, _ engine.ListOptions) ([]engine.ResourceDoc, error) {
			return []engine.ResourceDoc{
				makePDBDoc("pdb-db", map[string]any{"matchLabels": map[string]any{"app": "db"}}, true, 0, 1, 1, 1),
			}, nil
		},
	}
	if w, b := k8s.EvaluatePDBBlockers(context.Background(), podReader, engine.GVRPods, "prod", "db-0", ""); !b || len(w) != 1 {
		t.Fatalf("direct pod target match = (%v, %v), want blocked=true", w, b)
	}
	if w, b := k8s.EvaluatePDBBlockers(context.Background(), podReader, engine.GVRPods, "prod", "broken-pod", ""); !b || len(w) == 0 {
		t.Fatalf("pod Get error with zero-budget PDB must fail closed, got (%v, %v)", w, b)
	}

	// 7. Malformed matchExpressions and List(pods) failure while zero-budget PDB exists -> fail closed.
	malformedReader := &hitlFakeReader{
		getFn: func(_ context.Context, _ engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
			return makeDeployDoc(ns, name, map[string]any{"app": "web"}, map[string]any{"app": "web"}), nil
		},
		listFn: func(_ context.Context, gvr engine.GVR, _ engine.ListOptions) ([]engine.ResourceDoc, error) {
			if gvr == engine.GVRPodDisruptionBudgets {
				return []engine.ResourceDoc{
					makePDBDoc("pdb-malformed", map[string]any{
						"matchExpressions": []any{
							map[string]any{"key": "tier", "operator": "BogusOp", "values": []any{"a"}},
						},
					}, true, 0, 1, 1, 1),
				}, nil
			}
			return nil, nil
		},
	}
	if w, b := k8s.EvaluatePDBBlockers(context.Background(), malformedReader, engine.GVRDeployments, "prod", "web", ""); !b || len(w) == 0 {
		t.Fatalf("malformed matchExpressions must fail closed, got (%v, %v)", w, b)
	}

	podListErrReader := &hitlFakeReader{
		getFn: func(_ context.Context, _ engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
			return makeDeployDoc(ns, name, map[string]any{"app": "web"}, map[string]any{"app": "web"}), nil
		},
		listFn: func(_ context.Context, gvr engine.GVR, _ engine.ListOptions) ([]engine.ResourceDoc, error) {
			if gvr == engine.GVRPodDisruptionBudgets {
				return []engine.ResourceDoc{
					makePDBDoc("pdb-other", map[string]any{"matchLabels": map[string]any{"app": "other"}}, true, 0, 1, 1, 1),
				}, nil
			}
			return nil, engine.ErrForbidden
		},
	}
	if w, b := k8s.EvaluatePDBBlockers(context.Background(), podListErrReader, engine.GVRDeployments, "prod", "web", ""); !b || len(w) == 0 {
		t.Fatalf("List(pods) error while zero-budget PDB exists must fail closed, got (%v, %v)", w, b)
	}

	// 8. Nil reader, live pods matched from Raw labels, Pod postApplyYAML labels, and malformed selector variants.
	if w, b := k8s.EvaluatePDBBlockers(context.Background(), nil, engine.GVRDeployments, "prod", "web", ""); !b || len(w) == 0 {
		t.Fatalf("nil reader must fail closed, got (%v, %v)", w, b)
	}
	livePodReader := &hitlFakeReader{
		getFn: func(_ context.Context, _ engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
			return makeDeployDoc(ns, name, map[string]any{"app": "web"}, map[string]any{"app": "web"}), nil
		},
		listFn: func(_ context.Context, gvr engine.GVR, _ engine.ListOptions) ([]engine.ResourceDoc, error) {
			if gvr == engine.GVRPodDisruptionBudgets {
				return []engine.ResourceDoc{
					makePDBDoc("pdb-live-only", map[string]any{"matchLabels": map[string]any{"role": "primary"}}, true, 0, 1, 1, 1),
				}, nil
			}
			return []engine.ResourceDoc{
				{
					Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "web-0"},
					Raw: map[string]any{
						"metadata": map[string]any{
							"name":      "web-0",
							"namespace": "prod",
							"labels":    map[string]any{"app": "web", "role": "primary"},
						},
					},
				},
			}, nil
		},
	}
	if w, b := k8s.EvaluatePDBBlockers(context.Background(), livePodReader, engine.GVRDeployments, "prod", "web", ""); !b || len(w) != 1 {
		t.Fatalf("live pod label from Raw should match pdb-live-only, got (%v, %v)", w, b)
	}

	podPostYAML := "metadata:\n  labels:\n    app: db\n"
	if w, b := k8s.EvaluatePDBBlockers(context.Background(), podReader, engine.GVRPods, "prod", "db-0", podPostYAML); !b || len(w) != 1 {
		t.Fatalf("Pod with postApplyYAML labels = (%v, %v), want blocked", w, b)
	}

	badSelectors := []any{
		"not-an-object",
		map[string]any{"matchLabels": "bad"},
		map[string]any{"matchLabels": map[string]any{"a": 123}},
		map[string]any{"matchExpressions": "bad"},
		map[string]any{"matchExpressions": []any{"bad"}},
		map[string]any{"matchExpressions": []any{map[string]any{"operator": "Exists"}}},
		map[string]any{"matchExpressions": []any{map[string]any{"key": "a"}}},
		map[string]any{"matchExpressions": []any{map[string]any{"key": "a", "operator": "In", "values": "bad"}}},
		map[string]any{"matchExpressions": []any{map[string]any{"key": "a", "operator": "In", "values": []any{42}}}},
	}
	for _, sel := range badSelectors {
		badSelReader := &hitlFakeReader{
			listFn: func(_ context.Context, _ engine.GVR, _ engine.ListOptions) ([]engine.ResourceDoc, error) {
				return []engine.ResourceDoc{makePDBDoc("pdb-bad", sel, true, 0, 1, 1, 1)}, nil
			},
		}
		if _, b := k8s.EvaluatePDBBlockers(context.Background(), badSelReader, engine.GVRDeployments, "prod", "web", ""); !b {
			t.Errorf("malformed selector %#v must fail closed", sel)
		}
	}
}

func TestWatchRolloutReadinessGenerationBarrierStrategiesZeroReplicasAndTransientErrors(t *testing.T) {
	t.Parallel()

	fastOpts := k8s.RolloutWatchOptions{Timeout: 80 * time.Millisecond, PollInterval: 5 * time.Millisecond}

	// 1. Non-workload GVR returns not-applicable immediately with zero Get calls.
	nonWorkReader := &hitlFakeReader{}
	stNA := k8s.WatchRolloutReadiness(context.Background(), nonWorkReader, engine.GVRConfigMaps, "prod", "cfg", 0, fastOpts, nil)
	if stNA.State != "not-applicable" || nonWorkReader.getCalls != 0 {
		t.Fatalf("ConfigMap WatchRolloutReadiness = (%+v, gets=%d), want not-applicable with 0 gets", stNA, nonWorkReader.getCalls)
	}

	// 2. Deployment generation barrier: stale Progressing=False on Poll #1 (observedGen < minGen)
	// must NOT falsely abort as degraded; Poll #2 waits for old replicas to drain; Poll #3 converges ready.
	var pollCount atomic.Int32
	var progressUpdates atomic.Int32
	deployReader := &hitlFakeReader{
		getFn: func(_ context.Context, _ engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
			n := pollCount.Add(1)
			switch n {
			case 1:
				// Stale generation 1 with old Progressing=False condition (pre-patch failure).
				return &engine.ResourceDoc{
					Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: ns, Name: name},
					Raw: map[string]any{
						"metadata": map[string]any{"generation": int64(2)},
						"spec":     map[string]any{}, // absent spec.replicas defaults to 1
						"status": map[string]any{
							"observedGeneration": int64(1),
							"replicas":           int64(1),
							"updatedReplicas":    int64(1),
							"availableReplicas":  int64(1),
							"conditions": []any{
								map[string]any{"type": "Progressing", "status": "False", "reason": "ProgressDeadlineExceeded"},
							},
						},
					},
				}, nil
			case 2:
				// Generation observed, but old pod still terminating (status.replicas=2 != updatedReplicas=1).
				return &engine.ResourceDoc{
					Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: ns, Name: name},
					Raw: map[string]any{
						"metadata": map[string]any{"generation": int64(2)},
						"spec":     map[string]any{}, // default 1
						"status": map[string]any{
							"observedGeneration":  int64(2),
							"replicas":            int64(2),
							"updatedReplicas":     int64(1),
							"readyReplicas":       int64(1),
							"availableReplicas":   int64(1),
							"unavailableReplicas": int64(0),
						},
					},
				}, nil
			default:
				return &engine.ResourceDoc{
					Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: ns, Name: name},
					Raw: map[string]any{
						"metadata": map[string]any{"generation": int64(2)},
						"spec":     map[string]any{}, // default 1
						"status": map[string]any{
							"observedGeneration":  int64(2),
							"replicas":            int64(1),
							"updatedReplicas":     int64(1),
							"readyReplicas":       int64(1),
							"availableReplicas":   int64(1),
							"unavailableReplicas": int64(0),
						},
					},
				}, nil
			}
		},
	}
	stDep := k8s.WatchRolloutReadiness(context.Background(), deployReader, engine.GVRDeployments, "prod", "api", 2, fastOpts, func(engine.RolloutStatus) {
		progressUpdates.Add(1)
	})
	if stDep.State != "ready" || stDep.DesiredReplicas != 1 || stDep.ObservedGen != 2 || pollCount.Load() < 3 {
		t.Fatalf("Deployment rollout = %+v (polls=%d), want ready after generation barrier & replica drain", stDep, pollCount.Load())
	}
	if progressUpdates.Load() == 0 {
		t.Errorf("expected onProgress callback to fire during rollout")
	}

	// 3. Deployment degraded after generation barrier (ReplicaFailure=True).
	degradedDepReader := &hitlFakeReader{
		getFn: func(_ context.Context, _ engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
			return &engine.ResourceDoc{
				Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: ns, Name: name},
				Raw: map[string]any{
					"metadata": map[string]any{"generation": int64(4)},
					"spec":     map[string]any{"replicas": int64(2)},
					"status": map[string]any{
						"observedGeneration": int64(4),
						"conditions": []any{
							map[string]any{"type": "ReplicaFailure", "status": "True", "message": "quota exceeded"},
						},
					},
				},
			}, nil
		},
	}
	stDeg := k8s.WatchRolloutReadiness(context.Background(), degradedDepReader, engine.GVRDeployments, "prod", "api", 4, fastOpts, nil)
	if stDeg.State != "degraded" || !strings.Contains(stDeg.Message, "quota exceeded") {
		t.Fatalf("expected degraded Deployment on ReplicaFailure=True, got %+v", stDeg)
	}

	// 4. Deployment desired == 0 must wait until status.replicas == 0.
	var zeroPolls atomic.Int32
	zeroDepReader := &hitlFakeReader{
		getFn: func(_ context.Context, _ engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
			rem := int64(1)
			if zeroPolls.Add(1) >= 2 {
				rem = 0
			}
			return &engine.ResourceDoc{
				Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: ns, Name: name},
				Raw: map[string]any{
					"metadata": map[string]any{"generation": int64(3)},
					"spec":     map[string]any{"replicas": int64(0)},
					"status": map[string]any{
						"observedGeneration": int64(3),
						"replicas":           rem,
						"updatedReplicas":    int64(0),
						"availableReplicas":  int64(0),
					},
				},
			}, nil
		},
	}
	stZero := k8s.WatchRolloutReadiness(context.Background(), zeroDepReader, engine.GVRDeployments, "prod", "worker", 3, fastOpts, nil)
	if stZero.State != "ready" || zeroPolls.Load() < 2 {
		t.Fatalf("desired=0 Deployment = %+v (polls=%d), want ready only after status.replicas==0", stZero, zeroPolls.Load())
	}

	// 5. StatefulSet: RollingUpdate with partition > 0 (must NOT require currentRevision == updateRevision),
	// RollingUpdate with partition == 0 (requires revision match), and OnDelete.
	stsPartitionReader := &hitlFakeReader{
		getFn: func(_ context.Context, _ engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
			return &engine.ResourceDoc{
				Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "statefulsets", Namespace: ns, Name: name},
				Raw: map[string]any{
					"metadata": map[string]any{"generation": int64(5)},
					"spec": map[string]any{
						"replicas": int64(4),
						"updateStrategy": map[string]any{
							"type":          "RollingUpdate",
							"rollingUpdate": map[string]any{"partition": int64(2)},
						},
					},
					"status": map[string]any{
						"observedGeneration": int64(5),
						"replicas":           int64(4),
						"readyReplicas":      int64(4),
						"updatedReplicas":    int64(2),
						"currentRevision":    "rev-1",
						"updateRevision":     "rev-2",
					},
				},
			}, nil
		},
	}
	if st := k8s.WatchRolloutReadiness(context.Background(), stsPartitionReader, engine.GVRStatefulSets, "prod", "db", 5, fastOpts, nil); st.State != "ready" {
		t.Fatalf("StatefulSet partition=2 should be ready with 2/4 updated and mismatched revisions, got %+v", st)
	}

	stsOnDeleteReader := &hitlFakeReader{
		getFn: func(_ context.Context, _ engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
			return &engine.ResourceDoc{
				Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "statefulsets", Namespace: ns, Name: name},
				Raw: map[string]any{
					"metadata": map[string]any{"generation": int64(2)},
					"spec": map[string]any{
						"replicas":       int64(3),
						"updateStrategy": map[string]any{"type": "OnDelete"},
					},
					"status": map[string]any{
						"observedGeneration": int64(2),
						"replicas":           int64(3),
						"readyReplicas":      int64(3),
						"updatedReplicas":    int64(0),
					},
				},
			}, nil
		},
	}
	if st := k8s.WatchRolloutReadiness(context.Background(), stsOnDeleteReader, engine.GVRStatefulSets, "prod", "db", 2, fastOpts, nil); st.State != "ready" {
		t.Fatalf("StatefulSet OnDelete should be ready when readyReplicas>=desired, got %+v", st)
	}

	var stsRevPolls atomic.Int32
	stsRevReader := &hitlFakeReader{
		getFn: func(_ context.Context, _ engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
			curRev := "rev-1"
			if stsRevPolls.Add(1) >= 2 {
				curRev = "rev-2"
			}
			return &engine.ResourceDoc{
				Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "statefulsets", Namespace: ns, Name: name},
				Raw: map[string]any{
					"metadata": map[string]any{"generation": int64(3)},
					"spec":     map[string]any{"replicas": int64(2)},
					"status": map[string]any{
						"observedGeneration": int64(3),
						"replicas":           int64(2),
						"readyReplicas":      int64(2),
						"updatedReplicas":    int64(2),
						"currentRevision":    curRev,
						"updateRevision":     "rev-2",
					},
				},
			}, nil
		},
	}
	if st := k8s.WatchRolloutReadiness(context.Background(), stsRevReader, engine.GVRStatefulSets, "prod", "db", 3, fastOpts, nil); st.State != "ready" || stsRevPolls.Load() < 2 {
		t.Fatalf("StatefulSet RollingUpdate partition=0 must wait for revision match, got %+v polls=%d", st, stsRevPolls.Load())
	}

	// 6. DaemonSet: OnDelete ready immediately after gen barrier; RollingUpdate waits for updated+available+0 unavailable.
	dsOnDeleteReader := &hitlFakeReader{
		getFn: func(_ context.Context, _ engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
			return &engine.ResourceDoc{
				Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "daemonsets", Namespace: ns, Name: name},
				Raw: map[string]any{
					"metadata": map[string]any{"generation": int64(2)},
					"spec":     map[string]any{"updateStrategy": map[string]any{"type": "OnDelete"}},
					"status": map[string]any{
						"observedGeneration":     int64(2),
						"desiredNumberScheduled": int64(4),
						"updatedNumberScheduled": int64(0),
					},
				},
			}, nil
		},
	}
	if st := k8s.WatchRolloutReadiness(context.Background(), dsOnDeleteReader, engine.GVRDaemonSets, "kube-system", "agent", 2, fastOpts, nil); st.State != "ready" {
		t.Fatalf("DaemonSet OnDelete should be ready after generation barrier, got %+v", st)
	}

	var dsPolls atomic.Int32
	dsRollReader := &hitlFakeReader{
		getFn: func(_ context.Context, _ engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
			unavail := int64(1)
			avail := int64(2)
			if dsPolls.Add(1) >= 2 {
				unavail = 0
				avail = 3
			}
			return &engine.ResourceDoc{
				Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "daemonsets", Namespace: ns, Name: name},
				Raw: map[string]any{
					"metadata": map[string]any{"generation": int64(2)},
					"spec":     map[string]any{"updateStrategy": map[string]any{"type": "RollingUpdate"}},
					"status": map[string]any{
						"observedGeneration":     int64(2),
						"desiredNumberScheduled": int64(3),
						"updatedNumberScheduled": int64(3),
						"numberReady":            avail,
						"numberAvailable":        avail,
						"numberUnavailable":      unavail,
					},
				},
			}, nil
		},
	}
	if st := k8s.WatchRolloutReadiness(context.Background(), dsRollReader, engine.GVRDaemonSets, "kube-system", "agent", 2, fastOpts, nil); st.State != "ready" || dsPolls.Load() < 2 {
		t.Fatalf("DaemonSet RollingUpdate = %+v polls=%d, want ready on poll 2", st, dsPolls.Load())
	}

	// 7. Transient 5xx/429 errors retry until timed-out, while permanent ErrNotFound/ErrForbidden return degraded.
	var transientCalls atomic.Int32
	transientReader := &hitlFakeReader{
		getFn: func(context.Context, engine.GVR, string, string) (*engine.ResourceDoc, error) {
			transientCalls.Add(1)
			return nil, errors.New("503 service unavailable")
		},
	}
	stTO := k8s.WatchRolloutReadiness(context.Background(), transientReader, engine.GVRDeployments, "prod", "api", 1, k8s.RolloutWatchOptions{
		Timeout:      25 * time.Millisecond,
		PollInterval: 5 * time.Millisecond,
	}, nil)
	if stTO.State != "timed-out" || transientCalls.Load() < 2 {
		t.Fatalf("transient errors should retry until timed-out, got %+v calls=%d", stTO, transientCalls.Load())
	}

	for _, permErr := range []error{engine.ErrNotFound, engine.ErrForbidden} {
		permReader := &hitlFakeReader{
			getFn: func(context.Context, engine.GVR, string, string) (*engine.ResourceDoc, error) {
				return nil, permErr
			},
		}
		stPerm := k8s.WatchRolloutReadiness(context.Background(), permReader, engine.GVRDeployments, "prod", "api", 1, fastOpts, nil)
		if stPerm.State != "degraded" {
			t.Fatalf("permanent error %v = %+v, want degraded", permErr, stPerm)
		}
	}

	// 8. Context cancellation stops promptly and returns State="cancelled".
	cancelCtx, cancel := context.WithCancel(context.Background())
	var cancelPolls atomic.Int32
	cancelReader := &hitlFakeReader{
		getFn: func(_ context.Context, _ engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
			if cancelPolls.Add(1) == 2 {
				cancel()
			}
			return &engine.ResourceDoc{
				Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: ns, Name: name},
				Raw: map[string]any{
					"metadata": map[string]any{"generation": int64(2)},
					"spec":     map[string]any{"replicas": int64(3)},
					"status": map[string]any{
						"observedGeneration": int64(2),
						"replicas":           int64(3),
						"updatedReplicas":    int64(1),
						"availableReplicas":  int64(1),
					},
				},
			}, nil
		},
	}
	stCancel := k8s.WatchRolloutReadiness(cancelCtx, cancelReader, engine.GVRDeployments, "prod", "api", 2, k8s.RolloutWatchOptions{
		Timeout:      2 * time.Second,
		PollInterval: 5 * time.Millisecond,
	}, nil)
	if stCancel.State != "cancelled" || !strings.Contains(stCancel.Message, "patch remains applied") {
		t.Fatalf("cancelled rollout = %+v, want State=cancelled with patch-remains-applied message", stCancel)
	}

	// 9. Nil reader, pre-expired deadline, Progressing=False with reason+message, default RolloutWatchOptions, and float64/int JSON numbers.
	if stNil := k8s.WatchRolloutReadiness(context.Background(), nil, engine.GVRDeployments, "prod", "api", 1, fastOpts, nil); stNil.State != "degraded" {
		t.Fatalf("nil reader rollout = %+v, want degraded", stNil)
	}
	expiredCtx, expCancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer expCancel()
	if stExp := k8s.WatchRolloutReadiness(expiredCtx, deployReader, engine.GVRDeployments, "prod", "api", 1, fastOpts, nil); stExp.State != "timed-out" {
		t.Fatalf("expired parent ctx rollout = %+v, want timed-out", stExp)
	}

	progFalseReader := &hitlFakeReader{
		getFn: func(_ context.Context, _ engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
			return &engine.ResourceDoc{
				Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: ns, Name: name},
				Raw: map[string]any{
					"metadata": map[string]any{"generation": float64(2)},
					"spec":     map[string]any{"replicas": int64(math.MaxInt32) + 5},
					"status": map[string]any{
						"observedGeneration": float64(2),
						"updatedReplicas":    int64(math.MinInt32) - 5,
						"readyReplicas":      int(2),
						"conditions": []any{
							map[string]any{"type": "Progressing", "status": "False", "reason": "ProgressDeadlineExceeded", "message": "exceeded 600s"},
						},
					},
				},
			}, nil
		},
	}
	if stPF := k8s.WatchRolloutReadiness(context.Background(), progFalseReader, engine.GVRDeployments, "prod", "api", 2, k8s.RolloutWatchOptions{}, nil); stPF.State != "degraded" || !strings.Contains(stPF.Message, "ProgressDeadlineExceeded") || stPF.DesiredReplicas != math.MaxInt32 || stPF.UpdatedReplicas != math.MinInt32 {
		t.Fatalf("Progressing=False with default opts = %+v, want degraded with clamped int32 bounds", stPF)
	}
}
