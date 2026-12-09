package health

import (
	"context"
	"encoding/base64"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

type deprecatedAPIInfo struct {
	Replacement  string
	RemovedMinor int
}

var deprecatedAPIVersions = map[string]deprecatedAPIInfo{
	"extensions/v1beta1":                   {Replacement: "networking.k8s.io/v1 or apps/v1", RemovedMinor: 16},
	"networking.k8s.io/v1beta1":            {Replacement: "networking.k8s.io/v1", RemovedMinor: 22},
	"policy/v1beta1":                       {Replacement: "policy/v1", RemovedMinor: 25},
	"batch/v1beta1":                        {Replacement: "batch/v1", RemovedMinor: 25},
	"autoscaling/v2beta1":                  {Replacement: "autoscaling/v2", RemovedMinor: 25},
	"autoscaling/v2beta2":                  {Replacement: "autoscaling/v2", RemovedMinor: 26},
	"flowcontrol.apiserver.k8s.io/v1beta2": {Replacement: "flowcontrol.apiserver.k8s.io/v1", RemovedMinor: 29},
	"flowcontrol.apiserver.k8s.io/v1beta3": {Replacement: "flowcontrol.apiserver.k8s.io/v1", RemovedMinor: 32},
}

// 13. k8s_upgrade_readiness
type upgradeReadinessAnalyzer struct {
	targetMinor int
	targetLabel string
}

func (upgradeReadinessAnalyzer) Name() string { return "k8s_upgrade_readiness" }
func (upgradeReadinessAnalyzer) RequiredGVRs() []engine.GVR {
	return []engine.GVR{engine.GVRNodes}
}

func (a upgradeReadinessAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, error) {
	var out []engine.Finding

	caps, _ := r.Capabilities(ctx)
	currentMinor := 0
	if caps != nil && caps.Minor > 0 {
		currentMinor = caps.Minor
	}
	if a.targetMinor > 0 && currentMinor > 0 && a.targetMinor <= currentMinor {
		major := caps.Major
		if major <= 0 {
			major = 1
		}
		label := a.targetLabel
		if label == "" {
			label = fmt.Sprintf("v1.%d", a.targetMinor)
		}
		return nil, fmt.Errorf("target Kubernetes version %s is not an upgrade from current cluster version v%d.%d (downgrade or same-version target rejected)", label, major, currentMinor)
	}

	// 0. Control-plane multi-minor jump check when --target-version skips intermediate minor releases.
	if a.targetMinor > 0 && currentMinor > 0 && (a.targetMinor-currentMinor) > 1 {
		jump := a.targetMinor - currentMinor
		out = append(out, newFindingWithMeta("k8s_upgrade_readiness", engine.FindingCategoryUpgrade, engine.SeverityCritical,
			engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "control-plane-upgrade-jump"}, nil,
			"Multi-Minor Control-Plane Jump",
			fmt.Sprintf("Target version v1.%d jumps %d minor versions from control plane v1.%d (Kubernetes requires sequential +1 minor upgrades)", a.targetMinor, jump, currentMinor),
			fmt.Sprintf("current=v1.%d target=v1.%d jump=%d", currentMinor, a.targetMinor, jump),
			fmt.Sprintf("Upgrade control plane sequentially one minor version at a time starting with v1.%d.", currentMinor+1)))
	}

	// 1. Node kubelet minor-version skew (>2 minors violates K8s version skew policy).
	nodes, err := r.List(ctx, engine.GVRNodes, engine.ListOptions{})
	if err != nil {
		return nil, err
	}
	minMinor, maxMinor := -1, -1
	var minNode, maxNode string
	for _, n := range nodes {
		kv := fmt.Sprint(asMap(asMap(n.Raw, "status"), "nodeInfo")["kubeletVersion"])
		minor, ok := parseKubeletMinor(kv)
		if !ok {
			continue
		}
		if minMinor == -1 || minor < minMinor {
			minMinor = minor
			minNode = fmt.Sprintf("%s (%s)", n.Ref.Name, kv)
		}
		if maxMinor == -1 || minor > maxMinor {
			maxMinor = minor
			maxNode = fmt.Sprintf("%s (%s)", n.Ref.Name, kv)
		}
	}
	if a.targetMinor > 0 {
		if minMinor >= 0 && (a.targetMinor-minMinor) > 2 {
			skew := a.targetMinor - minMinor
			out = append(out, newFindingWithMeta("k8s_upgrade_readiness", engine.FindingCategoryUpgrade, engine.SeverityCritical,
				engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "target-version-skew"}, nil,
				"Kubelet Version Skew Exceeds Policy",
				fmt.Sprintf("Oldest node %s lags target control plane v1.%d by %d minor versions (>2 max skew)", minNode, a.targetMinor, skew),
				fmt.Sprintf("oldest=%s target=v1.%d skew=%d", minNode, a.targetMinor, skew),
				"Upgrade lagging node pools before upgrading control plane to the target version."))
		}
	} else if minMinor >= 0 && (maxMinor-minMinor) > 2 {
		out = append(out, newFindingWithMeta("k8s_upgrade_readiness", engine.FindingCategoryUpgrade, engine.SeverityCritical,
			engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "cluster-version-skew"}, nil,
			"Kubelet Version Skew Exceeds Policy",
			fmt.Sprintf("Node kubelet minor skew is %d (>2): oldest %s vs newest %s", maxMinor-minMinor, minNode, maxNode),
			fmt.Sprintf("skew=%d", maxMinor-minMinor),
			"Upgrade lagging node pools before upgrading control plane."))
	}

	// 2. Version-gated deprecated API version scan inside Helm v3 release manifests (values discarded).
	effectiveTargetMinor := a.targetMinor
	if effectiveTargetMinor == 0 && currentMinor > 0 {
		effectiveTargetMinor = currentMinor + 1
	}
	if secrets, sErr := r.List(ctx, engine.GVRSecrets, engine.ListOptions{Namespace: ns}); sErr == nil {
		for _, s := range secrets {
			meta, ok := decodeHelmReleaseMetadata(s)
			if !ok || meta.Manifest == "" {
				continue
			}
			foundDep := make(map[string]bool)
			for _, line := range strings.Split(meta.Manifest, "\n") {
				trimmed := strings.TrimSpace(line)
				if !strings.HasPrefix(trimmed, "apiVersion:") {
					continue
				}
				av := strings.TrimSpace(strings.TrimPrefix(trimmed, "apiVersion:"))
				info, isDep := deprecatedAPIVersions[av]
				if !isDep || foundDep[av] {
					continue
				}
				if effectiveTargetMinor > 0 && info.RemovedMinor > effectiveTargetMinor {
					continue
				}
				foundDep[av] = true
				f := newFindingWithMeta("k8s_upgrade_readiness", engine.FindingCategoryUpgrade, engine.SeverityCritical, s.Ref, nil,
					"Deprecated API In Helm Release",
					fmt.Sprintf("Helm release %s manifest uses deprecated apiVersion %s (removed in v1.%d; migrate to %s)", meta.Name, av, info.RemovedMinor, info.Replacement),
					fmt.Sprintf("apiVersion=%s removedIn=v1.%d", av, info.RemovedMinor),
					"Upgrade chart templates to "+info.Replacement+" prior to cluster upgrade.")
				f.ID = fmt.Sprintf("k8s_upgrade_readiness:%s:deprecated-api-in-helm-release:%s", s.Ref.FQN(), av)
				out = append(out, f)
			}
		}
	}

	// 3. PDB drain blockers (DisruptionsAllowed == 0).
	if pdbs, pErr := r.List(ctx, engine.GVRPodDisruptionBudgets, engine.ListOptions{Namespace: ns}); pErr == nil {
		for _, pdb := range pdbs {
			if toInt(asMap(pdb.Raw, "status")["disruptionsAllowed"]) == 0 {
				out = append(out, newFindingWithMeta("k8s_upgrade_readiness", engine.FindingCategoryUpgrade, engine.SeverityWarning, pdb.Ref, nil,
					"Upgrade Drain Blocker PDB",
					fmt.Sprintf("PDB %s has DisruptionsAllowed=0 and will block node drains during upgrade", pdb.Ref.FQN()),
					"disruptionsAllowed=0",
					"Scale workload or adjust PDB minAvailable/maxUnavailable before draining nodes."))
			}
		}
	}

	// 4. Admission webhooks: risk-gated fail-closed aggregation, backend EndpointSlice HA (per-svcNS CanI, zero URL dials), and deduplicated caBundle expiry.
	now := time.Now().UTC()
	epAvailableAPI := false
	if _, found, pErr := r.PreferredGVR(ctx, engine.GVREndpointSlices); pErr == nil && found {
		epAvailableAPI = true
	}
	type nsEndpointState struct {
		available  bool
		readyBySvc map[string]int
	}
	nsEndpoints := make(map[string]nsEndpointState)
	lookupReadyEndpoints := func(svcNS, svcName string) (int, bool) {
		if !epAvailableAPI {
			return 0, false
		}
		state, cached := nsEndpoints[svcNS]
		if !cached {
			allowed, cErr := r.CanI(ctx, svcNS, engine.GVREndpointSlices, "", "list")
			if cErr != nil || !allowed {
				state = nsEndpointState{available: false}
			} else if slices, eErr := r.List(ctx, engine.GVREndpointSlices, engine.ListOptions{Namespace: svcNS}); eErr != nil {
				state = nsEndpointState{available: false}
			} else {
				readyMap := make(map[string]int)
				for _, ep := range slices {
					if ep.Ref.Namespace != "" && ep.Ref.Namespace != svcNS {
						continue
					}
					sn := ep.Labels["kubernetes.io/service-name"]
					if sn == "" {
						continue
					}
					for _, item := range asSlice(ep.Raw, "endpoints") {
						em, ok := item.(map[string]any)
						if !ok {
							continue
						}
						if cond := asMap(em, "conditions"); cond != nil {
							if ready, ok := cond["ready"].(bool); ok && ready {
								readyMap[sn]++
							}
						}
					}
				}
				state = nsEndpointState{available: true, readyBySvc: readyMap}
			}
			nsEndpoints[svcNS] = state
		}
		if !state.available {
			return 0, false
		}
		return state.readyBySvc[svcName], true
	}

	for _, gvr := range []engine.GVR{engine.GVRValidatingWebhooks, engine.GVRMutatingWebhooks} {
		hooks, hErr := r.List(ctx, gvr, engine.ListOptions{})
		if hErr != nil {
			continue
		}
		for _, h := range hooks {
			var riskyFailClosed []string
			var earliestExpiry time.Time
			var expiringHooks []string
			zeroSvcSeen := make(map[string]bool)
			var zeroReadySvcs []string
			nonHASvcSeen := make(map[string]bool)
			var nonHASvcs []string

			for _, item := range asSlice(h.Raw, "webhooks") {
				wm, ok := item.(map[string]any)
				if !ok {
					continue
				}
				wName := strings.TrimSpace(fmt.Sprint(wm["name"]))
				if wName == "" || wName == "<nil>" {
					wName = h.Ref.Name
				}
				fp := strings.TrimSpace(fmt.Sprint(wm["failurePolicy"]))
				if fp == "<nil>" {
					fp = ""
				}

				if fp == "Fail" && webhookTargetsCoreControlPlane(wm) && !namespaceSelectorExcludesKubeSystem(wm["namespaceSelector"]) {
					riskyFailClosed = append(riskyFailClosed, wName)
				}

				clientCfg := asMap(wm, "clientConfig")
				// Strictly inspect clientConfig.service via K8s EndpointSlices; NEVER probe clientConfig.url over the network.
				if svc := asMap(clientCfg, "service"); svc != nil {
					svcName := strings.TrimSpace(fmt.Sprint(svc["name"]))
					svcNS := strings.TrimSpace(fmt.Sprint(svc["namespace"]))
					if svcNS == "" || svcNS == "<nil>" {
						svcNS = "default"
					}
					if svcName != "" && svcName != "<nil>" {
						if ready, ok := lookupReadyEndpoints(svcNS, svcName); ok {
							svcKey := svcNS + "/" + svcName
							switch {
							case ready == 0:
								if !zeroSvcSeen[svcKey] {
									zeroSvcSeen[svcKey] = true
									zeroReadySvcs = append(zeroReadySvcs, svcKey)
								}
							case ready < 2 && fp != "Ignore":
								if !nonHASvcSeen[svcKey] {
									nonHASvcSeen[svcKey] = true
									nonHASvcs = append(nonHASvcs, svcKey)
								}
							}
						}
					}
				}

				caB64, _ := clientCfg["caBundle"].(string)
				if caB64 != "" {
					if pemBytes, decErr := base64.StdEncoding.DecodeString(caB64); decErr == nil {
						if cert, cErr := parseFirstCert(pemBytes); cErr == nil && cert.NotAfter.Sub(now) < 30*24*time.Hour {
							expiringHooks = append(expiringHooks, wName)
							if earliestExpiry.IsZero() || cert.NotAfter.Before(earliestExpiry) {
								earliestExpiry = cert.NotAfter.UTC()
							}
						}
					}
				}
			}

			if len(riskyFailClosed) > 0 {
				summaryNames := formatWebhookNameList(riskyFailClosed)
				out = append(out, newUpgradeWebhookFinding(engine.SeverityWarning, h.Ref, gvr.Resource,
					"Admission Webhook Fail-Closed",
					fmt.Sprintf("WebhookConfiguration %s has %d fail-closed rule(s) targeting core control-plane resources without kube-system exclusion: %s", h.Ref.Name, len(riskyFailClosed), summaryNames),
					fmt.Sprintf("failurePolicy=Fail riskyRules=%d", len(riskyFailClosed)),
					"Ensure webhook backend has >=2 HA replicas and namespaceSelector excludes kube-system."))
			}

			if len(zeroReadySvcs) > 0 {
				sort.Strings(zeroReadySvcs)
				out = append(out, newUpgradeWebhookFinding(engine.SeverityCritical, h.Ref, gvr.Resource,
					"Webhook Backend Zero Ready Endpoints",
					fmt.Sprintf("WebhookConfiguration %s backend service(s) have 0 ready endpoints: %s", h.Ref.Name, formatWebhookNameList(zeroReadySvcs)),
					fmt.Sprintf("services=%s readyEndpoints=0", strings.Join(zeroReadySvcs, ",")),
					"Restore webhook backend pods or remove stale WebhookConfiguration before cluster upgrade."))
			}

			if len(nonHASvcs) > 0 {
				sort.Strings(nonHASvcs)
				out = append(out, newUpgradeWebhookFinding(engine.SeverityWarning, h.Ref, gvr.Resource,
					"Webhook Backend Not HA",
					fmt.Sprintf("WebhookConfiguration %s fail-closed backend service(s) have <2 ready endpoints: %s", h.Ref.Name, formatWebhookNameList(nonHASvcs)),
					fmt.Sprintf("services=%s readyEndpoints=1", strings.Join(nonHASvcs, ",")),
					"Scale webhook backend Deployment to >=2 replicas with a PodDisruptionBudget before node drains."))
			}

			if !earliestExpiry.IsZero() {
				out = append(out, newUpgradeWebhookFinding(engine.SeverityCritical, h.Ref, gvr.Resource,
					"Webhook CA Bundle Expiring",
					fmt.Sprintf("WebhookConfiguration %s CA bundle expires on %s (%d webhook(s): %s)", h.Ref.Name, earliestExpiry.Format(time.RFC3339), len(expiringHooks), formatWebhookNameList(expiringHooks)),
					"notAfter="+earliestExpiry.Format(time.RFC3339),
					"Rotate webhook CA certificate before cluster upgrade."))
			}
		}
	}

	return out, nil
}

