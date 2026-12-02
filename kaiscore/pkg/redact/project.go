package redact

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

const lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

// Project transforms a version-neutral ResourceDoc into a redacted allowlist map
// safe for LLM egress, Ctrl-V inspection, and session persistence.
func (s *Scrubber) Project(doc engine.ResourceDoc) map[string]any {
	out := map[string]any{
		"apiVersion": doc.APIVersion,
		"kind":       doc.Kind,
	}
	if doc.Raw != nil {
		if av, ok := doc.Raw["apiVersion"].(string); ok && out["apiVersion"] == "" {
			out["apiVersion"] = av
		}
		if k, ok := doc.Raw["kind"].(string); ok && out["kind"] == "" {
			out["kind"] = k
		}
	}

	out["metadata"] = s.projectMetadata(doc)

	kind, _ := out["kind"].(string)
	switch kind {
	case "Secret":
		s.projectSecret(doc.Raw, out)
	case "ConfigMap":
		s.projectConfigMap(doc.Raw, out)
	case "Pod":
		if spec, ok := asMap(doc.Raw, "spec"); ok {
			out["spec"] = s.projectPodSpec(spec)
		}
	case "Deployment", "StatefulSet", "DaemonSet", "ReplicaSet", "Job", "CronJob":
		if spec, ok := asMap(doc.Raw, "spec"); ok {
			out["spec"] = s.projectWorkloadSpec(spec)
		}
	default:
		if spec, ok := asMap(doc.Raw, "spec"); ok {
			out["spec"] = s.scrubValue("", spec)
		}
	}

	if status, ok := asMap(doc.Raw, "status"); ok {
		out["status"] = s.scrubValue("", status)
	}
	return out
}

