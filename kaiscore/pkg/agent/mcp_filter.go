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
}

func hasNonASCIIOrControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r > 0x7e {
			return true
		}
	}
	return false
}

// isUnsafeMCPTool reports whether a remote MCP tool must be blocked under unconditional
// read-only enforcement using ASCII hygiene, MCP ToolAnnotations, and token-aware verb matching.
func isUnsafeMCPTool(remoteName string, ann *mcpToolAnnotations) bool {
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
	for _, tok := range tokenizeMCPName(remoteName) {
		if _, unsafe := unsafeMCPToolTokens[tok]; unsafe {
			return true
		}
	}
	return false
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
