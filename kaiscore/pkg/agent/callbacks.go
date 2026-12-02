package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/tool"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// CallbackGuard enforces SafeProjection payload inspection (Ctrl-V), live-context policy
// checks before mutating tools, and AfterTool scrubbing + audit logging.
type CallbackGuard struct {
	scrubber *redact.Scrubber
	gate     *policy.Gate
	session  *sessionContext

	mu                  sync.RWMutex
	lastOutboundPayload string
	toolCalls           []string
	turnGen             uint64
	activeTurnGen       uint64
}

func newCallbackGuard(scrubber *redact.Scrubber, gate *policy.Gate, sc *sessionContext) *CallbackGuard {
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	return &CallbackGuard{scrubber: scrubber, gate: gate, session: sc}
}

// LastOutboundPayload returns the exact sanitized payload captured before the most recent LLM call.
func (g *CallbackGuard) LastOutboundPayload() string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.lastOutboundPayload
}

// ToolCalls returns a copy of tool names invoked during the current turn.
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

// ResetTurn clears per-turn recorded tool calls and prior outbound payload and arms a new turn generation.
func (g *CallbackGuard) ResetTurn() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.turnGen++
	g.activeTurnGen = g.turnGen
	g.toolCalls = nil
	g.lastOutboundPayload = ""
}

// ResetOutboundPayload clears any captured outbound payload and invalidates the previous turn generation.
func (g *CallbackGuard) ResetOutboundPayload() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.turnGen++
	g.lastOutboundPayload = ""
}

func (g *CallbackGuard) liveContext() string {
	if g.session == nil {
		return ""
	}
	return g.session.ClusterContext()
}

// BeforeModelCallback scrubs every text part, function-call argument, and function response
// in place, captures the exact outbound payload (HTML-unescaped) for Ctrl-V, and blocks egress
// if any string still changes under a second scrub pass.
func (g *CallbackGuard) BeforeModelCallback() llmagent.BeforeModelCallback {
	return func(agentCtx agent.Context, req *model.LLMRequest) (*model.LLMResponse, error) {
		if agentCtx != nil && agentCtx.Err() != nil {
			return nil, agentCtx.Err()
		}
		if req == nil {
			return nil, nil
		}
		scrubber := g.scrubber
		if scrubber == nil {
			scrubber = redact.DefaultScrubber()
		}
		for _, content := range req.Contents {
			scrubContentInPlace(content, scrubber)
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(req.Contents); err != nil {
			return nil, fmt.Errorf("serialize outbound LLM payload: %w", err)
		}
		var leaves []string
		collectStrings(req.Contents, &leaves)
		for _, s := range leaves {
			if scrubber.HasUnredactedSecret(s) {
				return nil, errors.New("before-model safety gate blocked outbound request containing unredacted secret")
			}
		}
		if agentCtx != nil && agentCtx.Err() != nil {
			return nil, agentCtx.Err()
		}
		g.mu.Lock()
		if g.activeTurnGen == g.turnGen {
			g.lastOutboundPayload = strings.TrimSpace(buf.String())
		}
		g.mu.Unlock()
		return nil, nil
	}
}

func collectStrings(v any, out *[]string) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	var generic any
	if err := json.Unmarshal(b, &generic); err != nil {
		return
	}
	var walk func(any)
	walk = func(x any) {
		switch tv := x.(type) {
		case string:
			*out = append(*out, tv)
		case map[string]any:
			for _, val := range tv {
				walk(val)
			}
		case []any:
			for _, val := range tv {
				walk(val)
			}
		}
	}
	walk(generic)
}

func isMutatingToolName(name string) bool {
	n := strings.ToLower(name)
	return strings.Contains(n, "patch") || strings.Contains(n, "apply") || strings.Contains(n, "delete") || strings.Contains(n, "scale")
}

