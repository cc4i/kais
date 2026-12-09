package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
	"github.com/cc4i/kais/kaiscore/pkg/signals"
)

const (
	maxTableSnapshots   = 50
	metricsFetchTimeout = 1500 * time.Millisecond
)

type tableSnapshotKey struct {
	ctx     string
	epoch   uint64
	viewKey string
	gvr     string
	ns      string
	allNS   bool
	isAudit bool
}

type sessionViewKey struct {
	ctx     string
	epoch   uint64
	gvr     string
	ns      string
	allNS   bool
	isAudit bool
}

type sessionViewOverride struct {
	wide    bool
	hasCols bool
	columns []string
	sort    *engine.SortSpec
}

type tableSnapshot struct {
	key tableSnapshotKey

	fixedView *engine.ViewSpec

	isAudit       bool
	auditCtx      string
	auditRows     []engine.AuditSummaryRow
	auditWarnings []string

	title            string
	gvr              engine.GVR
	ns               string
	allNS            bool
	docs             []engine.ResourceDoc
	metrics          *engine.MetricsSnapshot
	metricsAttempted bool
	truncated        bool
	truncatedCount   int

	wide    bool
	hasCols bool
	columns []string
	sort    *engine.SortSpec
}

type viewScopeFlags struct {
	hasExplicitScope bool
	viewKey          string
	gvr              string
	ns               string
	hasNS            bool
	allNS            bool
	isAudit          bool
	columnsCSV       string
	hasColumnsFlag   bool
	rest             []string
}

func canonicalGVRKey(gvr engine.GVR) string {
	g := strings.ToLower(strings.TrimSpace(gvr.Group))
	v := strings.ToLower(strings.TrimSpace(gvr.Version))
	r := strings.ToLower(strings.TrimSpace(gvr.Resource))
	if r == "" {
		return ""
	}
	if g == "" {
		if v == "" {
			v = "v1"
		}
		return v + "/" + r
	}
	if v == "" {
		return g + "/" + r
	}
	return g + "/" + v + "/" + r
}

func (o *Orchestrator) scrubCellFn() func(col, val string) string {
	scrubber := o.deps.Scrubber
	if scrubber == nil {
		return nil
	}
	return func(_, val string) string {
		return scrubber.ScrubText(val)
	}
}

func (o *Orchestrator) scrubInline(val string) string {
	if val == "" {
		return ""
	}
	scrubber := o.deps.Scrubber
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	return scrubber.ScrubInlineKV(scrubber.ScrubText(val))
}

func (o *Orchestrator) isMetricsServerUnavailable() bool {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.metricsServerKnown && !o.metricsServerAvailable
}

func (o *Orchestrator) clearTableStateLocked() {
	o.capsKnown = false
	o.capsCtx = ""
	o.capsEpoch = 0
	o.metricsServerKnown = false
	o.metricsServerAvailable = false
	o.sessionViews = nil
	o.tableSnapshots = nil
	o.snapshotOrder = nil
	o.hasLastTable = false
	o.lastTableKey = tableSnapshotKey{}
}

func (o *Orchestrator) cacheTableSnapshot(snap *tableSnapshot) {
	if snap == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.tableSnapshots == nil {
		o.tableSnapshots = make(map[tableSnapshotKey]*tableSnapshot)
	}
	k := snap.key
	if _, exists := o.tableSnapshots[k]; exists {
		for i, existing := range o.snapshotOrder {
			if existing == k {
				o.snapshotOrder = append(o.snapshotOrder[:i], o.snapshotOrder[i+1:]...)
				break
			}
		}
	}
	o.tableSnapshots[k] = snap
	o.snapshotOrder = append(o.snapshotOrder, k)
	for len(o.snapshotOrder) > maxTableSnapshots {
		oldest := o.snapshotOrder[0]
		o.snapshotOrder = o.snapshotOrder[1:]
		delete(o.tableSnapshots, oldest)
	}
	o.lastTableKey = k
	o.hasLastTable = true
}

func (o *Orchestrator) resolveSnapshot(ctxName string, epoch uint64, scope viewScopeFlags) (*tableSnapshot, error) {
	o.mu.RLock()
	defer o.mu.RUnlock()

	if len(o.tableSnapshots) == 0 {
		return nil, errors.New("no active table snapshot to customize; open a table view first")
	}

	if !scope.hasExplicitScope {
		if o.hasLastTable {
			if snap, ok := o.tableSnapshots[o.lastTableKey]; ok && snap.key.ctx == ctxName && snap.key.epoch == epoch {
				return cloneTableSnapshot(snap), nil
			}
		}
		return nil, errors.New("no active table snapshot in current context")
	}

	if scope.viewKey != "" {
		k := tableSnapshotKey{ctx: ctxName, epoch: epoch, viewKey: strings.ToLower(scope.viewKey)}
		if snap, ok := o.tableSnapshots[k]; ok {
			return cloneTableSnapshot(snap), nil
		}
		return nil, fmt.Errorf("cached view %q not found in current context", scope.viewKey)
	}

	if scope.isAudit {
		k := tableSnapshotKey{ctx: ctxName, epoch: epoch, isAudit: true}
		if snap, ok := o.tableSnapshots[k]; ok {
			return cloneTableSnapshot(snap), nil
		}
		return nil, errors.New("cached audit table not found in current context")
	}

	targetGVR := normalizeScopeGVRKey(scope.gvr)
	clusterScopedTarget := targetGVR != "" && isClusterScopedScopeGVR(targetGVR)
	exactNS, exactAllNS := scope.ns, scope.allNS
	if clusterScopedTarget {
		exactNS = ""
		exactAllNS = false
	}
	exact := tableSnapshotKey{
		ctx:   ctxName,
		epoch: epoch,
		gvr:   targetGVR,
		ns:    exactNS,
		allNS: exactAllNS,
	}
	if snap, ok := o.tableSnapshots[exact]; ok {
		return cloneTableSnapshot(snap), nil
	}

	// Scan most recent matching GVR snapshot in active (ctx, epoch) if caller omitted exact ns/allNS.
	for i := len(o.snapshotOrder) - 1; i >= 0; i-- {
		k := o.snapshotOrder[i]
		if k.ctx != ctxName || k.epoch != epoch || k.isAudit || k.viewKey != "" {
			continue
		}
		if targetGVR == "" || k.gvr == targetGVR {
			if scope.hasNS && !isClusterScopedScopeGVR(k.gvr) && k.ns != scope.ns {
				continue
			}
			if snap, ok := o.tableSnapshots[k]; ok {
				return cloneTableSnapshot(snap), nil
			}
		}
	}
	return nil, fmt.Errorf("cached table for %q not found; refresh the view first", scope.gvr)
}

