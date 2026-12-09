package k8s_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/klog/v2"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
)

func captureProcessStderr(t *testing.T, fn func()) string {
	t.Helper()
	orig := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stderr = w

	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(&buf, r)
	}()

	defer func() {
		os.Stderr = orig
		_ = w.Close()
		<-done
		_ = r.Close()
	}()

	fn()

	os.Stderr = orig
	_ = w.Close()
	<-done
	_ = r.Close()
	return buf.String()
}

func TestClientGoWarningHeadersEmitZeroStderr(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Add("Warning", `299 - "Warning: This version is deprecated. Use v1beta2 instead."`)
		w.Header().Add("Warning", `299 - "Warning: autoscaling.k8s.io/v1beta1 API is deprecated"`)
		switch r.URL.Path {
		case "/version":
			_, _ = w.Write([]byte(`{"major":"1","minor":"32","gitVersion":"v1.32.2-gke.1"}`))
		case "/api":
			_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"]}`))
		case "/api/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"pods","namespaced":true,"kind":"Pod","verbs":["get","list","watch"]}]}`))
		case "/apis":
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`))
		case "/api/v1/pods", "/api/v1/namespaces/default/pods":
			if r.URL.Query().Get("watch") == "true" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,"message":"watch forbidden"}`))
				return
			}
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"PodList","metadata":{"resourceVersion":"42"},"items":[{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api-0","namespace":"default"}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		}
	}))
	defer srv.Close()

	kc := filepath.Join(t.TempDir(), "kubeconfig")
	kubeYAML := fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: test
clusters:
- name: test
  cluster:
    server: %s
contexts:
- name: test
  context:
    cluster: test
    user: test
users:
- name: test
  user:
    token: test-token
`, srv.URL)
	if err := os.WriteFile(kc, []byte(kubeYAML), 0o600); err != nil {
		t.Fatalf("write kubeconfig: %v", err)
	}

	stderrOut := captureProcessStderr(t, func() {
		reader, _, err := k8s.NewDirectReaderFromKubeconfig(kc, "test")
		if err != nil {
			t.Errorf("NewDirectReaderFromKubeconfig: %v", err)
			return
		}
		defer reader.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		docs, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: "default"})
		if err != nil {
			t.Errorf("DirectReader.List: %v", err)
			return
		}
		if len(docs) != 1 {
			t.Errorf("len(docs) = %d, want 1", len(docs))
		}
	})

	if stderrOut != "" {
		t.Fatalf("expected 0 bytes written to os.Stderr on Kubernetes Warning headers, got:\n%s", stderrOut)
	}
}

func TestSilenceClientGoLogsBlocksKlogAndUtilRuntimeStderr(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Add("Warning", `299 - "Warning: This version is deprecated. Use v1beta2 instead."`)
		if r.URL.Query().Get("watch") == "true" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,"message":"watch denied"}`))
			return
		}
		switch r.URL.Path {
		case "/version":
			_, _ = w.Write([]byte(`{"major":"1","minor":"32","gitVersion":"v1.32.2"}`))
		case "/api":
			_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"]}`))
		case "/api/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"pods","namespaced":true,"kind":"Pod","verbs":["get","list","watch"]}]}`))
		case "/apis":
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`))
		default:
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"PodList","metadata":{"resourceVersion":"1"},"items":[{"apiVersion":"v1","kind":"Pod","metadata":{"name":"web-0","namespace":"default"}}]}`))
		}
	}))
	defer srv.Close()

	kc := filepath.Join(t.TempDir(), "kubeconfig")
	kubeYAML := fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: test
clusters:
- name: test
  cluster:
    server: %s
contexts:
- name: test
  context:
    cluster: test
    user: test
users:
- name: test
  user:
    token: test-token
`, srv.URL)
	if err := os.WriteFile(kc, []byte(kubeYAML), 0o600); err != nil {
		t.Fatalf("write kubeconfig: %v", err)
	}

	stderrOut := captureProcessStderr(t, func() {
		restore := k8s.SilenceClientGoLogs()
		defer func() {
			restore()
			restore() // idempotent second call must not panic
		}()

		klog.Infof("client-go info must stay silent")
		klog.Warningf("client-go warning must stay silent")
		klog.Errorf("client-go error must stay silent")
		klog.InfoS("structured klog message must stay silent", "key", "value")
		utilruntime.HandleError(errors.New("reflector watch failed: 403 Forbidden"))
		klog.Flush()

		mgr, err := k8s.NewKubeContextManagerWithOptions(kc, "test", k8s.KubeContextOptions{
			UseInformers: true,
			InformerOptions: k8s.InformerOptions{
				SyncTimeout: 150 * time.Millisecond,
			},
		})
		if err != nil {
			t.Errorf("NewKubeContextManagerWithOptions: %v", err)
			return
		}
		defer mgr.Close()

		reader, rErr := mgr.CurrentReader()
		if rErr != nil {
			t.Errorf("CurrentReader: %v", rErr)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		docs, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: "default"})
		if err != nil {
			t.Errorf("InformerReader.List: %v", err)
			return
		}
		if len(docs) != 1 {
			t.Errorf("len(docs) = %d, want 1", len(docs))
		}
		time.Sleep(100 * time.Millisecond)
		klog.Flush()
	})

	if stderrOut != "" {
		t.Fatalf("expected 0 bytes on os.Stderr while SilenceClientGoLogs is active, got:\n%s", stderrOut)
	}
}
