package k8s

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

const (
	defaultRolloutWatchTimeout = 60 * time.Second
	defaultRolloutPollInterval = 1 * time.Second
)

// RolloutWatchOptions configures timeout and polling cadence for WatchRolloutReadiness.
type RolloutWatchOptions struct {
	Timeout      time.Duration
	PollInterval time.Duration
}

// WatchRolloutReadiness polls Deployment, StatefulSet, or DaemonSet rollout readiness up to
// min(opts.Timeout, remaining ctx deadline) and streams progress updates via onProgress.
// Non-workload GVRs immediately return State="not-applicable" with zero polling delay.
func WatchRolloutReadiness(
	ctx context.Context,
	reader engine.ClusterReader,
	gvr engine.GVR,
	ns, name string,
	minGen int64,
	opts RolloutWatchOptions,
	onProgress func(engine.RolloutStatus),
) *engine.RolloutStatus {
	target := engine.ResourceRef{
		Group:     gvr.Group,
		Version:   gvr.Version,
		Resource:  gvr.Resource,
		Namespace: ns,
		Name:      name,
	}

	if !isRolloutWatchableGVR(gvr) {
		return &engine.RolloutStatus{
			State:   "not-applicable",
			Target:  target,
			Message: fmt.Sprintf("rollout watch not applicable for %s", gvr.String()),
		}
	}
	if reader == nil {
		return &engine.RolloutStatus{
			State:   "degraded",
			Target:  target,
			Message: "rollout watch failed: cluster reader is nil",
		}
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultRolloutWatchTimeout
	}
	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = defaultRolloutPollInterval
	}

	start := time.Now()
	last := engine.RolloutStatus{Target: target}

	if ctx.Err() != nil {
		return finalizeContextRollout(ctx, last, start)
	}

	watchCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	for {
		doc, err := reader.Get(watchCtx, gvr, ns, name)
		elapsed := time.Since(start).Milliseconds()
		if err != nil {
			if ctx.Err() != nil {
				return finalizeContextRollout(ctx, last, start)
			}
			if watchCtx.Err() != nil {
				last.State = "timed-out"
				last.ElapsedMs = elapsed
				last.Message = fmt.Sprintf("rollout watch timed out after %dms: %v", elapsed, err)
				return &last
			}
			if errors.Is(err, engine.ErrNotFound) || errors.Is(err, engine.ErrForbidden) {
				last.State = "degraded"
				last.ElapsedMs = elapsed
				last.Message = fmt.Sprintf("rollout watch failed: %v", err)
				return &last
			}
			// Transient error (e.g., 5xx / 429): emit progress and keep retrying until timeout or cancel.
			last.ElapsedMs = elapsed
			last.Message = fmt.Sprintf("waiting for %s/%s (transient error: %v)", ns, name, err)
			if onProgress != nil {
				onProgress(last)
			}
		} else if doc != nil {
			st, done := evaluateWorkloadRollout(gvr, target, doc, minGen, elapsed)
			last = st
			if onProgress != nil {
				onProgress(st)
			}
			if done {
				return &st
			}
		}

		timer := time.NewTimer(pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return finalizeContextRollout(ctx, last, start)
		case <-watchCtx.Done():
			timer.Stop()
			if ctx.Err() != nil {
				return finalizeContextRollout(ctx, last, start)
			}
			last.State = "timed-out"
			last.ElapsedMs = time.Since(start).Milliseconds()
			if last.Message == "" {
				last.Message = fmt.Sprintf("rollout watch timed out after %dms", last.ElapsedMs)
			} else {
				last.Message = fmt.Sprintf("rollout watch timed out after %dms (%s)", last.ElapsedMs, last.Message)
			}
			return &last
		case <-timer.C:
		}
	}
}

func finalizeContextRollout(ctx context.Context, last engine.RolloutStatus, start time.Time) *engine.RolloutStatus {
	last.ElapsedMs = time.Since(start).Milliseconds()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		last.State = "timed-out"
		last.Message = fmt.Sprintf("rollout watch timed out after %dms", last.ElapsedMs)
		return &last
	}
	last.State = "cancelled"
	last.Message = "rollout watch cancelled; patch remains applied"
	return &last
}

