package orchestrator_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/orchestrator"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

type orchAccelFakeReader struct {
	*orchFakeReader
	mu           sync.Mutex
	accelQueries []engine.AcceleratorSignalsQuery
	accelSig     *engine.AcceleratorSignals
	accelErr     error
	preferredSet map[engine.GVR]bool
}

func (r *orchAccelFakeReader) AcceleratorSignals(_ context.Context, q engine.AcceleratorSignalsQuery) (*engine.AcceleratorSignals, error) {
	r.mu.Lock()
	r.accelQueries = append(r.accelQueries, q)
	sig, err := r.accelSig, r.accelErr
	r.mu.Unlock()
	return sig, err
}

func (r *orchAccelFakeReader) recordedAccelQueries() []engine.AcceleratorSignalsQuery {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]engine.AcceleratorSignalsQuery, len(r.accelQueries))
	copy(out, r.accelQueries)
	return out
}

func (r *orchAccelFakeReader) PreferredGVR(_ context.Context, candidates ...engine.GVR) (engine.GVR, bool, error) {
	if len(r.preferredSet) > 0 {
		for _, c := range candidates {
			if r.preferredSet[c] {
				return c, true, nil
			}
		}
		return engine.GVR{}, false, nil
	}
	for _, c := range candidates {
		if _, ok := r.docs[c]; ok {
			return c, true, nil
		}
	}
	return engine.GVR{}, false, nil
}

