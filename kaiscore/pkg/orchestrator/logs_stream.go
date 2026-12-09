package orchestrator

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/signals"
)

const (
	hardMaxLogStreamPods = 8
	maxStreamLineBytes   = 64 * 1024
)

type streamTarget struct {
	pod       engine.ResourceRef
	container string
}

type openedLogStream struct {
	target streamTarget
	rc     io.ReadCloser
	once   sync.Once
}

func (s *openedLogStream) closeOnce() {
	if s == nil || s.rc == nil {
		return
	}
	s.once.Do(func() { _ = s.rc.Close() })
}

// StreamLogs opens a single-pod or bounded multi-pod (<= 8 pods, unhealthy prioritized) live or
// snapshot log stream, scrubbing every emitted line via redact.Scrubber and guaranteeing leak-free
// io.ReadCloser cleanup when ctx is cancelled.
func (o *Orchestrator) StreamLogs(ctx context.Context, opts engine.LogStreamOptions) (<-chan engine.LogStreamChunk, error) {
	o.syncContext()
	_, reader, err := o.active()
	if err != nil {
		return nil, err
	}
	target := opts.Target
	if strings.TrimSpace(target.Name) == "" {
		return nil, errors.New("logs stream requires a non-empty target")
	}
	if strings.TrimSpace(target.Resource) == "" {
		target.Resource = "pods"
		target.Version = "v1"
	}
	if strings.TrimSpace(target.Namespace) == "" {
		target.Namespace = o.Workspace().Namespace
	}
	if strings.TrimSpace(target.Namespace) == "" {
		return nil, fmt.Errorf("namespace required for logs %s/%s", target.Resource, target.Name)
	}

	maxPods := opts.MaxPods
	if maxPods <= 0 || maxPods > hardMaxLogStreamPods {
		maxPods = hardMaxLogStreamPods
	}

	isWorkload := !strings.EqualFold(strings.TrimSpace(target.Resource), "pods")
	var (
		selectedDocs []engine.ResourceDoc
		totalMatched int
		capWarning   string
	)
	if isWorkload {
		matched, mErr := resolveLogTargetPodsPrioritized(ctx, reader, target)
		if mErr != nil {
			return nil, mErr
		}
		totalMatched = len(matched)
		if len(matched) > maxPods {
			selectedDocs = matched[:maxPods]
			capWarning = fmt.Sprintf("streaming %d of %d pods (unhealthy prioritized)", maxPods, totalMatched)
		} else {
			selectedDocs = matched
		}
	} else {
		podDoc := engine.ResourceDoc{Ref: target}
		if got, gErr := reader.Get(ctx, engine.GVRPods, target.Namespace, target.Name); gErr == nil && got != nil {
			podDoc = *got
		}
		selectedDocs = []engine.ResourceDoc{podDoc}
		totalMatched = 1
	}

	var targets []streamTarget
	for _, podDoc := range selectedDocs {
		containers := resolveLogContainersForPod(podDoc, opts.Container, opts.AllContainers)
		for _, cName := range containers {
			targets = append(targets, streamTarget{pod: podDoc.Ref, container: cName})
		}
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("no log containers resolved for %s/%s", target.Resource, target.FQN())
	}

	tailLines := opts.TailLines
	if tailLines <= 0 {
		tailLines = maxLogTailLines
	}

	prefixLines := isWorkload || len(targets) > 1 || opts.AllContainers
	var (
		opened   []*openedLogStream
		initErrs []engine.LogStreamChunk
		firstErr error
	)
	for _, st := range targets {
		logOpts := engine.LogOptions{
			Container:     st.container,
			TailLines:     tailLines,
			SinceSeconds:  opts.SinceSeconds,
			Previous:      opts.Previous,
			Follow:        opts.Follow,
			Timestamps:    opts.Timestamps,
			AllContainers: false,
		}
		rc, openErr := reader.PodLogs(ctx, st.pod.Namespace, st.pod.Name, st.container, logOpts)
		if openErr != nil {
			scrubbedErr := scrubStreamErr(o.deps.Scrubber, openErr)
			if len(targets) == 1 {
				return nil, scrubbedErr
			}
			if firstErr == nil {
				firstErr = scrubbedErr
			}
			initErrs = append(initErrs, engine.LogStreamChunk{
				Pod:       st.pod.Name,
				Container: st.container,
				Line:      fmt.Sprintf("[stream error %s/%s: %s]", st.pod.Name, nonEmptyContainerLabel(st.container), scrubbedErr.Error()),
				Timestamp: time.Now().UTC(),
				EOF:       true,
				Err:       scrubbedErr,
			})
			continue
		}
		if rc == nil {
			continue
		}
		opened = append(opened, &openedLogStream{target: st, rc: rc})
	}
	if len(opened) == 0 {
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, fmt.Errorf("pod %s returned empty log stream", target.FQN())
	}

	out := make(chan engine.LogStreamChunk, 128)
	doneAll := make(chan struct{})

	// Cancel watcher closes every open ReadCloser immediately so blocked Read() calls exit without leaks.
	go func() {
		select {
		case <-ctx.Done():
			for _, s := range opened {
				s.closeOnce()
			}
		case <-doneAll:
		}
	}()

	go func() {
		defer close(out)
		defer close(doneAll)
		defer func() {
			for _, s := range opened {
				s.closeOnce()
			}
		}()

		if capWarning != "" {
			if !emitChunk(ctx, out, engine.LogStreamChunk{
				Line:      "[warning] " + capWarning,
				Timestamp: time.Now().UTC(),
			}) {
				return
			}
		}
		for _, ec := range initErrs {
			if !emitChunk(ctx, out, ec) {
				return
			}
		}

		var wg sync.WaitGroup
		wg.Add(len(opened))
		for _, stream := range opened {
			s := stream
			go func() {
				defer wg.Done()
				defer s.closeOnce()
				o.pumpLogStream(ctx, s, prefixLines, out)
			}()
		}
		wg.Wait()
	}()

	return out, nil
}

