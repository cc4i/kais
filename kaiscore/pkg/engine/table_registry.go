package engine

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

type sortKind int

const (
	sortKindString sortKind = iota
	sortKindInt
	sortKindFloat
	sortKindDuration
	sortKindRatio
	sortKindSeverity
)

type sortValue struct {
	valid bool
	kind  sortKind
	num   int64
	flt   float64
	str   string
}

type columnRenderCtx struct {
	doc        ResourceDoc
	podMetrics map[string]PodMetrics
	nodeMetric map[string]NodeMetrics
	now        time.Time
}

type columnDef struct {
	Name         string
	Key          string
	Align        string
	Default      bool
	Wide         bool
	Fixed        bool
	NeedsMetrics bool
	SortKind     sortKind
	Extract      func(ctx columnRenderCtx) (display string, sv sortValue)
}

type resourceViewDef struct {
	DefaultSort SortSpec
	Columns     []columnDef
	RowSeverity func(doc ResourceDoc) Severity
}

type resolvedColumn struct {
	option ColumnOption
	def    columnDef
}

func isSecretGVR(gvr GVR) bool {
	res := strings.ToLower(strings.TrimSpace(gvr.Resource))
	grp := strings.ToLower(strings.TrimSpace(gvr.Group))
	return (res == "secrets" || res == "secret") && grp == ""
}

func gvrRegistryKey(gvr GVR) string {
	g := strings.ToLower(strings.TrimSpace(gvr.Group))
	r := strings.ToLower(strings.TrimSpace(gvr.Resource))
	if g == "" {
		return r
	}
	return g + "/" + r
}

func colNS() columnDef {
	return columnDef{
		Name:     "NAMESPACE",
		Key:      "namespace",
		Default:  true,
		SortKind: sortKindString,
		Extract: func(ctx columnRenderCtx) (string, sortValue) {
			v := nonEmptyDash(ctx.doc.Ref.Namespace)
			return v, stringSortVal(v)
		},
	}
}

func colName() columnDef {
	return columnDef{
		Name:     "NAME",
		Key:      "name",
		Default:  true,
		Fixed:    true,
		SortKind: sortKindString,
		Extract: func(ctx columnRenderCtx) (string, sortValue) {
			v := nonEmptyDash(ctx.doc.Ref.Name)
			return v, stringSortVal(v)
		},
	}
}

func colAge() columnDef {
	return columnDef{
		Name:     "AGE",
		Key:      "age",
		Align:    "right",
		Default:  true,
		SortKind: sortKindDuration,
		Extract: func(ctx columnRenderCtx) (string, sortValue) {
			disp, ns, ok := formatAgeSince(EffectiveCreatedAt(ctx.doc), ctx.now)
			return disp, durationSortVal(ns, ok)
		},
	}
}

func strCol(name, key string, inDefault, inWide bool, fn func(ResourceDoc) string) columnDef {
	return columnDef{
		Name:     name,
		Key:      key,
		Default:  inDefault,
		Wide:     inWide,
		SortKind: sortKindString,
		Extract: func(ctx columnRenderCtx) (string, sortValue) {
			v := nonEmptyDash(fn(ctx.doc))
			return v, stringSortVal(v)
		},
	}
}

func intCol(name, key string, inDefault, inWide bool, fn func(ResourceDoc) (int64, bool)) columnDef {
	return columnDef{
		Name:     name,
		Key:      key,
		Align:    "right",
		Default:  inDefault,
		Wide:     inWide,
		SortKind: sortKindInt,
		Extract: func(ctx columnRenderCtx) (string, sortValue) {
			v, ok := fn(ctx.doc)
			if !ok {
				return "-", sortValue{}
			}
			return strconv.FormatInt(v, 10), sortValue{valid: true, kind: sortKindInt, num: v}
		},
	}
}

func stringSortVal(s string) sortValue {
	if s == "" || s == "-" {
		return sortValue{}
	}
	return sortValue{valid: true, kind: sortKindString, str: strings.ToLower(s)}
}

func durationSortVal(ns int64, ok bool) sortValue {
	if !ok {
		return sortValue{}
	}
	return sortValue{valid: true, kind: sortKindDuration, num: ns}
}

func floatSortVal(v float64, ok bool) sortValue {
	if !ok {
		return sortValue{}
	}
	return sortValue{valid: true, kind: sortKindFloat, flt: v}
}

func ratioSortVal(num, denom int64, disp string) sortValue {
	if disp == "" || disp == "-" {
		return sortValue{}
	}
	pct := float64(num)
	if denom > 0 {
		pct = float64(num) / float64(denom)
	}
	return sortValue{valid: true, kind: sortKindRatio, num: num, flt: pct, str: disp}
}

func compareSortValues(a, b sortValue, asc bool) int {
	if !a.valid && !b.valid {
		return 0
	}
	// Missing / "-" values ALWAYS sort last regardless of ascending or descending direction.
	if !a.valid {
		return 1
	}
	if !b.valid {
		return -1
	}
	var cmp int
	switch a.kind {
	case sortKindInt, sortKindDuration, sortKindSeverity:
		switch {
		case a.num < b.num:
			cmp = -1
		case a.num > b.num:
			cmp = 1
		}
	case sortKindFloat, sortKindRatio:
		switch {
		case a.flt < b.flt:
			cmp = -1
		case a.flt > b.flt:
			cmp = 1
		default:
			if a.num < b.num {
				cmp = -1
			} else if a.num > b.num {
				cmp = 1
			}
		}
	default:
		switch {
		case a.str < b.str:
			cmp = -1
		case a.str > b.str:
			cmp = 1
		}
	}
	if !asc {
		cmp = -cmp
	}
	return cmp
}

// ParseSortSpec parses "COL[:asc|:desc]" into a typed SortSpec (defaulting to ascending).
func ParseSortSpec(spec string) SortSpec {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return SortSpec{Column: "NAME", Ascending: true}
	}
	col, dir, hasDir := strings.Cut(trimmed, ":")
	asc := true
	if hasDir {
		d := strings.ToLower(strings.TrimSpace(dir))
		asc = d != "desc" && d != "d"
	}
	return SortSpec{Column: strings.TrimSpace(col), Ascending: asc}
}

var viewRegistry = map[string]resourceViewDef{
	"pods":                                 podsViewDef(),
	"nodes":                                nodesViewDef(),
	"apps/deployments":                     deploymentsViewDef(),
	"apps/statefulsets":                    statefulSetsViewDef(),
	"apps/daemonsets":                      daemonSetsViewDef(),
	"apps/replicasets":                     replicaSetsViewDef(),
	"batch/jobs":                           jobsViewDef(),
	"batch/cronjobs":                       cronJobsViewDef(),
	"services":                             servicesViewDef(),
	"networking.k8s.io/ingresses":          ingressesViewDef(),
	"discovery.k8s.io/endpointslices":      endpointSlicesViewDef(),
	"networking.k8s.io/networkpolicies":    networkPoliciesViewDef(),
	"events":                               eventsViewDef(),
	"configmaps":                           configMapsViewDef(),
	"secrets":                              secretsViewDef(),
	"persistentvolumeclaims":               pvcViewDef(),
	"persistentvolumes":                    pvViewDef(),
	"autoscaling/horizontalpodautoscalers": hpaViewDef(),
	"policy/poddisruptionbudgets":          pdbViewDef(),
	"namespaces":                           namespacesViewDef(),
	"apiextensions.k8s.io/customresourcedefinitions": crdViewDef(),
	"gateway.networking.k8s.io/gateways":             gatewaysViewDef(),
	"gateway.networking.k8s.io/gatewayclasses":       gatewayClassesViewDef(),
	"gateway.networking.k8s.io/httproutes":           gatewayRouteViewDef(),
	"gateway.networking.k8s.io/grpcroutes":           gatewayRouteViewDef(),
	"gateway.networking.k8s.io/referencegrants":      referenceGrantsViewDef(),
	"networking.gke.io/fqdnnetworkpolicies":          fqdnNetworkPoliciesViewDef(),
	"networking.gke.io/networkloggings":              networkLoggingsViewDef(),
	"networking.gke.io/servicenetworkendpointgroups": serviceNetworkEndpointGroupsViewDef(),
	"resource.k8s.io/resourceclaims":                 resourceClaimsViewDef(),
	"resource.k8s.io/resourceslices":                 resourceSlicesViewDef(),
	"resource.k8s.io/deviceclasses":                  deviceClassesViewDef(),
	"kueue.x-k8s.io/clusterqueues":                   clusterQueuesViewDef(),
	"kueue.x-k8s.io/localqueues":                     localQueuesViewDef(),
	"kueue.x-k8s.io/workloads":                       kueueWorkloadsViewDef(),
	"autoscaling.x-k8s.io/provisioningrequests":      provisioningRequestsViewDef(),
	"jobset.x-k8s.io/jobsets":                        jobSetsViewDef(),
	"leaderworkerset.x-k8s.io/leaderworkersets":      leaderWorkerSetsViewDef(),
	"inference.networking.k8s.io/inferencepools":     inferencePoolsViewDef(),
	"inference.networking.x-k8s.io/inferencepools":   inferencePoolsViewDef(),
	"inference.networking.x-k8s.io/inferencemodels":  inferenceModelsViewDef(),
}

func lookupViewDef(gvr GVR) resourceViewDef {
	if def, ok := viewRegistry[gvrRegistryKey(gvr)]; ok {
		return def
	}
	// Match core resource names when caller omitted group (e.g., GVR{Resource: "deployments"})
	if def, ok := viewRegistry[strings.ToLower(strings.TrimSpace(gvr.Resource))]; ok {
		return def
	}
	return genericViewDef()
}

// ResolveTableColumns returns resolved active ColumnOptions for the given GVR, scope, wide flag, and explicit specs.
func ResolveTableColumns(gvr GVR, allNS, wide bool, explicit []string) ([]ColumnOption, []string) {
	resolved, warnings := resolveResourceColumns(gvr, allNS, wide, explicit)
	out := make([]ColumnOption, len(resolved))
	for i, rc := range resolved {
		out[i] = rc.option
	}
	return out, warnings
}

// ViewNeedsMetrics reports whether any resolved active column requires MetricsSnapshot data.
func ViewNeedsMetrics(gvr GVR, allNS, wide bool, customCols []string) bool {
	resolved, _ := resolveResourceColumns(gvr, allNS, wide, customCols)
	for _, col := range resolved {
		if col.option.NeedsMetrics {
			return true
		}
	}
	return false
}

func resolveResourceColumns(gvr GVR, allNS, wide bool, explicit []string) (active []resolvedColumn, warnings []string) {
	vdef := lookupViewDef(gvr)
	clusterScoped := IsClusterScopedGVR(gvr)
	secret := isSecretGVR(gvr)

	findBuiltIn := func(token string) (columnDef, bool) {
		norm := strings.ToLower(strings.TrimSpace(token))
		for _, c := range vdef.Columns {
			if strings.ToLower(c.Name) == norm || strings.ToLower(c.Key) == norm {
				return c, true
			}
		}
		return columnDef{}, false
	}

	var activeList []resolvedColumn
	seen := make(map[string]bool)

	if len(explicit) == 0 {
		for _, c := range vdef.Columns {
			if c.Key == "namespace" && (!allNS || clusterScoped) {
				continue
			}
			if c.Default || (wide && c.Wide) {
				opt := ColumnOption{
					Name:         c.Name,
					Key:          c.Key,
					Align:        c.Align,
					Visible:      true,
					Fixed:        c.Fixed,
					NeedsMetrics: c.NeedsMetrics,
				}
				activeList = append(activeList, resolvedColumn{option: opt, def: c})
				seen[strings.ToLower(c.Key)] = true
			}
		}
		return activeList, nil
	}

	for _, spec := range explicit {
		trimmed := strings.TrimSpace(spec)
		if trimmed == "" {
			continue
		}
		if strings.Contains(trimmed, ":") {
			hdr, path, err := ParseCustomColumnSpec(trimmed)
			if err != nil {
				warnings = append(warnings, sanitizeInlineField(err.Error()))
				continue
			}
			if secret && !IsAllowedSecretPath(path) {
				warnings = append(warnings, fmt.Sprintf("skipped disallowed Secret custom column %q", sanitizeInlineField(hdr)))
				continue
			}
			key := strings.ToLower(hdr)
			if seen[key] {
				continue
			}
			seen[key] = true
			capturedPath := path
			cdef := columnDef{
				Name:     hdr,
				Key:      key,
				SortKind: sortKindString,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					v := nonEmptyDash(EvalFieldPath(ctx.doc, capturedPath))
					return v, stringSortVal(v)
				},
			}
			opt := ColumnOption{
				Name:       hdr,
				Key:        key,
				Visible:    true,
				CustomSpec: sanitizeInlineField(trimmed),
			}
			activeList = append(activeList, resolvedColumn{option: opt, def: cdef})
			continue
		}
		if c, ok := findBuiltIn(trimmed); ok {
			if c.Key == "namespace" && clusterScoped {
				continue
			}
			if seen[strings.ToLower(c.Key)] {
				continue
			}
			seen[strings.ToLower(c.Key)] = true
			opt := ColumnOption{
				Name:         c.Name,
				Key:          c.Key,
				Align:        c.Align,
				Visible:      true,
				Fixed:        c.Fixed,
				NeedsMetrics: c.NeedsMetrics,
			}
			activeList = append(activeList, resolvedColumn{option: opt, def: c})
		}
	}

	if wide {
		for _, c := range vdef.Columns {
			if c.Wide && !seen[strings.ToLower(c.Key)] {
				if c.Key == "namespace" && clusterScoped {
					continue
				}
				seen[strings.ToLower(c.Key)] = true
				opt := ColumnOption{
					Name:         c.Name,
					Key:          c.Key,
					Align:        c.Align,
					Visible:      true,
					Fixed:        c.Fixed,
					NeedsMetrics: c.NeedsMetrics,
				}
				activeList = append(activeList, resolvedColumn{option: opt, def: c})
			}
		}
	}

	// Ensure non-empty column set if every requested custom column was invalid/blocked.
	if len(activeList) == 0 {
		fallback, w := resolveResourceColumns(gvr, allNS, wide, nil)
		return fallback, append(warnings, w...)
	}
	return activeList, warnings
}

