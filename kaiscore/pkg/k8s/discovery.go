// Package k8s isolates all k8s.io/client-go and k8s.io/api imports behind the
// pure-domain engine.ClusterReader interface (Architectural Firewall Rule 2).
package k8s

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/version"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

const (
	maxDiscoveryKindRunes   = 128
	defaultDiscoveryTimeout = 10 * time.Second
)

var (
	reANSIDiscovery      = regexp.MustCompile(`\x1b(?:\][^\x07\x1b]*(?:\x07|\x1b\\|$)|[PX^_][^\x1b]*(?:\x1b\\|$)|\[[0-9;?]*[ -/]*[@-~]|[@-Z\\-_])|\x{009b}[0-9;?]*[ -/]*[@-~]|\x{009d}[^\x07\x1b\x{009c}]*(?:\x07|\x1b\\|\x{009c}|$)`)
	reValidDiscoverToken = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
)

// DiscoverySource abstracts Kubernetes API discovery without pulling kube-openapi bloat into binaries.
type DiscoverySource interface {
	ServerVersion() (*version.Info, error)
	ServerPreferredResources() ([]*metav1.APIResourceList, error)
	ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error)
}

// ContextDiscoverySource is optionally implemented by DiscoverySource backends (such as restHelper)
// to honor caller context deadlines and perform Kubernetes Aggregated Discovery (apidiscovery.k8s.io/v2).
type ContextDiscoverySource interface {
	ServerVersionContext(ctx context.Context) (*version.Info, error)
	ServerGroupsAndResourcesContext(ctx context.Context) ([]*metav1.APIGroup, []*metav1.APIResourceList, error)
}

// DiscoveryRegistry caches live server API capabilities and resolves GVR preferences.
type DiscoveryRegistry struct {
	disc DiscoverySource

	mu         sync.RWMutex
	loaded     bool
	caps       *engine.ServerCapabilities
	available  map[engine.GVR]bool
	verbs      map[engine.GVR]metav1.Verbs
	namespaced map[engine.GVR]bool
	aliases    map[string]engine.GVR
	discovered []engine.DiscoveredResource
}

// NewDiscoveryRegistry creates a DiscoveryRegistry backed by disc (may be nil for alias-only offline fallback).
func NewDiscoveryRegistry(disc DiscoverySource) *DiscoveryRegistry {
	return &DiscoveryRegistry{
		disc:       disc,
		available:  make(map[engine.GVR]bool),
		verbs:      make(map[engine.GVR]metav1.Verbs),
		namespaced: make(map[engine.GVR]bool),
		aliases:    defaultAliasMap(),
	}
}

