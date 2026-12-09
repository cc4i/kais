package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// DrillDown performs a contextual k9s-style drill-down for target across workloads, CronJobs,
// Pods (Containers), Nodes, Services (EndpointSlices union selector), Ingress/Gateway/Routes,
// CRDs (live instances), Events (involvedObject), and Helm releases (history).
func (o *Orchestrator) DrillDown(ctx context.Context, target engine.ResourceRef) (*engine.ViewSpec, error) {
	o.syncContext()
	ctxName, reader, err := o.active()
	if err != nil {
		return nil, err
	}
	return o.drillDownWithReader(ctx, target, ctxName, reader)
}

func (o *Orchestrator) handleDrillCommand(ctx context.Context, act engine.Action, cmd parsedCommand, ns, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	ref, _, err := o.resolveTarget(ctx, reader, act, cmd, ns, "", false)
	if err != nil {
		return nil, err
	}
	return o.drillDownWithReader(ctx, ref, ctxName, reader)
}

func (o *Orchestrator) handleContainers(ctx context.Context, act engine.Action, cmd parsedCommand, ns string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	ref, _, err := o.resolveTarget(ctx, reader, act, cmd, ns, "pods", true)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(ref.Resource, "pods") {
		return nil, fmt.Errorf("containers view is only supported on pods (got %q)", ref.Resource)
	}
	return o.drillPodContainers(ctx, ref, reader)
}

func (o *Orchestrator) drillDownWithReader(ctx context.Context, target engine.ResourceRef, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	res := strings.ToLower(strings.TrimSpace(target.Resource))
	if res == "" || strings.TrimSpace(target.Name) == "" {
		return nil, errors.New("drill-down requires a valid resource target")
	}
	if target.Version == "" {
		target.Version = "v1"
	}

	switch res {
	case "deployments", "statefulsets", "daemonsets", "replicasets", "jobs":
		pods, err := matchWorkloadPods(ctx, reader, target)
		if err != nil {
			return nil, err
		}
		sortResourceDocs(pods)
		return o.renderFilteredResourceTable(
			fmt.Sprintf("Pods (%s/%s)", res, target.FQN()),
			engine.GVRPods, target.Namespace, false, ctxName, pods, &target,
		), nil

	case "cronjobs":
		jobs, err := reader.List(ctx, engine.GVRJobs, engine.ListOptions{Namespace: target.Namespace})
		if err != nil {
			return nil, err
		}
		var owned []engine.ResourceDoc
		for _, j := range jobs {
			if j.Ref.Namespace != "" && target.Namespace != "" && j.Ref.Namespace != target.Namespace {
				continue
			}
			if hasOwnerNameKind(j, "CronJob", target.Name) || (len(j.OwnerRefs) == 0 && strings.HasPrefix(j.Ref.Name, target.Name+"-")) {
				owned = append(owned, j)
			}
		}
		sortResourceDocs(owned)
		return o.renderFilteredResourceTable(
			fmt.Sprintf("Jobs (cronjobs/%s)", target.FQN()),
			engine.GVRJobs, target.Namespace, false, ctxName, owned, &target,
		), nil

	case "pods":
		return o.drillPodContainers(ctx, target, reader)

	case "nodes":
		pods, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{FieldSelector: "spec.nodeName=" + target.Name})
		if err != nil {
			return nil, err
		}
		var scheduled []engine.ResourceDoc
		for _, p := range pods {
			if podNodeName(p.Raw) == target.Name {
				scheduled = append(scheduled, p)
			}
		}
		sortResourceDocs(scheduled)
		return o.renderFilteredResourceTable(
			fmt.Sprintf("Pods (node/%s)", target.Name),
			engine.GVRPods, "", true, ctxName, scheduled, &target,
		), nil

	case "services":
		pods, err := resolveServiceBackingPods(ctx, reader, target.Namespace, target.Name)
		if err != nil {
			return nil, err
		}
		return o.renderFilteredResourceTable(
			fmt.Sprintf("Pods (service/%s)", target.FQN()),
			engine.GVRPods, target.Namespace, false, ctxName, pods, &target,
		), nil

	case "ingresses", "gateways", "httproutes", "grpcroutes":
		return o.drillNetworkBackend(ctx, target, ctxName, reader)

	case "customresourcedefinitions":
		return o.drillCRDInstances(ctx, target, ctxName, reader)

	case "events":
		return o.drillEventInvolvedObject(ctx, target, reader)

	case "helmreleases":
		return o.renderHelmHistory(ctx, target.Name, target.Namespace, reader)

	case "jobsets":
		return o.drillJobSet(ctx, target, ctxName, reader)

	case "leaderworkersets":
		return o.drillLeaderWorkerSet(ctx, target, ctxName, reader)

	case "inferencepools":
		return o.drillInferencePool(ctx, target, ctxName, reader)

	case "clusterqueues":
		return o.drillClusterQueue(ctx, target, ctxName, reader)

	case "resourceslices":
		return o.drillResourceSlice(ctx, target, ctxName, reader)

	default:
		return o.handleDescribeOrYAML(ctx, engine.Action{
			Kind:   engine.ActionCLI,
			Target: &target,
		}, parsedCommand{verb: "describe"}, target.Namespace, reader)
	}
}

