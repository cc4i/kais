package k8s_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protowire"
	"k8s.io/client-go/rest"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
)

// Compile-time interface assertions for DirectReader, InformerReader, and KubeContextManager.
var (
	_ engine.NetworkTelemetryProvider = (*k8s.DirectReader)(nil)
	_ engine.NetworkTelemetryProvider = (*k8s.InformerReader)(nil)
	_ engine.NetworkFlowProvider      = (*k8s.DirectReader)(nil)
	_ engine.NetworkFlowProvider      = (*k8s.InformerReader)(nil)
	_ engine.HubbleProbeProvider      = (*k8s.DirectReader)(nil)
	_ engine.HubbleProbeProvider      = (*k8s.InformerReader)(nil)
	_ engine.AirgapConfigurable       = (*k8s.DirectReader)(nil)
	_ engine.AirgapConfigurable       = (*k8s.InformerReader)(nil)
	_ engine.AirgapConfigurable       = (*k8s.KubeContextManager)(nil)
)

func TestDirectReaderNetworkSignalsScrapeBoundsAndAutopilot403(t *testing.T) {
	ctx := context.Background()

	t.Run("autopilot pods/proxy denied degrades without proxy HTTP call", func(t *testing.T) {
		var proxyHits atomic.Int32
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
							Resource    string `json:"resource"`
							Subresource string `json:"subresource"`
							Verb        string `json:"verb"`
						} `json:"resourceAttributes"`
					} `json:"spec"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				allowed := req.Spec.ResourceAttributes.Resource == "pods" && req.Spec.ResourceAttributes.Subresource == ""
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"status":{"allowed":%t}}`, allowed)
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "autopilot-gke")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()

		sig, err := reader.NetworkSignals(ctx, engine.NetworkSignalsQuery{
			Namespace: "prod",
			NodeNames: []string{"gke-node-1"},
		})
		if err != nil {
			t.Fatalf("NetworkSignals returned error on 403 RBAC: %v", err)
		}
		if sig == nil || sig.Available || sig.Source != "unavailable" {
			t.Fatalf("NetworkSignals = %+v, want Available=false Source=unavailable", sig)
		}
		if !strings.Contains(sig.DegradedReason, "pods/proxy") || !strings.Contains(sig.DegradedReason, "GMP") {
			t.Errorf("DegradedReason = %q, want Autopilot pods/proxy + GMP guidance", sig.DegradedReason)
		}
		if proxyHits.Load() != 0 {
			t.Errorf("proxy HTTP endpoint was hit %d times after CanI denial, want 0", proxyHits.Load())
		}
	})

	t.Run("bounded concurrency <=4, prom rates, reset clamp, NaN/Inf guard, namespace filter", func(t *testing.T) {
		var phase atomic.Int32
		var inflight atomic.Int32
		var maxInflight atomic.Int32
		var scrapedPods []string
		var podMu atomic.Value
		podMu.Store([]string(nil))

		buildPodItem := func(name, node string, ready bool) map[string]any {
			status := "False"
			if ready {
				status = "True"
			}
			return map[string]any{
				"metadata": map[string]any{
					"name":      name,
					"namespace": "kube-system",
					"labels":    map[string]any{"k8s-app": "anetd"},
				},
				"spec": map[string]any{"nodeName": node},
				"status": map[string]any{
					"phase": "Running",
					"conditions": []map[string]any{
						{"type": "Ready", "status": status},
					},
				},
			}
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
				return
			}
			if r.URL.Path == "/api/v1/namespaces/kube-system/pods" {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"apiVersion": "v1",
					"kind":       "PodList",
					"items": []map[string]any{
						buildPodItem("anetd-n1", "node-1", true),
						buildPodItem("anetd-n2", "node-2", true),
						buildPodItem("anetd-n3", "node-3", true),
						buildPodItem("anetd-n4", "node-4", true),
						buildPodItem("anetd-n5", "node-5", true),
						buildPodItem("anetd-n6", "node-6", false),
					},
				})
				return
			}
			if strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/kube-system/pods/") && strings.HasSuffix(r.URL.Path, "/proxy/metrics") {
				cur := inflight.Add(1)
				for {
					prev := maxInflight.Load()
					if cur <= prev || maxInflight.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(15 * time.Millisecond)
				inflight.Add(-1)

				p := phase.Load()
				var dropVal, rstVal, egressVal, ingressVal, icmpVal float64
				switch p {
				case 0:
					dropVal, rstVal, egressVal, ingressVal, icmpVal = 120, 40, 1500, 600, 15
				case 1:
					dropVal, rstVal, egressVal, ingressVal, icmpVal = 240, 80, 3500, 1400, 35
				default:
					// Simulate counter reset after pod restart.
					dropVal, rstVal, egressVal, ingressVal, icmpVal = 5, 2, 100, 50, 1
				}
				w.Header().Set("Content-Type", "text/plain; version=0.0.4")
				_, _ = fmt.Fprintf(w, `# HELP hubble_drop_total Total drops
# TYPE hubble_drop_total counter
hubble_drop_total{reason="POLICY_DENIED",direction="EGRESS",desc="a, \"quoted\"\\ok"} %.0f 1700000000000
hubble_drop_total{reason="BAD_INF",direction="INGRESS"} +Inf
hubble_tcp_flags_total{flag="RST",direction="egress"} %.0f
hubble_tcp_flags_total{flag="SYN",direction="egress"} 9000
pod_flow_egress_flows_count{namespace="prod",pod="checkout-1"} %.6e
pod_flow_egress_flows_count{namespace="other",pod="cron-1"} 999999
pod_flow_ingress_flows_count{namespace="prod",pod="checkout-1"} %.0f
hubble_icmp_total{type="8"} %.0f
cilium_bpf_map_pressure{map_name="cilium_ct4_global"} 0.82
cilium_bpf_map_pressure{map_name="cilium_policy_v4"} NaN
`, dropVal, rstVal, egressVal, ingressVal, icmpVal)
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "dpv2-gke")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()

		// 1st scrape scoped to 2 nodes -> cumulative counts populated, L7 flags remain false.
		sig1, err := reader.NetworkSignals(ctx, engine.NetworkSignalsQuery{
			Namespace: "prod",
			NodeNames: []string{"node-1", "node-2"},
		})
		if err != nil {
			t.Fatalf("scrape 1 err: %v", err)
		}
		if !sig1.Available || sig1.Source != "anetd-metrics" {
			t.Fatalf("scrape 1 = %+v, want Available=true Source=anetd-metrics", sig1)
		}
		if sig1.ScrapedNodes != 2 || sig1.TotalAnetdPods != 6 || sig1.HealthyAnetdPods != 5 {
			t.Errorf("scrape 1 counts = scraped:%d total:%d healthy:%d, want 2/6/5",
				sig1.ScrapedNodes, sig1.TotalAnetdPods, sig1.HealthyAnetdPods)
		}
		if sig1.DNSAvailable || sig1.HTTPL7Available {
			t.Errorf("scrape 1 DNS=%v HTTP=%v, want false/false without L7 metrics", sig1.DNSAvailable, sig1.HTTPL7Available)
		}
		if sig1.ConntrackUsagePct < 81.9 || sig1.ConntrackUsagePct > 82.1 {
			t.Errorf("ConntrackUsagePct = %v, want ~82", sig1.ConntrackUsagePct)
		}
		if len(sig1.TopDropReasons) == 0 || sig1.TopDropReasons[0].Reason != "POLICY_DENIED" || sig1.TopDropReasons[0].Total != 240 {
			t.Errorf("TopDropReasons = %+v, want POLICY_DENIED total 240", sig1.TopDropReasons)
		}

		// 2nd scrape -> positive delta rates per second.
		phase.Store(1)
		time.Sleep(20 * time.Millisecond)
		sig2, err := reader.NetworkSignals(ctx, engine.NetworkSignalsQuery{
			Namespace: "prod",
			NodeNames: []string{"node-1", "node-2"},
		})
		if err != nil {
			t.Fatalf("scrape 2 err: %v", err)
		}
		if sig2.DropRatePerS <= 0 || sig2.TCPRSTRatePerS <= 0 || sig2.EgressFlowsPerS <= 0 || sig2.IngressFlowsPerS <= 0 || sig2.ICMPRatePerS <= 0 {
			t.Errorf("scrape 2 rates should all be positive, got %+v", sig2)
		}

		// 3rd scrape after counter reset -> clamped non-negative rates (never NaN or < 0).
		phase.Store(2)
		time.Sleep(20 * time.Millisecond)
		sig3, err := reader.NetworkSignals(ctx, engine.NetworkSignalsQuery{
			Namespace: "prod",
			NodeNames: []string{"node-1", "node-2"},
		})
		if err != nil {
			t.Fatalf("scrape 3 err: %v", err)
		}
		if sig3.DropRatePerS < 0 || sig3.TCPRSTRatePerS < 0 || sig3.EgressFlowsPerS < 0 || sig3.IngressFlowsPerS < 0 || sig3.ICMPRatePerS < 0 {
			t.Errorf("scrape 3 negative rate after reset: %+v", sig3)
		}

		// Cluster-wide scrape with empty NodeNames caps at <= 4 nodes and concurrency <= 4.
		_ = scrapedPods
		maxInflight.Store(0)
		sigAll, err := reader.NetworkSignals(ctx, engine.NetworkSignalsQuery{})
		if err != nil {
			t.Fatalf("cluster-wide scrape err: %v", err)
		}
		if sigAll.ScrapedNodes > 4 || sigAll.ScrapedNodes == 0 {
			t.Errorf("cluster-wide ScrapedNodes = %d, want 1..4", sigAll.ScrapedNodes)
		}
		if maxInflight.Load() > 4 {
			t.Errorf("max concurrent node scrapes = %d, want <= 4", maxInflight.Load())
		}
	})

	t.Run("truncation >2 MiB and malformed body fail closed", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body []byte
		}{
			{"oversized >2 MiB", []byte(strings.Repeat("hubble_drop_total{reason=\"POLICY_DENIED\"} 1\n", 60000))},
			{"malformed html", []byte("<html>502 Bad Gateway</html>")},
		} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
					return
				}
				if r.URL.Path == "/api/v1/namespaces/kube-system/pods" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"PodList","items":[{"metadata":{"name":"anetd-1","namespace":"kube-system","labels":{"k8s-app":"anetd"}},"spec":{"nodeName":"n1"},"status":{"phase":"Running"}}]}`))
					return
				}
				if strings.HasSuffix(r.URL.Path, "/proxy/metrics") {
					_, _ = w.Write(tc.body)
					return
				}
				http.NotFound(w, r)
			}))
			reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "dpv2")
			if err != nil {
				srv.Close()
				t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
			}
			sig, err := reader.NetworkSignals(ctx, engine.NetworkSignalsQuery{NodeNames: []string{"n1"}})
			reader.Close()
			srv.Close()
			if err != nil {
				t.Fatalf("%s returned error: %v", tc.name, err)
			}
			if sig.Available || sig.Source != "unavailable" || sig.DegradedReason == "" {
				t.Errorf("%s got %+v, want fail-closed Available=false with DegradedReason", tc.name, sig)
			}
		}
	})

	t.Run("per-node 2s proxy timeout fails closed", func(t *testing.T) {
		done := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
				return
			}
			if r.URL.Path == "/api/v1/namespaces/kube-system/pods" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"PodList","items":[{"metadata":{"name":"anetd-slow","namespace":"kube-system","labels":{"k8s-app":"anetd"}},"spec":{"nodeName":"n1"},"status":{"phase":"Running"}}]}`))
				return
			}
			if strings.HasSuffix(r.URL.Path, "/proxy/metrics") {
				select {
				case <-time.After(3 * time.Second):
				case <-done:
				}
				return
			}
			http.NotFound(w, r)
		}))
		defer func() {
			close(done)
			srv.Close()
		}()

		reader, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srv.URL}, "dpv2-timeout")
		if err != nil {
			t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
		}
		defer reader.Close()

		start := time.Now()
		sig, err := reader.NetworkSignals(ctx, engine.NetworkSignalsQuery{NodeNames: []string{"n1"}})
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("NetworkSignals returned error on timeout: %v", err)
		}
		if sig.Available || sig.Source != "unavailable" || sig.DegradedReason == "" {
			t.Errorf("timeout got %+v, want Available=false with DegradedReason", sig)
		}
		if elapsed > 2800*time.Millisecond {
			t.Errorf("timeout scrape took %v, expected <= 2.8s bound", elapsed)
		}
	})
}

