package tui_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/cc4i/kais/internal/tui"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

func samplePodRef(ns, name string) *engine.ResourceRef {
	return &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: ns, Name: name}
}

func assertRenderBoundsAndClean(t *testing.T, label, rendered string, width, height int) {
	t.Helper()
	if width <= 0 || height <= 0 {
		if rendered != "" {
			t.Errorf("%s at %dx%d expected empty output, got %q", label, width, height, rendered)
		}
		return
	}
	assertNoUnsafeTerminalBytes(t, rendered, true, true)
	if tui.StripNonSGR(rendered) != rendered {
		t.Errorf("%s contains non-SGR escape sequence in %q", label, rendered)
	}
	lines := strings.Split(rendered, "\n")
	if len(lines) > height {
		t.Errorf("%s at %dx%d has %d lines > %d", label, width, height, len(lines), height)
	}
	for i, line := range lines {
		if w := lipgloss.Width(line); w > width {
			t.Errorf("%s at %dx%d line %d width %d > %d: %q", label, width, height, i, w, width, line)
		}
	}
}

func TestClassifyDynamicTable(t *testing.T) {
	t.Parallel()

	ctxCols := []engine.TableColumn{
		{Name: "ACTIVE", Key: "active"},
		{Name: "CONTEXT", Key: "context"},
		{Name: "CLUSTER", Key: "cluster"},
		{Name: "POLICY", Key: "policy"},
	}

	cases := []struct {
		name string
		view *engine.ViewSpec
		want tui.TableSubMode
	}{
		{
			name: "nil view falls back to resource-list",
			view: nil,
			want: tui.TableSubModeResourceList,
		},
		{
			name: "Tier-0 ctx table is context-list",
			view: &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				Title:   "Kube Contexts",
				Tier:    engine.TierLocalFast,
				Columns: ctxCols,
			},
			want: tui.TableSubModeContextList,
		},
		{
			name: "System 2 list_kube_contexts with Narrative is still context-list",
			view: &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "Kube Contexts",
				Tier:      engine.TierSystem2Deep,
				Columns:   ctxCols,
				Narrative: "# Context Summary\nAvailable clusters listed.",
			},
			want: tui.TableSubModeContextList,
		},
		{
			name: "Tier-0 describe with summary rows and YAML narrative is detail/YAML",
			view: &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "Describe: payments/stripe",
				Tier:      engine.TierLocalFast,
				Columns:   []engine.TableColumn{{Name: "FIELD", Key: "field"}, {Name: "VALUE", Key: "value"}},
				Rows:      []engine.TableRow{{ID: "kind", Cells: []string{"Kind", "Secret"}}},
				Narrative: "apiVersion: v1\nkind: Secret\n",
			},
			want: tui.TableSubModeDetailYAML,
		},
		{
			name: "Tier-0 yaml with nil columns and rows is detail/YAML",
			view: &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "YAML: payments/stripe",
				Tier:      engine.TierLocalFast,
				Narrative: "apiVersion: v1\nkind: Secret\n",
			},
			want: tui.TableSubModeDetailYAML,
		},
		{
			name: "System 2 resource table with Narrative stays resource-list",
			view: &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "Pods (AI)",
				Tier:      engine.TierSystem2Deep,
				Columns:   []engine.TableColumn{{Name: "NAMESPACE", Key: "ns"}, {Name: "NAME", Key: "name"}},
				Rows:      []engine.TableRow{{ID: "p1", Cells: []string{"prod", "api-1"}, Ref: samplePodRef("prod", "api-1")}},
				Narrative: "# System 2 Narrative Should Stay Off Canvas",
			},
			want: tui.TableSubModeResourceList,
		},
		{
			name: "empty Tier-0 resource table is resource-list",
			view: &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				Title:   "PO (empty)",
				Tier:    engine.TierLocalFast,
				Columns: []engine.TableColumn{{Name: "NAME", Key: "name"}},
			},
			want: tui.TableSubModeResourceList,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tui.ClassifyDynamicTable(tc.view); got != tc.want {
				t.Errorf("ClassifyDynamicTable = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRenderDynamicTableSubModes(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()

	t.Run("resource-list severity cursor filter and System 2 narrative exclusion", func(t *testing.T) {
		t.Parallel()
		view := &engine.ViewSpec{
			Kind:     engine.ViewDynamicTable,
			Title:    "Pods",
			Subtitle: "2 pod(s)",
			Tier:     engine.TierSystem2Deep,
			Columns:  []engine.TableColumn{{Name: "NS", Key: "ns"}, {Name: "NAME", Key: "name"}, {Name: "STATUS", Key: "status"}},
			Rows: []engine.TableRow{
				{ID: "r0", Cells: []string{"prod", "api-crit", "CrashLoopBackOff"}, Severity: engine.SeverityCritical, Ref: samplePodRef("prod", "api-crit")},
				{ID: "r1", Cells: []string{"payments", "pay-warn", "Pending"}, Severity: engine.SeverityWarning, Ref: samplePodRef("payments", "pay-warn")},
				{ID: "r2", Cells: []string{"kube-system", "coredns-ok", "Running"}, Severity: engine.SeverityInfo, Ref: samplePodRef("kube-system", "coredns-ok")},
			},
			Narrative: "SYSTEM2_UNIQUE_NARRATIVE_MARKER",
		}

		res := tui.RenderCanvas(view, tui.CanvasState{Cursor: 1}, theme, 100, 20)
		plain := tui.SanitizeMultiline(res.Content)
		for _, want := range []string{"Pods", "NS", "NAME", "STATUS", "api-crit", "pay-warn", "coredns-ok"} {
			if !strings.Contains(plain, want) {
				t.Errorf("expected %q in rendered resource-list:\n%s", want, plain)
			}
		}
		if strings.Contains(plain, "SYSTEM2_UNIQUE_NARRATIVE_MARKER") {
			t.Errorf("System 2 Narrative must NEVER appear on left canvas:\n%s", plain)
		}
		assertRenderBoundsAndClean(t, "resource-list", res.Content, 100, 20)

		filtered := tui.FilterTableRows(view.Rows, "PAY")
		if len(filtered) != 1 || filtered[0].ID != "r1" {
			t.Fatalf("FilterTableRows(PAY) = %+v, want [r1]", filtered)
		}
		if ref := tui.TableRowRef(view, filtered, 0); ref == nil || ref.Name != "pay-warn" {
			t.Errorf("TableRowRef = %+v, want pay-warn", ref)
		}
		if ref := tui.TableRowRef(view, tui.FilterTableRows(view.Rows, "zzznomatch"), 0); ref != nil {
			t.Errorf("empty filter TableRowRef = %+v, want nil", ref)
		}

		noMatchRes := tui.RenderCanvas(view, tui.CanvasState{Filter: "zzznomatch"}, theme, 100, 20)
		if !strings.Contains(tui.SanitizeMultiline(noMatchRes.Content), "no matching rows") {
			t.Errorf("expected empty filter message in:\n%s", tui.SanitizeMultiline(noMatchRes.Content))
		}
	})

	t.Run("context-list excludes System 2 narrative and TableRowRef returns nil", func(t *testing.T) {
		t.Parallel()
		view := &engine.ViewSpec{
			Kind:  engine.ViewDynamicTable,
			Title: "Kube Contexts",
			Tier:  engine.TierSystem2Deep,
			Columns: []engine.TableColumn{
				{Name: "ACTIVE", Key: "active"},
				{Name: "CONTEXT", Key: "context"},
				{Name: "CLUSTER", Key: "cluster"},
				{Name: "POLICY", Key: "policy"},
			},
			Rows: []engine.TableRow{
				{ID: "dev-gke", Cells: []string{"*", "dev-gke", "gke_dev", "observe"}, Ref: samplePodRef("", "should-ignore")},
				{ID: "prod-gke", Cells: []string{"", "prod-gke", "gke_prod", "propose"}},
			},
			Narrative: "CONTEXT_NARRATIVE_SECRET_FROM_S2",
		}

		if ref := tui.TableRowRef(view, view.Rows, 0); ref != nil {
			t.Errorf("context-list TableRowRef = %+v, want nil", ref)
		}
		res := tui.RenderCanvas(view, tui.CanvasState{Cursor: 1}, theme, 100, 18)
		plain := tui.SanitizeMultiline(res.Content)
		for _, want := range []string{"ACTIVE", "CONTEXT", "dev-gke", "prod-gke", "propose"} {
			if !strings.Contains(plain, want) {
				t.Errorf("expected %q in context-list:\n%s", want, plain)
			}
		}
		if strings.Contains(plain, "CONTEXT_NARRATIVE_SECRET_FROM_S2") {
			t.Errorf("System 2 context Narrative leaked onto left canvas:\n%s", plain)
		}
		assertRenderBoundsAndClean(t, "context-list", res.Content, 100, 18)
	})

	t.Run("detail/YAML scrolls narrative for describe and yaml", func(t *testing.T) {
		t.Parallel()
		var narr strings.Builder
		for i := range 25 {
			fmt.Fprintf(&narr, "yaml-line-%02d: value-%02d\n", i, i)
		}
		describeView := &engine.ViewSpec{
			Kind:  engine.ViewDynamicTable,
			Title: "Describe: Secret payments/stripe",
			Tier:  engine.TierLocalFast,
			Columns: []engine.TableColumn{
				{Name: "FIELD", Key: "field"},
				{Name: "VALUE", Key: "value"},
			},
			Rows: []engine.TableRow{
				{ID: "kind", Cells: []string{"Kind", "Secret"}},
				{ID: "name", Cells: []string{"Name", "stripe"}},
			},
			Narrative: narr.String(),
		}

		topRes := tui.RenderCanvas(describeView, tui.CanvasState{ScrollOffset: 0}, theme, 100, 14)
		topPlain := tui.SanitizeMultiline(topRes.Content)
		if !strings.Contains(topPlain, "Kind") || !strings.Contains(topPlain, "stripe") {
			t.Errorf("expected summary rows in describe view:\n%s", topPlain)
		}

		scrolledRes := tui.RenderCanvas(describeView, tui.CanvasState{ScrollOffset: 99}, theme, 100, 14)
		scrolledPlain := tui.SanitizeMultiline(scrolledRes.Content)
		if !strings.Contains(scrolledPlain, "yaml-line-24") {
			t.Errorf("expected scrolled YAML line 24 in:\n%s", scrolledPlain)
		}
		if topPlain == scrolledPlain {
			t.Errorf("expected ScrollOffset to change detail/YAML output")
		}

		yamlOnly := &engine.ViewSpec{
			Kind:      engine.ViewDynamicTable,
			Title:     "YAML: Secret payments/stripe",
			Tier:      engine.TierLocalFast,
			Narrative: narr.String(),
		}
		yamlRes := tui.RenderCanvas(yamlOnly, tui.CanvasState{ScrollOffset: 10}, theme, 100, 12)
		if !strings.Contains(tui.SanitizeMultiline(yamlRes.Content), "yaml-line-14") {
			t.Errorf("expected yaml-line-14 in yaml sub-mode:\n%s", tui.SanitizeMultiline(yamlRes.Content))
		}
		assertRenderBoundsAndClean(t, "yaml-only", yamlRes.Content, 100, 12)
	})
}

func TestRenderPerformanceCanvas(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()

	var samples []string
	for i := range 20 {
		samples = append(samples, fmt.Sprintf("2026-12-02 ERROR sample-line-%02d downstream timeout", i))
	}

	fullView := &engine.ViewSpec{
		Kind:     engine.ViewPerformanceCanvas,
		Title:    "Performance: payments/checkout",
		Subtitle: "CPU throttling detected",
		Tier:     engine.TierLocalFast,
		Performance: &engine.AppPerformanceReport{
			Target:                 engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "payments", Name: "checkout"},
			CFSThrottlePct:         42.5,
			MemoryHeadroomPct:      68.0,
			OOMCount24h:            3,
			RestartVelocityPerHr:   1.5,
			ExitCodes:              map[int32]int{137: 3, 1: 2},
			HPACurrentReplicas:     4,
			HPAMaxReplicas:         10,
			HPASaturationPct:       40.0,
			PDBDisruptionsAllowed:  1,
			HasPDB:                 true,
			ReadinessFailures:      2,
			LivenessFailures:       0,
			ReadyEndpoints:         3,
			TotalEndpoints:         4,
			IngressBackendsHealthy: true,
			LogErrorRatePerMin:     14.2,
			LatencyP50Ms:           12.3,
			LatencyP95Ms:           145.6,
			LatencyP99Ms:           410.0,
			LogSamples:             samples,
			DegradedSources:        []string{"metrics-server unavailable"},
			Summary:                "Throttling during burst",
		},
	}

	res := tui.RenderCanvas(fullView, tui.CanvasState{ScrollOffset: 0}, theme, 100, 22)
	plain := tui.SanitizeMultiline(res.Content)
	for _, want := range []string{
		"42.5%", "68.0%", "3", "1.5/hr", "137", "4/10", "disruptions allowed: 1",
		"metrics-server unavailable", "14.2/min", "145.6", "410.0", "Throttling during burst",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("PerformanceCanvas missing %q in:\n%s", want, plain)
		}
	}
	assertRenderBoundsAndClean(t, "perf-full", res.Content, 100, 22)

	scrolled := tui.RenderCanvas(fullView, tui.CanvasState{ScrollOffset: 99}, theme, 100, 22)
	scrolledPlain := tui.SanitizeMultiline(scrolled.Content)
	if !strings.Contains(scrolledPlain, "sample-line-19") {
		t.Errorf("expected scrolled LogSamples tail in:\n%s", scrolledPlain)
	}

	noHpaNoPdb := &engine.ViewSpec{
		Kind:  engine.ViewPerformanceCanvas,
		Title: "Performance: default/solo",
		Tier:  engine.TierLocalFast,
		Performance: &engine.AppPerformanceReport{
			HPAMaxReplicas: 0,
			HasPDB:         false,
		},
	}
	noFlagsPlain := tui.SanitizeMultiline(tui.RenderCanvas(noHpaNoPdb, tui.CanvasState{}, theme, 90, 24).Content)
	if !strings.Contains(noFlagsPlain, "No HPA") || !strings.Contains(noFlagsPlain, "No PDB") {
		t.Errorf("expected 'No HPA' and 'No PDB' in:\n%s", noFlagsPlain)
	}

	nilPerf := &engine.ViewSpec{Kind: engine.ViewPerformanceCanvas, Title: "Performance: empty", Tier: engine.TierLocalFast}
	nilRes := tui.RenderCanvas(nilPerf, tui.CanvasState{}, theme, 80, 12)
	assertRenderBoundsAndClean(t, "perf-nil", nilRes.Content, 80, 12)
}

func TestRenderTopologyGraph(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()

	edges := make([]engine.GraphEdge, 0, 15)
	for i := range 15 {
		edges = append(edges, engine.GraphEdge{
			From:     fmt.Sprintf("node-%02d", i),
			To:       fmt.Sprintf("leaf-%02d", i),
			Relation: "selects",
			Broken:   i == 0,
		})
	}
	view := &engine.ViewSpec{
		Kind:  engine.ViewTopologyGraph,
		Title: "Blast Radius (top-down): payments/checkout",
		Tier:  engine.TierLocalFast,
		Graph: &engine.BlastRadiusView{
			Root:      engine.ResourceRef{Resource: "deployments", Namespace: "payments", Name: "checkout"},
			Direction: "top-down",
			Nodes: []engine.GraphNode{
				{ID: "svc/checkout", Ref: engine.ResourceRef{Resource: "services", Namespace: "payments", Name: "checkout"}, ZeroEndpoints: true},
				{ID: "cm/missing", Ref: engine.ResourceRef{Resource: "configmaps", Namespace: "payments", Name: "missing"}, Missing: true},
			},
			Edges:       edges,
			PDBBlockers: []engine.ResourceRef{{Resource: "poddisruptionbudgets", Namespace: "payments", Name: "checkout-pdb"}},
		},
	}

	res := tui.RenderCanvas(view, tui.CanvasState{ScrollOffset: 0}, theme, 100, 16)
	plain := tui.SanitizeMultiline(res.Content)
	for _, want := range []string{"top-down", "payments/checkout", "[0 ENDPOINTS]", "[MISSING]", "[BROKEN]", "checkout-pdb"} {
		if !strings.Contains(plain, want) {
			t.Errorf("TopologyGraph missing %q in:\n%s", want, plain)
		}
	}
	assertRenderBoundsAndClean(t, "topo", res.Content, 100, 16)

	scrolled := tui.RenderCanvas(view, tui.CanvasState{ScrollOffset: 12}, theme, 100, 16)
	if !strings.Contains(tui.SanitizeMultiline(scrolled.Content), "leaf-14") {
		t.Errorf("expected scrolled leaf-14 in:\n%s", tui.SanitizeMultiline(scrolled.Content))
	}

	nilGraph := &engine.ViewSpec{Kind: engine.ViewTopologyGraph, Title: "Blast Radius", Tier: engine.TierLocalFast}
	nilRes := tui.RenderCanvas(nilGraph, tui.CanvasState{}, theme, 80, 12)
	assertRenderBoundsAndClean(t, "topo-nil", nilRes.Content, 80, 12)
}

func TestRenderLogAnomaly(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()

	var tail strings.Builder
	for i := range 20 {
		fmt.Fprintf(&tail, "tail-log-%02d error retrying\n", i)
	}

	rep := &engine.LogAnomalyReport{
		Target:          *samplePodRef("payments", "pay-1"),
		TotalLines:      500,
		ErrorLines:      12,
		ErrorRatePerMin: 6.4,
		P50Ms:           8,
		P95Ms:           45,
		P99Ms:           120,
		Clusters: []engine.LogAnomalyCluster{
			{Signature: "db connection refused", Count: 9, Level: "ERROR", SampleLine: "err=dial tcp 10.0.0.5:5432"},
		},
	}

	t.Run("renders scrubbed log tail for TierLocalFast", func(t *testing.T) {
		t.Parallel()
		view := &engine.ViewSpec{
			Kind:         engine.ViewLogAnomaly,
			Title:        "Logs: payments/pay-1",
			Tier:         engine.TierLocalFast,
			LogAnomalies: rep,
			Narrative:    tail.String(),
		}
		res := tui.RenderCanvas(view, tui.CanvasState{ScrollOffset: 0}, theme, 100, 18)
		plain := tui.SanitizeMultiline(res.Content)
		for _, want := range []string{"500", "12", "6.4/min", "db connection refused", "tail-log-00"} {
			if !strings.Contains(plain, want) {
				t.Errorf("LogAnomaly missing %q in:\n%s", want, plain)
			}
		}
		assertRenderBoundsAndClean(t, "logs-fast", res.Content, 100, 18)

		scrolled := tui.RenderCanvas(view, tui.CanvasState{ScrollOffset: 14}, theme, 100, 18)
		if !strings.Contains(tui.SanitizeMultiline(scrolled.Content), "tail-log-19") {
			t.Errorf("expected scrolled tail-log-19 in:\n%s", tui.SanitizeMultiline(scrolled.Content))
		}
	})

	t.Run("never renders System 2 Narrative as pod logs", func(t *testing.T) {
		t.Parallel()
		view := &engine.ViewSpec{
			Kind:         engine.ViewLogAnomaly,
			Title:        "Log Analysis (S2)",
			Tier:         engine.TierSystem2Deep,
			LogAnomalies: rep,
			Narrative:    "# Markdown from System 2\nDo not display as pod logs",
		}
		res := tui.RenderCanvas(view, tui.CanvasState{}, theme, 100, 22)
		plain := tui.SanitizeMultiline(res.Content)
		if strings.Contains(plain, "Do not display as pod logs") {
			t.Errorf("System 2 Narrative leaked into LogAnomalyView tail:\n%s", plain)
		}
	})

	t.Run("empty Narrative and nil LogAnomalies render cleanly", func(t *testing.T) {
		t.Parallel()
		emptyTail := &engine.ViewSpec{Kind: engine.ViewLogAnomaly, Title: "Logs", Tier: engine.TierLocalFast, LogAnomalies: rep}
		emptyRes := tui.RenderCanvas(emptyTail, tui.CanvasState{}, theme, 90, 18)
		if strings.Contains(tui.SanitizeMultiline(emptyRes.Content), "Scrubbed Log Tail") {
			t.Errorf("did not expect log tail header when Narrative empty:\n%s", emptyRes.Content)
		}

		nilView := &engine.ViewSpec{Kind: engine.ViewLogAnomaly, Title: "Logs", Tier: engine.TierLocalFast}
		assertRenderBoundsAndClean(t, "logs-nil", tui.RenderCanvas(nilView, tui.CanvasState{}, theme, 80, 12).Content, 80, 12)
	})
}

func TestRenderDiffConfirmation(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()

	var diff strings.Builder
	diff.WriteString("--- pre\n+++ post\n@@ -1,3 +1,3 @@\n")
	diff.WriteString("-replicas: 1\n+replicas: 3\n")
	for i := range 20 {
		fmt.Fprintf(&diff, " line-%02d\n", i)
	}

	view := &engine.ViewSpec{
		Kind:  engine.ViewDiffConfirmation,
		Title: "Diff Preview: payments/checkout",
		Tier:  engine.TierSystem2Deep,
		DiffPreview: &engine.PatchPreview{
			Target:          engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "payments", Name: "checkout"},
			PatchType:       engine.PatchStrategicMerge,
			ResourceVersion: "98765",
			PDBWarnings:     []string{"PDB allows only 1 disruption"},
			UnifiedDiff:     diff.String(),
			DryRunPassed:    true,
		},
	}

	modes := []struct {
		mode       engine.PolicyMode
		wantBanner string
	}{
		{mode: engine.PolicyObserve, wantBanner: "observe (RO)"},
		{mode: engine.PolicyPropose, wantBanner: "propose (DryRunAll)"},
		{mode: engine.PolicyAutoSafe, wantBanner: "auto-safe"},
	}

	for _, tc := range modes {
		res := tui.RenderCanvas(view, tui.CanvasState{PolicyMode: tc.mode}, theme, 100, 22)
		plain := tui.SanitizeMultiline(res.Content)
		for _, want := range []string{tc.wantBanner, "98765", "PDB allows only 1 disruption", "-replicas: 1", "+replicas: 3", "Esc"} {
			if !strings.Contains(plain, want) {
				t.Errorf("PolicyMode %s missing %q in:\n%s", tc.mode, want, plain)
			}
		}
		assertRenderBoundsAndClean(t, "diff-"+string(tc.mode), res.Content, 100, 22)
	}

	scrolled := tui.RenderCanvas(view, tui.CanvasState{PolicyMode: engine.PolicyPropose, ScrollOffset: 99}, theme, 100, 16)
	if !strings.Contains(tui.SanitizeMultiline(scrolled.Content), "line-19") {
		t.Errorf("expected scrolled line-19 in:\n%s", tui.SanitizeMultiline(scrolled.Content))
	}

	nilDiff := &engine.ViewSpec{Kind: engine.ViewDiffConfirmation, Title: "Diff", Tier: engine.TierLocalFast}
	assertRenderBoundsAndClean(t, "diff-nil", tui.RenderCanvas(nilDiff, tui.CanvasState{}, theme, 80, 12).Content, 80, 12)
}

