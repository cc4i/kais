package k8s_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	authv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/apimachinery/pkg/watch"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
)

// Compile-time S3 interface satisfaction checks for DirectReader and InformerReader.
var (
	_ engine.BoundedListReader   = (*k8s.DirectReader)(nil)
	_ engine.ClusterMutator      = (*k8s.DirectReader)(nil)
	_ engine.PDBEvaluator        = (*k8s.DirectReader)(nil)
	_ engine.RolloutWatcher      = (*k8s.DirectReader)(nil)
	_ engine.BoundedListReader   = (*k8s.InformerReader)(nil)
	_ engine.WatchChangeNotifier = (*k8s.InformerReader)(nil)
	_ engine.ClusterMutator      = (*k8s.InformerReader)(nil)
	_ engine.PDBEvaluator        = (*k8s.InformerReader)(nil)
	_ engine.RolloutWatcher      = (*k8s.InformerReader)(nil)
)

// TestDirectReaderCanIBypassesCacheForSecrets verifies CO-4: DirectReader.CanI must
// bypass its 5-minute read cache for v1/secrets so RBAC revocations take effect live.
func TestDirectReaderCanIBypassesCacheForSecrets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	typed := k8sfake.NewClientset()
	var secretCalls atomic.Int32
	var podCalls atomic.Int32
	var secretAllowed atomic.Bool
	secretAllowed.Store(true)

	typed.PrependReactor("create", "selfsubjectaccessreviews", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		ca := action.(k8stesting.CreateAction)
		sar := ca.GetObject().(*authv1.SelfSubjectAccessReview).DeepCopy()
		ra := sar.Spec.ResourceAttributes
		if ra.Group == "" && ra.Resource == "secrets" {
			secretCalls.Add(1)
			sar.Status.Allowed = secretAllowed.Load()
			return true, sar, nil
		}
		podCalls.Add(1)
		sar.Status.Allowed = true
		return true, sar, nil
	})

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(newTestScheme(), map[schema.GroupVersionResource]string{
		{Version: "v1", Resource: "pods"}:    "PodList",
		{Version: "v1", Resource: "secrets"}: "SecretList",
	})
	reader := k8s.NewDirectReader(&fakeClusterHelper{typed: typed}, dyn, "prod-gke")
	defer reader.Close()

	// Non-secret read-only verb still caches within TTL.
	if ok, err := reader.CanI(ctx, "prod", engine.GVRPods, "", "list"); err != nil || !ok {
		t.Fatalf("CanI(pods, list) #1 = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := reader.CanI(ctx, "prod", engine.GVRPods, "", "list"); err != nil || !ok {
		t.Fatalf("CanI(pods, list) #2 = (%v, %v), want (true, nil)", ok, err)
	}
	if got := podCalls.Load(); got != 1 {
		t.Fatalf("expected pod read CanI cached (1 SAR), got %d", got)
	}

	// Secret read MUST bypass canICache so live revocation takes effect immediately.
	if ok, err := reader.CanI(ctx, "prod", engine.GVRSecrets, "app-creds", "get"); err != nil || !ok {
		t.Fatalf("CanI(secrets, get) #1 = (%v, %v), want (true, nil)", ok, err)
	}
	secretAllowed.Store(false)
	if ok, err := reader.CanI(ctx, "prod", engine.GVRSecrets, "app-creds", "get"); err != nil || ok {
		t.Fatalf("CanI(secrets, get) #2 after live revocation = (%v, %v), want (false, nil)", ok, err)
	}
	if got := secretCalls.Load(); got != 2 {
		t.Fatalf("expected 2 live SAR calls for v1/secrets (0 cache hits), got %d", got)
	}
}

func TestDirectReaderListBoundedDefaultsHardCapAndMetadata(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	makePagedDyn := func(totalItems int) (*dynamicfake.FakeDynamicClient, *atomic.Int32) {
		gvrListKinds := map[schema.GroupVersionResource]string{
			{Version: "v1", Resource: "pods"}: "PodList",
		}
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(newTestScheme(), gvrListKinds)
		var pages atomic.Int32
		dyn.PrependReactor("list", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
			la := action.(k8stesting.ListAction)
			_ = la
			p := int(pages.Add(1))
			pageSize := 500
			start := (p - 1) * pageSize
			if start >= totalItems {
				return true, &unstructured.UnstructuredList{
					Object: map[string]any{"apiVersion": "v1", "kind": "PodList", "metadata": map[string]any{}},
				}, nil
			}
			end := start + pageSize
			if end > totalItems {
				end = totalItems
			}
			items := make([]unstructured.Unstructured, 0, end-start)
			for i := start; i < end; i++ {
				items = append(items, unstructured.Unstructured{
					Object: map[string]any{
						"apiVersion": "v1",
						"kind":       "Pod",
						"metadata":   map[string]any{"name": fmt.Sprintf("pod-%05d", i), "namespace": "prod"},
					},
				})
			}
			meta := map[string]any{}
			if end < totalItems {
				meta["continue"] = fmt.Sprintf("tok-%d", p+1)
			}
			return true, &unstructured.UnstructuredList{
				Object: map[string]any{"apiVersion": "v1", "kind": "PodList", "metadata": meta},
				Items:  items,
			}, nil
		})
		return dyn, &pages
	}

	t.Run("default MaxItems=5000 stops at 10 pages with Truncated=true", func(t *testing.T) {
		t.Parallel()
		dyn, pages := makePagedDyn(12000)
		reader := k8s.NewDirectReader(nil, dyn, "prod-gke")
		defer reader.Close()

		docs, meta, err := reader.ListBounded(ctx, engine.GVRPods, engine.ListOptions{Namespace: "prod"})
		if err != nil {
			t.Fatalf("ListBounded: %v", err)
		}
		if len(docs) != 5000 || meta.ItemCount != 5000 || !meta.Truncated {
			t.Fatalf("ListBounded = (len=%d, meta=%+v), want (5000, Truncated=true)", len(docs), meta)
		}
		if gotPages := pages.Load(); gotPages != 10 {
			t.Fatalf("fetched %d pages, want exactly 10", gotPages)
		}
	})

	t.Run("exact 5000 items without continue returns Truncated=false", func(t *testing.T) {
		t.Parallel()
		dyn, pages := makePagedDyn(5000)
		reader := k8s.NewDirectReader(nil, dyn, "prod-gke")
		defer reader.Close()

		docs, meta, err := reader.ListBounded(ctx, engine.GVRPods, engine.ListOptions{Namespace: "prod"})
		if err != nil {
			t.Fatalf("ListBounded exact: %v", err)
		}
		if len(docs) != 5000 || meta.ItemCount != 5000 || meta.Truncated {
			t.Fatalf("ListBounded exact = (len=%d, meta=%+v), want (5000, Truncated=false)", len(docs), meta)
		}
		if gotPages := pages.Load(); gotPages != 10 {
			t.Fatalf("fetched %d pages, want 10", gotPages)
		}
	})

	t.Run("hard cap 20000 clamps oversized MaxItems", func(t *testing.T) {
		t.Parallel()
		dyn, pages := makePagedDyn(25000)
		reader := k8s.NewDirectReader(nil, dyn, "prod-gke")
		defer reader.Close()

		docs, meta, err := reader.ListBounded(ctx, engine.GVRPods, engine.ListOptions{Namespace: "prod", MaxItems: 30000})
		if err != nil {
			t.Fatalf("ListBounded hard cap: %v", err)
		}
		if len(docs) != 20000 || meta.ItemCount != 20000 || !meta.Truncated {
			t.Fatalf("ListBounded hard cap = (len=%d, meta=%+v), want (20000, Truncated=true)", len(docs), meta)
		}
		if gotPages := pages.Load(); gotPages != 40 {
			t.Fatalf("fetched %d pages, want 40", gotPages)
		}
	})
}

func TestDirectReaderPodLogsStreamingFollowAndTimestamps(t *testing.T) {
	t.Parallel()

	var capturedQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/namespaces/prod/pods/denied-pod/log" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("forbidden pod logs"))
			return
		}
		if r.URL.Path == "/api/v1/namespaces/prod/pods/stream-pod/log" {
			capturedQuery = r.URL.RawQuery
			flusher, _ := w.(http.Flusher)
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "2026-12-09T01:00:00Z line-1\n")
			if flusher != nil {
				flusher.Flush()
			}
			// Sleep longer than rest.Config.Timeout (120ms) to prove follow uses timeout-free streaming client.
			select {
			case <-time.After(220 * time.Millisecond):
				_, _ = io.WriteString(w, "2026-12-09T01:00:01Z line-2\n")
				if flusher != nil {
					flusher.Flush()
				}
			case <-r.Context().Done():
				return
			}
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{
		Host:    srv.URL,
		Timeout: 120 * time.Millisecond,
	}, "prod-gke")
	if err != nil {
		t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
	}
	defer reader.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	rc, err := reader.PodLogs(ctx, "prod", "stream-pod", "app", engine.LogOptions{
		Follow:     true,
		Timestamps: true,
		TailLines:  50,
	})
	if err != nil {
		t.Fatalf("PodLogs follow: %v", err)
	}
	body, readErr := io.ReadAll(rc)
	_ = rc.Close()
	if readErr != nil {
		t.Fatalf("ReadAll follow stream: %v", readErr)
	}
	if !strings.Contains(capturedQuery, "follow=true") || !strings.Contains(capturedQuery, "timestamps=true") || !strings.Contains(capturedQuery, "container=app") {
		t.Errorf("unexpected PodLogs query: %q", capturedQuery)
	}
	if !strings.Contains(string(body), "line-1") || !strings.Contains(string(body), "line-2") {
		t.Errorf("expected both streamed lines past client timeout, got: %q", string(body))
	}

	_, err = reader.PodLogs(ctx, "prod", "denied-pod", "app", engine.LogOptions{Follow: true})
	if !errors.Is(err, engine.ErrForbidden) {
		t.Fatalf("403 PodLogs err = %v, want errors.Is(_, engine.ErrForbidden)", err)
	}
}

