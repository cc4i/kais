package signals_test

import (
	"context"
	"errors"
	"io"
	"math"
	"reflect"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
	"github.com/cc4i/kais/kaiscore/pkg/signals"
)

type podLogCall struct {
	ns        string
	pod       string
	container string
}

type fakeClusterReader struct {
	docs     map[engine.GVR][]engine.ResourceDoc
	metrics  *engine.MetricsSnapshot
	logs     map[string]string
	logCalls []podLogCall
}

func (f *fakeClusterReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	return &engine.ServerCapabilities{EndpointSlices: true, MetricsServer: f.metrics != nil && f.metrics.Available}, nil
}
func (f *fakeClusterReader) ResolveGVR(context.Context, string) (engine.GVR, error) {
	return engine.GVRPods, nil
}
func (f *fakeClusterReader) PreferredGVR(_ context.Context, candidates ...engine.GVR) (engine.GVR, bool, error) {
	for _, c := range candidates {
		if _, ok := f.docs[c]; ok {
			return c, true, nil
		}
	}
	return engine.GVR{}, false, nil
}
func (f *fakeClusterReader) Get(_ context.Context, gvr engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
	for _, d := range f.docs[gvr] {
		if d.Ref.Namespace == ns && d.Ref.Name == name {
			cp := d
			return &cp, nil
		}
	}
	return nil, io.EOF
}
func (f *fakeClusterReader) List(_ context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	var out []engine.ResourceDoc
	for _, d := range f.docs[gvr] {
		if opts.Namespace == "" || d.Ref.Namespace == opts.Namespace {
			out = append(out, d)
		}
	}
	return out, nil
}
func (f *fakeClusterReader) Describe(context.Context, engine.GVR, string, string) (string, error) {
	return "", nil
}
func (f *fakeClusterReader) PodLogs(_ context.Context, ns, pod, container string, _ engine.LogOptions) (io.ReadCloser, error) {
	f.logCalls = append(f.logCalls, podLogCall{ns: ns, pod: pod, container: container})
	return io.NopCloser(strings.NewReader(f.logs[ns+"/"+pod])), nil
}
func (f *fakeClusterReader) Metrics(context.Context, string) (*engine.MetricsSnapshot, error) {
	if f.metrics == nil {
		return &engine.MetricsSnapshot{Available: false, DegradedReason: "metrics-server unavailable"}, nil
	}
	return f.metrics, nil
}
func (f *fakeClusterReader) CanI(context.Context, string, engine.GVR, string, string) (bool, error) {
	return true, nil
}
func (f *fakeClusterReader) DryRunPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.PatchPreview, error) {
	return nil, nil
}
func (f *fakeClusterReader) ApplyPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.ResourceDoc, error) {
	return nil, nil
}
func (f *fakeClusterReader) Close() {}

