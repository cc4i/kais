package engine_test

import (
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

func TestEvalFieldPathNilRawLabelsAnnotationsAndOOBSafety(t *testing.T) {
	t.Parallel()

	docNilRaw := engine.ResourceDoc{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
		Ref: engine.ResourceRef{
			Group:     "apps",
			Version:   "v1",
			Resource:  "deployments",
			Namespace: "prod",
			Name:      "web",
		},
		UID:     "uid-123",
		Version: "42",
		Labels: map[string]string{
			"app.kubernetes.io/part-of": "checkout",
			"tier":                      "frontend",
		},
		Annotations: map[string]string{
			"example.com/owner": "team-sre",
			"kubectl.kubernetes.io/last-applied-configuration": `{"secret":"leaked"}`,
		},
	}

	cases := []struct {
		name string
		doc  engine.ResourceDoc
		path string
		want string
	}{
		{name: "nil raw dotted label", doc: docNilRaw, path: "metadata.labels.app.kubernetes.io/part-of", want: "checkout"},
		{name: "nil raw simple label", doc: docNilRaw, path: "metadata.labels.tier", want: "frontend"},
		{name: "nil raw bracketed label", doc: docNilRaw, path: "metadata.labels['app.kubernetes.io/part-of']", want: "checkout"},
		{name: "nil raw dotted annotation", doc: docNilRaw, path: "metadata.annotations.example.com/owner", want: "team-sre"},
		{name: "nil raw last-applied stripped", doc: docNilRaw, path: "metadata.annotations.kubectl.kubernetes.io/last-applied-configuration", want: ""},
		{name: "nil raw name", doc: docNilRaw, path: "metadata.name", want: "web"},
		{name: "nil raw namespace", doc: docNilRaw, path: "metadata.namespace", want: "prod"},
		{name: "nil raw uid", doc: docNilRaw, path: "metadata.uid", want: "uid-123"},
		{name: "nil raw kind", doc: docNilRaw, path: "kind", want: "Deployment"},
		{name: "nil raw slice index", doc: docNilRaw, path: ".spec.containers[0].image", want: ""},
	}

	for _, tc := range cases {
		if got := engine.EvalFieldPath(tc.doc, tc.path); got != tc.want {
			t.Errorf("%s: EvalFieldPath(%q) = %q, want %q", tc.name, tc.path, got, tc.want)
		}
	}

	docRaw := engine.ResourceDoc{
		APIVersion: "v1",
		Kind:       "Pod",
		Ref:        engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-0"},
		Raw: map[string]any{
			"metadata": map[string]any{
				"annotations": map[string]any{
					"custom.io/tag": "blue",
					"kubectl.kubernetes.io/last-applied-configuration": `{"kind":"Secret"}`,
				},
			},
			"spec": map[string]any{
				"nodeName": "node-a",
				"containers": []any{
					map[string]any{"name": "app", "image": "ghcr.io/cc4i/app:v2"},
					map[string]any{"name": "sidecar", "image": "envoy:1.30"},
				},
			},
			"status": map[string]any{
				"podIP": "10.0.1.5",
			},
		},
	}

	rawCases := []struct {
		path string
		want string
	}{
		{".spec.containers[0].image", "ghcr.io/cc4i/app:v2"},
		{"spec.containers[1].image", "envoy:1.30"},
		{"spec['containers'][0]['image']", "ghcr.io/cc4i/app:v2"},
		{".status.podIP", "10.0.1.5"},
		{"metadata.annotations.custom.io/tag", "blue"},
		{"metadata.annotations.kubectl.kubernetes.io/last-applied-configuration", ""},
		{"metadata.annotations['kubectl.kubernetes.io/last-applied-configuration']", ""},
		{"spec.containers[99].image", ""},
		{"spec.containers[-1].image", ""},
		{"spec.containers[abc].image", ""},
		{"spec.containers[.image", ""},
		{"spec.nodeName[0]", ""},
		{"", ""},
		{"..", ""},
	}
	for _, tc := range rawCases {
		if got := engine.EvalFieldPath(docRaw, tc.path); got != tc.want {
			t.Errorf("EvalFieldPath(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

func TestSecretPathAllowlistAndCustomSpecParsing(t *testing.T) {
	t.Parallel()

	allowed := []string{
		"metadata.name",
		".metadata.name",
		"metadata.namespace",
		"metadata.creationTimestamp",
		"metadata.uid",
		"metadata.resourceVersion",
		"type",
		"immutable",
		"metadata.labels.app.kubernetes.io/name",
		"metadata.labels['env']",
	}
	for _, p := range allowed {
		if !engine.IsAllowedSecretPath(p) {
			t.Errorf("IsAllowedSecretPath(%q) = false, want true", p)
		}
		if engine.IsBlockedSecretPath(p) {
			t.Errorf("IsBlockedSecretPath(%q) = true, want false", p)
		}
	}

	blocked := []string{
		"",
		".",
		"data",
		".data",
		"..data",
		"data.token",
		".data['tls.key']",
		`data["password"]`,
		"stringData",
		"stringData.apiKey",
		"stringdata.secret",
		"metadata",
		".metadata",
		"metadata.annotations",
		"metadata.annotations.foo",
		"metadata.annotations['kubectl.kubernetes.io/last-applied-configuration']",
		"metadata.managedFields",
		"metadata.labels",
		"metadata.labels.api-token",
		"metadata.labels.my-secret",
		"metadata.labels.password",
		"spec.data",
		"data[",
	}
	for _, p := range blocked {
		if engine.IsAllowedSecretPath(p) {
			t.Errorf("IsAllowedSecretPath(%q) = true, want false", p)
		}
	}

	explicitBlocked := []string{
		"",
		".",
		"data",
		"..data",
		"data.password",
		`data["token"]`,
		"stringData.key",
		"metadata",
		"metadata.annotations",
		"metadata.annotations.example.com/a",
		"metadata.annotations['kubectl.kubernetes.io/last-applied-configuration']",
	}
	for _, p := range explicitBlocked {
		if !engine.IsBlockedSecretPath(p) {
			t.Errorf("IsBlockedSecretPath(%q) = false, want true", p)
		}
	}

	hdr, path, err := engine.ParseCustomColumnSpec("IMG:.spec.containers[0].image")
	if err != nil || hdr != "IMG" || path != ".spec.containers[0].image" {
		t.Fatalf("ParseCustomColumnSpec valid = (%q, %q, %v)", hdr, path, err)
	}
	for _, bad := range []string{"", "NO_COLON", ":spec.name", "IMG:", "IMG:..", "BAD\nHDR:.spec.name"} {
		if _, _, err := engine.ParseCustomColumnSpec(bad); err == nil {
			t.Errorf("ParseCustomColumnSpec(%q) expected error, got nil", bad)
		}
	}
}

func TestParseQuantitiesAndPercentUsageZeroAndPartialLimits(t *testing.T) {
	t.Parallel()

	cpuCases := []struct {
		raw  string
		want int64
		ok   bool
	}{
		{"250m", 250, true},
		{"0.5", 500, true},
		{"2", 2000, true},
		{"0", 0, true},
		{"0m", 0, true},
		{"500000000n", 500, true},
		{"1k", 1000000, true},
		{"-100m", 0, false},
		{"", 0, false},
		{"128Mi", 0, false},
		{"bogus", 0, false},
	}
	for _, tc := range cpuCases {
		got, ok := engine.ParseQuantityMilliCPU(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Errorf("ParseQuantityMilliCPU(%q) = (%d, %v), want (%d, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}

	byteCases := []struct {
		raw  string
		want int64
		ok   bool
	}{
		{"128Mi", 128 << 20, true},
		{"2Gi", 2 << 30, true},
		{"1000Ki", 1000 << 10, true},
		{"500", 500, true},
		{"0", 0, true},
		{"0Mi", 0, true},
		{"1k", 1000, true},
		{"2M", 2_000_000, true},
		{"-1Mi", 0, false},
		{"", 0, false},
		{"100MiB", 0, false},
	}
	for _, tc := range byteCases {
		got, ok := engine.ParseQuantityBytes(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Errorf("ParseQuantityBytes(%q) = (%d, %v), want (%d, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	pods := []engine.ResourceDoc{
		{
			Kind: "Pod",
			Ref:  engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "zero-limits"},
			Raw: map[string]any{
				"metadata": map[string]any{"creationTimestamp": now.Add(-5 * time.Minute).Format(time.RFC3339)},
				"spec": map[string]any{
					"containers": []any{
						map[string]any{
							"name": "app",
							"resources": map[string]any{
								"limits":   map[string]any{"cpu": "0m", "memory": "0Mi"},
								"requests": map[string]any{"cpu": "0", "memory": "0"},
							},
						},
					},
				},
				"status": map[string]any{"phase": "Running"},
			},
		},
		{
			Kind: "Pod",
			Ref:  engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "partial-limits"},
			Raw: map[string]any{
				"metadata": map[string]any{"creationTimestamp": now.Add(-10 * time.Minute).Format(time.RFC3339)},
				"spec": map[string]any{
					"containers": []any{
						map[string]any{
							"name": "app",
							"resources": map[string]any{
								"limits":   map[string]any{"cpu": "500m", "memory": "256Mi"},
								"requests": map[string]any{"cpu": "250m"},
							},
						},
						map[string]any{
							"name": "sidecar",
						},
					},
				},
				"status": map[string]any{"phase": "Running"},
			},
		},
	}

	metrics := &engine.MetricsSnapshot{
		Available: true,
		Pods: []engine.PodMetrics{
			{Namespace: "prod", Name: "zero-limits", CPUMilli: 100, MemoryBytes: 64 << 20},
			{Namespace: "prod", Name: "partial-limits", CPUMilli: 400, MemoryBytes: 128 << 20},
		},
		Nodes: []engine.NodeMetrics{
			{Name: "node-zero", CPUMilli: 500, MemoryBytes: 512 << 20, CPUAllocatableMilli: 0, MemoryAllocatableBytes: 0},
		},
	}

	view := engine.FormatResourceTableWithOptions("Pods", engine.GVRPods, pods, engine.ResourceTableOptions{
		Columns: []string{"NAME", "%CPU/L", "%MEM/L", "%CPU/R", "%MEM/R"},
		Metrics: metrics,
		Now:     now,
	})
	if len(view.Rows) != 2 {
		t.Fatalf("expected 2 pod rows, got %d", len(view.Rows))
	}
	// Rows sorted by NAME:asc -> partial-limits then zero-limits
	if got := view.Rows[0].Cells; got[0] != "partial-limits" || got[1] != "80%" || got[2] != "50%" || got[3] != "160%" || got[4] != "-" {
		t.Errorf("partial-limits pct cells = %v, want [partial-limits 80%% 50%% 160%% -]", got)
	}
	if got := view.Rows[1].Cells; got[0] != "zero-limits" || got[1] != "-" || got[2] != "-" || got[3] != "-" || got[4] != "-" {
		t.Errorf("zero-limits pct cells = %v, want [zero-limits - - - -]", got)
	}

	nodeView := engine.FormatResourceTableWithOptions("Nodes", engine.GVRNodes, []engine.ResourceDoc{
		{Kind: "Node", Ref: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "node-zero"}},
	}, engine.ResourceTableOptions{
		Columns: []string{"NAME", "%CPU", "%MEM"},
		Metrics: metrics,
		Now:     now,
	})
	if got := nodeView.Rows[0].Cells; got[1] != "-" || got[2] != "-" {
		t.Errorf("node-zero pct cells = %v, want [- -] on zero allocatable", got[1:])
	}
}

func TestParseQuantityDecimal(t *testing.T) {
	t.Parallel()

	cases := []struct {
		raw  string
		want float64
		ok   bool
	}{
		{"10", 10, true},
		{"1.5", 1.5, true},
		{"500m", 0.5, true},
		{"2k", 2000, true},
		{"1Ki", 1024, true},
		{"3M", 3e6, true},
		{"0", 0, true},
		{"-1", 0, false},
		{"", 0, false},
		{"bad", 0, false},
	}
	for _, tc := range cases {
		got, ok := engine.ParseQuantityDecimal(tc.raw)
		if ok != tc.ok {
			t.Errorf("ParseQuantityDecimal(%q) ok = %v, want %v (got=%v)", tc.raw, ok, tc.ok, got)
			continue
		}
		if ok && (got < tc.want-1e-6 || got > tc.want+1e-6) {
			t.Errorf("ParseQuantityDecimal(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}