func TestRenderPayloadOverlay(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()

	t.Run("empty state shows modes and explanation", func(t *testing.T) {
		t.Parallel()
		res := tui.RenderPayloadOverlay(tui.PayloadOverlayData{
			RedactionMode: engine.RedactionSafeProjection,
			PolicyMode:    engine.PolicyObserve,
			ClusterCtx:    "dev-gke",
		}, theme, 90, 20)
		plain := tui.SanitizeMultiline(res.Content)
		for _, want := range []string{"safe-projection", "observe", "dev-gke", "No outbound LLM payload"} {
			if !strings.Contains(plain, want) {
				t.Errorf("empty payload overlay missing %q in:\n%s", want, plain)
			}
		}
		assertRenderBoundsAndClean(t, "payload-empty", res.Content, 90, 20)
	})

	t.Run("valid JSON with embedded C1 and DEL is pretty-printed and scrubbed", func(t *testing.T) {
		t.Parallel()
		// U+009B and DEL 0x7F inside a valid JSON string literal.
		rawJSON := "{\"cluster\":\"dev-gke\",\"token\":\"<REDACTED:12 bytes>\",\"log\":\"evil\xc2\x9b2J\x7fsafe\"}"
		if !json.Valid([]byte(rawJSON)) {
			t.Fatalf("fixture must be valid JSON")
		}
		body, count := tui.FormatPayloadBody(rawJSON)
		if count != 1 {
			t.Errorf("redacted count = %d, want 1", count)
		}
		if !strings.Contains(body, "\n") || !strings.Contains(body, "evilsafe") {
			t.Errorf("expected indented scrubbed JSON, got %q", body)
		}
		assertNoUnsafeTerminalBytes(t, body, true, false)

		res := tui.RenderPayloadOverlay(tui.PayloadOverlayData{
			Payload:       rawJSON,
			RedactionMode: engine.RedactionSafeProjection,
			PolicyMode:    engine.PolicyPropose,
			ClusterCtx:    "dev-gke",
		}, theme, 90, 20)
		plain := tui.SanitizeMultiline(res.Content)
		if !strings.Contains(plain, "Redacted markers: 1") || !strings.Contains(plain, "evilsafe") {
			t.Errorf("unexpected payload overlay content:\n%s", plain)
		}
		assertRenderBoundsAndClean(t, "payload-json", res.Content, 90, 20)
	})

	t.Run("non-JSON fallback counts markers and scrolls", func(t *testing.T) {
		t.Parallel()
		var raw strings.Builder
		for i := range 30 {
			fmt.Fprintf(&raw, "line-%02d value=<REDACTED:8 bytes>\n", i)
		}
		body, count := tui.FormatPayloadBody(raw.String())
		if count != 30 {
			t.Errorf("redacted count = %d, want 30", count)
		}
		if !strings.Contains(body, "line-29") {
			t.Errorf("expected raw body preserved")
		}
		res := tui.RenderPayloadOverlay(tui.PayloadOverlayData{
			Payload:       raw.String(),
			RedactionMode: engine.RedactionDeepScrubbed,
			PolicyMode:    engine.PolicyObserve,
			ScrollOffset:  99,
		}, theme, 90, 18)
		if !strings.Contains(tui.SanitizeMultiline(res.Content), "line-29") {
			t.Errorf("expected scrolled line-29 in:\n%s", tui.SanitizeMultiline(res.Content))
		}
	})

	t.Run("oversized payload counts markers on raw payload and caps UTF-8 safely <= 128 KiB", func(t *testing.T) {
		t.Parallel()
		marker := "<REDACTED:8 bytes> "
		padRune := "漢" // 3 bytes
		var raw strings.Builder
		raw.WriteString(marker)
		raw.WriteString(strings.Repeat(padRune, (tui.MaxPayloadInspectorBytes/len(padRune))+2000))
		raw.WriteString(" ")
		raw.WriteString(marker) // Past 128 KiB boundary.

		body, count := tui.FormatPayloadBody(raw.String())
		if count != 2 {
			t.Errorf("raw redacted count = %d, want 2 (including past-128KiB marker)", count)
		}
		if len(body) > tui.MaxPayloadInspectorBytes {
			t.Errorf("len(body) = %d > %d", len(body), tui.MaxPayloadInspectorBytes)
		}
		if !strings.HasSuffix(body, tui.TruncationSuffix) {
			t.Errorf("expected body to end with TruncationSuffix")
		}
		if !utf8.ValidString(body) {
			t.Errorf("body contains invalid UTF-8 after truncation")
		}
	})
}

func TestRenderHelpOverlay(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()
	km := tui.DefaultKeyMap()

	res := tui.RenderHelpOverlay(km, 0, theme, 96, 44)
	plain := tui.SanitizeMultiline(res.Content)
	for _, want := range []string{"Navigation", "Inspection & Topology", "Kopilot", "shift+enter", "Esc", "v0.2.0-dev", "by CC"} {
		if !strings.Contains(plain, want) {
			t.Errorf("HelpOverlay missing %q in:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "▄▀") {
		t.Errorf("HelpOverlay must not render the KAIS logo card:\n%s", plain)
	}
	if strings.Contains(plain, "⎈ KAIS") {
		t.Errorf("HelpOverlay must not display ⎈ KAIS label:\n%s", plain)
	}
	if strings.Contains(strings.ToLower(plain), "copilot") {
		t.Errorf("HelpOverlay leaked legacy copilot branding:\n%s", plain)
	}
	assertRenderBoundsAndClean(t, "help-top", res.Content, 96, 44)

	scrolled := tui.RenderHelpOverlay(km, 99, theme, 96, 12)
	assertRenderBoundsAndClean(t, "help-scrolled", scrolled.Content, 96, 12)
	scrolledPlain := tui.SanitizeMultiline(scrolled.Content)
	if !strings.Contains(scrolledPlain, "Overlays") || !strings.Contains(scrolledPlain, "ctrl+v") {
		t.Errorf("expected scrolled HelpOverlay to reveal Overlays section:\n%s", scrolledPlain)
	}
}

func TestRenderEscapeNeutralizationBoundsAndPerf(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()
	km := tui.DefaultKeyMap()

	attack := "evil\x1b[2J\x1b]52;c;cHduZWQ=\x07\x1b]8;;https://evil\x1b\\bad\x1b]8;;\x1b\\\x1bP1$r\x1b\\\x1b_Ga=T\x1b\\\x1b^pm\x1b\\\x1bXsos\x1b\\\x1bc\u009b2J\x7f\rtail"

	allViews := []*engine.ViewSpec{
		nil,
		{
			Kind:     engine.ViewDynamicTable,
			Title:    "Pods " + attack,
			Subtitle: attack,
			Tier:     engine.TierLocalFast,
			Columns:  []engine.TableColumn{{Name: attack, Key: "c"}},
			Rows:     []engine.TableRow{{ID: "1", Cells: []string{attack}, Severity: engine.SeverityCritical}},
		},
		{
			Kind:  engine.ViewPerformanceCanvas,
			Title: attack,
			Tier:  engine.TierLocalFast,
			Performance: &engine.AppPerformanceReport{
				Target:          engine.ResourceRef{Namespace: "ns", Name: attack},
				DegradedSources: []string{attack},
				LogSamples:      []string{attack},
				Summary:         attack,
			},
		},
		{
			Kind:  engine.ViewTopologyGraph,
			Title: attack,
			Tier:  engine.TierLocalFast,
			Graph: &engine.BlastRadiusView{
				Root:        engine.ResourceRef{Namespace: "ns", Name: attack},
				Direction:   attack,
				Nodes:       []engine.GraphNode{{ID: attack, Missing: true}},
				Edges:       []engine.GraphEdge{{From: attack, To: attack, Relation: attack, Broken: true}},
				PDBBlockers: []engine.ResourceRef{{Namespace: "ns", Name: attack}},
			},
		},
		{
			Kind:  engine.ViewLogAnomaly,
			Title: attack,
			Tier:  engine.TierLocalFast,
			LogAnomalies: &engine.LogAnomalyReport{
				Target:   engine.ResourceRef{Namespace: "ns", Name: attack},
				Clusters: []engine.LogAnomalyCluster{{Signature: attack, Level: "ERROR", SampleLine: attack}},
			},
			Narrative: attack,
		},
		{
			Kind:  engine.ViewDiffConfirmation,
			Title: attack,
			Tier:  engine.TierSystem2Deep,
			DiffPreview: &engine.PatchPreview{
				Target:          engine.ResourceRef{Namespace: "ns", Name: attack},
				PatchType:       engine.PatchStrategicMerge,
				ResourceVersion: attack,
				PDBWarnings:     []string{attack},
				UnifiedDiff:     "-" + attack + "\n+" + attack,
			},
		},
	}

	sizes := [][2]int{{0, 0}, {40, 10}, {80, 24}, {120, 36}}
	for _, sz := range sizes {
		w, h := sz[0], sz[1]
		for i, v := range allViews {
			res := tui.RenderCanvas(v, tui.CanvasState{PolicyMode: engine.PolicyPropose}, theme, w, h)
			assertRenderBoundsAndClean(t, fmt.Sprintf("view[%d]", i), res.Content, w, h)
		}
		pRes := tui.RenderPayloadOverlay(tui.PayloadOverlayData{
			Payload:       attack,
			RedactionMode: engine.RedactionSafeProjection,
			PolicyMode:    engine.PolicyObserve,
			ClusterCtx:    attack,
		}, theme, w, h)
		assertRenderBoundsAndClean(t, "payload-attack", pRes.Content, w, h)

		hRes := tui.RenderHelpOverlay(km, 0, theme, w, h)
		assertRenderBoundsAndClean(t, "help", hRes.Content, w, h)
	}

	// 1,000-row DynamicTableView redraw budget (< 100 ms per cursor position).
	rows := make([]engine.TableRow, 1000)
	for i := range rows {
		rows[i] = engine.TableRow{
			ID:       fmt.Sprintf("pod-%04d", i),
			Cells:    []string{"payments", fmt.Sprintf("payments-api-%04d", i), "Running", "0", "12m"},
			Ref:      samplePodRef("payments", fmt.Sprintf("payments-api-%04d", i)),
			Severity: engine.SeverityInfo,
		}
	}
	bigTable := &engine.ViewSpec{
		Kind:     engine.ViewDynamicTable,
		Title:    "Pods (1000)",
		Subtitle: "payments",
		Tier:     engine.TierLocalFast,
		Columns: []engine.TableColumn{
			{Name: "NAMESPACE", Key: "ns"},
			{Name: "NAME", Key: "name"},
			{Name: "STATUS", Key: "status"},
			{Name: "RESTARTS", Key: "restarts"},
			{Name: "AGE", Key: "age"},
		},
		Rows: rows,
	}
	for _, cur := range []int{0, 500, 999} {
		start := time.Now()
		res := tui.RenderCanvas(bigTable, tui.CanvasState{Cursor: cur}, theme, 120, 36)
		elapsed := time.Since(start)
		if elapsed >= 100*time.Millisecond {
			t.Errorf("1,000-row RenderCanvas(cursor=%d) took %v >= 100ms", cur, elapsed)
		}
		assertRenderBoundsAndClean(t, fmt.Sprintf("1000-row-cur-%d", cur), res.Content, 120, 36)
	}
}

func TestMockupPriorityTableWidthsSemanticColorsAndVisuals(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()

	podsView := &engine.ViewSpec{
		Kind:     engine.ViewDynamicTable,
		Title:    "PO (all namespaces)",
		Subtitle: "v1/pods (4 item(s))",
		Tier:     engine.TierLocalFast,
		Columns: []engine.TableColumn{
			{Name: "NAMESPACE", Key: "namespace"},
			{Name: "NAME", Key: "name"},
			{Name: "READY", Key: "ready"},
			{Name: "STATUS", Key: "status"},
			{Name: "RESTARTS", Key: "restarts"},
			{Name: "NODE", Key: "node"},
		},
		Rows: []engine.TableRow{
			{ID: "p0", Cells: []string{"cert-manager", "cert-manager-69dcd4674-sskrc", "1/1", "Running", "0", "gk3-coda-omni-pool-1-3ba96abc-xyz9"}, Ref: samplePodRef("cert-manager", "cert-manager-69dcd4674-sskrc")},
			{ID: "p1", Cells: []string{"chaos-lab", "payment-api-d54489fb9-ftmk8", "0/1", "CrashLoopBackOff", "14", "gk3-coda-omni-pool-1-3ba96abc-xyz9"}, Severity: engine.SeverityCritical, Ref: samplePodRef("chaos-lab", "payment-api-d54489fb9-ftmk8")},
			{ID: "p2", Cells: []string{"coda-omni", "usability-janitor-29936941-rztb9", "0/1", "Completed", "0", "gk3-coda-omni-pool-1-7080a999-klmn"}, Ref: samplePodRef("coda-omni", "usability-janitor-29936941-rztb9")},
			{ID: "p3", Cells: []string{"orders", "orders-worker-0", "0/1", "Pending", "1", "gk3-coda-omni-pool-1-72d56111-abcd"}, Severity: engine.SeverityWarning, Ref: samplePodRef("orders", "orders-worker-0")},
		},
	}

	// Simulate typical 74-col split pane inner width with long GKE pod & node names.
	res := tui.RenderCanvas(podsView, tui.CanvasState{Cursor: 0}, theme, 74, 18)
	plain := tui.SanitizeMultiline(res.Content)
	for _, want := range []string{"READY", "STATUS", "RESTARTS", "Running", "Completed", "Pending", "▌"} {
		if !strings.Contains(plain, want) {
			t.Errorf("expected untruncated %q and selection bar in 74-col pod table:\n%s", want, plain)
		}
	}
	for _, forbidden := range []string{"REA..", "RESTA.."} {
		if strings.Contains(plain, forbidden) {
			t.Errorf("header truncated into %q:\n%s", forbidden, plain)
		}
	}
	assertRenderBoundsAndClean(t, "priority-pods-74", res.Content, 74, 18)

	// Verify PerformanceCanvasView renders bordered KPI cards + block bars.
	perfView := &engine.ViewSpec{
		Kind:  engine.ViewPerformanceCanvas,
		Title: "Performance · payments-api",
		Tier:  engine.TierSystem2Deep,
		Performance: &engine.AppPerformanceReport{
			Target:             *samplePodRef("payments", "payments-api"),
			CFSThrottlePct:     42.8,
			MemoryHeadroomPct:  98.0,
			OOMCount24h:        14,
			HPACurrentReplicas: 10,
			HPAMaxReplicas:     10,
			HPASaturationPct:   100,
			LogErrorRatePerMin: 18.4,
			LatencyP95Ms:       1420,
		},
	}
	perfRes := tui.RenderCanvas(perfView, tui.CanvasState{}, theme, 100, 26)
	perfPlain := tui.SanitizeMultiline(perfRes.Content)
	for _, want := range []string{"╭", "CFS", "MEM", "HPA", "LOG", "█"} {
		if !strings.Contains(perfPlain, want) {
			t.Errorf("expected mockup KPI card/bar token %q in PerformanceCanvasView:\n%s", want, perfPlain)
		}
	}
	assertRenderBoundsAndClean(t, "mockup-perf-100", perfRes.Content, 100, 26)

	// Verify TopologyGraphView renders tree DAG connectors.
	topoView := &engine.ViewSpec{
		Kind:  engine.ViewTopologyGraph,
		Title: "Topology",
		Tier:  engine.TierLocalFast,
		Graph: &engine.BlastRadiusView{
			Root:      *samplePodRef("payments", "payments-api"),
			Direction: "top-down",
			Nodes: []engine.GraphNode{
				{ID: "svc/payments", Ref: engine.ResourceRef{Resource: "services", Namespace: "payments", Name: "payments"}},
				{ID: "pod/pay-0", Ref: *samplePodRef("payments", "pay-0")},
			},
			Edges: []engine.GraphEdge{
				{From: "svc/payments", To: "pod/pay-0", Relation: "selects"},
			},
		},
	}
	topoRes := tui.RenderCanvas(topoView, tui.CanvasState{}, theme, 100, 24)
	topoPlain := tui.SanitizeMultiline(topoRes.Content)
	if !strings.Contains(topoPlain, "●") || (!strings.Contains(topoPlain, "├──") && !strings.Contains(topoPlain, "└──")) {
		t.Errorf("expected tree connectors (● and ├──/└──) in TopologyGraphView:\n%s", topoPlain)
	}
	assertRenderBoundsAndClean(t, "mockup-topo-100", topoRes.Content, 100, 24)
}

func TestCockpitKPIStripLive2DGraphAndKaisLogo(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()

	// 1. Empty canvas stays clean (no left logo / no ⎈ KAIS pill) and uses Kopilot branding.
	emptyRes := tui.RenderCanvas(nil, tui.CanvasState{}, theme, 80, 24)
	emptyPlain := tui.SanitizeMultiline(emptyRes.Content)
	if !strings.Contains(emptyPlain, "Kopilot") || strings.Contains(emptyPlain, "▄▀") || strings.Contains(emptyPlain, "⎈ KAIS") || strings.Contains(strings.ToLower(emptyPlain), "copilot") {
		t.Fatalf("empty canvas unexpected logo or legacy branding:\n%s", emptyPlain)
	}
	assertRenderBoundsAndClean(t, "empty-logo-80", emptyRes.Content, 80, 24)

	// 2. Payload overlay uses Kopilot branding cleanly.
	payRes := tui.RenderPayloadOverlay(tui.PayloadOverlayData{ClusterCtx: "prod"}, theme, 80, 20)
	payPlain := tui.SanitizeMultiline(payRes.Content)
	if !strings.Contains(payPlain, "Kopilot") || strings.Contains(strings.ToLower(payPlain), "copilot") {
		t.Fatalf("payload overlay branding mismatch:\n%s", payPlain)
	}

	// 3. Cockpit table renders 4-card KPI strip cleanly above table.
	rep := &engine.HealthReport{
		ClusterContext: "prod-gke",
		Namespace:      "payments",
		Score:          82,
		Findings: []engine.Finding{
			{
				ID:       "f1",
				Analyzer: "pod_crash_oom",
				Severity: engine.SeverityCritical,
				Resource: *samplePodRef("payments", "pay-0"),
				Title:    "CrashLoopBackOff",
				Message:  "crashing",
			},
		},
	}
	sreDash := engine.FormatDashSREView(rep, 12, "tier0-local")
	sreRes := tui.RenderCanvas(sreDash, tui.CanvasState{Cursor: 0}, theme, 110, 28)
	srePlain := tui.SanitizeMultiline(sreRes.Content)
	for _, want := range []string{"CLUSTER HEALTH", "82/100", "FINDINGS", "INCIDENTS", "WORKLOAD PODS", "╭", "█"} {
		if !strings.Contains(srePlain, want) {
			t.Errorf("Dash SRE missing %q:\n%s", want, srePlain)
		}
	}
	assertRenderBoundsAndClean(t, "dash-sre-110", sreRes.Content, 110, 28)

	// 4. :dash net renders responsive 2D box-and-wire layered graph across wide (110), split (70), and narrow (44).
	netGraph := &engine.BlastRadiusView{
		Root:      engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses", Namespace: "payments", Name: "pay-gw"},
		Direction: "top-down",
		Nodes: []engine.GraphNode{
			{ID: "ing/payments/pay-gw", Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses", Namespace: "payments", Name: "pay-gw"}},
			{ID: "svc/payments/pay-svc", Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "payments", Name: "pay-svc"}, ZeroEndpoints: true},
			{ID: "netpol/payments/deny-egress", Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies", Namespace: "payments", Name: "deny-egress"}},
			{ID: "pods/payments/pay-0", Ref: *samplePodRef("payments", "pay-0")},
		},
		Edges: []engine.GraphEdge{
			{From: "ing/payments/pay-gw", To: "svc/payments/pay-svc", Relation: "routes-to", Broken: true},
			{From: "svc/payments/pay-svc", To: "pods/payments/pay-0", Relation: "selects", Broken: true},
			{From: "netpol/payments/deny-egress", To: "pods/payments/pay-0", Relation: "default-deny-egress", Broken: true},
		},
	}
	netDash := engine.FormatDashNetView(rep, netGraph, "tier0-local")
	for _, w := range []int{110, 70, 44} {
		nr := tui.RenderCanvas(netDash, tui.CanvasState{Cursor: 1}, theme, w, 30)
		plain := tui.SanitizeMultiline(nr.Content)
		if w >= 52 {
			if !strings.Contains(plain, "╭─") || (!strings.Contains(plain, "──╳▶") && !strings.Contains(plain, "──⊘▶") && !strings.Contains(plain, "───▶")) {
				t.Errorf("width=%d expected 2D box-and-wire diagram:\n%s", w, plain)
			}
		} else {
			if !strings.Contains(plain, "●") {
				t.Errorf("width=%d expected compact tree fallback:\n%s", w, plain)
			}
		}
		if !strings.Contains(plain, "Selected:") {
			t.Errorf("width=%d expected Selected node status bar:\n%s", w, plain)
		}
		assertRenderBoundsAndClean(t, fmt.Sprintf("dash-net-%d", w), nr.Content, w, 30)
	}
}

func TestRenderDiffConfirmationRollbackPreviewVsApplied(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()

	previewView := &engine.ViewSpec{
		Kind:           engine.ViewDiffConfirmation,
		Title:          "Undo Rollback Preview: aud-1",
		Tier:           engine.TierLocalFast,
		AuditID:        "aud-1",
		ConfirmOutcome: "rollback-preview",
		DiffPreview: &engine.PatchPreview{
			Target:          engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"},
			PatchType:       engine.PatchMerge,
			ResourceVersion: "42",
			UnifiedDiff:     "- replicas: 4\n+ replicas: 2\n",
			DryRunPassed:    true,
		},
	}
	prevRes := tui.RenderCanvas(previewView, tui.CanvasState{PolicyMode: engine.PolicyPropose}, theme, 100, 22)
	prevPlain := tui.SanitizeMultiline(prevRes.Content)
	if !strings.Contains(prevPlain, "ROLLBACK PREVIEW") || !strings.Contains(prevPlain, "aud-1") || !strings.Contains(prevPlain, "--yes") {
		t.Fatalf("rollback preview missing expected outcome/auditId/apply hint:\n%s", prevPlain)
	}
	assertRenderBoundsAndClean(t, "rollback-preview", prevRes.Content, 100, 22)

	appliedView := &engine.ViewSpec{
		Kind:           engine.ViewDiffConfirmation,
		Title:          "Undo Rollback Applied: aud-1",
		Tier:           engine.TierLocalFast,
		AuditID:        "aud-rb-99\x1b[2J\x1b]52;c;ZGF0YQ==\x07",
		ConfirmOutcome: "rollback-applied",
		DiffPreview: &engine.PatchPreview{
			Target:          engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"},
			PatchType:       engine.PatchMerge,
			ResourceVersion: "43",
			UnifiedDiff:     "- replicas: 4\n+ replicas: 2\n",
			DryRunPassed:    true,
		},
	}
	appRes := tui.RenderCanvas(appliedView, tui.CanvasState{PolicyMode: engine.PolicyPropose}, theme, 100, 22)
	if strings.Contains(appRes.Content, "\x1b[2J") || strings.Contains(appRes.Content, "\x1b]52;") {
		t.Fatalf("raw rendered content leaked non-SGR escape sequence from AuditID:\n%q", appRes.Content)
	}
	appPlain := tui.SanitizeMultiline(appRes.Content)
	if !strings.Contains(appPlain, "ROLLBACK APPLIED") || !strings.Contains(appPlain, "aud-rb-99") {
		t.Fatalf("rollback applied missing ROLLBACK APPLIED or sanitized AuditID:\n%s", appPlain)
	}
	if strings.Contains(appPlain, "zero cluster mutations executed") || strings.Contains(appPlain, "Phase 2") || strings.Contains(appPlain, "server-side dry-run preview") {
		t.Fatalf("applied rollback must not display preview or Phase 2 copy:\n%s", appPlain)
	}
	assertRenderBoundsAndClean(t, "rollback-applied", appRes.Content, 100, 22)

	// ConfirmOutcome non-SGR escape injection must also be neutralized in raw rendered content.
	injectedOutcome := &engine.ViewSpec{
		Kind:           engine.ViewDiffConfirmation,
		Title:          "Custom Outcome",
		Tier:           engine.TierLocalFast,
		ConfirmOutcome: "custom\x1b[2J\x1b]52;c;ZGF0YQ==\x07-state",
		DiffPreview:    appliedView.DiffPreview,
	}
	injRes := tui.RenderCanvas(injectedOutcome, tui.CanvasState{PolicyMode: engine.PolicyPropose}, theme, 100, 22)
	if strings.Contains(injRes.Content, "\x1b[2J") || strings.Contains(injRes.Content, "\x1b]52;") {
		t.Fatalf("raw rendered content leaked non-SGR escape sequence from ConfirmOutcome:\n%q", injRes.Content)
	}
	assertRenderBoundsAndClean(t, "injected-outcome", injRes.Content, 100, 22)
}

func TestRenderDiffConfirmationHITLOutcomesAndRolloutCard(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()

	attack := "\x1b[2J\x1b]52;c;cHduZWQ=\x07"
	target := engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"}

	// 1. Pending clear -> shows [a] Approve and [x / Esc] Reject.
	pendingClear := &engine.ViewSpec{
		Kind:           engine.ViewDiffConfirmation,
		Title:          "Pending Patch: prod/checkout-api",
		Tier:           engine.TierSystem2Deep,
		ConfirmOutcome: "pending",
		DiffPreview: &engine.PatchPreview{
			Target:          target,
			PatchType:       engine.PatchStrategicMerge,
			ResourceVersion: "42",
			UnifiedDiff:     "- replicas: 2\n+ replicas: 4\n",
			DryRunPassed:    true,
		},
		PendingConfirmation: &engine.PendingConfirmation{
			ID:        "conf-clear-1",
			SessionID: "sess-1",
			Context:   "staging-gke",
			Target:    target,
			Hint:      "Scale checkout-api" + attack,
		},
	}
	resClear := tui.RenderCanvas(pendingClear, tui.CanvasState{PolicyMode: engine.PolicyPropose}, theme, 100, 26)
	if strings.Contains(resClear.Content, "\x1b[2J") || strings.Contains(resClear.Content, "\x1b]52;") {
		t.Fatalf("pending clear leaked raw escape sequence: %q", resClear.Content)
	}
	plainClear := tui.SanitizeMultiline(resClear.Content)
	for _, want := range []string{"PENDING", "[a]", "[x / Esc]", "Scale checkout-api"} {
		if !strings.Contains(plainClear, want) {
			t.Errorf("pending clear missing %q in:\n%s", want, plainClear)
		}
	}
	assertRenderBoundsAndClean(t, "hitl-pending-clear", resClear.Content, 100, 26)

	// 2. Pending with PDB blocker & PendingConfirmation.PDBWarnings fallback (DiffPreview.PDBWarnings empty).
	pendingPDB := &engine.ViewSpec{
		Kind:           engine.ViewDiffConfirmation,
		Title:          "Pending Patch: prod/checkout-api",
		Tier:           engine.TierSystem2Deep,
		ConfirmOutcome: "pending",
		DiffPreview: &engine.PatchPreview{
			Target:          target,
			PatchType:       engine.PatchStrategicMerge,
			ResourceVersion: "42",
			UnifiedDiff:     "- replicas: 2\n+ replicas: 0\n",
			DryRunPassed:    true,
		},
		PendingConfirmation: &engine.PendingConfirmation{
			ID:            "conf-pdb-1",
			SessionID:     "sess-1",
			Context:       "staging-gke",
			Target:        target,
			HasPDBBlocker: true,
			PDBWarnings:   []string{"PDB prod/checkout-pdb blocks disruptions (disruptionsAllowed=0)" + attack},
		},
	}
	resPDB := tui.RenderCanvas(pendingPDB, tui.CanvasState{PolicyMode: engine.PolicyPropose}, theme, 100, 28)
	if strings.Contains(resPDB.Content, "\x1b[2J") || strings.Contains(resPDB.Content, "\x1b]52;") {
		t.Fatalf("pending PDB leaked raw escape sequence: %q", resPDB.Content)
	}
	plainPDB := tui.SanitizeMultiline(resPDB.Content)
	for _, want := range []string{"PDB BLOCKER", "checkout-pdb", "[f]", "[x / Esc]"} {
		if !strings.Contains(plainPDB, want) {
			t.Errorf("pending PDB missing %q in:\n%s", want, plainPDB)
		}
	}
	assertRenderBoundsAndClean(t, "hitl-pending-pdb", resPDB.Content, 100, 28)

	// 3. Applied with RolloutStatus card — EVEN when DiffPreview is nil — and sanitized Rollout.Message.
	appliedNilDiff := &engine.ViewSpec{
		Kind:           engine.ViewDiffConfirmation,
		Title:          "Patch APPLIED: prod/checkout-api",
		Tier:           engine.TierSystem2Deep,
		AuditID:        "aud-hitl-42",
		ConfirmOutcome: "applied",
		Rollout: &engine.RolloutStatus{
			State:             "ready",
			Target:            target,
			DesiredReplicas:   4,
			UpdatedReplicas:   4,
			ReadyReplicas:     4,
			AvailableReplicas: 4,
			Generation:        3,
			ObservedGen:       3,
			ElapsedMs:         1250,
			Message:           "deployment prod/checkout-api ready" + attack,
		},
	}
	resRollout := tui.RenderCanvas(appliedNilDiff, tui.CanvasState{PolicyMode: engine.PolicyPropose}, theme, 100, 26)
	if strings.Contains(resRollout.Content, "\x1b[2J") || strings.Contains(resRollout.Content, "\x1b]52;") {
		t.Fatalf("applied rollout leaked raw escape sequence: %q", resRollout.Content)
	}
	plainRollout := tui.SanitizeMultiline(resRollout.Content)
	for _, want := range []string{"ROLLOUT WATCH", "READY", "4/4", "aud-hitl-42", ":undo aud-hitl-42 --dry-run", "deployment prod/checkout-api ready"} {
		if !strings.Contains(plainRollout, want) {
			t.Errorf("applied rollout (nil DiffPreview) missing %q in:\n%s", want, plainRollout)
		}
	}
	assertRenderBoundsAndClean(t, "hitl-rollout-nil-diff", resRollout.Content, 100, 26)

	// 4. All terminal outcomes render distinct outcome-specific banners & footers safely.
	for _, outcome := range []string{"rejected", "invalidated", "conflict", "denied"} {
		v := &engine.ViewSpec{
			Kind:           engine.ViewDiffConfirmation,
			Title:          "Patch " + strings.ToUpper(outcome),
			Tier:           engine.TierSystem2Deep,
			AuditID:        "aud-" + outcome,
			ConfirmOutcome: outcome,
			DiffPreview:    pendingClear.DiffPreview,
		}
		res := tui.RenderCanvas(v, tui.CanvasState{PolicyMode: engine.PolicyPropose}, theme, 100, 24)
		plain := tui.SanitizeMultiline(res.Content)
		if !strings.Contains(plain, strings.ToUpper(outcome)) || !strings.Contains(plain, "aud-"+outcome) {
			t.Errorf("outcome %s missing label/audit in:\n%s", outcome, plain)
		}
		assertRenderBoundsAndClean(t, "hitl-outcome-"+outcome, res.Content, 100, 24)
	}
}

func TestRenderHelpOverlayTwoColumnNoClipAnd96x12ScrollOverlays(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()
	km := tui.DefaultKeyMap()

	if sections := tui.HelpSections(km); len(sections) != 5 {
		t.Fatalf("HelpSections count = %d, want 5", len(sections))
	}

	// >= 94 width (innerW >= 92): uncapped scrollable two-column layout preserving >= 52 cols for left bindings and full right commands.
	wide := tui.RenderHelpOverlay(km, 0, theme, 96, 54)
	assertRenderBoundsAndClean(t, "help-two-col-96x54", wide.Content, 96, 54)
	plainWide := tui.SanitizeMultiline(wide.Content)
	for _, want := range []string{
		"diff: approve / force / reject",
		"resize / reset split",
		"expand/collapse topology",
		"all/selected wire edges",
		"Commands (:)",
		"models",
		"policy / mode",
		"dash",
		"split",
		"mouse",
		"by CC",
	} {
		if !strings.Contains(plainWide, want) {
			t.Errorf("96x54 HelpOverlay missing %q in:\n%s", want, plainWide)
		}
	}
	if strings.Contains(plainWide, "▄▀") {
		t.Errorf("96x54 HelpOverlay must not render the KAIS logo card:\n%s", plainWide)
	}

	// 96x12 scrolled reveals Overlays/ctrl+v/q and reports scroll progress.
	scrolled := tui.RenderHelpOverlay(km, 99, theme, 96, 12)
	assertRenderBoundsAndClean(t, "help-two-col-scrolled-96x12", scrolled.Content, 96, 12)
	plainScrolled := tui.SanitizeMultiline(scrolled.Content)
	for _, want := range []string{"Overlays", "ctrl+v", "q", "Lines "} {
		if !strings.Contains(plainScrolled, want) {
			t.Errorf("96x12 scrolled HelpOverlay missing %q in:\n%s", want, plainScrolled)
		}
	}

	// 80x24 (< 94 width): stacked fallback keeps full bindings unclipped and places uncapped Commands (:) below Overlays.
	stackedTop := tui.RenderHelpOverlay(km, 0, theme, 80, 24)
	assertRenderBoundsAndClean(t, "help-stacked-top-80x24", stackedTop.Content, 80, 24)
	if !strings.Contains(tui.SanitizeMultiline(stackedTop.Content), "Navigation") {
		t.Errorf("80x24 top missing Navigation")
	}
	stackedMid := tui.RenderHelpOverlay(km, 36, theme, 80, 24)
	assertRenderBoundsAndClean(t, "help-stacked-mid-80x24", stackedMid.Content, 80, 24)
	plainMid := tui.SanitizeMultiline(stackedMid.Content)
	for _, want := range []string{"diff: approve / force / reject", "resize / reset split", "Operations & Remote", "Overlays"} {
		if !strings.Contains(plainMid, want) {
			t.Errorf("80x24 mid HelpOverlay missing %q in:\n%s", want, plainMid)
		}
	}
	stackedCmds := tui.RenderHelpOverlay(km, 48, theme, 80, 24)
	assertRenderBoundsAndClean(t, "help-stacked-cmds-80x24", stackedCmds.Content, 80, 24)
	plainCmds := tui.SanitizeMultiline(stackedCmds.Content)
	for _, want := range []string{"Overlays", "Commands (:)", "models"} {
		if !strings.Contains(plainCmds, want) {
			t.Errorf("80x24 commands HelpOverlay missing %q in:\n%s", want, plainCmds)
		}
	}
	stackedBot := tui.RenderHelpOverlay(km, 999, theme, 80, 24)
	assertRenderBoundsAndClean(t, "help-stacked-bot-80x24", stackedBot.Content, 80, 24)
	plainBot := tui.SanitizeMultiline(stackedBot.Content)
	for _, want := range []string{"Inspection", "Resources"} {
		if !strings.Contains(plainBot, want) {
			t.Errorf("80x24 scrolled HelpOverlay missing %q in:\n%s", want, plainBot)
		}
	}

	// Tiny / degenerate viewports never panic and stay bounded.
	assertRenderBoundsAndClean(t, "help-40x10", tui.RenderHelpOverlay(km, 0, theme, 40, 10).Content, 40, 10)
	assertRenderBoundsAndClean(t, "help-0x0", tui.RenderHelpOverlay(km, 0, theme, 0, 0).Content, 0, 0)
}

func TestFormatCanvasPaneTitleNormalizationAndNamespaceOverride(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()

	cases := []struct {
		name string
		view *engine.ViewSpec
		ws   engine.WorkspaceState
		want string
	}{
		{
			name: "nil view",
			view: nil,
			ws:   engine.WorkspaceState{Namespace: "coda-omni"},
			want: "Workspace",
		},
		{
			name: "empty title avoids raw ViewKind slug",
			view: &engine.ViewSpec{Kind: engine.ViewPerformanceCanvas, Title: ""},
			ws:   engine.WorkspaceState{Namespace: "coda-omni"},
			want: "Performance (coda-omni)",
		},
		{
			name: "explicit :po -n payments overrides ws.Namespace without double append",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "PO (payments)"},
			ws:   engine.WorkspaceState{Namespace: "coda-omni"},
			want: "Pods (payments)",
		},
		{
			name: "all namespaces normalizes to (all)",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "PO (all namespaces)"},
			ws:   engine.WorkspaceState{Namespace: "coda-omni"},
			want: "Pods (all)",
		},
		{
			name: "namespaced title without parens appends ws.Namespace",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Pods"},
			ws:   engine.WorkspaceState{Namespace: "coda-omni"},
			want: "Pods (coda-omni)",
		},
		{
			name: "DEPLOY normalizes to Deployments",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "DEPLOY (all namespaces)"},
			ws:   engine.WorkspaceState{},
			want: "Deployments (all)",
		},
		{
			name: "cluster-scoped nodes strips cluster context noise",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "NO (prod-gke)"},
			ws:   engine.WorkspaceState{ClusterContext: "prod-gke", Namespace: "coda-omni"},
			want: "Nodes",
		},
		{
			name: "cluster-scoped namespaces clean title",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "NS (prod-gke)"},
			ws:   engine.WorkspaceState{ClusterContext: "prod-gke"},
			want: "Namespaces",
		},
		{
			name: "contexts/models/policy/audit clean global titles",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Kube Contexts"},
			want: "Contexts",
		},
		{
			name: "AI Models preserved",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "AI Models"},
			want: "AI Models",
		},
		{
			name: "Policy Modes preserved",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Policy Modes"},
			want: "Policy Modes",
		},
		{
			name: "Audit Log preserved",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Audit Log"},
			want: "Audit Log",
		},
		{
			name: "Dash SRE normalizes all namespaces",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Dash SRE (all namespaces)"},
			want: "Dash SRE (all)",
		},
		{
			name: "Dash Compute preserves namespace",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Dash Compute (coda-omni)"},
			want: "Dash Compute (coda-omni)",
		},
		{
			name: "Dash Net shortens verbose label",
			view: &engine.ViewSpec{Kind: engine.ViewTopologyGraph, Title: "Dash Net — NetworkPolicy & L4/L7 Topology (coda-omni)"},
			want: "Dash Net (coda-omni)",
		},
		{
			name: "Dash Topo formats Topology target with ws.Namespace",
			view: &engine.ViewSpec{
				Kind:  engine.ViewTopologyGraph,
				Title: "Dash Topo (top-down): svc/payments",
			},
			ws:   engine.WorkspaceState{Namespace: "coda-omni"},
			want: "Topology · svc/payments (coda-omni)",
		},
		{
			name: "Blast Radius honors embedded root namespace without double-appending ws.Namespace",
			view: &engine.ViewSpec{
				Kind:  engine.ViewTopologyGraph,
				Title: "Blast Radius (top-down): services/payments/api",
				Graph: &engine.BlastRadiusView{
					Root: engine.ResourceRef{Resource: "services", Namespace: "payments", Name: "api"},
				},
			},
			ws:   engine.WorkspaceState{Namespace: "coda-omni"},
			want: "Topology · svc/api (payments)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tui.FormatPaneTitle(tc.view, tc.ws)
			if got != tc.want {
				t.Errorf("FormatPaneTitle() = %q, want %q", got, tc.want)
			}
			for _, slug := range []string{"dynamic-table", "performance-canvas", "topology-graph", "log-anomaly", "diff-confirmation"} {
				if strings.Contains(strings.ToLower(got), slug) {
					t.Errorf("FormatPaneTitle leaked raw slug %q in %q", slug, got)
				}
			}
		})
	}

	t.Run("CanvasState Framed deduplicates title while preserving subtitle", func(t *testing.T) {
		t.Parallel()
		view := &engine.ViewSpec{
			Kind:     engine.ViewDynamicTable,
			Title:    "UNIQUE_FRAME_TITLE_MARKER",
			Subtitle: "Kopilot: local (gemma-4-26b-a4b-it) | Router: off",
			Tier:     engine.TierLocalFast,
			Columns: []engine.TableColumn{
				{Name: "ACTIVE", Key: "active"},
				{Name: "PROFILE", Key: "profile"},
				{Name: "ROLE", Key: "role"},
				{Name: "PROVIDER", Key: "provider"},
				{Name: "MODEL", Key: "model"},
				{Name: "STATUS", Key: "status"},
			},
			Rows: []engine.TableRow{
				{ID: "kopilot:local", Cells: []string{"*", "local", "kopilot", "openai-compat", "gemma-4-26b-a4b-it", "ready"}},
			},
		}
		if got := tui.ClassifyDynamicTable(view); got != tui.TableSubModeModelList {
			t.Fatalf("ClassifyDynamicTable(models) = %v, want TableSubModeModelList", got)
		}
		if ref := tui.TableRowRef(view, view.Rows, 0); ref != nil {
			t.Errorf("TableRowRef(models) = %+v, want nil", ref)
		}

		policyView := engine.FormatPolicyView("Policy Modes", "", "prod-gke", engine.PolicyObserve, false, engine.TierLocalFast, "tier0-local")
		if got := tui.ClassifyDynamicTable(policyView); got != tui.TableSubModePolicyList {
			t.Fatalf("ClassifyDynamicTable(policy) = %v, want TableSubModePolicyList", got)
		}
		if ref := tui.TableRowRef(policyView, policyView.Rows, 0); ref != nil {
			t.Errorf("TableRowRef(policy) = %+v, want nil", ref)
		}

		unframed := tui.RenderCanvas(view, tui.CanvasState{Framed: false}, theme, 100, 14)
		if !strings.Contains(tui.SanitizeMultiline(unframed.Content), "UNIQUE_FRAME_TITLE_MARKER") {
			t.Errorf("unframed RenderCanvas dropped title")
		}
		framed := tui.RenderCanvas(view, tui.CanvasState{Framed: true}, theme, 100, 14)
		plainFramed := tui.SanitizeMultiline(framed.Content)
		if strings.Contains(plainFramed, "UNIQUE_FRAME_TITLE_MARKER") {
			t.Errorf("framed RenderCanvas duplicated title in body:\n%s", plainFramed)
		}
		if !strings.Contains(plainFramed, "Kopilot: local") {
			t.Errorf("framed RenderCanvas dropped non-empty Subtitle:\n%s", plainFramed)
		}
	})
}