func TestAnalyzeWorkloadExtractsDeepSignalsAndScrubsLogs(t *testing.T) {
	t.Parallel()

	reader := &fakeClusterReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRDeployments: {
				{
					APIVersion: "apps/v1",
					Kind:       "Deployment",
					Ref:        engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"},
					Raw: map[string]any{
						"spec": map[string]any{
							"replicas": int64(8),
							"selector": map[string]any{
								"matchLabels": map[string]any{"app": "checkout-api"},
							},
						},
					},
				},
			},
			engine.GVRPods: {
				{
					APIVersion: "v1",
					Kind:       "Pod",
					Ref:        engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout-api-7f8b"},
					Labels:     map[string]string{"app": "checkout-api"},
					Raw: map[string]any{
						"status": map[string]any{
							"phase": "Running",
							"containerStatuses": []any{
								map[string]any{
									"name":         "app",
									"restartCount": int64(3),
									"lastState": map[string]any{
										"terminated": map[string]any{
											"exitCode": int64(137),
											"reason":   "OOMKilled",
										},
									},
								},
							},
						},
					},
				},
			},
			engine.GVRHorizontalPodAutoscalers: {
				{
					APIVersion: "autoscaling/v2",
					Kind:       "HorizontalPodAutoscaler",
					Ref:        engine.ResourceRef{Group: "autoscaling", Version: "v2", Resource: "horizontalpodautoscalers", Namespace: "prod", Name: "checkout-api-hpa"},
					Raw: map[string]any{
						"spec": map[string]any{
							"maxReplicas": int64(8),
							"scaleTargetRef": map[string]any{
								"kind": "Deployment",
								"name": "checkout-api",
							},
						},
						"status": map[string]any{
							"currentReplicas": int64(8),
						},
					},
				},
			},
			engine.GVRPodDisruptionBudgets: {
				{
					APIVersion: "policy/v1",
					Kind:       "PodDisruptionBudget",
					Ref:        engine.ResourceRef{Group: "policy", Version: "v1", Resource: "poddisruptionbudgets", Namespace: "prod", Name: "checkout-api-pdb"},
					Raw: map[string]any{
						"spec": map[string]any{
							"selector": map[string]any{"matchLabels": map[string]any{"app": "checkout-api"}},
						},
						"status": map[string]any{
							"disruptionsAllowed": int64(0),
						},
					},
				},
			},
			engine.GVRServices: {
				{
					APIVersion: "v1",
					Kind:       "Service",
					Ref:        engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "checkout-svc"},
					Raw: map[string]any{
						"spec": map[string]any{"selector": map[string]any{"app": "checkout-api"}},
					},
				},
			},
			engine.GVREndpointSlices: {
				{
					APIVersion: "discovery.k8s.io/v1",
					Kind:       "EndpointSlice",
					Ref:        engine.ResourceRef{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices", Namespace: "prod", Name: "checkout-svc-abc"},
					Labels:     map[string]string{"kubernetes.io/service-name": "checkout-svc"},
					Raw: map[string]any{
						"endpoints": []any{
							map[string]any{"conditions": map[string]any{"ready": true}},
							map[string]any{"conditions": map[string]any{"ready": false}},
						},
					},
				},
			},
			engine.GVREvents: {
				{
					APIVersion: "v1",
					Kind:       "Event",
					Ref:        engine.ResourceRef{Version: "v1", Resource: "events", Namespace: "prod", Name: "ev-probe"},
					Raw: map[string]any{
						"reason":         "Unhealthy",
						"message":        "Readiness probe failed: HTTP probe failed with statuscode: 503",
						"count":          int64(4),
						"involvedObject": map[string]any{"kind": "Pod", "name": "checkout-api-7f8b"},
					},
				},
			},
		},
		metrics: &engine.MetricsSnapshot{
			Available: true,
			Pods: []engine.PodMetrics{
				{
					Namespace: "prod",
					Name:      "checkout-api-7f8b",
					Containers: []engine.ContainerMetrics{
						{
							Name:             "app",
							CFSPeriods:       1000,
							CFSThrottled:     420,
							WorkingSetBytes:  450 * 1024 * 1024,
							MemoryLimitBytes: 512 * 1024 * 1024,
						},
					},
				},
			},
		},
		logs: map[string]string{
			"prod/checkout-api-7f8b": strings.Join([]string{
				"INFO GET /pay status=200 latency_ms=42",
				"INFO GET /pay status=200 latency_ms=65",
				"ERROR POST /pay status=503 latency_ms=412 Authorization: Bearer super_secret_token_99887766",
				"ERROR POST /pay status=503 latency_ms=520 upstream timeout",
				"INFO GET /health status=200 latency_ms=12",
			}, "\n"),
		},
	}

	collector := signals.NewCollector(reader, redact.DefaultScrubber())
	rep, err := collector.AnalyzeWorkload(context.Background(), "prod", "checkout-api")
	if err != nil {
		t.Fatalf("AnalyzeWorkload: %v", err)
	}

	if math.Abs(rep.CFSThrottlePct-42.0) > 0.01 {
		t.Errorf("CFSThrottlePct = %.2f, want 42.0", rep.CFSThrottlePct)
	}
	if rep.OOMCount24h != 3 {
		t.Errorf("OOMCount24h = %d, want 3", rep.OOMCount24h)
	}
	if math.Abs(rep.HPASaturationPct-100.0) > 0.01 {
		t.Errorf("HPASaturationPct = %.2f, want 100.0", rep.HPASaturationPct)
	}
	if !rep.HasPDB || rep.PDBDisruptionsAllowed != 0 {
		t.Errorf("PDB = (has=%v, allowed=%d), want (true, 0)", rep.HasPDB, rep.PDBDisruptionsAllowed)
	}
	if rep.ReadinessFailures < 4 {
		t.Errorf("ReadinessFailures = %d, want >= 4", rep.ReadinessFailures)
	}
	if rep.ReadyEndpoints != 1 || rep.TotalEndpoints != 2 {
		t.Errorf("Endpoints = %d/%d, want 1/2", rep.ReadyEndpoints, rep.TotalEndpoints)
	}
	if rep.LogErrorRatePerMin <= 0 || rep.LatencyP95Ms < 412 {
		t.Errorf("Log signals unexpected: errRate=%.2f p50=%.1f p95=%.1f p99=%.1f", rep.LogErrorRatePerMin, rep.LatencyP50Ms, rep.LatencyP95Ms, rep.LatencyP99Ms)
	}
	for _, sample := range rep.LogSamples {
		if strings.Contains(sample, "super_secret_token_99887766") {
			t.Fatalf("LogSamples leaked raw bearer token: %s", sample)
		}
	}
}

