package engine_test

import (
	"strings"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

func TestFormatResourceTableWithOptionsAll21GVRsAndGenericCRD(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name         string
		gvr          engine.GVR
		docs         []engine.ResourceDoc
		wide         bool
		allNS        bool
		metrics      *engine.MetricsSnapshot
		wantHeaders  []string
		wantFirstRow []string
		wantSev      engine.Severity
	}{
		{
			name: "pods single-ns compact",
			gvr:  engine.GVRPods,
			docs: []engine.ResourceDoc{{
				Kind:      "Pod",
				Ref:       engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-0"},
				CreatedAt: now.Add(-5 * time.Minute),
				Raw: map[string]any{
					"spec": map[string]any{
						"nodeName": "node-1",
						"containers": []any{
							map[string]any{"name": "app", "resources": map[string]any{"limits": map[string]any{"cpu": "200m", "memory": "256Mi"}}},
						},
					},
					"status": map[string]any{
						"phase": "Running",
						"podIP": "10.0.0.5",
						"containerStatuses": []any{
							map[string]any{"ready": true, "restartCount": int64(2)},
						},
					},
				},
			}},
			metrics: &engine.MetricsSnapshot{
				Available: true,
				Pods:      []engine.PodMetrics{{Namespace: "prod", Name: "api-0", CPUMilli: 150, MemoryBytes: 128 << 20}},
			},
			wantHeaders:  []string{"NAME", "READY", "STATUS", "RESTARTS", "CPU", "MEM", "AGE"},
			wantFirstRow: []string{"api-0", "1/1", "Running", "2", "150m", "128Mi", "5m"},
		},
		{
			name:  "pods wide and all-ns",
			gvr:   engine.GVRPods,
			allNS: true,
			wide:  true,
			docs: []engine.ResourceDoc{{
				Kind:      "Pod",
				Ref:       engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-0"},
				CreatedAt: now.Add(-2 * time.Hour),
				Raw: map[string]any{
					"spec": map[string]any{
						"nodeName": "node-1",
						"containers": []any{
							map[string]any{"name": "app", "resources": map[string]any{"limits": map[string]any{"cpu": "200m", "memory": "256Mi"}}},
						},
					},
					"status": map[string]any{
						"phase": "Running",
						"podIP": "10.0.0.5",
						"containerStatuses": []any{
							map[string]any{"ready": true, "restartCount": int64(0)},
						},
					},
				},
			}},
			metrics: &engine.MetricsSnapshot{
				Available: true,
				Pods:      []engine.PodMetrics{{Namespace: "prod", Name: "api-0", CPUMilli: 180, MemoryBytes: 256 << 20}},
			},
			wantHeaders:  []string{"NAMESPACE", "NAME", "READY", "STATUS", "RESTARTS", "CPU", "MEM", "AGE", "%CPU/L", "%MEM/L", "IP", "NODE"},
			wantFirstRow: []string{"prod", "api-0", "1/1", "Running", "0", "180m", "256Mi", "2h", "90%", "100%", "10.0.0.5", "node-1"},
		},
		{
			name: "nodes wide",
			gvr:  engine.GVRNodes,
			wide: true,
			docs: []engine.ResourceDoc{{
				Kind:      "Node",
				Ref:       engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "node-1"},
				Labels:    map[string]string{"node-role.kubernetes.io/worker": ""},
				CreatedAt: now.Add(-3 * 24 * time.Hour),
				Raw: map[string]any{
					"spec": map[string]any{"taints": []any{map[string]any{"key": "gpu"}}},
					"status": map[string]any{
						"conditions":  []any{map[string]any{"type": "Ready", "status": "True"}},
						"addresses":   []any{map[string]any{"type": "InternalIP", "address": "10.2.0.10"}},
						"allocatable": map[string]any{"cpu": "4", "memory": "8Gi"},
						"nodeInfo":    map[string]any{"kubeletVersion": "v1.33.1"},
					},
				},
			}},
			metrics: &engine.MetricsSnapshot{
				Available: true,
				Nodes:     []engine.NodeMetrics{{Name: "node-1", CPUMilli: 1000, MemoryBytes: 2 << 30, CPUAllocatableMilli: 4000, MemoryAllocatableBytes: 8 << 30}},
			},
			wantHeaders:  []string{"NAME", "STATUS", "ROLES", "CPU", "MEM", "VERSION", "AGE", "%CPU", "%MEM", "TAINTS", "INTERNAL-IP"},
			wantFirstRow: []string{"node-1", "Ready", "worker", "1000m", "2Gi", "v1.33.1", "3d", "25%", "25%", "1", "10.2.0.10"},
		},
		{
			name: "deployments compact",
			gvr:  engine.GVRDeployments,
			docs: []engine.ResourceDoc{{
				Kind:      "Deployment",
				Ref:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "web"},
				CreatedAt: now.Add(-30 * time.Second),
				Raw: map[string]any{
					"spec":   map[string]any{"replicas": int64(3)},
					"status": map[string]any{"readyReplicas": int64(2), "updatedReplicas": int64(3), "availableReplicas": int64(2)},
				},
			}},
			wantHeaders:  []string{"NAME", "READY", "UP-TO-DATE", "AVAILABLE", "AGE"},
			wantFirstRow: []string{"web", "2/3", "3", "2", "30s"},
		},
		{
			name: "statefulsets compact",
			gvr:  engine.GVRStatefulSets,
			docs: []engine.ResourceDoc{{
				Kind:      "StatefulSet",
				Ref:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "statefulsets", Namespace: "db", Name: "pg"},
				CreatedAt: now.Add(-10 * time.Minute),
				Raw: map[string]any{
					"spec":   map[string]any{"replicas": int64(2), "serviceName": "pg-headless"},
					"status": map[string]any{"readyReplicas": int64(2)},
				},
			}},
			wantHeaders:  []string{"NAME", "READY", "AGE"},
			wantFirstRow: []string{"pg", "2/2", "10m"},
		},
		{
			name: "daemonsets compact",
			gvr:  engine.GVRDaemonSets,
			docs: []engine.ResourceDoc{{
				Kind:      "DaemonSet",
				Ref:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "daemonsets", Namespace: "kube-system", Name: "fluent"},
				CreatedAt: now.Add(-1 * time.Hour),
				Raw: map[string]any{
					"status": map[string]any{"desiredNumberScheduled": int64(4), "currentNumberScheduled": int64(4), "numberReady": int64(3), "numberAvailable": int64(3)},
				},
			}},
			wantHeaders:  []string{"NAME", "DESIRED", "CURRENT", "READY", "AVAILABLE", "AGE"},
			wantFirstRow: []string{"fluent", "4", "4", "3", "3", "1h"},
		},
		{
			name: "replicasets compact",
			gvr:  engine.GVRReplicaSets,
			docs: []engine.ResourceDoc{{
				Kind:      "ReplicaSet",
				Ref:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "replicasets", Namespace: "prod", Name: "web-abc"},
				CreatedAt: now.Add(-5 * time.Minute),
				Raw: map[string]any{
					"spec":   map[string]any{"replicas": int64(3)},
					"status": map[string]any{"replicas": int64(3), "readyReplicas": int64(3)},
				},
			}},
			wantHeaders:  []string{"NAME", "DESIRED", "CURRENT", "READY", "AGE"},
			wantFirstRow: []string{"web-abc", "3", "3", "3", "5m"},
		},
		{
			name: "jobs compact",
			gvr:  engine.GVRJobs,
			docs: []engine.ResourceDoc{{
				Kind:      "Job",
				Ref:       engine.ResourceRef{Group: "batch", Version: "v1", Resource: "jobs", Namespace: "prod", Name: "migrate"},
				CreatedAt: now.Add(-4 * time.Minute),
				Raw: map[string]any{
					"spec": map[string]any{"completions": int64(1)},
					"status": map[string]any{
						"succeeded":      int64(1),
						"startTime":      now.Add(-4 * time.Minute).Format(time.RFC3339),
						"completionTime": now.Add(-3 * time.Minute).Format(time.RFC3339),
						"conditions":     []any{map[string]any{"type": "Complete", "status": "True"}},
					},
				},
			}},
			wantHeaders:  []string{"NAME", "STATUS", "COMPLETIONS", "DURATION", "AGE"},
			wantFirstRow: []string{"migrate", "Complete", "1/1", "1m", "4m"},
		},
		{
			name: "cronjobs compact",
			gvr:  engine.GVRCronJobs,
			docs: []engine.ResourceDoc{{
				Kind:      "CronJob",
				Ref:       engine.ResourceRef{Group: "batch", Version: "v1", Resource: "cronjobs", Namespace: "prod", Name: "nightly"},
				CreatedAt: now.Add(-24 * time.Hour),
				Raw: map[string]any{
					"spec":   map[string]any{"schedule": "0 2 * * *", "suspend": false},
					"status": map[string]any{"lastScheduleTime": now.Add(-6 * time.Hour).Format(time.RFC3339), "active": []any{map[string]any{"name": "j1"}}},
				},
			}},
			wantHeaders:  []string{"NAME", "SCHEDULE", "SUSPEND", "ACTIVE", "LAST-RUN", "AGE"},
			wantFirstRow: []string{"nightly", "0 2 * * *", "false", "1", "6h", "1d"},
		},
		{
			name: "services compact",
			gvr:  engine.GVRServices,
			docs: []engine.ResourceDoc{{
				Kind:      "Service",
				Ref:       engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "api"},
				CreatedAt: now.Add(-2 * time.Minute),
				Raw: map[string]any{
					"spec": map[string]any{
						"type":      "LoadBalancer",
						"clusterIP": "10.96.0.10",
						"ports":     []any{map[string]any{"port": int64(443), "protocol": "TCP"}},
					},
					"status": map[string]any{"loadBalancer": map[string]any{"ingress": []any{map[string]any{"ip": "34.1.2.3"}}}},
				},
			}},
			wantHeaders:  []string{"NAME", "TYPE", "CLUSTER-IP", "EXTERNAL-IP", "PORTS", "AGE"},
			wantFirstRow: []string{"api", "LoadBalancer", "10.96.0.10", "34.1.2.3", "443/TCP", "2m"},
		},
		{
			name: "ingresses compact",
			gvr:  engine.GVRIngresses,
			docs: []engine.ResourceDoc{{
				Kind:      "Ingress",
				Ref:       engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses", Namespace: "prod", Name: "edge"},
				CreatedAt: now.Add(-3 * time.Minute),
				Raw: map[string]any{
					"spec": map[string]any{
						"ingressClassName": "gce",
						"tls":              []any{map[string]any{"hosts": []any{"api.example.com"}}},
						"rules":            []any{map[string]any{"host": "api.example.com"}},
					},
					"status": map[string]any{"loadBalancer": map[string]any{"ingress": []any{map[string]any{"ip": "35.1.2.3"}}}},
				},
			}},
			wantHeaders:  []string{"NAME", "CLASS", "HOSTS", "ADDRESS", "PORTS", "AGE"},
			wantFirstRow: []string{"edge", "gce", "api.example.com", "35.1.2.3", "80, 443", "3m"},
		},
		{
			name: "endpointslices compact",
			gvr:  engine.GVREndpointSlices,
			docs: []engine.ResourceDoc{{
				Kind:      "EndpointSlice",
				Ref:       engine.ResourceRef{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices", Namespace: "prod", Name: "api-abc"},
				CreatedAt: now.Add(-4 * time.Minute),
				Raw: map[string]any{
					"addressType": "IPv4",
					"ports":       []any{map[string]any{"port": int64(8080), "protocol": "TCP"}},
					"endpoints": []any{
						map[string]any{"addresses": []any{"10.1.0.1"}},
						map[string]any{"addresses": []any{"10.1.0.2"}},
					},
				},
			}},
			wantHeaders:  []string{"NAME", "ADDR-TYPE", "PORTS", "ENDPOINTS", "AGE"},
			wantFirstRow: []string{"api-abc", "IPv4", "8080/TCP", "10.1.0.1,10.1.0.2", "4m"},
		},
		{
			name: "networkpolicies compact",
			gvr:  engine.GVRNetworkPolicies,
			docs: []engine.ResourceDoc{{
				Kind:      "NetworkPolicy",
				Ref:       engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies", Namespace: "prod", Name: "deny-all"},
				CreatedAt: now.Add(-8 * time.Minute),
				Raw: map[string]any{
					"spec": map[string]any{
						"podSelector": map[string]any{},
						"policyTypes": []any{"Ingress"},
					},
				},
			}},
			wantHeaders:  []string{"NAME", "POD-SELECTOR", "TYPES", "AGE"},
			wantFirstRow: []string{"deny-all", "<all pods>", "Ingress", "8m"},
		},
		{
			name: "events warning severity",
			gvr:  engine.GVREvents,
			docs: []engine.ResourceDoc{{
				Kind: "Event",
				Ref:  engine.ResourceRef{Version: "v1", Resource: "events", Namespace: "prod", Name: "ev-1"},
				Raw: map[string]any{
					"lastTimestamp":  now.Add(-20 * time.Second).Format(time.RFC3339),
					"type":           "Warning",
					"reason":         "BackOff",
					"count":          int64(5),
					"message":        "Back-off restarting failed container",
					"involvedObject": map[string]any{"kind": "Pod", "name": "api-0"},
				},
			}},
			wantHeaders:  []string{"LAST-SEEN", "TYPE", "REASON", "OBJECT", "COUNT", "MESSAGE"},
			wantFirstRow: []string{"20s", "Warning", "BackOff", "Pod/api-0", "5", "Back-off restarting failed container"},
			wantSev:      engine.SeverityWarning,
		},
		{
			name: "configmaps compact",
			gvr:  engine.GVRConfigMaps,
			docs: []engine.ResourceDoc{{
				Kind:      "ConfigMap",
				Ref:       engine.ResourceRef{Version: "v1", Resource: "configmaps", Namespace: "prod", Name: "app-cfg"},
				CreatedAt: now.Add(-9 * time.Minute),
				Raw:       map[string]any{"data": map[string]any{"a": "1", "b": "2"}},
			}},
			wantHeaders:  []string{"NAME", "DATA", "AGE"},
			wantFirstRow: []string{"app-cfg", "2", "9m"},
		},
		{
			name: "secrets compact hides keys and values",
			gvr:  engine.GVRSecrets,
			docs: []engine.ResourceDoc{{
				Kind:      "Secret",
				Ref:       engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "db-creds"},
				CreatedAt: now.Add(-15 * time.Minute),
				Raw: map[string]any{
					"type": "Opaque",
					"data": map[string]any{"entryA": "ZHVtbXk=", "entryB": "YWJj"},
				},
			}},
			wantHeaders:  []string{"NAME", "TYPE", "DATA", "AGE"},
			wantFirstRow: []string{"db-creds", "Opaque", "2", "15m"},
		},
		{
			name: "pvc compact",
			gvr:  engine.GVRPersistentVolumeClaims,
			docs: []engine.ResourceDoc{{
				Kind:      "PersistentVolumeClaim",
				Ref:       engine.ResourceRef{Version: "v1", Resource: "persistentvolumeclaims", Namespace: "prod", Name: "pg-data"},
				CreatedAt: now.Add(-2 * time.Hour),
				Raw: map[string]any{
					"spec":   map[string]any{"volumeName": "pv-1", "storageClassName": "premium-rwo"},
					"status": map[string]any{"phase": "Bound", "capacity": map[string]any{"storage": "100Gi"}},
				},
			}},
			wantHeaders:  []string{"NAME", "STATUS", "VOLUME", "CAPACITY", "STORAGECLASS", "AGE"},
			wantFirstRow: []string{"pg-data", "Bound", "pv-1", "100Gi", "premium-rwo", "2h"},
		},
		{
			name:  "pv cluster-scoped",
			gvr:   engine.GVRPersistentVolumes,
			allNS: true,
			docs: []engine.ResourceDoc{{
				Kind:      "PersistentVolume",
				Ref:       engine.ResourceRef{Version: "v1", Resource: "persistentvolumes", Name: "pv-1"},
				CreatedAt: now.Add(-48 * time.Hour),
				Raw: map[string]any{
					"spec": map[string]any{
						"capacity":                      map[string]any{"storage": "100Gi"},
						"accessModes":                   []any{"ReadWriteOnce"},
						"persistentVolumeReclaimPolicy": "Retain",
						"claimRef":                      map[string]any{"namespace": "prod", "name": "pg-data"},
					},
					"status": map[string]any{"phase": "Bound"},
				},
			}},
			wantHeaders:  []string{"NAME", "CAPACITY", "ACCESS", "RECLAIM", "STATUS", "CLAIM", "AGE"},
			wantFirstRow: []string{"pv-1", "100Gi", "RWO", "Retain", "Bound", "prod/pg-data", "2d"},
		},
		{
			name: "hpa saturated warning",
			gvr:  engine.GVRHorizontalPodAutoscalers,
			docs: []engine.ResourceDoc{{
				Kind:      "HorizontalPodAutoscaler",
				Ref:       engine.ResourceRef{Group: "autoscaling", Version: "v2", Resource: "horizontalpodautoscalers", Namespace: "prod", Name: "web-hpa"},
				CreatedAt: now.Add(-7 * time.Minute),
				Raw: map[string]any{
					"spec":   map[string]any{"scaleTargetRef": map[string]any{"kind": "Deployment", "name": "web"}, "minReplicas": int64(2), "maxReplicas": int64(5)},
					"status": map[string]any{"currentReplicas": int64(5)},
				},
			}},
			wantHeaders:  []string{"NAME", "REFERENCE", "TARGETS", "MIN/MAX", "REPLICAS", "AGE"},
			wantFirstRow: []string{"web-hpa", "Deployment/web", "-", "2/5", "5", "7m"},
			wantSev:      engine.SeverityWarning,
		},
		{
			name: "pdb compact",
			gvr:  engine.GVRPodDisruptionBudgets,
			docs: []engine.ResourceDoc{{
				Kind:      "PodDisruptionBudget",
				Ref:       engine.ResourceRef{Group: "policy", Version: "v1", Resource: "poddisruptionbudgets", Namespace: "prod", Name: "web-pdb"},
				CreatedAt: now.Add(-11 * time.Minute),
				Raw: map[string]any{
					"spec":   map[string]any{"minAvailable": int64(2)},
					"status": map[string]any{"disruptionsAllowed": int64(0), "currentHealthy": int64(2)},
				},
			}},
			wantHeaders:  []string{"NAME", "MIN-AVAIL", "MAX-UNAVAIL", "ALLOWED", "HEALTHY", "AGE"},
			wantFirstRow: []string{"web-pdb", "2", "-", "0", "2", "11m"},
		},
		{
			name:  "namespaces cluster-scoped",
			gvr:   engine.GVRNamespaces,
			allNS: true,
			docs: []engine.ResourceDoc{{
				Kind:      "Namespace",
				Ref:       engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: "prod"},
				CreatedAt: now.Add(-10 * 24 * time.Hour),
				Raw:       map[string]any{"status": map[string]any{"phase": "Active"}},
			}},
			wantHeaders:  []string{"NAME", "STATUS", "AGE"},
			wantFirstRow: []string{"prod", "Active", "10d"},
		},
		{
			name:  "crd cluster-scoped",
			gvr:   engine.GVRCustomResourceDefs,
			allNS: true,
			docs: []engine.ResourceDoc{{
				Kind:      "CustomResourceDefinition",
				Ref:       engine.ResourceRef{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions", Name: "certificates.cert-manager.io"},
				CreatedAt: now.Add(-30 * 24 * time.Hour),
				Raw: map[string]any{
					"spec": map[string]any{
						"group": "cert-manager.io",
						"scope": "Namespaced",
						"names": map[string]any{"kind": "Certificate"},
					},
				},
			}},
			wantHeaders:  []string{"NAME", "GROUP", "KIND", "SCOPE", "AGE"},
			wantFirstRow: []string{"certificates.cert-manager.io", "cert-manager.io", "Certificate", "Namespaced", "30d"},
		},
		{
			name: "generic CRD Ready condition fallback",
			gvr:  engine.GVR{Group: "cert-manager.io", Version: "v1", Resource: "certificates"},
			docs: []engine.ResourceDoc{{
				Kind:      "Certificate",
				Ref:       engine.ResourceRef{Group: "cert-manager.io", Version: "v1", Resource: "certificates", Namespace: "prod", Name: "tls-cert"},
				CreatedAt: now.Add(-6 * time.Minute),
				Raw: map[string]any{
					"status": map[string]any{
						"conditions": []any{map[string]any{"type": "Ready", "status": "True"}},
					},
				},
			}},
			wantHeaders:  []string{"NAME", "KIND", "STATUS", "AGE"},
			wantFirstRow: []string{"tls-cert", "Certificate", "Ready", "6m"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			view := engine.FormatResourceTableWithOptions(tc.name, tc.gvr, tc.docs, engine.ResourceTableOptions{
				Tier:          engine.TierLocalFast,
				AllNamespaces: tc.allNS,
				Wide:          tc.wide,
				Metrics:       tc.metrics,
				Now:           now,
			})
			if view.TableMeta == nil || !view.TableMeta.Customizable {
				t.Fatalf("expected TableMeta.Customizable = true, got %+v", view.TableMeta)
			}
			gotCols := make([]string, len(view.Columns))
			for i, c := range view.Columns {
				gotCols[i] = c.Name
			}
			if len(gotCols) != len(tc.wantHeaders) {
				t.Fatalf("columns = %v (len %d), want %v (len %d)", gotCols, len(gotCols), tc.wantHeaders, len(tc.wantHeaders))
			}
			for i := range gotCols {
				if gotCols[i] != tc.wantHeaders[i] {
					t.Errorf("col[%d] = %q, want %q", i, gotCols[i], tc.wantHeaders[i])
				}
			}
			if len(view.Rows) != 1 {
				t.Fatalf("rows = %d, want 1", len(view.Rows))
			}
			for i, w := range tc.wantFirstRow {
				if view.Rows[0].Cells[i] != w {
					t.Errorf("cell[%d] (%s) = %q, want %q", i, gotCols[i], view.Rows[0].Cells[i], w)
				}
			}
			if tc.wantSev != "" && view.Rows[0].Severity != tc.wantSev {
				t.Errorf("row severity = %q, want %q", view.Rows[0].Severity, tc.wantSev)
			}
		})
	}
}

