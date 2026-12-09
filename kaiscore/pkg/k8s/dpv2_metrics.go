package k8s

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

const (
	maxAnetdScrapeConcurrency = 4
	maxAnetdDefaultNodes      = 4
	anetdMetricsTimeout       = 2 * time.Second
	maxAnetdMetricsBytes      = int64(2 << 20) // 2 MiB hard body cap
	maxAnetdSampleCache       = 128
	maxTopDropReasons         = 10

	autopilotProxyDeniedReason = "kube-system pods/proxy denied (Autopilot RBAC); configure MCPPresetPrometheus for GMP PromQL"
)

type dropReasonKey struct {
	Reason    string
	Direction string
}

type promNodeCounters struct {
	podName         string
	nodeName        string
	scrapedAt       time.Time
	egressFlows     float64
	ingressFlows    float64
	tcpRST          float64
	icmpTotal       float64
	dnsAvailable    bool
	dnsErrors       float64
	httpL7Available bool
	http5xx         float64
	httpP95Ms       float64
	conntrackPct    float64
	bpfPressurePct  float64
	drops           map[dropReasonKey]float64
}

type anetdNodeSample struct {
	podName      string
	scrapedAt    time.Time
	egressFlows  float64
	ingressFlows float64
	tcpRST       float64
	icmpTotal    float64
	dnsErrors    float64
	http5xx      float64
	drops        map[dropReasonKey]float64
}

// NetworkSignals collects bounded, node-scoped Dataplane V2 eBPF/Hubble telemetry from kube-system anetd:9965/metrics.
func (d *DirectReader) NetworkSignals(ctx context.Context, q engine.NetworkSignalsQuery) (*engine.NetworkSignals, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d == nil {
		return unavailableNetworkSignals("direct reader unavailable"), nil
	}

	canListPods, errList := d.CanI(ctx, "kube-system", engine.GVRPods, "", "list")
	canProxyGet, errProxy := d.CanI(ctx, "kube-system", engine.GVR{Version: "v1", Resource: "pods/proxy"}, "", "get")
	if errList != nil || !canListPods || errProxy != nil || !canProxyGet {
		return unavailableNetworkSignals(autopilotProxyDeniedReason), nil
	}

	pg, ok := d.helper.(PodProxyGetter)
	if !ok || d.dyn == nil {
		return unavailableNetworkSignals("anetd metrics proxy unavailable (no Kubernetes client)"), nil
	}

	anetdPods, err := d.listAnetdPods(ctx)
	if err != nil {
		if errors.Is(err, engine.ErrForbidden) {
			return unavailableNetworkSignals(autopilotProxyDeniedReason), nil
		}
		return unavailableNetworkSignals(fmt.Sprintf("anetd metrics unavailable: %v", err)), nil
	}
	if len(anetdPods) == 0 {
		return unavailableNetworkSignals("no anetd pods found in kube-system (Dataplane V2 inactive)"), nil
	}

	healthyCount := 0
	for _, p := range anetdPods {
		if isPodRunningAndReady(p) {
			healthyCount++
		}
	}

	targets := selectAnetdTargets(anetdPods, q.NodeNames)
	if len(targets) == 0 {
		return &engine.NetworkSignals{
			Available:        false,
			Source:           "unavailable",
			HealthyAnetdPods: healthyCount,
			TotalAnetdPods:   len(anetdPods),
			DegradedReason:   "no matching anetd pods found for target nodes",
		}, nil
	}

	results, errs, forbiddenErr := d.scrapeAnetdTargets(ctx, pg, targets, q)
	if len(results) == 0 {
		reason := "anetd metrics unavailable"
		if forbiddenErr {
			reason = autopilotProxyDeniedReason
		} else if len(errs) > 0 {
			reason = fmt.Sprintf("anetd metrics unavailable (%s)", errs[0])
		}
		return &engine.NetworkSignals{
			Available:        false,
			Source:           "unavailable",
			HealthyAnetdPods: healthyCount,
			TotalAnetdPods:   len(anetdPods),
			DegradedReason:   reason,
		}, nil
	}

	sig := d.aggregateNodeCounters(results, healthyCount, len(anetdPods))
	if len(errs) > 0 {
		sig.DegradedReason = fmt.Sprintf("partial anetd scrape failure on %d/%d node(s): %s", len(errs), len(targets), errs[0])
	}
	return sig, nil
}

