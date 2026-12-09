package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
	"k8s.io/streaming/pkg/httpstream"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

const (
	defaultPFStartTimeout = 15 * time.Second
	defaultPFMinBackoff   = 500 * time.Millisecond
	defaultPFMaxBackoff   = 10 * time.Second
)

// PortForwardSupervisorOptions configures supervised auto-reconnecting loopback port-forwards.
type PortForwardSupervisorOptions struct {
	ConfigResolver func(ctxName string) (*rest.Config, error)
	Scrubber       *redact.Scrubber
	StartTimeout   time.Duration
	MinBackoff     time.Duration
	MaxBackoff     time.Duration
}

type managedTunnel struct {
	mu           sync.RWMutex
	info         engine.PortForwardInfo
	req          engine.PortForwardRequest
	bindAddr     string
	localPort    int
	targetKind   string
	stopCh       chan struct{}
	stopOnce     sync.Once
	doneCh       chan struct{}
	initialReady bool
}

func (t *managedTunnel) stop() {
	t.stopOnce.Do(func() {
		close(t.stopCh)
	})
}

func (t *managedTunnel) snapshot() engine.PortForwardInfo {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.info
}

// PortForwardSupervisor implements engine.PortForwardManager with strict loopback-only
// listeners, SPDYOverWebsocket + SPDY fallback, and Service EndpointSlices re-resolution
// on pod eviction with exponential backoff (500ms..10s).
type PortForwardSupervisor struct {
	resolveConfig func(ctxName string) (*rest.Config, error)
	scrubber      *redact.Scrubber
	startTimeout  time.Duration
	minBackoff    time.Duration
	maxBackoff    time.Duration

	seq     atomic.Uint64
	mu      sync.Mutex
	entries map[string]*managedTunnel
}

var _ engine.PortForwardManager = (*PortForwardSupervisor)(nil)

// NewPortForwardSupervisor constructs a PortForwardSupervisor with safe defaults.
func NewPortForwardSupervisor(opts PortForwardSupervisorOptions) *PortForwardSupervisor {
	scrubber := opts.Scrubber
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	startTimeout := opts.StartTimeout
	if startTimeout <= 0 {
		startTimeout = defaultPFStartTimeout
	}
	minBackoff := opts.MinBackoff
	if minBackoff <= 0 {
		minBackoff = defaultPFMinBackoff
	}
	maxBackoff := opts.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = defaultPFMaxBackoff
	}
	if maxBackoff < minBackoff {
		maxBackoff = minBackoff
	}
	return &PortForwardSupervisor{
		resolveConfig: opts.ConfigResolver,
		scrubber:      scrubber,
		startTimeout:  startTimeout,
		minBackoff:    minBackoff,
		maxBackoff:    maxBackoff,
		entries:       make(map[string]*managedTunnel),
	}
}

// Start validates req (enforcing strict loopback bind addresses), establishes the initial
// port-forward synchronously so bind conflicts fail immediately, and launches the
// auto-reconnecting supervisor loop.
func (s *PortForwardSupervisor) Start(ctx context.Context, req engine.PortForwardRequest) (engine.PortForwardInfo, error) {
	bindAddr, targetKind, err := validatePortForwardRequest(req)
	if err != nil {
		return engine.PortForwardInfo{}, err
	}
	if s.resolveConfig == nil {
		return engine.PortForwardInfo{}, errors.New("port-forward config resolver is not configured")
	}

	restCfg, err := s.resolveConfig(req.ContextName)
	if err != nil {
		return engine.PortForwardInfo{}, scrubRemoteErr(s.scrubber, err)
	}

	resolvedPod, remotePort, err := s.resolveTarget(ctx, restCfg, targetKind, req.Namespace, req.TargetName, req.RemotePort, "")
	if err != nil {
		return engine.PortForwardInfo{}, scrubRemoteErr(s.scrubber, err)
	}

	// Start the initial port-forward synchronously so port-already-in-use or upgrade errors
	// fail fast without launching a background reconnect loop.
	attemptStop := make(chan struct{})
	attemptErrCh := make(chan error, 1)
	actualLocalPort, err := s.startSingleAttempt(ctx, restCfg, bindAddr, req.LocalPort, req.Namespace, resolvedPod, remotePort, attemptStop, attemptErrCh)
	if err != nil {
		close(attemptStop)
		return engine.PortForwardInfo{}, scrubRemoteErr(s.scrubber, err)
	}

	id := fmt.Sprintf("pf-%d", s.seq.Add(1))
	targetLabel := fmt.Sprintf("%s/%s", targetKind, req.TargetName)
	now := time.Now().UTC()
	localAddr := net.JoinHostPort(bindAddr, strconv.Itoa(actualLocalPort))

	tunnel := &managedTunnel{
		info: engine.PortForwardInfo{
			ID:          id,
			Context:     req.ContextName,
			Namespace:   req.Namespace,
			Target:      targetLabel,
			ResolvedPod: resolvedPod,
			LocalAddr:   localAddr,
			RemotePort:  req.RemotePort,
			Status:      "Active",
			Reconnects:  0,
			StartedAt:   now,
			Internal:    req.Internal,
		},
		req:          req,
		bindAddr:     bindAddr,
		localPort:    actualLocalPort,
		targetKind:   targetKind,
		stopCh:       make(chan struct{}),
		doneCh:       make(chan struct{}),
		initialReady: true,
	}

	s.mu.Lock()
	s.entries[id] = tunnel
	s.mu.Unlock()

	go s.supervise(tunnel, attemptStop, attemptErrCh)

	return tunnel.snapshot(), nil
}

