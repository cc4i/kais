package agent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/agent"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

type accelAgentFakeReader struct {
	*agentReader
	sig     *engine.AcceleratorSignals
	lastQ   engine.AcceleratorSignalsQuery
	queries []engine.AcceleratorSignalsQuery
}

func (f *accelAgentFakeReader) AcceleratorSignals(_ context.Context, q engine.AcceleratorSignalsQuery) (*engine.AcceleratorSignals, error) {
	f.lastQ = q
	f.queries = append(f.queries, q)
	if f.sig == nil {
		return &engine.AcceleratorSignals{Detected: false}, nil
	}
	return engine.CloneAcceleratorSignals(f.sig), nil
}

func TestBuiltinSkillsIncludesAll8Runbooks(t *testing.T) {
	t.Parallel()

	_, infos, warns, err := agent.NewSkillsToolsetWithReport(context.Background(), agent.SkillsOptions{
		Scrubber: redact.DefaultScrubber(),
	})
	if err != nil {
		t.Fatalf("NewSkillsToolsetWithReport: %v", err)
	}
	if len(warns) != 0 {
		t.Fatalf("unexpected warnings: %v", warns)
	}
	if len(infos) != 8 {
		t.Fatalf("len(infos) = %d, want 8 (%+v)", len(infos), infos)
	}
	names := make([]string, 0, len(infos))
	for _, info := range infos {
		names = append(names, info.Name)
	}
	for _, want := range []string{
		"crashloop-backoff",
		"gke-tpu-slice-triage",
		"gpu-xid-nccl-triage",
		"k8s-upgrade-preflight",
		"llm-inference-latency-triage",
		"network-policy-blackhole",
		"oomkill-triage",
		"pending-pvc-scheduling",
	} {
		if !slices.Contains(names, want) {
			t.Errorf("missing built-in skill %q in %v", want, names)
		}
	}
}

