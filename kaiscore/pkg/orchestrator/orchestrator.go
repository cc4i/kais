// Package orchestrator implements the centralized middle layer: a Tier-0 local fast-path
// for explicit commands and shortcuts, and an LLM-only natural-language path (optional
// System 1 prefill router + System 2 ADK agent) over a single shared WorkspaceState.
package orchestrator

import (
	"context"
	"errors"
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

const tier0Mode = "tier0-local"

// system2ToolNames advertises the System 2 tool surface to the optional System 1 router.
var system2ToolNames = []string{
	"list_kube_contexts", "switch_kube_context", "list_resources", "get_resource", "get_pod_logs",
	"get_workload_perf", "get_cluster_health", "get_blast_radius", "run_upgrade_check", "propose_resource_patch",
}

// AINotConfiguredError is returned for natural-language requests (and diagnose --deep) when no
// System 2 model is configured. kais never falls back to keyword heuristics.
type AINotConfiguredError struct {
	Query string
}

func (e *AINotConfiguredError) Error() string {
	return fmt.Sprintf("no AI model configured for natural-language requests (query %q): add a System 2 profile "+
		"(cloud API key, or local Ollama such as gemma-4-26b-a4b-it) to ~/.config/kais/kais.yaml, "+
		"or use Tier-0 commands such as `health`, `upgrade-check`, `ctx`, `:po`, `:no`, `:deploy`, `:svc`", e.Query)
}

// Dependencies injects pure-domain interfaces into the centralized Orchestrator.
type Dependencies struct {
	// ContextManager, when set, is the single owner of the active context and reader; Reader and
	// ClusterContext are then ignored.
	ContextManager    engine.ContextManager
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

// New constructs a centralized Orchestrator; the workspace policy mode follows PolicyGate.
func New(deps Dependencies) *Orchestrator {
	if deps.Scrubber == nil {
		deps.Scrubber = redact.DefaultScrubber()
	}
	if deps.EscalateThreshold <= 0 {
		deps.EscalateThreshold = 0.60
	}
	o := &Orchestrator{deps: deps}
	ctxName := deps.ClusterContext
	if deps.ContextManager != nil {
		ctxName = deps.ContextManager.CurrentContext()
	}
	o.workspace = engine.WorkspaceState{
		ClusterContext: ctxName,
		Namespace:      deps.Namespace,
		PolicyMode:     o.policyFor(ctxName),
		ActiveView:     engine.ViewDynamicTable,
	}
	return o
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

func (o *Orchestrator) policyFor(ctxName string) engine.PolicyMode {
	if o.deps.PolicyGate == nil {
		return engine.PolicyObserve
	}
	return o.deps.PolicyGate.EffectiveMode(ctxName)
}

// active atomically returns the live context name and reader.
func (o *Orchestrator) active() (string, engine.ClusterReader, error) {
	if o.deps.ContextManager != nil {
		return o.deps.ContextManager.Current()
	}
	if o.deps.Reader == nil {
		return o.deps.ClusterContext, nil, errors.New("no cluster reader configured")
	}
	return o.deps.ClusterContext, o.deps.Reader, nil
}

// syncContext re-reads the live context from ContextManager and re-binds workspace policy.
// A context change clears namespace and active resource. It reports whether the context changed.
func (o *Orchestrator) syncContext() bool {
	if o.deps.ContextManager == nil {
		return false
	}
	name := o.deps.ContextManager.CurrentContext()
	mode := o.policyFor(name)
	o.mu.Lock()
	defer o.mu.Unlock()
	changed := name != o.workspace.ClusterContext
	if changed {
		o.workspace.ClusterContext = name
		o.workspace.Namespace = ""
		o.workspace.ActiveResource = nil
	}
	o.workspace.PolicyMode = mode
	return changed
}

// Dispatch processes every shortcut, chip click, CLI command, undo, or natural-language query.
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
		return nil, errors.New("policy gate not configured")
	}
	ctxName, reader, err := o.active()
	if err != nil {
		return nil, err
	}
	dryOnly := strings.Contains(act.Input, "--dry-run")
	auditID := strings.Fields(act.Input)[0]
	preview, rec, err := o.deps.PolicyGate.UndoForContext(ctx, reader, ctxName, auditID, dryOnly)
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
		Subtitle:    fmt.Sprintf("Context %s | Target %s | DryRunPassed=%v", ctxName, preview.Target.FQN(), preview.DryRunPassed),
		Tier:        engine.TierLocalFast,
		RouterMode:  tier0Mode,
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
	if cmd.verb == "ctx" || cmd.verb == "context" || cmd.verb == "contexts" {
		return o.handleCtx(cmd)
	}

	ctxName, reader, err := o.active()
	if err != nil {
		return nil, err
	}

	switch cmd.verb {
	case "health":
		rep, err := health.NewRunner(reader, ctxName).Run(ctx, ns)
		if err != nil {
			return nil, err
		}
		view := engine.FormatHealthView(rep, "Cluster Health Report", engine.TierLocalFast, tier0Mode, nil)
		o.updateWorkspace(view, "", nil)
		return view, nil

	case "upgrade-check":
		rep, err := health.NewRunner(reader, ctxName).RunUpgradeReadiness(ctx, ns)
		if err != nil {
			return nil, err
		}
		view := engine.FormatHealthView(rep, "Kubernetes Upgrade Readiness", engine.TierLocalFast, tier0Mode, nil)
		o.updateWorkspace(view, "", nil)
		return view, nil

	case "perf":
		target := cmd.target
		if target == "" && act.Target != nil {
			target = act.Target.Name
		}
		rep, err := signals.NewCollector(reader, o.deps.Scrubber).AnalyzeWorkload(ctx, ns, target)
		if err != nil {
			return nil, err
		}
		view := engine.FormatPerfView(rep, engine.TierLocalFast, tier0Mode, nil)
		o.updateWorkspace(view, "", &rep.Target)
		return view, nil

	case "topo", "graph":
		g, err := graph.NewBuilder(reader).Build(ctx, ns)
		if err != nil {
			return nil, err
		}
		ref := engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: ns, Name: cmd.target}
		if act.Target != nil {
			ref = *act.Target
		}
		view := engine.FormatGraphView(g.TopDown(ref), engine.TierLocalFast, tier0Mode, nil)
		o.updateWorkspace(view, "", &ref)
		return view, nil

	case "diagnose":
		return o.handleDiagnose(ctx, act, cmd, ns, ctxName, reader, onDelta)

	default:
		// Tier-0 k9s resource alias fast-path (":po -n prod", ":no", ":deploy", ":svc") with 0 AI calls.
		gvr, err := reader.ResolveGVR(ctx, cmd.verb)
		if err != nil {
			return nil, err
		}
		listNS := ns
		if engine.IsClusterScopedGVR(gvr) {
			listNS = ""
		}
		docs, err := reader.List(ctx, gvr, engine.ListOptions{Namespace: listNS})
		if err != nil {
			return nil, err
		}
		view := engine.FormatResourceTable(tier0Title(cmd.verb, gvr, listNS, ctxName), gvr, docs, engine.TierLocalFast)
		view.RouterMode = tier0Mode
		o.updateWorkspace(view, "", nil)
		return view, nil
	}
}

