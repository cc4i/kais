// Package orchestrator implements the centralized v3.0 middle layer combining
// Tier-0 local fast-path, Tier-1 System-1 decision routing, Tier-2 System-2
// deep reasoning escalation, and a single shared WorkspaceState.
package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/graph"
	"github.com/cc4i/kais/kaiscore/pkg/health"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
	"github.com/cc4i/kais/kaiscore/pkg/signals"
)

// Dependencies injects pure-domain interfaces into the centralized Orchestrator.
type Dependencies struct {
	Reader            engine.ClusterReader
	DecisionRouter    engine.DecisionRouter
	DeepAgent         engine.DeepAgent
	PolicyGate        *policy.Gate
	Scrubber          *redact.Scrubber
	ClusterContext    string
	Namespace         string
	EscalateThreshold float64
}

// Orchestrator owns the single shared WorkspaceState and unified Action dispatch bus.
type Orchestrator struct {
	deps Dependencies

	mu        sync.RWMutex
	workspace engine.WorkspaceState
}

// New constructs a centralized Orchestrator initialized to observe mode unless overridden by PolicyGate.
func New(deps Dependencies) *Orchestrator {
	if deps.Scrubber == nil {
		deps.Scrubber = redact.DefaultScrubber()
	}
	if deps.EscalateThreshold <= 0 {
		deps.EscalateThreshold = 0.60
	}
	mode := engine.PolicyObserve
	if deps.PolicyGate != nil {
		mode = deps.PolicyGate.EffectiveMode(deps.ClusterContext)
	}
	return &Orchestrator{
		deps: deps,
		workspace: engine.WorkspaceState{
			ClusterContext: deps.ClusterContext,
			Namespace:      deps.Namespace,
			PolicyMode:     mode,
			ActiveView:     engine.ViewDynamicTable,
		},
	}
}

// Workspace returns a concurrency-safe snapshot of the current shared WorkspaceState.
func (o *Orchestrator) Workspace() engine.WorkspaceState {
	o.mu.RLock()
	defer o.mu.RUnlock()
	cp := o.workspace
	if len(o.workspace.ViewStack) > 0 {
		cp.ViewStack = append([]engine.ViewKind(nil), o.workspace.ViewStack...)
	}
	return cp
}

// PopView pops the previous ViewKind from WorkspaceState (mapped to Esc in TUI).
func (o *Orchestrator) PopView() (engine.ViewKind, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.workspace.PopView()
}

// Dispatch processes every shortcut, chip click, CLI command, undo, or natural-language query
// through the centralized Tier 0 -> Tier 1 -> Tier 2 pipeline.
func (o *Orchestrator) Dispatch(ctx context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
	if err := act.Validate(); err != nil {
		return nil, err
	}
	ns := act.Namespace
	if ns == "" {
		ns = o.Workspace().Namespace
	}

	switch act.Kind {
	case engine.ActionUndo:
		return o.handleUndo(ctx, act)
	case engine.ActionShortcut, engine.ActionChipClick, engine.ActionCLI:
		return o.handleLocalOrCLI(ctx, act, ns, onDelta)
	case engine.ActionNaturalLanguage:
		return o.handleNaturalLanguage(ctx, act, ns, onDelta)
	default:
		return nil, fmt.Errorf("unsupported action kind %q", act.Kind)
	}
}