func buildAvailableOptions(vdef resourceViewDef, active []resolvedColumn, clusterScoped bool) []ColumnOption {
	activeByKey := make(map[string]int, len(active))
	out := make([]ColumnOption, 0, len(vdef.Columns)+len(active))
	for i, rc := range active {
		k := strings.ToLower(rc.option.Key)
		activeByKey[k] = i
		opt := rc.option
		opt.Visible = true
		out = append(out, opt)
	}
	for _, c := range vdef.Columns {
		if c.Key == "namespace" && clusterScoped {
			continue
		}
		k := strings.ToLower(c.Key)
		if _, exists := activeByKey[k]; exists {
			continue
		}
		out = append(out, ColumnOption{
			Name:         c.Name,
			Key:          c.Key,
			Align:        c.Align,
			Visible:      false,
			Fixed:        c.Fixed,
			NeedsMetrics: c.NeedsMetrics,
		})
	}
	return out
}

func resolveActiveSort(vdef resourceViewDef, active []resolvedColumn, requested *SortSpec) (sortIdx int, sortDef *columnDef, spec SortSpec) {
	target := vdef.DefaultSort
	if target.Column == "" {
		target = SortSpec{Column: "NAME", Ascending: true}
	}
	if requested != nil && strings.TrimSpace(requested.Column) != "" {
		target = *requested
	}
	norm := strings.ToLower(strings.TrimSpace(target.Column))
	for i, rc := range active {
		if strings.ToLower(rc.def.Name) == norm || strings.ToLower(rc.def.Key) == norm {
			return i, &active[i].def, SortSpec{Column: rc.def.Name, Ascending: target.Ascending}
		}
	}
	for i := range vdef.Columns {
		c := &vdef.Columns[i]
		if strings.ToLower(c.Name) == norm || strings.ToLower(c.Key) == norm {
			return -1, c, SortSpec{Column: c.Name, Ascending: target.Ascending}
		}
	}
	if len(active) > 0 {
		return 0, &active[0].def, SortSpec{Column: active[0].def.Name, Ascending: target.Ascending}
	}
	return -1, nil, target
}

func nonEmptyDash(s string) string {
	t := strings.TrimSpace(s)
	if t == "" {
		return "-"
	}
	return t
}

func joinLabelsMap(labels map[string]string) string {
	if len(labels) == 0 {
		return "-"
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%s", k, labels[k]))
	}
	return strings.Join(parts, ",")
}

func joinRawStringMap(m any) string {
	mm, ok := m.(map[string]any)
	if !ok || len(mm) == 0 {
		return "-"
	}
	keys := make([]string, 0, len(mm))
	for k := range mm {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%v", k, mm[k]))
	}
	return strings.Join(parts, ",")
}

func containerImages(containers []any) string {
	if len(containers) == 0 {
		return "-"
	}
	imgs := make([]string, 0, len(containers))
	for _, c := range containers {
		cm, ok := c.(map[string]any)
		if !ok {
			continue
		}
		if img := stringAt(cm, "image"); img != "" {
			imgs = append(imgs, img)
		}
	}
	if len(imgs) == 0 {
		return "-"
	}
	return strings.Join(imgs, ",")
}

func abbreviateAccessMode(mode string) string {
	switch mode {
	case "ReadWriteOnce":
		return "RWO"
	case "ReadOnlyMany":
		return "ROX"
	case "ReadWriteMany":
		return "RWX"
	case "ReadWriteOncePod":
		return "RWOP"
	default:
		return mode
	}
}

func joinAccessModes(raw any) string {
	sl, ok := raw.([]any)
	if !ok || len(sl) == 0 {
		return "-"
	}
	modes := make([]string, 0, len(sl))
	for _, item := range sl {
		if s, ok := item.(string); ok && s != "" {
			modes = append(modes, abbreviateAccessMode(s))
		}
	}
	if len(modes) == 0 {
		return "-"
	}
	return strings.Join(modes, ",")
}

func podUsageTotals(pm PodMetrics) (cpuMilli, memBytes int64) {
	if pm.CPUMilli > 0 || pm.MemoryBytes > 0 || len(pm.Containers) == 0 {
		return pm.CPUMilli, pm.MemoryBytes
	}
	for _, c := range pm.Containers {
		cpuMilli += c.CPUMilli
		memBytes += c.MemoryBytes
	}
	return cpuMilli, memBytes
}

func podResourceSum(d ResourceDoc, section, resName string) (total int64, ok bool) {
	containers := sliceAt(d.Raw, "spec", "containers")
	if len(containers) == 0 {
		return 0, false
	}
	hasPositive := false
	for _, c := range containers {
		cm, isMap := c.(map[string]any)
		if !isMap {
			continue
		}
		rawVal := stringAt(cm, "resources", section, resName)
		if rawVal == "" {
			continue
		}
		var parsed int64
		var valid bool
		if resName == "cpu" {
			parsed, valid = ParseQuantityMilliCPU(rawVal)
		} else {
			parsed, valid = ParseQuantityBytes(rawVal)
		}
		if valid && parsed > 0 {
			total += parsed
			hasPositive = true
		}
	}
	if !hasPositive || total <= 0 {
		return 0, false
	}
	return total, true
}

func formatPercentRatio(used, capVal int64, ok bool) (string, sortValue) {
	if !ok || capVal <= 0 {
		return "-", sortValue{}
	}
	pct := (float64(used) * 100.0) / float64(capVal)
	return fmt.Sprintf("%d%%", int64(math.Round(pct))), floatSortVal(pct, true)
}

func parseTimeString(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return time.Time{}
}

// --- 29 Built-In Resource View Definitions (21 Core + 5 Gateway API + 3 GKE DPv2) + Generic CRD ---

func podsViewDef() resourceViewDef {
	podReady := func(d ResourceDoc) (int64, int64, string) {
		statuses := sliceAt(d.Raw, "status", "containerStatuses")
		total := len(sliceAt(d.Raw, "spec", "containers"))
		if len(statuses) > total {
			total = len(statuses)
		}
		ready := int64(0)
		for _, s := range statuses {
			sm, ok := s.(map[string]any)
			if !ok {
				continue
			}
			if b, ok := sm["ready"].(bool); ok && b {
				ready++
			}
		}
		return ready, int64(total), fmt.Sprintf("%d/%d", ready, total)
	}
	podRestarts := func(d ResourceDoc) (int64, bool) {
		statuses := sliceAt(d.Raw, "status", "containerStatuses")
		var sum int64
		for _, s := range statuses {
			sm, ok := s.(map[string]any)
			if !ok {
				continue
			}
			if n, ok := toInt64(sm["restartCount"]); ok {
				sum += n
			}
		}
		return sum, true
	}
	podStatus := func(d ResourceDoc) string {
		statuses := sliceAt(d.Raw, "status", "containerStatuses")
		reason := ""
		for _, s := range statuses {
			sm, ok := s.(map[string]any)
			if !ok {
				continue
			}
			if r := stringAt(sm, "state", "waiting", "reason"); r != "" {
				reason = r
				break
			}
			if r := stringAt(sm, "state", "terminated", "reason"); r != "" {
				reason = r
				break
			}
		}
		switch {
		case stringAt(d.Raw, "metadata", "deletionTimestamp") != "":
			return "Terminating"
		case reason != "":
			return reason
		case stringAt(d.Raw, "status", "reason") != "":
			return stringAt(d.Raw, "status", "reason")
		case stringAt(d.Raw, "status", "phase") != "":
			return stringAt(d.Raw, "status", "phase")
		default:
			return "Unknown"
		}
	}
	podMetricPct := func(name, key string, inWide bool, section, resName string) columnDef {
		return columnDef{
			Name: name, Key: key, Align: "right", Wide: inWide, NeedsMetrics: true, SortKind: sortKindFloat,
			Extract: func(ctx columnRenderCtx) (string, sortValue) {
				pm, ok := ctx.podMetrics[ctx.doc.Ref.FQN()]
				if !ok {
					return "-", sortValue{}
				}
				cpu, mem := podUsageTotals(pm)
				used := mem
				if resName == "cpu" {
					used = cpu
				}
				denom, valid := podResourceSum(ctx.doc, section, resName)
				return formatPercentRatio(used, denom, valid)
			},
		}
	}

	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			{
				Name: "READY", Key: "ready", Default: true, SortKind: sortKindRatio,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					r, tot, disp := podReady(ctx.doc)
					return disp, ratioSortVal(r, tot, disp)
				},
			},
			strCol("STATUS", "status", true, false, podStatus),
			intCol("RESTARTS", "restarts", true, false, podRestarts),
			{
				Name: "CPU", Key: "cpu", Align: "right", Default: true, NeedsMetrics: true, SortKind: sortKindInt,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					pm, ok := ctx.podMetrics[ctx.doc.Ref.FQN()]
					if !ok {
						return "-", sortValue{}
					}
					cpu, _ := podUsageTotals(pm)
					return formatMilliCPU(cpu, true), sortValue{valid: true, kind: sortKindInt, num: cpu}
				},
			},
			{
				Name: "MEM", Key: "mem", Align: "right", Default: true, NeedsMetrics: true, SortKind: sortKindInt,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					pm, ok := ctx.podMetrics[ctx.doc.Ref.FQN()]
					if !ok {
						return "-", sortValue{}
					}
					_, mem := podUsageTotals(pm)
					return formatBytesCompact(mem, true), sortValue{valid: true, kind: sortKindInt, num: mem}
				},
			},
			colAge(),
			podMetricPct("%CPU/L", "%cpu/l", true, "limits", "cpu"),
			podMetricPct("%MEM/L", "%mem/l", true, "limits", "memory"),
			strCol("IP", "ip", false, true, func(d ResourceDoc) string { return stringAt(d.Raw, "status", "podIP") }),
			strCol("NODE", "node", false, true, func(d ResourceDoc) string { return stringAt(d.Raw, "spec", "nodeName") }),
			podMetricPct("%CPU/R", "%cpu/r", false, "requests", "cpu"),
			podMetricPct("%MEM/R", "%mem/r", false, "requests", "memory"),
			strCol("QOS", "qos", false, false, func(d ResourceDoc) string { return stringAt(d.Raw, "status", "qosClass") }),
			strCol("SA", "sa", false, false, func(d ResourceDoc) string {
				if sa := stringAt(d.Raw, "spec", "serviceAccountName"); sa != "" {
					return sa
				}
				return stringAt(d.Raw, "spec", "serviceAccount")
			}),
		},
	}
}

