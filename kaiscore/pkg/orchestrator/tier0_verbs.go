package orchestrator

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
	"github.com/cc4i/kais/kaiscore/pkg/signals"
)

const (
	truncationSuffix = "\n... [truncated]"
	maxDescribeBytes = 64 * 1024
	maxLogTailBytes  = 32 * 1024
	maxLogReadBytes  = 2 << 20
	maxLogTailLines  = 200
)

func gvrOf(ref engine.ResourceRef) engine.GVR {
	v := ref.Version
	if v == "" {
		v = "v1"
	}
	return engine.GVR{Group: ref.Group, Version: v, Resource: ref.Resource}
}

func defaultGVRForKindName(resource string) engine.GVR {
	switch strings.ToLower(resource) {
	case "", "deployments":
		return engine.GVRDeployments
	case "statefulsets":
		return engine.GVRStatefulSets
	case "daemonsets":
		return engine.GVRDaemonSets
	case "replicasets":
		return engine.GVRReplicaSets
	case "jobs":
		return engine.GVRJobs
	case "cronjobs":
		return engine.GVRCronJobs
	case "pods":
		return engine.GVRPods
	default:
		return engine.GVR{Version: "v1", Resource: resource}
	}
}

func (o *Orchestrator) resolveTarget(
	ctx context.Context,
	reader engine.ClusterReader,
	act engine.Action,
	cmd parsedCommand,
	listNS string,
	bareDefaultResource string,
	requireNS bool,
) (engine.ResourceRef, string, error) {
	ws := o.Workspace()
	selRef := act.Target
	if selRef == nil {
		selRef = ws.ActiveResource
	}

	var (
		ref      engine.ResourceRef
		kindNS   string
		bareName string
	)
	rawTarget := strings.TrimSpace(cmd.target)
	if rawTarget != "" {
		parts := strings.Split(rawTarget, "/")
		for _, p := range parts {
			if strings.TrimSpace(p) == "" {
				return engine.ResourceRef{}, "", fmt.Errorf("invalid target %q", cmd.target)
			}
		}
		switch len(parts) {
		case 1:
			bareName = parts[0]
			ref.Name = bareName
			switch {
			case bareDefaultResource != "":
				if selRef != nil && selRef.Name == bareName && selRef.Resource != "" {
					ref = *selRef
				} else {
					ref = defaultRefForResource(bareDefaultResource, bareName)
				}
			case selRef != nil && selRef.Resource != "":
				ref = *selRef
				ref.Name = bareName
				ref.Namespace = ""
			default:
				return engine.ResourceRef{}, "", fmt.Errorf("%s target %q requires kind/name or active selection", cmd.verb, cmd.target)
			}
		case 2:
			gvr, err := reader.ResolveGVR(ctx, parts[0])
			if err != nil {
				return engine.ResourceRef{}, "", fmt.Errorf("unknown kind %q: %w", parts[0], err)
			}
			ref = engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Name: parts[1]}
		case 3:
			gvr, err := reader.ResolveGVR(ctx, parts[0])
			if err != nil {
				return engine.ResourceRef{}, "", fmt.Errorf("unknown kind %q: %w", parts[0], err)
			}
			kindNS = parts[1]
			ref = engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: kindNS, Name: parts[2]}
		default:
			return engine.ResourceRef{}, "", fmt.Errorf("invalid target %q: expected name, kind/name, or kind/namespace/name", cmd.target)
		}
	} else if selRef != nil && strings.TrimSpace(selRef.Name) != "" {
		ref = *selRef
		if ref.Resource == "" {
			if bareDefaultResource == "" {
				return engine.ResourceRef{}, "", fmt.Errorf("%s target resource kind missing", cmd.verb)
			}
			ref = defaultRefForResource(bareDefaultResource, ref.Name)
		}
	}

	if strings.TrimSpace(ref.Name) == "" {
		return engine.ResourceRef{}, "", fmt.Errorf("%s requires a non-empty target", cmd.verb)
	}
	if ref.Version == "" {
		ref.Version = "v1"
	}

	resolvedNS := resolveTargetNamespace(cmd, kindNS, bareName, act.Namespace, selRef, ws.Namespace, listNS)
	if engine.IsClusterScopedGVR(gvrOf(ref)) {
		resolvedNS = ""
	}
	ref.Namespace = resolvedNS
	if requireNS && !engine.IsClusterScopedGVR(gvrOf(ref)) && ref.Namespace == "" {
		return engine.ResourceRef{}, "", fmt.Errorf("namespace required for %s %s/%s", cmd.verb, ref.Resource, ref.Name)
	}
	return ref, rawTarget, nil
}