func TestViewNeedsMetricsSortingAndSecretRuntimeRedaction(t *testing.T) {
	t.Parallel()

	if !engine.ViewNeedsMetrics(engine.GVRPods, false, false, nil) {
		t.Error("default :po should require metrics")
	}
	if engine.ViewNeedsMetrics(engine.GVRPods, false, false, []string{"NAME", "STATUS", "AGE"}) {
		t.Error("custom :po without CPU/MEM should not require metrics")
	}
	if !engine.ViewNeedsMetrics(engine.GVRPods, false, false, []string{"NAME", "%CPU/L"}) {
		t.Error("custom :po with %CPU/L should require metrics")
	}
	if engine.ViewNeedsMetrics(engine.GVRDeployments, true, true, nil) {
		t.Error(":deploy should never require metrics")
	}

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	pods := []engine.ResourceDoc{
		{Kind: "Pod", Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "p-none"}},
		{Kind: "Pod", Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "p-small"}},
		{Kind: "Pod", Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "p-big"}},
	}
	metrics := &engine.MetricsSnapshot{
		Available: true,
		Pods: []engine.PodMetrics{
			{Namespace: "prod", Name: "p-small", CPUMilli: 20, MemoryBytes: 10 << 20},
			{Namespace: "prod", Name: "p-big", CPUMilli: 1200, MemoryBytes: 500 << 20},
		},
	}

	for _, asc := range []bool{false, true} {
		view := engine.FormatResourceTableWithOptions("Pods", engine.GVRPods, pods, engine.ResourceTableOptions{
			Metrics: metrics,
			Sort:    &engine.SortSpec{Column: "CPU", Ascending: asc},
			Now:     now,
		})
		last := view.Rows[len(view.Rows)-1].Cells[0]
		if last != "p-none" {
			t.Errorf("asc=%v: missing '-' metric row should be last, got %q (rows=%v)", asc, last, view.Rows)
		}
		if !asc && (view.Rows[0].Cells[0] != "p-big" || view.Rows[1].Cells[0] != "p-small") {
			t.Errorf("desc CPU sort order unexpected: %v", view.Rows)
		}
		if asc && (view.Rows[0].Cells[0] != "p-small" || view.Rows[1].Cells[0] != "p-big") {
			t.Errorf("asc CPU sort order unexpected: %v", view.Rows)
		}
	}

	// Secret runtime allowlist drops .data custom spec and scrubs labels via callback.
	fakeLeak := "ghp_" + "SHOULD_NOT_APPEAR"
	secView := engine.FormatResourceTableWithOptions("Secrets", engine.GVRSecrets, []engine.ResourceDoc{{
		Kind:      "Secret",
		Ref:       engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "api-key"},
		CreatedAt: now.Add(-time.Minute),
		Labels:    map[string]string{"team": fakeLeak},
		Raw: map[string]any{
			"type": "Opaque",
			"data": map[string]any{"entryA": "c2VjcmV0"},
		},
	}}, engine.ResourceTableOptions{
		Columns: []string{"NAME", "LEAK:.data.entryA", "TEAM:metadata.labels.team"},
		ScrubCell: func(_, val string) string {
			return strings.ReplaceAll(val, fakeLeak, "<REDACTED>")
		},
		Now: now,
	})
	for _, col := range secView.Columns {
		if col.Name == "LEAK" {
			t.Fatalf("blocked Secret custom column LEAK leaked into view columns: %+v", secView.Columns)
		}
	}
	if len(secView.Rows) != 1 || secView.Rows[0].Cells[1] != "<REDACTED>" {
		t.Fatalf("expected ScrubCell to redact label cell, got rows=%+v", secView.Rows)
	}
	if len(secView.Warnings) == 0 {
		t.Error("expected scrubbed warning when blocked Secret custom column is dropped")
	}

	// Audit compact + wide + SortDynamicTableView on FormatHealthView
	auditRows := []engine.AuditSummaryRow{
		{ID: "aud-old", Timestamp: now.Add(-10 * time.Minute), Context: "prod", Action: "patch", Target: engine.ResourceRef{Resource: "deployments", Namespace: "prod", Name: "web"}, Decision: "applied", Model: "gemini", Rollbackable: true},
		{ID: "aud-new", Timestamp: now.Add(-1 * time.Minute), Context: "prod", Action: "delete", Target: engine.ResourceRef{Resource: "pods", Namespace: "prod", Name: "api"}, Decision: "denied", Reason: "observe-only"},
	}
	auditCompact := engine.FormatAuditTableWithOptions("prod", auditRows, nil, engine.AuditTableOptions{Now: now})
	if len(auditCompact.Columns) != 6 || auditCompact.Columns[0].Name != "AGE" || auditCompact.Rows[0].ID != "aud-new" {
		t.Errorf("audit compact unexpected: cols=%+v rows=%+v", auditCompact.Columns, auditCompact.Rows)
	}
	if auditCompact.Rows[0].Severity != engine.SeverityWarning {
		t.Errorf("denied audit row severity = %q, want warning", auditCompact.Rows[0].Severity)
	}
	if auditCompact.RouterMode != "tier0-local" {
		t.Errorf("audit compact RouterMode = %q, want tier0-local", auditCompact.RouterMode)
	}
	if cols, _ := engine.ResolveTableColumns(engine.GVRPods, false, false, nil); len(cols) != 7 {
		t.Errorf("ResolveTableColumns single-ns :po len = %d, want 7", len(cols))
	}
	auditWide := engine.FormatAuditTableWithOptions("prod", auditRows, nil, engine.AuditTableOptions{Wide: true, Now: now})
	if len(auditWide.Columns) != 9 || auditWide.Columns[8].Name != "MODEL" {
		t.Errorf("audit wide unexpected: cols=%+v", auditWide.Columns)
	}

	hv := engine.FormatHealthView(&engine.HealthReport{
		Score: 80,
		Findings: []engine.Finding{
			{ID: "f2", Severity: engine.SeverityWarning, Analyzer: "b", Resource: engine.ResourceRef{Namespace: "prod", Name: "z-svc"}, Title: "Warn"},
			{ID: "f1", Severity: engine.SeverityCritical, Analyzer: "a", Resource: engine.ResourceRef{Namespace: "prod", Name: "a-pod"}, Title: "Crit"},
		},
	}, "Health", engine.TierLocalFast, "off", nil)
	if hv.TableMeta == nil || hv.TableMeta.ViewKey != "health" || hv.TableMeta.Customizable {
		t.Fatalf("health TableMeta unexpected: %+v", hv.TableMeta)
	}
	sortedHV := engine.SortDynamicTableView(hv, engine.SortSpec{Column: "RESOURCE", Ascending: false})
	if sortedHV.Rows[0].Cells[2] != "prod/z-svc" {
		t.Errorf("SortDynamicTableView desc RESOURCE first = %q, want prod/z-svc", sortedHV.Rows[0].Cells[2])
	}
	if sortedHV.TableMeta.Sort == nil || sortedHV.TableMeta.Sort.Column != "RESOURCE" || sortedHV.TableMeta.Sort.Ascending {
		t.Errorf("SortDynamicTableView TableMeta.Sort = %+v", sortedHV.TableMeta.Sort)
	}
	if s := engine.ParseSortSpec("CPU:desc"); s.Column != "CPU" || s.Ascending {
		t.Errorf("ParseSortSpec CPU:desc = %+v", s)
	}
	if s := engine.ParseSortSpec("AGE"); s.Column != "AGE" || !s.Ascending {
		t.Errorf("ParseSortSpec AGE = %+v", s)
	}
}
