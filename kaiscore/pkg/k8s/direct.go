package k8s

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gopkg.in/yaml.v3"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

const (
	defaultListLimit    = int64(500)
	defaultMaxListItems = int64(5000)
	hardMaxListItems    = int64(20000)
	canICacheTTL        = 5 * time.Minute
)

// ClusterHelper provides discovery, pod log streaming, and SelfSubjectAccessReview
// without importing the full k8s.io/client-go/kubernetes umbrella Clientset.
type ClusterHelper interface {
	Discovery() DiscoverySource
	PodLogs(ctx context.Context, ns, pod, container string, opts engine.LogOptions) (io.ReadCloser, error)
	CheckAccess(ctx context.Context, ns string, gvr engine.GVR, name, verb string) (bool, error)
}

// PodProxyGetter is optionally implemented by ClusterHelper backends to execute bounded
// read-only HTTP GET requests via the Kubernetes API server pod proxy subresource.
type PodProxyGetter interface {
	ProxyGet(ctx context.Context, ns, pod, port, subPath string, maxBytes int64) ([]byte, int, error)
}

// PodProxyStreamGetter is optionally implemented by ClusterHelper backends to execute bounded
// read-only streaming HTTP GET requests via the Kubernetes API server pod proxy subresource.
type PodProxyStreamGetter interface {
	ProxyGetStream(ctx context.Context, ns, pod, port, subPath string) (io.ReadCloser, int, error)
}

type canICacheEntry struct {
	allowed bool
	expires time.Time
}

// DirectReader implements engine.ClusterReader using direct server-side filtered,
// paginated Kubernetes API calls for fast cold-start CLI execution.
type DirectReader struct {
	helper      ClusterHelper
	dyn         dynamic.Interface
	discovery   *DiscoveryRegistry
	contextName string
	metricsRing *MetricsRing
	httpClient  *http.Client
	airgapped   atomic.Bool

	closeMu    sync.Mutex
	dialCloser io.Closer

	canIMu    sync.RWMutex
	canICache map[string]canICacheEntry

	anetdMu      sync.Mutex
	anetdSamples map[string]anetdNodeSample

	cadvisorMu      sync.Mutex
	cadvisorSamples map[cadvisorSampleKey]cadvisorCounterSample

	accelCapsMu     sync.RWMutex
	accelCapsCached accelHardwareCaps
	accelCapsExpiry time.Time

	accelCacheMu  sync.Mutex
	accelInflight map[string]*accelSFCall
	accelCache    map[string]accelCacheEntry

	hubbleMu             sync.Mutex
	pfManager            engine.PortForwardManager
	hubbleCfg            config.HubbleRemoteConfig
	hubblePFID           string
	hubblePFAddr         string
	hubblePFNamespace    string
	hubblePFServicePort  int
	hubblePFDeniedReason string
}

var (
	_ engine.ClusterReader                = (*DirectReader)(nil)
	_ engine.BoundedListReader            = (*DirectReader)(nil)
	_ engine.ClusterMutator               = (*DirectReader)(nil)
	_ engine.PDBEvaluator                 = (*DirectReader)(nil)
	_ engine.RolloutWatcher               = (*DirectReader)(nil)
	_ engine.NodeStatsProvider            = (*DirectReader)(nil)
	_ engine.DiscoveredResourceProvider   = (*DirectReader)(nil)
	_ engine.AcceleratorTelemetryProvider = (*DirectReader)(nil)
)

// NewDirectReader creates a DirectReader over a dynamic client and narrow ClusterHelper.
func NewDirectReader(helper ClusterHelper, dyn dynamic.Interface, contextName string) *DirectReader {
	var disc *DiscoveryRegistry
	if helper != nil {
		disc = NewDiscoveryRegistry(helper.Discovery())
	} else {
		disc = NewDiscoveryRegistry(nil)
	}
	return &DirectReader{
		helper:          helper,
		dyn:             dyn,
		discovery:       disc,
		contextName:     contextName,
		metricsRing:     NewMetricsRing(60),
		canICache:       make(map[string]canICacheEntry),
		anetdSamples:    make(map[string]anetdNodeSample),
		cadvisorSamples: make(map[cadvisorSampleKey]cadvisorCounterSample),
		accelInflight:   make(map[string]*accelSFCall),
		accelCache:      make(map[string]accelCacheEntry),
		hubbleCfg:       config.HubbleRemoteConfig{AutoPortForward: true},
	}
}

