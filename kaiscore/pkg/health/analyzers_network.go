package health

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// 5. networking_policy (0-endpoint Services, pending LBs, dangling Ingresses, static default-deny NetworkPolicy)
type networkingPolicyAnalyzer struct{}

func (networkingPolicyAnalyzer) Name() string { return "networking_policy" }
func (networkingPolicyAnalyzer) RequiredGVRs() []engine.GVR {
	return []engine.GVR{engine.GVRServices}
}
func (networkingPolicyAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, error) {
	var out []engine.Finding
	svcs, err := r.List(ctx, engine.GVRServices, engine.ListOptions{Namespace: ns})
	if err != nil {
		return nil, err
	}
	svcSet := make(map[string]bool, len(svcs))
	hasSelectorSvc := false
	for _, s := range svcs {
		svcSet[s.Ref.Namespace+"/"+s.Ref.Name] = true
		spec := asMap(s.Raw, "spec")
		if len(asMap(spec, "selector")) > 0 {
			hasSelectorSvc = true
		}
		if fmt.Sprint(spec["type"]) == "LoadBalancer" {
			lb := asMap(asMap(s.Raw, "status"), "loadBalancer")
			if len(asSlice(lb, "ingress")) == 0 {
				out = append(out, newFindingWithMeta("networking_policy", engine.FindingCategoryRuntime, engine.SeverityWarning, s.Ref, docCreatedAt(s),
					"Pending LoadBalancer",
					fmt.Sprintf("LoadBalancer Service %s has no external ingress IP/hostname", s.Ref.FQN()),
					"status.loadBalancer.ingress=[]",
					"Check cloud controller manager events and subnet quotas."))
			}
		}
	}

	if hasSelectorSvc {
		readyBySvc := make(map[string]int)
		sliceTimeBySvc := make(map[string]*time.Time)
		slices, eErr := r.List(ctx, engine.GVREndpointSlices, engine.ListOptions{Namespace: ns})
		if eErr != nil {
			reason := eErr.Error()
			if errors.Is(eErr, engine.ErrForbidden) {
				reason = "RBAC denied list on endpointslices"
			}
			epRef := engine.ResourceRef{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices", Namespace: ns, Name: "endpointslices-unavailable"}
			out = append(out, newFindingWithMeta("networking_policy", engine.FindingCategoryRuntime, engine.SeverityInfo, epRef, nil,
				"EndpointSlices Inspection Unavailable",
				fmt.Sprintf("Skipped Service ready-endpoint checks because EndpointSlices list failed: %s", reason),
				"endpointSlicesListError",
				"Grant read-only list access on discovery.k8s.io/v1 endpointslices to verify Service endpoint readiness."))
		} else {
			for _, ep := range slices {
				svcName := ep.Labels["kubernetes.io/service-name"]
				if svcName == "" {
					continue
				}
				key := ep.Ref.Namespace + "/" + svcName
				sliceTimeBySvc[key] = latestK8sTime(sliceTimeBySvc[key], docCreatedAt(ep))
				for _, item := range asSlice(ep.Raw, "endpoints") {
					em, ok := item.(map[string]any)
					if !ok {
						continue
					}
					if cond := asMap(em, "conditions"); cond != nil {
						if ready, ok := cond["ready"].(bool); ok && ready {
							readyBySvc[key]++
						}
					}
				}
			}
			for _, s := range svcs {
				spec := asMap(s.Raw, "spec")
				if len(asMap(spec, "selector")) == 0 {
					continue
				}
				key := s.Ref.Namespace + "/" + s.Ref.Name
				if readyBySvc[key] == 0 {
					obs := firstK8sTime(sliceTimeBySvc[key], docCreatedAt(s))
					out = append(out, newFindingWithMeta("networking_policy", engine.FindingCategoryRuntime, engine.SeverityCritical, s.Ref, obs,
						"Service Zero Ready Endpoints",
						fmt.Sprintf("Service %s has 0 ready EndpointSlice addresses", s.Ref.FQN()),
						"readyEndpoints=0",
						"Verify Pod readiness probes and Service selector labels."))
				}
			}
		}
	}

	if ings, iErr := r.List(ctx, engine.GVRIngresses, engine.ListOptions{Namespace: ns}); iErr == nil {
		for _, ing := range ings {
			for _, rule := range asSlice(asMap(ing.Raw, "spec"), "rules") {
				rm, ok := rule.(map[string]any)
				if !ok {
					continue
				}
				for _, p := range asSlice(asMap(rm, "http"), "paths") {
					pm, ok := p.(map[string]any)
					if !ok {
						continue
					}
					svcName := fmt.Sprint(asMap(asMap(pm, "backend"), "service")["name"])
					if svcName != "" && svcName != "<nil>" && !svcSet[ing.Ref.Namespace+"/"+svcName] {
						out = append(out, newFindingWithMeta("networking_policy", engine.FindingCategoryRuntime, engine.SeverityCritical, ing.Ref, docCreatedAt(ing),
							"Ingress Dangling Backend",
							fmt.Sprintf("Ingress %s references missing Service %s", ing.Ref.FQN(), svcName),
							"missingService="+svcName,
							"Create backend Service or update Ingress routing rules."))
					}
				}
			}
		}
	}

	// Static NetworkPolicy default-deny reachability trap detector.
	if netpols, npErr := r.List(ctx, engine.GVRNetworkPolicies, engine.ListOptions{Namespace: ns}); npErr == nil {
		for _, np := range netpols {
			spec := asMap(np.Raw, "spec")
			hasIngressType := false
			hasEgressType := false
			for _, pt := range asSlice(spec, "policyTypes") {
				switch fmt.Sprint(pt) {
				case "Ingress":
					hasIngressType = true
				case "Egress":
					hasEgressType = true
				}
			}
			if hasIngressType && len(asSlice(spec, "ingress")) == 0 {
				out = append(out, newFindingWithMeta("networking_policy", engine.FindingCategoryPosture, engine.SeverityWarning, np.Ref, nil,
					"NetworkPolicy Default-Deny Ingress",
					fmt.Sprintf("NetworkPolicy %s selects pods with policyTypes=[Ingress] and 0 allow rules", np.Ref.FQN()),
					"ingress=[]",
					"Verify an explicit allow NetworkPolicy permits required ingress traffic."))
			}
			if hasEgressType && len(asSlice(spec, "egress")) == 0 {
				out = append(out, newFindingWithMeta("networking_policy", engine.FindingCategoryPosture, engine.SeverityWarning, np.Ref, nil,
					"NetworkPolicy Default-Deny Egress",
					fmt.Sprintf("NetworkPolicy %s selects pods with policyTypes=[Egress] and 0 allow rules", np.Ref.FQN()),
					"egress=[]",
					"Verify CoreDNS (UDP/TCP 53) and upstream egress rules are permitted."))
			}
		}
	}
	return out, nil
}

// 6. autoscaling_pdb
type autoscalingPDBAnalyzer struct{}

func (autoscalingPDBAnalyzer) Name() string { return "autoscaling_pdb" }
func (autoscalingPDBAnalyzer) RequiredGVRs() []engine.GVR {
	return []engine.GVR{engine.GVRHorizontalPodAutoscalers, engine.GVRPodDisruptionBudgets}
}
func (autoscalingPDBAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, error) {
	var out []engine.Finding
	hpas, err := r.List(ctx, engine.GVRHorizontalPodAutoscalers, engine.ListOptions{Namespace: ns})
	if err != nil {
		return nil, err
	}
	for _, h := range hpas {
		maxR := toInt(asMap(h.Raw, "spec")["maxReplicas"])
		status := asMap(h.Raw, "status")
		curR := toInt(status["currentReplicas"])
		if maxR > 0 && curR >= maxR {
			obs := firstK8sTime(parseK8sTime(status["lastScaleTime"]), latestConditionTime(status), docCreatedAt(h))
			out = append(out, newFindingWithMeta("autoscaling_pdb", engine.FindingCategoryRuntime, engine.SeverityWarning, h.Ref, obs,
				"HPA Pinned At MaxReplicas",
				fmt.Sprintf("HPA %s is saturated at %d/%d replicas", h.Ref.FQN(), curR, maxR),
				fmt.Sprintf("replicas=%d/%d", curR, maxR),
				"Evaluate workload CPU/CFS throttling and raise HPA maxReplicas."))
		}
	}

	pdbs, err := r.List(ctx, engine.GVRPodDisruptionBudgets, engine.ListOptions{Namespace: ns})
	if err != nil {
		return nil, err
	}
	for _, pdb := range pdbs {
		status := asMap(pdb.Raw, "status")
		allowed := toInt(status["disruptionsAllowed"])
		if allowed == 0 {
			obs := firstK8sTime(latestConditionTime(status), docCreatedAt(pdb))
			out = append(out, newFindingWithMeta("autoscaling_pdb", engine.FindingCategoryRuntime, engine.SeverityWarning, pdb.Ref, obs,
				"PDB DisruptionsAllowed Zero",
				fmt.Sprintf("PDB %s has DisruptionsAllowed=0 (blocks voluntary node drains)", pdb.Ref.FQN()),
				"disruptionsAllowed=0",
				"Ensure healthy replicas exceed minAvailable before node upgrades/drains."))
		}
	}
	return out, nil
}

// 7. quota_limits
type quotaLimitsAnalyzer struct{}

func (quotaLimitsAnalyzer) Name() string { return "quota_limits" }
func (quotaLimitsAnalyzer) RequiredGVRs() []engine.GVR {
	return []engine.GVR{engine.GVRResourceQuotas}
}
func (quotaLimitsAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, error) {
	var out []engine.Finding
	quotas, err := r.List(ctx, engine.GVRResourceQuotas, engine.ListOptions{Namespace: ns})
	if err != nil {
		return nil, err
	}
	for _, q := range quotas {
		status := asMap(q.Raw, "status")
		hard := asMap(status, "hard")
		used := asMap(status, "used")
		resNames := make([]string, 0, len(hard))
		for resName := range hard {
			resNames = append(resNames, resName)
		}
		sort.Strings(resNames)
		for _, resName := range resNames {
			hardRaw := rawQuantityString(hard[resName])
			h, hOK := parseQuotaQuantity(resName, hardRaw)
			if !hOK || h <= 0 {
				continue
			}
			usedRaw := rawQuantityString(used[resName])
			if usedRaw == "" {
				usedRaw = "0"
			}
			u, uOK := parseQuotaQuantity(resName, usedRaw)
			if !uOK {
				continue
			}
			if (u / h) >= 0.85 {
				f := newFindingWithMeta("quota_limits", engine.FindingCategoryRuntime, engine.SeverityWarning, q.Ref, docCreatedAt(q),
					"ResourceQuota High Utilization",
					fmt.Sprintf("ResourceQuota %s resource %s at %.0f%% (%s/%s)", q.Ref.FQN(), resName, (u/h)*100, usedRaw, hardRaw),
					fmt.Sprintf("%s=%s/%s", resName, usedRaw, hardRaw),
					"Raise ResourceQuota ceiling or reclaim idle workloads.")
				f.ID = fmt.Sprintf("quota_limits:%s:resourcequota-high-utilization:%s", q.Ref.FQN(), resName)
				out = append(out, f)
			}
		}
	}

	// Optional LimitRange audit (GVRLimitRanges is intentionally NOT in RequiredGVRs; degrades silently on RBAC/API errors).
	limitRanges, lrErr := r.List(ctx, engine.GVRLimitRanges, engine.ListOptions{Namespace: ns})
	if lrErr != nil {
		limitRanges = nil
	}

	if pods, pErr := r.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ns}); pErr == nil {
		if len(limitRanges) > 0 {
			out = append(out, auditPodLimitRanges(pods, limitRanges)...)
		}
		for _, p := range pods {
			containers := asSlice(asMap(p.Raw, "spec"), "containers")
			bestEffort := len(containers) > 0
			for _, c := range containers {
				cm, ok := c.(map[string]any)
				if !ok {
					continue
				}
				res := asMap(cm, "resources")
				if len(asMap(res, "requests")) > 0 || len(asMap(res, "limits")) > 0 {
					bestEffort = false
					break
				}
			}
			if bestEffort {
				out = append(out, newFindingWithMeta("quota_limits", engine.FindingCategoryPosture, engine.SeverityInfo, p.Ref, nil,
					"BestEffort QoS Pod",
					fmt.Sprintf("Pod %s defines no CPU/Memory requests or limits", p.Ref.FQN()),
					"qosClass=BestEffort",
					"Set container requests and limits to avoid eviction under node pressure."))
			}
		}
	}
	return out, nil
}