func defaultRefForResource(resource, name string) engine.ResourceRef {
	gvr := defaultGVRForKindName(resource)
	return engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Name: name}
}

func resolveTargetNamespace(
	cmd parsedCommand,
	kindNS, bareName, actNS string,
	selRef *engine.ResourceRef,
	wsNS, listNS string,
) string {
	switch {
	case cmd.hasNamespace:
		return cmd.namespace
	case kindNS != "":
		return normalizeNamespace(kindNS)
	case strings.TrimSpace(actNS) != "":
		return normalizeNamespace(actNS)
	case selRef != nil && selRef.Namespace != "" && (cmd.target == "" || (bareName != "" && bareName == selRef.Name)):
		return selRef.Namespace
	case listNS != "":
		return listNS
	default:
		return wsNS
	}
}

func resolveNamespacedRefIfEmpty(ctx context.Context, reader engine.ClusterReader, ref engine.ResourceRef, bareDefaultUsed bool) engine.ResourceRef {
	if ref.Namespace != "" || ref.Name == "" || engine.IsClusterScopedGVR(gvrOf(ref)) || reader == nil {
		return ref
	}
	candidates := []engine.GVR{gvrOf(ref)}
	if bareDefaultUsed && strings.EqualFold(ref.Resource, "deployments") {
		candidates = append(candidates, engine.GVRStatefulSets, engine.GVRDaemonSets, engine.GVRPods)
	}
	for _, gvr := range candidates {
		docs, err := reader.List(ctx, gvr, engine.ListOptions{})
		if err != nil {
			continue
		}
		sortResourceDocs(docs)
		for _, d := range docs {
			if d.Ref.Name == ref.Name && d.Ref.Namespace != "" {
				if bareDefaultUsed {
					return d.Ref
				}
				ref.Namespace = d.Ref.Namespace
				return ref
			}
		}
	}
	return ref
}

func sortResourceDocs(docs []engine.ResourceDoc) {
	sort.SliceStable(docs, func(i, j int) bool {
		if docs[i].Ref.Namespace != docs[j].Ref.Namespace {
			return docs[i].Ref.Namespace < docs[j].Ref.Namespace
		}
		return docs[i].Ref.Name < docs[j].Ref.Name
	})
}

func (o *Orchestrator) handleNS(ctx context.Context, cmd parsedCommand, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	ctxName := o.Workspace().ClusterContext
	if strings.TrimSpace(cmd.target) == "" && !cmd.allNamespaces {
		return o.renderResourceList(ctx, "NS", engine.GVRNamespaces, "", ctxName, reader, cmd)
	}
	targetNS := cmd.target
	if cmd.allNamespaces {
		targetNS = ""
	}
	o.SetNamespace(targetNS)
	norm := o.Workspace().Namespace
	return o.renderResourceList(ctx, tier0Title("po", engine.GVRPods, norm, ctxName), engine.GVRPods, norm, ctxName, reader, cmd)
}

