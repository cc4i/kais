package health

import (
	"context"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

var deprecatedAPIVersions = map[string]string{
	"extensions/v1beta1":                   "networking.k8s.io/v1 or apps/v1",
	"networking.k8s.io/v1beta1":            "networking.k8s.io/v1",
	"policy/v1beta1":                       "policy/v1",
	"batch/v1beta1":                        "batch/v1",
	"autoscaling/v2beta1":                  "autoscaling/v2",
	"autoscaling/v2beta2":                  "autoscaling/v2",
	"flowcontrol.apiserver.k8s.io/v1beta2": "flowcontrol.apiserver.k8s.io/v1",
	"flowcontrol.apiserver.k8s.io/v1beta3": "flowcontrol.apiserver.k8s.io/v1",
}

// 13. k8s_upgrade_readiness
type upgradeReadinessAnalyzer struct{}

func (upgradeReadinessAnalyzer) Name() string { return "k8s_upgrade_readiness" }
func (upgradeReadinessAnalyzer) RequiredGVRs() []engine.GVR {
	return []engine.GVR{engine.GVRNodes}
}

func (upgradeReadinessAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, error) {
	var out []engine.Finding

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
	if minMinor >= 0 && (maxMinor-minMinor) > 2 {
		out = append(out, newFinding("k8s_upgrade_readiness", engine.SeverityCritical,
			engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "cluster-version-skew"},
			"Kubelet Version Skew Exceeds Policy",
			fmt.Sprintf("Node kubelet minor skew is %d (>2): oldest %s vs newest %s", maxMinor-minMinor, minNode, maxNode),
			fmt.Sprintf("skew=%d", maxMinor-minMinor),
			"Upgrade lagging node pools before upgrading control plane."))
	}

	// 2. Deprecated API version scan inside Helm v3 release manifests (values discarded).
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
				if replacement, isDep := deprecatedAPIVersions[av]; isDep && !foundDep[av] {
					foundDep[av] = true
					out = append(out, newFinding("k8s_upgrade_readiness", engine.SeverityCritical, s.Ref,
						"Deprecated API In Helm Release",
						fmt.Sprintf("Helm release %s manifest uses deprecated apiVersion %s (migrate to %s)", meta.Name, av, replacement),
						"apiVersion="+av,
						"Upgrade chart templates to "+replacement+" prior to cluster upgrade."))
				}
			}
		}
	}

	// 3. PDB drain blockers (DisruptionsAllowed == 0).
	if pdbs, pErr := r.List(ctx, engine.GVRPodDisruptionBudgets, engine.ListOptions{Namespace: ns}); pErr == nil {
		for _, pdb := range pdbs {
			if toInt(asMap(pdb.Raw, "status")["disruptionsAllowed"]) == 0 {
				out = append(out, newFinding("k8s_upgrade_readiness", engine.SeverityWarning, pdb.Ref,
					"Upgrade Drain Blocker PDB",
					fmt.Sprintf("PDB %s has DisruptionsAllowed=0 and will block node drains during upgrade", pdb.Ref.FQN()),
					"disruptionsAllowed=0",
					"Scale workload or adjust PDB minAvailable/maxUnavailable before draining nodes."))
			}
		}
	}

	// 4. Admission webhooks with failurePolicy: Fail and/or expiring caBundle.
	now := time.Now().UTC()
	for _, gvr := range []engine.GVR{engine.GVRValidatingWebhooks, engine.GVRMutatingWebhooks} {
		hooks, hErr := r.List(ctx, gvr, engine.ListOptions{})
		if hErr != nil {
			continue
		}
		for _, h := range hooks {
			for _, item := range asSlice(h.Raw, "webhooks") {
				wm, ok := item.(map[string]any)
				if !ok {
					continue
				}
				wName := fmt.Sprint(wm["name"])
				if fmt.Sprint(wm["failurePolicy"]) == "Fail" {
					out = append(out, newFinding("k8s_upgrade_readiness", engine.SeverityWarning, h.Ref,
						"Admission Webhook Fail-Closed",
						fmt.Sprintf("Webhook %s (%s) sets failurePolicy=Fail (can block upgrade control-plane calls)", wName, h.Ref.Name),
						"failurePolicy=Fail",
						"Ensure webhook backend has >=2 HA replicas and namespaceSelector excludes kube-system."))
				}
				caB64, _ := asMap(wm, "clientConfig")["caBundle"].(string)
				if caB64 != "" {
					if pemBytes, decErr := base64.StdEncoding.DecodeString(caB64); decErr == nil {
						if cert, cErr := parseFirstCert(pemBytes); cErr == nil && cert.NotAfter.Sub(now) < 30*24*time.Hour {
							out = append(out, newFinding("k8s_upgrade_readiness", engine.SeverityCritical, h.Ref,
								"Webhook CA Bundle Expiring",
								fmt.Sprintf("Webhook %s CA bundle expires on %s", wName, cert.NotAfter.Format(time.RFC3339)),
								"notAfter="+cert.NotAfter.Format(time.RFC3339),
								"Rotate webhook CA certificate before cluster upgrade."))
						}
					}
				}
			}
		}
	}

	return out, nil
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
