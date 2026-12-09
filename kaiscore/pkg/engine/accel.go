package engine

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const (
	tpuPartitionLabelPrefix = "cloud.google.com/gke-tpu-partition-"
	tpuPartitionLabelID     = "-id"
	tpuPartitionLabelState  = "-state"
)

// CloneAcceleratorSignals returns a deep defensive copy of sig so concurrent readers
// sharing a singleflight cache never observe or cause data races.
func CloneAcceleratorSignals(sig *AcceleratorSignals) *AcceleratorSignals {
	if sig == nil {
		return nil
	}
	cp := *sig
	if len(sig.Summary.ByKind) > 0 {
		cp.Summary.ByKind = make(map[AcceleratorKind]AcceleratorKindTotals, len(sig.Summary.ByKind))
		for k, v := range sig.Summary.ByKind {
			v.Models = slices.Clone(v.Models)
			cp.Summary.ByKind[k] = v
		}
	}
	if len(sig.Nodes) > 0 {
		cp.Nodes = make([]AcceleratorNodeSummary, len(sig.Nodes))
		for i, n := range sig.Nodes {
			if len(n.MIGProfiles) > 0 {
				n.MIGProfiles = maps.Clone(n.MIGProfiles)
			}
			n.DynamicPartitions = cloneTPUPartitions(n.DynamicPartitions)
			cp.Nodes[i] = n
		}
	}
	if len(sig.TPUSlices) > 0 {
		cp.TPUSlices = make([]TPUSliceSummary, len(sig.TPUSlices))
		for i, s := range sig.TPUSlices {
			s.DynamicPartitions = cloneTPUPartitions(s.DynamicPartitions)
			cp.TPUSlices[i] = s
		}
	}
	if len(sig.Devices) > 0 {
		cp.Devices = make([]AcceleratorDeviceTelemetry, len(sig.Devices))
		for i, d := range sig.Devices {
			d.ThrottleReasons = slices.Clone(d.ThrottleReasons)
			cp.Devices[i] = d
		}
	}
	cp.Inference = slices.Clone(sig.Inference)
	cp.AILogSignals = slices.Clone(sig.AILogSignals)
	cp.DegradedSources = slices.Clone(sig.DegradedSources)
	return &cp
}

func cloneTPUPartitions(parts []TPUDynamicPartition) []TPUDynamicPartition {
	if len(parts) == 0 {
		return nil
	}
	out := make([]TPUDynamicPartition, len(parts))
	for i, p := range parts {
		p.Nodes = slices.Clone(p.Nodes)
		out[i] = p
	}
	return out
}

// AcceleratorResourceNameKind classifies Kubernetes extended resource keys into an AcceleratorKind
// and optional MIG profile suffix (e.g., "nvidia.com/mig-3g.40gb" -> AccelNVIDIAMIG, "3g.40gb", true).
func AcceleratorResourceNameKind(resName string) (AcceleratorKind, string, bool) {
	k := strings.TrimSpace(resName)
	switch {
	case k == "nvidia.com/gpu":
		return AccelNVIDIAGPU, "", true
	case strings.HasPrefix(k, "nvidia.com/mig-"):
		return AccelNVIDIAMIG, strings.TrimPrefix(k, "nvidia.com/mig-"), true
	case k == "google.com/tpu":
		return AccelGoogleTPU, "", true
	case k == "amd.com/gpu":
		return AccelAMDGPU, "", true
	case k == "habana.ai/gaudi":
		return AccelGaudi, "", true
	default:
		return "", "", false
	}
}

// ParseTPUTopology parses 2D ("AxB") or 3D ("AxBxC") GKE TPU topology strings into total chip count and dimensions.
// Empty, malformed, non-positive, or overflowing strings return ok=false.
func ParseTPUTopology(topology string) (int64, []int, bool) {
	trimmed := strings.ToLower(strings.TrimSpace(topology))
	if trimmed == "" {
		return 0, nil, false
	}
	parts := strings.Split(trimmed, "x")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, nil, false
	}
	dims := make([]int, len(parts))
	var total int64 = 1
	for i, p := range parts {
		if p == "" {
			return 0, nil, false
		}
		v, err := strconv.Atoi(p)
		if err != nil || v <= 0 || v > 4096 {
			return 0, nil, false
		}
		dims[i] = v
		total *= int64(v)
	}
	return total, dims, true
}

