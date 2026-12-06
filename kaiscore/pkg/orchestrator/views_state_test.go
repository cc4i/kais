package orchestrator_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/orchestrator"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
)

type metricsCountingReader struct {
	*capCountingReader
	metricsCalls    atomic.Int32
	metricsDelay    time.Duration
	metricsDeadline *atomic.Bool
	metricsErr      error
	capsErr         error
	capsReturn      *engine.ServerCapabilities
}

func (m *metricsCountingReader) Capabilities(ctx context.Context) (*engine.ServerCapabilities, error) {
	m.capCalls.Add(1)
	if m.capsErr != nil {
		return nil, m.capsErr
	}
	if m.capsReturn != nil {
		cp := *m.capsReturn
		return &cp, nil
	}
	return m.orchFakeReader.Capabilities(ctx)
}

func (m *metricsCountingReader) Metrics(ctx context.Context, ns string) (*engine.MetricsSnapshot, error) {
	m.metricsCalls.Add(1)
	if _, hasDL := ctx.Deadline(); hasDL && m.metricsDeadline != nil {
		m.metricsDeadline.Store(true)
	}
	if m.metricsDelay > 0 {
		select {
		case <-time.After(m.metricsDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if m.metricsErr != nil {
		return nil, m.metricsErr
	}
	return m.orchFakeReader.Metrics(ctx, ns)
}

func TestOrchestratorMetricsServerFalseCachedWithEmptyVersionAndCapCountParity(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	devReader := &metricsCountingReader{
		capCountingReader: &capCountingReader{orchFakeReader: newTestFixtureReader("dev")},
		capsReturn:        &engine.ServerCapabilities{ServerVersion: "", MetricsServer: false},
	}
	prodReader := &metricsCountingReader{
		capCountingReader: &capCountingReader{orchFakeReader: newTestFixtureReader("prod")},
		capsReturn:        &engine.ServerCapabilities{ServerVersion: "", MetricsServer: true},
	}
	mgr := &epochFakeCtxMgr{
		current: "dev-gke",
		readers: map[string]engine.ClusterReader{"dev-gke": devReader, "prod-gke": prodReader},
	}
	orch := orchestrator.New(orchestrator.Dependencies{
		ContextManager: mgr,
		Namespace:      "prod",
	})

	// First :po checks Capabilities once even though ServerVersion == "", caches MetricsServer: false, and skips Metrics RPC.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":po -n prod"}, nil); err != nil {
		t.Fatalf(":po #1: %v", err)
	}
	if devReader.capCalls.Load() != 1 {
		t.Fatalf("capCalls after :po #1 = %d, want 1", devReader.capCalls.Load())
	}
	if devReader.metricsCalls.Load() != 0 {
		t.Fatalf("metricsCalls when MetricsServer=false = %d, want 0", devReader.metricsCalls.Load())
	}

	// Second resource list (:no) MUST NOT re-call Capabilities even with empty ServerVersion, and still skips Metrics.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":no"}, nil); err != nil {
		t.Fatalf(":no #2: %v", err)
	}
	if devReader.capCalls.Load() != 1 || devReader.metricsCalls.Load() != 0 {
		t.Fatalf("expected 1 cached Capabilities call and 0 Metrics calls, got cap=%d metrics=%d",
			devReader.capCalls.Load(), devReader.metricsCalls.Load())
	}

	// External A -> B -> A epoch drift invalidates cached Capabilities/metricsServerKnown parity.
	_, _ = mgr.SwitchContext("prod-gke")
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":po -n prod"}, nil); err != nil {
		t.Fatalf(":po prod-gke: %v", err)
	}
	if prodReader.capCalls.Load() != 1 || prodReader.metricsCalls.Load() != 1 {
		t.Fatalf("prodReader cap=%d metrics=%d, want 1/1", prodReader.capCalls.Load(), prodReader.metricsCalls.Load())
	}
	_, _ = mgr.SwitchContext("dev-gke")
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":po -n prod"}, nil); err != nil {
		t.Fatalf(":po dev-gke after drift: %v", err)
	}
	if devReader.capCalls.Load() != 2 {
		t.Fatalf("devReader capCalls after epoch drift = %d, want 2", devReader.capCalls.Load())
	}
}

