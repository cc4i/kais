package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"cloud.google.com/go/auth/httptransport"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/gemini"
	"google.golang.org/genai"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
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

func openAICompatDefaultEndpoint(profile engine.ModelProfile) string {
	if profile.Name == "auto-openai" || strings.EqualFold(strings.TrimSpace(profile.APIKeyEnv), "OPENAI_API_KEY") {
		return config.DefaultOpenAIBaseURL
	}
	return config.DefaultOllamaBaseURL
}

// BuildModel constructs an ADK-Go v2 model.LLM adapter for Gemini (via ADK model/gemini),
// Vertex AI Gemini (via genai.BackendVertexAI + ADC), Anthropic Messages API, or
// OpenAI-compatible Chat Completions (Ollama/vLLM/OpenAI).
// Non-local endpoints require an API key (or GCP ADC for Vertex); the "ollama" placeholder key is local-only.
func BuildModel(ctx context.Context, profile engine.ModelProfile, apiKey string, httpClient *http.Client) (model.LLM, error) {
	return buildModelWithOptions(ctx, profile, apiKey, httpClient, false, nil, nil)
}

func buildModelWithOptions(
	ctx context.Context,
	profile engine.ModelProfile,
	apiKey string,
	httpClient *http.Client,
	airgapped bool,
	gcpAuth *gcpAuthProvider,
	scrubber *redact.Scrubber,
) (model.LLM, error) {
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

	case engine.ProviderVertex:
		if airgapped {
			return nil, airgapCheck(profile)
		}
		if gcpAuth == nil {
			gcpAuth = newGCPAuthProvider(gcpAuthOptions{
				airgapped:  airgapped,
				httpClient: httpClient,
				scrubber:   scrubber,
			})
		}
		project, err := resolveVertexProject(ctx, profile, gcpAuth)
		if err != nil {
			return nil, err
		}
		location := strings.TrimSpace(profile.Location)
		if location == "" {
			location = config.DefaultAutoVertexLocation
		}
		if !IsValidVertexLocation(location) {
			return nil, fmt.Errorf("vertex profile %q has invalid location %q", profile.Name, location)
		}
		creds := newVertexCredentialsFromProvider(gcpAuth)
		timeout := 30 * time.Second
		if httpClient.Timeout > 0 {
			timeout = httpClient.Timeout
		}
		authedClient := cloneGuardedHTTPClient(httpClient, airgapped, timeout)
		if err := httptransport.AddAuthorizationMiddleware(authedClient, creds); err != nil {
			return nil, fmt.Errorf("configure vertex auth middleware: %w", err)
		}
		cfg := &genai.ClientConfig{
			Backend:     genai.BackendVertexAI,
			Project:     project,
			Location:    location,
			Credentials: creds,
			HTTPClient:  authedClient,
			APIKey:      "",
		}
		if base := strings.TrimSpace(profile.BaseURL); base != "" {
			if err := validateRuntimeHTTPURL(base, airgapped); err != nil {
				return nil, err
			}
			cfg.HTTPOptions = genai.HTTPOptions{BaseURL: base}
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
			base = openAICompatDefaultEndpoint(profile)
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
	var parts []string
	for _, p := range cfg.SystemInstruction.Parts {
		if p != nil && !p.Thought && p.Text != "" {
			parts = append(parts, p.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

const maxSSELineBytes = 4 * 1024 * 1024

func isSSEContentType(ct string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(ct)), "text/event-stream")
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

func (m *anthropicHTTPModel) buildPayload(req *model.LLMRequest, stream bool) map[string]any {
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
			if p == nil || p.Thought {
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
		if len(blocks) == 0 {
			continue
		}
		// Coalesce consecutive same-role messages to prevent Anthropic HTTP 400 alternation errors.
		if n := len(msgs); n > 0 && msgs[n-1]["role"] == role {
			prevBlocks, _ := msgs[n-1]["content"].([]map[string]any)
			msgs[n-1]["content"] = append(prevBlocks, blocks...)
			continue
		}
		msgs = append(msgs, map[string]any{"role": role, "content": blocks})
	}

	payload := map[string]any{"model": m.modelName, "max_tokens": 4096, "messages": msgs}
	if stream {
		payload["stream"] = true
	}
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

func (m *anthropicHTTPModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		body, err := json.Marshal(m.buildPayload(req, stream))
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
		if stream {
			httpReq.Header.Set("Accept", "text/event-stream, application/json")
		}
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

		if stream && isSSEContentType(resp.Header.Get("Content-Type")) {
			stopCancel := context.AfterFunc(ctx, func() { _ = resp.Body.Close() })
			defer stopCancel()
			streamAnthropicSSE(ctx, resp.Body, yield)
			return
		}

		var wire struct {
			StopReason string `json:"stop_reason"`
			Content    []struct {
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
		finishReason := genai.FinishReasonStop
		if wire.StopReason == "max_tokens" {
			finishReason = genai.FinishReasonMaxTokens
		}
		yield(&model.LLMResponse{
			Content:      &genai.Content{Role: genai.RoleModel, Parts: parts},
			TurnComplete: true,
			FinishReason: finishReason,
		}, nil)
	}
}

func streamAnthropicSSE(ctx context.Context, body io.Reader, yield func(*model.LLMResponse, error) bool) {
	type anthBlock struct {
		blockType string
		id        string
		name      string
		text      strings.Builder
		inputJSON strings.Builder
	}
	blocks := make(map[int]*anthBlock)
	var blockOrder []int
	ensureBlock := func(idx int) *anthBlock {
		if b, ok := blocks[idx]; ok {
			return b
		}
		b := &anthBlock{}
		blocks[idx] = b
		blockOrder = append(blockOrder, idx)
		return b
	}

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), maxSSELineBytes)

	var eventType string
	var dataLines []string
	finishReason := genai.FinishReasonStop
	gotMessageStop := false

	flushEvent := func() (cont bool, err error) {
		if len(dataLines) == 0 {
			eventType = ""
			return true, nil
		}
		rawData := strings.TrimSpace(strings.Join(dataLines, "\n"))
		curEvent := eventType
		eventType = ""
		dataLines = nil
		if rawData == "" {
			return true, nil
		}
		var ev struct {
			Type         string `json:"type"`
			Index        int    `json:"index"`
			ContentBlock *struct {
				Type     string `json:"type"`
				ID       string `json:"id"`
				Name     string `json:"name"`
				Text     string `json:"text"`
				Thinking string `json:"thinking"`
			} `json:"content_block"`
			Delta *struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				PartialJSON string `json:"partial_json"`
				StopReason  string `json:"stop_reason"`
			} `json:"delta"`
			Error *struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if uErr := json.Unmarshal([]byte(rawData), &ev); uErr != nil {
			return false, fmt.Errorf("anthropic SSE decode: %w", uErr)
		}
		kind := ev.Type
		if kind == "" {
			kind = curEvent
		}
		switch kind {
		case "error":
			errType, errMsg := "error", rawData
			if ev.Error != nil {
				if ev.Error.Type != "" {
					errType = ev.Error.Type
				}
				if ev.Error.Message != "" {
					errMsg = ev.Error.Message
				}
			}
			return false, fmt.Errorf("anthropic SSE %s: %s", errType, errMsg)
		case "content_block_start":
			if ev.ContentBlock != nil {
				b := ensureBlock(ev.Index)
				b.blockType = ev.ContentBlock.Type
				b.id = ev.ContentBlock.ID
				b.name = ev.ContentBlock.Name
				if ev.ContentBlock.Text != "" {
					b.text.WriteString(ev.ContentBlock.Text)
					if !yield(&model.LLMResponse{
						Content: &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{genai.NewPartFromText(ev.ContentBlock.Text)}},
						Partial: true,
					}, nil) {
						return false, nil
					}
				}
				if ev.ContentBlock.Thinking != "" {
					b.text.WriteString(ev.ContentBlock.Thinking)
					if !yield(&model.LLMResponse{
						Content: &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: ev.ContentBlock.Thinking, Thought: true}}},
						Partial: true,
					}, nil) {
						return false, nil
					}
				}
			}
		case "content_block_delta":
			if ev.Delta != nil {
				b := ensureBlock(ev.Index)
				switch ev.Delta.Type {
				case "text_delta":
					if b.blockType == "" {
						b.blockType = "text"
					}
					if ev.Delta.Text != "" {
						b.text.WriteString(ev.Delta.Text)
						if !yield(&model.LLMResponse{
							Content: &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{genai.NewPartFromText(ev.Delta.Text)}},
							Partial: true,
						}, nil) {
							return false, nil
						}
					}
				case "thinking_delta":
					if b.blockType == "" {
						b.blockType = "thinking"
					}
					if ev.Delta.Thinking != "" {
						b.text.WriteString(ev.Delta.Thinking)
						if !yield(&model.LLMResponse{
							Content: &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: ev.Delta.Thinking, Thought: true}}},
							Partial: true,
						}, nil) {
							return false, nil
						}
					}
				case "input_json_delta":
					if b.blockType == "" {
						b.blockType = "tool_use"
					}
					b.inputJSON.WriteString(ev.Delta.PartialJSON)
				}
			}
		case "message_delta":
			if ev.Delta != nil && ev.Delta.StopReason == "max_tokens" {
				finishReason = genai.FinishReasonMaxTokens
			}
		case "message_stop":
			gotMessageStop = true
		}
		return true, nil
	}

	for scanner.Scan() {
		if ctx.Err() != nil {
			yield(nil, ctx.Err())
			return
		}
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			cont, fErr := flushEvent()
			if fErr != nil {
				yield(nil, fErr)
				return
			}
			if !cont {
				return
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if val, ok := strings.CutPrefix(line, "event:"); ok {
			eventType = strings.TrimSpace(val)
		} else if val, ok := strings.CutPrefix(line, "data:"); ok {
			dataLines = append(dataLines, strings.TrimSpace(val))
		}
	}
	if ctx.Err() != nil {
		yield(nil, ctx.Err())
		return
	}
	if sErr := scanner.Err(); sErr != nil {
		yield(nil, fmt.Errorf("anthropic SSE read: %w", sErr))
		return
	}
	if cont, fErr := flushEvent(); fErr != nil {
		yield(nil, fErr)
		return
	} else if !cont {
		return
	}
	if !gotMessageStop {
		yield(nil, errors.New("anthropic SSE stream ended unexpectedly before message_stop"))
		return
	}

	sort.Ints(blockOrder)
	parts := make([]*genai.Part, 0, len(blockOrder))
	for _, idx := range blockOrder {
		b := blocks[idx]
		switch b.blockType {
		case "thinking":
			if txt := b.text.String(); txt != "" {
				parts = append(parts, &genai.Part{Text: txt, Thought: true})
			}
		case "text":
			if txt := b.text.String(); txt != "" {
				parts = append(parts, genai.NewPartFromText(txt))
			}
		case "tool_use":
			args := map[string]any{}
			if raw := strings.TrimSpace(b.inputJSON.String()); raw != "" {
				if err := json.Unmarshal([]byte(raw), &args); err != nil {
					yield(nil, fmt.Errorf("anthropic SSE tool_use %q invalid JSON arguments: %w", b.name, err))
					return
				}
			}
			id := b.id
			if id == "" {
				id = synthesizeResponseCallID()
			}
			parts = append(parts, &genai.Part{FunctionCall: &genai.FunctionCall{ID: id, Name: b.name, Args: nonNilArgs(args)}})
		}
	}
	yield(&model.LLMResponse{
		Content:      &genai.Content{Role: genai.RoleModel, Parts: parts},
		Partial:      false,
		TurnComplete: true,
		FinishReason: finishReason,
	}, nil)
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

func (m *openaiCompatHTTPModel) buildPayload(req *model.LLMRequest, stream bool) map[string]any {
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
			if p == nil || p.Thought {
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
	if stream {
		payload["stream"] = true
	}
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

func (m *openaiCompatHTTPModel) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		body, err := json.Marshal(m.buildPayload(req, stream))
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
		if stream {
			httpReq.Header.Set("Accept", "text/event-stream, application/json")
		}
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

		if stream && isSSEContentType(resp.Header.Get("Content-Type")) {
			stopCancel := context.AfterFunc(ctx, func() { _ = resp.Body.Close() })
			defer stopCancel()
			streamOpenAICompatSSE(ctx, resp.Body, yield)
			return
		}

		var wire struct {
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Message      struct {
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
		finishReason := genai.FinishReasonStop
		if len(wire.Choices) > 0 {
			if wire.Choices[0].FinishReason == "length" {
				finishReason = genai.FinishReasonMaxTokens
			}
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
			FinishReason: finishReason,
		}, nil)
	}
}

func streamOpenAICompatSSE(ctx context.Context, body io.Reader, yield func(*model.LLMResponse, error) bool) {
	type oaiToolAccum struct {
		id   string
		name string
		args strings.Builder
	}
	var textBuf, thoughtBuf strings.Builder
	toolMap := make(map[int]*oaiToolAccum)
	var toolOrder []int
	ensureTool := func(idx int) *oaiToolAccum {
		if tc, ok := toolMap[idx]; ok {
			return tc
		}
		tc := &oaiToolAccum{}
		toolMap[idx] = tc
		toolOrder = append(toolOrder, idx)
		return tc
	}

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), maxSSELineBytes)

	finishReason := genai.FinishReasonStop
	sawDone := false
	sawFinishReason := false

	for scanner.Scan() {
		if ctx.Err() != nil {
			yield(nil, ctx.Err())
			return
		}
		line := strings.TrimSpace(strings.TrimRight(scanner.Text(), "\r"))
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			sawDone = true
			break
		}

		var chunk struct {
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					Reasoning        string `json:"reasoning"`
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			yield(nil, fmt.Errorf("openai-compat SSE decode: %w", err))
			return
		}
		if chunk.Error != nil && chunk.Error.Message != "" {
			yield(nil, fmt.Errorf("openai-compat SSE error: %s", chunk.Error.Message))
			return
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		ch := chunk.Choices[0]
		if ch.FinishReason != "" {
			sawFinishReason = true
			if ch.FinishReason == "length" {
				finishReason = genai.FinishReasonMaxTokens
			}
		}
		reasonDelta := ch.Delta.ReasoningContent
		if reasonDelta == "" {
			reasonDelta = ch.Delta.Reasoning
		}
		if reasonDelta != "" {
			thoughtBuf.WriteString(reasonDelta)
			if !yield(&model.LLMResponse{
				Content: &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: reasonDelta, Thought: true}}},
				Partial: true,
			}, nil) {
				return
			}
		}
		if ch.Delta.Content != "" {
			textBuf.WriteString(ch.Delta.Content)
			if !yield(&model.LLMResponse{
				Content: &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{genai.NewPartFromText(ch.Delta.Content)}},
				Partial: true,
			}, nil) {
				return
			}
		}
		for _, tc := range ch.Delta.ToolCalls {
			acc := ensureTool(tc.Index)
			if tc.ID != "" {
				acc.id = tc.ID
			}
			if tc.Function.Name != "" {
				acc.name = tc.Function.Name
			}
			if tc.Function.Arguments != "" {
				acc.args.WriteString(tc.Function.Arguments)
			}
		}
	}
	if ctx.Err() != nil {
		yield(nil, ctx.Err())
		return
	}
	if sErr := scanner.Err(); sErr != nil {
		yield(nil, fmt.Errorf("openai-compat SSE read: %w", sErr))
		return
	}
	if !sawDone && !sawFinishReason {
		yield(nil, errors.New("openai-compat SSE stream ended unexpectedly before [DONE] or finish_reason"))
		return
	}

	var parts []*genai.Part
	if thoughtBuf.Len() > 0 {
		parts = append(parts, &genai.Part{Text: thoughtBuf.String(), Thought: true})
	}
	if textBuf.Len() > 0 {
		parts = append(parts, genai.NewPartFromText(textBuf.String()))
	}
	sort.Ints(toolOrder)
	for _, idx := range toolOrder {
		acc := toolMap[idx]
		args := map[string]any{}
		if raw := strings.TrimSpace(acc.args.String()); raw != "" {
			if err := json.Unmarshal([]byte(raw), &args); err != nil {
				yield(nil, fmt.Errorf("openai-compat SSE tool call %q malformed JSON arguments: %w", acc.name, err))
				return
			}
		}
		id := acc.id
		if id == "" {
			id = synthesizeResponseCallID()
		}
		parts = append(parts, &genai.Part{FunctionCall: &genai.FunctionCall{ID: id, Name: acc.name, Args: nonNilArgs(args)}})
	}
	yield(&model.LLMResponse{
		Content:      &genai.Content{Role: genai.RoleModel, Parts: parts},
		Partial:      false,
		TurnComplete: true,
		FinishReason: finishReason,
	}, nil)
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
	for _, token := range []string{"429", "529", "404", "rate limit", "rate_limit", "too many requests", "overloaded", "quota", "not found"} {
		if strings.Contains(msg, token) {
			return true
		}
	}
	return false
}
