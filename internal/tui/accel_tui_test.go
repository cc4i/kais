package tui_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/cc4i/kais/internal/tui"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

func TestCommandPaletteS4AcceleratorVerbsAliasesDashStage2AndNoCollisions(t *testing.T) {
	t.Parallel()

	specs := tui.CommandSpecs()

	// 1. Zero duplicate verbs or aliases across the entire declarative CommandSpecs registry.
	seenTokens := make(map[string]string, len(specs)*3)
	byVerb := make(map[string]tui.CommandSpec, len(specs))
	for _, sp := range specs {
		v := strings.ToLower(strings.TrimSpace(sp.Verb))
		if prev, dup := seenTokens[v]; dup {
			t.Errorf("command verb %q collides with existing token from %q", v, prev)
		}
		seenTokens[v] = sp.Verb
		byVerb[v] = sp
		for _, al := range sp.Aliases {
			a := strings.ToLower(strings.TrimSpace(al))
			if prev, dup := seenTokens[a]; dup {
				t.Errorf("command alias %q (for %q) collides with existing token from %q", a, sp.Verb, prev)
			}
			seenTokens[a] = sp.Verb
		}
	}

	// 2. All 14 new S4 verbs + aliases registered and rank #1 in Stage-1 completion.
	wantS4 := []struct {
		verb    string
		aliases []string
	}{
		{verb: "accel", aliases: []string{"accelerators"}},
		{verb: "gpu", aliases: []string{"gpus"}},
		{verb: "tpu", aliases: []string{"tpus"}},
		{verb: "rclaim", aliases: []string{"resourceclaim", "resourceclaims"}},
		{verb: "rslice", aliases: []string{"resourceslice", "resourceslices"}},
		{verb: "dclass", aliases: []string{"deviceclass", "deviceclasses"}},
		{verb: "cq", aliases: []string{"clusterqueue", "clusterqueues"}},
		{verb: "lq", aliases: []string{"localqueue", "localqueues"}},
		{verb: "wl", aliases: []string{"workload", "workloads"}},
		{verb: "provreq", aliases: []string{"provisioningrequest", "provisioningrequests"}},
		{verb: "jobset", aliases: []string{"jobsets"}},
		{verb: "lws", aliases: []string{"leaderworkerset", "leaderworkersets"}},
		{verb: "infpool", aliases: []string{"inferencepool", "inferencepools"}},
		{verb: "infmodel", aliases: []string{"inferencemodel", "inferencemodels"}},
	}

	cache := tui.PaletteCacheData{
		Namespaces: []string{"all", "ml-train", "serve"},
	}

	for _, tc := range wantS4 {
		sp, ok := byVerb[tc.verb]
		if !ok {
			t.Fatalf("CommandSpecs missing S4 verb %q", tc.verb)
		}
		if sp.Usage == "" || sp.Summary == "" {
			t.Errorf("CommandSpec(%q) missing Usage/Summary", tc.verb)
		}
		for _, al := range tc.aliases {
			if !slices.Contains(sp.Aliases, al) {
				t.Errorf("CommandSpec(%q).Aliases = %v, missing %q", tc.verb, sp.Aliases, al)
			}
			ma := tui.MatchPalette(al, 0, cache)
			if len(ma.Candidates) == 0 || ma.Candidates[0].Text != al {
				t.Errorf("MatchPalette(%q) top candidate = %+v, want %q", al, ma.Candidates, al)
			}
		}
		m := tui.MatchPalette(tc.verb, 0, cache)
		if len(m.Candidates) == 0 || m.Candidates[0].Text != tc.verb {
			t.Errorf("MatchPalette(%q) top candidate = %+v, want %q", tc.verb, m.Candidates, tc.verb)
		}
	}

	// 3. Stage-2 ":dash " includes all 5 cockpits including "accel".
	dashMatch := tui.MatchPalette(":dash ", 0, cache)
	var dashCands []string
	for _, c := range dashMatch.Candidates {
		dashCands = append(dashCands, c.Text)
	}
	wantDash := []string{"sre", "compute", "topo", "net", "accel"}
	if !slices.Equal(dashCands, wantDash) {
		t.Errorf("MatchPalette(\":dash \") = %v, want %v", dashCands, wantDash)
	}
	if gotCmd, gotOpen := tui.ResolveCommandSubmit(":dash a", 0, false, cache); gotCmd != ":dash accel" || gotOpen {
		t.Errorf("ResolveCommandSubmit(\":dash a\") = (%q, %v), want (\":dash accel\", false)", gotCmd, gotOpen)
	}
	if got := tui.MatchPalette(":dash accel ", 0, cache); len(got.Candidates) != 0 {
		t.Errorf("MatchPalette(\":dash accel \") = %+v, want empty (no --all)", got.Candidates)
	}
	if nsMatch := tui.MatchPalette(":accel -n ", 0, cache); len(nsMatch.Candidates) == 0 || !slices.ContainsFunc(nsMatch.Candidates, func(c tui.PaletteCandidate) bool { return c.Text == "ml-train" }) {
		t.Errorf("MatchPalette(\":accel -n \") = %+v, want ml-train namespace hint", nsMatch.Candidates)
	}

	// 4. Uncapped RenderHelpCommands includes all 14 S4 verbs within width 40.
	uncapped := tui.RenderHelpCommands(tui.DefaultTheme(), 40, 0)
	for i, line := range uncapped {
		if w := lipgloss.Width(line); w > 40 {
			t.Errorf("uncapped RenderHelpCommands line %d width=%d > 40: %q", i, w, line)
		}
	}
	joined := tui.SanitizeMultiline(strings.Join(uncapped, "\n"))
	for _, tc := range wantS4 {
		if !strings.Contains(joined, tc.verb) {
			t.Errorf("uncapped RenderHelpCommands missing %q in:\n%s", tc.verb, joined)
		}
	}
}