// ResolveTPUChipsPerHost derives chips per host using observed node capacity first,
// then machine-type "-<N>t" suffix, then the canonical GKE TPU generation table (v4/v5e/v5p/v6e/7x).
func ResolveTPUChipsPerHost(accelerator, machineType string, observedNodeCap int64) int64 {
	if observedNodeCap > 0 {
		return observedNodeCap
	}
	if n := parseMachineTypeTPUChips(machineType); n > 0 {
		return n
	}
	acc := strings.ToLower(strings.TrimSpace(accelerator))
	switch {
	case strings.Contains(acc, "tpu-v4"),
		strings.Contains(acc, "tpu-v5-lite"),
		strings.Contains(acc, "tpu-v5e"),
		strings.Contains(acc, "tpu-v5p"),
		strings.Contains(acc, "tpu-v6e"),
		strings.Contains(acc, "tpu7x"),
		strings.Contains(acc, "tpu-7x"):
		return 4
	default:
		return 0
	}
}

func parseMachineTypeTPUChips(machineType string) int64 {
	mt := strings.ToLower(strings.TrimSpace(machineType))
	if mt == "" || !strings.HasSuffix(mt, "t") {
		return 0
	}
	idx := strings.LastIndexByte(mt, '-')
	if idx < 0 || idx+1 >= len(mt)-1 {
		return 0
	}
	n, err := strconv.ParseInt(mt[idx+1:len(mt)-1], 10, 64)
	if err != nil || n <= 0 || n > 64 {
		return 0
	}
	return n
}

// ResolveTPUExpectedHosts derives the expected host count for a GKE TPU slice.
// Unknown or unparseable topologies return 0 ("unknown") to avoid false-positive incomplete alerts.
func ResolveTPUExpectedHosts(accelerator, topology, machineType string, observedNodeCap int64) int {
	totalChips, dims, ok := ParseTPUTopology(topology)
	if !ok || totalChips <= 0 {
		return 0
	}
	// Canonical single-host shapes when node capacity is unknown or matches/exceeds topology chips.
	if isCanonicalSingleHostTPUShape(accelerator, dims) && (observedNodeCap == 0 || totalChips <= observedNodeCap) {
		return 1
	}
	chipsPerHost := ResolveTPUChipsPerHost(accelerator, machineType, observedNodeCap)
	if chipsPerHost <= 0 {
		return 0
	}
	return int((totalChips + chipsPerHost - 1) / chipsPerHost)
}

func isCanonicalSingleHostTPUShape(accelerator string, dims []int) bool {
	acc := strings.ToLower(strings.TrimSpace(accelerator))
	if len(dims) == 2 {
		is2DGen := strings.Contains(acc, "tpu-v5-lite") || strings.Contains(acc, "tpu-v5e") || strings.Contains(acc, "tpu-v6e")
		if !is2DGen {
			return false
		}
		a, b := dims[0], dims[1]
		return (a == 1 && b == 1) || (a == 2 && b == 2) || (a == 2 && b == 4) || (a == 4 && b == 2)
	}
	if len(dims) == 3 {
		is3DGen := strings.Contains(acc, "tpu-v4") || strings.Contains(acc, "tpu-v5p") || strings.Contains(acc, "tpu7x") || strings.Contains(acc, "tpu-7x")
		if !is3DGen {
			return false
		}
		return dims[0] == 2 && dims[1] == 2 && dims[2] == 1
	}
	return false
}

// ParseTPUDynamicPartitions pairs cloud.google.com/gke-tpu-partition-<shape>-{id,state} labels on a TPU node.
func ParseTPUDynamicPartitions(nodeName string, labels map[string]string) []TPUDynamicPartition {
	if len(labels) == 0 {
		return nil
	}
	byShape := make(map[string]*TPUDynamicPartition)
	for k, v := range labels {
		if !strings.HasPrefix(k, tpuPartitionLabelPrefix) {
			continue
		}
		rest := strings.TrimPrefix(k, tpuPartitionLabelPrefix)
		switch {
		case strings.HasSuffix(rest, tpuPartitionLabelID):
			shape := strings.TrimSuffix(rest, tpuPartitionLabelID)
			if shape == "" {
				continue
			}
			p := ensureTPUPartition(byShape, shape, nodeName)
			p.PartitionID = strings.TrimSpace(v)
		case strings.HasSuffix(rest, tpuPartitionLabelState):
			shape := strings.TrimSuffix(rest, tpuPartitionLabelState)
			if shape == "" {
				continue
			}
			p := ensureTPUPartition(byShape, shape, nodeName)
			st := strings.ToUpper(strings.TrimSpace(v))
			if st == "" {
				st = "UNKNOWN"
			}
			p.State = st
		}
	}
	if len(byShape) == 0 {
		return nil
	}
	out := make([]TPUDynamicPartition, 0, len(byShape))
	for _, p := range byShape {
		if p.State == "" {
			p.State = "UNKNOWN"
		}
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Shape != out[j].Shape {
			return out[i].Shape < out[j].Shape
		}
		return out[i].PartitionID < out[j].PartitionID
	})
	return out
}

