// Package signals extracts K8s-native deep application performance telemetry
// beyond generic CPU/Memory metrics (CFS throttling, OOM velocity, HPA/PDB
// headroom, probe/EndpointSlice/Ingress health, and scrubbed log error/latency).
package signals

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

var knownSidecarContainers = map[string]bool{
	"istio-proxy":     true,
	"linkerd-proxy":   true,
	"envoy":           true,
	"cloud-sql-proxy": true,
	"datadog-agent":   true,
	"fluent-bit":      true,
	"otel-collector":  true,
}

// ComputeCFSThrottlePct computes CPU CFS throttled period percentage in [0, 100].
func ComputeCFSThrottlePct(periods, throttled uint64) float64 {
	if periods == 0 {
		return 0
	}
	pct := (float64(throttled) / float64(periods)) * 100.0
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return math.Round(pct*100) / 100
}

// ComputeMemoryHeadroomPct computes remaining memory headroom below limit in [0, 100].
func ComputeMemoryHeadroomPct(workingSetBytes, limitBytes int64) float64 {
	if limitBytes <= 0 {
		return 100
	}
	headroom := (float64(limitBytes-workingSetBytes) / float64(limitBytes)) * 100.0
	if headroom < 0 {
		return 0
	}
	if headroom > 100 {
		return 100
	}
	return math.Round(headroom*100) / 100
}

// ComputeRestartVelocityPerHr normalizes restart counts by pod age using restarts / max(podAgeHours, 1.0).
// When createdAt is zero, it falls back to restarts / 24.0.
func ComputeRestartVelocityPerHr(restarts int, createdAt, now time.Time) float64 {
	return math.Round(podRestartVelocityRaw(restarts, createdAt, now)*100) / 100
}

func podRestartVelocityRaw(restarts int, createdAt, now time.Time) float64 {
	if restarts <= 0 {
		return 0
	}
	if createdAt.IsZero() {
		return float64(restarts) / 24.0
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	ageHours := now.Sub(createdAt).Hours()
	if ageHours < 1.0 {
		ageHours = 1.0
	}
	return float64(restarts) / ageHours
}

func computeWorkloadRestartVelocityPerHr(pods []engine.ResourceDoc, now time.Time) float64 {
	var total float64
	for _, pod := range pods {
		restarts := podRestartCount(pod)
		if restarts <= 0 {
			continue
		}
		total += podRestartVelocityRaw(restarts, engine.EffectiveCreatedAt(pod), now)
	}
	return math.Round(total*100) / 100
}

func podRestartCount(pod engine.ResourceDoc) int {
	status, ok := pod.Raw["status"].(map[string]any)
	if !ok {
		return 0
	}
	total := 0
	for _, field := range []string{"containerStatuses", "initContainerStatuses"} {
		list, ok := status[field].([]any)
		if !ok {
			continue
		}
		for _, item := range list {
			cs, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if r := toInt(cs["restartCount"]); r > 0 {
				total += r
			}
		}
	}
	return total
}

// ExtractPodLifecycleStats aggregates 24h-windowed OOM kills, restarts, and exit codes across matching Pods.
func ExtractPodLifecycleStats(pods []engine.ResourceDoc) (oomCount int, totalRestarts int, exitCodes map[int32]int) {
	return ExtractPodLifecycleStatsAt(pods, time.Now().UTC())
}

// ExtractPodLifecycleStatsAt aggregates OOM kills within [now-24h, now], total restarts,
// and non-zero exit codes across matching Pods without double-counting duplicate
// state.terminated and lastState.terminated reports on the same container.
func ExtractPodLifecycleStatsAt(pods []engine.ResourceDoc, now time.Time) (oomCount int, totalRestarts int, exitCodes map[int32]int) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cutoff := now.Add(-24 * time.Hour)
	exitCodes = make(map[int32]int)
	for _, pod := range pods {
		status, ok := pod.Raw["status"].(map[string]any)
		if !ok {
			continue
		}
		for _, field := range []string{"containerStatuses", "initContainerStatuses"} {
			list, ok := status[field].([]any)
			if !ok {
				continue
			}
			for _, item := range list {
				cs, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if restarts := toInt(cs["restartCount"]); restarts > 0 {
					totalRestarts += restarts
				}

				lastTerm := extractTerminatedState(cs["lastState"], cutoff, now)
				currTerm := extractTerminatedState(cs["state"], cutoff, now)

				lastOOM := lastTerm.present && lastTerm.reason == "OOMKilled" && lastTerm.inWindow
				currOOM := currTerm.present && currTerm.reason == "OOMKilled" && currTerm.inWindow
				switch {
				case lastOOM && currOOM:
					if lastTerm.hasFinishedAt && currTerm.hasFinishedAt && !lastTerm.finishedAt.Equal(currTerm.finishedAt) {
						oomCount += 2
					} else {
						oomCount++
					}
				case lastOOM || currOOM:
					oomCount++
				}

				sameTerm := lastTerm.present && currTerm.present &&
					lastTerm.code == currTerm.code &&
					lastTerm.reason == currTerm.reason &&
					(!lastTerm.hasFinishedAt || !currTerm.hasFinishedAt || lastTerm.finishedAt.Equal(currTerm.finishedAt))
				if sameTerm {
					if lastTerm.code != 0 {
						exitCodes[lastTerm.code]++
					}
				} else {
					if lastTerm.present && lastTerm.code != 0 {
						exitCodes[lastTerm.code]++
					}
					if currTerm.present && currTerm.code != 0 {
						exitCodes[currTerm.code]++
					}
				}
			}
		}
	}
	return oomCount, totalRestarts, exitCodes
}