func isRolloutWatchableGVR(gvr engine.GVR) bool {
	if strings.ToLower(strings.TrimSpace(gvr.Group)) != "apps" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(gvr.Resource)) {
	case "deployments", "statefulsets", "daemonsets":
		return true
	default:
		return false
	}
}

func evaluateWorkloadRollout(
	gvr engine.GVR,
	target engine.ResourceRef,
	doc *engine.ResourceDoc,
	minGen int64,
	elapsedMs int64,
) (engine.RolloutStatus, bool) {
	meta, _ := mapField(doc.Raw, "metadata")
	spec, _ := mapField(doc.Raw, "spec")
	status, _ := mapField(doc.Raw, "status")

	gen := int64Field(meta, "generation")
	obsGen := int64Field(status, "observedGeneration")
	reqGen := max(gen, minGen)
	genSatisfied := obsGen >= reqGen

	st := engine.RolloutStatus{
		Target:      target,
		Generation:  gen,
		ObservedGen: obsGen,
		ElapsedMs:   elapsedMs,
	}

	switch strings.ToLower(strings.TrimSpace(gvr.Resource)) {
	case "deployments":
		return evaluateDeploymentRollout(st, spec, status, reqGen, genSatisfied)
	case "statefulsets":
		return evaluateStatefulSetRollout(st, spec, status, reqGen, genSatisfied)
	case "daemonsets":
		return evaluateDaemonSetRollout(st, spec, status, reqGen, genSatisfied)
	default:
		st.State = "not-applicable"
		return st, true
	}
}

func evaluateDeploymentRollout(
	st engine.RolloutStatus,
	spec, status map[string]any,
	reqGen int64,
	genSatisfied bool,
) (engine.RolloutStatus, bool) {
	desired := replicaCountOrDefault(spec)
	statusReplicas := int32Field(status, "replicas")
	updated := int32Field(status, "updatedReplicas")
	ready := int32Field(status, "readyReplicas")
	available := int32Field(status, "availableReplicas")
	unavailable := int32Field(status, "unavailableReplicas")

	st.DesiredReplicas = desired
	st.UpdatedReplicas = updated
	st.ReadyReplicas = ready
	st.AvailableReplicas = available

	if !genSatisfied {
		st.Message = fmt.Sprintf("waiting for deployment controller (observed gen %d < %d)", st.ObservedGen, reqGen)
		return st, false
	}

	if condMsg, degraded := deploymentDegradedCondition(status); degraded {
		st.State = "degraded"
		st.Message = condMsg
		return st, true
	}

	zeroDrained := desired > 0 || statusReplicas == 0
	if zeroDrained && updated >= desired && statusReplicas == updated && available >= desired && unavailable == 0 {
		st.State = "ready"
		st.Message = fmt.Sprintf("deployment %s ready (%d/%d available)", st.Target.FQN(), available, desired)
		return st, true
	}

	st.Message = fmt.Sprintf("rolling out deployment %s (updated %d/%d, available %d/%d, total %d)",
		st.Target.FQN(), updated, desired, available, desired, statusReplicas)
	return st, false
}

func deploymentDegradedCondition(status map[string]any) (string, bool) {
	conds, ok := status["conditions"].([]any)
	if !ok {
		return "", false
	}
	for _, raw := range conds {
		cm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		cType := stringField(cm, "type")
		cStatus := stringField(cm, "status")
		reason := stringField(cm, "reason")
		msg := stringField(cm, "message")
		if cType == "Progressing" && strings.EqualFold(cStatus, "False") {
			return formatConditionDegraded("Progressing=False", reason, msg), true
		}
		if cType == "ReplicaFailure" && strings.EqualFold(cStatus, "True") {
			return formatConditionDegraded("ReplicaFailure=True", reason, msg), true
		}
	}
	return "", false
}

func formatConditionDegraded(kind, reason, msg string) string {
	detail := strings.TrimSpace(reason)
	if m := strings.TrimSpace(msg); m != "" {
		if detail != "" {
			detail += " — " + m
		} else {
			detail = m
		}
	}
	if detail == "" {
		return fmt.Sprintf("deployment degraded (%s)", kind)
	}
	return fmt.Sprintf("deployment degraded (%s: %s)", kind, detail)
}

