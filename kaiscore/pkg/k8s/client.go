package k8s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

const (
	defaultClientQPS          = float32(30)
	defaultClientBurst        = 60
	legacyDiscoveryWorkers    = 8
	maxDiscoveryResponseBytes = 16 << 20 // 16 MiB defensive cap per discovery response
	maxPodProxyBodyBytes      = int64(2 << 20)
	maxPodProxySubPathLen     = 64
	aggregatedDiscoveryAccept = "application/json;g=apidiscovery.k8s.io;v=v2;as=APIGroupDiscoveryList,application/json;g=apidiscovery.k8s.io;v=v2beta1;as=APIGroupDiscoveryList,application/json"
)

var (
	reRFC1123Label    = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	rePodProxySubPath = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
	klogSilenceMu     sync.Mutex
)

// SilenceClientGoLogs suppresses Kubernetes client-go HTTP Warning header logs and
// klog/v2 stderr output so background API warnings, informer reflector retries, and
// utilruntime errors cannot corrupt interactive terminal UIs or machine-readable output.
// The returned restore callback is idempotent and restores the prior klog state.
func SilenceClientGoLogs() func() {
	klogSilenceMu.Lock()
	state := klog.CaptureState()
	klog.LogToStderr(false)
	klog.SetOutput(io.Discard)
	klog.SetSlogLogger(slog.New(slog.DiscardHandler))
	rest.SetDefaultWarningHandler(rest.NoWarnings{})
	rest.SetDefaultWarningHandlerWithContext(rest.NoWarnings{})
	klogSilenceMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			klogSilenceMu.Lock()
			state.Restore()
			klogSilenceMu.Unlock()
		})
	}
}

type readerBuildOptions struct {
	DialHook           func(ctxName string) (func(context.Context, string, string) (net.Conn, error), io.Closer, error)
	PortForwardManager engine.PortForwardManager
	HubbleConfig       *config.HubbleRemoteConfig
}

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
	return newDirectReaderFromRESTConfigWithOptions(restCfg, ctxName, readerBuildOptions{})
}

func newDirectReaderFromRESTConfigWithOptions(restCfg *rest.Config, ctxName string, opts readerBuildOptions) (*DirectReader, error) {
	cfg := rest.CopyConfig(restCfg)
	cfg.QPS = defaultClientQPS
	cfg.Burst = defaultClientBurst
	cfg.WarningHandler = rest.NoWarnings{}
	cfg.WarningHandlerWithContext = rest.NoWarnings{}

	var dialCloser io.Closer
	if opts.DialHook != nil {
		dialFn, closer, err := opts.DialHook(ctxName)
		if err != nil {
			return nil, fmt.Errorf("configure remote dialer for context %q: %w", ctxName, err)
		}
		if dialFn != nil {
			cfg.Dial = dialFn
		}
		dialCloser = closer
	}

	httpClient, err := rest.HTTPClientFor(cfg)
	if err != nil {
		if dialCloser != nil {
			_ = dialCloser.Close()
		}
		return nil, fmt.Errorf("create kubernetes HTTP client: %w", err)
	}
	dyn, err := dynamic.NewForConfigAndClient(cfg, httpClient)
	if err != nil {
		httpClient.CloseIdleConnections()
		if dialCloser != nil {
			_ = dialCloser.Close()
		}
		return nil, fmt.Errorf("create dynamic kubernetes client: %w", err)
	}

	streamClient := *httpClient
	streamClient.Timeout = 0

	helper := &restHelper{
		baseURL:      strings.TrimRight(cfg.Host, "/"),
		client:       httpClient,
		streamClient: &streamClient,
	}
	reader := NewDirectReader(helper, dyn, ctxName)
	reader.httpClient = httpClient
	reader.dialCloser = dialCloser
	if opts.PortForwardManager != nil {
		reader.SetPortForwardManager(opts.PortForwardManager)
	}
	if opts.HubbleConfig != nil {
		reader.SetHubbleConfig(*opts.HubbleConfig)
	}
	return reader, nil
}

// NodeProxyGetter is optionally implemented by ClusterHelper backends to execute bounded
// read-only HTTP GET requests via the Kubernetes API server node proxy subresource.
type NodeProxyGetter interface {
	NodeProxyGet(ctx context.Context, nodeName, subPath string) (io.ReadCloser, int, error)
}

// restHelper implements ClusterHelper, DiscoverySource, ContextDiscoverySource, PodProxyGetter,
// PodProxyStreamGetter, and NodeProxyGetter directly over rest.HTTPClientFor without importing
// kube-openapi or kubernetes/scheme.
type restHelper struct {
	baseURL      string
	client       *http.Client
	streamClient *http.Client
}

