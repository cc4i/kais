package signals

import (
	"bufio"
	"errors"
	"io"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// Canonical AI workload log and Kubernetes event fault categories.
const (
	AILogCategoryCUDAOutOfMemory      = "cuda_oom"
	AILogCategoryNCCLTimeout          = "nccl_timeout"
	AILogCategoryXLAHBMOutOfMemory    = "xla_hbm_oom"
	AILogCategoryLibTPUInitCrash      = "libtpu_init_crash"
	AILogCategoryICIMegascaleTimeout  = "ici_megascale_timeout"
	AILogCategoryOrbaxCheckpointStall = "orbax_checkpoint_stall"
)

const maxAILogSampleBytes = 240

type aiLogClassifier struct {
	category string
	severity engine.Severity
	pattern  *regexp.Regexp
}

// Compiled pure-RE2 classifiers covering all 6 canonical GPU/TPU/LLM failure modes.
// Callers MUST always pass scrubbed text via scrubTextLine before matching.
var aiLogClassifiers = []aiLogClassifier{
	{
		category: AILogCategoryCUDAOutOfMemory,
		severity: engine.SeverityCritical,
		pattern: regexp.MustCompile(
			`(?i)(?:torch(?:\.cuda)?\.OutOfMemoryError|CUDA(?:\s+error:)?\s+out\s+of\s+memory|cudaErrorMemoryAllocation|CUBLAS_STATUS_ALLOC_FAILED|CUDNN_STATUS_ALLOC_FAILED|HIP(?:\s+error:)?\s+out\s+of\s+memory|hipErrorOutOfMemory|ROCm\s+out\s+of\s+memory|GPU\s+out\s+of\s+memory)`,
		),
	},
	{
		category: AILogCategoryNCCLTimeout,
		severity: engine.SeverityCritical,
		pattern: regexp.MustCompile(
			`(?i)(?:Watchdog\s+caught\s+collective\s+operation\s+timeout|(?:NCCL|RCCL)\s+(?:WARN|ERROR|FATAL).*?(?:timeout|timed\s+out|watchdog|unhandled|remote\s+process|broken\s+pipe|connection\s+reset|aborted)|ProcessGroupNCCL.*?(?:timeout|timed\s+out|aborted|watchdog)|nccl(?:System|Remote|Internal)Error)`,
		),
	},
	{
		category: AILogCategoryXLAHBMOutOfMemory,
		severity: engine.SeverityCritical,
		pattern: regexp.MustCompile(
			`(?i)(?:XlaRuntimeError.*?(?:RESOURCE_EXHAUSTED|HBM|out\s+of\s+memory)|RESOURCE_EXHAUSTED.*?(?:HBM|out\s+of\s+memory|Failed\s+to\s+allocate|memory\s+space)|out\s+of\s+memory\s+in\s+HBM|HBM\s+out\s+of\s+memory|TPU\s+HBM.*?(?:exhausted|out\s+of\s+memory|OOM)|Allocation\s+exceeds\s+HBM)`,
		),
	},
	{
		category: AILogCategoryLibTPUInitCrash,
		severity: engine.SeverityCritical,
		pattern: regexp.MustCompile(
			`(?i)(?:/tmp/libtpu_lockfile|libtpu.*?(?:lockfile|already\s+in\s+use|failed\s+to\s+init|init(?:ialization)?\s+fail|version\s+mismatch|incompatible|crash|segfault|could\s+not\s+(?:open|load))|(?:TPU|PJRT\s+TPU)\s+init(?:ialization)?\s+failed|Failed\s+to\s+initialize\s+TPU|Cannot\s+open\s+/dev/accel|Device\s+or\s+resource\s+busy.*?(?:accel|vfio|tpu))`,
		),
	},
	{
		category: AILogCategoryICIMegascaleTimeout,
		severity: engine.SeverityCritical,
		pattern: regexp.MustCompile(
			`(?i)(?:\bICI\b.*?(?:timeout|timed\s+out|link\s+(?:down|fail)|unhealthy|stall|CRC\s+error|collective\s+fail)|Megascale.*?(?:timeout|timed\s+out|disconnect|connection\s+refused|deadline\s+exceeded|heartbeat|stall|fail|error)|\bMXLA\b.*?(?:timeout|timed\s+out|deadline\s+exceeded|collective|hang|error)|DEADLINE_EXCEEDED.*?(?:collective|all-?reduce|ICI|Megascale|TPU)|TPU.*?(?:ICI|DCN|Megascale).*?(?:timeout|timed\s+out|fail|disconnect))`,
		),
	},
	{
		category: AILogCategoryOrbaxCheckpointStall,
		severity: engine.SeverityWarning,
		pattern: regexp.MustCompile(
			`(?i)(?:orbax.*?(?:timeout|timed\s+out|stall|blocked|barrier|slow|failed\s+to\s+(?:save|restore|write)|hang|wait_until_finished|DEADLINE_EXCEEDED)|checkpoint.*?(?:orbax|ocdbt|tensorstore).*?(?:timeout|timed\s+out|stall|fail|error|slow)|ocdbt.*?(?:timeout|timed\s+out|stall|lock|fail)|AsyncCheckpointer.*?(?:timeout|timed\s+out|stall|blocked|fail|error))`,
		),
	},
}

// ClassifyAILogLine scrubs rawLine via scrubber (defaulting to redact.DefaultScrubber)
// BEFORE running RE2 AI fault classifiers, guaranteeing zero secrets ever enter AILogSignal.Sample.
func ClassifyAILogLine(rawLine string, scrubber *redact.Scrubber, exitCode int32) []engine.AILogSignal {
	trimmed := strings.TrimSpace(rawLine)
	if trimmed == "" {
		return nil
	}
	scrubbed := scrubTextLine(scrubber, trimmed)
	return classifyScrubbedAILogLine(scrubbed, exitCode, 1)
}

// ClassifyAILogLines scrubs every raw line BEFORE classifying and aggregates matches by category.
func ClassifyAILogLines(rawLines []string, scrubber *redact.Scrubber, exitCode int32) []engine.AILogSignal {
	if len(rawLines) == 0 {
		return nil
	}
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	acc := make(map[string]*engine.AILogSignal)
	for _, raw := range rawLines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		scrubbed := scrubTextLine(scrubber, trimmed)
		accumulateScrubbedAILine(acc, scrubbed, exitCode, 1)
	}
	return finalizeAILogSignals(acc)
}

