package tui_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/cc4i/kais/internal/tui"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// s3Dispatcher extends fakeDispatcher with S3 optional capabilities:
// DrillDownProvider, LogStreamReader, LocalSecretDecoder, RemoteSessionPreparer,
// RemoteExecutorProvider, and PortForwardProvider.
type s3Dispatcher struct {
	*fakeDispatcher

	s3Mu sync.Mutex

	drillCalls []engine.ResourceRef
	drillFunc  func(ctx context.Context, target engine.ResourceRef) (*engine.ViewSpec, error)

	streamLogsCalls []engine.LogStreamOptions
	streamLogsFunc  func(ctx context.Context, opts engine.LogStreamOptions) (<-chan engine.LogStreamChunk, error)

	decodeSecretCalls []string
	decodeSecretFunc  func(ctx context.Context, ns, name string) (*engine.LocalSecretDecode, error)

	prepareExecCalls  []engine.ExecRequest
	prepareExecFunc   func(ctx context.Context, req engine.ExecRequest) (engine.ExecRequest, error)
	prepareDebugCalls []engine.DebugRequest
	prepareDebugFunc  func(ctx context.Context, req engine.DebugRequest) (engine.DebugRequest, error)

	remoteExec engine.RemoteExecutor
	pfMgr      engine.PortForwardManager
}

var (
	_ tui.Dispatcher             = (*s3Dispatcher)(nil)
	_ tui.DrillDownProvider      = (*s3Dispatcher)(nil)
	_ tui.RemoteSessionPreparer  = (*s3Dispatcher)(nil)
	_ tui.RemoteExecutorProvider = (*s3Dispatcher)(nil)
	_ tui.PortForwardProvider    = (*s3Dispatcher)(nil)
	_ engine.LogStreamReader     = (*s3Dispatcher)(nil)
	_ engine.LocalSecretDecoder  = (*s3Dispatcher)(nil)
)

func newS3Dispatcher(clusterCtx, ns string) *s3Dispatcher {
	return &s3Dispatcher{
		fakeDispatcher: newFakeDispatcher(clusterCtx, ns),
	}
}

func (d *s3Dispatcher) DrillDown(ctx context.Context, target engine.ResourceRef) (*engine.ViewSpec, error) {
	d.s3Mu.Lock()
	d.drillCalls = append(d.drillCalls, target)
	fn := d.drillFunc
	d.s3Mu.Unlock()
	if fn != nil {
		return fn(ctx, target)
	}
	return &engine.ViewSpec{
		Kind:      engine.ViewDynamicTable,
		SubMode:   engine.ViewSubModeDetailYAML,
		Title:     "Describe " + target.FQN(),
		Tier:      engine.TierLocalFast,
		Target:    &target,
		Narrative: fmt.Sprintf("kind: %s\nmetadata:\n  name: %s\n", target.Resource, target.Name),
	}, nil
}

func (d *s3Dispatcher) StreamLogs(ctx context.Context, opts engine.LogStreamOptions) (<-chan engine.LogStreamChunk, error) {
	d.s3Mu.Lock()
	d.streamLogsCalls = append(d.streamLogsCalls, opts)
	fn := d.streamLogsFunc
	d.s3Mu.Unlock()
	if fn != nil {
		return fn(ctx, opts)
	}
	ch := make(chan engine.LogStreamChunk)
	close(ch)
	return ch, nil
}

func (d *s3Dispatcher) DecodeSecretLocal(ctx context.Context, ns, name string) (*engine.LocalSecretDecode, error) {
	d.s3Mu.Lock()
	d.decodeSecretCalls = append(d.decodeSecretCalls, ns+"/"+name)
	fn := d.decodeSecretFunc
	d.s3Mu.Unlock()
	if fn != nil {
		return fn(ctx, ns, name)
	}
	return nil, errors.New("secret decoder not configured")
}

func (d *s3Dispatcher) PrepareRemoteExec(ctx context.Context, req engine.ExecRequest) (engine.ExecRequest, error) {
	d.s3Mu.Lock()
	d.prepareExecCalls = append(d.prepareExecCalls, req)
	fn := d.prepareExecFunc
	d.s3Mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return req, errors.New("denied in observe mode")
}

func (d *s3Dispatcher) PrepareRemoteDebug(ctx context.Context, req engine.DebugRequest) (engine.DebugRequest, error) {
	d.s3Mu.Lock()
	d.prepareDebugCalls = append(d.prepareDebugCalls, req)
	fn := d.prepareDebugFunc
	d.s3Mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return req, errors.New("denied in observe mode")
}

func (d *s3Dispatcher) RemoteExecutor() engine.RemoteExecutor {
	d.s3Mu.Lock()
	defer d.s3Mu.Unlock()
	return d.remoteExec
}

func (d *s3Dispatcher) PortForwardManager() engine.PortForwardManager {
	d.s3Mu.Lock()
	defer d.s3Mu.Unlock()
	return d.pfMgr
}

type watchSubTarget struct {
	gvr engine.GVR
	ns  string
}

type fakeWatchNotifier struct {
	mu      sync.Mutex
	subCnt  int
	active  map[int]chan struct{}
	subs    []watchSubTarget
	nextID  int
	version uint64
}

func newFakeWatchNotifier() *fakeWatchNotifier {
	return &fakeWatchNotifier{active: make(map[int]chan struct{})}
}

func (w *fakeWatchNotifier) WatchVersion(_ engine.GVR, _ string) uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.version
}

func (w *fakeWatchNotifier) Subscribe(ctx context.Context, gvr engine.GVR, ns string) <-chan struct{} {
	ch := make(chan struct{}, 8)
	w.mu.Lock()
	id := w.nextID
	w.nextID++
	w.subCnt++
	w.active[id] = ch
	w.subs = append(w.subs, watchSubTarget{gvr: gvr, ns: ns})
	w.mu.Unlock()
	go func() {
		<-ctx.Done()
		w.mu.Lock()
		delete(w.active, id)
		w.mu.Unlock()
	}()
	return ch
}

func (w *fakeWatchNotifier) LastTarget() (engine.GVR, string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.subs) == 0 {
		return engine.GVR{}, "", false
	}
	last := w.subs[len(w.subs)-1]
	return last.gvr, last.ns, true
}

func (w *fakeWatchNotifier) Notify() {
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

func (w *fakeWatchNotifier) ActiveSubscribers() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.active)
}

func (w *fakeWatchNotifier) TotalSubscriptions() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.subCnt
}

type s3RemoteExecStub struct {
	mu         sync.Mutex
	execCalls  []engine.ExecRequest
	debugCalls []engine.DebugRequest
}

func (f *s3RemoteExecStub) Exec(_ context.Context, req engine.ExecRequest, _ engine.TTYStreams) error {
	f.mu.Lock()
	f.execCalls = append(f.execCalls, req)
	f.mu.Unlock()
	return nil
}

func (f *s3RemoteExecStub) Debug(_ context.Context, req engine.DebugRequest, _ engine.TTYStreams) (string, error) {
	f.mu.Lock()
	f.debugCalls = append(f.debugCalls, req)
	f.mu.Unlock()
	return "debugger-abc12", nil
}

type fakePortForwardManager struct {
	mu      sync.Mutex
	entries []engine.PortForwardInfo
	stopped []string
}

func (f *fakePortForwardManager) Start(_ context.Context, req engine.PortForwardRequest) (engine.PortForwardInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	info := engine.PortForwardInfo{
		ID:         fmt.Sprintf("pf-%d", len(f.entries)+1),
		Context:    req.ContextName,
		Namespace:  req.Namespace,
		Target:     req.TargetKind + "/" + req.TargetName,
		LocalAddr:  fmt.Sprintf("127.0.0.1:%d", req.LocalPort),
		RemotePort: req.RemotePort,
		Status:     "Active",
		StartedAt:  time.Now().UTC(),
	}
	f.entries = append(f.entries, info)
	return info, nil
}

func (f *fakePortForwardManager) Stop(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = append(f.stopped, id)
	out := f.entries[:0]
	for _, e := range f.entries {
		if e.ID != id {
			out = append(out, e)
		}
	}
	f.entries = out
	return nil
}

func (f *fakePortForwardManager) List(ctxName string) []engine.PortForwardInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []engine.PortForwardInfo
	for _, e := range f.entries {
		if ctxName == "" || e.Context == "" || e.Context == ctxName {
			out = append(out, e)
		}
	}
	return out
}

func (f *fakePortForwardManager) CloseContext(ctxName string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []engine.PortForwardInfo
	for _, e := range f.entries {
		if e.Context != ctxName {
			out = append(out, e)
		}
	}
	f.entries = out
}

func (f *fakePortForwardManager) CloseAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries = nil
}