func isClusterScopedScopeGVR(scopeKey string) bool {
	parts := strings.Split(strings.TrimSpace(scopeKey), "/")
	var gvr engine.GVR
	switch len(parts) {
	case 3:
		gvr = engine.GVR{Group: parts[0], Version: parts[1], Resource: parts[2]}
	case 2:
		gvr = engine.GVR{Version: parts[0], Resource: parts[1]}
	case 1:
		gvr = engine.GVR{Resource: parts[0]}
	default:
		gvr = engine.GVR{Resource: parts[len(parts)-1]}
	}
	return engine.IsClusterScopedGVR(gvr)
}

func cloneTableSnapshot(s *tableSnapshot) *tableSnapshot {
	if s == nil {
		return nil
	}
	cp := *s
	cp.columns = slices.Clone(s.columns)
	if s.sort != nil {
		sc := *s.sort
		cp.sort = &sc
	}
	cp.docs = slices.Clone(s.docs)
	cp.auditRows = slices.Clone(s.auditRows)
	cp.auditWarnings = slices.Clone(s.auditWarnings)
	return &cp
}

func normalizeScopeGVRKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "/") {
		return s
	}
	return s
}

func (o *Orchestrator) cacheFixedSortableView(ctxName, viewKey string, view *engine.ViewSpec) {
	if view == nil {
		return
	}
	if view.TableMeta == nil {
		view.TableMeta = &engine.TableMetadata{
			ViewKey:      viewKey,
			Customizable: false,
		}
	} else {
		view.TableMeta.ViewKey = viewKey
		view.TableMeta.Customizable = false
	}
	epoch := o.liveContextEpoch()
	snap := &tableSnapshot{
		key: tableSnapshotKey{
			ctx:     ctxName,
			epoch:   epoch,
			viewKey: strings.ToLower(viewKey),
		},
		fixedView: view,
	}
	o.cacheTableSnapshot(snap)
}

func (o *Orchestrator) handleFlows(ctx context.Context, cmd parsedCommand, ns, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	if cmd.wide || cmd.hasCols {
		return nil, errors.New("flows view uses fixed columns and does not support --wide or --cols")
	}

	flowNS := ns
	pod := strings.TrimSpace(cmd.target)
	if nsPart, namePart, hasSlash := strings.Cut(pod, "/"); hasSlash {
		if trimmedNS := strings.TrimSpace(nsPart); trimmedNS != "" && !cmd.hasNamespace {
			flowNS = trimmedNS
		}
		pod = strings.TrimSpace(namePart)
	}

	var snap *engine.FlowSnapshot
	if fp, ok := engine.AsNetworkFlowProvider(reader); ok {
		got, err := fp.GetFlows(ctx, engine.FlowQuery{
			Namespace: flowNS,
			Pod:       pod,
			Verdict:   cmd.verdict,
			Limit:     cmd.limit,
		})
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return nil, err
			}
			snap = &engine.FlowSnapshot{
				Available:      false,
				Source:         "unavailable",
				DegradedReason: err.Error(),
			}
		} else {
			snap = got
		}
	} else {
		snap = &engine.FlowSnapshot{
			Available:      false,
			Source:         "unavailable",
			DegradedReason: "active reader does not implement NetworkFlowProvider",
		}
	}

	scrubbed := o.scrubFlowSnapshot(snap)
	view := engine.FormatFlowsView(scrubbed, flowNS, pod, engine.TierLocalFast, tier0Mode, nil)
	if cmd.hasSort {
		view = engine.SortDynamicTableView(view, engine.ParseSortSpec(cmd.sortSpec))
	}
	o.cacheFixedSortableView(ctxName, "flows", view)
	o.syncWorkspaceView(view)
	return view, nil
}

func (o *Orchestrator) scrubFlowSnapshot(snap *engine.FlowSnapshot) *engine.FlowSnapshot {
	if snap == nil {
		return &engine.FlowSnapshot{}
	}
	cp := *snap
	cp.Source = o.scrubInline(cp.Source)
	cp.DegradedReason = o.scrubInline(cp.DegradedReason)
	if len(snap.Flows) > 0 {
		cp.Flows = make([]engine.NetworkFlow, len(snap.Flows))
		for i, f := range snap.Flows {
			f.Source = o.scrubInline(f.Source)
			f.Destination = o.scrubInline(f.Destination)
			f.L7Summary = o.scrubInline(f.L7Summary)
			f.DropReason = o.scrubInline(f.DropReason)
			cp.Flows[i] = f
		}
	}
	return &cp
}