// Stop terminates one supervised port-forward tunnel cleanly.
func (s *PortForwardSupervisor) Stop(id string) error {
	s.mu.Lock()
	t, ok := s.entries[id]
	if ok {
		delete(s.entries, id)
	}
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("port-forward %q not found", id)
	}
	t.stop()
	<-t.doneCh
	return nil
}

// List returns a sorted snapshot of active or reconnecting tunnels (filtered by contextName when non-empty).
func (s *PortForwardSupervisor) List(contextName string) []engine.PortForwardInfo {
	wantCtx := strings.TrimSpace(contextName)
	s.mu.Lock()
	out := make([]engine.PortForwardInfo, 0, len(s.entries))
	for _, t := range s.entries {
		snap := t.snapshot()
		if wantCtx != "" && snap.Context != wantCtx {
			continue
		}
		out = append(out, snap)
	}
	s.mu.Unlock()

	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].StartedAt.Before(out[j].StartedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// CloseContext terminates all tunnels belonging to contextName.
func (s *PortForwardSupervisor) CloseContext(contextName string) {
	wantCtx := strings.TrimSpace(contextName)
	s.mu.Lock()
	var victims []*managedTunnel
	for id, t := range s.entries {
		if wantCtx == "" || t.req.ContextName == wantCtx {
			victims = append(victims, t)
			delete(s.entries, id)
		}
	}
	s.mu.Unlock()

	for _, t := range victims {
		t.stop()
	}
	for _, t := range victims {
		<-t.doneCh
	}
}

// CloseAll terminates every active port-forward tunnel across all contexts.
func (s *PortForwardSupervisor) CloseAll() {
	s.mu.Lock()
	victims := make([]*managedTunnel, 0, len(s.entries))
	for id, t := range s.entries {
		victims = append(victims, t)
		delete(s.entries, id)
	}
	s.mu.Unlock()

	for _, t := range victims {
		t.stop()
	}
	for _, t := range victims {
		<-t.doneCh
	}
}

func (s *PortForwardSupervisor) supervise(tunnel *managedTunnel, attemptStop chan struct{}, attemptErrCh chan error) {
	defer close(tunnel.doneCh)

	curStop := attemptStop
	curErrCh := attemptErrCh

	closeCurrent := func() {
		if curStop != nil {
			select {
			case <-curStop:
			default:
				close(curStop)
			}
		}
		if curErrCh != nil {
			<-curErrCh
		}
		curStop = nil
		curErrCh = nil
	}

	backoff := s.minBackoff
	for {
		var disconnectErr error
		select {
		case <-tunnel.stopCh:
			closeCurrent()
			tunnel.mu.Lock()
			tunnel.info.Status = "Stopped"
			tunnel.mu.Unlock()
			return
		case err := <-curErrCh:
			disconnectErr = err
			curStop = nil
			curErrCh = nil
		}

		// Transition to Reconnecting and re-establish on the exact same local port.
		tunnel.mu.Lock()
		prevPod := tunnel.info.ResolvedPod
		tunnel.info.Status = "Reconnecting"
		if disconnectErr != nil {
			tunnel.info.LastError = scrubText(s.scrubber, disconnectErr.Error())
		} else {
			tunnel.info.LastError = "stream closed; reconnecting"
		}
		tunnel.mu.Unlock()

		for {
			timer := time.NewTimer(backoff)
			select {
			case <-tunnel.stopCh:
				timer.Stop()
				tunnel.mu.Lock()
				tunnel.info.Status = "Stopped"
				tunnel.mu.Unlock()
				return
			case <-timer.C:
			}

			reconnectCtx, cancel := context.WithTimeout(context.Background(), s.startTimeout)
			go func() {
				select {
				case <-tunnel.stopCh:
					cancel()
				case <-reconnectCtx.Done():
				}
			}()

			restCfg, cfgErr := s.resolveConfig(tunnel.req.ContextName)
			if cfgErr != nil {
				cancel()
				s.recordReconnectError(tunnel, cfgErr)
				backoff = nextBackoff(backoff, s.maxBackoff)
				continue
			}

			podName, remotePort, resErr := s.resolveTarget(reconnectCtx, restCfg, tunnel.targetKind, tunnel.req.Namespace, tunnel.req.TargetName, tunnel.req.RemotePort, prevPod)
			if resErr != nil {
				cancel()
				s.recordReconnectError(tunnel, resErr)
				backoff = nextBackoff(backoff, s.maxBackoff)
				continue
			}

			nextStop := make(chan struct{})
			nextErrCh := make(chan error, 1)
			_, startErr := s.startSingleAttempt(reconnectCtx, restCfg, tunnel.bindAddr, tunnel.localPort, tunnel.req.Namespace, podName, remotePort, nextStop, nextErrCh)
			cancel()
			if startErr != nil {
				close(nextStop)
				s.recordReconnectError(tunnel, startErr)
				backoff = nextBackoff(backoff, s.maxBackoff)
				continue
			}

			curStop = nextStop
			curErrCh = nextErrCh
			backoff = s.minBackoff

			tunnel.mu.Lock()
			tunnel.info.ResolvedPod = podName
			tunnel.info.Status = "Active"
			tunnel.info.Reconnects++
			tunnel.info.LastError = ""
			tunnel.mu.Unlock()
			break
		}
	}
}

func (s *PortForwardSupervisor) recordReconnectError(tunnel *managedTunnel, err error) {
	tunnel.mu.Lock()
	tunnel.info.Status = "Reconnecting"
	tunnel.info.LastError = scrubText(s.scrubber, err.Error())
	tunnel.mu.Unlock()
}

func (s *PortForwardSupervisor) startSingleAttempt(
	ctx context.Context,
	restCfg *rest.Config,
	bindAddr string,
	localPort int,
	ns, pod string,
	remotePort int,
	stopCh <-chan struct{},
	errCh chan error,
) (int, error) {
	dialer, err := buildPortForwardDialer(restCfg, ns, pod)
	if err != nil {
		return 0, err
	}

	readyCh := make(chan struct{})
	errBuf := &cappedBuffer{max: 4096}
	portSpec := fmt.Sprintf("%d:%d", localPort, remotePort)
	pf, err := portforward.NewOnAddressesForStreaming(dialer, []string{bindAddr}, []string{portSpec}, stopCh, readyCh, io.Discard, errBuf)
	if err != nil {
		return 0, err
	}

	go func() {
		errCh <- pf.ForwardPorts()
	}()

	startCtx, cancel := withDefaultTimeout(ctx, s.startTimeout)
	defer cancel()

	select {
	case <-readyCh:
		ports, pErr := pf.GetPorts()
		if pErr != nil || len(ports) == 0 {
			return 0, fmt.Errorf("read bound local port: %w", pErr)
		}
		return int(ports[0].Local), nil
	case fErr := <-errCh:
		detail := strings.TrimSpace(errBuf.String())
		if fErr == nil && detail != "" {
			return 0, errors.New(detail)
		}
		if fErr == nil {
			return 0, errors.New("port-forward exited before becoming ready")
		}
		return 0, fErr
	case <-startCtx.Done():
		return 0, fmt.Errorf("port-forward start timed out: %w", startCtx.Err())
	}
}

func buildPortForwardDialer(restCfg *rest.Config, ns, pod string) (httpstream.Dialer, error) {
	base := normalizeBaseHost(restCfg.Host)
	if base == "" {
		return nil, errors.New("rest config Host is empty")
	}
	raw := fmt.Sprintf("%s/api/v1/namespaces/%s/pods/%s/portforward", base, url.PathEscape(ns), url.PathEscape(pod))
	endpointURL, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse portforward endpoint URL: %w", err)
	}

	var spdyDialer httpstream.Dialer
	if restCfg.Dial != nil {
		wrapper, upgrader, err := buildSPDYRoundTripperWithDial(restCfg)
		if err != nil {
			return nil, err
		}
		spdyDialer = spdy.NewDialerForStreaming(upgrader, &http.Client{Transport: wrapper}, http.MethodPost, endpointURL)
		return spdyDialer, nil
	}

	transport, upgrader, err := spdy.RoundTripperFor(restCfg)
	if err != nil {
		return nil, err
	}
	spdyDialer = spdy.NewDialerForStreaming(upgrader, &http.Client{Transport: transport}, http.MethodPost, endpointURL)

	wsDialer, err := portforward.NewSPDYOverWebsocketDialerForStreaming(endpointURL, restCfg)
	if err != nil {
		return nil, err
	}
	return portforward.NewFallbackDialerForStreaming(wsDialer, spdyDialer, shouldFallbackToSPDY), nil
}