func nodesViewDef() resourceViewDef {
	nodeStatus := func(d ResourceDoc) string {
		status := "Unknown"
		for _, c := range sliceAt(d.Raw, "status", "conditions") {
			cm, ok := c.(map[string]any)
			if !ok || stringAt(cm, "type") != "Ready" {
				continue
			}
			switch stringAt(cm, "status") {
			case "True":
				status = "Ready"
			case "False":
				status = "NotReady"
			}
		}
		if b, ok := valueAt(d.Raw, "spec", "unschedulable").(bool); ok && b {
			status += ",SchedulingDisabled"
		}
		return status
	}
	nodeRoles := func(d ResourceDoc) string {
		var roles []string
		for k := range d.Labels {
			if r, ok := strings.CutPrefix(k, "node-role.kubernetes.io/"); ok && r != "" {
				roles = append(roles, r)
			}
		}
		sort.Strings(roles)
		if len(roles) == 0 {
			return "<none>"
		}
		return strings.Join(roles, ",")
	}
	nodeInternalIP := func(d ResourceDoc) string {
		for _, a := range sliceAt(d.Raw, "status", "addresses") {
			am, ok := a.(map[string]any)
			if ok && stringAt(am, "type") == "InternalIP" {
				return stringAt(am, "address")
			}
		}
		return "-"
	}

	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colName(),
			strCol("STATUS", "status", true, false, nodeStatus),
			strCol("ROLES", "roles", true, false, nodeRoles),
			{
				Name: "CPU", Key: "cpu", Align: "right", Default: true, NeedsMetrics: true, SortKind: sortKindInt,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					nm, ok := ctx.nodeMetric[ctx.doc.Ref.Name]
					if !ok {
						return "-", sortValue{}
					}
					return formatMilliCPU(nm.CPUMilli, true), sortValue{valid: true, kind: sortKindInt, num: nm.CPUMilli}
				},
			},
			{
				Name: "MEM", Key: "mem", Align: "right", Default: true, NeedsMetrics: true, SortKind: sortKindInt,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					nm, ok := ctx.nodeMetric[ctx.doc.Ref.Name]
					if !ok {
						return "-", sortValue{}
					}
					return formatBytesCompact(nm.MemoryBytes, true), sortValue{valid: true, kind: sortKindInt, num: nm.MemoryBytes}
				},
			},
			strCol("VERSION", "version", true, false, func(d ResourceDoc) string { return stringAt(d.Raw, "status", "nodeInfo", "kubeletVersion") }),
			colAge(),
			{
				Name: "%CPU", Key: "%cpu", Align: "right", Wide: true, NeedsMetrics: true, SortKind: sortKindFloat,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					nm, ok := ctx.nodeMetric[ctx.doc.Ref.Name]
					if !ok {
						return "-", sortValue{}
					}
					alloc := nm.CPUAllocatableMilli
					if alloc <= 0 {
						alloc, _ = ParseQuantityMilliCPU(stringAt(ctx.doc.Raw, "status", "allocatable", "cpu"))
					}
					return formatPercentRatio(nm.CPUMilli, alloc, alloc > 0)
				},
			},
			{
				Name: "%MEM", Key: "%mem", Align: "right", Wide: true, NeedsMetrics: true, SortKind: sortKindFloat,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					nm, ok := ctx.nodeMetric[ctx.doc.Ref.Name]
					if !ok {
						return "-", sortValue{}
					}
					alloc := nm.MemoryAllocatableBytes
					if alloc <= 0 {
						alloc, _ = ParseQuantityBytes(stringAt(ctx.doc.Raw, "status", "allocatable", "memory"))
					}
					return formatPercentRatio(nm.MemoryBytes, alloc, alloc > 0)
				},
			},
			intCol("TAINTS", "taints", false, true, func(d ResourceDoc) (int64, bool) {
				return int64(len(sliceAt(d.Raw, "spec", "taints"))), true
			}),
			strCol("INTERNAL-IP", "internal-ip", false, true, nodeInternalIP),
			intCol("PODS", "pods", false, false, func(d ResourceDoc) (int64, bool) {
				raw := stringAt(d.Raw, "status", "allocatable", "pods")
				if raw == "" {
					return 0, false
				}
				n, err := strconv.ParseInt(raw, 10, 64)
				return n, err == nil
			}),
			strCol("OS-IMAGE", "os-image", false, false, func(d ResourceDoc) string { return stringAt(d.Raw, "status", "nodeInfo", "osImage") }),
			strCol("ARCH", "arch", false, false, func(d ResourceDoc) string { return stringAt(d.Raw, "status", "nodeInfo", "architecture") }),
		},
	}
}

func deploymentsViewDef() resourceViewDef {
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			{
				Name: "READY", Key: "ready", Default: true, SortKind: sortKindRatio,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					desired := int64(1)
					if spec, ok := ctx.doc.Raw["spec"].(map[string]any); ok {
						if v, present := spec["replicas"]; present {
							if n, ok := toInt64(v); ok {
								desired = n
							}
						}
					}
					readyN, _ := toInt64(valueAt(ctx.doc.Raw, "status", "readyReplicas"))
					disp := fmt.Sprintf("%d/%d", readyN, desired)
					return disp, ratioSortVal(readyN, desired, disp)
				},
			},
			intCol("UP-TO-DATE", "up-to-date", true, false, func(d ResourceDoc) (int64, bool) {
				n, _ := toInt64(valueAt(d.Raw, "status", "updatedReplicas"))
				return n, true
			}),
			intCol("AVAILABLE", "available", true, false, func(d ResourceDoc) (int64, bool) {
				n, _ := toInt64(valueAt(d.Raw, "status", "availableReplicas"))
				return n, true
			}),
			colAge(),
			strCol("IMAGES", "images", false, true, func(d ResourceDoc) string {
				return containerImages(sliceAt(d.Raw, "spec", "template", "spec", "containers"))
			}),
			strCol("STRATEGY", "strategy", false, true, func(d ResourceDoc) string {
				return stringAt(d.Raw, "spec", "strategy", "type")
			}),
			strCol("SELECTOR", "selector", false, false, func(d ResourceDoc) string {
				return joinRawStringMap(valueAt(d.Raw, "spec", "selector", "matchLabels"))
			}),
		},
	}
}

func statefulSetsViewDef() resourceViewDef {
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			{
				Name: "READY", Key: "ready", Default: true, SortKind: sortKindRatio,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					desired := int64(1)
					if spec, ok := ctx.doc.Raw["spec"].(map[string]any); ok {
						if v, present := spec["replicas"]; present {
							if n, ok := toInt64(v); ok {
								desired = n
							}
						}
					}
					readyN, _ := toInt64(valueAt(ctx.doc.Raw, "status", "readyReplicas"))
					disp := fmt.Sprintf("%d/%d", readyN, desired)
					return disp, ratioSortVal(readyN, desired, disp)
				},
			},
			colAge(),
			strCol("SERVICE", "service", false, true, func(d ResourceDoc) string { return stringAt(d.Raw, "spec", "serviceName") }),
			strCol("IMAGES", "images", false, true, func(d ResourceDoc) string {
				return containerImages(sliceAt(d.Raw, "spec", "template", "spec", "containers"))
			}),
			strCol("SELECTOR", "selector", false, false, func(d ResourceDoc) string {
				return joinRawStringMap(valueAt(d.Raw, "spec", "selector", "matchLabels"))
			}),
		},
	}
}

func daemonSetsViewDef() resourceViewDef {
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			intCol("DESIRED", "desired", true, false, func(d ResourceDoc) (int64, bool) {
				n, _ := toInt64(valueAt(d.Raw, "status", "desiredNumberScheduled"))
				return n, true
			}),
			intCol("CURRENT", "current", true, false, func(d ResourceDoc) (int64, bool) {
				n, _ := toInt64(valueAt(d.Raw, "status", "currentNumberScheduled"))
				return n, true
			}),
			intCol("READY", "ready", true, false, func(d ResourceDoc) (int64, bool) {
				n, _ := toInt64(valueAt(d.Raw, "status", "numberReady"))
				return n, true
			}),
			intCol("AVAILABLE", "available", true, false, func(d ResourceDoc) (int64, bool) {
				n, _ := toInt64(valueAt(d.Raw, "status", "numberAvailable"))
				return n, true
			}),
			colAge(),
			intCol("UP-TO-DATE", "up-to-date", false, true, func(d ResourceDoc) (int64, bool) {
				n, _ := toInt64(valueAt(d.Raw, "status", "updatedNumberScheduled"))
				return n, true
			}),
			strCol("NODE-SELECTOR", "node-selector", false, true, func(d ResourceDoc) string {
				return joinRawStringMap(valueAt(d.Raw, "spec", "template", "spec", "nodeSelector"))
			}),
			strCol("IMAGES", "images", false, false, func(d ResourceDoc) string {
				return containerImages(sliceAt(d.Raw, "spec", "template", "spec", "containers"))
			}),
		},
	}
}

func replicaSetsViewDef() resourceViewDef {
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			intCol("DESIRED", "desired", true, false, func(d ResourceDoc) (int64, bool) {
				if n, ok := toInt64(valueAt(d.Raw, "spec", "replicas")); ok {
					return n, true
				}
				return 0, true
			}),
			intCol("CURRENT", "current", true, false, func(d ResourceDoc) (int64, bool) {
				n, _ := toInt64(valueAt(d.Raw, "status", "replicas"))
				return n, true
			}),
			intCol("READY", "ready", true, false, func(d ResourceDoc) (int64, bool) {
				n, _ := toInt64(valueAt(d.Raw, "status", "readyReplicas"))
				return n, true
			}),
			colAge(),
			strCol("OWNER", "owner", false, true, func(d ResourceDoc) string {
				for _, ref := range d.OwnerRefs {
					if ref.Controller {
						return ref.Kind + "/" + ref.Name
					}
				}
				if len(d.OwnerRefs) > 0 {
					return d.OwnerRefs[0].Kind + "/" + d.OwnerRefs[0].Name
				}
				for _, r := range sliceAt(d.Raw, "metadata", "ownerReferences") {
					rm, ok := r.(map[string]any)
					if ok {
						return stringAt(rm, "kind") + "/" + stringAt(rm, "name")
					}
				}
				return "-"
			}),
			strCol("IMAGES", "images", false, true, func(d ResourceDoc) string {
				return containerImages(sliceAt(d.Raw, "spec", "template", "spec", "containers"))
			}),
			strCol("SELECTOR", "selector", false, false, func(d ResourceDoc) string {
				return joinRawStringMap(valueAt(d.Raw, "spec", "selector", "matchLabels"))
			}),
		},
	}
}

func jobsViewDef() resourceViewDef {
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "AGE", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("STATUS", "status", true, false, func(d ResourceDoc) string {
				for _, c := range sliceAt(d.Raw, "status", "conditions") {
					cm, ok := c.(map[string]any)
					if ok && stringAt(cm, "status") == "True" {
						return stringAt(cm, "type")
					}
				}
				if active, _ := toInt64(valueAt(d.Raw, "status", "active")); active > 0 {
					return "Running"
				}
				if failed, _ := toInt64(valueAt(d.Raw, "status", "failed")); failed > 0 {
					return "Failed"
				}
				return "-"
			}),
			{
				Name: "COMPLETIONS", Key: "completions", Default: true, SortKind: sortKindRatio,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					comp := int64(1)
					if n, ok := toInt64(valueAt(ctx.doc.Raw, "spec", "completions")); ok {
						comp = n
					}
					succ, _ := toInt64(valueAt(ctx.doc.Raw, "status", "succeeded"))
					disp := fmt.Sprintf("%d/%d", succ, comp)
					return disp, ratioSortVal(succ, comp, disp)
				},
			},
			{
				Name: "DURATION", Key: "duration", Align: "right", Default: true, SortKind: sortKindDuration,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					start := parseTimeString(stringAt(ctx.doc.Raw, "status", "startTime"))
					if start.IsZero() {
						return "-", sortValue{}
					}
					end := parseTimeString(stringAt(ctx.doc.Raw, "status", "completionTime"))
					if end.IsZero() {
						active, _ := toInt64(valueAt(ctx.doc.Raw, "status", "active"))
						if active == 0 {
							return "-", sortValue{}
						}
						end = ctx.now
						if end.IsZero() {
							end = time.Now().UTC()
						}
					}
					d := max(end.Sub(start), 0)
					return formatCompactDuration(d), durationSortVal(d.Nanoseconds(), true)
				},
			},
			colAge(),
			intCol("ACTIVE", "active", false, true, func(d ResourceDoc) (int64, bool) {
				n, _ := toInt64(valueAt(d.Raw, "status", "active"))
				return n, true
			}),
			intCol("FAILED", "failed", false, true, func(d ResourceDoc) (int64, bool) {
				n, _ := toInt64(valueAt(d.Raw, "status", "failed"))
				return n, true
			}),
			strCol("IMAGES", "images", false, true, func(d ResourceDoc) string {
				return containerImages(sliceAt(d.Raw, "spec", "template", "spec", "containers"))
			}),
		},
	}
}

func cronJobsViewDef() resourceViewDef {
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("SCHEDULE", "schedule", true, false, func(d ResourceDoc) string { return stringAt(d.Raw, "spec", "schedule") }),
			strCol("SUSPEND", "suspend", true, false, func(d ResourceDoc) string {
				if b, ok := valueAt(d.Raw, "spec", "suspend").(bool); ok {
					return strconv.FormatBool(b)
				}
				return "false"
			}),
			intCol("ACTIVE", "active", true, false, func(d ResourceDoc) (int64, bool) {
				return int64(len(sliceAt(d.Raw, "status", "active"))), true
			}),
			{
				Name: "LAST-RUN", Key: "last-run", Align: "right", Default: true, SortKind: sortKindDuration,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					ts := parseTimeString(stringAt(ctx.doc.Raw, "status", "lastScheduleTime"))
					disp, ns, ok := formatAgeSince(ts, ctx.now)
					return disp, durationSortVal(ns, ok)
				},
			},
			colAge(),
			strCol("CONCURRENCY", "concurrency", false, true, func(d ResourceDoc) string {
				return stringAt(d.Raw, "spec", "concurrencyPolicy")
			}),
			strCol("IMAGES", "images", false, true, func(d ResourceDoc) string {
				return containerImages(sliceAt(d.Raw, "spec", "jobTemplate", "spec", "template", "spec", "containers"))
			}),
		},
	}
}

