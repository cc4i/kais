package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/rest"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// Compile-time interface assertions for AcceleratorTelemetryProvider and PodProxyStreamGetter.
var (
	_ engine.AcceleratorTelemetryProvider = (*DirectReader)(nil)
	_ engine.AcceleratorTelemetryProvider = (*InformerReader)(nil)
	_ PodProxyGetter                      = (*restHelper)(nil)
	_ PodProxyStreamGetter                = (*restHelper)(nil)
)

type accelDiscoveryFake struct {
	ver   *version.Info
	lists []*metav1.APIResourceList
}

func (f *accelDiscoveryFake) ServerVersion() (*version.Info, error) {
	if f.ver != nil {
		return f.ver, nil
	}
	return &version.Info{Major: "1", Minor: "32", GitVersion: "v1.32.0"}, nil
}

func (f *accelDiscoveryFake) ServerPreferredResources() ([]*metav1.APIResourceList, error) {
	return f.lists, nil
}

func (f *accelDiscoveryFake) ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	return nil, f.lists, nil
}

func makeAccelNodeJSON(name, zone, machineType string, labels map[string]string, capMap, allocMap map[string]string, conditions []map[string]any) map[string]any {
	lbls := map[string]any{}
	if zone != "" {
		lbls["topology.kubernetes.io/zone"] = zone
	}
	if machineType != "" {
		lbls["node.kubernetes.io/instance-type"] = machineType
	}
	for k, v := range labels {
		lbls[k] = v
	}
	capAny := map[string]any{"cpu": "64", "memory": "256Gi"}
	for k, v := range capMap {
		capAny[k] = v
	}
	allocAny := map[string]any{"cpu": "64", "memory": "256Gi"}
	for k, v := range allocMap {
		allocAny[k] = v
	}
	if len(conditions) == 0 {
		conditions = []map[string]any{{"type": "Ready", "status": "True"}}
	}
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Node",
		"metadata": map[string]any{
			"name":   name,
			"labels": lbls,
		},
		"status": map[string]any{
			"capacity":    capAny,
			"allocatable": allocAny,
			"conditions":  conditions,
		},
	}
}

func makeAccelPodJSON(ns, name, node, phase, image string, labels, annotations map[string]string, reqs map[string]string, ports []map[string]any) map[string]any {
	lbls := map[string]any{}
	for k, v := range labels {
		lbls[k] = v
	}
	anns := map[string]any{}
	for k, v := range annotations {
		anns[k] = v
	}
	reqAny := map[string]any{}
	for k, v := range reqs {
		reqAny[k] = v
	}
	container := map[string]any{
		"name":  "main",
		"image": image,
		"resources": map[string]any{
			"requests": reqAny,
			"limits":   reqAny,
		},
	}
	if len(ports) > 0 {
		container["ports"] = ports
	}
	readyStatus := "False"
	if strings.EqualFold(phase, "Running") {
		readyStatus = "True"
	}
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata": map[string]any{
			"name":        name,
			"namespace":   ns,
			"labels":      lbls,
			"annotations": anns,
		},
		"spec": map[string]any{
			"nodeName":   node,
			"containers": []map[string]any{container},
		},
		"status": map[string]any{
			"phase": phase,
			"conditions": []map[string]any{
				{"type": "Ready", "status": readyStatus},
			},
		},
	}
}

func TestDiscoveryInferencePoolCrossGroupPrecedence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Offline defaults must resolve all 11 AI CRD aliases and mark cluster-scoped kinds.
	t.Run("offline aliases and cluster-scoped defaults", func(t *testing.T) {
		t.Parallel()
		reg := NewDiscoveryRegistry(nil)
		wants := map[string]engine.GVR{
			"rclaim":         engine.GVRResourceClaims,
			"rslice":         engine.GVRResourceSlices,
			"dclass":         engine.GVRDeviceClasses,
			"cq":             engine.GVRClusterQueues,
			"lq":             engine.GVRLocalQueues,
			"wl":             engine.GVRKueueWorkloads,
			"provreq":        engine.GVRProvisioningRequests,
			"jobset":         engine.GVRJobSets,
			"lws":            engine.GVRLeaderWorkerSets,
			"infpool":        engine.GVRInferencePools,
			"inferencepool":  engine.GVRInferencePools,
			"inferencepools": engine.GVRInferencePools,
			"inferencepools.inference.networking.k8s.io":   engine.GVRInferencePools,
			"inferencepools.inference.networking.x-k8s.io": engine.GVRInferencePoolsV1Alpha2,
			"infmodel": engine.GVRInferenceModelsV1Alpha2,
		}
		for alias, want := range wants {
			got, err := reg.ResolveGVR(ctx, alias)
			if err != nil || got != want {
				t.Errorf("offline ResolveGVR(%q) = (%+v, %v), want %+v", alias, got, err, want)
			}
		}
		for _, cs := range []engine.GVR{engine.GVRDeviceClasses, engine.GVRResourceSlices, engine.GVRClusterQueues} {
			if !reg.IsClusterScopedCached(cs) {
				t.Errorf("IsClusterScopedCached(%+v) = false, want true", cs)
			}
		}
		for _, ns := range []engine.GVR{engine.GVRResourceClaims, engine.GVRLocalQueues, engine.GVRInferencePools} {
			if reg.IsClusterScopedCached(ns) {
				t.Errorf("IsClusterScopedCached(%+v) = true, want false", ns)
			}
		}
	})

	gaList := &metav1.APIResourceList{
		GroupVersion: "inference.networking.k8s.io/v1",
		APIResources: []metav1.APIResource{
			{Name: "inferencepools", Namespaced: true, Kind: "InferencePool", ShortNames: []string{"infpool"}},
		},
	}
	alphaList := &metav1.APIResourceList{
		GroupVersion: "inference.networking.x-k8s.io/v1alpha2",
		APIResources: []metav1.APIResource{
			{Name: "inferencepools", Namespaced: true, Kind: "InferencePool", ShortNames: []string{"infpool"}},
			{Name: "inferencemodels", Namespaced: true, Kind: "InferenceModel", ShortNames: []string{"infmodel"}},
		},
	}

	// CO-3: GA inference.networking.k8s.io/v1 MUST win short aliases regardless of discovery slice order.
	for _, tc := range []struct {
		name  string
		lists []*metav1.APIResourceList
	}{
		{"GA before x-k8s alpha", []*metav1.APIResourceList{gaList, alphaList}},
		{"x-k8s alpha before GA", []*metav1.APIResourceList{alphaList, gaList}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := NewDiscoveryRegistry(&accelDiscoveryFake{lists: tc.lists})

			for _, alias := range []string{"infpool", "inferencepool", "inferencepools", "inferencepools.inference.networking.k8s.io"} {
				got, err := reg.ResolveGVR(ctx, alias)
				if err != nil || got != engine.GVRInferencePools {
					t.Errorf("%s: ResolveGVR(%q) = (%+v, %v), want GA %+v", tc.name, alias, got, err, engine.GVRInferencePools)
				}
			}
			gotAlpha, err := reg.ResolveGVR(ctx, "inferencepools.inference.networking.x-k8s.io")
			if err != nil || gotAlpha != engine.GVRInferencePoolsV1Alpha2 {
				t.Errorf("%s: group-qualified x-k8s ResolveGVR = (%+v, %v), want %+v", tc.name, gotAlpha, err, engine.GVRInferencePoolsV1Alpha2)
			}
			gotModel, err := reg.ResolveGVR(ctx, "infmodel")
			if err != nil || gotModel != engine.GVRInferenceModelsV1Alpha2 {
				t.Errorf("%s: ResolveGVR(infmodel) = (%+v, %v), want %+v", tc.name, gotModel, err, engine.GVRInferenceModelsV1Alpha2)
			}
		})
	}

	t.Run("x-k8s-only cluster falls back short aliases to v1alpha2", func(t *testing.T) {
		t.Parallel()
		reg := NewDiscoveryRegistry(&accelDiscoveryFake{lists: []*metav1.APIResourceList{alphaList}})

		for _, alias := range []string{"infpool", "inferencepool", "inferencepools"} {
			got, err := reg.ResolveGVR(ctx, alias)
			if err != nil || got != engine.GVRInferencePoolsV1Alpha2 {
				t.Errorf("x-k8s-only ResolveGVR(%q) = (%+v, %v), want %+v", alias, got, err, engine.GVRInferencePoolsV1Alpha2)
			}
		}
	})

	t.Run("populates 6 AI API-group ServerCapabilities and ranks multi-version CRDs", func(t *testing.T) {
		t.Parallel()
		src := &accelDiscoveryFake{
			ver: &version.Info{Major: "1", Minor: "33", GitVersion: "v1.33.0-gke.1"},
			lists: []*metav1.APIResourceList{
				{
					GroupVersion: "resource.k8s.io/v1beta1",
					APIResources: []metav1.APIResource{
						{Name: "resourceclaims", Namespaced: true},
						{Name: "resourceslices", Namespaced: false},
						{Name: "deviceclasses", Namespaced: false},
					},
				},
				{
					GroupVersion: "resource.k8s.io/v1",
					APIResources: []metav1.APIResource{
						{Name: "resourceclaims", Namespaced: true},
						{Name: "resourceslices", Namespaced: false},
						{Name: "deviceclasses", Namespaced: false},
					},
				},
				{
					GroupVersion: "kueue.x-k8s.io/v1beta1",
					APIResources: []metav1.APIResource{
						{Name: "clusterqueues", Namespaced: false},
						{Name: "localqueues", Namespaced: true},
						{Name: "workloads", Namespaced: true},
					},
				},
				{
					GroupVersion: "jobset.x-k8s.io/v1alpha2",
					APIResources: []metav1.APIResource{{Name: "jobsets", Namespaced: true}},
				},
				{
					GroupVersion: "leaderworkerset.x-k8s.io/v1alpha1",
					APIResources: []metav1.APIResource{{Name: "leaderworkersets", Namespaced: true}},
				},
				{
					GroupVersion: "leaderworkerset.x-k8s.io/v1",
					APIResources: []metav1.APIResource{{Name: "leaderworkersets", Namespaced: true}},
				},
				{
					GroupVersion: "autoscaling.x-k8s.io/v1beta1",
					APIResources: []metav1.APIResource{{Name: "provisioningrequests", Namespaced: true}},
				},
				gaList,
			},
		}
		reg := NewDiscoveryRegistry(src)
		caps, err := reg.Capabilities(ctx)
		if err != nil {
			t.Fatalf("Capabilities: %v", err)
		}
		if !caps.DRA || !caps.Kueue || !caps.JobSet || !caps.LeaderWorkerSet || !caps.ProvisioningRequest || !caps.InferenceExtension {
			t.Fatalf("Capabilities = %+v, want all 6 AI API capabilities true", caps)
		}
		if got, err := reg.ResolveGVR(ctx, "rclaim"); err != nil || got != engine.GVRResourceClaims {
			t.Errorf("ResolveGVR(rclaim) = (%+v, %v), want v1", got, err)
		}
		if got, err := reg.ResolveGVR(ctx, "lws"); err != nil || got != engine.GVRLeaderWorkerSets {
			t.Errorf("ResolveGVR(lws) = (%+v, %v), want v1", got, err)
		}
		if got, err := reg.ResolveGVR(ctx, "provreq"); err != nil || got != engine.GVRProvisioningRequests {
			t.Errorf("ResolveGVR(provreq) = (%+v, %v), want v1beta1", got, err)
		}
	})
}

func TestProxyGetHardeningAndAnnotationValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("CO-1 direct ProxyGet and ProxyGetStream validation, 3xx refusal, 2MiB cap, error scrubbing", func(t *testing.T) {
		t.Parallel()
		var serverHits atomic.Int32
		var redirectFollowHits atomic.Int32

		redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			redirectFollowHits.Add(1)
			_, _ = w.Write([]byte("metadata-secret-should-never-be-fetched"))
		}))
		defer redirectTarget.Close()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			serverHits.Add(1)
			switch {
			case strings.Contains(r.URL.Path, "/pods/redirect-pod:8431/proxy/metrics"):
				http.Redirect(w, r, redirectTarget.URL+"/computeMetadata/v1/", http.StatusFound)
			case strings.Contains(r.URL.Path, "/pods/oversize-pod:8431/proxy/metrics"):
				w.Header().Set("Content-Type", "text/plain")
				chunk := strings.Repeat("tpu_duty_cycle{chip=\"0\"} 80\n", 1024)
				for i := 0; i < 120; i++ { // > 3 MiB
					_, _ = w.Write([]byte(chunk))
				}
			case strings.Contains(r.URL.Path, "/pods/forbidden-pod:8431/proxy/metrics"):
				w.WriteHeader(http.StatusForbidden)
			case strings.Contains(r.URL.Path, "/pods/ok-pod:8431/proxy/v1/metrics"):
				w.Header().Set("Content-Type", "text/plain")
				_, _ = w.Write([]byte("tpu_duty_cycle{chip=\"0\"} 88\n"))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		helper := &restHelper{
			baseURL:      strings.TrimRight(srv.URL, "/"),
			client:       srv.Client(),
			streamClient: srv.Client(),
		}

		badCases := []struct {
			name    string
			ns      string
			pod     string
			port    string
			subPath string
		}{
			{"invalid ns traversal", "../kube-system", "ok-pod", "8431", "metrics"},
			{"invalid ns uppercase", "Prod", "ok-pod", "8431", "metrics"},
			{"invalid pod traversal", "ml", "pod/../../secrets", "8431", "metrics"},
			{"privileged port 22", "ml", "ok-pod", "22", "metrics"},
			{"privileged port 80", "ml", "ok-pod", "80", "metrics"},
			{"port traversal", "ml", "ok-pod", "9400/../../secrets", "metrics"},
			{"port non-numeric", "ml", "ok-pod", "metrics", "metrics"},
			{"port >65535", "ml", "ok-pod", "70000", "metrics"},
			{"subpath traversal", "ml", "ok-pod", "8431", "../../admin/shutdown"},
			{"subpath query", "ml", "ok-pod", "8431", "/metrics?token=abc"},
			{"subpath fragment", "ml", "ok-pod", "8431", "/metrics#frag"},
			{"subpath double slash", "ml", "ok-pod", "8431", "//metrics"},
			{"subpath non-metrics", "ml", "ok-pod", "8431", "debug/pprof"},
			{"subpath percent", "ml", "ok-pod", "8431", "v1%2fmetrics"},
			{"subpath >64 chars", "ml", "ok-pod", "8431", strings.Repeat("a", 60) + "/metrics"},
		}
		for _, bc := range badCases {
			if _, _, err := helper.ProxyGet(ctx, bc.ns, bc.pod, bc.port, bc.subPath, 2<<20); err == nil {
				t.Errorf("ProxyGet(%s) succeeded, want validation error", bc.name)
			}
			if rc, _, err := helper.ProxyGetStream(ctx, bc.ns, bc.pod, bc.port, bc.subPath); err == nil {
				_ = rc.Close()
				t.Errorf("ProxyGetStream(%s) succeeded, want validation error", bc.name)
			}
		}
		if serverHits.Load() != 0 {
			t.Fatalf("validation-rejected proxy calls hit API server %d times, want 0", serverHits.Load())
		}

		// 3xx redirect must be refused with zero outbound follow.
		if _, status, err := helper.ProxyGet(ctx, "ml", "redirect-pod", "8431", "metrics", 2<<20); err == nil || status != http.StatusFound || !strings.Contains(err.Error(), "redirect refused") {
			t.Errorf("ProxyGet(redirect) = (status=%d, err=%v), want 302 redirect refused", status, err)
		}
		if rc, status, err := helper.ProxyGetStream(ctx, "ml", "redirect-pod", "8431", "metrics"); err == nil || status != http.StatusFound || !strings.Contains(err.Error(), "redirect refused") {
			if rc != nil {
				_ = rc.Close()
			}
			t.Errorf("ProxyGetStream(redirect) = (status=%d, err=%v), want 302 redirect refused", status, err)
		}
		if redirectFollowHits.Load() != 0 {
			t.Fatalf("redirect target was followed %d times, want 0", redirectFollowHits.Load())
		}

		// > 2 MiB body cap must fail closed on both ProxyGet and ProxyGetStream.
		if _, _, err := helper.ProxyGet(ctx, "ml", "oversize-pod", "8431", "metrics", 2<<20); err == nil || !strings.Contains(err.Error(), "exceeded") {
			t.Errorf("ProxyGet(oversize) err = %v, want exceeded cap error", err)
		}
		rc, _, err := helper.ProxyGetStream(ctx, "ml", "oversize-pod", "8431", "metrics")
		if err != nil {
			t.Fatalf("ProxyGetStream(oversize) open err = %v", err)
		}
		_, readErr := io.ReadAll(rc)
		_ = rc.Close()
		if readErr == nil || !strings.Contains(readErr.Error(), "exceeded") {
			t.Errorf("ProxyGetStream(oversize) readErr = %v, want exceeded cap error", readErr)
		}

		// 403 preserves engine.ErrForbidden.
		if _, status, err := helper.ProxyGet(ctx, "ml", "forbidden-pod", "8431", "metrics", 2<<20); !errors.Is(err, engine.ErrForbidden) || status != http.StatusForbidden {
			t.Errorf("ProxyGet(403) = (%d, %v), want ErrForbidden", status, err)
		}

		// Valid nested metrics subpath succeeds.
		body, status, err := helper.ProxyGet(ctx, "ml", "ok-pod", "8431", "/v1/metrics", 2<<20)
		if err != nil || status != http.StatusOK || !strings.Contains(string(body), "tpu_duty_cycle") {
			t.Errorf("ProxyGet(ok) = (%d, %q, %v), want 200 with metric body", status, string(body), err)
		}

		// Transport error scrubs basic-auth credentials from Host URL.
		deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if hj, ok := w.(http.Hijacker); ok {
				conn, _, hErr := hj.Hijack()
				if hErr == nil {
					_ = conn.Close()
				}
			}
		}))
		defer deadSrv.Close()
		credHost := strings.Replace(deadSrv.URL, "http://", "http://admin:supersecretpw@", 1)
		credHelper := &restHelper{
			baseURL:      strings.TrimRight(credHost, "/"),
			client:       deadSrv.Client(),
			streamClient: deadSrv.Client(),
		}
		if rc, _, err := credHelper.ProxyGetStream(ctx, "ml", "ok-pod", "8431", "metrics"); err == nil {
			_ = rc.Close()
			t.Fatalf("expected transport error on hijacked server")
		} else if strings.Contains(err.Error(), "supersecretpw") {
			t.Errorf("ProxyGetStream error leaked credentials: %q", err.Error())
		}
	})

	// Scenario 4.3: malicious pod annotations, 3xx redirect, >2MiB cap, and healthy sibling pod isolation.
	t.Run("Scenario 4.3 malicious annotations rejected before URL construction while healthy pod succeeds", func(t *testing.T) {
		t.Parallel()
		var badProxyHits atomic.Int32
		var redirectFollowed atomic.Int32

		metaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			redirectFollowed.Add(1)
			_, _ = w.Write([]byte("secret-metadata"))
		}))
		defer metaSrv.Close()

		nodes := []map[string]any{
			makeAccelNodeJSON("tpu-node-1", "us-central1-a", "ct6e-standard-4t",
				map[string]string{
					"cloud.google.com/gke-tpu-accelerator": "tpu-v6e-slice",
					"cloud.google.com/gke-tpu-topology":    "2x2",
					"cloud.google.com/gke-tpu-slice":       "slice-sec",
				},
				map[string]string{"google.com/tpu": "4"},
				map[string]string{"google.com/tpu": "4"},
				nil,
			),
		}
		pods := []map[string]any{
			makeAccelPodJSON("ml", "pod-a-bad-port", "tpu-node-1", "Running", "gcr.io/tpu-job:latest", nil,
				map[string]string{"prometheus.io/port": "9400/../../secrets", "prometheus.io/path": "metrics"},
				map[string]string{"google.com/tpu": "1"}, nil),
			makeAccelPodJSON("ml", "pod-b-priv-port", "tpu-node-1", "Running", "gcr.io/tpu-job:latest", nil,
				map[string]string{"prometheus.io/port": "22"},
				map[string]string{"google.com/tpu": "1"}, nil),
			makeAccelPodJSON("ml", "pod-c-bad-path", "tpu-node-1", "Running", "gcr.io/tpu-job:latest", nil,
				map[string]string{"prometheus.io/port": "8431", "prometheus.io/path": "/metrics?token=secret123456"},
				map[string]string{"google.com/tpu": "1"}, nil),
			makeAccelPodJSON("ml", "pod-d-redirect", "tpu-node-1", "Running", "gcr.io/tpu-job:latest", nil,
				map[string]string{"prometheus.io/port": "8431"},
				map[string]string{"google.com/tpu": "1"}, nil),
			makeAccelPodJSON("ml", "pod-e-oversize", "tpu-node-1", "Running", "gcr.io/tpu-job:latest", nil,
				map[string]string{"prometheus.io/port": "8431"},
				map[string]string{"google.com/tpu": "1"}, nil),
			makeAccelPodJSON("ml", "pod-f-healthy", "tpu-node-1", "Running", "gcr.io/tpu-job:latest", nil,
				map[string]string{"prometheus.io/port": "8431"},
				map[string]string{"google.com/tpu": "1"}, nil),
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
				_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
			case r.URL.Path == "/api/v1/nodes":
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "NodeList", "items": nodes})
			case r.URL.Path == "/api/v1/namespaces/ml/pods":
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": pods})
			case strings.Contains(r.URL.Path, "/proxy/"):
				switch {
				case strings.Contains(r.URL.Path, "pod-a-") || strings.Contains(r.URL.Path, "pod-b-") || strings.Contains(r.URL.Path, "pod-c-"):
					badProxyHits.Add(1)
					http.NotFound(w, r)
				case strings.Contains(r.URL.Path, "pod-d-redirect"):
					http.Redirect(w, r, metaSrv.URL+"/computeMetadata/v1/", http.StatusFound)
				case strings.Contains(r.URL.Path, "pod-e-oversize"):
					w.Header().Set("Content-Type", "text/plain")
					chunk := strings.Repeat("tpu_duty_cycle{chip=\"0\"} 50\n", 1024)
					for i := 0; i < 120; i++ {
						_, _ = w.Write([]byte(chunk))
					}
				case strings.Contains(r.URL.Path, "pod-f-healthy"):
					w.Header().Set("Content-Type", "text/plain")
					_, _ = w.Write([]byte("tpu_duty_cycle{chip=\"0\"} 88\ntpu_tensorcore_utilization{chip=\"0\"} 74\ntpu_hbm_memory_used_bytes{chip=\"0\"} 28000000000\ntpu_hbm_memory_total_bytes{chip=\"0\"} 34359738368\n"))
				default:
					http.NotFound(w, r)
				}
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		reader, err := newDirectReaderFromRESTConfig(&rest.Config{Host: srv.URL}, "sec-gke")
		if err != nil {
			t.Fatalf("newDirectReaderFromRESTConfig: %v", err)
		}
		defer reader.Close()

		sig, err := reader.AcceleratorSignals(ctx, engine.AcceleratorSignalsQuery{
			Namespace:    "ml",
			IncludeTierB: true,
		})
		if err != nil {
			t.Fatalf("AcceleratorSignals: %v", err)
		}
		if badProxyHits.Load() != 0 {
			t.Errorf("malicious annotated pods triggered %d proxy HTTP calls, want 0", badProxyHits.Load())
		}
		if redirectFollowed.Load() != 0 {
			t.Errorf("redirect target followed %d times, want 0", redirectFollowed.Load())
		}
		if !sig.Summary.UtilizationAvailable || len(sig.Devices) != 1 {
			t.Fatalf("healthy pod-f metrics lost: UtilAvail=%v devices=%+v degraded=%v", sig.Summary.UtilizationAvailable, sig.Devices, sig.DegradedSources)
		}
		if sig.Devices[0].Pod != "pod-f-healthy" || sig.Devices[0].DutyCyclePct != 88 {
			t.Errorf("pod-f telemetry = %+v, want pod-f-healthy duty=88", sig.Devices[0])
		}
		for _, note := range sig.DegradedSources {
			if strings.Contains(note, "secret123456") {
				t.Errorf("DegradedSources leaked query secret: %q", note)
			}
		}
		if len(sig.DegradedSources) == 0 {
			t.Errorf("expected scrubbed diagnostics in DegradedSources for rejected/failed targets")
		}
	})
}

