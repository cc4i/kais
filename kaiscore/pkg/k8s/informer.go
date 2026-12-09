package k8s

import (
	"container/list"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/cache"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

const (
	defaultInformerMaxNamespaces   = 8
	defaultInformerResyncPeriod    = 5 * time.Minute
	defaultInformerSyncTimeout     = 500 * time.Millisecond
	defaultInformerMaxInitialItems = int64(10000)
	defaultWatchNotifyDebounce     = 500 * time.Millisecond
	lastAppliedConfigAnnotation    = "kubectl.kubernetes.io/last-applied-configuration"
)

var errInformerInitialListCapped = errors.New("informer initial list exceeded MaxItems ceiling")

// InformerOptions tunes bounded LRU informer behavior for live TUI/dashboard consumers.
type InformerOptions struct {
	MaxNamespaces   int
	ResyncPeriod    time.Duration
	SyncTimeout     time.Duration
	MaxInitialItems int64
	NotifyDebounce  time.Duration
}

type watchScopeKey struct {
	gvr       engine.GVR
	namespace string
}

type watchSubscriber struct {
	ch        chan struct{}
	closeOnce sync.Once
}

type informerEntry struct {
	inf       cache.SharedIndexInformer
	stopCh    chan struct{}
	abortCh   chan struct{}
	closeOnce sync.Once
	abortOnce sync.Once
	closed    atomic.Bool
	aborted   atomic.Bool
}

func newInformerEntry(inf cache.SharedIndexInformer) *informerEntry {
	return &informerEntry{
		inf:     inf,
		stopCh:  make(chan struct{}),
		abortCh: make(chan struct{}),
	}
}

func (e *informerEntry) close() {
	e.closeOnce.Do(func() {
		e.closed.Store(true)
		close(e.stopCh)
	})
}

func (e *informerEntry) markAborted() {
	e.abortOnce.Do(func() {
		e.aborted.Store(true)
		close(e.abortCh)
	})
	e.close()
}

func (e *informerEntry) isClosed() bool  { return e.closed.Load() }
func (e *informerEntry) isAborted() bool { return e.aborted.Load() }

type nsInformerPool struct {
	namespace string
	informers map[engine.GVR]*informerEntry
	closed    bool
}

func newNSInformerPool(ns string) *nsInformerPool {
	return &nsInformerPool{
		namespace: ns,
		informers: make(map[engine.GVR]*informerEntry),
	}
}

func (p *nsInformerPool) close() {
	if p == nil || p.closed {
		return
	}
	p.closed = true
	for _, entry := range p.informers {
		entry.close()
	}
	clear(p.informers)
}

// InformerReader implements engine.ClusterReader, engine.BoundedListReader, and
// engine.WatchChangeNotifier with a dedicated cluster-scoped pool and an LRU-bounded
// 8-namespace SharedIndexInformer pool built directly over dynamic.Interface + tools/cache
// (avoiding dynamicinformer's 15 MB kubernetes/scheme init bloat).
//
// Production safety invariants:
//   - Skips non-watchable GVRs (metrics.k8s.io/* or resources lacking list+watch verbs).
//   - Excludes v1/secrets from long-lived informer heap residency.
//   - Caps initial ListWatch pagination at MaxInitialItems (10,000), stripping managedFields
//     and kubectl.kubernetes.io/last-applied-configuration per page and in SetTransform;
//     aborts promotion and falls back to bounded DirectReader.ListBounded on truncation or 403.
type InformerReader struct {
	*DirectReader

	maxNamespaces   int
	resyncPeriod    time.Duration
	syncTimeout     time.Duration
	maxInitialItems int64
	notifyDebounce  time.Duration

	mu           sync.Mutex
	poolsClosed  bool
	clusterPool  *nsInformerPool
	lru          *list.List
	entries      map[string]*list.Element
	bypassed     map[watchScopeKey]bool
	evictedCount int

	watchMu        sync.Mutex
	watchClosed    bool
	closeCh        chan struct{}
	closeChOnce    sync.Once
	versions       map[watchScopeKey]uint64
	subs           map[watchScopeKey]map[*watchSubscriber]struct{}
	debounceArmed  map[watchScopeKey]bool
	debounceTimers map[watchScopeKey]*time.Timer
}

var (
	_ engine.ClusterReader                = (*InformerReader)(nil)
	_ engine.BoundedListReader            = (*InformerReader)(nil)
	_ engine.WatchChangeNotifier          = (*InformerReader)(nil)
	_ engine.ClusterMutator               = (*InformerReader)(nil)
	_ engine.PDBEvaluator                 = (*InformerReader)(nil)
	_ engine.RolloutWatcher               = (*InformerReader)(nil)
	_ engine.NodeStatsProvider            = (*InformerReader)(nil)
	_ engine.DiscoveredResourceProvider   = (*InformerReader)(nil)
	_ engine.NetworkTelemetryProvider     = (*InformerReader)(nil)
	_ engine.NetworkFlowProvider          = (*InformerReader)(nil)
	_ engine.HubbleProbeProvider          = (*InformerReader)(nil)
	_ engine.AcceleratorTelemetryProvider = (*InformerReader)(nil)
)

// NewInformerReader creates an LRU-bounded InformerReader backed by dynamic client & ClusterHelper.
func NewInformerReader(helper ClusterHelper, dyn dynamic.Interface, contextName string, opts InformerOptions) *InformerReader {
	return NewInformerReaderFromDirect(NewDirectReader(helper, dyn, contextName), opts)
}

// NewInformerReaderFromDirect wraps an existing DirectReader in a hardened InformerReader.
func NewInformerReaderFromDirect(dr *DirectReader, opts InformerOptions) *InformerReader {
	if opts.MaxNamespaces <= 0 {
		opts.MaxNamespaces = defaultInformerMaxNamespaces
	}
	if opts.ResyncPeriod <= 0 {
		opts.ResyncPeriod = defaultInformerResyncPeriod
	}
	if opts.SyncTimeout <= 0 {
		opts.SyncTimeout = defaultInformerSyncTimeout
	}
	if opts.MaxInitialItems <= 0 {
		opts.MaxInitialItems = defaultInformerMaxInitialItems
	}
	if opts.NotifyDebounce <= 0 {
		opts.NotifyDebounce = defaultWatchNotifyDebounce
	}
	return &InformerReader{
		DirectReader:    dr,
		maxNamespaces:   opts.MaxNamespaces,
		resyncPeriod:    opts.ResyncPeriod,
		syncTimeout:     opts.SyncTimeout,
		maxInitialItems: opts.MaxInitialItems,
		notifyDebounce:  opts.NotifyDebounce,
		clusterPool:     newNSInformerPool(""),
		lru:             list.New(),
		entries:         make(map[string]*list.Element),
		bypassed:        make(map[watchScopeKey]bool),
		closeCh:         make(chan struct{}),
		versions:        make(map[watchScopeKey]uint64),
		subs:            make(map[watchScopeKey]map[*watchSubscriber]struct{}),
		debounceArmed:   make(map[watchScopeKey]bool),
		debounceTimers:  make(map[watchScopeKey]*time.Timer),
	}
}

// List serves cached objects from the cluster or LRU informer pool (falling back to bounded
// DirectReader when FieldSelector is set, GVR is non-watchable/Secrets, or initial sync fails).
func (r *InformerReader) List(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	docs, _, err := r.ListBounded(ctx, gvr, opts)
	return docs, err
}

// ListBounded serves bounded objects from the cluster or LRU informer pool with DirectReader fallback.
func (r *InformerReader) ListBounded(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, engine.ListMeta, error) {
	if r == nil || r.DirectReader == nil {
		return nil, engine.ListMeta{}, errors.New("informer reader is nil")
	}
	if opts.FieldSelector != "" || r.dyn == nil || isSecretGVR(gvr) || !r.SupportsWatch(ctx, gvr) {
		return r.DirectReader.ListBounded(ctx, gvr, opts)
	}

	clusterScoped := r.isClusterScoped(ctx, gvr)
	effectiveNS := opts.Namespace
	if clusterScoped {
		effectiveNS = ""
	}
	key := watchScopeKey{gvr: gvr, namespace: effectiveNS}

	entry, bypassed := r.ensureInformer(key, clusterScoped)
	if bypassed || entry == nil {
		return r.DirectReader.ListBounded(ctx, gvr, opts)
	}

	if !waitForSyncOrAbort(ctx, entry.inf.HasSynced, entry.abortCh, r.syncTimeout) {
		if !entry.isAborted() {
			// SyncTimeout expired: stop the lagging reflector cleanly so zero goroutines spin.
			r.abortEntry(key, clusterScoped, entry, false)
		}
		return r.DirectReader.ListBounded(ctx, gvr, opts)
	}
	if entry.isAborted() {
		return r.DirectReader.ListBounded(ctx, gvr, opts)
	}

	sel := labels.Everything()
	if opts.LabelSelector != "" {
		parsed, err := labels.Parse(opts.LabelSelector)
		if err != nil {
			return nil, engine.ListMeta{}, err
		}
		sel = parsed
	}

	maxItems := effectiveMaxListItems(opts.MaxItems)
	items := entry.inf.GetStore().List()
	capHint := len(items)
	if capHint > int(hardMaxListItems) {
		capHint = int(hardMaxListItems)
	}
	docs := make([]engine.ResourceDoc, 0, capHint)
	truncated := false
	for _, item := range items {
		u, ok := item.(*unstructured.Unstructured)
		if !ok {
			continue
		}
		if !sel.Matches(labels.Set(u.GetLabels())) {
			continue
		}
		if int64(len(docs)) >= maxItems {
			truncated = true
			break
		}
		docs = append(docs, unstructuredToDoc(gvr, u))
	}
	return docs, engine.ListMeta{
		Truncated: truncated,
		ItemCount: len(docs),
	}, nil
}

// WatchVersion returns the monotonic watch-event counter for (gvr, ns).
func (r *InformerReader) WatchVersion(gvr engine.GVR, ns string) uint64 {
	if r == nil {
		return 0
	}
	key := r.normalizeWatchKey(gvr, ns)
	r.watchMu.Lock()
	v := r.versions[key]
	r.watchMu.Unlock()
	return v
}

// Subscribe returns a debounced notification channel that fires when watch add/update/delete
// events occur for (gvr, ns). The channel closes automatically when ctx or the reader closes.
func (r *InformerReader) Subscribe(ctx context.Context, gvr engine.GVR, ns string) <-chan struct{} {
	ch := make(chan struct{}, 1)
	if r == nil {
		close(ch)
		return ch
	}
	if ctx == nil {
		ctx = context.Background()
	}
	key := r.normalizeWatchKey(gvr, ns)
	sub := &watchSubscriber{ch: ch}

	r.watchMu.Lock()
	if r.watchClosed || ctx.Err() != nil {
		r.watchMu.Unlock()
		close(ch)
		return ch
	}
	if r.subs[key] == nil {
		r.subs[key] = make(map[*watchSubscriber]struct{})
	}
	r.subs[key][sub] = struct{}{}
	closeCh := r.closeCh
	r.watchMu.Unlock()

	go func() {
		select {
		case <-ctx.Done():
		case <-closeCh:
		}
		r.unsubscribe(key, sub)
	}()

	return ch
}

// ActiveNamespaces returns the namespaced scopes currently tracked in the LRU informer pool
// (cluster-scoped informers live in a separate dedicated pool and are not counted here).
func (r *InformerReader) ActiveNamespaces() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, r.lru.Len())
	for e := r.lru.Front(); e != nil; e = e.Next() {
		pool := e.Value.(*nsInformerPool)
		out = append(out, pool.namespace)
	}
	return out
}

