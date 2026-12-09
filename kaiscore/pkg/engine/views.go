package engine

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

const maxViewChips = 4

func clampChips(chips []ActionChip) []ActionChip {
	if len(chips) > maxViewChips {
		return append([]ActionChip(nil), chips[:maxViewChips]...)
	}
	return chips
}

func formatFindingAge(f Finding, now time.Time) string {
	if f.ObservedAt != nil && !f.ObservedAt.IsZero() {
		if disp, _, ok := formatAgeSince(*f.ObservedAt, now); ok {
			return disp
		}
	}
	switch EffectiveFindingCategory(f) {
	case FindingCategoryPosture, FindingCategoryUpgrade:
		return "static"
	default:
		return "-"
	}
}

// FormatHealthView renders a HealthReport as a DynamicTableView shared by Tier 0 and System 2 tools.
func FormatHealthView(rep *HealthReport, title string, tier RoutingTier, routerMode string, chips []ActionChip) *ViewSpec {
	if title == "" {
		title = "Cluster Health Report"
	}
	if rep == nil {
		rep = &HealthReport{}
	}
	now := rep.GeneratedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	rows := make([]TableRow, 0, len(rep.Findings))
	for _, f := range rep.Findings {
		ref := f.Resource
		rows = append(rows, TableRow{
			ID:       f.ID,
			Cells:    []string{string(f.Severity), formatFindingAge(f, now), f.Analyzer, f.Resource.FQN(), f.Title, f.Message},
			Ref:      &ref,
			Severity: f.Severity,
		})
	}
	if len(chips) == 0 {
		chips = []ActionChip{
			{Hotkey: "1", Label: "Upgrade Check", Command: "upgrade-check", Tier: TierLocalFast},
			{Hotkey: "2", Label: "Pods Table", Command: ":po", Tier: TierLocalFast},
		}
	}
	return &ViewSpec{
		Kind:       ViewDynamicTable,
		SubMode:    ViewSubModeHealth,
		Scope:      strings.TrimSpace(rep.Namespace),
		Title:      title,
		Subtitle:   fmt.Sprintf("Score %d/100 | %d finding(s) | %d incident(s) | %d analyzer(s)", rep.Score, len(rep.Findings), len(rep.Incidents), len(rep.Analyzers)),
		Tier:       tier,
		RouterMode: routerMode,
		Columns:    tableColumns("SEVERITY", "AGE", "ANALYZER", "RESOURCE", "TITLE", "MESSAGE"),
		Rows:       rows,
		Health:     rep,
		Chips:      clampChips(chips),
		TableMeta: &TableMetadata{
			ViewKey:      "health",
			Customizable: false,
			Sort: &SortSpec{
				Column:    "SEVERITY",
				Ascending: true,
			},
		},
	}
}

func formatTargetChipCmd(verb string, ref ResourceRef) string {
	target := ref.Name
	if ref.Resource != "" && ref.Resource != "deployments" && target != "" {
		target = ref.Resource + "/" + target
	}
	cmd := strings.TrimSpace(verb + " " + target)
	if ref.Namespace != "" {
		cmd += " -n " + ref.Namespace
	}
	return cmd
}

// FormatPerfView renders an AppPerformanceReport as a PerformanceCanvasView.
func FormatPerfView(rep *AppPerformanceReport, tier RoutingTier, routerMode string, chips []ActionChip) *ViewSpec {
	if rep == nil {
		rep = &AppPerformanceReport{}
	}
	if len(chips) == 0 {
		chips = []ActionChip{
			{Hotkey: "1", Label: "Inspect Topology", Command: formatTargetChipCmd("topo", rep.Target), Tier: TierLocalFast},
			{Hotkey: "2", Label: "Cluster Health", Command: "health", Tier: TierLocalFast},
		}
	}
	targetCopy := rep.Target
	return &ViewSpec{
		Kind:        ViewPerformanceCanvas,
		SubMode:     ViewSubModePerf,
		Target:      &targetCopy,
		Scope:       strings.TrimSpace(rep.Target.Namespace),
		Title:       fmt.Sprintf("Performance: %s", rep.Target.FQN()),
		Subtitle:    rep.Summary,
		Tier:        tier,
		RouterMode:  routerMode,
		Performance: rep,
		Chips:       clampChips(chips),
	}
}

