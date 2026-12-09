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
		snap := engine.NewSnapshotCacheReader(reader)
		defer snap.Clear()
		runner := health.NewRunner(snap, ctxName)
		var (
			rep *engine.HealthReport
			err error
		)
		opts := engine.DashSREOptions{IncludeAll: cmd.includeAll}
		if cmd.includeAll {
			rep, err = runner.Run(ctx, ns)
		} else {
			rep, err = runner.RunRuntime(ctx, ns)
		}
		if err != nil {
			return nil, err
		}
		if !cmd.includeAll && rep != nil {
			runtimeFindings := make([]engine.Finding, 0, len(rep.Findings))
			hidden := 0
			for _, f := range rep.Findings {
				if engine.EffectiveFindingCategory(f) != engine.FindingCategoryRuntime {
					hidden++
					continue
				}
				runtimeFindings = append(runtimeFindings, f)
			}
			if hidden > 0 {
				rep.Findings = runtimeFindings
				rep.Score = health.ComputeScore(rep.Findings)
				if len(rep.Incidents) > 0 {
					filteredInc := make([]engine.Incident, 0, len(rep.Incidents))
					for _, inc := range rep.Incidents {
						rtIncFindings := make([]engine.Finding, 0, len(inc.Findings))
						for _, f := range inc.Findings {
							if engine.EffectiveFindingCategory(f) == engine.FindingCategoryRuntime {
								rtIncFindings = append(rtIncFindings, f)
							}
						}
						if len(rtIncFindings) > 0 {
							inc.Findings = rtIncFindings
							filteredInc = append(filteredInc, inc)
						}
					}
					rep.Incidents = filteredInc
				}
				opts.HiddenAdvisories = hidden
			}
		}
		o.scrubHealthReport(rep)
		pods, _ := snap.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ns})
		view := engine.FormatDashSREViewWithOptions(rep, len(pods), opts, tier0Mode)
		o.cacheFixedSortableView(ctxName, "dash-sre", view)
		o.syncWorkspaceView(view)
		return view, nil

	case "compute":
		snap := engine.NewSnapshotCacheReader(reader)
		defer snap.Clear()
		rep, err := signals.NewCollector(snap, o.deps.Scrubber).AnalyzeNamespaceCompute(ctx, ns)
		if err != nil {
			return nil, err
		}
		rows := make([]engine.TableRow, 0, len(rep.Rows))
		for _, r := range rep.Rows {
			ref := r.Target
			cfsVal := fmt.Sprintf("%.1f%%", r.CFSThrottlePct)
			if r.CFSDataUnavailable {
				cfsVal = "n/a"
			}
			memVal := fmt.Sprintf("%.1f%%", r.MemoryHeadroomPct)
			if r.MemoryHeadroomUnavailable {
				memVal = "n/a"
			}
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
					cfsVal,
					memVal,
					fmt.Sprintf("%d", r.OOMCount24h),
					hpaVal,
					pdbVal,
				},
				Ref:      &ref,
				Severity: r.Severity,
			})
		}
		cfsKPI := engine.CockpitKPI{
			Label:    "AVG CFS THROTTLE",
			Value:    fmt.Sprintf("%.1f%%", rep.AvgCFSThrottlePct),
			Detail:   fmt.Sprintf("%d workload(s)", len(rep.Rows)),
			Pct:      rep.AvgCFSThrottlePct,
			HasBar:   true,
			Severity: computeDashSev(rep.AvgCFSThrottlePct >= 50, rep.AvgCFSThrottlePct >= 25),
		}
		if rep.CFSDataUnavailable {
			cfsKPI.Value = "n/a"
			cfsKPI.Pct = 0
			cfsKPI.HasBar = false
			cfsKPI.Severity = engine.SeverityInfo
		}
		memKPI := engine.CockpitKPI{
			Label:    "MIN MEM HEADROOM",
			Value:    fmt.Sprintf("%.1f%%", rep.MinMemoryHeadroomPct),
			Detail:   "lowest container",
			Pct:      100 - rep.MinMemoryHeadroomPct,
			HasBar:   true,
			Severity: computeDashSev(rep.MinMemoryHeadroomPct <= 15, rep.MinMemoryHeadroomPct <= 30),
		}
		if rep.MemoryHeadroomUnavailable {
			memKPI.Value = "n/a"
			memKPI.Pct = 0
			memKPI.HasBar = false
			memKPI.Severity = engine.SeverityInfo
		}
		kpis := []engine.CockpitKPI{
			cfsKPI,
			memKPI,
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
		accelSig := o.collectDashComputeAccelSignals(ctx, snap, ns)
		view := engine.FormatDashComputeViewWithAccel(ns, rows, kpis, rep.DegradedSources, accelSig, tier0Mode)
		o.scrubDashNetView(view)
		o.syncWorkspaceView(view)
		return view, nil

	case "topo":
		var bv *engine.BlastRadiusView
		var targetRef *engine.ResourceRef
		if len(cmd.extraTargets) > 0 {
			subCmd := parsedCommand{
				verb:         "topo",
				target:       cmd.extraTargets[0],
				bottomUp:     cmd.bottomUp,
				namespace:    cmd.namespace,
				hasNamespace: cmd.hasNamespace,
			}
			resolved, rawTarget, err := o.resolveTarget(ctx, reader, act, subCmd, ns, "deployments", false)
			if err != nil {
				return nil, err
			}
			bareDefault := rawTarget != "" && !strings.Contains(rawTarget, "/")
			resolved = resolveNamespacedRefIfEmpty(ctx, reader, resolved, bareDefault)
			targetRef = &resolved
			// Build the graph in the resolved target's namespace (not the workspace namespace).
			g, err := graph.NewBuilder(reader).Build(ctx, resolved.Namespace)
			if err != nil {
				return nil, err
			}
			if cmd.bottomUp {
				bv = g.BottomUp(resolved)
			} else {
				bv = g.TopDown(resolved)
			}
		} else {
			g, err := graph.NewBuilder(reader).Build(ctx, ns)
			if err != nil {
				return nil, err
			}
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
		snap := engine.NewSnapshotCacheReader(reader)
		defer snap.Clear()
		rep, g, err := health.NewRunner(snap, ctxName).RunAnalyzersWithGraph(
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
		o.scrubHealthReport(rep)
		if g == nil {
			g, err = graph.NewBuilder(snap).Build(ctx, ns)
			if err != nil {
				return nil, err
			}
		}
		bv := g.NetworkOverview(ns)
		if cmd.bottomUp {
			bv = g.BottomUp(bv.Root)
		}

		sig := o.collectDashNetSignals(ctx, snap, ns)
		hubbleAvailable := o.detectDashNetHubble(ctx, snap)
		view := engine.FormatDashNetViewWithSignals(rep, bv, sig, hubbleAvailable, tier0Mode)
		o.scrubDashNetView(view)
		o.syncWorkspaceView(view)
		return view, nil

	case "accel", "accelerators":
		if cmd.wide || cmd.hasCols {
			return nil, fmt.Errorf("dash accel uses fixed columns and does not support --wide or --cols")
		}
		snap := engine.NewSnapshotCacheReader(reader)
		defer snap.Clear()
		sig, err := o.collectAcceleratorSignals(ctx, snap, engine.AcceleratorSignalsQuery{
			Namespace:    ns,
			IncludeTierB: true,
		})
		if err != nil {
			return nil, err
		}
		scrubbed := o.scrubAcceleratorSignals(sig)
		view := engine.FormatDashAccelView(scrubbed, ns, tier0Mode)
		o.scrubDashNetView(view)
		if cmd.hasSort {
			view = engine.SortDynamicTableView(view, engine.ParseSortSpec(cmd.sortSpec))
		}
		o.cacheFixedSortableView(ctxName, "dash-accel", view)
		o.syncWorkspaceView(view)
		return view, nil

	default:
		return nil, fmt.Errorf("unknown dashboard %q (supported: sre, compute, topo, net, accel)", sub)
	}
}

func (o *Orchestrator) collectDashComputeAccelSignals(ctx context.Context, reader engine.ClusterReader, ns string) *engine.AcceleratorSignals {
	q := engine.AcceleratorSignalsQuery{
		Namespace:    ns,
		IncludeTierB: false, // CO-2: :dash compute MUST stay strictly Tier-A only (0 pods/proxy calls).
	}
	if atp, ok := engine.AsAcceleratorTelemetryProvider(reader); ok {
		sig, err := atp.AcceleratorSignals(ctx, q)
		if err != nil || sig == nil || !sig.Detected {
			return nil
		}
		return o.scrubAcceleratorSignals(sig)
	}
	sig, err := signals.CollectTierAAcceleratorSignals(ctx, reader, o.deps.Scrubber, q)
	if err != nil || sig == nil || !sig.Detected {
		return nil
	}
	return o.scrubAcceleratorSignals(sig)
}

func (o *Orchestrator) collectDashNetSignals(ctx context.Context, reader engine.ClusterReader, ns string) *engine.NetworkSignals {
	sigProv, ok := engine.AsNetworkTelemetryProvider(reader)
	if !ok {
		return nil
	}
	sig, err := sigProv.NetworkSignals(ctx, engine.NetworkSignalsQuery{
		Namespace: ns,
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
	cp.DegradedReason = scrubFindingText(o.deps.Scrubber, cp.DegradedReason)
	if len(sig.TopDropReasons) > 0 {
		cp.TopDropReasons = make([]engine.DropReasonCount, len(sig.TopDropReasons))
		for i, dr := range sig.TopDropReasons {
			dr.Reason = scrubFindingText(o.deps.Scrubber, dr.Reason)
			cp.TopDropReasons[i] = dr
		}
	}
	return &cp
}

func (o *Orchestrator) detectDashNetHubble(ctx context.Context, reader engine.ClusterReader) bool {
	if caps, err := reader.Capabilities(ctx); err == nil && caps != nil && caps.HubbleRelay {
		return true
	}
	if hp, ok := engine.AsHubbleProbeProvider(reader); ok {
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
	view.Subtitle = scrubFindingText(o.deps.Scrubber, view.Subtitle)
	if view.Cockpit != nil {
		for i := range view.Cockpit.DegradedSources {
			view.Cockpit.DegradedSources[i] = scrubFindingText(o.deps.Scrubber, view.Cockpit.DegradedSources[i])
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
