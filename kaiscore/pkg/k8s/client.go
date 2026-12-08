package k8s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

const (
	defaultClientQPS   = float32(30)
	defaultClientBurst = 60
)

// NewDirectReaderFromKubeconfig builds a lean DirectReader from kubeconfig/in-cluster
// config with QPS=30 and Burst=60 and zero umbrella kubernetes/scheme bloat.
func NewDirectReaderFromKubeconfig(kubeconfigPath, contextOverride string) (engine.ClusterReader, string, error) {
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfigPath != "" {
		loadingRules.ExplicitPath = kubeconfigPath
	}
	overrides := &clientcmd.ConfigOverrides{}
	if contextOverride != "" {
		overrides.CurrentContext = contextOverride
	}
	clientCfg := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, overrides)

	rawCfg, _ := clientCfg.RawConfig()
	ctxName := contextOverride
	if ctxName == "" {
		ctxName = rawCfg.CurrentContext
	}

	restCfg, err := clientCfg.ClientConfig()
	if err != nil {
		inCluster, inErr := rest.InClusterConfig()
		if inErr != nil {
			return nil, ctxName, fmt.Errorf("load kubeconfig (%w) and in-cluster config (%w)", err, inErr)
		}
		restCfg = inCluster
		if ctxName == "" {
			ctxName = "in-cluster"
		}
	}

	reader, err := newDirectReaderFromRESTConfig(restCfg, ctxName)
	if err != nil {
		return nil, ctxName, err
	}
	return reader, ctxName, nil
}

// newDirectReaderFromRESTConfig builds a lean DirectReader (QPS=30, Burst=60) that retains its
// HTTP client so Close can release idle connections when contexts are switched.
func newDirectReaderFromRESTConfig(restCfg *rest.Config, ctxName string) (*DirectReader, error) {
	cfg := rest.CopyConfig(restCfg)
	cfg.QPS = defaultClientQPS
	cfg.Burst = defaultClientBurst

	httpClient, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return nil, fmt.Errorf("create kubernetes HTTP client: %w", err)
	}
	dyn, err := dynamic.NewForConfigAndClient(cfg, httpClient)
	if err != nil {
		return nil, fmt.Errorf("create dynamic kubernetes client: %w", err)
	}

	helper := &restHelper{
		baseURL: strings.TrimRight(cfg.Host, "/"),
		client:  httpClient,
	}
	reader := NewDirectReader(helper, dyn, ctxName)
	reader.httpClient = httpClient
	return reader, nil
}

// NodeProxyGetter is optionally implemented by ClusterHelper backends to execute bounded
// read-only HTTP GET requests via the Kubernetes API server node proxy subresource.
type NodeProxyGetter interface {
	NodeProxyGet(ctx context.Context, nodeName, subPath string) (io.ReadCloser, int, error)
}

// restHelper implements ClusterHelper, DiscoverySource, PodProxyGetter, and NodeProxyGetter
// directly over rest.HTTPClientFor without importing kube-openapi or kubernetes/scheme.
type restHelper struct {
	baseURL string
	client  *http.Client
}

var _ NodeProxyGetter = (*restHelper)(nil)

func (h *restHelper) Discovery() DiscoverySource { return h }

func (h *restHelper) ServerVersion() (*version.Info, error) {
	var info version.Info
	if err := h.getJSON(context.Background(), "/version", &info); err != nil {
		return nil, err
	}
	return &info, nil
}

func (h *restHelper) ServerPreferredResources() ([]*metav1.APIResourceList, error) {
	_, lists, err := h.ServerGroupsAndResources()
	return lists, err
}

