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
