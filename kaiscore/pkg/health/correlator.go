package health

import (
	"fmt"
	"sort"
	"strings"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/graph"
)

// Correlate collapses cascading Tier-1 findings through BlastRadiusGraph into
// unified Incident records, reducing alert noise and LLM token spend.
func Correlate(findings []engine.Finding, g *graph.Graph) []engine.Incident {
	if len(findings) == 0 {
		return nil
	}

	// Group active runtime and SeverityCritical findings that share a BlastRadiusGraph
	// connected root (missing dependency, owning workload controller for pods/replicasets,
	// or resource FQN).
	buckets := make(map[string]*engine.Incident)
	topTitle := make(map[string]string)
	for _, f := range findings {
		if engine.EffectiveFindingCategory(f) != engine.FindingCategoryRuntime && f.Severity != engine.SeverityCritical {
			continue
		}

		root := f.Resource
		var affected []engine.ResourceRef

		if g != nil {
			up := g.BottomUp(f.Resource)
			if len(up.Affected) > 0 {
				affected = up.Affected
			}
			down := g.TopDown(f.Resource)
			foundMissing := false
			// Prefer a missing dependency root when present in the downstream chain.
			for _, n := range down.Nodes {
				if n.Missing {
					root = n.Ref
					foundMissing = true
					break
				}
			}
			if !foundMissing && isWorkloadChildResource(f.Resource.Resource) {
				if owner, ok := findOwningWorkloadController(f.Resource, up); ok {
					root = owner
				}
			}
		}

		key := graph.NodeID(root)
		inc, exists := buckets[key]
		if !exists {
			inc = &engine.Incident{
				ID:        "inc:" + key,
				RootCause: root,
				Severity:  f.Severity,
				Summary:   fmt.Sprintf("%s: %s", root.FQN(), f.Title),
				Affected:  affected,
			}
			buckets[key] = inc
			topTitle[key] = f.Title
		}
		if severityRank(f.Severity) < severityRank(inc.Severity) {
			inc.Severity = f.Severity
			topTitle[key] = f.Title
		}
		inc.Findings = append(inc.Findings, f)
		inc.Affected = mergeUniqueRefs(inc.Affected, append([]engine.ResourceRef{f.Resource}, affected...))
	}

	if len(buckets) == 0 {
		return nil
	}

	incidents := make([]engine.Incident, 0, len(buckets))
	for key, inc := range buckets {
		if len(inc.Findings) > 1 {
			inc.Summary = fmt.Sprintf("%s (%d correlated findings; top: %s)", inc.RootCause.FQN(), len(inc.Findings), topTitle[key])
		}
		incidents = append(incidents, *inc)
	}
	sort.Slice(incidents, func(i, j int) bool {
		if severityRank(incidents[i].Severity) != severityRank(incidents[j].Severity) {
			return severityRank(incidents[i].Severity) < severityRank(incidents[j].Severity)
		}
		return incidents[i].ID < incidents[j].ID
	})
	return incidents
}

func isWorkloadChildResource(resource string) bool {
	switch strings.ToLower(strings.TrimSpace(resource)) {
	case "pods", "replicasets", "jobs":
		return true
	default:
		return false
	}
}

func isWorkloadControllerResource(resource string) bool {
	switch strings.ToLower(strings.TrimSpace(resource)) {
	case "deployments", "statefulsets", "daemonsets", "cronjobs", "jobsets", "leaderworkersets":
		return true
	default:
		return false
	}
}

func isJobResource(resource string) bool {
	return strings.EqualFold(strings.TrimSpace(resource), "jobs")
}

