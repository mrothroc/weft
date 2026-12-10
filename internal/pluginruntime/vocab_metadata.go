package pluginruntime

import (
	"log/slog"
	"strings"
	"sync"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/provenance"
	"wefthq.dev/weft/internal/surface"
)

// ProvenanceMetadata is the set of provenance classification rules a plugin
// registers so the host can normalize source strings without SDLC literals.
type ProvenanceMetadata = provenance.ProvenanceMetadata

// RegisterProvenanceMetadata registers plugin-supplied provenance classification
// rules. Call this from the plugin's init() function. Only the last registration
// wins; for single-plugin deployments this is always the active plugin.
func RegisterProvenanceMetadata(meta *ProvenanceMetadata) {
	provenance.RegisterMetadata(meta)
}

// ActiveProvenanceMetadata returns the registered provenance metadata, or nil
// when no plugin has registered metadata. The returned value is read-only.
func ActiveProvenanceMetadata() *ProvenanceMetadata {
	return provenance.ActiveMetadata()
}

// SeedProvenanceFromVocabulary registers provenance classification rules
// derived from a plugin's declared manifest vocabulary
// (bundle.metadata.producer_names / review_kinds). The host composition root
// calls this once at boot so host-side source normalization (review rendering
// in the MCP server and CLI) is driven by plugin-declared vocabulary instead
// of hardcoded domain literals.
//
// Producer names are normalized the same way NormalizeSource normalizes
// incoming source strings (lowercase, "-" -> "_") so manifest declarations
// match regardless of spelling style.
//
// When vocab is nil or declares no producer_names/review_kinds, nothing is
// registered and a one-time warning is logged: hosts running a legacy
// manifest classify unknown producers as plugin/unknown (neutral fallback).
func SeedProvenanceFromVocabulary(vocab *plugin.PluginVocabularyMetadata) {
	if vocab == nil || (len(vocab.ProducerNames) == 0 && len(vocab.ReviewKinds) == 0) {
		slog.Warn("plugin vocabulary declares no provenance metadata; host source normalization will classify producers as unknown (fallback for older manifests)")
		return
	}

	producers := make(map[string]struct{}, len(vocab.ProducerNames))
	for _, name := range vocab.ProducerNames {
		normalized := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(name), "-", "_"))
		if normalized == "" {
			continue
		}
		producers[normalized] = struct{}{}
	}

	kinds := make(map[string]string, len(vocab.ReviewKinds))
	for substring, kind := range vocab.ReviewKinds {
		s := strings.ToLower(strings.TrimSpace(substring))
		if s == "" || kind == "" {
			continue
		}
		kinds[s] = kind
	}

	provenance.RegisterMetadata(&provenance.ProvenanceMetadata{
		ProducerNames: producers,
		ReviewKinds:   kinds,
	})
}

var registeredGateDecoderID struct {
	sync.RWMutex
	id string
}

// RegisterActiveGateDecoderID registers the gate decoder ID for the active plugin.
// Call from the plugin's init() function.
func RegisterActiveGateDecoderID(id string) {
	if id == "" {
		return
	}
	registeredGateDecoderID.Lock()
	defer registeredGateDecoderID.Unlock()
	registeredGateDecoderID.id = id
}

// ActiveGateDecoderID returns the registered gate decoder ID, or "".
func ActiveGateDecoderID() string {
	registeredGateDecoderID.RLock()
	defer registeredGateDecoderID.RUnlock()
	return registeredGateDecoderID.id
}

// RegisterDegradedToolNames registers the MCP tool names a plugin contributes
// to the degraded tool catalog. Call from the plugin's init() function.
func RegisterDegradedToolNames(names []string) {
	surface.RegisterDegradedToolNames(names)
}

// ActiveDegradedToolNames returns the union of core-owned tool names plus any
// registered by plugins. coreTools is the baseline set always present.
func ActiveDegradedToolNames(coreTools []string) []string {
	return surface.ActiveDegradedToolNames(coreTools)
}

// WarnLegacyManifest logs a structured warning when the active plugin lacks
// vocabulary metadata. Called by host code that needs the metadata and is
// using a fallback.
func WarnLegacyManifest(pluginName, field string) {
	slog.Warn("plugin manifest missing vocabulary metadata — using fallback",
		"plugin", pluginName,
		"field", field,
	)
}
