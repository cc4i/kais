package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/genai"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// CallbackGuard enforces SafeProjection payload inspection (Ctrl-V), live-context policy
// checks before mutating tools, and AfterTool scrubbing + audit logging.
type CallbackGuard struct {
	scrubber  *redact.Scrubber
	gate      *policy.Gate
	session   *sessionContext
	localExec *localExecToolset

	mu                  sync.RWMutex
	lastOutboundPayload string
	toolCalls           []string
	usedSkills          []string
	turnGen             uint64
	activeTurnGen       uint64
}

func newCallbackGuard(scrubber *redact.Scrubber, gate *policy.Gate, sc *sessionContext) *CallbackGuard {
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	return &CallbackGuard{scrubber: scrubber, gate: gate, session: sc}
}

func (g *CallbackGuard) setLocalExec(ts *localExecToolset) {
	if g != nil {
		g.localExec = ts
	}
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

// UsedSkills returns deduplicated skill names invoked via load_skill during the current turn in call order.
func (g *CallbackGuard) UsedSkills() []string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if len(g.usedSkills) == 0 {
		return nil
	}
	out := make([]string, len(g.usedSkills))
	copy(out, g.usedSkills)
	return out
}

// ResetToolCalls clears per-turn recorded tool call names.
func (g *CallbackGuard) ResetToolCalls() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.toolCalls = nil
	g.usedSkills = nil
}

// ResetTurn clears per-turn recorded tool calls, invoked skills, and prior outbound payload and arms a new turn generation.
func (g *CallbackGuard) ResetTurn() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.turnGen++
	g.activeTurnGen = g.turnGen
	g.toolCalls = nil
	g.usedSkills = nil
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

const maxInspectorPayloadBytes = 128 * 1024

func scrubAndInspectRequest(req *model.LLMRequest, scrubber *redact.Scrubber) (string, error) {
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	if req == nil {
		return "", nil
	}
	var sysContent *genai.Content
	if req.Config != nil && req.Config.SystemInstruction != nil {
		sysContent = req.Config.SystemInstruction
		scrubContentInPlace(sysContent, scrubber)
	}
	for _, content := range req.Contents {
		scrubContentInPlace(content, scrubber)
	}
	serialized, err := serializeRequestForInspector(req)
	if err != nil {
		return "", fmt.Errorf("serialize outbound LLM payload: %w", err)
	}
	var leaves []string
	if sysContent != nil {
		collectInspectableStrings([]*genai.Content{sysContent}, &leaves)
	}
	collectInspectableStrings(req.Contents, &leaves)
	for _, s := range leaves {
		if scrubber.HasUnredactedSecret(s) {
			return "", errors.New("before-model safety gate blocked outbound request containing unredacted secret")
		}
	}
	return serialized, nil
}

func secretOnlyBeforeModelCallback(scrubber *redact.Scrubber) llmagent.BeforeModelCallback {
	return func(agentCtx agent.Context, req *model.LLMRequest) (*model.LLMResponse, error) {
		if agentCtx != nil && agentCtx.Err() != nil {
			return nil, agentCtx.Err()
		}
		if req == nil {
			return nil, nil
		}
		_, err := scrubAndInspectRequest(req, scrubber)
		return nil, err
	}
}

// BeforeModelCallback scrubs SystemInstruction and every text, thought, function-call argument,
// function response, and code/file part in place, captures a clean bounded JSON payload (masking
// opaque ThoughtSignature bytes) for Ctrl-V, and blocks egress if any inspectable field still
// contains an unredacted secret.
func (g *CallbackGuard) BeforeModelCallback() llmagent.BeforeModelCallback {
	return func(agentCtx agent.Context, req *model.LLMRequest) (*model.LLMResponse, error) {
		if agentCtx != nil && agentCtx.Err() != nil {
			return nil, agentCtx.Err()
		}
		if req == nil {
			return nil, nil
		}
		serialized, err := scrubAndInspectRequest(req, g.scrubber)
		if err != nil {
			return nil, err
		}
		if agentCtx != nil && agentCtx.Err() != nil {
			return nil, agentCtx.Err()
		}
		g.mu.Lock()
		if g.activeTurnGen == g.turnGen {
			g.lastOutboundPayload = serialized
		}
		g.mu.Unlock()
		return nil, nil
	}
}

