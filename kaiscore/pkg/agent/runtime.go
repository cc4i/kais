package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	adkagent "google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/genai"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// RuntimeConfig configures the encapsulated ADK-Go v2 System 2 SRE agent.
type RuntimeConfig struct {
	AIConfig       config.AIConfig
	Airgapped      bool
	APIKeys        map[string]string
	Reader         engine.ClusterReader
	PolicyGate     *policy.Gate
	Scrubber       *redact.Scrubber
	ClusterContext string
	SessionDir     string
	UserSkillsDir  string
	HTTPClient     *http.Client
}

// Runtime implements engine.DeepAgent on top of encapsulated ADK-Go v2 primitives.
type Runtime struct {
	cfg           RuntimeConfig
	activeProfile engine.ModelProfile
	llm           model.LLM
	runner        *runner.Runner
	guard         *CallbackGuard
	skillNames    []string
}

// NewRuntime wires ADK-Go v2 (model.LLM + fallback, functiontool, skilltoolset,
// BeforeModel/BeforeTool/AfterTool callbacks, and redacted JSONLSessionService).
func NewRuntime(ctx context.Context, cfg RuntimeConfig) (*Runtime, error) {
	if cfg.Scrubber == nil {
		cfg.Scrubber = redact.DefaultScrubber()
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}

	profileName := cfg.AIConfig.System2Profile
	if profileName == "" {
		profileName = cfg.AIConfig.DefaultProfile
	}
	profile, ok := cfg.AIConfig.Profiles[profileName]
	if !ok {
		return nil, fmt.Errorf("system2 profile %q not found in AI profiles", profileName)
	}

	primaryKey := resolveProfileAPIKey(profile, cfg.APIKeys)
	primaryLLM, err := BuildModel(ctx, profile, primaryKey, cfg.HTTPClient)
	if err != nil {
		return nil, fmt.Errorf("build primary model %q: %w", profile.Name, err)
	}

	var fallbackLLM model.LLM
	if profile.FallbackProfile != "" {
		if fbProf, exists := cfg.AIConfig.Profiles[profile.FallbackProfile]; exists {
			fbKey := resolveProfileAPIKey(fbProf, cfg.APIKeys)
			if fb, fbErr := BuildModel(ctx, fbProf, fbKey, cfg.HTTPClient); fbErr == nil {
				fallbackLLM = fb
			}
		}
	}
	combinedLLM := NewFallbackModel(primaryLLM, fallbackLLM)

	guard := NewCallbackGuard(cfg.Scrubber, cfg.PolicyGate, cfg.ClusterContext)
	tools, err := BuildTools(cfg.Reader, cfg.Scrubber, cfg.PolicyGate, cfg.ClusterContext)
	if err != nil {
		return nil, err
	}

	skillTS, skillNames, err := NewSkillsToolset(ctx, cfg.UserSkillsDir)
	if err != nil {
		return nil, fmt.Errorf("initialize skilltoolset: %w", err)
	}

	ag, err := llmagent.New(llmagent.Config{
		Name:        "kais_sre_agent",
		Description: "Kubernetes SRE deep root-cause analyst using scrubbed Turn-0 evidence and embedded SKILL.md runbooks.",
		Model:       combinedLLM,
		Instruction: "You are kais, a concise Kubernetes SRE diagnostic agent. Ground every finding in Turn-0 cluster health, deep signals, blast-radius graph, and SRE runbooks. Never invent metrics or leak secrets.",
		Tools:       tools,
		Toolsets:    []tool.Toolset{skillTS},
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

	return &Runtime{
		cfg:           cfg,
		activeProfile: profile,
		llm:           combinedLLM,
		runner:        r,
		guard:         guard,
		skillNames:    skillNames,
	}, nil
}

// Analyze runs System 2 ADK reasoning seeded with redacted Turn-0 evidence and streams text deltas.
func (r *Runtime) Analyze(ctx context.Context, req engine.DeepAnalysisRequest, onDelta func(engine.StreamDelta)) (*engine.DeepAnalysisResult, error) {
	r.guard.ResetToolCalls()

	sessionID := req.Workspace.SessionID
	if sessionID == "" {
		sessionID = fmt.Sprintf("sess-%d", time.Now().UTC().UnixNano())
	}

	prompt := buildGroundedPrompt(req, r.cfg.Scrubber)
	msg := genai.NewContentFromText(prompt, genai.RoleUser)

	var narrative strings.Builder
	for ev, err := range r.runner.Run(ctx, "sre", sessionID, msg, adkagent.RunConfig{
		MaxLLMCalls: 8,
	}) {
		if err != nil {
			return nil, err
		}
		if ev == nil || ev.Content == nil {
			continue
		}
		for _, part := range ev.Content.Parts {
			if part == nil {
				continue
			}
			if part.FunctionCall != nil && onDelta != nil {
				onDelta(engine.StreamDelta{ToolName: part.FunctionCall.Name})
			}
			if part.Text != "" && ev.Author != "user" {
				clean := r.cfg.Scrubber.ScrubText(part.Text)
				narrative.WriteString(clean)
				if onDelta != nil {
					onDelta(engine.StreamDelta{Text: clean})
				}
			}
		}
	}
	if onDelta != nil {
		onDelta(engine.StreamDelta{Done: true})
	}

	return &engine.DeepAnalysisResult{
		Narrative:       strings.TrimSpace(narrative.String()),
		Provider:        r.activeProfile.Provider,
		Model:           r.activeProfile.Model,
		UsedSkills:      append([]string(nil), r.skillNames...),
		ToolCalls:       r.guard.ToolCalls(),
		OutboundPayload: r.guard.LastOutboundPayload(),
	}, nil
}

// LastOutboundPayload returns the exact sanitized outbound payload captured by BeforeModelCallback.
func (r *Runtime) LastOutboundPayload() string {
	return r.guard.LastOutboundPayload()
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
			Endpoint:         ep,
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
			Endpoint:         ep,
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

func buildGroundedPrompt(req engine.DeepAnalysisRequest, scrubber *redact.Scrubber) string {
	var b strings.Builder
	b.WriteString("User Query: ")
	b.WriteString(scrubber.ScrubText(req.Query))
	b.WriteString("\nWorkspace: context=")
	b.WriteString(req.Workspace.ClusterContext)
	b.WriteString(" namespace=")
	b.WriteString(req.Workspace.Namespace)
	b.WriteString(" policy=")
	b.WriteString(string(req.Workspace.PolicyMode))

	if req.Turn0Perf != nil {
		if raw, err := json.Marshal(req.Turn0Perf); err == nil {
			b.WriteString("\nTurn-0 Performance Signals: ")
			b.WriteString(scrubber.ScrubText(string(raw)))
		}
	}
	if req.Turn0Health != nil {
		if raw, err := json.Marshal(req.Turn0Health); err == nil {
			b.WriteString("\nTurn-0 Health Report: ")
			b.WriteString(scrubber.ScrubText(string(raw)))
		}
	}
	if req.Turn0Graph != nil {
		if raw, err := json.Marshal(req.Turn0Graph); err == nil {
			b.WriteString("\nTurn-0 Blast Radius Graph: ")
			b.WriteString(scrubber.ScrubText(string(raw)))
		}
	}
	return b.String()
}

var _ engine.DeepAgent = (*Runtime)(nil)
