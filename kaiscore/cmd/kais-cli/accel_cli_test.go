package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
)

type accelCLIFakeReader struct {
	*gatewayCLIFakeReader
	sig *engine.AcceleratorSignals
}

func (r *accelCLIFakeReader) AcceleratorSignals(_ context.Context, _ engine.AcceleratorSignalsQuery) (*engine.AcceleratorSignals, error) { //nolint:unparam // implements engine.AcceleratorTelemetryProvider
	if r.sig == nil {
		return &engine.AcceleratorSignals{Detected: false}, nil
	}
	return engine.CloneAcceleratorSignals(r.sig), nil
}

func TestCLIAccelGPUTPUDashAccelAndAICRDSubcommands(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	h := newHarness(t)
	fix := newCLIFixture()
	fix.docs[engine.GVRDeviceClasses] = []engine.ResourceDoc{
		{
			APIVersion: "resource.k8s.io/v1", Kind: "DeviceClass", CreatedAt: now,
			Ref: engine.ResourceRef{Group: "resource.k8s.io", Version: "v1", Resource: "deviceclasses", Name: "nvidia-h100"},
			Raw: map[string]any{"spec": map[string]any{"selectors": []any{map[string]any{"cel": map[string]any{"expression": "device.driver == 'gpu.nvidia.com'"}}}}},
		},
	}
	fix.docs[engine.GVRInferencePools] = []engine.ResourceDoc{
		{
			APIVersion: "inference.networking.k8s.io/v1", Kind: "InferencePool", CreatedAt: now,
			Ref: engine.ResourceRef{Group: "inference.networking.k8s.io", Version: "v1", Resource: "inferencepools", Namespace: "serve", Name: "vllm-pool"},
			Raw: map[string]any{
				"spec": map[string]any{
					"selector":          map[string]any{"matchLabels": map[string]any{"app": "vllm"}},
					"targetPorts":       []any{map[string]any{"number": int64(8000)}},
					"endpointPickerRef": map[string]any{"name": "vllm-epp"},
				},
			},
		},
	}
	fix.docs[engine.GVRJobSets] = []engine.ResourceDoc{
		{
			APIVersion: "jobset.x-k8s.io/v1alpha2", Kind: "JobSet", CreatedAt: now,
			Ref: engine.ResourceRef{Group: "jobset.x-k8s.io", Version: "v1alpha2", Resource: "jobsets", Namespace: "ml", Name: "llama-pretrain"},
			Raw: map[string]any{"spec": map[string]any{"replicatedJobs": []any{map[string]any{"name": "w", "replicas": int64(4)}}}},
		},
	}

	sig := &engine.AcceleratorSignals{
		Detected:  true,
		Timestamp: now,
		Source:    "gmp-mcp-recommended",
		Summary: engine.AcceleratorFleetSummary{
			TotalCapacity:        16,
			TotalAllocatable:     16,
			TotalRequested:       12,
			UtilizationAvailable: false,
			HealthySlices:        1,
			IncompleteSlices:     1,
			ByKind: map[engine.AcceleratorKind]engine.AcceleratorKindTotals{
				engine.AccelNVIDIAGPU: {Capacity: 8, Allocatable: 8, Requested: 8},
				engine.AccelGoogleTPU: {Capacity: 8, Allocatable: 8, Requested: 4},
			},
		},
		Nodes: []engine.AcceleratorNodeSummary{
			{Name: "gpu-h100-0", Kind: engine.AccelNVIDIAGPU, Model: "NVIDIA-H100-80GB-HBM3", Capacity: 8, Allocatable: 8, Requested: 8, Ready: true, UtilizationAvailable: false, Zone: "us-central1-a"},
			{Name: "tpu-v6e-0", Kind: engine.AccelGoogleTPU, Model: "tpu-v6e-slice", TPUSlice: "slice-1", TPUTopology: "4x4", Capacity: 4, Allocatable: 4, Requested: 4, Ready: true, UtilizationAvailable: false, Zone: "us-central1-b"},
		},
		TPUSlices: []engine.TPUSliceSummary{
			{Slice: "slice-1", Accelerator: "tpu-v6e-slice", Topology: "4x4", ExpectedHosts: 4, ReadyHosts: 3, TotalChips: 16, DutyCycleAvailable: false, Status: "INCOMPLETE"},
		},
		DegradedSources: []string{"pods/proxy denied; configure MCPPresetPrometheus for GMP metrics"},
	}

	rd := &accelCLIFakeReader{
		gatewayCLIFakeReader: &gatewayCLIFakeReader{cliFakeReader: fix, reg: k8s.NewDiscoveryRegistry(nil)},
		sig:                  sig,
	}
	h.ctxFactory = func(_, _ string) (engine.ContextManager, error) {
		return k8s.NewStaticContextManager("gke-ai", k8s.StaticContext{Name: "gke-ai", Cluster: "gke-ai", Reader: rd}), nil
	}
	cfgDir := writeKaisYAML(t, filepath.Join(h.tmp, "cli-s4"), "")

	// 1. accel / gpu / tpu / dash accel (table, md, json)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"accel", "-n", "ml", "--format", "table"}, "gpu-h100-0"},
		{[]string{"gpu", "-n", "ml", "--format", "table"}, "NVIDIA"},
		{[]string{"tpu", "-n", "ml", "--format", "table"}, "slice-1"},
		{[]string{"dash", "accel", "-n", "ml", "--format", "table"}, "ACCEL FLEET"},
		{[]string{"dash", "accel", "-n", "ml", "--format", "md"}, "| ACCEL FLEET |"},
		{[]string{"dclass", "-n", "ml", "--format", "table"}, "nvidia-h100"},
		{[]string{"infpool", "-n", "serve", "--format", "table"}, "vllm-pool"},
		{[]string{"jobset", "-n", "ml", "--format", "table"}, "llama-pretrain"},
	} {
		out, err := h.run(cfgDir, tc.args...)
		if err != nil {
			t.Fatalf("kais-cli %v failed: %v\n%s", tc.args, err, out)
		}
		if !strings.Contains(out, tc.want) {
			t.Errorf("kais-cli %v missing %q in output:\n%s", tc.args, tc.want, out)
		}
	}

	// 2. dash accel JSON round-trips cleanly with SubMode=dash-accel and Tier-C "n/a" KPI.
	dashJSON, err := h.run(cfgDir, "dash", "accel", "-n", "ml", "--format", "json")
	if err != nil {
		t.Fatalf("dash accel json failed: %v", err)
	}
	var dv engine.ViewSpec
	if err := json.Unmarshal([]byte(dashJSON), &dv); err != nil {
		t.Fatalf("unmarshal dash accel JSON: %v", err)
	}
	if dv.SubMode != engine.ViewSubModeDashAccel || dv.Cockpit == nil || len(dv.Cockpit.KPIs) != 4 || dv.Cockpit.KPIs[1].Value != "n/a" {
		t.Fatalf("unexpected dash accel JSON: %+v", dv)
	}

	// 3. renderViewSpec perf output for Tier-C ("n/a"), Tier-B, and CPU-only unchanged.
	cpuPerf := &engine.ViewSpec{
		Kind:        engine.ViewPerformanceCanvas,
		Title:       "Perf: web",
		Tier:        engine.TierLocalFast,
		Performance: &engine.AppPerformanceReport{Target: engine.ResourceRef{Namespace: "prod", Resource: "deployments", Name: "web"}},
	}
	var cpuBuf bytes.Buffer
	if err := renderViewSpec(&cpuBuf, cpuPerf, "table"); err != nil {
		t.Fatalf("renderViewSpec cpu perf: %v", err)
	}
	if strings.Contains(cpuBuf.String(), "AI Accelerators") || strings.Contains(cpuBuf.String(), "Accel Compute") {
		t.Fatalf("CPU-only perf output must NOT render accelerator rows:\n%s", cpuBuf.String())
	}

	tierCPerf := &engine.ViewSpec{
		Kind:  engine.ViewPerformanceCanvas,
		Title: "Perf: vllm",
		Tier:  engine.TierLocalFast,
		Performance: &engine.AppPerformanceReport{
			Target:             engine.ResourceRef{Namespace: "serve", Resource: "deployments", Name: "vllm"},
			AcceleratorSignals: sig,
			AILogSignals:       []engine.AILogSignal{{Category: "cuda_oom", Severity: engine.SeverityCritical, Count: 2}},
		},
	}
	for _, fmtName := range []string{"table", "md"} {
		var buf bytes.Buffer
		if err := renderViewSpec(&buf, tierCPerf, fmtName); err != nil {
			t.Fatalf("renderViewSpec tierC perf (%s): %v", fmtName, err)
		}
		text := buf.String()
		for _, want := range []string{"AI Accelerators", "Accel Compute / HBM", "n/a", "cuda_oom(2)"} {
			if !strings.Contains(text, want) {
				t.Errorf("perf (%s) missing %q:\n%s", fmtName, want, text)
			}
		}
	}
}
