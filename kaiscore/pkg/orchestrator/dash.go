package orchestrator

import (
	"context"
	"fmt"
	"strings"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/graph"
	"github.com/cc4i/kais/kaiscore/pkg/health"
	"github.com/cc4i/kais/kaiscore/pkg/signals"
)

func (o *Orchestrator) handleDash(ctx context.Context, act engine.Action, cmd parsedCommand, ns, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	sub := strings.ToLower(strings.TrimSpace(cmd.target))
	if sub == "" {
		sub = "sre"
	}

	switch sub {
	case "sre":
		rep, err := health.NewRunner(reader, ctxName).Run(ctx, ns)
		if err != nil {
			return nil, err
		}
		pods, _ := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ns})
		view := engine.FormatDashSREView(rep, len(pods), tier0Mode)
		o.cacheFixedSortableView(ctxName, "dash-sre", view)
		o.syncWorkspaceView(view)
		return view, nil

	case "compute":
		rep, err := signals.NewCollector(reader, o.deps.Scrubber).AnalyzeNamespaceCompute(ctx, ns)
		if err != nil {
			return nil, err
		}
		rows := make([]engine.TableRow, 0, len(rep.Rows))
		for _, r := range rep.Rows {
			ref := r.Target
			hpaVal := "-"
			if r.HPAMax > 0 {
				hpaVal = fmt.Sprintf("%.0f%% (%d/%d)", r.HPASaturationPct, r.HPACurrent, r.HPAMax)
			}
			pdbVal := "-"
			if r.HasPDB {
				pdbVal = fmt.Sprintf("%d allowed", r.PDBDisruptionsAllowed)
			}
			rows = append(rows, engine.TableRow{
				ID: r.Target.FQN(),
				Cells: []string{
					r.Target.FQN(),
					fmt.Sprintf("%.1f%%", r.CFSThrottlePct),
					fmt.Sprintf("%.1f%%", r.MemoryHeadroomPct),
					fmt.Sprintf("%d", r.OOMCount24h),
					hpaVal,
					pdbVal,
				},
				Ref:      &ref,
				Severity: r.Severity,
			})
		}
		kpis := []engine.CockpitKPI{
			{
				Label:    "AVG CFS THROTTLE",
				Value:    fmt.Sprintf("%.1f%%", rep.AvgCFSThrottlePct),
				Detail:   fmt.Sprintf("%d workload(s)", len(rep.Rows)),
				Pct:      rep.AvgCFSThrottlePct,
				HasBar:   true,
				Severity: computeDashSev(rep.AvgCFSThrottlePct >= 50, rep.AvgCFSThrottlePct >= 25),
			},
			{
				Label:    "MIN MEM HEADROOM",
				Value:    fmt.Sprintf("%.1f%%", rep.MinMemoryHeadroomPct),
				Detail:   "lowest container",
				Pct:      100 - rep.MinMemoryHeadroomPct,
				HasBar:   true,
				Severity: computeDashSev(rep.MinMemoryHeadroomPct <= 15, rep.MinMemoryHeadroomPct <= 30),
			},
			{
				Label:    "OOMKILLS (24H)",
				Value:    fmt.Sprintf("%d", rep.TotalOOM24h),
				Detail:   "termination signals",
				Severity: computeDashSev(rep.TotalOOM24h > 0, false),
			},
			{
				Label:    "MAX HPA SATURATION",
				Value:    fmt.Sprintf("%.0f%%", rep.MaxHPASaturationPct),
				Detail:   "replica ceiling",
				Pct:      rep.MaxHPASaturationPct,
				HasBar:   true,
				Severity: computeDashSev(rep.MaxHPASaturationPct >= 95, rep.MaxHPASaturationPct >= 80),
			},
		}
		view := engine.FormatDashComputeView(ns, rows, kpis, rep.DegradedSources, tier0Mode)
		o.syncWorkspaceView(view)
		return view, nil

	case "topo":
		g, err := graph.NewBuilder(reader).Build(ctx, ns)
		if err != nil {
			return nil, err
		}
		var bv *engine.BlastRadiusView
		var targetRef *engine.ResourceRef
		if len(cmd.extraTargets) > 0 {
			subCmd := parsedCommand{verb: "topo", target: cmd.extraTargets[0], bottomUp: cmd.bottomUp}
			resolved, rawTarget, err := o.resolveTarget(ctx, reader, act, subCmd, ns, "deployments", false)
			if err != nil {
				return nil, err
			}
			bareDefault := rawTarget != "" && !strings.Contains(rawTarget, "/")
			resolved = resolveNamespacedRefIfEmpty(ctx, reader, resolved, bareDefault)
			targetRef = &resolved
			if cmd.bottomUp {
				bv = g.BottomUp(resolved)
			} else {
				bv = g.TopDown(resolved)
			}
		} else {
			bv = g.Overview(ns)
			if cmd.bottomUp {
				bv = g.BottomUp(bv.Root)
			}
		}
		view := engine.FormatDashTopoView(bv, tier0Mode)
		if targetRef != nil {
			o.updateWorkspace(view, targetRef)
		} else {
			o.syncWorkspaceView(view)
		}
		return view, nil

	case "net":
		rep, err := health.NewRunner(reader, ctxName).RunAnalyzers(
			ctx,
			ns,
			"networking_policy",
			"tls_cert_expiry",
			"anetd_datapath_health",
			"fqdn_network_policy_audit",
			"dpv2_observability_readiness",
			"dpv2_drop_anomaly",
		)
		if err != nil {
			return nil, err
		}
		g, err := graph.NewBuilder(reader).Build(ctx, ns)
		if err != nil {
			return nil, err
		}
		bv := g.NetworkOverview(ns)
		if cmd.bottomUp {
			bv = g.BottomUp(bv.Root)
		}

		sig := o.collectDashNetSignals(ctx, reader, ns, bv)
		hubbleAvailable := o.detectDashNetHubble(ctx, reader)
		view := engine.FormatDashNetViewWithSignals(rep, bv, sig, hubbleAvailable, tier0Mode)
		o.scrubDashNetView(view)
		o.syncWorkspaceView(view)
		return view, nil

	default:
		return nil, fmt.Errorf("unknown dashboard %q (supported: sre, compute, topo, net)", sub)
	}
}