func (o *Orchestrator) handleAccelList(ctx context.Context, cmd parsedCommand, ns, ctxName string, reader engine.ClusterReader, mode string) (*engine.ViewSpec, error) {
	if cmd.wide || cmd.hasCols {
		return nil, fmt.Errorf("%s view uses fixed columns and does not support --wide or --cols", cmd.verb)
	}
	q := engine.AcceleratorSignalsQuery{
		Namespace:    ns,
		IncludeTierB: true,
	}
	if mode == "tpu" {
		q.Kind = engine.AccelGoogleTPU
	}
	sig, err := o.collectAcceleratorSignals(ctx, reader, q)
	if err != nil {
		return nil, err
	}
	scrubbed := o.scrubAcceleratorSignals(sig)

	var (
		view    *engine.ViewSpec
		viewKey string
	)
	switch mode {
	case "gpu":
		view = engine.FormatGPUListView(scrubbed, ns, tier0Mode)
		viewKey = "gpu"
	case "tpu":
		view = engine.FormatTPUListView(scrubbed, ns, tier0Mode)
		viewKey = "tpu"
	default:
		view = engine.FormatAccelListView(scrubbed, ns, tier0Mode)
		viewKey = "accel"
	}
	o.scrubDashNetView(view)
	if cmd.hasSort {
		view = engine.SortDynamicTableView(view, engine.ParseSortSpec(cmd.sortSpec))
	}
	o.cacheFixedSortableView(ctxName, viewKey, view)
	o.syncWorkspaceView(view)
	return view, nil
}

func (o *Orchestrator) collectAcceleratorSignals(ctx context.Context, reader engine.ClusterReader, q engine.AcceleratorSignalsQuery) (*engine.AcceleratorSignals, error) {
	if atp, ok := engine.AsAcceleratorTelemetryProvider(reader); ok {
		sig, err := atp.AcceleratorSignals(ctx, q)
		if err == nil {
			return sig, nil
		}
		if errors.Is(err, context.Canceled) {
			return nil, err
		}
		// Degrade cleanly to Tier-A inventory while preserving the scrubbed provider error.
		fallback, fbErr := signals.CollectTierAAcceleratorSignals(ctx, reader, o.deps.Scrubber, q)
		if fbErr != nil || fallback == nil {
			fallback = &engine.AcceleratorSignals{
				Namespace: q.Namespace,
				Source:    "unavailable",
			}
		}
		fallback.DegradedSources = append(fallback.DegradedSources, scrubFindingText(o.deps.Scrubber, err.Error()))
		return fallback, nil
	}
	return signals.CollectTierAAcceleratorSignals(ctx, reader, o.deps.Scrubber, q)
}

func (o *Orchestrator) scrubAcceleratorSignals(sig *engine.AcceleratorSignals) *engine.AcceleratorSignals {
	cp := engine.CloneAcceleratorSignals(sig)
	if cp == nil {
		return nil
	}
	scrub := func(s string) string {
		return scrubFindingText(o.deps.Scrubber, s)
	}
	cp.Namespace = scrub(cp.Namespace)
	cp.Source = scrub(cp.Source)
	for k, t := range cp.Summary.ByKind {
		for i, m := range t.Models {
			t.Models[i] = scrub(m)
		}
		cp.Summary.ByKind[k] = t
	}
	for i := range cp.Nodes {
		n := &cp.Nodes[i]
		n.Name = scrub(n.Name)
		n.Zone = scrub(n.Zone)
		n.Model = scrub(n.Model)
		n.MachineType = scrub(n.MachineType)
		n.ProvisioningRequest = scrub(n.ProvisioningRequest)
		n.TPUSlice = scrub(n.TPUSlice)
		n.TPUTopology = scrub(n.TPUTopology)
		n.TPUWorkerID = scrub(n.TPUWorkerID)
		n.HealthSummary = scrub(n.HealthSummary)
		if len(n.MIGProfiles) > 0 {
			cleanMIG := make(map[string]int64, len(n.MIGProfiles))
			for mk, mv := range n.MIGProfiles {
				cleanMIG[scrub(mk)] = mv
			}
			n.MIGProfiles = cleanMIG
		}
		o.scrubTPUPartitions(n.DynamicPartitions)
	}
	for i := range cp.TPUSlices {
		s := &cp.TPUSlices[i]
		s.Slice = scrub(s.Slice)
		s.Accelerator = scrub(s.Accelerator)
		s.Topology = scrub(s.Topology)
		s.ProvisioningRequest = scrub(s.ProvisioningRequest)
		s.Status = scrub(s.Status)
		o.scrubTPUPartitions(s.DynamicPartitions)
	}
	for i := range cp.Devices {
		d := &cp.Devices[i]
		d.Node = scrub(d.Node)
		d.Namespace = scrub(d.Namespace)
		d.Pod = scrub(d.Pod)
		d.Container = scrub(d.Container)
		d.DeviceID = scrub(d.DeviceID)
		d.MIGProfile = scrub(d.MIGProfile)
		d.Source = scrub(d.Source)
		for j, tr := range d.ThrottleReasons {
			d.ThrottleReasons[j] = scrub(tr)
		}
	}
	for i := range cp.Inference {
		inf := &cp.Inference[i]
		inf.Namespace = scrub(inf.Namespace)
		inf.Pod = scrub(inf.Pod)
		inf.Runtime = scrub(inf.Runtime)
	}
	for i := range cp.AILogSignals {
		cp.AILogSignals[i].Category = scrub(cp.AILogSignals[i].Category)
		cp.AILogSignals[i].Sample = scrub(cp.AILogSignals[i].Sample)
	}
	for i := range cp.DegradedSources {
		cp.DegradedSources[i] = scrub(cp.DegradedSources[i])
	}
	return cp
}

func (o *Orchestrator) scrubTPUPartitions(parts []engine.TPUDynamicPartition) {
	for i := range parts {
		parts[i].Shape = scrubFindingText(o.deps.Scrubber, parts[i].Shape)
		parts[i].PartitionID = scrubFindingText(o.deps.Scrubber, parts[i].PartitionID)
		parts[i].State = scrubFindingText(o.deps.Scrubber, parts[i].State)
		for j, n := range parts[i].Nodes {
			parts[i].Nodes[j] = scrubFindingText(o.deps.Scrubber, n)
		}
	}
}

