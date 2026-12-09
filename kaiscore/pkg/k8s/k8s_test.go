package k8s_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/version"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
)

type fakeClusterHelper struct {
	typed *k8sfake.Clientset
}

func (h *fakeClusterHelper) Discovery() k8s.DiscoverySource {
	return h.typed.Discovery()
}

func (h *fakeClusterHelper) PodLogs(ctx context.Context, ns, pod, container string, opts engine.LogOptions) (io.ReadCloser, error) {
	return h.typed.CoreV1().Pods(ns).GetLogs(pod, &corev1.PodLogOptions{Container: container, Previous: opts.Previous}).Stream(ctx)
}

func (h *fakeClusterHelper) CheckAccess(ctx context.Context, ns string, gvr engine.GVR, name, verb string) (bool, error) {
	sar := &authv1.SelfSubjectAccessReview{
		Spec: authv1.SelfSubjectAccessReviewSpec{
			ResourceAttributes: &authv1.ResourceAttributes{
				Namespace: ns,
				Verb:      verb,
				Group:     gvr.Group,
				Version:   gvr.Version,
				Resource:  gvr.Resource,
				Name:      name,
			},
		},
	}
	res, err := h.typed.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, sar, metav1.CreateOptions{})
	if err != nil {
		return false, err
	}
	return res.Status.Allowed, nil
}

func newTestScheme() *runtime.Scheme {
	return runtime.NewScheme()
}

func makePodObj(ns, name string, withManagedFields bool) *unstructured.Unstructured {
	u := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "v1",
			"kind":       "Pod",
			"metadata": map[string]any{
				"name":      name,
				"namespace": ns,
				"labels":    map[string]any{"app": "payments-api"},
			},
			"spec": map[string]any{
				"nodeName": "node-1",
			},
			"status": map[string]any{
				"phase": "Running",
			},
		},
	}
	if withManagedFields {
		u.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "kubectl-client-side-apply"}})
	}
	return u
}

func TestDirectReaderPaginationFieldSelectorAndCanICache(t *testing.T) {
	t.Parallel()

	scheme := newTestScheme()
	gvrListKinds := map[schema.GroupVersionResource]string{
		{Group: "", Version: "v1", Resource: "pods"}:   "PodList",
		{Group: "", Version: "v1", Resource: "events"}: "EventList",
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, gvrListKinds)

	listCalls := 0
	dyn.PrependReactor("list", "pods", func(_ k8stesting.Action) (bool, runtime.Object, error) {
		listCalls++
		switch listCalls {
		case 1:
			return true, &unstructured.UnstructuredList{
				Object: map[string]any{"apiVersion": "v1", "kind": "PodList", "metadata": map[string]any{"continue": "tok-2"}},
				Items:  []unstructured.Unstructured{*makePodObj("prod", "pod-1", true), *makePodObj("prod", "pod-2", true)},
			}, nil
		case 2:
			return true, &unstructured.UnstructuredList{
				Object: map[string]any{"apiVersion": "v1", "kind": "PodList", "metadata": map[string]any{"continue": "tok-3"}},
				Items:  []unstructured.Unstructured{*makePodObj("prod", "pod-3", false), *makePodObj("prod", "pod-4", false)},
			}, nil
		default:
			return true, &unstructured.UnstructuredList{
				Object: map[string]any{"apiVersion": "v1", "kind": "PodList", "metadata": map[string]any{}},
				Items:  []unstructured.Unstructured{*makePodObj("prod", "pod-5", false)},
			}, nil
		}
	})

	var capturedFieldSel string
	dyn.PrependReactor("list", "events", func(action k8stesting.Action) (bool, runtime.Object, error) {
		la := action.(k8stesting.ListAction)
		capturedFieldSel = la.GetListRestrictions().Fields.String()
		return true, &unstructured.UnstructuredList{
			Object: map[string]any{"apiVersion": "v1", "kind": "EventList"},
			Items: []unstructured.Unstructured{
				{
					Object: map[string]any{
						"apiVersion": "v1",
						"kind":       "Event",
						"metadata":   map[string]any{"name": "ev-1", "namespace": "prod"},
						"reason":     "OOMKilled",
					},
				},
			},
		}, nil
	})

	typed := k8sfake.NewClientset()
	sarCalls := 0
	typed.PrependReactor("create", "selfsubjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		sarCalls++
		ca := action.(k8stesting.CreateAction)
		sar := ca.GetObject().(*authv1.SelfSubjectAccessReview).DeepCopy()
		sar.Status.Allowed = sar.Spec.ResourceAttributes.Verb != "delete"
		return true, sar, nil
	})

	reader := k8s.NewDirectReader(&fakeClusterHelper{typed: typed}, dyn, "prod-gke")
	defer reader.Close()

	pods, err := reader.List(context.Background(), engine.GVRPods, engine.ListOptions{Namespace: "prod", Limit: 500})
	if err != nil {
		t.Fatalf("DirectReader.List pods: %v", err)
	}
	if len(pods) != 5 || listCalls != 3 {
		t.Fatalf("expected 5 pods across 3 pages, got len=%d calls=%d", len(pods), listCalls)
	}
	if meta, ok := pods[0].Raw["metadata"].(map[string]any); ok {
		if _, hasMF := meta["managedFields"]; hasMF {
			t.Errorf("expected managedFields stripped from ResourceDoc")
		}
	}

	events, err := reader.List(context.Background(), engine.GVREvents, engine.ListOptions{
		Namespace:     "prod",
		FieldSelector: "involvedObject.name=payments-api-7f8b",
	})
	if err != nil {
		t.Fatalf("DirectReader.List events: %v", err)
	}
	if len(events) != 1 || capturedFieldSel != "involvedObject.name=payments-api-7f8b" {
		t.Fatalf("FieldSelector pushdown failed: len=%d sel=%q", len(events), capturedFieldSel)
	}

	ok1, err := reader.CanI(context.Background(), "prod", engine.GVRPods, "", "list")
	if err != nil || !ok1 {
		t.Fatalf("CanI list = (%v, %v), want (true, nil)", ok1, err)
	}
	ok2, err := reader.CanI(context.Background(), "prod", engine.GVRPods, "", "list")
	if err != nil || !ok2 {
		t.Fatalf("CanI cached list = (%v, %v), want (true, nil)", ok2, err)
	}
	if sarCalls != 1 {
		t.Fatalf("expected CanI cache hit (1 SAR call), got %d", sarCalls)
	}
	denied, err := reader.CanI(context.Background(), "prod", engine.GVRPods, "pod-1", "delete")
	if err != nil || denied {
		t.Fatalf("CanI delete = (%v, %v), want (false, nil)", denied, err)
	}
	if sarCalls != 2 {
		t.Fatalf("expected 2 total SAR calls, got %d", sarCalls)
	}
}

func TestInformerReaderLRUEvictionAndManagedFieldsStrip(t *testing.T) {
	t.Parallel()

	scheme := newTestScheme()
	gvrListKinds := map[schema.GroupVersionResource]string{
		{Group: "", Version: "v1", Resource: "pods"}: "PodList",
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		scheme,
		gvrListKinds,
		makePodObj("ns-a", "pod-a", true),
		makePodObj("ns-b", "pod-b", true),
		makePodObj("ns-c", "pod-c", true),
	)
	typed := k8sfake.NewClientset()

	reader := k8s.NewInformerReader(&fakeClusterHelper{typed: typed}, dyn, "prod-gke", k8s.InformerOptions{
		MaxNamespaces: 2,
		SyncTimeout:   500 * time.Millisecond,
	})
	defer reader.Close()

	ctx := context.Background()
	for _, ns := range []string{"ns-a", "ns-b"} {
		pods, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ns})
		if err != nil || len(pods) != 1 {
			t.Fatalf("List(%s) = (%d, %v), want (1, nil)", ns, len(pods), err)
		}
		if meta, ok := pods[0].Raw["metadata"].(map[string]any); ok {
			if _, hasMF := meta["managedFields"]; hasMF {
				t.Errorf("InformerReader failed to strip managedFields in %s", ns)
			}
		}
	}
	if active := reader.ActiveNamespaces(); len(active) != 2 {
		t.Fatalf("expected 2 active namespaces, got %v", active)
	}

	podsC, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: "ns-c"})
	if err != nil || len(podsC) != 1 {
		t.Fatalf("List(ns-c) = (%d, %v), want (1, nil)", len(podsC), err)
	}
	active := reader.ActiveNamespaces()
	if len(active) != 2 {
		t.Fatalf("expected LRU cap of 2 active namespaces, got %v", active)
	}
	for _, ns := range active {
		if ns == "ns-a" {
			t.Errorf("expected LRU namespace ns-a to be evicted, active=%v", active)
		}
	}
	if evicted := reader.EvictedCount(); evicted != 1 {
		t.Errorf("expected EvictedCount() == 1, got %d", evicted)
	}
}

