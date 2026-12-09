package remote

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

type pooledTransport struct {
	dialFn   DialFunc
	closer   io.Closer
	tunneled bool
}

// Manager owns per-context private transport dialers, resolves Kubernetes *rest.Config
// internally via clientcmd/InClusterConfig (keeping k8s.io/* out of cmd/ and internal/tui),
// and exposes pure-Go DialHook, RemoteExecutor, and PortForwardManager interfaces.
type Manager struct {
	kubeconfigPath string
	configResolver func(ctxName string) (*rest.Config, error)
	cfg            config.RemoteConfig
	airgapped      bool
	policyGate     *policy.Gate
	scrubber       *redact.Scrubber

	debugReadyTimeout time.Duration
	debugPollInterval time.Duration

	mu         sync.Mutex
	transports map[string]*pooledTransport
	pf         *PortForwardSupervisor
}

var (
	_ engine.RemoteExecutor     = (*Manager)(nil)
	_ engine.PortForwardManager = (*Manager)(nil)
)

// NewManager constructs a context-aware Manager resolving kubeconfig/in-cluster REST configs internally.
func NewManager(kubeconfigPath string, cfg config.RemoteConfig, airgapped bool, policyGate *policy.Gate, scrubber *redact.Scrubber) *Manager {
	m := newBaseManager(kubeconfigPath, nil, cfg, airgapped, policyGate, scrubber)
	m.configResolver = m.resolveRESTConfigFromKubeconfig
	return m
}

// NewManagerWithResolver constructs a Manager using a custom *rest.Config resolver (useful for tests).
func NewManagerWithResolver(resolver func(ctxName string) (*rest.Config, error), cfg config.RemoteConfig, airgapped bool, policyGate *policy.Gate, scrubber *redact.Scrubber) *Manager {
	return newBaseManager("", resolver, cfg, airgapped, policyGate, scrubber)
}

func newBaseManager(kubeconfigPath string, resolver func(ctxName string) (*rest.Config, error), cfg config.RemoteConfig, airgapped bool, policyGate *policy.Gate, scrubber *redact.Scrubber) *Manager {
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	m := &Manager{
		kubeconfigPath: strings.TrimSpace(kubeconfigPath),
		configResolver: resolver,
		cfg:            cfg,
		airgapped:      airgapped,
		policyGate:     policyGate,
		scrubber:       scrubber,
		transports:     make(map[string]*pooledTransport),
	}
	m.pf = NewPortForwardSupervisor(PortForwardSupervisorOptions{
		ConfigResolver: m.restConfigForContext,
		Scrubber:       scrubber,
	})
	return m
}

// DialHook returns the per-context dial hook function compatible with KubeContextOptions.DialHook.
func (m *Manager) DialHook() func(ctxName string) (func(context.Context, string, string) (net.Conn, error), io.Closer, error) {
	return m.DialForContext
}

// DialForContext returns the guarded (or tunneled) DialContext function and lifecycle closer for ctxName.
func (m *Manager) DialForContext(ctxName string) (func(context.Context, string, string) (net.Conn, error), io.Closer, error) {
	pt, err := m.getOrCreateTransport(strings.TrimSpace(ctxName))
	if err != nil {
		return nil, nil, err
	}
	closer := &contextTransportCloser{
		mgr:     m,
		ctxName: strings.TrimSpace(ctxName),
		entry:   pt,
	}
	return pt.dialFn, closer, nil
}

// RemoteExecutor returns the engine.RemoteExecutor implementation backed by this Manager.
func (m *Manager) RemoteExecutor() engine.RemoteExecutor {
	return m
}

// PortForwardManager returns the engine.PortForwardManager implementation backed by this Manager.
func (m *Manager) PortForwardManager() engine.PortForwardManager {
	return m.pf
}

// Exec runs an in-process Kubernetes exec or attach session, enforcing PolicyGate and
// writing a scrubbed metadata-only audit entry (zero TTY bytes) when PolicyGate is attached.
func (m *Manager) Exec(ctx context.Context, req engine.ExecRequest, streams engine.TTYStreams) error {
	action := "exec"
	if req.AttachOnly {
		action = "attach"
	}
	target := engine.ResourceRef{
		Version:   "v1",
		Resource:  "pods",
		Namespace: req.Namespace,
		Name:      req.Pod,
	}
	if m.policyGate != nil {
		if err := m.policyGate.CheckMutation(req.ContextName, action); err != nil {
			_, _ = m.policyGate.RecordSessionAudit(req.ContextName, action, "denied", target, err.Error())
			return err
		}
	}
	if err := validateExecRequest(req); err != nil {
		return err
	}
	restCfg, err := m.restConfigForStreaming(ctx, req.ContextName)
	if err != nil {
		return err
	}
	if m.policyGate != nil {
		detail := formatExecAuditDetail(req)
		if _, aErr := m.policyGate.RecordSessionAudit(req.ContextName, action, "session-started", target, detail); aErr != nil {
			return scrubRemoteErr(m.scrubber, aErr)
		}
	}
	return ExecWithRESTConfig(ctx, restCfg, req, streams, m.scrubber)
}

