package signals

import (
	"bufio"
	"errors"
	"io"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

var (
	reHTTP5xx   = regexp.MustCompile(`(?i)(?:status(?:code)?\s*[:=]\s*5\d{2}\b|HTTP/1\.[01]"\s+5\d{2}\b|"status"\s*:\s*5\d{2}\b)`)
	reErrorWord = regexp.MustCompile(`(?i)(?:\b(?:ERROR|FATAL|PANIC)\b|"level"\s*:\s*"(?:error|fatal|panic)")`)
	reLatencyMs = regexp.MustCompile(`(?i)(?:latency_ms|duration_ms|elapsed_ms|"latencyMs"|"durationMs")\s*[:=]\s*([0-9]+(?:\.[0-9]+)?)`)
	reLatencyTu = regexp.MustCompile(`(?i)(?:took|elapsed|latency|duration)\s*[:=]\s*([0-9]+(?:\.[0-9]+)?)(ms|s)\b`)
	reNormNum   = regexp.MustCompile(`\b[0-9]+(?:\.[0-9]+)?\b`)
	reNormHex   = regexp.MustCompile(`\b[0-9a-fA-F]{8,}\b`)
)

// ExtractLogMetrics streams container logs through Scrubber before extracting error rates,
// latency percentiles (p50/p95/p99), normalized anomaly clusters, and bounded redacted samples.
func ExtractLogMetrics(
	r io.Reader,
	scrubber *redact.Scrubber,
	target engine.ResourceRef,
	windowMinutes float64,
) (*engine.LogAnomalyReport, []string, error) {
	rep, samples, _, err := ExtractLogMetricsWithAI(r, scrubber, target, windowMinutes, 0)
	return rep, samples, err
}

// ExtractLogMetricsWithAI streams container logs through Scrubber (including URL credential
// sanitization) before extracting error rates, latency percentiles, normalized anomaly clusters,
// bounded redacted samples, and post-scrub AI accelerator fault signals.
func ExtractLogMetricsWithAI(
	r io.Reader,
	scrubber *redact.Scrubber,
	target engine.ResourceRef,
	windowMinutes float64,
	exitCode int32,
) (*engine.LogAnomalyReport, []string, []engine.AILogSignal, error) {
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	if windowMinutes <= 0 {
		windowMinutes = 5.0
	}
	report := &engine.LogAnomalyReport{Target: target}
	if r == nil {
		return report, nil, nil, nil
	}

	var latencies []float64
	var samples []string
	var recent []string
	const (
		maxRecentLines = 40
		maxRecentBytes = 8 * 1024
	)
	clusterMap := make(map[string]*engine.LogAnomalyCluster)
	aiAcc := make(map[string]*engine.AILogSignal)

	reader := bufio.NewReaderSize(r, 64*1024)
	for {
		rawLine, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, nil, nil, err
		}
		trimmed := strings.TrimRight(rawLine, "\r\n")
		if strings.TrimSpace(trimmed) != "" {
			// Scrub every line (inline KV + secret patterns + URL userinfo/query) BEFORE classification or samples.
			line := scrubTextLine(scrubber, trimmed)
			report.TotalLines++
			recent = append(recent, line)
			if len(recent) > maxRecentLines {
				recent = recent[len(recent)-maxRecentLines:]
			}

			if ms, ok := parseLatencyMs(line); ok {
				latencies = append(latencies, ms)
			}

			accumulateScrubbedAILine(aiAcc, line, exitCode, 1)

			if isErrorLine(line) {
				report.ErrorLines++
				if len(samples) < 10 {
					samples = append(samples, line)
				}
				sig := normalizeSignature(line)
				if cl, exists := clusterMap[sig]; exists {
					cl.Count++
				} else {
					clusterMap[sig] = &engine.LogAnomalyCluster{
						Signature:  sig,
						Count:      1,
						Level:      "error",
						SampleLine: line,
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}

	report.RecentLines = clampTrailingLogLines(recent, maxRecentBytes)

	report.ErrorRatePerMin = math.Round((float64(report.ErrorLines)/windowMinutes)*100) / 100
	if len(latencies) > 0 {
		sort.Float64s(latencies)
		report.P50Ms = percentile(latencies, 50)
		report.P95Ms = percentile(latencies, 95)
		report.P99Ms = percentile(latencies, 99)
	}

	clusters := make([]engine.LogAnomalyCluster, 0, len(clusterMap))
	for _, cl := range clusterMap {
		clusters = append(clusters, *cl)
	}
	sort.Slice(clusters, func(i, j int) bool {
		if clusters[i].Count != clusters[j].Count {
			return clusters[i].Count > clusters[j].Count
		}
		return clusters[i].Signature < clusters[j].Signature
	})
	report.Clusters = clusters
	return report, samples, finalizeAILogSignals(aiAcc), nil
}

func isErrorLine(line string) bool {
	return reHTTP5xx.MatchString(line) || reErrorWord.MatchString(line) || matchesAnyAILogClassifier(line)
}

func parseLatencyMs(line string) (float64, bool) {
	if m := reLatencyMs.FindStringSubmatch(line); len(m) == 2 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			return v, true
		}
	}
	if m := reLatencyTu.FindStringSubmatch(line); len(m) == 3 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			if strings.EqualFold(m[2], "s") {
				return v * 1000.0, true
			}
			return v, true
		}
	}
	return 0, false
}

func normalizeSignature(line string) string {
	s := reNormHex.ReplaceAllString(line, "<HEX>")
	s = reNormNum.ReplaceAllString(s, "<N>")
	if len(s) > 120 {
		s = s[:120]
	}
	return strings.TrimSpace(s)
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(math.Ceil((p/100.0)*float64(len(sorted)))) - 1
	if rank < 0 {
		rank = 0
	}
	if rank >= len(sorted) {
		rank = len(sorted) - 1
	}
	return math.Round(sorted[rank]*100) / 100
}

func clampTrailingLogLines(lines []string, maxBytes int) []string {
	if len(lines) == 0 || maxBytes <= 0 {
		return nil
	}
	total := 0
	start := len(lines)
	for i := len(lines) - 1; i >= 0; i-- {
		lineLen := len(lines[i])
		if start < len(lines) {
			lineLen++ // account for newline separator
		}
		if total+lineLen > maxBytes {
			if start == len(lines) {
				// Keep UTF-8-safe truncated prefix of the single newest line so non-empty logs always surface context.
				tail := lines[i]
				if len(tail) > maxBytes {
					cut := maxBytes
					for cut > 0 && !utf8.ValidString(tail[:cut]) {
						cut--
					}
					tail = tail[:cut]
				}
				return []string{tail}
			}
			break
		}
		total += lineLen
		start = i
	}
	out := make([]string, len(lines)-start)
	copy(out, lines[start:])
	return out
}
