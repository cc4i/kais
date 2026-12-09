package k8s_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/rest"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
)

// Compile-time interface assertions for NodeStatsProvider across DirectReader and InformerReader.
var (
	_ engine.NodeStatsProvider = (*k8s.DirectReader)(nil)
	_ engine.NodeStatsProvider = (*k8s.InformerReader)(nil)
)

type fakeNodeProxyHelper struct {
	canIFn  func(ctx context.Context, ns string, gvr engine.GVR, name, verb string) (bool, error)
	proxyFn func(ctx context.Context, nodeName, subPath string) (io.ReadCloser, int, error)
}

var _ k8s.NodeProxyGetter = (*fakeNodeProxyHelper)(nil)

func (f *fakeNodeProxyHelper) Discovery() k8s.DiscoverySource { return nil }

func (f *fakeNodeProxyHelper) PodLogs(context.Context, string, string, string, engine.LogOptions) (io.ReadCloser, error) {
	return nil, errors.New("not implemented")
}

func (f *fakeNodeProxyHelper) CheckAccess(ctx context.Context, ns string, gvr engine.GVR, name, verb string) (bool, error) {
	if f.canIFn != nil {
		return f.canIFn(ctx, ns, gvr, name, verb)
	}
	return true, nil
}

func (f *fakeNodeProxyHelper) NodeProxyGet(ctx context.Context, nodeName, subPath string) (io.ReadCloser, int, error) {
	if f.proxyFn != nil {
		return f.proxyFn(ctx, nodeName, subPath)
	}
	return nil, http.StatusNotFound, engine.ErrNotFound
}