func rawQuantityString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(x)
	case int:
		return strconv.Itoa(x)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		s := strings.TrimSpace(fmt.Sprint(v))
		if s == "<nil>" {
			return ""
		}
		return s
	}
}

func parseQuotaQuantity(resName, raw string) (float64, bool) {
	low := strings.ToLower(strings.TrimSpace(resName))
	switch {
	case low == "cpu" || strings.HasSuffix(low, ".cpu"):
		m, ok := engine.ParseQuantityMilliCPU(raw)
		return float64(m), ok
	case low == "memory" || low == "storage" || low == "ephemeral-storage" ||
		strings.HasSuffix(low, ".memory") || strings.HasSuffix(low, ".storage") || strings.HasSuffix(low, ".ephemeral-storage"):
		b, ok := engine.ParseQuantityBytes(raw)
		return float64(b), ok
	default:
		return engine.ParseQuantityDecimal(raw)
	}
}

func auditPodLimitRanges(pods, limitRanges []engine.ResourceDoc) []engine.Finding {
	byNS := make(map[string][]engine.ResourceDoc)
	for _, lr := range limitRanges {
		byNS[lr.Ref.Namespace] = append(byNS[lr.Ref.Namespace], lr)
	}
	var out []engine.Finding
	seen := make(map[string]bool)
	for _, p := range pods {
		lrs := byNS[p.Ref.Namespace]
		if len(lrs) == 0 {
			continue
		}
		spec := asMap(p.Raw, "spec")
		var containers []any
		containers = append(containers, asSlice(spec, "containers")...)
		containers = append(containers, asSlice(spec, "initContainers")...)
		for _, lr := range lrs {
			for _, item := range asSlice(asMap(lr.Raw, "spec"), "limits") {
				lm, ok := item.(map[string]any)
				if !ok {
					continue
				}
				lType := strings.TrimSpace(fmt.Sprint(lm["type"]))
				if lType != "" && lType != "<nil>" && lType != "Container" {
					continue
				}
				maxMap := asMap(lm, "max")
				minMap := asMap(lm, "min")
				for _, c := range containers {
					cm, ok := c.(map[string]any)
					if !ok {
						continue
					}
					cName := fmt.Sprint(cm["name"])
					res := asMap(cm, "resources")
					for _, kindPair := range []struct {
						label string
						vals  map[string]any
					}{
						{label: "requests", vals: asMap(res, "requests")},
						{label: "limits", vals: asMap(res, "limits")},
					} {
						if len(kindPair.vals) == 0 {
							continue
						}
						for resKey, maxRawVal := range maxMap {
							actualRaw := rawQuantityString(kindPair.vals[resKey])
							if actualRaw == "" {
								continue
							}
							maxRaw := rawQuantityString(maxRawVal)
							actual, aOK := parseQuotaQuantity(resKey, actualRaw)
							maxVal, mOK := parseQuotaQuantity(resKey, maxRaw)
							if aOK && mOK && actual > maxVal {
								dedupKey := fmt.Sprintf("%s|%s|%s|%s|max", p.Ref.FQN(), cName, lr.Ref.Name, resKey)
								if seen[dedupKey] {
									continue
								}
								seen[dedupKey] = true
								f := newFindingWithMeta("quota_limits", engine.FindingCategoryRuntime, engine.SeverityWarning, p.Ref, docCreatedAt(p),
									"LimitRange Violation",
									fmt.Sprintf("Pod %s container %s %s.%s (%s) exceeds LimitRange %s max (%s)", p.Ref.FQN(), cName, kindPair.label, resKey, actualRaw, lr.Ref.Name, maxRaw),
									fmt.Sprintf("limitRange=%s container=%s %s.%s=%s max=%s", lr.Ref.Name, cName, kindPair.label, resKey, actualRaw, maxRaw),
									"Adjust container resource requests/limits or update namespace LimitRange bounds.")
								f.ID = fmt.Sprintf("quota_limits:%s:limitrange-violation:%s:%s:max", p.Ref.FQN(), cName, resKey)
								out = append(out, f)
							}
						}
						for resKey, minRawVal := range minMap {
							actualRaw := rawQuantityString(kindPair.vals[resKey])
							if actualRaw == "" {
								continue
							}
							minRaw := rawQuantityString(minRawVal)
							actual, aOK := parseQuotaQuantity(resKey, actualRaw)
							minVal, mOK := parseQuotaQuantity(resKey, minRaw)
							if aOK && mOK && actual < minVal {
								dedupKey := fmt.Sprintf("%s|%s|%s|%s|min", p.Ref.FQN(), cName, lr.Ref.Name, resKey)
								if seen[dedupKey] {
									continue
								}
								seen[dedupKey] = true
								f := newFindingWithMeta("quota_limits", engine.FindingCategoryRuntime, engine.SeverityWarning, p.Ref, docCreatedAt(p),
									"LimitRange Violation",
									fmt.Sprintf("Pod %s container %s %s.%s (%s) is below LimitRange %s min (%s)", p.Ref.FQN(), cName, kindPair.label, resKey, actualRaw, lr.Ref.Name, minRaw),
									fmt.Sprintf("limitRange=%s container=%s %s.%s=%s min=%s", lr.Ref.Name, cName, kindPair.label, resKey, actualRaw, minRaw),
									"Adjust container resource requests/limits or update namespace LimitRange bounds.")
								f.ID = fmt.Sprintf("quota_limits:%s:limitrange-violation:%s:%s:min", p.Ref.FQN(), cName, resKey)
								out = append(out, f)
							}
						}
					}
				}
			}
		}
	}
	return out
}

