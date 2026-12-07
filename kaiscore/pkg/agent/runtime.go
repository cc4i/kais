package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	adkagent "google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/toolconfirmation"
	"google.golang.org/genai"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// RuntimeConfig configures the encapsulated ADK-Go v2 System 2 SRE agent.
type RuntimeConfig struct {
	AIConfig  config.AIConfig
	MCPConfig config.MCPConfig
	Airgapped bool
	APIKeys   map[string]string
	// ContextManager is the single owner of the active kube context and reader. When set,
	// Reader and ClusterContext are ignored in favour of the manager's live state.
	ContextManager      engine.ContextManager
	Reader              engine.ClusterReader
	PolicyGate          *policy.Gate
	Scrubber            *redact.Scrubber
	ClusterContext      string
	SessionDir          string
	UserSkillsDir       string
	HTTPClient          *http.Client
	RolloutWatchTimeout time.Duration
	RolloutPollInterval time.Duration
}

// Runtime implements engine.DeepAgent and engine.ConfirmationAgent on top of encapsulated ADK-Go v2 primitives.
type Runtime struct {
	cfg             RuntimeConfig
	activeProfile   engine.ModelProfile
	llm             model.LLM
	runner          *runner.Runner
	sessSvc         *JSONLSessionService
	guard           *CallbackGuard
	session         *sessionContext
	hitl            *hitlBridge
	skillNames      []string
	mcpClosers      []mcpToolsetCloser
	startupWarnings []string

	closeMu  sync.Mutex
	closed   bool
	runMu    sync.Mutex
	inFlight atomic.Int64
}

func (r *Runtime) beginOp() {
	if r != nil {
		r.inFlight.Add(1)
	}
}

func (r *Runtime) endOp() {
	if r != nil {
		r.inFlight.Add(-1)
	}
}

// IsBusy reports whether an Analyze or ConfirmPending call is currently active on this Runtime.
func (r *Runtime) IsBusy() bool {
	return r != nil && r.inFlight.Load() > 0
}

const maxLLMCallsPerTurn = 8

const baseAgentInstruction = `You are Kopilot, kais's AI Kubernetes SRE and Google Cloud assistant operating alongside the user's active cluster context.
- For conceptual, general technical, or how-to questions, answer directly and naturally without inventing or forcing cluster calls.
- For live cluster state, always call cluster tools; never invent cluster metrics or object names.
  - To list objects (nodes, pods, deployments, services, or any kind) call list_resources. Use allNamespaces=true for "all"/cluster-wide requests.
  - To inspect one object call get_resource. For logs call get_pod_logs. For performance call get_workload_perf.
  - For overall health call get_cluster_health; for dependencies call get_blast_radius; for upgrades call run_upgrade_check.
  - For Dataplane V2 eBPF kernel counters/drops call get_dataplane_signals; for live Hubble flow verdicts call get_network_flows.
  - Context switching is limited to contexts already configured in the user's local kubeconfig: call list_kube_contexts, then switch_kube_context with an exact name. Never accept URLs, tokens, or unknown names.
  - propose_resource_patch is a read-only dry-run preview and is refused in observe mode; report the refusal instead of retrying.
  - apply_resource_patch previews a JSON merge patch with Server-Side DryRunAll and PDB checks, pauses for explicit human confirmation, applies with optimistic-concurrency resourceVersion pinning, and watches rollout readiness. It is blocked in observe mode and on v1/secrets. Never set metadata.resourceVersion or metadata.uid in patchJson.`

func buildAgentInstruction(hasDevKnowledge bool, userHints []mcpServerHint, hasGoogleSearch bool) string {
	var b strings.Builder
	b.WriteString(baseAgentInstruction)
	if hasDevKnowledge {
		b.WriteString("\n- For Google Cloud / GKE official docs, APIs, quotas, release notes, and best-practice questions, load the `retrieving-developer-knowledge` skill (and its `references/` when needed) and prefer Developer Knowledge MCP tools (`devknowledge_*`) when available.")
	}
	for _, h := range userHints {
		fmt.Fprintf(&b, "\n- Read-only MCP connector %q (`mcp_%s__*`): %s.", h.server, h.server, presetCapabilityHint(h.preset))
	}
	if hasGoogleSearch {
		b.WriteString("\n- For current public web facts, unfamiliar errors, or general non-cluster questions when docs tools are insufficient, call `google_search`.")
	}
	b.WriteString("\nAfter tools return, synthesize a concise, accurate summary. Never echo secrets.")
	return b.String()
}