func (o *Orchestrator) drillPodContainers(ctx context.Context, podRef engine.ResourceRef, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	doc, err := reader.Get(ctx, engine.GVRPods, podRef.Namespace, podRef.Name)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, fmt.Errorf("%w: pod %s", engine.ErrNotFound, podRef.FQN())
	}
	containers := extractContainerRows(doc.Raw)
	view := engine.FormatContainersView(podRef, containers, engine.TierLocalFast, tier0Mode)
	o.updateWorkspace(view, &podRef)
	return view, nil
}

func extractContainerRows(raw map[string]any) []engine.ContainerRowInfo {
	spec, _ := raw["spec"].(map[string]any)
	status, _ := raw["status"].(map[string]any)

	statusMap := make(map[string]map[string]any)
	for _, key := range []string{"initContainerStatuses", "containerStatuses", "ephemeralContainerStatuses"} {
		list, _ := status[key].([]any)
		for _, item := range list {
			cm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if name := strings.TrimSpace(stringField(cm, "name")); name != "" {
				statusMap[name] = cm
			}
		}
	}

	type section struct {
		field    string
		typeName string
	}
	sections := []section{
		{field: "initContainers", typeName: "init"},
		{field: "containers", typeName: "container"},
		{field: "ephemeralContainers", typeName: "ephemeral"},
	}
	var rows []engine.ContainerRowInfo
	for _, sec := range sections {
		list, _ := spec[sec.field].([]any)
		for _, item := range list {
			cm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			name := strings.TrimSpace(stringField(cm, "name"))
			if name == "" {
				continue
			}
			row := engine.ContainerRowInfo{
				Name:  name,
				Type:  sec.typeName,
				Image: strings.TrimSpace(stringField(cm, "image")),
				State: "Pending",
			}
			if cs, ok := statusMap[name]; ok {
				row.Ready, _ = cs["ready"].(bool)
				row.Restarts = clampInt64ToInt32(anyToInt64(cs["restartCount"]))
				row.State = containerStateString(cs)
			}
			rows = append(rows, row)
		}
	}
	return rows
}

func containerStateString(cs map[string]any) string {
	state, _ := cs["state"].(map[string]any)
	if state == nil {
		return "Unknown"
	}
	if _, ok := state["running"].(map[string]any); ok {
		return "Running"
	}
	if waiting, ok := state["waiting"].(map[string]any); ok {
		if r := strings.TrimSpace(stringField(waiting, "reason")); r != "" {
			return r
		}
		return "Waiting"
	}
	if term, ok := state["terminated"].(map[string]any); ok {
		if r := strings.TrimSpace(stringField(term, "reason")); r != "" {
			return r
		}
		return fmt.Sprintf("Terminated(%d)", anyToInt64(term["exitCode"]))
	}
	return "Unknown"
}

