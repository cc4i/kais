package orchestrator

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/health"
)

const (
	minLogSinceDuration = time.Second
	maxLogSinceDuration = 7 * 24 * time.Hour // 168h
	minLogTailLines     = 1
	maxLogTailLinesCap  = 2000
)

func normalizeNamespace(ns string) string {
	trimmed := strings.TrimSpace(ns)
	if trimmed == "" || strings.EqualFold(trimmed, "all") || trimmed == "-" {
		return ""
	}
	return trimmed
}

// parsedCommand is a k9s-compatible Tier-0 command (":po -n prod", "health", "perf checkout-api", "ctx prod-gke").
type parsedCommand struct {
	verb             string
	target           string
	extraTargets     []string
	namespace        string
	hasNamespace     bool
	allNamespaces    bool
	container        string
	bottomUp         bool
	wide             bool
	hasSort          bool
	sortSpec         string
	hasCols          bool
	colsSpec         string
	verdict          string
	limit            int
	previous         bool
	sinceSeconds     int64
	tailLines        int64
	targetVersion    string
	includeAll       bool
	follow           bool
	timestamps       bool
	allContainers    bool
	gracePeriod      *int64
	propagation      string
	ignoreDaemonSets bool
	deleteEmptyDir   bool
	force            bool
	drainTimeout     time.Duration
	debugImage       string
	debugTarget      string
	debugProfile     string
	execArgs         []string
	parseErr         error
}

