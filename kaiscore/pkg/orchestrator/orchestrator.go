// Package orchestrator implements the centralized middle layer: a Tier-0 local fast-path
// for explicit commands and shortcuts, background System-1 view enrichment, and a direct
// System-2 ADK conversational path over a single shared WorkspaceState.
package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/graph"
	"github.com/cc4i/kais/kaiscore/pkg/health"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
	"github.com/cc4i/kais/kaiscore/pkg/signals"
)

const (
	tier0Mode           = "tier0-local"
	connectProbeTimeout = 3 * time.Second
)

var rePEMCertBlock = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*CERTIFICATE-----(?:.*?-----END [A-Z0-9 ]*CERTIFICATE-----|[\sA-Za-z0-9+/=]*)`)

type payloadResetter interface {
	ResetOutboundPayload()
}

// system2ToolNames advertises the System 2 tool surface to the optional System 1 router.
var system2ToolNames = []string{
	"list_kube_contexts", "switch_kube_context", "list_resources", "get_resource", "get_pod_logs",
	"get_workload_perf", "get_cluster_health", "get_blast_radius", "run_upgrade_check",
	"get_dataplane_signals", "get_network_flows", "get_accelerator_signals",
	"propose_resource_patch", "apply_resource_patch", "run_local_command",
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
	ContextManager     engine.ContextManager
	Reader             engine.ClusterReader
	ModelManager       engine.ModelManager
	DecisionRouter     engine.DecisionRouter
	DeepAgent          engine.DeepAgent
	SkillCatalog       engine.SkillCatalogProvider
	SessionCatalog     engine.SessionCatalogProvider
	PolicyGate         *policy.Gate
	Scrubber           *redact.Scrubber
	ClusterContext     string
	Namespace          string
	EscalateThreshold  float64
	ViewsConfig        *config.ViewsConfig
	K9sViews           *config.ViewsConfig
	ViewsDir           string
	RemoteExecutor     engine.RemoteExecutor
	PortForwardManager engine.PortForwardManager
	DefaultDebugImage  string
	// StateStore, when non-nil, persists session choices (context, namespace, view, policy,
	// Kopilot/router profiles) for restore on the next TUI launch.
	StateStore      *config.StateStore
	ConfigDir       string
	Airgapped       bool
	FallbackSecrets map[string]string
	OllamaProbe     func(context.Context) ([]string, error)
}

// Orchestrator owns the single shared WorkspaceState and unified Action dispatch bus.
type Orchestrator struct {
	deps Dependencies

	connectMu              sync.Mutex
	mu                     sync.RWMutex
	workspace              engine.WorkspaceState
	contextEpoch           uint64
	serverVerCtx           string
	serverVerEpoch         uint64
	capsKnown              bool
	capsCtx                string
	capsEpoch              uint64
	metricsServerKnown     bool
	metricsServerAvailable bool
	cachedResources        []engine.DiscoveredResource
	nextTurnID             uint64
	inFlightTurnID         uint64
	inFlightCtx            string
	confirmInFlight        int64
	pendingTier0           *tier0PendingOp

	viewsCfg       *config.ViewsConfig
	k9sViews       *config.ViewsConfig
	viewsDir       string
	sessionViews   map[sessionViewKey]*sessionViewOverride
	tableSnapshots map[tableSnapshotKey]*tableSnapshot
	snapshotOrder  []tableSnapshotKey
	lastTableKey   tableSnapshotKey
	hasLastTable   bool
}

var (
	_ engine.PaletteCacheProvider   = (*Orchestrator)(nil)
	_ engine.SessionCatalogProvider = (*Orchestrator)(nil)
	_ engine.LogStreamReader        = (*Orchestrator)(nil)
	_ engine.LocalSecretDecoder     = (*Orchestrator)(nil)
)

// New constructs a centralized Orchestrator; the workspace policy mode follows PolicyGate.
func New(deps Dependencies) *Orchestrator {
	if deps.Scrubber == nil {
		deps.Scrubber = redact.DefaultScrubber()
	}
	if deps.EscalateThreshold <= 0 {
		deps.EscalateThreshold = 0.60
	}
	if len(deps.FallbackSecrets) > 0 {
		cloned := make(map[string]string, len(deps.FallbackSecrets))
		maps.Copy(cloned, deps.FallbackSecrets)
		deps.FallbackSecrets = cloned
		deps.Scrubber.RegisterStaticSecrets(cloned)
	}
	deps.Namespace = normalizeNamespace(deps.Namespace)
	o := &Orchestrator{
		deps:           deps,
		viewsCfg:       deps.ViewsConfig.Clone(),
		k9sViews:       deps.K9sViews.Clone(),
		viewsDir:       strings.TrimSpace(deps.ViewsDir),
		sessionViews:   make(map[sessionViewKey]*sessionViewOverride),
		tableSnapshots: make(map[tableSnapshotKey]*tableSnapshot),
	}
	ctxName := deps.ClusterContext
	if deps.ContextManager != nil {
		ctxName = deps.ContextManager.CurrentContext()
	}
	o.contextEpoch = o.liveContextEpoch()
	ws := engine.WorkspaceState{
		ClusterContext: ctxName,
		Namespace:      deps.Namespace,
		PolicyMode:     o.policyFor(ctxName),
	}
	if deps.ModelManager != nil {
		kp, km, _ := deps.ModelManager.ActiveKopilot()
		_, rm, _ := deps.ModelManager.ActiveRouter()
		ws.ActiveKopilotProfile = kp
		ws.ActiveKopilotModel = km
		ws.ActiveRouterModel = rm
	}
	o.workspace = ws
	return o
}

// Workspace returns a concurrency-safe snapshot of the current shared WorkspaceState.
func (o *Orchestrator) Workspace() engine.WorkspaceState {
	o.mu.RLock()
	cp := o.workspace
	if o.workspace.ActiveResource != nil {
		refCp := *o.workspace.ActiveResource
		cp.ActiveResource = &refCp
	}
	if len(o.workspace.ViewStack) > 0 {
		cp.ViewStack = append([]engine.ViewKind(nil), o.workspace.ViewStack...)
	}
	turnID, startedCtx := o.inFlightTurnID, o.inFlightCtx
	wsEpoch := o.contextEpoch
	svCtx, svEpoch := o.serverVerCtx, o.serverVerEpoch
	o.mu.RUnlock()

	if o.deps.ModelManager != nil {
		if kp, km, kStatus := o.deps.ModelManager.ActiveKopilot(); kStatus != "closed" {
			cp.ActiveKopilotProfile = kp
			cp.ActiveKopilotModel = km
		}
		if _, rm, rStatus := o.deps.ModelManager.ActiveRouter(); rStatus != "closed" {
			cp.ActiveRouterModel = rm
		}
	}

	liveCtx := cp.ClusterContext
	liveEpoch := wsEpoch
	if o.deps.ContextManager != nil {
		liveCtx = o.deps.ContextManager.CurrentContext()
		liveEpoch = o.liveContextEpoch()
	}
	if o.deps.PolicyGate != nil {
		cp.PolicyMode = o.policyFor(liveCtx)
	}
	if liveCtx != cp.ClusterContext || liveEpoch != wsEpoch {
		cp.LastPayload = ""
		cp.ServerVersion = ""
		return cp
	}
	if cp.ServerVersion != "" && (svCtx != liveCtx || svEpoch != wsEpoch) {
		cp.ServerVersion = ""
	}
	if da := o.deepAgent(); turnID > 0 && startedCtx == liveCtx && da != nil {
		if live := da.LastOutboundPayload(); live != "" {
			cp.LastPayload = live
		}
	}
	return cp
}

// CachedPaletteData returns strictly in-memory context and model profile snapshots for TUI completion
// without issuing any network or Kubernetes API calls.
func (o *Orchestrator) CachedPaletteData() engine.PaletteCache {
	var out engine.PaletteCache
	if o.deps.ContextManager != nil {
		if infos, err := o.deps.ContextManager.ListContexts(); err == nil {
			seen := make(map[string]struct{}, len(infos))
			for _, info := range infos {
				name := strings.TrimSpace(info.Name)
				if name == "" {
					continue
				}
				if _, dup := seen[name]; dup {
					continue
				}
				seen[name] = struct{}{}
				out.Contexts = append(out.Contexts, name)
			}
			sort.Strings(out.Contexts)
		}
	}
	if o.deps.ModelManager != nil {
		models := o.deps.ModelManager.ListModels()
		seenK := make(map[string]struct{}, len(models))
		seenR := make(map[string]struct{}, len(models))
		for _, m := range models {
			prof := strings.TrimSpace(m.Profile)
			if prof == "" {
				continue
			}
			switch m.Role {
			case engine.ModelRoleKopilot:
				if _, dup := seenK[prof]; !dup {
					seenK[prof] = struct{}{}
					out.KopilotProfiles = append(out.KopilotProfiles, prof)
				}
			case engine.ModelRoleRouter:
				if prof == "off" {
					continue
				}
				if _, dup := seenR[prof]; !dup {
					seenR[prof] = struct{}{}
					out.RouterProfiles = append(out.RouterProfiles, prof)
				}
			}
		}
		sort.Strings(out.KopilotProfiles)
		sort.Strings(out.RouterProfiles)
	}
	o.mu.RLock()
	cachedRes := cloneDiscoveredResources(o.cachedResources)
	o.mu.RUnlock()
	if len(cachedRes) == 0 && o.deps.ContextManager == nil {
		if drp, ok := engine.AsDiscoveredResourceProvider(o.deps.Reader); ok {
			cachedRes = cloneDiscoveredResources(drp.DiscoveredResources())
		}
	}
	out.Resources = cachedRes
	return out
}

func cloneDiscoveredResources(in []engine.DiscoveredResource) []engine.DiscoveredResource {
	if len(in) == 0 {
		return nil
	}
	limit := min(len(in), engine.MaxDiscoveredPaletteResources)
	out := make([]engine.DiscoveredResource, limit)
	for i := range limit {
		cp := in[i]
		if len(cp.ShortNames) > 0 {
			cp.ShortNames = append([]string(nil), cp.ShortNames...)
		}
		out[i] = cp
	}
	return out
}

// SetActiveResource updates the tracked active Kubernetes resource target.
func (o *Orchestrator) SetActiveResource(ref *engine.ResourceRef) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if ref == nil {
		o.workspace.ActiveResource = nil
		return
	}
	cp := *ref
	o.workspace.ActiveResource = &cp
}

// SetNamespace normalizes ns ("all"/"-" -> "") and clears ActiveResource when it changes.
func (o *Orchestrator) SetNamespace(ns string) {
	norm := normalizeNamespace(ns)
	o.applyNamespace(norm)
	_ = o.deps.StateStore.SetContextNamespace(o.liveContext(), norm)
}

func (o *Orchestrator) applyNamespace(norm string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if norm != o.workspace.Namespace {
		o.workspace.ActiveResource = nil
	}
	o.workspace.Namespace = norm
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

func (o *Orchestrator) liveContext() string {
	if o.deps.ContextManager != nil {
		return o.deps.ContextManager.CurrentContext()
	}
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.workspace.ClusterContext
}

func (o *Orchestrator) liveContextEpoch() uint64 {
	if ep, ok := o.deps.ContextManager.(engine.ContextEpochProvider); ok && ep != nil {
		return ep.ContextEpoch()
	}
	return 0
}

func (o *Orchestrator) deepAgent() engine.DeepAgent {
	if o.deps.ModelManager != nil {
		return o.deps.ModelManager.DeepAgent()
	}
	return o.deps.DeepAgent
}

func (o *Orchestrator) decisionRouter() engine.DecisionRouter {
	if o.deps.ModelManager != nil {
		return o.deps.ModelManager.DecisionRouter()
	}
	return o.deps.DecisionRouter
}

func (o *Orchestrator) skillCatalog() engine.SkillCatalogProvider {
	if o.deps.SkillCatalog != nil {
		return o.deps.SkillCatalog
	}
	if sc, ok := o.deps.ModelManager.(engine.SkillCatalogProvider); ok && sc != nil {
		return sc
	}
	if sc, ok := o.deepAgent().(engine.SkillCatalogProvider); ok && sc != nil {
		return sc
	}
	return nil
}

func (o *Orchestrator) sessionCatalog() engine.SessionCatalogProvider {
	if o.deps.SessionCatalog != nil {
		return o.deps.SessionCatalog
	}
	if sc, ok := o.deps.ModelManager.(engine.SessionCatalogProvider); ok && sc != nil {
		return sc
	}
	if sc, ok := o.deepAgent().(engine.SessionCatalogProvider); ok && sc != nil {
		return sc
	}
	return nil
}

// ListSessions returns persisted Kopilot sessions sorted by recency via the configured SessionCatalogProvider.
func (o *Orchestrator) ListSessions(ctx context.Context, activeSessionID string) ([]engine.SessionInfo, error) {
	sc := o.sessionCatalog()
	if sc == nil {
		return nil, nil
	}
	return sc.ListSessions(ctx, activeSessionID)
}

// LoadSessionHistory returns scrubbed trailing conversation turns for sessionID via the configured SessionCatalogProvider.
func (o *Orchestrator) LoadSessionHistory(ctx context.Context, sessionID string, maxMessages int) ([]engine.SessionMessage, error) {
	if err := engine.ValidateSessionID(sessionID); err != nil {
		return nil, err
	}
	sc := o.sessionCatalog()
	if sc == nil {
		return nil, nil
	}
	return sc.LoadSessionHistory(ctx, sessionID, maxMessages)
}

// InvalidatePending invalidates any pending HITL confirmation on the active confirmation agent.
func (o *Orchestrator) InvalidatePending(reason string) {
	o.invalidatePending(reason)
}

func (o *Orchestrator) isModelSwapBusy() bool {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.inFlightTurnID != 0 || o.confirmInFlight > 0
}

func (o *Orchestrator) resetAgentOutbound() {
	if r, ok := o.deepAgent().(payloadResetter); ok && r != nil {
		r.ResetOutboundPayload()
	}
}

func (o *Orchestrator) invalidatePending(reason string) {
	if strings.TrimSpace(reason) == "" {
		reason = "superseded-by-new-prompt"
	}
	o.invalidateTier0Pending(reason)
	if ca, ok := o.deepAgent().(engine.ConfirmationAgent); ok && ca != nil {
		ca.InvalidatePending(reason)
	}
}

func (o *Orchestrator) invalidatePendingIfStale(liveCtx string, liveEpoch uint64) {
	o.invalidateTier0PendingIfStale(liveCtx, liveEpoch, "context-switched")
	if ca, ok := o.deepAgent().(engine.ConfirmationAgent); ok && ca != nil {
		ca.InvalidatePendingIfStale(liveCtx, liveEpoch, "context-switched")
	}
}

func (o *Orchestrator) beginAITurn(sessionID string) (uint64, string) {
	o.invalidatePending("superseded-by-new-prompt")
	startedCtx := o.liveContext()
	o.mu.Lock()
	o.workspace.LastPayload = ""
	o.nextTurnID++
	turnID := o.nextTurnID
	o.inFlightTurnID = turnID
	o.inFlightCtx = startedCtx
	if sessionID != "" {
		o.workspace.SessionID = sessionID
	}
	o.mu.Unlock()
	o.resetAgentOutbound()
	return turnID, startedCtx
}

func (o *Orchestrator) endAITurn(turnID uint64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.inFlightTurnID == turnID {
		o.inFlightTurnID = 0
		o.inFlightCtx = ""
	}
}

func (o *Orchestrator) persistTurnPayload(turnID uint64, startedCtx, payload string) {
	if payload == "" {
		return
	}
	liveCtx := o.liveContext()
	if liveCtx != startedCtx {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.inFlightTurnID == turnID && o.workspace.ClusterContext == startedCtx {
		o.workspace.LastPayload = payload
	}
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

// syncContext re-reads the live context and monotonic epoch from ContextManager and re-binds
// workspace policy. A context or epoch change clears namespace, active resource, view stack,
// active view, payload, and session, and selectively invalidates stale pending confirmations.
func (o *Orchestrator) syncContext() bool {
	if o.deps.ContextManager == nil {
		return false
	}
	name := o.deps.ContextManager.CurrentContext()
	epoch := o.liveContextEpoch()
	mode := o.policyFor(name)
	savedNS := ""
	if saved := o.deps.StateStore.Context(name).Namespace; saved != "" {
		savedNS = normalizeNamespace(saved)
	}
	o.mu.Lock()
	changed := name != o.workspace.ClusterContext || epoch != o.contextEpoch
	if changed {
		o.workspace.ClusterContext = name
		o.contextEpoch = epoch
		o.workspace.Namespace = savedNS
		o.workspace.ActiveResource = nil
		o.workspace.ViewStack = nil
		o.workspace.ActiveView = ""
		o.workspace.LastPayload = ""
		o.workspace.SessionID = ""
		o.workspace.ServerVersion = ""
		o.serverVerCtx = ""
		o.serverVerEpoch = 0
		o.cachedResources = nil
		o.clearTableStateLocked()
		o.inFlightTurnID = 0
		o.inFlightCtx = ""
	}
	o.workspace.PolicyMode = mode
	o.mu.Unlock()
	if changed {
		o.resetAgentOutbound()
		o.invalidatePendingIfStale(name, epoch)
		_ = o.deps.StateStore.SetLastContext(name)
	}
	return changed
}

// Dispatch processes every shortcut, chip click, CLI command, undo, confirm, or natural-language query.
func (o *Orchestrator) Dispatch(ctx context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
	if err := act.Validate(); err != nil {
		return nil, err
	}
	if sid := strings.TrimSpace(act.SessionID); sid != "" {
		if err := engine.ValidateSessionID(sid); err != nil {
			return nil, fmt.Errorf("invalid session ID %q: %w", sid, err)
		}
	}
	ns := normalizeNamespace(act.Namespace)
	if ns == "" {
		ns = o.Workspace().Namespace
	}
	switch act.Kind {
	case engine.ActionConfirm:
		return o.handleConfirm(ctx, act, onDelta)
	case engine.ActionUndo:
		return o.handleUndo(ctx, act)
	case engine.ActionChipClick:
		if act.Deep {
			return o.handleNaturalLanguage(ctx, act, ns, onDelta)
		}
		return o.handleLocalOrCLI(ctx, act, ns, onDelta)
	case engine.ActionShortcut, engine.ActionCLI:
		return o.handleLocalOrCLI(ctx, act, ns, onDelta)
	case engine.ActionNaturalLanguage:
		return o.handleNaturalLanguage(ctx, act, ns, onDelta)
	default:
		return nil, fmt.Errorf("unsupported action kind %q", act.Kind)
	}
}

func (o *Orchestrator) handleConfirm(ctx context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
	o.syncContext()
	if o.hasMatchingTier0Confirm(act.Confirm.ConfirmationID) {
		return o.confirmTier0Pending(ctx, act)
	}
	da := o.deepAgent()
	confAgent, ok := da.(engine.ConfirmationAgent)
	if !ok || confAgent == nil {
		return nil, errors.New("HITL confirmation unavailable: active AI agent does not support confirmations")
	}
	liveCtx := o.liveContext()
	if act.Confirm.Approved {
		if o.deps.PolicyGate == nil {
			return nil, &policy.DeniedError{
				Context: liveCtx,
				Mode:    engine.PolicyObserve,
				Action:  "confirm-action",
				Reason:  "no policy gate configured; mutations fail closed",
			}
		}
		if err := o.deps.PolicyGate.CheckMutation(liveCtx, "confirm-action"); err != nil {
			return nil, err
		}
	}

	sessID := strings.TrimSpace(act.SessionID)
	if sessID == "" {
		sessID = strings.TrimSpace(o.Workspace().SessionID)
	}

	o.mu.Lock()
	o.confirmInFlight++
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		o.confirmInFlight--
		o.mu.Unlock()
	}()

	res, err := confAgent.ConfirmPending(ctx, sessID, *act.Confirm, onDelta)
	o.syncContext()
	if err != nil {
		if errors.Is(err, context.Canceled) || res == nil || res.ConfirmOutcome == "" {
			return nil, err
		}
	}
	if res == nil {
		return nil, errors.New("confirmation agent returned empty result")
	}

	var view *engine.ViewSpec
	if res.CapturedView != nil {
		cp := *res.CapturedView
		view = &cp
	} else {
		confirmKind := engine.ConfirmKindPatch
		if res.PendingConfirmation != nil {
			confirmKind = engine.NormalizeConfirmationKind(res.PendingConfirmation.Kind)
		}
		title := confirmOutcomeFallbackTitle(confirmKind, res.ConfirmOutcome)
		view = &engine.ViewSpec{
			Kind:        engine.ViewDiffConfirmation,
			SubMode:     engine.ViewSubModeDiffConfirm,
			ConfirmKind: confirmKind,
			Title:       title,
		}
	}
	view.Kind = engine.ViewDiffConfirmation
	view.SubMode = engine.ViewSubModeDiffConfirm
	if view.Target == nil {
		switch {
		case res.PendingConfirmation != nil && res.PendingConfirmation.Target.Name != "":
			cp := res.PendingConfirmation.Target
			view.Target = &cp
		case res.Rollout != nil && res.Rollout.Target.Name != "":
			cp := res.Rollout.Target
			view.Target = &cp
		case view.DiffPreview != nil && view.DiffPreview.Target.Name != "":
			cp := view.DiffPreview.Target
			view.Target = &cp
		}
	}
	if view.Scope == "" && view.Target != nil {
		view.Scope = strings.TrimSpace(view.Target.Namespace)
	}
	view.Tier = engine.TierSystem2Deep
	view.RouterMode = formatRouterMode(res.Provider, res.Model)
	view.AutoSwitchCanvas = true
	view.SessionID = sessID
	if res.Narrative != "" {
		view.Narrative = res.Narrative
	}
	view.PendingConfirmation = res.PendingConfirmation
	if res.Rollout != nil {
		view.Rollout = res.Rollout
	}
	if res.AuditID != "" {
		view.AuditID = res.AuditID
	}
	if res.ConfirmOutcome != "" {
		view.ConfirmOutcome = res.ConfirmOutcome
	}
	view.Chips = mergeChips(res.SuggestedChips, view.Chips)
	view.Warnings = mergeScrubbedWarnings(o.deps.Scrubber, view.Warnings, res.Warnings)
	o.syncWorkspaceView(view)
	return view, nil
}

func (o *Orchestrator) handleUndo(ctx context.Context, act engine.Action) (*engine.ViewSpec, error) {
	args, err := parseUndoArgs(act.Input, false)
	if err != nil {
		return nil, err
	}
	if args.list {
		return o.handleAuditListWithOptions(args.audit)
	}
	return o.executeUndo(ctx, args.auditID, args.dryRun)
}

func (o *Orchestrator) executeUndo(ctx context.Context, auditID string, dryOnly bool) (*engine.ViewSpec, error) {
	if o.deps.PolicyGate == nil {
		return nil, errors.New("policy gate not configured")
	}
	ctxName, reader, err := o.active()
	if err != nil {
		return nil, err
	}
	preview, rec, err := o.deps.PolicyGate.UndoForContext(ctx, reader, ctxName, auditID, dryOnly)
	if err != nil {
		return nil, err
	}
	title := fmt.Sprintf("Undo Rollback Preview: %s", auditID)
	outcome := "rollback-preview"
	recID := auditID
	if rec != nil && rec.ID != "" {
		recID = rec.ID
	}
	if !dryOnly {
		title = fmt.Sprintf("Undo Rollback Applied: %s (audit=%s)", auditID, recID)
		outcome = "rollback-applied"
	}
	undoTarget := preview.Target
	view := &engine.ViewSpec{
		Kind:           engine.ViewDiffConfirmation,
		SubMode:        engine.ViewSubModeDiffConfirm,
		Target:         &undoTarget,
		Scope:          strings.TrimSpace(preview.Target.Namespace),
		Title:          title,
		Subtitle:       fmt.Sprintf("Context %s | Target %s | DryRunPassed=%v", ctxName, preview.Target.FQN(), preview.DryRunPassed),
		Tier:           engine.TierLocalFast,
		RouterMode:     tier0Mode,
		DiffPreview:    preview,
		AuditID:        recID,
		ConfirmOutcome: outcome,
	}
	o.updateWorkspace(view, &preview.Target)
	return view, nil
}

func (o *Orchestrator) handleLocalOrCLI(ctx context.Context, act engine.Action, ns string, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
	switch firstNormalizedToken(act.Input) {
	case "cols":
		return o.handleColsCommand(ctx, act.Input)
	case "sort":
		return o.handleSortCommand(act.Input)
	case "wide":
		return o.handleWideCommand(ctx, act.Input)
	case "audit":
		auditOpts, err := parseAuditArgs(act.Input)
		if err != nil {
			return nil, err
		}
		return o.handleAuditListWithOptions(auditOpts)
	case "undo":
		args, err := parseUndoArgs(act.Input, true)
		if err != nil {
			return nil, err
		}
		if args.list {
			return o.handleAuditListWithOptions(args.audit)
		}
		return o.executeUndo(ctx, args.auditID, args.dryRun)
	case "models":
		return o.handleModelsList(act.Input)
	case "model":
		return o.handleModelCommand(ctx, act.Input)
	case "policy", "mode":
		return o.handlePolicyCommand(act.Input)
	case "skills":
		return o.handleSkillsCommand(act.Input)
	case "sessions", "session":
		return o.handleSessionsCommand(ctx, act)
	}

	cmd := parseCommand(act.Input, ns)
	if cmd.parseErr != nil {
		return nil, cmd.parseErr
	}
	if cmd.hasNamespace {
		ns = cmd.namespace
	}
	if cmd.verb == "ctx" || cmd.verb == "context" || cmd.verb == "contexts" {
		return o.handleCtx(cmd)
	}

	o.syncContext()
	ctxName, reader, err := o.active()
	if err != nil {
		return nil, err
	}

	view, execErr := o.dispatchActiveClusterCommand(ctx, act, cmd, ns, ctxName, reader, onDelta)
	if execErr != nil {
		return nil, execErr
	}
	o.recordStartupView(ctxName, cmd, view)
	o.refreshServerVersionIfNeeded(ctx, ctxName, reader)
	return view, nil
}

func (o *Orchestrator) dispatchActiveClusterCommand(ctx context.Context, act engine.Action, cmd parsedCommand, ns, ctxName string, reader engine.ClusterReader, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
	switch cmd.verb {
	case "ns", "namespace", "namespaces":
		return o.handleNS(ctx, cmd, reader)

	case "describe", "yaml":
		return o.handleDescribeOrYAML(ctx, act, cmd, ns, reader)

	case "logs":
		return o.handleLogs(ctx, act, cmd, ns, reader)

	case "health":
		rep, err := health.NewRunner(reader, ctxName).Run(ctx, ns)
		if err != nil {
			return nil, err
		}
		o.scrubHealthReport(rep)
		view := engine.FormatHealthView(rep, "Cluster Health Report", engine.TierLocalFast, tier0Mode, nil)
		o.cacheFixedSortableView(ctxName, "health", view)
		o.syncWorkspaceView(view)
		return view, nil

	case "upgrade-check":
		rep, err := health.NewRunner(reader, ctxName).RunUpgradeReadinessWithTarget(ctx, ns, cmd.targetVersion)
		if err != nil {
			return nil, err
		}
		o.scrubHealthReport(rep)
		view := engine.FormatHealthView(rep, "Kubernetes Upgrade Readiness", engine.TierLocalFast, tier0Mode, nil)
		view.SubMode = engine.ViewSubModeUpgradeCheck
		if cmd.targetVersion != "" && !strings.HasPrefix(view.Subtitle, "Target ") {
			view.Subtitle = fmt.Sprintf("Target %s | %s", cmd.targetVersion, view.Subtitle)
		}
		o.cacheFixedSortableView(ctxName, "upgrade-check", view)
		o.syncWorkspaceView(view)
		return view, nil

	case "perf":
		targetRef, rawTarget, err := o.resolveTarget(ctx, reader, act, cmd, ns, "deployments", false)
		if err != nil {
			return nil, err
		}
		bareDefault := rawTarget != "" && !strings.Contains(rawTarget, "/")
		targetRef = resolveNamespacedRefIfEmpty(ctx, reader, targetRef, bareDefault)
		rep, err := signals.NewCollector(reader, o.deps.Scrubber).AnalyzeWorkload(ctx, targetRef.Namespace, targetRef.Name)
		if err != nil {
			return nil, err
		}
		if rep != nil {
			rep.Target = targetRef
		}
		view := engine.FormatPerfView(rep, engine.TierLocalFast, tier0Mode, nil)
		o.updateWorkspace(view, &targetRef)
		return view, nil

	case "topo", "graph":
		targetRef, rawTarget, err := o.resolveTarget(ctx, reader, act, cmd, ns, "deployments", false)
		if err != nil {
			return nil, err
		}
		bareDefault := rawTarget != "" && !strings.Contains(rawTarget, "/")
		targetRef = resolveNamespacedRefIfEmpty(ctx, reader, targetRef, bareDefault)
		g, err := graph.NewBuilder(reader).Build(ctx, targetRef.Namespace)
		if err != nil {
			return nil, err
		}
		var bv *engine.BlastRadiusView
		if cmd.bottomUp {
			bv = g.BottomUp(targetRef)
		} else {
			bv = g.TopDown(targetRef)
		}
		view := engine.FormatGraphView(bv, engine.TierLocalFast, tier0Mode, nil)
		o.updateWorkspace(view, &targetRef)
		return view, nil

	case "diagnose":
		return o.handleDiagnose(ctx, act, cmd, ns, ctxName, reader, onDelta)

	case "dash", "dashboard":
		return o.handleDash(ctx, act, cmd, ns, ctxName, reader)

	case "flows", "hubble":
		return o.handleFlows(ctx, cmd, ns, ctxName, reader)

	case "accel", "accelerators":
		return o.handleAccelList(ctx, cmd, ns, ctxName, reader, "")

	case "gpu", "gpus":
		return o.handleAccelList(ctx, cmd, ns, ctxName, reader, "gpu")

	case "tpu", "tpus":
		return o.handleAccelList(ctx, cmd, ns, ctxName, reader, "tpu")

	case "helm":
		return o.handleHelm(ctx, cmd, ns, ctxName, reader)

	case "containers":
		return o.handleContainers(ctx, act, cmd, ns, reader)

	case "drill":
		return o.handleDrillCommand(ctx, act, cmd, ns, ctxName, reader)

	case "scale":
		return o.handleScale(ctx, act, cmd, ns, ctxName, reader)

	case "restart", "rollout":
		return o.handleRestart(ctx, act, cmd, ns, ctxName, reader)

	case "delete":
		return o.handleDelete(ctx, act, cmd, ns, ctxName, reader)

	case "cordon":
		return o.handleCordonUncordon(ctx, act, cmd, ctxName, reader, true)

	case "uncordon":
		return o.handleCordonUncordon(ctx, act, cmd, ctxName, reader, false)

	case "drain":
		return o.handleDrain(ctx, act, cmd, ctxName, reader)

	case "trigger":
		return o.handleTrigger(ctx, act, cmd, ns, ctxName, reader)

	case "pf", "port-forward", "portforward", "portforwards":
		return o.handlePortForward(ctx, act, cmd, ns, ctxName, reader)

	case "exec", "attach":
		return o.handleRemoteExecCommand(ctx, act, cmd, ns, ctxName, reader)

	case "debug":
		return o.handleRemoteDebugCommand(ctx, act, cmd, ns, ctxName, reader)

	default:
		// Tier-0 k9s resource alias fast-path (":po -n prod", ":no", ":deploy", ":svc", and AI CRD verbs) with 0 AI calls.
		gvr, err := reader.ResolveGVR(ctx, cmd.verb)
		if err != nil {
			if candidates, isAI := aiCRDVerbCandidates(cmd.verb); isAI {
				if pref, ok, pErr := reader.PreferredGVR(ctx, candidates...); pErr == nil && ok && pref.Valid() {
					gvr = pref
					err = nil
				}
			}
		}
		if err != nil {
			return nil, err
		}
		listNS := ns
		if engine.IsClusterScopedGVR(gvr) {
			listNS = ""
		}
		return o.renderResourceList(ctx, tier0Title(cmd.verb, gvr, listNS, ctxName), gvr, listNS, ctxName, reader, cmd)
	}
}

func (o *Orchestrator) refreshServerVersionIfNeeded(ctx context.Context, ctxName string, reader engine.ClusterReader) {
	if reader == nil {
		return
	}
	epoch := o.liveContextEpoch()
	if o.liveContext() != ctxName {
		return
	}
	o.mu.RLock()
	cached := o.capsKnown &&
		o.capsCtx == ctxName &&
		o.capsEpoch == epoch &&
		o.workspace.ClusterContext == ctxName &&
		o.contextEpoch == epoch
	o.mu.RUnlock()
	if cached {
		return
	}
	caps, err := reader.Capabilities(ctx)
	if err != nil || caps == nil {
		return
	}
	if o.liveContext() != ctxName || o.liveContextEpoch() != epoch {
		return
	}
	ver := strings.TrimSpace(caps.ServerVersion)
	var discovered []engine.DiscoveredResource
	if drp, ok := engine.AsDiscoveredResourceProvider(reader); ok {
		discovered = cloneDiscoveredResources(drp.DiscoveredResources())
	}
	o.mu.Lock()
	if o.workspace.ClusterContext == ctxName && o.contextEpoch == epoch {
		o.capsKnown = true
		o.capsCtx = ctxName
		o.capsEpoch = epoch
		o.metricsServerKnown = true
		o.metricsServerAvailable = caps.MetricsServer
		o.cachedResources = discovered
		if ver != "" {
			o.workspace.ServerVersion = ver
			o.serverVerCtx = ctxName
			o.serverVerEpoch = epoch
		}
	}
	o.mu.Unlock()
}

func (o *Orchestrator) handleModelsList(input string) (*engine.ViewSpec, error) {
	fields := strings.Fields(strings.TrimSpace(input))
	if len(fields) > 1 {
		f := fields[1]
		if strings.HasPrefix(f, "-") {
			return nil, fmt.Errorf("unknown models flag %q", f)
		}
		return nil, fmt.Errorf("models accepts no arguments (unexpected %q)", f)
	}
	if o.deps.ModelManager == nil {
		return nil, errors.New("live model management unavailable: no ModelManager configured")
	}
	models := o.deps.ModelManager.ListModels()
	kp, km, _ := o.deps.ModelManager.ActiveKopilot()
	_, rm, _ := o.deps.ModelManager.ActiveRouter()
	subtitle := fmt.Sprintf("Kopilot: %s (%s) | Router: %s | %s", nonEmptyModelLabel(kp, km), km, rm, o.modelPersistenceLabel())
	view := engine.FormatModelsView("AI Models", subtitle, models, engine.TierLocalFast, tier0Mode)
	o.syncWorkspaceView(view)
	return view, nil
}

func nonEmptyModelLabel(profile, model string) string {
	if strings.TrimSpace(profile) != "" {
		return profile
	}
	if strings.TrimSpace(model) != "" {
		return model
	}
	return "unconfigured"
}

func (o *Orchestrator) handleModelCommand(ctx context.Context, input string) (*engine.ViewSpec, error) {
	fields := strings.Fields(strings.TrimSpace(input))
	for _, f := range fields[1:] {
		if strings.HasPrefix(f, "-") {
			return nil, fmt.Errorf("unknown model flag %q", f)
		}
	}
	if len(fields) == 1 {
		return o.handleModelsList(input)
	}
	if o.deps.ModelManager == nil {
		return nil, errors.New("live model management unavailable: no ModelManager configured")
	}
	if len(fields) > 3 {
		return nil, fmt.Errorf("usage: :model [kopilot <profile> | router <profile|off> | <profile>]")
	}

	if len(fields) == 2 {
		arg := fields[1]
		switch strings.ToLower(arg) {
		case "off":
			return nil, errors.New("bare ':model off' is unsupported (use ':model router off' to disable System 1 routing)")
		case "kopilot":
			return nil, errors.New("usage: :model kopilot <profile>")
		case "router":
			return nil, errors.New("usage: :model router <profile|off>")
		}
		if o.isModelSwapBusy() {
			return nil, errors.New("cannot switch Kopilot model while an AI turn or confirmation is in progress")
		}
		return o.switchKopilotAndView(ctx, arg)
	}

	role := strings.ToLower(fields[1])
	target := fields[2]
	switch role {
	case engine.ModelRoleKopilot:
		if strings.EqualFold(target, "off") {
			return nil, errors.New("':model kopilot off' is unsupported (select a configured kopilot profile)")
		}
		if o.isModelSwapBusy() {
			return nil, errors.New("cannot switch Kopilot model while an AI turn or confirmation is in progress")
		}
		return o.switchKopilotAndView(ctx, target)
	case engine.ModelRoleRouter:
		if o.isModelSwapBusy() {
			return nil, errors.New("cannot switch router model while an AI turn or confirmation is in progress")
		}
		return o.switchRouterAndView(target)
	default:
		return nil, fmt.Errorf("unknown model role %q (expected kopilot or router)", fields[1])
	}
}

func (o *Orchestrator) switchKopilotAndView(ctx context.Context, profile string) (*engine.ViewSpec, error) {
	prevProf, prevModel, prevStatus := o.deps.ModelManager.ActiveKopilot()
	if err := o.deps.ModelManager.SwitchKopilot(ctx, profile); err != nil {
		return nil, err
	}
	afterProf, afterModel, afterStatus := o.deps.ModelManager.ActiveKopilot()
	_ = o.deps.StateStore.SetKopilotProfile(afterProf)
	changed := prevProf != afterProf || prevModel != afterModel || prevStatus != afterStatus
	o.mu.Lock()
	o.workspace.ActiveKopilotProfile = afterProf
	o.workspace.ActiveKopilotModel = afterModel
	if changed {
		o.workspace.LastPayload = ""
		o.workspace.SessionID = ""
	}
	o.mu.Unlock()
	if changed {
		o.resetAgentOutbound()
	}

	_, rm, _ := o.deps.ModelManager.ActiveRouter()
	subtitle := fmt.Sprintf("Kopilot: %s (%s) | Router: %s | %s", nonEmptyModelLabel(afterProf, afterModel), afterModel, rm, o.modelPersistenceLabel())
	view := engine.FormatModelsView("AI Models", subtitle, o.deps.ModelManager.ListModels(), engine.TierLocalFast, tier0Mode)
	o.syncWorkspaceView(view)
	return view, nil
}

func (o *Orchestrator) switchRouterAndView(target string) (*engine.ViewSpec, error) {
	if err := o.deps.ModelManager.SwitchRouter(target); err != nil {
		return nil, err
	}
	rp, rm, _ := o.deps.ModelManager.ActiveRouter()
	if strings.TrimSpace(rp) == "" {
		rp = "off"
	}
	_ = o.deps.StateStore.SetRouterProfile(rp)
	kp, km, _ := o.deps.ModelManager.ActiveKopilot()
	o.mu.Lock()
	o.workspace.ActiveRouterModel = rm
	o.mu.Unlock()

	subtitle := fmt.Sprintf("Kopilot: %s (%s) | Router: %s | %s", nonEmptyModelLabel(kp, km), km, rm, o.modelPersistenceLabel())
	view := engine.FormatModelsView("AI Models", subtitle, o.deps.ModelManager.ListModels(), engine.TierLocalFast, tier0Mode)
	o.syncWorkspaceView(view)
	return view, nil
}

func (o *Orchestrator) handlePolicyCommand(input string) (*engine.ViewSpec, error) {
	fields := strings.Fields(strings.TrimSpace(input))
	for _, f := range fields[1:] {
		if strings.HasPrefix(f, "-") {
			return nil, fmt.Errorf("unknown policy flag %q", f)
		}
	}
	if len(fields) > 2 {
		return nil, fmt.Errorf("usage: :policy [observe|propose|auto-safe]")
	}
	if o.deps.PolicyGate == nil {
		return nil, errors.New("policy management unavailable: no PolicyGate configured")
	}
	activeCtx := strings.TrimSpace(o.liveContext())
	if len(fields) == 1 {
		eff := o.deps.PolicyGate.EffectiveMode(activeCtx)
		view := engine.FormatPolicyView("Policy Modes", "", activeCtx, eff, o.deps.PolicyGate.ReadOnly(), engine.TierLocalFast, tier0Mode)
		o.syncWorkspaceView(view)
		return view, nil
	}

	targetMode := engine.PolicyMode(strings.ToLower(fields[1]))
	if !targetMode.Valid() {
		return nil, fmt.Errorf("unknown policy mode %q (expected observe, propose, or auto-safe)", fields[1])
	}
	prevEff := o.deps.PolicyGate.EffectiveMode(activeCtx)
	if err := o.deps.PolicyGate.SetContextMode(activeCtx, targetMode); err != nil {
		return nil, err
	}
	newEff := o.deps.PolicyGate.EffectiveMode(activeCtx)
	o.mu.Lock()
	o.workspace.PolicyMode = newEff
	o.mu.Unlock()
	if prevEff != newEff {
		o.invalidatePending("policy-changed")
	}
	view := engine.FormatPolicyView("Policy Modes", "", activeCtx, newEff, o.deps.PolicyGate.ReadOnly(), engine.TierLocalFast, tier0Mode)
	if o.deps.StateStore != nil {
		if targetMode == engine.PolicyAutoSafe {
			restore := "the kais.yaml policy"
			if saved := o.deps.StateStore.Context(activeCtx).Policy; saved != "" {
				restore = string(saved)
			}
			view.Warnings = append(view.Warnings, fmt.Sprintf("auto-safe is session-only; restart restores %s", restore))
		} else if err := o.deps.StateStore.SetContextPolicy(activeCtx, targetMode); err != nil {
			view.Warnings = append(view.Warnings, o.deps.Scrubber.ScrubText(fmt.Sprintf("policy mode applied for this session but not saved: %v", err)))
		}
	}
	o.syncWorkspaceView(view)
	return view, nil
}

func (o *Orchestrator) handleSkillsCommand(input string) (*engine.ViewSpec, error) {
	fields := strings.Fields(strings.TrimSpace(input))
	if len(fields) > 1 {
		f := fields[1]
		if strings.HasPrefix(f, "-") {
			return nil, fmt.Errorf("unknown skills flag %q", f)
		}
		return nil, fmt.Errorf("skills accepts no arguments (unexpected %q)", f)
	}
	var skills []engine.SkillInfo
	if sc := o.skillCatalog(); sc != nil {
		skills = sc.ListSkills()
	}
	view := engine.FormatSkillsView(skills, tier0Mode)
	o.syncWorkspaceView(view)
	return view, nil
}

func (o *Orchestrator) handleSessionsCommand(ctx context.Context, act engine.Action) (*engine.ViewSpec, error) {
	fields := strings.Fields(strings.TrimSpace(act.Input))
	if len(fields) > 1 {
		f := fields[1]
		if strings.HasPrefix(f, "-") {
			return nil, fmt.Errorf("unknown sessions flag %q", f)
		}
		return nil, fmt.Errorf("sessions accepts no arguments (unexpected %q; use :session <id> in TUI or --session <id> in CLI)", f)
	}
	activeID := strings.TrimSpace(act.SessionID)
	if activeID == "" {
		activeID = strings.TrimSpace(o.Workspace().SessionID)
	}
	sessions, err := o.ListSessions(ctx, activeID)
	if err != nil {
		return nil, err
	}
	view := engine.FormatSessionsView(sessions, activeID, tier0Mode)
	o.syncWorkspaceView(view)
	return view, nil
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
	o.syncWorkspaceView(view)
	return view, nil
}

func (o *Orchestrator) handleDiagnose(ctx context.Context, act engine.Action, cmd parsedCommand, ns, ctxName string, reader engine.ClusterReader, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
	da := o.deepAgent()
	if act.Deep && da == nil {
		return nil, &AINotConfiguredError{Query: o.deps.Scrubber.ScrubText(act.Input)}
	}
	targetRef, rawTarget, err := o.resolveTarget(ctx, reader, act, cmd, ns, "deployments", false)
	if err != nil {
		return nil, err
	}
	bareDefault := rawTarget != "" && !strings.Contains(rawTarget, "/")
	targetRef = resolveNamespacedRefIfEmpty(ctx, reader, targetRef, bareDefault)

	snap := engine.NewSnapshotCacheReader(reader)
	defer snap.Clear()

	healthRep, g, _ := health.NewRunner(snap, ctxName).RunWithGraph(ctx, targetRef.Namespace)
	o.scrubHealthReport(healthRep)
	perfRep, perfErr := signals.NewCollector(snap, o.deps.Scrubber).AnalyzeWorkload(ctx, targetRef.Namespace, targetRef.Name)
	if perfErr != nil {
		return nil, perfErr
	}
	if perfRep != nil {
		perfRep.Target = targetRef
	}
	var bv *engine.BlastRadiusView
	if g == nil {
		g, _ = graph.NewBuilder(snap).Build(ctx, targetRef.Namespace)
	}
	if g != nil {
		bv = g.TopDown(targetRef)
	}

	view := engine.FormatPerfView(perfRep, engine.TierLocalFast, tier0Mode, nil)
	view.SubMode = engine.ViewSubModeDiagnose
	view.Title = fmt.Sprintf("Diagnosis: %s", targetRef.FQN())
	view.Health = healthRep
	view.Graph = bv

	if !act.Deep {
		o.updateWorkspace(view, &targetRef)
		return view, nil
	}

	turnID, startedCtx := o.beginAITurn(act.SessionID)
	defer o.endAITurn(turnID)

	ws := o.Workspace()
	sessID := strings.TrimSpace(act.SessionID)
	if sessID == "" {
		sessID = strings.TrimSpace(ws.SessionID)
	}

	deepRes, err := da.Analyze(ctx, engine.DeepAnalysisRequest{
		Query:       fmt.Sprintf("Diagnose %s/%s in namespace %s", targetRef.Resource, targetRef.Name, targetRef.Namespace),
		Workspace:   ws,
		Turn0Health: healthRep,
		Turn0Perf:   perfRep,
		Turn0Graph:  bv,
	}, onDelta)
	changed := o.syncContext()
	s2Payload := o.outbound(deepRes, da)
	if !changed {
		o.persistTurnPayload(turnID, startedCtx, s2Payload)
	}
	if err != nil {
		return nil, err
	}
	activeRef := &targetRef
	if changed {
		activeRef = nil
	}
	if deepRes.PendingConfirmation != nil || (deepRes.CapturedView != nil && deepRes.CapturedView.Kind == engine.ViewDiffConfirmation) {
		prevWarnings := view.Warnings
		if deepRes.CapturedView != nil && deepRes.CapturedView.Kind == engine.ViewDiffConfirmation {
			cp := *deepRes.CapturedView
			view = &cp
		} else {
			view.Kind = engine.ViewDiffConfirmation
			if deepRes.CapturedView != nil && deepRes.CapturedView.DiffPreview != nil {
				view.DiffPreview = deepRes.CapturedView.DiffPreview
			}
		}
		view.SubMode = engine.ViewSubModeDiffConfirm
		if view.Target == nil {
			if deepRes.PendingConfirmation != nil && deepRes.PendingConfirmation.Target.Name != "" {
				cp := deepRes.PendingConfirmation.Target
				view.Target = &cp
			} else if view.DiffPreview != nil && view.DiffPreview.Target.Name != "" {
				cp := view.DiffPreview.Target
				view.Target = &cp
			}
		}
		view.Warnings = mergeScrubbedWarnings(o.deps.Scrubber, prevWarnings, view.Warnings, deepRes.Warnings)
	} else {
		view.Warnings = mergeScrubbedWarnings(o.deps.Scrubber, view.Warnings, deepRes.Warnings)
	}
	view.Tier = engine.TierSystem2Deep
	view.RouterMode = formatRouterMode(deepRes.Provider, deepRes.Model)
	view.SessionID = sessID
	if deepRes.Narrative != "" {
		view.Narrative = deepRes.Narrative
	}
	if deepRes.PendingConfirmation != nil {
		view.PendingConfirmation = deepRes.PendingConfirmation
	}
	if deepRes.Rollout != nil {
		view.Rollout = deepRes.Rollout
	}
	if deepRes.AuditID != "" {
		view.AuditID = deepRes.AuditID
	}
	if deepRes.ConfirmOutcome != "" {
		view.ConfirmOutcome = deepRes.ConfirmOutcome
	}
	view.Chips = mergeChips(deepRes.SuggestedChips, view.Chips)
	o.updateWorkspace(view, activeRef)
	return view, nil
}

func (o *Orchestrator) handleNaturalLanguage(ctx context.Context, act engine.Action, ns string, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error) {
	selected := act.Target
	if selected == nil {
		selected = o.Workspace().ActiveResource
	}
	query := o.deps.Scrubber.ScrubText(engine.ExpandSelectedTargetCommand(act.Input, selected))
	da := o.deepAgent()
	if da == nil {
		return nil, &AINotConfiguredError{Query: query}
	}

	turnID, startedCtx := o.beginAITurn(act.SessionID)
	defer o.endAITurn(turnID)

	ws := o.Workspace()
	if ns != "" {
		ws.Namespace = ns
	}
	if act.Kind == engine.ActionChipClick && act.Target != nil && strings.TrimSpace(act.Target.Name) != "" {
		cp := *act.Target
		ws.ActiveResource = &cp
	}
	sessID := strings.TrimSpace(act.SessionID)
	if sessID == "" {
		sessID = strings.TrimSpace(ws.SessionID)
	}

	deepRes, err := da.Analyze(ctx, engine.DeepAnalysisRequest{Query: query, Workspace: ws}, onDelta)
	changed := o.syncContext()
	s2Payload := o.outbound(deepRes, da)
	if !changed {
		o.persistTurnPayload(turnID, startedCtx, s2Payload)
	}
	if err != nil {
		return nil, err
	}

	var view *engine.ViewSpec
	if deepRes.CapturedView != nil {
		cp := *deepRes.CapturedView
		view = &cp
	} else {
		view = &engine.ViewSpec{
			Kind:    engine.ViewDynamicTable,
			SubMode: engine.ViewSubModeAIResponse,
			Title:   "kais AI Response",
		}
	}
	if deepRes.PendingConfirmation != nil {
		view.Kind = engine.ViewDiffConfirmation
		view.SubMode = engine.ViewSubModeDiffConfirm
		confirmKind := engine.NormalizeConfirmationKind(deepRes.PendingConfirmation.Kind)
		view.ConfirmKind = confirmKind
		cp := deepRes.PendingConfirmation.Target
		view.Target = &cp
		view.Scope = strings.TrimSpace(cp.Namespace)
		if view.Title == "kais AI Response" {
			view.Title = confirmPendingFallbackTitle(deepRes.PendingConfirmation)
		}
	} else if view.Kind == engine.ViewDiffConfirmation && view.SubMode == engine.ViewSubModeUnspecified {
		view.SubMode = engine.ViewSubModeDiffConfirm
	}
	autoSwitch := deepRes.AutoSwitchCanvas ||
		deepRes.PendingConfirmation != nil ||
		(deepRes.CapturedView != nil && deepRes.CapturedView.Kind == engine.ViewDiffConfirmation)

	view.Tier = engine.TierSystem2Deep
	view.RouterMode = formatRouterMode(deepRes.Provider, deepRes.Model)
	view.AutoSwitchCanvas = autoSwitch
	view.SessionID = sessID
	if deepRes.Narrative != "" {
		view.Narrative = deepRes.Narrative
	}
	if deepRes.PendingConfirmation != nil {
		view.PendingConfirmation = deepRes.PendingConfirmation
	}
	if deepRes.Rollout != nil {
		view.Rollout = deepRes.Rollout
	}
	if deepRes.AuditID != "" {
		view.AuditID = deepRes.AuditID
	}
	if deepRes.ConfirmOutcome != "" {
		view.ConfirmOutcome = deepRes.ConfirmOutcome
	}
	view.Chips = mergeChips(deepRes.SuggestedChips, view.Chips)
	view.Warnings = mergeScrubbedWarnings(o.deps.Scrubber, view.Warnings, deepRes.Warnings)

	if autoSwitch {
		if !changed {
			o.syncWorkspaceView(view)
		} else {
			o.updateWorkspace(view, nil)
		}
	}
	return view, nil
}

func (o *Orchestrator) outbound(res *engine.DeepAnalysisResult, da engine.DeepAgent) string {
	if res != nil && res.OutboundPayload != "" {
		return res.OutboundPayload
	}
	if da != nil {
		return da.LastOutboundPayload()
	}
	return ""
}

func (o *Orchestrator) scrubHealthReport(rep *engine.HealthReport) {
	scrubHealthReport(rep, o.deps.Scrubber)
}

func scrubFindingText(scrubber *redact.Scrubber, raw string) string {
	if raw == "" {
		return ""
	}
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	out := rePEMCertBlock.ReplaceAllString(raw, "<REDACTED:PEM_CERTIFICATE>")
	out = redact.SanitizeURLsInText(out)
	out = scrubber.ScrubInlineKV(scrubber.ScrubText(out))
	return out
}

func scrubHealthReport(rep *engine.HealthReport, scrubber *redact.Scrubber) {
	if rep == nil {
		return
	}
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	scrubFinding := func(f *engine.Finding) {
		f.Title = scrubFindingText(scrubber, f.Title)
		f.Message = scrubFindingText(scrubber, f.Message)
		f.Evidence = scrubFindingText(scrubber, f.Evidence)
		f.Remediation = scrubFindingText(scrubber, f.Remediation)
	}
	for i := range rep.Findings {
		scrubFinding(&rep.Findings[i])
	}
	for i := range rep.Incidents {
		rep.Incidents[i].Summary = scrubFindingText(scrubber, rep.Incidents[i].Summary)
		for j := range rep.Incidents[i].Findings {
			scrubFinding(&rep.Incidents[i].Findings[j])
		}
	}
	for i := range rep.Analyzers {
		rep.Analyzers[i].Reason = scrubFindingText(scrubber, rep.Analyzers[i].Reason)
	}
}

func mergeScrubbedWarnings(scrubber *redact.Scrubber, groups ...[]string) []string {
	var out []string
	seen := make(map[string]struct{})
	for _, g := range groups {
		for _, raw := range g {
			w := strings.TrimSpace(raw)
			if w == "" {
				continue
			}
			if scrubber != nil {
				w = strings.TrimSpace(scrubber.ScrubInlineKV(scrubber.ScrubText(w)))
			}
			if w == "" {
				continue
			}
			if _, dup := seen[w]; dup {
				continue
			}
			seen[w] = struct{}{}
			out = append(out, w)
		}
	}
	return out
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

func isContextListView(v *engine.ViewSpec) bool {
	if v == nil || v.Kind != engine.ViewDynamicTable {
		return false
	}
	if v.SubMode != engine.ViewSubModeUnspecified {
		return v.SubMode == engine.ViewSubModeContextList
	}
	if v.TableMeta != nil && v.TableMeta.GVR.Valid() {
		return false
	}
	return len(v.Columns) >= 4 &&
		v.Columns[0].Name == "ACTIVE" &&
		v.Columns[1].Name == "CONTEXT" &&
		v.Columns[2].Name == "CLUSTER" &&
		v.Columns[3].Name == "POLICY"
}

func activeRefForView(v *engine.ViewSpec) (*engine.ResourceRef, bool) {
	if v == nil {
		return nil, false
	}
	switch v.Kind {
	case engine.ViewPerformanceCanvas:
		if v.Performance != nil && v.Performance.Target.Name != "" {
			cp := v.Performance.Target
			return &cp, true
		}
	case engine.ViewTopologyGraph:
		if v.Graph != nil && v.Graph.Root.Name != "" {
			cp := v.Graph.Root
			return &cp, true
		}
	case engine.ViewLogAnomaly:
		if v.LogAnomalies != nil && v.LogAnomalies.Target.Name != "" {
			cp := v.LogAnomalies.Target
			return &cp, true
		}
	case engine.ViewDiffConfirmation:
		if v.DiffPreview != nil && v.DiffPreview.Target.Name != "" {
			cp := v.DiffPreview.Target
			return &cp, true
		}
		if v.PendingConfirmation != nil && v.PendingConfirmation.Target.Name != "" {
			cp := v.PendingConfirmation.Target
			return &cp, true
		}
		if v.Rollout != nil && v.Rollout.Target.Name != "" {
			cp := v.Rollout.Target
			return &cp, true
		}
	case engine.ViewDynamicTable:
		if isContextListView(v) || len(v.Rows) == 0 || v.Rows[0].Ref == nil {
			return nil, true
		}
		cp := *v.Rows[0].Ref
		return &cp, true
	}
	return nil, false
}

func (o *Orchestrator) syncWorkspaceView(view *engine.ViewSpec) {
	active, shouldUpdate := activeRefForView(view)
	o.mu.Lock()
	defer o.mu.Unlock()
	if view != nil && view.Kind.Valid() {
		o.workspace.PushView(view.Kind)
	}
	if shouldUpdate {
		o.workspace.ActiveResource = active
	}
}

func (o *Orchestrator) updateWorkspace(view *engine.ViewSpec, active *engine.ResourceRef) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if view != nil && view.Kind.Valid() {
		o.workspace.PushView(view.Kind)
	}
	if active != nil {
		cp := *active
		o.workspace.ActiveResource = &cp
	}
}

func confirmPendingFallbackTitle(pc *engine.PendingConfirmation) string {
	if pc == nil {
		return "Confirm Action"
	}
	switch engine.NormalizeConfirmationKind(pc.Kind) {
	case engine.ConfirmKindLocalCommand:
		name := strings.TrimSpace(pc.Target.Name)
		if name == "" {
			name = "command"
		}
		return fmt.Sprintf("Confirm Local Command: %s", name)
	case engine.ConfirmKindMCPCall:
		label := strings.TrimSpace(pc.MCPServer)
		if t := strings.TrimSpace(pc.MCPTool); t != "" {
			label = label + "/" + t
		}
		if label == "" {
			label = pc.Target.FQN()
		}
		return fmt.Sprintf("Confirm GCP MCP Tool: %s", label)
	default:
		return fmt.Sprintf("Confirm Patch: %s", pc.Target.FQN())
	}
}

func confirmOutcomeFallbackTitle(kind engine.ConfirmationKind, outcome string) string {
	label := "Patch"
	switch engine.NormalizeConfirmationKind(kind) {
	case engine.ConfirmKindLocalCommand:
		label = "Command"
	case engine.ConfirmKindMCPCall:
		label = "MCP Call"
	}
	if strings.TrimSpace(outcome) != "" {
		return fmt.Sprintf("%s %s", label, strings.ToUpper(strings.TrimSpace(outcome)))
	}
	return label + " Confirmation"
}

func (o *Orchestrator) modelPersistenceLabel() string {
	if o.deps.StateStore != nil {
		return "Saved for next launch"
	}
	return "Session-only"
}

// ProbeOllamaModels discovers local Ollama chat models (filtering out embedding-only tags).
func (o *Orchestrator) ProbeOllamaModels(ctx context.Context) ([]string, error) {
	if o.deps.OllamaProbe != nil {
		models, err := o.deps.OllamaProbe(ctx)
		if err != nil {
			return nil, err
		}
		return config.FilterChatOllamaModels(models), nil
	}
	tagsURL, _, ok := config.ResolveOllamaTagsURL()
	if !ok {
		return nil, errors.New("invalid or blocked OLLAMA_HOST")
	}
	return config.ProbeOllamaModelsURL(ctx, tagsURL)
}

// ConnectKopilot validates, probes (3s), atomically persists credentials.yaml (0600) and
// secret-free kais.yaml (0600), and hot-activates the Kopilot runtime with full rollback on failure.
func (o *Orchestrator) ConnectKopilot(ctx context.Context, req engine.ConnectRequest) (engine.ConnectResult, error) {
	o.connectMu.Lock()
	defer o.connectMu.Unlock()

	upserter, ok := o.deps.ModelManager.(engine.KopilotUpserter)
	if !ok || upserter == nil {
		return engine.ConnectResult{}, errors.New("live Kopilot activation unavailable: ModelManager does not support ConnectKopilot")
	}
	if o.isModelSwapBusy() {
		return engine.ConnectResult{}, errors.New("cannot connect Kopilot model while an AI turn or confirmation is in progress")
	}

	profile, updates, err := o.normalizeConnectRequest(req)
	if err != nil {
		return engine.ConnectResult{}, errors.New(o.scrubConnectError(err))
	}

	probeSecrets := o.fallbackSecretsSnapshot()
	maps.Copy(probeSecrets, updates)

	var routerProfile *engine.ModelProfile
	if profile.Provider != engine.ProviderGeminiDecision && req.EnableDecisionRouter {
		rp, rUpdates, rErr := o.normalizeDecisionRouterRequest(req, profile, probeSecrets)
		if rErr != nil {
			return engine.ConnectResult{}, errors.New(o.scrubConnectError(rErr))
		}
		routerProfile = &rp
		maps.Copy(updates, rUpdates)
		maps.Copy(probeSecrets, rUpdates)
	}

	// Register transient API keys before probing so probe errors never expose secrets.
	for _, sec := range updates {
		o.deps.Scrubber.RegisterStaticSecret(sec)
	}

	probeCtx, cancel := context.WithTimeout(ctx, connectProbeTimeout)
	defer cancel()
	if err := upserter.ProbeModelProfile(probeCtx, profile, probeSecrets); err != nil {
		return engine.ConnectResult{}, errors.New(o.scrubConnectError(err))
	}
	if routerProfile != nil {
		if err := upserter.ProbeModelProfile(probeCtx, *routerProfile, probeSecrets); err != nil {
			return engine.ConnectResult{}, errors.New(o.scrubConnectError(err))
		}
	}

	cfgDir := strings.TrimSpace(o.deps.ConfigDir)
	if cfgDir == "" {
		cfgDir = config.DefaultConfigDir()
	}
	if cfgDir == "" {
		return engine.ConnectResult{}, errors.New("cannot resolve kais configuration directory")
	}

	credPath := filepath.Join(cfgDir, config.CredentialsFileName)
	cfgPath := filepath.Join(cfgDir, "kais.yaml")
	credSnap, err := snapshotRegularFile(credPath)
	if err != nil {
		return engine.ConnectResult{}, errors.New(o.scrubConnectError(err))
	}
	cfgSnap, err := snapshotRegularFile(cfgPath)
	if err != nil {
		return engine.ConnectResult{}, errors.New(o.scrubConnectError(err))
	}
	rollbackAll := func() {
		if len(updates) > 0 {
			_ = restoreFileSnapshot(credSnap)
		}
		_ = restoreFileSnapshot(cfgSnap)
	}

	if len(updates) > 0 {
		if err := config.SaveCredentials(cfgDir, updates); err != nil {
			return engine.ConnectResult{}, errors.New(o.scrubConnectError(err))
		}
	}

	if err := config.UpsertProfile(cfgDir, profile, true); err != nil {
		if len(updates) > 0 {
			_ = restoreFileSnapshot(credSnap)
		}
		return engine.ConnectResult{}, errors.New(o.scrubConnectError(err))
	}
	if routerProfile != nil {
		if err := config.UpsertProfile(cfgDir, *routerProfile, true); err != nil {
			rollbackAll()
			return engine.ConnectResult{}, errors.New(o.scrubConnectError(err))
		}
	}

	if profile.Provider == engine.ProviderGeminiDecision {
		if err := upserter.UpsertAndActivateRouter(profile, probeSecrets); err != nil {
			rollbackAll()
			return engine.ConnectResult{}, errors.New(o.scrubConnectError(err))
		}
		o.commitConnectedSecrets(updates)
		afterRouterProf, afterRouterModel := o.syncRouterWorkspace(profile)
		_ = o.deps.StateStore.SetRouterProfile(afterRouterProf)
		routerCopy := profile
		routerCopy.Model = afterRouterModel
		return engine.ConnectResult{
			Profile:          profile,
			RouterProfile:    &routerCopy,
			SavedCredentials: len(updates) > 0,
			SavedConfig:      true,
			Workspace:        o.Workspace(),
		}, nil
	}

	if err := upserter.UpsertAndActivateKopilot(ctx, profile, probeSecrets); err != nil {
		rollbackAll()
		return engine.ConnectResult{}, errors.New(o.scrubConnectError(err))
	}
	if routerProfile != nil {
		if err := upserter.UpsertAndActivateRouter(*routerProfile, probeSecrets); err != nil {
			rollbackAll()
			return engine.ConnectResult{}, errors.New(o.scrubConnectError(err))
		}
	}

	o.commitConnectedSecrets(updates)

	afterProf, afterModel, _ := o.deps.ModelManager.ActiveKopilot()
	if strings.TrimSpace(afterProf) == "" {
		afterProf = profile.Name
	}
	if strings.TrimSpace(afterModel) == "" {
		afterModel = profile.Model
	}
	o.mu.Lock()
	o.workspace.ActiveKopilotProfile = afterProf
	o.workspace.ActiveKopilotModel = afterModel
	o.workspace.LastPayload = ""
	o.workspace.SessionID = ""
	o.mu.Unlock()

	o.resetAgentOutbound()
	_ = o.deps.StateStore.SetKopilotProfile(afterProf)

	if routerProfile != nil {
		afterRouterProf, _ := o.syncRouterWorkspace(*routerProfile)
		_ = o.deps.StateStore.SetRouterProfile(afterRouterProf)
	}

	return engine.ConnectResult{
		Profile:          profile,
		RouterProfile:    routerProfile,
		SavedCredentials: len(updates) > 0,
		SavedConfig:      true,
		Workspace:        o.Workspace(),
	}, nil
}

func (o *Orchestrator) commitConnectedSecrets(updates map[string]string) {
	if len(updates) == 0 {
		return
	}
	o.mu.Lock()
	if o.deps.FallbackSecrets == nil {
		o.deps.FallbackSecrets = make(map[string]string, len(updates))
	}
	maps.Copy(o.deps.FallbackSecrets, updates)
	o.mu.Unlock()
}

func (o *Orchestrator) syncRouterWorkspace(profile engine.ModelProfile) (afterProf, afterModel string) {
	afterProf, afterModel, _ = o.deps.ModelManager.ActiveRouter()
	if strings.TrimSpace(afterProf) == "" {
		afterProf = profile.Name
	}
	if strings.TrimSpace(afterModel) == "" || afterModel == "off" {
		afterModel = profile.Model
	}
	o.mu.Lock()
	o.workspace.ActiveRouterModel = afterModel
	o.mu.Unlock()
	return afterProf, afterModel
}

func (o *Orchestrator) normalizeDecisionRouterRequest(req engine.ConnectRequest, primary engine.ModelProfile, probeSecrets map[string]string) (engine.ModelProfile, map[string]string, error) {
	if o.deps.Airgapped {
		return engine.ModelProfile{}, nil, &config.AirgappedViolationError{
			Profile: engine.ProviderGeminiDecision,
			Reason:  "decision router is blocked in --airgapped mode",
		}
	}
	model := strings.TrimSpace(req.DecisionModel)
	if model == "" {
		model = config.DefaultAutoDecisionModel
	}
	apiKey := strings.TrimSpace(req.DecisionAPIKey)
	apiKeyEnv := strings.TrimSpace(req.DecisionAPIKeyEnv)
	if apiKeyEnv == "" {
		switch {
		case primary.Provider == engine.ProviderGemini && strings.TrimSpace(primary.APIKeyEnv) != "":
			apiKeyEnv = primary.APIKeyEnv
		case apiKey != "":
			apiKeyEnv = "GEMINI_API_KEY" //nolint:gosec // env var name only, no credential value
		case strings.TrimSpace(os.Getenv("GEMINI_API_KEY")) != "" || strings.TrimSpace(probeSecrets["GEMINI_API_KEY"]) != "":
			apiKeyEnv = "GEMINI_API_KEY" //nolint:gosec // env var name only, no credential value
		case strings.TrimSpace(os.Getenv("GOOGLE_API_KEY")) != "" || strings.TrimSpace(probeSecrets["GOOGLE_API_KEY"]) != "":
			apiKeyEnv = "GOOGLE_API_KEY" //nolint:gosec // env var name only, no credential value
		default:
			apiKeyEnv = "GEMINI_API_KEY" //nolint:gosec // env var name only, no credential value
		}
	}
	updates := map[string]string{}
	if apiKey != "" {
		updates[apiKeyEnv] = apiKey
	}
	return engine.ModelProfile{
		Name:      "connect-decision",
		Provider:  engine.ProviderGeminiDecision,
		Model:     model,
		APIKeyEnv: apiKeyEnv,
	}, updates, nil
}

func (o *Orchestrator) normalizeConnectRequest(req engine.ConnectRequest) (engine.ModelProfile, map[string]string, error) {
	provider := strings.TrimSpace(req.Provider)
	apiKey := strings.TrimSpace(req.APIKey)
	if provider == "" && apiKey != "" {
		if detectedProv, _, _, _, ok := config.DetectAPIKeyProvider(apiKey); ok {
			provider = detectedProv
		}
	}
	if !engine.ValidProvider(provider) {
		return engine.ModelProfile{}, nil, fmt.Errorf("unsupported AI provider %q", req.Provider)
	}

	model := strings.TrimSpace(req.Model)
	baseURL := strings.TrimSpace(req.BaseURL)
	apiKeyEnv := strings.TrimSpace(req.APIKeyEnv)
	project := strings.TrimSpace(req.Project)
	location := strings.TrimSpace(req.Location)

	switch provider {
	case engine.ProviderGemini, engine.ProviderGeminiDecision:
		if o.deps.Airgapped {
			return engine.ModelProfile{}, nil, &config.AirgappedViolationError{
				Profile:  provider,
				Endpoint: baseURL,
				Reason:   "cloud AI providers are blocked in --airgapped mode",
			}
		}
		if model == "" {
			if provider == engine.ProviderGeminiDecision {
				model = config.DefaultAutoDecisionModel
			} else {
				model = config.DefaultAutoGeminiModel
			}
		}
		if apiKeyEnv == "" {
			apiKeyEnv = "GEMINI_API_KEY" //nolint:gosec // env var name only, no credential value
		}
	case engine.ProviderAnthropic:
		if o.deps.Airgapped {
			return engine.ModelProfile{}, nil, &config.AirgappedViolationError{
				Profile:  provider,
				Endpoint: baseURL,
				Reason:   "cloud AI providers are blocked in --airgapped mode",
			}
		}
		if model == "" {
			model = config.DefaultAutoAnthropicModel
		}
		if apiKeyEnv == "" {
			apiKeyEnv = "ANTHROPIC_API_KEY" //nolint:gosec // env var name only, no credential value
		}
	case engine.ProviderOpenAICompat:
		if baseURL == "" {
			if apiKey == "" && apiKeyEnv == "" {
				if _, resolvedBase, ok := config.ResolveOllamaTagsURL(); ok && resolvedBase != "" {
					baseURL = resolvedBase
				} else {
					baseURL = config.DefaultOllamaBaseURL
				}
			} else {
				baseURL = config.DefaultOpenAIBaseURL
			}
		}
		u, err := url.Parse(baseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Hostname() == "" {
			return engine.ModelProfile{}, nil, errors.New("invalid OpenAI-compatible baseURL")
		}
		if config.IsCloudMetadataHost(u.Hostname()) {
			return engine.ModelProfile{}, nil, &config.AirgappedViolationError{
				Profile:  provider,
				Endpoint: redact.SanitizeURLsInText(baseURL),
				Reason:   "cloud metadata host is blocked",
			}
		}
		if o.deps.Airgapped && !config.IsAllowedAirgappedHost(u.Hostname()) {
			return engine.ModelProfile{}, nil, &config.AirgappedViolationError{
				Profile:  provider,
				Endpoint: redact.SanitizeURLsInText(baseURL),
				Reason:   "non-local endpoint is blocked in --airgapped mode",
			}
		}
		if model == "" {
			model = config.DefaultAutoOpenAIModel
		}
		if apiKey != "" && apiKeyEnv == "" {
			apiKeyEnv = "OPENAI_API_KEY" //nolint:gosec // env var name only, no credential value
		}
	case engine.ProviderVertex:
		if o.deps.Airgapped {
			return engine.ModelProfile{}, nil, &config.AirgappedViolationError{
				Profile:  provider,
				Endpoint: baseURL,
				Reason:   "vertex AI provider is blocked in --airgapped mode",
			}
		}
		if !config.IsValidGCPProjectID(project) {
			return engine.ModelProfile{}, nil, fmt.Errorf("invalid GCP project ID %q", req.Project)
		}
		if location == "" {
			location = config.DefaultAutoVertexLocation
		}
		if model == "" {
			model = config.DefaultAutoVertexModel
		}
		apiKeyEnv = ""
		apiKey = ""
	}

	profileName := strings.TrimSpace(req.ProfileName)
	if profileName == "" {
		switch provider {
		case engine.ProviderGeminiDecision:
			profileName = "connect-decision"
		case engine.ProviderOpenAICompat:
			if apiKeyEnv == "" && apiKey == "" {
				profileName = "connect-ollama"
			} else {
				profileName = "connect-openai"
			}
		default:
			profileName = "connect-" + provider
		}
	}

	updates := map[string]string{}
	if apiKey != "" && apiKeyEnv != "" {
		updates[apiKeyEnv] = apiKey
	}

	return engine.ModelProfile{
		Name:      profileName,
		Provider:  provider,
		Model:     model,
		BaseURL:   baseURL,
		APIKeyEnv: apiKeyEnv,
		Project:   project,
		Location:  location,
	}, updates, nil
}

func (o *Orchestrator) fallbackSecretsSnapshot() map[string]string {
	o.mu.RLock()
	defer o.mu.RUnlock()
	out := make(map[string]string, len(o.deps.FallbackSecrets))
	maps.Copy(out, o.deps.FallbackSecrets)
	return out
}

func (o *Orchestrator) scrubConnectError(err error) string {
	if err == nil {
		return ""
	}
	clean := redact.SanitizeURLsInText(err.Error())
	if o.deps.Scrubber != nil {
		clean = o.deps.Scrubber.ScrubInlineKV(o.deps.Scrubber.ScrubText(clean))
	}
	return clean
}

type fileSnapshot struct {
	path    string
	existed bool
	mode    os.FileMode
	data    []byte
}

func snapshotRegularFile(path string) (fileSnapshot, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return fileSnapshot{path: path, existed: false}, nil
	}
	if err != nil {
		return fileSnapshot{}, fmt.Errorf("inspect %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fileSnapshot{}, fmt.Errorf("refusing to modify symlink or non-regular file %s", path)
	}
	data, err := os.ReadFile(path) //nolint:gosec // path validated locally via os.Lstat
	if err != nil {
		return fileSnapshot{}, fmt.Errorf("read %s: %w", path, err)
	}
	return fileSnapshot{
		path:    path,
		existed: true,
		mode:    info.Mode().Perm(),
		data:    data,
	}, nil
}

func restoreFileSnapshot(snap fileSnapshot) error {
	if !snap.existed {
		if err := os.Remove(snap.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	dir := filepath.Dir(snap.path)
	tmp, err := os.CreateTemp(dir, ".rollback-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	mode := snap.mode
	if mode == 0 {
		mode = 0o600
	}
	if err := tmp.Chmod(mode); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(snap.data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, snap.path)
}
