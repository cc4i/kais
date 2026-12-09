package k8s

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

const (
	defaultHubbleRelayAddr      = "localhost:4245"
	hubbleRelayEnvVar           = "KAIS_HUBBLE_RELAY_ADDR"
	hubbleGetFlowsMethod        = "/observer.Observer/GetFlows"
	hubbleClientCertsSecretName = "hubble-relay-client-certs" //nolint:gosec // Kubernetes Secret resource name, not a credential

	defaultHubbleFlowLimit = 50
	maxHubbleFlowLimit     = 200
	maxHubblePEMFileBytes  = 1 << 20 // 1 MiB cap on PEM cert/key files
	hubbleCallTimeout      = 3 * time.Second
	hubbleProbeTimeout     = 1500 * time.Millisecond
	hubbleDialProbeTimeout = 500 * time.Millisecond
)

var hubbleRelayServices = []struct {
	Namespace string
	Name      string
}{
	{Namespace: "gke-managed-dpv2-observability", Name: "hubble-relay"},
	{Namespace: "kube-system", Name: "hubble-relay"},
}

type rawProtoFrame []byte

type rawProtoCodec struct{}

func (rawProtoCodec) Marshal(v any) ([]byte, error) {
	switch f := v.(type) {
	case *rawProtoFrame:
		return *f, nil
	case rawProtoFrame:
		return f, nil
	default:
		return nil, fmt.Errorf("unsupported frame type %T", v)
	}
}

func (rawProtoCodec) Unmarshal(data []byte, v any) error {
	p, ok := v.(*rawProtoFrame)
	if !ok {
		return fmt.Errorf("unsupported target type %T", v)
	}
	*p = append((*p)[:0], data...)
	return nil
}

func (rawProtoCodec) Name() string { return "proto" }

// DetectHubbleRelay lazily probes whether Hubble Relay is configured/reachable or exposed
// as a Kubernetes Service without blocking on kube-system / observability RBAC errors.
func (d *DirectReader) DetectHubbleRelay(ctx context.Context) (bool, error) {
	if d == nil {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}

	if addr, configured := resolveHubbleEndpoint(); configured {
		host := extractEndpointHost(addr)
		if !d.isAirgapped() || config.IsAllowedAirgappedHost(host) {
			dialCtx, cancel := context.WithTimeout(ctx, hubbleDialProbeTimeout)
			conn, err := (&net.Dialer{}).DialContext(dialCtx, "tcp", normalizeHubbleTarget(addr))
			cancel()
			if err == nil {
				_ = conn.Close()
				return true, nil
			}
		}
	}

	if d.dyn != nil {
		for _, svc := range hubbleRelayServices {
			probeCtx, cancel := context.WithTimeout(ctx, hubbleProbeTimeout)
			_, err := d.Get(probeCtx, engine.GVRServices, svc.Namespace, svc.Name)
			cancel()
			if err == nil {
				return true, nil
			}
			if errors.Is(err, engine.ErrForbidden) || errors.Is(err, engine.ErrNotFound) {
				continue
			}
		}
	}
	return false, nil
}

