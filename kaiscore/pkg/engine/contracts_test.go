package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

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

func TestPhase41EngineErrorsAuditSummaryRowAndViewSpecJSON(t *testing.T) {
	t.Parallel()

	for _, sentinel := range []error{engine.ErrConflict, engine.ErrForbidden, engine.ErrNotFound} {
		if sentinel == nil || sentinel.Error() == "" {
			t.Fatalf("expected non-empty sentinel error")
		}
	}
	if errors.Is(engine.ErrConflict, engine.ErrForbidden) || errors.Is(engine.ErrConflict, engine.ErrNotFound) || errors.Is(engine.ErrForbidden, engine.ErrNotFound) {
		t.Fatalf("sentinel errors must be distinct")
	}

	ts := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	row := engine.AuditSummaryRow{
		ID:           "aud-1",
		Timestamp:    ts,
		Context:      "staging-gke",
		Action:       "patch",
		Target:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"},
		Decision:     "applied",
		Rollbackable: true,
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("marshal AuditSummaryRow: %v", err)
	}
	s := string(raw)
	for _, want := range []string{`"id":"aud-1"`, `"context":"staging-gke"`, `"decision":"applied"`, `"rollbackable":true`} {
		if !strings.Contains(s, want) {
			t.Errorf("AuditSummaryRow JSON missing %s: %s", want, s)
		}
	}
	for _, omit := range []string{`"model"`, `"reason"`} {
		if strings.Contains(s, omit) {
			t.Errorf("AuditSummaryRow JSON should omit empty %s: %s", omit, s)
		}
	}

	rowWithMeta := row
	rowWithMeta.Model = "tier0-local"
	rowWithMeta.Rollbackable = false
	rowWithMeta.Reason = "already-rolled-back"
	rawMeta, err := json.Marshal(rowWithMeta)
	if err != nil {
		t.Fatalf("marshal AuditSummaryRow with meta: %v", err)
	}
	if !strings.Contains(string(rawMeta), `"model":"tier0-local"`) || !strings.Contains(string(rawMeta), `"reason":"already-rolled-back"`) {
		t.Errorf("AuditSummaryRow JSON missing model/reason: %s", string(rawMeta))
	}

	view := engine.ViewSpec{
		Kind:           engine.ViewDiffConfirmation,
		Title:          "Undo Rollback Applied: aud-1",
		Tier:           engine.TierLocalFast,
		AuditID:        "aud-rb-1",
		ConfirmOutcome: "rollback-applied",
	}
	if err := view.Validate(); err != nil {
		t.Fatalf("ViewSpec.Validate(): %v", err)
	}
	vRaw, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal ViewSpec: %v", err)
	}
	vs := string(vRaw)
	if !strings.Contains(vs, `"auditId":"aud-rb-1"`) || !strings.Contains(vs, `"confirmOutcome":"rollback-applied"`) {
		t.Errorf("ViewSpec JSON missing auditId/confirmOutcome: %s", vs)
	}

	emptyView := engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Pods", Tier: engine.TierLocalFast}
	evRaw, _ := json.Marshal(emptyView)
	if strings.Contains(string(evRaw), `"auditId"`) || strings.Contains(string(evRaw), `"confirmOutcome"`) {
		t.Errorf("ViewSpec JSON should omit empty auditId/confirmOutcome: %s", string(evRaw))
	}
}

