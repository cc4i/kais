// Package signals extracts K8s-native deep application performance telemetry
// beyond generic CPU/Memory metrics (CFS throttling, OOM velocity, HPA/PDB
// headroom, probe/EndpointSlice/Ingress health, and scrubbed log error/latency).
package signals

import (
	"fmt"
	"math"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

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

// ExtractPodLifecycleStats aggregates OOM kills, restarts, and exit codes across matching Pods.
func ExtractPodLifecycleStats(pods []engine.ResourceDoc) (oomCount int, totalRestarts int, exitCodes map[int32]int) {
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
				restarts := toInt(cs["restartCount"])
				totalRestarts += restarts

				isOOM := false
				if lastState, ok := cs["lastState"].(map[string]any); ok {
					if term, ok := lastState["terminated"].(map[string]any); ok {
						code := clampInt32(toInt(term["exitCode"]))
						reason := fmt.Sprint(term["reason"])
						if code != 0 {
							exitCodes[code]++
						}
						if code == 137 || reason == "OOMKilled" {
							isOOM = true
						}
					}
				}
				if state, ok := cs["state"].(map[string]any); ok {
					if term, ok := state["terminated"].(map[string]any); ok {
						code := clampInt32(toInt(term["exitCode"]))
						reason := fmt.Sprint(term["reason"])
						if code != 0 {
							exitCodes[code]++
						}
						if code == 137 || reason == "OOMKilled" {
							isOOM = true
						}
					}
				}
				if isOOM {
					if restarts > 0 {
						oomCount += restarts
					} else {
						oomCount++
					}
				}
			}
		}
	}
	return oomCount, totalRestarts, exitCodes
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
