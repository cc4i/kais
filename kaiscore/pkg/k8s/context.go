package k8s

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// KubeContextOptions configures optional watch-backed caching, custom private-transport
// Dial hooks, supervised port-forwarding, and Hubble Relay TLS/auto-PF behavior.
type KubeContextOptions struct {
	UseInformers       bool
	InformerOptions    InformerOptions
	DialHook           func(ctxName string) (func(context.Context, string, string) (net.Conn, error), io.Closer, error)
	PortForwardManager engine.PortForwardManager
	HubbleConfig       *config.HubbleRemoteConfig
}

// ErrNoLocalContexts is returned when the local kubeconfig defines zero contexts
// (for example inside a pod without ~/.kube/config), letting callers fall back to
// in-cluster configuration explicitly.
var ErrNoLocalContexts = errors.New("no local kubeconfig contexts configured")

type kubeRawConfig = clientcmdapi.Config

type readerBuildFunc func(raw kubeRawConfig, name string) (engine.ClusterReader, error)

// KubeContextManager is the single mutex-guarded owner of the active kube context and
// ClusterReader. It snapshots local kubeconfig once and only ever switches between
// contexts defined there; it never falls back to in-cluster config on switch and never
// exposes server URLs, tokens, or certificates.
type KubeContextManager struct {
	mu        sync.Mutex
	raw       kubeRawConfig
	names     []string
	current   string
	reader    engine.ClusterReader
	build     readerBuildFunc
	opts      KubeContextOptions
	closed    bool
	airgapped bool
	epoch     atomic.Uint64
}

var (
	_ engine.ContextManager       = (*KubeContextManager)(nil)
	_ engine.ContextEpochProvider = (*KubeContextManager)(nil)
)

// NewKubeContextManager snapshots local kubeconfig (explicit path or default loading rules).
// A non-empty initialContext must exist in kubeconfig; an empty one defaults to current-context,
// which may itself be unset (listing still works, Current() then returns a clear error).
func NewKubeContextManager(kubeconfigPath, initialContext string) (*KubeContextManager, error) {
	return NewKubeContextManagerWithOptions(kubeconfigPath, initialContext, KubeContextOptions{})
}

// NewKubeContextManagerWithOptions snapshots local kubeconfig with optional InformerReader mode,
// private-transport DialHook, PortForwardManager, and Hubble Relay TLS/auto-PF configuration.
func NewKubeContextManagerWithOptions(kubeconfigPath, initialContext string, opts KubeContextOptions) (*KubeContextManager, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfigPath != "" {
		rules.ExplicitPath = kubeconfigPath
	}
	cfg, err := rules.Load()
	if err != nil {
		return nil, fmt.Errorf("load local kubeconfig: %w", err)
	}
	if cfg == nil || len(cfg.Contexts) == 0 {
		return nil, ErrNoLocalContexts
	}
	names := make([]string, 0, len(cfg.Contexts))
	for n := range cfg.Contexts {
		names = append(names, n)
	}
	sort.Strings(names)

	current := strings.TrimSpace(initialContext)
	if current != "" {
		if _, ok := cfg.Contexts[current]; !ok {
			return nil, unknownContextError(current, names)
		}
	} else if _, ok := cfg.Contexts[cfg.CurrentContext]; ok {
		current = cfg.CurrentContext
	}
	optsCopy := opts
	if opts.HubbleConfig != nil {
		hc := *opts.HubbleConfig
		optsCopy.HubbleConfig = &hc
	}
	return &KubeContextManager{
		raw:     *cfg,
		names:   names,
		current: current,
		opts:    optsCopy,
		build: func(raw kubeRawConfig, name string) (engine.ClusterReader, error) {
			return buildReaderForContext(raw, name, optsCopy)
		},
	}, nil
}

// CurrentContext returns the active context name ("" when kubeconfig current-context is unset).
func (m *KubeContextManager) CurrentContext() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.current
}

// CurrentReader returns the reader for the active context, building it lazily.
func (m *KubeContextManager) CurrentReader() (engine.ClusterReader, error) {
	_, r, err := m.Current()
	return r, err
}

