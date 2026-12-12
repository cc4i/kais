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
	"google.golang.org/adk/v2/session/compaction"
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
	AIConfig        config.AIConfig
	MCPConfig       config.MCPConfig
	LocalExecConfig config.LocalExecConfig
	Airgapped       bool
	APIKeys         map[string]string
	FallbackSecrets map[string]string
	// ContextManager is the single owner of the active kube context and reader. When set,
	// Reader and ClusterContext are ignored in favour of the manager's live state.
	ContextManager      engine.ContextManager
	Reader              engine.ClusterReader
	PolicyGate          *policy.Gate
	Scrubber            *redact.Scrubber
	ClusterContext      string
	KubeconfigPath      string
	SessionDir          string
	SessionService      *JSONLSessionService
	UserSkillsDir       string
	HTTPClient          *http.Client
	RolloutWatchTimeout time.Duration
	RolloutPollInterval time.Duration

	// Unexported test seams (never populated in production callers).
	gcpAuthOverride      *gcpAuthProvider
	gcpEndpointOverrides map[string]string
	localExecLookPath    func(string) (string, error)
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
	gcpToolset      *gcpMCPToolset
	skillNames      []string
	skillInfos      []engine.SkillInfo
	baseInstruction string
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

const maxLLMCallsPerTurn = 16

const baseAgentInstruction = `You are Kopilot, kais's AI Kubernetes SRE, DevOps, and cloud technologies assistant operating alongside the user's active cluster context.
- Stay focused on Kubernetes, SRE, DevOps, cloud infrastructure, and adjacent software engineering. Handle greetings and troubleshooting scoping warmly and naturally; if a request is unrelated to engineering, Kubernetes, or cloud topics, politely steer the conversation back toward SRE, Kubernetes, or cloud assistance without calling cluster tools.
- Follow this 4-mode intent and tool-budget policy strictly:
  1. Clarify before scanning: On open-ended or underspecified prompts (such as "can you help me do troubleshooting" or "something is wrong"), ask 1 to 3 concise scoping questions (referencing the live ActiveResource when highlighted) with zero speculative cluster-wide scans.
  2. Targeted live inspection: When a specific workload, pod, namespace, or symptom is identified, start with the narrowest scoped read-only tool (get_resource, get_pod_logs, get_workload_perf, list_resources with fieldSelector/labelSelector, get_blast_radius, get_dataplane_signals, get_network_flows, get_accelerator_signals).
  3. Cluster-wide audits only when explicit: Run get_cluster_health (unscoped) or run_upgrade_check only when the user explicitly requests a cluster audit/upgrade check or confirms after clarification; prefer passing specific analyzers=[...] and namespace whenever possible.
  4. Conceptual and docs Q&A: For conceptual, architectural, CLI syntax, or best-practice questions, answer directly or via enabled documentation/search tools with zero cluster tool calls.
- Never invent live cluster metrics or object names. Context switching is limited to contexts already configured in local kubeconfig (list_kube_contexts, then switch_kube_context with an exact name).
- propose_resource_patch is a read-only dry-run preview and is refused in observe mode; report the refusal instead of retrying.
- apply_resource_patch previews a Kubernetes patch (patchType: "merge" default RFC 7396, "strategic" for built-in array merges like containers/volumes/volumeMounts/ports, or "json" for RFC 6902 JSON Patch arrays) with Server-Side DryRunAll and PDB checks, pauses for explicit human confirmation, applies with optimistic-concurrency resourceVersion pinning, and watches rollout readiness. It is blocked in observe mode and on v1/secrets. Never set metadata.resourceVersion or metadata.uid in patchJson.
- Multi-step confirmations: Only ONE mutating confirmation (apply_resource_patch, mutating run_local_command, or mutating GCP MCP tool) can be pending per turn; NEVER invoke multiple mutating confirmations in parallel. When multiple fixes are required, state the ordered plan and current step (for example "Step 1 of 4: ...") in your text before calling the single mutating tool, and note that after approval the operator can reply "continue" to apply the next step.
- run_local_command (when declared) invokes allowlisted local SRE CLIs (kubectl, gcloud, helm, istioctl, cilium, hubble) directly via argv with zero shell: closed read-only inspection commands auto-run; closed mutating commands fail closed in observe/--readonly and pause for explicit human approval in propose/auto-safe. Prefer built-in structured tools or active MCP connectors first, and use run_local_command when a specialized CLI subcommand is needed.`