// GetFlows retrieves a bounded snapshot of Hubble network flows via lean protowire gRPC.
// Supports TLS/mTLS (MinVersion TLS 1.2, PEM files or CanI-gated in-memory client-certs Secret)
// and lazy loopback auto-port-forwarding via engine.PortForwardManager when KAIS_HUBBLE_RELAY_ADDR
// is unset and nothing is listening on localhost:4245.
// L7 HTTP query strings, headers, and packet bodies are stripped at ingress.
func (d *DirectReader) GetFlows(ctx context.Context, q engine.FlowQuery) (*engine.FlowSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	limit := clampFlowLimit(q.Limit)

	var (
		hubbleCfg config.HubbleRemoteConfig
		pfMgr     engine.PortForwardManager
	)
	if d != nil {
		d.hubbleMu.Lock()
		hubbleCfg = d.hubbleCfg
		pfMgr = d.pfManager
		d.hubbleMu.Unlock()
	}

	envAddr, envConfigured := resolveHubbleEndpoint()
	var (
		target        string
		displayAddr   string
		usedAutoPF    bool
		relayNS       string
		remoteSvcPort int
		explicitTLS   bool
	)

	if envConfigured {
		host := extractEndpointHost(envAddr)
		if d != nil && d.isAirgapped() && !config.IsAllowedAirgappedHost(host) {
			return &engine.FlowSnapshot{
				Available:      false,
				Source:         "unavailable",
				DegradedReason: fmt.Sprintf("airgapped mode blocks non-local Hubble Relay endpoint %q", envAddr),
			}, nil
		}
		target = normalizeHubbleTarget(envAddr)
		displayAddr = envAddr
		lower := strings.ToLower(strings.TrimSpace(envAddr))
		explicitTLS = strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "grpcs://") || strings.HasSuffix(target, ":443")
	} else {
		// Check for an already-established internal auto-PF tunnel first.
		if addr, ns, port, ok := d.activeHubbleAutoPF(pfMgr); ok {
			target = addr
			displayAddr = addr
			usedAutoPF = true
			relayNS = ns
			remoteSvcPort = port
		} else if probeLocalTCP(ctx, normalizeHubbleTarget(defaultHubbleRelayAddr)) {
			target = normalizeHubbleTarget(defaultHubbleRelayAddr)
			displayAddr = defaultHubbleRelayAddr
		} else if d != nil && pfMgr != nil && d.dyn != nil && hubbleCfg.AutoPortForward {
			addr, ns, port, degraded := d.ensureHubbleAutoPF(ctx, pfMgr)
			if degraded != nil {
				return degraded, nil
			}
			if addr != "" {
				target = addr
				displayAddr = addr
				usedAutoPF = true
				relayNS = ns
				remoteSvcPort = port
			} else {
				target = normalizeHubbleTarget(defaultHubbleRelayAddr)
				displayAddr = defaultHubbleRelayAddr
			}
		} else {
			target = normalizeHubbleTarget(defaultHubbleRelayAddr)
			displayAddr = defaultHubbleRelayAddr
		}
	}

	useTLS := hubbleCfg.TLS ||
		hubbleCfg.AutoCerts ||
		hubbleCfg.CAFile != "" ||
		hubbleCfg.CertFile != "" ||
		hubbleCfg.KeyFile != "" ||
		hubbleCfg.ServerName != "" ||
		hubbleCfg.InsecureSkipVerify ||
		remoteSvcPort == 443 ||
		explicitTLS

	var creds credentials.TransportCredentials
	if useTLS {
		var tlsErr error
		creds, tlsErr = d.buildHubbleTLSCredentials(ctx, hubbleCfg, relayNS, usedAutoPF, usedAutoPF && remoteSvcPort == 443)
		if tlsErr != nil {
			return &engine.FlowSnapshot{
				Available:      false,
				Source:         "unavailable",
				DegradedReason: fmt.Sprintf("hubble-relay TLS setup failed: %s", scrubK8sErrorText(tlsErr.Error())),
			}, nil
		}
	} else {
		creds = insecure.NewCredentials()
	}

	conn, err := grpc.NewClient(target, grpc.WithTransportCredentials(creds))
	if err != nil {
		return unavailableFlows(displayAddr, useTLS, err), nil
	}
	defer func() { _ = conn.Close() }()

	callCtx, cancel := context.WithTimeout(ctx, hubbleCallTimeout)
	defer cancel()

	desc := &grpc.StreamDesc{StreamName: "GetFlows", ServerStreams: true}
	stream, err := conn.NewStream(callCtx, desc, hubbleGetFlowsMethod, grpc.ForceCodec(rawProtoCodec{}))
	if err != nil {
		return unavailableFlows(displayAddr, useTLS, err), nil
	}

	reqFrame := rawProtoFrame(encodeGetFlowsRequest(limit, q))
	if err := stream.SendMsg(&reqFrame); err != nil {
		return unavailableFlows(displayAddr, useTLS, err), nil
	}
	if err := stream.CloseSend(); err != nil {
		return unavailableFlows(displayAddr, useTLS, err), nil
	}

	source := "hubble-grpc"
	if useTLS {
		source = "hubble-grpc+tls"
	}
	if usedAutoPF {
		source += " (auto-pf)"
	}

	snap := &engine.FlowSnapshot{
		Available: true,
		Source:    source,
		Flows:     make([]engine.NetworkFlow, 0, minInt(limit, 32)),
	}

	for len(snap.Flows) < limit {
		var respFrame rawProtoFrame
		recvErr := stream.RecvMsg(&respFrame)
		if errors.Is(recvErr, io.EOF) {
			break
		}
		if recvErr != nil {
			if len(snap.Flows) == 0 {
				return unavailableFlows(displayAddr, useTLS, recvErr), nil
			}
			snap.DegradedReason = fmt.Sprintf("hubble stream interrupted after %d flow(s): %s", len(snap.Flows), scrubK8sErrorText(recvErr.Error()))
			break
		}
		flow, hasDNS, hasHTTP, ok := decodeGetFlowsResponse(respFrame)
		if !ok {
			continue
		}
		snap.DNSAvailable = snap.DNSAvailable || hasDNS
		snap.HTTPL7Available = snap.HTTPL7Available || hasHTTP
		snap.Flows = append(snap.Flows, flow)
	}
	return snap, nil
}

