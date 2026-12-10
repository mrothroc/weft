package docs

import "sort"

// SourceInfo records discovery identity, independent of registration order.
// Rank is the canonical plugin source rank; zero identifies legacy callers.
type SourceInfo struct {
	Tier         string
	Rank         int
	ResolvedPath string
}

// rankedCandidates copies both registration representations under the lock.
// Readers execute file I/O only after this function releases it.
func rankedCandidates(disabled map[string]struct{}) []contentTopicEntry {
	pluginMu.RLock()
	defer pluginMu.RUnlock()
	out := make([]contentTopicEntry, 0, len(contentTopics)+len(pluginTopics))
	for i, t := range pluginTopics {
		if _, skip := disabled[pluginOwners[i]]; pluginOwners[i] != "" && skip {
			continue
		}
		source := SourceInfo{Tier: "embedded", Rank: 2}
		if i < len(pluginSources) {
			source = pluginSources[i]
		}
		if source.ResolvedPath == "" {
			source.ResolvedPath = "embed://" + pluginOwners[i] + "/" + pluginPaths[i]
		}
		out = append(out, contentTopicEntry{topic: t, owner: pluginOwners[i], source: source, path: pluginPaths[i], readFile: pluginFS[i].ReadFile})
	}
	for _, e := range contentTopics {
		if _, skip := disabled[e.owner]; e.owner != "" && skip {
			continue
		}
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.source.Rank != b.source.Rank {
			return a.source.Rank > b.source.Rank
		}
		if a.owner != b.owner {
			return a.owner < b.owner
		}
		if a.source.Tier != b.source.Tier {
			return a.source.Tier < b.source.Tier
		}
		if a.source.ResolvedPath != b.source.ResolvedPath {
			return a.source.ResolvedPath < b.source.ResolvedPath
		}
		if a.path != b.path {
			return a.path < b.path
		}
		if a.topic.Description != b.topic.Description {
			return a.topic.Description < b.topic.Description
		}
		if a.hasSnapshot != b.hasSnapshot {
			return a.hasSnapshot
		}
		return a.content < b.content
	})
	return out
}
