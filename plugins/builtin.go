// Package plugins exposes the built-in plugin manifests and bundle assets as
// an embedded filesystem. Core discovery uses this package so release binaries
// do not depend on a source checkout existing next to the executable.
package plugins

import "embed"

// BuiltinFS contains every asset needed by internal/plugin.DiscoverEmbedded.
//
//go:embed weft-local/plugin.yaml weft-local/workflows/*.yaml weft-local/docs/*.md weft-local/skills/*.md weft-local/schemas/*.json
//go:embed weft-platform/plugin.yaml weft-platform/skills/*.md
//go:embed weft-sdlc/plugin.yaml weft-sdlc/skills/*.md weft-sdlc/commands/*.md weft-sdlc/hooks/weft-stop.sh weft-sdlc/hooks/weft-ask.py
var BuiltinFS embed.FS
