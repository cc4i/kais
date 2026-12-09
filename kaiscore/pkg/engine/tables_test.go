package engine_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

func rowCells(t *testing.T, v *engine.ViewSpec) [][]string {
	t.Helper()
	if v == nil {
		t.Fatal("nil ViewSpec")
	}
	if err := v.Validate(); err != nil {
		t.Fatalf("ViewSpec.Validate: %v", err)
	}
	out := make([][]string, 0, len(v.Rows))
	for _, r := range v.Rows {
		if len(r.Cells) != len(v.Columns) {
			t.Fatalf("row %q has %d cells, want %d columns", r.ID, len(r.Cells), len(v.Columns))
		}
		out = append(out, r.Cells)
	}
	return out
}

func columnNames(v *engine.ViewSpec) []string {
	out := make([]string, 0, len(v.Columns))
	for _, c := range v.Columns {
		out = append(out, c.Name)
	}
	return out
}

func TestIsClusterScopedGVR(t *testing.T) {
	t.Parallel()
	for _, gvr := range []engine.GVR{
		engine.GVRNodes, engine.GVRNamespaces, engine.GVRPersistentVolumes,
		engine.GVRClusterRoleBindings, engine.GVRCustomResourceDefs,
		engine.GVRValidatingWebhooks, engine.GVRMutatingWebhooks,
		{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"},
		{Group: "storage.k8s.io", Version: "v1", Resource: "storageclasses"},
		{Group: "networking.k8s.io", Version: "v1", Resource: "ingressclasses"},
		{Group: "scheduling.k8s.io", Version: "v1", Resource: "priorityclasses"},
		engine.GVRGatewayClasses,
		engine.GVRNetworkLoggings,
	} {
		if !engine.IsClusterScopedGVR(gvr) {
			t.Errorf("IsClusterScopedGVR(%s) = false, want true", gvr)
		}
	}
	for _, gvr := range []engine.GVR{
		engine.GVRPods, engine.GVRDeployments, engine.GVRServices, engine.GVRSecrets,
		engine.GVRGateways, engine.GVRHTTPRoutes, engine.GVRGRPCRoutes, engine.GVRReferenceGrants,
		engine.GVRFQDNNetworkPolicies, engine.GVRFQDNNetworkPoliciesV1Alpha1,
		engine.GVRServiceNetworkEndpointGroups, engine.GVRServiceNetworkEndpointGroupsV1Beta1,
	} {
		if engine.IsClusterScopedGVR(gvr) {
			t.Errorf("IsClusterScopedGVR(%s) = true, want false", gvr)
		}
	}
}

func TestFormatResourceTableNodes(t *testing.T) {
	t.Parallel()
	docs := []engine.ResourceDoc{
		{
			Kind:   "Node",
			Ref:    engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "node-2"},
			Labels: map[string]string{"node-role.kubernetes.io/worker": "", "node-role.kubernetes.io/edge": ""},
			Raw: map[string]any{
				"spec": map[string]any{"unschedulable": true},
				"status": map[string]any{
					"nodeInfo":   map[string]any{"kubeletVersion": "v1.34.0"},
					"conditions": []any{map[string]any{"type": "Ready", "status": "False"}},
				},
			},
		},
		{
			Kind:   "Node",
			Ref:    engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "node-1"},
			Labels: map[string]string{"node-role.kubernetes.io/control-plane": ""},
			Raw: map[string]any{
				"spec": map[string]any{"unschedulable": false},
				"status": map[string]any{
					"nodeInfo":   map[string]any{"kubeletVersion": "v1.34.0"},
					"conditions": []any{map[string]any{"type": "MemoryPressure", "status": "False"}, map[string]any{"type": "Ready", "status": "True"}},
				},
			},
		},
		{
			Kind: "Node",
			Ref:  engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "node-3"},
			Raw: map[string]any{
				"status": map[string]any{"nodeInfo": map[string]any{"kubeletVersion": "v1.33.2"}},
			},
		},
	}
	v := engine.FormatResourceTable("NO (prod-gke)", engine.GVRNodes, docs, engine.TierLocalFast)
	if v.Title != "NO (prod-gke)" || v.Tier != engine.TierLocalFast || v.Kind != engine.ViewDynamicTable {
		t.Fatalf("unexpected view header: %+v", v)
	}
	if got, want := columnNames(v), []string{"NAME", "STATUS", "ROLES", "CPU", "MEM", "VERSION", "AGE"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("columns = %v, want %v", got, want)
	}
	want := [][]string{
		{"node-1", "Ready", "control-plane", "-", "-", "v1.34.0", "-"},
		{"node-2", "NotReady,SchedulingDisabled", "edge,worker", "-", "-", "v1.34.0", "-"},
		{"node-3", "Unknown", "<none>", "-", "-", "v1.33.2", "-"},
	}
	if got := rowCells(t, v); !reflect.DeepEqual(got, want) {
		t.Fatalf("rows = %v, want %v", got, want)
	}
	if v.Rows[0].Ref == nil || v.Rows[0].Ref.Name != "node-1" {
		t.Errorf("expected row Ref populated, got %+v", v.Rows[0].Ref)
	}
}

