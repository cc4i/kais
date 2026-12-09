package health

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// 9. event_storm
type eventStormAnalyzer struct{}

func (eventStormAnalyzer) Name() string { return "event_storm" }
func (eventStormAnalyzer) RequiredGVRs() []engine.GVR {
	return []engine.GVR{engine.GVREvents}
}
func (eventStormAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, error) {
	events, err := r.List(ctx, engine.GVREvents, engine.ListOptions{Namespace: ns})
	if err != nil {
		return nil, err
	}
	type stormKey struct {
		obj    string
		reason string
	}
	counts := make(map[stormKey]int)
	refs := make(map[stormKey]engine.ResourceRef)
	latestObs := make(map[stormKey]*time.Time)
	for _, ev := range events {
		if fmt.Sprint(ev.Raw["type"]) != "Warning" {
			continue
		}
		inv := asMap(ev.Raw, "involvedObject")
		invName := fmt.Sprint(inv["name"])
		invKind := strings.ToLower(fmt.Sprint(inv["kind"])) + "s"
		invNS := fmt.Sprint(inv["namespace"])
		if invNS == "" || invNS == "<nil>" {
			invNS = ev.Ref.Namespace
		}
		reason := fmt.Sprint(ev.Raw["reason"])
		c := toInt(ev.Raw["count"])
		if c <= 0 {
			c = 1
		}
		k := stormKey{obj: invNS + "/" + invName, reason: reason}
		counts[k] += c
		refs[k] = engine.ResourceRef{Version: "v1", Resource: invKind, Namespace: invNS, Name: invName}
		latestObs[k] = latestK8sTime(latestObs[k], eventObservedAt(ev))
	}
	var out []engine.Finding
	for k, total := range counts {
		if total >= 5 {
			sev := engine.SeverityWarning
			if total >= 15 {
				sev = engine.SeverityCritical
			}
			out = append(out, newFindingWithMeta("event_storm", engine.FindingCategoryRuntime, sev, refs[k], latestObs[k],
				"Warning Event Storm",
				fmt.Sprintf("Object %s emitted %d Warning events with reason %s", k.obj, total, k.reason),
				fmt.Sprintf("reason=%s count=%d", k.reason, total),
				"Investigate underlying workload crashloop, probe failure, or scheduling error."))
		}
	}
	return out, nil
}

func eventObservedAt(ev engine.ResourceDoc) *time.Time {
	return firstK8sTime(
		parseK8sTime(asMap(ev.Raw, "series")["lastObservedTime"]),
		parseK8sTime(ev.Raw["lastTimestamp"]),
		parseK8sTime(ev.Raw["eventTime"]),
		parseK8sTime(ev.Raw["firstTimestamp"]),
		docCreatedAt(ev),
	)
}

// helmManifestView wraps engine.DecodeHelmReleaseMetadata with strictly filtered
// "apiVersion:" header lines for upgrade.go's deprecated-API scan (zero config/values or Secret data).
type helmManifestView struct {
	Name     string
	Manifest string
}

func decodeHelmReleaseMetadata(secret engine.ResourceDoc) (*helmManifestView, bool) {
	meta, ok := engine.DecodeHelmReleaseMetadata(secret)
	if !ok {
		return nil, false
	}
	rawStr, ok := asMap(secret.Raw, "data")["release"].(string)
	if !ok || strings.TrimSpace(rawStr) == "" {
		return &helmManifestView{Name: meta.Name}, true
	}
	step1, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rawStr))
	if err != nil {
		return &helmManifestView{Name: meta.Name}, true
	}
	payload := step1
	if step2, err2 := base64.StdEncoding.DecodeString(string(step1)); err2 == nil {
		payload = step2
	}
	if len(payload) >= 2 && payload[0] == 0x1f && payload[1] == 0x8b {
		gz, err := gzip.NewReader(bytes.NewReader(payload))
		if err != nil {
			return &helmManifestView{Name: meta.Name}, true
		}
		defer func() { _ = gz.Close() }()
		unpacked, err := io.ReadAll(io.LimitReader(gz, 8*1024*1024))
		if err != nil {
			return &helmManifestView{Name: meta.Name}, true
		}
		payload = unpacked
	}
	var onlyManifest struct {
		Manifest string `json:"manifest"`
	}
	if err := json.Unmarshal(payload, &onlyManifest); err != nil {
		return &helmManifestView{Name: meta.Name}, true
	}
	var apiLines []string
	for _, line := range strings.Split(onlyManifest.Manifest, "\n") {
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "apiVersion:") {
			apiLines = append(apiLines, trimmed)
		}
	}
	return &helmManifestView{
		Name:     meta.Name,
		Manifest: strings.Join(apiLines, "\n"),
	}, true
}

// 10. helm_gitops (stdlib Helm v3 release metadata + optional ArgoCD/Flux checks)
type helmGitOpsAnalyzer struct{}

