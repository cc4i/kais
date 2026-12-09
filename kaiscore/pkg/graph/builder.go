// Package graph builds a thread-safe top-down and bottom-up Kubernetes
// BlastRadiusGraph DAG preserving 0-endpoint Services, 0-pod workloads, and missing references.
package graph

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

const maxRuntimeFlowEdges = 40

// Graph holds a concurrency-safe dependency DAG for blast-radius queries.
type Graph struct {
	mu          sync.RWMutex
	nodes       map[string]engine.GraphNode
	forward     map[string][]engine.GraphEdge
	reverse     map[string][]engine.GraphEdge
	pdbBlockers map[string]engine.ResourceRef
}

// NodeID computes the canonical deterministic node identifier for a ResourceRef.
func NodeID(ref engine.ResourceRef) string {
	res := strings.ToLower(ref.Resource)
	if ref.Namespace == "" {
		return res + "/" + ref.Name
	}
	return res + "/" + ref.Namespace + "/" + ref.Name
}

// graphIndexedGroups maps every resource plural indexed by Builder.Build to its allowed API groups.
var graphIndexedGroups = func() map[string]map[string]bool {
	out := make(map[string]map[string]bool)
	add := func(gvrs ...engine.GVR) {
		for _, g := range gvrs {
			if out[g.Resource] == nil {
				out[g.Resource] = make(map[string]bool)
			}
			out[g.Resource][g.Group] = true
		}
	}
	add(
		engine.GVRIngresses, engine.GVRHTTPRoutes, engine.GVRServices, engine.GVREndpointSlices,
		engine.GVRNetworkPolicies, engine.GVRFQDNNetworkPolicies, engine.GVRFQDNNetworkPoliciesV1Alpha1,
		engine.GVRDeployments, engine.GVRStatefulSets, engine.GVRDaemonSets, engine.GVRReplicaSets,
		engine.GVRCronJobs, engine.GVRJobs, engine.GVRPods, engine.GVRNodes,
		engine.GVRPersistentVolumeClaims, engine.GVRSecrets, engine.GVRConfigMaps,
		engine.GVRHorizontalPodAutoscalers, engine.GVRPodDisruptionBudgets,
		engine.GVRJobSets, engine.GVRLeaderWorkerSets, engine.GVRLeaderWorkerSetsV1Alpha1,
		engine.GVRResourceClaims, engine.GVRResourceSlices, engine.GVRDeviceClasses,
		engine.GVRKueueWorkloads, engine.GVRLocalQueues, engine.GVRClusterQueues,
		engine.GVRProvisioningRequests, engine.GVRInferencePools, engine.GVRInferencePoolsV1Alpha2,
		engine.GVRInferenceModelsV1Alpha2,
	)
	return out
}()

// graphLeafResources have exclusively inbound edges, so blast radius defaults to bottom-up traversal.
var graphLeafResources = map[string]bool{
	"nodes": true, "secrets": true, "configmaps": true, "persistentvolumeclaims": true,
	"poddisruptionbudgets": true, "deviceclasses": true, "resourceslices": true,
	"clusterqueues": true, "localqueues": true,
}

// SupportsRef reports whether ref is a resource kind indexed by Builder.Build. A non-empty
// ref.Group must match an indexed group, so colliding third-party plurals are rejected.
func SupportsRef(ref engine.ResourceRef) bool {
	groups, ok := graphIndexedGroups[strings.ToLower(strings.TrimSpace(ref.Resource))]
	if !ok {
		return false
	}
	if ref.Group == "" {
		return true
	}
	return groups[ref.Group]
}

// DefaultBottomUp reports whether blast-radius traversal for ref should default to bottom-up.
func DefaultBottomUp(ref engine.ResourceRef) bool {
	return SupportsRef(ref) && graphLeafResources[strings.ToLower(strings.TrimSpace(ref.Resource))]
}

// Builder constructs a Graph from an engine.ClusterReader.
type Builder struct {
	reader engine.ClusterReader
}

// NewBuilder constructs a Builder backed by reader.
func NewBuilder(reader engine.ClusterReader) *Builder {
	return &Builder{reader: reader}
}