func TestAnalyzeWorkloadDegradesGracefullyWithoutMetricsServer(t *testing.T) {
	t.Parallel()

	reader := &fakeClusterReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRPods: {
				{
					APIVersion: "v1",
					Kind:       "Pod",
					Ref:        engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "worker-1"},
					Labels:     map[string]string{"app": "worker"},
					Raw:        map[string]any{"status": map[string]any{"phase": "Running"}},
				},
			},
		},
		metrics: nil,
		logs:    map[string]string{"prod/worker-1": "INFO ok latency_ms=10\n"},
	}

	collector := signals.NewCollector(reader, redact.DefaultScrubber())
	rep, err := collector.AnalyzeWorkload(context.Background(), "prod", "worker")
	if err != nil {
		t.Fatalf("AnalyzeWorkload should degrade cleanly without metrics-server, got %v", err)
	}
	if len(rep.DegradedSources) == 0 {
		t.Errorf("expected DegradedSources to report metrics-server unavailable")
	}
	if !strings.Contains(rep.Summary, "healthy") {
		t.Errorf("expected healthy summary for clean worker, got %q", rep.Summary)
	}

	// AnalyzeLogs + seconds-unit latency parsing + CFS/Memory helper boundaries
	reader.logs["prod/worker-1"] = "ERROR fail elapsed=1.5s\nERROR fail elapsed=250ms\nINFO ok took=20ms\n"
	logRep, err := collector.AnalyzeLogs(context.Background(), "prod", "worker-1", "app", engine.LogOptions{TailLines: 50})
	if err != nil {
		t.Fatalf("AnalyzeLogs: %v", err)
	}
	if logRep.ErrorLines != 2 || logRep.P95Ms < 1500 || len(logRep.Clusters) == 0 {
		t.Errorf("unexpected AnalyzeLogs result: %+v", logRep)
	}
	if got := signals.ComputeCFSThrottlePct(0, 10); got != 0 {
		t.Errorf("ComputeCFSThrottlePct(0, 10) = %v, want 0", got)
	}
	if got := signals.ComputeCFSThrottlePct(10, 20); got != 100 {
		t.Errorf("ComputeCFSThrottlePct clamp = %v, want 100", got)
	}
	if got := signals.ComputeMemoryHeadroomPct(600, 500); got != 0 {
		t.Errorf("ComputeMemoryHeadroomPct over-limit = %v, want 0", got)
	}
	if got := signals.ComputeMemoryHeadroomPct(100, 0); got != 100 {
		t.Errorf("ComputeMemoryHeadroomPct no-limit = %v, want 100", got)
	}
}

func TestAnalyzeWorkloadAllNamespacesMultiContainerLogs(t *testing.T) {
	t.Parallel()

	reader := &fakeClusterReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRPods: {{
				APIVersion: "v1",
				Kind:       "Pod",
				Ref:        engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "payments-api-7f9d"},
				Labels:     map[string]string{"app": "payments-api"},
				Raw: map[string]any{
					"spec": map[string]any{
						"containers": []any{
							map[string]any{"name": "api"},
							map[string]any{"name": "istio-proxy"},
						},
					},
				},
			}},
		},
		logs: map[string]string{
			"payments/payments-api-7f9d": "ERROR latency_ms=300 boom\n",
		},
	}

	collector := signals.NewCollector(reader, redact.DefaultScrubber())
	rep, err := collector.AnalyzeWorkload(context.Background(), "", "payments-api")
	if err != nil {
		t.Fatalf("AnalyzeWorkload: %v", err)
	}
	if len(reader.logCalls) != 1 || reader.logCalls[0].ns != "payments" || reader.logCalls[0].container != "api" {
		t.Fatalf("expected PodLogs(ns=payments, container=api), got %+v", reader.logCalls)
	}
	if rep.LogErrorRatePerMin <= 0 {
		t.Fatalf("expected parsed log metrics from payments pod, got %+v", rep)
	}
}

func TestExtractLogMetricsHandlesOver1MiBSingleLine(t *testing.T) {
	t.Parallel()

	hugePayload := strings.Repeat("x", 1200*1024)
	stream := "INFO startup complete\nERROR latency_ms=250 msg=" + hugePayload + "\n"
	rep, samples, err := signals.ExtractLogMetrics(
		strings.NewReader(stream),
		redact.DefaultScrubber(),
		engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-1"},
		5.0,
	)
	if err != nil {
		t.Fatalf("ExtractLogMetrics >1MiB single line err = %v", err)
	}
	if rep.TotalLines != 2 || rep.ErrorLines != 1 || rep.P50Ms != 250 || len(samples) != 1 {
		t.Fatalf("unexpected metrics for >1MiB line: rep=%+v samples=%d", rep, len(samples))
	}
}

