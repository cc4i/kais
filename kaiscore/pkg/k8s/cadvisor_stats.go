package k8s

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

const (
	maxCAdvisorNodes       = 8
	maxCAdvisorConcurrency = 4
	cadvisorPerNodeTimeout = 2 * time.Second
	cadvisorTotalBudget    = 5 * time.Second
	maxCAdvisorBodyBytes   = int64(2 << 20) // 2 MiB hard body cap
	maxCAdvisorSampleCache = 4096

	cadvisorProxySubPath  = "metrics/cadvisor"
	cadvisorRBACDeniedMsg = "kubelet nodes/proxy denied (RBAC); configure MCPPresetPrometheus for GMP PromQL"
)

var reRFC1123NodeName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

type cadvisorSampleKey struct {
	contextName string
	node        string
	namespace   string
	pod         string
	container   string
}

type cadvisorCounterSample struct {
	periods   uint64
	throttled uint64
	seenAt    time.Time
}

type cadvisorNodeOutcome struct {
	samples   []engine.ContainerStatsSample
	errMsg    string
	forbidden bool
	ok        bool
}

type cadvisorMetricKind uint8

const (
	cadvisorMetricUnknown cadvisorMetricKind = iota
	cadvisorMetricCFSPeriods
	cadvisorMetricCFSThrottled
	cadvisorMetricMemoryWorkingSet
	cadvisorMetricMemorySpecLimit
)

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func isValidNodeName(name string) bool {
	return len(name) >= 1 && len(name) <= 253 && reRFC1123NodeName.MatchString(name)
}

func scrubK8sErrorText(s string) string {
	if s == "" {
		return ""
	}
	out := redact.SanitizeURLsInText(s)
	scrubber := redact.DefaultScrubber()
	out = scrubber.ScrubExplicitPatterns(out)
	out = scrubber.ScrubInlineKV(out)
	return out
}

func unavailableNodeStats(reason string) *engine.NodeStatsSnapshot {
	return &engine.NodeStatsSnapshot{
		Timestamp:      time.Now().UTC(),
		Available:      false,
		DegradedReason: scrubK8sErrorText(reason),
	}
}

func joinDegradedNotes(primary string, extras []string) string {
	notes := make([]string, 0, 1+len(extras))
	if primary != "" {
		notes = append(notes, primary)
	}
	for _, e := range extras {
		if e != "" {
			notes = append(notes, e)
		}
	}
	return strings.Join(notes, "; ")
}

