package engine

import (
	"context"
	"errors"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"
)

type sfCall[T any] struct {
	done chan struct{}
	val  T
	err  error
}

type listCacheKey struct {
	gvr           GVR
	namespace     string
	labelSelector string
	fieldSelector string
	limit         int64
	maxItems      int64
}

type getCacheKey struct {
	gvr       GVR
	namespace string
	name      string
}

type canICacheKey struct {
	namespace string
	gvr       GVR
	name      string
	verb      string
}

// SnapshotCacheReader is an ephemeral, single-run, per-key singleflight ClusterReader wrapper
// shared across health analyzers, graph builders, and dashboard collectors to eliminate duplicate
// API server List/Get/Metrics/NetworkSignals calls within one diagnostic run.
//
// It intentionally implements ONLY ClusterReader (not optional provider interfaces) so capability
// checks against unit-test stubs preserve exact non-satisfaction. Callers unwrap optional
// providers via AsNodeStatsProvider, AsNetworkTelemetryProvider, AsNetworkFlowProvider,
// AsHubbleProbeProvider, and AsAcceleratorTelemetryProvider.
type SnapshotCacheReader struct {
	base ClusterReader

	mu           sync.Mutex
	caps         *sfCall[*ServerCapabilities]
	resolve      map[string]*sfCall[GVR]
	preferred    map[string]*sfCall[preferredResult]
	gets         map[getCacheKey]*sfCall[*ResourceDoc]
	lists        map[listCacheKey]*sfCall[[]ResourceDoc]
	describes    map[getCacheKey]*sfCall[string]
	metrics      map[string]*sfCall[*MetricsSnapshot]
	canIs        map[canICacheKey]*sfCall[bool]
	nodeStats    map[string]*sfCall[*NodeStatsSnapshot]
	netSignals   map[string]*sfCall[*NetworkSignals]
	accelSignals map[string]*sfCall[*AcceleratorSignals]
	flows        map[FlowQuery]*sfCall[*FlowSnapshot]
	hubble       *sfCall[bool]
}

type preferredResult struct {
	gvr GVR
	ok  bool
}

var _ ClusterReader = (*SnapshotCacheReader)(nil)

// NewSnapshotCacheReader wraps base in an ephemeral per-run singleflight cache.
func NewSnapshotCacheReader(base ClusterReader) *SnapshotCacheReader {
	s := &SnapshotCacheReader{base: base}
	s.Clear()
	return s
}

// Underlying recursively unwraps any SnapshotCacheReader layers to return the concrete base reader.
func (s *SnapshotCacheReader) Underlying() ClusterReader {
	if s == nil {
		return nil
	}
	cur := s.base
	for {
		nested, ok := cur.(*SnapshotCacheReader)
		if !ok || nested == nil {
			return cur
		}
		cur = nested.base
	}
}

// Clear discards all cached entries from this ephemeral run.
func (s *SnapshotCacheReader) Clear() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.caps = nil
	s.resolve = make(map[string]*sfCall[GVR])
	s.preferred = make(map[string]*sfCall[preferredResult])
	s.gets = make(map[getCacheKey]*sfCall[*ResourceDoc])
	s.lists = make(map[listCacheKey]*sfCall[[]ResourceDoc])
	s.describes = make(map[getCacheKey]*sfCall[string])
	s.metrics = make(map[string]*sfCall[*MetricsSnapshot])
	s.canIs = make(map[canICacheKey]*sfCall[bool])
	s.nodeStats = make(map[string]*sfCall[*NodeStatsSnapshot])
	s.netSignals = make(map[string]*sfCall[*NetworkSignals])
	s.accelSignals = make(map[string]*sfCall[*AcceleratorSignals])
	s.flows = make(map[FlowQuery]*sfCall[*FlowSnapshot])
	s.hubble = nil
	s.mu.Unlock()
}

// Close clears ephemeral snapshot state without closing the underlying shared ClusterReader.
func (s *SnapshotCacheReader) Close() {
	s.Clear()
}

