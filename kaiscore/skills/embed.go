// Package skills embeds the 8 built-in SRE SKILL.md runbooks loaded by
// kaiscore/pkg/agent via ADK-Go v2 skilltoolset.
package skills

import "embed"

// BuiltinFS contains the 8 core embedded SRE SKILL.md runbooks loaded unconditionally
// by kaiscore/pkg/agent via ADK-Go v2 skilltoolset.
//
//go:embed crashloop-backoff/SKILL.md gke-tpu-slice-triage/SKILL.md gpu-xid-nccl-triage/SKILL.md k8s-upgrade-preflight/SKILL.md llm-inference-latency-triage/SKILL.md network-policy-blackhole/SKILL.md oomkill-triage/SKILL.md pending-pvc-scheduling/SKILL.md
var BuiltinFS embed.FS

// DevKnowledgeFS contains the MCP-only Google Developer Knowledge retrieval skill and its
// reference guides, mounted conditionally only when Developer Knowledge MCP is active.
//
//go:embed retrieving-developer-knowledge/SKILL.md retrieving-developer-knowledge/references/*.md
var DevKnowledgeFS embed.FS
