package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

// GVR identifies a Kubernetes GroupVersionResource without importing k8s.io/apimachinery.
type GVR struct {
	Group    string `json:"group,omitempty" yaml:"group,omitempty"`
	Version  string `json:"version" yaml:"version"`
	Resource string `json:"resource" yaml:"resource"`
}

// Valid reports whether Version and Resource are populated.
func (g GVR) Valid() bool {
	return strings.TrimSpace(g.Version) != "" && strings.TrimSpace(g.Resource) != ""
}

// String formats GVR as "group/version/resource" or "version/resource" for core APIs.
func (g GVR) String() string {
	if g.Group == "" {
		return g.Version + "/" + g.Resource
	}
	return g.Group + "/" + g.Version + "/" + g.Resource
}

// Canonical core and standard Kubernetes GVRs used across pure-Go analyzers and signals.
var (
	GVRPods                                = GVR{Version: "v1", Resource: "pods"}
	GVRNodes                               = GVR{Version: "v1", Resource: "nodes"}
	GVRServices                            = GVR{Version: "v1", Resource: "services"}
	GVREvents                              = GVR{Version: "v1", Resource: "events"}
	GVRConfigMaps                          = GVR{Version: "v1", Resource: "configmaps"}
	GVRSecrets                             = GVR{Version: "v1", Resource: "secrets"}
	GVRNamespaces                          = GVR{Version: "v1", Resource: "namespaces"}
	GVRPersistentVolumeClaims              = GVR{Version: "v1", Resource: "persistentvolumeclaims"}
	GVRPersistentVolumes                   = GVR{Version: "v1", Resource: "persistentvolumes"}
	GVRResourceQuotas                      = GVR{Version: "v1", Resource: "resourcequotas"}
	GVRLimitRanges                         = GVR{Version: "v1", Resource: "limitranges"}
	GVRServiceAccounts                     = GVR{Version: "v1", Resource: "serviceaccounts"}
	GVRDeployments                         = GVR{Group: "apps", Version: "v1", Resource: "deployments"}
	GVRStatefulSets                        = GVR{Group: "apps", Version: "v1", Resource: "statefulsets"}
	GVRDaemonSets                          = GVR{Group: "apps", Version: "v1", Resource: "daemonsets"}
	GVRReplicaSets                         = GVR{Group: "apps", Version: "v1", Resource: "replicasets"}
	GVRJobs                                = GVR{Group: "batch", Version: "v1", Resource: "jobs"}
	GVRCronJobs                            = GVR{Group: "batch", Version: "v1", Resource: "cronjobs"}
	GVREndpointSlices                      = GVR{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices"}
	GVREndpoints                           = GVR{Version: "v1", Resource: "endpoints"}
	GVRIngresses                           = GVR{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"}
	GVRNetworkPolicies                     = GVR{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies"}
	GVRFQDNNetworkPolicies                 = GVR{Group: "networking.gke.io", Version: "v1alpha3", Resource: "fqdnnetworkpolicies"}
	GVRFQDNNetworkPoliciesV1Alpha1         = GVR{Group: "networking.gke.io", Version: "v1alpha1", Resource: "fqdnnetworkpolicies"}
	GVRNetworkLoggings                     = GVR{Group: "networking.gke.io", Version: "v1alpha1", Resource: "networkloggings"}
	GVRServiceNetworkEndpointGroups        = GVR{Group: "networking.gke.io", Version: "v1", Resource: "servicenetworkendpointgroups"}
	GVRServiceNetworkEndpointGroupsV1Beta1 = GVR{Group: "networking.gke.io", Version: "v1beta1", Resource: "servicenetworkendpointgroups"}
	GVRGateways                            = GVR{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}
	GVRGatewayClasses                      = GVR{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gatewayclasses"}
	GVRHTTPRoutes                          = GVR{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}
	GVRGRPCRoutes                          = GVR{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "grpcroutes"}
	GVRReferenceGrants                     = GVR{Group: "gateway.networking.k8s.io", Version: "v1beta1", Resource: "referencegrants"}
	GVRHorizontalPodAutoscalers            = GVR{Group: "autoscaling", Version: "v2", Resource: "horizontalpodautoscalers"}
	GVRPodDisruptionBudgets                = GVR{Group: "policy", Version: "v1", Resource: "poddisruptionbudgets"}
	GVRClusterRoleBindings                 = GVR{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterrolebindings"}
	GVRValidatingWebhooks                  = GVR{Group: "admissionregistration.k8s.io", Version: "v1", Resource: "validatingwebhookconfigurations"}
	GVRMutatingWebhooks                    = GVR{Group: "admissionregistration.k8s.io", Version: "v1", Resource: "mutatingwebhookconfigurations"}
	GVRCustomResourceDefs                  = GVR{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
	GVRCertManagerCerts                    = GVR{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}
	GVRArgoApplications                    = GVR{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	GVRFluxKustomizations                  = GVR{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"}
)

// OwnerRef mirrors Kubernetes metadata.ownerReferences without k8s.io imports.
type OwnerRef struct {
	APIVersion string `json:"apiVersion" yaml:"apiVersion"`
	Kind       string `json:"kind" yaml:"kind"`
	Name       string `json:"name" yaml:"name"`
	UID        string `json:"uid,omitempty" yaml:"uid,omitempty"`
	Controller bool   `json:"controller,omitempty" yaml:"controller,omitempty"`
}

// ResourceDoc is a version-neutral Kubernetes object representation.
type ResourceDoc struct {
	Ref         ResourceRef       `json:"ref" yaml:"ref"`
	APIVersion  string            `json:"apiVersion" yaml:"apiVersion"`
	Kind        string            `json:"kind" yaml:"kind"`
	UID         string            `json:"uid,omitempty" yaml:"uid,omitempty"`
	Version     string            `json:"resourceVersion,omitempty" yaml:"resourceVersion,omitempty"`
	Labels      map[string]string `json:"labels,omitempty" yaml:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty" yaml:"annotations,omitempty"`
	OwnerRefs   []OwnerRef        `json:"ownerRefs,omitempty" yaml:"ownerRefs,omitempty"`
	Finalizers  []string          `json:"finalizers,omitempty" yaml:"finalizers,omitempty"`
	CreatedAt   time.Time         `json:"createdAt,omitempty" yaml:"createdAt,omitempty"`
	Raw         map[string]any    `json:"raw,omitempty" yaml:"raw,omitempty"`
}

// ListOptions controls server-side filtering and pagination on ClusterReader.List.
type ListOptions struct {
	Namespace     string `json:"namespace,omitempty"`
	LabelSelector string `json:"labelSelector,omitempty"`
	FieldSelector string `json:"fieldSelector,omitempty"`
	Limit         int64  `json:"limit,omitempty"`    // per-page chunk size (default 500)
	MaxItems      int64  `json:"maxItems,omitempty"` // total item ceiling (0 -> default 5000, max 20000)
}

// ListMeta reports bounded-list pagination metadata such as truncation at MaxItems.
type ListMeta struct {
	Truncated bool `json:"truncated,omitempty"`
	ItemCount int  `json:"itemCount"`
}

// BoundedListReader is optionally implemented by ClusterReaders supporting explicit pagination ceilings.
type BoundedListReader interface {
	ListBounded(ctx context.Context, gvr GVR, opts ListOptions) ([]ResourceDoc, ListMeta, error)
}

// WatchChangeNotifier is optionally implemented by watch-backed readers (InformerReader) to emit
// debounced resource-change notifications without polling the Kubernetes API server.
type WatchChangeNotifier interface {
	WatchVersion(gvr GVR, ns string) uint64
	Subscribe(ctx context.Context, gvr GVR, ns string) <-chan struct{}
}

// LogOptions configures container log retrieval and optional live follow streaming.
type LogOptions struct {
	Container     string `json:"container,omitempty"`
	TailLines     int64  `json:"tailLines,omitempty"`
	SinceSeconds  int64  `json:"sinceSeconds,omitempty"`
	Previous      bool   `json:"previous,omitempty"`
	Follow        bool   `json:"follow,omitempty"`
	Timestamps    bool   `json:"timestamps,omitempty"`
	AllContainers bool   `json:"allContainers,omitempty"`
}

// LogStreamOptions configures single-pod or bounded multi-pod live log streaming.
type LogStreamOptions struct {
	Target        ResourceRef `json:"target"`
	Container     string      `json:"container,omitempty"`
	TailLines     int64       `json:"tailLines,omitempty"`
	SinceSeconds  int64       `json:"sinceSeconds,omitempty"`
	Previous      bool        `json:"previous,omitempty"`
	Follow        bool        `json:"follow,omitempty"`
	Timestamps    bool        `json:"timestamps,omitempty"`
	AllContainers bool        `json:"allContainers,omitempty"`
	MaxPods       int         `json:"maxPods,omitempty"`
}

// LogStreamChunk carries one scrubbed log line or terminal stream event.
type LogStreamChunk struct {
	Pod       string    `json:"pod"`
	Container string    `json:"container"`
	Line      string    `json:"line"` // ALWAYS scrubbed via redact.Scrubber before emission
	Timestamp time.Time `json:"timestamp,omitempty"`
	EOF       bool      `json:"eof,omitempty"`
	Err       error     `json:"-"`
}

// LogStreamReader is optionally implemented by orchestrators supporting live multi-pod log fan-in.
type LogStreamReader interface {
	StreamLogs(ctx context.Context, opts LogStreamOptions) (<-chan LogStreamChunk, error)
}

// DeleteOptions configures guarded Tier-0 resource deletion.
type DeleteOptions struct {
	DryRun             bool
	GracePeriodSeconds *int64
	PropagationPolicy  string // "Background" | "Foreground" | "Orphan"
}

// DrainOptions configures guarded Tier-0 node drain execution.
type DrainOptions struct {
	DryRun             bool
	IgnoreDaemonSets   bool
	DeleteEmptyDirData bool
	Force              bool
	GracePeriodSeconds *int64
	Timeout            time.Duration
}

// DrainResult summarizes node cordon and pod eviction outcomes.
type DrainResult struct {
	Node        string   `json:"node"`
	Cordoned    bool     `json:"cordoned"`
	EvictedPods []string `json:"evictedPods,omitempty"`
	SkippedPods []string `json:"skippedPods,omitempty"`
	BlockedPods []string `json:"blockedPods,omitempty"`
	DryRun      bool     `json:"dryRun"`
}

// ClusterMutator is optionally implemented by ClusterReaders supporting delete, create, and pod eviction.
type ClusterMutator interface {
	Delete(ctx context.Context, gvr GVR, ns, name string, opts DeleteOptions) error
	Create(ctx context.Context, gvr GVR, ns string, obj map[string]any, dryRun bool) (*ResourceDoc, error)
	EvictPod(ctx context.Context, ns, pod string, gracePeriodSeconds *int64, dryRun bool) error
}

// PDBEvaluator is optionally implemented by ClusterReaders supporting PodDisruptionBudget pre-flight checks.
type PDBEvaluator interface {
	EvaluatePDBBlockers(ctx context.Context, gvr GVR, ns, name, postApplyYAML string) ([]string, bool)
}

// RolloutWatcher is optionally implemented by ClusterReaders supporting bounded post-apply rollout readiness checks.
type RolloutWatcher interface {
	WatchRollout(ctx context.Context, gvr GVR, ns, name string, minGen int64, onProgress func(RolloutStatus)) *RolloutStatus
}

// PatchType selects Kubernetes patch semantics.
type PatchType string

// Supported Kubernetes patch strategies.
const (
	PatchStrategicMerge PatchType = "application/strategic-merge-patch+json"
	PatchMerge          PatchType = "application/merge-patch+json"
	PatchJSON           PatchType = "application/json-patch+json"
	PatchApply          PatchType = "application/apply-patch+yaml"
)

// PatchPreview carries Server-Side DryRunAll diff output and PDB warnings before mutation.
type PatchPreview struct {
	Target          ResourceRef `json:"target" yaml:"target"`
	PatchType       PatchType   `json:"patchType" yaml:"patchType"`
	PreApplyYAML    string      `json:"preApplyYAML" yaml:"preApplyYAML"`
	PostApplyYAML   string      `json:"postApplyYAML" yaml:"postApplyYAML"`
	UnifiedDiff     string      `json:"unifiedDiff" yaml:"unifiedDiff"`
	AppliedPatch    string      `json:"appliedPatch" yaml:"appliedPatch"`
	ResourceVersion string      `json:"resourceVersion,omitempty" yaml:"resourceVersion,omitempty"`
	PDBWarnings     []string    `json:"pdbWarnings,omitempty" yaml:"pdbWarnings,omitempty"`
	DryRunPassed    bool        `json:"dryRunPassed" yaml:"dryRunPassed"`
}

// ServerCapabilities caches cluster version and discovered API feature availability.
type ServerCapabilities struct {
	ServerVersion       string `json:"serverVersion"`
	Major               int    `json:"major"`
	Minor               int    `json:"minor"`
	EphemeralContainers bool   `json:"ephemeralContainers"`
	EndpointSlices      bool   `json:"endpointSlices"`
	SPDYOverWebSocket   bool   `json:"spdyOverWebSocket"`
	ServerSideDryRun    bool   `json:"serverSideDryRun"`
	MetricsServer       bool   `json:"metricsServer"`
	GatewayAPI          bool   `json:"gatewayAPI"`
	ArgoCD              bool   `json:"argoCD"`
	Flux                bool   `json:"flux"`
	CertManager         bool   `json:"certManager"`
	DataplaneV2         bool   `json:"dataplaneV2"`
	FQDNNetworkPolicy   bool   `json:"fqdnNetworkPolicy"`
	NetworkLogging      bool   `json:"networkLogging"`
	HubbleRelay         bool   `json:"hubbleRelay"`
}

// ContainerMetrics holds per-container runtime CPU, memory, and cAdvisor/CFS counters.
type ContainerMetrics struct {
	Name             string  `json:"name"`
	CPUMilli         int64   `json:"cpuMilli"`
	MemoryBytes      int64   `json:"memoryBytes"`
	CFSPeriods       uint64  `json:"cfsPeriods,omitempty"`
	CFSThrottled     uint64  `json:"cfsThrottled,omitempty"`
	CFSThrottlePct   float64 `json:"cfsThrottlePct,omitempty"`
	WorkingSetBytes  int64   `json:"workingSetBytes,omitempty"`
	MemoryLimitBytes int64   `json:"memoryLimitBytes,omitempty"`
	OOMKills24h      int     `json:"oomKills24h,omitempty"`
	LastExitCode     int32   `json:"lastExitCode,omitempty"`
}

// PodMetrics aggregates resource usage for one Pod.
type PodMetrics struct {
	Namespace   string             `json:"namespace"`
	Name        string             `json:"name"`
	CPUMilli    int64              `json:"cpuMilli"`
	MemoryBytes int64              `json:"memoryBytes"`
	Containers  []ContainerMetrics `json:"containers,omitempty"`
}

// NodeMetrics aggregates usage against true node allocatable capacity.
type NodeMetrics struct {
	Name                   string `json:"name"`
	CPUMilli               int64  `json:"cpuMilli"`
	MemoryBytes            int64  `json:"memoryBytes"`
	CPUAllocatableMilli    int64  `json:"cpuAllocatableMilli"`
	MemoryAllocatableBytes int64  `json:"memoryAllocatableBytes"`
}

// MetricsSnapshot captures a timestamped context-scoped metrics sample.
type MetricsSnapshot struct {
	Timestamp      time.Time     `json:"timestamp"`
	Context        string        `json:"context"`
	Pods           []PodMetrics  `json:"pods,omitempty"`
	Nodes          []NodeMetrics `json:"nodes,omitempty"`
	Available      bool          `json:"available"`
	DegradedReason string        `json:"degradedReason,omitempty"`
}

// ContainerStatsSample captures per-container kubelet cAdvisor CFS and memory metrics.
type ContainerStatsSample struct {
	Namespace        string  `json:"namespace"`
	Pod              string  `json:"pod"`
	Container        string  `json:"container"`
	Node             string  `json:"node,omitempty"`
	CFSPeriods       uint64  `json:"cfsPeriods,omitempty"`
	CFSThrottled     uint64  `json:"cfsThrottled,omitempty"`
	CFSThrottlePct   float64 `json:"cfsThrottlePct,omitempty"`
	WorkingSetBytes  int64   `json:"workingSetBytes,omitempty"`
	MemoryLimitBytes int64   `json:"memoryLimitBytes,omitempty"`
}

// NodeStatsSnapshot captures bounded kubelet cAdvisor telemetry for a target node set.
type NodeStatsSnapshot struct {
	Timestamp      time.Time              `json:"timestamp"`
	Available      bool                   `json:"available"`
	DegradedReason string                 `json:"degradedReason,omitempty"`
	ScrapedNodes   int                    `json:"scrapedNodes,omitempty"`
	Containers     []ContainerStatsSample `json:"containers,omitempty"`
}

// NodeStatsProvider is optionally implemented by ClusterReaders supporting kubelet cAdvisor metrics.
type NodeStatsProvider interface {
	NodeStats(ctx context.Context, nodeNames []string) (*NodeStatsSnapshot, error)
}

// ClusterReader isolates all k8s.io/* access strictly inside kaiscore/pkg/k8s.
type ClusterReader interface {
	Capabilities(ctx context.Context) (*ServerCapabilities, error)
	ResolveGVR(ctx context.Context, kindOrShort string) (GVR, error)
	PreferredGVR(ctx context.Context, candidates ...GVR) (GVR, bool, error)
	Get(ctx context.Context, gvr GVR, ns, name string) (*ResourceDoc, error)
	List(ctx context.Context, gvr GVR, opts ListOptions) ([]ResourceDoc, error)
	Describe(ctx context.Context, gvr GVR, ns, name string) (string, error)
	PodLogs(ctx context.Context, ns, pod, container string, opts LogOptions) (io.ReadCloser, error)
	Metrics(ctx context.Context, ns string) (*MetricsSnapshot, error)
	CanI(ctx context.Context, ns string, gvr GVR, name, verb string) (bool, error)
	DryRunPatch(ctx context.Context, gvr GVR, ns, name string, patch []byte, patchType PatchType) (*PatchPreview, error)
	ApplyPatch(ctx context.Context, gvr GVR, ns, name string, patch []byte, patchType PatchType) (*ResourceDoc, error)
	Close()
}

// Severity ranks findings, incidents, and table highlights.
type Severity string

// Finding severity levels returned by deterministic analyzers.
const (
	SeverityCritical Severity = "critical"
	SeverityWarning  Severity = "warning"
	SeverityInfo     Severity = "info"
)

// Valid reports whether s is a recognized Severity.
func (s Severity) Valid() bool {
	switch s {
	case SeverityCritical, SeverityWarning, SeverityInfo:
		return true
	default:
		return false
	}
}

// AnalyzerStatus records the outcome of an individual deterministic analyzer.
type AnalyzerStatus string

// Analyzer outcome statuses recorded on diagnostic runs.
const (
	AnalyzerPassed      AnalyzerStatus = "passed"
	AnalyzerFindings    AnalyzerStatus = "findings"
	AnalyzerSkippedRBAC AnalyzerStatus = "skipped-rbac"
	AnalyzerSkippedAPI  AnalyzerStatus = "skipped-api"
	AnalyzerError       AnalyzerStatus = "error"
)

// FindingCategory classifies findings into live runtime faults, static posture advisories, or upgrade readiness checks.
type FindingCategory string

// Finding categories assigned by deterministic analyzers.
const (
	FindingCategoryRuntime FindingCategory = "runtime"
	FindingCategoryPosture FindingCategory = "posture"
	FindingCategoryUpgrade FindingCategory = "upgrade"
)

// EffectiveFindingCategory normalizes empty or unknown Finding.Category values to FindingCategoryRuntime.
func EffectiveFindingCategory(f Finding) FindingCategory {
	switch f.Category {
	case FindingCategoryPosture, FindingCategoryUpgrade:
		return f.Category
	default:
		return FindingCategoryRuntime
	}
}

// Finding is a deterministic Turn-0 diagnostic emitted with zero LLM tokens.
type Finding struct {
	ID          string          `json:"id"`
	Analyzer    string          `json:"analyzer"`
	Category    FindingCategory `json:"category,omitempty"`
	Severity    Severity        `json:"severity"`
	Resource    ResourceRef     `json:"resource"`
	Title       string          `json:"title"`
	Message     string          `json:"message"`
	Evidence    string          `json:"evidence,omitempty"`
	Remediation string          `json:"remediation,omitempty"`
	Timestamp   time.Time       `json:"timestamp"`
	ObservedAt  *time.Time      `json:"observedAt,omitempty"`
}

// DashSREOptions configures :dash sre rendering scope and hidden advisory disclosure.
type DashSREOptions struct {
	IncludeAll       bool
	HiddenAdvisories int
}

// AnalyzerSummary summarizes one analyzer execution in a HealthReport.
type AnalyzerSummary struct {
	Name         string         `json:"name"`
	Status       AnalyzerStatus `json:"status"`
	Reason       string         `json:"reason,omitempty"`
	FindingCount int            `json:"findingCount"`
	DurationMs   int64          `json:"durationMs"`
}

// Incident groups cascading findings correlated through BlastRadiusGraph.
type Incident struct {
	ID        string        `json:"id"`
	RootCause ResourceRef   `json:"rootCause"`
	Severity  Severity      `json:"severity"`
	Summary   string        `json:"summary"`
	Affected  []ResourceRef `json:"affected,omitempty"`
	Findings  []Finding     `json:"findings,omitempty"`
}

// HealthReport is the aggregated output of all deterministic Tier-1 analyzers.
type HealthReport struct {
	ClusterContext string            `json:"clusterContext"`
	Namespace      string            `json:"namespace,omitempty"`
	Score          int               `json:"score"`
	GeneratedAt    time.Time         `json:"generatedAt"`
	Analyzers      []AnalyzerSummary `json:"analyzers,omitempty"`
	Findings       []Finding         `json:"findings,omitempty"`
	Incidents      []Incident        `json:"incidents,omitempty"`
}

// Validate checks HealthReport score and finding invariants.
func (h HealthReport) Validate() error {
	if h.Score < 0 || h.Score > 100 {
		return fmt.Errorf("health report score %d out of range [0, 100]", h.Score)
	}
	for i, f := range h.Findings {
		if !f.Severity.Valid() {
			return fmt.Errorf("finding[%d] invalid severity %q", i, f.Severity)
		}
	}
	return nil
}

// GraphNode represents a Kubernetes resource vertex in BlastRadiusGraph.
type GraphNode struct {
	ID            string      `json:"id"`
	Ref           ResourceRef `json:"ref"`
	Status        string      `json:"status,omitempty"`
	Missing       bool        `json:"missing,omitempty"`
	ZeroEndpoints bool        `json:"zeroEndpoints,omitempty"`
}

// GraphEdge connects two resources in BlastRadiusGraph.
type GraphEdge struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Relation string `json:"relation"`
	Broken   bool   `json:"broken,omitempty"`
}

// BlastRadiusView represents a top-down or bottom-up dependency traversal.
type BlastRadiusView struct {
	Root        ResourceRef   `json:"root"`
	Direction   string        `json:"direction"` // top-down | bottom-up
	Nodes       []GraphNode   `json:"nodes,omitempty"`
	Edges       []GraphEdge   `json:"edges,omitempty"`
	Affected    []ResourceRef `json:"affected,omitempty"`
	PDBBlockers []ResourceRef `json:"pdbBlockers,omitempty"`
}

// LogAnomalyCluster groups recurring scrubbed error log signatures.
type LogAnomalyCluster struct {
	Signature  string    `json:"signature"`
	Count      int       `json:"count"`
	Level      string    `json:"level"`
	SampleLine string    `json:"sampleLine"`
	FirstSeen  time.Time `json:"firstSeen,omitempty"`
	LastSeen   time.Time `json:"lastSeen,omitempty"`
}

// LogAnomalyReport aggregates scrubbed streaming log error rates and latency percentiles.
type LogAnomalyReport struct {
	Target          ResourceRef         `json:"target"`
	TotalLines      int                 `json:"totalLines"`
	ErrorLines      int                 `json:"errorLines"`
	ErrorRatePerMin float64             `json:"errorRatePerMin"`
	P50Ms           float64             `json:"p50Ms"`
	P95Ms           float64             `json:"p95Ms"`
	P99Ms           float64             `json:"p99Ms"`
	Clusters        []LogAnomalyCluster `json:"clusters,omitempty"`
	RecentLines     []string            `json:"recentLines,omitempty"`
}

// AppPerformanceReport captures K8s-native deep application performance beyond CPU/Mem.
type AppPerformanceReport struct {
	Target                    ResourceRef     `json:"target"`
	GeneratedAt               time.Time       `json:"generatedAt"`
	CFSThrottlePct            float64         `json:"cfsThrottlePct"`
	CFSDataUnavailable        bool            `json:"cfsDataUnavailable,omitempty"`
	MemoryHeadroomPct         float64         `json:"memoryHeadroomPct"`
	MemoryHeadroomUnavailable bool            `json:"memoryHeadroomUnavailable,omitempty"`
	OOMCount24h               int             `json:"oomCount24h"`
	RestartVelocityPerHr      float64         `json:"restartVelocityPerHr"`
	ExitCodes                 map[int32]int   `json:"exitCodes,omitempty"`
	HPACurrentReplicas        int32           `json:"hpaCurrentReplicas"`
	HPAMaxReplicas            int32           `json:"hpaMaxReplicas"`
	HPASaturationPct          float64         `json:"hpaSaturationPct"`
	PDBDisruptionsAllowed     int32           `json:"pdbDisruptionsAllowed"`
	HasPDB                    bool            `json:"hasPDB"`
	ReadinessFailures         int             `json:"readinessFailures"`
	LivenessFailures          int             `json:"livenessFailures"`
	ReadyEndpoints            int             `json:"readyEndpoints"`
	TotalEndpoints            int             `json:"totalEndpoints"`
	IngressBackendsHealthy    bool            `json:"ingressBackendsHealthy"`
	LogErrorRatePerMin        float64         `json:"logErrorRatePerMin"`
	LatencyP50Ms              float64         `json:"latencyP50Ms"`
	LatencyP95Ms              float64         `json:"latencyP95Ms"`
	LatencyP99Ms              float64         `json:"latencyP99Ms"`
	LogSamples                []string        `json:"logSamples,omitempty"`
	NetworkSignals            *NetworkSignals `json:"networkSignals,omitempty"`
	DegradedSources           []string        `json:"degradedSources,omitempty"`
	Summary                   string          `json:"summary"`
}

// ActionKind categorizes unified inputs dispatched into the centralized Orchestrator.
type ActionKind string

// Input action kinds handled by the orchestrator.
const (
	ActionShortcut        ActionKind = "shortcut"
	ActionChipClick       ActionKind = "chip"
	ActionCLI             ActionKind = "cli"
	ActionNaturalLanguage ActionKind = "natural-language"
	ActionUndo            ActionKind = "undo"
	ActionConfirm         ActionKind = "confirm"
)

// Valid reports whether k is a recognized ActionKind.
func (k ActionKind) Valid() bool {
	switch k {
	case ActionShortcut, ActionChipClick, ActionCLI, ActionNaturalLanguage, ActionUndo, ActionConfirm:
		return true
	default:
		return false
	}
}

// ConfirmationDecision carries an explicit human approval or rejection for a pending patch.
type ConfirmationDecision struct {
	ConfirmationID string `json:"confirmationId"`
	Approved       bool   `json:"approved"`
	Force          bool   `json:"force,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

// PendingConfirmation represents an active, single-use, in-process HITL confirmation request.
type PendingConfirmation struct {
	ID              string      `json:"id"`
	SessionID       string      `json:"sessionId,omitempty"`
	Context         string      `json:"context"`
	Target          ResourceRef `json:"target"`
	ResourceVersion string      `json:"resourceVersion,omitempty"`
	HasPDBBlocker   bool        `json:"hasPDBBlocker,omitempty"`
	PDBWarnings     []string    `json:"pdbWarnings,omitempty"`
	Hint            string      `json:"hint,omitempty"`
	AuditPreviewID  string      `json:"auditPreviewId,omitempty"`
	CreatedAt       time.Time   `json:"createdAt,omitempty"`
}

// RolloutStatus reports bounded post-apply workload rollout readiness state.
type RolloutStatus struct {
	State             string      `json:"state"` // ready | degraded | timed-out | cancelled | not-applicable
	Target            ResourceRef `json:"target"`
	DesiredReplicas   int32       `json:"desiredReplicas,omitempty"`
	UpdatedReplicas   int32       `json:"updatedReplicas,omitempty"`
	ReadyReplicas     int32       `json:"readyReplicas,omitempty"`
	AvailableReplicas int32       `json:"availableReplicas,omitempty"`
	Generation        int64       `json:"generation,omitempty"`
	ObservedGen       int64       `json:"observedGen,omitempty"`
	ElapsedMs         int64       `json:"elapsedMs,omitempty"`
	Message           string      `json:"message,omitempty"`
}

// Action is the single typed input event shared by shortcuts, chips, CLI, and chat.
type Action struct {
	Kind      ActionKind            `json:"kind"`
	Input     string                `json:"input"`
	Namespace string                `json:"namespace,omitempty"`
	Target    *ResourceRef          `json:"target,omitempty"`
	Format    string                `json:"format,omitempty"`
	Deep      bool                  `json:"deep,omitempty"`
	SessionID string                `json:"sessionId,omitempty"`
	Confirm   *ConfirmationDecision `json:"confirm,omitempty"`
}

// Validate checks that Kind is valid and Input (or Confirm for ActionConfirm) is well-formed.
func (a Action) Validate() error {
	if !a.Kind.Valid() {
		return fmt.Errorf("invalid action kind %q", a.Kind)
	}
	if a.Kind == ActionConfirm {
		if a.Confirm == nil {
			return errors.New("confirm action requires confirmation decision")
		}
		if strings.TrimSpace(a.Confirm.ConfirmationID) == "" {
			return errors.New("confirm action requires non-empty confirmation ID")
		}
		if a.Confirm.Force && !a.Confirm.Approved {
			return errors.New("confirm action cannot set force without approved")
		}
		return nil
	}
	if strings.TrimSpace(a.Input) == "" {
		return errors.New("action input must not be empty")
	}
	return nil
}

// TableColumn defines a column header on DynamicTableView.
type TableColumn struct {
	Name  string `json:"name"`
	Key   string `json:"key"`
	Align string `json:"align,omitempty"` // "" | "left" | "right"
}

// ColumnOption describes an available, default, wide, or custom column on a customizable table view.
type ColumnOption struct {
	Name         string `json:"name"`
	Key          string `json:"key"`
	Align        string `json:"align,omitempty"`
	Visible      bool   `json:"visible"`
	Fixed        bool   `json:"fixed,omitempty"`
	NeedsMetrics bool   `json:"needsMetrics,omitempty"`
	CustomSpec   string `json:"customSpec,omitempty"`
}

// SortSpec specifies the active column name/key and sort direction on a DynamicTableView.
type SortSpec struct {
	Column    string `json:"column"`
	Ascending bool   `json:"ascending"`
}

// TableMetadata carries view identity, customization state, sort state, and column options for TUI/CLI controls.
type TableMetadata struct {
	ViewKey      string         `json:"viewKey,omitempty"` // optional fixed-view discriminator: "health" | "upgrade-check" | "dash-sre"
	GVR          GVR            `json:"gvr"`
	Namespace    string         `json:"namespace,omitempty"`
	AllNS        bool           `json:"allNamespaces,omitempty"`
	Customizable bool           `json:"customizable,omitempty"`
	IsAudit      bool           `json:"isAudit,omitempty"`
	HasMetrics   bool           `json:"hasMetrics,omitempty"`
	Wide         bool           `json:"wide,omitempty"`
	Sort         *SortSpec      `json:"sort,omitempty"`
	Available    []ColumnOption `json:"available,omitempty"`
}

// TableRow defines a row rendered in DynamicTableView.
type TableRow struct {
	ID       string       `json:"id"`
	Cells    []string     `json:"cells"`
	Ref      *ResourceRef `json:"ref,omitempty"`
	Severity Severity     `json:"severity,omitempty"`
}

// CockpitKPI represents one compact metric summary card shown at the top of a :dash cockpit.
type CockpitKPI struct {
	Label    string   `json:"label"`
	Value    string   `json:"value"`
	Detail   string   `json:"detail,omitempty"`
	Pct      float64  `json:"pct,omitempty"`
	HasBar   bool     `json:"hasBar,omitempty"`
	Severity Severity `json:"severity,omitempty"`
}

// CockpitSummary carries header KPI cards and banner metadata for the 4 built-in :dash cockpits.
type CockpitSummary struct {
	Kind            string       `json:"kind"` // sre | compute | topo | net
	KPIs            []CockpitKPI `json:"kpis,omitempty"`
	Banner          string       `json:"banner,omitempty"`
	DegradedSources []string     `json:"degradedSources,omitempty"`
}

// EnrichmentResult carries non-blocking System-1 (or offline Tier-0 fallback) view triage and chips.
type EnrichmentResult struct {
	ClusterContext      string       `json:"clusterContext,omitempty"`
	ViewTitle           string       `json:"viewTitle,omitempty"`
	ViewKind            ViewKind     `json:"viewKind"`
	Banner              string       `json:"banner,omitempty"`
	Severity            Severity     `json:"severity,omitempty"`
	EscalateScore       float64      `json:"escalateScore,omitempty"`
	EscalateRecommended bool         `json:"escalateRecommended,omitempty"`
	Chips               []ActionChip `json:"chips,omitempty"`
	RouterMode          string       `json:"routerMode"`
	SourceTier          RoutingTier  `json:"sourceTier"`
	OutboundPayload     string       `json:"outboundPayload,omitempty"`
}

// AuditSummaryRow is a summarized audit.jsonl entry evaluated for rollbackability in the active context.
type AuditSummaryRow struct {
	ID           string      `json:"id"`
	Timestamp    time.Time   `json:"timestamp"`
	Context      string      `json:"context"`
	Action       string      `json:"action"`
	Target       ResourceRef `json:"target"`
	Decision     string      `json:"decision"`
	Model        string      `json:"model,omitempty"`
	Rollbackable bool        `json:"rollbackable"`
	Reason       string      `json:"reason,omitempty"`
}

// ViewSpec is the typed generative view emitted by pkg/orchestrator to CLI and TUI shells.
type ViewSpec struct {
	Kind                ViewKind              `json:"kind"`
	SubMode             ViewSubMode           `json:"subMode,omitempty"`
	Target              *ResourceRef          `json:"target,omitempty"`
	Scope               string                `json:"scope,omitempty"`
	Title               string                `json:"title"`
	Subtitle            string                `json:"subtitle,omitempty"`
	Tier                RoutingTier           `json:"tier"`
	RouterMode          string                `json:"routerMode,omitempty"`
	Columns             []TableColumn         `json:"columns,omitempty"`
	Rows                []TableRow            `json:"rows,omitempty"`
	Performance         *AppPerformanceReport `json:"performance,omitempty"`
	Health              *HealthReport         `json:"health,omitempty"`
	Graph               *BlastRadiusView      `json:"graph,omitempty"`
	LogAnomalies        *LogAnomalyReport     `json:"logAnomalies,omitempty"`
	DiffPreview         *PatchPreview         `json:"diffPreview,omitempty"`
	PendingConfirmation *PendingConfirmation  `json:"pendingConfirmation,omitempty"`
	Rollout             *RolloutStatus        `json:"rollout,omitempty"`
	Cockpit             *CockpitSummary       `json:"cockpit,omitempty"`
	Narrative           string                `json:"narrative,omitempty"`
	Chips               []ActionChip          `json:"chips,omitempty"`
	AuditID             string                `json:"auditId,omitempty"`
	ConfirmOutcome      string                `json:"confirmOutcome,omitempty"`
	Warnings            []string              `json:"warnings,omitempty"`
	TableMeta           *TableMetadata        `json:"tableMeta,omitempty"`
	AutoSwitchCanvas    bool                  `json:"autoSwitchCanvas,omitempty"`
	SessionID           string                `json:"sessionId,omitempty"`
}

// Validate checks ViewSpec invariants, including valid SubMode, bounded [1..4] ActionChips, and Cockpit KPIs.
func (v ViewSpec) Validate() error {
	if !v.Kind.Valid() {
		return fmt.Errorf("invalid view kind %q", v.Kind)
	}
	if !v.SubMode.Valid() {
		return fmt.Errorf("invalid view sub-mode %q", v.SubMode)
	}
	if strings.TrimSpace(v.Title) == "" {
		return errors.New("view spec title must not be empty")
	}
	if !v.Tier.Valid() {
		return fmt.Errorf("invalid routing tier %q", v.Tier)
	}
	if len(v.Chips) > 4 {
		return fmt.Errorf("view spec has %d action chips, maximum is 4", len(v.Chips))
	}
	for i, c := range v.Chips {
		if err := c.Validate(); err != nil {
			return fmt.Errorf("chip[%d]: %w", i, err)
		}
	}
	if v.Cockpit != nil && len(v.Cockpit.KPIs) > 4 {
		return fmt.Errorf("cockpit has %d KPIs, maximum is 4", len(v.Cockpit.KPIs))
	}
	return nil
}

// WorkspaceState is the single shared state synchronized across Tier 0, Tier 1, and Tier 2.
type WorkspaceState struct {
	ClusterContext       string       `json:"clusterContext"`
	Namespace            string       `json:"namespace"`
	PolicyMode           PolicyMode   `json:"policyMode"`
	ActiveResource       *ResourceRef `json:"activeResource,omitempty"`
	ActiveView           ViewKind     `json:"activeView"`
	ViewStack            []ViewKind   `json:"viewStack,omitempty"`
	LastPayload          string       `json:"lastPayload,omitempty"`
	SessionID            string       `json:"sessionId,omitempty"`
	ServerVersion        string       `json:"serverVersion,omitempty"`
	ActiveKopilotProfile string       `json:"activeKopilotProfile,omitempty"`
	ActiveKopilotModel   string       `json:"activeKopilotModel,omitempty"`
	ActiveRouterModel    string       `json:"activeRouterModel,omitempty"`
}

const maxViewStackDepth = 50

// PushView transitions ActiveView to next and records the previous view on ViewStack.
// ViewStack retains at most 50 entries using FIFO oldest-entry eviction.
func (w *WorkspaceState) PushView(next ViewKind) {
	if !next.Valid() {
		return
	}
	if w.ActiveView.Valid() && w.ActiveView != next {
		w.ViewStack = append(w.ViewStack, w.ActiveView)
		if len(w.ViewStack) > maxViewStackDepth {
			w.ViewStack = append([]ViewKind(nil), w.ViewStack[len(w.ViewStack)-maxViewStackDepth:]...)
		}
	}
	w.ActiveView = next
}

// PopView restores the most recent view from ViewStack.
func (w *WorkspaceState) PopView() (ViewKind, bool) {
	if len(w.ViewStack) == 0 {
		return "", false
	}
	last := w.ViewStack[len(w.ViewStack)-1]
	w.ViewStack = w.ViewStack[:len(w.ViewStack)-1]
	w.ActiveView = last
	return last, true
}

// DecisionRequest is sent to System 1 (gemini-decision-1 or fallback) over redacted WorkspaceState.
type DecisionRequest struct {
	Query             string         `json:"query"`
	Workspace         WorkspaceState `json:"workspace"`
	AvailableTools    []string       `json:"availableTools,omitempty"`
	CandidateChips    []ActionChip   `json:"candidateChips,omitempty"`
	EscalateThreshold float64        `json:"escalateThreshold,omitempty"`
}

// DecisionResult carries calibrated Binary/Choice/Score routing decisions from System 1.
type DecisionResult struct {
	ViewKind        ViewKind     `json:"viewKind"`
	ViewConfidence  float64      `json:"viewConfidence"`
	Tools           []string     `json:"tools,omitempty"`
	EscalateSystem2 bool         `json:"escalateSystem2"`
	EscalateScore   float64      `json:"escalateScore"`
	MutationIntent  bool         `json:"mutationIntent"`
	Chips           []ActionChip `json:"chips,omitempty"`
	RouterMode      string       `json:"routerMode"`
	LatencyMs       int64        `json:"latencyMs"`
	OutboundPayload string       `json:"outboundPayload,omitempty"`
}

// DecisionRouter abstracts System 1 (gemini-decision-1 Decisions API + local/deterministic fallback).
type DecisionRouter interface {
	Route(ctx context.Context, req DecisionRequest) (*DecisionResult, error)
	Mode() string
}

// StreamDelta streams incremental System 2 reasoning, tool execution, rollout status, and answer chunks.
type StreamDelta struct {
	Thought  string `json:"thought,omitempty"`
	Text     string `json:"text,omitempty"`
	ToolName string `json:"toolName,omitempty"`
	ToolArgs string `json:"toolArgs,omitempty"`
	ToolDone bool   `json:"toolDone,omitempty"`
	Status   string `json:"status,omitempty"`
	Done     bool   `json:"done,omitempty"`
}

// DeepAnalysisRequest seeds System 2 with redacted Turn-0 deterministic evidence.
type DeepAnalysisRequest struct {
	Query            string                `json:"query"`
	Workspace        WorkspaceState        `json:"workspace"`
	Turn0Health      *HealthReport         `json:"turn0Health,omitempty"`
	Turn0Perf        *AppPerformanceReport `json:"turn0Perf,omitempty"`
	Turn0Graph       *BlastRadiusView      `json:"turn0Graph,omitempty"`
	AllowDeepContext bool                  `json:"allowDeepContext,omitempty"`
}

// Domain-level Kubernetes API error sentinels mapped by pkg/k8s so downstream packages
// classify 409/403/404 failures via errors.Is without importing k8s.io packages.
var (
	ErrConflict  = errors.New("kubernetes resource conflict")
	ErrForbidden = errors.New("kubernetes access forbidden")
	ErrNotFound  = errors.New("kubernetes resource not found")
)

// ErrDecisionUnavailable signals that System 1 routing is offline, unconfigured, or
// blocked by --airgapped, so callers must proceed directly to System 2.
var ErrDecisionUnavailable = errors.New("system1 decision router unavailable")

// ContextInfo exposes non-sensitive metadata for a pre-configured local kubeconfig context.
// Cluster is the kubeconfig cluster alias only; server URLs and credentials are never exposed.
type ContextInfo struct {
	Name    string `json:"name"`
	Cluster string `json:"cluster,omitempty"`
	Active  bool   `json:"active"`
}

// ContextManager is the single concurrency-safe owner of the active kube context and its
// ClusterReader. Switching is restricted to contexts already configured in local kubeconfig.
type ContextManager interface {
	CurrentContext() string
	CurrentReader() (ClusterReader, error)
	// Current atomically returns the active context name and reader under one lock.
	Current() (string, ClusterReader, error)
	ListContexts() ([]ContextInfo, error)
	SwitchContext(name string) (ClusterReader, error)
	Close()
}

// ContextEpochProvider optionally reports a monotonically increasing epoch that
// increments on every kube context switch (including A -> B -> A round-trips).
type ContextEpochProvider interface {
	ContextEpoch() uint64
}

// DeepAnalysisResult captures the completed System 2 SRE analysis and audit metadata.
type DeepAnalysisResult struct {
	Thoughts            string               `json:"thoughts,omitempty"`
	Narrative           string               `json:"narrative"`
	Provider            string               `json:"provider"`
	Model               string               `json:"model"`
	UsedSkills          []string             `json:"usedSkills,omitempty"`
	LoadedSkills        []string             `json:"loadedSkills,omitempty"`
	ToolCalls           []string             `json:"toolCalls,omitempty"`
	SuggestedChips      []ActionChip         `json:"suggestedChips,omitempty"`
	OutboundPayload     string               `json:"outboundPayload,omitempty"`
	AuditID             string               `json:"auditId,omitempty"`
	CapturedView        *ViewSpec            `json:"capturedView,omitempty"`
	AutoSwitchCanvas    bool                 `json:"autoSwitchCanvas,omitempty"`
	ActiveContext       string               `json:"activeContext,omitempty"`
	ActivePolicy        PolicyMode           `json:"activePolicy,omitempty"`
	Warnings            []string             `json:"warnings,omitempty"`
	PendingConfirmation *PendingConfirmation `json:"pendingConfirmation,omitempty"`
	Rollout             *RolloutStatus       `json:"rollout,omitempty"`
	ConfirmOutcome      string               `json:"confirmOutcome,omitempty"`
}

// ModelHealth summarizes reachability and airgap policy compliance for a configured profile.
type ModelHealth struct {
	Profile          string `json:"profile"`
	Provider         string `json:"provider"`
	Model            string `json:"model"`
	Endpoint         string `json:"endpoint"`
	Healthy          bool   `json:"healthy"`
	AirgappedAllowed bool   `json:"airgappedAllowed"`
	LatencyMs        int64  `json:"latencyMs"`
	Message          string `json:"message,omitempty"`
}

// DoctorStatus classifies one pre-flight diagnostic check result.
type DoctorStatus string

// Diagnostic check outcome statuses emitted by kais doctor / kais-cli doctor.
const (
	DoctorStatusPass DoctorStatus = "pass"
	DoctorStatusWarn DoctorStatus = "warn"
	DoctorStatusFail DoctorStatus = "fail"
	DoctorStatusSkip DoctorStatus = "skip"
)

// DoctorCheck records one bounded read-only pre-flight diagnostic check.
type DoctorCheck struct {
	Name    string       `json:"name"`
	Status  DoctorStatus `json:"status"`
	Summary string       `json:"summary"`
	Hint    string       `json:"hint,omitempty"`
}

// DoctorReport aggregates all pre-flight diagnostic checks from `kais doctor` and `kais-cli doctor`.
type DoctorReport struct {
	GeneratedAt time.Time     `json:"generatedAt"`
	Checks      []DoctorCheck `json:"checks"`
}

// HasFailures reports whether any diagnostic check failed.
func (r DoctorReport) HasFailures() bool {
	for _, c := range r.Checks {
		if c.Status == DoctorStatusFail {
			return true
		}
	}
	return false
}

// DeepAgent abstracts System 2 deep reasoning (implemented inside kaiscore/pkg/agent via ADK-Go v2).
type DeepAgent interface {
	Analyze(ctx context.Context, req DeepAnalysisRequest, onDelta func(StreamDelta)) (*DeepAnalysisResult, error)
	CheckModels(ctx context.Context) ([]ModelHealth, error)
	LastOutboundPayload() string
}

// ConfirmationAgent optionally supports resuming or invalidating in-process HITL confirmations.
type ConfirmationAgent interface {
	ConfirmPending(ctx context.Context, sessionID string, decision ConfirmationDecision, onDelta func(StreamDelta)) (*DeepAnalysisResult, error)
	InvalidatePending(reason string) bool
	InvalidatePendingIfStale(liveContext string, liveEpoch uint64, reason string) bool
}

// Model role identifiers used across ModelProfileInfo and live model switching.
const (
	ModelRoleKopilot = "kopilot"
	ModelRoleRouter  = "router"
)

// ModelProfileInfo describes a configured AI profile without exposing credentials or URL secrets.
type ModelProfileInfo struct {
	Profile          string `json:"profile"`
	Role             string `json:"role"`
	Provider         string `json:"provider"`
	Model            string `json:"model"`
	Endpoint         string `json:"endpoint,omitempty"`
	Active           bool   `json:"active"`
	Ready            bool   `json:"ready"`
	AirgappedAllowed bool   `json:"airgappedAllowed"`
	Status           string `json:"status"`
}

// ModelManager owns the live System 1 DecisionRouter and System 2 DeepAgent runtimes.
type ModelManager interface {
	ListModels() []ModelProfileInfo
	ActiveKopilot() (profile, model, status string)
	ActiveRouter() (profile, model, status string)
	SwitchKopilot(ctx context.Context, profileName string) error
	SwitchRouter(profileName string) error
	DeepAgent() DeepAgent
	DecisionRouter() DecisionRouter
	Close() error
}

// MaxDiscoveredPaletteResources bounds in-memory server-discovered resources exposed to TUI palette.
const MaxDiscoveredPaletteResources = 512

// DiscoveredResource carries sanitized, read-only server API resource metadata for ":" completion.
type DiscoveredResource struct {
	GVR        GVR      `json:"gvr"`
	Kind       string   `json:"kind"`
	Singular   string   `json:"singular,omitempty"`
	ShortNames []string `json:"shortNames,omitempty"`
	Namespaced bool     `json:"namespaced"`
}

// DiscoveredResourceProvider is optionally implemented by ClusterReaders that cache server discovery.
// Implementations MUST read strictly from already-loaded in-memory state with zero network I/O.
type DiscoveredResourceProvider interface {
	DiscoveredResources() []DiscoveredResource
}

// PaletteCache holds strictly in-memory snapshots used by TUI command-palette completion.
type PaletteCache struct {
	Contexts        []string             `json:"contexts,omitempty"`
	KopilotProfiles []string             `json:"kopilotProfiles,omitempty"`
	RouterProfiles  []string             `json:"routerProfiles,omitempty"`
	Resources       []DiscoveredResource `json:"resources,omitempty"`
}

// PaletteCacheProvider optionally supplies cached context and profile names without network calls.
type PaletteCacheProvider interface {
	CachedPaletteData() PaletteCache
}

// NetworkSignalsQuery scopes kernel eBPF / Dataplane V2 metric collection to target nodes or pods.
type NetworkSignalsQuery struct {
	Namespace string   `json:"namespace,omitempty"`
	NodeNames []string `json:"nodeNames,omitempty"`
	PodNames  []string `json:"podNames,omitempty"`
}

// DropReasonCount summarizes dropped packet/flow totals and rates for one kernel drop reason.
type DropReasonCount struct {
	Reason    string  `json:"reason"`
	Direction string  `json:"direction,omitempty"`
	RatePerS  float64 `json:"ratePerSec,omitempty"`
	Total     uint64  `json:"total"`
}

// NetworkSignals carries Dataplane V2 / Cilium eBPF kernel telemetry with explicit L7 availability flags.
type NetworkSignals struct {
	Available         bool              `json:"available"`
	Source            string            `json:"source,omitempty"`
	EgressFlowsPerS   float64           `json:"egressFlowsPerSec,omitempty"`
	IngressFlowsPerS  float64           `json:"ingressFlowsPerSec,omitempty"`
	DropRatePerS      float64           `json:"dropRatePerSec,omitempty"`
	TCPRSTRatePerS    float64           `json:"tcpRstRatePerSec,omitempty"`
	ICMPRatePerS      float64           `json:"icmpRatePerSec,omitempty"`
	ConntrackUsagePct float64           `json:"conntrackUsagePct,omitempty"`
	BPFMapPressurePct float64           `json:"bpfMapPressurePct,omitempty"`
	TopDropReasons    []DropReasonCount `json:"topDropReasons,omitempty"`
	DNSAvailable      bool              `json:"dnsAvailable"`
	DNSErrorRatePerS  float64           `json:"dnsErrorRatePerSec,omitempty"`
	HTTPL7Available   bool              `json:"httpL7Available"`
	HTTP5xxRatePerS   float64           `json:"http5xxRatePerSec,omitempty"`
	HTTPP95Ms         float64           `json:"httpP95Ms,omitempty"`
	HealthyAnetdPods  int               `json:"healthyAnetdPods,omitempty"`
	TotalAnetdPods    int               `json:"totalAnetdPods,omitempty"`
	ScrapedNodes      int               `json:"scrapedNodes,omitempty"`
	DegradedReason    string            `json:"degradedReason,omitempty"`
}

// NetworkTelemetryProvider is optionally implemented by ClusterReaders supporting node-scoped DPv2 metrics.
type NetworkTelemetryProvider interface {
	NetworkSignals(ctx context.Context, q NetworkSignalsQuery) (*NetworkSignals, error)
}

// FlowQuery filters bounded live Hubble flow retrieval.
type FlowQuery struct {
	Namespace string `json:"namespace,omitempty"`
	Workload  string `json:"workload,omitempty"`
	Pod       string `json:"pod,omitempty"`
	Verdict   string `json:"verdict,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

// NetworkFlow summarizes one sanitized eBPF / Hubble network flow verdict without packet payloads or query strings.
type NetworkFlow struct {
	Timestamp   time.Time `json:"timestamp"`
	Verdict     string    `json:"verdict"`
	Direction   string    `json:"direction"`
	Source      string    `json:"source"`
	Destination string    `json:"destination"`
	Protocol    string    `json:"protocol"`
	Port        int       `json:"port,omitempty"`
	L7Summary   string    `json:"l7Summary,omitempty"`
	DropReason  string    `json:"dropReason,omitempty"`
}

// FlowSnapshot captures bounded, scrubbed runtime flows alongside L7 DNS/HTTP capability flags.
type FlowSnapshot struct {
	Available       bool          `json:"available"`
	Source          string        `json:"source,omitempty"`
	DNSAvailable    bool          `json:"dnsAvailable"`
	HTTPL7Available bool          `json:"httpL7Available"`
	Flows           []NetworkFlow `json:"flows,omitempty"`
	DegradedReason  string        `json:"degradedReason,omitempty"`
}

// NetworkFlowProvider is optionally implemented by ClusterReaders or adapters providing live Hubble flows.
type NetworkFlowProvider interface {
	GetFlows(ctx context.Context, q FlowQuery) (*FlowSnapshot, error)
}

// HubbleProbeProvider optionally performs non-blocking Hubble Relay reachability checks outside Capabilities().
type HubbleProbeProvider interface {
	DetectHubbleRelay(ctx context.Context) (bool, error)
}

// AirgapConfigurable optionally propagates --airgapped runtime policy to ClusterReader and ContextManager.
type AirgapConfigurable interface {
	SetAirgapped(airgapped bool)
}

// SkillInfo describes a loaded Kopilot SKILL.md runbook for offline inspection.
type SkillInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Source      string `json:"source"` // "builtin", "devknowledge", "user", "user (overrides builtin)"
	Overrides   bool   `json:"overrides,omitempty"`
}

// SessionInfo summarizes a persisted Kopilot JSONL session without loading full event payloads.
type SessionInfo struct {
	ID         string    `json:"id"`
	UpdatedAt  time.Time `json:"updatedAt"`
	EventCount int       `json:"eventCount"`
	Preview    string    `json:"preview,omitempty"`
	Active     bool      `json:"active,omitempty"`
}

// SessionMessage carries one scrubbed display message hydrated from a persisted Kopilot session.
type SessionMessage struct {
	Role      string    `json:"role"` // "user", "assistant", or "summary"
	Content   string    `json:"content"`
	Tools     []string  `json:"tools,omitempty"`
	Timestamp time.Time `json:"timestamp,omitempty"`
}

// SkillCatalogProvider optionally supplies loaded Kopilot skills without importing pkg/agent.
type SkillCatalogProvider interface {
	ListSkills() []SkillInfo
}

// SessionCatalogProvider optionally supplies persisted Kopilot session listings and scrubbed history
// without importing pkg/agent.
type SessionCatalogProvider interface {
	ListSessions(ctx context.Context, activeSessionID string) ([]SessionInfo, error)
	LoadSessionHistory(ctx context.Context, sessionID string, maxMessages int) ([]SessionMessage, error)
}

var (
	reValidSessionID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@-]{0,127}$`)
	reSafeShellArg   = regexp.MustCompile(`^[A-Za-z0-9._/:@=-]+$`)
)

// ValidateSessionID enforces a strict allowlist (^[A-Za-z0-9][A-Za-z0-9._:@-]{0,127}$)
// and forbids ".." to prevent path traversal, control-character injection, and invalid filenames.
func ValidateSessionID(id string) error {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return errors.New("session ID must not be empty")
	}
	if trimmed != id {
		return fmt.Errorf("session ID %q must not contain leading or trailing whitespace", id)
	}
	if strings.Contains(id, "..") {
		return fmt.Errorf("session ID %q must not contain \"..\"", id)
	}
	if !reValidSessionID.MatchString(id) {
		return fmt.Errorf("invalid session ID %q: must start with an alphanumeric character, use only [A-Za-z0-9._:@-], and be at most 128 characters", id)
	}
	return nil
}

// SanitizeSessionIDSegment converts an arbitrary cluster/context name into a ValidateSessionID-safe
// segment bounded to maxLen bytes (default 64 when <= 0).
func SanitizeSessionIDSegment(raw string, maxLen int) string {
	if maxLen <= 0 {
		maxLen = 64
	}
	var b strings.Builder
	b.Grow(min(len(raw), maxLen))
	prevDot := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		valid := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == ':' || c == '@' || c == '-'
		if !valid {
			c = '-'
		}
		if c == '.' && prevDot {
			c = '-'
		}
		isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if b.Len() == 0 && !isAlnum {
			continue
		}
		if b.Len() >= maxLen {
			break
		}
		b.WriteByte(c)
		prevDot = c == '.'
	}
	out := strings.TrimRight(b.String(), ".-_")
	if out == "" {
		return "default"
	}
	return out
}

// ResumeCommandOptions describes non-default CLI/TUI flags preserved in a copy-pasteable resume command.
type ResumeCommandOptions struct {
	Binary        string // "kais" or "kais-cli"
	Subcommand    string // "" for kais; "ask" for kais-cli
	SessionID     string
	Context       string
	Namespace     string
	AllNamespaces bool
	Kubeconfig    string
	ConfigDir     string
	ReadOnly      bool
	Airgapped     bool
	QueryHint     string // optional trailing double-quoted hint (e.g. "<follow-up>") for kais-cli ask
}

// FormatSessionResumeCommand builds a safely shell-quoted, single-line copy-pasteable resume command
// preserving only non-default invocation flags and stripping control/newline characters.
func FormatSessionResumeCommand(opts ResumeCommandOptions) string {
	bin := stripControlChars(strings.TrimSpace(opts.Binary))
	if bin == "" {
		bin = "kais"
	}
	sid := stripControlChars(strings.TrimSpace(opts.SessionID))
	if sid == "" {
		return ""
	}

	parts := []string{bin}
	if v := stripControlChars(strings.TrimSpace(opts.Kubeconfig)); v != "" {
		parts = append(parts, "--kubeconfig", shellQuoteArg(v))
	}
	if v := stripControlChars(strings.TrimSpace(opts.Context)); v != "" {
		parts = append(parts, "--context", shellQuoteArg(v))
	}
	if opts.AllNamespaces {
		parts = append(parts, "-A")
	} else if v := stripControlChars(strings.TrimSpace(opts.Namespace)); v != "" {
		parts = append(parts, "-n", shellQuoteArg(v))
	}
	if v := stripControlChars(strings.TrimSpace(opts.ConfigDir)); v != "" {
		parts = append(parts, "--config", shellQuoteArg(v))
	}
	if opts.ReadOnly {
		parts = append(parts, "--readonly")
	}
	if opts.Airgapped {
		parts = append(parts, "--airgapped")
	}
	if sub := stripControlChars(strings.TrimSpace(opts.Subcommand)); sub != "" {
		parts = append(parts, sub)
	}
	parts = append(parts, "--session", shellQuoteArg(sid))
	if hint := stripControlChars(strings.TrimSpace(opts.QueryHint)); hint != "" {
		escaped := strings.ReplaceAll(hint, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		parts = append(parts, `"`+escaped+`"`)
	}
	return strings.Join(parts, " ")
}

func stripControlChars(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

func shellQuoteArg(s string) string {
	if s == "" {
		return "''"
	}
	if reSafeShellArg.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