func newUpgradeWebhookFinding(sev engine.Severity, ref engine.ResourceRef, fallbackResource, title, msg, evidence, remediation string) engine.Finding {
	if strings.TrimSpace(ref.Resource) == "" {
		ref.Resource = fallbackResource
	}
	f := newFindingWithMeta("k8s_upgrade_readiness", engine.FindingCategoryUpgrade, sev, ref, nil, title, msg, evidence, remediation)
	slug := strings.ReplaceAll(strings.ToLower(title), " ", "-")
	f.ID = fmt.Sprintf("k8s_upgrade_readiness:%s/%s:%s", ref.Resource, ref.FQN(), slug)
	return f
}

const maxWebhookNamePreview = 3

func formatWebhookNameList(names []string) string {
	if len(names) <= maxWebhookNamePreview {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s (+%d more)", strings.Join(names[:maxWebhookNamePreview], ", "), len(names)-maxWebhookNamePreview)
}

func webhookTargetsCoreControlPlane(wm map[string]any) bool {
	rawRules, hasRules := wm["rules"]
	if !hasRules || rawRules == nil {
		// Minimal legacy fixtures omitting rules are treated conservatively as core-targeting.
		return true
	}
	rules := asSlice(wm, "rules")
	if len(rules) == 0 {
		return false
	}
	for _, item := range rules {
		rm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		groups := asSlice(rm, "apiGroups")
		resources := asSlice(rm, "resources")
		for _, gRaw := range groups {
			g := strings.ToLower(strings.TrimSpace(fmt.Sprint(gRaw)))
			if g == "<nil>" {
				g = ""
			}
			for _, rRaw := range resources {
				res := strings.ToLower(strings.TrimSpace(fmt.Sprint(rRaw)))
				if res == "" || res == "<nil>" {
					continue
				}
				if base, _, hasSub := strings.Cut(res, "/"); hasSub {
					res = base
				}
				if matchesCoreWebhookTuple(g, res) {
					return true
				}
			}
		}
	}
	return false
}

func matchesCoreWebhookTuple(apiGroup, resource string) bool {
	switch apiGroup {
	case "*":
		switch resource {
		case "*", "pods", "nodes", "namespaces", "endpoints", "services", "events", "secrets", "configmaps",
			"deployments", "daemonsets", "replicasets", "statefulsets",
			"endpointslices", "leases":
			return true
		}
	case "":
		switch resource {
		case "*", "pods", "nodes", "namespaces", "endpoints", "services", "events", "secrets", "configmaps":
			return true
		}
	case "apps":
		switch resource {
		case "*", "deployments", "daemonsets", "replicasets", "statefulsets":
			return true
		}
	case "discovery.k8s.io":
		return resource == "*" || resource == "endpointslices"
	case "coordination.k8s.io":
		return resource == "*" || resource == "leases"
	}
	return false
}

func namespaceSelectorExcludesKubeSystem(rawSel any) bool {
	sel, ok := rawSel.(map[string]any)
	if !ok || len(sel) == 0 {
		return false
	}
	isNSIdentityKey := func(k string) bool {
		return k == "kubernetes.io/metadata.name" || k == "name"
	}

	for k, v := range asMap(sel, "matchLabels") {
		key := strings.TrimSpace(k)
		if !isNSIdentityKey(key) {
			continue
		}
		if strings.TrimSpace(fmt.Sprint(v)) != "kube-system" {
			return true
		}
	}

	for _, item := range asSlice(sel, "matchExpressions") {
		em, ok := item.(map[string]any)
		if !ok {
			continue
		}
		key := strings.TrimSpace(fmt.Sprint(em["key"]))
		if !isNSIdentityKey(key) {
			continue
		}
		op := strings.TrimSpace(fmt.Sprint(em["operator"]))
		var values []string
		for _, rv := range asSlice(em, "values") {
			values = append(values, strings.TrimSpace(fmt.Sprint(rv)))
		}
		switch op {
		case "NotIn":
			if strInSlice(values, "kube-system") {
				return true
			}
		case "In":
			if len(values) > 0 && !strInSlice(values, "kube-system") {
				return true
			}
		case "DoesNotExist":
			if key == "kubernetes.io/metadata.name" {
				return true
			}
		case "Exists":
			// Matches kube-system; does not exclude it.
		}
	}
	return false
}

func parseKubeletMinor(v string) (int, bool) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(v), "v")
	parts := strings.Split(trimmed, ".")
	if len(parts) < 2 {
		return 0, false
	}
	minorStr := parts[1]
	var digits strings.Builder
	for _, r := range minorStr {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		} else {
			break
		}
	}
	if digits.Len() == 0 {
		return 0, false
	}
	n, err := strconv.Atoi(digits.String())
	if err != nil {
		return 0, false
	}
	return n, true
}
