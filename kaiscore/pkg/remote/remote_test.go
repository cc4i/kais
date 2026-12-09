package remote_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gwebsocket "github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/streaming/pkg/httpstream"
	streamspdy "k8s.io/streaming/pkg/httpstream/spdy"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
	"github.com/cc4i/kais/kaiscore/pkg/remote"
)

// TestCloudTunnelHelperProcess serves as a hermetic pure-Go fake gcloud/aws CLI
// subprocess spawned by TestCloudTunnelAdaptersGCPAWSTailscale.
func TestCloudTunnelHelperProcess(_ *testing.T) {
	if os.Getenv("KAIS_TEST_CLOUD_TUNNEL_HELPER") != "1" {
		return
	}
	mode := os.Getenv("KAIS_TEST_HELPER_MODE")
	recordPath := os.Getenv("KAIS_TEST_HELPER_RECORD")
	backendAddr := os.Getenv("KAIS_TEST_HELPER_BACKEND")

	// Extract our real CLI arguments after the "--" separator passed by test harness.
	var args []string
	for i, a := range os.Args {
		if a == "--" && i+1 < len(os.Args) {
			args = os.Args[i+1:]
			break
		}
	}

	if recordPath != "" {
		payload := struct {
			Args []string `json:"args"`
			Env  []string `json:"env"`
		}{
			Args: args,
			Env:  os.Environ(),
		}
		raw, _ := json.Marshal(payload)
		_ = os.WriteFile(recordPath, raw, 0o600) //nolint:gosec // helper-process record path inside t.TempDir
	}

	if mode == "hang" {
		time.Sleep(30 * time.Second)
		os.Exit(1)
	}
	if mode == "fail" {
		_, _ = fmt.Fprintln(os.Stderr, "simulated tunnel error with Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJ0ZXN0In0.sig1234567890")
		os.Exit(2)
	}

	localAddr := extractHelperLocalAddr(args)
	if localAddr == "" {
		_, _ = fmt.Fprintf(os.Stderr, "missing local bind address in args: %v\n", args)
		os.Exit(3)
	}
	ln, err := net.Listen("tcp", localAddr)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "listen %s: %v\n", localAddr, err)
		os.Exit(4)
	}
	defer func() { _ = ln.Close() }()

	for {
		conn, err := ln.Accept()
		if err != nil {
			os.Exit(0)
		}
		go func(c net.Conn) {
			defer func() { _ = c.Close() }()
			up, err := net.DialTimeout("tcp", backendAddr, 2*time.Second) //nolint:gosec // dials the local httptest backend
			if err != nil {
				return
			}
			defer func() { _ = up.Close() }()
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, _ = io.Copy(up, c)
			}()
			go func() {
				defer wg.Done()
				_, _ = io.Copy(c, up)
			}()
			wg.Wait()
		}(conn)
	}
}

func extractHelperLocalAddr(args []string) string {
	for i, a := range args {
		if strings.HasPrefix(a, "--local-host-port=") {
			return strings.TrimPrefix(a, "--local-host-port=")
		}
		if a == "--parameters" && i+1 < len(args) {
			for _, kv := range strings.Split(args[i+1], ",") {
				if strings.HasPrefix(kv, "localPortNumber=") {
					return "127.0.0.1:" + strings.TrimPrefix(kv, "localPortNumber=")
				}
			}
		}
	}
	return ""
}

type fakeResolver struct {
	mu      sync.Mutex
	calls   int
	answers [][]netip.Addr
	err     error
}

func (r *fakeResolver) LookupNetIP(_ context.Context, _, _ string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	idx := r.calls
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	if idx >= len(r.answers) {
		idx = len(r.answers) - 1
	}
	return r.answers[idx], nil
}

func (r *fakeResolver) CallCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func TestRemoteDialerPinsValidatedIPAgainstDNSRebinding(t *testing.T) {
	t.Parallel()

	t.Run("blocks cloud metadata link-local and unspecified literals before dialing", func(t *testing.T) {
		t.Parallel()
		dialCalled := false
		gd := remote.NewGuardedDialer(remote.GuardedDialerOptions{
			ContextName: "prod",
			BaseDial: func(_ context.Context, _, _ string) (net.Conn, error) {
				dialCalled = true
				return nil, errors.New("should not dial")
			},
		})
		blocked := []string{
			"169.254.169.254:80",
			"169.254.0.1:443",
			"0.0.0.0:80",
			"0.10.0.1:443",
			"[::]:80",
			"[fe80::1]:443",
			"[fd00:ec2::254]:80",
			"metadata.google.internal:80",
			"metadata.goog:80",
		}
		for _, addr := range blocked {
			_, err := gd.DialContext(context.Background(), "tcp", addr)
			if !errors.Is(err, remote.ErrSSRFBlocked) {
				t.Errorf("DialContext(%q) err = %v, want ErrSSRFBlocked", addr, err)
			}
		}
		if dialCalled {
			t.Fatal("BaseDial must never be invoked for blocked IMDS/unspecified addresses")
		}
	})

	t.Run("pins validated resolved IP directly defeating DNS rebinding", func(t *testing.T) {
		t.Parallel()
		res := &fakeResolver{
			answers: [][]netip.Addr{
				{netip.MustParseAddr("10.20.30.40")},
				{netip.MustParseAddr("169.254.169.254")},
			},
		}
		var dialedAddr string
		gd := remote.NewGuardedDialer(remote.GuardedDialerOptions{
			ContextName: "priv",
			Airgapped:   true,
			Resolver:    res,
			BaseDial: func(_ context.Context, _, addr string) (net.Conn, error) {
				dialedAddr = addr
				c1, c2 := net.Pipe()
				_ = c2.Close()
				return c1, nil
			},
		})
		conn, err := gd.DialContext(context.Background(), "tcp", "rebind.corp.internal:6443")
		if err != nil {
			t.Fatalf("expected pinned dial to succeed, got %v", err)
		}
		_ = conn.Close()

		if res.CallCount() != 1 {
			t.Fatalf("resolver called %d times, want 1", res.CallCount())
		}
		if dialedAddr != "10.20.30.40:6443" {
			t.Fatalf("BaseDial received %q, want pinned IP literal %q", dialedAddr, "10.20.30.40:6443")
		}
	})

	t.Run("rejects multi-IP DNS answer containing any blocked metadata IP", func(t *testing.T) {
		t.Parallel()
		res := &fakeResolver{
			answers: [][]netip.Addr{
				{netip.MustParseAddr("10.0.0.5"), netip.MustParseAddr("169.254.169.254")},
			},
		}
		dialCalled := false
		gd := remote.NewGuardedDialer(remote.GuardedDialerOptions{
			Resolver: res,
			BaseDial: func(_ context.Context, _, _ string) (net.Conn, error) {
				dialCalled = true
				return nil, nil
			},
		})
		_, err := gd.DialContext(context.Background(), "tcp", "mixed.corp.internal:443")
		if !errors.Is(err, remote.ErrSSRFBlocked) {
			t.Fatalf("expected ErrSSRFBlocked on mixed IMDS DNS answer, got %v", err)
		}
		if dialCalled {
			t.Fatal("BaseDial must not be called when any resolved IP is blocked")
		}
	})

	t.Run("airgapped mode blocks external hostnames and resolved public IPs", func(t *testing.T) {
		t.Parallel()
		res := &fakeResolver{
			answers: [][]netip.Addr{
				{netip.MustParseAddr("8.8.8.8")},
			},
		}
		dialCalled := false
		gd := remote.NewGuardedDialer(remote.GuardedDialerOptions{
			ContextName: "airgap-ctx",
			Airgapped:   true,
			Resolver:    res,
			BaseDial: func(_ context.Context, _, _ string) (net.Conn, error) {
				dialCalled = true
				return nil, nil
			},
		})

		for _, addr := range []string{"api.example.com:443", "8.8.8.8:443", "sneaky.corp.internal:443"} {
			_, err := gd.DialContext(context.Background(), "tcp", addr)
			var agErr *config.AirgappedViolationError
			if !errors.As(err, &agErr) {
				t.Errorf("DialContext(%q) under airgapped err = %T (%v), want *config.AirgappedViolationError", addr, err, err)
			}
		}
		if dialCalled {
			t.Fatal("BaseDial must not be called on airgap violations")
		}
	})
}

type testSSHServer struct {
	addr      string
	pubKey    ssh.PublicKey
	ln        net.Listener
	mu        sync.Mutex
	conns     []net.Conn
	connCount atomic.Int32
}

func startTestSSHServer(t *testing.T, expectedUser string, authorizedClientKey ssh.PublicKey) *testSSHServer {
	t.Helper()
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ssh host key: %v", err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatalf("new host signer: %v", err)
	}
	srvCfg := &ssh.ServerConfig{
		PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if conn.User() != expectedUser {
				return nil, fmt.Errorf("unexpected user %q", conn.User())
			}
			if !bytes.Equal(key.Marshal(), authorizedClientKey.Marshal()) {
				return nil, errors.New("unauthorized client key")
			}
			return &ssh.Permissions{}, nil
		},
	}
	srvCfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen ssh server: %v", err)
	}
	srv := &testSSHServer{
		addr:   ln.Addr().String(),
		pubKey: hostSigner.PublicKey(),
		ln:     ln,
	}
	t.Cleanup(func() {
		_ = ln.Close()
		srv.DropAllConns()
	})

	go func() {
		for {
			rawConn, err := ln.Accept()
			if err != nil {
				return
			}
			srv.connCount.Add(1)
			srv.mu.Lock()
			srv.conns = append(srv.conns, rawConn)
			srv.mu.Unlock()
			go srv.handleConn(rawConn, srvCfg)
		}
	}()
	return srv
}