func tier0Title(verb string, gvr engine.GVR, ns, ctxName string) string {
	label := strings.ToUpper(verb)
	switch {
	case engine.IsClusterScopedGVR(gvr) && ctxName != "":
		return fmt.Sprintf("%s (%s)", label, ctxName)
	case engine.IsClusterScopedGVR(gvr):
		return label
	case ns == "":
		return label + " (all namespaces)"
	default:
		return fmt.Sprintf("%s (%s)", label, ns)
	}
}

// handleCtx lists local kubeconfig contexts or switches to one (session-scoped, local allowlist only).
func (o *Orchestrator) handleCtx(cmd parsedCommand) (*engine.ViewSpec, error) {
	if o.deps.ContextManager == nil {
		return nil, errors.New("context management unavailable: no local kubeconfig context manager configured")
	}
	subtitle := "Local kubeconfig contexts (switching is limited to these)"
	if cmd.target != "" {
		if _, err := o.deps.ContextManager.SwitchContext(cmd.target); err != nil {
			return nil, err
		}
		o.syncContext()
		subtitle = fmt.Sprintf("Switched active context to %s for this session (local kubeconfig on disk was not modified)", o.deps.ContextManager.CurrentContext())
	}
	infos, err := o.deps.ContextManager.ListContexts()
	if err != nil {
		return nil, err
	}
	view := engine.FormatContextsView("Kube Contexts", subtitle, infos, o.policyFor, engine.TierLocalFast, tier0Mode)
	o.updateWorkspace(view, "", nil)
	return view, nil
}

