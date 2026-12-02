package graph_test

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/graph"
)

type graphFakeReader struct {
	docs map[engine.GVR][]engine.ResourceDoc
}

func (f *graphFakeReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	return &engine.ServerCapabilities{EndpointSlices: true}, nil
}
func (f *graphFakeReader) ResolveGVR(context.Context, string) (engine.GVR, error) {
	return engine.GVRPods, nil
}
func (f *graphFakeReader) PreferredGVR(_ context.Context, candidates ...engine.GVR) (engine.GVR, bool, error) {
	for _, c := range candidates {
		if _, ok := f.docs[c]; ok {
			return c, true, nil
		}
	}
	return engine.GVR{}, false, nil
}
func (f *graphFakeReader) Get(context.Context, engine.GVR, string, string) (*engine.ResourceDoc, error) {
	return nil, io.EOF
}
func (f *graphFakeReader) List(_ context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	var out []engine.ResourceDoc
	for _, d := range f.docs[gvr] {
		if opts.Namespace == "" || d.Ref.Namespace == opts.Namespace {
			out = append(out, d)
		}
	}
	return out, nil
}
func (f *graphFakeReader) Describe(context.Context, engine.GVR, string, string) (string, error) {
	return "", nil
}
func (f *graphFakeReader) PodLogs(context.Context, string, string, string, engine.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}
func (f *graphFakeReader) Metrics(context.Context, string) (*engine.MetricsSnapshot, error) {
	return &engine.MetricsSnapshot{}, nil
}
func (f *graphFakeReader) CanI(context.Context, string, engine.GVR, string, string) (bool, error) {
	return true, nil
}
func (f *graphFakeReader) DryRunPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.PatchPreview, error) {
	return nil, nil
}
func (f *graphFakeReader) ApplyPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.ResourceDoc, error) {
	return nil, nil
}
func (f *graphFakeReader) Close() {}

