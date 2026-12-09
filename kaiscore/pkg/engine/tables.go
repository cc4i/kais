package engine

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

var reANSIResourceDisplay = regexp.MustCompile(`\x1b(?:\][^\x07\x1b]*(?:\x07|\x1b\\)|\[[0-9;?]*[ -/]*[@-~]|[@-Z\\-_])`)

var canonicalResourceDisplayNames = map[string]string{
	"fqdnnp":                       "FQDNNetworkPolicies",
	"fqdnnetworkpolicy":            "FQDNNetworkPolicies",
	"fqdnnetworkpolicies":          "FQDNNetworkPolicies",
	"netlog":                       "NetworkLoggings",
	"networklogging":               "NetworkLoggings",
	"networkloggings":              "NetworkLoggings",
	"sneg":                         "ServiceNetworkEndpointGroups",
	"servicenetworkendpointgroup":  "ServiceNetworkEndpointGroups",
	"servicenetworkendpointgroups": "ServiceNetworkEndpointGroups",
	"gtw":                          "Gateways",
	"gateway":                      "Gateways",
	"gateways":                     "Gateways",
	"gc":                           "GatewayClasses",
	"gatewayclass":                 "GatewayClasses",
	"gatewayclasses":               "GatewayClasses",
	"httproute":                    "HTTPRoutes",
	"httproutes":                   "HTTPRoutes",
	"grpcroute":                    "GRPCRoutes",
	"grpcroutes":                   "GRPCRoutes",
	"refgrant":                     "ReferenceGrants",
	"referencegrant":               "ReferenceGrants",
	"referencegrants":              "ReferenceGrants",
	"po":                           "Pods",
	"pod":                          "Pods",
	"pods":                         "Pods",
	"deploy":                       "Deployments",
	"deployment":                   "Deployments",
	"deployments":                  "Deployments",
	"svc":                          "Services",
	"service":                      "Services",
	"services":                     "Services",
	"sts":                          "StatefulSets",
	"statefulset":                  "StatefulSets",
	"statefulsets":                 "StatefulSets",
	"ds":                           "DaemonSets",
	"daemonset":                    "DaemonSets",
	"daemonsets":                   "DaemonSets",
	"rs":                           "ReplicaSets",
	"replicaset":                   "ReplicaSets",
	"replicasets":                  "ReplicaSets",
	"job":                          "Jobs",
	"jobs":                         "Jobs",
	"cj":                           "CronJobs",
	"cronjob":                      "CronJobs",
	"cronjobs":                     "CronJobs",
	"ev":                           "Events",
	"event":                        "Events",
	"events":                       "Events",
	"ing":                          "Ingresses",
	"ingress":                      "Ingresses",
	"ingresses":                    "Ingresses",
	"cm":                           "ConfigMaps",
	"configmap":                    "ConfigMaps",
	"configmaps":                   "ConfigMaps",
	"sec":                          "Secrets",
	"secret":                       "Secrets",
	"secrets":                      "Secrets",
	"pdb":                          "PDBs",
	"poddisruptionbudget":          "PDBs",
	"poddisruptionbudgets":         "PDBs",
	"hpa":                          "HPAs",
	"horizontalpodautoscaler":      "HPAs",
	"horizontalpodautoscalers":     "HPAs",
	"ep":                           "Endpoints",
	"endpoint":                     "Endpoints",
	"endpoints":                    "Endpoints",
	"eps":                          "EndpointSlices",
	"endpointslice":                "EndpointSlices",
	"endpointslices":               "EndpointSlices",
	"pvc":                          "PVCs",
	"persistentvolumeclaim":        "PVCs",
	"persistentvolumeclaims":       "PVCs",
	"netpol":                       "NetworkPolicies",
	"networkpolicy":                "NetworkPolicies",
	"networkpolicies":              "NetworkPolicies",
	"no":                           "Nodes",
	"node":                         "Nodes",
	"nodes":                        "Nodes",
	"ns":                           "Namespaces",
	"namespace":                    "Namespaces",
	"namespaces":                   "Namespaces",
	"pv":                           "PersistentVolumes",
	"persistentvolume":             "PersistentVolumes",
	"persistentvolumes":            "PersistentVolumes",
	"crd":                          "CRDs",
	"customresourcedefinition":     "CRDs",
	"customresourcedefinitions":    "CRDs",
	"clusterrole":                  "ClusterRoles",
	"clusterroles":                 "ClusterRoles",
	"clusterrolebinding":           "ClusterRoleBindings",
	"clusterrolebindings":          "ClusterRoleBindings",
	"sc":                           "StorageClasses",
	"storageclass":                 "StorageClasses",
	"storageclasses":               "StorageClasses",
	"serviceaccount":               "ServiceAccounts",
	"serviceaccounts":              "ServiceAccounts",
	"resourcequota":                "ResourceQuotas",
	"resourcequotas":               "ResourceQuotas",
	"limitrange":                   "LimitRanges",
	"limitranges":                  "LimitRanges",
	"rclaim":                       "ResourceClaims",
	"resourceclaim":                "ResourceClaims",
	"resourceclaims":               "ResourceClaims",
	"rslice":                       "ResourceSlices",
	"resourceslice":                "ResourceSlices",
	"resourceslices":               "ResourceSlices",
	"dclass":                       "DeviceClasses",
	"deviceclass":                  "DeviceClasses",
	"deviceclasses":                "DeviceClasses",
	"cq":                           "ClusterQueues",
	"clusterqueue":                 "ClusterQueues",
	"clusterqueues":                "ClusterQueues",
	"lq":                           "LocalQueues",
	"localqueue":                   "LocalQueues",
	"localqueues":                  "LocalQueues",
	"wl":                           "Workloads",
	"workload":                     "Workloads",
	"workloads":                    "Workloads",
	"provreq":                      "ProvisioningRequests",
	"provisioningrequest":          "ProvisioningRequests",
	"provisioningrequests":         "ProvisioningRequests",
	"jobset":                       "JobSets",
	"jobsets":                      "JobSets",
	"lws":                          "LeaderWorkerSets",
	"leaderworkerset":              "LeaderWorkerSets",
	"leaderworkersets":             "LeaderWorkerSets",
	"infpool":                      "InferencePools",
	"inferencepool":                "InferencePools",
	"inferencepools":               "InferencePools",
	"infmodel":                     "InferenceModels",
	"inferencemodel":               "InferenceModels",
	"inferencemodels":              "InferenceModels",
}