func TestDiscoveryRegistryPreferredGVRAndCapabilities(t *testing.T) {
	t.Parallel()

	typed := k8sfake.NewClientset()
	fakeDisc := typed.Discovery().(*fakediscovery.FakeDiscovery)
	fakeDisc.FakedServerVersion = &version.Info{Major: "1", Minor: "34", GitVersion: "v1.34.2"}
	fakeDisc.Resources = []*metav1.APIResourceList{
		{
			GroupVersion: "v1",
			APIResources: []metav1.APIResource{
				{Name: "pods", Namespaced: true, Kind: "Pod", ShortNames: []string{"po"}},
				{Name: "pods/ephemeralcontainers", Namespaced: true, Kind: "EphemeralContainers"},
				{Name: "services", Namespaced: true, Kind: "Service", ShortNames: []string{"svc"}},
			},
		},
		{
			GroupVersion: "apps/v1",
			APIResources: []metav1.APIResource{
				{Name: "deployments", Namespaced: true, Kind: "Deployment", ShortNames: []string{"deploy"}},
			},
		},
		{
			GroupVersion: "discovery.k8s.io/v1",
			APIResources: []metav1.APIResource{
				{Name: "endpointslices", Namespaced: true, Kind: "EndpointSlice"},
			},
		},
	}

	reg := k8s.NewDiscoveryRegistry(fakeDisc)
	caps, err := reg.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("Capabilities: %v", err)
	}
	if caps.Major != 1 || caps.Minor != 34 || !caps.SPDYOverWebSocket || !caps.EndpointSlices || !caps.EphemeralContainers {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}
	if caps.GatewayAPI {
		t.Errorf("expected GatewayAPI=false when not advertised")
	}

	gvr, found, err := reg.PreferredGVR(context.Background(), engine.GVREndpointSlices, engine.GVREndpoints)
	if err != nil || !found || gvr != engine.GVREndpointSlices {
		t.Fatalf("PreferredGVR EndpointSlices = (%+v, %v, %v)", gvr, found, err)
	}

	_, foundGW, err := reg.PreferredGVR(context.Background(), engine.GVRHTTPRoutes)
	if err != nil || foundGW {
		t.Fatalf("PreferredGVR missing HTTPRoute = (found=%v, err=%v), want (false, nil)", foundGW, err)
	}

	resolved, err := reg.ResolveGVR(context.Background(), "po")
	if err != nil || resolved != engine.GVRPods {
		t.Fatalf("ResolveGVR(po) = (%+v, %v), want %+v", resolved, err, engine.GVRPods)
	}
}

func TestMetricsRingContextResetAndBoundedCapacity(t *testing.T) {
	t.Parallel()

	ring := k8s.NewMetricsRing(60)
	for i := range 70 {
		ring.Push(engine.MetricsSnapshot{
			Context:   "prod-a",
			Timestamp: time.Now().UTC().Add(time.Duration(i) * time.Second),
			Available: true,
			Nodes: []engine.NodeMetrics{
				{Name: fmt.Sprintf("node-%d", i), CPUMilli: 1500, CPUAllocatableMilli: 4000},
			},
		})
	}
	if got := ring.Len(); got != 60 {
		t.Fatalf("ring.Len() = %d, want capped 60", got)
	}

	ring.Push(engine.MetricsSnapshot{
		Context:   "prod-b",
		Timestamp: time.Now().UTC(),
		Available: true,
	})
	if got := ring.Len(); got != 1 {
		t.Fatalf("ring.Len() after context switch = %d, want 1", got)
	}
	latest, ok := ring.Latest()
	if !ok || latest.Context != "prod-b" {
		t.Fatalf("ring.Latest() = (%+v, %v), want prod-b", latest, ok)
	}
}

func TestDirectReaderMetricsPodTimeoutOrRBACPreservesNodeMetricsAndRing(t *testing.T) {
	t.Parallel()

	scheme := newTestScheme()
	gvrListKinds := map[schema.GroupVersionResource]string{
		{Group: "", Version: "v1", Resource: "nodes"}:                    "NodeList",
		{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "pods"}:  "PodMetricsList",
		{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "nodes"}: "NodeMetricsList",
	}
	nodeObj := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "v1",
			"kind":       "Node",
			"metadata":   map[string]any{"name": "node-a"},
			"status": map[string]any{
				"allocatable": map[string]any{"cpu": "4", "memory": "8Gi"},
			},
		},
	}
	nodeMetric := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "metrics.k8s.io/v1beta1",
			"kind":       "NodeMetrics",
			"metadata":   map[string]any{"name": "node-a"},
			"usage":      map[string]any{"cpu": "500m", "memory": "256Mi"},
		},
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, gvrListKinds, nodeObj)
	dyn.PrependReactor("list", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetResource().Group == "metrics.k8s.io" {
			return true, nil, fmt.Errorf("pods.metrics.k8s.io is forbidden: RBAC denied")
		}
		return false, nil, nil
	})
	dyn.PrependReactor("list", "nodes", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetResource().Group == "metrics.k8s.io" {
			return true, &unstructured.UnstructuredList{
				Object: map[string]any{"apiVersion": "metrics.k8s.io/v1beta1", "kind": "NodeMetricsList"},
				Items:  []unstructured.Unstructured{*nodeMetric},
			}, nil
		}
		return false, nil, nil
	})
	typed := k8sfake.NewClientset()
	reader := k8s.NewDirectReader(&fakeClusterHelper{typed: typed}, dyn, "prod-gke")
	ring := reader.MetricsRing()

	snap, err := reader.Metrics(context.Background(), "prod")
	if err != nil {
		t.Fatalf("Metrics should degrade gracefully when pod metrics fail and node metrics succeed: %v", err)
	}
	if !snap.Available || len(snap.Nodes) != 1 || snap.Nodes[0].Name != "node-a" || snap.Nodes[0].CPUMilli != 500 || snap.Nodes[0].MemoryBytes != 256<<20 {
		t.Fatalf("unexpected degraded MetricsSnapshot: %+v", snap)
	}
	if snap.DegradedReason == "" {
		t.Errorf("expected DegradedReason recording pod metrics failure")
	}
	if latest, ok := ring.Latest(); !ok || len(latest.Nodes) != 1 {
		t.Fatalf("expected MetricsRing to record partial NodeMetrics, got (%+v, %v)", latest, ok)
	}
}