func unavailableNetworkSignals(reason string) *engine.NetworkSignals {
	return &engine.NetworkSignals{
		Available:      false,
		Source:         "unavailable",
		DegradedReason: reason,
	}
}

func (d *DirectReader) listAnetdPods(ctx context.Context) ([]engine.ResourceDoc, error) {
	pods, err := d.List(ctx, engine.GVRPods, engine.ListOptions{
		Namespace:     "kube-system",
		LabelSelector: "k8s-app=anetd",
	})
	if err != nil {
		return nil, err
	}
	if len(pods) > 0 {
		return pods, nil
	}
	return d.List(ctx, engine.GVRPods, engine.ListOptions{
		Namespace:     "kube-system",
		LabelSelector: "app.kubernetes.io/name=anetd",
	})
}

func selectAnetdTargets(pods []engine.ResourceDoc, nodeNames []string) []engine.ResourceDoc {
	sorted := make([]engine.ResourceDoc, len(pods))
	copy(sorted, pods)
	sort.Slice(sorted, func(i, j int) bool {
		hi, hj := isPodRunningAndReady(sorted[i]), isPodRunningAndReady(sorted[j])
		if hi != hj {
			return hi
		}
		ni, nj := podNodeName(sorted[i]), podNodeName(sorted[j])
		if ni != nj {
			return ni < nj
		}
		return sorted[i].Ref.Name < sorted[j].Ref.Name
	})

	if len(nodeNames) == 0 {
		if len(sorted) > maxAnetdDefaultNodes {
			return sorted[:maxAnetdDefaultNodes]
		}
		return sorted
	}

	wantNodes := make(map[string]bool, len(nodeNames))
	for _, n := range nodeNames {
		if trimmed := strings.TrimSpace(n); trimmed != "" {
			wantNodes[trimmed] = true
		}
	}
	if len(wantNodes) == 0 {
		if len(sorted) > maxAnetdDefaultNodes {
			return sorted[:maxAnetdDefaultNodes]
		}
		return sorted
	}

	var matched []engine.ResourceDoc
	seenNode := make(map[string]bool, len(wantNodes))
	for _, p := range sorted {
		nn := podNodeName(p)
		if wantNodes[nn] && !seenNode[nn] {
			seenNode[nn] = true
			matched = append(matched, p)
		}
	}
	return matched
}

type nodeScrapeOutcome struct {
	counters  *promNodeCounters
	err       error
	forbidden bool
}

func (d *DirectReader) scrapeAnetdTargets(
	ctx context.Context,
	pg PodProxyGetter,
	targets []engine.ResourceDoc,
	q engine.NetworkSignalsQuery,
) ([]*promNodeCounters, []string, bool) {
	sem := make(chan struct{}, maxAnetdScrapeConcurrency)
	outcomes := make([]nodeScrapeOutcome, len(targets))
	var wg sync.WaitGroup

	for i, pod := range targets {
		wg.Add(1)
		go func(idx int, p engine.ResourceDoc) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				outcomes[idx] = nodeScrapeOutcome{err: ctx.Err()}
				return
			}

			nodeCtx, cancel := context.WithTimeout(ctx, anetdMetricsTimeout)
			defer cancel()

			body, status, err := pg.ProxyGet(nodeCtx, "kube-system", p.Ref.Name, "9965", "metrics", maxAnetdMetricsBytes)
			if err != nil {
				outcomes[idx] = nodeScrapeOutcome{
					err:       fmt.Errorf("%s: %w", p.Ref.Name, err),
					forbidden: status == 403 || errors.Is(err, engine.ErrForbidden),
				}
				return
			}
			parsed, err := parsePrometheusText(body, q.Namespace, q.PodNames)
			if err != nil {
				outcomes[idx] = nodeScrapeOutcome{err: fmt.Errorf("%s: %w", p.Ref.Name, err)}
				return
			}
			parsed.podName = p.Ref.Name
			parsed.nodeName = podNodeName(p)
			parsed.scrapedAt = time.Now()
			outcomes[idx] = nodeScrapeOutcome{counters: parsed}
		}(i, pod)
	}
	wg.Wait()

	var okResults []*promNodeCounters
	var errMsgs []string
	allForbidden := true
	sawErr := false
	for _, o := range outcomes {
		if o.counters != nil {
			okResults = append(okResults, o.counters)
			allForbidden = false
			continue
		}
		if o.err != nil {
			sawErr = true
			if !o.forbidden {
				allForbidden = false
			}
			errMsgs = append(errMsgs, o.err.Error())
		}
	}
	return okResults, errMsgs, sawErr && allForbidden
}