func TestFormatResourceTablePodsDeploymentsServicesGeneric(t *testing.T) {
	t.Parallel()

	pods := []engine.ResourceDoc{
		{
			Kind: "Pod",
			Ref:  engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-term"},
			Raw:  map[string]any{"metadata": map[string]any{"deletionTimestamp": "2026-12-01T00:00:00Z"}},
		},
		{
			Kind: "Pod",
			Ref:  engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-1"},
			Raw: map[string]any{
				"spec": map[string]any{"nodeName": "node-1", "containers": []any{map[string]any{"name": "app"}, map[string]any{"name": "sidecar"}}},
				"status": map[string]any{
					"phase": "Running",
					"containerStatuses": []any{
						map[string]any{"name": "app", "ready": false, "restartCount": float64(3), "state": map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff"}}},
						map[string]any{"name": "sidecar", "ready": true, "restartCount": int64(0), "state": map[string]any{"running": map[string]any{}}},
					},
				},
			},
		},
	}
	pv := engine.FormatResourceTable("PO (prod)", engine.GVRPods, pods, engine.TierLocalFast)
	if got, want := columnNames(pv), []string{"NAME", "READY", "STATUS", "RESTARTS", "CPU", "MEM", "AGE"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("pod columns = %v, want %v", got, want)
	}
	wantPods := [][]string{
		{"api-1", "1/2", "CrashLoopBackOff", "3", "-", "-", "-"},
		{"api-term", "0/0", "Terminating", "0", "-", "-", "-"},
	}
	if got := rowCells(t, pv); !reflect.DeepEqual(got, wantPods) {
		t.Fatalf("pod rows = %v, want %v", got, wantPods)
	}

	deploys := []engine.ResourceDoc{
		{
			Kind: "Deployment",
			Ref:  engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "checkout-api"},
			Raw:  map[string]any{"spec": map[string]any{}, "status": map[string]any{"readyReplicas": int64(1), "updatedReplicas": int64(1), "availableReplicas": float64(1)}},
		},
		{
			Kind: "Deployment",
			Ref:  engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "scaled-zero"},
			Raw:  map[string]any{"spec": map[string]any{"replicas": int64(0)}, "status": map[string]any{}},
		},
	}
	dv := engine.FormatResourceTable("DEPLOY (prod)", engine.GVRDeployments, deploys, engine.TierLocalFast)
	if got, want := columnNames(dv), []string{"NAME", "READY", "UP-TO-DATE", "AVAILABLE", "AGE"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("deployment columns = %v, want %v", got, want)
	}
	wantDeploys := [][]string{
		{"checkout-api", "1/1", "1", "1", "-"},
		{"scaled-zero", "0/0", "0", "0", "-"},
	}
	if got := rowCells(t, dv); !reflect.DeepEqual(got, wantDeploys) {
		t.Fatalf("deployment rows = %v, want %v", got, wantDeploys)
	}

	svcs := []engine.ResourceDoc{
		{
			Kind: "Service",
			Ref:  engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "checkout"},
			Raw: map[string]any{"spec": map[string]any{
				"clusterIP": "10.96.0.10",
				"ports": []any{
					map[string]any{"port": int64(80), "protocol": "TCP"},
					map[string]any{"port": float64(443), "nodePort": int64(30443)},
				},
			}},
		},
		{
			Kind: "Service",
			Ref:  engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "headless"},
			Raw:  map[string]any{"spec": map[string]any{"clusterIP": "None"}},
		},
	}
	sv := engine.FormatResourceTable("SVC (prod)", engine.GVRServices, svcs, engine.TierLocalFast)
	if got, want := columnNames(sv), []string{"NAME", "TYPE", "CLUSTER-IP", "EXTERNAL-IP", "PORTS", "AGE"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("service columns = %v, want %v", got, want)
	}
	wantSvcs := [][]string{
		{"checkout", "ClusterIP", "10.96.0.10", "<none>", "80/TCP,443:30443/TCP", "-"},
		{"headless", "ClusterIP", "None", "<none>", "<none>", "-"},
	}
	if got := rowCells(t, sv); !reflect.DeepEqual(got, wantSvcs) {
		t.Fatalf("service rows = %v, want %v", got, wantSvcs)
	}

	widgetGVR := engine.GVR{Group: "example.io", Version: "v1", Resource: "widgets"}
	gv := engine.FormatResourceTable("", widgetGVR, []engine.ResourceDoc{{
		Kind: "Widget",
		Ref:  engine.ResourceRef{Group: "example.io", Version: "v1", Resource: "widgets", Namespace: "prod", Name: "widget-1"},
		Raw:  map[string]any{"status": map[string]any{"phase": "Ready"}},
	}}, engine.TierSystem2Deep)
	if gv.Title != "widgets" {
		t.Errorf("empty title fallback = %q, want %q", gv.Title, "widgets")
	}
	if got, want := columnNames(gv), []string{"NAME", "KIND", "STATUS", "AGE"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("generic columns = %v, want %v", got, want)
	}
	if got, want := rowCells(t, gv), [][]string{{"widget-1", "Widget", "Ready", "-"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("generic rows = %v, want %v", got, want)
	}

	nsv := engine.FormatResourceTable("NS", engine.GVRNamespaces, []engine.ResourceDoc{{
		Kind: "Namespace",
		Ref:  engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: "prod"},
		Raw:  map[string]any{"status": map[string]any{"phase": "Active"}},
	}}, engine.TierLocalFast)
	if got, want := columnNames(nsv), []string{"NAME", "STATUS", "AGE"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("namespace columns = %v, want %v", got, want)
	}
	if !strings.Contains(nsv.Subtitle, "1 item") {
		t.Errorf("subtitle = %q, want item count", nsv.Subtitle)
	}
}

