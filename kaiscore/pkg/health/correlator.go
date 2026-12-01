package health

import (
	"fmt"
	"sort"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/graph"
)

// Correlate collapses cascading Tier-1 findings through BlastRadiusGraph into
// unified Incident records, reducing alert noise and LLM token spend.
func Correlate(findings []engine.Finding, g *graph.Graph) []engine.Incident {
	if len(findings) == 0 {
		return nil
	}

	// Group findings that share a BlastRadiusGraph connected root or identical resource FQN.
	buckets := make(map[string]*engine.Incident)
	for _, f := range findings {
		root := f.Resource
		var affected []engine.ResourceRef

		if g != nil {
			up := g.BottomUp(f.Resource)
			if len(up.Affected) > 0 {
				affected = up.Affected
			}
			down := g.TopDown(f.Resource)
			// Prefer a missing dependency or Pod/Node root when present in downstream chain.
			for _, n := range down.Nodes {
				if n.Missing {
					root = n.Ref
					break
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
		}
		if severityRank(f.Severity) < severityRank(inc.Severity) {
			inc.Severity = f.Severity
		}
		inc.Findings = append(inc.Findings, f)
		inc.Affected = mergeUniqueRefs(inc.Affected, append([]engine.ResourceRef{f.Resource}, affected...))
	}

	incidents := make([]engine.Incident, 0, len(buckets))
	for _, inc := range buckets {
		if len(inc.Findings) > 1 {
			inc.Summary = fmt.Sprintf("%s (%d correlated findings; top: %s)", inc.RootCause.FQN(), len(inc.Findings), inc.Findings[0].Title)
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

// ComputeScore calculates a deterministic 0-100 cluster health score from findings.
func ComputeScore(findings []engine.Finding) int {
	score := 100
	for _, f := range findings {
		switch f.Severity {
		case engine.SeverityCritical:
			score -= 15
		case engine.SeverityWarning:
			score -= 5
		case engine.SeverityInfo:
			score--
		}
	}
	if score < 0 {
		return 0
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