type terminatedInfo struct {
	present       bool
	code          int32
	reason        string
	finishedAt    time.Time
	hasFinishedAt bool
	inWindow      bool
}

func extractTerminatedState(stateRaw any, cutoff, now time.Time) terminatedInfo {
	stateMap, ok := stateRaw.(map[string]any)
	if !ok {
		return terminatedInfo{}
	}
	term, ok := stateMap["terminated"].(map[string]any)
	if !ok {
		return terminatedInfo{}
	}
	info := terminatedInfo{
		present: true,
		code:    clampInt32(toInt(term["exitCode"])),
		reason:  strings.TrimSpace(stringField(term["reason"])),
	}
	ts, hasTS, validTS := parseK8sTimestamp(term["finishedAt"])
	info.hasFinishedAt = hasTS
	if !hasTS {
		// Legacy fixtures omitting finishedAt conservatively count OOMKilled once.
		info.inWindow = true
		return info
	}
	if !validTS {
		info.inWindow = false
		return info
	}
	info.finishedAt = ts
	info.inWindow = !ts.Before(cutoff) && !ts.After(now)
	return info
}

func parseK8sTimestamp(raw any) (ts time.Time, present bool, valid bool) {
	if raw == nil {
		return time.Time{}, false, true
	}
	if t, ok := raw.(time.Time); ok {
		if t.IsZero() {
			return time.Time{}, false, true
		}
		return t, true, true
	}
	s := strings.TrimSpace(stringField(raw))
	if s == "" {
		return time.Time{}, false, true
	}
	if parsed, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return parsed, true, true
	}
	if parsed, err := time.Parse(time.RFC3339, s); err == nil {
		return parsed, true, true
	}
	return time.Time{}, true, false
}

// PickTargetContainer selects the best container for log inspection on a Pod:
// (1) first unhealthy/restarting non-sidecar container,
// (2) first unhealthy/restarting container (including known sidecars),
// (3) first non-sidecar container,
// (4) spec.containers[0] fallback.
func PickTargetContainer(doc engine.ResourceDoc) string {
	if doc.Raw == nil {
		return ""
	}
	statusByName := make(map[string]map[string]any)
	var statusOrder []string
	if status, ok := doc.Raw["status"].(map[string]any); ok {
		if list, ok := status["containerStatuses"].([]any); ok {
			for _, item := range list {
				cs, ok := item.(map[string]any)
				if !ok {
					continue
				}
				name := strings.TrimSpace(stringField(cs["name"]))
				if name == "" {
					continue
				}
				statusByName[name] = cs
				statusOrder = append(statusOrder, name)
			}
		}
	}

	seen := make(map[string]bool)
	var names []string
	if spec, ok := doc.Raw["spec"].(map[string]any); ok {
		if containers, ok := spec["containers"].([]any); ok {
			for _, item := range containers {
				cm, ok := item.(map[string]any)
				if !ok {
					continue
				}
				name := strings.TrimSpace(stringField(cm["name"]))
				if name == "" || seen[name] {
					continue
				}
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	for _, name := range statusOrder {
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return ""
	}

	// 1. Unhealthy/restarting non-sidecar container.
	for _, name := range names {
		if !isKnownSidecar(name) && isContainerUnhealthy(statusByName[name]) {
			return name
		}
	}
	// 2. Any unhealthy/restarting container.
	for _, name := range names {
		if isContainerUnhealthy(statusByName[name]) {
			return name
		}
	}
	// 3. First non-sidecar container.
	for _, name := range names {
		if !isKnownSidecar(name) {
			return name
		}
	}
	// 4. Fallback to spec.containers[0].
	return names[0]
}

func isKnownSidecar(name string) bool {
	return knownSidecarContainers[strings.ToLower(strings.TrimSpace(name))]
}

func isContainerUnhealthy(cs map[string]any) bool {
	if cs == nil {
		return false
	}
	if toInt(cs["restartCount"]) > 0 {
		return true
	}
	if ready, ok := cs["ready"].(bool); ok && !ready {
		return true
	}
	if state, ok := cs["state"].(map[string]any); ok {
		if _, ok := state["waiting"].(map[string]any); ok {
			return true
		}
		if term, ok := state["terminated"].(map[string]any); ok {
			code := toInt(term["exitCode"])
			reason := strings.TrimSpace(stringField(term["reason"]))
			if code != 0 || (reason != "" && reason != "Completed") {
				return true
			}
		}
	}
	if lastState, ok := cs["lastState"].(map[string]any); ok {
		if term, ok := lastState["terminated"].(map[string]any); ok {
			code := toInt(term["exitCode"])
			reason := strings.TrimSpace(stringField(term["reason"]))
			if code != 0 || reason == "OOMKilled" {
				return true
			}
		}
	}
	return false
}

func stringField(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func clampInt32(v int) int32 {
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	if v < math.MinInt32 {
		return math.MinInt32
	}
	return int32(v)
}

func toInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int32:
		return int(n)
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}