func typeText(t *testing.T, m *tui.Model, s string) {
	t.Helper()
	for _, r := range s {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func TestS3NonBlockingLeftPaneBrowsingDuringAIStream(t *testing.T) {
	t.Parallel()

	disp := newS3Dispatcher("staging-gke", "prod")
	aiStarted := make(chan struct{})
	aiRelease := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(aiRelease) }) })

	disp.dispatchFunc = func(_ context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		if act.Kind == engine.ActionNaturalLanguage {
			close(aiStarted)
			if onDelta != nil {
				onDelta(engine.StreamDelta{Text: "Investigating checkout latency..."})
			}
			<-aiRelease
			// Narrative-only completion (AutoSwitchCanvas=false, PendingConfirmation=nil).
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "Kopilot Answer",
				Tier:      engine.TierSystem2Deep,
				Narrative: "Checkout latency caused by upstream DNS retry.",
			}, nil
		}
		in := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(act.Input)), ":")
		switch {
		case strings.HasPrefix(in, "describe"):
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				SubMode:   engine.ViewSubModeDetailYAML,
				Title:     "Describe pod/api-0",
				Tier:      engine.TierLocalFast,
				Narrative: "Name: api-0\nStatus: Running\n",
			}, nil
		case strings.HasPrefix(in, "helm"):
			return &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				SubMode: engine.ViewSubModeHelmList,
				Title:   "Helm Releases (prod)",
				Tier:    engine.TierLocalFast,
				Columns: []engine.TableColumn{{Name: "NAME"}, {Name: "REVISION"}, {Name: "STATUS"}},
				Rows: []engine.TableRow{{
					ID:    "prod/payments",
					Cells: []string{"payments", "4", "deployed"},
					Ref:   &engine.ResourceRef{Version: "v1", Resource: "helmreleases", Namespace: "prod", Name: "payments"},
				}},
			}, nil
		default:
			return samplePodsTable(
				engine.TableRow{ID: "prod/api-0", Cells: []string{"prod", "api-0", "Running"}, Ref: samplePodRef("prod", "api-0")},
				engine.TableRow{ID: "prod/worker-1", Cells: []string{"prod", "worker-1", "CrashLoopBackOff"}, Ref: samplePodRef("prod", "worker-1")},
			), nil
		}
	}

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", S2Label: "gemini-3.8-flash"})
	initAndResize(t, m, 132, 36)

	// Start Kopilot AI stream in FocusChat.
	sendAndDrain(t, m, keyMsg("i"))
	typeText(t, m, "why is checkout slow")
	_, aiCmd := m.Update(keyMsg("enter"))
	if aiCmd == nil {
		t.Fatal("expected non-nil AI stream cmd")
	}
	<-aiStarted
	if !m.AIStreaming() {
		t.Fatal("expected AIStreaming() == true")
	}

	// Switch focus to left canvas while Kopilot streams.
	sendAndDrain(t, m, keyMsg("esc"))
	if m.Focus() != tui.FocusCanvas {
		t.Fatalf("expected FocusCanvas, got %v", m.Focus())
	}

	// 1. Read-only Tier-0 commands, shortcuts, and / search MUST succeed immediately without blocking.
	sendAndDrain(t, m, keyMsg("d"))
	if m.ActiveView() == nil || !strings.Contains(m.ActiveView().Title, "Describe") {
		t.Fatalf("read-only 'd' describe failed during AI stream: view=%v status=%q", m.ActiveView(), m.StatusMessage())
	}
	if strings.Contains(m.StatusMessage(), "AI stream active") {
		t.Fatalf("read-only 'd' showed AI stream active block: %q", m.StatusMessage())
	}

	typeCommand(t, m, "helm")
	if m.ActiveView() == nil || m.ActiveView().Title != "Helm Releases (prod)" {
		t.Fatalf("read-only ':helm' failed during AI stream: view=%v status=%q", m.ActiveView(), m.StatusMessage())
	}

	sendAndDrain(t, m, keyMsg("/"))
	typeText(t, m, "pay")
	sendAndDrain(t, m, keyMsg("enter"))
	if m.ActiveFilter() != "pay" {
		t.Fatalf("expected active filter 'pay' during AI stream, got %q", m.ActiveFilter())
	}

	// 2. State-mutating commands MUST be blocked while aiStreaming=true.
	mutating := []string{"ctx other", "model kopilot fast", "policy propose", "undo", "delete pod/api-0", "scale deploy/api 3", "exec pod/api-0", "debug pod/api-0"}
	for _, cmdText := range mutating {
		before := len(disp.snapshotDispatches())
		typeCommand(t, m, cmdText)
		if len(disp.snapshotDispatches()) != before {
			t.Errorf("state-mutating command %q dispatched while aiStreaming=true", cmdText)
		}
		if !strings.Contains(strings.ToLower(m.StatusMessage()), "ai stream active") {
			t.Errorf("state-mutating command %q missing AI stream active notice, got %q", cmdText, m.StatusMessage())
		}
	}

	// 3. Release AI stream and drain narrative-only completion: operator's browsed :helm view MUST NOT be clobbered!
	releaseOnce.Do(func() { close(aiRelease) })
	queue := execCmd(t, aiCmd)
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		_, nextCmd := m.Update(cur)
		queue = append(queue, execCmd(t, nextCmd)...)
	}
	if m.AIStreaming() {
		t.Fatal("expected AIStreaming() == false after completion")
	}
	if m.ActiveView() == nil || m.ActiveView().Title != "Helm Releases (prod)" {
		t.Fatalf("narrative-only Kopilot completion clobbered operator's left-pane view: got %v", m.ActiveView())
	}
}

func TestS3LiveCoreTablesWatchDebouncePauseAndEscReArm(t *testing.T) {
	t.Parallel()

	disp := newS3Dispatcher("staging-gke", "prod")
	wn := newFakeWatchNotifier()
	var deployLoads atomic.Int32

	makeDeployView := func(v int32) *engine.ViewSpec {
		rows := []engine.TableRow{
			{ID: "prod/auth", Cells: []string{"prod", "auth", "2/2"}, Ref: &engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "auth"}},
			{ID: "prod/api", Cells: []string{"prod", "api", "3/3"}, Ref: &engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"}},
		}
		if v >= 2 {
			// Reorder rows so cursor preservation by row.ID is exercised!
			rows = []engine.TableRow{
				{ID: "prod/billing", Cells: []string{"prod", "billing", "1/1"}, Ref: &engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "billing"}},
				rows[0],
				rows[1],
			}
		}
		return &engine.ViewSpec{
			Kind:      engine.ViewDynamicTable,
			SubMode:   engine.ViewSubModeResourceList,
			Title:     "Deployments (prod)",
			Tier:      engine.TierLocalFast,
			Columns:   []engine.TableColumn{{Name: "NAMESPACE"}, {Name: "NAME"}, {Name: "READY"}},
			Rows:      rows,
			TableMeta: &engine.TableMetadata{GVR: engine.GVRDeployments, Namespace: "prod"},
		}
	}

	disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		n := deployLoads.Add(1)
		return makeDeployView(n), nil
	}
	disp.drillFunc = func(_ context.Context, target engine.ResourceRef) (*engine.ViewSpec, error) {
		return &engine.ViewSpec{
			Kind:      engine.ViewDynamicTable,
			SubMode:   engine.ViewSubModeDetailYAML,
			Title:     "Detail " + target.Name,
			Tier:      engine.TierLocalFast,
			Narrative: "detail line",
		}, nil
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:          disp,
		InitialView:         ":deploy -n prod",
		AutoRefreshInterval: 5 * time.Second,
		WatchNotifier:       wn,
		WatchDebounce:       15 * time.Millisecond,
	})
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 132, Height: 30})

	// Manually step Init() -> tier0DoneMsg so we capture the watch + liveTick commands cleanly.
	var cmds []tea.Cmd
	for _, msg := range execCmd(t, m.Init()) {
		_, c := m.Update(msg)
		if c != nil {
			cmds = append(cmds, c)
		}
	}
	if len(cmds) == 0 {
		t.Fatal("expected watch/liveTick cmd on live core table :deploy")
	}
	if !strings.Contains(tui.SanitizeMultiline(m.View().Content), "● LIVE") {
		t.Fatalf("expected ● LIVE badge on core table :deploy:\n%s", tui.SanitizeMultiline(m.View().Content))
	}
	if wn.ActiveSubscribers() != 1 {
		t.Fatalf("expected 1 active watch subscriber, got %d", wn.ActiveSubscribers())
	}

	// Move cursor to "prod/api" (index 1).
	sendAndDrain(t, m, keyMsg("j"))
	if ws := disp.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Name != "api" {
		t.Fatalf("expected ActiveResource=api before watch refresh, got %+v", ws.ActiveResource)
	}

	// Trigger burst of watch notifications and run the watch cmd -> debounced into 1 refresh preserving row.ID "prod/api"!
	wn.Notify()
	wn.Notify()
	wn.Notify()
	// Extract the watchNotifyMsg from the batched init cmds (skipping the 5s timer).
	var watchMsg tea.Msg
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
	select {
	case watchMsg = <-foundWatch:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for debounced watchNotifyMsg")
	}
	_, refreshBatch := m.Update(watchMsg)
	if refreshBatch == nil {
		t.Fatal("expected refresh cmd after watchNotifyMsg")
	}
	// Run only the tier0DoneMsg from refreshBatch.
	gotRefresh := false
	rawBatch := refreshBatch()
	var subCmds []tea.Cmd
	if b, ok := rawBatch.(tea.BatchMsg); ok {
		subCmds = b
	} else if rawBatch != nil {
		_, _ = m.Update(rawBatch)
		gotRefresh = true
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
				gotRefresh = true
			}
		case <-time.After(200 * time.Millisecond):
		}
	}
	if !gotRefresh {
		t.Fatal("watchNotifyMsg did not trigger a Tier-0 live refresh")
	}
	if ws := disp.Workspace(); ws.ActiveResource == nil || ws.ActiveResource.Name != "api" {
		t.Fatalf("cursor lost row.ID 'prod/api' across reordered live refresh: got %+v", ws.ActiveResource)
	}

	// Press 'p' to pause -> watch unsubscribed, badge shows PAUSED.
	sendAndDrain(t, m, keyMsg("p"))
	if !strings.Contains(tui.SanitizeMultiline(m.View().Content), "PAUSED") {
		t.Fatalf("expected PAUSED badge after pressing 'p'")
	}
	// Press 'p' again to resume -> LIVE re-armed!
	_, resumeCmd := m.Update(keyMsg("p"))
	if resumeCmd == nil {
		t.Fatal("expected non-nil live re-arm cmd after resuming with 'p'")
	}

	// Drill down into detail view (non-live), then press Esc back to :deploy -> MUST immediately re-arm live cmd!
	_, drillCmd := m.Update(keyMsg("enter"))
	for _, msg := range execCmd(t, drillCmd) {
		_, _ = m.Update(msg)
	}
	if m.HistoryLen() != 1 {
		t.Fatalf("expected HistoryLen=1 after drill-down, got %d", m.HistoryLen())
	}
	subsBeforeEsc := wn.TotalSubscriptions()
	_, escCmd := m.Update(keyMsg("esc"))
	if escCmd == nil {
		t.Fatal("Esc returning to live :deploy while !livePaused MUST re-arm live auto-refresh cmd")
	}
	if wn.TotalSubscriptions() <= subsBeforeEsc {
		t.Fatalf("expected watch subscription re-armed on Esc back to :deploy: before=%d after=%d", subsBeforeEsc, wn.TotalSubscriptions())
	}
	// Cleanly cancel watch subscription on quit.
	sendAndDrain(t, m, keyMsg("q"))
	deadline := time.Now().Add(time.Second)
	for wn.ActiveSubscribers() > 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if wn.ActiveSubscribers() != 0 {
		t.Fatalf("watch subscriber leaked after quit: active=%d", wn.ActiveSubscribers())
	}
}

