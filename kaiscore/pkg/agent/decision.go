// Package agent is the ONLY package in kais permitted to import
// google.golang.org/adk/v2 and google.golang.org/genai (Firewall Rule 3).
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/orchestrator"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

const defaultDecisionsEndpoint = "https://generativelanguage.googleapis.com/v1beta/models/gemini-decision-1:decide"

// DecisionConfig configures the System 1 decision router (gemini-decision-1 + offline fallback).
type DecisionConfig struct {
	Profile           engine.ModelProfile
	FallbackLocal     *engine.ModelProfile
	APIKey            string
	Airgapped         bool
	EscalateThreshold float64
	HTTPClient        *http.Client
	Scrubber          *redact.Scrubber
}

// DecisionRouter implements engine.DecisionRouter using zero-output-token Decisions API
// prefill routing with deterministic Tier-0 fallback offline.
type DecisionRouter struct {
	cfg DecisionConfig
}

// NewDecisionRouter creates a System 1 DecisionRouter.
func NewDecisionRouter(cfg DecisionConfig) *DecisionRouter {
	if cfg.EscalateThreshold <= 0 {
		cfg.EscalateThreshold = 0.60
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 4 * time.Second}
	}
	if cfg.Scrubber == nil {
		cfg.Scrubber = redact.DefaultScrubber()
	}
	return &DecisionRouter{cfg: cfg}
}

// Mode returns the primary routing mode configured for this router.
func (r *DecisionRouter) Mode() string {
	if r.cfg.Airgapped && !isLocalURL(r.cfg.Profile.BaseURL) {
		if r.cfg.FallbackLocal != nil {
			return "ollama-local"
		}
		return "deterministic-tier0"
	}
	if r.cfg.Profile.Provider == engine.ProviderGeminiDecision {
		return "gemini-decision"
	}
	if r.cfg.Profile.Provider != "" {
		return r.cfg.Profile.Provider
	}
	return "deterministic-tier0"
}

type decisionWireRequest struct {
	Model           string         `json:"model"`
	MaxOutputTokens int            `json:"maxOutputTokens"`
	Query           string         `json:"query"`
	Context         map[string]any `json:"context"`
	Choices         []string       `json:"choices"`
	Tools           []string       `json:"tools"`
}

type decisionWireResponse struct {
	ViewKind        string   `json:"viewKind"`
	ViewConfidence  float64  `json:"viewConfidence"`
	Tools           []string `json:"tools"`
	EscalateScore   float64  `json:"escalateScore"`
	MutationIntent  bool     `json:"mutationIntent"`
	SuggestedChipID []string `json:"suggestedChipID"`
}