var (
	_ PodProxyGetter         = (*restHelper)(nil)
	_ PodProxyStreamGetter   = (*restHelper)(nil)
	_ NodeProxyGetter        = (*restHelper)(nil)
	_ ContextDiscoverySource = (*restHelper)(nil)
)

type apiGroupDiscoveryList struct {
	Kind       string              `json:"kind"`
	APIVersion string              `json:"apiVersion"`
	Items      []apiGroupDiscovery `json:"items"`
}

type apiGroupDiscovery struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Versions []apiVersionDiscovery `json:"versions"`
}

type apiVersionDiscovery struct {
	Version   string                 `json:"version"`
	Freshness string                 `json:"freshness"`
	Resources []apiResourceDiscovery `json:"resources"`
}

type apiResourceDiscovery struct {
	Resource         string                    `json:"resource"`
	ResponseKind     *apiGroupVersionKind      `json:"responseKind"`
	Scope            string                    `json:"scope"`
	SingularResource string                    `json:"singularResource"`
	Verbs            []string                  `json:"verbs"`
	ShortNames       []string                  `json:"shortNames"`
	Subresources     []apiSubresourceDiscovery `json:"subresources"`
}

type apiSubresourceDiscovery struct {
	Subresource  string               `json:"subresource"`
	ResponseKind *apiGroupVersionKind `json:"responseKind"`
	Verbs        []string             `json:"verbs"`
}

type apiGroupVersionKind struct {
	Group   string `json:"group"`
	Version string `json:"version"`
	Kind    string `json:"kind"`
}

func isAggregatedDiscoveryList(doc apiGroupDiscoveryList) bool {
	if doc.Kind != "APIGroupDiscoveryList" {
		return false
	}
	return doc.APIVersion == "apidiscovery.k8s.io/v2" || doc.APIVersion == "apidiscovery.k8s.io/v2beta1"
}

func (h *restHelper) Discovery() DiscoverySource { return h }

func (h *restHelper) ServerVersion() (*version.Info, error) {
	return h.ServerVersionContext(context.Background())
}

func (h *restHelper) ServerVersionContext(ctx context.Context) (*version.Info, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var info version.Info
	if err := h.getJSON(ctx, "/version", &info); err != nil {
		return nil, err
	}
	return &info, nil
}

func (h *restHelper) ServerPreferredResources() ([]*metav1.APIResourceList, error) {
	_, lists, err := h.ServerGroupsAndResourcesContext(context.Background())
	return lists, err
}

func (h *restHelper) ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	return h.ServerGroupsAndResourcesContext(context.Background())
}

