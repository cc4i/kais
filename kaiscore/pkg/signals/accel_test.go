package signals_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
	"github.com/cc4i/kais/kaiscore/pkg/signals"
)

func makeAccelNode(name, zone string, labels map[string]string, capRes, allocRes map[string]any, conds []any) engine.ResourceDoc {
	status := map[string]any{
		"capacity": capRes,
	}
	if allocRes != nil {
		status["allocatable"] = allocRes
	}
	if conds != nil {
		status["conditions"] = conds
	}
	lbls := make(map[string]string, len(labels)+1)
	for k, v := range labels {
		lbls[k] = v
	}
	if zone != "" {
		lbls["topology.kubernetes.io/zone"] = zone
	}
	return engine.ResourceDoc{
		APIVersion: "v1",
		Kind:       "Node",
		Ref:        engine.ResourceRef{Version: "v1", Resource: "nodes", Name: name},
		Labels:     lbls,
		Raw: map[string]any{
			"status": status,
		},
	}
}

func makeAccelPod(ns, name, nodeName, phase string, labels map[string]string, owners []engine.OwnerRef, reqRes map[string]any, createdAt time.Time) engine.ResourceDoc {
	containers := []any{
		map[string]any{
			"name": "worker",
			"resources": map[string]any{
				"requests": reqRes,
				"limits":   reqRes,
			},
		},
	}
	return engine.ResourceDoc{
		APIVersion: "v1",
		Kind:       "Pod",
		Ref:        engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: ns, Name: name},
		Labels:     labels,
		OwnerRefs:  owners,
		CreatedAt:  createdAt,
		Raw: map[string]any{
			"spec": map[string]any{
				"nodeName":   nodeName,
				"containers": containers,
			},
			"status": map[string]any{
				"phase": phase,
			},
		},
	}
}

func TestBuildTierAAcceleratorSignalsMultiVendorAndTPUSlices(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	readyConds := []any{map[string]any{"type": "Ready", "status": "True"}}

	nodes := []engine.ResourceDoc{
		// CPU-only node must be excluded from accelerator inventory.
		makeAccelNode("cpu-node-1", "us-central1-a", nil, map[string]any{"cpu": "16"}, map[string]any{"cpu": "16"}, readyConds),
		// NVIDIA H100 GPU node.
		makeAccelNode("gpu-h100-1", "us-central1-a",
			map[string]string{"nvidia.com/gpu.product": "NVIDIA-H100-80GB-HBM3"},
			map[string]any{"nvidia.com/gpu": "8"}, map[string]any{"nvidia.com/gpu": "8"}, readyConds),
		// NVIDIA MIG node.
		makeAccelNode("gpu-mig-1", "us-central1-a",
			map[string]string{"nvidia.com/gpu.product": "NVIDIA-A100-SXM4-80GB"},
			map[string]any{"nvidia.com/mig-3g.40gb": "2"}, map[string]any{"nvidia.com/mig-3g.40gb": "2"}, readyConds),
		// AMD ROCm MI300X node.
		makeAccelNode("amd-mi300-1", "us-central1-b",
			map[string]string{"amd.com/gpu.product-name": "Instinct-MI300X"},
			map[string]any{"amd.com/gpu": "8"}, map[string]any{"amd.com/gpu": "8"}, readyConds),
		// 4x GKE TPU v5p multi-host slice "slice-alpha" (2x2x4 -> 16 chips across 4 hosts).
		makeAccelNode("tpu-v5p-0", "us-central1-a", map[string]string{
			"cloud.google.com/gke-tpu-accelerator": "tpu-v5p-slice",
			"cloud.google.com/gke-tpu-topology":    "2x2x4",
			"cloud.google.com/gke-tpu-slice":       "slice-alpha",
			"cloud.google.com/gke-tpu-worker-id":   "0",
		}, map[string]any{"google.com/tpu": "4"}, map[string]any{"google.com/tpu": "4"}, readyConds),
		makeAccelNode("tpu-v5p-1", "us-central1-a", map[string]string{
			"cloud.google.com/gke-tpu-accelerator": "tpu-v5p-slice",
			"cloud.google.com/gke-tpu-topology":    "2x2x4",
			"cloud.google.com/gke-tpu-slice":       "slice-alpha",
			"cloud.google.com/gke-tpu-worker-id":   "1",
		}, map[string]any{"google.com/tpu": "4"}, map[string]any{"google.com/tpu": "4"}, readyConds),
		makeAccelNode("tpu-v5p-2", "us-central1-a", map[string]string{
			"cloud.google.com/gke-tpu-accelerator": "tpu-v5p-slice",
			"cloud.google.com/gke-tpu-topology":    "2x2x4",
			"cloud.google.com/gke-tpu-slice":       "slice-alpha",
			"cloud.google.com/gke-tpu-worker-id":   "2",
		}, map[string]any{"google.com/tpu": "4"}, map[string]any{"google.com/tpu": "4"}, readyConds),
		makeAccelNode("tpu-v5p-3", "us-central1-a", map[string]string{
			"cloud.google.com/gke-tpu-accelerator": "tpu-v5p-slice",
			"cloud.google.com/gke-tpu-topology":    "2x2x4",
			"cloud.google.com/gke-tpu-slice":       "slice-alpha",
			"cloud.google.com/gke-tpu-worker-id":   "3",
		}, map[string]any{"google.com/tpu": "4"}, map[string]any{"google.com/tpu": "4"}, readyConds),
		// 1x GKE TPU v6e single-host node with Dynamic Slicing partition 2x2:HEALTHY.
		makeAccelNode("tpu-v6e-0", "us-central1-a", map[string]string{
			"cloud.google.com/gke-tpu-accelerator":         "tpu-v6e-slice",
			"cloud.google.com/gke-tpu-topology":            "2x4",
			"cloud.google.com/gke-tpu-partition-2x2-id":    "p0",
			"cloud.google.com/gke-tpu-partition-2x2-state": "HEALTHY",
		}, map[string]any{"google.com/tpu": "8"}, map[string]any{"google.com/tpu": "8"}, readyConds),
	}

	pods := []engine.ResourceDoc{
		makeAccelPod("ml", "train-0", "gpu-h100-1", "Running", nil, nil, map[string]any{"nvidia.com/gpu": "4"}, now.Add(-30*time.Minute)),
		makeAccelPod("ml", "train-1", "gpu-h100-1", "Running", nil, nil, map[string]any{"nvidia.com/gpu": "2"}, now.Add(-30*time.Minute)),
		// Succeeded pod must NOT hold active requested GPUs.
		makeAccelPod("ml", "train-done", "gpu-h100-1", "Succeeded", nil, nil, map[string]any{"nvidia.com/gpu": "2"}, now.Add(-2*time.Hour)),
		makeAccelPod("ml", "mig-0", "gpu-mig-1", "Running", nil, nil, map[string]any{"nvidia.com/mig-3g.40gb": "2"}, now.Add(-20*time.Minute)),
		// Pending unscheduled pod requesting 2 AMD GPUs.
		makeAccelPod("ml", "amd-pending", "", "Pending", nil, nil, map[string]any{"amd.com/gpu": "2"}, now.Add(-2*time.Minute)),
	}

	sig := signals.BuildTierAAcceleratorSignals(nodes, pods, engine.AcceleratorSignalsQuery{}, now)
	if !sig.Detected {
		t.Fatal("expected Detected=true")
	}
	if sig.Source != "control-plane-only" {
		t.Errorf("Source = %q, want control-plane-only", sig.Source)
	}
	if sig.Summary.UtilizationAvailable {
		t.Errorf("Tier-A must set UtilizationAvailable=false (never fabricate 0.0%%)")
	}
	if sig.Summary.TotalCapacity != 42 || sig.Summary.TotalAllocatable != 42 {
		t.Errorf("TotalCap/Alloc = %d/%d, want 42/42", sig.Summary.TotalCapacity, sig.Summary.TotalAllocatable)
	}
	if sig.Summary.TotalRequested != 8 || sig.Summary.PendingRequested != 2 || sig.Summary.IdleAllocatable != 34 {
		t.Errorf("Req/Pend/Idle = %d/%d/%d, want 8/2/34", sig.Summary.TotalRequested, sig.Summary.PendingRequested, sig.Summary.IdleAllocatable)
	}

	gpuTot := sig.Summary.ByKind[engine.AccelNVIDIAGPU]
	if gpuTot.Capacity != 8 || gpuTot.Allocatable != 8 || gpuTot.Requested != 6 {
		t.Errorf("nvidia-gpu totals = %+v, want 8/8/6", gpuTot)
	}
	migTot := sig.Summary.ByKind[engine.AccelNVIDIAMIG]
	if migTot.Capacity != 2 || migTot.Allocatable != 2 || migTot.Requested != 2 {
		t.Errorf("nvidia-mig totals = %+v, want 2/2/2", migTot)
	}
	amdTot := sig.Summary.ByKind[engine.AccelAMDGPU]
	if amdTot.Capacity != 8 || amdTot.Allocatable != 8 || amdTot.Requested != 0 || amdTot.Pending != 2 {
		t.Errorf("amd-gpu totals = %+v, want cap=8 alloc=8 req=0 pend=2", amdTot)
	}
	tpuTot := sig.Summary.ByKind[engine.AccelGoogleTPU]
	if tpuTot.Capacity != 24 || tpuTot.Allocatable != 24 {
		t.Errorf("google-tpu totals = %+v, want 24/24", tpuTot)
	}

	if len(sig.TPUSlices) != 2 || sig.Summary.HealthySlices != 2 || sig.Summary.DegradedSlices != 0 || sig.Summary.IncompleteSlices != 0 {
		t.Fatalf("unexpected TPU slices rollup: slices=%+v summary=%+v", sig.TPUSlices, sig.Summary)
	}
	bySlice := map[string]engine.TPUSliceSummary{}
	for _, s := range sig.TPUSlices {
		bySlice[s.Slice] = s
	}
	if s := bySlice["slice-alpha"]; s.ExpectedHosts != 4 || s.ReadyHosts != 4 || s.TotalChips != 16 || s.Status != "HEALTHY" {
		t.Errorf("slice-alpha = %+v, want 4/4 hosts 16 chips HEALTHY", s)
	}
	if s := bySlice["tpu-v6e-0"]; s.ExpectedHosts != 1 || s.ReadyHosts != 1 || s.TotalChips != 8 || len(s.DynamicPartitions) != 1 || s.DynamicPartitions[0].Shape != "2x2" || s.DynamicPartitions[0].State != "HEALTHY" {
		t.Errorf("tpu-v6e-0 slice = %+v", s)
	}
}