func defaultAliasMap() map[string]engine.GVR {
	return map[string]engine.GVR{
		"po":                                 engine.GVRPods,
		"pod":                                engine.GVRPods,
		"pods":                               engine.GVRPods,
		"no":                                 engine.GVRNodes,
		"node":                               engine.GVRNodes,
		"nodes":                              engine.GVRNodes,
		"svc":                                engine.GVRServices,
		"service":                            engine.GVRServices,
		"services":                           engine.GVRServices,
		"ep":                                 engine.GVREndpoints,
		"endpoint":                           engine.GVREndpoints,
		"endpoints":                          engine.GVREndpoints,
		"eps":                                engine.GVREndpointSlices,
		"endpointslice":                      engine.GVREndpointSlices,
		"endpointslices":                     engine.GVREndpointSlices,
		"ev":                                 engine.GVREvents,
		"event":                              engine.GVREvents,
		"events":                             engine.GVREvents,
		"cm":                                 engine.GVRConfigMaps,
		"configmap":                          engine.GVRConfigMaps,
		"configmaps":                         engine.GVRConfigMaps,
		"sec":                                engine.GVRSecrets,
		"secret":                             engine.GVRSecrets,
		"secrets":                            engine.GVRSecrets,
		"ns":                                 engine.GVRNamespaces,
		"namespace":                          engine.GVRNamespaces,
		"namespaces":                         engine.GVRNamespaces,
		"pvc":                                engine.GVRPersistentVolumeClaims,
		"persistentvolumeclaim":              engine.GVRPersistentVolumeClaims,
		"persistentvolumeclaims":             engine.GVRPersistentVolumeClaims,
		"pv":                                 engine.GVRPersistentVolumes,
		"persistentvolume":                   engine.GVRPersistentVolumes,
		"persistentvolumes":                  engine.GVRPersistentVolumes,
		"deploy":                             engine.GVRDeployments,
		"deployment":                         engine.GVRDeployments,
		"deployments":                        engine.GVRDeployments,
		"sts":                                engine.GVRStatefulSets,
		"statefulset":                        engine.GVRStatefulSets,
		"statefulsets":                       engine.GVRStatefulSets,
		"ds":                                 engine.GVRDaemonSets,
		"daemonset":                          engine.GVRDaemonSets,
		"daemonsets":                         engine.GVRDaemonSets,
		"rs":                                 engine.GVRReplicaSets,
		"replicaset":                         engine.GVRReplicaSets,
		"replicasets":                        engine.GVRReplicaSets,
		"job":                                engine.GVRJobs,
		"jobs":                               engine.GVRJobs,
		"cj":                                 engine.GVRCronJobs,
		"cronjob":                            engine.GVRCronJobs,
		"cronjobs":                           engine.GVRCronJobs,
		"ing":                                engine.GVRIngresses,
		"ingress":                            engine.GVRIngresses,
		"ingresses":                          engine.GVRIngresses,
		"netpol":                             engine.GVRNetworkPolicies,
		"networkpolicy":                      engine.GVRNetworkPolicies,
		"networkpolicies":                    engine.GVRNetworkPolicies,
		"hpa":                                engine.GVRHorizontalPodAutoscalers,
		"horizontalpodautoscaler":            engine.GVRHorizontalPodAutoscalers,
		"horizontalpodautoscalers":           engine.GVRHorizontalPodAutoscalers,
		"pdb":                                engine.GVRPodDisruptionBudgets,
		"poddisruptionbudget":                engine.GVRPodDisruptionBudgets,
		"poddisruptionbudgets":               engine.GVRPodDisruptionBudgets,
		"crd":                                engine.GVRCustomResourceDefs,
		"crds":                               engine.GVRCustomResourceDefs,
		"customresourcedefinition":           engine.GVRCustomResourceDefs,
		"customresourcedefinitions":          engine.GVRCustomResourceDefs,
		"gtw":                                engine.GVRGateways,
		"gateway":                            engine.GVRGateways,
		"gateways":                           engine.GVRGateways,
		"gateways.gateway.networking.k8s.io": engine.GVRGateways,
		"gc":                                 engine.GVRGatewayClasses,
		"gatewayclass":                       engine.GVRGatewayClasses,
		"gatewayclasses":                     engine.GVRGatewayClasses,
		"gatewayclasses.gateway.networking.k8s.io": engine.GVRGatewayClasses,
		"httproute":                            engine.GVRHTTPRoutes,
		"httproutes":                           engine.GVRHTTPRoutes,
		"httproutes.gateway.networking.k8s.io": engine.GVRHTTPRoutes,
		"grpcroute":                            engine.GVRGRPCRoutes,
		"grpcroutes":                           engine.GVRGRPCRoutes,
		"grpcroutes.gateway.networking.k8s.io": engine.GVRGRPCRoutes,
		"refgrant":                             engine.GVRReferenceGrants,
		"referencegrant":                       engine.GVRReferenceGrants,
		"referencegrants":                      engine.GVRReferenceGrants,
		"referencegrants.gateway.networking.k8s.io": engine.GVRReferenceGrants,
		"fqdnnp":                                engine.GVRFQDNNetworkPolicies,
		"fqdnnetworkpolicy":                     engine.GVRFQDNNetworkPolicies,
		"fqdnnetworkpolicies":                   engine.GVRFQDNNetworkPolicies,
		"fqdnnetworkpolicies.networking.gke.io": engine.GVRFQDNNetworkPolicies,
		"netlog":                                engine.GVRNetworkLoggings,
		"networklogging":                        engine.GVRNetworkLoggings,
		"networkloggings":                       engine.GVRNetworkLoggings,
		"networkloggings.networking.gke.io":     engine.GVRNetworkLoggings,
		"sneg":                                  engine.GVRServiceNetworkEndpointGroups,
		"servicenetworkendpointgroup":           engine.GVRServiceNetworkEndpointGroups,
		"servicenetworkendpointgroups":          engine.GVRServiceNetworkEndpointGroups,
		"servicenetworkendpointgroups.networking.gke.io": engine.GVRServiceNetworkEndpointGroups,
		"rclaim":                         engine.GVRResourceClaims,
		"resourceclaim":                  engine.GVRResourceClaims,
		"resourceclaims":                 engine.GVRResourceClaims,
		"resourceclaims.resource.k8s.io": engine.GVRResourceClaims,
		"rslice":                         engine.GVRResourceSlices,
		"resourceslice":                  engine.GVRResourceSlices,
		"resourceslices":                 engine.GVRResourceSlices,
		"resourceslices.resource.k8s.io": engine.GVRResourceSlices,
		"dclass":                         engine.GVRDeviceClasses,
		"deviceclass":                    engine.GVRDeviceClasses,
		"deviceclasses":                  engine.GVRDeviceClasses,
		"deviceclasses.resource.k8s.io":  engine.GVRDeviceClasses,
		"cq":                             engine.GVRClusterQueues,
		"clusterqueue":                   engine.GVRClusterQueues,
		"clusterqueues":                  engine.GVRClusterQueues,
		"clusterqueues.kueue.x-k8s.io":   engine.GVRClusterQueues,
		"lq":                             engine.GVRLocalQueues,
		"localqueue":                     engine.GVRLocalQueues,
		"localqueues":                    engine.GVRLocalQueues,
		"localqueues.kueue.x-k8s.io":     engine.GVRLocalQueues,
		"wl":                             engine.GVRKueueWorkloads,
		"workload":                       engine.GVRKueueWorkloads,
		"workloads":                      engine.GVRKueueWorkloads,
		"workloads.kueue.x-k8s.io":       engine.GVRKueueWorkloads,
		"provreq":                        engine.GVRProvisioningRequests,
		"provisioningrequest":            engine.GVRProvisioningRequests,
		"provisioningrequests":           engine.GVRProvisioningRequests,
		"provisioningrequests.autoscaling.x-k8s.io": engine.GVRProvisioningRequests,
		"jobset":                  engine.GVRJobSets,
		"jobsets":                 engine.GVRJobSets,
		"jobsets.jobset.x-k8s.io": engine.GVRJobSets,
		"lws":                     engine.GVRLeaderWorkerSets,
		"leaderworkerset":         engine.GVRLeaderWorkerSets,
		"leaderworkersets":        engine.GVRLeaderWorkerSets,
		"leaderworkersets.leaderworkerset.x-k8s.io": engine.GVRLeaderWorkerSets,
		"infpool":        engine.GVRInferencePools,
		"inferencepool":  engine.GVRInferencePools,
		"inferencepools": engine.GVRInferencePools,
		"inferencepools.inference.networking.k8s.io":   engine.GVRInferencePools,
		"inferencepools.inference.networking.x-k8s.io": engine.GVRInferencePoolsV1Alpha2,
		"infmodel":        engine.GVRInferenceModelsV1Alpha2,
		"inferencemodel":  engine.GVRInferenceModelsV1Alpha2,
		"inferencemodels": engine.GVRInferenceModelsV1Alpha2,
		"inferencemodels.inference.networking.x-k8s.io": engine.GVRInferenceModelsV1Alpha2,
	}
}