// FormatGraphView renders a BlastRadiusView as a TopologyGraphView.
func FormatGraphView(bv *BlastRadiusView, tier RoutingTier, routerMode string, chips []ActionChip) *ViewSpec {
	if bv == nil {
		bv = &BlastRadiusView{}
	}
	if len(chips) == 0 {
		chips = []ActionChip{
			{Hotkey: "1", Label: "Perf Signals", Command: formatTargetChipCmd("perf", bv.Root), Tier: TierLocalFast},
			{Hotkey: "2", Label: "Cluster Health", Command: "health", Tier: TierLocalFast},
		}
	}
	rootCopy := bv.Root
	return &ViewSpec{
		Kind:       ViewTopologyGraph,
		SubMode:    ViewSubModeBlastRadius,
		Target:     &rootCopy,
		Scope:      strings.TrimSpace(bv.Root.Namespace),
		Title:      fmt.Sprintf("Blast Radius (%s): %s", bv.Direction, bv.Root.FQN()),
		Subtitle:   fmt.Sprintf("%d node(s) | %d edge(s) | %d affected | %d PDB blocker(s)", len(bv.Nodes), len(bv.Edges), len(bv.Affected), len(bv.PDBBlockers)),
		Tier:       tier,
		RouterMode: routerMode,
		Graph:      bv,
		Chips:      clampChips(chips),
	}
}

// FormatLogAnomalyView renders a LogAnomalyReport as a LogAnomalyView.
func FormatLogAnomalyView(rep *LogAnomalyReport, tier RoutingTier, routerMode string, chips []ActionChip) *ViewSpec {
	if rep == nil {
		rep = &LogAnomalyReport{}
	}
	if len(chips) == 0 {
		chips = []ActionChip{
			{Hotkey: "1", Label: "Cluster Health", Command: "health", Tier: TierLocalFast},
		}
	}
	targetCopy := rep.Target
	return &ViewSpec{
		Kind:         ViewLogAnomaly,
		SubMode:      ViewSubModeLogAnomaly,
		Target:       &targetCopy,
		Scope:        strings.TrimSpace(rep.Target.Namespace),
		Title:        fmt.Sprintf("Log Anomalies: %s", rep.Target.FQN()),
		Subtitle:     fmt.Sprintf("%d error line(s) of %d (%.1f/min) | p50=%.0fms p95=%.0fms p99=%.0fms", rep.ErrorLines, rep.TotalLines, rep.ErrorRatePerMin, rep.P50Ms, rep.P95Ms, rep.P99Ms),
		Tier:         tier,
		RouterMode:   routerMode,
		LogAnomalies: rep,
		Chips:        clampChips(chips),
	}
}

// FormatContextsView renders local kubeconfig contexts with active marker and effective policy.
func FormatContextsView(title, subtitle string, ctxs []ContextInfo, policyLookup func(string) PolicyMode, tier RoutingTier, routerMode string) *ViewSpec {
	if title == "" {
		title = "Kube Contexts"
	}
	rows := make([]TableRow, 0, len(ctxs))
	for _, c := range ctxs {
		active := ""
		if c.Active {
			active = "*"
		}
		policy := ""
		if policyLookup != nil {
			policy = string(policyLookup(c.Name))
		}
		rows = append(rows, TableRow{ID: c.Name, Cells: []string{active, c.Name, c.Cluster, policy}})
	}
	return &ViewSpec{
		Kind:       ViewDynamicTable,
		SubMode:    ViewSubModeContextList,
		Title:      title,
		Subtitle:   subtitle,
		Tier:       tier,
		RouterMode: routerMode,
		Columns:    tableColumns("ACTIVE", "CONTEXT", "CLUSTER", "POLICY"),
		Rows:       rows,
	}
}

// FormatModelsView renders configured AI profiles and router status as a DynamicTableView.
func FormatModelsView(title, subtitle string, models []ModelProfileInfo, tier RoutingTier, routerMode string) *ViewSpec {
	if strings.TrimSpace(title) == "" {
		title = "AI Models"
	}
	rows := make([]TableRow, 0, len(models))
	for _, m := range models {
		active := ""
		if m.Active {
			active = "*"
		}
		var sev Severity
		if !m.Ready {
			sev = SeverityWarning
		}
		rows = append(rows, TableRow{
			ID:       m.Role + ":" + m.Profile,
			Cells:    []string{active, m.Profile, m.Role, m.Provider, m.Model, m.Status},
			Severity: sev,
		})
	}
	return &ViewSpec{
		Kind:       ViewDynamicTable,
		SubMode:    ViewSubModeModelList,
		Title:      title,
		Subtitle:   subtitle,
		Tier:       tier,
		RouterMode: routerMode,
		Columns:    tableColumns("ACTIVE", "PROFILE", "ROLE", "PROVIDER", "MODEL", "STATUS"),
		Rows:       rows,
	}
}