func resolveServiceBackingPods(ctx context.Context, reader engine.ClusterReader, ns, svcName string) ([]engine.ResourceDoc, error) {
	svcDoc, err := reader.Get(ctx, engine.GVRServices, ns, svcName)
	if err != nil {
		return nil, err
	}
	selector := serviceSelectorLabels(svcDoc.Raw)

	epPodNames := make(map[string]bool)
	slicesList, epErr := reader.List(ctx, engine.GVREndpointSlices, engine.ListOptions{
		Namespace:     ns,
		LabelSelector: "kubernetes.io/service-name=" + svcName,
	})
	if epErr == nil {
		for _, es := range slicesList {
			if es.Ref.Namespace != "" && ns != "" && es.Ref.Namespace != ns {
				continue
			}
			if lbl := es.Labels["kubernetes.io/service-name"]; lbl != "" && lbl != svcName {
				continue
			}
			eps, _ := es.Raw["endpoints"].([]any)
			for _, item := range eps {
				em, ok := item.(map[string]any)
				if !ok {
					continue
				}
				tr, _ := em["targetRef"].(map[string]any)
				if strings.EqualFold(stringField(tr, "kind"), "Pod") {
					if name := strings.TrimSpace(stringField(tr, "name")); name != "" {
						epPodNames[name] = true
					}
				}
			}
		}
	}

	pods, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ns})
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var out []engine.ResourceDoc
	for _, p := range pods {
		if p.Ref.Namespace != "" && ns != "" && p.Ref.Namespace != ns {
			continue
		}
		matched := epPodNames[p.Ref.Name] || (len(selector) > 0 && docLabelsMatch(p.Labels, selector))
		if matched && !seen[p.Ref.FQN()] {
			seen[p.Ref.FQN()] = true
			out = append(out, p)
		}
	}
	sortResourceDocs(out)
	return out, nil
}

func serviceSelectorLabels(raw map[string]any) map[string]string {
	spec, _ := raw["spec"].(map[string]any)
	sel, _ := spec["selector"].(map[string]any)
	if len(sel) == 0 {
		return nil
	}
	out := make(map[string]string, len(sel))
	for k, v := range sel {
		out[k] = fmt.Sprint(v)
	}
	return out
}

func (o *Orchestrator) drillNetworkBackend(ctx context.Context, target engine.ResourceRef, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	doc, err := reader.Get(ctx, gvrOf(target), target.Namespace, target.Name)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, fmt.Errorf("%w: %s %s", engine.ErrNotFound, target.Resource, target.FQN())
	}

	type svcKey struct{ ns, name string }
	svcSet := make(map[svcKey]struct{})
	addSvc := func(ns, name string) {
		n := strings.TrimSpace(name)
		if n == "" {
			return
		}
		if strings.TrimSpace(ns) == "" {
			ns = target.Namespace
		}
		svcSet[svcKey{ns: ns, name: n}] = struct{}{}
	}

	switch strings.ToLower(target.Resource) {
	case "ingresses":
		extractIngressServices(doc.Raw, target.Namespace, addSvc)
	case "httproutes", "grpcroutes":
		extractRouteBackendServices(doc.Raw, target.Namespace, addSvc)
	case "gateways":
		for _, routeGVR := range []engine.GVR{engine.GVRHTTPRoutes, engine.GVRGRPCRoutes} {
			routes, rErr := reader.List(ctx, routeGVR, engine.ListOptions{Namespace: target.Namespace})
			if rErr != nil {
				continue
			}
			for _, rt := range routes {
				if routeReferencesGateway(rt.Raw, target.Namespace, target.Name) {
					extractRouteBackendServices(rt.Raw, rt.Ref.Namespace, addSvc)
				}
			}
		}
	}

	seenPods := make(map[string]bool)
	var pods []engine.ResourceDoc
	var svcKeys []svcKey
	for k := range svcSet {
		svcKeys = append(svcKeys, k)
	}
	sort.Slice(svcKeys, func(i, j int) bool {
		if svcKeys[i].ns != svcKeys[j].ns {
			return svcKeys[i].ns < svcKeys[j].ns
		}
		return svcKeys[i].name < svcKeys[j].name
	})

	var svcDocs []engine.ResourceDoc
	for _, sk := range svcKeys {
		if sd, sErr := reader.Get(ctx, engine.GVRServices, sk.ns, sk.name); sErr == nil && sd != nil {
			svcDocs = append(svcDocs, *sd)
		}
		matched, pErr := resolveServiceBackingPods(ctx, reader, sk.ns, sk.name)
		if pErr != nil {
			continue
		}
		for _, p := range matched {
			if !seenPods[p.Ref.FQN()] {
				seenPods[p.Ref.FQN()] = true
				pods = append(pods, p)
			}
		}
	}
	sortResourceDocs(pods)
	if len(pods) == 0 && len(svcDocs) > 0 {
		sortResourceDocs(svcDocs)
		return o.renderFilteredResourceTable(
			fmt.Sprintf("Services (%s/%s)", target.Resource, target.FQN()),
			engine.GVRServices, target.Namespace, false, ctxName, svcDocs, &target,
		), nil
	}
	return o.renderFilteredResourceTable(
		fmt.Sprintf("Pods (%s/%s)", target.Resource, target.FQN()),
		engine.GVRPods, target.Namespace, false, ctxName, pods, &target,
	), nil
}