func presetCapabilityHint(preset string) string {
	switch preset {
	case config.MCPPresetPrometheus:
		return "use for read-only Prometheus metrics, PromQL queries, and alerting status"
	case config.MCPPresetLoki:
		return "use for read-only Loki log search and LogQL queries"
	case config.MCPPresetArgoCD:
		return "use for read-only ArgoCD GitOps application sync state and diffs"
	case config.MCPPresetPagerDuty:
		return "use for read-only PagerDuty incidents, services, and on-call context"
	case config.MCPPresetHubble:
		return "use for read-only Hubble eBPF network flow queries and kernel drop verdict diagnostics"
	default:
		return "use for read-only external diagnostics and telemetry"
	}
}

func airgapCheck(profile engine.ModelProfile) error {
	if profile.Provider == engine.ProviderOpenAICompat && strings.TrimSpace(profile.BaseURL) == "" {
		return fmt.Errorf("airgapped: profile %q must set an explicit local baseURL", profile.Name)
	}
	if ep := resolveDefaultEndpoint(profile); !isLocalURL(ep) {
		return fmt.Errorf("airgapped: profile %q endpoint %q is not a local or private address", profile.Name, sanitizeEndpointURL(ep))
	}
	return nil
}

// NewRuntime wires ADK-Go v2 (model.LLM + fallback, functiontool, skilltoolset,
// BeforeModel/BeforeTool/AfterTool callbacks, and redacted JSONLSessionService).
func NewRuntime(ctx context.Context, cfg RuntimeConfig) (*Runtime, error) {
	return newRuntime(ctx, cfg, buildMCPToolsets)
}