func (o *Orchestrator) getSessionOverride(key sessionViewKey) (sessionViewOverride, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if o.sessionViews == nil {
		return sessionViewOverride{}, false
	}
	ov, ok := o.sessionViews[key]
	if !ok || ov == nil {
		return sessionViewOverride{}, false
	}
	cp := sessionViewOverride{
		wide:    ov.wide,
		hasCols: ov.hasCols,
		columns: slices.Clone(ov.columns),
	}
	if ov.sort != nil {
		sc := *ov.sort
		cp.sort = &sc
	}
	return cp, true
}

func (o *Orchestrator) setSessionOverride(key sessionViewKey, ov *sessionViewOverride) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if ov == nil {
		delete(o.sessionViews, key)
		return
	}
	if o.sessionViews == nil {
		o.sessionViews = make(map[sessionViewKey]*sessionViewOverride)
	}
	cp := &sessionViewOverride{
		wide:    ov.wide,
		hasCols: ov.hasCols,
		columns: slices.Clone(ov.columns),
	}
	if ov.sort != nil {
		sc := *ov.sort
		cp.sort = &sc
	}
	o.sessionViews[key] = cp
}

func (o *Orchestrator) getViewsConfigs() (kaisViews, k9sViews *config.ViewsConfig) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.viewsCfg.Clone(), o.k9sViews.Clone()
}

func (o *Orchestrator) renderResourceList(ctx context.Context, title string, gvr engine.GVR, listNS, ctxName string, reader engine.ClusterReader, cmd parsedCommand) (*engine.ViewSpec, error) {
	clusterScoped := engine.IsClusterScopedGVR(gvr)
	if clusterScoped {
		listNS = ""
	}
	allNS := !clusterScoped && listNS == ""
	epoch := o.liveContextEpoch()
	gvrKey := canonicalGVRKey(gvr)
	sessKey := sessionViewKey{
		ctx:   ctxName,
		epoch: epoch,
		gvr:   gvrKey,
		ns:    listNS,
		allNS: allNS,
	}

	kaisViews, k9sViews := o.getViewsConfigs()
	var wide, hasCols bool
	var cols []string
	var sortSpec *engine.SortSpec

	if setting, ok := config.ResolveViewSetting(gvrKey, listNS, kaisViews, k9sViews); ok {
		if len(setting.Columns) > 0 {
			cols = slices.Clone(setting.Columns)
			hasCols = true
		}
		if setting.SortColumn != "" {
			sp := engine.ParseSortSpec(setting.SortColumn)
			sortSpec = &sp
		}
	}

	if ov, ok := o.getSessionOverride(sessKey); ok {
		wide = ov.wide
		if ov.hasCols {
			cols = slices.Clone(ov.columns)
			hasCols = true
		}
		if ov.sort != nil {
			sc := *ov.sort
			sortSpec = &sc
		}
	}

	if cmd.wide {
		wide = true
	}
	if cmd.hasCols {
		cols = splitColumnsCSV(cmd.colsSpec)
		hasCols = true
	}
	if cmd.hasSort {
		sp := engine.ParseSortSpec(cmd.sortSpec)
		sortSpec = &sp
	}

	if hasSecretColumnViolation(gvr, cols) {
		return nil, errors.New("custom Secret columns violate Secret metadata allowlist")
	}

	var explicitCols []string
	if hasCols {
		explicitCols = cols
	}
	needMetrics := engine.ViewNeedsMetrics(gvr, allNS, wide, explicitCols)
	runMetrics := false
	if needMetrics {
		o.refreshServerVersionIfNeeded(ctx, ctxName, reader)
		runMetrics = !o.isMetricsServerUnavailable()
	}

	var (
		docs             []engine.ResourceDoc
		listMeta         engine.ListMeta
		listErr          error
		metricsSnap      *engine.MetricsSnapshot
		metricsAttempted bool
	)
	listFn := func() {
		if br, ok := engine.AsBoundedListReader(reader); ok {
			docs, listMeta, listErr = br.ListBounded(ctx, gvr, engine.ListOptions{Namespace: listNS})
			return
		}
		docs, listErr = reader.List(ctx, gvr, engine.ListOptions{Namespace: listNS})
		listMeta.ItemCount = len(docs)
	}
	if runMetrics {
		metricsAttempted = true
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			listFn()
		}()
		go func() {
			defer wg.Done()
			mCtx, mCancel := context.WithTimeout(ctx, metricsFetchTimeout)
			defer mCancel()
			if ms, err := reader.Metrics(mCtx, listNS); err == nil && ms != nil && ms.Available {
				metricsSnap = ms
			}
		}()
		wg.Wait()
	} else {
		listFn()
	}
	if listErr != nil {
		return nil, listErr
	}

	view := engine.FormatResourceTableWithOptions(title, gvr, docs, engine.ResourceTableOptions{
		Tier:              engine.TierLocalFast,
		RouterMode:        tier0Mode,
		AllNamespaces:     allNS,
		HasNamespaceScope: true,
		Namespace:         listNS,
		Wide:              wide,
		Columns:           explicitCols,
		Sort:              sortSpec,
		Metrics:           metricsSnap,
		ScrubCell:         o.scrubCellFn(),
	})
	appendTruncationSubtitle(view, listMeta.Truncated, listMeta.ItemCount)

	snap := &tableSnapshot{
		key: tableSnapshotKey{
			ctx:   ctxName,
			epoch: epoch,
			gvr:   gvrKey,
			ns:    listNS,
			allNS: allNS,
		},
		title:            title,
		gvr:              gvr,
		ns:               listNS,
		allNS:            allNS,
		docs:             docs,
		metrics:          metricsSnap,
		metricsAttempted: metricsAttempted,
		truncated:        listMeta.Truncated,
		truncatedCount:   listMeta.ItemCount,
		wide:             wide,
		hasCols:          hasCols,
		columns:          explicitCols,
		sort:             view.TableMeta.Sort,
	}
	o.cacheTableSnapshot(snap)
	o.syncWorkspaceView(view)
	return view, nil
}