func (o *Orchestrator) handleUndo(ctx context.Context, act engine.Action) (*engine.ViewSpec, error) {
	if o.deps.PolicyGate == nil {
		return nil, fmt.Errorf("policy gate not configured")
	}
	dryOnly := strings.Contains(act.Input, "--dry-run")
	auditID := strings.Fields(act.Input)[0]
	preview, rec, err := o.deps.PolicyGate.Undo(ctx, o.deps.Reader, auditID, dryOnly)
	if err != nil {
		return nil, err
	}
	title := fmt.Sprintf("Undo Rollback Preview: %s", auditID)
	if !dryOnly {
		title = fmt.Sprintf("Undo Rollback Applied: %s (audit=%s)", auditID, rec.ID)
	}
	view := &engine.ViewSpec{
		Kind:        engine.ViewDiffConfirmation,
		Title:       title,
		Subtitle:    fmt.Sprintf("Target %s | DryRunPassed=%v", preview.Target.FQN(), preview.DryRunPassed),
		Tier:        engine.TierLocalFast,
		RouterMode:  "tier0-local",
		DiffPreview: preview,
	}
	o.updateWorkspace(view, "", nil)
	return view, nil
}

func (o *Orchestrator) handleLocalOrCLI(ctx context.Context, act engine.Action, ns string, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
	cmd := parseCommand(act.Input, ns)
	if cmd.namespace != "" {
		ns = cmd.namespace
	}

	switch cmd.verb {
	case "health":
		rep, err := health.NewRunner(o.deps.Reader, o.deps.ClusterContext).Run(ctx, ns)
		if err != nil {
			return nil, err
		}
		view := healthReportToView(rep, "Cluster Health Report", engine.TierLocalFast)
		view.RouterMode = "tier0-local"
		o.updateWorkspace(view, "", nil)
		return view, nil

	case "upgrade-check":
		rep, err := health.NewRunner(o.deps.Reader, o.deps.ClusterContext).RunUpgradeReadiness(ctx, ns)
		if err != nil {
			return nil, err
		}
		view := healthReportToView(rep, "Kubernetes Upgrade Readiness", engine.TierLocalFast)
		view.RouterMode = "tier0-local"
		o.updateWorkspace(view, "", nil)
		return view, nil

	case "perf":
		target := cmd.target
		if target == "" && act.Target != nil {
			target = act.Target.Name
		}
		rep, err := signals.NewCollector(o.deps.Reader, o.deps.Scrubber).AnalyzeWorkload(ctx, ns, target)
		if err != nil {
			return nil, err
		}
		view := perfReportToView(rep, engine.TierLocalFast, nil, "tier0-local")
		o.updateWorkspace(view, "", &rep.Target)
		return view, nil

	case "topo", "graph":
		g, err := graph.NewBuilder(o.deps.Reader).Build(ctx, ns)
		if err != nil {
			return nil, err
		}
		ref := engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: ns, Name: cmd.target}
		if act.Target != nil {
			ref = *act.Target
		}
		bv := g.TopDown(ref)
		view := graphToView(bv, engine.TierLocalFast, nil, "tier0-local")
		o.updateWorkspace(view, "", &ref)
		return view, nil

	case "diagnose":
		return o.handleDiagnose(ctx, act, cmd, ns, onDelta)

	default:
		// Tier-0 k9s resource alias fast-path (e.g., ":po -n prod", ":deploy", ":svc") with 0 AI calls.
		gvr, err := o.deps.Reader.ResolveGVR(ctx, cmd.verb)
		if err != nil {
			return nil, err
		}
		docs, err := o.deps.Reader.List(ctx, gvr, engine.ListOptions{Namespace: ns})
		if err != nil {
			return nil, err
		}
		view := resourceDocsToTable(fmt.Sprintf("%s (%s)", strings.ToUpper(cmd.verb), ns), gvr, docs, engine.TierLocalFast)
		view.RouterMode = "tier0-local"
		o.updateWorkspace(view, "", nil)
		return view, nil
	}
}

