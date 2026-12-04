package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"strings"
	"sync/atomic"

	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/gemini"
	"google.golang.org/genai"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// ErrMissingAPIKey indicates a non-local System 2 model profile lacks a required API key.
var ErrMissingAPIKey = errors.New("missing API key for non-local model profile")

func defaultAPIKeyEnv(provider string) string {
	switch provider {
	case engine.ProviderGemini, engine.ProviderGeminiDecision:
		return "GEMINI_API_KEY"
	case engine.ProviderAnthropic:
		return "ANTHROPIC_API_KEY"
	case engine.ProviderOpenAICompat:
		return "OPENAI_API_KEY"
	default:
		return "API_KEY"
	}
}

// BuildModel constructs an ADK-Go v2 model.LLM adapter for Gemini (via ADK model/gemini),
// Anthropic Messages API, or OpenAI-compatible Chat Completions (Ollama/vLLM/OpenAI).
// Non-local endpoints require an API key; the "ollama" placeholder key is local-only.
func BuildModel(ctx context.Context, profile engine.ModelProfile, apiKey string, httpClient *http.Client) (model.LLM, error) {
	if strings.TrimSpace(profile.Model) == "" {
		return nil, fmt.Errorf("profile %q has empty model", profile.Name)
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	missingKey := func(endpoint string) error {
		envName := strings.TrimSpace(profile.APIKeyEnv)
		if envName == "" {
			envName = defaultAPIKeyEnv(profile.Provider)
		}
		return fmt.Errorf("%w: profile %q requires an API key for non-local endpoint %q (set %s or apiKeyEnv in kais.yaml)",
			ErrMissingAPIKey, profile.Name, sanitizeEndpointURL(endpoint), envName)
	}
	switch profile.Provider {
	case engine.ProviderGemini:
		if apiKey == "" && !isLocalURL(profile.BaseURL) {
			return nil, missingKey(resolveDefaultEndpoint(profile))
		}
		cfg := &genai.ClientConfig{APIKey: apiKey, Backend: genai.BackendGeminiAPI, HTTPClient: httpClient}
		if profile.BaseURL != "" {
			cfg.HTTPOptions = genai.HTTPOptions{BaseURL: profile.BaseURL}
		}
		return gemini.NewModel(ctx, profile.Model, cfg)

	case engine.ProviderAnthropic:
		base := strings.TrimRight(profile.BaseURL, "/")
		if base == "" {
			base = "https://api.anthropic.com"
		}
		if apiKey == "" && !isLocalURL(base) {
			return nil, missingKey(base)
		}
		return &anthropicHTTPModel{modelName: profile.Model, baseURL: base, apiKey: apiKey, client: httpClient}, nil

	case engine.ProviderOpenAICompat:
		base := strings.TrimRight(profile.BaseURL, "/")
		if base == "" {
			base = "http://127.0.0.1:11434/v1"
		}
		if apiKey == "" {
			if !isLocalURL(base) {
				return nil, missingKey(base)
			}
			apiKey = "ollama"
		}
		return &openaiCompatHTTPModel{modelName: profile.Model, baseURL: base, apiKey: apiKey, client: httpClient}, nil

	default:
		return nil, fmt.Errorf("unsupported System 2 model provider %q on profile %q", profile.Provider, profile.Name)
	}
}

// ---------------------------------------------------------------------------
// Shared tool-declaration and call-ID helpers
// ---------------------------------------------------------------------------

func functionDeclarations(cfg *genai.GenerateContentConfig) []*genai.FunctionDeclaration {
	if cfg == nil {
		return nil
	}
	var out []*genai.FunctionDeclaration
	for _, t := range cfg.Tools {
		if t == nil {
			continue
		}
		for _, fd := range t.FunctionDeclarations {
			if fd != nil && fd.Name != "" {
				out = append(out, fd)
			}
		}
	}
	return out
}

// functionParamsSchema converts ADK/genai parameter schemas into a lowercase JSON Schema object,
// always carrying "type":"object" and "properties" (empty for parameterless tools).
func functionParamsSchema(fd *genai.FunctionDeclaration) map[string]any {
	var schema map[string]any
	var src any
	switch {
	case fd.ParametersJsonSchema != nil:
		src = fd.ParametersJsonSchema
	case fd.Parameters != nil:
		src = fd.Parameters
	}
	if src != nil {
		if b, err := json.Marshal(src); err == nil {
			_ = json.Unmarshal(b, &schema)
		}
	}
	if schema == nil {
		schema = map[string]any{}
	}
	lowercaseSchemaTypes(schema)
	if _, ok := schema["type"]; !ok {
		schema["type"] = "object"
	}
	if props, ok := schema["properties"].(map[string]any); !ok || props == nil {
		schema["properties"] = map[string]any{}
	}
	return schema
}

func lowercaseSchemaTypes(v any) {
	switch tv := v.(type) {
	case map[string]any:
		for k, val := range tv {
			if k == "type" {
				switch t := val.(type) {
				case string:
					tv[k] = strings.ToLower(t)
					continue
				case []any:
					for i, item := range t {
						if s, ok := item.(string); ok {
							t[i] = strings.ToLower(s)
						}
					}
					continue
				}
			}
			lowercaseSchemaTypes(val)
		}
	case []any:
		for _, item := range tv {
			lowercaseSchemaTypes(item)
		}
	}
}

// callIDPairer synthesizes stable non-"adk-" IDs for function calls whose IDs were stripped
// by ADK (or omitted by the provider) and pairs each function response with its call in order.
type callIDPairer struct {
	n       int
	pending []pendingCall
}

type pendingCall struct{ name, id string }

func (p *callIDPairer) next() string {
	p.n++
	return fmt.Sprintf("call_%d", p.n)
}

func (p *callIDPairer) forCall(id, name string) string {
	if id == "" {
		id = p.next()
	}
	p.pending = append(p.pending, pendingCall{name: name, id: id})
	return id
}

func (p *callIDPairer) forResponse(id, name string) string {
	if id != "" {
		for i, pc := range p.pending {
			if pc.id == id {
				p.pending = append(p.pending[:i], p.pending[i+1:]...)
				break
			}
		}
		return id
	}
	for i, pc := range p.pending {
		if pc.name == name {
			p.pending = append(p.pending[:i], p.pending[i+1:]...)
			return pc.id
		}
	}
	if len(p.pending) > 0 {
		pc := p.pending[0]
		p.pending = p.pending[1:]
		return pc.id
	}
	return p.next()
}

var responseCallSeq atomic.Int64

func synthesizeResponseCallID() string {
	return fmt.Sprintf("call_r%d", responseCallSeq.Add(1))
}

func nonNilArgs(args map[string]any) map[string]any {
	if args == nil {
		return map[string]any{}
	}
	return args
}

func systemText(cfg *genai.GenerateContentConfig) string {
	if cfg == nil || cfg.SystemInstruction == nil {
		return ""
	}
	var sys strings.Builder
	for _, p := range cfg.SystemInstruction.Parts {
		if p != nil && p.Text != "" {
			sys.WriteString(p.Text)
		}
	}
	return sys.String()
}

// ---------------------------------------------------------------------------
// Anthropic Messages API
// ---------------------------------------------------------------------------

// anthropicHTTPModel implements ADK model.LLM over Anthropic's Messages API without AWS/Azure SDK bloat.
type anthropicHTTPModel struct {
	modelName string
	baseURL   string
	apiKey    string
	client    *http.Client
}

func (m *anthropicHTTPModel) Name() string { return m.modelName }

func (m *anthropicHTTPModel) buildPayload(req *model.LLMRequest) map[string]any {
	pairer := &callIDPairer{}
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
					"id":    pairer.forCall(p.FunctionCall.ID, p.FunctionCall.Name),
					"name":  p.FunctionCall.Name,
					"input": nonNilArgs(p.FunctionCall.Args),
				})
			case p.FunctionResponse != nil:
				b, _ := json.Marshal(p.FunctionResponse.Response)
				blocks = append(blocks, map[string]any{
					"type":        "tool_result",
					"tool_use_id": pairer.forResponse(p.FunctionResponse.ID, p.FunctionResponse.Name),
					"content":     string(b),
				})
			}
		}
		if len(blocks) > 0 {
			msgs = append(msgs, map[string]any{"role": role, "content": blocks})
		}
	}

	payload := map[string]any{"model": m.modelName, "max_tokens": 4096, "messages": msgs}
	if sys := systemText(req.Config); sys != "" {
		payload["system"] = sys
	}
	if decls := functionDeclarations(req.Config); len(decls) > 0 {
		tools := make([]map[string]any, 0, len(decls))
		for _, fd := range decls {
			tools = append(tools, map[string]any{
				"name":         fd.Name,
				"description":  fd.Description,
				"input_schema": functionParamsSchema(fd),
			})
		}
		payload["tools"] = tools
	}
	return payload
}