func (s *testSSHServer) DropAllConns() {
	s.mu.Lock()
	conns := s.conns
	s.conns = nil
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (s *testSSHServer) handleConn(rawConn net.Conn, cfg *ssh.ServerConfig) {
	defer func() { _ = rawConn.Close() }()
	sshConn, chans, reqs, err := ssh.NewServerConn(rawConn, cfg)
	if err != nil {
		return
	}
	defer func() { _ = sshConn.Close() }()
	go ssh.DiscardRequests(reqs)

	for newChan := range chans {
		if newChan.ChannelType() != "direct-tcpip" {
			_ = newChan.Reject(ssh.UnknownChannelType, "unsupported")
			continue
		}
		var payload struct {
			DestAddr   string
			DestPort   uint32
			OriginAddr string
			OriginPort uint32
		}
		if err := ssh.Unmarshal(newChan.ExtraData(), &payload); err != nil {
			_ = newChan.Reject(ssh.ConnectionFailed, "bad payload")
			continue
		}
		dest := net.JoinHostPort(payload.DestAddr, strconv.Itoa(int(payload.DestPort)))
		upstream, err := net.DialTimeout("tcp", dest, 3*time.Second)
		if err != nil {
			_ = newChan.Reject(ssh.ConnectionFailed, err.Error())
			continue
		}
		ch, chReqs, err := newChan.Accept()
		if err != nil {
			_ = upstream.Close()
			continue
		}
		go ssh.DiscardRequests(chReqs)
		go func() {
			defer func() {
				_ = ch.Close()
				_ = upstream.Close()
			}()
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, _ = io.Copy(upstream, ch)
			}()
			go func() {
				defer wg.Done()
				_, _ = io.Copy(ch, upstream)
			}()
			wg.Wait()
		}()
	}
}

func writeSSHTestKeys(t *testing.T) (keyPath string, pubKey ssh.PublicKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("ssh.NewPublicKey: %v", err)
	}
	pemBlock, err := ssh.MarshalPrivateKey(priv, "kais-test")
	if err != nil {
		t.Fatalf("ssh.MarshalPrivateKey: %v", err)
	}
	path := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(path, pem.EncodeToMemory(pemBlock), 0o600); err != nil {
		t.Fatalf("write private key: %v", err)
	}
	return path, sshPub
}

func TestSSHDialerProxyJumpKnownHostsAndRedial(t *testing.T) {
	t.Parallel()

	keyPath, clientPub := writeSSHTestKeys(t)
	jumpSrv := startTestSSHServer(t, "ops", clientPub)
	bastionSrv := startTestSSHServer(t, "ops", clientPub)

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("via-proxyjump-ok"))
	}))
	defer backend.Close()

	khPath := filepath.Join(t.TempDir(), "known_hosts")
	khContent := knownhosts.Line([]string{knownhosts.Normalize(jumpSrv.addr)}, jumpSrv.pubKey) + "\n" +
		knownhosts.Line([]string{knownhosts.Normalize(bastionSrv.addr)}, bastionSrv.pubKey) + "\n"
	if err := os.WriteFile(khPath, []byte(khContent), 0o600); err != nil {
		t.Fatalf("write known_hosts: %v", err)
	}

	t.Run("multi-hop ProxyJump happy path and dead-pipe redial", func(t *testing.T) {
		d, err := remote.NewSSHDialer(remote.SSHDialerOptions{
			ContextName: "priv-prod",
			Config: config.SSHTransportConfig{
				JumpHosts:      []string{"ops@" + jumpSrv.addr},
				Bastion:        "ops@" + bastionSrv.addr,
				IdentityFile:   keyPath,
				KnownHostsFile: khPath,
			},
			Timeout:   5 * time.Second,
			Airgapped: true,
		})
		if err != nil {
			t.Fatalf("NewSSHDialer failed: %v", err)
		}
		defer func() { _ = d.Close() }()

		client := &http.Client{
			Transport: &http.Transport{
				DialContext:       d.DialContext,
				DisableKeepAlives: true,
			},
			Timeout: 5 * time.Second,
		}
		resp, err := client.Get(backend.URL)
		if err != nil {
			t.Fatalf("GET via ProxyJump failed: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(body) != "via-proxyjump-ok" {
			t.Fatalf("got body %q, want %q", string(body), "via-proxyjump-ok")
		}

		// Target IMDS blocked even over active SSH tunnel.
		if _, err := d.DialContext(context.Background(), "tcp", "169.254.169.254:80"); !errors.Is(err, remote.ErrSSRFBlocked) {
			t.Fatalf("expected ErrSSRFBlocked dialing IMDS over SSH, got %v", err)
		}

		beforeBastionConns := bastionSrv.connCount.Load()
		// Simulate broken pipe on bastion and jump servers.
		bastionSrv.DropAllConns()
		jumpSrv.DropAllConns()
		time.Sleep(30 * time.Millisecond)

		resp2, err := client.Get(backend.URL)
		if err != nil {
			t.Fatalf("GET after broken SSH pipe should redial and succeed, got %v", err)
		}
		body2, _ := io.ReadAll(resp2.Body)
		_ = resp2.Body.Close()
		if string(body2) != "via-proxyjump-ok" {
			t.Fatalf("redialed body = %q, want %q", string(body2), "via-proxyjump-ok")
		}
		if bastionSrv.connCount.Load() <= beforeBastionConns {
			t.Fatalf("expected bastion redial connection count to increment (before=%d, after=%d)", beforeBastionConns, bastionSrv.connCount.Load())
		}
	})

	t.Run("mandatory known_hosts rejects mismatched host key", func(t *testing.T) {
		wrongPub, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatalf("generate wrong key: %v", err)
		}
		wrongSSHPub, _ := ssh.NewPublicKey(wrongPub)
		badKH := filepath.Join(t.TempDir(), "known_hosts_bad")
		line := knownhosts.Line([]string{knownhosts.Normalize(bastionSrv.addr)}, wrongSSHPub) + "\n"
		if err := os.WriteFile(badKH, []byte(line), 0o600); err != nil {
			t.Fatalf("write bad known_hosts: %v", err)
		}
		d, err := remote.NewSSHDialer(remote.SSHDialerOptions{
			ContextName: "priv-bad",
			Config: config.SSHTransportConfig{
				Bastion:        "ops@" + bastionSrv.addr,
				IdentityFile:   keyPath,
				KnownHostsFile: badKH,
			},
			Timeout: 3 * time.Second,
		})
		if err != nil {
			t.Fatalf("NewSSHDialer setup: %v", err)
		}
		defer func() { _ = d.Close() }()

		_, err = d.DialContext(context.Background(), "tcp", strings.TrimPrefix(backend.URL, "http://"))
		if err == nil {
			t.Fatal("expected known_hosts mismatch to fail closed, got nil")
		}
	})

	t.Run("missing known_hosts and permissive 0644 identityFile fail closed", func(t *testing.T) {
		_, err := remote.NewSSHDialer(remote.SSHDialerOptions{
			ContextName: "missing-kh",
			Config: config.SSHTransportConfig{
				Bastion:        "ops@" + bastionSrv.addr,
				IdentityFile:   keyPath,
				KnownHostsFile: filepath.Join(t.TempDir(), "does-not-exist"),
			},
		})
		if err == nil {
			t.Fatal("expected missing known_hosts to fail closed")
		}

		looseKey := filepath.Join(t.TempDir(), "loose_id")
		raw, _ := os.ReadFile(keyPath)         //nolint:gosec // test fixture in t.TempDir
		_ = os.WriteFile(looseKey, raw, 0o644) //nolint:gosec // deliberately loose key permissions under test
		_, err = remote.NewSSHDialer(remote.SSHDialerOptions{
			ContextName: "loose-key",
			Config: config.SSHTransportConfig{
				Bastion:        "ops@" + bastionSrv.addr,
				IdentityFile:   looseKey,
				KnownHostsFile: khPath,
			},
		})
		if err == nil {
			t.Fatal("expected 0644 identityFile to fail closed")
		}
	})
}

func startTestSOCKS5Server(t *testing.T, wantUser, wantPass string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen socks5: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go handleTestSOCKS5Conn(c, wantUser, wantPass)
		}
	}()
	return ln.Addr().String()
}

func handleTestSOCKS5Conn(c net.Conn, wantUser, wantPass string) {
	defer func() { _ = c.Close() }()
	r := bufio.NewReader(c)

	ver, err := r.ReadByte()
	if err != nil || ver != 0x05 {
		return
	}
	nMethods, err := r.ReadByte()
	if err != nil {
		return
	}
	methods := make([]byte, nMethods)
	if _, err := io.ReadFull(r, methods); err != nil {
		return
	}

	if wantUser != "" {
		_, _ = c.Write([]byte{0x05, 0x02})
		authVer, err := r.ReadByte()
		if err != nil || authVer != 0x01 {
			return
		}
		uLen, err := r.ReadByte()
		if err != nil {
			return
		}
		uBuf := make([]byte, uLen)
		if _, err := io.ReadFull(r, uBuf); err != nil {
			return
		}
		pLen, err := r.ReadByte()
		if err != nil {
			return
		}
		pBuf := make([]byte, pLen)
		if _, err := io.ReadFull(r, pBuf); err != nil {
			return
		}
		if string(uBuf) != wantUser || string(pBuf) != wantPass {
			_, _ = c.Write([]byte{0x01, 0x01})
			return
		}
		_, _ = c.Write([]byte{0x01, 0x00})
	} else {
		_, _ = c.Write([]byte{0x05, 0x00})
	}

	hdr := make([]byte, 4)
	if _, err := io.ReadFull(r, hdr); err != nil || hdr[0] != 0x05 || hdr[1] != 0x01 {
		return
	}
	var host string
	switch hdr[3] {
	case 0x01:
		ip := make([]byte, 4)
		if _, err := io.ReadFull(r, ip); err != nil {
			return
		}
		host = net.IP(ip).String()
	case 0x03:
		l, err := r.ReadByte()
		if err != nil {
			return
		}
		dom := make([]byte, l)
		if _, err := io.ReadFull(r, dom); err != nil {
			return
		}
		host = string(dom)
	case 0x04:
		ip := make([]byte, 16)
		if _, err := io.ReadFull(r, ip); err != nil {
			return
		}
		host = net.IP(ip).String()
	default:
		return
	}
	portBuf := make([]byte, 2)
	if _, err := io.ReadFull(r, portBuf); err != nil {
		return
	}
	port := binary.BigEndian.Uint16(portBuf)

	up, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(int(port))), 3*time.Second)
	if err != nil {
		_, _ = c.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer func() { _ = up.Close() }()
	_, _ = c.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(up, r)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(c, up)
	}()
	wg.Wait()
}

