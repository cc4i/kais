package engine_test

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

type stubBaseReader struct {
	listCalls     atomic.Int32
	getCalls      atomic.Int32
	capCalls      atomic.Int32
	canICalls     atomic.Int32
	metricsCalls  atomic.Int32
	dryRunCalls   atomic.Int32
	applyCalls    atomic.Int32
	closeCalls    atomic.Int32
	listDelay     time.Duration
	listErrByRes  map[string]error
	listDocsByRes map[string][]engine.ResourceDoc
	canIResult    bool
}

func (s *stubBaseReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	s.capCalls.Add(1)
	return &engine.ServerCapabilities{ServerVersion: "v1.31.0", Major: 1, Minor: 31}, nil
}

func (s *stubBaseReader) ResolveGVR(_ context.Context, kind string) (engine.GVR, error) {
	return engine.GVR{Version: "v1", Resource: kind}, nil
}

func (s *stubBaseReader) PreferredGVR(_ context.Context, candidates ...engine.GVR) (engine.GVR, bool, error) {
	if len(candidates) == 0 {
		return engine.GVR{}, false, nil
	}
	return candidates[0], true, nil
}

func (s *stubBaseReader) Get(_ context.Context, gvr engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
	s.getCalls.Add(1)
	return &engine.ResourceDoc{
		Ref:  engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
		Kind: "Pod",
	}, nil
}

func (s *stubBaseReader) List(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	s.listCalls.Add(1)
	if s.listDelay > 0 {
		select {
		case <-time.After(s.listDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err := s.listErrByRes[gvr.Resource]; err != nil {
		return nil, err
	}
	if docs, ok := s.listDocsByRes[gvr.Resource]; ok {
		return docs, nil
	}
	return []engine.ResourceDoc{
		{Ref: engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: opts.Namespace, Name: "a"}},
		{Ref: engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: opts.Namespace, Name: "b"}},
	}, nil
}

func (s *stubBaseReader) Describe(context.Context, engine.GVR, string, string) (string, error) {
	return "desc", nil
}

func (s *stubBaseReader) PodLogs(context.Context, string, string, string, engine.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(nil), nil
}

func (s *stubBaseReader) Metrics(context.Context, string) (*engine.MetricsSnapshot, error) {
	s.metricsCalls.Add(1)
	return &engine.MetricsSnapshot{Available: true}, nil
}

func (s *stubBaseReader) CanI(context.Context, string, engine.GVR, string, string) (bool, error) {
	s.canICalls.Add(1)
	return s.canIResult, nil
}

func (s *stubBaseReader) DryRunPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.PatchPreview, error) {
	s.dryRunCalls.Add(1)
	return &engine.PatchPreview{DryRunPassed: true}, nil
}

func (s *stubBaseReader) ApplyPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.ResourceDoc, error) {
	s.applyCalls.Add(1)
	return &engine.ResourceDoc{}, nil
}

func (s *stubBaseReader) Close() {
	s.closeCalls.Add(1)
}

type stubFullProvidersReader struct {
	*stubBaseReader
	nodeStatsCalls atomic.Int32
	netSigCalls    atomic.Int32
	flowCalls      atomic.Int32
	hubbleCalls    atomic.Int32
}

func (s *stubFullProvidersReader) NodeStats(context.Context, []string) (*engine.NodeStatsSnapshot, error) {
	s.nodeStatsCalls.Add(1)
	return &engine.NodeStatsSnapshot{Available: true, ScrapedNodes: 2}, nil
}

func (s *stubFullProvidersReader) NetworkSignals(context.Context, engine.NetworkSignalsQuery) (*engine.NetworkSignals, error) {
	s.netSigCalls.Add(1)
	return &engine.NetworkSignals{Available: true, DropRatePerS: 1.5}, nil
}

func (s *stubFullProvidersReader) GetFlows(context.Context, engine.FlowQuery) (*engine.FlowSnapshot, error) {
	s.flowCalls.Add(1)
	return &engine.FlowSnapshot{Available: true, Source: "hubble-grpc"}, nil
}

func (s *stubFullProvidersReader) DetectHubbleRelay(context.Context) (bool, error) {
	s.hubbleCalls.Add(1)
	return true, nil
}