func TestAnalyzeNamespaceComputeWorstFirstAndDegraded(t *testing.T) {
	t.Parallel()

	reader := &fakeClusterReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRDeployments: {
				{
					APIVersion: "apps/v1", Kind: "Deployment",
					Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "payments", Name: "worker-ok"},
					Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "worker"}}}},
				},
				{
					APIVersion: "apps/v1", Kind: "Deployment",
					Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "payments", Name: "api-hot"},
					Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "api"}}}},
				},
			},
			engine.GVRPods: {
				{
					APIVersion: "v1", Kind: "Pod",
					Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "worker-0"},
					Labels: map[string]string{"app": "worker"},
					Raw:    map[string]any{"status": map[string]any{"phase": "Running"}},
				},
				{
					APIVersion: "v1", Kind: "Pod",
					Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "api-0"},
					Labels: map[string]string{"app": "api"},
					Raw: map[string]any{
						"status": map[string]any{
							"containerStatuses": []any{
								map[string]any{
									"name":         "app",
									"restartCount": 6,
									"lastState":    map[string]any{"terminated": map[string]any{"exitCode": 137, "reason": "OOMKilled"}},
								},
							},
						},
					},
				},
			},
			engine.GVRHorizontalPodAutoscalers: {
				{
					APIVersion: "autoscaling/v2", Kind: "HorizontalPodAutoscaler",
					Ref: engine.ResourceRef{Group: "autoscaling", Version: "v2", Resource: "horizontalpodautoscalers", Namespace: "payments", Name: "api-hpa"},
					Raw: map[string]any{
						"spec":   map[string]any{"maxReplicas": 10, "scaleTargetRef": map[string]any{"name": "api-hot"}},
						"status": map[string]any{"currentReplicas": 10},
					},
				},
			},
			engine.GVRPodDisruptionBudgets: {
				{
					APIVersion: "policy/v1", Kind: "PodDisruptionBudget",
					Ref: engine.ResourceRef{Group: "policy", Version: "v1", Resource: "poddisruptionbudgets", Namespace: "payments", Name: "api-pdb"},
					Raw: map[string]any{
						"spec":   map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "api"}}},
						"status": map[string]any{"disruptionsAllowed": 0},
					},
				},
			},
		},
		metrics: &engine.MetricsSnapshot{
			Available: true,
			Pods: []engine.PodMetrics{
				{
					Namespace: "payments", Name: "api-0",
					Containers: []engine.ContainerMetrics{
						{Name: "app", CFSPeriods: 1000, CFSThrottled: 600, WorkingSetBytes: 900, MemoryLimitBytes: 1000},
					},
				},
				{
					Namespace: "payments", Name: "worker-0",
					Containers: []engine.ContainerMetrics{
						{Name: "app", CFSPeriods: 1000, CFSThrottled: 10, WorkingSetBytes: 150, MemoryLimitBytes: 1000},
					},
				},
			},
		},
	}

	rep, err := signals.NewCollector(reader, nil).AnalyzeNamespaceCompute(context.Background(), "payments")
	if err != nil {
		t.Fatalf("AnalyzeNamespaceCompute: %v", err)
	}
	if len(rep.Rows) != 2 {
		t.Fatalf("expected 2 workload rows, got %+v", rep.Rows)
	}
	if rep.Rows[0].Target.Name != "api-hot" {
		t.Fatalf("expected worst-first ordering with api-hot first, got %s", rep.Rows[0].Target.Name)
	}
	if rep.Rows[0].CFSThrottlePct != 60 || rep.Rows[0].MemoryHeadroomPct != 10 || rep.Rows[0].OOMCount24h != 6 || rep.Rows[0].HPASaturationPct != 100 || !rep.Rows[0].HasPDB || rep.Rows[0].PDBDisruptionsAllowed != 0 {
		t.Fatalf("unexpected api-hot compute row: %+v", rep.Rows[0])
	}
	if rep.TotalOOM24h != 6 || rep.MinMemoryHeadroomPct != 10 {
		t.Fatalf("unexpected compute rollups: %+v", rep)
	}

	reader.metrics = nil
	degRep, err := signals.NewCollector(reader, nil).AnalyzeNamespaceCompute(context.Background(), "payments")
	if err != nil {
		t.Fatalf("AnalyzeNamespaceCompute degraded: %v", err)
	}
	if len(degRep.DegradedSources) == 0 || degRep.TotalOOM24h != 6 {
		t.Fatalf("expected degraded metrics notice and preserved lifecycle OOMs, got %+v", degRep)
	}
}

