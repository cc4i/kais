package k8s_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
)

const testKubeconfig = `apiVersion: v1
kind: Config
current-context: dev-gke
clusters:
- name: gke-dev
  cluster:
    server: https://127.0.0.1:6443
    insecure-skip-tls-verify: true
- name: gke-prod
  cluster:
    server: https://127.0.0.1:7443
    insecure-skip-tls-verify: true
contexts:
- name: dev-gke
  context:
    cluster: gke-dev
    user: dev-user
- name: prod-gke
  context:
    cluster: gke-prod
    user: prod-user
- name: broken
  context:
    cluster: missing-cluster
    user: prod-user
users:
- name: dev-user
  user:
    client-certificate-data: ZmFrZS1jZXJ0LWRhdGEtc2VjcmV0
    client-key-data: ZmFrZS1rZXktZGF0YS1zZWNyZXQ=
- name: prod-user
  user:
    token: super-secret-prod-bearer-token
`

func writeKubeconfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatalf("write kubeconfig: %v", err)
	}
	return p
}

type ctxT = context.Context

type trackingReader struct {
	name   string
	mu     sync.Mutex
	closed int
}

func (r *trackingReader) closes() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

func (r *trackingReader) Capabilities(_ ctxT) (*engine.ServerCapabilities, error) {
	return &engine.ServerCapabilities{}, nil
}
func (r *trackingReader) ResolveGVR(_ ctxT, _ string) (engine.GVR, error) { return engine.GVRPods, nil }
func (r *trackingReader) PreferredGVR(_ ctxT, c ...engine.GVR) (engine.GVR, bool, error) {
	return engine.GVR{}, false, nil
}
func (r *trackingReader) Get(_ ctxT, _ engine.GVR, _, _ string) (*engine.ResourceDoc, error) {
	return nil, io.EOF
}
func (r *trackingReader) List(_ ctxT, _ engine.GVR, _ engine.ListOptions) ([]engine.ResourceDoc, error) {
	return nil, nil
}
func (r *trackingReader) Describe(_ ctxT, _ engine.GVR, _, _ string) (string, error) { return "", nil }
func (r *trackingReader) PodLogs(_ ctxT, _, _, _ string, _ engine.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}
func (r *trackingReader) Metrics(_ ctxT, _ string) (*engine.MetricsSnapshot, error) {
	return &engine.MetricsSnapshot{}, nil
}
func (r *trackingReader) CanI(_ ctxT, _ string, _ engine.GVR, _, _ string) (bool, error) {
	return true, nil
}
func (r *trackingReader) DryRunPatch(_ ctxT, _ engine.GVR, _, _ string, _ []byte, _ engine.PatchType) (*engine.PatchPreview, error) {
	return nil, nil
}
func (r *trackingReader) ApplyPatch(_ ctxT, _ engine.GVR, _, _ string, _ []byte, _ engine.PatchType) (*engine.ResourceDoc, error) {
	return nil, nil
}
func (r *trackingReader) Close() {
	r.mu.Lock()
	r.closed++
	r.mu.Unlock()
}

func TestKubeContextManagerListsLocalAllowlistWithoutCredentials(t *testing.T) {
	t.Parallel()
	mgr, err := k8s.NewKubeContextManager(writeKubeconfig(t, testKubeconfig), "")
	if err != nil {
		t.Fatalf("NewKubeContextManager: %v", err)
	}
	defer mgr.Close()

	if got := mgr.CurrentContext(); got != "dev-gke" {
		t.Fatalf("CurrentContext = %q, want dev-gke", got)
	}
	infos, err := mgr.ListContexts()
	if err != nil {
		t.Fatalf("ListContexts: %v", err)
	}
	want := []engine.ContextInfo{
		{Name: "broken", Cluster: "missing-cluster"},
		{Name: "dev-gke", Cluster: "gke-dev", Active: true},
		{Name: "prod-gke", Cluster: "gke-prod"},
	}
	if !reflect.DeepEqual(infos, want) {
		t.Fatalf("ListContexts = %+v, want %+v", infos, want)
	}
	raw, _ := json.Marshal(infos)
	for _, secret := range []string{"super-secret-prod-bearer-token", "ZmFrZS1jZXJ0", "ZmFrZS1rZXk", "127.0.0.1", "https://"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("ContextInfo leaked %q: %s", secret, raw)
		}
	}
}