func TestDiscoveryRegistryAliasParityAcrossAll21KindsAndEndpoints(t *testing.T) {
	t.Parallel()

	typed := k8sfake.NewClientset()
	reg := k8s.NewDiscoveryRegistry(typed.Discovery())

	cases := []struct {
		alias string
		want  engine.GVR
	}{
		{"po", engine.GVRPods},
		{"pod", engine.GVRPods},
		{"pods", engine.GVRPods},
		{"no", engine.GVRNodes},
		{"node", engine.GVRNodes},
		{"nodes", engine.GVRNodes},
		{"deploy", engine.GVRDeployments},
		{"deployment", engine.GVRDeployments},
		{"deployments", engine.GVRDeployments},
		{"sts", engine.GVRStatefulSets},
		{"statefulset", engine.GVRStatefulSets},
		{"statefulsets", engine.GVRStatefulSets},
		{"ds", engine.GVRDaemonSets},
		{"daemonset", engine.GVRDaemonSets},
		{"daemonsets", engine.GVRDaemonSets},
		{"rs", engine.GVRReplicaSets},
		{"replicaset", engine.GVRReplicaSets},
		{"replicasets", engine.GVRReplicaSets},
		{"job", engine.GVRJobs},
		{"jobs", engine.GVRJobs},
		{"cj", engine.GVRCronJobs},
		{"cronjob", engine.GVRCronJobs},
		{"cronjobs", engine.GVRCronJobs},
		{"svc", engine.GVRServices},
		{"service", engine.GVRServices},
		{"services", engine.GVRServices},
		{"ing", engine.GVRIngresses},
		{"ingress", engine.GVRIngresses},
		{"ingresses", engine.GVRIngresses},
		{"eps", engine.GVREndpointSlices},
		{"endpointslice", engine.GVREndpointSlices},
		{"endpointslices", engine.GVREndpointSlices},
		{"ep", engine.GVREndpoints},
		{"endpoint", engine.GVREndpoints},
		{"endpoints", engine.GVREndpoints},
		{"netpol", engine.GVRNetworkPolicies},
		{"networkpolicy", engine.GVRNetworkPolicies},
		{"networkpolicies", engine.GVRNetworkPolicies},
		{"ev", engine.GVREvents},
		{"event", engine.GVREvents},
		{"events", engine.GVREvents},
		{"cm", engine.GVRConfigMaps},
		{"configmap", engine.GVRConfigMaps},
		{"configmaps", engine.GVRConfigMaps},
		{"sec", engine.GVRSecrets},
		{"secret", engine.GVRSecrets},
		{"secrets", engine.GVRSecrets},
		{"pvc", engine.GVRPersistentVolumeClaims},
		{"persistentvolumeclaim", engine.GVRPersistentVolumeClaims},
		{"persistentvolumeclaims", engine.GVRPersistentVolumeClaims},
		{"pv", engine.GVRPersistentVolumes},
		{"persistentvolume", engine.GVRPersistentVolumes},
		{"persistentvolumes", engine.GVRPersistentVolumes},
		{"hpa", engine.GVRHorizontalPodAutoscalers},
		{"horizontalpodautoscaler", engine.GVRHorizontalPodAutoscalers},
		{"horizontalpodautoscalers", engine.GVRHorizontalPodAutoscalers},
		{"pdb", engine.GVRPodDisruptionBudgets},
		{"poddisruptionbudget", engine.GVRPodDisruptionBudgets},
		{"poddisruptionbudgets", engine.GVRPodDisruptionBudgets},
		{"ns", engine.GVRNamespaces},
		{"namespace", engine.GVRNamespaces},
		{"namespaces", engine.GVRNamespaces},
		{"crd", engine.GVRCustomResourceDefs},
		{"crds", engine.GVRCustomResourceDefs},
		{"customresourcedefinition", engine.GVRCustomResourceDefs},
		{"customresourcedefinitions", engine.GVRCustomResourceDefs},
	}

	for _, tc := range cases {
		got, err := reg.ResolveGVR(context.Background(), tc.alias)
		if err != nil || got != tc.want {
			t.Errorf("ResolveGVR(%q) = (%+v, %v), want %+v", tc.alias, got, err, tc.want)
		}
	}
}