// FormatPolicyView renders session-selectable PolicyModes with active highlight and --readonly status.
func FormatPolicyView(title, subtitle, activeCtx string, activeMode PolicyMode, readOnly bool, tier RoutingTier, routerMode string) *ViewSpec {
	if strings.TrimSpace(title) == "" {
		title = "Policy Modes"
	}
	eff := activeMode
	if readOnly || !eff.Valid() {
		eff = PolicyObserve
	}
	if strings.TrimSpace(subtitle) == "" {
		switch {
		case strings.TrimSpace(activeCtx) != "" && readOnly:
			subtitle = fmt.Sprintf("Context: %s | Effective: %s (--readonly locked)", activeCtx, eff)
		case strings.TrimSpace(activeCtx) != "":
			subtitle = fmt.Sprintf("Context: %s | Effective: %s (session-only)", activeCtx, eff)
		case readOnly:
			subtitle = "Effective: observe (--readonly locked)"
		default:
			subtitle = fmt.Sprintf("Effective: %s (session-only)", eff)
		}
	}
	type policyDesc struct {
		mode   PolicyMode
		access string
		desc   string
	}
	defs := []policyDesc{
		{mode: PolicyObserve, access: "Read-only", desc: "Inspect cluster state only; all mutations blocked"},
		{mode: PolicyPropose, access: "Dry-run + HITL", desc: "Server-Side DryRunAll preview with human confirmation"},
		{mode: PolicyAutoSafe, access: "Safe auto", desc: "Low-risk remediation with HITL confirmation and rollback audit"},
	}
	rows := make([]TableRow, 0, len(defs))
	for _, d := range defs {
		active := ""
		if d.mode == eff {
			active = "*"
		}
		access := d.access
		if readOnly && d.mode != PolicyObserve {
			access = "Locked (--readonly)"
		}
		rows = append(rows, TableRow{
			ID:    string(d.mode),
			Cells: []string{active, string(d.mode), access, d.desc},
		})
	}
	return &ViewSpec{
		Kind:       ViewDynamicTable,
		SubMode:    ViewSubModePolicyList,
		Title:      title,
		Subtitle:   subtitle,
		Tier:       tier,
		RouterMode: routerMode,
		Columns:    tableColumns("ACTIVE", "MODE", "ACCESS", "DESCRIPTION"),
		Rows:       rows,
	}
}

func severityCount(findings []severityCarrier) (crit, warn int) {
	for _, f := range findings {
		switch f.Sev {
		case SeverityCritical:
			crit++
		case SeverityWarning:
			warn++
		}
	}
	return crit, warn
}

// severityCarrier avoids allocating full finding slices when summarizing counts.
type severityCarrier struct {
	Sev Severity
}

func countFindingSeverities(findings []Finding) (crit, warn int) {
	carriers := make([]severityCarrier, len(findings))
	for i, f := range findings {
		carriers[i].Sev = f.Severity
	}
	return severityCount(carriers)
}

func scoreSeverity(score, crit int) Severity {
	if crit > 0 || score < 60 {
		return SeverityCritical
	}
	if score < 85 {
		return SeverityWarning
	}
	return SeverityInfo
}

func scopeLabel(ns string) string {
	if strings.TrimSpace(ns) == "" {
		return "all namespaces"
	}
	return ns
}

// FormatDashSREView formats the :dash sre cluster reliability cockpit ViewSpec in runtime scope.
func FormatDashSREView(rep *HealthReport, podCount int, routerMode string) *ViewSpec {
	return FormatDashSREViewWithOptions(rep, podCount, DashSREOptions{IncludeAll: false, HiddenAdvisories: 0}, routerMode)
}