// SetPortForwardManager injects a supervised loopback PortForwardManager for lazy Hubble Relay tunneling.
func (d *DirectReader) SetPortForwardManager(pf engine.PortForwardManager) {
	if d == nil {
		return
	}
	d.hubbleMu.Lock()
	d.pfManager = pf
	d.hubbleMu.Unlock()
}

// SetHubbleConfig updates Hubble Relay auto-port-forward and TLS/mTLS settings.
func (d *DirectReader) SetHubbleConfig(cfg config.HubbleRemoteConfig) {
	if d == nil {
		return
	}
	d.hubbleMu.Lock()
	d.hubbleCfg = cfg
	d.hubblePFDeniedReason = ""
	d.hubbleMu.Unlock()
}

// SupportsWatch reports whether gvr advertises list+watch capability on the cluster.
func (d *DirectReader) SupportsWatch(ctx context.Context, gvr engine.GVR) bool {
	if d == nil || d.discovery == nil {
		return !strings.EqualFold(strings.TrimSpace(gvr.Group), "metrics.k8s.io") && !strings.Contains(gvr.Resource, "/")
	}
	return d.discovery.SupportsWatch(ctx, gvr)
}

// SetAirgapped configures airgapped host validation for out-of-band endpoints such as Hubble Relay.
func (d *DirectReader) SetAirgapped(airgapped bool) {
	if d == nil {
		return
	}
	d.airgapped.Store(airgapped)
}

func (d *DirectReader) isAirgapped() bool {
	return d != nil && d.airgapped.Load()
}

// Capabilities returns cached server version and API feature availability,
// merging lazily cached hardware/exporter flags under accelCapsMu onto the returned copy
// without executing any Node or Pod list API calls.
func (d *DirectReader) Capabilities(ctx context.Context) (*engine.ServerCapabilities, error) {
	caps, err := d.discovery.Capabilities(ctx)
	if err != nil || caps == nil {
		return caps, err
	}
	d.mergeAccelCapabilities(caps)
	return caps, nil
}

// ResolveGVR resolves a resource kind, plural name, or alias into an engine.GVR.
func (d *DirectReader) ResolveGVR(ctx context.Context, kindOrShort string) (engine.GVR, error) {
	return d.discovery.ResolveGVR(ctx, kindOrShort)
}

// PreferredGVR selects the first server-supported GVR from candidates.
func (d *DirectReader) PreferredGVR(ctx context.Context, candidates ...engine.GVR) (engine.GVR, bool, error) {
	return d.discovery.PreferredGVR(ctx, candidates...)
}

// DiscoveredResources returns a defensive snapshot of cached server-discovered API resources
// strictly from already-loaded in-memory discovery state with zero network I/O.
func (d *DirectReader) DiscoveredResources() []engine.DiscoveredResource {
	if d == nil || d.discovery == nil {
		return nil
	}
	return d.discovery.DiscoveredResources()
}

// Get fetches one resource and projects it into a version-neutral engine.ResourceDoc.
func (d *DirectReader) Get(ctx context.Context, gvr engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
	if d.dyn == nil {
		return nil, errors.New("dynamic kubernetes client is nil")
	}
	ri := d.resourceClient(gvr, ns)
	u, err := ri.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, wrapK8sError(err)
	}
	doc := unstructuredToDoc(gvr, u)
	return &doc, nil
}

func effectiveMaxListItems(requested int64) int64 {
	if requested <= 0 {
		return defaultMaxListItems
	}
	if requested > hardMaxListItems {
		return hardMaxListItems
	}
	return requested
}

// List retrieves matching objects using bounded Limit pagination (default 500/page, 5,000 max items).
func (d *DirectReader) List(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	docs, _, err := d.ListBounded(ctx, gvr, opts)
	return docs, err
}

