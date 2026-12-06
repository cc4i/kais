package engine_test

import (
	"reflect"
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

func TestFormatResourceTableWithOptionsGatewayAPIV1AndV1Beta1MalformedRawAndSorting(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	t.Run("Gateway compact wide v1beta1 severity and ATTACHED-ROUTES numeric sort", func(t *testing.T) {
		t.Parallel()

		docs := []engine.ResourceDoc{
			{
				APIVersion: "gateway.networking.k8s.io/v1beta1",
				Kind:       "Gateway",
				Ref:        engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1beta1", Resource: "gateways", Namespace: "codahive", Name: "gw-heavy"},
				CreatedAt:  now.Add(-20 * time.Minute),
				Raw: map[string]any{
					"spec": map[string]any{
						"gatewayClassName": "cilium",
						"listeners": []any{
							map[string]any{"name": "http", "protocol": "HTTP", "port": 80, "hostname": "api.example.com"},
							map[string]any{"name": "tls", "port": 8443, "hostname": "api.example.com"},
							map[string]any{"name": "udp", "protocol": "UDP"},
							map[string]any{"name": "metrics"},
						},
					},
					"status": map[string]any{
						"addresses": []any{
							map[string]any{"value": "34.10.1.2"},
							map[string]any{"value": "34.10.1.2"},
							map[string]any{"value": "10.0.0.5"},
						},
						"listeners": []any{
							map[string]any{"name": "http", "attachedRoutes": 10},
							map[string]any{"name": "tls", "attachedRoutes": 2},
						},
						"conditions": []any{
							map[string]any{"type": "Accepted", "status": "True"},
							map[string]any{"type": "Programmed", "status": "True"},
						},
					},
				},
			},
			{
				APIVersion: "gateway.networking.k8s.io/v1",
				Kind:       "Gateway",
				Ref:        engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways", Namespace: "codahive", Name: "gw-warn"},
				CreatedAt:  now.Add(-5 * time.Minute),
				Raw: map[string]any{
					"spec": map[string]any{"gatewayClassName": "envoy"},
					"status": map[string]any{
						"listeners": []any{map[string]any{"name": "http", "attachedRoutes": 2}},
						"conditions": []any{
							map[string]any{"type": "Programmed", "status": "Unknown"},
						},
					},
				},
			},
			{
				APIVersion: "gateway.networking.k8s.io/v1",
				Kind:       "Gateway",
				Ref:        engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways", Namespace: "codahive", Name: "gw-fail"},
				CreatedAt:  now.Add(-2 * time.Minute),
				Raw: map[string]any{
					"spec": map[string]any{"gatewayClassName": "gke-l7"},
					"status": map[string]any{
						"conditions": []any{
							map[string]any{"type": "Accepted", "status": "False"},
						},
					},
				},
			},
		}

		compact := engine.FormatResourceTableWithOptions("GTW (codahive)", engine.GVRGateways, docs, engine.ResourceTableOptions{
			Tier:      engine.TierLocalFast,
			Namespace: "codahive",
			Now:       now,
		})
		wantCompactCols := []string{"NAME", "CLASS", "ADDRESS", "LISTENERS", "PROGRAMMED", "AGE"}
		if len(compact.Columns) != len(wantCompactCols) {
			t.Fatalf("compact columns = %+v, want %v", compact.Columns, wantCompactCols)
		}
		for i, want := range wantCompactCols {
			if compact.Columns[i].Name != want {
				t.Errorf("col[%d] = %q, want %q", i, compact.Columns[i].Name, want)
			}
		}
		// Default sort NAME:asc -> gw-fail, gw-heavy, gw-warn
		if compact.Rows[0].ID != "codahive/gw-fail" || compact.Rows[0].Severity != engine.SeverityCritical {
			t.Errorf("gw-fail row = %+v, want SeverityCritical", compact.Rows[0])
		}
		wantHeavyCells := []string{"gw-heavy", "cilium", "34.10.1.2,10.0.0.5", "HTTP:80,8443,UDP,metrics", "True", "20m"}
		if strings.Join(compact.Rows[1].Cells, "|") != strings.Join(wantHeavyCells, "|") {
			t.Errorf("gw-heavy compact cells = %v, want %v", compact.Rows[1].Cells, wantHeavyCells)
		}
		if compact.Rows[2].Severity != engine.SeverityWarning {
			t.Errorf("gw-warn row severity = %q, want warning", compact.Rows[2].Severity)
		}

		wideAllNS := engine.FormatResourceTableWithOptions("GTW (all namespaces)", engine.GVRGateways, docs, engine.ResourceTableOptions{
			Tier:          engine.TierLocalFast,
			AllNamespaces: true,
			Wide:          true,
			Sort:          &engine.SortSpec{Column: "ATTACHED-ROUTES", Ascending: true},
			Now:           now,
		})
		wantWideCols := []string{"NAMESPACE", "NAME", "CLASS", "ADDRESS", "LISTENERS", "PROGRAMMED", "AGE", "ACCEPTED", "ATTACHED-ROUTES", "HOSTNAMES"}
		if len(wideAllNS.Columns) != len(wantWideCols) {
			t.Fatalf("wide -A columns = %+v, want %v", wideAllNS.Columns, wantWideCols)
		}
		// Numeric ascending sort: 2 (gw-warn), 12 (gw-heavy), "-" always last (gw-fail)
		if wideAllNS.Rows[0].ID != "codahive/gw-warn" || wideAllNS.Rows[1].ID != "codahive/gw-heavy" || wideAllNS.Rows[2].ID != "codahive/gw-fail" {
			t.Errorf("ATTACHED-ROUTES numeric asc order = [%s, %s, %s], want [gw-warn(2), gw-heavy(12), gw-fail(-)]",
				wideAllNS.Rows[0].ID, wideAllNS.Rows[1].ID, wideAllNS.Rows[2].ID)
		}
		wantHeavyWideTail := []string{"True", "12", "api.example.com"}
		if gotTail := wideAllNS.Rows[1].Cells[7:]; strings.Join(gotTail, "|") != strings.Join(wantHeavyWideTail, "|") {
			t.Errorf("gw-heavy wide tail = %v, want %v", gotTail, wantHeavyWideTail)
		}
	})

	t.Run("GatewayClass cluster-scoped and PARAMETERS formatting", func(t *testing.T) {
		t.Parallel()

		docs := []engine.ResourceDoc{
			{
				APIVersion: "gateway.networking.k8s.io/v1",
				Kind:       "GatewayClass",
				Ref:        engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gatewayclasses", Name: "gc-1"},
				CreatedAt:  now.Add(-3 * time.Hour),
				Raw: map[string]any{
					"spec": map[string]any{
						"controllerName": "io.cilium/gateway-controller",
						"description":    "Cilium L7 Gateway",
						"parametersRef":  map[string]any{"namespace": "kube-system", "kind": "CiliumGatewayClassConfig", "name": "cfg"},
					},
					"status": map[string]any{
						"conditions": []any{map[string]any{"type": "Accepted", "status": "True"}},
					},
				},
			},
			{
				APIVersion: "gateway.networking.k8s.io/v1",
				Kind:       "GatewayClass",
				Ref:        engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gatewayclasses", Name: "gc-2"},
				CreatedAt:  now.Add(-1 * time.Hour),
				Raw: map[string]any{
					"spec": map[string]any{
						"controllerName": "example.com/ctrl",
						"parametersRef":  map[string]any{"kind": "ConfigMap", "name": "cm-cfg"},
					},
					"status": map[string]any{
						"conditions": []any{map[string]any{"type": "Accepted", "status": "False"}},
					},
				},
			},
		}

		// Even with AllNamespaces:true, cluster-scoped GatewayClass omits NAMESPACE.
		view := engine.FormatResourceTableWithOptions("GC (prod)", engine.GVRGatewayClasses, docs, engine.ResourceTableOptions{
			Tier:          engine.TierLocalFast,
			AllNamespaces: true,
			Wide:          true,
			Now:           now,
		})
		wantCols := []string{"NAME", "CONTROLLER", "ACCEPTED", "AGE", "DESCRIPTION", "PARAMETERS"}
		if len(view.Columns) != len(wantCols) {
			t.Fatalf("GatewayClass cols = %+v, want %v", view.Columns, wantCols)
		}
		for i, want := range wantCols {
			if view.Columns[i].Name != want {
				t.Errorf("col[%d] = %q, want %q", i, view.Columns[i].Name, want)
			}
		}
		if view.Rows[0].Cells[5] != "kube-system/CiliumGatewayClassConfig/cfg" {
			t.Errorf("gc-1 PARAMETERS = %q, want kube-system/CiliumGatewayClassConfig/cfg", view.Rows[0].Cells[5])
		}
		if view.Rows[1].Cells[5] != "ConfigMap/cm-cfg" || view.Rows[1].Severity != engine.SeverityCritical {
			t.Errorf("gc-2 PARAMETERS/Severity = (%q, %q), want (ConfigMap/cm-cfg, critical)", view.Rows[1].Cells[5], view.Rows[1].Severity)
		}
	})

	t.Run("HTTPRoute and GRPCRoute conservative aggregation BACKENDS and RULES sort", func(t *testing.T) {
		t.Parallel()

		docs := []engine.ResourceDoc{
			{
				APIVersion: "gateway.networking.k8s.io/v1",
				Kind:       "HTTPRoute",
				Ref:        engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes", Namespace: "codahive", Name: "r-multi"},
				CreatedAt:  now.Add(-15 * time.Minute),
				Raw: map[string]any{
					"spec": map[string]any{
						"hostnames": []any{"app.codahive.io", "admin.codahive.io", "app.codahive.io"},
						"parentRefs": []any{
							map[string]any{"name": "codahive", "namespace": "codahive"},
							map[string]any{"name": "edge", "namespace": "infra"},
						},
						"rules": []any{
							map[string]any{
								"backendRefs": []any{
									map[string]any{"kind": "Service", "name": "api", "namespace": "codahive", "port": 8080},
									map[string]any{"kind": "Service", "name": "auth", "namespace": "shared", "port": 9090},
								},
							},
							map[string]any{
								"backendRefs": []any{
									map[string]any{"kind": "Bucket", "name": "assets", "namespace": "codahive"},
									map[string]any{"kind": "Service", "name": "api", "port": 8080},
								},
							},
						},
					},
					"status": map[string]any{
						"parents": []any{
							map[string]any{"conditions": []any{
								map[string]any{"type": "Accepted", "status": "True"},
								map[string]any{"type": "ResolvedRefs", "status": "True"},
							}},
							map[string]any{"conditions": []any{
								map[string]any{"type": "Accepted", "status": "False"},
								map[string]any{"type": "ResolvedRefs", "status": "Unknown"},
							}},
						},
					},
				},
			},
			{
				APIVersion: "gateway.networking.k8s.io/v1",
				Kind:       "HTTPRoute",
				Ref:        engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes", Namespace: "codahive", Name: "r-empty"},
				CreatedAt:  now.Add(-1 * time.Minute),
				Raw: map[string]any{
					"spec": map[string]any{
						"rules": []any{},
					},
				},
			},
		}

		view := engine.FormatResourceTableWithOptions("HTTPROUTES (codahive)", engine.GVRHTTPRoutes, docs, engine.ResourceTableOptions{
			Tier:      engine.TierLocalFast,
			Namespace: "codahive",
			Wide:      true,
			Sort:      &engine.SortSpec{Column: "RULES", Ascending: true},
			Now:       now,
		})
		wantCols := []string{"NAME", "HOSTNAMES", "PARENTS", "ACCEPTED", "RULES", "AGE", "BACKENDS", "RESOLVED-REFS"}
		if len(view.Columns) != len(wantCols) {
			t.Fatalf("HTTPRoute cols = %+v, want %v", view.Columns, wantCols)
		}
		// RULES ascending: r-multi(2) first, r-empty("-") last
		if view.Rows[0].ID != "codahive/r-multi" || view.Rows[1].ID != "codahive/r-empty" {
			t.Fatalf("RULES sort order = [%s, %s], want [r-multi, r-empty]", view.Rows[0].ID, view.Rows[1].ID)
		}
		wantRow0 := []string{"r-multi", "app.codahive.io,admin.codahive.io", "codahive,infra/edge", "False", "2", "15m", "api:8080,shared/auth:9090,Bucket/assets", "Unknown"}
		if strings.Join(view.Rows[0].Cells, "|") != strings.Join(wantRow0, "|") {
			t.Errorf("r-multi cells = %v, want %v", view.Rows[0].Cells, wantRow0)
		}
		if view.Rows[0].Severity != engine.SeverityCritical {
			t.Errorf("r-multi severity = %q, want critical", view.Rows[0].Severity)
		}
		if view.Rows[1].Cells[4] != "-" || view.Rows[1].Severity != "" {
			t.Errorf("r-empty rules/sev = (%q, %q), want (-, \"\")", view.Rows[1].Cells[4], view.Rows[1].Severity)
		}

		grpcView := engine.FormatResourceTableWithOptions("GRPCROUTES (codahive)", engine.GVRGRPCRoutes, []engine.ResourceDoc{{
			APIVersion: "gateway.networking.k8s.io/v1",
			Kind:       "GRPCRoute",
			Ref:        engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "grpcroutes", Namespace: "codahive", Name: "grpc-api"},
			CreatedAt:  now.Add(-5 * time.Minute),
			Raw:        docs[0].Raw,
		}}, engine.ResourceTableOptions{Tier: engine.TierLocalFast, Namespace: "codahive", Wide: true, Now: now})
		if len(grpcView.Columns) != len(wantCols) || grpcView.Rows[0].Cells[6] != "api:8080,shared/auth:9090,Bucket/assets" {
			t.Errorf("GRPCRoute parity failed: cols=%+v row=%+v", grpcView.Columns, grpcView.Rows)
		}
	})

	t.Run("ReferenceGrant v1beta1 and labels", func(t *testing.T) {
		t.Parallel()

		doc := engine.ResourceDoc{
			APIVersion: "gateway.networking.k8s.io/v1beta1",
			Kind:       "ReferenceGrant",
			Ref:        engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1beta1", Resource: "referencegrants", Namespace: "shared", Name: "allow-routes"},
			Labels:     map[string]string{"env": "prod", "app": "core"},
			CreatedAt:  now.Add(-2 * time.Hour),
			Raw: map[string]any{
				"spec": map[string]any{
					"from": []any{
						map[string]any{"namespace": "codahive", "kind": "HTTPRoute"},
						map[string]any{"namespace": "codahive", "kind": "HTTPRoute"},
					},
					"to": []any{
						map[string]any{"kind": "Service", "name": "auth"},
						map[string]any{"kind": "Secret"},
					},
				},
			},
		}
		view := engine.FormatResourceTableWithOptions("REFGRANTS (shared)", engine.GVRReferenceGrants, []engine.ResourceDoc{doc}, engine.ResourceTableOptions{
			Tier:      engine.TierLocalFast,
			Namespace: "shared",
			Wide:      true,
			Now:       now,
		})
		want := []string{"allow-routes", "codahive/HTTPRoute", "Service/auth,Secret", "2h", "app=core,env=prod"}
		if len(view.Columns) != 5 || strings.Join(view.Rows[0].Cells, "|") != strings.Join(want, "|") {
			t.Errorf("ReferenceGrant view = cols:%+v row:%v, want %v", view.Columns, view.Rows[0].Cells, want)
		}
	})

	t.Run("Malformed nil Raw and Istio non-hijack", func(t *testing.T) {
		t.Parallel()

		malformedDocs := []engine.ResourceDoc{
			{
				Kind:      "Gateway",
				Ref:       engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways", Namespace: "codahive", Name: "nil-raw"},
				CreatedAt: now,
				Raw:       nil,
			},
			{
				Kind:      "Gateway",
				Ref:       engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways", Namespace: "codahive", Name: "bad-types"},
				CreatedAt: now,
				Raw: map[string]any{
					"spec": map[string]any{
						"gatewayClassName": map[string]any{"nested": "bad"},
						"listeners":        "not-a-slice",
					},
					"status": map[string]any{
						"addresses":  12345,
						"listeners":  []any{map[string]any{"attachedRoutes": "not-an-int"}},
						"conditions": []any{map[string]any{"type": "Programmed", "status": 99}},
					},
				},
			},
		}
		view := engine.FormatResourceTableWithOptions("GTW (codahive)", engine.GVRGateways, malformedDocs, engine.ResourceTableOptions{
			Tier:      engine.TierLocalFast,
			Namespace: "codahive",
			Wide:      true,
			Now:       now,
		})
		for _, r := range view.Rows {
			if r.Severity != "" {
				t.Errorf("row %s severity = %q, want empty on nil/malformed Raw", r.ID, r.Severity)
			}
			for ci, cell := range r.Cells {
				if strings.Contains(cell, "map[") || cell == "99" || cell == "12345" {
					t.Errorf("row %s col[%d] leaked fmt.Sprint value %q", r.ID, ci, cell)
				}
				if ci >= 1 && ci <= 8 && ci != 5 && cell != "-" {
					t.Errorf("row %s col[%d] (%s) = %q, want '-'", r.ID, ci, view.Columns[ci].Name, cell)
				}
			}
		}

		// Malformed GatewayClass description/controller/parameters must also sanitize to "-" without fmt.Sprint.
		badGC := engine.FormatResourceTableWithOptions("GC", engine.GVRGatewayClasses, []engine.ResourceDoc{{
			Kind:      "GatewayClass",
			Ref:       engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gatewayclasses", Name: "bad-gc"},
			CreatedAt: now,
			Raw: map[string]any{
				"spec": map[string]any{
					"controllerName": map[string]any{"bad": 1},
					"description":    []any{"bad"},
					"parametersRef":  "not-a-map",
				},
				"status": "bad",
			},
		}}, engine.ResourceTableOptions{Tier: engine.TierLocalFast, Wide: true, Now: now})
		for _, r := range badGC.Rows {
			if strings.Contains(strings.Join(r.Cells, "|"), "map[") || r.Cells[1] != "-" || r.Cells[4] != "-" || r.Cells[5] != "-" {
				t.Errorf("bad GatewayClass cells = %v, want '-' without map[...] leakage", r.Cells)
			}
		}

		// Istio networking.istio.io/gateways stays on genericViewDef (NAME, KIND, STATUS, AGE).
		istioView := engine.FormatResourceTableWithOptions("GW (codahive)", engine.GVR{Group: "networking.istio.io", Version: "v1", Resource: "gateways"}, []engine.ResourceDoc{{
			Kind:      "Gateway",
			Ref:       engine.ResourceRef{Group: "networking.istio.io", Version: "v1", Resource: "gateways", Namespace: "codahive", Name: "istio-gw"},
			CreatedAt: now,
		}}, engine.ResourceTableOptions{Tier: engine.TierLocalFast, Namespace: "codahive", Now: now})
		if len(istioView.Columns) != 4 || istioView.Columns[1].Name != "KIND" || istioView.Columns[2].Name != "STATUS" {
			t.Errorf("Istio gateway should fall back to genericViewDef, got cols=%+v", istioView.Columns)
		}
	})
}