// Current atomically returns the active context and its reader under one lock.
func (m *KubeContextManager) Current() (string, engine.ClusterReader, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return "", nil, errors.New("kube context manager is closed")
	}
	if m.current == "" {
		return "", nil, fmt.Errorf("no active kube context: kubeconfig current-context is unset (allowed local contexts: %s); run `kais-cli ctx <name>` or pass --context", strings.Join(m.names, ", "))
	}
	if m.reader == nil {
		r, err := m.build(m.raw, m.current)
		if err != nil {
			return "", nil, fmt.Errorf("build reader for context %q: %w", m.current, err)
		}
		propagateAirgap(r, m.airgapped)
		m.reader = r
	}
	return m.current, m.reader, nil
}

// SetAirgapped configures airgap policy on active and future context readers.
func (m *KubeContextManager) SetAirgapped(airgapped bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.airgapped = airgapped
	propagateAirgap(m.reader, airgapped)
}

// ListContexts returns sorted local contexts exposing only name, cluster alias, and active flag.
func (m *KubeContextManager) ListContexts() ([]engine.ContextInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]engine.ContextInfo, 0, len(m.names))
	for _, n := range m.names {
		cluster := ""
		if c := m.raw.Contexts[n]; c != nil {
			cluster = c.Cluster
		}
		out = append(out, engine.ContextInfo{Name: n, Cluster: cluster, Active: n == m.current})
	}
	return out, nil
}

// ContextEpoch returns the monotonically increasing switch counter (increments only when
// SwitchContext transitions to a different context name).
func (m *KubeContextManager) ContextEpoch() uint64 {
	return m.epoch.Load()
}

// SwitchContext validates name against local kubeconfig, builds the new reader first, and only
// then swaps state and closes the previous reader. Failures leave the active context untouched.
func (m *KubeContextManager) SwitchContext(name string) (engine.ClusterReader, error) {
	name = strings.TrimSpace(name)
	m.mu.Lock()
	defer m.mu.Unlock()
	if name == "" {
		return nil, fmt.Errorf("kube context name must not be empty (allowed local contexts: %s)", strings.Join(m.names, ", "))
	}
	if m.closed {
		return nil, errors.New("kube context manager is closed")
	}
	if _, ok := m.raw.Contexts[name]; !ok {
		return nil, unknownContextError(name, m.names)
	}
	if name == m.current && m.reader != nil {
		return m.reader, nil
	}
	next, err := m.build(m.raw, name)
	if err != nil {
		return nil, fmt.Errorf("build reader for context %q: %w", name, err)
	}
	propagateAirgap(next, m.airgapped)
	changed := name != m.current
	prevCtx := m.current
	prev := m.reader
	m.reader = next
	m.current = name
	if changed {
		m.epoch.Add(1)
	}
	if prev != nil {
		prev.Close()
	}
	if changed && m.opts.PortForwardManager != nil && prevCtx != "" {
		m.opts.PortForwardManager.CloseContext(prevCtx)
	}
	return next, nil
}

// Close releases the active reader and closes active port-forwards for the active context. It is idempotent.
func (m *KubeContextManager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	if m.reader != nil {
		m.reader.Close()
		m.reader = nil
	}
	if m.opts.PortForwardManager != nil && m.current != "" {
		m.opts.PortForwardManager.CloseContext(m.current)
	}
}

func buildReaderForContext(raw kubeRawConfig, name string, opts KubeContextOptions) (engine.ClusterReader, error) {
	cc := clientcmd.NewNonInteractiveClientConfig(raw, name, &clientcmd.ConfigOverrides{}, nil)
	restCfg, err := cc.ClientConfig()
	if err != nil {
		return nil, err
	}
	dr, err := newDirectReaderFromRESTConfigWithOptions(restCfg, name, readerBuildOptions{
		DialHook:           opts.DialHook,
		PortForwardManager: opts.PortForwardManager,
		HubbleConfig:       opts.HubbleConfig,
	})
	if err != nil {
		return nil, err
	}
	if opts.UseInformers {
		return NewInformerReaderFromDirect(dr, opts.InformerOptions), nil
	}
	return dr, nil
}

