// Package assistant embeds the module's own texts into its programs.
package assistant

import "embed"

// Files holds the language packs.
//
//go:embed locales/*.json
var Files embed.FS