func (d *DirectReader) aggregateNodeCounters(results []*promNodeCounters, healthy, total int) *engine.NetworkSignals {
	sig := &engine.NetworkSignals{
		Available:        true,
		Source:           "anetd-metrics",
		HealthyAnetdPods: healthy,
		TotalAnetdPods:   total,
		ScrapedNodes:     len(results),
	}

	dropTotals := make(map[dropReasonKey]float64)
	dropRates := make(map[dropReasonKey]float64)

	d.anetdMu.Lock()
	if d.anetdSamples == nil {
		d.anetdSamples = make(map[string]anetdNodeSample)
	}
	for _, cur := range results {
		sig.DNSAvailable = sig.DNSAvailable || cur.dnsAvailable
		sig.HTTPL7Available = sig.HTTPL7Available || cur.httpL7Available
		if cur.conntrackPct > sig.ConntrackUsagePct {
			sig.ConntrackUsagePct = cur.conntrackPct
		}
		if cur.bpfPressurePct > sig.BPFMapPressurePct {
			sig.BPFMapPressurePct = cur.bpfPressurePct
		}
		if cur.httpP95Ms > sig.HTTPP95Ms {
			sig.HTTPP95Ms = cur.httpP95Ms
		}
		for dk, v := range cur.drops {
			dropTotals[dk] += v
		}

		cacheKey := d.contextName + "|" + cur.nodeName
		prev, hasPrev := d.anetdSamples[cacheKey]
		if hasPrev && prev.podName == cur.podName && cur.scrapedAt.After(prev.scrapedAt) {
			dt := cur.scrapedAt.Sub(prev.scrapedAt).Seconds()
			if dt > 0 {
				sig.EgressFlowsPerS += clampedCounterDelta(prev.egressFlows, cur.egressFlows) / dt
				sig.IngressFlowsPerS += clampedCounterDelta(prev.ingressFlows, cur.ingressFlows) / dt
				sig.TCPRSTRatePerS += clampedCounterDelta(prev.tcpRST, cur.tcpRST) / dt
				sig.ICMPRatePerS += clampedCounterDelta(prev.icmpTotal, cur.icmpTotal) / dt
				sig.DNSErrorRatePerS += clampedCounterDelta(prev.dnsErrors, cur.dnsErrors) / dt
				sig.HTTP5xxRatePerS += clampedCounterDelta(prev.http5xx, cur.http5xx) / dt
				for dk, curDrop := range cur.drops {
					r := clampedCounterDelta(prev.drops[dk], curDrop) / dt
					dropRates[dk] += r
					sig.DropRatePerS += r
				}
			}
		}

		if len(d.anetdSamples) >= maxAnetdSampleCache {
			evictOldestSample(d.anetdSamples)
		}
		copiedDrops := make(map[dropReasonKey]float64, len(cur.drops))
		for k, v := range cur.drops {
			copiedDrops[k] = v
		}
		d.anetdSamples[cacheKey] = anetdNodeSample{
			podName:      cur.podName,
			scrapedAt:    cur.scrapedAt,
			egressFlows:  cur.egressFlows,
			ingressFlows: cur.ingressFlows,
			tcpRST:       cur.tcpRST,
			icmpTotal:    cur.icmpTotal,
			dnsErrors:    cur.dnsErrors,
			http5xx:      cur.http5xx,
			drops:        copiedDrops,
		}
	}
	d.anetdMu.Unlock()

	if len(dropTotals) > 0 {
		top := make([]engine.DropReasonCount, 0, len(dropTotals))
		for dk, totalVal := range dropTotals {
			var tot uint64
			if totalVal > 0 && !math.IsNaN(totalVal) && !math.IsInf(totalVal, 0) {
				tot = uint64(math.Round(totalVal))
			}
			top = append(top, engine.DropReasonCount{
				Reason:    dk.Reason,
				Direction: dk.Direction,
				RatePerS:  dropRates[dk],
				Total:     tot,
			})
		}
		sort.Slice(top, func(i, j int) bool {
			if top[i].RatePerS != top[j].RatePerS {
				return top[i].RatePerS > top[j].RatePerS
			}
			if top[i].Total != top[j].Total {
				return top[i].Total > top[j].Total
			}
			if top[i].Direction != top[j].Direction {
				return top[i].Direction < top[j].Direction
			}
			return top[i].Reason < top[j].Reason
		})
		if len(top) > maxTopDropReasons {
			top = top[:maxTopDropReasons]
		}
		sig.TopDropReasons = top
	}
	return sig
}

