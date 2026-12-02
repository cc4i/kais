// Package health executes 13 RBAC/API-isolated deterministic Tier-1 analyzers
// in a bounded worker pool (0 LLM tokens) and correlates cascading incidents.
package health

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/graph"
)

const defaultConcurrency = 4

// Analyzer is one deterministic Tier-1 check consuming zero LLM tokens.
type Analyzer interface {
	Name() string
	RequiredGVRs() []engine.GVR
	Analyze(ctx context.Context, reader engine.ClusterReader, ns string) ([]engine.Finding, error)
}

// Runner executes all 13 built-in analyzers with RBAC and API-availability isolation.
type Runner struct {
	reader         engine.ClusterReader
	clusterContext string
	concurrency    int
	analyzers      []Analyzer
}

// NewRunner constructs a Runner wired with all 13 built-in Tier-1 analyzers.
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
		},
	}
}

// Run executes all 13 analyzers concurrently (bounded pool), builds BlastRadiusGraph,
// correlates incidents, and computes a 0-100 cluster health score.
func (r *Runner) Run(ctx context.Context, ns string) (*engine.HealthReport, error) {
	return r.runSubset(ctx, ns, r.analyzers)
}

// RunUpgradeReadiness executes Analyzer #13 (k8s_upgrade_readiness) directly.
func (r *Runner) RunUpgradeReadiness(ctx context.Context, ns string) (*engine.HealthReport, error) {
	return r.runSubset(ctx, ns, []Analyzer{upgradeReadinessAnalyzer{}})
}

// RunAnalyzers executes only analyzers whose Name() matches names (or all analyzers when names is empty).
func (r *Runner) RunAnalyzers(ctx context.Context, ns string, names ...string) (*engine.HealthReport, error) {
	if len(names) == 0 {
		return r.Run(ctx, ns)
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
	return r.runSubset(ctx, ns, selected)
}

func (r *Runner) runSubset(ctx context.Context, ns string, list []Analyzer) (*engine.HealthReport, error) {
	if r.reader == nil {
		return nil, fmt.Errorf("cluster reader is nil")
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

			// Check API availability & RBAC isolation for every required GVR.
			for _, reqGVR := range a.RequiredGVRs() {
				_, found, pErr := r.reader.PreferredGVR(ctx, reqGVR)
				if pErr != nil || !found {
					sum.Status = engine.AnalyzerSkippedAPI
					sum.Reason = fmt.Sprintf("API unavailable: %s", reqGVR.String())
					sum.DurationMs = time.Since(start).Milliseconds()
					results[idx] = result{summary: sum}
					return
				}
				allowed, cErr := r.reader.CanI(ctx, ns, reqGVR, "", "list")
				if cErr != nil || !allowed {
					sum.Status = engine.AnalyzerSkippedRBAC
					sum.Reason = fmt.Sprintf("RBAC denied list on %s", reqGVR.String())
					sum.DurationMs = time.Since(start).Milliseconds()
					results[idx] = result{summary: sum}
					return
				}
			}

			findings, err := a.Analyze(ctx, r.reader, ns)
			sum.DurationMs = time.Since(start).Milliseconds()
			if err != nil {
				sum.Status = engine.AnalyzerError
				sum.Reason = err.Error()
				results[idx] = result{summary: sum}
				return
			}
			sum.FindingCount = len(findings)
			if len(findings) > 0 {
				sum.Status = engine.AnalyzerFindings
			} else {
				sum.Status = engine.AnalyzerPassed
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

	g, _ := graph.NewBuilder(r.reader).Build(ctx, ns)
	report.Incidents = Correlate(report.Findings, g)
	report.Score = ComputeScore(report.Findings)
	return report, nil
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

func newFinding(analyzer string, sev engine.Severity, ref engine.ResourceRef, title, msg, evidence, remediation string) engine.Finding {
	return engine.Finding{
		ID:          fmt.Sprintf("%s:%s:%s", analyzer, ref.FQN(), strings.ReplaceAll(strings.ToLower(title), " ", "-")),
		Analyzer:    analyzer,
		Severity:    sev,
		Resource:    ref,
		Title:       title,
		Message:     msg,
		Evidence:    evidence,
		Remediation: remediation,
		Timestamp:   time.Now().UTC(),
	}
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

func toFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f
	default:
		return 0
	}
}