func TestPhase42WarningsJSONSerialization(t *testing.T) {
	t.Parallel()

	deep := engine.DeepAnalysisResult{
		Narrative: "Analysis complete",
		Provider:  "gemini",
		Model:     "gemini-3-flash",
		Warnings:  []string{"MCP server \"prom\" unavailable: dial refused"},
	}
	dRaw, err := json.Marshal(deep)
	if err != nil {
		t.Fatalf("marshal DeepAnalysisResult: %v", err)
	}
	if !strings.Contains(string(dRaw), `"warnings":["MCP server \"prom\" unavailable: dial refused"]`) {
		t.Errorf("DeepAnalysisResult JSON missing warnings: %s", string(dRaw))
	}
	var roundTripDeep engine.DeepAnalysisResult
	if err := json.Unmarshal(dRaw, &roundTripDeep); err != nil {
		t.Fatalf("unmarshal DeepAnalysisResult: %v", err)
	}
	if len(roundTripDeep.Warnings) != 1 || roundTripDeep.Warnings[0] != deep.Warnings[0] {
		t.Errorf("roundTripDeep.Warnings = %#v, want %#v", roundTripDeep.Warnings, deep.Warnings)
	}

	emptyDeep := engine.DeepAnalysisResult{Narrative: "Clean", Provider: "gemini", Model: "gemini-3-flash"}
	edRaw, err := json.Marshal(emptyDeep)
	if err != nil {
		t.Fatalf("marshal empty DeepAnalysisResult: %v", err)
	}
	if strings.Contains(string(edRaw), `"warnings"`) {
		t.Errorf("DeepAnalysisResult JSON should omit empty warnings: %s", string(edRaw))
	}

	view := engine.ViewSpec{
		Kind:     engine.ViewDynamicTable,
		Title:    "Diagnose",
		Tier:     engine.TierSystem2Deep,
		Warnings: []string{"MCP server \"loki\" timed out"},
	}
	if err := view.Validate(); err != nil {
		t.Fatalf("ViewSpec.Validate(): %v", err)
	}
	vRaw, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal ViewSpec: %v", err)
	}
	if !strings.Contains(string(vRaw), `"warnings":["MCP server \"loki\" timed out"]`) {
		t.Errorf("ViewSpec JSON missing warnings: %s", string(vRaw))
	}
	var roundTripView engine.ViewSpec
	if err := json.Unmarshal(vRaw, &roundTripView); err != nil {
		t.Fatalf("unmarshal ViewSpec: %v", err)
	}
	if len(roundTripView.Warnings) != 1 || roundTripView.Warnings[0] != view.Warnings[0] {
		t.Errorf("roundTripView.Warnings = %#v, want %#v", roundTripView.Warnings, view.Warnings)
	}

	emptyView := engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Pods", Tier: engine.TierLocalFast}
	evRaw, err := json.Marshal(emptyView)
	if err != nil {
		t.Fatalf("marshal empty ViewSpec: %v", err)
	}
	if strings.Contains(string(evRaw), `"warnings"`) {
		t.Errorf("ViewSpec JSON should omit empty warnings: %s", string(evRaw))
	}
}

