package health_test

import (
	"context"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/graph"
	"github.com/cc4i/kais/kaiscore/pkg/health"
)

type countingClusterReader struct {
	mu               sync.Mutex
	listCounts       map[string]int
	docsByRes        map[string][]engine.ResourceDoc
	errByRes         map[string]error
	caps             *engine.ServerCapabilities
	canIAllow        bool
	netSignalsCalls  atomic.Int32
	hubbleProbeCalls atomic.Int32
}

func newCountingClusterReader() *countingClusterReader {
	return &countingClusterReader{
		listCounts: make(map[string]int),
		docsByRes:  make(map[string][]engine.ResourceDoc),
		errByRes:   make(map[string]error),
		caps: &engine.ServerCapabilities{
			ServerVersion:     "v1.31.0",
			Major:             1,
			Minor:             31,
			DataplaneV2:       true,
			FQDNNetworkPolicy: true,
			NetworkLogging:    true,
		},
		canIAllow: true,
	}
}

func (c *countingClusterReader) count(key string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.listCounts[key]
}

func (c *countingClusterReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	return c.caps, nil
}
func (c *countingClusterReader) ResolveGVR(_ context.Context, kind string) (engine.GVR, error) {
	return engine.GVR{Version: "v1", Resource: kind}, nil
}
func (c *countingClusterReader) PreferredGVR(_ context.Context, candidates ...engine.GVR) (engine.GVR, bool, error) {
	if len(candidates) == 0 {
		return engine.GVR{}, false, nil
	}
	return candidates[0], true, nil
}
func (c *countingClusterReader) Get(context.Context, engine.GVR, string, string) (*engine.ResourceDoc, error) {
	return &engine.ResourceDoc{}, nil
}
func (c *countingClusterReader) List(_ context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	key := gvr.Resource + "|" + opts.Namespace + "|" + opts.LabelSelector
	c.mu.Lock()
	c.listCounts[key]++
	err := c.errByRes[gvr.Resource]
	docs := c.docsByRes[gvr.Resource]
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return docs, nil
}
func (c *countingClusterReader) Describe(context.Context, engine.GVR, string, string) (string, error) {
	return "", nil
}
func (c *countingClusterReader) PodLogs(context.Context, string, string, string, engine.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}
func (c *countingClusterReader) Metrics(context.Context, string) (*engine.MetricsSnapshot, error) {
	return &engine.MetricsSnapshot{Available: true}, nil
}
func (c *countingClusterReader) CanI(context.Context, string, engine.GVR, string, string) (bool, error) {
	return c.canIAllow, nil
}
func (c *countingClusterReader) DryRunPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.PatchPreview, error) {
	return &engine.PatchPreview{}, nil
}
func (c *countingClusterReader) ApplyPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.ResourceDoc, error) {
	return &engine.ResourceDoc{}, nil
}
func (c *countingClusterReader) Close() {}

type countingDPv2Reader struct {
	*countingClusterReader
}

func (c *countingDPv2Reader) NetworkSignals(context.Context, engine.NetworkSignalsQuery) (*engine.NetworkSignals, error) {
	c.netSignalsCalls.Add(1)
	return &engine.NetworkSignals{Available: true, DropRatePerS: 2.0}, nil
}

func (c *countingDPv2Reader) DetectHubbleRelay(context.Context) (bool, error) {
	c.hubbleProbeCalls.Add(1)
	return true, nil
}