func TestRenderHelpOverlayWithVersionAndSanitization(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()
	km := tui.DefaultKeyMap()

	for _, vp := range []struct {
		name          string
		width, height int
	}{
		{name: "wide-96x44", width: 96, height: 44},
		{name: "medium-80x24", width: 80, height: 24},
		{name: "narrow-logo-76x24", width: 76, height: 24},
	} {
		t.Run(vp.name, func(t *testing.T) {
			t.Parallel()
			res := tui.RenderHelpOverlayWithVersion(km, 0, "v0.2.0", theme, vp.width, vp.height)
			assertRenderBoundsAndClean(t, vp.name, res.Content, vp.width, vp.height)
			plain := tui.SanitizeMultiline(res.Content)
			if !strings.Contains(plain, "v0.2.0") {
				t.Errorf("%s missing injected version v0.2.0:\n%s", vp.name, plain)
			}
			if !strings.Contains(plain, "by CC") {
				t.Errorf("%s missing brand credit 'by CC':\n%s", vp.name, plain)
			}
			if strings.Contains(plain, "v0.2.0-dev") {
				t.Errorf("%s leaked hardcoded v0.2.0-dev:\n%s", vp.name, plain)
			}
			for _, glyph := range []string{"█ ▄▀  ▄▀▄", "██▄   █▀█", "█  █  █ █"} {
				if strings.Contains(plain, glyph) {
					t.Errorf("%s must not render the KAIS logo card (%q):\n%s", vp.name, glyph, plain)
				}
			}
		})
	}

	t.Run("empty and control-only versions fall back to DefaultVersion", func(t *testing.T) {
		t.Parallel()
		for _, raw := range []string{"", "   ", "\x1b[31m\x1b[0m\r\n\x00\x7f"} {
			res := tui.RenderHelpOverlayWithVersion(km, 0, raw, theme, 96, 44)
			assertRenderBoundsAndClean(t, "fallback", res.Content, 96, 44)
			plain := tui.SanitizeMultiline(res.Content)
			if !strings.Contains(plain, tui.DefaultVersion) {
				t.Errorf("version %q expected fallback %q in:\n%s", raw, tui.DefaultVersion, plain)
			}
		}
	})

	t.Run("ANSI and control bytes in version are neutralized", func(t *testing.T) {
		t.Parallel()
		injected := "\x1b[2J\x1b]0;pwn\x07v0.2.0\x1b[31m\x7f\r"
		res := tui.RenderHelpOverlayWithVersion(km, 0, injected, theme, 96, 44)
		assertRenderBoundsAndClean(t, "sanitized-version", res.Content, 96, 44)
		plain := tui.SanitizeMultiline(res.Content)
		if !strings.Contains(plain, "v0.2.0") || strings.Contains(plain, "pwn") || strings.Contains(plain, "v0.2.0-dev") {
			t.Errorf("sanitized version rendered unexpectedly:\n%s", plain)
		}
	})

	t.Run("existing RenderHelpOverlay retains DefaultVersion fallback", func(t *testing.T) {
		t.Parallel()
		res := tui.RenderHelpOverlay(km, 0, theme, 96, 44)
		assertRenderBoundsAndClean(t, "default-wrapper", res.Content, 96, 44)
		if !strings.Contains(tui.SanitizeMultiline(res.Content), tui.DefaultVersion) {
			t.Errorf("RenderHelpOverlay missing DefaultVersion %q", tui.DefaultVersion)
		}
	})
}

