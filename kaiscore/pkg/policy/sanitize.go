package policy

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

const (
	auditRedactedToken    = "<REDACTED>"
	lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"
	maxBinaryDataDecode   = 1 << 20 // Kubernetes ConfigMap 1 MiB limit; larger entries fail closed.
)

var exactRedactedTokenRe = regexp.MustCompile(`^<REDACTED(?::[A-Za-z0-9_ .-]+)?>$`)

var serverMetadataKeys = []string{
	"resourceVersion",
	"uid",
	"generation",
	"creationTimestamp",
	"managedFields",
	"selfLink",
	"deletionTimestamp",
	"deletionGracePeriodSeconds",
}

// IsSecretGVR reports whether gvr refers to canonical core v1 Secrets (including singular,
// plural, case-folded, empty-version, and subresource forms like secrets/status).
func IsSecretGVR(gvr engine.GVR) bool {
	group := strings.ToLower(strings.TrimSpace(gvr.Group))
	version := strings.ToLower(strings.TrimSpace(gvr.Version))
	res := strings.ToLower(strings.TrimSpace(gvr.Resource))
	if group != "" && group != "core" {
		return false
	}
	if version != "" && version != "v1" {
		return false
	}
	return res == "secret" || res == "secrets" || strings.HasPrefix(res, "secrets/")
}

// SanitizeManifestForAudit deep-copies raw, strips server-managed metadata and status,
// scrubs credentials structurally, and serializes 2-space YAML.
func SanitizeManifestForAudit(gvr engine.GVR, raw map[string]any, scrubber *redact.Scrubber) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	cp := normalizeMapAny(raw)
	stripServerFields(cp)
	if len(cp) == 0 {
		return "", nil
	}
	sanitizeObjectInPlace(cp, gvr, scrubber)
	if len(cp) == 0 {
		return "", nil
	}
	return encodeYAML2Space(cp)
}

// SanitizeYAMLForAudit parses single-document YAML, strips server-managed fields,
// scrubs credentials structurally, and serializes 2-space YAML. Empty input yields ("", nil).
func SanitizeYAMLForAudit(gvr engine.GVR, yamlText string, scrubber *redact.Scrubber) (string, error) {
	if strings.TrimSpace(yamlText) == "" {
		return "", nil
	}
	obj, err := parseSingleYAMLMap(yamlText)
	if err != nil {
		return "", err
	}
	if len(obj) == 0 {
		return "", nil
	}
	return SanitizeManifestForAudit(gvr, obj, scrubber)
}

// ScrubPatchForAudit structurally scrubs a JSON patch (object merge/strategic patch or
// RFC 6902 JSON Patch array) without stripping metadata or status and serializes compact
// JSON with HTML escaping disabled. Malformed JSON is normalized to "{}".
func ScrubPatchForAudit(gvr engine.GVR, patch []byte, scrubber *redact.Scrubber) string {
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	trimmed := bytes.TrimSpace(patch)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		ops, err := decodeJSONPatchOps(trimmed)
		if err != nil {
			return "{}"
		}
		for _, op := range ops {
			if val, hasVal := op["value"]; hasVal {
				op["value"] = sanitizeAnyValue(val, gvr, scrubber)
			}
		}
		out, err := encodeJSONNoEscape(ops)
		if err != nil {
			return "{}"
		}
		return string(out)
	}
	obj, err := decodeJSONObject(patch)
	if err != nil || obj == nil {
		return "{}"
	}
	sanitizeObjectInPlace(obj, gvr, scrubber)
	out, err := encodeJSONNoEscape(obj)
	if err != nil {
		return "{}"
	}
	return string(out)
}

// PatchHasStructuralSecret reports whether a JSON object or RFC 6902 JSON Patch array
// carries unredacted credentials. RFC 7396 null tombstones and "<REDACTED" markers are ignored.
func PatchHasStructuralSecret(gvr engine.GVR, patch []byte, scrubber *redact.Scrubber) (bool, error) {
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	trimmed := bytes.TrimSpace(patch)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		ops, err := decodeJSONPatchOps(trimmed)
		if err != nil {
			return false, err
		}
		for _, op := range ops {
			pathStr, _ := op["path"].(string)
			val, hasVal := op["value"]
			if !hasVal || val == nil {
				continue
			}
			// Check if JSON pointer targets a sensitive key (e.g. /data/apiKey or /spec/.../password).
			if segs := strings.Split(strings.Trim(pathStr, "/"), "/"); len(segs) > 0 {
				lastSeg := segs[len(segs)-1]
				if redact.IsSensitiveKey(lastSeg) {
					if s, ok := val.(string); ok && strings.TrimSpace(s) != "" && !strings.Contains(s, "<REDACTED") {
						return true, nil
					}
				}
			}
			if valueHasStructuralSecret(val, gvr, scrubber) {
				return true, nil
			}
		}
		return false, nil
	}
	obj, err := decodeJSONObject(patch)
	if err != nil {
		return false, err
	}
	return objectHasStructuralSecret(obj, gvr, scrubber), nil
}