func TestDirectReaderClusterMutatorPDBAndRolloutInterfaces(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	var (
		mu             sync.Mutex
		deletedDryRun  string
		deletedPath    string
		createdDryRun  string
		evictPath      string
		evictDryRun    string
		evictBodyKind  string
		evictReturn429 atomic.Bool
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodDelete && r.URL.Path == "/apis/apps/v1/namespaces/prod/deployments/api":
			var delBody metav1.DeleteOptions
			_ = json.NewDecoder(r.Body).Decode(&delBody)
			mu.Lock()
			deletedPath = r.URL.Path
			if len(delBody.DryRun) > 0 {
				deletedDryRun = delBody.DryRun[0]
			}
			mu.Unlock()
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Success"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/apis/batch/v1/namespaces/prod/jobs":
			mu.Lock()
			createdDryRun = r.URL.Query().Get("dryRun")
			mu.Unlock()
			_, _ = w.Write([]byte(`{"apiVersion":"batch/v1","kind":"Job","metadata":{"name":"manual-1","namespace":"prod","resourceVersion":"11"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/prod/pods/api-0/eviction":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			evictPath = r.URL.Path
			evictDryRun = r.URL.Query().Get("dryRun")
			evictBodyKind, _ = body["kind"].(string)
			mu.Unlock()
			if evictReturn429.Load() {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"TooManyRequests","message":"Cannot evict pod as it would violate the pod's disruption budget.","code":429}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"policy/v1","kind":"Eviction","metadata":{"name":"api-0","namespace":"prod"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/apis/policy/v1/namespaces/prod/poddisruptionbudgets":
			_, _ = w.Write([]byte(`{"apiVersion":"policy/v1","kind":"PodDisruptionBudgetList","items":[{"apiVersion":"policy/v1","kind":"PodDisruptionBudget","metadata":{"name":"api-pdb","namespace":"prod"},"spec":{"selector":{"matchLabels":{"app":"api"}}},"status":{"disruptionsAllowed":0,"currentHealthy":2,"desiredHealthy":2,"expectedPods":2}}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/prod/deployments/api":
			_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"prod","generation":3},"spec":{"replicas":2,"selector":{"matchLabels":{"app":"api"}},"template":{"metadata":{"labels":{"app":"api"}}}},"status":{"observedGeneration":3,"replicas":2,"updatedReplicas":2,"readyReplicas":2,"availableReplicas":2}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/prod/pods":
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"PodList","items":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "prod-gke")
	if err != nil {
		t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
	}
	defer reader.Close()

	gp := int64(30)
	if err := reader.Delete(ctx, engine.GVRDeployments, "prod", "api", engine.DeleteOptions{
		DryRun:             true,
		GracePeriodSeconds: &gp,
		PropagationPolicy:  "Background",
	}); err != nil {
		t.Fatalf("Delete dryRun: %v", err)
	}
	mu.Lock()
	if deletedPath != "/apis/apps/v1/namespaces/prod/deployments/api" || deletedDryRun != "All" {
		t.Errorf("Delete saw path=%q dryRun=%q", deletedPath, deletedDryRun)
	}
	mu.Unlock()

	if err := reader.Delete(ctx, engine.GVRDeployments, "prod", "api", engine.DeleteOptions{PropagationPolicy: "Bogus"}); err == nil {
		t.Errorf("Delete with invalid propagation policy should fail")
	}

	created, err := reader.Create(ctx, engine.GVRJobs, "prod", map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata":   map[string]any{"name": "manual-1"},
	}, true)
	if err != nil || created == nil || created.Ref.Name != "manual-1" {
		t.Fatalf("Create dryRun = (%+v, %v), want manual-1", created, err)
	}
	mu.Lock()
	if createdDryRun != "All" {
		t.Errorf("Create dryRun=%q, want All", createdDryRun)
	}
	mu.Unlock()

	if err := reader.EvictPod(ctx, "prod", "api-0", &gp, true); err != nil {
		t.Fatalf("EvictPod dryRun: %v", err)
	}
	mu.Lock()
	if evictPath != "/api/v1/namespaces/prod/pods/api-0/eviction" || evictDryRun != "All" || evictBodyKind != "Eviction" {
		t.Errorf("EvictPod saw path=%q dryRun=%q kind=%q", evictPath, evictDryRun, evictBodyKind)
	}
	mu.Unlock()

	evictReturn429.Store(true)
	evictErr := reader.EvictPod(ctx, "prod", "api-0", nil, false)
	if evictErr == nil || !apierrors.IsTooManyRequests(evictErr) {
		t.Fatalf("EvictPod 429 err = %v, want apierrors.IsTooManyRequests", evictErr)
	}

	warnings, blocked := reader.EvaluatePDBBlockers(ctx, engine.GVRDeployments, "prod", "api", "")
	if !blocked || len(warnings) == 0 {
		t.Fatalf("EvaluatePDBBlockers = (%v, %v), want blocked=true with warning", warnings, blocked)
	}

	rs := reader.WatchRollout(ctx, engine.GVRDeployments, "prod", "api", 3, nil)
	if rs == nil || rs.State != "ready" {
		t.Fatalf("WatchRollout(deployment) = %+v, want ready", rs)
	}
	na := reader.WatchRollout(ctx, engine.GVRConfigMaps, "prod", "cfg", 1, nil)
	if na == nil || na.State != "not-applicable" {
		t.Fatalf("WatchRollout(configmap) = %+v, want not-applicable", na)
	}
}

// TestInformerReaderInitialListCapAbortsAndFallsBack verifies CO-6: InformerReader caps
// initial ListWatch pagination at MaxItems=10,000, aborts informer promotion cleanly on
// truncation, marks the scope bypassed, and falls back to bounded DirectReader.ListBounded.
func TestInformerReaderInitialListCapAbortsAndFallsBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Use a real HTTP API server mock so Continue tokens and page counts are exact.
	var httpListCalls atomic.Int32
	var httpWatchCalls atomic.Int32
	var highestPageRequested atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/namespaces/huge/pods" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("watch") == "true" {
			httpWatchCalls.Add(1)
			w.WriteHeader(http.StatusOK)
			return
		}
		httpListCalls.Add(1)
		cont := r.URL.Query().Get("continue")
		page := 1
		if strings.HasPrefix(cont, "p-") {
			if parsed, err := strconv.Atoi(strings.TrimPrefix(cont, "p-")); err == nil {
				page = parsed
			}
		}
		for {
			prev := highestPageRequested.Load()
			if int32(page) <= prev || highestPageRequested.CompareAndSwap(prev, int32(page)) {
				break
			}
		}
		items := make([]map[string]any, 500)
		for i := range items {
			items[i] = map[string]any{
				"apiVersion": "v1",
				"kind":       "Pod",
				"metadata": map[string]any{
					"name":      fmt.Sprintf("pod-%02d-%03d", page, i),
					"namespace": "huge",
					"annotations": map[string]any{
						"kubectl.kubernetes.io/last-applied-configuration": `{"huge":"blob"}`,
					},
				},
			}
		}
		meta := map[string]any{"resourceVersion": "500"}
		if page < 24 { // 24 * 500 = 12,000 pods
			meta["continue"] = fmt.Sprintf("p-%d", page+1)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"apiVersion": "v1",
			"kind":       "PodList",
			"metadata":   meta,
			"items":      items,
		})
	}))
	defer srv.Close()

	direct, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "scale-gke")
	if err != nil {
		t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
	}
	inf := k8s.NewInformerReaderFromDirect(direct, k8s.InformerOptions{
		MaxNamespaces: 8,
		// Generous timeout: the 10,000-item cap (not the sync timeout) must end the initial list,
		// even on slow, contended CI runners.
		SyncTimeout: 30 * time.Second,
	})
	defer inf.Close()

	docs, meta, err := inf.ListBounded(ctx, engine.GVRPods, engine.ListOptions{Namespace: "huge"})
	if err != nil {
		t.Fatalf("InformerReader.ListBounded on 12k namespace: %v", err)
	}
	if len(docs) != 5000 || meta.ItemCount != 5000 || !meta.Truncated {
		t.Fatalf("fallback ListBounded = (len=%d, meta=%+v), want (5000, Truncated=true)", len(docs), meta)
	}
	// Initial list MUST stop at page 20 (10,000 items) and never fetch page 21..24!
	if got := highestPageRequested.Load(); got != 20 {
		t.Fatalf("highest page requested = %d, want exactly 20 (10,000-item initial list cap)", got)
	}
	// 20 pages for capped initial list + 10 pages for DirectReader.ListBounded(5000) = 30 calls.
	callsAfterFirst := httpListCalls.Load()
	if callsAfterFirst != 30 {
		t.Fatalf("list calls after first call = %d, want 30 (20 capped initial + 10 bounded fallback)", callsAfterFirst)
	}
	if got := httpWatchCalls.Load(); got != 0 {
		t.Fatalf("aborted informer must not open watch stream, got %d watch calls", got)
	}

	// Verify reflector stopped cleanly (zero background retries) and scope stays bypassed!
	time.Sleep(100 * time.Millisecond)
	if afterWait := httpListCalls.Load(); afterWait != callsAfterFirst {
		t.Fatalf("aborted reflector kept spinning in background: calls grew from %d to %d", callsAfterFirst, afterWait)
	}

	// Second call must go straight to bypassed DirectReader.ListBounded (10 pages, NOT 20+10).
	docs2, meta2, err := inf.ListBounded(ctx, engine.GVRPods, engine.ListOptions{Namespace: "huge"})
	if err != nil || len(docs2) != 5000 || !meta2.Truncated {
		t.Fatalf("second ListBounded = (len=%d, meta=%+v, err=%v)", len(docs2), meta2, err)
	}
	if delta := httpListCalls.Load() - callsAfterFirst; delta != 10 {
		t.Fatalf("bypassed second ListBounded made %d list calls, want 10 (direct fallback only)", delta)
	}
}

