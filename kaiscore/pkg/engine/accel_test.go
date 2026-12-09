package engine_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

func TestAcceleratorKindAndViewSubModes(t *testing.T) {
	t.Parallel()

	for _, k := range []engine.AcceleratorKind{
		engine.AccelNVIDIAGPU,
		engine.AccelNVIDIAMIG,
		engine.AccelGoogleTPU,
		engine.AccelAMDGPU,
		engine.AccelGaudi,
	} {
		if !k.Valid() {
			t.Errorf("AcceleratorKind(%q).Valid() = false, want true", k)
		}
	}
	for _, bad := range []engine.AcceleratorKind{"", "cpu", "NVIDIA-GPU", "tpu"} {
		if bad.Valid() {
			t.Errorf("AcceleratorKind(%q).Valid() = true, want false", bad)
		}
	}

	for _, sm := range []engine.ViewSubMode{
		engine.ViewSubModeDashAccel,
		engine.ViewSubModeAccelList,
		engine.ViewSubModeGPUList,
		engine.ViewSubModeTPUList,
	} {
		if !sm.Valid() {
			t.Errorf("ViewSubMode(%q).Valid() = false, want true", sm)
		}
	}
	if !engine.ViewSubModeDashAccel.IsLiveDash() {
		t.Errorf("ViewSubModeDashAccel.IsLiveDash() = false, want true")
	}
	for _, nonDash := range []engine.ViewSubMode{
		engine.ViewSubModeAccelList,
		engine.ViewSubModeGPUList,
		engine.ViewSubModeTPUList,
	} {
		if nonDash.IsLiveDash() {
			t.Errorf("ViewSubMode(%q).IsLiveDash() = true, want false", nonDash)
		}
	}
}

func TestServerCapabilitiesAndPerfReportAccelJSON(t *testing.T) {
	t.Parallel()

	caps := engine.ServerCapabilities{
		ServerVersion:       "v1.33.0-gke.100",
		Major:               1,
		Minor:               33,
		NVIDIAGPU:           true,
		GoogleTPU:           true,
		AMDGPU:              true,
		DCGMExporter:        true,
		DRA:                 true,
		Kueue:               true,
		JobSet:              true,
		LeaderWorkerSet:     true,
		ProvisioningRequest: true,
		InferenceExtension:  true,
	}
	raw, err := json.Marshal(caps)
	if err != nil {
		t.Fatalf("Marshal ServerCapabilities: %v", err)
	}
	var got engine.ServerCapabilities
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("Unmarshal ServerCapabilities: %v", err)
	}
	if got != caps {
		t.Fatalf("round-trip ServerCapabilities mismatch: got=%+v want=%+v", got, caps)
	}

	perf := engine.AppPerformanceReport{
		Target: engine.ResourceRef{Namespace: "serve", Resource: "deployments", Name: "vllm"},
		AcceleratorSignals: &engine.AcceleratorSignals{
			Detected: true,
			Source:   "dcgm-proxy",
		},
		AILogSignals: []engine.AILogSignal{
			{Category: "cuda_oom", Severity: engine.SeverityCritical, Count: 2, ExitCode: 1},
		},
	}
	pRaw, err := json.Marshal(perf)
	if err != nil {
		t.Fatalf("Marshal AppPerformanceReport: %v", err)
	}
	var pGot engine.AppPerformanceReport
	if err := json.Unmarshal(pRaw, &pGot); err != nil {
		t.Fatalf("Unmarshal AppPerformanceReport: %v", err)
	}
	if pGot.AcceleratorSignals == nil || !pGot.AcceleratorSignals.Detected || len(pGot.AILogSignals) != 1 {
		t.Fatalf("AppPerformanceReport accel fields lost in JSON round-trip: %+v", pGot)
	}
}

type stubAccelProviderReader struct {
	stubBaseReader
	calls atomic.Int64
	gate  chan struct{}
}