// FormatDashSREViewWithOptions formats the :dash sre cockpit with explicit runtime/all scope and hidden advisory count.
func FormatDashSREViewWithOptions(rep *HealthReport, podCount int, opts DashSREOptions, routerMode string) *ViewSpec {
	if rep == nil {
		rep = &HealthReport{}
	}
	crit, warn := countFindingSeverities(rep.Findings)
	view := FormatHealthView(
		rep,
		fmt.Sprintf("Dash SRE (%s)", scopeLabel(rep.Namespace)),
		TierLocalFast,
		routerMode,
		[]ActionChip{
			{Hotkey: "1", Label: "Compute", Command: ":dash compute", Tier: TierLocalFast},
			{Hotkey: "2", Label: "Net/L4-L7", Command: ":dash net", Tier: TierLocalFast},
			{Hotkey: "3", Label: "Topology", Command: ":dash topo", Tier: TierLocalFast},
			{Hotkey: "4", Label: "Upgrade", Command: "upgrade-check", Tier: TierLocalFast},
		},
	)
	view.SubMode = ViewSubModeDashSRE
	view.Scope = strings.TrimSpace(rep.Namespace)
	if view.TableMeta != nil {
		view.TableMeta.ViewKey = "dash-sre"
	}
	if !opts.IncludeAll {
		if opts.HiddenAdvisories > 0 {
			view.Subtitle += fmt.Sprintf(" | %d advisory(ies) hidden (--all to show)", opts.HiddenAdvisories)
		} else {
			view.Subtitle += " | runtime scope (--all for posture/upgrade)"
		}
	}
	critPodSet := make(map[string]struct{})
	for _, f := range rep.Findings {
		if f.Severity == SeverityCritical && strings.EqualFold(f.Resource.Resource, "pods") && strings.TrimSpace(f.Resource.Name) != "" {
			critPodSet[f.Resource.FQN()] = struct{}{}
		}
	}
	critPods := len(critPodSet)
	view.Cockpit = &CockpitSummary{
		Kind: "sre",
		KPIs: []CockpitKPI{
			{
				Label:    "CLUSTER HEALTH",
				Value:    fmt.Sprintf("%d/100", rep.Score),
				Detail:   fmt.Sprintf("%d analyzer(s)", len(rep.Analyzers)),
				Pct:      float64(rep.Score),
				HasBar:   true,
				Severity: scoreSeverity(rep.Score, crit),
			},
			{
				Label:    "FINDINGS",
				Value:    fmt.Sprintf("%d crit · %d warn", crit, warn),
				Detail:   fmt.Sprintf("%d total", len(rep.Findings)),
				Severity: scoreSeverity(rep.Score, crit),
			},
			{
				Label:    "INCIDENTS",
				Value:    fmt.Sprintf("%d active", len(rep.Incidents)),
				Detail:   "correlated DAG",
				Severity: boolSeverity(len(rep.Incidents) > 0, SeverityCritical),
			},
			{
				Label:    "WORKLOAD PODS",
				Value:    fmt.Sprintf("%d total", podCount),
				Detail:   fmt.Sprintf("%d critical", critPods),
				Severity: boolSeverity(critPods > 0, SeverityWarning),
			},
		},
	}
	return view
}

// FormatDashComputeView formats the :dash compute workload saturation cockpit ViewSpec.
func FormatDashComputeView(ns string, rows []TableRow, kpis []CockpitKPI, degraded []string, routerMode string) *ViewSpec {
	if len(kpis) > 4 {
		kpis = append([]CockpitKPI(nil), kpis[:4]...)
	}
	sub := fmt.Sprintf("%d workload(s) sorted worst-first", len(rows))
	if len(degraded) > 0 {
		sub += " | degraded: " + strings.Join(degraded, ", ")
	}
	return &ViewSpec{
		Kind:       ViewDynamicTable,
		SubMode:    ViewSubModeDashCompute,
		Scope:      strings.TrimSpace(ns),
		Title:      fmt.Sprintf("Dash Compute (%s)", scopeLabel(ns)),
		Subtitle:   sub,
		Tier:       TierLocalFast,
		RouterMode: routerMode,
		Columns:    tableColumns("WORKLOAD", "CFS_THROTTLE%", "MEM_HEADROOM%", "OOM_24H", "HPA_SAT%", "PDB"),
		Rows:       rows,
		Cockpit: &CockpitSummary{
			Kind:            "compute",
			KPIs:            kpis,
			DegradedSources: append([]string(nil), degraded...),
		},
		Chips: []ActionChip{
			{Hotkey: "1", Label: "SRE", Command: ":dash sre", Tier: TierLocalFast},
			{Hotkey: "2", Label: "Topology", Command: ":dash topo", Tier: TierLocalFast},
			{Hotkey: "3", Label: "Net/L4-L7", Command: ":dash net", Tier: TierLocalFast},
			{Hotkey: "4", Label: "Pods", Command: ":po", Tier: TierLocalFast},
		},
	}
}