func (r *DiscoveryRegistry) ensureLoaded(ctx context.Context) error {
	r.mu.RLock()
	if r.loaded {
		r.mu.RUnlock()
		return nil
	}
	r.mu.RUnlock()

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.loaded {
		return nil
	}

	if ctx == nil {
		ctx = context.Background()
	}
	discCtx, cancel := context.WithTimeout(ctx, defaultDiscoveryTimeout)
	defer cancel()

	caps := &engine.ServerCapabilities{ServerSideDryRun: true}
	var (
		svErr           error
		listErr         error
		discoveredCount int
	)
	if r.disc != nil {
		var (
			sv    *version.Info
			lists []*metav1.APIResourceList
		)
		if cd, ok := r.disc.(ContextDiscoverySource); ok {
			sv, svErr = cd.ServerVersionContext(discCtx)
			_, lists, listErr = cd.ServerGroupsAndResourcesContext(discCtx)
		} else {
			sv, svErr = r.disc.ServerVersion()
			_, lists, listErr = r.disc.ServerGroupsAndResources()
			if len(lists) == 0 {
				var prefErr error
				lists, prefErr = r.disc.ServerPreferredResources()
				if len(lists) > 0 {
					listErr = nil
				} else if listErr == nil {
					listErr = prefErr
				}
			}
		}
		if svErr == nil && sv != nil {
			caps.ServerVersion = sv.GitVersion
			caps.Major = parseVersionInt(sv.Major)
			caps.Minor = parseVersionInt(sv.Minor)
			caps.SPDYOverWebSocket = caps.Major > 1 || (caps.Major == 1 && caps.Minor >= 31)
		}

		type discoveredEntry struct {
			gvr        engine.GVR
			kind       string
			singular   string
			shortNames []string
			namespaced bool
			listable   bool
		}
		var order []string
		bestByGroupRes := make(map[string]discoveredEntry)

		for _, rl := range lists {
			if rl == nil {
				continue
			}
			gv, parseErr := schema.ParseGroupVersion(rl.GroupVersion)
			if parseErr != nil {
				continue
			}
			for _, res := range rl.APIResources {
				gvr := engine.GVR{Group: gv.Group, Version: gv.Version, Resource: res.Name}
				r.available[gvr] = true
				r.namespaced[gvr] = res.Namespaced
				if len(res.Verbs) > 0 {
					r.verbs[gvr] = slices.Clone(res.Verbs)
				}
				discoveredCount++
				switch {
				case res.Name == "pods/ephemeralcontainers":
					caps.EphemeralContainers = true
				case gv.Group == "discovery.k8s.io" && res.Name == "endpointslices":
					caps.EndpointSlices = true
				case gv.Group == "metrics.k8s.io":
					caps.MetricsServer = true
				case gv.Group == "gateway.networking.k8s.io":
					caps.GatewayAPI = true
				case gv.Group == "argoproj.io":
					caps.ArgoCD = true
				case strings.HasSuffix(gv.Group, ".fluxcd.io"):
					caps.Flux = true
				case gv.Group == "cert-manager.io":
					caps.CertManager = true
				case gv.Group == "networking.gke.io":
					caps.DataplaneV2 = true
					switch res.Name {
					case "fqdnnetworkpolicies":
						caps.FQDNNetworkPolicy = true
					case "networkloggings":
						caps.NetworkLogging = true
					}
				case gv.Group == "resource.k8s.io":
					caps.DRA = true
				case gv.Group == "kueue.x-k8s.io":
					caps.Kueue = true
				case gv.Group == "jobset.x-k8s.io":
					caps.JobSet = true
				case gv.Group == "leaderworkerset.x-k8s.io":
					caps.LeaderWorkerSet = true
				case gv.Group == "autoscaling.x-k8s.io" && res.Name == "provisioningrequests":
					caps.ProvisioningRequest = true
				case gv.Group == "inference.networking.k8s.io" || gv.Group == "inference.networking.x-k8s.io":
					caps.InferenceExtension = true
				case gv.Group == "nvidia.com" || strings.HasSuffix(gv.Group, ".nvidia.com"):
					caps.NVIDIAGPU = true
				case gv.Group == "amd.com" || strings.HasSuffix(gv.Group, ".amd.com"):
					caps.AMDGPU = true
				}
				if strings.Contains(res.Name, "/") {
					continue
				}
				listable := isListableResource(res.Verbs)
				grKey := strings.ToLower(gv.Group) + "/" + strings.ToLower(res.Name)
				prev, exists := bestByGroupRes[grKey]
				if !exists {
					order = append(order, grKey)
					bestByGroupRes[grKey] = discoveredEntry{
						gvr:        gvr,
						kind:       res.Kind,
						singular:   res.SingularName,
						shortNames: res.ShortNames,
						namespaced: res.Namespaced,
						listable:   listable,
					}
					continue
				}
				newRank := gvrVersionRank(gv.Version)
				prevRank := gvrVersionRank(prev.gvr.Version)
				if newRank > prevRank {
					prev.gvr = gvr
					prev.namespaced = res.Namespaced
					prev.listable = listable
					if res.Kind != "" {
						prev.kind = res.Kind
					}
					if res.SingularName != "" {
						prev.singular = res.SingularName
					}
					if len(res.ShortNames) > 0 {
						prev.shortNames = res.ShortNames
					}
				} else {
					if newRank == prevRank && listable {
						prev.listable = true
					}
					if prev.kind == "" && res.Kind != "" {
						prev.kind = res.Kind
					}
					if prev.singular == "" && res.SingularName != "" {
						prev.singular = res.SingularName
					}
					if len(prev.shortNames) == 0 && len(res.ShortNames) > 0 {
						prev.shortNames = res.ShortNames
					}
				}
				bestByGroupRes[grKey] = prev
			}
		}

		registerAliases := func(entry discoveredEntry, isGatewayAPI bool) {
			resLower := strings.ToLower(entry.gvr.Resource)
			grpLower := strings.ToLower(entry.gvr.Group)
			isMetrics := grpLower == "metrics.k8s.io"
			if grpLower != "" {
				r.aliases[resLower+"."+grpLower] = entry.gvr
			}
			// Never let metrics.k8s.io/v1beta1 overwrite bare "pods"/"nodes" aliases.
			if !isMetrics {
				r.aliases[resLower] = entry.gvr
			}
			if entry.kind != "" {
				r.aliases[strings.ToLower(entry.kind)] = entry.gvr
			}
			if !isMetrics {
				for _, sn := range entry.shortNames {
					low := strings.ToLower(sn)
					if low == "" || (isGatewayAPI && low == "gw") {
						continue
					}
					r.aliases[low] = entry.gvr
				}
			}
			if isGatewayAPI {
				for _, alias := range gatewayAPIFamilyAliases(resLower) {
					r.aliases[alias] = entry.gvr
				}
			}
			if strings.EqualFold(entry.gvr.Group, "networking.gke.io") {
				for _, alias := range networkingGKEFamilyAliases(resLower) {
					r.aliases[alias] = entry.gvr
				}
			}
			for _, alias := range aiEcosystemFamilyAliases(grpLower, resLower) {
				r.aliases[alias] = entry.gvr
			}
		}

		// Register in ascending precedence tiers so Kubernetes Core (v1) and standard
		// built-in API groups always own canonical bare names (pods, nodes, events,
		// deployments, services, etc.), followed by GA extension APIs (Gateway API /
		// InferencePool), above third-party/metrics/beta groups.
		aliasTier := func(group string) int {
			switch strings.ToLower(strings.TrimSpace(group)) {
			case "":
				return 3
			case "apps", "batch", "networking.k8s.io", "policy", "autoscaling",
				"storage.k8s.io", "rbac.authorization.k8s.io", "discovery.k8s.io",
				"events.k8s.io", "coordination.k8s.io", "apiextensions.k8s.io":
				return 2
			case "gateway.networking.k8s.io", "inference.networking.k8s.io":
				return 1
			default:
				return 0
			}
		}
		for tier := 0; tier <= 3; tier++ {
			for _, k := range order {
				entry := bestByGroupRes[k]
				if aliasTier(entry.gvr.Group) != tier {
					continue
				}
				registerAliases(entry, strings.EqualFold(entry.gvr.Group, "gateway.networking.k8s.io"))
			}
		}

		discoveredByKey := make(map[string]engine.DiscoveredResource, len(order))
		for _, k := range order {
			entry := bestByGroupRes[k]
			if !entry.listable {
				continue
			}
			cleanRes, ok := sanitizeDiscoveryToken(entry.gvr.Resource)
			if !ok {
				continue
			}
			cleanVer, ok := sanitizeDiscoveryToken(entry.gvr.Version)
			if !ok {
				continue
			}
			cleanGroup := ""
			if entry.gvr.Group != "" {
				cleanGroup, ok = sanitizeDiscoveryToken(entry.gvr.Group)
				if !ok {
					continue
				}
			}
			isGatewayAPI := cleanGroup == "gateway.networking.k8s.io"
			cleanSingular, _ := sanitizeDiscoveryToken(entry.singular)
			cleanKind := sanitizeDiscoveryKind(entry.kind)
			cleanShortNames := sanitizeDiscoveryShortNames(entry.shortNames, isGatewayAPI)
			dr := engine.DiscoveredResource{
				GVR: engine.GVR{
					Group:    cleanGroup,
					Version:  cleanVer,
					Resource: cleanRes,
				},
				Kind:       cleanKind,
				Singular:   cleanSingular,
				ShortNames: cleanShortNames,
				Namespaced: entry.namespaced,
			}
			sanitizedKey := cleanGroup + "/" + cleanRes
			if prev, exists := discoveredByKey[sanitizedKey]; !exists || gvrVersionRank(cleanVer) > gvrVersionRank(prev.GVR.Version) {
				discoveredByKey[sanitizedKey] = dr
			}
		}

		discovered := make([]engine.DiscoveredResource, 0, len(discoveredByKey))
		for _, dr := range discoveredByKey {
			discovered = append(discovered, dr)
		}
		slices.SortFunc(discovered, func(a, b engine.DiscoveredResource) int {
			if c := cmp.Compare(a.GVR.Resource, b.GVR.Resource); c != 0 {
				return c
			}
			if c := cmp.Compare(a.GVR.Group, b.GVR.Group); c != 0 {
				return c
			}
			return cmp.Compare(a.GVR.Version, b.GVR.Version)
		})
		if len(discovered) > engine.MaxDiscoveredPaletteResources {
			discovered = discovered[:engine.MaxDiscoveredPaletteResources]
		}
		r.discovered = discovered
	}

	r.caps = caps
	// Leave loaded=false when live discovery failed completely with 0 discovered resources
	// so the next command retries discovery cleanly after transient startup/network outages.
	if r.disc == nil || discoveredCount > 0 || (listErr == nil && svErr == nil) {
		r.loaded = true
	}
	return nil
}

