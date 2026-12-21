package plugin

import (
	"fmt"
	"path"
	"strings"

	builtinplugins "wefthq.dev/weft/plugins"
)

// embeddedPluginDir names a built-in plugin directory under plugins/.
// Each entry is loaded as a SourceEmbedded plugin so it participates
// in the same discovery / disabled-set / activation pipeline as disk
// plugins. Order matters only for stable iteration: weft-local first
// (legacy SDLC tools), then asset-only plugins.
var embeddedPluginDirs = []string{
	"weft-local",
	"weft-platform",
	"weft-sdlc",
}

// DiscoverEmbedded returns embedded plugins exposed through the same
// discovery model as disk-installed plugins. Each plugin in
// embeddedPluginDirs is loaded independently; a parse failure in one
// does not suppress the others: this function returns the partial list and
// the first error encountered. DiscoverAllIncludingDisabled propagates that
// error instead of using the partial list.
func DiscoverEmbedded() ([]DiscoveredPlugin, error) {
	out := make([]DiscoveredPlugin, 0, len(embeddedPluginDirs))
	var firstErr error
	for _, dir := range embeddedPluginDirs {
		dp, err := loadEmbeddedPlugin(dir)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("loading embedded plugin %q: %w", dir, err)
			}
			continue
		}
		out = append(out, dp)
	}
	return out, firstErr
}

// loadEmbeddedPlugin reads a single embedded plugin directory by name
// and returns the DiscoveredPlugin with an embed-backed ReadFile. This
// must not depend on runtime.Caller source paths: release builds use
// -trimpath and may run on machines without a repository checkout.
func loadEmbeddedPlugin(dir string) (DiscoveredPlugin, error) {
	root := path.Clean(dir)
	// ReadBuiltinFile honors the v7 P1a sdlc-contract overlay so canonical
	// SDLC lifecycle YAMLs resolve from sdlc-contract while every other asset
	// (manifest, docs, skills, schemas, simple-pipeline) continues to come
	// from BuiltinFS with original semantics (including the fs.ErrNotExist
	// sentinel for missing paths).
	manifestYAML, err := builtinplugins.ReadBuiltinFile(path.Join(root, "plugin.yaml"))
	if err != nil {
		return DiscoveredPlugin{}, err
	}
	manifest, err := ParseManifest(manifestYAML)
	if err != nil {
		return DiscoveredPlugin{}, err
	}
	return DiscoveredPlugin{
		Manifest: manifest,
		Source:   SourceEmbedded,
		ReadFile: func(rel string) ([]byte, error) {
			clean := path.Clean(rel)
			if clean == "." || path.IsAbs(clean) || strings.HasPrefix(clean, "../") {
				return nil, fmt.Errorf("embedded plugin path %q escapes plugin root", rel)
			}
			return builtinplugins.ReadBuiltinFile(path.Join(root, clean))
		},
	}, nil
}

// ClaudeStopScript always uses shipped code, even inside a checkout with local plugins.
func ClaudeStopScript() ([]byte, error) {
	return builtinplugins.BuiltinFS.ReadFile("weft-sdlc/hooks/weft-stop.sh")
}

// ClaudeAskScript reads the shipped helper independently of checkout plugins.
func ClaudeAskScript() ([]byte, error) {
	return builtinplugins.BuiltinFS.ReadFile("weft-sdlc/hooks/weft-ask.py")
}