func (h *restHelper) ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	var lists []*metav1.APIResourceList
	var coreList metav1.APIResourceList
	if err := h.getJSON(context.Background(), "/api/v1", &coreList); err == nil {
		if coreList.GroupVersion == "" {
			coreList.GroupVersion = "v1"
		}
		lists = append(lists, &coreList)
	}

	var groupList metav1.APIGroupList
	if err := h.getJSON(context.Background(), "/apis", &groupList); err != nil {
		return nil, lists, err
	}
	groups := make([]*metav1.APIGroup, 0, len(groupList.Groups))
	for i := range groupList.Groups {
		g := groupList.Groups[i]
		groups = append(groups, &g)

		seenGV := make(map[string]bool, len(g.Versions)+1)
		var groupVersions []string
		for _, v := range g.Versions {
			if v.GroupVersion != "" && !seenGV[v.GroupVersion] {
				seenGV[v.GroupVersion] = true
				groupVersions = append(groupVersions, v.GroupVersion)
			}
		}
		if g.PreferredVersion.GroupVersion != "" && !seenGV[g.PreferredVersion.GroupVersion] {
			seenGV[g.PreferredVersion.GroupVersion] = true
			groupVersions = append(groupVersions, g.PreferredVersion.GroupVersion)
		}
		for _, gv := range groupVersions {
			var rl metav1.APIResourceList
			if err := h.getJSON(context.Background(), "/apis/"+gv, &rl); err == nil {
				if rl.GroupVersion == "" {
					rl.GroupVersion = gv
				}
				lists = append(lists, &rl)
			}
		}
	}
	return groups, lists, nil
}