func TestTier0AccelGPUTPUViewsProviderFallbackSortAndScrubbing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. Reader implementing AcceleratorTelemetryProvider with secrets in degraded/device/slice fields.
	rawSig := &engine.AcceleratorSignals{
		Detected:  true,
		Timestamp: time.Now().UTC(),
		Source:    "dcgm-proxy",
		Summary: engine.AcceleratorFleetSummary{
			TotalCapacity:        16,
			TotalAllocatable:     16,
			TotalRequested:       12,
			HealthySlices:        1,
			UtilizationAvailable: true,
			AvgComputeUtilPct:    84.0,
			AvgMemoryUtilPct:     72.0,
			ByKind: map[engine.AcceleratorKind]engine.AcceleratorKindTotals{
				engine.AccelNVIDIAGPU: {Capacity: 8, Allocatable: 8, Requested: 8},
				engine.AccelGoogleTPU: {Capacity: 8, Allocatable: 8, Requested: 4},
			},
		},
		Nodes: []engine.AcceleratorNodeSummary{
			{
				Name:                 "z-gpu-1",
				Zone:                 "us-central1-a",
				Kind:                 engine.AccelNVIDIAGPU,
				Model:                "NVIDIA-H100-80GB-HBM3",
				Capacity:             8,
				Allocatable:          8,
				Requested:            8,
				Ready:                true,
				UtilizationAvailable: true,
				ComputeUtilPct:       88.0,
				MemoryUtilPct:        75.0,
				HealthSummary:        "token=node_secret_12345",
			},
			{
				Name:                 "a-tpu-0",
				Zone:                 "us-central1-a",
				Kind:                 engine.AccelGoogleTPU,
				Model:                "tpu-v6e-slice",
				TPUSlice:             "slice-a",
				TPUTopology:          "2x4",
				Capacity:             8,
				Allocatable:          8,
				Requested:            4,
				Ready:                true,
				UtilizationAvailable: true,
				ComputeUtilPct:       80.0,
				MemoryUtilPct:        69.0,
			},
		},
		TPUSlices: []engine.TPUSliceSummary{
			{ //nolint:gosec // redaction fixture with fake secrets
				Slice:              "slice-a",
				Accelerator:        "tpu-v6e-slice https://admin:pw@tpu.internal/info?key=slice_leak",
				Topology:           "2x4",
				ExpectedHosts:      1,
				ReadyHosts:         1,
				TotalChips:         8,
				DutyCycleAvailable: true,
				AvgDutyCyclePct:    80.0,
				AvgHBMUtilPct:      69.0,
				Status:             "HEALTHY",
			},
		},
		Devices: []engine.AcceleratorDeviceTelemetry{
			{
				Node:            "z-gpu-1",
				Kind:            engine.AccelNVIDIAGPU,
				MemUsedBytes:    60 * 1024 * 1024 * 1024,
				MemTotalBytes:   80 * 1024 * 1024 * 1024,
				ThrottleReasons: []string{"HW_THERMAL_SLOWDOWN password=dev_secret_99"},
				Source:          "dcgm-proxy",
			},
		},
		AILogSignals: []engine.AILogSignal{
			{Category: "cuda_oom", Severity: engine.SeverityCritical, Count: 1, Sample: "CUDA out of memory token=sk-live-secret1234567890"},
		},
		DegradedSources: []string{"partial scrape https://user:secretpass@prom.internal/metrics?token=deg_leak"},
	}

	prov := &orchAccelFakeReader{
		orchFakeReader: newTestFixtureReader("ml"),
		accelSig:       rawSig,
	}
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         prov,
		ClusterContext: "gke-ai",
		Namespace:      "ml",
		Scrubber:       redact.DefaultScrubber(),
	})

	// :accel with --sort NODE:asc
	vAccel, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":accel --sort NODE:asc"}, nil)
	if err != nil {
		t.Fatalf(":accel err = %v", err)
	}
	if vAccel.SubMode != engine.ViewSubModeAccelList || len(vAccel.Rows) != 2 {
		t.Fatalf(":accel unexpected view: subMode=%q rows=%d", vAccel.SubMode, len(vAccel.Rows))
	}
	if err := vAccel.Validate(); err != nil {
		t.Fatalf(":accel Validate(): %v", err)
	}
	if vAccel.Rows[0].Cells[0] != "a-tpu-0" || vAccel.Rows[1].Cells[0] != "z-gpu-1" {
		t.Errorf(":accel --sort NODE:asc order = [%s, %s], want [a-tpu-0, z-gpu-1]", vAccel.Rows[0].Cells[0], vAccel.Rows[1].Cells[0])
	}
	// Cached sortable view supports follow-up :sort NODE desc.
	vSorted, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":sort NODE desc"}, nil)
	if err != nil {
		t.Fatalf(":sort NODE desc on :accel err = %v", err)
	}
	if vSorted.Rows[0].Cells[0] != "z-gpu-1" {
		t.Errorf("expected z-gpu-1 first after :sort NODE desc, got %s", vSorted.Rows[0].Cells[0])
	}

	// Verify secrets scrubbed across :accel, :gpu, :tpu without mutating provider input.
	vGPU, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":gpu"}, nil)
	if err != nil {
		t.Fatalf(":gpu err = %v", err)
	}
	if vGPU.SubMode != engine.ViewSubModeGPUList || len(vGPU.Rows) != 1 || vGPU.Rows[0].Cells[0] != "z-gpu-1" {
		t.Fatalf(":gpu unexpected view: subMode=%q rows=%+v", vGPU.SubMode, vGPU.Rows)
	}
	vTPU, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":tpu"}, nil)
	if err != nil {
		t.Fatalf(":tpu err = %v", err)
	}
	if vTPU.SubMode != engine.ViewSubModeTPUList || len(vTPU.Rows) != 1 || vTPU.Rows[0].Cells[0] != "slice-a" {
		t.Fatalf(":tpu unexpected view: subMode=%q rows=%+v", vTPU.SubMode, vTPU.Rows)
	}

	for _, secret := range []string{"node_secret_12345", "admin:pw@", "slice_leak", "dev_secret_99", "user:secretpass@", "deg_leak"} {
		for _, v := range []*engine.ViewSpec{vAccel, vGPU, vTPU} {
			if strings.Contains(v.Subtitle, secret) {
				t.Fatalf("%s Subtitle leaked secret %q: %s", v.Title, secret, v.Subtitle)
			}
			for _, row := range v.Rows {
				for _, c := range row.Cells {
					if strings.Contains(c, secret) {
						t.Fatalf("%s cell leaked secret %q: %s", v.Title, secret, c)
					}
				}
			}
		}
	}
	if !strings.Contains(rawSig.DegradedSources[0], "deg_leak") {
		t.Errorf("orchestrator mutated provider AcceleratorSignals in place")
	}

	// Fixed-column views reject --wide / --cols cleanly.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":accel --wide"}, nil); err == nil {
		t.Errorf("expected :accel --wide to return fixed-column error")
	}

	// 2. Plain ClusterReader (no AcceleratorTelemetryProvider) falls back to signals.CollectTierAAcceleratorSignals.
	plain := newTestFixtureReader("ml")
	plain.docs[engine.GVRNodes] = []engine.ResourceDoc{
		{
			APIVersion: "v1", Kind: "Node",
			Ref:    engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "gpu-plain-1"},
			Labels: map[string]string{"nvidia.com/gpu.product": "NVIDIA-L4", "topology.kubernetes.io/zone": "us-central1-a"},
			Raw: map[string]any{
				"status": map[string]any{
					"capacity":    map[string]any{"nvidia.com/gpu": "4"},
					"allocatable": map[string]any{"nvidia.com/gpu": "4"},
					"conditions":  []any{map[string]any{"type": "Ready", "status": "True"}},
				},
			},
		},
	}
	plainOrch := orchestrator.New(orchestrator.Dependencies{Reader: plain, ClusterContext: "gke-plain", Namespace: "ml"})
	vPlain, err := plainOrch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":accel"}, nil)
	if err != nil {
		t.Fatalf(":accel Tier-A fallback err = %v", err)
	}
	if len(vPlain.Rows) != 1 || vPlain.Rows[0].Cells[0] != "gpu-plain-1" || vPlain.Rows[0].Cells[4] != "n/a" {
		t.Fatalf(":accel Tier-A fallback unexpected row: %+v", vPlain.Rows)
	}
}