func ensureTPUPartition(m map[string]*TPUDynamicPartition, shape, nodeName string) *TPUDynamicPartition {
	p, ok := m[shape]
	if !ok {
		p = &TPUDynamicPartition{Shape: shape}
		if nodeName != "" {
			p.Nodes = []string{nodeName}
		}
		m[shape] = p
	}
	return p
}

// BuildTPUSliceSummaries groups GKE TPU nodes into slice-level health, topology, Dynamic Slicing, and utilization rollups.
func BuildTPUSliceSummaries(nodes []AcceleratorNodeSummary) []TPUSliceSummary {
	type sliceAcc struct {
		summary     TPUSliceSummary
		maxCap      int64
		machineType string
		dutySum     float64
		hbmSum      float64
		utilCount   int
		partMap     map[string]*TPUDynamicPartition
	}
	groups := make(map[string]*sliceAcc)
	for _, n := range nodes {
		if n.Kind != AccelGoogleTPU {
			continue
		}
		key := strings.TrimSpace(n.TPUSlice)
		if key == "" {
			key = n.Name
		}
		g, ok := groups[key]
		if !ok {
			g = &sliceAcc{
				summary: TPUSliceSummary{
					Slice:       key,
					Accelerator: n.Model,
					Topology:    n.TPUTopology,
				},
				partMap: make(map[string]*TPUDynamicPartition),
			}
			groups[key] = g
		}
		if g.summary.Accelerator == "" {
			g.summary.Accelerator = n.Model
		}
		if g.summary.Topology == "" {
			g.summary.Topology = n.TPUTopology
		}
		if g.summary.ProvisioningRequest == "" && n.ProvisioningRequest != "" {
			g.summary.ProvisioningRequest = n.ProvisioningRequest
		}
		if g.machineType == "" && n.MachineType != "" {
			g.machineType = n.MachineType
		}
		if n.Capacity > g.maxCap {
			g.maxCap = n.Capacity
		}
		g.summary.TotalChips += n.Capacity
		if n.Ready && !n.TPUUnhealthy {
			g.summary.ReadyHosts++
		}
		if n.TPUUnhealthy || !n.Ready {
			g.summary.UnhealthyHosts++
		}
		if n.SpotPreempting {
			g.summary.PreemptingHosts++
		}
		if n.UtilizationAvailable {
			g.dutySum += n.ComputeUtilPct
			g.hbmSum += n.MemoryUtilPct
			g.utilCount++
		}
		for _, p := range n.DynamicPartitions {
			pk := p.Shape + "|" + p.PartitionID
			existing, exists := g.partMap[pk]
			if !exists {
				cp := p
				cp.Nodes = slices.Clone(p.Nodes)
				if len(cp.Nodes) == 0 && n.Name != "" {
					cp.Nodes = []string{n.Name}
				}
				g.partMap[pk] = &cp
				continue
			}
			existing.State = worsePartitionState(existing.State, p.State)
			if n.Name != "" && !slices.Contains(existing.Nodes, n.Name) {
				existing.Nodes = append(existing.Nodes, n.Name)
			}
		}
	}
	if len(groups) == 0 {
		return nil
	}
	out := make([]TPUSliceSummary, 0, len(groups))
	for _, g := range groups {
		s := g.summary
		s.ExpectedHosts = ResolveTPUExpectedHosts(s.Accelerator, s.Topology, g.machineType, g.maxCap)
		if g.utilCount > 0 {
			s.DutyCycleAvailable = true
			s.AvgDutyCyclePct = g.dutySum / float64(g.utilCount)
			s.AvgHBMUtilPct = g.hbmSum / float64(g.utilCount)
		}
		degradedPart := false
		if len(g.partMap) > 0 {
			s.DynamicPartitions = make([]TPUDynamicPartition, 0, len(g.partMap))
			for _, p := range g.partMap {
				sort.Strings(p.Nodes)
				if strings.EqualFold(p.State, "DEGRADED") {
					degradedPart = true
				}
				s.DynamicPartitions = append(s.DynamicPartitions, *p)
			}
			sort.Slice(s.DynamicPartitions, func(i, j int) bool {
				if s.DynamicPartitions[i].Shape != s.DynamicPartitions[j].Shape {
					return s.DynamicPartitions[i].Shape < s.DynamicPartitions[j].Shape
				}
				return s.DynamicPartitions[i].PartitionID < s.DynamicPartitions[j].PartitionID
			})
		}
		switch {
		case s.PreemptingHosts > 0:
			s.Status = "PREEMPTING"
		case s.ExpectedHosts > 0 && s.ReadyHosts < s.ExpectedHosts:
			s.Status = "INCOMPLETE"
		case s.UnhealthyHosts > 0:
			s.Status = "TPU_UNHEALTHY"
		case degradedPart:
			s.Status = "DEGRADED"
		default:
			s.Status = "HEALTHY"
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slice < out[j].Slice })
	return out
}