func TestBlastRadiusGraphPreservesZeroEndpointServiceAndMissingSecret(t *testing.T) {
	t.Parallel()

	reader := &graphFakeReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRIngresses: {
				{
					APIVersion: "networking.k8s.io/v1",
					Kind:       "Ingress",
					Ref:        engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses", Namespace: "prod", Name: "web"},
					Raw: map[string]any{
						"spec": map[string]any{
							"rules": []any{
								map[string]any{
									"http": map[string]any{
										"paths": []any{
											map[string]any{
												"backend": map[string]any{
													"service": map[string]any{"name": "payments-svc"},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			engine.GVRServices: {
				{
					APIVersion: "v1",
					Kind:       "Service",
					Ref:        engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "payments-svc"},
					Raw: map[string]any{
						"spec": map[string]any{"selector": map[string]any{"app": "payments"}},
					},
				},
			},
			engine.GVREndpointSlices: {
				{
					APIVersion: "discovery.k8s.io/v1",
					Kind:       "EndpointSlice",
					Ref:        engine.ResourceRef{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices", Namespace: "prod", Name: "payments-svc-xyz"},
					Labels:     map[string]string{"kubernetes.io/service-name": "payments-svc"},
					Raw: map[string]any{
						"endpoints": []any{}, // 0 ready endpoints!
					},
				},
			},
			engine.GVRDeployments: {
				{
					APIVersion: "apps/v1",
					Kind:       "Deployment",
					Ref:        engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "payments"},
					Raw: map[string]any{
						"spec": map[string]any{
							"replicas": int64(2),
							"selector": map[string]any{"matchLabels": map[string]any{"app": "payments"}},
						},
					},
				},
			},
			engine.GVRPods: {
				{
					APIVersion: "v1",
					Kind:       "Pod",
					Ref:        engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "payments-pod-1"},
					Labels:     map[string]string{"app": "payments"},
					OwnerRefs:  []engine.OwnerRef{{Kind: "Deployment", Name: "payments"}},
					Raw: map[string]any{
						"spec": map[string]any{
							"nodeName": "node-1",
							"volumes": []any{
								map[string]any{
									"name":   "creds",
									"secret": map[string]any{"secretName": "db-creds"},
								},
							},
						},
						"status": map[string]any{"phase": "Pending"},
					},
				},
			},
			engine.GVRPodDisruptionBudgets: {
				{
					APIVersion: "policy/v1",
					Kind:       "PodDisruptionBudget",
					Ref:        engine.ResourceRef{Group: "policy", Version: "v1", Resource: "poddisruptionbudgets", Namespace: "prod", Name: "payments-pdb"},
					Raw: map[string]any{
						"spec":   map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "payments"}}},
						"status": map[string]any{"disruptionsAllowed": int64(0)},
					},
				},
			},
		},
	}

	g, err := graph.NewBuilder(reader).Build(context.Background(), "prod")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	// TopDown from Ingress/prod/web must include 0-endpoint Service, Deployment, Pod, and missing Secret
	top := g.TopDown(engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses", Namespace: "prod", Name: "web"})
	if top.Direction != "top-down" {
		t.Fatalf("Direction = %q, want top-down", top.Direction)
	}
	foundZeroEPSvc := false
	foundMissingSecret := false
	for _, n := range top.Nodes {
		if n.Ref.Name == "payments-svc" && n.ZeroEndpoints {
			foundZeroEPSvc = true
		}
		if n.Ref.Name == "db-creds" && n.Missing {
			foundMissingSecret = true
		}
	}
	if !foundZeroEPSvc {
		t.Errorf("expected 0-endpoint Service payments-svc preserved in TopDown nodes: %+v", top.Nodes)
	}
	if !foundMissingSecret {
		t.Errorf("expected missing Secret db-creds preserved in TopDown nodes: %+v", top.Nodes)
	}
	if len(top.PDBBlockers) == 0 {
		t.Errorf("expected PDB blocker payments-pdb to be reported")
	}

	// BottomUp from missing Secret db-creds must traverse upward to Pod -> Deployment -> Service -> Ingress
	bot := g.BottomUp(engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "db-creds"})
	if bot.Direction != "bottom-up" {
		t.Fatalf("Direction = %q, want bottom-up", bot.Direction)
	}
	names := make(map[string]bool)
	for _, a := range bot.Affected {
		names[a.Name] = true
	}
	for _, want := range []string{"payments-pod-1", "payments", "payments-svc", "web"} {
		if !names[want] {
			t.Errorf("BottomUp(db-creds) missing affected consumer %q; got %+v", want, bot.Affected)
		}
	}
}

func TestBlastRadiusGraphHPAReplicaSetPVCConfigMapAndDanglingIngress(t *testing.T) {
	t.Parallel()

	reader := &graphFakeReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRIngresses: {
				{
					APIVersion: "networking.k8s.io/v1", Kind: "Ingress",
					Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses", Namespace: "prod", Name: "dangling-ing"},
					Raw: map[string]any{
						"spec": map[string]any{
							"rules": []any{
								map[string]any{"http": map[string]any{"paths": []any{map[string]any{"backend": map[string]any{"service": map[string]any{"name": "ghost-svc"}}}}}},
							},
						},
					},
				},
			},
			engine.GVRDeployments: {
				{
					APIVersion: "apps/v1", Kind: "Deployment",
					Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"},
				},
			},
			engine.GVRReplicaSets: {
				{
					APIVersion: "apps/v1", Kind: "ReplicaSet",
					Ref:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "replicasets", Namespace: "prod", Name: "api-rs1"},
					OwnerRefs: []engine.OwnerRef{{Kind: "Deployment", Name: "api"}},
				},
			},
			engine.GVRPods: {
				{
					APIVersion: "v1", Kind: "Pod",
					Ref:       engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-rs1-pod1"},
					OwnerRefs: []engine.OwnerRef{{Kind: "ReplicaSet", Name: "api-rs1"}},
					Raw: map[string]any{
						"spec": map[string]any{
							"volumes": []any{
								map[string]any{"name": "cfg", "configMap": map[string]any{"name": "app-cm"}},
								map[string]any{"name": "vol", "persistentVolumeClaim": map[string]any{"claimName": "app-pvc"}},
							},
							"containers": []any{
								map[string]any{
									"name": "app",
									"env":  []any{map[string]any{"name": "API_KEY", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "env-sec"}}}},
								},
							},
						},
					},
				},
			},
			engine.GVRHorizontalPodAutoscalers: {
				{
					APIVersion: "autoscaling/v2", Kind: "HorizontalPodAutoscaler",
					Ref: engine.ResourceRef{Group: "autoscaling", Version: "v2", Resource: "horizontalpodautoscalers", Namespace: "prod", Name: "api-hpa"},
					Raw: map[string]any{"spec": map[string]any{"scaleTargetRef": map[string]any{"kind": "Deployment", "name": "api"}}},
				},
			},
		},
	}

	g, err := graph.NewBuilder(reader).Build(context.Background(), "prod")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	ingView := g.TopDown(engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses", Namespace: "prod", Name: "dangling-ing"})
	if len(ingView.Nodes) < 2 {
		t.Errorf("expected dangling Ingress -> missing ghost-svc edge, got %+v", ingView.Nodes)
	}
	hpaView := g.TopDown(engine.ResourceRef{Group: "autoscaling", Version: "v2", Resource: "horizontalpodautoscalers", Namespace: "prod", Name: "api-hpa"})
	if len(hpaView.Affected) < 4 {
		t.Errorf("expected HPA -> Deploy -> RS -> Pod -> CM/PVC/Secret chain, got %+v", hpaView.Affected)
	}
	if _, err := graph.NewBuilder(nil).Build(context.Background(), "prod"); err == nil {
		t.Errorf("expected error for nil reader")
	}
}

