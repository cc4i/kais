package remote

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"golang.org/x/term"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/client-go/transport/spdy"
	"k8s.io/streaming/pkg/httpstream"
	streamspdy "k8s.io/streaming/pkg/httpstream/spdy"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

var (
	reK8sLabel     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	reK8sSubdomain = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)
)

type sizeQueueAdapter struct {
	q engine.TTYSizeQueue
}

func (a sizeQueueAdapter) Next() *remotecommand.TerminalSize {
	if a.q == nil {
		return nil
	}
	sz := a.q.Next()
	if sz == nil {
		return nil
	}
	return &remotecommand.TerminalSize{Width: sz.Width, Height: sz.Height}
}

type fdProvider interface {
	Fd() uintptr
}

// ExecWithRESTConfig executes an in-process Kubernetes pod exec or attach session using
// remotecommand.NewFallbackExecutor (WebSocket primary + SPDY fallback; tunneled SPDY
// when restCfg.Dial is configured so private transport tunnels are never bypassed).
func ExecWithRESTConfig(ctx context.Context, restCfg *rest.Config, req engine.ExecRequest, streams engine.TTYStreams, scrubber *redact.Scrubber) error {
	if restCfg == nil {
		return errors.New("rest config is nil")
	}
	if err := validateExecRequest(req); err != nil {
		return err
	}

	endpointURL, err := buildPodSubresourceURL(restCfg, req.Namespace, req.Pod, req.AttachOnly, req, streams)
	if err != nil {
		return scrubRemoteErr(scrubber, err)
	}

	executor, err := buildRemoteCommandExecutor(restCfg, endpointURL)
	if err != nil {
		return scrubRemoteErr(scrubber, err)
	}

	streamOpts := remotecommand.StreamOptions{
		Stdin:  streams.Stdin,
		Stdout: streams.Stdout,
		Stderr: streams.Stderr,
		Tty:    req.TTY,
	}

	if req.TTY {
		// Kubernetes remotecommand prohibits non-nil Stderr when Tty is true.
		streamOpts.Stderr = nil

		if fdp, ok := streams.Stdin.(fdProvider); ok {
			fd := int(fdp.Fd()) //nolint:gosec // OS file descriptor from terminal io.Reader
			if term.IsTerminal(fd) {
				if oldState, rawErr := term.MakeRaw(fd); rawErr == nil {
					defer func() { _ = term.Restore(fd, oldState) }()
				}
			}
		}

		if streams.SizeQueue != nil {
			streamOpts.TerminalSizeQueue = sizeQueueAdapter{q: streams.SizeQueue}
		} else if fd, ok := detectTerminalFD(streams); ok {
			rq, stopResize := newTerminalResizeQueue(ctx, fd)
			defer stopResize()
			streamOpts.TerminalSizeQueue = rq
		}
	}

	if err := executor.StreamWithContext(ctx, streamOpts); err != nil {
		return scrubRemoteErr(scrubber, err)
	}
	return nil
}

func validateExecRequest(req engine.ExecRequest) error {
	ns := strings.TrimSpace(req.Namespace)
	if !reK8sLabel.MatchString(ns) {
		return fmt.Errorf("invalid namespace %q", req.Namespace)
	}
	pod := strings.TrimSpace(req.Pod)
	if !reK8sSubdomain.MatchString(pod) {
		return fmt.Errorf("invalid pod name %q", req.Pod)
	}
	if c := strings.TrimSpace(req.Container); c != "" && !reK8sLabel.MatchString(c) {
		return fmt.Errorf("invalid container name %q", req.Container)
	}
	return nil
}

