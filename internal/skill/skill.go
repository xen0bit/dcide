// Package skill carries the agent skill for using dcide's MCP server,
// embedded so the skill `dcide skill install` writes always matches the
// tools of this binary.
package skill

import _ "embed"

// Content is SKILL.md.
//
//go:embed SKILL.md
var Content []byte