// ListBounded retrieves matching objects with explicit total-item ceilings (default 5,000, hard cap
// 20,000) and returns truncation metadata when Continue pagination stops at the ceiling.
func (d *DirectReader) ListBounded(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, engine.ListMeta, error) {
	if d.dyn == nil {
		return nil, engine.ListMeta{}, errors.New("dynamic kubernetes client is nil")
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = defaultListLimit
	}
	maxItems := effectiveMaxListItems(opts.MaxItems)
	ri := d.resourceClient(gvr, opts.Namespace)

	var (
		docs      []engine.ResourceDoc
		truncated bool
	)
	cont := ""
	for {
		remaining := maxItems - int64(len(docs))
		if remaining <= 0 {
			break
		}
		pageLimit := limit
		if remaining < pageLimit {
			pageLimit = remaining
		}
		list, err := ri.List(ctx, metav1.ListOptions{
			LabelSelector: opts.LabelSelector,
			FieldSelector: opts.FieldSelector,
			Limit:         pageLimit,
			Continue:      cont,
		})
		if err != nil {
			return nil, engine.ListMeta{}, wrapK8sError(err)
		}
		for i := range list.Items {
			if int64(len(docs)) >= maxItems {
				truncated = true
				break
			}
			docs = append(docs, unstructuredToDoc(gvr, &list.Items[i]))
		}
		next := list.GetContinue()
		if truncated {
			break
		}
		if int64(len(docs)) >= maxItems {
			if next != "" && next != cont {
				truncated = true
			}
			break
		}
		if next == "" || next == cont {
			break
		}
		cont = next
	}
	return docs, engine.ListMeta{
		Truncated: truncated,
		ItemCount: len(docs),
	}, nil
}

