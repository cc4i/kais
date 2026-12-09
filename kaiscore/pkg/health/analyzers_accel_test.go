package health_test

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/health"
)

type accelTestReader struct {
	*healthFakeReader
	sig         *engine.AcceleratorSignals
	sigCalls    atomic.Int64
	logCalls    atomic.Int64
	podLogs     map[string]string
	forbidNodes bool
	caps        engine.ServerCapabilities
}

func (r *accelTestReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	cp := r.caps
	return &cp, nil
}

func (r *accelTestReader) List(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	if r.forbidNodes && gvr == engine.GVRNodes {
		return nil, engine.ErrForbidden
	}
	return r.healthFakeReader.List(ctx, gvr, opts)
}

func (r *accelTestReader) PodLogs(_ context.Context, ns, pod, _ string, _ engine.LogOptions) (io.ReadCloser, error) {
	r.logCalls.Add(1)
	if txt, ok := r.podLogs[ns+"/"+pod]; ok {
		return io.NopCloser(strings.NewReader(txt)), nil
	}
	return io.NopCloser(strings.NewReader("")), nil
}

func (r *accelTestReader) AcceleratorSignals(_ context.Context, _ engine.AcceleratorSignalsQuery) (*engine.AcceleratorSignals, error) {
	r.sigCalls.Add(1)
	if r.sig == nil {
		return &engine.AcceleratorSignals{Detected: false}, nil
	}
	return engine.CloneAcceleratorSignals(r.sig), nil
}

func TestCPUOnlyClusterAutoSkipsAll4AccelAnalyzers(t *testing.T) {
	t.Parallel()

	reader := &healthFakeReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRNodes: {
				{
					Kind: "Node",
					Ref:  engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "cpu-node-1"},
					Raw: map[string]any{
						"status": map[string]any{
							"capacity":    map[string]any{"cpu": "8", "memory": "32Gi"},
							"allocatable": map[string]any{"cpu": "8", "memory": "32Gi"},
							"conditions":  []any{map[string]any{"type": "Ready", "status": "True"}},
						},
					},
				},
			},
			engine.GVRPods: {
				{
					Kind: "Pod",
					Ref:  engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "web-0"},
					Raw: map[string]any{
						"spec":   map[string]any{"containers": []any{map[string]any{"name": "app"}}},
						"status": map[string]any{"phase": "Running"},
					},
				},
			},
		},
	}

	runner := health.NewRunner(reader, "cpu-cluster")
	names := runner.AnalyzerNames()
	if len(names) != 21 {
		t.Fatalf("AnalyzerNames() len=%d, want 21 (%v)", len(names), names)
	}

	rep, err := runner.Run(context.Background(), "prod")
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	byName := map[string]engine.AnalyzerSummary{}
	for _, a := range rep.Analyzers {
		byName[a.Name] = a
	}
	for _, accelName := range []string{
		"accel_hardware_health",
		"accel_utilization_waste",
		"accel_scheduling_queue",
		"ai_workload_runtime",
	} {
		sum, ok := byName[accelName]
		if !ok {
			t.Fatalf("missing analyzer summary %q", accelName)
		}
		if sum.Status != engine.AnalyzerSkippedAPI {
			t.Errorf("CPU-only %s status=%q, want %q (reason=%q)", accelName, sum.Status, engine.AnalyzerSkippedAPI, sum.Reason)
		}
	}
	if rep.Score != 100 {
		t.Errorf("CPU-only healthy cluster score=%d, want 100", rep.Score)
	}
}