func newRuntime(
	ctx context.Context,
	cfg RuntimeConfig,
	mcpBuilder func(RuntimeConfig, engine.ModelProfile) mcpBuildResult,
) (*Runtime, error) {
	if cfg.Scrubber == nil {
		cfg.Scrubber = redact.DefaultScrubber()
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}
	if cfg.ContextManager != nil {
		cfg.ClusterContext = cfg.ContextManager.CurrentContext()
	}

	profileName := cfg.AIConfig.System2Profile
	if profileName == "" {
		profileName = cfg.AIConfig.DefaultProfile
	}
	profile, ok := cfg.AIConfig.Profiles[profileName]
	if !ok {
		return nil, fmt.Errorf("system2 profile %q not found in AI profiles", profileName)
	}
	if cfg.Airgapped {
		if err := airgapCheck(profile); err != nil {
			return nil, err
		}
	}

	primaryLLM, err := BuildModel(ctx, profile, resolveProfileAPIKey(profile, cfg.APIKeys), cfg.HTTPClient)
	if err != nil {
		return nil, fmt.Errorf("build primary model %q: %w", profile.Name, err)
	}

	var fallbackLLM model.LLM
	if profile.FallbackProfile != "" {
		if fbProf, exists := cfg.AIConfig.Profiles[profile.FallbackProfile]; exists {
			if cfg.Airgapped {
				if err := airgapCheck(fbProf); err != nil {
					return nil, fmt.Errorf("fallback: %w", err)
				}
			}
			if fb, fbErr := BuildModel(ctx, fbProf, resolveProfileAPIKey(fbProf, cfg.APIKeys), cfg.HTTPClient); fbErr == nil {
				fallbackLLM = fb
			}
		}
	}
	combinedLLM := NewFallbackModel(primaryLLM, fallbackLLM)

	rt := &Runtime{
		cfg:           cfg,
		activeProfile: profile,
		llm:           combinedLLM,
	}

	sc := &sessionContext{ctxMgr: cfg.ContextManager, reader: cfg.Reader, clusterCtx: cfg.ClusterContext}
	guard := newCallbackGuard(cfg.Scrubber, cfg.PolicyGate, sc)
	hitl := newHITLBridge(cfg.PolicyGate, profile.Model, func() k8s.RolloutWatchOptions {
		return k8s.RolloutWatchOptions{
			Timeout:      rt.cfg.RolloutWatchTimeout,
			PollInterval: rt.cfg.RolloutPollInterval,
		}
	})
	deps := toolDeps{sc: sc, scrubber: cfg.Scrubber, gate: cfg.PolicyGate, hitl: hitl}
	tools, err := buildTools(deps)
	if err != nil {
		return nil, err
	}
	patchTS, err := newPolicyPatchToolset(deps)
	if err != nil {
		return nil, fmt.Errorf("initialize policy patch toolset: %w", err)
	}

	if mcpBuilder == nil {
		mcpBuilder = buildMCPToolsets
	}
	mcpBuilt := mcpBuilder(cfg, profile)
	closeOnErr := true
	defer func() {
		if closeOnErr {
			_ = closeMCPToolsets(mcpBuilt.closers)
		}
	}()

	skillTS, skillNames, err := NewSkillsToolsetWithOptions(ctx, SkillsOptions{
		UserSkillsDir:      cfg.UserSkillsDir,
		EnableDevKnowledge: mcpBuilt.hasDevKnowledge,
	})
	if err != nil {
		return nil, fmt.Errorf("initialize skilltoolset: %w", err)
	}

	hasSearch := false
	if searchTool, sErr := buildGoogleSearchTool(ctx, cfg, profile, combinedLLM, cfg.Scrubber); sErr == nil && searchTool != nil {
		tools = append(tools, searchTool)
		hasSearch = true
	}
	toolsets := []tool.Toolset{patchTS, skillTS}
	toolsets = append(toolsets, mcpBuilt.toolsets...)

	var genCfg *genai.GenerateContentConfig
	if profile.Provider == engine.ProviderGemini {
		genCfg = &genai.GenerateContentConfig{
			ThinkingConfig: &genai.ThinkingConfig{IncludeThoughts: true},
		}
	}

	ag, err := llmagent.New(llmagent.Config{
		Name:                  "kais_sre_agent",
		Description:           "Kopilot Kubernetes SRE & Cloud assistant backed by structured cluster tools, Google Search, Developer Knowledge MCP, and SKILL.md runbooks.",
		Model:                 combinedLLM,
		GenerateContentConfig: genCfg,
		Instruction:           buildAgentInstruction(mcpBuilt.hasDevKnowledge, mcpBuilt.userHints, hasSearch),
		Tools:                 tools,
		Toolsets:              toolsets,
		BeforeModelCallbacks: []llmagent.BeforeModelCallback{
			guard.BeforeModelCallback(),
		},
		BeforeToolCallbacks: []llmagent.BeforeToolCallback{
			guard.BeforeToolCallback(),
		},
		AfterToolCallbacks: []llmagent.AfterToolCallback{
			guard.AfterToolCallback(),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create ADK llmagent: %w", err)
	}

	sessSvc, err := NewJSONLSessionService(cfg.SessionDir, cfg.Scrubber)
	if err != nil {
		return nil, fmt.Errorf("create JSONLSessionService: %w", err)
	}

	r, err := runner.New(runner.Config{
		AppName:           "kais",
		Agent:             ag,
		SessionService:    sessSvc,
		AutoCreateSession: true,
	})
	if err != nil {
		return nil, fmt.Errorf("create ADK runner: %w", err)
	}

	rt.runner = r
	rt.sessSvc = sessSvc
	rt.guard = guard
	rt.session = sc
	rt.hitl = hitl
	rt.skillNames = skillNames
	rt.mcpClosers = mcpBuilt.closers
	rt.startupWarnings = mcpBuilt.startupWarnings
	closeOnErr = false
	return rt, nil
}

// Analyze runs one System 2 turn. Turns are serialized; per-turn captured views, tool calls,
// and default namespace are reset at the start, and any prior pending confirmation is invalidated.
// Exhausting the LLM-call budget is not an error: any captured view (or a step-limit notice) is returned.
func (r *Runtime) Analyze(ctx context.Context, req engine.DeepAnalysisRequest, onDelta func(engine.StreamDelta)) (*engine.DeepAnalysisResult, error) {
	r.beginOp()
	defer r.endOp()

	r.runMu.Lock()
	defer r.runMu.Unlock()

	r.hitl.invalidate("superseded-by-new-prompt")
	r.guard.ResetTurn()
	startCtx := r.session.ClusterContext()
	allowPatch := r.cfg.PolicyGate != nil && !r.cfg.PolicyGate.ReadOnly() && r.cfg.PolicyGate.EffectiveMode(startCtx) != engine.PolicyObserve
	r.session.resetTurn(req.Workspace.Namespace, allowPatch)

	sessionID := req.Workspace.SessionID
	if sessionID == "" {
		sessionID = fmt.Sprintf("sess-%d", time.Now().UTC().UnixNano())
	}

	prompt := buildGroundedPrompt(req, r.session.ClusterContext(), r.cfg.Scrubber)
	msg := genai.NewContentFromText(prompt, genai.RoleUser)

	var thoughts, narrative strings.Builder
	var stepThoughtStreamed, stepTextStreamed strings.Builder
	limitHit := false
	runCfg := adkagent.RunConfig{
		MaxLLMCalls:   maxLLMCallsPerTurn,
		StreamingMode: adkagent.StreamingModeSSE,
	}
	for ev, err := range r.runner.Run(ctx, "sre", sessionID, msg, runCfg) {
		if err != nil {
			if errors.Is(err, adkagent.ErrLLMCallsLimitExceeded) {
				limitHit = true
				break
			}
			return nil, err
		}
		if ev == nil || ev.Content == nil {
			continue
		}
		if ev.Partial {
			for _, part := range ev.Content.Parts {
				if part == nil || part.Text == "" {
					continue
				}
				if part.Thought {
					clean := r.cfg.Scrubber.ScrubText(part.Text)
					stepThoughtStreamed.WriteString(clean)
					if onDelta != nil {
						onDelta(engine.StreamDelta{Thought: clean})
					}
					continue
				}
				if ev.Author != "user" {
					clean := r.cfg.Scrubber.ScrubText(part.Text)
					stepTextStreamed.WriteString(clean)
					if onDelta != nil {
						onDelta(engine.StreamDelta{Text: clean})
					}
				}
			}
			continue
		}

		var evThought, evText strings.Builder
		for _, part := range ev.Content.Parts {
			if part == nil {
				continue
			}
			if part.FunctionCall != nil {
				if part.FunctionCall.Name == toolconfirmation.FunctionCallName {
					r.hitl.bindADKConfirmation(part.FunctionCall)
				} else if onDelta != nil {
					onDelta(engine.StreamDelta{
						ToolName: part.FunctionCall.Name,
						ToolArgs: formatCompactToolArgs(part.FunctionCall.Args, r.cfg.Scrubber),
					})
				}
			}
			if part.FunctionResponse != nil && onDelta != nil && part.FunctionResponse.Name != toolconfirmation.FunctionCallName {
				onDelta(engine.StreamDelta{
					ToolName: part.FunctionResponse.Name,
					ToolDone: true,
				})
			}
			if part.Text == "" {
				continue
			}
			if part.Thought {
				evThought.WriteString(r.cfg.Scrubber.ScrubText(part.Text))
			} else if ev.Author != "user" {
				evText.WriteString(r.cfg.Scrubber.ScrubText(part.Text))
			}
		}

		thoughtStep := evThought.String()
		if thoughtStep == "" {
			thoughtStep = stepThoughtStreamed.String()
		}
		if thoughtStep != "" {
			if thoughts.Len() > 0 && !strings.HasSuffix(thoughts.String(), "\n") {
				thoughts.WriteByte('\n')
			}
			thoughts.WriteString(thoughtStep)
		}
		if onDelta != nil && evThought.Len() > 0 {
			emitUnstreamedDelta(evThought.String(), stepThoughtStreamed.String(), func(s string) {
				onDelta(engine.StreamDelta{Thought: s})
			})
		}
		stepThoughtStreamed.Reset()

		textStep := evText.String()
		if textStep == "" {
			textStep = stepTextStreamed.String()
		}
		if textStep != "" {
			narrative.WriteString(textStep)
		}
		if onDelta != nil && evText.Len() > 0 {
			emitUnstreamedDelta(evText.String(), stepTextStreamed.String(), func(s string) {
				onDelta(engine.StreamDelta{Text: s})
			})
		}
		stepTextStreamed.Reset()
	}
	if onDelta != nil {
		onDelta(engine.StreamDelta{Done: true})
	}

	captured := r.session.takeCaptured()
	text := strings.TrimSpace(narrative.String())
	if limitHit && text == "" && captured == nil {
		text = fmt.Sprintf("Stopped after reaching the maximum of %d model calls for this turn without a final answer. Narrow the request or run a Tier-0 command (for example `:po` or `health`).", maxLLMCallsPerTurn)
	}
	activeCtx := r.session.ClusterContext()
	activePolicy := engine.PolicyObserve
	if r.cfg.PolicyGate != nil {
		activePolicy = r.cfg.PolicyGate.EffectiveMode(activeCtx)
	}

	pending, authoritativeView := r.hitl.activePendingForSession(sessionID, r.cfg.Scrubber)
	confirmOutcome := ""
	auditID := ""
	if pending != nil {
		confirmOutcome = "pending"
		auditID = pending.AuditPreviewID
		if captured == nil || captured.Kind != engine.ViewDiffConfirmation ||
			captured.PendingConfirmation == nil || captured.PendingConfirmation.ID != pending.ID {
			captured = authoritativeView
		}
		if captured != nil {
			captured.PendingConfirmation = pending
			captured.ConfirmOutcome = "pending"
			captured.AuditID = auditID
			scrubViewSpec(captured, r.cfg.Scrubber)
		}
		if text == "" {
			text = scrubTextFull(fmt.Sprintf("Dry-run preview ready for %s in %s (RV %s). Awaiting explicit human confirmation.", pending.Target.FQN(), pending.Context, pending.ResourceVersion), r.cfg.Scrubber)
		}
	}

	return &engine.DeepAnalysisResult{
		Thoughts:            strings.TrimSpace(thoughts.String()),
		Narrative:           text,
		Provider:            r.activeProfile.Provider,
		Model:               r.activeProfile.Model,
		UsedSkills:          append([]string(nil), r.skillNames...),
		ToolCalls:           r.guard.ToolCalls(),
		OutboundPayload:     r.guard.LastOutboundPayload(),
		AuditID:             auditID,
		CapturedView:        captured,
		ActiveContext:       activeCtx,
		ActivePolicy:        activePolicy,
		Warnings:            r.MCPWarnings(),
		PendingConfirmation: pending,
		ConfirmOutcome:      confirmOutcome,
	}, nil
}

// Close idempotently shuts down all configured MCP toolsets (reaping local stdio process groups
// and sending best-effort HTTP session DELETEs). Safe to call concurrently with Analyze.
func (r *Runtime) Close() error {
	if r == nil {
		return nil
	}
	r.closeMu.Lock()
	if r.closed {
		r.closeMu.Unlock()
		return nil
	}
	r.closed = true
	closers := append([]mcpToolsetCloser(nil), r.mcpClosers...)
	r.closeMu.Unlock()

	return closeMCPToolsets(closers)
}

func closeMCPToolsets(closers []mcpToolsetCloser) error {
	var errs []error
	for _, c := range closers {
		if c == nil {
			continue
		}
		if err := c.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// StartupWarnings returns scrubbed startup warnings for explicit user mcp.servers[] issues only
// (never for default unconfigured DeveloperKnowledge).
func (r *Runtime) StartupWarnings() []string {
	if r == nil || len(r.startupWarnings) == 0 {
		return nil
	}
	out := make([]string, len(r.startupWarnings))
	copy(out, r.startupWarnings)
	return out
}

// MCPWarnings returns deduplicated scrubbed startup and discovery warnings across all MCP toolsets.
func (r *Runtime) MCPWarnings() []string {
	if r == nil {
		return nil
	}
	var out []string
	for _, w := range r.startupWarnings {
		out = appendUniqueString(out, w)
	}
	for _, c := range r.mcpClosers {
		if c == nil {
			continue
		}
		for _, w := range c.Warnings() {
			out = appendUniqueString(out, w)
		}
	}
	return out
}

// LastOutboundPayload returns the exact sanitized outbound payload captured by BeforeModelCallback.
func (r *Runtime) LastOutboundPayload() string {
	return r.guard.LastOutboundPayload()
}

// ResetOutboundPayload clears any cached outbound payload without acquiring the turn mutex.
func (r *Runtime) ResetOutboundPayload() {
	r.guard.ResetOutboundPayload()
}

// CheckModels probes every configured model profile in AIConfig for reachability and airgap compliance.
func (r *Runtime) CheckModels(ctx context.Context) ([]engine.ModelHealth, error) {
	return CheckConfiguredModels(ctx, r.cfg.AIConfig, r.cfg.Airgapped, r.cfg.HTTPClient), nil
}

// ListConfiguredModels returns configured profile metadata and airgap compliance without network probes.
func ListConfiguredModels(aiCfg config.AIConfig, airgapped bool) []engine.ModelHealth {
	names := make([]string, 0, len(aiCfg.Profiles))
	for name := range aiCfg.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)

	results := make([]engine.ModelHealth, 0, len(names))
	for _, name := range names {
		p := aiCfg.Profiles[name]
		ep := resolveDefaultEndpoint(p)
		airOK := !airgapped || isLocalURL(ep)
		msg := "configured (not probed)"
		if !airOK {
			msg = "blocked by --airgapped policy"
		}
		results = append(results, engine.ModelHealth{
			Profile:          name,
			Provider:         p.Provider,
			Model:            p.Model,
			Endpoint:         sanitizeEndpointURL(ep),
			Healthy:          airOK,
			AirgappedAllowed: airOK,
			Message:          msg,
		})
	}
	return results
}

func resolveDefaultEndpoint(p engine.ModelProfile) string {
	if p.BaseURL != "" {
		return p.BaseURL
	}
	switch p.Provider {
	case engine.ProviderGeminiDecision:
		return defaultDecisionsEndpoint
	case engine.ProviderGemini:
		return "https://generativelanguage.googleapis.com"
	case engine.ProviderAnthropic:
		return "https://api.anthropic.com"
	case engine.ProviderOpenAICompat:
		return "http://127.0.0.1:11434/v1"
	default:
		return ""
	}
}

// CheckConfiguredModels inspects all profiles in aiCfg without requiring an initialized ADK Runtime.
func CheckConfiguredModels(ctx context.Context, aiCfg config.AIConfig, airgapped bool, httpClient *http.Client) []engine.ModelHealth {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 3 * time.Second}
	}
	names := make([]string, 0, len(aiCfg.Profiles))
	for name := range aiCfg.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)

	results := make([]engine.ModelHealth, 0, len(names))
	for _, name := range names {
		p := aiCfg.Profiles[name]
		ep := resolveDefaultEndpoint(p)
		airOK := !airgapped || isLocalURL(ep)
		mh := engine.ModelHealth{
			Profile:          name,
			Provider:         p.Provider,
			Model:            p.Model,
			Endpoint:         sanitizeEndpointURL(ep),
			AirgappedAllowed: airOK,
		}
		if !airOK {
			mh.Healthy = false
			mh.Message = "blocked by --airgapped policy"
			results = append(results, mh)
			continue
		}
		ok, lat, msg := checkEndpointReachable(ctx, httpClient, ep)
		mh.Healthy = ok
		mh.LatencyMs = lat
		mh.Message = msg
		results = append(results, mh)
	}
	return results
}