type networkTelemetryFakeReader struct {
	*fakeClusterReader
	mu      sync.Mutex
	queries []engine.NetworkSignalsQuery
	netSig  *engine.NetworkSignals
	netErr  error
}

func (n *networkTelemetryFakeReader) NetworkSignals(_ context.Context, q engine.NetworkSignalsQuery) (*engine.NetworkSignals, error) {
	n.mu.Lock()
	n.queries = append(n.queries, q)
	sig, err := n.netSig, n.netErr
	n.mu.Unlock()
	return sig, err
}

func (n *networkTelemetryFakeReader) recordedQueries() []engine.NetworkSignalsQuery {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]engine.NetworkSignalsQuery, len(n.queries))
	copy(out, n.queries)
	return out
}

func newDPv2WorkloadReader(sig *engine.NetworkSignals, netErr error) *networkTelemetryFakeReader {
	base := &fakeClusterReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRDeployments: {
				{
					APIVersion: "apps/v1",
					Kind:       "Deployment",
					Ref:        engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout"},
					Raw: map[string]any{
						"spec": map[string]any{
							"selector": map[string]any{
								"matchLabels": map[string]any{"app": "checkout"},
							},
						},
					},
				},
			},
			engine.GVRPods: {
				{
					APIVersion: "v1",
					Kind:       "Pod",
					Ref:        engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout-b"},
					Labels:     map[string]string{"app": "checkout"},
					Raw: map[string]any{
						"spec": map[string]any{"nodeName": "gke-node-2"},
					},
				},
				{
					APIVersion: "v1",
					Kind:       "Pod",
					Ref:        engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout-a"},
					Labels:     map[string]string{"app": "checkout"},
					Raw: map[string]any{
						"spec": map[string]any{"nodeName": "gke-node-1"},
					},
				},
				{
					APIVersion: "v1",
					Kind:       "Pod",
					Ref:        engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout-c"},
					Labels:     map[string]string{"app": "checkout"},
					Raw: map[string]any{
						"spec": map[string]any{"nodeName": "gke-node-1"},
					},
				},
				{
					APIVersion: "v1",
					Kind:       "Pod",
					Ref:        engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout-pending"},
					Labels:     map[string]string{"app": "checkout"},
					Raw: map[string]any{
						"spec": map[string]any{"nodeName": ""},
					},
				},
				{
					APIVersion: "v1",
					Kind:       "Pod",
					Ref:        engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "payments-1"},
					Labels:     map[string]string{"app": "payments"},
					Raw: map[string]any{
						"spec": map[string]any{"nodeName": "other-node"},
					},
				},
			},
		},
		metrics: &engine.MetricsSnapshot{Available: true},
		logs:    map[string]string{},
	}
	return &networkTelemetryFakeReader{
		fakeClusterReader: base,
		netSig:            sig,
		netErr:            netErr,
	}
}

