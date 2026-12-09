package graph_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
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

func TestBlastRadiusGraphDPv2FQDNNetworkPolicyAndAnetdOutage(t *testing.T) {
	t.Parallel()

	reader := &graphFakeReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRNodes: {
				{
					APIVersion: "v1", Kind: "Node",
					Ref: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "gke-node-1"},
				},
				{
					APIVersion: "v1", Kind: "Node",
					Ref: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "gke-node-2"},
				},
			},
			engine.GVRPods: {
				{
					APIVersion: "v1", Kind: "Pod",
					Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "payments-1"},
					Labels: map[string]string{"app": "payments"},
					Raw: map[string]any{
						"spec": map[string]any{"nodeName": "gke-node-1"},
					},
				},
				{
					APIVersion: "v1", Kind: "Pod",
					Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "web-1"},
					Labels: map[string]string{"app": "web"},
					Raw: map[string]any{
						"spec": map[string]any{"nodeName": "gke-node-2"},
					},
				},
				{
					APIVersion: "v1", Kind: "Pod",
					Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "kube-system", Name: "anetd-node1"},
					Labels: map[string]string{"k8s-app": "anetd"},
					Raw: map[string]any{
						"spec": map[string]any{"nodeName": "gke-node-1"},
						"status": map[string]any{
							"phase": "Running",
							"containerStatuses": []any{
								map[string]any{
									"name":         "cilium-agent",
									"ready":        false,
									"restartCount": int64(5),
									"state":        map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff"}},
								},
							},
						},
					},
				},
				{
					APIVersion: "v1", Kind: "Pod",
					Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "kube-system", Name: "anetd-node2"},
					Labels: map[string]string{"k8s-app": "anetd"},
					Raw: map[string]any{
						"spec": map[string]any{"nodeName": "gke-node-2"},
						"status": map[string]any{
							"phase": "Running",
							"containerStatuses": []any{
								map[string]any{"name": "cilium-agent", "ready": true, "restartCount": int64(0)},
							},
						},
					},
				},
				{
					APIVersion: "v1", Kind: "Pod",
					Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "kube-system", Name: "coredns-1"},
					Labels: map[string]string{"k8s-app": "kube-dns"},
					Raw: map[string]any{
						"spec":   map[string]any{"nodeName": "gke-node-2"},
						"status": map[string]any{"phase": "Running"},
					},
				},
			},
			engine.GVRFQDNNetworkPoliciesV1Alpha1: {
				{
					APIVersion: "networking.gke.io/v1alpha1", Kind: "FQDNNetworkPolicy",
					Ref: engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha1", Resource: "fqdnnetworkpolicies", Namespace: "prod", Name: "payments-egress"},
					Raw: map[string]any{
						"spec": map[string]any{
							"podSelector": map[string]any{"matchLabels": map[string]any{"app": "payments"}},
							"egress": []any{
								map[string]any{
									"to":    []any{map[string]any{"fqdns": []any{"api.stripe.com"}}},
									"ports": []any{map[string]any{"protocol": "TCP", "port": int64(443)}},
								},
							},
						},
					},
				},
				{
					APIVersion: "networking.gke.io/v1alpha1", Kind: "FQDNNetworkPolicy",
					Ref: engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha1", Resource: "fqdnnetworkpolicies", Namespace: "prod", Name: "web-egress"},
					Raw: map[string]any{
						"spec": map[string]any{
							"podSelector": map[string]any{"matchLabels": map[string]any{"app": "web"}},
							"egress": []any{
								map[string]any{
									"to":    []any{map[string]any{"fqdns": []any{"example.com"}}},
									"ports": []any{map[string]any{"protocol": "TCP", "port": int64(443)}},
								},
								map[string]any{
									"to":    []any{map[string]any{"fqdns": []any{"kube-dns.kube-system.svc.cluster.local"}}},
									"ports": []any{map[string]any{"protocol": "UDP", "port": int64(53)}},
								},
							},
						},
					},
				},
			},
		},
	}

	g, err := graph.NewBuilder(reader).Build(context.Background(), "prod")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	// BottomUp from Node gke-node-1 must connect both workload pod payments-1 and broken anetd-node1.
	nodeBot := g.BottomUp(engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "gke-node-1"})
	var sawBrokenDatapath bool
	for _, e := range nodeBot.Edges {
		if e.From == "pods/kube-system/anetd-node1" && e.To == "nodes/gke-node-1" && e.Relation == "datapath-on" && e.Broken {
			sawBrokenDatapath = true
		}
	}
	if !sawBrokenDatapath {
		t.Fatalf("expected broken datapath-on edge from anetd-node1 to gke-node-1, got %+v", nodeBot.Edges)
	}
	affectedNames := make(map[string]bool)
	for _, a := range nodeBot.Affected {
		affectedNames[a.Name] = true
	}
	if !affectedNames["payments-1"] || !affectedNames["anetd-node1"] {
		t.Fatalf("BottomUp(gke-node-1) missing payments-1 or anetd-node1, got %+v", nodeBot.Affected)
	}

	// NetworkOverview must include FQDNNetworkPolicy edges (missing-coredns-egress & allows-fqdn-egress)
	// and datapath-on edges (and must NOT include non-anetd kube-system coredns-1).
	netOv := g.NetworkOverview("prod")
	var sawMissingDNS, sawAllowsFQDN, sawAnetd1, sawAnetd2 bool
	for _, e := range netOv.Edges {
		if e.From == "fqdnnetworkpolicies/prod/payments-egress" && e.To == "pods/prod/payments-1" && e.Relation == "missing-coredns-egress" && e.Broken {
			sawMissingDNS = true
		}
		if e.From == "fqdnnetworkpolicies/prod/web-egress" && e.To == "pods/prod/web-1" && e.Relation == "allows-fqdn-egress" && !e.Broken {
			sawAllowsFQDN = true
		}
		if e.From == "pods/kube-system/anetd-node1" && e.To == "nodes/gke-node-1" && e.Relation == "datapath-on" && e.Broken {
			sawAnetd1 = true
		}
		if e.From == "pods/kube-system/anetd-node2" && e.To == "nodes/gke-node-2" && e.Relation == "datapath-on" && !e.Broken {
			sawAnetd2 = true
		}
	}
	if !sawMissingDNS || !sawAllowsFQDN || !sawAnetd1 || !sawAnetd2 {
		t.Fatalf("NetworkOverview missing expected DPv2 edges (missingDNS=%v allowsFQDN=%v anetd1=%v anetd2=%v): %+v",
			sawMissingDNS, sawAllowsFQDN, sawAnetd1, sawAnetd2, netOv.Edges)
	}
	for _, n := range netOv.Nodes {
		if n.Ref.Name == "coredns-1" {
			t.Fatalf("NetworkOverview unexpectedly included non-anetd kube-system pod coredns-1: %+v", n)
		}
	}
}