func TestS3ContextualEnterDrillDownChainsAndTopo(t *testing.T) {
	t.Parallel()

	disp := newS3Dispatcher("staging-gke", "prod")
	deployRef := engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"}
	podRef := *samplePodRef("prod", "api-7f9b")

	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		in := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(act.Input)), ":")
		switch {
		case strings.HasPrefix(in, "logs"):
			return &engine.ViewSpec{
				Kind:      engine.ViewLogAnomaly,
				Title:     "Logs: prod/api-7f9b (app)",
				Tier:      engine.TierLocalFast,
				Narrative: "line-1\nline-2\n",
				LogAnomalies: &engine.LogAnomalyReport{
					Target:     podRef,
					TotalLines: 2,
				},
			}, nil
		case strings.HasPrefix(in, "helm "):
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				SubMode:   engine.ViewSubModeHelmHistory,
				Title:     "Helm History: prod/payments",
				Tier:      engine.TierLocalFast,
				Columns:   []engine.TableColumn{{Name: "REVISION"}, {Name: "STATUS"}},
				Rows:      []engine.TableRow{{ID: "payments-v2", Cells: []string{"2", "deployed"}}},
				Narrative: "Latest revision 2 manifest resources (1):\n- deployments prod/payments\n",
			}, nil
		case in == "helm":
			return &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				SubMode: engine.ViewSubModeHelmList,
				Title:   "Helm Releases (prod)",
				Tier:    engine.TierLocalFast,
				Columns: []engine.TableColumn{{Name: "NAME"}, {Name: "REVISION"}, {Name: "STATUS"}},
				Rows: []engine.TableRow{{
					ID:    "prod/payments",
					Cells: []string{"payments", "2", "deployed"},
					Ref:   &engine.ResourceRef{Version: "v1", Resource: "helmreleases", Namespace: "prod", Name: "payments"},
				}},
			}, nil
		case strings.HasPrefix(in, "topo"):
			return &engine.ViewSpec{
				Kind:  engine.ViewTopologyGraph,
				Title: "Topology: prod/api",
				Tier:  engine.TierLocalFast,
				Graph: &engine.BlastRadiusView{
					Root:      deployRef,
					Direction: "top-down",
					Nodes: []engine.GraphNode{
						{ID: "deploy/prod/api", Ref: deployRef},
						{ID: "pod/prod/api-7f9b", Ref: podRef},
					},
				},
			}, nil
		default:
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				SubMode:   engine.ViewSubModeResourceList,
				Title:     "Deployments (prod)",
				Tier:      engine.TierLocalFast,
				Columns:   []engine.TableColumn{{Name: "NAMESPACE"}, {Name: "NAME"}},
				Rows:      []engine.TableRow{{ID: "prod/api", Cells: []string{"prod", "api"}, Ref: &deployRef}},
				TableMeta: &engine.TableMetadata{GVR: engine.GVRDeployments, Namespace: "prod"},
			}, nil
		}
	}

	disp.drillFunc = func(_ context.Context, target engine.ResourceRef) (*engine.ViewSpec, error) {
		switch target.Resource {
		case "deployments":
			return samplePodsTable(engine.TableRow{ID: "prod/api-7f9b", Cells: []string{"prod", "api-7f9b", "Running"}, Ref: &podRef}), nil
		case "pods":
			return engine.FormatContainersView(podRef, []engine.ContainerRowInfo{
				{Name: "init-db", Type: "init", State: "Completed", Ready: true},
				{Name: "app", Type: "container", State: "Running", Ready: true, Image: "api:v1"},
			}, engine.TierLocalFast, "tier0"), nil
		case "helmreleases":
			return &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				SubMode: engine.ViewSubModeHelmHistory,
				Title:   "Helm History: " + target.FQN(),
				Tier:    engine.TierLocalFast,
				Columns: []engine.TableColumn{{Name: "REVISION"}, {Name: "STATUS"}},
				Rows:    []engine.TableRow{{ID: "payments-v2", Cells: []string{"2", "deployed"}}},
			}, nil
		default:
			return nil, fmt.Errorf("unexpected drill target %+v", target)
		}
	}

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":deploy -n prod"})
	initAndResize(t, m, 132, 36)

	// 1. Deploy -> Pods -> Containers -> Logs (selecting container "app").
	sendAndDrain(t, m, keyMsg("enter"))
	if m.ActiveView() == nil || m.ActiveView().Title != "Pods" {
		t.Fatalf("Enter on Deploy did not drill to Pods: got %v", m.ActiveView())
	}
	sendAndDrain(t, m, keyMsg("enter"))
	if m.ActiveView() == nil || m.ActiveView().SubMode != engine.ViewSubModeContainerList {
		t.Fatalf("Enter on Pod did not drill to Containers: got %v", m.ActiveView())
	}
	sendAndDrain(t, m, keyMsg("j")) // move to "app" container
	sendAndDrain(t, m, keyMsg("enter"))
	if m.ActiveView() == nil || m.ActiveView().Kind != engine.ViewLogAnomaly {
		t.Fatalf("Enter on Container did not open Logs: got %v", m.ActiveView())
	}
	disps := disp.snapshotDispatches()
	lastCmd := disps[len(disps)-1].act.Input
	if !strings.Contains(lastCmd, "-c app") || !strings.Contains(lastCmd, "api-7f9b") {
		t.Fatalf("Enter on container 'app' dispatched %q, want logs targeting api-7f9b -c app", lastCmd)
	}
	if m.HistoryLen() != 3 {
		t.Fatalf("expected viewHistory depth 3 (Deploy -> Pods -> Containers), got %d", m.HistoryLen())
	}

	// Unwind Logs -> Containers -> Pods -> Deploy via Esc.
	sendAndDrain(t, m, keyMsg("esc"))
	if m.ActiveView().SubMode != engine.ViewSubModeContainerList {
		t.Fatalf("1st Esc expected Containers, got %v", m.ActiveView().Title)
	}
	sendAndDrain(t, m, keyMsg("esc"))
	if m.ActiveView().Title != "Pods" {
		t.Fatalf("2nd Esc expected Pods, got %v", m.ActiveView().Title)
	}
	sendAndDrain(t, m, keyMsg("esc"))
	if m.ActiveView().Title != "Deployments (prod)" {
		t.Fatalf("3rd Esc expected Deployments, got %v", m.ActiveView().Title)
	}

	// 2. :helm -> Enter -> Helm History.
	typeCommand(t, m, "helm")
	sendAndDrain(t, m, keyMsg("enter"))
	if m.ActiveView() == nil || m.ActiveView().SubMode != engine.ViewSubModeHelmHistory {
		t.Fatalf("Enter on :helm did not open HelmHistory: got %v", m.ActiveView())
	}

	// 3. :topo -> j to second GraphNode -> Enter drills into selected pod node!
	typeCommand(t, m, "topo")
	sendAndDrain(t, m, keyMsg("j"))
	sendAndDrain(t, m, keyMsg("enter"))
	if m.ActiveView() == nil || m.ActiveView().SubMode != engine.ViewSubModeContainerList {
		t.Fatalf("Enter on selected :topo pod GraphNode did not drill to Containers: got %v", m.ActiveView())
	}
	sendAndDrain(t, m, keyMsg("esc"))
	if m.ActiveView() == nil || m.ActiveView().Kind != engine.ViewTopologyGraph {
		t.Fatalf("Esc from topo drill-down did not return to TopologyGraph: got %v", m.ActiveView())
	}
}