func TestInformerReaderSkipsSecretsNonWatchableAndHandles403Fallback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	metricsPodGVR := engine.GVR{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "pods"}
	noWatchGVR := engine.GVR{Group: "custom.example.io", Version: "v1", Resource: "snapshots"}

	gvrListKinds := map[schema.GroupVersionResource]string{
		{Version: "v1", Resource: "secrets"}:                               "SecretList",
		{Version: "v1", Resource: "pods"}:                                  "PodList",
		{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "pods"}:    "PodMetricsList",
		{Group: "custom.example.io", Version: "v1", Resource: "snapshots"}: "SnapshotList",
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		newTestScheme(),
		gvrListKinds,
		&unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "s1", "namespace": "prod"}}},
		makePodObj("prod", "pod-1", false),
		&unstructured.Unstructured{Object: map[string]any{"apiVersion": "custom.example.io/v1", "kind": "Snapshot", "metadata": map[string]any{"name": "snap-1", "namespace": "prod"}}},
	)
	dyn.PrependReactor("list", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if action.GetResource().Group == "metrics.k8s.io" {
			return true, &unstructured.UnstructuredList{
				Object: map[string]any{"apiVersion": "metrics.k8s.io/v1beta1", "kind": "PodMetricsList"},
				Items: []unstructured.Unstructured{
					{Object: map[string]any{"apiVersion": "metrics.k8s.io/v1beta1", "kind": "PodMetrics", "metadata": map[string]any{"name": "pod-1", "namespace": "prod"}}},
				},
			}, nil
		}
		return false, nil, nil
	})

	var secretWatchCalls, metricsWatchCalls, noWatchCalls, allNSPodWatchCalls atomic.Int32
	dyn.PrependWatchReactor("secrets", func(_ k8stesting.Action) (bool, watch.Interface, error) {
		secretWatchCalls.Add(1)
		return true, watch.NewFake(), nil
	})
	dyn.PrependWatchReactor("pods", func(action k8stesting.Action) (bool, watch.Interface, error) {
		if action.GetResource().Group == "metrics.k8s.io" {
			metricsWatchCalls.Add(1)
			return true, watch.NewFake(), nil
		}
		if action.GetNamespace() == "" {
			allNSPodWatchCalls.Add(1)
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "", errors.New("cluster watch denied"))
		}
		return true, watch.NewFake(), nil
	})
	dyn.PrependWatchReactor("snapshots", func(_ k8stesting.Action) (bool, watch.Interface, error) {
		noWatchCalls.Add(1)
		return true, watch.NewFake(), nil
	})

	typed := k8sfake.NewClientset()
	disc := &mixedVersionDiscoveryFake{
		allLists: []*metav1.APIResourceList{
			{
				GroupVersion: "v1",
				APIResources: []metav1.APIResource{
					{Name: "pods", Namespaced: true, Kind: "Pod", Verbs: metav1.Verbs{"get", "list", "watch"}},
					{Name: "secrets", Namespaced: true, Kind: "Secret", Verbs: metav1.Verbs{"get", "list", "watch"}},
				},
			},
			{
				GroupVersion: "metrics.k8s.io/v1beta1",
				APIResources: []metav1.APIResource{
					{Name: "pods", Namespaced: true, Kind: "PodMetrics", Verbs: metav1.Verbs{"get", "list"}},
				},
			},
			{
				GroupVersion: "custom.example.io/v1",
				APIResources: []metav1.APIResource{
					{Name: "snapshots", Namespaced: true, Kind: "Snapshot", Verbs: metav1.Verbs{"get", "list"}},
				},
			},
		},
	}
	helper := &customDiscHelper{ClusterHelper: &fakeClusterHelper{typed: typed}, disc: disc}

	reader := k8s.NewInformerReader(helper, dyn, "prod-gke", k8s.InformerOptions{
		MaxNamespaces: 8,
		SyncTimeout:   250 * time.Millisecond,
	})
	defer reader.Close()

	// 1. v1/secrets MUST bypass informer pool (0 watches, empty ActiveNamespaces).
	secs, err := reader.List(ctx, engine.GVRSecrets, engine.ListOptions{Namespace: "prod"})
	if err != nil || len(secs) != 1 {
		t.Fatalf("List(secrets) = (%d, %v), want (1, nil)", len(secs), err)
	}
	if secretWatchCalls.Load() != 0 || len(reader.ActiveNamespaces()) != 0 {
		t.Fatalf("v1/secrets must not create informer: watchCalls=%d activeNS=%v", secretWatchCalls.Load(), reader.ActiveNamespaces())
	}

	// 2. metrics.k8s.io/* and non-watchable CRD MUST skip informer creation with 0 watch calls.
	mDocs, err := reader.List(ctx, metricsPodGVR, engine.ListOptions{Namespace: "prod"})
	if err != nil || len(mDocs) != 1 {
		t.Fatalf("List(metrics pods) = (%d, %v), want (1, nil)", len(mDocs), err)
	}
	sDocs, err := reader.List(ctx, noWatchGVR, engine.ListOptions{Namespace: "prod"})
	if err != nil || len(sDocs) != 1 {
		t.Fatalf("List(non-watchable CRD) = (%d, %v), want (1, nil)", len(sDocs), err)
	}
	if metricsWatchCalls.Load() != 0 || noWatchCalls.Load() != 0 {
		t.Fatalf("non-watchable GVRs attempted watch: metrics=%d custom=%d", metricsWatchCalls.Load(), noWatchCalls.Load())
	}

	// 3. All-namespaces Pods watch returning 403 closes reflector cleanly and falls back to DirectReader.
	allPods, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ""})
	if err != nil || len(allPods) != 1 {
		t.Fatalf("List(all-ns pods with 403 watch) = (%d, %v), want (1, nil)", len(allPods), err)
	}
	time.Sleep(150 * time.Millisecond)
	callsAfterFirst := allNSPodWatchCalls.Load()
	if callsAfterFirst > 1 {
		t.Fatalf("403 watch reflector spun in background: watchCalls=%d", callsAfterFirst)
	}
	// Second call must fall back without retrying the forbidden watch.
	allPods2, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ""})
	if err != nil || len(allPods2) != 1 {
		t.Fatalf("second List(all-ns pods) = (%d, %v), want (1, nil)", len(allPods2), err)
	}
	time.Sleep(100 * time.Millisecond)
	if allNSPodWatchCalls.Load() != callsAfterFirst {
		t.Fatalf("bypassed 403 watch scope re-attempted watch: before=%d after=%d", callsAfterFirst, allNSPodWatchCalls.Load())
	}
}