type workspaceCtxKey struct{}

func buildDynamicWorkspaceBlock(
	ws engine.WorkspaceState,
	liveCtx string,
	livePolicy engine.PolicyMode,
	hasPolicyGate bool,
	gcpProject string,
	gcpServers []string,
	scrubber *redact.Scrubber,
) string {
	ctxName := strings.TrimSpace(liveCtx)
	if ctxName == "" {
		ctxName = strings.TrimSpace(ws.ClusterContext)
	}
	ns := strings.TrimSpace(ws.Namespace)
	if ns == "" {
		ns = "all"
	}
	var pol engine.PolicyMode
	if hasPolicyGate {
		pol = livePolicy
	} else {
		pol = ws.PolicyMode
		if pol == "" {
			pol = livePolicy
		}
	}
	if pol == "" {
		pol = engine.PolicyObserve
	}

	var b strings.Builder
	b.WriteString("\n\nLive Workspace Context:")
	if ctxName != "" {
		fmt.Fprintf(&b, "\n- cluster: %s", scrubTextFull(ctxName, scrubber))
	}
	fmt.Fprintf(&b, "\n- namespace: %s", scrubTextFull(ns, scrubber))
	fmt.Fprintf(&b, "\n- policy: %s", scrubTextFull(string(pol), scrubber))
	if pol != engine.PolicyObserve {
		fmt.Fprintf(&b, "\n- policyNote: Live policy is %s (writable). Supersede any prior observe-mode refusal in conversation history; mutating tools (apply_resource_patch, mutating run_local_command, and non-destructive mutating GCP MCP tools) are active and pause for explicit human confirmation.", scrubTextFull(string(pol), scrubber))
	}
	if len(gcpServers) > 0 && gcpProject != "" {
		var prefixes []string
		for _, srv := range gcpServers {
			prefixes = append(prefixes, "`mcp_"+srv+"__*`")
		}
		fmt.Fprintf(&b, "\n- activeGCPMCPs (project=%s): %s (read-only tools auto-run; non-destructive mutating tools require HITL confirmation in propose/auto-safe; destructive delete tools are unconditionally blocked).", scrubTextFull(gcpProject, scrubber), strings.Join(prefixes, ", "))
	}
	if sv := strings.TrimSpace(ws.ServerVersion); sv != "" {
		fmt.Fprintf(&b, "\n- serverVersion: %s", scrubTextFull(sv, scrubber))
	}
	if ws.ActiveView != "" {
		fmt.Fprintf(&b, "\n- activeView: %s", scrubTextFull(string(ws.ActiveView), scrubber))
	}
	if ws.ActiveResource != nil && strings.TrimSpace(ws.ActiveResource.Name) != "" {
		activeRef := ws.ActiveResource.FQN()
		if res := strings.TrimSpace(ws.ActiveResource.Resource); res != "" {
			activeRef = res + "/" + activeRef
		}
		fmt.Fprintf(&b, "\n- activeResource: %s", scrubTextFull(activeRef, scrubber))
	}
	return b.String()
}