func TestAirgappedHubbleRelayBlocksNonLocalEndpoint(t *testing.T) {
	ctx := context.Background()
	reader := k8s.NewDirectReader(nil, nil, "airgap-ctx")
	reader.SetAirgapped(true)

	for _, blocked := range []string{
		"hubble-relay.prod.example.com:4245",
		"8.8.8.8:4245",
		"169.254.169.254:4245",
	} {
		t.Setenv("KAIS_HUBBLE_RELAY_ADDR", blocked)
		start := time.Now()
		snap, err := reader.GetFlows(ctx, engine.FlowQuery{Namespace: "prod", Limit: 10})
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("GetFlows(%q) returned err: %v", blocked, err)
		}
		if snap == nil || snap.Available || snap.Source != "unavailable" {
			t.Fatalf("GetFlows(%q) = %+v, want Available=false Source=unavailable", blocked, snap)
		}
		if !strings.Contains(strings.ToLower(snap.DegradedReason), "airgap") {
			t.Errorf("GetFlows(%q) DegradedReason = %q, want airgap rejection reason", blocked, snap.DegradedReason)
		}
		if elapsed > 250*time.Millisecond {
			t.Errorf("GetFlows(%q) took %v; expected immediate pre-dial block", blocked, elapsed)
		}
	}

	// Verify KubeContextManager propagates SetAirgapped across Current() and SwitchContext().
	cm := k8s.NewStaticContextManager(
		"ctx-a",
		k8s.StaticContext{Name: "ctx-a", Cluster: "c1", Reader: reader},
		k8s.StaticContext{Name: "ctx-b", Cluster: "c2", Reader: k8s.NewDirectReader(nil, nil, "ctx-b")},
	)
	cm.SetAirgapped(false)
	nextReader, err := cm.SwitchContext("ctx-b")
	if err != nil {
		t.Fatalf("SwitchContext: %v", err)
	}
	t.Setenv("KAIS_HUBBLE_RELAY_ADDR", "hubble.external.example.com:4245")
	cm.SetAirgapped(true)
	if snap, err := nextReader.(engine.NetworkFlowProvider).GetFlows(ctx, engine.FlowQuery{}); err != nil || snap.Available || !strings.Contains(strings.ToLower(snap.DegradedReason), "airgap") {
		t.Errorf("propagated airgapped reader GetFlows = (%+v, %v), want airgapped block", snap, err)
	}

	// Verify file-backed KubeContextManager also propagates SetAirgapped to newly switched readers.
	kubeCfg := `apiVersion: v1
kind: Config
current-context: dev
clusters:
- name: dev-c
  cluster:
    server: https://127.0.0.1:6443
    insecure-skip-tls-verify: true
- name: prod-c
  cluster:
    server: https://127.0.0.1:7443
    insecure-skip-tls-verify: true
contexts:
- name: dev
  context:
    cluster: dev-c
    user: u
- name: prod
  context:
    cluster: prod-c
    user: u
users:
- name: u
  user:
    token: tok
`
	kcm, err := k8s.NewKubeContextManager(writeKubeconfig(t, kubeCfg), "")
	if err != nil {
		t.Fatalf("NewKubeContextManager: %v", err)
	}
	defer kcm.Close()
	k8s.SetReaderBuilderForTest(kcm, func(name string) (engine.ClusterReader, error) {
		return k8s.NewDirectReader(nil, nil, name), nil
	})
	kcm.SetAirgapped(true)
	switched, err := kcm.SwitchContext("prod")
	if err != nil {
		t.Fatalf("KubeContextManager.SwitchContext: %v", err)
	}
	if snap, err := switched.(engine.NetworkFlowProvider).GetFlows(ctx, engine.FlowQuery{}); err != nil || snap.Available || !strings.Contains(strings.ToLower(snap.DegradedReason), "airgap") {
		t.Errorf("KubeContextManager airgap propagation GetFlows = (%+v, %v), want airgap block", snap, err)
	}
}

