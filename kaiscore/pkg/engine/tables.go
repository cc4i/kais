package engine

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

var clusterScopedResources = map[string]bool{
	"nodes":                           true,
	"namespaces":                      true,
	"persistentvolumes":               true,
	"clusterroles":                    true,
	"clusterrolebindings":             true,
	"storageclasses":                  true,
	"ingressclasses":                  true,
	"priorityclasses":                 true,
	"customresourcedefinitions":       true,
	"validatingwebhookconfigurations": true,
	"mutatingwebhookconfigurations":   true,
	"apiservices":                     true,
	"csidrivers":                      true,
	"csinodes":                        true,
	"runtimeclasses":                  true,
	"volumeattachments":               true,
}

// IsClusterScopedGVR reports whether gvr names a cluster-scoped Kubernetes resource,
// in which case namespace filters must be cleared before listing.
func IsClusterScopedGVR(gvr GVR) bool {
	return clusterScopedResources[strings.ToLower(strings.TrimSpace(gvr.Resource))]
}

// FormatResourceTable renders a resource-aware DynamicTableView with kubectl-like columns
// for Nodes, Pods, Deployments, Services, and a generic fallback for all other kinds.
func FormatResourceTable(title string, gvr GVR, docs []ResourceDoc, tier RoutingTier) *ViewSpec {
	if strings.TrimSpace(title) == "" {
		title = gvr.Resource
	}
	if strings.TrimSpace(title) == "" {
		title = "Resources"
	}
	sorted := append([]ResourceDoc(nil), docs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Ref.Namespace != sorted[j].Ref.Namespace {
			return sorted[i].Ref.Namespace < sorted[j].Ref.Namespace
		}
		return sorted[i].Ref.Name < sorted[j].Ref.Name
	})

	var (
		cols []TableColumn
		cell func(ResourceDoc) []string
	)
	switch strings.ToLower(gvr.Resource) {
	case "nodes":
		cols = tableColumns("NAME", "STATUS", "ROLES", "VERSION")
		cell = nodeCells
	case "pods":
		cols = tableColumns("NAMESPACE", "NAME", "READY", "STATUS", "RESTARTS", "NODE")
		cell = podCells
	case "deployments":
		cols = tableColumns("NAMESPACE", "NAME", "READY", "UP-TO-DATE", "AVAILABLE")
		cell = deploymentCells
	case "services":
		cols = tableColumns("NAMESPACE", "NAME", "TYPE", "CLUSTER-IP", "PORTS")
		cell = serviceCells
	default:
		if IsClusterScopedGVR(gvr) {
			cols = tableColumns("NAME", "KIND", "STATUS")
			cell = func(d ResourceDoc) []string { return []string{d.Ref.Name, d.Kind, genericStatus(d)} }
		} else {
			cols = tableColumns("NAMESPACE", "NAME", "KIND", "STATUS")
			cell = func(d ResourceDoc) []string { return []string{d.Ref.Namespace, d.Ref.Name, d.Kind, genericStatus(d)} }
		}
	}

	rows := make([]TableRow, 0, len(sorted))
	for _, d := range sorted {
		ref := d.Ref
		rows = append(rows, TableRow{ID: d.Ref.FQN(), Cells: cell(d), Ref: &ref})
	}
	return &ViewSpec{
		Kind:     ViewDynamicTable,
		Title:    title,
		Subtitle: fmt.Sprintf("%s (%d item(s))", gvr.String(), len(sorted)),
		Tier:     tier,
		Columns:  cols,
		Rows:     rows,
		Chips: []ActionChip{
			{Hotkey: "1", Label: "Run Health Scan", Command: "health", Tier: TierLocalFast},
			{Hotkey: "2", Label: "Upgrade Check", Command: "upgrade-check", Tier: TierLocalFast},
		},
	}
}

func tableColumns(names ...string) []TableColumn {
	cols := make([]TableColumn, 0, len(names))
	for _, n := range names {
		cols = append(cols, TableColumn{Name: n, Key: strings.ToLower(n)})
	}
	return cols
}

func nodeCells(d ResourceDoc) []string {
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
	var roles []string
	for k := range d.Labels {
		if r, ok := strings.CutPrefix(k, "node-role.kubernetes.io/"); ok && r != "" {
			roles = append(roles, r)
		}
	}
	sort.Strings(roles)
	roleText := "<none>"
	if len(roles) > 0 {
		roleText = strings.Join(roles, ",")
	}
	return []string{d.Ref.Name, status, roleText, stringAt(d.Raw, "status", "nodeInfo", "kubeletVersion")}
}

func podCells(d ResourceDoc) []string {
	statuses := sliceAt(d.Raw, "status", "containerStatuses")
	total := len(sliceAt(d.Raw, "spec", "containers"))
	if len(statuses) > total {
		total = len(statuses)
	}
	ready := 0
	var restarts int64
	reason := ""
	for _, s := range statuses {
		sm, ok := s.(map[string]any)
		if !ok {
			continue
		}
		if b, ok := sm["ready"].(bool); ok && b {
			ready++
		}
		if n, ok := toInt64(sm["restartCount"]); ok {
			restarts += n
		}
		if reason == "" {
			if r := stringAt(sm, "state", "waiting", "reason"); r != "" {
				reason = r
			} else if r := stringAt(sm, "state", "terminated", "reason"); r != "" {
				reason = r
			}
		}
	}
	status := ""
	switch {
	case stringAt(d.Raw, "metadata", "deletionTimestamp") != "":
		status = "Terminating"
	case reason != "":
		status = reason
	case stringAt(d.Raw, "status", "reason") != "":
		status = stringAt(d.Raw, "status", "reason")
	default:
		status = stringAt(d.Raw, "status", "phase")
	}
	if status == "" {
		status = "Unknown"
	}
	return []string{
		d.Ref.Namespace,
		d.Ref.Name,
		fmt.Sprintf("%d/%d", ready, total),
		status,
		strconv.FormatInt(restarts, 10),
		stringAt(d.Raw, "spec", "nodeName"),
	}
}

func deploymentCells(d ResourceDoc) []string {
	desired := int64(1)
	if spec, ok := d.Raw["spec"].(map[string]any); ok {
		if v, present := spec["replicas"]; present {
			if n, ok := toInt64(v); ok {
				desired = n
			}
		}
	}
	readyN, _ := toInt64(valueAt(d.Raw, "status", "readyReplicas"))
	updated, _ := toInt64(valueAt(d.Raw, "status", "updatedReplicas"))
	available, _ := toInt64(valueAt(d.Raw, "status", "availableReplicas"))
	return []string{
		d.Ref.Namespace,
		d.Ref.Name,
		fmt.Sprintf("%d/%d", readyN, desired),
		strconv.FormatInt(updated, 10),
		strconv.FormatInt(available, 10),
	}
}

func serviceCells(d ResourceDoc) []string {
	svcType := stringAt(d.Raw, "spec", "type")
	if svcType == "" {
		svcType = "ClusterIP"
	}
	clusterIP := stringAt(d.Raw, "spec", "clusterIP")
	if clusterIP == "" {
		clusterIP = "<none>"
	}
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
	portText := "<none>"
	if len(ports) > 0 {
		portText = strings.Join(ports, ",")
	}
	return []string{d.Ref.Namespace, d.Ref.Name, svcType, clusterIP, portText}
}

func genericStatus(d ResourceDoc) string {
	if phase := stringAt(d.Raw, "status", "phase"); phase != "" {
		return phase
	}
	return "-"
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
