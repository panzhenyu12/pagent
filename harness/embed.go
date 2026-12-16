package harness

import "embed"

// DefaultFS embeds the canonical harness files shipped with the binary.
// Both system_prompt.md and config.json live here as the single source of truth
// for default values; external directories override individual files but never
// duplicate them.
//
//go:embed system_prompt.md config.json
var DefaultFS embed.FS