func parseCommand(input, defaultNS string) parsedCommand {
	fields := strings.Fields(strings.TrimSpace(input))
	cmd := parsedCommand{namespace: normalizeNamespace(defaultNS)}
	if len(fields) == 0 {
		return cmd
	}
	cmd.verb = strings.ToLower(strings.TrimPrefix(fields[0], ":"))
	for i := 1; i < len(fields); i++ {
		f := fields[i]
		if f == "--" && (cmd.verb == "exec" || cmd.verb == "attach" || cmd.verb == "debug") {
			cmd.execArgs = append([]string(nil), fields[i+1:]...)
			break
		}
		switch {
		case f == "-A" || f == "--all-namespaces":
			cmd.allNamespaces = true
			cmd.hasNamespace = true
			cmd.namespace = ""
		case f == "-n" || f == "--namespace":
			if i+1 >= len(fields) {
				cmd.parseErr = fmt.Errorf("flag %s requires a namespace value", f)
				return cmd
			}
			cmd.hasNamespace = true
			cmd.namespace = normalizeNamespace(fields[i+1])
			cmd.allNamespaces = cmd.namespace == ""
			i++
		case strings.HasPrefix(f, "--namespace="):
			val := strings.TrimPrefix(f, "--namespace=")
			if strings.TrimSpace(val) == "" {
				cmd.parseErr = fmt.Errorf("flag --namespace requires a value")
				return cmd
			}
			cmd.hasNamespace = true
			cmd.namespace = normalizeNamespace(val)
			cmd.allNamespaces = cmd.namespace == ""
		case f == "-c" || f == "--container":
			if i+1 >= len(fields) {
				cmd.parseErr = fmt.Errorf("flag %s requires a container name", f)
				return cmd
			}
			cmd.container = fields[i+1]
			i++
		case strings.HasPrefix(f, "--container="):
			val := strings.TrimPrefix(f, "--container=")
			if strings.TrimSpace(val) == "" {
				cmd.parseErr = fmt.Errorf("flag --container requires a container name")
				return cmd
			}
			cmd.container = val
		case f == "--bottom-up":
			cmd.bottomUp = true
		case f == "--wide":
			cmd.wide = true
		case f == "--sort":
			if i+1 >= len(fields) {
				cmd.parseErr = fmt.Errorf("flag --sort requires a column specification")
				return cmd
			}
			cmd.hasSort = true
			cmd.sortSpec = fields[i+1]
			i++
		case strings.HasPrefix(f, "--sort="):
			val := strings.TrimPrefix(f, "--sort=")
			if strings.TrimSpace(val) == "" {
				cmd.parseErr = fmt.Errorf("flag --sort requires a column specification")
				return cmd
			}
			cmd.hasSort = true
			cmd.sortSpec = val
		case f == "--cols":
			if i+1 >= len(fields) {
				cmd.parseErr = fmt.Errorf("flag --cols requires a comma-separated column list")
				return cmd
			}
			cmd.hasCols = true
			cmd.colsSpec = fields[i+1]
			i++
		case strings.HasPrefix(f, "--cols="):
			val := strings.TrimPrefix(f, "--cols=")
			if strings.TrimSpace(val) == "" {
				cmd.parseErr = fmt.Errorf("flag --cols requires a comma-separated column list")
				return cmd
			}
			cmd.hasCols = true
			cmd.colsSpec = val
		case f == "--verdict":
			if i+1 >= len(fields) {
				cmd.parseErr = fmt.Errorf("flag --verdict requires a value (DROPPED, FORWARDED, ERROR, AUDIT)")
				return cmd
			}
			v, err := validateVerdictFlag(fields[i+1])
			if err != nil {
				cmd.parseErr = err
				return cmd
			}
			cmd.verdict = v
			i++
		case strings.HasPrefix(f, "--verdict="):
			val := strings.TrimPrefix(f, "--verdict=")
			v, err := validateVerdictFlag(val)
			if err != nil {
				cmd.parseErr = err
				return cmd
			}
			cmd.verdict = v
		case f == "--limit":
			if i+1 >= len(fields) {
				cmd.parseErr = fmt.Errorf("flag --limit requires a positive integer value")
				return cmd
			}
			lim, err := validateLimitFlag(fields[i+1])
			if err != nil {
				cmd.parseErr = err
				return cmd
			}
			cmd.limit = lim
			i++
		case strings.HasPrefix(f, "--limit="):
			val := strings.TrimPrefix(f, "--limit=")
			lim, err := validateLimitFlag(val)
			if err != nil {
				cmd.parseErr = err
				return cmd
			}
			cmd.limit = lim
		case f == "-p" || f == "--previous":
			cmd.previous = true
		case f == "--since":
			if i+1 >= len(fields) {
				cmd.parseErr = fmt.Errorf("flag --since requires a duration value (1s..168h)")
				return cmd
			}
			secs, err := validateSinceFlag(fields[i+1])
			if err != nil {
				cmd.parseErr = err
				return cmd
			}
			cmd.sinceSeconds = secs
			i++
		case strings.HasPrefix(f, "--since="):
			val := strings.TrimPrefix(f, "--since=")
			secs, err := validateSinceFlag(val)
			if err != nil {
				cmd.parseErr = err
				return cmd
			}
			cmd.sinceSeconds = secs
		case f == "--tail":
			if i+1 >= len(fields) {
				cmd.parseErr = fmt.Errorf("flag --tail requires an integer value (1..2000)")
				return cmd
			}
			tail, err := validateTailFlag(fields[i+1])
			if err != nil {
				cmd.parseErr = err
				return cmd
			}
			cmd.tailLines = tail
			i++
		case strings.HasPrefix(f, "--tail="):
			val := strings.TrimPrefix(f, "--tail=")
			tail, err := validateTailFlag(val)
			if err != nil {
				cmd.parseErr = err
				return cmd
			}
			cmd.tailLines = tail
		case f == "--target-version":
			if i+1 >= len(fields) {
				cmd.parseErr = fmt.Errorf("flag --target-version requires a Kubernetes minor version (expected \"1.XX\" or \"v1.XX\")")
				return cmd
			}
			_, _, norm, err := health.ParseTargetK8sVersion(fields[i+1])
			if err != nil {
				cmd.parseErr = err
				return cmd
			}
			cmd.targetVersion = norm
			i++
		case strings.HasPrefix(f, "--target-version="):
			val := strings.TrimPrefix(f, "--target-version=")
			_, _, norm, err := health.ParseTargetK8sVersion(val)
			if err != nil {
				cmd.parseErr = err
				return cmd
			}
			cmd.targetVersion = norm
		case f == "--all":
			cmd.includeAll = true
		case f == "-f" || f == "--follow":
			cmd.follow = true
		case f == "--timestamps":
			cmd.timestamps = true
		case f == "--all-containers":
			cmd.allContainers = true
		case f == "--ignore-daemonsets":
			cmd.ignoreDaemonSets = true
		case f == "--delete-emptydir-data":
			cmd.deleteEmptyDir = true
		case f == "--force":
			cmd.force = true
		case f == "--grace-period":
			if i+1 >= len(fields) {
				cmd.parseErr = fmt.Errorf("flag --grace-period requires an integer value (0..3600)")
				return cmd
			}
			gp, err := validateGracePeriodFlag(fields[i+1])
			if err != nil {
				cmd.parseErr = err
				return cmd
			}
			cmd.gracePeriod = &gp
			i++
		case strings.HasPrefix(f, "--grace-period="):
			gp, err := validateGracePeriodFlag(strings.TrimPrefix(f, "--grace-period="))
			if err != nil {
				cmd.parseErr = err
				return cmd
			}
			cmd.gracePeriod = &gp
		case f == "--propagation":
			if i+1 >= len(fields) {
				cmd.parseErr = fmt.Errorf("flag --propagation requires Background, Foreground, or Orphan")
				return cmd
			}
			prop, err := validatePropagationFlag(fields[i+1])
			if err != nil {
				cmd.parseErr = err
				return cmd
			}
			cmd.propagation = prop
			i++
		case strings.HasPrefix(f, "--propagation="):
			prop, err := validatePropagationFlag(strings.TrimPrefix(f, "--propagation="))
			if err != nil {
				cmd.parseErr = err
				return cmd
			}
			cmd.propagation = prop
		case f == "--timeout":
			if i+1 >= len(fields) {
				cmd.parseErr = fmt.Errorf("flag --timeout requires a duration value (10ms..30m)")
				return cmd
			}
			dur, err := validateDrainTimeoutFlag(fields[i+1])
			if err != nil {
				cmd.parseErr = err
				return cmd
			}
			cmd.drainTimeout = dur
			i++
		case strings.HasPrefix(f, "--timeout="):
			dur, err := validateDrainTimeoutFlag(strings.TrimPrefix(f, "--timeout="))
			if err != nil {
				cmd.parseErr = err
				return cmd
			}
			cmd.drainTimeout = dur
		case f == "--image":
			if i+1 >= len(fields) {
				cmd.parseErr = fmt.Errorf("flag --image requires a container image reference")
				return cmd
			}
			cmd.debugImage = fields[i+1]
			i++
		case strings.HasPrefix(f, "--image="):
			cmd.debugImage = strings.TrimPrefix(f, "--image=")
		case f == "--target":
			if i+1 >= len(fields) {
				cmd.parseErr = fmt.Errorf("flag --target requires a container name")
				return cmd
			}
			cmd.debugTarget = fields[i+1]
			i++
		case strings.HasPrefix(f, "--target="):
			cmd.debugTarget = strings.TrimPrefix(f, "--target=")
		case f == "--profile":
			if i+1 >= len(fields) {
				cmd.parseErr = fmt.Errorf("flag --profile requires restricted, general, or netadmin")
				return cmd
			}
			cmd.debugProfile = fields[i+1]
			i++
		case strings.HasPrefix(f, "--profile="):
			cmd.debugProfile = strings.TrimPrefix(f, "--profile=")
		case f == "-" || !strings.HasPrefix(f, "-") || (cmd.verb == "scale" && isSignedIntegerToken(f)):
			if cmd.target == "" {
				cmd.target = f
			} else {
				cmd.extraTargets = append(cmd.extraTargets, f)
			}
		default:
			cmd.parseErr = fmt.Errorf("unknown flag %q", f)
			return cmd
		}
	}
	if cmd.includeAll {
		sub := strings.ToLower(strings.TrimSpace(cmd.target))
		if (cmd.verb != "dash" && cmd.verb != "dashboard") || (sub != "" && sub != "sre") || len(cmd.extraTargets) > 0 {
			cmd.parseErr = fmt.Errorf("flag --all is only supported on ':dash sre'")
			return cmd
		}
	}
	if cmd.targetVersion != "" && cmd.verb != "upgrade-check" {
		cmd.parseErr = fmt.Errorf("flag --target-version is only supported on 'upgrade-check'")
		return cmd
	}
	if (cmd.previous || cmd.sinceSeconds > 0 || cmd.tailLines > 0 || cmd.follow || cmd.timestamps || cmd.allContainers) && cmd.verb != "logs" {
		cmd.parseErr = fmt.Errorf("log flags (-p/--previous, -f/--follow, --timestamps, --all-containers, --since, --tail) are only supported on ':logs'")
		return cmd
	}
	if cmd.gracePeriod != nil && cmd.verb != "delete" && cmd.verb != "drain" {
		cmd.parseErr = fmt.Errorf("flag --grace-period is only supported on ':delete' and ':drain'")
		return cmd
	}
	if cmd.propagation != "" && cmd.verb != "delete" {
		cmd.parseErr = fmt.Errorf("flag --propagation is only supported on ':delete'")
		return cmd
	}
	if (cmd.ignoreDaemonSets || cmd.deleteEmptyDir || cmd.force || cmd.drainTimeout > 0) && cmd.verb != "drain" {
		cmd.parseErr = fmt.Errorf("drain flags (--ignore-daemonsets, --delete-emptydir-data, --force, --timeout) are only supported on ':drain'")
		return cmd
	}
	if (cmd.debugImage != "" || cmd.debugTarget != "" || cmd.debugProfile != "") && cmd.verb != "debug" {
		cmd.parseErr = fmt.Errorf("debug flags (--image, --target, --profile) are only supported on ':debug'")
		return cmd
	}
	return cmd
}