func evaluateStatefulSetRollout(
	st engine.RolloutStatus,
	spec, status map[string]any,
	reqGen int64,
	genSatisfied bool,
) (engine.RolloutStatus, bool) {
	desired := replicaCountOrDefault(spec)
	statusReplicas := int32Field(status, "replicas")
	updated := int32Field(status, "updatedReplicas")
	ready := int32Field(status, "readyReplicas")
	available := int32Field(status, "availableReplicas")
	currentRev := stringField(status, "currentRevision")
	updateRev := stringField(status, "updateRevision")

	st.DesiredReplicas = desired
	st.UpdatedReplicas = updated
	st.ReadyReplicas = ready
	st.AvailableReplicas = available

	if !genSatisfied {
		st.Message = fmt.Sprintf("waiting for statefulset controller (observed gen %d < %d)", st.ObservedGen, reqGen)
		return st, false
	}

	strategyType := "RollingUpdate"
	var partition int32
	if us, ok := mapField(spec, "updateStrategy"); ok {
		if t := stringField(us, "type"); t != "" {
			strategyType = t
		}
		if ru, ok := mapField(us, "rollingUpdate"); ok {
			partition = int32Field(ru, "partition")
		}
	}

	zeroDrained := desired > 0 || statusReplicas == 0
	if strings.EqualFold(strategyType, "OnDelete") {
		if ready >= desired && zeroDrained {
			st.State = "ready"
			st.Message = fmt.Sprintf("statefulset %s ready (%d/%d ready, OnDelete)", st.Target.FQN(), ready, desired)
			return st, true
		}
	} else if partition > 0 {
		wantUpdated := max(desired-partition, int32(0))
		if ready >= desired && updated >= wantUpdated && zeroDrained {
			st.State = "ready"
			st.Message = fmt.Sprintf("statefulset %s partitioned rollout ready (%d/%d ready, %d updated, partition=%d)",
				st.Target.FQN(), ready, desired, updated, partition)
			return st, true
		}
	} else {
		revMatched := updateRev == "" || currentRev == updateRev
		if ready >= desired && updated >= desired && zeroDrained && revMatched {
			st.State = "ready"
			st.Message = fmt.Sprintf("statefulset %s ready (%d/%d ready)", st.Target.FQN(), ready, desired)
			return st, true
		}
	}

	st.Message = fmt.Sprintf("rolling out statefulset %s (ready %d/%d, updated %d/%d)", st.Target.FQN(), ready, desired, updated, desired)
	return st, false
}

func evaluateDaemonSetRollout(
	st engine.RolloutStatus,
	spec, status map[string]any,
	reqGen int64,
	genSatisfied bool,
) (engine.RolloutStatus, bool) {
	desired := int32Field(status, "desiredNumberScheduled")
	updated := int32Field(status, "updatedNumberScheduled")
	ready := int32Field(status, "numberReady")
	available := int32Field(status, "numberAvailable")
	unavailable := int32Field(status, "numberUnavailable")

	st.DesiredReplicas = desired
	st.UpdatedReplicas = updated
	st.ReadyReplicas = ready
	st.AvailableReplicas = available

	if !genSatisfied {
		st.Message = fmt.Sprintf("waiting for daemonset controller (observed gen %d < %d)", st.ObservedGen, reqGen)
		return st, false
	}

	strategyType := "RollingUpdate"
	if us, ok := mapField(spec, "updateStrategy"); ok {
		if t := stringField(us, "type"); t != "" {
			strategyType = t
		}
	}
	if strings.EqualFold(strategyType, "OnDelete") {
		st.State = "ready"
		st.Message = fmt.Sprintf("daemonset %s ready (OnDelete)", st.Target.FQN())
		return st, true
	}

	if updated >= desired && available >= desired && unavailable == 0 {
		st.State = "ready"
		st.Message = fmt.Sprintf("daemonset %s ready (%d/%d available)", st.Target.FQN(), available, desired)
		return st, true
	}

	st.Message = fmt.Sprintf("rolling out daemonset %s (updated %d/%d, available %d/%d)", st.Target.FQN(), updated, desired, available, desired)
	return st, false
}

func replicaCountOrDefault(spec map[string]any) int32 {
	if spec == nil {
		return 1
	}
	raw, exists := spec["replicas"]
	if !exists || raw == nil {
		return 1
	}
	return clampInt32(toInt64(raw))
}
