package engine

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
)

const maxHelmReleasePayloadBytes = 8 * 1024 * 1024

// HelmReleaseInfo holds strictly non-sensitive Helm release status metadata.
type HelmReleaseInfo struct {
	Status        string `json:"status"`
	FirstDeployed string `json:"first_deployed,omitempty"`
	LastDeployed  string `json:"last_deployed,omitempty"`
	Description   string `json:"description,omitempty"`
}

// HelmChartMetadata holds non-sensitive Helm chart identification fields.
type HelmChartMetadata struct {
	Name       string `json:"name"`
	Version    string `json:"version,omitempty"`
	AppVersion string `json:"appVersion,omitempty"`
}

// HelmChartMeta wraps HelmChartMetadata matching Helm v3 release JSON layout.
type HelmChartMeta struct {
	Metadata HelmChartMetadata `json:"metadata"`
}

// HelmReleaseMeta captures strictly allowlisted Helm v3 release metadata and manifest
// kind/name inventory headers. Release config/values are never decoded or stored.
type HelmReleaseMeta struct {
	Name              string          `json:"name"`
	Version           int             `json:"version"`
	Namespace         string          `json:"namespace,omitempty"`
	Info              HelmReleaseInfo `json:"info"`
	Chart             HelmChartMeta   `json:"chart"`
	ManifestResources []ResourceRef   `json:"manifestResources,omitempty"`
}

type rawHelmReleasePayload struct {
	Name      string          `json:"name"`
	Version   int             `json:"version"`
	Namespace string          `json:"namespace"`
	Info      HelmReleaseInfo `json:"info"`
	Chart     HelmChartMeta   `json:"chart"`
	Manifest  string          `json:"manifest"`
}

// DecodeHelmReleaseMetadata extracts strictly safe metadata and manifest kind/name headers
// from a helm.sh/release.v1 Kubernetes Secret using pure Go stdlib (zero Helm SDK).
// Release config/values and Secret manifest data fields are never decoded or retained.
func DecodeHelmReleaseMetadata(secret ResourceDoc) (*HelmReleaseMeta, bool) {
	if fmt.Sprint(secret.Raw["type"]) != "helm.sh/release.v1" {
		return nil, false
	}
	dataMap, ok := secret.Raw["data"].(map[string]any)
	if !ok {
		return nil, false
	}
	rawStr, ok := dataMap["release"].(string)
	if !ok || strings.TrimSpace(rawStr) == "" {
		return nil, false
	}
	step1, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rawStr))
	if err != nil {
		return nil, false
	}
	// Helm v3 double-encodes Secret.data["release"]; handle both double and single base64.
	payload := step1
	if step2, err2 := base64.StdEncoding.DecodeString(string(step1)); err2 == nil {
		payload = step2
	}
	if len(payload) >= 2 && payload[0] == 0x1f && payload[1] == 0x8b {
		gz, gzErr := gzip.NewReader(bytes.NewReader(payload))
		if gzErr != nil {
			return nil, false
		}
		defer func() { _ = gz.Close() }()
		unpacked, readErr := io.ReadAll(io.LimitReader(gz, maxHelmReleasePayloadBytes+1))
		if readErr != nil || len(unpacked) > maxHelmReleasePayloadBytes {
			return nil, false
		}
		payload = unpacked
	} else if len(payload) > maxHelmReleasePayloadBytes {
		return nil, false
	}

	var raw rawHelmReleasePayload
	if err := json.Unmarshal(payload, &raw); err != nil {
		return nil, false
	}
	name := stripControlChars(strings.TrimSpace(raw.Name))
	if name == "" {
		return nil, false
	}
	ns := stripControlChars(strings.TrimSpace(raw.Namespace))
	if ns == "" {
		ns = strings.TrimSpace(secret.Ref.Namespace)
	}

	meta := &HelmReleaseMeta{
		Name:      name,
		Version:   raw.Version,
		Namespace: ns,
		Info: HelmReleaseInfo{
			Status:        stripControlChars(strings.TrimSpace(raw.Info.Status)),
			FirstDeployed: stripControlChars(strings.TrimSpace(raw.Info.FirstDeployed)),
			LastDeployed:  stripControlChars(strings.TrimSpace(raw.Info.LastDeployed)),
			Description:   stripControlChars(strings.TrimSpace(raw.Info.Description)),
		},
		Chart: HelmChartMeta{
			Metadata: HelmChartMetadata{
				Name:       stripControlChars(strings.TrimSpace(raw.Chart.Metadata.Name)),
				Version:    stripControlChars(strings.TrimSpace(raw.Chart.Metadata.Version)),
				AppVersion: stripControlChars(strings.TrimSpace(raw.Chart.Metadata.AppVersion)),
			},
		},
		ManifestResources: extractHelmManifestRefs(raw.Manifest, ns),
	}
	return meta, true
}

