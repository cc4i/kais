package k8s

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"gopkg.in/yaml.v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

type parsedZeroBudgetPDB struct {
	name               string
	selector           labels.Selector
	disruptionsAllowed int64
	currentHealthy     int64
	desiredHealthy     int64
	expectedPods       int64
}

// EvaluatePDBBlockers inspects policy/v1 PodDisruptionBudgets in ns matching target pods,
// workload spec.template.metadata.labels, and optional postApplyYAML template labels.
// Non-pod and cluster-scoped GVRs fast-skip with zero API calls. API absence (ErrNotFound)
// returns no blockers; RBAC/API errors or malformed selectors fail closed with blocked=true.
func EvaluatePDBBlockers(
	ctx context.Context,
	reader engine.ClusterReader,
	gvr engine.GVR,
	ns, name string,
	postApplyYAML string,
) ([]string, bool) {
	if !isPodBearingTarget(gvr, ns) {
		return nil, false
	}
	if reader == nil {
		return []string{"PDB blast-radius check degraded: cluster reader is nil"}, true
	}

	pdbs, err := reader.List(ctx, engine.GVRPodDisruptionBudgets, engine.ListOptions{Namespace: ns})
	if err != nil {
		if errors.Is(err, engine.ErrNotFound) {
			return nil, false
		}
		return []string{fmt.Sprintf("PDB blast-radius check degraded: failed to list PodDisruptionBudgets in %s: %v", ns, err)}, true
	}
	if len(pdbs) == 0 {
		return nil, false
	}

	var (
		warnings   []string
		blocked    bool
		zeroBudget []parsedZeroBudgetPDB
	)

	for _, pdb := range pdbs {
		pdbName := pdb.Ref.Name
		if pdbName == "" {
			if meta, ok := mapField(pdb.Raw, "metadata"); ok {
				pdbName = stringField(meta, "name")
			}
		}
		if pdbName == "" {
			pdbName = "unnamed-pdb"
		}

		spec, _ := mapField(pdb.Raw, "spec")
		rawSel, hasSel := spec["selector"]
		if !hasSel || rawSel == nil {
			// Per Kubernetes policy/v1 semantics, a nil/absent selector matches no pods.
			continue
		}
		sel, selErr := parseLabelSelector(rawSel)
		if selErr != nil {
			blocked = true
			warnings = append(warnings, fmt.Sprintf("PDB %s/%s blast-radius check degraded: malformed selector: %v", ns, pdbName, selErr))
			continue
		}

		status, _ := mapField(pdb.Raw, "status")
		disruptionsAllowed := int64Field(status, "disruptionsAllowed")
		if disruptionsAllowed > 0 {
			continue
		}
		zeroBudget = append(zeroBudget, parsedZeroBudgetPDB{
			name:               pdbName,
			selector:           sel,
			disruptionsAllowed: disruptionsAllowed,
			currentHealthy:     int64Field(status, "currentHealthy"),
			desiredHealthy:     int64Field(status, "desiredHealthy"),
			expectedPods:       int64Field(status, "expectedPods"),
		})
	}

	if len(zeroBudget) == 0 {
		return warnings, blocked
	}

	labelSets, inspectErr := collectTargetPodLabelSets(ctx, reader, gvr, ns, name, postApplyYAML)
	if inspectErr != nil {
		blocked = true
		warnings = append(warnings, fmt.Sprintf("PDB blast-radius check degraded for %s %s/%s: %v", gvr.String(), ns, name, inspectErr))
		return warnings, blocked
	}

	for _, pdb := range zeroBudget {
		for _, ls := range labelSets {
			if pdb.selector.Matches(ls) {
				blocked = true
				warnings = append(warnings, fmt.Sprintf(
					"PDB %s/%s blocks disruptions (disruptionsAllowed=%d, currentHealthy=%d, desiredHealthy=%d, expectedPods=%d)",
					ns, pdb.name, pdb.disruptionsAllowed, pdb.currentHealthy, pdb.desiredHealthy, pdb.expectedPods,
				))
				break
			}
		}
	}
	return warnings, blocked
}

func isPodBearingTarget(gvr engine.GVR, ns string) bool {
	if strings.TrimSpace(ns) == "" {
		return false
	}
	group := strings.ToLower(strings.TrimSpace(gvr.Group))
	res := strings.ToLower(strings.TrimSpace(gvr.Resource))
	if (group == "" || group == "core") && res == "pods" {
		return true
	}
	if group == "apps" {
		switch res {
		case "deployments", "statefulsets", "daemonsets", "replicasets":
			return true
		}
	}
	return false
}