// Build queries cluster resources in ns (or all namespaces when ns == "") and constructs the DAG.
func (b *Builder) Build(ctx context.Context, ns string) (*Graph, error) {
	if b.reader == nil {
		return nil, fmt.Errorf("cluster reader is nil")
	}
	g := &Graph{
		nodes:       make(map[string]engine.GraphNode),
		forward:     make(map[string][]engine.GraphEdge),
		reverse:     make(map[string][]engine.GraphEdge),
		pdbBlockers: make(map[string]engine.ResourceRef),
	}

	opts := engine.ListOptions{Namespace: ns}
	caps, _ := b.reader.Capabilities(ctx)
	ingresses, _ := b.reader.List(ctx, engine.GVRIngresses, opts)
	httpRoutes, _ := b.reader.List(ctx, engine.GVRHTTPRoutes, opts)
	services, _ := b.reader.List(ctx, engine.GVRServices, opts)
	epSlices, _ := b.reader.List(ctx, engine.GVREndpointSlices, opts)
	netPols, _ := b.reader.List(ctx, engine.GVRNetworkPolicies, opts)
	var fqdnPols []engine.ResourceDoc
	if fqdnGVR, ok, err := b.reader.PreferredGVR(ctx, engine.GVRFQDNNetworkPolicies, engine.GVRFQDNNetworkPoliciesV1Alpha1); err == nil && ok {
		fqdnPols, _ = b.reader.List(ctx, fqdnGVR, opts)
	}
	deployments, _ := b.reader.List(ctx, engine.GVRDeployments, opts)
	statefulSets, _ := b.reader.List(ctx, engine.GVRStatefulSets, opts)
	daemonSets, _ := b.reader.List(ctx, engine.GVRDaemonSets, opts)
	replicaSets, _ := b.reader.List(ctx, engine.GVRReplicaSets, opts)
	cronJobs, _ := b.reader.List(ctx, engine.GVRCronJobs, opts)
	jobs, _ := b.reader.List(ctx, engine.GVRJobs, opts)
	pods, _ := b.reader.List(ctx, engine.GVRPods, opts)
	anetdPods := collectAnetdPods(ctx, b.reader, ns, pods)
	nodes, _ := b.reader.List(ctx, engine.GVRNodes, engine.ListOptions{})
	pvcs, _ := b.reader.List(ctx, engine.GVRPersistentVolumeClaims, opts)
	secrets, _ := b.reader.List(ctx, engine.GVRSecrets, opts)
	cms, _ := b.reader.List(ctx, engine.GVRConfigMaps, opts)
	hpas, _ := b.reader.List(ctx, engine.GVRHorizontalPodAutoscalers, opts)
	pdbs, _ := b.reader.List(ctx, engine.GVRPodDisruptionBudgets, opts)

	// Capability-gated AI accelerator CRDs (zero extra API calls on CPU-only clusters).
	listPreferred := func(listOpts engine.ListOptions, candidates ...engine.GVR) []engine.ResourceDoc {
		gvr, ok, err := b.reader.PreferredGVR(ctx, candidates...)
		if err != nil || !ok {
			return nil
		}
		docs, _ := b.reader.List(ctx, gvr, listOpts)
		return docs
	}
	var (
		jobSets       []engine.ResourceDoc
		lwsList       []engine.ResourceDoc
		rClaims       []engine.ResourceDoc
		rSlices       []engine.ResourceDoc
		dClasses      []engine.ResourceDoc
		kWorkloads    []engine.ResourceDoc
		localQueues   []engine.ResourceDoc
		clusterQueues []engine.ResourceDoc
		provReqs      []engine.ResourceDoc
		infPools      []engine.ResourceDoc
		infModels     []engine.ResourceDoc
	)
	if caps != nil {
		if caps.JobSet {
			jobSets = listPreferred(opts, engine.GVRJobSets)
		}
		if caps.LeaderWorkerSet {
			lwsList = listPreferred(opts, engine.GVRLeaderWorkerSets, engine.GVRLeaderWorkerSetsV1Alpha1)
		}
		if caps.DRA {
			rClaims = listPreferred(opts, engine.GVRResourceClaims, engine.GVRResourceClaimsV1Beta2, engine.GVRResourceClaimsV1Beta1)
			rSlices = listPreferred(engine.ListOptions{}, engine.GVRResourceSlices, engine.GVRResourceSlicesV1Beta2, engine.GVRResourceSlicesV1Beta1)
			dClasses = listPreferred(engine.ListOptions{}, engine.GVRDeviceClasses, engine.GVRDeviceClassesV1Beta2, engine.GVRDeviceClassesV1Beta1)
		}
		if caps.Kueue {
			kWorkloads = listPreferred(opts, engine.GVRKueueWorkloadsV1Beta2, engine.GVRKueueWorkloads)
			localQueues = listPreferred(opts, engine.GVRLocalQueuesV1Beta2, engine.GVRLocalQueues)
			clusterQueues = listPreferred(engine.ListOptions{}, engine.GVRClusterQueuesV1Beta2, engine.GVRClusterQueues)
		}
		if caps.ProvisioningRequest {
			provReqs = listPreferred(opts, engine.GVRProvisioningRequestsV1, engine.GVRProvisioningRequests, engine.GVRProvisioningRequestsV1Alpha1)
		}
		if caps.InferenceExtension {
			infPools = listPreferred(opts, engine.GVRInferencePools, engine.GVRInferencePoolsV1Alpha2)
			infModels = listPreferred(opts, engine.GVRInferenceModelsV1Alpha2)
		}
	}

	// Register existing nodes first so missing references are detected accurately.
	existing := make(map[string]bool)
	register := func(docs []engine.ResourceDoc) {
		for _, d := range docs {
			id := NodeID(d.Ref)
			existing[id] = true
			g.upsertNode(engine.GraphNode{ID: id, Ref: d.Ref})
		}
	}
	register(ingresses)
	register(httpRoutes)
	register(services)
	register(epSlices)
	register(netPols)
	register(fqdnPols)
	register(deployments)
	register(statefulSets)
	register(daemonSets)
	register(replicaSets)
	register(cronJobs)
	register(jobs)
	register(pods)
	register(anetdPods)
	register(nodes)
	register(pvcs)
	register(secrets)
	register(cms)
	register(hpas)
	register(pdbs)
	register(jobSets)
	register(lwsList)
	register(rClaims)
	register(rSlices)
	register(dClasses)
	register(kWorkloads)
	register(localQueues)
	register(clusterQueues)
	register(provReqs)
	register(infPools)
	register(infModels)

	// Track ready endpoint counts per Service.
	svcReadyCount := make(map[string]int)
	for _, ep := range epSlices {
		svcName := ep.Labels["kubernetes.io/service-name"]
		if svcName == "" {
			continue
		}
		svcRef := engine.ResourceRef{Version: "v1", Resource: "services", Namespace: ep.Ref.Namespace, Name: svcName}
		svcID := NodeID(svcRef)
		epID := NodeID(ep.Ref)
		g.addEdge(svcID, epID, "endpoints", false)

		if eps, ok := ep.Raw["endpoints"].([]any); ok {
			for _, item := range eps {
				em, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if cond, ok := em["conditions"].(map[string]any); ok {
					if ready, ok := cond["ready"].(bool); ok && ready {
						svcReadyCount[svcID]++
					}
				}
				if tref, ok := em["targetRef"].(map[string]any); ok && fmt.Sprint(tref["kind"]) == "Pod" {
					podRef := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: ep.Ref.Namespace, Name: fmt.Sprint(tref["name"])}
					g.addEdge(epID, NodeID(podRef), "targets", false)
				}
			}
		}
	}

	// Mark Services with 0 ready endpoints explicitly (preserving them in DAG).
	for _, svc := range services {
		svcID := NodeID(svc.Ref)
		if svcReadyCount[svcID] == 0 {
			n := g.nodes[svcID]
			n.ZeroEndpoints = true
			n.Status = "zero-endpoints"
			g.nodes[svcID] = n
		}
		// Connect Service -> matching Workloads & Pods even when 0 endpoints are ready.
		spec, _ := svc.Raw["spec"].(map[string]any)
		sel := mapToStrings(spec["selector"])
		if len(sel) == 0 {
			continue
		}
		for _, dep := range deployments {
			if dep.Ref.Namespace != svc.Ref.Namespace {
				continue
			}
			dSpec, _ := dep.Raw["spec"].(map[string]any)
			if matchSelector(extractML(dSpec["selector"]), sel) {
				g.addEdge(svcID, NodeID(dep.Ref), "selects", svcReadyCount[svcID] == 0)
			}
		}
		for _, p := range pods {
			if p.Ref.Namespace == svc.Ref.Namespace && matchSelector(p.Labels, sel) {
				g.addEdge(svcID, NodeID(p.Ref), "selects-pod", svcReadyCount[svcID] == 0)
			}
		}
	}

	// Ingress -> Service edges (flagging dangling missing backend Services).
	for _, ing := range ingresses {
		ingID := NodeID(ing.Ref)
		spec, _ := ing.Raw["spec"].(map[string]any)
		rules, _ := spec["rules"].([]any)
		for _, r := range rules {
			rm, ok := r.(map[string]any)
			if !ok {
				continue
			}
			httpObj, _ := rm["http"].(map[string]any)
			paths, _ := httpObj["paths"].([]any)
			for _, p := range paths {
				pm, ok := p.(map[string]any)
				if !ok {
					continue
				}
				backend, _ := pm["backend"].(map[string]any)
				svcObj, _ := backend["service"].(map[string]any)
				svcName := fmt.Sprint(svcObj["name"])
				if svcName == "" || svcName == "<nil>" {
					continue
				}
				svcRef := engine.ResourceRef{Version: "v1", Resource: "services", Namespace: ing.Ref.Namespace, Name: svcName}
				g.linkDependency(ingID, svcRef, "routes-to", existing)
			}
		}
	}

	// Gateway API HTTPRoute -> Service / InferencePool backendRefs edges.
	for _, hr := range httpRoutes {
		hrID := NodeID(hr.Ref)
		spec, _ := hr.Raw["spec"].(map[string]any)
		rules, _ := spec["rules"].([]any)
		for _, r := range rules {
			rm, ok := r.(map[string]any)
			if !ok {
				continue
			}
			bRefs, _ := rm["backendRefs"].([]any)
			for _, br := range bRefs {
				bm, ok := br.(map[string]any)
				if !ok {
					continue
				}
				targetName := fmt.Sprint(bm["name"])
				if targetName == "" || targetName == "<nil>" {
					continue
				}
				targetNS := hr.Ref.Namespace
				if bNS, ok := bm["namespace"].(string); ok && strings.TrimSpace(bNS) != "" {
					targetNS = strings.TrimSpace(bNS)
				}
				kind := strings.TrimSpace(fmt.Sprint(bm["kind"]))
				if strings.EqualFold(kind, "InferencePool") {
					grp := strings.TrimSpace(fmt.Sprint(bm["group"]))
					ver := "v1"
					if grp == "" || grp == "<nil>" {
						grp = "inference.networking.k8s.io"
					}
					if grp == "inference.networking.x-k8s.io" {
						ver = "v1alpha2"
					}
					poolRef := engine.ResourceRef{Group: grp, Version: ver, Resource: "inferencepools", Namespace: targetNS, Name: targetName}
					g.linkDependency(hrID, poolRef, "routes-to", existing)
					continue
				}
				svcRef := engine.ResourceRef{Version: "v1", Resource: "services", Namespace: targetNS, Name: targetName}
				g.linkDependency(hrID, svcRef, "routes-to", existing)
			}
		}
	}

	// NetworkPolicy -> Pod reachability edges (explicitly flagging default-deny Ingress/Egress traps).
	for _, np := range netPols {
		npID := NodeID(np.Ref)
		spec, _ := np.Raw["spec"].(map[string]any)
		sel := extractML(spec["podSelector"])
		hasIngressType := false
		hasEgressType := false
		if pts, ok := spec["policyTypes"].([]any); ok {
			for _, pt := range pts {
				switch fmt.Sprint(pt) {
				case "Ingress":
					hasIngressType = true
				case "Egress":
					hasEgressType = true
				}
			}
		}
		inRules, _ := spec["ingress"].([]any)
		egRules, _ := spec["egress"].([]any)

		rel := "allows-traffic"
		broken := false
		switch {
		case hasEgressType && len(egRules) == 0:
			rel = "default-deny-egress"
			broken = true
		case hasIngressType && len(inRules) == 0:
			rel = "default-deny-ingress"
			broken = true
		}

		for _, p := range pods {
			if p.Ref.Namespace != np.Ref.Namespace {
				continue
			}
			if len(sel) == 0 || matchSelector(p.Labels, sel) {
				g.addEdge(npID, NodeID(p.Ref), rel, broken)
			}
		}
	}

	// FQDNNetworkPolicy -> Pod reachability edges (flagging empty egress or missing CoreDNS port 53).
	for _, fnp := range fqdnPols {
		fnpID := NodeID(fnp.Ref)
		spec, _ := fnp.Raw["spec"].(map[string]any)
		egRules, hasEgress := spec["egress"].([]any)
		emptyEgress := hasEgress && len(egRules) == 0
		directDNS := fqdnPolicyAllowsCoreDNS(spec)

		matchedCount := 0
		for _, p := range pods {
			if p.Ref.Namespace != fnp.Ref.Namespace {
				continue
			}
			if !matchesPodSelectorRaw(p.Labels, spec["podSelector"]) {
				continue
			}
			matchedCount++
			rel := "allows-fqdn-egress"
			broken := false
			if emptyEgress || (len(egRules) > 0 && !directDNS && !companionNetPolAllowsDNS(p, netPols)) {
				rel = "missing-coredns-egress"
				broken = true
			}
			g.addEdge(fnpID, NodeID(p.Ref), rel, broken)
		}
		if matchedCount == 0 {
			n := g.nodes[fnpID]
			n.Status = "zero-pods"
			g.nodes[fnpID] = n
		}
	}

	// Dataplane V2 kube-system anetd -> Node edges (datapath-on, Broken on outage).
	for _, ap := range anetdPods {
		apID := NodeID(ap.Ref)
		outage, reason := anetdPodOutage(ap)
		if outage && reason != "" {
			n := g.nodes[apID]
			n.Status = reason
			g.nodes[apID] = n
		}
		spec, _ := ap.Raw["spec"].(map[string]any)
		if nodeName, ok := spec["nodeName"].(string); ok && nodeName != "" {
			nRef := engine.ResourceRef{Version: "v1", Resource: "nodes", Name: nodeName}
			nID := NodeID(nRef)
			if !existing[nID] {
				g.upsertNode(engine.GraphNode{ID: nID, Ref: nRef})
			}
			g.addEdge(apID, nID, "datapath-on", outage)
		}
	}

	// Workload -> ReplicaSet / Pod edges via OwnerRefs & selectors.
	workloadsByKey := make(map[string]engine.ResourceDoc)
	for _, w := range append(append(append([]engine.ResourceDoc{}, deployments...), statefulSets...), daemonSets...) {
		workloadsByKey[w.Kind+"/"+w.Ref.Namespace+"/"+w.Ref.Name] = w
	}
	rsToOwner := make(map[string]string)
	for _, rs := range replicaSets {
		rsID := NodeID(rs.Ref)
		for _, o := range rs.OwnerRefs {
			if owner, ok := workloadsByKey[o.Kind+"/"+rs.Ref.Namespace+"/"+o.Name]; ok {
				ownerID := NodeID(owner.Ref)
				g.addEdge(ownerID, rsID, "owns", false)
				rsToOwner[rs.Ref.Namespace+"/"+rs.Ref.Name] = ownerID
			}
		}
	}

	cronJobsByKey := make(map[string]engine.ResourceDoc, len(cronJobs))
	for _, cj := range cronJobs {
		cronJobsByKey[cj.Ref.Namespace+"/"+cj.Ref.Name] = cj
	}
	jobsByKey := make(map[string]engine.ResourceDoc, len(jobs))
	jobToCronJob := make(map[string]string, len(jobs))
	for _, job := range jobs {
		jobsByKey[job.Ref.Namespace+"/"+job.Ref.Name] = job
		jobID := NodeID(job.Ref)
		for _, o := range job.OwnerRefs {
			if o.Kind == "CronJob" {
				if cj, ok := cronJobsByKey[job.Ref.Namespace+"/"+o.Name]; ok {
					cjID := NodeID(cj.Ref)
					g.addEdge(cjID, jobID, "owns", false)
					jobToCronJob[job.Ref.Namespace+"/"+job.Ref.Name] = cjID
				}
			}
		}
	}

	for _, p := range pods {
		pID := NodeID(p.Ref)
		for _, o := range p.OwnerRefs {
			switch o.Kind {
			case "ReplicaSet":
				rsRef := engine.ResourceRef{Group: "apps", Version: "v1", Resource: "replicasets", Namespace: p.Ref.Namespace, Name: o.Name}
				g.addEdge(NodeID(rsRef), pID, "owns", false)
				if wID, ok := rsToOwner[p.Ref.Namespace+"/"+o.Name]; ok {
					g.addEdge(wID, pID, "manages", false)
				}
			case "Job":
				jobRef := engine.ResourceRef{Group: "batch", Version: "v1", Resource: "jobs", Namespace: p.Ref.Namespace, Name: o.Name}
				if job, ok := jobsByKey[p.Ref.Namespace+"/"+o.Name]; ok {
					jobRef = job.Ref
				}
				g.addEdge(NodeID(jobRef), pID, "owns", false)
				if cjID, ok := jobToCronJob[p.Ref.Namespace+"/"+o.Name]; ok {
					g.addEdge(cjID, pID, "manages", false)
				}
			case "Deployment", "StatefulSet", "DaemonSet":
				if owner, ok := workloadsByKey[o.Kind+"/"+p.Ref.Namespace+"/"+o.Name]; ok {
					g.addEdge(NodeID(owner.Ref), pID, "owns", false)
				}
			}
		}

		// Pod -> Node, PVC, Secret, ConfigMap (preserving missing dependencies).
		spec, _ := p.Raw["spec"].(map[string]any)
		if nodeName, ok := spec["nodeName"].(string); ok && nodeName != "" {
			nRef := engine.ResourceRef{Version: "v1", Resource: "nodes", Name: nodeName}
			nID := NodeID(nRef)
			if !existing[nID] {
				g.upsertNode(engine.GraphNode{ID: nID, Ref: nRef})
			}
			g.addEdge(pID, nID, "scheduled-on", false)
		}
		if vols, ok := spec["volumes"].([]any); ok {
			for _, v := range vols {
				vm, ok := v.(map[string]any)
				if !ok {
					continue
				}
				if sec, ok := vm["secret"].(map[string]any); ok {
					secName := fmt.Sprint(sec["secretName"])
					if secName != "" && secName != "<nil>" {
						ref := engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: p.Ref.Namespace, Name: secName}
						g.linkDependency(pID, ref, "mounts-secret", existing)
					}
				}
				if cm, ok := vm["configMap"].(map[string]any); ok {
					cmName := fmt.Sprint(cm["name"])
					if cmName != "" && cmName != "<nil>" {
						ref := engine.ResourceRef{Version: "v1", Resource: "configmaps", Namespace: p.Ref.Namespace, Name: cmName}
						g.linkDependency(pID, ref, "mounts-configmap", existing)
					}
				}
				if pvc, ok := vm["persistentVolumeClaim"].(map[string]any); ok {
					pvcName := fmt.Sprint(pvc["claimName"])
					if pvcName != "" && pvcName != "<nil>" {
						ref := engine.ResourceRef{Version: "v1", Resource: "persistentvolumeclaims", Namespace: p.Ref.Namespace, Name: pvcName}
						g.linkDependency(pID, ref, "mounts-pvc", existing)
					}
				}
			}
		}
		// Pod container envFrom / secretKeyRef dependencies.
		if containers, ok := spec["containers"].([]any); ok {
			for _, c := range containers {
				cm, ok := c.(map[string]any)
				if !ok {
					continue
				}
				if envs, ok := cm["env"].([]any); ok {
					for _, e := range envs {
						em, ok := e.(map[string]any)
						if !ok {
							continue
						}
						if vf, ok := em["valueFrom"].(map[string]any); ok {
							if skr, ok := vf["secretKeyRef"].(map[string]any); ok {
								secName := fmt.Sprint(skr["name"])
								if secName != "" && secName != "<nil>" {
									ref := engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: p.Ref.Namespace, Name: secName}
									g.linkDependency(pID, ref, "env-secret", existing)
								}
							}
						}
					}
				}
			}
		}
	}

	// HPA -> scaleTargetRef.
	for _, hpa := range hpas {
		spec, _ := hpa.Raw["spec"].(map[string]any)
		tref, _ := spec["scaleTargetRef"].(map[string]any)
		tName := fmt.Sprint(tref["name"])
		tKind := strings.ToLower(fmt.Sprint(tref["kind"])) + "s"
		if tName != "" && tName != "<nil>" {
			ref := engine.ResourceRef{Group: "apps", Version: "v1", Resource: tKind, Namespace: hpa.Ref.Namespace, Name: tName}
			g.addEdge(NodeID(hpa.Ref), NodeID(ref), "scales", false)
		}
	}

	// PDB -> matching Pods (tracking DisruptionsAllowed == 0 drain blockers).
	for _, pdb := range pdbs {
		spec, _ := pdb.Raw["spec"].(map[string]any)
		status, _ := pdb.Raw["status"].(map[string]any)
		sel := extractML(spec["selector"])
		allowed := toInt(status["disruptionsAllowed"])
		pdbID := NodeID(pdb.Ref)
		if allowed == 0 {
			g.pdbBlockers[pdbID] = pdb.Ref
		}
		for _, p := range pods {
			if p.Ref.Namespace == pdb.Ref.Namespace && matchSelector(p.Labels, sel) {
				g.addEdge(NodeID(p.Ref), pdbID, "protected-by-pdb", allowed == 0)
			}
		}
	}

	// Optional AI-accelerator edges (JobSet/LWS, GKE TPU slices/partitions, DRA, Kueue/DWS, InferencePool).
	g.addAcceleratorGraphEdges(accelGraphInputs{
		nodes:        nodes,
		pods:         pods,
		jobs:         jobs,
		statefulSets: statefulSets,
		jobSets:      jobSets,
		lwsList:      lwsList,
		rClaims:      rClaims,
		rSlices:      rSlices,
		kWorkloads:   kWorkloads,
		localQueues:  localQueues,
		provReqs:     provReqs,
		infPools:     infPools,
		infModels:    infModels,
		existing:     existing,
	})

	// Optional bounded runtime Hubble flow / FQDN overlay (<= 40 edges).
	if fp, ok := engine.AsNetworkFlowProvider(b.reader); ok {
		snap, fErr := fp.GetFlows(ctx, engine.FlowQuery{Namespace: ns, Limit: 200})
		if fErr == nil && snap != nil && snap.Available {
			g.overlayRuntimeFlows(snap.Flows, ns)
		}
	}

	return g, nil
}