func (s *stubAccelProviderReader) AcceleratorSignals(ctx context.Context, q engine.AcceleratorSignalsQuery) (*engine.AcceleratorSignals, error) {
	s.calls.Add(1)
	if s.gate != nil {
		select {
		case <-s.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &engine.AcceleratorSignals{
		Detected:  true,
		Namespace: q.Namespace,
		Source:    "dcgm-proxy",
		Summary: engine.AcceleratorFleetSummary{
			TotalCapacity:    8,
			TotalAllocatable: 8,
			TotalRequested:   6,
			ByKind: map[engine.AcceleratorKind]engine.AcceleratorKindTotals{
				engine.AccelNVIDIAGPU: {Capacity: 8, Allocatable: 8, Requested: 6, Models: []string{"H100"}},
			},
		},
		Nodes: []engine.AcceleratorNodeSummary{
			{
				Name:        "gpu-1",
				Kind:        engine.AccelNVIDIAGPU,
				MIGProfiles: map[string]int64{"3g.40gb": 2},
				DynamicPartitions: []engine.TPUDynamicPartition{
					{Shape: "2x2", PartitionID: "p0", State: "HEALTHY", Nodes: []string{"gpu-1"}},
				},
			},
		},
		TPUSlices: []engine.TPUSliceSummary{
			{Slice: "s1", DynamicPartitions: []engine.TPUDynamicPartition{{Shape: "2x2", State: "HEALTHY", Nodes: []string{"tpu-1"}}}},
		},
		Devices: []engine.AcceleratorDeviceTelemetry{
			{Node: "gpu-1", Kind: engine.AccelNVIDIAGPU, ThrottleReasons: []string{"HW_THERMAL_SLOWDOWN"}},
		},
		Inference:       []engine.InferenceServingMetrics{{Namespace: "serve", Pod: "vllm-0", Runtime: "vllm", Available: true}},
		AILogSignals:    []engine.AILogSignal{{Category: "cuda_oom", Severity: engine.SeverityCritical, Count: 1}},
		DegradedSources: []string{"rocm unavailable"},
	}, nil
}

func TestSnapshotCacheAcceleratorTelemetrySingleflight(t *testing.T) {
	t.Parallel()

	// 1. Plain stub does NOT satisfy AcceleratorTelemetryProvider (even when wrapped).
	plain := &stubBaseReader{}
	wrappedPlain := engine.NewSnapshotCacheReader(plain)
	if _, ok := any(wrappedPlain).(engine.AcceleratorTelemetryProvider); ok {
		t.Fatal("SnapshotCacheReader must not implement AcceleratorTelemetryProvider directly")
	}
	if _, ok := engine.AsAcceleratorTelemetryProvider(wrappedPlain); ok {
		t.Fatal("AsAcceleratorTelemetryProvider(plain) = true, want false")
	}

	// 2. Concurrent callers coalesce into 1 underlying AcceleratorSignals scrape and get race-safe deep copies.
	gate := make(chan struct{})
	base := &stubAccelProviderReader{gate: gate}
	sc := engine.NewSnapshotCacheReader(base)
	prov, ok := engine.AsAcceleratorTelemetryProvider(sc)
	if !ok {
		t.Fatal("AsAcceleratorTelemetryProvider(accelBase) = false, want true")
	}

	const workers = 6
	results := make([]*engine.AcceleratorSignals, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	q := engine.AcceleratorSignalsQuery{Namespace: "ml", IncludeTierB: true, NodeNames: []string{"n2", "n1"}}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			qi := q
			if idx%2 == 1 {
				qi.NodeNames = []string{"n1", "n2"} // order-insensitive key
			}
			results[idx], errs[idx] = prov.AcceleratorSignals(context.Background(), qi)
		}(i)
	}
	time.Sleep(15 * time.Millisecond)
	close(gate)
	wg.Wait()

	if got := base.calls.Load(); got != 1 {
		t.Fatalf("underlying AcceleratorSignals called %d times, want 1", got)
	}
	for i := 0; i < workers; i++ {
		if errs[i] != nil || results[i] == nil {
			t.Fatalf("worker[%d] err=%v res=%v", i, errs[i], results[i])
		}
	}
	// Mutate copy 0 deeply and ensure copy 1 + future reads remain untouched (defensive clone / -race safety).
	results[0].DegradedSources[0] = "MUTATED"
	results[0].Nodes[0].MIGProfiles["3g.40gb"] = 999
	results[0].Devices[0].ThrottleReasons[0] = "MUTATED"
	results[0].Summary.ByKind[engine.AccelNVIDIAGPU] = engine.AcceleratorKindTotals{Capacity: 999}

	again, err := prov.AcceleratorSignals(context.Background(), q)
	if err != nil {
		t.Fatalf("second cached read: %v", err)
	}
	if again.DegradedSources[0] != "rocm unavailable" ||
		again.Nodes[0].MIGProfiles["3g.40gb"] != 2 ||
		again.Devices[0].ThrottleReasons[0] != "HW_THERMAL_SLOWDOWN" ||
		again.Summary.ByKind[engine.AccelNVIDIAGPU].Capacity != 8 {
		t.Fatalf("cache was mutated by caller copy: %+v", again)
	}

	// Tier-A vs Tier-B query keys stay distinct.
	qTierA := q
	qTierA.IncludeTierB = false
	if _, err := prov.AcceleratorSignals(context.Background(), qTierA); err != nil {
		t.Fatalf("Tier-A query failed: %v", err)
	}
	if got := base.calls.Load(); got != 2 {
		t.Fatalf("expected distinct cache key for IncludeTierB=false (calls=%d, want 2)", got)
	}
}

func TestTPUTopologyAndDynamicSlicingHelpers(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		accel       string
		topology    string
		machineType string
		obsCap      int64
		wantHosts   int
	}{
		{"v4_2x2x1_single", "tpu-v4-podslice", "2x2x1", "ct4p-hightpu-4t", 4, 1},
		{"v4_2x2x4_multi", "tpu-v4-podslice", "2x2x4", "ct4p-hightpu-4t", 4, 4},
		{"v5e_1x1_single", "tpu-v5-lite-podslice", "1x1", "ct5lp-hightpu-1t", 1, 1},
		{"v5e_2x4_single_8chip", "tpu-v5-lite-podslice", "2x4", "ct5lp-hightpu-8t", 8, 1},
		{"v5e_4x4_4chip_hosts", "tpu-v5-lite-podslice", "4x4", "ct5lp-hightpu-4t", 4, 4},
		{"v5e_4x4_8chip_hosts", "tpu-v5-lite-podslice", "4x4", "ct5lp-hightpu-8t", 8, 2},
		{"v5p_2x2x4_multi", "tpu-v5p-slice", "2x2x4", "ct5p-hightpu-4t", 4, 4},
		{"v6e_4x4_4chip", "tpu-v6e-slice", "4x4", "ct6e-standard-4t", 4, 4},
		{"v6e_4x4_8chip_cap_override", "tpu-v6e-slice", "4x4", "", 8, 2},
		{"v6e_4x4_8t_sku_no_cap", "tpu-v6e-slice", "4x4", "ct6e-standard-8t", 0, 2},
		{"7x_2x2x4_4chip", "tpu7x", "2x2x4", "", 4, 4},
		{"unknown_future_cap_known", "tpu-9x-slice", "2x4", "", 4, 2},
		{"unknown_future_unparseable", "tpu-9x-slice", "custom-mesh", "", 4, 0},
		{"empty_topology", "tpu-v6e-slice", "", "", 4, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := engine.ResolveTPUExpectedHosts(tc.accel, tc.topology, tc.machineType, tc.obsCap)
			if got != tc.wantHosts {
				t.Errorf("ResolveTPUExpectedHosts(%q, %q, %q, %d) = %d, want %d",
					tc.accel, tc.topology, tc.machineType, tc.obsCap, got, tc.wantHosts)
			}
		})
	}

	parts := engine.ParseTPUDynamicPartitions("tpu-v6e-0", map[string]string{
		"cloud.google.com/gke-tpu-partition-2x2-id":    "part-0",
		"cloud.google.com/gke-tpu-partition-2x2-state": "HEALTHY",
		"cloud.google.com/gke-tpu-partition-2x4-id":    "part-1",
		"cloud.google.com/gke-tpu-partition-2x4-state": "DEGRADED",
	})
	if len(parts) != 2 {
		t.Fatalf("ParseTPUDynamicPartitions len=%d, want 2 (%+v)", len(parts), parts)
	}
	if parts[0].Shape != "2x2" || parts[0].State != "HEALTHY" || parts[1].Shape != "2x4" || parts[1].State != "DEGRADED" {
		t.Fatalf("unexpected partitions: %+v", parts)
	}

	// BuildTPUSliceSummaries: healthy 4-host v5p slice, incomplete/preempting v6e slice, unknown-shape future slice.
	nodes := []engine.AcceleratorNodeSummary{
		{Name: "v5p-0", Kind: engine.AccelGoogleTPU, Model: "tpu-v5p-slice", TPUSlice: "slice-alpha", TPUTopology: "2x2x4", Capacity: 4, Ready: true},
		{Name: "v5p-1", Kind: engine.AccelGoogleTPU, Model: "tpu-v5p-slice", TPUSlice: "slice-alpha", TPUTopology: "2x2x4", Capacity: 4, Ready: true},
		{Name: "v5p-2", Kind: engine.AccelGoogleTPU, Model: "tpu-v5p-slice", TPUSlice: "slice-alpha", TPUTopology: "2x2x4", Capacity: 4, Ready: true},
		{Name: "v5p-3", Kind: engine.AccelGoogleTPU, Model: "tpu-v5p-slice", TPUSlice: "slice-alpha", TPUTopology: "2x2x4", Capacity: 4, Ready: true},

		{Name: "v6e-0", Kind: engine.AccelGoogleTPU, Model: "tpu-v6e-slice", TPUSlice: "slice-train-01", TPUTopology: "4x4", Capacity: 4, Ready: true},
		{Name: "v6e-1", Kind: engine.AccelGoogleTPU, Model: "tpu-v6e-slice", TPUSlice: "slice-train-01", TPUTopology: "4x4", Capacity: 4, Ready: true},
		{Name: "v6e-2", Kind: engine.AccelGoogleTPU, Model: "tpu-v6e-slice", TPUSlice: "slice-train-01", TPUTopology: "4x4", Capacity: 4, Ready: true},
		{Name: "v6e-3", Kind: engine.AccelGoogleTPU, Model: "tpu-v6e-slice", TPUSlice: "slice-train-01", TPUTopology: "4x4", Capacity: 4, Ready: false, TPUUnhealthy: true, SpotPreempting: true},

		{Name: "future-0", Kind: engine.AccelGoogleTPU, Model: "tpu-9x-slice", TPUSlice: "slice-future", TPUTopology: "custom-mesh", Capacity: 8, Ready: true},
	}
	slices := engine.BuildTPUSliceSummaries(nodes)
	if len(slices) != 3 {
		t.Fatalf("BuildTPUSliceSummaries len=%d, want 3", len(slices))
	}
	byName := map[string]engine.TPUSliceSummary{}
	for _, s := range slices {
		byName[s.Slice] = s
	}
	if s := byName["slice-alpha"]; s.ExpectedHosts != 4 || s.ReadyHosts != 4 || s.TotalChips != 16 || s.Status != "HEALTHY" {
		t.Errorf("slice-alpha unexpected: %+v", s)
	}
	if s := byName["slice-train-01"]; s.ExpectedHosts != 4 || s.ReadyHosts != 3 || s.PreemptingHosts != 1 || s.UnhealthyHosts != 1 || s.Status != "PREEMPTING" {
		t.Errorf("slice-train-01 unexpected: %+v", s)
	}
	if s := byName["slice-future"]; s.ExpectedHosts != 0 || s.ReadyHosts != 1 || s.Status != "HEALTHY" {
		t.Errorf("slice-future must not emit false INCOMPLETE: %+v", s)
	}
}

