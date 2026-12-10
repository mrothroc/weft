// Package weftplatform provides the embedded asset bundle for the
// weft-platform plugin: universal, non-SDLC platform-authoring skills
// (workflows, gates) shipped alongside the weft binary.
//
// weft-platform is intentionally an asset-only plugin. It declares no
// MCP tools and no runtime components — its sole contribution is a
// bundle of skill markdown that Phase 4 (asset aggregation) and Phase
// 5 (`weft install`) will sync into AI-client skill directories.
//
// The embedded byte slices below are exposed so the binary can ship
// the plugin without depending on a working repository checkout. The
// disk-backed discovery path in internal/plugin/embedded_builtin.go
// continues to work for development from a checkout.
package weftplatform

import "embed"

// ManifestYAML holds the raw bytes of the weft-platform plugin
// manifest. Exported so the binary can self-install or surface the
// manifest through tooling without reading from disk.
//
//go:embed plugin.yaml
var ManifestYAML []byte

// PluginFS exposes the embedded weft-platform manifest and bundle
// assets through a single filesystem so generic plugin discovery can
// load them uniformly. Mirrors plugins/weft-local/embed.go.PluginFS.
//
//go:embed plugin.yaml skills/*.md
var PluginFS embed.FS

// SkillsFS contains Markdown skill definitions bundled with
// weft-platform. Exposed separately so consumers that only care about
// skills (e.g., a future `weft skills list`) can avoid pulling the
// full plugin filesystem.
//
//go:embed skills/*.md
var SkillsFS embed.FS