func worsePartitionState(a, b string) string {
	rank := func(st string) int {
		switch strings.ToUpper(strings.TrimSpace(st)) {
		case "DEGRADED":
			return 3
		case "UNKNOWN", "":
			return 2
		default:
			return 1
		}
	}
	if rank(b) > rank(a) {
		return strings.ToUpper(strings.TrimSpace(b))
	}
	if a == "" {
		return "UNKNOWN"
	}
	return strings.ToUpper(strings.TrimSpace(a))
}

// FormatAccelListView formats the unified `:accel` fleet table (NVIDIA GPU/MIG, AMD ROCm, GKE TPU, Gaudi).
func FormatAccelListView(sig *AcceleratorSignals, ns, routerMode string) *ViewSpec {
	rows := buildAccelNodeRows(sig)
	var sub string
	if sig == nil || !sig.Detected {
		sub = "No AI accelerators detected (NVIDIA GPU/MIG, AMD ROCm, GKE TPU)"
	} else {
		sub = fmt.Sprintf("%d node(s) | %d/%d requested", len(rows), sig.Summary.TotalRequested, sig.Summary.TotalAllocatable)
		if len(sig.DegradedSources) > 0 {
			sub += " | degraded: " + sig.DegradedSources[0]
		}
	}
	return &ViewSpec{
		Kind:       ViewDynamicTable,
		SubMode:    ViewSubModeAccelList,
		Scope:      strings.TrimSpace(ns),
		Title:      fmt.Sprintf("Accelerators (%s)", scopeLabel(ns)),
		Subtitle:   sub,
		Tier:       TierLocalFast,
		RouterMode: routerMode,
		Columns:    tableColumns("NODE", "KIND", "MODEL/TOPOLOGY", "ALLOC/CAP", "UTIL%", "MEM%", "HEALTH/SLICE", "ZONE"),
		Rows:       rows,
		Chips: []ActionChip{
			{Hotkey: "1", Label: "Dash Accel", Command: ":dash accel", Tier: TierLocalFast},
			{Hotkey: "2", Label: "GPUs", Command: ":gpu", Tier: TierLocalFast},
			{Hotkey: "3", Label: "TPUs", Command: ":tpu", Tier: TierLocalFast},
			{Hotkey: "4", Label: "Health", Command: ":health", Tier: TierLocalFast},
		},
		TableMeta: &TableMetadata{
			ViewKey:      "accel",
			Namespace:    strings.TrimSpace(ns),
			Customizable: false,
		},
	}
}

// FormatGPUListView formats the `:gpu` table filtered strictly to NVIDIA GPU/MIG, AMD ROCm, and Gaudi nodes.
func FormatGPUListView(sig *AcceleratorSignals, ns, routerMode string) *ViewSpec {
	var rows []TableRow
	if sig != nil && sig.Detected {
		devByNode := make(map[string][]AcceleratorDeviceTelemetry)
		for _, d := range sig.Devices {
			if d.Node != "" {
				devByNode[d.Node] = append(devByNode[d.Node], d)
			}
		}
		for _, n := range sig.Nodes {
			if n.Kind == AccelGoogleTPU {
				continue
			}
			vendor := gpuVendorLabel(n.Kind)
			modelMIG := formatGPUModelMIG(n)
			reqAlloc := fmt.Sprintf("%d/%d", n.Requested, n.Allocatable)
			utilStr := "n/a"
			if n.UtilizationAvailable {
				utilStr = fmt.Sprintf("%.0f%%", n.ComputeUtilPct)
			}
			memStr, tempPwr, faults, hasFault := summarizeNodeGPUDevices(n, devByNode[n.Name])
			sev := accelNodeSeverity(n)
			if hasFault {
				sev = SeverityCritical
			}
			ref := ResourceRef{Version: "v1", Resource: "nodes", Name: n.Name}
			rows = append(rows, TableRow{
				ID:       n.Name + "|" + string(n.Kind),
				Cells:    []string{n.Name, vendor, modelMIG, reqAlloc, utilStr, memStr, tempPwr, faults},
				Ref:      &ref,
				Severity: sev,
			})
		}
	}
	sub := fmt.Sprintf("%d GPU node(s)", len(rows))
	if len(rows) == 0 {
		sub = "No NVIDIA GPU/MIG or AMD ROCm nodes detected"
	} else if sig != nil && len(sig.DegradedSources) > 0 {
		sub += " | degraded: " + sig.DegradedSources[0]
	}
	return &ViewSpec{
		Kind:       ViewDynamicTable,
		SubMode:    ViewSubModeGPUList,
		Scope:      strings.TrimSpace(ns),
		Title:      fmt.Sprintf("GPUs (%s)", scopeLabel(ns)),
		Subtitle:   sub,
		Tier:       TierLocalFast,
		RouterMode: routerMode,
		Columns:    tableColumns("NODE", "VENDOR", "MODEL/MIG", "REQ/ALLOC", "UTIL%", "MEM_USED/TOT", "TEMP/PWR", "XID/ECC/THROTTLE"),
		Rows:       rows,
		Chips: []ActionChip{
			{Hotkey: "1", Label: "Dash Accel", Command: ":dash accel", Tier: TierLocalFast},
			{Hotkey: "2", Label: "All Accel", Command: ":accel", Tier: TierLocalFast},
			{Hotkey: "3", Label: "TPUs", Command: ":tpu", Tier: TierLocalFast},
			{Hotkey: "4", Label: "Nodes", Command: ":no", Tier: TierLocalFast},
		},
		TableMeta: &TableMetadata{
			ViewKey:      "gpu",
			Namespace:    strings.TrimSpace(ns),
			Customizable: false,
		},
	}
}

