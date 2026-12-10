// Package weftsdlc provides the embedded asset bundle for the
// weft-sdlc plugin: SDLC-methodology skills (TDD, walking skeleton,
// plan structure, brainstorming, objective verification, anti-patterns,
// systematic debugging) and three Claude-Code-flavored slash commands
// (/plan, /spike, /skeleton) shipped alongside the weft binary.
//
// weft-sdlc is intentionally an asset-only plugin. It declares no MCP
// tools and no runtime components — its sole contribution is a bundle
// of skill markdown and slash-command markdown that Phase 4 (asset
// aggregation) and Phase 5 (`weft install`) sync into AI-client skill /
// command directories. Cursor and Codex skip slash commands per the
// Phase 5 design (no native command surface); skills install on every
// supported client.
//
// The embedded byte slices below are exposed so the binary can ship
// the plugin without depending on a working repository checkout. The
// disk-backed discovery path in internal/plugin/embedded_builtin.go
// continues to work for development from a checkout.
package weftsdlc

import "embed"

// ManifestYAML holds the raw bytes of the weft-sdlc plugin manifest.
// Exported so the binary can self-install or surface the manifest
// through tooling without reading from disk.
//
//go:embed plugin.yaml
var ManifestYAML []byte

// PluginFS exposes the embedded weft-sdlc manifest, skill bodies, and
// slash-command bodies through a single filesystem so generic plugin
// discovery can load them uniformly. Mirrors plugins/weft-platform/
// embed.go.PluginFS.
//
//go:embed plugin.yaml skills/*.md commands/*.md
var PluginFS embed.FS

// SkillsFS contains Markdown skill definitions bundled with weft-sdlc.
// Exposed separately so consumers that only care about skills (e.g., a
// future `weft skills list`) can avoid pulling the full plugin
// filesystem.
//
//go:embed skills/*.md
var SkillsFS embed.FS

// CommandsFS contains Markdown slash-command definitions bundled with
// weft-sdlc. Exposed separately for symmetry with SkillsFS so consumers
// that only care about commands can iterate over them directly.
//
//go:embed commands/*.md
var CommandsFS embed.FS