// ServerGroupsAndResourcesContext attempts Kubernetes Aggregated Discovery (apidiscovery.k8s.io/v2
// and v2beta1) in 2 concurrent requests (GET /api and GET /apis), falling back to a bounded 8-worker
// concurrent legacy discovery pool on Kubernetes <1.26 or Stale freshness while honoring ctx.
func (h *restHelper) ServerGroupsAndResourcesContext(ctx context.Context) ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	var (
		apiBody, apisBody []byte
		apiErr, apisErr   error
		wg                sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		apiBody, apiErr = h.getRaw(ctx, "/api", aggregatedDiscoveryAccept)
	}()
	go func() {
		defer wg.Done()
		apisBody, apisErr = h.getRaw(ctx, "/apis", aggregatedDiscoveryAccept)
	}()
	wg.Wait()

	var (
		groups         []*metav1.APIGroup
		lists          []*metav1.APIResourceList
		needLegacyCore = true
		legacyGVs      []string
	)

	if apiErr == nil && len(apiBody) > 0 {
		var coreAgg apiGroupDiscoveryList
		if json.Unmarshal(apiBody, &coreAgg) == nil && isAggregatedDiscoveryList(coreAgg) {
			coreLists, staleCore := convertAggregatedCoreDiscovery(coreAgg)
			if len(coreLists) > 0 && len(staleCore) == 0 {
				lists = append(lists, coreLists...)
				needLegacyCore = false
			}
		}
	}

	if apisErr == nil && len(apisBody) > 0 {
		var apisAgg apiGroupDiscoveryList
		if json.Unmarshal(apisBody, &apisAgg) == nil && isAggregatedDiscoveryList(apisAgg) {
			aggGroups, aggLists, staleGVs := convertAggregatedNamedGroups(apisAgg)
			groups = append(groups, aggGroups...)
			lists = append(lists, aggLists...)
			legacyGVs = append(legacyGVs, staleGVs...)
		} else {
			var groupList metav1.APIGroupList
			if err := json.Unmarshal(apisBody, &groupList); err == nil {
				for i := range groupList.Groups {
					g := groupList.Groups[i]
					groups = append(groups, &g)
					seenGV := make(map[string]bool, len(g.Versions)+1)
					for _, v := range g.Versions {
						if v.GroupVersion != "" && !seenGV[v.GroupVersion] {
							seenGV[v.GroupVersion] = true
							legacyGVs = append(legacyGVs, v.GroupVersion)
						}
					}
					if g.PreferredVersion.GroupVersion != "" && !seenGV[g.PreferredVersion.GroupVersion] {
						seenGV[g.PreferredVersion.GroupVersion] = true
						legacyGVs = append(legacyGVs, g.PreferredVersion.GroupVersion)
					}
				}
			} else {
				apisErr = err
			}
		}
	}

	// Build bounded legacy discovery work items (at most 8 concurrent workers).
	type legacyJob struct {
		path      string
		defaultGV string
	}
	var jobs []legacyJob
	if needLegacyCore {
		jobs = append(jobs, legacyJob{path: "/api/v1", defaultGV: "v1"})
	}
	for _, gv := range legacyGVs {
		jobs = append(jobs, legacyJob{path: "/apis/" + gv, defaultGV: gv})
	}

	if len(jobs) > 0 && ctx.Err() == nil {
		fetched := make([]*metav1.APIResourceList, len(jobs))
		workers := legacyDiscoveryWorkers
		if len(jobs) < workers {
			workers = len(jobs)
		}
		jobCh := make(chan int, len(jobs))
		for idx := range jobs {
			jobCh <- idx
		}
		close(jobCh)

		var lwg sync.WaitGroup
		lwg.Add(workers)
		for range workers {
			go func() {
				defer lwg.Done()
				for idx := range jobCh {
					if ctx.Err() != nil {
						return
					}
					j := jobs[idx]
					var rl metav1.APIResourceList
					if err := h.getJSON(ctx, j.path, &rl); err == nil {
						if rl.GroupVersion == "" {
							rl.GroupVersion = j.defaultGV
						}
						fetched[idx] = &rl
					}
				}
			}()
		}
		lwg.Wait()

		for _, rl := range fetched {
			if rl != nil {
				lists = append(lists, rl)
			}
		}
	}

	if len(lists) == 0 {
		if ctx.Err() != nil {
			return groups, nil, ctx.Err()
		}
		if apisErr != nil {
			return groups, nil, apisErr
		}
		if apiErr != nil {
			return groups, nil, apiErr
		}
	}
	return groups, lists, nil
}

func convertAggregatedCoreDiscovery(doc apiGroupDiscoveryList) ([]*metav1.APIResourceList, []string) {
	var lists []*metav1.APIResourceList
	var stale []string
	for _, item := range doc.Items {
		if strings.TrimSpace(item.Metadata.Name) != "" {
			continue
		}
		for _, ver := range item.Versions {
			v := strings.TrimSpace(ver.Version)
			if v == "" {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(ver.Freshness), "Stale") {
				stale = append(stale, v)
				continue
			}
			lists = append(lists, convertAggregatedVersionToList(v, ver.Resources))
		}
	}
	return lists, stale
}

func convertAggregatedNamedGroups(doc apiGroupDiscoveryList) ([]*metav1.APIGroup, []*metav1.APIResourceList, []string) {
	groups := make([]*metav1.APIGroup, 0, len(doc.Items))
	var lists []*metav1.APIResourceList
	var stale []string
	for _, item := range doc.Items {
		groupName := strings.TrimSpace(item.Metadata.Name)
		g := &metav1.APIGroup{Name: groupName}
		for i, ver := range item.Versions {
			v := strings.TrimSpace(ver.Version)
			if v == "" {
				continue
			}
			gv := v
			if groupName != "" {
				gv = groupName + "/" + v
			}
			gvd := metav1.GroupVersionForDiscovery{GroupVersion: gv, Version: v}
			g.Versions = append(g.Versions, gvd)
			if i == 0 {
				g.PreferredVersion = gvd
			}
			if strings.EqualFold(strings.TrimSpace(ver.Freshness), "Stale") {
				stale = append(stale, gv)
				continue
			}
			lists = append(lists, convertAggregatedVersionToList(gv, ver.Resources))
		}
		if groupName != "" {
			groups = append(groups, g)
		}
	}
	return groups, lists, stale
}

