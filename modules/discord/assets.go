// Package discord embeds the module's own texts into its programs.
package discord

import "embed"

// Files holds the language packs.
//
//go:embed locales/*.json
var Files embed.FS