// TopDown traverses downstream dependencies starting from root.
func (g *Graph) TopDown(root engine.ResourceRef) *engine.BlastRadiusView {
	return g.traverse(root, "top-down", g.forward)
}

// BottomUp traverses upstream consumers affected by root.
func (g *Graph) BottomUp(root engine.ResourceRef) *engine.BlastRadiusView {
	return g.traverse(root, "bottom-up", g.reverse)
}

func (g *Graph) traverse(root engine.ResourceRef, dir string, adj map[string][]engine.GraphEdge) *engine.BlastRadiusView {
	g.mu.RLock()
	defer g.mu.RUnlock()

	rootID := NodeID(root)
	visited := map[string]bool{rootID: true}
	queue := []string{rootID}
	edgeSeen := make(map[string]bool)

	view := &engine.BlastRadiusView{
		Root:      root,
		Direction: dir,
	}

	if n, ok := g.nodes[rootID]; ok {
		view.Nodes = append(view.Nodes, n)
	} else {
		view.Nodes = append(view.Nodes, engine.GraphNode{ID: rootID, Ref: root})
	}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, e := range adj[cur] {
			key := e.From + "|" + e.Relation + "|" + e.To
			if !edgeSeen[key] {
				edgeSeen[key] = true
				view.Edges = append(view.Edges, e)
			}
			next := e.To
			if dir == "bottom-up" {
				next = e.From
			}
			if !visited[next] {
				visited[next] = true
				queue = append(queue, next)
				if n, ok := g.nodes[next]; ok {
					view.Nodes = append(view.Nodes, n)
					view.Affected = append(view.Affected, n.Ref)
				}
				if blocker, ok := g.pdbBlockers[next]; ok {
					view.PDBBlockers = append(view.PDBBlockers, blocker)
				}
			}
		}
	}

	// Deterministic ordering for stable JSON and CLI outputs.
	sort.Slice(view.Nodes, func(i, j int) bool { return view.Nodes[i].ID < view.Nodes[j].ID })
	sort.Slice(view.Edges, func(i, j int) bool {
		if view.Edges[i].From != view.Edges[j].From {
			return view.Edges[i].From < view.Edges[j].From
		}
		if view.Edges[i].To != view.Edges[j].To {
			return view.Edges[i].To < view.Edges[j].To
		}
		return view.Edges[i].Relation < view.Edges[j].Relation
	})
	sort.Slice(view.Affected, func(i, j int) bool { return NodeID(view.Affected[i]) < NodeID(view.Affected[j]) })
	sort.Slice(view.PDBBlockers, func(i, j int) bool { return NodeID(view.PDBBlockers[i]) < NodeID(view.PDBBlockers[j]) })
	return view
}