func unknownContextError(name string, allowed []string) error {
	return fmt.Errorf("kube context %q is not configured in local kubeconfig (allowed local contexts: %s)", name, strings.Join(allowed, ", "))
}

func propagateAirgap(r engine.ClusterReader, airgapped bool) {
	if ac, ok := r.(engine.AirgapConfigurable); ok {
		ac.SetAirgapped(airgapped)
	}
}

// StaticContext describes one fixture context for StaticContextManager.
type StaticContext struct {
	Name    string
	Cluster string
	Reader  engine.ClusterReader
}

// StaticContextManager is an in-memory engine.ContextManager over pre-built readers for
// hermetic offline tests. Readers stay open across switches and are closed once on Close.
type StaticContextManager struct {
	mu        sync.Mutex
	entries   map[string]StaticContext
	names     []string
	current   string
	closed    bool
	airgapped bool
	closeAll  sync.Once
	epoch     atomic.Uint64
}

var (
	_ engine.ContextManager       = (*StaticContextManager)(nil)
	_ engine.ContextEpochProvider = (*StaticContextManager)(nil)
)

// NewStaticContextManager builds a StaticContextManager with current as the active context.
func NewStaticContextManager(current string, entries ...StaticContext) *StaticContextManager {
	m := &StaticContextManager{entries: make(map[string]StaticContext, len(entries)), current: current}
	for _, e := range entries {
		m.entries[e.Name] = e
		m.names = append(m.names, e.Name)
	}
	sort.Strings(m.names)
	return m
}

// CurrentContext returns the active fixture context name.
func (m *StaticContextManager) CurrentContext() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.current
}

// CurrentReader returns the active fixture reader.
func (m *StaticContextManager) CurrentReader() (engine.ClusterReader, error) {
	_, r, err := m.Current()
	return r, err
}

// Current atomically returns the active fixture context and reader.
func (m *StaticContextManager) Current() (string, engine.ClusterReader, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return "", nil, errors.New("context manager is closed")
	}
	e, ok := m.entries[m.current]
	if !ok || e.Reader == nil {
		return "", nil, fmt.Errorf("no active kube context (allowed local contexts: %s)", strings.Join(m.names, ", "))
	}
	propagateAirgap(e.Reader, m.airgapped)
	return m.current, e.Reader, nil
}

// SetAirgapped configures airgap policy on all fixture readers.
func (m *StaticContextManager) SetAirgapped(airgapped bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.airgapped = airgapped
	for _, n := range m.names {
		propagateAirgap(m.entries[n].Reader, airgapped)
	}
}

// ListContexts returns the sorted fixture contexts.
func (m *StaticContextManager) ListContexts() ([]engine.ContextInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]engine.ContextInfo, 0, len(m.names))
	for _, n := range m.names {
		out = append(out, engine.ContextInfo{Name: n, Cluster: m.entries[n].Cluster, Active: n == m.current})
	}
	return out, nil
}

// ContextEpoch returns the monotonically increasing switch counter.
func (m *StaticContextManager) ContextEpoch() uint64 {
	return m.epoch.Load()
}

// SwitchContext switches among fixture contexts with the same allowlist semantics as KubeContextManager.
func (m *StaticContextManager) SwitchContext(name string) (engine.ClusterReader, error) {
	name = strings.TrimSpace(name)
	m.mu.Lock()
	defer m.mu.Unlock()
	if name == "" {
		return nil, fmt.Errorf("kube context name must not be empty (allowed local contexts: %s)", strings.Join(m.names, ", "))
	}
	if m.closed {
		return nil, errors.New("context manager is closed")
	}
	e, ok := m.entries[name]
	if !ok {
		return nil, unknownContextError(name, m.names)
	}
	if name != m.current {
		m.epoch.Add(1)
	}
	m.current = name
	propagateAirgap(e.Reader, m.airgapped)
	return e.Reader, nil
}

// Close closes every distinct fixture reader exactly once.
func (m *StaticContextManager) Close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.closeAll.Do(func() {
		seen := map[engine.ClusterReader]bool{}
		for _, n := range m.names {
			r := m.entries[n].Reader
			if r == nil || seen[r] {
				continue
			}
			seen[r] = true
			r.Close()
		}
	})
}