func TestSOCKS5DialerEnvAuthAndGuards(t *testing.T) {
	t.Parallel()

	socksAddr := startTestSOCKS5Server(t, "sre-user", "super-secret-pass-99")
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("via-socks5-ok"))
	}))
	defer backend.Close()

	envMap := map[string]string{
		"CORP_SOCKS_USER": "sre-user",
		"CORP_SOCKS_PASS": "super-secret-pass-99",
	}

	d, err := remote.NewSOCKS5Dialer(remote.SOCKS5DialerOptions{
		ContextName: "socks-ctx",
		Config: config.SOCKS5TransportConfig{ //nolint:gosec // fake SOCKS5 test credentials
			Address:     socksAddr,
			UsernameEnv: "CORP_SOCKS_USER",
			PasswordEnv: "CORP_SOCKS_PASS",
		},
		Timeout:   5 * time.Second,
		Airgapped: true,
		LookupEnv: func(k string) string { return envMap[k] },
	})
	if err != nil {
		t.Fatalf("NewSOCKS5Dialer failed: %v", err)
	}
	defer func() { _ = d.Close() }()

	client := &http.Client{
		Transport: &http.Transport{DialContext: d.DialContext, DisableKeepAlives: true},
		Timeout:   5 * time.Second,
	}
	resp, err := client.Get(backend.URL)
	if err != nil {
		t.Fatalf("GET via SOCKS5 failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "via-socks5-ok" {
		t.Fatalf("got body %q, want %q", string(body), "via-socks5-ok")
	}

	if _, err := d.DialContext(context.Background(), "tcp", "169.254.169.254:80"); !errors.Is(err, remote.ErrSSRFBlocked) {
		t.Fatalf("expected ErrSSRFBlocked dialing IMDS via SOCKS5, got %v", err)
	}

	if _, err := d.DialContext(context.Background(), "tcp", "api.example.com:443"); err == nil {
		t.Fatal("expected external host blocked under airgapped SOCKS5")
	}

	_, err = remote.NewSOCKS5Dialer(remote.SOCKS5DialerOptions{
		ContextName: "forbidden-env",
		Config: config.SOCKS5TransportConfig{ //nolint:gosec // fake SOCKS5 test credentials
			Address:     socksAddr,
			PasswordEnv: "GEMINI_API_KEY",
		},
	})
	if err == nil {
		t.Fatal("expected forbidden env var GEMINI_API_KEY rejected for SOCKS5")
	}
}

func TestCloudTunnelAdaptersGCPAWSTailscale(t *testing.T) {
	t.Parallel()

	exePath, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("cloud-tunnel-ok"))
	}))
	t.Cleanup(backend.Close)
	backendHostPort := strings.TrimPrefix(backend.URL, "http://")

	t.Run("gcp-iap invokes direct args strips AI and AWS secrets and closes cleanly", func(t *testing.T) {
		t.Parallel()
		recFile := filepath.Join(t.TempDir(), "gcp-record.json")
		fakeEnv := []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + t.TempDir(),
			"CLOUDSDK_CORE_ACCOUNT=sre@corp.internal",
			"GEMINI_API_KEY=AIzaSyTestSecretKey00000000000000000000",
			"ANTHROPIC_API_KEY=sk-ant-secret-1234567890123456",
			"OPENAI_API_KEY=sk-proj-secret-12345678901234567890",
			"AWS_SECRET_ACCESS_KEY=aws-should-be-stripped",
			"KUBECONFIG=/tmp/should-not-leak",
			"KAIS_TEST_CLOUD_TUNNEL_HELPER=1",
			"KAIS_TEST_HELPER_RECORD=" + recFile,
			"KAIS_TEST_HELPER_BACKEND=" + backendHostPort,
		}
		d, err := remote.NewGCPIAPDialer(config.GCPIAPConfig{
			Project:    "prod-k8s-12345",
			Zone:       "us-central1-a",
			Instance:   "gke-bastion-01",
			RemotePort: 8888,
		}, remote.CloudTunnelOptions{
			ContextName: "iap-prod",
			Timeout:     5 * time.Second,
			Binary:      exePath,
			ExtraArgs:   []string{"-test.run=^TestCloudTunnelHelperProcess$", "--"},
			Environ:     func() []string { return fakeEnv },
		})
		if err != nil {
			t.Fatalf("NewGCPIAPDialer: %v", err)
		}
		defer func() { _ = d.Close() }()

		client := &http.Client{
			Transport: &http.Transport{DialContext: d.DialContext, DisableKeepAlives: true},
			Timeout:   5 * time.Second,
		}
		resp, err := client.Get("http://10.0.0.10:8888/healthz")
		if err != nil {
			t.Fatalf("GET through gcp-iap tunnel failed: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(body) != "cloud-tunnel-ok" {
			t.Fatalf("got body %q, want cloud-tunnel-ok", string(body))
		}

		rawRec, err := os.ReadFile(recFile) //nolint:gosec // test fixture in t.TempDir
		if err != nil {
			t.Fatalf("read helper record: %v", err)
		}
		var rec struct {
			Args []string `json:"args"`
			Env  []string `json:"env"`
		}
		if err := json.Unmarshal(rawRec, &rec); err != nil {
			t.Fatalf("unmarshal record: %v", err)
		}
		joinedArgs := strings.Join(rec.Args, " ")
		for _, want := range []string{"compute", "start-iap-tunnel", "gke-bastion-01", "8888", "--project=prod-k8s-12345", "--zone=us-central1-a", "--local-host-port=127.0.0.1:"} {
			if !strings.Contains(joinedArgs, want) {
				t.Errorf("gcp-iap args %q missing %q", joinedArgs, want)
			}
		}
		envText := strings.Join(rec.Env, "\n")
		for _, forbidden := range []string{"GEMINI_API_KEY=", "ANTHROPIC_API_KEY=", "OPENAI_API_KEY=", "AWS_SECRET_ACCESS_KEY=", "KUBECONFIG="} {
			if strings.Contains(envText, forbidden) {
				t.Errorf("gcp-iap subprocess inherited forbidden env %q", forbidden)
			}
		}
		if !strings.Contains(envText, "CLOUDSDK_CORE_ACCOUNT=sre@corp.internal") {
			t.Errorf("expected CLOUDSDK_CORE_ACCOUNT preserved for gcloud")
		}
		if err := d.Close(); err != nil {
			t.Fatalf("Close gcp-iap dialer: %v", err)
		}
	})

	t.Run("aws-ssm invokes direct args strips AI and GCP secrets", func(t *testing.T) {
		t.Parallel()
		recFile := filepath.Join(t.TempDir(), "aws-record.json")
		fakeEnv := []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + t.TempDir(),
			"AWS_REGION=us-east-1",
			"GEMINI_API_KEY=AIzaSyTestSecretKey00000000000000000000",
			"GOOGLE_APPLICATION_CREDENTIALS=/tmp/gcp.json",
			"CLOUDSDK_CORE_PROJECT=strip-me",
			"KAIS_TEST_CLOUD_TUNNEL_HELPER=1",
			"KAIS_TEST_HELPER_RECORD=" + recFile,
			"KAIS_TEST_HELPER_BACKEND=" + backendHostPort,
		}
		d, err := remote.NewAWSSSMDialer(config.AWSSSMConfig{
			Target:     "i-0123456789abcdef0",
			RemoteHost: "10.20.30.40",
			RemotePort: 443,
			Region:     "us-east-1",
			Profile:    "prod_sre",
		}, remote.CloudTunnelOptions{
			ContextName: "ssm-prod",
			Timeout:     5 * time.Second,
			Binary:      exePath,
			ExtraArgs:   []string{"-test.run=^TestCloudTunnelHelperProcess$", "--"},
			Environ:     func() []string { return fakeEnv },
		})
		if err != nil {
			t.Fatalf("NewAWSSSMDialer: %v", err)
		}
		defer func() { _ = d.Close() }()

		client := &http.Client{
			Transport: &http.Transport{DialContext: d.DialContext, DisableKeepAlives: true},
			Timeout:   5 * time.Second,
		}
		resp, err := client.Get("http://10.20.30.40:443/healthz")
		if err != nil {
			t.Fatalf("GET through aws-ssm tunnel failed: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(body) != "cloud-tunnel-ok" {
			t.Fatalf("got body %q, want cloud-tunnel-ok", string(body))
		}

		rawRec, err := os.ReadFile(recFile) //nolint:gosec // test fixture in t.TempDir
		if err != nil {
			t.Fatalf("read helper record: %v", err)
		}
		var rec struct {
			Args []string `json:"args"`
			Env  []string `json:"env"`
		}
		_ = json.Unmarshal(rawRec, &rec)
		joinedArgs := strings.Join(rec.Args, " ")
		for _, want := range []string{"ssm", "start-session", "--target", "i-0123456789abcdef0", "AWS-StartPortForwardingSessionToRemoteHost", "host=10.20.30.40,portNumber=443,localPortNumber=", "--region", "us-east-1", "--profile", "prod_sre"} {
			if !strings.Contains(joinedArgs, want) {
				t.Errorf("aws-ssm args %q missing %q", joinedArgs, want)
			}
		}
		envText := strings.Join(rec.Env, "\n")
		for _, forbidden := range []string{"GEMINI_API_KEY=", "GOOGLE_APPLICATION_CREDENTIALS=", "CLOUDSDK_CORE_PROJECT="} {
			if strings.Contains(envText, forbidden) {
				t.Errorf("aws-ssm subprocess inherited forbidden env %q", forbidden)
			}
		}
		if !strings.Contains(envText, "AWS_REGION=us-east-1") {
			t.Errorf("expected AWS_REGION preserved for aws CLI")
		}
	})

	t.Run("flag injection IMDS and airgap fail closed before spawning subprocess", func(t *testing.T) {
		t.Parallel()
		_, err := remote.NewGCPIAPDialer(config.GCPIAPConfig{
			Project: "prod-k8s-12345", Zone: "us-central1-a", Instance: "--evil", RemotePort: 443,
		}, remote.CloudTunnelOptions{})
		if err == nil {
			t.Error("expected flag-injected gcpIAP.instance rejected")
		}

		_, err = remote.NewAWSSSMDialer(config.AWSSSMConfig{
			Target: "i-0123456789abcdef0", RemoteHost: "169.254.169.254", RemotePort: 80,
		}, remote.CloudTunnelOptions{})
		if err == nil {
			t.Error("expected IMDS awsSSM.remoteHost rejected")
		}

		_, err = remote.NewAWSSSMDialer(config.AWSSSMConfig{
			Target: "i-0123456789abcdef0", RemoteHost: "10.0.0.1,portNumber=22", RemotePort: 443,
		}, remote.CloudTunnelOptions{})
		if err == nil {
			t.Error("expected parameter-injected awsSSM.remoteHost rejected")
		}

		_, err = remote.NewGCPIAPDialer(config.GCPIAPConfig{
			Project: "prod-k8s-12345", Zone: "us-central1-a", Instance: "bastion-1", RemotePort: 443,
		}, remote.CloudTunnelOptions{Airgapped: true})
		var agErr *config.AirgappedViolationError
		if !errors.As(err, &agErr) {
			t.Errorf("expected AirgappedViolationError for gcp-iap under --airgapped, got %T (%v)", err, err)
		}

		_, err = remote.NewAWSSSMDialer(config.AWSSSMConfig{
			Target: "i-0123456789abcdef0", RemoteHost: "10.0.0.1", RemotePort: 443,
		}, remote.CloudTunnelOptions{Airgapped: true})
		if !errors.As(err, &agErr) {
			t.Errorf("expected AirgappedViolationError for aws-ssm under --airgapped, got %T (%v)", err, err)
		}
	})

	t.Run("hanging tunnel times out cleanly and failed tunnel scrubs stderr", func(t *testing.T) {
		t.Parallel()
		dFail, err := remote.NewGCPIAPDialer(config.GCPIAPConfig{
			Project: "prod-k8s-12345", Zone: "us-central1-a", Instance: "bastion-1", RemotePort: 443,
		}, remote.CloudTunnelOptions{
			Timeout:   2 * time.Second,
			Binary:    exePath,
			ExtraArgs: []string{"-test.run=^TestCloudTunnelHelperProcess$", "--"},
			Environ: func() []string {
				return []string{
					"PATH=" + os.Getenv("PATH"),
					"KAIS_TEST_CLOUD_TUNNEL_HELPER=1",
					"KAIS_TEST_HELPER_MODE=fail",
				}
			},
			Scrubber: redact.DefaultScrubber(),
		})
		if err != nil {
			t.Fatalf("NewGCPIAPDialer: %v", err)
		}
		defer func() { _ = dFail.Close() }()
		_, err = dFail.DialContext(context.Background(), "tcp", "10.0.0.1:443")
		if err == nil {
			t.Fatal("expected failed tunnel error")
		}
		if strings.Contains(err.Error(), "sig1234567890") {
			t.Fatalf("tunnel stderr error leaked unredacted JWT: %v", err)
		}

		dHang, err := remote.NewGCPIAPDialer(config.GCPIAPConfig{
			Project: "prod-k8s-12345", Zone: "us-central1-a", Instance: "bastion-1", RemotePort: 443,
		}, remote.CloudTunnelOptions{
			Timeout:           250 * time.Millisecond,
			ReadyPollInterval: 20 * time.Millisecond,
			Binary:            exePath,
			ExtraArgs:         []string{"-test.run=^TestCloudTunnelHelperProcess$", "--"},
			Environ: func() []string {
				return []string{
					"PATH=" + os.Getenv("PATH"),
					"KAIS_TEST_CLOUD_TUNNEL_HELPER=1",
					"KAIS_TEST_HELPER_MODE=hang",
				}
			},
		})
		if err != nil {
			t.Fatalf("NewGCPIAPDialer hang: %v", err)
		}
		defer func() { _ = dHang.Close() }()
		_, err = dHang.DialContext(context.Background(), "tcp", "10.0.0.1:443")
		if err == nil {
			t.Fatal("expected timeout error from hanging tunnel")
		}
	})

	t.Run("tailscale enforces loopback-only SOCKS5", func(t *testing.T) {
		t.Parallel()
		_, err := remote.NewTailscaleDialer(config.TailscaleConfig{SOCKS5Addr: "10.20.30.40:1055"}, remote.SOCKS5DialerOptions{})
		if err == nil {
			t.Fatal("expected non-loopback tailscale socks5Addr rejected")
		}

		tsAddr := startTestSOCKS5Server(t, "", "")
		d, err := remote.NewTailscaleDialer(config.TailscaleConfig{SOCKS5Addr: tsAddr}, remote.SOCKS5DialerOptions{
			Airgapped: true,
			Timeout:   5 * time.Second,
		})
		if err != nil {
			t.Fatalf("NewTailscaleDialer loopback failed: %v", err)
		}
		defer func() { _ = d.Close() }()

		client := &http.Client{
			Transport: &http.Transport{DialContext: d.DialContext, DisableKeepAlives: true},
			Timeout:   5 * time.Second,
		}
		resp, err := client.Get(backend.URL)
		if err != nil {
			t.Fatalf("GET via tailscale SOCKS5 failed: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(body) != "cloud-tunnel-ok" {
			t.Fatalf("got body %q, want cloud-tunnel-ok", string(body))
		}
	})
}

