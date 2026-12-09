package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	adkagent "google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

const (
	localExecToolName        = "run_local_command"
	maxLocalExecArgs         = 64
	maxLocalExecArgBytes     = 4096
	maxLocalExecStreamBytes  = 32 * 1024
	maxLocalExecTimeoutSecs  = 60
	defaultLocalExecWaitKill = 500 * time.Millisecond
)

type localExecToolArgs struct {
	Binary         string   `json:"binary"`
	Args           []string `json:"args"`
	TimeoutSeconds int      `json:"timeoutSeconds,omitempty"`
}

type validatedLocalCmd struct {
	binary            string
	pinnedArgs        []string
	readOnly          bool
	timeoutSeconds    int
	contextName       string
	gcpProject        string
	explicitNamespace string
	commandPreview    string
}

type localExecOutput struct {
	Available  bool
	Binary     string
	ExitCode   int
	ReadOnly   bool
	Stdout     string
	Stderr     string
	Truncated  bool
	DurationMs int64
	Hint       string
}

var hardcodedLocalExecBinaries = map[string]struct{}{
	"kubectl":  {},
	"gcloud":   {},
	"helm":     {},
	"istioctl": {},
	"cilium":   {},
	"hubble":   {},
}

var globalDeniedLocalFlags = map[string]struct{}{
	"--raw":               {},
	"--v":                 {},
	"-v":                  {},
	"--vmodule":           {},
	"--template":          {},
	"--from-file":         {},
	"--from-env-file":     {},
	"--filename":          {},
	"-f":                  {},
	"--kustomize":         {},
	"-k":                  {},
	"--flags-file":        {},
	"--log-http":          {},
	"--show-log":          {},
	"--run-diagnostics":   {},
	"--values":            {},
	"--set-file":          {},
	"--post-renderer":     {},
	"--repository-config": {},
	"--registry-config":   {},
}

var kubectlDeniedFlags = map[string]struct{}{
	"--context":                  {},
	"--kubeconfig":               {},
	"--cluster":                  {},
	"--user":                     {},
	"--server":                   {},
	"-s":                         {},
	"--token":                    {},
	"--username":                 {},
	"--password":                 {},
	"--client-certificate":       {},
	"--client-key":               {},
	"--certificate-authority":    {},
	"--tls-server-name":          {},
	"--insecure-skip-tls-verify": {},
	"--as":                       {},
	"--as-group":                 {},
	"--as-uid":                   {},
	"--as-user-extra":            {},
	"--cache-dir":                {},
}

var kubectlPreVerbFlags = map[string]int{
	"-n":               1,
	"--namespace":      1,
	"-o":               1,
	"--output":         1,
	"-l":               1,
	"--selector":       1,
	"--field-selector": 1,
	"--chunk-size":     1,
	"--sort-by":        1,
	"-A":               0,
	"--all-namespaces": 0,
	"--show-labels":    0,
	"--no-headers":     0,
	"--show-kind":      0,
}

var kubectlValueFlags = map[string]struct{}{
	"-n": {}, "--namespace": {}, "-o": {}, "--output": {}, "-l": {}, "--selector": {},
	"--field-selector": {}, "--chunk-size": {}, "--sort-by": {}, "--tail": {}, "--since": {},
	"--since-time": {}, "-c": {}, "--container": {}, "--limit-bytes": {}, "--replicas": {},
	"--type": {}, "-p": {}, "--patch": {}, "--patch-file": {}, "--from": {}, "--to-revision": {},
	"--revision": {}, "--grace-period": {}, "--timeout": {}, "--prefix": {},
	"--cascade": {}, "--dry-run": {}, "--request-timeout": {}, "--field-manager": {},
	"--subresource": {}, "--skip-wait-for-delete-timeout": {}, "--pod-eviction-timeout": {},
}

var kubectlKnownBoolFlags = map[string]struct{}{
	"-A": {}, "--all-namespaces": {}, "--all": {}, "--force": {}, "--now": {},
	"--ignore-not-found": {}, "--wait": {}, "--show-labels": {}, "--no-headers": {},
	"--timestamps": {}, "--previous": {}, "--overwrite": {}, "--ignore-daemonsets": {},
	"--delete-emptydir-data": {}, "--delete-local-data": {}, "--disable-eviction": {},
	"--namespaced": {}, "--client": {}, "--short": {}, "--show-kind": {},
	"--show-managed-fields": {}, "--allow-missing-template-keys": {}, "--all-containers": {},
	"--watch": {}, "-w": {}, "--follow": {}, "-f": {}, "--recursive": {}, "-R": {},
	"--record": {}, "--prune": {},
}

var kubectlReadOnlyVerbs = map[string]struct{}{
	"get": {}, "describe": {}, "logs": {}, "top": {}, "events": {},
	"explain": {}, "api-resources": {}, "api-versions": {},
	"cluster-info": {}, "version": {}, "diff": {},
	"auth can-i": {}, "rollout status": {}, "rollout history": {},
}

var kubectlMutatingVerbs = map[string]struct{}{
	"scale": {}, "rollout restart": {}, "rollout undo": {},
	"rollout pause": {}, "rollout resume": {},
	"cordon": {}, "uncordon": {}, "drain": {}, "taint": {},
	"label": {}, "annotate": {}, "set image": {}, "set resources": {},
	"set env": {}, "patch": {}, "delete": {},
}

var kubectlProtectedNamespaces = map[string]struct{}{
	"kube-system":     {},
	"kube-public":     {},
	"kube-node-lease": {},
}

var kubectlProtectedNamespaceObjects = map[string]struct{}{
	"default":         {},
	"kube-system":     {},
	"kube-public":     {},
	"kube-node-lease": {},
}

var gcloudDeniedFlags = map[string]struct{}{
	"--account":                     {},
	"--impersonate-service-account": {},
	"--access-token-file":           {},
	"--configuration":               {},
	"--billing-project":             {},
}

var gcloudPreVerbFlags = map[string]int{
	"--project":   1,
	"--format":    1,
	"--filter":    1,
	"--limit":     1,
	"--sort-by":   1,
	"--flatten":   1,
	"--page-size": 1,
	"--zone":      1,
	"--region":    1,
	"--location":  1,
	"--verbosity": 1,
	"--quiet":     0,
	"-q":          0,
}

var gcloudValueFlags = map[string]struct{}{
	"--project": {}, "--format": {}, "--filter": {}, "--limit": {}, "--sort-by": {},
	"--flatten": {}, "--page-size": {}, "--zone": {}, "--region": {}, "--location": {},
	"--verbosity": {}, "--cluster": {}, "--num-nodes": {}, "--size": {}, "--machine-type": {},
	"--node-version": {}, "--cluster-version": {}, "--min-nodes": {}, "--max-nodes": {},
	"--freshness": {}, "--order": {}, "--resource": {},
}

var gcloudReadOnlyPaths = map[string]struct{}{
	"version": {}, "info": {},
	"projects describe": {}, "services list": {},
	"logging read": {}, "logging logs list": {}, "logging sinks list": {},
	"container clusters list": {}, "container clusters describe": {},
	"container node-pools list": {}, "container node-pools describe": {},
	"container operations list": {}, "container operations describe": {},
	"container subnets list": {}, "container subnets describe": {},
	"compute instances list": {}, "compute instances describe": {},
	"compute instance-groups list": {}, "compute instance-groups describe": {},
	"compute zones list": {}, "compute zones describe": {},
	"compute regions list": {}, "compute regions describe": {},
	"compute networks list": {}, "compute networks describe": {},
	"compute subnetworks list": {}, "compute subnetworks describe": {},
	"compute firewall-rules list": {}, "compute firewall-rules describe": {},
	"compute routers list": {}, "compute routers describe": {},
	"compute forwarding-rules list": {}, "compute forwarding-rules describe": {},
	"compute backend-services list": {}, "compute backend-services describe": {},
	"compute target-pools list": {}, "compute target-pools describe": {},
	"compute disks list": {}, "compute disks describe": {},
	"compute addresses list": {}, "compute addresses describe": {},
	"compute tpus list": {}, "compute tpus describe": {},
	"monitoring policies list": {}, "monitoring policies describe": {},
	"monitoring dashboards list": {}, "monitoring dashboards describe": {},
	"monitoring uptime list": {}, "monitoring uptime describe": {},
	"monitoring channels list": {}, "monitoring channels describe": {},
}

