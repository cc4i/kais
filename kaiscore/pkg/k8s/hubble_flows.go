package k8s

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

const (
	defaultHubbleRelayAddr = "localhost:4245"
	hubbleRelayEnvVar      = "KAIS_HUBBLE_RELAY_ADDR"
	hubbleGetFlowsMethod   = "/observer.Observer/GetFlows"

	defaultHubbleFlowLimit = 50
	maxHubbleFlowLimit     = 200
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
// L7 HTTP query strings, headers, and packet bodies are stripped at ingress.
func (d *DirectReader) GetFlows(ctx context.Context, q engine.FlowQuery) (*engine.FlowSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	limit := clampFlowLimit(q.Limit)
	addr, _ := resolveHubbleEndpoint()
	host := extractEndpointHost(addr)
	if d != nil && d.isAirgapped() && !config.IsAllowedAirgappedHost(host) {
		return &engine.FlowSnapshot{
			Available:      false,
			Source:         "unavailable",
			DegradedReason: fmt.Sprintf("airgapped mode blocks non-local Hubble Relay endpoint %q", addr),
		}, nil
	}

	target := normalizeHubbleTarget(addr)
	conn, err := grpc.NewClient(target, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return unavailableFlows(addr, err), nil
	}
	defer func() { _ = conn.Close() }()

	callCtx, cancel := context.WithTimeout(ctx, hubbleCallTimeout)
	defer cancel()

	desc := &grpc.StreamDesc{StreamName: "GetFlows", ServerStreams: true}
	stream, err := conn.NewStream(callCtx, desc, hubbleGetFlowsMethod, grpc.ForceCodec(rawProtoCodec{}))
	if err != nil {
		return unavailableFlows(addr, err), nil
	}

	reqFrame := rawProtoFrame(encodeGetFlowsRequest(limit, q))
	if err := stream.SendMsg(&reqFrame); err != nil {
		return unavailableFlows(addr, err), nil
	}
	if err := stream.CloseSend(); err != nil {
		return unavailableFlows(addr, err), nil
	}

	snap := &engine.FlowSnapshot{
		Available: true,
		Source:    "hubble-grpc",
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
				return unavailableFlows(addr, recvErr), nil
			}
			snap.DegradedReason = fmt.Sprintf("hubble stream interrupted after %d flow(s): %v", len(snap.Flows), recvErr)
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

func unavailableFlows(addr string, err error) *engine.FlowSnapshot {
	return &engine.FlowSnapshot{
		Available:      false,
		Source:         "unavailable",
		DegradedReason: fmt.Sprintf("hubble-relay unavailable at %s (%v); start port-forward or configure MCPPresetHubble", addr, err),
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