func TestActionConfirmValidateAllowsEmptyInputAndRejectsInvalidDecision(t *testing.T) {
	t.Parallel()

	if !engine.ActionConfirm.Valid() {
		t.Fatalf("expected ActionConfirm to be valid")
	}

	validCases := []struct {
		name string
		act  engine.Action
	}{
		{
			name: "approve with empty input",
			act: engine.Action{
				Kind:    engine.ActionConfirm,
				Confirm: &engine.ConfirmationDecision{ConfirmationID: "conf-1", Approved: true},
			},
		},
		{
			name: "force approve with empty input",
			act: engine.Action{
				Kind:    engine.ActionConfirm,
				Confirm: &engine.ConfirmationDecision{ConfirmationID: "conf-2", Approved: true, Force: true, Reason: "override pdb"},
			},
		},
		{
			name: "reject with empty input",
			act: engine.Action{
				Kind:    engine.ActionConfirm,
				Confirm: &engine.ConfirmationDecision{ConfirmationID: "conf-3", Approved: false, Reason: "user rejected"},
			},
		},
	}
	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := tc.act.Validate(); err != nil {
				t.Errorf("expected valid ActionConfirm, got %v", err)
			}
		})
	}

	invalidCases := []struct {
		name string
		act  engine.Action
	}{
		{
			name: "nil confirm decision",
			act:  engine.Action{Kind: engine.ActionConfirm},
		},
		{
			name: "blank confirmation ID",
			act: engine.Action{
				Kind:    engine.ActionConfirm,
				Confirm: &engine.ConfirmationDecision{ConfirmationID: "   ", Approved: true},
			},
		},
		{
			name: "force without approve",
			act: engine.Action{
				Kind:    engine.ActionConfirm,
				Confirm: &engine.ConfirmationDecision{ConfirmationID: "conf-4", Approved: false, Force: true},
			},
		},
		{
			name: "non-confirm kinds still require input",
			act:  engine.Action{Kind: engine.ActionCLI, Input: "   "},
		},
		{
			name: "undo still requires input",
			act:  engine.Action{Kind: engine.ActionUndo, Input: ""},
		},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := tc.act.Validate(); err == nil {
				t.Errorf("expected Action.Validate() error for %s", tc.name)
			}
		})
	}

	// Verify JSON round-trip and omitempty behavior for additive HITL and Rollout contracts.
	ts := time.Date(2026, 12, 4, 10, 30, 0, 0, time.UTC)
	pending := &engine.PendingConfirmation{
		ID:              "conf-123",
		SessionID:       "sess-1",
		Context:         "staging-gke",
		Target:          engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"},
		ResourceVersion: "101",
		HasPDBBlocker:   true,
		PDBWarnings:     []string{"PDB api-pdb has disruptionsAllowed=0"},
		Hint:            "Scale deployment prod/api to 4 replicas",
		AuditPreviewID:  "aud-prev-1",
		CreatedAt:       ts,
	}
	rollout := &engine.RolloutStatus{
		State:             "ready",
		Target:            pending.Target,
		DesiredReplicas:   4,
		UpdatedReplicas:   4,
		ReadyReplicas:     4,
		AvailableReplicas: 4,
		Generation:        3,
		ObservedGen:       3,
		ElapsedMs:         1250,
		Message:           "Deployment prod/api ready (4/4)",
	}

	actRaw, err := json.Marshal(engine.Action{
		Kind:    engine.ActionConfirm,
		Confirm: &engine.ConfirmationDecision{ConfirmationID: "conf-123", Approved: true, Force: true},
	})
	if err != nil {
		t.Fatalf("marshal ActionConfirm: %v", err)
	}
	if !strings.Contains(string(actRaw), `"confirm":{"confirmationId":"conf-123","approved":true,"force":true}`) {
		t.Errorf("unexpected ActionConfirm JSON: %s", string(actRaw))
	}

	deltaRaw, err := json.Marshal(engine.StreamDelta{Status: "Waiting for rollout 2/4 ready"})
	if err != nil {
		t.Fatalf("marshal StreamDelta: %v", err)
	}
	if !strings.Contains(string(deltaRaw), `"status":"Waiting for rollout 2/4 ready"`) {
		t.Errorf("unexpected StreamDelta JSON: %s", string(deltaRaw))
	}
	emptyDeltaRaw, _ := json.Marshal(engine.StreamDelta{Text: "hi"})
	if strings.Contains(string(emptyDeltaRaw), `"status"`) {
		t.Errorf("StreamDelta should omit empty status: %s", string(emptyDeltaRaw))
	}

	deep := engine.DeepAnalysisResult{
		Narrative:           "Applied",
		Provider:            "gemini",
		Model:               "gemini-3-flash",
		PendingConfirmation: pending,
		Rollout:             rollout,
		ConfirmOutcome:      "applied",
	}
	deepRaw, err := json.Marshal(deep)
	if err != nil {
		t.Fatalf("marshal DeepAnalysisResult: %v", err)
	}
	var rtDeep engine.DeepAnalysisResult
	if err := json.Unmarshal(deepRaw, &rtDeep); err != nil {
		t.Fatalf("unmarshal DeepAnalysisResult: %v", err)
	}
	if rtDeep.ConfirmOutcome != "applied" || rtDeep.PendingConfirmation == nil || rtDeep.PendingConfirmation.ID != "conf-123" || rtDeep.Rollout == nil || rtDeep.Rollout.State != "ready" {
		t.Fatalf("DeepAnalysisResult round-trip mismatch: %+v", rtDeep)
	}

	view := engine.ViewSpec{
		Kind:                engine.ViewDiffConfirmation,
		Title:               "Patch Applied",
		Tier:                engine.TierSystem2Deep,
		PendingConfirmation: pending,
		Rollout:             rollout,
		AuditID:             "aud-1",
		ConfirmOutcome:      "applied",
	}
	if err := view.Validate(); err != nil {
		t.Fatalf("ViewSpec.Validate(): %v", err)
	}
	viewRaw, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal ViewSpec: %v", err)
	}
	var rtView engine.ViewSpec
	if err := json.Unmarshal(viewRaw, &rtView); err != nil {
		t.Fatalf("unmarshal ViewSpec: %v", err)
	}
	if rtView.PendingConfirmation == nil || !rtView.PendingConfirmation.HasPDBBlocker || rtView.Rollout == nil || rtView.Rollout.ObservedGen != 3 {
		t.Fatalf("ViewSpec round-trip mismatch: %+v", rtView)
	}

	emptyViewRaw, _ := json.Marshal(engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Pods", Tier: engine.TierLocalFast})
	for _, omit := range []string{`"pendingConfirmation"`, `"rollout"`} {
		if strings.Contains(string(emptyViewRaw), omit) {
			t.Errorf("ViewSpec should omit empty %s: %s", omit, string(emptyViewRaw))
		}
	}
}