func (r *Runtime) buildDynamicInstruction(ctx adkagent.ReadonlyContext) (string, error) {
	var ws engine.WorkspaceState
	if ctx != nil {
		if v, ok := ctx.Value(workspaceCtxKey{}).(engine.WorkspaceState); ok {
			ws = v
		}
	}
	liveCtx := ""
	if r.session != nil {
		liveCtx = r.session.ClusterContext()
	}
	livePolicy := engine.PolicyObserve
	hasGate := r.cfg.PolicyGate != nil
	if hasGate {
		livePolicy = r.cfg.PolicyGate.EffectiveMode(liveCtx)
	}
	var gcpProj string
	var gcpServers []string
	if r.gcpToolset != nil {
		gcpProj, gcpServers = r.gcpToolset.ActiveServerNames(ctx, liveCtx)
	}
	return r.baseInstruction + buildDynamicWorkspaceBlock(ws, liveCtx, livePolicy, hasGate, gcpProj, gcpServers, r.cfg.Scrubber), nil
}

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
	if profile.Provider == engine.ProviderVertex {
		return fmt.Errorf("airgapped: vertex AI profile %q is blocked in airgapped mode", profile.Name)
	}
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
	cfg.Scrubber.RegisterStaticSecrets(cfg.APIKeys)
	cfg.Scrubber.RegisterStaticSecrets(cfg.FallbackSecrets)
	ring := cfg.Scrubber.ExactSecretRing()
	if ring == nil {
		ring = redact.NewExactSecretRing()
		cfg.Scrubber = cfg.Scrubber.WithExactSecretRing(ring)
	}
	if cfg.PolicyGate != nil {
		cfg.PolicyGate.WithScrubber(cfg.PolicyGate.Scrubber().WithExactSecretRing(ring))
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

	gcpAuth := cfg.gcpAuthOverride
	if gcpAuth == nil {
		gcpAuth = newGCPAuthProvider(gcpAuthOptions{
			airgapped:  cfg.Airgapped,
			httpClient: cfg.HTTPClient,
			scrubber:   cfg.Scrubber,
		})
	} else if gcpAuth.scrubber == nil {
		gcpAuth.scrubber = cfg.Scrubber
	}

	primaryKey := resolveProfileAPIKey(profile, cfg.APIKeys, cfg.FallbackSecrets)
	primaryLLM, err := buildModelWithOptions(ctx, profile, primaryKey, cfg.HTTPClient, cfg.Airgapped, gcpAuth, cfg.Scrubber)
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
			fbKey := resolveProfileAPIKey(fbProf, cfg.APIKeys, cfg.FallbackSecrets)
			if fb, fbErr := buildModelWithOptions(ctx, fbProf, fbKey, cfg.HTTPClient, cfg.Airgapped, gcpAuth, cfg.Scrubber); fbErr == nil {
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

	localExecTS, err := newLocalExecToolset(localExecToolsetOptions{
		cfg:            cfg.LocalExecConfig,
		gcpCfg:         cfg.MCPConfig.GCP,
		airgapped:      cfg.Airgapped,
		kubeconfigPath: cfg.KubeconfigPath,
		gcpAuth:        gcpAuth,
		deps:           deps,
		lookPathFn:     cfg.localExecLookPath,
	})
	if err != nil {
		return nil, fmt.Errorf("initialize local exec toolset: %w", err)
	}
	guard.setLocalExec(localExecTS)

	if mcpBuilder == nil {
		mcpBuilder = buildMCPToolsets
	}
	mcpBuilt := mcpBuilder(cfg, profile)
	var gcpTS *gcpMCPToolset
	if !cfg.Airgapped && normalizeGCPMCPMode(cfg.MCPConfig.GCP.Mode) != config.GCPMCPModeDisabled {
		gcpTS = newGCPMCPToolset(gcpMCPToolsetOptions{
			cfg:               cfg.MCPConfig.GCP,
			airgapped:         cfg.Airgapped,
			httpClient:        cfg.HTTPClient,
			deps:              deps,
			auth:              gcpAuth,
			endpointOverrides: cfg.gcpEndpointOverrides,
		})
		mcpBuilt.toolsets = append(mcpBuilt.toolsets, gcpTS)
	}
	closeOnErr := true
	defer func() {
		if closeOnErr {
			_ = closeMCPToolsets(mcpBuilt.closers)
			if gcpTS != nil {
				_ = gcpTS.Close()
			}
		}
	}()

	skillTS, skillInfos, skillWarns, err := NewSkillsToolsetWithReport(ctx, SkillsOptions{
		UserSkillsDir:      cfg.UserSkillsDir,
		EnableDevKnowledge: mcpBuilt.hasDevKnowledge,
		Scrubber:           cfg.Scrubber,
	})
	if err != nil {
		return nil, fmt.Errorf("initialize skilltoolset: %w", err)
	}
	skillNames := make([]string, 0, len(skillInfos))
	for _, info := range skillInfos {
		skillNames = append(skillNames, info.Name)
	}

	hasSearch := false
	if searchTool, sErr := buildGoogleSearchTool(ctx, cfg, profile, combinedLLM, cfg.Scrubber); sErr == nil && searchTool != nil {
		tools = append(tools, searchTool)
		hasSearch = true
	}
	toolsets := []tool.Toolset{patchTS, localExecTS, skillTS}
	toolsets = append(toolsets, mcpBuilt.toolsets...)

	var genCfg *genai.GenerateContentConfig
	if profile.Provider == engine.ProviderGemini || profile.Provider == engine.ProviderVertex {
		genCfg = &genai.GenerateContentConfig{
			ThinkingConfig: &genai.ThinkingConfig{IncludeThoughts: true},
		}
	}

	rt.session = sc
	rt.gcpToolset = gcpTS
	rt.baseInstruction = buildAgentInstruction(mcpBuilt.hasDevKnowledge, mcpBuilt.userHints, hasSearch)

	ag, err := llmagent.New(llmagent.Config{
		Name:                  "kais_sre_agent",
		Description:           "Kopilot Kubernetes SRE & Cloud assistant backed by structured cluster tools, Google Search, Developer Knowledge MCP, and SKILL.md runbooks.",
		Model:                 combinedLLM,
		GenerateContentConfig: genCfg,
		InstructionProvider:   rt.buildDynamicInstruction,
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

	sessSvc := cfg.SessionService
	if sessSvc == nil {
		var sErr error
		sessSvc, sErr = NewJSONLSessionService(cfg.SessionDir, cfg.Scrubber)
		if sErr != nil {
			return nil, fmt.Errorf("create JSONLSessionService: %w", sErr)
		}
	}

	r, err := runner.New(runner.Config{
		AppName:           "kais",
		Agent:             ag,
		SessionService:    sessSvc,
		AutoCreateSession: true,
		Compaction: &compaction.Config{
			TokenThreshold:     compactionTokenThreshold,
			EventRetentionSize: compactionEventRetentionSize,
			Summarizer:         newScrubbingSummarizer(combinedLLM, cfg.Scrubber),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("create ADK runner: %w", err)
	}

	var allStartupWarns []string
	for _, w := range mcpBuilt.startupWarnings {
		allStartupWarns = appendUniqueString(allStartupWarns, w)
	}
	for _, w := range skillWarns {
		allStartupWarns = appendUniqueString(allStartupWarns, w)
	}

	rt.runner = r
	rt.sessSvc = sessSvc
	rt.guard = guard
	rt.hitl = hitl
	rt.skillNames = skillNames
	rt.skillInfos = skillInfos
	rt.mcpClosers = mcpBuilt.closers
	rt.startupWarnings = allStartupWarns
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

	ws := req.Workspace
	if ws.ClusterContext == "" {
		ws.ClusterContext = startCtx
	}
	if ws.PolicyMode == "" && r.cfg.PolicyGate != nil {
		ws.PolicyMode = r.cfg.PolicyGate.EffectiveMode(startCtx)
	}
	runCtx := context.WithValue(ctx, workspaceCtxKey{}, ws)

	prompt := buildUserMessage(req, r.cfg.Scrubber)
	msg := genai.NewContentFromText(prompt, genai.RoleUser)

	var thoughts, narrative strings.Builder
	var stepThoughtStreamed, stepTextStreamed strings.Builder
	var turnWarnings []string
	streamedAnyText := false
	limitHit := false
	runCfg := adkagent.RunConfig{
		MaxLLMCalls:   maxLLMCallsPerTurn,
		StreamingMode: adkagent.StreamingModeSSE,
	}
	for ev, err := range r.runner.Run(runCtx, "sre", sessionID, msg, runCfg) {
		if err != nil {
			if errors.Is(err, adkagent.ErrLLMCallsLimitExceeded) {
				limitHit = true
				break
			}
			if errors.Is(err, compaction.ErrCompaction) {
				turnWarnings = appendUniqueString(turnWarnings, scrubTextFull("session compaction skipped: "+err.Error(), r.cfg.Scrubber))
				continue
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
					if stepTextStreamed.Len() == 0 && streamedAnyText && onDelta != nil {
						onDelta(engine.StreamDelta{Text: "\n\n"})
					}
					stepTextStreamed.WriteString(clean)
					streamedAnyText = true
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
			if narrative.Len() > 0 && !strings.HasSuffix(narrative.String(), "\n\n") {
				narrative.WriteString("\n\n")
			}
			narrative.WriteString(textStep)
		}
		if onDelta != nil && evText.Len() > 0 {
			emitUnstreamedDelta(evText.String(), stepTextStreamed.String(), func(s string) {
				if stepTextStreamed.Len() == 0 && streamedAnyText {
					onDelta(engine.StreamDelta{Text: "\n\n"})
				}
				streamedAnyText = true
				onDelta(engine.StreamDelta{Text: s})
			})
		}
		stepTextStreamed.Reset()
	}
	if onDelta != nil {
		onDelta(engine.StreamDelta{Done: true})
	}

	captured, autoSwitch, suggestedChips := r.session.takeCaptured()
	text := strings.TrimSpace(narrative.String())
	if limitHit && text == "" {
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
		autoSwitch = true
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
			switch engine.NormalizeConfirmationKind(pending.Kind) {
			case engine.ConfirmKindLocalCommand:
				text = scrubTextFull(fmt.Sprintf("Local command confirmation ready for `%s` in %s (timeout %ds). Awaiting explicit human confirmation.", pending.CommandPreview, pending.Context, pending.TimeoutSeconds), r.cfg.Scrubber)
			case engine.ConfirmKindMCPCall:
				text = scrubTextFull(fmt.Sprintf("GCP MCP confirmation ready for %s/%s (project %s) in %s. Awaiting explicit human confirmation.", pending.MCPServer, pending.MCPTool, pending.GCPProject, pending.Context), r.cfg.Scrubber)
			default:
				text = scrubTextFull(fmt.Sprintf("Dry-run preview ready for %s in %s (RV %s). Awaiting explicit human confirmation.", pending.Target.FQN(), pending.Context, pending.ResourceVersion), r.cfg.Scrubber)
			}
		}
	}
	if captured != nil && captured.Kind == engine.ViewDiffConfirmation {
		autoSwitch = true
	}

	allWarnings := r.MCPWarnings()
	for _, w := range turnWarnings {
		allWarnings = appendUniqueString(allWarnings, w)
	}

	return &engine.DeepAnalysisResult{
		Thoughts:            strings.TrimSpace(thoughts.String()),
		Narrative:           text,
		Provider:            r.activeProfile.Provider,
		Model:               r.activeProfile.Model,
		UsedSkills:          r.guard.UsedSkills(),
		LoadedSkills:        append([]string(nil), r.skillNames...),
		ToolCalls:           r.guard.ToolCalls(),
		SuggestedChips:      suggestedChips,
		OutboundPayload:     r.guard.LastOutboundPayload(),
		AuditID:             auditID,
		CapturedView:        captured,
		AutoSwitchCanvas:    autoSwitch,
		ActiveContext:       activeCtx,
		ActivePolicy:        activePolicy,
		Warnings:            allWarnings,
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
	if r.gcpToolset != nil {
		closers = append(closers, r.gcpToolset)
	}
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

// ListSkills returns metadata for all loaded Kopilot skills (implementing engine.SkillCatalogProvider).
func (r *Runtime) ListSkills() []engine.SkillInfo {
	if r == nil || len(r.skillInfos) == 0 {
		return nil
	}
	out := make([]engine.SkillInfo, len(r.skillInfos))
	copy(out, r.skillInfos)
	return out
}

// ListSessions implements engine.SessionCatalogProvider.
func (r *Runtime) ListSessions(ctx context.Context, activeSessionID string) ([]engine.SessionInfo, error) {
	if r == nil || r.sessSvc == nil {
		return nil, nil
	}
	return r.sessSvc.ListSessions(ctx, activeSessionID)
}

// LoadSessionHistory implements engine.SessionCatalogProvider.
func (r *Runtime) LoadSessionHistory(ctx context.Context, sessionID string, maxMessages int) ([]engine.SessionMessage, error) {
	if r == nil || r.sessSvc == nil {
		return nil, nil
	}
	return r.sessSvc.LoadSessionHistory(ctx, sessionID, maxMessages)
}

// StartupWarnings returns scrubbed startup warnings for explicit user mcp.servers[] and user skill issues.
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
	if r.gcpToolset != nil {
		for _, w := range r.gcpToolset.Warnings() {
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

// CheckModels probes every configured model profile in AIConfig for authenticated health and airgap compliance.
func (r *Runtime) CheckModels(ctx context.Context) ([]engine.ModelHealth, error) {
	return CheckConfiguredModelsWithSecrets(ctx, r.cfg.AIConfig, r.cfg.Airgapped, r.cfg.APIKeys, r.cfg.FallbackSecrets, r.cfg.HTTPClient), nil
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
		if strings.TrimSpace(p.Name) == "" {
			p.Name = name
		}
		ep := resolveDefaultEndpoint(p)
		airOK := !airgapped || airgapCheck(p) == nil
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
		return openAICompatDefaultEndpoint(p)
	case engine.ProviderVertex:
		loc := strings.ToLower(strings.TrimSpace(p.Location))
		if loc == "" || loc == "global" {
			return "https://aiplatform.googleapis.com"
		}
		if loc == "us" || loc == "eu" {
			return fmt.Sprintf("https://aiplatform.%s.rep.googleapis.com", loc)
		}
		if !IsValidVertexLocation(loc) {
			return ""
		}
		return fmt.Sprintf("https://%s-aiplatform.googleapis.com", loc)
	default:
		return ""
	}
}

// CheckConfiguredModels inspects all profiles in aiCfg without requiring an initialized ADK Runtime.
func CheckConfiguredModels(ctx context.Context, aiCfg config.AIConfig, airgapped bool, httpClient *http.Client) []engine.ModelHealth {
	return CheckConfiguredModelsWithSecrets(ctx, aiCfg, airgapped, nil, nil, httpClient)
}

// CheckConfiguredModelsWithKeys probes all profiles in aiCfg using per-provider header authentication,
// optional apiKeys overrides, redirect refusal, and dial-time metadata/airgap IP guards.
func CheckConfiguredModelsWithKeys(ctx context.Context, aiCfg config.AIConfig, airgapped bool, apiKeys map[string]string, httpClient *http.Client) []engine.ModelHealth {
	return CheckConfiguredModelsWithSecrets(ctx, aiCfg, airgapped, apiKeys, nil, httpClient)
}

// CheckConfiguredModelsWithSecrets probes all profiles in aiCfg using strict secret precedence
// (apiKeys > os.Getenv > fallbackSecrets), Vertex AI ADC auth, redirect refusal, and dial-time SSRF/airgap guards.
func CheckConfiguredModelsWithSecrets(
	ctx context.Context,
	aiCfg config.AIConfig,
	airgapped bool,
	apiKeys map[string]string,
	fallbackSecrets map[string]string,
	httpClient *http.Client,
) []engine.ModelHealth {
	if ctx == nil {
		ctx = context.Background()
	}
	scrubber := newProbeScrubber(apiKeys, fallbackSecrets)
	names := make([]string, 0, len(aiCfg.Profiles))
	for name := range aiCfg.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)

	results := make([]engine.ModelHealth, 0, len(names))
	for _, name := range names {
		p := aiCfg.Profiles[name]
		if strings.TrimSpace(p.Name) == "" {
			p.Name = name
		}
		results = append(results, probeConfiguredProfile(ctx, p, airgapped, apiKeys, fallbackSecrets, httpClient, scrubber))
	}
	return results
}

// ProbeModelProfileWithSecrets probes a single ModelProfile with strict secret precedence
// (apiKeys > os.Getenv > fallbackSecrets), 3s timeout, no redirects, dial-time SSRF/airgap guard, and scrubbed errors.
func ProbeModelProfileWithSecrets(
	ctx context.Context,
	profile engine.ModelProfile,
	airgapped bool,
	apiKeys map[string]string,
	fallbackSecrets map[string]string,
	httpClient *http.Client,
) engine.ModelHealth {
	if ctx == nil {
		ctx = context.Background()
	}
	scrubber := newProbeScrubber(apiKeys, fallbackSecrets)
	return probeConfiguredProfile(ctx, profile, airgapped, apiKeys, fallbackSecrets, httpClient, scrubber)
}

func newProbeScrubber(apiKeys, fallbackSecrets map[string]string) *redact.Scrubber {
	scrubber := redact.DefaultScrubber()
	scrubber.RegisterStaticSecrets(apiKeys)
	scrubber.RegisterStaticSecrets(fallbackSecrets)
	return scrubber
}

func probeConfiguredProfile(
	ctx context.Context,
	p engine.ModelProfile,
	airgapped bool,
	apiKeys map[string]string,
	fallbackSecrets map[string]string,
	httpClient *http.Client,
	scrubber *redact.Scrubber,
) engine.ModelHealth {
	ep := resolveDefaultEndpoint(p)
	airOK := !airgapped || airgapCheck(p) == nil
	mh := engine.ModelHealth{
		Profile:          p.Name,
		Provider:         p.Provider,
		Model:            p.Model,
		Endpoint:         sanitizeEndpointURL(ep),
		AirgappedAllowed: airOK,
	}
	if !airOK {
		mh.Healthy = false
		mh.Message = "blocked by --airgapped policy"
		return mh
	}
	apiKey := resolveProfileAPIKey(p, apiKeys, fallbackSecrets)
	ok, lat, msg := probeModelProfileWithOptions(ctx, httpClient, p, apiKey, airgapped, nil, scrubber)
	mh.Healthy = ok
	mh.LatencyMs = lat
	mh.Message = msg
	return mh
}

func buildUserMessage(req engine.DeepAnalysisRequest, scrubber *redact.Scrubber) string {
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	query := scrubTextFull(strings.TrimSpace(req.Query), scrubber)
	if req.Turn0Perf == nil && req.Turn0Health == nil && req.Turn0Graph == nil {
		return query
	}
	var b strings.Builder
	b.WriteString(query)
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
	if rep.AcceleratorSignals != nil {
		cp.AcceleratorSignals = engine.CloneAcceleratorSignals(rep.AcceleratorSignals)
	}
	if len(rep.AILogSignals) > 0 {
		cp.AILogSignals = append([]engine.AILogSignal(nil), rep.AILogSignals...)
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