func (o *Orchestrator) handleAuditListWithOptions(opts engine.AuditTableOptions) (*engine.ViewSpec, error) {
	if o.deps.PolicyGate == nil {
		return nil, errors.New("policy gate not configured")
	}
	activeCtx := o.liveContext()
	epoch := o.liveContextEpoch()
	rows, warnings, err := o.deps.PolicyGate.ListUndoable(activeCtx, 50)
	if err != nil {
		return nil, err
	}

	sessKey := sessionViewKey{ctx: activeCtx, epoch: epoch, isAudit: true}
	kaisViews, k9sViews := o.getViewsConfigs()

	wide := opts.Wide
	hasCols := len(opts.Columns) > 0
	cols := slices.Clone(opts.Columns)
	sortSpec := opts.Sort

	if !hasCols && !wide && sortSpec == nil {
		if setting, ok := config.ResolveViewSetting("audit", "", kaisViews, k9sViews); ok {
			if len(setting.Columns) > 0 {
				cols = slices.Clone(setting.Columns)
				hasCols = true
			}
			if setting.SortColumn != "" {
				sp := engine.ParseSortSpec(setting.SortColumn)
				sortSpec = &sp
			}
		}
		if ov, ok := o.getSessionOverride(sessKey); ok {
			wide = ov.wide
			if ov.hasCols {
				cols = slices.Clone(ov.columns)
				hasCols = true
			}
			if ov.sort != nil {
				sc := *ov.sort
				sortSpec = &sc
			}
		}
	}

	var explicitCols []string
	if hasCols {
		explicitCols = cols
	}
	view := engine.FormatAuditTableWithOptions(activeCtx, rows, warnings, engine.AuditTableOptions{
		RouterMode: tier0Mode,
		Wide:       wide,
		Columns:    explicitCols,
		Sort:       sortSpec,
		Now:        opts.Now,
		ScrubCell:  o.scrubCellFn(),
	})

	snap := &tableSnapshot{
		key: tableSnapshotKey{
			ctx:     activeCtx,
			epoch:   epoch,
			isAudit: true,
		},
		isAudit:       true,
		auditCtx:      activeCtx,
		auditRows:     rows,
		auditWarnings: warnings,
		wide:          wide,
		hasCols:       hasCols,
		columns:       explicitCols,
		sort:          view.TableMeta.Sort,
	}
	o.cacheTableSnapshot(snap)
	o.syncWorkspaceView(view)
	return view, nil
}

func (o *Orchestrator) handleWideCommand(ctx context.Context, input string) (*engine.ViewSpec, error) {
	scope, err := parseViewScopeFlags(input)
	if err != nil {
		return nil, err
	}
	ctxName := o.liveContext()
	epoch := o.liveContextEpoch()
	snap, err := o.resolveSnapshot(ctxName, epoch, scope)
	if err != nil {
		return nil, err
	}
	if snap.fixedView != nil {
		return nil, errors.New("fixed diagnostic view does not support wide mode")
	}

	targetWide := !snap.wide
	if len(scope.rest) > 0 {
		arg := strings.ToLower(strings.TrimSpace(scope.rest[0]))
		switch arg {
		case "on", "true":
			targetWide = true
		case "off", "false":
			targetWide = false
		default:
			return nil, fmt.Errorf("unknown :wide argument %q (expected on/off or empty toggle)", scope.rest[0])
		}
	}
	snap.wide = targetWide
	return o.applyAndRenderSnapshot(ctx, snap)
}

func (o *Orchestrator) handleSortCommand(input string) (*engine.ViewSpec, error) {
	scope, err := parseViewScopeFlags(input)
	if err != nil {
		return nil, err
	}
	ctxName := o.liveContext()
	epoch := o.liveContextEpoch()
	snap, err := o.resolveSnapshot(ctxName, epoch, scope)
	if err != nil {
		return nil, err
	}

	nextSort := nextSortFromTokens(snapSort(snap), scope.rest)
	if snap.fixedView != nil {
		sorted := engine.SortDynamicTableView(snap.fixedView, nextSort)
		snap.fixedView = sorted
		o.cacheTableSnapshot(snap)
		o.syncWorkspaceView(sorted)
		return sorted, nil
	}

	snap.sort = &nextSort
	return o.applyAndRenderSnapshot(context.Background(), snap)
}