func TestHealthRunnerSnapshotCacheDeduplicatesListsAndNetworkSignals(t *testing.T) {
	t.Parallel()

	base := newCountingClusterReader()
	base.docsByRes["pods"] = []engine.ResourceDoc{
		{
			Ref:  engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-0"},
			Kind: "Pod",
			Raw:  map[string]any{"status": map[string]any{"phase": "Running"}},
		},
	}
	base.docsByRes["networkloggings"] = []engine.ResourceDoc{
		{
			Ref:  engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha1", Resource: "networkloggings", Name: "default"},
			Kind: "NetworkLogging",
		},
	}
	reader := &countingDPv2Reader{countingClusterReader: base}

	runner := health.NewRunner(reader, "prod-ctx")
	rep, g, err := runner.RunWithGraph(context.Background(), "prod")
	if err != nil {
		t.Fatalf("RunWithGraph failed: %v", err)
	}
	if rep == nil || g == nil {
		t.Fatalf("expected non-nil report and graph: rep=%v g=%v", rep, g)
	}

	// Singleflight snapshot cache must collapse repeated List calls to 1 per (GVR, ns, selector).
	for _, wantOne := range []string{
		"pods|prod|",
		"secrets|prod|",
		"nodes||",
		"endpointslices|prod|",
	} {
		if got := base.count(wantOne); got != 1 {
			t.Errorf("List(%q) executed %d times during full RunWithGraph, want exactly 1", wantOne, got)
		}
	}

	// Both dpv2_observability_readiness and dpv2_drop_anomaly query NetworkSignals(prod) -> deduped to 1.
	if got := reader.netSignalsCalls.Load(); got != 1 {
		t.Errorf("NetworkSignals called %d times across analyzers, want 1", got)
	}
	if got := reader.hubbleProbeCalls.Load(); got != 1 {
		t.Errorf("DetectHubbleRelay called %d times, want 1", got)
	}

	// A second Run must NOT reuse stale cache entries from the first Run.
	if _, err := runner.Run(context.Background(), "prod"); err != nil {
		t.Fatalf("second Run failed: %v", err)
	}
	if got := base.count("pods|prod|"); got != 2 {
		t.Errorf("second Run should re-fetch fresh snapshot: pods list count = %d, want 2", got)
	}
}