func TestGetAcceleratorSignalsToolBoundsScrubAndFallbacks(t *testing.T) {
	t.Parallel()

	// Build oversized payload (>20 slices, >25 nodes, >32 devices, >20 inference) containing raw secrets & URL creds.
	sig := &engine.AcceleratorSignals{
		Detected:  true,
		Timestamp: time.Now().UTC(),
		Namespace: "ml-train",
		Source:    "mixed-proxy",
		Summary: engine.AcceleratorFleetSummary{
			TotalCapacity:        64,
			TotalAllocatable:     64,
			TotalRequested:       48,
			UtilizationAvailable: true,
			AvgComputeUtilPct:    78,
			AvgMemoryUtilPct:     81,
			IncompleteSlices:     1,
		},
		AILogSignals: []engine.AILogSignal{
			{ //nolint:gosec // redaction fixture with fake secrets
				Category: "cuda_oom",
				Severity: engine.SeverityCritical,
				Count:    3,
				ExitCode: 1,
				Sample:   "CUDA out of memory token=sk-live-secret1234567890 https://admin:pw123@prom.internal/metrics",
			},
		},
		DegradedSources: []string{
			"scrape error at https://admin:pw123@prom.internal/metrics?key=secret_xyz token=sk-live-secret1234567890",
		},
	}
	for i := 0; i < 24; i++ {
		sig.TPUSlices = append(sig.TPUSlices, engine.TPUSliceSummary{
			Slice:         fmt.Sprintf("slice-%02d", i),
			Accelerator:   "tpu-v6e-slice",
			Topology:      "4x4",
			ExpectedHosts: 4,
			ReadyHosts:    4,
			TotalChips:    16,
			Status:        "HEALTHY",
		})
	}
	for i := 0; i < 30; i++ {
		sig.Nodes = append(sig.Nodes, engine.AcceleratorNodeSummary{
			Name:          fmt.Sprintf("gpu-node-%02d", i),
			Kind:          engine.AccelNVIDIAGPU,
			Model:         "NVIDIA-H100-80GB-HBM3",
			Capacity:      8,
			Allocatable:   8,
			Ready:         true,
			HealthSummary: "ok token=sk-live-secret1234567890",
		})
	}
	for i := 0; i < 40; i++ {
		sig.Devices = append(sig.Devices, engine.AcceleratorDeviceTelemetry{
			Node:           "gpu-node-00",
			Kind:           engine.AccelNVIDIAGPU,
			DeviceID:       fmt.Sprintf("%d", i),
			ComputeUtilPct: 80,
			Source:         "dcgm-proxy",
		})
	}
	for i := 0; i < 25; i++ {
		sig.Inference = append(sig.Inference, engine.InferenceServingMetrics{
			Namespace:       "ml-train",
			Pod:             fmt.Sprintf("vllm-%02d", i),
			Runtime:         "vllm",
			Available:       true,
			KVCacheUsagePct: 92.5,
			TTFTP95Ms:       420,
		})
	}

	ar := &accelAgentFakeReader{
		agentReader: &agentReader{},
		sig:         sig,
	}
	mgr := k8s.NewStaticContextManager("gke-ai", k8s.StaticContext{Name: "gke-ai", Cluster: "gke-ai", Reader: ar})

	var toolRespJSON string
	oa := newScriptedOpenAI(t, func(n int, req map[string]any) map[string]any {
		if n == 1 {
			tools, _ := req["tools"].([]any)
			descs := make(map[string]string)
			for _, raw := range tools {
				tm, _ := raw.(map[string]any)
				fn, _ := tm["function"].(map[string]any)
				name, _ := fn["name"].(string)
				desc, _ := fn["description"].(string)
				descs[name] = desc
			}
			if !strings.Contains(descs["get_cluster_health"], "21") {
				t.Errorf("get_cluster_health description = %q, want 21 analyzers", descs["get_cluster_health"])
			}
			if _, ok := descs["get_accelerator_signals"]; !ok {
				t.Errorf("missing get_accelerator_signals tool")
			}
			return toolCallMsg("acc1", "get_accelerator_signals", `{"namespace":"ml-train","kind":"google-tpu"}`)
		}
		msgs, _ := req["messages"].([]any)
		for _, m := range msgs {
			mm, _ := m.(map[string]any)
			if mm["role"] == "tool" {
				toolRespJSON = fmt.Sprint(mm["content"])
			}
		}
		return textMsg("Checked TPU slices and GPU fleet.")
	})

	rt := newProviderRuntime(t, openAIProfile(oa.URL()), "", nil, mgr)
	res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "check my TPU slices in ml-train",
		Workspace: engine.WorkspaceState{ClusterContext: "gke-ai", Namespace: "ml-train", PolicyMode: engine.PolicyObserve, SessionID: "acc-sess-1"},
		Turn0Perf: &engine.AppPerformanceReport{
			Target:             engine.ResourceRef{Namespace: "ml-train", Resource: "deployments", Name: "vllm"},
			AcceleratorSignals: sig,
			AILogSignals:       sig.AILogSignals,
		},
	}, nil)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if len(ar.queries) != 1 || ar.queries[0].Namespace != "ml-train" || ar.queries[0].Kind != engine.AccelGoogleTPU || !ar.queries[0].IncludeTierB {
		t.Fatalf("unexpected AcceleratorSignals queries: %+v", ar.queries)
	}

	// Verify strict secret scrubbing across tool response, outbound payload, and captured ViewSpec.
	for _, leak := range []string{"sk-live-secret1234567890", "pw123", "secret_xyz"} {
		if strings.Contains(toolRespJSON, leak) {
			t.Fatalf("tool response leaked %q: %s", leak, toolRespJSON)
		}
		if strings.Contains(rt.LastOutboundPayload(), leak) {
			t.Fatalf("outbound LLM payload leaked %q", leak)
		}
		if res.CapturedView != nil {
			vraw, _ := json.Marshal(res.CapturedView)
			if strings.Contains(string(vraw), leak) {
				t.Fatalf("captured ViewSpec leaked %q: %s", leak, string(vraw))
			}
		}
	}

	// Verify strict output bounds (<=20 slices, <=25 nodes, <=32 devices, <=20 inference).
	var parsed map[string]any
	if err := json.Unmarshal([]byte(toolRespJSON), &parsed); err != nil {
		t.Fatalf("unmarshal tool response: %v (%s)", err, toolRespJSON)
	}
	checkLen := func(key string, maxAllowed int) {
		arr, _ := parsed[key].([]any)
		if len(arr) != maxAllowed {
			t.Errorf("%s len = %d, want bounded %d", key, len(arr), maxAllowed)
		}
	}
	checkLen("tpuSlices", 20)
	checkLen("nodes", 25)
	checkLen("devices", 32)
	checkLen("inference", 20)

	// Verify captured :dash accel chip and non-hijacking AutoSwitchCanvas=false.
	if res.AutoSwitchCanvas {
		t.Errorf("get_accelerator_signals must keep AutoSwitchCanvas=false")
	}
	hasDashChip := false
	for _, c := range res.SuggestedChips {
		if strings.HasPrefix(c.Command, ":dash accel") {
			hasDashChip = true
		}
	}
	if !hasDashChip {
		t.Errorf("expected :dash accel suggested chip, got %+v", res.SuggestedChips)
	}

	// Verify non-provider CPU-only stub degrades cleanly with GMP MCP hint.
	plainMgr := k8s.NewStaticContextManager("cpu", k8s.StaticContext{Name: "cpu", Cluster: "cpu", Reader: &agentReader{}})
	var plainResp string
	oaPlain := newScriptedOpenAI(t, func(n int, req map[string]any) map[string]any {
		if n == 1 {
			return toolCallMsg("acc2", "get_accelerator_signals", `{"namespace":"prod"}`)
		}
		msgs, _ := req["messages"].([]any)
		for _, m := range msgs {
			mm, _ := m.(map[string]any)
			if mm["role"] == "tool" {
				plainResp = fmt.Sprint(mm["content"])
			}
		}
		return textMsg("No accelerators detected.")
	})
	rtPlain := newProviderRuntime(t, openAIProfile(oaPlain.URL()), "", nil, plainMgr)
	if _, err := rtPlain.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "any GPUs?",
		Workspace: engine.WorkspaceState{ClusterContext: "cpu", Namespace: "prod", SessionID: "acc-sess-2"},
	}, nil); err != nil {
		t.Fatalf("Analyze plain: %v", err)
	}
	if !strings.Contains(plainResp, `"detected":false`) || !strings.Contains(plainResp, "MCPPresetPrometheus") {
		t.Fatalf("unexpected non-provider response: %s", plainResp)
	}

	// Verify scrubViewSpec scrubs Performance.AcceleratorSignals & AILogSignals directly.
	vs := &engine.ViewSpec{
		Kind: engine.ViewPerformanceCanvas,
		Performance: &engine.AppPerformanceReport{
			AcceleratorSignals: engine.CloneAcceleratorSignals(sig),
			AILogSignals:       append([]engine.AILogSignal(nil), sig.AILogSignals...),
		},
	}
	agent.ScrubViewSpecForTest(vs, redact.DefaultScrubber())
	rawVS, _ := json.Marshal(vs)
	for _, leak := range []string{"sk-live-secret1234567890", "pw123", "secret_xyz"} {
		if strings.Contains(string(rawVS), leak) {
			t.Fatalf("ScrubViewSpecForTest leaked %q in Performance.AcceleratorSignals: %s", leak, string(rawVS))
		}
	}
}