func (o *Orchestrator) handleColsCommand(ctx context.Context, input string) (*engine.ViewSpec, error) {
	scope, err := parseViewScopeFlags(input)
	if err != nil {
		return nil, err
	}
	ctxName := o.liveContext()
	epoch := o.liveContextEpoch()
	snap, err := o.resolveSnapshot(ctxName, epoch, scope)
	if err != nil {
		return nil, err
	}
	if snap.fixedView != nil {
		return nil, errors.New("fixed diagnostic view does not support column customization")
	}

	tokens := scope.rest
	if len(tokens) == 0 && !scope.hasColumnsFlag {
		return o.renderCachedSnapshotOnly(ctx, snap), nil
	}

	action := ""
	if len(tokens) > 0 {
		action = strings.ToLower(strings.TrimSpace(tokens[0]))
	}
	sessKey := snapshotSessionKey(snap)

	switch action {
	case "reset":
		o.setSessionOverride(sessKey, nil)
		kaisViews, k9sViews := o.getViewsConfigs()
		snap.wide = false
		snap.hasCols = false
		snap.columns = nil
		snap.sort = nil
		viewKey := "audit"
		ns := ""
		if !snap.isAudit {
			viewKey = snap.key.gvr
			ns = snap.ns
		}
		if setting, ok := config.ResolveViewSetting(viewKey, ns, kaisViews, k9sViews); ok {
			if len(setting.Columns) > 0 {
				snap.columns = slices.Clone(setting.Columns)
				snap.hasCols = true
			}
			if setting.SortColumn != "" {
				sp := engine.ParseSortSpec(setting.SortColumn)
				snap.sort = &sp
			}
		}
		return o.renderAndCacheSnapshot(ctx, snap)

	case "save":
		if scope.hasColumnsFlag {
			parsed := splitColumnsCSV(scope.columnsCSV)
			if len(parsed) == 0 {
				return nil, errors.New(":cols save --columns requires at least one column")
			}
			if !snap.isAudit && hasSecretColumnViolation(snap.gvr, parsed) {
				return nil, errors.New("custom Secret columns violate Secret metadata allowlist")
			}
			snap.wide = false
			snap.hasCols = true
			snap.columns = parsed
		}
		specs := o.activeColumnSpecsForSnapshot(snap)
		if len(specs) == 0 {
			return nil, errors.New("cannot save empty column set")
		}
		sortColStr := ""
		if snap.sort != nil && snap.sort.Column != "" {
			dir := "desc"
			if snap.sort.Ascending {
				dir = "asc"
			}
			sortColStr = snap.sort.Column + ":" + dir
		}
		saveKey := snapshotSaveKey(snap)
		o.mu.RLock()
		saveDir := o.viewsDir
		currViews := o.viewsCfg.Clone()
		o.mu.RUnlock()
		if strings.TrimSpace(saveDir) == "" {
			saveDir = config.DefaultConfigDir()
		}
		nextViews := config.MergeViewSetting(currViews, saveKey, &config.ViewSetting{
			Columns:    specs,
			SortColumn: sortColStr,
		})
		if err := config.SaveViewsAtomic(saveDir, nextViews); err != nil {
			return nil, err
		}
		o.mu.Lock()
		o.viewsCfg = nextViews
		o.mu.Unlock()
		return o.applyAndRenderSnapshot(ctx, snap)

	case "set":
		rawCSV := strings.Join(tokens[1:], ",")
		if scope.hasColumnsFlag {
			rawCSV = scope.columnsCSV
		}
		cols := splitColumnsCSV(rawCSV)
		if len(cols) == 0 {
			return nil, errors.New(":cols set requires at least one column")
		}
		if !snap.isAudit && hasSecretColumnViolation(snap.gvr, cols) {
			return nil, errors.New("custom Secret columns violate Secret metadata allowlist")
		}
		snap.wide = false
		snap.hasCols = true
		snap.columns = cols
		return o.applyAndRenderSnapshot(ctx, snap)

	default:
		if scope.hasColumnsFlag {
			cols := splitColumnsCSV(scope.columnsCSV)
			if !snap.isAudit && hasSecretColumnViolation(snap.gvr, cols) {
				return nil, errors.New("custom Secret columns violate Secret metadata allowlist")
			}
			snap.wide = false
			snap.hasCols = true
			snap.columns = cols
			return o.applyAndRenderSnapshot(ctx, snap)
		}
		updatedCols, err := o.applyColumnDeltas(snap, tokens)
		if err != nil {
			return nil, err
		}
		snap.wide = false
		snap.hasCols = true
		snap.columns = updatedCols
		return o.applyAndRenderSnapshot(ctx, snap)
	}
}

func (o *Orchestrator) applyColumnDeltas(snap *tableSnapshot, tokens []string) ([]string, error) {
	if len(tokens) == 1 && !strings.HasPrefix(tokens[0], "+") && !strings.HasPrefix(tokens[0], "-") &&
		strings.Contains(tokens[0], ",") {
		cols := splitColumnsCSV(tokens[0])
		if !snap.isAudit && hasSecretColumnViolation(snap.gvr, cols) {
			return nil, errors.New("custom Secret columns violate Secret metadata allowlist")
		}
		return cols, nil
	}

	opts := o.currentAvailableOptions(snap)
	var specs []string
	fixedByKey := make(map[string]bool)
	for _, opt := range opts {
		fixedByKey[strings.ToLower(opt.Name)] = opt.Fixed
		fixedByKey[strings.ToLower(opt.Key)] = opt.Fixed
		if opt.Visible {
			if opt.CustomSpec != "" {
				specs = append(specs, opt.CustomSpec)
			} else {
				specs = append(specs, opt.Name)
			}
		}
	}

	addOne := func(spec string) error {
		trimmed := strings.TrimSpace(spec)
		if trimmed == "" {
			return nil
		}
		if strings.Contains(trimmed, ":") {
			hdr, path, err := engine.ParseCustomColumnSpec(trimmed)
			if err != nil {
				return err
			}
			if !snap.isAudit && isSecretGVRCheck(snap.gvr) && !engine.IsAllowedSecretPath(path) {
				return fmt.Errorf("secret custom column %q violates metadata allowlist", hdr)
			}
			norm := strings.ToLower(hdr)
			for _, cur := range specs {
				if strings.ToLower(colSpecName(cur)) == norm {
					return nil
				}
			}
			specs = append(specs, trimmed)
			return nil
		}
		norm := strings.ToLower(trimmed)
		for _, cur := range specs {
			if strings.ToLower(colSpecName(cur)) == norm {
				return nil
			}
		}
		for _, opt := range opts {
			if strings.ToLower(opt.Name) == norm || strings.ToLower(opt.Key) == norm {
				specs = append(specs, opt.Name)
				return nil
			}
		}
		return fmt.Errorf("unknown column %q", trimmed)
	}

	removeOne := func(name string) error {
		norm := strings.ToLower(strings.TrimSpace(name))
		if fixedByKey[norm] {
			return fmt.Errorf("cannot hide fixed column %q", name)
		}
		next := make([]string, 0, len(specs))
		removed := false
		for _, cur := range specs {
			cn := strings.ToLower(colSpecName(cur))
			if cn == norm {
				removed = true
				continue
			}
			next = append(next, cur)
		}
		if !removed {
			return fmt.Errorf("column %q is not currently active", name)
		}
		if len(next) == 0 {
			return errors.New("cannot remove the last visible column")
		}
		specs = next
		return nil
	}

	for i := 0; i < len(tokens); i++ {
		tok := strings.TrimSpace(tokens[i])
		switch {
		case strings.EqualFold(tok, "add"):
			if i+1 >= len(tokens) {
				return nil, errors.New(":cols add requires a column spec")
			}
			i++
			if err := addOne(tokens[i]); err != nil {
				return nil, err
			}
		case strings.EqualFold(tok, "del") || strings.EqualFold(tok, "rm"):
			if i+1 >= len(tokens) {
				return nil, errors.New(":cols del requires a column name")
			}
			i++
			if err := removeOne(tokens[i]); err != nil {
				return nil, err
			}
		case strings.HasPrefix(tok, "+"):
			if err := addOne(strings.TrimPrefix(tok, "+")); err != nil {
				return nil, err
			}
		case strings.HasPrefix(tok, "-"):
			if err := removeOne(strings.TrimPrefix(tok, "-")); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("unexpected :cols token %q (use +col, -col, set, reset, or save)", tok)
		}
	}
	return specs, nil
}