type inspectorPart struct {
	Text                string                     `json:"text,omitempty"`
	Thought             bool                       `json:"thought,omitempty"`
	ThoughtSignature    string                     `json:"thoughtSignature,omitempty"`
	FunctionCall        *genai.FunctionCall        `json:"functionCall,omitempty"`
	FunctionResponse    *genai.FunctionResponse    `json:"functionResponse,omitempty"`
	ExecutableCode      *genai.ExecutableCode      `json:"executableCode,omitempty"`
	CodeExecutionResult *genai.CodeExecutionResult `json:"codeExecutionResult,omitempty"`
	FileData            *genai.FileData            `json:"fileData,omitempty"`
}

type inspectorContent struct {
	Role  string          `json:"role,omitempty"`
	Parts []inspectorPart `json:"parts,omitempty"`
}

type inspectorPayload struct {
	SystemInstruction *inspectorContent  `json:"systemInstruction,omitempty"`
	Tools             []string           `json:"tools"`
	Contents          []inspectorContent `json:"contents"`
}

func buildInspectorContent(c *genai.Content) inspectorContent {
	ic := inspectorContent{Role: c.Role, Parts: make([]inspectorPart, 0, len(c.Parts))}
	for _, p := range c.Parts {
		if p == nil {
			continue
		}
		ip := inspectorPart{
			Text:                p.Text,
			Thought:             p.Thought,
			FunctionCall:        p.FunctionCall,
			FunctionResponse:    p.FunctionResponse,
			ExecutableCode:      p.ExecutableCode,
			CodeExecutionResult: p.CodeExecutionResult,
			FileData:            p.FileData,
		}
		if len(p.ThoughtSignature) > 0 {
			ip.ThoughtSignature = fmt.Sprintf("<GEMINI_THOUGHT_SIGNATURE:%d bytes>", len(p.ThoughtSignature))
		}
		ic.Parts = append(ic.Parts, ip)
	}
	return ic
}