func serveFakeK8sExecWebSocket(w http.ResponseWriter, r *http.Request, output string) {
	upgrader := gwebsocket.Upgrader{
		Subprotocols: []string{"v5.channel.k8s.io"},
		CheckOrigin:  func(*http.Request) bool { return true },
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	// Channel 1 = stdout in Kubernetes v5.channel.k8s.io WebSocket framing.
	_ = conn.WriteMessage(gwebsocket.BinaryMessage, append([]byte{1}, []byte(output)...))
	// Channel 3 = error/status stream with empty payload signals exit 0 cleanly.
	_ = conn.WriteMessage(gwebsocket.BinaryMessage, []byte{3})
	_ = conn.WriteMessage(gwebsocket.CloseMessage, gwebsocket.FormatCloseMessage(gwebsocket.CloseNormalClosure, ""))
}

func serveFakeK8sExecSPDY(w http.ResponseWriter, r *http.Request, output string) {
	if _, err := httpstream.Handshake(r, w, []string{"v4.channel.k8s.io", "v3.channel.k8s.io", "v2.channel.k8s.io", "channel.k8s.io"}); err != nil {
		return
	}
	upgrader := streamspdy.NewResponseUpgrader()
	streamCh := make(chan httpstream.Stream, 8)
	conn := upgrader.UpgradeResponse(w, r, func(s httpstream.Stream, replySent <-chan struct{}) error {
		go func() {
			<-replySent
			streamCh <- s
		}()
		return nil
	})
	if conn == nil {
		return
	}
	defer func() { _ = conn.Close() }()

	var stdoutStream, errStream httpstream.Stream
	deadline := time.After(3 * time.Second)
	for stdoutStream == nil || errStream == nil {
		select {
		case s := <-streamCh:
			switch s.Headers().Get(corev1.StreamType) {
			case corev1.StreamTypeStdout:
				stdoutStream = s
			case corev1.StreamTypeError:
				errStream = s
			}
		case <-deadline:
			return
		}
	}
	_, _ = stdoutStream.Write([]byte(output))
	_ = stdoutStream.Close()
	_, _ = errStream.Write([]byte(`{"metadata":{},"status":"Success"}`))
	_ = errStream.Close()
	select {
	case <-conn.CloseChan():
	case <-time.After(2 * time.Second):
	}
}

func TestRemoteExecutorWebSocketAndSPDYFallback(t *testing.T) {
	t.Parallel()

	t.Run("WebSocket primary succeeds and audits scrubbed metadata under propose", func(t *testing.T) {
		t.Parallel()
		var gotPath, gotQuery string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotQuery = r.URL.RawQuery
			serveFakeK8sExecWebSocket(w, r, "hello-from-ws\n")
		}))
		defer srv.Close()

		auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
		gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(auditPath))
		mgr := remote.NewManagerWithResolver(
			func(string) (*rest.Config, error) { return &rest.Config{Host: srv.URL}, nil },
			config.RemoteConfig{},
			false,
			gate,
			redact.DefaultScrubber(),
		)
		defer mgr.CloseAll()

		var stdout bytes.Buffer
		err := mgr.Exec(context.Background(), engine.ExecRequest{
			ContextName: "staging",
			Namespace:   "prod",
			Pod:         "api-0",
			Container:   "app",
			Command:     []string{"env", "token=supersecretvalue12345"},
		}, engine.TTYStreams{Stdout: &stdout})
		if err != nil {
			t.Fatalf("Exec over WebSocket failed: %v", err)
		}
		if stdout.String() != "hello-from-ws\n" {
			t.Fatalf("stdout = %q, want %q", stdout.String(), "hello-from-ws\n")
		}
		if gotPath != "/api/v1/namespaces/prod/pods/api-0/exec" {
			t.Fatalf("path = %q", gotPath)
		}
		if !strings.Contains(gotQuery, "container=app") {
			t.Fatalf("query missing container=app: %q", gotQuery)
		}

		records, err := gate.Store().List()
		if err != nil || len(records) != 1 {
			t.Fatalf("expected 1 audit record, got %d (err=%v)", len(records), err)
		}
		if records[0].Action != "exec" || records[0].Decision != "session-started" {
			t.Fatalf("unexpected audit record: %+v", records[0])
		}
		if strings.Contains(records[0].Error, "supersecretvalue12345") {
			t.Fatalf("audit leaked secret command arg: %+v", records[0])
		}
	})

	t.Run("WebSocket 426 rejection transparently falls back to SPDY", func(t *testing.T) {
		t.Parallel()
		var wsAttempts, spdyAttempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
				wsAttempts.Add(1)
				http.Error(w, "websocket not supported by proxy", http.StatusUpgradeRequired)
				return
			}
			spdyAttempts.Add(1)
			serveFakeK8sExecSPDY(w, r, "hello-from-spdy-fallback\n")
		}))
		defer srv.Close()

		var stdout bytes.Buffer
		err := remote.ExecWithRESTConfig(context.Background(), &rest.Config{Host: srv.URL}, engine.ExecRequest{
			Namespace: "prod",
			Pod:       "api-0",
			Command:   []string{"/bin/sh", "-c", "echo hi"},
		}, engine.TTYStreams{Stdout: &stdout}, redact.DefaultScrubber())
		if err != nil {
			t.Fatalf("Exec SPDY fallback failed: %v", err)
		}
		if wsAttempts.Load() != 1 || spdyAttempts.Load() != 1 {
			t.Fatalf("expected 1 WS attempt + 1 SPDY fallback, got ws=%d spdy=%d", wsAttempts.Load(), spdyAttempts.Load())
		}
		if stdout.String() != "hello-from-spdy-fallback\n" {
			t.Fatalf("stdout = %q, want %q", stdout.String(), "hello-from-spdy-fallback\n")
		}
	})

	t.Run("observe and readonly fail closed with zero API calls and denied audit", func(t *testing.T) {
		t.Parallel()
		var apiCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			apiCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		auditPath := filepath.Join(t.TempDir(), "audit-denied.jsonl")
		gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, policy.NewAuditStore(auditPath))
		mgr := remote.NewManagerWithResolver(
			func(string) (*rest.Config, error) { return &rest.Config{Host: srv.URL}, nil },
			config.RemoteConfig{},
			false,
			gate,
			redact.DefaultScrubber(),
		)
		defer mgr.CloseAll()

		err := mgr.Exec(context.Background(), engine.ExecRequest{
			ContextName: "prod",
			Namespace:   "prod",
			Pod:         "api-0",
		}, engine.TTYStreams{})
		var denied *policy.DeniedError
		if !errors.As(err, &denied) {
			t.Fatalf("expected *policy.DeniedError in observe mode, got %T (%v)", err, err)
		}
		if apiCalls.Load() != 0 {
			t.Fatalf("expected 0 API calls when policy denied, got %d", apiCalls.Load())
		}
		records, err := gate.Store().List()
		if err != nil || len(records) != 1 || records[0].Decision != "denied" {
			t.Fatalf("expected 1 denied audit record, got %+v (err=%v)", records, err)
		}
	})
}