func extractHelmManifestRefs(manifest, defaultNS string) []ResourceRef {
	if strings.TrimSpace(manifest) == "" {
		return nil
	}
	var refs []ResourceRef
	var (
		apiVersion    string
		kind          string
		metaName      string
		metaNS        string
		inMetadata    bool
		metadataDepth int
	)
	flush := func() {
		if kind != "" && metaName != "" {
			group, ver := splitAPIVersion(apiVersion)
			ns := metaNS
			res := pluralizeKindHeuristic(kind)
			if ns == "" && !IsClusterScopedGVR(GVR{Group: group, Version: ver, Resource: res}) {
				ns = defaultNS
			}
			refs = append(refs, ResourceRef{
				Group:     group,
				Version:   ver,
				Resource:  res,
				Namespace: ns,
				Name:      metaName,
			})
		}
		apiVersion, kind, metaName, metaNS = "", "", "", ""
		inMetadata = false
		metadataDepth = 0
	}

	for _, line := range strings.Split(manifest, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if trimmed == "---" || strings.HasPrefix(trimmed, "--- ") || trimmed == "..." {
			flush()
			continue
		}
		indent := countLeadingSpaces(line)
		if indent == 0 {
			inMetadata = false
			metadataDepth = 0
			k, v, ok := parseSimpleYAMLKV(trimmed)
			if !ok {
				continue
			}
			switch k {
			case "apiVersion":
				apiVersion = v
			case "kind":
				kind = v
			case "metadata":
				inMetadata = true
			}
			continue
		}
		if inMetadata {
			if metadataDepth == 0 {
				metadataDepth = indent
			}
			if indent != metadataDepth {
				continue
			}
			k, v, ok := parseSimpleYAMLKV(trimmed)
			if !ok {
				continue
			}
			switch k {
			case "name":
				metaName = v
			case "namespace":
				metaNS = v
			}
		}
	}
	flush()
	return refs
}

func countLeadingSpaces(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' {
			n++
		} else {
			break
		}
	}
	return n
}

func parseSimpleYAMLKV(trimmed string) (key, val string, ok bool) {
	k, rest, found := strings.Cut(trimmed, ":")
	if !found {
		return "", "", false
	}
	k = strings.TrimSpace(k)
	if k == "" {
		return "", "", false
	}
	v := strings.TrimSpace(rest)
	if idx := strings.Index(v, " #"); idx >= 0 {
		v = strings.TrimSpace(v[:idx])
	}
	if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
		v = v[1 : len(v)-1]
	}
	return k, stripControlChars(strings.TrimSpace(v)), true
}

func splitAPIVersion(apiVersion string) (group, version string) {
	if g, v, ok := strings.Cut(strings.TrimSpace(apiVersion), "/"); ok {
		return g, v
	}
	return "", strings.TrimSpace(apiVersion)
}

