// Package health executes 21 RBAC/API-isolated deterministic Tier-1 analyzers
// in a bounded worker pool (0 LLM tokens) and correlates cascading incidents.
package health

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/graph"
)

const defaultConcurrency = 4

var targetK8sVersionRe = regexp.MustCompile(`^v?1\.([0-9]{1,2})$`)

// ParseTargetK8sVersion strictly validates a Kubernetes target minor version ("1.XX" or "v1.XX")
// and returns major=1, minor, and normalized "v1.<minor>".
func ParseTargetK8sVersion(raw string) (major, minor int, normalized string, err error) {
	trimmed := strings.TrimSpace(raw)
	matches := targetK8sVersionRe.FindStringSubmatch(trimmed)
	if len(matches) != 2 {
		return 0, 0, "", fmt.Errorf("invalid target Kubernetes version %q: expected \"1.XX\" or \"v1.XX\"", raw)
	}
	minor, err = strconv.Atoi(matches[1])
	if err != nil {
		return 0, 0, "", fmt.Errorf("invalid target Kubernetes version %q: expected \"1.XX\" or \"v1.XX\"", raw)
	}
	return 1, minor, fmt.Sprintf("v1.%d", minor), nil
}

// Structured analyzer skip sentinels checked via errors.Is so cross-namespace or
// optional capability checks skip cleanly without escalating to AnalyzerError.
var (
	ErrAnalyzerSkippedAPI  = errors.New("analyzer skipped: API unavailable")
	ErrAnalyzerSkippedRBAC = errors.New("analyzer skipped: RBAC denied")
)

// Analyzer is one deterministic Tier-1 check consuming zero LLM tokens.
type Analyzer interface {
	Name() string
	RequiredGVRs() []engine.GVR
	Analyze(ctx context.Context, reader engine.ClusterReader, ns string) ([]engine.Finding, error)
}

// MultiVersionAnalyzer optionally declares candidate GVR version groups where any
// single discovered version satisfies the API prerequisite.
type MultiVersionAnalyzer interface {
	RequiredGVRGroups() [][]engine.GVR
}

// ReasonedAnalyzer optionally returns a summary reason even when AnalyzerPassed (0 findings).
type ReasonedAnalyzer interface {
	AnalyzeWithReason(ctx context.Context, reader engine.ClusterReader, ns string) ([]engine.Finding, string, error)
}

// Runner executes all 21 built-in analyzers with RBAC and API-availability isolation.
type Runner struct {
	reader         engine.ClusterReader
	clusterContext string
	concurrency    int
	analyzers      []Analyzer
}

// NewRunner constructs a Runner wired with all 21 built-in Tier-1 analyzers.
func NewRunner(reader engine.ClusterReader, clusterContext string) *Runner {
	return &Runner{
		reader:         reader,
		clusterContext: clusterContext,
		concurrency:    defaultConcurrency,
		analyzers: []Analyzer{
			podCrashOOMAnalyzer{},
			schedulingStorageAnalyzer{},
			nodeConditionsAnalyzer{},
			workloadRolloutAnalyzer{},
			networkingPolicyAnalyzer{},
			autoscalingPDBAnalyzer{},
			quotaLimitsAnalyzer{},
			tlsCertExpiryAnalyzer{},
			eventStormAnalyzer{},
			helmGitOpsAnalyzer{},
			securityPostureAnalyzer{},
			controlPlaneNSAnalyzer{},
			upgradeReadinessAnalyzer{},
			anetdDatapathHealthAnalyzer{},
			fqdnNetworkPolicyAuditAnalyzer{},
			dpv2ObservabilityReadinessAnalyzer{},
			dpv2DropAnomalyAnalyzer{},
			accelHardwareHealthAnalyzer{},
			accelUtilizationWasteAnalyzer{},
			accelSchedulingQueueAnalyzer{},
			aiWorkloadRuntimeAnalyzer{},
		},
	}
}

// AnalyzerNames returns the canonical names of all registered deterministic analyzers in order.
func (r *Runner) AnalyzerNames() []string {
	names := make([]string, 0, len(r.analyzers))
	for _, a := range r.analyzers {
		names = append(names, a.Name())
	}
	return names
}