func probeLocalTCP(ctx context.Context, addr string) bool {
	probeCtx, cancel := context.WithTimeout(ctx, hubbleDialProbeTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(probeCtx, "tcp", addr)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (d *DirectReader) activeHubbleAutoPF(pfMgr engine.PortForwardManager) (addr, ns string, port int, ok bool) {
	if d == nil || pfMgr == nil {
		return "", "", 0, false
	}
	d.hubbleMu.Lock()
	id := d.hubblePFID
	addr = d.hubblePFAddr
	ns = d.hubblePFNamespace
	port = d.hubblePFServicePort
	d.hubbleMu.Unlock()

	if id == "" || addr == "" {
		return "", "", 0, false
	}
	for _, info := range pfMgr.List(d.contextName) {
		if info.ID == id && !strings.EqualFold(info.Status, "Stopped") && !strings.EqualFold(info.Status, "Error") {
			if info.LocalAddr != "" {
				addr = info.LocalAddr
			}
			return addr, ns, port, true
		}
	}
	d.hubbleMu.Lock()
	if d.hubblePFID == id {
		d.hubblePFID = ""
		d.hubblePFAddr = ""
		d.hubblePFNamespace = ""
		d.hubblePFServicePort = 0
	}
	d.hubbleMu.Unlock()
	return "", "", 0, false
}

func (d *DirectReader) ensureHubbleAutoPF(ctx context.Context, pfMgr engine.PortForwardManager) (addr, ns string, port int, degraded *engine.FlowSnapshot) {
	d.hubbleMu.Lock()
	deniedReason := d.hubblePFDeniedReason
	d.hubbleMu.Unlock()
	if deniedReason != "" {
		return "", "", 0, &engine.FlowSnapshot{
			Available:      false,
			Source:         "unavailable",
			DegradedReason: deniedReason,
		}
	}

	var (
		foundNS   string
		foundName string
		foundPort int
	)
	for _, svc := range hubbleRelayServices {
		probeCtx, cancel := context.WithTimeout(ctx, hubbleProbeTimeout)
		doc, err := d.Get(probeCtx, engine.GVRServices, svc.Namespace, svc.Name)
		cancel()
		if err == nil && doc != nil {
			foundNS = svc.Namespace
			foundName = svc.Name
			foundPort = extractHubbleServicePort(doc)
			break
		}
	}
	if foundNS == "" {
		return "", "", 0, nil
	}

	pfGVR := engine.GVR{Version: "v1", Resource: "pods/portforward"}
	allowed, canErr := d.CanI(ctx, foundNS, pfGVR, "", "create")
	if canErr != nil {
		if errors.Is(canErr, engine.ErrForbidden) {
			reason := fmt.Sprintf("hubble-relay auto-port-forward denied (RBAC pods/portforward in %s); configure MCPPresetHubble or manual port-forward", foundNS)
			d.hubbleMu.Lock()
			d.hubblePFDeniedReason = reason
			d.hubbleMu.Unlock()
			return "", "", 0, &engine.FlowSnapshot{
				Available:      false,
				Source:         "unavailable",
				DegradedReason: reason,
			}
		}
		return "", "", 0, &engine.FlowSnapshot{
			Available:      false,
			Source:         "unavailable",
			DegradedReason: fmt.Sprintf("hubble-relay auto-port-forward RBAC check failed: %s; configure MCPPresetHubble", scrubK8sErrorText(canErr.Error())),
		}
	}
	if !allowed {
		reason := fmt.Sprintf("hubble-relay auto-port-forward denied (RBAC create pods/portforward=false in %s); configure MCPPresetHubble or manual port-forward", foundNS)
		d.hubbleMu.Lock()
		d.hubblePFDeniedReason = reason
		d.hubbleMu.Unlock()
		return "", "", 0, &engine.FlowSnapshot{
			Available:      false,
			Source:         "unavailable",
			DegradedReason: reason,
		}
	}

	info, pfErr := pfMgr.Start(ctx, engine.PortForwardRequest{
		ContextName: d.contextName,
		Namespace:   foundNS,
		TargetKind:  "services",
		TargetName:  foundName,
		BindAddress: "127.0.0.1",
		LocalPort:   0,
		RemotePort:  foundPort,
		Internal:    true,
	})
	if pfErr != nil {
		if errors.Is(pfErr, engine.ErrForbidden) {
			reason := fmt.Sprintf("hubble-relay auto-port-forward forbidden in %s; configure MCPPresetHubble", foundNS)
			d.hubbleMu.Lock()
			d.hubblePFDeniedReason = reason
			d.hubbleMu.Unlock()
			return "", "", 0, &engine.FlowSnapshot{
				Available:      false,
				Source:         "unavailable",
				DegradedReason: reason,
			}
		}
		return "", "", 0, &engine.FlowSnapshot{
			Available:      false,
			Source:         "unavailable",
			DegradedReason: fmt.Sprintf("hubble-relay auto-port-forward failed: %s; configure MCPPresetHubble", scrubK8sErrorText(pfErr.Error())),
		}
	}

	d.hubbleMu.Lock()
	if d.hubblePFID != "" && d.hubblePFID != info.ID {
		// Another concurrent call already started a tunnel; stop the redundant one.
		existingAddr := d.hubblePFAddr
		existingNS := d.hubblePFNamespace
		existingPort := d.hubblePFServicePort
		d.hubbleMu.Unlock()
		_ = pfMgr.Stop(info.ID)
		return existingAddr, existingNS, existingPort, nil
	}
	d.hubblePFID = info.ID
	d.hubblePFAddr = info.LocalAddr
	d.hubblePFNamespace = foundNS
	d.hubblePFServicePort = foundPort
	d.hubbleMu.Unlock()
	return info.LocalAddr, foundNS, foundPort, nil
}

func extractHubbleServicePort(doc *engine.ResourceDoc) int {
	spec, ok := mapField(doc.Raw, "spec")
	if !ok {
		return 80
	}
	ports, ok := spec["ports"].([]any)
	if !ok || len(ports) == 0 {
		return 80
	}
	firstValid := 0
	preferred := 0
	for _, item := range ports {
		pm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		p64 := int64Field(pm, "port")
		if p64 < 1 || p64 > 65535 {
			continue
		}
		p := int(p64)
		if firstValid == 0 {
			firstValid = p
		}
		name := strings.ToLower(strings.TrimSpace(stringField(pm, "name")))
		if name == "grpc" || name == "hubble-relay" || p == 443 || p == 4245 {
			preferred = p
			break
		}
	}
	if preferred > 0 {
		return preferred
	}
	if firstValid > 0 {
		return firstValid
	}
	return 80
}

func (d *DirectReader) buildHubbleTLSCredentials(
	ctx context.Context,
	cfg config.HubbleRemoteConfig,
	relayNS string,
	usedAutoPF bool,
	allowImplicitAutoCerts bool,
) (credentials.TransportCredentials, error) {
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: strings.TrimSpace(cfg.ServerName),
	}
	if cfg.InsecureSkipVerify {
		tlsCfg.InsecureSkipVerify = true //nolint:gosec // explicit opt-in from validated kais.yaml remote.hubble.insecureSkipVerify; default false
	}

	hasFileCerts := strings.TrimSpace(cfg.CAFile) != "" ||
		strings.TrimSpace(cfg.CertFile) != "" ||
		strings.TrimSpace(cfg.KeyFile) != ""

	if hasFileCerts {
		if (strings.TrimSpace(cfg.CertFile) == "") != (strings.TrimSpace(cfg.KeyFile) == "") {
			return nil, errors.New("hubble mTLS requires both certFile and keyFile")
		}
		if strings.TrimSpace(cfg.CAFile) != "" {
			caPEM, err := readHubblePEMFile(cfg.CAFile, false)
			if err != nil {
				return nil, fmt.Errorf("read CA file: %w", err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(caPEM) {
				return nil, errors.New("CA file contains no valid PEM certificates")
			}
			tlsCfg.RootCAs = pool
		}
		if strings.TrimSpace(cfg.CertFile) != "" {
			certPEM, err := readHubblePEMFile(cfg.CertFile, false)
			if err != nil {
				return nil, fmt.Errorf("read client cert file: %w", err)
			}
			keyPEM, err := readHubblePEMFile(cfg.KeyFile, true)
			if err != nil {
				return nil, fmt.Errorf("read client key file: %w", err)
			}
			defer clear(keyPEM)
			pair, err := tls.X509KeyPair(certPEM, keyPEM)
			if err != nil {
				return nil, fmt.Errorf("parse client mTLS keypair: %w", err)
			}
			tlsCfg.Certificates = []tls.Certificate{pair}
		}
	} else if cfg.AutoCerts || allowImplicitAutoCerts {
		pool, pair, hasPair, err := d.loadHubbleClientCertsFromSecret(ctx, relayNS)
		if err != nil {
			if cfg.AutoCerts {
				return nil, err
			}
		} else {
			if pool != nil {
				tlsCfg.RootCAs = pool
			}
			if hasPair {
				tlsCfg.Certificates = []tls.Certificate{pair}
			}
		}
	}

	// When auto-port-forwarding to 127.0.0.1:<port> without an explicit serverName,
	// verify the peer certificate chain strictly against canonical in-cluster Hubble
	// Relay DNS SANs (never against IP 127.0.0.1, which cluster certs omit).
	if usedAutoPF && tlsCfg.ServerName == "" && !cfg.InsecureSkipVerify && strings.TrimSpace(relayNS) != "" {
		ns := strings.TrimSpace(relayNS)
		canonicalDNS := []string{
			fmt.Sprintf("hubble-relay.%s.svc.cluster.local", ns),
			fmt.Sprintf("hubble-relay.%s.svc", ns),
			fmt.Sprintf("hubble-relay.%s.hubble-relay.cilium.io", ns),
			"ui.hubble-relay.cilium.io",
		}
		tlsCfg.ServerName = canonicalDNS[0]
		roots := tlsCfg.RootCAs
		tlsCfg.InsecureSkipVerify = true //nolint:gosec // custom VerifyConnection enforces full x509 chain + canonical Hubble DNS SAN verification
		tlsCfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("hubble-relay presented no TLS peer certificates")
			}
			inters := x509.NewCertPool()
			for _, cert := range cs.PeerCertificates[1:] {
				inters.AddCert(cert)
			}
			var lastErr error
			for _, dnsName := range canonicalDNS {
				opts := x509.VerifyOptions{
					Roots:         roots,
					Intermediates: inters,
					DNSName:       dnsName,
					KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
				}
				_, err := cs.PeerCertificates[0].Verify(opts)
				if err == nil {
					return nil
				}
				lastErr = err
			}
			return lastErr
		}
	}

	return credentials.NewTLS(tlsCfg), nil
}

func (d *DirectReader) loadHubbleClientCertsFromSecret(ctx context.Context, relayNS string) (*x509.CertPool, tls.Certificate, bool, error) {
	if d == nil || d.dyn == nil {
		return nil, tls.Certificate{}, false, errors.New("kubernetes client unavailable for in-memory Hubble certs")
	}
	namespaces := []string{relayNS}
	if strings.TrimSpace(relayNS) == "" {
		namespaces = []string{"gke-managed-dpv2-observability", "kube-system"}
	}

	var lastErr error
	for _, ns := range namespaces {
		// Live non-cached RBAC check for v1/secrets (CO-4).
		allowed, canErr := d.CanI(ctx, ns, engine.GVRSecrets, hubbleClientCertsSecretName, "get")
		if canErr != nil {
			lastErr = fmt.Errorf("RBAC check for Secret %s/%s failed: %w", ns, hubbleClientCertsSecretName, canErr)
			continue
		}
		if !allowed {
			lastErr = fmt.Errorf("RBAC denied reading Secret %s/%s", ns, hubbleClientCertsSecretName)
			continue
		}
		doc, err := d.Get(ctx, engine.GVRSecrets, ns, hubbleClientCertsSecretName)
		if err != nil {
			lastErr = fmt.Errorf("fetch Secret %s/%s: %w", ns, hubbleClientCertsSecretName, err)
			continue
		}
		data, ok := mapField(doc.Raw, "data")
		if !ok || len(data) == 0 {
			lastErr = fmt.Errorf("secret %s/%s has no data entries", ns, hubbleClientCertsSecretName)
			continue
		}

		var pool *x509.CertPool
		if rawCA := stringField(data, "ca.crt"); rawCA != "" {
			caPEM, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(rawCA))
			if decErr != nil {
				return nil, tls.Certificate{}, false, fmt.Errorf("decode ca.crt from Secret %s/%s: invalid base64", ns, hubbleClientCertsSecretName)
			}
			p := x509.NewCertPool()
			okAppend := p.AppendCertsFromPEM(caPEM)
			clear(caPEM)
			if !okAppend {
				return nil, tls.Certificate{}, false, fmt.Errorf("secret %s/%s ca.crt contains no valid PEM certificate", ns, hubbleClientCertsSecretName)
			}
			pool = p
		}

		rawCert := stringField(data, "tls.crt")
		rawKey := stringField(data, "tls.key")
		if rawCert != "" || rawKey != "" {
			if rawCert == "" || rawKey == "" {
				return nil, tls.Certificate{}, false, fmt.Errorf("secret %s/%s must contain both tls.crt and tls.key", ns, hubbleClientCertsSecretName)
			}
			certPEM, cErr := base64.StdEncoding.DecodeString(strings.TrimSpace(rawCert))
			if cErr != nil {
				return nil, tls.Certificate{}, false, fmt.Errorf("decode tls.crt from Secret %s/%s: invalid base64", ns, hubbleClientCertsSecretName)
			}
			defer clear(certPEM)
			keyPEM, kErr := base64.StdEncoding.DecodeString(strings.TrimSpace(rawKey))
			if kErr != nil {
				return nil, tls.Certificate{}, false, fmt.Errorf("decode tls.key from Secret %s/%s: invalid base64", ns, hubbleClientCertsSecretName)
			}
			defer clear(keyPEM)
			pair, pErr := tls.X509KeyPair(certPEM, keyPEM)
			if pErr != nil {
				return nil, tls.Certificate{}, false, fmt.Errorf("parse in-memory mTLS keypair from Secret %s/%s: %w", ns, hubbleClientCertsSecretName, pErr)
			}
			return pool, pair, true, nil
		}
		if pool != nil {
			return pool, tls.Certificate{}, false, nil
		}
	}
	if lastErr != nil {
		return nil, tls.Certificate{}, false, lastErr
	}
	return nil, tls.Certificate{}, false, fmt.Errorf("secret %s not found", hubbleClientCertsSecretName)
}