// Describe returns a YAML summary of the target object with managedFields removed.
func (d *DirectReader) Describe(ctx context.Context, gvr engine.GVR, ns, name string) (string, error) {
	doc, err := d.Get(ctx, gvr, ns, name)
	if err != nil {
		return "", err
	}
	b, err := yaml.Marshal(doc.Raw)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// PodLogs opens a container log stream via ClusterHelper.
func (d *DirectReader) PodLogs(ctx context.Context, ns, pod, container string, opts engine.LogOptions) (io.ReadCloser, error) {
	if d.helper == nil {
		return nil, errors.New("cluster log helper is nil")
	}
	return d.helper.PodLogs(ctx, ns, pod, container, opts)
}

// Metrics fetches Pod and Node metrics via metrics.k8s.io/v1beta1 dynamic objects
// and records snapshots into the context-scoped MetricsRing.
func (d *DirectReader) Metrics(ctx context.Context, ns string) (*engine.MetricsSnapshot, error) {
	snap := &engine.MetricsSnapshot{
		Timestamp: time.Now().UTC(),
		Context:   d.contextName,
		Available: false,
	}
	if d.dyn == nil {
		snap.DegradedReason = "dynamic client unavailable"
		return snap, nil
	}

	podMetricsGVR := engine.GVR{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "pods"}
	nodeMetricsGVR := engine.GVR{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "nodes"}

	var degraded []string
	podOK := false
	nodeOK := false

	podDocs, err := d.List(ctx, podMetricsGVR, engine.ListOptions{Namespace: ns})
	if err != nil {
		degraded = append(degraded, fmt.Sprintf("pod metrics unavailable: %v", err))
	} else {
		podOK = true
		for _, doc := range podDocs {
			pm := engine.PodMetrics{
				Namespace: doc.Ref.Namespace,
				Name:      doc.Ref.Name,
			}
			if containers, ok := doc.Raw["containers"].([]any); ok {
				for _, c := range containers {
					cm, ok := c.(map[string]any)
					if !ok {
						continue
					}
					usage, _ := cm["usage"].(map[string]any)
					cpu := parseMilliCPU(fmt.Sprint(usage["cpu"]))
					mem := parseBytes(fmt.Sprint(usage["memory"]))
					pm.CPUMilli += cpu
					pm.MemoryBytes += mem
					pm.Containers = append(pm.Containers, engine.ContainerMetrics{
						Name:        fmt.Sprint(cm["name"]),
						CPUMilli:    cpu,
						MemoryBytes: mem,
					})
				}
			}
			snap.Pods = append(snap.Pods, pm)
		}
	}

	nodeDocs, nErr := d.List(ctx, nodeMetricsGVR, engine.ListOptions{})
	if nErr != nil {
		degraded = append(degraded, fmt.Sprintf("node metrics unavailable: %v", nErr))
	} else {
		nodeOK = true
		for _, doc := range nodeDocs {
			usage, _ := doc.Raw["usage"].(map[string]any)
			snap.Nodes = append(snap.Nodes, engine.NodeMetrics{
				Name:        doc.Ref.Name,
				CPUMilli:    parseMilliCPU(fmt.Sprint(usage["cpu"])),
				MemoryBytes: parseBytes(fmt.Sprint(usage["memory"])),
			})
		}
	}

	snap.Available = podOK || nodeOK
	if len(degraded) > 0 {
		snap.DegradedReason = strings.Join(degraded, "; ")
	}
	if snap.Available {
		d.metricsRing.Push(*snap)
	}
	return snap, nil
}

func isMutatingVerb(verb string) bool {
	switch strings.ToLower(strings.TrimSpace(verb)) {
	case "patch", "update", "create", "delete", "deletecollection":
		return true
	default:
		return false
	}
}

func isSecretGVR(gvr engine.GVR) bool {
	group := strings.ToLower(strings.TrimSpace(gvr.Group))
	return (group == "" || group == "core") && strings.EqualFold(strings.TrimSpace(gvr.Resource), "secrets")
}

// CanI checks RBAC permissions using SelfSubjectAccessReview. Mutating verbs and all v1/secrets
// checks bypass the cache so live RBAC revocations take effect immediately; non-secret read-only
// verbs use a 5-minute TTL cache.
func (d *DirectReader) CanI(ctx context.Context, ns string, gvr engine.GVR, name, verb string) (bool, error) {
	if d.helper == nil {
		return true, nil
	}
	if isMutatingVerb(verb) || isSecretGVR(gvr) {
		allowed, err := d.helper.CheckAccess(ctx, ns, gvr, name, verb)
		if err != nil {
			return false, wrapK8sError(err)
		}
		return allowed, nil
	}
	key := fmt.Sprintf("%s|%s|%s|%s", ns, gvr.String(), name, verb)
	now := time.Now()
	d.canIMu.RLock()
	if entry, ok := d.canICache[key]; ok && now.Before(entry.expires) {
		d.canIMu.RUnlock()
		return entry.allowed, nil
	}
	d.canIMu.RUnlock()

	allowed, err := d.helper.CheckAccess(ctx, ns, gvr, name, verb)
	if err != nil {
		return false, wrapK8sError(err)
	}

	d.canIMu.Lock()
	d.canICache[key] = canICacheEntry{
		allowed: allowed,
		expires: now.Add(canICacheTTL),
	}
	d.canIMu.Unlock()
	return allowed, nil
}

// DryRunPatch runs a Server-Side DryRunAll patch and computes a line-by-line unified diff.
func (d *DirectReader) DryRunPatch(ctx context.Context, gvr engine.GVR, ns, name string, patch []byte, patchType engine.PatchType) (*engine.PatchPreview, error) {
	if d.dyn == nil {
		return nil, errors.New("dynamic kubernetes client is nil")
	}
	ri := d.resourceClient(gvr, ns)
	before, err := ri.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("fetch pre-apply object: %w", wrapK8sError(err))
	}
	stripManagedFields(before)
	preYAMLBytes, err := yaml.Marshal(before.Object)
	if err != nil {
		return nil, err
	}

	after, err := ri.Patch(ctx, name, toK8sPatchType(patchType), patch, metav1.PatchOptions{
		DryRun: []string{metav1.DryRunAll},
	})
	if err != nil {
		return nil, wrapK8sError(err)
	}
	stripManagedFields(after)
	postYAMLBytes, err := yaml.Marshal(after.Object)
	if err != nil {
		return nil, err
	}

	return &engine.PatchPreview{
		Target: engine.ResourceRef{
			Group:     gvr.Group,
			Version:   gvr.Version,
			Resource:  gvr.Resource,
			Namespace: ns,
			Name:      name,
		},
		PatchType:       patchType,
		PreApplyYAML:    string(preYAMLBytes),
		PostApplyYAML:   string(postYAMLBytes),
		UnifiedDiff:     simpleLineDiff(string(preYAMLBytes), string(postYAMLBytes)),
		AppliedPatch:    string(patch),
		ResourceVersion: before.GetResourceVersion(),
		DryRunPassed:    true,
	}, nil
}