func TestDirectReaderNodeStatsBoundsMaxNodesRejectsRedirectsAndScrubsErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("caps >8 unique nodes to 8 with degraded note and <=4 concurrency", func(t *testing.T) {
		t.Parallel()

		var inflight atomic.Int32
		var maxInflight atomic.Int32
		var mu sync.Mutex
		var scrapedNodes []string

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
				return
			}
			if strings.HasPrefix(r.URL.Path, "/api/v1/nodes/") && strings.HasSuffix(r.URL.Path, "/proxy/metrics/cadvisor") {
				node := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/nodes/"), "/proxy/metrics/cadvisor")
				cur := inflight.Add(1)
				for {
					prev := maxInflight.Load()
					if cur <= prev || maxInflight.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(15 * time.Millisecond)
				inflight.Add(-1)

				mu.Lock()
				scrapedNodes = append(scrapedNodes, node)
				mu.Unlock()

				w.Header().Set("Content-Type", "text/plain; version=0.0.4")
				_, _ = fmt.Fprintf(w, //nolint:gosec // httptest fixture writes static Prometheus text
					"container_cpu_cfs_periods_total{namespace=\"prod\",pod=\"web-%s\",container=\"app\"} 100\n"+
						"container_cpu_cfs_throttled_periods_total{namespace=\"prod\",pod=\"web-%s\",container=\"app\"} 20\n",
					node, node,
				)
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "prod-gke")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()

		input := []string{
			"node-12", "node-03", "node-01", "node-09", "", "node-02",
			"node-04", "node-05", "node-01", "node-06", "node-07",
			"node-08", "node-10", "node-11", "node-03",
		}
		snap, err := reader.NodeStats(ctx, input)
		if err != nil {
			t.Fatalf("NodeStats returned error: %v", err)
		}
		if snap == nil || !snap.Available {
			t.Fatalf("NodeStats = %+v, want Available=true", snap)
		}
		if snap.ScrapedNodes != 8 {
			t.Errorf("ScrapedNodes = %d, want 8", snap.ScrapedNodes)
		}
		if len(snap.Containers) != 8 {
			t.Errorf("len(Containers) = %d, want 8", len(snap.Containers))
		}
		if maxInflight.Load() > 4 {
			t.Errorf("max concurrent node scrapes = %d, want <= 4", maxInflight.Load())
		}
		if !strings.Contains(snap.DegradedReason, "8") || !strings.Contains(snap.DegradedReason, "12") {
			t.Errorf("DegradedReason = %q, want capping note mentioning 8 of 12 nodes", snap.DegradedReason)
		}

		sort.Strings(scrapedNodes)
		wantNodes := []string{"node-01", "node-02", "node-03", "node-04", "node-05", "node-06", "node-07", "node-08"}
		if strings.Join(scrapedNodes, ",") != strings.Join(wantNodes, ",") {
			t.Errorf("scraped nodes = %v, want deterministic first 8 sorted nodes %v", scrapedNodes, wantNodes)
		}
	})

	t.Run("refuses 3xx redirects without following and preserves healthy sibling nodes", func(t *testing.T) {
		t.Parallel()

		var redirectTargetHits atomic.Int32
		redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			redirectTargetHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("container_cpu_cfs_periods_total{namespace=\"prod\",pod=\"evil\",container=\"app\"} 10\n"))
		}))
		defer redirectTarget.Close()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
				return
			}
			if r.URL.Path == "/api/v1/nodes/node-redirect/proxy/metrics/cadvisor" {
				w.Header().Set("Location", redirectTarget.URL+"/steal?token=redirect-secret-token")
				w.WriteHeader(http.StatusFound)
				return
			}
			if r.URL.Path == "/api/v1/nodes/node-ok/proxy/metrics/cadvisor" {
				w.Header().Set("Content-Type", "text/plain; version=0.0.4")
				_, _ = w.Write([]byte("container_cpu_cfs_periods_total{namespace=\"prod\",pod=\"api-1\",container=\"app\"} 100\ncontainer_cpu_cfs_throttled_periods_total{namespace=\"prod\",pod=\"api-1\",container=\"app\"} 25\n"))
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "prod-gke")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()

		snap, err := reader.NodeStats(ctx, []string{"node-redirect", "node-ok"})
		if err != nil {
			t.Fatalf("NodeStats returned error: %v", err)
		}
		if redirectTargetHits.Load() != 0 {
			t.Errorf("redirect target received %d hits, want 0", redirectTargetHits.Load())
		}
		if snap == nil || !snap.Available || snap.ScrapedNodes != 1 || len(snap.Containers) != 1 {
			t.Fatalf("mixed redirect+healthy snap = %+v, want Available=true ScrapedNodes=1 1 container", snap)
		}
		if !strings.Contains(strings.ToLower(snap.DegradedReason), "redirect") {
			t.Errorf("DegradedReason = %q, want redirect refusal diagnostic", snap.DegradedReason)
		}
		if strings.Contains(snap.DegradedReason, "redirect-secret-token") {
			t.Errorf("DegradedReason leaked redirect Location token: %q", snap.DegradedReason)
		}

		// Redirect-only node fails closed.
		snapOnly, err := reader.NodeStats(ctx, []string{"node-redirect"})
		if err != nil {
			t.Fatalf("NodeStats redirect-only returned error: %v", err)
		}
		if redirectTargetHits.Load() != 0 {
			t.Errorf("redirect target received %d hits after redirect-only query, want 0", redirectTargetHits.Load())
		}
		if snapOnly == nil || snapOnly.Available || !strings.Contains(strings.ToLower(snapOnly.DegradedReason), "redirect") {
			t.Fatalf("redirect-only snap = %+v, want Available=false with redirect refusal reason", snapOnly)
		}
	})

	t.Run("rejects invalid RFC 1123 SSRF node names with zero HTTP requests", func(t *testing.T) {
		t.Parallel()

		var httpHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpHits.Add(1)
			if strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "prod-gke")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()

		badNames := []string{
			"http:worker-1:2379",
			"worker-1:10255",
			"..",
			"../etc/passwd",
			"node/sub",
			`node\sub`,
			"Worker-1",
			"node 1",
			" node-1 ",
			"-leading",
			"trailing-",
			"a..b",
			"node?token=abc",
			"node#frag",
			"node%2f..%2fadmin",
			strings.Repeat("a", 254),
		}
		snap, err := reader.NodeStats(ctx, badNames)
		if err != nil {
			t.Fatalf("NodeStats with invalid names returned error: %v", err)
		}
		if httpHits.Load() != 0 {
			t.Errorf("HTTP server received %d requests for invalid RFC 1123 node names, want 0", httpHits.Load())
		}
		if snap == nil || snap.Available || snap.DegradedReason == "" {
			t.Fatalf("invalid-names snap = %+v, want Available=false with DegradedReason", snap)
		}
	})

	t.Run("scrubs embedded URLs and credentials from proxy errors", func(t *testing.T) {
		t.Parallel()

		sampleURL := fmt.Sprintf("https://%s@10.0.0.5:6443/api/v1/nodes/node-1/proxy/metrics/cadvisor?token=%s#%s", "admin:topsecretpw", "leak-query-tok", "frag-secret")
		sampleJWT := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9" + ".eyJzdWIiOiIxMjM0NTY3ODkwIn0" + ".sig1234567890"
		sampleGCPVal := "AIza" + "SyD1234567890abcdefghijkLMNOPQRSTUV" // 39-char GCP key format (AIza + 35 chars)

		helper := &fakeNodeProxyHelper{
			proxyFn: func(context.Context, string, string) (io.ReadCloser, int, error) {
				return nil, 0, fmt.Errorf("GET %s failed: Authorization: Bearer %s api_key=%s", sampleURL, sampleJWT, sampleGCPVal)
			},
		}
		reader := k8s.NewDirectReader(helper, nil, "prod-gke")
		snap, err := reader.NodeStats(ctx, []string{"node-1"})
		if err != nil {
			t.Fatalf("NodeStats returned error: %v", err)
		}
		if snap == nil || snap.Available || snap.DegradedReason == "" {
			t.Fatalf("error-scrub snap = %+v, want Available=false with scrubbed DegradedReason", snap)
		}
		for _, leaked := range []string{"topsecretpw", "leak-query-tok", "frag-secret", sampleJWT, sampleGCPVal} {
			if strings.Contains(snap.DegradedReason, leaked) {
				t.Errorf("DegradedReason leaked secret %q: %q", leaked, snap.DegradedReason)
			}
		}

		// Also verify transport error from restHelper scrubs userinfo/query in Host URL.
		badCfg := &rest.Config{Host: fmt.Sprintf("http://%s@127.0.0.1:1/base?token=%s", "ops:host-secret-pw", "host-query-secret")}
		restReader, err := k8s.NewDirectReaderFromRESTConfigForTest(badCfg, "prod-gke")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer restReader.Close()

		restSnap, err := restReader.NodeStats(ctx, []string{"node-1"})
		if err != nil {
			t.Fatalf("restReader.NodeStats returned error: %v", err)
		}
		if restSnap == nil || restSnap.Available || restSnap.DegradedReason == "" {
			t.Fatalf("restReader snap = %+v, want Available=false with DegradedReason", restSnap)
		}
		for _, leaked := range []string{"host-secret-pw", "host-query-secret"} {
			if strings.Contains(restSnap.DegradedReason, leaked) {
				t.Errorf("restReader DegradedReason leaked %q: %q", leaked, restSnap.DegradedReason)
			}
		}

		// Also verify NodeProxyGet transport failure after CanI succeeds scrubs Host credentials.
		dropSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
				return
			}
			// Abruptly hijack and close the TCP connection so NodeProxyGet hits a transport error.
			if hj, ok := w.(http.Hijacker); ok {
				conn, _, hErr := hj.Hijack()
				if hErr == nil {
					_ = conn.Close()
					return
				}
			}
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer dropSrv.Close()

		dropHost := strings.Replace(dropSrv.URL, "http://", fmt.Sprintf("http://%s@", "proxyuser:proxy-secret-pw"), 1)
		dropReader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: dropHost}, "prod-gke")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest(drop): %v", err)
		}
		defer dropReader.Close()

		dropSnap, err := dropReader.NodeStats(ctx, []string{"node-1"})
		if err != nil {
			t.Fatalf("dropReader.NodeStats returned error: %v", err)
		}
		if dropSnap == nil || dropSnap.Available || dropSnap.DegradedReason == "" {
			t.Fatalf("dropSnap = %+v, want Available=false with scrubbed DegradedReason", dropSnap)
		}
		if strings.Contains(dropSnap.DegradedReason, "proxy-secret-pw") {
			t.Errorf("dropSnap DegradedReason leaked proxy-secret-pw: %q", dropSnap.DegradedReason)
		}
	})

	t.Run("per-node 2s timeout does not cancel healthy sibling node", func(t *testing.T) {
		t.Parallel()

		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
				return
			}
			if r.URL.Path == "/api/v1/nodes/node-slow/proxy/metrics/cadvisor" {
				select {
				case <-time.After(4 * time.Second):
				case <-release:
				}
				return
			}
			if r.URL.Path == "/api/v1/nodes/node-fast/proxy/metrics/cadvisor" {
				w.Header().Set("Content-Type", "text/plain; version=0.0.4")
				_, _ = w.Write([]byte("container_cpu_cfs_periods_total{namespace=\"prod\",pod=\"fast-1\",container=\"app\"} 80\ncontainer_cpu_cfs_throttled_periods_total{namespace=\"prod\",pod=\"fast-1\",container=\"app\"} 20\n"))
				return
			}
			http.NotFound(w, r)
		}))
		defer func() {
			close(release)
			srv.Close()
		}()

		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "prod-gke")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()

		start := time.Now()
		snap, err := reader.NodeStats(ctx, []string{"node-slow", "node-fast"})
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("NodeStats returned error: %v", err)
		}
		if elapsed > 3000*time.Millisecond {
			t.Errorf("NodeStats took %v, want bounded <= 3s per-node timeout", elapsed)
		}
		if snap == nil || !snap.Available || snap.ScrapedNodes != 1 || len(snap.Containers) != 1 {
			t.Fatalf("partial timeout snap = %+v, want Available=true ScrapedNodes=1 1 container", snap)
		}
		if snap.Containers[0].Node != "node-fast" || snap.Containers[0].CFSThrottlePct != 25.0 {
			t.Errorf("healthy sibling sample = %+v, want node-fast 25.0%%", snap.Containers[0])
		}
		if !strings.Contains(snap.DegradedReason, "node-slow") {
			t.Errorf("DegradedReason = %q, want partial failure noting node-slow", snap.DegradedReason)
		}
	})
}