func readHubblePEMFile(rawPath string, requirePrivate0600 bool) ([]byte, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return nil, errors.New("empty PEM path")
	}
	expanded := trimmed
	if expanded == "~" || strings.HasPrefix(expanded, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("resolve home directory: %w", err)
		}
		if expanded == "~" {
			expanded = home
		} else {
			expanded = filepath.Join(home, expanded[2:])
		}
	}
	cleanPath := filepath.Clean(expanded)
	info, err := os.Lstat(cleanPath)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("symlink PEM file is not permitted")
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("PEM path must be a regular file")
	}
	if requirePrivate0600 && info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("private key has permissive mode %#o (require 0600 or stricter)", info.Mode().Perm())
	}
	if info.Size() > maxHubblePEMFileBytes {
		return nil, fmt.Errorf("PEM file exceeds %d bytes cap", maxHubblePEMFileBytes)
	}
	f, err := os.Open(cleanPath) //nolint:gosec // validated via os.Lstat non-symlink regular file + mode 0600 check above
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, maxHubblePEMFileBytes+1))
}

func unavailableFlows(addr string, useTLS bool, err error) *engine.FlowSnapshot {
	msg := scrubK8sErrorText(err.Error())
	if useTLS {
		return &engine.FlowSnapshot{
			Available:      false,
			Source:         "unavailable",
			DegradedReason: fmt.Sprintf("hubble-relay TLS connection failed at %s (%s); verify CA/client certs or configure MCPPresetHubble", addr, msg),
		}
	}
	return &engine.FlowSnapshot{
		Available:      false,
		Source:         "unavailable",
		DegradedReason: fmt.Sprintf("hubble-relay unavailable at %s (%s); start port-forward or configure MCPPresetHubble", addr, msg),
	}
}