func TestDPv2ViewRegistryPrebakedViewsAndSorting(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	t.Run("FQDNNetworkPolicy v1alpha3 and v1alpha1 wide and sort", func(t *testing.T) {
		t.Parallel()

		docs := []engine.ResourceDoc{
			{
				APIVersion: "networking.gke.io/v1alpha3",
				Kind:       "FQDNNetworkPolicy",
				Ref:        engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha3", Resource: "fqdnnetworkpolicies", Namespace: "prod", Name: "egress-empty"},
				CreatedAt:  now.Add(-5 * time.Minute),
				Raw: map[string]any{
					"spec": map[string]any{
						"podSelector": map[string]any{},
						"egress":      []any{},
					},
				},
			},
			{
				APIVersion: "networking.gke.io/v1alpha1",
				Kind:       "FQDNNetworkPolicy",
				Ref:        engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha1", Resource: "fqdnnetworkpolicies", Namespace: "prod", Name: "egress-api"},
				Labels:     map[string]string{"team": "core", "env": "prod"},
				CreatedAt:  now.Add(-15 * time.Minute),
				Raw: map[string]any{
					"spec": map[string]any{
						"podSelector": map[string]any{
							"matchLabels": map[string]any{"app": "payments", "tier": "backend"},
						},
						"egress": []any{
							map[string]any{
								"to": []any{
									map[string]any{"fqdns": []any{"api.github.com", "*.googleapis.com", "api.github.com"}},
								},
								"ports": []any{
									map[string]any{"protocol": "TCP", "port": 443},
								},
							},
							map[string]any{
								"to": []any{
									map[string]any{"fqdns": []any{"kube-dns.kube-system.svc.cluster.local"}},
								},
								"ports": []any{
									map[string]any{"protocol": "UDP", "port": 53},
									map[string]any{"protocol": "TCP", "port": 443},
								},
							},
						},
					},
				},
			},
		}

		compact := engine.FormatResourceTableWithOptions("FQDNNP (prod)", engine.GVRFQDNNetworkPolicies, docs, engine.ResourceTableOptions{
			Tier:      engine.TierLocalFast,
			Namespace: "prod",
			Now:       now,
		})
		wantCompact := []string{"NAME", "POD-SELECTOR", "FQDNS", "PORTS", "AGE"}
		if got := columnNames(compact); !reflect.DeepEqual(got, wantCompact) {
			t.Fatalf("FQDNNetworkPolicy compact cols = %v, want %v", got, wantCompact)
		}
		// Default sort NAME:asc -> egress-api first, egress-empty second.
		wantRow0 := []string{"egress-api", "app=payments,tier=backend", "api.github.com,*.googleapis.com,kube-dns.kube-system.svc.cluster.local", "TCP:443,UDP:53", "15m"}
		if got := compact.Rows[0].Cells; !reflect.DeepEqual(got, wantRow0) {
			t.Errorf("egress-api cells = %v, want %v", got, wantRow0)
		}
		if compact.Rows[0].Severity != "" || compact.Rows[1].Severity != engine.SeverityWarning {
			t.Errorf("FQDNNetworkPolicy severities = (%q, %q), want (\"\", warning)", compact.Rows[0].Severity, compact.Rows[1].Severity)
		}

		wideAll := engine.FormatResourceTableWithOptions("FQDNNP (all)", engine.GVRFQDNNetworkPoliciesV1Alpha1, docs, engine.ResourceTableOptions{
			Tier:          engine.TierLocalFast,
			AllNamespaces: true,
			Wide:          true,
			Sort:          &engine.SortSpec{Column: "EGRESS-RULES", Ascending: false},
			Now:           now,
		})
		wantWide := []string{"NAMESPACE", "NAME", "POD-SELECTOR", "FQDNS", "PORTS", "AGE", "EGRESS-RULES", "LABELS"}
		if got := columnNames(wideAll); !reflect.DeepEqual(got, wantWide) {
			t.Fatalf("FQDNNetworkPolicy wide -A cols = %v, want %v", got, wantWide)
		}
		if wideAll.Rows[0].Cells[6] != "2" || wideAll.Rows[0].Cells[7] != "env=prod,team=core" {
			t.Errorf("egress-api wide cells = %v", wideAll.Rows[0].Cells)
		}
	})

	t.Run("ServiceNetworkEndpointGroup v1 and v1beta1", func(t *testing.T) {
		t.Parallel()

		docs := []engine.ResourceDoc{
			{
				APIVersion: "networking.gke.io/v1",
				Kind:       "ServiceNetworkEndpointGroup",
				Ref:        engine.ResourceRef{Group: "networking.gke.io", Version: "v1", Resource: "servicenetworkendpointgroups", Namespace: "prod", Name: "checkout-neg"},
				Labels:     map[string]string{"networking.gke.io/service-name": "checkout"},
				CreatedAt:  now.Add(-30 * time.Minute),
				Raw: map[string]any{
					"status": map[string]any{
						"networkEndpointGroups": []any{
							map[string]any{
								"id":                  "111",
								"networkEndpointType": "GCE_VM_IP_PORT",
								"zones":               []any{"us-central1-a", "us-central1-b"},
							},
							map[string]any{
								"id":                  "222",
								"networkEndpointType": "GCE_VM_IP_PORT",
								"zones":               []any{"us-central1-b", "us-central1-c"},
							},
						},
						"conditions": []any{
							map[string]any{"type": "Synced", "status": "True"},
						},
					},
				},
			},
			{
				APIVersion: "networking.gke.io/v1beta1",
				Kind:       "ServiceNetworkEndpointGroup",
				Ref:        engine.ResourceRef{Group: "networking.gke.io", Version: "v1beta1", Resource: "servicenetworkendpointgroups", Namespace: "prod", Name: "broken-neg"},
				CreatedAt:  now.Add(-2 * time.Minute),
				Raw: map[string]any{
					"status": map[string]any{
						"conditions": []any{
							map[string]any{"type": "Initialized", "status": "False"},
						},
					},
				},
			},
		}

		view := engine.FormatResourceTableWithOptions("SNEG (prod)", engine.GVRServiceNetworkEndpointGroups, docs, engine.ResourceTableOptions{
			Tier:      engine.TierLocalFast,
			Namespace: "prod",
			Wide:      true,
			Now:       now,
		})
		wantCols := []string{"NAME", "NEGS", "ZONES", "SYNCED", "AGE", "TYPE", "LABELS"}
		if got := columnNames(view); !reflect.DeepEqual(got, wantCols) {
			t.Fatalf("SNEG cols = %v, want %v", got, wantCols)
		}
		if view.Rows[0].ID != "prod/broken-neg" || view.Rows[0].Severity != engine.SeverityCritical || view.Rows[0].Cells[3] != "False" {
			t.Errorf("broken-neg row = %+v", view.Rows[0])
		}
		wantRow1 := []string{"checkout-neg", "2", "us-central1-a,us-central1-b,us-central1-c", "True", "30m", "GCE_VM_IP_PORT", "networking.gke.io/service-name=checkout"}
		if got := view.Rows[1].Cells; !reflect.DeepEqual(got, wantRow1) {
			t.Errorf("checkout-neg row = %v, want %v", got, wantRow1)
		}
	})
}