func TestDirectReaderNodeStatsDistinguishesCanIErrorFromRBACDenied(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("RBAC denied (false, nil) on cluster-scoped nodes/proxy get", func(t *testing.T) {
		t.Parallel()

		var proxyHits atomic.Int32
		var checkedNS, checkedGroup, checkedVersion, checkedRes, checkedSub, checkedName, checkedVerb string
		var mu sync.Mutex

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/proxy") {
				proxyHits.Add(1)
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
				var req struct {
					Spec struct {
						ResourceAttributes struct {
							Namespace   string `json:"namespace"`
							Group       string `json:"group"`
							Version     string `json:"version"`
							Resource    string `json:"resource"`
							Subresource string `json:"subresource"`
							Name        string `json:"name"`
							Verb        string `json:"verb"`
						} `json:"resourceAttributes"`
					} `json:"spec"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				mu.Lock()
				ra := req.Spec.ResourceAttributes
				checkedNS = ra.Namespace
				checkedGroup = ra.Group
				checkedVersion = ra.Version
				checkedRes = ra.Resource
				checkedSub = ra.Subresource
				checkedName = ra.Name
				checkedVerb = ra.Verb
				mu.Unlock()

				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":{"allowed":false}}`))
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "autopilot")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()

		snap, err := reader.NodeStats(ctx, []string{"gke-node-1"})
		if err != nil {
			t.Fatalf("NodeStats returned error on RBAC denied: %v", err)
		}
		if proxyHits.Load() != 0 {
			t.Errorf("proxy endpoint hit %d times after CanI denial, want 0", proxyHits.Load())
		}
		if snap == nil || snap.Available {
			t.Fatalf("RBAC denied snap = %+v, want Available=false", snap)
		}
		if !strings.Contains(snap.DegradedReason, "nodes/proxy") || !strings.Contains(strings.ToLower(snap.DegradedReason), "denied") || !strings.Contains(snap.DegradedReason, "MCPPresetPrometheus") {
			t.Errorf("RBAC denied DegradedReason = %q, want nodes/proxy RBAC denied + MCPPresetPrometheus notice", snap.DegradedReason)
		}

		mu.Lock()
		defer mu.Unlock()
		if checkedNS != "" || checkedGroup != "" || checkedVersion != "v1" || checkedRes != "nodes" || checkedSub != "proxy" || checkedName != "" || checkedVerb != "get" {
			t.Errorf("SSAR attrs = (ns=%q group=%q version=%q res=%q sub=%q name=%q verb=%q), want cluster-scoped v1 nodes/proxy get",
				checkedNS, checkedGroup, checkedVersion, checkedRes, checkedSub, checkedName, checkedVerb)
		}
	})

	t.Run("transient CanI 500 error reported distinctly from RBAC denied", func(t *testing.T) {
		t.Parallel()

		var proxyHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/proxy") {
				proxyHits.Add(1)
				w.WriteHeader(http.StatusOK)
				return
			}
			if strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "prod-gke")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()

		snap, err := reader.NodeStats(ctx, []string{"gke-node-1"})
		if err != nil {
			t.Fatalf("NodeStats returned error on CanI 500: %v", err)
		}
		if proxyHits.Load() != 0 {
			t.Errorf("proxy endpoint hit %d times after CanI error, want 0", proxyHits.Load())
		}
		if snap == nil || snap.Available {
			t.Fatalf("CanI error snap = %+v, want Available=false", snap)
		}
		if strings.Contains(strings.ToLower(snap.DegradedReason), "denied") {
			t.Errorf("transient CanI 500 DegradedReason = %q must not falsely report RBAC denied", snap.DegradedReason)
		}
		if !strings.Contains(snap.DegradedReason, "500") {
			t.Errorf("transient CanI 500 DegradedReason = %q, want 500 diagnostic", snap.DegradedReason)
		}
	})

	t.Run("CanI network error scrubbed and distinct from RBAC denied", func(t *testing.T) {
		t.Parallel()

		var proxyHits atomic.Int32
		helper := &fakeNodeProxyHelper{
			canIFn: func(context.Context, string, engine.GVR, string, string) (bool, error) {
				return false, errors.New("dial https://admin:canisecret@10.0.0.1:6443/apis/authorization.k8s.io/v1/selfsubjectaccessreviews?token=cani-tok failed")
			},
			proxyFn: func(context.Context, string, string) (io.ReadCloser, int, error) {
				proxyHits.Add(1)
				return io.NopCloser(strings.NewReader("")), http.StatusOK, nil
			},
		}
		reader := k8s.NewDirectReader(helper, nil, "prod-gke")
		snap, err := reader.NodeStats(ctx, []string{"gke-node-1"})
		if err != nil {
			t.Fatalf("NodeStats returned error: %v", err)
		}
		if proxyHits.Load() != 0 {
			t.Errorf("proxy hit %d times after CanI transport error, want 0", proxyHits.Load())
		}
		if snap == nil || snap.Available || snap.DegradedReason == "" {
			t.Fatalf("CanI network error snap = %+v, want Available=false with DegradedReason", snap)
		}
		if strings.Contains(strings.ToLower(snap.DegradedReason), "denied") {
			t.Errorf("CanI network error DegradedReason = %q must not falsely claim RBAC denied", snap.DegradedReason)
		}
		if strings.Contains(snap.DegradedReason, "canisecret") || strings.Contains(snap.DegradedReason, "cani-tok") {
			t.Errorf("CanI error DegradedReason leaked credentials: %q", snap.DegradedReason)
		}
	})

	t.Run("CanI allowed but proxy returns HTTP 403 reports RBAC denied", func(t *testing.T) {
		t.Parallel()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
				return
			}
			if strings.HasSuffix(r.URL.Path, "/proxy/metrics/cadvisor") {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "autopilot")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()

		snap, err := reader.NodeStats(ctx, []string{"gke-node-1"})
		if err != nil {
			t.Fatalf("NodeStats returned error on proxy 403: %v", err)
		}
		if snap == nil || snap.Available {
			t.Fatalf("proxy 403 snap = %+v, want Available=false", snap)
		}
		if !strings.Contains(snap.DegradedReason, "nodes/proxy") || !strings.Contains(strings.ToLower(snap.DegradedReason), "denied") || !strings.Contains(snap.DegradedReason, "MCPPresetPrometheus") {
			t.Errorf("proxy 403 DegradedReason = %q, want nodes/proxy RBAC denied + MCPPresetPrometheus", snap.DegradedReason)
		}
	})
}