func TestDirectReaderGetFlowsMockGRPCAndIngressStripping(t *testing.T) {
	ctx := context.Background()

	var capturedReq []byte
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = lis.Close() }()

	gsrv := grpc.NewServer(
		grpc.ForceServerCodec(rawBytesCodecForTest{}),
		grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
			var req rawBytesFrameForTest
			if err := stream.RecvMsg(&req); err != nil {
				return err
			}
			capturedReq = append([]byte(nil), req...)

			resp1 := encodeTestGetFlowsResponse(testFlowSpec{
				sec:     1700000100,
				verdict: 2, // DROPPED
				dir:     2, // EGRESS
				srcNS:   "prod",
				srcPod:  "checkout-api-7f8b",
				dstName: "api.stripe.com",
				dstPort: 443,
				tcp:     true,
				dropRsn: 133, // POLICY_DENIED
			})
			resp2 := encodeTestGetFlowsResponse(testFlowSpec{
				sec:        1700000101,
				verdict:    1, // FORWARDED
				dir:        1, // INGRESS
				srcNS:      "prod",
				srcPod:     "frontend-1",
				dstNS:      "prod",
				dstPod:     "checkout-api-7f8b",
				dstPort:    8080,
				tcp:        true,
				httpMethod: "POST",
				httpCode:   200,
				httpURL:    fmt.Sprintf("https://%s@checkout.prod.svc.cluster.local:8080/v1/pay?token=%s&api_key=abc#frag", "demo:redacted-pass", "supersecret"),
				httpHeader: [2]string{"Authorization", "Bearer " + "top-secret-token"},
			})
			resp3 := encodeTestGetFlowsResponse(testFlowSpec{
				sec:      1700000102,
				verdict:  3, // ERROR
				dir:      2, // EGRESS
				srcNS:    "prod",
				srcPod:   "checkout-api-7f8b",
				dstNS:    "kube-system",
				dstPod:   "coredns-1",
				dstPort:  53,
				udp:      true,
				dnsQuery: "db.internal.",
				dnsRCode: 3, // NXDOMAIN
			})
			for _, payload := range [][]byte{resp1, resp2, resp3} {
				f := rawBytesFrameForTest(payload)
				if err := stream.SendMsg(&f); err != nil {
					return err
				}
			}
			return nil
		}),
	)
	go func() { _ = gsrv.Serve(lis) }()
	defer gsrv.Stop()

	t.Setenv("KAIS_HUBBLE_RELAY_ADDR", lis.Addr().String())
	reader := k8s.NewDirectReader(nil, nil, "dpv2-gke")
	reader.SetAirgapped(true) // 127.0.0.1 loopback MUST be permitted in airgapped mode.

	snap, err := reader.GetFlows(ctx, engine.FlowQuery{
		Namespace: "prod",
		Pod:       "checkout-api-7f8b",
		Verdict:   "DROPPED",
		Limit:     500, // exceeds max 200 -> clamped inside GetFlowsRequest
	})
	if err != nil {
		t.Fatalf("GetFlows err: %v", err)
	}
	if !snap.Available || snap.Source != "hubble-grpc" {
		t.Fatalf("FlowSnapshot = %+v, want Available=true Source=hubble-grpc", snap)
	}
	if !snap.DNSAvailable || !snap.HTTPL7Available {
		t.Errorf("DNSAvailable=%v HTTPL7Available=%v, want true/true", snap.DNSAvailable, snap.HTTPL7Available)
	}
	if len(snap.Flows) != 3 {
		t.Fatalf("len(Flows) = %d, want 3", len(snap.Flows))
	}
	if snap.Flows[0].Verdict != "DROPPED" || snap.Flows[0].DropReason != "POLICY_DENIED" || snap.Flows[0].Direction != "EGRESS" {
		t.Errorf("Flow[0] = %+v, want DROPPED/EGRESS/POLICY_DENIED", snap.Flows[0])
	}
	httpFlow := snap.Flows[1]
	if strings.Contains(httpFlow.L7Summary, "supersecret") ||
		strings.Contains(httpFlow.L7Summary, "top-secret-token") ||
		strings.Contains(httpFlow.L7Summary, "api_key") ||
		strings.Contains(httpFlow.L7Summary, "Authorization") ||
		!strings.Contains(httpFlow.L7Summary, "/v1/pay") {
		t.Errorf("Flow[1] L7Summary leaked sensitive URL/header material or dropped path: %q", httpFlow.L7Summary)
	}
	if snap.Flows[2].Protocol != "DNS" || !strings.Contains(snap.Flows[2].L7Summary, "db.internal.") {
		t.Errorf("Flow[2] = %+v, want DNS db.internal.", snap.Flows[2])
	}
	if gotNum := decodeTestRequestNumber(capturedReq); gotNum != 200 {
		t.Errorf("GetFlowsRequest.number = %d, want clamped 200", gotNum)
	}
	if !hasTestRequestWhitelist(capturedReq) {
		t.Errorf("expected GetFlowsRequest to include field 6 whitelist FlowFilter")
	}
}