// Overview returns a deterministic cluster/namespace summary BlastRadiusView when no target is specified.
func (g *Graph) Overview(ns string) *engine.BlastRadiusView {
	return g.filteredOverview(ns, false)
}

// NetworkOverview returns a focused L7/L4/NetworkPolicy/Pod reachability subgraph for :dash net.
func (g *Graph) NetworkOverview(ns string) *engine.BlastRadiusView {
	return g.filteredOverview(ns, true)
}

// AcceleratorOverview returns a focused AI-accelerator subgraph (JobSet/LWS, TPU slices/partitions,
// DRA claims/slices/classes, Kueue/DWS queues, and InferencePool/InferenceModel routing).
func (g *Graph) AcceleratorOverview(ns string) *engine.BlastRadiusView {
	g.mu.RLock()
	defer g.mu.RUnlock()

	view := &engine.BlastRadiusView{
		Root:      engine.ResourceRef{Version: "v1", Resource: "nodes", Namespace: ns, Name: "accelerators"},
		Direction: "top-down",
	}

	selectedNodes := make(map[string]bool)
	for id, n := range g.nodes {
		if !isAcceleratorGraphNode(n) {
			continue
		}
		selectedNodes[id] = true
		view.Nodes = append(view.Nodes, n)
		if blocker, ok := g.pdbBlockers[id]; ok {
			view.PDBBlockers = append(view.PDBBlockers, blocker)
		}
	}

	edgeSeen := make(map[string]bool)
	brokenByID := make(map[string]int)
	for from, edges := range g.forward {
		for _, e := range edges {
			if !isAcceleratorGraphEdge(e) && !selectedNodes[e.From] && !selectedNodes[e.To] {
				continue
			}
			key := e.From + "|" + e.Relation + "|" + e.To
			if edgeSeen[key] {
				continue
			}
			edgeSeen[key] = true
			view.Edges = append(view.Edges, e)
			if e.Broken {
				brokenByID[from]++
			}
			if !selectedNodes[e.From] {
				if n, ok := g.nodes[e.From]; ok {
					view.Nodes = append(view.Nodes, n)
					selectedNodes[e.From] = true
				}
			}
			if !selectedNodes[e.To] {
				if n, ok := g.nodes[e.To]; ok {
					view.Nodes = append(view.Nodes, n)
					selectedNodes[e.To] = true
				}
			}
		}
	}

	sort.Slice(view.Nodes, func(i, j int) bool { return view.Nodes[i].ID < view.Nodes[j].ID })
	sort.Slice(view.Edges, func(i, j int) bool {
		if view.Edges[i].From != view.Edges[j].From {
			return view.Edges[i].From < view.Edges[j].From
		}
		if view.Edges[i].To != view.Edges[j].To {
			return view.Edges[i].To < view.Edges[j].To
		}
		return view.Edges[i].Relation < view.Edges[j].Relation
	})

	if len(view.Nodes) > 0 {
		best := view.Nodes[0]
		bestScore := -1
		for _, n := range view.Nodes {
			score := len(g.forward[n.ID]) + brokenByID[n.ID]*10
			if n.ZeroEndpoints || n.Missing {
				score += 20
			}
			switch strings.ToLower(n.Ref.Resource) {
			case "tpuslices", "tpupartitions":
				score += 12
			case "jobsets", "leaderworkersets", "inferencepools":
				score += 8
			case "workloads", "resourceclaims", "provisioningrequests":
				score += 6
			}
			if score > bestScore {
				best = n
				bestScore = score
			}
		}
		view.Root = best.Ref
	}

	for _, n := range view.Nodes {
		if NodeID(n.Ref) != NodeID(view.Root) {
			view.Affected = append(view.Affected, n.Ref)
		}
	}
	sort.Slice(view.Affected, func(i, j int) bool { return NodeID(view.Affected[i]) < NodeID(view.Affected[j]) })
	sort.Slice(view.PDBBlockers, func(i, j int) bool { return NodeID(view.PDBBlockers[i]) < NodeID(view.PDBBlockers[j]) })
	return view
}