// ProjectJSON returns a formatted JSON string of the SafeProjection output with
// unescaped angle brackets so <REDACTED:...> markers remain human-readable.
func (s *Scrubber) ProjectJSON(doc engine.ResourceDoc) (string, error) {
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(s.Project(doc)); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func (s *Scrubber) projectMetadata(doc engine.ResourceDoc) map[string]any {
	meta := map[string]any{}
	if doc.Ref.Name != "" {
		meta["name"] = doc.Ref.Name
	}
	if doc.Ref.Namespace != "" {
		meta["namespace"] = doc.Ref.Namespace
	}

	rawMeta, _ := asMap(doc.Raw, "metadata")
	if rawMeta != nil {
		for _, k := range []string{"name", "namespace", "creationTimestamp"} {
			if v, ok := rawMeta[k]; ok {
				meta[k] = v
			}
		}
		if labels, ok := rawMeta["labels"]; ok {
			meta["labels"] = s.scrubValue("labels", labels)
		}
		if owners, ok := rawMeta["ownerReferences"]; ok {
			meta["ownerReferences"] = owners
		}
		if fins, ok := rawMeta["finalizers"]; ok {
			meta["finalizers"] = fins
		}
		if anns, ok := rawMeta["annotations"].(map[string]any); ok {
			safeAnns := make(map[string]string)
			for k, v := range anns {
				if k == lastAppliedAnnotation {
					continue
				}
				if IsSensitiveKey(k) {
					safeAnns[k] = redactedToken
					continue
				}
				safeAnns[k] = s.ScrubText(fmt.Sprint(v))
			}
			if len(safeAnns) > 0 {
				meta["annotations"] = safeAnns
			}
		}
	}

	if len(doc.Labels) > 0 {
		if _, exists := meta["labels"]; !exists {
			meta["labels"] = s.scrubValue("labels", doc.Labels)
		}
	}
	if len(doc.Finalizers) > 0 {
		if _, exists := meta["finalizers"]; !exists {
			meta["finalizers"] = doc.Finalizers
		}
	}
	if len(doc.OwnerRefs) > 0 {
		if _, exists := meta["ownerReferences"]; !exists {
			meta["ownerReferences"] = doc.OwnerRefs
		}
	}
	if len(doc.Annotations) > 0 {
		if _, exists := meta["annotations"]; !exists {
			safeAnns := make(map[string]string)
			for k, v := range doc.Annotations {
				if k == lastAppliedAnnotation {
					continue
				}
				if IsSensitiveKey(k) {
					safeAnns[k] = redactedToken
					continue
				}
				safeAnns[k] = s.ScrubText(v)
			}
			if len(safeAnns) > 0 {
				meta["annotations"] = safeAnns
			}
		}
	}
	// Strictly never emit managedFields.
	delete(meta, "managedFields")
	return meta
}

func (s *Scrubber) projectSecret(raw map[string]any, out map[string]any) {
	if raw == nil {
		return
	}
	if typ, ok := raw["type"].(string); ok {
		out["type"] = typ
	}
	if data, ok := asMap(raw, "data"); ok {
		redacted := make(map[string]string, len(data))
		for k, v := range data {
			str := fmt.Sprint(v)
			n := len(str)
			if decoded, err := base64.StdEncoding.DecodeString(str); err == nil {
				n = len(decoded)
			}
			redacted[k] = fmt.Sprintf("<REDACTED:%d bytes>", n)
		}
		out["data"] = redacted
	}
	if sdata, ok := asMap(raw, "stringData"); ok {
		redacted := make(map[string]string, len(sdata))
		for k, v := range sdata {
			redacted[k] = fmt.Sprintf("<REDACTED:%d bytes>", len(fmt.Sprint(v)))
		}
		out["stringData"] = redacted
	}
}

func (s *Scrubber) projectConfigMap(raw map[string]any, out map[string]any) {
	if raw == nil {
		return
	}
	allowDeep := s.opts.AllowDeepContext && s.opts.Mode == engine.RedactionDeepScrubbed
	if data, ok := asMap(raw, "data"); ok {
		keys := sortedKeys(data)
		if !allowDeep {
			out["dataKeys"] = keys
		} else {
			scrubbed := make(map[string]string, len(data))
			for _, k := range keys {
				if IsSensitiveKey(k) {
					scrubbed[k] = redactedToken
				} else {
					scrubbed[k] = s.ScrubText(fmt.Sprint(data[k]))
				}
			}
			out["data"] = scrubbed
		}
	}
	if bdata, ok := asMap(raw, "binaryData"); ok {
		out["binaryDataKeys"] = sortedKeys(bdata)
	}
}

func (s *Scrubber) projectWorkloadSpec(spec map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"replicas", "selector", "strategy", "updateStrategy", "schedule", "backoffLimit", "parallelism", "completions", "serviceName"} {
		if v, ok := spec[k]; ok {
			out[k] = s.scrubValue(k, v)
		}
	}
	if tmpl, ok := asMap(spec, "template"); ok {
		safeTmpl := map[string]any{}
		if tmplMeta, ok := asMap(tmpl, "metadata"); ok {
			if labels, ok := tmplMeta["labels"]; ok {
				safeTmpl["metadata"] = map[string]any{"labels": labels}
			}
		}
		if podSpec, ok := asMap(tmpl, "spec"); ok {
			safeTmpl["spec"] = s.projectPodSpec(podSpec)
		}
		out["template"] = safeTmpl
	}
	if jobTmpl, ok := asMap(spec, "jobTemplate"); ok {
		if jobSpec, ok := asMap(jobTmpl, "spec"); ok {
			out["jobTemplate"] = map[string]any{"spec": s.projectWorkloadSpec(jobSpec)}
		}
	}
	return out
}