// EvictedCount returns the total number of evicted LRU namespace pools.
func (r *InformerReader) EvictedCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.evictedCount
}

// Close shuts down every active cluster-scoped and namespaced informer stop channel cleanly,
// terminates watch notification timers/subscribers, and releases the embedded DirectReader.
func (r *InformerReader) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.poolsClosed = true
	if r.clusterPool != nil {
		r.clusterPool.close()
	}
	for e := r.lru.Front(); e != nil; e = e.Next() {
		e.Value.(*nsInformerPool).close()
	}
	r.lru.Init()
	r.entries = make(map[string]*list.Element)
	r.mu.Unlock()

	r.watchMu.Lock()
	r.watchClosed = true
	r.closeChOnce.Do(func() { close(r.closeCh) })
	for k, t := range r.debounceTimers {
		t.Stop()
		delete(r.debounceTimers, k)
	}
	clear(r.debounceArmed)
	for k, set := range r.subs {
		for sub := range set {
			sub.closeOnce.Do(func() { close(sub.ch) })
		}
		delete(r.subs, k)
	}
	r.watchMu.Unlock()

	if r.DirectReader != nil {
		r.DirectReader.Close()
	}
}

func (r *InformerReader) isClusterScoped(ctx context.Context, gvr engine.GVR) bool {
	if r.discovery != nil {
		return r.discovery.IsClusterScoped(ctx, gvr)
	}
	return isKnownClusterScopedGVR(gvr)
}