func TestAnalyzeWorkloadNetworkSignalsNodeResolutionAndSummary(t *testing.T) {
	t.Parallel()

	anomalous := &engine.NetworkSignals{
		Available:         true,
		Source:            "anetd-metrics",
		EgressFlowsPerS:   120.5,
		IngressFlowsPerS:  98.2,
		DropRatePerS:      14.5,
		TCPRSTRatePerS:    7.2,
		ConntrackUsagePct: 86.0,
		BPFMapPressurePct: 82.0,
		TopDropReasons: []engine.DropReasonCount{
			{Reason: "POLICY_DENIED", Direction: "egress", RatePerS: 14.5, Total: 290},
		},
		DNSAvailable:     true,
		DNSErrorRatePerS: 3.1,
		HTTPL7Available:  true,
		HTTP5xxRatePerS:  2.5,
		HTTPP95Ms:        340.0,
		HealthyAnetdPods: 1,
		TotalAnetdPods:   2,
		ScrapedNodes:     2,
	}
	reader := newDPv2WorkloadReader(anomalous, nil)

	rep, err := signals.NewCollector(reader, redact.DefaultScrubber()).AnalyzeWorkload(context.Background(), "prod", "checkout")
	if err != nil {
		t.Fatalf("AnalyzeWorkload: %v", err)
	}
	recorded := reader.recordedQueries()
	if len(recorded) != 1 {
		t.Fatalf("NetworkSignals called %d times, want 1", len(recorded))
	}
	gotQuery := recorded[0]
	if gotQuery.Namespace != "prod" {
		t.Errorf("NetworkSignalsQuery.Namespace = %q, want %q", gotQuery.Namespace, "prod")
	}
	wantNodes := []string{"gke-node-1", "gke-node-2"}
	if !reflect.DeepEqual(gotQuery.NodeNames, wantNodes) {
		t.Errorf("NetworkSignalsQuery.NodeNames = %v, want %v", gotQuery.NodeNames, wantNodes)
	}
	wantPods := []string{"checkout-a", "checkout-b", "checkout-c", "checkout-pending"}
	if !reflect.DeepEqual(gotQuery.PodNames, wantPods) {
		t.Errorf("NetworkSignalsQuery.PodNames = %v, want %v", gotQuery.PodNames, wantPods)
	}
	if rep.NetworkSignals == nil || !rep.NetworkSignals.Available {
		t.Fatalf("rep.NetworkSignals = %+v, want non-nil Available=true", rep.NetworkSignals)
	}
	if rep.NetworkSignals.DropRatePerS != 14.5 || len(rep.NetworkSignals.TopDropReasons) != 1 || rep.NetworkSignals.TopDropReasons[0].Reason != "POLICY_DENIED" {
		t.Errorf("unexpected rep.NetworkSignals: %+v", rep.NetworkSignals)
	}
	for _, wantSub := range []string{"POLICY_DENIED", "14.5/s", "TCP RST", "conntrack", "BPF", "anetd 1/2", "DNS", "HTTP L7"} {
		if !strings.Contains(rep.Summary, wantSub) {
			t.Errorf("Summary %q missing %q", rep.Summary, wantSub)
		}
	}

	// Healthy NetworkSignals produces healthy summary with no false bottleneck alerts.
	healthyReader := newDPv2WorkloadReader(&engine.NetworkSignals{
		Available:        true,
		Source:           "anetd-metrics",
		EgressFlowsPerS:  42.0,
		IngressFlowsPerS: 38.0,
		HealthyAnetdPods: 2,
		TotalAnetdPods:   2,
		ScrapedNodes:     2,
		DNSAvailable:     true,
		HTTPL7Available:  true,
	}, nil)
	healthyRep, err := signals.NewCollector(healthyReader, nil).AnalyzeWorkload(context.Background(), "prod", "checkout")
	if err != nil {
		t.Fatalf("AnalyzeWorkload healthy: %v", err)
	}
	if !strings.Contains(healthyRep.Summary, "healthy") {
		t.Errorf("expected healthy summary for clean DPv2 signals, got %q", healthyRep.Summary)
	}
}

func TestAnalyzeWorkloadNetworkSignalsConditionalDNSAndHTTPL7Flags(t *testing.T) {
	t.Parallel()

	// Both DNS and HTTP L7 visibility disabled: stale/non-zero rates must be suppressed and not surfaced as anomalies.
	offReader := newDPv2WorkloadReader(&engine.NetworkSignals{
		Available:        true,
		Source:           "anetd-metrics",
		DNSAvailable:     false,
		DNSErrorRatePerS: 9.5,
		HTTPL7Available:  false,
		HTTP5xxRatePerS:  4.2,
		HTTPP95Ms:        850.0,
		HealthyAnetdPods: 2,
		TotalAnetdPods:   2,
	}, nil)
	offRep, err := signals.NewCollector(offReader, redact.DefaultScrubber()).AnalyzeWorkload(context.Background(), "prod", "checkout")
	if err != nil {
		t.Fatalf("AnalyzeWorkload L7 off: %v", err)
	}
	if offRep.NetworkSignals == nil {
		t.Fatalf("expected non-nil NetworkSignals")
	}
	if offRep.NetworkSignals.DNSAvailable || offRep.NetworkSignals.DNSErrorRatePerS != 0 {
		t.Errorf("expected DNSAvailable=false and DNSErrorRatePerS=0, got %+v", offRep.NetworkSignals)
	}
	if offRep.NetworkSignals.HTTPL7Available || offRep.NetworkSignals.HTTP5xxRatePerS != 0 || offRep.NetworkSignals.HTTPP95Ms != 0 {
		t.Errorf("expected HTTPL7Available=false and HTTP L7 counters zeroed, got %+v", offRep.NetworkSignals)
	}
	if !strings.Contains(offRep.Summary, "healthy") {
		t.Errorf("expected healthy summary when DNS/HTTPL7 disabled, got %q", offRep.Summary)
	}

	// DNS available only: DNS error anomaly surfaces while HTTP L7 stays disabled/zeroed.
	dnsOnlyReader := newDPv2WorkloadReader(&engine.NetworkSignals{
		Available:        true,
		Source:           "anetd-metrics",
		DNSAvailable:     true,
		DNSErrorRatePerS: 2.5,
		HTTPL7Available:  false,
		HTTP5xxRatePerS:  7.0,
		HTTPP95Ms:        900.0,
	}, nil)
	dnsRep, err := signals.NewCollector(dnsOnlyReader, nil).AnalyzeWorkload(context.Background(), "prod", "checkout")
	if err != nil {
		t.Fatalf("AnalyzeWorkload DNS only: %v", err)
	}
	if !dnsRep.NetworkSignals.DNSAvailable || dnsRep.NetworkSignals.DNSErrorRatePerS != 2.5 {
		t.Errorf("expected active DNS rate preserved, got %+v", dnsRep.NetworkSignals)
	}
	if dnsRep.NetworkSignals.HTTPL7Available || dnsRep.NetworkSignals.HTTP5xxRatePerS != 0 || dnsRep.NetworkSignals.HTTPP95Ms != 0 {
		t.Errorf("expected disabled HTTP L7 counters zeroed, got %+v", dnsRep.NetworkSignals)
	}
	if !strings.Contains(dnsRep.Summary, "DNS") || strings.Contains(dnsRep.Summary, "HTTP L7") {
		t.Errorf("expected DNS-only summary, got %q", dnsRep.Summary)
	}
}