func TestAcceleratorSubModesPaneTitlesStylingAndGraphLabels(t *testing.T) {
	t.Parallel()

	theme := tui.DefaultTheme()
	ws := engine.WorkspaceState{ClusterContext: "prod-gke", Namespace: "ml-train"}

	// 1. ClassifyDynamicTable maps all 4 S4 accelerator SubModes cleanly to TableSubModeResourceList.
	for _, sm := range []engine.ViewSubMode{
		engine.ViewSubModeDashAccel,
		engine.ViewSubModeAccelList,
		engine.ViewSubModeGPUList,
		engine.ViewSubModeTPUList,
	} {
		v := &engine.ViewSpec{
			Kind:    engine.ViewDynamicTable,
			SubMode: sm,
			Title:   "Arbitrary",
			Tier:    engine.TierLocalFast,
			Columns: []engine.TableColumn{{Name: "NODE", Key: "node"}},
		}
		if got := tui.ClassifyDynamicTable(v); got != tui.TableSubModeResourceList {
			t.Errorf("ClassifyDynamicTable(%q) = %v, want TableSubModeResourceList", sm, got)
		}
	}

	// 2. FormatPaneTitle handles typed S4 SubModes, legacy Dash Accel string, and all 7 AI CRD group suffixes.
	titleCases := []struct {
		name string
		view *engine.ViewSpec
		want string
	}{
		{
			name: "SubModeDashAccel typed Scope",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, SubMode: engine.ViewSubModeDashAccel, Scope: "serve", Title: "Arbitrary"},
			want: "Dash Accel (serve)",
		},
		{
			name: "SubModeDashAccel fallback Scope",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, SubMode: engine.ViewSubModeDashAccel, Scope: "", Title: "Arbitrary"},
			want: "Dash Accel (ml-train)",
		},
		{
			name: "SubModeAccelList typed Scope",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, SubMode: engine.ViewSubModeAccelList, Scope: "all", Title: "Arbitrary"},
			want: "Accelerators (all)",
		},
		{
			name: "SubModeGPUList typed Scope",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, SubMode: engine.ViewSubModeGPUList, Scope: "ml-train", Title: "Arbitrary"},
			want: "GPUs (ml-train)",
		},
		{
			name: "SubModeTPUList typed Scope",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, SubMode: engine.ViewSubModeTPUList, Scope: "all", Title: "Arbitrary"},
			want: "TPU Slices (all)",
		},
		{
			name: "legacy Dash Accel title",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "dash accel (serve)"},
			want: "Dash Accel (serve)",
		},
		{
			name: "DRA ResourceClaims namespaced suffix",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "RESOURCECLAIMS.RESOURCE.K8S.IO (ml-train)"},
			want: "ResourceClaims (ml-train)",
		},
		{
			name: "DRA ResourceSlices cluster-scoped suffix",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "RESOURCESLICES.RESOURCE.K8S.IO (ml-train)"},
			want: "ResourceSlices",
		},
		{
			name: "DRA DeviceClasses cluster-scoped suffix",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "DEVICECLASSES.RESOURCE.K8S.IO (ml-train)"},
			want: "DeviceClasses",
		},
		{
			name: "Kueue ClusterQueues cluster-scoped suffix",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "CLUSTERQUEUES.KUEUE.X-K8S.IO (ml-train)"},
			want: "ClusterQueues",
		},
		{
			name: "Kueue LocalQueues namespaced suffix",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "LOCALQUEUES.KUEUE.X-K8S.IO (ml-train)"},
			want: "LocalQueues (ml-train)",
		},
		{
			name: "Kueue Workloads namespaced suffix",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "WORKLOADS.KUEUE.X-K8S.IO (ml-train)"},
			want: "Workloads (ml-train)",
		},
		{
			name: "DWS ProvisioningRequests namespaced suffix",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "PROVISIONINGREQUESTS.AUTOSCALING.X-K8S.IO (ml-train)"},
			want: "ProvisioningRequests (ml-train)",
		},
		{
			name: "JobSets namespaced suffix",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "JOBSETS.JOBSET.X-K8S.IO (ml-train)"},
			want: "JobSets (ml-train)",
		},
		{
			name: "LeaderWorkerSets namespaced suffix",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "LEADERWORKERSETS.LEADERWORKERSET.X-K8S.IO (serve)"},
			want: "LeaderWorkerSets (serve)",
		},
		{
			name: "Gateway InferencePools GA suffix",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "INFERENCEPOOLS.INFERENCE.NETWORKING.K8S.IO (serve)"},
			want: "InferencePools (serve)",
		},
		{
			name: "Gateway InferencePools alpha suffix",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "INFERENCEPOOLS.INFERENCE.NETWORKING.X-K8S.IO (serve)"},
			want: "InferencePools (serve)",
		},
		{
			name: "Gateway InferenceModels suffix",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "INFERENCEMODELS.INFERENCE.NETWORKING.X-K8S.IO (serve)"},
			want: "InferenceModels (serve)",
		},
	}
	for _, tc := range titleCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tui.FormatPaneTitle(tc.view, ws); got != tc.want {
				t.Errorf("FormatPaneTitle() = %q, want %q", got, tc.want)
			}
		})
	}

	// 3. Render :dash accel, :accel, :gpu, :tpu (Tier B & Tier C) across widths with clean bounds & semantic styling.
	sigTierB := &engine.AcceleratorSignals{
		Detected: true,
		Source:   "mixed-proxy",
		Summary: engine.AcceleratorFleetSummary{
			TotalCapacity:         32,
			TotalAllocatable:      32,
			TotalRequested:        24,
			PendingRequested:      4,
			IdleAllocatable:       8,
			HealthySlices:         1,
			IncompleteSlices:      1,
			ActiveXIDErrors:       1,
			ECCDoubleBitErrors:    2,
			ThermalThrottleCount:  1,
			UtilizationAvailable:  true,
			AvgComputeUtilPct:     88,
			AvgMemoryUtilPct:      74,
			GangLockWastedDevices: 8,
			ByKind: map[engine.AcceleratorKind]engine.AcceleratorKindTotals{
				engine.AccelNVIDIAGPU: {Capacity: 8, Allocatable: 8, Requested: 8},
				engine.AccelGoogleTPU: {Capacity: 24, Allocatable: 24, Requested: 16},
			},
		},
		Nodes: []engine.AcceleratorNodeSummary{
			{
				Name: "gpu-h100-1", Zone: "us-central1-a", Kind: engine.AccelNVIDIAGPU, Model: "NVIDIA-H100-80GB",
				Capacity: 8, Allocatable: 8, Requested: 8, Ready: true, UtilizationAvailable: true,
				ComputeUtilPct: 92, MemoryUtilPct: 86, TempC: 76, PowerWatts: 520, HealthSummary: "XID:79",
			},
			{
				Name: "tpu-v6e-0", Zone: "us-central1-b", Kind: engine.AccelGoogleTPU, Model: "tpu-v6e-slice",
				TPUSlice: "slice-train-01", TPUTopology: "4x4", Capacity: 4, Allocatable: 4, Requested: 4,
				Ready: false, TPUUnhealthy: true, SpotPreempting: true, UtilizationAvailable: false,
				DynamicPartitions: []engine.TPUDynamicPartition{{Shape: "2x2", PartitionID: "p0", State: "DEGRADED"}},
			},
		},
		TPUSlices: []engine.TPUSliceSummary{
			{
				Slice: "slice-healthy", Accelerator: "tpu-v5p-slice", Topology: "2x2x4",
				ExpectedHosts: 4, ReadyHosts: 4, TotalChips: 16, DutyCycleAvailable: true,
				AvgDutyCyclePct: 84, AvgHBMUtilPct: 70, Status: "HEALTHY",
				DynamicPartitions: []engine.TPUDynamicPartition{{Shape: "2x2", State: "HEALTHY"}},
			},
			{
				Slice: "slice-train-01", Accelerator: "tpu-v6e-slice", Topology: "4x4",
				ExpectedHosts: 4, ReadyHosts: 3, UnhealthyHosts: 1, PreemptingHosts: 1, TotalChips: 16,
				DutyCycleAvailable: false, Status: "INCOMPLETE",
				DynamicPartitions: []engine.TPUDynamicPartition{{Shape: "2x2", State: "DEGRADED"}},
			},
		},
		Devices: []engine.AcceleratorDeviceTelemetry{
			{
				Node: "gpu-h100-1", Kind: engine.AccelNVIDIAGPU, ComputeUtilPct: 92,
				MemUsedBytes: 70 << 30, MemTotalBytes: 80 << 30, TempC: 76, PowerWatts: 520,
				XIDError: 79, ECCDBECount: 2, ThrottleReasons: []string{"HW_THERMAL_SLOWDOWN"}, Source: "dcgm-proxy",
			},
		},
	}

	dashAccel := engine.FormatDashAccelView(sigTierB, "ml-train", "tier0-local")
	for _, w := range []int{118, 84, 54} {
		res := tui.RenderCanvas(dashAccel, tui.CanvasState{Cursor: 0}, theme, w, 24)
		assertRenderBoundsAndClean(t, fmt.Sprintf("dash-accel-%d", w), res.Content, w, 24)
		plain := tui.SanitizeMultiline(res.Content)
		wants := []string{"ACCEL FLEET", "UTILIZATION", "HARDWARE / SLICES", "QUEUE / WASTE", "XID:79"}
		if w >= 84 {
			wants = append(wants, "gpu-h100-1", "tpu-v6e-0")
		}
		for _, want := range wants {
			if !strings.Contains(plain, want) {
				t.Errorf("width=%d :dash accel missing %q in:\n%s", w, want, plain)
			}
		}
	}

	// Render :dash compute with FormatDashComputeViewWithAccel (CPU-only unchanged vs detected summary + Chip #4).
	cpuCompute := engine.FormatDashComputeViewWithAccel("prod", nil, nil, nil, nil, "tier0-local")
	undetCompute := engine.FormatDashComputeViewWithAccel("prod", nil, nil, nil, &engine.AcceleratorSignals{Detected: false}, "tier0-local")
	if tui.RenderCanvas(cpuCompute, tui.CanvasState{}, theme, 110, 18).Content !=
		tui.RenderCanvas(undetCompute, tui.CanvasState{}, theme, 110, 18).Content {
		t.Errorf("CPU-only :dash compute diverged when AcceleratorSignals.Detected=false")
	}
	accelCompute := engine.FormatDashComputeViewWithAccel("ml-train", nil, nil, nil, sigTierB, "tier0-local")
	accelComputeRes := tui.RenderCanvas(accelCompute, tui.CanvasState{}, theme, 110, 18)
	assertRenderBoundsAndClean(t, "dash-compute-with-accel", accelComputeRes.Content, 110, 18)
	if !strings.Contains(tui.SanitizeMultiline(accelComputeRes.Content), "accel: 24/32 req") {
		t.Errorf(":dash compute with accelerators missing accel summary in:\n%s", tui.SanitizeMultiline(accelComputeRes.Content))
	}
	if len(accelCompute.Chips) < 4 || accelCompute.Chips[3].Command != ":dash accel" {
		t.Errorf(":dash compute with accelerators missing Chip #4 ':dash accel': %+v", accelCompute.Chips)
	}

	// Render :accel, :gpu, :tpu synthesized fleet tables cleanly across widths.
	for _, tc := range []struct {
		name string
		view *engine.ViewSpec
		want []string
	}{
		{name: "accel-list", view: engine.FormatAccelListView(sigTierB, "ml-train", "tier0-local"), want: []string{"gpu-h100-1", "tpu-v6e-0", "92%", "n/a"}},
		{name: "gpu-list", view: engine.FormatGPUListView(sigTierB, "ml-train", "tier0-local"), want: []string{"gpu-h100-1", "NVIDIA", "92%", "XID:79"}},
		{name: "tpu-list", view: engine.FormatTPUListView(sigTierB, "ml-train", "tier0-local"), want: []string{"slice-healthy", "slice-train-01", "84%/70%", "2x2:DEGRADED", "INCOMPLETE"}},
	} {
		res := tui.RenderCanvas(tc.view, tui.CanvasState{}, theme, 118, 18)
		assertRenderBoundsAndClean(t, tc.name, res.Content, 118, 18)
		plain := tui.SanitizeMultiline(res.Content)
		for _, w := range tc.want {
			if !strings.Contains(plain, w) {
				t.Errorf("%s missing %q in:\n%s", tc.name, w, plain)
			}
		}
	}

	// Tier-C :dash accel renders honest "n/a" (never "0.0%") and surfaces DegradedSources GMP hint.
	sigTierC := &engine.AcceleratorSignals{
		Detected: true,
		Source:   "gmp-mcp-recommended",
		Summary: engine.AcceleratorFleetSummary{
			TotalCapacity: 8, TotalAllocatable: 8, TotalRequested: 8, UtilizationAvailable: false,
		},
		Nodes: []engine.AcceleratorNodeSummary{
			{Name: "autopilot-gpu-1", Zone: "us-east4-a", Kind: engine.AccelNVIDIAGPU, Model: "NVIDIA-L4", Capacity: 8, Allocatable: 8, Requested: 8, Ready: true, UtilizationAvailable: false},
		},
		DegradedSources: []string{"pods/proxy RBAC denied on Autopilot; use MCPPresetPrometheus (GMP)"},
	}
	dashTierC := engine.FormatDashAccelView(sigTierC, "serve", "tier0-local")
	resTierC := tui.RenderCanvas(dashTierC, tui.CanvasState{}, theme, 110, 22)
	assertRenderBoundsAndClean(t, "dash-accel-tierc", resTierC.Content, 110, 22)
	plainTierC := tui.SanitizeMultiline(resTierC.Content)
	for _, want := range []string{"DEGRADED SOURCES", "MCPPresetPrometheus", "n/a", "autopilot-gpu-1"} {
		if !strings.Contains(plainTierC, want) {
			t.Errorf("Tier-C :dash accel missing %q in:\n%s", want, plainTierC)
		}
	}
	if strings.Contains(plainTierC, "0.0%") {
		t.Errorf("Tier-C :dash accel must never fabricate 0.0%%:\n%s", plainTierC)
	}

	// Semantic cell styling: HEALTHY vs DEGRADED/INCOMPLETE/UNHEALTHY/n/a/XID/UTIL% produce distinct semantic SGR styles independent of Row.Severity.
	semCols := []engine.TableColumn{
		{Name: "SLICE", Key: "slice"},
		{Name: "UTIL%", Key: "util"},
		{Name: "DUTY/HBM", Key: "duty_hbm"},
		{Name: "HEALTH/SLICE", Key: "health_slice"},
		{Name: "XID/ECC/THROTTLE", Key: "faults"},
		{Name: "STATUS", Key: "status"},
		{Name: "ADMITTED", Key: "admitted"},
		{Name: "PROVISIONED", Key: "provisioned"},
		{Name: "ACTIVE", Key: "active"},
	}
	semHealthy := &engine.ViewSpec{
		Kind:    engine.ViewDynamicTable,
		SubMode: engine.ViewSubModeTPUList,
		Title:   "TPU Slices (all)",
		Tier:    engine.TierLocalFast,
		Columns: semCols,
		Rows: []engine.TableRow{
			{ID: "s1", Cells: []string{"slice-1", "45%", "60%/55%", "Ready", "OK", "HEALTHY", "True", "True", "True"}},
		},
	}
	semHealthyWithWarn := *semHealthy
	semHealthyWithWarn.Rows = []engine.TableRow{
		{ID: "s1", Cells: []string{"slice-1", "45%", "60%/55%", "Ready", "OK", "HEALTHY", "True", "True", "True"}, Severity: engine.SeverityWarning},
	}
	ansiHealthyCalm := tui.RenderCanvas(semHealthy, tui.CanvasState{Cursor: 99}, theme, 120, 10).Content
	ansiHealthyWarn := tui.RenderCanvas(&semHealthyWithWarn, tui.CanvasState{Cursor: 99}, theme, 120, 10).Content
	if ansiHealthyCalm != ansiHealthyWarn {
		t.Errorf("expected semantic accelerator columns (UTIL%%, DUTY/HBM, HEALTH/SLICE, XID/ECC/THROTTLE, STATUS, ADMITTED, PROVISIONED, ACTIVE) to style independently of row.Severity")
	}

	semFaulted := &engine.ViewSpec{
		Kind:    engine.ViewDynamicTable,
		SubMode: engine.ViewSubModeTPUList,
		Title:   "TPU Slices (all)",
		Tier:    engine.TierLocalFast,
		Columns: semCols,
		Rows: []engine.TableRow{
			{ID: "s1", Cells: []string{"slice-1", "95%", "92%/91%", "TPUUnhealthy", "XID:79", "INCOMPLETE", "False", "False", "False"}},
		},
	}
	semTierC := &engine.ViewSpec{
		Kind:    engine.ViewDynamicTable,
		SubMode: engine.ViewSubModeTPUList,
		Title:   "TPU Slices (all)",
		Tier:    engine.TierLocalFast,
		Columns: semCols,
		Rows: []engine.TableRow{
			{ID: "s1", Cells: []string{"slice-1", "n/a", "n/a", "DEGRADED", "ECC:2", "UNHEALTHY", "False", "False", "False"}},
		},
	}
	ansiFaulted := tui.RenderCanvas(semFaulted, tui.CanvasState{Cursor: 99}, theme, 120, 10).Content
	ansiTierC := tui.RenderCanvas(semTierC, tui.CanvasState{Cursor: 99}, theme, 120, 10).Content
	if ansiHealthyCalm == ansiFaulted || ansiFaulted == ansiTierC {
		t.Errorf("expected healthy, faulted, and Tier-C n/a rows to render distinct semantic SGR styling")
	}
	// Verify "n/a" cell gets muted style (distinct from SeverityCritical row fallback).
	naCrit := &engine.ViewSpec{
		Kind:    engine.ViewDynamicTable,
		SubMode: engine.ViewSubModeGPUList,
		Title:   "GPUs (all)",
		Tier:    engine.TierLocalFast,
		Columns: []engine.TableColumn{{Name: "NODE"}, {Name: "UTIL%"}},
		Rows:    []engine.TableRow{{ID: "n1", Cells: []string{"gpu-1", "n/a"}, Severity: engine.SeverityCritical}},
	}
	naCalm := &engine.ViewSpec{
		Kind:    engine.ViewDynamicTable,
		SubMode: engine.ViewSubModeGPUList,
		Title:   "GPUs (all)",
		Tier:    engine.TierLocalFast,
		Columns: []engine.TableColumn{{Name: "NODE"}, {Name: "UTIL%"}},
		Rows:    []engine.TableRow{{ID: "n1", Cells: []string{"gpu-1", "n/a"}}},
	}
	if tui.RenderCanvas(naCrit, tui.CanvasState{Cursor: 99}, theme, 60, 10).Content !=
		tui.RenderCanvas(naCalm, tui.CanvasState{Cursor: 99}, theme, 60, 10).Content {
		t.Errorf("expected n/a cell to render muted style independently of row.Severity")
	}

	// 4. Short graph node labels across all 11+ AI accelerator resource kinds in layered 2D topology diagram.
	accelGraphView := &engine.ViewSpec{
		Kind:    engine.ViewTopologyGraph,
		Title:   "Topology · AI Fleet",
		Tier:    engine.TierLocalFast,
		Cockpit: &engine.CockpitSummary{},
		Graph: &engine.BlastRadiusView{
			Root:      engine.ResourceRef{Group: "jobset.x-k8s.io", Version: "v1alpha2", Resource: "jobsets", Namespace: "ml", Name: "llama-pretrain"},
			Direction: "top-down",
			Nodes: []engine.GraphNode{
				{ID: "jobsets/ml/llama-pretrain", Ref: engine.ResourceRef{Resource: "jobsets", Namespace: "ml", Name: "llama-pretrain"}},
				{ID: "leaderworkersets/serve/vllm-lws", Ref: engine.ResourceRef{Resource: "leaderworkersets", Namespace: "serve", Name: "vllm-lws"}},
				{ID: "tpuslices/slice-alpha", Ref: engine.ResourceRef{Resource: "tpuslices", Name: "slice-alpha"}, Status: "INCOMPLETE"},
				{ID: "resourceclaims/ml/h100-claim", Ref: engine.ResourceRef{Resource: "resourceclaims", Namespace: "ml", Name: "h100-claim"}},
				{ID: "resourceslices/node-1-dra", Ref: engine.ResourceRef{Resource: "resourceslices", Name: "node-1-dra"}},
				{ID: "deviceclasses/nvidia-gpu", Ref: engine.ResourceRef{Resource: "deviceclasses", Name: "nvidia-gpu"}},
				{ID: "clusterqueues/ml-cq", Ref: engine.ResourceRef{Resource: "clusterqueues", Name: "ml-cq"}},
				{ID: "localqueues/ml/ml-lq", Ref: engine.ResourceRef{Resource: "localqueues", Namespace: "ml", Name: "ml-lq"}},
				{ID: "workloads/ml/wl-1", Ref: engine.ResourceRef{Resource: "workloads", Namespace: "ml", Name: "wl-1"}},
				{ID: "provisioningrequests/ml/dws-1", Ref: engine.ResourceRef{Resource: "provisioningrequests", Namespace: "ml", Name: "dws-1"}},
				{ID: "inferencepools/serve/vllm-pool", Ref: engine.ResourceRef{Resource: "inferencepools", Namespace: "serve", Name: "vllm-pool"}},
			},
			Edges: []engine.GraphEdge{
				{From: "jobsets/ml/llama-pretrain", To: "tpuslices/slice-alpha", Relation: "runs-on", Broken: true},
				{From: "workloads/ml/wl-1", To: "localqueues/ml/ml-lq", Relation: "queued-in"},
				{From: "localqueues/ml/ml-lq", To: "clusterqueues/ml-cq", Relation: "targets"},
				{From: "resourceclaims/ml/h100-claim", To: "deviceclasses/nvidia-gpu", Relation: "class"},
				{From: "inferencepools/serve/vllm-pool", To: "leaderworkersets/serve/vllm-lws", Relation: "selects"},
			},
		},
	}
	graphRes := tui.RenderCanvas(accelGraphView, tui.CanvasState{GraphExpanded: true}, theme, 124, 60)
	assertRenderBoundsAndClean(t, "accel-graph-124", graphRes.Content, 124, 60)
	graphPlain := tui.SanitizeMultiline(graphRes.Content)
	for _, wantShort := range []string{"jobset", "lws", "tpu", "rclaim", "rslice", "dclass", "cq", "lq", "wl", "provreq", "infpool"} {
		if !strings.Contains(graphPlain, "· "+wantShort) && !strings.Contains(graphPlain, "▸ "+wantShort) {
			t.Errorf("layered topology graph missing short kind label %q in:\n%s", wantShort, graphPlain)
		}
	}
	for _, badLong := range []string{"· jobsets", "· leaderworkersets", "· tpuslices", "· resourceclaims", "· resourceslices", "· deviceclasses", "· clusterqueues", "· localqueues", "· workloads", "· provisioningrequests", "· inferencepools"} {
		if strings.Contains(graphPlain, badLong) {
			t.Errorf("layered topology graph leaked unshortened kind %q in:\n%s", badLong, graphPlain)
		}
	}
}

