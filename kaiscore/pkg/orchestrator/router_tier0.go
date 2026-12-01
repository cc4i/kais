package orchestrator

import (
	"fmt"
	"strings"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// ParseShortcut parses k9s-compatible Tier-0 commands (":po -n prod", "health", "perf checkout-api", "topo web", "upgrade-check").
type parsedCommand struct {
	verb      string
	target    string
	namespace string
}

func parseCommand(input, defaultNS string) parsedCommand {
	fields := strings.Fields(strings.TrimSpace(input))
	cmd := parsedCommand{namespace: defaultNS}
	if len(fields) == 0 {
		return cmd
	}
	cmd.verb = strings.ToLower(strings.TrimPrefix(fields[0], ":"))
	for i := 1; i < len(fields); i++ {
		f := fields[i]
		if (f == "-n" || f == "--namespace") && i+1 < len(fields) {
			cmd.namespace = fields[i+1]
			i++
			continue
		}
		if strings.HasPrefix(f, "--namespace=") {
			cmd.namespace = strings.TrimPrefix(f, "--namespace=")
			continue
		}
		if cmd.target == "" && !strings.HasPrefix(f, "-") {
			cmd.target = f
		}
	}
	return cmd
}

// DeterministicRoute provides zero-network Tier-0 intent routing when System 1 is offline or airgapped.
func DeterministicRoute(req engine.DecisionRequest) *engine.DecisionResult {
	q := strings.ToLower(strings.TrimSpace(req.Query))
	res := &engine.DecisionResult{
		ViewKind:       engine.ViewDynamicTable,
		ViewConfidence: 0.75,
		RouterMode:     "deterministic-tier0",
		Chips:          defaultChipsForQuery(q, req.Workspace.Namespace),
	}

	// Detect mutation intent first so PolicyGate enforces observe mode deterministically.
	for _, kw := range []string{"scale ", "delete ", "restart ", "rollout restart", "patch ", "drain ", "cordon ", "apply ", "fix "} {
		if strings.Contains(q, kw) {
			res.MutationIntent = true
			res.ViewKind = engine.ViewDiffConfirmation
			res.ViewConfidence = 0.90
			return res
		}
	}

	switch {
	case containsAny(q, "perf", "performance", "latency", "slow", "throttle", "cfs", "oom", "hpa", "p95", "p99"):
		res.ViewKind = engine.ViewPerformanceCanvas
		res.ViewConfidence = 0.90
		res.Tools = []string{"run_perf_signals", "run_log_anomalies"}
	case containsAny(q, "topo", "topology", "blast", "radius", "graph", "depend", "downstream", "upstream"):
		res.ViewKind = engine.ViewTopologyGraph
		res.ViewConfidence = 0.88
		res.Tools = []string{"run_blast_radius"}
	case containsAny(q, "log", "error", "5xx", "503", "500", "exception", "panic", "crash"):
		res.ViewKind = engine.ViewLogAnomaly
		res.ViewConfidence = 0.86
		res.Tools = []string{"run_log_anomalies", "run_health_scan"}
	case containsAny(q, "upgrade", "deprecated", "skew", "webhook"):
		res.ViewKind = engine.ViewDynamicTable
		res.ViewConfidence = 0.90
		res.Tools = []string{"run_upgrade_check"}
	default:
		res.ViewKind = engine.ViewDynamicTable
		res.Tools = []string{"run_health_scan"}
	}

	if containsAny(q, "why", "root cause", "rca", "explain", "diagnose", "recommend", "analyze") {
		res.EscalateScore = 0.80
		thresh := req.EscalateThreshold
		if thresh <= 0 {
			thresh = 0.60
		}
		res.EscalateSystem2 = res.EscalateScore >= thresh
	}
	return res
}

func defaultChipsForQuery(q, ns string) []engine.ActionChip {
	nsFlag := ""
	if ns != "" {
		nsFlag = " -n " + ns
	}
	if containsAny(q, "perf", "performance", "latency", "throttle", "oom") {
		return []engine.ActionChip{
			{Hotkey: "1", Label: "Inspect Topology", Command: "topo" + nsFlag, Tier: engine.TierLocalFast},
			{Hotkey: "2", Label: "Cluster Health", Command: "health" + nsFlag, Tier: engine.TierLocalFast},
			{Hotkey: "3", Label: "Upgrade Check", Command: "upgrade-check" + nsFlag, Tier: engine.TierLocalFast},
			{Hotkey: "4", Label: "Pods Table", Command: ":po" + nsFlag, Tier: engine.TierLocalFast},
		}
	}
	return []engine.ActionChip{
		{Hotkey: "1", Label: "Cluster Health", Command: "health" + nsFlag, Tier: engine.TierLocalFast},
		{Hotkey: "2", Label: "Pods Table", Command: ":po" + nsFlag, Tier: engine.TierLocalFast},
		{Hotkey: "3", Label: "Upgrade Check", Command: "upgrade-check" + nsFlag, Tier: engine.TierLocalFast},
	}
}

func extractTargetWorkload(query string, target *engine.ResourceRef) string {
	if target != nil && target.Name != "" {
		return target.Name
	}
	stop := map[string]bool{
		"analyze": true, "check": true, "show": true, "inspect": true, "why": true, "is": true,
		"the": true, "in": true, "for": true, "of": true, "on": true, "performance": true,
		"perf": true, "latency": true, "slow": true, "health": true, "cluster": true,
		"logs": true, "log": true, "topology": true, "topo": true, "diagnose": true,
		"pods": true, "pod": true, "deployment": true, "service": true, "namespace": true,
		"and": true, "with": true, "current": true, "application": true, "app": true,
	}
	for _, tok := range strings.Fields(query) {
		clean := strings.Trim(tok, ".,?!\"'`():")
		if clean == "" || strings.HasPrefix(clean, "-") {
			continue
		}
		if stop[strings.ToLower(clean)] {
			continue
		}
		if strings.Contains(clean, "/") {
			parts := strings.SplitN(clean, "/", 2)
			return parts[1]
		}
		return clean
	}
	return ""
}

func containsAny(haystack string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}

func resourceDocsToTable(title string, gvr engine.GVR, docs []engine.ResourceDoc, tier engine.RoutingTier) *engine.ViewSpec {
	rows := make([]engine.TableRow, 0, len(docs))
	for _, d := range docs {
		status := ""
		if st, ok := d.Raw["status"].(map[string]any); ok {
			if phase, ok := st["phase"].(string); ok {
				status = phase
			}
		}
		if status == "" {
			status = "Active"
		}
		ref := d.Ref
		rows = append(rows, engine.TableRow{
			ID:    d.Ref.FQN(),
			Cells: []string{d.Ref.Namespace, d.Ref.Name, d.Kind, status},
			Ref:   &ref,
		})
	}
	return &engine.ViewSpec{
		Kind:     engine.ViewDynamicTable,
		Title:    title,
		Subtitle: fmt.Sprintf("%s (%d item(s))", gvr.String(), len(docs)),
		Tier:     tier,
		Columns: []engine.TableColumn{
			{Name: "NAMESPACE", Key: "namespace"},
			{Name: "NAME", Key: "name"},
			{Name: "KIND", Key: "kind"},
			{Name: "STATUS", Key: "status"},
		},
		Rows: rows,
		Chips: []engine.ActionChip{
			{Hotkey: "1", Label: "Run Health Scan", Command: "health", Tier: engine.TierLocalFast},
			{Hotkey: "2", Label: "Upgrade Check", Command: "upgrade-check", Tier: engine.TierLocalFast},
		},
	}
}