func decodeJSONPatchOps(patch []byte) ([]map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(patch))
	dec.UseNumber()
	var ops []map[string]any
	if err := dec.Decode(&ops); err != nil {
		return nil, fmt.Errorf("decode JSON patch array: %w", err)
	}
	if ops == nil {
		return nil, errors.New("JSON patch array must not be null")
	}
	return ops, nil
}

func sanitizeAnyValue(v any, gvr engine.GVR, scrubber *redact.Scrubber) any {
	switch tv := v.(type) {
	case map[string]any:
		sanitizeObjectInPlace(tv, gvr, scrubber)
		return tv
	case []any:
		for i, item := range tv {
			tv[i] = sanitizeAnyValue(item, gvr, scrubber)
		}
		return tv
	case string:
		return scrubber.ScrubText(scrubber.ScrubInlineKV(tv))
	default:
		return v
	}
}

func valueHasStructuralSecret(v any, gvr engine.GVR, scrubber *redact.Scrubber) bool {
	switch tv := v.(type) {
	case map[string]any:
		return objectHasStructuralSecret(tv, gvr, scrubber)
	case []any:
		for _, item := range tv {
			if valueHasStructuralSecret(item, gvr, scrubber) {
				return true
			}
		}
		return false
	case string:
		if strings.TrimSpace(tv) == "" || strings.Contains(tv, "<REDACTED") {
			return false
		}
		return scrubber.HasExplicitSecret(tv) || scrubber.ScrubInlineKV(tv) != tv
	default:
		return false
	}
}

// YAMLHasStructuralSecret inspects raw single-document YAML (prior to metadata stripping)
// for unredacted credentials. Rejects malformed, non-mapping, or multi-document YAML.
func YAMLHasStructuralSecret(gvr engine.GVR, yamlText string, scrubber *redact.Scrubber) (bool, error) {
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	if strings.TrimSpace(yamlText) == "" {
		return false, nil
	}
	obj, err := parseSingleYAMLMap(yamlText)
	if err != nil {
		return false, err
	}
	if len(obj) == 0 {
		return false, nil
	}
	return objectHasStructuralSecret(obj, gvr, scrubber), nil
}

// JSONContainsRedacted inspects decoded JSON string leaves and keys for "<REDACTED",
// catching both literal "<REDACTED" and HTML-escaped "\u003cREDACTED" encodings.
func JSONContainsRedacted(data []byte) bool {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return false
	}
	var decoded any
	if err := json.Unmarshal(trimmed, &decoded); err != nil {
		low := strings.ToLower(string(trimmed))
		return strings.Contains(string(trimmed), "<REDACTED") || strings.Contains(low, `\u003credacted`)
	}
	return valueContainsRedacted(decoded)
}

func yamlContainsRedacted(yamlText string) bool {
	if strings.Contains(yamlText, "<REDACTED") || strings.Contains(strings.ToLower(yamlText), `\u003credacted`) {
		return true
	}
	obj, err := parseSingleYAMLMap(yamlText)
	if err != nil {
		return false
	}
	return valueContainsRedacted(obj)
}

func valueContainsRedacted(v any) bool {
	switch x := v.(type) {
	case string:
		return strings.Contains(x, "<REDACTED")
	case map[string]any:
		for k, mv := range x {
			if strings.Contains(k, "<REDACTED") || valueContainsRedacted(mv) {
				return true
			}
		}
	case []any:
		for _, item := range x {
			if valueContainsRedacted(item) {
				return true
			}
		}
	}
	return false
}

// BuildUnifiedDiff computes a line-by-line diff between before and after and scrubs
// credentials while preserving non-secret Kubernetes schema keys and OCI/hex digests.
func BuildUnifiedDiff(before, after string, scrubber *redact.Scrubber) string {
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	raw := computeLineDiff(before, after)
	return scrubUnifiedDiff(raw, scrubber)
}

