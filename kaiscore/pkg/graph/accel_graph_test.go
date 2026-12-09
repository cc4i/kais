package graph_test

import (
	"context"
	"sync"
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/graph"
)

type trackingAccelGraphReader struct {
	graphFakeReader
	caps engine.ServerCapabilities

	mu           sync.Mutex
	listedGVRs   []engine.GVR
	prefRequests [][]engine.GVR
}

func (r *trackingAccelGraphReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	cp := r.caps
	return &cp, nil
}

func (r *trackingAccelGraphReader) PreferredGVR(ctx context.Context, candidates ...engine.GVR) (engine.GVR, bool, error) {
	r.mu.Lock()
	r.prefRequests = append(r.prefRequests, append([]engine.GVR(nil), candidates...))
	r.mu.Unlock()
	return r.graphFakeReader.PreferredGVR(ctx, candidates...)
}

func (r *trackingAccelGraphReader) List(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	r.mu.Lock()
	r.listedGVRs = append(r.listedGVRs, gvr)
	r.mu.Unlock()
	return r.graphFakeReader.List(ctx, gvr, opts)
}

func TestGraphCPUOnlyMakesZeroExtraAICRDCalls(t *testing.T) {
	t.Parallel()

	reader := &trackingAccelGraphReader{
		graphFakeReader: graphFakeReader{
			docs: map[engine.GVR][]engine.ResourceDoc{
				engine.GVRPods: {{Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "web-0"}}},
			},
		},
		caps: engine.ServerCapabilities{EndpointSlices: true},
	}

	g, err := graph.NewBuilder(reader).Build(context.Background(), "prod")
	if err != nil {
		t.Fatalf("Build failed: %v", err)
	}

	aiGroups := map[string]bool{
		"resource.k8s.io":               true,
		"kueue.x-k8s.io":                true,
		"jobset.x-k8s.io":               true,
		"leaderworkerset.x-k8s.io":      true,
		"autoscaling.x-k8s.io":          true,
		"inference.networking.k8s.io":   true,
		"inference.networking.x-k8s.io": true,
	}
	for _, gvr := range reader.listedGVRs {
		if aiGroups[gvr.Group] {
			t.Errorf("CPU-only Build unexpectedly listed AI CRD GVR %s", gvr)
		}
	}
	for _, grp := range reader.prefRequests {
		for _, c := range grp {
			if aiGroups[c.Group] {
				t.Errorf("CPU-only Build unexpectedly probed PreferredGVR for AI CRD %s", c)
			}
		}
	}

	ov := g.AcceleratorOverview("prod")
	if ov == nil || len(ov.Nodes) != 0 {
		t.Fatalf("CPU-only AcceleratorOverview expected 0 nodes, got %+v", ov)
	}
}