func TestBuildTierATPUIncompletePreemptingDegradedAndUnknownShape(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	readyConds := []any{map[string]any{"type": "Ready", "status": "True"}}
	unhealthySpotConds := []any{
		map[string]any{"type": "Ready", "status": "False"},
		map[string]any{"type": "TPUUnhealthy", "status": "True"},
		map[string]any{"type": "TerminationNotice", "status": "True"},
	}

	nodes := []engine.ResourceDoc{
		// Scenario 1.2: 3 ready + 1 TPUUnhealthy/preempting host in 4x4 4-chip slice -> ReadyHosts=3, ExpectedHosts=4, PreemptingHosts=1.
		makeAccelNode("v6e-0", "us-east5-a", map[string]string{
			"cloud.google.com/gke-tpu-accelerator": "tpu-v6e-slice",
			"cloud.google.com/gke-tpu-topology":    "4x4",
			"cloud.google.com/gke-tpu-slice":       "slice-train-01",
		}, map[string]any{"google.com/tpu": "4"}, map[string]any{"google.com/tpu": "4"}, readyConds),
		makeAccelNode("v6e-1", "us-east5-a", map[string]string{
			"cloud.google.com/gke-tpu-accelerator": "tpu-v6e-slice",
			"cloud.google.com/gke-tpu-topology":    "4x4",
			"cloud.google.com/gke-tpu-slice":       "slice-train-01",
		}, map[string]any{"google.com/tpu": "4"}, map[string]any{"google.com/tpu": "4"}, readyConds),
		makeAccelNode("v6e-2", "us-east5-a", map[string]string{
			"cloud.google.com/gke-tpu-accelerator": "tpu-v6e-slice",
			"cloud.google.com/gke-tpu-topology":    "4x4",
			"cloud.google.com/gke-tpu-slice":       "slice-train-01",
		}, map[string]any{"google.com/tpu": "4"}, map[string]any{"google.com/tpu": "4"}, readyConds),
		makeAccelNode("v6e-3", "us-east5-a", map[string]string{
			"cloud.google.com/gke-tpu-accelerator": "tpu-v6e-slice",
			"cloud.google.com/gke-tpu-topology":    "4x4",
			"cloud.google.com/gke-tpu-slice":       "slice-train-01",
		}, map[string]any{"google.com/tpu": "4"}, map[string]any{"google.com/tpu": "0"}, unhealthySpotConds),
		// Scenario 1.2: DEGRADED dynamic slicing partition.
		makeAccelNode("v6e-part", "us-east5-a", map[string]string{
			"cloud.google.com/gke-tpu-accelerator":         "tpu-v6e-slice",
			"cloud.google.com/gke-tpu-topology":            "2x4",
			"cloud.google.com/gke-tpu-partition-2x2-id":    "p1",
			"cloud.google.com/gke-tpu-partition-2x2-state": "DEGRADED",
		}, map[string]any{"google.com/tpu": "8"}, map[string]any{"google.com/tpu": "8"}, readyConds),
		// Scenario 1.3: Pool A — 8-chip v6e 4x4 (ExpectedHosts=2, both ready -> HEALTHY).
		makeAccelNode("v6e-8t-0", "us-east5-a", map[string]string{
			"cloud.google.com/gke-tpu-accelerator": "tpu-v6e-slice",
			"cloud.google.com/gke-tpu-topology":    "4x4",
			"cloud.google.com/gke-tpu-slice":       "pool-a-8chip",
		}, map[string]any{"google.com/tpu": "8"}, map[string]any{"google.com/tpu": "8"}, readyConds),
		makeAccelNode("v6e-8t-1", "us-east5-a", map[string]string{
			"cloud.google.com/gke-tpu-accelerator": "tpu-v6e-slice",
			"cloud.google.com/gke-tpu-topology":    "4x4",
			"cloud.google.com/gke-tpu-slice":       "pool-a-8chip",
		}, map[string]any{"google.com/tpu": "8"}, map[string]any{"google.com/tpu": "8"}, readyConds),
		// Scenario 1.3: Pool B — unknown future generation / unparseable topology -> ExpectedHosts=0, no false INCOMPLETE.
		makeAccelNode("future-9x-0", "us-east5-a", map[string]string{
			"cloud.google.com/gke-tpu-accelerator": "tpu-9x-slice",
			"cloud.google.com/gke-tpu-topology":    "custom-mesh",
			"cloud.google.com/gke-tpu-slice":       "pool-b-future",
		}, map[string]any{"google.com/tpu": "8"}, map[string]any{"google.com/tpu": "8"}, readyConds),
	}

	sig := signals.BuildTierAAcceleratorSignals(nodes, nil, engine.AcceleratorSignalsQuery{Kind: engine.AccelGoogleTPU}, now)
	if !sig.Detected {
		t.Fatal("expected Detected=true")
	}
	bySlice := map[string]engine.TPUSliceSummary{}
	for _, s := range sig.TPUSlices {
		bySlice[s.Slice] = s
	}
	if s := bySlice["slice-train-01"]; s.ExpectedHosts != 4 || s.ReadyHosts != 3 || s.PreemptingHosts != 1 || s.UnhealthyHosts != 1 || s.Status != "PREEMPTING" {
		t.Errorf("slice-train-01 = %+v", s)
	}
	if s := bySlice["v6e-part"]; s.Status != "DEGRADED" || len(s.DynamicPartitions) != 1 || s.DynamicPartitions[0].State != "DEGRADED" {
		t.Errorf("v6e-part = %+v", s)
	}
	if s := bySlice["pool-a-8chip"]; s.ExpectedHosts != 2 || s.ReadyHosts != 2 || s.Status != "HEALTHY" {
		t.Errorf("pool-a-8chip = %+v, want ExpectedHosts=2 ReadyHosts=2 HEALTHY", s)
	}
	if s := bySlice["pool-b-future"]; s.ExpectedHosts != 0 || s.ReadyHosts != 1 || s.Status != "HEALTHY" {
		t.Errorf("pool-b-future = %+v, want ExpectedHosts=0 HEALTHY (zero false INCOMPLETE)", s)
	}
	if sig.Summary.HealthySlices != 2 || sig.Summary.DegradedSlices != 2 || sig.Summary.IncompleteSlices != 0 {
		t.Errorf("slice summary counts mismatch: healthy=%d degraded=%d incomplete=%d",
			sig.Summary.HealthySlices, sig.Summary.DegradedSlices, sig.Summary.IncompleteSlices)
	}
	if sig.Summary.UnhealthyCapacity != 4 {
		t.Errorf("UnhealthyCapacity = %d, want 4", sig.Summary.UnhealthyCapacity)
	}
}