func shouldEvictError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func doSingleflight[K comparable, T any](
	ctx context.Context,
	mu *sync.Mutex,
	getMap func() map[K]*sfCall[T],
	key K,
	fn func(context.Context) (T, error),
) (T, error) {
	mu.Lock()
	m := getMap()
	if call, ok := m[key]; ok {
		mu.Unlock()
		select {
		case <-call.done:
			return call.val, call.err
		case <-ctx.Done():
			var zero T
			return zero, ctx.Err()
		}
	}
	call := &sfCall[T]{done: make(chan struct{})}
	m[key] = call
	mu.Unlock()

	val, err := fn(ctx)

	mu.Lock()
	call.val = val
	call.err = err
	if shouldEvictError(err) {
		if cur := getMap(); cur[key] == call {
			delete(cur, key)
		}
	}
	close(call.done)
	mu.Unlock()
	return val, err
}

func doSingleflightSlot[T any](
	ctx context.Context,
	mu *sync.Mutex,
	getSlot func() **sfCall[T],
	fn func(context.Context) (T, error),
) (T, error) {
	mu.Lock()
	slot := getSlot()
	if *slot != nil {
		call := *slot
		mu.Unlock()
		select {
		case <-call.done:
			return call.val, call.err
		case <-ctx.Done():
			var zero T
			return zero, ctx.Err()
		}
	}
	call := &sfCall[T]{done: make(chan struct{})}
	*slot = call
	mu.Unlock()

	val, err := fn(ctx)

	mu.Lock()
	call.val = val
	call.err = err
	if shouldEvictError(err) {
		if cur := getSlot(); *cur == call {
			*cur = nil
		}
	}
	close(call.done)
	mu.Unlock()
	return val, err
}

// Capabilities returns singleflight-cached cluster capabilities for this run.
func (s *SnapshotCacheReader) Capabilities(ctx context.Context) (*ServerCapabilities, error) {
	if s.base == nil {
		return nil, errors.New("cluster reader is nil")
	}
	val, err := doSingleflightSlot(ctx, &s.mu, func() **sfCall[*ServerCapabilities] { return &s.caps }, s.base.Capabilities)
	if err != nil || val == nil {
		return nil, err
	}
	cp := *val
	return &cp, nil
}

// ResolveGVR returns a singleflight-cached GVR resolution for kindOrShort.
func (s *SnapshotCacheReader) ResolveGVR(ctx context.Context, kindOrShort string) (GVR, error) {
	if s.base == nil {
		return GVR{}, errors.New("cluster reader is nil")
	}
	key := strings.ToLower(strings.TrimSpace(kindOrShort))
	return doSingleflight(ctx, &s.mu, func() map[string]*sfCall[GVR] { return s.resolve }, key, func(c context.Context) (GVR, error) {
		return s.base.ResolveGVR(c, kindOrShort)
	})
}

// PreferredGVR returns a singleflight-cached preferred GVR resolution for candidates.
func (s *SnapshotCacheReader) PreferredGVR(ctx context.Context, candidates ...GVR) (GVR, bool, error) {
	if s.base == nil {
		return GVR{}, false, errors.New("cluster reader is nil")
	}
	var b strings.Builder
	for i, c := range candidates {
		if i > 0 {
			b.WriteByte('|')
		}
		b.WriteString(c.String())
	}
	res, err := doSingleflight(ctx, &s.mu, func() map[string]*sfCall[preferredResult] { return s.preferred }, b.String(), func(c context.Context) (preferredResult, error) {
		gvr, ok, pErr := s.base.PreferredGVR(c, candidates...)
		return preferredResult{gvr: gvr, ok: ok}, pErr
	})
	return res.gvr, res.ok, err
}