// SupportsWatch reports whether gvr supports both list and watch verbs according to
// server discovery. Metrics APIs (metrics.k8s.io/*) and subresources always return false.
func (r *DiscoveryRegistry) SupportsWatch(ctx context.Context, gvr engine.GVR) bool {
	if strings.EqualFold(strings.TrimSpace(gvr.Group), "metrics.k8s.io") || strings.Contains(gvr.Resource, "/") {
		return false
	}
	if r == nil {
		return true
	}
	_ = r.ensureLoaded(ctx)
	r.mu.RLock()
	defer r.mu.RUnlock()
	if verbs, ok := r.verbs[gvr]; ok && len(verbs) > 0 {
		return hasDiscoveryVerb(verbs, "list") && hasDiscoveryVerb(verbs, "watch")
	}
	return true
}

// IsClusterScoped reports whether gvr is cluster-scoped using live discovery metadata
// with a built-in fallback set for well-known cluster-scoped Kubernetes resources.
func (r *DiscoveryRegistry) IsClusterScoped(ctx context.Context, gvr engine.GVR) bool {
	if r != nil {
		_ = r.ensureLoaded(ctx)
		return r.IsClusterScopedCached(gvr)
	}
	return isKnownClusterScopedGVR(gvr)
}

// IsClusterScopedCached reports whether gvr is cluster-scoped using only already-loaded
// in-memory discovery metadata (zero network I/O) plus built-in cluster-scoped defaults.
func (r *DiscoveryRegistry) IsClusterScopedCached(gvr engine.GVR) bool {
	if r != nil {
		r.mu.RLock()
		ns, ok := r.namespaced[gvr]
		r.mu.RUnlock()
		if ok {
			return !ns
		}
	}
	return isKnownClusterScopedGVR(gvr)
}