func TestDiscoveryRegistryGatewayAPIv1Beta1IstioNonCollisionAndGroupQualification(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("offline defaults and no gw or trailing-dot core leak", func(t *testing.T) {
		t.Parallel()
		reg := k8s.NewDiscoveryRegistry(nil)
		cases := []struct {
			alias string
			want  engine.GVR
		}{
			{"gtw", engine.GVRGateways},
			{"gateway", engine.GVRGateways},
			{"gateways", engine.GVRGateways},
			{"gateways.gateway.networking.k8s.io", engine.GVRGateways},
			{"gc", engine.GVRGatewayClasses},
			{"gatewayclass", engine.GVRGatewayClasses},
			{"gatewayclasses", engine.GVRGatewayClasses},
			{"gatewayclasses.gateway.networking.k8s.io", engine.GVRGatewayClasses},
			{"httproute", engine.GVRHTTPRoutes},
			{"httproutes", engine.GVRHTTPRoutes},
			{"httproutes.gateway.networking.k8s.io", engine.GVRHTTPRoutes},
			{"grpcroute", engine.GVRGRPCRoutes},
			{"grpcroutes", engine.GVRGRPCRoutes},
			{"grpcroutes.gateway.networking.k8s.io", engine.GVRGRPCRoutes},
			{"refgrant", engine.GVRReferenceGrants},
			{"referencegrant", engine.GVRReferenceGrants},
			{"referencegrants", engine.GVRReferenceGrants},
			{"referencegrants.gateway.networking.k8s.io", engine.GVRReferenceGrants},
		}
		for _, tc := range cases {
			got, err := reg.ResolveGVR(ctx, tc.alias)
			if err != nil || got != tc.want {
				t.Errorf("offline ResolveGVR(%q) = (%+v, %v), want %+v", tc.alias, got, err, tc.want)
			}
		}
		if gvr, err := reg.ResolveGVR(ctx, "gw"); err == nil {
			t.Errorf("offline ResolveGVR(gw) should error to avoid Istio collision, got %+v", gvr)
		}
		if gvr, err := reg.ResolveGVR(ctx, "pods."); err == nil {
			t.Errorf("ResolveGVR(pods.) should not match trailing-dot core key, got %+v", gvr)
		}
	})

	istioGVR := engine.GVR{Group: "networking.istio.io", Version: "v1alpha3", Resource: "gateways"}
	istioList := &metav1.APIResourceList{
		GroupVersion: "networking.istio.io/v1alpha3",
		APIResources: []metav1.APIResource{
			{Name: "gateways", Namespaced: true, Kind: "Gateway", ShortNames: []string{"gw"}},
		},
	}
	gwV1List := &metav1.APIResourceList{
		GroupVersion: "gateway.networking.k8s.io/v1",
		APIResources: []metav1.APIResource{
			{Name: "gateways", Namespaced: true, Kind: "Gateway", ShortNames: []string{"gw", "gtw"}},
			{Name: "gatewayclasses", Namespaced: false, Kind: "GatewayClass", ShortNames: []string{"gc"}},
			{Name: "httproutes", Namespaced: true, Kind: "HTTPRoute"},
			{Name: "grpcroutes", Namespaced: true, Kind: "GRPCRoute"},
		},
	}

	for _, order := range []struct {
		name  string
		lists []*metav1.APIResourceList
	}{
		{"istio then gateway-api", []*metav1.APIResourceList{
			{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "pods", Namespaced: true, Kind: "Pod"}}},
			istioList,
			gwV1List,
		}},
		{"gateway-api then istio", []*metav1.APIResourceList{
			{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "pods", Namespaced: true, Kind: "Pod"}}},
			gwV1List,
			istioList,
		}},
	} {
		t.Run("mixed cluster "+order.name, func(t *testing.T) {
			t.Parallel()
			typed := k8sfake.NewClientset()
			fd := typed.Discovery().(*fakediscovery.FakeDiscovery)
			fd.Resources = order.lists
			reg := k8s.NewDiscoveryRegistry(fd)

			for _, istioAlias := range []string{"gw", "gateways.networking.istio.io"} {
				got, err := reg.ResolveGVR(ctx, istioAlias)
				if err != nil || got != istioGVR {
					t.Errorf("%s ResolveGVR(%q) = (%+v, %v), want Istio %+v", order.name, istioAlias, got, err, istioGVR)
				}
			}
			for _, gwAlias := range []string{"gtw", "gateway", "gateways", "gateways.gateway.networking.k8s.io"} {
				got, err := reg.ResolveGVR(ctx, gwAlias)
				if err != nil || got != engine.GVRGateways {
					t.Errorf("%s ResolveGVR(%q) = (%+v, %v), want %+v", order.name, gwAlias, got, err, engine.GVRGateways)
				}
			}
			// ReferenceGrant lives in v1beta1 even when preferredVersion discovery returns v1 only.
			for _, rgAlias := range []string{"refgrant", "referencegrant", "referencegrants", "referencegrants.gateway.networking.k8s.io"} {
				got, err := reg.ResolveGVR(ctx, rgAlias)
				if err != nil || got != engine.GVRReferenceGrants {
					t.Errorf("%s ResolveGVR(%q) = (%+v, %v), want %+v", order.name, rgAlias, got, err, engine.GVRReferenceGrants)
				}
			}
			if gvr, err := reg.ResolveGVR(ctx, "pods."); err == nil {
				t.Errorf("%s core v1 registered trailing dot 'pods.': %+v", order.name, gvr)
			}
		})
	}

	t.Run("istio-only cluster retains gw gateway and gateways", func(t *testing.T) {
		t.Parallel()
		typed := k8sfake.NewClientset()
		fd := typed.Discovery().(*fakediscovery.FakeDiscovery)
		fd.Resources = []*metav1.APIResourceList{istioList}
		reg := k8s.NewDiscoveryRegistry(fd)

		for _, alias := range []string{"gw", "gateway", "gateways", "gateways.networking.istio.io"} {
			got, err := reg.ResolveGVR(ctx, alias)
			if err != nil || got != istioGVR {
				t.Errorf("istio-only ResolveGVR(%q) = (%+v, %v), want %+v", alias, got, err, istioGVR)
			}
		}
	})

	t.Run("multi-version prefers v1 over v1beta1 regardless of list order", func(t *testing.T) {
		t.Parallel()
		gwBeta := &metav1.APIResourceList{
			GroupVersion: "gateway.networking.k8s.io/v1beta1",
			APIResources: []metav1.APIResource{
				{Name: "gateways", Namespaced: true, Kind: "Gateway", ShortNames: []string{"gtw"}},
				{Name: "httproutes", Namespaced: true, Kind: "HTTPRoute"},
			},
		}
		for _, tc := range []struct {
			name  string
			lists []*metav1.APIResourceList
		}{
			{"v1 then v1beta1", []*metav1.APIResourceList{gwV1List, gwBeta}},
			{"v1beta1 then v1", []*metav1.APIResourceList{gwBeta, gwV1List}},
		} {
			typed := k8sfake.NewClientset()
			fd := typed.Discovery().(*fakediscovery.FakeDiscovery)
			fd.Resources = tc.lists
			reg := k8s.NewDiscoveryRegistry(fd)
			for _, a := range []string{"gtw", "gateway", "gateways", "gateways.gateway.networking.k8s.io"} {
				got, err := reg.ResolveGVR(ctx, a)
				if err != nil || got != engine.GVRGateways {
					t.Errorf("%s ResolveGVR(%q) = (%+v, %v), want v1 %+v", tc.name, a, got, err, engine.GVRGateways)
				}
			}
		}
	})

	t.Run("v1beta1-only cluster omitting Kind and ShortNames syncs all family aliases", func(t *testing.T) {
		t.Parallel()
		typed := k8sfake.NewClientset()
		fd := typed.Discovery().(*fakediscovery.FakeDiscovery)
		fd.Resources = []*metav1.APIResourceList{
			{
				GroupVersion: "gateway.networking.k8s.io/v1beta1",
				APIResources: []metav1.APIResource{
					{Name: "gateways", Namespaced: true},
					{Name: "gatewayclasses", Namespaced: false},
					{Name: "httproutes", Namespaced: true},
					{Name: "grpcroutes", Namespaced: true},
					{Name: "referencegrants", Namespaced: true},
				},
			},
		}
		reg := k8s.NewDiscoveryRegistry(fd)
		wants := []struct {
			alias string
			want  engine.GVR
		}{
			{"gtw", engine.GVR{Group: "gateway.networking.k8s.io", Version: "v1beta1", Resource: "gateways"}},
			{"gateway", engine.GVR{Group: "gateway.networking.k8s.io", Version: "v1beta1", Resource: "gateways"}},
			{"gateways", engine.GVR{Group: "gateway.networking.k8s.io", Version: "v1beta1", Resource: "gateways"}},
			{"gc", engine.GVR{Group: "gateway.networking.k8s.io", Version: "v1beta1", Resource: "gatewayclasses"}},
			{"gatewayclass", engine.GVR{Group: "gateway.networking.k8s.io", Version: "v1beta1", Resource: "gatewayclasses"}},
			{"httproute", engine.GVR{Group: "gateway.networking.k8s.io", Version: "v1beta1", Resource: "httproutes"}},
			{"grpcroute", engine.GVR{Group: "gateway.networking.k8s.io", Version: "v1beta1", Resource: "grpcroutes"}},
			{"refgrant", engine.GVR{Group: "gateway.networking.k8s.io", Version: "v1beta1", Resource: "referencegrants"}},
			{"referencegrant", engine.GVR{Group: "gateway.networking.k8s.io", Version: "v1beta1", Resource: "referencegrants"}},
		}
		for _, tc := range wants {
			got, err := reg.ResolveGVR(ctx, tc.alias)
			if err != nil || got != tc.want {
				t.Errorf("v1beta1 ResolveGVR(%q) = (%+v, %v), want %+v", tc.alias, got, err, tc.want)
			}
		}
	})
}

type mixedVersionDiscoveryFake struct {
	version   *version.Info
	preferred []*metav1.APIResourceList
	groups    []*metav1.APIGroup
	allLists  []*metav1.APIResourceList
}

func (f *mixedVersionDiscoveryFake) ServerVersion() (*version.Info, error) {
	return f.version, nil
}

func (f *mixedVersionDiscoveryFake) ServerPreferredResources() ([]*metav1.APIResourceList, error) {
	return f.preferred, nil
}

func (f *mixedVersionDiscoveryFake) ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	return f.groups, f.allLists, nil
}