func TestDetectHubbleRelayNonBlockingOnRBAC(t *testing.T) {
	ctx := context.Background()

	// 403 RBAC denial probing kube-system/gke-managed-dpv2-observability Services returns false, nil.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/services/hubble-relay") {
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(r.URL.Path, "/gke-managed-dpv2-observability/") {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`))
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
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

	ok, err := reader.DetectHubbleRelay(ctx)
	if err != nil || ok {
		t.Fatalf("DetectHubbleRelay on RBAC 403 = (%v, %v), want (false, nil)", ok, err)
	}
	if errors.Is(err, engine.ErrForbidden) {
		t.Fatalf("DetectHubbleRelay should swallow RBAC 403 non-blockingly")
	}

	// Present Service in gke-managed-dpv2-observability returns true, nil.
	srvOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/namespaces/gke-managed-dpv2-observability/services/hubble-relay" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Service","metadata":{"name":"hubble-relay","namespace":"gke-managed-dpv2-observability"}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srvOK.Close()

	readerOK, err := k8s.NewDirectReaderFromRESTConfigForTest(&rest.Config{Host: srvOK.URL}, "dpv2")
	if err != nil {
		t.Fatalf("NewDirectReaderFromRESTConfigForTest: %v", err)
	}
	defer readerOK.Close()

	if ok, err := readerOK.DetectHubbleRelay(ctx); err != nil || !ok {
		t.Fatalf("DetectHubbleRelay with Service present = (%v, %v), want (true, nil)", ok, err)
	}
}

type rawBytesFrameForTest []byte

type rawBytesCodecForTest struct{}

func (rawBytesCodecForTest) Marshal(v any) ([]byte, error) {
	switch x := v.(type) {
	case *rawBytesFrameForTest:
		return *x, nil
	case rawBytesFrameForTest:
		return x, nil
	default:
		return nil, fmt.Errorf("unexpected type %T", v)
	}
}

func (rawBytesCodecForTest) Unmarshal(data []byte, v any) error {
	p, ok := v.(*rawBytesFrameForTest)
	if !ok {
		return fmt.Errorf("unexpected type %T", v)
	}
	*p = append((*p)[:0], data...)
	return nil
}

func (rawBytesCodecForTest) Name() string { return "proto" }

type testFlowSpec struct {
	sec        uint64
	verdict    uint64
	dir        uint64
	srcNS      string
	srcPod     string
	dstNS      string
	dstPod     string
	dstName    string
	dstPort    uint64
	tcp        bool
	udp        bool
	dropRsn    uint64
	httpMethod string
	httpCode   uint64
	httpURL    string
	httpHeader [2]string
	dnsQuery   string
	dnsRCode   uint64
}

func appendTagField(b []byte, num protowire.Number, typ protowire.Type) []byte {
	return protowire.AppendTag(b, num, typ)
}

func encodeTestGetFlowsResponse(spec testFlowSpec) []byte {
	var flowBuf []byte
	var ts []byte
	ts = protowire.AppendVarint(appendTagField(ts, 1, protowire.VarintType), spec.sec)
	flowBuf = protowire.AppendBytes(appendTagField(flowBuf, 1, protowire.BytesType), ts)
	flowBuf = protowire.AppendVarint(appendTagField(flowBuf, 2, protowire.VarintType), spec.verdict)
	if spec.tcp || spec.udp {
		var l4Inner, l4Outer []byte
		l4Inner = protowire.AppendVarint(appendTagField(l4Inner, 2, protowire.VarintType), spec.dstPort)
		if spec.tcp {
			l4Outer = protowire.AppendBytes(appendTagField(l4Outer, 1, protowire.BytesType), l4Inner)
		} else {
			l4Outer = protowire.AppendBytes(appendTagField(l4Outer, 2, protowire.BytesType), l4Inner)
		}
		flowBuf = protowire.AppendBytes(appendTagField(flowBuf, 6, protowire.BytesType), l4Outer)
	}
	if spec.srcNS != "" || spec.srcPod != "" {
		var ep []byte
		ep = protowire.AppendString(appendTagField(ep, 3, protowire.BytesType), spec.srcNS)
		ep = protowire.AppendString(appendTagField(ep, 5, protowire.BytesType), spec.srcPod)
		flowBuf = protowire.AppendBytes(appendTagField(flowBuf, 8, protowire.BytesType), ep)
	}
	if spec.dstNS != "" || spec.dstPod != "" {
		var ep []byte
		ep = protowire.AppendString(appendTagField(ep, 3, protowire.BytesType), spec.dstNS)
		ep = protowire.AppendString(appendTagField(ep, 5, protowire.BytesType), spec.dstPod)
		flowBuf = protowire.AppendBytes(appendTagField(flowBuf, 9, protowire.BytesType), ep)
	}
	if spec.dstName != "" {
		flowBuf = protowire.AppendString(appendTagField(flowBuf, 14, protowire.BytesType), spec.dstName)
	}
	if spec.httpMethod != "" || spec.dnsQuery != "" {
		var l7 []byte
		l7 = protowire.AppendVarint(appendTagField(l7, 1, protowire.VarintType), 1)
		if spec.dnsQuery != "" {
			var dns []byte
			dns = protowire.AppendString(appendTagField(dns, 1, protowire.BytesType), spec.dnsQuery)
			dns = protowire.AppendVarint(appendTagField(dns, 6, protowire.VarintType), spec.dnsRCode)
			l7 = protowire.AppendBytes(appendTagField(l7, 100, protowire.BytesType), dns)
		}
		if spec.httpMethod != "" {
			var hb []byte
			hb = protowire.AppendVarint(appendTagField(hb, 1, protowire.VarintType), spec.httpCode)
			hb = protowire.AppendString(appendTagField(hb, 2, protowire.BytesType), spec.httpMethod)
			hb = protowire.AppendString(appendTagField(hb, 3, protowire.BytesType), spec.httpURL)
			if spec.httpHeader[0] != "" {
				var hdr []byte
				hdr = protowire.AppendString(appendTagField(hdr, 1, protowire.BytesType), spec.httpHeader[0])
				hdr = protowire.AppendString(appendTagField(hdr, 2, protowire.BytesType), spec.httpHeader[1])
				hb = protowire.AppendBytes(appendTagField(hb, 5, protowire.BytesType), hdr)
			}
			l7 = protowire.AppendBytes(appendTagField(l7, 101, protowire.BytesType), hb)
		}
		flowBuf = protowire.AppendBytes(appendTagField(flowBuf, 15, protowire.BytesType), l7)
	}
	flowBuf = protowire.AppendVarint(appendTagField(flowBuf, 22, protowire.VarintType), spec.dir)
	if spec.dropRsn != 0 {
		flowBuf = protowire.AppendVarint(appendTagField(flowBuf, 25, protowire.VarintType), spec.dropRsn)
	}
	var resp []byte
	resp = protowire.AppendBytes(appendTagField(resp, 1, protowire.BytesType), flowBuf)
	return resp
}

func decodeTestRequestNumber(b []byte) uint64 {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return 0
		}
		b = b[n:]
		if num == 1 && typ == protowire.VarintType {
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return 0
			}
			return v
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return 0
		}
		b = b[m:]
	}
	return 0
}

func hasTestRequestWhitelist(b []byte) bool {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return false
		}
		b = b[n:]
		if num == 6 && typ == protowire.BytesType {
			return true
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return false
		}
		b = b[m:]
	}
	return false
}