func servicesViewDef() resourceViewDef {
	svcPorts := func(d ResourceDoc) string {
		var ports []string
		for _, p := range sliceAt(d.Raw, "spec", "ports") {
			pm, ok := p.(map[string]any)
			if !ok {
				continue
			}
			port, _ := toInt64(pm["port"])
			proto := stringAt(pm, "protocol")
			if proto == "" {
				proto = "TCP"
			}
			if np, ok := toInt64(pm["nodePort"]); ok && np > 0 {
				ports = append(ports, fmt.Sprintf("%d:%d/%s", port, np, proto))
			} else {
				ports = append(ports, fmt.Sprintf("%d/%s", port, proto))
			}
		}
		if len(ports) == 0 {
			return "<none>"
		}
		return strings.Join(ports, ",")
	}
	svcExternalIP := func(d ResourceDoc) string {
		var ips []string
		for _, ing := range sliceAt(d.Raw, "status", "loadBalancer", "ingress") {
			im, ok := ing.(map[string]any)
			if !ok {
				continue
			}
			if ip := stringAt(im, "ip"); ip != "" {
				ips = append(ips, ip)
			} else if h := stringAt(im, "hostname"); h != "" {
				ips = append(ips, h)
			}
		}
		for _, ext := range sliceAt(d.Raw, "spec", "externalIPs") {
			if s, ok := ext.(string); ok && s != "" {
				ips = append(ips, s)
			}
		}
		if len(ips) == 0 {
			return "<none>"
		}
		return strings.Join(ips, ",")
	}

	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("TYPE", "type", true, false, func(d ResourceDoc) string {
				if t := stringAt(d.Raw, "spec", "type"); t != "" {
					return t
				}
				return "ClusterIP"
			}),
			strCol("CLUSTER-IP", "cluster-ip", true, false, func(d ResourceDoc) string {
				if ip := stringAt(d.Raw, "spec", "clusterIP"); ip != "" {
					return ip
				}
				return "<none>"
			}),
			strCol("EXTERNAL-IP", "external-ip", true, false, svcExternalIP),
			strCol("PORTS", "ports", true, false, svcPorts),
			colAge(),
			strCol("SELECTOR", "selector", false, true, func(d ResourceDoc) string {
				return joinRawStringMap(valueAt(d.Raw, "spec", "selector"))
			}),
			strCol("SESSION-AFFINITY", "session-affinity", false, true, func(d ResourceDoc) string {
				return stringAt(d.Raw, "spec", "sessionAffinity")
			}),
		},
	}
}

func ingressesViewDef() resourceViewDef {
	ingHosts := func(d ResourceDoc) string {
		seen := make(map[string]bool)
		var hosts []string
		for _, r := range sliceAt(d.Raw, "spec", "rules") {
			rm, ok := r.(map[string]any)
			if !ok {
				continue
			}
			h := stringAt(rm, "host")
			if h == "" {
				h = "*"
			}
			if !seen[h] {
				seen[h] = true
				hosts = append(hosts, h)
			}
		}
		if len(hosts) == 0 {
			return "-"
		}
		return strings.Join(hosts, ",")
	}
	ingAddress := func(d ResourceDoc) string {
		var addrs []string
		for _, ing := range sliceAt(d.Raw, "status", "loadBalancer", "ingress") {
			im, ok := ing.(map[string]any)
			if !ok {
				continue
			}
			if ip := stringAt(im, "ip"); ip != "" {
				addrs = append(addrs, ip)
			} else if h := stringAt(im, "hostname"); h != "" {
				addrs = append(addrs, h)
			}
		}
		if len(addrs) == 0 {
			return "-"
		}
		return strings.Join(addrs, ",")
	}

	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("CLASS", "class", true, false, func(d ResourceDoc) string { return stringAt(d.Raw, "spec", "ingressClassName") }),
			strCol("HOSTS", "hosts", true, false, ingHosts),
			strCol("ADDRESS", "address", true, false, ingAddress),
			strCol("PORTS", "ports", true, false, func(d ResourceDoc) string {
				if len(sliceAt(d.Raw, "spec", "tls")) > 0 {
					return "80, 443"
				}
				if len(sliceAt(d.Raw, "spec", "rules")) > 0 || valueAt(d.Raw, "spec", "defaultBackend") != nil {
					return "80"
				}
				return "-"
			}),
			colAge(),
			strCol("TLS", "tls", false, true, func(d ResourceDoc) string {
				tls := sliceAt(d.Raw, "spec", "tls")
				if len(tls) == 0 {
					return "-"
				}
				var secrets []string
				for _, item := range tls {
					tm, ok := item.(map[string]any)
					if !ok {
						continue
					}
					if s := stringAt(tm, "secretName"); s != "" {
						secrets = append(secrets, s)
					}
				}
				if len(secrets) > 0 {
					return strings.Join(secrets, ",")
				}
				return strconv.Itoa(len(tls))
			}),
			strCol("BACKENDS", "backends", false, true, func(d ResourceDoc) string {
				var svcs []string
				for _, r := range sliceAt(d.Raw, "spec", "rules") {
					rm, ok := r.(map[string]any)
					if !ok {
						continue
					}
					for _, p := range sliceAt(rm, "http", "paths") {
						pm, ok := p.(map[string]any)
						if !ok {
							continue
						}
						if sn := stringAt(pm, "backend", "service", "name"); sn != "" {
							svcs = append(svcs, sn)
						}
					}
				}
				if len(svcs) == 0 {
					if sn := stringAt(d.Raw, "spec", "defaultBackend", "service", "name"); sn != "" {
						return sn
					}
					return "-"
				}
				return strings.Join(svcs, ",")
			}),
		},
	}
}

func endpointSlicesViewDef() resourceViewDef {
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("ADDR-TYPE", "addr-type", true, false, func(d ResourceDoc) string { return stringAt(d.Raw, "addressType") }),
			strCol("PORTS", "ports", true, false, func(d ResourceDoc) string {
				var out []string
				for _, p := range sliceAt(d.Raw, "ports") {
					pm, ok := p.(map[string]any)
					if !ok {
						continue
					}
					port, ok := toInt64(pm["port"])
					if !ok {
						continue
					}
					proto := stringAt(pm, "protocol")
					if proto == "" {
						proto = "TCP"
					}
					out = append(out, fmt.Sprintf("%d/%s", port, proto))
				}
				if len(out) == 0 {
					return "<none>"
				}
				return strings.Join(out, ",")
			}),
			strCol("ENDPOINTS", "endpoints", true, false, func(d ResourceDoc) string {
				var addrs []string
				for _, ep := range sliceAt(d.Raw, "endpoints") {
					em, ok := ep.(map[string]any)
					if !ok {
						continue
					}
					for _, a := range sliceAt(em, "addresses") {
						if s, ok := a.(string); ok && s != "" {
							addrs = append(addrs, s)
						}
					}
				}
				if len(addrs) == 0 {
					return "<none>"
				}
				return strings.Join(addrs, ",")
			}),
			colAge(),
			strCol("SERVICE", "service", false, true, func(d ResourceDoc) string {
				if d.Labels != nil && d.Labels["kubernetes.io/service-name"] != "" {
					return d.Labels["kubernetes.io/service-name"]
				}
				return stringAt(d.Raw, "metadata", "labels", "kubernetes.io/service-name")
			}),
			{
				Name: "READY/TOTAL", Key: "ready/total", Wide: true, SortKind: sortKindRatio,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					eps := sliceAt(ctx.doc.Raw, "endpoints")
					var ready, total int64
					for _, ep := range eps {
						em, ok := ep.(map[string]any)
						if !ok {
							continue
						}
						total++
						if b, ok := valueAt(em, "conditions", "ready").(bool); !ok || b {
							ready++
						}
					}
					disp := fmt.Sprintf("%d/%d", ready, total)
					return disp, ratioSortVal(ready, total, disp)
				},
			},
		},
	}
}

func networkPoliciesViewDef() resourceViewDef {
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("POD-SELECTOR", "pod-selector", true, false, func(d ResourceDoc) string {
				ps, ok := valueAt(d.Raw, "spec", "podSelector").(map[string]any)
				if !ok {
					return "-"
				}
				ml := joinRawStringMap(ps["matchLabels"])
				exprs := sliceAt(ps, "matchExpressions")
				if ml == "-" && len(exprs) == 0 {
					return "<all pods>"
				}
				if ml != "-" {
					return ml
				}
				return fmt.Sprintf("%d expr(s)", len(exprs))
			}),
			strCol("TYPES", "types", true, false, func(d ResourceDoc) string {
				var ts []string
				for _, pt := range sliceAt(d.Raw, "spec", "policyTypes") {
					if s, ok := pt.(string); ok && s != "" {
						ts = append(ts, s)
					}
				}
				if len(ts) == 0 {
					return "-"
				}
				return strings.Join(ts, ",")
			}),
			colAge(),
			intCol("INGRESS-RULES", "ingress-rules", false, true, func(d ResourceDoc) (int64, bool) {
				return int64(len(sliceAt(d.Raw, "spec", "ingress"))), true
			}),
			intCol("EGRESS-RULES", "egress-rules", false, true, func(d ResourceDoc) (int64, bool) {
				return int64(len(sliceAt(d.Raw, "spec", "egress"))), true
			}),
		},
	}
}

func eventsViewDef() resourceViewDef {
	eventLastSeen := func(d ResourceDoc) time.Time {
		for _, k := range []string{"lastTimestamp", "eventTime"} {
			if t := parseTimeString(stringAt(d.Raw, k)); !t.IsZero() {
				return t
			}
		}
		return EffectiveCreatedAt(d)
	}
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "LAST-SEEN", Ascending: true},
		RowSeverity: func(d ResourceDoc) Severity {
			if strings.EqualFold(stringAt(d.Raw, "type"), "Warning") {
				return SeverityWarning
			}
			return ""
		},
		Columns: []columnDef{
			colNS(),
			{
				Name: "LAST-SEEN", Key: "last-seen", Align: "right", Default: true, SortKind: sortKindDuration,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					disp, ns, ok := formatAgeSince(eventLastSeen(ctx.doc), ctx.now)
					return disp, durationSortVal(ns, ok)
				},
			},
			strCol("TYPE", "type", true, false, func(d ResourceDoc) string { return stringAt(d.Raw, "type") }),
			strCol("REASON", "reason", true, false, func(d ResourceDoc) string { return stringAt(d.Raw, "reason") }),
			{
				Name: "OBJECT", Key: "object", Default: true, Fixed: true, SortKind: sortKindString,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					kind := stringAt(ctx.doc.Raw, "involvedObject", "kind")
					name := stringAt(ctx.doc.Raw, "involvedObject", "name")
					var v string
					switch {
					case kind != "" && name != "":
						v = kind + "/" + name
					case name != "":
						v = name
					default:
						v = ctx.doc.Ref.Name
					}
					v = nonEmptyDash(v)
					return v, stringSortVal(v)
				},
			},
			intCol("COUNT", "count", true, false, func(d ResourceDoc) (int64, bool) {
				if n, ok := toInt64(valueAt(d.Raw, "count")); ok && n > 0 {
					return n, true
				}
				if n, ok := toInt64(valueAt(d.Raw, "series", "count")); ok && n > 0 {
					return n, true
				}
				return 1, true
			}),
			strCol("MESSAGE", "message", true, false, func(d ResourceDoc) string { return stringAt(d.Raw, "message") }),
			{
				Name: "FIRST-SEEN", Key: "first-seen", Align: "right", Wide: true, SortKind: sortKindDuration,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					ts := parseTimeString(stringAt(ctx.doc.Raw, "firstTimestamp"))
					disp, ns, ok := formatAgeSince(ts, ctx.now)
					return disp, durationSortVal(ns, ok)
				},
			},
			strCol("SOURCE", "source", false, true, func(d ResourceDoc) string {
				if s := stringAt(d.Raw, "source", "component"); s != "" {
					return s
				}
				return stringAt(d.Raw, "reportingComponent")
			}),
			strCol("SUBOBJECT", "subobject", false, true, func(d ResourceDoc) string {
				return stringAt(d.Raw, "involvedObject", "fieldPath")
			}),
		},
	}
}

func configMapsViewDef() resourceViewDef {
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			intCol("DATA", "data", true, false, func(d ResourceDoc) (int64, bool) {
				dataMap, _ := d.Raw["data"].(map[string]any)
				binMap, _ := d.Raw["binaryData"].(map[string]any)
				return int64(len(dataMap) + len(binMap)), true
			}),
			colAge(),
			strCol("IMMUTABLE", "immutable", false, true, func(d ResourceDoc) string {
				if b, ok := d.Raw["immutable"].(bool); ok {
					return strconv.FormatBool(b)
				}
				return "false"
			}),
			strCol("KEYS", "keys", false, true, func(d ResourceDoc) string {
				var keys []string
				if dataMap, ok := d.Raw["data"].(map[string]any); ok {
					for k := range dataMap {
						keys = append(keys, k)
					}
				}
				if binMap, ok := d.Raw["binaryData"].(map[string]any); ok {
					for k := range binMap {
						keys = append(keys, k)
					}
				}
				if len(keys) == 0 {
					return "-"
				}
				slices.Sort(keys)
				return strings.Join(keys, ",")
			}),
		},
	}
}

