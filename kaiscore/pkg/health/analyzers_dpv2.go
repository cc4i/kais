package health

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// 14. anetd_datapath_health
type anetdDatapathHealthAnalyzer struct{}

func (anetdDatapathHealthAnalyzer) Name() string { return "anetd_datapath_health" }
func (anetdDatapathHealthAnalyzer) RequiredGVRs() []engine.GVR {
	return nil
}

func (anetdDatapathHealthAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, _ string) ([]engine.Finding, error) {
	caps, _ := r.Capabilities(ctx)
	dpv2Active := caps != nil && caps.DataplaneV2

	canPods, podCanErr := r.CanI(ctx, "kube-system", engine.GVRPods, "", "list")
	canDS, dsCanErr := r.CanI(ctx, "kube-system", engine.GVRDaemonSets, "", "list")
	podsAllowed := podCanErr == nil && canPods
	dsAllowed := dsCanErr == nil && canDS

	if !dpv2Active && !podsAllowed && !dsAllowed {
		if hasAnyDPv2CRD(ctx, r) {
			return nil, fmt.Errorf("%w: RBAC denied list on kube-system pods/daemonsets", ErrAnalyzerSkippedRBAC)
		}
		return nil, fmt.Errorf("%w: Dataplane V2 not active", ErrAnalyzerSkippedAPI)
	}

	var (
		anetdPods []engine.ResourceDoc
		anetdDS   []engine.ResourceDoc
	)
	if podsAllowed {
		var err error
		anetdPods, err = listAnetdPods(ctx, r)
		if err != nil {
			return nil, classifyListError(err)
		}
	} else if dpv2Active {
		return nil, fmt.Errorf("%w: RBAC denied list on kube-system pods", ErrAnalyzerSkippedRBAC)
	}

	if dsAllowed {
		dsList, err := r.List(ctx, engine.GVRDaemonSets, engine.ListOptions{Namespace: "kube-system"})
		if err == nil {
			for _, ds := range dsList {
				if isAnetdResource(ds) {
					anetdDS = append(anetdDS, ds)
				}
			}
		} else if errors.Is(err, engine.ErrForbidden) && len(anetdPods) == 0 {
			return nil, fmt.Errorf("%w: kube-system daemonsets list forbidden", ErrAnalyzerSkippedRBAC)
		}
	}

	if !dpv2Active && len(anetdPods) == 0 && len(anetdDS) == 0 {
		return nil, fmt.Errorf("%w: Dataplane V2 not active (no kube-system anetd)", ErrAnalyzerSkippedAPI)
	}

	var out []engine.Finding
	podOutages := 0
	for _, p := range anetdPods {
		nodeName := strings.TrimSpace(fmt.Sprint(asMap(p.Raw, "spec")["nodeName"]))
		if nodeName == "<nil>" {
			nodeName = ""
		}
		targetRef := p.Ref
		nodeLabel := "unscheduled"
		if nodeName != "" {
			targetRef = engine.ResourceRef{Version: "v1", Resource: "nodes", Name: nodeName}
			nodeLabel = nodeName
		}

		unhealthy, reason, maxRestarts := inspectAnetdPod(p)
		obs := anetdPodObservedAt(p)
		if unhealthy {
			podOutages++
			out = append(out, newFindingWithMeta("anetd_datapath_health", engine.FindingCategoryRuntime, engine.SeverityCritical, targetRef, obs,
				"Dataplane V2 anetd Unhealthy",
				fmt.Sprintf("Dataplane V2 agent %s on node %s is %s (restarts=%d)", p.Ref.FQN(), nodeLabel, reason, maxRestarts),
				fmt.Sprintf("pod=%s status=%s restarts=%d", p.Ref.FQN(), reason, maxRestarts),
				"Inspect kube-system anetd pod logs, eBPF mount health, and node CNI conditions."))
			continue
		}
		if maxRestarts > 3 {
			out = append(out, newFindingWithMeta("anetd_datapath_health", engine.FindingCategoryRuntime, engine.SeverityWarning, targetRef, obs,
				"Dataplane V2 anetd High Restarts",
				fmt.Sprintf("Dataplane V2 agent %s on node %s restarted %d times", p.Ref.FQN(), nodeLabel, maxRestarts),
				fmt.Sprintf("pod=%s restarts=%d", p.Ref.FQN(), maxRestarts),
				"Inspect previous anetd container termination logs for eBPF map or OOM restarts."))
		}
	}

	for _, ds := range anetdDS {
		status := asMap(ds.Raw, "status")
		desired := toInt(status["desiredNumberScheduled"])
		ready := toInt(status["numberReady"])
		unavail := toInt(status["numberUnavailable"])
		missing := max(desired-ready, unavail)
		if missing <= 0 || podOutages >= missing {
			continue
		}
		sev := engine.SeverityWarning
		if ready == 0 || unavail > 0 {
			sev = engine.SeverityCritical
		}
		dsObs := firstK8sTime(latestConditionTime(status), docCreatedAt(ds))
		out = append(out, newFindingWithMeta("anetd_datapath_health", engine.FindingCategoryRuntime, sev, ds.Ref, dsObs,
			"Dataplane V2 anetd DaemonSet Degraded",
			fmt.Sprintf("DaemonSet %s has %d/%d ready pods (%d unavailable)", ds.Ref.FQN(), ready, desired, unavail),
			fmt.Sprintf("ready=%d/%d unavailable=%d", ready, desired, unavail),
			"Inspect kube-system anetd DaemonSet events and affected nodes."))
	}
	return out, nil
}