func TestAcceleratorCanIPerNamespaceAndNamedPortResolution(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	type sarKey struct {
		ns       string
		resource string
		sub      string
		verb     string
	}
	var mu sync.Mutex
	var seenSAR []sarKey
	var scrapedPaths []string

	nodes := []map[string]any{
		makeAccelNodeJSON("gpu-node-1", "us-central1-a", "a3-highgpu-8g",
			map[string]string{"nvidia.com/gpu.product": "NVIDIA-H100-80GB-HBM3"},
			map[string]string{"nvidia.com/gpu": "8"},
			map[string]string{"nvidia.com/gpu": "8"},
			nil,
		),
		makeAccelNodeJSON("tpu-node-1", "us-central1-a", "ct6e-standard-4t",
			map[string]string{
				"cloud.google.com/gke-tpu-accelerator": "tpu-v6e-slice",
				"cloud.google.com/gke-tpu-topology":    "2x2",
				"cloud.google.com/gke-tpu-slice":       "slice-1",
			},
			map[string]string{"google.com/tpu": "4"},
			map[string]string{"google.com/tpu": "4"},
			nil,
		),
	}
	dcgmPod := makeAccelPodJSON("gpu-operator", "dcgm-exporter-1", "gpu-node-1", "Running", "nvcr.io/nvidia/k8s/dcgm-exporter:latest",
		map[string]string{"app": "nvidia-dcgm-exporter"}, nil, nil,
		[]map[string]any{{"name": "metrics", "containerPort": 9401}})
	tpuPod := makeAccelPodJSON("ml-team", "jax-worker-0", "tpu-node-1", "Running", "gcr.io/jax/train:latest",
		nil, map[string]string{"prometheus.io/port": "tpu-metrics"},
		map[string]string{"google.com/tpu": "4"},
		[]map[string]any{{"name": "tpu-metrics", "containerPort": 8432}})
	tpuPrivPortPod := makeAccelPodJSON("ml-team", "jax-priv-0", "tpu-node-1", "Running", "gcr.io/jax/train:latest",
		nil, nil,
		map[string]string{"google.com/tpu": "1"},
		[]map[string]any{{"name": "tpu-metrics", "containerPort": 80}})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
			var body struct {
				Spec struct {
					ResourceAttributes struct {
						Namespace   string `json:"namespace"`
						Resource    string `json:"resource"`
						Subresource string `json:"subresource"`
						Verb        string `json:"verb"`
					} `json:"resourceAttributes"`
				} `json:"spec"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			ra := body.Spec.ResourceAttributes
			mu.Lock()
			seenSAR = append(seenSAR, sarKey{ns: ra.Namespace, resource: ra.Resource, sub: ra.Subresource, verb: ra.Verb})
			mu.Unlock()
			// Deny kube-system pods list to prove per-candidate-NS skipping works without aborting gpu-operator!
			allowed := true
			if ra.Namespace == "kube-system" && ra.Resource == "pods" && ra.Verb == "list" {
				allowed = false
			}
			_, _ = fmt.Fprintf(w, `{"status":{"allowed":%t}}`, allowed)
		case r.URL.Path == "/api/v1/nodes":
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "NodeList", "items": nodes})
		case r.URL.Path == "/api/v1/namespaces/ml-team/pods":
			if r.URL.Query().Get("labelSelector") != "" {
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": []any{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": []map[string]any{tpuPod, tpuPrivPortPod}})
		case r.URL.Path == "/api/v1/namespaces/gpu-operator/pods":
			if strings.Contains(r.URL.Query().Get("labelSelector"), "nvidia-dcgm-exporter") {
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": []map[string]any{dcgmPod}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": []any{}})
		case r.URL.Path == "/api/v1/namespaces/monitoring/pods" || r.URL.Path == "/api/v1/namespaces/gke-managed-system/pods":
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": []any{}})
		case strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/gpu-operator/pods/dcgm-exporter-1:9401/proxy/metrics"):
			mu.Lock()
			scrapedPaths = append(scrapedPaths, r.URL.Path)
			mu.Unlock()
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("DCGM_FI_DEV_GPU_UTIL{gpu=\"0\",UUID=\"GPU-0\",exported_namespace=\"ml-team\",exported_pod=\"train-0\"} 91\nDCGM_FI_DEV_FB_USED{gpu=\"0\",UUID=\"GPU-0\",exported_namespace=\"ml-team\",exported_pod=\"train-0\"} 60000\nDCGM_FI_DEV_FB_FREE{gpu=\"0\",UUID=\"GPU-0\",exported_namespace=\"ml-team\",exported_pod=\"train-0\"} 20000\n"))
		case strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/ml-team/pods/jax-worker-0:8432/proxy/metrics"):
			mu.Lock()
			scrapedPaths = append(scrapedPaths, r.URL.Path)
			mu.Unlock()
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("tpu_duty_cycle{chip=\"0\"} 86\ntpu_hbm_memory_used_bytes{chip=\"0\"} 20000000000\ntpu_hbm_memory_total_bytes{chip=\"0\"} 32000000000\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	reader, err := newDirectReaderFromRESTConfig(&rest.Config{Host: srv.URL}, "co4-gke")
	if err != nil {
		t.Fatalf("newDirectReaderFromRESTConfig: %v", err)
	}
	defer reader.Close()

	sig, err := reader.AcceleratorSignals(ctx, engine.AcceleratorSignalsQuery{
		Namespace:    "ml-team",
		IncludeTierB: true,
	})
	if err != nil {
		t.Fatalf("AcceleratorSignals: %v", err)
	}
	if !sig.Summary.UtilizationAvailable {
		t.Fatalf("expected UtilizationAvailable=true, got false (degraded=%v)", sig.DegradedSources)
	}

	mu.Lock()
	defer mu.Unlock()

	// Verify CO-4 invariants: ZERO cluster-wide ns="" SSAR checks, and per-pod namespace checks for BOTH gpu-operator and ml-team.
	var sawGPUOpList, sawKubeSysList, sawGPUOpProxy, sawMLTeamProxy bool
	for _, s := range seenSAR {
		if s.ns == "" {
			t.Errorf("CO-4 violated: issued cluster-wide ns=\"\" SSAR %+v", s)
		}
		if s.ns == "gpu-operator" && s.resource == "pods" && s.sub == "" && s.verb == "list" {
			sawGPUOpList = true
		}
		if s.ns == "kube-system" && s.resource == "pods" && s.sub == "" && s.verb == "list" {
			sawKubeSysList = true
		}
		if s.ns == "gpu-operator" && s.resource == "pods" && s.sub == "proxy" && s.verb == "get" {
			sawGPUOpProxy = true
		}
		if s.ns == "ml-team" && s.resource == "pods" && s.sub == "proxy" && s.verb == "get" {
			sawMLTeamProxy = true
		}
	}
	if !sawGPUOpList || !sawKubeSysList || !sawGPUOpProxy || !sawMLTeamProxy {
		t.Errorf("CO-4 SAR checks missing: gpuOpList=%v kubeSysList=%v gpuOpProxy=%v mlTeamProxy=%v (all=%+v)",
			sawGPUOpList, sawKubeSysList, sawGPUOpProxy, sawMLTeamProxy, seenSAR)
	}

	// Verify named container ports "metrics" -> 9401 and "tpu-metrics" -> 8432 were resolved to numeric ports, and privileged port 80 was rejected.
	var sawDCGM9401, sawTPU8432 bool
	for _, p := range scrapedPaths {
		if strings.Contains(p, "dcgm-exporter-1:9401") {
			sawDCGM9401 = true
		}
		if strings.Contains(p, "jax-worker-0:8432") {
			sawTPU8432 = true
		}
		if strings.Contains(p, "jax-priv-0") {
			t.Errorf("privileged named port pod jax-priv-0 should never be scraped: %s", p)
		}
	}
	if !sawDCGM9401 || !sawTPU8432 {
		t.Errorf("expected named ports resolved to 9401 and 8432, got paths=%v", scrapedPaths)
	}
}

func TestDirectReaderCapabilitiesAccelMergeRace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	var nodeListCalls atomic.Int32
	var podListCalls atomic.Int32

	nodes := []map[string]any{
		makeAccelNodeJSON("gpu-h100-1", "us-central1-a", "a3-highgpu-8g",
			map[string]string{"nvidia.com/gpu.product": "NVIDIA-H100-80GB-HBM3"},
			map[string]string{"nvidia.com/gpu": "8"},
			map[string]string{"nvidia.com/gpu": "8"},
			nil,
		),
		makeAccelNodeJSON("tpu-v6e-1", "us-central1-a", "ct6e-standard-4t",
			map[string]string{"cloud.google.com/gke-tpu-accelerator": "tpu-v6e-slice", "cloud.google.com/gke-tpu-topology": "2x2"},
			map[string]string{"google.com/tpu": "4"},
			map[string]string{"google.com/tpu": "4"},
			nil,
		),
		makeAccelNodeJSON("amd-mi300-1", "us-west1-a", "mi300x-8",
			map[string]string{"amd.com/gpu.product-name": "Instinct-MI300X"},
			map[string]string{"amd.com/gpu": "8"},
			map[string]string{"amd.com/gpu": "8"},
			nil,
		),
	}
	dcgmPod := makeAccelPodJSON("gpu-operator", "dcgm-1", "gpu-h100-1", "Running", "dcgm:latest",
		map[string]string{"app": "nvidia-dcgm-exporter"}, nil, nil, nil)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/version":
			_ = json.NewEncoder(w).Encode(version.Info{Major: "1", Minor: "32", GitVersion: "v1.32.0"})
		case r.URL.Path == "/api":
			_ = json.NewEncoder(w).Encode(metav1.APIVersions{Versions: []string{"v1"}})
		case r.URL.Path == "/api/v1":
			_ = json.NewEncoder(w).Encode(metav1.APIResourceList{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "pods", Namespaced: true}, {Name: "nodes", Namespaced: false}}})
		case r.URL.Path == "/apis":
			_ = json.NewEncoder(w).Encode(metav1.APIGroupList{})
		case r.URL.Path == "/api/v1/nodes":
			nodeListCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "NodeList", "items": nodes})
		case r.URL.Path == "/api/v1/pods":
			podListCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": []any{}})
		case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
			_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
		case r.URL.Path == "/api/v1/namespaces/gpu-operator/pods":
			if strings.Contains(r.URL.Query().Get("labelSelector"), "nvidia-dcgm-exporter") {
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": []map[string]any{dcgmPod}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": []any{}})
		case strings.Contains(r.URL.Path, "/pods/dcgm-1:9400/proxy/metrics"):
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("DCGM_FI_DEV_GPU_UTIL{gpu=\"0\",UUID=\"GPU-0\"} 55\n"))
		default:
			if strings.HasSuffix(r.URL.Path, "/pods") {
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": []any{}})
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	reader, err := newDirectReaderFromRESTConfig(&rest.Config{Host: srv.URL}, "co5-race")
	if err != nil {
		t.Fatalf("newDirectReaderFromRESTConfig: %v", err)
	}
	defer reader.Close()

	// CO-5: Cold-start Capabilities() MUST make zero Node/Pod list calls.
	coldCaps, err := reader.Capabilities(ctx)
	if err != nil {
		t.Fatalf("cold Capabilities: %v", err)
	}
	if nodeListCalls.Load() != 0 || podListCalls.Load() != 0 {
		t.Fatalf("Capabilities() listed nodes=%d pods=%d, want 0/0", nodeListCalls.Load(), podListCalls.Load())
	}
	if coldCaps.NVIDIAGPU || coldCaps.GoogleTPU || coldCaps.AMDGPU || coldCaps.DCGMExporter {
		t.Fatalf("cold Capabilities unexpectedly set hardware flags: %+v", coldCaps)
	}

	// Mutating returned coldCaps must not corrupt cached discovery state.
	coldCaps.NVIDIAGPU = true
	coldCaps2, _ := reader.Capabilities(ctx)
	if coldCaps2.NVIDIAGPU {
		t.Fatalf("mutating returned Capabilities leaked into discovery cache")
	}

	// Run concurrent Capabilities() and AcceleratorSignals() under -race.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = reader.AcceleratorSignals(ctx, engine.AcceleratorSignalsQuery{IncludeTierB: true})
		}()
		go func() {
			defer wg.Done()
			c, cErr := reader.Capabilities(ctx)
			if cErr == nil && c != nil {
				c.GoogleTPU = !c.GoogleTPU // mutate copy to test race isolation
			}
		}()
	}
	wg.Wait()

	merged, err := reader.Capabilities(ctx)
	if err != nil {
		t.Fatalf("merged Capabilities: %v", err)
	}
	if !merged.NVIDIAGPU || !merged.GoogleTPU || !merged.AMDGPU || !merged.DCGMExporter {
		t.Errorf("merged Capabilities = %+v, want NVIDIAGPU+GoogleTPU+AMDGPU+DCGMExporter all true", merged)
	}
}

func TestDirectReaderAcceleratorSignalsTierATierBTierCAndSingleflight(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("CPU-only cluster returns Detected=false with zero Tier-B calls", func(t *testing.T) {
		t.Parallel()
		var proxyOrSARHits atomic.Int32
		cpuNode := makeAccelNodeJSON("cpu-node-1", "us-central1-a", "n2-standard-8", nil, nil, nil, nil)
		cpuPod := makeAccelPodJSON("prod", "web-0", "cpu-node-1", "Running", "nginx:latest", nil, nil, nil, nil)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/nodes":
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "NodeList", "items": []map[string]any{cpuNode}})
			case "/api/v1/namespaces/prod/pods":
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": []map[string]any{cpuPod}})
			default:
				proxyOrSARHits.Add(1)
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		reader, err := newDirectReaderFromRESTConfig(&rest.Config{Host: srv.URL}, "cpu-only")
		if err != nil {
			t.Fatalf("newDirectReaderFromRESTConfig: %v", err)
		}
		defer reader.Close()

		sig, err := reader.AcceleratorSignals(ctx, engine.AcceleratorSignalsQuery{Namespace: "prod", IncludeTierB: true})
		if err != nil {
			t.Fatalf("AcceleratorSignals(cpu-only): %v", err)
		}
		if sig.Detected || sig.Summary.UtilizationAvailable || proxyOrSARHits.Load() != 0 {
			t.Errorf("CPU-only sig=%+v proxyOrSARHits=%d, want Detected=false UtilAvail=false hits=0", sig, proxyOrSARHits.Load())
		}
	})

	t.Run("Tier-A 403 nodes list falls back cleanly to pod-level demand accounting", func(t *testing.T) {
		t.Parallel()
		pods := []map[string]any{
			makeAccelPodJSON("ml-train", "gpu-run-0", "gpu-1", "Running", "pytorch:latest", nil, nil, map[string]string{"nvidia.com/gpu": "1"}, nil),
			makeAccelPodJSON("ml-train", "gpu-run-1", "gpu-1", "Running", "pytorch:latest", nil, nil, map[string]string{"nvidia.com/gpu": "1"}, nil),
			makeAccelPodJSON("ml-train", "gpu-pend-0", "", "Pending", "pytorch:latest", nil, nil, map[string]string{"nvidia.com/gpu": "2"}, nil),
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/nodes":
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`))
			case "/api/v1/namespaces/ml-train/pods":
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": pods})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		reader, err := newDirectReaderFromRESTConfig(&rest.Config{Host: srv.URL}, "ns-scoped")
		if err != nil {
			t.Fatalf("newDirectReaderFromRESTConfig: %v", err)
		}
		defer reader.Close()

		sig, err := reader.AcceleratorSignals(ctx, engine.AcceleratorSignalsQuery{Namespace: "ml-train", IncludeTierB: false})
		if err != nil {
			t.Fatalf("AcceleratorSignals(403 nodes): %v", err)
		}
		if !sig.Detected {
			t.Fatalf("expected Detected=true from pod requests on 403 nodes fallback")
		}
		if sig.Summary.TotalRequested != 2 || sig.Summary.PendingRequested != 2 {
			t.Errorf("summary req=%d pending=%d, want 2/2", sig.Summary.TotalRequested, sig.Summary.PendingRequested)
		}
		if sig.Summary.UtilizationAvailable {
			t.Errorf("UtilizationAvailable=true on Tier-A only, want false")
		}
		if len(sig.DegradedSources) == 0 || !strings.Contains(strings.ToLower(sig.DegradedSources[0]), "nodes") {
			t.Errorf("expected nodes RBAC degraded note, got %v", sig.DegradedSources)
		}
	})

	t.Run("Tier-C Autopilot CanI denied issues zero proxy HTTP requests and emits GMP hint without fabricating 0%", func(t *testing.T) {
		t.Parallel()
		var proxyHits atomic.Int32
		nodes := []map[string]any{
			makeAccelNodeJSON("tpu-ap-1", "us-central1-a", "ct6e-standard-4t",
				map[string]string{
					"cloud.google.com/gke-tpu-accelerator":         "tpu-v6e-slice",
					"cloud.google.com/gke-tpu-topology":            "2x2",
					"cloud.google.com/gke-tpu-slice":               "slice-ap",
					"cloud.google.com/gke-tpu-partition-2x2-id":    "p0",
					"cloud.google.com/gke-tpu-partition-2x2-state": "HEALTHY",
					"cloud.google.com/gke-provisioning-request":    "dws-1",
				},
				map[string]string{"google.com/tpu": "4"},
				map[string]string{"google.com/tpu": "4"},
				nil,
			),
		}
		pods := []map[string]any{
			makeAccelPodJSON("serve", "vllm-tpu-0", "tpu-ap-1", "Running", "vllm/vllm-tpu:latest", nil, nil, map[string]string{"google.com/tpu": "4"}, nil),
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.Contains(r.URL.Path, "/proxy"):
				proxyHits.Add(1)
				w.WriteHeader(http.StatusForbidden)
			case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
				var body struct {
					Spec struct {
						ResourceAttributes struct {
							Subresource string `json:"subresource"`
						} `json:"resourceAttributes"`
					} `json:"spec"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				allowed := body.Spec.ResourceAttributes.Subresource != "proxy"
				_, _ = fmt.Fprintf(w, `{"status":{"allowed":%t}}`, allowed)
			case r.URL.Path == "/api/v1/nodes":
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "NodeList", "items": nodes})
			case r.URL.Path == "/api/v1/namespaces/serve/pods":
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": pods})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		reader, err := newDirectReaderFromRESTConfig(&rest.Config{Host: srv.URL}, "autopilot")
		if err != nil {
			t.Fatalf("newDirectReaderFromRESTConfig: %v", err)
		}
		defer reader.Close()

		sig, err := reader.AcceleratorSignals(ctx, engine.AcceleratorSignalsQuery{Namespace: "serve", IncludeTierB: true})
		if err != nil {
			t.Fatalf("AcceleratorSignals(autopilot): %v", err)
		}
		if proxyHits.Load() != 0 {
			t.Errorf("Autopilot denied pods/proxy still hit proxy %d times, want 0", proxyHits.Load())
		}
		if !sig.Detected || len(sig.TPUSlices) != 1 || sig.TPUSlices[0].Status != "HEALTHY" {
			t.Fatalf("Tier-A TPU slice lost on Autopilot fallback: %+v", sig)
		}
		if sig.Summary.UtilizationAvailable || sig.Source != "gmp-mcp-recommended" {
			t.Errorf("got UtilAvail=%v Source=%q, want false + gmp-mcp-recommended", sig.Summary.UtilizationAvailable, sig.Source)
		}
		joined := strings.Join(sig.DegradedSources, " | ")
		for _, want := range []string{"MCPPresetPrometheus", "kubernetes.io/container/accelerator/*", "kubernetes.io/node/accelerator/duty_cycle", "DCGM_FI_DEV_*"} {
			if !strings.Contains(joined, want) {
				t.Errorf("Tier-C GMP hint missing %q: %q", want, joined)
			}
		}
	})

	t.Run("Full Tier-A + Tier-B DCGM, ROCm, libtpu, LLM serving parsers and single-flight coalescing (CO-2)", func(t *testing.T) {
		t.Parallel()
		var proxyCalls atomic.Int32

		nodes := []map[string]any{
			makeAccelNodeJSON("gpu-h100-1", "us-central1-a", "a3-highgpu-8g",
				map[string]string{"nvidia.com/gpu.product": "NVIDIA-H100-80GB-HBM3"},
				map[string]string{"nvidia.com/gpu": "8"},
				map[string]string{"nvidia.com/gpu": "8"},
				nil,
			),
			makeAccelNodeJSON("gpu-mig-1", "us-central1-a", "a2-highgpu-1g",
				map[string]string{"nvidia.com/gpu.product": "NVIDIA-A100-SXM4-80GB"},
				map[string]string{"nvidia.com/mig-3g.40gb": "2"},
				map[string]string{"nvidia.com/mig-3g.40gb": "2"},
				nil,
			),
			makeAccelNodeJSON("amd-mi300-1", "us-west1-a", "mi300x-8",
				map[string]string{"amd.com/gpu.product-name": "Instinct-MI300X"},
				map[string]string{"amd.com/gpu": "8"},
				map[string]string{"amd.com/gpu": "8"},
				nil,
			),
			makeAccelNodeJSON("tpu-v5p-0", "us-central1-a", "ct5p-hightpu-4t",
				map[string]string{
					"cloud.google.com/gke-tpu-accelerator": "tpu-v5p-slice",
					"cloud.google.com/gke-tpu-topology":    "2x2x4",
					"cloud.google.com/gke-tpu-slice":       "slice-alpha",
					"cloud.google.com/gke-tpu-worker-id":   "0",
				},
				map[string]string{"google.com/tpu": "4"},
				map[string]string{"google.com/tpu": "4"},
				nil,
			),
			makeAccelNodeJSON("tpu-v5p-1", "us-central1-a", "ct5p-hightpu-4t",
				map[string]string{
					"cloud.google.com/gke-tpu-accelerator": "tpu-v5p-slice",
					"cloud.google.com/gke-tpu-topology":    "2x2x4",
					"cloud.google.com/gke-tpu-slice":       "slice-alpha",
					"cloud.google.com/gke-tpu-worker-id":   "1",
				},
				map[string]string{"google.com/tpu": "4"},
				map[string]string{"google.com/tpu": "4"},
				[]map[string]any{
					{"type": "Ready", "status": "True"},
					{"type": "TPUUnhealthy", "status": "True"},
					{"type": "TerminationNotice", "status": "True"},
				},
			),
		}

		dcgmPod := makeAccelPodJSON("gpu-operator", "dcgm-exp-0", "gpu-h100-1", "Running", "dcgm-exporter:latest",
			map[string]string{"app": "nvidia-dcgm-exporter"}, nil, nil, nil)
		rocmPod := makeAccelPodJSON("amd-gpu-operator", "amd-exp-0", "amd-mi300-1", "Running", "amd-exporter:latest",
			map[string]string{"app.kubernetes.io/name": "amd-gpu-metrics-exporter"}, nil, nil, nil)
		tpuPod := makeAccelPodJSON("ml", "tpu-train-0", "tpu-v5p-0", "Running", "gcr.io/jax/train:latest",
			nil, nil, map[string]string{"google.com/tpu": "4"}, nil)
		vllmPod := makeAccelPodJSON("ml", "vllm-llama-0", "gpu-h100-1", "Running", "vllm/vllm-openai:latest",
			map[string]string{"app": "vllm"}, nil, map[string]string{"nvidia.com/gpu": "6"}, nil)
		migPod := makeAccelPodJSON("ml", "mig-infer-0", "gpu-mig-1", "Running", "sglang/srt:latest",
			map[string]string{"app": "sglang"}, nil, map[string]string{"nvidia.com/mig-3g.40gb": "2"}, nil)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
				_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
			case r.URL.Path == "/api/v1/nodes":
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "NodeList", "items": nodes})
			case r.URL.Path == "/api/v1/pods":
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": []map[string]any{dcgmPod, rocmPod, tpuPod, vllmPod, migPod}})
			case r.URL.Path == "/api/v1/namespaces/gpu-operator/pods":
				if strings.Contains(r.URL.Query().Get("labelSelector"), "nvidia-dcgm-exporter") {
					_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": []map[string]any{dcgmPod}})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": []any{}})
			case r.URL.Path == "/api/v1/namespaces/amd-gpu-operator/pods":
				if strings.Contains(r.URL.Query().Get("labelSelector"), "amd-gpu-metrics-exporter") {
					_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": []map[string]any{rocmPod}})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": []any{}})
			case strings.HasSuffix(r.URL.Path, "/pods"):
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": []any{}})
			case strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/gpu-operator/pods/dcgm-exp-0:9400/proxy/metrics"):
				proxyCalls.Add(1)
				time.Sleep(25 * time.Millisecond)
				w.Header().Set("Content-Type", "text/plain")
				_, _ = w.Write([]byte(
					"DCGM_FI_DEV_GPU_UTIL{gpu=\"0\",UUID=\"GPU-H100-0\",exported_namespace=\"ml\",exported_pod=\"vllm-llama-0\"} 92\n" +
						"DCGM_FI_PROF_PIPE_TENSOR_ACTIVE{gpu=\"0\",UUID=\"GPU-H100-0\"} 0.78\n" +
						"DCGM_FI_DEV_FB_USED{gpu=\"0\",UUID=\"GPU-H100-0\"} 70000\n" +
						"DCGM_FI_DEV_FB_FREE{gpu=\"0\",UUID=\"GPU-H100-0\"} 10000\n" +
						"DCGM_FI_DEV_XID_ERRORS{gpu=\"0\",UUID=\"GPU-H100-0\"} 79\n" +
						"DCGM_FI_DEV_ECC_DBE_VOL_TOTAL{gpu=\"0\",UUID=\"GPU-H100-0\"} 2\n" +
						"DCGM_FI_DEV_ROW_REMAP_FAILURE{gpu=\"0\",UUID=\"GPU-H100-0\"} 1\n" +
						"DCGM_FI_DEV_NVLINK_CRC_FLIT_ERROR_COUNT_TOTAL{gpu=\"0\",UUID=\"GPU-H100-0\"} 5\n" +
						"DCGM_FI_DEV_GPU_TEMP{gpu=\"0\",UUID=\"GPU-H100-0\"} 76\n" +
						"DCGM_FI_DEV_POWER_USAGE{gpu=\"0\",UUID=\"GPU-H100-0\"} 640\n" +
						"DCGM_FI_DEV_CLOCK_THROTTLE_REASONS{gpu=\"0\",UUID=\"GPU-H100-0\"} 0x41\n", // 0x41 = HW_THERMAL_SLOWDOWN | GpuIdle(benign)
				))
			case strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/amd-gpu-operator/pods/amd-exp-0:5000/proxy/metrics"):
				proxyCalls.Add(1)
				time.Sleep(25 * time.Millisecond)
				w.Header().Set("Content-Type", "text/plain")
				_, _ = w.Write([]byte(
					"gpu_gfx_activity{gpu_id=\"0\"} 84\n" +
						"gpu_used_vram{gpu_id=\"0\"} 120000000000\n" +
						"gpu_total_vram{gpu_id=\"0\"} 192000000000\n" +
						"gpu_ecc_uncorrect_total{gpu_id=\"0\"} 1\n" +
						"gpu_xgmi_link_errors{gpu_id=\"0\"} 3\n" +
						"gpu_junction_temperature{gpu_id=\"0\"} 82\n" +
						"gpu_package_power{gpu_id=\"0\"} 550\n",
				))
			case strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/ml/pods/tpu-train-0:8431/proxy/metrics"):
				proxyCalls.Add(1)
				time.Sleep(25 * time.Millisecond)
				w.Header().Set("Content-Type", "text/plain")
				_, _ = w.Write([]byte(
					"tpu_duty_cycle{chip=\"0\"} 88\n" +
						"tpu_tensorcore_utilization{chip=\"0\"} 74\n" +
						"tpu_hbm_memory_used_bytes{chip=\"0\"} 28000000000\n" +
						"tpu_hbm_memory_total_bytes{chip=\"0\"} 34359738368\n" +
						"tpu_memory_bandwidth_utilization{chip=\"0\"} 61\n",
				))
			case strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/ml/pods/vllm-llama-0:8000/proxy/metrics"):
				proxyCalls.Add(1)
				time.Sleep(25 * time.Millisecond)
				w.Header().Set("Content-Type", "text/plain")
				_, _ = w.Write([]byte(
					"vllm:gpu_cache_usage_perc 0.94\n" +
						"vllm:num_requests_running 16\n" +
						"vllm:num_requests_waiting 35\n" +
						"vllm:num_preemptions_total 12\n" +
						"vllm:time_to_first_token_seconds_bucket{le=\"0.1\"} 10\n" +
						"vllm:time_to_first_token_seconds_bucket{le=\"0.5\"} 95\n" +
						"vllm:time_to_first_token_seconds_bucket{le=\"1.0\"} 100\n" +
						"vllm:time_to_first_token_seconds_bucket{le=\"+Inf\"} 100\n" +
						"vllm:time_per_output_token_seconds_bucket{le=\"0.05\"} 95\n" +
						"vllm:time_per_output_token_seconds_bucket{le=\"+Inf\"} 100\n",
				))
			case strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/ml/pods/mig-infer-0:30000/proxy/metrics"):
				proxyCalls.Add(1)
				w.Header().Set("Content-Type", "text/plain")
				_, _ = w.Write([]byte(
					"sglang:token_usage 0.62\n" +
						"sglang:num_running_reqs 8\n" +
						"sglang:num_queue_reqs 4\n" +
						"sglang:time_to_first_token_seconds_bucket{le=\"0.2\"} 95\n" +
						"sglang:time_to_first_token_seconds_bucket{le=\"+Inf\"} 100\n",
				))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		reader, err := newDirectReaderFromRESTConfig(&rest.Config{Host: srv.URL}, "full-stack")
		if err != nil {
			t.Fatalf("newDirectReaderFromRESTConfig: %v", err)
		}
		defer reader.Close()

		// CO-2: 6 concurrent callers + 1 immediate follow-up call within 2s MUST coalesce to 1 Tier-B scrape (5 targets = 5 proxy calls total).
		q := engine.AcceleratorSignalsQuery{IncludeTierB: true}
		results := make([]*engine.AcceleratorSignals, 6)
		var wg sync.WaitGroup
		for i := 0; i < 6; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				res, gErr := reader.AcceleratorSignals(ctx, q)
				if gErr == nil {
					results[idx] = res
				}
			}(i)
		}
		wg.Wait()

		sig, err := reader.AcceleratorSignals(ctx, q)
		if err != nil {
			t.Fatalf("cached AcceleratorSignals: %v", err)
		}
		if proxyCalls.Load() != 5 {
			t.Fatalf("CO-2 single-flight/2s cache violated: proxyCalls=%d, want 5 (1 scrape of 5 targets)", proxyCalls.Load())
		}
		if results[0] == nil {
			t.Fatalf("concurrent caller received nil result")
		}
		results[0].Source = "mutated"
		if sig.Source == "mutated" {
			t.Fatalf("returned AcceleratorSignals was not defensively cloned")
		}

		// Verify Tier-A fleet summary.
		if !sig.Detected || sig.Source != "mixed-proxy" || !sig.Summary.UtilizationAvailable {
			t.Fatalf("sig header = Detected:%v Source:%q UtilAvail:%v", sig.Detected, sig.Source, sig.Summary.UtilizationAvailable)
		}
		if sig.Summary.ByKind[engine.AccelNVIDIAGPU].Capacity != 8 || sig.Summary.ByKind[engine.AccelNVIDIAGPU].Requested != 6 {
			t.Errorf("NVIDIA GPU totals = %+v, want cap=8 req=6", sig.Summary.ByKind[engine.AccelNVIDIAGPU])
		}
		if sig.Summary.ByKind[engine.AccelNVIDIAMIG].Capacity != 2 || sig.Summary.ByKind[engine.AccelNVIDIAMIG].Requested != 2 {
			t.Errorf("NVIDIA MIG totals = %+v, want cap=2 req=2", sig.Summary.ByKind[engine.AccelNVIDIAMIG])
		}
		if sig.Summary.ByKind[engine.AccelAMDGPU].Capacity != 8 {
			t.Errorf("AMD GPU totals = %+v, want cap=8", sig.Summary.ByKind[engine.AccelAMDGPU])
		}
		if sig.Summary.ByKind[engine.AccelGoogleTPU].Capacity != 8 || sig.Summary.ByKind[engine.AccelGoogleTPU].Requested != 4 {
			t.Errorf("Google TPU totals = %+v, want cap=8 req=4", sig.Summary.ByKind[engine.AccelGoogleTPU])
		}

		// Verify TPU slice summary (2x2x4 = 16 chips / 4 chips per host = 4 expected hosts; 1 ready, 1 TPUUnhealthy+Preempting).
		if len(sig.TPUSlices) != 1 {
			t.Fatalf("TPUSlices len = %d, want 1", len(sig.TPUSlices))
		}
		sl := sig.TPUSlices[0]
		if sl.ExpectedHosts != 4 || sl.ReadyHosts != 1 || sl.PreemptingHosts != 1 || sl.Status != "PREEMPTING" || !sl.DutyCycleAvailable || sl.AvgDutyCyclePct != 88 {
			t.Errorf("TPUSlice = %+v, want ExpectedHosts=4 Ready=1 Preempt=1 Status=PREEMPTING Duty=88", sl)
		}

		// Verify Tier-B parsed devices: DCGM, ROCm, libtpu.
		var sawDCGM, sawROCm, sawTPU bool
		for _, dev := range sig.Devices {
			switch dev.Source {
			case "dcgm-proxy":
				sawDCGM = true
				if dev.ComputeUtilPct != 92 || math.Abs(dev.TensorActivePct-78) > 0.01 || dev.XIDError != 79 || dev.ECCDBECount != 2 || !dev.RowRemapFailure || dev.NVLinkCRCErrors != 5 {
					t.Errorf("DCGM device = %+v", dev)
				}
				if len(dev.ThrottleReasons) != 1 || dev.ThrottleReasons[0] != "HW_THERMAL_SLOWDOWN" {
					t.Errorf("DCGM ThrottleReasons = %v, want [HW_THERMAL_SLOWDOWN] (excluding benign idle bit)", dev.ThrottleReasons)
				}
				if dev.MemUsedBytes != 70000*1024*1024 || dev.MemTotalBytes != 80000*1024*1024 {
					t.Errorf("DCGM memory bytes = %d/%d, want 70000MiB/80000MiB", dev.MemUsedBytes, dev.MemTotalBytes)
				}
			case "rocm-proxy":
				sawROCm = true
				if dev.ComputeUtilPct != 84 || dev.MemUsedBytes != 120000000000 || dev.MemTotalBytes != 192000000000 || dev.ECCDBECount != 1 || dev.NVLinkCRCErrors != 3 {
					t.Errorf("ROCm device = %+v", dev)
				}
			case "libtpu-proxy":
				sawTPU = true
				if dev.DutyCyclePct != 88 || dev.TensorActivePct != 74 || dev.MemUsedBytes != 28000000000 || dev.MemTotalBytes != 34359738368 || dev.MemBandwidthUtilPct != 61 {
					t.Errorf("libtpu device = %+v", dev)
				}
			}
		}
		if !sawDCGM || !sawROCm || !sawTPU {
			t.Fatalf("missing scraped device sources: dcgm=%v rocm=%v libtpu=%v (all=%+v)", sawDCGM, sawROCm, sawTPU, sig.Devices)
		}
		if sig.Summary.ActiveXIDErrors != 1 || sig.Summary.ECCDoubleBitErrors != 3 || sig.Summary.ThermalThrottleCount != 1 {
			t.Errorf("Summary faults = XID:%d ECC:%d Throt:%d, want 1/3/1", sig.Summary.ActiveXIDErrors, sig.Summary.ECCDoubleBitErrors, sig.Summary.ThermalThrottleCount)
		}

		// Verify LLM serving metrics (vLLM + SGLang).
		var sawVLLM, sawSGLang bool
		for _, inf := range sig.Inference {
			switch inf.Runtime {
			case "vllm":
				sawVLLM = true
				if !inf.Available || math.Abs(inf.KVCacheUsagePct-94) > 0.01 || inf.RequestsRunning != 16 || inf.RequestsWaiting != 35 || inf.PreemptionsTotal != 12 || inf.TTFTP95Ms <= 0 || inf.TPOTP95Ms <= 0 {
					t.Errorf("vLLM metrics = %+v", inf)
				}
			case "sglang":
				sawSGLang = true
				if !inf.Available || math.Abs(inf.KVCacheUsagePct-62) > 0.01 || inf.RequestsRunning != 8 || inf.RequestsWaiting != 4 {
					t.Errorf("SGLang metrics = %+v", inf)
				}
			}
		}
		if !sawVLLM || !sawSGLang {
			t.Errorf("missing LLM serving metrics: vllm=%v sglang=%v (all=%+v)", sawVLLM, sawSGLang, sig.Inference)
		}
	})

	t.Run("Bounded <=4 concurrency and <=8 targets cap with JetStream and Triton parsing", func(t *testing.T) {
		t.Parallel()
		var inflight atomic.Int32
		var maxInflight atomic.Int32
		var totalScraped atomic.Int32

		nodes := []map[string]any{
			makeAccelNodeJSON("gpu-cap-1", "us-central1-a", "a3-highgpu-8g",
				map[string]string{"nvidia.com/gpu.product": "NVIDIA-H100-80GB-HBM3"},
				map[string]string{"nvidia.com/gpu": "8"},
				map[string]string{"nvidia.com/gpu": "8"},
				nil,
			),
		}
		var pods []map[string]any
		for i := 0; i < 12; i++ {
			img := "tritonserver:latest"
			if i%2 == 0 {
				img = "jetstream-maxtext:latest"
			}
			pods = append(pods, makeAccelPodJSON("serve", fmt.Sprintf("infer-%02d", i), "gpu-cap-1", "Running", img,
				nil, nil, map[string]string{"nvidia.com/gpu": "1"}, nil))
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
				_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
			case r.URL.Path == "/api/v1/nodes":
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "NodeList", "items": nodes})
			case r.URL.Path == "/api/v1/namespaces/serve/pods":
				if r.URL.Query().Get("labelSelector") != "" {
					_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": []any{}})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": pods})
			case strings.Contains(r.URL.Path, "/proxy/metrics"):
				totalScraped.Add(1)
				cur := inflight.Add(1)
				for {
					prev := maxInflight.Load()
					if cur <= prev || maxInflight.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(20 * time.Millisecond)
				inflight.Add(-1)
				w.Header().Set("Content-Type", "text/plain")
				if strings.Contains(r.URL.Path, ":8002/") {
					_, _ = w.Write([]byte("nv_trt_llm_kv_cache_utilization 0.81\nnv_inference_pending_request_count 7\n"))
				} else {
					_, _ = w.Write([]byte("jetstream_slots_used_percentage 0.77\njetstream_prefill_backlog_size 5\njetstream_time_to_first_token_seconds_bucket{le=\"0.25\"} 95\njetstream_time_to_first_token_seconds_bucket{le=\"+Inf\"} 100\n"))
				}
			default:
				if strings.HasSuffix(r.URL.Path, "/pods") {
					_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "PodList", "items": []any{}})
					return
				}
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		reader, err := newDirectReaderFromRESTConfig(&rest.Config{Host: srv.URL}, "bounded-llm")
		if err != nil {
			t.Fatalf("newDirectReaderFromRESTConfig: %v", err)
		}
		defer reader.Close()

		sig, err := reader.AcceleratorSignals(ctx, engine.AcceleratorSignalsQuery{Namespace: "serve", IncludeTierB: true})
		if err != nil {
			t.Fatalf("AcceleratorSignals(bounded): %v", err)
		}
		if totalScraped.Load() > 8 {
			t.Errorf("scraped %d targets, want <= 8", totalScraped.Load())
		}
		if maxInflight.Load() > 4 {
			t.Errorf("max concurrency = %d, want <= 4", maxInflight.Load())
		}
		var sawJetStream, sawTriton bool
		for _, inf := range sig.Inference {
			if inf.Runtime == "jetstream" && math.Abs(inf.KVCacheUsagePct-77) < 0.01 && inf.RequestsWaiting == 5 {
				sawJetStream = true
			}
			if inf.Runtime == "triton" && math.Abs(inf.KVCacheUsagePct-81) < 0.01 && inf.RequestsWaiting == 7 {
				sawTriton = true
			}
		}
		if !sawJetStream || !sawTriton {
			t.Errorf("expected both jetstream and triton parsed, got %+v", sig.Inference)
		}
	})
}