func clampFlowLimit(limit int) int {
	if limit <= 0 {
		return defaultHubbleFlowLimit
	}
	if limit > maxHubbleFlowLimit {
		return maxHubbleFlowLimit
	}
	return limit
}

func resolveHubbleEndpoint() (addr string, configured bool) {
	if env := strings.TrimSpace(os.Getenv(hubbleRelayEnvVar)); env != "" {
		return env, true
	}
	return defaultHubbleRelayAddr, false
}

func extractEndpointHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
			return u.Hostname()
		}
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		return host
	}
	return strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
}

func normalizeHubbleTarget(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil && u.Host != "" {
			s = u.Host
		}
	}
	if _, _, err := net.SplitHostPort(s); err == nil {
		return s
	}
	return net.JoinHostPort(extractEndpointHost(s), "4245")
}

func encodeGetFlowsRequest(limit int, q engine.FlowQuery) []byte {
	var b []byte
	var reqNum uint64 = defaultHubbleFlowLimit
	if limit > 0 {
		if limit > maxHubbleFlowLimit {
			reqNum = maxHubbleFlowLimit
		} else {
			reqNum = uint64(limit)
		}
	}
	b = protowire.AppendTag(b, 1, protowire.VarintType)
	b = protowire.AppendVarint(b, reqNum)
	// Field 3 (follow) = false (0) for bounded snapshot queries.
	b = protowire.AppendTag(b, 3, protowire.VarintType)
	b = protowire.AppendVarint(b, 0)

	verdictEnum := parseVerdictEnum(q.Verdict)
	podFilter := buildHubblePodPrefix(q.Namespace, q.Pod, q.Workload)
	if podFilter != "" {
		b = appendWhitelistFilter(b, encodeFlowFilter(podFilter, "", verdictEnum))
		b = appendWhitelistFilter(b, encodeFlowFilter("", podFilter, verdictEnum))
	} else if verdictEnum != 0 {
		b = appendWhitelistFilter(b, encodeFlowFilter("", "", verdictEnum))
	}
	return b
}