func buildGroundedPrompt(req engine.DeepAnalysisRequest, activeContext string, scrubber *redact.Scrubber) string {
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	var b strings.Builder
	b.WriteString("User Query: ")
	b.WriteString(scrubTextFull(req.Query, scrubber))
	b.WriteString("\nWorkspace: context=")
	b.WriteString(activeContext)
	b.WriteString(" namespace=")
	b.WriteString(req.Workspace.Namespace)
	b.WriteString(" policy=")
	b.WriteString(string(req.Workspace.PolicyMode))

	if req.Turn0Perf != nil {
		if raw, err := marshalNoEscapeJSON(cloneScrubbedPerf(req.Turn0Perf, scrubber)); err == nil {
			b.WriteString("\nTurn-0 Performance Signals: ")
			b.WriteString(scrubTextFull(raw, scrubber))
		}
	}
	if req.Turn0Health != nil {
		if raw, err := marshalNoEscapeJSON(cloneScrubbedHealth(req.Turn0Health, scrubber)); err == nil {
			b.WriteString("\nTurn-0 Health Report: ")
			b.WriteString(scrubTextFull(raw, scrubber))
		}
	}
	if req.Turn0Graph != nil {
		if raw, err := marshalNoEscapeJSON(cloneScrubbedGraph(req.Turn0Graph, scrubber)); err == nil {
			b.WriteString("\nTurn-0 Blast Radius Graph: ")
			b.WriteString(scrubTextFull(raw, scrubber))
		}
	}
	return b.String()
}