func TestInformerReaderClusterPoolSplitMetadataStripAndWatchNotifier(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	gvrListKinds := map[schema.GroupVersionResource]string{
		{Version: "v1", Resource: "nodes"}: "NodeList",
		{Version: "v1", Resource: "pods"}:  "PodList",
	}
	nodeObj := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "v1",
			"kind":       "Node",
			"metadata": map[string]any{
				"name": "node-1",
				"annotations": map[string]any{
					"kubectl.kubernetes.io/last-applied-configuration": `{"secret":"drop-me"}`,
					"keep": "yes",
				},
			},
		},
	}
	nodeObj.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "kubelet"}})

	initObjs := []k8sruntime.Object{nodeObj}
	for i := range 10 {
		p := makePodObj(fmt.Sprintf("ns-%02d", i), fmt.Sprintf("pod-%02d", i), true)
		p.SetAnnotations(map[string]string{
			"kubectl.kubernetes.io/last-applied-configuration": `{"large":"annotation"}`,
			"owner": "team-sre",
		})
		initObjs = append(initObjs, p)
	}

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(newTestScheme(), gvrListKinds, initObjs...)
	var nodeListCalls atomic.Int32
	dyn.PrependReactor("list", "nodes", func(_ k8stesting.Action) (bool, k8sruntime.Object, error) {
		nodeListCalls.Add(1)
		return false, nil, nil
	})
	podWatcher := watch.NewFake()
	defer podWatcher.Stop()
	dyn.PrependWatchReactor("pods", func(action k8stesting.Action) (bool, watch.Interface, error) {
		if action.GetNamespace() == "ns-09" {
			return true, podWatcher, nil
		}
		return true, watch.NewFake(), nil
	})

	reader := k8s.NewInformerReader(&fakeClusterHelper{typed: k8sfake.NewClientset()}, dyn, "prod-gke", k8s.InformerOptions{
		MaxNamespaces:  8,
		SyncTimeout:    1 * time.Second,
		NotifyDebounce: 25 * time.Millisecond,
	})
	defer reader.Close()

	// List cluster-scoped Nodes first.
	nodes, err := reader.List(ctx, engine.GVRNodes, engine.ListOptions{})
	if err != nil || len(nodes) != 1 {
		t.Fatalf("List(nodes) = (%d, %v), want (1, nil)", len(nodes), err)
	}
	if _, hasLastApplied := nodes[0].Annotations["kubectl.kubernetes.io/last-applied-configuration"]; hasLastApplied {
		t.Errorf("last-applied-configuration not stripped from cached Node")
	}
	if nodes[0].Annotations["keep"] != "yes" {
		t.Errorf("unrelated annotation should be preserved, got %v", nodes[0].Annotations)
	}

	// Navigate across 10 namespaces (> 8 LRU limit) -> evicts 2 namespaced pools, NOT Nodes!
	for i := range 10 {
		ns := fmt.Sprintf("ns-%02d", i)
		pods, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ns})
		if err != nil || len(pods) != 1 {
			t.Fatalf("List(%s) = (%d, %v), want (1, nil)", ns, len(pods), err)
		}
		if _, hasLA := pods[0].Annotations["kubectl.kubernetes.io/last-applied-configuration"]; hasLA {
			t.Errorf("last-applied-configuration leaked in %s", ns)
		}
		if meta, ok := pods[0].Raw["metadata"].(map[string]any); ok {
			if _, hasMF := meta["managedFields"]; hasMF {
				t.Errorf("managedFields leaked in %s", ns)
			}
		}
	}
	if got := len(reader.ActiveNamespaces()); got != 8 {
		t.Fatalf("ActiveNamespaces len = %d, want 8", got)
	}
	if got := reader.EvictedCount(); got != 2 {
		t.Fatalf("EvictedCount = %d, want 2", got)
	}

	// Nodes MUST still be served from cluster-scoped informer store with 0 additional List calls!
	nodes2, err := reader.List(ctx, engine.GVRNodes, engine.ListOptions{})
	if err != nil || len(nodes2) != 1 {
		t.Fatalf("second List(nodes) = (%d, %v), want (1, nil)", len(nodes2), err)
	}
	if got := nodeListCalls.Load(); got != 1 {
		t.Fatalf("cluster-scoped Node informer was evicted! nodeListCalls=%d, want 1", got)
	}

	// Test WatchChangeNotifier debounced signal and WatchVersion bump.
	subCtx, cancelSub := context.WithCancel(ctx)
	defer cancelSub()
	ch := reader.Subscribe(subCtx, engine.GVRPods, "ns-09")
	vBefore := reader.WatchVersion(engine.GVRPods, "ns-09")

	// Emit burst of 15 rapid watch add/modify events -> coalesced into debounced notification.
	for i := range 15 {
		upd := makePodObj("ns-09", fmt.Sprintf("live-pod-%d", i), true)
		upd.SetAnnotations(map[string]string{
			"kubectl.kubernetes.io/last-applied-configuration": `{"strip":"watch-event"}`,
		})
		podWatcher.Add(upd)
	}

	select {
	case <-ch:
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for debounced WatchChangeNotifier signal")
	}
	vAfter := reader.WatchVersion(engine.GVRPods, "ns-09")
	if vAfter <= vBefore {
		t.Fatalf("WatchVersion did not increment: before=%d after=%d", vBefore, vAfter)
	}

	// Verify watch-added object also had last-applied-configuration stripped via SetTransform.
	livePods, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: "ns-09"})
	if err != nil || len(livePods) < 2 {
		t.Fatalf("List(ns-09) after watch add = (%d, %v)", len(livePods), err)
	}
	for _, p := range livePods {
		if _, hasLA := p.Annotations["kubectl.kubernetes.io/last-applied-configuration"]; hasLA {
			t.Fatalf("watch-added pod %s retained last-applied-configuration", p.Ref.Name)
		}
	}

	// Cancelling subscriber context closes channel cleanly.
	cancelSub()
	select {
	case _, ok := <-ch:
		if ok {
			// Drain any buffered signal then expect close.
			select {
			case _, ok2 := <-ch:
				if ok2 {
					t.Fatal("expected closed channel after subscriber cancel")
				}
			case <-time.After(500 * time.Millisecond):
				t.Fatal("timed out waiting for subscriber channel close")
			}
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for subscriber channel close")
	}
}

func TestInformerReader200Node5000PodBoundedMemory(t *testing.T) {
	ctx := context.Background()

	gvrListKinds := map[schema.GroupVersionResource]string{
		{Version: "v1", Resource: "nodes"}: "NodeList",
		{Version: "v1", Resource: "pods"}:  "PodList",
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(newTestScheme(), gvrListKinds)

	bloatedLastApplied := strings.Repeat(`{"key":"value","padding":"0123456789abcdef"}`, 20)
	var nodeLists, podLists atomic.Int32

	dyn.PrependReactor("list", "nodes", func(_ k8stesting.Action) (bool, k8sruntime.Object, error) {
		nodeLists.Add(1)
		items := make([]unstructured.Unstructured, 200)
		for i := range items {
			u := unstructured.Unstructured{
				Object: map[string]any{
					"apiVersion": "v1",
					"kind":       "Node",
					"metadata": map[string]any{
						"name": fmt.Sprintf("gke-node-%03d", i),
						"annotations": map[string]any{
							"kubectl.kubernetes.io/last-applied-configuration": bloatedLastApplied,
						},
					},
					"status": map[string]any{
						"allocatable": map[string]any{"cpu": "16", "memory": "64Gi"},
					},
				},
			}
			u.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "kubelet"}})
			items[i] = u
		}
		return true, &unstructured.UnstructuredList{
			Object: map[string]any{"apiVersion": "v1", "kind": "NodeList", "metadata": map[string]any{"resourceVersion": "10"}},
			Items:  items,
		}, nil
	})
	dyn.PrependReactor("list", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		podLists.Add(1)
		ns := action.GetNamespace()
		items := make([]unstructured.Unstructured, 500) // 10 namespaces * 500 = 5,000 pods
		for i := range items {
			u := unstructured.Unstructured{
				Object: map[string]any{
					"apiVersion": "v1",
					"kind":       "Pod",
					"metadata": map[string]any{
						"name":      fmt.Sprintf("app-%s-%03d", ns, i),
						"namespace": ns,
						"labels":    map[string]any{"app": "svc"},
						"annotations": map[string]any{
							"kubectl.kubernetes.io/last-applied-configuration": bloatedLastApplied,
						},
					},
					"spec":   map[string]any{"nodeName": fmt.Sprintf("gke-node-%03d", i%200)},
					"status": map[string]any{"phase": "Running"},
				},
			}
			u.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "kube-controller-manager"}})
			items[i] = u
		}
		return true, &unstructured.UnstructuredList{
			Object: map[string]any{"apiVersion": "v1", "kind": "PodList", "metadata": map[string]any{"resourceVersion": "20"}},
			Items:  items,
		}, nil
	})
	dyn.PrependWatchReactor("*", func(_ k8stesting.Action) (bool, watch.Interface, error) {
		return true, watch.NewFake(), nil
	})

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	reader := k8s.NewInformerReader(&fakeClusterHelper{typed: k8sfake.NewClientset()}, dyn, "scale-200n-5kp", k8s.InformerOptions{
		MaxNamespaces: 8,
		SyncTimeout:   2 * time.Second,
	})
	defer reader.Close()

	nodes, err := reader.List(ctx, engine.GVRNodes, engine.ListOptions{})
	if err != nil || len(nodes) != 200 {
		t.Fatalf("List(nodes) = (%d, %v), want 200", len(nodes), err)
	}
	for i := range 10 {
		ns := fmt.Sprintf("ns-%02d", i)
		pods, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ns})
		if err != nil || len(pods) != 500 {
			t.Fatalf("List(%s) = (%d, %v), want 500", ns, len(pods), err)
		}
	}
	// Repeat reads on active namespace + nodes should serve from cache with 0 API calls.
	if _, err := reader.List(ctx, engine.GVRNodes, engine.ListOptions{}); err != nil {
		t.Fatalf("cached List(nodes): %v", err)
	}
	if _, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: "ns-09"}); err != nil {
		t.Fatalf("cached List(ns-09): %v", err)
	}
	if nodeLists.Load() != 1 || podLists.Load() != 10 {
		t.Fatalf("expected 1 node list & 10 pod lists, got nodes=%d pods=%d", nodeLists.Load(), podLists.Load())
	}

	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	var deltaBytes uint64
	if after.HeapAlloc > before.HeapAlloc {
		deltaBytes = after.HeapAlloc - before.HeapAlloc
	}
	const maxAllowedBytes = 250 << 20 // 250 MiB band from .sdlc/bands.yaml
	if deltaBytes > maxAllowedBytes {
		t.Fatalf("200-node/5000-pod heap delta = %d MiB, exceeds 250 MiB band", deltaBytes>>20)
	}
}