func (o *Orchestrator) handleDescribeOrYAML(ctx context.Context, act engine.Action, cmd parsedCommand, ns string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	ref, _, err := o.resolveTarget(ctx, reader, act, cmd, ns, "", true)
	if err != nil {
		return nil, err
	}
	doc, err := reader.Get(ctx, gvrOf(ref), ref.Namespace, ref.Name)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, fmt.Errorf("resource %s/%s not found", ref.Resource, ref.FQN())
	}
	normalizedDoc := *doc
	if normalizedDoc.Kind == "" {
		normalizedDoc.Kind = inferKindForResource(ref.Resource)
	}
	if normalizedDoc.APIVersion == "" {
		normalizedDoc.APIVersion = inferAPIVersionForRef(ref)
	}
	projected := o.deps.Scrubber.Project(normalizedDoc)
	yamlBytes, err := yaml.Marshal(projected)
	if err != nil {
		return nil, fmt.Errorf("marshal projected yaml: %w", err)
	}
	cappedYAML := truncateUTF8Inclusive(strings.TrimSpace(string(yamlBytes)), maxDescribeBytes)

	targetCopy := ref
	if cmd.verb == "yaml" {
		view := &engine.ViewSpec{
			Kind:       engine.ViewDynamicTable,
			SubMode:    engine.ViewSubModeDetailYAML,
			Target:     &targetCopy,
			Scope:      strings.TrimSpace(ref.Namespace),
			Title:      fmt.Sprintf("YAML: %s/%s", ref.Resource, ref.FQN()),
			Subtitle:   "Projected via SafeProjection",
			Tier:       engine.TierLocalFast,
			RouterMode: tier0Mode,
			Narrative:  cappedYAML,
		}
		o.updateWorkspace(view, &ref)
		return view, nil
	}

	rows := buildDescribeRows(projected)
	view := &engine.ViewSpec{
		Kind:       engine.ViewDynamicTable,
		SubMode:    engine.ViewSubModeDescribe,
		Target:     &targetCopy,
		Scope:      strings.TrimSpace(ref.Namespace),
		Title:      fmt.Sprintf("Describe: %s/%s", ref.Resource, ref.FQN()),
		Subtitle:   "Projected via SafeProjection",
		Tier:       engine.TierLocalFast,
		RouterMode: tier0Mode,
		Columns: []engine.TableColumn{
			{Name: "FIELD", Key: "field"},
			{Name: "VALUE", Key: "value"},
		},
		Rows:      rows,
		Narrative: cappedYAML,
	}
	o.updateWorkspace(view, &ref)
	return view, nil
}

func inferKindForResource(resource string) string {
	switch strings.ToLower(strings.TrimSpace(resource)) {
	case "secrets":
		return "Secret"
	case "configmaps":
		return "ConfigMap"
	case "pods":
		return "Pod"
	case "deployments":
		return "Deployment"
	case "statefulsets":
		return "StatefulSet"
	case "daemonsets":
		return "DaemonSet"
	case "replicasets":
		return "ReplicaSet"
	case "jobs":
		return "Job"
	case "cronjobs":
		return "CronJob"
	case "services":
		return "Service"
	case "nodes":
		return "Node"
	case "namespaces":
		return "Namespace"
	default:
		return resource
	}
}

func inferAPIVersionForRef(ref engine.ResourceRef) string {
	if ref.Group != "" && ref.Version != "" {
		return ref.Group + "/" + ref.Version
	}
	if ref.Version != "" {
		return ref.Version
	}
	return "v1"
}

func buildDescribeRows(projected map[string]any) []engine.TableRow {
	meta, _ := projected["metadata"].(map[string]any)
	status, _ := projected["status"].(map[string]any)
	fields := [][2]string{
		{"Kind", fmt.Sprint(projected["kind"])},
		{"APIVersion", fmt.Sprint(projected["apiVersion"])},
		{"Name", stringField(meta, "name")},
		{"Namespace", stringField(meta, "namespace")},
		{"Created", stringField(meta, "creationTimestamp")},
		{"Labels", formatProjectedMap(meta["labels"])},
		{"Annotations", formatProjectedMap(meta["annotations"])},
		{"Status", formatProjectedMap(status)},
	}
	rows := make([]engine.TableRow, 0, len(fields))
	for _, f := range fields {
		rows = append(rows, engine.TableRow{
			ID:    strings.ToLower(f[0]),
			Cells: []string{f[0], f[1]},
			Ref:   nil,
		})
	}
	return rows
}

func stringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func formatProjectedMap(raw any) string {
	switch m := raw.(type) {
	case map[string]string:
		if len(m) == 0 {
			return "<none>"
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, k+"="+m[k])
		}
		return strings.Join(parts, ", ")
	case map[string]any:
		if len(m) == 0 {
			return "<none>"
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, k+"="+fmt.Sprint(m[k]))
		}
		return strings.Join(parts, ", ")
	default:
		return "<none>"
	}
}