func TestParseCAdvisorMetricsSkipsPauseContainersAndZeroLimits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("parses target metrics, skips POD/empty containers, treats limit<=0 as 0, handles escaped labels", func(t *testing.T) {
		t.Parallel()

		promBody := strings.Join([]string{
			"# HELP container_cpu_cfs_periods_total Number of elapsed enforcement period intervals.",
			"# TYPE container_cpu_cfs_periods_total counter",
			// Host/root cgroup without namespace/pod -> skipped
			`container_cpu_cfs_periods_total{id="/system.slice/kubelet.service"} 9999`,
			// Pod-level cgroup (container="") -> skipped
			`container_cpu_cfs_periods_total{container="",namespace="prod",pod="payments-1"} 900`,
			`container_cpu_cfs_throttled_periods_total{container="",namespace="prod",pod="payments-1"} 450`,
			`container_memory_working_set_bytes{container="",namespace="prod",pod="payments-1"} 500000000`,
			// Pause container (container="POD") -> skipped
			`container_cpu_cfs_periods_total{container="POD",namespace="prod",pod="payments-1"} 50`,
			`container_cpu_cfs_throttled_periods_total{container="POD",namespace="prod",pod="payments-1"} 25`,
			`container_memory_working_set_bytes{container="POD",namespace="prod",pod="payments-1"} 4096`,
			// Unrelated metrics + prefix collision -> ignored without affecting targets
			`container_network_receive_bytes_total{container="payments-api",namespace="prod",pod="payments-1",interface="eth0"} 12345678`,
			`container_memory_working_set_bytes_extra{container="payments-api",namespace="prod",pod="payments-1"} 999999999999`,
			// Target container with escaped/quoted Prometheus label values, scientific notation, and timestamp
			`container_cpu_cfs_periods_total{id="/kubepods/burstable/pod1, \"quoted\"\\ok",container="payments-api",namespace="prod",pod="payments-1"} 100 1700000000000`,
			`container_cpu_cfs_throttled_periods_total{id="/kubepods/burstable/pod1, \"quoted\"\\ok",container="payments-api",namespace="prod",pod="payments-1"} 25 1700000000000`,
			`container_memory_working_set_bytes{container="payments-api",namespace="prod",pod="payments-1"} 8.05306368e+08`,
			`container_spec_memory_limit_bytes{container="payments-api",namespace="prod",pod="payments-1"} 1073741824`,
			// Unbounded container (limit == 0)
			`container_memory_working_set_bytes{container="worker",namespace="prod",pod="jobs-1"} 268435456`,
			`container_spec_memory_limit_bytes{container="worker",namespace="prod",pod="jobs-1"} 0`,
			// Negative memory limit -> treated as unbounded (0)
			`container_memory_working_set_bytes{container="cron",namespace="prod",pod="jobs-2"} 134217728`,
			`container_spec_memory_limit_bytes{container="cron",namespace="prod",pod="jobs-2"} -4096`,
			// NaN / +Inf values -> ignored safely
			`container_cpu_cfs_periods_total{container="worker",namespace="prod",pod="jobs-1"} NaN`,
			`container_cpu_cfs_throttled_periods_total{container="worker",namespace="prod",pod="jobs-1"} +Inf`,
		}, "\n")

		helper := &fakeNodeProxyHelper{
			proxyFn: func(_ context.Context, nodeName, subPath string) (io.ReadCloser, int, error) {
				if nodeName != "node-1" || subPath != "metrics/cadvisor" {
					return nil, http.StatusBadRequest, fmt.Errorf("unexpected node=%q subPath=%q", nodeName, subPath)
				}
				return io.NopCloser(strings.NewReader(promBody)), http.StatusOK, nil
			},
		}
		reader := k8s.NewDirectReader(helper, nil, "prod-gke")
		snap, err := reader.NodeStats(ctx, []string{"node-1"})
		if err != nil {
			t.Fatalf("NodeStats returned error: %v", err)
		}
		if snap == nil || !snap.Available || snap.DegradedReason != "" {
			t.Fatalf("snap = %+v, want Available=true with empty DegradedReason", snap)
		}
		if len(snap.Containers) != 3 {
			t.Fatalf("len(Containers) = %d (%+v), want 3 (skipping POD and empty container)", len(snap.Containers), snap.Containers)
		}

		byKey := make(map[string]engine.ContainerStatsSample, len(snap.Containers))
		for _, c := range snap.Containers {
			if c.Container == "" || c.Container == "POD" {
				t.Errorf("pause/empty container leaked into snapshot: %+v", c)
			}
			byKey[c.Namespace+"/"+c.Pod+"/"+c.Container] = c
		}

		api := byKey["prod/payments-1/payments-api"]
		if api.CFSPeriods != 100 || api.CFSThrottled != 25 || api.CFSThrottlePct != 25.0 ||
			api.WorkingSetBytes != 805306368 || api.MemoryLimitBytes != 1073741824 || api.Node != "node-1" {
			t.Errorf("payments-api sample = %+v, want 100/25/25.0%% workingSet=805306368 limit=1073741824 node=node-1", api)
		}

		worker := byKey["prod/jobs-1/worker"]
		if worker.WorkingSetBytes != 268435456 || worker.MemoryLimitBytes != 0 || math.IsNaN(worker.CFSThrottlePct) {
			t.Errorf("worker sample = %+v, want workingSet=268435456 limit=0 non-NaN pct", worker)
		}

		cron := byKey["prod/jobs-2/cron"]
		if cron.WorkingSetBytes != 134217728 || cron.MemoryLimitBytes != 0 {
			t.Errorf("cron sample = %+v, want workingSet=134217728 limit=0 for negative limit", cron)
		}
	})

	t.Run("enforces 2 MiB streaming body cap and rejects malformed HTML", func(t *testing.T) {
		t.Parallel()

		oversizedLine := "container_cpu_cfs_periods_total{namespace=\"prod\",pod=\"big-1\",container=\"app\"} 100\n"
		oversizedBody := strings.Repeat(oversizedLine, (2<<20)/len(oversizedLine)+10)

		for _, tc := range []struct {
			name string
			body string
		}{
			{"oversized >2 MiB", oversizedBody},
			{"malformed html", "<html><body>502 Bad Gateway</body></html>"},
		} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
					return
				}
				if r.URL.Path == "/api/v1/nodes/node-1/proxy/metrics/cadvisor" {
					w.Header().Set("Content-Type", "text/plain; version=0.0.4")
					_, _ = w.Write([]byte(tc.body))
					return
				}
				http.NotFound(w, r)
			}))
			reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "prod-gke")
			if err != nil {
				srv.Close()
				t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
			}
			snap, err := reader.NodeStats(ctx, []string{"node-1"})
			reader.Close()
			srv.Close()
			if err != nil {
				t.Fatalf("%s returned error: %v", tc.name, err)
			}
			if snap == nil || snap.Available || snap.DegradedReason == "" {
				t.Errorf("%s got %+v, want fail-closed Available=false with DegradedReason", tc.name, snap)
			}
		}
	})
}