// FormatDashTopoView formats the :dash topo blast-radius diagram ViewSpec.
func FormatDashTopoView(bv *BlastRadiusView, routerMode string) *ViewSpec {
	if bv == nil {
		bv = &BlastRadiusView{Direction: "top-down"}
	}
	broken := 0
	missing := 0
	zeroEP := 0
	for _, n := range bv.Nodes {
		if n.Missing {
			missing++
		}
		if n.ZeroEndpoints {
			zeroEP++
		}
	}
	for _, e := range bv.Edges {
		if e.Broken {
			broken++
		}
	}
	view := FormatGraphView(bv, TierLocalFast, routerMode, []ActionChip{
		{Hotkey: "1", Label: "SRE", Command: ":dash sre", Tier: TierLocalFast},
		{Hotkey: "2", Label: "Net/L4-L7", Command: ":dash net", Tier: TierLocalFast},
		{Hotkey: "3", Label: "Compute", Command: ":dash compute", Tier: TierLocalFast},
		{Hotkey: "4", Label: "Health", Command: "health", Tier: TierLocalFast},
	})
	view.SubMode = ViewSubModeDashTopo
	view.Scope = strings.TrimSpace(bv.Root.Namespace)
	view.Title = fmt.Sprintf("Dash Topo (%s): %s", nonEmptyStr(bv.Direction, "top-down"), nonEmptyStr(bv.Root.FQN(), "cluster"))
	view.Cockpit = &CockpitSummary{
		Kind: "topo",
		KPIs: []CockpitKPI{
			{Label: "NODES / EDGES", Value: fmt.Sprintf("%d / %d", len(bv.Nodes), len(bv.Edges)), Detail: nonEmptyStr(bv.Direction, "top-down"), Severity: SeverityInfo},
			{Label: "BROKEN LINKS", Value: fmt.Sprintf("%d", broken), Detail: fmt.Sprintf("%d missing", missing), Severity: boolSeverity(broken > 0 || missing > 0, SeverityCritical)},
			{Label: "ZERO ENDPOINTS", Value: fmt.Sprintf("%d svc(s)", zeroEP), Detail: "L4 readiness", Severity: boolSeverity(zeroEP > 0, SeverityCritical)},
			{Label: "PDB BLOCKERS", Value: fmt.Sprintf("%d", len(bv.PDBBlockers)), Detail: "drain impact", Severity: boolSeverity(len(bv.PDBBlockers) > 0, SeverityWarning)},
		},
	}
	return view
}

// FormatDashNetView formats the :dash net NetworkPolicy & L4/L7 live topology cockpit ViewSpec.
func FormatDashNetView(rep *HealthReport, bv *BlastRadiusView, routerMode string) *ViewSpec {
	return FormatDashNetViewWithSignals(rep, bv, nil, false, routerMode)
}