type flowFakeReader struct {
	*graphFakeReader
	mu      sync.Mutex
	snap    *engine.FlowSnapshot
	flowErr error
}

func (f *flowFakeReader) GetFlows(_ context.Context, _ engine.FlowQuery) (*engine.FlowSnapshot, error) {
	f.mu.Lock()
	snap, err := f.snap, f.flowErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return snap, nil
}

func TestBlastRadiusGraphRuntimeFlowAndFQDNOverlayBounded(t *testing.T) {
	t.Parallel()

	base := &graphFakeReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRPods: {
				{
					APIVersion: "v1", Kind: "Pod",
					Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-0"},
					Labels: map[string]string{"app": "api"},
				},
			},
			engine.GVRServices: {
				{
					APIVersion: "v1", Kind: "Service",
					Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "db-svc"},
				},
			},
			engine.GVRNetworkPolicies: {
				{
					APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy",
					Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies", Namespace: "prod", Name: "allow-dns"},
					Raw: map[string]any{
						"spec": map[string]any{
							"podSelector": map[string]any{"matchLabels": map[string]any{"app": "api"}},
							"policyTypes": []any{"Egress"},
							"egress": []any{
								map[string]any{"ports": []any{map[string]any{"protocol": "UDP", "port": int64(53)}}},
							},
						},
					},
				},
			},
			engine.GVRFQDNNetworkPolicies: {
				{
					APIVersion: "networking.gke.io/v1alpha3", Kind: "FQDNNetworkPolicy",
					Ref: engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha3", Resource: "fqdnnetworkpolicies", Namespace: "prod", Name: "api-fqdn"},
					Raw: map[string]any{
						"spec": map[string]any{
							"podSelector": map[string]any{"matchLabels": map[string]any{"app": "api"}},
							"egress": []any{
								map[string]any{
									"to":    []any{map[string]any{"fqdns": []any{"api.stripe.com"}}},
									"ports": []any{map[string]any{"protocol": "TCP", "port": int64(443)}},
								},
							},
						},
					},
				},
				{
					APIVersion: "networking.gke.io/v1alpha3", Kind: "FQDNNetworkPolicy",
					Ref: engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha3", Resource: "fqdnnetworkpolicies", Namespace: "prod", Name: "orphan-fqdn"},
					Raw: map[string]any{
						"spec": map[string]any{
							"podSelector": map[string]any{"matchLabels": map[string]any{"app": "missing"}},
							"egress":      []any{},
						},
					},
				},
			},
		},
	}

	flows := []engine.NetworkFlow{
		{Verdict: "FORWARDED", Direction: "EGRESS", Source: "prod/api-0", Destination: "prod/db-svc", Protocol: "TCP", Port: 5432},
		// Duplicate dropped flows must aggregate to one edge.
		{Verdict: "DROPPED", Direction: "EGRESS", Source: "prod/api-0", Destination: "api.stripe.com", Protocol: "TCP", Port: 443, DropReason: "POLICY_DENIED"},
		{Verdict: "DROPPED", Direction: "EGRESS", Source: "prod/api-0", Destination: "api.stripe.com", Protocol: "TCP", Port: 443, DropReason: "POLICY_DENIED"},
	}
	// Exceed the 40-edge cap with 55 forwarded edges plus a trailing dropped edge.
	for i := range 55 {
		flows = append(flows, engine.NetworkFlow{
			Verdict:     "FORWARDED",
			Direction:   "EGRESS",
			Source:      "prod/api-0",
			Destination: fmt.Sprintf("host-%02d.example.com", i),
			Protocol:    "TCP",
			Port:        443,
		})
	}
	flows = append(flows, engine.NetworkFlow{
		Verdict:     "DROPPED",
		Direction:   "EGRESS",
		Source:      "prod/api-0",
		Destination: "blocked-tail.example.com",
		Protocol:    "TCP",
		Port:        443,
		DropReason:  "POLICY_DENIED",
	})

	reader := &flowFakeReader{
		graphFakeReader: base,
		snap: &engine.FlowSnapshot{
			Available: true,
			Source:    "hubble-grpc",
			Flows:     flows,
		},
	}

	g, err := graph.NewBuilder(reader).Build(context.Background(), "prod")
	if err != nil {
		t.Fatalf("Build with NetworkFlowProvider: %v", err)
	}

	netOv := g.NetworkOverview("prod")
	flowEdges := 0
	var sawStripeDrop, sawTailDrop, sawDBObserved, sawCompanionDNSAllowed bool
	for _, e := range netOv.Edges {
		switch e.Relation {
		case "observed-flow":
			flowEdges++
			if e.From == "pods/prod/api-0" && e.To == "services/prod/db-svc" && !e.Broken {
				sawDBObserved = true
			}
		case "dropped-flow":
			flowEdges++
			if e.From == "pods/prod/api-0" && e.To == "fqdns/api.stripe.com" && e.Broken {
				sawStripeDrop = true
			}
			if e.From == "pods/prod/api-0" && e.To == "fqdns/blocked-tail.example.com" && e.Broken {
				sawTailDrop = true
			}
		case "allows-fqdn-egress":
			if e.From == "fqdnnetworkpolicies/prod/api-fqdn" && e.To == "pods/prod/api-0" && !e.Broken {
				sawCompanionDNSAllowed = true
			}
		}
	}
	if flowEdges == 0 || flowEdges > 40 {
		t.Fatalf("runtime flow edge count = %d, want bounded in [1, 40]", flowEdges)
	}
	if !sawStripeDrop || !sawTailDrop || !sawDBObserved || !sawCompanionDNSAllowed {
		t.Fatalf("missing expected runtime/FQDN edges (stripeDrop=%v tailDrop=%v dbObserved=%v companionDNS=%v): %+v",
			sawStripeDrop, sawTailDrop, sawDBObserved, sawCompanionDNSAllowed, netOv.Edges)
	}

	var sawFQDNNode, sawZeroPodStatus bool
	for _, n := range netOv.Nodes {
		if n.ID == "fqdns/api.stripe.com" && n.Ref.Resource == "fqdns" && n.Ref.Name == "api.stripe.com" {
			sawFQDNNode = true
		}
		if n.ID == "fqdnnetworkpolicies/prod/orphan-fqdn" && n.Status == "zero-pods" {
			sawZeroPodStatus = true
		}
	}
	if !sawFQDNNode || !sawZeroPodStatus {
		t.Fatalf("missing expected nodes (fqdnNode=%v zeroPodStatus=%v): %+v", sawFQDNNode, sawZeroPodStatus, netOv.Nodes)
	}

	// Relay error must degrade gracefully without failing Build.
	errReader := &flowFakeReader{graphFakeReader: base, flowErr: errors.New("hubble relay dial timeout")}
	if _, err := graph.NewBuilder(errReader).Build(context.Background(), "prod"); err != nil {
		t.Fatalf("Build with failing NetworkFlowProvider should degrade gracefully, got: %v", err)
	}
}