func TestHealthRunnerPreservesStubNonSatisfactionAndSharesCallerSnapshotCache(t *testing.T) {
	t.Parallel()

	// Plain reader does NOT implement NetworkTelemetryProvider -> dpv2_drop_anomaly MUST skip as API unavailable.
	plain := newCountingClusterReader()
	rep, g, err := health.NewRunner(plain, "prod-ctx").RunAnalyzersWithGraph(context.Background(), "prod", "dpv2_drop_anomaly")
	if err != nil {
		t.Fatalf("RunAnalyzersWithGraph failed: %v", err)
	}
	if g == nil || len(rep.Analyzers) != 1 || rep.Analyzers[0].Status != engine.AnalyzerSkippedAPI {
		t.Fatalf("expected dpv2_drop_anomaly AnalyzerSkippedAPI on non-provider stub, got: %+v", rep.Analyzers)
	}

	// Caller-owned SnapshotCacheReader is reused (not cleared mid-call) so downstream :dash net shares 1 NetworkSignals call.
	full := &countingDPv2Reader{countingClusterReader: newCountingClusterReader()}
	full.docsByRes["networkloggings"] = []engine.ResourceDoc{
		{Ref: engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha1", Resource: "networkloggings", Name: "default"}},
	}
	shared := engine.NewSnapshotCacheReader(full)
	defer shared.Clear()

	_, netGraph, err := health.NewRunner(shared, "prod-ctx").RunAnalyzersWithGraph(
		context.Background(),
		"prod",
		"dpv2_observability_readiness",
		"dpv2_drop_anomaly",
	)
	if err != nil || netGraph == nil {
		t.Fatalf("RunAnalyzersWithGraph with shared cache failed: err=%v graph=%v", err, netGraph)
	}
	// Caller queries NetworkSignals again through shared cache -> still 1 underlying call total!
	ntp, ok := engine.AsNetworkTelemetryProvider(shared)
	if !ok {
		t.Fatalf("expected shared cache to unwrap NetworkTelemetryProvider")
	}
	if _, err := ntp.NetworkSignals(context.Background(), engine.NetworkSignalsQuery{Namespace: "prod"}); err != nil {
		t.Fatalf("NetworkSignals via shared cache failed: %v", err)
	}
	if got := full.netSignalsCalls.Load(); got != 1 {
		t.Fatalf("shared SnapshotCacheReader NetworkSignals calls = %d, want 1", got)
	}
}

func TestCorrelateCollapsesCronJobJobAndPodFindings(t *testing.T) {
	t.Parallel()

	base := newCountingClusterReader()
	base.docsByRes["cronjobs"] = []engine.ResourceDoc{
		{
			Ref:  engine.ResourceRef{Group: "batch", Version: "v1", Resource: "cronjobs", Namespace: "batch", Name: "nightly-etl"},
			Kind: "CronJob",
		},
	}
	base.docsByRes["jobs"] = []engine.ResourceDoc{
		{
			Ref:  engine.ResourceRef{Group: "batch", Version: "v1", Resource: "jobs", Namespace: "batch", Name: "nightly-etl-28901"},
			Kind: "Job",
			OwnerRefs: []engine.OwnerRef{
				{APIVersion: "batch/v1", Kind: "CronJob", Name: "nightly-etl", Controller: true},
			},
		},
		{
			Ref:  engine.ResourceRef{Group: "batch", Version: "v1", Resource: "jobs", Namespace: "batch", Name: "adhoc-migrate"},
			Kind: "Job",
		},
	}
	base.docsByRes["pods"] = []engine.ResourceDoc{
		{
			Ref:  engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "batch", Name: "nightly-etl-28901-aa"},
			Kind: "Pod",
			OwnerRefs: []engine.OwnerRef{
				{APIVersion: "batch/v1", Kind: "Job", Name: "nightly-etl-28901", Controller: true},
			},
		},
		{
			Ref:  engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "batch", Name: "nightly-etl-28901-bb"},
			Kind: "Pod",
			OwnerRefs: []engine.OwnerRef{
				{APIVersion: "batch/v1", Kind: "Job", Name: "nightly-etl-28901", Controller: true},
			},
		},
		{
			Ref:  engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "batch", Name: "adhoc-migrate-zz"},
			Kind: "Pod",
			OwnerRefs: []engine.OwnerRef{
				{APIVersion: "batch/v1", Kind: "Job", Name: "adhoc-migrate", Controller: true},
			},
		},
	}

	g, err := graph.NewBuilder(base).Build(context.Background(), "batch")
	if err != nil {
		t.Fatalf("graph Build failed: %v", err)
	}

	findings := []engine.Finding{
		{
			ID:       "f1",
			Analyzer: "pod_crash_oom",
			Category: engine.FindingCategoryRuntime,
			Severity: engine.SeverityCritical,
			Resource: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "batch", Name: "nightly-etl-28901-aa"},
			Title:    "Pod OOMKilled",
		},
		{
			ID:       "f2",
			Analyzer: "pod_crash_oom",
			Category: engine.FindingCategoryRuntime,
			Severity: engine.SeverityCritical,
			Resource: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "batch", Name: "nightly-etl-28901-bb"},
			Title:    "Pod OOMKilled",
		},
		{
			ID:       "f3",
			Analyzer: "workload_rollout",
			Category: engine.FindingCategoryRuntime,
			Severity: engine.SeverityCritical,
			Resource: engine.ResourceRef{Group: "batch", Version: "v1", Resource: "jobs", Namespace: "batch", Name: "nightly-etl-28901"},
			Title:    "Job Failed",
		},
		{
			ID:       "f4",
			Analyzer: "pod_crash_oom",
			Category: engine.FindingCategoryRuntime,
			Severity: engine.SeverityCritical,
			Resource: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "batch", Name: "adhoc-migrate-zz"},
			Title:    "Pod CrashLoopBackOff",
		},
		{
			ID:       "f5",
			Analyzer: "node_conditions",
			Category: engine.FindingCategoryRuntime,
			Severity: engine.SeverityWarning,
			Resource: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "worker-1"},
			Title:    "Node MemoryPressure",
		},
	}

	incidents := health.Correlate(findings, g)
	if len(incidents) != 3 {
		t.Fatalf("expected 3 collapsed incidents (CronJob, standalone Job, Node), got %d: %+v", len(incidents), incidents)
	}

	byRoot := make(map[string]engine.Incident, len(incidents))
	for _, inc := range incidents {
		byRoot[graph.NodeID(inc.RootCause)] = inc
	}

	cjInc, ok := byRoot["cronjobs/batch/nightly-etl"]
	if !ok {
		t.Fatalf("expected incident rooted at cronjobs/batch/nightly-etl, got roots: %+v", byRoot)
	}
	if len(cjInc.Findings) != 3 {
		t.Fatalf("CronJob incident should collapse all 3 findings (2 Pods + 1 Job), got %d", len(cjInc.Findings))
	}

	jobInc, ok := byRoot["jobs/batch/adhoc-migrate"]
	if !ok || len(jobInc.Findings) != 1 {
		t.Fatalf("expected standalone Job incident with 1 finding, got %+v", jobInc)
	}

	if _, ok := byRoot["nodes/worker-1"]; !ok {
		t.Fatalf("expected node finding root preserved")
	}
}