// BeforeToolCallback enforces policy against the LIVE context (after any switch_kube_context)
// strictly before a mutating tool executes; it fails closed when no PolicyGate is configured.
func (g *CallbackGuard) BeforeToolCallback() llmagent.BeforeToolCallback {
	return func(_ agent.Context, t tool.Tool, _ map[string]any) (map[string]any, error) {
		if t == nil || !isMutatingToolName(t.Name()) {
			return nil, nil
		}
		live := g.liveContext()
		if g.gate == nil {
			return nil, &policy.DeniedError{Context: live, Mode: engine.PolicyObserve, Action: t.Name(), Reason: "no policy gate configured; mutations fail closed"}
		}
		if err := g.gate.CheckMutation(live, t.Name()); err != nil {
			return nil, err
		}
		return nil, nil
	}
}

// AfterToolCallback scrubs tool output and appends an audit entry classifying the outcome.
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
			live := g.liveContext()
			decision, approved, errMsg := "tool-read", true, ""
			if toolErr != nil {
				errMsg = g.scrubber.ScrubText(toolErr.Error())
				approved = false
				decision = "tool-error"
				var denied *policy.DeniedError
				if errors.As(toolErr, &denied) {
					decision = "tool-denied"
				}
			}
			_ = g.gate.Store().Append(policy.AuditRecord{
				APIVersion: policy.AuditAPIVersion,
				ID:         fmt.Sprintf("tool-%d", time.Now().UTC().UnixNano()),
				Timestamp:  time.Now().UTC(),
				Context:    live,
				PolicyMode: g.gate.EffectiveMode(live),
				Action:     "tool:" + tName,
				Decision:   decision,
				Approved:   approved,
				Error:      errMsg,
			})
		}
		return result, toolErr
	}
}

// scrubViewSpec scrubs every free-text field of a captured ViewSpec before it leaves pkg/agent.
func scrubViewSpec(v *engine.ViewSpec, s *redact.Scrubber) {
	if v == nil || s == nil {
		return
	}
	v.Title = s.ScrubText(v.Title)
	v.Subtitle = s.ScrubText(v.Subtitle)
	v.Narrative = s.ScrubText(v.Narrative)
	for i := range v.Rows {
		for j := range v.Rows[i].Cells {
			v.Rows[i].Cells[j] = s.ScrubText(v.Rows[i].Cells[j])
		}
	}
	if h := v.Health; h != nil {
		for i := range h.Findings {
			f := &h.Findings[i]
			f.Title, f.Message = s.ScrubText(f.Title), s.ScrubText(f.Message)
			f.Evidence, f.Remediation = s.ScrubText(f.Evidence), s.ScrubText(f.Remediation)
		}
		for i := range h.Incidents {
			h.Incidents[i].Summary = s.ScrubText(h.Incidents[i].Summary)
			for j := range h.Incidents[i].Findings {
				f := &h.Incidents[i].Findings[j]
				f.Title, f.Message = s.ScrubText(f.Title), s.ScrubText(f.Message)
				f.Evidence, f.Remediation = s.ScrubText(f.Evidence), s.ScrubText(f.Remediation)
			}
		}
	}
	if l := v.LogAnomalies; l != nil {
		for i := range l.Clusters {
			l.Clusters[i].Signature = s.ScrubText(l.Clusters[i].Signature)
			l.Clusters[i].SampleLine = s.ScrubText(l.Clusters[i].SampleLine)
		}
	}
	if p := v.Performance; p != nil {
		p.Summary = s.ScrubText(p.Summary)
		for i := range p.LogSamples {
			p.LogSamples[i] = s.ScrubText(p.LogSamples[i])
		}
	}
	if d := v.DiffPreview; d != nil {
		d.PreApplyYAML = s.ScrubText(d.PreApplyYAML)
		d.PostApplyYAML = s.ScrubText(d.PostApplyYAML)
		d.UnifiedDiff = s.ScrubText(d.UnifiedDiff)
		d.AppliedPatch = s.ScrubText(d.AppliedPatch)
	}
}