// NodeStats scrapes bounded kubelet /metrics/cadvisor telemetry across up to 8 validated
// nodes with cluster-scoped nodes/proxy RBAC preflight, streaming prefix filtering, and
// windowed delta CFS throttling ratio computation.
func (d *DirectReader) NodeStats(ctx context.Context, nodeNames []string) (*engine.NodeStatsSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d == nil {
		return unavailableNodeStats("direct reader unavailable"), nil
	}

	seen := make(map[string]bool, len(nodeNames))
	validNodes := make([]string, 0, len(nodeNames))
	invalidCount := 0
	for _, raw := range nodeNames {
		if raw == "" {
			continue
		}
		if !isValidNodeName(raw) {
			invalidCount++
			continue
		}
		if !seen[raw] {
			seen[raw] = true
			validNodes = append(validNodes, raw)
		}
	}
	sort.Strings(validNodes)

	var preNotes []string
	if invalidCount > 0 {
		preNotes = append(preNotes, fmt.Sprintf("rejected %d invalid node name(s)", invalidCount))
	}
	if len(validNodes) == 0 {
		if invalidCount > 0 {
			return unavailableNodeStats(strings.Join(preNotes, "; ")), nil
		}
		return unavailableNodeStats("no target nodes specified"), nil
	}
	if len(validNodes) > maxCAdvisorNodes {
		preNotes = append(preNotes, fmt.Sprintf("capped cAdvisor scrape to %d of %d nodes", maxCAdvisorNodes, len(validNodes)))
		validNodes = validNodes[:maxCAdvisorNodes]
	}

	totalCtx, totalCancel := context.WithTimeout(ctx, cadvisorTotalBudget)
	defer totalCancel()

	allowed, canIErr := d.CanI(totalCtx, "", engine.GVR{Version: "v1", Resource: "nodes/proxy"}, "", "get")
	if canIErr != nil {
		reason := fmt.Sprintf("kubelet nodes/proxy CanI check failed: %s", scrubK8sErrorText(canIErr.Error()))
		return unavailableNodeStats(joinDegradedNotes(reason, preNotes)), nil
	}
	if !allowed {
		return unavailableNodeStats(joinDegradedNotes(cadvisorRBACDeniedMsg, preNotes)), nil
	}

	pg, ok := d.helper.(NodeProxyGetter)
	if !ok {
		return unavailableNodeStats(joinDegradedNotes("kubelet cAdvisor proxy unavailable (no node proxy client)", preNotes)), nil
	}

	outcomes := d.scrapeCAdvisorNodes(totalCtx, pg, validNodes)

	var rawSamples []engine.ContainerStatsSample
	var errMsgs []string
	scrapedOK := 0
	sawErr := false
	allForbidden := true
	for _, o := range outcomes {
		if o.ok {
			scrapedOK++
			allForbidden = false
			rawSamples = append(rawSamples, o.samples...)
			continue
		}
		if o.errMsg != "" {
			sawErr = true
			if !o.forbidden {
				allForbidden = false
			}
			errMsgs = append(errMsgs, o.errMsg)
		}
	}

	if scrapedOK == 0 {
		reason := "kubelet cAdvisor metrics unavailable"
		if sawErr && allForbidden {
			reason = cadvisorRBACDeniedMsg
		} else if len(errMsgs) > 0 {
			reason = fmt.Sprintf("kubelet cAdvisor metrics unavailable (%s)", errMsgs[0])
		}
		return unavailableNodeStats(joinDegradedNotes(reason, preNotes)), nil
	}

	now := time.Now().UTC()
	containers := d.applyCAdvisorDeltas(rawSamples, now)
	sort.Slice(containers, func(i, j int) bool {
		if containers[i].Node != containers[j].Node {
			return containers[i].Node < containers[j].Node
		}
		if containers[i].Namespace != containers[j].Namespace {
			return containers[i].Namespace < containers[j].Namespace
		}
		if containers[i].Pod != containers[j].Pod {
			return containers[i].Pod < containers[j].Pod
		}
		return containers[i].Container < containers[j].Container
	})

	var notes []string
	notes = append(notes, preNotes...)
	if len(errMsgs) > 0 {
		notes = append(notes, fmt.Sprintf("partial cAdvisor scrape failure on %d/%d node(s): %s", len(errMsgs), len(validNodes), errMsgs[0]))
	}

	return &engine.NodeStatsSnapshot{
		Timestamp:      now,
		Available:      true,
		DegradedReason: scrubK8sErrorText(strings.Join(notes, "; ")),
		ScrapedNodes:   scrapedOK,
		Containers:     containers,
	}, nil
}

func (d *DirectReader) scrapeCAdvisorNodes(ctx context.Context, pg NodeProxyGetter, nodes []string) []cadvisorNodeOutcome {
	sem := make(chan struct{}, maxCAdvisorConcurrency)
	outcomes := make([]cadvisorNodeOutcome, len(nodes))
	var wg sync.WaitGroup

	for i, nodeName := range nodes {
		wg.Add(1)
		go func(idx int, node string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				outcomes[idx] = cadvisorNodeOutcome{
					errMsg: fmt.Sprintf("%s: %s", node, scrubK8sErrorText(ctx.Err().Error())),
				}
				return
			}

			nodeCtx, cancel := context.WithTimeout(ctx, cadvisorPerNodeTimeout)
			defer cancel()

			body, status, err := pg.NodeProxyGet(nodeCtx, node, cadvisorProxySubPath)
			if err != nil {
				outcomes[idx] = cadvisorNodeOutcome{
					errMsg:    fmt.Sprintf("%s: %s", node, scrubK8sErrorText(err.Error())),
					forbidden: status == http.StatusForbidden || errors.Is(err, engine.ErrForbidden),
				}
				return
			}

			defer func() { _ = body.Close() }()
			samples, parseErr := parseCAdvisorMetrics(body, node)
			if parseErr != nil {
				outcomes[idx] = cadvisorNodeOutcome{
					errMsg: fmt.Sprintf("%s: %s", node, scrubK8sErrorText(parseErr.Error())),
				}
				return
			}

			outcomes[idx] = cadvisorNodeOutcome{
				samples: samples,
				ok:      true,
			}
		}(i, nodeName)
	}

	wg.Wait()
	return outcomes
}