func pluralizeKindHeuristic(kind string) string {
	lower := strings.ToLower(strings.TrimSpace(kind))
	switch lower {
	case "":
		return ""
	case "ingress":
		return "ingresses"
	case "networkpolicy":
		return "networkpolicies"
	case "fqdnnetworkpolicy":
		return "fqdnnetworkpolicies"
	case "storageclass":
		return "storageclasses"
	case "gatewayclass":
		return "gatewayclasses"
	case "endpoints":
		return "endpoints"
	default:
		if strings.HasSuffix(lower, "s") {
			return lower
		}
		if strings.HasSuffix(lower, "y") && len(lower) > 1 {
			return lower[:len(lower)-1] + "ies"
		}
		return lower + "s"
	}
}

func helmChartLabel(meta HelmChartMetadata) string {
	name := strings.TrimSpace(meta.Name)
	ver := strings.TrimSpace(meta.Version)
	switch {
	case name != "" && ver != "":
		return name + "-" + ver
	case name != "":
		return name
	case ver != "":
		return ver
	default:
		return "-"
	}
}

func helmStatusSeverity(status string) Severity {
	lower := strings.ToLower(strings.TrimSpace(status))
	switch {
	case lower == "failed" || strings.HasPrefix(lower, "pending-"):
		return SeverityCritical
	case lower == "uninstalling" || lower == "superseded":
		return SeverityWarning
	default:
		return ""
	}
}

func formatHelmUpdated(raw string, now time.Time) string {
	ts := strings.TrimSpace(raw)
	if ts == "" {
		return "-"
	}
	if parsed, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		if disp, _, ok := formatAgeSince(parsed, now); ok {
			return disp
		}
	}
	return ts
}

// FormatHelmView formats latest Helm v3 releases grouped by namespace/name as a DynamicTableView.
func FormatHelmView(releases []*HelmReleaseMeta, ns string, skipped int, tier RoutingTier, routerMode string) *ViewSpec {
	sorted := make([]*HelmReleaseMeta, 0, len(releases))
	for _, r := range releases {
		if r != nil {
			sorted = append(sorted, r)
		}
	}
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Namespace != sorted[j].Namespace {
			return sorted[i].Namespace < sorted[j].Namespace
		}
		return sorted[i].Name < sorted[j].Name
	})

	showNS := strings.TrimSpace(ns) == ""
	cols := tableColumns("NAME", "REVISION", "UPDATED", "STATUS", "CHART", "APP VERSION")
	if showNS {
		cols = tableColumns("NAMESPACE", "NAME", "REVISION", "UPDATED", "STATUS", "CHART", "APP VERSION")
	}
	now := time.Now().UTC()
	rows := make([]TableRow, 0, len(sorted))
	for _, rel := range sorted {
		cells := []string{
			rel.Name,
			strconv.Itoa(rel.Version),
			formatHelmUpdated(rel.Info.LastDeployed, now),
			nonEmptyDash(rel.Info.Status),
			helmChartLabel(rel.Chart.Metadata),
			nonEmptyDash(rel.Chart.Metadata.AppVersion),
		}
		if showNS {
			cells = append([]string{nonEmptyDash(rel.Namespace)}, cells...)
		}
		ref := ResourceRef{
			Version:   "v1",
			Resource:  "helmreleases",
			Namespace: rel.Namespace,
			Name:      rel.Name,
		}
		id := rel.Name
		if rel.Namespace != "" {
			id = rel.Namespace + "/" + rel.Name
		}
		rows = append(rows, TableRow{
			ID:       id,
			Cells:    cells,
			Ref:      &ref,
			Severity: helmStatusSeverity(rel.Info.Status),
		})
	}

	sub := fmt.Sprintf("%d release(s) | Enter history | Esc back", len(rows))
	var warnings []string
	if skipped > 0 {
		w := fmt.Sprintf("skipped %d corrupt helm.sh/release.v1 secret(s)", skipped)
		sub += " | " + w
		warnings = append(warnings, w)
	}
	return &ViewSpec{
		Kind:       ViewDynamicTable,
		SubMode:    ViewSubModeHelmList,
		Scope:      strings.TrimSpace(ns),
		Title:      fmt.Sprintf("Helm Releases (%s)", scopeLabel(ns)),
		Subtitle:   sub,
		Tier:       tier,
		RouterMode: routerMode,
		Columns:    cols,
		Rows:       rows,
		Warnings:   warnings,
		Chips: []ActionChip{
			{Hotkey: "1", Label: "Pods", Command: ":po", Tier: TierLocalFast},
			{Hotkey: "2", Label: "Cluster Health", Command: "health", Tier: TierLocalFast},
		},
		TableMeta: &TableMetadata{
			ViewKey:      "helm",
			Namespace:    strings.TrimSpace(ns),
			AllNS:        showNS,
			Customizable: false,
		},
	}
}