// 15. fqdn_network_policy_audit
type fqdnNetworkPolicyAuditAnalyzer struct{}

func (fqdnNetworkPolicyAuditAnalyzer) Name() string { return "fqdn_network_policy_audit" }
func (fqdnNetworkPolicyAuditAnalyzer) RequiredGVRs() []engine.GVR {
	return []engine.GVR{engine.GVRFQDNNetworkPolicies, engine.GVRPods}
}
func (fqdnNetworkPolicyAuditAnalyzer) RequiredGVRGroups() [][]engine.GVR {
	return [][]engine.GVR{
		{engine.GVRFQDNNetworkPolicies, engine.GVRFQDNNetworkPoliciesV1Alpha1},
		{engine.GVRPods},
	}
}

func (fqdnNetworkPolicyAuditAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, error) {
	fqdnGVR, found, err := r.PreferredGVR(ctx, engine.GVRFQDNNetworkPolicies, engine.GVRFQDNNetworkPoliciesV1Alpha1)
	if err != nil || !found {
		return nil, fmt.Errorf("%w: fqdnnetworkpolicies CRD absent", ErrAnalyzerSkippedAPI)
	}
	policies, err := r.List(ctx, fqdnGVR, engine.ListOptions{Namespace: ns})
	if err != nil {
		return nil, classifyListError(err)
	}
	caps, _ := r.Capabilities(ctx)
	if len(policies) == 0 {
		if caps == nil || (!caps.DataplaneV2 && !caps.FQDNNetworkPolicy) {
			return nil, fmt.Errorf("%w: Dataplane V2 FQDNNetworkPolicy not active", ErrAnalyzerSkippedAPI)
		}
		return nil, nil
	}

	pods, err := r.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ns})
	if err != nil {
		return nil, classifyListError(err)
	}
	netPols, _ := r.List(ctx, engine.GVRNetworkPolicies, engine.ListOptions{Namespace: ns})

	var out []engine.Finding
	for _, fnp := range policies {
		spec := asMap(fnp.Raw, "spec")
		fnpObs := firstK8sTime(latestConditionTime(asMap(fnp.Raw, "status")), docCreatedAt(fnp))
		var matched []engine.ResourceDoc
		for _, p := range pods {
			if p.Ref.Namespace == fnp.Ref.Namespace && matchesPodSelector(p.Labels, spec["podSelector"]) {
				matched = append(matched, p)
			}
		}
		if len(matched) == 0 {
			out = append(out, newFindingWithMeta("fqdn_network_policy_audit", engine.FindingCategoryRuntime, engine.SeverityWarning, fnp.Ref, fnpObs,
				"FQDNNetworkPolicy Zero Matching Pods",
				fmt.Sprintf("FQDNNetworkPolicy %s matches 0 Pods in namespace %s", fnp.Ref.FQN(), fnp.Ref.Namespace),
				"matchedPods=0",
				"Verify spec.podSelector labels against target Pod labels."))
		}

		egressSlice, hasEgress := spec["egress"].([]any)
		if hasEgress && len(egressSlice) == 0 {
			if !allPodsCoveredByCompanionDNS(matched, fnp.Ref.Namespace, spec["podSelector"], netPols) {
				out = append(out, newFindingWithMeta("fqdn_network_policy_audit", engine.FindingCategoryRuntime, engine.SeverityWarning, fnp.Ref, fnpObs,
					"FQDNNetworkPolicy Empty Egress Rules",
					fmt.Sprintf("FQDNNetworkPolicy %s defines spec.egress=[] with no allow rules (blocks CoreDNS port 53 and all FQDN egress)", fnp.Ref.FQN()),
					"egress=[]",
					"Add explicit FQDN egress rules including UDP/TCP port 53 for CoreDNS or configure a companion NetworkPolicy."))
			}
			continue
		}
		if len(egressSlice) > 0 && !fqdnSpecAllowsCoreDNS(spec) {
			if !allPodsCoveredByCompanionDNS(matched, fnp.Ref.Namespace, spec["podSelector"], netPols) {
				out = append(out, newFindingWithMeta("fqdn_network_policy_audit", engine.FindingCategoryRuntime, engine.SeverityWarning, fnp.Ref, fnpObs,
					"FQDNNetworkPolicy Missing CoreDNS Egress",
					fmt.Sprintf("FQDNNetworkPolicy %s restricts egress without permitting UDP/TCP port 53 (CoreDNS) directly or via companion NetworkPolicy", fnp.Ref.FQN()),
					"corednsPort53=missing",
					"Allow UDP/TCP port 53 egress to kube-dns/CoreDNS so FQDN resolution succeeds."))
			}
		}
	}
	return out, nil
}