func (helmGitOpsAnalyzer) Name() string { return "helm_gitops" }
func (helmGitOpsAnalyzer) RequiredGVRs() []engine.GVR {
	return []engine.GVR{engine.GVRSecrets}
}
func (helmGitOpsAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, error) {
	var out []engine.Finding
	secrets, err := r.List(ctx, engine.GVRSecrets, engine.ListOptions{Namespace: ns})
	if err != nil {
		return nil, err
	}
	for _, s := range secrets {
		meta, ok := engine.DecodeHelmReleaseMetadata(s)
		if !ok {
			continue
		}
		st := strings.ToLower(meta.Info.Status)
		if st == "failed" || strings.HasPrefix(st, "pending-") {
			obs := firstK8sTime(parseK8sTime(meta.Info.LastDeployed), docCreatedAt(s))
			out = append(out, newFindingWithMeta("helm_gitops", engine.FindingCategoryRuntime, engine.SeverityCritical, s.Ref, obs,
				"Helm Release "+st,
				fmt.Sprintf("Helm release %s (rev %d) in status %q", meta.Name, meta.Version, meta.Info.Status),
				fmt.Sprintf("release=%s status=%s", meta.Name, meta.Info.Status),
				"Inspect Helm release history and rollback or re-apply cleanly."))
		}
	}

	if apps, aErr := r.List(ctx, engine.GVRArgoApplications, engine.ListOptions{Namespace: ns}); aErr == nil {
		for _, app := range apps {
			status := asMap(app.Raw, "status")
			syncStatus := fmt.Sprint(asMap(status, "sync")["status"])
			healthStatus := fmt.Sprint(asMap(status, "health")["status"])
			if syncStatus == "OutOfSync" || healthStatus == "Degraded" {
				obs := firstK8sTime(
					parseK8sTime(asMap(status, "operationState")["finishedAt"]),
					parseK8sTime(status["reconciledAt"]),
					latestConditionTime(status),
					docCreatedAt(app),
				)
				out = append(out, newFindingWithMeta("helm_gitops", engine.FindingCategoryRuntime, engine.SeverityWarning, app.Ref, obs,
					"ArgoCD Drift/Degraded",
					fmt.Sprintf("ArgoCD Application %s sync=%s health=%s", app.Ref.FQN(), syncStatus, healthStatus),
					fmt.Sprintf("sync=%s health=%s", syncStatus, healthStatus),
					"Review GitOps diff and reconcile ArgoCD Application."))
			}
		}
	}
	return out, nil
}

// 11. security_posture
type securityPostureAnalyzer struct{}

func (securityPostureAnalyzer) Name() string { return "security_posture" }
func (securityPostureAnalyzer) RequiredGVRs() []engine.GVR {
	return []engine.GVR{engine.GVRPods, engine.GVRClusterRoleBindings}
}
func (securityPostureAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, error) {
	var out []engine.Finding
	pods, err := r.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ns})
	if err != nil {
		return nil, err
	}
	for _, p := range pods {
		spec := asMap(p.Raw, "spec")
		if hn, _ := spec["hostNetwork"].(bool); hn {
			out = append(out, newFindingWithMeta("security_posture", engine.FindingCategoryPosture, engine.SeverityWarning, p.Ref, nil,
				"Pod HostNetwork Enabled",
				fmt.Sprintf("Pod %s runs with hostNetwork=true", p.Ref.FQN()),
				"hostNetwork=true",
				"Disable hostNetwork unless strictly required by CNI/node daemon."))
		}
		for _, c := range asSlice(spec, "containers") {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			if priv, _ := asMap(cm, "securityContext")["privileged"].(bool); priv {
				out = append(out, newFindingWithMeta("security_posture", engine.FindingCategoryPosture, engine.SeverityCritical, p.Ref, nil,
					"Privileged Container",
					fmt.Sprintf("Pod %s container %s runs privileged=true", p.Ref.FQN(), fmt.Sprint(cm["name"])),
					"privileged=true",
					"Drop privileged mode and grant minimal Linux capabilities."))
			}
		}
	}

	crbs, err := r.List(ctx, engine.GVRClusterRoleBindings, engine.ListOptions{})
	if err != nil {
		return nil, err
	}
	for _, crb := range crbs {
		roleName := fmt.Sprint(asMap(crb.Raw, "roleRef")["name"])
		if roleName != "cluster-admin" {
			continue
		}
		for _, sub := range asSlice(crb.Raw, "subjects") {
			sm, ok := sub.(map[string]any)
			if !ok {
				continue
			}
			subName := fmt.Sprint(sm["name"])
			if !strings.HasPrefix(subName, "system:") {
				out = append(out, newFindingWithMeta("security_posture", engine.FindingCategoryPosture, engine.SeverityWarning, crb.Ref, nil,
					"Broad cluster-admin Binding",
					fmt.Sprintf("ClusterRoleBinding %s grants cluster-admin to %s", crb.Ref.Name, subName),
					"subject="+subName,
					"Replace cluster-admin with least-privilege namespace Roles."))
			}
		}
	}
	return out, nil
}

// 12. control_plane_ns
type controlPlaneNSAnalyzer struct{}

func (controlPlaneNSAnalyzer) Name() string { return "control_plane_ns" }
func (controlPlaneNSAnalyzer) RequiredGVRs() []engine.GVR {
	return []engine.GVR{engine.GVRNamespaces}
}
func (controlPlaneNSAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, _ string) ([]engine.Finding, error) {
	namespaces, err := r.List(ctx, engine.GVRNamespaces, engine.ListOptions{})
	if err != nil {
		return nil, err
	}
	var out []engine.Finding
	for _, n := range namespaces {
		if fmt.Sprint(asMap(n.Raw, "status")["phase"]) == "Terminating" {
			obs := firstK8sTime(
				parseK8sTime(asMap(n.Raw, "metadata")["deletionTimestamp"]),
				latestConditionTime(asMap(n.Raw, "status")),
				docCreatedAt(n),
			)
			out = append(out, newFindingWithMeta("control_plane_ns", engine.FindingCategoryRuntime, engine.SeverityCritical, n.Ref, obs,
				"Namespace Stuck Terminating",
				fmt.Sprintf("Namespace %s is stuck Terminating with finalizers: %v", n.Ref.Name, n.Finalizers),
				fmt.Sprintf("finalizers=%v", n.Finalizers),
				"Inspect blocking finalizers and stale APIServices preventing namespace deletion."))
		}
	}
	return out, nil
}