func (o *Orchestrator) handleDiagnose(ctx context.Context, act engine.Action, cmd parsedCommand, ns string, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
	targetName := cmd.target
	targetResource := "deployments"
	if strings.Contains(targetName, "/") {
		parts := strings.SplitN(targetName, "/", 2)
		if gvr, err := o.deps.Reader.ResolveGVR(ctx, parts[0]); err == nil {
			targetResource = gvr.Resource
		}
		targetName = parts[1]
	}
	if act.Target != nil && act.Target.Name != "" {
		targetName = act.Target.Name
		if act.Target.Resource != "" {
			targetResource = act.Target.Resource
		}
	}

	healthRep, _ := health.NewRunner(o.deps.Reader, o.deps.ClusterContext).Run(ctx, ns)
	perfRep, _ := signals.NewCollector(o.deps.Reader, o.deps.Scrubber).AnalyzeWorkload(ctx, ns, targetName)
	var bv *engine.BlastRadiusView
	if g, err := graph.NewBuilder(o.deps.Reader).Build(ctx, ns); err == nil {
		bv = g.TopDown(engine.ResourceRef{Version: "v1", Resource: targetResource, Namespace: ns, Name: targetName})
	}

	view := perfReportToView(perfRep, engine.TierLocalFast, nil, "tier0-local")
	view.Title = fmt.Sprintf("Diagnosis: %s/%s", ns, targetName)
	view.Health = healthRep
	view.Graph = bv

	if act.Deep && o.deps.DeepAgent != nil {
		deepRes, err := o.deps.DeepAgent.Analyze(ctx, engine.DeepAnalysisRequest{
			Query:       fmt.Sprintf("Diagnose %s/%s in namespace %s", targetResource, targetName, ns),
			Workspace:   o.Workspace(),
			Turn0Health: healthRep,
			Turn0Perf:   perfRep,
			Turn0Graph:  bv,
		}, onDelta)
		if err != nil {
			return nil, err
		}
		view.Tier = engine.TierSystem2Deep
		view.Narrative = deepRes.Narrative
		o.updateWorkspace(view, deepRes.OutboundPayload, &perfRep.Target)
		return view, nil
	}

	o.updateWorkspace(view, "", &perfRep.Target)
	return view, nil
}