// ResourceDisplayName returns the canonical sanitized human-readable display name for gvr
// (e.g. "Pods", "NetworkPolicies", "HTTPRoutes", or Title-cased CRD plural).
func ResourceDisplayName(gvr GVR) string {
	cleaned := reANSIResourceDisplay.ReplaceAllString(gvr.Resource, "")
	cleaned = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, cleaned)
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return "Resources"
	}
	lower := strings.ToLower(cleaned)
	if name, ok := canonicalResourceDisplayNames[lower]; ok {
		return name
	}
	var b strings.Builder
	b.Grow(len(cleaned))
	capNext := true
	for _, r := range cleaned {
		if r == '-' || r == '_' || r == '.' || r == ' ' {
			b.WriteRune(r)
			capNext = true
			continue
		}
		if capNext {
			b.WriteRune(unicode.ToUpper(r))
			capNext = false
		} else {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// ResourceTableOptions configures customizable column resolution, metrics, sorting, and scrubbing.
type ResourceTableOptions struct {
	Tier              RoutingTier
	RouterMode        string
	AllNamespaces     bool
	HasNamespaceScope bool
	Namespace         string
	Wide              bool
	Columns           []string
	Sort              *SortSpec
	Metrics           *MetricsSnapshot
	Now               time.Time
	ScrubCell         func(col, val string) string
}

// AuditTableOptions configures :audit table formatting, wide columns, sorting, and scrubbing.
type AuditTableOptions struct {
	RouterMode string
	Wide       bool
	Columns    []string
	Sort       *SortSpec
	Now        time.Time
	ScrubCell  func(col, val string) string
}

var clusterScopedResources = map[string]bool{
	"nodes":                           true,
	"namespaces":                      true,
	"persistentvolumes":               true,
	"clusterroles":                    true,
	"clusterrolebindings":             true,
	"storageclasses":                  true,
	"ingressclasses":                  true,
	"gatewayclasses":                  true,
	"networkloggings":                 true,
	"priorityclasses":                 true,
	"customresourcedefinitions":       true,
	"validatingwebhookconfigurations": true,
	"mutatingwebhookconfigurations":   true,
	"apiservices":                     true,
	"csidrivers":                      true,
	"csinodes":                        true,
	"runtimeclasses":                  true,
	"volumeattachments":               true,
	"deviceclasses":                   true,
	"resourceslices":                  true,
	"clusterqueues":                   true,
}

// IsClusterScopedGVR reports whether gvr names a cluster-scoped Kubernetes resource,
// in which case namespace filters must be cleared before listing.
func IsClusterScopedGVR(gvr GVR) bool {
	return clusterScopedResources[strings.ToLower(strings.TrimSpace(gvr.Resource))]
}

// FormatResourceTable renders a resource-aware DynamicTableView using the prebaked 40-kind registry
// and auto-hides NAMESPACE when all rows share a single namespace or the GVR is cluster-scoped.
func FormatResourceTable(title string, gvr GVR, docs []ResourceDoc, tier RoutingTier) *ViewSpec {
	return FormatResourceTableWithOptions(title, gvr, docs, ResourceTableOptions{
		Tier:          tier,
		AllNamespaces: !IsClusterScopedGVR(gvr) && hasMultipleNamespaces(docs),
	})
}

func hasMultipleNamespaces(docs []ResourceDoc) bool {
	first := ""
	for _, d := range docs {
		ns := strings.TrimSpace(d.Ref.Namespace)
		if ns == "" {
			continue
		}
		if first == "" {
			first = ns
			continue
		}
		if ns != first {
			return true
		}
	}
	return false
}

// FormatResourceTableWithOptions renders a customizable DynamicTableView with 29 prebaked
// Kubernetes resource schemas, custom dotted/indexed paths, Secret allowlisting, and typed sorting.
func FormatResourceTableWithOptions(title string, gvr GVR, docs []ResourceDoc, opts ResourceTableOptions) *ViewSpec {
	if strings.TrimSpace(title) == "" {
		title = gvr.Resource
	}
	if strings.TrimSpace(title) == "" {
		title = "Resources"
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	clusterScoped := IsClusterScopedGVR(gvr)
	allNS := opts.AllNamespaces && !clusterScoped
	activeCols, warnings := resolveResourceColumns(gvr, allNS, opts.Wide, opts.Columns)
	vdef := lookupViewDef(gvr)

	podMetricsMap := make(map[string]PodMetrics)
	nodeMetricsMap := make(map[string]NodeMetrics)
	hasMetrics := false
	if opts.Metrics != nil && opts.Metrics.Available {
		hasMetrics = true
		for _, pm := range opts.Metrics.Pods {
			key := pm.Namespace + "/" + pm.Name
			if pm.Namespace == "" {
				key = pm.Name
			}
			podMetricsMap[key] = pm
		}
		for _, nm := range opts.Metrics.Nodes {
			nodeMetricsMap[nm.Name] = nm
		}
	}

	sortIdx, sortDef, appliedSort := resolveActiveSort(vdef, activeCols, opts.Sort)

	type sortableRow struct {
		row TableRow
		sv  sortValue
	}
	built := make([]sortableRow, 0, len(docs))
	for _, d := range docs {
		rctx := columnRenderCtx{
			doc:        d,
			podMetrics: podMetricsMap,
			nodeMetric: nodeMetricsMap,
			now:        now,
		}
		cells := make([]string, len(activeCols))
		var rowSortVal sortValue
		for i, rc := range activeCols {
			disp, sv := rc.def.Extract(rctx)
			if opts.ScrubCell != nil {
				disp = opts.ScrubCell(rc.option.Name, disp)
			}
			cells[i] = sanitizeInlineField(disp)
			if i == sortIdx {
				rowSortVal = sv
			}
		}
		if sortIdx < 0 && sortDef != nil {
			_, rowSortVal = sortDef.Extract(rctx)
		}
		ref := d.Ref
		var sev Severity
		if vdef.RowSeverity != nil {
			sev = vdef.RowSeverity(d)
		}
		built = append(built, sortableRow{
			row: TableRow{
				ID:       d.Ref.FQN(),
				Cells:    cells,
				Ref:      &ref,
				Severity: sev,
			},
			sv: rowSortVal,
		})
	}

	sort.SliceStable(built, func(i, j int) bool {
		if cmp := compareSortValues(built[i].sv, built[j].sv, appliedSort.Ascending); cmp != 0 {
			return cmp < 0
		}
		return built[i].row.ID < built[j].row.ID
	})

	rows := make([]TableRow, len(built))
	cols := make([]TableColumn, len(activeCols))
	for i, item := range built {
		rows[i] = item.row
	}
	for i, rc := range activeCols {
		cols[i] = TableColumn{
			Name:  rc.option.Name,
			Key:   rc.option.Key,
			Align: rc.option.Align,
		}
	}

	scope := ""
	if !clusterScoped {
		if allNS {
			scope = "all"
		} else {
			scope = strings.TrimSpace(opts.Namespace)
		}
	}

	return &ViewSpec{
		Kind:       ViewDynamicTable,
		SubMode:    ViewSubModeResourceList,
		Scope:      scope,
		Title:      title,
		Subtitle:   fmt.Sprintf("%s (%d item(s))", gvr.String(), len(rows)),
		Tier:       opts.Tier,
		RouterMode: opts.RouterMode,
		Columns:    cols,
		Rows:       rows,
		Warnings:   warnings,
		Chips: []ActionChip{
			{Hotkey: "1", Label: "Run Health Scan", Command: "health", Tier: TierLocalFast},
			{Hotkey: "2", Label: "Upgrade Check", Command: "upgrade-check", Tier: TierLocalFast},
		},
		TableMeta: &TableMetadata{
			GVR:          gvr,
			Namespace:    opts.Namespace,
			AllNS:        allNS,
			Customizable: true,
			HasMetrics:   hasMetrics,
			Wide:         opts.Wide,
			Sort:         &appliedSort,
			Available:    buildAvailableOptions(vdef, activeCols, clusterScoped),
		},
	}
}

type auditColDef struct {
	Option  ColumnOption
	Default bool
	Wide    bool
	Extract func(r AuditSummaryRow, now time.Time) (string, sortValue)
}

func auditColumnDefs() []auditColDef {
	return []auditColDef{
		{
			Option:  ColumnOption{Name: "AGE", Key: "age", Align: "right"},
			Default: true,
			Extract: func(r AuditSummaryRow, now time.Time) (string, sortValue) {
				disp, ns, ok := formatAgeSince(r.Timestamp, now)
				return disp, durationSortVal(ns, ok)
			},
		},
		{
			Option:  ColumnOption{Name: "ID", Key: "id", Fixed: true},
			Default: true,
			Extract: func(r AuditSummaryRow, _ time.Time) (string, sortValue) {
				v := nonEmptyDash(r.ID)
				return v, stringSortVal(v)
			},
		},
		{
			Option:  ColumnOption{Name: "ACTION", Key: "action"},
			Default: true,
			Extract: func(r AuditSummaryRow, _ time.Time) (string, sortValue) {
				v := nonEmptyDash(r.Action)
				return v, stringSortVal(v)
			},
		},
		{
			Option:  ColumnOption{Name: "TARGET", Key: "target"},
			Default: true,
			Extract: func(r AuditSummaryRow, _ time.Time) (string, sortValue) {
				v := nonEmptyDash(r.Target.FQN())
				return v, stringSortVal(v)
			},
		},
		{
			Option:  ColumnOption{Name: "DECISION", Key: "decision"},
			Default: true,
			Extract: func(r AuditSummaryRow, _ time.Time) (string, sortValue) {
				v := nonEmptyDash(r.Decision)
				return v, stringSortVal(v)
			},
		},
		{
			Option:  ColumnOption{Name: "UNDO", Key: "undo"},
			Default: true,
			Extract: func(r AuditSummaryRow, _ time.Time) (string, sortValue) {
				v := r.Reason
				if r.Rollbackable {
					v = "ready"
				}
				v = nonEmptyDash(v)
				return v, stringSortVal(v)
			},
		},
		{
			Option: ColumnOption{Name: "TIME", Key: "time"},
			Wide:   true,
			Extract: func(r AuditSummaryRow, _ time.Time) (string, sortValue) {
				if r.Timestamp.IsZero() {
					return "-", sortValue{}
				}
				ts := r.Timestamp.UTC().Format("2006-01-02 15:04:05Z")
				return ts, sortValue{valid: true, kind: sortKindInt, num: r.Timestamp.UnixNano()}
			},
		},
		{
			Option: ColumnOption{Name: "CONTEXT", Key: "context"},
			Wide:   true,
			Extract: func(r AuditSummaryRow, _ time.Time) (string, sortValue) {
				v := nonEmptyDash(r.Context)
				return v, stringSortVal(v)
			},
		},
		{
			Option: ColumnOption{Name: "MODEL", Key: "model"},
			Wide:   true,
			Extract: func(r AuditSummaryRow, _ time.Time) (string, sortValue) {
				v := nonEmptyDash(r.Model)
				return v, stringSortVal(v)
			},
		},
	}
}

// FormatAuditTableWithOptions renders a customizable, sortable DynamicTableView for :audit and undo --list.
func FormatAuditTableWithOptions(activeCtx string, auditRows []AuditSummaryRow, subtitleWarnings []string, opts AuditTableOptions) *ViewSpec {
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	defs := auditColumnDefs()
	var active []auditColDef
	seen := make(map[string]bool)

	if len(opts.Columns) == 0 {
		for _, d := range defs {
			if d.Default || (opts.Wide && d.Wide) {
				active = append(active, d)
				seen[d.Option.Key] = true
			}
		}
	} else {
		for _, spec := range opts.Columns {
			norm := strings.ToLower(strings.TrimSpace(spec))
			for _, d := range defs {
				if (strings.ToLower(d.Option.Name) == norm || d.Option.Key == norm) && !seen[d.Option.Key] {
					active = append(active, d)
					seen[d.Option.Key] = true
					break
				}
			}
		}
		if opts.Wide {
			for _, d := range defs {
				if d.Wide && !seen[d.Option.Key] {
					active = append(active, d)
					seen[d.Option.Key] = true
				}
			}
		}
		if len(active) == 0 {
			for _, d := range defs {
				if d.Default || (opts.Wide && d.Wide) {
					active = append(active, d)
					seen[d.Option.Key] = true
				}
			}
		}
	}

	appliedSort := SortSpec{Column: "AGE", Ascending: true}
	if opts.Sort != nil && strings.TrimSpace(opts.Sort.Column) != "" {
		appliedSort = *opts.Sort
	}
	sortIdx := -1
	var sortExtractor func(AuditSummaryRow, time.Time) (string, sortValue)
	normSort := strings.ToLower(strings.TrimSpace(appliedSort.Column))
	for i, d := range active {
		if strings.ToLower(d.Option.Name) == normSort || d.Option.Key == normSort {
			sortIdx = i
			sortExtractor = d.Extract
			appliedSort.Column = d.Option.Name
			break
		}
	}
	if sortIdx < 0 {
		for _, d := range defs {
			if strings.ToLower(d.Option.Name) == normSort || d.Option.Key == normSort {
				sortExtractor = d.Extract
				appliedSort.Column = d.Option.Name
				break
			}
		}
	}

	type sortableAuditRow struct {
		orig AuditSummaryRow
		row  TableRow
		sv   sortValue
	}
	built := make([]sortableAuditRow, 0, len(auditRows))
	for _, r := range auditRows {
		cells := make([]string, len(active))
		var sv sortValue
		for i, d := range active {
			disp, itemSV := d.Extract(r, now)
			if opts.ScrubCell != nil {
				disp = opts.ScrubCell(d.Option.Name, disp)
			}
			cells[i] = sanitizeInlineField(disp)
			if i == sortIdx {
				sv = itemSV
			}
		}
		if sortIdx < 0 && sortExtractor != nil {
			_, sv = sortExtractor(r, now)
		}
		sev := SeverityInfo
		if !r.Rollbackable && (r.Decision == "denied" || r.Decision == "tool-denied" || r.Decision == "rejected" || r.Decision == "invalidated") {
			sev = SeverityWarning
		}
		built = append(built, sortableAuditRow{
			orig: r,
			row: TableRow{
				ID:       r.ID,
				Cells:    cells,
				Ref:      nil,
				Severity: sev,
			},
			sv: sv,
		})
	}

	sort.SliceStable(built, func(i, j int) bool {
		if cmp := compareSortValues(built[i].sv, built[j].sv, appliedSort.Ascending); cmp != 0 {
			return cmp < 0
		}
		return built[i].row.ID < built[j].row.ID
	})

	rows := make([]TableRow, 0, len(built))
	chips := make([]ActionChip, 0, 4)
	for _, item := range built {
		rows = append(rows, item.row)
		if item.orig.Rollbackable && len(chips) < 4 {
			shortID := item.orig.ID
			if len(shortID) > 16 {
				shortID = shortID[:16]
			}
			chips = append(chips, ActionChip{
				Hotkey:  fmt.Sprintf("%d", len(chips)+1),
				Label:   "Undo " + shortID,
				Command: ":undo " + item.orig.ID + " --dry-run",
				Tier:    TierLocalFast,
			})
		}
	}

	cols := make([]TableColumn, len(active))
	avail := make([]ColumnOption, 0, len(defs))
	for i, d := range active {
		cols[i] = TableColumn{Name: d.Option.Name, Key: d.Option.Key, Align: d.Option.Align}
		opt := d.Option
		opt.Visible = true
		avail = append(avail, opt)
	}
	for _, d := range defs {
		if seen[d.Option.Key] {
			continue
		}
		opt := d.Option
		opt.Visible = false
		avail = append(avail, opt)
	}

	ctxLabel := strings.TrimSpace(activeCtx)
	if ctxLabel == "" {
		ctxLabel = "none"
	}
	subtitle := fmt.Sprintf("Context %s | %d audit record(s)", ctxLabel, len(rows))
	if len(subtitleWarnings) > 0 {
		subtitle += " | Warnings: " + strings.Join(subtitleWarnings, "; ")
	}

	routerMode := strings.TrimSpace(opts.RouterMode)
	if routerMode == "" {
		routerMode = "tier0-local"
	}

	return &ViewSpec{
		Kind:       ViewDynamicTable,
		SubMode:    ViewSubModeAudit,
		Title:      "Audit Log",
		Subtitle:   subtitle,
		Tier:       TierLocalFast,
		RouterMode: routerMode,
		Columns:    cols,
		Rows:       rows,
		Chips:      chips,
		TableMeta: &TableMetadata{
			Customizable: true,
			IsAudit:      true,
			Wide:         opts.Wide,
			Sort:         &appliedSort,
			Available:    avail,
		},
	}
}

// SortDynamicTableView sorts a rendered ViewSpec in place on a cloned copy and updates TableMeta.Sort.
func SortDynamicTableView(view *ViewSpec, sortSpec SortSpec) *ViewSpec {
	if view == nil {
		return nil
	}
	cloned := *view
	cloned.Columns = slices.Clone(view.Columns)
	cloned.Rows = make([]TableRow, len(view.Rows))
	for i, r := range view.Rows {
		cp := r
		cp.Cells = slices.Clone(r.Cells)
		cloned.Rows[i] = cp
	}
	if view.TableMeta != nil {
		metaCopy := *view.TableMeta
		metaCopy.Available = slices.Clone(view.TableMeta.Available)
		cloned.TableMeta = &metaCopy
	} else {
		cloned.TableMeta = &TableMetadata{Customizable: false}
	}

	target := strings.ToLower(strings.TrimSpace(sortSpec.Column))
	sortIdx := -1
	var matchedCol TableColumn
	for i, c := range cloned.Columns {
		if strings.ToLower(c.Name) == target || strings.ToLower(c.Key) == target {
			sortIdx = i
			matchedCol = c
			break
		}
	}
	if sortIdx < 0 {
		return &cloned
	}

	sort.SliceStable(cloned.Rows, func(i, j int) bool {
		var cA, cB string
		if sortIdx < len(cloned.Rows[i].Cells) {
			cA = cloned.Rows[i].Cells[sortIdx]
		}
		if sortIdx < len(cloned.Rows[j].Cells) {
			cB = cloned.Rows[j].Cells[sortIdx]
		}
		svA := parseDynamicCellSortValue(matchedCol, cA)
		svB := parseDynamicCellSortValue(matchedCol, cB)
		if cmp := compareSortValues(svA, svB, sortSpec.Ascending); cmp != 0 {
			return cmp < 0
		}
		return cloned.Rows[i].ID < cloned.Rows[j].ID
	})
	cloned.TableMeta.Sort = &SortSpec{
		Column:    matchedCol.Name,
		Ascending: sortSpec.Ascending,
	}
	return &cloned
}

func parseDynamicCellSortValue(col TableColumn, cell string) sortValue {
	trimmed := strings.TrimSpace(cell)
	if trimmed == "" || trimmed == "-" {
		return sortValue{}
	}
	colKey := strings.ToLower(col.Key)
	if colKey == "age" && strings.EqualFold(trimmed, "static") {
		return sortValue{}
	}
	if colKey == "severity" || colKey == "sev" {
		switch strings.ToLower(trimmed) {
		case "critical":
			return sortValue{valid: true, kind: sortKindSeverity, num: 0}
		case "warning", "warn":
			return sortValue{valid: true, kind: sortKindSeverity, num: 1}
		case "info":
			return sortValue{valid: true, kind: sortKindSeverity, num: 2}
		default:
			return sortValue{valid: true, kind: sortKindSeverity, num: 3}
		}
	}
	if d, ok := parseCompactDuration(trimmed); ok {
		return durationSortVal(d.Nanoseconds(), true)
	}
	if strings.HasSuffix(trimmed, "%") {
		if f, err := strconv.ParseFloat(strings.TrimSuffix(trimmed, "%"), 64); err == nil {
			return floatSortVal(f, true)
		}
	}
	if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
		return sortValue{valid: true, kind: sortKindInt, num: n}
	}
	if numStr, denStr, isRatio := strings.Cut(trimmed, "/"); isRatio {
		num, errN := strconv.ParseInt(numStr, 10, 64)
		den, errD := strconv.ParseInt(denStr, 10, 64)
		if errN == nil && errD == nil {
			return ratioSortVal(num, den, trimmed)
		}
	}
	if m, ok := ParseQuantityMilliCPU(trimmed); ok && strings.HasSuffix(trimmed, "m") {
		return sortValue{valid: true, kind: sortKindInt, num: m}
	}
	if b, ok := ParseQuantityBytes(trimmed); ok {
		return sortValue{valid: true, kind: sortKindInt, num: b}
	}
	return stringSortVal(trimmed)
}

func parseCompactDuration(s string) (time.Duration, bool) {
	if len(s) < 2 {
		return 0, false
	}
	unit := s[len(s)-1]
	n, err := strconv.ParseInt(s[:len(s)-1], 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	switch unit {
	case 's':
		return time.Duration(n) * time.Second, true
	case 'm':
		return time.Duration(n) * time.Minute, true
	case 'h':
		return time.Duration(n) * time.Hour, true
	case 'd':
		return time.Duration(n) * 24 * time.Hour, true
	default:
		return 0, false
	}
}

func tableColumns(names ...string) []TableColumn {
	cols := make([]TableColumn, 0, len(names))
	for _, n := range names {
		cols = append(cols, TableColumn{Name: n, Key: strings.ToLower(n)})
	}
	return cols
}

func valueAt(m map[string]any, path ...string) any {
	var cur any = m
	for _, p := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[p]
	}
	return cur
}

func stringAt(m map[string]any, path ...string) string {
	switch v := valueAt(m, path...).(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

func sliceAt(m map[string]any, path ...string) []any {
	s, _ := valueAt(m, path...).([]any)
	return s
}

func toInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		return int64(n), true
	case float32:
		return int64(n), true
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	default:
		return 0, false
	}
}