func marshalNoEscapeJSON(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSpace(buf.String()), nil
}

func cloneScrubbedPerf(rep *engine.AppPerformanceReport, s *redact.Scrubber) *engine.AppPerformanceReport {
	cp := *rep
	if len(rep.LogSamples) > 0 {
		cp.LogSamples = append([]string(nil), rep.LogSamples...)
	}
	if len(rep.DegradedSources) > 0 {
		cp.DegradedSources = append([]string(nil), rep.DegradedSources...)
	}
	if rep.NetworkSignals != nil {
		ns := *rep.NetworkSignals
		if len(rep.NetworkSignals.TopDropReasons) > 0 {
			ns.TopDropReasons = append([]engine.DropReasonCount(nil), rep.NetworkSignals.TopDropReasons...)
		}
		cp.NetworkSignals = &ns
	}
	scrubPerformanceReportInPlace(&cp, s)
	return &cp
}

func cloneScrubbedHealth(rep *engine.HealthReport, s *redact.Scrubber) *engine.HealthReport {
	cp := *rep
	if len(rep.Analyzers) > 0 {
		cp.Analyzers = append([]engine.AnalyzerSummary(nil), rep.Analyzers...)
	}
	if len(rep.Findings) > 0 {
		cp.Findings = append([]engine.Finding(nil), rep.Findings...)
	}
	if len(rep.Incidents) > 0 {
		cp.Incidents = make([]engine.Incident, len(rep.Incidents))
		for i, inc := range rep.Incidents {
			cp.Incidents[i] = inc
			if len(inc.Findings) > 0 {
				cp.Incidents[i].Findings = append([]engine.Finding(nil), inc.Findings...)
			}
		}
	}
	scrubHealthReportInPlace(&cp, s)
	return &cp
}