func TestWorkspaceStateAndModelProfileInfoJSONOmitempty(t *testing.T) {
	t.Parallel()

	if engine.ModelRoleKopilot != "kopilot" || engine.ModelRoleRouter != "router" {
		t.Fatalf("unexpected role constants: kopilot=%q router=%q", engine.ModelRoleKopilot, engine.ModelRoleRouter)
	}

	emptyWS := engine.WorkspaceState{
		ClusterContext: "dev-gke",
		Namespace:      "all",
		PolicyMode:     engine.PolicyObserve,
		ActiveView:     engine.ViewDynamicTable,
	}
	emptyRaw, err := json.Marshal(emptyWS)
	if err != nil {
		t.Fatalf("marshal empty WorkspaceState: %v", err)
	}
	for _, omit := range []string{`"serverVersion"`, `"activeKopilotProfile"`, `"activeKopilotModel"`, `"activeRouterModel"`} {
		if strings.Contains(string(emptyRaw), omit) {
			t.Errorf("empty WorkspaceState JSON should omit %s: %s", omit, string(emptyRaw))
		}
	}

	popWS := emptyWS
	popWS.ServerVersion = "v1.34.0"
	popWS.ActiveKopilotProfile = "local"
	popWS.ActiveKopilotModel = "gemma-4-26b-a4b-it"
	popWS.ActiveRouterModel = "gemini-decision-1"
	popRaw, err := json.Marshal(popWS)
	if err != nil {
		t.Fatalf("marshal populated WorkspaceState: %v", err)
	}
	var rtWS engine.WorkspaceState
	if err := json.Unmarshal(popRaw, &rtWS); err != nil {
		t.Fatalf("unmarshal WorkspaceState: %v", err)
	}
	if rtWS.ServerVersion != "v1.34.0" || rtWS.ActiveKopilotProfile != "local" || rtWS.ActiveKopilotModel != "gemma-4-26b-a4b-it" || rtWS.ActiveRouterModel != "gemini-decision-1" {
		t.Fatalf("WorkspaceState round-trip mismatch: %+v", rtWS)
	}

	info := engine.ModelProfileInfo{
		Profile:          "local",
		Role:             engine.ModelRoleKopilot,
		Provider:         "openai-compat",
		Model:            "gemma-4-26b-a4b-it",
		Endpoint:         "http://127.0.0.1:11434/v1",
		Active:           true,
		Ready:            true,
		AirgappedAllowed: true,
		Status:           "ready",
	}
	infoRaw, err := json.Marshal(info)
	if err != nil {
		t.Fatalf("marshal ModelProfileInfo: %v", err)
	}
	var rtInfo engine.ModelProfileInfo
	if err := json.Unmarshal(infoRaw, &rtInfo); err != nil {
		t.Fatalf("unmarshal ModelProfileInfo: %v", err)
	}
	if rtInfo != info {
		t.Fatalf("ModelProfileInfo round-trip mismatch: %+v != %+v", rtInfo, info)
	}

	emptyEndpointInfo := engine.ModelProfileInfo{Profile: "off", Role: engine.ModelRoleRouter, Provider: "none", Model: "off", Status: "disabled"}
	eeRaw, _ := json.Marshal(emptyEndpointInfo)
	if strings.Contains(string(eeRaw), `"endpoint"`) {
		t.Errorf("ModelProfileInfo should omit empty endpoint: %s", string(eeRaw))
	}

	pc := engine.PaletteCache{
		Contexts:        []string{"dev-gke"},
		KopilotProfiles: []string{"local"},
		RouterProfiles:  []string{"s1"},
	}
	pcRaw, err := json.Marshal(pc)
	if err != nil {
		t.Fatalf("marshal PaletteCache: %v", err)
	}
	var rtPC engine.PaletteCache
	if err := json.Unmarshal(pcRaw, &rtPC); err != nil {
		t.Fatalf("unmarshal PaletteCache: %v", err)
	}
	if len(rtPC.Contexts) != 1 || len(rtPC.KopilotProfiles) != 1 || len(rtPC.RouterProfiles) != 1 {
		t.Fatalf("PaletteCache round-trip mismatch: %+v", rtPC)
	}
}