func appendWhitelistFilter(dst, filter []byte) []byte {
	if len(filter) == 0 {
		return dst
	}
	dst = protowire.AppendTag(dst, 6, protowire.BytesType)
	return protowire.AppendBytes(dst, filter)
}

func encodeFlowFilter(srcPod, dstPod string, verdict uint64) []byte {
	var f []byte
	if srcPod != "" {
		f = protowire.AppendTag(f, 2, protowire.BytesType)
		f = protowire.AppendString(f, srcPod)
	}
	if dstPod != "" {
		f = protowire.AppendTag(f, 4, protowire.BytesType)
		f = protowire.AppendString(f, dstPod)
	}
	if verdict != 0 {
		f = protowire.AppendTag(f, 5, protowire.VarintType)
		f = protowire.AppendVarint(f, verdict)
	}
	return f
}

func buildHubblePodPrefix(ns, pod, workload string) string {
	ns = strings.TrimSpace(ns)
	target := strings.TrimSpace(pod)
	if target == "" {
		target = strings.TrimSpace(workload)
	}
	switch {
	case ns != "" && target != "":
		return ns + "/" + target
	case ns != "":
		return ns + "/"
	case target != "":
		return "/" + target
	default:
		return ""
	}
}

func parseVerdictEnum(v string) uint64 {
	switch strings.ToUpper(strings.TrimSpace(v)) {
	case "FORWARDED":
		return 1
	case "DROPPED":
		return 2
	case "ERROR":
		return 3
	case "AUDIT":
		return 4
	default:
		return 0
	}
}

func decodeGetFlowsResponse(b []byte) (flow engine.NetworkFlow, hasDNS, hasHTTP, ok bool) {
	var topTS time.Time
	var flowBytes []byte
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return engine.NetworkFlow{}, false, false, false
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return engine.NetworkFlow{}, false, false, false
			}
			flowBytes = v
			b = b[m:]
		case num == 1001 && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return engine.NetworkFlow{}, false, false, false
			}
			topTS = decodeTimestamp(v)
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return engine.NetworkFlow{}, false, false, false
			}
			b = b[m:]
		}
	}
	if len(flowBytes) == 0 {
		return engine.NetworkFlow{}, false, false, false
	}
	decoded, hasDNS, hasHTTP := decodeHubbleFlow(flowBytes)
	if decoded.Timestamp.IsZero() && !topTS.IsZero() {
		decoded.Timestamp = topTS
	}
	return decoded, hasDNS, hasHTTP, true
}