var gcloudMutatingPaths = map[string]struct{}{
	"container clusters update":              {},
	"container clusters resize":              {},
	"container clusters upgrade":             {},
	"container node-pools update":            {},
	"container node-pools create":            {},
	"container node-pools rollback":          {},
	"compute instance-groups managed resize": {},
}

var helmDeniedFlags = map[string]struct{}{
	"--kube-context":                  {},
	"--kubeconfig":                    {},
	"--kube-token":                    {},
	"--kube-apiserver":                {},
	"--kube-as-user":                  {},
	"--kube-as-group":                 {},
	"--kube-ca-file":                  {},
	"--kube-insecure-skip-tls-verify": {},
	"--kube-tls-server-name":          {},
	"--ca-file":                       {},
	"--cert-file":                     {},
	"--key-file":                      {},
}

var helmPreVerbFlags = map[string]int{
	"-n":               1,
	"--namespace":      1,
	"-o":               1,
	"--output":         1,
	"--max":            1,
	"--filter":         1,
	"-A":               0,
	"--all-namespaces": 0,
	"--short":          0,
}

var helmValueFlags = map[string]struct{}{
	"-n": {}, "--namespace": {}, "-o": {}, "--output": {}, "--max": {}, "--filter": {},
	"--set": {}, "--set-string": {}, "--version": {}, "--timeout": {}, "--revision": {},
}

var helmReadOnlyVerbs = map[string]struct{}{
	"list": {}, "ls": {}, "status": {}, "history": {},
	"get notes": {}, "get metadata": {},
	"show chart": {}, "show readme": {},
	"version": {}, "repo list": {},
}

var helmMutatingVerbs = map[string]struct{}{
	"rollback": {}, "upgrade": {},
}

var istioctlDeniedFlags = map[string]struct{}{
	"--context":    {},
	"--kubeconfig": {},
	"-c":           {},
}

var istioctlPreVerbFlags = map[string]int{
	"-n":               1,
	"--namespace":      1,
	"-i":               1,
	"--istioNamespace": 1,
	"-o":               1,
	"--output":         1,
	"-A":               0,
	"--all-namespaces": 0,
}

var istioctlReadOnlyVerbs = map[string]struct{}{
	"analyze": {}, "proxy-status": {}, "ps": {}, "version": {},
	"verify-install": {}, "describe": {}, "authz check": {},
}

var ciliumDeniedFlags = map[string]struct{}{
	"--context":    {},
	"--kubeconfig": {},
}

var ciliumPreVerbFlags = map[string]int{
	"-n":          1,
	"--namespace": 1,
	"-o":          1,
	"--output":    1,
}

var hubbleDeniedFlags = map[string]struct{}{
	"--config":               {},
	"--tls-ca-cert-files":    {},
	"--tls-client-cert-file": {},
	"--tls-client-key-file":  {},
}

var hubblePreVerbFlags = map[string]int{
	"--server":    1,
	"-n":          1,
	"--namespace": 1,
	"-o":          1,
	"--output":    1,
	"--last":      1,
	"--since":     1,
	"--until":     1,
	"--verdict":   1,
	"--type":      1,
	"--protocol":  1,
	"--pod":       1,
	"--from-pod":  1,
	"--to-pod":    1,
}

var hubbleReadOnlyVerbs = map[string]struct{}{
	"status": {}, "observe": {}, "list": {}, "version": {},
}

func splitFlagToken(arg string) (name, val string, hasEq bool) {
	if idx := strings.IndexByte(arg, '='); idx > 0 {
		return arg[:idx], arg[idx+1:], true
	}
	return arg, "", false
}

func hasControlOrNUL(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func isForbiddenFileTemplateFormat(val string) bool {
	low := strings.ToLower(strings.TrimSpace(val))
	return strings.Contains(low, "go-template-file") ||
		strings.Contains(low, "jsonpath-file") ||
		strings.Contains(low, "custom-columns-file")
}

func containsNormalizedKubectlSecret(token string) bool {
	for _, commaPart := range strings.Split(token, ",") {
		for _, slashPart := range strings.Split(commaPart, "/") {
			seg := strings.ToLower(strings.TrimSpace(slashPart))
			if seg == "" {
				continue
			}
			base := seg
			if dot := strings.IndexByte(seg, '.'); dot >= 0 {
				base = seg[:dot]
			}
			if base == "secret" || base == "secrets" {
				return true
			}
		}
	}
	return false
}

func isLocalFilePathArg(arg string) bool {
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "./") ||
		strings.HasPrefix(trimmed, "../") || strings.HasPrefix(trimmed, "~") ||
		strings.Contains(trimmed, "..") || strings.Contains(trimmed, "\\") {
		return true
	}
	return false
}

func isLoopbackServerAddr(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "unix://") {
		return false
	}
	for _, pref := range []string{"tls://", "http://", "https://", "dns:///"} {
		if strings.HasPrefix(low, pref) {
			s = s[len(pref):]
			break
		}
	}
	host := s
	if h, _, err := net.SplitHostPort(s); err == nil {
		host = h
	}
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Unmap().IsLoopback()
}

func clampLocalExecTimeout(requested, cfgDefault int) int {
	t := requested
	if t <= 0 {
		t = cfgDefault
	}
	if t <= 0 {
		t = config.DefaultLocalExecTimeoutSeconds
	}
	if t < 1 {
		return 1
	}
	if t > maxLocalExecTimeoutSecs {
		return maxLocalExecTimeoutSecs
	}
	return t
}

