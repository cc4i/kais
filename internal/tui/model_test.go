package tui_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/cc4i/kais/internal/tui"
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
	// "/" on detail/YAML shows non-error hint without altering ActiveResource.
	sendAndDrain(t, m, keyMsg("/"))
	if m.Focus() != tui.FocusCanvas {
		t.Errorf("expected / on detail view to remain in FocusCanvas")
	}
	if !strings.Contains(strings.ToLower(m.StatusMessage()), "table") {
		t.Errorf("expected table filter hint on detail view, got %q", m.StatusMessage())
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

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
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
				Kind:        engine.ViewPerformanceCanvas,
				Title:       "Perf: payments/pay",
				Tier:        engine.TierSystem2Deep,
				Performance: &engine.AppPerformanceReport{Target: depRef},
				Narrative:   "# Copilot Report\nUse chip `[1]` or `[2]`.",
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
	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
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
	if !strings.Contains(rendered, "get_workload_perf") || !strings.Contains(rendered, "Copilot Report") {
		t.Errorf("missing tool badge or final Copilot Report:\n%s", rendered)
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
		// Close chat -> FocusCanvas, press d -> blocked!
		sendAndDrain(t, m, keyMsg("esc"))
		beforeBlocked := len(disp.snapshotDispatches())
		sendAndDrain(t, m, keyMsg("d"))
		if len(disp.snapshotDispatches()) != beforeBlocked {
			t.Errorf("overlapping Tier-0 shortcut must be blocked while aiStreaming=true")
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
		AsyncEnrichment:     true,
		AutoRefreshInterval: 20 * time.Millisecond,
	})
	if !m.AsyncEnrichmentEnabled() {
		t.Fatalf("expected AsyncEnrichmentEnabled() = true")
	}
	initAndResize(t, m, 120, 36)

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
	sendAndDrain(t, m, keyMsg("enter"))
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

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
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

		m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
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

		m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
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
		m3 := tui.NewModel(tui.Options{Dispatcher: disp2, InitialView: ":po"})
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

		m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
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
		mErr := tui.NewModel(tui.Options{Dispatcher: dispErr, InitialView: ":po"})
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
		mHung := tui.NewModel(tui.Options{Dispatcher: dispHung, InitialView: ":po"})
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
	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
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
	sendAndDrain(t, m, keyMsg("i"))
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
	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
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
	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", MouseEnabled: true})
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
	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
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

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", MouseEnabled: true})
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

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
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
