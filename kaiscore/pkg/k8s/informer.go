package k8s

import (
	"container/list"
	"context"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/cache"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// InformerOptions tunes bounded LRU informer behavior for live TUI/dashboard consumers.
type InformerOptions struct {
	MaxNamespaces int
	ResyncPeriod  time.Duration
	SyncTimeout   time.Duration
}

type nsInformerPool struct {
	namespace string
	stopCh    chan struct{}
	informers map[engine.GVR]cache.SharedIndexInformer
	closed    bool
}

func (p *nsInformerPool) close() {
	if !p.closed {
		p.closed = true
		close(p.stopCh)
	}
}

// InformerReader implements engine.ClusterReader with an LRU-bounded namespace
// SharedIndexInformer pool built directly over dynamic.Interface + tools/cache
// (avoiding dynamicinformer's 15 MB kubernetes/scheme init bloat), pre-cache
// managedFields stripping, and 500ms HasSynced wait with DirectReader fallback.
type InformerReader struct {
	*DirectReader

	maxNamespaces int
	resyncPeriod  time.Duration
	syncTimeout   time.Duration

	mu           sync.Mutex
	lru          *list.List
	entries      map[string]*list.Element
	evictedCount int
}

var (
	_ engine.NodeStatsProvider          = (*InformerReader)(nil)
	_ engine.DiscoveredResourceProvider = (*InformerReader)(nil)
)

// NewInformerReader creates an LRU-bounded InformerReader backed by dynamic client & ClusterHelper.
func NewInformerReader(helper ClusterHelper, dyn dynamic.Interface, contextName string, opts InformerOptions) *InformerReader {
	if opts.MaxNamespaces <= 0 {
		opts.MaxNamespaces = 8
	}
	if opts.ResyncPeriod <= 0 {
		opts.ResyncPeriod = 5 * time.Minute
	}
	if opts.SyncTimeout <= 0 {
		opts.SyncTimeout = 500 * time.Millisecond
	}
	return &InformerReader{
		DirectReader:  NewDirectReader(helper, dyn, contextName),
		maxNamespaces: opts.MaxNamespaces,
		resyncPeriod:  opts.ResyncPeriod,
		syncTimeout:   opts.SyncTimeout,
		lru:           list.New(),
		entries:       make(map[string]*list.Element),
	}
}

// List serves cached objects from the LRU informer pool (falling back to DirectReader
// when FieldSelector is set or HasSynced times out).
func (r *InformerReader) List(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	if opts.FieldSelector != "" || r.dyn == nil {
		return r.DirectReader.List(ctx, gvr, opts)
	}

	inf := r.ensureInformer(opts.Namespace, gvr)
	if !waitForSync(ctx, inf.HasSynced, r.syncTimeout) {
		return r.DirectReader.List(ctx, gvr, opts)
	}

	sel := labels.Everything()
	if opts.LabelSelector != "" {
		parsed, err := labels.Parse(opts.LabelSelector)
		if err != nil {
			return nil, err
		}
		sel = parsed
	}

	items := inf.GetStore().List()
	docs := make([]engine.ResourceDoc, 0, len(items))
	for _, item := range items {
		u, ok := item.(*unstructured.Unstructured)
		if !ok {
			continue
		}
		if !sel.Matches(labels.Set(u.GetLabels())) {
			continue
		}
		docs = append(docs, unstructuredToDoc(gvr, u))
	}
	return docs, nil
}

// ActiveNamespaces returns the namespaces currently tracked in the LRU informer pool.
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

// Close shuts down every active informer stop channel cleanly and releases the
// embedded DirectReader's idle HTTP connections.
func (r *InformerReader) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for e := r.lru.Front(); e != nil; e = e.Next() {
		e.Value.(*nsInformerPool).close()
	}
	r.lru.Init()
	r.entries = make(map[string]*list.Element)
	if r.DirectReader != nil {
		r.DirectReader.Close()
	}
}

func (r *InformerReader) ensureInformer(ns string, gvr engine.GVR) cache.SharedIndexInformer {
	r.mu.Lock()
	defer r.mu.Unlock()

	var pool *nsInformerPool
	if elem, ok := r.entries[ns]; ok {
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
		pool = &nsInformerPool{
			namespace: ns,
			stopCh:    make(chan struct{}),
			informers: make(map[engine.GVR]cache.SharedIndexInformer),
		}
		elem := r.lru.PushFront(pool)
		r.entries[ns] = elem
	}

	if inf, exists := pool.informers[gvr]; exists {
		return inf
	}

	ri := r.resourceClient(gvr, ns)
	lw := &cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, options metav1.ListOptions) (runtime.Object, error) {
			return ri.List(ctx, options)
		},
		WatchFuncWithContext: func(ctx context.Context, options metav1.ListOptions) (watch.Interface, error) {
			return ri.Watch(ctx, options)
		},
	}
	inf := cache.NewSharedIndexInformer(lw, &unstructured.Unstructured{}, r.resyncPeriod, cache.Indexers{
		cache.NamespaceIndex: cache.MetaNamespaceIndexFunc,
	})
	_ = inf.SetTransform(func(obj any) (any, error) {
		if u, ok := obj.(*unstructured.Unstructured); ok {
			cp := u.DeepCopy()
			stripManagedFields(cp)
			return cp, nil
		}
		return obj, nil
	})
	pool.informers[gvr] = inf
	go inf.Run(pool.stopCh)
	return inf
}

func waitForSync(ctx context.Context, hasSynced cache.InformerSynced, timeout time.Duration) bool {
	if hasSynced() {
		return true
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return cache.WaitForCacheSync(waitCtx.Done(), hasSynced)
}
