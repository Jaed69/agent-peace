// Package skills holds the guide for agents that `install` writes.
package skills

import _ "embed"

//go:embed agent-peace/SKILL.md
var AgentPeace []byte
