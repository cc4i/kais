package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	adkagent "google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/toolutils"
	"google.golang.org/genai"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

const (
	gcpGKEReadOnlyEndpoint = "https://container.googleapis.com/mcp/read-only"
	gcpGKEEndpoint         = "https://container.googleapis.com/mcp"
	gcpMonitoringEndpoint  = "https://monitoring.googleapis.com/mcp"
	gcpLoggingEndpoint     = "https://logging.googleapis.com/mcp"
	gcpComputeEndpoint     = "https://compute.googleapis.com/mcp"
)

type gcpServiceSpec struct {
	key        string
	serverName string
	preset     string
	roEndpoint string
	rwEndpoint string
}

var defaultGCPServiceSpecs = map[string]gcpServiceSpec{
	"gke": {
		key:        "gke",
		serverName: "gcp_gke",
		preset:     config.MCPPresetGCPGKE,
		roEndpoint: gcpGKEReadOnlyEndpoint,
		rwEndpoint: gcpGKEEndpoint,
	},
	"monitoring": {
		key:        "monitoring",
		serverName: "gcp_monitoring",
		preset:     config.MCPPresetGCPMonitoring,
		roEndpoint: gcpMonitoringEndpoint,
		rwEndpoint: gcpMonitoringEndpoint,
	},
	"logging": {
		key:        "logging",
		serverName: "gcp_logging",
		preset:     config.MCPPresetGCPLogging,
		roEndpoint: gcpLoggingEndpoint,
		rwEndpoint: gcpLoggingEndpoint,
	},
	"compute": {
		key:        "compute",
		serverName: "gcp_compute",
		preset:     config.MCPPresetGCPCompute,
		roEndpoint: gcpComputeEndpoint,
		rwEndpoint: gcpComputeEndpoint,
	},
}

type gcpServiceConnector struct {
	spec gcpServiceSpec
	roTS *streamableMCPToolset
	rwTS *streamableMCPToolset
}

type gcpMCPToolsetOptions struct {
	cfg               config.GCPMCPConfig
	airgapped         bool
	httpClient        *http.Client
	deps              toolDeps
	auth              *gcpAuthProvider
	now               func() time.Time
	endpointOverrides map[string]string // test-only overrides: "gke:ro", "gke:rw", "monitoring", "logging", "compute"
}

type gcpMCPToolset struct {
	cfg        config.GCPMCPConfig
	airgapped  bool
	deps       toolDeps
	auth       *gcpAuthProvider
	connectors []*gcpServiceConnector

	mu       sync.Mutex
	closed   bool
	warnings []string
}