func (o *Orchestrator) handleLogs(ctx context.Context, act engine.Action, cmd parsedCommand, ns string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	ref, _, err := o.resolveTarget(ctx, reader, act, cmd, ns, "pods", true)
	if err != nil {
		return nil, err
	}

	podRef, err := resolveLogTargetPod(ctx, reader, ref)
	if err != nil {
		return nil, err
	}

	tailLines := cmd.tailLines
	if tailLines <= 0 {
		tailLines = maxLogTailLines
	}

	if cmd.allContainers && strings.TrimSpace(cmd.container) == "" {
		podDoc := engine.ResourceDoc{Ref: podRef}
		if got, gErr := reader.Get(ctx, engine.GVRPods, podRef.Namespace, podRef.Name); gErr == nil && got != nil {
			podDoc = *got
		}
		containers := resolveLogContainersForPod(podDoc, "", true)
		var combined bytes.Buffer
		for _, cName := range containers {
			opts := engine.LogOptions{
				Container:     cName,
				TailLines:     tailLines,
				SinceSeconds:  cmd.sinceSeconds,
				Previous:      cmd.previous,
				Timestamps:    cmd.timestamps,
				AllContainers: true,
			}
			rc, pErr := reader.PodLogs(ctx, podRef.Namespace, podRef.Name, cName, opts)
			if pErr != nil || rc == nil {
				continue
			}
			chunk, rErr := readLimitedAndClose(rc)
			if rErr != nil {
				continue
			}
			cLabel := nonEmptyContainerLabel(cName)
			for _, line := range strings.Split(strings.ReplaceAll(string(chunk), "\r\n", "\n"), "\n") {
				if strings.TrimSpace(line) == "" {
					continue
				}
				fmt.Fprintf(&combined, "[%s/%s] %s\n", podRef.Name, cLabel, line)
			}
		}
		rawBytes := combined.Bytes()
		rep, _, parseErr := signals.ExtractLogMetrics(bytes.NewReader(rawBytes), o.deps.Scrubber, podRef, 5.0)
		if parseErr != nil {
			return nil, parseErr
		}
		view := engine.FormatLogAnomalyView(rep, engine.TierLocalFast, tier0Mode, nil)
		view.Narrative = buildScrubbedLogTail(rawBytes, o.deps.Scrubber, int(tailLines))
		o.updateWorkspace(view, &podRef)
		return view, nil
	}

	container := strings.TrimSpace(cmd.container)
	if container == "" {
		if podDoc, gErr := reader.Get(ctx, engine.GVRPods, podRef.Namespace, podRef.Name); gErr == nil && podDoc != nil {
			container = signals.PickTargetContainer(*podDoc)
		}
	}

	opts := engine.LogOptions{
		Container:    container,
		TailLines:    tailLines,
		SinceSeconds: cmd.sinceSeconds,
		Previous:     cmd.previous,
		Timestamps:   cmd.timestamps,
	}
	rc, err := reader.PodLogs(ctx, podRef.Namespace, podRef.Name, container, opts)
	if err != nil {
		return nil, err
	}
	if rc == nil {
		return nil, fmt.Errorf("pod %s/%s returned empty log stream", podRef.Namespace, podRef.Name)
	}
	rawBytes, readErr := readLimitedAndClose(rc)
	if readErr != nil {
		return nil, readErr
	}

	rep, _, parseErr := signals.ExtractLogMetrics(bytes.NewReader(rawBytes), o.deps.Scrubber, podRef, 5.0)
	if parseErr != nil {
		return nil, parseErr
	}

	view := engine.FormatLogAnomalyView(rep, engine.TierLocalFast, tier0Mode, nil)
	view.Narrative = buildScrubbedLogTail(rawBytes, o.deps.Scrubber, int(tailLines))
	if cmd.follow {
		view.Subtitle = strings.TrimSpace(view.Subtitle + " | live follow (-f)")
	}
	o.updateWorkspace(view, &podRef)
	return view, nil
}

func readLimitedAndClose(rc io.ReadCloser) ([]byte, error) {
	defer func() { _ = rc.Close() }()
	return io.ReadAll(io.LimitReader(rc, maxLogReadBytes))
}

