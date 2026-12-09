package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestTUILiveDashSREZeroStderrCorruptionAndNonDeprecatedGVRs reproduces the real terminal
// corruption scenario where Kubernetes API responses emit HTTP Warning: 299 headers (and
// InformerReader watches receive 403 errors) while Bubble Tea v2 owns the alt-screen.
func TestTUILiveDashSREZeroStderrCorruptionAndNonDeprecatedGVRs(t *testing.T) {
	var (
		mu             sync.Mutex
		requestedPaths []string
	)
	recordPath := func(p string) {
		mu.Lock()
		requestedPaths = append(requestedPaths, p)
		mu.Unlock()
	}

	aggCore := `{
	  "kind": "APIGroupDiscoveryList",
	  "apiVersion": "apidiscovery.k8s.io/v2",
	  "items": [{
	    "metadata": {},
	    "versions": [{
	      "version": "v1",
	      "freshness": "Current",
	      "resources": [
	        {"resource": "pods", "scope": "Namespaced", "verbs": ["get", "list", "watch"]},
	        {"resource": "nodes", "scope": "Cluster", "verbs": ["get", "list", "watch"]},
	        {"resource": "namespaces", "scope": "Cluster", "verbs": ["get", "list", "watch"]},
	        {"resource": "services", "scope": "Namespaced", "verbs": ["get", "list", "watch"]},
	        {"resource": "events", "scope": "Namespaced", "verbs": ["get", "list", "watch"]},
	        {"resource": "secrets", "scope": "Namespaced", "verbs": ["get", "list"]},
	        {"resource": "configmaps", "scope": "Namespaced", "verbs": ["get", "list", "watch"]},
	        {"resource": "persistentvolumeclaims", "scope": "Namespaced", "verbs": ["get", "list", "watch"]},
	        {"resource": "persistentvolumes", "scope": "Cluster", "verbs": ["get", "list", "watch"]},
	        {"resource": "resourcequotas", "scope": "Namespaced", "verbs": ["get", "list", "watch"]},
	        {"resource": "limitranges", "scope": "Namespaced", "verbs": ["get", "list", "watch"]}
	      ]
	    }]
	  }]
	}`
	aggNamed := `{
	  "kind": "APIGroupDiscoveryList",
	  "apiVersion": "apidiscovery.k8s.io/v2",
	  "items": [
	    {
	      "metadata": {"name": "apps"},
	      "versions": [{
	        "version": "v1",
	        "freshness": "Current",
	        "resources": [
	          {"resource": "deployments", "scope": "Namespaced", "verbs": ["get", "list", "watch"]},
	          {"resource": "statefulsets", "scope": "Namespaced", "verbs": ["get", "list", "watch"]},
	          {"resource": "daemonsets", "scope": "Namespaced", "verbs": ["get", "list", "watch"]},
	          {"resource": "replicasets", "scope": "Namespaced", "verbs": ["get", "list", "watch"]}
	        ]
	      }]
	    },
	    {
	      "metadata": {"name": "kueue.x-k8s.io"},
	      "versions": [
	        {"version": "v1beta2", "freshness": "Current", "resources": [
	          {"resource": "clusterqueues", "scope": "Cluster", "verbs": ["get", "list", "watch"]},
	          {"resource": "localqueues", "scope": "Namespaced", "verbs": ["get", "list", "watch"]},
	          {"resource": "workloads", "scope": "Namespaced", "verbs": ["get", "list", "watch"]}
	        ]},
	        {"version": "v1beta1", "freshness": "Current", "resources": [
	          {"resource": "clusterqueues", "scope": "Cluster", "verbs": ["get", "list", "watch"]},
	          {"resource": "localqueues", "scope": "Namespaced", "verbs": ["get", "list", "watch"]},
	          {"resource": "workloads", "scope": "Namespaced", "verbs": ["get", "list", "watch"]}
	        ]}
	      ]
	    },
	    {
	      "metadata": {"name": "autoscaling.x-k8s.io"},
	      "versions": [
	        {"version": "v1", "freshness": "Current", "resources": [
	          {"resource": "provisioningrequests", "scope": "Namespaced", "verbs": ["get", "list", "watch"]}
	        ]},
	        {"version": "v1beta1", "freshness": "Current", "resources": [
	          {"resource": "provisioningrequests", "scope": "Namespaced", "verbs": ["get", "list", "watch"]}
	        ]}
	      ]
	    }
	  ]
	}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recordPath(r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		// Emit real Kubernetes deprecation Warning headers on every response to verify
		// zero warnings.go:107 lines can ever leak onto os.Stderr during TUI execution.
		w.Header().Add("Warning", `299 - "Warning: This version is deprecated. Use v1beta2 instead."`)
		w.Header().Add("Warning", `299 - "Warning: autoscaling.k8s.io/v1beta1 API is deprecated"`)

		if r.URL.Query().Get("watch") == "true" {
			// Force reflector watch failure to ensure client-go/klog stays silent on stderr.
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,"message":"watch denied"}`))
			return
		}

		switch r.URL.Path {
		case "/version":
			_, _ = w.Write([]byte(`{"major":"1","minor":"32","gitVersion":"v1.32.2-gke.1"}`))
		case "/api":
			_, _ = w.Write([]byte(aggCore))
		case "/apis":
			_, _ = w.Write([]byte(aggNamed))
		case "/api/v1/pods", "/api/v1/namespaces/prod/pods":
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"PodList","metadata":{"resourceVersion":"10"},"items":[{"apiVersion":"v1","kind":"Pod","metadata":{"name":"api-0","namespace":"prod"},"spec":{"containers":[{"name":"app"}]},"status":{"phase":"Running","containerStatuses":[{"name":"app","ready":true,"restartCount":0}]}}]}`))
		case "/api/v1/nodes":
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"NodeList","metadata":{"resourceVersion":"10"},"items":[{"apiVersion":"v1","kind":"Node","metadata":{"name":"gke-node-1"},"status":{"capacity":{"cpu":"4","memory":"16Gi"},"allocatable":{"cpu":"4","memory":"16Gi"},"conditions":[{"type":"Ready","status":"True"}]}}]}`))
		case "/api/v1/namespaces":
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"NamespaceList","metadata":{"resourceVersion":"10"},"items":[{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"prod"},"status":{"phase":"Active"}}]}`))
		default:
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"List","metadata":{"resourceVersion":"10"},"items":[]}`))
		}
	}))
	defer srv.Close()

	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "cfg")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatalf("mkdir cfg: %v", err)
	}
	kubePath := filepath.Join(tmp, "kubeconfig")
	kubeYAML := fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: gke-test