func hasDiscoveryVerb(verbs metav1.Verbs, want string) bool {
	for _, v := range verbs {
		if strings.EqualFold(strings.TrimSpace(v), want) {
			return true
		}
	}
	return false
}

func isKnownClusterScopedGVR(gvr engine.GVR) bool {
	group := strings.ToLower(strings.TrimSpace(gvr.Group))
	res := strings.ToLower(strings.TrimSpace(gvr.Resource))
	switch group {
	case "", "core":
		switch res {
		case "nodes", "namespaces", "persistentvolumes":
			return true
		}
	case "apiextensions.k8s.io":
		return res == "customresourcedefinitions"
	case "rbac.authorization.k8s.io":
		return res == "clusterroles" || res == "clusterrolebindings"
	case "admissionregistration.k8s.io":
		return res == "validatingwebhookconfigurations" || res == "mutatingwebhookconfigurations"
	case "gateway.networking.k8s.io":
		return res == "gatewayclasses"
	case "storage.k8s.io":
		return res == "storageclasses"
	case "networking.k8s.io":
		return res == "ingressclasses"
	case "scheduling.k8s.io":
		return res == "priorityclasses"
	case "networking.gke.io":
		return res == "networkloggings"
	case "resource.k8s.io":
		return res == "deviceclasses" || res == "resourceslices"
	case "kueue.x-k8s.io":
		return res == "clusterqueues"
	}
	return false
}