func TestRemoteExecutorDebugEphemeralContainer(t *testing.T) {
	t.Parallel()

	t.Run("patches restricted ephemeral container waits for Running and attaches", func(t *testing.T) {
		t.Parallel()
		var patchedEC corev1.EphemeralContainer
		var pollCount atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/ephemeralcontainers"):
				if ct := r.Header.Get("Content-Type"); ct != "application/strategic-merge-patch+json" {
					t.Errorf("unexpected Content-Type %q", ct)
				}
				var body struct {
					Spec struct {
						EphemeralContainers []corev1.EphemeralContainer `json:"ephemeralContainers"`
					} `json:"spec"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				if len(body.Spec.EphemeralContainers) != 1 {
					http.Error(w, "expected 1 ephemeral container", http.StatusBadRequest)
					return
				}
				patchedEC = body.Spec.EphemeralContainers[0]
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"kind":"Pod"}`))
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods/distroless-0"):
				n := pollCount.Add(1)
				pod := corev1.Pod{}
				if n >= 2 {
					pod.Status.EphemeralContainerStatuses = []corev1.ContainerStatus{
						{
							Name:  patchedEC.Name,
							State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
						},
					}
				} else {
					pod.Status.EphemeralContainerStatuses = []corev1.ContainerStatus{
						{
							Name:  patchedEC.Name,
							State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}},
						},
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(pod)
			case strings.HasSuffix(r.URL.Path, "/attach"):
				serveFakeK8sExecWebSocket(w, r, "attached-to-debug-shell\n")
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		var stdout bytes.Buffer
		ecName, err := remote.DebugWithRESTConfig(context.Background(), &rest.Config{Host: srv.URL}, engine.DebugRequest{
			Namespace:       "prod",
			Pod:             "distroless-0",
			TargetContainer: "app",
			Image:           "busybox:1.36",
			Profile:         "restricted",
		}, engine.TTYStreams{Stdout: &stdout}, remote.DebugOptions{
			ReadyTimeout: 5 * time.Second,
			PollInterval: 15 * time.Millisecond,
			Scrubber:     redact.DefaultScrubber(),
		})
		if err != nil {
			t.Fatalf("DebugWithRESTConfig failed: %v", err)
		}
		if ecName == "" || ecName != patchedEC.Name {
			t.Fatalf("ephemeralName = %q, patched = %q", ecName, patchedEC.Name)
		}
		if patchedEC.TargetContainerName != "app" || patchedEC.Image != "busybox:1.36" {
			t.Fatalf("unexpected patched EC: %+v", patchedEC)
		}
		if patchedEC.SecurityContext == nil || patchedEC.SecurityContext.RunAsNonRoot == nil || !*patchedEC.SecurityContext.RunAsNonRoot {
			t.Fatalf("restricted profile must set RunAsNonRoot=true: %+v", patchedEC.SecurityContext)
		}
		if patchedEC.SecurityContext.Privileged == nil || *patchedEC.SecurityContext.Privileged {
			t.Fatalf("restricted profile must set Privileged=false")
		}
		if stdout.String() != "attached-to-debug-shell\n" {
			t.Fatalf("stdout = %q, want attached-to-debug-shell", stdout.String())
		}
	})

	t.Run("fast-fails immediately on ImagePullBackOff without waiting full timeout", func(t *testing.T) {
		t.Parallel()
		var ecName string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodPatch:
				var body struct {
					Spec struct {
						EphemeralContainers []corev1.EphemeralContainer `json:"ephemeralContainers"`
					} `json:"spec"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				ecName = body.Spec.EphemeralContainers[0].Name
				_, _ = w.Write([]byte(`{}`))
			case http.MethodGet:
				pod := corev1.Pod{
					Status: corev1.PodStatus{
						EphemeralContainerStatuses: []corev1.ContainerStatus{
							{
								Name: ecName,
								State: corev1.ContainerState{
									Waiting: &corev1.ContainerStateWaiting{
										Reason:  "ImagePullBackOff",
										Message: "Back-off pulling image bad/img:latest",
									},
								},
							},
						},
					},
				}
				_ = json.NewEncoder(w).Encode(pod)
			}
		}))
		defer srv.Close()

		start := time.Now()
		_, err := remote.DebugWithRESTConfig(context.Background(), &rest.Config{Host: srv.URL}, engine.DebugRequest{
			Namespace: "prod",
			Pod:       "api-0",
			Image:     "bad/img:latest",
			Profile:   "netadmin",
		}, engine.TTYStreams{}, remote.DebugOptions{
			ReadyTimeout: 20 * time.Second,
			PollInterval: 10 * time.Millisecond,
		})
		if err == nil || !strings.Contains(err.Error(), "ImagePullBackOff") {
			t.Fatalf("expected fast-fail ImagePullBackOff error, got %v", err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("expected fast-fail < 2s, took %v", elapsed)
		}
	})

	t.Run("rejects malformed image ref and unsupported profile with zero API calls", func(t *testing.T) {
		t.Parallel()
		_, err := remote.DebugWithRESTConfig(context.Background(), &rest.Config{Host: "http://127.0.0.1:1"}, engine.DebugRequest{
			Namespace: "prod",
			Pod:       "api-0",
			Image:     "bad image;id",
		}, engine.TTYStreams{}, remote.DebugOptions{})
		if err == nil {
			t.Fatal("expected malformed image rejected")
		}

		_, err = remote.DebugWithRESTConfig(context.Background(), &rest.Config{Host: "http://127.0.0.1:1"}, engine.DebugRequest{
			Namespace: "prod",
			Pod:       "api-0",
			Image:     "busybox:1.36",
			Profile:   "privileged-root",
		}, engine.TTYStreams{}, remote.DebugOptions{})
		if err == nil {
			t.Fatal("expected unsupported profile rejected")
		}
	})

	t.Run("netadmin general profiles 404 unsupported cluster and observe denial", func(t *testing.T) {
		t.Parallel()
		for _, prof := range []string{"general", "netadmin"} {
			var patched corev1.EphemeralContainer
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPatch:
					var body struct {
						Spec struct {
							EphemeralContainers []corev1.EphemeralContainer `json:"ephemeralContainers"`
						} `json:"spec"`
					}
					_ = json.NewDecoder(r.Body).Decode(&body)
					patched = body.Spec.EphemeralContainers[0]
					_, _ = w.Write([]byte(`{}`))
				case r.Method == http.MethodGet && !strings.HasSuffix(r.URL.Path, "/attach"):
					pod := corev1.Pod{
						Status: corev1.PodStatus{
							EphemeralContainerStatuses: []corev1.ContainerStatus{
								{Name: patched.Name, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
							},
						},
					}
					_ = json.NewEncoder(w).Encode(pod)
				case strings.HasSuffix(r.URL.Path, "/attach"):
					serveFakeK8sExecWebSocket(w, r, "ok")
				}
			}))
			_, err := remote.DebugWithRESTConfig(context.Background(), &rest.Config{Host: srv.URL}, engine.DebugRequest{
				Namespace: "prod",
				Pod:       "api-0",
				Profile:   prof,
			}, engine.TTYStreams{Stdout: io.Discard}, remote.DebugOptions{
				ReadyTimeout: 3 * time.Second,
				PollInterval: 10 * time.Millisecond,
			})
			srv.Close()
			if err != nil {
				t.Fatalf("Debug profile=%s failed: %v", prof, err)
			}
			if patched.SecurityContext == nil || patched.SecurityContext.Privileged == nil || *patched.SecurityContext.Privileged {
				t.Fatalf("profile=%s must never be privileged", prof)
			}
			if prof == "netadmin" {
				if patched.SecurityContext.Capabilities == nil || len(patched.SecurityContext.Capabilities.Add) != 2 {
					t.Fatalf("netadmin profile expected NET_ADMIN+NET_RAW caps, got %+v", patched.SecurityContext.Capabilities)
				}
			}
		}

		// 404 unsupported ephemeralcontainers returns clear error.
		srv404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "the server could not find the requested resource", http.StatusNotFound)
		}))
		defer srv404.Close()
		_, err := remote.DebugWithRESTConfig(context.Background(), &rest.Config{Host: srv404.URL}, engine.DebugRequest{
			Namespace: "prod",
			Pod:       "api-0",
		}, engine.TTYStreams{}, remote.DebugOptions{})
		if err == nil || !strings.Contains(err.Error(), "unsupported") {
			t.Fatalf("expected unsupported-subresource diagnostic on 404, got %v", err)
		}

		// Observe mode fails closed on Manager.Debug with 0 API calls.
		gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, nil)
		mgr := remote.NewManagerWithResolver(
			func(string) (*rest.Config, error) { return &rest.Config{Host: srv404.URL}, nil },
			config.RemoteConfig{},
			false,
			gate,
			redact.DefaultScrubber(),
		)
		defer mgr.CloseAll()
		_, err = mgr.Debug(context.Background(), engine.DebugRequest{
			ContextName: "prod",
			Namespace:   "prod",
			Pod:         "api-0",
		}, engine.TTYStreams{})
		var denied *policy.DeniedError
		if !errors.As(err, &denied) {
			t.Fatalf("expected *policy.DeniedError on Manager.Debug in observe mode, got %T (%v)", err, err)
		}
	})
}

func TestPortForwardManagerLoopbackAndEvictionReconnect(t *testing.T) {
	t.Parallel()

	t.Run("rejects non-loopback bind addresses and out-of-range ports", func(t *testing.T) {
		t.Parallel()
		sup := remote.NewPortForwardSupervisor(remote.PortForwardSupervisorOptions{
			ConfigResolver: func(string) (*rest.Config, error) {
				return &rest.Config{Host: "http://127.0.0.1:1"}, nil
			},
		})
		defer sup.CloseAll()

		badReqs := []engine.PortForwardRequest{
			{ContextName: "c", Namespace: "prod", TargetKind: "pods", TargetName: "api-0", BindAddress: "0.0.0.0", LocalPort: 18080, RemotePort: 8080},
			{ContextName: "c", Namespace: "prod", TargetKind: "pods", TargetName: "api-0", BindAddress: "::", LocalPort: 18080, RemotePort: 8080},
			{ContextName: "c", Namespace: "prod", TargetKind: "pods", TargetName: "api-0", BindAddress: "10.0.0.1", LocalPort: 18080, RemotePort: 8080},
			{ContextName: "c", Namespace: "prod", TargetKind: "pods", TargetName: "api-0", LocalPort: -1, RemotePort: 8080},
			{ContextName: "c", Namespace: "prod", TargetKind: "pods", TargetName: "api-0", LocalPort: 70000, RemotePort: 8080},
			{ContextName: "c", Namespace: "prod", TargetKind: "pods", TargetName: "api-0", LocalPort: 18080, RemotePort: 0},
			{ContextName: "c", Namespace: "prod", TargetKind: "pods", TargetName: "api-0", LocalPort: 18080, RemotePort: 70000},
			{ContextName: "c", Namespace: "prod", TargetKind: "deployments", TargetName: "api", LocalPort: 18080, RemotePort: 8080},
		}
		for _, req := range badReqs {
			if _, err := sup.Start(context.Background(), req); err == nil {
				t.Errorf("expected error for invalid PortForwardRequest %+v", req)
			}
		}
	})

	t.Run("service resolution loopback bind port conflict and eviction reconnect", func(t *testing.T) {
		t.Parallel()

		var activePod atomic.Value
		activePod.Store("metrics-0")

		var connMu sync.Mutex
		var activePFConns []httpstream.Connection

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasPrefix(r.URL.Path, "/apis/discovery.k8s.io/v1/namespaces/prod/endpointslices"):
				podName, _ := activePod.Load().(string)
				ready := true
				resp := map[string]any{
					"items": []map[string]any{
						{
							"endpoints": []map[string]any{
								{
									"conditions": map[string]any{"ready": ready},
									"targetRef":  map[string]any{"kind": "Pod", "name": podName, "namespace": "prod"},
								},
							},
							"ports": []map[string]any{
								{"name": "http", "port": 8080},
							},
						},
					},
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(resp)

			case strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/prod/services/metrics-svc"):
				svc := map[string]any{
					"spec": map[string]any{
						"ports": []map[string]any{
							{"name": "http", "port": 8080, "targetPort": 8080},
						},
					},
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(svc)

			case strings.HasSuffix(r.URL.Path, "/portforward"):
				// Force SPDY fallback path cleanly so real SPDY portforward streams work end-to-end.
				if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
					http.Error(w, "use spdy", http.StatusUpgradeRequired)
					return
				}
				if _, err := httpstream.Handshake(r, w, []string{"portforward.k8s.io"}); err != nil {
					return
				}
				// Extract pod name from /api/v1/namespaces/prod/pods/<pod>/portforward
				parts := strings.Split(r.URL.Path, "/")
				podName := parts[len(parts)-2]

				upgrader := streamspdy.NewResponseUpgrader()
				var streamMu sync.Mutex
				errStreams := map[string]httpstream.Stream{}
				conn := upgrader.UpgradeResponse(w, r, func(s httpstream.Stream, replySent <-chan struct{}) error {
					reqID := s.Headers().Get(corev1.PortForwardRequestIDHeader)
					stType := s.Headers().Get(corev1.StreamType)
					if stType == corev1.StreamTypeError {
						streamMu.Lock()
						errStreams[reqID] = s
						streamMu.Unlock()
						return nil
					}
					if stType == corev1.StreamTypeData {
						go func() {
							<-replySent
							defer func() {
								_ = s.Close()
								streamMu.Lock()
								if es := errStreams[reqID]; es != nil {
									_ = es.Close()
									delete(errStreams, reqID)
								}
								streamMu.Unlock()
							}()
							_, _ = s.Write([]byte("pod:" + podName))
						}()
					}
					return nil
				})
				if conn == nil {
					return
				}
				connMu.Lock()
				activePFConns = append(activePFConns, conn)
				connMu.Unlock()
				<-conn.CloseChan()

			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		sup := remote.NewPortForwardSupervisor(remote.PortForwardSupervisorOptions{
			ConfigResolver: func(string) (*rest.Config, error) { return &rest.Config{Host: srv.URL}, nil },
			StartTimeout:   5 * time.Second,
			MinBackoff:     25 * time.Millisecond,
			MaxBackoff:     100 * time.Millisecond,
			Scrubber:       redact.DefaultScrubber(),
		})
		defer sup.CloseAll()

		// Test local port already in use returns immediate error without reconnect loop.
		occupiedLn, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("occupy port: %v", err)
		}
		occupiedPort := occupiedLn.Addr().(*net.TCPAddr).Port
		_, err = sup.Start(context.Background(), engine.PortForwardRequest{
			ContextName: "prod",
			Namespace:   "prod",
			TargetKind:  "services",
			TargetName:  "metrics-svc",
			LocalPort:   occupiedPort,
			RemotePort:  8080,
		})
		_ = occupiedLn.Close()
		if err == nil {
			t.Fatal("expected immediate bind error when local port is already in use")
		}
		if got := sup.List("prod"); len(got) != 0 {
			t.Fatalf("expected 0 active tunnels after port conflict, got %d", len(got))
		}

		// Start real loopback Service port-forward (ephemeral port on 127.0.0.1).
		info, err := sup.Start(context.Background(), engine.PortForwardRequest{
			ContextName: "prod",
			Namespace:   "prod",
			TargetKind:  "services",
			TargetName:  "metrics-svc",
			LocalPort:   0,
			RemotePort:  8080,
		})
		if err != nil {
			t.Fatalf("Start service PF failed: %v", err)
		}
		if !strings.HasPrefix(info.LocalAddr, "127.0.0.1:") {
			t.Fatalf("LocalAddr = %q, want 127.0.0.1:<port>", info.LocalAddr)
		}
		if info.ResolvedPod != "metrics-0" || info.Status != "Active" {
			t.Fatalf("unexpected initial PF info: %+v", info)
		}

		// Verify TCP traffic flows through 127.0.0.1:<port> to metrics-0.
		c1, err := net.DialTimeout("tcp", info.LocalAddr, 2*time.Second)
		if err != nil {
			t.Fatalf("dial local PF %s: %v", info.LocalAddr, err)
		}
		got1, _ := io.ReadAll(c1)
		_ = c1.Close()
		if string(got1) != "pod:metrics-0" {
			t.Fatalf("initial PF response = %q, want pod:metrics-0", string(got1))
		}

		// Simulate eviction: EndpointSlices switches to metrics-1 and server closes metrics-0 PF stream.
		activePod.Store("metrics-1")
		connMu.Lock()
		for _, c := range activePFConns {
			_ = c.Close()
		}
		activePFConns = nil
		connMu.Unlock()

		// Wait for supervisor to reconnect on the EXACT SAME LocalAddr to metrics-1.
		deadline := time.Now().Add(4 * time.Second)
		var updated engine.PortForwardInfo
		for time.Now().Before(deadline) {
			list := sup.List("prod")
			if len(list) == 1 && list[0].Status == "Active" && list[0].ResolvedPod == "metrics-1" && list[0].Reconnects >= 1 {
				updated = list[0]
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if updated.ResolvedPod != "metrics-1" || updated.Reconnects < 1 {
			t.Fatalf("expected reconnect to metrics-1 with Reconnects>=1, got %+v", sup.List("prod"))
		}
		if updated.LocalAddr != info.LocalAddr {
			t.Fatalf("LocalAddr changed across reconnect: before=%q after=%q", info.LocalAddr, updated.LocalAddr)
		}

		c2, err := net.DialTimeout("tcp", updated.LocalAddr, 2*time.Second)
		if err != nil {
			t.Fatalf("dial reconnected PF %s: %v", updated.LocalAddr, err)
		}
		got2, _ := io.ReadAll(c2)
		_ = c2.Close()
		if string(got2) != "pod:metrics-1" {
			t.Fatalf("reconnected PF response = %q, want pod:metrics-1", string(got2))
		}

		sup.CloseContext("prod")
		if got := sup.List("prod"); len(got) != 0 {
			t.Fatalf("expected 0 tunnels after CloseContext, got %d", len(got))
		}
	})
}

func TestManagerKubeconfigResolutionDialHookAndLifecycle(t *testing.T) {
	t.Parallel()

	socksAddr := startTestSOCKS5Server(t, "", "")
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/exec") {
			serveFakeK8sExecWebSocket(w, r, "manager-exec-ok")
			return
		}
		_, _ = w.Write([]byte("manager-http-ok"))
	}))
	defer backend.Close()

	kcPath := filepath.Join(t.TempDir(), "kubeconfig")
	kcYAML := fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: ctx-direct
clusters:
- name: local
  cluster:
    server: %s
users:
- name: tester
  user:
    token: test-token
contexts:
- name: ctx-direct
  context:
    cluster: local
    user: tester
- name: ctx-socks
  context:
    cluster: local
    user: tester
`, backend.URL)
	if err := os.WriteFile(kcPath, []byte(kcYAML), 0o600); err != nil {
		t.Fatalf("write kubeconfig: %v", err)
	}

	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, nil)
	mgr := remote.NewManager(kcPath, config.RemoteConfig{
		DefaultDebugImage: "busybox:1.36",
		Contexts: map[string]config.RemoteContextConfig{
			"ctx-socks": {
				Transport:      config.RemoteTransportSOCKS5,
				TimeoutSeconds: 5,
				SOCKS5:         &config.SOCKS5TransportConfig{Address: socksAddr},
			},
		},
	}, false, gate, redact.DefaultScrubber())
	defer mgr.CloseAll()

	// Interface assertions via getters as documented in Spec S3.
	if mgr.RemoteExecutor() == nil || mgr.PortForwardManager() == nil {
		t.Fatal("manager getters must return non-nil interfaces")
	}

	hook := mgr.DialHook()
	dialFn, closer, err := hook("ctx-socks")
	if err != nil {
		t.Fatalf("DialHook(ctx-socks) failed: %v", err)
	}
	client := &http.Client{
		Transport: &http.Transport{DialContext: dialFn, DisableKeepAlives: true},
		Timeout:   5 * time.Second,
	}
	resp, err := client.Get(backend.URL + "/version")
	if err != nil {
		t.Fatalf("GET via Manager DialHook(ctx-socks) failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "manager-http-ok" {
		t.Fatalf("got body %q, want manager-http-ok", string(body))
	}
	if err := closer.Close(); err != nil {
		t.Fatalf("closer.Close failed: %v", err)
	}

	// Exec via Manager using kubeconfig resolution on ctx-direct.
	var stdout bytes.Buffer
	if err := mgr.Exec(context.Background(), engine.ExecRequest{
		ContextName: "ctx-direct",
		Namespace:   "default",
		Pod:         "web-0",
		Command:     []string{"/bin/sh"},
	}, engine.TTYStreams{Stdout: &stdout}); err != nil {
		t.Fatalf("Manager.Exec on ctx-direct failed: %v", err)
	}
	if stdout.String() != "manager-exec-ok" {
		t.Fatalf("stdout = %q, want manager-exec-ok", stdout.String())
	}

	// Also verify AttachOnly hits /attach without command query parameter.
	attachSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/attach") || r.URL.Query().Has("command") {
			http.Error(w, "bad attach request", http.StatusBadRequest)
			return
		}
		serveFakeK8sExecWebSocket(w, r, "attach-ok")
	}))
	defer attachSrv.Close()
	var attachOut bytes.Buffer
	if err := remote.ExecWithRESTConfig(context.Background(), &rest.Config{Host: attachSrv.URL}, engine.ExecRequest{
		Namespace:  "default",
		Pod:        "web-0",
		Container:  "app",
		AttachOnly: true,
	}, engine.TTYStreams{Stdout: &attachOut}, redact.DefaultScrubber()); err != nil {
		t.Fatalf("ExecWithRESTConfig AttachOnly failed: %v", err)
	}
	if attachOut.String() != "attach-ok" {
		t.Fatalf("attachOut = %q, want attach-ok", attachOut.String())
	}

	mgr.CloseContext("ctx-direct")
	mgr.CloseAll()
	mgr.CloseAll() // idempotent
}

