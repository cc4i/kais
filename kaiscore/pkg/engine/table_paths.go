package engine

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

type pathSegment struct {
	key     string
	index   int
	isIndex bool
}

// ParseCustomColumnSpec parses a "HEADER:.path" or "HEADER:path" specification into header and path.
func ParseCustomColumnSpec(spec string) (header, path string, err error) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return "", "", errors.New("empty custom column spec")
	}
	rawHeader, rawPath, ok := strings.Cut(trimmed, ":")
	if !ok {
		return "", "", fmt.Errorf("invalid custom column spec %q: missing ':' separator", spec)
	}
	header = sanitizeInlineField(strings.TrimSpace(rawHeader))
	if header == "" || strings.IndexFunc(rawHeader, func(r rune) bool { return unicode.IsControl(r) }) >= 0 {
		return "", "", fmt.Errorf("invalid custom column header in %q", spec)
	}
	path = strings.TrimSpace(rawPath)
	segs, parseErr := parseFieldPathSegments(path)
	if parseErr != nil || len(segs) == 0 {
		return "", "", fmt.Errorf("invalid custom column path %q", rawPath)
	}
	return header, path, nil
}

// IsBlockedSecretPath reports whether path targets sensitive or blocked Secret fields.
func IsBlockedSecretPath(path string) bool {
	segs, err := parseFieldPathSegments(path)
	if err != nil || len(segs) == 0 {
		return true
	}
	lowerParts := make([]string, 0, len(segs))
	for _, s := range segs {
		if s.isIndex {
			continue
		}
		lp := strings.ToLower(s.key)
		if strings.Contains(lp, "last-applied-configuration") {
			return true
		}
		lowerParts = append(lowerParts, lp)
	}
	if len(lowerParts) == 0 {
		return true
	}
	if lowerParts[0] == "data" || lowerParts[0] == "stringdata" || lowerParts[0] == "binarydata" {
		return true
	}
	if len(lowerParts) == 1 && lowerParts[0] == "metadata" {
		return true
	}
	if len(lowerParts) >= 2 && lowerParts[0] == "metadata" && lowerParts[1] == "annotations" {
		return true
	}
	return false
}

// IsAllowedSecretPath enforces the strict metadata/non-secret allowlist for Secret resources.
func IsAllowedSecretPath(path string) bool {
	if IsBlockedSecretPath(path) {
		return false
	}
	segs, err := parseFieldPathSegments(path)
	if err != nil || len(segs) == 0 {
		return false
	}
	for _, s := range segs {
		if s.isIndex {
			return false
		}
	}
	norm := strings.ToLower(segs[0].key)
	if len(segs) == 1 {
		return norm == "type" || norm == "immutable"
	}
	if norm != "metadata" {
		return false
	}
	sub := strings.ToLower(segs[1].key)
	if len(segs) == 2 {
		switch sub {
		case "name", "namespace", "creationtimestamp", "uid", "resourceversion":
			return true
		default:
			return false
		}
	}
	if len(segs) == 3 && sub == "labels" {
		return segs[2].key != "" && !isSensitiveMetadataKey(segs[2].key)
	}
	return false
}

func isSensitiveMetadataKey(key string) bool {
	lk := strings.ToLower(strings.TrimSpace(key))
	if lk == "" {
		return true
	}
	sensitiveTokens := []string{
		"secret",
		"token",
		"password",
		"passwd",
		"credential",
		"private",
		"apikey",
		"api-key",
		"api_key",
		"bearer",
		"jwt",
		"cookie",
		"signing",
		"signature",
		"tls.key",
		"ssh-privatekey",
		"last-applied-configuration",
	}
	for _, tok := range sensitiveTokens {
		if strings.Contains(lk, tok) {
			return true
		}
	}
	return false
}