func isSignedIntegerToken(tok string) bool {
	if len(tok) < 2 || tok[0] != '-' {
		return false
	}
	_, err := strconv.Atoi(tok)
	return err == nil
}

func validateGracePeriodFlag(raw string) (int64, error) {
	trimmed := strings.TrimSpace(raw)
	n, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || n < 0 || n > 3600 {
		return 0, fmt.Errorf("invalid --grace-period %q (must be an integer between 0 and 3600)", raw)
	}
	return n, nil
}

func validatePropagationFlag(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "background":
		return "Background", nil
	case "foreground":
		return "Foreground", nil
	case "orphan":
		return "Orphan", nil
	default:
		return "", fmt.Errorf("invalid --propagation %q (expected Background, Foreground, or Orphan)", raw)
	}
}

func validateDrainTimeoutFlag(raw string) (time.Duration, error) {
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || d < 10*time.Millisecond || d > 30*time.Minute {
		return 0, fmt.Errorf("invalid --timeout %q (must be between 10ms and 30m)", raw)
	}
	return d, nil
}

func validateSinceFlag(raw string) (int64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, fmt.Errorf("flag --since requires a duration value (1s..168h)")
	}
	d, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, fmt.Errorf("invalid --since duration %q: %w", raw, err)
	}
	if d < minLogSinceDuration || d > maxLogSinceDuration {
		return 0, fmt.Errorf("invalid --since duration %q (must be between 1s and 168h)", raw)
	}
	return int64(d / time.Second), nil
}