func TestDiscoveryRegistryMixedVersionNetworkingGKEIO(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("restHelper ServerGroupsAndResources iterates all APIGroup Versions", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/version":
				_ = json.NewEncoder(w).Encode(version.Info{Major: "1", Minor: "31", GitVersion: "v1.31.2-gke.100"})
			case "/api/v1":
				_ = json.NewEncoder(w).Encode(metav1.APIResourceList{
					GroupVersion: "v1",
					APIResources: []metav1.APIResource{{Name: "pods", Namespaced: true, Kind: "Pod"}},
				})
			case "/apis":
				_ = json.NewEncoder(w).Encode(metav1.APIGroupList{
					Groups: []metav1.APIGroup{
						{
							Name: "networking.gke.io",
							PreferredVersion: metav1.GroupVersionForDiscovery{
								GroupVersion: "networking.gke.io/v1",
								Version:      "v1",
							},
							Versions: []metav1.GroupVersionForDiscovery{
								{GroupVersion: "networking.gke.io/v1", Version: "v1"},
								{GroupVersion: "networking.gke.io/v1beta1", Version: "v1beta1"},
								{GroupVersion: "networking.gke.io/v1alpha3", Version: "v1alpha3"},
								{GroupVersion: "networking.gke.io/v1alpha1", Version: "v1alpha1"},
							},
						},
					},
				})
			case "/apis/networking.gke.io/v1":
				_ = json.NewEncoder(w).Encode(metav1.APIResourceList{
					GroupVersion: "networking.gke.io/v1",
					APIResources: []metav1.APIResource{{Name: "servicenetworkendpointgroups", Namespaced: true, Kind: "ServiceNetworkEndpointGroup", ShortNames: []string{"sneg"}}},
				})
			case "/apis/networking.gke.io/v1beta1":
				_ = json.NewEncoder(w).Encode(metav1.APIResourceList{
					GroupVersion: "networking.gke.io/v1beta1",
					APIResources: []metav1.APIResource{{Name: "servicenetworkendpointgroups", Namespaced: true, Kind: "ServiceNetworkEndpointGroup"}},
				})
			case "/apis/networking.gke.io/v1alpha3":
				_ = json.NewEncoder(w).Encode(metav1.APIResourceList{
					GroupVersion: "networking.gke.io/v1alpha3",
					APIResources: []metav1.APIResource{{Name: "fqdnnetworkpolicies", Namespaced: true, Kind: "FQDNNetworkPolicy", ShortNames: []string{"fqdnnp"}}},
				})
			case "/apis/networking.gke.io/v1alpha1":
				_ = json.NewEncoder(w).Encode(metav1.APIResourceList{
					GroupVersion: "networking.gke.io/v1alpha1",
					APIResources: []metav1.APIResource{
						{Name: "fqdnnetworkpolicies", Namespaced: true, Kind: "FQDNNetworkPolicy"},
						{Name: "networkloggings", Namespaced: false, Kind: "NetworkLogging", ShortNames: []string{"netlog"}},
					},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "dpv2-mixed")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()

		caps, err := reader.Capabilities(ctx)
		if err != nil {
			t.Fatalf("Capabilities: %v", err)
		}
		if !caps.DataplaneV2 || !caps.FQDNNetworkPolicy || !caps.NetworkLogging {
			t.Fatalf("Capabilities = %+v, want DataplaneV2=true FQDNNetworkPolicy=true NetworkLogging=true", caps)
		}
		gotFQDN, ok, err := reader.PreferredGVR(ctx, engine.GVRFQDNNetworkPolicies, engine.GVRFQDNNetworkPoliciesV1Alpha1)
		if err != nil || !ok || gotFQDN != engine.GVRFQDNNetworkPolicies {
			t.Errorf("PreferredGVR(fqdnnp) = (%+v, %v, %v), want %+v", gotFQDN, ok, err, engine.GVRFQDNNetworkPolicies)
		}
		gotSNEG, ok, err := reader.PreferredGVR(ctx, engine.GVRServiceNetworkEndpointGroups, engine.GVRServiceNetworkEndpointGroupsV1Beta1)
		if err != nil || !ok || gotSNEG != engine.GVRServiceNetworkEndpointGroups {
			t.Errorf("PreferredGVR(sneg) = (%+v, %v, %v), want %+v", gotSNEG, ok, err, engine.GVRServiceNetworkEndpointGroups)
		}
		for _, tc := range []struct {
			alias string
			want  engine.GVR
		}{
			{"fqdnnp", engine.GVRFQDNNetworkPolicies},
			{"fqdnnetworkpolicies.networking.gke.io", engine.GVRFQDNNetworkPolicies},
			{"netlog", engine.GVRNetworkLoggings},
			{"networkloggings.networking.gke.io", engine.GVRNetworkLoggings},
			{"sneg", engine.GVRServiceNetworkEndpointGroups},
			{"servicenetworkendpointgroups.networking.gke.io", engine.GVRServiceNetworkEndpointGroups},
		} {
			got, err := reader.ResolveGVR(ctx, tc.alias)
			if err != nil || got != tc.want {
				t.Errorf("ResolveGVR(%q) = (%+v, %v), want %+v", tc.alias, got, err, tc.want)
			}
		}
	})

	t.Run("DiscoveryRegistry queries ServerGroupsAndResources first and ranks versions", func(t *testing.T) {
		t.Parallel()
		src := &mixedVersionDiscoveryFake{
			version: &version.Info{Major: "1", Minor: "30", GitVersion: "v1.30.0"},
			preferred: []*metav1.APIResourceList{
				{
					GroupVersion: "networking.gke.io/v1",
					APIResources: []metav1.APIResource{{Name: "servicenetworkendpointgroups", Namespaced: true}},
				},
			},
			allLists: []*metav1.APIResourceList{
				{
					GroupVersion: "networking.gke.io/v1alpha1",
					APIResources: []metav1.APIResource{
						{Name: "fqdnnetworkpolicies", Namespaced: true},
						{Name: "networkloggings", Namespaced: false},
					},
				},
				{
					GroupVersion: "networking.gke.io/v1alpha3",
					APIResources: []metav1.APIResource{{Name: "fqdnnetworkpolicies", Namespaced: true}},
				},
				{
					GroupVersion: "networking.gke.io/v1beta1",
					APIResources: []metav1.APIResource{{Name: "servicenetworkendpointgroups", Namespaced: true}},
				},
				{
					GroupVersion: "networking.gke.io/v1",
					APIResources: []metav1.APIResource{{Name: "servicenetworkendpointgroups", Namespaced: true}},
				},
			},
		}
		reg := k8s.NewDiscoveryRegistry(src)
		caps, err := reg.Capabilities(ctx)
		if err != nil {
			t.Fatalf("Capabilities: %v", err)
		}
		if !caps.DataplaneV2 || !caps.FQDNNetworkPolicy || !caps.NetworkLogging {
			t.Fatalf("Capabilities = %+v, want DataplaneV2+FQDNNetworkPolicy+NetworkLogging true", caps)
		}
		if got, err := reg.ResolveGVR(ctx, "fqdnnp"); err != nil || got != engine.GVRFQDNNetworkPolicies {
			t.Errorf("ResolveGVR(fqdnnp) = (%+v, %v), want v1alpha3", got, err)
		}
		if got, err := reg.ResolveGVR(ctx, "sneg"); err != nil || got != engine.GVRServiceNetworkEndpointGroups {
			t.Errorf("ResolveGVR(sneg) = (%+v, %v), want v1", got, err)
		}

		// Cluster with v1alpha1-only fqdnnetworkpolicies registers family aliases on v1alpha1.
		v1a1Only := &mixedVersionDiscoveryFake{
			allLists: []*metav1.APIResourceList{
				{
					GroupVersion: "networking.gke.io/v1alpha1",
					APIResources: []metav1.APIResource{{Name: "fqdnnetworkpolicies", Namespaced: true}},
				},
			},
		}
		regAlpha1 := k8s.NewDiscoveryRegistry(v1a1Only)
		if got, err := regAlpha1.ResolveGVR(ctx, "fqdnnp"); err != nil || got != engine.GVRFQDNNetworkPoliciesV1Alpha1 {
			t.Errorf("v1alpha1-only ResolveGVR(fqdnnp) = (%+v, %v), want %+v", got, err, engine.GVRFQDNNetworkPoliciesV1Alpha1)
		}
		if got, ok, err := regAlpha1.PreferredGVR(ctx, engine.GVRFQDNNetworkPolicies, engine.GVRFQDNNetworkPoliciesV1Alpha1); err != nil || !ok || got != engine.GVRFQDNNetworkPoliciesV1Alpha1 {
			t.Errorf("v1alpha1-only PreferredGVR = (%+v, %v, %v), want v1alpha1", got, ok, err)
		}
	})
}