func TestTunneledExecAndPortForwardRouteThroughDialHook(t *testing.T) {
	t.Parallel()

	var dialCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/exec"):
			serveFakeK8sExecSPDY(w, r, "tunneled-exec-ok")
		case strings.HasSuffix(r.URL.Path, "/portforward"):
			if _, err := httpstream.Handshake(r, w, []string{"portforward.k8s.io"}); err != nil {
				return
			}
			upgrader := streamspdy.NewResponseUpgrader()
			conn := upgrader.UpgradeResponse(w, r, func(s httpstream.Stream, replySent <-chan struct{}) error {
				if s.Headers().Get(corev1.StreamType) == corev1.StreamTypeData {
					go func() {
						<-replySent
						defer func() { _ = s.Close() }()
						_, _ = s.Write([]byte("tunneled-pf-ok"))
					}()
				} else {
					go func() {
						<-replySent
						_ = s.Close()
					}()
				}
				return nil
			})
			if conn != nil {
				<-conn.CloseChan()
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	baseDialer := &net.Dialer{Timeout: 3 * time.Second}
	tunneledCfg := &rest.Config{
		Host: srv.URL,
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialCalls.Add(1)
			return baseDialer.DialContext(ctx, network, addr)
		},
	}

	var out bytes.Buffer
	if err := remote.ExecWithRESTConfig(context.Background(), tunneledCfg, engine.ExecRequest{
		Namespace: "prod",
		Pod:       "api-0",
		Command:   []string{"/bin/sh"},
	}, engine.TTYStreams{Stdout: &out}, redact.DefaultScrubber()); err != nil {
		t.Fatalf("tunneled Exec failed: %v", err)
	}
	if out.String() != "tunneled-exec-ok" {
		t.Fatalf("tunneled Exec stdout = %q, want tunneled-exec-ok", out.String())
	}
	if dialCalls.Load() < 1 {
		t.Fatal("expected tunneled Exec to traverse restCfg.Dial")
	}

	sup := remote.NewPortForwardSupervisor(remote.PortForwardSupervisorOptions{
		ConfigResolver: func(string) (*rest.Config, error) { return tunneledCfg, nil },
		StartTimeout:   5 * time.Second,
	})
	defer sup.CloseAll()

	beforePF := dialCalls.Load()
	info, err := sup.Start(context.Background(), engine.PortForwardRequest{
		ContextName: "priv",
		Namespace:   "prod",
		TargetKind:  "pods",
		TargetName:  "api-0",
		LocalPort:   0,
		RemotePort:  8080,
	})
	if err != nil {
		t.Fatalf("tunneled PortForward Start failed: %v", err)
	}
	c, err := net.DialTimeout("tcp", info.LocalAddr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial tunneled PF: %v", err)
	}
	got, _ := io.ReadAll(c)
	_ = c.Close()
	if string(got) != "tunneled-pf-ok" {
		t.Fatalf("tunneled PF body = %q, want tunneled-pf-ok", string(got))
	}
	if dialCalls.Load() <= beforePF {
		t.Fatal("expected tunneled PortForward to traverse restCfg.Dial")
	}
}