// 16. dpv2_observability_readiness
type dpv2ObservabilityReadinessAnalyzer struct{}

func (dpv2ObservabilityReadinessAnalyzer) Name() string { return "dpv2_observability_readiness" }
func (dpv2ObservabilityReadinessAnalyzer) RequiredGVRs() []engine.GVR {
	return []engine.GVR{engine.GVRNetworkLoggings}
}
func (a dpv2ObservabilityReadinessAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, error) {
	findings, _, err := a.AnalyzeWithReason(ctx, r, ns)
	return findings, err
}

func (dpv2ObservabilityReadinessAnalyzer) AnalyzeWithReason(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, string, error) {
	caps, _ := r.Capabilities(ctx)
	netLogs, err := r.List(ctx, engine.GVRNetworkLoggings, engine.ListOptions{})
	if err != nil {
		return nil, "", classifyListError(err)
	}
	if len(netLogs) == 0 && (caps == nil || (!caps.DataplaneV2 && !caps.NetworkLogging)) {
		return nil, "", fmt.Errorf("%w: Dataplane V2 observability CRDs absent", ErrAnalyzerSkippedAPI)
	}

	var out []engine.Finding
	for _, nl := range netLogs {
		if condIssue := networkLoggingConditionIssue(nl.Raw); condIssue != "" {
			out = append(out, newFindingWithMeta("dpv2_observability_readiness", engine.FindingCategoryPosture, engine.SeverityWarning, nl.Ref, nil,
				"NetworkLogging Condition Degraded",
				fmt.Sprintf("NetworkLogging %s reports unhealthy condition %s", nl.Ref.Name, condIssue),
				"condition="+condIssue,
				"Inspect NetworkLogging status conditions and kube-system network-policy-logging controller."))
		}
		denyLog, denyOK := networkLoggingClusterBool(nl.Raw, "deny", "log")
		allowLog, allowOK := networkLoggingClusterBool(nl.Raw, "allow", "log")
		if (denyOK && !denyLog) || (allowOK && !allowLog && !denyOK) {
			out = append(out, newFindingWithMeta("dpv2_observability_readiness", engine.FindingCategoryPosture, engine.SeverityWarning, nl.Ref, nil,
				"NetworkLogging Deny Logging Disabled",
				fmt.Sprintf("NetworkLogging %s has deny.log=%v allow.log=%v, reducing policy drop visibility", nl.Ref.Name, denyLog, allowLog),
				fmt.Sprintf("deny.log=%v allow.log=%v", denyLog, allowLog),
				"Enable spec.cluster.deny.log=true on NetworkLogging for dropped traffic auditability."))
		}
	}

	hubbleReady := caps != nil && caps.HubbleRelay
	if !hubbleReady {
		if hp, ok := engine.AsHubbleProbeProvider(r); ok {
			if detected, hErr := hp.DetectHubbleRelay(ctx); hErr == nil && detected {
				hubbleReady = true
			}
		}
	}

	metricsActive := false
	if tp, ok := engine.AsNetworkTelemetryProvider(r); ok {
		if sig, sErr := tp.NetworkSignals(ctx, engine.NetworkSignalsQuery{Namespace: ns}); sErr == nil && sig != nil && sig.Available {
			metricsActive = true
		}
	}

	if !hubbleReady && !metricsActive {
		out = append(out, newFindingWithMeta("dpv2_observability_readiness", engine.FindingCategoryPosture, engine.SeverityInfo,
			engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha1", Resource: "networkloggings", Name: "dpv2-observability"},
			nil,
			"DPv2 Telemetry Partially Disabled",
			"Dataplane V2 metrics and Hubble Relay are both unavailable or disabled",
			"metricsActive=false hubbleRelay=false",
			"Enable --enable-dataplane-v2-metrics / --enable-dataplane-v2-flow-observability or configure MCPPresetPrometheus."))
	}

	nlState := "healthy"
	if len(netLogs) == 0 {
		nlState = "none"
	} else if len(out) > 0 {
		nlState = "degraded"
	}
	reason := fmt.Sprintf("NetworkLogging=%d (%s); metricsActive=%v; hubbleRelay=%v", len(netLogs), nlState, metricsActive, hubbleReady)
	return out, reason, nil
}