func (o *Orchestrator) handleDiagnose(ctx context.Context, act engine.Action, cmd parsedCommand, ns, ctxName string, reader engine.ClusterReader, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
	if act.Deep && o.deps.DeepAgent == nil {
		return nil, &AINotConfiguredError{Query: o.deps.Scrubber.ScrubText(act.Input)}
	}
	targetName := cmd.target
	targetResource := "deployments"
	if strings.Contains(targetName, "/") {
		parts := strings.SplitN(targetName, "/", 2)
		if gvr, err := reader.ResolveGVR(ctx, parts[0]); err == nil {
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

	healthRep, _ := health.NewRunner(reader, ctxName).Run(ctx, ns)
	perfRep, _ := signals.NewCollector(reader, o.deps.Scrubber).AnalyzeWorkload(ctx, ns, targetName)
	var bv *engine.BlastRadiusView
	if g, err := graph.NewBuilder(reader).Build(ctx, ns); err == nil {
		bv = g.TopDown(engine.ResourceRef{Version: "v1", Resource: targetResource, Namespace: ns, Name: targetName})
	}

	view := engine.FormatPerfView(perfRep, engine.TierLocalFast, tier0Mode, nil)
	view.Title = fmt.Sprintf("Diagnosis: %s/%s", ns, targetName)
	view.Health = healthRep
	view.Graph = bv
	var activeRef *engine.ResourceRef
	if perfRep != nil {
		activeRef = &perfRep.Target
	}

	if !act.Deep {
		o.updateWorkspace(view, "", activeRef)
		return view, nil
	}

	deepRes, err := o.deps.DeepAgent.Analyze(ctx, engine.DeepAnalysisRequest{
		Query:       fmt.Sprintf("Diagnose %s/%s in namespace %s", targetResource, targetName, ns),
		Workspace:   o.Workspace(),
		Turn0Health: healthRep,
		Turn0Perf:   perfRep,
		Turn0Graph:  bv,
	}, onDelta)
	changed := o.syncContext()
	if err != nil {
		return nil, err
	}
	if changed {
		activeRef = nil
	}
	view.Tier = engine.TierSystem2Deep
	view.RouterMode = formatRouterMode(deepRes.Provider, deepRes.Model)
	view.Narrative = deepRes.Narrative
	o.updateWorkspace(view, o.outbound(deepRes), activeRef)
	return view, nil
}

func (o *Orchestrator) handleNaturalLanguage(ctx context.Context, act engine.Action, ns string, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
	query := o.deps.Scrubber.ScrubText(act.Input)
	if act.SessionID != "" {
		o.mu.Lock()
		o.workspace.SessionID = act.SessionID
		o.mu.Unlock()
	}
	if o.deps.DeepAgent == nil {
		return nil, &AINotConfiguredError{Query: query}
	}
	ws := o.Workspace()
	if ns != "" {
		ws.Namespace = ns
	}

	var dec *engine.DecisionResult
	if o.deps.DecisionRouter != nil {
		res, err := o.deps.DecisionRouter.Route(ctx, engine.DecisionRequest{
			Query:             query,
			Workspace:         ws,
			AvailableTools:    system2ToolNames,
			EscalateThreshold: o.deps.EscalateThreshold,
		})
		switch {
		case err == nil:
			dec = res
		case errors.Is(err, engine.ErrDecisionUnavailable):
			// System 1 is optional: proceed directly to System 2.
		default:
			return nil, err
		}
	}
	if dec != nil && dec.MutationIntent {
		if o.deps.PolicyGate == nil {
			return nil, &policy.DeniedError{Context: ws.ClusterContext, Mode: engine.PolicyObserve, Action: "natural-language-mutation", Reason: "no policy gate configured; mutations fail closed"}
		}
		if err := o.deps.PolicyGate.CheckMutation(ws.ClusterContext, "natural-language-mutation"); err != nil {
			return nil, err
		}
	}

	deepRes, err := o.deps.DeepAgent.Analyze(ctx, engine.DeepAnalysisRequest{Query: query, Workspace: ws}, onDelta)
	changed := o.syncContext()
	if err != nil {
		return nil, err
	}

	var view *engine.ViewSpec
	if deepRes.CapturedView != nil {
		cp := *deepRes.CapturedView
		view = &cp
	} else {
		view = &engine.ViewSpec{Kind: engine.ViewDynamicTable, Title: "kais AI Response"}
	}
	var decChips []engine.ActionChip
	if dec != nil {
		decChips = dec.Chips
	}
	view.Tier = engine.TierSystem2Deep
	view.RouterMode = formatRouterMode(deepRes.Provider, deepRes.Model)
	view.Narrative = deepRes.Narrative
	view.Chips = mergeChips(deepRes.SuggestedChips, decChips, view.Chips)

	active := act.Target
	if changed {
		active = nil
	}
	o.updateWorkspace(view, o.outbound(deepRes), active)
	return view, nil
}

func (o *Orchestrator) outbound(res *engine.DeepAnalysisResult) string {
	if res.OutboundPayload != "" {
		return res.OutboundPayload
	}
	return o.deps.DeepAgent.LastOutboundPayload()
}

func formatRouterMode(provider, model string) string {
	switch {
	case provider != "" && model != "":
		return provider + "/" + model
	case provider != "":
		return provider
	case model != "":
		return model
	default:
		return "system2"
	}
}

// mergeChips concatenates chip lists in precedence order, dropping invalid chips and duplicate
// commands, and clamps the result to the 4-chip ViewSpec limit.
func mergeChips(lists ...[]engine.ActionChip) []engine.ActionChip {
	var out []engine.ActionChip
	seen := map[string]bool{}
	for _, list := range lists {
		for _, c := range list {
			if len(out) == 4 {
				return out
			}
			if c.Validate() != nil || seen[c.Command] {
				continue
			}
			seen[c.Command] = true
			out = append(out, c)
		}
	}
	return out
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