func (o *Orchestrator) pumpLogStream(ctx context.Context, s *openedLogStream, prefixLines bool, out chan<- engine.LogStreamChunk) {
	br := bufio.NewReaderSize(s.rc, 8192)
	cLabel := nonEmptyContainerLabel(s.target.container)
	for {
		line, err := readBoundedLine(br, maxStreamLineBytes)
		if line != "" {
			clean := o.deps.Scrubber.ScrubText(line)
			if prefixLines {
				clean = fmt.Sprintf("[%s/%s] %s", s.target.pod.Name, cLabel, clean)
			}
			if !emitChunk(ctx, out, engine.LogStreamChunk{
				Pod:       s.target.pod.Name,
				Container: s.target.container,
				Line:      clean,
				Timestamp: time.Now().UTC(),
			}) {
				return
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, io.EOF) {
				_ = emitChunk(ctx, out, engine.LogStreamChunk{
					Pod:       s.target.pod.Name,
					Container: s.target.container,
					Line:      fmt.Sprintf("[stream ended: %s/%s EOF]", s.target.pod.Name, cLabel),
					Timestamp: time.Now().UTC(),
					EOF:       true,
				})
				return
			}
			scrubbed := scrubStreamErr(o.deps.Scrubber, err)
			_ = emitChunk(ctx, out, engine.LogStreamChunk{
				Pod:       s.target.pod.Name,
				Container: s.target.container,
				Line:      fmt.Sprintf("[stream ended: %s]", scrubbed.Error()),
				Timestamp: time.Now().UTC(),
				EOF:       true,
				Err:       scrubbed,
			})
			return
		}
	}
}