func TestValidateSessionIDAndSanitizeSessionIDSegment(t *testing.T) {
	t.Parallel()

	validIDs := []string{
		"tui-prod-gke-a1b2c3-1",
		"tui-gke_multi-gke-ops_asia-southeast1_cluster-1c41a4-1-1",
		"inc-4821",
		"eks:us-east-1:prod@v1.34",
		"a",
		strings.Repeat("a", 128),
	}
	for _, id := range validIDs {
		if err := engine.ValidateSessionID(id); err != nil {
			t.Errorf("ValidateSessionID(%q) unexpected error: %v", id, err)
		}
	}

	invalidIDs := []string{
		"",
		"   ",
		"../etc/passwd",
		"foo/../bar",
		"foo..bar",
		"foo/bar",
		`foo\bar`,
		"sess with space",
		"sess\nnewline",
		"-leading-dash",
		".leading-dot",
		"sess;rm -rf /",
		strings.Repeat("a", 129),
	}
	for _, id := range invalidIDs {
		if err := engine.ValidateSessionID(id); err == nil {
			t.Errorf("ValidateSessionID(%q) expected error, got nil", id)
		}
	}

	rawContexts := []string{
		"arn:aws:eks:us-east-1:123456789012:cluster/prod",
		"default/api-prod:6443/admin",
		"  ../weird context name!!  ",
		"...",
		strings.Repeat("long-gke-context-", 12),
	}
	for _, ctx := range rawContexts {
		seg := engine.SanitizeSessionIDSegment(ctx, 64)
		if len(seg) == 0 || len(seg) > 64 {
			t.Fatalf("SanitizeSessionIDSegment(%q, 64) = %q (len %d), want 1..64", ctx, seg, len(seg))
		}
		composed := "tui-" + seg + "-a1b2c3-1"
		if err := engine.ValidateSessionID(composed); err != nil {
			t.Errorf("composed session ID %q from %q failed ValidateSessionID: %v", composed, ctx, err)
		}
	}
}

func TestFormatSessionResumeCommand(t *testing.T) {
	t.Parallel()

	simple := engine.FormatSessionResumeCommand(engine.ResumeCommandOptions{
		Binary:    "kais",
		SessionID: "tui-prod-abc123-1",
	})
	if simple != "kais --session tui-prod-abc123-1" {
		t.Fatalf("simple command = %q, want %q", simple, "kais --session tui-prod-abc123-1")
	}

	fullTUI := engine.FormatSessionResumeCommand(engine.ResumeCommandOptions{
		Binary:     "kais",
		SessionID:  "inc-4821",
		Kubeconfig: "/tmp/my kube/config's",
		Context:    "prod cluster",
		Namespace:  "payments",
		ConfigDir:  "/tmp/kais cfg",
		ReadOnly:   true,
		Airgapped:  true,
	})
	for _, want := range []string{
		"kais ",
		"--kubeconfig '/tmp/my kube/config'\\''s'",
		"--context 'prod cluster'",
		"-n payments",
		"--config '/tmp/kais cfg'",
		"--readonly",
		"--airgapped",
		"--session inc-4821",
	} {
		if !strings.Contains(fullTUI, want) {
			t.Errorf("fullTUI %q missing %q", fullTUI, want)
		}
	}

	cliCmd := engine.FormatSessionResumeCommand(engine.ResumeCommandOptions{
		Binary:        "kais-cli",
		Subcommand:    "ask",
		SessionID:     "cli-prod-123456",
		Context:       "prod-gke",
		AllNamespaces: true,
		QueryHint:     "<follow-up>",
	})
	wantCLI := `kais-cli --context prod-gke -A ask --session cli-prod-123456 "<follow-up>"`
	if cliCmd != wantCLI {
		t.Fatalf("cliCmd = %q, want %q", cliCmd, wantCLI)
	}

	sanitized := engine.FormatSessionResumeCommand(engine.ResumeCommandOptions{
		Binary:    "kais",
		Context:   "prod\nrm -rf /",
		SessionID: "sess-1",
	})
	if strings.ContainsAny(sanitized, "\r\n") {
		t.Fatalf("resume command must strip newlines: %q", sanitized)
	}
}