func TestDetectGangLockWasteAcrossGangControllers(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	pods := []engine.ResourceDoc{
		// 1. JobSet "llama-pretrain": 2 Running holding 8 GPUs each (16 GPUs) + 2 Pending > 10m -> gang-locked (16 GPUs).
		makeAccelPod("ml-train", "llama-0", "gpu-0", "Running",
			map[string]string{"jobset.sigs.k8s.io/jobset-name": "llama-pretrain"}, nil,
			map[string]any{"nvidia.com/gpu": "8"}, now.Add(-20*time.Minute)),
		makeAccelPod("ml-train", "llama-1", "gpu-1", "Running",
			map[string]string{"jobset.sigs.k8s.io/jobset-name": "llama-pretrain"}, nil,
			map[string]any{"nvidia.com/gpu": "8"}, now.Add(-20*time.Minute)),
		makeAccelPod("ml-train", "llama-2", "", "Pending",
			map[string]string{"jobset.sigs.k8s.io/jobset-name": "llama-pretrain"}, nil,
			map[string]any{"nvidia.com/gpu": "8"}, now.Add(-12*time.Minute)),
		makeAccelPod("ml-train", "llama-3", "", "Pending",
			map[string]string{"jobset.sigs.k8s.io/jobset-name": "llama-pretrain"}, nil,
			map[string]any{"nvidia.com/gpu": "8"}, now.Add(-11*time.Minute)),

		// 2. LeaderWorkerSet "vllm-disagg" group 0: 1 Running holding 4 GPUs + 1 Pending > 8m -> gang-locked (4 GPUs).
		makeAccelPod("serve", "vllm-0", "gpu-2", "Running",
			map[string]string{"leaderworkerset.sigs.k8s.io/name": "vllm-disagg", "leaderworkerset.sigs.k8s.io/group-index": "0"}, nil,
			map[string]any{"nvidia.com/gpu": "4"}, now.Add(-15*time.Minute)),
		makeAccelPod("serve", "vllm-0-1", "", "Pending",
			map[string]string{"leaderworkerset.sigs.k8s.io/name": "vllm-disagg", "leaderworkerset.sigs.k8s.io/group-index": "0"}, nil,
			map[string]any{"nvidia.com/gpu": "4"}, now.Add(-8*time.Minute)),

		// 3. Kueue workload "wl-tpu-1": 1 Running holding 4 TPUs + 1 Failed sibling -> gang-locked (4 TPUs).
		makeAccelPod("ml-train", "kueue-0", "tpu-0", "Running",
			map[string]string{"kueue.x-k8s.io/workload-name": "wl-tpu-1"}, nil,
			map[string]any{"google.com/tpu": "4"}, now.Add(-30*time.Minute)),
		makeAccelPod("ml-train", "kueue-1", "tpu-1", "Failed",
			map[string]string{"kueue.x-k8s.io/workload-name": "wl-tpu-1"}, nil,
			map[string]any{"google.com/tpu": "4"}, now.Add(-30*time.Minute)),

		// 4. StatefulSet "jax-sts": Pending only 2m (< 5m threshold) -> NOT gang-locked.
		makeAccelPod("ml-train", "jax-sts-0", "gpu-3", "Running", nil,
			[]engine.OwnerRef{{Kind: "StatefulSet", Name: "jax-sts", Controller: true}},
			map[string]any{"nvidia.com/gpu": "4"}, now.Add(-10*time.Minute)),
		makeAccelPod("ml-train", "jax-sts-1", "", "Pending", nil,
			[]engine.OwnerRef{{Kind: "StatefulSet", Name: "jax-sts", Controller: true}},
			map[string]any{"nvidia.com/gpu": "4"}, now.Add(-2*time.Minute)),

		// 5. StatefulSet "torch-sts": Pending > 7m via PodScheduled=False condition -> gang-locked (4 GPUs).
		makeAccelPod("ml-train", "torch-sts-0", "gpu-5", "Running", nil,
			[]engine.OwnerRef{{Kind: "StatefulSet", Name: "torch-sts", Controller: true}},
			map[string]any{"nvidia.com/gpu": "4"}, now.Add(-20*time.Minute)),
		{
			APIVersion: "v1",
			Kind:       "Pod",
			Ref:        engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "ml-train", Name: "torch-sts-1"},
			OwnerRefs:  []engine.OwnerRef{{Kind: "StatefulSet", Name: "torch-sts", Controller: true}},
			Raw: map[string]any{
				"spec": map[string]any{
					"containers": []any{
						map[string]any{
							"name":      "worker",
							"resources": map[string]any{"limits": map[string]any{"nvidia.com/gpu": "4"}},
						},
					},
				},
				"status": map[string]any{
					"phase": "Pending",
					"conditions": []any{
						map[string]any{
							"type":               "PodScheduled",
							"status":             "False",
							"lastTransitionTime": now.Add(-7 * time.Minute).Format(time.RFC3339),
						},
					},
				},
			},
		},

		// 6. GKE TPU slice "slice-gang-01": 2 Running pods holding 4 TPUs each (8 TPUs) + 1 Pending > 6m -> gang-locked (8 TPUs).
		makeAccelPod("ml-train", "tpu-gang-0", "tpu-a", "Running",
			map[string]string{"cloud.google.com/gke-tpu-slice": "slice-gang-01"}, nil,
			map[string]any{"google.com/tpu": "4"}, now.Add(-15*time.Minute)),
		makeAccelPod("ml-train", "tpu-gang-1", "tpu-b", "Running",
			map[string]string{"cloud.google.com/gke-tpu-slice": "slice-gang-01"}, nil,
			map[string]any{"google.com/tpu": "4"}, now.Add(-15*time.Minute)),
		makeAccelPod("ml-train", "tpu-gang-2", "", "Pending",
			map[string]string{"cloud.google.com/gke-tpu-slice": "slice-gang-01"}, nil,
			map[string]any{"google.com/tpu": "4"}, now.Add(-6*time.Minute)),

		// 7. Stateless Deployment/ReplicaSet "web-infer": 1 Running + 1 Pending > 20m -> NOT a gang (independent replicas).
		makeAccelPod("serve", "web-infer-0", "gpu-4", "Running", map[string]string{"app": "web-infer"},
			[]engine.OwnerRef{{Kind: "ReplicaSet", Name: "web-infer-abc", Controller: true}},
			map[string]any{"nvidia.com/gpu": "1"}, now.Add(-1*time.Hour)),
		makeAccelPod("serve", "web-infer-1", "", "Pending", map[string]string{"app": "web-infer"},
			[]engine.OwnerRef{{Kind: "ReplicaSet", Name: "web-infer-abc", Controller: true}},
			map[string]any{"nvidia.com/gpu": "1"}, now.Add(-20*time.Minute)),
	}

	groups := signals.DetectGangLockWaste(pods, now, 5*time.Minute)
	if len(groups) != 5 {
		t.Fatalf("DetectGangLockWaste returned %d groups, want 5: %+v", len(groups), groups)
	}
	if groups[0].Kind != "JobSet" || groups[0].Name != "llama-pretrain" || groups[0].HeldDevices != 16 || len(groups[0].PendingPods) != 2 {
		t.Errorf("groups[0] = %+v, want JobSet llama-pretrain holding 16 GPUs with 2 pending", groups[0])
	}
	if groups[1].Kind != "TPUSlice" || groups[1].Name != "slice-gang-01" || groups[1].HeldDevices != 8 || groups[1].AccelKind != engine.AccelGoogleTPU {
		t.Errorf("groups[1] = %+v, want TPUSlice slice-gang-01 holding 8 TPUs", groups[1])
	}

	sig := signals.BuildTierAAcceleratorSignals(nil, pods, engine.AcceleratorSignalsQuery{}, now)
	if sig.Summary.GangLockWastedDevices != 36 {
		t.Errorf("Summary.GangLockWastedDevices = %d, want 36 (16 JobSet + 8 TPUSlice + 4 LWS + 4 Kueue + 4 StatefulSet)", sig.Summary.GangLockWastedDevices)
	}
}