// ClassifyAILogStream streams lines from r, scrubbing every line BEFORE RE2 classification.
// When maxLines > 0, at most maxLines non-empty lines are inspected.
func ClassifyAILogStream(r io.Reader, scrubber *redact.Scrubber, exitCode int32, maxLines int) ([]engine.AILogSignal, error) {
	if r == nil {
		return nil, nil
	}
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	acc := make(map[string]*engine.AILogSignal)
	reader := bufio.NewReaderSize(r, 64*1024)
	seen := 0
	for {
		rawLine, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		trimmed := strings.TrimSpace(strings.TrimRight(rawLine, "\r\n"))
		if trimmed != "" {
			scrubbed := scrubTextLine(scrubber, trimmed)
			accumulateScrubbedAILine(acc, scrubbed, exitCode, 1)
			seen++
			if maxLines > 0 && seen >= maxLines {
				break
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}
	return finalizeAILogSignals(acc), nil
}

// ClassifyAIEvents scrubs Kubernetes Event reason/message strings BEFORE classifying
// AI accelerator fault signatures, weighted by each event's count.
func ClassifyAIEvents(events []engine.ResourceDoc, scrubber *redact.Scrubber) []engine.AILogSignal {
	if len(events) == 0 {
		return nil
	}
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	acc := make(map[string]*engine.AILogSignal)
	for _, ev := range events {
		reason := strings.TrimSpace(stringField(ev.Raw["reason"]))
		msg := strings.TrimSpace(stringField(ev.Raw["message"]))
		combined := strings.TrimSpace(reason + ": " + msg)
		if reason == "" {
			combined = msg
		}
		if combined == "" {
			continue
		}
		count := toInt(ev.Raw["count"])
		if count <= 0 {
			count = 1
		}
		scrubbed := scrubTextLine(scrubber, combined)
		accumulateScrubbedAILine(acc, scrubbed, 0, count)
	}
	return finalizeAILogSignals(acc)
}

// MergeAILogSignals combines AI log/event signal slices across pods and events by category.
func MergeAILogSignals(groups ...[]engine.AILogSignal) []engine.AILogSignal {
	acc := make(map[string]*engine.AILogSignal)
	for _, grp := range groups {
		for _, sig := range grp {
			cat := strings.TrimSpace(sig.Category)
			if cat == "" {
				continue
			}
			existing, ok := acc[cat]
			if !ok {
				cp := sig
				cp.Category = cat
				if cp.Count <= 0 {
					cp.Count = 1
				}
				acc[cat] = &cp
				continue
			}
			if sig.Count > 0 {
				existing.Count += sig.Count
			} else {
				existing.Count++
			}
			if aiSeverityRank(sig.Severity) < aiSeverityRank(existing.Severity) {
				existing.Severity = sig.Severity
			}
			if existing.ExitCode == 0 && sig.ExitCode != 0 {
				existing.ExitCode = sig.ExitCode
			}
			if existing.Sample == "" && sig.Sample != "" {
				existing.Sample = sig.Sample
			}
		}
	}
	return finalizeAILogSignals(acc)
}

func matchesAnyAILogClassifier(scrubbedLine string) bool {
	for _, c := range aiLogClassifiers {
		if c.pattern.MatchString(scrubbedLine) {
			return true
		}
	}
	return false
}

func classifyScrubbedAILogLine(scrubbedLine string, exitCode int32, weight int) []engine.AILogSignal {
	if scrubbedLine == "" {
		return nil
	}
	if weight <= 0 {
		weight = 1
	}
	var out []engine.AILogSignal
	sample := clampAILogSample(scrubbedLine)
	for _, c := range aiLogClassifiers {
		if c.pattern.MatchString(scrubbedLine) {
			out = append(out, engine.AILogSignal{
				Category: c.category,
				Severity: c.severity,
				Count:    weight,
				ExitCode: exitCode,
				Sample:   sample,
			})
		}
	}
	return out
}

func accumulateScrubbedAILine(acc map[string]*engine.AILogSignal, scrubbedLine string, exitCode int32, weight int) {
	for _, sig := range classifyScrubbedAILogLine(scrubbedLine, exitCode, weight) {
		existing, ok := acc[sig.Category]
		if !ok {
			cp := sig
			acc[sig.Category] = &cp
			continue
		}
		existing.Count += sig.Count
		if existing.ExitCode == 0 && sig.ExitCode != 0 {
			existing.ExitCode = sig.ExitCode
		}
		if existing.Sample == "" && sig.Sample != "" {
			existing.Sample = sig.Sample
		}
	}
}

func finalizeAILogSignals(acc map[string]*engine.AILogSignal) []engine.AILogSignal {
	if len(acc) == 0 {
		return nil
	}
	out := make([]engine.AILogSignal, 0, len(acc))
	for _, sig := range acc {
		out = append(out, *sig)
	}
	sort.Slice(out, func(i, j int) bool {
		ri, rj := aiSeverityRank(out[i].Severity), aiSeverityRank(out[j].Severity)
		if ri != rj {
			return ri < rj
		}
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Category < out[j].Category
	})
	return out
}

func aiSeverityRank(s engine.Severity) int {
	switch s {
	case engine.SeverityCritical:
		return 0
	case engine.SeverityWarning:
		return 1
	case engine.SeverityInfo:
		return 2
	default:
		return 3
	}
}

func clampAILogSample(s string) string {
	if len(s) <= maxAILogSampleBytes {
		return s
	}
	cut := maxAILogSampleBytes
	for cut > 0 && !utf8.ValidString(s[:cut]) {
		cut--
	}
	return s[:cut]
}