func scrubUnifiedDiff(diff string, scrubber *redact.Scrubber) string {
	if diff == "" {
		return ""
	}
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	lines := strings.Split(diff, "\n")
	for i, line := range lines {
		if line == "" {
			continue
		}
		prefix := ""
		body := line
		if strings.HasPrefix(line, "+ ") || strings.HasPrefix(line, "- ") {
			prefix = line[:2]
			body = line[2:]
		}
		body = scrubber.ScrubExplicitPatterns(body)
		body = scrubber.ScrubInlineKV(body)
		lines[i] = prefix + body
	}
	return strings.Join(lines, "\n")
}

// computeLineDiff computes an ordered LCS line diff so swapped/reordered YAML lines
// (such as swapped container port names) always surface accurate "-" and "+" hunks.
func computeLineDiff(before, after string) string {
	bLines := strings.Split(before, "\n")
	aLines := strings.Split(after, "\n")
	prefix := 0
	for prefix < len(bLines) && prefix < len(aLines) && bLines[prefix] == aLines[prefix] {
		prefix++
	}
	bEnd, aEnd := len(bLines), len(aLines)
	for bEnd > prefix && aEnd > prefix && bLines[bEnd-1] == aLines[aEnd-1] {
		bEnd--
		aEnd--
	}
	bMid := bLines[prefix:bEnd]
	aMid := aLines[prefix:aEnd]
	m, n := len(bMid), len(aMid)
	if m == 0 && n == 0 {
		return ""
	}
	const maxLCSCells = 2_000_000
	if m*n > maxLCSCells {
		var out strings.Builder
		for _, l := range bMid {
			if l != "" {
				out.WriteString("- " + l + "\n")
			}
		}
		for _, l := range aMid {
			if l != "" {
				out.WriteString("+ " + l + "\n")
			}
		}
		return out.String()
	}

	dp := make([]int, (m+1)*(n+1))
	stride := n + 1
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if bMid[i] == aMid[j] {
				dp[i*stride+j] = dp[(i+1)*stride+(j+1)] + 1
			} else if dp[(i+1)*stride+j] >= dp[i*stride+(j+1)] {
				dp[i*stride+j] = dp[(i+1)*stride+j]
			} else {
				dp[i*stride+j] = dp[i*stride+(j+1)]
			}
		}
	}

	var out strings.Builder
	i, j := 0, 0
	for i < m && j < n {
		switch {
		case bMid[i] == aMid[j]:
			i++
			j++
		case dp[(i+1)*stride+j] >= dp[i*stride+(j+1)]:
			if bMid[i] != "" {
				out.WriteString("- " + bMid[i] + "\n")
			}
			i++
		default:
			if aMid[j] != "" {
				out.WriteString("+ " + aMid[j] + "\n")
			}
			j++
		}
	}
	for ; i < m; i++ {
		if bMid[i] != "" {
			out.WriteString("- " + bMid[i] + "\n")
		}
	}
	for ; j < n; j++ {
		if aMid[j] != "" {
			out.WriteString("+ " + aMid[j] + "\n")
		}
	}
	return out.String()
}

// ComputeRFC7396RollbackPatch computes a recursive RFC 7396 JSON Merge Patch transforming
// live into before, emitting null tombstones for keys added since before and normalizing
// numeric types (int/int64/float64) before comparison. Equal maps return "{}".
func ComputeRFC7396RollbackPatch(live, before map[string]any) ([]byte, error) {
	liveNorm, err := normalizeViaJSON(live)
	if err != nil {
		return nil, fmt.Errorf("normalize live manifest: %w", err)
	}
	beforeNorm, err := normalizeViaJSON(before)
	if err != nil {
		return nil, fmt.Errorf("normalize pre-apply manifest: %w", err)
	}
	diff := rfc7396DiffMap(liveNorm, beforeNorm)
	if len(diff) == 0 {
		return []byte("{}"), nil
	}
	return encodeJSONNoEscape(diff)
}

func rfc7396DiffMap(live, before map[string]any) map[string]any {
	patch := make(map[string]any)
	for k := range live {
		if _, exists := before[k]; !exists {
			patch[k] = nil
		}
	}
	for k, bv := range before {
		lv, exists := live[k]
		if !exists {
			patch[k] = bv
			continue
		}
		lMap, lIsMap := lv.(map[string]any)
		bMap, bIsMap := bv.(map[string]any)
		if lIsMap && bIsMap {
			if len(bMap) == 0 && len(lMap) == 0 {
				continue
			}
			sub := rfc7396DiffMap(lMap, bMap)
			if len(sub) > 0 {
				patch[k] = sub
			}
			continue
		}
		if !reflect.DeepEqual(lv, bv) {
			patch[k] = bv
		}
	}
	return patch
}