func TestTier0AICRDVerbsClusterScopeStrippingAndVersionPreference(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	base := newTestFixtureReader("ml")
	r := &orchAccelFakeReader{
		orchFakeReader: base,
		preferredSet: map[engine.GVR]bool{
			engine.GVRResourceClaims:          true,
			engine.GVRResourceSlices:          true,
			engine.GVRDeviceClasses:           true,
			engine.GVRClusterQueues:           true,
			engine.GVRLocalQueues:             true,
			engine.GVRKueueWorkloads:          true,
			engine.GVRProvisioningRequests:    true,
			engine.GVRJobSets:                 true,
			engine.GVRLeaderWorkerSets:        true,
			engine.GVRInferencePools:          true,
			engine.GVRInferenceModelsV1Alpha2: true,
		},
	}
	r.docs[engine.GVRResourceClaims] = []engine.ResourceDoc{{
		Kind: "ResourceClaim", Ref: engine.ResourceRef{Group: "resource.k8s.io", Version: "v1", Resource: "resourceclaims", Namespace: "ml", Name: "claim-0"},
	}}
	r.docs[engine.GVRResourceSlices] = []engine.ResourceDoc{{
		Kind: "ResourceSlice", Ref: engine.ResourceRef{Group: "resource.k8s.io", Version: "v1", Resource: "resourceslices", Name: "slice-0"},
	}}
	r.docs[engine.GVRDeviceClasses] = []engine.ResourceDoc{{
		Kind: "DeviceClass", Ref: engine.ResourceRef{Group: "resource.k8s.io", Version: "v1", Resource: "deviceclasses", Name: "gpu.nvidia.com"},
	}}
	r.docs[engine.GVRClusterQueues] = []engine.ResourceDoc{{
		Kind: "ClusterQueue", Ref: engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "clusterqueues", Name: "cq-gpu"},
	}}
	r.docs[engine.GVRLocalQueues] = []engine.ResourceDoc{{
		Kind: "LocalQueue", Ref: engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "localqueues", Namespace: "ml", Name: "lq-ml"},
	}}
	r.docs[engine.GVRKueueWorkloads] = []engine.ResourceDoc{{
		Kind: "Workload", Ref: engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "workloads", Namespace: "ml", Name: "wl-0"},
	}}
	r.docs[engine.GVRProvisioningRequests] = []engine.ResourceDoc{{
		Kind: "ProvisioningRequest", Ref: engine.ResourceRef{Group: "autoscaling.x-k8s.io", Version: "v1beta1", Resource: "provisioningrequests", Namespace: "ml", Name: "prov-0"},
	}}
	r.docs[engine.GVRJobSets] = []engine.ResourceDoc{{
		Kind: "JobSet", Ref: engine.ResourceRef{Group: "jobset.x-k8s.io", Version: "v1alpha2", Resource: "jobsets", Namespace: "ml", Name: "llama"},
	}}
	r.docs[engine.GVRLeaderWorkerSets] = []engine.ResourceDoc{{
		Kind: "LeaderWorkerSet", Ref: engine.ResourceRef{Group: "leaderworkerset.x-k8s.io", Version: "v1", Resource: "leaderworkersets", Namespace: "ml", Name: "vllm-lws"},
	}}
	r.docs[engine.GVRInferencePools] = []engine.ResourceDoc{{
		Kind: "InferencePool", Ref: engine.ResourceRef{Group: "inference.networking.k8s.io", Version: "v1", Resource: "inferencepools", Namespace: "ml", Name: "vllm-pool"},
	}}
	r.docs[engine.GVRInferenceModelsV1Alpha2] = []engine.ResourceDoc{{
		Kind: "InferenceModel", Ref: engine.ResourceRef{Group: "inference.networking.x-k8s.io", Version: "v1alpha2", Resource: "inferencemodels", Namespace: "ml", Name: "llama-70b"},
	}}

	orch := orchestrator.New(orchestrator.Dependencies{Reader: r, ClusterContext: "gke-ai", Namespace: "ml"})

	cases := []struct {
		cmd           string
		wantGVR       engine.GVR
		clusterScoped bool
	}{
		{":rclaim -n ml", engine.GVRResourceClaims, false},
		{":rslice -n ml", engine.GVRResourceSlices, true},
		{":dclass -n ml", engine.GVRDeviceClasses, true},
		{":cq -A", engine.GVRClusterQueues, true},
		{":lq -n ml", engine.GVRLocalQueues, false},
		{":wl -n ml", engine.GVRKueueWorkloads, false},
		{":provreq -n ml", engine.GVRProvisioningRequests, false},
		{":jobset -n ml", engine.GVRJobSets, false},
		{":lws -n ml", engine.GVRLeaderWorkerSets, false},
		{":infpool -n ml", engine.GVRInferencePools, false},
		{":infmodel -n ml", engine.GVRInferenceModelsV1Alpha2, false},
	}

	for _, tc := range cases {
		t.Run(tc.cmd, func(t *testing.T) {
			v, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: tc.cmd}, nil)
			if err != nil {
				t.Fatalf("Dispatch(%q) err = %v", tc.cmd, err)
			}
			if v.TableMeta == nil || v.TableMeta.GVR != tc.wantGVR {
				t.Fatalf("Dispatch(%q) GVR = %+v, want %+v", tc.cmd, v.TableMeta, tc.wantGVR)
			}
			if len(v.Rows) != 1 {
				t.Errorf("Dispatch(%q) rows = %d, want 1", tc.cmd, len(v.Rows))
			}
			if tc.clusterScoped {
				for _, col := range v.Columns {
					if col.Name == "NAMESPACE" {
						t.Errorf("cluster-scoped %q must omit NAMESPACE column", tc.cmd)
					}
				}
				if gotNS := r.namespacesFor(tc.wantGVR); len(gotNS) == 0 || gotNS[len(gotNS)-1] != "" {
					t.Errorf("cluster-scoped %q listed with ns=%v, want empty string", tc.cmd, gotNS)
				}
			}
		})
	}
}