func TestAggregatedDiscoveryV2TwoRequestsLegacy8WorkerFallbackAndZeroResourceRetry(t *testing.T) {
	t.Parallel()

	t.Run("apidiscovery.k8s.io/v2 completes resource discovery in exactly 2 HTTP requests", func(t *testing.T) {
		t.Parallel()
		var resourceReqs atomic.Int32
		var apiAccept, apisAccept string
		var mu sync.Mutex

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/version":
				_ = json.NewEncoder(w).Encode(version.Info{Major: "1", Minor: "31", GitVersion: "v1.31.4"})
			case "/api":
				resourceReqs.Add(1)
				mu.Lock()
				apiAccept = r.Header.Get("Accept")
				mu.Unlock()
				_, _ = w.Write([]byte(`{
					"kind":"APIGroupDiscoveryList",
					"apiVersion":"apidiscovery.k8s.io/v2",
					"items":[{
						"metadata":{"name":""},
						"versions":[{
							"version":"v1",
							"freshness":"Current",
							"resources":[
								{
									"resource":"pods",
									"responseKind":{"group":"","version":"v1","kind":"Pod"},
									"scope":"Namespaced",
									"singularResource":"pod",
									"verbs":["get","list","watch","delete"],
									"shortNames":["po"],
									"subresources":[
										{"subresource":"ephemeralcontainers","responseKind":{"group":"","version":"v1","kind":"EphemeralContainers"},"verbs":["get","patch","update"]}
									]
								},
								{
									"resource":"nodes",
									"responseKind":{"group":"","version":"v1","kind":"Node"},
									"scope":"Cluster",
									"singularResource":"node",
									"verbs":["get","list","watch"],
									"shortNames":["no"]
								}
							]
						}]
					}]
				}`))
			case "/apis":
				resourceReqs.Add(1)
				mu.Lock()
				apisAccept = r.Header.Get("Accept")
				mu.Unlock()
				_, _ = w.Write([]byte(`{
					"kind":"APIGroupDiscoveryList",
					"apiVersion":"apidiscovery.k8s.io/v2",
					"items":[
						{
							"metadata":{"name":"apps"},
							"versions":[{
								"version":"v1",
								"freshness":"Current",
								"resources":[{
									"resource":"deployments",
									"responseKind":{"group":"apps","version":"v1","kind":"Deployment"},
									"scope":"Namespaced",
									"singularResource":"deployment",
									"verbs":["get","list","watch","patch"],
									"shortNames":["deploy"]
								}]
							}]
						},
						{
							"metadata":{"name":"metrics.k8s.io"},
							"versions":[{
								"version":"v1beta1",
								"freshness":"Current",
								"resources":[{
									"resource":"pods",
									"responseKind":{"group":"metrics.k8s.io","version":"v1beta1","kind":"PodMetrics"},
									"scope":"Namespaced",
									"verbs":["get","list"]
								}]
							}]
						},
						{
							"metadata":{"name":"custom.io"},
							"versions":[{
								"version":"v1",
								"freshness":"Current",
								"resources":[{
									"resource":"reports",
									"responseKind":{"group":"custom.io","version":"v1","kind":"Report"},
									"scope":"Cluster",
									"verbs":["get","list"],
									"shortNames":["rep"]
								}]
							}]
						}
					]
				}`))
			default:
				resourceReqs.Add(1)
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "k8s-131")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()

		ctx := context.Background()
		caps, err := reader.Capabilities(ctx)
		if err != nil {
			t.Fatalf("Capabilities: %v", err)
		}
		if !caps.EphemeralContainers || !caps.MetricsServer || !caps.SPDYOverWebSocket {
			t.Fatalf("unexpected caps from apidiscovery/v2: %+v", caps)
		}
		if got := resourceReqs.Load(); got != 2 {
			t.Fatalf("apidiscovery/v2 made %d resource HTTP requests, want exactly 2 (/api and /apis)", got)
		}
		wantAccept := "application/json;g=apidiscovery.k8s.io;v=v2;as=APIGroupDiscoveryList"
		mu.Lock()
		if !strings.Contains(apiAccept, wantAccept) || !strings.Contains(apisAccept, wantAccept) {
			t.Errorf("Accept headers missing v2 aggregated discovery: /api=%q /apis=%q", apiAccept, apisAccept)
		}
		mu.Unlock()

		// SupportsWatch distinguishes watchable vs non-watchable GVRs.
		if !reader.SupportsWatch(ctx, engine.GVRPods) || !reader.SupportsWatch(ctx, engine.GVRDeployments) {
			t.Errorf("expected Pods and Deployments to support watch")
		}
		if reader.SupportsWatch(ctx, engine.GVR{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "pods"}) {
			t.Errorf("metrics.k8s.io/v1beta1 pods must NOT support watch")
		}
		if reader.SupportsWatch(ctx, engine.GVR{Group: "custom.io", Version: "v1", Resource: "reports"}) {
			t.Errorf("custom.io/v1 reports (verbs=[get,list]) must NOT support watch")
		}
	})

	t.Run("legacy K8s <1.26 falls back to bounded 8-worker pool honoring caller ctx", func(t *testing.T) {
		t.Parallel()
		const numGroups = 48
		var inflight, maxInflight, groupFetches atomic.Int32

		groups := make([]metav1.APIGroup, 0, numGroups)
		for i := range numGroups {
			name := fmt.Sprintf("grp%02d.example.io", i)
			gv := name + "/v1"
			groups = append(groups, metav1.APIGroup{
				Name:             name,
				PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: gv, Version: "v1"},
				Versions:         []metav1.GroupVersionForDiscovery{{GroupVersion: gv, Version: "v1"}},
			})
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/version":
				_ = json.NewEncoder(w).Encode(version.Info{Major: "1", Minor: "25", GitVersion: "v1.25.12"})
			case "/api":
				// Legacy K8s <1.26 ignores apidiscovery/v2 Accept and returns APIVersions.
				_ = json.NewEncoder(w).Encode(metav1.APIVersions{Versions: []string{"v1"}})
			case "/api/v1":
				_ = json.NewEncoder(w).Encode(metav1.APIResourceList{
					GroupVersion: "v1",
					APIResources: []metav1.APIResource{{Name: "pods", Namespaced: true, Kind: "Pod", Verbs: metav1.Verbs{"get", "list", "watch"}}},
				})
			case "/apis":
				_ = json.NewEncoder(w).Encode(metav1.APIGroupList{Groups: groups})
			default:
				if strings.HasPrefix(r.URL.Path, "/apis/grp") {
					cur := inflight.Add(1)
					for {
						prev := maxInflight.Load()
						if cur <= prev || maxInflight.CompareAndSwap(prev, cur) {
							break
						}
					}
					time.Sleep(10 * time.Millisecond)
					inflight.Add(-1)
					groupFetches.Add(1)
					gv := strings.TrimPrefix(r.URL.Path, "/apis/")
					_ = json.NewEncoder(w).Encode(metav1.APIResourceList{
						GroupVersion: gv,
						APIResources: []metav1.APIResource{{Name: "items", Namespaced: true, Kind: "Item", Verbs: metav1.Verbs{"get", "list", "watch"}}},
					})
					return
				}
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "k8s-125")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		caps, err := reader.Capabilities(ctx)
		if err != nil {
			t.Fatalf("Capabilities legacy 48-group: %v", err)
		}
		if caps.Minor != 25 || caps.SPDYOverWebSocket {
			t.Fatalf("unexpected legacy caps: %+v", caps)
		}
		if got := groupFetches.Load(); got != numGroups {
			t.Fatalf("fetched %d legacy groups, want %d", got, numGroups)
		}
		if peak := maxInflight.Load(); peak > 8 || peak < 2 {
			t.Fatalf("legacy discovery max concurrency = %d, want 2..8", peak)
		}
	})

	t.Run("startup 0-resource failure leaves loaded=false and retries cleanly", func(t *testing.T) {
		t.Parallel()
		var serverUp atomic.Bool
		var attempts atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !serverUp.Load() {
				attempts.Add(1)
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/version":
				_ = json.NewEncoder(w).Encode(version.Info{Major: "1", Minor: "32", GitVersion: "v1.32.0"})
			case "/api":
				_, _ = w.Write([]byte(`{"kind":"APIGroupDiscoveryList","apiVersion":"apidiscovery.k8s.io/v2","items":[{"metadata":{"name":""},"versions":[{"version":"v1","freshness":"Current","resources":[{"resource":"pods","responseKind":{"version":"v1","kind":"Pod"},"scope":"Namespaced","verbs":["get","list","watch"]}]}]}]}`))
			case "/apis":
				_, _ = w.Write([]byte(`{"kind":"APIGroupDiscoveryList","apiVersion":"apidiscovery.k8s.io/v2","items":[{"metadata":{"name":"gateway.networking.k8s.io"},"versions":[{"version":"v1","freshness":"Current","resources":[{"resource":"gateways","responseKind":{"group":"gateway.networking.k8s.io","version":"v1","kind":"Gateway"},"scope":"Namespaced","verbs":["get","list","watch"]}]}]}]}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "flaky-start")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()

		ctx := context.Background()
		caps1, err := reader.Capabilities(ctx)
		if err != nil {
			t.Fatalf("first Capabilities on transient outage returned unexpected err: %v", err)
		}
		if caps1.GatewayAPI || attempts.Load() == 0 {
			t.Fatalf("expected initial discovery outage: caps1=%+v attempts=%d", caps1, attempts.Load())
		}

		// Server recovers -> next call MUST retry discovery cleanly because loaded stayed false!
		serverUp.Store(true)
		caps2, err := reader.Capabilities(ctx)
		if err != nil {
			t.Fatalf("second Capabilities after recovery: %v", err)
		}
		if !caps2.GatewayAPI || caps2.Minor != 32 {
			t.Fatalf("expected retried discovery after recovery: caps2=%+v", caps2)
		}
	})

	t.Run("v2beta1 with Stale freshness falls back to legacy endpoint for stale group", func(t *testing.T) {
		t.Parallel()
		var staleFallbackHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/version":
				_ = json.NewEncoder(w).Encode(version.Info{Major: "1", Minor: "28", GitVersion: "v1.28.5"})
			case "/api":
				_, _ = w.Write([]byte(`{"kind":"APIGroupDiscoveryList","apiVersion":"apidiscovery.k8s.io/v2beta1","items":[{"metadata":{"name":""},"versions":[{"version":"v1","freshness":"Current","resources":[{"resource":"pods","responseKind":{"version":"v1","kind":"Pod"},"scope":"Namespaced","verbs":["get","list","watch"]}]}]}]}`))
			case "/apis":
				_, _ = w.Write([]byte(`{"kind":"APIGroupDiscoveryList","apiVersion":"apidiscovery.k8s.io/v2beta1","items":[{"metadata":{"name":"cert-manager.io"},"versions":[{"version":"v1","freshness":"Stale","resources":[]}]}]}`))
			case "/apis/cert-manager.io/v1":
				staleFallbackHits.Add(1)
				_ = json.NewEncoder(w).Encode(metav1.APIResourceList{
					GroupVersion: "cert-manager.io/v1",
					APIResources: []metav1.APIResource{{Name: "certificates", Namespaced: true, Kind: "Certificate", ShortNames: []string{"cert"}, Verbs: metav1.Verbs{"get", "list", "watch"}}},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "k8s-128-stale")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()

		caps, err := reader.Capabilities(context.Background())
		if err != nil {
			t.Fatalf("Capabilities stale: %v", err)
		}
		if !caps.CertManager || staleFallbackHits.Load() != 1 {
			t.Fatalf("expected stale group fallback: CertManager=%v fallbackHits=%d", caps.CertManager, staleFallbackHits.Load())
		}
	})
}

type fakeCloser struct {
	closed atomic.Int32
}

func (f *fakeCloser) Close() error {
	f.closed.Add(1)
	return nil
}

type fakePFManager struct {
	mu         sync.Mutex
	startCalls int
	stopCalls  int
	closedCtxs []string
	nextAddr   string
	startErr   error
	lastReq    engine.PortForwardRequest
	activeByID map[string]engine.PortForwardInfo
}

func (m *fakePFManager) Start(_ context.Context, req engine.PortForwardRequest) (engine.PortForwardInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.startCalls++
	m.lastReq = req
	if m.startErr != nil {
		return engine.PortForwardInfo{}, m.startErr
	}
	id := fmt.Sprintf("pf-%d", m.startCalls)
	info := engine.PortForwardInfo{
		ID:         id,
		Context:    req.ContextName,
		Namespace:  req.Namespace,
		Target:     req.TargetKind + "/" + req.TargetName,
		LocalAddr:  m.nextAddr,
		RemotePort: req.RemotePort,
		Status:     "Active",
		StartedAt:  time.Now().UTC(),
		Internal:   req.Internal,
	}
	if m.activeByID == nil {
		m.activeByID = make(map[string]engine.PortForwardInfo)
	}
	m.activeByID[id] = info
	return info, nil
}

func (m *fakePFManager) Stop(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopCalls++
	delete(m.activeByID, id)
	return nil
}

func (m *fakePFManager) List(contextName string) []engine.PortForwardInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []engine.PortForwardInfo
	for _, v := range m.activeByID {
		if contextName == "" || v.Context == contextName {
			out = append(out, v)
		}
	}
	return out
}

func (m *fakePFManager) CloseContext(contextName string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closedCtxs = append(m.closedCtxs, contextName)
	for id, v := range m.activeByID {
		if v.Context == contextName {
			delete(m.activeByID, id)
		}
	}
}

func (m *fakePFManager) CloseAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.activeByID = nil
}

func TestKubeContextManagerWithOptionsInformersAndDialHook(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/version" {
			_ = json.NewEncoder(w).Encode(version.Info{Major: "1", Minor: "31", GitVersion: "v1.31.0"})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	kc := fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: dev-gke
clusters:
- name: dev-c
  cluster:
    server: %s
- name: prod-c
  cluster:
    server: %s
contexts:
- name: dev-gke
  context:
    cluster: dev-c
    user: u
- name: prod-gke
  context:
    cluster: prod-c
    user: u
users:
- name: u
  user:
    token: tok
`, srv.URL, srv.URL)

	var dialCalls atomic.Int32
	devCloser := &fakeCloser{}
	prodCloser := &fakeCloser{}
	pf := &fakePFManager{}

	mgr, err := k8s.NewKubeContextManagerWithOptions(writeKubeconfig(t, kc), "", k8s.KubeContextOptions{
		UseInformers: true,
		DialHook: func(ctxName string) (func(context.Context, string, string) (net.Conn, error), io.Closer, error) {
			cl := devCloser
			if ctxName == "prod-gke" {
				cl = prodCloser
			}
			return func(ctx context.Context, network, addr string) (net.Conn, error) {
				dialCalls.Add(1)
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			}, cl, nil
		},
		PortForwardManager: pf,
		HubbleConfig:       &config.HubbleRemoteConfig{AutoPortForward: true},
	})
	if err != nil {
		t.Fatalf("NewKubeContextManagerWithOptions: %v", err)
	}

	_, r, err := mgr.Current()
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	if _, ok := r.(*k8s.InformerReader); !ok {
		t.Fatalf("UseInformers=true returned %T, want *k8s.InformerReader", r)
	}
	if _, ok := r.(engine.WatchChangeNotifier); !ok {
		t.Fatalf("InformerReader must implement WatchChangeNotifier")
	}
	if _, err := r.Capabilities(context.Background()); err != nil {
		t.Fatalf("Capabilities via DialHook: %v", err)
	}
	if dialCalls.Load() == 0 {
		t.Fatalf("expected custom DialHook to be invoked")
	}

	// Switch context -> closes previous DialHook closer and notifies PF manager.
	if _, err := mgr.SwitchContext("prod-gke"); err != nil {
		t.Fatalf("SwitchContext(prod-gke): %v", err)
	}
	if devCloser.closed.Load() != 1 {
		t.Fatalf("expected dev DialHook closer invoked once on switch, got %d", devCloser.closed.Load())
	}

	mgr.Close()
	if prodCloser.closed.Load() != 1 {
		t.Fatalf("expected prod DialHook closer invoked once on Close, got %d", prodCloser.closed.Load())
	}
	pf.mu.Lock()
	closedLen := len(pf.closedCtxs)
	pf.mu.Unlock()
	if closedLen < 2 {
		t.Fatalf("expected PortForwardManager.CloseContext called on switch and Close, got %v", pf.closedCtxs)
	}

	// DialHook error must fail closed.
	mgrFail, err := k8s.NewKubeContextManagerWithOptions(writeKubeconfig(t, kc), "dev-gke", k8s.KubeContextOptions{
		DialHook: func(_ string) (func(context.Context, string, string) (net.Conn, error), io.Closer, error) {
			return nil, nil, errors.New("ssh known_hosts mismatch")
		},
	})
	if err != nil {
		t.Fatalf("NewKubeContextManagerWithOptions fail-case: %v", err)
	}
	defer mgrFail.Close()
	if _, _, err := mgrFail.Current(); err == nil || !strings.Contains(err.Error(), "known_hosts") {
		t.Fatalf("expected DialHook error to fail closed, got %v", err)
	}
}

type testCertBundle struct {
	caPEM         []byte
	serverCertPEM []byte
	serverKeyPEM  []byte
	clientCertPEM []byte
	clientKeyPEM  []byte
	serverTLS     *tls.Config
}

func generateTestMTLSBundle(t *testing.T) testCertBundle {
	t.Helper()
	now := time.Now().Add(-time.Hour)
	exp := time.Now().Add(24 * time.Hour)

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen CA key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-hubble-ca"},
		NotBefore:             now,
		NotAfter:              exp,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})

	makeLeaf := func(serial int64, cn string, extUsage x509.ExtKeyUsage, ips []net.IP) ([]byte, []byte, tls.Certificate) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("gen leaf key: %v", err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    now,
			NotAfter:     exp,
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{extUsage},
			IPAddresses:  ips,
			DNSNames:     []string{cn},
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
		if err != nil {
			t.Fatalf("create leaf cert: %v", err)
		}
		keyDER, _ := x509.MarshalECPrivateKey(key)
		certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
		pair, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			t.Fatalf("X509KeyPair: %v", err)
		}
		return certPEM, keyPEM, pair
	}

	sCertPEM, sKeyPEM, sPair := makeLeaf(2, "hubble-relay.internal", x509.ExtKeyUsageServerAuth, []net.IP{net.ParseIP("127.0.0.1")})
	cCertPEM, cKeyPEM, _ := makeLeaf(3, "hubble-client", x509.ExtKeyUsageClientAuth, nil)

	caPool := x509.NewCertPool()
	caPool.AppendCertsFromPEM(caPEM)

	return testCertBundle{
		caPEM:         caPEM,
		serverCertPEM: sCertPEM,
		serverKeyPEM:  sKeyPEM,
		clientCertPEM: cCertPEM,
		clientKeyPEM:  cKeyPEM,
		serverTLS: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{sPair},
			ClientCAs:    caPool,
			ClientAuth:   tls.RequireAndVerifyClientCert,
		},
	}
}