type forbiddenNodesReader struct {
	*fakeClusterReader
}

func (f *forbiddenNodesReader) List(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	if gvr == engine.GVRNodes {
		return nil, engine.ErrForbidden
	}
	return f.fakeClusterReader.List(ctx, gvr, opts)
}

func TestCollectTierAAcceleratorSignalsNodesForbiddenFallbackAndCPUOnly(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	// Scenario 1.4: List(nodes) returns 403 Forbidden; Pod-level demand in ml-train still succeeds.
	base := &fakeClusterReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRPods: {
				makeAccelPod("ml-train", "gpu-0", "node-a", "Running", nil, nil, map[string]any{"nvidia.com/gpu": "1"}, now),
				makeAccelPod("ml-train", "gpu-1", "node-a", "Running", nil, nil, map[string]any{"nvidia.com/gpu": "1"}, now),
				makeAccelPod("ml-train", "gpu-2", "node-b", "Running", nil, nil, map[string]any{"nvidia.com/gpu": "1"}, now),
				makeAccelPod("ml-train", "gpu-3", "node-b", "Running", nil, nil, map[string]any{"nvidia.com/gpu": "1"}, now),
				makeAccelPod("ml-train", "gpu-p0", "", "Pending", nil, nil, map[string]any{"nvidia.com/gpu": "1"}, now),
				makeAccelPod("ml-train", "gpu-p1", "", "Pending", nil, nil, map[string]any{"nvidia.com/gpu": "1"}, now),
			},
		},
	}
	reader := &forbiddenNodesReader{fakeClusterReader: base}

	sig, err := signals.CollectTierAAcceleratorSignals(context.Background(), reader, redact.DefaultScrubber(), engine.AcceleratorSignalsQuery{Namespace: "ml-train"})
	if err != nil {
		t.Fatalf("CollectTierAAcceleratorSignals on 403 nodes must degrade cleanly, got err: %v", err)
	}
	if !sig.Detected {
		t.Fatal("expected Detected=true from pod requests")
	}
	if sig.Summary.TotalRequested != 4 || sig.Summary.PendingRequested != 2 {
		t.Errorf("Req/Pend = %d/%d, want 4/2", sig.Summary.TotalRequested, sig.Summary.PendingRequested)
	}
	if len(sig.DegradedSources) == 0 || !strings.Contains(strings.ToLower(sig.DegradedSources[0]), "nodes") {
		t.Errorf("expected scrubbed nodes RBAC note in DegradedSources, got %v", sig.DegradedSources)
	}

	// CPU-only cluster -> Detected=false, zero DegradedSources.
	cpuReader := &fakeClusterReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRNodes: {
				makeAccelNode("cpu-1", "us-central1-a", nil, map[string]any{"cpu": "8"}, map[string]any{"cpu": "8"}, nil),
			},
			engine.GVRPods: {
				makeAccelPod("prod", "web-0", "cpu-1", "Running", nil, nil, map[string]any{"cpu": "500m"}, now),
			},
		},
	}
	cpuSig, err := signals.CollectTierAAcceleratorSignals(context.Background(), cpuReader, redact.DefaultScrubber(), engine.AcceleratorSignalsQuery{Namespace: "prod"})
	if err != nil {
		t.Fatalf("CPU-only CollectTierAAcceleratorSignals err: %v", err)
	}
	if cpuSig.Detected || len(cpuSig.Nodes) != 0 || len(cpuSig.DegradedSources) != 0 {
		t.Errorf("expected CPU-only Detected=false and empty results, got %+v", cpuSig)
	}

	// Non-forbidden node list error propagates cleanly.
	errReader := &errorNodesReader{fakeClusterReader: cpuReader, err: errors.New("connection refused")}
	if _, err := signals.CollectTierAAcceleratorSignals(context.Background(), errReader, nil, engine.AcceleratorSignalsQuery{}); err == nil {
		t.Fatal("expected non-forbidden nodes error to propagate")
	}
}