func TestHealthRunnerSingleTierBScrape(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	reader := &accelTestReader{
		healthFakeReader: &healthFakeReader{
			docs: map[engine.GVR][]engine.ResourceDoc{
				engine.GVRNodes: {
					{
						Kind: "Node",
						Ref:  engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "gpu-1"},
						Raw: map[string]any{
							"status": map[string]any{
								"capacity":    map[string]any{"nvidia.com/gpu": "8"},
								"allocatable": map[string]any{"nvidia.com/gpu": "8"},
								"conditions":  []any{map[string]any{"type": "Ready", "status": "True"}},
							},
						},
					},
				},
				engine.GVRPods: {
					{
						Kind:      "Pod",
						Ref:       engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "ml", Name: "train-0"},
						CreatedAt: now.Add(-30 * time.Minute),
						Raw: map[string]any{
							"spec": map[string]any{
								"nodeName": "gpu-1",
								"containers": []any{map[string]any{
									"name":      "trainer",
									"resources": map[string]any{"requests": map[string]any{"nvidia.com/gpu": "8"}},
								}},
							},
							"status": map[string]any{"phase": "Running"},
						},
					},
				},
			},
		},
		sig: &engine.AcceleratorSignals{
			Detected:  true,
			Timestamp: now,
			Namespace: "ml",
			Source:    "dcgm-proxy",
			Summary: engine.AcceleratorFleetSummary{
				TotalCapacity:        8,
				TotalAllocatable:     8,
				TotalRequested:       8,
				UtilizationAvailable: true,
				AvgComputeUtilPct:    82,
				AvgMemoryUtilPct:     75,
			},
			Nodes: []engine.AcceleratorNodeSummary{
				{Name: "gpu-1", Kind: engine.AccelNVIDIAGPU, Capacity: 8, Allocatable: 8, Requested: 8, Ready: true, UtilizationAvailable: true, ComputeUtilPct: 82},
			},
			Devices: []engine.AcceleratorDeviceTelemetry{
				{Node: "gpu-1", Namespace: "ml", Pod: "train-0", Kind: engine.AccelNVIDIAGPU, DeviceID: "0", ComputeUtilPct: 82, Source: "dcgm-proxy"},
			},
		},
	}

	if _, err := health.NewRunner(reader, "gke-ai").Run(context.Background(), "ml"); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if got := reader.sigCalls.Load(); got != 1 {
		t.Fatalf("CO-2 violation: AcceleratorSignals invoked %d times during Run, want 1", got)
	}

	reader.sigCalls.Store(0)
	if _, err := health.NewRunner(reader, "gke-ai").RunRuntime(context.Background(), "ml"); err != nil {
		t.Fatalf("RunRuntime failed: %v", err)
	}
	if got := reader.sigCalls.Load(); got != 1 {
		t.Fatalf("CO-2 violation: AcceleratorSignals invoked %d times during RunRuntime, want 1", got)
	}
}

