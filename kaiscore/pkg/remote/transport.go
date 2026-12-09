// Package remote implements private Kubernetes cluster transports (SSH ProxyJump,
// SOCKS5, zero-SDK GCP IAP / AWS SSM / Tailscale), native in-process remotecommand
// exec/attach/ephemeral-debug sessions, and auto-reconnecting loopback port-forwards.
package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// ErrSSRFBlocked is returned when a dial target or its DNS resolution targets a
// cloud metadata service, link-local address, or unspecified bind address.
var ErrSSRFBlocked = errors.New("ssrf/cloud metadata target blocked")

// DialFunc matches rest.Config.Dial for custom TCP transport hooks.
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// DialHookFunc returns a per-context DialFunc and Closer for KubeContextManager.
type DialHookFunc func(ctxName string) (func(context.Context, string, string) (net.Conn, error), io.Closer, error)

// NetIPResolver resolves hostnames to netip.Addr slices (satisfied by *net.Resolver).
type NetIPResolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// GuardedDialerOptions configures a GuardedDialer enforcing SSRF/IMDS and airgap guards.
type GuardedDialerOptions struct {
	Airgapped   bool
	ContextName string
	Timeout     time.Duration
	Resolver    NetIPResolver
	BaseDial    DialFunc
	Scrubber    *redact.Scrubber
}

// GuardedDialer validates hostnames and resolved IPs against cloud metadata / unspecified
// address rules and --airgapped boundaries, dialing pinned validated IP literals directly
// to prevent DNS rebinding between validation and connection.
type GuardedDialer struct {
	airgapped   bool
	contextName string
	timeout     time.Duration
	resolver    NetIPResolver
	baseDial    DialFunc
	scrubber    *redact.Scrubber
}

// NewGuardedDialer constructs a GuardedDialer with safe defaults.
func NewGuardedDialer(opts GuardedDialerOptions) *GuardedDialer {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = time.Duration(config.DefaultRemoteTimeoutSeconds) * time.Second
	}
	res := opts.Resolver
	if res == nil {
		res = net.DefaultResolver
	}
	baseDial := opts.BaseDial
	if baseDial == nil {
		d := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
		baseDial = d.DialContext
	}
	scrubber := opts.Scrubber
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	return &GuardedDialer{
		airgapped:   opts.Airgapped,
		contextName: strings.TrimSpace(opts.ContextName),
		timeout:     timeout,
		resolver:    res,
		baseDial:    baseDial,
		scrubber:    scrubber,
	}
}

// Dial implements proxy.Dialer by delegating to DialContext with the configured timeout.
func (g *GuardedDialer) Dial(network, addr string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), g.timeout)
	defer cancel()
	return g.DialContext(ctx, network, addr)
}

// DialContext validates addr, resolves hostnames once, validates every returned IP, and
// connects directly to the pinned validated IP literal so baseDial never re-resolves DNS.
func (g *GuardedDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := g.parseAndCheckLiteralHost(addr)
	if err != nil {
		return nil, err
	}
	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		unmapped := ip.WithZone("").Unmap()
		if err := g.checkResolvedIP(host, unmapped); err != nil {
			return nil, err
		}
		pinned := net.JoinHostPort(unmapped.String(), port)
		conn, dialErr := g.baseDial(ctx, network, pinned)
		if dialErr != nil {
			return nil, scrubRemoteErr(g.scrubber, dialErr)
		}
		return conn, nil
	}

	ips, err := g.resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, scrubRemoteErr(g.scrubber, fmt.Errorf("resolve %q: %w", host, err))
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("resolve %q: no IP addresses returned", host)
	}

	validated := make([]netip.Addr, 0, len(ips))
	for _, rawIP := range ips {
		unmapped := rawIP.WithZone("").Unmap()
		if err := g.checkResolvedIP(host, unmapped); err != nil {
			return nil, err
		}
		validated = append(validated, unmapped)
	}

	var lastErr error
	for _, ip := range validated {
		pinned := net.JoinHostPort(ip.String(), port)
		conn, dialErr := g.baseDial(ctx, network, pinned)
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, scrubRemoteErr(g.scrubber, lastErr)
}