type errorNodesReader struct {
	*fakeClusterReader
	err error
}

func (e *errorNodesReader) List(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	if gvr == engine.GVRNodes {
		return nil, e.err
	}
	return e.fakeClusterReader.List(ctx, gvr, opts)
}

func TestClassifyAILogSignalsAllSixCategoriesAndSecretScrubbing(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		line         string
		exitCode     int32
		wantCategory string
		wantSeverity engine.Severity
	}{
		{ //nolint:gosec // redaction fixture with fake secrets
			name:         "cuda_oom_pytorch_with_secrets",
			line:         "torch.cuda.OutOfMemoryError: CUDA out of memory. Tried to allocate 4.00 GiB token=sk-live-secret1234567890 https://user:pass@storage.example.com/ckpt?sig=topsecret99",
			exitCode:     1,
			wantCategory: signals.AILogCategoryCUDAOutOfMemory,
			wantSeverity: engine.SeverityCritical,
		},
		{
			name:         "cuda_oom_rocm_hip",
			line:         "RuntimeError: HIP out of memory on MI300X Authorization: Bearer rocm_secret_token_99887766",
			exitCode:     1,
			wantCategory: signals.AILogCategoryCUDAOutOfMemory,
			wantSeverity: engine.SeverityCritical,
		},
		{
			name:         "nccl_timeout_watchdog",
			line:         "NCCL WARN Watchdog caught collective operation timeout: WorkNCCL(SeqNum=42) password=nccl_leak_pass",
			exitCode:     1,
			wantCategory: signals.AILogCategoryNCCLTimeout,
			wantSeverity: engine.SeverityCritical,
		},
		{
			name:         "xla_hbm_oom",
			line:         "jaxlib.xla_extension.XlaRuntimeError: RESOURCE_EXHAUSTED: Out of memory in HBM while allocating 12GiB api_key=sk-proj-abc12345678901234567890",
			exitCode:     134,
			wantCategory: signals.AILogCategoryXLAHBMOutOfMemory,
			wantSeverity: engine.SeverityCritical,
		},
		{
			name:         "libtpu_init_crash_lockfile",
			line:         "RuntimeError: Failed to acquire /tmp/libtpu_lockfile; TPU already in use by pid 123 client_secret=tpu_secret_xyz",
			exitCode:     1,
			wantCategory: signals.AILogCategoryLibTPUInitCrash,
			wantSeverity: engine.SeverityCritical,
		},
		{
			name:         "ici_megascale_timeout",
			line:         "Megascale heartbeat timed out on host slice-01: DEADLINE_EXCEEDED collective all-reduce https://svc:superpass@gcs.internal/tpu?token=tok123",
			exitCode:     1,
			wantCategory: signals.AILogCategoryICIMegascaleTimeout,
			wantSeverity: engine.SeverityCritical,
		},
		{ //nolint:gosec // redaction fixture with fake secrets
			name:         "orbax_checkpoint_stall",
			line:         "WARNING orbax AsyncCheckpointer wait_until_finished timed out saving step 4000 to https://admin:secretpw@bucket.internal/ckpt?auth=leak",
			exitCode:     0,
			wantCategory: signals.AILogCategoryOrbaxCheckpointStall,
			wantSeverity: engine.SeverityWarning,
		},
	}

	leakedSecrets := []string{
		"sk-live-secret1234567890",
		"topsecret99",
		"user:pass@",
		"rocm_secret_token_99887766",
		"nccl_leak_pass",
		"sk-proj-abc12345678901234567890",
		"tpu_secret_xyz",
		"svc:superpass@",
		"tok123",
		"admin:secretpw@",
		"auth=leak",
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Pass nil scrubber on half the cases to verify DefaultScrubber fallback always runs.
			var sc *redact.Scrubber
			if tc.exitCode != 134 {
				sc = redact.DefaultScrubber()
			}
			got := signals.ClassifyAILogLine(tc.line, sc, tc.exitCode)
			if len(got) == 0 {
				t.Fatalf("ClassifyAILogLine returned 0 signals for %q", tc.line)
			}
			found := false
			for _, s := range got {
				if s.Category == tc.wantCategory {
					found = true
					if s.Severity != tc.wantSeverity {
						t.Errorf("Severity = %q, want %q", s.Severity, tc.wantSeverity)
					}
					if s.Count != 1 {
						t.Errorf("Count = %d, want 1", s.Count)
					}
					if s.ExitCode != tc.exitCode {
						t.Errorf("ExitCode = %d, want %d", s.ExitCode, tc.exitCode)
					}
					if s.Sample == "" {
						t.Errorf("expected non-empty scrubbed Sample")
					}
				}
				for _, secret := range leakedSecrets {
					if strings.Contains(s.Sample, secret) {
						t.Fatalf("AILogSignal.Sample leaked secret %q: %s", secret, s.Sample)
					}
				}
			}
			if !found {
				t.Errorf("category %q not found in %+v", tc.wantCategory, got)
			}
		})
	}

	// Normal non-AI logs must emit 0 AI signals.
	normalLines := []string{
		"INFO GET /healthz status=200 latency_ms=12",
		"ERROR POST /checkout status=503 upstream connection refused",
		"WARN pod restarted due to readiness probe timeout",
	}
	if got := signals.ClassifyAILogLines(normalLines, redact.DefaultScrubber(), 0); len(got) != 0 {
		t.Fatalf("expected 0 AI signals for normal HTTP logs, got %+v", got)
	}
}