// FormatHelmHistoryView formats revision history and safe manifest resource inventory for one Helm release.
func FormatHelmHistoryView(releaseName, ns string, revisions []*HelmReleaseMeta, tier RoutingTier, routerMode string) *ViewSpec {
	sorted := make([]*HelmReleaseMeta, 0, len(revisions))
	for _, r := range revisions {
		if r != nil {
			sorted = append(sorted, r)
		}
	}
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Version > sorted[j].Version
	})

	now := time.Now().UTC()
	rows := make([]TableRow, 0, len(sorted))
	var latest *HelmReleaseMeta
	for _, rev := range sorted {
		if latest == nil {
			latest = rev
		}
		ref := ResourceRef{
			Version:   "v1",
			Resource:  "helmreleases",
			Namespace: rev.Namespace,
			Name:      rev.Name,
		}
		rows = append(rows, TableRow{
			ID: fmt.Sprintf("%s-v%d", rev.Name, rev.Version),
			Cells: []string{
				strconv.Itoa(rev.Version),
				formatHelmUpdated(rev.Info.LastDeployed, now),
				nonEmptyDash(rev.Info.Status),
				helmChartLabel(rev.Chart.Metadata),
				nonEmptyDash(rev.Chart.Metadata.AppVersion),
				nonEmptyDash(rev.Info.Description),
			},
			Ref:      &ref,
			Severity: helmStatusSeverity(rev.Info.Status),
		})
	}

	var narrative string
	if latest != nil && len(latest.ManifestResources) > 0 {
		var b strings.Builder
		fmt.Fprintf(&b, "Latest revision %d manifest resources (%d):\n", latest.Version, len(latest.ManifestResources))
		for _, res := range latest.ManifestResources {
			fmt.Fprintf(&b, "- %s %s\n", nonEmptyDash(res.Resource), res.FQN())
		}
		narrative = strings.TrimRight(b.String(), "\n")
	}

	target := &ResourceRef{
		Version:   "v1",
		Resource:  "helmreleases",
		Namespace: strings.TrimSpace(ns),
		Name:      strings.TrimSpace(releaseName),
	}
	return &ViewSpec{
		Kind:       ViewDynamicTable,
		SubMode:    ViewSubModeHelmHistory,
		Target:     target,
		Scope:      strings.TrimSpace(ns),
		Title:      fmt.Sprintf("Helm History: %s", target.FQN()),
		Subtitle:   fmt.Sprintf("%d revision(s) | config/values omitted | Esc back", len(rows)),
		Tier:       tier,
		RouterMode: routerMode,
		Columns:    tableColumns("REVISION", "UPDATED", "STATUS", "CHART", "APP VERSION", "DESCRIPTION"),
		Rows:       rows,
		Narrative:  narrative,
		TableMeta: &TableMetadata{
			ViewKey:      "helm-history",
			Namespace:    strings.TrimSpace(ns),
			Customizable: false,
		},
	}
}