// FormatTPUListView formats the slice-aware `:tpu` table across GKE TPU slices and Dynamic Slicing partitions.
func FormatTPUListView(sig *AcceleratorSignals, ns, routerMode string) *ViewSpec {
	var rows []TableRow
	if sig != nil && sig.Detected {
		for _, s := range sig.TPUSlices {
			hosts := fmt.Sprintf("%d/?", s.ReadyHosts)
			if s.ExpectedHosts > 0 {
				hosts = fmt.Sprintf("%d/%d", s.ReadyHosts, s.ExpectedHosts)
			}
			partsStr := formatTPUPartitionsCell(s.DynamicPartitions)
			dutyHBM := "n/a"
			if s.DutyCycleAvailable {
				dutyHBM = fmt.Sprintf("%.0f%%/%.0f%%", s.AvgDutyCyclePct, s.AvgHBMUtilPct)
			}
			var sev Severity
			switch s.Status {
			case "INCOMPLETE", "TPU_UNHEALTHY", "PREEMPTING", "DEGRADED":
				sev = SeverityCritical
			}
			rows = append(rows, TableRow{
				ID:       s.Slice,
				Cells:    []string{s.Slice, nonEmptyDash(s.Accelerator), nonEmptyDash(s.Topology), hosts, strconv.FormatInt(s.TotalChips, 10), partsStr, dutyHBM, nonEmptyDash(s.Status)},
				Severity: sev,
			})
		}
	}
	sub := fmt.Sprintf("%d TPU slice(s)", len(rows))
	if len(rows) == 0 {
		sub = "No GKE TPU slices detected"
	} else if sig != nil && len(sig.DegradedSources) > 0 {
		sub += " | degraded: " + sig.DegradedSources[0]
	}
	return &ViewSpec{
		Kind:       ViewDynamicTable,
		SubMode:    ViewSubModeTPUList,
		Scope:      strings.TrimSpace(ns),
		Title:      fmt.Sprintf("TPU Slices (%s)", scopeLabel(ns)),
		Subtitle:   sub,
		Tier:       TierLocalFast,
		RouterMode: routerMode,
		Columns:    tableColumns("SLICE", "ACCELERATOR", "TOPOLOGY", "HOSTS", "CHIPS", "PARTITIONS", "DUTY/HBM", "STATUS"),
		Rows:       rows,
		Chips: []ActionChip{
			{Hotkey: "1", Label: "Dash Accel", Command: ":dash accel", Tier: TierLocalFast},
			{Hotkey: "2", Label: "All Accel", Command: ":accel", Tier: TierLocalFast},
			{Hotkey: "3", Label: "GPUs", Command: ":gpu", Tier: TierLocalFast},
			{Hotkey: "4", Label: "ProvReq", Command: ":provreq", Tier: TierLocalFast},
		},
		TableMeta: &TableMetadata{
			ViewKey:      "tpu",
			Namespace:    strings.TrimSpace(ns),
			Customizable: false,
		},
	}
}

