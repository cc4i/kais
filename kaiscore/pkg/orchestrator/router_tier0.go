package orchestrator

import (
	"fmt"
	"strings"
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
	verb          string
	target        string
	extraTargets  []string
	namespace     string
	hasNamespace  bool
	allNamespaces bool
	container     string
	bottomUp      bool
	parseErr      error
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
		case f == "-" || !strings.HasPrefix(f, "-"):
			if cmd.target == "" {
				cmd.target = f
			} else {
				cmd.extraTargets = append(cmd.extraTargets, f)
			}
		}
	}
	return cmd
}

type undoArgs struct {
	list    bool
	dryRun  bool
	yes     bool
	auditID string
}

func firstNormalizedToken(input string) string {
	fields := strings.Fields(strings.TrimSpace(input))
	if len(fields) == 0 {
		return ""
	}
	return strings.ToLower(strings.TrimPrefix(fields[0], ":"))
}

func parseAuditArgs(input string) error {
	fields := strings.Fields(strings.TrimSpace(input))
	if len(fields) > 1 {
		return fmt.Errorf("audit accepts no extra arguments or flags (got %q)", strings.Join(fields[1:], " "))
	}
	return nil
}

func parseUndoArgs(input string, defaultDryRun bool) (undoArgs, error) {
	fields := strings.Fields(strings.TrimSpace(input))
	var out undoArgs
	idx := 0
	if len(fields) > 0 && strings.ToLower(strings.TrimPrefix(fields[0], ":")) == "undo" {
		idx = 1
	}
	for ; idx < len(fields); idx++ {
		tok := fields[idx]
		switch tok {
		case "--list":
			out.list = true
		case "--dry-run":
			out.dryRun = true
		case "--yes":
			out.yes = true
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