func TestSharedViewBuilders(t *testing.T) {
	t.Parallel()

	rep := &engine.HealthReport{
		Score: 72,
		Findings: []engine.Finding{{
			ID: "f1", Analyzer: "pod_crash_oom", Severity: engine.SeverityCritical,
			Resource: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-1"},
			Title:    "OOMKilled", Message: "container app OOMKilled",
		}},
	}
	hv := engine.FormatHealthView(rep, "Cluster Health Report", engine.TierLocalFast, "tier0-local", nil)
	if hv.Health != rep || len(hv.Rows) != 1 || hv.RouterMode != "tier0-local" || len(hv.Chips) == 0 {
		t.Fatalf("unexpected health view: %+v", hv)
	}
	if err := hv.Validate(); err != nil {
		t.Fatalf("health view invalid: %v", err)
	}

	perf := &engine.AppPerformanceReport{Target: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"}, Summary: "ok"}
	five := []engine.ActionChip{
		{Hotkey: "1", Label: "a", Command: "health", Tier: engine.TierLocalFast},
		{Hotkey: "2", Label: "b", Command: "health", Tier: engine.TierLocalFast},
		{Hotkey: "3", Label: "c", Command: "health", Tier: engine.TierLocalFast},
		{Hotkey: "4", Label: "d", Command: "health", Tier: engine.TierLocalFast},
		{Hotkey: "5", Label: "e", Command: "health", Tier: engine.TierLocalFast},
	}
	pv := engine.FormatPerfView(perf, engine.TierSystem2Deep, "gemini/gemini-4-neon", five)
	if pv.Kind != engine.ViewPerformanceCanvas || len(pv.Chips) != 4 || pv.Performance != perf {
		t.Fatalf("unexpected perf view: %+v", pv)
	}

	bv := &engine.BlastRadiusView{Root: perf.Target, Direction: "top-down", Nodes: []engine.GraphNode{{ID: "n1"}}}
	gv := engine.FormatGraphView(bv, engine.TierLocalFast, "tier0-local", nil)
	if gv.Kind != engine.ViewTopologyGraph || gv.Graph != bv || !strings.Contains(gv.Subtitle, "1 node") {
		t.Fatalf("unexpected graph view: %+v", gv)
	}

	lr := &engine.LogAnomalyReport{Target: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-1"}, ErrorLines: 3, ErrorRatePerMin: 1.5, P95Ms: 412}
	lv := engine.FormatLogAnomalyView(lr, engine.TierSystem2Deep, "anthropic/claude-opus-5-5", nil)
	if lv.Kind != engine.ViewLogAnomaly || lv.LogAnomalies != lr || !strings.Contains(lv.Title, "prod/api-1") {
		t.Fatalf("unexpected log view: %+v", lv)
	}
	if err := lv.Validate(); err != nil {
		t.Fatalf("log view invalid: %v", err)
	}

	ctxs := []engine.ContextInfo{{Name: "dev-gke", Cluster: "gke-dev", Active: true}, {Name: "prod-gke", Cluster: "gke-prod"}}
	cv := engine.FormatContextsView("Kube Contexts", "local kubeconfig", ctxs, func(name string) engine.PolicyMode {
		if name == "prod-gke" {
			return engine.PolicyObserve
		}
		return engine.PolicyPropose
	}, engine.TierLocalFast, "tier0-local")
	if got, want := columnNames(cv), []string{"ACTIVE", "CONTEXT", "CLUSTER", "POLICY"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("contexts columns = %v, want %v", got, want)
	}
	wantCtx := [][]string{{"*", "dev-gke", "gke-dev", "propose"}, {"", "prod-gke", "gke-prod", "observe"}}
	if got := rowCells(t, cv); !reflect.DeepEqual(got, wantCtx) {
		t.Fatalf("contexts rows = %v, want %v", got, wantCtx)
	}
	nilPolicy := engine.FormatContextsView("Kube Contexts", "", ctxs, nil, engine.TierLocalFast, "")
	if nilPolicy.Rows[0].Cells[3] != "" {
		t.Errorf("nil policyLookup should render empty POLICY, got %q", nilPolicy.Rows[0].Cells[3])
	}
}

func TestFormatPerfAndGraphDefaultChipsPreserveNamespaceAndResource(t *testing.T) {
	t.Parallel()

	perfProd := &engine.AppPerformanceReport{
		Target: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"},
	}
	pvProd := engine.FormatPerfView(perfProd, engine.TierLocalFast, "tier0-local", nil)
	if pvProd.Chips[0].Command != "topo api -n prod" {
		t.Fatalf("FormatPerfView default chip = %q, want %q", pvProd.Chips[0].Command, "topo api -n prod")
	}

	gvProd := engine.FormatGraphView(&engine.BlastRadiusView{Root: perfProd.Target}, engine.TierLocalFast, "tier0-local", nil)
	if gvProd.Chips[0].Command != "perf api -n prod" {
		t.Fatalf("FormatGraphView default chip = %q, want %q", gvProd.Chips[0].Command, "perf api -n prod")
	}

	perfPod := &engine.AppPerformanceReport{
		Target: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "api-1"},
	}
	pvPod := engine.FormatPerfView(perfPod, engine.TierLocalFast, "tier0-local", nil)
	if pvPod.Chips[0].Command != "topo pods/api-1 -n payments" {
		t.Fatalf("FormatPerfView non-deploy chip = %q, want %q", pvPod.Chips[0].Command, "topo pods/api-1 -n payments")
	}
	gvPod := engine.FormatGraphView(&engine.BlastRadiusView{Root: perfPod.Target}, engine.TierLocalFast, "tier0-local", nil)
	if gvPod.Chips[0].Command != "perf pods/api-1 -n payments" {
		t.Fatalf("FormatGraphView non-deploy chip = %q, want %q", gvPod.Chips[0].Command, "perf pods/api-1 -n payments")
	}

	pvNoNS := engine.FormatPerfView(&engine.AppPerformanceReport{
		Target: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Name: "api"},
	}, engine.TierLocalFast, "tier0-local", nil)
	if pvNoNS.Chips[0].Command != "topo api" {
		t.Fatalf("FormatPerfView no-ns chip = %q, want %q", pvNoNS.Chips[0].Command, "topo api")
	}
}

