// Package lpscli embeds files from the repository root that the binary prints.
package lpscli

import _ "embed"

// Skill is the agent guide, printed by lps help agents and installed as a Claude Code skill.
//
//go:embed skills/lps/SKILL.md
var Skill string

// Troubleshooting is the guide for people, printed by lps help troubleshooting.
//
//go:embed TROUBLESHOOTING.md
var Troubleshooting string