// Run executes all 21 analyzers concurrently (bounded pool), builds BlastRadiusGraph,
// correlates incidents, and computes a 0-100 cluster health score.
func (r *Runner) Run(ctx context.Context, ns string) (*engine.HealthReport, error) {
	rep, _, err := r.RunWithGraph(ctx, ns)
	return rep, err
}

// RunWithGraph executes all 21 analyzers concurrently over an ephemeral singleflight
// SnapshotCacheReader and returns both the HealthReport and the single built BlastRadiusGraph.
func (r *Runner) RunWithGraph(ctx context.Context, ns string) (*engine.HealthReport, *graph.Graph, error) {
	return r.runSubsetWithGraph(ctx, ns, r.analyzers)
}

// RunRuntime executes the runtime-focused analyzer subset for live operational triage,
// skipping cluster-wide static posture and upgrade analyzers (k8s_upgrade_readiness,
// security_posture, dpv2_observability_readiness).
func (r *Runner) RunRuntime(ctx context.Context, ns string) (*engine.HealthReport, error) {
	selected := make([]Analyzer, 0, len(r.analyzers))
	for _, a := range r.analyzers {
		switch a.Name() {
		case "k8s_upgrade_readiness", "security_posture", "dpv2_observability_readiness":
			continue
		default:
			selected = append(selected, a)
		}
	}
	rep, _, err := r.runSubsetWithGraph(ctx, ns, selected)
	return rep, err
}

// RunUpgradeReadiness executes Analyzer #13 (k8s_upgrade_readiness) directly.
func (r *Runner) RunUpgradeReadiness(ctx context.Context, ns string) (*engine.HealthReport, error) {
	return r.RunUpgradeReadinessWithTarget(ctx, ns, "")
}

// RunUpgradeReadinessWithTarget validates an optional target Kubernetes version ("1.XX" or "v1.XX")
// before making any cluster calls, rejects downgrade/same-version targets when cluster minor is known,
// and executes Analyzer #13 (k8s_upgrade_readiness) against that target minor.
func (r *Runner) RunUpgradeReadinessWithTarget(ctx context.Context, ns, targetVersion string) (*engine.HealthReport, error) {
	trimmed := strings.TrimSpace(targetVersion)
	analyzer := upgradeReadinessAnalyzer{}
	if trimmed != "" {
		_, minor, normalized, err := ParseTargetK8sVersion(trimmed)
		if err != nil {
			return nil, err
		}
		analyzer.targetMinor = minor
		analyzer.targetLabel = normalized
	}
	if r.reader == nil {
		return nil, fmt.Errorf("cluster reader is nil")
	}
	if analyzer.targetMinor > 0 {
		if caps, cErr := r.reader.Capabilities(ctx); cErr == nil && caps != nil && caps.Minor > 0 && analyzer.targetMinor <= caps.Minor {
			major := caps.Major
			if major <= 0 {
				major = 1
			}
			return nil, fmt.Errorf("target Kubernetes version %s is not an upgrade from current cluster version v%d.%d (downgrade or same-version target rejected)", analyzer.targetLabel, major, caps.Minor)
		}
	}
	rep, _, err := r.runSubsetWithGraph(ctx, ns, []Analyzer{analyzer})
	return rep, err
}

// RunAnalyzers executes only analyzers whose Name() matches names (or all analyzers when names is empty).
func (r *Runner) RunAnalyzers(ctx context.Context, ns string, names ...string) (*engine.HealthReport, error) {
	rep, _, err := r.RunAnalyzersWithGraph(ctx, ns, names...)
	return rep, err
}

// RunAnalyzersWithGraph executes only matching analyzers (or all when names is empty) over a single
// SnapshotCacheReader and returns both the HealthReport and the single built BlastRadiusGraph.
func (r *Runner) RunAnalyzersWithGraph(ctx context.Context, ns string, names ...string) (*engine.HealthReport, *graph.Graph, error) {
	if len(names) == 0 {
		return r.RunWithGraph(ctx, ns)
	}
	want := make(map[string]bool, len(names))
	for _, n := range names {
		want[strings.TrimSpace(strings.ToLower(n))] = true
	}
	selected := make([]Analyzer, 0, len(names))
	for _, a := range r.analyzers {
		if want[strings.ToLower(a.Name())] {
			selected = append(selected, a)
		}
	}
	return r.runSubsetWithGraph(ctx, ns, selected)
}