func parseFieldPathSegments(path string) ([]pathSegment, error) {
	s := strings.TrimSpace(path)
	for strings.HasPrefix(s, ".") {
		s = s[1:]
	}
	if s == "" {
		return nil, errors.New("empty path")
	}
	// Preserve dotted Kubernetes label/annotation keys after metadata.labels. / metadata.annotations.
	lower := strings.ToLower(s)
	for _, prefix := range []string{"metadata.labels.", "metadata.annotations."} {
		if strings.HasPrefix(lower, prefix) {
			rest := s[len(prefix):]
			if rest != "" && !strings.HasPrefix(rest, "[") && !strings.ContainsAny(rest, "[]") {
				parts := strings.Split(prefix[:len(prefix)-1], ".")
				return []pathSegment{
					{key: parts[0]},
					{key: parts[1]},
					{key: rest},
				}, nil
			}
		}
	}

	var segs []pathSegment
	i := 0
	n := len(s)
	for i < n {
		switch s[i] {
		case '.':
			i++
			if i >= n {
				return nil, errors.New("trailing dot")
			}
			if s[i] == '.' {
				return nil, errors.New("repeated dot")
			}
		case '[':
			end := strings.IndexByte(s[i+1:], ']')
			if end < 0 {
				return nil, errors.New("unclosed bracket")
			}
			inside := strings.TrimSpace(s[i+1 : i+1+end])
			i += end + 2
			if inside == "" {
				return nil, errors.New("empty bracket")
			}
			if (strings.HasPrefix(inside, "'") && strings.HasSuffix(inside, "'")) ||
				(strings.HasPrefix(inside, "\"") && strings.HasSuffix(inside, "\"")) {
				if len(inside) < 2 {
					return nil, errors.New("malformed quoted key")
				}
				unq := inside[1 : len(inside)-1]
				if unq == "" {
					return nil, errors.New("empty quoted key")
				}
				segs = append(segs, pathSegment{key: unq})
				continue
			}
			idx, err := strconv.Atoi(inside)
			if err != nil || idx < 0 {
				return nil, errors.New("invalid negative or non-integer index")
			}
			segs = append(segs, pathSegment{index: idx, isIndex: true})
		case ']':
			return nil, errors.New("unexpected closing bracket")
		default:
			start := i
			for i < n && s[i] != '.' && s[i] != '[' && s[i] != ']' {
				i++
			}
			tok := strings.TrimSpace(s[start:i])
			if tok == "" {
				return nil, errors.New("empty segment")
			}
			segs = append(segs, pathSegment{key: tok})
		}
	}
	if len(segs) == 0 {
		return nil, errors.New("empty path")
	}
	return segs, nil
}

// EvalFieldPath evaluates a dotted/indexed field path against ResourceDoc, checking direct struct fields,
// Labels, and Annotations when doc.Raw is nil and stripping last-applied-configuration unconditionally.
func EvalFieldPath(doc ResourceDoc, path string) string {
	segs, err := parseFieldPathSegments(path)
	if err != nil || len(segs) == 0 {
		return ""
	}
	for _, s := range segs {
		if !s.isIndex && (strings.EqualFold(s.key, lastAppliedAnnotation) || strings.Contains(strings.ToLower(s.key), "last-applied-configuration")) {
			return ""
		}
	}
	if v, handled := evalDocShortcut(doc, segs); handled {
		return v
	}
	if doc.Raw == nil {
		return ""
	}
	var cur any = doc.Raw
	for idx, s := range segs {
		if s.isIndex {
			sl, ok := cur.([]any)
			if !ok || s.index < 0 || s.index >= len(sl) {
				return ""
			}
			cur = sl[s.index]
			continue
		}
		m, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		// Never expose kubectl.kubernetes.io/last-applied-configuration anywhere.
		if strings.EqualFold(s.key, lastAppliedAnnotation) || strings.Contains(strings.ToLower(s.key), "last-applied-configuration") {
			return ""
		}
		next, exists := m[s.key]
		if !exists {
			// Check remainder joined by dots in case map contains dotted keys (e.g. labels/annotations inside Raw).
			if idx > 0 && idx+1 < len(segs) {
				if joined, ok := joinStringSegments(segs[idx:]); ok {
					if v, ok := m[joined]; ok {
						return formatPathValue(v)
					}
				}
			}
			return ""
		}
		cur = next
	}
	return formatPathValue(cur)
}

func joinStringSegments(segs []pathSegment) (string, bool) {
	parts := make([]string, 0, len(segs))
	for _, s := range segs {
		if s.isIndex {
			return "", false
		}
		parts = append(parts, s.key)
	}
	return strings.Join(parts, "."), true
}