clusters:
- name: gke-test
  cluster:
    server: %s
contexts:
- name: gke-test
  context:
    cluster: gke-test
    user: gke-test
users:
- name: gke-test
  user:
    token: test-token
`, srv.URL)
	if err := os.WriteFile(kubePath, []byte(kubeYAML), 0o600); err != nil {
		t.Fatalf("write kubeconfig: %v", err)
	}

	// Capture real process os.Stderr via pipe across the entire live TUI run, and route stdlib
	// log.Default() to the same pipe beforehand so the test proves runTUI silences stdlib log
	// during the active TUI session and restores it afterward.
	origStderr := os.Stderr
	origLogOut := log.Writer()
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe stderr: %v", err)
	}
	os.Stderr = errW
	log.SetOutput(errW)
	var stderrBuf bytes.Buffer
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		_, _ = io.Copy(&stderrBuf, errR)
	}()
	t.Cleanup(func() {
		log.SetOutput(origLogOut)
		os.Stderr = origStderr
		_ = errW.Close()
		<-stderrDone
		_ = errR.Close()
	})

	inR, inW := io.Pipe()
	var ttyOut syncBuffer

	deps := tuiDeps{
		stdout:                           &bytes.Buffer{},
		stderr:                           &bytes.Buffer{},
		auditPath:                        filepath.Join(tmp, "audit.jsonl"),
		sessionDir:                       filepath.Join(tmp, "sessions"),
		contextManagerWithOptionsFactory: newLocalContextManagerWithOptions,
		runProgram: func(m tea.Model) error {
			p := tea.NewProgram(
				m,
				tea.WithInput(inR),
				tea.WithOutput(&ttyOut),
				tea.WithWindowSize(120, 36),
			)

			// Drive the real TUI through :dash sre -> Ctrl+L -> :po -> q, and emit a stdlib log line
			// mid-session to confirm even stdlib log output cannot corrupt the TTY.
			go func() {
				waitUntil := func(substr string, timeout time.Duration) {
					deadline := time.Now().Add(timeout)
					for time.Now().Before(deadline) {
						if strings.Contains(ttyOut.String(), substr) {
							return
						}
						time.Sleep(25 * time.Millisecond)
					}
				}
				waitUntil("api-0", 4*time.Second)
				log.Println("stray stdlib log during active TUI must not hit stderr")
				_, _ = io.WriteString(inW, ":dash sre\r")
				waitUntil("SRE", 5*time.Second)
				time.Sleep(150 * time.Millisecond)
				_, _ = inW.Write([]byte{0x0c}) // Ctrl+L full redraw
				time.Sleep(80 * time.Millisecond)
				_, _ = io.WriteString(inW, ":po\r")
				time.Sleep(150 * time.Millisecond)
				_, _ = io.WriteString(inW, "q")
				_ = inW.Close()
			}()

			_, runErr := p.Run()
			return runErr
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	cmd := newRootCmd(deps)
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{
		"--config", cfgDir,
		"--kubeconfig", kubePath,
		"--context", "gke-test",
		"--namespace", "prod",
		"--airgapped",
	})
	if execErr := cmd.ExecuteContext(ctx); execErr != nil {
		t.Fatalf("root command execution failed: %v", execErr)
	}

	if log.Writer() != errW {
		t.Errorf("expected runTUI to restore prior stdlib log writer after exit")
	}
	log.SetOutput(origLogOut)
	os.Stderr = origStderr
	_ = errW.Close()
	<-stderrDone
	_ = errR.Close()

	if leaked := stderrBuf.String(); leaked != "" {
		t.Fatalf("TUI leaked raw output onto os.Stderr (corrupts Bubble Tea alt-screen):\n%s", leaked)
	}
	rendered := ttyOut.String()
	if strings.Contains(rendered, "warnings.go") || strings.Contains(rendered, "API is deprecated") {
		t.Fatalf("rendered TUI stream contained client-go warning corruption:\n%s", rendered)
	}
	if !strings.Contains(rendered, "api-0") {
		t.Errorf("expected rendered TUI stream to include pod row api-0")
	}

	mu.Lock()
	pathsCopy := append([]string(nil), requestedPaths...)
	mu.Unlock()
	for _, p := range pathsCopy {
		if strings.Contains(p, "/kueue.x-k8s.io/v1beta1/") {
			t.Errorf("TUI :dash sre queried deprecated Kueue v1beta1 path %q when v1beta2 was available", p)
		}
		if strings.Contains(p, "/autoscaling.x-k8s.io/v1beta1/") {
			t.Errorf("TUI :dash sre queried deprecated ProvisioningRequest v1beta1 path %q when v1 was available", p)
		}
	}
}