// FormatDashAccelView formats the dedicated `:dash accel` live cockpit (<=4 KPIs, <=4 ActionChips).
func FormatDashAccelView(sig *AcceleratorSignals, ns, routerMode string) *ViewSpec {
	var (
		sum      AcceleratorFleetSummary
		degraded []string
		detected bool
	)
	if sig != nil {
		sum = sig.Summary
		degraded = slices.Clone(sig.DegradedSources)
		detected = sig.Detected
	}
	fleetPct := 0.0
	if sum.TotalAllocatable > 0 {
		fleetPct = float64(sum.TotalRequested) * 100.0 / float64(sum.TotalAllocatable)
		if fleetPct > 100 {
			fleetPct = 100
		}
	}
	fleetKPI := CockpitKPI{
		Label:  "ACCEL FLEET",
		Value:  fmt.Sprintf("%d/%d req", sum.TotalRequested, sum.TotalAllocatable),
		Detail: formatFleetBreakdown(sum),
		Pct:    fleetPct,
		HasBar: sum.TotalAllocatable > 0,
	}
	if !detected {
		fleetKPI.Value = "0/0"
		fleetKPI.Detail = "no accelerators detected"
		fleetKPI.HasBar = false
	}

	utilKPI := CockpitKPI{
		Label:  "UTILIZATION",
		Value:  "n/a",
		Detail: "Tier-B metrics unavailable (GMP MCP)",
		HasBar: false,
	}
	if sum.UtilizationAvailable {
		utilKPI.Value = fmt.Sprintf("%.0f%% / %.0f%%", sum.AvgComputeUtilPct, sum.AvgMemoryUtilPct)
		utilKPI.Detail = "avg compute / HBM"
		utilKPI.Pct = sum.AvgComputeUtilPct
		utilKPI.HasBar = true
	}

	faults := sum.ActiveXIDErrors + clampUint64ToInt(sum.ECCDoubleBitErrors) + sum.ThermalThrottleCount
	badSlices := sum.DegradedSlices + sum.IncompleteSlices
	hwSev := SeverityInfo
	if faults > 0 || badSlices > 0 || sum.UnhealthyCapacity > 0 {
		hwSev = SeverityCritical
	}
	hwKPI := CockpitKPI{
		Label:    "HARDWARE / SLICES",
		Value:    fmt.Sprintf("%d fault | %d/%d slices", faults, sum.HealthySlices, sum.HealthySlices+badSlices),
		Detail:   fmt.Sprintf("XID:%d ECC:%d Throt:%d Inc:%d", sum.ActiveXIDErrors, sum.ECCDoubleBitErrors, sum.ThermalThrottleCount, sum.IncompleteSlices),
		Severity: hwSev,
	}

	wasteSev := SeverityInfo
	if sum.GangLockWastedDevices > 0 {
		wasteSev = SeverityCritical
	} else if sum.PendingRequested > 0 || sum.StrandedDeviceCount > 0 {
		wasteSev = SeverityWarning
	}
	wasteKPI := CockpitKPI{
		Label:    "QUEUE / WASTE",
		Value:    fmt.Sprintf("%d pend | %d gang-lock", sum.PendingRequested, sum.GangLockWastedDevices),
		Detail:   fmt.Sprintf("idle:%d stranded:%d", sum.IdleAllocatable, sum.StrandedDeviceCount),
		Severity: wasteSev,
	}

	rows := buildAccelNodeRows(sig)
	sort.SliceStable(rows, func(i, j int) bool {
		return severityRank(rows[i].Severity) < severityRank(rows[j].Severity)
	})
	sub := fmt.Sprintf("%d node(s) | %d slice(s)", len(rows), sum.HealthySlices+badSlices)
	if !detected {
		sub = "No AI accelerators detected (NVIDIA GPU/MIG, AMD ROCm, GKE TPU)"
	} else if len(degraded) > 0 {
		sub += " | degraded: " + degraded[0]
	}

	return &ViewSpec{
		Kind:       ViewDynamicTable,
		SubMode:    ViewSubModeDashAccel,
		Scope:      strings.TrimSpace(ns),
		Title:      fmt.Sprintf("Dash Accel (%s)", scopeLabel(ns)),
		Subtitle:   sub,
		Tier:       TierLocalFast,
		RouterMode: routerMode,
		Columns:    tableColumns("NODE", "KIND", "MODEL/TOPOLOGY", "ALLOC/CAP", "UTIL%", "MEM%", "HEALTH/SLICE", "ZONE"),
		Rows:       rows,
		Cockpit: &CockpitSummary{
			Kind:            "accel",
			KPIs:            []CockpitKPI{fleetKPI, utilKPI, hwKPI, wasteKPI},
			DegradedSources: degraded,
		},
		Chips: []ActionChip{
			{Hotkey: "1", Label: "GPUs", Command: ":gpu", Tier: TierLocalFast},
			{Hotkey: "2", Label: "TPUs", Command: ":tpu", Tier: TierLocalFast},
			{Hotkey: "3", Label: "Compute", Command: ":dash compute", Tier: TierLocalFast},
			{Hotkey: "4", Label: "SRE", Command: ":dash sre", Tier: TierLocalFast},
		},
		TableMeta: &TableMetadata{
			ViewKey:      "dash-accel",
			Namespace:    strings.TrimSpace(ns),
			Customizable: false,
		},
	}
}