func (r *InformerReader) normalizeWatchKey(gvr engine.GVR, ns string) watchScopeKey {
	if r.discovery != nil {
		if r.discovery.IsClusterScopedCached(gvr) {
			ns = ""
		}
	} else if isKnownClusterScopedGVR(gvr) {
		ns = ""
	}
	return watchScopeKey{gvr: gvr, namespace: ns}
}

type boundedListWatcher struct {
	*cache.ListWatch
}

// IsWatchListSemanticsUnSupported disables client-go WatchList streaming on initial sync so
// Reflector always executes InformerReader's bounded MaxItems=10000 paginated ListWithContextFunc
// and per-page metadata stripping before opening any watch stream (CO-6).
func (*boundedListWatcher) IsWatchListSemanticsUnSupported() bool {
	return true
}

func (r *InformerReader) ensureInformer(key watchScopeKey, clusterScoped bool) (*informerEntry, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.poolsClosed || r.bypassed[key] {
		return nil, true
	}

	var pool *nsInformerPool
	if clusterScoped {
		if r.clusterPool == nil {
			r.clusterPool = newNSInformerPool("")
		}
		pool = r.clusterPool
	} else {
		if elem, ok := r.entries[key.namespace]; ok {
			r.lru.MoveToFront(elem)
			pool = elem.Value.(*nsInformerPool)
		} else {
			if r.lru.Len() >= r.maxNamespaces {
				if tail := r.lru.Back(); tail != nil {
					evicted := tail.Value.(*nsInformerPool)
					evicted.close()
					delete(r.entries, evicted.namespace)
					r.lru.Remove(tail)
					r.evictedCount++
				}
			}
			pool = newNSInformerPool(key.namespace)
			elem := r.lru.PushFront(pool)
			r.entries[key.namespace] = elem
		}
	}

	if existing, exists := pool.informers[key.gvr]; exists && !existing.isClosed() {
		return existing, false
	}

	ri := r.resourceClient(key.gvr, key.namespace)
	entry := newInformerEntry(nil)

	lw := &cache.ListWatch{
		ListWithContextFunc: func(listCtx context.Context, options metav1.ListOptions) (runtime.Object, error) {
			return r.listInitialBounded(listCtx, ri, key, clusterScoped, entry, options)
		},
		WatchFuncWithContext: func(watchCtx context.Context, options metav1.ListOptions) (watch.Interface, error) {
			if entry.isClosed() {
				return nil, context.Canceled
			}
			w, err := ri.Watch(watchCtx, options)
			if err != nil {
				if apierrors.IsForbidden(err) || errors.Is(err, engine.ErrForbidden) || apierrors.IsMethodNotSupported(err) {
					r.abortEntry(key, clusterScoped, entry, true)
				}
				return nil, err
			}
			return w, nil
		},
	}

	inf := cache.NewSharedIndexInformer(&boundedListWatcher{ListWatch: lw}, &unstructured.Unstructured{}, r.resyncPeriod, cache.Indexers{
		cache.NamespaceIndex: cache.MetaNamespaceIndexFunc,
	})
	_ = inf.SetTransform(func(obj any) (any, error) {
		if u, ok := obj.(*unstructured.Unstructured); ok {
			cp := u.DeepCopy()
			stripInformerHeavyMetadata(cp)
			return cp, nil
		}
		return obj, nil
	})
	_ = inf.SetWatchErrorHandler(func(_ *cache.Reflector, err error) {
		if apierrors.IsForbidden(err) || errors.Is(err, engine.ErrForbidden) ||
			errors.Is(err, errInformerInitialListCapped) || apierrors.IsMethodNotSupported(err) {
			r.abortEntry(key, clusterScoped, entry, true)
		}
	})
	_, _ = inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(_ any) { r.recordWatchChange(key) },
		UpdateFunc: func(_, _ any) { r.recordWatchChange(key) },
		DeleteFunc: func(_ any) { r.recordWatchChange(key) },
	})

	entry.inf = inf
	pool.informers[key.gvr] = entry
	go inf.Run(entry.stopCh)
	return entry, false
}