func (r *Runner) runSubsetWithGraph(ctx context.Context, ns string, list []Analyzer) (*engine.HealthReport, *graph.Graph, error) {
	if r.reader == nil {
		return nil, nil, fmt.Errorf("cluster reader is nil")
	}

	// Reuse a caller-owned SnapshotCacheReader (e.g. :dash net) or wrap in an ephemeral
	// per-run cache cleared on return so stale cluster objects never persist across runs.
	runReader, alreadyCached := r.reader.(*engine.SnapshotCacheReader)
	if !alreadyCached || runReader == nil {
		runReader = engine.NewSnapshotCacheReader(r.reader)
		defer runReader.Clear()
	}

	type result struct {
		summary  engine.AnalyzerSummary
		findings []engine.Finding
	}

	sem := make(chan struct{}, r.concurrency)
	results := make([]result, len(list))
	var wg sync.WaitGroup

	for i, an := range list {
		wg.Add(1)
		go func(idx int, a Analyzer) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			start := time.Now()
			sum := engine.AnalyzerSummary{Name: a.Name()}

			// Check API availability & RBAC isolation for every required GVR (or multi-version group).
			var gvrGroups [][]engine.GVR
			if mva, ok := a.(MultiVersionAnalyzer); ok {
				gvrGroups = mva.RequiredGVRGroups()
			} else {
				for _, g := range a.RequiredGVRs() {
					gvrGroups = append(gvrGroups, []engine.GVR{g})
				}
			}

			for _, candidates := range gvrGroups {
				if len(candidates) == 0 {
					continue
				}
				resolvedGVR, found, pErr := runReader.PreferredGVR(ctx, candidates...)
				if pErr != nil || !found {
					sum.Status = engine.AnalyzerSkippedAPI
					sum.Reason = fmt.Sprintf("API unavailable: %s", formatGVRGroup(candidates))
					sum.DurationMs = time.Since(start).Milliseconds()
					results[idx] = result{summary: sum}
					return
				}
				checkNS := ns
				if engine.IsClusterScopedGVR(resolvedGVR) {
					checkNS = ""
				}
				allowed, cErr := runReader.CanI(ctx, checkNS, resolvedGVR, "", "list")
				if cErr != nil || !allowed {
					sum.Status = engine.AnalyzerSkippedRBAC
					sum.Reason = fmt.Sprintf("RBAC denied list on %s", resolvedGVR.String())
					sum.DurationMs = time.Since(start).Milliseconds()
					results[idx] = result{summary: sum}
					return
				}
			}

			var (
				findings   []engine.Finding
				passReason string
				err        error
			)
			if ra, ok := a.(ReasonedAnalyzer); ok {
				findings, passReason, err = ra.AnalyzeWithReason(ctx, runReader, ns)
			} else {
				findings, err = a.Analyze(ctx, runReader, ns)
			}
			sum.DurationMs = time.Since(start).Milliseconds()
			if err != nil {
				switch {
				case errors.Is(err, ErrAnalyzerSkippedAPI):
					sum.Status = engine.AnalyzerSkippedAPI
				case errors.Is(err, ErrAnalyzerSkippedRBAC):
					sum.Status = engine.AnalyzerSkippedRBAC
				default:
					sum.Status = engine.AnalyzerError
				}
				sum.Reason = err.Error()
				results[idx] = result{summary: sum}
				return
			}
			sum.FindingCount = len(findings)
			if len(findings) > 0 {
				sum.Status = engine.AnalyzerFindings
			} else {
				sum.Status = engine.AnalyzerPassed
				if passReason != "" {
					sum.Reason = passReason
				}
			}
			results[idx] = result{summary: sum, findings: findings}
		}(i, an)
	}
	wg.Wait()

	report := &engine.HealthReport{
		ClusterContext: r.clusterContext,
		Namespace:      ns,
		GeneratedAt:    time.Now().UTC(),
		Analyzers:      make([]engine.AnalyzerSummary, 0, len(results)),
	}
	for _, res := range results {
		report.Analyzers = append(report.Analyzers, res.summary)
		report.Findings = append(report.Findings, res.findings...)
	}

	sort.Slice(report.Findings, func(i, j int) bool {
		if severityRank(report.Findings[i].Severity) != severityRank(report.Findings[j].Severity) {
			return severityRank(report.Findings[i].Severity) < severityRank(report.Findings[j].Severity)
		}
		if report.Findings[i].Analyzer != report.Findings[j].Analyzer {
			return report.Findings[i].Analyzer < report.Findings[j].Analyzer
		}
		return report.Findings[i].ID < report.Findings[j].ID
	})

	g, _ := graph.NewBuilder(runReader).Build(ctx, ns)
	report.Incidents = Correlate(report.Findings, g)
	report.Score = ComputeScore(report.Findings)
	return report, g, nil
}