// FormatDashComputeViewWithAccel preserves :dash compute unchanged on CPU-only clusters,
// and appends a Tier-A accelerator summary + ActionChip #4 (:dash accel) when accelerators are detected.
func FormatDashComputeViewWithAccel(ns string, rows []TableRow, kpis []CockpitKPI, degraded []string, accel *AcceleratorSignals, routerMode string) *ViewSpec {
	v := FormatDashComputeView(ns, rows, kpis, degraded, routerMode)
	if accel == nil || !accel.Detected {
		return v
	}
	s := accel.Summary
	summary := fmt.Sprintf("accel: %d/%d req", s.TotalRequested, s.TotalAllocatable)
	if totalSlices := s.HealthySlices + s.DegradedSlices + s.IncompleteSlices; totalSlices > 0 {
		summary += fmt.Sprintf(", %d TPU slice(s)", totalSlices)
		if s.IncompleteSlices > 0 || s.DegradedSlices > 0 {
			summary += fmt.Sprintf(" (%d degraded/inc)", s.IncompleteSlices+s.DegradedSlices)
		}
	}
	if s.PendingRequested > 0 {
		summary += fmt.Sprintf(", %d pending", s.PendingRequested)
	}
	v.Subtitle += " | " + summary
	if len(v.Chips) >= 4 {
		v.Chips[3] = ActionChip{Hotkey: "4", Label: "Accel", Command: ":dash accel", Tier: TierLocalFast}
	} else {
		v.Chips = append(v.Chips, ActionChip{Hotkey: strconv.Itoa(len(v.Chips) + 1), Label: "Accel", Command: ":dash accel", Tier: TierLocalFast})
	}
	return v
}

func buildAccelNodeRows(sig *AcceleratorSignals) []TableRow {
	if sig == nil || !sig.Detected || len(sig.Nodes) == 0 {
		return nil
	}
	rows := make([]TableRow, 0, len(sig.Nodes))
	for _, n := range sig.Nodes {
		modelTopo := nonEmptyDash(n.Model)
		if n.TPUTopology != "" {
			if n.Model != "" {
				modelTopo = n.Model + " (" + n.TPUTopology + ")"
			} else {
				modelTopo = n.TPUTopology
			}
		}
		allocCap := fmt.Sprintf("%d/%d", n.Allocatable, n.Capacity)
		utilStr, memStr := "n/a", "n/a"
		if n.UtilizationAvailable {
			utilStr = fmt.Sprintf("%.0f%%", n.ComputeUtilPct)
			memStr = fmt.Sprintf("%.0f%%", n.MemoryUtilPct)
		}
		healthSlice := formatNodeHealthSlice(n)
		ref := ResourceRef{Version: "v1", Resource: "nodes", Name: n.Name}
		rows = append(rows, TableRow{
			ID:       n.Name + "|" + string(n.Kind),
			Cells:    []string{n.Name, string(n.Kind), modelTopo, allocCap, utilStr, memStr, healthSlice, nonEmptyDash(n.Zone)},
			Ref:      &ref,
			Severity: accelNodeSeverity(n),
		})
	}
	return rows
}

func formatNodeHealthSlice(n AcceleratorNodeSummary) string {
	var parts []string
	if n.SpotPreempting {
		parts = append(parts, "PREEMPTING")
	}
	if n.TPUUnhealthy {
		parts = append(parts, "TPUUnhealthy")
	} else if !n.Ready {
		parts = append(parts, "NotReady")
	}
	if n.TPUSlice != "" {
		parts = append(parts, n.TPUSlice)
	}
	if n.HealthSummary != "" {
		parts = append(parts, n.HealthSummary)
	}
	if len(parts) == 0 {
		return "Ready"
	}
	return strings.Join(parts, " | ")
}

func accelNodeSeverity(n AcceleratorNodeSummary) Severity {
	if !n.Ready || n.TPUUnhealthy || n.SpotPreempting {
		return SeverityCritical
	}
	for _, p := range n.DynamicPartitions {
		if strings.EqualFold(p.State, "DEGRADED") {
			return SeverityCritical
		}
	}
	if n.Allocatable < n.Capacity {
		return SeverityWarning
	}
	return ""
}