func TestOrchestratorAuditCompactWideSortAndUndoListParity(t *testing.T) {
	t.Parallel()

	gate, _ := devProdGate(t)
	_ = gate.Store().Append(policy.AuditRecord{
		ID: "aud-b", Context: "dev-gke", Action: "scale", Decision: "applied",
		Target:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "b-api"},
		PreApplyYAML: "spec:\n  replicas: 2\n", Model: "gemini-4-neon",
	})
	_ = gate.Store().Append(policy.AuditRecord{
		ID: "aud-a", Context: "dev-gke", Action: "delete", Decision: "denied",
		Target: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "a-pod"},
		Model:  "gemini-4-hydrogen",
	})

	// Completely offline (no Reader/ContextManager).
	orch := orchestrator.New(orchestrator.Dependencies{
		PolicyGate:     gate,
		ClusterContext: "dev-gke",
	})

	compact, err := orch.Dispatch(context.Background(), engine.Action{Kind: engine.ActionCLI, Input: ":audit"}, nil)
	if err != nil {
		t.Fatalf(":audit: %v", err)
	}
	if len(compact.Columns) != 6 || compact.Columns[0].Name != "AGE" || compact.Columns[5].Name != "UNDO" {
		t.Fatalf("compact :audit cols = %+v", compact.Columns)
	}
	if compact.RouterMode != "tier0-local" || compact.TableMeta == nil || !compact.TableMeta.IsAudit || !compact.TableMeta.Customizable {
		t.Fatalf("unexpected :audit metadata: router=%q meta=%+v", compact.RouterMode, compact.TableMeta)
	}

	wideSorted, err := orch.Dispatch(context.Background(), engine.Action{Kind: engine.ActionCLI, Input: ":undo --list --wide --sort ACTION:asc"}, nil)
	if err != nil {
		t.Fatalf(":undo --list --wide --sort: %v", err)
	}
	if len(wideSorted.Columns) != 9 || wideSorted.Columns[6].Name != "TIME" || wideSorted.Columns[8].Name != "MODEL" {
		t.Fatalf("wide :undo --list cols = %+v", wideSorted.Columns)
	}
	if len(wideSorted.Rows) != 2 || wideSorted.Rows[0].ID != "aud-a" {
		t.Fatalf("expected ACTION asc to put delete (aud-a) first, got %+v", wideSorted.Rows)
	}

	customCols, err := orch.Dispatch(context.Background(), engine.Action{Kind: engine.ActionCLI, Input: ":audit --cols AGE,ID,MODEL"}, nil)
	if err != nil || len(customCols.Columns) != 3 || customCols.Columns[2].Name != "MODEL" {
		t.Fatalf(":audit --cols failed: err=%v cols=%+v", err, customCols.Columns)
	}
}