func (g *Graph) filteredOverview(ns string, networkOnly bool) *engine.BlastRadiusView {
	g.mu.RLock()
	defer g.mu.RUnlock()

	fallbackRes := "cluster"
	fallbackKind := "namespaces"
	if networkOnly {
		fallbackRes = "network"
		fallbackKind = "services"
	}
	fallbackRoot := engine.ResourceRef{Version: "v1", Resource: fallbackKind, Namespace: ns, Name: fallbackRes}

	isNetworkNode := func(id string, n engine.GraphNode) bool {
		switch strings.ToLower(n.Ref.Resource) {
		case "ingresses", "httproutes", "services", "endpointslices", "networkpolicies", "fqdnnetworkpolicies", "fqdns":
			return true
		}
		for _, e := range g.reverse[id] {
			if hasNetworkFromPrefix(e.From) || isRuntimeOrDatapathRelation(e.Relation) {
				return true
			}
		}
		for _, e := range g.forward[id] {
			if isRuntimeOrDatapathRelation(e.Relation) {
				return true
			}
		}
		return false
	}

	view := &engine.BlastRadiusView{
		Root:      fallbackRoot,
		Direction: "top-down",
	}

	selectedNodes := make(map[string]bool)
	for id, n := range g.nodes {
		if networkOnly && !isNetworkNode(id, n) {
			continue
		}
		selectedNodes[id] = true
		view.Nodes = append(view.Nodes, n)
		if blocker, ok := g.pdbBlockers[id]; ok {
			view.PDBBlockers = append(view.PDBBlockers, blocker)
		}
	}

	edgeSeen := make(map[string]bool)
	brokenByID := make(map[string]int)
	for from, edges := range g.forward {
		for _, e := range edges {
			if networkOnly && !isNetworkEdge(e) {
				continue
			}
			key := e.From + "|" + e.Relation + "|" + e.To
			if edgeSeen[key] {
				continue
			}
			edgeSeen[key] = true
			view.Edges = append(view.Edges, e)
			if e.Broken {
				brokenByID[from]++
			}
			if !selectedNodes[e.From] {
				if n, ok := g.nodes[e.From]; ok {
					view.Nodes = append(view.Nodes, n)
					selectedNodes[e.From] = true
				}
			}
			if !selectedNodes[e.To] {
				if n, ok := g.nodes[e.To]; ok {
					view.Nodes = append(view.Nodes, n)
					selectedNodes[e.To] = true
				}
			}
		}
	}

	sort.Slice(view.Nodes, func(i, j int) bool { return view.Nodes[i].ID < view.Nodes[j].ID })
	sort.Slice(view.Edges, func(i, j int) bool {
		if view.Edges[i].From != view.Edges[j].From {
			return view.Edges[i].From < view.Edges[j].From
		}
		if view.Edges[i].To != view.Edges[j].To {
			return view.Edges[i].To < view.Edges[j].To
		}
		return view.Edges[i].Relation < view.Edges[j].Relation
	})

	if len(view.Nodes) > 0 {
		best := view.Nodes[0]
		bestScore := -1
		for _, n := range view.Nodes {
			score := len(g.forward[n.ID]) + brokenByID[n.ID]*10
			if n.ZeroEndpoints || n.Missing {
				score += 20
			}
			switch strings.ToLower(n.Ref.Resource) {
			case "ingresses", "httproutes":
				score += 8
			case "networkpolicies", "fqdnnetworkpolicies":
				score += 6
			case "deployments", "services":
				score += 4
			}
			if score > bestScore {
				best = n
				bestScore = score
			}
		}
		view.Root = best.Ref
	}

	for _, n := range view.Nodes {
		if NodeID(n.Ref) != NodeID(view.Root) {
			view.Affected = append(view.Affected, n.Ref)
		}
	}
	sort.Slice(view.Affected, func(i, j int) bool { return NodeID(view.Affected[i]) < NodeID(view.Affected[j]) })
	sort.Slice(view.PDBBlockers, func(i, j int) bool { return NodeID(view.PDBBlockers[i]) < NodeID(view.PDBBlockers[j]) })
	return view
}

func hasNetworkFromPrefix(id string) bool {
	return strings.HasPrefix(id, "ingresses/") ||
		strings.HasPrefix(id, "httproutes/") ||
		strings.HasPrefix(id, "services/") ||
		strings.HasPrefix(id, "endpointslices/") ||
		strings.HasPrefix(id, "networkpolicies/") ||
		strings.HasPrefix(id, "fqdnnetworkpolicies/")
}

func isRuntimeOrDatapathRelation(rel string) bool {
	return rel == "datapath-on" || rel == "observed-flow" || rel == "dropped-flow"
}

func isNetworkEdge(e engine.GraphEdge) bool {
	return hasNetworkFromPrefix(e.From) || isRuntimeOrDatapathRelation(e.Relation)
}

func (g *Graph) upsertNode(n engine.GraphNode) {
	if prev, ok := g.nodes[n.ID]; ok {
		if prev.ZeroEndpoints {
			n.ZeroEndpoints = true
		}
		if prev.Missing && !n.Missing {
			n.Missing = false
		}
	}
	g.nodes[n.ID] = n
}

func (g *Graph) linkDependency(fromID string, target engine.ResourceRef, relation string, existing map[string]bool) {
	tID := NodeID(target)
	missing := !existing[tID]
	if missing {
		g.upsertNode(engine.GraphNode{ID: tID, Ref: target, Missing: true, Status: "missing"})
	}
	g.addEdge(fromID, tID, relation, missing)
}

func (g *Graph) addEdge(from, to, relation string, broken bool) {
	e := engine.GraphEdge{From: from, To: to, Relation: relation, Broken: broken}
	g.forward[from] = append(g.forward[from], e)
	g.reverse[to] = append(g.reverse[to], e)
}

func extractML(raw any) map[string]string {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	return mapToStrings(m["matchLabels"])
}

func mapToStrings(raw any) map[string]string {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = fmt.Sprint(v)
	}
	return out
}

func matchSelector(labels, sel map[string]string) bool {
	if len(sel) == 0 {
		return false
	}
	for k, v := range sel {
		if labels[k] != v {
			return false
		}
	}
	return true
}

func toInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int32:
		return int(n)
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}

func collectAnetdPods(ctx context.Context, reader engine.ClusterReader, ns string, existingPods []engine.ResourceDoc) []engine.ResourceDoc {
	var rawPods []engine.ResourceDoc
	if ns == "" || ns == "kube-system" {
		rawPods = existingPods
	} else {
		var err error
		rawPods, err = reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: "kube-system", LabelSelector: "k8s-app=anetd"})
		if err == nil && len(rawPods) == 0 {
			rawPods, _ = reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: "kube-system", LabelSelector: "app.kubernetes.io/name=anetd"})
		}
	}
	seen := make(map[string]bool)
	var out []engine.ResourceDoc
	for _, p := range rawPods {
		if !isAnetdPod(p) {
			continue
		}
		id := NodeID(p.Ref)
		if !seen[id] {
			seen[id] = true
			out = append(out, p)
		}
	}
	return out
}

func isAnetdPod(p engine.ResourceDoc) bool {
	if p.Ref.Namespace != "kube-system" {
		return false
	}
	if p.Labels["k8s-app"] == "anetd" || p.Labels["app.kubernetes.io/name"] == "anetd" {
		return true
	}
	return p.Ref.Name == "anetd" || strings.HasPrefix(p.Ref.Name, "anetd-")
}