func TestS3StreamingLogsRingBufferFollowAutoScrollAndCancel(t *testing.T) {
	t.Parallel()

	disp := newS3Dispatcher("staging-gke", "prod")
	podRef := *samplePodRef("prod", "api-0")
	disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		return samplePodsTable(engine.TableRow{ID: "prod/api-0", Cells: []string{"prod", "api-0", "Running"}, Ref: &podRef}), nil
	}

	streamCh := make(chan engine.LogStreamChunk, 64)
	ctxCanceled := make(chan struct{})
	var cancelOnce sync.Once
	disp.streamLogsFunc = func(ctx context.Context, _ engine.LogStreamOptions) (<-chan engine.LogStreamChunk, error) {
		go func() {
			<-ctx.Done()
			cancelOnce.Do(func() { close(ctxCanceled) })
		}()
		return streamCh, nil
	}

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po"})
	initAndResize(t, m, 120, 20)

	// Launch :logs deploy/api -n prod -f.
	sendAndDrain(t, m, keyMsg(":"))
	typeText(t, m, "logs deploy/api -n prod -f")
	_, openCmd := m.Update(keyMsg("enter"))
	if openCmd == nil {
		t.Fatal("expected non-nil log stream open cmd for :logs -f")
	}
	if m.ActiveView() == nil || m.ActiveView().Kind != engine.ViewLogAnomaly {
		t.Fatalf("expected ViewLogAnomaly active for :logs -f, got %v", m.ActiveView())
	}
	// Resolve logStreamOpenedMsg -> waitLogChunkCmd.
	var nextCmd tea.Cmd
	for _, msg := range execCmd(t, openCmd) {
		_, nextCmd = m.Update(msg)
	}
	if nextCmd == nil {
		t.Fatal("expected non-nil waitLogChunkCmd after logStreamOpenedMsg")
	}

	// Feed 5,100 lines to exercise the 5,000-line ring buffer cap and auto-scroll.
	const totalBurst = 5100
	sent := 0
	for sent < totalBurst {
		batchN := min(64, totalBurst-sent)
		for range batchN {
			sent++
			streamCh <- engine.LogStreamChunk{
				Pod:       "api-0",
				Container: "app",
				Line:      fmt.Sprintf("line-%05d payload", sent),
			}
		}
		for {
			msgs := execCmd(t, nextCmd)
			if len(msgs) != 1 {
				t.Fatalf("sent %d: expected 1 chunk batch msg, got %d", sent, len(msgs))
			}
			_, nextCmd = m.Update(msgs[0])
			if nextCmd == nil {
				t.Fatalf("sent %d: expected follow-up waitLogChunkCmd", sent)
			}
			if len(streamCh) == 0 {
				break
			}
		}
	}

	narrativeLines := strings.Split(strings.TrimRight(m.ActiveView().Narrative, "\n"), "\n")
	if len(narrativeLines) > tui.MaxLogRingLines {
		t.Fatalf("log ring exceeded MaxLogRingLines (%d): got %d", tui.MaxLogRingLines, len(narrativeLines))
	}
	if len(narrativeLines) != tui.MaxLogRingLines {
		t.Fatalf("expected exact %d retained lines, got %d", tui.MaxLogRingLines, len(narrativeLines))
	}
	if strings.Contains(m.ActiveView().Narrative, "line-00001 ") {
		t.Fatalf("oldest line-00001 should have been evicted from 5000-line ring")
	}
	if !strings.Contains(m.ActiveView().Narrative, "line-05100 ") {
		t.Fatalf("newest line-05100 missing from log ring")
	}
	if !strings.Contains(tui.SanitizeMultiline(m.View().Content), "line-05100") {
		t.Fatalf("auto-scroll should keep newest line-05100 visible at bottom")
	}

	// Scroll up with PgUp -> pauses auto-scroll; new arriving line must NOT yank viewport back to tail.
	sendAndDrain(t, m, keyMsg("pgup"))
	sendAndDrain(t, m, keyMsg("pgup"))
	streamCh <- engine.LogStreamChunk{Pod: "api-0", Container: "app", Line: "line-05101 after-scroll-up"}
	for _, msg := range execCmd(t, nextCmd) {
		_, nextCmd = m.Update(msg)
	}
	if strings.Contains(tui.SanitizeMultiline(m.View().Content), "line-05101") {
		t.Fatalf("expected auto-scroll paused after PgUp, but newest line-05101 yanked viewport")
	}

	// Press 'G' -> resumes auto-scroll to tail!
	sendAndDrain(t, m, keyMsg("G"))
	streamCh <- engine.LogStreamChunk{Pod: "api-0", Container: "app", Line: "line-05102 after-G"}
	for _, msg := range execCmd(t, nextCmd) {
		_, _ = m.Update(msg)
	}
	if !strings.Contains(tui.SanitizeMultiline(m.View().Content), "line-05102") {
		t.Fatalf("expected 'G' to resume auto-scroll showing line-05102")
	}

	// Press 'f' -> pauses follow and cancels stream ctx cleanly (zero goroutine leak).
	sendAndDrain(t, m, keyMsg("f"))
	select {
	case <-ctxCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("pressing 'f' did not cancel log stream ctx")
	}
	if !strings.Contains(strings.ToLower(m.StatusMessage()), "paused") {
		t.Fatalf("expected follow paused status, got %q", m.StatusMessage())
	}
}

