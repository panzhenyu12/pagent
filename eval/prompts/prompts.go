// Package prompts embeds the frozen mentor instructions in the controller.
package prompts

import _ "embed"

//go:embed SKILL.md
var Skill string

//go:embed PATTERNS.md
var Patterns string