func TestRenderPerformanceCanvasAndCopyAIAcceleratorCard(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()

	t.Run("GPU MIG hardware faults AI logs and vLLM serving metrics", func(t *testing.T) {
		t.Parallel()
		view := &engine.ViewSpec{
			Kind:    engine.ViewPerformanceCanvas,
			SubMode: engine.ViewSubModePerf,
			Title:   "Performance: serve/vllm-llama",
			Tier:    engine.TierLocalFast,
			Performance: &engine.AppPerformanceReport{
				Target:            engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "serve", Name: "vllm-llama"},
				CFSThrottlePct:    12.5,
				MemoryHeadroomPct: 64.0,
				AcceleratorSignals: &engine.AcceleratorSignals{
					Detected: true,
					Source:   "dcgm-proxy",
					Summary: engine.AcceleratorFleetSummary{
						TotalCapacity:        8,
						TotalAllocatable:     8,
						TotalRequested:       4,
						UtilizationAvailable: true,
						AvgComputeUtilPct:    92,
						AvgMemoryUtilPct:     86,
						ActiveXIDErrors:      1,
						ECCDoubleBitErrors:   2,
						ThermalThrottleCount: 1,
						ByKind: map[engine.AcceleratorKind]engine.AcceleratorKindTotals{
							engine.AccelNVIDIAGPU: {Capacity: 8, Allocatable: 8, Requested: 4},
						},
					},
					Devices: []engine.AcceleratorDeviceTelemetry{
						{
							Node: "gpu-h100-1", Kind: engine.AccelNVIDIAGPU, ComputeUtilPct: 92,
							XIDError: 79, ECCDBECount: 2, ThrottleReasons: []string{"HW_THERMAL_SLOWDOWN"}, Source: "dcgm-proxy",
						},
					},
					Inference: []engine.InferenceServingMetrics{
						{
							Namespace: "serve", Pod: "vllm-llama-0", Runtime: "vllm", Available: true,
							KVCacheUsagePct: 94.0, RequestsRunning: 16, RequestsWaiting: 35,
							PreemptionsTotal: 12, TTFTP95Ms: 420, TPOTP95Ms: 38,
						},
					},
				},
				AILogSignals: []engine.AILogSignal{
					{Category: "cuda_oom", Severity: engine.SeverityCritical, Count: 3, ExitCode: 1},
					{Category: "nccl_timeout", Severity: engine.SeverityCritical, Count: 1},
				},
			},
		}

		for _, dims := range [][2]int{{104, 40}, {56, 48}} {
			res := tui.RenderCanvas(view, tui.CanvasState{}, theme, dims[0], dims[1])
			assertRenderBoundsAndClean(t, fmt.Sprintf("perf-gpu-vllm-%dx%d", dims[0], dims[1]), res.Content, dims[0], dims[1])
			plain := tui.SanitizeMultiline(res.Content)
			for _, want := range []string{"AI ACCELERATOR SIGNALS", "GPU:4/8", "92%", "86%", "XID:79", "HW_THERMAL_SLOWDOWN", "vllm", "94.0%", "420ms", "38ms", "cuda_oom", "nccl_timeout"} {
				if !strings.Contains(plain, want) {
					t.Errorf("width=%d perf GPU card missing %q in:\n%s", dims[0], want, plain)
				}
			}
		}

		copyText, msg := tui.ExtractCanvasDefaultCopyForTest(view, 0, "")
		if msg != "" {
			t.Fatalf("ExtractCanvasDefaultCopyForTest msg = %q, want empty", msg)
		}
		for _, want := range []string{"AI Accelerator Signals", "GPU:4/8", "92%", "86%", "XID:79", "vllm", "94.0%", "420ms", "38ms", "cuda_oom", "nccl_timeout"} {
			if !strings.Contains(copyText, want) {
				t.Errorf("extractPerformanceCopy missing %q in:\n%s", want, copyText)
			}
		}
		if viewCopy, _ := tui.ExtractCanvasViewCopyForTest(view, ""); viewCopy != copyText {
			t.Errorf("ExtractCanvasViewCopyForTest diverged from default copy")
		}
	})

	t.Run("GKE TPU multi-host slice and Dynamic Slicing with XLA HBM OOM", func(t *testing.T) {
		t.Parallel()
		view := &engine.ViewSpec{
			Kind:    engine.ViewPerformanceCanvas,
			SubMode: engine.ViewSubModePerf,
			Title:   "Performance: ml-train/tpu-trainer",
			Tier:    engine.TierLocalFast,
			Performance: &engine.AppPerformanceReport{
				Target: engine.ResourceRef{Group: "jobset.x-k8s.io", Version: "v1alpha2", Resource: "jobsets", Namespace: "ml-train", Name: "tpu-trainer"},
				AcceleratorSignals: &engine.AcceleratorSignals{
					Detected: true,
					Source:   "libtpu-proxy",
					Summary: engine.AcceleratorFleetSummary{
						TotalCapacity:         16,
						TotalAllocatable:      16,
						TotalRequested:        16,
						IncompleteSlices:      1,
						DegradedSlices:        1,
						GangLockWastedDevices: 12,
						UtilizationAvailable:  true,
						AvgComputeUtilPct:     88,
						AvgMemoryUtilPct:      74,
						ByKind: map[engine.AcceleratorKind]engine.AcceleratorKindTotals{
							engine.AccelGoogleTPU: {Capacity: 16, Allocatable: 16, Requested: 16},
						},
					},
					TPUSlices: []engine.TPUSliceSummary{
						{
							Slice: "slice-train-01", Accelerator: "tpu-v6e-slice", Topology: "4x4",
							ExpectedHosts: 4, ReadyHosts: 3, TotalChips: 16,
							DutyCycleAvailable: true, AvgDutyCyclePct: 88, AvgHBMUtilPct: 74,
							Status:            "INCOMPLETE",
							DynamicPartitions: []engine.TPUDynamicPartition{{Shape: "2x2", PartitionID: "p0", State: "DEGRADED"}},
						},
					},
				},
				AILogSignals: []engine.AILogSignal{
					{Category: "xla_hbm_oom", Severity: engine.SeverityCritical, Count: 2, ExitCode: 134},
				},
			},
		}

		res := tui.RenderCanvas(view, tui.CanvasState{}, theme, 108, 40)
		assertRenderBoundsAndClean(t, "perf-tpu-slice-108", res.Content, 108, 40)
		plain := tui.SanitizeMultiline(res.Content)
		for _, want := range []string{"AI ACCELERATOR SIGNALS", "TPU:16/16", "slice-train-01", "4x4", "3/4", "INCOMPLETE", "2x2:DEGRADED", "88%", "74%", "xla_hbm_oom"} {
			if !strings.Contains(plain, want) {
				t.Errorf("perf TPU card missing %q in:\n%s", want, plain)
			}
		}
		copyText, _ := tui.ExtractCanvasDefaultCopyForTest(view, 0, "")
		for _, want := range []string{"AI Accelerator Signals", "slice-train-01", "2x2:DEGRADED", "xla_hbm_oom"} {
			if !strings.Contains(copyText, want) {
				t.Errorf("TPU extractPerformanceCopy missing %q in:\n%s", want, copyText)
			}
		}
	})

	t.Run("Tier-C Autopilot renders honest n/a and GMP hint without fake 0.0%", func(t *testing.T) {
		t.Parallel()
		view := &engine.ViewSpec{
			Kind:    engine.ViewPerformanceCanvas,
			SubMode: engine.ViewSubModePerf,
			Title:   "Performance: serve/autopilot-vllm",
			Tier:    engine.TierLocalFast,
			Performance: &engine.AppPerformanceReport{
				Target:                    engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "serve", Name: "autopilot-vllm"},
				CFSDataUnavailable:        true,
				MemoryHeadroomUnavailable: true,
				AcceleratorSignals: &engine.AcceleratorSignals{
					Detected: true,
					Source:   "gmp-mcp-recommended",
					Summary: engine.AcceleratorFleetSummary{
						TotalCapacity:        4,
						TotalAllocatable:     4,
						TotalRequested:       4,
						UtilizationAvailable: false,
						ByKind: map[engine.AcceleratorKind]engine.AcceleratorKindTotals{
							engine.AccelNVIDIAGPU: {Capacity: 4, Allocatable: 4, Requested: 4},
						},
					},
					DegradedSources: []string{"pods/proxy RBAC denied (Autopilot); query GMP via MCPPresetPrometheus"},
				},
			},
		}

		res := tui.RenderCanvas(view, tui.CanvasState{}, theme, 104, 38)
		assertRenderBoundsAndClean(t, "perf-tierc-104", res.Content, 104, 38)
		plain := tui.SanitizeMultiline(res.Content)
		for _, want := range []string{"AI ACCELERATOR SIGNALS", "GPU:4/4", "n/a", "MCPPresetPrometheus"} {
			if !strings.Contains(plain, want) {
				t.Errorf("Tier-C perf card missing %q in:\n%s", want, plain)
			}
		}
		if strings.Contains(plain, "0.0%") {
			t.Errorf("Tier-C perf card must never fabricate 0.0%%:\n%s", plain)
		}
		copyText, _ := tui.ExtractCanvasDefaultCopyForTest(view, 0, "")
		if !strings.Contains(copyText, "AI Accelerator Signals") || !strings.Contains(copyText, "n/a") || strings.Contains(copyText, "0.0%") {
			t.Errorf("Tier-C copy unexpected:\n%s", copyText)
		}
	})

	t.Run("AILogSignals alone triggers AI ACCELERATOR SIGNALS card and neutralizes escapes", func(t *testing.T) {
		t.Parallel()
		view := &engine.ViewSpec{
			Kind:  engine.ViewPerformanceCanvas,
			Title: "Performance: ml/job-0",
			Tier:  engine.TierLocalFast,
			Performance: &engine.AppPerformanceReport{
				Target: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "ml", Name: "job-0"},
				AILogSignals: []engine.AILogSignal{
					{Category: "libtpu_init_crash\x1b]52;c;ZXZpbA==\x07", Severity: engine.SeverityCritical, Count: 1, ExitCode: 1},
				},
			},
		}
		res := tui.RenderCanvas(view, tui.CanvasState{}, theme, 100, 34)
		assertRenderBoundsAndClean(t, "perf-ailog-only", res.Content, 100, 34)
		plain := tui.SanitizeMultiline(res.Content)
		if !strings.Contains(plain, "AI ACCELERATOR SIGNALS") || !strings.Contains(plain, "libtpu_init_crash") {
			t.Errorf("AI log only perf view missing card or category:\n%s", plain)
		}
		if strings.Contains(plain, "ZXZpbA") {
			t.Errorf("OSC-52 escape leaked into AI ACCELERATOR SIGNALS card:\n%s", plain)
		}
	})

	t.Run("CPU-only workload omits AI ACCELERATOR SIGNALS 100% identically", func(t *testing.T) {
		t.Parallel()
		baseCPU := &engine.ViewSpec{
			Kind:  engine.ViewPerformanceCanvas,
			Title: "Performance: prod/web-api",
			Tier:  engine.TierLocalFast,
			Performance: &engine.AppPerformanceReport{
				Target:            engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "web-api"},
				CFSThrottlePct:    18.0,
				MemoryHeadroomPct: 55.0,
				ReadyEndpoints:    3,
				TotalEndpoints:    3,
			},
		}
		undetectedCPU := &engine.ViewSpec{
			Kind:  engine.ViewPerformanceCanvas,
			Title: "Performance: prod/web-api",
			Tier:  engine.TierLocalFast,
			Performance: &engine.AppPerformanceReport{
				Target:             engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "web-api"},
				CFSThrottlePct:     18.0,
				MemoryHeadroomPct:  55.0,
				ReadyEndpoints:     3,
				TotalEndpoints:     3,
				AcceleratorSignals: &engine.AcceleratorSignals{Detected: false},
			},
		}

		resNil := tui.RenderCanvas(baseCPU, tui.CanvasState{}, theme, 100, 30)
		resUndet := tui.RenderCanvas(undetectedCPU, tui.CanvasState{}, theme, 100, 30)
		if resNil.Content != resUndet.Content {
			t.Errorf("CPU-only Detected=false diverged from nil AcceleratorSignals render")
		}
		plain := tui.SanitizeMultiline(resNil.Content)
		if strings.Contains(plain, "AI ACCELERATOR") {
			t.Errorf("CPU-only PerformanceCanvasView must not render AI ACCELERATOR SIGNALS:\n%s", plain)
		}
		copyNil, _ := tui.ExtractCanvasDefaultCopyForTest(baseCPU, 0, "")
		copyUndet, _ := tui.ExtractCanvasDefaultCopyForTest(undetectedCPU, 0, "")
		if copyNil != copyUndet || strings.Contains(copyNil, "AI Accelerator") {
			t.Errorf("CPU-only copy leaked AI Accelerator or diverged:\n%s", copyNil)
		}
	})
}