func buildPodSubresourceURL(restCfg *rest.Config, ns, pod string, attachOnly bool, req engine.ExecRequest, streams engine.TTYStreams) (*url.URL, error) {
	base := strings.TrimRight(strings.TrimSpace(restCfg.Host), "/")
	if base == "" {
		return nil, errors.New("rest config Host is empty")
	}
	if !strings.Contains(base, "://") {
		base = "https://" + base
	}
	sub := "exec"
	if attachOnly {
		sub = "attach"
	}
	raw := fmt.Sprintf("%s/api/v1/namespaces/%s/pods/%s/%s", base, url.PathEscape(strings.TrimSpace(ns)), url.PathEscape(strings.TrimSpace(pod)), sub)
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse %s endpoint URL: %w", sub, err)
	}
	q := u.Query()
	if streams.Stdin != nil {
		q.Set("stdin", "true")
	}
	if streams.Stdout != nil {
		q.Set("stdout", "true")
	}
	if streams.Stderr != nil && !req.TTY {
		q.Set("stderr", "true")
	}
	if req.TTY {
		q.Set("tty", "true")
	}
	if c := strings.TrimSpace(req.Container); c != "" {
		q.Set("container", c)
	}
	if !attachOnly {
		cmd := req.Command
		if len(cmd) == 0 {
			cmd = []string{"/bin/sh"}
		}
		for _, arg := range cmd {
			q.Add("command", arg)
		}
	}
	u.RawQuery = q.Encode()
	return u, nil
}

func buildRemoteCommandExecutor(restCfg *rest.Config, endpointURL *url.URL) (remotecommand.Executor, error) {
	spdyExec, err := buildSPDYExecutor(restCfg, endpointURL)
	if err != nil {
		return nil, err
	}
	// client-go/transport/websocket does not propagate rest.Config.Dial; when a custom
	// private tunnel Dial hook is installed, route directly over tunneled SPDY so traffic
	// never bypasses the SSH/SOCKS5/IAP/SSM/Tailscale tunnel.
	if restCfg.Dial != nil {
		return spdyExec, nil
	}

	wsExec, err := remotecommand.NewWebSocketExecutor(restCfg, http.MethodGet, endpointURL.String())
	if err != nil {
		return nil, err
	}
	return remotecommand.NewFallbackExecutor(wsExec, spdyExec, shouldFallbackToSPDY)
}

func buildSPDYExecutor(restCfg *rest.Config, endpointURL *url.URL) (remotecommand.Executor, error) {
	if restCfg.Dial == nil {
		return remotecommand.NewSPDYExecutor(restCfg, http.MethodPost, endpointURL)
	}
	wrapper, upgrader, err := buildSPDYRoundTripperWithDial(restCfg)
	if err != nil {
		return nil, err
	}
	return remotecommand.NewSPDYExecutorForTransports(wrapper, upgrader, http.MethodPost, endpointURL)
}

func buildSPDYRoundTripperWithDial(restCfg *rest.Config) (http.RoundTripper, spdy.Upgrader, error) {
	tlsCfg, err := rest.TLSConfigFor(restCfg)
	if err != nil {
		return nil, nil, err
	}
	proxyFn := http.ProxyFromEnvironment
	if restCfg.Proxy != nil {
		proxyFn = restCfg.Proxy
	}
	upgradeTransport := &http.Transport{
		TLSClientConfig: tlsCfg,
		Proxy:           proxyFn,
		DialContext:     restCfg.Dial,
	}
	spdyRT, err := streamspdy.NewRoundTripperWithConfig(streamspdy.RoundTripperConfig{
		PingPeriod:       5 * time.Second,
		UpgradeTransport: upgradeTransport,
	})
	if err != nil {
		return nil, nil, err
	}
	wrapper, err := rest.HTTPWrappersForConfig(restCfg, spdyRT)
	if err != nil {
		return nil, nil, err
	}
	return wrapper, spdy.NewUpgraderForStreaming(spdyRT), nil
}

func shouldFallbackToSPDY(err error) bool {
	if err == nil {
		return false
	}
	if apierrors.IsUnauthorized(err) || apierrors.IsForbidden(err) || apierrors.IsNotFound(err) {
		return false
	}
	if httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "unable to upgrade streaming request") ||
		strings.Contains(msg, "bad handshake") ||
		strings.Contains(msg, "proxy: unknown scheme: https")
}

func detectTerminalFD(streams engine.TTYStreams) (int, bool) {
	if fdp, ok := streams.Stdout.(fdProvider); ok {
		fd := int(fdp.Fd()) //nolint:gosec // OS file descriptor from terminal io.Writer
		if term.IsTerminal(fd) {
			return fd, true
		}
	}
	if fdp, ok := streams.Stdin.(fdProvider); ok {
		fd := int(fdp.Fd()) //nolint:gosec // OS file descriptor from terminal io.Reader
		if term.IsTerminal(fd) {
			return fd, true
		}
	}
	return 0, false
}