func TestOrchestratorFixedSortableViewsCacheAndSortRoundtrip(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	r := newTestFixtureReader("prod")
	r.docs[engine.GVRPods] = []engine.ResourceDoc{
		{
			APIVersion: "v1", Kind: "Pod",
			Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "z-crash"},
			Raw: map[string]any{
				"status": map[string]any{
					"phase": "Pending",
					"containerStatuses": []any{
						map[string]any{"name": "app", "ready": false, "restartCount": int64(5), "state": map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff"}}},
					},
				},
			},
		},
		{
			APIVersion: "v1", Kind: "Pod",
			Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "a-ok"},
			Raw: map[string]any{"status": map[string]any{"phase": "Pending"}},
		},
	}
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         r,
		ClusterContext: "prod-gke",
		Namespace:      "prod",
	})

	hv, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":health -n prod"}, nil)
	if err != nil || hv.TableMeta == nil || hv.TableMeta.ViewKey != "health" || hv.TableMeta.Customizable {
		t.Fatalf(":health TableMeta = %+v (err=%v)", hv.TableMeta, err)
	}
	listAfterHealth := r.listCalls

	uv, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":upgrade-check"}, nil)
	if err != nil || uv.TableMeta == nil || uv.TableMeta.ViewKey != "upgrade-check" || uv.TableMeta.Customizable {
		t.Fatalf(":upgrade-check TableMeta = %+v (err=%v)", uv.TableMeta, err)
	}

	dv, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":dash sre -n prod"}, nil)
	if err != nil || dv.TableMeta == nil || dv.TableMeta.ViewKey != "dash-sre" || dv.TableMeta.Customizable {
		t.Fatalf(":dash sre TableMeta = %+v (err=%v)", dv.TableMeta, err)
	}
	listBeforeSort := r.listCalls

	// Sorting each fixed view by explicit --view hits cached snapshot without colliding or calling List again.
	sortedHealth, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":sort --view health RESOURCE desc"}, nil)
	if err != nil {
		t.Fatalf(":sort --view health: %v", err)
	}
	if r.listCalls != listBeforeSort || listAfterHealth == 0 {
		t.Fatalf("fixed view sort should issue 0 List calls: before=%d after=%d", listBeforeSort, r.listCalls)
	}
	if sortedHealth.TableMeta == nil || sortedHealth.TableMeta.ViewKey != "health" || sortedHealth.TableMeta.Sort == nil || sortedHealth.TableMeta.Sort.Column != "RESOURCE" || sortedHealth.TableMeta.Sort.Ascending {
		t.Fatalf("unexpected sortedHealth TableMeta: %+v", sortedHealth.TableMeta)
	}

	sortedDash, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":sort --view dash-sre SEVERITY asc"}, nil)
	if err != nil || sortedDash.TableMeta == nil || sortedDash.TableMeta.ViewKey != "dash-sre" {
		t.Fatalf(":sort --view dash-sre failed: err=%v meta=%+v", err, sortedDash)
	}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":wide --view health"}, nil); err == nil {
		t.Errorf("expected :wide on non-customizable fixed view to fail cleanly")
	}
}