func newGCPMCPToolset(opts gcpMCPToolsetOptions) *gcpMCPToolset {
	scrubber := opts.deps.scrubber
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	authProv := opts.auth
	if authProv == nil {
		authProv = newGCPAuthProvider(gcpAuthOptions{
			airgapped:  opts.airgapped,
			httpClient: opts.httpClient,
			scrubber:   scrubber,
			now:        opts.now,
		})
	}
	timeout := time.Duration(clampMCPTimeoutSeconds(opts.cfg.TimeoutSeconds)) * time.Second
	services := normalizeGCPMCPServices(opts.cfg.Services)

	g := &gcpMCPToolset{
		cfg:       opts.cfg,
		airgapped: opts.airgapped,
		deps:      opts.deps,
		auth:      authProv,
	}

	resolveEp := func(spec gcpServiceSpec, writable bool) string {
		if opts.endpointOverrides != nil {
			if writable {
				if ep := strings.TrimSpace(opts.endpointOverrides[spec.key+":rw"]); ep != "" {
					return ep
				}
			} else {
				if ep := strings.TrimSpace(opts.endpointOverrides[spec.key+":ro"]); ep != "" {
					return ep
				}
			}
			if ep := strings.TrimSpace(opts.endpointOverrides[spec.key]); ep != "" {
				return ep
			}
		}
		if writable {
			return spec.rwEndpoint
		}
		return spec.roEndpoint
	}

	makeHeaderProvider := func() func(context.Context) (map[string]string, error) {
		return func(ctx context.Context) (map[string]string, error) {
			if g.airgapped {
				return nil, errors.New("GCP MCP blocked by --airgapped policy")
			}
			liveCtx := ""
			if g.deps.sc != nil {
				liveCtx = g.deps.sc.ClusterContext()
			}
			proj, active, _ := g.auth.ResolveProject(ctx, liveCtx, g.cfg)
			if !active || !IsValidGCPProjectID(proj) {
				return nil, errors.New("GCP MCP inactive or missing valid project for current context")
			}
			tok, err := g.auth.BearerToken(ctx)
			if err != nil {
				return nil, err
			}
			if hasCRLFNUL(tok) || hasCRLFNUL(proj) {
				return nil, errors.New("GCP MCP auth header contains invalid control characters")
			}
			return map[string]string{
				"Authorization":       "Bearer " + tok,
				"X-Goog-User-Project": proj,
			}, nil
		}
	}

	for _, svcKey := range services {
		spec, ok := defaultGCPServiceSpecs[svcKey]
		if !ok {
			continue
		}
		roEp := resolveEp(spec, false)
		rwEp := resolveEp(spec, true)
		// Defense-in-depth: never permit GKE /delete-tools endpoints.
		if strings.Contains(strings.ToLower(roEp), "delete-tools") || strings.Contains(strings.ToLower(rwEp), "delete-tools") {
			continue
		}
		svcSpec := spec
		roTS := newStreamableMCPToolset(streamableMCPConfig{
			name:           svcSpec.serverName,
			preset:         svcSpec.preset,
			endpoint:       roEp,
			headerProvider: makeHeaderProvider(),
			toolFilter: func(mt mcpListedTool) (bool, func(*remoteMCPTool) tool.Tool) {
				if !isReadOnlyGCPMCPTool(mt.Name, mt.Annotations, svcSpec.preset) {
					return false, nil
				}
				return true, func(base *remoteMCPTool) tool.Tool {
					return &gcpManagedTool{
						base:       base,
						owner:      g,
						serverName: svcSpec.serverName,
						endpoint:   roEp,
						readOnly:   true,
					}
				}
			},
			timeout:    timeout,
			airgapped:  opts.airgapped,
			httpClient: opts.httpClient,
			scrubber:   scrubber,
			now:        opts.now,
		})
		rwTS := newStreamableMCPToolset(streamableMCPConfig{
			name:           svcSpec.serverName,
			preset:         svcSpec.preset,
			endpoint:       rwEp,
			headerProvider: makeHeaderProvider(),
			toolFilter: func(mt mcpListedTool) (bool, func(*remoteMCPTool) tool.Tool) {
				if isDestructiveGCPMCPTool(mt.Name, mt.Annotations) {
					return false, nil
				}
				ro := isReadOnlyGCPMCPTool(mt.Name, mt.Annotations, svcSpec.preset)
				return true, func(base *remoteMCPTool) tool.Tool {
					return &gcpManagedTool{
						base:       base,
						owner:      g,
						serverName: svcSpec.serverName,
						endpoint:   rwEp,
						readOnly:   ro,
					}
				}
			},
			timeout:    timeout,
			airgapped:  opts.airgapped,
			httpClient: opts.httpClient,
			scrubber:   scrubber,
			now:        opts.now,
		})
		g.connectors = append(g.connectors, &gcpServiceConnector{
			spec: svcSpec,
			roTS: roTS,
			rwTS: rwTS,
		})
	}
	return g
}

func (g *gcpMCPToolset) Name() string { return "mcp-gcp-managed" }