func TestAICRDClusterScopeDisplayNamesAndPrebakedViews(t *testing.T) {
	t.Parallel()

	// Cluster-scoped vs namespaced GVRs.
	for _, gvr := range []engine.GVR{engine.GVRDeviceClasses, engine.GVRResourceSlices, engine.GVRClusterQueues} {
		if !engine.IsClusterScopedGVR(gvr) {
			t.Errorf("IsClusterScopedGVR(%s) = false, want true", gvr)
		}
	}
	for _, gvr := range []engine.GVR{
		engine.GVRResourceClaims,
		engine.GVRLocalQueues,
		engine.GVRKueueWorkloads,
		engine.GVRProvisioningRequests,
		engine.GVRJobSets,
		engine.GVRLeaderWorkerSets,
		engine.GVRInferencePools,
		engine.GVRInferencePoolsV1Alpha2,
		engine.GVRInferenceModelsV1Alpha2,
	} {
		if engine.IsClusterScopedGVR(gvr) {
			t.Errorf("IsClusterScopedGVR(%s) = true, want false", gvr)
		}
	}

	// ResourceDisplayName sanity.
	displayCases := map[engine.GVR]string{
		engine.GVRResourceClaims:          "ResourceClaims",
		engine.GVRResourceSlices:          "ResourceSlices",
		engine.GVRDeviceClasses:           "DeviceClasses",
		engine.GVRClusterQueues:           "ClusterQueues",
		engine.GVRLocalQueues:             "LocalQueues",
		engine.GVRKueueWorkloads:          "Workloads",
		engine.GVRProvisioningRequests:    "ProvisioningRequests",
		engine.GVRJobSets:                 "JobSets",
		engine.GVRLeaderWorkerSets:        "LeaderWorkerSets",
		engine.GVRInferencePools:          "InferencePools",
		engine.GVRInferenceModelsV1Alpha2: "InferenceModels",
	}
	for gvr, want := range displayCases {
		if got := engine.ResourceDisplayName(gvr); got != want {
			t.Errorf("ResourceDisplayName(%s) = %q, want %q", gvr, got, want)
		}
	}

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	// Verify all 11 prebaked CRD views (including v1 + v1alpha2 InferencePool) with realistic + nil/malformed Raw docs.
	viewCases := []struct {
		name     string
		gvr      engine.GVR
		doc      engine.ResourceDoc
		wantCols []string
		wantSev  engine.Severity
	}{
		{
			name: "resourceclaims_pending",
			gvr:  engine.GVRResourceClaims,
			doc: engine.ResourceDoc{
				Ref:       engine.ResourceRef{Namespace: "ml", Name: "claim-h100"},
				CreatedAt: now.Add(-5 * time.Minute),
				Raw: map[string]any{
					"spec": map[string]any{
						"devices": map[string]any{
							"requests": []any{map[string]any{"name": "gpu", "exact": map[string]any{"deviceClassName": "nvidia-h100"}}},
						},
					},
				},
			},
			wantCols: []string{"NAME", "CLASS", "STATE", "RESERVED-BY", "AGE"},
			wantSev:  engine.SeverityWarning,
		},
		{
			name: "resourceslices_empty_devices",
			gvr:  engine.GVRResourceSlices,
			doc: engine.ResourceDoc{
				Ref:       engine.ResourceRef{Name: "slice-gpu-1"},
				CreatedAt: now.Add(-2 * time.Hour),
				Raw: map[string]any{
					"spec": map[string]any{"nodeName": "gpu-1", "driver": "gpu.nvidia.com", "pool": map[string]any{"name": "gpu-1", "generation": int64(2)}},
				},
			},
			wantCols: []string{"NAME", "NODE", "DRIVER", "POOL", "DEVICES", "AGE"},
			wantSev:  engine.SeverityWarning,
		},
		{
			name: "deviceclasses",
			gvr:  engine.GVRDeviceClasses,
			doc: engine.ResourceDoc{
				Ref:       engine.ResourceRef{Name: "nvidia-h100"},
				CreatedAt: now.Add(-24 * time.Hour),
				Raw: map[string]any{
					"spec": map[string]any{"selectors": []any{map[string]any{"cel": map[string]any{"expression": "device.driver == 'gpu.nvidia.com'"}}}},
				},
			},
			wantCols: []string{"NAME", "SELECTORS", "AGE"},
			wantSev:  "",
		},
		{
			name: "clusterqueues_inactive",
			gvr:  engine.GVRClusterQueues,
			doc: engine.ResourceDoc{
				Ref:       engine.ResourceRef{Name: "cq-gpu"},
				CreatedAt: now.Add(-3 * time.Hour),
				Raw: map[string]any{
					"spec": map[string]any{
						"cohort": "ai-platform",
						"resourceGroups": []any{map[string]any{
							"flavors": []any{map[string]any{
								"name": "h100-flavor",
								"resources": []any{map[string]any{
									"name": "nvidia.com/gpu", "nominalQuota": "16",
								}},
							}},
						}},
					},
					"status": map[string]any{
						"admittedWorkloads": int64(2),
						"pendingWorkloads":  int64(3),
						"conditions":        []any{map[string]any{"type": "Active", "status": "False"}},
					},
				},
			},
			wantCols: []string{"NAME", "COHORT", "ADMITTED", "PENDING", "ACCEL-QUOTA", "ACTIVE", "AGE"},
			wantSev:  engine.SeverityCritical,
		},
		{
			name: "localqueues_pending",
			gvr:  engine.GVRLocalQueues,
			doc: engine.ResourceDoc{
				Ref:       engine.ResourceRef{Namespace: "ml", Name: "lq-train"},
				CreatedAt: now.Add(-1 * time.Hour),
				Raw: map[string]any{
					"spec":   map[string]any{"clusterQueue": "cq-gpu"},
					"status": map[string]any{"admittedWorkloads": int64(1), "pendingWorkloads": int64(2)},
				},
			},
			wantCols: []string{"NAME", "CLUSTER-QUEUE", "ADMITTED", "PENDING", "AGE"},
			wantSev:  engine.SeverityWarning,
		},
		{
			name: "workloads_evicted",
			gvr:  engine.GVRKueueWorkloads,
			doc: engine.ResourceDoc{
				Ref:       engine.ResourceRef{Namespace: "ml", Name: "wl-tpu-1"},
				CreatedAt: now.Add(-15 * time.Minute),
				Raw: map[string]any{
					"spec": map[string]any{"queueName": "lq-train", "priority": int64(100)},
					"status": map[string]any{
						"conditions": []any{
							map[string]any{"type": "Admitted", "status": "False"},
							map[string]any{"type": "Evicted", "status": "True", "reason": "Preempted"},
						},
					},
				},
			},
			wantCols: []string{"NAME", "QUEUE", "ADMITTED", "CONDITION", "WAIT", "AGE"},
			wantSev:  engine.SeverityCritical,
		},
		{
			name: "provisioningrequests_failed",
			gvr:  engine.GVRProvisioningRequests,
			doc: engine.ResourceDoc{
				Ref:       engine.ResourceRef{Namespace: "ml", Name: "prov-tpu-1"},
				CreatedAt: now.Add(-10 * time.Minute),
				Raw: map[string]any{
					"spec": map[string]any{"provisioningClassName": "queued-provisioning.gke.io", "podSets": []any{map[string]any{"count": int64(4)}}},
					"status": map[string]any{
						"conditions": []any{
							map[string]any{"type": "Provisioned", "status": "False"},
							map[string]any{"type": "Accepted", "status": "True"},
							map[string]any{"type": "Failed", "status": "True", "reason": "OutOfStock"},
						},
					},
				},
			},
			wantCols: []string{"NAME", "CLASS", "PROVISIONED", "ACCEPTED", "CONDITION", "AGE"},
			wantSev:  engine.SeverityCritical,
		},
		{
			name: "jobsets_incomplete",
			gvr:  engine.GVRJobSets,
			doc: engine.ResourceDoc{
				Ref:       engine.ResourceRef{Namespace: "ml", Name: "llama-pretrain"},
				CreatedAt: now.Add(-20 * time.Minute),
				Raw: map[string]any{
					"spec": map[string]any{"replicatedJobs": []any{map[string]any{"name": "workers", "replicas": int64(4)}}},
					"status": map[string]any{
						"replicatedJobsStatus": []any{map[string]any{"name": "workers", "ready": int64(2)}},
					},
				},
			},
			wantCols: []string{"NAME", "REPLICATED-JOBS", "READY", "CONDITION", "AGE"},
			wantSev:  engine.SeverityWarning,
		},
		{
			name: "leaderworkersets_zero_ready",
			gvr:  engine.GVRLeaderWorkerSets,
			doc: engine.ResourceDoc{
				Ref:       engine.ResourceRef{Namespace: "serve", Name: "deepseek-lws"},
				CreatedAt: now.Add(-5 * time.Minute),
				Raw: map[string]any{
					"spec":   map[string]any{"replicas": int64(2), "leaderWorkerTemplate": map[string]any{"size": int64(4)}},
					"status": map[string]any{"readyReplicas": int64(0)},
				},
			},
			wantCols: []string{"NAME", "READY", "SIZE", "CONDITION", "AGE"},
			wantSev:  engine.SeverityCritical,
		},
		{
			name: "inferencepools_v1_missing_epp",
			gvr:  engine.GVRInferencePools,
			doc: engine.ResourceDoc{
				Ref:       engine.ResourceRef{Namespace: "serve", Name: "vllm-pool"},
				CreatedAt: now.Add(-12 * time.Minute),
				Raw: map[string]any{
					"spec": map[string]any{
						"selector":    map[string]any{"matchLabels": map[string]any{"app": "vllm"}},
						"targetPorts": []any{map[string]any{"number": int64(8000)}},
					},
				},
			},
			wantCols: []string{"NAME", "SELECTOR", "TARGET-PORT", "EPP", "ACCEPTED", "AGE"},
			wantSev:  engine.SeverityCritical,
		},
		{
			name: "inferencepools_v1alpha2_accepted",
			gvr:  engine.GVRInferencePoolsV1Alpha2,
			doc: engine.ResourceDoc{
				Ref:       engine.ResourceRef{Namespace: "serve", Name: "vllm-legacy"},
				CreatedAt: now.Add(-12 * time.Minute),
				Raw: map[string]any{
					"spec": map[string]any{
						"selector":         map[string]any{"app": "vllm"},
						"targetPortNumber": int64(8000),
						"extensionRef":     map[string]any{"name": "vllm-epp"},
					},
					"status": map[string]any{
						"parents": []any{map[string]any{"conditions": []any{map[string]any{"type": "Accepted", "status": "True"}}}},
					},
				},
			},
			wantCols: []string{"NAME", "SELECTOR", "TARGET-PORT", "EPP", "ACCEPTED", "AGE"},
			wantSev:  "",
		},
		{
			name: "inferencemodels_v1alpha2",
			gvr:  engine.GVRInferenceModelsV1Alpha2,
			doc: engine.ResourceDoc{
				Ref:       engine.ResourceRef{Namespace: "serve", Name: "llama-70b"},
				CreatedAt: now.Add(-30 * time.Minute),
				Raw: map[string]any{
					"spec": map[string]any{
						"modelName":    "meta-llama/Llama-3.3-70B",
						"poolRef":      map[string]any{"name": "vllm-pool"},
						"criticality":  "Critical",
						"targetModels": []any{map[string]any{"name": "v1", "weight": int64(100)}},
					},
				},
			},
			wantCols: []string{"NAME", "MODEL", "POOL", "CRITICALITY", "AGE"},
			wantSev:  "",
		},
	}

	for _, tc := range viewCases {
		t.Run(tc.name, func(t *testing.T) {
			v := engine.FormatResourceTableWithOptions(tc.name, tc.gvr, []engine.ResourceDoc{tc.doc}, engine.ResourceTableOptions{
				Tier: engine.TierLocalFast,
				Now:  now,
			})
			if err := v.Validate(); err != nil {
				t.Fatalf("ViewSpec.Validate(): %v", err)
			}
			if len(v.Columns) != len(tc.wantCols) {
				t.Fatalf("cols=%v want=%v", v.Columns, tc.wantCols)
			}
			for i, want := range tc.wantCols {
				if v.Columns[i].Name != want {
					t.Errorf("col[%d]=%q want %q", i, v.Columns[i].Name, want)
				}
			}
			if len(v.Rows) != 1 || v.Rows[0].Severity != tc.wantSev {
				t.Fatalf("row severity=%q want %q (cells=%v)", v.Rows[0].Severity, tc.wantSev, v.Rows[0].Cells)
			}

			// Wide mode & nil Raw resilience (must not panic, must validate cleanly).
			nilDoc := engine.ResourceDoc{Ref: engine.ResourceRef{Namespace: "ml", Name: "malformed"}, Raw: nil}
			vw := engine.FormatResourceTableWithOptions(tc.name+"-wide", tc.gvr, []engine.ResourceDoc{nilDoc}, engine.ResourceTableOptions{
				Tier: engine.TierLocalFast,
				Wide: true,
				Now:  now,
			})
			if err := vw.Validate(); err != nil {
				t.Fatalf("wide nil-Raw Validate(): %v", err)
			}
			if len(vw.Columns) <= len(tc.wantCols) {
				t.Errorf("wide mode did not add extra columns: compact=%d wide=%d", len(tc.wantCols), len(vw.Columns))
			}
		})
	}
}