func TestKubeContextManagerBuildsRealDirectReaderForNamedContext(t *testing.T) {
	t.Parallel()
	mgr, err := k8s.NewKubeContextManager(writeKubeconfig(t, testKubeconfig), "prod-gke")
	if err != nil {
		t.Fatalf("NewKubeContextManager: %v", err)
	}
	defer mgr.Close()

	name, reader, err := mgr.Current()
	if err != nil || name != "prod-gke" || reader == nil {
		t.Fatalf("Current() = (%q, %v, %v), want prod-gke reader", name, reader, err)
	}
	dr, ok := reader.(*k8s.DirectReader)
	if !ok {
		t.Fatalf("expected *k8s.DirectReader, got %T", reader)
	}
	if k8s.DirectReaderHTTPClientForTest(dr) == nil {
		t.Fatalf("expected DirectReader to retain its HTTP client for idle-connection cleanup")
	}
	dr.Close()
	dr.Close()

	again, err := mgr.CurrentReader()
	if err != nil || again != reader {
		t.Fatalf("CurrentReader should return cached reader, got %v err=%v", again, err)
	}

	if _, err := mgr.SwitchContext("broken"); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("expected build failure for context referencing missing cluster, got %v", err)
	}
	if mgr.CurrentContext() != "prod-gke" {
		t.Fatalf("failed build must keep prior context, got %q", mgr.CurrentContext())
	}
}

func TestKubeContextManagerAtomicSwitchCloseAndRejections(t *testing.T) {
	t.Parallel()
	mgr, err := k8s.NewKubeContextManager(writeKubeconfig(t, testKubeconfig), "")
	if err != nil {
		t.Fatalf("NewKubeContextManager: %v", err)
	}
	built := map[string]*trackingReader{}
	var buildMu sync.Mutex
	failNext := false
	k8s.SetReaderBuilderForTest(mgr, func(name string) (engine.ClusterReader, error) {
		buildMu.Lock()
		defer buildMu.Unlock()
		if failNext {
			failNext = false
			return nil, errors.New("synthetic build failure")
		}
		r := &trackingReader{name: name}
		built[name] = r
		return r, nil
	})

	_, devReader, err := mgr.Current()
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	dev := devReader.(*trackingReader)

	for _, bad := range []string{"", "   ", "https://evil.example.com", "unknown-cluster"} {
		_, err := mgr.SwitchContext(bad)
		if err == nil || !strings.Contains(err.Error(), "broken, dev-gke, prod-gke") {
			t.Errorf("SwitchContext(%q) err = %v, want allowed-context listing", bad, err)
		}
	}
	if mgr.CurrentContext() != "dev-gke" || dev.closes() != 0 {
		t.Fatalf("rejections must not change state: ctx=%q devCloses=%d", mgr.CurrentContext(), dev.closes())
	}

	self, err := mgr.SwitchContext("dev-gke")
	if err != nil || self != devReader || dev.closes() != 0 {
		t.Fatalf("self-switch must be a no-op: reader=%v err=%v closes=%d", self, err, dev.closes())
	}

	buildMu.Lock()
	failNext = true
	buildMu.Unlock()
	if _, err := mgr.SwitchContext("prod-gke"); err == nil {
		t.Fatalf("expected synthetic build failure")
	}
	if mgr.CurrentContext() != "dev-gke" || dev.closes() != 0 {
		t.Fatalf("failed build must keep dev reader open: ctx=%q closes=%d", mgr.CurrentContext(), dev.closes())
	}

	prodReader, err := mgr.SwitchContext("prod-gke")
	if err != nil {
		t.Fatalf("SwitchContext(prod-gke): %v", err)
	}
	name, cur, _ := mgr.Current()
	if name != "prod-gke" || cur != prodReader || dev.closes() != 1 {
		t.Fatalf("after switch: name=%q same=%v devCloses=%d", name, cur == prodReader, dev.closes())
	}

	mgr.Close()
	mgr.Close()
	if prodReader.(*trackingReader).closes() != 1 {
		t.Fatalf("Close must close active reader exactly once, got %d", prodReader.(*trackingReader).closes())
	}
	if _, _, err := mgr.Current(); err == nil {
		t.Fatalf("Current after Close must error")
	}
	if _, err := mgr.SwitchContext("dev-gke"); err == nil {
		t.Fatalf("SwitchContext after Close must error")
	}
}