func TestNetworkPolicyHTTPRouteOverviewAndNetworkOverview(t *testing.T) {
	t.Parallel()

	reader := &graphFakeReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRHTTPRoutes: {
				{
					APIVersion: "gateway.networking.k8s.io/v1",
					Kind:       "HTTPRoute",
					Ref:        engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes", Namespace: "payments", Name: "pay-route"},
					Raw: map[string]any{
						"spec": map[string]any{
							"rules": []any{
								map[string]any{
									"backendRefs": []any{
										map[string]any{"name": "pay-svc"},
										map[string]any{"name": "missing-backend"},
									},
								},
							},
						},
					},
				},
			},
			engine.GVRServices: {
				{
					APIVersion: "v1", Kind: "Service",
					Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "payments", Name: "pay-svc"},
					Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"app": "pay"}}},
				},
			},
			engine.GVRPods: {
				{
					APIVersion: "v1", Kind: "Pod",
					Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "pay-0"},
					Labels: map[string]string{"app": "pay"},
				},
			},
			engine.GVRNetworkPolicies: {
				{
					APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy",
					Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies", Namespace: "payments", Name: "deny-all-egress"},
					Raw: map[string]any{
						"spec": map[string]any{
							"podSelector": map[string]any{"matchLabels": map[string]any{"app": "pay"}},
							"policyTypes": []any{"Egress"},
						},
					},
				},
				{
					APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy",
					Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies", Namespace: "payments", Name: "allow-ingress"},
					Raw: map[string]any{
						"spec": map[string]any{
							"podSelector": map[string]any{"matchLabels": map[string]any{"app": "pay"}},
							"policyTypes": []any{"Ingress"},
							"ingress":     []any{map[string]any{}},
						},
					},
				},
			},
		},
	}

	g, err := graph.NewBuilder(reader).Build(context.Background(), "payments")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	ov := g.Overview("payments")
	if ov == nil || ov.Root.Name == "" || len(ov.Nodes) == 0 || len(ov.Edges) == 0 {
		t.Fatalf("unexpected Overview: %+v", ov)
	}

	netOv := g.NetworkOverview("payments")
	if netOv == nil || len(netOv.Edges) == 0 {
		t.Fatalf("unexpected NetworkOverview: %+v", netOv)
	}
	var sawRoute, sawDeny, sawAllow bool
	for _, e := range netOv.Edges {
		if strings.Contains(e.From, "httproutes/") && strings.Contains(e.To, "services/") && e.Relation == "routes-to" {
			sawRoute = true
		}
		if strings.Contains(e.From, "deny-all-egress") && strings.Contains(e.To, "pods/payments/pay-0") && e.Relation == "default-deny-egress" && e.Broken {
			sawDeny = true
		}
		if strings.Contains(e.From, "allow-ingress") && strings.Contains(e.To, "pods/payments/pay-0") && e.Relation == "allows-traffic" && !e.Broken {
			sawAllow = true
		}
	}
	if !sawRoute || !sawDeny || !sawAllow {
		t.Fatalf("missing expected L7/NetPol edges (route=%v deny=%v allow=%v): %+v", sawRoute, sawDeny, sawAllow, netOv.Edges)
	}

	emptyG, err := graph.NewBuilder(&graphFakeReader{}).Build(context.Background(), "empty")
	if err != nil {
		t.Fatalf("empty Build: %v", err)
	}
	if emptyOv := emptyG.Overview("empty"); emptyOv == nil || emptyOv.Root.Namespace != "empty" {
		t.Fatalf("unexpected empty Overview: %+v", emptyOv)
	}
	if emptyNet := emptyG.NetworkOverview("empty"); emptyNet == nil || emptyNet.Root.Namespace != "empty" {
		t.Fatalf("unexpected empty NetworkOverview: %+v", emptyNet)
	}
}