// Debug injects a non-privileged v1.EphemeralContainer and attaches interactively, enforcing
// PolicyGate and recording a scrubbed metadata-only audit entry when PolicyGate is attached.
func (m *Manager) Debug(ctx context.Context, req engine.DebugRequest, streams engine.TTYStreams) (string, error) {
	target := engine.ResourceRef{
		Version:   "v1",
		Resource:  "pods",
		Namespace: req.Namespace,
		Name:      req.Pod,
	}
	if m.policyGate != nil {
		if err := m.policyGate.CheckMutation(req.ContextName, "debug"); err != nil {
			_, _ = m.policyGate.RecordSessionAudit(req.ContextName, "debug", "denied", target, err.Error())
			return "", err
		}
	}
	if _, _, err := validateDebugRequest(req, m.cfg.DefaultDebugImage); err != nil {
		return "", err
	}
	restCfg, err := m.restConfigForStreaming(ctx, req.ContextName)
	if err != nil {
		return "", err
	}
	if m.policyGate != nil {
		detail := fmt.Sprintf("image=%s profile=%s target=%s", req.Image, req.Profile, req.TargetContainer)
		if _, aErr := m.policyGate.RecordSessionAudit(req.ContextName, "debug", "session-started", target, detail); aErr != nil {
			return "", scrubRemoteErr(m.scrubber, aErr)
		}
	}
	return DebugWithRESTConfig(ctx, restCfg, req, streams, DebugOptions{
		DefaultImage: m.cfg.DefaultDebugImage,
		ReadyTimeout: m.debugReadyTimeout,
		PollInterval: m.debugPollInterval,
		Scrubber:     m.scrubber,
	})
}

// Start opens a supervised loopback-only port-forward via the Manager's PortForwardSupervisor.
func (m *Manager) Start(ctx context.Context, req engine.PortForwardRequest) (engine.PortForwardInfo, error) {
	return m.pf.Start(ctx, req)
}

// Stop terminates one supervised port-forward by ID.
func (m *Manager) Stop(id string) error {
	return m.pf.Stop(id)
}

// List returns active or reconnecting port-forwards for contextName (or all contexts if empty).
func (m *Manager) List(contextName string) []engine.PortForwardInfo {
	return m.pf.List(contextName)
}

// CloseContext tears down the pooled transport and all active port-forwards for ctxName.
func (m *Manager) CloseContext(ctxName string) {
	name := strings.TrimSpace(ctxName)
	m.pf.CloseContext(name)

	m.mu.Lock()
	pt, ok := m.transports[name]
	if ok {
		delete(m.transports, name)
	}
	m.mu.Unlock()

	if ok && pt != nil && pt.closer != nil {
		_ = pt.closer.Close()
	}
}

// CloseAll tears down all active port-forwards and all pooled transports across every context.
func (m *Manager) CloseAll() {
	m.pf.CloseAll()

	m.mu.Lock()
	items := make([]*pooledTransport, 0, len(m.transports))
	for k, pt := range m.transports {
		items = append(items, pt)
		delete(m.transports, k)
	}
	m.mu.Unlock()

	for _, pt := range items {
		if pt != nil && pt.closer != nil {
			_ = pt.closer.Close()
		}
	}
}

func (m *Manager) getOrCreateTransport(ctxName string) (*pooledTransport, error) {
	m.mu.Lock()
	if existing, ok := m.transports[ctxName]; ok {
		m.mu.Unlock()
		return existing, nil
	}
	m.mu.Unlock()

	rc := m.cfg.Contexts[ctxName]
	dialFn, closer, err := BuildTransportDialer(ctxName, rc, m.airgapped, m.scrubber)
	if err != nil {
		return nil, err
	}
	tunneled := strings.TrimSpace(rc.Transport) != "" && strings.TrimSpace(rc.Transport) != config.RemoteTransportDirect
	pt := &pooledTransport{dialFn: dialFn, closer: closer, tunneled: tunneled}

	m.mu.Lock()
	if existing, ok := m.transports[ctxName]; ok {
		m.mu.Unlock()
		if closer != nil {
			_ = closer.Close()
		}
		return existing, nil
	}
	m.transports[ctxName] = pt
	m.mu.Unlock()
	return pt, nil
}