type accelWatchSub struct {
	gvr engine.GVR
	ns  string
}

type accelWatchNotifier struct {
	mu      sync.Mutex
	subs    []accelWatchSub
	active  map[int]chan struct{}
	nextID  int
	version uint64
}

func newAccelWatchNotifier() *accelWatchNotifier {
	return &accelWatchNotifier{active: make(map[int]chan struct{})}
}

func (w *accelWatchNotifier) WatchVersion(_ engine.GVR, _ string) uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.version
}

func (w *accelWatchNotifier) Subscribe(ctx context.Context, gvr engine.GVR, ns string) <-chan struct{} {
	ch := make(chan struct{}, 8)
	w.mu.Lock()
	id := w.nextID
	w.nextID++
	w.subs = append(w.subs, accelWatchSub{gvr: gvr, ns: ns})
	w.active[id] = ch
	w.mu.Unlock()
	go func() {
		<-ctx.Done()
		w.mu.Lock()
		delete(w.active, id)
		w.mu.Unlock()
	}()
	return ch
}

func (w *accelWatchNotifier) Notify() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.version++
	for _, ch := range w.active {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (w *accelWatchNotifier) ActiveSubscribers() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.active)
}

func (w *accelWatchNotifier) SubscribedTargets() []accelWatchSub {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]accelWatchSub(nil), w.subs...)
}