// DiscoveredResources returns a defensive snapshot of cached, sanitized, server-discovered
// API resources strictly from already-loaded in-memory state with zero network I/O.
func (r *DiscoveryRegistry) DiscoveredResources() []engine.DiscoveredResource {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.discovered) == 0 {
		return nil
	}
	out := make([]engine.DiscoveredResource, len(r.discovered))
	for i, res := range r.discovered {
		if len(res.ShortNames) > 0 {
			res.ShortNames = slices.Clone(res.ShortNames)
		}
		out[i] = res
	}
	return out
}

func isListableResource(verbs metav1.Verbs) bool {
	if len(verbs) == 0 {
		return true
	}
	for _, v := range verbs {
		if strings.EqualFold(strings.TrimSpace(v), "list") {
			return true
		}
	}
	return false
}

func sanitizeDiscoveryToken(raw string) (string, bool) {
	cleaned := reANSIDiscovery.ReplaceAllString(raw, "")
	for _, r := range cleaned {
		if unicode.IsSpace(r) {
			return "", false
		}
	}
	cleaned = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, cleaned)
	cleaned = strings.ToLower(cleaned)
	if !reValidDiscoverToken.MatchString(cleaned) {
		return "", false
	}
	return cleaned, true
}

func sanitizeDiscoveryKind(raw string) string {
	cleaned := reANSIDiscovery.ReplaceAllString(raw, "")
	cleaned = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, cleaned)
	cleaned = strings.TrimSpace(cleaned)
	if len(cleaned) > maxDiscoveryKindRunes {
		runes := []rune(cleaned)
		if len(runes) > maxDiscoveryKindRunes {
			cleaned = string(runes[:maxDiscoveryKindRunes])
		}
	}
	return cleaned
}