func TestDashAccelCockpitScrubbedSortableAndTierC(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Tier-C Autopilot cluster: UtilizationAvailable=false ("n/a"), scrubbed GMP hint, <=4 KPIs, <=4 Chips, sortable.
	prov := &orchAccelFakeReader{
		orchFakeReader: newTestFixtureReader("ml"),
		accelSig: &engine.AcceleratorSignals{
			Detected:  true,
			Timestamp: time.Now().UTC(),
			Namespace: "ml",
			Source:    "gmp-mcp-recommended",
			Summary: engine.AcceleratorFleetSummary{
				TotalCapacity:         16,
				TotalAllocatable:      16,
				TotalRequested:        12,
				PendingRequested:      4,
				IdleAllocatable:       4,
				HealthySlices:         1,
				IncompleteSlices:      1,
				GangLockWastedDevices: 8,
				UtilizationAvailable:  false,
				ByKind: map[engine.AcceleratorKind]engine.AcceleratorKindTotals{
					engine.AccelGoogleTPU: {Capacity: 16, Allocatable: 16, Requested: 12, Pending: 4},
				},
			},
			Nodes: []engine.AcceleratorNodeSummary{
				{Name: "tpu-b", Kind: engine.AccelGoogleTPU, Model: "tpu-v6e-slice", TPUTopology: "4x4", Capacity: 4, Allocatable: 4, Ready: true},
				{Name: "tpu-a", Kind: engine.AccelGoogleTPU, Model: "tpu-v6e-slice", TPUTopology: "4x4", Capacity: 4, Allocatable: 4, Ready: false, TPUUnhealthy: true},
			},
			DegradedSources: []string{"pods/proxy denied https://admin:secretpw@gke.internal/proxy?token=bad_tok; use MCPPresetPrometheus"},
		},
	}

	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         prov,
		ClusterContext: "gke-autopilot",
		Namespace:      "ml",
		Scrubber:       redact.DefaultScrubber(),
	})

	view, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":dash accel -n ml"}, nil)
	if err != nil {
		t.Fatalf(":dash accel err = %v", err)
	}
	if err := view.Validate(); err != nil {
		t.Fatalf(":dash accel Validate(): %v", err)
	}
	if view.SubMode != engine.ViewSubModeDashAccel {
		t.Errorf("SubMode = %q, want %q", view.SubMode, engine.ViewSubModeDashAccel)
	}
	if view.Cockpit == nil || view.Cockpit.Kind != "accel" || len(view.Cockpit.KPIs) != 4 {
		t.Fatalf("unexpected cockpit: %+v", view.Cockpit)
	}
	if len(view.Chips) > 4 {
		t.Errorf("expected <= 4 chips, got %d", len(view.Chips))
	}
	// Utilization KPI must show "n/a" (HasBar=false), never "0.0%".
	utilKPI := view.Cockpit.KPIs[1]
	if utilKPI.Value != "n/a" || utilKPI.HasBar {
		t.Errorf("Tier-C util KPI = %+v, want Value=\"n/a\" HasBar=false", utilKPI)
	}
	// Verify secrets scrubbed from Subtitle and DegradedSources.
	if strings.Contains(view.Subtitle, "secretpw") || strings.Contains(view.Subtitle, "bad_tok") {
		t.Fatalf("Subtitle leaked secret: %s", view.Subtitle)
	}
	for _, ds := range view.Cockpit.DegradedSources {
		if strings.Contains(ds, "secretpw") || strings.Contains(ds, "bad_tok") {
			t.Fatalf("DegradedSources leaked secret: %s", ds)
		}
		if !strings.Contains(ds, "MCPPresetPrometheus") {
			t.Errorf("expected GMP MCP hint preserved in DegradedSources, got %q", ds)
		}
	}

	// Verify :dash accel is cached as sortable via :sort NODE asc.
	sorted, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":sort NODE asc"}, nil)
	if err != nil {
		t.Fatalf(":sort NODE asc on :dash accel err = %v", err)
	}
	if len(sorted.Rows) != 2 || sorted.Rows[0].Cells[0] != "tpu-a" || sorted.Rows[1].Cells[0] != "tpu-b" {
		t.Errorf("unexpected sorted :dash accel rows: %+v", sorted.Rows)
	}
}

func TestDashComputeTierAOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. AI cluster: :dash compute MUST call AcceleratorSignals with IncludeTierB=false (CO-2),
	// append compact accel summary to Subtitle, and expose Chip #4 ("Accel" -> ":dash accel").
	aiProv := &orchAccelFakeReader{
		orchFakeReader: newTestFixtureReader("ml"),
		accelSig: &engine.AcceleratorSignals{
			Detected: true,
			Source:   "control-plane-only",
			Summary: engine.AcceleratorFleetSummary{
				TotalCapacity:    8,
				TotalAllocatable: 8,
				TotalRequested:   6,
				PendingRequested: 2,
				HealthySlices:    1,
			},
		},
	}
	aiOrch := orchestrator.New(orchestrator.Dependencies{Reader: aiProv, ClusterContext: "gke-ai", Namespace: "ml"})
	vAI, err := aiOrch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":dash compute -n ml"}, nil)
	if err != nil {
		t.Fatalf(":dash compute AI err = %v", err)
	}
	if err := vAI.Validate(); err != nil {
		t.Fatalf(":dash compute AI Validate(): %v", err)
	}
	qs := aiProv.recordedAccelQueries()
	if len(qs) != 1 {
		t.Fatalf("expected 1 AcceleratorSignals call on :dash compute, got %d", len(qs))
	}
	if qs[0].IncludeTierB {
		t.Fatalf("CO-2 violation: :dash compute MUST pass IncludeTierB=false, got IncludeTierB=true")
	}
	if !strings.Contains(vAI.Subtitle, "accel: 6/8 req") || !strings.Contains(vAI.Subtitle, "1 TPU slice") {
		t.Errorf(":dash compute AI subtitle missing accel summary: %q", vAI.Subtitle)
	}
	if len(vAI.Chips) != 4 || vAI.Chips[3].Command != ":dash accel" || vAI.Chips[3].Label != "Accel" {
		t.Errorf(":dash compute AI Chip #4 = %+v, want Accel -> :dash accel", vAI.Chips)
	}

	// 2. CPU-only cluster: Detected=false leaves :dash compute 100% unchanged (no accel subtitle, no :dash accel chip).
	cpuProv := &orchAccelFakeReader{
		orchFakeReader: newTestFixtureReader("prod"),
		accelSig:       &engine.AcceleratorSignals{Detected: false, Source: "control-plane-only"},
	}
	cpuOrch := orchestrator.New(orchestrator.Dependencies{Reader: cpuProv, ClusterContext: "gke-cpu", Namespace: "prod"})
	vCPU, err := cpuOrch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":dash compute -n prod"}, nil)
	if err != nil {
		t.Fatalf(":dash compute CPU err = %v", err)
	}
	if strings.Contains(vCPU.Subtitle, "accel:") {
		t.Errorf("CPU-only :dash compute subtitle must not contain accel summary: %q", vCPU.Subtitle)
	}
	for _, ch := range vCPU.Chips {
		if ch.Command == ":dash accel" {
			t.Errorf("CPU-only :dash compute must not add :dash accel chip: %+v", vCPU.Chips)
		}
	}
}