// ApplyPatch applies a live patch against the Kubernetes API server.
func (d *DirectReader) ApplyPatch(ctx context.Context, gvr engine.GVR, ns, name string, patch []byte, patchType engine.PatchType) (*engine.ResourceDoc, error) {
	if d.dyn == nil {
		return nil, errors.New("dynamic kubernetes client is nil")
	}
	ri := d.resourceClient(gvr, ns)
	updated, err := ri.Patch(ctx, name, toK8sPatchType(patchType), patch, metav1.PatchOptions{})
	if err != nil {
		return nil, wrapK8sError(err)
	}
	doc := unstructuredToDoc(gvr, updated)
	return &doc, nil
}

// Delete deletes a Kubernetes resource with optional Server-Side DryRunAll, grace period, and propagation policy.
func (d *DirectReader) Delete(ctx context.Context, gvr engine.GVR, ns, name string, opts engine.DeleteOptions) error {
	if d.dyn == nil {
		return errors.New("dynamic kubernetes client is nil")
	}
	if strings.TrimSpace(name) == "" {
		return errors.New("delete target name must not be empty")
	}
	delOpts := metav1.DeleteOptions{}
	if opts.DryRun {
		delOpts.DryRun = []string{metav1.DryRunAll}
	}
	if opts.GracePeriodSeconds != nil {
		gp := *opts.GracePeriodSeconds
		delOpts.GracePeriodSeconds = &gp
	}
	if pp := strings.TrimSpace(opts.PropagationPolicy); pp != "" {
		var policy metav1.DeletionPropagation
		switch strings.ToLower(pp) {
		case "background":
			policy = metav1.DeletePropagationBackground
		case "foreground":
			policy = metav1.DeletePropagationForeground
		case "orphan":
			policy = metav1.DeletePropagationOrphan
		default:
			return fmt.Errorf("invalid deletion propagation policy %q (want Background, Foreground, or Orphan)", opts.PropagationPolicy)
		}
		delOpts.PropagationPolicy = &policy
	}
	err := d.resourceClient(gvr, ns).Delete(ctx, name, delOpts)
	return wrapK8sError(err)
}

// Create creates a Kubernetes object (with optional Server-Side DryRunAll) via the dynamic client.
func (d *DirectReader) Create(ctx context.Context, gvr engine.GVR, ns string, obj map[string]any, dryRun bool) (*engine.ResourceDoc, error) {
	if d.dyn == nil {
		return nil, errors.New("dynamic kubernetes client is nil")
	}
	if obj == nil {
		return nil, errors.New("create object must not be nil")
	}
	u := (&unstructured.Unstructured{Object: obj}).DeepCopy()
	if ns != "" && u.GetNamespace() == "" {
		u.SetNamespace(ns)
	}
	createOpts := metav1.CreateOptions{}
	if dryRun {
		createOpts.DryRun = []string{metav1.DryRunAll}
	}
	created, err := d.resourceClient(gvr, ns).Create(ctx, u, createOpts)
	if err != nil {
		return nil, wrapK8sError(err)
	}
	doc := unstructuredToDoc(gvr, created)
	return &doc, nil
}