func TestS3UniversalSearchCanvasOverlaysAndKopilotChat(t *testing.T) {
	t.Parallel()

	disp := newS3Dispatcher("staging-gke", "prod")
	disp.ws.LastPayload = `{"kind":"Pod","name":"api-0","reason":"OOMKilled","other":"ok","tail":"OOMKilled again"}`
	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		if act.Kind == engine.ActionNaturalLanguage {
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				Title:     "Kopilot Answer",
				Tier:      engine.TierSystem2Deep,
				Narrative: "Found OOMKilled on container app.\nCheck memory limits.\nSecond OOMKilled occurrence.",
			}, nil
		}
		if strings.Contains(strings.ToLower(act.Input), "yaml") {
			var lines []string
			for i := 1; i <= 40; i++ {
				if i == 5 || i == 35 {
					lines = append(lines, fmt.Sprintf("  line-%02d: OOMKilled-marker", i))
				} else {
					lines = append(lines, fmt.Sprintf("  line-%02d: normal-content", i))
				}
			}
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				SubMode:   engine.ViewSubModeDetailYAML,
				Title:     "YAML pod/api-0",
				Tier:      engine.TierLocalFast,
				Narrative: strings.Join(lines, "\n"),
			}, nil
		}
		return &engine.ViewSpec{
			Kind:    engine.ViewDynamicTable,
			SubMode: engine.ViewSubModeResourceList,
			Title:   "Pods (prod)",
			Tier:    engine.TierLocalFast,
			Columns: []engine.TableColumn{{Name: "NAMESPACE"}, {Name: "NAME"}, {Name: "STATUS"}},
			Rows: []engine.TableRow{
				{ID: "prod/api-0", Cells: []string{"prod", "api-0", "Running"}, Ref: samplePodRef("prod", "api-0")},
				{ID: "prod/worker-1", Cells: []string{"prod", "worker-1", "CrashLoopBackOff"}, Ref: samplePodRef("prod", "worker-1")},
				{ID: "prod/cache-2", Cells: []string{"prod", "cache-2", "Pending"}, Ref: samplePodRef("prod", "cache-2")},
			},
		}, nil
	}

	m := tui.NewModel(tui.Options{Dispatcher: disp, InitialView: ":po", S2Label: "gemini-3.8-flash"})
	initAndResize(t, m, 132, 24)

	// 1. Table column predicate search: status=CrashLoopBackOff.
	sendAndDrain(t, m, keyMsg("/"))
	typeText(t, m, "status=CrashLoopBackOff")
	sendAndDrain(t, m, keyMsg("enter"))
	tablePlain := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(tablePlain, "worker-1") || strings.Contains(tablePlain, "cache-2") {
		t.Fatalf("table predicate status=CrashLoopBackOff failed:\n%s", tablePlain)
	}
	sendAndDrain(t, m, keyMsg("esc")) // clear filter

	// Invalid regex stays fail-safe without panic.
	sendAndDrain(t, m, keyMsg("/"))
	typeText(t, m, "/[unclosed/")
	sendAndDrain(t, m, keyMsg("enter"))
	sendAndDrain(t, m, keyMsg("esc"))

	// 2. Scrollable YAML canvas search + n/N jumping.
	sendAndDrain(t, m, keyMsg("y"))
	sendAndDrain(t, m, keyMsg("/"))
	typeText(t, m, "OOMKilled-marker")
	sendAndDrain(t, m, keyMsg("enter"))
	yaml1 := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(yaml1, "line-05") || !strings.Contains(yaml1, "1/2") {
		t.Fatalf("expected match 1/2 (line-05) visible in YAML:\n%s", yaml1)
	}
	sendAndDrain(t, m, keyMsg("n"))
	yaml2 := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(yaml2, "line-35") || !strings.Contains(yaml2, "2/2") {
		t.Fatalf("expected 'n' to jump to match 2/2 (line-35):\n%s", yaml2)
	}
	sendAndDrain(t, m, keyMsg("N"))
	yaml3 := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(yaml3, "line-05") || !strings.Contains(yaml3, "1/2") {
		t.Fatalf("expected 'N' to jump back to match 1/2 (line-05):\n%s", yaml3)
	}
	sendAndDrain(t, m, keyMsg("esc")) // 1st Esc clears search without popping YAML view
	if m.ActiveView() == nil || !strings.Contains(m.ActiveView().Title, "YAML") {
		t.Fatalf("1st Esc should clear search keeping YAML view open, got %v", m.ActiveView())
	}

	// 3. OverlayPayload & OverlayHelp `/` + `n`/`N` + Esc precedence (Carry-Over CO-6).
	sendAndDrain(t, m, keyMsg("ctrl+v"))
	if m.Overlay() != tui.OverlayPayload {
		t.Fatalf("expected OverlayPayload open")
	}
	sendAndDrain(t, m, keyMsg("/"))
	typeText(t, m, "OOMKilled")
	sendAndDrain(t, m, keyMsg("enter"))
	ov1 := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(ov1, "1/2") {
		t.Fatalf("expected OverlayPayload search indicator 1/2:\n%s", ov1)
	}
	sendAndDrain(t, m, keyMsg("n"))
	ov2 := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(ov2, "2/2") {
		t.Fatalf("expected OverlayPayload 'n' jump to 2/2:\n%s", ov2)
	}
	sendAndDrain(t, m, keyMsg("esc")) // 1st Esc clears search, overlay MUST stay open!
	if m.Overlay() != tui.OverlayPayload {
		t.Fatalf("1st Esc on active overlay search must clear search without closing OverlayPayload")
	}
	sendAndDrain(t, m, keyMsg("esc")) // 2nd Esc closes overlay!
	if m.Overlay() != tui.OverlayNone {
		t.Fatalf("2nd Esc must close OverlayPayload, got %v", m.Overlay())
	}

	// OverlayHelp `/` + Esc precedence.
	sendAndDrain(t, m, keyMsg("?"))
	if m.Overlay() != tui.OverlayHelp {
		t.Fatalf("expected OverlayHelp open")
	}
	sendAndDrain(t, m, keyMsg("/"))
	typeText(t, m, "debug")
	sendAndDrain(t, m, keyMsg("enter"))
	if !strings.Contains(tui.SanitizeMultiline(m.View().Content), "1/") {
		t.Fatalf("expected OverlayHelp search match indicator")
	}
	sendAndDrain(t, m, keyMsg("esc"))
	if m.Overlay() != tui.OverlayHelp {
		t.Fatalf("1st Esc must clear OverlayHelp search without closing OverlayHelp")
	}
	sendAndDrain(t, m, keyMsg("esc"))
	if m.Overlay() != tui.OverlayNone {
		t.Fatalf("2nd Esc must close OverlayHelp")
	}

	// 4. Kopilot chat transcript `/` search + `n`/`N` + Esc clear before blur.
	sendAndDrain(t, m, keyMsg("i"))
	typeChatAndSubmit(t, m, "check memory")
	// Composer is now empty in FocusChat; press '/' to search Kopilot transcript.
	sendAndDrain(t, m, keyMsg("/"))
	typeText(t, m, "OOMKilled")
	sendAndDrain(t, m, keyMsg("enter"))
	if m.Focus() != tui.FocusChat {
		t.Fatalf("expected FocusChat restored after Kopilot search submit, got %v", m.Focus())
	}
	chatView := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(chatView, "1/2") {
		t.Fatalf("expected Kopilot transcript search indicator 1/2:\n%s", chatView)
	}
	sendAndDrain(t, m, keyMsg("n"))
	if !strings.Contains(tui.SanitizeMultiline(m.View().Content), "2/2") {
		t.Fatalf("expected Kopilot 'n' jump to 2/2")
	}
	sendAndDrain(t, m, keyMsg("esc")) // 1st Esc clears chat search keeping FocusChat
	if m.Focus() != tui.FocusChat {
		t.Fatalf("1st Esc in FocusChat should clear transcript search before blurring")
	}
	sendAndDrain(t, m, keyMsg("esc")) // 2nd Esc blurs to canvas
	if m.Focus() != tui.FocusCanvas {
		t.Fatalf("2nd Esc in FocusChat should blur to FocusCanvas")
	}
}

func TestS3OverlaySecretDecodeCanaryIsolationAndWipeTriggers(t *testing.T) {
	t.Parallel()

	const canary = "KAIS_CANARY_SECRET_991827"

	newSecretModel := func(ttl time.Duration, clk *fakeClock) (*tui.Model, *s3Dispatcher, *fakeClipboard, func() []byte) {
		disp := newS3Dispatcher("staging-gke", "prod")
		secRef := engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "app-creds"}
		disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
			if strings.Contains(act.Input, "ctx other") {
				disp.mu.Lock()
				disp.ws.ClusterContext = "other-gke"
				disp.mu.Unlock()
			}
			return &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				SubMode: engine.ViewSubModeResourceList,
				Title:   "Secrets (prod)",
				Tier:    engine.TierLocalFast,
				Columns: []engine.TableColumn{{Name: "NAMESPACE"}, {Name: "NAME"}, {Name: "TYPE"}},
				Rows:    []engine.TableRow{{ID: "prod/app-creds", Cells: []string{"prod", "app-creds", "Opaque"}, Ref: &secRef}},
			}, nil
		}
		var lastBuf []byte
		disp.decodeSecretFunc = func(_ context.Context, ns, name string) (*engine.LocalSecretDecode, error) {
			buf := []byte(canary)
			lastBuf = buf
			return &engine.LocalSecretDecode{
				Ref:  engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: ns, Name: name},
				Type: "Opaque",
				Entries: []engine.LocalSecretEntry{
					{Key: "api_token", Value: buf, ByteLength: len(buf)},
					{Key: "keystore.jks", Binary: true, ByteLength: 16, SHA256Hex: "deadbeef01234567"},
				},
			}, nil
		}
		clip := &fakeClipboard{}
		m := tui.NewModel(tui.Options{
			Dispatcher:    disp,
			InitialView:   ":sec",
			MouseEnabled:  false, // verify ReportFocus=true even when mouse is disabled!
			Clipboard:     clip,
			Now:           clk.Now,
			SecretIdleTTL: ttl,
		})
		initAndResize(t, m, 120, 30)
		return m, disp, clip, func() []byte { return lastBuf }
	}

	assertBufZeroed := func(t *testing.T, label string, buf []byte) {
		t.Helper()
		for i, b := range buf {
			if b != 0 {
				t.Fatalf("%s: secret []byte not zeroed at index %d (got 0x%02x)", label, i, b)
			}
		}
	}

	// Open helper that executes only secretDecodeDoneMsg (not the idle tick timer).
	openSecret := func(t *testing.T, m *tui.Model) tea.Cmd {
		t.Helper()
		_, decCmd := m.Update(keyMsg("x"))
		if decCmd == nil {
			t.Fatal("expected non-nil secret decode cmd on 'x'")
		}
		msgs := execCmd(t, decCmd)
		if len(msgs) != 1 {
			t.Fatalf("expected 1 secretDecodeDoneMsg, got %d", len(msgs))
		}
		_, tickCmd := m.Update(msgs[0])
		if m.Overlay() != tui.OverlaySecretDecode {
			t.Fatalf("expected OverlaySecretDecode open, got %v (status=%q)", m.Overlay(), m.StatusMessage())
		}
		return tickCmd
	}

	// 1. Masked by default, binary SHA-256 only, reveal toggle, zero clipboard/workspace leak, Esc wipe.
	clk := newFakeClock()
	m, disp, clip, getBuf := newSecretModel(60*time.Second, clk)
	_ = openSecret(t, m)
	v := m.View()
	if !v.ReportFocus {
		t.Fatal("OverlaySecretDecode MUST enable tea.View.ReportFocus even when MouseEnabled=false")
	}
	maskedPlain := tui.SanitizeMultiline(v.Content)
	if strings.Contains(maskedPlain, canary) {
		t.Fatalf("canary leaked while masked:\n%s", maskedPlain)
	}
	if !strings.Contains(maskedPlain, "sha256:deadbeef01234567") {
		t.Fatalf("binary entry missing sha256 summary:\n%s", maskedPlain)
	}

	// Reveal via Space -> canary visible locally, NEVER copied on Ctrl-Y or WorkspaceState!
	_, _ = m.Update(keyMsg(" "))
	revealedPlain := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(revealedPlain, canary) {
		t.Fatalf("expected canary visible locally after Space reveal:\n%s", revealedPlain)
	}
	sendAndDrain(t, m, keyMsg("ctrl+y"))
	if len(clip.snapshotLocal()) != 0 || len(clip.snapshotOSC52()) != 0 {
		t.Fatalf("Ctrl-Y MUST NOT copy Secret overlay to clipboard: local=%v osc=%v", clip.snapshotLocal(), clip.snapshotOSC52())
	}
	if strings.Contains(disp.Workspace().LastPayload, canary) {
		t.Fatal("canary leaked into Workspace.LastPayload")
	}
	if m.ActiveView() != nil && strings.Contains(m.ActiveView().Narrative, canary) {
		t.Fatal("canary leaked into ActiveView")
	}

	// Trigger 1: Esc wipes []byte in place and closes overlay.
	buf1 := getBuf()
	sendAndDrain(t, m, keyMsg("esc"))
	if m.Overlay() != tui.OverlayNone {
		t.Fatalf("expected OverlayNone after Esc")
	}
	assertBufZeroed(t, "Esc", buf1)

	// Trigger 2: tea.BlurMsg wipes []byte in place and closes overlay.
	_ = openSecret(t, m)
	buf2 := getBuf()
	sendAndDrain(t, m, tea.BlurMsg{})
	if m.Overlay() != tui.OverlayNone {
		t.Fatalf("expected OverlayNone after tea.BlurMsg")
	}
	assertBufZeroed(t, "BlurMsg", buf2)

	// Trigger 3: Quit (Ctrl-C) wipes []byte in place.
	_ = openSecret(t, m)
	buf3 := getBuf()
	sendAndDrain(t, m, keyMsg("ctrl+c"))
	assertBufZeroed(t, "Ctrl-C", buf3)

	// Trigger 4: Idle timeout tick wipes []byte in place and closes overlay.
	clk4 := newFakeClock()
	m4, _, _, getBuf4 := newSecretModel(25*time.Millisecond, clk4)
	tickCmd := openSecret(t, m4)
	if tickCmd == nil {
		t.Fatal("expected non-nil secret idle tick cmd")
	}
	buf4 := getBuf4()
	clk4.Advance(30 * time.Millisecond)
	for _, msg := range execCmd(t, tickCmd) {
		sendAndDrain(t, m4, msg)
	}
	if m4.Overlay() != tui.OverlayNone {
		t.Fatalf("expected OverlaySecretDecode closed on idle timeout, got %v", m4.Overlay())
	}
	assertBufZeroed(t, "IdleTTL", buf4)
}