func TestRestHelperCheckAccessSubresourceSplit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	type capturedAttrs struct {
		Namespace   string `json:"namespace"`
		Verb        string `json:"verb"`
		Group       string `json:"group"`
		Version     string `json:"version"`
		Resource    string `json:"resource"`
		Subresource string `json:"subresource"`
		Name        string `json:"name"`
	}
	var seen []capturedAttrs
	var mu sync.Mutex

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Spec struct {
				ResourceAttributes capturedAttrs `json:"resourceAttributes"`
			} `json:"spec"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		seen = append(seen, body.Spec.ResourceAttributes)
		mu.Unlock()

		attrs := body.Spec.ResourceAttributes
		if attrs.Group == "apps" && attrs.Resource == "deployments" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		allowed := attrs.Resource == "pods" && attrs.Subresource == "proxy" && attrs.Verb == "get"
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"status":{"allowed":%t}}`, allowed)
	}))
	defer srv.Close()

	reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "subres-gke")
	if err != nil {
		t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
	}
	defer reader.Close()

	ok, err := reader.CanI(ctx, "kube-system", engine.GVR{Version: "v1", Resource: "pods/proxy"}, "", "get")
	if err != nil || !ok {
		t.Fatalf("CanI(pods/proxy) = (%v, %v), want (true, nil)", ok, err)
	}

	okList, err := reader.CanI(ctx, "kube-system", engine.GVRPods, "", "list")
	if err != nil || okList {
		t.Fatalf("CanI(pods) = (%v, %v), want (false, nil)", okList, err)
	}

	_, err403 := reader.CanI(ctx, "prod", engine.GVRDeployments, "api", "patch")
	if !errors.Is(err403, engine.ErrForbidden) {
		t.Fatalf("CanI(apps/deployments 403) = %v, want ErrForbidden", err403)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 3 {
		t.Fatalf("captured SSAR calls = %d, want 3", len(seen))
	}
	if seen[0].Resource != "pods" || seen[0].Subresource != "proxy" || seen[0].Namespace != "kube-system" {
		t.Errorf("seen[0] = %+v, want resource=pods subresource=proxy ns=kube-system", seen[0])
	}
	if seen[1].Resource != "pods" || seen[1].Subresource != "" {
		t.Errorf("seen[1] = %+v, want resource=pods empty subresource", seen[1])
	}
	if seen[2].Resource != "deployments" || seen[2].Subresource != "" || seen[2].Name != "api" {
		t.Errorf("seen[2] = %+v, want resource=deployments empty subresource", seen[2])
	}
}

var (
	_ engine.DiscoveredResourceProvider = (*k8s.DirectReader)(nil)
	_ engine.DiscoveredResourceProvider = (*k8s.InformerReader)(nil)
)

type countingDiscoveryFake struct {
	version        *version.Info
	preferred      []*metav1.APIResourceList
	groups         []*metav1.APIGroup
	allLists       []*metav1.APIResourceList
	versionCalls   atomic.Int32
	preferredCalls atomic.Int32
	groupsCalls    atomic.Int32
}

func (f *countingDiscoveryFake) ServerVersion() (*version.Info, error) {
	f.versionCalls.Add(1)
	return f.version, nil
}

func (f *countingDiscoveryFake) ServerPreferredResources() ([]*metav1.APIResourceList, error) {
	f.preferredCalls.Add(1)
	return f.preferred, nil
}

func (f *countingDiscoveryFake) ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	f.groupsCalls.Add(1)
	return f.groups, f.allLists, nil
}

func (f *countingDiscoveryFake) totalCalls() int32 {
	return f.versionCalls.Load() + f.preferredCalls.Load() + f.groupsCalls.Load()
}

type discoveryOnlyHelper struct {
	disc k8s.DiscoverySource
}

func (h *discoveryOnlyHelper) Discovery() k8s.DiscoverySource { return h.disc }

func (h *discoveryOnlyHelper) PodLogs(_ context.Context, _, _, _ string, _ engine.LogOptions) (io.ReadCloser, error) {
	return nil, errors.New("unused")
}

func (h *discoveryOnlyHelper) CheckAccess(_ context.Context, _ string, _ engine.GVR, _, _ string) (bool, error) {
	return true, nil
}

