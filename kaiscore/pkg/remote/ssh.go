package remote

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// SSHDialerOptions configures a pooled multi-hop SSH ProxyJump dialer.
type SSHDialerOptions struct {
	ContextName string
	Config      config.SSHTransportConfig
	Timeout     time.Duration
	Airgapped   bool
	Scrubber    *redact.Scrubber
	OuterDialer *GuardedDialer
	LookupEnv   func(string) string
}

type sshHop struct {
	user string
	host string
	port string
}

func (h sshHop) hostPort() string {
	return net.JoinHostPort(h.host, h.port)
}

// SSHDialer pools a multi-hop SSH ProxyJump client chain with mandatory known_hosts
// verification, SSRF/airgap guards, and automatic dead-pipe redial.
type SSHDialer struct {
	contextName string
	hops        []sshHop
	hostKeyCB   ssh.HostKeyCallback
	authMethods []ssh.AuthMethod
	timeout     time.Duration
	outerDialer *GuardedDialer
	scrubber    *redact.Scrubber

	mu        sync.Mutex
	dialMu    sync.Mutex
	agentConn net.Conn
	clients   []*ssh.Client
	bastion   *ssh.Client
	closed    bool
}

// NewSSHDialer validates SSH bastion/jump endpoints, mandatory known_hosts, and
// key/agent authentication, returning a pooled SSHDialer.
func NewSSHDialer(opts SSHDialerOptions) (*SSHDialer, error) {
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
	if len(opts.Config.JumpHosts) > 4 {
		return nil, fmt.Errorf("ssh transport allows at most 4 jumpHosts (got %d)", len(opts.Config.JumpHosts))
	}

	rawHops := make([]string, 0, len(opts.Config.JumpHosts)+1)
	rawHops = append(rawHops, opts.Config.JumpHosts...)
	rawHops = append(rawHops, opts.Config.Bastion)

	defaultUser := currentOSUsername(lookupEnv)
	hops := make([]sshHop, 0, len(rawHops))
	for _, ep := range rawHops {
		u, h, p, err := config.ParseSSHEndpoint(ep)
		if err != nil {
			return nil, fmt.Errorf("invalid SSH endpoint %q: %w", ep, err)
		}
		if opts.Airgapped && !config.IsAllowedAirgappedHost(h) {
			return nil, &config.AirgappedViolationError{
				Profile:  "remote:" + opts.ContextName,
				Endpoint: h,
				Reason:   fmt.Sprintf("SSH host %q is not permitted in --airgapped mode", h),
			}
		}
		if u == "" {
			u = defaultUser
		}
		if u == "" {
			return nil, fmt.Errorf("SSH endpoint %q requires a username", ep)
		}
		hops = append(hops, sshHop{user: u, host: h, port: p})
	}

	khPath := strings.TrimSpace(opts.Config.KnownHostsFile)
	if khPath == "" {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return nil, errors.New("ssh known_hosts file required (cannot resolve home directory)")
		}
		khPath = filepath.Join(home, ".ssh", "known_hosts")
	}
	resolvedKH, err := validateRegularFile("ssh.knownHostsFile", khPath, false)
	if err != nil {
		return nil, err
	}
	hostKeyCB, err := knownhosts.New(resolvedKH)
	if err != nil {
		return nil, fmt.Errorf("load ssh known_hosts %q: %w", khPath, err)
	}

	var authMethods []ssh.AuthMethod
	var agentConn net.Conn

	if idRaw := strings.TrimSpace(opts.Config.IdentityFile); idRaw != "" {
		resolvedID, err := validateRegularFile("ssh.identityFile", idRaw, true)
		if err != nil {
			return nil, err
		}
		keyBytes, err := os.ReadFile(resolvedID) //nolint:gosec // validated non-symlink 0600 regular file via os.Lstat
		if err != nil {
			return nil, fmt.Errorf("read ssh identityFile: %w", err)
		}
		signer, err := ssh.ParsePrivateKey(keyBytes)
		clear(keyBytes)
		if err != nil {
			return nil, errors.New("parse ssh identityFile failed (encrypted keys require ssh-agent via SSH_AUTH_SOCK)")
		}
		authMethods = append(authMethods, ssh.PublicKeys(signer))
	}

	if sock := strings.TrimSpace(lookupEnv("SSH_AUTH_SOCK")); sock != "" {
		if c, dialErr := net.DialTimeout("unix", sock, 2*time.Second); dialErr == nil {
			agentConn = c
			ag := agent.NewClient(c)
			authMethods = append(authMethods, ssh.PublicKeysCallback(ag.Signers))
		}
	}

	if len(authMethods) == 0 {
		if agentConn != nil {
			_ = agentConn.Close()
		}
		return nil, errors.New("ssh transport requires identityFile or an active SSH_AUTH_SOCK agent")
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

	return &SSHDialer{
		contextName: opts.ContextName,
		hops:        hops,
		hostKeyCB:   hostKeyCB,
		authMethods: authMethods,
		timeout:     timeout,
		outerDialer: outer,
		scrubber:    scrubber,
		agentConn:   agentConn,
	}, nil
}