func TestAnalyzeWorkloadNetworkSignalsDegradedSourcesAndScrubbing(t *testing.T) {
	t.Parallel()

	rawInput := &engine.NetworkSignals{
		Available:      false,
		Source:         "unavailable",
		DegradedReason: "kube-system pods/proxy denied (Autopilot RBAC); token=super_secret_token_99887766 Authorization: Bearer abcdefghijklmnop configure MCPPresetPrometheus",
		TopDropReasons: []engine.DropReasonCount{
			{Reason: "POLICY_DENIED password=leakpass", Total: 1},
		},
	}
	reader := newDPv2WorkloadReader(rawInput, nil)
	reader.metrics = nil

	rep, err := signals.NewCollector(reader, redact.DefaultScrubber()).AnalyzeWorkload(context.Background(), "prod", "checkout")
	if err != nil {
		t.Fatalf("AnalyzeWorkload degraded: %v", err)
	}
	if rep.NetworkSignals == nil || rep.NetworkSignals.Available {
		t.Fatalf("expected unavailable NetworkSignals, got %+v", rep.NetworkSignals)
	}
	for _, secret := range []string{"super_secret_token_99887766", "abcdefghijklmnop", "leakpass"} {
		if strings.Contains(rep.NetworkSignals.DegradedReason, secret) {
			t.Fatalf("DegradedReason leaked secret %q: %s", secret, rep.NetworkSignals.DegradedReason)
		}
		if len(rep.NetworkSignals.TopDropReasons) > 0 && strings.Contains(rep.NetworkSignals.TopDropReasons[0].Reason, secret) {
			t.Fatalf("TopDropReasons leaked secret %q: %s", secret, rep.NetworkSignals.TopDropReasons[0].Reason)
		}
		for _, ds := range rep.DegradedSources {
			if strings.Contains(ds, secret) {
				t.Fatalf("DegradedSources leaked secret %q: %v", secret, rep.DegradedSources)
			}
		}
	}
	if !strings.Contains(rep.NetworkSignals.DegradedReason, "pods/proxy denied") || !strings.Contains(rep.NetworkSignals.DegradedReason, "MCPPresetPrometheus") {
		t.Errorf("expected Autopilot guidance preserved, got %q", rep.NetworkSignals.DegradedReason)
	}
	if len(rep.DegradedSources) != 2 {
		t.Errorf("expected metrics + network degraded sources, got %v", rep.DegradedSources)
	}
	if !strings.Contains(rawInput.DegradedReason, "super_secret_token_99887766") {
		t.Errorf("Collector mutated provider input NetworkSignals in place")
	}

	// Provider returning nil + error degrades cleanly into NetworkSignals and scrubbed DegradedSources.
	errReader := newDPv2WorkloadReader(nil, errors.New("dial tcp 10.0.0.5:4245: Authorization: Bearer secret_token_1234567890"))
	errRep, err := signals.NewCollector(errReader, redact.DefaultScrubber()).AnalyzeWorkload(context.Background(), "prod", "checkout")
	if err != nil {
		t.Fatalf("AnalyzeWorkload network error must degrade cleanly, got %v", err)
	}
	if errRep.NetworkSignals == nil || errRep.NetworkSignals.Available || errRep.NetworkSignals.Source != "unavailable" {
		t.Fatalf("expected degraded NetworkSignals on error, got %+v", errRep.NetworkSignals)
	}
	if strings.Contains(errRep.NetworkSignals.DegradedReason, "secret_token_1234567890") {
		t.Fatalf("error DegradedReason leaked bearer token: %s", errRep.NetworkSignals.DegradedReason)
	}
	if len(errRep.DegradedSources) != 1 || !strings.Contains(errRep.DegradedSources[0], "network signals unavailable") {
		t.Fatalf("expected scrubbed network error in DegradedSources, got %v", errRep.DegradedSources)
	}

	// Non-DPv2 cluster returning Available=false with empty DegradedReason must not pollute DegradedSources.
	nonDPv2Reader := newDPv2WorkloadReader(&engine.NetworkSignals{Available: false, Source: "unavailable"}, nil)
	nonDPv2Rep, err := signals.NewCollector(nonDPv2Reader, nil).AnalyzeWorkload(context.Background(), "prod", "checkout")
	if err != nil {
		t.Fatalf("AnalyzeWorkload non-DPv2: %v", err)
	}
	if len(nonDPv2Rep.DegradedSources) != 0 {
		t.Fatalf("expected empty DegradedSources when DegradedReason is empty, got %v", nonDPv2Rep.DegradedSources)
	}
}