// InjectResourceVersion injects metadata.resourceVersion=expectedRV into a JSON object patch,
// or strips metadata.resourceVersion (and empty metadata if stripping emptied it) when expectedRV == "".
func InjectResourceVersion(patch []byte, expectedRV string) ([]byte, error) {
	rv := strings.TrimSpace(expectedRV)
	trimmed := bytes.TrimSpace(patch)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		ops, err := decodeJSONPatchOps(trimmed)
		if err != nil {
			return nil, err
		}
		if rv == "" {
			return encodeJSONNoEscape(ops)
		}
		testOp := map[string]any{
			"op":    "test",
			"path":  "/metadata/resourceVersion",
			"value": rv,
		}
		pinned := make([]map[string]any, 0, len(ops)+1)
		pinned = append(pinned, testOp)
		pinned = append(pinned, ops...)
		return encodeJSONNoEscape(pinned)
	}
	obj, err := decodeJSONObject(patch)
	if err != nil {
		return nil, err
	}
	rawMeta, hasMeta := obj["metadata"]
	if hasMeta {
		metaMap, ok := rawMeta.(map[string]any)
		if !ok {
			return nil, errors.New("patch metadata must be a JSON object")
		}
		if rv == "" {
			if _, hadRV := metaMap["resourceVersion"]; hadRV {
				delete(metaMap, "resourceVersion")
				if len(metaMap) == 0 {
					delete(obj, "metadata")
				}
			}
		} else {
			metaMap["resourceVersion"] = rv
		}
	} else if rv != "" {
		obj["metadata"] = map[string]any{"resourceVersion": rv}
	}
	return encodeJSONNoEscape(obj)
}

// ---------------------------------------------------------------------------
// Structural sanitization & secret inspection helpers
// ---------------------------------------------------------------------------

func stripServerFields(obj map[string]any) {
	delete(obj, "status")
	if meta, ok := obj["metadata"].(map[string]any); ok {
		for _, k := range serverMetadataKeys {
			delete(meta, k)
		}
		stripLastAppliedAnnotation(meta)
	}
	if spec, ok := obj["spec"].(map[string]any); ok {
		if tmpl, ok := spec["template"].(map[string]any); ok {
			if meta, ok := tmpl["metadata"].(map[string]any); ok {
				stripLastAppliedAnnotation(meta)
			}
		}
		if jt, ok := spec["jobTemplate"].(map[string]any); ok {
			if jSpec, ok := jt["spec"].(map[string]any); ok {
				if tmpl, ok := jSpec["template"].(map[string]any); ok {
					if meta, ok := tmpl["metadata"].(map[string]any); ok {
						stripLastAppliedAnnotation(meta)
					}
				}
			}
		}
	}
}

func stripLastAppliedAnnotation(meta map[string]any) {
	anns, ok := meta["annotations"].(map[string]any)
	if !ok {
		return
	}
	if _, existed := anns[lastAppliedAnnotation]; existed {
		delete(anns, lastAppliedAnnotation)
		if len(anns) == 0 {
			delete(meta, "annotations")
		}
	}
}

func isSecretObject(obj map[string]any, gvr engine.GVR) bool {
	if IsSecretGVR(gvr) {
		return true
	}
	if strings.EqualFold(stringField(obj, "kind"), "Secret") {
		return true
	}
	if _, hasStringData := obj["stringData"]; hasStringData {
		return true
	}
	return false
}

func isConfigMapObject(obj map[string]any, gvr engine.GVR) bool {
	if isSecretObject(obj, gvr) {
		return false
	}
	if strings.EqualFold(gvr.Resource, "configmaps") && (gvr.Group == "" || strings.EqualFold(gvr.Group, "core")) {
		return true
	}
	if strings.EqualFold(stringField(obj, "kind"), "ConfigMap") {
		return true
	}
	if _, hasData := obj["data"]; hasData {
		return true
	}
	if _, hasBin := obj["binaryData"]; hasBin {
		return true
	}
	return false
}