func convertAggregatedVersionToList(gv string, resources []apiResourceDiscovery) *metav1.APIResourceList {
	apiResources := make([]metav1.APIResource, 0, len(resources))
	for _, res := range resources {
		name := strings.TrimSpace(res.Resource)
		if name == "" {
			continue
		}
		namespaced := strings.EqualFold(strings.TrimSpace(res.Scope), "Namespaced")
		kind := ""
		if res.ResponseKind != nil {
			kind = res.ResponseKind.Kind
		}
		apiResources = append(apiResources, metav1.APIResource{
			Name:         name,
			SingularName: res.SingularResource,
			Namespaced:   namespaced,
			Kind:         kind,
			Verbs:        metav1.Verbs(res.Verbs),
			ShortNames:   res.ShortNames,
		})
		for _, sub := range res.Subresources {
			subName := strings.TrimSpace(sub.Subresource)
			if subName == "" {
				continue
			}
			subKind := ""
			if sub.ResponseKind != nil {
				subKind = sub.ResponseKind.Kind
			}
			apiResources = append(apiResources, metav1.APIResource{
				Name:       name + "/" + subName,
				Namespaced: namespaced,
				Kind:       subKind,
				Verbs:      metav1.Verbs(sub.Verbs),
			})
		}
	}
	return &metav1.APIResourceList{
		GroupVersion: gv,
		APIResources: apiResources,
	}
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
	if opts.Follow {
		q.Set("follow", "true")
	}
	if opts.Timestamps {
		q.Set("timestamps", "true")
	}
	endpoint := fmt.Sprintf("%s/api/v1/namespaces/%s/pods/%s/log", h.baseURL, url.PathEscape(ns), url.PathEscape(pod))
	if encoded := q.Encode(); encoded != "" {
		endpoint += "?" + encoded
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	client := h.client
	if opts.Follow {
		if h.streamClient != nil {
			client = h.streamClient
		} else if h.client != nil && h.client.Timeout != 0 {
			copyClient := *h.client
			copyClient.Timeout = 0
			client = &copyClient
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		msg := scrubK8sErrorText(strings.TrimSpace(string(body)))
		switch resp.StatusCode {
		case http.StatusForbidden:
			return nil, fmt.Errorf("%w: pod logs HTTP %d: %s", engine.ErrForbidden, resp.StatusCode, msg)
		case http.StatusNotFound:
			return nil, fmt.Errorf("%w: pod logs HTTP %d: %s", engine.ErrNotFound, resp.StatusCode, msg)
		default:
			return nil, fmt.Errorf("pod logs HTTP %d: %s", resp.StatusCode, msg)
		}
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

func (h *restHelper) getRaw(ctx context.Context, path, accept string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.baseURL+path, nil)
	if err != nil {
		return nil, err
	}
	if accept == "" {
		accept = "application/json"
	}
	req.Header.Set("Accept", accept)
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("GET %s HTTP %d", path, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxDiscoveryResponseBytes))
}

func (h *restHelper) getJSON(ctx context.Context, path string, dst any) error {
	body, err := h.getRaw(ctx, path, "application/json")
	if err != nil {
		return err
	}
	return json.Unmarshal(body, dst)
}

type cappedReadCloser struct {
	rc    io.ReadCloser
	limit int64
	read  int64
}

func (c *cappedReadCloser) Read(p []byte) (int, error) {
	if c.read > c.limit {
		return 0, fmt.Errorf("pod proxy response exceeded %d bytes cap", c.limit)
	}
	rem := c.limit - c.read
	if int64(len(p)) > rem+1 {
		p = p[:rem+1]
	}
	n, err := c.rc.Read(p)
	c.read += int64(n)
	if c.read > c.limit {
		return 0, fmt.Errorf("pod proxy response exceeded %d bytes cap", c.limit)
	}
	return n, err
}

func (c *cappedReadCloser) Close() error {
	return c.rc.Close()
}

func isValidDNSLabel(s string) bool {
	return len(s) >= 1 && len(s) <= 63 && reRFC1123Label.MatchString(s)
}

func validateProxyPort(port string) (string, error) {
	if len(port) < 4 || len(port) > 5 || port[0] == '0' {
		return "", errors.New("invalid pod proxy port")
	}
	for i := 0; i < len(port); i++ {
		if port[i] < '0' || port[i] > '9' {
			return "", errors.New("invalid pod proxy port")
		}
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1024 || p > 65535 {
		return "", errors.New("pod proxy port out of allowed range [1024..65535]")
	}
	return port, nil
}

func validatePodProxySubPath(subPath string) (string, error) {
	if subPath == "" {
		return "", errors.New("unsupported pod proxy subpath")
	}
	for _, r := range subPath {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return "", errors.New("unsupported pod proxy subpath")
		}
	}
	if strings.Contains(subPath, "..") ||
		strings.Contains(subPath, "//") ||
		strings.ContainsAny(subPath, "?#\\%") {
		return "", errors.New("unsupported pod proxy subpath")
	}
	clean := strings.TrimPrefix(subPath, "/")
	if clean == "" || len(clean) > maxPodProxySubPathLen {
		return "", errors.New("unsupported pod proxy subpath")
	}
	if !rePodProxySubPath.MatchString(clean) {
		return "", errors.New("unsupported pod proxy subpath")
	}
	segs := strings.Split(clean, "/")
	for _, seg := range segs {
		if seg == "." || seg == ".." || seg == "" {
			return "", errors.New("unsupported pod proxy subpath")
		}
	}
	if segs[len(segs)-1] != "metrics" {
		return "", errors.New("unsupported pod proxy subpath")
	}
	return clean, nil
}

// ProxyGetStream performs a hardened, bounded read-only streaming HTTP GET against a pod's proxy
// subresource port, enforcing RFC 1123 ns/pod, numeric port [1024..65535], metrics-ending relative
// subPath, 3xx redirect refusal, 2 MiB streaming cap, and scrubbed errors.
func (h *restHelper) ProxyGetStream(ctx context.Context, ns, pod, port, subPath string) (io.ReadCloser, int, error) {
	if h == nil || h.client == nil || h.baseURL == "" {
		return nil, 0, errors.New("rest helper is not configured")
	}
	if !isValidDNSLabel(ns) {
		return nil, 0, errors.New("invalid pod namespace")
	}
	if !isValidNodeName(pod) {
		return nil, 0, errors.New("invalid pod name")
	}
	cleanPort, err := validateProxyPort(port)
	if err != nil {
		return nil, 0, err
	}
	cleanSub, err := validatePodProxySubPath(subPath)
	if err != nil {
		return nil, 0, err
	}

	target := fmt.Sprintf("%s/api/v1/namespaces/%s/pods/%s:%s/proxy/%s",
		h.baseURL,
		url.PathEscape(ns),
		url.PathEscape(pod),
		cleanPort,
		cleanSub,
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
			return nil, 0, fmt.Errorf("pod proxy timeout: %w", context.DeadlineExceeded)
		}
		if errors.Is(err, context.Canceled) {
			return nil, 0, fmt.Errorf("pod proxy canceled: %w", context.Canceled)
		}
		return nil, 0, errors.New(scrubK8sErrorText(err.Error()))
	}

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, resp.StatusCode, fmt.Errorf("pod proxy redirect refused (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusForbidden:
			return nil, resp.StatusCode, fmt.Errorf("%w: pod proxy GET %s HTTP %d", engine.ErrForbidden, cleanSub, resp.StatusCode)
		case http.StatusNotFound:
			return nil, resp.StatusCode, fmt.Errorf("%w: pod proxy GET %s HTTP %d", engine.ErrNotFound, cleanSub, resp.StatusCode)
		default:
			return nil, resp.StatusCode, fmt.Errorf("pod proxy GET %s HTTP %d", cleanSub, resp.StatusCode)
		}
	}

	return &cappedReadCloser{rc: resp.Body, limit: maxPodProxyBodyBytes}, resp.StatusCode, nil
}

// ProxyGet performs a hardened, bounded read-only HTTP GET against a pod's proxy subresource port.
func (h *restHelper) ProxyGet(ctx context.Context, ns, pod, port, subPath string, maxBytes int64) ([]byte, int, error) {
	rc, status, err := h.ProxyGetStream(ctx, ns, pod, port, subPath)
	if err != nil {
		return nil, status, err
	}
	defer func() { _ = rc.Close() }()

	effCap := maxPodProxyBodyBytes
	if maxBytes > 0 && maxBytes < effCap {
		effCap = maxBytes
	}
	body, err := io.ReadAll(io.LimitReader(rc, effCap+1))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "exceeded") {
			return nil, status, err
		}
		return nil, status, errors.New(scrubK8sErrorText(err.Error()))
	}
	if int64(len(body)) > effCap {
		return nil, status, fmt.Errorf("pod proxy response exceeded %d bytes cap", effCap)
	}
	return body, status, nil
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