func TestClassifyAILogStreamEventsAndExtractLogMetricsWithAI(t *testing.T) {
	t.Parallel()

	rawStream := strings.Join([]string{
		"INFO step=100 loss=1.42",
		"torch.cuda.OutOfMemoryError: CUDA out of memory token=sk-live-secret1234567890",
		"torch.cuda.OutOfMemoryError: CUDA out of memory https://user:pass@storage.example.com/ckpt?sig=bad",
		"NCCL WARN Watchdog caught collective operation timeout",
	}, "\n")

	streamSigs, err := signals.ClassifyAILogStream(strings.NewReader(rawStream), nil, 1, 100)
	if err != nil {
		t.Fatalf("ClassifyAILogStream: %v", err)
	}
	if len(streamSigs) != 2 {
		t.Fatalf("expected 2 aggregated categories, got %+v", streamSigs)
	}
	if streamSigs[0].Category != signals.AILogCategoryCUDAOutOfMemory || streamSigs[0].Count != 2 {
		t.Errorf("streamSigs[0] = %+v, want cuda_oom count=2", streamSigs[0])
	}
	if streamSigs[1].Category != signals.AILogCategoryNCCLTimeout || streamSigs[1].Count != 1 {
		t.Errorf("streamSigs[1] = %+v, want nccl_timeout count=1", streamSigs[1])
	}
	for _, s := range streamSigs {
		if strings.Contains(s.Sample, "sk-live-secret1234567890") || strings.Contains(s.Sample, "user:pass") {
			t.Fatalf("stream sample leaked secret: %s", s.Sample)
		}
	}

	// K8s Events classification (weighted by event count + scrubbed).
	events := []engine.ResourceDoc{
		{
			APIVersion: "v1",
			Kind:       "Event",
			Ref:        engine.ResourceRef{Version: "v1", Resource: "events", Namespace: "ml-train", Name: "ev-1"},
			Raw: map[string]any{
				"reason":  "BackOff",
				"message": "XlaRuntimeError: RESOURCE_EXHAUSTED: Out of memory in HBM token=evt_secret_value_12345",
				"count":   int64(3),
			},
		},
		{
			APIVersion: "v1",
			Kind:       "Event",
			Ref:        engine.ResourceRef{Version: "v1", Resource: "events", Namespace: "ml-train", Name: "ev-2"},
			Raw: map[string]any{
				"reason":  "Unhealthy",
				"message": "Readiness probe failed: HTTP 503",
				"count":   int64(2),
			},
		},
	}
	evSigs := signals.ClassifyAIEvents(events, redact.DefaultScrubber())
	if len(evSigs) != 1 || evSigs[0].Category != signals.AILogCategoryXLAHBMOutOfMemory || evSigs[0].Count != 3 {
		t.Fatalf("unexpected ClassifyAIEvents result: %+v", evSigs)
	}
	if strings.Contains(evSigs[0].Sample, "evt_secret_value_12345") {
		t.Fatalf("event sample leaked secret: %s", evSigs[0].Sample)
	}

	// ExtractLogMetricsWithAI scrubs URLs + tokens before LogSamples and AILogSignals.
	logRep, samples, aiSigs, err := signals.ExtractLogMetricsWithAI(
		strings.NewReader(rawStream),
		redact.DefaultScrubber(),
		engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "ml-train", Name: "train-0"},
		5.0,
		1,
	)
	if err != nil {
		t.Fatalf("ExtractLogMetricsWithAI: %v", err)
	}
	if logRep.ErrorLines != 3 || len(samples) != 3 || len(aiSigs) != 2 {
		t.Fatalf("unexpected ExtractLogMetricsWithAI: errLines=%d samples=%d aiSigs=%+v", logRep.ErrorLines, len(samples), aiSigs)
	}
	for _, s := range samples {
		if strings.Contains(s, "sk-live-secret1234567890") || strings.Contains(s, "user:pass") || strings.Contains(s, "sig=bad") {
			t.Fatalf("LogSamples leaked secret/URL creds: %s", s)
		}
	}

	// MergeAILogSignals merges across pods and events.
	merged := signals.MergeAILogSignals(streamSigs, evSigs)
	if len(merged) != 3 {
		t.Fatalf("expected 3 merged categories, got %+v", merged)
	}
}

type accelTelemetryFakeReader struct {
	*fakeClusterReader
	mu       sync.Mutex
	queries  []engine.AcceleratorSignalsQuery
	accelSig *engine.AcceleratorSignals
	accelErr error
}

func (a *accelTelemetryFakeReader) AcceleratorSignals(_ context.Context, q engine.AcceleratorSignalsQuery) (*engine.AcceleratorSignals, error) {
	a.mu.Lock()
	a.queries = append(a.queries, q)
	sig, err := a.accelSig, a.accelErr
	a.mu.Unlock()
	return sig, err
}

func (a *accelTelemetryFakeReader) recordedQueries() []engine.AcceleratorSignalsQuery {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]engine.AcceleratorSignalsQuery, len(a.queries))
	copy(out, a.queries)
	return out
}