func TestGraphAcceleratorEdgesAndOverview(t *testing.T) {
	t.Parallel()

	reader := &trackingAccelGraphReader{
		caps: engine.ServerCapabilities{
			EndpointSlices:      true,
			DRA:                 true,
			Kueue:               true,
			JobSet:              true,
			LeaderWorkerSet:     true,
			ProvisioningRequest: true,
			InferenceExtension:  true,
		},
		graphFakeReader: graphFakeReader{
			docs: map[engine.GVR][]engine.ResourceDoc{
				engine.GVRJobSets: {
					{
						Kind: "JobSet",
						Ref:  engine.ResourceRef{Group: "jobset.x-k8s.io", Version: "v1alpha2", Resource: "jobsets", Namespace: "ml", Name: "llama-pretrain"},
					},
				},
				engine.GVRJobs: {
					{
						Kind:      "Job",
						Ref:       engine.ResourceRef{Group: "batch", Version: "v1", Resource: "jobs", Namespace: "ml", Name: "llama-pretrain-workers-0"},
						OwnerRefs: []engine.OwnerRef{{Kind: "JobSet", Name: "llama-pretrain", Controller: true}},
					},
				},
				engine.GVRLeaderWorkerSets: {
					{
						Kind: "LeaderWorkerSet",
						Ref:  engine.ResourceRef{Group: "leaderworkerset.x-k8s.io", Version: "v1", Resource: "leaderworkersets", Namespace: "ml", Name: "deepseek-lws"},
					},
				},
				engine.GVRStatefulSets: {
					{
						Kind:      "StatefulSet",
						Ref:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "statefulsets", Namespace: "ml", Name: "deepseek-lws-0"},
						OwnerRefs: []engine.OwnerRef{{Kind: "LeaderWorkerSet", Name: "deepseek-lws", Controller: true}},
					},
				},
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
								"capacity":   map[string]any{"google.com/tpu": "4"},
								"conditions": []any{map[string]any{"type": "Ready", "status": "True"}},
							},
						},
					},
					{
						Kind: "Node",
						Ref:  engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "gpu-host-0"},
						Raw: map[string]any{
							"status": map[string]any{
								"capacity":   map[string]any{"nvidia.com/gpu": "8"},
								"conditions": []any{map[string]any{"type": "Ready", "status": "True"}},
							},
						},
					},
				},
				engine.GVRPods: {
					{
						Kind:      "Pod",
						Ref:       engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "ml", Name: "llama-worker-0"},
						OwnerRefs: []engine.OwnerRef{{Kind: "Job", Name: "llama-pretrain-workers-0", Controller: true}},
						Raw: map[string]any{
							"spec": map[string]any{
								"nodeName": "tpu-host-0",
								"resourceClaims": []any{
									map[string]any{"name": "gpu", "resourceClaimName": "claim-h100"},
								},
							},
						},
					},
					{
						Kind:      "Pod",
						Ref:       engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "ml", Name: "vllm-0"},
						Labels:    map[string]string{"app": "vllm"},
						OwnerRefs: []engine.OwnerRef{{Kind: "StatefulSet", Name: "deepseek-lws-0", Controller: true}},
						Raw: map[string]any{
							"spec":   map[string]any{"nodeName": "gpu-host-0"},
							"status": map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "False"}}},
						},
					},
				},
				engine.GVRResourceClaims: {
					{
						Kind: "ResourceClaim",
						Ref:  engine.ResourceRef{Group: "resource.k8s.io", Version: "v1", Resource: "resourceclaims", Namespace: "ml", Name: "claim-h100"},
						Raw: map[string]any{
							"spec": map[string]any{
								"devices": map[string]any{
									"requests": []any{map[string]any{"name": "gpu", "exact": map[string]any{"deviceClassName": "missing-class"}}},
								},
							},
							"status": map[string]any{
								"allocation": map[string]any{
									"devices": map[string]any{
										"results": []any{map[string]any{"driver": "gpu.nvidia.com", "pool": "gpu-host-0"}},
									},
								},
							},
						},
					},
				},
				engine.GVRResourceSlices: {
					{
						Kind: "ResourceSlice",
						Ref:  engine.ResourceRef{Group: "resource.k8s.io", Version: "v1", Resource: "resourceslices", Name: "slice-gpu-host-0"},
						Raw: map[string]any{
							"spec": map[string]any{
								"nodeName": "gpu-host-0",
								"driver":   "gpu.nvidia.com",
								"pool":     map[string]any{"name": "gpu-host-0"},
								"devices":  []any{map[string]any{"name": "gpu-0"}},
							},
						},
					},
				},
				engine.GVRClusterQueues: {
					{Kind: "ClusterQueue", Ref: engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "clusterqueues", Name: "cq-ai"}},
				},
				engine.GVRLocalQueues: {
					{
						Kind: "LocalQueue",
						Ref:  engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "localqueues", Namespace: "ml", Name: "lq-train"},
						Raw:  map[string]any{"spec": map[string]any{"clusterQueue": "cq-ai"}},
					},
				},
				engine.GVRKueueWorkloads: {
					{
						Kind:      "Workload",
						Ref:       engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "workloads", Namespace: "ml", Name: "wl-llama"},
						OwnerRefs: []engine.OwnerRef{{Kind: "JobSet", Name: "llama-pretrain", Controller: true}},
						Raw: map[string]any{
							"spec": map[string]any{"queueName": "lq-train"},
							"status": map[string]any{
								"conditions": []any{map[string]any{"type": "Admitted", "status": "False"}},
							},
						},
					},
				},
				engine.GVRProvisioningRequests: {
					{
						Kind:      "ProvisioningRequest",
						Ref:       engine.ResourceRef{Group: "autoscaling.x-k8s.io", Version: "v1beta1", Resource: "provisioningrequests", Namespace: "ml", Name: "wl-llama-prov"},
						OwnerRefs: []engine.OwnerRef{{Kind: "Workload", Name: "wl-llama"}},
						Raw: map[string]any{
							"status": map[string]any{
								"conditions": []any{map[string]any{"type": "Failed", "status": "True"}},
							},
						},
					},
				},
				engine.GVRHTTPRoutes: {
					{
						Kind: "HTTPRoute",
						Ref:  engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes", Namespace: "ml", Name: "llm-route"},
						Raw: map[string]any{
							"spec": map[string]any{
								"rules": []any{map[string]any{
									"backendRefs": []any{map[string]any{
										"group": "inference.networking.k8s.io",
										"kind":  "InferencePool",
										"name":  "vllm-pool",
									}},
								}},
							},
						},
					},
				},
				engine.GVRInferencePools: {
					{
						Kind: "InferencePool",
						Ref:  engine.ResourceRef{Group: "inference.networking.k8s.io", Version: "v1", Resource: "inferencepools", Namespace: "ml", Name: "vllm-pool"},
						Raw: map[string]any{
							"spec": map[string]any{
								"selector":          map[string]any{"matchLabels": map[string]any{"app": "vllm"}},
								"endpointPickerRef": map[string]any{"name": "vllm-epp"},
							},
						},
					},
				},
				engine.GVRServices: {
					{Kind: "Service", Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "ml", Name: "vllm-epp"}},
				},
				engine.GVRInferenceModelsV1Alpha2: {
					{
						Kind: "InferenceModel",
						Ref:  engine.ResourceRef{Group: "inference.networking.x-k8s.io", Version: "v1alpha2", Resource: "inferencemodels", Namespace: "ml", Name: "llama-70b"},
						Raw:  map[string]any{"spec": map[string]any{"poolRef": map[string]any{"name": "vllm-pool"}}},
					},
				},
			},
		},
	}

	g, err := graph.NewBuilder(reader).Build(context.Background(), "ml")
	if err != nil {
		t.Fatalf("Build failed: %v", err)
	}

	hasEdge := func(view *engine.BlastRadiusView, from, to, rel string, wantBroken bool) bool {
		for _, e := range view.Edges {
			if e.From == from && e.To == to && e.Relation == rel && e.Broken == wantBroken {
				return true
			}
		}
		return false
	}

	// 1. JobSet -> Job -> Pod -> Node -> TPUSlice (incomplete, Broken=true) & TPUPartition (DEGRADED, Broken=true) & ResourceClaim -> missing DeviceClass
	jsTD := g.TopDown(engine.ResourceRef{Group: "jobset.x-k8s.io", Version: "v1alpha2", Resource: "jobsets", Namespace: "ml", Name: "llama-pretrain"})
	if !hasEdge(jsTD, "jobsets/ml/llama-pretrain", "jobs/ml/llama-pretrain-workers-0", "owns", false) {
		t.Errorf("missing JobSet->Job edge: %+v", jsTD.Edges)
	}
	if !hasEdge(jsTD, "jobsets/ml/llama-pretrain", "pods/ml/llama-worker-0", "manages", false) {
		t.Errorf("missing JobSet->Pod manages edge: %+v", jsTD.Edges)
	}
	if !hasEdge(jsTD, "nodes/tpu-host-0", "tpuslices/slice-train-01", "member-of-slice", true) {
		t.Errorf("expected broken Node->TPUSlice edge for incomplete 1/4 slice: %+v", jsTD.Edges)
	}
	if !hasEdge(jsTD, "nodes/tpu-host-0", "tpupartitions/2x2/p0", "tpu-partition", true) {
		t.Errorf("expected broken Node->TPUPartition edge for DEGRADED partition: %+v", jsTD.Edges)
	}
	if !hasEdge(jsTD, "resourceclaims/ml/claim-h100", "deviceclasses/missing-class", "requests-class", true) {
		t.Errorf("expected broken ResourceClaim->missing DeviceClass edge: %+v", jsTD.Edges)
	}
	if !hasEdge(jsTD, "resourceclaims/ml/claim-h100", "resourceslices/slice-gpu-host-0", "allocated-from", false) {
		t.Errorf("expected ResourceClaim->ResourceSlice edge: %+v", jsTD.Edges)
	}
	if !hasEdge(jsTD, "resourceslices/slice-gpu-host-0", "nodes/gpu-host-0", "advertises-on", false) {
		t.Errorf("expected ResourceSlice->Node edge: %+v", jsTD.Edges)
	}

	// 2. Kueue Workload -> LocalQueue -> ClusterQueue & ProvisioningRequest (Failed -> Broken=true)
	wlTD := g.TopDown(engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "workloads", Namespace: "ml", Name: "wl-llama"})
	if !hasEdge(wlTD, "workloads/ml/wl-llama", "localqueues/ml/lq-train", "queued-in", false) ||
		!hasEdge(wlTD, "localqueues/ml/lq-train", "clusterqueues/cq-ai", "queues-to", false) ||
		!hasEdge(wlTD, "workloads/ml/wl-llama", "provisioningrequests/ml/wl-llama-prov", "requests-capacity", true) {
		t.Errorf("missing Kueue/DWS chain edges: %+v", wlTD.Edges)
	}

	// 3. HTTPRoute -> InferencePool -> Pod (0 ready -> Broken=true) & EPP Service & LWS -> Pod
	hrTD := g.TopDown(engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes", Namespace: "ml", Name: "llm-route"})
	if !hasEdge(hrTD, "httproutes/ml/llm-route", "inferencepools/ml/vllm-pool", "routes-to", false) ||
		!hasEdge(hrTD, "inferencepools/ml/vllm-pool", "pods/ml/vllm-0", "selects-model-pod", true) ||
		!hasEdge(hrTD, "inferencepools/ml/vllm-pool", "services/ml/vllm-epp", "picks-endpoints-via", false) {
		t.Errorf("missing HTTPRoute/InferencePool edges: %+v", hrTD.Edges)
	}
	lwsTD := g.TopDown(engine.ResourceRef{Group: "leaderworkerset.x-k8s.io", Version: "v1", Resource: "leaderworkersets", Namespace: "ml", Name: "deepseek-lws"})
	if !hasEdge(lwsTD, "leaderworkersets/ml/deepseek-lws", "pods/ml/vllm-0", "manages", false) {
		t.Errorf("missing LWS->Pod manages edge: %+v", lwsTD.Edges)
	}

	// 4. AcceleratorOverview returns focused accelerator subgraph.
	ov := g.AcceleratorOverview("ml")
	if ov == nil || len(ov.Nodes) == 0 || len(ov.Edges) == 0 {
		t.Fatalf("AcceleratorOverview unexpectedly empty: %+v", ov)
	}
}