func TestFormatSkillsViewAndFormatSessionsView(t *testing.T) {
	t.Parallel()

	sv := engine.FormatSkillsView([]engine.SkillInfo{
		{Name: "crashloop-backoff", Source: "user (overrides builtin)", Description: "Custom crashloop runbook", Overrides: true},
		{Name: "oomkill-triage", Source: "builtin", Description: "Diagnose OOMKill"},
	}, "local-fast")
	if sv.Kind != engine.ViewDynamicTable || len(sv.Columns) != 3 {
		t.Fatalf("unexpected skills view: %+v", sv)
	}
	if sv.Columns[0].Name != "SKILL" || sv.Columns[1].Name != "SOURCE" || sv.Columns[2].Name != "DESCRIPTION" {
		t.Fatalf("unexpected skills columns: %+v", sv.Columns)
	}
	if len(sv.Rows) != 2 || sv.Rows[0].Ref != nil || sv.Rows[0].ID != "crashloop-backoff" {
		t.Fatalf("unexpected skills rows: %+v", sv.Rows)
	}

	now := time.Now().UTC().Add(-5 * time.Minute)
	sessView := engine.FormatSessionsView([]engine.SessionInfo{
		{ID: "tui-prod-abc-1", UpdatedAt: now, EventCount: 8, Preview: "why is checkout crashing", Active: true},
		{ID: "inc-4821", UpdatedAt: now.Add(-2 * time.Hour), EventCount: 2, Preview: "check pvc pending"},
	}, "tui-prod-abc-1", "local-fast")
	if sessView.Kind != engine.ViewDynamicTable || len(sessView.Columns) != 5 {
		t.Fatalf("unexpected sessions view: %+v", sessView)
	}
	wantCols := []string{"ACTIVE", "SESSION", "EVENTS", "UPDATED", "PREVIEW"}
	for i, c := range wantCols {
		if sessView.Columns[i].Name != c {
			t.Errorf("col[%d] = %q, want %q", i, sessView.Columns[i].Name, c)
		}
	}
	if len(sessView.Rows) != 2 || sessView.Rows[0].Ref != nil || sessView.Rows[0].ID != "tui-prod-abc-1" || sessView.Rows[0].Cells[0] != "*" {
		t.Fatalf("unexpected sessions rows: %+v", sessView.Rows)
	}
	if sessView.Rows[1].Cells[0] != "" {
		t.Errorf("inactive row ACTIVE cell = %q, want empty", sessView.Rows[1].Cells[0])
	}
}

func TestS1AdditiveContractsFindingCategoryObservedAtNodeStatsAndDoctor(t *testing.T) {
	t.Parallel()

	obs := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	if got := engine.EffectiveFindingCategory(engine.Finding{}); got != engine.FindingCategoryRuntime {
		t.Errorf("EffectiveFindingCategory(empty) = %q, want %q", got, engine.FindingCategoryRuntime)
	}
	if got := engine.EffectiveFindingCategory(engine.Finding{Category: engine.FindingCategoryPosture}); got != engine.FindingCategoryPosture {
		t.Errorf("EffectiveFindingCategory(posture) = %q, want %q", got, engine.FindingCategoryPosture)
	}
	if got := engine.EffectiveFindingCategory(engine.Finding{Category: engine.FindingCategoryUpgrade}); got != engine.FindingCategoryUpgrade {
		t.Errorf("EffectiveFindingCategory(upgrade) = %q, want %q", got, engine.FindingCategoryUpgrade)
	}

	f := engine.Finding{
		ID:         "f1",
		Category:   engine.FindingCategoryRuntime,
		ObservedAt: &obs,
	}
	if f.ObservedAt == nil || !f.ObservedAt.Equal(obs) {
		t.Fatalf("Finding.ObservedAt = %v, want %v", f.ObservedAt, obs)
	}

	snap := engine.NodeStatsSnapshot{
		Timestamp: obs,
		Available: true,
		Containers: []engine.ContainerStatsSample{
			{Namespace: "prod", Pod: "api-1", Container: "app", CFSPeriods: 100, CFSThrottled: 25, CFSThrottlePct: 25.0, WorkingSetBytes: 512 << 20, MemoryLimitBytes: 1 << 30},
		},
	}
	if !snap.Available || len(snap.Containers) != 1 || snap.Containers[0].CFSThrottlePct != 25.0 {
		t.Fatalf("unexpected NodeStatsSnapshot: %+v", snap)
	}

	perf := engine.AppPerformanceReport{CFSDataUnavailable: true, MemoryHeadroomUnavailable: true}
	if !perf.CFSDataUnavailable || !perf.MemoryHeadroomUnavailable {
		t.Fatalf("unexpected AppPerformanceReport unavailable flags: %+v", perf)
	}

	dr := engine.DoctorReport{
		GeneratedAt: obs,
		Checks: []engine.DoctorCheck{
			{Name: "config", Status: engine.DoctorStatusPass, Summary: "ok"},
			{Name: "ai-profiles", Status: engine.DoctorStatusFail, Summary: "401", Hint: "set key"},
		},
	}
	if !dr.HasFailures() {
		t.Errorf("DoctorReport.HasFailures() = false, want true")
	}
	drPass := engine.DoctorReport{
		Checks: []engine.DoctorCheck{
			{Name: "config", Status: engine.DoctorStatusPass},
			{Name: "skills", Status: engine.DoctorStatusWarn},
			{Name: "dk", Status: engine.DoctorStatusSkip},
		},
	}
	if drPass.HasFailures() {
		t.Errorf("DoctorReport.HasFailures() on pass/warn/skip = true, want false")
	}
}