func TestDashAccelAndAccelListsLiveRefreshAndPureViewUnderRace(t *testing.T) {
	t.Parallel()

	sampleSig := func(reordered bool) *engine.AcceleratorSignals {
		nodes := []engine.AcceleratorNodeSummary{
			{
				Name: "gpu-h100-1", Zone: "us-central1-a", Kind: engine.AccelNVIDIAGPU, Model: "NVIDIA-H100-80GB",
				Capacity: 8, Allocatable: 8, Requested: 8, Ready: true, UtilizationAvailable: true, ComputeUtilPct: 90, MemoryUtilPct: 82,
			},
			{
				Name: "gpu-h100-2", Zone: "us-central1-a", Kind: engine.AccelNVIDIAGPU, Model: "NVIDIA-H100-80GB",
				Capacity: 8, Allocatable: 8, Requested: 4, Ready: true, UtilizationAvailable: true, ComputeUtilPct: 45, MemoryUtilPct: 40,
			},
		}
		if reordered {
			nodes[0], nodes[1] = nodes[1], nodes[0]
		}
		return &engine.AcceleratorSignals{
			Detected: true,
			Source:   "dcgm-proxy",
			Summary: engine.AcceleratorFleetSummary{
				TotalCapacity: 16, TotalAllocatable: 16, TotalRequested: 12,
				UtilizationAvailable: true, AvgComputeUtilPct: 68, AvgMemoryUtilPct: 61,
				ByKind: map[engine.AcceleratorKind]engine.AcceleratorKindTotals{
					engine.AccelNVIDIAGPU: {Capacity: 16, Allocatable: 16, Requested: 12},
				},
			},
			Nodes: nodes,
			TPUSlices: []engine.TPUSliceSummary{
				{Slice: "slice-v6e-1", Accelerator: "tpu-v6e-slice", Topology: "2x4", ExpectedHosts: 1, ReadyHosts: 1, TotalChips: 8, Status: "HEALTHY"},
			},
		}
	}

	t.Run(":dash accel live refresh pause/resume and pure concurrent View() under -race", func(t *testing.T) {
		t.Parallel()

		disp := newS3Dispatcher("prod-gke", "ml-train")
		wn := newAccelWatchNotifier()
		disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
			return engine.FormatDashAccelView(sampleSig(false), "ml-train", "tier0-local"), nil
		}

		m := tui.NewModel(tui.Options{
			Dispatcher:          disp,
			InitialView:         ":dash accel",
			AutoRefreshInterval: 5 * time.Second,
			WatchNotifier:       wn,
			S2Label:             "gemini-3.8-flash",
		})
		sendAndDrain(t, m, tea.WindowSizeMsg{Width: 132, Height: 32})

		var liveCmds []tea.Cmd
		for _, msg := range execCmd(t, m.Init()) {
			_, c := m.Update(msg)
			if c != nil {
				liveCmds = append(liveCmds, c)
			}
		}
		if len(liveCmds) == 0 {
			t.Fatal("expected live auto-refresh cmd armed on :dash accel")
		}
		// :dash accel uses periodic 5s tick (no noisy watch subscription burst).
		if wn.ActiveSubscribers() != 0 {
			t.Errorf("expected 0 watch subscribers on :dash accel (5s tick cockpit), got %d", wn.ActiveSubscribers())
		}

		first := m.View().Content
		plain := tui.SanitizeMultiline(first)
		for _, want := range []string{"Dash Accel (ml-train)", "● LIVE", "ACCEL FLEET", "gpu-h100-1"} {
			if !strings.Contains(plain, want) {
				t.Errorf(":dash accel View() missing %q in:\n%s", want, plain)
			}
		}

		// Concurrent View() calls must be strictly read-only with zero mutations and zero cache bumps.
		f0, c0, k0, o0 := tui.ModelCacheStatsForTest(m)
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if got := m.View().Content; got != first {
					t.Errorf("concurrent pure View() diverged on :dash accel")
				}
			}()
		}
		wg.Wait()
		f1, c1, k1, o1 := tui.ModelCacheStatsForTest(m)
		if f1 != f0 || c1 != c0 || k1 != k0 || o1 != o0 {
			t.Errorf("pure View() mutated caches: filter %d->%d canvas %d->%d kop %d->%d ov %d->%d", f0, f1, c0, c1, k0, k1, o0, o1)
		}

		// 'p' pauses live refresh and resumes cleanly.
		sendAndDrain(t, m, keyMsg("p"))
		if !strings.Contains(tui.SanitizeMultiline(m.View().Content), "PAUSED") {
			t.Errorf("expected PAUSED badge after pressing 'p' on :dash accel")
		}
		_, resumeCmd := m.Update(keyMsg("p"))
		if resumeCmd == nil {
			t.Errorf("expected non-nil live re-arm cmd after pressing 'p' to resume :dash accel")
		}
		if !strings.Contains(tui.SanitizeMultiline(m.View().Content), "● LIVE") {
			t.Errorf("expected ● LIVE badge after resuming :dash accel")
		}

		// Drill down then Esc must re-arm live refresh on :dash accel.
		_, drillCmd := m.Update(keyMsg("enter"))
		for _, msg := range execCmd(t, drillCmd) {
			_, _ = m.Update(msg)
		}
		_, escCmd := m.Update(keyMsg("esc"))
		if escCmd == nil {
			t.Errorf("expected Esc back to :dash accel to re-arm live auto-refresh cmd")
		}
		sendAndDrain(t, m, keyMsg("q"))
	})

	t.Run(":accel, :gpu, :tpu integrate with S3 live watch refresh on GVRNodes", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			cmd     string
			builder func(reordered bool) *engine.ViewSpec
		}{
			{cmd: ":accel", builder: func(r bool) *engine.ViewSpec {
				return engine.FormatAccelListView(sampleSig(r), "ml-train", "tier0-local")
			}},
			{cmd: ":gpu", builder: func(r bool) *engine.ViewSpec {
				return engine.FormatGPUListView(sampleSig(r), "ml-train", "tier0-local")
			}},
			{cmd: ":tpu", builder: func(r bool) *engine.ViewSpec {
				return engine.FormatTPUListView(sampleSig(r), "ml-train", "tier0-local")
			}},
		} {
			t.Run(tc.cmd, func(t *testing.T) {
				t.Parallel()

				disp := newS3Dispatcher("prod-gke", "ml-train")
				wn := newAccelWatchNotifier()
				var loads atomic.Int32
				disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
					n := loads.Add(1)
					return tc.builder(n >= 2), nil
				}

				m := tui.NewModel(tui.Options{
					Dispatcher:          disp,
					InitialView:         tc.cmd,
					AutoRefreshInterval: 5 * time.Second,
					WatchNotifier:       wn,
					WatchDebounce:       10 * time.Millisecond,
				})
				sendAndDrain(t, m, tea.WindowSizeMsg{Width: 132, Height: 30})

				var cmds []tea.Cmd
				for _, msg := range execCmd(t, m.Init()) {
					_, c := m.Update(msg)
					if c != nil {
						cmds = append(cmds, c)
					}
				}
				if len(cmds) == 0 {
					t.Fatalf("expected live refresh cmds for %s", tc.cmd)
				}
				plain := tui.SanitizeMultiline(m.View().Content)
				if !strings.Contains(plain, "● LIVE") {
					t.Fatalf("expected ● LIVE badge on %s:\n%s", tc.cmd, plain)
				}
				subs := wn.SubscribedTargets()
				if len(subs) == 0 || subs[0].gvr != engine.GVRNodes || subs[0].ns != "" {
					t.Fatalf("expected %s to subscribe watch to cluster-scoped GVRNodes, got %+v", tc.cmd, subs)
				}

				// For :accel and :gpu (2 node rows), move cursor to gpu-h100-2 and verify watch refresh preserves row.ID across reorder!
				if tc.cmd == ":accel" || tc.cmd == ":gpu" {
					sendAndDrain(t, m, keyMsg("j"))
					if ws := disp.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Name != "gpu-h100-2" {
						t.Fatalf("%s expected ActiveResource=gpu-h100-2 before refresh, got %+v", tc.cmd, ws.ActiveResource)
					}
				}

				wn.Notify()
				foundWatch := make(chan tea.Msg, 4)
				for _, c := range cmds {
					go func(fn tea.Cmd) {
						raw := fn()
						if batch, ok := raw.(tea.BatchMsg); ok {
							for _, sub := range batch {
								if sub == nil {
									continue
								}
								go func(s tea.Cmd) {
									msg := s()
									if msg != nil && strings.Contains(fmt.Sprintf("%T", msg), "watchNotifyMsg") {
										foundWatch <- msg
									}
								}(sub)
							}
							return
						}
						if raw != nil && strings.Contains(fmt.Sprintf("%T", raw), "watchNotifyMsg") {
							foundWatch <- raw
						}
					}(c)
				}
				var watchMsg tea.Msg
				select {
				case watchMsg = <-foundWatch:
				case <-time.After(2 * time.Second):
					t.Fatalf("%s timed out waiting for debounced watchNotifyMsg", tc.cmd)
				}
				_, refreshBatch := m.Update(watchMsg)
				if refreshBatch == nil {
					t.Fatalf("%s expected refresh cmd after watchNotifyMsg", tc.cmd)
				}
				rawBatch := refreshBatch()
				var subCmds []tea.Cmd
				if b, ok := rawBatch.(tea.BatchMsg); ok {
					subCmds = b
				} else if rawBatch != nil {
					_, _ = m.Update(rawBatch)
				}
				for _, sc := range subCmds {
					if sc == nil {
						continue
					}
					done := make(chan tea.Msg, 1)
					go func(fn tea.Cmd) { done <- fn() }(sc)
					select {
					case msg := <-done:
						if strings.Contains(fmt.Sprintf("%T", msg), "tier0DoneMsg") {
							_, _ = m.Update(msg)
						}
					case <-time.After(200 * time.Millisecond):
					}
				}
				if loads.Load() < 2 {
					t.Fatalf("%s watch refresh did not trigger reload (loads=%d)", tc.cmd, loads.Load())
				}
				if tc.cmd == ":accel" || tc.cmd == ":gpu" {
					if ws := disp.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Name != "gpu-h100-2" {
						t.Fatalf("%s lost selected row gpu-h100-2 after reordered watch refresh: got %+v", tc.cmd, ws.ActiveResource)
					}
				}

				// 'p' pauses watch, 'q' cancels all watch goroutines cleanly.
				sendAndDrain(t, m, keyMsg("p"))
				if !strings.Contains(tui.SanitizeMultiline(m.View().Content), "PAUSED") {
					t.Errorf("%s expected PAUSED badge after 'p'", tc.cmd)
				}
				sendAndDrain(t, m, keyMsg("q"))
				deadline := time.Now().Add(time.Second)
				for wn.ActiveSubscribers() > 0 && time.Now().Before(deadline) {
					time.Sleep(5 * time.Millisecond)
				}
				if wn.ActiveSubscribers() != 0 {
					t.Errorf("%s leaked active watch subscribers on quit: %d", tc.cmd, wn.ActiveSubscribers())
				}
			})
		}
	})

	t.Run("PerformanceCanvasView with AI ACCELERATOR SIGNALS preserves pure View() and scroll cache under -race", func(t *testing.T) {
		t.Parallel()

		disp := newFakeDispatcher("prod-gke", "serve")
		disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
			return &engine.ViewSpec{
				Kind:    engine.ViewPerformanceCanvas,
				SubMode: engine.ViewSubModePerf,
				Title:   "Performance: serve/vllm-llama",
				Tier:    engine.TierLocalFast,
				Performance: &engine.AppPerformanceReport{
					Target:             engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "serve", Name: "vllm-llama"},
					CFSThrottlePct:     10,
					MemoryHeadroomPct:  60,
					AcceleratorSignals: sampleSig(false),
					AILogSignals:       []engine.AILogSignal{{Category: "cuda_oom", Severity: engine.SeverityCritical, Count: 2, ExitCode: 1}},
					Summary:            strings.Repeat("Long performance summary detail line.\n", 25),
				},
			}, nil
		}

		m := tui.NewModel(tui.Options{
			Dispatcher:  disp,
			InitialView: ":perf deploy/vllm-llama",
			S2Label:     "gemini-3.8-flash",
		})
		initAndResize(t, m, 132, 24)

		first := m.View().Content
		if !strings.Contains(tui.SanitizeMultiline(first), "AI ACCELERATOR SIGNALS") {
			t.Fatalf("expected AI ACCELERATOR SIGNALS in Model.View():\n%s", tui.SanitizeMultiline(first))
		}
		_, c0, k0, o0 := tui.ModelCacheStatsForTest(m)
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if got := m.View().Content; got != first {
					t.Errorf("concurrent pure View() diverged on perf AI accel view")
				}
			}()
		}
		wg.Wait()
		_, c1, k1, o1 := tui.ModelCacheStatsForTest(m)
		if c1 != c0 || k1 != k0 || o1 != o0 {
			t.Errorf("pure View() mutated caches on perf AI accel view: canvas %d->%d kop %d->%d ov %d->%d", c0, c1, k0, k1, o0, o1)
		}
		for range 6 {
			sendAndDrain(t, m, keyMsg("j"))
			_ = m.View()
		}
		_, cScroll, _, _ := tui.ModelCacheStatsForTest(m)
		if cScroll != c1 {
			t.Errorf("scroll ticks recomputed prepared canvas on perf AI accel view: %d -> %d", c1, cScroll)
		}
	})
}