// DialContext opens a TCP stream to addr through the pooled SSH ProxyJump chain,
// redialing transparently once if the pooled SSH pipe has died.
func (d *SSHDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if _, _, err := d.outerDialer.ValidateTarget(ctx, addr); err != nil {
		return nil, err
	}

	dialCtx, cancel := withDefaultTimeout(ctx, d.timeout)
	defer cancel()

	bastion, err := d.getOrDialBastion(dialCtx)
	if err != nil {
		return nil, err
	}

	conn, err := bastion.DialContext(dialCtx, network, addr)
	if err == nil {
		return conn, nil
	}
	if ctx.Err() != nil || d.isClosed() {
		return nil, scrubRemoteErr(d.scrubber, err)
	}

	// Dead-pipe redial: drop the broken client chain and attempt one fresh reconnect.
	d.evictBastion(bastion)
	fresh, redialErr := d.getOrDialBastion(dialCtx)
	if redialErr != nil {
		return nil, redialErr
	}
	conn, err = fresh.DialContext(dialCtx, network, addr)
	if err != nil {
		return nil, scrubRemoteErr(d.scrubber, err)
	}
	return conn, nil
}

// Close tears down all pooled SSH clients and any SSH agent socket cleanly.
func (d *SSHDialer) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	clients := d.clients
	d.clients = nil
	d.bastion = nil
	agConn := d.agentConn
	d.agentConn = nil
	d.mu.Unlock()

	closeSSHChain(clients)
	if agConn != nil {
		_ = agConn.Close()
	}
	return nil
}

func (d *SSHDialer) isClosed() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closed
}

func (d *SSHDialer) getOrDialBastion(ctx context.Context) (*ssh.Client, error) {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil, errors.New("ssh dialer is closed")
	}
	if d.bastion != nil {
		b := d.bastion
		d.mu.Unlock()
		return b, nil
	}
	d.mu.Unlock()

	d.dialMu.Lock()
	defer d.dialMu.Unlock()

	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil, errors.New("ssh dialer is closed")
	}
	if d.bastion != nil {
		b := d.bastion
		d.mu.Unlock()
		return b, nil
	}
	d.mu.Unlock()

	clients, err := d.dialChain(ctx)
	if err != nil {
		return nil, err
	}
	bastion := clients[len(clients)-1]

	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		closeSSHChain(clients)
		return nil, errors.New("ssh dialer is closed")
	}
	d.clients = clients
	d.bastion = bastion
	d.mu.Unlock()
	return bastion, nil
}

func (d *SSHDialer) evictBastion(broken *ssh.Client) {
	d.mu.Lock()
	if d.bastion != broken {
		d.mu.Unlock()
		return
	}
	clients := d.clients
	d.clients = nil
	d.bastion = nil
	d.mu.Unlock()
	closeSSHChain(clients)
}

func (d *SSHDialer) dialChain(ctx context.Context) ([]*ssh.Client, error) {
	clients := make([]*ssh.Client, 0, len(d.hops))
	for i, hop := range d.hops {
		hopAddr := hop.hostPort()
		var rawConn net.Conn
		var err error
		if i == 0 {
			rawConn, err = d.outerDialer.DialContext(ctx, "tcp", hopAddr)
		} else {
			if _, _, vErr := d.outerDialer.ValidateTarget(ctx, hopAddr); vErr != nil {
				closeSSHChain(clients)
				return nil, vErr
			}
			rawConn, err = clients[i-1].DialContext(ctx, "tcp", hopAddr)
		}
		if err != nil {
			closeSSHChain(clients)
			return nil, scrubRemoteErr(d.scrubber, fmt.Errorf("ssh hop %d (%s) dial failed: %w", i+1, hopAddr, err))
		}

		clientCfg := &ssh.ClientConfig{
			User:            hop.user,
			Auth:            d.authMethods,
			HostKeyCallback: d.hostKeyCB,
			Timeout:         d.timeout,
		}
		c, chans, reqs, err := sshNewClientConnWithContext(ctx, rawConn, hopAddr, clientCfg)
		if err != nil {
			_ = rawConn.Close()
			closeSSHChain(clients)
			return nil, scrubRemoteErr(d.scrubber, fmt.Errorf("ssh hop %d (%s) handshake failed: %w", i+1, hopAddr, err))
		}
		clients = append(clients, ssh.NewClient(c, chans, reqs))
	}
	return clients, nil
}

func sshNewClientConnWithContext(ctx context.Context, conn net.Conn, addr string, cfg *ssh.ClientConfig) (ssh.Conn, <-chan ssh.NewChannel, <-chan *ssh.Request, error) {
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
		defer func() { _ = conn.SetDeadline(time.Time{}) }()
	}
	type result struct {
		c     ssh.Conn
		chans <-chan ssh.NewChannel
		reqs  <-chan *ssh.Request
		err   error
	}
	resCh := make(chan result, 1)
	go func() {
		c, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
		resCh <- result{c: c, chans: chans, reqs: reqs, err: err}
	}()
	select {
	case res := <-resCh:
		return res.c, res.chans, res.reqs, res.err
	case <-ctx.Done():
		_ = conn.Close()
		<-resCh
		return nil, nil, nil, ctx.Err()
	}
}

func closeSSHChain(clients []*ssh.Client) {
	for i := len(clients) - 1; i >= 0; i-- {
		if clients[i] != nil {
			_ = clients[i].Close()
		}
	}
}

func currentOSUsername(lookupEnv func(string) string) string {
	if u, err := user.Current(); err == nil && strings.TrimSpace(u.Username) != "" {
		return strings.TrimSpace(u.Username)
	}
	if env := strings.TrimSpace(lookupEnv("USER")); env != "" {
		return env
	}
	return strings.TrimSpace(lookupEnv("USERNAME"))
}

func withDefaultTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, timeout)
}