func evalDocShortcut(doc ResourceDoc, segs []pathSegment) (string, bool) {
	if len(segs) == 1 && !segs[0].isIndex {
		switch segs[0].key {
		case "kind":
			if doc.Kind != "" {
				return doc.Kind, true
			}
		case "apiVersion":
			if doc.APIVersion != "" {
				return doc.APIVersion, true
			}
		}
		return "", false
	}
	if !segs[0].isIndex && segs[0].key == "metadata" && len(segs) >= 2 && !segs[1].isIndex {
		switch segs[1].key {
		case "name":
			if len(segs) == 2 && doc.Ref.Name != "" {
				return doc.Ref.Name, true
			}
		case "namespace":
			if len(segs) == 2 && doc.Ref.Namespace != "" {
				return doc.Ref.Namespace, true
			}
		case "uid":
			if len(segs) == 2 && doc.UID != "" {
				return doc.UID, true
			}
		case "resourceVersion":
			if len(segs) == 2 && doc.Version != "" {
				return doc.Version, true
			}
		case "creationTimestamp":
			if len(segs) == 2 && !doc.CreatedAt.IsZero() {
				return doc.CreatedAt.UTC().Format(time.RFC3339), true
			}
		case "labels":
			if len(segs) >= 3 {
				if key, ok := joinStringSegments(segs[2:]); ok && doc.Labels != nil {
					if v, exists := doc.Labels[key]; exists {
						return sanitizeInlineField(v), true
					}
				}
			}
		case "annotations":
			if len(segs) >= 3 {
				if key, ok := joinStringSegments(segs[2:]); ok {
					if strings.EqualFold(key, lastAppliedAnnotation) || strings.Contains(strings.ToLower(key), "last-applied-configuration") {
						return "", true
					}
					if doc.Annotations != nil {
						if v, exists := doc.Annotations[key]; exists {
							return sanitizeInlineField(v), true
						}
					}
				}
			}
		}
	}
	return "", false
}

func formatPathValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return sanitizeInlineField(x)
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		if math.Trunc(x) == x && math.Abs(x) <= 1e15 {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			if strings.EqualFold(k, lastAppliedAnnotation) || strings.Contains(strings.ToLower(k), "last-applied-configuration") {
				continue
			}
			keys = append(keys, k)
		}
		slices.Sort(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%s", sanitizeInlineField(k), formatPathValue(x[k])))
		}
		return strings.Join(parts, ",")
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			s := formatPathValue(item)
			if s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, ",")
	default:
		return sanitizeInlineField(fmt.Sprint(x))
	}
}

func sanitizeInlineField(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.TrimSpace(s))
}

// ParseQuantityMilliCPU parses a Kubernetes CPU quantity string into integer millicores.
func ParseQuantityMilliCPU(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "-") {
		return 0, false
	}
	mult := 1000.0
	numStr := s
	switch {
	case strings.HasSuffix(s, "m"):
		mult = 1.0
		numStr = s[:len(s)-1]
	case strings.HasSuffix(s, "u"):
		mult = 1e-3
		numStr = s[:len(s)-1]
	case strings.HasSuffix(s, "n"):
		mult = 1e-6
		numStr = s[:len(s)-1]
	case strings.HasSuffix(s, "k"):
		mult = 1e6
		numStr = s[:len(s)-1]
	default:
		if len(s) > 0 {
			last := s[len(s)-1]
			if (last < '0' || last > '9') && last != '.' {
				return 0, false
			}
		}
	}
	if numStr == "" {
		return 0, false
	}
	val, err := strconv.ParseFloat(numStr, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 {
		return 0, false
	}
	scaled := val * mult
	if scaled > float64(math.MaxInt64/2) {
		return 0, false
	}
	return int64(math.Round(scaled)), true
}

// ParseQuantityBytes parses a Kubernetes binary or SI memory/storage quantity string into bytes.
func ParseQuantityBytes(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "-") {
		return 0, false
	}
	type unitSuffix struct {
		suffix string
		mult   float64
	}
	units := []unitSuffix{
		{"Ei", 1024 * 1024 * 1024 * 1024 * 1024 * 1024},
		{"Pi", 1024 * 1024 * 1024 * 1024 * 1024},
		{"Ti", 1024 * 1024 * 1024 * 1024},
		{"Gi", 1024 * 1024 * 1024},
		{"Mi", 1024 * 1024},
		{"Ki", 1024},
		{"E", 1e18},
		{"P", 1e15},
		{"T", 1e12},
		{"G", 1e9},
		{"M", 1e6},
		{"k", 1e3},
		{"m", 1e-3},
	}
	mult := 1.0
	numStr := s
	matched := false
	for _, u := range units {
		if strings.HasSuffix(s, u.suffix) {
			mult = u.mult
			numStr = s[:len(s)-len(u.suffix)]
			matched = true
			break
		}
	}
	if !matched && len(s) > 0 {
		last := s[len(s)-1]
		if (last < '0' || last > '9') && last != '.' {
			return 0, false
		}
	}
	if numStr == "" {
		return 0, false
	}
	val, err := strconv.ParseFloat(numStr, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 {
		return 0, false
	}
	scaled := val * mult
	if scaled > float64(math.MaxInt64/2) {
		return 0, false
	}
	return int64(math.Round(scaled)), true
}