// ValidateTarget validates a tunneled target host:port against SSRF/IMDS and airgap rules.
// If the hostname resolves locally, all resolved IPs are checked fail-closed; NXDOMAIN is
// tolerated because private internal cluster names may only resolve on the remote hop.
func (g *GuardedDialer) ValidateTarget(ctx context.Context, addr string) (string, string, error) {
	host, port, err := g.parseAndCheckLiteralHost(addr)
	if err != nil {
		return "", "", err
	}
	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		unmapped := ip.WithZone("").Unmap()
		if err := g.checkResolvedIP(host, unmapped); err != nil {
			return "", "", err
		}
		return unmapped.String(), port, nil
	}
	if g.resolver != nil {
		lookupCtx, cancel := context.WithTimeout(ctx, min(g.timeout, 2*time.Second))
		ips, lookupErr := g.resolver.LookupNetIP(lookupCtx, "ip", host)
		cancel()
		if lookupErr == nil && len(ips) > 0 {
			for _, rawIP := range ips {
				if err := g.checkResolvedIP(host, rawIP.WithZone("").Unmap()); err != nil {
					return "", "", err
				}
			}
		}
	}
	return host, port, nil
}

func (g *GuardedDialer) parseAndCheckLiteralHost(addr string) (string, string, error) {
	host, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return "", "", fmt.Errorf("invalid dial address %q: %w", scrubText(g.scrubber, addr), err)
	}
	if err := validatePortNumberString(port); err != nil {
		return "", "", err
	}
	normHost := strings.TrimSpace(host)
	if normHost == "" {
		return "", "", fmt.Errorf("%w: empty host", ErrSSRFBlocked)
	}
	if config.IsCloudMetadataHost(normHost) {
		return "", "", fmt.Errorf("%w: host %q is blocked", ErrSSRFBlocked, normHost)
	}
	if g.airgapped && !config.IsAllowedAirgappedHost(normHost) {
		return "", "", &config.AirgappedViolationError{
			Profile:  g.airgapProfile(),
			Endpoint: normHost,
			Reason:   fmt.Sprintf("host %q is not localhost, loopback, RFC1918/ULA private IP, or .local/.internal", normHost),
		}
	}
	return normHost, port, nil
}

func (g *GuardedDialer) checkResolvedIP(origHost string, unmapped netip.Addr) error {
	ipStr := unmapped.String()
	if config.IsCloudMetadataHost(ipStr) {
		return fmt.Errorf("%w: host %q resolved to blocked address %s", ErrSSRFBlocked, origHost, ipStr)
	}
	if g.airgapped && !config.IsAllowedAirgappedHost(ipStr) {
		return &config.AirgappedViolationError{
			Profile:  g.airgapProfile(),
			Endpoint: origHost,
			Reason:   fmt.Sprintf("host %q resolved to non-airgapped address %s", origHost, ipStr),
		}
	}
	return nil
}

func (g *GuardedDialer) airgapProfile() string {
	if g.contextName == "" {
		return "remote"
	}
	return "remote:" + g.contextName
}