func TestDrillDownAIResources(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	base := newTestFixtureReader("ml")
	r := &orchAccelFakeReader{
		orchFakeReader: base,
		preferredSet: map[engine.GVR]bool{
			engine.GVRLocalQueues:      true,
			engine.GVRKueueWorkloads:   true,
			engine.GVRInferencePools:   true,
			engine.GVRResourceSlices:   true,
			engine.GVRJobSets:          true,
			engine.GVRLeaderWorkerSets: true,
			engine.GVRClusterQueues:    true,
		},
	}

	// 1. JobSet -> Jobs (when Jobs exist) and JobSet -> Pods fallback (when no Jobs exist).
	r.docs[engine.GVRJobs] = []engine.ResourceDoc{
		{
			Kind:   "Job",
			Ref:    engine.ResourceRef{Group: "batch", Version: "v1", Resource: "jobs", Namespace: "ml", Name: "llama-workers-0"},
			Labels: map[string]string{"jobset.sigs.k8s.io/jobset-name": "llama-pretrain"},
		},
		{
			Kind:   "Job",
			Ref:    engine.ResourceRef{Group: "batch", Version: "v1", Resource: "jobs", Namespace: "ml", Name: "other-job"},
			Labels: map[string]string{"jobset.sigs.k8s.io/jobset-name": "other"},
		},
	}
	r.docs[engine.GVRPods] = []engine.ResourceDoc{
		{
			Kind:   "Pod",
			Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "ml", Name: "podonly-worker-0"},
			Labels: map[string]string{"jobset.sigs.k8s.io/jobset-name": "podonly-js"},
		},
		{
			Kind:   "Pod",
			Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "ml", Name: "vllm-lws-0"},
			Labels: map[string]string{"leaderworkerset.sigs.k8s.io/name": "vllm-lws"},
		},
		{
			Kind:   "Pod",
			Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "ml", Name: "vllm-srv-0"},
			Labels: map[string]string{"app": "vllm-srv"},
		},
	}

	// 2. InferencePool -> Pods (v1 flat selector + v1alpha2 matchLabels).
	r.docs[engine.GVRInferencePools] = []engine.ResourceDoc{
		{
			Kind: "InferencePool",
			Ref:  engine.ResourceRef{Group: "inference.networking.k8s.io", Version: "v1", Resource: "inferencepools", Namespace: "ml", Name: "vllm-pool"},
			Raw: map[string]any{
				"spec": map[string]any{
					"selector": map[string]any{
						"matchLabels": map[string]any{"app": "vllm-srv"},
					},
				},
			},
		},
	}

	// 3. ClusterQueue -> LocalQueues & ClusterQueue -> Workloads fallback.
	r.docs[engine.GVRLocalQueues] = []engine.ResourceDoc{
		{
			Kind: "LocalQueue",
			Ref:  engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "localqueues", Namespace: "ml", Name: "lq-ml"},
			Raw:  map[string]any{"spec": map[string]any{"clusterQueue": "cq-with-lq"}},
		},
	}
	r.docs[engine.GVRKueueWorkloads] = []engine.ResourceDoc{
		{
			Kind: "Workload",
			Ref:  engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "workloads", Namespace: "ml", Name: "wl-tpu"},
			Raw: map[string]any{
				"status": map[string]any{
					"admission": map[string]any{"clusterQueue": "cq-wl-only"},
				},
			},
		},
	}

	// 4. ResourceSlice -> Node.
	r.docs[engine.GVRResourceSlices] = []engine.ResourceDoc{
		{
			Kind: "ResourceSlice",
			Ref:  engine.ResourceRef{Group: "resource.k8s.io", Version: "v1", Resource: "resourceslices", Name: "rslice-h100-1"},
			Raw:  map[string]any{"spec": map[string]any{"nodeName": "gpu-h100-1"}},
		},
	}
	r.docs[engine.GVRNodes] = []engine.ResourceDoc{
		{
			Kind: "Node",
			Ref:  engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "gpu-h100-1"},
			Raw: map[string]any{
				"status": map[string]any{
					"conditions": []any{map[string]any{"type": "Ready", "status": "True"}},
				},
			},
		},
	}

	orch := orchestrator.New(orchestrator.Dependencies{Reader: r, ClusterContext: "gke-ai", Namespace: "ml"})

	// JobSet -> Jobs
	vJSJobs, err := orch.DrillDown(ctx, engine.ResourceRef{Group: "jobset.x-k8s.io", Version: "v1alpha2", Resource: "jobsets", Namespace: "ml", Name: "llama-pretrain"})
	if err != nil {
		t.Fatalf("DrillDown(JobSet -> Jobs) err = %v", err)
	}
	if vJSJobs.TableMeta == nil || vJSJobs.TableMeta.GVR != engine.GVRJobs || len(vJSJobs.Rows) != 1 || vJSJobs.Rows[0].Ref.Name != "llama-workers-0" {
		t.Fatalf("DrillDown(JobSet -> Jobs) unexpected: meta=%+v rows=%+v", vJSJobs.TableMeta, vJSJobs.Rows)
	}

	// JobSet -> Pods fallback
	vJSPods, err := orch.DrillDown(ctx, engine.ResourceRef{Group: "jobset.x-k8s.io", Version: "v1alpha2", Resource: "jobsets", Namespace: "ml", Name: "podonly-js"})
	if err != nil {
		t.Fatalf("DrillDown(JobSet -> Pods) err = %v", err)
	}
	if vJSPods.TableMeta == nil || vJSPods.TableMeta.GVR != engine.GVRPods || len(vJSPods.Rows) != 1 || vJSPods.Rows[0].Ref.Name != "podonly-worker-0" {
		t.Fatalf("DrillDown(JobSet -> Pods) unexpected: meta=%+v rows=%+v", vJSPods.TableMeta, vJSPods.Rows)
	}

	// LeaderWorkerSet -> Pods
	vLWS, err := orch.DrillDown(ctx, engine.ResourceRef{Group: "leaderworkerset.x-k8s.io", Version: "v1", Resource: "leaderworkersets", Namespace: "ml", Name: "vllm-lws"})
	if err != nil {
		t.Fatalf("DrillDown(LeaderWorkerSet -> Pods) err = %v", err)
	}
	if vLWS.TableMeta == nil || vLWS.TableMeta.GVR != engine.GVRPods || len(vLWS.Rows) != 1 || vLWS.Rows[0].Ref.Name != "vllm-lws-0" {
		t.Fatalf("DrillDown(LeaderWorkerSet -> Pods) unexpected: meta=%+v rows=%+v", vLWS.TableMeta, vLWS.Rows)
	}

	// InferencePool -> Pods
	vInf, err := orch.DrillDown(ctx, engine.ResourceRef{Group: "inference.networking.k8s.io", Version: "v1", Resource: "inferencepools", Namespace: "ml", Name: "vllm-pool"})
	if err != nil {
		t.Fatalf("DrillDown(InferencePool -> Pods) err = %v", err)
	}
	if vInf.TableMeta == nil || vInf.TableMeta.GVR != engine.GVRPods || len(vInf.Rows) != 1 || vInf.Rows[0].Ref.Name != "vllm-srv-0" {
		t.Fatalf("DrillDown(InferencePool -> Pods) unexpected: meta=%+v rows=%+v", vInf.TableMeta, vInf.Rows)
	}

	// ClusterQueue -> LocalQueues
	vCQLQ, err := orch.DrillDown(ctx, engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "clusterqueues", Name: "cq-with-lq"})
	if err != nil {
		t.Fatalf("DrillDown(ClusterQueue -> LocalQueues) err = %v", err)
	}
	if vCQLQ.TableMeta == nil || vCQLQ.TableMeta.GVR != engine.GVRLocalQueues || len(vCQLQ.Rows) != 1 || vCQLQ.Rows[0].Ref.Name != "lq-ml" {
		t.Fatalf("DrillDown(ClusterQueue -> LocalQueues) unexpected: meta=%+v rows=%+v", vCQLQ.TableMeta, vCQLQ.Rows)
	}

	// ClusterQueue -> Workloads fallback
	vCQWL, err := orch.DrillDown(ctx, engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "clusterqueues", Name: "cq-wl-only"})
	if err != nil {
		t.Fatalf("DrillDown(ClusterQueue -> Workloads) err = %v", err)
	}
	if vCQWL.TableMeta == nil || vCQWL.TableMeta.GVR != engine.GVRKueueWorkloads || len(vCQWL.Rows) != 1 || vCQWL.Rows[0].Ref.Name != "wl-tpu" {
		t.Fatalf("DrillDown(ClusterQueue -> Workloads) unexpected: meta=%+v rows=%+v", vCQWL.TableMeta, vCQWL.Rows)
	}

	// ResourceSlice -> Node
	vRS, err := orch.DrillDown(ctx, engine.ResourceRef{Group: "resource.k8s.io", Version: "v1", Resource: "resourceslices", Name: "rslice-h100-1"})
	if err != nil {
		t.Fatalf("DrillDown(ResourceSlice -> Node) err = %v", err)
	}
	if vRS.TableMeta == nil || vRS.TableMeta.GVR != engine.GVRNodes || len(vRS.Rows) != 1 || vRS.Rows[0].Ref.Name != "gpu-h100-1" {
		t.Fatalf("DrillDown(ResourceSlice -> Node) unexpected: meta=%+v rows=%+v", vRS.TableMeta, vRS.Rows)
	}
}