func TestRemoteManagerSuppressesClientGoWarningHeaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Add("Warning", `299 - "Warning: deprecated API version"`)
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/pods/api-0") {
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api-0","namespace":"prod"},"spec":{"containers":[{"name":"app","image":"busybox"}]}}`))
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,"message":"denied"}`))
	}))
	defer srv.Close()

	kc := filepath.Join(t.TempDir(), "kubeconfig")
	kubeYAML := fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: test
clusters:
- name: test
  cluster:
    server: %s
contexts:
- name: test
  context:
    cluster: test
    user: test
users:
- name: test
  user:
    token: test-token
`, srv.URL)
	if err := os.WriteFile(kc, []byte(kubeYAML), 0o600); err != nil {
		t.Fatalf("write kubeconfig: %v", err)
	}

	origStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stderr = w
	var errBuf bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(&errBuf, r)
	}()
	t.Cleanup(func() {
		os.Stderr = origStderr
		_ = w.Close()
		<-done
		_ = r.Close()
	})

	mgr := remote.NewManager(kc, config.RemoteConfig{}, false, nil, redact.DefaultScrubber())
	defer mgr.CloseAll()

	// Exercise Manager's restConfigForStreaming (Debug dynamic client GET + PATCH ephemeralcontainers)
	// against an endpoint emitting Warning: 299 headers.
	_, _ = mgr.Debug(context.Background(), engine.DebugRequest{
		ContextName: "test",
		Namespace:   "prod",
		Pod:         "api-0",
		Image:       "busybox:1.36",
	}, engine.TTYStreams{Stdout: io.Discard, Stderr: io.Discard})

	os.Stderr = origStderr
	_ = w.Close()
	<-done
	_ = r.Close()

	if leaked := errBuf.String(); leaked != "" {
		t.Fatalf("remote.Manager leaked client-go Warning headers to os.Stderr:\n%s", leaked)
	}
}

type sliceSizeQueue struct {
	ch chan engine.TTYSize
}