func secretsViewDef() resourceViewDef {
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("TYPE", "type", true, false, func(d ResourceDoc) string { return stringAt(d.Raw, "type") }),
			// DATA reports integer key count only; Secret key names and values are never exposed.
			intCol("DATA", "data", true, false, func(d ResourceDoc) (int64, bool) {
				dataMap, _ := d.Raw["data"].(map[string]any)
				strMap, _ := d.Raw["stringData"].(map[string]any)
				return int64(len(dataMap) + len(strMap)), true
			}),
			colAge(),
			strCol("IMMUTABLE", "immutable", false, true, func(d ResourceDoc) string {
				if b, ok := d.Raw["immutable"].(bool); ok {
					return strconv.FormatBool(b)
				}
				return "false"
			}),
		},
	}
}

func pvcViewDef() resourceViewDef {
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("STATUS", "status", true, false, func(d ResourceDoc) string { return stringAt(d.Raw, "status", "phase") }),
			strCol("VOLUME", "volume", true, false, func(d ResourceDoc) string { return stringAt(d.Raw, "spec", "volumeName") }),
			{
				Name: "CAPACITY", Key: "capacity", Align: "right", Default: true, SortKind: sortKindInt,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					capStr := stringAt(ctx.doc.Raw, "status", "capacity", "storage")
					if capStr == "" {
						capStr = stringAt(ctx.doc.Raw, "spec", "resources", "requests", "storage")
					}
					if capStr == "" {
						return "-", sortValue{}
					}
					bytes, ok := ParseQuantityBytes(capStr)
					return capStr, sortValue{valid: ok, kind: sortKindInt, num: bytes}
				},
			},
			strCol("STORAGECLASS", "storageclass", true, false, func(d ResourceDoc) string { return stringAt(d.Raw, "spec", "storageClassName") }),
			colAge(),
			strCol("ACCESS-MODES", "access-modes", false, true, func(d ResourceDoc) string {
				return joinAccessModes(valueAt(d.Raw, "spec", "accessModes"))
			}),
			strCol("VOLUME-MODE", "volume-mode", false, true, func(d ResourceDoc) string { return stringAt(d.Raw, "spec", "volumeMode") }),
		},
	}
}

func pvViewDef() resourceViewDef {
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colName(),
			{
				Name: "CAPACITY", Key: "capacity", Align: "right", Default: true, SortKind: sortKindInt,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					capStr := stringAt(ctx.doc.Raw, "spec", "capacity", "storage")
					if capStr == "" {
						return "-", sortValue{}
					}
					bytes, ok := ParseQuantityBytes(capStr)
					return capStr, sortValue{valid: ok, kind: sortKindInt, num: bytes}
				},
			},
			strCol("ACCESS", "access", true, false, func(d ResourceDoc) string {
				return joinAccessModes(valueAt(d.Raw, "spec", "accessModes"))
			}),
			strCol("RECLAIM", "reclaim", true, false, func(d ResourceDoc) string {
				return stringAt(d.Raw, "spec", "persistentVolumeReclaimPolicy")
			}),
			strCol("STATUS", "status", true, false, func(d ResourceDoc) string { return stringAt(d.Raw, "status", "phase") }),
			strCol("CLAIM", "claim", true, false, func(d ResourceDoc) string {
				ns := stringAt(d.Raw, "spec", "claimRef", "namespace")
				name := stringAt(d.Raw, "spec", "claimRef", "name")
				if ns != "" && name != "" {
					return ns + "/" + name
				}
				return name
			}),
			colAge(),
			strCol("STORAGECLASS", "storageclass", false, true, func(d ResourceDoc) string { return stringAt(d.Raw, "spec", "storageClassName") }),
			strCol("REASON", "reason", false, true, func(d ResourceDoc) string { return stringAt(d.Raw, "status", "reason") }),
			strCol("VOLUME-MODE", "volume-mode", false, true, func(d ResourceDoc) string { return stringAt(d.Raw, "spec", "volumeMode") }),
		},
	}
}

func hpaViewDef() resourceViewDef {
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		RowSeverity: func(d ResourceDoc) Severity {
			cur, okCur := toInt64(valueAt(d.Raw, "status", "currentReplicas"))
			maxRep, okMax := toInt64(valueAt(d.Raw, "spec", "maxReplicas"))
			if okCur && okMax && maxRep > 0 && cur >= maxRep {
				return SeverityWarning
			}
			return ""
		},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("REFERENCE", "reference", true, false, func(d ResourceDoc) string {
				k := stringAt(d.Raw, "spec", "scaleTargetRef", "kind")
				n := stringAt(d.Raw, "spec", "scaleTargetRef", "name")
				if k != "" && n != "" {
					return k + "/" + n
				}
				return n
			}),
			strCol("TARGETS", "targets", true, false, func(d ResourceDoc) string {
				cur := sliceAt(d.Raw, "status", "currentMetrics")
				specs := sliceAt(d.Raw, "spec", "metrics")
				if len(cur) == 0 && len(specs) == 0 {
					return "-"
				}
				return fmt.Sprintf("%d/%d metric(s)", len(cur), len(specs))
			}),
			strCol("MIN/MAX", "min/max", true, false, func(d ResourceDoc) string {
				minRep := int64(1)
				if n, ok := toInt64(valueAt(d.Raw, "spec", "minReplicas")); ok {
					minRep = n
				}
				maxRep, okMax := toInt64(valueAt(d.Raw, "spec", "maxReplicas"))
				if !okMax {
					return "-"
				}
				return fmt.Sprintf("%d/%d", minRep, maxRep)
			}),
			intCol("REPLICAS", "replicas", true, false, func(d ResourceDoc) (int64, bool) {
				n, ok := toInt64(valueAt(d.Raw, "status", "currentReplicas"))
				return n, ok
			}),
			colAge(),
			strCol("CONDITIONS", "conditions", false, true, func(d ResourceDoc) string {
				var active []string
				for _, c := range sliceAt(d.Raw, "status", "conditions") {
					cm, ok := c.(map[string]any)
					if ok && stringAt(cm, "status") == "True" {
						active = append(active, stringAt(cm, "type"))
					}
				}
				if len(active) == 0 {
					return "-"
				}
				return strings.Join(active, ",")
			}),
		},
	}
}

func pdbViewDef() resourceViewDef {
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			{
				Name: "MIN-AVAIL", Key: "min-avail", Align: "right", Default: true, SortKind: sortKindString,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					v := nonEmptyDash(stringAt(ctx.doc.Raw, "spec", "minAvailable"))
					return v, stringSortVal(v)
				},
			},
			{
				Name: "MAX-UNAVAIL", Key: "max-unavail", Align: "right", Default: true, SortKind: sortKindString,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					v := nonEmptyDash(stringAt(ctx.doc.Raw, "spec", "maxUnavailable"))
					return v, stringSortVal(v)
				},
			},
			intCol("ALLOWED", "allowed", true, false, func(d ResourceDoc) (int64, bool) {
				return toInt64(valueAt(d.Raw, "status", "disruptionsAllowed"))
			}),
			intCol("HEALTHY", "healthy", true, false, func(d ResourceDoc) (int64, bool) {
				return toInt64(valueAt(d.Raw, "status", "currentHealthy"))
			}),
			colAge(),
			intCol("EXPECTED", "expected", false, true, func(d ResourceDoc) (int64, bool) {
				return toInt64(valueAt(d.Raw, "status", "expectedPods"))
			}),
			strCol("SELECTOR", "selector", false, true, func(d ResourceDoc) string {
				return joinRawStringMap(valueAt(d.Raw, "spec", "selector", "matchLabels"))
			}),
		},
	}
}

func namespacesViewDef() resourceViewDef {
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colName(),
			strCol("STATUS", "status", true, false, func(d ResourceDoc) string { return stringAt(d.Raw, "status", "phase") }),
			colAge(),
			strCol("LABELS", "labels", false, true, func(d ResourceDoc) string { return joinLabelsMap(d.Labels) }),
		},
	}
}

func crdViewDef() resourceViewDef {
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colName(),
			strCol("GROUP", "group", true, false, func(d ResourceDoc) string { return stringAt(d.Raw, "spec", "group") }),
			strCol("KIND", "kind", true, false, func(d ResourceDoc) string { return stringAt(d.Raw, "spec", "names", "kind") }),
			strCol("SCOPE", "scope", true, false, func(d ResourceDoc) string { return stringAt(d.Raw, "spec", "scope") }),
			colAge(),
			strCol("VERSIONS", "versions", false, true, func(d ResourceDoc) string {
				var vers []string
				for _, v := range sliceAt(d.Raw, "spec", "versions") {
					vm, ok := v.(map[string]any)
					if ok && stringAt(vm, "name") != "" {
						vers = append(vers, stringAt(vm, "name"))
					}
				}
				if len(vers) == 0 {
					return "-"
				}
				return strings.Join(vers, ",")
			}),
			strCol("SHORTNAMES", "shortnames", false, true, func(d ResourceDoc) string {
				var sn []string
				for _, s := range sliceAt(d.Raw, "spec", "names", "shortNames") {
					if str, ok := s.(string); ok && str != "" {
						sn = append(sn, str)
					}
				}
				if len(sn) == 0 {
					return "-"
				}
				return strings.Join(sn, ",")
			}),
		},
	}
}

func genericViewDef() resourceViewDef {
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("KIND", "kind", true, false, func(d ResourceDoc) string { return d.Kind }),
			strCol("STATUS", "status", true, false, func(d ResourceDoc) string {
				for _, c := range sliceAt(d.Raw, "status", "conditions") {
					cm, ok := c.(map[string]any)
					if !ok || stringAt(cm, "type") != "Ready" {
						continue
					}
					switch stringAt(cm, "status") {
					case "True":
						return "Ready"
					case "False":
						return "NotReady"
					default:
						return "Unknown"
					}
				}
				if phase := stringAt(d.Raw, "status", "phase"); phase != "" {
					return phase
				}
				if st := stringAt(d.Raw, "status", "state"); st != "" {
					return st
				}
				return "-"
			}),
			colAge(),
		},
	}
}

func strictStringAt(m map[string]any, path ...string) string {
	s, _ := valueAt(m, path...).(string)
	return s
}

func strictSliceAt(m map[string]any, path ...string) ([]any, bool) {
	s, ok := valueAt(m, path...).([]any)
	return s, ok
}

func appendUnique(dst []string, seen map[string]bool, val string) []string {
	if val == "" || seen[val] {
		return dst
	}
	seen[val] = true
	return append(dst, val)
}

func joinUniqueOrDash(items []string) string {
	if len(items) == 0 {
		return "-"
	}
	return strings.Join(items, ",")
}

func strictConditionStatus(condsRaw any, condType string) string {
	conds, ok := condsRaw.([]any)
	if !ok {
		return "-"
	}
	for _, item := range conds {
		cm, ok := item.(map[string]any)
		if !ok || strictStringAt(cm, "type") != condType {
			continue
		}
		if st := strictStringAt(cm, "status"); st != "" {
			return st
		}
	}
	return "-"
}

func conditionPairSeverity(first, second string) Severity {
	if first == "False" || second == "False" {
		return SeverityCritical
	}
	if first == "Unknown" || second == "Unknown" {
		return SeverityWarning
	}
	return ""
}

func aggregateParentCondition(raw map[string]any, condType string) string {
	parents, ok := strictSliceAt(raw, "status", "parents")
	if !ok {
		return "-"
	}
	sawUnknown := false
	sawTrue := false
	for _, p := range parents {
		pm, ok := p.(map[string]any)
		if !ok {
			continue
		}
		switch strictConditionStatus(pm["conditions"], condType) {
		case "False":
			return "False"
		case "Unknown":
			sawUnknown = true
		case "True":
			sawTrue = true
		}
	}
	if sawUnknown {
		return "Unknown"
	}
	if sawTrue {
		return "True"
	}
	return "-"
}