func extractIngressServices(raw map[string]any, defaultNS string, add func(ns, name string)) {
	spec, _ := raw["spec"].(map[string]any)
	if def, ok := spec["defaultBackend"].(map[string]any); ok {
		if svc, ok := def["service"].(map[string]any); ok {
			add(defaultNS, stringField(svc, "name"))
		}
		add(defaultNS, stringField(def, "serviceName"))
	}
	rules, _ := spec["rules"].([]any)
	for _, item := range rules {
		rm, ok := item.(map[string]any)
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
			if svc, ok := backend["service"].(map[string]any); ok {
				add(defaultNS, stringField(svc, "name"))
			}
			add(defaultNS, stringField(backend, "serviceName"))
		}
	}
}

func extractRouteBackendServices(raw map[string]any, defaultNS string, add func(ns, name string)) {
	spec, _ := raw["spec"].(map[string]any)
	rules, _ := spec["rules"].([]any)
	for _, item := range rules {
		rm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		refs, _ := rm["backendRefs"].([]any)
		for _, r := range refs {
			bm, ok := r.(map[string]any)
			if !ok {
				continue
			}
			kind := strings.TrimSpace(stringField(bm, "kind"))
			if kind != "" && !strings.EqualFold(kind, "Service") {
				continue
			}
			ns := strings.TrimSpace(stringField(bm, "namespace"))
			if ns == "" {
				ns = defaultNS
			}
			add(ns, stringField(bm, "name"))
		}
	}
}

func routeReferencesGateway(raw map[string]any, gwNS, gwName string) bool {
	spec, _ := raw["spec"].(map[string]any)
	parents, _ := spec["parentRefs"].([]any)
	for _, item := range parents {
		pm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if strings.TrimSpace(stringField(pm, "name")) != gwName {
			continue
		}
		pns := strings.TrimSpace(stringField(pm, "namespace"))
		if pns == "" || pns == gwNS {
			return true
		}
	}
	return false
}

func (o *Orchestrator) drillCRDInstances(ctx context.Context, crdRef engine.ResourceRef, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	doc, err := reader.Get(ctx, engine.GVRCustomResourceDefs, "", crdRef.Name)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, fmt.Errorf("%w: CRD %s", engine.ErrNotFound, crdRef.Name)
	}
	spec, _ := doc.Raw["spec"].(map[string]any)
	group := strings.TrimSpace(stringField(spec, "group"))
	names, _ := spec["names"].(map[string]any)
	plural := strings.TrimSpace(stringField(names, "plural"))
	scope := strings.TrimSpace(stringField(spec, "scope"))

	version := ""
	fallbackVersion := ""
	versions, _ := spec["versions"].([]any)
	for _, item := range versions {
		vm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		served, _ := vm["served"].(bool)
		storage, _ := vm["storage"].(bool)
		vName := strings.TrimSpace(stringField(vm, "name"))
		if vName == "" {
			continue
		}
		if served && storage {
			version = vName
			break
		}
		if served && fallbackVersion == "" {
			fallbackVersion = vName
		}
	}
	if version == "" {
		version = fallbackVersion
	}
	if plural == "" || version == "" {
		return nil, fmt.Errorf("CRD %s has no served resource version", crdRef.Name)
	}

	instGVR := engine.GVR{Group: group, Version: version, Resource: plural}
	listNS := o.Workspace().Namespace
	if strings.EqualFold(scope, "Cluster") {
		listNS = ""
	}
	title := tier0Title(plural, instGVR, listNS, ctxName)
	return o.renderResourceList(ctx, title, instGVR, listNS, ctxName, reader, parsedCommand{})
}