func cloneScrubbedGraph(g *engine.BlastRadiusView, s *redact.Scrubber) *engine.BlastRadiusView {
	cp := *g
	if len(g.Nodes) > 0 {
		cp.Nodes = append([]engine.GraphNode(nil), g.Nodes...)
	}
	if len(g.Edges) > 0 {
		cp.Edges = append([]engine.GraphEdge(nil), g.Edges...)
	}
	if len(g.Affected) > 0 {
		cp.Affected = append([]engine.ResourceRef(nil), g.Affected...)
	}
	scrubBlastRadiusInPlace(&cp, s)
	return &cp
}

func emitUnstreamedDelta(full, streamed string, emit func(string)) {
	if full == "" || emit == nil {
		return
	}
	if streamed == "" {
		emit(full)
		return
	}
	if strings.HasPrefix(full, streamed) {
		if rem := full[len(streamed):]; rem != "" {
			emit(rem)
		}
		return
	}
	if len(full) > len(streamed) && full != streamed {
		emit(full)
	}
}

func formatCompactToolArgs(args map[string]any, scrubber *redact.Scrubber) string {
	if len(args) == 0 {
		return ""
	}
	scrubbed := make(map[string]any, len(args))
	for k, v := range args {
		if k == "" {
			continue
		}
		scrubbed[k] = v
	}
	if scrubber != nil {
		scrubMapInPlace(scrubbed, scrubber)
	}
	keys := make([]string, 0, len(scrubbed))
	for k := range scrubbed {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		val := strings.ReplaceAll(fmt.Sprintf("%v", scrubbed[k]), "\n", " ")
		parts = append(parts, fmt.Sprintf("%s=%s", k, val))
	}
	out := strings.Join(parts, ", ")
	if scrubber != nil {
		out = scrubber.ScrubText(out)
	}
	const maxLen = 120
	if len(out) > maxLen {
		out = out[:maxLen-3] + "..."
	}
	return out
}

var _ engine.DeepAgent = (*Runtime)(nil)
var _ io.Closer = (*Runtime)(nil)