func anetdPodOutage(p engine.ResourceDoc) (bool, string) {
	status, _ := p.Raw["status"].(map[string]any)
	phase := fmt.Sprint(status["phase"])
	if phase == "Failed" || phase == "Unknown" || phase == "Pending" {
		return true, phase
	}
	if conds, ok := status["conditions"].([]any); ok {
		for _, item := range conds {
			cm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if fmt.Sprint(cm["type"]) == "Ready" && fmt.Sprint(cm["status"]) == "False" {
				reason := fmt.Sprint(cm["reason"])
				if reason == "" || reason == "<nil>" {
					reason = "NotReady"
				}
				return true, reason
			}
		}
	}
	for _, field := range []string{"containerStatuses", "initContainerStatuses"} {
		csList, ok := status[field].([]any)
		if !ok {
			continue
		}
		for _, item := range csList {
			cs, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if state, ok := cs["state"].(map[string]any); ok {
				if wait, ok := state["waiting"].(map[string]any); ok {
					reason := fmt.Sprint(wait["reason"])
					if reason != "" && reason != "<nil>" {
						return true, reason
					}
				}
			}
			if ready, ok := cs["ready"].(bool); ok && !ready {
				return true, "unready"
			}
		}
	}
	return false, ""
}

func matchesPodSelectorRaw(labels map[string]string, rawSelector any) bool {
	selMap, ok := rawSelector.(map[string]any)
	if !ok || len(selMap) == 0 {
		return true
	}
	ml := mapToStrings(selMap["matchLabels"])
	exprs, _ := selMap["matchExpressions"].([]any)
	if len(ml) == 0 && len(exprs) == 0 {
		return true
	}
	if len(ml) > 0 && !matchSelector(labels, ml) {
		return false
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
		if rawVals, ok := em["values"].([]any); ok {
			for _, v := range rawVals {
				values = append(values, fmt.Sprint(v))
			}
		}
		switch op {
		case "In":
			if !hasKey || !containsStr(values, val) {
				return false
			}
		case "NotIn":
			if hasKey && containsStr(values, val) {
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

func containsStr(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func fqdnPolicyAllowsCoreDNS(spec map[string]any) bool {
	egress, ok := spec["egress"].([]any)
	if !ok || len(egress) == 0 {
		return false
	}
	for _, item := range egress {
		em, ok := item.(map[string]any)
		if !ok {
			continue
		}
		ports, _ := em["ports"].([]any)
		if ruleAllowsPort53(ports) {
			return true
		}
		// An egress rule with no port restrictions allows port 53 only if it targets cluster DNS or wildcard/all.
		if len(ports) == 0 && fqdnTargetsIncludeDNS(em["to"]) {
			return true
		}
	}
	return false
}

func fqdnTargetsIncludeDNS(rawTo any) bool {
	toList, ok := rawTo.([]any)
	if !ok || len(toList) == 0 {
		return true
	}
	for _, item := range toList {
		tm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		fqdns, _ := tm["fqdns"].([]any)
		for _, f := range fqdns {
			s := strings.ToLower(strings.TrimSpace(fmt.Sprint(f)))
			if s == "*" || strings.Contains(s, "kube-dns") || strings.Contains(s, "coredns") {
				return true
			}
		}
	}
	return false
}

func companionNetPolAllowsDNS(pod engine.ResourceDoc, netPols []engine.ResourceDoc) bool {
	for _, np := range netPols {
		if np.Ref.Namespace != pod.Ref.Namespace {
			continue
		}
		spec, _ := np.Raw["spec"].(map[string]any)
		if !matchesPodSelectorRaw(pod.Labels, spec["podSelector"]) {
			continue
		}
		if netPolAllowsEgressPort53(spec) {
			return true
		}
	}
	return false
}

func netPolAllowsEgressPort53(spec map[string]any) bool {
	egress, ok := spec["egress"].([]any)
	if !ok || len(egress) == 0 {
		return false
	}
	for _, item := range egress {
		em, ok := item.(map[string]any)
		if !ok {
			continue
		}
		ports, _ := em["ports"].([]any)
		if len(ports) == 0 || ruleAllowsPort53(ports) {
			return true
		}
	}
	return false
}

func ruleAllowsPort53(ports []any) bool {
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

type flowEdgeCandidate struct {
	fromNode engine.GraphNode
	toNode   engine.GraphNode
	relation string
	broken   bool
}

func (g *Graph) overlayRuntimeFlows(flows []engine.NetworkFlow, defaultNS string) {
	if len(flows) == 0 {
		return
	}
	seen := make(map[string]bool)
	candidates := make([]flowEdgeCandidate, 0, min(len(flows), maxRuntimeFlowEdges*2))
	for _, fl := range flows {
		fromNode, okFrom := g.resolveFlowEndpoint(fl.Source, defaultNS)
		toNode, okTo := g.resolveFlowEndpoint(fl.Destination, defaultNS)
		if !okFrom || !okTo || fromNode.ID == toNode.ID {
			continue
		}
		rel := "observed-flow"
		broken := false
		switch strings.ToUpper(strings.TrimSpace(fl.Verdict)) {
		case "DROPPED", "ERROR":
			rel = "dropped-flow"
			broken = true
		}
		key := fromNode.ID + "|" + rel + "|" + toNode.ID
		if seen[key] {
			continue
		}
		seen[key] = true
		candidates = append(candidates, flowEdgeCandidate{
			fromNode: fromNode,
			toNode:   toNode,
			relation: rel,
			broken:   broken,
		})
	}
	if len(candidates) == 0 {
		return
	}
	// Preserve drop edges ahead of forwarded traffic when capping at maxRuntimeFlowEdges.
	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].broken && !candidates[j].broken
	})
	if len(candidates) > maxRuntimeFlowEdges {
		candidates = candidates[:maxRuntimeFlowEdges]
	}
	for _, c := range candidates {
		if _, exists := g.nodes[c.fromNode.ID]; !exists {
			g.upsertNode(c.fromNode)
		}
		if _, exists := g.nodes[c.toNode.ID]; !exists {
			g.upsertNode(c.toNode)
		}
		g.addEdge(c.fromNode.ID, c.toNode.ID, c.relation, c.broken)
	}
}

func (g *Graph) resolveFlowEndpoint(raw, defaultNS string) (engine.GraphNode, bool) {
	ep := strings.TrimSpace(raw)
	if ep == "" || ep == "-" || ep == "<nil>" {
		return engine.GraphNode{}, false
	}
	if host, _, err := net.SplitHostPort(ep); err == nil && host != "" {
		ep = host
	}
	if ns, name, hasSlash := strings.Cut(ep, "/"); hasSlash {
		ns = strings.TrimSpace(ns)
		name = strings.TrimSpace(name)
		if ns != "" && name != "" && !strings.Contains(name, "/") {
			podRef := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: ns, Name: name}
			if n, ok := g.nodes[NodeID(podRef)]; ok {
				return n, true
			}
			svcRef := engine.ResourceRef{Version: "v1", Resource: "services", Namespace: ns, Name: name}
			if n, ok := g.nodes[NodeID(svcRef)]; ok {
				return n, true
			}
			return engine.GraphNode{ID: NodeID(podRef), Ref: podRef}, true
		}
	}
	if defaultNS != "" {
		svcRef := engine.ResourceRef{Version: "v1", Resource: "services", Namespace: defaultNS, Name: ep}
		if n, ok := g.nodes[NodeID(svcRef)]; ok {
			return n, true
		}
		podRef := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: defaultNS, Name: ep}
		if n, ok := g.nodes[NodeID(podRef)]; ok {
			return n, true
		}
	}
	if net.ParseIP(ep) == nil && strings.Contains(ep, ".") && !strings.ContainsAny(ep, " /:") {
		fqdnRef := engine.ResourceRef{Version: "v1", Resource: "fqdns", Name: ep}
		return engine.GraphNode{ID: NodeID(fqdnRef), Ref: fqdnRef}, true
	}
	epRef := engine.ResourceRef{Version: "v1", Resource: "endpoints", Name: ep}
	return engine.GraphNode{ID: NodeID(epRef), Ref: epRef}, true
}

type accelGraphInputs struct {
	nodes        []engine.ResourceDoc
	pods         []engine.ResourceDoc
	jobs         []engine.ResourceDoc
	statefulSets []engine.ResourceDoc
	jobSets      []engine.ResourceDoc
	lwsList      []engine.ResourceDoc
	rClaims      []engine.ResourceDoc
	rSlices      []engine.ResourceDoc
	kWorkloads   []engine.ResourceDoc
	localQueues  []engine.ResourceDoc
	provReqs     []engine.ResourceDoc
	infPools     []engine.ResourceDoc
	infModels    []engine.ResourceDoc
	existing     map[string]bool
}

func (g *Graph) addAcceleratorGraphEdges(in accelGraphInputs) {
	// 1. JobSet -> Job -> Pod (owns/manages)
	jobSetsByKey := make(map[string]string, len(in.jobSets))
	for _, js := range in.jobSets {
		jobSetsByKey[js.Ref.Namespace+"/"+js.Ref.Name] = NodeID(js.Ref)
	}
	jobToJobSet := make(map[string]string)
	for _, job := range in.jobs {
		jobID := NodeID(job.Ref)
		jsName := job.Labels["jobset.sigs.k8s.io/jobset-name"]
		for _, o := range job.OwnerRefs {
			if o.Kind == "JobSet" && o.Name != "" {
				jsName = o.Name
				break
			}
		}
		if jsName != "" {
			jsID, ok := jobSetsByKey[job.Ref.Namespace+"/"+jsName]
			if !ok {
				jsRef := engine.ResourceRef{Group: "jobset.x-k8s.io", Version: "v1alpha2", Resource: "jobsets", Namespace: job.Ref.Namespace, Name: jsName}
				jsID = NodeID(jsRef)
				g.upsertNode(engine.GraphNode{ID: jsID, Ref: jsRef})
			}
			g.addEdge(jsID, jobID, "owns", false)
			jobToJobSet[job.Ref.Namespace+"/"+job.Ref.Name] = jsID
		}
	}

	// 2. LeaderWorkerSet -> StatefulSet -> Pod (owns/manages)
	lwsByKey := make(map[string]string, len(in.lwsList))
	for _, lws := range in.lwsList {
		lwsByKey[lws.Ref.Namespace+"/"+lws.Ref.Name] = NodeID(lws.Ref)
	}
	stsToLWS := make(map[string]string)
	for _, sts := range in.statefulSets {
		stsID := NodeID(sts.Ref)
		lwsName := sts.Labels["leaderworkerset.sigs.k8s.io/name"]
		for _, o := range sts.OwnerRefs {
			if o.Kind == "LeaderWorkerSet" && o.Name != "" {
				lwsName = o.Name
				break
			}
		}
		if lwsName != "" {
			lwsID, ok := lwsByKey[sts.Ref.Namespace+"/"+lwsName]
			if !ok {
				lwsRef := engine.ResourceRef{Group: "leaderworkerset.x-k8s.io", Version: "v1", Resource: "leaderworkersets", Namespace: sts.Ref.Namespace, Name: lwsName}
				lwsID = NodeID(lwsRef)
				g.upsertNode(engine.GraphNode{ID: lwsID, Ref: lwsRef})
			}
			g.addEdge(lwsID, stsID, "owns", false)
			stsToLWS[sts.Ref.Namespace+"/"+sts.Ref.Name] = lwsID
		}
	}

	for _, p := range in.pods {
		pID := NodeID(p.Ref)
		for _, o := range p.OwnerRefs {
			switch o.Kind {
			case "Job":
				if jsID, ok := jobToJobSet[p.Ref.Namespace+"/"+o.Name]; ok {
					g.addEdge(jsID, pID, "manages", false)
				}
			case "StatefulSet":
				if lwsID, ok := stsToLWS[p.Ref.Namespace+"/"+o.Name]; ok {
					g.addEdge(lwsID, pID, "manages", false)
				}
			case "LeaderWorkerSet":
				if lwsID, ok := lwsByKey[p.Ref.Namespace+"/"+o.Name]; ok {
					g.addEdge(lwsID, pID, "owns", false)
				}
			}
		}
		if lwsName := p.Labels["leaderworkerset.sigs.k8s.io/name"]; lwsName != "" {
			if lwsID, ok := lwsByKey[p.Ref.Namespace+"/"+lwsName]; ok {
				g.addEdge(lwsID, pID, "manages", false)
			}
		}
		if jsName := p.Labels["jobset.sigs.k8s.io/jobset-name"]; jsName != "" {
			if jsID, ok := jobSetsByKey[p.Ref.Namespace+"/"+jsName]; ok {
				g.addEdge(jsID, pID, "manages", false)
			}
		}
		// Pod -> DRA ResourceClaim edges
		spec, _ := p.Raw["spec"].(map[string]any)
		if rcs, ok := spec["resourceClaims"].([]any); ok {
			for _, item := range rcs {
				rm, ok := item.(map[string]any)
				if !ok {
					continue
				}
				cName, _ := rm["resourceClaimName"].(string)
				if strings.TrimSpace(cName) == "" {
					continue
				}
				ref := engine.ResourceRef{Group: "resource.k8s.io", Version: "v1", Resource: "resourceclaims", Namespace: p.Ref.Namespace, Name: cName}
				g.linkDependency(pID, ref, "uses-claim", in.existing)
			}
		}
	}

	// 3. GKE TPU Node -> TPUSlice & Node -> TPUPartition edges (0 extra API calls)
	var tpuNodes []engine.AcceleratorNodeSummary
	nodeHealth := make(map[string]bool)
	for _, n := range in.nodes {
		tpuNode, isTPU := extractGraphTPUNode(n)
		if !isTPU {
			continue
		}
		tpuNodes = append(tpuNodes, tpuNode)
		nodeHealth[n.Ref.Name] = !tpuNode.Ready || tpuNode.TPUUnhealthy || tpuNode.SpotPreempting
		nID := NodeID(n.Ref)
		for _, part := range tpuNode.DynamicPartitions {
			pName := part.Shape
			if part.PartitionID != "" {
				pName += "/" + part.PartitionID
			} else {
				pName = n.Ref.Name + "/" + part.Shape
			}
			partRef := engine.ResourceRef{Group: "cloud.google.com", Version: "v1", Resource: "tpupartitions", Name: pName}
			partID := NodeID(partRef)
			g.upsertNode(engine.GraphNode{ID: partID, Ref: partRef, Status: strings.ToLower(part.State)})
			g.addEdge(nID, partID, "tpu-partition", strings.EqualFold(part.State, "DEGRADED"))
		}
	}
	if len(tpuNodes) > 0 {
		slices := engine.BuildTPUSliceSummaries(tpuNodes)
		sliceStatus := make(map[string]engine.TPUSliceSummary, len(slices))
		for _, s := range slices {
			sliceStatus[s.Slice] = s
			sRef := engine.ResourceRef{Group: "cloud.google.com", Version: "v1", Resource: "tpuslices", Name: s.Slice}
			sID := NodeID(sRef)
			g.upsertNode(engine.GraphNode{ID: sID, Ref: sRef, Status: strings.ToLower(s.Status)})
		}
		for _, tn := range tpuNodes {
			sliceKey := strings.TrimSpace(tn.TPUSlice)
			if sliceKey == "" {
				sliceKey = tn.Name
			}
			s, ok := sliceStatus[sliceKey]
			if !ok {
				continue
			}
			nID := NodeID(engine.ResourceRef{Version: "v1", Resource: "nodes", Name: tn.Name})
			sID := NodeID(engine.ResourceRef{Group: "cloud.google.com", Version: "v1", Resource: "tpuslices", Name: s.Slice})
			broken := s.Status != "HEALTHY" || nodeHealth[tn.Name]
			g.addEdge(nID, sID, "member-of-slice", broken)
		}
	}

	// 4. DRA ResourceSlice -> Node & ResourceClaim -> DeviceClass / ResourceSlice
	sliceByDriverPool := make(map[string]string, len(in.rSlices))
	for _, rs := range in.rSlices {
		rsID := NodeID(rs.Ref)
		spec, _ := rs.Raw["spec"].(map[string]any)
		nodeName, _ := spec["nodeName"].(string)
		driver, _ := spec["driver"].(string)
		pool, _ := spec["pool"].(map[string]any)
		poolName, _ := pool["name"].(string)
		if driver != "" && poolName != "" {
			sliceByDriverPool[driver+"|"+poolName] = rsID
		}
		devs, _ := spec["devices"].([]any)
		if nodeName != "" {
			nRef := engine.ResourceRef{Version: "v1", Resource: "nodes", Name: nodeName}
			nID := NodeID(nRef)
			if !in.existing[nID] {
				g.upsertNode(engine.GraphNode{ID: nID, Ref: nRef})
			}
			g.addEdge(rsID, nID, "advertises-on", len(devs) == 0)
		}
	}
	for _, rc := range in.rClaims {
		rcID := NodeID(rc.Ref)
		spec, _ := rc.Raw["spec"].(map[string]any)
		devs, _ := spec["devices"].(map[string]any)
		reqs, _ := devs["requests"].([]any)
		for _, item := range reqs {
			rm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			cls, _ := rm["deviceClassName"].(string)
			if exact, ok := rm["exact"].(map[string]any); ok {
				if c, ok := exact["deviceClassName"].(string); ok && c != "" {
					cls = c
				}
			}
			if cls != "" {
				dcRef := engine.ResourceRef{Group: "resource.k8s.io", Version: "v1", Resource: "deviceclasses", Name: cls}
				g.linkDependency(rcID, dcRef, "requests-class", in.existing)
			}
		}
		status, _ := rc.Raw["status"].(map[string]any)
		if alloc, ok := status["allocation"].(map[string]any); ok {
			if ad, ok := alloc["devices"].(map[string]any); ok {
				if results, ok := ad["results"].([]any); ok {
					for _, item := range results {
						rm, ok := item.(map[string]any)
						if !ok {
							continue
						}
						drv, _ := rm["driver"].(string)
						pool, _ := rm["pool"].(string)
						if rsID, ok := sliceByDriverPool[drv+"|"+pool]; ok {
							g.addEdge(rcID, rsID, "allocated-from", false)
						}
					}
				}
			}
		}
	}

	// 5. Kueue LocalQueue -> ClusterQueue, Workload -> LocalQueue & ProvisioningRequest
	for _, lq := range in.localQueues {
		spec, _ := lq.Raw["spec"].(map[string]any)
		if cqName, ok := spec["clusterQueue"].(string); ok && cqName != "" {
			cqRef := engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "clusterqueues", Name: cqName}
			g.linkDependency(NodeID(lq.Ref), cqRef, "queues-to", in.existing)
		}
	}
	provByWL := make(map[string][]engine.ResourceDoc)
	for _, pr := range in.provReqs {
		for _, o := range pr.OwnerRefs {
			if o.Kind == "Workload" && o.Name != "" {
				provByWL[pr.Ref.Namespace+"/"+o.Name] = append(provByWL[pr.Ref.Namespace+"/"+o.Name], pr)
			}
		}
	}
	for _, wl := range in.kWorkloads {
		wlID := NodeID(wl.Ref)
		spec, _ := wl.Raw["spec"].(map[string]any)
		if lqName, ok := spec["queueName"].(string); ok && lqName != "" {
			lqRef := engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "localqueues", Namespace: wl.Ref.Namespace, Name: lqName}
			g.linkDependency(wlID, lqRef, "queued-in", in.existing)
		}
		admitted := docConditionStatus(wl.Raw, "Admitted")
		evicted := docConditionStatus(wl.Raw, "Evicted")
		for _, o := range wl.OwnerRefs {
			ownerRes := strings.ToLower(o.Kind) + "s"
			if ownerRes == "s" || o.Name == "" {
				continue
			}
			ownerRef := engine.ResourceRef{Resource: ownerRes, Namespace: wl.Ref.Namespace, Name: o.Name}
			if in.existing[NodeID(ownerRef)] {
				g.addEdge(NodeID(ownerRef), wlID, "admitted-by", evicted == "True" || admitted == "False")
			}
		}
		for _, pr := range provByWL[wl.Ref.Namespace+"/"+wl.Ref.Name] {
			failed := docConditionStatus(pr.Raw, "Failed") == "True" ||
				docConditionStatus(pr.Raw, "CapacityRevoked") == "True" ||
				docConditionStatus(pr.Raw, "BookingExpired") == "True"
			g.addEdge(wlID, NodeID(pr.Ref), "requests-capacity", failed)
		}
	}

	// 6. InferenceModel -> InferencePool -> Model Pods / EPP Service
	for _, im := range in.infModels {
		spec, _ := im.Raw["spec"].(map[string]any)
		poolRefMap, _ := spec["poolRef"].(map[string]any)
		if pName, ok := poolRefMap["name"].(string); ok && pName != "" {
			pRef := engine.ResourceRef{Group: "inference.networking.k8s.io", Version: "v1", Resource: "inferencepools", Namespace: im.Ref.Namespace, Name: pName}
			g.linkDependency(NodeID(im.Ref), pRef, "served-by", in.existing)
		}
	}
	for _, ip := range in.infPools {
		ipID := NodeID(ip.Ref)
		spec, _ := ip.Raw["spec"].(map[string]any)
		sel := extractML(spec["selector"])
		if len(sel) == 0 {
			sel = mapToStrings(spec["selector"])
		}
		var matched []engine.ResourceDoc
		readyCount := 0
		for _, p := range in.pods {
			if p.Ref.Namespace == ip.Ref.Namespace && matchSelector(p.Labels, sel) {
				matched = append(matched, p)
				if docConditionStatus(p.Raw, "Ready") == "True" {
					readyCount++
				}
			}
		}
		if readyCount == 0 {
			n := g.nodes[ipID]
			n.ZeroEndpoints = true
			n.Status = "zero-endpoints"
			g.nodes[ipID] = n
		}
		for _, p := range matched {
			g.addEdge(ipID, NodeID(p.Ref), "selects-model-pod", readyCount == 0)
		}
		eppName := ""
		if epp, ok := spec["endpointPickerRef"].(map[string]any); ok {
			eppName, _ = epp["name"].(string)
		}
		if eppName == "" {
			if ext, ok := spec["extensionRef"].(map[string]any); ok {
				eppName, _ = ext["name"].(string)
			}
		}
		if eppName != "" {
			svcRef := engine.ResourceRef{Version: "v1", Resource: "services", Namespace: ip.Ref.Namespace, Name: eppName}
			g.linkDependency(ipID, svcRef, "picks-endpoints-via", in.existing)
		}
	}
}