func sanitizeObjectInPlace(obj map[string]any, gvr engine.GVR, scrubber *redact.Scrubber) {
	if isSecretObject(obj, gvr) {
		for _, field := range []string{"data", "stringData"} {
			if m, ok := obj[field].(map[string]any); ok {
				for k, v := range m {
					if v != nil {
						m[k] = auditRedactedToken
					}
				}
			}
		}
	} else if isConfigMapObject(obj, gvr) {
		if m, ok := obj["data"].(map[string]any); ok {
			for k, v := range m {
				if v == nil {
					continue
				}
				s, isStr := v.(string)
				if isStr && (s == "" || isRedactedToken(s)) {
					continue
				}
				if redact.IsSensitiveKey(k) {
					m[k] = auditRedactedToken
					continue
				}
				if isStr {
					m[k] = scrubNonSecretString(s, scrubber)
				}
			}
		}
		if m, ok := obj["binaryData"].(map[string]any); ok {
			for k, v := range m {
				if v == nil {
					continue
				}
				s, isStr := v.(string)
				if isStr && (s == "" || isRedactedToken(s)) {
					continue
				}
				if redact.IsSensitiveKey(k) {
					m[k] = auditRedactedToken
					continue
				}
				if isStr {
					if binaryDataContainsSecret(s, scrubber) {
						m[k] = auditRedactedToken
					} else {
						m[k] = scrubNonSecretString(s, scrubber)
					}
				}
			}
		}
	}

	if meta, ok := obj["metadata"].(map[string]any); ok {
		sanitizeMetadataAnnotations(meta, scrubber)
	}
	if spec, ok := obj["spec"].(map[string]any); ok {
		sanitizePodSpecInPlace(spec, scrubber)
		if tmpl, ok := spec["template"].(map[string]any); ok {
			if meta, ok := tmpl["metadata"].(map[string]any); ok {
				sanitizeMetadataAnnotations(meta, scrubber)
			}
			if podSpec, ok := tmpl["spec"].(map[string]any); ok {
				sanitizePodSpecInPlace(podSpec, scrubber)
			}
		}
		if jt, ok := spec["jobTemplate"].(map[string]any); ok {
			if jSpec, ok := jt["spec"].(map[string]any); ok {
				if tmpl, ok := jSpec["template"].(map[string]any); ok {
					if meta, ok := tmpl["metadata"].(map[string]any); ok {
						sanitizeMetadataAnnotations(meta, scrubber)
					}
					if podSpec, ok := tmpl["spec"].(map[string]any); ok {
						sanitizePodSpecInPlace(podSpec, scrubber)
					}
				}
			}
		}
	}

	// Scrub remaining arbitrary leaves (labels, CRD fields, etc.) without touching K8s schema keys.
	scrubGenericLeaves(obj, "", scrubber)
}

func sanitizeMetadataAnnotations(meta map[string]any, scrubber *redact.Scrubber) {
	anns, ok := meta["annotations"].(map[string]any)
	if !ok {
		return
	}
	for k, v := range anns {
		if v == nil {
			continue
		}
		s, isStr := v.(string)
		if isStr && (s == "" || isRedactedToken(s)) {
			continue
		}
		if redact.IsSensitiveKey(k) && !isNonSecretK8sSchemaKey(k) {
			anns[k] = auditRedactedToken
			continue
		}
		if isStr {
			anns[k] = scrubNonSecretString(s, scrubber)
		}
	}
}

func sanitizePodSpecInPlace(spec map[string]any, scrubber *redact.Scrubber) {
	for _, field := range []string{"containers", "initContainers", "ephemeralContainers"} {
		list, ok := spec[field].([]any)
		if !ok {
			continue
		}
		for _, item := range list {
			cm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if envs, ok := cm["env"].([]any); ok {
				for _, e := range envs {
					em, ok := e.(map[string]any)
					if !ok {
						continue
					}
					envName := stringField(em, "name")
					if val, ok := em["value"].(string); ok && val != "" {
						if redact.IsSensitiveKey(envName) && !isRedactedToken(val) {
							em["value"] = auditRedactedToken
						} else {
							em["value"] = scrubNonSecretString(val, scrubber)
						}
					}
				}
			}
			for _, argField := range []string{"command", "args"} {
				if arr, ok := cm[argField].([]any); ok {
					sanitizeArgSliceAny(arr, scrubber)
				}
			}
		}
	}
}

func sanitizeArgSliceAny(args []any, scrubber *redact.Scrubber) {
	nextSensitive := false
	for i, item := range args {
		s, ok := item.(string)
		if !ok {
			nextSensitive = false
			continue
		}
		args[i], nextSensitive = sanitizeSingleArg(s, nextSensitive, scrubber)
	}
}

func sanitizeSingleArg(arg string, prevFlagSensitive bool, scrubber *redact.Scrubber) (string, bool) {
	if prevFlagSensitive {
		if arg == "" || isRedactedToken(arg) {
			return arg, false
		}
		return auditRedactedToken, false
	}
	if strings.HasPrefix(arg, "-") {
		if eqIdx := strings.IndexByte(arg, '='); eqIdx > 0 {
			flagName := strings.TrimLeft(arg[:eqIdx], "-")
			val := arg[eqIdx+1:]
			if isSensitiveCLIFlag(flagName) && val != "" && !isRedactedToken(val) {
				return arg[:eqIdx+1] + auditRedactedToken, false
			}
			return scrubNonSecretString(arg, scrubber), false
		}
		flagName := strings.TrimLeft(arg, "-")
		if isSensitiveCLIFlag(flagName) {
			return arg, true
		}
	}
	return scrubNonSecretString(arg, scrubber), false
}