func TestAnalyzeWorkloadAcceleratorSignalsEnrichmentAndScrubbing(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	rawProviderSig := &engine.AcceleratorSignals{
		Detected:  true,
		Timestamp: now,
		Namespace: "serve",
		Source:    "dcgm-proxy token=src_secret_999",
		Summary: engine.AcceleratorFleetSummary{
			TotalCapacity:        8,
			TotalAllocatable:     8,
			TotalRequested:       4,
			ActiveXIDErrors:      1,
			ECCDoubleBitErrors:   2,
			ThermalThrottleCount: 1,
			UtilizationAvailable: true,
			AvgComputeUtilPct:    91.5,
			AvgMemoryUtilPct:     88.0,
			ByKind: map[engine.AcceleratorKind]engine.AcceleratorKindTotals{
				engine.AccelNVIDIAGPU: {Capacity: 8, Allocatable: 8, Requested: 4, Models: []string{"H100 token=model_leak_1"}},
			},
		},
		Nodes: []engine.AcceleratorNodeSummary{
			{ //nolint:gosec // redaction fixture with fake secrets
				Name:                 "gpu-node-1",
				Kind:                 engine.AccelNVIDIAGPU,
				Model:                "NVIDIA-H100-80GB-HBM3",
				Capacity:             8,
				Allocatable:          8,
				Requested:            4,
				Ready:                true,
				UtilizationAvailable: true,
				ComputeUtilPct:       91.5,
				MemoryUtilPct:        88.0,
				HealthSummary:        "XID 79 https://admin:pw@prom.internal/metrics?key=secret_k",
			},
		},
		TPUSlices: []engine.TPUSliceSummary{
			{
				Slice:              "slice-1",
				Status:             "HEALTHY",
				DutyCycleAvailable: false,
				AvgDutyCyclePct:    42.0, // must be zeroed when DutyCycleAvailable=false
			},
		},
		Devices: []engine.AcceleratorDeviceTelemetry{
			{
				Node:            "gpu-node-1",
				Namespace:       "serve",
				Pod:             "vllm-llama-0",
				Kind:            engine.AccelNVIDIAGPU,
				XIDError:        79,
				ECCDBECount:     2,
				ThrottleReasons: []string{"HW_THERMAL_SLOWDOWN password=dev_pass"},
				Source:          "dcgm-proxy",
			},
		},
		Inference: []engine.InferenceServingMetrics{
			{
				Namespace:        "serve",
				Pod:              "vllm-llama-0",
				Runtime:          "vllm",
				Available:        true,
				KVCacheUsagePct:  94.0,
				RequestsRunning:  12,
				RequestsWaiting:  35,
				PreemptionsTotal: 4,
				TTFTP95Ms:        420.0,
			},
		},
		DegradedSources: []string{
			"partial scrape https://admin:pw@prom.internal/metrics?token=deg_tok_123",
		},
	}

	base := &fakeClusterReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRDeployments: {
				{
					APIVersion: "apps/v1",
					Kind:       "Deployment",
					Ref:        engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "serve", Name: "vllm-llama"},
					Raw: map[string]any{
						"spec": map[string]any{
							"selector": map[string]any{"matchLabels": map[string]any{"app": "vllm-llama"}},
						},
					},
				},
			},
			engine.GVRPods: {
				{
					APIVersion: "v1",
					Kind:       "Pod",
					Ref:        engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "serve", Name: "vllm-llama-0"},
					Labels:     map[string]string{"app": "vllm-llama"},
					Raw: map[string]any{
						"spec": map[string]any{
							"nodeName": "gpu-node-1",
							"containers": []any{
								map[string]any{
									"name": "vllm",
									"resources": map[string]any{
										"limits": map[string]any{"nvidia.com/gpu": "4"},
									},
								},
							},
						},
						"status": map[string]any{
							"phase": "Running",
							"containerStatuses": []any{
								map[string]any{
									"name":         "vllm",
									"restartCount": int64(2),
									"lastState": map[string]any{
										"terminated": map[string]any{
											"exitCode":   int64(1),
											"reason":     "Error",
											"finishedAt": now.Add(-5 * time.Minute).Format(time.RFC3339),
										},
									},
								},
							},
						},
					},
				},
			},
			engine.GVREvents: {
				{
					APIVersion: "v1",
					Kind:       "Event",
					Ref:        engine.ResourceRef{Version: "v1", Resource: "events", Namespace: "serve", Name: "ev-nccl"},
					Raw: map[string]any{
						"reason":         "Warning",
						"message":        "NCCL WARN Watchdog caught collective operation timeout token=ev_secret_888",
						"count":          int64(2),
						"involvedObject": map[string]any{"kind": "Pod", "name": "vllm-llama-0"},
					},
				},
			},
		},
		metrics: &engine.MetricsSnapshot{Available: true},
		logs: map[string]string{ //nolint:gosec // redaction fixture with fake secrets
			"serve/vllm-llama-0": "torch.cuda.OutOfMemoryError: CUDA out of memory token=sk-live-secret1234567890 https://user:pass@storage.example.com/ckpt\n",
		},
	}

	prov := &accelTelemetryFakeReader{fakeClusterReader: base, accelSig: rawProviderSig}
	// Wrap in SnapshotCacheReader to verify engine.AsAcceleratorTelemetryProvider unwrapping.
	wrapped := engine.NewSnapshotCacheReader(prov)
	rep, err := signals.NewCollector(wrapped, redact.DefaultScrubber()).AnalyzeWorkload(context.Background(), "serve", "vllm-llama")
	if err != nil {
		t.Fatalf("AnalyzeWorkload: %v", err)
	}

	qs := prov.recordedQueries()
	if len(qs) != 1 {
		t.Fatalf("AcceleratorSignals called %d times, want 1", len(qs))
	}
	if qs[0].Namespace != "serve" || qs[0].Workload != "vllm-llama" || !qs[0].IncludeTierB {
		t.Errorf("unexpected query: %+v", qs[0])
	}
	if len(qs[0].NodeNames) != 1 || qs[0].NodeNames[0] != "gpu-node-1" || len(qs[0].PodNames) != 1 || qs[0].PodNames[0] != "vllm-llama-0" {
		t.Errorf("unexpected node/pod scoping: %+v", qs[0])
	}

	if rep.AcceleratorSignals == nil || !rep.AcceleratorSignals.Detected {
		t.Fatalf("expected detected AcceleratorSignals on report, got %+v", rep.AcceleratorSignals)
	}
	if rep.AcceleratorSignals.TPUSlices[0].AvgDutyCyclePct != 0 {
		t.Errorf("unavailable TPU duty cycle must be zeroed, got %.1f", rep.AcceleratorSignals.TPUSlices[0].AvgDutyCyclePct)
	}
	if len(rep.AILogSignals) != 2 {
		t.Fatalf("expected 2 AI log/event signals (cuda_oom + nccl_timeout), got %+v", rep.AILogSignals)
	}
	// Verify cuda_oom captured exit code 1 from pod containerStatuses.
	foundCUDA := false
	for _, s := range rep.AILogSignals {
		if s.Category == signals.AILogCategoryCUDAOutOfMemory {
			foundCUDA = true
			if s.ExitCode != 1 {
				t.Errorf("cuda_oom ExitCode = %d, want 1", s.ExitCode)
			}
		}
	}
	if !foundCUDA {
		t.Errorf("missing cuda_oom in rep.AILogSignals: %+v", rep.AILogSignals)
	}

	// Verify ZERO secret leakage across every field AND zero in-place mutation of provider struct.
	secrets := []string{
		"src_secret_999",
		"model_leak_1",
		"admin:pw@",
		"secret_k",
		"dev_pass",
		"deg_tok_123",
		"ev_secret_888",
		"sk-live-secret1234567890",
		"user:pass@",
	}
	checkNoSecrets := func(field, val string) {
		for _, sec := range secrets {
			if strings.Contains(val, sec) {
				t.Fatalf("%s leaked secret %q: %s", field, sec, val)
			}
		}
	}
	checkNoSecrets("Source", rep.AcceleratorSignals.Source)
	checkNoSecrets("Node.HealthSummary", rep.AcceleratorSignals.Nodes[0].HealthSummary)
	checkNoSecrets("Device.ThrottleReasons", strings.Join(rep.AcceleratorSignals.Devices[0].ThrottleReasons, ","))
	checkNoSecrets("Summary.ByKind.Models", strings.Join(rep.AcceleratorSignals.Summary.ByKind[engine.AccelNVIDIAGPU].Models, ","))
	for _, ds := range rep.DegradedSources {
		checkNoSecrets("DegradedSources", ds)
	}
	for _, s := range rep.AILogSignals {
		checkNoSecrets("AILogSignals.Sample", s.Sample)
	}
	for _, s := range rep.LogSamples {
		checkNoSecrets("LogSamples", s)
	}
	if !strings.Contains(rawProviderSig.Source, "src_secret_999") {
		t.Errorf("Collector mutated provider AcceleratorSignals in place")
	}

	for _, wantSub := range []string{"GPU XID", "ECC DBE", "LLM KV-cache 94%", "cuda_oom"} {
		if !strings.Contains(rep.Summary, wantSub) {
			t.Errorf("Summary %q missing %q", rep.Summary, wantSub)
		}
	}
}