// 17. dpv2_drop_anomaly
type dpv2DropAnomalyAnalyzer struct{}

func (dpv2DropAnomalyAnalyzer) Name() string { return "dpv2_drop_anomaly" }
func (dpv2DropAnomalyAnalyzer) RequiredGVRs() []engine.GVR {
	return nil
}

func (dpv2DropAnomalyAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, error) {
	tp, ok := engine.AsNetworkTelemetryProvider(r)
	if !ok {
		return nil, fmt.Errorf("%w: NetworkTelemetryProvider not implemented", ErrAnalyzerSkippedAPI)
	}
	caps, err := r.Capabilities(ctx)
	if err == nil && caps != nil && !caps.DataplaneV2 {
		return nil, fmt.Errorf("%w: Dataplane V2 not active", ErrAnalyzerSkippedAPI)
	}

	sig, err := tp.NetworkSignals(ctx, engine.NetworkSignalsQuery{Namespace: ns})
	if err != nil {
		return nil, classifyListError(err)
	}
	if sig == nil || !sig.Available {
		reason := "DPv2 network telemetry unavailable"
		if sig != nil && strings.TrimSpace(sig.DegradedReason) != "" {
			reason = strings.TrimSpace(sig.DegradedReason)
		}
		if isRBACDegradedReason(reason) {
			return nil, fmt.Errorf("%w: %s", ErrAnalyzerSkippedRBAC, reason)
		}
		return nil, fmt.Errorf("%w: %s", ErrAnalyzerSkippedAPI, reason)
	}

	targetRef := engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "cluster-dataplane"}
	if strings.TrimSpace(ns) != "" {
		targetRef = engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: strings.TrimSpace(ns)}
	}

	var out []engine.Finding
	var ctMapFull bool
	var policyDenied *engine.DropReasonCount
	for i := range sig.TopDropReasons {
		d := &sig.TopDropReasons[i]
		upper := strings.ToUpper(strings.TrimSpace(d.Reason))
		if strings.Contains(upper, "CT_MAP_FULL") && (d.RatePerS > 0 || d.Total > 0) {
			ctMapFull = true
		}
		if strings.Contains(upper, "POLICY_DENIED") && (d.RatePerS > 0 || d.Total > 0) && policyDenied == nil {
			policyDenied = d
		}
	}

	if ctMapFull || sig.ConntrackUsagePct >= 90 || sig.BPFMapPressurePct >= 90 {
		out = append(out, newFindingWithMeta("dpv2_drop_anomaly", engine.FindingCategoryRuntime, engine.SeverityCritical, targetRef, nil,
			"Dataplane V2 Conntrack/BPF Map Exhaustion",
			fmt.Sprintf("eBPF map saturation detected (ctMapFull=%v conntrack=%.1f%% bpfPressure=%.1f%%)", ctMapFull, sig.ConntrackUsagePct, sig.BPFMapPressurePct),
			fmt.Sprintf("conntrack=%.1f%% bpfPressure=%.1f%%", sig.ConntrackUsagePct, sig.BPFMapPressurePct),
			"Reduce connection churn, scale nodes, or tune Cilium/DPv2 conntrack GC and map limits."))
	} else if sig.ConntrackUsagePct >= 75 || sig.BPFMapPressurePct >= 75 {
		out = append(out, newFindingWithMeta("dpv2_drop_anomaly", engine.FindingCategoryRuntime, engine.SeverityWarning, targetRef, nil,
			"Dataplane V2 Conntrack/BPF Map Pressure",
			fmt.Sprintf("Elevated eBPF map utilization (conntrack=%.1f%% bpfPressure=%.1f%%)", sig.ConntrackUsagePct, sig.BPFMapPressurePct),
			fmt.Sprintf("conntrack=%.1f%% bpfPressure=%.1f%%", sig.ConntrackUsagePct, sig.BPFMapPressurePct),
			"Monitor connection tracking table growth and pod connection pooling."))
	}

	if policyDenied != nil {
		out = append(out, newFindingWithMeta("dpv2_drop_anomaly", engine.FindingCategoryRuntime, engine.SeverityCritical, targetRef, nil,
			"Dataplane V2 Policy Denied Drops",
			fmt.Sprintf("Active kernel POLICY_DENIED drops (rate=%.2f/s total=%d dir=%s)", policyDenied.RatePerS, policyDenied.Total, policyDenied.Direction),
			fmt.Sprintf("reason=%s rate=%.2f/s total=%d", policyDenied.Reason, policyDenied.RatePerS, policyDenied.Total),
			"Inspect Hubble :flows --verdict DROPPED and NetworkPolicy/FQDNNetworkPolicy selectors."))
	} else if sig.DropRatePerS > 0 {
		sev := engine.SeverityWarning
		if sig.DropRatePerS >= 10 {
			sev = engine.SeverityCritical
		}
		out = append(out, newFindingWithMeta("dpv2_drop_anomaly", engine.FindingCategoryRuntime, sev, targetRef, nil,
			"Dataplane V2 Packet Drops Detected",
			fmt.Sprintf("Active kernel packet drops at %.2f/s", sig.DropRatePerS),
			fmt.Sprintf("dropRate=%.2f/s", sig.DropRatePerS),
			"Inspect Hubble :flows --verdict DROPPED and anetd drop reason counters."))
	}

	if sig.TCPRSTRatePerS >= 5 {
		out = append(out, newFindingWithMeta("dpv2_drop_anomaly", engine.FindingCategoryRuntime, engine.SeverityWarning, targetRef, nil,
			"Dataplane V2 Elevated TCP RST Rate",
			fmt.Sprintf("Kernel eBPF TCP RST rate elevated at %.2f/s", sig.TCPRSTRatePerS),
			fmt.Sprintf("tcpRstRate=%.2f/s", sig.TCPRSTRatePerS),
			"Check backend pod readiness, EndpointSlice churn, and conntrack resets."))
	}
	if sig.DNSAvailable && sig.DNSErrorRatePerS > 0 {
		out = append(out, newFindingWithMeta("dpv2_drop_anomaly", engine.FindingCategoryRuntime, engine.SeverityWarning, targetRef, nil,
			"Dataplane V2 DNS Error Spike",
			fmt.Sprintf("Observed active DNS errors/drops at %.2f/s", sig.DNSErrorRatePerS),
			fmt.Sprintf("dnsErrorRate=%.2f/s", sig.DNSErrorRatePerS),
			"Inspect CoreDNS health and FQDNNetworkPolicy port 53 egress rules."))
	}
	if sig.HTTPL7Available && sig.HTTP5xxRatePerS > 0 {
		out = append(out, newFindingWithMeta("dpv2_drop_anomaly", engine.FindingCategoryRuntime, engine.SeverityWarning, targetRef, nil,
			"Dataplane V2 HTTP 5xx Spike",
			fmt.Sprintf("Observed Hubble L7 HTTP 5xx rate at %.2f/s", sig.HTTP5xxRatePerS),
			fmt.Sprintf("http5xxRate=%.2f/s", sig.HTTP5xxRatePerS),
			"Inspect upstream workload readiness and L7 policy verdicts."))
	}
	return out, nil
}