func TestS3RemoteExecDebugGatingPortForwardAndMutationHotkeys(t *testing.T) {
	t.Parallel()

	disp := newS3Dispatcher("staging-gke", "prod")
	execFake := &s3RemoteExecStub{}
	pfFake := &fakePortForwardManager{
		entries: []engine.PortForwardInfo{
			{ID: "pf-1", Context: "staging-gke", Namespace: "prod", Target: "services/metrics", LocalAddr: "127.0.0.1:18080", RemotePort: 8080, Status: "Active"},
			{ID: "pf-2", Context: "staging-gke", Namespace: "prod", Target: "pods/api-0", LocalAddr: "127.0.0.1:18081", RemotePort: 8081, Status: "Active"},
		},
	}
	disp.remoteExec = execFake
	disp.pfMgr = pfFake

	podRef := *samplePodRef("prod", "api-0")
	nodeRef := engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "worker-1"}
	deployRef := engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"}
	cjRef := engine.ResourceRef{Group: "batch", Version: "v1", Resource: "cronjobs", Namespace: "prod", Name: "nightly"}

	disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
		in := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(act.Input)), ":")
		switch {
		case strings.HasPrefix(in, "no"):
			return &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				SubMode: engine.ViewSubModeResourceList,
				Title:   "Nodes",
				Tier:    engine.TierLocalFast,
				Columns: []engine.TableColumn{{Name: "NAME"}, {Name: "STATUS"}},
				Rows:    []engine.TableRow{{ID: "worker-1", Cells: []string{"worker-1", "Ready"}, Ref: &nodeRef}},
			}, nil
		case strings.HasPrefix(in, "deploy"):
			return &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				SubMode: engine.ViewSubModeResourceList,
				Title:   "Deployments",
				Tier:    engine.TierLocalFast,
				Columns: []engine.TableColumn{{Name: "NAMESPACE"}, {Name: "NAME"}},
				Rows:    []engine.TableRow{{ID: "prod/api", Cells: []string{"prod", "api"}, Ref: &deployRef}},
			}, nil
		case strings.HasPrefix(in, "cj"):
			return &engine.ViewSpec{
				Kind:    engine.ViewDynamicTable,
				SubMode: engine.ViewSubModeResourceList,
				Title:   "CronJobs",
				Tier:    engine.TierLocalFast,
				Columns: []engine.TableColumn{{Name: "NAMESPACE"}, {Name: "NAME"}},
				Rows:    []engine.TableRow{{ID: "prod/nightly", Cells: []string{"prod", "nightly"}, Ref: &cjRef}},
			}, nil
		case strings.HasPrefix(in, "pf"):
			return engine.FormatPortForwardsView(pfFake.List("staging-gke"), "staging-gke", engine.TierLocalFast, "tier0"), nil
		default:
			return samplePodsTable(engine.TableRow{ID: "prod/api-0", Cells: []string{"prod", "api-0", "Running"}, Ref: &podRef}), nil
		}
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:         disp,
		InitialView:        ":po",
		RemoteExecutor:     execFake,
		PortForwardManager: pfFake,
		DefaultDebugImage:  "busybox:1.36",
	})
	initAndResize(t, m, 132, 30)

	// 1. PF:2 badge visible in wide header AND compact header, with concurrent View() purity under -race.
	if widePlain := tui.SanitizeMultiline(m.View().Content); !strings.Contains(widePlain, "PF:2") {
		t.Fatalf("expected PF:2 badge in wide header:\n%s", widePlain)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = m.View()
		}()
	}
	wg.Wait()

	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 80, Height: 20})
	if compactPlain := tui.SanitizeMultiline(m.View().Content); !strings.Contains(compactPlain, "PF:2") {
		t.Fatalf("expected PF:2 badge in compact header:\n%s", compactPlain)
	}
	sendAndDrain(t, m, tea.WindowSizeMsg{Width: 132, Height: 30})

	// 2. Denied S / B (observe mode): MUST NOT suspend TUI (returns nil tea.Exec cmd).
	disp.prepareExecFunc = func(_ context.Context, req engine.ExecRequest) (engine.ExecRequest, error) {
		return req, errors.New("policy observe denies exec")
	}
	_, prepCmd := m.Update(keyMsg("S"))
	if prepCmd == nil {
		t.Fatal("expected async PrepareRemoteExec cmd on 'S'")
	}
	for _, msg := range execCmd(t, prepCmd) {
		_, execTeaCmd := m.Update(msg)
		if execTeaCmd != nil {
			t.Fatal("denied PrepareRemoteExec MUST NOT return a tea.Exec cmd suspending TUI")
		}
	}
	if !strings.Contains(strings.ToLower(m.StatusMessage()), "denied") {
		t.Fatalf("expected denied status after observe-blocked 'S', got %q", m.StatusMessage())
	}

	// 3. Allowed S and B: returns non-nil tea.Exec cmd!
	disp.prepareExecFunc = func(_ context.Context, req engine.ExecRequest) (engine.ExecRequest, error) {
		req.ContextName = "staging-gke"
		req.Command = []string{"/bin/sh"}
		return req, nil
	}
	disp.prepareDebugFunc = func(_ context.Context, req engine.DebugRequest) (engine.DebugRequest, error) {
		req.ContextName = "staging-gke"
		if req.Image == "" {
			req.Image = "busybox:1.36"
		}
		return req, nil
	}
	_, prepExecCmd := m.Update(keyMsg("S"))
	var gotExecCmd tea.Cmd
	for _, msg := range execCmd(t, prepExecCmd) {
		_, gotExecCmd = m.Update(msg)
	}
	if gotExecCmd == nil {
		t.Fatal("allowed PrepareRemoteExec MUST return non-nil tea.Exec command")
	}
	_, prepDbgCmd := m.Update(keyMsg("B"))
	var gotDbgCmd tea.Cmd
	for _, msg := range execCmd(t, prepDbgCmd) {
		_, gotDbgCmd = m.Update(msg)
	}
	if gotDbgCmd == nil {
		t.Fatal("allowed PrepareRemoteDebug MUST return non-nil tea.Exec command")
	}
	// RemoteExecDoneMsg restores clean status.
	sendAndDrain(t, m, tui.RemoteExecDoneMsg{Mode: tui.RemoteExecModeDebug, Namespace: "prod", Pod: "api-0", EphemeralName: "debugger-abc12"})
	if !strings.Contains(m.StatusMessage(), "debugger-abc12") {
		t.Fatalf("expected debug exit status with ephemeral name, got %q", m.StatusMessage())
	}

	// 4. F on Pod pre-fills command palette with "pf pod/api-0 -n prod ".
	sendAndDrain(t, m, keyMsg("F"))
	if m.Focus() != tui.FocusCommand {
		t.Fatalf("expected FocusCommand after pressing 'F' on Pod, got %v", m.Focus())
	}
	sendAndDrain(t, m, keyMsg("esc"))

	// 5. D on :pf table dispatches ":pf stop pf-1".
	typeCommand(t, m, "pf")
	sendAndDrain(t, m, keyMsg("D"))
	disps := disp.snapshotDispatches()
	if last := disps[len(disps)-1].act.Input; !strings.Contains(last, "pf stop pf-1") {
		t.Fatalf("D on :pf table dispatched %q, want ':pf stop pf-1'", last)
	}

	// 6. R on Deployment, C/U on Node, T on CronJob, D on Pod dispatch Tier-0 verbs cleanly.
	typeCommand(t, m, "deploy")
	sendAndDrain(t, m, keyMsg("R"))
	disps = disp.snapshotDispatches()
	if last := disps[len(disps)-1].act.Input; !strings.HasPrefix(last, ":restart ") {
		t.Fatalf("R on Deployment dispatched %q, want ':restart ...'", last)
	}

	typeCommand(t, m, "no")
	sendAndDrain(t, m, keyMsg("C"))
	disps = disp.snapshotDispatches()
	if last := disps[len(disps)-1].act.Input; !strings.HasPrefix(last, ":cordon ") {
		t.Fatalf("C on Node dispatched %q, want ':cordon ...'", last)
	}
	typeCommand(t, m, "no")
	sendAndDrain(t, m, keyMsg("U"))
	disps = disp.snapshotDispatches()
	if last := disps[len(disps)-1].act.Input; !strings.HasPrefix(last, ":uncordon ") {
		t.Fatalf("U on Node dispatched %q, want ':uncordon ...'", last)
	}

	typeCommand(t, m, "cj")
	sendAndDrain(t, m, keyMsg("T"))
	disps = disp.snapshotDispatches()
	if last := disps[len(disps)-1].act.Input; !strings.HasPrefix(last, ":trigger ") {
		t.Fatalf("T on CronJob dispatched %q, want ':trigger ...'", last)
	}
}