func (q *sliceSizeQueue) Next() *engine.TTYSize {
	sz, ok := <-q.ch
	if !ok {
		return nil
	}
	return &sz
}

func TestRemoteWireProtocolsWebSocketExitCodeResizeAndPF(t *testing.T) {
	t.Parallel()

	t.Run("WebSocket v5 exec sends stdin, close frame, resize frame, and decodes non-zero exit status", func(t *testing.T) {
		t.Parallel()

		var (
			gotStdin  bytes.Buffer
			gotResize []byte
			gotClose  bool
			mu        sync.Mutex
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upgrader := gwebsocket.Upgrader{
				Subprotocols: []string{"v5.channel.k8s.io"},
				CheckOrigin:  func(*http.Request) bool { return true },
			}
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()

			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			for {
				mt, msg, rErr := conn.ReadMessage()
				if rErr != nil || mt != gwebsocket.BinaryMessage || len(msg) == 0 {
					break
				}
				mu.Lock()
				switch msg[0] {
				case 0: // stdin
					gotStdin.Write(msg[1:])
				case 4: // resize
					gotResize = append([]byte(nil), msg[1:]...)
				case 255: // v5 close
					if len(msg) == 2 && msg[1] == 0 {
						gotClose = true
					}
				}
				done := gotClose && len(gotResize) > 0
				mu.Unlock()
				if done {
					break
				}
			}

			_ = conn.WriteMessage(gwebsocket.BinaryMessage, append([]byte{1}, []byte("out-ok\n")...))
			statusJSON := `{"status":"Failure","reason":"NonZeroExitCode","details":{"causes":[{"reason":"ExitCode","message":"42"}]}}`
			_ = conn.WriteMessage(gwebsocket.BinaryMessage, append([]byte{3}, []byte(statusJSON)...))
			_ = conn.WriteMessage(gwebsocket.CloseMessage, gwebsocket.FormatCloseMessage(gwebsocket.CloseNormalClosure, ""))
		}))
		defer srv.Close()

		sizeCh := make(chan engine.TTYSize, 1)
		sizeCh <- engine.TTYSize{Width: 120, Height: 40}
		close(sizeCh)

		var stdout bytes.Buffer
		err := remote.ExecWithRESTConfig(context.Background(), &rest.Config{Host: srv.URL}, engine.ExecRequest{
			Namespace: "prod",
			Pod:       "api-0",
			TTY:       true,
			Command:   []string{"/bin/sh"},
		}, engine.TTYStreams{
			Stdin:     strings.NewReader("echo hi\n"),
			Stdout:    &stdout,
			SizeQueue: &sliceSizeQueue{ch: sizeCh},
		}, redact.DefaultScrubber())

		if err == nil || !strings.Contains(err.Error(), "exit code 42") {
			t.Fatalf("expected exit code 42 error, got %v", err)
		}
		if stdout.String() != "out-ok\n" {
			t.Fatalf("stdout = %q, want out-ok\\n", stdout.String())
		}
		mu.Lock()
		defer mu.Unlock()
		if gotStdin.String() != "echo hi\n" {
			t.Fatalf("server received stdin %q, want echo hi\\n", gotStdin.String())
		}
		if !gotClose {
			t.Fatal("expected v5 close frame [255, 0] after stdin EOF")
		}
		if !strings.Contains(string(gotResize), `"Width":120`) || !strings.Contains(string(gotResize), `"Height":40`) {
			t.Fatalf("unexpected resize payload: %q", string(gotResize))
		}
	})

	t.Run("SPDY-over-WebSocket portforward primary succeeds without SPDY fallback", func(t *testing.T) {
		t.Parallel()

		var wsUpgrades atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/portforward") {
				http.NotFound(w, r)
				return
			}
			wsUpgrades.Add(1)
			upgrader := gwebsocket.Upgrader{
				Subprotocols: []string{"SPDY/3.1+portforward.k8s.io"},
				CheckOrigin:  func(*http.Request) bool { return true },
			}
			wsConn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = wsConn.Close() }()

			netConn := &testWSSPDYConn{conn: wsConn}
			var streamMu sync.Mutex
			errStreams := map[string]httpstream.Stream{}
			spdyConn, err := streamspdy.NewServerConnection(netConn, func(s httpstream.Stream, replySent <-chan struct{}) error {
				reqID := s.Headers().Get(corev1.PortForwardRequestIDHeader)
				switch s.Headers().Get(corev1.StreamType) {
				case corev1.StreamTypeError:
					streamMu.Lock()
					errStreams[reqID] = s
					streamMu.Unlock()
				case corev1.StreamTypeData:
					go func() {
						<-replySent
						defer func() {
							_ = s.Close()
							streamMu.Lock()
							if es := errStreams[reqID]; es != nil {
								_ = es.Close()
								delete(errStreams, reqID)
							}
							streamMu.Unlock()
						}()
						_, _ = s.Write([]byte("ws-spdy-pf-ok"))
					}()
				}
				return nil
			})
			if err != nil {
				return
			}
			defer func() { _ = spdyConn.Close() }()
			<-spdyConn.CloseChan()
		}))
		defer srv.Close()

		sup := remote.NewPortForwardSupervisor(remote.PortForwardSupervisorOptions{
			ConfigResolver: func(string) (*rest.Config, error) { return &rest.Config{Host: srv.URL}, nil },
			StartTimeout:   5 * time.Second,
			Scrubber:       redact.DefaultScrubber(),
		})
		defer sup.CloseAll()

		info, err := sup.Start(context.Background(), engine.PortForwardRequest{
			ContextName: "prod",
			Namespace:   "prod",
			TargetKind:  "pods",
			TargetName:  "web-0",
			LocalPort:   0,
			RemotePort:  8080,
		})
		if err != nil {
			t.Fatalf("Start WS portforward failed: %v", err)
		}
		if wsUpgrades.Load() != 1 {
			t.Fatalf("expected 1 WS upgrade, got %d", wsUpgrades.Load())
		}
		c, err := net.DialTimeout("tcp", info.LocalAddr, 2*time.Second)
		if err != nil {
			t.Fatalf("dial local PF: %v", err)
		}
		got, _ := io.ReadAll(c)
		_ = c.Close()
		if string(got) != "ws-spdy-pf-ok" {
			t.Fatalf("got %q, want ws-spdy-pf-ok", string(got))
		}
	})
}

type testWSSPDYConn struct {
	conn   *gwebsocket.Conn
	inProg io.Reader
}

func (c *testWSSPDYConn) Read(p []byte) (int, error) {
	for {
		if c.inProg == nil {
			_, r, err := c.conn.NextReader()
			if err != nil {
				return 0, io.EOF
			}
			c.inProg = r
		}
		n, err := c.inProg.Read(p)
		if n == 0 && errors.Is(err, io.EOF) {
			c.inProg = nil
			continue
		}
		return n, err
	}
}

func (c *testWSSPDYConn) Write(p []byte) (int, error) {
	if err := c.conn.WriteMessage(gwebsocket.BinaryMessage, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *testWSSPDYConn) Close() error                       { return c.conn.Close() }
func (c *testWSSPDYConn) LocalAddr() net.Addr                { return c.conn.LocalAddr() }
func (c *testWSSPDYConn) RemoteAddr() net.Addr               { return c.conn.RemoteAddr() }
func (c *testWSSPDYConn) SetDeadline(t time.Time) error      { return c.conn.SetReadDeadline(t) }
func (c *testWSSPDYConn) SetReadDeadline(t time.Time) error  { return c.conn.SetReadDeadline(t) }
func (c *testWSSPDYConn) SetWriteDeadline(t time.Time) error { return c.conn.SetWriteDeadline(t) }

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// Blocker #5 + Important #6/#7: Verify early stdout write failure does not deadlock
// WebSocket readDemuxLoop, and SPDY dial honors caller context cancellation.
func TestRemoteWireEarlyStdoutErrorAndSPDYDialCancel(t *testing.T) {
	t.Parallel()

	t.Run("WebSocket v5 drains stdout pipe on early writer failure without deadlock", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upgrader := gwebsocket.Upgrader{
				Subprotocols: []string{"v5.channel.k8s.io"},
				CheckOrigin:  func(*http.Request) bool { return true },
			}
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			for i := 0; i < 8; i++ {
				_ = conn.WriteMessage(gwebsocket.BinaryMessage, append([]byte{1}, bytes.Repeat([]byte("A"), 2048)...))
			}
			_ = conn.WriteMessage(gwebsocket.BinaryMessage, []byte{3})
			_ = conn.WriteMessage(gwebsocket.CloseMessage, gwebsocket.FormatCloseMessage(gwebsocket.CloseNormalClosure, ""))
		}))
		defer srv.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		err := remote.ExecWithRESTConfig(ctx, &rest.Config{Host: srv.URL}, engine.ExecRequest{
			Namespace: "prod",
			Pod:       "api-0",
			Command:   []string{"/bin/sh"},
		}, engine.TTYStreams{Stdout: failingWriter{}}, redact.DefaultScrubber())
		if err != nil {
			t.Fatalf("expected clean exit without deadlock when stdout writer errors, got %v", err)
		}
	})

	t.Run("SPDY exec dial aborts promptly when caller context is canceled", func(t *testing.T) {
		t.Parallel()
		unblock := make(chan struct{})

		srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-unblock:
			}
		}))
		defer srv.Close()
		defer close(unblock)

		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		// Install custom restCfg.Dial so exec routes directly over SPDY.
		cfg := &rest.Config{
			Host: srv.URL,
			Dial: (&net.Dialer{}).DialContext,
		}
		err := remote.ExecWithRESTConfig(ctx, cfg, engine.ExecRequest{
			Namespace: "prod",
			Pod:       "api-0",
			Command:   []string{"/bin/sh"},
		}, engine.TTYStreams{Stdout: io.Discard}, redact.DefaultScrubber())
		if err == nil {
			t.Fatal("expected context cancellation error on hung SPDY dial")
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("SPDY dial ignored ctx cancellation (elapsed %v)", elapsed)
		}
	})
}