func readBoundedLine(r *bufio.Reader, maxBytes int) (string, error) {
	var b strings.Builder
	for {
		frag, isPrefix, err := r.ReadLine()
		if len(frag) > 0 {
			remain := maxBytes - b.Len()
			if remain > 0 {
				if len(frag) > remain {
					b.Write(frag[:remain])
				} else {
					b.Write(frag)
				}
			}
		}
		if err != nil {
			return b.String(), err
		}
		if !isPrefix {
			return b.String(), nil
		}
		if b.Len() >= maxBytes {
			// Drain remainder of overlong line up to newline.
			for isPrefix {
				_, isPrefix, err = r.ReadLine()
				if err != nil {
					return b.String(), err
				}
			}
			return b.String() + " [line truncated]", nil
		}
	}
}

func emitChunk(ctx context.Context, out chan<- engine.LogStreamChunk, chunk engine.LogStreamChunk) bool {
	select {
	case out <- chunk:
		return true
	case <-ctx.Done():
		return false
	}
}

func scrubStreamErr(scrubber interface{ ScrubText(string) string }, err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if scrubber != nil {
		msg = scrubber.ScrubText(msg)
	}
	switch {
	case errors.Is(err, engine.ErrForbidden):
		return fmt.Errorf("%w: %s", engine.ErrForbidden, msg)
	case errors.Is(err, engine.ErrNotFound):
		return fmt.Errorf("%w: %s", engine.ErrNotFound, msg)
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	default:
		return errors.New(msg)
	}
}

func nonEmptyContainerLabel(c string) string {
	if strings.TrimSpace(c) == "" {
		return "default"
	}
	return strings.TrimSpace(c)
}

func resolveLogTargetPodsPrioritized(ctx context.Context, reader engine.ClusterReader, ref engine.ResourceRef) ([]engine.ResourceDoc, error) {
	matched, err := matchWorkloadPods(ctx, reader, ref)
	if err != nil {
		return nil, err
	}
	if len(matched) == 0 {
		return nil, fmt.Errorf("no matching pods found for %s %s/%s", ref.Resource, ref.Namespace, ref.Name)
	}
	sortPodsUnhealthyFirst(matched)
	return matched, nil
}

func matchWorkloadPods(ctx context.Context, reader engine.ClusterReader, ref engine.ResourceRef) ([]engine.ResourceDoc, error) {
	res := strings.ToLower(strings.TrimSpace(ref.Resource))
	switch res {
	case "deployments", "statefulsets", "daemonsets", "replicasets", "jobs":
	default:
		return nil, fmt.Errorf("logs unsupported for resource kind %q", ref.Resource)
	}

	wDoc, err := reader.Get(ctx, gvrOf(ref), ref.Namespace, ref.Name)
	if err != nil {
		return nil, fmt.Errorf("workload %s %s/%s not found: %w", ref.Resource, ref.Namespace, ref.Name, err)
	}
	if wDoc == nil {
		return nil, fmt.Errorf("workload %s %s/%s not found", ref.Resource, ref.Namespace, ref.Name)
	}
	selector := workloadMatchLabels(wDoc.Raw)

	pods, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ref.Namespace})
	if err != nil {
		return nil, err
	}
	var matched []engine.ResourceDoc
	for _, p := range pods {
		if p.Ref.Namespace != "" && ref.Namespace != "" && p.Ref.Namespace != ref.Namespace {
			continue
		}
		if len(selector) > 0 {
			if docLabelsMatch(p.Labels, selector) {
				matched = append(matched, p)
			}
			continue
		}
		if res == "jobs" && (p.Labels["job-name"] == ref.Name || hasOwnerNameKind(p, "Job", ref.Name)) {
			matched = append(matched, p)
			continue
		}
		if res == "replicasets" && hasOwnerNameKind(p, "ReplicaSet", ref.Name) {
			matched = append(matched, p)
			continue
		}
		if p.Ref.Name == ref.Name || strings.HasPrefix(p.Ref.Name, ref.Name+"-") {
			matched = append(matched, p)
		}
	}
	return matched, nil
}