func TestRenderLineWrappingAndHelpBudget(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()
	km := tui.DefaultKeyMap()

	t.Run("LogAnomaly wraps metrics, error clusters card, and scrubbed tail; NoWrap clips", func(t *testing.T) {
		t.Parallel()
		view := &engine.ViewSpec{
			Kind:  engine.ViewLogAnomaly,
			Title: "Logs: payments/checkout",
			Tier:  engine.TierLocalFast,
			LogAnomalies: &engine.LogAnomalyReport{
				Target:          engine.ResourceRef{Namespace: "payments", Name: "checkout-api-v2-very-long-pod-name"},
				TotalLines:      200,
				ErrorLines:      18,
				ErrorRatePerMin: 9.5,
				P50Ms:           11.2,
				P95Ms:           140.4,
				P99Ms:           420.8,
				Clusters: []engine.LogAnomalyCluster{
					{
						Level:      "ERROR",
						Count:      12,
						Signature:  "cluster-signature-alpha beta-gamma delta-epsilon zeta-eta theta-iota",
						SampleLine: "    sample-token-one sample-token-two sample-token-three https://example.com/very/long/path/without/spaces/that/exceeds/width",
					},
				},
			},
			Narrative: "2026-12-05T10:00:00Z ERROR first-part-of-tail\n    indented-tail-alpha indented-tail-beta indented-tail-gamma\n\n    after-blank-line 日本語テストメッセージCjkWrappingToken\x1b[31m\x1b]0;pwn\x07",
		}

		for _, w := range []int{44, 20, 4, 1} {
			wrapped := tui.RenderCanvas(view, tui.CanvasState{NoWrap: false}, theme, w, 40)
			assertRenderBoundsAndClean(t, fmt.Sprintf("log-wrap-w%d", w), wrapped.Content, w, 40)
		}

		wrapped := tui.RenderCanvas(view, tui.CanvasState{NoWrap: false}, theme, 44, 40)
		wrappedPlain := tui.SanitizeMultiline(wrapped.Content)
		for _, want := range []string{
			"p99=420.8ms",
			"theta-iota",
			"sample-token-three",
			"exceeds/width",
			"indented-tail-gamma",
			"日本語テストメッセージCjkWrappingToken",
		} {
			if !strings.Contains(wrappedPlain, want) {
				t.Errorf("wrapped LogAnomaly missing %q:\n%s", want, wrappedPlain)
			}
		}

		wrapped20 := tui.RenderCanvas(view, tui.CanvasState{NoWrap: false}, theme, 20, 40)
		assertRenderBoundsAndClean(t, "log-wrap-20-detail", wrapped20.Content, 20, 40)
		wrapped20Plain := tui.SanitizeMultiline(wrapped20.Content)
		for _, want := range []string{"日本語テスト", "oken", "exceeds/width"} {
			if !strings.Contains(wrapped20Plain, want) {
				t.Errorf("wrapped width=20 single-token split missing %q:\n%s", want, wrapped20Plain)
			}
		}
		if strings.Contains(wrappedPlain, "pwn") {
			t.Errorf("unsafe OSC payload leaked into wrapped LogAnomaly:\n%s", wrappedPlain)
		}
		if wrapped.MaxScroll <= 0 && wrapped.TotalLines > 35 {
			t.Errorf("expected positive MaxScroll when wrapped lines exceed viewport")
		}

		noWrap := tui.RenderCanvas(view, tui.CanvasState{NoWrap: true}, theme, 44, 40)
		assertRenderBoundsAndClean(t, "log-nowrap", noWrap.Content, 44, 40)
		if noWrap.TotalLines >= wrapped.TotalLines {
			t.Errorf("expected wrapping to increase TotalLines: wrapped=%d noWrap=%d", wrapped.TotalLines, noWrap.TotalLines)
		}
		noWrapPlain := tui.SanitizeMultiline(noWrap.Content)
		if strings.Contains(noWrapPlain, "theta-iota") {
			t.Errorf("NoWrap=true should clip overflowing cluster token, got:\n%s", noWrapPlain)
		}
	})

	t.Run("PerformanceCanvas and Detail/YAML wrap and respect NoWrap", func(t *testing.T) {
		t.Parallel()
		perfView := &engine.ViewSpec{
			Kind:  engine.ViewPerformanceCanvas,
			Title: "Perf: checkout",
			Tier:  engine.TierLocalFast,
			Performance: &engine.AppPerformanceReport{
				Summary:    "summary-alpha summary-beta summary-gamma summary-delta-end",
				LogSamples: []string{"sample-word-one sample-word-two sample-word-three sample-word-four-end"},
			},
		}
		perfWrap := tui.RenderCanvas(perfView, tui.CanvasState{NoWrap: false}, theme, 42, 30)
		assertRenderBoundsAndClean(t, "perf-wrap", perfWrap.Content, 42, 30)
		for _, want := range []string{"summary-delta-end", "sample-word-four-end"} {
			if !strings.Contains(tui.SanitizeMultiline(perfWrap.Content), want) {
				t.Errorf("wrapped PerformanceCanvas missing %q:\n%s", want, tui.SanitizeMultiline(perfWrap.Content))
			}
		}
		perfNoWrap := tui.RenderCanvas(perfView, tui.CanvasState{NoWrap: true}, theme, 42, 30)
		assertRenderBoundsAndClean(t, "perf-nowrap", perfNoWrap.Content, 42, 30)
		if perfNoWrap.TotalLines >= perfWrap.TotalLines {
			t.Errorf("PerformanceCanvas NoWrap=%d should have fewer lines than wrapped=%d", perfNoWrap.TotalLines, perfWrap.TotalLines)
		}

		yamlView := &engine.ViewSpec{
			Kind:  engine.ViewDynamicTable,
			Title: "YAML: Pod payments/api",
			Tier:  engine.TierLocalFast,
			Columns: []engine.TableColumn{
				{Name: "FIELD", Key: "field"},
				{Name: "VALUE", Key: "value"},
			},
			Rows: []engine.TableRow{
				{ID: "pod-summary", Cells: []string{"Summary", "yaml-summary-one yaml-summary-two yaml-summary-three yaml-summary-end"}},
			},
			Narrative: "spec:\n  containers:\n    - args: [\"--first-flag=alpha\", \"--second-flag=beta\", \"--third-flag=gamma-end\"]",
		}
		yamlWrap := tui.RenderCanvas(yamlView, tui.CanvasState{NoWrap: false}, theme, 40, 20)
		assertRenderBoundsAndClean(t, "yaml-wrap", yamlWrap.Content, 40, 20)
		yamlPlain := tui.SanitizeMultiline(yamlWrap.Content)
		for _, want := range []string{"yaml-summary-end", "gamma-end"} {
			if !strings.Contains(yamlPlain, want) {
				t.Errorf("wrapped Detail/YAML missing %q:\n%s", want, yamlPlain)
			}
		}
		yamlNoWrap := tui.RenderCanvas(yamlView, tui.CanvasState{NoWrap: true}, theme, 40, 20)
		assertRenderBoundsAndClean(t, "yaml-nowrap", yamlNoWrap.Content, 40, 20)
		if yamlNoWrap.TotalLines >= yamlWrap.TotalLines {
			t.Errorf("Detail/YAML NoWrap=%d should have fewer lines than wrapped=%d", yamlNoWrap.TotalLines, yamlWrap.TotalLines)
		}
	})

	t.Run("HelpOverlay documents w, topology keys, and Kopilot scroll with uncapped scrollable layout", func(t *testing.T) {
		t.Parallel()
		res96 := tui.RenderHelpOverlay(km, 0, theme, 96, 44)
		assertRenderBoundsAndClean(t, "help-96x44", res96.Content, 96, 44)
		plain := tui.SanitizeMultiline(res96.Content)
		if !strings.Contains(plain, "toggle line wrap") || !strings.Contains(plain, "scroll transcript") {
			t.Errorf("Help overlay missing wrap or Kopilot scroll help:\n%s", plain)
		}
		if res96.TotalLines <= 40 {
			t.Errorf("Uncapped Help overlay at 96x44 expected TotalLines > 40, got %d", res96.TotalLines)
		}
		if res96.MaxScroll <= 0 {
			t.Errorf("Help overlay at 96x44 expected MaxScroll > 0 for uncapped scrollable Help, got %d", res96.MaxScroll)
		}
		tall := tui.RenderHelpOverlay(km, 0, theme, 96, res96.TotalLines+10)
		assertRenderBoundsAndClean(t, "help-96-tall", tall.Content, 96, res96.TotalLines+10)
		if tall.MaxScroll != 0 {
			t.Errorf("Help overlay with full height expected MaxScroll=0, got %d (TotalLines=%d)", tall.MaxScroll, tall.TotalLines)
		}
		res12 := tui.RenderHelpOverlay(km, 0, theme, 96, 12)
		assertRenderBoundsAndClean(t, "help-96x12", res12.Content, 96, 12)
		if res12.MaxScroll <= 0 {
			t.Errorf("Help overlay at 96x12 expected MaxScroll > 0, got %d", res12.MaxScroll)
		}
	})

	t.Run("Deep indentation caps continuation indent at floor(W/3) and W<=0 yields zero lines", func(t *testing.T) {
		t.Parallel()
		deepView := &engine.ViewSpec{
			Kind:      engine.ViewLogAnomaly,
			Title:     "Logs: indent",
			Tier:      engine.TierLocalFast,
			Narrative: strings.Repeat(" ", 20) + "deep-token-one deep-token-two deep-token-three",
		}
		res := tui.RenderCanvas(deepView, tui.CanvasState{NoWrap: false}, theme, 36, 20)
		assertRenderBoundsAndClean(t, "deep-indent-36", res.Content, 36, 20)
		plain := tui.SanitizeMultiline(res.Content)
		wantCont := "\n" + strings.Repeat(" ", 12) + "deep-token-"
		if !strings.Contains(plain, wantCont) {
			t.Errorf("expected continuation line capped at 12 spaces (%q):\n%s", wantCont, plain)
		}

		zeroRes := tui.RenderCanvas(deepView, tui.CanvasState{NoWrap: false}, theme, 0, 10)
		if zeroRes.Content != "" {
			t.Errorf("expected empty content for width=0, got %q", zeroRes.Content)
		}
	})
}

func TestRenderDynamicTableSortIndicatorWidthRightAlignAndMutedDash(t *testing.T) {
	t.Parallel()

	theme := tui.DefaultTheme()
	view := &engine.ViewSpec{
		Kind:  engine.ViewDynamicTable,
		Title: "Pods (prod)",
		Tier:  engine.TierLocalFast,
		Columns: []engine.TableColumn{
			{Name: "NAME", Key: "name"},
			{Name: "CPU", Key: "cpu", Align: "right"},
			{Name: "%CPU/L", Key: "%cpu/l", Align: "right"},
			{Name: "ALLOWED", Key: "allowed", Align: "right"},
			{Name: "AGE", Key: "age", Align: "right"},
		},
		Rows: []engine.TableRow{
			{ID: "prod/api-0", Cells: []string{"api-0", "45m", "92%", "0", "5m"}, Severity: engine.SeverityWarning},
			{ID: "prod/api-1", Cells: []string{"api-1", "-", "-", "1", "12m"}, Severity: engine.SeverityWarning},
		},
		TableMeta: &engine.TableMetadata{
			Customizable: true,
			Sort:         &engine.SortSpec{Column: "CPU", Ascending: false},
		},
	}

	res := tui.RenderCanvas(view, tui.CanvasState{}, theme, 60, 14)
	assertRenderBoundsAndClean(t, "sort-width-right-align", res.Content, 60, 14)
	plain := tui.SanitizeMultiline(res.Content)
	if !strings.Contains(plain, "CPU ▼") {
		t.Errorf("expected full untruncated 'CPU ▼' sort indicator in header:\n%s", plain)
	}
	// Right-aligned "45m" under "CPU ▼" (width 5) -> "  45m"
	if !strings.Contains(plain, "  45m") {
		t.Errorf("expected right-aligned '  45m' under 'CPU ▼':\n%s", plain)
	}

	// Narrower width budget must still preserve "CPU ▼" without truncating the 3-char header to "CP..." or "C▼".
	narrow := tui.RenderCanvas(view, tui.CanvasState{}, theme, 42, 12)
	narrowPlain := tui.SanitizeMultiline(narrow.Content)
	if !strings.Contains(narrowPlain, "CPU ▼") {
		t.Errorf("narrow layout truncated 'CPU ▼':\n%s", narrowPlain)
	}

	// Verify "-" metric cell renders identically muted whether row.Severity is SeverityWarning or empty,
	// whereas "92%" (%CPU/L >=90) renders distinct critical style.
	rowWarn := &engine.ViewSpec{
		Kind:      engine.ViewDynamicTable,
		Title:     "Pods (prod)",
		Tier:      engine.TierLocalFast,
		Columns:   []engine.TableColumn{{Name: "NAME", Key: "name"}, {Name: "%CPU/L", Key: "%cpu/l", Align: "right"}, {Name: "ALLOWED", Key: "allowed", Align: "right"}},
		Rows:      []engine.TableRow{{ID: "1", Cells: []string{"a", "-", "0"}, Severity: engine.SeverityWarning}},
		TableMeta: &engine.TableMetadata{Customizable: true},
	}
	rowCalm := &engine.ViewSpec{
		Kind:      engine.ViewDynamicTable,
		Title:     "Pods (prod)",
		Tier:      engine.TierLocalFast,
		Columns:   rowWarn.Columns,
		Rows:      []engine.TableRow{{ID: "1", Cells: []string{"a", "-", "0"}}},
		TableMeta: &engine.TableMetadata{Customizable: true},
	}
	ansiWarn := tui.RenderCanvas(rowWarn, tui.CanvasState{Cursor: 99}, theme, 40, 10).Content
	ansiCalm := tui.RenderCanvas(rowCalm, tui.CanvasState{Cursor: 99}, theme, 40, 10).Content
	if ansiWarn != ansiCalm {
		t.Errorf("expected '-' and ALLOWED to use role styles regardless of row.Severity")
	}
}

func TestRenderHelpOverlayUncappedScrollableWideAndNarrow(t *testing.T) {
	t.Parallel()

	km := tui.DefaultKeyMap()
	theme := tui.DefaultTheme()

	res132 := tui.RenderHelpOverlay(km, 0, theme, 132, 34)
	assertRenderBoundsAndClean(t, "help-uncapped-132x34", res132.Content, 132, 34)
	if res132.TotalLines <= 40 {
		t.Fatalf("HelpOverlay TotalLines = %d, want > 40 (uncapped scrollable)", res132.TotalLines)
	}
	if res132.MaxScroll <= 0 {
		t.Fatalf("HelpOverlay 132x34 MaxScroll = %d, want > 0", res132.MaxScroll)
	}
	plainTop := tui.SanitizeMultiline(res132.Content)
	for _, want := range []string{"expand/collapse topology", "all/selected wire edges", "Lines "} {
		if !strings.Contains(plainTop, want) {
			t.Errorf("HelpOverlay 132x34 top missing %q:\n%s", want, plainTop)
		}
	}

	resBot := tui.RenderHelpOverlay(km, res132.MaxScroll, theme, 132, 34)
	assertRenderBoundsAndClean(t, "help-uncapped-bot-132x34", resBot.Content, 132, 34)
	plainBot := tui.SanitizeMultiline(resBot.Content)
	for _, want := range []string{"ctrl+y", "shift+enter", "Overlays", "ctrl+v"} {
		if !strings.Contains(plainBot, want) {
			t.Errorf("HelpOverlay 132x34 bottom missing %q:\n%s", want, plainBot)
		}
	}
	// The right-hand command column is shorter than the keybinding column (no logo card), so
	// its tail ("Resources") is reachable somewhere across the scroll range, not pinned to the bottom.
	if !strings.Contains(plainTop+plainBot, "Resources") {
		t.Errorf("HelpOverlay 132x34 missing \"Resources\" across scroll range")
	}

	fullTall := tui.RenderHelpOverlay(km, 0, theme, 132, res132.TotalLines+10)
	if fullTall.MaxScroll != 0 {
		t.Errorf("HelpOverlay full-height MaxScroll = %d, want 0", fullTall.MaxScroll)
	}
}

func TestFormatPaneTitleCoversAll21AliasedResources(t *testing.T) {
	t.Parallel()

	cases := []struct {
		raw  string
		want string
	}{
		{"PO (prod)", "Pods (prod)"},
		{"NO (prod-gke)", "Nodes"},
		{"DEPLOY (prod)", "Deployments (prod)"},
		{"STS (prod)", "StatefulSets (prod)"},
		{"DS (prod)", "DaemonSets (prod)"},
		{"RS (prod)", "ReplicaSets (prod)"},
		{"JOB (prod)", "Jobs (prod)"},
		{"CJ (prod)", "CronJobs (prod)"},
		{"SVC (prod)", "Services (prod)"},
		{"ING (prod)", "Ingresses (prod)"},
		{"EPS (prod)", "EndpointSlices (prod)"},
		{"ENDPOINTSLICES (prod)", "EndpointSlices (prod)"},
		{"EP (prod)", "Endpoints (prod)"},
		{"ENDPOINTS (prod)", "Endpoints (prod)"},
		{"NETPOL (prod)", "NetworkPolicies (prod)"},
		{"EV (prod)", "Events (prod)"},
		{"CM (prod)", "ConfigMaps (prod)"},
		{"SEC (prod)", "Secrets (prod)"},
		{"PVC (prod)", "PVCs (prod)"},
		{"PERSISTENTVOLUMECLAIMS (prod)", "PVCs (prod)"},
		{"PV (prod-gke)", "PersistentVolumes"},
		{"HPA (prod)", "HPAs (prod)"},
		{"PDB (prod)", "PDBs (prod)"},
		{"NS", "Namespaces"},
		{"CRD (prod-gke)", "CRDs"},
		{"CUSTOMRESOURCEDEFINITIONS (prod-gke)", "CRDs"},
	}

	ws := engine.WorkspaceState{ClusterContext: "prod-gke", Namespace: "default"}
	for _, tc := range cases {
		v := &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: tc.raw}
		if got := tui.FormatPaneTitle(v, ws); got != tc.want {
			t.Errorf("FormatPaneTitle(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestFormatPaneTitleGatewayAPIConditionStylingAndSplitLayout(t *testing.T) {
	t.Parallel()

	theme := tui.DefaultTheme()
	ws := engine.WorkspaceState{ClusterContext: "prod-gke", Namespace: "codahive"}

	titleCases := []struct {
		raw  string
		want string
	}{
		{"GTW (codahive)", "Gateways (codahive)"},
		{"GATEWAYS (codahive)", "Gateways (codahive)"},
		{"GATEWAYS.GATEWAY.NETWORKING.K8S.IO (codahive)", "Gateways (codahive)"},
		{"GC (prod-gke)", "GatewayClasses"},
		{"GATEWAYCLASS (prod-gke)", "GatewayClasses"},
		{"GATEWAYCLASSES.GATEWAY.NETWORKING.K8S.IO (prod-gke)", "GatewayClasses"},
		{"HTTPROUTE (codahive)", "HTTPRoutes (codahive)"},
		{"HTTPROUTES.GATEWAY.NETWORKING.K8S.IO (codahive)", "HTTPRoutes (codahive)"},
		{"GRPCROUTE (codahive)", "GRPCRoutes (codahive)"},
		{"GRPCROUTES.GATEWAY.NETWORKING.K8S.IO (codahive)", "GRPCRoutes (codahive)"},
		{"REFGRANT (codahive)", "ReferenceGrants (codahive)"},
		{"REFERENCEGRANTS.GATEWAY.NETWORKING.K8S.IO (codahive)", "ReferenceGrants (codahive)"},
	}
	for _, tc := range titleCases {
		v := &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: tc.raw}
		if got := tui.FormatPaneTitle(v, ws); got != tc.want {
			t.Errorf("FormatPaneTitle(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	cols := []engine.TableColumn{
		{Name: "NAME", Key: "name"},
		{Name: "PROGRAMMED", Key: "programmed"},
		{Name: "ACCEPTED", Key: "accepted"},
		{Name: "RESOLVED-REFS", Key: "resolved_refs"},
	}
	condWarn := &engine.ViewSpec{
		Kind:      engine.ViewDynamicTable,
		Title:     "Gateways (codahive)",
		Tier:      engine.TierLocalFast,
		Columns:   cols,
		Rows:      []engine.TableRow{{ID: "1", Cells: []string{"codahive", "True", "False", "Unknown"}, Severity: engine.SeverityWarning}},
		TableMeta: &engine.TableMetadata{Customizable: true},
	}
	condCalm := &engine.ViewSpec{
		Kind:      engine.ViewDynamicTable,
		Title:     "Gateways (codahive)",
		Tier:      engine.TierLocalFast,
		Columns:   cols,
		Rows:      []engine.TableRow{{ID: "1", Cells: []string{"codahive", "True", "False", "Unknown"}}},
		TableMeta: &engine.TableMetadata{Customizable: true},
	}
	ansiWarn := tui.RenderCanvas(condWarn, tui.CanvasState{Cursor: 99}, theme, 70, 10).Content
	ansiCalm := tui.RenderCanvas(condCalm, tui.CanvasState{Cursor: 99}, theme, 70, 10).Content
	if ansiWarn != ansiCalm {
		t.Errorf("expected PROGRAMMED/ACCEPTED/RESOLVED-REFS cells to use roleCondition styles regardless of row.Severity")
	}

	condFlip := &engine.ViewSpec{
		Kind:      engine.ViewDynamicTable,
		Title:     "Gateways (codahive)",
		Tier:      engine.TierLocalFast,
		Columns:   cols,
		Rows:      []engine.TableRow{{ID: "1", Cells: []string{"codahive", "False", "Unknown", "True"}}},
		TableMeta: &engine.TableMetadata{Customizable: true},
	}
	ansiFlip := tui.RenderCanvas(condFlip, tui.CanvasState{Cursor: 99}, theme, 70, 10).Content
	if strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(ansiCalm, "True", "X"), "False", "X"), "Unknown", "X") ==
		strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(ansiFlip, "True", "X"), "False", "X"), "Unknown", "X") {
		t.Errorf("expected True/False/Unknown in roleCondition cells to emit distinct SGR styling")
	}

	httpView := &engine.ViewSpec{
		Kind:  engine.ViewDynamicTable,
		Title: "HTTPRoutes (codahive)",
		Tier:  engine.TierLocalFast,
		Columns: []engine.TableColumn{
			{Name: "NAME", Key: "name"},
			{Name: "PARENTS", Key: "parents"},
			{Name: "RULES", Key: "rules", Align: "right"},
			{Name: "HOSTNAMES", Key: "hostnames"},
			{Name: "ACCEPTED", Key: "accepted"},
			{Name: "RESOLVED-REFS", Key: "resolved_refs"},
		},
		Rows: []engine.TableRow{
			{ID: "r1", Cells: []string{"api-route", "codahive", "3", "api.codahive.example.com,admin.codahive.example.com", "True", "Unknown"}},
		},
		TableMeta: &engine.TableMetadata{Customizable: true},
	}
	splitRes := tui.RenderCanvas(httpView, tui.CanvasState{}, theme, 64, 10)
	assertRenderBoundsAndClean(t, "gateway-split-layout", splitRes.Content, 64, 10)
	splitPlain := tui.SanitizeMultiline(splitRes.Content)
	for _, want := range []string{"api-route", "RULES", "PARENTS", "ACCEPTED", "RESOLVED-REFS", "3", "True", "Unknown"} {
		if !strings.Contains(splitPlain, want) {
			t.Errorf("compact Gateway API layout missing %q in:\n%s", want, splitPlain)
		}
	}

	graphView := &engine.ViewSpec{
		Kind:    engine.ViewTopologyGraph,
		Title:   "Blast Radius: codahive/codahive",
		Tier:    engine.TierLocalFast,
		Cockpit: &engine.CockpitSummary{},
		Graph: &engine.BlastRadiusView{
			Root: engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways", Namespace: "codahive", Name: "codahive"},
			Nodes: []engine.GraphNode{
				{ID: "gtw", Ref: engine.ResourceRef{Resource: "gateways", Namespace: "codahive", Name: "codahive"}},
				{ID: "gc", Ref: engine.ResourceRef{Resource: "gatewayclasses", Name: "gke-l7-global"}},
				{ID: "grpc", Ref: engine.ResourceRef{Resource: "grpcroutes", Namespace: "codahive", Name: "orders-rpc"}},
				{ID: "rg", Ref: engine.ResourceRef{Resource: "referencegrants", Namespace: "codahive", Name: "allow-shared"}},
			},
			Edges: []engine.GraphEdge{
				{From: "gtw", To: "gc", Relation: "class"},
				{From: "gtw", To: "grpc", Relation: "parent"},
				{From: "grpc", To: "rg", Relation: "grants"},
			},
		},
	}
	if got := tui.FormatPaneTitle(graphView, ws); got != "Topology · gateway/codahive (codahive)" {
		t.Errorf("FormatPaneTitle(graphView) = %q, want %q", got, "Topology · gateway/codahive (codahive)")
	}
	graphRes := tui.RenderCanvas(graphView, tui.CanvasState{}, theme, 120, 24)
	assertRenderBoundsAndClean(t, "gateway-topology", graphRes.Content, 120, 24)
	graphPlain := tui.SanitizeMultiline(graphRes.Content)
	for _, want := range []string{"▸ gateway", "· gc", "· grpcroute", "· refgrant"} {
		if !strings.Contains(graphPlain, want) {
			t.Errorf("topology graph missing shortGraphKind %q in:\n%s", want, graphPlain)
		}
	}
	for _, badCard := range []string{"▸ gateways", "· gatewayclasses", "· grpcroutes", "· referencegrants"} {
		if strings.Contains(graphPlain, badCard) {
			t.Errorf("topology graph leaked unshortened card kind %q in:\n%s", badCard, graphPlain)
		}
	}
}