func (m *anthropicHTTPModel) GenerateContent(ctx context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		body, err := json.Marshal(m.buildPayload(req))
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
				id := blk.ID
				if id == "" {
					id = synthesizeResponseCallID()
				}
				parts = append(parts, &genai.Part{FunctionCall: &genai.FunctionCall{ID: id, Name: blk.Name, Args: nonNilArgs(blk.Input)}})
			}
		}
		yield(&model.LLMResponse{
			Content:      &genai.Content{Role: genai.RoleModel, Parts: parts},
			TurnComplete: true,
			FinishReason: genai.FinishReasonStop,
		}, nil)
	}
}

// ---------------------------------------------------------------------------
// OpenAI-compatible Chat Completions (Ollama / vLLM / OpenAI)
// ---------------------------------------------------------------------------

// openaiCompatHTTPModel implements ADK model.LLM over OpenAI-compatible Chat Completions.
type openaiCompatHTTPModel struct {
	modelName string
	baseURL   string
	apiKey    string
	client    *http.Client
}

func (m *openaiCompatHTTPModel) Name() string { return m.modelName }

func (m *openaiCompatHTTPModel) buildPayload(req *model.LLMRequest) map[string]any {
	pairer := &callIDPairer{}
	msgs := make([]map[string]any, 0, len(req.Contents)+1)
	if sys := systemText(req.Config); sys != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": sys})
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
		var toolCalls []map[string]any
		var toolMsgs []map[string]any
		for _, p := range c.Parts {
			if p == nil {
				continue
			}
			switch {
			case p.Text != "":
				text.WriteString(p.Text)
			case p.FunctionCall != nil:
				args, _ := json.Marshal(nonNilArgs(p.FunctionCall.Args))
				toolCalls = append(toolCalls, map[string]any{
					"id":   pairer.forCall(p.FunctionCall.ID, p.FunctionCall.Name),
					"type": "function",
					"function": map[string]any{
						"name":      p.FunctionCall.Name,
						"arguments": string(args),
					},
				})
			case p.FunctionResponse != nil:
				b, _ := json.Marshal(p.FunctionResponse.Response)
				toolMsgs = append(toolMsgs, map[string]any{
					"role":         "tool",
					"tool_call_id": pairer.forResponse(p.FunctionResponse.ID, p.FunctionResponse.Name),
					"content":      string(b),
				})
			}
		}
		switch {
		case len(toolCalls) > 0:
			msg := map[string]any{"role": "assistant", "tool_calls": toolCalls, "content": nil}
			if text.Len() > 0 {
				msg["content"] = text.String()
			}
			msgs = append(msgs, msg)
		case text.Len() > 0:
			msgs = append(msgs, map[string]any{"role": role, "content": text.String()})
		}
		msgs = append(msgs, toolMsgs...)
	}

	payload := map[string]any{"model": m.modelName, "messages": msgs}
	if decls := functionDeclarations(req.Config); len(decls) > 0 {
		tools := make([]map[string]any, 0, len(decls))
		for _, fd := range decls {
			tools = append(tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        fd.Name,
					"description": fd.Description,
					"parameters":  functionParamsSchema(fd),
				},
			})
		}
		payload["tools"] = tools
	}
	return payload
}

func (m *openaiCompatHTTPModel) GenerateContent(ctx context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		body, err := json.Marshal(m.buildPayload(req))
		if err != nil {
			yield(nil, err)
			return
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, m.baseURL+"/chat/completions", bytes.NewReader(body))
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
				if raw := strings.TrimSpace(tc.Function.Arguments); raw != "" {
					if err := json.Unmarshal([]byte(raw), &args); err != nil {
						yield(nil, fmt.Errorf("openai-compat tool call %q returned malformed JSON arguments: %w", tc.Function.Name, err))
						return
					}
				}
				id := tc.ID
				if id == "" {
					id = synthesizeResponseCallID()
				}
				parts = append(parts, &genai.Part{FunctionCall: &genai.FunctionCall{ID: id, Name: tc.Function.Name, Args: args}})
			}
		}
		yield(&model.LLMResponse{
			Content:      &genai.Content{Role: genai.RoleModel, Parts: parts},
			TurnComplete: true,
			FinishReason: genai.FinishReasonStop,
		}, nil)
	}
}

// ---------------------------------------------------------------------------
// Fallback decorator
// ---------------------------------------------------------------------------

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