func hasAnyDPv2CRD(ctx context.Context, r engine.ClusterReader) bool {
	if _, ok, err := r.PreferredGVR(ctx, engine.GVRFQDNNetworkPolicies, engine.GVRFQDNNetworkPoliciesV1Alpha1); err == nil && ok {
		return true
	}
	if _, ok, err := r.PreferredGVR(ctx, engine.GVRNetworkLoggings); err == nil && ok {
		return true
	}
	if _, ok, err := r.PreferredGVR(ctx, engine.GVRServiceNetworkEndpointGroups, engine.GVRServiceNetworkEndpointGroupsV1Beta1); err == nil && ok {
		return true
	}
	return false
}

func classifyListError(err error) error {
	switch {
	case errors.Is(err, engine.ErrForbidden):
		return fmt.Errorf("%w: %w", ErrAnalyzerSkippedRBAC, err)
	case errors.Is(err, engine.ErrNotFound):
		return fmt.Errorf("%w: %w", ErrAnalyzerSkippedAPI, err)
	default:
		return err
	}
}

func isRBACDegradedReason(reason string) bool {
	low := strings.ToLower(reason)
	return strings.Contains(low, "denied") ||
		strings.Contains(low, "forbidden") ||
		strings.Contains(low, "rbac") ||
		strings.Contains(low, "403")
}

