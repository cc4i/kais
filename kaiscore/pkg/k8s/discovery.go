// Package k8s isolates all k8s.io/client-go and k8s.io/api imports behind the
// pure-domain engine.ClusterReader interface (Architectural Firewall Rule 2).
package k8s

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/version"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// DiscoverySource abstracts Kubernetes API discovery without pulling kube-openapi bloat into binaries.
type DiscoverySource interface {
	ServerVersion() (*version.Info, error)
	ServerPreferredResources() ([]*metav1.APIResourceList, error)
	ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error)
}

// DiscoveryRegistry caches live server API capabilities and resolves GVR preferences.
type DiscoveryRegistry struct {
	disc DiscoverySource

	mu        sync.RWMutex
	loaded    bool
	caps      *engine.ServerCapabilities
	available map[engine.GVR]bool
	aliases   map[string]engine.GVR
}

// NewDiscoveryRegistry creates a DiscoveryRegistry backed by disc (may be nil for alias-only offline fallback).
func NewDiscoveryRegistry(disc DiscoverySource) *DiscoveryRegistry {
	return &DiscoveryRegistry{
		disc:      disc,
		available: make(map[engine.GVR]bool),
		aliases:   defaultAliasMap(),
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
	}
}

func (r *DiscoveryRegistry) ensureLoaded(_ context.Context) error {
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

	caps := &engine.ServerCapabilities{ServerSideDryRun: true}
	if r.disc != nil {
		if sv, err := r.disc.ServerVersion(); err == nil && sv != nil {
			caps.ServerVersion = sv.GitVersion
			caps.Major = parseVersionInt(sv.Major)
			caps.Minor = parseVersionInt(sv.Minor)
			caps.SPDYOverWebSocket = caps.Major > 1 || (caps.Major == 1 && caps.Minor >= 31)
		}

		_, lists, _ := r.disc.ServerGroupsAndResources()
		if len(lists) == 0 {
			lists, _ = r.disc.ServerPreferredResources()
		}
		type discoveredEntry struct {
			gvr        engine.GVR
			kind       string
			shortNames []string
		}
		var order []string
		bestByGroupRes := make(map[string]discoveredEntry)

		for _, rl := range lists {
			gv, parseErr := schema.ParseGroupVersion(rl.GroupVersion)
			if parseErr != nil {
				continue
			}
			for _, res := range rl.APIResources {
				gvr := engine.GVR{Group: gv.Group, Version: gv.Version, Resource: res.Name}
				r.available[gvr] = true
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
				}
				if strings.Contains(res.Name, "/") {
					continue
				}
				grKey := strings.ToLower(gv.Group) + "/" + strings.ToLower(res.Name)
				prev, exists := bestByGroupRes[grKey]
				if !exists {
					order = append(order, grKey)
					bestByGroupRes[grKey] = discoveredEntry{
						gvr:        gvr,
						kind:       res.Kind,
						shortNames: res.ShortNames,
					}
					continue
				}
				if gvrVersionRank(gv.Version) > gvrVersionRank(prev.gvr.Version) {
					prev.gvr = gvr
				}
				if prev.kind == "" && res.Kind != "" {
					prev.kind = res.Kind
				}
				if len(prev.shortNames) == 0 && len(res.ShortNames) > 0 {
					prev.shortNames = res.ShortNames
				}
				bestByGroupRes[grKey] = prev
			}
		}

		registerAliases := func(entry discoveredEntry, isGatewayAPI bool) {
			resLower := strings.ToLower(entry.gvr.Resource)
			grpLower := strings.ToLower(entry.gvr.Group)
			if grpLower != "" {
				r.aliases[resLower+"."+grpLower] = entry.gvr
			}
			r.aliases[resLower] = entry.gvr
			if entry.kind != "" {
				r.aliases[strings.ToLower(entry.kind)] = entry.gvr
			}
			for _, sn := range entry.shortNames {
				low := strings.ToLower(sn)
				if low == "" || (isGatewayAPI && low == "gw") {
					continue
				}
				r.aliases[low] = entry.gvr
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
		}

		// Register non-Gateway-API resources first (preserving Istio gw and Istio-only gateway/gateways),
		// then register gateway.networking.k8s.io resources so mixed clusters keep Istio on gw and Gateway API on gtw/gateway/gateways.
		for _, k := range order {
			entry := bestByGroupRes[k]
			if !strings.EqualFold(entry.gvr.Group, "gateway.networking.k8s.io") {
				registerAliases(entry, false)
			}
		}
		for _, k := range order {
			entry := bestByGroupRes[k]
			if strings.EqualFold(entry.gvr.Group, "gateway.networking.k8s.io") {
				registerAliases(entry, true)
			}
		}
	}

	r.caps = caps
	r.loaded = true
	return nil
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

// ResolveGVR maps a kind, plural resource name, or k9s short alias to an engine.GVR.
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
