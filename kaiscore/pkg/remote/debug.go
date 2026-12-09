package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/rest"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

const (
	defaultDebugReadyTimeout = 30 * time.Second
	defaultDebugPollInterval = 500 * time.Millisecond
)

var reDebugImageRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,255}$`)

// DebugOptions tunes ephemeral debug container defaults and readiness polling.
type DebugOptions struct {
	DefaultImage string
	ReadyTimeout time.Duration
	PollInterval time.Duration
	Scrubber     *redact.Scrubber
}

// DebugWithRESTConfig patches a non-privileged v1.EphemeralContainer into the target Pod,
// waits up to ReadyTimeout (default 30s) for Running (fast-failing on ImagePullBackOff),
// and attaches interactively via native remotecommand.
func DebugWithRESTConfig(ctx context.Context, restCfg *rest.Config, req engine.DebugRequest, streams engine.TTYStreams, opts DebugOptions) (string, error) {
	if restCfg == nil {
		return "", errors.New("rest config is nil")
	}
	image, profile, err := validateDebugRequest(req, opts.DefaultImage)
	if err != nil {
		return "", err
	}

	readyTimeout := opts.ReadyTimeout
	if readyTimeout <= 0 {
		readyTimeout = defaultDebugReadyTimeout
	}
	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = defaultDebugPollInterval
	}
	scrubber := opts.Scrubber
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}

	httpClient, err := rest.HTTPClientFor(restCfg)
	if err != nil {
		return "", scrubRemoteErr(scrubber, fmt.Errorf("create kubernetes HTTP client: %w", err))
	}

	ephemeralName := generateDebugContainerName()
	secCtx := buildDebugSecurityContext(profile)
	ec := corev1.EphemeralContainer{
		EphemeralContainerCommon: corev1.EphemeralContainerCommon{
			Name:                     ephemeralName,
			Image:                    image,
			Command:                  req.Command,
			Stdin:                    streams.Stdin != nil,
			StdinOnce:                streams.Stdin != nil,
			TTY:                      true,
			TerminationMessagePolicy: corev1.TerminationMessageReadFile,
			SecurityContext:          secCtx,
		},
		TargetContainerName: strings.TrimSpace(req.TargetContainer),
	}

	if err := patchEphemeralContainer(ctx, httpClient, restCfg.Host, req.Namespace, req.Pod, ec, scrubber); err != nil {
		return "", err
	}

	if err := waitForEphemeralContainerRunning(ctx, httpClient, restCfg.Host, req.Namespace, req.Pod, ephemeralName, readyTimeout, pollInterval, scrubber); err != nil {
		return ephemeralName, err
	}

	attachReq := engine.ExecRequest{
		ContextName: req.ContextName,
		Namespace:   req.Namespace,
		Pod:         req.Pod,
		Container:   ephemeralName,
		TTY:         true,
		AttachOnly:  true,
	}
	if err := ExecWithRESTConfig(ctx, restCfg, attachReq, streams, scrubber); err != nil {
		return ephemeralName, err
	}
	return ephemeralName, nil
}

func validateDebugRequest(req engine.DebugRequest, defaultImage string) (image, profile string, err error) {
	if !reK8sLabel.MatchString(strings.TrimSpace(req.Namespace)) {
		return "", "", fmt.Errorf("invalid namespace %q", req.Namespace)
	}
	if !reK8sSubdomain.MatchString(strings.TrimSpace(req.Pod)) {
		return "", "", fmt.Errorf("invalid pod name %q", req.Pod)
	}
	if tc := strings.TrimSpace(req.TargetContainer); tc != "" && !reK8sLabel.MatchString(tc) {
		return "", "", fmt.Errorf("invalid target container %q", req.TargetContainer)
	}

	image = strings.TrimSpace(req.Image)
	if image == "" {
		image = strings.TrimSpace(defaultImage)
	}
	if image == "" {
		image = config.DefaultDebugImage
	}
	if strings.ContainsAny(image, " \t\r\n\x00;|&$`'\"") || strings.Contains(image, "..") || !reDebugImageRef.MatchString(image) {
		return "", "", fmt.Errorf("invalid debug container image reference %q", image)
	}

	profile = strings.ToLower(strings.TrimSpace(req.Profile))
	if profile == "" {
		profile = "restricted"
	}
	switch profile {
	case "restricted", "general", "netadmin":
	default:
		return "", "", fmt.Errorf("unsupported debug security profile %q (allowed: restricted, general, netadmin)", req.Profile)
	}
	return image, profile, nil
}

func buildDebugSecurityContext(profile string) *corev1.SecurityContext {
	f := false
	t := true
	switch profile {
	case "netadmin":
		return &corev1.SecurityContext{
			Privileged:               &f,
			AllowPrivilegeEscalation: &f,
			Capabilities: &corev1.Capabilities{
				Drop: []corev1.Capability{"ALL"},
				Add:  []corev1.Capability{"NET_ADMIN", "NET_RAW"},
			},
		}
	case "general":
		return &corev1.SecurityContext{
			Privileged:               &f,
			AllowPrivilegeEscalation: &f,
			Capabilities: &corev1.Capabilities{
				Drop: []corev1.Capability{"ALL"},
			},
		}
	default: // "restricted"
		return &corev1.SecurityContext{
			Privileged:               &f,
			AllowPrivilegeEscalation: &f,
			RunAsNonRoot:             &t,
			Capabilities: &corev1.Capabilities{
				Drop: []corev1.Capability{"ALL"},
			},
			SeccompProfile: &corev1.SeccompProfile{
				Type: corev1.SeccompProfileTypeRuntimeDefault,
			},
		}
	}
}