// BuildTransportDialer constructs the configured per-context private transport dialer
// (or a guarded direct dialer when transport is direct/unset).
func BuildTransportDialer(ctxName string, rc config.RemoteContextConfig, airgapped bool, scrubber *redact.Scrubber) (DialFunc, io.Closer, error) {
	timeout := time.Duration(rc.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = time.Duration(config.DefaultRemoteTimeoutSeconds) * time.Second
	}
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}

	transport := strings.TrimSpace(rc.Transport)
	switch transport {
	case "", config.RemoteTransportDirect:
		gd := NewGuardedDialer(GuardedDialerOptions{
			Airgapped:   airgapped,
			ContextName: ctxName,
			Timeout:     timeout,
			Scrubber:    scrubber,
		})
		return gd.DialContext, io.NopCloser(nil), nil

	case config.RemoteTransportSSH:
		if rc.SSH == nil {
			return nil, nil, fmt.Errorf("remote context %q: ssh transport requires ssh configuration", ctxName)
		}
		d, err := NewSSHDialer(SSHDialerOptions{
			ContextName: ctxName,
			Config:      *rc.SSH,
			Timeout:     timeout,
			Airgapped:   airgapped,
			Scrubber:    scrubber,
		})
		if err != nil {
			return nil, nil, err
		}
		return d.DialContext, d, nil

	case config.RemoteTransportSOCKS5:
		if rc.SOCKS5 == nil {
			return nil, nil, fmt.Errorf("remote context %q: socks5 transport requires socks5 configuration", ctxName)
		}
		d, err := NewSOCKS5Dialer(SOCKS5DialerOptions{
			ContextName: ctxName,
			Config:      *rc.SOCKS5,
			Timeout:     timeout,
			Airgapped:   airgapped,
			Scrubber:    scrubber,
		})
		if err != nil {
			return nil, nil, err
		}
		return d.DialContext, d, nil

	case config.RemoteTransportGCPIAP:
		if rc.GCPIAP == nil {
			return nil, nil, fmt.Errorf("remote context %q: gcp-iap transport requires gcpIAP configuration", ctxName)
		}
		d, err := NewGCPIAPDialer(*rc.GCPIAP, CloudTunnelOptions{
			ContextName: ctxName,
			Timeout:     timeout,
			Airgapped:   airgapped,
			Scrubber:    scrubber,
		})
		if err != nil {
			return nil, nil, err
		}
		return d.DialContext, d, nil

	case config.RemoteTransportAWSSSM:
		if rc.AWSSSM == nil {
			return nil, nil, fmt.Errorf("remote context %q: aws-ssm transport requires awsSSM configuration", ctxName)
		}
		d, err := NewAWSSSMDialer(*rc.AWSSSM, CloudTunnelOptions{
			ContextName: ctxName,
			Timeout:     timeout,
			Airgapped:   airgapped,
			Scrubber:    scrubber,
		})
		if err != nil {
			return nil, nil, err
		}
		return d.DialContext, d, nil

	case config.RemoteTransportTailscale:
		tsCfg := config.TailscaleConfig{SOCKS5Addr: config.DefaultTailscaleSOCKS5Addr}
		if rc.Tailscale != nil && strings.TrimSpace(rc.Tailscale.SOCKS5Addr) != "" {
			tsCfg.SOCKS5Addr = strings.TrimSpace(rc.Tailscale.SOCKS5Addr)
		}
		d, err := NewTailscaleDialer(tsCfg, SOCKS5DialerOptions{
			ContextName: ctxName,
			Timeout:     timeout,
			Airgapped:   airgapped,
			Scrubber:    scrubber,
		})
		if err != nil {
			return nil, nil, err
		}
		return d.DialContext, d, nil

	default:
		return nil, nil, fmt.Errorf("remote context %q: unsupported transport %q", ctxName, transport)
	}
}

func validatePortNumberString(port string) error {
	p, err := strconv.Atoi(strings.TrimSpace(port))
	if err != nil || p < 1 || p > 65535 {
		return fmt.Errorf("invalid port %q (must be 1..65535)", port)
	}
	return nil
}

func expandHomePath(p string) (string, error) {
	cleaned := strings.TrimSpace(p)
	if cleaned == "" {
		return "", nil
	}
	if cleaned == "~" || strings.HasPrefix(cleaned, "~/") {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return "", errors.New("cannot resolve user home directory")
		}
		if cleaned == "~" {
			return home, nil
		}
		return filepath.Join(home, cleaned[2:]), nil
	}
	return cleaned, nil
}

func validateRegularFile(label, rawPath string, requirePrivate0600 bool) (string, error) {
	if strings.ContainsAny(rawPath, "\r\n\x00") {
		return "", fmt.Errorf("%s path must not contain control characters", label)
	}
	expanded, err := expandHomePath(rawPath)
	if err != nil {
		return "", fmt.Errorf("%s: %w", label, err)
	}
	if expanded == "" {
		return "", fmt.Errorf("%s path must not be empty", label)
	}
	info, err := os.Lstat(expanded)
	if err != nil {
		return "", fmt.Errorf("%s %q: %w", label, rawPath, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%s %q must not be a symlink", label, rawPath)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s %q must be a regular file", label, rawPath)
	}
	if requirePrivate0600 && info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s %q has permissive mode %#o (require 0600 or stricter)", label, rawPath, info.Mode().Perm())
	}
	return expanded, nil
}

func scrubText(s *redact.Scrubber, in string) string {
	if s == nil {
		s = redact.DefaultScrubber()
	}
	return redact.SanitizeURLsInText(s.ScrubText(s.ScrubInlineKV(in)))
}

func scrubRemoteErr(s *redact.Scrubber, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrSSRFBlocked) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var agErr *config.AirgappedViolationError
	if errors.As(err, &agErr) {
		return err
	}
	return errors.New(scrubText(s, err.Error()))
}