// ParseQuantityDecimal parses a non-negative Kubernetes decimal or binary-IEC quantity string into a float64 count.
func ParseQuantityDecimal(raw string) (float64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "-") {
		return 0, false
	}
	type unitSuffix struct {
		suffix string
		mult   float64
	}
	units := []unitSuffix{
		{"Ei", 1024 * 1024 * 1024 * 1024 * 1024 * 1024},
		{"Pi", 1024 * 1024 * 1024 * 1024 * 1024},
		{"Ti", 1024 * 1024 * 1024 * 1024},
		{"Gi", 1024 * 1024 * 1024},
		{"Mi", 1024 * 1024},
		{"Ki", 1024},
		{"E", 1e18},
		{"P", 1e15},
		{"T", 1e12},
		{"G", 1e9},
		{"M", 1e6},
		{"k", 1e3},
		{"m", 1e-3},
		{"u", 1e-6},
		{"n", 1e-9},
	}
	mult := 1.0
	numStr := s
	matched := false
	for _, u := range units {
		if strings.HasSuffix(s, u.suffix) {
			mult = u.mult
			numStr = s[:len(s)-len(u.suffix)]
			matched = true
			break
		}
	}
	if !matched && len(s) > 0 {
		last := s[len(s)-1]
		if (last < '0' || last > '9') && last != '.' {
			return 0, false
		}
	}
	if numStr == "" {
		return 0, false
	}
	val, err := strconv.ParseFloat(numStr, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 {
		return 0, false
	}
	scaled := val * mult
	if math.IsNaN(scaled) || math.IsInf(scaled, 0) {
		return 0, false
	}
	return scaled, true
}

// EffectiveCreatedAt returns doc.CreatedAt or parses metadata.creationTimestamp when zero.
func EffectiveCreatedAt(doc ResourceDoc) time.Time {
	if !doc.CreatedAt.IsZero() {
		return doc.CreatedAt
	}
	raw := strings.TrimSpace(stringAt(doc.Raw, "metadata", "creationTimestamp"))
	if raw == "" {
		return time.Time{}
	}
	if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return ts
	}
	if ts, err := time.Parse(time.RFC3339, raw); err == nil {
		return ts
	}
	return time.Time{}
}

func formatCompactDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int64(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int64(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int64(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int64(d.Hours()/24))
	}
}

func formatAgeSince(ts, now time.Time) (string, int64, bool) {
	if ts.IsZero() {
		return "-", 0, false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	d := now.Sub(ts)
	if d < 0 {
		d = 0
	}
	return formatCompactDuration(d), d.Nanoseconds(), true
}

func formatMilliCPU(m int64, ok bool) string {
	if !ok {
		return "-"
	}
	return fmt.Sprintf("%dm", m)
}

func formatBytesCompact(b int64, ok bool) string {
	if !ok || b < 0 {
		return "-"
	}
	const (
		ki = int64(1) << 10
		mi = int64(1) << 20
		gi = int64(1) << 30
		ti = int64(1) << 40
	)
	switch {
	case b >= ti && (b%ti == 0 || b >= 10*ti):
		return fmt.Sprintf("%dTi", b/ti)
	case b >= gi && (b%gi == 0 || b >= 10*gi):
		return fmt.Sprintf("%dGi", b/gi)
	case b >= mi && (b%mi == 0 || b >= 10*mi):
		return fmt.Sprintf("%dMi", b/mi)
	case b >= ki && (b%ki == 0 || b >= 10*ki):
		return fmt.Sprintf("%dKi", b/ki)
	case b >= gi:
		return fmt.Sprintf("%dMi", b/mi)
	case b >= mi:
		return fmt.Sprintf("%dMi", b/mi)
	case b >= ki:
		return fmt.Sprintf("%dKi", b/ki)
	default:
		return fmt.Sprintf("%dB", b)
	}
}