func formatGVRGroup(candidates []engine.GVR) string {
	parts := make([]string, 0, len(candidates))
	for _, g := range candidates {
		parts = append(parts, g.String())
	}
	return strings.Join(parts, "|")
}

func severityRank(s engine.Severity) int {
	switch s {
	case engine.SeverityCritical:
		return 0
	case engine.SeverityWarning:
		return 1
	default:
		return 2
	}
}

func newFindingWithMeta(
	analyzer string,
	category engine.FindingCategory,
	sev engine.Severity,
	ref engine.ResourceRef,
	observedAt *time.Time,
	title, msg, evidence, remediation string,
) engine.Finding {
	var obsCopy *time.Time
	if observedAt != nil && !observedAt.IsZero() {
		utc := observedAt.UTC()
		obsCopy = &utc
	}
	return engine.Finding{
		ID:          fmt.Sprintf("%s:%s:%s", analyzer, ref.FQN(), strings.ReplaceAll(strings.ToLower(title), " ", "-")),
		Analyzer:    analyzer,
		Category:    category,
		Severity:    sev,
		Resource:    ref,
		Title:       title,
		Message:     msg,
		Evidence:    evidence,
		Remediation: remediation,
		Timestamp:   time.Now().UTC(),
		ObservedAt:  obsCopy,
	}
}

func parseK8sTime(v any) *time.Time {
	if v == nil {
		return nil
	}
	switch t := v.(type) {
	case time.Time:
		if t.IsZero() {
			return nil
		}
		utc := t.UTC()
		return &utc
	case *time.Time:
		if t == nil || t.IsZero() {
			return nil
		}
		utc := t.UTC()
		return &utc
	case string:
		s := strings.TrimSpace(t)
		if s == "" || s == "<nil>" {
			return nil
		}
		if parsed, err := time.Parse(time.RFC3339Nano, s); err == nil && !parsed.IsZero() {
			utc := parsed.UTC()
			return &utc
		}
		if parsed, err := time.Parse(time.RFC3339, s); err == nil && !parsed.IsZero() {
			utc := parsed.UTC()
			return &utc
		}
	}
	return nil
}

func latestK8sTime(candidates ...*time.Time) *time.Time {
	var best *time.Time
	for _, c := range candidates {
		if c == nil || c.IsZero() {
			continue
		}
		if best == nil || c.After(*best) {
			cp := c.UTC()
			best = &cp
		}
	}
	return best
}

func firstK8sTime(candidates ...*time.Time) *time.Time {
	for _, c := range candidates {
		if c != nil && !c.IsZero() {
			cp := c.UTC()
			return &cp
		}
	}
	return nil
}

func docCreatedAt(doc engine.ResourceDoc) *time.Time {
	if !doc.CreatedAt.IsZero() {
		utc := doc.CreatedAt.UTC()
		return &utc
	}
	return parseK8sTime(asMap(doc.Raw, "metadata")["creationTimestamp"])
}

func latestConditionTime(status map[string]any) *time.Time {
	var best *time.Time
	for _, item := range asSlice(status, "conditions") {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		best = latestK8sTime(best, parseK8sTime(cm["lastUpdateTime"]), parseK8sTime(cm["lastTransitionTime"]))
	}
	return best
}

func asMap(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	v, _ := m[key].(map[string]any)
	return v
}

func asSlice(m map[string]any, key string) []any {
	if m == nil {
		return nil
	}
	v, _ := m[key].([]any)
	return v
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
	case string:
		i, _ := strconv.Atoi(strings.TrimSpace(n))
		return i
	default:
		return 0
	}
}