func clampedCounterDelta(prev, cur float64) float64 {
	if math.IsNaN(cur) || math.IsInf(cur, 0) || cur < 0 {
		return 0
	}
	if math.IsNaN(prev) || math.IsInf(prev, 0) || prev < 0 || cur < prev {
		return cur
	}
	return cur - prev
}

func evictOldestSample(samples map[string]anetdNodeSample) {
	var oldestKey string
	var oldestTime time.Time
	first := true
	for k, v := range samples {
		if first || v.scrapedAt.Before(oldestTime) {
			oldestKey = k
			oldestTime = v.scrapedAt
			first = false
		}
	}
	if oldestKey != "" {
		delete(samples, oldestKey)
	}
}

func isPodRunningAndReady(doc engine.ResourceDoc) bool {
	st, ok := doc.Raw["status"].(map[string]any)
	if !ok {
		return false
	}
	phase, _ := st["phase"].(string)
	if !strings.EqualFold(phase, "Running") {
		return false
	}
	conds, ok := st["conditions"].([]any)
	if !ok || len(conds) == 0 {
		return true
	}
	for _, rawC := range conds {
		cm, ok := rawC.(map[string]any)
		if !ok {
			continue
		}
		if t, _ := cm["type"].(string); strings.EqualFold(t, "Ready") {
			s, _ := cm["status"].(string)
			return strings.EqualFold(s, "True")
		}
	}
	return false
}

func podNodeName(doc engine.ResourceDoc) string {
	spec, ok := doc.Raw["spec"].(map[string]any)
	if !ok {
		return ""
	}
	nn, _ := spec["nodeName"].(string)
	return strings.TrimSpace(nn)
}

type histBucket struct {
	le    float64
	count float64
}