func drainCmdsCollectingWatch(t *testing.T, m *tui.Model, cmd tea.Cmd) []<-chan tea.Msg {
	t.Helper()
	var pending []<-chan tea.Msg
	var step func(c tea.Cmd)
	step = func(c tea.Cmd) {
		if c == nil {
			return
		}
		done := make(chan tea.Msg, 1)
		go func() { done <- c() }()
		select {
		case msg := <-done:
			if msg == nil {
				return
			}
			if batch, ok := msg.(tea.BatchMsg); ok {
				for _, sub := range batch {
					step(sub)
				}
				return
			}
			tname := fmt.Sprintf("%T", msg)
			if strings.Contains(tname, "watchNotifyMsg") || strings.Contains(tname, "liveTickMsg") {
				return
			}
			_, nextCmd := m.Update(msg)
			step(nextCmd)
		case <-time.After(100 * time.Millisecond):
			// Long-lived watch/tick wait cmd stays in-flight until Notify() or ctx cancel.
			pending = append(pending, done)
		}
	}
	step(cmd)
	return pending
}

func waitWatchAndApplyRefresh(t *testing.T, m *tui.Model, wn *fakeWatchNotifier, pending []<-chan tea.Msg) {
	t.Helper()
	wn.Notify()
	foundWatch := make(chan tea.Msg, len(pending)+1)
	for _, ch := range pending {
		go func(c <-chan tea.Msg) {
			msg := <-c
			if msg != nil && strings.Contains(fmt.Sprintf("%T", msg), "watchNotifyMsg") {
				foundWatch <- msg
			}
		}(ch)
	}
	var watchMsg tea.Msg
	select {
	case watchMsg = <-foundWatch:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for debounced watchNotifyMsg")
	}
	_, refreshBatch := m.Update(watchMsg)
	if refreshBatch == nil {
		t.Fatal("expected refresh cmd after watchNotifyMsg")
	}
	drainCmdsCollectingWatch(t, m, refreshBatch)
}