func listAnetdPods(ctx context.Context, r engine.ClusterReader) ([]engine.ResourceDoc, error) {
	raw, err := r.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: "kube-system", LabelSelector: "k8s-app=anetd"})
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		raw, err = r.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: "kube-system", LabelSelector: "app.kubernetes.io/name=anetd"})
		if err != nil {
			return nil, err
		}
	}
	seen := make(map[string]bool)
	var out []engine.ResourceDoc
	for _, p := range raw {
		if !isAnetdResource(p) {
			continue
		}
		key := p.Ref.Namespace + "/" + p.Ref.Name
		if !seen[key] {
			seen[key] = true
			out = append(out, p)
		}
	}
	return out, nil
}

func isAnetdResource(doc engine.ResourceDoc) bool {
	if doc.Ref.Namespace != "kube-system" {
		return false
	}
	if doc.Labels["k8s-app"] == "anetd" || doc.Labels["app.kubernetes.io/name"] == "anetd" {
		return true
	}
	return doc.Ref.Name == "anetd" || strings.HasPrefix(doc.Ref.Name, "anetd-")
}

func inspectAnetdPod(p engine.ResourceDoc) (unhealthy bool, reason string, maxRestarts int) {
	status := asMap(p.Raw, "status")
	phase := fmt.Sprint(status["phase"])
	if phase == "Failed" || phase == "Unknown" || phase == "Pending" {
		unhealthy = true
		reason = phase
	}
	for _, item := range asSlice(status, "conditions") {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if fmt.Sprint(cm["type"]) == "Ready" && fmt.Sprint(cm["status"]) == "False" {
			unhealthy = true
			if reason == "" {
				r := fmt.Sprint(cm["reason"])
				if r == "" || r == "<nil>" {
					r = "NotReady"
				}
				reason = r
			}
		}
	}
	for _, field := range []string{"containerStatuses", "initContainerStatuses"} {
		for _, item := range asSlice(status, field) {
			cs, ok := item.(map[string]any)
			if !ok {
				continue
			}
			restarts := toInt(cs["restartCount"])
			if restarts > maxRestarts {
				maxRestarts = restarts
			}
			if wait := asMap(asMap(cs, "state"), "waiting"); wait != nil {
				wr := fmt.Sprint(wait["reason"])
				if wr != "" && wr != "<nil>" {
					unhealthy = true
					reason = wr
				}
			}
			if ready, ok := cs["ready"].(bool); ok && !ready {
				unhealthy = true
				if reason == "" {
					reason = "ContainerNotReady"
				}
			}
		}
	}
	return unhealthy, reason, maxRestarts
}