func TestDashNetAndPerfDegradedSourcesRendering(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()

	rep := &engine.HealthReport{
		ClusterContext: "autopilot-gke",
		Namespace:      "prod",
		Score:          85,
		Findings: []engine.Finding{
			{
				ID:       "f1",
				Analyzer: "fqdn_network_policy_audit",
				Severity: engine.SeverityWarning,
				Resource: engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha3", Resource: "fqdnnetworkpolicies", Namespace: "prod", Name: "api-egress"},
				Title:    "FQDNNetworkPolicy Missing CoreDNS Egress",
				Message:  "missing port 53",
			},
		},
	}
	netGraph := &engine.BlastRadiusView{
		Root:      engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha3", Resource: "fqdnnetworkpolicies", Namespace: "prod", Name: "api-egress"},
		Direction: "top-down",
		Nodes: []engine.GraphNode{
			{ID: "fqdnnetworkpolicies/prod/api-egress", Ref: engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha3", Resource: "fqdnnetworkpolicies", Namespace: "prod", Name: "api-egress"}},
			{ID: "pods/kube-system/anetd-node1", Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "kube-system", Name: "anetd-node1"}, Status: "CrashLoopBackOff"},
			{ID: "pods/prod/payments-0", Ref: *samplePodRef("prod", "payments-0")},
			{ID: "nodes/gke-node-1", Ref: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "gke-node-1"}},
			{ID: "fqdns/api.stripe.com", Ref: engine.ResourceRef{Version: "v1", Resource: "fqdns", Name: "api.stripe.com"}},
		},
		Edges: []engine.GraphEdge{
			{From: "fqdnnetworkpolicies/prod/api-egress", To: "pods/prod/payments-0", Relation: "missing-coredns-egress", Broken: true},
			{From: "pods/kube-system/anetd-node1", To: "nodes/gke-node-1", Relation: "datapath-on", Broken: true},
			{From: "pods/prod/payments-0", To: "fqdns/api.stripe.com", Relation: "dropped-flow", Broken: true},
		},
	}

	degradedSig := &engine.NetworkSignals{
		Available:      false,
		Source:         "unavailable",
		DegradedReason: "kube-system pods/proxy denied (Autopilot RBAC); configure MCPPresetPrometheus for GMP PromQL",
	}
	dashView := engine.FormatDashNetViewWithSignals(rep, netGraph, degradedSig, true, "tier0-local")
	for _, w := range []int{110, 70, 44} {
		res := tui.RenderCanvas(dashView, tui.CanvasState{Cursor: 0}, theme, w, 36)
		assertRenderBoundsAndClean(t, fmt.Sprintf("dash-net-degraded-%d", w), res.Content, w, 36)
		plain := tui.SanitizeMultiline(res.Content)
		if !strings.Contains(plain, "DEGRADED") || !strings.Contains(plain, "MCPPresetPrometheus") {
			t.Errorf("width=%d :dash net missing Cockpit.DegradedSources / MCPPresetPrometheus guidance:\n%s", w, plain)
		}
		if w >= 52 {
			for _, wantKind := range []string{"fqdnnp", "anetd", "fqdn"} {
				if !strings.Contains(plain, wantKind) {
					t.Errorf("width=%d :dash net topology missing short kind %q:\n%s", w, wantKind, plain)
				}
			}
			for _, badKind := range []string{"▸ fqdnnetworkpolicies", "· fqdnnetworkpolicies", "▸ fqdns", "· fqdns"} {
				if strings.Contains(plain, badKind) {
					t.Errorf("width=%d :dash net topology leaked unshortened card kind %q:\n%s", w, badKind, plain)
				}
			}
		}
	}

	// Active DPv2 signals in :dash net and perf (including conditional L7 off).
	activeSig := &engine.NetworkSignals{
		Available:         true,
		Source:            "anetd-metrics",
		EgressFlowsPerS:   42.0,
		IngressFlowsPerS:  38.0,
		DropRatePerS:      2.5,
		TCPRSTRatePerS:    6.0,
		ConntrackUsagePct: 68.5,
		HealthyAnetdPods:  2,
		TotalAnetdPods:    3,
		ScrapedNodes:      3,
		DNSAvailable:      false,
		HTTPL7Available:   false,
		TopDropReasons:    []engine.DropReasonCount{{Reason: "POLICY_DENIED", Total: 25, RatePerS: 2.5}},
	}
	activeDash := engine.FormatDashNetViewWithSignals(rep, netGraph, activeSig, true, "tier0-local")
	activeDashRes := tui.RenderCanvas(activeDash, tui.CanvasState{}, theme, 110, 32)
	assertRenderBoundsAndClean(t, "dash-net-active-110", activeDashRes.Content, 110, 32)
	activeDashPlain := tui.SanitizeMultiline(activeDashRes.Content)
	for _, want := range []string{"POLICY DROPS/S", "TCP RST/S", "ANETD HEALTH", "2/3 ready"} {
		if !strings.Contains(activeDashPlain, want) {
			t.Errorf(":dash net active missing %q:\n%s", want, activeDashPlain)
		}
	}

	perfActive := &engine.ViewSpec{
		Kind:  engine.ViewPerformanceCanvas,
		Title: "Performance · payments",
		Tier:  engine.TierLocalFast,
		Performance: &engine.AppPerformanceReport{
			Target:         *samplePodRef("prod", "payments-0"),
			NetworkSignals: activeSig,
		},
	}
	perfRes := tui.RenderCanvas(perfActive, tui.CanvasState{}, theme, 104, 34)
	assertRenderBoundsAndClean(t, "perf-dpv2-active-104", perfRes.Content, 104, 34)
	perfPlain := tui.SanitizeMultiline(perfRes.Content)
	for _, want := range []string{"DPv2 / eBPF SIGNALS", "POLICY_DENIED", "68.5%", "2/3", "n/a (L7 off)"} {
		if !strings.Contains(perfPlain, want) {
			t.Errorf("perf active DPv2 card missing %q:\n%s", want, perfPlain)
		}
	}

	perfDegraded := &engine.ViewSpec{
		Kind:  engine.ViewPerformanceCanvas,
		Title: "Performance · payments",
		Tier:  engine.TierLocalFast,
		Performance: &engine.AppPerformanceReport{
			Target:          *samplePodRef("prod", "payments-0"),
			NetworkSignals:  degradedSig,
			DegradedSources: []string{"network: kube-system pods/proxy denied (Autopilot RBAC); configure MCPPresetPrometheus"},
		},
	}
	perfDegRes := tui.RenderCanvas(perfDegraded, tui.CanvasState{}, theme, 104, 34)
	assertRenderBoundsAndClean(t, "perf-dpv2-degraded-104", perfDegRes.Content, 104, 34)
	perfDegPlain := tui.SanitizeMultiline(perfDegRes.Content)
	for _, want := range []string{"DEGRADED SOURCES", "DPv2 / eBPF SIGNALS", "unavailable", "MCPPresetPrometheus"} {
		if !strings.Contains(perfDegPlain, want) {
			t.Errorf("perf degraded DPv2 card missing %q:\n%s", want, perfDegPlain)
		}
	}
}