func TestFormatDashViewsAndCockpitValidation(t *testing.T) {
	t.Parallel()

	healthRep := &engine.HealthReport{
		ClusterContext: "prod-gke",
		Namespace:      "payments",
		Score:          65,
		Findings: []engine.Finding{
			{
				ID:       "f1",
				Analyzer: "pod_crash_oom",
				Severity: engine.SeverityCritical,
				Resource: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "api-0"},
				Title:    "CrashLoopBackOff",
				Message:  "restarting rapidly",
			},
		},
		Incidents: []engine.Incident{
			{ID: "inc1", Severity: engine.SeverityCritical, Summary: "payments degraded"},
		},
	}

	sreView := engine.FormatDashSREView(healthRep, 18, "tier0-local")
	if err := sreView.Validate(); err != nil {
		t.Fatalf("FormatDashSREView Validate: %v", err)
	}
	if sreView.Cockpit == nil || sreView.Cockpit.Kind != "sre" || len(sreView.Cockpit.KPIs) != 4 {
		t.Fatalf("unexpected SRE cockpit summary: %+v", sreView.Cockpit)
	}

	computeKPIs := []engine.CockpitKPI{
		{Label: "CFS THROTTLE", Value: "48.0%", Pct: 48, HasBar: true, Severity: engine.SeverityWarning},
		{Label: "MEM HEADROOM", Value: "18.0%", Pct: 82, HasBar: true, Severity: engine.SeverityCritical},
		{Label: "OOMKILLS 24H", Value: "5", Severity: engine.SeverityCritical},
		{Label: "HPA SATURATION", Value: "100%", Pct: 100, HasBar: true, Severity: engine.SeverityCritical},
	}
	compRows := []engine.TableRow{
		{ID: "api", Cells: []string{"payments/api", "48.0%", "18.0%", "5", "100%", "1"}, Severity: engine.SeverityCritical},
	}
	compView := engine.FormatDashComputeView("payments", compRows, computeKPIs, []string{"metrics-server unavailable"}, "tier0-local")
	if err := compView.Validate(); err != nil {
		t.Fatalf("FormatDashComputeView Validate: %v", err)
	}
	if compView.Cockpit == nil || compView.Cockpit.Kind != "compute" || len(compView.Cockpit.DegradedSources) != 1 {
		t.Fatalf("unexpected Compute cockpit: %+v", compView.Cockpit)
	}

	bv := &engine.BlastRadiusView{
		Root:      engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "payments", Name: "api"},
		Direction: "top-down",
		Nodes: []engine.GraphNode{
			{ID: "ing/payments/web", Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses", Namespace: "payments", Name: "web"}},
			{ID: "svc/payments/api", Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "payments", Name: "api"}, ZeroEndpoints: true},
		},
		Edges: []engine.GraphEdge{
			{From: "ing/payments/web", To: "svc/payments/api", Relation: "routes-to", Broken: true},
		},
	}
	topoView := engine.FormatDashTopoView(bv, "tier0-local")
	if err := topoView.Validate(); err != nil || topoView.Cockpit == nil || topoView.Cockpit.Kind != "topo" {
		t.Fatalf("unexpected Topo cockpit: %+v err=%v", topoView, err)
	}

	netView := engine.FormatDashNetView(healthRep, bv, "tier0-local")
	if err := netView.Validate(); err != nil {
		t.Fatalf("FormatDashNetView Validate: %v", err)
	}
	if netView.Kind != engine.ViewTopologyGraph || netView.Cockpit == nil || netView.Cockpit.Kind != "net" || len(netView.Cockpit.KPIs) != 4 {
		t.Fatalf("unexpected Net cockpit: %+v", netView)
	}
}

func TestFormatModelsAndPolicyViews(t *testing.T) {
	t.Parallel()

	models := []engine.ModelProfileInfo{
		{
			Profile:  "deep-neon",
			Role:     engine.ModelRoleKopilot,
			Provider: "gemini",
			Model:    "gemini-3.8-flash",
			Active:   true,
			Ready:    true,
			Status:   "active",
		},
		{
			Profile:  "local",
			Role:     engine.ModelRoleKopilot,
			Provider: "openai-compat",
			Model:    "gemma-4-26b-a4b-it",
			Active:   false,
			Ready:    true,
			Status:   "ready",
		},
		{
			Profile:  "off",
			Role:     engine.ModelRoleRouter,
			Provider: "none",
			Model:    "off",
			Active:   false,
			Ready:    true,
			Status:   "disabled",
		},
	}
	mv := engine.FormatModelsView("", "Configured kais.yaml profiles", models, engine.TierLocalFast, "tier0-local")
	if mv.Title != "AI Models" {
		t.Errorf("default FormatModelsView title = %q, want AI Models", mv.Title)
	}
	if got, want := columnNames(mv), []string{"ACTIVE", "PROFILE", "ROLE", "PROVIDER", "MODEL", "STATUS"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("FormatModelsView columns = %v, want %v", got, want)
	}
	wantModelCells := [][]string{
		{"*", "deep-neon", "kopilot", "gemini", "gemini-3.8-flash", "active"},
		{"", "local", "kopilot", "openai-compat", "gemma-4-26b-a4b-it", "ready"},
		{"", "off", "router", "none", "off", "disabled"},
	}
	if got := rowCells(t, mv); !reflect.DeepEqual(got, wantModelCells) {
		t.Fatalf("FormatModelsView rows = %v, want %v", got, wantModelCells)
	}
	for i, r := range mv.Rows {
		if r.Ref != nil {
			t.Errorf("FormatModelsView row[%d].Ref = %+v, want nil", i, r.Ref)
		}
	}

	pv := engine.FormatPolicyView("", "", "prod-gke", engine.PolicyPropose, false, engine.TierLocalFast, "tier0-local")
	if pv.Title != "Policy Modes" {
		t.Errorf("default FormatPolicyView title = %q, want Policy Modes", pv.Title)
	}
	if got, want := columnNames(pv), []string{"ACTIVE", "MODE", "ACCESS", "DESCRIPTION"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("FormatPolicyView columns = %v, want %v", got, want)
	}
	cells := rowCells(t, pv)
	if len(cells) != 3 {
		t.Fatalf("FormatPolicyView row count = %d, want 3", len(cells))
	}
	if cells[0][0] != "" || cells[1][0] != "*" || cells[1][1] != "propose" || cells[2][0] != "" {
		t.Fatalf("FormatPolicyView active highlight unexpected: %v", cells)
	}
	for i, r := range pv.Rows {
		if r.Ref != nil {
			t.Errorf("FormatPolicyView row[%d].Ref = %+v, want nil", i, r.Ref)
		}
	}

	roPV := engine.FormatPolicyView("Policy Modes", "", "prod-gke", engine.PolicyObserve, true, engine.TierLocalFast, "tier0-local")
	if !strings.Contains(roPV.Subtitle, "--readonly") {
		t.Errorf("readOnly FormatPolicyView subtitle = %q, want --readonly note", roPV.Subtitle)
	}
	roCells := rowCells(t, roPV)
	if roCells[0][0] != "*" || !strings.Contains(strings.ToLower(roCells[1][2]), "readonly") {
		t.Fatalf("readOnly FormatPolicyView rows = %v, want observe active & readonly lock note", roCells)
	}
}