func colSpecName(spec string) string {
	if h, _, ok := strings.Cut(spec, ":"); ok {
		return strings.TrimSpace(h)
	}
	return strings.TrimSpace(spec)
}

func (o *Orchestrator) currentAvailableOptions(snap *tableSnapshot) []engine.ColumnOption {
	view := o.renderCachedSnapshotOnly(context.Background(), snap)
	if view != nil && view.TableMeta != nil {
		return view.TableMeta.Available
	}
	return nil
}

func (o *Orchestrator) activeColumnSpecsForSnapshot(snap *tableSnapshot) []string {
	var cols []string
	if snap.hasCols {
		cols = slices.Clone(snap.columns)
	} else {
		opts := o.currentAvailableOptions(snap)
		for _, opt := range opts {
			if opt.Visible {
				if opt.CustomSpec != "" {
					cols = append(cols, opt.CustomSpec)
				} else {
					cols = append(cols, opt.Name)
				}
			}
		}
	}
	return cols
}

func (o *Orchestrator) applyAndRenderSnapshot(ctx context.Context, snap *tableSnapshot) (*engine.ViewSpec, error) {
	o.setSessionOverride(snapshotSessionKey(snap), &sessionViewOverride{
		wide:    snap.wide,
		hasCols: snap.hasCols,
		columns: slices.Clone(snap.columns),
		sort:    snap.sort,
	})
	return o.renderAndCacheSnapshot(ctx, snap)
}

func (o *Orchestrator) renderAndCacheSnapshot(ctx context.Context, snap *tableSnapshot) (*engine.ViewSpec, error) {
	if !snap.isAudit && !snap.metricsAttempted {
		var explicitCols []string
		if snap.hasCols {
			explicitCols = snap.columns
		}
		if engine.ViewNeedsMetrics(snap.gvr, snap.allNS, snap.wide, explicitCols) {
			if ctxName, reader, err := o.active(); err == nil && reader != nil {
				o.refreshServerVersionIfNeeded(ctx, ctxName, reader)
				if !o.isMetricsServerUnavailable() {
					snap.metricsAttempted = true
					mCtx, mCancel := context.WithTimeout(ctx, metricsFetchTimeout)
					if ms, mErr := reader.Metrics(mCtx, snap.ns); mErr == nil && ms != nil && ms.Available {
						snap.metrics = ms
					}
					mCancel()
				}
			}
		}
	}
	view := o.renderCachedSnapshotOnly(ctx, snap)
	if view.TableMeta != nil && view.TableMeta.Sort != nil {
		sc := *view.TableMeta.Sort
		snap.sort = &sc
	}
	o.cacheTableSnapshot(snap)
	o.syncWorkspaceView(view)
	return view, nil
}

func (o *Orchestrator) renderCachedSnapshotOnly(_ context.Context, snap *tableSnapshot) *engine.ViewSpec {
	var explicitCols []string
	if snap.hasCols {
		explicitCols = snap.columns
	}
	if snap.isAudit {
		return engine.FormatAuditTableWithOptions(snap.auditCtx, snap.auditRows, snap.auditWarnings, engine.AuditTableOptions{
			RouterMode: tier0Mode,
			Wide:       snap.wide,
			Columns:    explicitCols,
			Sort:       snap.sort,
			ScrubCell:  o.scrubCellFn(),
		})
	}
	view := engine.FormatResourceTableWithOptions(snap.title, snap.gvr, snap.docs, engine.ResourceTableOptions{
		Tier:              engine.TierLocalFast,
		RouterMode:        tier0Mode,
		AllNamespaces:     snap.allNS,
		HasNamespaceScope: true,
		Namespace:         snap.ns,
		Wide:              snap.wide,
		Columns:           explicitCols,
		Sort:              snap.sort,
		Metrics:           snap.metrics,
		ScrubCell:         o.scrubCellFn(),
	})
	appendTruncationSubtitle(view, snap.truncated, snap.truncatedCount)
	return view
}