func decodeHubbleFlow(b []byte) (engine.NetworkFlow, bool, bool) {
	var (
		ts                                    time.Time
		verdictNum, dirNum, dropDesc, dropRaw uint64
		srcIP, dstIP                          string
		srcEP, dstEP                          string
		srcSvc, dstSvc                        string
		srcName, dstName                      string
		l4Proto                               string
		l4Port                                int
		l7DNS, l7HTTP                         string
		hasDNS, hasHTTP                       bool
	)

	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			break
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return engine.NetworkFlow{}, false, false
			}
			ts = decodeTimestamp(v)
			b = b[m:]
		case num == 2 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return engine.NetworkFlow{}, false, false
			}
			verdictNum = v
			b = b[m:]
		case num == 3 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return engine.NetworkFlow{}, false, false
			}
			dropRaw = v
			b = b[m:]
		case num == 5 && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return engine.NetworkFlow{}, false, false
			}
			srcIP, dstIP = decodeIPMessage(v)
			b = b[m:]
		case num == 6 && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return engine.NetworkFlow{}, false, false
			}
			l4Proto, l4Port = decodeLayer4(v)
			b = b[m:]
		case num == 8 && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return engine.NetworkFlow{}, false, false
			}
			srcEP = decodeEndpoint(v)
			b = b[m:]
		case num == 9 && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return engine.NetworkFlow{}, false, false
			}
			dstEP = decodeEndpoint(v)
			b = b[m:]
		case num == 13 && typ == protowire.BytesType:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return engine.NetworkFlow{}, false, false
			}
			if srcName == "" {
				srcName = strings.TrimSpace(v)
			}
			b = b[m:]
		case num == 14 && typ == protowire.BytesType:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return engine.NetworkFlow{}, false, false
			}
			if dstName == "" {
				dstName = strings.TrimSpace(v)
			}
			b = b[m:]
		case num == 15 && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return engine.NetworkFlow{}, false, false
			}
			var dnsOK, httpOK bool
			l7DNS, l7HTTP, dnsOK, httpOK = decodeLayer7(v)
			hasDNS = hasDNS || dnsOK
			hasHTTP = hasHTTP || httpOK
			b = b[m:]
		case num == 20 && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return engine.NetworkFlow{}, false, false
			}
			srcSvc = decodeService(v)
			b = b[m:]
		case num == 21 && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return engine.NetworkFlow{}, false, false
			}
			dstSvc = decodeService(v)
			b = b[m:]
		case num == 22 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return engine.NetworkFlow{}, false, false
			}
			dirNum = v
			b = b[m:]
		case num == 25 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return engine.NetworkFlow{}, false, false
			}
			dropDesc = v
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return engine.NetworkFlow{}, false, false
			}
			b = b[m:]
		}
	}

	proto := l4Proto
	l7Summary := ""
	switch {
	case hasHTTP:
		proto = "HTTP"
		l7Summary = l7HTTP
	case hasDNS:
		proto = "DNS"
		l7Summary = l7DNS
	}
	if proto == "" {
		proto = "TCP"
	}

	dropCode := dropDesc
	if dropCode == 0 {
		dropCode = dropRaw
	}

	out := engine.NetworkFlow{
		Timestamp:   ts,
		Verdict:     verdictName(verdictNum),
		Direction:   directionName(dirNum),
		Source:      firstNonEmptyString(srcEP, srcSvc, srcName, srcIP, "unknown"),
		Destination: firstNonEmptyString(dstEP, dstSvc, dstName, dstIP, "unknown"),
		Protocol:    proto,
		Port:        l4Port,
		L7Summary:   l7Summary,
		DropReason:  dropReasonName(verdictNum, dropCode),
	}
	return out, hasDNS, hasHTTP
}

func decodeTimestamp(b []byte) time.Time {
	var sec, nanos int64
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return time.Time{}
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return time.Time{}
			}
			if v <= math.MaxInt64 {
				sec = int64(v)
			}
			b = b[m:]
		case num == 2 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return time.Time{}
			}
			if v < 1_000_000_000 {
				nanos = int64(v)
			}
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return time.Time{}
			}
			b = b[m:]
		}
	}
	if sec == 0 && nanos == 0 {
		return time.Time{}
	}
	return time.Unix(sec, nanos).UTC()
}

func decodeIPMessage(b []byte) (src, dst string) {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			break
		}
		b = b[n:]
		if (num == 1 || num == 2) && typ == protowire.BytesType {
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				break
			}
			if num == 1 {
				src = v
			} else {
				dst = v
			}
			b = b[m:]
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			break
		}
		b = b[m:]
	}
	return src, dst
}

func decodeEndpoint(b []byte) string {
	var ns, pod string
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			break
		}
		b = b[n:]
		if (num == 3 || num == 5) && typ == protowire.BytesType {
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				break
			}
			if num == 3 {
				ns = v
			} else {
				pod = v
			}
			b = b[m:]
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			break
		}
		b = b[m:]
	}
	if ns != "" && pod != "" {
		return ns + "/" + pod
	}
	return pod
}

func decodeService(b []byte) string {
	var name, ns string
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			break
		}
		b = b[n:]
		if (num == 1 || num == 2) && typ == protowire.BytesType {
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				break
			}
			if num == 1 {
				name = v
			} else {
				ns = v
			}
			b = b[m:]
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			break
		}
		b = b[m:]
	}
	if ns != "" && name != "" {
		return ns + "/" + name
	}
	return name
}

