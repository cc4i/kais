// Package skills embeds the 5 built-in SRE SKILL.md runbooks loaded by
// kaiscore/pkg/agent via ADK-Go v2 skilltoolset.
package skills

import "embed"

// BuiltinFS contains all embedded SRE SKILL.md bundles.
//
//go:embed */SKILL.md
var BuiltinFS embed.FS