func TestS3NamespaceDeleteLiveWatchAndSecretsExcluded(t *testing.T) {
	t.Parallel()

	t.Run("namespaces table arms cluster-scoped watch and clears Terminating row on notify", func(t *testing.T) {
		t.Parallel()

		disp := newS3Dispatcher("staging-gke", "prod")
		wn := newFakeWatchNotifier()
		var nsPhase atomic.Int32
		nsPhase.Store(1)

		makeNSView := func() *engine.ViewSpec {
			rows := []engine.TableRow{
				{ID: "default", Cells: []string{"default", "Active", "10d"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: "default"}},
			}
			if nsPhase.Load() == 1 {
				rows = append(rows, engine.TableRow{
					ID:    "demo",
					Cells: []string{"demo", "Terminating", "5m"},
					Ref:   &engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: "demo"},
				})
			}
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				SubMode:   engine.ViewSubModeResourceList,
				Title:     "NS",
				Tier:      engine.TierLocalFast,
				Columns:   []engine.TableColumn{{Name: "NAME"}, {Name: "STATUS"}, {Name: "AGE"}},
				Rows:      rows,
				TableMeta: &engine.TableMetadata{GVR: engine.GVRNamespaces},
			}
		}
		disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
			return makeNSView(), nil
		}

		m := tui.NewModel(tui.Options{
			Dispatcher:          disp,
			InitialView:         ":ns",
			AutoRefreshInterval: 5 * time.Second,
			WatchNotifier:       wn,
			WatchDebounce:       15 * time.Millisecond,
		})
		sendAndDrain(t, m, tea.WindowSizeMsg{Width: 132, Height: 30})
		cmds := drainCmdsCollectingWatch(t, m, m.Init())

		plain := tui.SanitizeMultiline(m.View().Content)
		if !strings.Contains(plain, "● LIVE") || !strings.Contains(plain, "Terminating") {
			t.Fatalf("expected ● LIVE and Terminating namespace row on :ns:\n%s", plain)
		}
		if wn.ActiveSubscribers() != 1 {
			t.Fatalf("expected 1 active watch subscriber on :ns, got %d", wn.ActiveSubscribers())
		}
		gotGVR, gotNS, ok := wn.LastTarget()
		if !ok || gotGVR != engine.GVRNamespaces || gotNS != "" {
			t.Fatalf("expected cluster-scoped watch target (GVRNamespaces, \"\"), got (%+v, %q, ok=%v)", gotGVR, gotNS, ok)
		}

		nsPhase.Store(2)
		waitWatchAndApplyRefresh(t, m, wn, cmds)

		plainAfter := tui.SanitizeMultiline(m.View().Content)
		if strings.Contains(plainAfter, "demo") || strings.Contains(plainAfter, "Terminating") {
			t.Fatalf("expected deleted namespace 'demo' to disappear after watch notify:\n%s", plainAfter)
		}
		sendAndDrain(t, m, keyMsg("q"))
	})

	t.Run("delete confirmation return on :ns refreshes Terminating to gone on watch notify", func(t *testing.T) {
		t.Parallel()

		disp := newS3Dispatcher("staging-gke", "prod")
		disp.ws.PolicyMode = engine.PolicyPropose
		wn := newFakeWatchNotifier()
		var nsState atomic.Int32 // 0=Active, 1=Terminating, 2=Deleted

		makeNSView := func() *engine.ViewSpec {
			rows := []engine.TableRow{
				{ID: "default", Cells: []string{"default", "Active", "10d"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: "default"}},
			}
			switch nsState.Load() {
			case 0:
				rows = append(rows, engine.TableRow{ID: "demo", Cells: []string{"demo", "Active", "5m"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: "demo"}})
			case 1:
				rows = append(rows, engine.TableRow{ID: "demo", Cells: []string{"demo", "Terminating", "5m"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: "demo"}})
			}
			return &engine.ViewSpec{
				Kind:      engine.ViewDynamicTable,
				SubMode:   engine.ViewSubModeResourceList,
				Title:     "NS",
				Tier:      engine.TierLocalFast,
				Columns:   []engine.TableColumn{{Name: "NAME"}, {Name: "STATUS"}, {Name: "AGE"}},
				Rows:      rows,
				TableMeta: &engine.TableMetadata{GVR: engine.GVRNamespaces},
			}
		}

		demoRef := engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: "demo"}
		disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
			switch {
			case act.Kind == engine.ActionConfirm:
				nsState.Store(1)
				return &engine.ViewSpec{
					Kind:           engine.ViewDiffConfirmation,
					SubMode:        engine.ViewSubModeDiffConfirm,
					Target:         &demoRef,
					Title:          "Deleted: namespaces/demo",
					Tier:           engine.TierLocalFast,
					ConfirmOutcome: "applied",
					AuditID:        "aud-del-ns",
				}, nil
			case strings.HasPrefix(strings.TrimSpace(act.Input), ":delete "):
				return &engine.ViewSpec{
					Kind:    engine.ViewDiffConfirmation,
					SubMode: engine.ViewSubModeDiffConfirm,
					Target:  &demoRef,
					Title:   "Confirm Delete Namespace: demo",
					Tier:    engine.TierLocalFast,
					PendingConfirmation: &engine.PendingConfirmation{
						ID:     "t0c-del-ns",
						Target: demoRef,
					},
				}, nil
			default:
				return makeNSView(), nil
			}
		}

		m := tui.NewModel(tui.Options{
			Dispatcher:          disp,
			InitialView:         ":ns",
			AutoRefreshInterval: 5 * time.Second,
			WatchNotifier:       wn,
			WatchDebounce:       15 * time.Millisecond,
		})
		sendAndDrain(t, m, tea.WindowSizeMsg{Width: 132, Height: 30})
		_ = drainCmdsCollectingWatch(t, m, m.Init())

		// Move past synthetic "all" row (0) -> "default" (1) -> "demo" (2).
		sendAndDrain(t, m, keyMsg("j"))
		sendAndDrain(t, m, keyMsg("j"))
		sendAndDrain(t, m, keyMsg("D"))
		if m.ActiveView() == nil || m.ActiveView().PendingConfirmation == nil {
			t.Fatalf("expected delete confirmation preview, got %+v", m.ActiveView())
		}
		sendAndDrain(t, m, keyMsg("a"))
		if m.ActiveView() == nil || m.ActiveView().ConfirmOutcome != "applied" {
			t.Fatalf("expected applied outcome, got %+v", m.ActiveView())
		}

		// Press Esc to return to :ns; initial refresh shows Terminating and arms live watch.
		_, escCmd := m.Update(keyMsg("esc"))
		postEscCmds := drainCmdsCollectingWatch(t, m, escCmd)
		plainRet := tui.SanitizeMultiline(m.View().Content)
		if !strings.Contains(plainRet, "● LIVE") || !strings.Contains(plainRet, "Terminating") {
			t.Fatalf("expected ● LIVE and Terminating on return to :ns:\n%s", plainRet)
		}
		if gotGVR, gotNS, ok := wn.LastTarget(); !ok || gotGVR != engine.GVRNamespaces || gotNS != "" {
			t.Fatalf("expected (GVRNamespaces, \"\") watch on return, got (%+v, %q, ok=%v)", gotGVR, gotNS, ok)
		}

		// Cluster emits DELETED -> live watch refreshes :ns so demo disappears.
		nsState.Store(2)
		waitWatchAndApplyRefresh(t, m, wn, postEscCmds)
		plainAfter := tui.SanitizeMultiline(m.View().Content)
		if strings.Contains(plainAfter, "demo") || strings.Contains(plainAfter, "Terminating") {
			t.Fatalf("expected Terminating namespace 'demo' to disappear after watch event:\n%s", plainAfter)
		}
		sendAndDrain(t, m, keyMsg("q"))
	})

	t.Run("other watchable resource tables are live while v1/secrets stays excluded", func(t *testing.T) {
		t.Parallel()

		disp := newS3Dispatcher("staging-gke", "prod")
		wn := newFakeWatchNotifier()
		disp.dispatchFunc = func(_ context.Context, act engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
			in := strings.ToLower(strings.TrimSpace(act.Input))
			switch {
			case strings.Contains(in, "sec"):
				return &engine.ViewSpec{
					Kind:      engine.ViewDynamicTable,
					SubMode:   engine.ViewSubModeResourceList,
					Title:     "Secrets (prod)",
					Tier:      engine.TierLocalFast,
					Columns:   []engine.TableColumn{{Name: "NAMESPACE"}, {Name: "NAME"}},
					Rows:      []engine.TableRow{{ID: "prod/app-secret", Cells: []string{"prod", "app-secret"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "app-secret"}}},
					TableMeta: &engine.TableMetadata{GVR: engine.GVRSecrets, Namespace: "prod"},
				}, nil
			default:
				return &engine.ViewSpec{
					Kind:      engine.ViewDynamicTable,
					SubMode:   engine.ViewSubModeResourceList,
					Title:     "PV",
					Tier:      engine.TierLocalFast,
					Columns:   []engine.TableColumn{{Name: "NAME"}, {Name: "STATUS"}},
					Rows:      []engine.TableRow{{ID: "pv-1", Cells: []string{"pv-1", "Bound"}, Ref: &engine.ResourceRef{Version: "v1", Resource: "persistentvolumes", Name: "pv-1"}}},
					TableMeta: &engine.TableMetadata{GVR: engine.GVRPersistentVolumes},
				}, nil
			}
		}

		m := tui.NewModel(tui.Options{
			Dispatcher:          disp,
			InitialView:         ":pv",
			AutoRefreshInterval: 5 * time.Second,
			WatchNotifier:       wn,
			WatchDebounce:       15 * time.Millisecond,
		})
		sendAndDrain(t, m, tea.WindowSizeMsg{Width: 132, Height: 30})
		_ = drainCmdsCollectingWatch(t, m, m.Init())

		if !strings.Contains(tui.SanitizeMultiline(m.View().Content), "● LIVE") {
			t.Fatalf("expected ● LIVE on :pv:\n%s", tui.SanitizeMultiline(m.View().Content))
		}
		if gotGVR, gotNS, ok := wn.LastTarget(); !ok || gotGVR != engine.GVRPersistentVolumes || gotNS != "" {
			t.Fatalf("expected (GVRPersistentVolumes, \"\"), got (%+v, %q, ok=%v)", gotGVR, gotNS, ok)
		}

		subsBeforeSec := wn.TotalSubscriptions()
		typeCommand(t, m, "sec")
		if strings.Contains(tui.SanitizeMultiline(m.View().Content), "● LIVE") {
			t.Fatalf("v1/secrets must remain non-live:\n%s", tui.SanitizeMultiline(m.View().Content))
		}
		if wn.ActiveSubscribers() != 0 || wn.TotalSubscriptions() != subsBeforeSec {
			t.Fatalf("v1/secrets must not subscribe to watches: active=%d totalBefore=%d totalAfter=%d", wn.ActiveSubscribers(), subsBeforeSec, wn.TotalSubscriptions())
		}
		sendAndDrain(t, m, keyMsg("q"))
	})

	t.Run("TableMeta nil fallback watchTarget handles :ns, :no, and :ns prod", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			cmd     string
			wantGVR engine.GVR
			wantNS  string
		}{
			{cmd: ":ns", wantGVR: engine.GVRNamespaces, wantNS: ""},
			{cmd: ":no", wantGVR: engine.GVRNodes, wantNS: ""},
			{cmd: ":ns prod", wantGVR: engine.GVRPods, wantNS: "prod"},
		}
		for _, tc := range cases {
			disp := newS3Dispatcher("staging-gke", "default")
			wn := newFakeWatchNotifier()
			disp.dispatchFunc = func(_ context.Context, _ engine.Action, _ func(engine.StreamDelta)) (*engine.ViewSpec, error) {
				return &engine.ViewSpec{
					Kind:    engine.ViewDynamicTable,
					SubMode: engine.ViewSubModeResourceList,
					Title:   "Fallback " + tc.cmd,
					Tier:    engine.TierLocalFast,
					Columns: []engine.TableColumn{{Name: "NAME"}},
					Rows:    []engine.TableRow{{ID: "row-1", Cells: []string{"row-1"}}},
				}, nil
			}
			m := tui.NewModel(tui.Options{
				Dispatcher:          disp,
				InitialView:         tc.cmd,
				AutoRefreshInterval: 5 * time.Second,
				WatchNotifier:       wn,
				WatchDebounce:       15 * time.Millisecond,
			})
			sendAndDrain(t, m, tea.WindowSizeMsg{Width: 132, Height: 30})
			_ = drainCmdsCollectingWatch(t, m, m.Init())

			gotGVR, gotNS, ok := wn.LastTarget()
			if !ok || gotGVR != tc.wantGVR || gotNS != tc.wantNS {
				t.Fatalf("%s fallback watchTarget = (%+v, %q, ok=%v), want (%+v, %q, true)", tc.cmd, gotGVR, gotNS, ok, tc.wantGVR, tc.wantNS)
			}
			sendAndDrain(t, m, keyMsg("q"))
		}
	})
}