func TestOrchestratorDemandMetricsLazyFetchEscSnapshotSaveAndFlags(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	var sawDeadline atomic.Bool
	base := newTestFixtureReader("prod")
	base.docs[engine.GVRSecrets] = []engine.ResourceDoc{{
		Kind: "Secret",
		Ref:  engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "tls"},
		Raw:  map[string]any{"type": "Opaque", "data": map[string]any{"entryA": "YWJj"}},
	}}
	reader := &metricsCountingReader{
		capCountingReader: &capCountingReader{orchFakeReader: base},
		metricsDeadline:   &sawDeadline,
	}
	viewsDir := t.TempDir()
	viewsCfg := &config.ViewsConfig{
		Views: map[string]config.ViewSetting{
			"v1/pods@prod": {Columns: []string{"NAME", "STATUS", "AGE"}},
		},
	}

	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         reader,
		ClusterContext: "prod-gke",
		Namespace:      "prod",
		ViewsConfig:    viewsCfg,
		ViewsDir:       viewsDir,
	})

	// 1. Custom views.yaml hides CPU/MEM on v1/pods@prod -> 0 Metrics RPCs on :po.
	poNoMetrics, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":po -n prod"}, nil)
	if err != nil {
		t.Fatalf(":po custom no-metrics: %v", err)
	}
	if len(poNoMetrics.Columns) != 3 || reader.metricsCalls.Load() != 0 {
		t.Fatalf("expected 3 cols and 0 Metrics calls, got cols=%d metrics=%d", len(poNoMetrics.Columns), reader.metricsCalls.Load())
	}

	// Navigate to :deploy so last view changes, simulating Esc back to :po with --gvr scoping.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":deploy -n prod"}, nil); err != nil {
		t.Fatalf(":deploy: %v", err)
	}
	podListBefore := len(reader.namespacesFor(engine.GVRPods))

	// 2. Adding CPU lazily fetches bounded 1.5s Metrics and removes/adds columns via -:col without extra List RPCs.
	withCPU, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":cols --gvr v1/pods -n prod +cpu"}, nil)
	if err != nil {
		t.Fatalf(":cols +cpu: %v", err)
	}
	if reader.metricsCalls.Load() != 1 || !sawDeadline.Load() {
		t.Fatalf("expected 1 bounded-deadline Metrics call after +cpu, got count=%d deadline=%v", reader.metricsCalls.Load(), sawDeadline.Load())
	}
	if len(reader.namespacesFor(engine.GVRPods)) != podListBefore {
		t.Fatalf(":cols +cpu must reuse snapshot without re-calling List")
	}
	if len(withCPU.Columns) != 4 || withCPU.Columns[3].Name != "CPU" {
		t.Fatalf("withCPU columns = %+v", withCPU.Columns)
	}

	// 3. :cols -node pre-parseCommand interception must keep "-node" instead of stripping namespace.
	widePods, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":wide --gvr v1/pods -n prod"}, nil)
	if err != nil {
		t.Fatalf(":wide: %v", err)
	}
	hasNode := false
	for _, c := range widePods.Columns {
		if c.Name == "NODE" {
			hasNode = true
		}
	}
	if !hasNode {
		t.Fatalf("expected NODE in widePods, got %+v", widePods.Columns)
	}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":cols -node"}, nil); err != nil {
		t.Fatalf(":cols -node: %v", err)
	}
	afterDropNode, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":cols --gvr v1/pods -n prod"}, nil)
	if err != nil {
		t.Fatalf(":cols noop: %v", err)
	}
	for _, c := range afterDropNode.Columns {
		if c.Name == "NODE" {
			t.Fatalf(":cols -node failed to remove NODE column: %+v", afterDropNode.Columns)
		}
	}

	// 4. :cols save persists atomically to viewsDir/views.yaml.
	savedView, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":cols --gvr v1/pods -n prod save --columns NAME,STATUS,CPU,AGE"}, nil)
	if err != nil || len(savedView.Columns) != 4 {
		t.Fatalf(":cols save failed: err=%v cols=%+v", err, savedView)
	}
	persisted, warns, loadErr := config.LoadViews(filepath.Join(viewsDir, "views.yaml"))
	if loadErr != nil || len(warns) != 0 || len(persisted.Views["v1/pods@prod"].Columns) != 4 {
		t.Fatalf("persisted views.yaml unexpected: err=%v warns=%v cfg=%+v", loadErr, warns, persisted)
	}

	// 5. :cols on Secrets rejects disallowed .data paths without writing views.yaml.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":sec -n prod"}, nil); err != nil {
		t.Fatalf(":sec: %v", err)
	}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionShortcut, Input: ":cols --gvr v1/secrets -n prod set NAME,LEAK:.data.entryA"}, nil); err == nil {
		t.Errorf("expected Secret custom .data column to be rejected")
	}

	// 6. Missing flag values on --sort / --cols return explicit validation errors.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "po --sort"}, nil); err == nil {
		t.Errorf("expected error for missing --sort value")
	}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: "po --cols"}, nil); err == nil {
		t.Errorf("expected error for missing --cols value")
	}

	// 7. Slow Metrics degrades to "-" instead of blocking/failing :po.
	slowReader := &metricsCountingReader{
		capCountingReader: &capCountingReader{orchFakeReader: newTestFixtureReader("slow")},
		metricsDelay:      5 * time.Second,
	}
	slowOrch := orchestrator.New(orchestrator.Dependencies{Reader: slowReader, Namespace: "prod"})
	ctxShort, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	slowView, err := slowOrch.Dispatch(ctxShort, engine.Action{Kind: engine.ActionCLI, Input: "po -n prod"}, nil)
	if err != nil || len(slowView.Rows) != 1 {
		t.Fatalf("slow Metrics should degrade cleanly, got err=%v rows=%v", err, slowView)
	}
	if !strings.Contains(strings.Join(slowView.Rows[0].Cells, "|"), "-") {
		t.Errorf("expected '-' placeholder in slow metrics row: %v", slowView.Rows[0].Cells)
	}

	// 8. Validate Error type expectations for malformed audit args.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":audit --sort"}, nil); err == nil || errors.Is(err, context.Canceled) {
		t.Errorf("expected validation error for :audit --sort without value, got %v", err)
	}
}