func anetdPodObservedAt(p engine.ResourceDoc) *time.Time {
	status := asMap(p.Raw, "status")
	var best *time.Time
	for _, field := range []string{"containerStatuses", "initContainerStatuses"} {
		for _, item := range asSlice(status, field) {
			cs, ok := item.(map[string]any)
			if !ok {
				continue
			}
			best = latestK8sTime(best,
				parseK8sTime(asMap(asMap(cs, "state"), "terminated")["finishedAt"]),
				parseK8sTime(asMap(asMap(cs, "lastState"), "terminated")["finishedAt"]),
				parseK8sTime(asMap(asMap(cs, "state"), "running")["startedAt"]),
			)
		}
	}
	return firstK8sTime(best, latestConditionTime(status), parseK8sTime(status["startTime"]), docCreatedAt(p))
}

func networkLoggingClusterBool(raw map[string]any, section, field string) (bool, bool) {
	sec := asMap(asMap(asMap(raw, "spec"), "cluster"), section)
	if sec == nil {
		return false, false
	}
	b, ok := sec[field].(bool)
	return b, ok
}

func networkLoggingConditionIssue(raw map[string]any) string {
	conds := asSlice(asMap(raw, "status"), "conditions")
	for _, item := range conds {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		ctype := fmt.Sprint(cm["type"])
		cstatus := fmt.Sprint(cm["status"])
		if ctype == "Ready" && (cstatus == "False" || cstatus == "Unknown") {
			return "Ready=" + cstatus
		}
		if ctype == "Error" && (cstatus == "True" || cstatus == "Unknown") {
			return "Error=" + cstatus
		}
	}
	return ""
}

func matchesPodSelector(labels map[string]string, rawSel any) bool {
	selMap, ok := rawSel.(map[string]any)
	if !ok || len(selMap) == 0 {
		return true
	}
	ml := asMap(selMap, "matchLabels")
	exprs := asSlice(selMap, "matchExpressions")
	if len(ml) == 0 && len(exprs) == 0 {
		return true
	}
	for k, v := range ml {
		if labels[k] != fmt.Sprint(v) {
			return false
		}
	}
	for _, item := range exprs {
		em, ok := item.(map[string]any)
		if !ok {
			continue
		}
		key := fmt.Sprint(em["key"])
		op := fmt.Sprint(em["operator"])
		val, hasKey := labels[key]
		var values []string
		for _, rawV := range asSlice(em, "values") {
			values = append(values, fmt.Sprint(rawV))
		}
		switch op {
		case "In":
			if !hasKey || !strInSlice(values, val) {
				return false
			}
		case "NotIn":
			if hasKey && strInSlice(values, val) {
				return false
			}
		case "Exists":
			if !hasKey {
				return false
			}
		case "DoesNotExist":
			if hasKey {
				return false
			}
		}
	}
	return true
}