func (o *Orchestrator) drillEventInvolvedObject(ctx context.Context, evRef engine.ResourceRef, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	doc, err := reader.Get(ctx, engine.GVREvents, evRef.Namespace, evRef.Name)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, fmt.Errorf("%w: event %s", engine.ErrNotFound, evRef.FQN())
	}
	inv, _ := doc.Raw["involvedObject"].(map[string]any)
	kind := strings.TrimSpace(stringField(inv, "kind"))
	name := strings.TrimSpace(stringField(inv, "name"))
	invNS := strings.TrimSpace(stringField(inv, "namespace"))
	apiVer := strings.TrimSpace(stringField(inv, "apiVersion"))
	if kind == "" || name == "" {
		return nil, fmt.Errorf("event %s has no involvedObject target", evRef.FQN())
	}

	invGVR, gErr := reader.ResolveGVR(ctx, kind)
	if gErr != nil {
		group, ver := "", apiVer
		if g, v, ok := strings.Cut(apiVer, "/"); ok {
			group, ver = g, v
		}
		if ver == "" {
			ver = "v1"
		}
		invGVR = engine.GVR{Group: group, Version: ver, Resource: strings.ToLower(kind) + "s"}
	}
	if invNS == "" && !engine.IsClusterScopedGVR(invGVR) {
		invNS = evRef.Namespace
	}
	if engine.IsClusterScopedGVR(invGVR) {
		invNS = ""
	}

	invRef := engine.ResourceRef{
		Group:     invGVR.Group,
		Version:   invGVR.Version,
		Resource:  invGVR.Resource,
		Namespace: invNS,
		Name:      name,
	}
	view, dErr := o.handleDescribeOrYAML(ctx, engine.Action{
		Kind:      engine.ActionCLI,
		Namespace: invNS,
		Target:    &invRef,
	}, parsedCommand{verb: "describe"}, invNS, reader)
	if dErr != nil {
		if errors.Is(dErr, engine.ErrNotFound) {
			return nil, fmt.Errorf("%w: involvedObject %s %s no longer exists", engine.ErrNotFound, kind, invRef.FQN())
		}
		return nil, dErr
	}
	return view, nil
}

func (o *Orchestrator) drillJobSet(ctx context.Context, target engine.ResourceRef, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	if jobs, err := reader.List(ctx, engine.GVRJobs, engine.ListOptions{Namespace: target.Namespace}); err == nil {
		var owned []engine.ResourceDoc
		for _, j := range jobs {
			if j.Ref.Namespace != "" && target.Namespace != "" && j.Ref.Namespace != target.Namespace {
				continue
			}
			if j.Labels["jobset.sigs.k8s.io/jobset-name"] == target.Name || hasOwnerNameKind(j, "JobSet", target.Name) {
				owned = append(owned, j)
			}
		}
		if len(owned) > 0 {
			sortResourceDocs(owned)
			return o.renderFilteredResourceTable(
				fmt.Sprintf("Jobs (jobsets/%s)", target.FQN()),
				engine.GVRJobs, target.Namespace, false, ctxName, owned, &target,
			), nil
		}
	}

	pods, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: target.Namespace})
	if err != nil {
		return nil, err
	}
	var matched []engine.ResourceDoc
	for _, p := range pods {
		if p.Ref.Namespace != "" && target.Namespace != "" && p.Ref.Namespace != target.Namespace {
			continue
		}
		if p.Labels["jobset.sigs.k8s.io/jobset-name"] == target.Name || hasOwnerNameKind(p, "JobSet", target.Name) {
			matched = append(matched, p)
		}
	}
	sortResourceDocs(matched)
	return o.renderFilteredResourceTable(
		fmt.Sprintf("Pods (jobsets/%s)", target.FQN()),
		engine.GVRPods, target.Namespace, false, ctxName, matched, &target,
	), nil
}