func (d *DirectReader) applyCAdvisorDeltas(samples []engine.ContainerStatsSample, now time.Time) []engine.ContainerStatsSample {
	d.cadvisorMu.Lock()
	defer d.cadvisorMu.Unlock()

	if d.cadvisorSamples == nil {
		d.cadvisorSamples = make(map[cadvisorSampleKey]cadvisorCounterSample)
	}

	out := make([]engine.ContainerStatsSample, len(samples))
	for i, s := range samples {
		curPeriods := s.CFSPeriods
		curThrottled := s.CFSThrottled
		key := cadvisorSampleKey{
			contextName: d.contextName,
			node:        s.Node,
			namespace:   s.Namespace,
			pod:         s.Pod,
			container:   s.Container,
		}

		effPeriods := curPeriods
		effThrottled := curThrottled
		if prev, ok := d.cadvisorSamples[key]; ok {
			if curPeriods > prev.periods && curThrottled >= prev.throttled {
				effPeriods = curPeriods - prev.periods
				effThrottled = curThrottled - prev.throttled
			}
		}

		s.CFSPeriods = effPeriods
		s.CFSThrottled = effThrottled
		s.CFSThrottlePct = computeCAdvisorCFSThrottlePct(effPeriods, effThrottled)
		out[i] = s

		if curPeriods > 0 || curThrottled > 0 {
			if _, exists := d.cadvisorSamples[key]; !exists && len(d.cadvisorSamples) >= maxCAdvisorSampleCache {
				evictOldestCAdvisorSample(d.cadvisorSamples)
			}
			d.cadvisorSamples[key] = cadvisorCounterSample{
				periods:   curPeriods,
				throttled: curThrottled,
				seenAt:    now,
			}
		}
	}
	return out
}

func computeCAdvisorCFSThrottlePct(periods, throttled uint64) float64 {
	if periods == 0 {
		return 0
	}
	pct := (float64(throttled) / float64(periods)) * 100.0
	if math.IsNaN(pct) || pct < 0 {
		return 0
	}
	if math.IsInf(pct, 1) || pct > 100 {
		return 100
	}
	return math.Round(pct*100) / 100
}

func evictOldestCAdvisorSample(samples map[cadvisorSampleKey]cadvisorCounterSample) {
	var oldestKey cadvisorSampleKey
	var oldestTime time.Time
	first := true
	for k, v := range samples {
		if first || v.seenAt.Before(oldestTime) {
			oldestKey = k
			oldestTime = v.seenAt
			first = false
		}
	}
	if !first {
		delete(samples, oldestKey)
	}
}

func matchCAdvisorMetricPrefix(line string) (cadvisorMetricKind, bool) {
	switch {
	case hasCAdvisorMetricPrefix(line, "container_cpu_cfs_periods_total"):
		return cadvisorMetricCFSPeriods, true
	case hasCAdvisorMetricPrefix(line, "container_cpu_cfs_throttled_periods_total"):
		return cadvisorMetricCFSThrottled, true
	case hasCAdvisorMetricPrefix(line, "container_memory_working_set_bytes"):
		return cadvisorMetricMemoryWorkingSet, true
	case hasCAdvisorMetricPrefix(line, "container_spec_memory_limit_bytes"):
		return cadvisorMetricMemorySpecLimit, true
	default:
		return cadvisorMetricUnknown, false
	}
}

func hasCAdvisorMetricPrefix(line, name string) bool {
	if !strings.HasPrefix(line, name) || len(line) <= len(name) {
		return false
	}
	next := line[len(name)]
	return next == '{' || next == ' ' || next == '\t'
}

type containerKey struct {
	namespace string
	pod       string
	container string
}