// parsePrometheusText parses Prometheus text exposition format 0.0.4 safely in pure Go.
func parsePrometheusText(body []byte, nsFilter string, podFilter []string) (*promNodeCounters, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, errors.New("empty prometheus metrics body")
	}

	wantNS := strings.TrimSpace(nsFilter)
	var wantPods map[string]bool
	if len(podFilter) > 0 {
		wantPods = make(map[string]bool, len(podFilter))
		for _, p := range podFilter {
			if tp := strings.TrimSpace(p); tp != "" {
				wantPods[tp] = true
			}
		}
	}

	out := &promNodeCounters{
		drops: make(map[dropReasonKey]float64),
	}
	hubbleDrops := make(map[dropReasonKey]float64)
	ciliumDrops := make(map[dropReasonKey]float64)
	var httpBuckets []histBucket

	lines := strings.Split(string(body), "\n")
	validLines := 0
	for _, rawLine := range lines {
		line := strings.TrimSpace(strings.TrimSuffix(rawLine, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		metricName, labels, val, err := parsePrometheusLine(line)
		if err != nil {
			return nil, fmt.Errorf("malformed prometheus text: %w", err)
		}
		validLines++

		if math.IsNaN(val) || math.IsInf(val, 0) {
			continue
		}
		if !matchesWorkloadFilter(labels, wantNS, wantPods) {
			continue
		}

		switch metricName {
		case "pod_flow_egress_flows_count":
			out.egressFlows += val
		case "pod_flow_ingress_flows_count":
			out.ingressFlows += val
		case "hubble_drop_total":
			dk := extractDropKey(labels)
			hubbleDrops[dk] += val
		case "cilium_drop_count_total":
			dk := extractDropKey(labels)
			ciliumDrops[dk] += val
		case "hubble_tcp_flags_total":
			if strings.EqualFold(labels["flag"], "RST") {
				out.tcpRST += val
			}
		case "hubble_icmp_total":
			out.icmpTotal += val
		case "hubble_flows_processed_total":
			observeProcessedFlowSample(out, labels, val)
		case "hubble_dns_queries_total", "hubble_dns_responses_total":
			out.dnsAvailable = true
			if isDNSErrorLabels(labels) {
				out.dnsErrors += val
			}
		case "hubble_http_requests_total", "cilium_http_requests_total":
			out.httpL7Available = true
			if isHTTP5xx(labels) {
				out.http5xx += val
			}
		case "hubble_http_request_duration_seconds_bucket", "cilium_http_request_duration_seconds_bucket":
			out.httpL7Available = true
			if le, ok := parseHistogramBound(labels["le"]); ok {
				httpBuckets = append(httpBuckets, histBucket{le: le, count: val})
			}
		case "cilium_bpf_map_pressure":
			pct := normalizeRatioToPct(val)
			if pct > out.bpfPressurePct {
				out.bpfPressurePct = pct
			}
			mapName := strings.ToLower(labels["map_name"] + " " + labels["map"])
			if strings.Contains(mapName, "ct") || strings.Contains(mapName, "conntrack") {
				if pct > out.conntrackPct {
					out.conntrackPct = pct
				}
			}
		case "cilium_bpf_ct_usage_ratio", "cilium_conntrack_usage_ratio":
			pct := normalizeRatioToPct(val)
			if pct > out.conntrackPct {
				out.conntrackPct = pct
			}
		case "hubble_port_distribution_total", "cilium_bpf_map_ops_total":
			// Validated and parsed cleanly without panicking.
		}
	}

	if validLines == 0 {
		return nil, errors.New("no prometheus sample lines found")
	}
	if len(hubbleDrops) > 0 {
		out.drops = hubbleDrops
	} else {
		out.drops = ciliumDrops
	}
	if len(httpBuckets) > 0 {
		out.httpP95Ms = estimateQuantileMs(httpBuckets, 0.95)
	}
	return out, nil
}

func matchesWorkloadFilter(labels map[string]string, wantNS string, wantPods map[string]bool) bool {
	if wantNS != "" {
		if ns := strings.TrimSpace(labels["namespace"]); ns != "" && ns != wantNS {
			return false
		}
	}
	if len(wantPods) > 0 {
		pod := strings.TrimSpace(labels["pod"])
		if pod == "" {
			pod = strings.TrimSpace(labels["pod_name"])
		}
		if pod != "" && !wantPods[pod] {
			return false
		}
	}
	return true
}

func extractDropKey(labels map[string]string) dropReasonKey {
	reason := strings.TrimSpace(labels["reason"])
	if reason == "" {
		reason = "UNKNOWN"
	}
	dir := strings.ToLower(strings.TrimSpace(labels["direction"]))
	switch dir {
	case "ingress", "egress":
	default:
		dir = "unknown"
	}
	return dropReasonKey{Reason: reason, Direction: dir}
}

func observeProcessedFlowSample(out *promNodeCounters, labels map[string]string, val float64) {
	flowType := strings.ToUpper(strings.TrimSpace(labels["type"]))
	proto := strings.ToUpper(strings.TrimSpace(labels["protocol"]))
	subtype := strings.ToUpper(strings.TrimSpace(labels["subtype"]))
	verdict := strings.ToUpper(strings.TrimSpace(labels["verdict"]))

	if flowType == "DNS" || proto == "DNS" || subtype == "DNS" {
		out.dnsAvailable = true
		if isDNSErrorLabels(labels) || verdict == "DROPPED" || verdict == "ERROR" {
			out.dnsErrors += val
		}
	}
	if flowType == "HTTP" || proto == "HTTP" || subtype == "HTTP" {
		out.httpL7Available = true
		if isHTTP5xx(labels) {
			out.http5xx += val
		}
	}
}

func isDNSErrorLabels(labels map[string]string) bool {
	rcode := strings.TrimSpace(labels["rcode"])
	if rcode != "" && !strings.EqualFold(rcode, "NoError") && rcode != "0" {
		return true
	}
	verdict := strings.ToUpper(strings.TrimSpace(labels["verdict"]))
	return verdict == "DROPPED" || verdict == "ERROR"
}

func isHTTP5xx(labels map[string]string) bool {
	for _, k := range []string{"status", "code", "status_code"} {
		v := strings.TrimSpace(labels[k])
		if strings.HasPrefix(v, "5") && len(v) == 3 {
			return true
		}
	}
	return false
}

func normalizeRatioToPct(val float64) float64 {
	if val <= 0 || math.IsNaN(val) || math.IsInf(val, 0) {
		return 0
	}
	if val <= 1.0 {
		return val * 100.0
	}
	if val > 100.0 {
		return 100.0
	}
	return val
}

func parseHistogramBound(raw string) (float64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	if s == "+Inf" || s == "+inf" {
		return math.Inf(1), true
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || v < 0 {
		return 0, false
	}
	return v, true
}

func estimateQuantileMs(buckets []histBucket, q float64) float64 { //nolint:unparam // generic histogram quantile helper; p95 is the current caller
	merged := make(map[float64]float64, len(buckets))
	for _, b := range buckets {
		merged[b.le] += b.count
	}
	sorted := make([]histBucket, 0, len(merged))
	for le, c := range merged {
		sorted = append(sorted, histBucket{le: le, count: c})
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].le < sorted[j].le })
	if len(sorted) == 0 {
		return 0
	}
	total := sorted[len(sorted)-1].count
	if total <= 0 {
		return 0
	}
	target := total * q
	var prevLE, prevCount float64
	for _, b := range sorted {
		if math.IsInf(b.le, 1) {
			return prevLE * 1000.0
		}
		if b.count >= target {
			bucketCount := b.count - prevCount
			if bucketCount <= 0 {
				return b.le * 1000.0
			}
			frac := (target - prevCount) / bucketCount
			return (prevLE + frac*(b.le-prevLE)) * 1000.0
		}
		prevLE = b.le
		prevCount = b.count
	}
	return prevLE * 1000.0
}