func TestAccelHardwareHealthTPUSlicesDynamicSlicingAndTierBFaults(t *testing.T) {
	t.Parallel()

	transTime := time.Date(2026, 12, 9, 10, 15, 0, 0, time.UTC)
	reader := &accelTestReader{
		healthFakeReader: &healthFakeReader{
			docs: map[engine.GVR][]engine.ResourceDoc{
				engine.GVRNodes: {
					{
						Kind: "Node",
						Ref:  engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "tpu-host-0"},
						Labels: map[string]string{
							"cloud.google.com/gke-tpu-accelerator":         "tpu-v6e-slice",
							"cloud.google.com/gke-tpu-topology":            "4x4",
							"cloud.google.com/gke-tpu-slice":               "slice-train-01",
							"cloud.google.com/gke-tpu-partition-2x2-id":    "p0",
							"cloud.google.com/gke-tpu-partition-2x2-state": "DEGRADED",
						},
						Raw: map[string]any{
							"status": map[string]any{
								"capacity":    map[string]any{"google.com/tpu": "4"},
								"allocatable": map[string]any{"google.com/tpu": "4"},
								"conditions": []any{
									map[string]any{"type": "Ready", "status": "True", "lastTransitionTime": transTime.Format(time.RFC3339)},
								},
							},
						},
					},
					{
						Kind: "Node",
						Ref:  engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "tpu-host-3"},
						Labels: map[string]string{
							"cloud.google.com/gke-tpu-accelerator": "tpu-v6e-slice",
							"cloud.google.com/gke-tpu-topology":    "4x4",
							"cloud.google.com/gke-tpu-slice":       "slice-train-01",
						},
						Raw: map[string]any{
							"status": map[string]any{
								"capacity":    map[string]any{"google.com/tpu": "4"},
								"allocatable": map[string]any{"google.com/tpu": "4"},
								"conditions": []any{
									map[string]any{"type": "Ready", "status": "False", "lastTransitionTime": transTime.Format(time.RFC3339)},
									map[string]any{"type": "TPUUnhealthy", "status": "True", "lastTransitionTime": transTime.Format(time.RFC3339)},
									map[string]any{"type": "TerminationNotice", "status": "True", "lastTransitionTime": transTime.Format(time.RFC3339)},
								},
							},
						},
					},
					{
						Kind: "Node",
						Ref:  engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "tpu-future-0"},
						Labels: map[string]string{
							"cloud.google.com/gke-tpu-accelerator": "tpu-9x-slice",
							"cloud.google.com/gke-tpu-topology":    "custom-mesh",
							"cloud.google.com/gke-tpu-slice":       "slice-future",
						},
						Raw: map[string]any{
							"status": map[string]any{
								"capacity":    map[string]any{"google.com/tpu": "8"},
								"allocatable": map[string]any{"google.com/tpu": "8"},
								"conditions":  []any{map[string]any{"type": "Ready", "status": "True"}},
							},
						},
					},
				},
			},
		},
		sig: &engine.AcceleratorSignals{
			Detected:  true,
			Timestamp: transTime,
			Source:    "dcgm-proxy",
			Summary:   engine.AcceleratorFleetSummary{UtilizationAvailable: true},
			Devices: []engine.AcceleratorDeviceTelemetry{
				{
					Node:            "gpu-h100-1",
					Kind:            engine.AccelNVIDIAGPU,
					DeviceID:        "0",
					XIDError:        79,
					ECCDBECount:     2,
					RowRemapFailure: true,
					NVLinkCRCErrors: 4,
					ThrottleReasons: []string{"HW_THERMAL_SLOWDOWN"},
					Source:          "dcgm-proxy",
				},
			},
		},
	}

	rep, err := health.NewRunner(reader, "gke-tpu").RunAnalyzers(context.Background(), "ml", "accel_hardware_health")
	if err != nil {
		t.Fatalf("RunAnalyzers failed: %v", err)
	}
	hasTitle := func(substr string) bool {
		for _, f := range rep.Findings {
			if strings.Contains(strings.ToLower(f.Title+" "+f.Message), strings.ToLower(substr)) {
				return true
			}
		}
		return false
	}
	for _, want := range []string{"tpuunhealthy", "slice-train-01", "degraded", "xid", "ecc", "row remap", "nvlink", "thermal"} {
		if !hasTitle(want) {
			t.Errorf("expected accel_hardware_health finding mentioning %q, got findings=%+v", want, rep.Findings)
		}
	}
	if hasTitle("slice-future") {
		t.Errorf("unknown TPU topology slice-future must NOT emit false incomplete finding: %+v", rep.Findings)
	}
	for _, f := range rep.Findings {
		if f.ObservedAt == nil || f.ObservedAt.IsZero() {
			t.Errorf("finding %q missing ObservedAt timestamp", f.ID)
		}
	}
}