func TestExtractLogMetricsRecentLinesScrubsInlineKVAndBounds(t *testing.T) {
	t.Parallel()

	var sb strings.Builder
	for i := 1; i <= 55; i++ {
		switch i {
		case 50:
			sb.WriteString("goroutine 1 [running]: runtime panic without error keyword --tls-key=supersecretkey9988\n")
		case 54:
			sb.WriteString("startup config Authorization: Bearer sk-live-secret999999999999\n")
		default:
			sb.WriteString("INFO startup line ")
			sb.WriteString(strings.Repeat("x", 30))
			sb.WriteByte('\n')
		}
	}

	rep, _, err := signals.ExtractLogMetrics(
		strings.NewReader(sb.String()),
		redact.DefaultScrubber(),
		engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-0"},
		5,
	)
	if err != nil {
		t.Fatalf("ExtractLogMetrics: %v", err)
	}
	if len(rep.RecentLines) == 0 || len(rep.RecentLines) > 40 {
		t.Fatalf("len(RecentLines) = %d, want 1..40", len(rep.RecentLines))
	}
	joined := strings.Join(rep.RecentLines, "\n")
	if len(joined) > 8*1024 {
		t.Fatalf("RecentLines byte size = %d, want <= 8192", len(joined))
	}
	if !strings.Contains(joined, "goroutine 1 [running]") {
		t.Errorf("RecentLines missing trailing non-ERROR panic line: %v", rep.RecentLines)
	}
	for _, secret := range []string{"supersecretkey9988", "sk-live-secret999999999999"} {
		if strings.Contains(joined, secret) {
			t.Fatalf("RecentLines leaked secret %q: %s", secret, joined)
		}
	}

	// Verify 8 KiB byte ceiling when lines are long.
	var big strings.Builder
	for i := range 35 {
		big.WriteString("INFO ")
		big.WriteString(strings.Repeat(string(rune('a'+(i%26))), 600))
		big.WriteByte('\n')
	}
	bigRep, _, err := signals.ExtractLogMetrics(strings.NewReader(big.String()), redact.DefaultScrubber(), engine.ResourceRef{Name: "big"}, 5)
	if err != nil {
		t.Fatalf("ExtractLogMetrics big: %v", err)
	}
	totalBytes := 0
	for _, l := range bigRep.RecentLines {
		totalBytes += len(l)
	}
	if len(bigRep.RecentLines) == 0 || totalBytes > 8*1024 {
		t.Fatalf("big RecentLines count=%d bytes=%d, want >0 and <=8192", len(bigRep.RecentLines), totalBytes)
	}

	// Single >8 KiB line with multi-byte UTF-8 runes must truncate strictly on a UTF-8 rune boundary.
	singleUTF8 := "INFO " + strings.Repeat("🔥", 2500) + "\n"
	utf8Rep, _, err := signals.ExtractLogMetrics(strings.NewReader(singleUTF8), redact.DefaultScrubber(), engine.ResourceRef{Name: "utf8"}, 5)
	if err != nil {
		t.Fatalf("ExtractLogMetrics singleUTF8: %v", err)
	}
	if len(utf8Rep.RecentLines) != 1 || len(utf8Rep.RecentLines[0]) > 8*1024 || !utf8.ValidString(utf8Rep.RecentLines[0]) {
		t.Fatalf("single >8 KiB UTF-8 line cut invalidly: len=%d bytes=%d valid=%v",
			len(utf8Rep.RecentLines), len(utf8Rep.RecentLines[0]), utf8.ValidString(utf8Rep.RecentLines[0]))
	}
}