func parsePrometheusLine(line string) (string, map[string]string, float64, error) {
	i := 0
	for i < len(line) && isMetricNameChar(line[i], i == 0) {
		i++
	}
	if i == 0 {
		return "", nil, 0, errors.New("invalid metric name")
	}
	name := line[:i]
	rest := strings.TrimSpace(line[i:])

	var labels map[string]string
	if strings.HasPrefix(rest, "{") {
		endIdx, parsed, err := parsePrometheusLabels(rest)
		if err != nil {
			return "", nil, 0, err
		}
		labels = parsed
		rest = strings.TrimSpace(rest[endIdx+1:])
	}

	fields := strings.Fields(rest)
	if len(fields) == 0 || len(fields) > 2 {
		return "", nil, 0, errors.New("missing or extra sample tokens")
	}
	val, err := parsePromFloat(fields[0])
	if err != nil {
		return "", nil, 0, err
	}
	return name, labels, val, nil
}

func parsePrometheusLabels(s string) (int, map[string]string, error) {
	labels := make(map[string]string)
	i := 1 // skip '{'
	n := len(s)
	for i < n {
		for i < n && (s[i] == ' ' || s[i] == '\t' || s[i] == ',') {
			i++
		}
		if i < n && s[i] == '}' {
			return i, labels, nil
		}
		keyStart := i
		for i < n && isLabelNameChar(s[i], i == keyStart) {
			i++
		}
		if i == keyStart || i >= n || s[i] != '=' {
			return 0, nil, errors.New("invalid label key")
		}
		key := s[keyStart:i]
		i++ // skip '='
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= n || s[i] != '"' {
			return 0, nil, errors.New("expected quoted label value")
		}
		i++ // skip opening '"'
		var valBuf strings.Builder
		closed := false
		for i < n {
			ch := s[i]
			if ch == '\\' && i+1 < n {
				next := s[i+1]
				switch next {
				case 'n':
					valBuf.WriteByte('\n')
				case '\\', '"':
					valBuf.WriteByte(next)
				default:
					valBuf.WriteByte(next)
				}
				i += 2
				continue
			}
			if ch == '"' {
				closed = true
				i++
				break
			}
			valBuf.WriteByte(ch)
			i++
		}
		if !closed {
			return 0, nil, errors.New("unterminated label value")
		}
		labels[key] = valBuf.String()
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i < n && s[i] == ',' {
			i++
			continue
		}
		if i < n && s[i] == '}' {
			return i, labels, nil
		}
		return 0, nil, errors.New("expected ',' or '}' after label")
	}
	return 0, nil, errors.New("unclosed label set")
}

func parsePromFloat(raw string) (float64, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "nan":
		return math.NaN(), nil
	case "+inf", "inf":
		return math.Inf(1), nil
	case "-inf":
		return math.Inf(-1), nil
	}
	return strconv.ParseFloat(raw, 64)
}

func isMetricNameChar(c byte, first bool) bool {
	if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == ':' {
		return true
	}
	return !first && c >= '0' && c <= '9'
}

func isLabelNameChar(c byte, first bool) bool {
	if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' {
		return true
	}
	return !first && c >= '0' && c <= '9'
}