func TestAcceleratorViewFormattersAndHonestNA(t *testing.T) {
	t.Parallel()

	// Tier-C / Autopilot signals: UtilizationAvailable=false -> MUST render "n/a", NEVER "0.0%".
	tierCSig := &engine.AcceleratorSignals{
		Detected:  true,
		Namespace: "ml-train",
		Source:    "gmp-mcp-recommended",
		Summary: engine.AcceleratorFleetSummary{
			TotalCapacity:         24,
			TotalAllocatable:      24,
			TotalRequested:        16,
			PendingRequested:      4,
			GangLockWastedDevices: 8,
			UtilizationAvailable:  false,
			HealthySlices:         1,
			IncompleteSlices:      1,
			ByKind: map[engine.AcceleratorKind]engine.AcceleratorKindTotals{
				engine.AccelNVIDIAGPU: {Capacity: 8, Allocatable: 8, Requested: 6},
				engine.AccelGoogleTPU: {Capacity: 16, Allocatable: 16, Requested: 10},
			},
		},
		Nodes: []engine.AcceleratorNodeSummary{
			{Name: "gpu-h100-1", Zone: "us-central1-a", Kind: engine.AccelNVIDIAGPU, Model: "NVIDIA-H100-80GB-HBM3", Capacity: 8, Allocatable: 8, Requested: 6, Ready: true, UtilizationAvailable: false},
			{Name: "tpu-v6e-0", Zone: "us-central1-b", Kind: engine.AccelGoogleTPU, Model: "tpu-v6e-slice", TPUSlice: "slice-1", TPUTopology: "4x4", Capacity: 4, Allocatable: 4, Requested: 4, Ready: true, UtilizationAvailable: false},
		},
		TPUSlices: []engine.TPUSliceSummary{
			{
				Slice:              "slice-1",
				Accelerator:        "tpu-v6e-slice",
				Topology:           "4x4",
				ExpectedHosts:      4,
				ReadyHosts:         3,
				TotalChips:         16,
				DutyCycleAvailable: false,
				Status:             "INCOMPLETE",
				DynamicPartitions:  []engine.TPUDynamicPartition{{Shape: "2x2", State: "HEALTHY"}},
			},
			{
				Slice:              "slice-unknown",
				Accelerator:        "tpu-9x-slice",
				Topology:           "custom-mesh",
				ExpectedHosts:      0,
				ReadyHosts:         1,
				TotalChips:         8,
				DutyCycleAvailable: false,
				Status:             "HEALTHY",
			},
		},
		DegradedSources: []string{"pods/proxy denied; configure MCPPresetPrometheus for GMP metrics"},
	}

	accelView := engine.FormatAccelListView(tierCSig, "ml-train", "tier0-local")
	if err := accelView.Validate(); err != nil {
		t.Fatalf("FormatAccelListView Validate: %v", err)
	}
	if accelView.SubMode != engine.ViewSubModeAccelList || accelView.TableMeta == nil || accelView.TableMeta.ViewKey != "accel" {
		t.Fatalf("unexpected accelView metadata: sub=%q meta=%+v", accelView.SubMode, accelView.TableMeta)
	}
	if len(accelView.Rows) != 2 || accelView.Rows[0].Cells[4] != "n/a" || accelView.Rows[0].Cells[5] != "n/a" {
		t.Fatalf("expected honest 'n/a' UTIL%%/MEM%% on Tier C: rows=%+v", accelView.Rows)
	}

	gpuView := engine.FormatGPUListView(tierCSig, "ml-train", "tier0-local")
	if err := gpuView.Validate(); err != nil {
		t.Fatalf("FormatGPUListView Validate: %v", err)
	}
	if gpuView.SubMode != engine.ViewSubModeGPUList || len(gpuView.Rows) != 1 || gpuView.Rows[0].Cells[0] != "gpu-h100-1" {
		t.Fatalf(":gpu must exclude TPU nodes: rows=%+v", gpuView.Rows)
	}
	if gpuView.Rows[0].Cells[4] != "n/a" {
		t.Fatalf(":gpu must render 'n/a' UTIL%% on Tier C, got %q", gpuView.Rows[0].Cells[4])
	}

	tpuView := engine.FormatTPUListView(tierCSig, "ml-train", "tier0-local")
	if err := tpuView.Validate(); err != nil {
		t.Fatalf("FormatTPUListView Validate: %v", err)
	}
	if tpuView.SubMode != engine.ViewSubModeTPUList || len(tpuView.Rows) != 2 {
		t.Fatalf("unexpected tpuView rows: %+v", tpuView.Rows)
	}
	if tpuView.Rows[0].Cells[3] != "3/4" || tpuView.Rows[0].Cells[6] != "n/a" || tpuView.Rows[0].Severity != engine.SeverityCritical {
		t.Fatalf("unexpected incomplete slice row: %+v", tpuView.Rows[0])
	}
	if tpuView.Rows[1].Cells[3] != "1/?" || tpuView.Rows[1].Severity != "" {
		t.Fatalf("unexpected unknown-shape slice row: %+v", tpuView.Rows[1])
	}

	dashView := engine.FormatDashAccelView(tierCSig, "ml-train", "tier0-local")
	if err := dashView.Validate(); err != nil {
		t.Fatalf("FormatDashAccelView Validate: %v", err)
	}
	if dashView.SubMode != engine.ViewSubModeDashAccel || dashView.Cockpit == nil || len(dashView.Cockpit.KPIs) != 4 {
		t.Fatalf("unexpected dash accel cockpit: %+v", dashView.Cockpit)
	}
	utilKPI := dashView.Cockpit.KPIs[1]
	if utilKPI.Value != "n/a" || utilKPI.HasBar {
		t.Fatalf("Tier-C UTILIZATION KPI must be 'n/a' with HasBar=false, got %+v", utilKPI)
	}

	// FormatDashComputeViewWithAccel: CPU-only unchanged vs detected adds subtitle + chip #4 :dash accel.
	cpuOnly := engine.FormatDashComputeViewWithAccel("prod", nil, nil, nil, &engine.AcceleratorSignals{Detected: false}, "tier0-local")
	baseline := engine.FormatDashComputeView("prod", nil, nil, nil, "tier0-local")
	if cpuOnly.Subtitle != baseline.Subtitle || cpuOnly.Chips[3].Command != baseline.Chips[3].Command {
		t.Fatalf("CPU-only :dash compute changed: got sub=%q chip4=%+v", cpuOnly.Subtitle, cpuOnly.Chips[3])
	}

	withAccel := engine.FormatDashComputeViewWithAccel("ml-train", nil, nil, nil, tierCSig, "tier0-local")
	if err := withAccel.Validate(); err != nil {
		t.Fatalf("FormatDashComputeViewWithAccel Validate: %v", err)
	}
	if !strings.Contains(withAccel.Subtitle, "accel:") || len(withAccel.Chips) != 4 || withAccel.Chips[3].Command != ":dash accel" {
		t.Fatalf("detected :dash compute missing accel summary/chip4: sub=%q chips=%+v", withAccel.Subtitle, withAccel.Chips)
	}
}