func validateTailFlag(raw string) (int64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, fmt.Errorf("flag --tail requires an integer value (1..2000)")
	}
	n, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || n < minLogTailLines || n > maxLogTailLinesCap {
		return 0, fmt.Errorf("invalid --tail %q (must be an integer between 1 and 2000)", raw)
	}
	return n, nil
}

func validateVerdictFlag(raw string) (string, error) {
	v := strings.ToUpper(strings.TrimSpace(raw))
	switch v {
	case "DROPPED", "FORWARDED", "ERROR", "AUDIT":
		return v, nil
	case "":
		return "", fmt.Errorf("flag --verdict requires a value (DROPPED, FORWARDED, ERROR, AUDIT)")
	default:
		return "", fmt.Errorf("invalid --verdict %q (supported: DROPPED, FORWARDED, ERROR, AUDIT)", raw)
	}
}

func validateLimitFlag(raw string) (int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, fmt.Errorf("flag --limit requires a positive integer value")
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid --limit %q (must be a positive integer <= 200)", raw)
	}
	if n > 200 {
		n = 200
	}
	return n, nil
}

type undoArgs struct {
	list    bool
	dryRun  bool
	yes     bool
	auditID string
	audit   engine.AuditTableOptions
}

func firstNormalizedToken(input string) string {
	fields := strings.Fields(strings.TrimSpace(input))
	if len(fields) == 0 {
		return ""
	}
	return strings.ToLower(strings.TrimPrefix(fields[0], ":"))
}