// Get returns a defensive copy of a singleflight-cached ResourceDoc.
func (s *SnapshotCacheReader) Get(ctx context.Context, gvr GVR, ns, name string) (*ResourceDoc, error) {
	if s.base == nil {
		return nil, errors.New("cluster reader is nil")
	}
	key := getCacheKey{gvr: gvr, namespace: ns, name: name}
	doc, err := doSingleflight(ctx, &s.mu, func() map[getCacheKey]*sfCall[*ResourceDoc] { return s.gets }, key, func(c context.Context) (*ResourceDoc, error) {
		return s.base.Get(c, gvr, ns, name)
	})
	if err != nil || doc == nil {
		return nil, err
	}
	cp := cloneResourceDocShallow(*doc)
	return &cp, nil
}

// List returns a defensive slice copy of a singleflight-cached resource list.
func (s *SnapshotCacheReader) List(ctx context.Context, gvr GVR, opts ListOptions) ([]ResourceDoc, error) {
	if s.base == nil {
		return nil, errors.New("cluster reader is nil")
	}
	key := listCacheKey{
		gvr:           gvr,
		namespace:     opts.Namespace,
		labelSelector: opts.LabelSelector,
		fieldSelector: opts.FieldSelector,
		limit:         opts.Limit,
		maxItems:      opts.MaxItems,
	}
	docs, err := doSingleflight(ctx, &s.mu, func() map[listCacheKey]*sfCall[[]ResourceDoc] { return s.lists }, key, func(c context.Context) ([]ResourceDoc, error) {
		return s.base.List(c, gvr, opts)
	})
	if err != nil {
		return nil, err
	}
	out := make([]ResourceDoc, len(docs))
	for i, d := range docs {
		out[i] = cloneResourceDocShallow(d)
	}
	return out, nil
}

// Describe returns a singleflight-cached resource description.
func (s *SnapshotCacheReader) Describe(ctx context.Context, gvr GVR, ns, name string) (string, error) {
	if s.base == nil {
		return "", errors.New("cluster reader is nil")
	}
	key := getCacheKey{gvr: gvr, namespace: ns, name: name}
	return doSingleflight(ctx, &s.mu, func() map[getCacheKey]*sfCall[string] { return s.describes }, key, func(c context.Context) (string, error) {
		return s.base.Describe(c, gvr, ns, name)
	})
}

// PodLogs always bypasses the snapshot cache and delegates directly to the base reader.
func (s *SnapshotCacheReader) PodLogs(ctx context.Context, ns, pod, container string, opts LogOptions) (io.ReadCloser, error) {
	if s.base == nil {
		return nil, errors.New("cluster reader is nil")
	}
	return s.base.PodLogs(ctx, ns, pod, container, opts)
}

// Metrics returns a defensive copy of a singleflight-cached MetricsSnapshot.
func (s *SnapshotCacheReader) Metrics(ctx context.Context, ns string) (*MetricsSnapshot, error) {
	if s.base == nil {
		return nil, errors.New("cluster reader is nil")
	}
	snap, err := doSingleflight(ctx, &s.mu, func() map[string]*sfCall[*MetricsSnapshot] { return s.metrics }, ns, func(c context.Context) (*MetricsSnapshot, error) {
		return s.base.Metrics(c, ns)
	})
	if err != nil || snap == nil {
		return nil, err
	}
	cp := *snap
	cp.Pods = slices.Clone(snap.Pods)
	cp.Nodes = slices.Clone(snap.Nodes)
	return &cp, nil
}

func isMutatingOrSecretCanI(gvr GVR, verb string) bool {
	if gvr.Group == "" && strings.EqualFold(strings.TrimSpace(gvr.Resource), "secrets") {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(verb)) {
	case "patch", "update", "create", "delete", "deletecollection":
		return true
	default:
		return false
	}
}