func (o *Orchestrator) collectDashNetSignals(ctx context.Context, reader engine.ClusterReader, ns string, bv *engine.BlastRadiusView) *engine.NetworkSignals {
	sigProv, ok := reader.(engine.NetworkTelemetryProvider)
	if !ok {
		return nil
	}
	var nodeNames []string
	if bv != nil {
		seen := make(map[string]bool)
		for _, n := range bv.Nodes {
			if strings.EqualFold(n.Ref.Resource, "nodes") && strings.TrimSpace(n.Ref.Name) != "" && !seen[n.Ref.Name] {
				seen[n.Ref.Name] = true
				nodeNames = append(nodeNames, n.Ref.Name)
			}
		}
	}
	sig, err := sigProv.NetworkSignals(ctx, engine.NetworkSignalsQuery{
		Namespace: ns,
		NodeNames: nodeNames,
	})
	if err != nil {
		sig = &engine.NetworkSignals{
			Available:      false,
			Source:         "unavailable",
			DegradedReason: err.Error(),
		}
	}
	if sig == nil {
		return nil
	}
	cp := *sig
	cp.DegradedReason = o.scrubInline(cp.DegradedReason)
	if len(sig.TopDropReasons) > 0 {
		cp.TopDropReasons = make([]engine.DropReasonCount, len(sig.TopDropReasons))
		for i, dr := range sig.TopDropReasons {
			dr.Reason = o.scrubInline(dr.Reason)
			cp.TopDropReasons[i] = dr
		}
	}
	return &cp
}

func (o *Orchestrator) detectDashNetHubble(ctx context.Context, reader engine.ClusterReader) bool {
	if caps, err := reader.Capabilities(ctx); err == nil && caps != nil && caps.HubbleRelay {
		return true
	}
	if hp, ok := reader.(engine.HubbleProbeProvider); ok {
		if okProbe, err := hp.DetectHubbleRelay(ctx); err == nil && okProbe {
			return true
		}
	}
	return false
}

func (o *Orchestrator) scrubDashNetView(view *engine.ViewSpec) {
	if view == nil {
		return
	}
	view.Subtitle = o.scrubInline(view.Subtitle)
	if view.Cockpit != nil {
		for i := range view.Cockpit.DegradedSources {
			view.Cockpit.DegradedSources[i] = o.scrubInline(view.Cockpit.DegradedSources[i])
		}
	}
}

func computeDashSev(crit, warn bool) engine.Severity {
	switch {
	case crit:
		return engine.SeverityCritical
	case warn:
		return engine.SeverityWarning
	default:
		return engine.SeverityInfo
	}
}