func gpuVendorLabel(k AcceleratorKind) string {
	switch k {
	case AccelNVIDIAGPU:
		return "NVIDIA"
	case AccelNVIDIAMIG:
		return "NVIDIA-MIG"
	case AccelAMDGPU:
		return "AMD-ROCm"
	case AccelGaudi:
		return "Intel-Gaudi"
	default:
		return string(k)
	}
}

func formatGPUModelMIG(n AcceleratorNodeSummary) string {
	if len(n.MIGProfiles) == 0 {
		return nonEmptyDash(n.Model)
	}
	keys := make([]string, 0, len(n.MIGProfiles))
	for k := range n.MIGProfiles {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s:%d", k, n.MIGProfiles[k]))
	}
	return strings.Join(parts, ",")
}

func summarizeNodeGPUDevices(n AcceleratorNodeSummary, devs []AcceleratorDeviceTelemetry) (memStr, tempPwr, faults string, hasFault bool) {
	if len(devs) == 0 {
		if n.UtilizationAvailable {
			memStr = fmt.Sprintf("%.0f%%", n.MemoryUtilPct)
		} else {
			memStr = "n/a"
		}
		if n.TempC > 0 || n.PowerWatts > 0 {
			tempPwr = fmt.Sprintf("%.0fC/%.0fW", n.TempC, n.PowerWatts)
		} else {
			tempPwr = "n/a"
		}
		return memStr, tempPwr, "-", false
	}
	var usedB, totB int64
	var maxTemp, sumPwr float64
	var faultList []string
	for _, d := range devs {
		usedB += d.MemUsedBytes
		totB += d.MemTotalBytes
		if d.TempC > maxTemp {
			maxTemp = d.TempC
		}
		sumPwr += d.PowerWatts
		if d.XIDError > 0 {
			hasFault = true
			faultList = append(faultList, fmt.Sprintf("XID:%d", d.XIDError))
		}
		if d.ECCDBECount > 0 {
			hasFault = true
			faultList = append(faultList, fmt.Sprintf("ECC:%d", d.ECCDBECount))
		}
		if d.RowRemapFailure {
			hasFault = true
			faultList = append(faultList, "RowRemap")
		}
		if len(d.ThrottleReasons) > 0 {
			hasFault = true
			faultList = append(faultList, strings.Join(d.ThrottleReasons, ","))
		}
	}
	if totB > 0 {
		memStr = formatBytesCompact(usedB) + "/" + formatBytesCompact(totB)
	} else {
		memStr = "n/a"
	}
	if maxTemp > 0 || sumPwr > 0 {
		tempPwr = fmt.Sprintf("%.0fC/%.0fW", maxTemp, sumPwr)
	} else {
		tempPwr = "n/a"
	}
	if len(faultList) == 0 {
		return memStr, tempPwr, "OK", false
	}
	return memStr, tempPwr, strings.Join(faultList, ";"), hasFault
}

func formatTPUPartitionsCell(parts []TPUDynamicPartition) string {
	if len(parts) == 0 {
		return "-"
	}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, p.Shape+":"+p.State)
	}
	return strings.Join(out, ",")
}

func formatFleetBreakdown(sum AcceleratorFleetSummary) string {
	if len(sum.ByKind) == 0 {
		return "none"
	}
	order := []AcceleratorKind{AccelNVIDIAGPU, AccelNVIDIAMIG, AccelGoogleTPU, AccelAMDGPU, AccelGaudi}
	var parts []string
	for _, k := range order {
		t, ok := sum.ByKind[k]
		if !ok || (t.Capacity == 0 && t.Requested == 0) {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s:%d/%d", shortAccelKind(k), t.Requested, t.Allocatable))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, " ")
}

func shortAccelKind(k AcceleratorKind) string {
	switch k {
	case AccelNVIDIAGPU:
		return "GPU"
	case AccelNVIDIAMIG:
		return "MIG"
	case AccelGoogleTPU:
		return "TPU"
	case AccelAMDGPU:
		return "AMD"
	case AccelGaudi:
		return "Gaudi"
	default:
		return string(k)
	}
}

func severityRank(s Severity) int {
	switch s {
	case SeverityCritical:
		return 0
	case SeverityWarning:
		return 1
	case SeverityInfo:
		return 2
	default:
		return 3
	}
}

// clampUint64ToInt converts v to int, saturating at math.MaxInt.
func clampUint64ToInt(v uint64) int {
	if v > uint64(math.MaxInt) {
		return math.MaxInt
	}
	return int(v)
}
