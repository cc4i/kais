package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

const (
	maxMCPToolNameLen   = 64
	maxMCPErrorBytes    = 512
	maxMCPWarningChars  = 200
	minExactSecretChars = 6
)

type mcpToolAnnotations struct {
	ReadOnlyHint    *bool `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool `json:"destructiveHint,omitempty"`
}

type mcpToolMeta interface {
	mcpRemoteName() string
	mcpAnnotations() *mcpToolAnnotations
}

type mcpPresetMeta interface {
	mcpPreset() string
}

// managedGCPMCPTool is an unforgeable package-private marker implemented only by
// default Google Cloud managed remote MCP tools (gcp_gke, gcp_monitoring, gcp_logging, gcp_compute).
// User-configured mcp.servers[] tools never implement this interface and stay unconditionally read-only.
type managedGCPMCPTool interface {
	mcpToolMeta
	mcpPresetMeta
	gcpManagedMarker()
	gcpServerName() string
	gcpEndpoint() string
	gcpIsReadOnly() bool
}

type mcpToolsetCloser interface {
	Close() error
	Warnings() []string
}

var unsafeMCPToolTokens = map[string]struct{}{
	"delete": {}, "del": {}, "patch": {}, "apply": {}, "scale": {},
	"create": {}, "update": {}, "write": {}, "exec": {}, "execute": {},
	"remove": {}, "rm": {}, "put": {}, "post": {}, "set": {}, "unset": {},
	"add": {}, "edit": {}, "modify": {}, "drop": {}, "truncate": {},
	"purge": {}, "prune": {}, "kill": {}, "terminate": {}, "drain": {},
	"cordon": {}, "uncordon": {}, "taint": {}, "untaint": {}, "annotate": {},
	"label": {}, "unlabel": {}, "upsert": {}, "mutate": {}, "merge": {},
	"deploy": {}, "redeploy": {}, "promote": {}, "approve": {}, "reject": {},
	"cancel": {}, "close": {}, "reopen": {}, "assign": {}, "reassign": {},
	"escalate": {}, "sync": {}, "resync": {}, "rollback": {}, "revert": {},
	"restore": {}, "replace": {}, "reset": {}, "restart": {}, "reload": {},
	"trigger": {}, "ack": {}, "acknowledge": {}, "resolve": {}, "silence": {},
	"unsilence": {}, "mute": {}, "unmute": {}, "snooze": {}, "pause": {},
	"unpause": {}, "suspend": {}, "resume": {}, "enable": {}, "disable": {},
	"start": {}, "stop": {}, "override": {}, "overwrite": {}, "send": {},
	"publish": {}, "upload": {}, "install": {}, "uninstall": {}, "upgrade": {},
	"downgrade": {}, "evict": {}, "clean": {}, "clear": {}, "flush": {},
	"expire": {}, "destroy": {}, "wipe": {}, "run": {}, "invoke": {},
	"shell": {}, "bash": {}, "sh": {}, "eval": {}, "cmd": {}, "command": {}, "cli": {},
	"resize": {}, "insert": {}, "alter": {}, "grant": {}, "revoke": {},
	"attach": {}, "detach": {}, "recreate": {}, "repair": {}, "rotate": {},
	"migrate": {}, "abandon": {},
}

var (
	gcpDestructiveMCPTokens = map[string]struct{}{
		"delete": {}, "destroy": {}, "remove": {}, "purge": {}, "wipe": {},
		"drop": {}, "reset": {}, "terminate": {}, "revoke": {}, "abandon": {},
		"recreate": {}, "decommission": {}, "deregister": {}, "truncate": {},
		"evict": {}, "kill": {}, "flush": {}, "clear": {},
	}
	gcpReadOnlyLeadingVerbs = map[string]struct{}{
		"list": {}, "get": {}, "describe": {}, "query": {}, "read": {},
		"search": {}, "fetch": {}, "diagnose": {}, "check": {}, "inspect": {},
		"show": {}, "view": {}, "explain": {}, "count": {}, "summarize": {},
		"validate": {}, "analyze": {}, "preview": {}, "diff": {}, "status": {},
		"history": {}, "aggregate": {}, "lookup": {}, "resolve": {},
	}
)

// isDestructiveGCPMCPTool reports whether a managed GCP MCP remote tool name or its
// annotations indicate a destructive operation (unconditionally hard-blocked in all modes).
func isDestructiveGCPMCPTool(remoteName string, ann *mcpToolAnnotations) bool {
	if strings.TrimSpace(remoteName) == "" || hasNonASCIIOrControl(remoteName) {
		return true
	}
	if config.SanitizeMCPIdentifier(remoteName) == "" {
		return true
	}
	if ann != nil && ann.DestructiveHint != nil && *ann.DestructiveHint {
		return true
	}
	tokens := tokenizeMCPName(remoteName)
	if len(tokens) == 0 {
		return true
	}
	for _, tok := range tokens {
		if _, destructive := gcpDestructiveMCPTokens[tok]; destructive {
			return true
		}
	}
	return false
}

// isReadOnlyGCPMCPTool classifies managed GCP MCP tools using a strict 4-part closed check:
// (1) not destructive, (2) passes isUnsafeMCPToolForPreset, (3) ReadOnlyHint is not false
// (ReadOnlyHint=true never overrides verb classification), and (4) leading verb is in the
// closed 24-verb gcpReadOnlyLeadingVerbs allowlist.
func isReadOnlyGCPMCPTool(remoteName string, ann *mcpToolAnnotations, preset string) bool {
	if isDestructiveGCPMCPTool(remoteName, ann) {
		return false
	}
	if ann != nil && ann.ReadOnlyHint != nil && !*ann.ReadOnlyHint {
		return false
	}
	if isUnsafeMCPToolForPreset(remoteName, ann, preset) {
		return false
	}
	tokens := tokenizeMCPName(remoteName)
	if len(tokens) == 0 {
		return false
	}
	_, ok := gcpReadOnlyLeadingVerbs[tokens[0]]
	return ok
}

var (
	mcpReadLeadingVerbs = map[string]struct{}{
		"get": {}, "list": {}, "read": {}, "show": {}, "describe": {},
		"fetch": {}, "check": {}, "inspect": {}, "view": {}, "diff": {},
		"status": {}, "history": {}, "explain": {},
	}
	mcpSyncReadNouns = map[string]struct{}{
		"status": {}, "state": {}, "history": {}, "diff": {}, "policy": {},
		"window": {}, "windows": {}, "info": {}, "result": {}, "summary": {},
	}
	mcpConjunctionTokens = map[string]struct{}{
		"and": {}, "then": {}, "or": {},
	}
	mcpQueryQualifiers = map[string]struct{}{
		"promql": {}, "logql": {}, "instant": {}, "range": {},
		"metric": {}, "metrics": {}, "log": {}, "logs": {},
	}
	mcpExemptionDeniedTokens = map[string]struct{}{
		"mutation": {}, "mutate": {}, "write": {}, "insert": {},
		"alter": {}, "grant": {}, "revoke": {}, "ddl": {}, "dml": {},
	}
)

func hasNonASCIIOrControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r > 0x7e {
			return true
		}
	}
	return false
}

// IsUnsafeMCPToolForPreset reports whether remoteName must be blocked under read-only
// MCP enforcement for the given server preset (with nil ToolAnnotations).
func IsUnsafeMCPToolForPreset(remoteName, preset string) bool {
	return isUnsafeMCPToolForPreset(remoteName, nil, preset)
}

// isUnsafeMCPTool reports whether a remote MCP tool must be blocked under unconditional
// read-only enforcement using the conservative MCPPresetCustom preset.
func isUnsafeMCPTool(remoteName string, ann *mcpToolAnnotations) bool {
	return isUnsafeMCPToolForPreset(remoteName, ann, config.MCPPresetCustom)
}

// isUnsafeMCPToolForPreset evaluates ASCII hygiene, explicit ToolAnnotations, the full
// 98-token unsafeMCPToolTokens denylist, and the two closed read-only exemptions
// (non-leading sync read-noun patterns and PromQL/LogQL/preset-scoped query compounds).
func isUnsafeMCPToolForPreset(remoteName string, ann *mcpToolAnnotations, preset string) bool {
	if strings.TrimSpace(remoteName) == "" || hasNonASCIIOrControl(remoteName) {
		return true
	}
	if config.SanitizeMCPIdentifier(remoteName) == "" {
		return true
	}
	if ann != nil {
		if ann.DestructiveHint != nil && *ann.DestructiveHint {
			return true
		}
		if ann.ReadOnlyHint != nil && !*ann.ReadOnlyHint {
			return true
		}
	}

	tokens := tokenizeMCPName(remoteName)
	if len(tokens) == 0 {
		return true
	}

	var unsafeIdx []int
	for i, tok := range tokens {
		if _, unsafe := unsafeMCPToolTokens[tok]; unsafe {
			unsafeIdx = append(unsafeIdx, i)
		}
	}
	if len(unsafeIdx) == 0 {
		return false
	}
	// Reject any tool containing multiple unsafe tokens (including repeated exempted tokens
	// such as execute_execute_query, run_run_promql, or get_sync_sync_status).
	if len(unsafeIdx) != 1 {
		return true
	}
	for _, tok := range tokens {
		if _, denied := mcpExemptionDeniedTokens[tok]; denied {
			return true
		}
	}

	idx := unsafeIdx[0]
	switch tokens[idx] {
	case "sync":
		return !isSyncReadOnlyExemption(tokens, idx)
	case "run", "execute":
		return !isObservabilityQueryExemption(tokens, idx, preset, ann)
	default:
		return true
	}
}

func isSyncReadOnlyExemption(tokens []string, syncIdx int) bool {
	if syncIdx <= 0 || syncIdx+1 >= len(tokens) {
		return false
	}
	if _, ok := mcpReadLeadingVerbs[tokens[0]]; !ok {
		return false
	}
	if _, conj := mcpConjunctionTokens[tokens[syncIdx-1]]; conj {
		return false
	}
	_, ok := mcpSyncReadNouns[tokens[syncIdx+1]]
	return ok
}

func isObservabilityQueryExemption(tokens []string, verbIdx int, preset string, ann *mcpToolAnnotations) bool {
	if verbIdx > 0 {
		if _, conj := mcpConjunctionTokens[tokens[verbIdx-1]]; conj {
			return false
		}
	}
	suffix := tokens[verbIdx+1:]
	if len(suffix) == 0 {
		return false
	}
	last := suffix[len(suffix)-1]
	if last != "query" && last != "promql" && last != "logql" {
		return false
	}
	hasExplicitLang := last == "promql" || last == "logql"
	for _, q := range suffix[:len(suffix)-1] {
		if _, ok := mcpQueryQualifiers[q]; !ok {
			return false
		}
		if q == "promql" || q == "logql" {
			hasExplicitLang = true
		}
	}
	if hasExplicitLang {
		return true
	}
	switch strings.TrimSpace(preset) {
	case config.MCPPresetPrometheus, config.MCPPresetLoki, config.MCPPresetHubble:
		return true
	}
	return ann != nil && ann.ReadOnlyHint != nil && *ann.ReadOnlyHint
}

// tokenizeMCPName splits a tool name on separator characters, camelCase, acronym
// (e.g. HTTPPost), and letter/digit (e.g. v1delete) boundaries, returning lowercased tokens.
func tokenizeMCPName(name string) []string {
	var tokens []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			tokens = append(tokens, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}

	runes := []rune(name)
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if len(cur) > 0 {
			prev := cur[len(cur)-1]
			prevDigit := unicode.IsDigit(prev)
			curDigit := unicode.IsDigit(r)
			switch {
			case prevDigit != curDigit:
				flush()
			case unicode.IsLower(prev) && unicode.IsUpper(r):
				flush()
			case unicode.IsUpper(prev) && unicode.IsUpper(r) && i+1 < len(runes) && unicode.IsLower(runes[i+1]):
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return tokens
}

// formatMCPToolName builds the deterministic exposed tool name ("devknowledge_<tool>" or
// "mcp_<server>__<tool>") with a uniform 64-character SHA-256 truncation cap.
func formatMCPToolName(serverName string, isDevKnowledge bool, remoteName string) (string, bool) {
	if strings.TrimSpace(remoteName) == "" || hasNonASCIIOrControl(remoteName) {
		return "", false
	}
	sanitizedTool := config.SanitizeMCPIdentifier(remoteName)
	if sanitizedTool == "" {
		return "", false
	}
	var fullName string
	if isDevKnowledge {
		fullName = devKnowledgeName + "_" + sanitizedTool
	} else {
		sanitizedServer := config.SanitizeMCPIdentifier(serverName)
		if sanitizedServer == "" {
			return "", false
		}
		fullName = "mcp_" + sanitizedServer + "__" + sanitizedTool
	}
	if len(fullName) > maxMCPToolNameLen {
		sum := sha256.Sum256([]byte(fullName))
		fullName = fullName[:55] + "_" + hex.EncodeToString(sum[:])[:8]
	}
	return fullName, true
}

// extractMCPToolSegment returns the tool-only segment for fallback MCP callback checks
// without ever tokenizing the server name prefix.
func extractMCPToolSegment(exposedName string) (string, bool) {
	if after, ok := strings.CutPrefix(exposedName, "mcp_"); ok {
		if idx := strings.Index(after, "__"); idx >= 0 {
			return after[idx+2:], true
		}
		return "", true
	}
	if after, ok := strings.CutPrefix(exposedName, devKnowledgeName+"_"); ok {
		return after, true
	}
	return "", false
}

type mcpSecretRedactor struct {
	scrubber *redact.Scrubber
	secrets  []string
}

func newMCPSecretRedactor(scrubber *redact.Scrubber, rawSecrets []string) *mcpSecretRedactor {
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	seen := make(map[string]struct{}, len(rawSecrets))
	filtered := make([]string, 0, len(rawSecrets))
	for _, s := range rawSecrets {
		if len(s) < minExactSecretChars {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		filtered = append(filtered, s)
	}
	sort.Slice(filtered, func(i, j int) bool {
		if len(filtered[i]) != len(filtered[j]) {
			return len(filtered[i]) > len(filtered[j])
		}
		return filtered[i] < filtered[j]
	})
	return &mcpSecretRedactor{scrubber: scrubber, secrets: filtered}
}

func (r *mcpSecretRedactor) ScrubString(s string) string {
	if s == "" {
		return ""
	}
	out := s
	if r != nil {
		for _, sec := range r.secrets {
			out = strings.ReplaceAll(out, sec, redactedValue)
		}
		if r.scrubber != nil {
			out = scrubTextFull(out, r.scrubber)
		}
	}
	return out
}

func truncateUTF8Bytes(s string, maxBytes int, suffix string) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	if len(suffix) >= maxBytes {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut]
	}
	cut := maxBytes - len(suffix)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + suffix
}

func truncateUTF8Runes(s string, maxRunes int) string {
	const suffix = "..."
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	if maxRunes <= 0 {
		return ""
	}
	suffixRunes := utf8.RuneCountInString(suffix)
	if suffixRunes >= maxRunes {
		var b strings.Builder
		n := 0
		for _, r := range s {
			if n >= maxRunes {
				break
			}
			b.WriteRune(r)
			n++
		}
		return b.String()
	}
	keep := maxRunes - suffixRunes
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= keep {
			break
		}
		b.WriteRune(r)
		n++
	}
	b.WriteString(suffix)
	return b.String()
}

func scrubAndTruncateMCPOutput(raw string, r *mcpSecretRedactor) string {
	cleaned := r.ScrubString(raw)
	return truncateUTF8Bytes(cleaned, maxMCPOutputBytes, "\n...[truncated]...")
}

func scrubAndTruncateMCPError(raw string, r *mcpSecretRedactor) string {
	cleaned := strings.TrimSpace(r.ScrubString(raw))
	cleaned = strings.ReplaceAll(cleaned, "\r", " ")
	cleaned = strings.ReplaceAll(cleaned, "\n", " ")
	return truncateUTF8Bytes(cleaned, maxMCPErrorBytes, "...")
}

func scrubAndTruncateMCPWarning(raw string, r *mcpSecretRedactor) string {
	cleaned := strings.TrimSpace(r.ScrubString(raw))
	cleaned = strings.ReplaceAll(cleaned, "\r", " ")
	cleaned = strings.ReplaceAll(cleaned, "\n", " ")
	return truncateUTF8Runes(cleaned, maxMCPWarningChars)
}