func (h *restHelper) PodLogs(ctx context.Context, ns, pod, container string, opts engine.LogOptions) (io.ReadCloser, error) {
	q := url.Values{}
	c := container
	if c == "" {
		c = opts.Container
	}
	if c != "" {
		q.Set("container", c)
	}
	if opts.TailLines > 0 {
		q.Set("tailLines", strconv.FormatInt(opts.TailLines, 10))
	}
	if opts.SinceSeconds > 0 {
		q.Set("sinceSeconds", strconv.FormatInt(opts.SinceSeconds, 10))
	}
	if opts.Previous {
		q.Set("previous", "true")
	}
	endpoint := fmt.Sprintf("%s/api/v1/namespaces/%s/pods/%s/log", h.baseURL, url.PathEscape(ns), url.PathEscape(pod))
	if encoded := q.Encode(); encoded != "" {
		endpoint += "?" + encoded
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, fmt.Errorf("pod logs HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return resp.Body, nil
}

func (h *restHelper) CheckAccess(ctx context.Context, ns string, gvr engine.GVR, name, verb string) (bool, error) {
	res, sub, hasSub := strings.Cut(gvr.Resource, "/")
	attrs := map[string]any{
		"namespace": ns,
		"verb":      verb,
		"group":     gvr.Group,
		"version":   gvr.Version,
		"resource":  res,
		"name":      name,
	}
	if hasSub && sub != "" {
		attrs["subresource"] = sub
	}
	payload := map[string]any{
		"apiVersion": "authorization.k8s.io/v1",
		"kind":       "SelfSubjectAccessReview",
		"spec": map[string]any{
			"resourceAttributes": attrs,
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.baseURL+"/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		switch resp.StatusCode {
		case http.StatusForbidden:
			return false, fmt.Errorf("%w: selfsubjectaccessreview HTTP %d", engine.ErrForbidden, resp.StatusCode)
		case http.StatusNotFound:
			return false, fmt.Errorf("%w: selfsubjectaccessreview HTTP %d", engine.ErrNotFound, resp.StatusCode)
		case http.StatusConflict:
			return false, fmt.Errorf("%w: selfsubjectaccessreview HTTP %d", engine.ErrConflict, resp.StatusCode)
		default:
			return false, fmt.Errorf("selfsubjectaccessreview HTTP %d", resp.StatusCode)
		}
	}
	var out struct {
		Status struct {
			Allowed bool `json:"allowed"`
		} `json:"status"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return false, err
	}
	return out.Status.Allowed, nil
}

func (h *restHelper) getJSON(ctx context.Context, path string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.baseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("GET %s HTTP %d", path, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(dst)
}

// ProxyGet performs a bounded read-only HTTP GET against a pod's proxy subresource port.
func (h *restHelper) ProxyGet(ctx context.Context, ns, pod, port, subPath string, maxBytes int64) ([]byte, int, error) {
	if h == nil || h.client == nil || h.baseURL == "" {
		return nil, 0, fmt.Errorf("rest helper is not configured")
	}
	cleanSub := strings.TrimPrefix(strings.TrimSpace(subPath), "/")
	target := fmt.Sprintf("%s/api/v1/namespaces/%s/pods/%s:%s/proxy/%s",
		h.baseURL,
		url.PathEscape(ns),
		url.PathEscape(pod),
		url.PathEscape(port),
		cleanSub,
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "text/plain; version=0.0.4, text/plain, */*")
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		switch resp.StatusCode {
		case http.StatusForbidden:
			return nil, resp.StatusCode, fmt.Errorf("%w: pod proxy GET %s HTTP %d", engine.ErrForbidden, cleanSub, resp.StatusCode)
		case http.StatusNotFound:
			return nil, resp.StatusCode, fmt.Errorf("%w: pod proxy GET %s HTTP %d", engine.ErrNotFound, cleanSub, resp.StatusCode)
		default:
			return nil, resp.StatusCode, fmt.Errorf("pod proxy GET %s HTTP %d", cleanSub, resp.StatusCode)
		}
	}

	var reader io.Reader = resp.Body
	if maxBytes > 0 {
		reader = io.LimitReader(resp.Body, maxBytes+1)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if maxBytes > 0 && int64(len(body)) > maxBytes {
		return nil, resp.StatusCode, fmt.Errorf("pod proxy response exceeded %d bytes cap", maxBytes)
	}
	return body, resp.StatusCode, nil
}

// NodeProxyGet performs a bounded read-only HTTP GET against a node's kubelet proxy
// subresource (strictly allowlisted to metrics/cadvisor), validating nodeName against
// RFC 1123 and refusing all 3xx redirects.
func (h *restHelper) NodeProxyGet(ctx context.Context, nodeName, subPath string) (io.ReadCloser, int, error) {
	if h == nil || h.client == nil || h.baseURL == "" {
		return nil, 0, fmt.Errorf("rest helper is not configured")
	}
	if !isValidNodeName(nodeName) {
		return nil, 0, fmt.Errorf("invalid node name")
	}
	cleanSub := strings.TrimPrefix(strings.TrimSpace(subPath), "/")
	if cleanSub != cadvisorProxySubPath {
		return nil, 0, fmt.Errorf("unsupported node proxy subpath")
	}

	target := fmt.Sprintf("%s/api/v1/nodes/%s/proxy/%s",
		h.baseURL,
		url.PathEscape(nodeName),
		cadvisorProxySubPath,
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, 0, errors.New(scrubK8sErrorText(err.Error()))
	}
	req.Header.Set("Accept", "text/plain; version=0.0.4, text/plain, */*")

	proxyClient := *h.client
	proxyClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	resp, err := proxyClient.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, 0, fmt.Errorf("node proxy timeout: %w", context.DeadlineExceeded)
		}
		if errors.Is(err, context.Canceled) {
			return nil, 0, fmt.Errorf("node proxy canceled: %w", context.Canceled)
		}
		return nil, 0, errors.New(scrubK8sErrorText(err.Error()))
	}

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, resp.StatusCode, fmt.Errorf("node proxy redirect refused (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusForbidden:
			return nil, resp.StatusCode, fmt.Errorf("%w: node proxy GET HTTP %d", engine.ErrForbidden, resp.StatusCode)
		case http.StatusNotFound:
			return nil, resp.StatusCode, fmt.Errorf("%w: node proxy GET HTTP %d", engine.ErrNotFound, resp.StatusCode)
		default:
			return nil, resp.StatusCode, fmt.Errorf("node proxy GET HTTP %d", resp.StatusCode)
		}
	}

	return resp.Body, resp.StatusCode, nil
}