func isSensitiveCLIFlag(flag string) bool {
	if flag == "" || isNonSecretK8sSchemaKey(flag) {
		return false
	}
	return redact.IsSensitiveKey(flag)
}

func scrubGenericLeaves(v any, parentKey string, scrubber *redact.Scrubber) any {
	switch x := v.(type) {
	case string:
		if x == "" || isRedactedToken(x) {
			return x
		}
		return scrubNonSecretString(x, scrubber)
	case map[string]any:
		for k, mv := range x {
			if mv == nil {
				continue
			}
			// Preserve Secret/ConfigMap/annotation/container handled leaves while scrubbing arbitrary CRD/label strings.
			if s, ok := mv.(string); ok {
				if s == "" || isRedactedToken(s) {
					continue
				}
				if shouldRedactArbitraryKey(parentKey, k) {
					x[k] = auditRedactedToken
					continue
				}
				x[k] = scrubNonSecretString(s, scrubber)
				continue
			}
			x[k] = scrubGenericLeaves(mv, k, scrubber)
		}
		return x
	case []any:
		for i, item := range x {
			x[i] = scrubGenericLeaves(item, parentKey, scrubber)
		}
		return x
	default:
		return v
	}
}

func objectHasStructuralSecret(obj map[string]any, gvr engine.GVR, scrubber *redact.Scrubber) bool {
	if isSecretObject(obj, gvr) {
		for _, field := range []string{"data", "stringData"} {
			if m, ok := obj[field].(map[string]any); ok {
				for _, v := range m {
					if v == nil {
						continue
					}
					if s, ok := v.(string); ok {
						if s != "" && !isRedactedToken(s) {
							return true
						}
					} else {
						return true
					}
				}
			}
		}
	} else if isConfigMapObject(obj, gvr) {
		if m, ok := obj["data"].(map[string]any); ok {
			for k, v := range m {
				if v == nil {
					continue
				}
				s := fmt.Sprint(v)
				if s == "" || isRedactedToken(s) {
					continue
				}
				if redact.IsSensitiveKey(k) || stringHasSecret(s, scrubber) {
					return true
				}
			}
		}
		if m, ok := obj["binaryData"].(map[string]any); ok {
			for k, v := range m {
				if v == nil {
					continue
				}
				s := fmt.Sprint(v)
				if s == "" || isRedactedToken(s) {
					continue
				}
				if redact.IsSensitiveKey(k) || binaryDataContainsSecret(s, scrubber) || stringHasSecret(s, scrubber) {
					return true
				}
			}
		}
	}

	if meta, ok := obj["metadata"].(map[string]any); ok {
		if metadataAnnotationsHaveSecret(meta, scrubber) {
			return true
		}
	}
	if spec, ok := obj["spec"].(map[string]any); ok {
		if podSpecHasSecret(spec, scrubber) {
			return true
		}
		if tmpl, ok := spec["template"].(map[string]any); ok {
			if meta, ok := tmpl["metadata"].(map[string]any); ok && metadataAnnotationsHaveSecret(meta, scrubber) {
				return true
			}
			if podSpec, ok := tmpl["spec"].(map[string]any); ok && podSpecHasSecret(podSpec, scrubber) {
				return true
			}
		}
		if jt, ok := spec["jobTemplate"].(map[string]any); ok {
			if jSpec, ok := jt["spec"].(map[string]any); ok {
				if tmpl, ok := jSpec["template"].(map[string]any); ok {
					if meta, ok := tmpl["metadata"].(map[string]any); ok && metadataAnnotationsHaveSecret(meta, scrubber) {
						return true
					}
					if podSpec, ok := tmpl["spec"].(map[string]any); ok && podSpecHasSecret(podSpec, scrubber) {
						return true
					}
				}
			}
		}
	}
	return genericLeavesHaveSecret(obj, "", scrubber)
}

func metadataAnnotationsHaveSecret(meta map[string]any, scrubber *redact.Scrubber) bool {
	anns, ok := meta["annotations"].(map[string]any)
	if !ok {
		return false
	}
	for k, v := range anns {
		if v == nil {
			continue
		}
		s := fmt.Sprint(v)
		if s == "" || isRedactedToken(s) {
			continue
		}
		if redact.IsSensitiveKey(k) && !isNonSecretK8sSchemaKey(k) {
			return true
		}
		if stringHasSecret(s, scrubber) {
			return true
		}
	}
	return false
}