func extractGraphTPUNode(node engine.ResourceDoc) (engine.AcceleratorNodeSummary, bool) {
	status, _ := node.Raw["status"].(map[string]any)
	capMap, _ := status["capacity"].(map[string]any)
	var tpuCap int64
	if rawCap, ok := capMap["google.com/tpu"]; ok {
		if q, qOK := engine.ParseQuantityDecimal(fmt.Sprint(rawCap)); qOK && q > 0 {
			tpuCap = int64(q)
		}
	}
	acc := node.Labels["cloud.google.com/gke-tpu-accelerator"]
	slice := node.Labels["cloud.google.com/gke-tpu-slice"]
	parts := engine.ParseTPUDynamicPartitions(node.Ref.Name, node.Labels)
	if tpuCap == 0 && acc == "" && slice == "" && len(parts) == 0 {
		return engine.AcceleratorNodeSummary{}, false
	}
	ready := true
	if st := docConditionStatus(node.Raw, "Ready"); st != "" {
		ready = st == "True"
	}
	tpuUnhealthy := docConditionStatus(node.Raw, "TPUUnhealthy") == "True"
	preempting := docConditionStatus(node.Raw, "TerminationNotice") == "True"
	return engine.AcceleratorNodeSummary{
		Name:              node.Ref.Name,
		Kind:              engine.AccelGoogleTPU,
		Model:             acc,
		MachineType:       node.Labels["node.kubernetes.io/instance-type"],
		TPUSlice:          slice,
		TPUTopology:       node.Labels["cloud.google.com/gke-tpu-topology"],
		DynamicPartitions: parts,
		Capacity:          tpuCap,
		Ready:             ready,
		TPUUnhealthy:      tpuUnhealthy,
		SpotPreempting:    preempting,
	}, true
}

func docConditionStatus(raw map[string]any, condType string) string {
	status, _ := raw["status"].(map[string]any)
	conds, _ := status["conditions"].([]any)
	for _, item := range conds {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if t, _ := cm["type"].(string); t == condType {
			if st, _ := cm["status"].(string); st != "" {
				return st
			}
		}
	}
	return ""
}

func isAcceleratorGraphNode(n engine.GraphNode) bool {
	switch strings.ToLower(n.Ref.Resource) {
	case "jobsets", "leaderworkersets", "tpuslices", "tpupartitions",
		"resourceclaims", "resourceslices", "deviceclasses",
		"clusterqueues", "localqueues", "workloads",
		"provisioningrequests", "inferencepools", "inferencemodels":
		return true
	default:
		return false
	}
}

func isAcceleratorGraphEdge(e engine.GraphEdge) bool {
	switch e.Relation {
	case "member-of-slice", "tpu-partition", "uses-claim", "requests-class",
		"allocated-from", "advertises-on", "queued-in", "queues-to",
		"admitted-by", "requests-capacity", "served-by", "selects-model-pod",
		"picks-endpoints-via":
		return true
	default:
		return false
	}
}