// CanI caches read-only non-secret checks within the run while unconditionally bypassing
// mutating verbs and v1/secrets queries for live RBAC verification.
func (s *SnapshotCacheReader) CanI(ctx context.Context, ns string, gvr GVR, name, verb string) (bool, error) {
	if s.base == nil {
		return false, errors.New("cluster reader is nil")
	}
	if isMutatingOrSecretCanI(gvr, verb) {
		return s.base.CanI(ctx, ns, gvr, name, verb)
	}
	key := canICacheKey{namespace: ns, gvr: gvr, name: name, verb: strings.ToLower(strings.TrimSpace(verb))}
	return doSingleflight(ctx, &s.mu, func() map[canICacheKey]*sfCall[bool] { return s.canIs }, key, func(c context.Context) (bool, error) {
		return s.base.CanI(c, ns, gvr, name, verb)
	})
}

// DryRunPatch always bypasses the snapshot cache.
func (s *SnapshotCacheReader) DryRunPatch(ctx context.Context, gvr GVR, ns, name string, patch []byte, patchType PatchType) (*PatchPreview, error) {
	if s.base == nil {
		return nil, errors.New("cluster reader is nil")
	}
	return s.base.DryRunPatch(ctx, gvr, ns, name, patch, patchType)
}

// ApplyPatch always bypasses the snapshot cache.
func (s *SnapshotCacheReader) ApplyPatch(ctx context.Context, gvr GVR, ns, name string, patch []byte, patchType PatchType) (*ResourceDoc, error) {
	if s.base == nil {
		return nil, errors.New("cluster reader is nil")
	}
	return s.base.ApplyPatch(ctx, gvr, ns, name, patch, patchType)
}

func cloneResourceDocShallow(d ResourceDoc) ResourceDoc {
	if len(d.OwnerRefs) > 0 {
		d.OwnerRefs = slices.Clone(d.OwnerRefs)
	}
	if len(d.Finalizers) > 0 {
		d.Finalizers = slices.Clone(d.Finalizers)
	}
	return d
}

func unwrapReader(r ClusterReader) (ClusterReader, *SnapshotCacheReader) {
	if sc, ok := r.(*SnapshotCacheReader); ok && sc != nil {
		return sc.Underlying(), sc
	}
	return r, nil
}

type cachedNodeStatsAdapter struct {
	cache *SnapshotCacheReader
	base  NodeStatsProvider
}

func (a cachedNodeStatsAdapter) NodeStats(ctx context.Context, nodeNames []string) (*NodeStatsSnapshot, error) {
	sorted := slices.Clone(nodeNames)
	sort.Strings(sorted)
	key := strings.Join(sorted, ",")
	snap, err := doSingleflight(ctx, &a.cache.mu, func() map[string]*sfCall[*NodeStatsSnapshot] { return a.cache.nodeStats }, key, func(c context.Context) (*NodeStatsSnapshot, error) {
		return a.base.NodeStats(c, sorted)
	})
	if err != nil || snap == nil {
		return nil, err
	}
	cp := *snap
	cp.Containers = slices.Clone(snap.Containers)
	return &cp, nil
}

// AsNodeStatsProvider unwraps SnapshotCacheReader safely and returns a singleflight-cached
// NodeStatsProvider only when the underlying reader implements NodeStatsProvider.
func AsNodeStatsProvider(r ClusterReader) (NodeStatsProvider, bool) {
	base, sc := unwrapReader(r)
	if base == nil {
		return nil, false
	}
	prov, ok := base.(NodeStatsProvider)
	if !ok || prov == nil {
		return nil, false
	}
	if sc != nil {
		return cachedNodeStatsAdapter{cache: sc, base: prov}, true
	}
	return prov, true
}

type cachedNetworkTelemetryAdapter struct {
	cache *SnapshotCacheReader
	base  NetworkTelemetryProvider
}

func networkSignalsKey(q NetworkSignalsQuery) string {
	nodes := slices.Clone(q.NodeNames)
	pods := slices.Clone(q.PodNames)
	sort.Strings(nodes)
	sort.Strings(pods)
	return q.Namespace + "|" + strings.Join(nodes, ",") + "|" + strings.Join(pods, ",")
}