func podSpecHasSecret(spec map[string]any, scrubber *redact.Scrubber) bool {
	for _, field := range []string{"containers", "initContainers", "ephemeralContainers"} {
		list, ok := spec[field].([]any)
		if !ok {
			continue
		}
		for _, item := range list {
			cm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if envs, ok := cm["env"].([]any); ok {
				for _, e := range envs {
					em, ok := e.(map[string]any)
					if !ok {
						continue
					}
					envName := stringField(em, "name")
					if val, ok := em["value"].(string); ok && val != "" && !isRedactedToken(val) {
						if redact.IsSensitiveKey(envName) || stringHasSecret(val, scrubber) {
							return true
						}
					}
				}
			}
			for _, argField := range []string{"command", "args"} {
				if arr, ok := cm[argField].([]any); ok && argSliceAnyHasSecret(arr, scrubber) {
					return true
				}
			}
		}
	}
	return false
}

func argSliceAnyHasSecret(args []any, scrubber *redact.Scrubber) bool {
	nextSensitive := false
	for _, item := range args {
		s, ok := item.(string)
		if !ok {
			nextSensitive = false
			continue
		}
		var has bool
		has, nextSensitive = singleArgHasSecret(s, nextSensitive, scrubber)
		if has {
			return true
		}
	}
	return false
}

func singleArgHasSecret(arg string, prevFlagSensitive bool, scrubber *redact.Scrubber) (bool, bool) {
	if prevFlagSensitive {
		if arg != "" && !isRedactedToken(arg) {
			return true, false
		}
		return false, false
	}
	if strings.HasPrefix(arg, "-") {
		if eqIdx := strings.IndexByte(arg, '='); eqIdx > 0 {
			flagName := strings.TrimLeft(arg[:eqIdx], "-")
			val := arg[eqIdx+1:]
			if isSensitiveCLIFlag(flagName) && val != "" && !isRedactedToken(val) {
				return true, false
			}
			return stringHasSecret(arg, scrubber), false
		}
		flagName := strings.TrimLeft(arg, "-")
		if isSensitiveCLIFlag(flagName) {
			return false, true
		}
	}
	return stringHasSecret(arg, scrubber), false
}

func genericLeavesHaveSecret(v any, parentKey string, scrubber *redact.Scrubber) bool {
	switch x := v.(type) {
	case string:
		if x == "" || isRedactedToken(x) {
			return false
		}
		return stringHasSecret(x, scrubber)
	case map[string]any:
		for k, mv := range x {
			if mv == nil {
				continue
			}
			if s, ok := mv.(string); ok {
				if s == "" || isRedactedToken(s) {
					continue
				}
				if shouldRedactArbitraryKey(parentKey, k) || stringHasSecret(s, scrubber) {
					return true
				}
				continue
			}
			if genericLeavesHaveSecret(mv, k, scrubber) {
				return true
			}
		}
	case []any:
		for _, item := range x {
			if genericLeavesHaveSecret(item, parentKey, scrubber) {
				return true
			}
		}
	}
	return false
}

func shouldRedactArbitraryKey(parentKey, key string) bool {
	if isNonSecretK8sSchemaKey(key) {
		return false
	}
	if strings.EqualFold(key, "key") {
		switch strings.ToLower(parentKey) {
		case "secretkeyref", "configmapkeyref", "tolerations", "matchexpressions", "matchfields", "items", "fieldref", "resourcefieldref":
			return false
		}
	}
	// Do not re-flag standard K8s container env entries ("value" is handled by env[].name).
	if strings.EqualFold(key, "value") || strings.EqualFold(key, "name") {
		return false
	}
	// Restrict generic key-name redaction to unambiguous credential keys (excluding bare "key"/"conn" on arbitrary structs).
	low := strings.ToLower(key)
	switch {
	case strings.Contains(low, "password"),
		strings.Contains(low, "passwd"),
		strings.Contains(low, "pwd"),
		strings.Contains(low, "secret"),
		strings.Contains(low, "token"),
		strings.Contains(low, "apikey"),
		strings.Contains(low, "api_key"),
		strings.Contains(low, "api-key"),
		strings.Contains(low, "accesskey"),
		strings.Contains(low, "access_key"),
		strings.Contains(low, "access-key"),
		strings.Contains(low, "privatekey"),
		strings.Contains(low, "private_key"),
		strings.Contains(low, "private-key"),
		strings.Contains(low, "tlskey"),
		strings.Contains(low, "tls_key"),
		strings.Contains(low, "tls-key"),
		strings.Contains(low, "signingkey"),
		strings.Contains(low, "signing_key"),
		strings.Contains(low, "signing-key"),
		strings.Contains(low, "credential"),
		strings.Contains(low, "bearer"),
		strings.Contains(low, "dsn"),
		strings.Contains(low, "connectionstring"),
		strings.Contains(low, "connection_string"),
		strings.Contains(low, "conn_str"),
		strings.Contains(low, "cookie"),
		strings.Contains(low, "sessionid"),
		strings.Contains(low, "session_id"):
		return true
	default:
		return false
	}
}