func TestSupportsRefAndDefaultBottomUp(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		ref      engine.ResourceRef
		supports bool
		bottomUp bool
	}{
		{"core pod", engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "chaos-boss", Name: "checkout-edge-1"}, true, false},
		{"apps deployment", engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "ns", Name: "api"}, true, false},
		{"service", engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "ns", Name: "api"}, true, false},
		{"ingress", engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses", Namespace: "ns", Name: "web"}, true, false},
		{"httproute", engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes", Namespace: "ns", Name: "r"}, true, false},
		{"jobset", engine.ResourceRef{Group: "jobset.x-k8s.io", Version: "v1alpha2", Resource: "jobsets", Namespace: "ns", Name: "train"}, true, false},
		{"node leaf", engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "gke-node-1"}, true, true},
		{"secret leaf", engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "ns", Name: "tls"}, true, true},
		{"configmap leaf", engine.ResourceRef{Version: "v1", Resource: "configmaps", Namespace: "ns", Name: "cfg"}, true, true},
		{"pvc leaf", engine.ResourceRef{Version: "v1", Resource: "persistentvolumeclaims", Namespace: "ns", Name: "data"}, true, true},
		{"pdb leaf", engine.ResourceRef{Group: "policy", Version: "v1", Resource: "poddisruptionbudgets", Namespace: "ns", Name: "pdb"}, true, true},
		{"clusterqueue leaf", engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "clusterqueues", Name: "cq"}, true, true},
		{"kueue workloads", engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "workloads", Namespace: "ns", Name: "w"}, true, false},
		{"events unsupported", engine.ResourceRef{Version: "v1", Resource: "events", Namespace: "ns", Name: "e1"}, false, false},
		{"namespaces unsupported", engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: "ns"}, false, false},
		{"serviceaccounts unsupported", engine.ResourceRef{Version: "v1", Resource: "serviceaccounts", Namespace: "ns", Name: "default"}, false, false},
		{"pod metrics group collision", engine.ResourceRef{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "pods", Namespace: "ns", Name: "p"}, false, false},
		{"third-party workloads collision", engine.ResourceRef{Group: "example.com", Version: "v1", Resource: "workloads", Namespace: "ns", Name: "w"}, false, false},
		{"empty resource", engine.ResourceRef{Name: "x"}, false, false},
	}
	for _, tc := range cases {
		if got := graph.SupportsRef(tc.ref); got != tc.supports {
			t.Errorf("%s: SupportsRef(%+v) = %v, want %v", tc.name, tc.ref, got, tc.supports)
		}
		if got := graph.DefaultBottomUp(tc.ref); got != tc.bottomUp {
			t.Errorf("%s: DefaultBottomUp(%+v) = %v, want %v", tc.name, tc.ref, got, tc.bottomUp)
		}
	}
}