func sanitizeDiscoveryShortNames(raw []string, isGatewayAPI bool) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, sn := range raw {
		clean, ok := sanitizeDiscoveryToken(sn)
		if !ok {
			continue
		}
		if isGatewayAPI && clean == "gw" {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Capabilities returns cached server version and API feature probes.
func (r *DiscoveryRegistry) Capabilities(ctx context.Context) (*engine.ServerCapabilities, error) {
	if err := r.ensureLoaded(ctx); err != nil {
		return nil, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	cp := *r.caps
	return &cp, nil
}

// PreferredGVR returns the first candidate GVR advertised by the server.
func (r *DiscoveryRegistry) PreferredGVR(ctx context.Context, candidates ...engine.GVR) (engine.GVR, bool, error) {
	if err := r.ensureLoaded(ctx); err != nil {
		return engine.GVR{}, false, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.available) == 0 && r.disc == nil {
		if len(candidates) > 0 {
			return candidates[0], true, nil
		}
		return engine.GVR{}, false, nil
	}
	for _, c := range candidates {
		if r.available[c] {
			return c, true, nil
		}
	}
	return engine.GVR{}, false, nil
}

// ResolveGVR maps a kind, plural resource name, k9s short alias, or explicit
// group/version/resource (e.g. "v1/pods", "core/v1/pods", "apps/v1/deployments")
// to an engine.GVR.
func (r *DiscoveryRegistry) ResolveGVR(ctx context.Context, kindOrShort string) (engine.GVR, error) {
	if err := r.ensureLoaded(ctx); err != nil {
		return engine.GVR{}, err
	}
	key := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(kindOrShort, ":")))
	r.mu.RLock()
	defer r.mu.RUnlock()
	if gvr, ok := r.aliases[key]; ok {
		return gvr, nil
	}
	if strings.Contains(key, "/") {
		parts := strings.Split(key, "/")
		var group, version, res string
		switch len(parts) {
		case 2:
			if parts[0] == "v1" {
				group, version, res = "", "v1", parts[1]
			}
		case 3:
			group, version, res = parts[0], parts[1], parts[2]
			if group == "core" {
				group = ""
			}
		}
		if version != "" && res != "" {
			// Match against canonical alias (supporting singular/short names like "v1/pod")
			// or directly against server-discovered GVRs.
			candidate := engine.GVR{Group: group, Version: version, Resource: res}
			if r.available[candidate] {
				return candidate, nil
			}
			lookupKey := res
			if group != "" {
				lookupKey = res + "." + group
			}
			if gvr, ok := r.aliases[lookupKey]; ok && strings.EqualFold(gvr.Group, group) && strings.EqualFold(gvr.Version, version) {
				return gvr, nil
			}
			if gvr, ok := r.aliases[res]; ok && strings.EqualFold(gvr.Group, group) && strings.EqualFold(gvr.Version, version) {
				return gvr, nil
			}
		}
	}
	return engine.GVR{}, fmt.Errorf("unknown kubernetes resource %q", kindOrShort)
}

func parseVersionInt(raw string) int {
	clean := strings.TrimRight(strings.TrimSpace(raw), "+")
	var digits strings.Builder
	for _, r := range clean {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		} else {
			break
		}
	}
	n, _ := strconv.Atoi(digits.String())
	return n
}

