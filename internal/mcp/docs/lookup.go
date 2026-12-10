package docs

// ReadSourceOrSnapshot returns the current body from a live plugin source when
// one is available, and otherwise returns the last successfully registered
// snapshot. All read failures deliberately collapse to the snapshot: plugin
// replacement or removal during a long-lived process must not turn an already
// registered documentation topic into an error or not-found response.
//
// Callers that protect source metadata with a lock must copy snapshot, path,
// and readFile before calling this function; readFile may perform plugin-owned
// disk I/O and must not run while a registry lock is held.
func ReadSourceOrSnapshot(snapshot, path string, readFile func(string) ([]byte, error)) string {
	if readFile != nil && path != "" {
		if live, err := readFile(path); err == nil {
			return string(live)
		}
	}
	return snapshot
}

// Topics returns all available documentation topics: core + plugin-registered.
//
// Equivalent to TopicsExcluding(nil) — no owner filter applied.
func Topics() []Topic {
	return TopicsExcluding(nil)
}

// TopicsExcluding is the disabled-aware variant of Topics. Plugin-
// registered topics whose owner appears in `disabled` are omitted from the
// result. Owner-less plugin topics (registered via the legacy
// RegisterPluginTopics) and core topics are never filtered.
//
// Topics registered via RegisterPluginTopicWithContent or
// RegisterPluginTopicWithSource are included here so that the CLI docs list
// command and the MCP DocsTool list action both return the same set of topics
// regardless of how topics were registered.
func TopicsExcluding(disabled map[string]struct{}) []Topic {
	all := append([]Topic(nil), coreTopics...)
	seen := make(map[string]bool)
	for _, t := range all {
		seen[t.Name] = true
	}
	for _, e := range rankedCandidates(disabled) {
		if !seen[e.topic.Name] {
			all = append(all, e.topic)
			seen[e.topic.Name] = true
		}
	}
	return all
}

// Get returns the canonical source body of a documentation topic.
// Reader-facing callers should use GetForSurface to expand invocation markup.
// Resolution order: overrideDir → core embedded → plugin-registered.
// Returns empty string and false if the topic does not exist.
//
// Equivalent to GetExcluding(topic, overrideDir, nil).
func Get(topic string, overrideDir string) (string, bool) {
	return GetExcluding(topic, overrideDir, nil)
}

// GetExcluding is the disabled-aware variant of Get.
// Plugin-registered topics owned by a plugin in `disabled` are skipped during
// lookup. Override-directory and core embedded resolution paths are unaffected.
//
// Resolution order:
//  1. overrideDir (user-provided .weft/docs overrides)
//  2. Core embedded content (internal/mcp/docs/*.md)
//  3. All eligible plugin registrations together, by descending source rank.
//
// A selected source with no readable body and no snapshot returns not-found;
// it never silently falls through to a lower-ranked provider.
func GetExcluding(topic string, overrideDir string, disabled map[string]struct{}) (string, bool) {
	r, ok := Resolve(topic, overrideDir, disabled)
	return r.Content, ok
}