func (r *InformerReader) listInitialBounded(
	ctx context.Context,
	ri dynamic.ResourceInterface,
	key watchScopeKey,
	clusterScoped bool,
	entry *informerEntry,
	options metav1.ListOptions,
) (runtime.Object, error) {
	pageLimit := defaultListLimit
	if options.Limit > 0 && options.Limit < pageLimit {
		pageLimit = options.Limit
	}
	pageOpts := options
	pageOpts.Limit = pageLimit

	var (
		allItems    []unstructured.Unstructured
		apiVersion  string
		kind        string
		resourceVer string
		cont        string
	)
	for {
		if entry.isClosed() {
			return nil, context.Canceled
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		page, err := ri.List(ctx, pageOpts)
		if err != nil {
			if apierrors.IsForbidden(err) || errors.Is(err, engine.ErrForbidden) {
				r.abortEntry(key, clusterScoped, entry, true)
			}
			return nil, err
		}
		if apiVersion == "" {
			apiVersion = page.GetAPIVersion()
			kind = page.GetKind()
			resourceVer = page.GetResourceVersion()
		}
		for i := range page.Items {
			if int64(len(allItems)) >= r.maxInitialItems {
				r.abortEntry(key, clusterScoped, entry, true)
				return nil, errInformerInitialListCapped
			}
			item := page.Items[i]
			stripInformerHeavyMetadata(&item)
			allItems = append(allItems, item)
		}
		next := page.GetContinue()
		if int64(len(allItems)) >= r.maxInitialItems && next != "" && next != cont {
			r.abortEntry(key, clusterScoped, entry, true)
			return nil, errInformerInitialListCapped
		}
		if next == "" || next == cont {
			break
		}
		cont = next
		pageOpts.Continue = cont
		pageOpts.ResourceVersion = ""
	}

	out := &unstructured.UnstructuredList{
		Object: map[string]any{
			"apiVersion": apiVersion,
			"kind":       kind,
			"metadata": map[string]any{
				"resourceVersion": resourceVer,
			},
		},
		Items: allItems,
	}
	return out, nil
}

func (r *InformerReader) abortEntry(key watchScopeKey, clusterScoped bool, entry *informerEntry, markBypass bool) {
	if entry != nil {
		entry.markAborted()
	}
	r.mu.Lock()
	if markBypass {
		r.bypassed[key] = true
	}
	if clusterScoped {
		if r.clusterPool != nil && r.clusterPool.informers[key.gvr] == entry {
			delete(r.clusterPool.informers, key.gvr)
		}
	} else if elem, ok := r.entries[key.namespace]; ok {
		pool := elem.Value.(*nsInformerPool)
		if pool.informers[key.gvr] == entry {
			delete(pool.informers, key.gvr)
		}
	}
	r.mu.Unlock()
}

func (r *InformerReader) recordWatchChange(key watchScopeKey) {
	r.watchMu.Lock()
	defer r.watchMu.Unlock()
	if r.watchClosed {
		return
	}
	r.versions[key]++
	if !r.debounceArmed[key] && len(r.subs[key]) > 0 {
		r.debounceArmed[key] = true
		r.debounceTimers[key] = time.AfterFunc(r.notifyDebounce, func() {
			r.flushWatchNotify(key)
		})
	}
}

func (r *InformerReader) flushWatchNotify(key watchScopeKey) {
	r.watchMu.Lock()
	defer r.watchMu.Unlock()
	delete(r.debounceArmed, key)
	delete(r.debounceTimers, key)
	if r.watchClosed {
		return
	}
	for sub := range r.subs[key] {
		select {
		case sub.ch <- struct{}{}:
		default:
		}
	}
}

func (r *InformerReader) unsubscribe(key watchScopeKey, sub *watchSubscriber) {
	r.watchMu.Lock()
	defer r.watchMu.Unlock()
	if set := r.subs[key]; set != nil {
		delete(set, sub)
		if len(set) == 0 {
			delete(r.subs, key)
		}
	}
	sub.closeOnce.Do(func() { close(sub.ch) })
}

func stripInformerHeavyMetadata(u *unstructured.Unstructured) {
	if u == nil {
		return
	}
	stripManagedFields(u)
	if meta, ok := u.Object["metadata"].(map[string]any); ok {
		if anns, ok := meta["annotations"].(map[string]any); ok {
			delete(anns, lastAppliedConfigAnnotation)
			if len(anns) == 0 {
				delete(meta, "annotations")
			}
		}
	}
}

func waitForSyncOrAbort(ctx context.Context, hasSynced cache.InformerSynced, abortCh <-chan struct{}, timeout time.Duration) bool {
	if hasSynced() {
		return true
	}
	select {
	case <-abortCh:
		return false
	default:
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	stopWait := make(chan struct{})
	go func() {
		select {
		case <-waitCtx.Done():
		case <-abortCh:
		}
		close(stopWait)
	}()
	return cache.WaitForCacheSync(stopWait, hasSynced)
}
