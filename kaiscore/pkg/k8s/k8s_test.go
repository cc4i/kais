package k8s_test

import (
	"context"
	"fmt"
	"io"
	"testing"
	"time"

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