func TestKubeContextManagerConstructionEdgeCases(t *testing.T) {
	t.Parallel()

	empty := writeKubeconfig(t, "apiVersion: v1\nkind: Config\n")
	if _, err := k8s.NewKubeContextManager(empty, ""); !errors.Is(err, k8s.ErrNoLocalContexts) {
		t.Fatalf("empty kubeconfig err = %v, want ErrNoLocalContexts", err)
	}

	if _, err := k8s.NewKubeContextManager(filepath.Join(t.TempDir(), "missing"), ""); err == nil || errors.Is(err, k8s.ErrNoLocalContexts) {
		t.Fatalf("missing explicit kubeconfig err = %v, want load error", err)
	}

	if _, err := k8s.NewKubeContextManager(writeKubeconfig(t, testKubeconfig), "ghost"); err == nil || !strings.Contains(err.Error(), "dev-gke, prod-gke") {
		t.Fatalf("invalid initial context err = %v, want allowed listing", err)
	}

	unset := strings.Replace(testKubeconfig, "current-context: dev-gke\n", "", 1)
	mgr, err := k8s.NewKubeContextManager(writeKubeconfig(t, unset), "")
	if err != nil {
		t.Fatalf("unset current-context: %v", err)
	}
	defer mgr.Close()
	if mgr.CurrentContext() != "" {
		t.Fatalf("CurrentContext = %q, want empty", mgr.CurrentContext())
	}
	infos, err := mgr.ListContexts()
	if err != nil || len(infos) != 3 {
		t.Fatalf("ListContexts with unset current-context: %v %v", infos, err)
	}
	for _, i := range infos {
		if i.Active {
			t.Fatalf("no context should be active: %+v", infos)
		}
	}
	if _, _, err := mgr.Current(); err == nil || !strings.Contains(err.Error(), "current-context") {
		t.Fatalf("Current with unset current-context err = %v", err)
	}
}

func TestStaticContextManager(t *testing.T) {
	t.Parallel()
	dev := &trackingReader{name: "dev"}
	prod := &trackingReader{name: "prod"}
	mgr := k8s.NewStaticContextManager("dev-gke",
		k8s.StaticContext{Name: "prod-gke", Cluster: "gke-prod", Reader: prod},
		k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: dev},
	)
	infos, _ := mgr.ListContexts()
	if len(infos) != 2 || infos[0].Name != "dev-gke" || !infos[0].Active {
		t.Fatalf("unexpected static contexts: %+v", infos)
	}
	if _, err := mgr.SwitchContext("ghost"); err == nil || !strings.Contains(err.Error(), "dev-gke, prod-gke") {
		t.Fatalf("expected allowlist rejection, got %v", err)
	}
	if _, err := mgr.SwitchContext(" "); err == nil {
		t.Fatalf("expected empty-name rejection")
	}
	r, err := mgr.SwitchContext("prod-gke")
	if err != nil || r != prod || mgr.CurrentContext() != "prod-gke" {
		t.Fatalf("SwitchContext(prod-gke) = %v, %v", r, err)
	}
	if cr, _ := mgr.CurrentReader(); cr != prod {
		t.Fatalf("CurrentReader mismatch")
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			target := "dev-gke"
			if i%2 == 0 {
				target = "prod-gke"
			}
			_, _ = mgr.SwitchContext(target)
			n, rr, err := mgr.Current()
			if err != nil || (n == "dev-gke" && rr != dev) || (n == "prod-gke" && rr != prod) {
				panic(fmt.Sprintf("torn read: %q %v %v", n, rr, err))
			}
		}(i)
	}
	wg.Wait()
	mgr.Close()
	mgr.Close()
	if dev.closes() != 1 || prod.closes() != 1 {
		t.Fatalf("Close should close each reader exactly once: dev=%d prod=%d", dev.closes(), prod.closes())
	}
	if _, _, err := mgr.Current(); err == nil {
		t.Fatalf("Current after Close must error")
	}

	unset := k8s.NewStaticContextManager("", k8s.StaticContext{Name: "a", Reader: dev})
	if _, _, err := unset.Current(); err == nil {
		t.Fatalf("expected error with no active static context")
	}
}
