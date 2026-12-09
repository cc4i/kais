package remote

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

var (
	reGCPProject    = regexp.MustCompile(`^[a-z][a-z0-9-]{4,29}$`)
	reGCPZone       = regexp.MustCompile(`^[a-z]+-[a-z0-9]+-[a-z]$`)
	reGCPInstance   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	reAWSTarget     = regexp.MustCompile(`^(i-[0-9a-f]{8,17}|mi-[0-9a-f]{17})$`)
	reAWSRemoteHost = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.:-]{0,252}$`)
	reAWSRegion     = regexp.MustCompile(`^[a-z]{2}-[a-z]+-[0-9]$`)
	reAWSProfile    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// CloudTunnelOptions configures zero-SDK cloud CLI subprocess tunnel adapters (gcp-iap / aws-ssm).
type CloudTunnelOptions struct {
	ContextName       string
	Timeout           time.Duration
	Airgapped         bool
	Scrubber          *redact.Scrubber
	Binary            string // optional override for testing
	ExtraArgs         []string
	Environ           func() []string
	ReadyPollInterval time.Duration
}

// CloudTunnelDialer manages a single supervised zero-SDK cloud CLI TCP tunnel subprocess
// (gcloud IAP or aws SSM) bound strictly to 127.0.0.1 with minimal allowlisted environment
// and Unix process-group teardown.
type CloudTunnelDialer struct {
	provider          string
	contextName       string
	binary            string
	customBinary      bool
	buildArgs         func(localPort int) []string
	timeout           time.Duration
	readyPollInterval time.Duration
	environ           func() []string
	outerDialer       *GuardedDialer
	scrubber          *redact.Scrubber

	mu        sync.Mutex
	startMu   sync.Mutex
	closed    bool
	localAddr string
	cmd       *exec.Cmd
	procStop  context.CancelFunc
	exitedCh  chan struct{}
}

// NewGCPIAPDialer validates GCP IAP tunnel parameters and constructs a zero-SDK gcloud adapter.
func NewGCPIAPDialer(cfg config.GCPIAPConfig, opts CloudTunnelOptions) (*CloudTunnelDialer, error) {
	if opts.Airgapped {
		return nil, &config.AirgappedViolationError{
			Profile:  "remote:" + opts.ContextName,
			Endpoint: config.RemoteTransportGCPIAP,
			Reason:   "gcp-iap cloud tunnel transport is blocked in --airgapped mode",
		}
	}
	if !reGCPProject.MatchString(cfg.Project) {
		return nil, fmt.Errorf("invalid gcpIAP.project %q", cfg.Project)
	}
	if !reGCPZone.MatchString(cfg.Zone) {
		return nil, fmt.Errorf("invalid gcpIAP.zone %q", cfg.Zone)
	}
	if !reGCPInstance.MatchString(cfg.Instance) {
		return nil, fmt.Errorf("invalid gcpIAP.instance %q", cfg.Instance)
	}
	if cfg.RemotePort < 1 || cfg.RemotePort > 65535 {
		return nil, fmt.Errorf("invalid gcpIAP.remotePort %d (must be 1..65535)", cfg.RemotePort)
	}

	binary := strings.TrimSpace(opts.Binary)
	customBinary := binary != ""
	if binary == "" {
		binary = "gcloud"
	}
	extra := append([]string(nil), opts.ExtraArgs...)

	return newCloudTunnelDialer(config.RemoteTransportGCPIAP, binary, customBinary, func(localPort int) []string {
		args := make([]string, 0, len(extra)+8)
		args = append(args, extra...)
		args = append(args,
			"compute",
			"start-iap-tunnel",
			cfg.Instance,
			strconv.Itoa(cfg.RemotePort),
			"--local-host-port=127.0.0.1:"+strconv.Itoa(localPort),
			"--project="+cfg.Project,
			"--zone="+cfg.Zone,
			"--quiet",
		)
		return args
	}, opts), nil
}

// NewAWSSSMDialer validates AWS SSM port-forwarding parameters and constructs a zero-SDK aws adapter.
func NewAWSSSMDialer(cfg config.AWSSSMConfig, opts CloudTunnelOptions) (*CloudTunnelDialer, error) {
	if opts.Airgapped {
		return nil, &config.AirgappedViolationError{
			Profile:  "remote:" + opts.ContextName,
			Endpoint: config.RemoteTransportAWSSSM,
			Reason:   "aws-ssm cloud tunnel transport is blocked in --airgapped mode",
		}
	}
	if !reAWSTarget.MatchString(cfg.Target) {
		return nil, fmt.Errorf("invalid awsSSM.target %q", cfg.Target)
	}
	if !reAWSRemoteHost.MatchString(cfg.RemoteHost) {
		return nil, fmt.Errorf("invalid awsSSM.remoteHost %q", cfg.RemoteHost)
	}
	if config.IsCloudMetadataHost(cfg.RemoteHost) {
		return nil, fmt.Errorf("%w: awsSSM.remoteHost %q targets a blocked cloud metadata or unspecified address", ErrSSRFBlocked, cfg.RemoteHost)
	}
	if cfg.RemotePort < 1 || cfg.RemotePort > 65535 {
		return nil, fmt.Errorf("invalid awsSSM.remotePort %d (must be 1..65535)", cfg.RemotePort)
	}
	if cfg.Region != "" && !reAWSRegion.MatchString(cfg.Region) {
		return nil, fmt.Errorf("invalid awsSSM.region %q", cfg.Region)
	}
	if cfg.Profile != "" && !reAWSProfile.MatchString(cfg.Profile) {
		return nil, fmt.Errorf("invalid awsSSM.profile %q", cfg.Profile)
	}

	binary := strings.TrimSpace(opts.Binary)
	customBinary := binary != ""
	if binary == "" {
		binary = "aws"
	}
	extra := append([]string(nil), opts.ExtraArgs...)

	return newCloudTunnelDialer(config.RemoteTransportAWSSSM, binary, customBinary, func(localPort int) []string {
		args := make([]string, 0, len(extra)+12)
		args = append(args, extra...)
		args = append(args,
			"ssm",
			"start-session",
			"--target", cfg.Target,
			"--document-name", "AWS-StartPortForwardingSessionToRemoteHost",
			"--parameters", fmt.Sprintf("host=%s,portNumber=%d,localPortNumber=%d", cfg.RemoteHost, cfg.RemotePort, localPort),
		)
		if cfg.Region != "" {
			args = append(args, "--region", cfg.Region)
		}
		if cfg.Profile != "" {
			args = append(args, "--profile", cfg.Profile)
		}
		return args
	}, opts), nil
}

// NewTailscaleDialer validates that Tailscale's local SOCKS5 address is strictly loopback
// and returns a guarded SOCKS5Dialer.
func NewTailscaleDialer(cfg config.TailscaleConfig, opts SOCKS5DialerOptions) (*SOCKS5Dialer, error) {
	addr := strings.TrimSpace(cfg.SOCKS5Addr)
	if addr == "" {
		addr = config.DefaultTailscaleSOCKS5Addr
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("invalid tailscale socks5Addr %q: %w", addr, err)
	}
	if err := validatePortNumberString(port); err != nil {
		return nil, fmt.Errorf("invalid tailscale socks5Addr port: %w", err)
	}
	if !isStrictLoopbackHost(host) {
		return nil, fmt.Errorf("%w: tailscale socks5Addr host %q must be loopback (127.0.0.1, ::1, or localhost)", ErrSSRFBlocked, host)
	}
	opts.Config = config.SOCKS5TransportConfig{Address: addr}
	return NewSOCKS5Dialer(opts)
}

func newCloudTunnelDialer(provider, binary string, customBinary bool, buildArgs func(int) []string, opts CloudTunnelOptions) *CloudTunnelDialer {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = time.Duration(config.DefaultRemoteTimeoutSeconds) * time.Second
	}
	poll := opts.ReadyPollInterval
	if poll <= 0 {
		poll = 25 * time.Millisecond
	}
	envFn := opts.Environ
	if envFn == nil {
		envFn = os.Environ
	}
	scrubber := opts.Scrubber
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	outer := NewGuardedDialer(GuardedDialerOptions{
		Airgapped:   opts.Airgapped,
		ContextName: opts.ContextName,
		Timeout:     timeout,
		Scrubber:    scrubber,
	})
	return &CloudTunnelDialer{
		provider:          provider,
		contextName:       opts.ContextName,
		binary:            binary,
		customBinary:      customBinary,
		buildArgs:         buildArgs,
		timeout:           timeout,
		readyPollInterval: poll,
		environ:           envFn,
		outerDialer:       outer,
		scrubber:          scrubber,
	}
}

// DialContext ensures the supervised local cloud tunnel subprocess is running and connects
// to its 127.0.0.1 listener after validating targetAddr against SSRF/airgap guards.
func (d *CloudTunnelDialer) DialContext(ctx context.Context, network, targetAddr string) (net.Conn, error) {
	if _, _, err := d.outerDialer.ValidateTarget(ctx, targetAddr); err != nil {
		return nil, err
	}
	dialCtx, cancel := withDefaultTimeout(ctx, d.timeout)
	defer cancel()

	localAddr, err := d.ensureRunning(dialCtx)
	if err != nil {
		return nil, err
	}
	rawDialer := &net.Dialer{Timeout: d.timeout, KeepAlive: 30 * time.Second}
	conn, err := rawDialer.DialContext(dialCtx, network, localAddr)
	if err != nil {
		return nil, scrubRemoteErr(d.scrubber, err)
	}
	return conn, nil
}

// Close terminates the supervised tunnel process group and reaps the child process.
func (d *CloudTunnelDialer) Close() error {
	d.mu.Lock()
	d.closed = true
	cmd := d.cmd
	stop := d.procStop
	exited := d.exitedCh
	d.cmd = nil
	d.procStop = nil
	d.exitedCh = nil
	d.localAddr = ""
	d.mu.Unlock()

	if stop != nil {
		stop()
	}
	if cmd != nil {
		killSubprocessGroup(cmd)
	}
	if exited != nil {
		select {
		case <-exited:
		case <-time.After(2 * time.Second):
		}
	}
	return nil
}

func (d *CloudTunnelDialer) ensureRunning(ctx context.Context) (string, error) {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return "", fmt.Errorf("%s tunnel dialer is closed", d.provider)
	}
	if d.localAddr != "" && d.exitedCh != nil {
		select {
		case <-d.exitedCh:
			// Process died; fall through to restart.
		default:
			addr := d.localAddr
			d.mu.Unlock()
			return addr, nil
		}
	}
	d.mu.Unlock()

	d.startMu.Lock()
	defer d.startMu.Unlock()

	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return "", fmt.Errorf("%s tunnel dialer is closed", d.provider)
	}
	if d.localAddr != "" && d.exitedCh != nil {
		select {
		case <-d.exitedCh:
		default:
			addr := d.localAddr
			d.mu.Unlock()
			return addr, nil
		}
	}
	d.mu.Unlock()

	return d.startSubprocess(ctx)
}

func (d *CloudTunnelDialer) startSubprocess(ctx context.Context) (string, error) {
	localPort, err := reserveLoopbackPort()
	if err != nil {
		return "", fmt.Errorf("%s reserve loopback port: %w", d.provider, err)
	}
	localAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(localPort))

	procCtx, procCancel := context.WithCancel(context.Background())
	args := d.buildArgs(localPort)
	cmd := exec.CommandContext(procCtx, d.binary, args...) //nolint:gosec // validated binary and regex-constrained arguments, zero shell interpolation
	cmd.Env = buildCloudTunnelEnv(d.provider, d.environ(), d.customBinary)
	stderrBuf := &cappedBuffer{max: 8192}
	cmd.Stderr = stderrBuf
	configureSubprocessGroup(cmd)

	if err := cmd.Start(); err != nil {
		procCancel()
		return "", scrubRemoteErr(d.scrubber, fmt.Errorf("start %s tunnel (%s): %w", d.provider, d.binary, err))
	}

	exitedCh := make(chan struct{})
	var waitErr error
	var waitErrMu sync.Mutex
	go func() {
		err := cmd.Wait()
		waitErrMu.Lock()
		waitErr = err
		waitErrMu.Unlock()
		close(exitedCh)
	}()

	readyDeadline := time.NewTimer(d.timeout)
	defer readyDeadline.Stop()
	ticker := time.NewTicker(d.readyPollInterval)
	defer ticker.Stop()

	terminate := func() {
		procCancel()
		killSubprocessGroup(cmd)
		select {
		case <-exitedCh:
		case <-time.After(2 * time.Second):
		}
	}

	for {
		c, dialErr := net.DialTimeout("tcp", localAddr, 100*time.Millisecond)
		if dialErr == nil {
			_ = c.Close()
			d.mu.Lock()
			if d.closed {
				d.mu.Unlock()
				terminate()
				return "", fmt.Errorf("%s tunnel dialer closed during startup", d.provider)
			}
			d.cmd = cmd
			d.procStop = procCancel
			d.exitedCh = exitedCh
			d.localAddr = localAddr
			d.mu.Unlock()
			return localAddr, nil
		}

		select {
		case <-exitedCh:
			procCancel()
			waitErrMu.Lock()
			we := waitErr
			waitErrMu.Unlock()
			detail := scrubText(d.scrubber, strings.TrimSpace(stderrBuf.String()))
			if detail != "" {
				return "", fmt.Errorf("%s tunnel exited before binding %s (%v): %s", d.provider, localAddr, we, detail)
			}
			return "", fmt.Errorf("%s tunnel exited before binding %s: %v", d.provider, localAddr, we)
		case <-ctx.Done():
			terminate()
			return "", fmt.Errorf("%s tunnel startup canceled while waiting for %s: %w", d.provider, localAddr, ctx.Err())
		case <-readyDeadline.C:
			terminate()
			detail := scrubText(d.scrubber, strings.TrimSpace(stderrBuf.String()))
			if detail != "" {
				return "", fmt.Errorf("%s tunnel failed to bind %s within %s: %s", d.provider, localAddr, d.timeout, detail)
			}
			return "", fmt.Errorf("%s tunnel failed to bind %s within %s", d.provider, localAddr, d.timeout)
		case <-ticker.C:
		}
	}
}

func reserveLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

var commonCloudTunnelEnvAllow = map[string]bool{
	"PATH":            true,
	"HOME":            true,
	"USER":            true,
	"LOGNAME":         true,
	"TMPDIR":          true,
	"TEMP":            true,
	"TMP":             true,
	"XDG_CONFIG_HOME": true,
	"XDG_CACHE_HOME":  true,
	"LANG":            true,
	"LC_ALL":          true,
	"SSL_CERT_FILE":   true,
	"SSL_CERT_DIR":    true,
	"HTTPS_PROXY":     true,
	"HTTP_PROXY":      true,
	"NO_PROXY":        true,
	"SYSTEMROOT":      true,
	"USERPROFILE":     true,
	"APPDATA":         true,
	"LOCALAPPDATA":    true,
}

func buildCloudTunnelEnv(provider string, rawEnv []string, allowTestHarnessVars bool) []string {
	out := make([]string, 0, 16)
	for _, entry := range rawEnv {
		k, _, ok := strings.Cut(entry, "=")
		if !ok || k == "" {
			continue
		}
		upper := strings.ToUpper(k)
		if allowTestHarnessVars && strings.HasPrefix(upper, "KAIS_TEST_") {
			out = append(out, entry)
			continue
		}
		if commonCloudTunnelEnvAllow[upper] {
			out = append(out, entry)
			continue
		}
		switch provider {
		case config.RemoteTransportGCPIAP:
			if strings.HasPrefix(upper, "CLOUDSDK_") ||
				strings.HasPrefix(upper, "GCLOUD_") ||
				strings.HasPrefix(upper, "GCP_") ||
				upper == "GOOGLE_APPLICATION_CREDENTIALS" ||
				upper == "GOOGLE_CLOUD_PROJECT" ||
				upper == "GOOGLE_CLOUD_QUOTA_PROJECT" {
				out = append(out, entry)
			}
		case config.RemoteTransportAWSSSM:
			if strings.HasPrefix(upper, "AWS_") {
				out = append(out, entry)
			}
		}
	}
	return out
}

type cappedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if b.buf.Len() < b.max {
		rem := b.max - b.buf.Len()
		if len(p) > rem {
			p = p[:rem]
		}
		_, _ = b.buf.Write(p)
	}
	return n, nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