// FormatDashNetViewWithSignals extends :dash net with live Dataplane V2 kernel counters
// and conditional Trace Drops action chip while preserving <=4 KPIs and <=4 Chips.
func FormatDashNetViewWithSignals(rep *HealthReport, bv *BlastRadiusView, sig *NetworkSignals, hubbleAvailable bool, routerMode string) *ViewSpec {
	if rep == nil {
		rep = &HealthReport{}
	}
	if bv == nil {
		bv = &BlastRadiusView{Direction: "top-down"}
	}
	l7Routes := 0
	l4Svcs := 0
	zeroEPSvcs := 0
	netpolTraps := 0
	for _, n := range bv.Nodes {
		switch strings.ToLower(n.Ref.Resource) {
		case "ingresses", "httproutes":
			l7Routes++
		case "services":
			l4Svcs++
			if n.ZeroEndpoints {
				zeroEPSvcs++
			}
		}
	}
	tlsExpiring := 0
	rows := make([]TableRow, 0, len(rep.Findings))
	for _, f := range rep.Findings {
		if strings.HasPrefix(strings.ToLower(f.Title), "networkpolicy default-deny") {
			netpolTraps++
		}
		if f.Analyzer == "tls_cert_expiry" {
			tlsExpiring++
		}
		ref := f.Resource
		rows = append(rows, TableRow{
			ID:       f.ID,
			Cells:    []string{string(f.Severity), nonEmptyStr(f.Resource.Resource, f.Analyzer), f.Resource.FQN(), f.Title, f.Message},
			Ref:      &ref,
			Severity: f.Severity,
		})
	}
	if netpolTraps == 0 {
		for _, e := range bv.Edges {
			if strings.HasPrefix(e.Relation, "default-deny") {
				netpolTraps++
			}
		}
	}
	crit, _ := countFindingSeverities(rep.Findings)

	var degraded []string
	if sig != nil && strings.TrimSpace(sig.DegradedReason) != "" {
		degraded = append(degraded, strings.TrimSpace(sig.DegradedReason))
	}

	kpis := []CockpitKPI{
		{Label: "L7 INGRESS / GW", Value: fmt.Sprintf("%d route(s)", l7Routes), Detail: fmt.Sprintf("%d finding(s)", crit), Severity: boolSeverity(crit > 0, SeverityWarning)},
		{Label: "L4 SVCS / 0-EP", Value: fmt.Sprintf("%d svc · %d 0-EP", l4Svcs, zeroEPSvcs), Detail: "EndpointSlices", Severity: boolSeverity(zeroEPSvcs > 0, SeverityCritical)},
		{Label: "NETPOL TRAPS", Value: fmt.Sprintf("%d deny rule(s)", netpolTraps), Detail: "static selector check", Severity: boolSeverity(netpolTraps > 0, SeverityWarning)},
		{Label: "TLS CERTS", Value: fmt.Sprintf("%d expiring", tlsExpiring), Detail: "tls.crt only", Severity: boolSeverity(tlsExpiring > 0, SeverityCritical)},
	}
	if sig != nil && sig.Available {
		topDropDetail := "kernel eBPF"
		if len(sig.TopDropReasons) > 0 && strings.TrimSpace(sig.TopDropReasons[0].Reason) != "" {
			topDropDetail = sig.TopDropReasons[0].Reason
		}
		anetdVal := "n/a"
		anetdSev := SeverityInfo
		if sig.TotalAnetdPods > 0 {
			anetdVal = fmt.Sprintf("%d/%d ready", sig.HealthyAnetdPods, sig.TotalAnetdPods)
			if sig.HealthyAnetdPods < sig.TotalAnetdPods {
				anetdSev = SeverityCritical
			}
		}
		kpis = []CockpitKPI{
			{Label: "POLICY DROPS/S", Value: fmt.Sprintf("%.1f/s", sig.DropRatePerS), Detail: topDropDetail, Severity: boolSeverity(sig.DropRatePerS > 0, SeverityCritical)},
			{Label: "TCP RST/S", Value: fmt.Sprintf("%.1f/s", sig.TCPRSTRatePerS), Detail: fmt.Sprintf("%.1f egress/s", sig.EgressFlowsPerS), Severity: boolSeverity(sig.TCPRSTRatePerS >= 5, SeverityWarning)},
			{Label: "ANETD HEALTH", Value: anetdVal, Detail: fmt.Sprintf("%d node(s)", sig.ScrapedNodes), Severity: anetdSev},
			{Label: "ZERO-EP SVCS", Value: fmt.Sprintf("%d / %d svc", zeroEPSvcs, l4Svcs), Detail: fmt.Sprintf("%d trap(s) · %d TLS", netpolTraps, tlsExpiring), Severity: boolSeverity(zeroEPSvcs > 0, SeverityCritical)},
		}
	}

	subtitle := fmt.Sprintf("%d route(s) | %d svc(s) (%d 0-EP) | %d netpol trap(s) | %d TLS warning(s)", l7Routes, l4Svcs, zeroEPSvcs, netpolTraps, tlsExpiring)
	if len(degraded) > 0 {
		subtitle += " | degraded: " + strings.Join(degraded, "; ")
	}

	fourthChip := ActionChip{Hotkey: "4", Label: "Services", Command: ":svc", Tier: TierLocalFast}
	if hubbleAvailable {
		fourthChip = ActionChip{Hotkey: "4", Label: "Trace Drops", Command: ":flows --verdict DROPPED", Tier: TierLocalFast}
	}

	var netTarget *ResourceRef
	if strings.TrimSpace(bv.Root.Name) != "" {
		cp := bv.Root
		netTarget = &cp
	}
	return &ViewSpec{
		Kind:       ViewTopologyGraph,
		SubMode:    ViewSubModeDashNet,
		Target:     netTarget,
		Scope:      strings.TrimSpace(rep.Namespace),
		Title:      fmt.Sprintf("Dash Net — NetworkPolicy & L4/L7 Topology (%s)", scopeLabel(rep.Namespace)),
		Subtitle:   subtitle,
		Tier:       TierLocalFast,
		RouterMode: routerMode,
		Columns:    tableColumns("SEV", "KIND", "RESOURCE", "DIAGNOSIS", "DETAIL"),
		Rows:       rows,
		Health:     rep,
		Graph:      bv,
		Cockpit: &CockpitSummary{
			Kind:            "net",
			KPIs:            kpis,
			DegradedSources: degraded,
		},
		Chips: []ActionChip{
			{Hotkey: "1", Label: "SRE", Command: ":dash sre", Tier: TierLocalFast},
			{Hotkey: "2", Label: "Compute", Command: ":dash compute", Tier: TierLocalFast},
			{Hotkey: "3", Label: "Full Topo", Command: ":dash topo", Tier: TierLocalFast},
			fourthChip,
		},
	}
}