func TestFormatDashNetViewWithSignalsAndFlowsView(t *testing.T) {
	t.Parallel()

	// Compile-time interface shape checks for Milestone 013 optional contracts.
	var (
		_    engine.NetworkTelemetryProvider
		_    engine.NetworkFlowProvider
		_    engine.HubbleProbeProvider
		_    engine.AirgapConfigurable
		caps engine.ServerCapabilities
		perf engine.AppPerformanceReport
	)
	_, _, _, _ = caps.DataplaneV2, caps.FQDNNetworkPolicy, caps.NetworkLogging, caps.HubbleRelay
	_ = perf.NetworkSignals

	healthRep := &engine.HealthReport{Namespace: "prod"}
	bv := &engine.BlastRadiusView{
		Root:      engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "checkout"},
		Direction: "top-down",
		Nodes: []engine.GraphNode{
			{ID: "svc/prod/checkout", Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "checkout"}, ZeroEndpoints: true},
		},
	}

	// 1. Live DPv2 signals + Hubble available -> 4 KPIs, Trace Drops chip, valid ViewSpec.
	sig := &engine.NetworkSignals{
		Available:        true,
		Source:           "anetd-metrics",
		DropRatePerS:     12.5,
		TCPRSTRatePerS:   4.0,
		HealthyAnetdPods: 3,
		TotalAnetdPods:   3,
		TopDropReasons:   []engine.DropReasonCount{{Reason: "POLICY_DENIED", Total: 25}},
	}
	netLive := engine.FormatDashNetViewWithSignals(healthRep, bv, sig, true, "tier0-local")
	if err := netLive.Validate(); err != nil {
		t.Fatalf("FormatDashNetViewWithSignals Validate: %v", err)
	}
	if netLive.Cockpit == nil || len(netLive.Cockpit.KPIs) != 4 {
		t.Fatalf("netLive KPIs = %+v, want 4", netLive.Cockpit)
	}
	wantLabels := []string{"POLICY DROPS/S", "TCP RST/S", "ANETD HEALTH", "ZERO-EP SVCS"}
	for i, want := range wantLabels {
		if netLive.Cockpit.KPIs[i].Label != want {
			t.Errorf("KPI[%d].Label = %q, want %q", i, netLive.Cockpit.KPIs[i].Label, want)
		}
	}
	if netLive.Cockpit.KPIs[0].Severity != engine.SeverityCritical {
		t.Errorf("POLICY DROPS/S severity = %q, want critical", netLive.Cockpit.KPIs[0].Severity)
	}
	if len(netLive.Chips) != 4 || netLive.Chips[3].Label != "Trace Drops" || netLive.Chips[3].Command != ":flows --verdict DROPPED" {
		t.Errorf("netLive chips = %+v, want chip[3]=Trace Drops", netLive.Chips)
	}

	// 2. Degraded DPv2 signals + Hubble unavailable -> DegradedSources surfaced, Services chip fallback.
	degSig := &engine.NetworkSignals{
		Available:      false,
		Source:         "unavailable",
		DegradedReason: "kube-system pods/proxy denied (Autopilot RBAC); configure MCPPresetPrometheus for GMP PromQL",
	}
	netDeg := engine.FormatDashNetViewWithSignals(healthRep, bv, degSig, false, "tier0-local")
	if err := netDeg.Validate(); err != nil {
		t.Fatalf("degraded FormatDashNetViewWithSignals Validate: %v", err)
	}
	if len(netDeg.Cockpit.DegradedSources) != 1 || !strings.Contains(netDeg.Subtitle, "pods/proxy denied") {
		t.Errorf("expected degraded reason in Cockpit.DegradedSources & Subtitle: cockpit=%+v subtitle=%q", netDeg.Cockpit, netDeg.Subtitle)
	}
	if len(netDeg.Chips) != 4 || netDeg.Chips[3].Command != ":svc" {
		t.Errorf("degraded net chips = %+v, want chip[3]=:svc", netDeg.Chips)
	}

	// 3. FormatFlowsView contract: TIME, VERDICT, DIRECTION, SOURCE, DESTINATION, L4/L7, REASON + TableMeta.
	snap := &engine.FlowSnapshot{
		Available:       true,
		Source:          "hubble-grpc",
		DNSAvailable:    true,
		HTTPL7Available: false,
		Flows: []engine.NetworkFlow{
			{
				Verdict:     "DROPPED",
				Direction:   "EGRESS",
				Source:      "prod/checkout-1",
				Destination: "api.github.com:443",
				Protocol:    "TCP",
				Port:        443,
				DropReason:  "POLICY_DENIED",
			},
			{
				Verdict:     "FORWARDED",
				Direction:   "INGRESS",
				Source:      "prod/web-1",
				Destination: "prod/checkout-1",
				Protocol:    "DNS",
				Port:        53,
				L7Summary:   "payments.internal NXDOMAIN",
			},
		},
	}
	flowsView := engine.FormatFlowsView(snap, "prod", "checkout", engine.TierLocalFast, "tier0-local", nil)
	if err := flowsView.Validate(); err != nil {
		t.Fatalf("FormatFlowsView Validate: %v", err)
	}
	if got, want := columnNames(flowsView), []string{"TIME", "VERDICT", "DIRECTION", "SOURCE", "DESTINATION", "L4/L7", "REASON"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("FormatFlowsView columns = %v, want %v", got, want)
	}
	if flowsView.TableMeta == nil || flowsView.TableMeta.ViewKey != "flows" || flowsView.TableMeta.Customizable {
		t.Fatalf("FormatFlowsView TableMeta = %+v, want ViewKey=flows Customizable=false", flowsView.TableMeta)
	}
	if len(flowsView.Rows) != 2 || flowsView.Rows[0].Severity != engine.SeverityCritical || flowsView.Rows[0].Cells[1] != "DROPPED" {
		t.Fatalf("FormatFlowsView rows = %+v", flowsView.Rows)
	}
}