// EvictPod submits a policy/v1 Eviction to /api/v1/namespaces/{ns}/pods/{pod}/eviction without
// importing the umbrella client-go/kubernetes Clientset, preserving HTTP 429 PDB responses.
func (d *DirectReader) EvictPod(ctx context.Context, ns, pod string, gracePeriodSeconds *int64, dryRun bool) error {
	if d.dyn == nil {
		return errors.New("dynamic kubernetes client is nil")
	}
	if strings.TrimSpace(ns) == "" || strings.TrimSpace(pod) == "" {
		return errors.New("evict pod requires non-empty namespace and pod name")
	}
	eviction := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "policy/v1",
			"kind":       "Eviction",
			"metadata": map[string]any{
				"name":      pod,
				"namespace": ns,
			},
		},
	}
	if gracePeriodSeconds != nil {
		eviction.Object["deleteOptions"] = map[string]any{
			"gracePeriodSeconds": *gracePeriodSeconds,
		}
	}
	createOpts := metav1.CreateOptions{}
	if dryRun {
		createOpts.DryRun = []string{metav1.DryRunAll}
	}
	_, err := d.resourceClient(engine.GVRPods, ns).Create(ctx, eviction, createOpts, "eviction")
	return wrapK8sError(err)
}

// EvaluatePDBBlockers implements engine.PDBEvaluator for pre-flight disruption budget checks.
func (d *DirectReader) EvaluatePDBBlockers(ctx context.Context, gvr engine.GVR, ns, name, postApplyYAML string) ([]string, bool) {
	return EvaluatePDBBlockers(ctx, d, gvr, ns, name, postApplyYAML)
}

// WatchRollout implements engine.RolloutWatcher using bounded rollout readiness polling.
func (d *DirectReader) WatchRollout(ctx context.Context, gvr engine.GVR, ns, name string, minGen int64, onProgress func(engine.RolloutStatus)) *engine.RolloutStatus {
	return WatchRolloutReadiness(ctx, d, gvr, ns, name, minGen, RolloutWatchOptions{}, onProgress)
}

func wrapK8sError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case apierrors.IsConflict(err):
		return fmt.Errorf("%w: %w", engine.ErrConflict, err)
	case apierrors.IsForbidden(err):
		return fmt.Errorf("%w: %w", engine.ErrForbidden, err)
	case apierrors.IsNotFound(err):
		return fmt.Errorf("%w: %w", engine.ErrNotFound, err)
	default:
		return err
	}
}

// Close releases idle HTTP connections, any lazy internal Hubble port-forward, and any
// custom private-transport dialer closer held by the DirectReader. It is safe to call repeatedly.
func (d *DirectReader) Close() {
	if d == nil {
		return
	}
	d.hubbleMu.Lock()
	pfID := d.hubblePFID
	pfMgr := d.pfManager
	d.hubblePFID = ""
	d.hubblePFAddr = ""
	d.hubblePFNamespace = ""
	d.hubblePFServicePort = 0
	d.hubbleMu.Unlock()
	if pfID != "" && pfMgr != nil {
		_ = pfMgr.Stop(pfID)
	}

	if d.httpClient != nil {
		d.httpClient.CloseIdleConnections()
	}

	d.closeMu.Lock()
	closer := d.dialCloser
	d.dialCloser = nil
	d.closeMu.Unlock()
	if closer != nil {
		_ = closer.Close()
	}
}

// MetricsRing returns the context-scoped MetricsRing for history inspection.
func (d *DirectReader) MetricsRing() *MetricsRing {
	return d.metricsRing
}

func (d *DirectReader) resourceClient(gvr engine.GVR, ns string) dynamic.ResourceInterface {
	nri := d.dyn.Resource(toSchemaGVR(gvr))
	if ns == "" {
		return nri
	}
	return nri.Namespace(ns)
}

func stripManagedFields(u *unstructured.Unstructured) {
	if u == nil {
		return
	}
	u.SetManagedFields(nil)
	if meta, ok := u.Object["metadata"].(map[string]any); ok {
		delete(meta, "managedFields")
	}
}