// FormatFlowsView formats bounded Hubble runtime flow records as a sortable DynamicTableView.
func FormatFlowsView(snap *FlowSnapshot, ns, target string, tier RoutingTier, routerMode string, chips []ActionChip) *ViewSpec {
	if snap == nil {
		snap = &FlowSnapshot{}
	}
	now := time.Now().UTC()
	rows := make([]TableRow, 0, len(snap.Flows))
	for i, f := range snap.Flows {
		age := "-"
		if !f.Timestamp.IsZero() {
			disp, _, ok := formatAgeSince(f.Timestamp, now)
			if ok {
				age = disp
			}
		}
		l4l7 := nonEmptyDash(f.Protocol)
		if f.Protocol != "" && f.Port > 0 {
			l4l7 = f.Protocol + "/" + strconv.Itoa(f.Port)
		}
		if f.L7Summary != "" {
			if l4l7 == "-" {
				l4l7 = f.L7Summary
			} else {
				l4l7 += " " + f.L7Summary
			}
		} else if !snap.DNSAvailable && !snap.HTTPL7Available && strings.EqualFold(f.Protocol, "HTTP") {
			l4l7 += " (L7 off)"
		}
		reason := nonEmptyDash(f.DropReason)
		var sev Severity
		switch strings.ToUpper(strings.TrimSpace(f.Verdict)) {
		case "DROPPED", "ERROR":
			sev = SeverityCritical
		case "AUDIT":
			sev = SeverityWarning
		}
		rows = append(rows, TableRow{
			ID: fmt.Sprintf("flow-%d", i),
			Cells: []string{
				age,
				nonEmptyDash(strings.ToUpper(strings.TrimSpace(f.Verdict))),
				nonEmptyDash(strings.ToUpper(strings.TrimSpace(f.Direction))),
				nonEmptyDash(f.Source),
				nonEmptyDash(f.Destination),
				l4l7,
				reason,
			},
			Severity: sev,
		})
	}
	scope := scopeLabel(ns)
	if strings.TrimSpace(target) != "" {
		scope += " / " + strings.TrimSpace(target)
	}
	sub := fmt.Sprintf("%d flow(s) | source=%s", len(rows), nonEmptyStr(snap.Source, "unavailable"))
	if snap.DegradedReason != "" {
		sub += " | degraded: " + snap.DegradedReason
	}
	if len(chips) == 0 {
		chips = []ActionChip{
			{Hotkey: "1", Label: "Net Dash", Command: ":dash net", Tier: TierLocalFast},
			{Hotkey: "2", Label: "All Flows", Command: ":flows", Tier: TierLocalFast},
			{Hotkey: "3", Label: "Drops Only", Command: ":flows --verdict DROPPED", Tier: TierLocalFast},
			{Hotkey: "4", Label: "Health", Command: "health", Tier: TierLocalFast},
		}
	}
	var warnings []string
	if !snap.Available && strings.TrimSpace(snap.DegradedReason) != "" {
		warnings = append(warnings, strings.TrimSpace(snap.DegradedReason))
	}
	return &ViewSpec{
		Kind:       ViewDynamicTable,
		SubMode:    ViewSubModeFlows,
		Scope:      strings.TrimSpace(ns),
		Title:      fmt.Sprintf("Hubble Network Flows (%s)", scope),
		Subtitle:   sub,
		Tier:       tier,
		RouterMode: routerMode,
		Columns:    tableColumns("TIME", "VERDICT", "DIRECTION", "SOURCE", "DESTINATION", "L4/L7", "REASON"),
		Rows:       rows,
		Warnings:   warnings,
		Chips:      clampChips(chips),
		TableMeta: &TableMetadata{
			ViewKey:      "flows",
			Namespace:    ns,
			Customizable: false,
			Sort: &SortSpec{
				Column:    "TIME",
				Ascending: false,
			},
		},
	}
}

func boolSeverity(cond bool, whenTrue Severity) Severity {
	if cond {
		return whenTrue
	}
	return SeverityInfo
}

func nonEmptyStr(val, fallback string) string {
	if strings.TrimSpace(val) == "" {
		return fallback
	}
	return val
}

// FormatSkillsView renders loaded Kopilot SKILL.md runbooks as an offline Tier-0 table.
func FormatSkillsView(skills []SkillInfo, routerMode string) *ViewSpec {
	rows := make([]TableRow, 0, len(skills))
	for _, s := range skills {
		sev := SeverityInfo
		if s.Overrides {
			sev = SeverityWarning
		}
		rows = append(rows, TableRow{
			ID:       s.Name,
			Cells:    []string{s.Name, nonEmptyDash(s.Source), nonEmptyDash(s.Description)},
			Severity: sev,
		})
	}
	return &ViewSpec{
		Kind:       ViewDynamicTable,
		SubMode:    ViewSubModeSkillList,
		Title:      "Kopilot Skills",
		Subtitle:   fmt.Sprintf("%d loaded skill(s) | Enter inspect | Esc back", len(rows)),
		Tier:       TierLocalFast,
		RouterMode: routerMode,
		Columns:    tableColumns("SKILL", "SOURCE", "DESCRIPTION"),
		Rows:       rows,
		TableMeta: &TableMetadata{
			ViewKey:      "skills",
			Customizable: false,
		},
	}
}

