package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"net/http"
	"strings"

	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/gemini"
	"google.golang.org/genai"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// BuildModel constructs an ADK-Go v2 model.LLM adapter for Gemini (via ADK model/gemini),
// Anthropic Messages API, or OpenAI-compatible Chat Completions (Ollama/vLLM/OpenAI).
func BuildModel(ctx context.Context, profile engine.ModelProfile, apiKey string, httpClient *http.Client) (model.LLM, error) {
	if strings.TrimSpace(profile.Model) == "" {
		return nil, fmt.Errorf("profile %q has empty model", profile.Name)
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	switch profile.Provider {
	case engine.ProviderGemini:
		cfg := &genai.ClientConfig{
			APIKey:     apiKey,
			Backend:    genai.BackendGeminiAPI,
			HTTPClient: httpClient,
		}
		if profile.BaseURL != "" {
			cfg.HTTPOptions = genai.HTTPOptions{BaseURL: profile.BaseURL}
		}
		return gemini.NewModel(ctx, profile.Model, cfg)

	case engine.ProviderAnthropic:
		base := strings.TrimRight(profile.BaseURL, "/")
		if base == "" {
			base = "https://api.anthropic.com"
		}
		return &anthropicHTTPModel{
			modelName: profile.Model,
			baseURL:   base,
			apiKey:    apiKey,
			client:    httpClient,
		}, nil

	case engine.ProviderOpenAICompat:
		if apiKey == "" {
			apiKey = "ollama"
		}
		base := strings.TrimRight(profile.BaseURL, "/")
		if base == "" {
			base = "http://127.0.0.1:11434/v1"
		}
		return &openaiCompatHTTPModel{
			modelName: profile.Model,
			baseURL:   base,
			apiKey:    apiKey,
			client:    httpClient,
		}, nil

	default:
		return nil, fmt.Errorf("unsupported System 2 model provider %q on profile %q", profile.Provider, profile.Name)
	}
}

// anthropicHTTPModel implements ADK model.LLM over Anthropic's Messages API without AWS/Azure SDK bloat.
type anthropicHTTPModel struct {
	modelName string
	baseURL   string
	apiKey    string
	client    *http.Client
}

func (m *anthropicHTTPModel) Name() string { return m.modelName }

func (m *anthropicHTTPModel) GenerateContent(ctx context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		msgs := make([]map[string]any, 0, len(req.Contents))
		for _, c := range req.Contents {
			if c == nil {
				continue
			}
			role := "user"
			if c.Role == "model" || c.Role == "assistant" {
				role = "assistant"
			}
			blocks := make([]map[string]any, 0, len(c.Parts))
			for _, p := range c.Parts {
				if p == nil {
					continue
				}
				switch {
				case p.Text != "":
					blocks = append(blocks, map[string]any{"type": "text", "text": p.Text})
				case p.FunctionCall != nil:
					blocks = append(blocks, map[string]any{
						"type":  "tool_use",
						"id":    p.FunctionCall.ID,
						"name":  p.FunctionCall.Name,
						"input": p.FunctionCall.Args,
					})
				case p.FunctionResponse != nil:
					b, _ := json.Marshal(p.FunctionResponse.Response)
					blocks = append(blocks, map[string]any{
						"type":        "tool_result",
						"tool_use_id": p.FunctionResponse.ID,
						"content":     string(b),
					})
				}
			}
			if len(blocks) > 0 {
				msgs = append(msgs, map[string]any{"role": role, "content": blocks})
			}
		}

		payload := map[string]any{
			"model":      m.modelName,
			"max_tokens": 4096,
			"messages":   msgs,
		}
		if req.Config != nil && req.Config.SystemInstruction != nil {
			var sys strings.Builder
			for _, p := range req.Config.SystemInstruction.Parts {
				if p != nil && p.Text != "" {
					sys.WriteString(p.Text)
				}
			}
			if sys.Len() > 0 {
				payload["system"] = sys.String()
			}
		}

		body, err := json.Marshal(payload)
		if err != nil {
			yield(nil, err)
			return
		}
		endpoint := m.baseURL + "/v1/messages"
		if strings.HasSuffix(m.baseURL, "/v1") {
			endpoint = m.baseURL + "/messages"
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			yield(nil, err)
			return
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("anthropic-version", "2023-06-01")
		if m.apiKey != "" {
			httpReq.Header.Set("x-api-key", m.apiKey)
		}

		resp, err := m.client.Do(httpReq)
		if err != nil {
			yield(nil, err)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			rawErr, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			yield(nil, fmt.Errorf("anthropic HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rawErr))))
			return
		}

		var wire struct {
			Content []struct {
				Type  string         `json:"type"`
				Text  string         `json:"text"`
				ID    string         `json:"id"`
				Name  string         `json:"name"`
				Input map[string]any `json:"input"`
			} `json:"content"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&wire); err != nil {
			yield(nil, err)
			return
		}
		parts := make([]*genai.Part, 0, len(wire.Content))
		for _, blk := range wire.Content {
			switch blk.Type {
			case "text":
				parts = append(parts, genai.NewPartFromText(blk.Text))
			case "tool_use":
				parts = append(parts, &genai.Part{
					FunctionCall: &genai.FunctionCall{ID: blk.ID, Name: blk.Name, Args: blk.Input},
				})
			}
		}
		yield(&model.LLMResponse{
			Content:      &genai.Content{Role: genai.RoleModel, Parts: parts},
			TurnComplete: true,
			FinishReason: genai.FinishReasonStop,
		}, nil)
	}
}

// openaiCompatHTTPModel implements ADK model.LLM over OpenAI-compatible Chat Completions (Ollama/vLLM/OpenAI).
type openaiCompatHTTPModel struct {
	modelName string
	baseURL   string
	apiKey    string
	client    *http.Client
}

func (m *openaiCompatHTTPModel) Name() string { return m.modelName }

func (m *openaiCompatHTTPModel) GenerateContent(ctx context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		msgs := make([]map[string]any, 0, len(req.Contents)+1)
		if req.Config != nil && req.Config.SystemInstruction != nil {
			var sys strings.Builder
			for _, p := range req.Config.SystemInstruction.Parts {
				if p != nil && p.Text != "" {
					sys.WriteString(p.Text)
				}
			}
			if sys.Len() > 0 {
				msgs = append(msgs, map[string]any{"role": "system", "content": sys.String()})
			}
		}
		for _, c := range req.Contents {
			if c == nil {
				continue
			}
			role := "user"
			if c.Role == "model" || c.Role == "assistant" {
				role = "assistant"
			}
			var text strings.Builder
			for _, p := range c.Parts {
				if p == nil {
					continue
				}
				if p.Text != "" {
					text.WriteString(p.Text)
				} else if p.FunctionResponse != nil {
					b, _ := json.Marshal(p.FunctionResponse.Response)
					msgs = append(msgs, map[string]any{
						"role":         "tool",
						"tool_call_id": p.FunctionResponse.ID,
						"content":      string(b),
					})
				}
			}
			if text.Len() > 0 {
				msgs = append(msgs, map[string]any{"role": role, "content": text.String()})
			}
		}

		payload := map[string]any{
			"model":    m.modelName,
			"messages": msgs,
		}
		body, err := json.Marshal(payload)
		if err != nil {
			yield(nil, err)
			return
		}
		endpoint := m.baseURL + "/chat/completions"
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			yield(nil, err)
			return
		}
		httpReq.Header.Set("Content-Type", "application/json")
		if m.apiKey != "" {
			httpReq.Header.Set("Authorization", "Bearer "+m.apiKey)
		}

		resp, err := m.client.Do(httpReq)
		if err != nil {
			yield(nil, err)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			rawErr, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			yield(nil, fmt.Errorf("openai-compat HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rawErr))))
			return
		}

		var wire struct {
			Choices []struct {
				Message struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&wire); err != nil {
			yield(nil, err)
			return
		}

		var parts []*genai.Part
		if len(wire.Choices) > 0 {
			msg := wire.Choices[0].Message
			if msg.Content != "" {
				parts = append(parts, genai.NewPartFromText(msg.Content))
			}
			for _, tc := range msg.ToolCalls {
				args := map[string]any{}
				_ = json.Unmarshal([]byte(tc.Function.Arguments), &args)
				parts = append(parts, &genai.Part{
					FunctionCall: &genai.FunctionCall{ID: tc.ID, Name: tc.Function.Name, Args: args},
				})
			}
		}
		yield(&model.LLMResponse{
			Content:      &genai.Content{Role: genai.RoleModel, Parts: parts},
			TurnComplete: true,
			FinishReason: genai.FinishReasonStop,
		}, nil)
	}
}

// FallbackModel wraps a primary ADK model.LLM with automatic fallback on 404/429/529/overload errors.
type FallbackModel struct {
	primary  model.LLM
	fallback model.LLM
}

// NewFallbackModel decorates primary with fallback (if fallback is nil, returns primary directly).
func NewFallbackModel(primary, fallback model.LLM) model.LLM {
	if fallback == nil {
		return primary
	}
	return &FallbackModel{primary: primary, fallback: fallback}
}

// Name returns the primary model identifier.
func (f *FallbackModel) Name() string {
	return f.primary.Name()
}

// GenerateContent streams responses from primary and transparently switches to fallback
// when primary fails with 404/429/529 or transient quota/rate-limit errors before emitting output.
func (f *FallbackModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		emitted := false
		shouldFallback := false

		for resp, err := range f.primary.GenerateContent(ctx, req, stream) {
			if err != nil {
				if !emitted && isFallbackWorthy(err) {
					shouldFallback = true
					break
				}
				yield(nil, err)
				return
			}
			emitted = true
			if !yield(resp, nil) {
				return
			}
		}

		if shouldFallback && f.fallback != nil {
			for resp, err := range f.fallback.GenerateContent(ctx, req, stream) {
				if !yield(resp, err) {
					return
				}
			}
		}
	}
}

func isFallbackWorthy(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, token := range []string{"429", "529", "404", "rate limit", "too many requests", "overloaded", "quota", "not found"} {
		if strings.Contains(msg, token) {
			return true
		}
	}
	return false
}