func resolveLogTargetPod(ctx context.Context, reader engine.ClusterReader, ref engine.ResourceRef) (engine.ResourceRef, error) {
	res := strings.ToLower(strings.TrimSpace(ref.Resource))
	if res == "pods" {
		return ref, nil
	}
	switch res {
	case "deployments", "statefulsets", "daemonsets", "replicasets", "jobs":
	default:
		return engine.ResourceRef{}, fmt.Errorf("logs unsupported for resource kind %q", ref.Resource)
	}

	wDoc, err := reader.Get(ctx, gvrOf(ref), ref.Namespace, ref.Name)
	if err != nil {
		return engine.ResourceRef{}, fmt.Errorf("workload %s %s/%s not found: %w", ref.Resource, ref.Namespace, ref.Name, err)
	}
	if wDoc == nil {
		return engine.ResourceRef{}, fmt.Errorf("workload %s %s/%s not found", ref.Resource, ref.Namespace, ref.Name)
	}
	selector := workloadMatchLabels(wDoc.Raw)

	pods, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ref.Namespace})
	if err != nil {
		return engine.ResourceRef{}, err
	}
	var matched []engine.ResourceDoc
	for _, p := range pods {
		if len(selector) > 0 {
			if docLabelsMatch(p.Labels, selector) {
				matched = append(matched, p)
			}
			continue
		}
		if p.Ref.Name == ref.Name || strings.HasPrefix(p.Ref.Name, ref.Name+"-") {
			matched = append(matched, p)
		}
	}
	if len(matched) == 0 {
		return engine.ResourceRef{}, fmt.Errorf("no matching pods found for %s %s/%s", ref.Resource, ref.Namespace, ref.Name)
	}
	sortResourceDocs(matched)
	return matched[0].Ref, nil
}

func workloadMatchLabels(raw map[string]any) map[string]string {
	if raw == nil {
		return nil
	}
	spec, _ := raw["spec"].(map[string]any)
	sel, _ := spec["selector"].(map[string]any)
	ml, _ := sel["matchLabels"].(map[string]any)
	if len(ml) == 0 {
		return nil
	}
	out := make(map[string]string, len(ml))
	for k, v := range ml {
		out[k] = fmt.Sprint(v)
	}
	return out
}

func docLabelsMatch(labels, selector map[string]string) bool {
	if len(selector) == 0 {
		return false
	}
	for k, v := range selector {
		if labels[k] != v {
			return false
		}
	}
	return true
}

func buildScrubbedLogTail(raw []byte, scrubber *redact.Scrubber, tailLines int) string {
	if tailLines <= 0 {
		tailLines = maxLogTailLines
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	rawLines := strings.Split(text, "\n")
	lines := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		lines = append(lines, scrubber.ScrubText(line))
	}
	if len(lines) > tailLines {
		lines = lines[len(lines)-tailLines:]
	}
	return truncateUTF8Inclusive(strings.Join(lines, "\n"), maxLogTailBytes)
}

func truncateUTF8Inclusive(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	limit := maxBytes - len(truncationSuffix)
	if limit < 0 {
		limit = 0
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + truncationSuffix
}

// recordStartupView persists the bare verb of a successful resource-list or :dash cockpit command
// as the context's restore view. Arguments, filters, and non-list verbs are never recorded.
func (o *Orchestrator) recordStartupView(ctxName string, cmd parsedCommand, view *engine.ViewSpec) {
	if o.deps.StateStore == nil || view == nil {
		return
	}
	verb := strings.ToLower(strings.TrimSpace(cmd.verb))
	candidate := ":" + verb
	switch {
	case verb == "dash" || verb == "dashboard":
		if view.Cockpit == nil {
			return
		}
		sub := strings.ToLower(strings.TrimSpace(cmd.target))
		if sub == "" {
			sub = "sre"
		}
		candidate = ":dash " + sub
	case view.Kind == engine.ViewDynamicTable && view.SubMode == engine.ViewSubModeResourceList && view.TableMeta != nil && view.TableMeta.GVR.Valid():
	default:
		return
	}
	_ = o.deps.StateStore.SetContextView(ctxName, candidate)
}