func (s *Scrubber) projectPodSpec(spec map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{
		"nodeName", "serviceAccountName", "restartPolicy", "priorityClassName",
		"hostNetwork", "hostPID", "hostIPC", "automountServiceAccountToken",
		"nodeSelector", "tolerations", "topologySpreadConstraints", "securityContext",
	} {
		if v, ok := spec[k]; ok {
			out[k] = s.scrubValue(k, v)
		}
	}
	if containers, ok := spec["containers"].([]any); ok {
		out["containers"] = s.projectContainers(containers)
	}
	if initContainers, ok := spec["initContainers"].([]any); ok {
		out["initContainers"] = s.projectContainers(initContainers)
	}
	if vols, ok := spec["volumes"].([]any); ok {
		var volNames []map[string]any
		for _, v := range vols {
			vm, ok := v.(map[string]any)
			if !ok {
				continue
			}
			entry := map[string]any{"name": vm["name"]}
			if pvc, ok := asMap(vm, "persistentVolumeClaim"); ok {
				entry["persistentVolumeClaim"] = map[string]any{"claimName": pvc["claimName"]}
			}
			if sec, ok := asMap(vm, "secret"); ok {
				entry["secretName"] = sec["secretName"]
			}
			if cm, ok := asMap(vm, "configMap"); ok {
				entry["configMapName"] = cm["name"]
			}
			volNames = append(volNames, entry)
		}
		out["volumes"] = volNames
	}
	return out
}

func (s *Scrubber) projectContainers(containers []any) []map[string]any {
	allowDeep := s.opts.AllowDeepContext && s.opts.Mode == engine.RedactionDeepScrubbed
	res := make([]map[string]any, 0, len(containers))
	for _, item := range containers {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		c := map[string]any{}
		for _, k := range []string{"name", "image", "imagePullPolicy", "ports", "resources", "livenessProbe", "readinessProbe", "startupProbe", "securityContext", "volumeMounts"} {
			if v, ok := cm[k]; ok {
				c[k] = s.scrubValue(k, v)
			}
		}
		if envs, ok := cm["env"].([]any); ok {
			projectedEnv := make([]map[string]any, 0, len(envs))
			for _, e := range envs {
				em, ok := e.(map[string]any)
				if !ok {
					continue
				}
				name := fmt.Sprint(em["name"])
				entry := map[string]any{"name": name}
				if allowDeep {
					if val, exists := em["value"]; exists {
						if IsSensitiveKey(name) {
							entry["value"] = redactedToken
						} else {
							entry["value"] = s.ScrubText(fmt.Sprint(val))
						}
					}
				}
				if vf, ok := asMap(em, "valueFrom"); ok {
					entry["valueFrom"] = s.scrubValue("valueFrom", vf)
				}
				projectedEnv = append(projectedEnv, entry)
			}
			c["env"] = projectedEnv
		}
		res = append(res, c)
	}
	return res
}

func (s *Scrubber) scrubValue(key string, v any) any {
	switch val := v.(type) {
	case string:
		if key != "" && IsSensitiveKey(key) && !strings.EqualFold(key, "secretName") && !strings.EqualFold(key, "secretKeyRef") {
			return redactedToken
		}
		return s.ScrubText(val)
	case map[string]any:
		cp := make(map[string]any, len(val))
		for k, mv := range val {
			if k == "managedFields" || k == lastAppliedAnnotation {
				continue
			}
			cp[k] = s.scrubValue(k, mv)
		}
		return cp
	case map[string]string:
		cp := make(map[string]string, len(val))
		for k, mv := range val {
			if k == "managedFields" || k == lastAppliedAnnotation {
				continue
			}
			if IsSensitiveKey(k) {
				cp[k] = redactedToken
				continue
			}
			cp[k] = s.ScrubText(mv)
		}
		return cp
	case []any:
		cp := make([]any, len(val))
		for i, item := range val {
			cp[i] = s.scrubValue(key, item)
		}
		return cp
	default:
		return v
	}
}

func asMap(m map[string]any, key string) (map[string]any, bool) {
	if m == nil {
		return nil, false
	}
	v, ok := m[key].(map[string]any)
	return v, ok
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
