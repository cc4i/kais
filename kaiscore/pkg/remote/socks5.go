package remote

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"golang.org/x/net/proxy"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// SOCKS5DialerOptions configures a pure-Go SOCKS5 proxy dialer with env-var auth and guards.
type SOCKS5DialerOptions struct {
	ContextName string
	Config      config.SOCKS5TransportConfig
	Timeout     time.Duration
	Airgapped   bool
	Scrubber    *redact.Scrubber
	OuterDialer *GuardedDialer
	LookupEnv   func(string) string
}

// SOCKS5Dialer routes TCP dials through a SOCKS5 proxy while enforcing SSRF/IMDS and
// airgap validation on both the proxy address and inner target addresses.
type SOCKS5Dialer struct {
	outerDialer *GuardedDialer
	proxyDialer proxy.ContextDialer
	timeout     time.Duration
	scrubber    *redact.Scrubber
}

// NewSOCKS5Dialer validates the SOCKS5 endpoint and env-var credential references and
// returns a guarded SOCKS5Dialer.
func NewSOCKS5Dialer(opts SOCKS5DialerOptions) (*SOCKS5Dialer, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = time.Duration(config.DefaultRemoteTimeoutSeconds) * time.Second
	}
	scrubber := opts.Scrubber
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	lookupEnv := opts.LookupEnv
	if lookupEnv == nil {
		lookupEnv = os.Getenv
	}

	addr := strings.TrimSpace(opts.Config.Address)
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("invalid socks5 address %q: %w", addr, err)
	}
	if err := validatePortNumberString(port); err != nil {
		return nil, fmt.Errorf("invalid socks5 port: %w", err)
	}
	if config.IsCloudMetadataHost(host) {
		return nil, fmt.Errorf("%w: socks5 host %q is blocked", ErrSSRFBlocked, host)
	}
	if opts.Airgapped && !config.IsAllowedAirgappedHost(host) {
		return nil, &config.AirgappedViolationError{
			Profile:  "remote:" + opts.ContextName,
			Endpoint: host,
			Reason:   fmt.Sprintf("SOCKS5 proxy host %q is not permitted in --airgapped mode", host),
		}
	}

	uEnv := strings.TrimSpace(opts.Config.UsernameEnv)
	pEnv := strings.TrimSpace(opts.Config.PasswordEnv)
	if uEnv != "" && config.IsForbiddenMCPEnvVar(uEnv) {
		return nil, fmt.Errorf("socks5 usernameEnv %q is forbidden", uEnv)
	}
	if pEnv != "" && config.IsForbiddenMCPEnvVar(pEnv) {
		return nil, fmt.Errorf("socks5 passwordEnv %q is forbidden", pEnv)
	}

	var auth *proxy.Auth
	if uEnv != "" || pEnv != "" {
		user := ""
		pass := ""
		if uEnv != "" {
			user = lookupEnv(uEnv)
		}
		if pEnv != "" {
			pass = lookupEnv(pEnv)
		}
		auth = &proxy.Auth{User: user, Password: pass}
	}

	outer := opts.OuterDialer
	if outer == nil {
		outer = NewGuardedDialer(GuardedDialerOptions{
			Airgapped:   opts.Airgapped,
			ContextName: opts.ContextName,
			Timeout:     timeout,
			Scrubber:    scrubber,
		})
	}

	rawDialer, err := proxy.SOCKS5("tcp", addr, auth, outer)
	if err != nil {
		return nil, scrubRemoteErr(scrubber, fmt.Errorf("configure socks5 dialer: %w", err))
	}
	ctxDialer, ok := rawDialer.(proxy.ContextDialer)
	if !ok {
		return nil, errors.New("socks5 dialer does not support ContextDialer")
	}

	return &SOCKS5Dialer{
		outerDialer: outer,
		proxyDialer: ctxDialer,
		timeout:     timeout,
		scrubber:    scrubber,
	}, nil
}

// DialContext validates addr against SSRF/IMDS and airgap guards before dialing via SOCKS5.
func (d *SOCKS5Dialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if _, _, err := d.outerDialer.ValidateTarget(ctx, addr); err != nil {
		return nil, err
	}
	dialCtx, cancel := withDefaultTimeout(ctx, d.timeout)
	defer cancel()
	conn, err := d.proxyDialer.DialContext(dialCtx, network, addr)
	if err != nil {
		return nil, scrubRemoteErr(d.scrubber, err)
	}
	return conn, nil
}

// Close implements io.Closer (SOCKS5 connections are closed individually by callers).
func (d *SOCKS5Dialer) Close() error {
	return nil
}
