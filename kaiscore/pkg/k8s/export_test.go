package k8s

import (
	"net/http"

	"k8s.io/client-go/rest"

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

// NewDirectReaderFromRESTConfigForTest builds a DirectReader against an httptest rest.Config.
func NewDirectReaderFromRESTConfigForTest(cfg *rest.Config, contextName string) (*DirectReader, error) {
	return newDirectReaderFromRESTConfig(cfg, contextName)
}