func (s *PortForwardSupervisor) resolveTarget(ctx context.Context, restCfg *rest.Config, targetKind, ns, targetName string, reqRemotePort int, avoidPod string) (podName string, resolvedPort int, err error) {
	if targetKind == "pods" {
		return targetName, reqRemotePort, nil
	}

	httpClient, err := rest.HTTPClientFor(restCfg)
	if err != nil {
		return "", 0, fmt.Errorf("create HTTP client for service resolution: %w", err)
	}
	base := normalizeBaseHost(restCfg.Host)

	// Best-effort Service lookup to map Service port -> targetPort (numeric or port name).
	wantPortName, wantNumericPort := lookupServiceTargetPort(ctx, httpClient, base, ns, targetName, reqRemotePort)

	// Query EndpointSlices for ready Pods backing the Service.
	selector := url.QueryEscape("kubernetes.io/service-name=" + targetName)
	epsURL := fmt.Sprintf("%s/apis/discovery.k8s.io/v1/namespaces/%s/endpointslices?labelSelector=%s", base, url.PathEscape(ns), selector)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, epsURL, nil)
	if err != nil {
		return "", 0, err
	}
	httpReq.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(httpReq)
	if err != nil {
		return "", 0, fmt.Errorf("resolve EndpointSlices for service %s/%s: %w", ns, targetName, err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return "", 0, err
	}
	if resp.StatusCode == http.StatusForbidden {
		return "", 0, fmt.Errorf("%w: RBAC denied listing EndpointSlices for %s/%s", engine.ErrForbidden, ns, targetName)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", 0, fmt.Errorf("list EndpointSlices HTTP %d: %s", resp.StatusCode, scrubText(s.scrubber, string(body)))
	}

	var list struct {
		Items []struct {
			Endpoints []struct {
				Conditions struct {
					Ready *bool `json:"ready"`
				} `json:"conditions"`
				TargetRef *struct {
					Kind      string `json:"kind"`
					Name      string `json:"name"`
					Namespace string `json:"namespace"`
				} `json:"targetRef"`
			} `json:"endpoints"`
			Ports []struct {
				Name *string `json:"name"`
				Port *int32  `json:"port"`
			} `json:"ports"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return "", 0, fmt.Errorf("decode EndpointSlices: %w", err)
	}

	readyPods := make([]string, 0, 4)
	seen := make(map[string]bool)
	resolvedPort = wantNumericPort
	for _, item := range list.Items {
		if resolvedPort == 0 {
			for _, p := range item.Ports {
				if p.Port == nil || *p.Port < 1 || *p.Port > 65535 {
					continue
				}
				if wantPortName != "" && p.Name != nil && *p.Name == wantPortName {
					resolvedPort = int(*p.Port)
					break
				}
				if int(*p.Port) == reqRemotePort {
					resolvedPort = int(*p.Port)
				}
			}
			if resolvedPort == 0 && len(item.Ports) == 1 && item.Ports[0].Port != nil && *item.Ports[0].Port >= 1 && *item.Ports[0].Port <= 65535 {
				resolvedPort = int(*item.Ports[0].Port)
			}
		}
		for _, ep := range item.Endpoints {
			if ep.TargetRef == nil || !strings.EqualFold(ep.TargetRef.Kind, "Pod") || strings.TrimSpace(ep.TargetRef.Name) == "" {
				continue
			}
			if ep.Conditions.Ready != nil && !*ep.Conditions.Ready {
				continue
			}
			if !seen[ep.TargetRef.Name] {
				seen[ep.TargetRef.Name] = true
				readyPods = append(readyPods, ep.TargetRef.Name)
			}
		}
	}

	if len(readyPods) == 0 {
		return "", 0, fmt.Errorf("service %s/%s has no ready backing pods", ns, targetName)
	}
	sort.Strings(readyPods)
	chosen := readyPods[0]
	if avoidPod != "" && len(readyPods) > 1 {
		for _, cand := range readyPods {
			if cand != avoidPod {
				chosen = cand
				break
			}
		}
	}
	if resolvedPort <= 0 {
		resolvedPort = reqRemotePort
	}
	return chosen, resolvedPort, nil
}

func lookupServiceTargetPort(ctx context.Context, client *http.Client, base, ns, svcName string, svcPort int) (portName string, numericTarget int) {
	svcURL := fmt.Sprintf("%s/api/v1/namespaces/%s/services/%s", base, url.PathEscape(ns), url.PathEscape(svcName))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, svcURL, nil)
	if err != nil {
		return "", 0
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", 0
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return "", 0
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return "", 0
	}
	var svc struct {
		Spec struct {
			Ports []struct {
				Name       string `json:"name"`
				Port       int    `json:"port"`
				TargetPort any    `json:"targetPort"`
			} `json:"ports"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(body, &svc); err != nil {
		return "", 0
	}
	for _, p := range svc.Spec.Ports {
		if p.Port != svcPort {
			continue
		}
		switch tp := p.TargetPort.(type) {
		case float64:
			if int(tp) >= 1 && int(tp) <= 65535 {
				return p.Name, int(tp)
			}
		case string:
			if n, err := strconv.Atoi(tp); err == nil && n >= 1 && n <= 65535 {
				return p.Name, n
			}
			if strings.TrimSpace(tp) != "" {
				return strings.TrimSpace(tp), 0
			}
		}
		return p.Name, 0
	}
	return "", 0
}

func validatePortForwardRequest(req engine.PortForwardRequest) (bindAddr, targetKind string, err error) {
	if !reK8sLabel.MatchString(strings.TrimSpace(req.Namespace)) {
		return "", "", fmt.Errorf("invalid namespace %q", req.Namespace)
	}
	if !reK8sSubdomain.MatchString(strings.TrimSpace(req.TargetName)) {
		return "", "", fmt.Errorf("invalid target name %q", req.TargetName)
	}
	if req.LocalPort < 0 || req.LocalPort > 65535 {
		return "", "", fmt.Errorf("invalid localPort %d (must be 0..65535)", req.LocalPort)
	}
	if req.RemotePort < 1 || req.RemotePort > 65535 {
		return "", "", fmt.Errorf("invalid remotePort %d (must be 1..65535)", req.RemotePort)
	}

	switch strings.ToLower(strings.TrimSpace(req.TargetKind)) {
	case "pod", "pods":
		targetKind = "pods"
	case "svc", "service", "services":
		targetKind = "services"
	default:
		return "", "", fmt.Errorf("unsupported port-forward target kind %q (allowed: pods, services)", req.TargetKind)
	}

	rawBind := strings.TrimSpace(req.BindAddress)
	switch {
	case rawBind == "", strings.EqualFold(rawBind, "localhost"), rawBind == "127.0.0.1":
		bindAddr = "127.0.0.1"
	case rawBind == "::1", rawBind == "[::1]":
		bindAddr = "::1"
	default:
		return "", "", fmt.Errorf("non-loopback port-forward bind address %q is rejected (strictly 127.0.0.1 or ::1 only)", rawBind)
	}
	return bindAddr, targetKind, nil
}

func isStrictLoopbackHost(host string) bool {
	h := strings.TrimSpace(host)
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	if h == "" || config.IsCloudMetadataHost(h) {
		return false
	}
	if h == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(h)
	return err == nil && addr.WithZone("").Unmap().IsLoopback()
}

func nextBackoff(cur, maxVal time.Duration) time.Duration {
	next := cur * 2
	if next > maxVal {
		return maxVal
	}
	return next
}