func gatewaysViewDef() resourceViewDef {
	gwAddresses := func(d ResourceDoc) string {
		addrs, ok := strictSliceAt(d.Raw, "status", "addresses")
		if !ok {
			return "-"
		}
		seen := make(map[string]bool)
		var out []string
		for _, item := range addrs {
			am, ok := item.(map[string]any)
			if !ok {
				continue
			}
			out = appendUnique(out, seen, strictStringAt(am, "value"))
		}
		return joinUniqueOrDash(out)
	}
	gwListeners := func(d ResourceDoc) string {
		listeners, ok := strictSliceAt(d.Raw, "spec", "listeners")
		if !ok {
			return "-"
		}
		seen := make(map[string]bool)
		var out []string
		for _, item := range listeners {
			lm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			proto := strictStringAt(lm, "protocol")
			port, portOK := toInt64(lm["port"])
			name := strictStringAt(lm, "name")
			var entry string
			switch {
			case proto != "" && portOK && port > 0:
				entry = fmt.Sprintf("%s:%d", proto, port)
			case portOK && port > 0:
				entry = strconv.FormatInt(port, 10)
			case proto != "":
				entry = proto
			case name != "":
				entry = name
			}
			out = appendUnique(out, seen, entry)
		}
		return joinUniqueOrDash(out)
	}
	gwHostnames := func(d ResourceDoc) string {
		listeners, ok := strictSliceAt(d.Raw, "spec", "listeners")
		if !ok {
			return "-"
		}
		seen := make(map[string]bool)
		var out []string
		for _, item := range listeners {
			lm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			out = appendUnique(out, seen, strictStringAt(lm, "hostname"))
		}
		return joinUniqueOrDash(out)
	}
	gwAttachedRoutes := func(d ResourceDoc) (int64, bool) {
		listeners, ok := strictSliceAt(d.Raw, "status", "listeners")
		if !ok || len(listeners) == 0 {
			return 0, false
		}
		var total int64
		hasValid := false
		for _, item := range listeners {
			lm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if n, ok := toInt64(lm["attachedRoutes"]); ok {
				total += n
				hasValid = true
			}
		}
		return total, hasValid
	}

	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("CLASS", "class", true, false, func(d ResourceDoc) string { return strictStringAt(d.Raw, "spec", "gatewayClassName") }),
			strCol("ADDRESS", "address", true, false, gwAddresses),
			strCol("LISTENERS", "listeners", true, false, gwListeners),
			strCol("PROGRAMMED", "programmed", true, false, func(d ResourceDoc) string {
				return strictConditionStatus(valueAt(d.Raw, "status", "conditions"), "Programmed")
			}),
			colAge(),
			strCol("ACCEPTED", "accepted", false, true, func(d ResourceDoc) string {
				return strictConditionStatus(valueAt(d.Raw, "status", "conditions"), "Accepted")
			}),
			intCol("ATTACHED-ROUTES", "attached-routes", false, true, gwAttachedRoutes),
			strCol("HOSTNAMES", "hostnames", false, true, gwHostnames),
		},
		RowSeverity: func(d ResourceDoc) Severity {
			prog := strictConditionStatus(valueAt(d.Raw, "status", "conditions"), "Programmed")
			acc := strictConditionStatus(valueAt(d.Raw, "status", "conditions"), "Accepted")
			return conditionPairSeverity(prog, acc)
		},
	}
}

func gatewayClassesViewDef() resourceViewDef {
	gcParameters := func(d ResourceDoc) string {
		pm, ok := valueAt(d.Raw, "spec", "parametersRef").(map[string]any)
		if !ok {
			return "-"
		}
		name := strictStringAt(pm, "name")
		if name == "" {
			return "-"
		}
		var parts []string
		if ns := strictStringAt(pm, "namespace"); ns != "" {
			parts = append(parts, ns)
		}
		if kind := strictStringAt(pm, "kind"); kind != "" {
			parts = append(parts, kind)
		}
		parts = append(parts, name)
		return strings.Join(parts, "/")
	}

	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colName(),
			strCol("CONTROLLER", "controller", true, false, func(d ResourceDoc) string { return strictStringAt(d.Raw, "spec", "controllerName") }),
			strCol("ACCEPTED", "accepted", true, false, func(d ResourceDoc) string {
				return strictConditionStatus(valueAt(d.Raw, "status", "conditions"), "Accepted")
			}),
			colAge(),
			strCol("DESCRIPTION", "description", false, true, func(d ResourceDoc) string { return strictStringAt(d.Raw, "spec", "description") }),
			strCol("PARAMETERS", "parameters", false, true, gcParameters),
		},
		RowSeverity: func(d ResourceDoc) Severity {
			return conditionPairSeverity(strictConditionStatus(valueAt(d.Raw, "status", "conditions"), "Accepted"), "")
		},
	}
}

func gatewayRouteViewDef() resourceViewDef {
	routeHostnames := func(d ResourceDoc) string {
		hosts, ok := strictSliceAt(d.Raw, "spec", "hostnames")
		if !ok {
			return "-"
		}
		seen := make(map[string]bool)
		var out []string
		for _, item := range hosts {
			if h, ok := item.(string); ok {
				out = appendUnique(out, seen, h)
			}
		}
		return joinUniqueOrDash(out)
	}
	routeParents := func(d ResourceDoc) string {
		refs, ok := strictSliceAt(d.Raw, "spec", "parentRefs")
		if !ok {
			return "-"
		}
		seen := make(map[string]bool)
		var out []string
		for _, item := range refs {
			pm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			name := strictStringAt(pm, "name")
			if name == "" {
				continue
			}
			ns := strictStringAt(pm, "namespace")
			label := name
			if ns != "" && ns != d.Ref.Namespace {
				label = ns + "/" + name
			}
			out = appendUnique(out, seen, label)
		}
		return joinUniqueOrDash(out)
	}
	routeBackends := func(d ResourceDoc) string {
		rules, ok := strictSliceAt(d.Raw, "spec", "rules")
		if !ok {
			return "-"
		}
		seen := make(map[string]bool)
		var out []string
		for _, r := range rules {
			rm, ok := r.(map[string]any)
			if !ok {
				continue
			}
			brefs, ok := strictSliceAt(rm, "backendRefs")
			if !ok {
				continue
			}
			for _, b := range brefs {
				bm, ok := b.(map[string]any)
				if !ok {
					continue
				}
				name := strictStringAt(bm, "name")
				if name == "" {
					continue
				}
				var sb strings.Builder
				if ns := strictStringAt(bm, "namespace"); ns != "" && ns != d.Ref.Namespace {
					sb.WriteString(ns)
					sb.WriteByte('/')
				}
				if kind := strictStringAt(bm, "kind"); kind != "" && kind != "Service" {
					sb.WriteString(kind)
					sb.WriteByte('/')
				}
				sb.WriteString(name)
				if port, ok := toInt64(bm["port"]); ok && port > 0 {
					sb.WriteByte(':')
					sb.WriteString(strconv.FormatInt(port, 10))
				}
				out = appendUnique(out, seen, sb.String())
			}
		}
		return joinUniqueOrDash(out)
	}

	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("HOSTNAMES", "hostnames", true, false, routeHostnames),
			strCol("PARENTS", "parents", true, false, routeParents),
			strCol("ACCEPTED", "accepted", true, false, func(d ResourceDoc) string { return aggregateParentCondition(d.Raw, "Accepted") }),
			intCol("RULES", "rules", true, false, func(d ResourceDoc) (int64, bool) {
				rules, ok := strictSliceAt(d.Raw, "spec", "rules")
				if !ok || len(rules) == 0 {
					return 0, false
				}
				return int64(len(rules)), true
			}),
			colAge(),
			strCol("BACKENDS", "backends", false, true, routeBackends),
			strCol("RESOLVED-REFS", "resolved-refs", false, true, func(d ResourceDoc) string { return aggregateParentCondition(d.Raw, "ResolvedRefs") }),
		},
		RowSeverity: func(d ResourceDoc) Severity {
			return conditionPairSeverity(aggregateParentCondition(d.Raw, "Accepted"), aggregateParentCondition(d.Raw, "ResolvedRefs"))
		},
	}
}

func referenceGrantsViewDef() resourceViewDef {
	refFrom := func(d ResourceDoc) string {
		from, ok := strictSliceAt(d.Raw, "spec", "from")
		if !ok {
			return "-"
		}
		seen := make(map[string]bool)
		var out []string
		for _, item := range from {
			fm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			ns := strictStringAt(fm, "namespace")
			kind := strictStringAt(fm, "kind")
			var entry string
			switch {
			case ns != "" && kind != "":
				entry = ns + "/" + kind
			case kind != "":
				entry = kind
			default:
				entry = ns
			}
			out = appendUnique(out, seen, entry)
		}
		return joinUniqueOrDash(out)
	}
	refTo := func(d ResourceDoc) string {
		to, ok := strictSliceAt(d.Raw, "spec", "to")
		if !ok {
			return "-"
		}
		seen := make(map[string]bool)
		var out []string
		for _, item := range to {
			tm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			kind := strictStringAt(tm, "kind")
			name := strictStringAt(tm, "name")
			var entry string
			switch {
			case kind != "" && name != "":
				entry = kind + "/" + name
			case kind != "":
				entry = kind
			default:
				entry = name
			}
			out = appendUnique(out, seen, entry)
		}
		return joinUniqueOrDash(out)
	}

	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("FROM", "from", true, false, refFrom),
			strCol("TO", "to", true, false, refTo),
			colAge(),
			strCol("LABELS", "labels", false, true, func(d ResourceDoc) string { return joinLabelsMap(d.Labels) }),
		},
	}
}

func formatStrictPodSelector(raw map[string]any) string {
	ps, ok := valueAt(raw, "spec", "podSelector").(map[string]any)
	if !ok {
		return "-"
	}
	var parts []string
	if ml, ok := ps["matchLabels"].(map[string]any); ok && len(ml) > 0 {
		keys := make([]string, 0, len(ml))
		for k, val := range ml {
			if _, isStr := val.(string); isStr {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		for _, k := range keys {
			if v, isStr := ml[k].(string); isStr {
				parts = append(parts, k+"="+v)
			}
		}
	}
	if exprs, ok := strictSliceAt(ps, "matchExpressions"); ok {
		for _, item := range exprs {
			em, ok := item.(map[string]any)
			if !ok {
				continue
			}
			k := strictStringAt(em, "key")
			op := strictStringAt(em, "operator")
			if k == "" || op == "" {
				continue
			}
			var vals []string
			if rawVals, ok := strictSliceAt(em, "values"); ok {
				for _, rv := range rawVals {
					if s, ok := rv.(string); ok && s != "" {
						vals = append(vals, s)
					}
				}
			}
			if len(vals) > 0 {
				parts = append(parts, fmt.Sprintf("%s %s [%s]", k, op, strings.Join(vals, ",")))
			} else {
				parts = append(parts, fmt.Sprintf("%s %s", k, op))
			}
		}
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, ",")
}

func fqdnNetworkPoliciesViewDef() resourceViewDef {
	extractFQDNs := func(d ResourceDoc) string {
		egress, ok := strictSliceAt(d.Raw, "spec", "egress")
		if !ok {
			return "-"
		}
		seen := make(map[string]bool)
		var out []string
		for _, item := range egress {
			em, ok := item.(map[string]any)
			if !ok {
				continue
			}
			toList, ok := strictSliceAt(em, "to")
			if !ok {
				continue
			}
			for _, t := range toList {
				tm, ok := t.(map[string]any)
				if !ok {
					continue
				}
				fqdns, ok := strictSliceAt(tm, "fqdns")
				if !ok {
					continue
				}
				for _, f := range fqdns {
					if s, ok := f.(string); ok {
						out = appendUnique(out, seen, s)
					}
				}
			}
		}
		return joinUniqueOrDash(out)
	}
	extractPorts := func(d ResourceDoc) string {
		egress, ok := strictSliceAt(d.Raw, "spec", "egress")
		if !ok {
			return "-"
		}
		seen := make(map[string]bool)
		var out []string
		for _, item := range egress {
			em, ok := item.(map[string]any)
			if !ok {
				continue
			}
			ports, ok := strictSliceAt(em, "ports")
			if !ok {
				continue
			}
			for _, p := range ports {
				pm, ok := p.(map[string]any)
				if !ok {
					continue
				}
				proto := strictStringAt(pm, "protocol")
				portNum, portOK := toInt64(pm["port"])
				portStr := strictStringAt(pm, "port")
				var entry string
				switch {
				case proto != "" && portOK && portNum > 0:
					entry = fmt.Sprintf("%s:%d", proto, portNum)
				case proto != "" && portStr != "":
					entry = proto + ":" + portStr
				case portOK && portNum > 0:
					entry = strconv.FormatInt(portNum, 10)
				case proto != "":
					entry = proto
				}
				out = appendUnique(out, seen, entry)
			}
		}
		return joinUniqueOrDash(out)
	}

	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("POD-SELECTOR", "pod-selector", true, false, func(d ResourceDoc) string { return formatStrictPodSelector(d.Raw) }),
			strCol("FQDNS", "fqdns", true, false, extractFQDNs),
			strCol("PORTS", "ports", true, false, extractPorts),
			colAge(),
			intCol("EGRESS-RULES", "egress-rules", false, true, func(d ResourceDoc) (int64, bool) {
				egress, ok := strictSliceAt(d.Raw, "spec", "egress")
				if !ok || len(egress) == 0 {
					return 0, false
				}
				return int64(len(egress)), true
			}),
			strCol("LABELS", "labels", false, true, func(d ResourceDoc) string { return joinLabelsMap(d.Labels) }),
		},
		RowSeverity: func(d ResourceDoc) Severity {
			if egress, ok := strictSliceAt(d.Raw, "spec", "egress"); ok && len(egress) == 0 {
				return SeverityWarning
			}
			return ""
		},
	}
}