func (a cachedNetworkTelemetryAdapter) NetworkSignals(ctx context.Context, q NetworkSignalsQuery) (*NetworkSignals, error) {
	key := networkSignalsKey(q)
	sig, err := doSingleflight(ctx, &a.cache.mu, func() map[string]*sfCall[*NetworkSignals] { return a.cache.netSignals }, key, func(c context.Context) (*NetworkSignals, error) {
		return a.base.NetworkSignals(c, q)
	})
	if err != nil || sig == nil {
		return nil, err
	}
	cp := *sig
	cp.TopDropReasons = slices.Clone(sig.TopDropReasons)
	return &cp, nil
}

// AsNetworkTelemetryProvider unwraps SnapshotCacheReader safely and returns a singleflight-cached
// NetworkTelemetryProvider only when the underlying reader implements NetworkTelemetryProvider.
func AsNetworkTelemetryProvider(r ClusterReader) (NetworkTelemetryProvider, bool) {
	base, sc := unwrapReader(r)
	if base == nil {
		return nil, false
	}
	prov, ok := base.(NetworkTelemetryProvider)
	if !ok || prov == nil {
		return nil, false
	}
	if sc != nil {
		return cachedNetworkTelemetryAdapter{cache: sc, base: prov}, true
	}
	return prov, true
}

type cachedAcceleratorTelemetryAdapter struct {
	cache *SnapshotCacheReader
	base  AcceleratorTelemetryProvider
}

func acceleratorSignalsKey(q AcceleratorSignalsQuery) string {
	nodes := slices.Clone(q.NodeNames)
	pods := slices.Clone(q.PodNames)
	sort.Strings(nodes)
	sort.Strings(pods)
	tierB := "0"
	if q.IncludeTierB {
		tierB = "1"
	}
	return q.Namespace + "|" + string(q.Kind) + "|" + q.Workload + "|" + tierB + "|" + strings.Join(nodes, ",") + "|" + strings.Join(pods, ",")
}

func (a cachedAcceleratorTelemetryAdapter) AcceleratorSignals(ctx context.Context, q AcceleratorSignalsQuery) (*AcceleratorSignals, error) {
	key := acceleratorSignalsKey(q)
	sig, err := doSingleflight(ctx, &a.cache.mu, func() map[string]*sfCall[*AcceleratorSignals] { return a.cache.accelSignals }, key, func(c context.Context) (*AcceleratorSignals, error) {
		return a.base.AcceleratorSignals(c, q)
	})
	if err != nil || sig == nil {
		return nil, err
	}
	return CloneAcceleratorSignals(sig), nil
}

// AsAcceleratorTelemetryProvider unwraps SnapshotCacheReader safely and returns a singleflight-cached
// AcceleratorTelemetryProvider only when the underlying reader implements AcceleratorTelemetryProvider.
func AsAcceleratorTelemetryProvider(r ClusterReader) (AcceleratorTelemetryProvider, bool) {
	base, sc := unwrapReader(r)
	if base == nil {
		return nil, false
	}
	prov, ok := base.(AcceleratorTelemetryProvider)
	if !ok || prov == nil {
		return nil, false
	}
	if sc != nil {
		return cachedAcceleratorTelemetryAdapter{cache: sc, base: prov}, true
	}
	return prov, true
}

type cachedNetworkFlowAdapter struct {
	cache *SnapshotCacheReader
	base  NetworkFlowProvider
}

func (a cachedNetworkFlowAdapter) GetFlows(ctx context.Context, q FlowQuery) (*FlowSnapshot, error) {
	snap, err := doSingleflight(ctx, &a.cache.mu, func() map[FlowQuery]*sfCall[*FlowSnapshot] { return a.cache.flows }, q, func(c context.Context) (*FlowSnapshot, error) {
		return a.base.GetFlows(c, q)
	})
	if err != nil || snap == nil {
		return nil, err
	}
	cp := *snap
	cp.Flows = slices.Clone(snap.Flows)
	return &cp, nil
}