func unstructuredToDoc(gvr engine.GVR, u *unstructured.Unstructured) engine.ResourceDoc {
	cp := u.DeepCopy()
	stripManagedFields(cp)
	owners := make([]engine.OwnerRef, 0, len(cp.GetOwnerReferences()))
	for _, o := range cp.GetOwnerReferences() {
		ctrl := o.Controller != nil && *o.Controller
		owners = append(owners, engine.OwnerRef{
			APIVersion: o.APIVersion,
			Kind:       o.Kind,
			Name:       o.Name,
			UID:        string(o.UID),
			Controller: ctrl,
		})
	}
	return engine.ResourceDoc{
		Ref: engine.ResourceRef{
			Group:     gvr.Group,
			Version:   gvr.Version,
			Resource:  gvr.Resource,
			Namespace: cp.GetNamespace(),
			Name:      cp.GetName(),
		},
		APIVersion:  cp.GetAPIVersion(),
		Kind:        cp.GetKind(),
		UID:         string(cp.GetUID()),
		Version:     cp.GetResourceVersion(),
		Labels:      cp.GetLabels(),
		Annotations: cp.GetAnnotations(),
		OwnerRefs:   owners,
		Finalizers:  cp.GetFinalizers(),
		CreatedAt:   cp.GetCreationTimestamp().Time,
		Raw:         cp.Object,
	}
}

func toK8sPatchType(pt engine.PatchType) types.PatchType {
	switch pt {
	case engine.PatchStrategicMerge:
		return types.StrategicMergePatchType
	case engine.PatchJSON:
		return types.JSONPatchType
	case engine.PatchApply:
		return types.ApplyPatchType
	default:
		return types.MergePatchType
	}
}

func parseMilliCPU(raw string) int64 {
	if raw == "" || raw == "<nil>" {
		return 0
	}
	q, err := resource.ParseQuantity(raw)
	if err != nil {
		return 0
	}
	return q.MilliValue()
}

func parseBytes(raw string) int64 {
	if raw == "" || raw == "<nil>" {
		return 0
	}
	q, err := resource.ParseQuantity(raw)
	if err != nil {
		return 0
	}
	return q.Value()
}

func simpleLineDiff(before, after string) string {
	bLines := strings.Split(before, "\n")
	aLines := strings.Split(after, "\n")
	// Trim identical prefix and suffix to keep LCS compact on large manifests.
	prefix := 0
	for prefix < len(bLines) && prefix < len(aLines) && bLines[prefix] == aLines[prefix] {
		prefix++
	}
	bEnd, aEnd := len(bLines), len(aLines)
	for bEnd > prefix && aEnd > prefix && bLines[bEnd-1] == aLines[aEnd-1] {
		bEnd--
		aEnd--
	}
	bMid := bLines[prefix:bEnd]
	aMid := aLines[prefix:aEnd]
	m, n := len(bMid), len(aMid)
	if m == 0 && n == 0 {
		return ""
	}
	const maxLCSCells = 2_000_000
	if m*n > maxLCSCells {
		var out strings.Builder
		for _, l := range bMid {
			if l != "" {
				out.WriteString("- " + l + "\n")
			}
		}
		for _, l := range aMid {
			if l != "" {
				out.WriteString("+ " + l + "\n")
			}
		}
		return out.String()
	}

	dp := make([]int, (m+1)*(n+1))
	stride := n + 1
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if bMid[i] == aMid[j] {
				dp[i*stride+j] = dp[(i+1)*stride+(j+1)] + 1
			} else if dp[(i+1)*stride+j] >= dp[i*stride+(j+1)] {
				dp[i*stride+j] = dp[(i+1)*stride+j]
			} else {
				dp[i*stride+j] = dp[i*stride+(j+1)]
			}
		}
	}

	var out strings.Builder
	i, j := 0, 0
	for i < m && j < n {
		switch {
		case bMid[i] == aMid[j]:
			i++
			j++
		case dp[(i+1)*stride+j] >= dp[i*stride+(j+1)]:
			if bMid[i] != "" {
				out.WriteString("- " + bMid[i] + "\n")
			}
			i++
		default:
			if aMid[j] != "" {
				out.WriteString("+ " + aMid[j] + "\n")
			}
			j++
		}
	}
	for ; i < m; i++ {
		if bMid[i] != "" {
			out.WriteString("- " + bMid[i] + "\n")
		}
	}
	for ; j < n; j++ {
		if aMid[j] != "" {
			out.WriteString("+ " + aMid[j] + "\n")
		}
	}
	return out.String()
}