func TestS2ViewSubModeValidationAndDiscoveredPaletteContracts(t *testing.T) {
	t.Parallel()

	allValid := []engine.ViewSubMode{
		engine.ViewSubModeUnspecified,
		engine.ViewSubModeResourceList,
		engine.ViewSubModeContextList,
		engine.ViewSubModeModelList,
		engine.ViewSubModePolicyList,
		engine.ViewSubModeSkillList,
		engine.ViewSubModeSessionList,
		engine.ViewSubModeDetailYAML,
		engine.ViewSubModeDescribe,
		engine.ViewSubModeHealth,
		engine.ViewSubModeUpgradeCheck,
		engine.ViewSubModeAudit,
		engine.ViewSubModeFlows,
		engine.ViewSubModeDashSRE,
		engine.ViewSubModeDashCompute,
		engine.ViewSubModeDashTopo,
		engine.ViewSubModeDashNet,
		engine.ViewSubModeBlastRadius,
		engine.ViewSubModePerf,
		engine.ViewSubModeLogAnomaly,
		engine.ViewSubModeDiffConfirm,
		engine.ViewSubModeDiagnose,
		engine.ViewSubModeAIResponse,
	}
	for _, sm := range allValid {
		if !sm.Valid() {
			t.Errorf("ViewSubMode(%q).Valid() = false, want true", sm)
		}
		v := engine.ViewSpec{Kind: engine.ViewDynamicTable, SubMode: sm, Title: "Test", Tier: engine.TierLocalFast}
		if err := v.Validate(); err != nil {
			t.Errorf("ViewSpec.Validate() failed for valid SubMode %q: %v", sm, err)
		}
	}

	if engine.ViewSubMode("unknown-injected-mode").Valid() {
		t.Errorf("unknown ViewSubMode should be invalid")
	}
	badSpec := engine.ViewSpec{
		Kind:    engine.ViewDynamicTable,
		SubMode: engine.ViewSubMode("unknown-injected-mode"),
		Title:   "Bad",
		Tier:    engine.TierLocalFast,
	}
	if err := badSpec.Validate(); err == nil || !strings.Contains(err.Error(), "sub-mode") {
		t.Errorf("ViewSpec.Validate() for unknown SubMode = %v, want error mentioning sub-mode", err)
	}

	liveDashModes := map[engine.ViewSubMode]bool{
		engine.ViewSubModeDashSRE:     true,
		engine.ViewSubModeDashCompute: true,
		engine.ViewSubModeDashTopo:    true,
		engine.ViewSubModeDashNet:     true,
	}
	for _, sm := range allValid {
		if got := sm.IsLiveDash(); got != liveDashModes[sm] {
			t.Errorf("ViewSubMode(%q).IsLiveDash() = %v, want %v", sm, got, liveDashModes[sm])
		}
	}

	if engine.MaxDiscoveredPaletteResources != 512 {
		t.Errorf("MaxDiscoveredPaletteResources = %d, want 512", engine.MaxDiscoveredPaletteResources)
	}

	target := engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"}
	v := engine.ViewSpec{
		Kind:    engine.ViewPerformanceCanvas,
		SubMode: engine.ViewSubModePerf,
		Target:  &target,
		Scope:   "prod",
		Title:   "Performance: prod/api",
		Tier:    engine.TierLocalFast,
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal ViewSpec: %v", err)
	}
	for _, want := range []string{`"subMode":"perf"`, `"scope":"prod"`, `"target":{`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("ViewSpec JSON missing %s: %s", want, string(raw))
		}
	}

	pc := engine.PaletteCache{
		Contexts: []string{"prod-gke"},
		Resources: []engine.DiscoveredResource{
			{
				GVR:        engine.GVR{Group: "cert-manager.io", Version: "v1", Resource: "certificates"},
				Kind:       "Certificate",
				Singular:   "certificate",
				ShortNames: []string{"cert", "certs"},
				Namespaced: true,
			},
		},
	}
	pcRaw, err := json.Marshal(pc)
	if err != nil {
		t.Fatalf("marshal PaletteCache: %v", err)
	}
	var decoded engine.PaletteCache
	if err := json.Unmarshal(pcRaw, &decoded); err != nil {
		t.Fatalf("unmarshal PaletteCache: %v", err)
	}
	if len(decoded.Resources) != 1 || decoded.Resources[0].Kind != "Certificate" || !decoded.Resources[0].Namespaced {
		t.Fatalf("PaletteCache.Resources round-trip mismatch: %+v", decoded.Resources)
	}

	// Verify DiscoveredResourceProvider interface shape at compile time.
	var _ engine.DiscoveredResourceProvider = stubDiscoveredProvider{}
}