func hasControlOrEscape(s string) bool {
	for _, r := range s {
		if r == '\x1b' || unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func TestDiscoveryRegistryDiscoveredResourcesZeroNetworkAndBounded512(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("zero network when unloaded, offline nil returns empty, and defensive copy isolation", func(t *testing.T) {
		t.Parallel()

		src := &countingDiscoveryFake{
			version: &version.Info{Major: "1", Minor: "33", GitVersion: "v1.33.1"},
			allLists: []*metav1.APIResourceList{
				{
					GroupVersion: "cert-manager.io/v1",
					APIResources: []metav1.APIResource{
						{
							Name:         "certificates",
							SingularName: "certificate",
							Namespaced:   true,
							Kind:         "Certificate",
							ShortNames:   []string{"cert", "certs"},
							Verbs:        metav1.Verbs{"get", "list", "watch"},
						},
					},
				},
			},
		}

		reg := k8s.NewDiscoveryRegistry(src)
		if got := reg.DiscoveredResources(); len(got) != 0 {
			t.Fatalf("unloaded DiscoveredResources() = %+v, want empty", got)
		}
		if calls := src.totalCalls(); calls != 0 {
			t.Fatalf("unloaded DiscoveredResources() issued %d DiscoverySource calls, want 0", calls)
		}

		if _, err := reg.Capabilities(ctx); err != nil {
			t.Fatalf("Capabilities: %v", err)
		}
		callsAfterLoad := src.totalCalls()
		if callsAfterLoad == 0 {
			t.Fatalf("expected Capabilities to query DiscoverySource at least once")
		}

		snap1 := reg.DiscoveredResources()
		if src.totalCalls() != callsAfterLoad {
			t.Fatalf("DiscoveredResources() after load issued extra network calls: before=%d after=%d", callsAfterLoad, src.totalCalls())
		}
		if len(snap1) != 1 {
			t.Fatalf("len(DiscoveredResources()) = %d, want 1 (%+v)", len(snap1), snap1)
		}
		if snap1[0].GVR != engine.GVRCertManagerCerts || snap1[0].Kind != "Certificate" || snap1[0].Singular != "certificate" || !snap1[0].Namespaced {
			t.Fatalf("unexpected discovered resource: %+v", snap1[0])
		}
		if len(snap1[0].ShortNames) != 2 || snap1[0].ShortNames[0] != "cert" || snap1[0].ShortNames[1] != "certs" {
			t.Fatalf("ShortNames = %v, want [cert certs]", snap1[0].ShortNames)
		}

		// Mutating returned slice and nested ShortNames must not mutate cached registry state.
		snap1[0].Kind = "MUTATED"
		snap1[0].ShortNames[0] = "mutated"
		snap2 := reg.DiscoveredResources()
		if snap2[0].Kind != "Certificate" || snap2[0].ShortNames[0] != "cert" {
			t.Fatalf("DiscoveredResources() did not return a defensive copy: %+v", snap2[0])
		}

		// Offline nil DiscoverySource returns empty even after Capabilities.
		offline := k8s.NewDiscoveryRegistry(nil)
		if _, err := offline.Capabilities(ctx); err != nil {
			t.Fatalf("offline Capabilities: %v", err)
		}
		if got := offline.DiscoveredResources(); len(got) != 0 {
			t.Fatalf("offline DiscoveredResources() = %+v, want empty", got)
		}
	})

	t.Run("filtering subresources non-listable verbs sanitization malformed tokens and multi-version rank", func(t *testing.T) {
		t.Parallel()

		src := &countingDiscoveryFake{
			version: &version.Info{Major: "1", Minor: "33", GitVersion: "v1.33.1"},
			allLists: []*metav1.APIResourceList{
				{
					GroupVersion: "cert-manager.io/v1",
					APIResources: []metav1.APIResource{
						{
							Name:         "certificates",
							SingularName: "certificate",
							Namespaced:   true,
							Kind:         "Certificate",
							ShortNames:   []string{"cert", "certs"},
							Verbs:        metav1.Verbs{"get", "list", "watch"},
						},
						{
							Name:       "certificates/status",
							Namespaced: true,
							Kind:       "Certificate",
							Verbs:      metav1.Verbs{"get", "update"},
						},
					},
				},
				{
					GroupVersion: "argoproj.io/v1alpha1",
					APIResources: []metav1.APIResource{
						// Minimal fixture with empty Verbs MUST be preserved.
						{
							Name:       "applications",
							Namespaced: true,
							Kind:       "Application",
							ShortNames: []string{"app", "apps"},
						},
					},
				},
				{
					GroupVersion: "apiextensions.k8s.io/v1",
					APIResources: []metav1.APIResource{
						{
							Name:       "customresourcedefinitions",
							Namespaced: false,
							Kind:       "CustomResourceDefinition",
							ShortNames: []string{"crd", "crds"},
							Verbs:      metav1.Verbs{"get", "list"},
						},
					},
				},
				{
					GroupVersion: "authentication.k8s.io/v1",
					APIResources: []metav1.APIResource{
						// Explicit non-empty Verbs without "list" MUST be skipped.
						{
							Name:       "tokenreviews",
							Namespaced: false,
							Kind:       "TokenReview",
							Verbs:      metav1.Verbs{"create"},
						},
						{
							Name:       "getonly",
							Namespaced: true,
							Kind:       "GetOnly",
							Verbs:      metav1.Verbs{"get", "watch"},
						},
					},
				},
				{
					GroupVersion: "evil.io\x1b]52;c;cHduZWQ=\x07/v1",
					APIResources: []metav1.APIResource{
						{
							Name:         "widgets",
							SingularName: "\x1b[33mwidget\x1b[0m",
							Namespaced:   true,
							Kind:         "\x1b]52;c;cHduZWQ=\x07Evil\x1b[31mWidget\x1b[0m\n",
							ShortNames:   []string{"\x1b[32mwdg\x1b[0m", "wdg", "bad short", "bad\nshort", "-leadingdash", strings.Repeat("x", 129)},
							Verbs:        metav1.Verbs{"list"},
						},
						{Name: "", Namespaced: true, Kind: "Empty"},
						{Name: "bad name", Namespaced: true, Kind: "HasSpace"},
						{Name: "bad\nname", Namespaced: true, Kind: "HasNewline"},
						{Name: "-leadingdash", Namespaced: true, Kind: "LeadingDash"},
						{Name: strings.Repeat("a", 129), Namespaced: true, Kind: "TooLong"},
					},
				},
				{
					// Pure ANSI group must NOT degrade into core "" group.
					GroupVersion: "\x1b]52;c;evil\x07/v1",
					APIResources: []metav1.APIResource{
						{Name: "spoofedpods", Namespaced: true, Kind: "SpoofedPod"},
					},
				},
				{
					// Group with space must be rejected.
					GroupVersion: "bad group/v1",
					APIResources: []metav1.APIResource{
						{Name: "badgroupres", Namespaced: true, Kind: "BadGroup"},
					},
				},
				{
					// Multi-version test: v1beta1 listed before v1; v1 must win.
					GroupVersion: "demo.example.io/v1beta1",
					APIResources: []metav1.APIResource{
						{Name: "gadgets", Namespaced: true, Kind: "Gadget", ShortNames: []string{"gdg-beta"}},
					},
				},
				{
					GroupVersion: "demo.example.io/v1",
					APIResources: []metav1.APIResource{
						{Name: "gadgets", Namespaced: true, Kind: "Gadget", ShortNames: []string{"gdg"}},
					},
				},
			},
		}

		reg := k8s.NewDiscoveryRegistry(src)
		if _, err := reg.Capabilities(ctx); err != nil {
			t.Fatalf("Capabilities: %v", err)
		}
		got := reg.DiscoveredResources()

		byKey := make(map[string]engine.DiscoveredResource, len(got))
		for _, r := range got {
			if hasControlOrEscape(r.GVR.Group) || hasControlOrEscape(r.GVR.Version) || hasControlOrEscape(r.GVR.Resource) ||
				hasControlOrEscape(r.Kind) || hasControlOrEscape(r.Singular) {
				t.Errorf("unsanitized control/ANSI char leaked in resource: %+v", r)
			}
			for _, sn := range r.ShortNames {
				if hasControlOrEscape(sn) {
					t.Errorf("unsanitized control/ANSI char leaked in shortName %q of %+v", sn, r)
				}
			}
			byKey[r.GVR.Group+"/"+r.GVR.Resource] = r
		}

		if len(got) != 5 {
			t.Fatalf("len(DiscoveredResources()) = %d, want 5; got=%+v", len(got), got)
		}

		// Verify deterministic sort order by (Resource, Group).
		wantOrder := []string{
			"argoproj.io/applications",
			"cert-manager.io/certificates",
			"apiextensions.k8s.io/customresourcedefinitions",
			"demo.example.io/gadgets",
			"evil.io/widgets",
		}
		for i, wantKey := range wantOrder {
			gotKey := got[i].GVR.Group + "/" + got[i].GVR.Resource
			if gotKey != wantKey {
				t.Errorf("got[%d] = %q, want %q (all=%+v)", i, gotKey, wantKey, got)
			}
		}

		if crd := byKey["apiextensions.k8s.io/customresourcedefinitions"]; crd.Namespaced {
			t.Errorf("expected cluster-scoped CRD Namespaced=false, got true")
		}
		if gdg := byKey["demo.example.io/gadgets"]; gdg.GVR.Version != "v1" || len(gdg.ShortNames) != 1 || gdg.ShortNames[0] != "gdg" {
			t.Errorf("expected v1 gadgets to win over v1beta1, got %+v", gdg)
		}
		wdg := byKey["evil.io/widgets"]
		if wdg.Kind != "EvilWidget" || wdg.Singular != "widget" || len(wdg.ShortNames) != 1 || wdg.ShortNames[0] != "wdg" {
			t.Errorf("sanitized evil widget mismatch: %+v", wdg)
		}
		for _, forbidden := range []string{
			"cert-manager.io/certificates/status",
			"authentication.k8s.io/tokenreviews",
			"authentication.k8s.io/getonly",
			"/spoofedpods",
			"bad group/badgroupres",
		} {
			if _, exists := byKey[forbidden]; exists {
				t.Errorf("forbidden/malformed resource %q should have been filtered out", forbidden)
			}
		}
	})

	t.Run("Istio gw vs Gateway API gtw isolation in both discovery orders", func(t *testing.T) {
		t.Parallel()

		istioList := &metav1.APIResourceList{
			GroupVersion: "networking.istio.io/v1beta1",
			APIResources: []metav1.APIResource{
				{Name: "gateways", SingularName: "gateway", Namespaced: true, Kind: "Gateway", ShortNames: []string{"gw"}, Verbs: metav1.Verbs{"get", "list"}},
			},
		}
		gwAPIList := &metav1.APIResourceList{
			GroupVersion: "gateway.networking.k8s.io/v1",
			APIResources: []metav1.APIResource{
				{Name: "gateways", SingularName: "gateway", Namespaced: true, Kind: "Gateway", ShortNames: []string{"gw", "gtw"}, Verbs: metav1.Verbs{"get", "list"}},
			},
		}

		orders := []struct {
			name  string
			lists []*metav1.APIResourceList
		}{
			{"istio-first", []*metav1.APIResourceList{istioList, gwAPIList}},
			{"gateway-api-first", []*metav1.APIResourceList{gwAPIList, istioList}},
		}
		for _, tc := range orders {
			src := &countingDiscoveryFake{allLists: tc.lists}
			reg := k8s.NewDiscoveryRegistry(src)
			if _, err := reg.Capabilities(ctx); err != nil {
				t.Fatalf("%s Capabilities: %v", tc.name, err)
			}
			got := reg.DiscoveredResources()
			if len(got) != 2 {
				t.Fatalf("%s len(DiscoveredResources()) = %d, want 2 (%+v)", tc.name, len(got), got)
			}
			// Deterministic (Resource, Group) order: gateway.networking.k8s.io before networking.istio.io.
			gwRes := got[0]
			istioRes := got[1]
			if gwRes.GVR.Group != "gateway.networking.k8s.io" || istioRes.GVR.Group != "networking.istio.io" {
				t.Fatalf("%s unexpected sort order: %+v", tc.name, got)
			}
			for _, sn := range gwRes.ShortNames {
				if sn == "gw" {
					t.Errorf("%s gateway.networking.k8s.io gateways must NOT retain shortName gw: %v", tc.name, gwRes.ShortNames)
				}
			}
			if len(gwRes.ShortNames) != 1 || gwRes.ShortNames[0] != "gtw" {
				t.Errorf("%s gateway.networking.k8s.io ShortNames = %v, want [gtw]", tc.name, gwRes.ShortNames)
			}
			if len(istioRes.ShortNames) != 1 || istioRes.ShortNames[0] != "gw" {
				t.Errorf("%s networking.istio.io ShortNames = %v, want [gw]", tc.name, istioRes.ShortNames)
			}
		}
	})

	t.Run("bounded at 512 with deterministic sort independent of discovery order", func(t *testing.T) {
		t.Parallel()

		const totalCRDs = 1200
		forwardResources := make([]metav1.APIResource, 0, totalCRDs+2)
		for i := range totalCRDs {
			forwardResources = append(forwardResources, metav1.APIResource{
				Name:       fmt.Sprintf("crds-%04d", i),
				Namespaced: i%2 == 0,
				Kind:       fmt.Sprintf("CRD%04d", i),
				ShortNames: []string{fmt.Sprintf("c%04d", i)},
				Verbs:      metav1.Verbs{"get", "list"},
			})
		}
		forwardResources = append(forwardResources,
			metav1.APIResource{Name: "crds-0000/status", Namespaced: true, Kind: "CRD0000", Verbs: metav1.Verbs{"get"}},
			metav1.APIResource{Name: "nonlistable-0000", Namespaced: true, Kind: "NoList", Verbs: metav1.Verbs{"create"}},
		)

		reverseResources := make([]metav1.APIResource, len(forwardResources))
		for i := range forwardResources {
			reverseResources[i] = forwardResources[len(forwardResources)-1-i]
		}

		regFwd := k8s.NewDiscoveryRegistry(&countingDiscoveryFake{
			allLists: []*metav1.APIResourceList{{GroupVersion: "scale.example.io/v1", APIResources: forwardResources}},
		})
		regRev := k8s.NewDiscoveryRegistry(&countingDiscoveryFake{
			allLists: []*metav1.APIResourceList{{GroupVersion: "scale.example.io/v1", APIResources: reverseResources}},
		})
		if _, err := regFwd.Capabilities(ctx); err != nil {
			t.Fatalf("regFwd Capabilities: %v", err)
		}
		if _, err := regRev.Capabilities(ctx); err != nil {
			t.Fatalf("regRev Capabilities: %v", err)
		}

		gotFwd := regFwd.DiscoveredResources()
		gotRev := regRev.DiscoveredResources()
		if len(gotFwd) != engine.MaxDiscoveredPaletteResources {
			t.Fatalf("len(gotFwd) = %d, want %d", len(gotFwd), engine.MaxDiscoveredPaletteResources)
		}
		if len(gotRev) != engine.MaxDiscoveredPaletteResources {
			t.Fatalf("len(gotRev) = %d, want %d", len(gotRev), engine.MaxDiscoveredPaletteResources)
		}
		if gotFwd[0].GVR.Resource != "crds-0000" || gotFwd[len(gotFwd)-1].GVR.Resource != "crds-0511" {
			t.Fatalf("expected deterministic prefix [crds-0000..crds-0511], got first=%q last=%q",
				gotFwd[0].GVR.Resource, gotFwd[len(gotFwd)-1].GVR.Resource)
		}
		for i := range gotFwd {
			if i > 0 {
				prev, cur := gotFwd[i-1].GVR, gotFwd[i].GVR
				if prev.Resource > cur.Resource || (prev.Resource == cur.Resource && prev.Group > cur.Group) {
					t.Fatalf("DiscoveredResources not deterministically sorted at %d: %+v > %+v", i, prev, cur)
				}
			}
			if gotFwd[i].GVR != gotRev[i].GVR || gotFwd[i].Kind != gotRev[i].Kind {
				t.Fatalf("order-dependent discovery snapshot at %d: fwd=%+v rev=%+v", i, gotFwd[i], gotRev[i])
			}
		}
	})

	t.Run("CO-4 DirectReader and InformerReader auto-promoted DiscoveredResourceProvider parity and race safety", func(t *testing.T) {
		t.Parallel()

		lists := []*metav1.APIResourceList{
			{
				GroupVersion: "cert-manager.io/v1",
				APIResources: []metav1.APIResource{
					{Name: "certificates", SingularName: "certificate", Namespaced: true, Kind: "Certificate", ShortNames: []string{"cert"}, Verbs: metav1.Verbs{"get", "list"}},
				},
			},
			{
				GroupVersion: "networking.istio.io/v1beta1",
				APIResources: []metav1.APIResource{
					{Name: "gateways", SingularName: "gateway", Namespaced: true, Kind: "Gateway", ShortNames: []string{"gw"}, Verbs: metav1.Verbs{"get", "list"}},
				},
			},
		}

		directSrc := &countingDiscoveryFake{allLists: lists}
		directReader := k8s.NewDirectReader(&discoveryOnlyHelper{disc: directSrc}, nil, "ctx-direct")
		defer directReader.Close()

		informerSrc := &countingDiscoveryFake{allLists: lists}
		informerReader := k8s.NewInformerReader(&discoveryOnlyHelper{disc: informerSrc}, nil, "ctx-informer", k8s.InformerOptions{})
		defer informerReader.Close()

		var directProv engine.DiscoveredResourceProvider = directReader
		var informerProv engine.DiscoveredResourceProvider = informerReader

		// Zero network before Capabilities is called.
		if got := directProv.DiscoveredResources(); len(got) != 0 || directSrc.totalCalls() != 0 {
			t.Fatalf("unloaded DirectReader.DiscoveredResources = (%+v, calls=%d), want empty and 0 calls", got, directSrc.totalCalls())
		}
		if got := informerProv.DiscoveredResources(); len(got) != 0 || informerSrc.totalCalls() != 0 {
			t.Fatalf("unloaded InformerReader.DiscoveredResources = (%+v, calls=%d), want empty and 0 calls", got, informerSrc.totalCalls())
		}

		if _, err := directReader.Capabilities(ctx); err != nil {
			t.Fatalf("directReader.Capabilities: %v", err)
		}
		if _, err := informerReader.Capabilities(ctx); err != nil {
			t.Fatalf("informerReader.Capabilities: %v", err)
		}

		gotDirect := directProv.DiscoveredResources()
		gotInformer := informerProv.DiscoveredResources()
		if len(gotDirect) != 2 || len(gotInformer) != 2 {
			t.Fatalf("DirectReader/InformerReader DiscoveredResources lengths = (%d, %d), want (2, 2)", len(gotDirect), len(gotInformer))
		}
		for i := range gotDirect {
			if gotDirect[i].GVR != gotInformer[i].GVR || gotDirect[i].Kind != gotInformer[i].Kind {
				t.Fatalf("DirectReader vs InformerReader parity mismatch at %d: %+v vs %+v", i, gotDirect[i], gotInformer[i])
			}
		}

		// Concurrent readers under -race.
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				res := informerProv.DiscoveredResources()
				if len(res) != 2 {
					t.Errorf("concurrent InformerReader.DiscoveredResources len = %d, want 2", len(res))
				}
			}()
		}
		wg.Wait()

		// Nil receiver safety.
		var nilDirect *k8s.DirectReader
		if got := nilDirect.DiscoveredResources(); len(got) != 0 {
			t.Errorf("nil DirectReader.DiscoveredResources() = %+v, want nil", got)
		}
		var zeroInformer k8s.InformerReader
		if got := zeroInformer.DiscoveredResources(); len(got) != 0 {
			t.Errorf("zero InformerReader.DiscoveredResources() = %+v, want nil", got)
		}
	})
}