func parseAuditArgs(input string) (engine.AuditTableOptions, error) {
	fields := strings.Fields(strings.TrimSpace(input))
	var out engine.AuditTableOptions
	for i := 1; i < len(fields); i++ {
		tok := fields[i]
		switch {
		case tok == "--wide":
			out.Wide = true
		case tok == "--sort":
			if i+1 >= len(fields) {
				return out, fmt.Errorf("flag --sort requires a column specification")
			}
			sp := engine.ParseSortSpec(fields[i+1])
			out.Sort = &sp
			i++
		case strings.HasPrefix(tok, "--sort="):
			val := strings.TrimPrefix(tok, "--sort=")
			if strings.TrimSpace(val) == "" {
				return out, fmt.Errorf("flag --sort requires a column specification")
			}
			sp := engine.ParseSortSpec(val)
			out.Sort = &sp
		case tok == "--cols":
			if i+1 >= len(fields) {
				return out, fmt.Errorf("flag --cols requires a column list")
			}
			out.Columns = splitColumnsCSV(fields[i+1])
			i++
		case strings.HasPrefix(tok, "--cols="):
			val := strings.TrimPrefix(tok, "--cols=")
			if strings.TrimSpace(val) == "" {
				return out, fmt.Errorf("flag --cols requires a column list")
			}
			out.Columns = splitColumnsCSV(val)
		default:
			return out, fmt.Errorf("unknown audit flag or argument %q", tok)
		}
	}
	return out, nil
}

func parseUndoArgs(input string, defaultDryRun bool) (undoArgs, error) {
	fields := strings.Fields(strings.TrimSpace(input))
	var out undoArgs
	var usedTableFlag bool
	idx := 0
	if len(fields) > 0 && strings.ToLower(strings.TrimPrefix(fields[0], ":")) == "undo" {
		idx = 1
	}
	for ; idx < len(fields); idx++ {
		tok := fields[idx]
		switch {
		case tok == "--list":
			out.list = true
		case tok == "--dry-run":
			out.dryRun = true
		case tok == "--yes":
			out.yes = true
		case tok == "--wide":
			out.audit.Wide = true
			usedTableFlag = true
		case tok == "--sort":
			if idx+1 >= len(fields) {
				return out, fmt.Errorf("flag --sort requires a column specification")
			}
			sp := engine.ParseSortSpec(fields[idx+1])
			out.audit.Sort = &sp
			usedTableFlag = true
			idx++
		case strings.HasPrefix(tok, "--sort="):
			val := strings.TrimPrefix(tok, "--sort=")
			if strings.TrimSpace(val) == "" {
				return out, fmt.Errorf("flag --sort requires a column specification")
			}
			sp := engine.ParseSortSpec(val)
			out.audit.Sort = &sp
			usedTableFlag = true
		case tok == "--cols":
			if idx+1 >= len(fields) {
				return out, fmt.Errorf("flag --cols requires a column list")
			}
			out.audit.Columns = splitColumnsCSV(fields[idx+1])
			usedTableFlag = true
			idx++
		case strings.HasPrefix(tok, "--cols="):
			val := strings.TrimPrefix(tok, "--cols=")
			if strings.TrimSpace(val) == "" {
				return out, fmt.Errorf("flag --cols requires a column list")
			}
			out.audit.Columns = splitColumnsCSV(val)
			usedTableFlag = true
		default:
			if strings.HasPrefix(tok, "-") {
				return out, fmt.Errorf("unknown undo flag %q", tok)
			}
			if out.auditID != "" {
				return out, fmt.Errorf("undo accepts at most one audit ID (unexpected %q)", tok)
			}
			out.auditID = tok
		}
	}
	if out.list && (out.auditID != "" || out.dryRun || out.yes) {
		return out, fmt.Errorf("--list cannot be combined with an audit ID, --dry-run, or --yes")
	}
	if usedTableFlag && (out.auditID != "" || out.dryRun || out.yes) {
		return out, fmt.Errorf("--wide/--sort/--cols are only supported with --list")
	}
	if usedTableFlag {
		out.list = true
	}
	if out.dryRun && out.yes {
		return out, fmt.Errorf("--dry-run and --yes are mutually exclusive")
	}
	if !out.list && out.auditID == "" {
		if defaultDryRun {
			out.list = true
		} else {
			return out, fmt.Errorf("undo requires an audit ID or --list")
		}
	}
	if !out.list && !out.dryRun && !out.yes && defaultDryRun {
		out.dryRun = true
	}
	return out, nil
}

