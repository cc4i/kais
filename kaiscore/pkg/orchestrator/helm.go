package orchestrator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/signals"
)

const defaultDebugContainerImage = "busybox:1.36"

var (
	reRFC1123Label = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	reRFC1123Sub   = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
	reContainerImg = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,255}$`)
)

// RemoteExecutor returns the configured native RemoteExecutor (may be nil in headless tests).
func (o *Orchestrator) RemoteExecutor() engine.RemoteExecutor {
	return o.deps.RemoteExecutor
}

// PortForwardManager returns the configured supervised PortForwardManager (may be nil).
func (o *Orchestrator) PortForwardManager() engine.PortForwardManager {
	return o.deps.PortForwardManager
}

// DecodeSecretLocal fetches and decodes a Kubernetes Secret strictly for local ephemeral display,
// bypassing ViewSpec, WorkspaceState, tableSnapshots, EnrichView, and LLM state.
func (o *Orchestrator) DecodeSecretLocal(ctx context.Context, ns, name string) (*engine.LocalSecretDecode, error) {
	ns = strings.TrimSpace(ns)
	name = strings.TrimSpace(name)
	if ns == "" || name == "" {
		return nil, errors.New("secret decode requires non-empty namespace and name")
	}
	o.syncContext()
	ctxName, reader, err := o.active()
	if err != nil {
		return nil, err
	}
	ref := engine.ResourceRef{
		Version:   "v1",
		Resource:  "secrets",
		Namespace: ns,
		Name:      name,
	}

	allowed, err := reader.CanI(ctx, ns, engine.GVRSecrets, name, "get")
	if err != nil {
		return nil, fmt.Errorf("rbac CanI check failed for secret %s/%s: %s", ns, name, o.scrubInline(err.Error()))
	}
	if !allowed {
		if o.deps.PolicyGate != nil {
			_, _ = o.deps.PolicyGate.RecordSessionAudit(ctxName, "secret-decode-local", "denied", ref, "")
		}
		return nil, &policy.DeniedError{
			Context: ctxName,
			Mode:    o.policyFor(ctxName),
			Action:  "secret-decode-local",
			Reason:  fmt.Sprintf("RBAC denied get on v1/secrets %s/%s", ns, name),
		}
	}

	doc, err := reader.Get(ctx, engine.GVRSecrets, ns, name)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, fmt.Errorf("%w: secret %s/%s", engine.ErrNotFound, ns, name)
	}

	rawData := make(map[string][]byte)
	if dataMap, ok := doc.Raw["data"].(map[string]any); ok {
		for k, v := range dataMap {
			b64, ok := v.(string)
			if !ok {
				continue
			}
			decoded, dErr := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
			if dErr != nil {
				decoded = []byte(b64)
			}
			rawData[k] = decoded
		}
	}
	if strMap, ok := doc.Raw["stringData"].(map[string]any); ok {
		for k, v := range strMap {
			if _, exists := rawData[k]; !exists {
				rawData[k] = []byte(fmt.Sprint(v))
			}
		}
	}

	keys := make([]string, 0, len(rawData))
	for k := range rawData {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	entries := make([]engine.LocalSecretEntry, 0, len(keys))
	for _, k := range keys {
		buf := rawData[k]
		if utf8.Valid(buf) && !bytes.ContainsRune(buf, 0) {
			entries = append(entries, engine.LocalSecretEntry{
				Key:        k,
				Value:      buf,
				Binary:     false,
				ByteLength: len(buf),
			})
		} else {
			sum := sha256.Sum256(buf)
			n := len(buf)
			clear(buf)
			entries = append(entries, engine.LocalSecretEntry{
				Key:        k,
				Value:      nil,
				Binary:     true,
				ByteLength: n,
				SHA256Hex:  hex.EncodeToString(sum[:]),
			})
		}
	}

	if o.deps.PolicyGate != nil {
		// Metadata-only audit entry: zero key names and zero values.
		_, _ = o.deps.PolicyGate.RecordSessionAudit(ctxName, "secret-decode-local", "local-read", ref, "")
	}

	return &engine.LocalSecretDecode{
		Ref:     ref,
		Type:    strings.TrimSpace(stringField(doc.Raw, "type")),
		Entries: entries,
	}, nil
}

func (o *Orchestrator) handleHelm(ctx context.Context, cmd parsedCommand, ns, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	if strings.TrimSpace(cmd.target) != "" {
		relNS, relName := ns, strings.TrimSpace(cmd.target)
		if pNS, pName, ok := strings.Cut(relName, "/"); ok {
			if !cmd.hasNamespace && strings.TrimSpace(pNS) != "" {
				relNS = normalizeNamespace(pNS)
			}
			relName = strings.TrimSpace(pName)
		}
		return o.renderHelmHistory(ctx, relName, relNS, reader)
	}

	docs, err := reader.List(ctx, engine.GVRSecrets, engine.ListOptions{
		Namespace:     ns,
		FieldSelector: "type=helm.sh/release.v1",
	})
	if err != nil {
		return nil, err
	}

	type releaseKey struct{ ns, name string }
	latest := make(map[releaseKey]*engine.HelmReleaseMeta)
	skipped := 0
	for _, d := range docs {
		if fmt.Sprint(d.Raw["type"]) != "helm.sh/release.v1" {
			continue
		}
		meta, ok := engine.DecodeHelmReleaseMetadata(d)
		if !ok {
			skipped++
			continue
		}
		k := releaseKey{ns: meta.Namespace, name: meta.Name}
		if cur, exists := latest[k]; !exists || meta.Version > cur.Version {
			latest[k] = meta
		}
	}

	releases := make([]*engine.HelmReleaseMeta, 0, len(latest))
	for _, rel := range latest {
		releases = append(releases, rel)
	}
	view := engine.FormatHelmView(releases, ns, skipped, engine.TierLocalFast, tier0Mode)
	o.cacheFixedSortableView(ctxName, "helm", view)
	o.syncWorkspaceView(view)
	return view, nil
}

func (o *Orchestrator) renderHelmHistory(ctx context.Context, releaseName, ns string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	releaseName = strings.TrimSpace(releaseName)
	if releaseName == "" {
		return nil, errors.New("helm history requires a release name")
	}
	docs, err := reader.List(ctx, engine.GVRSecrets, engine.ListOptions{
		Namespace:     ns,
		FieldSelector: "type=helm.sh/release.v1",
	})
	if err != nil {
		return nil, err
	}
	var revisions []*engine.HelmReleaseMeta
	resolvedNS := ns
	skipped := 0
	for _, d := range docs {
		if fmt.Sprint(d.Raw["type"]) != "helm.sh/release.v1" {
			continue
		}
		meta, ok := engine.DecodeHelmReleaseMetadata(d)
		if !ok {
			skipped++
			continue
		}
		if meta.Name != releaseName {
			continue
		}
		if ns != "" && meta.Namespace != ns {
			continue
		}
		if resolvedNS == "" {
			resolvedNS = meta.Namespace
		}
		revisions = append(revisions, meta)
	}
	if len(revisions) == 0 {
		return nil, fmt.Errorf("%w: helm release %q", engine.ErrNotFound, releaseName)
	}
	view := engine.FormatHelmHistoryView(releaseName, resolvedNS, revisions, engine.TierLocalFast, tier0Mode)
	if skipped > 0 {
		w := fmt.Sprintf("skipped %d corrupt helm.sh/release.v1 secret(s)", skipped)
		view.Warnings = append(view.Warnings, w)
	}
	o.syncWorkspaceView(view)
	return view, nil
}

func (o *Orchestrator) handlePortForward(ctx context.Context, act engine.Action, cmd parsedCommand, ns, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	pfMgr := o.deps.PortForwardManager
	if pfMgr == nil {
		return nil, errors.New("port-forward unavailable: no PortForwardManager configured")
	}

	// ":pf" with no arguments -> list active tunnels.
	if strings.TrimSpace(cmd.target) == "" {
		view := engine.FormatPortForwardsView(pfMgr.List(ctxName), ctxName, engine.TierLocalFast, tier0Mode)
		o.syncWorkspaceView(view)
		return view, nil
	}

	// ":pf stop <id>" -> stop an active tunnel.
	if strings.EqualFold(strings.TrimSpace(cmd.target), "stop") {
		if len(cmd.extraTargets) != 1 || strings.TrimSpace(cmd.extraTargets[0]) == "" {
			return nil, errors.New("usage: :pf stop <id>")
		}
		if err := pfMgr.Stop(strings.TrimSpace(cmd.extraTargets[0])); err != nil {
			return nil, err
		}
		view := engine.FormatPortForwardsView(pfMgr.List(ctxName), ctxName, engine.TierLocalFast, tier0Mode)
		o.syncWorkspaceView(view)
		return view, nil
	}

	// Parse ":pf <target> <local:remote|remote>" or ":pf <local:remote|remote>" (with active Pod/Service).
	targetTok := strings.TrimSpace(cmd.target)
	portSpec := ""
	switch len(cmd.extraTargets) {
	case 0:
		if _, _, err := parsePortForwardSpec(targetTok); err == nil {
			portSpec = targetTok
			targetTok = ""
		} else {
			return nil, errors.New("usage: :pf <pod|svc>/<name> <localPort:remotePort|remotePort>")
		}
	case 1:
		portSpec = strings.TrimSpace(cmd.extraTargets[0])
	default:
		return nil, errors.New("usage: :pf <pod|svc>/<name> <localPort:remotePort|remotePort>")
	}

	localPort, remotePort, err := parsePortForwardSpec(portSpec)
	if err != nil {
		return nil, err
	}

	pfCmd := cmd
	pfCmd.target = targetTok
	pfCmd.extraTargets = nil
	ref, _, err := o.resolveTarget(ctx, reader, act, pfCmd, ns, "pods", true)
	if err != nil {
		return nil, err
	}
	res := strings.ToLower(strings.TrimSpace(ref.Resource))
	if res != "pods" && res != "services" {
		return nil, fmt.Errorf("port-forward is only supported on pods and services (got %q)", ref.Resource)
	}

	allowed, err := reader.CanI(ctx, ref.Namespace, engine.GVR{Version: "v1", Resource: "pods/portforward"}, "", "create")
	if err != nil {
		return nil, fmt.Errorf("rbac CanI check failed for pods/portforward: %s", o.scrubInline(err.Error()))
	}
	if !allowed {
		if o.deps.PolicyGate != nil {
			_, _ = o.deps.PolicyGate.RecordSessionAudit(ctxName, "port-forward", "denied", ref, "RBAC denied pods/portforward")
		}
		return nil, &policy.DeniedError{
			Context: ctxName,
			Mode:    o.policyFor(ctxName),
			Action:  "port-forward",
			Reason:  fmt.Sprintf("RBAC denied create on v1/pods/portforward in namespace %s", ref.Namespace),
		}
	}

	info, err := pfMgr.Start(ctx, engine.PortForwardRequest{
		ContextName: ctxName,
		Namespace:   ref.Namespace,
		TargetKind:  res,
		TargetName:  ref.Name,
		BindAddress: "127.0.0.1",
		LocalPort:   localPort,
		RemotePort:  remotePort,
	})
	if err != nil {
		return nil, err
	}
	if o.deps.PolicyGate != nil {
		_, _ = o.deps.PolicyGate.RecordSessionAudit(ctxName, "port-forward", "session-started", ref, fmt.Sprintf("%s -> %d", info.LocalAddr, info.RemotePort))
	}

	view := engine.FormatPortForwardsView(pfMgr.List(ctxName), ctxName, engine.TierLocalFast, tier0Mode)
	view.Subtitle = fmt.Sprintf("Started %s (%s -> %s:%d) | %s", info.ID, info.LocalAddr, ref.FQN(), info.RemotePort, view.Subtitle)
	o.syncWorkspaceView(view)
	return view, nil
}

func parsePortForwardSpec(spec string) (localPort, remotePort int, err error) {
	s := strings.TrimSpace(spec)
	if s == "" {
		return 0, 0, errors.New("port specification must not be empty")
	}
	if left, right, hasColon := strings.Cut(s, ":"); hasColon {
		lp := 0
		if strings.TrimSpace(left) != "" {
			lp, err = strconv.Atoi(strings.TrimSpace(left))
			if err != nil || lp < 0 || lp > 65535 {
				return 0, 0, fmt.Errorf("invalid local port %q (expected 0..65535)", left)
			}
		}
		rp, rErr := strconv.Atoi(strings.TrimSpace(right))
		if rErr != nil || rp < 1 || rp > 65535 {
			return 0, 0, fmt.Errorf("invalid remote port %q (expected 1..65535)", right)
		}
		return lp, rp, nil
	}
	p, err := strconv.Atoi(s)
	if err != nil || p < 1 || p > 65535 {
		return 0, 0, fmt.Errorf("invalid port %q (expected 1..65535)", s)
	}
	return p, p, nil
}

// PrepareRemoteExec enforces RFC 1123 validation, propose/!readonly policy gating, live CanI
// verification, default container/command resolution, and scrubbed session audit logging before
// TUI/CLI launches an in-process remotecommand exec/attach session.
func (o *Orchestrator) PrepareRemoteExec(ctx context.Context, req engine.ExecRequest) (engine.ExecRequest, error) {
	req.Namespace = strings.TrimSpace(req.Namespace)
	req.Pod = strings.TrimSpace(req.Pod)
	req.Container = strings.TrimSpace(req.Container)
	if err := validateRFC1123Label(req.Namespace, "namespace"); err != nil {
		return req, err
	}
	if err := validateRFC1123Subdomain(req.Pod, "pod"); err != nil {
		return req, err
	}
	if req.Container != "" {
		if err := validateRFC1123Label(req.Container, "container"); err != nil {
			return req, err
		}
	}

	o.syncContext()
	ctxName, reader, err := o.active()
	if err != nil {
		return req, err
	}
	req.ContextName = ctxName

	action := "exec"
	subResource := "pods/exec"
	if req.AttachOnly {
		action = "attach"
		subResource = "pods/attach"
	}
	podRef := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: req.Namespace, Name: req.Pod}

	if err := o.requireMutationPolicy(ctxName, action); err != nil {
		if o.deps.PolicyGate != nil {
			_, _ = o.deps.PolicyGate.RecordSessionAudit(ctxName, action, "denied", podRef, err.Error())
		}
		return req, err
	}

	allowed, err := reader.CanI(ctx, req.Namespace, engine.GVR{Version: "v1", Resource: subResource}, req.Pod, "create")
	if err != nil {
		return req, fmt.Errorf("rbac CanI check failed for %s: %s", subResource, o.scrubInline(err.Error()))
	}
	if !allowed {
		if o.deps.PolicyGate != nil {
			_, _ = o.deps.PolicyGate.RecordSessionAudit(ctxName, action, "denied", podRef, "RBAC denied "+subResource)
		}
		return req, &policy.DeniedError{
			Context: ctxName,
			Mode:    o.policyFor(ctxName),
			Action:  action,
			Reason:  fmt.Sprintf("RBAC denied create on v1/%s %s/%s", subResource, req.Namespace, req.Pod),
		}
	}

	if req.Container == "" {
		if podDoc, gErr := reader.Get(ctx, engine.GVRPods, req.Namespace, req.Pod); gErr == nil && podDoc != nil {
			req.Container = signals.PickTargetContainer(*podDoc)
		}
	}
	if !req.AttachOnly && len(req.Command) == 0 {
		req.Command = []string{"/bin/sh"}
	}

	if o.deps.PolicyGate != nil {
		detail := fmt.Sprintf("container=%s cmd=%s", nonEmptyContainerLabel(req.Container), strings.Join(req.Command, " "))
		_, _ = o.deps.PolicyGate.RecordSessionAudit(ctxName, action, "session-started", podRef, detail)
	}
	return req, nil
}

// PrepareRemoteDebug enforces strict RFC 1123 + image-ref + profile validation, propose/!readonly
// policy gating, EphemeralContainers server capability check, live CanI verification, and scrubbed
// session audit logging before launching an ephemeral debug container session.
func (o *Orchestrator) PrepareRemoteDebug(ctx context.Context, req engine.DebugRequest) (engine.DebugRequest, error) {
	req.Namespace = strings.TrimSpace(req.Namespace)
	req.Pod = strings.TrimSpace(req.Pod)
	req.TargetContainer = strings.TrimSpace(req.TargetContainer)
	req.Image = strings.TrimSpace(req.Image)
	if req.Image == "" {
		req.Image = strings.TrimSpace(o.deps.DefaultDebugImage)
	}
	if req.Image == "" {
		req.Image = defaultDebugContainerImage
	}
	req.Profile = strings.ToLower(strings.TrimSpace(req.Profile))
	if req.Profile == "" {
		req.Profile = "restricted"
	}

	if err := validateRFC1123Label(req.Namespace, "namespace"); err != nil {
		return req, err
	}
	if err := validateRFC1123Subdomain(req.Pod, "pod"); err != nil {
		return req, err
	}
	if req.TargetContainer != "" {
		if err := validateRFC1123Label(req.TargetContainer, "target container"); err != nil {
			return req, err
		}
	}
	if err := validateContainerImageRef(req.Image); err != nil {
		return req, err
	}
	switch req.Profile {
	case "restricted", "general", "netadmin":
	default:
		return req, fmt.Errorf("invalid debug profile %q (expected restricted, general, or netadmin)", req.Profile)
	}

	o.syncContext()
	ctxName, reader, err := o.active()
	if err != nil {
		return req, err
	}
	req.ContextName = ctxName
	podRef := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: req.Namespace, Name: req.Pod}

	if err := o.requireMutationPolicy(ctxName, "debug"); err != nil {
		if o.deps.PolicyGate != nil {
			_, _ = o.deps.PolicyGate.RecordSessionAudit(ctxName, "debug", "denied", podRef, err.Error())
		}
		return req, err
	}

	if caps, cErr := reader.Capabilities(ctx); cErr == nil && caps != nil && !caps.EphemeralContainers {
		return req, errors.New("cluster does not support pods/ephemeralcontainers (requires Kubernetes with EphemeralContainers enabled)")
	}

	allowed, err := reader.CanI(ctx, req.Namespace, engine.GVR{Version: "v1", Resource: "pods/ephemeralcontainers"}, req.Pod, "update")
	if err != nil {
		return req, fmt.Errorf("rbac CanI check failed for pods/ephemeralcontainers: %s", o.scrubInline(err.Error()))
	}
	if !allowed {
		if o.deps.PolicyGate != nil {
			_, _ = o.deps.PolicyGate.RecordSessionAudit(ctxName, "debug", "denied", podRef, "RBAC denied pods/ephemeralcontainers")
		}
		return req, &policy.DeniedError{
			Context: ctxName,
			Mode:    o.policyFor(ctxName),
			Action:  "debug",
			Reason:  fmt.Sprintf("RBAC denied update on v1/pods/ephemeralcontainers %s/%s", req.Namespace, req.Pod),
		}
	}

	if req.TargetContainer == "" {
		if podDoc, gErr := reader.Get(ctx, engine.GVRPods, req.Namespace, req.Pod); gErr == nil && podDoc != nil {
			req.TargetContainer = signals.PickTargetContainer(*podDoc)
		}
	}

	if o.deps.PolicyGate != nil {
		detail := fmt.Sprintf("image=%s target=%s profile=%s", req.Image, nonEmptyContainerLabel(req.TargetContainer), req.Profile)
		_, _ = o.deps.PolicyGate.RecordSessionAudit(ctxName, "debug", "session-started", podRef, detail)
	}
	return req, nil
}

func (o *Orchestrator) handleRemoteExecCommand(ctx context.Context, act engine.Action, cmd parsedCommand, ns, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	ref, _, err := o.resolveTarget(ctx, reader, act, cmd, ns, "pods", true)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(ref.Resource, "pods") {
		return nil, fmt.Errorf("%s is only supported on pods (got %q)", cmd.verb, ref.Resource)
	}
	req, err := o.PrepareRemoteExec(ctx, engine.ExecRequest{
		ContextName: ctxName,
		Namespace:   ref.Namespace,
		Pod:         ref.Name,
		Container:   cmd.container,
		Command:     cmd.execArgs,
		TTY:         true,
		AttachOnly:  cmd.verb == "attach",
	})
	if err != nil {
		return nil, err
	}
	targetCopy := ref
	return &engine.ViewSpec{
		Kind:       engine.ViewDynamicTable,
		SubMode:    engine.ViewSubModeDescribe,
		Target:     &targetCopy,
		Scope:      ref.Namespace,
		Title:      fmt.Sprintf("Remote %s Ready: %s", strings.ToUpper(cmd.verb), ref.FQN()),
		Subtitle:   fmt.Sprintf("Context %s | Container %s", ctxName, nonEmptyContainerLabel(req.Container)),
		Tier:       engine.TierLocalFast,
		RouterMode: tier0Mode,
		Narrative:  fmt.Sprintf("Authorized %s session for %s (container=%s, cmd=%s).", cmd.verb, ref.FQN(), nonEmptyContainerLabel(req.Container), strings.Join(req.Command, " ")),
	}, nil
}

func (o *Orchestrator) handleRemoteDebugCommand(ctx context.Context, act engine.Action, cmd parsedCommand, ns, ctxName string, reader engine.ClusterReader) (*engine.ViewSpec, error) {
	ref, _, err := o.resolveTarget(ctx, reader, act, cmd, ns, "pods", true)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(ref.Resource, "pods") {
		return nil, fmt.Errorf("debug is only supported on pods (got %q)", ref.Resource)
	}
	req, err := o.PrepareRemoteDebug(ctx, engine.DebugRequest{
		ContextName:     ctxName,
		Namespace:       ref.Namespace,
		Pod:             ref.Name,
		TargetContainer: cmd.debugTarget,
		Image:           cmd.debugImage,
		Profile:         cmd.debugProfile,
		Command:         cmd.execArgs,
	})
	if err != nil {
		return nil, err
	}
	targetCopy := ref
	return &engine.ViewSpec{
		Kind:       engine.ViewDynamicTable,
		SubMode:    engine.ViewSubModeDescribe,
		Target:     &targetCopy,
		Scope:      ref.Namespace,
		Title:      fmt.Sprintf("Remote Debug Ready: %s", ref.FQN()),
		Subtitle:   fmt.Sprintf("Context %s | Image %s | Profile %s", ctxName, req.Image, req.Profile),
		Tier:       engine.TierLocalFast,
		RouterMode: tier0Mode,
		Narrative:  fmt.Sprintf("Authorized ephemeral debug container for %s (image=%s, target=%s, profile=%s).", ref.FQN(), req.Image, nonEmptyContainerLabel(req.TargetContainer), req.Profile),
	}, nil
}

func validateRFC1123Label(val, field string) error {
	if !reRFC1123Label.MatchString(val) {
		return fmt.Errorf("invalid %s name %q (must match RFC 1123 label)", field, val)
	}
	return nil
}

func validateRFC1123Subdomain(val, field string) error {
	if !reRFC1123Sub.MatchString(val) {
		return fmt.Errorf("invalid %s name %q (must match RFC 1123 subdomain)", field, val)
	}
	return nil
}

func validateContainerImageRef(img string) error {
	if !reContainerImg.MatchString(img) || strings.Contains(img, "..") {
		return fmt.Errorf("invalid container image reference %q", img)
	}
	return nil
}
