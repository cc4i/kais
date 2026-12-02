package signals_test

import (
	"context"
	"io"
	"math"
	"strings"
	"testing"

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