func collectTargetPodLabelSets(
	ctx context.Context,
	reader engine.ClusterReader,
	gvr engine.GVR,
	ns, name, postApplyYAML string,
) ([]labels.Set, error) {
	isPod := (gvr.Group == "" || gvr.Group == "core") && gvr.Resource == "pods"

	targetDoc, err := reader.Get(ctx, gvr, ns, name)
	if err != nil {
		return nil, fmt.Errorf("get target: %w", err)
	}
	if targetDoc == nil {
		return nil, errors.New("get target returned nil object")
	}

	sets := make([]labels.Set, 0, 4)
	postObj := parseYAMLMap(postApplyYAML)
	if isPod {
		sets = append(sets, labels.Set(extractDocLabels(targetDoc)))
		if postLabels := extractMetadataLabels(postObj); len(postLabels) > 0 {
			sets = append(sets, labels.Set(postLabels))
		}
		return sets, nil
	}

	// Workload: evaluate spec.template.metadata.labels (covering 0-replica workloads)
	// and post-apply template labels when present.
	tmplLabels := extractTemplateLabels(targetDoc.Raw)
	sets = append(sets, labels.Set(tmplLabels))

	if postTmpl := extractTemplateLabels(postObj); len(postTmpl) > 0 {
		sets = append(sets, labels.Set(postTmpl))
	}

	var workloadSel labels.Selector
	if spec, ok := mapField(targetDoc.Raw, "spec"); ok {
		if rawSel, exists := spec["selector"]; exists && rawSel != nil {
			if parsed, pErr := parseLabelSelector(rawSel); pErr == nil {
				workloadSel = parsed
			}
		}
	}
	if workloadSel == nil && len(tmplLabels) > 0 {
		workloadSel = labels.SelectorFromSet(labels.Set(tmplLabels))
	}

	pods, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ns})
	if err != nil {
		return nil, fmt.Errorf("list pods in %s: %w", ns, err)
	}
	for i := range pods {
		podLabels := extractDocLabels(&pods[i])
		if workloadSel != nil && workloadSel.Matches(labels.Set(podLabels)) {
			sets = append(sets, labels.Set(podLabels))
		}
	}
	return sets, nil
}

func parseLabelSelector(raw any) (labels.Selector, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("selector must be an object")
	}
	ls := &metav1.LabelSelector{}
	if mlRaw, exists := m["matchLabels"]; exists && mlRaw != nil {
		ml, err := toStringMap(mlRaw)
		if err != nil {
			return nil, fmt.Errorf("matchLabels: %w", err)
		}
		ls.MatchLabels = ml
	}
	if meRaw, exists := m["matchExpressions"]; exists && meRaw != nil {
		items, ok := meRaw.([]any)
		if !ok {
			return nil, errors.New("matchExpressions must be an array")
		}
		exprs := make([]metav1.LabelSelectorRequirement, 0, len(items))
		for i, item := range items {
			em, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("matchExpressions[%d] must be an object", i)
			}
			key, ok := em["key"].(string)
			if !ok || strings.TrimSpace(key) == "" {
				return nil, fmt.Errorf("matchExpressions[%d].key must be a non-empty string", i)
			}
			op, ok := em["operator"].(string)
			if !ok || strings.TrimSpace(op) == "" {
				return nil, fmt.Errorf("matchExpressions[%d].operator must be a non-empty string", i)
			}
			var vals []string
			if vRaw, hasV := em["values"]; hasV && vRaw != nil {
				vSlice, err := toStringSlice(vRaw)
				if err != nil {
					return nil, fmt.Errorf("matchExpressions[%d].values: %w", i, err)
				}
				vals = vSlice
			}
			exprs = append(exprs, metav1.LabelSelectorRequirement{
				Key:      key,
				Operator: metav1.LabelSelectorOperator(op),
				Values:   vals,
			})
		}
		ls.MatchExpressions = exprs
	}
	return metav1.LabelSelectorAsSelector(ls)
}

func toStringMap(raw any) (map[string]string, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("must be a string map")
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("key %q value must be a string", k)
		}
		out[k] = s
	}
	return out, nil
}

func toStringSlice(raw any) ([]string, error) {
	items, ok := raw.([]any)
	if !ok {
		return nil, errors.New("must be a string array")
	}
	out := make([]string, 0, len(items))
	for i, item := range items {
		s, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("element[%d] must be a string", i)
		}
		out = append(out, s)
	}
	return out, nil
}

func extractDocLabels(doc *engine.ResourceDoc) map[string]string {
	if len(doc.Labels) > 0 {
		out := make(map[string]string, len(doc.Labels))
		for k, v := range doc.Labels {
			out[k] = v
		}
		return out
	}
	return extractMetadataLabels(doc.Raw)
}

func extractMetadataLabels(raw map[string]any) map[string]string {
	meta, ok := mapField(raw, "metadata")
	if !ok {
		return nil
	}
	m, err := toStringMap(meta["labels"])
	if err != nil {
		return nil
	}
	return m
}

func extractTemplateLabels(raw map[string]any) map[string]string {
	spec, ok := mapField(raw, "spec")
	if !ok {
		return nil
	}
	tmpl, ok := mapField(spec, "template")
	if !ok {
		return nil
	}
	return extractMetadataLabels(tmpl)
}

func parseYAMLMap(yamlText string) map[string]any {
	if strings.TrimSpace(yamlText) == "" {
		return nil
	}
	var obj map[string]any
	if err := yaml.Unmarshal([]byte(yamlText), &obj); err != nil {
		return nil
	}
	return obj
}

func mapField(m map[string]any, key string) (map[string]any, bool) {
	v, ok := m[key].(map[string]any)
	return v, ok
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func int64Field(m map[string]any, key string) int64 {
	return toInt64(m[key])
}

func int32Field(m map[string]any, key string) int32 {
	return clampInt32(int64Field(m, key))
}

func clampInt32(v int64) int32 {
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	if v < math.MinInt32 {
		return math.MinInt32
	}
	return int32(v)
}

func toInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	default:
		return 0
	}
}