func hasOwnerNameKind(doc engine.ResourceDoc, kind, name string) bool {
	for _, ref := range doc.OwnerRefs {
		if strings.EqualFold(ref.Kind, kind) && ref.Name == name {
			return true
		}
	}
	return false
}

func sortPodsUnhealthyFirst(pods []engine.ResourceDoc) {
	sort.SliceStable(pods, func(i, j int) bool {
		ui, ri := podUnhealthyScore(pods[i])
		uj, rj := podUnhealthyScore(pods[j])
		if ui != uj {
			return ui > uj
		}
		if ri != rj {
			return ri > rj
		}
		if pods[i].Ref.Namespace != pods[j].Ref.Namespace {
			return pods[i].Ref.Namespace < pods[j].Ref.Namespace
		}
		return pods[i].Ref.Name < pods[j].Ref.Name
	})
}

func podUnhealthyScore(pod engine.ResourceDoc) (unhealthy int, maxRestarts int64) {
	status, _ := pod.Raw["status"].(map[string]any)
	phase := strings.TrimSpace(stringField(status, "phase"))
	switch phase {
	case "Failed", "Unknown":
		unhealthy = 2
	case "Pending":
		unhealthy = 1
	}
	if conds, ok := status["conditions"].([]any); ok {
		for _, item := range conds {
			cm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if stringField(cm, "type") == "Ready" && strings.EqualFold(stringField(cm, "status"), "False") && phase != "Succeeded" {
				if unhealthy < 1 {
					unhealthy = 1
				}
			}
		}
	}
	for _, key := range []string{"initContainerStatuses", "containerStatuses"} {
		statuses, _ := status[key].([]any)
		for _, item := range statuses {
			cs, ok := item.(map[string]any)
			if !ok {
				continue
			}
			rc := anyToInt64(cs["restartCount"])
			if rc > maxRestarts {
				maxRestarts = rc
			}
			if ready, ok := cs["ready"].(bool); ok && !ready && phase != "Succeeded" {
				if unhealthy < 1 {
					unhealthy = 1
				}
			}
			if state, ok := cs["state"].(map[string]any); ok {
				if waiting, ok := state["waiting"].(map[string]any); ok {
					reason := stringField(waiting, "reason")
					if reason != "" && reason != "ContainerCreating" && reason != "PodInitializing" {
						unhealthy = 2
					}
				}
				if term, ok := state["terminated"].(map[string]any); ok {
					if anyToInt64(term["exitCode"]) != 0 || stringField(term, "reason") == "OOMKilled" {
						unhealthy = 2
					}
				}
			}
		}
	}
	return unhealthy, maxRestarts
}

func resolveLogContainersForPod(pod engine.ResourceDoc, explicit string, allContainers bool) []string {
	if c := strings.TrimSpace(explicit); c != "" {
		return []string{c}
	}
	if !allContainers {
		return []string{signals.PickTargetContainer(pod)}
	}
	names := extractAllContainerNames(pod.Raw)
	if len(names) == 0 {
		return []string{signals.PickTargetContainer(pod)}
	}
	return names
}

func extractAllContainerNames(raw map[string]any) []string {
	spec, _ := raw["spec"].(map[string]any)
	if spec == nil {
		return nil
	}
	var out []string
	seen := make(map[string]struct{})
	for _, key := range []string{"initContainers", "containers", "ephemeralContainers"} {
		list, _ := spec[key].([]any)
		for _, item := range list {
			cm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			name := strings.TrimSpace(stringField(cm, "name"))
			if name == "" {
				continue
			}
			if _, dup := seen[name]; dup {
				continue
			}
			seen[name] = struct{}{}
			out = append(out, name)
		}
	}
	return out
}

func anyToInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int32:
		return int64(n)
	case int:
		return int64(n)
	case float64:
		return int64(n)
	default:
		return 0
	}
}