func TestFlowsCommandParsingSortAndPaneTitles(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()
	ws := engine.WorkspaceState{ClusterContext: "prod-gke", Namespace: "prod"}

	titleCases := []struct {
		raw  string
		want string
	}{
		{"FQDNNP (prod)", "FQDNNetworkPolicies (prod)"},
		{"FQDNNETWORKPOLICY (prod)", "FQDNNetworkPolicies (prod)"},
		{"FQDNNETWORKPOLICIES.NETWORKING.GKE.IO (prod)", "FQDNNetworkPolicies (prod)"},
		{"NETLOG (prod-gke)", "NetworkLoggings"},
		{"NETWORKLOGGING (prod)", "NetworkLoggings"},
		{"NETWORKLOGGINGS.NETWORKING.GKE.IO (prod)", "NetworkLoggings"},
		{"SNEG (prod)", "ServiceNetworkEndpointGroups (prod)"},
		{"SERVICENETWORKENDPOINTGROUP (prod)", "ServiceNetworkEndpointGroups (prod)"},
		{"SERVICENETWORKENDPOINTGROUPS.NETWORKING.GKE.IO (prod)", "ServiceNetworkEndpointGroups (prod)"},
		{"Hubble Network Flows (all namespaces)", "Hubble Network Flows (all)"},
		{"FLOWS (prod)", "Flows (prod)"},
	}
	for _, tc := range titleCases {
		v := &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: tc.raw}
		if got := tui.FormatPaneTitle(v, ws); got != tc.want {
			t.Errorf("FormatPaneTitle(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	// NetworkLogging CONDITION / ALLOW-LOG / DENY-LOG polarity (Error=False must be non-red healthy!).
	nlCols := []engine.TableColumn{
		{Name: "NAME", Key: "name"},
		{Name: "ALLOW-LOG", Key: "allow-log"},
		{Name: "DENY-LOG", Key: "deny-log"},
		{Name: "CONDITION", Key: "condition"},
	}
	nlHealthy := &engine.ViewSpec{
		Kind:    engine.ViewDynamicTable,
		Title:   "NetworkLoggings",
		Tier:    engine.TierLocalFast,
		Columns: nlCols,
		Rows: []engine.TableRow{
			{ID: "nl-ok", Cells: []string{"default", "false", "true", "Error=False"}, Severity: engine.SeverityWarning}, // Row severity intentionally mismatched to verify column roles take precedence.
		},
	}
	nlTrueRef := &engine.ViewSpec{
		Kind:    engine.ViewDynamicTable,
		Title:   "NetworkLoggings",
		Tier:    engine.TierLocalFast,
		Columns: nlCols,
		Rows: []engine.TableRow{
			{ID: "nl-ok", Cells: []string{"default", "false", "true", "True"}},
		},
	}
	nlWarnCrit := &engine.ViewSpec{
		Kind:    engine.ViewDynamicTable,
		Title:   "NetworkLoggings",
		Tier:    engine.TierLocalFast,
		Columns: nlCols,
		Rows: []engine.TableRow{
			{ID: "nl-bad", Cells: []string{"default", "true", "false", "Error=True"}},
		},
	}
	ansiNLHealthy := tui.RenderCanvas(nlHealthy, tui.CanvasState{Cursor: 99}, theme, 80, 10).Content
	ansiNLTrue := tui.RenderCanvas(nlTrueRef, tui.CanvasState{Cursor: 99}, theme, 80, 10).Content
	ansiNLBad := tui.RenderCanvas(nlWarnCrit, tui.CanvasState{Cursor: 99}, theme, 80, 10).Content

	norm := func(s string) string {
		s = strings.ReplaceAll(s, "Error=False", "CONDVAL____")
		s = strings.ReplaceAll(s, "Error=True", "CONDVAL___")
		s = strings.ReplaceAll(s, "True", "CONDVAL____")
		return s
	}
	// Extract data row (last line).
	lastLine := func(s string) string {
		lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
		return lines[len(lines)-1]
	}
	sgrPrefixFor := func(line, token string) string {
		idx := strings.Index(line, token)
		if idx < 0 {
			return ""
		}
		start := strings.LastIndex(line[:idx], "\x1b[")
		if start < 0 {
			return ""
		}
		return line[start:idx]
	}
	healthyPrefix := sgrPrefixFor(lastLine(ansiNLHealthy), "Error=False")
	truePrefix := sgrPrefixFor(lastLine(ansiNLTrue), "True")
	if healthyPrefix == "" || healthyPrefix != truePrefix {
		t.Errorf("expected CONDITION=Error=False SGR (%q) to equal healthy True SGR (%q) regardless of row.Severity", healthyPrefix, truePrefix)
	}
	critPrefix := sgrPrefixFor(lastLine(ansiNLBad), "Error=True")
	if critPrefix == "" || critPrefix == healthyPrefix {
		t.Errorf("expected Error=True SGR (%q) to differ from healthy Error=False SGR (%q)", critPrefix, healthyPrefix)
	}
	if norm(lastLine(ansiNLHealthy)) == norm(lastLine(ansiNLBad)) {
		t.Errorf("expected Error=False/DENY-LOG=true to differ in SGR style from Error=True/DENY-LOG=false")
	}

	// SNEG SYNCED roleCondition check.
	snegCols := []engine.TableColumn{{Name: "NAME", Key: "name"}, {Name: "SYNCED", Key: "synced"}}
	snegTrue := tui.RenderCanvas(&engine.ViewSpec{
		Kind: engine.ViewDynamicTable, Title: "ServiceNetworkEndpointGroups (prod)", Tier: engine.TierLocalFast,
		Columns: snegCols, Rows: []engine.TableRow{{ID: "s1", Cells: []string{"neg-1", "True"}, Severity: engine.SeverityWarning}},
	}, tui.CanvasState{Cursor: 99}, theme, 50, 10).Content
	snegFalse := tui.RenderCanvas(&engine.ViewSpec{
		Kind: engine.ViewDynamicTable, Title: "ServiceNetworkEndpointGroups (prod)", Tier: engine.TierLocalFast,
		Columns: snegCols, Rows: []engine.TableRow{{ID: "s1", Cells: []string{"neg-1", "False"}}},
	}, tui.CanvasState{Cursor: 99}, theme, 50, 10).Content
	if strings.ReplaceAll(lastLine(snegTrue), "True", "STAT_") == strings.ReplaceAll(lastLine(snegFalse), "False", "STAT_") {
		t.Errorf("expected SYNCED True vs False to emit distinct SGR styling regardless of row.Severity")
	}

	// FormatFlowsView + VERDICT role styling check.
	snap := &engine.FlowSnapshot{
		Available:       true,
		Source:          "hubble-grpc",
		DNSAvailable:    true,
		HTTPL7Available: false,
		Flows: []engine.NetworkFlow{
			{Timestamp: time.Now().Add(-15 * time.Second), Verdict: "DROPPED", Direction: "EGRESS", Source: "prod/pay-0", Destination: "api.stripe.com", Protocol: "TCP", Port: 443, DropReason: "POLICY_DENIED"},
			{Timestamp: time.Now().Add(-5 * time.Second), Verdict: "FORWARDED", Direction: "EGRESS", Source: "prod/pay-0", Destination: "kube-system/coredns", Protocol: "DNS", Port: 53, L7Summary: "api.stripe.com A NOERROR"},
			{Timestamp: time.Now().Add(-2 * time.Second), Verdict: "AUDIT", Direction: "INGRESS", Source: "prod/gw-0", Destination: "prod/pay-0", Protocol: "HTTP", Port: 8080},
		},
	}
	flowsView := engine.FormatFlowsView(snap, "prod", "pay-0", engine.TierLocalFast, "tier0-local", nil)
	flowsRes := tui.RenderCanvas(flowsView, tui.CanvasState{Cursor: 0}, theme, 110, 20)
	assertRenderBoundsAndClean(t, "flows-table-110", flowsRes.Content, 110, 20)
	flowsPlain := tui.SanitizeMultiline(flowsRes.Content)
	for _, want := range []string{"TIME ▼", "VERDICT", "DIRECTION", "DROPPED", "FORWARDED", "AUDIT", "POLICY_DENIED"} {
		if !strings.Contains(flowsPlain, want) {
			t.Errorf("flows table missing %q:\n%s", want, flowsPlain)
		}
	}

	// VERDICT column styling ignores mismatched row.Severity.
	vCols := []engine.TableColumn{{Name: "NAME", Key: "name"}, {Name: "VERDICT", Key: "verdict"}}
	vFwd := lastLine(tui.RenderCanvas(&engine.ViewSpec{
		Kind: engine.ViewDynamicTable, Title: "Flows", Tier: engine.TierLocalFast,
		Columns: vCols, Rows: []engine.TableRow{{ID: "1", Cells: []string{"f1", "FORWARDED"}, Severity: engine.SeverityWarning}},
	}, tui.CanvasState{Cursor: 99}, theme, 50, 10).Content)
	vDrop := lastLine(tui.RenderCanvas(&engine.ViewSpec{
		Kind: engine.ViewDynamicTable, Title: "Flows", Tier: engine.TierLocalFast,
		Columns: vCols, Rows: []engine.TableRow{{ID: "1", Cells: []string{"f1", "DROPPED"}}},
	}, tui.CanvasState{Cursor: 99}, theme, 50, 10).Content)
	if strings.ReplaceAll(vFwd, "FORWARDED", "VERDICT__") == strings.ReplaceAll(vDrop, "DROPPED", "VERDICT__") {
		t.Errorf("expected VERDICT FORWARDED vs DROPPED to emit distinct SGR styling regardless of row.Severity")
	}
}

func TestWrapTextPreserveIndentWithMetaSoftAndHardWraps(t *testing.T) {
	t.Parallel()

	if got := tui.WrapTextPreserveIndentWithMetaForTest("abc", 0); got != nil {
		t.Fatalf("width=0 got %v, want nil", got)
	}

	// Word wrap + hard mid-token wrap preserving continuation indent metadata.
	src := "    ERROR payments-api failed-connection-to-primary-database-node-0.internal:5432 now"
	lines := tui.WrapTextPreserveIndentWithMetaForTest(src, 30)
	if len(lines) < 4 {
		t.Fatalf("expected >= 4 wrapped lines, got %d (%+v)", len(lines), lines)
	}
	if lines[0].WrapJoin != tui.WrapJoinNewline || lines[0].ContPrefixCols != 0 {
		t.Errorf("line 0 meta = (%v, %d), want (WrapJoinNewline, 0)", lines[0].WrapJoin, lines[0].ContPrefixCols)
	}
	hasSpace := false
	hasHard := false
	for i := 1; i < len(lines); i++ {
		if lines[i].WrapJoin == tui.WrapJoinSpace {
			hasSpace = true
		}
		if lines[i].WrapJoin == tui.WrapJoinHard {
			hasHard = true
		}
		if lines[i].ContPrefixCols != 4 {
			t.Errorf("line %d ContPrefixCols = %d, want 4 (%q)", i, lines[i].ContPrefixCols, lines[i].Styled)
		}
	}
	if !hasSpace || !hasHard {
		t.Errorf("expected both WrapJoinSpace (%v) and WrapJoinHard (%v) in %+v", hasSpace, hasHard, lines)
	}
	if rejoined := tui.ExtractSelectionForTest(lines, 0, 0, len(lines)-1, 100); rejoined != src {
		t.Errorf("rejoined = %q, want exact %q", rejoined, src)
	}

	// Narrow CJK wrapping: line 0 drops indent via cur="" fallback (ContPrefixCols=0),
	// continuation rows fit 1 CJK rune after 1-col contIndent (ContPrefixCols=1), and rejoining is lossless.
	cjk := "  日本語テスト"
	cjkLines := tui.WrapTextPreserveIndentWithMetaForTest(cjk, 3)
	if len(cjkLines) < 3 {
		t.Fatalf("expected >= 3 CJK wrapped lines, got %d", len(cjkLines))
	}
	if cjkLines[0].WrapJoin != tui.WrapJoinNewline || cjkLines[0].ContPrefixCols != 0 {
		t.Errorf("cjk line 0 = (%v, %d), want (Newline, 0)", cjkLines[0].WrapJoin, cjkLines[0].ContPrefixCols)
	}
	for i := 1; i < len(cjkLines); i++ {
		if cjkLines[i].WrapJoin != tui.WrapJoinHard || cjkLines[i].ContPrefixCols != 1 {
			t.Errorf("cjk line %d = (%v, %d), want (WrapJoinHard, 1)", i, cjkLines[i].WrapJoin, cjkLines[i].ContPrefixCols)
		}
	}
	if rejoined := tui.ExtractSelectionForTest(cjkLines, 0, 0, len(cjkLines)-1, 10); rejoined != "日本語テスト" {
		t.Errorf("rejoined CJK = %q, want %q", rejoined, "日本語テスト")
	}

	// Width=1 single-wide-rune fallback keeps ContPrefixCols=0 and advances cleanly.
	narrowCJK := tui.WrapTextPreserveIndentWithMetaForTest("日本語", 1)
	if len(narrowCJK) != 3 {
		t.Fatalf("width=1 CJK lines = %d, want 3", len(narrowCJK))
	}
	if rejoined := tui.ExtractSelectionForTest(narrowCJK, 0, 0, len(narrowCJK)-1, 10); rejoined != "日本語" {
		t.Errorf("width=1 rejoined CJK = %q, want %q", rejoined, "日本語")
	}

	// Explicit newlines stay WrapJoinNewline.
	multi := tui.WrapTextPreserveIndentWithMetaForTest("line1\n\nline2", 40)
	if len(multi) != 3 {
		t.Fatalf("multi len = %d, want 3", len(multi))
	}
	for i, l := range multi {
		if l.WrapJoin != tui.WrapJoinNewline {
			t.Errorf("multi[%d].WrapJoin = %v, want WrapJoinNewline", i, l.WrapJoin)
		}
	}
}

func TestRenderCanvasSelectableLinesParityAndBoxedBoundaries(t *testing.T) {
	t.Parallel()

	theme := tui.DefaultTheme()

	assertParity := func(t *testing.T, name string, view *engine.ViewSpec, state tui.CanvasState, w, h int) []tui.SelectableLine {
		t.Helper()
		sel, res := tui.RenderCanvasSelectableLinesForTest(view, state, theme, w, h)
		wantRes := tui.RenderCanvas(view, state, theme, w, h)
		if res.Content != wantRes.Content ||
			res.TotalLines != wantRes.TotalLines ||
			res.MaxScroll != wantRes.MaxScroll ||
			res.HasSelectedRow != wantRes.HasSelectedRow ||
			res.SelectedRowTop != wantRes.SelectedRowTop ||
			res.SelectedRowBot != wantRes.SelectedRowBot ||
			res.SearchError != wantRes.SearchError ||
			!slices.Equal(res.SearchMatches, wantRes.SearchMatches) {
			t.Errorf("%s: RenderResult mismatch: got %+v, want %+v", name, res, wantRes)
		}
		joined := make([]string, len(sel))
		for i, l := range sel {
			joined[i] = l.Styled
		}
		if gotContent := strings.Join(joined, "\n"); gotContent != res.Content {
			t.Errorf("%s: SelectableLine slice does not match RenderCanvas line-for-line", name)
		}
		return sel
	}

	// Nil view and unsupported ViewKind parity.
	assertParity(t, "nil-view", nil, tui.CanvasState{}, 60, 10)
	assertParity(t, "unknown-kind", &engine.ViewSpec{Kind: engine.ViewKind("custom"), Title: "Custom"}, tui.CanvasState{}, 60, 10)

	// 1. ViewLogAnomaly: wrapped 140-char log line rejoins cleanly, while boxed ERROR CLUSTERS stays WrapJoinNewline.
	longLog := "2026-12-07T10:00:00Z ERROR payments-api-7d9f8b6c4-x2k9p failed connecting to upstream-database-primary-0.payments.svc.cluster.local:5432 timeout=5000ms"
	logView := &engine.ViewSpec{
		Kind:      engine.ViewLogAnomaly,
		Title:     "Logs: payments/payments-api-7d9f8b6c4-x2k9p",
		Tier:      engine.TierLocalFast,
		Narrative: longLog + "\nsecond explicit log line",
		LogAnomalies: &engine.LogAnomalyReport{
			Target:          engine.ResourceRef{Resource: "pods", Namespace: "payments", Name: "payments-api-7d9f8b6c4-x2k9p"},
			TotalLines:      200,
			ErrorLines:      25,
			ErrorRatePerMin: 12.5,
			P50Ms:           12,
			P95Ms:           180,
			P99Ms:           450,
			Clusters: []engine.LogAnomalyCluster{
				{Level: "ERROR", Count: 25, Signature: "upstream database connection timeout across primary and replica pools", SampleLine: "dial tcp 10.0.0.10:5432 i/o timeout"},
			},
		},
	}
	logLines := assertParity(t, "log-anomaly-wrap", logView, tui.CanvasState{Framed: true}, 54, 30)
	// Every boxed line containing "│" must stay WrapJoinNewline so dragging never splices borders.
	for i, l := range logLines {
		plain := tui.SanitizeMultiline(l.Styled)
		if strings.Contains(plain, "│") && l.WrapJoin != tui.WrapJoinNewline {
			t.Errorf("log-anomaly boxed line %d (%q) must be WrapJoinNewline, got %v", i, plain, l.WrapJoin)
		}
	}
	// Locate the wrapped 140-char log line rows and verify lossless rejoining.
	logStart := -1
	logEnd := -1
	for i, l := range logLines {
		plain := tui.SanitizeMultiline(l.Styled)
		if strings.Contains(plain, "2026-12-07T10:00:00Z") {
			logStart = i
		}
		if strings.Contains(plain, "timeout=5000ms") {
			logEnd = i
		}
	}
	if logStart < 0 || logEnd <= logStart {
		t.Fatalf("expected longLog to wrap across multiple visual rows (start=%d end=%d)", logStart, logEnd)
	}
	if rejoined := tui.ExtractSelectionForTest(logLines, logStart, 0, logEnd, 100); rejoined != longLog {
		t.Errorf("rejoined log line = %q, want %q", rejoined, longLog)
	}
	// Explicit newline before "second explicit log line" must remain WrapJoinNewline.
	if logEnd+1 < len(logLines) && logLines[logEnd+1].WrapJoin != tui.WrapJoinNewline {
		t.Errorf("second explicit log line WrapJoin = %v, want WrapJoinNewline", logLines[logEnd+1].WrapJoin)
	}

	// Scrolled canvas must reset first visible body line to WrapJoinNewline so header never joins into body.
	scrolledLog := assertParity(t, "log-anomaly-scrolled", logView, tui.CanvasState{Framed: false, ScrollOffset: logStart}, 54, 15)
	if len(scrolledLog) >= 2 && scrolledLog[1].WrapJoin != tui.WrapJoinNewline {
		t.Errorf("first visible scrolled body line must reset to WrapJoinNewline, got %v", scrolledLog[1].WrapJoin)
	}

	// 2. TableSubModeDetailYAML: wrapped Summary & Projected Manifest rejoin cleanly; NoWrap keeps WrapJoinNewline.
	longYAMLVal := "    image: us-central1-docker.pkg.dev/payments-prod-123456/services/payments-checkout-service:v2026.12.07-sha256abcdef"
	yamlView := &engine.ViewSpec{
		Kind:  engine.ViewDynamicTable,
		Title: "Describe: pods/payments/api-0",
		Tier:  engine.TierLocalFast,
		Columns: []engine.TableColumn{
			{Name: "FIELD", Key: "field"},
			{Name: "VALUE", Key: "value"},
		},
		Rows: []engine.TableRow{
			{ID: "r1", Cells: []string{"Image", "us-central1-docker.pkg.dev/payments-prod-123456/services/payments-checkout-service:v2"}},
		},
		Narrative: "spec:\n  containers:\n" + longYAMLVal,
	}
	yamlLines := assertParity(t, "detail-yaml-wrap", yamlView, tui.CanvasState{Framed: true}, 48, 25)
	yStart, yEnd := -1, -1
	for i, l := range yamlLines {
		plain := tui.SanitizeMultiline(l.Styled)
		if strings.Contains(plain, "    image:") {
			yStart = i
		}
		if strings.Contains(plain, "sha256abcdef") {
			yEnd = i
		}
	}
	if yStart < 0 || yEnd <= yStart {
		t.Fatalf("expected longYAMLVal to wrap across rows (start=%d end=%d)", yStart, yEnd)
	}
	if rejoined := tui.ExtractSelectionForTest(yamlLines, yStart, 0, yEnd, 100); rejoined != longYAMLVal {
		t.Errorf("rejoined YAML line = %q, want %q", rejoined, longYAMLVal)
	}
	noWrapYAML := assertParity(t, "detail-yaml-nowrap", yamlView, tui.CanvasState{Framed: true, NoWrap: true}, 48, 25)
	for i, l := range noWrapYAML {
		if l.WrapJoin != tui.WrapJoinNewline {
			t.Errorf("NoWrap YAML line %d had WrapJoin=%v, want WrapJoinNewline", i, l.WrapJoin)
		}
	}

	// 3. ViewPerformanceCanvas: boxed KPI + DPv2 cards stay WrapJoinNewline while Summary, Log Samples, and Degraded banner preserve soft wraps.
	longSummary := "High CPU CFS throttling detected across checkout pods under peak traffic bursts exceeding 500m request limits."
	perfView := &engine.ViewSpec{
		Kind:  engine.ViewPerformanceCanvas,
		Title: "Performance: deployments/payments/checkout",
		Tier:  engine.TierLocalFast,
		Performance: &engine.AppPerformanceReport{
			Target:            engine.ResourceRef{Resource: "deployments", Namespace: "payments", Name: "checkout"},
			CFSThrottlePct:    62.5,
			MemoryHeadroomPct: 81.0,
			DegradedSources:   []string{"prometheus-metrics-collector-primary", "hubble-relay-secondary-collector"},
			Summary:           longSummary,
			LogSamples:        []string{"2026-12-07 WARN slow downstream call to billing-grpc-service.payments.svc:9090 duration=1420ms"},
			NetworkSignals: &engine.NetworkSignals{
				Available:         true,
				DropRatePerS:      1.25,
				TCPRSTRatePerS:    3.5,
				ConntrackUsagePct: 78.2,
				TopDropReasons:    []engine.DropReasonCount{{Reason: "POLICY_DENIED", Total: 12}},
			},
		},
	}
	perfLines := assertParity(t, "perf-canvas", perfView, tui.CanvasState{Framed: true}, 52, 45)
	for i, l := range perfLines {
		plain := tui.SanitizeMultiline(l.Styled)
		if strings.Contains(plain, "│") && l.WrapJoin != tui.WrapJoinNewline {
			t.Errorf("perf boxed line %d (%q) must stay WrapJoinNewline, got %v", i, plain, l.WrapJoin)
		}
	}
	pStart, pEnd := -1, -1
	for i, l := range perfLines {
		plain := tui.SanitizeMultiline(l.Styled)
		if strings.Contains(plain, "High CPU CFS") {
			pStart = i
		}
		if strings.Contains(plain, "request limits.") {
			pEnd = i
		}
	}
	if pStart < 0 || pEnd <= pStart {
		t.Fatalf("expected perf summary to wrap (start=%d end=%d)", pStart, pEnd)
	}
	if rejoined := tui.ExtractSelectionForTest(perfLines, pStart, 2, pEnd, 100); rejoined != longSummary {
		t.Errorf("rejoined perf summary = %q, want %q", rejoined, longSummary)
	}

	// 4. ViewTopologyGraph & ViewDiffConfirmation parity + boxed boundary check.
	topoView := &engine.ViewSpec{
		Kind:  engine.ViewTopologyGraph,
		Title: "Topology: services/payments/api",
		Graph: &engine.BlastRadiusView{
			Direction: "top-down",
			Root:      engine.ResourceRef{Resource: "services", Namespace: "payments", Name: "api"},
			Nodes: []engine.GraphNode{
				{ID: "svc/payments/api", Ref: engine.ResourceRef{Resource: "services", Namespace: "payments", Name: "api"}, Status: "Healthy"},
			},
		},
	}
	assertParity(t, "topology", topoView, tui.CanvasState{Framed: true}, 70, 20)

	diffView := &engine.ViewSpec{
		Kind:           engine.ViewDiffConfirmation,
		Title:          "Patch Preview",
		ConfirmOutcome: "pending",
		DiffPreview: &engine.PatchPreview{
			Target:      engine.ResourceRef{Resource: "deployments", Namespace: "payments", Name: "api"},
			UnifiedDiff: "--- a\n+++ b\n-replicas: 2\n+replicas: 4",
		},
	}
	diffLines := assertParity(t, "diff-confirm", diffView, tui.CanvasState{Framed: true, PolicyMode: engine.PolicyPropose}, 76, 25)
	for i, l := range diffLines {
		if l.WrapJoin != tui.WrapJoinNewline {
			t.Errorf("diff line %d must stay WrapJoinNewline, got %v", i, l.WrapJoin)
		}
	}
}

func TestExtractCanvasDefaultAndViewCopyAllKindsAndSubModes(t *testing.T) {
	t.Parallel()

	// Nil view.
	if got, msg := tui.ExtractCanvasDefaultCopyForTest(nil, 0, ""); got != "" || msg != "No active view to copy" {
		t.Errorf("nil default copy = (%q,%q), want empty / No active view to copy", got, msg)
	}
	if got, msg := tui.ExtractCanvasViewCopyForTest(nil, ""); got != "" || msg != "No active view to copy" {
		t.Errorf("nil view copy = (%q,%q), want empty / No active view to copy", got, msg)
	}

	// 1. TableSubModeResourceList (namespaced, cluster-scoped, filtered :copy view, and I-7a empty Ref.Name fallback).
	podsView := &engine.ViewSpec{
		Kind:  engine.ViewDynamicTable,
		Title: "Pods (all)",
		Columns: []engine.TableColumn{
			{Name: "NAMESPACE", Key: "namespace"},
			{Name: "NAME", Key: "name"},
			{Name: "STATUS", Key: "status"},
		},
		Rows: []engine.TableRow{
			{ID: "r1", Cells: []string{"payments", "checkout-0", "Running"}, Ref: &engine.ResourceRef{Resource: "pods", Namespace: "payments", Name: "checkout-0"}},
			{ID: "r2", Cells: []string{"kube-system", "coredns-0", "Running"}, Ref: &engine.ResourceRef{Resource: "pods", Namespace: "kube-system", Name: "coredns-0"}},
		},
	}
	if got, msg := tui.ExtractCanvasDefaultCopyForTest(podsView, 0, ""); got != "payments/checkout-0" || msg != "" {
		t.Errorf("namespaced pod copy = (%q,%q), want payments/checkout-0", got, msg)
	}
	if got, msg := tui.ExtractCanvasDefaultCopyForTest(podsView, 0, "nomatch"); got != "" || msg != "No table row selected to copy" {
		t.Errorf("empty filter default copy = (%q,%q), want No table row selected to copy", got, msg)
	}
	viewFiltered, msg := tui.ExtractCanvasViewCopyForTest(podsView, "pay")
	if msg != "" || !strings.Contains(viewFiltered, "NAMESPACE") || !strings.Contains(viewFiltered, "checkout-0") || strings.Contains(viewFiltered, "coredns-0") {
		t.Errorf("filtered :copy view = (%q,%q)", viewFiltered, msg)
	}
	if strings.ContainsAny(viewFiltered, "\x1b╭│╰╯") {
		t.Errorf(":copy view leaked ANSI or frame glyphs: %q", viewFiltered)
	}

	// Cluster-scoped node row.
	nodesView := &engine.ViewSpec{
		Kind:    engine.ViewDynamicTable,
		Title:   "Nodes",
		Columns: []engine.TableColumn{{Name: "NAME", Key: "name"}, {Name: "STATUS", Key: "status"}},
		Rows:    []engine.TableRow{{ID: "n1", Cells: []string{"gke-node-1", "Ready"}, Ref: &engine.ResourceRef{Resource: "nodes", Name: "gke-node-1"}}},
	}
	if got, msg := tui.ExtractCanvasDefaultCopyForTest(nodesView, 0, ""); got != "gke-node-1" || msg != "" {
		t.Errorf("cluster-scoped node copy = (%q,%q), want gke-node-1", got, msg)
	}

	// I-7a: FormatHealthView sets non-nil Ref with empty Name; must fall back cleanly instead of returning "".
	healthView := engine.FormatHealthView(&engine.HealthReport{
		Score: 82,
		Findings: []engine.Finding{
			{ID: "finding-node-pressure", Severity: engine.SeverityWarning, Analyzer: "node", Title: "Memory pressure", Message: "Node under pressure"},
		},
	}, "Cluster Health Report", engine.TierLocalFast, "tier0-local", nil)
	if got, msg := tui.ExtractCanvasDefaultCopyForTest(healthView, 0, ""); got != "finding-node-pressure" || msg != "" {
		t.Errorf("I-7a FormatHealthView empty Ref.Name copy = (%q,%q), want finding-node-pressure", got, msg)
	}
	// NAME column fallback when Ref.Name == "" and NAME column exists, and first-cell fallback when ID == "".
	fallbackTable := &engine.ViewSpec{
		Kind:    engine.ViewDynamicTable,
		Title:   "Custom",
		Columns: []engine.TableColumn{{Name: "COL1"}, {Name: "NAME"}},
		Rows: []engine.TableRow{
			{ID: "id-fallback", Cells: []string{"-", "my-name"}, Ref: &engine.ResourceRef{}},
			{ID: "", Cells: []string{"-", "first-cell-val"}, Ref: &engine.ResourceRef{}},
		},
	}
	if got, _ := tui.ExtractCanvasDefaultCopyForTest(fallbackTable, 0, ""); got != "my-name" {
		t.Errorf("NAME cell fallback = %q, want my-name", got)
	}
	fallbackNoName := &engine.ViewSpec{
		Kind:    engine.ViewDynamicTable,
		Title:   "Custom",
		Columns: []engine.TableColumn{{Name: "COL1"}, {Name: "COL2"}},
		Rows:    []engine.TableRow{{ID: "", Cells: []string{"-", "first-cell-val"}, Ref: &engine.ResourceRef{}}},
	}
	if got, _ := tui.ExtractCanvasDefaultCopyForTest(fallbackNoName, 0, ""); got != "first-cell-val" {
		t.Errorf("first non-empty non-dash cell fallback = %q, want first-cell-val", got)
	}

	// 2-6. Picker TableSubModes (Context, Model, Policy, Skill, Session).
	pickerCases := []struct {
		name string
		view *engine.ViewSpec
		want string
	}{
		{
			name: "ContextList",
			view: &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				Columns: []engine.TableColumn{{Name: "ACTIVE"}, {Name: "CONTEXT"}, {Name: "CLUSTER"}, {Name: "POLICY"}},
				Rows:    []engine.TableRow{{ID: "gke-prod", Cells: []string{"*", "gke-prod", "prod", "observe"}}},
			},
			want: "gke-prod",
		},
		{
			name: "ModelList from Cells[1]",
			view: &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				Columns: []engine.TableColumn{{Name: "ACTIVE"}, {Name: "PROFILE"}, {Name: "ROLE"}, {Name: "PROVIDER"}, {Name: "MODEL"}, {Name: "STATUS"}},
				Rows:    []engine.TableRow{{ID: "kopilot:gemini-pro", Cells: []string{"*", "gemini-pro", "kopilot", "vertex", "gemini", "ready"}}},
			},
			want: "gemini-pro",
		},
		{
			name: "ModelList from role:profile ID fallback",
			view: &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				Columns: []engine.TableColumn{{Name: "ACTIVE"}, {Name: "PROFILE"}, {Name: "ROLE"}, {Name: "PROVIDER"}, {Name: "MODEL"}, {Name: "STATUS"}},
				Rows:    []engine.TableRow{{ID: "router:fast-lite", Cells: []string{"", "-", "router", "vertex", "lite", "ready"}}},
			},
			want: "fast-lite",
		},
		{
			name: "PolicyList",
			view: &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				Columns: []engine.TableColumn{{Name: "ACTIVE"}, {Name: "MODE"}, {Name: "ACCESS"}, {Name: "DESCRIPTION"}},
				Rows:    []engine.TableRow{{ID: "propose", Cells: []string{"*", "propose", "DryRun", "Propose patches"}}},
			},
			want: "propose",
		},
		{
			name: "SkillList",
			view: &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				Columns: []engine.TableColumn{{Name: "SKILL"}, {Name: "SOURCE"}, {Name: "DESCRIPTION"}},
				Rows:    []engine.TableRow{{ID: "oom-triage", Cells: []string{"oom-triage", "builtin", "Investigate OOM"}}},
			},
			want: "oom-triage",
		},
		{
			name: "SessionList",
			view: &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				Columns: []engine.TableColumn{{Name: "ACTIVE"}, {Name: "SESSION"}, {Name: "EVENTS"}, {Name: "UPDATED"}, {Name: "PREVIEW"}},
				Rows:    []engine.TableRow{{ID: "sess-20261207", Cells: []string{"*", "sess-20261207", "12", "1m", "why crashing"}}},
			},
			want: "sess-20261207",
		},
	}
	for _, tc := range pickerCases {
		if got, msg := tui.ExtractCanvasDefaultCopyForTest(tc.view, 0, ""); got != tc.want || msg != "" {
			t.Errorf("%s default copy = (%q,%q), want %q", tc.name, got, msg, tc.want)
		}
	}

	// 7. TableSubModeDetailYAML.
	detailView := &engine.ViewSpec{
		Kind:      engine.ViewDynamicTable,
		Tier:      engine.TierLocalFast,
		Columns:   []engine.TableColumn{{Name: "FIELD"}, {Name: "VALUE"}},
		Rows:      []engine.TableRow{{ID: "1", Cells: []string{"Status", "Running"}}},
		Narrative: "apiVersion: v1\nkind: Pod\n  metadata:\n    name: api-0",
	}
	if got, msg := tui.ExtractCanvasDefaultCopyForTest(detailView, 0, ""); msg != "" || !strings.Contains(got, "Status: Running") || !strings.Contains(got, "  metadata:\n    name: api-0") {
		t.Errorf("DetailYAML default copy = (%q,%q)", got, msg)
	}
	if got, msg := tui.ExtractCanvasViewCopyForTest(detailView, ""); msg != "" || !strings.Contains(got, "apiVersion: v1") {
		t.Errorf("DetailYAML view copy = (%q,%q)", got, msg)
	}

	// 8. ViewLogAnomaly (with TierLocalFast narrative vs metrics/clusters fallback).
	logWithTail := &engine.ViewSpec{
		Kind:      engine.ViewLogAnomaly,
		Tier:      engine.TierLocalFast,
		Narrative: "line1\x1b]52;c;bad\x07\nline2",
		LogAnomalies: &engine.LogAnomalyReport{
			Target:          engine.ResourceRef{Resource: "pods", Namespace: "payments", Name: "api-0"},
			TotalLines:      10,
			ErrorLines:      2,
			ErrorRatePerMin: 1.5,
			Clusters:        []engine.LogAnomalyCluster{{Level: "ERROR", Count: 2, Signature: "db timeout", SampleLine: "timeout 5s"}},
		},
	}
	if got, msg := tui.ExtractCanvasDefaultCopyForTest(logWithTail, 0, ""); got != "line1\nline2" || msg != "" {
		t.Errorf("LogAnomaly default with tail = (%q,%q), want line1\\nline2", got, msg)
	}
	if got, msg := tui.ExtractCanvasViewCopyForTest(logWithTail, ""); msg != "" || !strings.Contains(got, "db timeout") || !strings.Contains(got, "line1\nline2") {
		t.Errorf("LogAnomaly view copy = (%q,%q)", got, msg)
	}
	logMetricsOnly := &engine.ViewSpec{
		Kind:         engine.ViewLogAnomaly,
		Tier:         engine.TierSystem2Deep,
		Narrative:    "System 2 prose stays in drawer",
		LogAnomalies: logWithTail.LogAnomalies,
	}
	if got, msg := tui.ExtractCanvasDefaultCopyForTest(logMetricsOnly, 0, ""); msg != "" || !strings.Contains(got, "[ERROR x2] db timeout") || strings.Contains(got, "System 2 prose") {
		t.Errorf("LogAnomaly metrics fallback = (%q,%q)", got, msg)
	}
	if got, msg := tui.ExtractCanvasDefaultCopyForTest(&engine.ViewSpec{Kind: engine.ViewLogAnomaly}, 0, ""); got != "" || msg != "Nothing to copy" {
		t.Errorf("empty LogAnomaly = (%q,%q), want Nothing to copy", got, msg)
	}

	// 9. ViewPerformanceCanvas (available + unavailable DPv2, nil fallback).
	perfFull := &engine.ViewSpec{
		Kind: engine.ViewPerformanceCanvas,
		Performance: &engine.AppPerformanceReport{
			Target:                engine.ResourceRef{Resource: "deployments", Namespace: "payments", Name: "checkout"},
			CFSThrottlePct:        42.5,
			MemoryHeadroomPct:     78.0,
			OOMCount24h:           2,
			HPACurrentReplicas:    4,
			HPAMaxReplicas:        10,
			HPASaturationPct:      40.0,
			HasPDB:                true,
			PDBDisruptionsAllowed: 1,
			ExitCodes:             map[int32]int{137: 2},
			DegradedSources:       []string{"prom"},
			Summary:               "CPU throttled during peak.",
			LogSamples:            []string{"WARN timeout"},
			NetworkSignals: &engine.NetworkSignals{
				Available:        true,
				DropRatePerS:     2.5,
				DNSAvailable:     true,
				DNSErrorRatePerS: 0.5,
				HTTPL7Available:  true,
				HTTP5xxRatePerS:  1.2,
				HTTPP95Ms:        250,
				TopDropReasons:   []engine.DropReasonCount{{Reason: "POLICY_DENIED", Total: 5}},
			},
		},
	}
	perfCopy, perfMsg := tui.ExtractCanvasDefaultCopyForTest(perfFull, 0, "")
	if perfMsg != "" || strings.ContainsAny(perfCopy, "\x1b╭│╰╯") {
		t.Errorf("perf default copy invalid (%q): %q", perfMsg, perfCopy)
	}
	for _, want := range []string{"CFS Throttling: 42.5%", "137=2", "HPA: 4/10", "PDB: disruptions allowed 1", "POLICY_DENIED", "DNS err: 0.50/s", "HTTP 5xx: 1.20/s", "CPU throttled during peak.", "WARN timeout"} {
		if !strings.Contains(perfCopy, want) {
			t.Errorf("perf copy missing %q:\n%s", want, perfCopy)
		}
	}
	if viewCopy, _ := tui.ExtractCanvasViewCopyForTest(perfFull, ""); viewCopy != perfCopy {
		t.Errorf("perf view copy diverged from default copy")
	}
	perfUnavail := &engine.ViewSpec{
		Kind: engine.ViewPerformanceCanvas,
		Performance: &engine.AppPerformanceReport{
			NetworkSignals: &engine.NetworkSignals{Available: false, DegradedReason: "RBAC denied"},
		},
	}
	if got, msg := tui.ExtractCanvasDefaultCopyForTest(perfUnavail, 0, ""); msg != "" || !strings.Contains(got, "RBAC denied") {
		t.Errorf("perf unavailable DPv2 copy = (%q,%q)", got, msg)
	}
	if got, msg := tui.ExtractCanvasDefaultCopyForTest(&engine.ViewSpec{Kind: engine.ViewPerformanceCanvas}, 0, ""); got != "" || msg != "Nothing to copy" {
		t.Errorf("nil perf copy = (%q,%q), want Nothing to copy", got, msg)
	}

	// 10. ViewTopologyGraph (selected node ns/name, cluster-scoped name, ID fallback, root FQN fallback, and :copy view).
	topo := &engine.ViewSpec{
		Kind: engine.ViewTopologyGraph,
		Graph: &engine.BlastRadiusView{
			Direction: "top-down",
			Root:      engine.ResourceRef{Resource: "services", Namespace: "payments", Name: "api"},
			Nodes: []engine.GraphNode{
				{ID: "svc/payments/api", Ref: engine.ResourceRef{Resource: "services", Namespace: "payments", Name: "api"}, Status: "Healthy"},
				{ID: "node/gke-1", Ref: engine.ResourceRef{Resource: "nodes", Name: "gke-1"}, Status: "Ready"},
				{ID: "ep/missing-ep", Missing: true},
			},
			Edges:       []engine.GraphEdge{{From: "svc/payments/api", Relation: "routes-to", To: "ep/missing-ep", Broken: true}},
			Affected:    []engine.ResourceRef{{Resource: "pods", Namespace: "payments", Name: "api-0"}},
			PDBBlockers: []engine.ResourceRef{{Resource: "poddisruptionbudgets", Namespace: "payments", Name: "api-pdb"}},
		},
		Rows: []engine.TableRow{{ID: "f1", Severity: engine.SeverityCritical, Cells: []string{"api", "0 endpoints"}}},
	}
	if got, _ := tui.ExtractCanvasDefaultCopyForTest(topo, 0, ""); got != "payments/api" {
		t.Errorf("topo node 0 copy = %q, want payments/api", got)
	}
	if got, _ := tui.ExtractCanvasDefaultCopyForTest(topo, 1, ""); got != "gke-1" {
		t.Errorf("topo node 1 copy = %q, want gke-1", got)
	}
	if got, _ := tui.ExtractCanvasDefaultCopyForTest(topo, 2, ""); got != "ep/missing-ep" {
		t.Errorf("topo node 2 ID fallback = %q, want ep/missing-ep", got)
	}
	topoRootOnly := &engine.ViewSpec{
		Kind:  engine.ViewTopologyGraph,
		Graph: &engine.BlastRadiusView{Root: engine.ResourceRef{Resource: "services", Namespace: "payments", Name: "api"}},
	}
	if got, _ := tui.ExtractCanvasDefaultCopyForTest(topoRootOnly, 0, ""); got != "payments/api" {
		t.Errorf("topo root fallback = %q, want payments/api", got)
	}
	topoViewCopy, topoMsg := tui.ExtractCanvasViewCopyForTest(topo, "")
	if topoMsg != "" {
		t.Fatalf("topo view copy failed: %q", topoMsg)
	}
	for _, want := range []string{"Root: payments/api", "api-pdb", "ep/missing-ep", "[BROKEN]", "payments/api-0", "0 endpoints"} {
		if !strings.Contains(topoViewCopy, want) {
			t.Errorf("topo view copy missing %q:\n%s", want, topoViewCopy)
		}
	}
	if got, msg := tui.ExtractCanvasDefaultCopyForTest(&engine.ViewSpec{Kind: engine.ViewTopologyGraph}, 0, ""); got != "" || msg != "Nothing to copy" {
		t.Errorf("nil graph copy = (%q,%q), want Nothing to copy", got, msg)
	}

	// 11. ViewDiffConfirmation (UnifiedDiff default, metadata fallback, full view copy, empty).
	diffFull := &engine.ViewSpec{
		Kind:           engine.ViewDiffConfirmation,
		ConfirmOutcome: "pending",
		AuditID:        "aud-123",
		DiffPreview: &engine.PatchPreview{
			Target:          engine.ResourceRef{Resource: "deployments", Namespace: "payments", Name: "api"},
			ResourceVersion: "42",
			PatchType:       "strategic",
			DryRunPassed:    true,
			PDBWarnings:     []string{"api-pdb blocks eviction"},
			UnifiedDiff:     "--- a\n+++ b\n-replicas: 1\n+replicas: 3",
		},
		Rollout: &engine.RolloutStatus{
			State:           "ready",
			DesiredReplicas: 3,
			ReadyReplicas:   3,
			Message:         "rollout complete",
		},
	}
	if got, msg := tui.ExtractCanvasDefaultCopyForTest(diffFull, 0, ""); got != "--- a\n+++ b\n-replicas: 1\n+replicas: 3" || msg != "" {
		t.Errorf("diff default copy = (%q,%q)", got, msg)
	}
	diffViewCopy, diffMsg := tui.ExtractCanvasViewCopyForTest(diffFull, "")
	if diffMsg != "" {
		t.Fatalf("diff view copy failed: %q", diffMsg)
	}
	for _, want := range []string{"Target: payments/api", "aud-123", "api-pdb blocks eviction", "+replicas: 3", "rollout complete"} {
		if !strings.Contains(diffViewCopy, want) {
			t.Errorf("diff view copy missing %q:\n%s", want, diffViewCopy)
		}
	}
	diffFallback := &engine.ViewSpec{
		Kind:           engine.ViewDiffConfirmation,
		ConfirmOutcome: "applied",
		AuditID:        "aud-999",
		DiffPreview:    &engine.PatchPreview{Target: engine.ResourceRef{Resource: "deployments", Namespace: "payments", Name: "api"}},
		Rollout:        &engine.RolloutStatus{State: "progressing", Message: "waiting on 1 pod"},
	}
	if got, msg := tui.ExtractCanvasDefaultCopyForTest(diffFallback, 0, ""); msg != "" || !strings.Contains(got, "Target: payments/api") || !strings.Contains(got, "waiting on 1 pod") {
		t.Errorf("diff fallback copy = (%q,%q)", got, msg)
	}
	if got, msg := tui.ExtractCanvasDefaultCopyForTest(&engine.ViewSpec{Kind: engine.ViewDiffConfirmation}, 0, ""); got != "" || msg != "Nothing to copy" {
		t.Errorf("empty diff copy = (%q,%q), want Nothing to copy", got, msg)
	}
}