// FormatSessionsView renders persisted Kopilot JSONL sessions as an offline Tier-0 table.
func FormatSessionsView(sessions []SessionInfo, activeID, routerMode string) *ViewSpec {
	rows := make([]TableRow, 0, len(sessions))
	for _, s := range sessions {
		active := ""
		sev := SeverityInfo
		if s.Active || (activeID != "" && s.ID == activeID) {
			active = "*"
		}
		updated := "-"
		if !s.UpdatedAt.IsZero() {
			updated = formatCompactDuration(time.Since(s.UpdatedAt))
		}
		rows = append(rows, TableRow{
			ID:       s.ID,
			Cells:    []string{active, s.ID, fmt.Sprintf("%d", s.EventCount), updated, nonEmptyDash(s.Preview)},
			Severity: sev,
		})
	}
	sub := fmt.Sprintf("%d persisted session(s) | Enter resume | :new fresh | Esc back", len(rows))
	if activeID != "" {
		sub = fmt.Sprintf("active=%s | %s", activeID, sub)
	}
	return &ViewSpec{
		Kind:       ViewDynamicTable,
		SubMode:    ViewSubModeSessionList,
		Title:      "Kopilot Sessions",
		Subtitle:   sub,
		Tier:       TierLocalFast,
		RouterMode: routerMode,
		Columns:    tableColumns("ACTIVE", "SESSION", "EVENTS", "UPDATED", "PREVIEW"),
		Rows:       rows,
		TableMeta: &TableMetadata{
			ViewKey:      "sessions",
			Customizable: false,
		},
	}
}

// ContainerRowInfo describes one init, regular, or ephemeral container inside a Pod drill-down view.
type ContainerRowInfo struct {
	Name     string `json:"name"`
	Type     string `json:"type"` // "init" | "container" | "ephemeral"
	Image    string `json:"image"`
	State    string `json:"state"`
	Ready    bool   `json:"ready"`
	Restarts int32  `json:"restarts"`
}

// FormatContainersView renders a Pod's init, regular, and ephemeral containers as a drill-down table.
func FormatContainersView(pod ResourceRef, containers []ContainerRowInfo, tier RoutingTier, routerMode string) *ViewSpec {
	rows := make([]TableRow, 0, len(containers))
	for _, c := range containers {
		readyStr := "false"
		if c.Ready {
			readyStr = "true"
		}
		var sev Severity
		lowerState := strings.ToLower(strings.TrimSpace(c.State))
		switch {
		case strings.Contains(lowerState, "crashloop") || strings.Contains(lowerState, "oom") || strings.Contains(lowerState, "error") || strings.Contains(lowerState, "backoff"):
			sev = SeverityCritical
		case !c.Ready && !strings.Contains(lowerState, "completed"):
			sev = SeverityWarning
		}
		ref := pod
		rows = append(rows, TableRow{
			ID:       c.Name,
			Cells:    []string{c.Name, nonEmptyDash(c.Type), nonEmptyDash(c.State), readyStr, strconv.FormatInt(int64(c.Restarts), 10), nonEmptyDash(c.Image)},
			Ref:      &ref,
			Severity: sev,
		})
	}
	targetCopy := pod
	return &ViewSpec{
		Kind:       ViewDynamicTable,
		SubMode:    ViewSubModeContainerList,
		Target:     &targetCopy,
		Scope:      strings.TrimSpace(pod.Namespace),
		Title:      fmt.Sprintf("Containers: %s", pod.FQN()),
		Subtitle:   fmt.Sprintf("%d container(s) | Enter logs | S exec | Esc back", len(rows)),
		Tier:       tier,
		RouterMode: routerMode,
		Columns:    tableColumns("NAME", "TYPE", "STATE", "READY", "RESTARTS", "IMAGE"),
		Rows:       rows,
		Chips: []ActionChip{
			{Hotkey: "1", Label: "All Logs", Command: fmt.Sprintf("logs pod/%s -n %s --all-containers", pod.Name, pod.Namespace), Tier: TierLocalFast},
			{Hotkey: "2", Label: "Describe Pod", Command: fmt.Sprintf("describe pod/%s -n %s", pod.Name, pod.Namespace), Tier: TierLocalFast},
		},
		TableMeta: &TableMetadata{
			ViewKey:      "containers",
			Namespace:    pod.Namespace,
			Customizable: false,
		},
	}
}
