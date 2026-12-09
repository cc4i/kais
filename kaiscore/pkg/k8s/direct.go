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

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

const (
	defaultListLimit = int64(500)
	canICacheTTL     = 5 * time.Minute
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

	canIMu    sync.RWMutex
	canICache map[string]canICacheEntry

	anetdMu      sync.Mutex
	anetdSamples map[string]anetdNodeSample

	cadvisorMu      sync.Mutex
	cadvisorSamples map[cadvisorSampleKey]cadvisorCounterSample
}

var (
	_ engine.NodeStatsProvider          = (*DirectReader)(nil)
	_ engine.DiscoveredResourceProvider = (*DirectReader)(nil)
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
	}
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

// Capabilities returns cached server version and API feature availability.
func (d *DirectReader) Capabilities(ctx context.Context) (*engine.ServerCapabilities, error) {
	return d.discovery.Capabilities(ctx)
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

// List retrieves matching objects using Limit pagination (default 500) and server-side selectors.
func (d *DirectReader) List(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	if d.dyn == nil {
		return nil, errors.New("dynamic kubernetes client is nil")
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = defaultListLimit
	}
	ri := d.resourceClient(gvr, opts.Namespace)

	var docs []engine.ResourceDoc
	cont := ""
	for {
		list, err := ri.List(ctx, metav1.ListOptions{
			LabelSelector: opts.LabelSelector,
			FieldSelector: opts.FieldSelector,
			Limit:         limit,
			Continue:      cont,
		})
		if err != nil {
			return nil, wrapK8sError(err)
		}
		for i := range list.Items {
			docs = append(docs, unstructuredToDoc(gvr, &list.Items[i]))
		}
		next := list.GetContinue()
		if next == "" || next == cont {
			break
		}
		cont = next
	}
	return docs, nil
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

// CanI checks RBAC permissions using SelfSubjectAccessReview. Mutating verbs bypass the
// cache so live RBAC revocations take effect immediately; read-only verbs use a 5-minute TTL cache.
func (d *DirectReader) CanI(ctx context.Context, ns string, gvr engine.GVR, name, verb string) (bool, error) {
	if d.helper == nil {
		return true, nil
	}
	if isMutatingVerb(verb) {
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

// Close releases idle HTTP connections held by the DirectReader. It is safe to call repeatedly.
func (d *DirectReader) Close() {
	if d != nil && d.httpClient != nil {
		d.httpClient.CloseIdleConnections()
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
	aSet := make(map[string]int, len(aLines))
	for _, l := range aLines {
		aSet[l]++
	}
	var out strings.Builder
	for _, l := range bLines {
		if aSet[l] > 0 {
			aSet[l]--
		} else if l != "" {
			out.WriteString("- " + l + "\n")
		}
	}
	bRem := make(map[string]int, len(bLines))
	for _, l := range bLines {
		bRem[l]++
	}
	for _, l := range aLines {
		if bRem[l] > 0 {
			bRem[l]--
		} else if l != "" {
			out.WriteString("+ " + l + "\n")
		}
	}
	return out.String()
}