func TestBuildGraphPrefersNonDeprecatedAIAPIVersions(t *testing.T) {
	t.Parallel()

	provV1 := engine.GVR{Group: "autoscaling.x-k8s.io", Version: "v1", Resource: "provisioningrequests"}
	reader := &trackingAccelGraphReader{
		graphFakeReader: graphFakeReader{
			docs: map[engine.GVR][]engine.ResourceDoc{
				engine.GVRPods:                  {},
				engine.GVRClusterQueues:         {{Kind: "ClusterQueue", Ref: engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "clusterqueues", Name: "cq-legacy"}}},
				engine.GVRClusterQueuesV1Beta2:  {{Kind: "ClusterQueue", Ref: engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta2", Resource: "clusterqueues", Name: "cq-v1beta2"}}},
				engine.GVRLocalQueues:           {{Kind: "LocalQueue", Ref: engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "localqueues", Namespace: "ml", Name: "lq-legacy"}}},
				engine.GVRLocalQueuesV1Beta2:    {{Kind: "LocalQueue", Ref: engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta2", Resource: "localqueues", Namespace: "ml", Name: "lq-v1beta2"}}},
				engine.GVRKueueWorkloads:        {{Kind: "Workload", Ref: engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "workloads", Namespace: "ml", Name: "wl-legacy"}}},
				engine.GVRKueueWorkloadsV1Beta2: {{Kind: "Workload", Ref: engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta2", Resource: "workloads", Namespace: "ml", Name: "wl-v1beta2"}}},
				engine.GVRProvisioningRequests:  {{Kind: "ProvisioningRequest", Ref: engine.ResourceRef{Group: "autoscaling.x-k8s.io", Version: "v1beta1", Resource: "provisioningrequests", Namespace: "ml", Name: "pr-legacy"}}},
				provV1:                          {{Kind: "ProvisioningRequest", Ref: engine.ResourceRef{Group: "autoscaling.x-k8s.io", Version: "v1", Resource: "provisioningrequests", Namespace: "ml", Name: "pr-v1"}}},
			},
		},
		caps: engine.ServerCapabilities{Kueue: true, ProvisioningRequest: true},
	}

	if _, err := graph.NewBuilder(reader).Build(context.Background(), "ml"); err != nil {
		t.Fatalf("Build failed: %v", err)
	}

	for _, gvr := range reader.listedGVRs {
		if gvr == engine.GVRClusterQueues || gvr == engine.GVRLocalQueues || gvr == engine.GVRKueueWorkloads || gvr == engine.GVRProvisioningRequests {
			t.Errorf("graph.Builder listed deprecated GVR %s when newer API version was available", gvr)
		}
	}
	wantListed := map[engine.GVR]bool{
		engine.GVRClusterQueuesV1Beta2:  false,
		engine.GVRLocalQueuesV1Beta2:    false,
		engine.GVRKueueWorkloadsV1Beta2: false,
		provV1:                          false,
	}
	for _, gvr := range reader.listedGVRs {
		if _, ok := wantListed[gvr]; ok {
			wantListed[gvr] = true
		}
	}
	for gvr, seen := range wantListed {
		if !seen {
			t.Errorf("expected graph.Builder to list non-deprecated %s, listed=%v", gvr, reader.listedGVRs)
		}
	}
}