func appendTruncationSubtitle(view *engine.ViewSpec, truncated bool, count int) {
	if view == nil || !truncated {
		return
	}
	if count <= 0 {
		count = len(view.Rows)
	}
	notice := fmt.Sprintf("showing %d+ items — narrow namespace or filter", count)
	if strings.Contains(view.Subtitle, notice) {
		return
	}
	if strings.TrimSpace(view.Subtitle) == "" {
		view.Subtitle = notice
		return
	}
	view.Subtitle = view.Subtitle + " | " + notice
}

func snapshotSessionKey(snap *tableSnapshot) sessionViewKey {
	return sessionViewKey{
		ctx:     snap.key.ctx,
		epoch:   snap.key.epoch,
		gvr:     snap.key.gvr,
		ns:      snap.ns,
		allNS:   snap.allNS,
		isAudit: snap.isAudit,
	}
}

func snapshotSaveKey(snap *tableSnapshot) string {
	if snap.isAudit {
		return "audit"
	}
	base := canonicalGVRKey(snap.gvr)
	if !snap.allNS && snap.ns != "" && !engine.IsClusterScopedGVR(snap.gvr) {
		return base + "@" + snap.ns
	}
	return base
}

func snapSort(snap *tableSnapshot) *engine.SortSpec {
	if snap.fixedView != nil && snap.fixedView.TableMeta != nil {
		return snap.fixedView.TableMeta.Sort
	}
	return snap.sort
}

func nextSortFromTokens(cur *engine.SortSpec, tokens []string) engine.SortSpec {
	ascDefault := true
	if cur != nil {
		ascDefault = cur.Ascending
	}
	if len(tokens) == 0 {
		if cur == nil {
			return engine.SortSpec{Column: "NAME", Ascending: true}
		}
		return engine.SortSpec{Column: cur.Column, Ascending: !cur.Ascending}
	}
	if len(tokens) == 1 {
		tok := strings.TrimSpace(tokens[0])
		low := strings.ToLower(tok)
		if low == "asc" || low == "desc" {
			col := "NAME"
			if cur != nil && cur.Column != "" {
				col = cur.Column
			}
			return engine.SortSpec{Column: col, Ascending: low == "asc"}
		}
		if strings.Contains(tok, ":") {
			return engine.ParseSortSpec(tok)
		}
		asc := true
		if cur != nil && strings.EqualFold(cur.Column, tok) {
			asc = !cur.Ascending
		}
		return engine.SortSpec{Column: tok, Ascending: asc}
	}
	col := strings.TrimSpace(tokens[0])
	dir := strings.ToLower(strings.TrimSpace(tokens[1]))
	if dir == "asc" {
		return engine.SortSpec{Column: col, Ascending: true}
	}
	if dir == "desc" {
		return engine.SortSpec{Column: col, Ascending: false}
	}
	return engine.SortSpec{Column: col, Ascending: ascDefault}
}

func parseViewScopeFlags(input string) (viewScopeFlags, error) {
	fields := strings.Fields(strings.TrimSpace(input))
	var out viewScopeFlags
	for i := 1; i < len(fields); i++ {
		f := fields[i]
		switch {
		case f == "--view":
			if i+1 >= len(fields) {
				return out, errors.New("flag --view requires a value")
			}
			out.hasExplicitScope = true
			out.viewKey = fields[i+1]
			i++
		case strings.HasPrefix(f, "--view="):
			out.hasExplicitScope = true
			out.viewKey = strings.TrimPrefix(f, "--view=")
		case f == "--gvr":
			if i+1 >= len(fields) {
				return out, errors.New("flag --gvr requires a value")
			}
			out.hasExplicitScope = true
			out.gvr = fields[i+1]
			i++
		case strings.HasPrefix(f, "--gvr="):
			out.hasExplicitScope = true
			out.gvr = strings.TrimPrefix(f, "--gvr=")
		case f == "-n" || f == "--ns" || f == "--namespace":
			if i+1 >= len(fields) {
				return out, fmt.Errorf("flag %s requires a namespace value", f)
			}
			out.hasExplicitScope = true
			out.hasNS = true
			out.ns = normalizeNamespace(fields[i+1])
			out.allNS = out.ns == ""
			i++
		case f == "-A" || f == "--all-ns" || f == "--all-namespaces":
			out.hasExplicitScope = true
			out.hasNS = true
			out.ns = ""
			out.allNS = true
		case f == "--audit":
			out.hasExplicitScope = true
			out.isAudit = true
		case f == "--columns" || f == "--cols":
			if i+1 >= len(fields) {
				return out, fmt.Errorf("flag %s requires a column list", f)
			}
			out.hasColumnsFlag = true
			out.columnsCSV = fields[i+1]
			i++
		case strings.HasPrefix(f, "--columns="):
			out.hasColumnsFlag = true
			out.columnsCSV = strings.TrimPrefix(f, "--columns=")
		case strings.HasPrefix(f, "--cols="):
			out.hasColumnsFlag = true
			out.columnsCSV = strings.TrimPrefix(f, "--cols=")
		default:
			out.rest = append(out.rest, f)
		}
	}
	return out, nil
}

func isSecretGVRCheck(gvr engine.GVR) bool {
	return strings.EqualFold(strings.TrimSpace(gvr.Resource), "secrets") && strings.TrimSpace(gvr.Group) == ""
}

func hasSecretColumnViolation(gvr engine.GVR, cols []string) bool {
	if !isSecretGVRCheck(gvr) {
		return false
	}
	for _, raw := range cols {
		trimmed := strings.TrimSpace(raw)
		if !strings.Contains(trimmed, ":") {
			continue
		}
		_, path, err := engine.ParseCustomColumnSpec(trimmed)
		if err != nil || !engine.IsAllowedSecretPath(path) {
			return true
		}
	}
	return false
}
