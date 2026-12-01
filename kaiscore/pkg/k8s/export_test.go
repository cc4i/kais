package k8s

import (
	"net/http"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// SetReaderBuilderForTest swaps the reader constructor so tests can observe build/close ordering.
func SetReaderBuilderForTest(m *KubeContextManager, build func(name string) (engine.ClusterReader, error)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.build = func(_ kubeRawConfig, name string) (engine.ClusterReader, error) { return build(name) }
}

// DirectReaderHTTPClientForTest exposes the HTTP client used for idle-connection cleanup.
func DirectReaderHTTPClientForTest(d *DirectReader) *http.Client { return d.httpClient }