type accelCaptureRouter struct {
	mu    sync.Mutex
	tools []string
}

func (r *accelCaptureRouter) Route(_ context.Context, req engine.DecisionRequest) (*engine.DecisionResult, error) {
	r.mu.Lock()
	r.tools = append([]string(nil), req.AvailableTools...)
	r.mu.Unlock()
	return &engine.DecisionResult{}, nil
}

func (r *accelCaptureRouter) Mode() string { return "fake-router" }

func TestSystem2ToolNamesIncludesAcceleratorSignalsAndMissingAICRDError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. Missing AI CRD propagates error cleanly without panicking.
	empty := &orchAccelFakeReader{
		orchFakeReader: newTestFixtureReader("ml"),
		preferredSet:   map[engine.GVR]bool{},
	}
	router := &accelCaptureRouter{}
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         empty,
		DecisionRouter: router,
		ClusterContext: "gke-cpu",
		Namespace:      "ml",
	})
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":rclaim -n ml"}, nil); err == nil {
		t.Fatalf("expected missing :rclaim CRD to return error cleanly")
	}

	// 2. System 2 tool advertisement in EnrichView includes get_accelerator_signals.
	view, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":dash accel -n ml"}, nil)
	if err != nil {
		t.Fatalf(":dash accel on empty cluster err = %v", err)
	}
	if _, err := orch.EnrichView(ctx, view); err != nil {
		t.Fatalf("EnrichView err = %v", err)
	}
	router.mu.Lock()
	joined := strings.Join(router.tools, ",")
	router.mu.Unlock()
	if !strings.Contains(joined, "get_accelerator_signals") {
		t.Fatalf("system2ToolNames missing get_accelerator_signals: %v", router.tools)
	}
}