func TestNetworkLoggingConditionPolarity(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	docs := []engine.ResourceDoc{
		{
			APIVersion: "networking.gke.io/v1alpha1",
			Kind:       "NetworkLogging",
			Ref:        engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha1", Resource: "networkloggings", Name: "nl-error-false-healthy"},
			CreatedAt:  now.Add(-1 * time.Hour),
			Raw: map[string]any{
				"spec": map[string]any{
					"cluster": map[string]any{
						"allow": map[string]any{"log": true, "delegate": true},
						"deny":  map[string]any{"log": true, "delegate": false},
					},
				},
				"status": map[string]any{
					"conditions": []any{map[string]any{"type": "Error", "status": "False"}},
				},
			},
		},
		{
			APIVersion: "networking.gke.io/v1alpha1",
			Kind:       "NetworkLogging",
			Ref:        engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha1", Resource: "networkloggings", Name: "nl-error-true-crit"},
			CreatedAt:  now.Add(-30 * time.Minute),
			Raw: map[string]any{
				"spec": map[string]any{
					"cluster": map[string]any{
						"allow": map[string]any{"log": true},
						"deny":  map[string]any{"log": true},
					},
				},
				"status": map[string]any{
					"conditions": []any{map[string]any{"type": "Error", "status": "True"}},
				},
			},
		},
		{
			APIVersion: "networking.gke.io/v1alpha1",
			Kind:       "NetworkLogging",
			Ref:        engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha1", Resource: "networkloggings", Name: "nl-deny-off-warn"},
			CreatedAt:  now.Add(-10 * time.Minute),
			Raw: map[string]any{
				"spec": map[string]any{
					"cluster": map[string]any{
						"allow": map[string]any{"log": true},
						"deny":  map[string]any{"log": false},
					},
				},
				"status": map[string]any{
					"conditions": []any{map[string]any{"type": "Ready", "status": "True"}},
				},
			},
		},
		{
			APIVersion: "networking.gke.io/v1alpha1",
			Kind:       "NetworkLogging",
			Ref:        engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha1", Resource: "networkloggings", Name: "nl-ready-false-crit"},
			CreatedAt:  now.Add(-5 * time.Minute),
			Raw: map[string]any{
				"status": map[string]any{
					"conditions": []any{map[string]any{"type": "Ready", "status": "False"}},
				},
			},
		},
	}

	view := engine.FormatResourceTableWithOptions("NETLOG", engine.GVRNetworkLoggings, docs, engine.ResourceTableOptions{
		Tier:          engine.TierLocalFast,
		AllNamespaces: true, // cluster-scoped must ignore -A
		Wide:          true,
		Now:           now,
	})
	wantCols := []string{"NAME", "ALLOW-LOG", "DENY-LOG", "DELEGATE", "CONDITION", "AGE", "LABELS"}
	if got := columnNames(view); !reflect.DeepEqual(got, wantCols) {
		t.Fatalf("NetworkLogging cols = %v, want %v", got, wantCols)
	}
	byName := make(map[string]engine.TableRow, len(view.Rows))
	for _, r := range view.Rows {
		byName[r.Cells[0]] = r
	}
	if r := byName["nl-error-false-healthy"]; r.Cells[4] != "Error=False" || r.Cells[3] != "allow" || r.Severity != "" {
		t.Errorf("nl-error-false-healthy got cells=%v sev=%q, want Error=False, delegate=allow, sev=\"\"", r.Cells, r.Severity)
	}
	if r := byName["nl-error-true-crit"]; r.Cells[4] != "Error=True" || r.Severity != engine.SeverityCritical {
		t.Errorf("nl-error-true-crit got cells=%v sev=%q, want Error=True, critical", r.Cells, r.Severity)
	}
	if r := byName["nl-deny-off-warn"]; r.Cells[2] != "false" || r.Cells[4] != "True" || r.Severity != engine.SeverityWarning {
		t.Errorf("nl-deny-off-warn got cells=%v sev=%q, want deny-log=false, True, warning", r.Cells, r.Severity)
	}
	if r := byName["nl-ready-false-crit"]; r.Cells[4] != "False" || r.Severity != engine.SeverityCritical {
		t.Errorf("nl-ready-false-crit got cells=%v sev=%q, want False, critical", r.Cells, r.Severity)
	}
}