// parseCAdvisorMetrics performs a bounded streaming line-by-line parse of kubelet
// /metrics/cadvisor Prometheus text, prefix-filtering to the four target CFS and memory
// metrics while skipping pause ("POD") and empty containers and treating limitBytes <= 0 as 0.
func parseCAdvisorMetrics(r io.Reader, nodeName string) ([]engine.ContainerStatsSample, error) {
	if r == nil {
		return nil, errors.New("empty cadvisor metrics stream")
	}

	lr := &countingReader{r: io.LimitReader(r, maxCAdvisorBodyBytes+1)}
	br := bufio.NewReaderSize(lr, 32*1024)

	byContainer := make(map[containerKey]*engine.ContainerStatsSample)
	sawValidPromLine := false

	processLine := func(rawLine string) error {
		line := strings.TrimSpace(strings.TrimSuffix(rawLine, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			return nil
		}
		if !isMetricNameChar(line[0], true) {
			return errors.New("malformed prometheus metrics body")
		}
		sawValidPromLine = true

		kind, ok := matchCAdvisorMetricPrefix(line)
		if !ok {
			return nil
		}

		_, labels, val, err := parsePrometheusLine(line)
		if err != nil {
			return fmt.Errorf("malformed cadvisor metric line: %w", err)
		}

		ns := strings.TrimSpace(labels["namespace"])
		pod := strings.TrimSpace(labels["pod"])
		if pod == "" {
			pod = strings.TrimSpace(labels["pod_name"])
		}
		container, hasContainer := labels["container"]
		if !hasContainer {
			container = labels["container_name"]
		}
		container = strings.TrimSpace(container)

		if ns == "" || pod == "" || container == "" || container == "POD" {
			return nil
		}

		key := containerKey{namespace: ns, pod: pod, container: container}
		entry := byContainer[key]
		if entry == nil {
			entry = &engine.ContainerStatsSample{
				Namespace: ns,
				Pod:       pod,
				Container: container,
				Node:      nodeName,
			}
			byContainer[key] = entry
		}

		switch kind {
		case cadvisorMetricCFSPeriods:
			if v, ok := parseUint64Metric(val); ok && v > entry.CFSPeriods {
				entry.CFSPeriods = v
			}
		case cadvisorMetricCFSThrottled:
			if v, ok := parseUint64Metric(val); ok && v > entry.CFSThrottled {
				entry.CFSThrottled = v
			}
		case cadvisorMetricMemoryWorkingSet:
			if v, ok := parseInt64Metric(val); ok && v > entry.WorkingSetBytes {
				entry.WorkingSetBytes = v
			}
		case cadvisorMetricMemorySpecLimit:
			if val <= 0 {
				return nil
			}
			if v, ok := parseInt64Metric(val); ok && v > entry.MemoryLimitBytes {
				entry.MemoryLimitBytes = v
			}
		}
		return nil
	}

	for {
		rawLine, readErr := br.ReadString('\n')
		if lr.n > maxCAdvisorBodyBytes {
			return nil, fmt.Errorf("cadvisor metrics exceeded %d bytes cap", maxCAdvisorBodyBytes)
		}
		if len(rawLine) > 0 {
			if err := processLine(rawLine); err != nil {
				return nil, err
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return nil, readErr
		}
	}

	if !sawValidPromLine {
		return nil, errors.New("no prometheus sample lines found")
	}

	samples := make([]engine.ContainerStatsSample, 0, len(byContainer))
	for _, entry := range byContainer {
		samples = append(samples, *entry)
	}
	return samples, nil
}

func parseUint64Metric(val float64) (uint64, bool) {
	if math.IsNaN(val) || math.IsInf(val, 0) || val < 0 {
		return 0, false
	}
	if val >= float64(math.MaxUint64) {
		return math.MaxUint64, true
	}
	return uint64(math.Round(val)), true
}

func parseInt64Metric(val float64) (int64, bool) {
	if math.IsNaN(val) || math.IsInf(val, 0) || val < 0 {
		return 0, false
	}
	if val >= float64(math.MaxInt64) {
		return 0, false
	}
	return int64(math.Round(val)), true
}