func toSchemaGVR(g engine.GVR) schema.GroupVersionResource {
	return schema.GroupVersionResource{
		Group:    g.Group,
		Version:  g.Version,
		Resource: g.Resource,
	}
}

func gatewayAPIFamilyAliases(resource string) []string {
	switch resource {
	case "gateways":
		return []string{"gtw", "gateway", "gateways"}
	case "gatewayclasses":
		return []string{"gc", "gatewayclass", "gatewayclasses"}
	case "httproutes":
		return []string{"httproute", "httproutes"}
	case "grpcroutes":
		return []string{"grpcroute", "grpcroutes"}
	case "referencegrants":
		return []string{"refgrant", "referencegrant", "referencegrants"}
	default:
		return nil
	}
}

func networkingGKEFamilyAliases(resource string) []string {
	switch resource {
	case "fqdnnetworkpolicies":
		return []string{"fqdnnp", "fqdnnetworkpolicy", "fqdnnetworkpolicies"}
	case "networkloggings":
		return []string{"netlog", "networklogging", "networkloggings"}
	case "servicenetworkendpointgroups":
		return []string{"sneg", "servicenetworkendpointgroup", "servicenetworkendpointgroups"}
	default:
		return nil
	}
}

func aiEcosystemFamilyAliases(group, resource string) []string {
	switch group {
	case "resource.k8s.io":
		switch resource {
		case "resourceclaims":
			return []string{"rclaim", "resourceclaim", "resourceclaims"}
		case "resourceslices":
			return []string{"rslice", "resourceslice", "resourceslices"}
		case "deviceclasses":
			return []string{"dclass", "deviceclass", "deviceclasses"}
		}
	case "kueue.x-k8s.io":
		switch resource {
		case "clusterqueues":
			return []string{"cq", "clusterqueue", "clusterqueues"}
		case "localqueues":
			return []string{"lq", "localqueue", "localqueues"}
		case "workloads":
			return []string{"wl", "workload", "workloads"}
		}
	case "autoscaling.x-k8s.io":
		if resource == "provisioningrequests" {
			return []string{"provreq", "provisioningrequest", "provisioningrequests"}
		}
	case "jobset.x-k8s.io":
		if resource == "jobsets" {
			return []string{"jobset", "jobsets"}
		}
	case "leaderworkerset.x-k8s.io":
		if resource == "leaderworkersets" {
			return []string{"lws", "leaderworkerset", "leaderworkersets"}
		}
	case "inference.networking.k8s.io", "inference.networking.x-k8s.io":
		switch resource {
		case "inferencepools":
			return []string{"infpool", "inferencepool", "inferencepools"}
		case "inferencemodels":
			return []string{"infmodel", "inferencemodel", "inferencemodels"}
		}
	}
	return nil
}

// gvrVersionRank orders Kubernetes API versions deterministically so GA (v1 > v1betaN > v1alphaN) always wins regardless of discovery slice order.
func gvrVersionRank(ver string) int {
	v := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ver)), "v")
	if v == "" {
		return 0
	}
	if i := strings.Index(v, "alpha"); i > 0 {
		major, _ := strconv.Atoi(v[:i])
		minor, _ := strconv.Atoi(v[i+len("alpha"):])
		return major*10000 + 1000 + minor
	}
	if i := strings.Index(v, "beta"); i > 0 {
		major, _ := strconv.Atoi(v[:i])
		minor, _ := strconv.Atoi(v[i+len("beta"):])
		return major*10000 + 2000 + minor
	}
	major, err := strconv.Atoi(v)
	if err != nil {
		return 1
	}
	return major*10000 + 3000
}