func (m *Manager) restConfigForContext(ctxName string) (*rest.Config, error) {
	name := strings.TrimSpace(ctxName)
	raw, err := m.configResolver(name)
	if err != nil {
		return nil, err
	}
	cfg := rest.CopyConfig(raw)
	cfg.WarningHandler = rest.NoWarnings{}
	cfg.WarningHandlerWithContext = rest.NoWarnings{}
	pt, err := m.getOrCreateTransport(name)
	if err != nil {
		return nil, err
	}
	if pt.tunneled {
		cfg.Dial = pt.dialFn
	} else {
		// Validate direct cluster endpoint against SSRF/IMDS & airgap rules while keeping
		// cfg.Dial nil when non-tunneled so WebSocket-primary fallback operates cleanly.
		if err := m.validateDirectHost(context.Background(), name, cfg.Host); err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

func (m *Manager) restConfigForStreaming(ctx context.Context, ctxName string) (*rest.Config, error) {
	name := strings.TrimSpace(ctxName)
	raw, err := m.configResolver(name)
	if err != nil {
		return nil, err
	}
	cfg := rest.CopyConfig(raw)
	cfg.WarningHandler = rest.NoWarnings{}
	cfg.WarningHandlerWithContext = rest.NoWarnings{}
	pt, err := m.getOrCreateTransport(name)
	if err != nil {
		return nil, err
	}
	if pt.tunneled {
		cfg.Dial = pt.dialFn
	} else if err := m.validateDirectHost(ctx, name, cfg.Host); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (m *Manager) validateDirectHost(ctx context.Context, ctxName, rawHost string) error {
	base := normalizeBaseHost(rawHost)
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" {
		return fmt.Errorf("invalid kubernetes API host %q", scrubText(m.scrubber, rawHost))
	}
	port := u.Port()
	if port == "" {
		if strings.EqualFold(u.Scheme, "http") {
			port = "80"
		} else {
			port = "443"
		}
	}
	gd := NewGuardedDialer(GuardedDialerOptions{
		Airgapped:   m.airgapped,
		ContextName: ctxName,
		Scrubber:    m.scrubber,
	})
	_, _, err = gd.ValidateTarget(ctx, net.JoinHostPort(u.Hostname(), port))
	return err
}

func (m *Manager) resolveRESTConfigFromKubeconfig(ctxName string) (*rest.Config, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if m.kubeconfigPath != "" {
		rules.ExplicitPath = m.kubeconfigPath
	}
	overrides := &clientcmd.ConfigOverrides{}
	if ctxName != "" {
		overrides.CurrentContext = ctxName
	}
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, overrides)
	restCfg, err := cc.ClientConfig()
	if err == nil {
		return restCfg, nil
	}
	if m.kubeconfigPath == "" && (ctxName == "" || ctxName == "in-cluster") {
		if inCluster, inErr := rest.InClusterConfig(); inErr == nil {
			return inCluster, nil
		}
	}
	return nil, fmt.Errorf("resolve kubeconfig for context %q: %w", ctxName, err)
}

func formatExecAuditDetail(req engine.ExecRequest) string {
	parts := make([]string, 0, 3)
	if c := strings.TrimSpace(req.Container); c != "" {
		parts = append(parts, "container="+c)
	}
	if req.TTY {
		parts = append(parts, "tty=true")
	}
	if !req.AttachOnly && len(req.Command) > 0 {
		parts = append(parts, "cmd="+strings.Join(req.Command, " "))
	}
	return strings.Join(parts, " ")
}

type contextTransportCloser struct {
	mgr     *Manager
	ctxName string
	entry   *pooledTransport
	once    sync.Once
}

func (c *contextTransportCloser) Close() error {
	var err error
	c.once.Do(func() {
		c.mgr.pf.CloseContext(c.ctxName)
		c.mgr.mu.Lock()
		if cur, ok := c.mgr.transports[c.ctxName]; ok && cur == c.entry {
			delete(c.mgr.transports, c.ctxName)
			c.mgr.mu.Unlock()
			if c.entry != nil && c.entry.closer != nil {
				err = c.entry.closer.Close()
			}
			return
		}
		c.mgr.mu.Unlock()
	})
	return err
}
