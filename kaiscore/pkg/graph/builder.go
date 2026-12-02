// Package graph builds a thread-safe top-down and bottom-up Kubernetes
// BlastRadiusGraph DAG preserving 0-endpoint Services, 0-pod workloads, and missing references.
package graph

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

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
	ingresses, _ := b.reader.List(ctx, engine.GVRIngresses, opts)
	httpRoutes, _ := b.reader.List(ctx, engine.GVRHTTPRoutes, opts)
	services, _ := b.reader.List(ctx, engine.GVRServices, opts)
	epSlices, _ := b.reader.List(ctx, engine.GVREndpointSlices, opts)
	netPols, _ := b.reader.List(ctx, engine.GVRNetworkPolicies, opts)
	deployments, _ := b.reader.List(ctx, engine.GVRDeployments, opts)
	statefulSets, _ := b.reader.List(ctx, engine.GVRStatefulSets, opts)
	daemonSets, _ := b.reader.List(ctx, engine.GVRDaemonSets, opts)
	replicaSets, _ := b.reader.List(ctx, engine.GVRReplicaSets, opts)
	pods, _ := b.reader.List(ctx, engine.GVRPods, opts)
	nodes, _ := b.reader.List(ctx, engine.GVRNodes, engine.ListOptions{})
	pvcs, _ := b.reader.List(ctx, engine.GVRPersistentVolumeClaims, opts)
	secrets, _ := b.reader.List(ctx, engine.GVRSecrets, opts)
	cms, _ := b.reader.List(ctx, engine.GVRConfigMaps, opts)
	hpas, _ := b.reader.List(ctx, engine.GVRHorizontalPodAutoscalers, opts)
	pdbs, _ := b.reader.List(ctx, engine.GVRPodDisruptionBudgets, opts)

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
	register(deployments)
	register(statefulSets)
	register(daemonSets)
	register(replicaSets)
	register(pods)
	register(nodes)
	register(pvcs)
	register(secrets)
	register(cms)
	register(hpas)
	register(pdbs)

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

	// Gateway API HTTPRoute -> Service backendRefs edges.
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
				svcName := fmt.Sprint(bm["name"])
				if svcName == "" || svcName == "<nil>" {
					continue
				}
				svcRef := engine.ResourceRef{Version: "v1", Resource: "services", Namespace: hr.Ref.Namespace, Name: svcName}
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
		case "ingresses", "httproutes", "services", "endpointslices", "networkpolicies":
			return true
		}
		for _, e := range g.reverse[id] {
			if strings.HasPrefix(e.From, "ingresses/") || strings.HasPrefix(e.From, "httproutes/") ||
				strings.HasPrefix(e.From, "services/") || strings.HasPrefix(e.From, "endpointslices/") ||
				strings.HasPrefix(e.From, "networkpolicies/") {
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
			case "networkpolicies":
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

func isNetworkEdge(e engine.GraphEdge) bool {
	return strings.HasPrefix(e.From, "ingresses/") ||
		strings.HasPrefix(e.From, "httproutes/") ||
		strings.HasPrefix(e.From, "services/") ||
		strings.HasPrefix(e.From, "endpointslices/") ||
		strings.HasPrefix(e.From, "networkpolicies/")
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