func TestSnapshotCacheReaderSingleflightDeduplicationAndClear(t *testing.T) {
	t.Parallel()

	base := &stubBaseReader{listDelay: 15 * time.Millisecond, canIResult: true}
	cache := engine.NewSnapshotCacheReader(base)

	if cache.Underlying() != base {
		t.Fatalf("Underlying() did not return base reader")
	}

	const workers = 6
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			docs, err := cache.List(context.Background(), engine.GVRPods, engine.ListOptions{Namespace: "prod"})
			if err != nil {
				t.Errorf("List failed: %v", err)
				return
			}
			if len(docs) != 2 {
				t.Errorf("got %d docs, want 2", len(docs))
				return
			}
			// Mutate returned slice to verify defensive copy prevents data races.
			docs[0].Ref.Name = "mutated"
		}()
	}
	wg.Wait()

	if got := base.listCalls.Load(); got != 1 {
		t.Fatalf("concurrent List(pods, prod) called underlying %d times, want 1", got)
	}

	// Verify cached copy was not mutated by caller slice writes.
	docs, err := cache.List(context.Background(), engine.GVRPods, engine.ListOptions{Namespace: "prod"})
	if err != nil || len(docs) != 2 || docs[0].Ref.Name != "a" {
		t.Fatalf("cached slice was mutated or corrupt: docs=%+v err=%v", docs, err)
	}

	// Clear drops ephemeral entries without closing underlying shared reader.
	cache.Close()
	if base.closeCalls.Load() != 0 {
		t.Fatalf("SnapshotCacheReader.Close must not close shared underlying reader")
	}
	if _, err := cache.List(context.Background(), engine.GVRPods, engine.ListOptions{Namespace: "prod"}); err != nil {
		t.Fatalf("List after Clear failed: %v", err)
	}
	if got := base.listCalls.Load(); got != 2 {
		t.Fatalf("List after Clear called underlying %d times, want 2", got)
	}
}

func TestSnapshotCacheReaderPreservesOptionalProviderNonSatisfactionAndCachesSupportedProviders(t *testing.T) {
	t.Parallel()

	// 1. Plain ClusterReader stub does NOT implement optional providers.
	plain := &stubBaseReader{}
	plainCache := engine.NewSnapshotCacheReader(plain)

	if _, ok := any(plainCache).(engine.NodeStatsProvider); ok {
		t.Fatalf("SnapshotCacheReader must NOT statically implement NodeStatsProvider")
	}
	if _, ok := any(plainCache).(engine.NetworkTelemetryProvider); ok {
		t.Fatalf("SnapshotCacheReader must NOT statically implement NetworkTelemetryProvider")
	}
	if _, ok := any(plainCache).(engine.NetworkFlowProvider); ok {
		t.Fatalf("SnapshotCacheReader must NOT statically implement NetworkFlowProvider")
	}
	if _, ok := any(plainCache).(engine.HubbleProbeProvider); ok {
		t.Fatalf("SnapshotCacheReader must NOT statically implement HubbleProbeProvider")
	}
	if nsp, ok := engine.AsNodeStatsProvider(plainCache); ok || nsp != nil {
		t.Fatalf("AsNodeStatsProvider(plainCache) = (%v, %v), want (nil, false)", nsp, ok)
	}
	if ntp, ok := engine.AsNetworkTelemetryProvider(plainCache); ok || ntp != nil {
		t.Fatalf("AsNetworkTelemetryProvider(plainCache) = (%v, %v), want (nil, false)", ntp, ok)
	}
	if nfp, ok := engine.AsNetworkFlowProvider(plainCache); ok || nfp != nil {
		t.Fatalf("AsNetworkFlowProvider(plainCache) = (%v, %v), want (nil, false)", nfp, ok)
	}
	if hp, ok := engine.AsHubbleProbeProvider(plainCache); ok || hp != nil {
		t.Fatalf("AsHubbleProbeProvider(plainCache) = (%v, %v), want (nil, false)", hp, ok)
	}

	// 2. Reader supporting all optional providers gets singleflight caching via As*Provider.
	full := &stubFullProvidersReader{stubBaseReader: &stubBaseReader{}}
	fullCache := engine.NewSnapshotCacheReader(full)

	ntp, ok := engine.AsNetworkTelemetryProvider(fullCache)
	if !ok || ntp == nil {
		t.Fatalf("expected AsNetworkTelemetryProvider to unwrap supported provider")
	}
	for range 3 {
		sig, err := ntp.NetworkSignals(context.Background(), engine.NetworkSignalsQuery{Namespace: "prod", NodeNames: []string{"n2", "n1"}})
		if err != nil || !sig.Available {
			t.Fatalf("NetworkSignals failed: sig=%+v err=%v", sig, err)
		}
	}
	if got := full.netSigCalls.Load(); got != 1 {
		t.Fatalf("NetworkSignals called underlying %d times, want 1", got)
	}

	nsp, ok := engine.AsNodeStatsProvider(fullCache)
	if !ok || nsp == nil {
		t.Fatalf("expected AsNodeStatsProvider to unwrap supported provider")
	}
	for range 2 {
		if _, err := nsp.NodeStats(context.Background(), []string{"n2", "n1"}); err != nil {
			t.Fatalf("NodeStats failed: %v", err)
		}
	}
	if got := full.nodeStatsCalls.Load(); got != 1 {
		t.Fatalf("NodeStats called underlying %d times, want 1", got)
	}

	hp, ok := engine.AsHubbleProbeProvider(fullCache)
	if !ok || hp == nil {
		t.Fatalf("expected AsHubbleProbeProvider to unwrap supported provider")
	}
	for range 2 {
		if avail, err := hp.DetectHubbleRelay(context.Background()); err != nil || !avail {
			t.Fatalf("DetectHubbleRelay failed: avail=%v err=%v", avail, err)
		}
	}
	if got := full.hubbleCalls.Load(); got != 1 {
		t.Fatalf("DetectHubbleRelay called underlying %d times, want 1", got)
	}

	nfp, ok := engine.AsNetworkFlowProvider(fullCache)
	if !ok || nfp == nil {
		t.Fatalf("expected AsNetworkFlowProvider to unwrap supported provider")
	}
	for range 2 {
		if snap, err := nfp.GetFlows(context.Background(), engine.FlowQuery{Namespace: "prod"}); err != nil || !snap.Available {
			t.Fatalf("GetFlows failed: snap=%+v err=%v", snap, err)
		}
	}
	if got := full.flowCalls.Load(); got != 1 {
		t.Fatalf("GetFlows called underlying %d times, want 1", got)
	}
}