func TestAccelUtilizationSchedulingRuntimeAndCorrelate(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	oldPending := now.Add(-15 * time.Minute)

	// Build 6 failing GPU/TPU pods to prove bounded <= 4 PodLogs cap AND pre-regex secret scrubbing.
	pods := []engine.ResourceDoc{
		{
			Kind:      "Pod",
			Ref:       engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "ml", Name: "gang-run-0"},
			Labels:    map[string]string{"jobset.sigs.k8s.io/jobset-name": "llama-pretrain"},
			OwnerRefs: []engine.OwnerRef{{Kind: "Job", Name: "llama-job", Controller: true}},
			CreatedAt: oldPending,
			Raw: map[string]any{
				"spec": map[string]any{
					"nodeName": "gpu-1",
					"containers": []any{map[string]any{
						"name":      "train",
						"resources": map[string]any{"requests": map[string]any{"nvidia.com/gpu": "8"}},
					}},
				},
				"status": map[string]any{"phase": "Running"},
			},
		},
		{
			Kind:      "Pod",
			Ref:       engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "ml", Name: "gang-pend-1"},
			Labels:    map[string]string{"jobset.sigs.k8s.io/jobset-name": "llama-pretrain"},
			OwnerRefs: []engine.OwnerRef{{Kind: "Job", Name: "llama-job", Controller: true}},
			CreatedAt: oldPending,
			Raw: map[string]any{
				"spec": map[string]any{
					"containers": []any{map[string]any{
						"name":      "train",
						"resources": map[string]any{"requests": map[string]any{"nvidia.com/gpu": "8"}},
					}},
				},
				"status": map[string]any{
					"phase": "Pending",
					"conditions": []any{map[string]any{
						"type": "PodScheduled", "status": "False", "reason": "Unschedulable",
						"message":            "0/2 nodes available: Insufficient nvidia.com/gpu",
						"lastTransitionTime": oldPending.Format(time.RFC3339),
					}},
				},
			},
		},
	}

	podLogs := map[string]string{}
	for i := 0; i < 6; i++ {
		name := fmt.Sprintf("fail-ai-%d", i)
		resKey := "nvidia.com/gpu"
		exitCode := int64(1)
		logLine := "torch.cuda.OutOfMemoryError: CUDA out of memory token=sk-live-secret1234567890 https://admin:supersecret@ckpt.internal/run\nNCCL WARN Watchdog caught collective operation timeout" //nolint:gosec // redaction fixture with fake secrets
		if i == 1 {
			resKey = "google.com/tpu"
			exitCode = 134
			logLine = "XlaRuntimeError: RESOURCE_EXHAUSTED: Out of memory in HBM\nfailed to acquire /tmp/libtpu_lockfile\nMegascale ICI collective timeout\nOrbax checkpoint save stalled"
		}
		pods = append(pods, engine.ResourceDoc{
			Kind:      "Pod",
			Ref:       engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "ml", Name: name},
			Labels:    map[string]string{"jobset.sigs.k8s.io/jobset-name": "llama-pretrain"},
			OwnerRefs: []engine.OwnerRef{{Kind: "Job", Name: "llama-job", Controller: true}},
			CreatedAt: oldPending,
			Raw: map[string]any{
				"spec": map[string]any{
					"containers": []any{map[string]any{
						"name":      "worker",
						"resources": map[string]any{"requests": map[string]any{resKey: "1"}},
					}},
				},
				"status": map[string]any{
					"phase": "Running",
					"containerStatuses": []any{map[string]any{
						"name":         "worker",
						"restartCount": int64(3),
						"lastState": map[string]any{
							"terminated": map[string]any{
								"exitCode":   exitCode,
								"reason":     "Error",
								"finishedAt": now.Add(-2 * time.Minute).Format(time.RFC3339),
							},
						},
					}},
				},
			},
		})
		podLogs["ml/"+name] = logLine
	}

	reader := &accelTestReader{
		caps: engine.ServerCapabilities{
			DRA:                 true,
			Kueue:               true,
			JobSet:              true,
			ProvisioningRequest: true,
			InferenceExtension:  true,
		},
		podLogs: podLogs,
		healthFakeReader: &healthFakeReader{
			docs: map[engine.GVR][]engine.ResourceDoc{
				engine.GVRJobSets: {
					{Kind: "JobSet", Ref: engine.ResourceRef{Group: "jobset.x-k8s.io", Version: "v1alpha2", Resource: "jobsets", Namespace: "ml", Name: "llama-pretrain"}},
				},
				engine.GVRJobs: {
					{
						Kind:      "Job",
						Ref:       engine.ResourceRef{Group: "batch", Version: "v1", Resource: "jobs", Namespace: "ml", Name: "llama-job"},
						OwnerRefs: []engine.OwnerRef{{Kind: "JobSet", Name: "llama-pretrain", Controller: true}},
					},
				},
				engine.GVRPods: pods,
				engine.GVRResourceClaims: {
					{
						Kind:      "ResourceClaim",
						Ref:       engine.ResourceRef{Group: "resource.k8s.io", Version: "v1", Resource: "resourceclaims", Namespace: "ml", Name: "claim-h100"},
						CreatedAt: oldPending,
						Raw: map[string]any{
							"spec": map[string]any{
								"devices": map[string]any{
									"requests": []any{map[string]any{"name": "gpu", "exact": map[string]any{"deviceClassName": "gpu-missing"}}},
								},
							},
						},
					},
				},
				engine.GVRDeviceClasses: {},
				engine.GVRClusterQueues: {
					{
						Kind: "ClusterQueue",
						Ref:  engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "clusterqueues", Name: "cq-gpu"},
						Raw:  map[string]any{"status": map[string]any{"conditions": []any{map[string]any{"type": "Active", "status": "False"}}}},
					},
				},
				engine.GVRKueueWorkloads: {
					{
						Kind:      "Workload",
						Ref:       engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "workloads", Namespace: "ml", Name: "wl-tpu-1"},
						CreatedAt: oldPending,
						Raw: map[string]any{
							"status": map[string]any{
								"conditions": []any{map[string]any{"type": "Admitted", "status": "False", "lastTransitionTime": oldPending.Format(time.RFC3339)}},
							},
						},
					},
				},
				engine.GVRProvisioningRequests: {
					{
						Kind:      "ProvisioningRequest",
						Ref:       engine.ResourceRef{Group: "autoscaling.x-k8s.io", Version: "v1beta1", Resource: "provisioningrequests", Namespace: "ml", Name: "prov-tpu-1"},
						CreatedAt: oldPending,
						Raw: map[string]any{
							"status": map[string]any{
								"conditions": []any{map[string]any{"type": "Failed", "status": "True", "reason": "OutOfStock", "lastTransitionTime": oldPending.Format(time.RFC3339)}},
							},
						},
					},
				},
				engine.GVRInferencePools: {
					{
						Kind:      "InferencePool",
						Ref:       engine.ResourceRef{Group: "inference.networking.k8s.io", Version: "v1", Resource: "inferencepools", Namespace: "ml", Name: "vllm-pool"},
						CreatedAt: oldPending,
						Raw: map[string]any{
							"spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "vllm"}}},
						},
					},
				},
			},
			missingGVRs: map[engine.GVR]bool{
				engine.GVRClusterQueuesV1Beta2:   true,
				engine.GVRKueueWorkloadsV1Beta2:  true,
				engine.GVRProvisioningRequestsV1: true,
			},
		},
		// Tier-C UtilizationAvailable=false -> NO stranded-utilization false warnings, but Inference KV-cache >= 90% still fires!
		sig: &engine.AcceleratorSignals{
			Detected:  true,
			Timestamp: now,
			Namespace: "ml",
			Summary:   engine.AcceleratorFleetSummary{UtilizationAvailable: false},
			Devices: []engine.AcceleratorDeviceTelemetry{
				{Node: "gpu-1", Namespace: "ml", Pod: "gang-run-0", Kind: engine.AccelNVIDIAGPU, ComputeUtilPct: 0},
			},
			Inference: []engine.InferenceServingMetrics{
				{Namespace: "ml", Pod: "vllm-0", Runtime: "vllm", Available: true, KVCacheUsagePct: 94.0, RequestsWaiting: 35, PreemptionsTotal: 12},
			},
		},
	}
	reader.forbidNodes = true // Also proves graceful 403 nodes degradation!

	rep, err := health.NewRunner(reader, "gke-ml").RunAnalyzers(
		context.Background(), "ml",
		"accel_utilization_waste", "accel_scheduling_queue", "ai_workload_runtime",
	)
	if err != nil {
		t.Fatalf("RunAnalyzers failed: %v", err)
	}

	// 1. Bounded <= 4 failing accelerator pods log read cap.
	if got := reader.logCalls.Load(); got > 4 {
		t.Fatalf("ai_workload_runtime read logs from %d pods, want <= 4", got)
	}

	// 2. Zero raw secret or URL credential leakage in any finding.
	for _, f := range rep.Findings {
		blob := f.Title + " " + f.Message + " " + f.Evidence
		if strings.Contains(blob, "sk-live-secret1234567890") || strings.Contains(blob, "supersecret") {
			t.Fatalf("secret leaked in finding %s: %q", f.ID, blob)
		}
		if f.Analyzer == "accel_utilization_waste" && strings.Contains(strings.ToLower(f.Title), "stranded") {
			t.Fatalf("Tier-C (UtilizationAvailable=false) must NEVER emit stranded-utilization warning: %+v", f)
		}
	}

	hasFinding := func(analyzer, substr string) bool {
		for _, f := range rep.Findings {
			if f.Analyzer == analyzer && strings.Contains(strings.ToLower(f.Title+" "+f.Message), strings.ToLower(substr)) {
				return true
			}
		}
		return false
	}
	if !hasFinding("accel_utilization_waste", "gang-lock") {
		t.Errorf("expected gang-lock waste finding: %+v", rep.Findings)
	}
	for _, want := range []string{"insufficient", "gpu-missing", "wl-tpu-1", "prov-tpu-1", "cq-gpu"} {
		if !hasFinding("accel_scheduling_queue", want) {
			t.Errorf("expected accel_scheduling_queue finding for %q: %+v", want, rep.Findings)
		}
	}
	for _, want := range []string{"cuda/hip oom", "nccl", "xla", "libtpu", "ici", "orbax", "vllm-pool", "kv-cache"} {
		if !hasFinding("ai_workload_runtime", want) {
			t.Errorf("expected ai_workload_runtime finding for %q: %+v", want, rep.Findings)
		}
	}

	// 3. Correlate collapses sibling Pod findings under owning JobSet "llama-pretrain".
	foundJobSetRoot := false
	for _, inc := range rep.Incidents {
		if inc.RootCause.Resource == "jobsets" && inc.RootCause.Name == "llama-pretrain" && len(inc.Findings) >= 2 {
			foundJobSetRoot = true
			break
		}
	}
	if !foundJobSetRoot {
		t.Errorf("expected Correlate to collapse sibling Pod findings under JobSet llama-pretrain, got incidents=%+v", rep.Incidents)
	}
}