func TestSortDynamicTableViewAGESortsStaticAndDashLastInAscAndDescWithoutAffectingOtherColumns(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	obs12s := now.Add(-12 * time.Second)
	obs5m := now.Add(-5 * time.Minute)
	obsFuture := now.Add(30 * time.Second)

	rep := &engine.HealthReport{
		GeneratedAt: now,
		Score:       75,
		Findings: []engine.Finding{
			{ID: "f-static", Category: engine.FindingCategoryPosture, Severity: engine.SeverityWarning, Analyzer: "security_posture", Resource: engine.ResourceRef{Name: "p1"}, Title: "Static", Message: "posture"},
			{ID: "f-5m", Category: engine.FindingCategoryRuntime, ObservedAt: &obs5m, Severity: engine.SeverityCritical, Analyzer: "pod_crash_oom", Resource: engine.ResourceRef{Name: "p2"}, Title: "Old", Message: "5m"},
			{ID: "f-nil", Category: engine.FindingCategoryRuntime, Severity: engine.SeverityWarning, Analyzer: "dpv2_drop_anomaly", Resource: engine.ResourceRef{Name: "p3"}, Title: "Nil", Message: "none"},
			{ID: "f-12s", Category: engine.FindingCategoryRuntime, ObservedAt: &obs12s, Severity: engine.SeverityCritical, Analyzer: "event_storm", Resource: engine.ResourceRef{Name: "p4"}, Title: "Recent", Message: "12s"},
			{ID: "f-future", Category: engine.FindingCategoryRuntime, ObservedAt: &obsFuture, Severity: engine.SeverityWarning, Analyzer: "event_storm", Resource: engine.ResourceRef{Name: "p5"}, Title: "Skew", Message: "future"},
		},
	}

	hv := engine.FormatHealthView(rep, "Health", engine.TierLocalFast, "tier0-local", nil)
	if got, want := columnNames(hv), []string{"SEVERITY", "AGE", "ANALYZER", "RESOURCE", "TITLE", "MESSAGE"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("FormatHealthView columns = %v, want %v", got, want)
	}

	ageByID := make(map[string]string, len(hv.Rows))
	for _, r := range hv.Rows {
		ageByID[r.ID] = r.Cells[1]
	}
	if ageByID["f-static"] != "static" || ageByID["f-nil"] != "-" || ageByID["f-12s"] != "12s" || ageByID["f-5m"] != "5m" || ageByID["f-future"] != "0s" {
		t.Fatalf("AGE cells = %v, want static/-/12s/5m/0s", ageByID)
	}

	asc := engine.SortDynamicTableView(hv, engine.SortSpec{Column: "AGE", Ascending: true})
	gotAsc := []string{asc.Rows[0].ID, asc.Rows[1].ID, asc.Rows[2].ID, asc.Rows[3].ID, asc.Rows[4].ID}
	wantAsc := []string{"f-future", "f-12s", "f-5m", "f-nil", "f-static"}
	if !reflect.DeepEqual(gotAsc, wantAsc) {
		t.Errorf("AGE asc order = %v, want %v", gotAsc, wantAsc)
	}

	desc := engine.SortDynamicTableView(hv, engine.SortSpec{Column: "AGE", Ascending: false})
	gotDesc := []string{desc.Rows[0].ID, desc.Rows[1].ID, desc.Rows[2].ID, desc.Rows[3].ID, desc.Rows[4].ID}
	wantDesc := []string{"f-5m", "f-12s", "f-future", "f-nil", "f-static"}
	if !reflect.DeepEqual(gotDesc, wantDesc) {
		t.Errorf("AGE desc order = %v, want %v", gotDesc, wantDesc)
	}

	// Non-AGE column with literal value "static" must still sort as a valid string, not last.
	other := &engine.ViewSpec{
		Kind: engine.ViewDynamicTable,
		Columns: []engine.TableColumn{
			{Name: "NAME", Key: "name"},
			{Name: "TYPE", Key: "type"},
		},
		Rows: []engine.TableRow{
			{ID: "r1", Cells: []string{"z", "static"}},
			{ID: "r2", Cells: []string{"a", "alpha"}},
			{ID: "r3", Cells: []string{"m", "zeta"}},
		},
		TableMeta: &engine.TableMetadata{ViewKey: "custom"},
	}
	otherAsc := engine.SortDynamicTableView(other, engine.SortSpec{Column: "TYPE", Ascending: true})
	if otherAsc.Rows[0].Cells[1] != "alpha" || otherAsc.Rows[1].Cells[1] != "static" || otherAsc.Rows[2].Cells[1] != "zeta" {
		t.Errorf("non-AGE TYPE asc order = [%s %s %s], want [alpha static zeta]", otherAsc.Rows[0].Cells[1], otherAsc.Rows[1].Cells[1], otherAsc.Rows[2].Cells[1])
	}
}

