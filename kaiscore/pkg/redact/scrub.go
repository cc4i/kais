// Package redact implements SafeProjection allowlist manifest projection and
// multi-layer secret, credential, and log scrubbing before LLM egress or storage.
package redact

import (
	"fmt"
	"math"
	"regexp"
	"strings"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

const redactedToken = "<REDACTED>"

// Options configures SafeProjection and deep scrubbing rules.
type Options struct {
	Mode             engine.RedactionMode
	AllowDeepContext bool
	CustomPatterns   []string
}

var (
	rePEMBlock = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	reJWT      = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)
	reAWSKey   = regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)
	reGCPKey   = regexp.MustCompile(`\bAIza[0-9A-Za-z\-_]{35}\b`)
	reGCPOAuth = regexp.MustCompile(`\bya29\.[0-9A-Za-z\-_.]{12,}\b`)
	reGitHub   = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9_]{20,}|github_pat_[A-Za-z0-9_]{20,})\b`)
	reSlack    = regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`)
	reSKKey    = regexp.MustCompile(`\b(?:sk-ant-[A-Za-z0-9_-]{16,}|sk-(?:proj-|live-|test-)?[A-Za-z0-9_-]{20,}|sk_live_[A-Za-z0-9_]{16,}|sk_test_[A-Za-z0-9_]{16,}|whsec_[A-Za-z0-9_]{12,})\b`)
	reBasicURL = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+:)([^/\s@]+)(@)`)
	reAuthHdr  = regexp.MustCompile(`(?i)(\bauthorization\s*[:=]\s*(?:bearer|basic|token)\s+)([^\s"',;]+)`)
	reBearer   = regexp.MustCompile(`(?i)(\bbearer\s+)([A-Za-z0-9._~+/=-]{12,})`)
	reHelmBlob = regexp.MustCompile(`(sh\.helm\.release\.v1\.[^\s=:]+[:=]\s*)([A-Za-z0-9+/=_-]{16,})`)
	reKVQuoted = regexp.MustCompile(`(?i)("?([a-z0-9_.-]*(?:secret|token|password|passwd|pwd|api[_-]?key|apikey|access[_-]?key|private[_-]?key(?:_id)?|client[_-]?secret|auth[_-]?token|dsn|conn(?:ection)?(?:_?str(?:ing)?)?|cookie|session[_-]?id|credential))"?\s*[:=]\s*)(?:"([^"]+)"|'([^']+)')`)
	reKVPlain  = regexp.MustCompile(`(?i)("?([a-z0-9_.-]*(?:secret|token|password|passwd|pwd|api[_-]?key|apikey|access[_-]?key|private[_-]?key(?:_id)?|client[_-]?secret|auth[_-]?token|dsn|conn(?:ection)?(?:_?str(?:ing)?)?|cookie|session[_-]?id|credential))"?\s*[:=]\s*)([^\s"',;}\]]+)`)

	reInlineKVQuoted = regexp.MustCompile(`(?i)((?:--)?[a-z0-9_.-]*(?:secret|token|password|passwd|pwd|api[_-]?key|apikey|access[_-]?key|private[_-]?key(?:_id)?|tls[_-]?key|signing[_-]?key|client[_-]?secret|auth(?:[_-]?token)?|bearer|dsn|conn(?:ection)?(?:_?str(?:ing)?)?|cookie|session[_-]?id|credential)"?\s*[:=]\s*)(?:"([^"]+)"|'([^']+)')`)
	reInlineKVPlain  = regexp.MustCompile(`(?i)((?:--)?[a-z0-9_.-]*(?:secret|token|password|passwd|pwd|api[_-]?key|apikey|access[_-]?key|private[_-]?key(?:_id)?|tls[_-]?key|signing[_-]?key|client[_-]?secret|auth(?:[_-]?token)?|bearer|dsn|conn(?:ection)?(?:_?str(?:ing)?)?|cookie|session[_-]?id|credential)"?\s*[:=]\s*)([^\s"',;}\]]+)`)
	reTokenRun       = regexp.MustCompile(`[A-Za-z0-9+/_-]{28,}={0,2}`)
	reHexOnly        = regexp.MustCompile(`^[0-9a-fA-F]{32,}$`)

	reSensitiveKeyName   = regexp.MustCompile(`(?i)(?:secret|token|pass|pwd|key|auth|cred|dsn|conn|private|cookie|bearer|api[_-]?key|session[_-]?id)`)
	reExactRedactedToken = regexp.MustCompile(`^<REDACTED(?::[A-Za-z0-9_ .-]+)?>$`)
	reURLUserinfo        = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/\s'"]+@`)
	reURLQuery           = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^\s'"]+?)\?[^\s'"]*`)
	reURLFragment        = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^\s'"]*?)#[^\s'"]*`)
)

func isExactRedactedToken(val string) bool {
	return reExactRedactedToken.MatchString(strings.TrimSpace(val))
}

func isNonSecretSchemaKey(key string) bool {
	k := strings.Trim(strings.TrimLeft(strings.TrimSpace(key), "-"), `"`)
	switch strings.ToLower(k) {
	case "automountserviceaccounttoken", "secretname", "secretkeyref", "configmapkeyref", "topologykey":
		return true
	default:
		return false
	}
}

func extractKVKey(prefix string) string {
	idx := strings.IndexAny(prefix, ":=")
	if idx >= 0 {
		prefix = prefix[:idx]
	}
	return strings.Trim(strings.TrimSpace(prefix), `"`)
}

// Scrubber performs compiled, concurrency-safe projection and secret scrubbing.
type Scrubber struct {
	opts   Options
	custom []*regexp.Regexp
}

// NewScrubber compiles optional custom regexes and returns a concurrency-safe Scrubber.
func NewScrubber(opts Options) (*Scrubber, error) {
	if opts.Mode == "" {
		opts.Mode = engine.RedactionSafeProjection
	}
	if !opts.Mode.Valid() {
		return nil, fmt.Errorf("invalid redaction mode %q", opts.Mode)
	}
	compiled := make([]*regexp.Regexp, 0, len(opts.CustomPatterns))
	for _, pat := range opts.CustomPatterns {
		if strings.TrimSpace(pat) == "" {
			continue
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			return nil, fmt.Errorf("compile custom redaction pattern %q: %w", pat, err)
		}
		compiled = append(compiled, re)
	}
	return &Scrubber{opts: opts, custom: compiled}, nil
}

// DefaultScrubber returns a SafeProjection scrubber with default baseline rules.
func DefaultScrubber() *Scrubber {
	return &Scrubber{opts: Options{Mode: engine.RedactionSafeProjection}}
}

// ScrubExplicitPatterns scrubs explicit credential signatures (PEM, JWT, cloud/API keys,
// basic-auth URLs, Authorization/Bearer headers, Helm blobs) and configured custom patterns
// without applying generic key-value or high-entropy token heuristics.
func (s *Scrubber) ScrubExplicitPatterns(in string) string {
	if in == "" {
		return ""
	}
	out := in
	out = rePEMBlock.ReplaceAllString(out, "<REDACTED:PEM_PRIVATE_KEY>")
	out = reJWT.ReplaceAllString(out, "<REDACTED:JWT>")
	out = reAWSKey.ReplaceAllString(out, "<REDACTED:AWS_KEY>")
	out = reGCPKey.ReplaceAllString(out, "<REDACTED:GCP_KEY>")
	out = reGCPOAuth.ReplaceAllString(out, "<REDACTED:GCP_OAUTH>")
	out = reGitHub.ReplaceAllString(out, "<REDACTED:GITHUB_TOKEN>")
	out = reSlack.ReplaceAllString(out, "<REDACTED:SLACK_TOKEN>")
	out = reSKKey.ReplaceAllString(out, "<REDACTED:API_KEY>")
	out = reBasicURL.ReplaceAllString(out, "${1}"+redactedToken+"${3}")
	out = reAuthHdr.ReplaceAllString(out, "${1}"+redactedToken)
	out = reBearer.ReplaceAllString(out, "${1}"+redactedToken)
	out = reHelmBlob.ReplaceAllString(out, "${1}<REDACTED:HELM_RELEASE>")

	if s != nil {
		for _, re := range s.custom {
			out = re.ReplaceAllString(out, "<REDACTED:CUSTOM>")
		}
	}
	return out
}

// HasExplicitSecret reports whether text contains any secret pattern matched by ScrubExplicitPatterns.
func (s *Scrubber) HasExplicitSecret(in string) bool {
	if in == "" {
		return false
	}
	return s.ScrubExplicitPatterns(in) != in
}

// ScrubInlineKV scrubs inline key=value and key: value credential assignments (including
// --tls-key, --signing-key, auth, and bearer) without invoking high-entropy token heuristics.
func (s *Scrubber) ScrubInlineKV(in string) string {
	if in == "" {
		return ""
	}
	out := scrubKVMatches(in, reInlineKVQuoted, reInlineKVPlain)
	if s != nil {
		for _, re := range s.custom {
			out = re.ReplaceAllString(out, "<REDACTED:CUSTOM>")
		}
	}
	return out
}

func scrubKVMatches(in string, quoted, plain *regexp.Regexp) string {
	out := quoted.ReplaceAllStringFunc(in, func(m string) string {
		sub := quoted.FindStringSubmatch(m)
		if len(sub) < 4 {
			return m
		}
		if isNonSecretSchemaKey(extractKVKey(sub[1])) {
			return m
		}
		val := sub[len(sub)-2]
		if val == "" {
			val = sub[len(sub)-1]
		}
		if isExactRedactedToken(val) {
			return m
		}
		return sub[1] + `"` + redactedToken + `"`
	})

	out = plain.ReplaceAllStringFunc(out, func(m string) string {
		sub := plain.FindStringSubmatch(m)
		if len(sub) < 3 {
			return m
		}
		if isNonSecretSchemaKey(extractKVKey(sub[1])) {
			return m
		}
		val := sub[len(sub)-1]
		if isExactRedactedToken(val) {
			return m
		}
		return sub[1] + redactedToken
	})
	return out
}

// ScrubText scrubs credentials, tokens, private keys, basic-auth URLs, custom
// org patterns, and standalone high-entropy secrets from arbitrary text.
func (s *Scrubber) ScrubText(in string) string {
	if in == "" {
		return ""
	}
	out := s.ScrubExplicitPatterns(in)
	out = scrubKVMatches(out, reKVQuoted, reKVPlain)
	out = scrubHighEntropyTokens(out)
	return out
}

// HasUnredactedSecret reports whether text contains any secret pattern caught by ScrubText.
func (s *Scrubber) HasUnredactedSecret(in string) bool {
	if in == "" {
		return false
	}
	return s.ScrubText(in) != in
}

// IsSensitiveKey reports whether a map or env key name matches credential patterns.
func IsSensitiveKey(key string) bool {
	return reSensitiveKeyName.MatchString(key)
}

// SanitizeURLsInText strips embedded URL userinfo credentials, query parameters,
// and fragments from any http/https/scheme URLs embedded inside arbitrary text or errors.
func SanitizeURLsInText(s string) string {
	if s == "" {
		return ""
	}
	s = reURLUserinfo.ReplaceAllString(s, "${1}<redacted>@")
	s = reURLQuery.ReplaceAllString(s, "${1}?<redacted>")
	s = reURLFragment.ReplaceAllString(s, "${1}")
	return s
}

func scrubHighEntropyTokens(in string) string {
	idxs := reTokenRun.FindAllStringIndex(in, -1)
	if len(idxs) == 0 {
		return in
	}
	var b strings.Builder
	last := 0
	for _, loc := range idxs {
		start, end := loc[0], loc[1]
		tok := in[start:end]

		// Preserve OCI image sha256/sha384/sha512 digests and already-redacted markers.
		prefixStart := max(0, start-7)
		prefix := strings.ToLower(in[prefixStart:start])
		if strings.HasSuffix(prefix, "sha256:") || strings.HasSuffix(prefix, "sha384:") || strings.HasSuffix(prefix, "sha512:") || strings.HasPrefix(tok, "REDACTED") {
			continue
		}

		isSecret := false
		if reHexOnly.MatchString(tok) && len(tok) >= 32 && shannonEntropy(tok) >= 3.4 {
			isSecret = true
		} else if len(tok) >= 32 && hasMixedClasses(tok) && shannonEntropy(tok) >= 4.2 {
			isSecret = true
		}

		if isSecret {
			b.WriteString(in[last:start])
			b.WriteString("<REDACTED:HIGH_ENTROPY>")
			last = end
		}
	}
	if last == 0 {
		return in
	}
	b.WriteString(in[last:])
	return b.String()
}

func hasMixedClasses(s string) bool {
	var lower, upper, digit bool
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
			lower = true
		case r >= 'A' && r <= 'Z':
			upper = true
		case r >= '0' && r <= '9':
			digit = true
		}
	}
	return (lower && upper && digit) || (digit && (lower || upper) && strings.ContainsAny(s, "+/="))
}

func shannonEntropy(s string) float64 {
	if len(s) == 0 {
		return 0
	}
	counts := make(map[rune]int, len(s))
	n := 0
	for _, r := range s {
		counts[r]++
		n++
	}
	var ent float64
	fn := float64(n)
	for _, c := range counts {
		p := float64(c) / fn
		ent -= p * math.Log2(p)
	}
	return ent
}