func findOwningWorkloadController(start engine.ResourceRef, up *engine.BlastRadiusView) (engine.ResourceRef, bool) {
	if up == nil || len(up.Edges) == 0 {
		return engine.ResourceRef{}, false
	}
	nodesByID := make(map[string]engine.GraphNode, len(up.Nodes))
	for _, n := range up.Nodes {
		nodesByID[n.ID] = n
	}
	ownersByTo := make(map[string][]string)
	for _, e := range up.Edges {
		if e.Relation == "owns" || e.Relation == "manages" {
			ownersByTo[e.To] = append(ownersByTo[e.To], e.From)
		}
	}
	startID := graph.NodeID(start)
	visited := map[string]bool{startID: true}
	queue := []string{startID}
	var controllers []engine.ResourceRef
	var jobOwners []engine.ResourceRef
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, parentID := range ownersByTo[cur] {
			if visited[parentID] {
				continue
			}
			visited[parentID] = true
			if n, ok := nodesByID[parentID]; ok {
				if isWorkloadControllerResource(n.Ref.Resource) {
					controllers = append(controllers, n.Ref)
					continue
				}
				if isJobResource(n.Ref.Resource) {
					jobOwners = append(jobOwners, n.Ref)
				}
			}
			queue = append(queue, parentID)
		}
	}
	if len(controllers) > 0 {
		sort.Slice(controllers, func(i, j int) bool { return graph.NodeID(controllers[i]) < graph.NodeID(controllers[j]) })
		return controllers[0], true
	}
	if len(jobOwners) > 0 {
		sort.Slice(jobOwners, func(i, j int) bool { return graph.NodeID(jobOwners[i]) < graph.NodeID(jobOwners[j]) })
		return jobOwners[0], true
	}
	return engine.ResourceRef{}, false
}

// ComputeScore calculates a deterministic 0-100 cluster health score with per-analyzer
// category/severity deduction caps and a combined posture+upgrade warning cap.
func ComputeScore(findings []engine.Finding) int {
	type scoreCapKey struct {
		analyzer  string
		isRuntime bool
		severity  engine.Severity
	}
	const maxPostureUpgradeWarnDeduction = 15

	perBucket := make(map[scoreCapKey]int)
	postureUpgradeWarnTotal := 0
	totalDeduction := 0

	for _, f := range findings {
		isRuntime := engine.EffectiveFindingCategory(f) == engine.FindingCategoryRuntime
		var weight, capLimit int
		if isRuntime {
			switch f.Severity {
			case engine.SeverityCritical:
				weight, capLimit = 15, 45
			case engine.SeverityWarning:
				weight, capLimit = 5, 15
			case engine.SeverityInfo:
				weight, capLimit = 1, 3
			}
		} else {
			switch f.Severity {
			case engine.SeverityCritical:
				weight, capLimit = 10, 20
			case engine.SeverityWarning:
				weight, capLimit = 2, 6
			case engine.SeverityInfo:
				weight, capLimit = 0, 0
			}
		}
		if weight == 0 || capLimit == 0 {
			continue
		}

		key := scoreCapKey{analyzer: f.Analyzer, isRuntime: isRuntime, severity: f.Severity}
		used := perBucket[key]
		if used >= capLimit {
			continue
		}
		add := weight
		if used+add > capLimit {
			add = capLimit - used
		}
		if !isRuntime && f.Severity == engine.SeverityWarning {
			if postureUpgradeWarnTotal >= maxPostureUpgradeWarnDeduction {
				continue
			}
			if postureUpgradeWarnTotal+add > maxPostureUpgradeWarnDeduction {
				add = maxPostureUpgradeWarnDeduction - postureUpgradeWarnTotal
			}
			postureUpgradeWarnTotal += add
		}
		perBucket[key] = used + add
		totalDeduction += add
	}

	score := 100 - totalDeduction
	if score < 0 {
		return 0
	}
	if score > 100 {
		return 100
	}
	return score
}

func mergeUniqueRefs(a, b []engine.ResourceRef) []engine.ResourceRef {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]engine.ResourceRef, 0, len(a)+len(b))
	for _, r := range append(a, b...) {
		id := graph.NodeID(r)
		if !seen[id] {
			seen[id] = true
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return graph.NodeID(out[i]) < graph.NodeID(out[j]) })
	return out
}