// Route dispatches a single zero-output-token prefill decision request to gemini-decision-1,
// falling back cleanly to deterministic Tier-0 rules when offline or airgapped.
func (r *DecisionRouter) Route(ctx context.Context, req engine.DecisionRequest) (*engine.DecisionResult, error) {
	start := time.Now()
	thresh := req.EscalateThreshold
	if thresh <= 0 {
		thresh = r.cfg.EscalateThreshold
	}

	// Enforce --airgapped boundary before attempting any external network call.
	endpoint := strings.TrimSpace(r.cfg.Profile.BaseURL)
	if endpoint == "" {
		endpoint = defaultDecisionsEndpoint
	}
	if r.cfg.Airgapped && !isLocalURL(endpoint) {
		return orchestrator.DeterministicRoute(req), nil
	}

	apiKey := r.cfg.APIKey
	if apiKey == "" && r.cfg.Profile.APIKeyEnv != "" {
		apiKey = os.Getenv(r.cfg.Profile.APIKeyEnv)
	}
	if apiKey == "" && !isLocalURL(endpoint) {
		return orchestrator.DeterministicRoute(req), nil
	}

	modelName := r.cfg.Profile.Model
	if modelName == "" {
		modelName = "gemini-decision-1"
	}

	wireReq := decisionWireRequest{
		Model:           modelName,
		MaxOutputTokens: 0, // Zero output tokens: single prefill calibration pass.
		Query:           r.cfg.Scrubber.ScrubText(req.Query),
		Context: map[string]any{
			"clusterContext": req.Workspace.ClusterContext,
			"namespace":      req.Workspace.Namespace,
			"policyMode":     req.Workspace.PolicyMode,
			"activeView":     req.Workspace.ActiveView,
		},
		Choices: []string{
			string(engine.ViewDynamicTable),
			string(engine.ViewPerformanceCanvas),
			string(engine.ViewTopologyGraph),
			string(engine.ViewLogAnomaly),
			string(engine.ViewDiffConfirmation),
		},
		Tools: req.AvailableTools,
	}

	body, err := json.Marshal(wireReq)
	if err != nil {
		return orchestrator.DeterministicRoute(req), nil
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return orchestrator.DeterministicRoute(req), nil
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		httpReq.Header.Set("x-goog-api-key", apiKey)
	}

	resp, err := r.cfg.HTTPClient.Do(httpReq)
	if err != nil {
		return orchestrator.DeterministicRoute(req), nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return orchestrator.DeterministicRoute(req), nil
	}

	var wireResp decisionWireResponse
	if err := json.NewDecoder(resp.Body).Decode(&wireResp); err != nil {
		return orchestrator.DeterministicRoute(req), nil
	}

	vk := engine.ViewKind(wireResp.ViewKind)
	if !vk.Valid() {
		vk = engine.ViewDynamicTable
	}
	chips := selectChips(req, wireResp.SuggestedChipID)
	return &engine.DecisionResult{
		ViewKind:        vk,
		ViewConfidence:  wireResp.ViewConfidence,
		Tools:           wireResp.Tools,
		EscalateSystem2: wireResp.EscalateScore >= thresh,
		EscalateScore:   wireResp.EscalateScore,
		MutationIntent:  wireResp.MutationIntent,
		Chips:           chips,
		RouterMode:      "gemini-decision",
		LatencyMs:       time.Since(start).Milliseconds(),
	}, nil
}

func selectChips(req engine.DecisionRequest, ids []string) []engine.ActionChip {
	if len(req.CandidateChips) > 0 && len(ids) > 0 {
		byID := make(map[string]engine.ActionChip, len(req.CandidateChips))
		for _, c := range req.CandidateChips {
			byID[c.Hotkey] = c
		}
		var chosen []engine.ActionChip
		for _, id := range ids {
			if c, ok := byID[id]; ok && len(chosen) < 4 {
				chosen = append(chosen, c)
			}
		}
		if len(chosen) > 0 {
			return chosen
		}
	}
	return orchestrator.DeterministicRoute(req).Chips
}

func isLocalURL(raw string) bool {
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || strings.HasPrefix(h, "10.") || strings.HasPrefix(h, "192.168.") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal")
}

func resolveProfileAPIKey(profile engine.ModelProfile, overrides map[string]string) string {
	if overrides != nil {
		if k, ok := overrides[profile.Name]; ok && k != "" {
			return k
		}
	}
	if profile.APIKeyEnv != "" {
		if v := os.Getenv(profile.APIKeyEnv); v != "" {
			return v
		}
	}
	switch profile.Provider {
	case engine.ProviderGemini, engine.ProviderGeminiDecision:
		if v := os.Getenv("GEMINI_API_KEY"); v != "" {
			return v
		}
		return os.Getenv("GOOGLE_API_KEY")
	case engine.ProviderAnthropic:
		return os.Getenv("ANTHROPIC_API_KEY")
	case engine.ProviderOpenAICompat:
		if v := os.Getenv("OPENAI_API_KEY"); v != "" {
			return v
		}
		if isLocalURL(profile.BaseURL) {
			return "ollama"
		}
	}
	return ""
}

func checkEndpointReachable(ctx context.Context, client *http.Client, endpoint string) (bool, int64, string) {
	if endpoint == "" {
		return false, 0, "no endpoint URL configured"
	}
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, endpoint, nil)
	if err != nil {
		return false, 0, fmt.Sprintf("invalid endpoint URL: %v", err)
	}
	resp, err := client.Do(req)
	lat := time.Since(start).Milliseconds()
	if err != nil {
		return false, lat, err.Error()
	}
	_ = resp.Body.Close()
	// Any HTTP response (including 401/404/405 on HEAD) confirms network reachability to the host.
	return true, lat, fmt.Sprintf("HTTP %d", resp.StatusCode)
}