// TestRenderHealthAndDashSRESixColumnWeightsAndNarrowWidthBounds verifies CO-14:
// 6-column health and :dash sre tables (SEVERITY, AGE, ANALYZER, RESOURCE, TITLE, MESSAGE)
// keep SEVERITY/AGE/ANALYZER compact (weight 1), prioritize MESSAGE expansion (weight 4),
// and remain strictly bounded across narrow and wide widths.
func TestRenderHealthAndDashSRESixColumnWeightsAndNarrowWidthBounds(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	obs5m := now.Add(-5 * time.Minute)

	healthRep := &engine.HealthReport{
		ClusterContext: "prod-gke",
		Namespace:      "chaos-boss",
		GeneratedAt:    now,
		Score:          65,
		Analyzers: []engine.AnalyzerSummary{
			{Name: "pod_crash_oom", Status: engine.AnalyzerFindings, FindingCount: 1},
			{Name: "k8s_upgrade_readiness", Status: engine.AnalyzerFindings, FindingCount: 1},
			{Name: "deployment_rollout", Status: engine.AnalyzerFindings, FindingCount: 1},
		},
		Findings: []engine.Finding{
			{
				ID:         "f-runtime",
				Analyzer:   "pod_crash_oom",
				Category:   engine.FindingCategoryRuntime,
				Severity:   engine.SeverityCritical,
				Resource:   *samplePodRef("chaos-boss", "payments-api-7f8b9c-x4k2p"),
				Title:      "CrashLoopBackOff",
				Message:    "Container payments-api exited with OOMKilled (exit 137) after 5 restarts in the last 10m window",
				ObservedAt: &obs5m,
			},
			{
				ID:       "f-upgrade",
				Analyzer: "k8s_upgrade_readiness",
				Category: engine.FindingCategoryUpgrade,
				Severity: engine.SeverityWarning,
				Resource: engine.ResourceRef{Version: "v1", Resource: "validatingwebhookconfigurations", Name: "gatekeeper-validating-webhook"},
				Title:    "Admission Webhook Fail-Closed",
				Message:  "Webhook intercepts core control-plane pods without kube-system namespaceSelector exclusion",
			},
			{
				ID:       "f-legacy",
				Analyzer: "deployment_rollout",
				Category: engine.FindingCategoryRuntime,
				Severity: engine.SeverityWarning,
				Resource: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "chaos-boss", Name: "checkout-worker"},
				Title:    "ProgressDeadlineExceeded",
				Message:  "ReplicaSet checkout-worker-6d94f timed out waiting for ready pods across all availability zones",
			},
		},
	}

	sreRep := &engine.HealthReport{
		ClusterContext: "prod-gke",
		Namespace:      "chaos-boss",
		GeneratedAt:    now,
		Score:          70,
		Analyzers: []engine.AnalyzerSummary{
			{Name: "pod_crash_oom", Status: engine.AnalyzerFindings, FindingCount: 1},
			{Name: "deployment_rollout", Status: engine.AnalyzerFindings, FindingCount: 1},
		},
		Findings: []engine.Finding{healthRep.Findings[0], healthRep.Findings[2]},
	}

	healthView := engine.FormatHealthView(healthRep, "Cluster Health Report", engine.TierLocalFast, "tier0-local", nil)
	sreView := engine.FormatDashSREViewWithOptions(sreRep, 12, engine.DashSREOptions{IncludeAll: false, HiddenAdvisories: 3}, "tier0-local")

	measureSixColSpans := func(t *testing.T, label, plain string) map[string]int {
		t.Helper()
		headers := []string{"SEVERITY", "AGE", "ANALYZER", "RESOURCE", "TITLE", "MESSAGE"}
		for _, line := range strings.Split(plain, "\n") {
			allFound := true
			cols := make([]int, len(headers))
			for i, h := range headers {
				idx := strings.Index(line, h)
				if idx < 0 {
					allFound = false
					break
				}
				cols[i] = lipgloss.Width(line[:idx])
			}
			if !allFound {
				continue
			}
			for i := 1; i < len(cols); i++ {
				if cols[i] <= cols[i-1] {
					t.Fatalf("%s: header columns out of order %v in %q", label, cols, line)
				}
			}
			lineW := lipgloss.Width(line)
			spans := make(map[string]int, len(headers))
			for i, h := range headers {
				if i+1 < len(headers) {
					spans[h] = cols[i+1] - cols[i] - 1
				} else {
					spans[h] = lineW - cols[i]
				}
			}
			return spans
		}
		t.Fatalf("%s: missing full 6-column header row in:\n%s", label, plain)
		return nil
	}

	views := []struct {
		name           string
		view           *engine.ViewSpec
		wantTexts      []string
		wantWideSubStr string
	}{
		{name: "health", view: healthView, wantTexts: []string{"5m", "static", "-"}},
		{name: "dash-sre", view: sreView, wantTexts: []string{"5m"}, wantWideSubStr: "3 advisory(ies) hidden"},
	}

	for _, vc := range views {
		for _, w := range []int{40, 72, 80, 110, 140} {
			res := tui.RenderCanvas(vc.view, tui.CanvasState{Cursor: 0}, theme, w, 26)
			assertRenderBoundsAndClean(t, fmt.Sprintf("%s-w%d", vc.name, w), res.Content, w, 26)
			if w < 72 {
				continue
			}
			plain := tui.SanitizeMultiline(res.Content)
			for _, want := range vc.wantTexts {
				if !strings.Contains(plain, want) {
					t.Errorf("%s width=%d missing %q in:\n%s", vc.name, w, want, plain)
				}
			}
			if vc.wantWideSubStr != "" && w >= 110 && !strings.Contains(plain, vc.wantWideSubStr) {
				t.Errorf("%s width=%d missing %q in:\n%s", vc.name, w, vc.wantWideSubStr, plain)
			}
			spans := measureSixColSpans(t, fmt.Sprintf("%s-w%d", vc.name, w), plain)
			if spans["MESSAGE"] <= spans["ANALYZER"] {
				t.Errorf("%s width=%d expected MESSAGE span (%d) > ANALYZER span (%d); spans=%v", vc.name, w, spans["MESSAGE"], spans["ANALYZER"], spans)
			}
			if spans["MESSAGE"] <= spans["RESOURCE"] {
				t.Errorf("%s width=%d expected MESSAGE span (%d) > RESOURCE span (%d); spans=%v", vc.name, w, spans["MESSAGE"], spans["RESOURCE"], spans)
			}
			if spans["MESSAGE"] <= spans["TITLE"] {
				t.Errorf("%s width=%d expected MESSAGE span (%d) > TITLE span (%d); spans=%v", vc.name, w, spans["MESSAGE"], spans["TITLE"], spans)
			}
			if spans["AGE"] > 8 {
				t.Errorf("%s width=%d expected compact AGE span <= 8, got %d; spans=%v", vc.name, w, spans["AGE"], spans)
			}
			if spans["SEVERITY"] > 12 {
				t.Errorf("%s width=%d expected compact SEVERITY span <= 12, got %d; spans=%v", vc.name, w, spans["SEVERITY"], spans)
			}
		}
	}
}

// TestRenderPerformanceCanvasAndCopyUnavailableMetrics verifies Story 1 Scenario 1.2:
// opt-in CFSDataUnavailable and MemoryHeadroomUnavailable render honest "n/a" (suppressing
// fake 0.0%/100.0% bars) in both RenderCanvas and extractPerformanceCopy without breaking
// legacy zero-valued AppPerformanceReport fixtures.
func TestRenderPerformanceCanvasAndCopyUnavailableMetrics(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()

	t.Run("both CFS and memory headroom unavailable", func(t *testing.T) {
		t.Parallel()
		view := &engine.ViewSpec{
			Kind:  engine.ViewPerformanceCanvas,
			Title: "Performance: prod/unbounded-worker",
			Tier:  engine.TierLocalFast,
			Performance: &engine.AppPerformanceReport{
				Target:                    engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "unbounded-worker"},
				CFSThrottlePct:            0,
				CFSDataUnavailable:        true,
				MemoryHeadroomPct:         100,
				MemoryHeadroomUnavailable: true,
				OOMCount24h:               0,
				RestartVelocityPerHr:      0.5,
				HPAMaxReplicas:            0,
				HasPDB:                    false,
			},
		}

		for _, dims := range [][2]int{{100, 22}, {56, 28}} {
			res := tui.RenderCanvas(view, tui.CanvasState{}, theme, dims[0], dims[1])
			assertRenderBoundsAndClean(t, fmt.Sprintf("perf-both-unavail-%dx%d", dims[0], dims[1]), res.Content, dims[0], dims[1])
			plain := tui.SanitizeMultiline(res.Content)
			if strings.Count(plain, "n/a") < 2 {
				t.Errorf("width=%d expected 'n/a' in both CFS and Memory cards:\n%s", dims[0], plain)
			}
			if strings.Contains(plain, "0.0%") || strings.Contains(plain, "100.0%") {
				t.Errorf("width=%d must not render placeholder 0.0%%/100.0%% when unavailable:\n%s", dims[0], plain)
			}
			if strings.ContainsAny(plain, "█░") {
				t.Errorf("width=%d must suppress bar glyphs when CFS, Memory, and HPA have no bars:\n%s", dims[0], plain)
			}
		}

		copyText, msg := tui.ExtractCanvasDefaultCopyForTest(view, 0, "")
		if msg != "" {
			t.Fatalf("ExtractCanvasDefaultCopyForTest msg = %q, want empty", msg)
		}
		if !strings.Contains(copyText, "CFS Throttling: n/a") {
			t.Errorf("copy missing 'CFS Throttling: n/a':\n%s", copyText)
		}
		if !strings.Contains(copyText, "Memory Headroom: n/a") {
			t.Errorf("copy missing 'Memory Headroom: n/a':\n%s", copyText)
		}
		if strings.Contains(copyText, "0.0%") || strings.Contains(copyText, "100.0%") {
			t.Errorf("copy must not include placeholder 0.0%%/100.0%%:\n%s", copyText)
		}
		if viewCopy, _ := tui.ExtractCanvasViewCopyForTest(view, ""); viewCopy != copyText {
			t.Errorf("ExtractCanvasViewCopyForTest diverged from default copy")
		}
	})

	t.Run("CFS unavailable with pod-spec memory headroom available", func(t *testing.T) {
		t.Parallel()
		view := &engine.ViewSpec{
			Kind:  engine.ViewPerformanceCanvas,
			Title: "Performance: prod/autopilot-api",
			Tier:  engine.TierLocalFast,
			Performance: &engine.AppPerformanceReport{
				Target:                    engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "autopilot-api"},
				CFSThrottlePct:            0,
				CFSDataUnavailable:        true,
				MemoryHeadroomPct:         25.0,
				MemoryHeadroomUnavailable: false,
				DegradedSources:           []string{"kubelet nodes/proxy RBAC denied"},
			},
		}

		res := tui.RenderCanvas(view, tui.CanvasState{}, theme, 100, 22)
		assertRenderBoundsAndClean(t, "perf-cfs-unavail", res.Content, 100, 22)
		plain := tui.SanitizeMultiline(res.Content)
		if !strings.Contains(plain, "n/a") || !strings.Contains(plain, "25.0%") {
			t.Errorf("expected 'n/a' for CFS and '25.0%%' for memory headroom:\n%s", plain)
		}
		if strings.Contains(plain, "0.0%") {
			t.Errorf("must not render placeholder 0.0%% for unavailable CFS:\n%s", plain)
		}

		copyText, msg := tui.ExtractCanvasDefaultCopyForTest(view, 0, "")
		if msg != "" {
			t.Fatalf("copy msg = %q", msg)
		}
		if !strings.Contains(copyText, "CFS Throttling: n/a") || !strings.Contains(copyText, "Memory Headroom: 25.0%") {
			t.Errorf("unexpected copy output:\n%s", copyText)
		}
	})

	t.Run("CFS available with unbounded memory headroom unavailable", func(t *testing.T) {
		t.Parallel()
		view := &engine.ViewSpec{
			Kind:  engine.ViewPerformanceCanvas,
			Title: "Performance: prod/cpu-bound",
			Tier:  engine.TierLocalFast,
			Performance: &engine.AppPerformanceReport{
				Target:                    engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "cpu-bound"},
				CFSThrottlePct:            33.5,
				CFSDataUnavailable:        false,
				MemoryHeadroomPct:         100,
				MemoryHeadroomUnavailable: true,
			},
		}

		res := tui.RenderCanvas(view, tui.CanvasState{}, theme, 100, 22)
		assertRenderBoundsAndClean(t, "perf-mem-unavail", res.Content, 100, 22)
		plain := tui.SanitizeMultiline(res.Content)
		if !strings.Contains(plain, "33.5%") || !strings.Contains(plain, "n/a") {
			t.Errorf("expected '33.5%%' for CFS and 'n/a' for memory headroom:\n%s", plain)
		}
		if strings.Contains(plain, "100.0%") {
			t.Errorf("must not render placeholder 100.0%% for unavailable memory headroom:\n%s", plain)
		}

		copyText, msg := tui.ExtractCanvasDefaultCopyForTest(view, 0, "")
		if msg != "" {
			t.Fatalf("copy msg = %q", msg)
		}
		if !strings.Contains(copyText, "CFS Throttling: 33.5%") || !strings.Contains(copyText, "Memory Headroom: n/a") {
			t.Errorf("unexpected copy output:\n%s", copyText)
		}
	})
}

func TestClassifyDynamicTableTrustsSubModeAndBlocksCRDPrinterColumnSpoofing(t *testing.T) {
	t.Parallel()

	// 1. Typed ViewSpec.SubMode takes unconditional precedence regardless of column names.
	typedCases := []struct {
		subMode engine.ViewSubMode
		want    tui.TableSubMode
	}{
		{engine.ViewSubModeContextList, tui.TableSubModeContextList},
		{engine.ViewSubModeModelList, tui.TableSubModeModelList},
		{engine.ViewSubModePolicyList, tui.TableSubModePolicyList},
		{engine.ViewSubModeSkillList, tui.TableSubModeSkillList},
		{engine.ViewSubModeSessionList, tui.TableSubModeSessionList},
		{engine.ViewSubModeDetailYAML, tui.TableSubModeDetailYAML},
		{engine.ViewSubModeDescribe, tui.TableSubModeDetailYAML},
		{engine.ViewSubModeResourceList, tui.TableSubModeResourceList},
		{engine.ViewSubModeHealth, tui.TableSubModeResourceList},
		{engine.ViewSubModeUpgradeCheck, tui.TableSubModeResourceList},
		{engine.ViewSubModeAudit, tui.TableSubModeResourceList},
		{engine.ViewSubModeFlows, tui.TableSubModeResourceList},
		{engine.ViewSubModeDashSRE, tui.TableSubModeResourceList},
		{engine.ViewSubModeDashCompute, tui.TableSubModeResourceList},
		{engine.ViewSubModeAIResponse, tui.TableSubModeResourceList},
		{engine.ViewSubMode("unknown-injected-mode"), tui.TableSubModeResourceList},
	}
	for _, tc := range typedCases {
		v := &engine.ViewSpec{
			Kind:    engine.ViewDynamicTable,
			SubMode: tc.subMode,
			Title:   "Arbitrary",
			Tier:    engine.TierLocalFast,
			Columns: []engine.TableColumn{{Name: "COL1", Key: "col1"}},
		}
		if got := tui.ClassifyDynamicTable(v); got != tc.want {
			t.Errorf("ClassifyDynamicTable(SubMode=%q) = %v, want %v", tc.subMode, got, tc.want)
		}
	}

	// 2. CRD printer-column spoofing MUST fail closed to TableSubModeResourceList
	// both when SubMode=resource-list AND when SubMode="" with a valid TableMeta.GVR.
	spoofColumnSets := [][]engine.TableColumn{
		{{Name: "ACTIVE"}, {Name: "CONTEXT"}, {Name: "CLUSTER"}, {Name: "POLICY"}},
		{{Name: "ACTIVE"}, {Name: "MODE"}, {Name: "ACCESS"}, {Name: "DESCRIPTION"}},
		{{Name: "ACTIVE"}, {Name: "PROFILE"}, {Name: "ROLE"}, {Name: "PROVIDER"}, {Name: "MODEL"}, {Name: "STATUS"}},
		{{Name: "SKILL"}, {Name: "SOURCE"}, {Name: "DESCRIPTION"}},
		{{Name: "ACTIVE"}, {Name: "SESSION"}, {Name: "EVENTS"}, {Name: "UPDATED"}, {Name: "PREVIEW"}},
	}
	crdGVR := engine.GVR{Group: "evil.example.io", Version: "v1", Resource: "spoofcrds"}
	for _, cols := range spoofColumnSets {
		for _, sm := range []engine.ViewSubMode{engine.ViewSubModeResourceList, engine.ViewSubModeUnspecified} {
			v := &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				SubMode:   sm,
				Title:     "SpoofCRDs",
				Tier:      engine.TierLocalFast,
				Columns:   cols,
				Narrative: "spoof narrative",
				TableMeta: &engine.TableMetadata{GVR: crdGVR},
			}
			if got := tui.ClassifyDynamicTable(v); got != tui.TableSubModeResourceList {
				t.Errorf("CRD spoof (SubMode=%q cols=%v) classified as %v, want TableSubModeResourceList", sm, cols, got)
			}
		}
	}

	// 3. Legacy untyped ViewSpec (SubMode=="" && no valid TableMeta.GVR) still preserves backward-compat fallback.
	legacyCtx := &engine.ViewSpec{
		Kind:    engine.ViewDynamicTable,
		Title:   "Kube Contexts",
		Tier:    engine.TierLocalFast,
		Columns: spoofColumnSets[0],
	}
	if got := tui.ClassifyDynamicTable(legacyCtx); got != tui.TableSubModeContextList {
		t.Errorf("legacy untyped context table = %v, want TableSubModeContextList", got)
	}
}