func generateDebugContainerName() string {
	var b [5]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("kais-debug-%d", time.Now().UnixNano()%100000)
	}
	return "kais-debug-" + hex.EncodeToString(b[:])
}

func patchEphemeralContainer(ctx context.Context, client *http.Client, host, ns, pod string, ec corev1.EphemeralContainer, scrubber *redact.Scrubber) error {
	base := normalizeBaseHost(host)
	endpoint := fmt.Sprintf("%s/api/v1/namespaces/%s/pods/%s/ephemeralcontainers", base, url.PathEscape(strings.TrimSpace(ns)), url.PathEscape(strings.TrimSpace(pod)))

	patchObj := struct {
		Spec struct {
			EphemeralContainers []corev1.EphemeralContainer `json:"ephemeralContainers"`
		} `json:"spec"`
	}{}
	patchObj.Spec.EphemeralContainers = []corev1.EphemeralContainer{ec}

	bodyBytes, err := json.Marshal(patchObj)
	if err != nil {
		return fmt.Errorf("marshal ephemeral container patch: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPatch, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/strategic-merge-patch+json")
	httpReq.Header.Set("Accept", "application/json")

	resp, err := client.Do(httpReq)
	if err != nil {
		return scrubRemoteErr(scrubber, fmt.Errorf("patch ephemeralcontainers: %w", err))
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("%w: RBAC denied pods/ephemeralcontainers update on %s/%s", engine.ErrForbidden, ns, pod)
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed:
		return fmt.Errorf("ephemeral containers subresource unsupported or pod %s/%s not found (HTTP %d): %s", ns, pod, resp.StatusCode, scrubText(scrubber, string(respBody)))
	default:
		return fmt.Errorf("patch ephemeralcontainers HTTP %d: %s", resp.StatusCode, scrubText(scrubber, string(respBody)))
	}
}

func waitForEphemeralContainerRunning(ctx context.Context, client *http.Client, host, ns, pod, containerName string, timeout, interval time.Duration, scrubber *redact.Scrubber) error {
	base := normalizeBaseHost(host)
	endpoint := fmt.Sprintf("%s/api/v1/namespaces/%s/pods/%s", base, url.PathEscape(strings.TrimSpace(ns)), url.PathEscape(strings.TrimSpace(pod)))

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		ready, err := checkEphemeralContainerStatus(waitCtx, client, endpoint, containerName, scrubber)
		if err != nil {
			return err
		}
		if ready {
			return nil
		}

		select {
		case <-waitCtx.Done():
			if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("ephemeral container %q on %s/%s did not reach Running within %s", containerName, ns, pod, timeout)
			}
			return waitCtx.Err()
		case <-ticker.C:
		}
	}
}

func checkEphemeralContainerStatus(ctx context.Context, client *http.Client, endpoint, containerName string, scrubber *redact.Scrubber) (bool, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false, err
	}
	httpReq.Header.Set("Accept", "application/json")

	resp, err := client.Do(httpReq)
	if err != nil {
		return false, scrubRemoteErr(scrubber, fmt.Errorf("poll pod ephemeral container status: %w", err))
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return false, scrubRemoteErr(scrubber, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, fmt.Errorf("poll pod status HTTP %d: %s", resp.StatusCode, scrubText(scrubber, string(body)))
	}

	var pod corev1.Pod
	if err := json.Unmarshal(body, &pod); err != nil {
		return false, fmt.Errorf("decode pod status: %w", err)
	}
	for _, st := range pod.Status.EphemeralContainerStatuses {
		if st.Name != containerName {
			continue
		}
		if st.State.Running != nil {
			return true, nil
		}
		if st.State.Waiting != nil {
			switch st.State.Waiting.Reason {
			case "ImagePullBackOff", "ErrImagePull", "InvalidImageName", "CreateContainerConfigError", "CreateContainerError", "RunContainerError":
				return false, fmt.Errorf("ephemeral container %q failed (%s): %s", containerName, st.State.Waiting.Reason, scrubText(scrubber, st.State.Waiting.Message))
			}
		}
		if st.State.Terminated != nil {
			return false, fmt.Errorf("ephemeral container %q terminated early (exit=%d, reason=%s): %s",
				containerName, st.State.Terminated.ExitCode, st.State.Terminated.Reason, scrubText(scrubber, st.State.Terminated.Message))
		}
	}
	return false, nil
}

func normalizeBaseHost(host string) string {
	base := strings.TrimRight(strings.TrimSpace(host), "/")
	if base != "" && !strings.Contains(base, "://") {
		return "https://" + base
	}
	return base
}