func isNonSecretK8sSchemaKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "automountserviceaccounttoken",
		"secretname",
		"secretkeyref",
		"configmapkeyref",
		"topologykey",
		"serviceaccountname",
		"imagepullsecrets",
		"nodeselector",
		"optional",
		"defaultmode",
		"resourceversion",
		"uid",
		"name",
		"namespace",
		"kind",
		"apiversion":
		return true
	default:
		return false
	}
}

func isRedactedToken(s string) bool {
	return exactRedactedTokenRe.MatchString(strings.TrimSpace(s))
}

func scrubNonSecretString(s string, scrubber *redact.Scrubber) string {
	if s == "" || isRedactedToken(s) {
		return s
	}
	out := scrubber.ScrubExplicitPatterns(s)
	out = scrubber.ScrubInlineKV(out)
	return out
}

func stringHasSecret(s string, scrubber *redact.Scrubber) bool {
	if s == "" || isRedactedToken(s) {
		return false
	}
	return scrubber.HasExplicitSecret(s) || scrubber.ScrubInlineKV(s) != s
}

func binaryDataContainsSecret(encoded string, scrubber *redact.Scrubber) bool {
	compact := strings.Join(strings.Fields(encoded), "")
	if compact == "" {
		return false
	}
	if len(compact) > base64.StdEncoding.EncodedLen(maxBinaryDataDecode)+16 {
		return true
	}
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		decoded, err := enc.DecodeString(compact)
		if err != nil || len(decoded) == 0 {
			continue
		}
		if len(decoded) > maxBinaryDataDecode {
			return true
		}
		text := string(decoded)
		if scrubber.HasExplicitSecret(text) || scrubber.ScrubInlineKV(text) != text {
			return true
		}
		return false
	}
	return false
}

// ---------------------------------------------------------------------------
// YAML / JSON serialization & normalization helpers
// ---------------------------------------------------------------------------

func parseSingleYAMLMap(yamlText string) (map[string]any, error) {
	if strings.TrimSpace(yamlText) == "" {
		return nil, nil
	}
	dec := yaml.NewDecoder(strings.NewReader(yamlText))
	var first any
	if err := dec.Decode(&first); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, errors.New("invalid YAML document")
	}
	var second any
	if err := dec.Decode(&second); err == nil {
		return nil, errors.New("multi-document YAML is not supported")
	} else if !errors.Is(err, io.EOF) {
		return nil, errors.New("multi-document YAML is not supported")
	}
	if first == nil {
		return nil, nil
	}
	m, ok := toStringMap(first)
	if !ok {
		return nil, errors.New("YAML root must be a mapping")
	}
	return m, nil
}

func encodeYAML2Space(obj map[string]any) (string, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(obj); err != nil {
		_ = enc.Close()
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func decodeJSONObject(data []byte) (map[string]any, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, errors.New("patch must be a non-empty JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var raw any
	if err := dec.Decode(&raw); err != nil {
		return nil, errors.New("patch must be a valid JSON object")
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("patch must contain a single JSON object")
	}
	obj, ok := raw.(map[string]any)
	if !ok || obj == nil {
		return nil, errors.New("patch must be a JSON object")
	}
	return obj, nil
}

func encodeJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func normalizeViaJSON(m map[string]any) (map[string]any, error) {
	if len(m) == 0 {
		return map[string]any{}, nil
	}
	norm := normalizeMapAny(m)
	b, err := encodeJSONNoEscape(norm)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func normalizeMapAny(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = normalizeValueAny(v)
	}
	return out
}

func normalizeValueAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return normalizeMapAny(x)
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, mv := range x {
			out[fmt.Sprint(k)] = normalizeValueAny(mv)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = normalizeValueAny(item)
		}
		return out
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out
	default:
		return v
	}
}

func toStringMap(v any) (map[string]any, bool) {
	m, ok := normalizeValueAny(v).(map[string]any)
	return m, ok
}

func stringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func isFullManifest(m map[string]any) bool {
	return stringField(m, "apiVersion") != "" && stringField(m, "kind") != ""
}
