package k8s

import (
	"sync"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// MetricsRing stores a bounded, context-scoped ring buffer of MetricsSnapshot samples.
// Switching ClusterContext resets buffered samples automatically.
type MetricsRing struct {
	mu      sync.RWMutex
	maxSize int
	ctxName string
	samples []engine.MetricsSnapshot
}

// NewMetricsRing constructs a MetricsRing holding up to maxSize snapshots (default 60).
func NewMetricsRing(maxSize int) *MetricsRing {
	if maxSize <= 0 {
		maxSize = 60
	}
	return &MetricsRing{
		maxSize: maxSize,
		samples: make([]engine.MetricsSnapshot, 0, maxSize),
	}
}

// Push appends snap, resetting the ring whenever snap.Context changes.
func (r *MetricsRing) Push(snap engine.MetricsSnapshot) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.ctxName != "" && snap.Context != "" && snap.Context != r.ctxName {
		r.samples = r.samples[:0]
	}
	if snap.Context != "" {
		r.ctxName = snap.Context
	}
	if len(r.samples) >= r.maxSize {
		copy(r.samples, r.samples[1:])
		r.samples[len(r.samples)-1] = snap
		return
	}
	r.samples = append(r.samples, snap)
}

// Len returns the number of buffered snapshots.
func (r *MetricsRing) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.samples)
}

// Latest returns the most recently pushed snapshot.
func (r *MetricsRing) Latest() (engine.MetricsSnapshot, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.samples) == 0 {
		return engine.MetricsSnapshot{}, false
	}
	return r.samples[len(r.samples)-1], true
}

// All returns a shallow copy of buffered snapshots in chronological order.
func (r *MetricsRing) All() []engine.MetricsSnapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]engine.MetricsSnapshot, len(r.samples))
	copy(out, r.samples)
	return out
}
