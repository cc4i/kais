package orchestrator

import "strings"

// parsedCommand is a k9s-compatible Tier-0 command (":po -n prod", "health", "perf checkout-api", "ctx prod-gke").
type parsedCommand struct {
	verb      string
	target    string
	namespace string
}

func parseCommand(input, defaultNS string) parsedCommand {
	fields := strings.Fields(strings.TrimSpace(input))
	cmd := parsedCommand{namespace: defaultNS}
	if len(fields) == 0 {
		return cmd
	}
	cmd.verb = strings.ToLower(strings.TrimPrefix(fields[0], ":"))
	for i := 1; i < len(fields); i++ {
		f := fields[i]
		if (f == "-n" || f == "--namespace") && i+1 < len(fields) {
			cmd.namespace = fields[i+1]
			i++
			continue
		}
		if strings.HasPrefix(f, "--namespace=") {
			cmd.namespace = strings.TrimPrefix(f, "--namespace=")
			continue
		}
		if cmd.target == "" && !strings.HasPrefix(f, "-") {
			cmd.target = f
		}
	}
	return cmd
}