func (o *Orchestrator) handleNaturalLanguage(ctx context.Context, act engine.Action, ns string, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
	if act.SessionID != "" {
		o.mu.Lock()
		o.workspace.SessionID = act.SessionID
		o.mu.Unlock()
	}
	ws := o.Workspace()
	if ns != "" {
		ws.Namespace = ns
	}
	req := engine.DecisionRequest{
		Query:             o.deps.Scrubber.ScrubText(act.Input),
		Workspace:         ws,
		AvailableTools:    []string{"run_health_scan", "run_perf_signals", "run_blast_radius", "run_upgrade_check", "run_log_anomalies"},
		EscalateThreshold: o.deps.EscalateThreshold,
	}

	var dec *engine.DecisionResult
	var err error
	if o.deps.DecisionRouter != nil {
		dec, err = o.deps.DecisionRouter.Route(ctx, req)
	}
	if err != nil || dec == nil {
		dec = DeterministicRoute(req)
	}

	// PolicyGate hard-blocks mutation intent in default observe mode.
	if dec.MutationIntent && o.deps.PolicyGate != nil {
		if denyErr := o.deps.PolicyGate.CheckMutation(ws.ClusterContext, "natural-language-mutation"); denyErr != nil {
			return nil, denyErr
		}
	}

	targetName := extractTargetWorkload(act.Input, act.Target)
	tier := engine.TierSystem1Fast
	if dec.RouterMode == "deterministic-tier0" {
		tier = engine.TierLocalFast
	}

	var (
		healthRep *engine.HealthReport
		perfRep   *engine.AppPerformanceReport
		graphView *engine.BlastRadiusView
		logRep    *engine.LogAnomalyReport
		view      *engine.ViewSpec
	)

	// Execute deterministic Turn-0 tools selected by System 1.
	runTool := func(name string) {
		switch name {
		case "run_perf_signals":
			perfRep, _ = signals.NewCollector(o.deps.Reader, o.deps.Scrubber).AnalyzeWorkload(ctx, ns, targetName)
		case "run_health_scan":
			healthRep, _ = health.NewRunner(o.deps.Reader, o.deps.ClusterContext).Run(ctx, ns)
		case "run_upgrade_check":
			healthRep, _ = health.NewRunner(o.deps.Reader, o.deps.ClusterContext).RunUpgradeReadiness(ctx, ns)
		case "run_blast_radius":
			if g, gErr := graph.NewBuilder(o.deps.Reader).Build(ctx, ns); gErr == nil {
				ref := engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: ns, Name: targetName}
				graphView = g.TopDown(ref)
			}
		case "run_log_anomalies":
			if targetName != "" {
				logRep, _ = signals.NewCollector(o.deps.Reader, o.deps.Scrubber).AnalyzeLogs(ctx, ns, targetName, "", engine.LogOptions{TailLines: 200})
			}
		}
	}
	for _, tName := range dec.Tools {
		runTool(tName)
	}

	switch dec.ViewKind {
	case engine.ViewPerformanceCanvas:
		if perfRep == nil {
			runTool("run_perf_signals")
		}
		if perfRep != nil {
			view = perfReportToView(perfRep, tier, dec.Chips, dec.RouterMode)
		}
	case engine.ViewTopologyGraph:
		if graphView == nil {
			runTool("run_blast_radius")
		}
		if graphView != nil {
			view = graphToView(graphView, tier, dec.Chips, dec.RouterMode)
		}
	case engine.ViewLogAnomaly:
		if logRep == nil {
			runTool("run_log_anomalies")
		}
		if logRep != nil {
			view = &engine.ViewSpec{
				Kind:         engine.ViewLogAnomaly,
				Title:        fmt.Sprintf("Log Anomalies: %s", logRep.Target.FQN()),
				Subtitle:     fmt.Sprintf("%d error lines (%.1f/m) | p95=%.0fms", logRep.ErrorLines, logRep.ErrorRatePerMin, logRep.P95Ms),
				Tier:         tier,
				RouterMode:   dec.RouterMode,
				LogAnomalies: logRep,
				Chips:        dec.Chips,
			}
		}
	}

	if view == nil {
		if healthRep == nil {
			runTool("run_health_scan")
		}
		if healthRep != nil {
			view = healthReportToView(healthRep, "Cluster Health & Diagnostics", tier)
			view.RouterMode = dec.RouterMode
			if len(dec.Chips) > 0 {
				view.Chips = dec.Chips
			}
		} else {
			view = &engine.ViewSpec{
				Kind:       engine.ViewDynamicTable,
				Title:      "kais Analysis",
				Tier:       tier,
				RouterMode: dec.RouterMode,
				Chips:      dec.Chips,
			}
		}
	}

	// Escalate to System 2 (ADK-Go v2 DeepAgent) when calibrated probability meets threshold or --deep is requested.
	outbound := ""
	if (dec.EscalateSystem2 || act.Deep) && o.deps.DeepAgent != nil {
		deepRes, dErr := o.deps.DeepAgent.Analyze(ctx, engine.DeepAnalysisRequest{
			Query:       req.Query,
			Workspace:   ws,
			Turn0Health: healthRep,
			Turn0Perf:   perfRep,
			Turn0Graph:  graphView,
		}, onDelta)
		if dErr != nil {
			return nil, dErr
		}
		view.Tier = engine.TierSystem2Deep
		view.Narrative = deepRes.Narrative
		outbound = deepRes.OutboundPayload
		if outbound == "" {
			outbound = o.deps.DeepAgent.LastOutboundPayload()
		}
	}

	o.updateWorkspace(view, outbound, act.Target)
	return view, nil
}

func (o *Orchestrator) updateWorkspace(view *engine.ViewSpec, outbound string, active *engine.ResourceRef) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if view != nil && view.Kind.Valid() {
		o.workspace.PushView(view.Kind)
	}
	if active != nil {
		cp := *active
		o.workspace.ActiveResource = &cp
	}
	if outbound != "" {
		o.workspace.LastPayload = outbound
	}
}
