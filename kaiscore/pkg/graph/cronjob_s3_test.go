package graph_test

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/graph"
)

type batchStubReader struct {
	docsByRes map[string][]engine.ResourceDoc
	errByRes  map[string]error
	flows     *engine.FlowSnapshot
}

func (b *batchStubReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	return &engine.ServerCapabilities{}, nil
}
func (b *batchStubReader) ResolveGVR(_ context.Context, k string) (engine.GVR, error) {
	return engine.GVR{Version: "v1", Resource: k}, nil
}
func (b *batchStubReader) PreferredGVR(_ context.Context, c ...engine.GVR) (engine.GVR, bool, error) {
	if len(c) == 0 {
		return engine.GVR{}, false, nil
	}
	return c[0], true, nil
}
func (b *batchStubReader) Get(context.Context, engine.GVR, string, string) (*engine.ResourceDoc, error) {
	return &engine.ResourceDoc{}, nil
}
func (b *batchStubReader) List(_ context.Context, gvr engine.GVR, _ engine.ListOptions) ([]engine.ResourceDoc, error) {
	if err := b.errByRes[gvr.Resource]; err != nil {
		return nil, err
	}
	return b.docsByRes[gvr.Resource], nil
}
func (b *batchStubReader) Describe(context.Context, engine.GVR, string, string) (string, error) {
	return "", nil
}
func (b *batchStubReader) PodLogs(context.Context, string, string, string, engine.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}
func (b *batchStubReader) Metrics(context.Context, string) (*engine.MetricsSnapshot, error) {
	return &engine.MetricsSnapshot{}, nil
}
func (b *batchStubReader) CanI(context.Context, string, engine.GVR, string, string) (bool, error) {
	return true, nil
}
func (b *batchStubReader) DryRunPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.PatchPreview, error) {
	return &engine.PatchPreview{}, nil
}
func (b *batchStubReader) ApplyPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.ResourceDoc, error) {
	return &engine.ResourceDoc{}, nil
}
func (b *batchStubReader) Close() {}

type batchFlowStubReader struct {
	*batchStubReader
}

func (b *batchFlowStubReader) GetFlows(context.Context, engine.FlowQuery) (*engine.FlowSnapshot, error) {
	return b.flows, nil
}

func TestGraphBuildsCronJobJobPodEdgesAndUnwrapsSnapshotFlowProvider(t *testing.T) {
	t.Parallel()

	stub := &batchFlowStubReader{
		batchStubReader: &batchStubReader{
			docsByRes: map[string][]engine.ResourceDoc{
				"cronjobs": {
					{
						Ref:  engine.ResourceRef{Group: "batch", Version: "v1", Resource: "cronjobs", Namespace: "batch", Name: "nightly-etl"},
						Kind: "CronJob",
					},
				},
				"jobs": {
					{
						Ref:  engine.ResourceRef{Group: "batch", Version: "v1", Resource: "jobs", Namespace: "batch", Name: "nightly-etl-28901"},
						Kind: "Job",
						OwnerRefs: []engine.OwnerRef{
							{APIVersion: "batch/v1", Kind: "CronJob", Name: "nightly-etl", Controller: true},
						},
					},
				},
				"pods": {
					{
						Ref:  engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "batch", Name: "nightly-etl-28901-abc"},
						Kind: "Pod",
						OwnerRefs: []engine.OwnerRef{
							{APIVersion: "batch/v1", Kind: "Job", Name: "nightly-etl-28901", Controller: true},
						},
					},
				},
			},
			flows: &engine.FlowSnapshot{
				Available: true,
				Flows: []engine.NetworkFlow{
					{Verdict: "DROPPED", Source: "batch/nightly-etl-28901-abc", Destination: "api.example.com", Protocol: "TCP", Port: 443},
				},
			},
		},
	}

	cached := engine.NewSnapshotCacheReader(stub)
	g, err := graph.NewBuilder(cached).Build(context.Background(), "batch")
	if err != nil {
		t.Fatalf("Build failed: %v", err)
	}

	td := g.TopDown(engine.ResourceRef{Group: "batch", Version: "v1", Resource: "cronjobs", Namespace: "batch", Name: "nightly-etl"})
	hasEdge := func(from, to, rel string) bool {
		for _, e := range td.Edges {
			if e.From == from && e.To == to && e.Relation == rel {
				return true
			}
		}
		return false
	}

	if !hasEdge("cronjobs/batch/nightly-etl", "jobs/batch/nightly-etl-28901", "owns") {
		t.Fatalf("missing CronJob -[owns]-> Job edge: %+v", td.Edges)
	}
	if !hasEdge("jobs/batch/nightly-etl-28901", "pods/batch/nightly-etl-28901-abc", "owns") {
		t.Fatalf("missing Job -[owns]-> Pod edge: %+v", td.Edges)
	}
	if !hasEdge("cronjobs/batch/nightly-etl", "pods/batch/nightly-etl-28901-abc", "manages") {
		t.Fatalf("missing CronJob -[manages]-> Pod edge: %+v", td.Edges)
	}
	// Verify NetworkFlowProvider was unwrapped through SnapshotCacheReader.
	hasDropFlow := false
	for _, e := range td.Edges {
		if e.Relation == "dropped-flow" {
			hasDropFlow = true
			break
		}
	}
	if !hasDropFlow {
		t.Fatalf("expected runtime dropped-flow edge unwrapped through SnapshotCacheReader: %+v", td.Edges)
	}
}

func TestGraphPartialCronJobForbiddenStillBuildsJobToPodEdgesUnderSnapshotCache(t *testing.T) {
	t.Parallel()

	stub := &batchStubReader{
		errByRes: map[string]error{
			"cronjobs": engine.ErrForbidden,
		},
		docsByRes: map[string][]engine.ResourceDoc{
			"jobs": {
				{
					Ref:  engine.ResourceRef{Group: "batch", Version: "v1", Resource: "jobs", Namespace: "batch", Name: "nightly-etl-28901"},
					Kind: "Job",
					OwnerRefs: []engine.OwnerRef{
						{APIVersion: "batch/v1", Kind: "CronJob", Name: "nightly-etl", Controller: true},
					},
				},
			},
			"pods": {
				{
					Ref:  engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "batch", Name: "nightly-etl-28901-abc"},
					Kind: "Pod",
					OwnerRefs: []engine.OwnerRef{
						{APIVersion: "batch/v1", Kind: "Job", Name: "nightly-etl-28901", Controller: true},
					},
				},
			},
		},
	}

	cached := engine.NewSnapshotCacheReader(stub)
	g, err := graph.NewBuilder(cached).Build(context.Background(), "batch")
	if err != nil {
		t.Fatalf("Build failed on partial CronJob 403: %v", err)
	}

	td := g.TopDown(engine.ResourceRef{Group: "batch", Version: "v1", Resource: "jobs", Namespace: "batch", Name: "nightly-etl-28901"})
	found := false
	for _, e := range td.Edges {
		if e.From == "jobs/batch/nightly-etl-28901" && e.To == "pods/batch/nightly-etl-28901-abc" && e.Relation == "owns" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected Job -[owns]-> Pod edge despite CronJob 403, got edges: %+v", td.Edges)
	}
}