// classifyAndPinLocalCommand validates binary + argv using a flag-aware per-binary parser,
// enforces all hard-deny rules, classifies closed read-only vs closed mutating verbs,
// and injects mandatory context/project pinning flags.
func classifyAndPinLocalCommand(
	cfg config.LocalExecConfig,
	airgapped bool,
	liveCtx, kubeconfigPath, gcpProject string,
	rawBinary string,
	rawArgs []string,
	requestedTimeout int,
) (*validatedLocalCmd, error) {
	if !cfg.Enabled {
		return nil, errors.New("local CLI execution is disabled in configuration")
	}

	bin := strings.TrimSpace(rawBinary)
	if bin == "" || hasControlOrNUL(bin) || strings.ContainsAny(bin, `/\`) || strings.Contains(bin, "..") {
		return nil, fmt.Errorf("invalid local CLI binary %q", rawBinary)
	}
	if _, ok := hardcodedLocalExecBinaries[bin]; !ok {
		return nil, fmt.Errorf("local CLI binary %q is not in the allowlist", bin)
	}
	allowedBins := cfg.AllowedBinaries
	if len(allowedBins) == 0 {
		allowedBins = config.DefaultLocalExecAllowedBinaries()
	}
	if !slices.Contains(allowedBins, bin) {
		return nil, fmt.Errorf("local CLI binary %q is not enabled in localExec.allowedBinaries", bin)
	}

	if len(rawArgs) == 0 {
		return nil, errors.New("args must not be empty")
	}
	if len(rawArgs) > maxLocalExecArgs {
		return nil, fmt.Errorf("args exceeds maximum length of %d", maxLocalExecArgs)
	}
	for _, arg := range rawArgs {
		if len(arg) > maxLocalExecArgBytes {
			return nil, fmt.Errorf("argument exceeds maximum byte length of %d", maxLocalExecArgBytes)
		}
		if hasControlOrNUL(arg) {
			return nil, errors.New("arguments must not contain NUL or ASCII control characters")
		}
		if strings.HasPrefix(arg, "@") {
			return nil, errors.New("file-expansion argument (@path) is blocked")
		}
	}

	// Global hard-deny scan across all binaries.
	for i := 0; i < len(rawArgs); i++ {
		arg := rawArgs[i]
		name, val, hasEq := splitFlagToken(arg)
		if _, denied := globalDeniedLocalFlags[name]; denied {
			return nil, fmt.Errorf("flag %q is blocked by local CLI security policy", name)
		}
		// Reject ALL compact/bundled single-dash shorthand tokens (e.g. -v6, -f/etc/passwd,
		// -nkube-system, -Anprod, -c/tmp/evil) so pflag attached/bundled shorthands cannot
		// bypass denied-flag, namespace-scoping, or protected-delete checks.
		if strings.HasPrefix(name, "-") && !strings.HasPrefix(name, "--") && len(name) > 2 {
			return nil, fmt.Errorf("compact/bundled short flag %q is blocked by local CLI security policy", name)
		}
		if name == "--patch-file" {
			return nil, errors.New("flag \"--patch-file\" is blocked by local CLI security policy")
		}
		if name == "--verbosity" {
			v := val
			if !hasEq && i+1 < len(rawArgs) {
				v = rawArgs[i+1]
			}
			if strings.EqualFold(strings.TrimSpace(v), "debug") {
				return nil, errors.New("--verbosity=debug is blocked by local CLI security policy")
			}
		}
		if isForbiddenFileTemplateFormat(arg) {
			return nil, errors.New("template/output file format is blocked by local CLI security policy")
		}
		if (name == "-o" || name == "--output") && !hasEq && i+1 < len(rawArgs) {
			if isForbiddenFileTemplateFormat(rawArgs[i+1]) {
				return nil, errors.New("template/output file format is blocked by local CLI security policy")
			}
		}
	}

	var res *validatedLocalCmd
	var err error
	switch bin {
	case "kubectl":
		res, err = parseAndPinKubectl(liveCtx, kubeconfigPath, rawArgs)
	case "gcloud":
		res, err = parseAndPinGcloud(airgapped, gcpProject, rawArgs)
	case "helm":
		res, err = parseAndPinHelm(airgapped, liveCtx, kubeconfigPath, rawArgs)
	case "istioctl":
		res, err = parseAndPinIstioctl(liveCtx, kubeconfigPath, rawArgs)
	case "cilium":
		res, err = parseAndPinCilium(liveCtx, rawArgs)
	case "hubble":
		res, err = parseAndPinHubble(airgapped, rawArgs)
	default:
		return nil, fmt.Errorf("unsupported local CLI binary %q", bin)
	}
	if err != nil {
		return nil, err
	}

	if !res.readOnly {
		for _, a := range res.pinnedArgs {
			if strings.Contains(a, "<REDACTED") {
				return nil, errors.New("mutating local CLI arguments must not contain <REDACTED> placeholders")
			}
		}
	}
	res.timeoutSeconds = clampLocalExecTimeout(requestedTimeout, cfg.TimeoutSeconds)
	res.commandPreview = res.binary + " " + strings.Join(res.pinnedArgs, " ")
	return res, nil
}

func parsePreVerbFlags(args []string, allowed map[string]int) (verbIdx int, err error) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return -1, errors.New("double-dash '--' before subcommand verb is blocked")
		}
		if !strings.HasPrefix(arg, "-") {
			return i, nil
		}
		name, _, hasEq := splitFlagToken(arg)
		arity, ok := allowed[name]
		if !ok {
			return -1, fmt.Errorf("unrecognized or disallowed pre-verb flag %q", name)
		}
		if arity == 1 && !hasEq {
			if i+1 >= len(args) {
				return -1, fmt.Errorf("flag %q missing required value", name)
			}
			i++
		}
	}
	return -1, errors.New("missing subcommand verb")
}

func parseAndPinKubectl(liveCtx, kubeconfigPath string, rawArgs []string) (*validatedLocalCmd, error) {
	ctxName := strings.TrimSpace(liveCtx)
	if ctxName == "" || hasControlOrNUL(ctxName) {
		return nil, errors.New("kubectl execution requires an active kube context")
	}
	for _, arg := range rawArgs {
		name, _, _ := splitFlagToken(arg)
		if _, denied := kubectlDeniedFlags[name]; denied {
			return nil, fmt.Errorf("kubectl flag %q is blocked (context/auth is pinned by kais)", name)
		}
	}

	verbIdx, err := parsePreVerbFlags(rawArgs, kubectlPreVerbFlags)
	if err != nil {
		return nil, err
	}

	// Scan all flags & positionals across argv.
	var positionals []string
	var explicitNS string
	var allNS bool
	var deleteAllFlag bool
	var fromValues []string

	for i := 0; i < len(rawArgs); i++ {
		arg := rawArgs[i]
		if arg == "--" {
			if i+1 < len(rawArgs) {
				positionals = append(positionals, rawArgs[i+1:]...)
			}
			break
		}
		if strings.HasPrefix(arg, "-") {
			name, val, hasEq := splitFlagToken(arg)
			if _, takesVal := kubectlValueFlags[name]; takesVal {
				if !hasEq {
					if i+1 >= len(rawArgs) {
						return nil, fmt.Errorf("kubectl flag %q missing required value", name)
					}
					val = rawArgs[i+1]
					i++
				}
			} else if !hasEq {
				if _, isBool := kubectlKnownBoolFlags[name]; !isBool {
					return nil, fmt.Errorf("kubectl flag %q must use --flag=value form (unrecognized space-separated flags are blocked)", name)
				}
			}
			switch name {
			case "-n", "--namespace":
				explicitNS = strings.TrimSpace(val)
			case "-A", "--all-namespaces":
				allNS = true
			case "--all":
				deleteAllFlag = true
			case "--from":
				fromValues = append(fromValues, val)
			}
			continue
		}
		if i >= verbIdx {
			positionals = append(positionals, arg)
		}
	}
	if len(positionals) == 0 {
		return nil, errors.New("kubectl missing subcommand verb")
	}

	verb := strings.ToLower(positionals[0])
	switch verb {
	case "config", "run", "exec", "attach", "debug", "cp", "proxy", "port-forward", "plugin", "krew":
		return nil, fmt.Errorf("kubectl subcommand %q is blocked by security policy", verb)
	}

	cmdKey := verb
	argStart := 1
	switch verb {
	case "auth", "rollout", "set", "create":
		if len(positionals) < 2 {
			return nil, fmt.Errorf("kubectl %q requires a subcommand", verb)
		}
		sub := strings.ToLower(positionals[1])
		cmdKey = verb + " " + sub
		argStart = 2
	}

	if cmdKey == "create token" {
		return nil, errors.New("kubectl create token is blocked by security policy")
	}

	// Normalized v1/secret block across ALL verbs (positionals and --from flags).
	for _, pos := range positionals[argStart:] {
		if containsNormalizedKubectlSecret(pos) {
			return nil, errors.New("kubectl access to Kubernetes Secrets is blocked by security policy")
		}
	}
	for _, fv := range fromValues {
		if containsNormalizedKubectlSecret(fv) {
			return nil, errors.New("kubectl --from referencing Kubernetes Secrets is blocked by security policy")
		}
	}

	var readOnly bool
	if _, ok := kubectlReadOnlyVerbs[cmdKey]; ok {
		readOnly = true
	} else if _, ok := kubectlMutatingVerbs[cmdKey]; ok {
		readOnly = false
	} else {
		return nil, fmt.Errorf("kubectl subcommand %q is not in the closed read-only or mutating allowlist", cmdKey)
	}

	// CO-1: Enforce strict parity with policy.IsProtectedDeleteTarget on kubectl delete.
	if cmdKey == "delete" {
		if err := validateKubectlDeleteTargets(positionals[argStart:], explicitNS, allNS, deleteAllFlag); err != nil {
			return nil, err
		}
	}

	pinned := make([]string, 0, len(rawArgs)+2)
	if kc := strings.TrimSpace(kubeconfigPath); kc != "" && !hasControlOrNUL(kc) {
		pinned = append(pinned, "--kubeconfig="+kc)
	}
	pinned = append(pinned, "--context="+ctxName)
	pinned = append(pinned, rawArgs...)
	return &validatedLocalCmd{
		binary:            "kubectl",
		pinnedArgs:        pinned,
		readOnly:          readOnly,
		contextName:       ctxName,
		explicitNamespace: explicitNS,
	}, nil
}

func isKubectlNamespaceResourceType(raw string) bool {
	base := strings.ToLower(strings.TrimSpace(raw))
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	return base == "ns" || base == "namespace" || base == "namespaces"
}

func validateKubectlDeleteTargets(pos []string, explicitNS string, allNS, deleteAllFlag bool) error {
	if allNS {
		return errors.New("kubectl delete with -A/--all-namespaces is blocked")
	}
	if len(pos) == 0 {
		return errors.New("kubectl delete requires an explicit target resource")
	}

	hasNamespaceTarget := false
	hasNonNamespaceTarget := false
	var targetNSNames []string

	// Inspect pos[0] (may be "ns", "pods,ns", "pod/foo", or "ns/foo").
	firstHasSlash := false
	firstHasBareNS := false
	for _, piece := range strings.Split(pos[0], ",") {
		parts := strings.SplitN(piece, "/", 2)
		if isKubectlNamespaceResourceType(parts[0]) {
			hasNamespaceTarget = true
			if len(parts) == 2 {
				firstHasSlash = true
				name := strings.ToLower(strings.TrimSpace(parts[1]))
				if name == "" {
					return errors.New("kubectl delete namespace requires an explicit non-protected namespace name")
				}
				targetNSNames = append(targetNSNames, name)
			} else {
				firstHasBareNS = true
			}
		} else if strings.TrimSpace(parts[0]) != "" {
			hasNonNamespaceTarget = true
			if len(parts) == 2 {
				firstHasSlash = true
			}
		}
	}

	// Inspect ALL remaining positionals so multi-target "pod/foo ns/kube-system" or
	// mixed resource tokens can never slip past protected-namespace checks.
	for _, extra := range pos[1:] {
		if strings.Contains(extra, "/") {
			for _, piece := range strings.Split(extra, ",") {
				parts := strings.SplitN(piece, "/", 2)
				if isKubectlNamespaceResourceType(parts[0]) {
					hasNamespaceTarget = true
					name := ""
					if len(parts) == 2 {
						name = strings.ToLower(strings.TrimSpace(parts[1]))
					}
					if name == "" {
						return errors.New("kubectl delete namespace requires an explicit non-protected namespace name")
					}
					targetNSNames = append(targetNSNames, name)
				} else if strings.TrimSpace(parts[0]) != "" {
					hasNonNamespaceTarget = true
				}
			}
			continue
		}
		if firstHasBareNS {
			targetNSNames = append(targetNSNames, strings.ToLower(strings.TrimSpace(extra)))
		} else if isKubectlNamespaceResourceType(extra) && firstHasSlash {
			return errors.New("kubectl delete mixing resource/name and bare namespace resource is blocked")
		}
	}

	if hasNamespaceTarget {
		if deleteAllFlag {
			return errors.New("kubectl delete namespace --all is blocked")
		}
		if len(targetNSNames) == 0 {
			return errors.New("kubectl delete namespace requires an explicit non-protected namespace name")
		}
		for _, n := range targetNSNames {
			if _, protected := kubectlProtectedNamespaceObjects[n]; protected {
				return fmt.Errorf("kubectl delete of protected namespace %q is blocked", n)
			}
		}
	}

	if hasNonNamespaceTarget {
		nsLow := strings.ToLower(strings.TrimSpace(explicitNS))
		if nsLow == "" {
			return errors.New("kubectl delete requires an explicit -n/--namespace (implicit namespace is blocked)")
		}
		if _, protected := kubectlProtectedNamespaces[nsLow]; protected {
			return fmt.Errorf("kubectl delete inside protected system namespace %q is blocked", nsLow)
		}
	}
	return nil
}

func parseAndPinGcloud(airgapped bool, gcpProject string, rawArgs []string) (*validatedLocalCmd, error) {
	if airgapped {
		return nil, errors.New("gcloud execution is blocked by --airgapped policy")
	}
	resolvedProj := strings.TrimSpace(gcpProject)
	if resolvedProj != "" && !IsValidGCPProjectID(resolvedProj) {
		resolvedProj = ""
	}

	var explicitProj string
	hasQuiet := false
	for i := 0; i < len(rawArgs); i++ {
		arg := rawArgs[i]
		name, val, hasEq := splitFlagToken(arg)
		if _, denied := gcloudDeniedFlags[name]; denied {
			return nil, fmt.Errorf("gcloud flag %q is blocked by security policy", name)
		}
		if name == "--project" {
			if !hasEq && i+1 < len(rawArgs) {
				val = rawArgs[i+1]
				i++
			}
			val = strings.TrimSpace(val)
			if !IsValidGCPProjectID(val) {
				return nil, fmt.Errorf("gcloud --project %q is not a valid GCP project ID", val)
			}
			if resolvedProj != "" && val != resolvedProj {
				return nil, fmt.Errorf("gcloud --project %q does not match active pinned project %q", val, resolvedProj)
			}
			explicitProj = val
		}
		if name == "--quiet" || name == "-q" {
			hasQuiet = true
		}
	}

	verbIdx, err := parsePreVerbFlags(rawArgs, gcloudPreVerbFlags)
	if err != nil {
		return nil, err
	}

	// Collect positional command tokens (skipping flag values) starting from verbIdx.
	var positionals []string
	for i := verbIdx; i < len(rawArgs); i++ {
		arg := rawArgs[i]
		if arg == "--" {
			for _, trailing := range rawArgs[i+1:] {
				positionals = append(positionals, strings.ToLower(strings.TrimSpace(trailing)))
			}
			break
		}
		if strings.HasPrefix(arg, "-") {
			name, _, hasEq := splitFlagToken(arg)
			if _, takesVal := gcloudValueFlags[name]; takesVal && !hasEq && i+1 < len(rawArgs) {
				i++
			}
			continue
		}
		positionals = append(positionals, strings.ToLower(strings.TrimSpace(arg)))
	}
	// Strip leading alpha / beta release tracks before classification.
	for len(positionals) > 0 && (positionals[0] == "alpha" || positionals[0] == "beta") {
		positionals = positionals[1:]
	}
	if len(positionals) == 0 {
		return nil, errors.New("gcloud missing command group/verb")
	}

	// Hard-deny sensitive/destructive gcloud groups & commands.
	switch positionals[0] {
	case "auth", "secrets", "kms", "config":
		return nil, fmt.Errorf("gcloud group %q is blocked by security policy", positionals[0])
	}
	joinedFull := strings.Join(positionals, " ")
	for _, blockedPrefix := range []string{
		"iam service-accounts keys",
		"compute ssh",
		"compute scp",
		"compute start-iap-tunnel",
		"container clusters get-credentials",
		"projects delete",
		"container clusters delete",
		"container node-pools delete",
		"compute instances delete",
	} {
		if joinedFull == blockedPrefix || strings.HasPrefix(joinedFull, blockedPrefix+" ") {
			return nil, fmt.Errorf("gcloud command %q is blocked by security policy", blockedPrefix)
		}
	}

	// Exact command-path prefix match (longest first up to 4 tokens) so
	// "compute instances create describe" cannot match "compute instances describe".
	readOnly, matched := matchGcloudAllowlist(positionals)
	if !matched {
		return nil, fmt.Errorf("gcloud command %q is not in the closed read-only or mutating allowlist", joinedFull)
	}

	pinned := make([]string, 0, len(rawArgs)+2)
	pinned = append(pinned, rawArgs...)
	if !hasQuiet {
		pinned = append(pinned, "--quiet")
	}
	effectiveProj := resolvedProj
	if effectiveProj == "" {
		effectiveProj = explicitProj
	}
	if resolvedProj != "" && explicitProj == "" {
		pinned = append(pinned, "--project="+resolvedProj)
	}
	return &validatedLocalCmd{
		binary:     "gcloud",
		pinnedArgs: pinned,
		readOnly:   readOnly,
		gcpProject: effectiveProj,
	}, nil
}

func matchGcloudAllowlist(pos []string) (readOnly bool, matched bool) {
	maxDepth := min(len(pos), 4)
	for depth := maxDepth; depth >= 1; depth-- {
		candidate := strings.Join(pos[:depth], " ")
		if _, ok := gcloudReadOnlyPaths[candidate]; ok {
			return true, true
		}
		if _, ok := gcloudMutatingPaths[candidate]; ok {
			return false, true
		}
	}
	return false, false
}

func parseAndPinHelm(airgapped bool, liveCtx, kubeconfigPath string, rawArgs []string) (*validatedLocalCmd, error) {
	ctxName := strings.TrimSpace(liveCtx)
	if ctxName == "" || hasControlOrNUL(ctxName) {
		return nil, errors.New("helm execution requires an active kube context")
	}
	for _, arg := range rawArgs {
		name, _, _ := splitFlagToken(arg)
		if _, denied := helmDeniedFlags[name]; denied {
			return nil, fmt.Errorf("helm flag %q is blocked by security policy", name)
		}
		if airgapped {
			low := strings.ToLower(arg)
			if strings.Contains(low, "http://") || strings.Contains(low, "https://") || strings.Contains(low, "oci://") {
				return nil, errors.New("remote helm chart/repo URLs are blocked by --airgapped policy")
			}
		}
	}

	verbIdx, err := parsePreVerbFlags(rawArgs, helmPreVerbFlags)
	if err != nil {
		return nil, err
	}

	var positionals []string
	var explicitNS string
	for i := 0; i < len(rawArgs); i++ {
		arg := rawArgs[i]
		if arg == "--" {
			if i+1 < len(rawArgs) {
				positionals = append(positionals, rawArgs[i+1:]...)
			}
			break
		}
		if strings.HasPrefix(arg, "-") {
			name, val, hasEq := splitFlagToken(arg)
			if _, takesVal := helmValueFlags[name]; takesVal && !hasEq && i+1 < len(rawArgs) {
				val = rawArgs[i+1]
				i++
			}
			if name == "-n" || name == "--namespace" {
				explicitNS = strings.TrimSpace(val)
			}
			continue
		}
		if i >= verbIdx {
			positionals = append(positionals, arg)
		}
	}
	if len(positionals) == 0 {
		return nil, errors.New("helm missing subcommand verb")
	}

	verb := strings.ToLower(positionals[0])
	switch verb {
	case "plugin", "env":
		return nil, fmt.Errorf("helm subcommand %q is blocked by security policy", verb)
	}
	cmdKey := verb
	argStart := 1
	if verb == "get" || verb == "show" || verb == "repo" {
		if len(positionals) < 2 {
			return nil, fmt.Errorf("helm %q requires a subcommand", verb)
		}
		cmdKey = verb + " " + strings.ToLower(positionals[1])
		argStart = 2
	}
	switch cmdKey {
	case "get values", "get all", "get manifest", "get hooks":
		return nil, fmt.Errorf("helm %q is blocked to prevent Secret/value exfiltration", cmdKey)
	}
	if verb == "show" {
		for _, pos := range positionals[argStart:] {
			if isLocalFilePathArg(pos) {
				return nil, errors.New("helm show on local filesystem paths is blocked")
			}
		}
	}

	var readOnly bool
	if _, ok := helmReadOnlyVerbs[cmdKey]; ok {
		readOnly = true
	} else if _, ok := helmMutatingVerbs[cmdKey]; ok {
		readOnly = false
	} else {
		return nil, fmt.Errorf("helm subcommand %q is not in the closed read-only or mutating allowlist", cmdKey)
	}

	pinned := make([]string, 0, len(rawArgs)+2)
	if kc := strings.TrimSpace(kubeconfigPath); kc != "" && !hasControlOrNUL(kc) {
		pinned = append(pinned, "--kubeconfig="+kc)
	}
	pinned = append(pinned, "--kube-context="+ctxName)
	pinned = append(pinned, rawArgs...)
	return &validatedLocalCmd{
		binary:            "helm",
		pinnedArgs:        pinned,
		readOnly:          readOnly,
		contextName:       ctxName,
		explicitNamespace: explicitNS,
	}, nil
}

func parseAndPinIstioctl(liveCtx, kubeconfigPath string, rawArgs []string) (*validatedLocalCmd, error) {
	ctxName := strings.TrimSpace(liveCtx)
	if ctxName == "" || hasControlOrNUL(ctxName) {
		return nil, errors.New("istioctl execution requires an active kube context")
	}
	for _, arg := range rawArgs {
		name, _, _ := splitFlagToken(arg)
		if _, denied := istioctlDeniedFlags[name]; denied {
			return nil, fmt.Errorf("istioctl flag %q is blocked by security policy", name)
		}
	}

	verbIdx, err := parsePreVerbFlags(rawArgs, istioctlPreVerbFlags)
	if err != nil {
		return nil, err
	}
	var positionals []string
	var explicitNS string
	for i := 0; i < len(rawArgs); i++ {
		arg := rawArgs[i]
		if arg == "--" {
			if i+1 < len(rawArgs) {
				positionals = append(positionals, rawArgs[i+1:]...)
			}
			break
		}
		if strings.HasPrefix(arg, "-") {
			name, val, hasEq := splitFlagToken(arg)
			if arity, ok := istioctlPreVerbFlags[name]; ok && arity == 1 && !hasEq && i+1 < len(rawArgs) {
				val = rawArgs[i+1]
				i++
			}
			if name == "-n" || name == "--namespace" {
				explicitNS = strings.TrimSpace(val)
			}
			continue
		}
		if i >= verbIdx {
			positionals = append(positionals, arg)
		}
	}
	if len(positionals) == 0 {
		return nil, errors.New("istioctl missing subcommand verb")
	}

	verb := strings.ToLower(positionals[0])
	switch verb {
	case "install", "uninstall", "proxy", "port-forward", "dashboard":
		return nil, fmt.Errorf("istioctl subcommand %q is blocked by security policy", verb)
	case "proxy-config", "pc":
		if len(positionals) >= 2 && strings.Contains(strings.ToLower(positionals[1]), "secret") {
			return nil, errors.New("istioctl proxy-config secret is blocked by security policy")
		}
		return nil, fmt.Errorf("istioctl subcommand %q is not in the closed allowlist", verb)
	}

	cmdKey := verb
	if verb == "authz" {
		if len(positionals) < 2 {
			return nil, errors.New("istioctl authz requires a subcommand")
		}
		cmdKey = "authz " + strings.ToLower(positionals[1])
	}
	if _, ok := istioctlReadOnlyVerbs[cmdKey]; !ok {
		return nil, fmt.Errorf("istioctl subcommand %q is not in the closed read-only allowlist", cmdKey)
	}
	if cmdKey == "analyze" && len(positionals) > 1 {
		return nil, errors.New("istioctl analyze is cluster-only; local file arguments are blocked")
	}

	pinned := make([]string, 0, len(rawArgs)+2)
	if kc := strings.TrimSpace(kubeconfigPath); kc != "" && !hasControlOrNUL(kc) {
		pinned = append(pinned, "--kubeconfig="+kc)
	}
	pinned = append(pinned, "--context="+ctxName)
	pinned = append(pinned, rawArgs...)
	return &validatedLocalCmd{
		binary:            "istioctl",
		pinnedArgs:        pinned,
		readOnly:          true,
		contextName:       ctxName,
		explicitNamespace: explicitNS,
	}, nil
}

func parseAndPinCilium(liveCtx string, rawArgs []string) (*validatedLocalCmd, error) {
	ctxName := strings.TrimSpace(liveCtx)
	if ctxName == "" || hasControlOrNUL(ctxName) {
		return nil, errors.New("cilium execution requires an active kube context")
	}
	for _, arg := range rawArgs {
		name, _, _ := splitFlagToken(arg)
		if _, denied := ciliumDeniedFlags[name]; denied {
			return nil, fmt.Errorf("cilium flag %q is blocked by security policy", name)
		}
	}
	verbIdx, err := parsePreVerbFlags(rawArgs, ciliumPreVerbFlags)
	if err != nil {
		return nil, err
	}
	var positionals []string
	var explicitNS string
	for i := 0; i < len(rawArgs); i++ {
		arg := rawArgs[i]
		if arg == "--" {
			for _, trailing := range rawArgs[i+1:] {
				positionals = append(positionals, strings.ToLower(trailing))
			}
			break
		}
		if strings.HasPrefix(arg, "-") {
			name, val, hasEq := splitFlagToken(arg)
			if arity, ok := ciliumPreVerbFlags[name]; ok && arity == 1 && !hasEq && i+1 < len(rawArgs) {
				val = rawArgs[i+1]
				i++
			}
			if name == "-n" || name == "--namespace" {
				explicitNS = strings.TrimSpace(val)
			}
			continue
		}
		if i >= verbIdx {
			positionals = append(positionals, strings.ToLower(arg))
		}
	}
	if len(positionals) == 0 {
		return nil, errors.New("cilium missing subcommand verb")
	}
	cmdKey := positionals[0]
	if cmdKey == "clustermesh" && len(positionals) >= 2 {
		cmdKey = "clustermesh " + positionals[1]
	}
	switch cmdKey {
	case "status", "version", "clustermesh status":
	default:
		return nil, fmt.Errorf("cilium subcommand %q is not in the closed read-only allowlist", cmdKey)
	}
	pinned := make([]string, 0, len(rawArgs)+1)
	pinned = append(pinned, "--context="+ctxName)
	pinned = append(pinned, rawArgs...)
	return &validatedLocalCmd{
		binary:            "cilium",
		pinnedArgs:        pinned,
		readOnly:          true,
		contextName:       ctxName,
		explicitNamespace: explicitNS,
	}, nil
}

func parseAndPinHubble(airgapped bool, rawArgs []string) (*validatedLocalCmd, error) {
	for i := 0; i < len(rawArgs); i++ {
		arg := rawArgs[i]
		name, val, hasEq := splitFlagToken(arg)
		if _, denied := hubbleDeniedFlags[name]; denied {
			return nil, fmt.Errorf("hubble flag %q is blocked by security policy", name)
		}
		if name == "--server" {
			if !hasEq && i+1 < len(rawArgs) {
				val = rawArgs[i+1]
				i++
			}
			if airgapped && !isLoopbackServerAddr(val) {
				return nil, fmt.Errorf("hubble --server %q is blocked by --airgapped policy (loopback only)", val)
			}
		}
	}

	verbIdx, err := parsePreVerbFlags(rawArgs, hubblePreVerbFlags)
	if err != nil {
		return nil, err
	}
	var positionals []string
	var explicitNS string
	for i := 0; i < len(rawArgs); i++ {
		arg := rawArgs[i]
		if arg == "--" {
			for _, trailing := range rawArgs[i+1:] {
				positionals = append(positionals, strings.ToLower(trailing))
			}
			break
		}
		if strings.HasPrefix(arg, "-") {
			name, val, hasEq := splitFlagToken(arg)
			if arity, ok := hubblePreVerbFlags[name]; ok && arity == 1 && !hasEq && i+1 < len(rawArgs) {
				val = rawArgs[i+1]
				i++
			}
			if name == "-n" || name == "--namespace" {
				explicitNS = strings.TrimSpace(val)
			}
			continue
		}
		if i >= verbIdx {
			positionals = append(positionals, strings.ToLower(arg))
		}
	}
	if len(positionals) == 0 {
		return nil, errors.New("hubble missing subcommand verb")
	}
	verb := positionals[0]
	if _, ok := hubbleReadOnlyVerbs[verb]; !ok {
		return nil, fmt.Errorf("hubble subcommand %q is not in the closed read-only allowlist", verb)
	}
	return &validatedLocalCmd{
		binary:            "hubble",
		pinnedArgs:        append([]string(nil), rawArgs...),
		readOnly:          true,
		explicitNamespace: explicitNS,
	}, nil
}

func buildMinimalLocalExecEnv(binary, kubeconfigPath string) []string {
	keys := []string{"PATH", "HOME", "USER", "TMPDIR", "LANG", "LC_ALL", "TZ"}
	if binary == "gcloud" {
		keys = append(keys, "CLOUDSDK_CONFIG", "XDG_CONFIG_HOME", "GOOGLE_APPLICATION_CREDENTIALS")
	}
	env := make([]string, 0, len(keys)+3)
	for _, k := range keys {
		if v, ok := os.LookupEnv(k); ok && !hasCRLFNUL(v) {
			env = append(env, k+"="+v)
		}
	}
	if binary != "gcloud" {
		if kc := strings.TrimSpace(kubeconfigPath); kc != "" && !hasCRLFNUL(kc) {
			env = append(env, "KUBECONFIG="+kc)
		} else if envKC, ok := os.LookupEnv("KUBECONFIG"); ok && strings.TrimSpace(envKC) != "" && !hasCRLFNUL(envKC) {
			env = append(env, "KUBECONFIG="+envKC)
		}
	}
	env = append(env, "NO_COLOR=1", "TERM=dumb")
	return env
}

type localExecToolsetOptions struct {
	cfg            config.LocalExecConfig
	gcpCfg         config.GCPMCPConfig
	airgapped      bool
	kubeconfigPath string
	gcpAuth        *gcpAuthProvider
	deps           toolDeps
	lookPathFn     func(file string) (string, error)
}

type localExecToolset struct {
	cfg            config.LocalExecConfig
	gcpCfg         config.GCPMCPConfig
	airgapped      bool
	kubeconfigPath string
	gcpAuth        *gcpAuthProvider
	deps           toolDeps
	lookPathFn     func(file string) (string, error)
	tool           tool.Tool
}

func newLocalExecToolset(opts localExecToolsetOptions) (*localExecToolset, error) {
	ts := &localExecToolset{
		cfg:            opts.cfg,
		gcpCfg:         opts.gcpCfg,
		airgapped:      opts.airgapped,
		kubeconfigPath: strings.TrimSpace(opts.kubeconfigPath),
		gcpAuth:        opts.gcpAuth,
		deps:           opts.deps,
		lookPathFn:     opts.lookPathFn,
	}
	if ts.lookPathFn == nil {
		ts.lookPathFn = exec.LookPath
	}
	t, err := functiontool.New(functiontool.Config{
		Name:        localExecToolName,
		Description: "Execute an allowlisted local SRE CLI binary (kubectl, gcloud, helm, istioctl, cilium, hubble) directly via argv (no shell). Read-only inspection commands auto-run; mutating commands are blocked in observe mode and require explicit human confirmation in propose/auto-safe.",
	}, ts.runTool)
	if err != nil {
		return nil, err
	}
	ts.tool = t
	return ts, nil
}

func (ts *localExecToolset) Name() string { return "kais_local_exec_toolset" }

func (ts *localExecToolset) Tools(_ adkagent.ReadonlyContext) ([]tool.Tool, error) {
	if !ts.cfg.Enabled {
		return nil, nil
	}
	return []tool.Tool{ts.tool}, nil
}

func (ts *localExecToolset) resolvePinnedGCPProject(ctx context.Context, liveCtx string) string {
	if ts.airgapped {
		return ""
	}
	if ts.gcpAuth != nil {
		proj, _, _ := ts.gcpAuth.ResolveProject(ctx, liveCtx, ts.gcpCfg)
		if IsValidGCPProjectID(proj) {
			return proj
		}
	}
	if IsValidGCPProjectID(ts.gcpCfg.Project) {
		return strings.TrimSpace(ts.gcpCfg.Project)
	}
	if proj, ok := ExtractGKEProjectFromContext(liveCtx); ok {
		return proj
	}
	return ""
}

func (ts *localExecToolset) validateArgs(ctx context.Context, args localExecToolArgs) (*validatedLocalCmd, error) {
	liveCtx := ""
	if ts.deps.sc != nil {
		liveCtx = ts.deps.sc.ClusterContext()
	}
	gcpProj := ""
	if strings.TrimSpace(args.Binary) == "gcloud" {
		gcpProj = ts.resolvePinnedGCPProject(ctx, liveCtx)
	}
	return classifyAndPinLocalCommand(
		ts.cfg, ts.airgapped, liveCtx, ts.kubeconfigPath, gcpProj,
		args.Binary, args.Args, args.TimeoutSeconds,
	)
}

func (ts *localExecToolset) runTool(ctx adkagent.Context, args localExecToolArgs) (map[string]any, error) {
	ts.deps.sc.toolMu.Lock()
	defer ts.deps.sc.toolMu.Unlock()

	if ctx.ToolConfirmation() != nil {
		return ts.handleTurn2(ctx), nil
	}

	validated, err := ts.validateArgs(ctx, args)
	if err != nil {
		return nil, err
	}

	if validated.readOnly {
		out, execErr := ts.executeValidated(ctx, validated)
		if execErr != nil {
			return nil, execErr
		}
		return localExecOutputToMap(out), nil
	}

	return ts.handleTurn1(ctx, validated)
}

func (ts *localExecToolset) handleTurn1(ctx adkagent.Context, validated *validatedLocalCmd) (map[string]any, error) {
	d := ts.deps
	if d.gate == nil {
		return nil, errors.New("policy gate not configured")
	}
	if d.hitl == nil {
		return nil, errors.New("HITL confirmation bridge not configured")
	}
	if d.hitl.hasPending() {
		return nil, errors.New("another confirmation is already pending in this turn; complete or cancel it first")
	}

	liveCtx := d.sc.ClusterContext()
	if err := d.gate.CheckMutation(liveCtx, localExecToolName+":"+validated.binary); err != nil {
		return nil, err
	}

	// Verify binary exists before staging confirmation so operators never approve a missing CLI.
	if _, err := ts.lookPathFn(validated.binary); err != nil {
		return localExecOutputToMap(&localExecOutput{
			Available: false,
			Binary:    validated.binary,
			ExitCode:  -1,
			ReadOnly:  false,
			Hint:      fmt.Sprintf("%q is not installed on PATH; use built-in kais tools or enabled MCP connectors instead", validated.binary),
		}), nil
	}

	cleanPreview := redact.StripANSI(scrubTextFull(validated.commandPreview, d.scrubber))
	target := engine.ResourceRef{
		Resource:  "local-command",
		Namespace: validated.explicitNamespace,
		Name:      validated.binary,
	}
	proposedRec, recErr := d.gate.RecordActionDecision(
		liveCtx,
		"local-exec:"+validated.binary,
		target,
		cleanPreview,
		d.hitl.modelName,
		"proposed",
		"",
	)
	auditPreviewID := ""
	if recErr == nil && proposedRec != nil {
		auditPreviewID = proposedRec.ID
	}

	hint := scrubTextFull(fmt.Sprintf("Run local command `%s` in context %s (timeout %ds)", cleanPreview, liveCtx, validated.timeoutSeconds), d.scrubber)
	payload := map[string]any{
		"kind":           string(engine.ConfirmKindLocalCommand),
		"binary":         validated.binary,
		"commandPreview": cleanPreview,
		"context":        liveCtx,
		"timeoutSeconds": validated.timeoutSeconds,
	}
	if err := ctx.RequestConfirmation(hint, payload); err != nil {
		return nil, fmt.Errorf("request tool confirmation: %w", err)
	}

	staged := &pendingPatchState{
		id:                newConfirmationID(),
		kind:              engine.ConfirmKindLocalCommand,
		functionCallID:    ctx.FunctionCallID(),
		sessionID:         ctx.SessionID(),
		contextName:       liveCtx,
		contextEpoch:      d.sc.ContextEpoch(),
		target:            target,
		hasPDBBlocker:     false,
		hint:              hint,
		auditPreviewID:    auditPreviewID,
		createdAt:         time.Now().UTC(),
		commandPreview:    cleanPreview,
		timeoutSeconds:    validated.timeoutSeconds,
		explicitNamespace: validated.explicitNamespace,
		pinnedLocalCmd:    validated,
	}
	if !d.hitl.stage(staged) {
		return nil, errors.New("another confirmation is already pending")
	}

	d.sc.capture(buildPendingView(staged, d.scrubber), true, nil)

	return map[string]any{
		"status":         "awaiting_confirmation",
		"kind":           string(engine.ConfirmKindLocalCommand),
		"confirmationId": staged.id,
		"binary":         validated.binary,
		"commandPreview": cleanPreview,
		"timeoutSeconds": validated.timeoutSeconds,
		"auditPreviewId": auditPreviewID,
	}, nil
}

func (ts *localExecToolset) handleTurn2(ctx adkagent.Context) map[string]any {
	if actions := ctx.Actions(); actions != nil {
		actions.SkipSummarization = true
	}
	tc := ctx.ToolConfirmation()
	if tc == nil || !tc.Confirmed {
		return map[string]any{"status": "rejected", "message": "operator rejected local command execution"}
	}
	d := ts.deps
	execState := d.hitl.currentTurn2()
	if execState == nil || execState.pending == nil || execState.pending.kind != engine.ConfirmKindLocalCommand {
		return map[string]any{"status": "invalidated", "message": "no active local-command confirmation execution context"}
	}
	p := execState.pending
	if p.functionCallID != "" && ctx.FunctionCallID() != "" && p.functionCallID != ctx.FunctionCallID() {
		return map[string]any{"status": "invalidated", "message": "confirmation function call ID mismatch"}
	}
	if p.pinnedLocalCmd == nil {
		return map[string]any{"status": "invalidated", "message": "missing Turn-1-pinned local command payload"}
	}
	execState.handlerRan = true
	callerCtx := execState.callerCtx

	if callerCtx.Err() != nil {
		auditID := d.hitl.recordInvalidated(p, "cancelled before local command execution")
		execState.canceledBeforeApply = true
		execState.outcome = "invalidated"
		execState.auditID = auditID
		execState.narrative = "Local command confirmation cancelled before execution; zero subprocesses spawned."
		return map[string]any{"status": "cancelled_before_apply", "auditId": auditID}
	}

	liveCtx := d.sc.ClusterContext()
	if liveCtx != p.contextName || d.sc.ContextEpoch() != p.contextEpoch {
		auditID := d.hitl.recordInvalidated(p, "active kube context changed before execution")
		execState.outcome = "invalidated"
		execState.auditID = auditID
		execState.narrative = "Pending local command invalidated because active kube context changed before execution."
		execState.capturedView = buildConfirmOutcomeView(p, "invalidated", auditID, nil, execState.narrative, nil, d.scrubber)
		return map[string]any{"status": "invalidated", "auditId": auditID}
	}

	if d.gate == nil || d.gate.ReadOnly() || d.gate.EffectiveMode(liveCtx) == engine.PolicyObserve {
		reason := "policy is observe or --readonly; mutating local command blocked"
		auditID := recordDecisionID(d.gate, p, d.hitl.modelName, "denied", reason)
		execState.outcome = "denied"
		execState.auditID = auditID
		execState.narrative = scrubTextFull("Local command denied: "+reason, d.scrubber)
		execState.capturedView = buildConfirmOutcomeView(p, "denied", auditID, nil, execState.narrative, nil, d.scrubber)
		return map[string]any{"status": "denied", "auditId": auditID}
	}

	out, execErr := ts.executeValidated(callerCtx, p.pinnedLocalCmd)
	if execErr != nil {
		cleanErr := redact.StripANSI(scrubTextFull(execErr.Error(), d.scrubber))
		auditID := recordDecisionID(d.gate, p, d.hitl.modelName, "error", cleanErr)
		execState.outcome = "error"
		execState.auditID = auditID
		execState.narrative = scrubTextFull(fmt.Sprintf("Local command failed (audit=%s): %s", auditID, cleanErr), d.scrubber)
		execState.capturedView = buildConfirmOutcomeView(p, "error", auditID, nil, execState.narrative, nil, d.scrubber)
		return map[string]any{"status": "error", "auditId": auditID, "error": cleanErr}
	}

	outcome := "applied"
	errReason := ""
	if !out.Available || out.ExitCode != 0 {
		outcome = "error"
		errReason = fmt.Sprintf("exit code %d", out.ExitCode)
		if !out.Available {
			errReason = out.Hint
		} else if strings.TrimSpace(out.Stderr) != "" {
			errReason = out.Stderr
		}
	}
	auditID := recordDecisionID(d.gate, p, d.hitl.modelName, outcome, errReason)
	narrative := formatLocalExecOutcomeNarrative(p.commandPreview, out, auditID, d.scrubber)

	execState.outcome = outcome
	execState.auditID = auditID
	execState.narrative = narrative
	execState.capturedView = buildConfirmOutcomeView(p, outcome, auditID, nil, narrative, nil, d.scrubber)
	return map[string]any{
		"status":     outcome,
		"auditId":    auditID,
		"exitCode":   out.ExitCode,
		"stdout":     out.Stdout,
		"stderr":     out.Stderr,
		"truncated":  out.Truncated,
		"durationMs": out.DurationMs,
	}
}

func (ts *localExecToolset) executeValidated(ctx context.Context, v *validatedLocalCmd) (*localExecOutput, error) {
	binPath, err := ts.lookPathFn(v.binary)
	if err != nil {
		return &localExecOutput{
			Available: false,
			Binary:    v.binary,
			ExitCode:  -1,
			ReadOnly:  v.readOnly,
			Hint:      fmt.Sprintf("%q is not installed on PATH; use built-in kais tools or enabled MCP connectors instead", v.binary),
		}, nil
	}

	runCtx, cancel := context.WithTimeout(ctx, time.Duration(v.timeoutSeconds)*time.Second)
	defer cancel()

	cmd := exec.CommandContext(runCtx, binPath, v.pinnedArgs...) //nolint:gosec // binary allowlisted + LookPath-resolved; args validated and pinned (direct argv, no shell)
	cmd.Stdin = nil
	cmd.Dir = os.TempDir()
	cmd.Env = buildMinimalLocalExecEnv(v.binary, ts.kubeconfigPath)
	configureStdioProcAttr(cmd)
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			_ = signalStdioProcessGroup(cmd.Process.Pid, true)
		}
		return nil
	}
	cmd.WaitDelay = defaultLocalExecWaitKill

	var rawOut, rawErr bytes.Buffer
	outCap := &cappedBuffer{buf: &rawOut, limit: maxLocalExecStreamBytes}
	errCap := &cappedBuffer{buf: &rawErr, limit: maxLocalExecStreamBytes}
	cmd.Stdout = outCap
	cmd.Stderr = errCap

	start := time.Now()
	runErr := cmd.Run()
	durMs := time.Since(start).Milliseconds()

	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("local command %q timed out after %ds (process group terminated)", v.binary, v.timeoutSeconds)
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return nil, context.Canceled
	}

	exitCode := 0
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			exitCode = ee.ExitCode()
		} else {
			return nil, fmt.Errorf("execute %q: %s", v.binary, scrubTextFull(runErr.Error(), ts.deps.scrubber))
		}
	}

	scrubber := ts.deps.scrubber
	cleanOut := redact.StripANSI(scrubTextFull(rawOut.String(), scrubber))
	cleanErr := redact.StripANSI(scrubTextFull(rawErr.String(), scrubber))
	return &localExecOutput{
		Available:  true,
		Binary:     v.binary,
		ExitCode:   exitCode,
		ReadOnly:   v.readOnly,
		Stdout:     cleanOut,
		Stderr:     cleanErr,
		Truncated:  outCap.truncated || errCap.truncated,
		DurationMs: durMs,
	}, nil
}

func localExecOutputToMap(out *localExecOutput) map[string]any {
	m := map[string]any{
		"available":  out.Available,
		"binary":     out.Binary,
		"exitCode":   out.ExitCode,
		"readOnly":   out.ReadOnly,
		"stdout":     out.Stdout,
		"stderr":     out.Stderr,
		"truncated":  out.Truncated,
		"durationMs": out.DurationMs,
	}
	if out.Hint != "" {
		m["hint"] = out.Hint
	}
	return m
}

func formatLocalExecOutcomeNarrative(cmdPreview string, out *localExecOutput, auditID string, scrubber *redact.Scrubber) string {
	var b strings.Builder
	if out.ExitCode == 0 && out.Available {
		fmt.Fprintf(&b, "Executed `%s` (exit=0, %dms, audit=%s).", cmdPreview, out.DurationMs, auditID)
	} else if !out.Available {
		fmt.Fprintf(&b, "Command `%s` unavailable (audit=%s): %s", cmdPreview, auditID, out.Hint)
	} else {
		fmt.Fprintf(&b, "Command `%s` exited with code %d (%dms, audit=%s).", cmdPreview, out.ExitCode, out.DurationMs, auditID)
	}
	if strings.TrimSpace(out.Stdout) != "" {
		b.WriteString("\n\nstdout:\n")
		b.WriteString(strings.TrimSpace(out.Stdout))
	}
	if strings.TrimSpace(out.Stderr) != "" {
		b.WriteString("\n\nstderr:\n")
		b.WriteString(strings.TrimSpace(out.Stderr))
	}
	if out.Truncated {
		b.WriteString("\n...[output truncated at 32 KiB]...")
	}
	return redact.StripANSI(scrubTextFull(b.String(), scrubber))
}