func splitColumnsCSV(csv string) []string {
	parts := strings.Split(csv, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// aiCRDVerbCandidates returns preferred multi-version GVRs for the 11 prebaked AI ecosystem
// CRD verbs when ResolveGVR does not recognize a short alias directly.
func aiCRDVerbCandidates(verb string) ([]engine.GVR, bool) {
	switch strings.ToLower(strings.TrimSpace(strings.TrimPrefix(verb, ":"))) {
	case "rclaim", "rclaims", "resourceclaim", "resourceclaims":
		return []engine.GVR{engine.GVRResourceClaims, engine.GVRResourceClaimsV1Beta2, engine.GVRResourceClaimsV1Beta1}, true
	case "rslice", "rslices", "resourceslice", "resourceslices":
		return []engine.GVR{engine.GVRResourceSlices, engine.GVRResourceSlicesV1Beta2, engine.GVRResourceSlicesV1Beta1}, true
	case "dclass", "dclasses", "deviceclass", "deviceclasses":
		return []engine.GVR{engine.GVRDeviceClasses, engine.GVRDeviceClassesV1Beta2, engine.GVRDeviceClassesV1Beta1}, true
	case "cq", "cqs", "clusterqueue", "clusterqueues":
		return []engine.GVR{engine.GVRClusterQueuesV1Beta2, engine.GVRClusterQueues}, true
	case "lq", "lqs", "localqueue", "localqueues":
		return []engine.GVR{engine.GVRLocalQueuesV1Beta2, engine.GVRLocalQueues}, true
	case "wl", "wls", "kueueworkload", "kueueworkloads", "workload", "workloads":
		return []engine.GVR{engine.GVRKueueWorkloadsV1Beta2, engine.GVRKueueWorkloads}, true
	case "provreq", "provreqs", "provisioningrequest", "provisioningrequests":
		return []engine.GVR{engine.GVRProvisioningRequestsV1, engine.GVRProvisioningRequests, engine.GVRProvisioningRequestsV1Alpha1}, true
	case "jobset", "jobsets":
		return []engine.GVR{engine.GVRJobSets}, true
	case "lws", "leaderworkerset", "leaderworkersets":
		return []engine.GVR{engine.GVRLeaderWorkerSets, engine.GVRLeaderWorkerSetsV1Alpha1}, true
	case "infpool", "infpools", "inferencepool", "inferencepools":
		return []engine.GVR{engine.GVRInferencePools, engine.GVRInferencePoolsV1Alpha2}, true
	case "infmodel", "infmodels", "inferencemodel", "inferencemodels":
		return []engine.GVR{engine.GVRInferenceModelsV1Alpha2}, true
	default:
		return nil, false
	}
}
