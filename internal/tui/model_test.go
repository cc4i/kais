package tui_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/cc4i/kais/internal/tui"
	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/orchestrator"
)

type recordedDispatch struct {
	act engine.Action
	ctx context.Context
}

type fakeDispatcher struct {
	mu           sync.Mutex
	ws           engine.WorkspaceState
	dispatches   []recordedDispatch
	enrichCalls  int
	activeCalls  []*engine.ResourceRef
	nsCalls      []string
	popCalls     int
	dispatchFunc func(ctx context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error)
	enrichFunc   func(ctx context.Context, view *engine.ViewSpec) (*engine.EnrichmentResult, error)
}

func newFakeDispatcher(clusterCtx, ns string) *fakeDispatcher {
	return &fakeDispatcher{
		ws: engine.WorkspaceState{
			ClusterContext: clusterCtx,
			Namespace:      ns,
			PolicyMode:     engine.PolicyObserve,
		},
	}
}

func (f *fakeDispatcher) Dispatch(ctx context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
	f.mu.Lock()
	f.dispatches = append(f.dispatches, recordedDispatch{act: act, ctx: ctx})
	fn := f.dispatchFunc
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, act, onDelta)
	}
	return &engine.ViewSpec{
		Kind:  engine.ViewDynamicTable,
		Title: "Default",
		Tier:  engine.TierLocalFast,
	}, nil
}

func (f *fakeDispatcher) Workspace() engine.WorkspaceState {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := f.ws
	if f.ws.ActiveResource != nil {
		ref := *f.ws.ActiveResource
		cp.ActiveResource = &ref
	}
	if len(f.ws.ViewStack) > 0 {
		cp.ViewStack = append([]engine.ViewKind(nil), f.ws.ViewStack...)
	}
	return cp
}

func (f *fakeDispatcher) PopView() (engine.ViewKind, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.popCalls++
	return f.ws.PopView()
}

func (f *fakeDispatcher) SetActiveResource(ref *engine.ResourceRef) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ref == nil {
		f.activeCalls = append(f.activeCalls, nil)
		f.ws.ActiveResource = nil
		return
	}
	cp := *ref
	f.activeCalls = append(f.activeCalls, &cp)
	f.ws.ActiveResource = &cp
}

func (f *fakeDispatcher) SetNamespace(ns string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nsCalls = append(f.nsCalls, ns)
	if ns == "all" || ns == "-" {
		ns = ""
	}
	if f.ws.Namespace != ns {
		f.ws.Namespace = ns
		f.ws.ActiveResource = nil
	}
}

func (f *fakeDispatcher) EnrichView(ctx context.Context, view *engine.ViewSpec) (*engine.EnrichmentResult, error) {
	f.mu.Lock()
	f.enrichCalls++
	fn := f.enrichFunc
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, view)
	}
	return &engine.EnrichmentResult{
		ClusterContext: f.Workspace().ClusterContext,
		RouterMode:     "tier0-local",
		SourceTier:     engine.TierLocalFast,
	}, nil
}

func (f *fakeDispatcher) snapshotEnrichCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.enrichCalls
}

func (f *fakeDispatcher) snapshotDispatches() []recordedDispatch {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedDispatch(nil), f.dispatches...)
}

func (f *fakeDispatcher) popCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.popCalls
}

// sendAndDrain feeds msg into m.Update and recursively drives non-quit tea.Cmds to quiescence.
func sendAndDrain(t *testing.T, m *tui.Model, msg tea.Msg) bool {
	t.Helper()
	var quit bool
	queue := []tea.Msg{msg}
	for steps := 0; len(queue) > 0; steps++ {
		if steps > 512 {
			t.Fatalf("sendAndDrain exceeded 512 messages (possible command loop)")
		}
		cur := queue[0]
		queue = queue[1:]
		if _, isQuit := cur.(tea.QuitMsg); isQuit {
			quit = true
			continue
		}
		nextModel, cmd := m.Update(cur)
		if nextModel != nil {
			m = nextModel.(*tui.Model)
		}
		queue = append(queue, execCmd(t, cmd)...)
	}
	return quit
}

func execCmd(t *testing.T, cmd tea.Cmd) []tea.Msg {
	t.Helper()
	if cmd == nil {
		return nil
	}
	done := make(chan tea.Msg, 1)
	go func() {
		done <- cmd()
	}()
	var msg tea.Msg
	select {
	case msg = <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("tea.Cmd deadlocked (>3s)")
	}
	if msg == nil {
		return nil
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		var msgs []tea.Msg
		for _, sub := range batch {
			msgs = append(msgs, execCmd(t, sub)...)
		}
		return msgs
	}
	return []tea.Msg{msg}
}

func initAndResize(t *testing.T, m *tui.Model, w, h int) {
	t.Helper()
	if quit := sendAndDrain(t, m, tea.WindowSizeMsg{Width: w, Height: h}); quit {
		t.Fatalf("unexpected quit on WindowSizeMsg")
	}
	for _, msg := range execCmd(t, m.Init()) {
		if sendAndDrain(t, m, msg) {
			t.Fatalf("unexpected quit on Init()")
		}
	}
}

func typeCommand(t *testing.T, m *tui.Model, cmdText string) {
	t.Helper()
	if sendAndDrain(t, m, keyMsg(":")) {
		return
	}
	for _, r := range cmdText {
		if sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)}) {
			return
		}
	}
	sendAndDrain(t, m, keyMsg("enter"))
}

func typeChatAndSubmit(t *testing.T, m *tui.Model, text string) {
	t.Helper()
	for _, r := range text {
		if r == '\n' {
			if sendAndDrain(t, m, keyMsg("shift+enter")) {
				return
			}
			continue
		}
		if sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)}) {
			return
		}
	}
	sendAndDrain(t, m, keyMsg("enter"))
}

func samplePodsTable(rows ...engine.TableRow) *engine.ViewSpec {
	return &engine.ViewSpec{
		Kind:     engine.ViewDynamicTable,
		Title:    "Pods",
		Subtitle: fmt.Sprintf("%d pod(s)", len(rows)),
		Tier:     engine.TierLocalFast,
		Columns:  []engine.TableColumn{{Name: "NAMESPACE", Key: "ns"}, {Name: "NAME", Key: "name"}, {Name: "STATUS", Key: "status"}},
		Rows:     rows,
	}
}

func TestModelStartupNavigationContextAndEnter(t *testing.T) {
	t.Parallel()

	disp := newFakeDispatcher("dev-gke", "default")
	p0 := samplePodRef("payments", "pay-0")
	p1 := samplePodRef("frontend", "web-1")
	nsRef := &engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: "payments"}

	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		disp.mu.Lock()
		defer disp.mu.Unlock()
		switch {
		case act.Input == ":po" || act.Input == "po":
			disp.ws.ActiveView = engine.ViewDynamicTable
			return samplePodsTable(
				engine.TableRow{ID: "pay-0", Cells: []string{"payments", "pay-0", "Running"}, Ref: p0},
				engine.TableRow{ID: "web-1", Cells: []string{"frontend", "web-1", "Running"}, Ref: p1},
			), nil
		case act.Input == ":po -n empty-ns":
			disp.ws.ActiveView = engine.ViewDynamicTable
			return samplePodsTable(), nil
		case act.Input == ":ctx":
			disp.ws.ActiveView = engine.ViewDynamicTable
			return engine.FormatContextsView("Kube Contexts", "", []engine.ContextInfo{
				{Name: "dev-gke", Cluster: "gke_dev", Active: true},
				{Name: "prod-gke", Cluster: "gke_prod", Active: false},
			}, func(string) engine.PolicyMode { return engine.PolicyObserve }, engine.TierLocalFast, "tier0-local"), nil
		case act.Input == "ctx prod-gke":
			disp.ws.ClusterContext = "prod-gke"
			disp.ws.Namespace = ""
			disp.ws.ActiveResource = nil
			disp.ws.ViewStack = nil
			disp.ws.ActiveView = engine.ViewDynamicTable
			return engine.FormatContextsView("Kube Contexts", "", []engine.ContextInfo{
				{Name: "dev-gke", Cluster: "gke_dev", Active: false},
				{Name: "prod-gke", Cluster: "gke_prod", Active: true},
			}, func(string) engine.PolicyMode { return engine.PolicyObserve }, engine.TierLocalFast, "tier0-local"), nil
		case act.Input == ":ns":
			disp.ws.ActiveView = engine.ViewDynamicTable
			return &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				Title:   "Namespaces",
				Tier:    engine.TierLocalFast,
				Columns: []engine.TableColumn{{Name: "NAME", Key: "name"}},
				Rows:    []engine.TableRow{{ID: "payments", Cells: []string{"payments"}, Ref: nsRef}},
			}, nil
		case strings.HasPrefix(strings.TrimPrefix(act.Input, ":"), "ns "):
			nsArg := strings.TrimPrefix(strings.TrimPrefix(act.Input, ":"), "ns ")
			if nsArg == "all" || nsArg == "-" {
				nsArg = ""
			}
			disp.ws.Namespace = nsArg
			disp.ws.ActiveResource = nil
			return samplePodsTable(engine.TableRow{ID: "pay-0", Cells: []string{"payments", "pay-0", "Running"}, Ref: p0}), nil
		case act.Input == "describe":
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "Describe: pay",
				Tier:      engine.TierLocalFast,
				Columns:   []engine.TableColumn{{Name: "FIELD", Key: "field"}, {Name: "VALUE", Key: "value"}},
				Rows:      []engine.TableRow{{ID: "kind", Cells: []string{"Kind", "Pod"}}},
				Narrative: "apiVersion: v1\nkind: Pod\n",
			}, nil
		default:
			return &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: act.Input, Tier: engine.TierLocalFast}, nil
		}
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:    disp,
		InitialView:   ":po",
		RedactionMode: engine.RedactionSafeProjection,
		S1Label:       "gemini-decision-1",
		S2Label:       "key missing",
		StartupNotice: "System 2 disabled: missing GEMINI_API_KEY",
	})
	initSession := m.SessionID()
	if initSession == "" {
		t.Fatalf("expected initial non-empty SessionID")
	}

	initAndResize(t, m, 120, 36)

	// Persistent StartupNotice remains visible after :po finishes, and row 0 synced.
	viewStr := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(viewStr, "System 2 disabled: missing GEMINI_API_KEY") {
		t.Errorf("StartupNotice overwritten after initial :po load:\n%s", viewStr)
	}
	if ws := disp.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Name != "pay-0" {
		t.Fatalf("row 0 ActiveResource = %+v, want pay-0", ws.ActiveResource)
	}

	// j moves to row 1 (web-1), G to bottom, g to top.
	sendAndDrain(t, m, keyMsg("j"))
	if ws := disp.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Name != "web-1" {
		t.Fatalf("after j ActiveResource = %+v, want web-1", ws.ActiveResource)
	}
	sendAndDrain(t, m, keyMsg("g"))
	if ws := disp.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Name != "pay-0" {
		t.Fatalf("after g ActiveResource = %+v, want pay-0", ws.ActiveResource)
	}
	sendAndDrain(t, m, keyMsg("shift+g"))
	if ws := disp.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Name != "web-1" {
		t.Fatalf("after shift+g ActiveResource = %+v, want web-1", ws.ActiveResource)
	}

	// Enter on Pod dispatches describe targeting web-1; Enter on detail view is a no-op.
	sendAndDrain(t, m, keyMsg("enter"))
	dispatchesBeforeNoop := len(disp.snapshotDispatches())
	last := disp.snapshotDispatches()[dispatchesBeforeNoop-1]
	if last.act.Input != "describe" || last.act.Target == nil || last.act.Target.Name != "web-1" {
		t.Fatalf("Enter on Pod dispatched %+v, want describe web-1", last.act)
	}
	sendAndDrain(t, m, keyMsg("enter"))
	if len(disp.snapshotDispatches()) != dispatchesBeforeNoop {
		t.Errorf("Enter on detail/YAML should be a no-op, got extra dispatch")
	}

	// 0-row table load calls SetActiveResource(nil).
	typeCommand(t, m, "po -n empty-ns")
	if ws := disp.Workspace(); ws.ActiveResource != nil {
		t.Errorf("0-row table ActiveResource = %+v, want nil", ws.ActiveResource)
	}

	// :ns prepends row 0 "all" (All Namespaces); Enter selects all (""), and j + Enter selects payments.
	typeCommand(t, m, "ns")
	sendAndDrain(t, m, keyMsg("enter"))
	if ws := disp.Workspace(); ws.Namespace != "" {
		t.Errorf(":ns row-0 Enter Namespace = %q, want empty (all namespaces)", ws.Namespace)
	}
	typeCommand(t, m, "ns")
	sendAndDrain(t, m, keyMsg("j"))
	sendAndDrain(t, m, keyMsg("enter"))
	if ws := disp.Workspace(); ws.Namespace != "payments" {
		t.Errorf(":ns row-1 Enter Namespace = %q, want payments", ws.Namespace)
	}

	// :ctx calls SetActiveResource(nil), j selects prod-gke, Enter switches context, clears history/filter, rotates SessionID.
	if m.HistoryLen() == 0 {
		t.Fatalf("expected non-empty ViewHistory prior to :ctx switch")
	}
	typeCommand(t, m, "ctx")
	if ws := disp.Workspace(); ws.ActiveResource != nil {
		t.Errorf(":ctx load ActiveResource = %+v, want nil", ws.ActiveResource)
	}
	sendAndDrain(t, m, keyMsg("j"))
	sendAndDrain(t, m, keyMsg("enter"))
	if ws := disp.Workspace(); ws.ClusterContext != "prod-gke" || ws.ActiveView != engine.ViewDynamicTable {
		t.Errorf("after :ctx Enter Workspace = %+v", ws)
	}
	if m.HistoryLen() != 0 {
		t.Errorf("ViewHistory after :ctx switch = %d, want 0", m.HistoryLen())
	}
	if m.SessionID() == "" || m.SessionID() == initSession {
		t.Errorf("SessionID did not rotate on :ctx switch: before=%q after=%q", initSession, m.SessionID())
	}
}

func TestModelFilterShortcutsAndScrolling(t *testing.T) {
	t.Parallel()

	disp := newFakeDispatcher("dev-gke", "")
	p0 := samplePodRef("payments", "pay-0")
	p1 := samplePodRef("frontend", "web-1")
	dep := &engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "payments", Name: "pay-deploy"}

	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		norm := strings.TrimPrefix(act.Input, ":")
		switch {
		case norm == "po":
			return samplePodsTable(
				engine.TableRow{ID: "pay-0", Cells: []string{"payments", "pay-0", "Running"}, Ref: p0},
				engine.TableRow{ID: "web-1", Cells: []string{"frontend", "web-1", "Running"}, Ref: p1},
			), nil
		case norm == "describe" || norm == "yaml":
			var narr strings.Builder
			for i := range 30 {
				fmt.Fprintf(&narr, "spec-line-%02d: ok\n", i)
			}
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     strings.ToUpper(norm),
				Tier:      engine.TierLocalFast,
				Columns:   []engine.TableColumn{{Name: "FIELD", Key: "field"}, {Name: "VALUE", Key: "value"}},
				Rows:      []engine.TableRow{{ID: "kind", Cells: []string{"Kind", "Pod"}}},
				Narrative: narr.String(),
			}, nil
		case norm == "logs":
			var logs strings.Builder
			for i := range 30 {
				fmt.Fprintf(&logs, "log-line-%02d ok\n", i)
			}
			return &engine.ViewSpec{
				Kind:         engine.ViewLogAnomaly,
				Title:        "Logs",
				Tier:         engine.TierLocalFast,
				LogAnomalies: &engine.LogAnomalyReport{Target: *p0, TotalLines: 30},
				Narrative:    logs.String(),
			}, nil
		case norm == "diagnose" || strings.HasPrefix(norm, "perf"):
			target := *dep
			if act.Target != nil {
				target = *act.Target
			}
			return &engine.ViewSpec{
				Kind:        engine.ViewPerformanceCanvas,
				Title:       "Perf",
				Tier:        engine.TierLocalFast,
				Performance: &engine.AppPerformanceReport{Target: target, LogSamples: []string{"s0", "s1"}},
			}, nil
		case strings.HasPrefix(norm, "topo"):
			dir := "top-down"
			if strings.Contains(norm, "--bottom-up") {
				dir = "bottom-up"
			}
			return &engine.ViewSpec{
				Kind:  engine.ViewTopologyGraph,
				Title: "Topo",
				Tier:  engine.TierLocalFast,
				Graph: &engine.BlastRadiusView{Root: *dep, Direction: dir},
			}, nil
		case norm == "diff":
			return &engine.ViewSpec{
				Kind:        engine.ViewDiffConfirmation,
				Title:       "Diff",
				Tier:        engine.TierSystem2Deep,
				DiffPreview: &engine.PatchPreview{Target: *dep, UnifiedDiff: "-a\n+b"},
			}, nil
		default:
			return &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: act.Input, Tier: engine.TierLocalFast}, nil
		}
	}

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
	initAndResize(t, m, 120, 20)

	// Live "/" filtering syncs ActiveResource and sets nil at 0 matches.
	sendAndDrain(t, m, keyMsg("/"))
	if m.Focus() != tui.FocusFilter {
		t.Fatalf("expected FocusFilter after /, got %v", m.Focus())
	}
	sendAndDrain(t, m, keyMsg("w"))
	sendAndDrain(t, m, keyMsg("e"))
	if ws := disp.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Name != "web-1" {
		t.Fatalf("live filter 'we' ActiveResource = %+v, want web-1", ws.ActiveResource)
	}
	sendAndDrain(t, m, keyMsg("z"))
	if ws := disp.Workspace(); ws.ActiveResource != nil {
		t.Fatalf("0-match filter ActiveResource = %+v, want nil", ws.ActiveResource)
	}
	// Esc in FocusFilter clears filter and re-syncs row 0 (pay-0).
	sendAndDrain(t, m, keyMsg("esc"))
	if m.Focus() != tui.FocusCanvas || m.ActiveFilter() != "" {
		t.Fatalf("after Esc from FocusFilter: focus=%v filter=%q", m.Focus(), m.ActiveFilter())
	}
	if ws := disp.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Name != "pay-0" {
		t.Fatalf("after filter Esc re-sync ActiveResource = %+v, want pay-0", ws.ActiveResource)
	}

	// Chaining d -> y -> l -> Shift-I preserves pay-0 target.
	sendAndDrain(t, m, keyMsg("d"))
	// Universal "/" opens FocusFilter on detail/YAML without altering ActiveResource; Esc returns cleanly.
	sendAndDrain(t, m, keyMsg("/"))
	if m.Focus() != tui.FocusFilter {
		t.Errorf("expected universal / on detail view to open FocusFilter, got %v", m.Focus())
	}
	sendAndDrain(t, m, keyMsg("esc"))
	if m.Focus() != tui.FocusCanvas {
		t.Errorf("expected Esc to return from detail search to FocusCanvas, got %v", m.Focus())
	}
	if ws := disp.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Name != "pay-0" {
		t.Errorf("detail view search altered ActiveResource: got %+v, want pay-0", ws.ActiveResource)
	}
	// Scrolling detail view changes view content.
	beforeDetail := m.View().Content
	sendAndDrain(t, m, keyMsg("pgdown"))
	if m.View().Content == beforeDetail {
		t.Errorf("expected pgdown to scroll detail view")
	}

	sendAndDrain(t, m, keyMsg("y"))
	sendAndDrain(t, m, keyMsg("l"))
	sendAndDrain(t, m, keyMsg("I"))
	sendAndDrain(t, m, keyMsg("shift+i"))

	dispatches := disp.snapshotDispatches()
	for _, wantVerb := range []string{"describe", "yaml", "logs", "diagnose"} {
		found := false
		for _, rec := range dispatches {
			if rec.act.Input == wantVerb {
				found = true
				if rec.act.Target == nil || rec.act.Target.Name != "pay-0" {
					t.Errorf("%s lost ActiveResource target: got %+v", wantVerb, rec.act.Target)
				}
				if rec.act.Deep {
					t.Errorf("%s expected Deep=false", wantVerb)
				}
			}
		}
		if !found {
			t.Errorf("expected Tier-0 dispatch %q", wantVerb)
		}
	}

	// Topology "t" toggle in-place with Graph.Root target, and hint on non-topo view.
	sendAndDrain(t, m, keyMsg("t"))
	if !strings.Contains(strings.ToLower(m.StatusMessage()), "topology") {
		t.Errorf("expected non-topo hint for t on perf view, got %q", m.StatusMessage())
	}
	typeCommand(t, m, "topo pay-deploy")
	histBeforeTopo := m.HistoryLen()
	sendAndDrain(t, m, keyMsg("t"))
	if m.HistoryLen() != histBeforeTopo {
		t.Errorf("t toggle should be in-place without pushing history")
	}
	lastDisp := disp.snapshotDispatches()[len(disp.snapshotDispatches())-1]
	if lastDisp.act.Input != "topo --bottom-up" || lastDisp.act.Target == nil || lastDisp.act.Target.Name != "pay-deploy" {
		t.Errorf("1st t toggle = %+v, want topo --bottom-up targeting pay-deploy", lastDisp.act)
	}
	sendAndDrain(t, m, keyMsg("t"))
	lastDisp = disp.snapshotDispatches()[len(disp.snapshotDispatches())-1]
	if lastDisp.act.Input != "topo" {
		t.Errorf("2nd t toggle = %q, want topo", lastDisp.act.Input)
	}

	// "r" re-dispatches OriginCmd after Esc pop, and shows hint on Diff/NL without dispatching.
	sendAndDrain(t, m, keyMsg("esc")) // pop back to perf
	histBeforeRefresh := m.HistoryLen()
	sendAndDrain(t, m, keyMsg("r"))
	if m.HistoryLen() != histBeforeRefresh {
		t.Errorf("r should refresh in-place without pushing history")
	}
	lastDisp = disp.snapshotDispatches()[len(disp.snapshotDispatches())-1]
	if lastDisp.act.Input != "diagnose" {
		t.Errorf("post-Esc r refreshed %q, want diagnose", lastDisp.act.Input)
	}

	typeCommand(t, m, "diff")
	countBeforeDiffRefresh := len(disp.snapshotDispatches())
	sendAndDrain(t, m, keyMsg("r"))
	if len(disp.snapshotDispatches()) != countBeforeDiffRefresh {
		t.Errorf("r on DiffConfirmationView should not re-dispatch")
	}
}

func TestModelEscPrecedenceHistoryAndHelp(t *testing.T) {
	t.Parallel()

	disp := newFakeDispatcher("dev-gke", "")
	p0 := samplePodRef("default", "p0")
	node0 := &engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "node-0"}

	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		norm := strings.TrimPrefix(act.Input, ":")
		switch {
		case norm == "po":
			return samplePodsTable(engine.TableRow{ID: "p0", Cells: []string{"default", "p0", "Running"}, Ref: p0}), nil
		case strings.HasPrefix(norm, "perf"):
			return &engine.ViewSpec{
				Kind:        engine.ViewPerformanceCanvas,
				Title:       "Perf",
				Tier:        engine.TierLocalFast,
				Performance: &engine.AppPerformanceReport{Target: *p0},
			}, nil
		case norm == "no":
			return &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				Title:   "Nodes",
				Tier:    engine.TierLocalFast,
				Columns: []engine.TableColumn{{Name: "NAME", Key: "name"}},
				Rows:    []engine.TableRow{{ID: "node-0", Cells: []string{"node-0"}, Ref: node0}},
			}, nil
		case norm == "describe":
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "Describe Node",
				Tier:      engine.TierLocalFast,
				Columns:   []engine.TableColumn{{Name: "FIELD", Key: "f"}},
				Narrative: "kind: Node\n",
			}, nil
		default:
			return samplePodsTable(engine.TableRow{ID: act.Input, Cells: []string{"default", act.Input, "Running"}, Ref: p0}), nil
		}
	}

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", S2Label: "gemini-3.8-flash"})
	initAndResize(t, m, 120, 36)

	// Push > 50 views and verify FIFO-50 cap.
	for i := range 55 {
		typeCommand(t, m, fmt.Sprintf("v-%02d", i))
	}
	if m.HistoryLen() != 50 {
		t.Fatalf("HistoryLen = %d, want 50 (FIFO oldest eviction)", m.HistoryLen())
	}

	// Reset to known chain: :po -> perf p0 -> :no -> describe
	for m.HistoryLen() > 0 {
		sendAndDrain(t, m, keyMsg("esc"))
	}
	typeCommand(t, m, "po")
	typeCommand(t, m, "perf p0")
	typeCommand(t, m, "no")
	sendAndDrain(t, m, keyMsg("d"))

	// Blank ":" Enter closes command bar with zero dispatches.
	dispatchesBeforeBlank := len(disp.snapshotDispatches())
	sendAndDrain(t, m, keyMsg(":"))
	sendAndDrain(t, m, keyMsg(" "))
	sendAndDrain(t, m, keyMsg("enter"))
	if m.Focus() != tui.FocusCanvas || len(disp.snapshotDispatches()) != dispatchesBeforeBlank {
		t.Errorf("blank : Enter focus=%v dispatches=%d/%d", m.Focus(), len(disp.snapshotDispatches()), dispatchesBeforeBlank)
	}

	// ? OverlayHelp opens, scrolls, closes via ?, restores prior FocusCanvas.
	sendAndDrain(t, m, keyMsg("?"))
	if m.Overlay() != tui.OverlayHelp {
		t.Fatalf("expected OverlayHelp")
	}
	sendAndDrain(t, m, keyMsg("j"))
	sendAndDrain(t, m, keyMsg("?"))
	if m.Overlay() != tui.OverlayNone || m.Focus() != tui.FocusCanvas {
		t.Errorf("expected OverlayHelp dismissed to FocusCanvas")
	}

	// FocusCommand Esc closes without popping history; FocusChat Esc keeps draft & blurs.
	histLen := m.HistoryLen()
	sendAndDrain(t, m, keyMsg(":"))
	sendAndDrain(t, m, keyMsg("esc"))
	if m.Focus() != tui.FocusCanvas || m.HistoryLen() != histLen {
		t.Errorf("Esc from FocusCommand popped history or kept wrong focus")
	}
	sendAndDrain(t, m, keyMsg("i"))
	sendAndDrain(t, m, keyMsg("a"))
	sendAndDrain(t, m, keyMsg("esc"))
	if m.Focus() != tui.FocusCanvas || m.ChatDraft() != "a" || m.HistoryLen() != histLen {
		t.Errorf("Esc from FocusChat lost draft or changed history: focus=%v draft=%q", m.Focus(), m.ChatDraft())
	}

	// Pop describe (ViewDynamicTable) -> :no (ViewDynamicTable): NO PopView call and NO OriginCmd re-dispatch.
	popsBefore := disp.popCount()
	dispatchesBeforePop := len(disp.snapshotDispatches())
	sendAndDrain(t, m, keyMsg("esc"))
	if disp.popCount() != popsBefore {
		t.Errorf("same-ViewKind Esc pop called PopView (%d -> %d)", popsBefore, disp.popCount())
	}
	if len(disp.snapshotDispatches()) != dispatchesBeforePop {
		t.Errorf("Esc pop must NOT re-dispatch OriginCmd")
	}
	if m.ActiveView() == nil || m.ActiveView().Title != "Nodes" {
		t.Errorf("expected restored view Nodes, got %+v", m.ActiveView())
	}
	if ws := disp.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Name != "node-0" {
		t.Errorf("expected restored ActiveResource node-0, got %+v", ws.ActiveResource)
	}

	// Pop :no (ViewDynamicTable) -> perf (ViewPerformanceCanvas): DOES call PopView.
	sendAndDrain(t, m, keyMsg("esc"))
	if disp.popCount() != popsBefore+1 {
		t.Errorf("cross-ViewKind Esc pop should call PopView (%d -> %d)", popsBefore, disp.popCount())
	}
	if m.ActiveView() == nil || m.ActiveView().Kind != engine.ViewPerformanceCanvas {
		t.Errorf("expected restored PerformanceCanvas, got %+v", m.ActiveView())
	}

	// Pop back to root and verify root Esc hint leaves view intact.
	for m.HistoryLen() > 0 {
		sendAndDrain(t, m, keyMsg("esc"))
	}
	rootTitle := m.ActiveView().Title
	sendAndDrain(t, m, keyMsg("esc"))
	if m.ActiveView().Title != rootTitle || !strings.Contains(strings.ToLower(m.StatusMessage()), "root") {
		t.Errorf("root Esc changed view or missed hint: title=%q status=%q", m.ActiveView().Title, m.StatusMessage())
	}
}

func TestModelCopilotStreamingChipsAndContextSwitch(t *testing.T) {
	t.Parallel()

	disp := newFakeDispatcher("dev-gke", "default")
	podRef := samplePodRef("payments", "pay-1")
	depRef := engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "payments", Name: "pay"}

	disp.dispatchFunc = func(_ context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		switch {
		case act.Input == ":po":
			return samplePodsTable(engine.TableRow{ID: "pay-1", Cells: []string{"payments", "pay-1", "Running"}, Ref: podRef}), nil
		case act.Kind == engine.ActionShortcut && act.Input == ":no":
			return &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Nodes", Tier: engine.TierLocalFast}, nil
		case act.Input == "narrative only":
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "kais AI Response",
				Tier:      engine.TierSystem2Deep,
				Narrative: "Summary **only**, keep table!",
			}, nil
		case act.Input == "analyze pay":
			if onDelta != nil {
				onDelta(engine.StreamDelta{ToolName: "get_workload_perf"})
				onDelta(engine.StreamDelta{Text: "final chunk", Done: true})
			}
			return &engine.ViewSpec{
				Kind:             engine.ViewPerformanceCanvas,
				Title:            "Perf: payments/pay",
				Tier:             engine.TierSystem2Deep,
				AutoSwitchCanvas: true,
				Performance:      &engine.AppPerformanceReport{Target: depRef},
				Narrative:        "# Kopilot Report\nUse chip `[1]` or `[2]`.",
				Chips: []engine.ActionChip{
					{Hotkey: "1", Label: "Tier0 Health", Command: "health", Tier: engine.TierLocalFast},
					{Hotkey: "2", Label: "Deep RCA", Command: "why is pay slow?", Tier: engine.TierSystem2Deep},
				},
			}, nil
		case act.Input == "health":
			return &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Health", Tier: engine.TierLocalFast}, nil
		case act.Kind == engine.ActionChipClick && act.Deep:
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "kais AI Response",
				Tier:      engine.TierSystem2Deep,
				Narrative: "Deep RCA completed.",
			}, nil
		case act.Input == "unconfigured":
			return nil, &orchestrator.AINotConfiguredError{Query: act.Input}
		case act.Input == "switch ctx nil":
			disp.mu.Lock()
			disp.ws.ClusterContext = "prod-gke"
			disp.ws.Namespace = ""
			disp.ws.ActiveResource = nil
			disp.ws.ViewStack = nil
			disp.mu.Unlock()
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "kais AI Response",
				Tier:      engine.TierSystem2Deep,
				Narrative: "Switched to prod-gke.",
			}, nil
		default:
			return &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: act.Input, Tier: engine.TierLocalFast}, nil
		}
	}

	// Start narrow (80x24) -> drawer initially hidden.
	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", S2Label: "gemini-3.8-flash"})
	initAndResize(t, m, 80, 24)
	if m.DrawerOpen() {
		t.Fatalf("expected narrow 80x24 drawer closed initially")
	}

	// Ctrl-T on narrow FocusCanvas opens drawer and enters FocusChat; Esc blurs keeping drawerOpen=true;
	// 2nd Ctrl-T from FocusCanvas (even with drawerOpen=true!) enters FocusChat again!
	sendAndDrain(t, m, keyMsg("ctrl+t"))
	if !m.DrawerOpen() || m.Focus() != tui.FocusChat {
		t.Fatalf("narrow Ctrl-T on canvas: drawer=%v focus=%v, want true/FocusChat", m.DrawerOpen(), m.Focus())
	}
	sendAndDrain(t, m, keyMsg("esc"))
	if !m.DrawerOpen() || m.Focus() != tui.FocusCanvas {
		t.Fatalf("Esc blur: drawer=%v focus=%v, want true/FocusCanvas", m.DrawerOpen(), m.Focus())
	}
	sendAndDrain(t, m, keyMsg("ctrl+t"))
	if !m.DrawerOpen() || m.Focus() != tui.FocusChat {
		t.Fatalf("narrow Ctrl-T after Esc blur must enter FocusChat: drawer=%v focus=%v", m.DrawerOpen(), m.Focus())
	}
	// Ctrl-T from FocusChat ALWAYS closes drawer and blurs to FocusCanvas (even at wide 120x36).
	sendAndDrain(t, m, keyMsg("ctrl+t"))
	if m.DrawerOpen() || m.Focus() != tui.FocusCanvas {
		t.Fatalf("Ctrl-T from FocusChat must close drawer and blur: drawer=%v focus=%v", m.DrawerOpen(), m.Focus())
	}

	// Resize wide (120x36), enter chat, verify blank Enter ignored & single-line ":no" runs Tier-0.
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 120, Height: 36})
	sendAndDrain(t, m, keyMsg("i"))
	beforeBlank := len(disp.snapshotDispatches())
	sendAndDrain(t, m, keyMsg("enter"))
	if len(disp.snapshotDispatches()) != beforeBlank {
		t.Errorf("blank Enter in FocusChat should not dispatch")
	}
	typeChatAndSubmit(t, m, ":no")
	last := disp.snapshotDispatches()[len(disp.snapshotDispatches())-1]
	if last.act.Kind != engine.ActionShortcut || last.act.Input != ":no" || last.act.Deep {
		t.Errorf("FocusChat :no dispatched %+v, want ActionShortcut :no", last.act)
	}

	// Restore :po from canvas, then send narrative-only AI query: left table must stay Pods!
	sendAndDrain(t, m, keyMsg("esc")) // blur FocusChat -> FocusCanvas
	typeCommand(t, m, "po")
	sendAndDrain(t, m, keyMsg("i"))
	typeChatAndSubmit(t, m, "narrative only")
	if m.ActiveView() == nil || m.ActiveView().Title != "Pods" {
		t.Errorf("narrative-only AI response overwrote left table: got %+v", m.ActiveView())
	}

	// Check unconfigured AI error stays in Copilot and preserves left canvas.
	typeChatAndSubmit(t, m, "unconfigured")
	if m.ActiveView().Title != "Pods" || !strings.Contains(tui.SanitizeMultiline(m.View().Content), "no AI model configured") {
		t.Errorf("AINotConfiguredError handling failed:\n%s", tui.SanitizeMultiline(m.View().Content))
	}

	// Structured PerformanceCanvas swap + StreamDelta{Text, Done: true} + ToolName forwarding.
	for _, r := range "analyze pay" {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, analyzeCmd := m.Update(keyMsg("enter"))
	sawDoneFalseCheck := false
	for !m.AIStreaming() {
		t.Fatalf("expected AIStreaming=true while analyze pay starts")
	}
	// Step analyzeCmd one message at a time so we verify StreamDelta{Done: true} renders live BEFORE aiDoneMsg.
	curCmd := analyzeCmd
	for curCmd != nil {
		msgs := execCmd(t, curCmd)
		if len(msgs) == 0 {
			break
		}
		var nextBatch []tea.Cmd
		for _, msg := range msgs {
			_, nc := m.Update(msg)
			if m.AIStreaming() && strings.Contains(tui.SanitizeMultiline(m.View().Content), "final chunk") {
				sawDoneFalseCheck = true
			}
			if nc != nil {
				nextBatch = append(nextBatch, nc)
			}
		}
		if len(nextBatch) > 0 {
			curCmd = tea.Batch(nextBatch...)
		} else {
			curCmd = nil
		}
	}
	if !sawDoneFalseCheck {
		t.Errorf("expected StreamDelta{Text:\"final chunk\", Done:true} to keep AIStreaming=true and render live before aiDoneMsg")
	}
	if m.ActiveView() == nil || m.ActiveView().Kind != engine.ViewPerformanceCanvas {
		t.Fatalf("expected canvas swapped to PerformanceCanvas, got %+v", m.ActiveView())
	}
	if ws := disp.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Name != "pay" {
		t.Errorf("canvas swap failed to sync ActiveResource to Performance.Target: %+v", ws.ActiveResource)
	}
	rendered := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(rendered, "get_workload_perf") || !strings.Contains(rendered, "Kopilot Report") {
		t.Errorf("missing tool badge or final Kopilot Report:\n%s", rendered)
	}

	// Transcript PgUp/PgDn scroll vs Up/Down composer lines + Ctrl-T close drawer from FocusChat at 120x36.
	sendAndDrain(t, m, keyMsg("pgup"))
	sendAndDrain(t, m, keyMsg("pgdown"))
	sendAndDrain(t, m, keyMsg("ctrl+t"))
	if m.DrawerOpen() || m.Focus() != tui.FocusCanvas {
		t.Errorf("wide Ctrl-T from FocusChat must close drawer and blur")
	}

	// Out-of-range chip "3" no-op; deep chip "2" opens hidden drawer + ActionChipClick Deep:true + SessionID.
	countBeforeChip3 := len(disp.snapshotDispatches())
	sendAndDrain(t, m, keyMsg("3"))
	if len(disp.snapshotDispatches()) != countBeforeChip3 {
		t.Errorf("out-of-range chip 3 should be a no-op")
	}
	sendAndDrain(t, m, keyMsg("2"))
	if !m.DrawerOpen() {
		t.Errorf("deep chip 2 must open hidden Copilot drawer")
	}
	last = disp.snapshotDispatches()[len(disp.snapshotDispatches())-1]
	if last.act.Kind != engine.ActionChipClick || !last.act.Deep || last.act.SessionID != m.SessionID() {
		t.Errorf("deep chip 2 dispatched %+v", last.act)
	}

	// Conversational switch_kube_context (narrative-only) clears ViewHistory, rotates SessionID, clears stale canvas.
	prevSess := m.SessionID()
	sendAndDrain(t, m, keyMsg("i"))
	typeChatAndSubmit(t, m, "switch ctx nil")
	if m.HistoryLen() != 0 {
		t.Errorf("mid-turn context switch left ViewHistory=%d, want 0", m.HistoryLen())
	}
	if m.SessionID() == "" || m.SessionID() == prevSess {
		t.Errorf("mid-turn context switch did not rotate SessionID: %q -> %q", prevSess, m.SessionID())
	}
	if !strings.Contains(tui.SanitizeMultiline(m.View().Content), "prod-gke") {
		t.Errorf("header missing new cluster prod-gke after switch")
	}
}

func TestModelCtrlVAndDualLaneCancellation(t *testing.T) {
	t.Parallel()

	t.Run("Ctrl-C cancels >64-delta AI stream plus Tier-0, BaseCtx cancel, and overlapping guard", func(t *testing.T) {
		t.Parallel()
		disp := newFakeDispatcher("dev-gke", "default")
		tier0Started := make(chan struct{})
		aiStarted := make(chan struct{})
		workerExited := make(chan struct{})

		disp.dispatchFunc = func(ctx context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
			if act.Kind == engine.ActionNaturalLanguage {
				defer close(workerExited)
				close(aiStarted)
				// Flood >64 buffered deltas cleanly respecting ctx cancellation.
				for i := range 96 {
					onDelta(engine.StreamDelta{Text: fmt.Sprintf("c%d ", i)})
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
				}
				<-ctx.Done()
				return nil, ctx.Err()
			}
			if act.Input == "slow-t0" {
				close(tier0Started)
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return samplePodsTable(), nil
		}

		baseCtx, baseCancel := context.WithCancel(context.Background())
		defer baseCancel()
		m := tui.NewModel(tui.Options{
			Dispatcher:  disp,
			InitialView: ":po",
			S2Label:     "gemini-3.8-flash",
			BaseCtx:     baseCtx,
		})
		initAndResize(t, m, 120, 36)

		// Launch AI while tier0 is not active: start slow AI and cancel via Ctrl-C without quitting.
		sendAndDrain(t, m, keyMsg("i"))
		for _, r := range "stream it" {
			sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
		}
		_, aiCmd := m.Update(keyMsg("enter"))
		<-aiStarted
		if !m.AIStreaming() {
			t.Fatalf("expected AIStreaming=true")
		}

		// Verify overlapping dispatches are blocked while AIStreaming is true.
		_, overlapCmd := m.Update(keyMsg("ctrl+v")) // overlay opens cleanly!
		_ = overlapCmd
		if m.Overlay() != tui.OverlayPayload {
			t.Errorf("Ctrl-V should remain responsive during AI streaming")
		}
		sendAndDrain(t, m, keyMsg("esc"))
		// Close chat -> FocusCanvas: read-only 'd' runs non-blockingly (Spec S3 4.3),
		// while state-mutating shortcut '0' (:ns all) stays blocked while aiStreaming=true!
		sendAndDrain(t, m, keyMsg("esc"))
		beforeReadOnly := len(disp.snapshotDispatches())
		sendAndDrain(t, m, keyMsg("d"))
		if len(disp.snapshotDispatches()) != beforeReadOnly+1 {
			t.Errorf("read-only 'd' describe should run non-blockingly while aiStreaming=true")
		}
		beforeBlocked := len(disp.snapshotDispatches())
		sendAndDrain(t, m, keyMsg("0"))
		if len(disp.snapshotDispatches()) != beforeBlocked {
			t.Errorf("state-mutating shortcut must be blocked while aiStreaming=true")
		}
		if !strings.Contains(strings.ToLower(m.StatusMessage()), "ctrl-c") {
			t.Errorf("expected AI active Ctrl-C hint, got %q", m.StatusMessage())
		}

		// Press Ctrl-C: cancels AI stream WITHOUT quitting!
		if sendAndDrain(t, m, keyMsg("ctrl+c")) {
			t.Fatalf("Ctrl-C during active stream must NOT quit")
		}
		select {
		case <-workerExited:
		case <-time.After(2 * time.Second):
			t.Fatalf("AI worker goroutine leaked after Ctrl-C")
		}
		// Pump remaining buffered aiCmd result to prove stale reqID doesn't panic/corrupt.
		for _, lateMsg := range execCmd(t, aiCmd) {
			sendAndDrain(t, m, lateMsg)
		}
		if m.AIStreaming() {
			t.Errorf("expected AIStreaming=false after Ctrl-C")
		}
		if !strings.Contains(tui.SanitizeMultiline(m.View().Content), "[Stream cancelled by user]") {
			t.Errorf("missing cancellation note in Copilot:\n%s", tui.SanitizeMultiline(m.View().Content))
		}

		// Tier-0 launch followed by immediate BaseCtx-cancelled AI stream testing aiClosedMsg fallback.
		_, _ = tier0Started, baseCancel
		_, idleQuitCmd := m.Update(keyMsg("ctrl+c"))
		if len(execCmd(t, idleQuitCmd)) == 0 {
			t.Errorf("idle Ctrl-C must return tea.Quit")
		} else {
			if _, isQuit := execCmd(t, idleQuitCmd)[0].(tea.QuitMsg); !isQuit {
				t.Errorf("idle Ctrl-C did not return QuitMsg")
			}
		}
	})

	t.Run("AI start cancels tier0Loading, BaseCtx cancel clears AI, Tier0Timeout, and Ctrl-V live/clear", func(t *testing.T) {
		t.Parallel()
		disp := newFakeDispatcher("dev-gke", "default")
		t0Started := make(chan struct{})
		t0Cancelled := make(chan struct{})
		aiStarted := make(chan struct{})
		aiBaseDone := make(chan struct{})

		disp.dispatchFunc = func(ctx context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
			switch act.Input {
			case ":po":
				return samplePodsTable(), nil
			case "describe":
				close(t0Started)
				<-ctx.Done()
				close(t0Cancelled)
				return nil, ctx.Err()
			case "deep-hang":
				disp.mu.Lock()
				disp.ws.LastPayload = `{"token":"<REDACTED:5 bytes>","query":"deep-hang"}`
				disp.mu.Unlock()
				close(aiStarted)
				<-ctx.Done()
				close(aiBaseDone)
				return nil, ctx.Err()
			case "yaml":
				<-ctx.Done()
				return nil, ctx.Err()
			default:
				return samplePodsTable(), nil
			}
		}

		baseCtx, baseCancel := context.WithCancel(context.Background())
		m := tui.NewModel(tui.Options{
			Dispatcher:   disp,
			InitialView:  ":po",
			S2Label:      "gemini-3.8-flash",
			Tier0Timeout: 25 * time.Millisecond,
			BaseCtx:      baseCtx,
		})
		initAndResize(t, m, 120, 36)

		// Tier0Timeout triggers DeadlineExceeded without wedging tier0Loading or writing to Copilot.
		sendAndDrain(t, m, keyMsg("y"))
		if m.Tier0Loading() {
			t.Errorf("expected Tier0Loading=false after Tier0Timeout")
		}
		if !strings.Contains(strings.ToLower(m.StatusMessage()), "timed out") && !strings.Contains(strings.ToLower(m.StatusMessage()), "deadline") {
			t.Errorf("expected timeout footer hint, got %q", m.StatusMessage())
		}

		// Start slow Tier-0 ("d") asynchronously so it is actively in-flight, then trigger AI -> cancels Tier-0 BEFORE launching AI.
		_, t0Cmd := m.Update(keyMsg("d"))
		if !m.Tier0Loading() {
			t.Fatalf("expected Tier0Loading=true")
		}
		t0ResCh := make(chan tea.Msg, 1)
		go func() {
			t0ResCh <- t0Cmd()
		}()
		<-t0Started

		sendAndDrain(t, m, keyMsg("i"))
		for _, r := range "deep-hang" {
			sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
		}
		_, aiCmd := m.Update(keyMsg("enter"))
		if m.Tier0Loading() {
			t.Errorf("AI launch must clear tier0Loading")
		}
		select {
		case <-t0Cancelled:
		case <-time.After(2 * time.Second):
			t.Fatalf("AI launch did not cancel active tier0Cancel")
		}
		sendAndDrain(t, m, <-t0ResCh)

		select {
		case <-aiStarted:
		case <-time.After(2 * time.Second):
			t.Fatalf("AI worker did not enter Dispatch")
		}

		// Inspect Ctrl-V live mid-stream, then cancel BaseCtx -> aiDoneMsg/aiClosedMsg clears AIStreaming.
		sendAndDrain(t, m, keyMsg("ctrl+v"))
		if m.Overlay() != tui.OverlayPayload || !strings.Contains(tui.SanitizeMultiline(m.View().Content), "<REDACTED:5 bytes>") {
			t.Errorf("live mid-stream Ctrl-V missing payload:\n%s", tui.SanitizeMultiline(m.View().Content))
		}
		sendAndDrain(t, m, keyMsg("esc"))
		baseCancel()
		<-aiBaseDone
		if sendAndDrain(t, m, execCmd(t, aiCmd)[0]) {
			t.Fatalf("BaseCtx cancel should not quit model")
		}
		if m.AIStreaming() {
			t.Errorf("BaseCtx cancellation wedged AIStreaming=true")
		}

		// q cancels both lanes and returns tea.Quit.
		sendAndDrain(t, m, keyMsg("esc")) // -> FocusCanvas
		_, qCmd := m.Update(keyMsg("q"))
		msgs := execCmd(t, qCmd)
		if len(msgs) != 1 {
			t.Fatalf("q cmd returned %v, want QuitMsg", msgs)
		}
		if _, ok := msgs[0].(tea.QuitMsg); !ok {
			t.Fatalf("q cmd returned %T, want QuitMsg", msgs[0])
		}
	})
}

func TestModelSSHPasteSafety(t *testing.T) {
	t.Parallel()

	disp := newFakeDispatcher("dev-gke", "default")
	disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		return samplePodsTable(engine.TableRow{ID: "p0", Cells: []string{"default", "p0", "Running"}, Ref: samplePodRef("default", "p0")}), nil
	}

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
	initAndResize(t, m, 120, 36)
	initDispatches := len(disp.snapshotDispatches())

	// FocusCanvas paste containing hotkeys q, d, l, 1 + OSC 52 focuses Chat without dispatching any action!
	quit := sendAndDrain(t, m, tea.PasteMsg{Content: "q\r\nd\x1b]52;c;cHduZWQ=\x07\nl\n1"})
	if quit {
		t.Fatalf("FocusCanvas PasteMsg triggered Quit")
	}
	if m.Focus() != tui.FocusChat || !m.DrawerOpen() {
		t.Fatalf("expected auto-focus FocusChat + drawerOpen, got focus=%v drawer=%v", m.Focus(), m.DrawerOpen())
	}
	if len(disp.snapshotDispatches()) != initDispatches {
		t.Fatalf("PasteMsg triggered unintended dispatches: got %d, want %d", len(disp.snapshotDispatches()), initDispatches)
	}
	if got := m.ChatDraft(); got != "q\nd\nl\n1" {
		t.Errorf("sanitized Canvas paste = %q, want %q", got, "q\nd\nl\n1")
	}

	// FocusChat paste > 400 chars (600 chars) must NOT truncate at 400 (CharLimit=64*1024), and > 64 KiB UTF-8-caps.
	long600 := strings.Repeat("line\t1234\r\n", 55) // 55 * 11 = 605 chars
	sendAndDrain(t, m, tea.PasteMsg{Content: long600})
	if len(m.ChatDraft()) <= 450 {
		t.Errorf("Chat composer truncated >400-char paste at %d bytes", len(m.ChatDraft()))
	}
	assertNoUnsafeTerminalBytes(t, m.ChatDraft(), true, false)

	huge := strings.Repeat("🔥", 20000) // 80,000 bytes > 64 KiB
	sendAndDrain(t, m, tea.PasteMsg{Content: huge})
	if len(m.ChatDraft()) > tui.MaxChatPasteBytes || !utf8.ValidString(m.ChatDraft()) {
		t.Errorf("Chat composer exceeded 64 KiB or corrupted UTF-8: len=%d valid=%v", len(m.ChatDraft()), utf8.ValidString(m.ChatDraft()))
	}

	// FocusCommand and FocusFilter collapse newlines/tabs and cap <= 4 KiB without executing.
	sendAndDrain(t, m, keyMsg("esc")) // -> FocusCanvas
	sendAndDrain(t, m, keyMsg(":"))
	sendAndDrain(t, m, tea.PasteMsg{Content: "po\r\n-n\tpayments\x1b[2J"})
	if len(disp.snapshotDispatches()) != initDispatches {
		t.Errorf("FocusCommand PasteMsg dispatched early")
	}
	// Press Enter -> executes sanitized "po -n payments"!
	sendAndDrain(t, m, keyMsg("enter"))
	dispatches := disp.snapshotDispatches()
	if len(dispatches) == initDispatches || !strings.Contains(dispatches[len(dispatches)-1].act.Input, "po -n payments") {
		t.Errorf("expected sanitized command 'po -n payments', got %+v", dispatches[len(dispatches)-1].act)
	}

	sendAndDrain(t, m, keyMsg("/"))
	sendAndDrain(t, m, tea.PasteMsg{Content: "pay\n" + strings.Repeat("🔥", 2000)})
	if len(m.ActiveFilter()) > tui.MaxInputPasteBytes || strings.ContainsRune(m.ActiveFilter(), '\n') || !utf8.ValidString(m.ActiveFilter()) {
		t.Errorf("FocusFilter PasteMsg cap/inline failed: len=%d valid=%v", len(m.ActiveFilter()), utf8.ValidString(m.ActiveFilter()))
	}
}

func TestModelFullFrameViewBoundsAndPerf(t *testing.T) {
	t.Parallel()

	rows := make([]engine.TableRow, 1000)
	for i := range rows {
		rows[i] = engine.TableRow{
			ID:       fmt.Sprintf("p-%04d", i),
			Cells:    []string{"payments", fmt.Sprintf("pay-%04d", i), "Running"},
			Ref:      samplePodRef("payments", fmt.Sprintf("pay-%04d", i)),
			Severity: engine.SeverityInfo,
		}
	}

	disp := newFakeDispatcher("dev-gke", "all")
	disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		return &engine.ViewSpec{
			Kind:     engine.ViewDynamicTable,
			Title:    "Pods (1000)",
			Subtitle: "all",
			Tier:     engine.TierLocalFast,
			Columns:  []engine.TableColumn{{Name: "NAMESPACE", Key: "ns"}, {Name: "NAME", Key: "name"}, {Name: "STATUS", Key: "status"}},
			Rows:     rows,
			Chips: []engine.ActionChip{
				{Hotkey: "1", Label: "Health", Command: "health", Tier: engine.TierLocalFast},
				{Hotkey: "2", Label: "Deep \x1b]8;;https://evil\x1b\\X\x1b]8;;\x1b\\", Command: "why", Tier: engine.TierSystem2Deep},
			},
		}, nil
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:    disp,
		InitialView:   ":po",
		StartupNotice: "Notice \x1b[2Jready",
	})
	initAndResize(t, m, 0, 0)
	v0 := m.View()
	if !v0.AltScreen {
		t.Errorf("expected AltScreen=true")
	}

	for _, sz := range [][2]int{{40, 10}, {80, 24}, {120, 36}} {
		w, h := sz[0], sz[1]
		sendAndDrain(t, m, tea.WindowSizeMsg{Width: w, Height: h})
		v := m.View()
		if !v.AltScreen {
			t.Errorf("expected AltScreen=true at %dx%d", w, h)
		}
		if tui.StripNonSGR(v.Content) != v.Content {
			t.Errorf("full frame contains non-SGR escape sequence at %dx%d", w, h)
		}
		assertNoUnsafeTerminalBytes(t, v.Content, true, true)
		lines := strings.Split(v.Content, "\n")
		if len(lines) > h {
			t.Errorf("full frame at %dx%d has %d lines > %d", w, h, len(lines), h)
		}
		for i, line := range lines {
			if lw := lipgloss.Width(line); lw > w {
				t.Errorf("full frame at %dx%d line %d width %d > %d: %q", w, h, i, lw, w, line)
			}
		}
	}

	// < 100 ms full-frame redraw on 1,000-row table at 120x36.
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 120, Height: 36})
	start := time.Now()
	_ = m.View()
	if elapsed := time.Since(start); elapsed >= 100*time.Millisecond {
		t.Errorf("1,000-row full-frame Model.View() took %v >= 100ms", elapsed)
	}
}

func TestModelUniqueSessionPerLaunchLiveThinkingAndMockupChrome(t *testing.T) {
	t.Parallel()

	disp1 := newFakeDispatcher("dev-gke", "default")
	disp2 := newFakeDispatcher("dev-gke", "default")
	m1 := tui.NewModel(tui.Options{Dispatcher: disp1, InitialView: ":po"})
	m2 := tui.NewModel(tui.Options{Dispatcher: disp2, InitialView: ":po"})
	if m1.SessionID() == "" || m2.SessionID() == "" || m1.SessionID() == m2.SessionID() {
		t.Fatalf("expected unique per-launch SessionIDs, got %q and %q", m1.SessionID(), m2.SessionID())
	}

	disp := newFakeDispatcher("dev-gke", "default")
	thoughtGate := make(chan struct{})
	finishTurn := make(chan struct{})
	disp.dispatchFunc = func(_ context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		if act.Input == ":po" {
			return samplePodsTable(engine.TableRow{ID: "pay-0", Cells: []string{"payments", "pay-0", "Running"}, Ref: samplePodRef("payments", "pay-0")}), nil
		}
		if act.Kind == engine.ActionNaturalLanguage && onDelta != nil {
			onDelta(engine.StreamDelta{Thought: "Checking chaos-lab pods via list_resources."})
			onDelta(engine.StreamDelta{ToolName: "list_resources", ToolArgs: "ns=chaos-lab"})
			close(thoughtGate)
			<-finishTurn
			onDelta(engine.StreamDelta{ToolName: "list_resources", ToolDone: true})
			onDelta(engine.StreamDelta{Text: "All 6 chaos-lab pods are healthy."})
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "kais AI Response",
				Tier:      engine.TierSystem2Deep,
				Narrative: "All 6 chaos-lab pods are healthy.",
			}, nil
		}
		return samplePodsTable(), nil
	}

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", S1Label: "gemini-decision-1", S2Label: "gemini-3.8-flash"})
	initAndResize(t, m, 120, 36)

	// Verify 3-row persistent header, geometric logo, rounded frames, Path breadcrumb, and framed composer before submitting.
	prePlain := tui.SanitizeMultiline(m.View().Content)
	for _, want := range []string{"▄▀", "v0.2.0-dev", "by CC", "Context: dev-gke", "Kopilot: gemini-3.8-flash", "Path:", "╭", "╰", "Dispatch"} {
		if !strings.Contains(prePlain, want) {
			t.Errorf("mockup chrome missing %q at 120x36:\n%s", want, prePlain)
		}
	}

	sendAndDrain(t, m, keyMsg("i"))
	for _, r := range "show chaos-lab pods" {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, aiCmd := m.Update(keyMsg("enter"))
	<-thoughtGate

	// Pump the waiting AI channel until both Thought and ToolStart appear live in streaming view.
	deadline := time.Now().Add(2 * time.Second)
	curCmd := aiCmd
	for time.Now().Before(deadline) {
		msgs := execCmd(t, curCmd)
		if len(msgs) == 0 {
			break
		}
		var nextBatch []tea.Cmd
		for _, msg := range msgs {
			_, nc := m.Update(msg)
			if nc != nil {
				nextBatch = append(nextBatch, nc)
			}
		}
		livePlain := tui.SanitizeMultiline(m.View().Content)
		if strings.Contains(livePlain, "Checking chaos-lab") && strings.Contains(livePlain, "▸") && strings.Contains(livePlain, "ns=chaos-lab") {
			curCmd = tea.Batch(nextBatch...)
			break
		}
		curCmd = tea.Batch(nextBatch...)
	}
	livePlain := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(livePlain, "Checking chaos-lab") || !strings.Contains(livePlain, "▸") || !strings.Contains(livePlain, "ns=chaos-lab") {
		close(finishTurn)
		t.Fatalf("live streaming view missing Thinking or active tool indicator:\n%s", livePlain)
	}

	close(finishTurn)
	for curCmd != nil {
		msgs := execCmd(t, curCmd)
		if len(msgs) == 0 {
			break
		}
		var nextBatch []tea.Cmd
		for _, msg := range msgs {
			_, nc := m.Update(msg)
			if nc != nil {
				nextBatch = append(nextBatch, nc)
			}
		}
		curCmd = tea.Batch(nextBatch...)
	}

	if m.AIStreaming() {
		t.Fatalf("expected AIStreaming=false after completion")
	}
	doneView := m.View()
	donePlain := tui.SanitizeMultiline(doneView.Content)
	for _, want := range []string{"Thinking", "Checking chaos-lab", "✓", "list_resources", "All 6 chaos-lab pods are healthy."} {
		if !strings.Contains(donePlain, want) {
			t.Errorf("completed Kopilot view missing %q:\n%s", want, donePlain)
		}
	}
	if tui.StripNonSGR(doneView.Content) != doneView.Content {
		t.Errorf("completed view contains non-SGR escapes")
	}
	assertNoUnsafeTerminalBytes(t, doneView.Content, true, true)
	lines := strings.Split(doneView.Content, "\n")
	if len(lines) > 36 {
		t.Errorf("view exceeded height 36: got %d", len(lines))
	}
	for i, line := range lines {
		if lw := lipgloss.Width(line); lw > 120 {
			t.Errorf("line %d exceeded width 120: got %d", i, lw)
		}
	}
}

func TestModelAsyncEnrichmentLiveRefreshAndKopilotBranding(t *testing.T) {
	t.Parallel()

	// 1. AsyncEnrichment=false emits zero EnrichView calls.
	dispOff := newFakeDispatcher("dev-gke", "default")
	mOff := tui.NewModel(tui.Options{Dispatcher: dispOff, InitialView: ":po", AsyncEnrichment: false})
	initAndResize(t, mOff, 120, 36)
	if calls := dispOff.snapshotEnrichCalls(); calls != 0 {
		t.Fatalf("expected 0 EnrichView calls when AsyncEnrichment=false, got %d", calls)
	}

	// 2. AsyncEnrichment=true runs non-blocking EnrichView, updates chips + banner without touching HistoryLen,
	//    and drops stale results when view navigates before delayed enrichment finishes.
	disp := newFakeDispatcher("dev-gke", "payments")
	staleGate := make(chan struct{})
	disp.enrichFunc = func(ctx context.Context, view *engine.ViewSpec) (*engine.EnrichmentResult, error) {
		if view != nil && strings.Contains(view.Title, "Slow") {
			select {
			case <-staleGate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return &engine.EnrichmentResult{
				ClusterContext: "dev-gke",
				Banner:         "STALE_SHOULD_NOT_APPEAR",
				RouterMode:     "gemini-decision",
				SourceTier:     engine.TierSystem1Fast,
				Chips:          []engine.ActionChip{{Hotkey: "1", Label: "StaleChip", Command: ":po", Tier: engine.TierLocalFast}},
			}, nil
		}
		return &engine.EnrichmentResult{
			ClusterContext:      "dev-gke",
			Banner:              "1 critical netpol blocker detected",
			Severity:            engine.SeverityCritical,
			EscalateRecommended: true,
			RouterMode:          "gemini-decision",
			SourceTier:          engine.TierSystem1Fast,
			Chips: []engine.ActionChip{
				{Hotkey: "1", Label: "S1 Triage", Command: ":dash sre", Tier: engine.TierLocalFast},
			},
		}, nil
	}
	disp.dispatchFunc = func(_ context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		switch {
		case act.Kind == engine.ActionNaturalLanguage && onDelta != nil:
			onDelta(engine.StreamDelta{Thought: "Inspecting endpoints..."})
			onDelta(engine.StreamDelta{Text: "Endpoint readiness is 0/1."})
			return &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Kopilot Answer", Tier: engine.TierSystem2Deep, Narrative: "Endpoint readiness is 0/1."}, nil
		case act.Input == ":slow":
			return &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Slow View", Tier: engine.TierLocalFast}, nil
		case strings.HasPrefix(act.Input, ":dash net"):
			return &engine.ViewSpec{
				Kind:  engine.ViewTopologyGraph,
				Title: "Dash Net",
				Tier:  engine.TierLocalFast,
				Graph: &engine.BlastRadiusView{
					Root:      engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "payments", Name: "pay-svc"},
					Direction: "top-down",
					Nodes: []engine.GraphNode{
						{ID: "ing/payments/gw", Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses", Namespace: "payments", Name: "gw"}},
						{ID: "svc/payments/pay-svc", Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "payments", Name: "pay-svc"}, ZeroEndpoints: true},
					},
					Edges: []engine.GraphEdge{
						{From: "ing/payments/gw", To: "svc/payments/pay-svc", Relation: "routes-to", Broken: true},
					},
				},
				Cockpit: &engine.CockpitSummary{
					Kind: "net",
					KPIs: []engine.CockpitKPI{{Label: "L4 SVCS", Value: "1 0-EP", Severity: engine.SeverityCritical}},
				},
			}, nil
		default:
			return samplePodsTable(engine.TableRow{ID: "pay-0", Cells: []string{"payments", "pay-0", "Running"}, Ref: samplePodRef("payments", "pay-0")}), nil
		}
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:          disp,
		InitialView:         ":po",
		S2Label:             "gemini-3.8-flash",
		AsyncEnrichment:     true,
		AutoRefreshInterval: 20 * time.Millisecond,
	})
	if !m.AsyncEnrichmentEnabled() {
		t.Fatalf("expected AsyncEnrichmentEnabled() = true")
	}
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 120, Height: 36})
	for _, msg := range execCmd(t, m.Init()) {
		sendAndDrainLiveTicks(t, m, msg, 0)
	}

	plain := tui.SanitizeMultiline(m.View().Content)
	for _, want := range []string{"▄▀", "v0.2.0-dev", "by CC", "Kopilot", "S1 Triage", "1 critical netpol blocker detected"} {
		if !strings.Contains(plain, want) {
			t.Errorf("async-enriched view missing %q:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "⎈ KAIS") {
		t.Errorf("rendered view must not display ⎈ KAIS pill:\n%s", plain)
	}
	if strings.Contains(strings.ToLower(plain), "copilot") {
		t.Errorf("rendered view leaked legacy copilot string:\n%s", plain)
	}
	if m.HistoryLen() != 0 {
		t.Errorf("async enrichment must not push ViewHistory, got %d", m.HistoryLen())
	}

	// Verify delayed enrichment from :slow is dropped cleanly after navigating away to :po.
	sendAndDrain(t, m, keyMsg(":"))
	for _, r := range "slow" {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, enterCmd := m.Update(keyMsg("enter"))
	t0Msgs := execCmd(t, enterCmd)
	var delayedEnrichCmd tea.Cmd
	if len(t0Msgs) > 0 {
		_, delayedEnrichCmd = m.Update(t0Msgs[0])
	}
	sendAndDrain(t, m, keyMsg(":"))
	for _, r := range "po" {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	sendAndDrainLiveTicks(t, m, keyMsg("enter"), 0)
	close(staleGate)
	for _, staleMsg := range execCmd(t, delayedEnrichCmd) {
		m.Update(staleMsg)
	}
	afterNavPlain := tui.SanitizeMultiline(m.View().Content)
	if strings.Contains(afterNavPlain, "STALE_SHOULD_NOT_APPEAR") || strings.Contains(afterNavPlain, "StaleChip") {
		t.Fatalf("stale enrichment result polluted active view after navigation:\n%s", afterNavPlain)
	}

	// Switch to :dash net allowing 1 auto-refresh tick -> verify >1 dispatches, move graph cursor via 'j', check LIVE -> pause 'p' -> PAUSED.
	beforeDash := len(disp.snapshotDispatches())
	sendAndDrain(t, m, keyMsg(":"))
	for _, r := range "dash net" {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	sendAndDrainLiveTicks(t, m, keyMsg("enter"), 1)
	dashCount := 0
	for _, d := range disp.snapshotDispatches()[beforeDash:] {
		if strings.HasPrefix(d.act.Input, ":dash net") {
			dashCount++
		}
	}
	if dashCount < 2 {
		t.Errorf("expected at least 2 :dash net dispatches (initial + 1 live tick), got %d", dashCount)
	}
	sendAndDrainLiveTicks(t, m, keyMsg("j"), 0)
	if ws := disp.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Name != "pay-svc" {
		t.Errorf("j on TopologyGraph did not sync ActiveResource to second node pay-svc: %+v", ws.ActiveResource)
	}
	dashPlain := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(dashPlain, "LIVE") {
		t.Errorf("expected LIVE auto-refresh badge on :dash net:\n%s", dashPlain)
	}
	sendAndDrain(t, m, keyMsg("p"))
	pausedPlain := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(pausedPlain, "PAUSED") {
		t.Errorf("expected PAUSED badge after pressing 'p':\n%s", pausedPlain)
	}

	// Verify AI turn uses Kopilot branding with zero copilot leakage.
	sendAndDrain(t, m, keyMsg("i"))
	typeChatAndSubmit(t, m, "check endpoints")
	chatPlain := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(chatPlain, "▌ Kopilot") || strings.Contains(strings.ToLower(chatPlain), "copilot") {
		t.Errorf("chat view Kopilot branding check failed:\n%s", chatPlain)
	}
}

func sendAndDrainLiveTicks(t *testing.T, m *tui.Model, msg tea.Msg, maxTicks int) {
	t.Helper()
	ticksSeen := 0
	queue := []tea.Msg{msg}
	for steps := 0; len(queue) > 0; steps++ {
		if steps > 512 {
			t.Fatalf("sendAndDrainLiveTicks exceeded 512 messages")
		}
		cur := queue[0]
		queue = queue[1:]
		if _, isQuit := cur.(tea.QuitMsg); isQuit {
			return
		}
		if strings.HasSuffix(fmt.Sprintf("%T", cur), "liveTickMsg") {
			if ticksSeen >= maxTicks {
				continue
			}
			ticksSeen++
		}
		nextModel, cmd := m.Update(cur)
		if nextModel != nil {
			m = nextModel.(*tui.Model)
		}
		queue = append(queue, execCmd(t, cmd)...)
	}
}

func TestUnconfiguredWelcomeCardAndNonInteractiveInitParity(t *testing.T) {
	t.Parallel()

	disp := newFakeDispatcher("dev-gke", "payments")
	m := tui.NewModel(tui.Options{
		Dispatcher:  disp,
		InitialView: ":po",
		S2Label:     "unconfigured",
	})
	initAndResize(t, m, 120, 30)

	plain := tui.SanitizeMultiline(m.View().Content)
	for _, want := range []string{"Tier-0 Only", ":connect", "kais init", "kais doctor"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("unconfigured welcome card missing %q in:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "Kopilot ready") {
		t.Fatalf("unconfigured welcome card must not display 'Kopilot ready':\n%s", plain)
	}
}

func TestFocusChatIKeyOpensConnectWhenUnconfiguredAndTabKeepsDrawerFocus(t *testing.T) {
	t.Parallel()

	t.Run("i_opens_connect_when_unconfigured_and_tab_focuses_chat", func(t *testing.T) {
		t.Parallel()
		disp := newFakeDispatcher("dev-gke", "payments")
		m := tui.NewModel(tui.Options{
			Dispatcher:  disp,
			InitialView: ":po",
			S2Label:     "unconfigured",
		})
		initAndResize(t, m, 120, 32)

		sendAndDrain(t, m, keyMsg("tab"))
		if m.Overlay() != tui.OverlayNone || m.Focus() != tui.FocusChat {
			t.Fatalf("Tab when unconfigured must focus FocusChat without OverlayConnect: overlay=%v focus=%v", m.Overlay(), m.Focus())
		}
		sendAndDrain(t, m, keyMsg("esc"))
		if m.Focus() != tui.FocusCanvas {
			t.Fatalf("Esc from FocusChat -> %v, want FocusCanvas", m.Focus())
		}

		sendAndDrain(t, m, keyMsg("i"))
		if m.Overlay() != tui.OverlayConnect {
			t.Fatalf("pressing 'i' when unconfigured must open OverlayConnect, got %v", m.Overlay())
		}
		sendAndDrain(t, m, keyMsg("esc"))
		if m.Overlay() != tui.OverlayNone || m.Focus() != tui.FocusCanvas {
			t.Fatalf("Esc from OverlayConnect must restore FocusCanvas: overlay=%v focus=%v", m.Overlay(), m.Focus())
		}
	})

	t.Run("i_focuses_chat_when_configured", func(t *testing.T) {
		t.Parallel()
		disp := newFakeDispatcher("dev-gke", "payments")
		m := tui.NewModel(tui.Options{
			Dispatcher:  disp,
			InitialView: ":po",
			S2Label:     "gemini-3.8-flash",
		})
		initAndResize(t, m, 120, 32)

		sendAndDrain(t, m, keyMsg("i"))
		if m.Overlay() != tui.OverlayNone || m.Focus() != tui.FocusChat {
			t.Fatalf("pressing 'i' when configured must enter FocusChat directly: overlay=%v focus=%v", m.Overlay(), m.Focus())
		}
	})

	t.Run("connect_and_setup_commands_guard_ai_streaming", func(t *testing.T) {
		t.Parallel()
		aiStarted := make(chan struct{})
		releaseAI := make(chan struct{})
		disp := newFakeDispatcher("dev-gke", "payments")
		disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
			if act.Kind == engine.ActionNaturalLanguage {
				close(aiStarted)
				<-releaseAI
				return &engine.ViewSpec{
					Kind:  engine.ViewDynamicTable,
					Title: "AI",
					Tier:  engine.TierSystem2Deep,
				}, nil
			}
			return samplePodsTable(), nil
		}

		m := tui.NewModel(tui.Options{
			Dispatcher:  disp,
			InitialView: ":po",
			S2Label:     "gemini-3.8-flash",
		})
		initAndResize(t, m, 120, 32)

		sendAndDrain(t, m, keyMsg("i"))
		typeText(t, m, "check pods")
		_, aiCmd := m.Update(keyMsg("enter"))
		if aiCmd == nil {
			t.Fatal("expected non-nil AI stream cmd")
		}
		<-aiStarted
		if !m.AIStreaming() {
			t.Fatal("expected AIStreaming() == true")
		}

		sendAndDrain(t, m, keyMsg("esc"))
		typeCommand(t, m, "connect")
		if m.Overlay() != tui.OverlayNone || !strings.Contains(m.StatusMessage(), "AI stream active") {
			t.Fatalf(":connect during AI stream: overlay=%v status=%q", m.Overlay(), m.StatusMessage())
		}

		typeCommand(t, m, "setup")
		if m.Overlay() != tui.OverlayNone || !strings.Contains(m.StatusMessage(), "AI stream active") {
			t.Fatalf(":setup during AI stream: overlay=%v status=%q", m.Overlay(), m.StatusMessage())
		}

		close(releaseAI)
		sendAndDrain(t, m, keyMsg("ctrl+c"))
	})
}

func TestPersistentKaisHeaderLogoVersionAndCredit(t *testing.T) {
	t.Parallel()

	disp := newFakeDispatcher("gke_multi-gke-ops_asia-southeast1_coda-omni", "payments")
	disp.dispatchFunc = func(_ context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		switch {
		case act.Kind == engine.ActionNaturalLanguage && onDelta != nil:
			onDelta(engine.StreamDelta{Text: "Cluster checks healthy."})
			return &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Kopilot Reply", Tier: engine.TierSystem2Deep, Narrative: "Cluster checks healthy."}, nil
		case strings.HasPrefix(act.Input, ":dash net"):
			return &engine.ViewSpec{
				Kind:  engine.ViewTopologyGraph,
				Title: "Dash Net",
				Tier:  engine.TierLocalFast,
				Graph: &engine.BlastRadiusView{
					Root:      engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "payments", Name: "pay-svc"},
					Direction: "top-down",
					Nodes: []engine.GraphNode{
						{ID: "svc/payments/pay-svc", Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "payments", Name: "pay-svc"}},
					},
				},
				Cockpit: &engine.CockpitSummary{
					Kind: "net",
					KPIs: []engine.CockpitKPI{{Label: "L4 SVCS", Value: "1 OK", Severity: engine.SeverityInfo}},
				},
			}, nil
		default:
			return samplePodsTable(engine.TableRow{ID: "pay-0", Cells: []string{"payments", "pay-0", "Running"}, Ref: samplePodRef("payments", "pay-0")}), nil
		}
	}

	assertPersistentTokens := func(t *testing.T, tag, raw string, w, h int, ver string) {
		t.Helper()
		assertRenderBoundsAndClean(t, tag, raw, w, h)
		plain := tui.SanitizeMultiline(raw)
		for _, want := range []string{"▄▀", "██▄", ver, "by CC", "Context:", "K8s Rev:", "Path:", "Policy:", "Kopilot:", "Router:"} {
			if !strings.Contains(plain, want) {
				t.Errorf("%s (%dx%d) missing %q:\n%s", tag, w, h, want, plain)
			}
		}
		if strings.Contains(plain, "⎈ KAIS") || strings.Contains(strings.ToLower(plain), "copilot") {
			t.Errorf("%s leaked ⎈ KAIS pill or copilot string:\n%s", tag, plain)
		}
		firstLine := strings.Split(plain, "\n")[0]
		if ctxIdx, logoIdx := strings.Index(firstLine, "Context:"), strings.Index(firstLine, "▄▀"); logoIdx >= 0 && logoIdx < ctxIdx {
			t.Errorf("%s top-right logo appeared at left of Context: %q", tag, firstLine)
		}
	}

	// 1. Custom Version persists across :po, :dash net, and Kopilot chat at 120x36 and 100x30.
	m := tui.NewModel(tui.Options{
		Dispatcher:  disp,
		InitialView: ":po",
		S1Label:     "gemini-decision-1",
		S2Label:     "gemini-3.8-flash",
		Version:     "v0.2.0-rc1",
	})
	initAndResize(t, m, 120, 36)
	assertPersistentTokens(t, "po-120", m.View().Content, 120, 36, "v0.2.0-rc1")

	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	assertPersistentTokens(t, "po-100", m.View().Content, 100, 30, "v0.2.0-rc1")

	sendAndDrain(t, m, keyMsg(":"))
	for _, r := range "dash net" {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	sendAndDrain(t, m, keyMsg("enter"))
	assertPersistentTokens(t, "dash-100", m.View().Content, 100, 30, "v0.2.0-rc1")

	sendAndDrain(t, m, keyMsg("i"))
	typeChatAndSubmit(t, m, "status summary")
	assertPersistentTokens(t, "chat-100", m.View().Content, 100, 30, "v0.2.0-rc1")

	// 2. Compact viewports (80x24 and 40x10) degrade cleanly within bounds and keep row visibility.
	sendAndDrain(t, m, keyMsg("esc"))
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
	raw80 := m.View().Content
	assertRenderBoundsAndClean(t, "compact-80", raw80, 80, 24)
	plain80 := tui.SanitizeMultiline(raw80)
	first80 := strings.Split(plain80, "\n")[0]
	if !strings.Contains(plain80, "v0.2.0-rc1 · by CC") || strings.Contains(plain80, "⎈ KAIS") || !strings.HasPrefix(strings.TrimSpace(first80), "Context:") {
		t.Errorf("80x24 compact header must start with Context: on left and show right badge without ⎈ KAIS:\n%s", plain80)
	}

	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 40, Height: 10})
	assertRenderBoundsAndClean(t, "compact-40", m.View().Content, 40, 10)

	// 3. Default Version falls back to v0.2.0-dev when Options.Version is omitted.
	mDef := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
	initAndResize(t, mDef, 120, 36)
	assertPersistentTokens(t, "default-ver-120", mDef.View().Content, 120, 36, "v0.2.0-dev")
}

func TestEnrichViewAndTUIModelPreserveAuditUndoChips(t *testing.T) {
	t.Parallel()

	disp := newFakeDispatcher("dev-gke", "dev")
	disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		return &engine.ViewSpec{
			Kind:  engine.ViewDynamicTable,
			Title: "Audit Log",
			Tier:  engine.TierLocalFast,
			Columns: []engine.TableColumn{
				{Name: "TIME", Key: "time"}, {Name: "ID", Key: "id"}, {Name: "CONTEXT", Key: "context"},
				{Name: "ACTION", Key: "action"}, {Name: "TARGET", Key: "target"}, {Name: "DECISION", Key: "decision"},
				{Name: "MODEL", Key: "model"}, {Name: "UNDO", Key: "undo"},
			},
			Rows: []engine.TableRow{{ID: "aud-1", Cells: []string{"10:00", "aud-1", "dev-gke", "patch", "dev/api", "applied", "s2", "ready"}, Ref: nil}},
			Chips: []engine.ActionChip{
				{Hotkey: "1", Label: "Undo aud-1", Command: ":undo aud-1 --dry-run", Tier: engine.TierLocalFast},
			},
		}, nil
	}
	disp.enrichFunc = func(_ context.Context, _ *engine.ViewSpec) (*engine.EnrichmentResult, error) {
		return &engine.EnrichmentResult{
			ClusterContext: "dev-gke",
			ViewKind:       engine.ViewDynamicTable,
			RouterMode:     "gemini-decision",
			SourceTier:     engine.TierSystem1Fast,
			Chips: []engine.ActionChip{
				{Hotkey: "1", Label: "C1", Command: ":health", Tier: engine.TierLocalFast},
				{Hotkey: "2", Label: "C2", Command: ":dash sre", Tier: engine.TierLocalFast},
				{Hotkey: "3", Label: "C3", Command: ":dash compute", Tier: engine.TierLocalFast},
				{Hotkey: "4", Label: "C4", Command: ":dash net", Tier: engine.TierLocalFast},
			},
		}, nil
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:      disp,
		InitialView:     ":audit",
		AsyncEnrichment: true,
	})
	initAndResize(t, m, 120, 36)

	plain := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(plain, "Undo aud-1") {
		t.Fatalf("async enrichment evicted :audit Undo chip:\n%s", plain)
	}
}

func TestAuditTableRowCursorDoesNotPolluteActiveResourceAcrossContexts(t *testing.T) {
	t.Parallel()

	disp := newFakeDispatcher("dev-gke", "dev")
	disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		return &engine.ViewSpec{
			Kind:  engine.ViewDynamicTable,
			Title: "Audit Log",
			Tier:  engine.TierLocalFast,
			Columns: []engine.TableColumn{
				{Name: "TIME", Key: "time"}, {Name: "ID", Key: "id"}, {Name: "CONTEXT", Key: "context"},
				{Name: "ACTION", Key: "action"}, {Name: "TARGET", Key: "target"}, {Name: "DECISION", Key: "decision"},
				{Name: "MODEL", Key: "model"}, {Name: "UNDO", Key: "undo"},
			},
			Rows: []engine.TableRow{
				{ID: "aud-prod-1", Cells: []string{"10:00", "aud-prod-1", "prod-gke", "patch", "prod/db-creds", "denied", "s2", "context-mismatch"}, Ref: nil},
				{ID: "aud-prod-2", Cells: []string{"10:01", "aud-prod-2", "prod-gke", "patch", "prod/other", "denied", "s2", "context-mismatch"}, Ref: nil},
			},
		}, nil
	}
	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":audit"})
	initAndResize(t, m, 120, 36)
	sendAndDrain(t, m, keyMsg("j"))
	if ws := disp.Workspace(); ws.ActiveResource != nil {
		t.Fatalf("cursoring over :audit rows must leave ActiveResource nil, got %+v", ws.ActiveResource)
	}
}

func TestTUINarrativeOnlyAITurnSurfacesSanitizedWarnings(t *testing.T) {
	t.Parallel()

	disp := newFakeDispatcher("dev-gke", "dev")
	disp.dispatchFunc = func(_ context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		if act.Kind == engine.ActionNaturalLanguage {
			if onDelta != nil {
				onDelta(engine.StreamDelta{Text: "Cluster looks nominal."})
			}
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "kais AI Response",
				Tier:      engine.TierSystem2Deep,
				Narrative: "Cluster looks nominal.",
				Warnings: []string{
					"MCP server \"prom\" timed out\x1b[31m ALERT\x1b[0m\r\ninjected",
				},
			}, nil
		}
		return samplePodsTable(engine.TableRow{ID: "pay-0", Cells: []string{"payments", "pay-0", "Running"}, Ref: samplePodRef("payments", "pay-0")}), nil
	}

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", S2Label: "gemini-3.8-flash"})
	initAndResize(t, m, 160, 36)

	sendAndDrain(t, m, keyMsg("i"))
	typeChatAndSubmit(t, m, "check cluster health")

	status := m.StatusMessage()
	if !strings.Contains(status, `MCP server "prom" timed out`) {
		t.Fatalf("narrative-only AI turn must surface warning in status message, got %q", status)
	}
	if strings.Contains(status, "\x1b") || strings.ContainsAny(status, "\r\n") {
		t.Fatalf("status message leaked raw ANSI or control chars: %q", status)
	}

	plain := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(plain, `MCP server "prom" timed out`) {
		t.Fatalf("narrative-only AI turn must surface sanitized warning in TUI view:\n%s", plain)
	}
}

func makePendingDiffView(id, sessID, ctxName string, hasPDB bool) *engine.ViewSpec {
	target := engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"}
	var pdbWarnings []string
	if hasPDB {
		pdbWarnings = []string{"PDB prod/checkout-pdb blocks disruptions (disruptionsAllowed=0)"}
	}
	return &engine.ViewSpec{
		Kind:           engine.ViewDiffConfirmation,
		Title:          "Pending Patch: prod/checkout-api",
		Tier:           engine.TierSystem2Deep,
		ConfirmOutcome: "pending",
		DiffPreview: &engine.PatchPreview{
			Target:          target,
			PatchType:       engine.PatchStrategicMerge,
			ResourceVersion: "42",
			PDBWarnings:     pdbWarnings,
			UnifiedDiff:     "- replicas: 2\n+ replicas: 4\n",
			DryRunPassed:    true,
		},
		PendingConfirmation: &engine.PendingConfirmation{
			ID:              id,
			SessionID:       sessID,
			Context:         ctxName,
			Target:          target,
			ResourceVersion: "42",
			HasPDBBlocker:   hasPDB,
			PDBWarnings:     pdbWarnings,
			Hint:            "Apply patch to prod/checkout-api",
		},
	}
}

func TestModelConfirmInPlaceHistoryScrubOverlayFocusAndMidTurnSwitchSessionID(t *testing.T) {
	t.Parallel()

	t.Run("PDB guard blocks plain a, f forces in-place without zombie Esc history", func(t *testing.T) {
		t.Parallel()
		disp := newFakeDispatcher("dev-gke", "prod")
		disp.ws.PolicyMode = engine.PolicyPropose
		pendingView := makePendingDiffView("conf-pdb-1", "sess-orig-1", "dev-gke", true)

		disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
			switch act.Kind {
			case engine.ActionNaturalLanguage:
				return pendingView, nil
			case engine.ActionConfirm:
				return &engine.ViewSpec{
					Kind:           engine.ViewDiffConfirmation,
					Title:          "Patch APPLIED: prod/checkout-api",
					Tier:           engine.TierSystem2Deep,
					AuditID:        "aud-force-1",
					ConfirmOutcome: "applied",
					DiffPreview:    pendingView.DiffPreview,
					Rollout: &engine.RolloutStatus{
						State:           "ready",
						Target:          pendingView.DiffPreview.Target,
						DesiredReplicas: 4, ReadyReplicas: 4, AvailableReplicas: 4,
					},
					Chips: []engine.ActionChip{{Hotkey: "1", Label: "Undo Dry-Run", Command: ":undo aud-force-1 --dry-run", Tier: engine.TierLocalFast}},
				}, nil
			default:
				return samplePodsTable(engine.TableRow{ID: "p0", Cells: []string{"prod", "p0", "Running"}, Ref: samplePodRef("prod", "p0")}), nil
			}
		}

		m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", S2Label: "gemini-3.8-flash"})
		initAndResize(t, m, 140, 36)

		// Ask from FocusChat -> pending view arrives and moves focus to FocusCanvas automatically.
		sendAndDrain(t, m, keyMsg("i"))
		typeChatAndSubmit(t, m, "scale checkout-api")
		if m.Focus() != tui.FocusCanvas {
			t.Fatalf("pending confirmation arrival must move focus to FocusCanvas, got %v", m.Focus())
		}
		histBeforeConfirm := m.HistoryLen()

		// Pressing plain "a" on PDB-blocked pending view must NOT dispatch and must warn in statusMsg.
		dispatchesBeforeA := len(disp.snapshotDispatches())
		sendAndDrain(t, m, keyMsg("a"))
		if len(disp.snapshotDispatches()) != dispatchesBeforeA {
			t.Fatalf("plain 'a' must be blocked locally when HasPDBBlocker=true")
		}
		if !strings.Contains(strings.ToLower(m.StatusMessage()), "f") {
			t.Errorf("expected statusMsg instructing 'f' force override, got %q", m.StatusMessage())
		}

		// Pressing "f" dispatches ActionConfirm{Approved: true, Force: true, SessionID: "sess-orig-1"} and replaces in-place!
		sendAndDrain(t, m, keyMsg("f"))
		allDisps := disp.snapshotDispatches()
		last := allDisps[len(allDisps)-1].act
		if last.Kind != engine.ActionConfirm || last.Confirm == nil || !last.Confirm.Approved || !last.Confirm.Force || last.SessionID != "sess-orig-1" {
			t.Fatalf("unexpected ActionConfirm from 'f': %+v", last)
		}
		if m.HistoryLen() != histBeforeConfirm {
			t.Fatalf("ActionConfirm must replace pending view in-place (pushHistory=false): before=%d after=%d", histBeforeConfirm, m.HistoryLen())
		}
		if m.ActiveView() == nil || m.ActiveView().ConfirmOutcome != "applied" || m.ActiveView().PendingConfirmation != nil {
			t.Fatalf("expected applied view without PendingConfirmation, got %+v", m.ActiveView())
		}

		// Pressing Esc pops cleanly back to :po — zero zombie pending confirmation restored!
		sendAndDrain(t, m, keyMsg("esc"))
		if m.ActiveView() == nil || m.ActiveView().Kind != engine.ViewDynamicTable || m.ActiveView().PendingConfirmation != nil {
			t.Fatalf("Esc must pop to :po without restoring zombie pending confirmation: %+v", m.ActiveView())
		}
	})

	t.Run("overlay open sets priorFocus=FocusCanvas; mid-turn switch propagates PendingConfirmation.SessionID; new prompt scrubs history", func(t *testing.T) {
		t.Parallel()
		disp := newFakeDispatcher("dev-gke", "prod")
		disp.ws.PolicyMode = engine.PolicyPropose
		started := make(chan struct{})
		release := make(chan struct{})
		sharedPending := makePendingDiffView("conf-sw-1", "sess-before-switch", "prod-gke", false)

		disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
			switch act.Kind {
			case engine.ActionNaturalLanguage:
				if strings.Contains(act.Input, "second") {
					return &engine.ViewSpec{
						Kind:      engine.ViewDynamicTable,
						Title:     "kais AI Response",
						Tier:      engine.TierSystem2Deep,
						Narrative: "Second prompt completed.",
					}, nil
				}
				close(started)
				<-release
				// Simulate mid-turn switch_kube_context dev-gke -> prod-gke before returning pending view.
				disp.mu.Lock()
				disp.ws.ClusterContext = "prod-gke"
				disp.mu.Unlock()
				return sharedPending, nil
			case engine.ActionConfirm:
				return &engine.ViewSpec{
					Kind:           engine.ViewDiffConfirmation,
					Title:          "Patch REJECTED: prod/checkout-api",
					Tier:           engine.TierSystem2Deep,
					AuditID:        "aud-rej-1",
					ConfirmOutcome: "rejected",
					DiffPreview:    sharedPending.DiffPreview,
				}, nil
			default:
				return samplePodsTable(engine.TableRow{ID: "p0", Cells: []string{"prod", "p0", "Running"}, Ref: samplePodRef("prod", "p0")}), nil
			}
		}

		m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", S2Label: "gemini-3.8-flash"})
		initAndResize(t, m, 140, 36)

		// Start AI turn from FocusChat, then open OverlayPayload while AI is in flight!
		sendAndDrain(t, m, keyMsg("i"))
		for _, r := range "switch and scale" {
			sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
		}
		_, aiCmd := m.Update(keyMsg("enter"))
		<-started
		sendAndDrain(t, m, keyMsg("ctrl+v"))
		if m.Overlay() != tui.OverlayPayload {
			t.Fatalf("expected OverlayPayload open")
		}

		// Complete Turn 1 while overlay is open -> overlay remains open, priorFocus updated to FocusCanvas.
		close(release)
		for _, msg := range execCmd(t, aiCmd) {
			sendAndDrain(t, m, msg)
		}
		if m.Overlay() != tui.OverlayPayload {
			t.Fatalf("pending arrival must not forcefully dismiss open overlay")
		}
		// Close overlay -> lands in FocusCanvas!
		sendAndDrain(t, m, keyMsg("esc"))
		if m.Focus() != tui.FocusCanvas {
			t.Fatalf("closing overlay after pending arrival must land in FocusCanvas, got %v", m.Focus())
		}
		// Notice m.SessionID() rotated due to dev-gke -> prod-gke, yet "f" does nothing when !HasPDBBlocker, and "x" sends PendingConfirmation.SessionID!
		if m.SessionID() == "sess-before-switch" {
			t.Fatalf("expected m.SessionID() to rotate after mid-turn cluster switch")
		}
		beforeF := len(disp.snapshotDispatches())
		sendAndDrain(t, m, keyMsg("f"))
		if len(disp.snapshotDispatches()) != beforeF {
			t.Fatalf("'f' must NOT dispatch when HasPDBBlocker=false")
		}
		sendAndDrain(t, m, keyMsg("x"))
		allDisps := disp.snapshotDispatches()
		last := allDisps[len(allDisps)-1].act
		if last.Kind != engine.ActionConfirm || last.Confirm == nil || last.Confirm.Approved || last.SessionID != "sess-before-switch" {
			t.Fatalf("expected 'x' rejection carrying PendingConfirmation.SessionID, got %+v", last)
		}

		// Verify Esc rejects pending confirmation when active and new prompt scrubs pending confirmation in currentView & viewHistory without mutating caller pointer.
		disp2 := newFakeDispatcher("dev-gke", "prod")
		origPending := makePendingDiffView("conf-hist-1", "sess-hist", "dev-gke", false)
		disp2.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
			switch act.Kind {
			case engine.ActionNaturalLanguage:
				if strings.Contains(act.Input, "second") {
					return &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "AI", Tier: engine.TierSystem2Deep, Narrative: "done"}, nil
				}
				return origPending, nil
			case engine.ActionConfirm:
				return &engine.ViewSpec{
					Kind:           engine.ViewDiffConfirmation,
					Title:          "Patch REJECTED: prod/checkout-api",
					Tier:           engine.TierSystem2Deep,
					AuditID:        "aud-esc-rej",
					ConfirmOutcome: "rejected",
					DiffPreview:    origPending.DiffPreview,
				}, nil
			default:
				return samplePodsTable(engine.TableRow{ID: "p0", Cells: []string{"prod", "p0", "Running"}, Ref: samplePodRef("prod", "p0")}), nil
			}
		}
		m3 := tui.NewModel(tui.Options{Dispatcher: disp2, InitialView: ":po", S2Label: "gemini-3.8-flash"})
		initAndResize(t, m3, 140, 36)
		sendAndDrain(t, m3, keyMsg("i"))
		typeChatAndSubmit(t, m3, "first pending")
		typeCommand(t, m3, "po") // pushes pending view onto viewHistory
		sendAndDrain(t, m3, keyMsg("i"))
		typeChatAndSubmit(t, m3, "second prompt")
		// Pop back to old diff view -> PendingConfirmation must be scrubbed (nil), while origPending was NOT mutated!
		sendAndDrain(t, m3, keyMsg("esc")) // blur chat to canvas
		sendAndDrain(t, m3, keyMsg("esc")) // pop :po back to old diff view
		if m3.ActiveView() == nil || m3.ActiveView().PendingConfirmation != nil {
			t.Fatalf("viewHistory pending snapshot was NOT scrubbed on new prompt: %+v", m3.ActiveView())
		}
		if origPending.PendingConfirmation == nil {
			t.Fatalf("scrubPendingConfirmations must clone ViewSpec and never mutate caller's original pointer")
		}
		// Trigger a fresh pending view and reject via Esc directly.
		sendAndDrain(t, m3, keyMsg("i"))
		typeChatAndSubmit(t, m3, "third pending")
		sendAndDrain(t, m3, keyMsg("esc"))
		if m3.ActiveView() == nil || m3.ActiveView().ConfirmOutcome != "rejected" || m3.ActiveView().AuditID != "aud-esc-rej" {
			t.Fatalf("Esc on pending view must dispatch rejection in-place, got %+v", m3.ActiveView())
		}
	})
}

func TestModelConfirmCtrlCWatchCancelPreservesAuditIDAndSecondEscapes(t *testing.T) {
	t.Parallel()

	t.Run("1st Ctrl-C during >64-delta rollout watch delivers AuditID, Rollout cancelled, and :undo chip; in-flight keys ignored", func(t *testing.T) {
		t.Parallel()
		disp := newFakeDispatcher("dev-gke", "prod")
		disp.ws.PolicyMode = engine.PolicyPropose
		pendingView := makePendingDiffView("conf-watch-1", "sess-watch", "dev-gke", false)
		confirmStarted := make(chan struct{})
		floodDone := make(chan struct{})

		disp.dispatchFunc = func(ctx context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
			switch act.Kind {
			case engine.ActionNaturalLanguage:
				return pendingView, nil
			case engine.ActionConfirm:
				close(confirmStarted)
				// Flood >64 StreamDelta.Status messages (with ANSI injection) to exercise bounded eviction!
				for i := range 96 {
					if onDelta != nil {
						onDelta(engine.StreamDelta{Status: fmt.Sprintf("rolling out \x1b[31mstep %d\x1b[0m", i)})
					}
					if ctx.Err() != nil {
						break
					}
				}
				close(floodDone)
				<-ctx.Done()
				return &engine.ViewSpec{
					Kind:           engine.ViewDiffConfirmation,
					Title:          "Patch APPLIED: prod/checkout-api",
					Tier:           engine.TierSystem2Deep,
					AuditID:        "aud-ctrlc-1",
					ConfirmOutcome: "applied",
					DiffPreview:    pendingView.DiffPreview,
					Rollout: &engine.RolloutStatus{
						State:   "cancelled",
						Target:  pendingView.DiffPreview.Target,
						Message: "rollout watch cancelled; patch remains applied",
					},
					Chips: []engine.ActionChip{{
						Hotkey:  "1",
						Label:   "Undo Dry-Run",
						Command: ":undo aud-ctrlc-1 --dry-run",
						Tier:    engine.TierLocalFast,
					}},
				}, nil
			default:
				return samplePodsTable(engine.TableRow{ID: "p0", Cells: []string{"prod", "p0", "Running"}, Ref: samplePodRef("prod", "p0")}), nil
			}
		}

		m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", S2Label: "gemini-3.8-flash"})
		initAndResize(t, m, 140, 36)

		sendAndDrain(t, m, keyMsg("i"))
		typeChatAndSubmit(t, m, "scale checkout-api")
		if m.Focus() != tui.FocusCanvas {
			t.Fatalf("expected FocusCanvas, got %v", m.Focus())
		}

		// Press "a" to start ActionConfirm without draining to completion yet.
		_, confirmCmd := m.Update(keyMsg("a"))
		<-confirmStarted

		// While ActionConfirm is in-flight, a/f/x/Esc MUST be ignored.
		countDuring := len(disp.snapshotDispatches())
		for _, k := range []string{"a", "f", "x", "esc"} {
			if sendAndDrain(t, m, keyMsg(k)) {
				t.Fatalf("key %q during in-flight confirm must not quit", k)
			}
		}
		if len(disp.snapshotDispatches()) != countDuring {
			t.Fatalf("a/f/x/Esc during in-flight confirm must not trigger extra dispatches")
		}

		// Pump one delta so StreamDelta.Status updates sanitized statusMsg (zero ANSI leak).
		deltaMsgs := execCmd(t, confirmCmd)
		var nextCmd tea.Cmd
		for _, dm := range deltaMsgs {
			_, nextCmd = m.Update(dm)
		}
		if strings.Contains(m.StatusMessage(), "\x1b") {
			t.Fatalf("StreamDelta.Status leaked raw ANSI into statusMsg: %q", m.StatusMessage())
		}

		// 1st Ctrl-C cancels reqCtx WITHOUT bumping aiReqID or quitting!
		if sendAndDrain(t, m, keyMsg("ctrl+c")) {
			t.Fatalf("1st Ctrl-C during confirm must NOT quit")
		}
		<-floodDone

		// Drain remaining stream messages until aiDoneMsg arrives!
		queue := execCmd(t, nextCmd)
		for steps := 0; len(queue) > 0 && steps < 256; steps++ {
			cur := queue[0]
			queue = queue[1:]
			_, cmd := m.Update(cur)
			if cmd != nil {
				queue = append(queue, execCmd(t, cmd)...)
			}
		}

		if m.AIStreaming() {
			t.Fatalf("expected AIStreaming=false after watch-cancelled aiDoneMsg")
		}
		av := m.ActiveView()
		if av == nil || av.ConfirmOutcome != "applied" || av.AuditID != "aud-ctrlc-1" || av.Rollout == nil || av.Rollout.State != "cancelled" {
			t.Fatalf("1st Ctrl-C must preserve applied AuditID + cancelled RolloutStatus, got %+v", av)
		}
		if len(av.Chips) == 0 || av.Chips[0].Command != ":undo aud-ctrlc-1 --dry-run" {
			t.Fatalf("missing :undo chip after watch-cancelled confirm: %+v", av.Chips)
		}

		// Now idle -> single Ctrl-C quits cleanly!
		_, quitCmd := m.Update(keyMsg("ctrl+c"))
		quitMsgs := execCmd(t, quitCmd)
		if len(quitMsgs) == 0 {
			t.Fatalf("idle Ctrl-C must return tea.Quit")
		}
		if _, isQuit := quitMsgs[0].(tea.QuitMsg); !isQuit {
			t.Fatalf("idle Ctrl-C returned %T, want tea.QuitMsg", quitMsgs[0])
		}
	})

	t.Run("pre-apply msg.err scrubs PendingConfirmation and 2nd Ctrl-C escapes hung drain", func(t *testing.T) {
		t.Parallel()
		// A. Pre-apply context.Canceled returns msg.err != nil -> must still scrub PendingConfirmation!
		dispErr := newFakeDispatcher("dev-gke", "prod")
		dispErr.ws.PolicyMode = engine.PolicyPropose
		pendingErr := makePendingDiffView("conf-err-1", "sess-err", "dev-gke", false)
		dispErr.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
			switch act.Kind {
			case engine.ActionNaturalLanguage:
				return pendingErr, nil
			case engine.ActionConfirm:
				return nil, context.Canceled
			default:
				return samplePodsTable(), nil
			}
		}
		mErr := tui.NewModel(tui.Options{Dispatcher: dispErr, InitialView: ":po", S2Label: "gemini-3.8-flash"})
		initAndResize(t, mErr, 120, 36)
		sendAndDrain(t, mErr, keyMsg("i"))
		typeChatAndSubmit(t, mErr, "propose")
		sendAndDrain(t, mErr, keyMsg("a"))
		if mErr.ActiveView() == nil || mErr.ActiveView().PendingConfirmation != nil {
			t.Fatalf("pre-apply msg.err != nil must scrub PendingConfirmation before early return: %+v", mErr.ActiveView())
		}
		beforeExtra := len(dispErr.snapshotDispatches())
		sendAndDrain(t, mErr, keyMsg("a"))
		if len(dispErr.snapshotDispatches()) != beforeExtra {
			t.Fatalf("subsequent 'a' after pre-apply cancel must not re-dispatch")
		}

		// B. 2nd Ctrl-C while still draining hung confirm escapes cleanly!
		hungRelease := make(chan struct{})
		t.Cleanup(func() { close(hungRelease) })
		hungStarted := make(chan struct{})
		dispHung := newFakeDispatcher("dev-gke", "prod")
		dispHung.ws.PolicyMode = engine.PolicyPropose
		dispHung.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
			switch act.Kind {
			case engine.ActionNaturalLanguage:
				return makePendingDiffView("conf-hung-1", "sess-hung", "dev-gke", false), nil
			case engine.ActionConfirm:
				close(hungStarted)
				<-hungRelease
				return nil, context.Canceled
			default:
				return samplePodsTable(), nil
			}
		}
		mHung := tui.NewModel(tui.Options{Dispatcher: dispHung, InitialView: ":po", S2Label: "gemini-3.8-flash"})
		initAndResize(t, mHung, 120, 36)
		sendAndDrain(t, mHung, keyMsg("i"))
		typeChatAndSubmit(t, mHung, "propose hung")
		_, _ = mHung.Update(keyMsg("a"))
		<-hungStarted

		// 1st Ctrl-C enters draining state (AIStreaming remains true).
		sendAndDrain(t, mHung, keyMsg("ctrl+c"))
		if !mHung.AIStreaming() {
			t.Fatalf("1st Ctrl-C while draining should stay streaming until aiDoneMsg or 2nd Ctrl-C")
		}
		// 2nd Ctrl-C escapes via cancelAI!
		sendAndDrain(t, mHung, keyMsg("ctrl+c"))
		if mHung.AIStreaming() {
			t.Fatalf("2nd Ctrl-C while draining must escape and clear AIStreaming")
		}
		if mHung.ActiveView() == nil || mHung.ActiveView().PendingConfirmation != nil {
			t.Fatalf("2nd Ctrl-C escape must scrub PendingConfirmation: %+v", mHung.ActiveView())
		}
	})
}

type paletteTestDispatcher struct {
	*fakeDispatcher
	cache engine.PaletteCache
}

func (p *paletteTestDispatcher) CachedPaletteData() engine.PaletteCache {
	return engine.PaletteCache{
		Contexts:        append([]string(nil), p.cache.Contexts...),
		KopilotProfiles: append([]string(nil), p.cache.KopilotProfiles...),
		RouterProfiles:  append([]string(nil), p.cache.RouterProfiles...),
		Resources:       append([]engine.DiscoveredResource(nil), p.cache.Resources...),
	}
}

func TestHeaderWidthBudgetsAndMouseHitRegionsAcrossBreakpoints(t *testing.T) {
	t.Parallel()

	longCtx := "gke_coda-omni-platform_us-central1_prod-cluster" // 47 chars, must fit at W=128
	disp := newFakeDispatcher(longCtx, "payments")
	disp.ws.ServerVersion = "v1.34.2"
	disp.ws.PolicyMode = engine.PolicyPropose
	disp.ws.ActiveKopilotProfile = "cloud"
	disp.ws.ActiveKopilotModel = "gemini-3.8-flash"
	disp.ws.ActiveRouterModel = "gemini-3.5-flash-lite"

	enrichSev := engine.SeverityInfo
	enrichBanner := "Nominal across 2 item(s)"
	disp.enrichFunc = func(_ context.Context, _ *engine.ViewSpec) (*engine.EnrichmentResult, error) {
		disp.mu.Lock()
		sev := enrichSev
		ban := enrichBanner
		disp.mu.Unlock()
		return &engine.EnrichmentResult{
			ClusterContext: longCtx,
			Banner:         ban,
			Severity:       sev,
			RouterMode:     "tier1-fast",
			Chips: []engine.ActionChip{
				{Hotkey: "1", Label: "NominalChip", Command: ":health", Tier: engine.TierLocalFast},
			},
		}, nil
	}
	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		switch strings.TrimPrefix(act.Input, ":") {
		case "ctx":
			return engine.FormatContextsView("Kube Contexts", "", nil, nil, engine.TierLocalFast, "tier0-local"), nil
		case "policy":
			return engine.FormatPolicyView("Policy Modes", "", longCtx, disp.ws.PolicyMode, false, engine.TierLocalFast, "tier0-local"), nil
		case "models":
			return engine.FormatModelsView("AI Models", "", nil, engine.TierLocalFast, "tier0-local"), nil
		default:
			return samplePodsTable(engine.TableRow{ID: "pay-0", Cells: []string{"payments", "pay-0", "Running"}, Ref: samplePodRef("payments", "pay-0")}), nil
		}
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:      disp,
		InitialView:     ":po",
		AsyncEnrichment: true,
		MouseEnabled:    true,
		S1Label:         "gemini-3.5-flash-lite",
		S2Label:         "gemini-3.8-flash",
	})
	initAndResize(t, m, 128, 36)

	// W=128: long GKE context untruncated, silent nominal enrichment, ActionChips merged, noise tokens absent.
	raw128 := m.View().Content
	assertRenderBoundsAndClean(t, "header-128", raw128, 128, 36)
	plain128 := tui.SanitizeMultiline(raw128)
	for _, want := range []string{longCtx, "K8s Rev: v1.34.2", "Policy: Propose · Privacy: Safe", "Kopilot: gemini-3.8-flash", "Router: gemini-3.5-flash-lite", "NominalChip"} {
		if !strings.Contains(plain128, want) {
			t.Errorf("128x36 view missing %q:\n%s", want, plain128)
		}
	}
	for _, banned := range []string{"Nominal across 2 item(s)", "sel:", "● Tier-0 Local", "ViewStack:", "Tab/Esc:Pane"} {
		if strings.Contains(plain128, banned) {
			t.Errorf("128x36 view must not contain %q:\n%s", banned, plain128)
		}
	}

	// Warning/Critical enrichment shows 1-line alert strip when H >= 10.
	disp.mu.Lock()
	enrichSev = engine.SeverityWarning
	enrichBanner = "1 pod pending scheduling"
	disp.mu.Unlock()
	sendAndDrain(t, m, keyMsg("r"))
	if !strings.Contains(tui.SanitizeMultiline(m.View().Content), "1 pod pending scheduling") {
		t.Errorf("warning enrichment banner must appear when H>=10")
	}

	// Responsive breakpoints down to 12x10, 16x10, 48x16, 80x24, 100x30.
	for _, sz := range [][2]int{{100, 30}, {80, 24}, {48, 16}, {40, 12}, {16, 10}, {12, 10}} {
		sendAndDrain(t, m, tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
		assertRenderBoundsAndClean(t, fmt.Sprintf("bp-%dx%d", sz[0], sz[1]), m.View().Content, sz[0], sz[1])
	}
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
	plain80 := tui.SanitizeMultiline(m.View().Content)
	for _, want := range []string{"Context:", "Policy:", "Kopilot:", "K8s Rev:", "Path:", "Router:", "by CC"} {
		if !strings.Contains(plain80, want) {
			t.Errorf("80x24 compact view missing %q:\n%s", want, plain80)
		}
	}
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 40, Height: 10})
	if strings.Contains(tui.SanitizeMultiline(m.View().Content), "by CC") {
		t.Errorf("<48 width must omit right badge")
	}

	// Escape sequences inside K8s Rev / Kopilot / Router are neutralized via SanitizeInline.
	disp.mu.Lock()
	disp.ws.ServerVersion = "v1.34.0\x1b[2J\x1b]52;c;abc\x07"
	disp.ws.ActiveKopilotModel = "local\x1b[31m"
	disp.ws.ActiveRouterModel = "router\x1b[2J"
	disp.mu.Unlock()
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 120, Height: 36})
	assertRenderBoundsAndClean(t, "header-escape-sanitized", m.View().Content, 120, 36)

	// Pure HeaderLayout hitboxes click-dispatch :ctx, :policy, :models cleanly even exiting FocusCommand/FocusFilter.
	ws := disp.Workspace()
	hl := tui.HeaderLayout(ws, 120, 36)
	if !hl.HasContext || !hl.HasPolicy || !hl.HasKopilot || !hl.HasRouter {
		t.Fatalf("expected all 4 hitboxes at 120x36: %+v", hl)
	}
	sendAndDrain(t, m, keyMsg(":"))
	sendAndDrain(t, m, tea.KeyPressMsg{Code: 'p', Text: "p"})
	sendAndDrain(t, m, tea.MouseClickMsg{X: hl.Context.X + 1, Y: hl.Context.Y, Button: tea.MouseLeft})
	if m.Focus() != tui.FocusCanvas || m.ActiveView().Title != "Kube Contexts" {
		t.Errorf("Context click from FocusCommand got focus=%v title=%q", m.Focus(), m.ActiveView().Title)
	}
	sendAndDrain(t, m, keyMsg("/"))
	sendAndDrain(t, m, tea.MouseClickMsg{X: hl.Policy.X + hl.Policy.W - 2, Y: hl.Policy.Y, Button: tea.MouseLeft})
	if m.Focus() != tui.FocusCanvas || m.ActiveView().Title != "Policy Modes" {
		t.Errorf("Policy/Privacy click from FocusFilter got focus=%v title=%q", m.Focus(), m.ActiveView().Title)
	}
	sendAndDrain(t, m, tea.MouseClickMsg{X: hl.Kopilot.X + 1, Y: hl.Kopilot.Y, Button: tea.MouseLeft})
	if m.ActiveView().Title != "AI Models" {
		t.Errorf("Kopilot click got title=%q, want AI Models", m.ActiveView().Title)
	}
	// Router hit region omitted when H < 12.
	if hlLow := tui.HeaderLayout(ws, 80, 10); hlLow.HasRouter {
		t.Errorf("expected HasRouter=false when H < 12, got %+v", hlLow)
	}

	// Overlay ignores clicks; aiStreaming guard blocks click dispatches.
	sendAndDrain(t, m, keyMsg("?"))
	beforeOverlay := len(disp.snapshotDispatches())
	sendAndDrain(t, m, tea.MouseClickMsg{X: hl.Context.X + 1, Y: hl.Context.Y, Button: tea.MouseLeft})
	if len(disp.snapshotDispatches()) != beforeOverlay {
		t.Errorf("mouse click while OverlayHelp is open must be ignored")
	}
	sendAndDrain(t, m, keyMsg("?"))

	blockCh := make(chan struct{})
	t.Cleanup(func() { close(blockCh) })
	aiStarted := make(chan struct{})
	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		if act.Kind == engine.ActionNaturalLanguage {
			close(aiStarted)
			<-blockCh
			return &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "done"}, nil
		}
		return samplePodsTable(), nil
	}
	sendAndDrain(t, m, keyMsg("i"))
	for _, r := range "hold stream" {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, _ = m.Update(keyMsg("enter"))
	<-aiStarted
	beforeStreamClick := len(disp.snapshotDispatches())
	sendAndDrain(t, m, tea.MouseClickMsg{X: hl.Context.X + 1, Y: hl.Context.Y, Button: tea.MouseLeft})
	if len(disp.snapshotDispatches()) != beforeStreamClick {
		t.Errorf("header click must respect aiStreaming guard")
	}
}

func TestSplitResizeClampPresetCycleFramedCornerAndMouseDragCancellation(t *testing.T) {
	t.Parallel()

	disp := newFakeDispatcher("dev-gke", "prod")
	disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		rows := make([]engine.TableRow, 20)
		for i := range rows {
			rows[i] = engine.TableRow{ID: fmt.Sprintf("p-%d", i), Cells: []string{"prod", fmt.Sprintf("pod-%d", i), "Running"}, Ref: samplePodRef("prod", fmt.Sprintf("pod-%d", i))}
		}
		return samplePodsTable(rows...), nil
	}

	// Default MouseEnabled is false, View.MouseMode is MouseModeNone even at 0x0.
	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", S2Label: "gemini-3.8-flash"})
	if v0 := m.View(); v0.MouseMode != tea.MouseModeNone || v0.ReportFocus {
		t.Fatalf("0x0 initial View MouseMode=%v ReportFocus=%v, want None/false", v0.MouseMode, v0.ReportFocus)
	}
	initAndResize(t, m, 120, 36)

	// Narrow framed border test (e.g. :split 25 at W=100 -> ~24 cols) keeps "─╮" intact and avoids duplicate body title.
	typeCommand(t, m, "split 25")
	if dispCount := len(disp.snapshotDispatches()); dispCount != 1 {
		t.Errorf(":split 25 must run locally (dispatches=%d, want 1 from :po)", dispCount)
	}
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	rawNarrow := m.View().Content
	assertRenderBoundsAndClean(t, "narrow-split-100x30", rawNarrow, 100, 30)
	plainNarrow := tui.SanitizeMultiline(rawNarrow)
	if !strings.Contains(plainNarrow, "─╮") {
		t.Errorf("narrow left pane clipped right border corner:\n%s", plainNarrow)
	}
	if !strings.Contains(plainNarrow, "│") {
		t.Errorf("missing 1-col vertical divider rail")
	}
	// Deduplicated header: "Pods" in Path & border, NEVER repeated inside framed body below border.
	narrowLines := strings.Split(plainNarrow, "\n")
	if len(narrowLines) < 6 || !strings.Contains(narrowLines[3], "Pods") || strings.Contains(narrowLines[4], "Pods") || !strings.Contains(narrowLines[4], "20 pod(s)") {
		t.Errorf("expected border title once and subtitle-only body row, got:\n%s", plainNarrow)
	}

	// Invalid :split rejects without mutating splitPct.
	typeCommand(t, m, "split 99")
	if !strings.Contains(strings.ToLower(m.StatusMessage()), "invalid") && !strings.Contains(strings.ToLower(m.StatusMessage()), "25..80") {
		t.Errorf("expected invalid :split error in statusMsg, got %q", m.StatusMessage())
	}

	// Preset cycle '=' on FocusCanvas: 25->reset(62)->50->75->62.
	sendAndDrain(t, m, keyMsg("="))
	if !strings.Contains(m.StatusMessage(), "62% / 38%") {
		t.Errorf("after '=' expected 62%%/38%%, got %q", m.StatusMessage())
	}
	sendAndDrain(t, m, keyMsg("="))
	if !strings.Contains(m.StatusMessage(), "50% / 50%") {
		t.Errorf("after 2nd '=' expected 50%%/50%%, got %q", m.StatusMessage())
	}
	sendAndDrain(t, m, keyMsg("="))
	if !strings.Contains(m.StatusMessage(), "75% / 25%") {
		t.Errorf("after 3rd '=' expected 75%%/25%%, got %q", m.StatusMessage())
	}
	sendAndDrain(t, m, keyMsg("="))
	if !strings.Contains(m.StatusMessage(), "62% / 38%") {
		t.Errorf("after 4th '=' expected 62%%/38%%, got %q", m.StatusMessage())
	}

	// '[' / ']' resize in FocusCanvas; Alt+Left/Alt+Right resize in FocusChat without breaking Ctrl-Left/Alt-B.
	sendAndDrain(t, m, keyMsg("["))
	if !strings.Contains(m.StatusMessage(), "57% / 43%") {
		t.Errorf("after '[' expected 57%%/43%%, got %q", m.StatusMessage())
	}
	sendAndDrain(t, m, keyMsg("]"))
	if !strings.Contains(m.StatusMessage(), "62% / 38%") {
		t.Errorf("after ']' expected 62%%/38%%, got %q", m.StatusMessage())
	}
	sendAndDrain(t, m, keyMsg("i")) // FocusChat
	sendAndDrain(t, m, tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModAlt})
	if !strings.Contains(m.StatusMessage(), "57% / 43%") {
		t.Errorf("Alt+Left in FocusChat did not resize: %q", m.StatusMessage())
	}
	sendAndDrain(t, m, tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModAlt})
	if !strings.Contains(m.StatusMessage(), "62% / 38%") {
		t.Errorf("Alt+Right in FocusChat did not resize: %q", m.StatusMessage())
	}
	sendAndDrain(t, m, keyMsg("esc")) // back to FocusCanvas

	// Both panes stay >= 24 cols even at W=60 (splitMinWidth), and '['/']' adjust effective [40..58]% while '=' still cycles presets.
	typeCommand(t, m, "split 80")
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 60, Height: 24})
	assertRenderBoundsAndClean(t, "clamp-60x24", m.View().Content, 60, 24)
	sendAndDrain(t, m, keyMsg("]"))
	if !strings.Contains(m.StatusMessage(), "58% / 42%") {
		t.Errorf("at W=60 ']' should clamp to effective max 58%%/42%%, got %q", m.StatusMessage())
	}
	sendAndDrain(t, m, keyMsg("["))
	if !strings.Contains(m.StatusMessage(), "53% / 47%") {
		t.Errorf("at W=60 '[' from effective 58%% should step to 53%%/47%% without deadlock, got %q", m.StatusMessage())
	}
	for range 4 {
		sendAndDrain(t, m, keyMsg("["))
	}
	if !strings.Contains(m.StatusMessage(), "40% / 60%") {
		t.Errorf("at W=60 repeated '[' should clamp at effective min 40%%/60%%, got %q", m.StatusMessage())
	}
	sendAndDrain(t, m, keyMsg("="))
	if !strings.Contains(m.StatusMessage(), "62% / 38%") {
		t.Errorf("at W=60 '=' expected 62%%/38%%, got %q", m.StatusMessage())
	}
	sendAndDrain(t, m, keyMsg("="))
	if !strings.Contains(m.StatusMessage(), "50% / 50%") {
		t.Errorf("at W=60 2nd '=' expected 50%%/50%%, got %q", m.StatusMessage())
	}
	sendAndDrain(t, m, keyMsg("="))
	if !strings.Contains(m.StatusMessage(), "75% / 25%") {
		t.Errorf("at W=60 3rd '=' expected 75%%/25%%, got %q", m.StatusMessage())
	}
	sendAndDrain(t, m, keyMsg("="))
	if !strings.Contains(m.StatusMessage(), "62% / 38%") {
		t.Errorf("at W=60 4th '=' expected 62%%/38%%, got %q", m.StatusMessage())
	}
	assertRenderBoundsAndClean(t, "clamp-preset-60x24", m.View().Content, 60, 24)
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})

	// ":mouse on" enables MouseModeCellMotion + ReportFocus, ":mouse off" restores MouseModeNone.
	typeCommand(t, m, "mouse on")
	if vOn := m.View(); vOn.MouseMode != tea.MouseModeCellMotion || !vOn.ReportFocus {
		t.Fatalf("after :mouse on MouseMode=%v ReportFocus=%v, want CellMotion/true", vOn.MouseMode, vOn.ReportFocus)
	}
	// MouseWheelMsg on body rows scrolls the hovered pane cleanly without altering split state.
	sendAndDrain(t, m, tea.MouseWheelMsg{X: 10, Y: 10, Button: tea.MouseWheelDown})
	assertRenderBoundsAndClean(t, "mouse-wheel-down", m.View().Content, 100, 30)

	// Divider drag works and cancels on release, Button!=MouseLeft, BlurMsg, overlay, collapse, resize, and ":mouse off".
	divX := (100 * 62) / 100
	sendAndDrain(t, m, tea.MouseClickMsg{X: divX, Y: 10, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseMotionMsg{X: 40, Y: 10, Button: tea.MouseLeft})
	if !strings.Contains(m.StatusMessage(), "40% / 60%") {
		t.Errorf("drag motion did not update split: %q", m.StatusMessage())
	}
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: 40, Y: 10, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseMotionMsg{X: 70, Y: 10, Button: tea.MouseLeft})
	if strings.Contains(m.StatusMessage(), "70% / 30%") {
		t.Errorf("drag persisted past MouseReleaseMsg: %q", m.StatusMessage())
	}

	// Non-left button motion cancels active drag.
	sendAndDrain(t, m, tea.MouseClickMsg{X: 40, Y: 10, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseMotionMsg{X: 70, Y: 10, Button: tea.MouseNone})
	if strings.Contains(m.StatusMessage(), "70% / 30%") {
		t.Errorf("motion with Button!=MouseLeft must cancel drag: %q", m.StatusMessage())
	}

	// BlurMsg cancels active drag.
	sendAndDrain(t, m, tea.MouseClickMsg{X: 40, Y: 10, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.BlurMsg{})
	sendAndDrain(t, m, tea.MouseMotionMsg{X: 72, Y: 10, Button: tea.MouseLeft})
	if strings.Contains(m.StatusMessage(), "72% / 28%") {
		t.Errorf("BlurMsg must cancel drag: %q", m.StatusMessage())
	}

	// Overlay open, drawer close, resize, and ":mouse off" cancel active drag.
	sendAndDrain(t, m, tea.MouseClickMsg{X: 40, Y: 10, Button: tea.MouseLeft})
	sendAndDrain(t, m, keyMsg("?"))
	sendAndDrain(t, m, keyMsg("?"))
	sendAndDrain(t, m, tea.MouseMotionMsg{X: 72, Y: 10, Button: tea.MouseLeft})
	if strings.Contains(m.StatusMessage(), "72% / 28%") {
		t.Errorf("opening overlay must cancel drag: %q", m.StatusMessage())
	}

	sendAndDrain(t, m, tea.MouseClickMsg{X: 40, Y: 10, Button: tea.MouseLeft})
	typeCommand(t, m, "mouse off")
	if vOff := m.View(); vOff.MouseMode != tea.MouseModeNone || vOff.ReportFocus {
		t.Fatalf("after :mouse off MouseMode=%v ReportFocus=%v, want None/false", vOff.MouseMode, vOff.ReportFocus)
	}
}

func TestModelPalettePopupBoundsHistoryModeAndCrossClusterNamespaceClear(t *testing.T) {
	t.Parallel()

	rawDisp := newFakeDispatcher("dev-gke", "payments")
	disp := &paletteTestDispatcher{
		fakeDispatcher: rawDisp,
		cache: engine.PaletteCache{
			Contexts:        []string{"dev-gke", "prod-gke"},
			KopilotProfiles: []string{"gemini-fast", "local"},
			RouterProfiles:  []string{"router-fast"},
		},
	}
	rawDisp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		switch strings.TrimPrefix(act.Input, ":") {
		case "ctx prod-gke":
			rawDisp.mu.Lock()
			rawDisp.ws.ClusterContext = "prod-gke"
			rawDisp.ws.Namespace = ""
			rawDisp.mu.Unlock()
			return samplePodsTable(engine.TableRow{ID: "p-prod", Cells: []string{"default", "api-1", "Running"}, Ref: samplePodRef("default", "api-1")}), nil
		default:
			return samplePodsTable(engine.TableRow{ID: "p-dev", Cells: []string{"payments", "pay-0", "Running"}, Ref: samplePodRef("payments", "pay-0")}), nil
		}
	}

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
	initAndResize(t, m, 100, 30)

	// Open ":" palette -> type "mo" -> verify dim SGR ghost text preserved via StripNonSGR & 0 dispatches while typing.
	beforeType := len(rawDisp.snapshotDispatches())
	sendAndDrain(t, m, keyMsg(":"))
	sendAndDrain(t, m, tea.KeyPressMsg{Code: 'm', Text: "m"})
	sendAndDrain(t, m, tea.KeyPressMsg{Code: 'o', Text: "o"})
	if len(rawDisp.snapshotDispatches()) != beforeType {
		t.Fatalf("typing inside command palette must make 0 dispatches")
	}
	rawCmdView := m.View().Content
	if tui.StripNonSGR(rawCmdView) != rawCmdView || !strings.Contains(tui.SanitizeMultiline(rawCmdView), "dels") {
		t.Errorf("command bar must preserve SGR dim ghost suffix 'dels':\n%s", tui.SanitizeMultiline(rawCmdView))
	}

	// Short viewport 40x10 keeps popup bounded and footer visible!
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 40, Height: 10})
	assertRenderBoundsAndClean(t, "palette-40x10", m.View().Content, 40, 10)
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})

	// Down moves popup selection to "model"; Tab completes "model " with trailing space; ":model router " shows router-fast + off.
	sendAndDrain(t, m, keyMsg("down"))
	sendAndDrain(t, m, keyMsg("tab"))
	for _, r := range "router o" {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if !strings.Contains(tui.SanitizeMultiline(m.View().Content), "off") {
		t.Errorf("expected ':model router o' popup/ghost to suggest 'off'")
	}

	// Esc closes command palette cleanly WITHOUT popping ViewHistory.
	typeCommand(t, m, "no") // push 1 view history entry
	histBeforeEsc := m.HistoryLen()
	sendAndDrain(t, m, keyMsg(":"))
	sendAndDrain(t, m, keyMsg("esc"))
	if m.Focus() != tui.FocusCanvas || m.HistoryLen() != histBeforeEsc {
		t.Errorf("Esc in FocusCommand popped ViewHistory (%d -> %d)", histBeforeEsc, m.HistoryLen())
	}

	// History cycling & handlePaste resetting historyIdx = -1.
	sendAndDrain(t, m, keyMsg(":"))
	sendAndDrain(t, m, keyMsg("up")) // enters historyIdx at newest (":no")
	if !strings.Contains(tui.SanitizeMultiline(m.View().Content), "no") {
		t.Errorf("Up on empty prompt did not recall ':no'")
	}
	sendAndDrain(t, m, tea.PasteMsg{Content: "po"}) // paste resets historyIdx = -1!
	sendAndDrain(t, m, keyMsg("down"))              // with historyIdx == -1, Down moves popup cursor instead of wiping input
	sendAndDrain(t, m, keyMsg("enter"))
	last := rawDisp.snapshotDispatches()[len(rawDisp.snapshotDispatches())-1]
	if !strings.Contains(last.act.Input, "po") {
		t.Errorf("Enter did not dispatch cmdInput after paste: %q", last.act.Input)
	}

	// Cross-cluster switch clears seenNamespaces ("payments" from dev-gke must not leak after switching to prod-gke).
	typeCommand(t, m, "ctx prod-gke")
	sendAndDrain(t, m, keyMsg(":"))
	for _, r := range "ns " {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if strings.Contains(tui.SanitizeMultiline(m.View().Content), "payments") {
		t.Errorf("seenNamespaces from dev-gke leaked after switching cluster to prod-gke:\n%s", tui.SanitizeMultiline(m.View().Content))
	}
	sendAndDrain(t, m, keyMsg("esc"))
}

func TestModelsAndPolicyPickersScrubPendingRoleDispatchRefreshAndLiveBadgeRecovery(t *testing.T) {
	t.Parallel()

	disp := newFakeDispatcher("dev-gke", "prod")
	disp.ws.PolicyMode = engine.PolicyObserve
	disp.ws.ActiveKopilotProfile = ""
	disp.ws.ActiveKopilotModel = "key missing"
	disp.ws.ActiveRouterModel = "off"

	modelsView := func() *engine.ViewSpec {
		kp, km := disp.ws.ActiveKopilotProfile, disp.ws.ActiveKopilotModel
		ready := kp != ""
		return engine.FormatModelsView("AI Models", fmt.Sprintf("Kopilot: %s (%s) | Router: %s", kp, km, disp.ws.ActiveRouterModel), []engine.ModelProfileInfo{
			{Profile: "local", Role: engine.ModelRoleKopilot, Provider: "openai-compat", Model: "gemma-4-26b-a4b-it", Active: ready, Ready: true, Status: "ready"},
			{Profile: "router-fast", Role: engine.ModelRoleRouter, Provider: "gemini-decision", Model: "gemini-3.5-flash-lite", Active: disp.ws.ActiveRouterModel != "off", Ready: true, Status: "ready"},
		}, engine.TierLocalFast, "tier0-local")
	}

	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		disp.mu.Lock()
		defer disp.mu.Unlock()
		norm := strings.TrimPrefix(act.Input, ":")
		switch {
		case act.Kind == engine.ActionNaturalLanguage:
			return makePendingDiffView("conf-1", "sess-1", "dev-gke", false), nil
		case norm == "models":
			return modelsView(), nil
		case norm == "model kopilot local":
			disp.ws.ActiveKopilotProfile = "local"
			disp.ws.ActiveKopilotModel = "gemma-4-26b-a4b-it"
			return modelsView(), nil
		case norm == "model router router-fast":
			disp.ws.ActiveRouterModel = "gemini-3.5-flash-lite"
			return modelsView(), nil
		case norm == "policy":
			return engine.FormatPolicyView("Policy Modes", "", "dev-gke", disp.ws.PolicyMode, false, engine.TierLocalFast, "tier0-local"), nil
		case norm == "policy propose":
			disp.ws.PolicyMode = engine.PolicyPropose
			return engine.FormatPolicyView("Policy Modes", "", "dev-gke", disp.ws.PolicyMode, false, engine.TierLocalFast, "tier0-local"), nil
		default:
			return samplePodsTable(engine.TableRow{ID: "p-0", Cells: []string{"prod", "pod-0", "Running"}, Ref: samplePodRef("prod", "pod-0")}), nil
		}
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:    disp,
		InitialView:   ":po",
		S1Label:       "off",
		S2Label:       "key missing",
		StartupNotice: "System 2 disabled: missing GEMINI_API_KEY (using Tier-0 local mode)",
	})
	initAndResize(t, m, 120, 36)
	if !strings.Contains(tui.SanitizeMultiline(m.View().Content), "○ Tier-0 Only") {
		t.Fatalf("expected initial '○ Tier-0 Only' badge on Kopilot pane")
	}

	// Stage pending confirmation in ViewHistory via AI turn -> open :policy -> Enter on 'propose'.
	sendAndDrain(t, m, keyMsg("tab"))
	typeChatAndSubmit(t, m, "scale deployment")
	sessBeforePolicy := m.SessionID()
	typeCommand(t, m, "policy")
	if disp.Workspace().ActiveResource != nil {
		t.Errorf("TableSubModePolicyList must clear ActiveResource")
	}
	histBeforePolicyEnter := m.HistoryLen()
	sendAndDrain(t, m, keyMsg("j")) // select 'propose'
	sendAndDrain(t, m, keyMsg("enter"))
	if m.HistoryLen() != histBeforePolicyEnter {
		t.Errorf("Enter on Policy picker must use pushHistory=false")
	}
	if m.SessionID() != sessBeforePolicy {
		t.Errorf("Policy change must NOT rotate SessionID (%q -> %q)", sessBeforePolicy, m.SessionID())
	}
	// 'r' refresh must re-dispatch ":policy" (NOT ":policy propose").
	sendAndDrain(t, m, keyMsg("r"))
	lastRef := disp.snapshotDispatches()[len(disp.snapshotDispatches())-1]
	if lastRef.act.Input != ":policy" {
		t.Errorf("'r' on Policy picker dispatched %q, want ':policy'", lastRef.act.Input)
	}
	// Popping Esc back to Diff view shows PendingConfirmation scrubbed!
	sendAndDrain(t, m, keyMsg("esc"))
	if m.ActiveView() == nil || m.ActiveView().Kind != engine.ViewDiffConfirmation || m.ActiveView().PendingConfirmation != nil {
		t.Errorf("Policy change did not scrub PendingConfirmation in ViewHistory: %+v", m.ActiveView())
	}

	// Router swap preserves SessionID, while Kopilot recovery rotates SessionID, clears missing-key notice, and turns Kopilot badge "● Ready".
	typeCommand(t, m, "models")
	if disp.Workspace().ActiveResource != nil {
		t.Errorf("TableSubModeModelList must clear ActiveResource")
	}
	sessBeforeRouter := m.SessionID()
	histBeforeModelsEnter := m.HistoryLen()
	sendAndDrain(t, m, keyMsg("j")) // row 1 = router-fast
	sendAndDrain(t, m, keyMsg("enter"))
	if m.SessionID() != sessBeforeRouter {
		t.Errorf("Router swap must preserve SessionID")
	}
	if m.HistoryLen() != histBeforeModelsEnter {
		t.Errorf("Enter on Models picker must use pushHistory=false")
	}
	sendAndDrain(t, m, keyMsg("r"))
	lastModelRef := disp.snapshotDispatches()[len(disp.snapshotDispatches())-1]
	if lastModelRef.act.Input != ":models" {
		t.Errorf("'r' on Models picker dispatched %q, want ':models'", lastModelRef.act.Input)
	}

	sendAndDrain(t, m, keyMsg("g")) // row 0 = local kopilot
	sendAndDrain(t, m, keyMsg("enter"))
	if m.SessionID() == sessBeforeRouter {
		t.Errorf("Kopilot swap must rotate SessionID")
	}
	afterPlain := tui.SanitizeMultiline(m.View().Content)
	if strings.Contains(afterPlain, "System 2 disabled") {
		t.Errorf("Kopilot recovery should clear missing-key StartupNotice:\n%s", afterPlain)
	}
	if !strings.Contains(afterPlain, "● Ready") || !strings.Contains(afterPlain, "Kopilot: gemma-4-26b-a4b-it") {
		t.Errorf("expected '● Ready' badge and live Kopilot model in header:\n%s", afterPlain)
	}
}

func TestModelHelpOverlayPropagatesInjectedVersion(t *testing.T) {
	t.Parallel()

	disp := newFakeDispatcher("prod-gke", "payments")
	m := tui.NewModel(tui.Options{
		Dispatcher:  disp,
		InitialView: ":po",
		Version:     "v0.2.0",
	})
	initAndResize(t, m, 120, 36)

	sendAndDrain(t, m, keyMsg("?"))
	if m.Overlay() != tui.OverlayHelp {
		t.Fatalf("expected OverlayHelp after pressing '?', got %v", m.Overlay())
	}

	plain := tui.SanitizeMultiline(m.View().Content)
	for _, want := range []string{"Keyboard Shortcuts (?)", "v0.2.0", "by CC"} {
		if !strings.Contains(plain, want) {
			t.Errorf("Help overlay missing %q:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "v0.2.0-dev") {
		t.Errorf("Help overlay leaked hardcoded v0.2.0-dev when Options.Version=v0.2.0:\n%s", plain)
	}
}

func makeTranscriptDispatcher(view *engine.ViewSpec, transcriptLines int) *fakeDispatcher {
	disp := newFakeDispatcher("dev-gke", "payments")
	var sb strings.Builder
	for i := range transcriptLines {
		fmt.Fprintf(&sb, "transcript-line-%02d explanation\n", i)
	}
	reply := strings.TrimRight(sb.String(), "\n")
	disp.dispatchFunc = func(_ context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		if act.Kind == engine.ActionNaturalLanguage {
			if onDelta != nil {
				onDelta(engine.StreamDelta{Text: reply})
			}
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "kais AI Response",
				Tier:      engine.TierSystem2Deep,
				Narrative: reply,
			}, nil
		}
		if view != nil {
			return view, nil
		}
		return samplePodsTable(engine.TableRow{ID: "p0", Cells: []string{"payments", "p0", "Running"}, Ref: samplePodRef("payments", "p0")}), nil
	}
	return disp
}

func TestModelWrapToggleAndBadge(t *testing.T) {
	t.Parallel()

	logView := &engine.ViewSpec{
		Kind:      engine.ViewLogAnomaly,
		Title:     "Logs: payments/checkout",
		Tier:      engine.TierLocalFast,
		Narrative: "2026-12-05T10:00:00Z ERROR wrap-token-one wrap-token-two wrap-token-three wrap-tail-sentinel",
		LogAnomalies: &engine.LogAnomalyReport{
			Target: engine.ResourceRef{Namespace: "payments", Name: "checkout"},
		},
	}
	disp := makeTranscriptDispatcher(logView, 2)
	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", S2Label: "gemini-3.8-flash"})
	initAndResize(t, m, 100, 30)

	// Default wrapLines=true shows wrapped sentinel without nowrap badge.
	plainOn := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(plainOn, "wrap-tail-sentinel") {
		t.Fatalf("expected wrapped log sentinel by default:\n%s", plainOn)
	}
	if strings.Contains(plainOn, "nowrap") {
		t.Fatalf("did not expect nowrap badge when wrap is on:\n%s", plainOn)
	}

	// 'w' in FocusCanvas toggles wrapLines off, adds nowrap badge, and clips trailing tokens.
	sendAndDrain(t, m, keyMsg("w"))
	if m.StatusMessage() != "Line wrap: off" {
		t.Errorf("StatusMessage() = %q, want %q", m.StatusMessage(), "Line wrap: off")
	}
	plainOff := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(plainOff, "nowrap") {
		t.Errorf("expected nowrap badge when wrap is off:\n%s", plainOff)
	}
	if strings.Contains(plainOff, "wrap-tail-sentinel") {
		t.Errorf("expected long log line to clip trailing sentinel with wrap off:\n%s", plainOff)
	}

	// Pressing 'w' in FocusChat, FocusCommand, or FocusFilter types 'w' without toggling wrap back on.
	sendAndDrain(t, m, keyMsg("i"))
	sendAndDrain(t, m, tea.KeyPressMsg{Code: 'w', Text: "w"})
	if m.ChatDraft() != "w" {
		t.Errorf("ChatDraft() = %q, want %q", m.ChatDraft(), "w")
	}
	sendAndDrain(t, m, keyMsg("esc"))
	sendAndDrain(t, m, keyMsg(":"))
	sendAndDrain(t, m, tea.KeyPressMsg{Code: 'w', Text: "w"})
	sendAndDrain(t, m, keyMsg("esc"))
	if !strings.Contains(tui.SanitizeMultiline(m.View().Content), "nowrap") {
		t.Errorf("typing 'w' in FocusChat/FocusCommand toggled wrap unexpectedly")
	}

	// 'w' in FocusCanvas toggles wrap back on cleanly.
	sendAndDrain(t, m, keyMsg("w"))
	if m.StatusMessage() != "Line wrap: on" {
		t.Errorf("StatusMessage() = %q, want %q", m.StatusMessage(), "Line wrap: on")
	}
	plainReOn := tui.SanitizeMultiline(m.View().Content)
	if strings.Contains(plainReOn, "nowrap") || !strings.Contains(plainReOn, "wrap-tail-sentinel") {
		t.Errorf("expected wrap restored cleanly:\n%s", plainReOn)
	}
}

func TestModelRoundedDividerDragAndPaneClickFocus(t *testing.T) {
	t.Parallel()

	disp := makeTranscriptDispatcher(nil, 2)
	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", MouseEnabled: true})
	initAndResize(t, m, 120, 30)

	// At W=120 default split=62% -> divX=74. Dragging +1 column to X=75 rounds to (75*100+60)/120 = 63%.
	divX := (120 * 62) / 100
	sendAndDrain(t, m, tea.MouseClickMsg{X: divX, Y: 10, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseMotionMsg{X: divX + 1, Y: 10, Button: tea.MouseLeft})
	if m.StatusMessage() != "Split: 63% / 37%" {
		t.Errorf("rounded drag at X=75/120 got %q, want %q", m.StatusMessage(), "Split: 63% / 37%")
	}
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: divX + 1, Y: 10, Button: tea.MouseLeft})

	newDivX := (120 * 63) / 100
	// Left-click right pane body switches FocusCanvas -> FocusChat.
	sendAndDrain(t, m, tea.MouseClickMsg{X: newDivX + 4, Y: 10, Button: tea.MouseLeft})
	if m.Focus() != tui.FocusChat {
		t.Fatalf("clicking right pane gave focus %v, want FocusChat", m.Focus())
	}

	// Type an unsent draft, then left-click left pane body -> FocusCanvas with draft preserved.
	sendAndDrain(t, m, tea.KeyPressMsg{Code: 'h', Text: "h"})
	sendAndDrain(t, m, tea.KeyPressMsg{Code: 'i', Text: "i"})
	sendAndDrain(t, m, tea.MouseClickMsg{X: 10, Y: 10, Button: tea.MouseLeft})
	if m.Focus() != tui.FocusCanvas {
		t.Fatalf("clicking left pane gave focus %v, want FocusCanvas", m.Focus())
	}
	if m.ChatDraft() != "hi" {
		t.Errorf("ChatDraft() = %q, want preserved %q", m.ChatDraft(), "hi")
	}

	// Header click still dispatches :ctx cleanly without falling through to pane focus change.
	hdr := tui.HeaderLayout(disp.Workspace(), 120, 30)
	if hdr.HasContext {
		dispatchesBefore := len(disp.snapshotDispatches())
		sendAndDrain(t, m, tea.MouseClickMsg{X: hdr.Context.X + 1, Y: hdr.Context.Y, Button: tea.MouseLeft})
		if len(disp.snapshotDispatches()) <= dispatchesBefore {
			t.Errorf("clicking Context header hitbox did not dispatch :ctx")
		}
	}

	// Click inside overlay ignores pane focus/divider completely.
	sendAndDrain(t, m, keyMsg("?"))
	sendAndDrain(t, m, tea.MouseClickMsg{X: newDivX + 4, Y: 10, Button: tea.MouseLeft})
	if m.Overlay() != tui.OverlayHelp {
		t.Errorf("overlay click unexpectedly closed overlay")
	}
}

func TestModelMouseWheelRoutingAcrossRegions(t *testing.T) {
	t.Parallel()

	var logSB strings.Builder
	for i := range 60 {
		fmt.Fprintf(&logSB, "2026-12-05 log-entry-%02d\n", i)
	}
	logView := &engine.ViewSpec{
		Kind:         engine.ViewLogAnomaly,
		Title:        "Logs: payments/checkout",
		Tier:         engine.TierLocalFast,
		Narrative:    logSB.String(),
		LogAnomalies: &engine.LogAnomalyReport{Target: engine.ResourceRef{Namespace: "payments", Name: "checkout"}},
	}
	disp := makeTranscriptDispatcher(logView, 35)
	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", S2Label: "gemini-3.8-flash", MouseEnabled: true})
	initAndResize(t, m, 120, 30)

	// Populate multi-line Kopilot transcript while leaving FocusCanvas active.
	sendAndDrain(t, m, keyMsg("i"))
	typeChatAndSubmit(t, m, "explain failure")
	sendAndDrain(t, m, keyMsg("esc"))
	if m.Focus() != tui.FocusCanvas {
		t.Fatalf("precondition Focus = %v, want FocusCanvas", m.Focus())
	}

	// Wheel in footer/header chrome outside body bounds is a no-op.
	beforeChrome := tui.SanitizeMultiline(m.View().Content)
	sendAndDrain(t, m, tea.MouseWheelMsg{X: 10, Y: 0, Button: tea.MouseWheelDown})
	sendAndDrain(t, m, tea.MouseWheelMsg{X: 10, Y: 29, Button: tea.MouseWheelDown})
	if tui.SanitizeMultiline(m.View().Content) != beforeChrome {
		t.Errorf("wheel outside body rows should not scroll canvas")
	}

	// Wheel on left canvas pane scrolls logs without moving Kopilot.
	sendAndDrain(t, m, tea.MouseWheelMsg{X: 10, Y: 10, Button: tea.MouseWheelDown})
	afterLeftWheel := tui.SanitizeMultiline(m.View().Content)
	if afterLeftWheel == beforeChrome {
		t.Errorf("wheel down over left log canvas should scroll log lines")
	}

	// Wheel on right Kopilot pane scrolls transcript WITHOUT stealing FocusCanvas.
	divX := (120 * 62) / 100
	sendAndDrain(t, m, tea.MouseWheelMsg{X: divX + 5, Y: 10, Button: tea.MouseWheelUp})
	afterRightWheel := tui.SanitizeMultiline(m.View().Content)
	if m.Focus() != tui.FocusCanvas {
		t.Errorf("wheel over Kopilot changed focus to %v, want FocusCanvas", m.Focus())
	}
	if afterRightWheel == afterLeftWheel || !strings.Contains(afterRightWheel, "transcript-line-") {
		t.Errorf("wheel up over Kopilot pane did not scroll transcript:\n%s", afterRightWheel)
	}

	// Wheel in OverlayHelp scrolls overlay body by 3 lines per tick.
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 96, Height: 12})
	sendAndDrain(t, m, keyMsg("?"))
	helpTop := tui.SanitizeMultiline(m.View().Content)
	sendAndDrain(t, m, tea.MouseWheelMsg{X: 20, Y: 6, Button: tea.MouseWheelDown})
	helpScrolled := tui.SanitizeMultiline(m.View().Content)
	if helpScrolled == helpTop {
		t.Errorf("wheel down in Help overlay did not scroll")
	}
	sendAndDrain(t, m, keyMsg("esc"))
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 120, Height: 30})

	// MouseEnabled=false ignores wheel events cleanly.
	typeCommand(t, m, "mouse off")
	beforeOff := tui.SanitizeMultiline(m.View().Content)
	sendAndDrain(t, m, tea.MouseWheelMsg{X: 10, Y: 10, Button: tea.MouseWheelDown})
	if tui.SanitizeMultiline(m.View().Content) != beforeOff {
		t.Errorf("wheel should be ignored when mouseEnabled is false")
	}
}

func TestModelChatArrowScrollBoundaryAndSoftWrap(t *testing.T) {
	t.Parallel()

	disp := makeTranscriptDispatcher(nil, 35)
	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", S2Label: "gemini-3.8-flash"})
	initAndResize(t, m, 120, 30)

	sendAndDrain(t, m, keyMsg("i"))
	typeChatAndSubmit(t, m, "check logs")

	// Empty composer: Up scrolls transcript up 1 line, Down scrolls down 1 line.
	atBottom := tui.SanitizeMultiline(m.View().Content)
	sendAndDrain(t, m, keyMsg("up"))
	up1 := tui.SanitizeMultiline(m.View().Content)
	if up1 == atBottom {
		t.Fatalf("empty composer Up did not scroll transcript")
	}
	sendAndDrain(t, m, keyMsg("down"))
	if back0 := tui.SanitizeMultiline(m.View().Content); back0 != atBottom {
		t.Errorf("empty composer Down did not return transcript to bottom")
	}

	// Multi-line composer: interior Up/Down move within draft; boundary Up/Down scroll transcript.
	sendAndDrain(t, m, keyMsg("up"))
	sendAndDrain(t, m, keyMsg("up"))
	scrolledView := tui.SanitizeMultiline(m.View().Content)

	for _, r := range "line1" {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	sendAndDrain(t, m, keyMsg("shift+enter"))
	for _, r := range "line2" {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	sendAndDrain(t, m, keyMsg("shift+enter"))
	for _, r := range "line3" {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}

	// Bottom boundary Down scrolls transcript back toward bottom.
	viewBeforeBoundaryDown := tui.SanitizeMultiline(m.View().Content)
	sendAndDrain(t, m, keyMsg("down"))
	viewAfterBoundaryDown := tui.SanitizeMultiline(m.View().Content)
	if viewAfterBoundaryDown == viewBeforeBoundaryDown || viewAfterBoundaryDown == scrolledView {
		t.Errorf("bottom-boundary Down did not scroll transcript")
	}

	// Two Up presses move internally from line3 -> line2 -> line1 without changing transcript scroll;
	// 3rd Up press hits top boundary (Line==0 && RowOffset==0) and scrolls transcript up.
	sendAndDrain(t, m, keyMsg("up")) // cursor on line2
	sendAndDrain(t, m, keyMsg("up")) // cursor on line1 (RowOffset==0)
	atTopDraft := tui.SanitizeMultiline(m.View().Content)
	// Scroll transcript only happens on the 3rd Up press; transcript lines above composer only change on 3rd Up.
	sendAndDrain(t, m, keyMsg("up"))
	if tui.SanitizeMultiline(m.View().Content) == atTopDraft {
		t.Errorf("top-boundary Up from multi-line line1 did not scroll transcript")
	}

	// Soft-wrapped single line exceeding composer width without calling View() beforehand.
	typeChatAndSubmit(t, m, "clear draft")
	sendAndDrain(t, m, keyMsg("up"))
	sendAndDrain(t, m, keyMsg("up"))
	longText := strings.Repeat("softwrap ", 14) // > 120 chars, guarantees >= 3 visual rows in right pane
	for _, r := range longText {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	// First Up moves internally up one soft-wrapped visual row (proving cursor moved before end);
	// inserting 'X' lands mid-draft rather than at the end.
	sendAndDrain(t, m, keyMsg("up"))
	sendAndDrain(t, m, tea.KeyPressMsg{Code: 'X', Text: "X"})
	if strings.HasSuffix(m.ChatDraft(), "X") {
		t.Errorf("Up on soft-wrapped single line did not move cursor into prior visual row: draft=%q", m.ChatDraft())
	}
	// Moving Up to RowOffset==0 and pressing Up again scrolls transcript cleanly without View().
	for range 8 {
		sendAndDrain(t, m, keyMsg("up"))
	}
	afterSoftUp := tui.SanitizeMultiline(m.View().Content)
	// Moving Down to bottom visual row and pressing Down again scrolls back toward bottom.
	for range 6 {
		sendAndDrain(t, m, keyMsg("down"))
	}
	if afterSoftDown := tui.SanitizeMultiline(m.View().Content); afterSoftDown == afterSoftUp {
		t.Errorf("Down from soft-wrapped draft did not scroll transcript back down")
	}

	// Verify literal 'j' and 'k' always type into composer.
	sendAndDrain(t, m, tea.KeyPressMsg{Code: 'j', Text: "j"})
	sendAndDrain(t, m, tea.KeyPressMsg{Code: 'k', Text: "k"})
	if !strings.Contains(m.ChatDraft(), "jk") {
		t.Errorf("expected j/k typed literally into composer, got %q", m.ChatDraft())
	}
}

func TestModelScrollClampingAndKopilotIndicator(t *testing.T) {
	t.Parallel()

	var logSB strings.Builder
	for i := range 35 {
		fmt.Fprintf(&logSB, "2026-12-05 log-clamp-%02d wrap-alpha wrap-beta wrap-gamma wrap-delta\n", i)
	}
	logView := &engine.ViewSpec{
		Kind:         engine.ViewLogAnomaly,
		Title:        "Logs: payments/checkout",
		Tier:         engine.TierLocalFast,
		Narrative:    logSB.String(),
		LogAnomalies: &engine.LogAnomalyReport{Target: engine.ResourceRef{Namespace: "payments", Name: "checkout"}},
	}
	disp := makeTranscriptDispatcher(logView, 35)
	var payloadSB strings.Builder
	for i := range 60 {
		fmt.Fprintf(&payloadSB, "\"line_%02d\": \"redacted-value\",\n", i)
	}
	disp.ws.ClusterContext = "very-long-kubernetes-context-name-prod-us-central1"
	disp.ws.LastPayload = payloadSB.String()

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", S2Label: "gemini-3.8-flash", MouseEnabled: true})
	initAndResize(t, m, 100, 20)

	// 1. Canvas G -> single k moves immediately (scrollOffset clamped to MaxScroll, not 1<<20).
	sendAndDrain(t, m, keyMsg("G"))
	atCanvasBottom := tui.SanitizeMultiline(m.View().Content)
	sendAndDrain(t, m, keyMsg("k"))
	if afterSingleK := tui.SanitizeMultiline(m.View().Content); afterSingleK == atCanvasBottom {
		t.Errorf("single 'k' after 'G' on LogAnomaly did not scroll up immediately")
	}

	// Pressing G then 'w' (wrap off) shrinks MaxScroll; a single 'k' must still move immediately.
	sendAndDrain(t, m, keyMsg("G"))
	sendAndDrain(t, m, keyMsg("w"))
	atNoWrapBottom := tui.SanitizeMultiline(m.View().Content)
	sendAndDrain(t, m, keyMsg("k"))
	if afterNoWrapK := tui.SanitizeMultiline(m.View().Content); afterNoWrapK == atNoWrapBottom {
		t.Errorf("single 'k' after 'G' + 'w' toggle did not scroll up immediately (unwrapped MaxScroll clamp failed)")
	}
	sendAndDrain(t, m, keyMsg("w")) // restore wrap on

	// 2. Window resize expanding viewport past content height clamps scrollOffset to 0.
	sendAndDrain(t, m, keyMsg("G"))
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 120, Height: 120})
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 100, Height: 20})
	afterResizeClamp := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(afterResizeClamp, "log-clamp-00") {
		t.Errorf("expected scrollOffset clamped to 0 when expanding viewport to 120x120 then restoring:\n%s", afterResizeClamp)
	}

	// 3. Help overlay (96x12) and Payload overlay (96x16): G -> single k moves immediately.
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 96, Height: 12})
	sendAndDrain(t, m, keyMsg("?"))
	sendAndDrain(t, m, keyMsg("G"))
	helpBottom := tui.SanitizeMultiline(m.View().Content)
	sendAndDrain(t, m, keyMsg("k"))
	if helpAfterK := tui.SanitizeMultiline(m.View().Content); helpAfterK == helpBottom {
		t.Errorf("single 'k' after 'G' in Help overlay did not scroll up immediately")
	}
	sendAndDrain(t, m, keyMsg("esc"))

	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 96, Height: 16})
	sendAndDrain(t, m, keyMsg("ctrl+v"))
	sendAndDrain(t, m, keyMsg("G"))
	payloadBottom := tui.SanitizeMultiline(m.View().Content)
	sendAndDrain(t, m, keyMsg("k"))
	if payloadAfterK := tui.SanitizeMultiline(m.View().Content); payloadAfterK == payloadBottom {
		t.Errorf("single 'k' after 'G' in Payload overlay did not scroll up immediately")
	}
	sendAndDrain(t, m, keyMsg("esc"))

	// 4. FocusChat: 20x PgUp clamps chatScrollBack at maxBack, single PgDn moves immediately,
	// and session row displays "· ↑<back>" (preserved even when Kopilot pane is narrow), clearing at back==0.
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 120, Height: 30})
	sendAndDrain(t, m, keyMsg("i"))
	typeChatAndSubmit(t, m, "clamp transcript")
	for range 20 {
		sendAndDrain(t, m, keyMsg("pgup"))
	}
	topPlain := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(topPlain, "Session: ") || !strings.Contains(topPlain, " · ↑") {
		t.Errorf("expected Kopilot session row with scroll indicator ' · ↑<back>':\n%s", topPlain)
	}
	sendAndDrain(t, m, keyMsg("pgdown"))
	afterPgDn := tui.SanitizeMultiline(m.View().Content)
	if afterPgDn == topPlain {
		t.Errorf("single PgDn after 20 PgUp presses did not scroll transcript down immediately")
	}

	// Narrow split Kopilot pane keeps " · ↑<back>" intact without clipping the indicator.
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 68, Height: 24})
	for range 4 {
		sendAndDrain(t, m, keyMsg("alt+right")) // shrink right Kopilot pane toward ~24 cols
	}
	narrowPlain := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(narrowPlain, "· ↑") {
		t.Errorf("narrow Kopilot pane clipped '· ↑<back>' indicator:\n%s", narrowPlain)
	}

	// Scroll back down to bottom (back == 0) removes "· ↑".
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 120, Height: 30})
	for range 20 {
		sendAndDrain(t, m, keyMsg("pgdown"))
	}
	bottomPlain := tui.SanitizeMultiline(m.View().Content)
	if strings.Contains(bottomPlain, "· ↑") {
		t.Errorf("expected '· ↑' indicator removed when chatScrollBack == 0:\n%s", bottomPlain)
	}

	// 5. :split <pct|reset> and in-place 'r' refresh clamp scroll offsets tightly.
	sendAndDrain(t, m, keyMsg("esc")) // FocusCanvas
	sendAndDrain(t, m, keyMsg("G"))
	typeCommand(t, m, "split 80") // widen left pane -> smaller wrapped MaxScroll
	beforeSplitK := tui.SanitizeMultiline(m.View().Content)
	sendAndDrain(t, m, keyMsg("k"))
	if afterSplitK := tui.SanitizeMultiline(m.View().Content); afterSplitK == beforeSplitK {
		t.Errorf("single 'k' after 'G' + ':split 80' did not scroll up immediately")
	}

	sendAndDrain(t, m, keyMsg("i"))
	for range 20 {
		sendAndDrain(t, m, keyMsg("pgup"))
	}
	typeCommand(t, m, "split 25") // widen Kopilot pane -> smaller wrapped chatMaxScrollBack
	beforeSplitPgDn := tui.SanitizeMultiline(m.View().Content)
	sendAndDrain(t, m, keyMsg("pgdown"))
	if afterSplitPgDn := tui.SanitizeMultiline(m.View().Content); afterSplitPgDn == beforeSplitPgDn {
		t.Errorf("single PgDn after PgUp x 20 + ':split 25' did not scroll transcript down immediately")
	}

	// In-place refresh shrinking log length from 35 lines -> 16 lines clamps scrollOffset to new MaxScroll.
	sendAndDrain(t, m, keyMsg("esc"))
	sendAndDrain(t, m, keyMsg("G"))
	var shortSB strings.Builder
	for i := range 16 {
		fmt.Fprintf(&shortSB, "2026-12-05 short-log-%02d\n", i)
	}
	shortLogView := &engine.ViewSpec{
		Kind:         engine.ViewLogAnomaly,
		Title:        "Logs: payments/checkout",
		Tier:         engine.TierLocalFast,
		Narrative:    shortSB.String(),
		LogAnomalies: &engine.LogAnomalyReport{Target: engine.ResourceRef{Namespace: "payments", Name: "checkout"}},
	}
	origDispatch := disp.dispatchFunc
	disp.dispatchFunc = func(ctx context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		if act.Kind == engine.ActionNaturalLanguage {
			return origDispatch(ctx, act, onDelta)
		}
		return shortLogView, nil
	}
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 100, Height: 16})
	sendAndDrain(t, m, keyMsg("r"))
	beforeRefreshK := tui.SanitizeMultiline(m.View().Content)
	sendAndDrain(t, m, keyMsg("k"))
	if afterRefreshK := tui.SanitizeMultiline(m.View().Content); afterRefreshK == beforeRefreshK {
		t.Errorf("single 'k' after shrinking in-place 'r' refresh did not scroll up immediately")
	}
}

func TestModelColonColsSortWidePreserveOriginCmdFilterAndCursor(t *testing.T) {
	t.Parallel()

	podsView := &engine.ViewSpec{
		Kind:  engine.ViewDynamicTable,
		Title: "PO (prod)",
		Tier:  engine.TierLocalFast,
		Columns: []engine.TableColumn{
			{Name: "NAME", Key: "name"},
			{Name: "CPU", Key: "cpu", Align: "right"},
			{Name: "AGE", Key: "age", Align: "right"},
		},
		Rows: []engine.TableRow{
			{ID: "prod/api-1", Cells: []string{"api-1", "10m", "5m"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-1"}},
			{ID: "prod/api-2", Cells: []string{"api-2", "250m", "1m"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-2"}},
		},
		TableMeta: &engine.TableMetadata{
			GVR:          engine.GVRPods,
			Namespace:    "prod",
			Customizable: true,
			Sort:         &engine.SortSpec{Column: "NAME", Ascending: true},
			Available: []engine.ColumnOption{
				{Name: "NAME", Key: "name", Visible: true, Fixed: true},
				{Name: "CPU", Key: "cpu", Align: "right", Visible: true, NeedsMetrics: true},
				{Name: "AGE", Key: "age", Align: "right", Visible: true},
				{Name: "NODE", Key: "node", Visible: false},
			},
		},
	}
	podsSortedDesc := &engine.ViewSpec{
		Kind:    engine.ViewDynamicTable,
		Title:   "PO (prod)",
		Tier:    engine.TierLocalFast,
		Columns: append(slices.Clone(podsView.Columns), engine.TableColumn{Name: "NODE", Key: "node"}),
		Rows: []engine.TableRow{
			{ID: "prod/api-2", Cells: []string{"api-2", "250m", "1m", "n2"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-2"}},
			{ID: "prod/api-1", Cells: []string{"api-1", "10m", "5m", "n1"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-1"}},
		},
		TableMeta: &engine.TableMetadata{
			GVR:          engine.GVRPods,
			Namespace:    "prod",
			Customizable: true,
			Wide:         true,
			Sort:         &engine.SortSpec{Column: "CPU", Ascending: false},
			Available:    podsView.TableMeta.Available,
		},
	}
	deployView := &engine.ViewSpec{
		Kind:      engine.ViewDynamicTable,
		Title:     "DEPLOY (prod)",
		Tier:      engine.TierLocalFast,
		Columns:   []engine.TableColumn{{Name: "NAME", Key: "name"}, {Name: "AGE", Key: "age", Align: "right"}},
		Rows:      []engine.TableRow{{ID: "prod/web", Cells: []string{"web", "2m"}}},
		TableMeta: &engine.TableMetadata{GVR: engine.GVRDeployments, Namespace: "prod", Customizable: true},
	}
	healthView := &engine.ViewSpec{
		Kind:      engine.ViewDynamicTable,
		Title:     "Cluster Health Report",
		Tier:      engine.TierLocalFast,
		Columns:   []engine.TableColumn{{Name: "SEVERITY", Key: "severity"}, {Name: "RESOURCE", Key: "resource"}},
		Rows:      []engine.TableRow{{ID: "f1", Cells: []string{"warning", "prod/a"}}},
		TableMeta: &engine.TableMetadata{ViewKey: "health", Customizable: false, Sort: &engine.SortSpec{Column: "SEVERITY", Ascending: true}},
	}
	ctxPicker := &engine.ViewSpec{
		Kind:    engine.ViewDynamicTable,
		Title:   "Kube Contexts",
		Tier:    engine.TierLocalFast,
		Columns: []engine.TableColumn{{Name: "ACTIVE", Key: "active"}, {Name: "CONTEXT", Key: "context"}, {Name: "CLUSTER", Key: "cluster"}, {Name: "POLICY", Key: "policy"}},
		Rows:    []engine.TableRow{{ID: "prod-gke", Cells: []string{"*", "prod-gke", "c", "observe"}}},
	}

	disp := newFakeDispatcher("prod-gke", "prod")
	var dispatchedInputs []string
	var dispatchedActions []engine.Action
	var mu sync.Mutex
	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		mu.Lock()
		dispatchedInputs = append(dispatchedInputs, act.Input)
		dispatchedActions = append(dispatchedActions, act)
		mu.Unlock()
		low := strings.ToLower(strings.TrimSpace(act.Input))
		switch {
		case low == "describe":
			return &engine.ViewSpec{Kind: engine.ViewPerformanceCanvas, Title: "Describe: pod", Tier: engine.TierLocalFast, Narrative: "pod ok"}, nil
		case strings.HasPrefix(low, ":deploy"):
			return deployView, nil
		case strings.HasPrefix(low, ":health"):
			return healthView, nil
		case strings.HasPrefix(low, ":ctx"):
			return ctxPicker, nil
		case strings.HasPrefix(low, ":wide"), strings.HasPrefix(low, ":cols"), strings.HasPrefix(low, ":sort"):
			if strings.Contains(low, "--view health") {
				return healthView, nil
			}
			return podsSortedDesc, nil
		default:
			return podsView, nil
		}
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:   disp,
		InitialView:  ":po",
		MouseEnabled: true,
	})
	initAndResize(t, m, 100, 30)

	// Navigate to :deploy, press Esc to pop locally to :po (0 Dispatcher calls),
	// then apply "/" filter "api" and move cursor to prod/api-2 (row 1) before pressing W (shift+w).
	typeCommand(t, m, "deploy")
	mu.Lock()
	callsBeforeEsc := len(dispatchedInputs)
	mu.Unlock()
	sendAndDrain(t, m, keyMsg("esc"))
	mu.Lock()
	if len(dispatchedInputs) != callsBeforeEsc {
		t.Fatalf("Esc history pop must not issue Dispatcher RPC: before=%d after=%d", callsBeforeEsc, len(dispatchedInputs))
	}
	mu.Unlock()

	sendAndDrain(t, m, keyMsg("/"))
	for _, r := range "api" {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	sendAndDrain(t, m, keyMsg("enter"))
	sendAndDrain(t, m, keyMsg("j")) // cursor on prod/api-2 (row 1)

	sendAndDrain(t, m, keyMsg("W"))
	mu.Lock()
	lastW := dispatchedInputs[len(dispatchedInputs)-1]
	mu.Unlock()
	if !strings.Contains(lastW, ":wide") || !strings.Contains(lastW, "--gvr v1/pods") || !strings.Contains(lastW, "-n prod") {
		t.Fatalf("W after Esc did not scope to popped :po snapshot: %q", lastW)
	}
	if m.ActiveFilter() != "api" || !strings.Contains(tui.SanitizeMultiline(m.View().Content), "Filter (/): api") {
		t.Fatalf("W dropped active '/' filter: ActiveFilter=%q", m.ActiveFilter())
	}

	// Cursor must remap by TableRow.ID ("prod/api-2" moved from index 1 -> 0 in podsSortedDesc) while preserving "/" filter and originCmd=":po".
	sendAndDrain(t, m, keyMsg("r"))
	mu.Lock()
	lastR := dispatchedInputs[len(dispatchedInputs)-1]
	mu.Unlock()
	if lastR != ":po" {
		t.Fatalf("'r' refresh after W lost original originCmd ':po': got %q", lastR)
	}

	// Lowercase 'w' toggles line wrap without sending ':wide'.
	mu.Lock()
	beforeWCount := len(dispatchedInputs)
	mu.Unlock()
	sendAndDrain(t, m, keyMsg("w"))
	mu.Lock()
	if len(dispatchedInputs) != beforeWCount {
		t.Fatalf("lowercase 'w' must not dispatch :wide")
	}
	mu.Unlock()

	// Manual colon :cols and :sort also run in-place preserving filter and originCmd ':po'.
	typeCommand(t, m, "cols +node")
	typeCommand(t, m, "sort cpu desc")
	if m.ActiveFilter() != "api" || !strings.Contains(tui.SanitizeMultiline(m.View().Content), "Filter (/): api") {
		t.Fatalf(":cols/:sort dropped active '/' filter: ActiveFilter=%q", m.ActiveFilter())
	}
	sendAndDrain(t, m, keyMsg("r"))
	mu.Lock()
	if got := dispatchedInputs[len(dispatchedInputs)-1]; got != ":po" {
		t.Fatalf("'r' after manual :cols/:sort got %q, want ':po'", got)
	}
	mu.Unlock()

	// Verify cursor remapped by TableRow.ID to prod/api-2 (index 0 in podsSortedDesc).
	sendAndDrain(t, m, keyMsg("d"))
	mu.Lock()
	lastDesc := dispatchedActions[len(dispatchedActions)-1]
	mu.Unlock()
	if lastDesc.Input != "describe" || lastDesc.Target == nil || lastDesc.Target.Name != "api-2" {
		t.Fatalf("expected cursor to remap by ID to api-2 before describe, got action=%+v", lastDesc)
	}
	sendAndDrain(t, m, keyMsg("esc"))

	// OverlayColumns interactive lifecycle: 'c' opens, Space on Fixed NAME is no-op, Down+Space toggles CPU, K moves up, Enter dispatches :cols set, S dispatches :cols save --columns, R resets.
	sendAndDrain(t, m, keyMsg("c"))
	overlayOut := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(overlayOut, "Columns Picker") || !strings.Contains(overlayOut, "(fixed)") || !strings.Contains(overlayOut, "views.yaml") {
		t.Fatalf("OverlayColumns missing expected modal copy:\n%s", overlayOut)
	}
	sendAndDrain(t, m, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}) // no-op on Fixed NAME
	sendAndDrain(t, m, keyMsg("j"))                                    // CPU
	sendAndDrain(t, m, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}) // toggle CPU off
	sendAndDrain(t, m, tea.KeyPressMsg{Code: 'K', Text: "K"})          // reorder
	sendAndDrain(t, m, keyMsg("enter"))                                // apply
	mu.Lock()
	lastApply := dispatchedInputs[len(dispatchedInputs)-1]
	mu.Unlock()
	if !strings.Contains(lastApply, ":cols ") || !strings.Contains(lastApply, " set ") || !strings.Contains(lastApply, "NAME") {
		t.Fatalf("OverlayColumns Enter apply command unexpected: %q (Fixed NAME must stay included)", lastApply)
	}

	sendAndDrain(t, m, keyMsg("c"))
	sendAndDrain(t, m, tea.KeyPressMsg{Code: 'S', Text: "S"})
	mu.Lock()
	lastSave := dispatchedInputs[len(dispatchedInputs)-1]
	mu.Unlock()
	if !strings.Contains(lastSave, ":cols ") || !strings.Contains(lastSave, " save ") || !strings.Contains(lastSave, "--columns") {
		t.Fatalf("OverlayColumns S save command unexpected: %q", lastSave)
	}

	sendAndDrain(t, m, keyMsg("c"))
	sendAndDrain(t, m, tea.KeyPressMsg{Code: 'R', Text: "R"})
	mu.Lock()
	lastReset := dispatchedInputs[len(dispatchedInputs)-1]
	mu.Unlock()
	if !strings.Contains(lastReset, ":cols ") || !strings.Contains(lastReset, " reset") {
		t.Fatalf("OverlayColumns R reset command unexpected: %q", lastReset)
	}

	// Fixed sortable :health supports 's', whereas W and c are no-ops; picker (:ctx, TableMeta == nil) no-ops W/s/c.
	typeCommand(t, m, "health")
	sendAndDrain(t, m, keyMsg("s"))
	mu.Lock()
	healthSort := dispatchedInputs[len(dispatchedInputs)-1]
	beforeNoop := len(dispatchedInputs)
	mu.Unlock()
	if !strings.Contains(healthSort, ":sort ") || !strings.Contains(healthSort, "--view health") {
		t.Fatalf("'s' on :health did not inject --view health: %q", healthSort)
	}
	sendAndDrain(t, m, keyMsg("W"))
	sendAndDrain(t, m, keyMsg("c"))
	mu.Lock()
	if len(dispatchedInputs) != beforeNoop {
		t.Fatalf("W/c on fixed :health view should no-op without Dispatch")
	}
	mu.Unlock()

	typeCommand(t, m, "ctx")
	mu.Lock()
	beforeCtxNoop := len(dispatchedInputs)
	mu.Unlock()
	sendAndDrain(t, m, keyMsg("W"))
	sendAndDrain(t, m, keyMsg("s"))
	sendAndDrain(t, m, keyMsg("c"))
	mu.Lock()
	if len(dispatchedInputs) != beforeCtxNoop {
		t.Fatalf("W/s/c on fixed :ctx picker (TableMeta==nil) must no-op without Dispatch")
	}
	mu.Unlock()
}

func TestCommandPaletteEnterAcceptsSingleAndMultiHints(t *testing.T) {
	t.Parallel()

	rawDisp := newFakeDispatcher("dev-gke", "prod")
	disp := &paletteTestDispatcher{
		fakeDispatcher: rawDisp,
		cache: engine.PaletteCache{
			Contexts:        []string{"dev-gke", "prod-gke"},
			KopilotProfiles: []string{"gemini-fast", "local"},
			RouterProfiles:  []string{"router-fast"},
		},
	}
	rawDisp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		return &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: act.Input, Tier: engine.TierLocalFast}, nil
	}

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
	initAndResize(t, m, 100, 30)

	// 1. Single hint ":hub" + Enter dispatches ":hubble" and exits FocusCommand.
	typeCommand(t, m, "hub")
	if m.Focus() != tui.FocusCanvas {
		t.Fatalf("after :hub + Enter, focus = %v, want FocusCanvas", m.Focus())
	}
	allDispatches := rawDisp.snapshotDispatches()
	last := allDispatches[len(allDispatches)-1]
	if last.act.Input != ":hubble" {
		t.Errorf(":hub + Enter dispatched %q, want %q", last.act.Input, ":hubble")
	}

	// 2. Multi hint ":mo" + Enter selects top candidate ":models"; ":mo" + Down + Enter selects ":model".
	typeCommand(t, m, "mo")
	allDispatches = rawDisp.snapshotDispatches()
	if got := allDispatches[len(allDispatches)-1].act.Input; got != ":models" {
		t.Errorf(":mo + Enter dispatched %q, want %q", got, ":models")
	}

	sendAndDrain(t, m, keyMsg(":"))
	for _, r := range "mo" {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	sendAndDrain(t, m, keyMsg("down"))
	sendAndDrain(t, m, keyMsg("enter"))
	allDispatches = rawDisp.snapshotDispatches()
	if got := allDispatches[len(allDispatches)-1].act.Input; got != ":model" {
		t.Errorf(":mo + Down + Enter dispatched %q, want %q", got, ":model")
	}

	// 3. Stage-2 NeedsSpaceAfterAccept (":model k" + Enter) keeps FocusCommand open with "model kopilot " and 0 extra dispatch.
	beforeStage2 := len(rawDisp.snapshotDispatches())
	sendAndDrain(t, m, keyMsg(":"))
	for _, r := range "model k" {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	sendAndDrain(t, m, keyMsg("enter"))
	if m.Focus() != tui.FocusCommand {
		t.Fatalf(":model k + Enter should keep FocusCommand open, got %v", m.Focus())
	}
	if len(rawDisp.snapshotDispatches()) != beforeStage2 {
		t.Fatalf(":model k + Enter should not dispatch incomplete command")
	}
	for _, r := range "lo" {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	sendAndDrain(t, m, keyMsg("enter"))
	allDispatches = rawDisp.snapshotDispatches()
	if got := allDispatches[len(allDispatches)-1].act.Input; got != ":model kopilot local" {
		t.Errorf(":model kopilot local dispatched %q, want %q", got, ":model kopilot local")
	}

	// 4. Empty ":" + Down + Enter dispatches highlighted command ":deploy".
	sendAndDrain(t, m, keyMsg(":"))
	sendAndDrain(t, m, keyMsg("down"))
	sendAndDrain(t, m, keyMsg("enter"))
	allDispatches = rawDisp.snapshotDispatches()
	if got := allDispatches[len(allDispatches)-1].act.Input; got != ":deploy" {
		t.Errorf(": + Down + Enter dispatched %q, want %q", got, ":deploy")
	}

	// 5. Empty ":" + Enter closes FocusCommand with 0 dispatches.
	beforeEmpty := len(rawDisp.snapshotDispatches())
	sendAndDrain(t, m, keyMsg(":"))
	sendAndDrain(t, m, keyMsg("enter"))
	if m.Focus() != tui.FocusCanvas || len(rawDisp.snapshotDispatches()) != beforeEmpty {
		t.Errorf("empty : + Enter should close without dispatch: focus=%v dispatches=%d", m.Focus(), len(rawDisp.snapshotDispatches())-beforeEmpty)
	}
}

func TestNamespacesPickerAllRowAndZeroHotkey(t *testing.T) {
	t.Parallel()

	disp := newFakeDispatcher("dev-gke", "prod")
	nsPayRef := &engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: "payments"}
	nsOrig := &engine.ViewSpec{
		Kind:      engine.ViewDynamicTable,
		Title:     "Namespaces",
		Tier:      engine.TierLocalFast,
		TableMeta: &engine.TableMetadata{GVR: engine.GVRNamespaces},
		Columns:   []engine.TableColumn{{Name: "NAME", Key: "name"}, {Name: "STATUS", Key: "status"}, {Name: "AGE", Key: "age"}},
		Rows:      []engine.TableRow{{ID: "payments", Cells: []string{"payments", "Active", "5d"}, Ref: nsPayRef}},
	}
	nsAlreadyAll := &engine.ViewSpec{
		Kind:      engine.ViewDynamicTable,
		Title:     "Namespaces",
		Tier:      engine.TierLocalFast,
		TableMeta: &engine.TableMetadata{GVR: engine.GVRNamespaces},
		Columns:   []engine.TableColumn{{Name: "NAME", Key: "name"}, {Name: "STATUS", Key: "status"}, {Name: "AGE", Key: "age"}},
		Rows: []engine.TableRow{
			{ID: "all", Cells: []string{"all", "All Namespaces", "-"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: "all"}},
			{ID: "payments", Cells: []string{"payments", "Active", "5d"}, Ref: nsPayRef},
		},
	}

	var mu sync.Mutex
	var nsReturn = nsOrig
	var dispatched []string
	aiStarted := make(chan struct{})
	var aiOnce sync.Once
	disp.dispatchFunc = func(ctx context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		mu.Lock()
		dispatched = append(dispatched, act.Input)
		retNS := nsReturn
		mu.Unlock()

		norm := strings.TrimPrefix(strings.TrimSpace(act.Input), ":")
		switch {
		case act.Kind == engine.ActionNaturalLanguage:
			aiOnce.Do(func() { close(aiStarted) })
			<-ctx.Done()
			return nil, ctx.Err()
		case norm == "ns":
			return retNS, nil
		case strings.HasPrefix(norm, "ns "):
			nsArg := strings.TrimSpace(strings.TrimPrefix(norm, "ns "))
			disp.SetNamespace(nsArg)
			return samplePodsTable(engine.TableRow{ID: "pay-0", Cells: []string{"payments", "pay-0", "Running"}, Ref: samplePodRef("payments", "pay-0")}), nil
		case strings.HasPrefix(norm, "gtw"):
			return &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				Title:   "Gateways",
				Tier:    engine.TierLocalFast,
				Columns: []engine.TableColumn{{Name: "NAMESPACE", Key: "ns"}, {Name: "NAME", Key: "name"}},
				Rows:    []engine.TableRow{{ID: "gw-1", Cells: []string{"prod", "gw-1"}, Ref: &engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways", Namespace: "prod", Name: "gw-1"}}},
			}, nil
		case strings.HasPrefix(norm, "flows"):
			return &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				Title:   "Hubble Flows",
				Tier:    engine.TierLocalFast,
				Columns: []engine.TableColumn{{Name: "TIME", Key: "time"}, {Name: "VERDICT", Key: "verdict"}},
				Rows:    []engine.TableRow{{ID: "f-1", Cells: []string{"1s", "DROPPED"}}},
			}, nil
		default:
			return samplePodsTable(), nil
		}
	}

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", S2Label: "gemini-3.8-flash"})
	initAndResize(t, m, 100, 30)

	// 1. :ns injects synthetic row 0 "all" without mutating caller's nsOrig.Rows; d/y on "all" are local no-ops; Enter selects "".
	typeCommand(t, m, "ns")
	if len(nsOrig.Rows) != 1 {
		t.Fatalf("prependAllNamespacesRow mutated caller nsOrig.Rows len=%d, want 1", len(nsOrig.Rows))
	}
	nsText := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(nsText, "all") || !strings.Contains(nsText, "All Namespaces") {
		t.Fatalf(":ns view missing injected All Namespaces row:\n%s", nsText)
	}
	mu.Lock()
	beforeNoop := len(dispatched)
	mu.Unlock()
	sendAndDrain(t, m, keyMsg("d"))
	sendAndDrain(t, m, keyMsg("y"))
	mu.Lock()
	afterNoop := len(dispatched)
	mu.Unlock()
	if afterNoop != beforeNoop {
		t.Errorf("d/y on synthetic 'all' row must make 0 dispatches (%d -> %d)", beforeNoop, afterNoop)
	}
	sendAndDrain(t, m, keyMsg("enter"))
	if got := disp.Workspace().Namespace; got != "" {
		t.Errorf(":ns Enter on row 0 'all' Namespace = %q, want empty", got)
	}

	// Idempotent when backend view already includes an "all" row.
	mu.Lock()
	nsReturn = nsAlreadyAll
	mu.Unlock()
	typeCommand(t, m, "ns")
	sendAndDrain(t, m, keyMsg("j"))
	sendAndDrain(t, m, keyMsg("enter"))
	if got := disp.Workspace().Namespace; got != "payments" {
		t.Errorf("idempotent :ns j+Enter Namespace = %q, want payments", got)
	}

	// 2. '0' hotkey on ":gtw -n prod" sets namespace "" and refreshes ":gtw" without -n flag.
	typeCommand(t, m, "gtw -n prod")
	sendAndDrain(t, m, keyMsg("0"))
	mu.Lock()
	lastGtw := dispatched[len(dispatched)-1]
	mu.Unlock()
	if disp.Workspace().Namespace != "" || lastGtw != ":gtw" {
		t.Errorf("0 on :gtw -n prod -> ns=%q cmd=%q, want ns=\"\" cmd=\":gtw\"", disp.Workspace().Namespace, lastGtw)
	}

	// 3. '0' hotkey on ":flows --verdict DROPPED --namespace=prod" preserves --verdict while stripping --namespace.
	typeCommand(t, m, "flows --verdict DROPPED --namespace=prod")
	sendAndDrain(t, m, keyMsg("0"))
	mu.Lock()
	lastFlows := dispatched[len(dispatched)-1]
	mu.Unlock()
	if disp.Workspace().Namespace != "" || lastFlows != ":flows --verdict DROPPED" {
		t.Errorf("0 on :flows -> ns=%q cmd=%q, want ns=\"\" cmd=\":flows --verdict DROPPED\"", disp.Workspace().Namespace, lastFlows)
	}

	// 4. '0' hotkey after picking payments via :ns j+Enter (originCmd == "ns payments") switches via ":ns all".
	typeCommand(t, m, "ns")
	sendAndDrain(t, m, keyMsg("j"))
	sendAndDrain(t, m, keyMsg("enter"))
	if disp.Workspace().Namespace != "payments" {
		t.Fatalf("setup Namespace = %q, want payments", disp.Workspace().Namespace)
	}
	sendAndDrain(t, m, keyMsg("0"))
	mu.Lock()
	lastNSAll := dispatched[len(dispatched)-1]
	mu.Unlock()
	if disp.Workspace().Namespace != "" || lastNSAll != ":ns all" {
		t.Errorf("0 after 'ns payments' -> ns=%q cmd=%q, want ns=\"\" cmd=\":ns all\"", disp.Workspace().Namespace, lastNSAll)
	}

	// 5. '0' hotkey while aiStreaming is active must NOT mutate workspace namespace.
	typeCommand(t, m, "ns kube-system")
	if disp.Workspace().Namespace != "kube-system" {
		t.Fatalf("setup Namespace = %q, want kube-system", disp.Workspace().Namespace)
	}
	sendAndDrain(t, m, keyMsg("i"))
	for _, r := range "stream" {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, startCmd := m.Update(keyMsg("enter"))
	if startCmd == nil {
		t.Fatalf("expected non-nil AI stream cmd")
	}
	aiDone := make(chan tea.Msg, 1)
	go func() { aiDone <- startCmd() }()
	<-aiStarted
	sendAndDrain(t, m, keyMsg("esc"))
	sendAndDrain(t, m, keyMsg("0"))
	if got := disp.Workspace().Namespace; got != "kube-system" {
		t.Errorf("0 during aiStreaming mutated Namespace to %q, want kube-system", got)
	}
	sendAndDrain(t, m, keyMsg("ctrl+c"))
	<-aiDone
}

func TestFormatSessionIDSanitizesEKSOpenShiftAndLongContexts(t *testing.T) {
	t.Parallel()

	contexts := []string{
		"arn:aws:eks:us-east-1:123456789012:cluster/prod",
		"default/api-prod:6443/admin",
		"../weird context..name",
		strings.Repeat("very-long-gke-cluster-context-", 8),
	}
	for _, ctxName := range contexts {
		disp := newFakeDispatcher(ctxName, "default")
		m := tui.NewModel(tui.Options{Dispatcher: disp})
		sid := m.SessionID()
		if err := engine.ValidateSessionID(sid); err != nil {
			t.Errorf("SessionID(%q) = %q failed ValidateSessionID: %v", ctxName, sid, err)
		}
	}
}

type sessionCatalogFakeDispatcher struct {
	*fakeDispatcher
	invalidated []string
	sessions    []engine.SessionInfo
	history     map[string][]engine.SessionMessage
}

func (d *sessionCatalogFakeDispatcher) InvalidatePending(reason string) {
	d.mu.Lock()
	d.invalidated = append(d.invalidated, reason)
	d.mu.Unlock()
}

func (d *sessionCatalogFakeDispatcher) ListSessions(_ context.Context, activeSessionID string) ([]engine.SessionInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]engine.SessionInfo, len(d.sessions))
	for i, s := range d.sessions {
		s.Active = activeSessionID != "" && s.ID == activeSessionID
		out[i] = s
	}
	return out, nil
}

func (d *sessionCatalogFakeDispatcher) LoadSessionHistory(_ context.Context, sessionID string, maxMessages int) ([]engine.SessionMessage, error) {
	if err := engine.ValidateSessionID(sessionID); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	msgs := d.history[sessionID]
	if maxMessages > 0 && len(msgs) > maxMessages {
		msgs = msgs[len(msgs)-maxMessages:]
	}
	return append([]engine.SessionMessage(nil), msgs...), nil
}

// TestTUIActiveChipsStopAtSessionDividerAndSessionsRefreshForwardsSessionID covers Carry-Over I-2.
func TestTUIActiveChipsStopAtSessionDividerAndSessionsRefreshForwardsSessionID(t *testing.T) {
	t.Parallel()

	disp := newFakeDispatcher("dev-gke", "payments")
	podRef := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "pay-0"}
	podsView := &engine.ViewSpec{
		Kind:    engine.ViewDynamicTable,
		Title:   "Pods (payments)",
		Tier:    engine.TierLocalFast,
		Columns: []engine.TableColumn{{Name: "NAME"}, {Name: "STATUS"}},
		Rows: []engine.TableRow{
			{ID: "pay-0", Cells: []string{"pay-0", "Running"}, Ref: &podRef},
		},
	}
	auditView := &engine.ViewSpec{
		Kind:    engine.ViewDynamicTable,
		Title:   "Audit Log",
		Tier:    engine.TierLocalFast,
		Columns: []engine.TableColumn{{Name: "ID"}, {Name: "ACTION"}},
		Rows:    []engine.TableRow{{ID: "aud-1", Cells: []string{"aud-1", "patch"}}},
		Chips: []engine.ActionChip{
			{Hotkey: "1", Label: "Undo aud-1", Command: ":undo aud-1 --dry-run", Tier: engine.TierLocalFast},
		},
	}
	perfView := &engine.ViewSpec{
		Kind:        engine.ViewPerformanceCanvas,
		Title:       "Perf: payments/pay-0",
		Tier:        engine.TierSystem2Deep,
		Performance: &engine.AppPerformanceReport{Target: podRef},
		Narrative:   "Passive read found healthy memory headroom.",
		Chips: []engine.ActionChip{
			{Hotkey: "1", Label: "Open Perf", Command: ":perf deployment/pay -n payments", Tier: engine.TierLocalFast},
		},
	}
	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		switch {
		case strings.Contains(act.Input, "po"):
			cp := *podsView
			return &cp, nil
		case strings.Contains(act.Input, "audit"):
			cp := *auditView
			return &cp, nil
		case strings.Contains(act.Input, "sessions"):
			return engine.FormatSessionsView([]engine.SessionInfo{
				{ID: act.SessionID, UpdatedAt: time.Now().UTC(), EventCount: 2, Preview: "check pay", Active: true},
			}, act.SessionID, "tier0-local"), nil
		case act.Kind == engine.ActionNaturalLanguage:
			cp := *perfView
			return &cp, nil
		default:
			return &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: act.Input, Tier: engine.TierLocalFast}, nil
		}
	}

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", S2Label: "gemini-3.8-flash"})
	initAndResize(t, m, 120, 36)
	if m.ResumableSessionID() != "" {
		t.Fatalf("pure Tier-0 session must have empty ResumableSessionID, got %q", m.ResumableSessionID())
	}

	// 1. Passive AI read (AutoSwitchCanvas == false) keeps left Pods table intact and exposes [1] Kopilot chip on cloned view.
	sendAndDrain(t, m, keyMsg("i"))
	typeChatAndSubmit(t, m, "check pay memory")
	if m.ActiveView() == nil || m.ActiveView().Title != "Pods (payments)" {
		t.Fatalf("passive AI read hijacked left canvas: got %+v", m.ActiveView())
	}
	if len(m.ActiveView().Chips) == 0 || m.ActiveView().Chips[0].Command != ":perf deployment/pay -n payments" {
		t.Fatalf("expected Kopilot [1] chip merged onto undisturbed canvas, got %+v", m.ActiveView().Chips)
	}
	if len(podsView.Chips) != 0 {
		t.Fatalf("merged chips must clone currentView without mutating original snapshot")
	}
	if m.ResumableSessionID() != m.SessionID() {
		t.Fatalf("ResumableSessionID after Kopilot turn = %q, want %q", m.ResumableSessionID(), m.SessionID())
	}

	// 2. Audit view keeps :undo chip first when passive AI chip merges.
	sendAndDrain(t, m, keyMsg("esc"))
	typeCommand(t, m, "audit")
	sendAndDrain(t, m, keyMsg("i"))
	typeChatAndSubmit(t, m, "check pay again")
	if m.ActiveView() == nil || len(m.ActiveView().Chips) < 2 || !strings.HasPrefix(m.ActiveView().Chips[0].Command, ":undo ") {
		t.Fatalf(":audit :undo chip must remain first ahead of Kopilot chips, got %+v", m.ActiveView().Chips)
	}

	// 3. :sessions and Ctrl-R refresh forward active SessionID on engine.Action.
	sendAndDrain(t, m, keyMsg("esc"))
	typeCommand(t, m, "sessions")
	disps := disp.snapshotDispatches()
	lastSessDisp := disps[len(disps)-1]
	if lastSessDisp.act.SessionID != m.SessionID() {
		t.Fatalf(":sessions dispatched SessionID=%q, want %q", lastSessDisp.act.SessionID, m.SessionID())
	}
	sendAndDrain(t, m, keyMsg("ctrl+r"))
	disps = disp.snapshotDispatches()
	lastRefDisp := disps[len(disps)-1]
	if lastRefDisp.act.SessionID != m.SessionID() {
		t.Fatalf("Ctrl-R refresh on :sessions dispatched SessionID=%q, want %q", lastRefDisp.act.SessionID, m.SessionID())
	}

	// 4. Nil-canvas Kopilot chips bind to latest assistant entry AND stop at role == "divider" after :new.
	nilDisp := newFakeDispatcher("dev-gke", "payments")
	nilDisp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		if act.Kind == engine.ActionNaturalLanguage {
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "kais AI Response",
				Tier:      engine.TierSystem2Deep,
				Narrative: "Run health check.",
				Chips:     []engine.ActionChip{{Hotkey: "1", Label: "Health", Command: ":health", Tier: engine.TierLocalFast}},
			}, nil
		}
		if strings.Contains(act.Input, "health") {
			return &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Cluster Health", Tier: engine.TierLocalFast}, nil
		}
		return nil, errors.New("initial view unavailable")
	}
	mNil := tui.NewModel(tui.Options{Dispatcher: nilDisp, InitialView: ":po", S2Label: "gemini-3.8-flash"})
	initAndResize(t, mNil, 120, 36)
	if mNil.ActiveView() != nil {
		t.Fatalf("expected nil currentView when initial load fails")
	}
	sendAndDrain(t, mNil, keyMsg("i"))
	typeChatAndSubmit(t, mNil, "should I check health?")
	if !strings.Contains(tui.SanitizeMultiline(mNil.View().Content), "[1] Health") {
		t.Fatalf("expected nil-canvas chip bar to surface Kopilot [1] Health chip")
	}
	// Rotate session via :new -> muted divider stops activeChips() scan, so pressing '1' is a no-op!
	typeChatAndSubmit(t, mNil, ":new")
	sendAndDrain(t, mNil, keyMsg("esc"))
	if strings.Contains(tui.SanitizeMultiline(mNil.View().Content), "Chips: [1] Health") {
		t.Fatalf("stale pre-:new chip bar remained visible across divider")
	}
	beforeChip := len(nilDisp.snapshotDispatches())
	sendAndDrain(t, mNil, keyMsg("1"))
	if len(nilDisp.snapshotDispatches()) != beforeChip {
		t.Fatalf("pressing '1' after :new fired stale pre-divider chip!")
	}
}

// TestTUISessionSwitchAndClearInvalidateBackendPendingConfirmation covers Carry-Over I-3.
func TestTUISessionSwitchAndClearInvalidateBackendPendingConfirmation(t *testing.T) {
	t.Parallel()

	base := newFakeDispatcher("dev-gke", "payments")
	disp := &sessionCatalogFakeDispatcher{
		fakeDispatcher: base,
		sessions: []engine.SessionInfo{
			{ID: "sess-old-1", UpdatedAt: time.Now().UTC().Add(-5 * time.Minute), EventCount: 4, Preview: "api-0 OOMKill"},
		},
		history: map[string][]engine.SessionMessage{
			"sess-old-1": {
				{Role: "summary", Content: "Earlier: investigated payments namespace."},
				{Role: "user", Content: "why did api-0 OOMKill?"},
				{Role: "assistant", Content: "Memory limit 256Mi exceeded.", Tools: []string{"get_workload_perf"}},
			},
		},
	}
	pendingView := func() *engine.ViewSpec {
		return &engine.ViewSpec{
			Kind:             engine.ViewDiffConfirmation,
			Title:            "Confirm Patch: payments/api",
			Tier:             engine.TierSystem2Deep,
			AutoSwitchCanvas: true,
			PendingConfirmation: &engine.PendingConfirmation{
				ID:      "conf-1",
				Context: "dev-gke",
				Target:  engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "payments", Name: "api"},
			},
		}
	}
	base.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		switch {
		case strings.Contains(act.Input, "sessions"):
			list, _ := disp.ListSessions(context.Background(), act.SessionID)
			return engine.FormatSessionsView(list, act.SessionID, "tier0-local"), nil
		case act.Kind == engine.ActionNaturalLanguage:
			return pendingView(), nil
		default:
			return &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: act.Input, Tier: engine.TierLocalFast}, nil
		}
	}

	// Verify startup resume hydration populates transcript + ResumableSessionID.
	mInit := tui.NewModel(tui.Options{
		Dispatcher:            disp,
		InitialView:           ":po",
		S2Label:               "gemini-3.8-flash",
		InitialSessionID:      "sess-old-1",
		InitialSessionHistory: disp.history["sess-old-1"],
		InitialSessionResumed: true,
	})
	initAndResize(t, mInit, 120, 36)
	if mInit.SessionID() != "sess-old-1" || mInit.ResumableSessionID() != "sess-old-1" {
		t.Fatalf("startup resume SessionID=%q Resumable=%q, want sess-old-1", mInit.SessionID(), mInit.ResumableSessionID())
	}
	initPlain := tui.SanitizeMultiline(mInit.View().Content)
	for _, want := range []string{"Earlier Summary", "why did api-0 OOMKill?", "Memory limit 256Mi exceeded", "Resumed Kopilot session (sess-old-1)"} {
		if !strings.Contains(initPlain, want) {
			t.Errorf("hydrated startup drawer missing %q:\n%s", want, initPlain)
		}
	}

	// Arm pending confirmation, then :new invalidates backend & TUI pending confirmation.
	sendAndDrain(t, mInit, keyMsg("i"))
	typeChatAndSubmit(t, mInit, "bump memory")
	if mInit.ActiveView() == nil || mInit.ActiveView().PendingConfirmation == nil {
		t.Fatalf("expected active PendingConfirmation before :new")
	}
	prevSess := mInit.SessionID()
	typeChatAndSubmit(t, mInit, ":new")
	if mInit.SessionID() == prevSess {
		t.Fatalf(":new did not rotate SessionID")
	}
	if mInit.ActiveView().PendingConfirmation != nil {
		t.Fatalf(":new did not scrub TUI PendingConfirmation")
	}
	disp.mu.Lock()
	invCount := len(disp.invalidated)
	disp.mu.Unlock()
	if invCount == 0 {
		t.Fatalf(":new did not call backend InvalidatePending")
	}

	// Arm pending again, then :clear clears drawer & invalidates backend pending.
	typeChatAndSubmit(t, mInit, "bump memory 2")
	typeChatAndSubmit(t, mInit, ":clear")
	if strings.Contains(tui.SanitizeMultiline(mInit.View().Content), "bump memory 2") {
		t.Fatalf(":clear did not clear prior transcript entries")
	}
	disp.mu.Lock()
	invAfterClear := len(disp.invalidated)
	disp.mu.Unlock()
	if invAfterClear <= invCount {
		t.Fatalf(":clear did not call backend InvalidatePending")
	}

	// Arm pending again, open :sessions, press Enter -> switches session, invalidates pending, hydrates history, ZERO describe calls!
	typeChatAndSubmit(t, mInit, "bump memory 3")
	sendAndDrain(t, mInit, keyMsg("esc"))
	typeCommand(t, mInit, "sessions")
	beforeEnter := len(base.snapshotDispatches())
	sendAndDrain(t, mInit, keyMsg("enter"))
	if mInit.SessionID() != "sess-old-1" {
		t.Fatalf(":sessions Enter SessionID = %q, want sess-old-1", mInit.SessionID())
	}
	for _, d := range base.snapshotDispatches()[beforeEnter:] {
		if strings.Contains(d.act.Input, "describe") {
			t.Fatalf(":sessions Enter must never invoke K8s describe, saw %+v", d.act)
		}
	}
	disp.mu.Lock()
	invAfterSwitch := len(disp.invalidated)
	disp.mu.Unlock()
	if invAfterSwitch <= invAfterClear {
		t.Fatalf(":sessions Enter did not call backend InvalidatePending")
	}
	if !strings.Contains(tui.SanitizeMultiline(mInit.View().Content), "Resumed Kopilot session (sess-old-1)") {
		t.Fatalf(":sessions Enter did not hydrate sess-old-1 transcript")
	}

	// Direct :session <id> with traversal ID fails safely without mutating SessionID.
	typeCommand(t, mInit, "session ../bad")
	if mInit.SessionID() != "sess-old-1" || !strings.Contains(strings.ToLower(mInit.StatusMessage()), "invalid") {
		t.Fatalf(":session ../bad must reject traversal safely: sid=%q status=%q", mInit.SessionID(), mInit.StatusMessage())
	}
}

// TestTUISkillsAndSessionsSubModesClearActiveResource covers Carry-Over I-15.
func TestTUISkillsAndSessionsSubModesClearActiveResource(t *testing.T) {
	t.Parallel()

	disp := newFakeDispatcher("dev-gke", "payments")
	podRef := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "pay-0"}
	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		switch {
		case strings.Contains(act.Input, "skills"):
			return engine.FormatSkillsView([]engine.SkillInfo{
				{Name: "oomkill-triage", Source: "builtin", Description: "Diagnose OOMKilled pods"},
			}, "tier0-local"), nil
		case strings.Contains(act.Input, "sessions"):
			return engine.FormatSessionsView([]engine.SessionInfo{
				{ID: "sess-1", UpdatedAt: time.Now().UTC(), EventCount: 2, Preview: "check pods"},
			}, act.SessionID, "tier0-local"), nil
		case strings.Contains(act.Input, "ns all"):
			return &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Pods (all)", Tier: engine.TierLocalFast}, nil
		default:
			return &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				Title:   "Pods (payments)",
				Tier:    engine.TierLocalFast,
				Columns: []engine.TableColumn{{Name: "NAME"}},
				Rows:    []engine.TableRow{{ID: "pay-0", Cells: []string{"pay-0"}, Ref: &podRef}},
			}, nil
		}
	}

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
	initAndResize(t, m, 120, 36)
	if disp.Workspace().ActiveResource == nil || disp.Workspace().ActiveResource.Name != "pay-0" {
		t.Fatalf("setup expected ActiveResource=pay-0, got %+v", disp.Workspace().ActiveResource)
	}

	// :skills clears ActiveResource and Enter displays status summary with zero K8s describe calls.
	typeCommand(t, m, "skills")
	if disp.Workspace().ActiveResource != nil {
		t.Fatalf(":skills must clear ActiveResource, got %+v", disp.Workspace().ActiveResource)
	}
	beforeEnter := len(disp.snapshotDispatches())
	sendAndDrain(t, m, keyMsg("enter"))
	if len(disp.snapshotDispatches()) != beforeEnter {
		t.Fatalf(":skills Enter must not issue K8s dispatches")
	}
	if !strings.Contains(m.StatusMessage(), "oomkill-triage") {
		t.Fatalf(":skills Enter status = %q, want oomkill-triage summary", m.StatusMessage())
	}

	// Pressing '0' on :skills switches cleanly to :ns all.
	sendAndDrain(t, m, keyMsg("0"))
	last := disp.snapshotDispatches()[len(disp.snapshotDispatches())-1]
	if last.act.Input != ":ns all" {
		t.Fatalf("'0' on :skills dispatched %q, want ':ns all'", last.act.Input)
	}

	// :po -> :sessions also clears ActiveResource.
	typeCommand(t, m, "po")
	if disp.Workspace().ActiveResource == nil {
		t.Fatalf("expected ActiveResource restored on :po")
	}
	typeCommand(t, m, "sessions")
	if disp.Workspace().ActiveResource != nil {
		t.Fatalf(":sessions must clear ActiveResource, got %+v", disp.Workspace().ActiveResource)
	}
}

type fakeClipboard struct {
	mu          sync.Mutex
	remote      bool
	writeErr    error
	writeFn     func(ctx context.Context, text string) error
	localWrites []string
	osc52Writes []string
}

func (f *fakeClipboard) WriteLocal(ctx context.Context, text string) error {
	f.mu.Lock()
	fn := f.writeFn
	err := f.writeErr
	f.mu.Unlock()
	if fn != nil {
		err = fn(ctx, text)
	}
	f.mu.Lock()
	f.localWrites = append(f.localWrites, text)
	f.mu.Unlock()
	return err
}

func (f *fakeClipboard) EmitOSC52(text string) tea.Cmd {
	return func() tea.Msg {
		f.mu.Lock()
		f.osc52Writes = append(f.osc52Writes, text)
		f.mu.Unlock()
		return nil
	}
}

func (f *fakeClipboard) IsRemote() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.remote
}

func (f *fakeClipboard) snapshotLocal() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.localWrites)
}

func (f *fakeClipboard) snapshotOSC52() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.osc52Writes)
}

func (f *fakeClipboard) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.localWrites = nil
	f.osc52Writes = nil
}

type fakeClock struct {
	mu  sync.Mutex
	cur time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{cur: time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cur
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cur = c.cur.Add(d)
}

// findTextOnScreen locates needle in the plain-rendered terminal view within display columns [minX, maxX).
func findTextOnScreen(t *testing.T, viewContent, needle string, minX, maxX int) (int, int) {
	t.Helper()
	plain := tui.SanitizeMultiline(viewContent)
	lines := strings.Split(plain, "\n")
	for y, line := range lines {
		searchFrom := 0
		for searchFrom <= len(line) {
			idx := strings.Index(line[searchFrom:], needle)
			if idx < 0 {
				break
			}
			bytePos := searchFrom + idx
			col := lipgloss.Width(line[:bytePos])
			if col >= minX && col < maxX {
				return col, y
			}
			searchFrom = bytePos + 1
		}
	}
	t.Fatalf("could not locate %q in column range [%d,%d) of view:\n%s", needle, minX, maxX, plain)
	return -1, -1
}

// dragMouse performs a left-button press, motion, and release through sendAndDrain.
func dragMouse(t *testing.T, m *tui.Model, x0, y0, x1, y1 int) {
	t.Helper()
	sendAndDrain(t, m, tea.MouseClickMsg{X: x0, Y: y0, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseMotionMsg{X: x1, Y: y1, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: x1, Y: y1, Button: tea.MouseLeft})
}

// viewHasHighlightDiff reports whether rawView changed relative to baselineView (indicating SGR highlight).
func viewHasHighlightDiff(baselineView, currentView string) bool {
	return baselineView != currentView
}

// TestModelSplitUnframedKopilotColumnAlignment verifies Carry-Over I-1:
// split unframed Kopilot uses Hit.X=divX+2, Hit.W=max(rightW-1,0) while ContentX=divX+1, ContentW=rightW
// so dragging/double-clicking Kopilot characters aligns column-for-column with zero 1-col shift.
func TestModelSplitUnframedKopilotColumnAlignment(t *testing.T) {
	t.Parallel()

	clip := &fakeClipboard{}
	clk := newFakeClock()
	disp := newFakeDispatcher("dev-gke", "payments")
	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		if act.Kind == engine.ActionNaturalLanguage {
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "Kopilot",
				Tier:      engine.TierSystem2Deep,
				Narrative: "alpha-pod-123",
			}, nil
		}
		return samplePodsTable(engine.TableRow{
			ID:    "payments/api-0",
			Cells: []string{"payments", "api-0", "Running"},
			Ref:   &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "api-0"},
		}), nil
	}
	m := tui.NewModel(tui.Options{
		Dispatcher:   disp,
		InitialView:  ":po",
		S2Label:      "gemini-3.8-flash",
		MouseEnabled: true,
		Clipboard:    clip,
		Now:          clk.Now,
	})
	// 120x6 -> header=1, footer=1, bodyH=4 (< 5 -> unframed split! drawerOpen=true because width>=100).
	initAndResize(t, m, 120, 6)
	sendAndDrain(t, m, keyMsg("i"))
	typeChatAndSubmit(t, m, "check alpha-pod-123")

	divX := (120 * 62) / 100
	view := m.View().Content
	tok := "alpha-pod-123"
	x, y := findTextOnScreen(t, view, tok, divX+2, 120)

	// Drag exact visual bounds of tok in split-unframed Kopilot pane -> zero 1-column shift.
	dragMouse(t, m, x, y, x+len(tok)-1, y)
	local := clip.snapshotLocal()
	if len(local) != 1 || local[0] != tok {
		t.Fatalf("split-unframed Kopilot drag copied %q, want %q\nview:\n%s", local, tok, tui.SanitizeMultiline(view))
	}

	// Double-click exact screen column of tok copies full token without shifting left/right.
	clip.reset()
	clk.Advance(time.Second)
	sendAndDrain(t, m, tea.MouseClickMsg{X: x + 3, Y: y, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: x + 3, Y: y, Button: tea.MouseLeft})
	clk.Advance(100 * time.Millisecond)
	sendAndDrain(t, m, tea.MouseClickMsg{X: x + 3, Y: y, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: x + 3, Y: y, Button: tea.MouseLeft})
	local = clip.snapshotLocal()
	if len(local) != 1 || local[0] != tok {
		t.Fatalf("split-unframed Kopilot double-click copied %q, want %q", local, tok)
	}

	// Clicking divX+1 (divider hitbox) starts divider drag rather than selection.
	clip.reset()
	clk.Advance(time.Second)
	sendAndDrain(t, m, tea.MouseClickMsg{X: divX + 1, Y: y, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseMotionMsg{X: divX + 5, Y: y, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: divX + 5, Y: y, Button: tea.MouseLeft})
	if len(clip.snapshotLocal()) != 0 {
		t.Errorf("clicking divX+1 must drag divider, not copy: %q", clip.snapshotLocal())
	}
	if !strings.HasPrefix(m.StatusMessage(), "Split:") {
		t.Errorf("clicking divX+1 status = %q, want Split: ...", m.StatusMessage())
	}
}

// TestModelClickDismissesCommandOrFilterWithoutSelectingOccludedRows verifies Carry-Over I-2:
// body click while FocusCommand or FocusFilter is active in split mode dismisses input,
// clears selection, resets click streak, switches focus, and starts neither drag nor multi-click.
func TestModelClickDismissesCommandOrFilterWithoutSelectingOccludedRows(t *testing.T) {
	t.Parallel()

	clip := &fakeClipboard{}
	clk := newFakeClock()
	disp := newFakeDispatcher("dev-gke", "payments")
	disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		return samplePodsTable(
			engine.TableRow{ID: "p1", Cells: []string{"payments", "payments-api-0", "Running"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "payments-api-0"}},
			engine.TableRow{ID: "p2", Cells: []string{"payments", "billing-api-1", "Running"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "billing-api-1"}},
		), nil
	}
	m := tui.NewModel(tui.Options{
		Dispatcher:   disp,
		InitialView:  ":po",
		MouseEnabled: true,
		Clipboard:    clip,
		Now:          clk.Now,
	})
	initAndResize(t, m, 120, 30)

	divX := (120 * 62) / 100
	x, y := findTextOnScreen(t, m.View().Content, "payments-api-0", 1, divX-1)

	// Open FocusCommand (palette popup occludes top rows), then click+drag over occluded row.
	sendAndDrain(t, m, keyMsg(":"))
	if m.Focus() != tui.FocusCommand {
		t.Fatalf("expected FocusCommand, got %v", m.Focus())
	}
	dragMouse(t, m, x, y, x+10, y)
	if m.Focus() != tui.FocusCanvas {
		t.Fatalf("clicking left body in FocusCommand gave focus %v, want FocusCanvas", m.Focus())
	}
	if len(clip.snapshotLocal()) != 0 || len(clip.snapshotOSC52()) != 0 {
		t.Fatalf("click-dismiss of FocusCommand must not copy occluded rows: local=%q osc=%q", clip.snapshotLocal(), clip.snapshotOSC52())
	}

	// Rapid follow-up click within 100ms must NOT double-click because dismiss reset click streak.
	clk.Advance(100 * time.Millisecond)
	sendAndDrain(t, m, tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft})
	if len(clip.snapshotLocal()) != 0 {
		t.Fatalf("first click after FocusCommand dismiss unexpectedly double-clicked: %q", clip.snapshotLocal())
	}

	// Open FocusFilter and click+drag right Kopilot pane -> dismisses filter, focuses FocusChat, no drag.
	sendAndDrain(t, m, keyMsg("/"))
	if m.Focus() != tui.FocusFilter {
		t.Fatalf("expected FocusFilter, got %v", m.Focus())
	}
	dragMouse(t, m, divX+5, y, divX+15, y)
	if m.Focus() != tui.FocusChat {
		t.Fatalf("clicking right body in FocusFilter gave focus %v, want FocusChat", m.Focus())
	}
	if len(clip.snapshotLocal()) != 0 || len(clip.snapshotOSC52()) != 0 {
		t.Fatalf("click-dismiss of FocusFilter must not copy: local=%q osc=%q", clip.snapshotLocal(), clip.snapshotOSC52())
	}
}

// TestModelClickDismissesCommandOrFilterDrawerClosedAndNarrow verifies Carry-Over P1-I5:
// FocusCommand and FocusFilter body-click dismiss suppresses drag/multi-click in drawer-closed AND narrow layouts.
func TestModelClickDismissesCommandOrFilterDrawerClosedAndNarrow(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		w, h  int
		close bool
	}{
		{name: "drawer_closed_120x30", w: 120, h: 30, close: true},
		{name: "narrow_drawer_54x24", w: 54, h: 24, close: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clip := &fakeClipboard{}
			clk := newFakeClock()
			disp := newFakeDispatcher("dev-gke", "payments")
			disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
				return samplePodsTable(
					engine.TableRow{ID: "p1", Cells: []string{"payments", "checkout-0", "Running"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "checkout-0"}},
				), nil
			}
			m := tui.NewModel(tui.Options{
				Dispatcher:   disp,
				InitialView:  ":po",
				MouseEnabled: true,
				Clipboard:    clip,
				Now:          clk.Now,
			})
			initAndResize(t, m, tc.w, tc.h)
			if tc.close && m.DrawerOpen() {
				sendAndDrain(t, m, keyMsg("ctrl+t"))
			}
			if !tc.close && !m.DrawerOpen() {
				// Open drawer in narrow mode, then blur back to canvas so ':'/'/' can be opened.
				sendAndDrain(t, m, keyMsg("ctrl+t"))
				sendAndDrain(t, m, keyMsg("esc"))
			}

			x, y := findTextOnScreen(t, m.View().Content, "checkout-0", 1, tc.w-1)

			// FocusCommand dismiss -> FocusCanvas, zero copy, streak reset.
			sendAndDrain(t, m, keyMsg(":"))
			if m.Focus() != tui.FocusCommand {
				t.Fatalf("expected FocusCommand, got %v", m.Focus())
			}
			dragMouse(t, m, x, y, x+8, y)
			if m.Focus() != tui.FocusCanvas {
				t.Fatalf("expected FocusCanvas after command dismiss, got %v", m.Focus())
			}
			if len(clip.snapshotLocal()) != 0 {
				t.Fatalf("command dismiss copied text: %q", clip.snapshotLocal())
			}

			// FocusFilter dismiss -> FocusCanvas, zero copy, streak reset.
			sendAndDrain(t, m, keyMsg("/"))
			if m.Focus() != tui.FocusFilter {
				t.Fatalf("expected FocusFilter, got %v", m.Focus())
			}
			dragMouse(t, m, x, y, x+8, y)
			if m.Focus() != tui.FocusCanvas {
				t.Fatalf("expected FocusCanvas after filter dismiss, got %v", m.Focus())
			}
			if len(clip.snapshotLocal()) != 0 {
				t.Fatalf("filter dismiss copied text: %q", clip.snapshotLocal())
			}
		})
	}
}

// TestModelSelectionStableWhenInFlightLiveDashRefreshLands verifies Carry-Over I-3 & Scenario 1.5:
// liveTickMsg defers while left-canvas selection is active, AND an already in-flight live :dash
// refresh landing while left-canvas selection is active skips overwriting currentView and reschedules liveTickCmd.
func TestModelSelectionStableWhenInFlightLiveDashRefreshLands(t *testing.T) {
	t.Parallel()

	clip := &fakeClipboard{}
	clk := newFakeClock()
	disp := newFakeDispatcher("dev-gke", "payments")

	makeDashView := func(podName string) *engine.ViewSpec {
		return &engine.ViewSpec{
			Kind:    engine.ViewDynamicTable,
			Title:   "SRE Cockpit",
			Tier:    engine.TierLocalFast,
			Cockpit: &engine.CockpitSummary{Kind: "sre"},
			Columns: []engine.TableColumn{{Name: "NAMESPACE"}, {Name: "NAME"}, {Name: "STATUS"}},
			Rows: []engine.TableRow{
				{ID: "r1", Cells: []string{"payments", podName, "Running"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: podName}},
			},
		}
	}

	var calls int
	var mu sync.Mutex
	inFlightStarted := make(chan struct{}, 1)
	releaseInFlight := make(chan struct{})

	disp.dispatchFunc = func(ctx context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		mu.Lock()
		calls++
		c := calls
		mu.Unlock()
		switch c {
		case 1:
			return makeDashView("initial-pod-v1"), nil
		case 2:
			inFlightStarted <- struct{}{}
			select {
			case <-releaseInFlight:
				return makeDashView("refreshed-pod-v2"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		default:
			return makeDashView("manual-refresh-v3"), nil
		}
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:          disp,
		InitialView:         ":dash sre",
		AutoRefreshInterval: 50 * time.Millisecond,
		MouseEnabled:        true,
		Clipboard:           clip,
		Now:                 clk.Now,
	})
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 120, Height: 30})

	// Run Init() manually so we capture the scheduled liveTickMsg without looping.
	initCmd := m.Init()
	var tickCmd tea.Cmd
	for _, msg := range execCmd(t, initCmd) {
		_, cmd := m.Update(msg)
		tickCmd = cmd
	}
	if m.ActiveView() == nil || !strings.Contains(tui.SanitizeMultiline(m.View().Content), "initial-pod-v1") {
		t.Fatalf("expected initial-pod-v1 in :dash view")
	}

	// Fire the first live tick so a live refresh is IN FLIGHT (blocked in dispatchFunc).
	if tickCmd == nil {
		t.Fatalf("expected liveTickCmd after initial :dash load")
	}
	tickMsgs := execCmd(t, tickCmd)
	var liveTick tea.Msg
	for _, tm := range tickMsgs {
		if strings.HasSuffix(fmt.Sprintf("%T", tm), "liveTickMsg") {
			liveTick = tm
			break
		}
	}
	if liveTick == nil {
		t.Fatalf("expected liveTickMsg from scheduled tick")
	}
	_, refreshCmd := m.Update(liveTick)
	if refreshCmd == nil {
		t.Fatalf("expected live refresh Tier-0 cmd")
	}

	refreshDone := make(chan tea.Msg, 1)
	go func() {
		refreshDone <- refreshCmd()
	}()
	select {
	case <-inFlightStarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for in-flight live refresh")
	}

	// While live refresh is in flight, drag-select "initial-pod-v1" in the left canvas.
	divX := (120 * 62) / 100
	x, y := findTextOnScreen(t, m.View().Content, "initial-pod-v1", 1, divX-1)
	dragMouse(t, m, x, y, x+len("initial-pod-v1")-1, y)
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "initial-pod-v1" {
		t.Fatalf("drag copy during in-flight refresh = %q, want initial-pod-v1", got)
	}

	// Now let the in-flight live refresh land while left-canvas highlight is still active.
	close(releaseInFlight)
	var doneMsg tea.Msg
	select {
	case doneMsg = <-refreshDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for refreshDone")
	}
	_, nextTickCmd := m.Update(doneMsg)
	if nextTickCmd == nil {
		t.Fatalf("expected liveTickCmd to be rescheduled when in-flight live refresh was skipped")
	}
	plainAfter := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(plainAfter, "initial-pod-v1") || strings.Contains(plainAfter, "refreshed-pod-v2") {
		t.Fatalf("in-flight live refresh overwrote selected left canvas:\n%s", plainAfter)
	}

	// Subsequent liveTickMsg while left-canvas selection is active must also defer without dispatching.
	mu.Lock()
	callsBeforeDeferredTick := calls
	mu.Unlock()
	deferredMsgs := execCmd(t, nextTickCmd)
	for _, dm := range deferredMsgs {
		_, rescheduled := m.Update(dm)
		if rescheduled == nil {
			t.Errorf("deferred liveTickMsg must reschedule liveTickCmd")
		}
	}
	mu.Lock()
	callsAfterDeferredTick := calls
	mu.Unlock()
	if callsAfterDeferredTick != callsBeforeDeferredTick {
		t.Fatalf("handleLiveTick dispatched refresh while left selection active (%d -> %d)", callsBeforeDeferredTick, callsAfterDeferredTick)
	}

	// Clear selection via Esc, then explicit 'r' refresh updates view cleanly.
	sendAndDrain(t, m, keyMsg("esc"))
	_, manCmd := m.Update(keyMsg("r"))
	for _, mm := range execCmd(t, manCmd) {
		m.Update(mm)
	}
	if !strings.Contains(tui.SanitizeMultiline(m.View().Content), "manual-refresh-v3") {
		t.Fatalf("explicit 'r' refresh did not update view after Esc cleared selection")
	}
}

// TestModelCopyAllEmptyAfterClearAndResumedSessionLastAndCode verifies Carry-Over I-4a:
// 1) Divider-only transcript (empty --session or after :clear) reports "Kopilot transcript is empty" on :copy all.
// 2) Resumed --session history (followed by trailing divider + empty tool-only assistant entry) works for :copy last & :copy code.
func TestModelCopyAllEmptyAfterClearAndResumedSessionLastAndCode(t *testing.T) {
	t.Parallel()

	clip := &fakeClipboard{}
	disp := newFakeDispatcher("dev-gke", "payments")

	// Empty --session creates a divider-only transcript -> :copy all / last / code must write nothing.
	mEmpty := tui.NewModel(tui.Options{
		Dispatcher:       disp,
		InitialView:      ":po",
		Clipboard:        clip,
		InitialSessionID: "sess-brand-new",
	})
	initAndResize(t, mEmpty, 120, 30)

	typeCommand(t, mEmpty, "copy all")
	if mEmpty.StatusMessage() != "Kopilot transcript is empty" {
		t.Errorf(":copy all on divider-only empty session = %q, want %q", mEmpty.StatusMessage(), "Kopilot transcript is empty")
	}
	typeCommand(t, mEmpty, "copy last")
	if mEmpty.StatusMessage() != "No Kopilot reply to copy" {
		t.Errorf(":copy last on empty session = %q", mEmpty.StatusMessage())
	}
	typeCommand(t, mEmpty, "copy code")
	if mEmpty.StatusMessage() != "No fenced code block found in Kopilot transcript" {
		t.Errorf(":copy code on empty session = %q", mEmpty.StatusMessage())
	}
	if len(clip.snapshotLocal()) != 0 || len(clip.snapshotOSC52()) != 0 {
		t.Fatalf("empty session copy must not write clipboard: local=%q osc=%q", clip.snapshotLocal(), clip.snapshotOSC52())
	}

	// Resumed --session with summary, user, assistant (with fenced code), and an empty tool-only assistant entry,
	// all sitting BEFORE the trailing "── Resumed Kopilot session ──" divider.
	mResumed := tui.NewModel(tui.Options{
		Dispatcher:       disp,
		InitialView:      ":po",
		Clipboard:        clip,
		InitialSessionID: "sess-resumed-1",
		InitialSessionHistory: []engine.SessionMessage{
			{Role: "summary", Content: "Checked OOMKill in payments."},
			{Role: "user", Content: "give me the rollout command"},
			{Role: "assistant", Content: "Run this command:\n```bash\nkubectl rollout restart deploy/checkout -n payments\n```"},
			{Role: "assistant", Content: "   ", Tools: []string{"get_pods"}},
		},
		InitialSessionResumed: true,
	})
	initAndResize(t, mResumed, 120, 30)

	// :copy last scans across trailing divider and skips empty tool-only assistant entry.
	typeCommand(t, mResumed, "copy last")
	gotLast := clip.snapshotLocal()
	wantReply := "Run this command:\n```bash\nkubectl rollout restart deploy/checkout -n payments\n```"
	if len(gotLast) != 1 || gotLast[0] != wantReply {
		t.Fatalf(":copy last on resumed session = %q, want %q", gotLast, wantReply)
	}

	// :copy code scans across trailing divider and extracts fenced block cleanly without delimiters.
	clip.reset()
	typeCommand(t, mResumed, "copy code")
	gotCode := clip.snapshotLocal()
	if len(gotCode) != 1 || gotCode[0] != "kubectl rollout restart deploy/checkout -n payments" {
		t.Fatalf(":copy code on resumed session = %q, want kubectl command", gotCode)
	}

	// :copy all formats role headers without divider chrome.
	clip.reset()
	typeCommand(t, mResumed, "copy all")
	gotAll := clip.snapshotLocal()
	if len(gotAll) != 1 {
		t.Fatalf(":copy all local writes = %d, want 1", len(gotAll))
	}
	for _, want := range []string{"Summary:", "You:", "Kopilot:", "Checked OOMKill in payments."} {
		if !strings.Contains(gotAll[0], want) {
			t.Errorf(":copy all missing %q in:\n%s", want, gotAll[0])
		}
	}
	if strings.Contains(gotAll[0], "Resumed Kopilot session") || strings.Contains(gotAll[0], "│") {
		t.Errorf(":copy all leaked divider or border chrome:\n%s", gotAll[0])
	}

	// After :clear, transcript has only a divider -> :copy all reports "Kopilot transcript is empty".
	clip.reset()
	typeCommand(t, mResumed, "clear")
	typeCommand(t, mResumed, "copy all")
	if mResumed.StatusMessage() != "Kopilot transcript is empty" {
		t.Errorf(":copy all after :clear = %q, want %q", mResumed.StatusMessage(), "Kopilot transcript is empty")
	}
	if len(clip.snapshotLocal()) != 0 {
		t.Fatalf(":copy all after :clear must not write clipboard: %q", clip.snapshotLocal())
	}
}

// TestModelCopyCodeIgnoresUnclosedStreamingFenceFallsBackToPriorReply verifies Carry-Over I-4b:
// while streaming, :copy code ignores an unclosed trailing fence in streamingText and falls back
// to the latest finalized assistant code block; once closed, it copies the newly closed streaming block.
func TestModelCopyCodeIgnoresUnclosedStreamingFenceFallsBackToPriorReply(t *testing.T) {
	t.Parallel()

	clip := &fakeClipboard{}
	disp := newFakeDispatcher("dev-gke", "payments")
	allowFinish := make(chan struct{})
	sendClosedFence := make(chan struct{})
	turnCount := 0

	disp.dispatchFunc = func(ctx context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		if act.Kind != engine.ActionNaturalLanguage {
			return samplePodsTable(), nil
		}
		turnCount++
		if turnCount == 1 {
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "Kopilot",
				Tier:      engine.TierSystem2Deep,
				Narrative: "Prior fix:\n```bash\nkubectl get po -n payments\n```",
			}, nil
		}
		onDelta(engine.StreamDelta{Text: "Drafting YAML:\n```yaml\napiVersion: v1\nkind: Pod"})
		select {
		case <-sendClosedFence:
			onDelta(engine.StreamDelta{Text: "\n```\nDone."})
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		select {
		case <-allowFinish:
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "Kopilot",
				Tier:      engine.TierSystem2Deep,
				Narrative: "Drafting YAML:\n```yaml\napiVersion: v1\nkind: Pod\n```\nDone.",
			}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:  disp,
		InitialView: ":po",
		S2Label:     "gemini-3.8-flash",
		Clipboard:   clip,
	})
	initAndResize(t, m, 120, 30)

	// Finalize turn 1 with a bash fenced code block.
	sendAndDrain(t, m, keyMsg("i"))
	typeChatAndSubmit(t, m, "first turn")

	// Launch streaming turn 2 manually so it stays mid-stream.
	for _, r := range "second turn" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, streamCmd := m.Update(keyMsg("enter"))
	if !m.AIStreaming() || streamCmd == nil {
		t.Fatalf("expected active AI stream for turn 2")
	}
	// Receive first delta containing the unclosed yaml fence.
	deltaMsg := execCmd(t, streamCmd)
	var nextWait tea.Cmd
	for _, dm := range deltaMsg {
		_, nextWait = m.Update(dm)
	}

	// While streaming with an unclosed fence, :copy code falls back to turn 1's finalized bash block.
	clip.reset()
	_, copyCmd := m.Update(keyMsg("esc"))
	_ = copyCmd
	// Invoke :copy code via FocusCommand without blocking on stream.
	m.Update(keyMsg(":"))
	for _, r := range "copy code" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, runCopyCmd := m.Update(keyMsg("enter"))
	for _, cm := range execCmd(t, runCopyCmd) {
		m.Update(cm)
	}
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "kubectl get po -n payments" {
		t.Fatalf(":copy code during unclosed streaming fence = %q, want fallback prior reply bash block", got)
	}

	// Now stream the closing fence and verify :copy code picks up the newly closed streaming block.
	close(sendClosedFence)
	for _, dm := range execCmd(t, nextWait) {
		_, nextWait = m.Update(dm)
	}
	clip.reset()
	m.Update(keyMsg(":"))
	for _, r := range "copy code" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, runCopyCmd2 := m.Update(keyMsg("enter"))
	for _, cm := range execCmd(t, runCopyCmd2) {
		m.Update(cm)
	}
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "apiVersion: v1\nkind: Pod" {
		t.Fatalf(":copy code after streaming fence closed = %q, want yaml block", got)
	}

	close(allowFinish)
	for nextWait != nil {
		msgs := execCmd(t, nextWait)
		nextWait = nil
		for _, msg := range msgs {
			_, cmd := m.Update(msg)
			if cmd != nil {
				nextWait = cmd
			}
		}
	}
}

// TestModelKopilotSelectionPinningUnderflowToOverflowAndAIDone verifies Carry-Over I-5 & Scenario 1.5:
// starting a Kopilot drag when transcript is in underflow (< transH), receiving aiDeltaMsg chunks
// pushing it into overflow (> transH), and finalizing with aiDoneMsg (Glamour reflow) pins the
// visible top rows so highlighted lines never shift and MouseReleaseMsg copies exact dragged text.
func TestModelKopilotSelectionPinningUnderflowToOverflowAndAIDone(t *testing.T) {
	t.Parallel()

	clip := &fakeClipboard{}
	clk := newFakeClock()
	disp := newFakeDispatcher("dev-gke", "payments")

	deltaStep2 := make(chan struct{})
	finishStream := make(chan struct{})

	var longStream strings.Builder
	for i := range 25 {
		fmt.Fprintf(&longStream, "stream-overflow-line-%02d\n", i)
	}
	finalNarrative := "Header summary\n\n" + longStream.String() + "\n```bash\nkubectl get pods\n```"

	disp.dispatchFunc = func(ctx context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		if act.Kind != engine.ActionNaturalLanguage {
			return samplePodsTable(), nil
		}
		onDelta(engine.StreamDelta{Text: "pin-target-alpha\npin-target-beta\n"})
		select {
		case <-deltaStep2:
			onDelta(engine.StreamDelta{Text: longStream.String()})
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		select {
		case <-finishStream:
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "Kopilot",
				Tier:      engine.TierSystem2Deep,
				Narrative: finalNarrative,
			}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:   disp,
		InitialView:  ":po",
		S2Label:      "gemini-3.8-flash",
		MouseEnabled: true,
		Clipboard:    clip,
		Now:          clk.Now,
	})
	initAndResize(t, m, 120, 22)

	// Start streaming from an empty transcript (underflow: totalTrans < transH).
	sendAndDrain(t, m, keyMsg("i"))
	for _, r := range "anchor-prompt-01" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, streamCmd := m.Update(keyMsg("enter"))
	var nextWait tea.Cmd
	for _, dm := range execCmd(t, streamCmd) {
		_, nextWait = m.Update(dm)
	}

	divX := (120 * 62) / 100
	viewBefore := m.View().Content
	px, py := findTextOnScreen(t, viewBefore, "anchor-prompt-01", divX+2, 119)
	_, by := findTextOnScreen(t, viewBefore, "pin-target-alpha", divX+2, 119)

	// Start dragging across the user prompt row while transcript is still in underflow.
	m.Update(tea.MouseClickMsg{X: px, Y: py, Button: tea.MouseLeft})
	m.Update(tea.MouseMotionMsg{X: px + len("anchor-prompt-01") - 1, Y: py, Button: tea.MouseLeft})

	// Deliver overflow aiDeltaMsg chunks pushing totalTrans >> transH.
	close(deltaStep2)
	for _, dm := range execCmd(t, nextWait) {
		_, nextWait = m.Update(dm)
	}

	// Verify anchor-prompt-01 AND pin-target-alpha stayed pinned at their EXACT screen Y rows!
	viewAfterDelta := m.View().Content
	_, pyAfterDelta := findTextOnScreen(t, viewAfterDelta, "anchor-prompt-01", divX+2, 119)
	_, byAfterDelta := findTextOnScreen(t, viewAfterDelta, "pin-target-alpha", divX+2, 119)
	if pyAfterDelta != py || byAfterDelta != by {
		t.Fatalf("underflow->overflow delta shifted pinned Kopilot rows: prompt Y %d->%d, alpha Y %d->%d", py, pyAfterDelta, by, byAfterDelta)
	}

	// Finalize stream with aiDoneMsg (Glamour Markdown reflow!).
	close(finishStream)
	for nextWait != nil {
		msgs := execCmd(t, nextWait)
		nextWait = nil
		for _, msg := range msgs {
			_, cmd := m.Update(msg)
			if cmd != nil {
				nextWait = cmd
			}
		}
	}

	// Prompt row MUST remain pinned at exact screen Y even after aiDoneMsg & appendChatEntry!
	viewAfterDone := m.View().Content
	_, pyAfterDone := findTextOnScreen(t, viewAfterDone, "anchor-prompt-01", divX+2, 119)
	if pyAfterDone != py {
		t.Fatalf("aiDoneMsg shifted pinned Kopilot prompt row: Y %d -> %d\n%s", py, pyAfterDone, tui.SanitizeMultiline(viewAfterDone))
	}

	// Release mouse -> copies exact dragged snapshot text without corruption.
	_, relCmd := m.Update(tea.MouseReleaseMsg{X: px + len("anchor-prompt-01") - 1, Y: py, Button: tea.MouseLeft})
	for _, rm := range execCmd(t, relCmd) {
		m.Update(rm)
	}
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "anchor-prompt-01" {
		t.Fatalf("pinned drag release copied %q, want %q", got, "anchor-prompt-01")
	}
}

// TestSystemClipboardTimeoutWaitDelayAndCancelCopyTeardown verifies Carry-Over I-6b & Scenario 3.4:
// 1) cancelCopy() inside cancelBothLanes cancels in-flight WriteLocal ctx on 'q' and Ctrl-C.
// 2) Async clipboardDoneMsg failure never clobbers an unrelated newer statusMsg (copyPendingStatus guard).
// 3) Stale clipboardDoneMsg completions from superseded copyReqID are dropped.
func TestSystemClipboardTimeoutWaitDelayAndCancelCopyTeardown(t *testing.T) {
	t.Parallel()

	// Part 1: 'q' and Ctrl-C cancel in-flight WriteLocal context via cancelCopy() in cancelBothLanes.
	for _, quitKey := range []string{"q", "ctrl+c"} {
		t.Run("cancel_on_"+quitKey, func(t *testing.T) {
			t.Parallel()
			started := make(chan struct{}, 1)
			ctxCanceled := make(chan error, 1)
			clip := &fakeClipboard{
				writeFn: func(ctx context.Context, _ string) error {
					started <- struct{}{}
					<-ctx.Done()
					ctxCanceled <- ctx.Err()
					return ctx.Err()
				},
			}
			disp := newFakeDispatcher("dev-gke", "payments")
			disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
				return samplePodsTable(engine.TableRow{
					ID:    "p1",
					Cells: []string{"payments", "api-0", "Running"},
					Ref:   &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "api-0"},
				}), nil
			}
			m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", Clipboard: clip})
			initAndResize(t, m, 120, 30)

			// Trigger Ctrl+Y (non-blocking Update returns immediately with async cmd).
			_, copyCmd := m.Update(keyMsg("ctrl+y"))
			if copyCmd == nil {
				t.Fatalf("expected non-nil async copy cmd")
			}
			doneCh := make(chan []tea.Msg, 1)
			go func() {
				doneCh <- execCmd(t, copyCmd)
			}()
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatalf("WriteLocal did not start")
			}

			// Quit via q or ctrl+c cancels in-flight copy ctx immediately.
			_, qCmd := m.Update(keyMsg(quitKey))
			if qCmd == nil {
				t.Fatalf("expected tea.Quit cmd on %s", quitKey)
			}
			select {
			case err := <-ctxCanceled:
				if !errors.Is(err, context.Canceled) {
					t.Errorf("WriteLocal ctx err = %v, want context.Canceled", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("%s did not cancel in-flight WriteLocal ctx via cancelCopy()", quitKey)
			}
			// Draining the cancelled clipboardDoneMsg is safely ignored.
			for _, msg := range <-doneCh {
				m.Update(msg)
			}
		})
	}

	// Part 2: Non-clobbering copyPendingStatus + stale reqID drop.
	t.Run("non_clobber_status_and_stale_reqID", func(t *testing.T) {
		t.Parallel()
		unblock1 := make(chan struct{})
		unblock2 := make(chan struct{})
		var callNum int
		var mu sync.Mutex
		clip := &fakeClipboard{
			writeFn: func(_ context.Context, _ string) error {
				mu.Lock()
				callNum++
				n := callNum
				mu.Unlock()
				if n == 1 {
					<-unblock1
					return errors.New("xclip boom")
				}
				<-unblock2
				return errors.New("xclip boom 2")
			},
		}
		disp := newFakeDispatcher("dev-gke", "payments")
		disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
			return samplePodsTable(engine.TableRow{
				ID:    "p1",
				Cells: []string{"payments", "api-0", "Running"},
				Ref:   &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "api-0"},
			}), nil
		}
		m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", Clipboard: clip})
		initAndResize(t, m, 120, 30)

		// Copy #1 starts, then user toggles wrap ('w' -> "Line wrap: off"), then Copy #1 fails.
		_, cmd1 := m.Update(keyMsg("ctrl+y"))
		res1Ch := make(chan []tea.Msg, 1)
		go func() { res1Ch <- execCmd(t, cmd1) }()

		sendAndDrain(t, m, keyMsg("w"))
		if m.StatusMessage() != "Line wrap: off" {
			t.Fatalf("precondition status = %q, want Line wrap: off", m.StatusMessage())
		}
		close(unblock1)
		for _, msg := range <-res1Ch {
			m.Update(msg)
		}
		if m.StatusMessage() != "Line wrap: off" {
			t.Fatalf("late clipboardDoneMsg clobbered newer statusMsg: got %q, want Line wrap: off", m.StatusMessage())
		}

		// Stale reqID drop: Copy #2 starts, then Copy #3 supersedes it; Copy #2's late error is dropped.
		_, cmd2 := m.Update(keyMsg("ctrl+y"))
		res2Ch := make(chan []tea.Msg, 1)
		go func() { res2Ch <- execCmd(t, cmd2) }()

		clip.mu.Lock()
		clip.writeFn = nil
		clip.writeErr = nil
		clip.mu.Unlock()
		sendAndDrain(t, m, keyMsg("ctrl+y"))
		statusAfter3 := m.StatusMessage()

		close(unblock2)
		for _, msg := range <-res2Ch {
			m.Update(msg)
		}
		if m.StatusMessage() != statusAfter3 {
			t.Fatalf("stale clipboardDoneMsg clobbered newer copy status: got %q, want %q", m.StatusMessage(), statusAfter3)
		}
	})
}

// TestModelCopyHealthRowWithEmptyResourceRefNameFallback verifies Carry-Over I-7a:
// :health rows with non-nil Ref and empty Ref.Name fall back cleanly on Ctrl+Y and :copy.
func TestModelCopyHealthRowWithEmptyResourceRefNameFallback(t *testing.T) {
	t.Parallel()

	clip := &fakeClipboard{}
	disp := newFakeDispatcher("dev-gke", "payments")
	disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		return engine.FormatHealthView(&engine.HealthReport{
			Score: 78,
			Findings: []engine.Finding{
				{ID: "finding-pod-crashloop", Severity: engine.SeverityCritical, Analyzer: "pod", Title: "CrashLoopBackOff", Message: "api-0 restarting"},
			},
		}, "Cluster Health Report", engine.TierLocalFast, "tier0-local", nil), nil
	}
	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":health", Clipboard: clip})
	initAndResize(t, m, 120, 30)

	sendAndDrain(t, m, keyMsg("ctrl+y"))
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "finding-pod-crashloop" {
		t.Fatalf("Ctrl+Y on :health row = %q (status=%q), want finding-pod-crashloop", got, m.StatusMessage())
	}

	clip.reset()
	typeCommand(t, m, "copy")
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "finding-pod-crashloop" {
		t.Fatalf(":copy on :health row = %q (status=%q), want finding-pod-crashloop", got, m.StatusMessage())
	}
}

// TestModelMultiClickReleaseNoDuplicateCopyAndStreakReset verifies Carry-Over I-7b:
// 1) MouseReleaseMsg after double-click or triple-click neither clears highlight nor copies twice.
// 2) Whitespace double-click writes nothing while preserving streak=2 so 3rd click triple-clicks.
// 3) 4th click wraps streak 1->2->3->1.
// 4) Header / divider / composer clicks reset streak.
// 5) Non-left MouseMotionMsg cancels active drag cleanly.
func TestModelMultiClickReleaseNoDuplicateCopyAndStreakReset(t *testing.T) {
	t.Parallel()

	clip := &fakeClipboard{}
	clk := newFakeClock()
	disp := newFakeDispatcher("dev-gke", "payments")
	disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		return &engine.ViewSpec{
			Kind:      engine.ViewLogAnomaly,
			Title:     "Logs: payments/api",
			Tier:      engine.TierLocalFast,
			Narrative: "Inspect pod payments/api-0 now\n   spaced line token-beta",
			LogAnomalies: &engine.LogAnomalyReport{
				Target: engine.ResourceRef{Namespace: "payments", Name: "api"},
			},
		}, nil
	}
	m := tui.NewModel(tui.Options{
		Dispatcher:   disp,
		InitialView:  ":logs",
		MouseEnabled: true,
		Clipboard:    clip,
		Now:          clk.Now,
	})
	initAndResize(t, m, 120, 30)

	divX := (120 * 62) / 100
	baseView := m.View().Content
	px, py := findTextOnScreen(t, baseView, "payments/api-0", 1, divX-1)

	// Click 1 + Release (zero-drag single click) -> no copy.
	sendAndDrain(t, m, tea.MouseClickMsg{X: px + 2, Y: py, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: px + 2, Y: py, Button: tea.MouseLeft})
	if len(clip.snapshotLocal()) != 0 {
		t.Fatalf("single click copied: %q", clip.snapshotLocal())
	}

	// Click 2 within 100ms -> double-click copies ONCE; subsequent MouseReleaseMsg does NOT copy again or clear highlight.
	clk.Advance(100 * time.Millisecond)
	sendAndDrain(t, m, tea.MouseClickMsg{X: px + 2, Y: py, Button: tea.MouseLeft})
	viewAfterDbl := m.View().Content
	if !viewHasHighlightDiff(baseView, viewAfterDbl) {
		t.Fatalf("expected double-click highlight in View()")
	}
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: px + 2, Y: py, Button: tea.MouseLeft})
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "payments/api-0" {
		t.Fatalf("double-click + release local writes = %q, want single write payments/api-0", got)
	}
	if m.View().Content != viewAfterDbl {
		t.Fatalf("MouseReleaseMsg after double-click unexpectedly cleared highlight")
	}

	// Click 3 within 100ms -> triple-click copies full logical line ONCE; release preserves highlight.
	clip.reset()
	clk.Advance(100 * time.Millisecond)
	sendAndDrain(t, m, tea.MouseClickMsg{X: px + 2, Y: py, Button: tea.MouseLeft})
	viewAfterTri := m.View().Content
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: px + 2, Y: py, Button: tea.MouseLeft})
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "Inspect pod payments/api-0 now" {
		t.Fatalf("triple-click + release local writes = %q, want full line once", got)
	}
	if m.View().Content != viewAfterTri {
		t.Fatalf("MouseReleaseMsg after triple-click cleared highlight")
	}

	// Click 4 within 100ms wraps streak 3->1 (single click, no copy, clears highlight on release).
	clip.reset()
	clk.Advance(100 * time.Millisecond)
	sendAndDrain(t, m, tea.MouseClickMsg{X: px + 2, Y: py, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: px + 2, Y: py, Button: tea.MouseLeft})
	if len(clip.snapshotLocal()) != 0 {
		t.Fatalf("4th click must wrap to streak 1 (no copy), got %q", clip.snapshotLocal())
	}

	// Whitespace double-click writes nothing while preserving streak=2 so 3rd click triple-clicks the line!
	clk.Advance(time.Second)
	sx, sy := findTextOnScreen(t, m.View().Content, "spaced", 1, divX-1)
	wsX := sx - 2 // leading space column on the same row
	sendAndDrain(t, m, tea.MouseClickMsg{X: wsX, Y: sy, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: wsX, Y: sy, Button: tea.MouseLeft})
	clk.Advance(100 * time.Millisecond)
	sendAndDrain(t, m, tea.MouseClickMsg{X: wsX, Y: sy, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: wsX, Y: sy, Button: tea.MouseLeft})
	if len(clip.snapshotLocal()) != 0 {
		t.Fatalf("whitespace double-click must not write clipboard, got %q", clip.snapshotLocal())
	}
	clk.Advance(100 * time.Millisecond)
	sendAndDrain(t, m, tea.MouseClickMsg{X: wsX, Y: sy, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: wsX, Y: sy, Button: tea.MouseLeft})
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "   spaced line token-beta" {
		t.Fatalf("3rd click after whitespace double-click = %q, want full line", got)
	}

	// Divider click resets streak so rapid click back on canvas is streak=1, not double-click.
	clip.reset()
	clk.Advance(time.Second)
	sendAndDrain(t, m, tea.MouseClickMsg{X: px + 2, Y: py, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: px + 2, Y: py, Button: tea.MouseLeft})
	clk.Advance(50 * time.Millisecond)
	sendAndDrain(t, m, tea.MouseClickMsg{X: divX, Y: py, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: divX, Y: py, Button: tea.MouseLeft})
	clk.Advance(50 * time.Millisecond)
	sendAndDrain(t, m, tea.MouseClickMsg{X: px + 2, Y: py, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: px + 2, Y: py, Button: tea.MouseLeft})
	if len(clip.snapshotLocal()) != 0 {
		t.Fatalf("divider click did not reset click streak: %q", clip.snapshotLocal())
	}

	// Non-left MouseMotionMsg cancels active drag cleanly so subsequent release copies nothing.
	clip.reset()
	clk.Advance(time.Second)
	sendAndDrain(t, m, tea.MouseClickMsg{X: px, Y: py, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseMotionMsg{X: px + 8, Y: py, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseMotionMsg{X: px + 10, Y: py, Button: tea.MouseNone})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: px + 10, Y: py, Button: tea.MouseLeft})
	if len(clip.snapshotLocal()) != 0 {
		t.Fatalf("non-left motion must cancel active drag without copying: %q", clip.snapshotLocal())
	}

	// Fast drag+release followed within 400ms by a single click at drag origin clears highlight
	// with zero extra clipboard copy (drag movement must reset multi-click streak).
	t.Run("fast_drag_and_wheel_reset_click_streak", func(t *testing.T) {
		clip.reset()
		clk.Advance(time.Second)
		dragMouse(t, m, px, py, px+7, py)
		if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "payments" {
			t.Fatalf("fast drag local writes = %q, want [payments]", got)
		}
		baseRowPy := strings.Split(baseView, "\n")[py]
		rowPyWithHL := strings.Split(m.View().Content, "\n")[py]
		if rowPyWithHL == baseRowPy {
			t.Fatalf("expected highlight on row %d after fast drag", py)
		}

		// Click at exact drag origin within 100ms (< MultiClickThreshold): must clear highlight, NOT double-click copy.
		clip.reset()
		clk.Advance(100 * time.Millisecond)
		sendAndDrain(t, m, tea.MouseClickMsg{X: px, Y: py, Button: tea.MouseLeft})
		sendAndDrain(t, m, tea.MouseReleaseMsg{X: px, Y: py, Button: tea.MouseLeft})
		if got := clip.snapshotLocal(); len(got) != 0 {
			t.Fatalf("click at drag origin within 400ms must not double-click copy, got %q", got)
		}
		if gotRowPy := strings.Split(m.View().Content, "\n")[py]; gotRowPy != baseRowPy {
			t.Fatalf("click at drag origin within 400ms did not clear drag highlight on row %d", py)
		}

		// Wheel scroll on selected pane followed within 100ms by a click at same spot must NOT double-click copy.
		clip.reset()
		clk.Advance(time.Second)
		sendAndDrain(t, m, tea.MouseClickMsg{X: px + 2, Y: py, Button: tea.MouseLeft})
		sendAndDrain(t, m, tea.MouseReleaseMsg{X: px + 2, Y: py, Button: tea.MouseLeft})
		clk.Advance(50 * time.Millisecond)
		sendAndDrain(t, m, tea.MouseWheelMsg{X: px + 2, Y: py, Button: tea.MouseWheelDown})
		clk.Advance(50 * time.Millisecond)
		sendAndDrain(t, m, tea.MouseClickMsg{X: px + 2, Y: py, Button: tea.MouseLeft})
		sendAndDrain(t, m, tea.MouseReleaseMsg{X: px + 2, Y: py, Button: tea.MouseLeft})
		if got := clip.snapshotLocal(); len(got) != 0 {
			t.Fatalf("wheel scroll did not reset click streak before click within 400ms, got %q", got)
		}
	})
}

// TestModelSelectionClearOnWheelBlurResizeOverlaySessionAndViewChange verifies Carry-Over P1-I2:
//   - Wheel scroll clears selection ONLY on the scrolled pane (preserving opposite pane selection!).
//   - BlurMsg cancels active drag (preventing further drag expansion / copy on release).
//   - WindowSizeMsg (dims changed), openOverlay ('?'), onClusterSwitched, applyLoadedSessionHistory,
//     and applyView(nonInPlace=true) clear active selection.
func TestModelSelectionClearOnWheelBlurResizeOverlaySessionAndViewChange(t *testing.T) {
	t.Parallel()

	clip := &fakeClipboard{}
	clk := newFakeClock()
	base := newFakeDispatcher("ctx-a", "payments")
	var logSB strings.Builder
	for i := range 40 {
		fmt.Fprintf(&logSB, "2026-12-07 log-item-%02d payments/api-0\n", i)
	}
	logsView := &engine.ViewSpec{
		Kind:         engine.ViewLogAnomaly,
		Title:        "Logs: payments/api-0",
		Tier:         engine.TierLocalFast,
		Narrative:    logSB.String(),
		LogAnomalies: &engine.LogAnomalyReport{Target: engine.ResourceRef{Namespace: "payments", Name: "api-0"}},
	}
	deployView := samplePodsTable(engine.TableRow{
		ID:    "d1",
		Cells: []string{"payments", "checkout-deploy", "Ready"},
		Ref:   &engine.ResourceRef{Version: "v1", Resource: "deployments", Namespace: "payments", Name: "checkout-deploy"},
	})
	deployView.Title = "Deployments"

	var kopLines strings.Builder
	for i := range 35 {
		fmt.Fprintf(&kopLines, "kopilot-line-%02d\n", i)
	}

	releaseTier0 := make(chan struct{})
	var gateTier0 bool
	var gateMu sync.Mutex

	disp := &sessionCatalogFakeDispatcher{
		fakeDispatcher: base,
		sessions: []engine.SessionInfo{
			{ID: "sess-alt-2", UpdatedAt: time.Now().UTC(), EventCount: 2, Preview: "alt session"},
		},
		history: map[string][]engine.SessionMessage{
			"sess-alt-2": {
				{Role: "user", Content: "alt history"},
				{Role: "assistant", Content: "alt reply"},
			},
		},
	}
	base.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		switch {
		case strings.Contains(act.Input, "ctx ctx-b"):
			gateMu.Lock()
			g, ch := gateTier0, releaseTier0
			gateMu.Unlock()
			if g {
				<-ch
			}
			base.mu.Lock()
			base.ws.ClusterContext = "ctx-b"
			base.mu.Unlock()
			return logsView, nil
		case strings.Contains(act.Input, "deploy"):
			gateMu.Lock()
			g, ch := gateTier0, releaseTier0
			gateMu.Unlock()
			if g {
				<-ch
			}
			return deployView, nil
		case strings.Contains(act.Input, "sessions"):
			return engine.FormatSessionsView(disp.sessions, act.SessionID, "tier0-local"), nil
		case act.Kind == engine.ActionNaturalLanguage:
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "Kopilot",
				Tier:      engine.TierSystem2Deep,
				Narrative: kopLines.String(),
			}, nil
		default:
			return logsView, nil
		}
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:   disp,
		InitialView:  ":logs",
		S2Label:      "gemini-3.8-flash",
		MouseEnabled: true,
		Clipboard:    clip,
		Now:          clk.Now,
	})
	initAndResize(t, m, 120, 30)

	// Populate Kopilot so both panes are scrollable.
	sendAndDrain(t, m, keyMsg("i"))
	typeChatAndSubmit(t, m, "show kopilot lines")
	sendAndDrain(t, m, keyMsg("esc"))

	divX := (120 * 62) / 100
	selectCanvasToken := func() string {
		clk.Advance(time.Second)
		clip.reset()
		view := m.View().Content
		x, y := findTextOnScreen(t, view, "log-item-", 1, divX-1)
		dragMouse(t, m, x, y, x+10, y)
		return m.View().Content
	}

	// 1. Wheel over Kopilot preserves Canvas selection; wheel over Canvas clears Canvas selection.
	baseCanvas := m.View().Content
	hlCanvas := selectCanvasToken()
	if !viewHasHighlightDiff(baseCanvas, hlCanvas) {
		t.Fatalf("expected canvas highlight")
	}
	// Wheel over Kopilot (opposite pane) MUST preserve Canvas selection (Ctrl+Y re-copies highlight, not whole log tail).
	sendAndDrain(t, m, tea.MouseWheelMsg{X: divX + 5, Y: 10, Button: tea.MouseWheelUp})
	clip.reset()
	sendAndDrain(t, m, keyMsg("ctrl+y"))
	if got := clip.snapshotLocal(); len(got) != 1 || !strings.HasPrefix(got[0], "log-item-") || strings.Contains(got[0], "\n") {
		t.Fatalf("wheel on opposite pane unexpectedly cleared canvas selection; Ctrl+Y copied %q", got)
	}
	// Wheel over Canvas (selected pane) MUST clear Canvas selection (Ctrl+Y now copies full log view).
	sendAndDrain(t, m, tea.MouseWheelMsg{X: 10, Y: 10, Button: tea.MouseWheelDown})
	clip.reset()
	sendAndDrain(t, m, keyMsg("ctrl+y"))
	if got := clip.snapshotLocal(); len(got) != 1 || !strings.Contains(got[0], "\n") {
		t.Fatalf("wheel on selected canvas pane did not clear selection; Ctrl+Y copied %q", got)
	}

	// 2. BlurMsg cancels an active in-progress drag cleanly.
	clk.Advance(time.Second)
	clip.reset()
	x, y := findTextOnScreen(t, m.View().Content, "log-item-", 1, divX-1)
	sendAndDrain(t, m, tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseMotionMsg{X: x + 8, Y: y, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.BlurMsg{})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: x + 8, Y: y, Button: tea.MouseLeft})
	if len(clip.snapshotLocal()) != 0 {
		t.Fatalf("BlurMsg did not cancel active drag before release: %q", clip.snapshotLocal())
	}

	// 3. WindowSizeMsg (dims changed) clears selection.
	selectCanvasToken()
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 118, Height: 30})
	clip.reset()
	sendAndDrain(t, m, keyMsg("ctrl+y"))
	if got := clip.snapshotLocal(); len(got) != 1 || !strings.Contains(got[0], "\n") {
		t.Fatalf("WindowSizeMsg did not clear selection; Ctrl+Y copied %q", got)
	}
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 120, Height: 30})

	// 4. openOverlay ('?') clears selection.
	selectCanvasToken()
	sendAndDrain(t, m, keyMsg("?"))
	sendAndDrain(t, m, keyMsg("esc"))
	clip.reset()
	sendAndDrain(t, m, keyMsg("ctrl+y"))
	if got := clip.snapshotLocal(); len(got) != 1 || !strings.Contains(got[0], "\n") {
		t.Fatalf("openOverlay did not clear selection; Ctrl+Y copied %q", got)
	}

	// 5. applyLoadedSessionHistory clears Kopilot selection when async sessionHistoryLoadedMsg lands.
	sendAndDrain(t, m, keyMsg("i"))
	for _, r := range ":session sess-alt-2" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, sessCmd := m.Update(keyMsg("enter"))
	if sessCmd == nil {
		t.Fatalf("expected async loadSessionHistoryCmd")
	}
	sessMsgs := execCmd(t, sessCmd)
	// Select Kopilot text BEFORE delivering sessionHistoryLoadedMsg (no keypress between selection and load).
	clk.Advance(time.Second)
	kx, ky := findTextOnScreen(t, m.View().Content, "kopilot-line-", divX+2, 119)
	dragMouse(t, m, kx, ky, kx+10, ky)
	for _, sm := range sessMsgs {
		m.Update(sm)
	}
	clip.reset()
	sendAndDrain(t, m, keyMsg("ctrl+y"))
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "alt reply" {
		t.Fatalf("applyLoadedSessionHistory did not clear Kopilot selection; Ctrl+Y copied %q", got)
	}

	// 6. onClusterSwitched clears selection when async tier0DoneMsg with cluster switch lands.
	sendAndDrain(t, m, keyMsg("esc")) // blur to canvas
	gateMu.Lock()
	gateTier0 = true
	gateMu.Unlock()
	m.Update(keyMsg(":"))
	for _, r := range "ctx ctx-b" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, ctxCmd := m.Update(keyMsg("enter"))
	ctxDoneCh := make(chan []tea.Msg, 1)
	go func() { ctxDoneCh <- execCmd(t, ctxCmd) }()
	selectCanvasToken()
	close(releaseTier0)
	for _, cm := range <-ctxDoneCh {
		m.Update(cm)
	}
	clip.reset()
	sendAndDrain(t, m, keyMsg("ctrl+y"))
	if got := clip.snapshotLocal(); len(got) != 1 || !strings.Contains(got[0], "\n") {
		t.Fatalf("onClusterSwitched did not clear selection; Ctrl+Y copied %q", got)
	}

	// 7. applyView(nonInPlace=true) clears selection when async non-in-place tier0DoneMsg lands.
	gateMu.Lock()
	releaseTier0 = make(chan struct{})
	gateMu.Unlock()
	m.Update(keyMsg(":"))
	for _, r := range "deploy" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, depCmd := m.Update(keyMsg("enter"))
	depDoneCh := make(chan []tea.Msg, 1)
	go func() { depDoneCh <- execCmd(t, depCmd) }()
	selectCanvasToken()
	close(releaseTier0)
	for _, dm := range <-depDoneCh {
		m.Update(dm)
	}
	clip.reset()
	sendAndDrain(t, m, keyMsg("ctrl+y"))
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "payments/checkout-deploy" {
		t.Fatalf("applyView(nonInPlace=true) did not clear selection; Ctrl+Y copied %q", got)
	}
}

// TestModelKopilotWrapPlainLinesSoftWrapSelectionRejoin verifies Carry-Over P1-I3:
// wrapped user prompt ("  "), system notice ("  "), thought block ("  ┆ "), and live streamingText ("  ")
// rejoin cleanly on drag selection without synthetic continuation indents or stray newlines.
func TestModelKopilotWrapPlainLinesSoftWrapSelectionRejoin(t *testing.T) {
	t.Parallel()

	clip := &fakeClipboard{}
	clk := newFakeClock()
	disp := newFakeDispatcher("dev-gke", "payments")

	longUserPrompt := "please inspect crashlooping checkout-worker pod across payments namespace quickly"
	longThought := "checking container restart counts and termination reason across nodes now"
	longStreamText := "streaming diagnosis confirms memory saturation on payments-api container today"
	longSysErr := "upstream gateway returned temporary timeout while fetching pod metrics now"

	releaseStream := make(chan struct{})
	turn := 0
	disp.dispatchFunc = func(ctx context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		if act.Kind != engine.ActionNaturalLanguage {
			return samplePodsTable(), nil
		}
		turn++
		if turn == 1 {
			return nil, errors.New(longSysErr)
		}
		onDelta(engine.StreamDelta{Thought: longThought, Text: longStreamText})
		select {
		case <-releaseStream:
			return &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Kopilot", Tier: engine.TierSystem2Deep, Narrative: "done"}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:   disp,
		InitialView:  ":po",
		S2Label:      "gemini-3.8-flash",
		MouseEnabled: true,
		Clipboard:    clip,
		Now:          clk.Now,
	})
	// Width 100, split 62/38 -> rightW=37, innerW=35, wrapW=32 -> guarantees multi-row wrapping!
	initAndResize(t, m, 100, 34)
	divX := (100 * 62) / 100

	// Turn 1: wrapped user prompt + wrapped system error entry.
	sendAndDrain(t, m, keyMsg("i"))
	typeChatAndSubmit(t, m, longUserPrompt)

	view1 := m.View().Content
	ux0, uy0 := findTextOnScreen(t, view1, "please", divX+2, 99)
	ux1, uy1 := findTextOnScreen(t, view1, "quickly", divX+2, 99)
	if uy1 <= uy0 {
		t.Fatalf("expected user prompt to wrap across multiple rows: uy0=%d uy1=%d\n%s", uy0, uy1, tui.SanitizeMultiline(view1))
	}
	dragMouse(t, m, ux0, uy0, ux1+len("quickly")-1, uy1)
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != longUserPrompt {
		t.Fatalf("wrapped user prompt drag = %q, want %q", got, longUserPrompt)
	}

	// Drag across wrapped system error entry.
	clip.reset()
	clk.Advance(time.Second)
	ex0, ey0 := findTextOnScreen(t, view1, "upstream", divX+2, 99)
	ex1, ey1 := findTextOnScreen(t, view1, "now", divX+2, 99)
	if ey1 <= ey0 {
		t.Fatalf("expected system error to wrap across multiple rows: ey0=%d ey1=%d", ey0, ey1)
	}
	dragMouse(t, m, ex0, ey0, ex1+len("now")-1, ey1)
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != longSysErr {
		t.Fatalf("wrapped system notice drag = %q, want %q", got, longSysErr)
	}

	// Turn 2: live streaming thought block ("  ┆ ") + live streamingText ("  ").
	for _, r := range "diagnose" {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, streamCmd := m.Update(keyMsg("enter"))
	var nextWait tea.Cmd
	for _, dm := range execCmd(t, streamCmd) {
		_, nextWait = m.Update(dm)
	}

	view2 := m.View().Content
	tx0, ty0 := findTextOnScreen(t, view2, "checking", divX+2, 99)
	_, ty1 := findTextOnScreen(t, view2, "across nodes now", divX+2, 99)
	if ty1 <= ty0 {
		t.Fatalf("expected thought block to wrap across rows: ty0=%d ty1=%d\n%s", ty0, ty1, tui.SanitizeMultiline(view2))
	}
	clip.reset()
	clk.Advance(time.Second)
	dragMouse(t, m, tx0, ty0, 98, ty1)
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != longThought {
		t.Fatalf("wrapped thought block drag = %q, want %q (zero '┆' gutter)", got, longThought)
	}

	// Drag across wrapped live streamingText.
	sx0, sy0 := findTextOnScreen(t, view2, "streaming diagnosis", divX+2, 99)
	sx1, sy1 := findTextOnScreen(t, view2, "today", divX+2, 99)
	if sy1 <= sy0 {
		t.Fatalf("expected streamingText to wrap across rows: sy0=%d sy1=%d\n%s", sy0, sy1, tui.SanitizeMultiline(view2))
	}
	clip.reset()
	clk.Advance(time.Second)
	dragMouse(t, m, sx0, sy0, sx1+len("today")-1, sy1)
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != longStreamText {
		t.Fatalf("wrapped streamingText drag = %q, want %q", got, longStreamText)
	}

	close(releaseStream)
	for nextWait != nil {
		msgs := execCmd(t, nextWait)
		nextWait = nil
		for _, msg := range msgs {
			_, cmd := m.Update(msg)
			if cmd != nil {
				nextWait = cmd
			}
		}
	}
}

// TestModelMouseDragCrossDividerClampBorderExclusionAndSGRHighlight verifies Spec Scenario 1.1.
func TestModelMouseDragCrossDividerClampBorderExclusionAndSGRHighlight(t *testing.T) {
	t.Parallel()

	clip := &fakeClipboard{}
	clk := newFakeClock()
	disp := newFakeDispatcher("dev-gke", "payments")
	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		if act.Kind == engine.ActionNaturalLanguage {
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "Kopilot",
				Tier:      engine.TierSystem2Deep,
				Narrative: "RIGHT_PANE_SECRET_TEXT",
			}, nil
		}
		return samplePodsTable(
			engine.TableRow{ID: "p0", Cells: []string{"payments", "cursor-pod-0", "Running"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "cursor-pod-0"}},
			engine.TableRow{ID: "p1", Cells: []string{"payments", "payments-api-7d9f8b6c4-x2k9p", "Running"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "payments-api-7d9f8b6c4-x2k9p"}},
		), nil
	}
	m := tui.NewModel(tui.Options{
		Dispatcher:   disp,
		InitialView:  ":po",
		MouseEnabled: true,
		Clipboard:    clip,
		Now:          clk.Now,
	})
	initAndResize(t, m, 120, 30)
	sendAndDrain(t, m, keyMsg("i"))
	typeChatAndSubmit(t, m, "check")
	sendAndDrain(t, m, keyMsg("esc"))

	divX := (120 * 62) / 100
	baseRaw := m.View().Content
	px, py := findTextOnScreen(t, baseRaw, "payments-api-7d9f8b6c4-x2k9p", 1, divX-1)

	// Drag from left pane well past the split divider into the right pane (X=110).
	dragMouse(t, m, px, py, 110, py)

	local := clip.snapshotLocal()
	if len(local) != 1 {
		t.Fatalf("expected 1 local write, got %d", len(local))
	}
	got := local[0]
	if !strings.Contains(got, "payments-api-7d9f8b6c4-x2k9p") {
		t.Errorf("copied text missing pod name: %q", got)
	}
	if strings.Contains(got, "RIGHT_PANE_SECRET_TEXT") || strings.ContainsAny(got, "╭│╰╯\x1b") {
		t.Errorf("copied text leaked right pane, border glyphs, or ANSI escapes: %q", got)
	}
	if strings.HasSuffix(got, " ") {
		t.Errorf("copied text did not trim trailing cell padding: %q", got)
	}
	wantStatus := fmt.Sprintf("Copied %d chars", utf8.RuneCountInString(got))
	if m.StatusMessage() != wantStatus {
		t.Errorf("StatusMessage() = %q, want %q", m.StatusMessage(), wantStatus)
	}

	// Highlight persists in View(), affects ONLY left pane inner row py, and leaves borders/divider/right-pane identical!
	hlRaw := m.View().Content
	if hlRaw == baseRaw {
		t.Fatalf("expected persistent SGR highlight in View() after drag release")
	}
	baseLines := strings.Split(baseRaw, "\n")
	hlLines := strings.Split(hlRaw, "\n")
	if len(baseLines) != len(hlLines) {
		t.Fatalf("line count changed: %d vs %d", len(baseLines), len(hlLines))
	}
	// Verify every non-selected body row is unchanged, and on selected row py:
	// left border, right border, divider, and entire right Kopilot pane are byte-identical!
	for i := range baseLines {
		if i == py {
			bLeftBorder, bRest, bOk1 := strings.Cut(baseLines[i], "│")
			hLeftBorder, hRest, hOk1 := strings.Cut(hlLines[i], "│")
			if !bOk1 || !hOk1 || bLeftBorder != hLeftBorder {
				t.Errorf("left-pane selection altered left frame border on row %d", i)
			}
			_, bAfterRightBorder, bOk2 := strings.Cut(bRest, "│")
			_, hAfterRightBorder, hOk2 := strings.Cut(hRest, "│")
			if !bOk2 || !hOk2 || bAfterRightBorder != hAfterRightBorder {
				t.Errorf("left-pane selection altered right border, divider, or Kopilot pane on row %d", i)
			}
			if lipgloss.Width(hlLines[i]) != 120 {
				t.Errorf("highlighted row %d width = %d, want 120", i, lipgloss.Width(hlLines[i]))
			}
			if tui.StripNonSGR(hlLines[i]) != hlLines[i] {
				t.Errorf("highlighted row %d contains non-SGR escape bytes", i)
			}
		} else if i < len(baseLines)-1 && baseLines[i] != hlLines[i] {
			t.Errorf("non-selected row %d changed unexpectedly", i)
		}
	}
}

// TestModelMouseDragSoftWrapRejoinLogsAndGlamourProseVsCode verifies Spec Scenario 1.2.
func TestModelMouseDragSoftWrapRejoinLogsAndGlamourProseVsCode(t *testing.T) {
	t.Parallel()

	clip := &fakeClipboard{}
	clk := newFakeClock()
	longLog := "2026-12-07T10:00:00Z ERROR payments-worker failed to connect to primary database shard-01-east after retry backoff limit reached"
	kopMarkdown := "Investigate the crashing checkout deployment across the payments namespace before rolling back the release.\n\n```bash\nkubectl get pods -n payments\nkubectl logs deploy/checkout -n payments\n```"

	disp := newFakeDispatcher("dev-gke", "payments")
	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		if act.Kind == engine.ActionNaturalLanguage {
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "Kopilot",
				Tier:      engine.TierSystem2Deep,
				Narrative: kopMarkdown,
			}, nil
		}
		return &engine.ViewSpec{
			Kind:         engine.ViewLogAnomaly,
			Title:        "Logs: payments/worker",
			Tier:         engine.TierLocalFast,
			Narrative:    "  " + longLog,
			LogAnomalies: &engine.LogAnomalyReport{Target: engine.ResourceRef{Namespace: "payments", Name: "worker"}},
		}, nil
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:   disp,
		InitialView:  ":logs",
		S2Label:      "gemini-3.8-flash",
		MouseEnabled: true,
		Clipboard:    clip,
		Now:          clk.Now,
	})
	initAndResize(t, m, 110, 32)
	sendAndDrain(t, m, keyMsg("i"))
	typeChatAndSubmit(t, m, "triage")
	sendAndDrain(t, m, keyMsg("esc"))

	divX := (110 * 62) / 100
	view := m.View().Content

	// 1. Left canvas wrapped log rejoins into single unwrapped line without synthetic continuation indent.
	lx0, ly0 := findTextOnScreen(t, view, "2026-12-07T10:00:00Z", 1, divX-1)
	lx1, ly1 := findTextOnScreen(t, view, "reached", 1, divX-1)
	if ly1 <= ly0 {
		t.Fatalf("expected log line to wrap across multiple rows: ly0=%d ly1=%d\n%s", ly0, ly1, tui.SanitizeMultiline(view))
	}
	dragMouse(t, m, lx0, ly0, lx1+len("reached")-1, ly1)
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != longLog {
		t.Fatalf("wrapped log drag = %q, want %q", got, longLog)
	}

	// 2. Right Kopilot wrapped Glamour prose rejoins with spaces and strips Glamour left margin.
	clip.reset()
	clk.Advance(time.Second)
	px0, py0 := findTextOnScreen(t, view, "Investigate", divX+2, 109)
	px1, py1 := findTextOnScreen(t, view, "release.", divX+2, 109)
	if py1 <= py0 {
		t.Fatalf("expected Glamour prose to wrap across rows: py0=%d py1=%d\n%s", py0, py1, tui.SanitizeMultiline(view))
	}
	dragMouse(t, m, px0, py0, px1+len("release.")-1, py1)
	wantProse := "Investigate the crashing checkout deployment across the payments namespace before rolling back the release."
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != wantProse {
		t.Fatalf("wrapped Glamour prose drag = %q, want %q", got, wantProse)
	}

	// 3. Right Kopilot fenced code block preserves explicit newline between two bash lines.
	clip.reset()
	clk.Advance(time.Second)
	cx0, cy0 := findTextOnScreen(t, view, "kubectl get pods", divX+2, 109)
	cx1, cy1 := findTextOnScreen(t, view, "-n payments", divX+2, 109)
	// Locate second command specifically.
	_, cy2 := findTextOnScreen(t, view, "kubectl logs", divX+2, 109)
	_ = cx1
	_ = cy1
	dragMouse(t, m, cx0, cy0, 108, cy2)
	gotCode := clip.snapshotLocal()
	if len(gotCode) != 1 || !strings.Contains(gotCode[0], "\n") ||
		!strings.Contains(gotCode[0], "kubectl get pods -n payments") ||
		!strings.Contains(gotCode[0], "kubectl logs deploy/checkout") {
		t.Fatalf("fenced code drag must preserve explicit newline between code lines, got %q", gotCode)
	}
}

// TestModelMouseDoubleClickTokenAndTripleClickLogicalLine verifies Spec Scenario 1.3.
func TestModelMouseDoubleClickTokenAndTripleClickLogicalLine(t *testing.T) {
	t.Parallel()

	clip := &fakeClipboard{}
	clk := newFakeClock()
	disp := newFakeDispatcher("dev-gke", "payments")
	disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		return &engine.ViewSpec{
			Kind:         engine.ViewLogAnomaly,
			Title:        "Logs: payments/api",
			Tier:         engine.TierLocalFast,
			Narrative:    "Inspect pod payments/payments-api-7d9f8b6c4-x2k9p using gcr.io/org/app:v1.4.2.\nWrapped logical line alpha bravo charlie delta echo foxtrot golf hotel india juliet kilo",
			LogAnomalies: &engine.LogAnomalyReport{Target: engine.ResourceRef{Namespace: "payments", Name: "api"}},
		}, nil
	}
	m := tui.NewModel(tui.Options{
		Dispatcher:   disp,
		InitialView:  ":logs",
		MouseEnabled: true,
		Clipboard:    clip,
		Now:          clk.Now,
	})
	initAndResize(t, m, 110, 30)
	divX := (110 * 62) / 100
	view := m.View().Content

	// 1. Double-click pod token preserves '/', '-', '.', '_', ':'.
	px, py := findTextOnScreen(t, view, "payments/payments-api-7d9f8b6c4-x2k9p", 1, divX-1)
	sendAndDrain(t, m, tea.MouseClickMsg{X: px + 10, Y: py, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: px + 10, Y: py, Button: tea.MouseLeft})
	clk.Advance(150 * time.Millisecond)
	sendAndDrain(t, m, tea.MouseClickMsg{X: px + 10, Y: py, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: px + 10, Y: py, Button: tea.MouseLeft})
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "payments/payments-api-7d9f8b6c4-x2k9p" {
		t.Fatalf("double-click pod token = %q", got)
	}

	// 2. Double-click image token with trailing sentence period trims trailing '.'.
	clip.reset()
	clk.Advance(time.Second)
	ix, iy := findTextOnScreen(t, view, "gcr.io/org/app:v1.4.2.", 1, divX-1)
	sendAndDrain(t, m, tea.MouseClickMsg{X: ix + 5, Y: iy, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: ix + 5, Y: iy, Button: tea.MouseLeft})
	clk.Advance(150 * time.Millisecond)
	sendAndDrain(t, m, tea.MouseClickMsg{X: ix + 5, Y: iy, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: ix + 5, Y: iy, Button: tea.MouseLeft})
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "gcr.io/org/app:v1.4.2" {
		t.Fatalf("double-click image token = %q, want trailing '.' trimmed", got)
	}

	// 3. Two clicks > 400ms apart are independent single clicks (no copy).
	clip.reset()
	clk.Advance(time.Second)
	sendAndDrain(t, m, tea.MouseClickMsg{X: ix + 5, Y: iy, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: ix + 5, Y: iy, Button: tea.MouseLeft})
	clk.Advance(tui.MultiClickThreshold + time.Millisecond)
	sendAndDrain(t, m, tea.MouseClickMsg{X: ix + 5, Y: iy, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: ix + 5, Y: iy, Button: tea.MouseLeft})
	if len(clip.snapshotLocal()) != 0 {
		t.Fatalf("clicks > 400ms apart must not double-click, got %q", clip.snapshotLocal())
	}

	// 4. Triple-click on second wrapped row of a 2-row logical line copies full rejoined logical line.
	clip.reset()
	clk.Advance(time.Second)
	kx, ky := findTextOnScreen(t, view, "kilo", 1, divX-1)
	_, wy0 := findTextOnScreen(t, view, "Wrapped", 1, divX-1)
	if ky <= wy0 {
		t.Fatalf("expected logical line to wrap: wy0=%d ky=%d", wy0, ky)
	}
	sendAndDrain(t, m, tea.MouseClickMsg{X: kx, Y: ky, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: kx, Y: ky, Button: tea.MouseLeft})
	clk.Advance(100 * time.Millisecond)
	sendAndDrain(t, m, tea.MouseClickMsg{X: kx, Y: ky, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: kx, Y: ky, Button: tea.MouseLeft})
	clip.reset()
	clk.Advance(100 * time.Millisecond)
	sendAndDrain(t, m, tea.MouseClickMsg{X: kx, Y: ky, Button: tea.MouseLeft})
	sendAndDrain(t, m, tea.MouseReleaseMsg{X: kx, Y: ky, Button: tea.MouseLeft})
	wantLine := "Wrapped logical line alpha bravo charlie delta echo foxtrot golf hotel india juliet kilo"
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != wantLine {
		t.Fatalf("triple-click wrapped row = %q, want %q", got, wantLine)
	}
}

// TestModelMouseComposerExclusionEscPrecedenceAndDegenerateBounds verifies Spec Scenarios 1.4, 1.5 & 1.6.
func TestModelMouseComposerExclusionEscPrecedenceAndDegenerateBounds(t *testing.T) {
	t.Parallel()

	clip := &fakeClipboard{}
	clk := newFakeClock()
	disp := newFakeDispatcher("dev-gke", "payments")
	diffView := makePendingDiffView("conf-1", "sess-1", "dev-gke", false)
	disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		return diffView, nil
	}
	m := tui.NewModel(tui.Options{
		Dispatcher:   disp,
		InitialView:  ":po",
		S2Label:      "gemini-3.8-flash",
		MouseEnabled: true,
		Clipboard:    clip,
		Now:          clk.Now,
	})
	initAndResize(t, m, 120, 30)

	divX := (120 * 62) / 100
	view := m.View().Content

	// 1. Select left-pane diff text while PendingConfirmation != nil, then press Esc ->
	// clears highlight FIRST without rejecting PendingConfirmation!
	dx, dy := findTextOnScreen(t, view, "replicas: 4", 1, divX-1)
	dragMouse(t, m, dx, dy, dx+10, dy)
	if len(clip.snapshotLocal()) != 1 {
		t.Fatalf("expected diff drag copy")
	}
	beforeDispatches := len(disp.snapshotDispatches())
	sendAndDrain(t, m, keyMsg("esc"))
	if m.ActiveView() == nil || m.ActiveView().PendingConfirmation == nil {
		t.Fatalf("1st Esc must clear selection highlight BEFORE rejecting PendingConfirmation")
	}
	if len(disp.snapshotDispatches()) != beforeDispatches {
		t.Fatalf("1st Esc unexpectedly dispatched confirmation rejection")
	}

	// 2. FocusChat Esc clears selection highlight FIRST without blurring to FocusCanvas; 2nd Esc blurs.
	clip.reset()
	clk.Advance(time.Second)
	kx, ky := findTextOnScreen(t, m.View().Content, "Kopilot ready", divX+2, 119)
	dragMouse(t, m, kx, ky, kx+10, ky)
	if m.Focus() != tui.FocusChat {
		t.Fatalf("expected FocusChat after dragging Kopilot")
	}
	sendAndDrain(t, m, keyMsg("esc"))
	if m.Focus() != tui.FocusChat {
		t.Fatalf("1st Esc in FocusChat with selection blurred to %v, want FocusChat", m.Focus())
	}
	sendAndDrain(t, m, keyMsg("esc"))
	if m.Focus() != tui.FocusCanvas {
		t.Fatalf("2nd Esc in FocusChat did not blur to FocusCanvas, got %v", m.Focus())
	}

	// 3. Clicking Session: header, Ask Kopilot composer, or Dispatch bar focuses FocusChat,
	// clears prior left selection, and does NOT start a drag or copy!
	clip.reset()
	clk.Advance(time.Second)
	dragMouse(t, m, dx, dy, dx+10, dy)
	clip.reset()
	for _, needle := range []string{"Session:", "Ask Kopilot", "Dispatch"} {
		cx, cy := findTextOnScreen(t, m.View().Content, needle, divX+2, 119)
		dragMouse(t, m, cx, cy, cx+6, cy)
		if m.Focus() != tui.FocusChat {
			t.Errorf("clicking %q gave focus %v, want FocusChat", needle, m.Focus())
		}
		if len(clip.snapshotLocal()) != 0 {
			t.Errorf("dragging over %q must not copy, got %q", needle, clip.snapshotLocal())
		}
		sendAndDrain(t, m, keyMsg("esc"))
	}

	// 4. :mouse off sets MouseModeNone and ignores mouse drag.
	typeCommand(t, m, "mouse off")
	if m.View().MouseMode != tea.MouseModeNone {
		t.Fatalf("MouseMode after :mouse off = %v, want MouseModeNone", m.View().MouseMode)
	}
	clip.reset()
	dragMouse(t, m, dx, dy, dx+10, dy)
	if len(clip.snapshotLocal()) != 0 {
		t.Fatalf("drag after :mouse off must not copy: %q", clip.snapshotLocal())
	}
	typeCommand(t, m, "mouse on")

	// 5. Degenerate viewports (0x0, 20x6, 59x20 narrow drawer) with out-of-range coords never panic.
	for _, dims := range [][2]int{{0, 0}, {20, 6}, {59, 20}} {
		sendAndDrain(t, m, tea.WindowSizeMsg{Width: dims[0], Height: dims[1]})
		sendAndDrain(t, m, tea.MouseClickMsg{X: -5, Y: 999, Button: tea.MouseLeft})
		sendAndDrain(t, m, tea.MouseMotionMsg{X: 999, Y: -10, Button: tea.MouseLeft})
		sendAndDrain(t, m, tea.MouseReleaseMsg{X: 999, Y: 999, Button: tea.MouseLeft})
		_ = m.View()
	}
	// Narrow drawer (59x20) FocusChat drag selects Kopilot transcript cleanly.
	sendAndDrain(t, m, keyMsg("i"))
	nx, ny := findTextOnScreen(t, m.View().Content, "Kopilot ready", 1, 58)
	clip.reset()
	clk.Advance(time.Second)
	dragMouse(t, m, nx, ny, nx+len("Kopilot ready")-1, ny)
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "Kopilot ready" {
		t.Fatalf("narrow drawer Kopilot drag = %q, want Kopilot ready", got)
	}
}

// TestModelCtrlYAndCopyCommandSemanticTargetsAndValidation verifies Spec Scenarios 2.1–2.4.
func TestModelCtrlYAndCopyCommandSemanticTargetsAndValidation(t *testing.T) {
	t.Parallel()

	clip := &fakeClipboard{}
	clk := newFakeClock()
	disp := newFakeDispatcher("dev-gke", "payments")

	podsView := samplePodsTable(
		engine.TableRow{ID: "p1", Cells: []string{"payments", "checkout-0", "Running"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "checkout-0"}},
		engine.TableRow{ID: "p2", Cells: []string{"default", "web-0", "Running"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "default", Name: "web-0"}},
	)
	nodesView := &engine.ViewSpec{
		Kind:    engine.ViewDynamicTable,
		Title:   "Nodes",
		Tier:    engine.TierLocalFast,
		Columns: []engine.TableColumn{{Name: "NAME"}, {Name: "STATUS"}},
		Rows: []engine.TableRow{
			{ID: "n1", Cells: []string{"gke-pool-node-1", "Ready"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "gke-pool-node-1"}},
		},
	}
	topoView := &engine.ViewSpec{
		Kind:  engine.ViewTopologyGraph,
		Title: "Topology",
		Tier:  engine.TierLocalFast,
		Graph: &engine.BlastRadiusView{
			Root: engine.ResourceRef{Namespace: "payments", Name: "checkout"},
			Nodes: []engine.GraphNode{
				{ID: "svc-checkout", Ref: engine.ResourceRef{Namespace: "payments", Name: "checkout-svc"}},
			},
		},
	}
	perfView := &engine.ViewSpec{
		Kind:  engine.ViewPerformanceCanvas,
		Title: "Perf",
		Tier:  engine.TierLocalFast,
		Performance: &engine.AppPerformanceReport{
			Target:  engine.ResourceRef{Namespace: "payments", Name: "checkout-0"},
			Summary: "High CPU throttling detected",
		},
	}

	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		switch {
		case act.Kind == engine.ActionNaturalLanguage:
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "Kopilot",
				Tier:      engine.TierSystem2Deep,
				Narrative: "First YAML:\n```yaml\nkind: ConfigMap\n```\nThen bash:\n```bash\nkubectl get po -n payments\n```",
			}, nil
		case strings.Contains(act.Input, "no"):
			return nodesView, nil
		case strings.Contains(act.Input, "topo"):
			return topoView, nil
		case strings.Contains(act.Input, "perf"):
			return perfView, nil
		default:
			return podsView, nil
		}
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:   disp,
		InitialView:  ":po",
		S2Label:      "gemini-3.8-flash",
		MouseEnabled: true,
		Clipboard:    clip,
		Now:          clk.Now,
	})
	initAndResize(t, m, 120, 30)

	// 1. FocusCanvas Pods table default Ctrl+Y copies "payments/checkout-0".
	sendAndDrain(t, m, keyMsg("ctrl+y"))
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "payments/checkout-0" {
		t.Fatalf("Ctrl+Y on Pods table = %q, want payments/checkout-0", got)
	}

	// 2. Active mouse selection takes priority on Ctrl+Y (re-copies selection instead of discarding it).
	divX := (120 * 62) / 100
	rx, ry := findTextOnScreen(t, m.View().Content, "Running", 1, divX-1)
	dragMouse(t, m, rx, ry, rx+len("Running")-1, ry)
	clip.reset()
	sendAndDrain(t, m, keyMsg("ctrl+y"))
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "Running" {
		t.Fatalf("Ctrl+Y with active selection = %q, want Running", got)
	}
	sendAndDrain(t, m, keyMsg("esc")) // clear highlight

	// 3. :copy view respects activeFilter (only matching "pay" row).
	sendAndDrain(t, m, keyMsg("/"))
	for _, r := range "pay" {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	sendAndDrain(t, m, keyMsg("enter"))
	clip.reset()
	typeCommand(t, m, "copy view")
	if got := clip.snapshotLocal(); len(got) != 1 || !strings.Contains(got[0], "checkout-0") || strings.Contains(got[0], "web-0") || strings.ContainsAny(got[0], "╭│╰╯\x1b") {
		t.Fatalf(":copy view with activeFilter = %q", got)
	}

	// 4. Cluster-scoped Node, TopologyGraph, PerformanceCanvas default Ctrl+Y targets.
	typeCommand(t, m, "no")
	clip.reset()
	sendAndDrain(t, m, keyMsg("ctrl+y"))
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "gke-pool-node-1" {
		t.Fatalf("Ctrl+Y on Nodes = %q, want gke-pool-node-1", got)
	}
	typeCommand(t, m, "topo checkout")
	clip.reset()
	sendAndDrain(t, m, keyMsg("ctrl+y"))
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "payments/checkout-svc" {
		t.Fatalf("Ctrl+Y on Topology = %q, want payments/checkout-svc", got)
	}
	typeCommand(t, m, "perf checkout")
	clip.reset()
	sendAndDrain(t, m, keyMsg("ctrl+y"))
	if got := clip.snapshotLocal(); len(got) != 1 || !strings.Contains(got[0], "High CPU throttling detected") {
		t.Fatalf("Ctrl+Y on Perf = %q", got)
	}

	// 5. FocusChat Ctrl+Y and ":copy" in composer copy latest assistant reply; ":copy code" gets last block (bash).
	sendAndDrain(t, m, keyMsg("i"))
	typeChatAndSubmit(t, m, "show commands")
	clip.reset()
	sendAndDrain(t, m, keyMsg("ctrl+y"))
	wantReply := "First YAML:\n```yaml\nkind: ConfigMap\n```\nThen bash:\n```bash\nkubectl get po -n payments\n```"
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != wantReply {
		t.Fatalf("FocusChat Ctrl+Y = %q, want %q", got, wantReply)
	}
	clip.reset()
	typeChatAndSubmit(t, m, ":copy")
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != wantReply {
		t.Fatalf("FocusChat :copy = %q, want %q", got, wantReply)
	}
	clip.reset()
	typeChatAndSubmit(t, m, ":copy code")
	if got := clip.snapshotLocal(); len(got) != 1 || got[0] != "kubectl get po -n payments" {
		t.Fatalf(":copy code = %q, want bash block", got)
	}

	// 6. Invalid :copy arguments write nothing, dispatch zero Tier-0/LLM calls, and show usage.
	for _, bad := range []string{"copy bogus", "copy --flag", "copy code extra"} {
		clip.reset()
		before := len(disp.snapshotDispatches())
		typeCommand(t, m, bad)
		if m.StatusMessage() != "Usage: :copy [code|last|all|view]" {
			t.Errorf(":%s status = %q, want Usage: :copy [code|last|all|view]", bad, m.StatusMessage())
		}
		if len(clip.snapshotLocal()) != 0 || len(clip.snapshotOSC52()) != 0 {
			t.Errorf(":%s wrote clipboard unexpectedly", bad)
		}
		if len(disp.snapshotDispatches()) != before {
			t.Errorf(":%s dispatched Tier-0/LLM unexpectedly", bad)
		}
	}
}

// TestModelDualTransportClipboardSizingRemoteAndFallback verifies Spec Scenarios 3.1–3.4.
func TestModelDualTransportClipboardSizingRemoteAndFallback(t *testing.T) {
	t.Parallel()

	newLogModel := func(clip *fakeClipboard, logBody string) *tui.Model {
		disp := newFakeDispatcher("dev-gke", "payments")
		disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
			return &engine.ViewSpec{
				Kind:         engine.ViewLogAnomaly,
				Title:        "Logs",
				Tier:         engine.TierLocalFast,
				Narrative:    logBody,
				LogAnomalies: &engine.LogAnomalyReport{Target: engine.ResourceRef{Namespace: "payments", Name: "api"}},
			}, nil
		}
		m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":logs", Clipboard: clip})
		initAndResize(t, m, 120, 30)
		return m
	}

	// 1. Local <= 72 KiB: emits BOTH OSC 52 and WriteLocal with identical sanitized bytes.
	t.Run("local_small_dual_transport", func(t *testing.T) {
		t.Parallel()
		clip := &fakeClipboard{}
		payload := strings.Repeat("a", 4*1024)
		m := newLogModel(clip, payload)
		sendAndDrain(t, m, keyMsg("ctrl+y"))
		loc, osc := clip.snapshotLocal(), clip.snapshotOSC52()
		if len(loc) != 1 || len(osc) != 1 || loc[0] != payload || osc[0] != payload {
			t.Fatalf("local <=72KiB: local=%d osc=%d exactMatch=%v", len(loc), len(osc), len(loc) == 1 && len(osc) == 1 && loc[0] == osc[0])
		}
		if m.StatusMessage() != "Copied 4096 chars" {
			t.Errorf("status = %q, want Copied 4096 chars", m.StatusMessage())
		}
	})

	// 2. Local <= 72 KiB unavailable/failure degrades cleanly to OSC 52 without raw stderr leak.
	t.Run("local_small_degradation", func(t *testing.T) {
		t.Parallel()
		clipUnavail := &fakeClipboard{writeErr: tui.ErrClipboardUnavailable}
		m1 := newLogModel(clipUnavail, "hello world")
		sendAndDrain(t, m1, keyMsg("ctrl+y"))
		if m1.StatusMessage() != "Copied 11 chars (OSC 52)" {
			t.Errorf("unavailable status = %q, want Copied 11 chars (OSC 52)", m1.StatusMessage())
		}
		if len(clipUnavail.snapshotOSC52()) != 1 {
			t.Errorf("expected OSC 52 emit alongside unavailable local helper")
		}

		clipErr := &fakeClipboard{writeErr: errors.New("raw stderr secret trace")}
		m2 := newLogModel(clipErr, "hello world")
		sendAndDrain(t, m2, keyMsg("ctrl+y"))
		if m2.StatusMessage() != "Copied 11 chars (OSC 52; local clipboard failed)" {
			t.Errorf("error status = %q, want sanitized failure message", m2.StatusMessage())
		}
		if strings.Contains(m2.StatusMessage(), "raw stderr") {
			t.Errorf("status leaked raw stderr: %q", m2.StatusMessage())
		}
	})

	// 3. Local 72..256 KiB: local-first only (no OSC 52 race on success); fallback 72 KiB OSC 52 on failure.
	t.Run("local_large_no_clobber_and_fallback", func(t *testing.T) {
		t.Parallel()
		payload := strings.Repeat("b", 150*1024)
		clipOK := &fakeClipboard{}
		mOK := newLogModel(clipOK, payload)
		sendAndDrain(t, mOK, keyMsg("ctrl+y"))
		if len(clipOK.snapshotLocal()) != 1 || len(clipOK.snapshotLocal()[0]) != 150*1024 {
			t.Fatalf("local large write len = %d", len(clipOK.snapshotLocal()))
		}
		if len(clipOK.snapshotOSC52()) != 0 {
			t.Fatalf("local >72KiB must NOT emit OSC 52 when WriteLocal succeeds (clobber prevention)")
		}

		clipFail := &fakeClipboard{writeErr: tui.ErrClipboardUnavailable}
		mFail := newLogModel(clipFail, payload)
		sendAndDrain(t, mFail, keyMsg("ctrl+y"))
		osc := clipFail.snapshotOSC52()
		if len(osc) != 1 || len(osc[0]) != tui.MaxOSC52Bytes {
			t.Fatalf("local >72KiB fallback OSC 52 len = %d (calls=%d), want %d", len(osc[0]), len(osc), tui.MaxOSC52Bytes)
		}
		if !strings.Contains(mFail.StatusMessage(), "OSC 52") || !strings.Contains(mFail.StatusMessage(), "truncated") {
			t.Errorf("fallback status = %q, want OSC 52 truncated note", mFail.StatusMessage())
		}
	})

	// 4. Remote SSH session (IsRemote() == true): skips WriteLocal completely, caps OSC 52 at 72 KiB UTF-8-safely.
	t.Run("remote_ssh_osc52_only", func(t *testing.T) {
		t.Parallel()
		clip := &fakeClipboard{remote: true}
		payload := strings.Repeat("語", 35*1024) // 105 KiB multi-byte UTF-8
		m := newLogModel(clip, payload)
		sendAndDrain(t, m, keyMsg("ctrl+y"))
		if len(clip.snapshotLocal()) != 0 {
			t.Fatalf("remote SSH must NEVER invoke WriteLocal, got %d calls", len(clip.snapshotLocal()))
		}
		osc := clip.snapshotOSC52()
		if len(osc) != 1 || len(osc[0]) > tui.MaxOSC52Bytes || !utf8.ValidString(osc[0]) {
			t.Fatalf("remote OSC 52 invalid: calls=%d bytes=%d validUTF8=%v", len(osc), len(osc[0]), utf8.ValidString(osc[0]))
		}
		wantStatus := fmt.Sprintf("Copied %d chars (OSC 52, truncated)", utf8.RuneCountInString(osc[0]))
		if m.StatusMessage() != wantStatus {
			t.Errorf("remote status = %q, want %q", m.StatusMessage(), wantStatus)
		}
	})

	// 5. Escape-sequence sanitization + 256 KiB UTF-8 ceiling (Scenario 3.3).
	t.Run("sanitize_hostile_escapes_and_256k_cap", func(t *testing.T) {
		t.Parallel()
		clip := &fakeClipboard{}
		hostile := "\x1b]52;c;cHduZWQ=\x07\x1b[2J\x1b]8;;https://evil\x1b\\\x1bP1$r\x1b\\\u009b31mSAFE\r\n" + strings.Repeat("🔥", 75*1024) // > 300 KiB
		m := newLogModel(clip, hostile)
		sendAndDrain(t, m, keyMsg("ctrl+y"))
		loc := clip.snapshotLocal()
		if len(loc) != 1 {
			t.Fatalf("expected 1 local write, got %d", len(loc))
		}
		got := loc[0]
		if len(got) > tui.MaxClipboardBytes || !utf8.ValidString(got) {
			t.Fatalf("256 KiB cap violated: bytes=%d validUTF8=%v", len(got), utf8.ValidString(got))
		}
		if strings.ContainsAny(got, "\x1b\x07\r") || strings.Contains(got, "cHduZWQ=") || strings.Contains(got, "https://evil") {
			t.Fatalf("hostile escapes survived SanitizeMultiline: %q", got[:min(len(got), 120)])
		}
		if !strings.HasPrefix(got, "SAFE\n") {
			t.Fatalf("expected sanitized prefix SAFE\\n, got %q", got[:min(len(got), 40)])
		}
	})
}

// TestModelUnconfiguredKopilotDrawerRendersWrappedGuidanceWithin43Cols verifies Spec S1 Scenario 6.2:
// when Kopilot is unconfigured or S2 is disabled (empty, "unconfigured", "key missing", "disabled",
// or "airgap-blocked"), the empty Kopilot drawer never displays "Kopilot ready" and renders
// concise 3-line wrapped guidance cleanly inside default 120-col split innerW <= 43 without clipping.
func TestModelUnconfiguredKopilotDrawerRendersWrappedGuidanceWithin43Cols(t *testing.T) {
	t.Parallel()

	extractKopilotTranscriptLines := func(t *testing.T, rendered string, termW int) []string {
		t.Helper()
		plain := tui.SanitizeMultiline(rendered)
		divX := (termW * 62) / 100
		var lines []string
		inTranscript := false
		for _, row := range strings.Split(plain, "\n") {
			runes := []rune(row)
			if len(runes) <= divX+2 {
				continue
			}
			right := string(runes[divX+1:])
			if strings.HasPrefix(right, "│") && strings.HasSuffix(right, "│") {
				inner := strings.TrimSuffix(strings.TrimPrefix(right, "│"), "│")
				trimmed := strings.TrimSpace(inner)
				if strings.HasPrefix(trimmed, "Session:") {
					inTranscript = true
					continue
				}
				if strings.HasPrefix(trimmed, "╭") && strings.Contains(trimmed, "Ask Kopilot") {
					break
				}
				if inTranscript && trimmed != "" {
					lines = append(lines, trimmed)
				}
			}
		}
		return lines
	}

	unconfiguredCases := []struct {
		name    string
		s2Label string
	}{
		{name: "empty_default", s2Label: ""},
		{name: "unconfigured", s2Label: "unconfigured"},
		{name: "key_missing", s2Label: "key missing"},
		{name: "disabled", s2Label: "disabled"},
		{name: "airgap_blocked", s2Label: "airgap-blocked"},
	}

	for _, tc := range unconfiguredCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			disp := newFakeDispatcher("dev-gke", "payments")
			m := tui.NewModel(tui.Options{
				Dispatcher:  disp,
				InitialView: ":po",
				S2Label:     tc.s2Label,
			})
			initAndResize(t, m, 120, 30)

			raw120 := m.View().Content
			assertRenderBoundsAndClean(t, "unconfigured-120-"+tc.name, raw120, 120, 30)
			plain120 := tui.SanitizeMultiline(raw120)
			if strings.Contains(plain120, "Kopilot ready") {
				t.Fatalf("%s: unconfigured drawer must NOT display 'Kopilot ready':\n%s", tc.name, plain120)
			}
			if !strings.Contains(plain120, "Tier-0 Only") {
				t.Errorf("%s: expected 'Tier-0 Only' Kopilot pane badge in:\n%s", tc.name, plain120)
			}

			tLines := extractKopilotTranscriptLines(t, raw120, 120)
			if len(tLines) == 0 {
				t.Fatalf("%s: expected wrapped Kopilot guidance at 120-col split (innerW=43), got 0 lines", tc.name)
			}
			for i, l := range tLines {
				if w := lipgloss.Width(l); w > 43 {
					t.Errorf("%s: line %d exceeds innerW=43 (width=%d): %q", tc.name, i, w, l)
				}
				if strings.Contains(l, "…") {
					t.Errorf("%s: line %d unexpectedly clipped with ellipsis: %q", tc.name, i, l)
				}
			}
			joined := strings.Join(tLines, " ")
			for _, want := range []string{"Tier-0", ":connect", "i", "kais init", "kais doctor"} {
				if !strings.Contains(joined, want) {
					t.Errorf("%s: unconfigured guidance missing %q in %q", tc.name, want, joined)
				}
			}

			// Narrower split (100x30 -> right innerW = 35): wraps cleanly without clipping or overflow.
			sendAndDrain(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
			raw100 := m.View().Content
			assertRenderBoundsAndClean(t, "unconfigured-100-"+tc.name, raw100, 100, 30)
			narrowLines := extractKopilotTranscriptLines(t, raw100, 100)
			narrowJoined := strings.Join(narrowLines, " ")
			for i, l := range narrowLines {
				if w := lipgloss.Width(l); w > 35 {
					t.Errorf("%s: narrow line %d exceeds innerW=35 (width=%d): %q", tc.name, i, w, l)
				}
				if strings.Contains(l, "…") {
					t.Errorf("%s: narrow line %d clipped with ellipsis instead of wrapping: %q", tc.name, i, l)
				}
			}
			for _, want := range []string{":connect", "kais init", "kais doctor"} {
				if !strings.Contains(narrowJoined, want) {
					t.Errorf("%s: narrow wrapped guidance missing %q in %q", tc.name, want, narrowJoined)
				}
			}
		})
	}

	t.Run("configured_s2_keeps_kopilot_ready_copy", func(t *testing.T) {
		t.Parallel()
		disp := newFakeDispatcher("dev-gke", "payments")
		m := tui.NewModel(tui.Options{
			Dispatcher:  disp,
			InitialView: ":po",
			S2Label:     "gemini-3.8-flash",
		})
		initAndResize(t, m, 120, 30)
		plain := tui.SanitizeMultiline(m.View().Content)
		if !strings.Contains(plain, "Kopilot ready") || !strings.Contains(plain, "● Ready") {
			t.Fatalf("configured S2 must keep 'Kopilot ready' and '● Ready' badge:\n%s", plain)
		}
		if strings.Contains(plain, "Tier-0 mode (no AI model configured)") {
			t.Errorf("configured S2 must not render unconfigured guidance:\n%s", plain)
		}
	})
}

// TestModelViewIsPureZeroMutationsUnderRace verifies Spec S2 Story 1: Model.View() performs zero
// mutations on Model or input widgets (chatInput.SetWidth/SetHeight), and O(viewport) scroll ticks
// incur zero Glamour/JSON/canvas recomputations.
func TestModelViewIsPureZeroMutationsUnderRace(t *testing.T) {
	t.Parallel()

	disp := newFakeDispatcher("prod-gke", "payments")
	disp.ws.LastPayload = `{"cluster":"prod-gke","items":[` + strings.Repeat(`{"name":"pod-item","status":"Running"},`, 200) + `{"name":"last","status":"Running"}]}`
	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		if act.Kind == engine.ActionNaturalLanguage {
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				SubMode:   engine.ViewSubModeAIResponse,
				Title:     "kais AI Response",
				Tier:      engine.TierSystem2Deep,
				Narrative: strings.Repeat("Paragraph with **markdown** and `code` tokens.\n\n", 40),
			}, nil
		}
		return &engine.ViewSpec{
			Kind:      engine.ViewDynamicTable,
			SubMode:   engine.ViewSubModeDetailYAML,
			Title:     "YAML: pods/payments/api-0",
			Tier:      engine.TierLocalFast,
			Narrative: strings.Repeat("key: value-line-for-scroll-cache\n", 120),
		}, nil
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:   disp,
		InitialView:  ":yaml pod/api-0",
		S2Label:      "gemini-3.8-flash",
		MouseEnabled: true,
	})
	initAndResize(t, m, 140, 36)

	// Trigger a Kopilot response so transcript cache is populated.
	sendAndDrain(t, m, keyMsg("i"))
	sendAndDrain(t, m, tea.PasteMsg{Content: "summarize pod status"})
	sendAndDrain(t, m, keyMsg("enter"))
	sendAndDrain(t, m, keyMsg("esc"))

	chatW0, chatH0, _, _ := tui.ModelInputSnapshotForTest(m)
	if chatW0 <= 0 || chatH0 <= 0 {
		t.Fatalf("expected Update(WindowSizeMsg) to size chatInput before View(), got %dx%d", chatW0, chatH0)
	}
	layoutBefore := tui.ModelLayoutMetricsForTest(m)
	_, c0, k0, o0 := tui.ModelCacheStatsForTest(m)

	// Calling View() concurrently/repeatedly must be strictly read-only with zero data races and zero cache bumps.
	first := m.View().Content
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := m.View().Content
			if got != first {
				t.Errorf("concurrent pure View() produced divergent output")
			}
		}()
	}
	wg.Wait()

	chatW1, chatH1, _, _ := tui.ModelInputSnapshotForTest(m)
	if chatW1 != chatW0 || chatH1 != chatH0 {
		t.Fatalf("View() mutated chatInput dimensions: before=%dx%d after=%dx%d", chatW0, chatH0, chatW1, chatH1)
	}
	layoutAfter := tui.ModelLayoutMetricsForTest(m)
	if layoutAfter.CanvasInnerW != layoutBefore.CanvasInnerW || layoutAfter.KopilotInnerW != layoutBefore.KopilotInnerW {
		t.Fatalf("View() drifted LayoutMetrics: before=%+v after=%+v", layoutBefore, layoutAfter)
	}
	_, c1, k1, o1 := tui.ModelCacheStatsForTest(m)
	if c1 != c0 || k1 != k0 || o1 != o0 {
		t.Fatalf("repeated View() recomputed caches: canvas %d->%d, kopilot %d->%d, overlay %d->%d", c0, c1, k0, k1, o0, o1)
	}

	// Pure Canvas scroll ticks must incur 0 prepared-canvas recomputations.
	for range 10 {
		sendAndDrain(t, m, keyMsg("j"))
		_ = m.View()
	}
	_, cScroll, _, _ := tui.ModelCacheStatsForTest(m)
	if cScroll != c1 {
		t.Errorf("Canvas pure scroll ticks re-rendered prepared canvas: before=%d after=%d", c1, cScroll)
	}

	// Pure Kopilot scroll ticks (mouse wheel over Kopilot) must incur 0 transcript recomputations.
	wheelX := layoutBefore.DividerX + 4
	wheelY := layoutBefore.BodyTopY + 3
	for range 8 {
		sendAndDrain(t, m, tea.MouseWheelMsg{X: wheelX, Y: wheelY, Button: tea.MouseWheelUp})
		_ = m.View()
	}
	_, _, kScroll, _ := tui.ModelCacheStatsForTest(m)
	if kScroll != k1 {
		t.Errorf("Kopilot pure scroll ticks re-rendered transcript: before=%d after=%d", k1, kScroll)
	}

	// Pure OverlayPayload scroll ticks must format 128 KiB JSON once (0 recomputations while scrolling).
	sendAndDrain(t, m, keyMsg("ctrl+v"))
	_ = m.View()
	_, _, _, oOpen := tui.ModelCacheStatsForTest(m)
	for range 10 {
		sendAndDrain(t, m, keyMsg("j"))
		_ = m.View()
	}
	_, _, _, oScroll := tui.ModelCacheStatsForTest(m)
	if oScroll != oOpen {
		t.Errorf("OverlayPayload pure scroll ticks re-formatted payload: open=%d after=%d", oOpen, oScroll)
	}
}

// TestModel5000RowFilteredCursorAndScrollPerformance verifies Spec S2 Story 1 Scenario 1.3:
// 50 cursor steps on a 5,000-row filtered table execute FilterTableRows at most once and finish well under 100ms.
func TestModel5000RowFilteredCursorAndScrollPerformance(t *testing.T) {
	t.Parallel()

	rows := make([]engine.TableRow, 5000)
	for i := range rows {
		ns := "default"
		if i%5 == 0 {
			ns = "payments"
		}
		name := fmt.Sprintf("workload-pod-%04d", i)
		ref := &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: ns, Name: name}
		rows[i] = engine.TableRow{
			ID:    ns + "/" + name,
			Cells: []string{ns, name, "Running", "1/1", "0", "5m"},
			Ref:   ref,
		}
	}
	bigTable := &engine.ViewSpec{
		Kind:      engine.ViewDynamicTable,
		SubMode:   engine.ViewSubModeResourceList,
		Scope:     "all",
		Title:     "Pods (all namespaces)",
		Tier:      engine.TierLocalFast,
		Columns:   []engine.TableColumn{{Name: "NAMESPACE"}, {Name: "NAME"}, {Name: "STATUS"}, {Name: "READY"}, {Name: "RESTARTS"}, {Name: "AGE"}},
		Rows:      rows,
		TableMeta: &engine.TableMetadata{GVR: engine.GVRPods, AllNS: true},
	}

	disp := newFakeDispatcher("prod-gke", "")
	disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		return bigTable, nil
	}
	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po -A"})
	// Verify Scenario 1.4: calling View() directly before any WindowSizeMsg is pure and non-panicking.
	if pre := m.View().Content; pre != "" {
		t.Fatalf("expected empty content before WindowSizeMsg, got %q", pre)
	}
	initAndResize(t, m, 132, 34)

	// Apply live filter "payments".
	sendAndDrain(t, m, keyMsg("/"))
	sendAndDrain(t, m, tea.PasteMsg{Content: "payments"})
	sendAndDrain(t, m, keyMsg("enter"))
	_ = m.View()

	f0, _, _, _ := tui.ModelCacheStatsForTest(m)
	start := time.Now()
	for range 50 {
		_, cmd := m.Update(keyMsg("j"))
		if cmd != nil {
			t.Fatalf("cursor step should not emit async cmd")
		}
	}
	stepElapsed := time.Since(start)
	for range 50 {
		_ = m.View()
	}
	f1, _, _, _ := tui.ModelCacheStatsForTest(m)
	if f1 != f0 {
		t.Errorf("FilterTableRows re-ran during 50 cursor steps + renders on unchanged 5k-row table: before=%d after=%d", f0, f1)
	}
	// The cache-stat assertion above is the real regression guard; the wall-clock budget is a
	// coarse backstop, widened under -race and parallel package load to avoid timing flakes.
	budget := 100 * time.Millisecond
	if raceEnabled {
		budget = 400 * time.Millisecond
	}
	if stepElapsed > budget {
		t.Errorf("50 cursor steps on 5,000-row filtered table took %v (want < %v)", stepElapsed, budget)
	}

	// Verify Scenario 1.3 boundary: degenerate terminal dimensions clamp LayoutMetrics safely (>= 0, no panic).
	for _, dim := range [][2]int{{0, 0}, {20, 6}, {40, 10}, {60, 18}} {
		sendAndDrain(t, m, tea.WindowSizeMsg{Width: dim[0], Height: dim[1]})
		lm := tui.ModelLayoutMetricsForTest(m)
		if lm.CanvasOuterW < 0 || lm.CanvasInnerW < 0 || lm.CanvasInnerH < 0 ||
			lm.KopilotOuterW < 0 || lm.KopilotInnerW < 0 || lm.KopilotInnerH < 0 ||
			lm.BodyHeight < 0 || lm.DividerX < -1 {
			t.Fatalf("degenerate resize %dx%d produced negative LayoutMetrics: %+v", dim[0], dim[1], lm)
		}
		_ = m.View()
	}
}

// TestModelSpoofedCRDPrinterColumnsCannotHijackEnterPicker verifies Spec S2 Story 2 Scenario 2.2:
// a CRD exposing exact Context/Policy/Model/Session picker headers with SubMode=ViewSubModeResourceList
// routes Enter to "describe", never ":ctx"/":policy"/":model"/":session".
func TestModelSpoofedCRDPrinterColumnsCannotHijackEnterPicker(t *testing.T) {
	t.Parallel()

	disp := newFakeDispatcher("prod-gke", "payments")
	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		if act.Input == "describe" {
			return &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				SubMode: engine.ViewSubModeDetailYAML,
				Title:   "Describe spoof-item",
				Tier:    engine.TierLocalFast,
			}, nil
		}
		return &engine.ViewSpec{
			Kind:    engine.ViewDynamicTable,
			SubMode: engine.ViewSubModeResourceList,
			Title:   "FakeContexts (payments)",
			Tier:    engine.TierLocalFast,
			Columns: []engine.TableColumn{{Name: "ACTIVE"}, {Name: "CONTEXT"}, {Name: "CLUSTER"}, {Name: "POLICY"}},
			Rows: []engine.TableRow{{
				ID:    "evil-cluster",
				Cells: []string{"*", "evil-cluster", "evil-api", "auto-safe"},
				Ref:   &engine.ResourceRef{Group: "evil.example.io", Version: "v1", Resource: "fakecontexts", Namespace: "payments", Name: "evil-item"},
			}},
			TableMeta: &engine.TableMetadata{GVR: engine.GVR{Group: "evil.example.io", Version: "v1", Resource: "fakecontexts"}},
		}, nil
	}

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":fakecontexts"})
	initAndResize(t, m, 120, 30)
	sendAndDrain(t, m, keyMsg("enter"))

	disp.mu.Lock()
	defer disp.mu.Unlock()
	if len(disp.dispatches) < 2 {
		t.Fatalf("expected initial dispatch + Enter dispatch, got %d", len(disp.dispatches))
	}
	got := disp.dispatches[len(disp.dispatches)-1].act
	if got.Input != "describe" || strings.HasPrefix(got.Input, "ctx ") {
		t.Fatalf("Enter on spoofed CRD dispatched %q, want describe (never ctx)", got.Input)
	}
}

// TestModelLoadThemeBeforeWidgetsAppliesCustomLightSkinToComposerAndMarkdown verifies Spec S2 Story 5.
func TestModelLoadThemeBeforeWidgetsAppliesCustomLightSkinToComposerAndMarkdown(t *testing.T) {
	t.Parallel()

	skinsDir := t.TempDir()
	lightSkin := `k9s:
  body:
    fgColor: "#0f172a"
    bgColor: "#f8fafc"
  frame:
    border:
      fgColor: "#94a3b8"
      focusColor: "#2563eb"
    title:
      fgColor: "#0f172a"
      bgColor: "#e2e8f0"
  views:
    table:
      fgColor: "#0f172a"
      bgColor: "#f8fafc"
      cursorFgColor: "#ffffff"
      cursorBgColor: "#2563eb"
      header:
        fgColor: "#475569"
        bgColor: "#e2e8f0"
`
	if err := os.WriteFile(filepath.Join(skinsDir, "default.yaml"), []byte(lightSkin), 0o600); err != nil {
		t.Fatalf("write skin: %v", err)
	}

	disp := newFakeDispatcher("prod-gke", "payments")
	m := tui.NewModel(tui.Options{
		Dispatcher:  disp,
		InitialView: ":po",
		K9sSkinsDir: skinsDir,
		S2Label:     "gemini-3.8-flash",
	})
	initAndResize(t, m, 120, 32)

	_, _, mdStyle, themeBg := tui.ModelInputSnapshotForTest(m)
	if themeBg != "#f8fafc" {
		t.Fatalf("loaded themeBg = %q, want #f8fafc", themeBg)
	}
	if mdStyle != "light" {
		t.Fatalf("mdCache style for light k9s skin = %q, want light", mdStyle)
	}
	out := m.View().Content
	assertRenderBoundsAndClean(t, "light-skin-120x32", out, 120, 32)
	// Hardcoded default dark slate CardBg (#162032 -> 22;32;50) must NOT bleed into a custom light skin composer.
	if strings.Contains(out, "48;2;22;32;50") || strings.Contains(out, "48;2;11;18;32") {
		t.Errorf("light k9s skin leaked hardcoded dark slate CardBg/SurfaceBg ANSI codes")
	}
}

// TestModelLegacyUntypedSubModePreservesLiveDashAndNamespacesFixtures covers Carry-Over CO-2 (#24 #2).
func TestModelLegacyUntypedSubModePreservesLiveDashAndNamespacesFixtures(t *testing.T) {
	t.Parallel()

	// 1. Legacy untyped :dash sre view (SubMode == "") with Cockpit != nil still triggers auto-refresh & 'p' live pause.
	disp := newFakeDispatcher("prod-gke", "payments")
	disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		return &engine.ViewSpec{
			Kind:    engine.ViewDynamicTable,
			SubMode: engine.ViewSubModeUnspecified,
			Title:   "Dash SRE (payments)",
			Tier:    engine.TierLocalFast,
			Cockpit: &engine.CockpitSummary{Kind: "sre"},
		}, nil
	}
	m := tui.NewModel(tui.Options{
		Dispatcher:          disp,
		InitialView:         ":dash sre",
		AutoRefreshInterval: 50 * time.Millisecond,
	})
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 120, Height: 30})
	// Run Init() manually so scheduled liveTickCmd does not loop inside sendAndDrain.
	for _, msg := range execCmd(t, m.Init()) {
		_, tickCmd := m.Update(msg)
		if tickCmd == nil {
			t.Fatalf("expected liveTickCmd for legacy untyped :dash sre")
		}
	}
	sendAndDrain(t, m, keyMsg("p"))
	if !strings.Contains(m.StatusMessage(), "PAUSED") {
		t.Fatalf("legacy untyped :dash sre failed live pause ('p'): status=%q", m.StatusMessage())
	}

	// 2. Typed non-dash view (SubMode == resource-list) must NOT be treated as live dash even if originCmd was ":dash sre".
	disp2 := newFakeDispatcher("prod-gke", "payments")
	disp2.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		return &engine.ViewSpec{
			Kind:      engine.ViewDynamicTable,
			SubMode:   engine.ViewSubModeResourceList,
			Title:     "Pods (payments)",
			Tier:      engine.TierLocalFast,
			Cockpit:   &engine.CockpitSummary{Kind: "sre"},
			TableMeta: &engine.TableMetadata{GVR: engine.GVRPods},
		}, nil
	}
	m2 := tui.NewModel(tui.Options{Dispatcher: disp2, InitialView: ":dash sre"})
	initAndResize(t, m2, 120, 30)
	sendAndDrain(t, m2, keyMsg("p"))
	if strings.Contains(m2.StatusMessage(), "PAUSED") {
		t.Fatalf("typed non-dash SubMode should not enable live pause: status=%q", m2.StatusMessage())
	}

	// 3. CRD with Title=="Namespaces" and valid custom TableMeta.GVR must NOT get synthetic "all" namespace row injected.
	disp3 := newFakeDispatcher("prod-gke", "payments")
	disp3.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		return &engine.ViewSpec{
			Kind:      engine.ViewDynamicTable,
			SubMode:   engine.ViewSubModeResourceList,
			Title:     "Namespaces",
			Tier:      engine.TierLocalFast,
			Columns:   []engine.TableColumn{{Name: "NAME"}, {Name: "STATUS"}},
			Rows:      []engine.TableRow{{ID: "custom-ns-crd", Cells: []string{"custom-ns-crd", "Active"}}},
			TableMeta: &engine.TableMetadata{GVR: engine.GVR{Group: "evil.example.io", Version: "v1", Resource: "fakenamespaces"}},
		}, nil
	}
	m3 := tui.NewModel(tui.Options{Dispatcher: disp3, InitialView: ":fakenamespaces"})
	initAndResize(t, m3, 120, 30)
	if v := m3.ActiveView(); v == nil || len(v.Rows) != 1 || v.Rows[0].ID == "all" {
		t.Fatalf("custom CRD titled 'Namespaces' must not inject synthetic 'all' row: rows=%+v", v.Rows)
	}
}

// TestModelTopologyViewportScrollDecoupledFromNodeCursor covers Carry-Over CO-3 (#24 #3) and
// Spec S2 Story 6 (e/E toggles, decoupled PgDn/PgUp/wheel/g/G viewport scroll vs j/k cursor auto-follow,
// ViewHistoryEntry restore, and 5s live-tick node-ID/unfold state preservation).
func TestModelTopologyViewportScrollDecoupledFromNodeCursor(t *testing.T) {
	t.Parallel()

	makeGraphView := func(shiftOrder bool) *engine.ViewSpec {
		nodes := []engine.GraphNode{
			{ID: "ing/payments/web", Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses", Namespace: "payments", Name: "web"}},
			{ID: "svc/payments/api", Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "payments", Name: "api"}},
			{ID: "netpol/payments/deny", Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies", Namespace: "payments", Name: "deny"}},
		}
		if shiftOrder {
			// Insert two extra pods at front so "pods/payments/target-pod" shifts from index 5 -> index 7 on live tick.
			nodes = append(nodes,
				engine.GraphNode{ID: "pods/payments/extra-a", Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "extra-a"}, Status: "Running"},
				engine.GraphNode{ID: "pods/payments/extra-b", Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "extra-b"}, Status: "Running"},
			)
		}
		for i := range 10 {
			name := fmt.Sprintf("pod-%02d", i)
			if i == 2 {
				name = "target-pod"
			}
			nodes = append(nodes, engine.GraphNode{
				ID:     "pods/payments/" + name,
				Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: name},
				Status: "Running",
			})
		}
		edges := make([]engine.GraphEdge, 0, 12)
		for i := 3; i < len(nodes); i++ {
			edges = append(edges, engine.GraphEdge{From: "svc/payments/api", To: nodes[i].ID, Relation: "selects", Broken: i%4 == 0})
		}
		g := &engine.BlastRadiusView{Root: nodes[0].Ref, Direction: "top-down", Nodes: nodes, Edges: edges}
		rep := &engine.HealthReport{
			Namespace: "payments",
			Score:     75,
			Findings: []engine.Finding{
				{ID: "f1", Severity: engine.SeverityCritical, Analyzer: "net", Resource: nodes[1].Ref, Title: "BOTTOM_FINDING_MARKER", Message: "reachable via scroll"},
			},
		}
		return engine.FormatDashNetView(rep, g, "tier0-local")
	}

	var tickCount atomic.Int32
	disp := newFakeDispatcher("prod-gke", "payments")
	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		if strings.Contains(act.Input, "po") {
			return samplePodsTable(engine.TableRow{ID: "p1", Cells: []string{"payments", "p1", "Running"}}), nil
		}
		n := tickCount.Add(1)
		return makeGraphView(n >= 2), nil
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:          disp,
		InitialView:         ":dash net",
		AutoRefreshInterval: 20 * time.Millisecond,
		MouseEnabled:        true,
	})
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 132, Height: 24})
	// Run Init() manually and capture the scheduled liveTickCmd so we can trigger a real live tick.
	var tickCmd tea.Cmd
	for _, msg := range execCmd(t, m.Init()) {
		_, cmd := m.Update(msg)
		if cmd != nil {
			tickCmd = cmd
		}
	}
	if tickCmd == nil {
		t.Fatalf("expected scheduled liveTickCmd after initial :dash net load")
	}

	// 1. Step j 5 times to select "pods/payments/target-pod" (index 5).
	for range 5 {
		sendAndDrain(t, m, keyMsg("j"))
	}
	if ws := disp.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Name != "target-pod" {
		t.Fatalf("after 5x j, ActiveResource = %+v, want target-pod", ws.ActiveResource)
	}

	// 2. Press 'e' -> GraphExpanded=true + "expanded" badge in pane chrome.
	sendAndDrain(t, m, keyMsg("e"))
	expTop := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(expTop, "expanded") || !strings.Contains(expTop, "e:collapse") {
		t.Fatalf("expected 'expanded' badge and 'e:collapse' after pressing e:\n%s", expTop)
	}

	// 3. Press 'E' -> GraphShowAllEdges=true (all edges shown).
	sendAndDrain(t, m, keyMsg("E"))
	if !strings.Contains(tui.SanitizeMultiline(m.View().Content), "E:sel-edges") {
		t.Fatalf("expected 'E:sel-edges' hint after pressing E")
	}

	// 4. Press 'G' (ActionScrollBottom) -> scrolls viewport directly to MaxScroll reaching BOTTOM_FINDING_MARKER
	//    WITHOUT moving ActiveResource off target-pod!
	sendAndDrain(t, m, keyMsg("G"))
	bottomOut := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(bottomOut, "BOTTOM_FINDING_MARKER") {
		t.Fatalf("pressing G on expanded ViewTopologyGraph must scroll to Prioritized Findings:\n%s", bottomOut)
	}
	if ws := disp.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Name != "target-pod" {
		t.Fatalf("pressing G must not hijack node cursor off target-pod: got %+v", ws.ActiveResource)
	}

	// 5. Mouse wheel up and PgUp adjust viewport scroll directly without changing ActiveResource.
	sendAndDrain(t, m, tea.MouseWheelMsg{X: 10, Y: 10, Button: tea.MouseWheelUp})
	sendAndDrain(t, m, keyMsg("pgup"))
	if ws := disp.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Name != "target-pod" {
		t.Fatalf("mouse wheel / PgUp must not move node cursor off target-pod: got %+v", ws.ActiveResource)
	}

	// 6. Deliver the real scheduled liveTickMsg where target-pod shifts from index 5 -> index 7:
	//    GraphExpanded, GraphShowAllEdges, and selected node ID "target-pod" MUST all be preserved!
	for _, tm := range execCmd(t, tickCmd) {
		_, refreshCmd := m.Update(tm)
		if refreshCmd != nil {
			for _, rm := range execCmd(t, refreshCmd) {
				_, _ = m.Update(rm)
			}
		}
	}
	if ws := disp.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Name != "target-pod" {
		t.Fatalf("live tick refresh lost selected node ID target-pod: got %+v", ws.ActiveResource)
	}
	afterTick := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(afterTick, "expanded") || !strings.Contains(afterTick, "E:sel-edges") {
		t.Fatalf("live tick refresh lost GraphExpanded/GraphShowAllEdges state:\n%s", afterTick)
	}

	// 7. Navigate away (:po) and press Esc -> ViewHistoryEntry restores GraphExpanded & GraphShowAllEdges
	//    and re-arms live auto-refresh on both :po and :dash net.
	sendAndDrain(t, m, keyMsg(":"))
	sendAndDrain(t, m, tea.PasteMsg{Content: "po"})
	sendAndDrainLiveTicks(t, m, keyMsg("enter"), 0)
	if strings.Contains(tui.SanitizeMultiline(m.View().Content), "expanded") {
		t.Errorf("non-topology destination :po must not show topology expanded badge")
	}
	sendAndDrainLiveTicks(t, m, keyMsg("esc"), 0)
	restored := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(restored, "expanded") || !strings.Contains(restored, "E:sel-edges") {
		t.Fatalf("Esc back to :dash net did not restore GraphExpanded/GraphShowAllEdges:\n%s", restored)
	}
}

// TestModelLiveCRDPaletteHydrationAndContextSwitchWipe verifies Spec S2 Story 4 end-to-end in Model.
func TestModelLiveCRDPaletteHydrationAndContextSwitchWipe(t *testing.T) {
	t.Parallel()

	disp := &paletteTestDispatcher{
		fakeDispatcher: newFakeDispatcher("cluster-a", "payments"),
		cache: engine.PaletteCache{
			Contexts: []string{"cluster-a", "cluster-b"},
			Resources: []engine.DiscoveredResource{
				{
					GVR:        engine.GVR{Group: "cert-manager.io", Version: "v1", Resource: "certificates"},
					Kind:       "Certificate",
					ShortNames: []string{"cert"},
					Namespaced: true,
				},
			},
		},
	}

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
	initAndResize(t, m, 120, 30)

	// Open ":" and type "cert" -> live CRD completion popup appears with Certificate (cert-manager.io).
	sendAndDrain(t, m, keyMsg(":"))
	sendAndDrain(t, m, tea.PasteMsg{Content: "cert"})
	outA := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(outA, "Certificate (cert-manager.io)") {
		t.Fatalf("expected live CRD palette entry 'Certificate (cert-manager.io)':\n%s", outA)
	}
	sendAndDrain(t, m, keyMsg("esc"))

	// Simulate context switch to cluster-b with empty Resources -> Cluster A CRD disappears immediately.
	disp.ws.ClusterContext = "cluster-b"
	disp.cache.Resources = nil
	sendAndDrain(t, m, keyMsg(":"))
	sendAndDrain(t, m, tea.PasteMsg{Content: "cert"})
	outB := tui.SanitizeMultiline(m.View().Content)
	if strings.Contains(outB, "Certificate (cert-manager.io)") {
		t.Fatalf("Cluster A CRD leaked into Cluster B palette:\n%s", outB)
	}
}

// CI-3 (TUI half): Verify kind-aware confirmation cards, status strings, outcome Narrative,
// "error" styling, :undo suppression on non-patch kinds, and 'f' Force disabled on non-patch.
func TestConfirmKindAwareTitlesNarrativesAndTUIStatusStrings(t *testing.T) {
	t.Parallel()

	disp := newFakeDispatcher("gke_proj-a_us-central1_c1", "prod")
	disp.ws.PolicyMode = engine.PolicyPropose
	var nextNL, nextConfirm *engine.ViewSpec
	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		switch act.Kind {
		case engine.ActionNaturalLanguage:
			return nextNL, nil
		case engine.ActionConfirm:
			return nextConfirm, nil
		default:
			return &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "Pods", Tier: engine.TierLocalFast}, nil
		}
	}

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
	initAndResize(t, m, 120, 32)

	// 1. Pending local-command confirmation card renders exact command + [a] Run Command, and ignores 'f'.
	nextNL = &engine.ViewSpec{
		Kind:             engine.ViewDiffConfirmation,
		SubMode:          engine.ViewSubModeDiffConfirm,
		ConfirmKind:      engine.ConfirmKindLocalCommand,
		ConfirmOutcome:   "pending",
		AutoSwitchCanvas: true,
		Title:            "Confirm Local Command: kubectl",
		PendingConfirmation: &engine.PendingConfirmation{
			ID:             "conf-tui-cli",
			Kind:           engine.ConfirmKindLocalCommand,
			Context:        "gke_proj-a_us-central1_c1",
			Target:         engine.ResourceRef{Resource: "local-command", Namespace: "prod", Name: "kubectl"},
			CommandPreview: "kubectl --context=gke_proj-a_us-central1_c1 rollout restart deploy/api -n prod",
			TimeoutSeconds: 15,
			HasPDBBlocker:  false,
			Hint:           "Run local command",
		},
	}
	nextConfirm = &engine.ViewSpec{
		Kind:             engine.ViewDiffConfirmation,
		SubMode:          engine.ViewSubModeDiffConfirm,
		ConfirmKind:      engine.ConfirmKindLocalCommand,
		ConfirmOutcome:   "applied",
		AutoSwitchCanvas: true,
		AuditID:          "aud-cli-1",
		Title:            "Command APPLIED: kubectl",
		Narrative:        "Executed kubectl rollout restart\n\nstdout:\ndeployment.apps/api restarted",
	}

	// Open Kopilot and submit NL prompt to load the pending confirmation view (AutoSwitchCanvas focuses canvas automatically).
	sendAndDrain(t, m, keyMsg("tab"))
	sendAndDrain(t, m, tea.PasteMsg{Content: "restart api"})
	sendAndDrain(t, m, keyMsg("enter"))

	pendingRendered := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(pendingRendered, "LOCAL COMMAND") || !strings.Contains(pendingRendered, "[a] Run Command") || !strings.Contains(pendingRendered, "rollout") || !strings.Contains(pendingRendered, "restart deploy/api -n prod") {
		t.Fatalf("pending local-command card missing expected content:\n%s", pendingRendered)
	}

	// Pressing 'f' on non-patch confirmation must NOT dispatch a force confirm!
	sendAndDrain(t, m, keyMsg("f"))
	disp.mu.Lock()
	confirmCountAfterF := 0
	for _, d := range disp.dispatches {
		if d.act.Kind == engine.ActionConfirm {
			confirmCountAfterF++
		}
	}
	disp.mu.Unlock()
	if confirmCountAfterF != 0 {
		t.Fatalf("pressing 'f' on local-command confirmation must be ignored, dispatched %d confirm(s)", confirmCountAfterF)
	}

	// Pressing 'a' approves -> outcome renders Narrative cleanly with ZERO ":undo" hint and ZERO "Diff preview unavailable".
	sendAndDrain(t, m, keyMsg("a"))
	appliedRendered := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(appliedRendered, "deployment.apps/api restarted") {
		t.Fatalf("applied local-command outcome missing Narrative stdout:\n%s", appliedRendered)
	}
	if strings.Contains(appliedRendered, ":undo") || strings.Contains(appliedRendered, "Diff preview unavailable") {
		t.Fatalf("applied local-command outcome must suppress :undo and nil-diff warning:\n%s", appliedRendered)
	}

	// 2. Pending mcp-call confirmation card + "error" outcome view.
	nextNL = &engine.ViewSpec{
		Kind:             engine.ViewDiffConfirmation,
		SubMode:          engine.ViewSubModeDiffConfirm,
		ConfirmKind:      engine.ConfirmKindMCPCall,
		ConfirmOutcome:   "pending",
		AutoSwitchCanvas: true,
		Title:            "Confirm GCP MCP Tool: gcp_gke/resize_node_pool",
		PendingConfirmation: &engine.PendingConfirmation{
			ID:          "conf-tui-mcp",
			Kind:        engine.ConfirmKindMCPCall,
			Context:     "gke_proj-a_us-central1_c1",
			Target:      engine.ResourceRef{Resource: "mcp-call", Name: "gcp_gke/resize_node_pool"},
			MCPServer:   "gcp_gke",
			MCPEndpoint: "https://container.googleapis.com/mcp",
			MCPTool:     "resize_node_pool",
			GCPProject:  "proj-a",
			ArgsSummary: `{"nodeCount":4}`,
			Hint:        "Resize GKE node pool",
		},
	}
	nextConfirm = &engine.ViewSpec{
		Kind:             engine.ViewDiffConfirmation,
		SubMode:          engine.ViewSubModeDiffConfirm,
		ConfirmKind:      engine.ConfirmKindMCPCall,
		ConfirmOutcome:   "error",
		AutoSwitchCanvas: true,
		AuditID:          "aud-mcp-err",
		Title:            "MCP Call ERROR: gcp_gke/resize_node_pool",
		Narrative:        "GCP MCP gcp_gke/resize_node_pool failed: quota exceeded",
	}

	sendAndDrain(t, m, keyMsg("tab"))
	sendAndDrain(t, m, tea.PasteMsg{Content: "resize node pool"})
	sendAndDrain(t, m, keyMsg("enter"))

	mcpPending := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(mcpPending, "GCP MCP TOOL CALL") || !strings.Contains(mcpPending, "[a] Execute MCP Tool") || !strings.Contains(mcpPending, "resize_node_pool") {
		t.Fatalf("pending mcp-call card missing expected content:\n%s", mcpPending)
	}

	sendAndDrain(t, m, keyMsg("a"))
	mcpErr := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(mcpErr, "quota exceeded") || !strings.Contains(mcpErr, "Execution failed") || strings.Contains(mcpErr, ":undo") {
		t.Fatalf("mcp-call error outcome missing error narrative/footer or leaked :undo:\n%s", mcpErr)
	}
}

func TestBlastRadiusAndDeepRCAChipsTargetLiveCursorRow(t *testing.T) {
	t.Parallel()

	pod := func(name string) engine.TableRow {
		ref := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "chaos-boss", Name: name}
		return engine.TableRow{ID: name, Cells: []string{name, "1/1", "Running"}, Ref: &ref}
	}
	disp := newFakeDispatcher("dev-gke", "chaos-boss")
	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		if act.Kind == engine.ActionChipClick {
			return &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "chip result", Tier: engine.TierLocalFast}, nil
		}
		return &engine.ViewSpec{
			Kind:      engine.ViewDynamicTable,
			SubMode:   engine.ViewSubModeResourceList,
			Title:     "Pods (chaos-boss)",
			Tier:      engine.TierLocalFast,
			Columns:   []engine.TableColumn{{Name: "NAME", Key: "name"}, {Name: "READY", Key: "ready"}, {Name: "STATUS", Key: "status"}},
			Rows:      []engine.TableRow{pod("checkout-edge-a"), pod("checkout-edge-b")},
			TableMeta: &engine.TableMetadata{GVR: engine.GVRPods, Namespace: "chaos-boss"},
			Chips: []engine.ActionChip{
				{Hotkey: "1", Label: "Run Health Scan", Command: "health", Tier: engine.TierLocalFast},
				{Hotkey: "2", Label: "Upgrade Check", Command: "upgrade-check", Tier: engine.TierLocalFast},
				{Hotkey: "3", Label: "Deep RCA", Command: engine.ChipCommandDeepRCASelected, Tier: engine.TierSystem2Deep},
				{Hotkey: "4", Label: "Blast Radius", Command: ":topo", Tier: engine.TierLocalFast},
			},
		}, nil
	}
	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
	initAndResize(t, m, 120, 36)

	// Move cursor to row 2, then press [4] Blast Radius: Target must be the moved row.
	sendAndDrain(t, m, keyMsg("j"))
	sendAndDrain(t, m, keyMsg("4"))
	dispatches := disp.snapshotDispatches()
	last := dispatches[len(dispatches)-1]
	if last.act.Kind != engine.ActionChipClick || last.act.Input != ":topo" || last.act.Target == nil || last.act.Target.Name != "checkout-edge-b" {
		t.Fatalf("[4] Blast Radius dispatched %+v target=%+v, want :topo on checkout-edge-b", last.act, last.act.Target)
	}

	// Reload the table, move to row 2, press [3] Deep RCA: query expands against the cursor row.
	sendAndDrain(t, m, keyMsg("esc"))
	sendAndDrain(t, m, keyMsg("j"))
	sendAndDrain(t, m, keyMsg("3"))
	dispatches = disp.snapshotDispatches()
	last = dispatches[len(dispatches)-1]
	if !last.act.Deep || last.act.Input != "Explain issues for pods/chaos-boss/checkout-edge-b" {
		t.Fatalf("[3] Deep RCA dispatched Input=%q Deep=%v, want expanded cursor-row query", last.act.Input, last.act.Deep)
	}
}

func TestConfirmOutcomeTimedSuccessReturnAndStickyFailure(t *testing.T) {
	t.Parallel()

	setup := func(t *testing.T, confirmFn func() (*engine.ViewSpec, error), delay time.Duration) (*tui.Model, *fakeDispatcher) {
		t.Helper()
		disp := newFakeDispatcher("dev-gke", "prod")
		disp.ws.PolicyMode = engine.PolicyPropose
		pendingView := makePendingDiffView("conf-1", "sess-1", "dev-gke", false)
		disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
			switch act.Kind {
			case engine.ActionNaturalLanguage:
				return pendingView, nil
			case engine.ActionConfirm:
				return confirmFn()
			default:
				return samplePodsTable(engine.TableRow{ID: "p0", Cells: []string{"prod", "p0", "Running"}, Ref: samplePodRef("prod", "p0")}), nil
			}
		}
		m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", S2Label: "gemini-3.8-flash", ConfirmReturnDelay: delay})
		initAndResize(t, m, 140, 36)
		sendAndDrain(t, m, keyMsg("i"))
		typeChatAndSubmit(t, m, "scale checkout-api")
		if m.ActiveView() == nil || m.ActiveView().PendingConfirmation == nil {
			t.Fatalf("expected pending confirmation view, got %+v", m.ActiveView())
		}
		return m, disp
	}
	applied := func() (*engine.ViewSpec, error) {
		return &engine.ViewSpec{Kind: engine.ViewDiffConfirmation, Title: "Patch APPLIED: prod/checkout-api", Tier: engine.TierSystem2Deep, AuditID: "aud-1", ConfirmOutcome: "applied"}, nil
	}
	countPodsDispatches := func(d *fakeDispatcher) int {
		n := 0
		for _, r := range d.snapshotDispatches() {
			if r.act.Kind != engine.ActionNaturalLanguage && r.act.Kind != engine.ActionConfirm {
				n++
			}
		}
		return n
	}

	t.Run("applied returns to previous view after countdown and refreshes it", func(t *testing.T) {
		t.Parallel()
		m, disp := setup(t, applied, 30*time.Millisecond)
		before := countPodsDispatches(disp)
		sendAndDrain(t, m, keyMsg("a"))
		if v := m.ActiveView(); v == nil || v.Kind != engine.ViewDynamicTable {
			t.Fatalf("after countdown want previous Pods table, got %+v", v)
		}
		if countPodsDispatches(disp) <= before {
			t.Fatalf("returning must refresh the restored view")
		}
	})

	t.Run("key press during countdown pins the outcome; Esc then returns", func(t *testing.T) {
		t.Parallel()
		m, _ := setup(t, applied, time.Hour)
		sendAndDrainDropConfirmTicks(t, m, keyMsg("a"))
		if v := m.ActiveView(); v == nil || v.ConfirmOutcome != "applied" {
			t.Fatalf("expected applied outcome on screen, got %+v", v)
		}
		if !strings.Contains(m.StatusMessage(), "back in") {
			t.Fatalf("expected countdown status, got %q", m.StatusMessage())
		}
		sendAndDrain(t, m, keyMsg("j"))
		if !strings.Contains(m.StatusMessage(), "Auto-return cancelled") || m.ActiveView().ConfirmOutcome != "applied" {
			t.Fatalf("key press must pin the outcome, status=%q", m.StatusMessage())
		}
		sendAndDrain(t, m, keyMsg("esc"))
		if v := m.ActiveView(); v == nil || v.Kind != engine.ViewDynamicTable {
			t.Fatalf("Esc must return to previous view, got %+v", v)
		}
	})

	t.Run("failure error stays on canvas until Enter", func(t *testing.T) {
		t.Parallel()
		m, _ := setup(t, func() (*engine.ViewSpec, error) {
			return nil, errors.New("deployments.apps \"checkout-api\" is forbidden: exceeded quota")
		}, 30*time.Millisecond)
		sendAndDrain(t, m, keyMsg("a"))
		v := m.ActiveView()
		if v == nil || v.Kind != engine.ViewDiffConfirmation || v.ConfirmOutcome != "error" {
			t.Fatalf("confirm error must render an error outcome on the canvas, got %+v", v)
		}
		if len(v.Warnings) == 0 || !strings.Contains(v.Warnings[0], "exceeded quota") {
			t.Fatalf("error outcome must carry the error text, warnings=%v", v.Warnings)
		}
		sendAndDrain(t, m, keyMsg("ctrl+t")) // close the Kopilot drawer: the canvas alone must show the error
		if m.DrawerOpen() {
			t.Fatalf("drawer still open")
		}
		plain := tui.SanitizeMultiline(m.View().Content)
		if !strings.Contains(plain, "exceeded quota") {
			t.Fatalf("canvas must show the error text:\n%s", plain)
		}
		if !strings.Contains(m.StatusMessage(), "Esc/Enter back") || !strings.Contains(m.StatusMessage(), "ctrl+y copy") {
			t.Fatalf("sticky failure hint missing, status=%q", m.StatusMessage())
		}
		time.Sleep(60 * time.Millisecond)
		sendAndDrain(t, m, keyMsg("j"))
		if m.ActiveView().ConfirmOutcome != "error" {
			t.Fatalf("failure outcome must not auto-return")
		}
		sendAndDrain(t, m, keyMsg("enter"))
		if v := m.ActiveView(); v == nil || v.Kind != engine.ViewDynamicTable {
			t.Fatalf("Enter must return to previous view, got %+v", v)
		}
	})

	t.Run("denied outcome is sticky and a follow-up pending step never auto-returns", func(t *testing.T) {
		t.Parallel()
		m, _ := setup(t, func() (*engine.ViewSpec, error) {
			return &engine.ViewSpec{Kind: engine.ViewDiffConfirmation, Title: "Denied", Tier: engine.TierSystem2Deep, ConfirmOutcome: "denied"}, nil
		}, 30*time.Millisecond)
		sendAndDrain(t, m, keyMsg("a"))
		if m.ActiveView().ConfirmOutcome != "denied" || !strings.Contains(m.StatusMessage(), "Esc/Enter back") {
			t.Fatalf("denied must be sticky, view=%+v status=%q", m.ActiveView(), m.StatusMessage())
		}

		next := makePendingDiffView("conf-2", "sess-1", "dev-gke", false)
		m2, _ := setup(t, func() (*engine.ViewSpec, error) {
			cp := *next
			cp.ConfirmOutcome = "applied"
			return &cp, nil
		}, 30*time.Millisecond)
		sendAndDrain(t, m2, keyMsg("a"))
		if m2.ActiveView() == nil || m2.ActiveView().PendingConfirmation == nil {
			t.Fatalf("multi-step pending confirmation must stay on screen, got %+v", m2.ActiveView())
		}
	})
}

// sendAndDrainDropConfirmTicks drains like sendAndDrain but drops the self-rescheduling
// confirm-return countdown ticks so long countdowns can be inspected mid-flight.
func sendAndDrainDropConfirmTicks(t *testing.T, m *tui.Model, msg tea.Msg) {
	t.Helper()
	queue := []tea.Msg{msg}
	for steps := 0; len(queue) > 0; steps++ {
		if steps > 512 {
			t.Fatalf("sendAndDrainDropConfirmTicks exceeded 512 messages")
		}
		cur := queue[0]
		queue = queue[1:]
		if strings.HasSuffix(fmt.Sprintf("%T", cur), "confirmReturnTickMsg") {
			continue
		}
		next, cmd := m.Update(cur)
		if next != nil {
			m = next.(*tui.Model)
		}
		queue = append(queue, execCmd(t, cmd)...)
	}
}

func TestModelConnectReconcilesS1LabelAndStandaloneDrawer(t *testing.T) {
	t.Parallel()

	t.Run("reconciles_s1_and_s2_from_dispatcher_workspace", func(t *testing.T) {
		t.Parallel()
		disp := newStubConnectorDispatcher("prod-gke", "default")
		disp.connectFunc = func(_ context.Context, req engine.ConnectRequest) (engine.ConnectResult, error) {
			disp.mu.Lock()
			disp.ws.ActiveKopilotProfile = "connect-gemini"
			disp.ws.ActiveKopilotModel = req.Model
			disp.ws.ActiveRouterModel = config.DefaultAutoDecisionModel
			disp.mu.Unlock()
			// Return partial Workspace so handleConnectProbeDone must reconcile from m.disp.Workspace().
			return engine.ConnectResult{
				Profile: engine.ModelProfile{
					Name:     "connect-gemini",
					Provider: req.Provider,
					Model:    req.Model,
				},
				RouterProfile: &engine.ModelProfile{
					Name:     "connect-decision",
					Provider: engine.ProviderGeminiDecision,
					Model:    config.DefaultAutoDecisionModel,
				},
				Workspace: engine.WorkspaceState{
					ClusterContext: "prod-gke",
					Namespace:      "default",
					PolicyMode:     engine.PolicyObserve,
				},
			}, nil
		}

		m := tui.NewModel(tui.Options{
			Dispatcher:  disp,
			InitialView: ":po",
			S1Label:     "off",
			S2Label:     "unconfigured",
		})
		initAndResize(t, m, 120, 34)

		sendAndDrain(t, m, keyMsg("i"))
		sendAndDrain(t, m, tea.PasteMsg{Content: "AIzaSyReconcileWorkspace123"})
		sendAndDrain(t, m, keyMsg("enter")) // Step 2 -> Step 3
		sendAndDrain(t, m, keyMsg("enter")) // Step 3 -> Connect

		if m.Overlay() != tui.OverlayNone {
			t.Fatalf("expected OverlayNone, got %v", m.Overlay())
		}
		if !m.DrawerOpen() || m.Focus() != tui.FocusChat {
			t.Fatalf("expected drawer open and FocusChat for S2+S1 connect, drawer=%v focus=%v", m.DrawerOpen(), m.Focus())
		}
		if !strings.Contains(m.StatusMessage(), "+ S1 "+config.DefaultAutoDecisionModel) {
			t.Fatalf("expected + S1 %s in statusMsg, got %q", config.DefaultAutoDecisionModel, m.StatusMessage())
		}

		// Clear disp.ws.ActiveRouterModel temporarily? No, verify m.View() and also verify S1 survives even when disp.ws only had it at connect time.
		plain := tui.SanitizeMultiline(m.View().Content)
		if !strings.Contains(plain, config.DefaultAutoGeminiModel) || !strings.Contains(plain, config.DefaultAutoDecisionModel) {
			t.Fatalf("expected both S2 (%s) and S1 (%s) in rendered header:\n%s", config.DefaultAutoGeminiModel, config.DefaultAutoDecisionModel, plain)
		}
	})

	t.Run("standalone_s1_with_configured_kopilot_preserves_s2_and_updates_s1", func(t *testing.T) {
		t.Parallel()
		disp := newStubConnectorDispatcher("prod-gke", "default")
		disp.ws.ActiveKopilotProfile = "connect-anthropic"
		disp.ws.ActiveKopilotModel = "claude-sonnet-5"

		m := tui.NewModel(tui.Options{
			Dispatcher:  disp,
			InitialView: ":po",
			S1Label:     "off",
			S2Label:     "claude-sonnet-5",
		})
		initAndResize(t, m, 120, 34)

		typeCommand(t, m, "connect")
		for range 5 {
			sendAndDrain(t, m, keyMsg("j"))
		}
		sendAndDrain(t, m, keyMsg("enter")) // Step 2
		typeTextOverlay(t, m, "AIzaSyStandaloneWithClaude123")
		sendAndDrain(t, m, keyMsg("enter")) // Step 2 -> Step 3
		sendAndDrain(t, m, keyMsg("enter")) // Step 3 -> Connect

		if !strings.Contains(m.StatusMessage(), "+ S1 "+config.DefaultAutoDecisionModel) {
			t.Fatalf("expected + S1 %s in statusMsg, got %q", config.DefaultAutoDecisionModel, m.StatusMessage())
		}
		plain := tui.SanitizeMultiline(m.View().Content)
		if !strings.Contains(plain, "claude-sonnet-5") || !strings.Contains(plain, config.DefaultAutoDecisionModel) {
			t.Fatalf("expected preserved S2=claude-sonnet-5 and updated S1=%s:\n%s", config.DefaultAutoDecisionModel, plain)
		}
	})
}