type stubDiscoveredProvider struct{}

func (stubDiscoveredProvider) DiscoveredResources() []engine.DiscoveredResource { return nil }

type stubKopilotUpserter struct{}

func (stubKopilotUpserter) ProbeModelProfile(context.Context, engine.ModelProfile, map[string]string) error {
	return nil
}

func (stubKopilotUpserter) UpsertAndActivateKopilot(context.Context, engine.ModelProfile, map[string]string) error {
	return nil
}

func (stubKopilotUpserter) UpsertAndActivateRouter(engine.ModelProfile, map[string]string) error {
	return nil
}

func TestConnectRequestDecisionRouterSecretNeverSerializes(t *testing.T) {
	t.Parallel()

	var _ engine.KopilotUpserter = stubKopilotUpserter{}

	req := engine.ConnectRequest{
		Provider:             engine.ProviderGemini,
		Model:                "gemini-3.8-flash",
		APIKeyEnv:            "GEMINI_API_KEY",
		APIKey:               "AIzaSuperSecretPrimary",
		EnableDecisionRouter: true,
		DecisionModel:        "gemini-decision-1",
		DecisionAPIKeyEnv:    "GEMINI_API_KEY",
		DecisionAPIKey:       "AIzaSuperSecretDecision",
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal ConnectRequest: %v", err)
	}
	for _, secret := range []string{"AIzaSuperSecretPrimary", "AIzaSuperSecretDecision"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("ConnectRequest JSON leaked secret %q: %s", secret, string(raw))
		}
	}
	if !strings.Contains(string(raw), `"enableDecisionRouter":true`) || !strings.Contains(string(raw), `"decisionModel":"gemini-decision-1"`) {
		t.Fatalf("ConnectRequest JSON missing decision fields: %s", string(raw))
	}

	res := engine.ConnectResult{
		Profile: engine.ModelProfile{Name: "connect-gemini", Provider: engine.ProviderGemini, Model: "gemini-3.8-flash"},
		RouterProfile: &engine.ModelProfile{
			Name:      "connect-decision",
			Provider:  engine.ProviderGeminiDecision,
			Model:     "gemini-decision-1",
			APIKeyEnv: "GEMINI_API_KEY",
		},
	}
	resRaw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal ConnectResult: %v", err)
	}
	if !strings.Contains(string(resRaw), `"routerProfile":{`) {
		t.Fatalf("ConnectResult JSON missing routerProfile: %s", string(resRaw))
	}
}