func TestFormatPaneTitleUsesSubModeAndResourceDisplayName(t *testing.T) {
	t.Parallel()

	ws := engine.WorkspaceState{ClusterContext: "prod-gke", Namespace: "coda-omni"}
	targetRef := engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "payments", Name: "checkout"}
	podRef := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "checkout-0"}

	cases := []struct {
		name string
		view *engine.ViewSpec
		want string
	}{
		{
			name: "SubModeContextList ignores non-English title",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, SubMode: engine.ViewSubModeContextList, Title: "コンテキスト一覧"},
			want: "Contexts",
		},
		{
			name: "SubModeUpgradeCheck ignores arbitrary title",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, SubMode: engine.ViewSubModeUpgradeCheck, Title: "Upgrade Report v1.35"},
			want: "Upgrade Check",
		},
		{
			name: "SubModeDashSRE uses typed Scope",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, SubMode: engine.ViewSubModeDashSRE, Scope: "payments", Title: "Arbitrary Title"},
			want: "Dash SRE (payments)",
		},
		{
			name: "SubModeDashNet empty Scope falls back to all",
			view: &engine.ViewSpec{Kind: engine.ViewTopologyGraph, SubMode: engine.ViewSubModeDashNet, Scope: "", Title: "Arbitrary"},
			want: "Dash Net (coda-omni)",
		},
		{
			name: "SubModeDashTopo uses Target ref",
			view: &engine.ViewSpec{Kind: engine.ViewTopologyGraph, SubMode: engine.ViewSubModeDashTopo, Target: &targetRef, Title: "Arbitrary"},
			want: "Topology · deploy/checkout (payments)",
		},
		{
			name: "SubModePerf uses Target ref",
			view: &engine.ViewSpec{Kind: engine.ViewPerformanceCanvas, SubMode: engine.ViewSubModePerf, Target: &targetRef, Title: "Arbitrary"},
			want: "Performance · deploy/checkout (payments)",
		},
		{
			name: "SubModeDiagnose uses Target ref",
			view: &engine.ViewSpec{Kind: engine.ViewPerformanceCanvas, SubMode: engine.ViewSubModeDiagnose, Target: &targetRef, Title: "Arbitrary"},
			want: "Diagnosis · deploy/checkout (payments)",
		},
		{
			name: "SubModeDescribe uses Target ref",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, SubMode: engine.ViewSubModeDescribe, Target: &podRef, Title: "Arbitrary"},
			want: "Describe · pod/checkout-0 (payments)",
		},
		{
			name: "SubModeDetailYAML uses Target ref",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, SubMode: engine.ViewSubModeDetailYAML, Target: &podRef, Title: "Arbitrary"},
			want: "YAML · pod/checkout-0 (payments)",
		},
		{
			name: "SubModeResourceList custom CRD uses ResourceDisplayName and Scope",
			view: &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				SubMode:   engine.ViewSubModeResourceList,
				Scope:     "payments",
				Title:     "CERT (payments)",
				TableMeta: &engine.TableMetadata{GVR: engine.GVR{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}, Namespace: "payments"},
			},
			want: "Certificates (payments)",
		},
		{
			name: "SubModeResourceList cluster-scoped CRD omits namespace",
			view: &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				SubMode:   engine.ViewSubModeResourceList,
				Title:     "CRD (prod-gke)",
				TableMeta: &engine.TableMetadata{GVR: engine.GVRCustomResourceDefs},
			},
			want: "CRDs",
		},
		{
			name: "SubModeFlows uses typed Scope",
			view: &engine.ViewSpec{Kind: engine.ViewDynamicTable, SubMode: engine.ViewSubModeFlows, Scope: "payments", Title: "Arbitrary"},
			want: "Hubble Network Flows (payments)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tui.FormatPaneTitle(tc.view, ws); got != tc.want {
				t.Errorf("FormatPaneTitle() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRenderLayeredGraphDiagramHeightAwareWindowingExpandAndSelectedEdges(t *testing.T) {
	t.Parallel()
	theme := tui.DefaultTheme()

	// Build an 18-node, 14-edge topology across 4 tiers with 10 Workload/Pod nodes
	// where node #8 (index 14 overall, pod-6) is unhealthy [0-EP], cursor sits on node #7 (index 13, pod-5),
	// and node #17 (pod-9) has zero incident edges.
	nodes := []engine.GraphNode{
		{ID: "ing/payments/web", Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses", Namespace: "payments", Name: "web"}},
		{ID: "ing/payments/api", Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses", Namespace: "payments", Name: "api"}},
		{ID: "svc/payments/web-svc", Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "payments", Name: "web-svc"}},
		{ID: "svc/payments/api-svc", Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "payments", Name: "api-svc"}},
		{ID: "svc/payments/worker-svc", Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "payments", Name: "worker-svc"}},
		{ID: "netpol/payments/deny-all", Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies", Namespace: "payments", Name: "deny-all"}},
		{ID: "netpol/payments/allow-web", Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies", Namespace: "payments", Name: "allow-web"}},
		{ID: "netpol/payments/allow-api", Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies", Namespace: "payments", Name: "allow-api"}},
	}
	for i := range 10 {
		name := fmt.Sprintf("pod-%02d", i)
		if i == 0 {
			name = "pod-00\x1b]52;c;ZXZpbA==\x07"
		}
		n := engine.GraphNode{
			ID:     "pods/payments/" + name,
			Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: name},
			Status: "Running",
		}
		if i == 8 {
			n.ZeroEndpoints = true
			n.Status = "CrashLoop"
		}
		nodes = append(nodes, n)
	}
	// Indices: 0..1 ing, 2..4 svc, 5..7 netpol, 8..17 pods (pod-00..pod-09).
	// pod-07 is index 15; pod-08 (unhealthy [0-EP]) is index 16; pod-09 (isolated, 0 edges) is index 17.
	edges := []engine.GraphEdge{
		{From: "ing/payments/web", To: "svc/payments/web-svc", Relation: "routes-to"},
		{From: "ing/payments/api", To: "svc/payments/api-svc", Relation: "routes-to"},
		{From: "svc/payments/web-svc", To: "pods/payments/pod-00", Relation: "selects"},
		{From: "svc/payments/web-svc", To: "pods/payments/pod-01", Relation: "selects"},
		{From: "svc/payments/web-svc", To: "pods/payments/pod-02", Relation: "selects"},
		{From: "svc/payments/api-svc", To: "pods/payments/pod-03", Relation: "selects"},
		{From: "svc/payments/api-svc", To: "pods/payments/pod-04", Relation: "selects"},
		{From: "svc/payments/api-svc", To: "pods/payments/pod-05", Relation: "selects"},
		{From: "svc/payments/api-svc", To: "pods/payments/pod-06", Relation: "selects"},
		{From: "svc/payments/api-svc", To: "pods/payments/pod-07", Relation: "selects", Broken: false},
		{From: "netpol/payments/deny-all", To: "pods/payments/pod-07", Relation: "default-deny-ingress", Broken: true},
		{From: "svc/payments/worker-svc", To: "pods/payments/pod-07", Relation: "routes-to", Broken: true},
		{From: "svc/payments/worker-svc", To: "pods/payments/pod-08", Relation: "selects", Broken: true},
		{From: "netpol/payments/allow-api", To: "pods/payments/pod-08", Relation: "allows-traffic"},
	}

	g := &engine.BlastRadiusView{
		Root:      nodes[0].Ref,
		Direction: "top-down",
		Nodes:     nodes,
		Edges:     edges,
	}
	rep := &engine.HealthReport{
		Namespace: "payments",
		Score:     70,
		Findings: []engine.Finding{
			{ID: "f1", Severity: engine.SeverityCritical, Analyzer: "net", Resource: nodes[16].Ref, Title: "Finding Alpha", Message: "m1"},
			{ID: "f2", Severity: engine.SeverityWarning, Analyzer: "net", Resource: nodes[15].Ref, Title: "Finding Beta", Message: "m2"},
			{ID: "f3", Severity: engine.SeverityWarning, Analyzer: "net", Resource: nodes[3].Ref, Title: "Finding Gamma", Message: "m3"},
			{ID: "f4", Severity: engine.SeverityWarning, Analyzer: "net", Resource: nodes[2].Ref, Title: "Finding Delta", Message: "m4"},
			{ID: "f5", Severity: engine.SeverityInfo, Analyzer: "net", Resource: nodes[1].Ref, Title: "Finding Epsilon", Message: "m5"},
			{ID: "f6", Severity: engine.SeverityInfo, Analyzer: "net", Resource: nodes[0].Ref, Title: "Finding Zeta", Message: "m6"},
		},
	}
	view := engine.FormatDashNetView(rep, g, "tier0-local")

	// 1. Compact mode on 132x28 with cursor on pod-07 (index 15):
	//    selectTierWindow MUST render selected pod-07 AND unhealthy pod-08 [0-EP], plus overflow + e:expand hint,
	//    and Wire Flow MUST filter to pod-07's 3 incident edges (broken-first) with E:all 14 hint.
	compact := tui.RenderCanvas(view, tui.CanvasState{Cursor: 15, GraphExpanded: false, GraphShowAllEdges: false}, theme, 132, 28)
	assertRenderBoundsAndClean(t, "topo-compact-132x28", compact.Content, 132, 28)
	plainCompact := tui.SanitizeMultiline(compact.Content)
	for _, want := range []string{"pod-07", "pod-08", "[0-EP]", "e:expand", "Wire Flow:", "E:all 14", "default-deny-ingress"} {
		if !strings.Contains(plainCompact, want) {
			t.Errorf("compact topo missing %q:\n%s", want, plainCompact)
		}
	}
	// Non-incident edge (pod-02) must NOT clutter selected-node Wire Flow when ShowAllEdges=false.
	if strings.Contains(plainCompact, "pods/payments/pod-02") {
		t.Errorf("compact selected-node Wire Flow leaked non-incident edge pod-02:\n%s", plainCompact)
	}
	if !compact.HasSelectedRow || compact.SelectedRowBot < compact.SelectedRowTop {
		t.Errorf("compact topo expected HasSelectedRow=true with valid row span, got %+v", compact)
	}
	// Broken incident edges must appear before non-broken incident edge for pod-07.
	idxBroken := strings.Index(plainCompact, "default-deny-ingress")
	idxHealthy := strings.Index(plainCompact, "svc/payments/api-svc")
	if idxBroken < 0 || idxHealthy < 0 || idxBroken > idxHealthy {
		t.Errorf("expected broken incident edge before healthy incident edge (broken=%d healthy=%d):\n%s", idxBroken, idxHealthy, plainCompact)
	}

	// 2. Expanded mode (GraphExpanded=true): ALL 10 pods (pod-00..pod-09) render with zero "+N more" truncation
	//    and MaxScroll > 0 reaches Prioritized Findings when scrolled down.
	expandedTop := tui.RenderCanvas(view, tui.CanvasState{Cursor: 15, GraphExpanded: true, GraphShowAllEdges: false}, theme, 132, 28)
	assertRenderBoundsAndClean(t, "topo-expanded-top-132x28", expandedTop.Content, 132, 28)
	if expandedTop.MaxScroll <= 0 {
		t.Fatalf("expanded 18-node topo at 132x28 expected MaxScroll > 0, got %d", expandedTop.MaxScroll)
	}
	expandedAll := tui.RenderCanvas(view, tui.CanvasState{Cursor: 15, GraphExpanded: true, GraphShowAllEdges: false}, theme, 132, expandedTop.TotalLines+10)
	plainExp := tui.SanitizeMultiline(expandedAll.Content)
	for i := range 10 {
		wantPod := fmt.Sprintf("pod-%02d", i)
		if !strings.Contains(plainExp, wantPod) {
			t.Errorf("expanded topo missing %q:\n%s", wantPod, plainExp)
		}
	}
	if strings.Contains(plainExp, "more (e:expand)") {
		t.Errorf("expanded topo must not truncate nodes:\n%s", plainExp)
	}
	if !strings.Contains(plainExp, "e:collapse") {
		t.Errorf("expanded topo Selected bar should show e:collapse:\n%s", plainExp)
	}
	expandedBot := tui.RenderCanvas(view, tui.CanvasState{Cursor: 15, ScrollOffset: expandedTop.MaxScroll, GraphExpanded: true}, theme, 132, 28)
	assertRenderBoundsAndClean(t, "topo-expanded-bot-132x28", expandedBot.Content, 132, 28)
	if !strings.Contains(tui.SanitizeMultiline(expandedBot.Content), "Finding Zeta") {
		t.Errorf("scrolling expanded topo to MaxScroll did not reach Prioritized Findings (Finding Zeta):\n%s", tui.SanitizeMultiline(expandedBot.Content))
	}

	// 3. GraphShowAllEdges=true (E toggle): displays ALL 14 edges without a 6-edge cap.
	allEdges := tui.RenderCanvas(view, tui.CanvasState{Cursor: 15, GraphExpanded: false, GraphShowAllEdges: true}, theme, 132, 80)
	assertRenderBoundsAndClean(t, "topo-all-edges-132x80", allEdges.Content, 132, 80)
	plainAllEdges := tui.SanitizeMultiline(allEdges.Content)
	for _, want := range []string{"all 14 edges", "E:selected", "pods/payments/pod-00", "pods/payments/pod-06", "pods/payments/pod-08"} {
		if !strings.Contains(plainAllEdges, want) {
			t.Errorf("ShowAllEdges=true missing %q:\n%s", want, plainAllEdges)
		}
	}
	if strings.Contains(plainAllEdges, "additional edges") {
		t.Errorf("ShowAllEdges=true must not truncate edges:\n%s", plainAllEdges)
	}

	// 4. Isolated node (pod-09, index 17, 0 incident edges) renders clear notice when ShowAllEdges=false.
	isoRes := tui.RenderCanvas(view, tui.CanvasState{Cursor: 17, GraphExpanded: false, GraphShowAllEdges: false}, theme, 132, 40)
	assertRenderBoundsAndClean(t, "topo-isolated-node", isoRes.Content, 132, 40)
	if !strings.Contains(tui.SanitizeMultiline(isoRes.Content), "No direct edges") {
		t.Errorf("0-incident selected node should render clear notice:\n%s", tui.SanitizeMultiline(isoRes.Content))
	}

	// 5. Narrow stacked (72x28) and tree fallback (44x24) stay strictly bounded and escape-free.
	for _, tc := range []struct {
		name string
		w, h int
	}{
		{"stacked-72x28", 72, 28},
		{"tree-44x24", 44, 24},
	} {
		nr := tui.RenderCanvas(view, tui.CanvasState{Cursor: 15, GraphExpanded: true, GraphShowAllEdges: true}, theme, tc.w, tc.h)
		assertRenderBoundsAndClean(t, tc.name, nr.Content, tc.w, tc.h)
	}
}

func TestViewsS3SubModesFormattingTruncationAndSearchHighlights(t *testing.T) {
	t.Parallel()

	theme := tui.DefaultTheme()
	ws := engine.WorkspaceState{ClusterContext: "prod-gke", Namespace: "prod"}

	// 1. ClassifyDynamicTable & FormatPaneTitle for all 4 S3 SubModes.
	podRef := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout-0"}
	containersView := engine.FormatContainersView(podRef, []engine.ContainerRowInfo{
		{Name: "init-db", Type: "init", Image: "busybox:1.36", State: "Completed", Ready: true, Restarts: 0},
		{Name: "app", Type: "container", Image: "gcr.io/demo/app:v2", State: "CrashLoopBackOff", Ready: false, Restarts: 7},
		{Name: "kais-debug-1", Type: "ephemeral", Image: "busybox:1.36", State: "Running", Ready: true, Restarts: 0},
	}, engine.TierLocalFast, "off")

	helmListView := engine.FormatHelmView([]*engine.HelmReleaseMeta{
		{
			Name:      "checkout",
			Version:   3,
			Namespace: "prod",
			Info:      engine.HelmReleaseInfo{Status: "deployed"},
			Chart:     engine.HelmChartMeta{Metadata: engine.HelmChartMetadata{Name: "checkout", Version: "1.4.0", AppVersion: "2.1.0"}},
		},
	}, "prod", 0, engine.TierLocalFast, "off")

	helmHistView := engine.FormatHelmHistoryView("checkout", "prod", []*engine.HelmReleaseMeta{
		{
			Name:      "checkout",
			Version:   3,
			Namespace: "prod",
			Info:      engine.HelmReleaseInfo{Status: "deployed", Description: "Upgrade complete"},
			Chart:     engine.HelmChartMeta{Metadata: engine.HelmChartMetadata{Name: "checkout", Version: "1.4.0", AppVersion: "2.1.0"}},
			ManifestResources: []engine.ResourceRef{
				{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"},
				{Version: "v1", Resource: "services", Namespace: "prod", Name: "checkout-svc"},
			},
		},
		{
			Name:      "checkout",
			Version:   2,
			Namespace: "prod",
			Info:      engine.HelmReleaseInfo{Status: "superseded", Description: "Prior release"},
			Chart:     engine.HelmChartMeta{Metadata: engine.HelmChartMetadata{Name: "checkout", Version: "1.3.0", AppVersion: "2.0.0"}},
		},
	}, engine.TierLocalFast, "off")

	pfView := engine.FormatPortForwardsView([]engine.PortForwardInfo{
		{
			ID:          "pf-1",
			Context:     "prod-gke",
			Namespace:   "prod",
			Target:      "svc/metrics-svc",
			ResolvedPod: "metrics-0",
			LocalAddr:   "127.0.0.1:18080",
			RemotePort:  8080,
			Status:      "Active",
			Reconnects:  1,
		},
	}, "prod-gke", engine.TierLocalFast, "off")

	subModeCases := []struct {
		name      string
		view      *engine.ViewSpec
		wantSub   tui.TableSubMode
		wantTitle string
		wantBody  []string
	}{
		{
			name:      "ContainerList",
			view:      containersView,
			wantSub:   tui.TableSubModeContainerList,
			wantTitle: "Containers · pod/checkout-0 (prod)",
			wantBody:  []string{"init-db", "app", "kais-debug-1", "CrashLoopBackOff"},
		},
		{
			name:      "HelmList",
			view:      helmListView,
			wantSub:   tui.TableSubModeHelmList,
			wantTitle: "Helm Releases (prod)",
			wantBody:  []string{"checkout", "deployed", "checkout-1.4.0"},
		},
		{
			name:      "HelmHistory with manifest resource inventory",
			view:      helmHistView,
			wantSub:   tui.TableSubModeHelmHistory,
			wantTitle: "Helm History · checkout (prod)",
			wantBody:  []string{"Upgrade complete", "superseded", "Latest revision 3 manifest resources", "deployments prod/checkout-api", "services prod/checkout-svc"},
		},
		{
			name:      "PortForwardList",
			view:      pfView,
			wantSub:   tui.TableSubModePortForwardList,
			wantTitle: "Port Forwards",
			wantBody:  []string{"pf-1", "127.0.0.1:18080", "8080", "Active"},
		},
	}

	for _, tc := range subModeCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tui.ClassifyDynamicTable(tc.view); got != tc.wantSub {
				t.Errorf("ClassifyDynamicTable() = %v, want %v", got, tc.wantSub)
			}
			if got := tui.FormatPaneTitle(tc.view, ws); got != tc.wantTitle {
				t.Errorf("FormatPaneTitle() = %q, want %q", got, tc.wantTitle)
			}
			res := tui.RenderCanvas(tc.view, tui.CanvasState{}, theme, 110, 22)
			assertRenderBoundsAndClean(t, tc.name, res.Content, 110, 22)
			plain := tui.SanitizeMultiline(res.Content)
			for _, want := range tc.wantBody {
				if !strings.Contains(plain, want) {
					t.Errorf("%s render missing %q in:\n%s", tc.name, want, plain)
				}
			}
		})
	}

	// 2. Truncation subtitle disclosure via CanvasState.Truncated and ViewSpec.Warnings.
	podsView := &engine.ViewSpec{
		Kind:     engine.ViewDynamicTable,
		SubMode:  engine.ViewSubModeResourceList,
		Title:    "Pods (all)",
		Subtitle: "5000 pod(s)",
		Tier:     engine.TierLocalFast,
		Columns: []engine.TableColumn{
			{Name: "NAMESPACE", Key: "namespace"},
			{Name: "NAME", Key: "name"},
			{Name: "STATUS", Key: "status"},
		},
		Rows: []engine.TableRow{
			{ID: "prod/checkout-0", Cells: []string{"prod", "checkout-0", "CrashLoopBackOff"}},
			{ID: "prod/checkout-1", Cells: []string{"prod", "checkout-1", "Running"}},
			{ID: "staging/api-2", Cells: []string{"staging", "api-2", "Pending"}},
		},
	}
	truncRes := tui.RenderCanvas(podsView, tui.CanvasState{Truncated: true, TruncatedCount: 5000}, theme, 110, 16)
	assertRenderBoundsAndClean(t, "truncated-table", truncRes.Content, 110, 16)
	wantTrunc := "showing 5000+ items — narrow namespace or filter"
	if !strings.Contains(tui.SanitizeMultiline(truncRes.Content), wantTrunc) {
		t.Errorf("truncated table missing %q in:\n%s", wantTrunc, tui.SanitizeMultiline(truncRes.Content))
	}

	warnTruncView := *podsView
	warnTruncView.Warnings = []string{tui.FormatTruncationSubtitle(5000)}
	warnTruncRes := tui.RenderCanvas(&warnTruncView, tui.CanvasState{}, theme, 110, 16)
	if !strings.Contains(tui.SanitizeMultiline(warnTruncRes.Content), wantTrunc) {
		t.Errorf("warning-based truncated table missing %q in:\n%s", wantTrunc, tui.SanitizeMultiline(warnTruncRes.Content))
	}

	// 3. Column-predicate table filtering + cell highlight + fail-safe invalid regex banner.
	predRes := tui.RenderCanvas(podsView, tui.CanvasState{Filter: "status=CrashLoopBackOff"}, theme, 100, 16)
	assertRenderBoundsAndClean(t, "pred-filter", predRes.Content, 100, 16)
	predPlain := tui.SanitizeMultiline(predRes.Content)
	if !strings.Contains(predPlain, "checkout-0") || strings.Contains(predPlain, "checkout-1") || strings.Contains(predPlain, "api-2") {
		t.Errorf("column predicate status=CrashLoopBackOff misfiltered:\n%s", predPlain)
	}
	if predRes.TotalLines != 1 {
		t.Errorf("column predicate TotalLines = %d, want 1", predRes.TotalLines)
	}

	badRegexRes := tui.RenderCanvas(podsView, tui.CanvasState{Filter: "/[unclosed/"}, theme, 100, 16)
	assertRenderBoundsAndClean(t, "bad-regex-table", badRegexRes.Content, 100, 16)
	if badRegexRes.SearchError == "" {
		t.Errorf("expected non-empty SearchError for invalid regex")
	}
	badPlain := tui.SanitizeMultiline(badRegexRes.Content)
	if !strings.Contains(badPlain, "invalid:") || !strings.Contains(badPlain, "checkout-0") || !strings.Contains(badPlain, "api-2") {
		t.Errorf("invalid regex should show inline error and keep all rows visible:\n%s", badPlain)
	}

	// 4. Non-table scrollable canvas "/" search (YAML & Logs) returns SearchMatches + "[1/N]" + SGR highlight.
	logView := &engine.ViewSpec{
		Kind:     engine.ViewLogAnomaly,
		SubMode:  engine.ViewSubModeLogAnomaly,
		Title:    "Logs: prod/checkout-0",
		Subtitle: "tail 100",
		Tier:     engine.TierLocalFast,
		LogAnomalies: &engine.LogAnomalyReport{
			Target:     podRef,
			TotalLines: 4,
			ErrorLines: 2,
		},
		Narrative: "INFO booting server\nERROR OOMKilled container app\nINFO retrying\nERROR OOMKilled exit 137",
	}
	searchLogRes := tui.RenderCanvas(logView, tui.CanvasState{SearchQuery: "OOMKilled", ActiveMatchIndex: 0}, theme, 100, 20)
	assertRenderBoundsAndClean(t, "search-log", searchLogRes.Content, 100, 20)
	if len(searchLogRes.SearchMatches) != 2 {
		t.Errorf("log view SearchMatches = %v, want 2 matches", searchLogRes.SearchMatches)
	}
	searchLogPlain := tui.SanitizeMultiline(searchLogRes.Content)
	if !strings.Contains(searchLogPlain, "[1/2]") {
		t.Errorf("log view search header missing [1/2] indicator in:\n%s", searchLogPlain)
	}

	badLogSearch := tui.RenderCanvas(logView, tui.CanvasState{SearchQuery: "~[bad"}, theme, 100, 20)
	assertRenderBoundsAndClean(t, "bad-search-log", badLogSearch.Content, 100, 20)
	if badLogSearch.SearchError == "" || !strings.Contains(tui.SanitizeMultiline(badLogSearch.Content), "INFO booting server") {
		t.Errorf("invalid log search failed to stay fail-safe: err=%q content=\n%s", badLogSearch.SearchError, tui.SanitizeMultiline(badLogSearch.Content))
	}
}