func networkLoggingsViewDef() resourceViewDef {
	clusterBool := func(d ResourceDoc, section, field string) (bool, bool) {
		b, ok := valueAt(d.Raw, "spec", "cluster", section, field).(bool)
		return b, ok
	}
	boolCell := func(d ResourceDoc, section string) string {
		if b, ok := clusterBool(d, section, "log"); ok {
			return strconv.FormatBool(b)
		}
		return "-"
	}
	delegateCell := func(d ResourceDoc) string {
		allowDel, allowOK := clusterBool(d, "allow", "delegate")
		denyDel, denyOK := clusterBool(d, "deny", "delegate")
		switch {
		case allowDel && denyDel:
			return "allow+deny"
		case allowDel:
			return "allow"
		case denyDel:
			return "deny"
		case allowOK || denyOK:
			return "none"
		default:
			return "-"
		}
	}
	conditionCell := func(d ResourceDoc) (disp string, sev Severity) {
		conds := valueAt(d.Raw, "status", "conditions")
		if ready := strictConditionStatus(conds, "Ready"); ready != "-" {
			switch ready {
			case "False":
				return ready, SeverityCritical
			case "Unknown":
				return ready, SeverityWarning
			default:
				return ready, ""
			}
		}
		if errSt := strictConditionStatus(conds, "Error"); errSt != "-" {
			switch errSt {
			case "True":
				return "Error=True", SeverityCritical
			case "Unknown":
				return "Error=Unknown", SeverityWarning
			default:
				return "Error=" + errSt, ""
			}
		}
		return "-", ""
	}

	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colName(),
			strCol("ALLOW-LOG", "allow-log", true, false, func(d ResourceDoc) string { return boolCell(d, "allow") }),
			strCol("DENY-LOG", "deny-log", true, false, func(d ResourceDoc) string { return boolCell(d, "deny") }),
			strCol("DELEGATE", "delegate", true, false, delegateCell),
			strCol("CONDITION", "condition", true, false, func(d ResourceDoc) string {
				disp, _ := conditionCell(d)
				return disp
			}),
			colAge(),
			strCol("LABELS", "labels", false, true, func(d ResourceDoc) string { return joinLabelsMap(d.Labels) }),
		},
		RowSeverity: func(d ResourceDoc) Severity {
			_, sev := conditionCell(d)
			if sev == SeverityCritical {
				return SeverityCritical
			}
			if sev == SeverityWarning {
				return SeverityWarning
			}
			if denyLog, ok := clusterBool(d, "deny", "log"); ok && !denyLog {
				return SeverityWarning
			}
			return ""
		},
	}
}

func serviceNetworkEndpointGroupsViewDef() resourceViewDef {
	extractZoneFromSelfLink := func(link string) string {
		const marker = "/zones/"
		idx := strings.Index(link, marker)
		if idx < 0 {
			return ""
		}
		rest := link[idx+len(marker):]
		zone, _, _ := strings.Cut(rest, "/")
		return strings.TrimSpace(zone)
	}
	extractZones := func(d ResourceDoc) string {
		negs, ok := strictSliceAt(d.Raw, "status", "networkEndpointGroups")
		if !ok {
			return "-"
		}
		seen := make(map[string]bool)
		var out []string
		for _, item := range negs {
			nm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if zones, ok := strictSliceAt(nm, "zones"); ok {
				for _, z := range zones {
					if s, ok := z.(string); ok {
						out = appendUnique(out, seen, s)
					}
				}
			}
			if link := strictStringAt(nm, "selfLink"); link != "" {
				out = appendUnique(out, seen, extractZoneFromSelfLink(link))
			}
		}
		return joinUniqueOrDash(out)
	}
	extractTypes := func(d ResourceDoc) string {
		negs, ok := strictSliceAt(d.Raw, "status", "networkEndpointGroups")
		if !ok {
			return "-"
		}
		seen := make(map[string]bool)
		var out []string
		for _, item := range negs {
			nm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			out = appendUnique(out, seen, strictStringAt(nm, "networkEndpointType"))
		}
		return joinUniqueOrDash(out)
	}
	syncedStatus := func(d ResourceDoc) string {
		conds := valueAt(d.Raw, "status", "conditions")
		for _, condType := range []string{"Synced", "Initialized", "Ready"} {
			if st := strictConditionStatus(conds, condType); st != "-" {
				return st
			}
		}
		return "-"
	}

	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			intCol("NEGS", "negs", true, false, func(d ResourceDoc) (int64, bool) {
				negs, ok := strictSliceAt(d.Raw, "status", "networkEndpointGroups")
				if !ok || len(negs) == 0 {
					return 0, false
				}
				return int64(len(negs)), true
			}),
			strCol("ZONES", "zones", true, false, extractZones),
			strCol("SYNCED", "synced", true, false, syncedStatus),
			colAge(),
			strCol("TYPE", "type", false, true, extractTypes),
			strCol("LABELS", "labels", false, true, func(d ResourceDoc) string { return joinLabelsMap(d.Labels) }),
		},
		RowSeverity: func(d ResourceDoc) Severity {
			return conditionPairSeverity(syncedStatus(d), "")
		},
	}
}

func resourceClaimsViewDef() resourceViewDef {
	claimClasses := func(d ResourceDoc) string {
		reqs, ok := strictSliceAt(d.Raw, "spec", "devices", "requests")
		if !ok {
			return "-"
		}
		seen := make(map[string]bool)
		var out []string
		for _, item := range reqs {
			rm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			cls := strictStringAt(rm, "exact", "deviceClassName")
			if cls == "" {
				cls = strictStringAt(rm, "deviceClassName")
			}
			out = appendUnique(out, seen, cls)
		}
		return joinUniqueOrDash(out)
	}
	claimState := func(d ResourceDoc) string {
		if valueAt(d.Raw, "status", "allocation") != nil {
			return "Allocated"
		}
		return "Pending"
	}
	claimReserved := func(d ResourceDoc) string {
		res, ok := strictSliceAt(d.Raw, "status", "reservedFor")
		if !ok {
			return "-"
		}
		seen := make(map[string]bool)
		var out []string
		for _, item := range res {
			rm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			out = appendUnique(out, seen, strictStringAt(rm, "name"))
		}
		return joinUniqueOrDash(out)
	}
	claimDrivers := func(d ResourceDoc) string {
		res, ok := strictSliceAt(d.Raw, "status", "allocation", "devices", "results")
		if !ok {
			return "-"
		}
		seen := make(map[string]bool)
		var out []string
		for _, item := range res {
			rm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			out = appendUnique(out, seen, strictStringAt(rm, "driver"))
		}
		return joinUniqueOrDash(out)
	}
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("CLASS", "class", true, false, claimClasses),
			strCol("STATE", "state", true, false, claimState),
			strCol("RESERVED-BY", "reserved-by", true, false, claimReserved),
			colAge(),
			strCol("DRIVER", "driver", false, true, claimDrivers),
			strCol("LABELS", "labels", false, true, func(d ResourceDoc) string { return joinLabelsMap(d.Labels) }),
		},
		RowSeverity: func(d ResourceDoc) Severity {
			if d.Raw != nil && claimState(d) == "Pending" {
				return SeverityWarning
			}
			return ""
		},
	}
}

func resourceSlicesViewDef() resourceViewDef {
	devCount := func(d ResourceDoc) (int64, bool) {
		if d.Raw == nil {
			return 0, false
		}
		devs, ok := strictSliceAt(d.Raw, "spec", "devices")
		if !ok {
			return 0, true
		}
		return int64(len(devs)), true
	}
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colName(),
			strCol("NODE", "node", true, false, func(d ResourceDoc) string { return strictStringAt(d.Raw, "spec", "nodeName") }),
			strCol("DRIVER", "driver", true, false, func(d ResourceDoc) string { return strictStringAt(d.Raw, "spec", "driver") }),
			strCol("POOL", "pool", true, false, func(d ResourceDoc) string { return strictStringAt(d.Raw, "spec", "pool", "name") }),
			intCol("DEVICES", "devices", true, false, devCount),
			colAge(),
			intCol("GENERATION", "generation", false, true, func(d ResourceDoc) (int64, bool) { return toInt64(valueAt(d.Raw, "spec", "pool", "generation")) }),
			strCol("LABELS", "labels", false, true, func(d ResourceDoc) string { return joinLabelsMap(d.Labels) }),
		},
		RowSeverity: func(d ResourceDoc) Severity {
			if n, ok := devCount(d); ok && n == 0 {
				return SeverityWarning
			}
			return ""
		},
	}
}

func deviceClassesViewDef() resourceViewDef {
	selectorsCell := func(d ResourceDoc) string {
		sels, ok := strictSliceAt(d.Raw, "spec", "selectors")
		if !ok || len(sels) == 0 {
			return "-"
		}
		var exprs []string
		for _, item := range sels {
			sm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if expr := strictStringAt(sm, "cel", "expression"); expr != "" {
				exprs = append(exprs, expr)
			}
		}
		if len(exprs) == 0 {
			return strconv.Itoa(len(sels))
		}
		return strings.Join(exprs, "; ")
	}
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colName(),
			strCol("SELECTORS", "selectors", true, false, selectorsCell),
			colAge(),
			strCol("LABELS", "labels", false, true, func(d ResourceDoc) string { return joinLabelsMap(d.Labels) }),
		},
	}
}

func clusterQueuesViewDef() resourceViewDef {
	cohortCell := func(d ResourceDoc) string {
		if c := strictStringAt(d.Raw, "spec", "cohort"); c != "" {
			return c
		}
		return strictStringAt(d.Raw, "spec", "cohortName")
	}
	accelQuota := func(d ResourceDoc) string {
		rgs, ok := strictSliceAt(d.Raw, "spec", "resourceGroups")
		if !ok {
			return "-"
		}
		var out []string
		for _, rg := range rgs {
			rgm, ok := rg.(map[string]any)
			if !ok {
				continue
			}
			flavors, _ := strictSliceAt(rgm, "flavors")
			for _, fl := range flavors {
				fm, ok := fl.(map[string]any)
				if !ok {
					continue
				}
				resList, _ := strictSliceAt(fm, "resources")
				for _, r := range resList {
					rm, ok := r.(map[string]any)
					if !ok {
						continue
					}
					rName := strictStringAt(rm, "name")
					kind, _, isAccel := AcceleratorResourceNameKind(rName)
					if !isAccel {
						continue
					}
					quota := stringAt(rm, "nominalQuota")
					if quota != "" {
						out = append(out, shortAccelKind(kind)+":"+quota)
					}
				}
			}
		}
		return joinUniqueOrDash(out)
	}
	flavorsCell := func(d ResourceDoc) string {
		rgs, ok := strictSliceAt(d.Raw, "spec", "resourceGroups")
		if !ok {
			return "-"
		}
		seen := make(map[string]bool)
		var out []string
		for _, rg := range rgs {
			rgm, ok := rg.(map[string]any)
			if !ok {
				continue
			}
			flavors, _ := strictSliceAt(rgm, "flavors")
			for _, fl := range flavors {
				fm, ok := fl.(map[string]any)
				if !ok {
					continue
				}
				out = appendUnique(out, seen, strictStringAt(fm, "name"))
			}
		}
		return joinUniqueOrDash(out)
	}
	activeCell := func(d ResourceDoc) string {
		return strictConditionStatus(valueAt(d.Raw, "status", "conditions"), "Active")
	}
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colName(),
			strCol("COHORT", "cohort", true, false, cohortCell),
			intCol("ADMITTED", "admitted", true, false, func(d ResourceDoc) (int64, bool) { return toInt64(valueAt(d.Raw, "status", "admittedWorkloads")) }),
			intCol("PENDING", "pending", true, false, func(d ResourceDoc) (int64, bool) { return toInt64(valueAt(d.Raw, "status", "pendingWorkloads")) }),
			strCol("ACCEL-QUOTA", "accel-quota", true, false, accelQuota),
			strCol("ACTIVE", "active", true, false, activeCell),
			colAge(),
			strCol("FLAVORS", "flavors", false, true, flavorsCell),
			strCol("LABELS", "labels", false, true, func(d ResourceDoc) string { return joinLabelsMap(d.Labels) }),
		},
		RowSeverity: func(d ResourceDoc) Severity {
			if activeCell(d) == "False" {
				return SeverityCritical
			}
			if pend, ok := toInt64(valueAt(d.Raw, "status", "pendingWorkloads")); ok && pend > 0 {
				return SeverityWarning
			}
			return ""
		},
	}
}