// AsNetworkFlowProvider unwraps SnapshotCacheReader safely and returns a singleflight-cached
// NetworkFlowProvider only when the underlying reader implements NetworkFlowProvider.
func AsNetworkFlowProvider(r ClusterReader) (NetworkFlowProvider, bool) {
	base, sc := unwrapReader(r)
	if base == nil {
		return nil, false
	}
	prov, ok := base.(NetworkFlowProvider)
	if !ok || prov == nil {
		return nil, false
	}
	if sc != nil {
		return cachedNetworkFlowAdapter{cache: sc, base: prov}, true
	}
	return prov, true
}

type cachedHubbleProbeAdapter struct {
	cache *SnapshotCacheReader
	base  HubbleProbeProvider
}

func (a cachedHubbleProbeAdapter) DetectHubbleRelay(ctx context.Context) (bool, error) {
	return doSingleflightSlot(ctx, &a.cache.mu, func() **sfCall[bool] { return &a.cache.hubble }, a.base.DetectHubbleRelay)
}

// AsHubbleProbeProvider unwraps SnapshotCacheReader safely and returns a singleflight-cached
// HubbleProbeProvider only when the underlying reader implements HubbleProbeProvider.
func AsHubbleProbeProvider(r ClusterReader) (HubbleProbeProvider, bool) {
	base, sc := unwrapReader(r)
	if base == nil {
		return nil, false
	}
	prov, ok := base.(HubbleProbeProvider)
	if !ok || prov == nil {
		return nil, false
	}
	if sc != nil {
		return cachedHubbleProbeAdapter{cache: sc, base: prov}, true
	}
	return prov, true
}

// AsDiscoveredResourceProvider unwraps SnapshotCacheReader to access DiscoveredResourceProvider.
func AsDiscoveredResourceProvider(r ClusterReader) (DiscoveredResourceProvider, bool) {
	base, _ := unwrapReader(r)
	if base == nil {
		return nil, false
	}
	prov, ok := base.(DiscoveredResourceProvider)
	return prov, ok && prov != nil
}

// AsBoundedListReader unwraps SnapshotCacheReader to access BoundedListReader.
func AsBoundedListReader(r ClusterReader) (BoundedListReader, bool) {
	base, _ := unwrapReader(r)
	if base == nil {
		return nil, false
	}
	prov, ok := base.(BoundedListReader)
	return prov, ok && prov != nil
}

// AsClusterMutator unwraps SnapshotCacheReader to access ClusterMutator.
func AsClusterMutator(r ClusterReader) (ClusterMutator, bool) {
	base, _ := unwrapReader(r)
	if base == nil {
		return nil, false
	}
	prov, ok := base.(ClusterMutator)
	return prov, ok && prov != nil
}

// AsPDBEvaluator unwraps SnapshotCacheReader to access PDBEvaluator.
func AsPDBEvaluator(r ClusterReader) (PDBEvaluator, bool) {
	base, _ := unwrapReader(r)
	if base == nil {
		return nil, false
	}
	prov, ok := base.(PDBEvaluator)
	return prov, ok && prov != nil
}

// AsRolloutWatcher unwraps SnapshotCacheReader to access RolloutWatcher.
func AsRolloutWatcher(r ClusterReader) (RolloutWatcher, bool) {
	base, _ := unwrapReader(r)
	if base == nil {
		return nil, false
	}
	prov, ok := base.(RolloutWatcher)
	return prov, ok && prov != nil
}

// AsWatchChangeNotifier unwraps SnapshotCacheReader to access WatchChangeNotifier.
func AsWatchChangeNotifier(r ClusterReader) (WatchChangeNotifier, bool) {
	base, _ := unwrapReader(r)
	if base == nil {
		return nil, false
	}
	prov, ok := base.(WatchChangeNotifier)
	return prov, ok && prov != nil
}