func (o *Orchestrator) drillLeaderWorkerSet(ctx context.Context, target engine.ResourceRef, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	pods, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: target.Namespace})
	if err != nil {
		return nil, err
	}
	var matched []engine.ResourceDoc
	for _, p := range pods {
		if p.Ref.Namespace != "" && target.Namespace != "" && p.Ref.Namespace != target.Namespace {
			continue
		}
		if p.Labels["leaderworkerset.sigs.k8s.io/name"] == target.Name || hasOwnerNameKind(p, "LeaderWorkerSet", target.Name) {
			matched = append(matched, p)
		}
	}
	sortResourceDocs(matched)
	return o.renderFilteredResourceTable(
		fmt.Sprintf("Pods (leaderworkersets/%s)", target.FQN()),
		engine.GVRPods, target.Namespace, false, ctxName, matched, &target,
	), nil
}

func (o *Orchestrator) drillInferencePool(ctx context.Context, target engine.ResourceRef, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	poolGVR := gvrOf(target)
	if poolGVR.Group == "" {
		if pref, ok, err := reader.PreferredGVR(ctx, engine.GVRInferencePools, engine.GVRInferencePoolsV1Alpha2); err == nil && ok {
			poolGVR = pref
		} else {
			poolGVR = engine.GVRInferencePools
		}
	}
	doc, err := reader.Get(ctx, poolGVR, target.Namespace, target.Name)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, fmt.Errorf("%w: inferencepool %s", engine.ErrNotFound, target.FQN())
	}
	selector := extractInferencePoolSelector(doc.Raw)

	pods, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: target.Namespace})
	if err != nil {
		return nil, err
	}
	var matched []engine.ResourceDoc
	for _, p := range pods {
		if p.Ref.Namespace != "" && target.Namespace != "" && p.Ref.Namespace != target.Namespace {
			continue
		}
		if len(selector) > 0 && docLabelsMatch(p.Labels, selector) {
			matched = append(matched, p)
		}
	}
	sortResourceDocs(matched)
	return o.renderFilteredResourceTable(
		fmt.Sprintf("Pods (inferencepools/%s)", target.FQN()),
		engine.GVRPods, target.Namespace, false, ctxName, matched, &target,
	), nil
}