func collectDeclaredToolNames(req *model.LLMRequest) []string {
	seen := make(map[string]bool)
	for name := range req.Tools {
		if t := strings.TrimSpace(name); t != "" {
			seen[t] = true
		}
	}
	if req.Config != nil {
		for _, gt := range req.Config.Tools {
			if gt == nil {
				continue
			}
			for _, fd := range gt.FunctionDeclarations {
				if fd != nil {
					if n := strings.TrimSpace(fd.Name); n != "" {
						seen[n] = true
					}
				}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func encodeInspectorPayload(p inspectorPayload) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(p); err != nil {
		return "", err
	}
	return strings.TrimSpace(buf.String()), nil
}

func clampInspectorContentStrings(ic *inspectorContent, maxPartLen int) {
	if ic == nil {
		return
	}
	for i := range ic.Parts {
		p := &ic.Parts[i]
		if len(p.Text) > maxPartLen {
			cut, _ := truncateUTF8(p.Text, maxPartLen)
			p.Text = cut + "... [truncated for inspector]"
		}
		if p.FunctionCall != nil && maxPartLen <= 512 {
			p.FunctionCall = &genai.FunctionCall{ID: p.FunctionCall.ID, Name: p.FunctionCall.Name}
		}
		if p.FunctionResponse != nil && maxPartLen <= 512 {
			p.FunctionResponse = &genai.FunctionResponse{ID: p.FunctionResponse.ID, Name: p.FunctionResponse.Name}
		}
	}
}

func serializeRequestForInspector(req *model.LLMRequest) (string, error) {
	p := inspectorPayload{
		Tools:    collectDeclaredToolNames(req),
		Contents: make([]inspectorContent, 0, len(req.Contents)),
	}
	if req.Config != nil && req.Config.SystemInstruction != nil {
		ic := buildInspectorContent(req.Config.SystemInstruction)
		p.SystemInstruction = &ic
	}
	for _, c := range req.Contents {
		if c == nil {
			continue
		}
		p.Contents = append(p.Contents, buildInspectorContent(c))
	}

	encoded, err := encodeInspectorPayload(p)
	if err != nil || len(encoded) <= maxInspectorPayloadBytes {
		return encoded, err
	}

	// Progressively truncate part payloads while keeping strict valid JSON <= 128 KiB.
	for _, limit := range []int{8192, 2048, 512, 160} {
		clampInspectorContentStrings(p.SystemInstruction, limit)
		for i := range p.Contents {
			clampInspectorContentStrings(&p.Contents[i], limit)
		}
		encoded, err = encodeInspectorPayload(p)
		if err != nil || len(encoded) <= maxInspectorPayloadBytes {
			return encoded, err
		}
	}

	for len(p.Contents) > 1 {
		p.Contents = p.Contents[len(p.Contents)/2:]
		encoded, err = encodeInspectorPayload(p)
		if err != nil || len(encoded) <= maxInspectorPayloadBytes {
			return encoded, err
		}
	}
	if len(encoded) > maxInspectorPayloadBytes {
		p.SystemInstruction = nil
		p.Contents = []inspectorContent{{Role: "system", Parts: []inspectorPart{{Text: "[payload truncated to fit 128 KiB inspector cap]"}}}}
		return encodeInspectorPayload(p)
	}
	return encoded, nil
}

// collectInspectableStrings walks user/model text (including Thought text), function calls/responses,
// and code/file metadata while excluding opaque cryptographic Part.ThoughtSignature bytes.
func collectInspectableStrings(contents []*genai.Content, out *[]string) {
	for _, c := range contents {
		if c == nil {
			continue
		}
		for _, p := range c.Parts {
			if p == nil {
				continue
			}
			if p.Text != "" {
				*out = append(*out, p.Text)
			}
			if p.FunctionCall != nil {
				if p.FunctionCall.Name != "" {
					*out = append(*out, p.FunctionCall.Name)
				}
				if p.FunctionCall.Args != nil {
					collectJSONStrings(p.FunctionCall.Args, out)
				}
			}
			if p.FunctionResponse != nil {
				if p.FunctionResponse.Name != "" {
					*out = append(*out, p.FunctionResponse.Name)
				}
				if p.FunctionResponse.Response != nil {
					collectJSONStrings(p.FunctionResponse.Response, out)
				}
			}
			if p.ExecutableCode != nil && p.ExecutableCode.Code != "" {
				*out = append(*out, p.ExecutableCode.Code)
			}
			if p.CodeExecutionResult != nil && p.CodeExecutionResult.Output != "" {
				*out = append(*out, p.CodeExecutionResult.Output)
			}
			if p.FileData != nil {
				if p.FileData.FileURI != "" {
					*out = append(*out, p.FileData.FileURI)
				}
				if p.FileData.DisplayName != "" {
					*out = append(*out, p.FileData.DisplayName)
				}
			}
		}
	}
}

func collectJSONStrings(v any, out *[]string) {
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

// BeforeToolCallback enforces unconditional read-only guards for user mcp.servers[],
// policy-coupled guards for managed GCP MCP tools (unforgeable managedGCPMCPTool marker),
// argv validation + policy checks for run_local_command, and live-context policy checks
// for built-in mutating K8s tools; it fails closed when no PolicyGate is configured.
func (g *CallbackGuard) BeforeToolCallback() llmagent.BeforeToolCallback {
	return func(toolCtx agent.Context, t tool.Tool, args map[string]any) (map[string]any, error) {
		if t == nil {
			return nil, nil
		}
		live := g.liveContext()
		mode := engine.PolicyObserve
		if g.gate != nil {
			mode = g.gate.EffectiveMode(live)
		}
		isTurn2Rejected := toolCtx != nil && toolCtx.ToolConfirmation() != nil && !toolCtx.ToolConfirmation().Confirmed

		// 1. Default Google Cloud managed remote MCP tools (unforgeable package-private marker).
		if gcpTool, ok := t.(managedGCPMCPTool); ok {
			if isDestructiveGCPMCPTool(gcpTool.mcpRemoteName(), gcpTool.mcpAnnotations()) {
				return nil, &policy.DeniedError{
					Context: live,
					Mode:    mode,
					Action:  t.Name(),
					Reason:  "destructive GCP MCP tools are unconditionally blocked",
				}
			}
			if isReadOnlyGCPMCPTool(gcpTool.mcpRemoteName(), gcpTool.mcpAnnotations(), gcpTool.mcpPreset()) {
				return nil, nil
			}
			if isTurn2Rejected {
				return nil, nil
			}
			if g.gate == nil {
				return nil, &policy.DeniedError{Context: live, Mode: engine.PolicyObserve, Action: t.Name(), Reason: "no policy gate configured; mutating GCP MCP tools fail closed"}
			}
			if err := g.gate.CheckMutation(live, t.Name()); err != nil {
				return nil, err
			}
			return nil, nil
		}

		// 2. All user-configured mcp.servers[] and devknowledge tools remain unconditionally read-only.
		if meta, ok := t.(mcpToolMeta); ok {
			preset := config.MCPPresetCustom
			if pm, hasPreset := t.(mcpPresetMeta); hasPreset {
				if p := strings.TrimSpace(pm.mcpPreset()); p != "" {
					preset = p
				}
			}
			if isUnsafeMCPToolForPreset(meta.mcpRemoteName(), meta.mcpAnnotations(), preset) {
				return nil, &policy.DeniedError{
					Context: live,
					Mode:    mode,
					Action:  t.Name(),
					Reason:  "mutating or non-read-only MCP tools are unconditionally blocked",
				}
			}
			return nil, nil
		}
		if toolSeg, isMCP := extractMCPToolSegment(t.Name()); isMCP {
			if isUnsafeMCPToolForPreset(toolSeg, nil, config.MCPPresetCustom) {
				return nil, &policy.DeniedError{
					Context: live,
					Mode:    mode,
					Action:  t.Name(),
					Reason:  "mutating or non-read-only MCP tools are unconditionally blocked",
				}
			}
			return nil, nil
		}

		// 3. Policy-gated local CLI execution (run_local_command).
		if t.Name() == localExecToolName {
			if isTurn2Rejected {
				return nil, nil
			}
			if g.localExec == nil {
				return nil, &policy.DeniedError{Context: live, Mode: mode, Action: localExecToolName, Reason: "local CLI execution toolset is not configured"}
			}
			parsed, err := decodeLocalExecCallbackArgs(args)
			if err != nil {
				return nil, err
			}
			validated, err := g.localExec.validateArgs(toolCtx, parsed)
			if err != nil {
				return nil, err
			}
			if validated.readOnly {
				return nil, nil
			}
			if g.gate == nil {
				return nil, &policy.DeniedError{Context: live, Mode: engine.PolicyObserve, Action: localExecToolName + ":" + validated.binary, Reason: "no policy gate configured; mutating local CLI commands fail closed"}
			}
			if err := g.gate.CheckMutation(live, localExecToolName+":"+validated.binary); err != nil {
				return nil, err
			}
			return nil, nil
		}

		if !isMutatingToolName(t.Name()) {
			return nil, nil
		}
		if isTurn2Rejected {
			return nil, nil
		}
		if g.gate == nil {
			return nil, &policy.DeniedError{Context: live, Mode: engine.PolicyObserve, Action: t.Name(), Reason: "no policy gate configured; mutations fail closed"}
		}
		if err := g.gate.CheckMutation(live, t.Name()); err != nil {
			return nil, err
		}
		return nil, nil
	}
}

func decodeLocalExecCallbackArgs(args map[string]any) (localExecToolArgs, error) {
	if args == nil {
		return localExecToolArgs{}, errors.New("run_local_command requires binary and args")
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return localExecToolArgs{}, errors.New("invalid run_local_command arguments")
	}
	var out localExecToolArgs
	if err := json.Unmarshal(raw, &out); err != nil {
		return localExecToolArgs{}, errors.New("invalid run_local_command argument schema")
	}
	return out, nil
}

// AfterToolCallback scrubs tool output and returned errors and appends an audit entry classifying the outcome.
// For apply_resource_patch, Turn-1 confirmation pauses suppress spurious tool-read audits, and all
// Turn-2 confirmation executions enforce SkipSummarization=true while preserving tool-denied audits
// for *policy.DeniedError and suppressing duplicate tool-read/tool-error noise.
func (g *CallbackGuard) AfterToolCallback() llmagent.AfterToolCallback {
	return func(toolCtx agent.Context, t tool.Tool, args map[string]any, result map[string]any, toolErr error) (map[string]any, error) {
		tName := "unknown"
		if t != nil {
			tName = t.Name()
		}
		g.mu.Lock()
		g.toolCalls = append(g.toolCalls, tName)
		if tName == "load_skill" && args != nil {
			if rawName, ok := args["name"].(string); ok {
				if clean := strings.TrimSpace(rawName); clean != "" {
					g.usedSkills = appendUniqueString(g.usedSkills, clean)
				}
			}
		}
		g.mu.Unlock()

		if result != nil {
			scrubMapInPlace(result, g.scrubber)
		}

		var errMsg string
		if toolErr != nil {
			errMsg = scrubTextFull(toolErr.Error(), g.scrubber)
			if errMsg != toolErr.Error() {
				var denied *policy.DeniedError
				if errors.As(toolErr, &denied) {
					toolErr = &policy.DeniedError{
						Context: scrubTextFull(denied.Context, g.scrubber),
						Mode:    denied.Mode,
						Action:  scrubTextFull(denied.Action, g.scrubber),
						Reason:  scrubTextFull(denied.Reason, g.scrubber),
					}
				} else {
					toolErr = errors.New(errMsg)
				}
			}
		}

		suppressAudit := false
		if toolCtx != nil {
			isTurn2 := toolCtx.ToolConfirmation() != nil
			isTurn1Pause := toolCtx.Actions() != nil && len(toolCtx.Actions().RequestedToolConfirmations) > 0
			if isTurn2 {
				if actions := toolCtx.Actions(); actions != nil {
					actions.SkipSummarization = true
				}
				var denied *policy.DeniedError
				if toolErr == nil || !errors.As(toolErr, &denied) {
					suppressAudit = true
				}
			} else if isTurn1Pause {
				suppressAudit = true
			}
		}

		if !suppressAudit && g.gate != nil && g.gate.Store() != nil {
			live := g.liveContext()
			decision, approved := "tool-read", true
			if toolErr != nil {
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
	v.Title = scrubTextFull(v.Title, s)
	v.Subtitle = scrubTextFull(v.Subtitle, s)
	v.Narrative = scrubTextFull(v.Narrative, s)
	for i := range v.Rows {
		for j := range v.Rows[i].Cells {
			v.Rows[i].Cells[j] = scrubTextFull(v.Rows[i].Cells[j], s)
		}
	}
	if h := v.Health; h != nil {
		scrubHealthReportInPlace(h, s)
	}
	if l := v.LogAnomalies; l != nil {
		for i := range l.Clusters {
			l.Clusters[i].Signature = scrubTextFull(l.Clusters[i].Signature, s)
			l.Clusters[i].SampleLine = scrubTextFull(l.Clusters[i].SampleLine, s)
		}
		for i := range l.RecentLines {
			l.RecentLines[i] = scrubTextFull(l.RecentLines[i], s)
		}
	}
	if p := v.Performance; p != nil {
		scrubPerformanceReportInPlace(p, s)
	}
	if g := v.Graph; g != nil {
		scrubBlastRadiusInPlace(g, s)
	}
	if c := v.Cockpit; c != nil {
		c.Banner = scrubTextFull(c.Banner, s)
		for i := range c.DegradedSources {
			c.DegradedSources[i] = scrubTextFull(c.DegradedSources[i], s)
		}
		for i := range c.KPIs {
			c.KPIs[i].Label = scrubTextFull(c.KPIs[i].Label, s)
			c.KPIs[i].Value = scrubTextFull(c.KPIs[i].Value, s)
			c.KPIs[i].Detail = scrubTextFull(c.KPIs[i].Detail, s)
		}
	}
	if d := v.DiffPreview; d != nil {
		d.PreApplyYAML = scrubTextFull(d.PreApplyYAML, s)
		d.PostApplyYAML = scrubTextFull(d.PostApplyYAML, s)
		d.UnifiedDiff = scrubTextFull(d.UnifiedDiff, s)
		d.AppliedPatch = scrubTextFull(d.AppliedPatch, s)
		for i := range d.PDBWarnings {
			d.PDBWarnings[i] = scrubTextFull(d.PDBWarnings[i], s)
		}
	}
	if pc := v.PendingConfirmation; pc != nil {
		pc.Hint = redact.StripANSI(scrubTextFull(pc.Hint, s))
		pc.CommandPreview = redact.StripANSI(scrubTextFull(pc.CommandPreview, s))
		pc.MCPServer = redact.StripANSI(scrubTextFull(pc.MCPServer, s))
		pc.MCPEndpoint = redact.StripANSI(scrubTextFull(redact.SanitizeURLsInText(pc.MCPEndpoint), s))
		pc.MCPTool = redact.StripANSI(scrubTextFull(pc.MCPTool, s))
		pc.GCPProject = redact.StripANSI(scrubTextFull(pc.GCPProject, s))
		pc.ArgsSummary = redact.StripANSI(scrubTextFull(pc.ArgsSummary, s))
		for i := range pc.PDBWarnings {
			pc.PDBWarnings[i] = redact.StripANSI(scrubTextFull(pc.PDBWarnings[i], s))
		}
	}
	if v.Kind == engine.ViewDiffConfirmation && v.Narrative != "" {
		v.Narrative = redact.StripANSI(v.Narrative)
	}
	if r := v.Rollout; r != nil {
		r.Message = scrubTextFull(r.Message, s)
	}
	for i := range v.Warnings {
		v.Warnings[i] = scrubTextFull(v.Warnings[i], s)
	}
}

func scrubHealthReportInPlace(h *engine.HealthReport, s *redact.Scrubber) {
	if h == nil || s == nil {
		return
	}
	for i := range h.Analyzers {
		h.Analyzers[i].Reason = scrubTextFull(h.Analyzers[i].Reason, s)
	}
	for i := range h.Findings {
		f := &h.Findings[i]
		f.Title, f.Message = scrubTextFull(f.Title, s), scrubTextFull(f.Message, s)
		f.Evidence, f.Remediation = scrubTextFull(f.Evidence, s), scrubTextFull(f.Remediation, s)
	}
	for i := range h.Incidents {
		h.Incidents[i].Summary = scrubTextFull(h.Incidents[i].Summary, s)
		for j := range h.Incidents[i].Findings {
			f := &h.Incidents[i].Findings[j]
			f.Title, f.Message = scrubTextFull(f.Title, s), scrubTextFull(f.Message, s)
			f.Evidence, f.Remediation = scrubTextFull(f.Evidence, s), scrubTextFull(f.Remediation, s)
		}
	}
}

func scrubPerformanceReportInPlace(p *engine.AppPerformanceReport, s *redact.Scrubber) {
	if p == nil || s == nil {
		return
	}
	p.Summary = scrubTextFull(p.Summary, s)
	for i := range p.LogSamples {
		p.LogSamples[i] = scrubTextFull(p.LogSamples[i], s)
	}
	for i := range p.DegradedSources {
		p.DegradedSources[i] = scrubTextFull(p.DegradedSources[i], s)
	}
	if p.NetworkSignals != nil {
		scrubNetworkSignalsInPlace(p.NetworkSignals, s)
	}
	if p.AcceleratorSignals != nil {
		scrubAcceleratorSignalsInPlace(p.AcceleratorSignals, s)
	}
	scrubAILogSignalsInPlace(p.AILogSignals, s)
}

func scrubAccelStr(v string, s *redact.Scrubber) string {
	if v == "" || s == nil {
		return v
	}
	return scrubTextFull(redact.SanitizeURLsInText(v), s)
}

func scrubAILogSignalsInPlace(sigs []engine.AILogSignal, s *redact.Scrubber) {
	if s == nil {
		return
	}
	for i := range sigs {
		sigs[i].Category = scrubAccelStr(sigs[i].Category, s)
		sigs[i].Sample = scrubAccelStr(sigs[i].Sample, s)
	}
}

func scrubTPUPartitionsInPlace(parts []engine.TPUDynamicPartition, s *redact.Scrubber) {
	for i := range parts {
		parts[i].Shape = scrubAccelStr(parts[i].Shape, s)
		parts[i].PartitionID = scrubAccelStr(parts[i].PartitionID, s)
		parts[i].State = scrubAccelStr(parts[i].State, s)
		for j := range parts[i].Nodes {
			parts[i].Nodes[j] = scrubAccelStr(parts[i].Nodes[j], s)
		}
	}
}

func scrubAcceleratorSignalsInPlace(as *engine.AcceleratorSignals, s *redact.Scrubber) {
	if as == nil || s == nil {
		return
	}
	as.Source = scrubAccelStr(as.Source, s)
	as.Namespace = scrubAccelStr(as.Namespace, s)
	if !as.Summary.UtilizationAvailable {
		as.Summary.AvgComputeUtilPct = 0
		as.Summary.AvgMemoryUtilPct = 0
	}
	for k, tot := range as.Summary.ByKind {
		for i := range tot.Models {
			tot.Models[i] = scrubAccelStr(tot.Models[i], s)
		}
		as.Summary.ByKind[k] = tot
	}
	for i := range as.Nodes {
		n := &as.Nodes[i]
		n.Name = scrubAccelStr(n.Name, s)
		n.Zone = scrubAccelStr(n.Zone, s)
		n.Model = scrubAccelStr(n.Model, s)
		n.MachineType = scrubAccelStr(n.MachineType, s)
		n.ProvisioningRequest = scrubAccelStr(n.ProvisioningRequest, s)
		n.TPUSlice = scrubAccelStr(n.TPUSlice, s)
		n.TPUTopology = scrubAccelStr(n.TPUTopology, s)
		n.TPUWorkerID = scrubAccelStr(n.TPUWorkerID, s)
		n.HealthSummary = scrubAccelStr(n.HealthSummary, s)
		scrubTPUPartitionsInPlace(n.DynamicPartitions, s)
		if !n.UtilizationAvailable {
			n.ComputeUtilPct = 0
			n.MemoryUtilPct = 0
		}
	}
	for i := range as.TPUSlices {
		sl := &as.TPUSlices[i]
		sl.Slice = scrubAccelStr(sl.Slice, s)
		sl.Accelerator = scrubAccelStr(sl.Accelerator, s)
		sl.Topology = scrubAccelStr(sl.Topology, s)
		sl.ProvisioningRequest = scrubAccelStr(sl.ProvisioningRequest, s)
		sl.Status = scrubAccelStr(sl.Status, s)
		scrubTPUPartitionsInPlace(sl.DynamicPartitions, s)
		if !sl.DutyCycleAvailable {
			sl.AvgDutyCyclePct = 0
			sl.AvgHBMUtilPct = 0
		}
	}
	for i := range as.Devices {
		d := &as.Devices[i]
		d.Node = scrubAccelStr(d.Node, s)
		d.Namespace = scrubAccelStr(d.Namespace, s)
		d.Pod = scrubAccelStr(d.Pod, s)
		d.Container = scrubAccelStr(d.Container, s)
		d.DeviceID = scrubAccelStr(d.DeviceID, s)
		d.MIGProfile = scrubAccelStr(d.MIGProfile, s)
		d.Source = scrubAccelStr(d.Source, s)
		for j := range d.ThrottleReasons {
			d.ThrottleReasons[j] = scrubAccelStr(d.ThrottleReasons[j], s)
		}
	}
	for i := range as.Inference {
		inf := &as.Inference[i]
		inf.Namespace = scrubAccelStr(inf.Namespace, s)
		inf.Pod = scrubAccelStr(inf.Pod, s)
		inf.Runtime = scrubAccelStr(inf.Runtime, s)
	}
	scrubAILogSignalsInPlace(as.AILogSignals, s)
	for i := range as.DegradedSources {
		as.DegradedSources[i] = scrubAccelStr(as.DegradedSources[i], s)
	}
}

func scrubNetworkSignalsInPlace(ns *engine.NetworkSignals, s *redact.Scrubber) {
	if ns == nil || s == nil {
		return
	}
	ns.Source = scrubTextFull(ns.Source, s)
	ns.DegradedReason = scrubTextFull(ns.DegradedReason, s)
	if !ns.DNSAvailable {
		ns.DNSErrorRatePerS = 0
	}
	if !ns.HTTPL7Available {
		ns.HTTP5xxRatePerS = 0
		ns.HTTPP95Ms = 0
	}
	for i := range ns.TopDropReasons {
		ns.TopDropReasons[i].Reason = scrubTextFull(ns.TopDropReasons[i].Reason, s)
		ns.TopDropReasons[i].Direction = scrubTextFull(ns.TopDropReasons[i].Direction, s)
	}
}

func scrubBlastRadiusInPlace(g *engine.BlastRadiusView, s *redact.Scrubber) {
	if g == nil || s == nil {
		return
	}
	g.Root.Name = scrubTextFull(g.Root.Name, s)
	for i := range g.Nodes {
		g.Nodes[i].ID = scrubTextFull(g.Nodes[i].ID, s)
		g.Nodes[i].Status = scrubTextFull(g.Nodes[i].Status, s)
		g.Nodes[i].Ref.Name = scrubTextFull(g.Nodes[i].Ref.Name, s)
	}
	for i := range g.Edges {
		g.Edges[i].From = scrubTextFull(g.Edges[i].From, s)
		g.Edges[i].To = scrubTextFull(g.Edges[i].To, s)
		g.Edges[i].Relation = scrubTextFull(g.Edges[i].Relation, s)
	}
	for i := range g.Affected {
		g.Affected[i].Name = scrubTextFull(g.Affected[i].Name, s)
	}
	for i := range g.PDBBlockers {
		g.PDBBlockers[i].Name = scrubTextFull(g.PDBBlockers[i].Name, s)
	}
}