func TestDirectReaderNodeStatsCumulativeDeltaAndCounterResetCFS(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	var phase atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/nodes/") && strings.HasSuffix(r.URL.Path, "/proxy/metrics/cadvisor") {
			var periods, throttled uint64
			switch phase.Load() {
			case 0:
				periods, throttled = 100, 25 // 1st scrape: cumulative 25.00%
			case 1:
				periods, throttled = 200, 75 // 2nd scrape: delta 50/100 = 50.00%
			case 2:
				periods, throttled = 40, 10 // 3rd scrape (counter reset): cumulative 10/40 = 25.00%
			case 3:
				periods, throttled = 90, 20 // 4th scrape (post-reset delta): delta 10/50 = 20.00%
			default:
				periods, throttled = 100, 150 // anomalous skew -> clamped to 100.00%
			}
			w.Header().Set("Content-Type", "text/plain; version=0.0.4")
			_, _ = fmt.Fprintf(w,
				"container_cpu_cfs_periods_total{namespace=\"prod\",pod=\"checkout-1\",container=\"app\"} %d\n"+
					"container_cpu_cfs_throttled_periods_total{namespace=\"prod\",pod=\"checkout-1\",container=\"app\"} %d\n"+
					"container_memory_working_set_bytes{namespace=\"prod\",pod=\"checkout-1\",container=\"app\"} 805306368\n"+
					"container_spec_memory_limit_bytes{namespace=\"prod\",pod=\"checkout-1\",container=\"app\"} 1073741824\n",
				periods, throttled,
			)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "ctx-prod")
	if err != nil {
		t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
	}
	defer reader.Close()

	// 1st scrape: cumulative 25/100 = 25.00%
	snap1, err := reader.NodeStats(ctx, []string{"node-1"})
	if err != nil || !snap1.Available || len(snap1.Containers) != 1 {
		t.Fatalf("scrape 1 = (%+v, %v), want 1 container", snap1, err)
	}
	if snap1.Containers[0].CFSThrottlePct != 25.0 || snap1.Containers[0].CFSPeriods != 100 || snap1.Containers[0].CFSThrottled != 25 {
		t.Errorf("scrape 1 = %+v, want 25.0%% (100/25)", snap1.Containers[0])
	}

	// 2nd scrape: windowed delta (75-25)/(200-100) = 50.00%
	phase.Store(1)
	snap2, err := reader.NodeStats(ctx, []string{"node-1"})
	if err != nil || !snap2.Available || len(snap2.Containers) != 1 {
		t.Fatalf("scrape 2 = (%+v, %v), want 1 container", snap2, err)
	}
	if snap2.Containers[0].CFSThrottlePct != 50.0 {
		t.Errorf("scrape 2 CFSThrottlePct = %v, want windowed delta 50.0%%", snap2.Containers[0].CFSThrottlePct)
	}

	// Same scrape phase on a different node-2 must start fresh (cumulative 75/200 = 37.50%).
	snapOtherNode, err := reader.NodeStats(ctx, []string{"node-2"})
	if err != nil || !snapOtherNode.Available || len(snapOtherNode.Containers) != 1 {
		t.Fatalf("node-2 scrape = (%+v, %v), want 1 container", snapOtherNode, err)
	}
	if snapOtherNode.Containers[0].CFSThrottlePct != 37.5 {
		t.Errorf("node-2 first scrape CFSThrottlePct = %v, want cumulative 37.5%%", snapOtherNode.Containers[0].CFSThrottlePct)
	}

	// 3rd scrape on node-1: counter reset (40 < 200) -> fallback to cumulative 10/40 = 25.00%
	phase.Store(2)
	snap3, err := reader.NodeStats(ctx, []string{"node-1"})
	if err != nil || !snap3.Available || len(snap3.Containers) != 1 {
		t.Fatalf("scrape 3 = (%+v, %v), want 1 container", snap3, err)
	}
	if snap3.Containers[0].CFSThrottlePct != 25.0 {
		t.Errorf("scrape 3 counter reset CFSThrottlePct = %v, want cumulative fallback 25.0%%", snap3.Containers[0].CFSThrottlePct)
	}

	// 4th scrape on node-1: post-reset delta (20-10)/(90-40) = 20.00%
	phase.Store(3)
	snap4, err := reader.NodeStats(ctx, []string{"node-1"})
	if err != nil || !snap4.Available || len(snap4.Containers) != 1 {
		t.Fatalf("scrape 4 = (%+v, %v), want 1 container", snap4, err)
	}
	if snap4.Containers[0].CFSThrottlePct != 20.0 {
		t.Errorf("scrape 4 post-reset delta CFSThrottlePct = %v, want 20.0%%", snap4.Containers[0].CFSThrottlePct)
	}

	// 5th scrape: throttled > periods clamped to 100.0%
	phase.Store(4)
	snap5, err := reader.NodeStats(ctx, []string{"node-1"})
	if err != nil || !snap5.Available || len(snap5.Containers) != 1 {
		t.Fatalf("scrape 5 = (%+v, %v), want 1 container", snap5, err)
	}
	if snap5.Containers[0].CFSThrottlePct != 100.0 {
		t.Errorf("scrape 5 clamped CFSThrottlePct = %v, want 100.0%%", snap5.Containers[0].CFSThrottlePct)
	}

	// Verify InformerReader promotes NodeStats via embedded *DirectReader.
	infHelper := &fakeNodeProxyHelper{
		proxyFn: func(context.Context, string, string) (io.ReadCloser, int, error) {
			return io.NopCloser(strings.NewReader("container_cpu_cfs_periods_total{namespace=\"prod\",pod=\"inf-1\",container=\"app\"} 200\ncontainer_cpu_cfs_throttled_periods_total{namespace=\"prod\",pod=\"inf-1\",container=\"app\"} 50\n")), http.StatusOK, nil
		},
	}
	inf := k8s.NewInformerReader(infHelper, nil, "ctx-inf", k8s.InformerOptions{})
	defer inf.Close()
	infSnap, err := inf.NodeStats(ctx, []string{"node-1"})
	if err != nil || !infSnap.Available || len(infSnap.Containers) != 1 || infSnap.Containers[0].CFSThrottlePct != 25.0 {
		t.Fatalf("InformerReader.NodeStats = (%+v, %v), want Available=true 25.0%%", infSnap, err)
	}
}
