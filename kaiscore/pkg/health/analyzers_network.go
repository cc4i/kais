package health

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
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
	for _, s := range svcs {
		svcSet[s.Ref.Namespace+"/"+s.Ref.Name] = true
		spec := asMap(s.Raw, "spec")
		if fmt.Sprint(spec["type"]) == "LoadBalancer" {
			lb := asMap(asMap(s.Raw, "status"), "loadBalancer")
			if len(asSlice(lb, "ingress")) == 0 {
				out = append(out, newFinding("networking_policy", engine.SeverityWarning, s.Ref,
					"Pending LoadBalancer",
					fmt.Sprintf("LoadBalancer Service %s has no external ingress IP/hostname", s.Ref.FQN()),
					"status.loadBalancer.ingress=[]",
					"Check cloud controller manager events and subnet quotas."))
			}
		}
	}

	readyBySvc := make(map[string]int)
	if slices, eErr := r.List(ctx, engine.GVREndpointSlices, engine.ListOptions{Namespace: ns}); eErr == nil {
		for _, ep := range slices {
			svcName := ep.Labels["kubernetes.io/service-name"]
			if svcName == "" {
				continue
			}
			key := ep.Ref.Namespace + "/" + svcName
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
	}
	for _, s := range svcs {
		spec := asMap(s.Raw, "spec")
		if len(asMap(spec, "selector")) == 0 {
			continue
		}
		key := s.Ref.Namespace + "/" + s.Ref.Name
		if readyBySvc[key] == 0 {
			out = append(out, newFinding("networking_policy", engine.SeverityCritical, s.Ref,
				"Service Zero Ready Endpoints",
				fmt.Sprintf("Service %s has 0 ready EndpointSlice addresses", s.Ref.FQN()),
				"readyEndpoints=0",
				"Verify Pod readiness probes and Service selector labels."))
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
						out = append(out, newFinding("networking_policy", engine.SeverityCritical, ing.Ref,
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
				out = append(out, newFinding("networking_policy", engine.SeverityWarning, np.Ref,
					"NetworkPolicy Default-Deny Ingress",
					fmt.Sprintf("NetworkPolicy %s selects pods with policyTypes=[Ingress] and 0 allow rules", np.Ref.FQN()),
					"ingress=[]",
					"Verify an explicit allow NetworkPolicy permits required ingress traffic."))
			}
			if hasEgressType && len(asSlice(spec, "egress")) == 0 {
				out = append(out, newFinding("networking_policy", engine.SeverityWarning, np.Ref,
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
		curR := toInt(asMap(h.Raw, "status")["currentReplicas"])
		if maxR > 0 && curR >= maxR {
			out = append(out, newFinding("autoscaling_pdb", engine.SeverityWarning, h.Ref,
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
		allowed := toInt(asMap(pdb.Raw, "status")["disruptionsAllowed"])
		if allowed == 0 {
			out = append(out, newFinding("autoscaling_pdb", engine.SeverityWarning, pdb.Ref,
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
		for resName, hVal := range hard {
			h := toFloat(hVal)
			u := toFloat(used[resName])
			if h > 0 && (u/h) >= 0.85 {
				out = append(out, newFinding("quota_limits", engine.SeverityWarning, q.Ref,
					"ResourceQuota High Utilization",
					fmt.Sprintf("ResourceQuota %s resource %s at %.0f%% (%.0f/%.0f)", q.Ref.FQN(), resName, (u/h)*100, u, h),
					fmt.Sprintf("%s=%.0f/%.0f", resName, u, h),
					"Raise ResourceQuota ceiling or reclaim idle workloads."))
			}
		}
	}
	if pods, pErr := r.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ns}); pErr == nil {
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
				out = append(out, newFinding("quota_limits", engine.SeverityInfo, p.Ref,
					"BestEffort QoS Pod",
					fmt.Sprintf("Pod %s defines no CPU/Memory requests or limits", p.Ref.FQN()),
					"qosClass=BestEffort",
					"Set container requests and limits to avoid eviction under node pressure."))
			}
		}
	}
	return out, nil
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
		remaining := cert.NotAfter.Sub(now)
		days := int(remaining.Hours() / 24)
		if remaining < 7*24*time.Hour {
			out = append(out, newFinding("tls_cert_expiry", engine.SeverityCritical, s.Ref,
				"TLS Certificate Expiring Critically",
				fmt.Sprintf("TLS Secret %s certificate (%s) expires in %d day(s) (%s)", s.Ref.FQN(), cert.Subject.CommonName, days, cert.NotAfter.Format(time.RFC3339)),
				fmt.Sprintf("notAfter=%s", cert.NotAfter.Format(time.RFC3339)),
				"Renew TLS certificate immediately or inspect cert-manager Certificate/Issuer."))
		} else if remaining < 30*24*time.Hour {
			out = append(out, newFinding("tls_cert_expiry", engine.SeverityWarning, s.Ref,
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