func TestDPv2ViewRegistryNilAndMalformedRawSeverity(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	fqdnBad := []engine.ResourceDoc{
		{
			Kind:      "FQDNNetworkPolicy",
			Ref:       engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha3", Resource: "fqdnnetworkpolicies", Namespace: "prod", Name: "nil-raw"},
			CreatedAt: now,
			Raw:       nil,
		},
		{
			Kind:      "FQDNNetworkPolicy",
			Ref:       engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha3", Resource: "fqdnnetworkpolicies", Namespace: "prod", Name: "bad-types"},
			CreatedAt: now,
			Raw: map[string]any{
				"spec": map[string]any{
					"podSelector": map[string]any{"matchLabels": 42, "matchExpressions": "bad"},
					"egress":      "not-a-slice",
				},
			},
		},
	}
	v1 := engine.FormatResourceTableWithOptions("FQDNNP (prod)", engine.GVRFQDNNetworkPolicies, fqdnBad, engine.ResourceTableOptions{
		Tier:      engine.TierLocalFast,
		Namespace: "prod",
		Wide:      true,
		Now:       now,
	})
	for _, r := range v1.Rows {
		if r.Severity != "" {
			t.Errorf("FQDNNetworkPolicy malformed/nil row %s severity = %q, want empty", r.ID, r.Severity)
		}
		for ci, c := range r.Cells {
			if strings.Contains(c, "map[") || c == "42" {
				t.Errorf("FQDNNetworkPolicy leaked raw value %q in col[%d]", c, ci)
			}
			if ci >= 1 && ci <= 6 && ci != 4 && c != "-" {
				t.Errorf("FQDNNetworkPolicy col[%d] (%s) = %q, want '-'", ci, v1.Columns[ci].Name, c)
			}
		}
	}

	netlogBad := engine.FormatResourceTableWithOptions("NETLOG", engine.GVRNetworkLoggings, []engine.ResourceDoc{
		{Kind: "NetworkLogging", Ref: engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha1", Resource: "networkloggings", Name: "nil-raw"}, CreatedAt: now},
		{Kind: "NetworkLogging", Ref: engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha1", Resource: "networkloggings", Name: "bad-raw"}, CreatedAt: now, Raw: map[string]any{"spec": "bad", "status": 99}},
	}, engine.ResourceTableOptions{Tier: engine.TierLocalFast, Wide: true, Now: now})
	for _, r := range netlogBad.Rows {
		if r.Severity != "" {
			t.Errorf("NetworkLogging malformed/nil row %s severity = %q, want empty", r.ID, r.Severity)
		}
		for ci := 1; ci <= 4; ci++ {
			if r.Cells[ci] != "-" {
				t.Errorf("NetworkLogging malformed col[%d] = %q, want '-'", ci, r.Cells[ci])
			}
		}
	}

	snegBad := engine.FormatResourceTableWithOptions("SNEG (prod)", engine.GVRServiceNetworkEndpointGroups, []engine.ResourceDoc{
		{Kind: "ServiceNetworkEndpointGroup", Ref: engine.ResourceRef{Group: "networking.gke.io", Version: "v1", Resource: "servicenetworkendpointgroups", Namespace: "prod", Name: "nil-raw"}, CreatedAt: now},
		{Kind: "ServiceNetworkEndpointGroup", Ref: engine.ResourceRef{Group: "networking.gke.io", Version: "v1", Resource: "servicenetworkendpointgroups", Namespace: "prod", Name: "bad-raw"}, CreatedAt: now, Raw: map[string]any{"status": map[string]any{"networkEndpointGroups": "bad", "conditions": 123}}},
	}, engine.ResourceTableOptions{Tier: engine.TierLocalFast, Namespace: "prod", Wide: true, Now: now})
	for _, r := range snegBad.Rows {
		if r.Severity != "" {
			t.Errorf("SNEG malformed/nil row %s severity = %q, want empty", r.ID, r.Severity)
		}
		for ci := 1; ci <= 5; ci++ {
			if ci == 4 {
				continue
			}
			if r.Cells[ci] != "-" {
				t.Errorf("SNEG malformed col[%d] = %q, want '-'", ci, r.Cells[ci])
			}
		}
	}
}