func TestAnalyzeWorkloadAcceleratorTierCAndZeroCPUOnlyRegression(t *testing.T) {
	t.Parallel()

	// 1. Tier-C Autopilot fallback: UtilizationAvailable=false zeros stale percentages & preserves GMP hint.
	tierCBase := &fakeClusterReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRPods: {
				makeAccelPod("serve", "vllm-0", "gpu-1", "Running", map[string]string{"app": "vllm"}, nil, map[string]any{"nvidia.com/gpu": "1"}, time.Now().UTC()),
			},
		},
		metrics: &engine.MetricsSnapshot{Available: true},
		logs:    map[string]string{"serve/vllm-0": "INFO server ready\n"},
	}
	tierCProv := &accelTelemetryFakeReader{
		fakeClusterReader: tierCBase,
		accelSig: &engine.AcceleratorSignals{
			Detected: true,
			Source:   "gmp-mcp-recommended",
			Summary: engine.AcceleratorFleetSummary{
				TotalCapacity:        1,
				TotalAllocatable:     1,
				TotalRequested:       1,
				UtilizationAvailable: false,
				AvgComputeUtilPct:    55.0, // stale value must be cleared when UtilizationAvailable=false
				AvgMemoryUtilPct:     44.0,
			},
			DegradedSources: []string{"pods/proxy denied (Autopilot RBAC); use MCPPresetPrometheus for kubernetes.io/container/accelerator/*"},
		},
	}
	rep, err := signals.NewCollector(tierCProv, redact.DefaultScrubber()).AnalyzeWorkload(context.Background(), "serve", "vllm")
	if err != nil {
		t.Fatalf("AnalyzeWorkload Tier-C: %v", err)
	}
	if rep.AcceleratorSignals == nil || rep.AcceleratorSignals.Summary.UtilizationAvailable || rep.AcceleratorSignals.Summary.AvgComputeUtilPct != 0 || rep.AcceleratorSignals.Summary.AvgMemoryUtilPct != 0 {
		t.Fatalf("Tier-C must zero unavailable util percentages: %+v", rep.AcceleratorSignals)
	}
	if len(rep.DegradedSources) != 1 || !strings.Contains(rep.DegradedSources[0], "MCPPresetPrometheus") {
		t.Fatalf("expected GMP MCP hint in DegradedSources, got %v", rep.DegradedSources)
	}

	// 2. CPU-only cluster with AcceleratorTelemetryProvider returning Detected=false -> nil AcceleratorSignals, 0 degraded warnings.
	cpuBase := &fakeClusterReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRPods: {
				makeAccelPod("prod", "web-0", "cpu-1", "Running", map[string]string{"app": "web"}, nil, map[string]any{"cpu": "500m"}, time.Now().UTC()),
			},
		},
		metrics: &engine.MetricsSnapshot{Available: true},
		logs:    map[string]string{"prod/web-0": "INFO GET / status=200\n"},
	}
	cpuProv := &accelTelemetryFakeReader{
		fakeClusterReader: cpuBase,
		accelSig:          &engine.AcceleratorSignals{Detected: false, Source: "control-plane-only"},
	}
	cpuRep, err := signals.NewCollector(cpuProv, nil).AnalyzeWorkload(context.Background(), "prod", "web")
	if err != nil {
		t.Fatalf("AnalyzeWorkload CPU-only: %v", err)
	}
	if cpuRep.AcceleratorSignals != nil || len(cpuRep.AILogSignals) != 0 || len(cpuRep.DegradedSources) != 0 {
		t.Fatalf("CPU-only workload must have nil AcceleratorSignals, 0 AILogSignals, 0 DegradedSources: %+v", cpuRep)
	}
	if !strings.Contains(cpuRep.Summary, "healthy") {
		t.Errorf("CPU-only Summary = %q, want healthy", cpuRep.Summary)
	}

	// 3. Provider error on CPU-only workload -> zero degraded warning.
	cpuErrProv := &accelTelemetryFakeReader{
		fakeClusterReader: cpuBase,
		accelErr:          errors.New("transient accel probe error"),
	}
	cpuErrRep, err := signals.NewCollector(cpuErrProv, nil).AnalyzeWorkload(context.Background(), "prod", "web")
	if err != nil {
		t.Fatalf("AnalyzeWorkload CPU-only provider err: %v", err)
	}
	if cpuErrRep.AcceleratorSignals != nil || len(cpuErrRep.DegradedSources) != 0 {
		t.Fatalf("CPU-only workload must suppress accel provider degraded warnings: sig=%+v deg=%v", cpuErrRep.AcceleratorSignals, cpuErrRep.DegradedSources)
	}

	// 4. Provider error on GPU-requesting workload -> scrubbed degraded warning, no crash.
	gpuErrProv := &accelTelemetryFakeReader{
		fakeClusterReader: tierCBase,
		accelErr:          errors.New("dcgm scrape failed https://admin:pw@10.0.0.5:9400/metrics?token=bad"),
	}
	gpuErrRep, err := signals.NewCollector(gpuErrProv, redact.DefaultScrubber()).AnalyzeWorkload(context.Background(), "serve", "vllm")
	if err != nil {
		t.Fatalf("AnalyzeWorkload GPU provider err: %v", err)
	}
	if len(gpuErrRep.DegradedSources) == 0 || strings.Contains(gpuErrRep.DegradedSources[0], "admin:pw") || strings.Contains(gpuErrRep.DegradedSources[0], "token=bad") {
		t.Fatalf("expected scrubbed degraded source on GPU provider error, got %v", gpuErrRep.DegradedSources)
	}

	// 5. Plain ClusterReader without AcceleratorTelemetryProvider -> zero degraded warning, while AI log classifiers still work!
	plainGPUReader := &fakeClusterReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRPods: {
				makeAccelPod("ml", "llama-train-0", "gpu-0", "Running",
					map[string]string{"jobset.sigs.k8s.io/jobset-name": "llama-train"}, nil,
					map[string]any{"nvidia.com/gpu": "8"}, time.Now().UTC()),
			},
		},
		metrics: &engine.MetricsSnapshot{Available: true},
		logs: map[string]string{
			"ml/llama-train-0": "RuntimeError: Failed to acquire /tmp/libtpu_lockfile\n",
		},
	}
	plainRep, err := signals.NewCollector(plainGPUReader, redact.DefaultScrubber()).AnalyzeWorkload(context.Background(), "ml", "llama-train")
	if err != nil {
		t.Fatalf("AnalyzeWorkload plain reader: %v", err)
	}
	if plainRep.AcceleratorSignals != nil || len(plainRep.DegradedSources) != 0 {
		t.Fatalf("plain reader without AcceleratorTelemetryProvider must add zero degraded warnings: sig=%+v deg=%v", plainRep.AcceleratorSignals, plainRep.DegradedSources)
	}
	if len(plainRep.AILogSignals) != 1 || plainRep.AILogSignals[0].Category != signals.AILogCategoryLibTPUInitCrash {
		t.Fatalf("expected AILogSignals on plain reader via JobSet pod match, got %+v", plainRep.AILogSignals)
	}
}

func TestExtractPodAcceleratorRequestsAndMultiMIGEdgeCases(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()
	// Pod with sidecar initContainer (Always) + sequential initContainer + regular container + DRA resourceClaims.
	pod := engine.ResourceDoc{
		APIVersion: "v1",
		Kind:       "Pod",
		Ref:        engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "ml", Name: "dra-gpu-0"},
		Raw: map[string]any{
			"spec": map[string]any{
				"initContainers": []any{
					map[string]any{
						"name":      "prep",
						"resources": map[string]any{"limits": map[string]any{"nvidia.com/gpu": "1"}},
					},
					map[string]any{
						"name":          "sidecar-gpu",
						"restartPolicy": "Always",
						"resources":     map[string]any{"limits": map[string]any{"nvidia.com/gpu": "1"}},
					},
				},
				"containers": []any{
					map[string]any{
						"name":      "trainer",
						"resources": map[string]any{"limits": map[string]any{"nvidia.com/gpu": "2"}},
					},
				},
				"resourceClaims": []any{
					map[string]any{"name": "gpu-claim", "resourceClaimName": "h100-claim-0"},
				},
			},
		},
	}
	demand := signals.ExtractPodAcceleratorRequests(pod)
	if !demand.HasAccelerators() || demand.ByKind[engine.AccelNVIDIAGPU] != 3 || len(demand.ResourceClaims) != 1 || demand.ResourceClaims[0] != "h100-claim-0" {
		t.Fatalf("unexpected ExtractPodAcceleratorRequests: %+v", demand)
	}

	// Multi-MIG node combines multiple nvidia.com/mig-* profiles cleanly.
	migNode := makeAccelNode("mig-multi", "us-central1-a", nil,
		map[string]any{"nvidia.com/mig-3g.40gb": "2", "nvidia.com/mig-1g.10gb": "3"},
		map[string]any{"nvidia.com/mig-3g.40gb": "2", "nvidia.com/mig-1g.10gb": "3"},
		nil)
	sig := signals.BuildTierAAcceleratorSignals([]engine.ResourceDoc{migNode}, nil, engine.AcceleratorSignalsQuery{}, now)
	if !sig.Detected || len(sig.Nodes) != 1 || sig.Nodes[0].Capacity != 5 || sig.Nodes[0].MIGProfiles["3g.40gb"] != 2 || sig.Nodes[0].MIGProfiles["1g.10gb"] != 3 {
		t.Fatalf("unexpected multi-MIG node summary: %+v", sig.Nodes)
	}
}
