package provenance

import "strings"

// SourceInfo is the normalized producer/source block included in review and
// status responses. It intentionally stays provider-agnostic: Source is the
// exact producer label, while Provider/Mode/Trust are derived hints for an
// operator's Observe-Orient-Decide-Act loop.
type SourceInfo struct {
	Source     string `json:"source"`
	Provider   string `json:"provider"`
	Mode       string `json:"mode"`
	Trust      string `json:"trust"`
	ReviewKind string `json:"review_kind"`
}

// CloudSourcePrefix is the explicit contract every cloud-originated gate
// source string MUST adopt. Cloud plugins emitting a source string without
// this prefix fall through to the "unknown plugin" branch (provider=raw,
// mode="plugin", trust="unknown") rather than being silently misclassified
// as local.
//
// An earlier change tightened the local-side branch from loose prefix
// matches against known producer names to an exact-match lookup of
// plugin-registered producer names, so a cloud source that forgot the
// "cloud:" prefix surfaces as an unknown producer instead of inheriting
// trust="deterministic" by accident.
const CloudSourcePrefix = "cloud:"

// localProducerLookup returns true when normalized is a registered local
// producer. Producer names come exclusively from plugin-registered
// ProvenanceMetadata: the plugin subprocess registers its own vocabulary at
// init(), and host processes seed it from the plugin manifest's
// bundle.metadata.producer_names (pluginruntime.SeedProvenanceFromVocabulary).
// With no metadata registered, no producer is considered local — the neutral
// host knows no domain vocabulary of its own.
func localProducerLookup(normalized string) bool {
	meta := activeMetadata()
	if meta == nil {
		return false
	}
	_, ok := meta.ProducerNames[normalized]
	return ok
}

// NormalizeSource converts source strings such as "local", "local+cloud",
// and "cloud:<producer>", and plugin gate names, into a stable source
// descriptor. Unknown producers stay explicit instead of being hidden behind
// "unknown".
//
// Contract:
//
//   - Cloud producers MUST use the "cloud:" prefix (CloudSourcePrefix).
//     A cloud source without the prefix is treated as an unknown plugin
//     producer, not as a local gate. This is the explicit contract that
//     replaces a previous loose prefix-match branch which would
//     mis-categorise any cloud-emitted source starting with a known local
//     producer name as deterministic+local.
//   - Local producers are matched exclusively against plugin-registered
//     provenance metadata (manifest bundle.metadata.producer_names in host
//     processes, init()-time registration in the plugin subprocess). With no
//     metadata registered, producers classify as unknown plugin producers.
func NormalizeSource(source, gateName string) SourceInfo {
	raw := strings.TrimSpace(source)
	gate := strings.TrimSpace(gateName)
	if raw == "" {
		raw = gate
	}

	info := SourceInfo{
		Source:     raw,
		Provider:   raw,
		Mode:       "plugin",
		Trust:      "unknown",
		ReviewKind: kindFrom(raw, gate),
	}

	normalized := strings.ToLower(strings.ReplaceAll(raw, "-", "_"))
	switch {
	case raw == "":
		info.Provider = ""
		info.Mode = ""
		info.Trust = ""
	case normalized == "local":
		info.Provider = "weft-local"
		info.Mode = "local"
		info.Trust = "deterministic"
	case strings.Contains(normalized, "local") && strings.Contains(normalized, "cloud"):
		info.Provider = "weft-local+cloud"
		info.Mode = "hybrid"
		info.Trust = "mixed"
	case strings.HasPrefix(normalized, CloudSourcePrefix):
		info.Provider = strings.TrimPrefix(normalized, CloudSourcePrefix)
		info.Mode = "cloud"
		info.Trust = "remote"
	default:
		if localProducerLookup(normalized) {
			info.Provider = raw
			info.Mode = "local"
			info.Trust = "deterministic"
		}
	}

	if info.ReviewKind == "" {
		info.ReviewKind = kindFrom(info.Provider, gate)
	}
	return info
}

// kindFrom derives the review-kind label from the first part that matches a
// plugin-registered ReviewKinds substring. With no metadata registered it
// returns "" — review kinds are plugin vocabulary, so a host without a plugin
// vocabulary has no kinds to assign.
func kindFrom(parts ...string) string {
	meta := activeMetadata()
	if meta == nil || len(meta.ReviewKinds) == 0 {
		return ""
	}
	for _, part := range parts {
		s := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(part), "-", "_"))
		if s == "" {
			continue
		}
		for substring, kind := range meta.ReviewKinds {
			if strings.Contains(s, substring) {
				return kind
			}
		}
	}
	return ""
}