func startMockHubbleGRPC(t *testing.T, tlsCfg *tls.Config) (string, func()) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	opts := []grpc.ServerOption{
		grpc.ForceServerCodec(rawBytesCodecForTest{}),
		grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
			var req rawBytesFrameForTest
			if err := stream.RecvMsg(&req); err != nil {
				return err
			}
			f := rawBytesFrameForTest(encodeTestGetFlowsResponse(testFlowSpec{
				sec:     1700000200,
				verdict: 1,
				dir:     2,
				srcNS:   "prod",
				srcPod:  "web-1",
				dstNS:   "prod",
				dstPod:  "api-1",
				dstPort: 8080,
				tcp:     true,
			}))
			return stream.SendMsg(&f)
		}),
	}
	if tlsCfg != nil {
		opts = append(opts, grpc.Creds(credentials.NewTLS(tlsCfg)))
	}
	gsrv := grpc.NewServer(opts...)
	go func() { _ = gsrv.Serve(lis) }()
	return lis.Addr().String(), func() {
		gsrv.Stop()
		_ = lis.Close()
	}
}

func TestHubbleFlowsTLSAndLazyAutoPortForward(t *testing.T) {
	ctx := context.Background()

	t.Run("lazy auto-PF plaintext reuses tunnel and stops on Close", func(t *testing.T) {
		t.Setenv("KAIS_HUBBLE_RELAY_ADDR", "")
		hubbleAddr, stopHubble := startMockHubbleGRPC(t, nil)
		defer stopHubble()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Path == "/api/v1/namespaces/gke-managed-dpv2-observability/services/hubble-relay":
				_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Service","metadata":{"name":"hubble-relay","namespace":"gke-managed-dpv2-observability"},"spec":{"ports":[{"name":"grpc","port":80}]}}`))
			case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
				_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "dpv2-pf")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		pf := &fakePFManager{nextAddr: hubbleAddr}
		reader.SetPortForwardManager(pf)
		reader.SetHubbleConfig(config.HubbleRemoteConfig{AutoPortForward: true})

		snap1, err := reader.GetFlows(ctx, engine.FlowQuery{Namespace: "prod", Limit: 10})
		if err != nil {
			t.Fatalf("GetFlows #1: %v", err)
		}
		if !snap1.Available || snap1.Source != "hubble-grpc (auto-pf)" || len(snap1.Flows) != 1 {
			t.Fatalf("GetFlows #1 = %+v, want Available=true Source='hubble-grpc (auto-pf)'", snap1)
		}

		// Second call reuses existing supervised tunnel (Start still called once).
		snap2, err := reader.GetFlows(ctx, engine.FlowQuery{Namespace: "prod", Limit: 10})
		if err != nil || !snap2.Available {
			t.Fatalf("GetFlows #2 = (%+v, %v)", snap2, err)
		}
		pf.mu.Lock()
		starts := pf.startCalls
		req := pf.lastReq
		pf.mu.Unlock()
		if starts != 1 || req.TargetKind != "services" || req.TargetName != "hubble-relay" || req.RemotePort != 80 || !req.Internal {
			t.Fatalf("unexpected PF start calls=%d req=%+v", starts, req)
		}

		reader.Close()
		pf.mu.Lock()
		stops := pf.stopCalls
		pf.mu.Unlock()
		if stops != 1 {
			t.Fatalf("expected Close to stop internal Hubble PF once, got %d", stops)
		}
	})

	t.Run("mTLS PEM files succeed, untrusted cert fails closed, symlink and 0644 key rejected", func(t *testing.T) {
		bundle := generateTestMTLSBundle(t)
		hubbleAddr, stopHubble := startMockHubbleGRPC(t, bundle.serverTLS)
		defer stopHubble()

		t.Setenv("KAIS_HUBBLE_RELAY_ADDR", hubbleAddr)
		tmp := t.TempDir()
		caPath := filepath.Join(tmp, "ca.crt")
		certPath := filepath.Join(tmp, "client.crt")
		keyPath := filepath.Join(tmp, "client.key")
		_ = os.WriteFile(caPath, bundle.caPEM, 0o600)
		_ = os.WriteFile(certPath, bundle.clientCertPEM, 0o600)
		_ = os.WriteFile(keyPath, bundle.clientKeyPEM, 0o600)

		reader := k8s.NewDirectReader(nil, nil, "dpv2-mtls")
		defer reader.Close()
		reader.SetHubbleConfig(config.HubbleRemoteConfig{
			TLS:        true,
			CAFile:     caPath,
			CertFile:   certPath,
			KeyFile:    keyPath,
			ServerName: "hubble-relay.internal",
		})

		snap, err := reader.GetFlows(ctx, engine.FlowQuery{Namespace: "prod", Limit: 10})
		if err != nil {
			t.Fatalf("GetFlows mTLS: %v", err)
		}
		if !snap.Available || snap.Source != "hubble-grpc+tls" || len(snap.Flows) != 1 {
			t.Fatalf("GetFlows mTLS = %+v, want Available=true Source=hubble-grpc+tls", snap)
		}

		// Untrusted cert (TLS=true without CAFile and InsecureSkipVerify=false) MUST fail closed.
		reader.SetHubbleConfig(config.HubbleRemoteConfig{TLS: true})
		untrusted, err := reader.GetFlows(ctx, engine.FlowQuery{Namespace: "prod", Limit: 10})
		if err != nil {
			t.Fatalf("GetFlows untrusted TLS returned err: %v", err)
		}
		if untrusted.Available || untrusted.Source != "unavailable" || untrusted.DegradedReason == "" {
			t.Fatalf("untrusted TLS must fail closed, got %+v", untrusted)
		}

		// Permissive 0644 key file must fail closed.
		badKey := filepath.Join(tmp, "bad.key")
		_ = os.WriteFile(badKey, bundle.clientKeyPEM, 0o644) //nolint:gosec // deliberately loose key permissions under test
		reader.SetHubbleConfig(config.HubbleRemoteConfig{TLS: true, CAFile: caPath, CertFile: certPath, KeyFile: badKey})
		permSnap, _ := reader.GetFlows(ctx, engine.FlowQuery{Namespace: "prod", Limit: 10})
		if permSnap.Available {
			t.Fatalf("0644 key file must fail closed, got %+v", permSnap)
		}

		// Symlink key file must fail closed.
		symKey := filepath.Join(tmp, "sym.key")
		_ = os.Symlink(keyPath, symKey)
		reader.SetHubbleConfig(config.HubbleRemoteConfig{TLS: true, CAFile: caPath, CertFile: certPath, KeyFile: symKey})
		symSnap, _ := reader.GetFlows(ctx, engine.FlowQuery{Namespace: "prod", Limit: 10})
		if symSnap.Available {
			t.Fatalf("symlink key file must fail closed, got %+v", symSnap)
		}
	})

	t.Run("port 443 auto-PF with CanI-gated in-memory hubble-relay-client-certs Secret", func(t *testing.T) {
		t.Setenv("KAIS_HUBBLE_RELAY_ADDR", "")
		bundle := generateTestMTLSBundle(t)
		hubbleAddr, stopHubble := startMockHubbleGRPC(t, bundle.serverTLS)
		defer stopHubble()

		var secretCanIChecked atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Path == "/api/v1/namespaces/gke-managed-dpv2-observability/services/hubble-relay":
				_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Service","metadata":{"name":"hubble-relay","namespace":"gke-managed-dpv2-observability"},"spec":{"ports":[{"name":"grpc","port":443}]}}`))
			case r.URL.Path == "/api/v1/namespaces/gke-managed-dpv2-observability/secrets/hubble-relay-client-certs":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"apiVersion": "v1",
					"kind":       "Secret",
					"metadata":   map[string]any{"name": "hubble-relay-client-certs", "namespace": "gke-managed-dpv2-observability"},
					"data": map[string]any{
						"ca.crt":  base64.StdEncoding.EncodeToString(bundle.caPEM),
						"tls.crt": base64.StdEncoding.EncodeToString(bundle.clientCertPEM),
						"tls.key": base64.StdEncoding.EncodeToString(bundle.clientKeyPEM),
					},
				})
			case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
				var sar struct {
					Spec struct {
						ResourceAttributes struct {
							Resource string `json:"resource"`
							Name     string `json:"name"`
						} `json:"resourceAttributes"`
					} `json:"spec"`
				}
				_ = json.NewDecoder(r.Body).Decode(&sar)
				if sar.Spec.ResourceAttributes.Resource == "secrets" && sar.Spec.ResourceAttributes.Name == "hubble-relay-client-certs" {
					secretCanIChecked.Store(true)
				}
				_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "dpv2-auto-mtls")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()
		pf := &fakePFManager{nextAddr: hubbleAddr}
		reader.SetPortForwardManager(pf)
		reader.SetHubbleConfig(config.HubbleRemoteConfig{
			AutoPortForward: true,
			AutoCerts:       true,
			ServerName:      "hubble-relay.internal",
		})

		snap, err := reader.GetFlows(ctx, engine.FlowQuery{Namespace: "prod", Limit: 10})
		if err != nil {
			t.Fatalf("GetFlows auto-PF mTLS: %v", err)
		}
		if !snap.Available || snap.Source != "hubble-grpc+tls (auto-pf)" || len(snap.Flows) != 1 {
			t.Fatalf("GetFlows auto-PF mTLS = %+v, want Available=true Source='hubble-grpc+tls (auto-pf)'", snap)
		}
		if !secretCanIChecked.Load() {
			t.Fatalf("expected live CanI check for hubble-relay-client-certs Secret")
		}
	})

	t.Run("pods/portforward 403 RBAC degrades cleanly without retry loop", func(t *testing.T) {
		t.Setenv("KAIS_HUBBLE_RELAY_ADDR", "")
		var sarCount atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Path == "/api/v1/namespaces/gke-managed-dpv2-observability/services/hubble-relay":
				_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Service","metadata":{"name":"hubble-relay","namespace":"gke-managed-dpv2-observability"},"spec":{"ports":[{"name":"grpc","port":80}]}}`))
			case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
				sarCount.Add(1)
				_, _ = w.Write([]byte(`{"status":{"allowed":false}}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "dpv2-denied")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()
		pf := &fakePFManager{nextAddr: "127.0.0.1:1"}
		reader.SetPortForwardManager(pf)
		reader.SetHubbleConfig(config.HubbleRemoteConfig{AutoPortForward: true})

		snap1, err := reader.GetFlows(ctx, engine.FlowQuery{Namespace: "prod"})
		if err != nil {
			t.Fatalf("GetFlows 403 #1: %v", err)
		}
		if snap1.Available || !strings.Contains(snap1.DegradedReason, "MCPPresetHubble") {
			t.Fatalf("GetFlows 403 #1 = %+v, want Available=false with MCPPresetHubble guidance", snap1)
		}
		pf.mu.Lock()
		deniedStarts := pf.startCalls
		pf.mu.Unlock()
		if deniedStarts != 0 {
			t.Fatalf("expected 0 PortForwardManager.Start calls on RBAC denial, got %d", deniedStarts)
		}

		// Second call must NOT loop or hammer CanI again.
		snap2, err := reader.GetFlows(ctx, engine.FlowQuery{Namespace: "prod"})
		if err != nil || snap2.Available {
			t.Fatalf("GetFlows 403 #2 = (%+v, %v)", snap2, err)
		}
		if got := sarCount.Load(); got != 1 {
			t.Fatalf("expected 1 SAR check (no retry loop on RBAC denial), got %d", got)
		}
	})
}

type customDiscHelper struct {
	k8s.ClusterHelper
	disc k8s.DiscoverySource
}

func (c *customDiscHelper) Discovery() k8s.DiscoverySource { return c.disc }

func TestDiscoveryCoreV1PrecedenceOverMetricsAndQualifiedGVR(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/version":
			_, _ = w.Write([]byte(`{"major":"1","minor":"32","gitVersion":"v1.32.2"}`))
		case "/api":
			_, _ = w.Write([]byte(`{
				"kind":"APIGroupDiscoveryList","apiVersion":"apidiscovery.k8s.io/v2",
				"items":[{
					"metadata":{"name":""},
					"versions":[{
						"version":"v1",
						"resources":[
							{"resource":"pods","responseKind":{"version":"v1","kind":"Pod"},"scope":"Namespaced","verbs":["get","list","watch"],"shortNames":["po"]},
							{"resource":"nodes","responseKind":{"version":"v1","kind":"Node"},"scope":"Cluster","verbs":["get","list","watch"],"shortNames":["no"]},
							{"resource":"events","responseKind":{"version":"v1","kind":"Event"},"scope":"Namespaced","verbs":["get","list","watch"],"shortNames":["ev"]}
						]
					}]
				}]
			}`))
		case "/apis":
			_, _ = w.Write([]byte(`{
				"kind":"APIGroupDiscoveryList","apiVersion":"apidiscovery.k8s.io/v2",
				"items":[
					{
						"metadata":{"name":"metrics.k8s.io"},
						"versions":[{
							"version":"v1beta1",
							"resources":[
								{"resource":"pods","responseKind":{"group":"metrics.k8s.io","version":"v1beta1","kind":"PodMetrics"},"scope":"Namespaced","verbs":["get","list"]},
								{"resource":"nodes","responseKind":{"group":"metrics.k8s.io","version":"v1beta1","kind":"NodeMetrics"},"scope":"Cluster","verbs":["get","list"]}
							]
						}]
					},
					{
						"metadata":{"name":"events.k8s.io"},
						"versions":[{
							"version":"v1",
							"resources":[
								{"resource":"events","responseKind":{"group":"events.k8s.io","version":"v1","kind":"Event"},"scope":"Namespaced","verbs":["get","list","watch"],"shortNames":["ev"]}
							]
						}]
					}
				]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "gke-precedence")
	if err != nil {
		t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
	}
	defer reader.Close()

	for _, tc := range []struct {
		in   string
		want engine.GVR
	}{
		{"pods", engine.GVRPods},
		{"po", engine.GVRPods},
		{"v1/pods", engine.GVRPods},
		{"core/v1/pods", engine.GVRPods},
		{"nodes", engine.GVRNodes},
		{"events", engine.GVREvents},
		{"pods.metrics.k8s.io", engine.GVR{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "pods"}},
		{"metrics.k8s.io/v1beta1/pods", engine.GVR{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "pods"}},
		{"events.events.k8s.io", engine.GVR{Group: "events.k8s.io", Version: "v1", Resource: "events"}},
	} {
		got, err := reader.ResolveGVR(ctx, tc.in)
		if err != nil {
			t.Fatalf("ResolveGVR(%q) error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("ResolveGVR(%q) = %+v, want %+v", tc.in, got, tc.want)
		}
	}
}

func TestHubbleAutoPFDefaultDNSServerNameVerifiesCertWithoutIPSAN(t *testing.T) {
	t.Setenv("KAIS_HUBBLE_RELAY_ADDR", "")
	ctx := context.Background()

	// Build a server cert carrying ONLY the in-cluster DNS SAN (no 127.0.0.1 IP SAN),
	// matching real GKE Dataplane V2 hubble-relay certificates.
	bundle := generateTestHubbleMTLSBundleForDNS(t, "hubble-relay.gke-managed-dpv2-observability.svc.cluster.local")
	hubbleAddr, stopHubble := startMockHubbleGRPC(t, bundle.serverTLS)
	defer stopHubble()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/namespaces/gke-managed-dpv2-observability/services/hubble-relay":
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Service","metadata":{"name":"hubble-relay","namespace":"gke-managed-dpv2-observability"},"spec":{"ports":[{"name":"grpc","port":443}]}}`))
		case r.URL.Path == "/api/v1/namespaces/gke-managed-dpv2-observability/secrets/hubble-relay-client-certs":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "v1",
				"kind":       "Secret",
				"metadata":   map[string]any{"name": "hubble-relay-client-certs", "namespace": "gke-managed-dpv2-observability"},
				"data": map[string]any{
					"ca.crt":  base64.StdEncoding.EncodeToString(bundle.caPEM),
					"tls.crt": base64.StdEncoding.EncodeToString(bundle.clientCertPEM),
					"tls.key": base64.StdEncoding.EncodeToString(bundle.clientKeyPEM),
				},
			})
		case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
			_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "dpv2-default-sni")
	if err != nil {
		t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
	}
	defer reader.Close()
	pf := &fakePFManager{nextAddr: hubbleAddr}
	reader.SetPortForwardManager(pf)
	// Intentionally leave ServerName empty to test automatic canonical DNS SAN verification.
	reader.SetHubbleConfig(config.HubbleRemoteConfig{
		AutoPortForward: true,
		AutoCerts:       true,
	})

	snap, err := reader.GetFlows(ctx, engine.FlowQuery{Namespace: "prod", Limit: 10})
	if err != nil {
		t.Fatalf("GetFlows default SNI auto-PF: %v", err)
	}
	if !snap.Available || snap.Source != "hubble-grpc+tls (auto-pf)" || len(snap.Flows) != 1 {
		t.Fatalf("GetFlows default SNI auto-PF = %+v, want Available=true Source='hubble-grpc+tls (auto-pf)'", snap)
	}
}

type testHubbleDNSBundle struct {
	caPEM         []byte
	clientCertPEM []byte
	clientKeyPEM  []byte
	serverTLS     *tls.Config
}

func generateTestHubbleMTLSBundleForDNS(t *testing.T, dnsSAN string) testHubbleDNSBundle {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ca key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(10),
		Subject:               pkix.Name{CommonName: "dpv2-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("ca cert: %v", err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})

	srvKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	srvTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(11),
		Subject:      pkix.Name{CommonName: dnsSAN},
		DNSNames:     []string{dnsSAN},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, &srvKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("srv cert: %v", err)
	}
	srvKeyDER, _ := x509.MarshalECPrivateKey(srvKey)
	srvCert, err := tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srvDER}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: srvKeyDER}),
	)
	if err != nil {
		t.Fatalf("srv keypair: %v", err)
	}

	cliKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	cliTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(12),
		Subject:      pkix.Name{CommonName: "hubble-client"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	cliDER, err := x509.CreateCertificate(rand.Reader, cliTmpl, caCert, &cliKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("cli cert: %v", err)
	}
	cliKeyDER, _ := x509.MarshalECPrivateKey(cliKey)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	return testHubbleDNSBundle{
		caPEM:         caPEM,
		clientCertPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cliDER}),
		clientKeyPEM:  pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: cliKeyDER}),
		serverTLS: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{srvCert},
			ClientCAs:    pool,
			ClientAuth:   tls.RequireAndVerifyClientCert,
		},
	}
}
