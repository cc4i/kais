package engine_test

import (
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

func TestGVRStringAndValid(t *testing.T) {
	t.Parallel()

	corePods := engine.GVR{Version: "v1", Resource: "pods"}
	if !corePods.Valid() {
		t.Fatalf("expected core pods GVR to be valid")
	}
	if got, want := corePods.String(), "v1/pods"; got != want {
		t.Errorf("corePods.String() = %q, want %q", got, want)
	}

	deploy := engine.GVR{Group: "apps", Version: "v1", Resource: "deployments"}
	if !deploy.Valid() {
		t.Fatalf("expected apps/v1/deployments GVR to be valid")
	}
	if got, want := deploy.String(), "apps/v1/deployments"; got != want {
		t.Errorf("deploy.String() = %q, want %q", got, want)
	}

	invalid := engine.GVR{Group: "apps"}
	if invalid.Valid() {
		t.Errorf("expected incomplete GVR to be invalid")
	}
}

func TestActionKindAndValidate(t *testing.T) {
	t.Parallel()

	validKinds := []engine.ActionKind{
		engine.ActionShortcut,
		engine.ActionChipClick,
		engine.ActionCLI,
		engine.ActionNaturalLanguage,
		engine.ActionUndo,
	}
	for _, k := range validKinds {
		if !k.Valid() {
			t.Errorf("expected ActionKind %q to be valid", k)
		}
	}
	if engine.ActionKind("unknown").Valid() {
		t.Errorf("expected unknown ActionKind to be invalid")
	}

	ok := engine.Action{Kind: engine.ActionNaturalLanguage, Input: "analyze checkout-api performance"}
	if err := ok.Validate(); err != nil {
		t.Errorf("valid Action failed validation: %v", err)
	}

	if err := (engine.Action{Kind: "bad", Input: "x"}).Validate(); err == nil {
		t.Errorf("expected error for invalid ActionKind")
	}
	if err := (engine.Action{Kind: engine.ActionShortcut, Input: "   "}).Validate(); err == nil {
		t.Errorf("expected error for empty Action input")
	}
}

func TestWorkspaceStateViewStack(t *testing.T) {
	t.Parallel()

	ws := engine.WorkspaceState{
		ClusterContext: "prod-gke",
		Namespace:      "prod",
		PolicyMode:     engine.PolicyObserve,
		ActiveView:     engine.ViewDynamicTable,
	}

	ws.PushView(engine.ViewPerformanceCanvas)
	if ws.ActiveView != engine.ViewPerformanceCanvas {
		t.Fatalf("ActiveView = %q, want %q", ws.ActiveView, engine.ViewPerformanceCanvas)
	}
	if len(ws.ViewStack) != 1 || ws.ViewStack[0] != engine.ViewDynamicTable {
		t.Fatalf("ViewStack = %v, want [%q]", ws.ViewStack, engine.ViewDynamicTable)
	}

	ws.PushView(engine.ViewTopologyGraph)
	prev, ok := ws.PopView()
	if !ok || prev != engine.ViewPerformanceCanvas || ws.ActiveView != engine.ViewPerformanceCanvas {
		t.Fatalf("first PopView() = (%q, %v), ActiveView = %q", prev, ok, ws.ActiveView)
	}

	prev, ok = ws.PopView()
	if !ok || prev != engine.ViewDynamicTable || ws.ActiveView != engine.ViewDynamicTable {
		t.Fatalf("second PopView() = (%q, %v), ActiveView = %q", prev, ok, ws.ActiveView)
	}

	if _, ok := ws.PopView(); ok {
		t.Errorf("expected PopView on empty stack to return false")
	}
}

func TestWorkspaceStateViewStackFIFOCap50(t *testing.T) {
	t.Parallel()

	ws := engine.WorkspaceState{ActiveView: engine.ViewDynamicTable}
	views := []engine.ViewKind{
		engine.ViewDynamicTable,
		engine.ViewPerformanceCanvas,
		engine.ViewTopologyGraph,
		engine.ViewLogAnomaly,
		engine.ViewDiffConfirmation,
	}
	// Push 60 distinct transitions; each PushView pushes the prior ActiveView onto ViewStack.
	expectedPushed := make([]engine.ViewKind, 0, 60)
	for i := range 60 {
		expectedPushed = append(expectedPushed, ws.ActiveView)
		next := views[(i+1)%len(views)]
		if next == ws.ActiveView {
			next = views[(i+2)%len(views)]
		}
		ws.PushView(next)
	}
	if len(ws.ViewStack) != 50 {
		t.Fatalf("len(ViewStack) = %d, want 50", len(ws.ViewStack))
	}
	wantTail := expectedPushed[10:]
	for i := range 50 {
		if ws.ViewStack[i] != wantTail[i] {
			t.Fatalf("ViewStack[%d] = %q, want FIFO oldest-evicted %q", i, ws.ViewStack[i], wantTail[i])
		}
	}
}

func TestViewSpecValidate(t *testing.T) {
	t.Parallel()

	valid := engine.ViewSpec{
		Kind:  engine.ViewPerformanceCanvas,
		Title: "checkout-api Performance",
		Tier:  engine.TierSystem1Fast,
		Chips: []engine.ActionChip{
			{Hotkey: "1", Label: "Inspect Topology", Command: "topo checkout-api", Tier: engine.TierLocalFast},
		},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid ViewSpec failed: %v", err)
	}

	cases := []struct {
		name string
		spec engine.ViewSpec
	}{
		{
			name: "invalid view kind",
			spec: engine.ViewSpec{Kind: "bad", Title: "x", Tier: engine.TierLocalFast},
		},
		{
			name: "empty title",
			spec: engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: " ", Tier: engine.TierLocalFast},
		},
		{
			name: "invalid routing tier",
			spec: engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Pods", Tier: "bad"},
		},
		{
			name: "invalid chip",
			spec: engine.ViewSpec{
				Kind:  engine.ViewDynamicTable,
				Title: "Pods",
				Tier:  engine.TierLocalFast,
				Chips: []engine.ActionChip{{Hotkey: "1", Label: "", Command: "x", Tier: engine.TierLocalFast}},
			},
		},
		{
			name: "too many chips (>4)",
			spec: engine.ViewSpec{
				Kind:  engine.ViewDynamicTable,
				Title: "Pods",
				Tier:  engine.TierLocalFast,
				Chips: []engine.ActionChip{
					{Hotkey: "1", Label: "A", Command: "a", Tier: engine.TierLocalFast},
					{Hotkey: "2", Label: "B", Command: "b", Tier: engine.TierLocalFast},
					{Hotkey: "3", Label: "C", Command: "c", Tier: engine.TierLocalFast},
					{Hotkey: "4", Label: "D", Command: "d", Tier: engine.TierLocalFast},
					{Hotkey: "5", Label: "E", Command: "e", Tier: engine.TierLocalFast},
				},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := tc.spec.Validate(); err == nil {
				t.Errorf("expected ViewSpec.Validate() error for %s", tc.name)
			}
		})
	}
}

func TestSeverityAndHealthScoreInvariants(t *testing.T) {
	t.Parallel()

	for _, s := range []engine.Severity{engine.SeverityCritical, engine.SeverityWarning, engine.SeverityInfo} {
		if !s.Valid() {
			t.Errorf("expected severity %q to be valid", s)
		}
	}
	if engine.Severity("fatal").Valid() {
		t.Errorf("expected unknown severity to be invalid")
	}

	report := engine.HealthReport{ClusterContext: "prod", Score: 105}
	if err := report.Validate(); err == nil {
		t.Errorf("expected error for HealthReport score > 100")
	}
	report.Score = -1
	if err := report.Validate(); err == nil {
		t.Errorf("expected error for HealthReport score < 0")
	}
	report.Score = 88
	if err := report.Validate(); err != nil {
		t.Errorf("expected valid HealthReport, got %v", err)
	}
}