func strInSlice(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func fqdnSpecAllowsCoreDNS(spec map[string]any) bool {
	for _, item := range asSlice(spec, "egress") {
		em, ok := item.(map[string]any)
		if !ok {
			continue
		}
		ports := asSlice(em, "ports")
		if portsAllow53(ports) {
			return true
		}
		if len(ports) == 0 && toTargetsIncludeDNS(asSlice(em, "to")) {
			return true
		}
	}
	return false
}

func toTargetsIncludeDNS(toList []any) bool {
	if len(toList) == 0 {
		return true
	}
	for _, item := range toList {
		tm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		for _, f := range asSlice(tm, "fqdns") {
			low := strings.ToLower(strings.TrimSpace(fmt.Sprint(f)))
			if low == "*" || strings.Contains(low, "kube-dns") || strings.Contains(low, "coredns") {
				return true
			}
		}
	}
	return false
}

func allPodsCoveredByCompanionDNS(matched []engine.ResourceDoc, ns string, rawSel any, netPols []engine.ResourceDoc) bool {
	if len(matched) == 0 {
		for _, np := range netPols {
			if np.Ref.Namespace != ns {
				continue
			}
			npSpec := asMap(np.Raw, "spec")
			if !netPolAllows53Egress(npSpec) {
				continue
			}
			// If a companion NetworkPolicy selects all pods or uses the same matchLabels, DNS is covered.
			npSel := asMap(npSpec, "podSelector")
			if len(asMap(npSel, "matchLabels")) == 0 && len(asSlice(npSel, "matchExpressions")) == 0 {
				return true
			}
			if selMap, ok := rawSel.(map[string]any); ok {
				if matchesPodSelector(mapAnyToStrings(asMap(selMap, "matchLabels")), npSel) {
					return true
				}
			}
		}
		return false
	}
	for _, p := range matched {
		covered := false
		for _, np := range netPols {
			if np.Ref.Namespace != p.Ref.Namespace {
				continue
			}
			npSpec := asMap(np.Raw, "spec")
			if matchesPodSelector(p.Labels, npSpec["podSelector"]) && netPolAllows53Egress(npSpec) {
				covered = true
				break
			}
		}
		if !covered {
			return false
		}
	}
	return true
}

func mapAnyToStrings(m map[string]any) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = fmt.Sprint(v)
	}
	return out
}

func netPolAllows53Egress(spec map[string]any) bool {
	for _, item := range asSlice(spec, "egress") {
		em, ok := item.(map[string]any)
		if !ok {
			continue
		}
		ports := asSlice(em, "ports")
		if len(ports) == 0 || portsAllow53(ports) {
			return true
		}
	}
	return false
}

func portsAllow53(ports []any) bool {
	for _, item := range ports {
		pm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		proto := strings.ToUpper(strings.TrimSpace(fmt.Sprint(pm["protocol"])))
		if proto != "" && proto != "<NIL>" && proto != "UDP" && proto != "TCP" {
			continue
		}
		switch p := pm["port"].(type) {
		case int:
			if p == 53 {
				return true
			}
		case int32:
			if p == 53 {
				return true
			}
		case int64:
			if p == 53 {
				return true
			}
		case float64:
			if int(p) == 53 {
				return true
			}
		case string:
			low := strings.ToLower(strings.TrimSpace(p))
			if low == "53" || low == "dns" || low == "domain" {
				return true
			}
		}
	}
	return false
}