func TestAccelTierBStrandedUtilizationAndLWSCorrelate(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	old := now.Add(-30 * time.Minute)
	reader := &accelTestReader{
		caps: engine.ServerCapabilities{LeaderWorkerSet: true},
		healthFakeReader: &healthFakeReader{
			docs: map[engine.GVR][]engine.ResourceDoc{
				engine.GVRLeaderWorkerSets: {
					{Kind: "LeaderWorkerSet", Ref: engine.ResourceRef{Group: "leaderworkerset.x-k8s.io", Version: "v1", Resource: "leaderworkersets", Namespace: "serve", Name: "deepseek-lws"}},
				},
				engine.GVRPods: {
					{
						Kind:      "Pod",
						Ref:       engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "serve", Name: "deepseek-0"},
						Labels:    map[string]string{"leaderworkerset.sigs.k8s.io/name": "deepseek-lws"},
						OwnerRefs: []engine.OwnerRef{{Kind: "LeaderWorkerSet", Name: "deepseek-lws", Controller: true}},
						CreatedAt: old,
						Raw: map[string]any{
							"spec": map[string]any{
								"containers": []any{map[string]any{
									"name":      "vllm",
									"resources": map[string]any{"requests": map[string]any{"nvidia.com/gpu": "4"}},
								}},
							},
							"status": map[string]any{"phase": "Running"},
						},
					},
				},
			},
		},
		sig: &engine.AcceleratorSignals{
			Detected:  true,
			Timestamp: now,
			Namespace: "serve",
			Source:    "dcgm-proxy",
			Summary:   engine.AcceleratorFleetSummary{TotalAllocatable: 4, TotalRequested: 4, UtilizationAvailable: true},
			Devices: []engine.AcceleratorDeviceTelemetry{
				{Node: "gpu-0", Namespace: "serve", Pod: "deepseek-0", Kind: engine.AccelNVIDIAGPU, DeviceID: "0", ComputeUtilPct: 1.2, Source: "dcgm-proxy"},
			},
		},
	}

	rep, err := health.NewRunner(reader, "gke-serve").RunAnalyzers(context.Background(), "serve", "accel_utilization_waste")
	if err != nil {
		t.Fatalf("RunAnalyzers failed: %v", err)
	}
	foundStranded := false
	for _, f := range rep.Findings {
		if strings.Contains(strings.ToLower(f.Title), "stranded") && f.Category == engine.FindingCategoryPosture && f.Severity == engine.SeverityWarning {
			foundStranded = true
		}
	}
	if !foundStranded {
		t.Fatalf("expected Tier-B stranded posture warning, got findings=%+v", rep.Findings)
	}
}