// 8. tls_cert_expiry (parses ONLY tls.crt locally via x509; NEVER accesses tls.key)
type tlsCertExpiryAnalyzer struct{}

func (tlsCertExpiryAnalyzer) Name() string { return "tls_cert_expiry" }
func (tlsCertExpiryAnalyzer) RequiredGVRs() []engine.GVR {
	return []engine.GVR{engine.GVRSecrets}
}
func (tlsCertExpiryAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, error) {
	secrets, err := r.List(ctx, engine.GVRSecrets, engine.ListOptions{Namespace: ns})
	if err != nil {
		return nil, err
	}
	var out []engine.Finding
	now := time.Now().UTC()
	for _, s := range secrets {
		if fmt.Sprint(s.Raw["type"]) != "kubernetes.io/tls" {
			continue
		}
		data := asMap(s.Raw, "data")
		crtB64, ok := data["tls.crt"].(string)
		if !ok || crtB64 == "" {
			continue
		}
		pemBytes, err := base64.StdEncoding.DecodeString(crtB64)
		if err != nil {
			continue
		}
		cert, err := parseFirstCert(pemBytes)
		if err != nil {
			continue
		}
		obs := firstK8sTime(docCreatedAt(s), parseK8sTime(cert.NotBefore))
		remaining := cert.NotAfter.Sub(now)
		days := int(remaining.Hours() / 24)
		if remaining < 7*24*time.Hour {
			out = append(out, newFindingWithMeta("tls_cert_expiry", engine.FindingCategoryRuntime, engine.SeverityCritical, s.Ref, obs,
				"TLS Certificate Expiring Critically",
				fmt.Sprintf("TLS Secret %s certificate (%s) expires in %d day(s) (%s)", s.Ref.FQN(), cert.Subject.CommonName, days, cert.NotAfter.Format(time.RFC3339)),
				fmt.Sprintf("notAfter=%s", cert.NotAfter.Format(time.RFC3339)),
				"Renew TLS certificate immediately or inspect cert-manager Certificate/Issuer."))
		} else if remaining < 30*24*time.Hour {
			out = append(out, newFindingWithMeta("tls_cert_expiry", engine.FindingCategoryRuntime, engine.SeverityWarning, s.Ref, obs,
				"TLS Certificate Expiring Soon",
				fmt.Sprintf("TLS Secret %s certificate (%s) expires in %d day(s)", s.Ref.FQN(), cert.Subject.CommonName, days),
				fmt.Sprintf("notAfter=%s", cert.NotAfter.Format(time.RFC3339)),
				"Schedule TLS certificate rotation before expiry."))
		}
	}
	return out, nil
}

func parseFirstCert(pemBytes []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, fmt.Errorf("no PEM block found")
	}
	return x509.ParseCertificate(block.Bytes)
}