func TestFormatDashSREViewWithOptionsSubtitleCoversRuntimeZeroHiddenHiddenCountAndIncludeAll(t *testing.T) {
	t.Parallel()

	rep := &engine.HealthReport{
		Namespace: "prod",
		Score:     70,
		Findings: []engine.Finding{
			{ID: "f1", Severity: engine.SeverityCritical, Analyzer: "pod_crash_oom", Resource: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-1"}, Title: "CrashLoopBackOff"},
			{ID: "f2", Severity: engine.SeverityCritical, Analyzer: "event_storm", Resource: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-1"}, Title: "Warning Event Storm"},
			{ID: "f3", Severity: engine.SeverityCritical, Analyzer: "pod_crash_oom", Resource: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: ""}, Title: "Malformed Empty Name"},
		},
	}

	// Default wrapper delegates with IncludeAll=false, HiddenAdvisories=0 -> runtime scope hint + deduped 1 critical pod.
	vDefault := engine.FormatDashSREView(rep, 4, "tier0-local")
	if !strings.Contains(vDefault.Subtitle, "runtime scope (--all for posture/upgrade)") {
		t.Errorf("default FormatDashSREView Subtitle = %q, want runtime scope hint", vDefault.Subtitle)
	}
	if vDefault.Cockpit == nil || len(vDefault.Cockpit.KPIs) != 4 || vDefault.Cockpit.KPIs[3].Detail != "1 critical" {
		t.Fatalf("WORKLOAD PODS KPI = %+v, want 1 critical (deduped + empty-name ignored)", vDefault.Cockpit)
	}

	// HiddenAdvisories > 0 -> displays hidden advisory count and --all hint.
	vHidden := engine.FormatDashSREViewWithOptions(rep, 4, engine.DashSREOptions{IncludeAll: false, HiddenAdvisories: 3}, "tier0-local")
	if !strings.Contains(vHidden.Subtitle, "3 advisory(ies) hidden (--all to show)") {
		t.Errorf("hidden FormatDashSREViewWithOptions Subtitle = %q, want 3 advisory(ies) hidden hint", vHidden.Subtitle)
	}

	// IncludeAll=true -> omits runtime scope and hidden advisory suffixes.
	vAll := engine.FormatDashSREViewWithOptions(rep, 4, engine.DashSREOptions{IncludeAll: true, HiddenAdvisories: 0}, "tier0-local")
	if strings.Contains(vAll.Subtitle, "runtime scope") || strings.Contains(vAll.Subtitle, "hidden") {
		t.Errorf("IncludeAll FormatDashSREViewWithOptions Subtitle = %q, should omit runtime/hidden suffix", vAll.Subtitle)
	}
}

func TestS2ResourceDisplayNameAndTypedViewBuilderSubModes(t *testing.T) {
	t.Parallel()

	displayCases := []struct {
		gvr  engine.GVR
		want string
	}{
		{engine.GVRPods, "Pods"},
		{engine.GVRDeployments, "Deployments"},
		{engine.GVRServices, "Services"},
		{engine.GVRNodes, "Nodes"},
		{engine.GVRNamespaces, "Namespaces"},
		{engine.GVRStatefulSets, "StatefulSets"},
		{engine.GVRDaemonSets, "DaemonSets"},
		{engine.GVRReplicaSets, "ReplicaSets"},
		{engine.GVRJobs, "Jobs"},
		{engine.GVRCronJobs, "CronJobs"},
		{engine.GVRConfigMaps, "ConfigMaps"},
		{engine.GVRSecrets, "Secrets"},
		{engine.GVRPersistentVolumeClaims, "PVCs"},
		{engine.GVRPersistentVolumes, "PersistentVolumes"},
		{engine.GVREndpoints, "Endpoints"},
		{engine.GVREndpointSlices, "EndpointSlices"},
		{engine.GVRIngresses, "Ingresses"},
		{engine.GVRNetworkPolicies, "NetworkPolicies"},
		{engine.GVRPodDisruptionBudgets, "PDBs"},
		{engine.GVRHorizontalPodAutoscalers, "HPAs"},
		{engine.GVRCustomResourceDefs, "CRDs"},
		{engine.GVRGateways, "Gateways"},
		{engine.GVRGatewayClasses, "GatewayClasses"},
		{engine.GVRHTTPRoutes, "HTTPRoutes"},
		{engine.GVRGRPCRoutes, "GRPCRoutes"},
		{engine.GVRReferenceGrants, "ReferenceGrants"},
		{engine.GVRFQDNNetworkPolicies, "FQDNNetworkPolicies"},
		{engine.GVRNetworkLoggings, "NetworkLoggings"},
		{engine.GVRServiceNetworkEndpointGroups, "ServiceNetworkEndpointGroups"},
		{engine.GVR{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"}, "ClusterRoles"},
		{engine.GVRClusterRoleBindings, "ClusterRoleBindings"},
		{engine.GVR{Group: "storage.k8s.io", Version: "v1", Resource: "storageclasses"}, "StorageClasses"},
		{engine.GVR{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}, "Certificates"},
		{engine.GVR{Group: "argoproj.io", Version: "v1alpha1", Resource: "rollout-sets"}, "Rollout-Sets"},
		{engine.GVR{Group: "evil.io", Version: "v1", Resource: "widgets\x1b[31m\n"}, "Widgets"},
		{engine.GVR{}, "Resources"},
	}
	for _, tc := range displayCases {
		if got := engine.ResourceDisplayName(tc.gvr); got != tc.want {
			t.Errorf("ResourceDisplayName(%+v) = %q, want %q", tc.gvr, got, tc.want)
		}
	}

	// Verify all 16 engine view/table builders emit canonical non-empty SubMode, Target, and Scope.
	resAll := engine.FormatResourceTableWithOptions("Pods", engine.GVRPods, nil, engine.ResourceTableOptions{
		Tier:          engine.TierLocalFast,
		AllNamespaces: true,
	})
	if resAll.SubMode != engine.ViewSubModeResourceList || resAll.Scope != "all" {
		t.Errorf("FormatResourceTableWithOptions(all) SubMode=%q Scope=%q, want resource-list/all", resAll.SubMode, resAll.Scope)
	}
	resNS := engine.FormatResourceTableWithOptions("Pods", engine.GVRPods, nil, engine.ResourceTableOptions{
		Tier:      engine.TierLocalFast,
		Namespace: "payments",
	})
	if resNS.SubMode != engine.ViewSubModeResourceList || resNS.Scope != "payments" {
		t.Errorf("FormatResourceTableWithOptions(ns) SubMode=%q Scope=%q, want resource-list/payments", resNS.SubMode, resNS.Scope)
	}
	resCluster := engine.FormatResourceTableWithOptions("Nodes", engine.GVRNodes, nil, engine.ResourceTableOptions{
		Tier:          engine.TierLocalFast,
		AllNamespaces: true,
		Namespace:     "ignored",
	})
	if resCluster.SubMode != engine.ViewSubModeResourceList || resCluster.Scope != "" {
		t.Errorf("FormatResourceTableWithOptions(cluster) SubMode=%q Scope=%q, want resource-list/empty", resCluster.SubMode, resCluster.Scope)
	}

	auditV := engine.FormatAuditTableWithOptions("prod", nil, nil, engine.AuditTableOptions{})
	if auditV.SubMode != engine.ViewSubModeAudit || auditV.Scope != "" {
		t.Errorf("FormatAuditTableWithOptions SubMode=%q Scope=%q", auditV.SubMode, auditV.Scope)
	}

	rep := &engine.HealthReport{Namespace: "payments", Score: 92}
	healthV := engine.FormatHealthView(rep, "Cluster Health", engine.TierLocalFast, "tier0-local", nil)
	if healthV.SubMode != engine.ViewSubModeHealth || healthV.Scope != "payments" {
		t.Errorf("FormatHealthView SubMode=%q Scope=%q", healthV.SubMode, healthV.Scope)
	}

	sreV := engine.FormatDashSREView(rep, 3, "tier0-local")
	if sreV.SubMode != engine.ViewSubModeDashSRE || sreV.Scope != "payments" {
		t.Errorf("FormatDashSREView SubMode=%q Scope=%q", sreV.SubMode, sreV.Scope)
	}

	perfTarget := engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "payments", Name: "api"}
	perfV := engine.FormatPerfView(&engine.AppPerformanceReport{Target: perfTarget}, engine.TierLocalFast, "tier0-local", nil)
	if perfV.SubMode != engine.ViewSubModePerf || perfV.Target == nil || *perfV.Target != perfTarget {
		t.Errorf("FormatPerfView SubMode=%q Target=%+v", perfV.SubMode, perfV.Target)
	}

	bv := &engine.BlastRadiusView{Root: perfTarget, Direction: "top-down"}
	graphV := engine.FormatGraphView(bv, engine.TierLocalFast, "tier0-local", nil)
	if graphV.SubMode != engine.ViewSubModeBlastRadius || graphV.Target == nil || *graphV.Target != perfTarget {
		t.Errorf("FormatGraphView SubMode=%q Target=%+v", graphV.SubMode, graphV.Target)
	}

	topoV := engine.FormatDashTopoView(bv, "tier0-local")
	if topoV.SubMode != engine.ViewSubModeDashTopo || topoV.Scope != "payments" || topoV.Target == nil || *topoV.Target != perfTarget {
		t.Errorf("FormatDashTopoView SubMode=%q Scope=%q Target=%+v", topoV.SubMode, topoV.Scope, topoV.Target)
	}

	netV := engine.FormatDashNetViewWithSignals(rep, bv, nil, false, "tier0-local")
	if netV.SubMode != engine.ViewSubModeDashNet || netV.Scope != "payments" {
		t.Errorf("FormatDashNetViewWithSignals SubMode=%q Scope=%q", netV.SubMode, netV.Scope)
	}

	logV := engine.FormatLogAnomalyView(&engine.LogAnomalyReport{Target: perfTarget}, engine.TierLocalFast, "tier0-local", nil)
	if logV.SubMode != engine.ViewSubModeLogAnomaly || logV.Target == nil || *logV.Target != perfTarget {
		t.Errorf("FormatLogAnomalyView SubMode=%q Target=%+v", logV.SubMode, logV.Target)
	}

	ctxV := engine.FormatContextsView("", "", nil, nil, engine.TierLocalFast, "tier0-local")
	if ctxV.SubMode != engine.ViewSubModeContextList {
		t.Errorf("FormatContextsView SubMode=%q, want context-list", ctxV.SubMode)
	}

	modV := engine.FormatModelsView("", "", nil, engine.TierLocalFast, "tier0-local")
	if modV.SubMode != engine.ViewSubModeModelList {
		t.Errorf("FormatModelsView SubMode=%q, want model-list", modV.SubMode)
	}

	polV := engine.FormatPolicyView("", "", "prod", engine.PolicyObserve, false, engine.TierLocalFast, "tier0-local")
	if polV.SubMode != engine.ViewSubModePolicyList {
		t.Errorf("FormatPolicyView SubMode=%q, want policy-list", polV.SubMode)
	}

	compV := engine.FormatDashComputeView("payments", nil, nil, nil, "tier0-local")
	if compV.SubMode != engine.ViewSubModeDashCompute || compV.Scope != "payments" {
		t.Errorf("FormatDashComputeView SubMode=%q Scope=%q", compV.SubMode, compV.Scope)
	}

	flowsV := engine.FormatFlowsView(nil, "payments", "", engine.TierLocalFast, "tier0-local", nil)
	if flowsV.SubMode != engine.ViewSubModeFlows || flowsV.Scope != "payments" {
		t.Errorf("FormatFlowsView SubMode=%q Scope=%q", flowsV.SubMode, flowsV.Scope)
	}

	skillsV := engine.FormatSkillsView(nil, "tier0-local")
	if skillsV.SubMode != engine.ViewSubModeSkillList {
		t.Errorf("FormatSkillsView SubMode=%q, want skill-list", skillsV.SubMode)
	}

	sessionsV := engine.FormatSessionsView(nil, "", "tier0-local")
	if sessionsV.SubMode != engine.ViewSubModeSessionList {
		t.Errorf("FormatSessionsView SubMode=%q, want session-list", sessionsV.SubMode)
	}

	for _, v := range []*engine.ViewSpec{
		resAll, resNS, resCluster, auditV, healthV, sreV, perfV, graphV,
		topoV, netV, logV, ctxV, modV, polV, compV, flowsV, skillsV, sessionsV,
	} {
		if err := v.Validate(); err != nil {
			t.Errorf("ViewSpec %q (%q) Validate() failed: %v", v.Title, v.SubMode, err)
		}
	}
}