func (g *gcpMCPToolset) Close() error {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return nil
	}
	g.closed = true
	g.mu.Unlock()

	var errs []error
	for _, c := range g.connectors {
		if err := c.roTS.Close(); err != nil {
			errs = append(errs, err)
		}
		if err := c.rwTS.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (g *gcpMCPToolset) Warnings() []string {
	g.mu.Lock()
	out := append([]string(nil), g.warnings...)
	g.mu.Unlock()
	for _, c := range g.connectors {
		for _, w := range c.roTS.Warnings() {
			out = appendUniqueString(out, w)
		}
		for _, w := range c.rwTS.Warnings() {
			out = appendUniqueString(out, w)
		}
	}
	return out
}

func (g *gcpMCPToolset) recordWarning(msg string) {
	sc := g.deps.scrubber
	if sc == nil {
		sc = redact.DefaultScrubber()
	}
	w := scrubAndTruncateMCPWarning(msg, newMCPSecretRedactor(sc, nil))
	if w == "" {
		return
	}
	g.mu.Lock()
	g.warnings = appendUniqueString(g.warnings, w)
	g.mu.Unlock()
}

// ActiveServerNames returns the list of managed GCP MCP server names that are eligible
// for the current live kube context (local check only; zero network calls).
func (g *gcpMCPToolset) ActiveServerNames(ctx context.Context, liveCtx string) (string, []string) {
	if g == nil || g.airgapped || normalizeGCPMCPMode(g.cfg.Mode) == config.GCPMCPModeDisabled {
		return "", nil
	}
	proj, active, _ := g.auth.ResolveProject(ctx, liveCtx, g.cfg)
	if !active || !IsValidGCPProjectID(proj) {
		return "", nil
	}
	names := make([]string, 0, len(g.connectors))
	for _, c := range g.connectors {
		names = append(names, c.spec.serverName)
	}
	return proj, names
}

func (g *gcpMCPToolset) isWritableLive(liveCtx string) bool {
	if g.deps.gate == nil || g.deps.gate.ReadOnly() {
		return false
	}
	return g.deps.gate.EffectiveMode(liveCtx) != engine.PolicyObserve
}

func (g *gcpMCPToolset) Tools(ctx adkagent.ReadonlyContext) ([]tool.Tool, error) {
	g.mu.Lock()
	closed := g.closed
	g.mu.Unlock()
	if closed {
		return nil, nil
	}

	var latched tool.Tool
	if g.deps.hitl != nil {
		latched = g.deps.hitl.latchedGCPMCPTool()
	}

	mode := normalizeGCPMCPMode(g.cfg.Mode)
	if g.airgapped || mode == config.GCPMCPModeDisabled {
		if latched != nil {
			return []tool.Tool{latched}, nil
		}
		return nil, nil
	}

	liveCtx := ""
	if g.deps.sc != nil {
		liveCtx = g.deps.sc.ClusterContext()
	}

	proj, active, _ := g.auth.ResolveProject(ctx, liveCtx, g.cfg)
	if !active || !IsValidGCPProjectID(proj) {
		if active && mode == config.GCPMCPModeEnabled && proj == "" {
			g.recordWarning("GCP managed MCP enabled but no valid GCP project ID could be resolved")
		}
		if latched != nil {
			return []tool.Tool{latched}, nil
		}
		return nil, nil
	}

	// Acquire or check Bearer token ONCE via singleflight + 30s negative cooldown before
	// touching any of the 4 managed connectors.
	if _, err := g.auth.BearerToken(ctx); err != nil {
		if mode == config.GCPMCPModeEnabled {
			g.recordWarning("GCP managed MCP authentication unavailable: " + err.Error())
		}
		if latched != nil {
			return []tool.Tool{latched}, nil
		}
		return nil, nil
	}

	writable := g.isWritableLive(liveCtx)
	var all []tool.Tool
	seenNames := make(map[string]struct{})
	for _, c := range g.connectors {
		targetTS := c.roTS
		if writable {
			targetTS = c.rwTS
		}
		targetTS.setSessionKey(targetTS.cfg.endpoint + "|" + proj)
		discovered, _ := targetTS.Tools(ctx)
		for _, t := range discovered {
			if _, dup := seenNames[t.Name()]; dup {
				continue
			}
			seenNames[t.Name()] = struct{}{}
			all = append(all, t)
		}
	}
	if latched != nil {
		if _, exists := seenNames[latched.Name()]; !exists {
			all = append(all, latched)
		}
	}
	return all, nil
}

// gcpManagedTool wraps a remoteMCPTool from a Google Cloud managed MCP endpoint,
// implementing the unforgeable managedGCPMCPTool interface and routing non-destructive
// mutating calls strictly through the unified ADK-Go v2 hitlBridge.
type gcpManagedTool struct {
	base       *remoteMCPTool
	owner      *gcpMCPToolset
	serverName string
	endpoint   string
	readOnly   bool
}

var _ managedGCPMCPTool = (*gcpManagedTool)(nil)

func (t *gcpManagedTool) Name() string                        { return t.base.Name() }
func (t *gcpManagedTool) Description() string                 { return t.base.Description() }
func (t *gcpManagedTool) IsLongRunning() bool                 { return false }
func (t *gcpManagedTool) mcpRemoteName() string               { return t.base.mcpRemoteName() }
func (t *gcpManagedTool) mcpAnnotations() *mcpToolAnnotations { return t.base.mcpAnnotations() }
func (t *gcpManagedTool) mcpPreset() string                   { return t.base.mcpPreset() }
func (t *gcpManagedTool) gcpManagedMarker()                   {}
func (t *gcpManagedTool) gcpServerName() string               { return t.serverName }
func (t *gcpManagedTool) gcpEndpoint() string                 { return t.endpoint }
func (t *gcpManagedTool) gcpIsReadOnly() bool                 { return t.readOnly }
func (t *gcpManagedTool) Declaration() *genai.FunctionDeclaration {
	return t.base.Declaration()
}
func (t *gcpManagedTool) ProcessRequest(_ adkagent.Context, req *model.LLMRequest) error {
	return toolutils.PackTool(req, t)
}

func (t *gcpManagedTool) Run(ctx adkagent.Context, args any) (map[string]any, error) {
	if isDestructiveGCPMCPTool(t.mcpRemoteName(), t.mcpAnnotations()) {
		return nil, &policy.DeniedError{
			Context: t.liveContext(),
			Mode:    t.livePolicy(),
			Action:  t.Name(),
			Reason:  "destructive GCP MCP tools are unconditionally blocked",
		}
	}
	if t.owner == nil || t.owner.airgapped {
		return nil, &policy.DeniedError{
			Context: t.liveContext(),
			Mode:    t.livePolicy(),
			Action:  t.Name(),
			Reason:  "GCP MCP blocked by --airgapped policy",
		}
	}

	if t.readOnly {
		proj, active, _ := t.owner.auth.ResolveProject(ctx, t.liveContext(), t.owner.cfg)
		if !active || !IsValidGCPProjectID(proj) {
			return nil, errors.New("GCP MCP connector is inactive for current cluster context")
		}
		return t.base.Run(ctx, args)
	}

	d := t.owner.deps
	d.sc.toolMu.Lock()
	defer d.sc.toolMu.Unlock()

	if ctx.ToolConfirmation() != nil {
		return handleGCPMCPTurn2(ctx, d, t), nil
	}
	return handleGCPMCPTurn1(ctx, d, t, args)
}

func (t *gcpManagedTool) liveContext() string {
	if t.owner != nil && t.owner.deps.sc != nil {
		return t.owner.deps.sc.ClusterContext()
	}
	return ""
}

func (t *gcpManagedTool) livePolicy() engine.PolicyMode {
	if t.owner != nil && t.owner.deps.gate != nil {
		return t.owner.deps.gate.EffectiveMode(t.liveContext())
	}
	return engine.PolicyObserve
}

func handleGCPMCPTurn1(ctx adkagent.Context, d toolDeps, t *gcpManagedTool, args any) (map[string]any, error) {
	if d.gate == nil {
		return nil, errors.New("policy gate not configured")
	}
	if d.hitl == nil {
		return nil, errors.New("HITL confirmation bridge not configured")
	}
	if d.hitl.hasPending() {
		return nil, errors.New("another confirmation is already pending in this turn; complete or cancel it first")
	}
	liveCtx := d.sc.ClusterContext()
	if err := d.gate.CheckMutation(liveCtx, t.Name()); err != nil {
		return nil, err
	}
	proj, active, _ := t.owner.auth.ResolveProject(ctx, liveCtx, t.owner.cfg)
	if !active || !IsValidGCPProjectID(proj) {
		return nil, errors.New("GCP MCP connector is inactive or missing a valid GCP project for current context")
	}

	rawArgsMap, rawBytes, err := normalizeAndValidateMutatingMCPArgs(args)
	if err != nil {
		return nil, err
	}
	argsSummary := truncateUTF8Bytes(redact.StripANSI(scrubTextFull(string(rawBytes), d.scrubber)), 2048, "...")
	explicitNS := extractMCPNamespaceArg(rawArgsMap)

	target := engine.ResourceRef{
		Resource:  "mcp-call",
		Namespace: explicitNS,
		Name:      t.serverName + "/" + t.mcpRemoteName(),
	}
	proposedRec, recErr := d.gate.RecordActionDecision(
		liveCtx,
		"mcp-call:"+t.serverName+"/"+t.mcpRemoteName(),
		target,
		argsSummary,
		d.hitl.modelName,
		"proposed",
		"",
	)
	auditPreviewID := ""
	if recErr == nil && proposedRec != nil {
		auditPreviewID = proposedRec.ID
	}

	hint := scrubTextFull(
		fmt.Sprintf("Execute GCP MCP tool %s/%s (project %s) in context %s", t.serverName, t.mcpRemoteName(), proj, liveCtx),
		d.scrubber,
	)
	payload := map[string]any{
		"kind":        string(engine.ConfirmKindMCPCall),
		"mcpServer":   t.serverName,
		"mcpEndpoint": t.endpoint,
		"mcpTool":     t.mcpRemoteName(),
		"gcpProject":  proj,
		"context":     liveCtx,
	}
	if err := ctx.RequestConfirmation(hint, payload); err != nil {
		return nil, fmt.Errorf("request tool confirmation: %w", err)
	}

	staged := &pendingPatchState{
		id:                newConfirmationID(),
		kind:              engine.ConfirmKindMCPCall,
		functionCallID:    ctx.FunctionCallID(),
		sessionID:         ctx.SessionID(),
		contextName:       liveCtx,
		contextEpoch:      d.sc.ContextEpoch(),
		target:            target,
		hasPDBBlocker:     false,
		hint:              hint,
		auditPreviewID:    auditPreviewID,
		createdAt:         time.Now().UTC(),
		mcpServer:         t.serverName,
		mcpEndpoint:       t.endpoint,
		mcpTool:           t.mcpRemoteName(),
		gcpProject:        proj,
		argsSummary:       argsSummary,
		explicitNamespace: explicitNS,
		pinnedMCPArgs:     rawArgsMap,
		pinnedMCPTool:     t,
	}
	if !d.hitl.stage(staged) {
		return nil, errors.New("another confirmation is already pending")
	}

	d.sc.capture(buildPendingView(staged, d.scrubber), true, nil)

	return map[string]any{
		"status":         "awaiting_confirmation",
		"kind":           string(engine.ConfirmKindMCPCall),
		"confirmationId": staged.id,
		"mcpServer":      t.serverName,
		"mcpTool":        t.mcpRemoteName(),
		"gcpProject":     proj,
		"auditPreviewId": auditPreviewID,
	}, nil
}

func handleGCPMCPTurn2(ctx adkagent.Context, d toolDeps, t *gcpManagedTool) map[string]any {
	if actions := ctx.Actions(); actions != nil {
		actions.SkipSummarization = true
	}
	tc := ctx.ToolConfirmation()
	if tc == nil || !tc.Confirmed {
		return map[string]any{"status": "rejected", "message": "operator rejected MCP tool execution"}
	}
	exec := d.hitl.currentTurn2()
	if exec == nil || exec.pending == nil || exec.pending.kind != engine.ConfirmKindMCPCall {
		return map[string]any{"status": "invalidated", "message": "no active MCP confirmation execution context"}
	}
	p := exec.pending
	if p.functionCallID != "" && ctx.FunctionCallID() != "" && p.functionCallID != ctx.FunctionCallID() {
		return map[string]any{"status": "invalidated", "message": "confirmation function call ID mismatch"}
	}
	exec.handlerRan = true
	callerCtx := exec.callerCtx

	if callerCtx.Err() != nil {
		auditID := d.hitl.recordInvalidated(p, "cancelled before live MCP call")
		exec.canceledBeforeApply = true
		exec.outcome = "invalidated"
		exec.auditID = auditID
		exec.narrative = "MCP confirmation cancelled before execution; zero remote mutations sent."
		return map[string]any{"status": "cancelled_before_apply", "auditId": auditID}
	}

	liveCtx := d.sc.ClusterContext()
	if liveCtx != p.contextName || d.sc.ContextEpoch() != p.contextEpoch {
		auditID := d.hitl.recordInvalidated(p, "active kube context changed before MCP execution")
		exec.outcome = "invalidated"
		exec.auditID = auditID
		exec.narrative = "Pending MCP call invalidated because active kube context changed before execution."
		exec.capturedView = buildConfirmOutcomeView(p, "invalidated", auditID, nil, exec.narrative, nil, d.scrubber)
		return map[string]any{"status": "invalidated", "auditId": auditID}
	}

	if d.gate == nil || d.gate.ReadOnly() || d.gate.EffectiveMode(liveCtx) == engine.PolicyObserve {
		reason := "policy is observe or --readonly; mutating MCP call blocked"
		auditID := recordDecisionID(d.gate, p, d.hitl.modelName, "denied", reason)
		exec.outcome = "denied"
		exec.auditID = auditID
		exec.narrative = scrubTextFull("GCP MCP call denied: "+reason, d.scrubber)
		exec.capturedView = buildConfirmOutcomeView(p, "denied", auditID, nil, exec.narrative, nil, d.scrubber)
		return map[string]any{"status": "denied", "auditId": auditID}
	}

	proj, active, _ := t.owner.auth.ResolveProject(callerCtx, liveCtx, t.owner.cfg)
	if !active || proj != p.gcpProject {
		auditID := d.hitl.recordInvalidated(p, "GCP MCP project changed or became inactive before execution")
		exec.outcome = "invalidated"
		exec.auditID = auditID
		exec.narrative = "Pending MCP call invalidated because GCP project context changed before execution."
		exec.capturedView = buildConfirmOutcomeView(p, "invalidated", auditID, nil, exec.narrative, nil, d.scrubber)
		return map[string]any{"status": "invalidated", "auditId": auditID}
	}

	res, callErr := t.base.caller.callTool(callerCtx, p.mcpTool, p.pinnedMCPArgs)
	if callErr != nil {
		cleanErr := redact.StripANSI(scrubTextFull(callErr.Error(), d.scrubber))
		auditID := recordDecisionID(d.gate, p, d.hitl.modelName, "error", cleanErr)
		exec.outcome = "error"
		exec.auditID = auditID
		exec.narrative = scrubTextFull(fmt.Sprintf("GCP MCP %s/%s failed (audit=%s): %s", p.mcpServer, p.mcpTool, auditID, cleanErr), d.scrubber)
		exec.capturedView = buildConfirmOutcomeView(p, "error", auditID, nil, exec.narrative, nil, d.scrubber)
		return map[string]any{"status": "error", "auditId": auditID, "error": cleanErr}
	}

	outStr := ""
	if rawOut, ok := res["output"].(string); ok {
		outStr = redact.StripANSI(scrubTextFull(rawOut, d.scrubber))
	} else if encoded, mErr := json.Marshal(res); mErr == nil {
		outStr = redact.StripANSI(scrubTextFull(string(encoded), d.scrubber))
	}
	auditID := recordDecisionID(d.gate, p, d.hitl.modelName, "applied", "")
	narrative := fmt.Sprintf("Executed GCP MCP %s/%s (project=%s, audit=%s).", p.mcpServer, p.mcpTool, p.gcpProject, auditID)
	if strings.TrimSpace(outStr) != "" {
		narrative += "\n\n" + outStr
	}
	narrative = redact.StripANSI(scrubTextFull(narrative, d.scrubber))

	exec.outcome = "applied"
	exec.auditID = auditID
	exec.narrative = narrative
	exec.capturedView = buildConfirmOutcomeView(p, "applied", auditID, nil, narrative, nil, d.scrubber)
	return map[string]any{
		"status":  "applied",
		"auditId": auditID,
		"output":  outStr,
	}
}

func normalizeAndValidateMutatingMCPArgs(args any) (map[string]any, []byte, error) {
	if args == nil {
		return map[string]any{}, []byte("{}"), nil
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, nil, fmt.Errorf("encode MCP tool arguments: %w", err)
	}
	if bytes.Contains(raw, []byte("<REDACTED")) {
		return nil, nil, errors.New("mutating MCP tool arguments must not contain <REDACTED> placeholders")
	}
	var cloned map[string]any
	if err := json.Unmarshal(raw, &cloned); err != nil {
		return nil, nil, errors.New("MCP tool arguments must be a JSON object")
	}
	if cloned == nil {
		cloned = map[string]any{}
	}
	return cloned, raw, nil
}

func extractMCPNamespaceArg(args map[string]any) string {
	for _, key := range []string{"namespace", "k8sNamespace", "k8s_namespace"} {
		if v, ok := args[key].(string); ok {
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}