type gvrRecordingAccelReader struct {
	*accelTestReader
	listed []engine.GVR
}

func (r *gvrRecordingAccelReader) PreferredGVR(_ context.Context, candidates ...engine.GVR) (engine.GVR, bool, error) {
	for _, c := range candidates {
		if _, ok := r.docs[c]; ok {
			return c, true, nil
		}
	}
	return engine.GVR{}, false, nil
}

func (r *gvrRecordingAccelReader) List(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	r.listed = append(r.listed, gvr)
	return r.accelTestReader.List(ctx, gvr, opts)
}

func TestAccelSchedulingQueuePrefersNonDeprecatedGVRs(t *testing.T) {
	t.Parallel()

	provV1 := engine.GVR{Group: "autoscaling.x-k8s.io", Version: "v1", Resource: "provisioningrequests"}
	reader := &gvrRecordingAccelReader{
		accelTestReader: &accelTestReader{
			caps: engine.ServerCapabilities{Kueue: true, ProvisioningRequest: true},
			healthFakeReader: &healthFakeReader{
				docs: map[engine.GVR][]engine.ResourceDoc{
					engine.GVRNodes:                 {},
					engine.GVRPods:                  {},
					engine.GVRClusterQueues:         {{Kind: "ClusterQueue", Ref: engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "clusterqueues", Name: "cq-legacy"}}},
					engine.GVRClusterQueuesV1Beta2:  {{Kind: "ClusterQueue", Ref: engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta2", Resource: "clusterqueues", Name: "cq-v1beta2"}}},
					engine.GVRKueueWorkloads:        {{Kind: "Workload", Ref: engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "workloads", Namespace: "ml", Name: "wl-legacy"}}},
					engine.GVRKueueWorkloadsV1Beta2: {{Kind: "Workload", Ref: engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta2", Resource: "workloads", Namespace: "ml", Name: "wl-v1beta2"}}},
					engine.GVRProvisioningRequests:  {{Kind: "ProvisioningRequest", Ref: engine.ResourceRef{Group: "autoscaling.x-k8s.io", Version: "v1beta1", Resource: "provisioningrequests", Namespace: "ml", Name: "pr-legacy"}}},
					provV1:                          {{Kind: "ProvisioningRequest", Ref: engine.ResourceRef{Group: "autoscaling.x-k8s.io", Version: "v1", Resource: "provisioningrequests", Namespace: "ml", Name: "pr-v1"}}},
				},
			},
		},
	}

	if _, err := health.NewRunner(reader, "gke-ai").RunAnalyzers(context.Background(), "ml", "accel_scheduling_queue"); err != nil {
		t.Fatalf("RunAnalyzers failed: %v", err)
	}

	for _, gvr := range reader.listed {
		if gvr == engine.GVRClusterQueues || gvr == engine.GVRKueueWorkloads || gvr == engine.GVRProvisioningRequests {
			t.Errorf("accel_scheduling_queue listed deprecated GVR %s when newer API version was available", gvr)
		}
	}
	wantListed := map[engine.GVR]bool{
		engine.GVRClusterQueuesV1Beta2:  false,
		engine.GVRKueueWorkloadsV1Beta2: false,
		provV1:                          false,
	}
	for _, gvr := range reader.listed {
		if _, ok := wantListed[gvr]; ok {
			wantListed[gvr] = true
		}
	}
	for gvr, seen := range wantListed {
		if !seen {
			t.Errorf("expected accel_scheduling_queue to list non-deprecated %s, listed=%v", gvr, reader.listed)
		}
	}
}
