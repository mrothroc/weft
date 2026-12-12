// Package weftsdlc provides the embedded asset bundle for the
// weft-sdlc plugin: SDLC-methodology skills (TDD, walking skeleton,
// plan structure, brainstorming, objective verification, anti-patterns,
// systematic debugging) and three Claude-Code-flavored slash commands
// (/plan, /spike, /skeleton) shipped alongside the weft binary.
//
// weft-sdlc is intentionally an asset-only plugin. It declares no MCP
// tools and no runtime components. Weft installs skills on every supported
// client and slash commands on Claude Code. Claude Code loads the hooks
// when the native plugin directory is enabled.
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

// PluginFS exposes the Weft and Claude Code manifests, skills, slash
// commands and hooks through a single filesystem.
//
//go:embed plugin.yaml skills/*.md commands/*.md .claude-plugin/plugin.json hooks/*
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
