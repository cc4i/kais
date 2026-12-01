package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/tool"

	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// CallbackGuardwires enforce SafeProjection payload inspection (Ctrl-V),
// observe-mode write blocking, and AfterTool scrubbing + audit logging.
type CallbackGuard struct {
	scrubber       *redact.Scrubber
	gate           *policy.Gate
	clusterContext string

	mu                  sync.RWMutex
	lastOutboundPayload string
	toolCalls           []string
}

// NewCallbackGuard creates a concurrency-safe guard shared by ADK model/tool callbacks.
func NewCallbackGuard(scrubber *redact.Scrubber, gate *policy.Gate, clusterContext string) *CallbackGuard {
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	return &CallbackGuard{
		scrubber:       scrubber,
		gate:           gate,
		clusterContext: clusterContext,
	}
}

// LastOutboundPayload returns the exact sanitized payload captured before the most recent LLM call.
func (g *CallbackGuard) LastOutboundPayload() string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.lastOutboundPayload
}

// ToolCalls returns a copy of tool names invoked during the session turn.
func (g *CallbackGuard) ToolCalls() []string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make([]string, len(g.toolCalls))
	copy(out, g.toolCalls)
	return out
}

// ResetToolCalls clears per-turn recorded tool call names.
func (g *CallbackGuard) ResetToolCalls() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.toolCalls = nil
}

// BeforeModelCallback captures the exact outbound payload snapshot (for Ctrl-V)
// and rejects egress if any unredacted secret survives.
func (g *CallbackGuard) BeforeModelCallback() llmagent.BeforeModelCallback {
	return func(_ agent.Context, req *model.LLMRequest) (*model.LLMResponse, error) {
		if req == nil {
			return nil, nil
		}
		// Scrub every text part in place first so accidental secrets never leave the process.
		for _, content := range req.Contents {
			if content == nil {
				continue
			}
			for _, part := range content.Parts {
				if part != nil && part.Text != "" {
					part.Text = g.scrubber.ScrubText(part.Text)
				}
			}
		}

		b, err := json.Marshal(req.Contents)
		if err != nil {
			return nil, fmt.Errorf("serialize outbound LLM payload: %w", err)
		}
		payload := string(b)
		if g.scrubber.HasUnredactedSecret(payload) {
			return nil, fmt.Errorf("before-model safety gate blocked outbound request containing unredacted secret")
		}

		g.mu.Lock()
		g.lastOutboundPayload = payload
		g.mu.Unlock()
		return nil, nil
	}
}

// BeforeToolCallback enforces observe-mode read-only policy before any tool executes.
func (g *CallbackGuard) BeforeToolCallback() llmagent.BeforeToolCallback {
	return func(_ agent.Context, t tool.Tool, _ map[string]any) (map[string]any, error) {
		if t == nil {
			return nil, nil
		}
		name := strings.ToLower(t.Name())
		isMutating := strings.Contains(name, "patch") || strings.Contains(name, "apply") || strings.Contains(name, "delete") || strings.Contains(name, "scale")
		if isMutating && g.gate != nil {
			if err := g.gate.CheckMutation(g.clusterContext, name); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}
}

// AfterToolCallback scrubs every string in tool output and appends an audit entry.
func (g *CallbackGuard) AfterToolCallback() llmagent.AfterToolCallback {
	return func(_ agent.Context, t tool.Tool, _ map[string]any, result map[string]any, toolErr error) (map[string]any, error) {
		tName := "unknown"
		if t != nil {
			tName = t.Name()
		}
		g.mu.Lock()
		g.toolCalls = append(g.toolCalls, tName)
		g.mu.Unlock()

		if result != nil {
			scrubMapInPlace(result, g.scrubber)
		}

		if g.gate != nil && g.gate.Store() != nil {
			mode := g.gate.EffectiveMode(g.clusterContext)
			errMsg := ""
			if toolErr != nil {
				errMsg = g.scrubber.ScrubText(toolErr.Error())
			}
			_ = g.gate.Store().Append(policy.AuditRecord{
				APIVersion: policy.AuditAPIVersion,
				ID:         fmt.Sprintf("tool-%d", time.Now().UTC().UnixNano()),
				Timestamp:  time.Now().UTC(),
				Context:    g.clusterContext,
				PolicyMode: mode,
				Action:     "tool:" + tName,
				Decision:   "tool-read",
				Approved:   true,
				Error:      errMsg,
			})
		}
		return result, toolErr
	}
}