func decodeLayer4(b []byte) (proto string, port int) {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			break
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return proto, port
			}
			return "TCP", decodeDstPort(v)
		case num == 2 && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return proto, port
			}
			return "UDP", decodeDstPort(v)
		case num == 3 && typ == protowire.BytesType:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return proto, port
			}
			return "ICMPv4", 0
		case num == 4 && typ == protowire.BytesType:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return proto, port
			}
			return "ICMPv6", 0
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return proto, port
			}
			b = b[m:]
		}
	}
	return proto, port
}

func decodeDstPort(b []byte) int {
	var dstPort int
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			break
		}
		b = b[n:]
		if num == 2 && typ == protowire.VarintType {
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				break
			}
			if v <= 65535 {
				dstPort = int(v)
			}
			b = b[m:]
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			break
		}
		b = b[m:]
	}
	return dstPort
}

func decodeLayer7(b []byte) (dnsSummary, httpSummary string, hasDNS, hasHTTP bool) {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			break
		}
		b = b[n:]
		switch {
		case num == 100 && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return dnsSummary, httpSummary, hasDNS, hasHTTP
			}
			dnsSummary = decodeDNS(v)
			hasDNS = true
			b = b[m:]
		case num == 101 && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return dnsSummary, httpSummary, hasDNS, hasHTTP
			}
			httpSummary = decodeHTTP(v)
			hasHTTP = true
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return dnsSummary, httpSummary, hasDNS, hasHTTP
			}
			b = b[m:]
		}
	}
	return dnsSummary, httpSummary, hasDNS, hasHTTP
}

func decodeDNS(b []byte) string {
	var query string
	var rcode uint64
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			break
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				return query
			}
			query = strings.TrimSpace(v)
			b = b[m:]
		case num == 6 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return query
			}
			rcode = v
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return query
			}
			b = b[m:]
		}
	}
	return fmt.Sprintf("DNS %s (%s)", query, dnsRCodeName(rcode))
}

// decodeHTTP parses HTTP metadata while deliberately discarding headers (field 5),
// userinfo, query strings, fragments, and bodies at ingress.
func decodeHTTP(b []byte) string {
	var code uint64
	var method, rawURL string
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			break
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			if m < 0 {
				break
			}
			code = v
			b = b[m:]
		case num == 2 && typ == protowire.BytesType:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				break
			}
			method = strings.ToUpper(strings.TrimSpace(v))
			b = b[m:]
		case num == 3 && typ == protowire.BytesType:
			v, m := protowire.ConsumeString(b)
			if m < 0 {
				break
			}
			rawURL = v
			b = b[m:]
		default:
			// Deliberately skip field 5 (headers) and unknown fields.
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return ""
			}
			b = b[m:]
		}
	}
	cleanPath := stripURLToPath(rawURL)
	if method == "" {
		method = "HTTP"
	}
	if code > 0 {
		return fmt.Sprintf("HTTP %s %s (%d)", method, cleanPath, code)
	}
	return fmt.Sprintf("HTTP %s %s", method, cleanPath)
}

func stripURLToPath(rawURL string) string {
	s := strings.TrimSpace(rawURL)
	if s == "" {
		return "/"
	}
	if u, err := url.Parse(s); err == nil {
		p := strings.TrimSpace(u.Path)
		if p == "" {
			return "/"
		}
		return p
	}
	if idx := strings.IndexAny(s, "?#"); idx >= 0 {
		s = s[:idx]
	}
	if s == "" {
		return "/"
	}
	return s
}

func dnsRCodeName(code uint64) string {
	switch code {
	case 0:
		return "NoError"
	case 2:
		return "SERVFAIL"
	case 3:
		return "NXDOMAIN"
	case 5:
		return "REFUSED"
	default:
		return fmt.Sprintf("RCODE_%d", code)
	}
}

func verdictName(v uint64) string {
	switch v {
	case 1, 5, 7:
		return "FORWARDED"
	case 2:
		return "DROPPED"
	case 3:
		return "ERROR"
	case 4:
		return "AUDIT"
	default:
		return "UNKNOWN"
	}
}

func directionName(d uint64) string {
	switch d {
	case 1:
		return "INGRESS"
	case 2:
		return "EGRESS"
	default:
		return "UNKNOWN"
	}
}

func dropReasonName(verdict, code uint64) string {
	if verdict != 2 && code == 0 {
		return ""
	}
	switch code {
	case 0:
		return ""
	case 132:
		return "INVALID_SOURCE_IP"
	case 133:
		return "POLICY_DENIED"
	case 139:
		return "UNSUPPORTED_L3_PROTOCOL"
	case 150:
		return "UNKNOWN_L3_TARGET_ADDRESS"
	case 155:
		return "CT_MAP_INSERTION_FAILED"
	case 158:
		return "SERVICE_BACKEND_NOT_FOUND"
	case 164:
		return "LOCAL_HOST_IS_UNREACHABLE"
	case 167:
		return "NO_MAPPING_FOR_NAT_MASQUERADE"
	case 169:
		return "FIB_LOOKUP_FAILED"
	case 171:
		return "INVALID_IDENTITY"
	case 181:
		return "POLICY_DENY"
	case 190:
		return "CT_NO_MAP_FOUND"
	case 198:
		return "DROP_RATE_LIMITED"
	default:
		return fmt.Sprintf("DROP_REASON_%d", code)
	}
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