func extractInferencePoolSelector(raw map[string]any) map[string]string {
	spec, _ := raw["spec"].(map[string]any)
	sel, _ := spec["selector"].(map[string]any)
	if len(sel) == 0 {
		return nil
	}
	if ml, ok := sel["matchLabels"].(map[string]any); ok && len(ml) > 0 {
		out := make(map[string]string, len(ml))
		for k, v := range ml {
			out[k] = fmt.Sprint(v)
		}
		return out
	}
	out := make(map[string]string, len(sel))
	for k, v := range sel {
		if k == "matchExpressions" {
			continue
		}
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (o *Orchestrator) drillClusterQueue(ctx context.Context, target engine.ResourceRef, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	lqGVR := engine.GVRLocalQueues
	if pref, ok, err := reader.PreferredGVR(ctx, engine.GVRLocalQueuesV1Beta2, engine.GVRLocalQueues); err == nil && ok {
		lqGVR = pref
	}
	if lqs, err := reader.List(ctx, lqGVR, engine.ListOptions{}); err == nil {
		var matched []engine.ResourceDoc
		for _, lq := range lqs {
			spec, _ := lq.Raw["spec"].(map[string]any)
			if strings.TrimSpace(stringField(spec, "clusterQueue")) == target.Name {
				matched = append(matched, lq)
			}
		}
		if len(matched) > 0 {
			sortResourceDocs(matched)
			return o.renderFilteredResourceTable(
				fmt.Sprintf("LocalQueues (clusterqueues/%s)", target.Name),
				lqGVR, "", true, ctxName, matched, &target,
			), nil
		}
	}

	wlGVR := engine.GVRKueueWorkloads
	if pref, ok, err := reader.PreferredGVR(ctx, engine.GVRKueueWorkloadsV1Beta2, engine.GVRKueueWorkloads); err == nil && ok {
		wlGVR = pref
	}
	wls, err := reader.List(ctx, wlGVR, engine.ListOptions{})
	if err != nil {
		return nil, err
	}
	var matched []engine.ResourceDoc
	for _, wl := range wls {
		status, _ := wl.Raw["status"].(map[string]any)
		adm, _ := status["admission"].(map[string]any)
		if strings.TrimSpace(stringField(adm, "clusterQueue")) == target.Name ||
			wl.Labels["kueue.x-k8s.io/cluster-queue"] == target.Name {
			matched = append(matched, wl)
		}
	}
	sortResourceDocs(matched)
	return o.renderFilteredResourceTable(
		fmt.Sprintf("Workloads (clusterqueues/%s)", target.Name),
		wlGVR, "", true, ctxName, matched, &target,
	), nil
}

func (o *Orchestrator) drillResourceSlice(ctx context.Context, target engine.ResourceRef, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	rsGVR := gvrOf(target)
	if rsGVR.Group == "" {
		if pref, ok, err := reader.PreferredGVR(ctx, engine.GVRResourceSlices, engine.GVRResourceSlicesV1Beta2, engine.GVRResourceSlicesV1Beta1); err == nil && ok {
			rsGVR = pref
		} else {
			rsGVR = engine.GVRResourceSlices
		}
	}
	doc, err := reader.Get(ctx, rsGVR, "", target.Name)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, fmt.Errorf("%w: resourceslice %s", engine.ErrNotFound, target.Name)
	}
	spec, _ := doc.Raw["spec"].(map[string]any)
	nodeName := strings.TrimSpace(stringField(spec, "nodeName"))
	if nodeName == "" {
		return o.handleDescribeOrYAML(ctx, engine.Action{
			Kind:   engine.ActionCLI,
			Target: &target,
		}, parsedCommand{verb: "describe"}, "", reader)
	}
	nodeDoc, err := reader.Get(ctx, engine.GVRNodes, "", nodeName)
	if err != nil {
		return nil, err
	}
	if nodeDoc == nil {
		return nil, fmt.Errorf("%w: node %s", engine.ErrNotFound, nodeName)
	}
	return o.renderFilteredResourceTable(
		fmt.Sprintf("Node (resourceslices/%s)", target.Name),
		engine.GVRNodes, "", false, ctxName, []engine.ResourceDoc{*nodeDoc}, &target,
	), nil
}

func (o *Orchestrator) renderFilteredResourceTable(
	title string,
	gvr engine.GVR,
	ns string,
	allNS bool,
	ctxName string,
	docs []engine.ResourceDoc,
	parent *engine.ResourceRef,
) *engine.ViewSpec {
	view := engine.FormatResourceTableWithOptions(title, gvr, docs, engine.ResourceTableOptions{
		Tier:              engine.TierLocalFast,
		RouterMode:        tier0Mode,
		AllNamespaces:     allNS,
		HasNamespaceScope: true,
		Namespace:         ns,
		ScrubCell:         o.scrubCellFn(),
	})
	if parent != nil {
		cp := *parent
		view.Target = &cp
	}
	epoch := o.liveContextEpoch()
	o.cacheTableSnapshot(&tableSnapshot{
		key: tableSnapshotKey{
			ctx:   ctxName,
			epoch: epoch,
			gvr:   canonicalGVRKey(gvr),
			ns:    ns,
			allNS: allNS,
		},
		title: title,
		gvr:   gvr,
		ns:    ns,
		allNS: allNS,
		docs:  docs,
		sort:  view.TableMeta.Sort,
	})
	o.syncWorkspaceView(view)
	return view
}

// clampInt64ToInt32 converts v to int32, saturating at the int32 bounds.
func clampInt64ToInt32(v int64) int32 {
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	if v < math.MinInt32 {
		return math.MinInt32
	}
	return int32(v)
}