func localQueuesViewDef() resourceViewDef {
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("CLUSTER-QUEUE", "cluster-queue", true, false, func(d ResourceDoc) string { return strictStringAt(d.Raw, "spec", "clusterQueue") }),
			intCol("ADMITTED", "admitted", true, false, func(d ResourceDoc) (int64, bool) { return toInt64(valueAt(d.Raw, "status", "admittedWorkloads")) }),
			intCol("PENDING", "pending", true, false, func(d ResourceDoc) (int64, bool) { return toInt64(valueAt(d.Raw, "status", "pendingWorkloads")) }),
			colAge(),
			strCol("LABELS", "labels", false, true, func(d ResourceDoc) string { return joinLabelsMap(d.Labels) }),
		},
		RowSeverity: func(d ResourceDoc) Severity {
			if pend, ok := toInt64(valueAt(d.Raw, "status", "pendingWorkloads")); ok && pend > 0 {
				return SeverityWarning
			}
			return ""
		},
	}
}

func kueueWorkloadsViewDef() resourceViewDef {
	admittedCell := func(d ResourceDoc) string {
		return strictConditionStatus(valueAt(d.Raw, "status", "conditions"), "Admitted")
	}
	condSummary := func(d ResourceDoc) string {
		conds := valueAt(d.Raw, "status", "conditions")
		for _, ct := range []string{"Evicted", "Finished", "QuotaReserved", "Admitted"} {
			if st := strictConditionStatus(conds, ct); st != "-" {
				return ct + "=" + st
			}
		}
		return "-"
	}
	ownerCell := func(d ResourceDoc) string {
		if len(d.OwnerRefs) == 0 {
			return "-"
		}
		return d.OwnerRefs[0].Kind + "/" + d.OwnerRefs[0].Name
	}
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("QUEUE", "queue", true, false, func(d ResourceDoc) string { return strictStringAt(d.Raw, "spec", "queueName") }),
			strCol("ADMITTED", "admitted", true, false, admittedCell),
			strCol("CONDITION", "condition", true, false, condSummary),
			{
				Name:     "WAIT",
				Key:      "wait",
				Align:    "right",
				Default:  true,
				SortKind: sortKindDuration,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					if admittedCell(ctx.doc) == "True" {
						return "-", sortValue{}
					}
					disp, ns, ok := formatAgeSince(EffectiveCreatedAt(ctx.doc), ctx.now)
					return disp, durationSortVal(ns, ok)
				},
			},
			colAge(),
			intCol("PRIORITY", "priority", false, true, func(d ResourceDoc) (int64, bool) { return toInt64(valueAt(d.Raw, "spec", "priority")) }),
			strCol("OWNER", "owner", false, true, ownerCell),
			strCol("LABELS", "labels", false, true, func(d ResourceDoc) string { return joinLabelsMap(d.Labels) }),
		},
		RowSeverity: func(d ResourceDoc) Severity {
			conds := valueAt(d.Raw, "status", "conditions")
			if strictConditionStatus(conds, "Evicted") == "True" {
				return SeverityCritical
			}
			if admittedCell(d) == "False" {
				return SeverityWarning
			}
			return ""
		},
	}
}

func provisioningRequestsViewDef() resourceViewDef {
	provCell := func(d ResourceDoc) string {
		return strictConditionStatus(valueAt(d.Raw, "status", "conditions"), "Provisioned")
	}
	accCell := func(d ResourceDoc) string {
		return strictConditionStatus(valueAt(d.Raw, "status", "conditions"), "Accepted")
	}
	condCell := func(d ResourceDoc) string {
		conds := valueAt(d.Raw, "status", "conditions")
		for _, ct := range []string{"Failed", "CapacityRevoked", "BookingExpired", "Provisioned", "Accepted"} {
			if st := strictConditionStatus(conds, ct); st == "True" || (ct == "Provisioned" && st != "-") {
				return ct + "=" + st
			}
		}
		return "-"
	}
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("CLASS", "class", true, false, func(d ResourceDoc) string { return strictStringAt(d.Raw, "spec", "provisioningClassName") }),
			strCol("PROVISIONED", "provisioned", true, false, provCell),
			strCol("ACCEPTED", "accepted", true, false, accCell),
			strCol("CONDITION", "condition", true, false, condCell),
			colAge(),
			intCol("PODSETS", "podsets", false, true, func(d ResourceDoc) (int64, bool) {
				ps, ok := strictSliceAt(d.Raw, "spec", "podSets")
				if !ok {
					return 0, false
				}
				return int64(len(ps)), true
			}),
			strCol("LABELS", "labels", false, true, func(d ResourceDoc) string { return joinLabelsMap(d.Labels) }),
		},
		RowSeverity: func(d ResourceDoc) Severity {
			conds := valueAt(d.Raw, "status", "conditions")
			for _, bad := range []string{"Failed", "CapacityRevoked", "BookingExpired"} {
				if strictConditionStatus(conds, bad) == "True" {
					return SeverityCritical
				}
			}
			if provCell(d) == "False" {
				return SeverityWarning
			}
			return ""
		},
	}
}

func jobSetsViewDef() resourceViewDef {
	jobSetReadyDesired := func(d ResourceDoc) (ready, desired int64, ok bool) {
		rjobs, hasSpec := strictSliceAt(d.Raw, "spec", "replicatedJobs")
		if !hasSpec {
			return 0, 0, false
		}
		for _, rj := range rjobs {
			rm, ok := rj.(map[string]any)
			if !ok {
				continue
			}
			rep, repOK := toInt64(rm["replicas"])
			if !repOK {
				rep = 1
			}
			desired += rep
		}
		if statuses, hasSt := strictSliceAt(d.Raw, "status", "replicatedJobsStatus"); hasSt {
			for _, st := range statuses {
				sm, ok := st.(map[string]any)
				if !ok {
					continue
				}
				if r, rOK := toInt64(sm["ready"]); rOK {
					ready += r
				}
			}
		}
		return ready, desired, true
	}
	condCell := func(d ResourceDoc) string {
		conds := valueAt(d.Raw, "status", "conditions")
		for _, ct := range []string{"Failed", "Completed", "Suspended", "StartupPolicyCompleted"} {
			if st := strictConditionStatus(conds, ct); st == "True" {
				return ct
			}
		}
		return "-"
	}
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			intCol("REPLICATED-JOBS", "replicated-jobs", true, false, func(d ResourceDoc) (int64, bool) {
				rjobs, ok := strictSliceAt(d.Raw, "spec", "replicatedJobs")
				if !ok {
					return 0, false
				}
				return int64(len(rjobs)), true
			}),
			{
				Name:     "READY",
				Key:      "ready",
				Align:    "right",
				Default:  true,
				SortKind: sortKindRatio,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					r, des, ok := jobSetReadyDesired(ctx.doc)
					if !ok {
						return "-", sortValue{}
					}
					disp := fmt.Sprintf("%d/%d", r, des)
					return disp, ratioSortVal(r, des, disp)
				},
			},
			strCol("CONDITION", "condition", true, false, condCell),
			colAge(),
			strCol("SUSPENDED", "suspended", false, true, func(d ResourceDoc) string {
				if b, ok := valueAt(d.Raw, "spec", "suspend").(bool); ok {
					return strconv.FormatBool(b)
				}
				return "false"
			}),
			strCol("LABELS", "labels", false, true, func(d ResourceDoc) string { return joinLabelsMap(d.Labels) }),
		},
		RowSeverity: func(d ResourceDoc) Severity {
			if strictConditionStatus(valueAt(d.Raw, "status", "conditions"), "Failed") == "True" {
				return SeverityCritical
			}
			if r, des, ok := jobSetReadyDesired(d); ok && des > 0 && r < des {
				return SeverityWarning
			}
			return ""
		},
	}
}

func leaderWorkerSetsViewDef() resourceViewDef {
	lwsReadyDesired := func(d ResourceDoc) (ready, desired int64, ok bool) {
		des, hasDes := toInt64(valueAt(d.Raw, "spec", "replicas"))
		if !hasDes {
			return 0, 0, false
		}
		r, _ := toInt64(valueAt(d.Raw, "status", "readyReplicas"))
		return r, des, true
	}
	condCell := func(d ResourceDoc) string {
		conds := valueAt(d.Raw, "status", "conditions")
		for _, ct := range []string{"Available", "Progressing"} {
			if st := strictConditionStatus(conds, ct); st != "-" {
				return ct + "=" + st
			}
		}
		return "-"
	}
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			{
				Name:     "READY",
				Key:      "ready",
				Align:    "right",
				Default:  true,
				SortKind: sortKindRatio,
				Extract: func(ctx columnRenderCtx) (string, sortValue) {
					r, des, ok := lwsReadyDesired(ctx.doc)
					if !ok {
						return "-", sortValue{}
					}
					disp := fmt.Sprintf("%d/%d", r, des)
					return disp, ratioSortVal(r, des, disp)
				},
			},
			intCol("SIZE", "size", true, false, func(d ResourceDoc) (int64, bool) {
				return toInt64(valueAt(d.Raw, "spec", "leaderWorkerTemplate", "size"))
			}),
			strCol("CONDITION", "condition", true, false, condCell),
			colAge(),
			strCol("LABELS", "labels", false, true, func(d ResourceDoc) string { return joinLabelsMap(d.Labels) }),
		},
		RowSeverity: func(d ResourceDoc) Severity {
			r, des, ok := lwsReadyDesired(d)
			if !ok || des <= 0 {
				return ""
			}
			if r == 0 {
				return SeverityCritical
			}
			if r < des {
				return SeverityWarning
			}
			return ""
		},
	}
}

func inferencePoolsViewDef() resourceViewDef {
	selectorCell := func(d ResourceDoc) string {
		sel, ok := valueAt(d.Raw, "spec", "selector", "matchLabels").(map[string]any)
		if !ok {
			sel, ok = valueAt(d.Raw, "spec", "selector").(map[string]any)
		}
		if !ok || len(sel) == 0 {
			return "-"
		}
		keys := make([]string, 0, len(sel))
		for k := range sel {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			if s, ok := sel[k].(string); ok {
				parts = append(parts, k+"="+s)
			}
		}
		return joinUniqueOrDash(parts)
	}
	targetPortCell := func(d ResourceDoc) (int64, bool) {
		if p, ok := toInt64(valueAt(d.Raw, "spec", "targetPortNumber")); ok && p > 0 {
			return p, true
		}
		if ports, ok := strictSliceAt(d.Raw, "spec", "targetPorts"); ok && len(ports) > 0 {
			if pm, ok := ports[0].(map[string]any); ok {
				if p, pOK := toInt64(pm["number"]); pOK && p > 0 {
					return p, true
				}
			}
		}
		return 0, false
	}
	eppCell := func(d ResourceDoc) string {
		if name := strictStringAt(d.Raw, "spec", "endpointPickerRef", "name"); name != "" {
			return name
		}
		if name := strictStringAt(d.Raw, "spec", "extensionRef", "name"); name != "" {
			return name
		}
		return "-"
	}
	acceptedCell := func(d ResourceDoc) string {
		if st := aggregateParentCondition(d.Raw, "Accepted"); st != "-" {
			return st
		}
		return strictConditionStatus(valueAt(d.Raw, "status", "conditions"), "Accepted")
	}
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("SELECTOR", "selector", true, false, selectorCell),
			intCol("TARGET-PORT", "target-port", true, false, targetPortCell),
			strCol("EPP", "epp", true, false, eppCell),
			strCol("ACCEPTED", "accepted", true, false, acceptedCell),
			colAge(),
			strCol("LABELS", "labels", false, true, func(d ResourceDoc) string { return joinLabelsMap(d.Labels) }),
		},
		RowSeverity: func(d ResourceDoc) Severity {
			if d.Raw == nil {
				return ""
			}
			if acceptedCell(d) == "False" || eppCell(d) == "-" {
				return SeverityCritical
			}
			return ""
		},
	}
}

func inferenceModelsViewDef() resourceViewDef {
	targetsCell := func(d ResourceDoc) string {
		tgts, ok := strictSliceAt(d.Raw, "spec", "targetModels")
		if !ok || len(tgts) == 0 {
			return "-"
		}
		var out []string
		for _, item := range tgts {
			tm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			name := strictStringAt(tm, "name")
			if name == "" {
				continue
			}
			if w, ok := toInt64(tm["weight"]); ok {
				out = append(out, fmt.Sprintf("%s:%d", name, w))
			} else {
				out = append(out, name)
			}
		}
		return joinUniqueOrDash(out)
	}
	return resourceViewDef{
		DefaultSort: SortSpec{Column: "NAME", Ascending: true},
		Columns: []columnDef{
			colNS(),
			colName(),
			strCol("MODEL", "model", true, false, func(d ResourceDoc) string { return strictStringAt(d.Raw, "spec", "modelName") }),
			strCol("POOL", "pool", true, false, func(d ResourceDoc) string { return strictStringAt(d.Raw, "spec", "poolRef", "name") }),
			strCol("CRITICALITY", "criticality", true, false, func(d ResourceDoc) string { return strictStringAt(d.Raw, "spec", "criticality") }),
			colAge(),
			strCol("TARGETS", "targets", false, true, targetsCell),
			strCol("LABELS", "labels", false, true, func(d ResourceDoc) string { return joinLabelsMap(d.Labels) }),
		},
	}
}