func TestSnapshotCacheReaderBypassesMutatingAndSecretCanIAndIsolatesPartialRBACErrors(t *testing.T) {
	t.Parallel()

	base := &stubBaseReader{
		canIResult: true,
		listErrByRes: map[string]error{
			"cronjobs": engine.ErrForbidden,
		},
	}
	cache := engine.NewSnapshotCacheReader(base)

	// Read-only non-secret CanI is cached.
	for range 3 {
		if ok, err := cache.CanI(context.Background(), "prod", engine.GVRPods, "", "list"); err != nil || !ok {
			t.Fatalf("read CanI failed: %v %v", ok, err)
		}
	}
	if got := base.canICalls.Load(); got != 1 {
		t.Fatalf("read-only non-secret CanI called %d times, want 1", got)
	}

	// Mutating verbs and v1/secrets CanI ALWAYS bypass the cache.
	for _, tc := range []struct {
		gvr  engine.GVR
		verb string
	}{
		{engine.GVRDeployments, "patch"},
		{engine.GVRDeployments, "patch"},
		{engine.GVRPods, "delete"},
		{engine.GVRSecrets, "get"},
		{engine.GVRSecrets, "get"},
	} {
		if _, err := cache.CanI(context.Background(), "prod", tc.gvr, "x", tc.verb); err != nil {
			t.Fatalf("CanI(%s,%s) failed: %v", tc.gvr, tc.verb, err)
		}
	}
	// 1 cached + 5 bypassed = 6
	if got := base.canICalls.Load(); got != 6 {
		t.Fatalf("mutating/secret CanI bypass calls = %d, want 6", got)
	}

	// DryRunPatch and ApplyPatch always bypass.
	_, _ = cache.DryRunPatch(context.Background(), engine.GVRDeployments, "prod", "api", []byte("{}"), engine.PatchMerge)
	_, _ = cache.DryRunPatch(context.Background(), engine.GVRDeployments, "prod", "api", []byte("{}"), engine.PatchMerge)
	_, _ = cache.ApplyPatch(context.Background(), engine.GVRDeployments, "prod", "api", []byte("{}"), engine.PatchMerge)
	if base.dryRunCalls.Load() != 2 || base.applyCalls.Load() != 1 {
		t.Fatalf("patch calls bypassed improperly: dryRun=%d apply=%d", base.dryRunCalls.Load(), base.applyCalls.Load())
	}

	// Partial 403 RBAC error is isolated per key and does not poison unrelated GVRs.
	if _, err := cache.List(context.Background(), engine.GVRCronJobs, engine.ListOptions{Namespace: "batch"}); !errors.Is(err, engine.ErrForbidden) {
		t.Fatalf("expected ErrForbidden for cronjobs, got %v", err)
	}
	if docs, err := cache.List(context.Background(), engine.GVRJobs, engine.ListOptions{Namespace: "batch"}); err != nil || len(docs) != 2 {
		t.Fatalf("unrelated GVRJobs failed after cronjobs 403: docs=%d err=%v", len(docs), err)
	}
}
