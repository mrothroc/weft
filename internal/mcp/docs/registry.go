package docs

import (
	"embed"
	"sync"
)

// pluginTopics holds topics registered by plugin bundles.
// These are available to both the MCP DocsTool and the CLI docs command.
//
// pluginOwners is parallel to pluginTopics and identifies which plugin owns
// each topic. This field is used to filter out topics owned by plugins
// listed in cfg.PluginsDisabled. An empty owner ("") means "no owner declared"
// — those entries are NEVER filtered out (legacy compatibility).
//
// contentTopics holds topics whose content is loaded into memory at
// registration time (e.g. from plugin-declared docs: the ranked
// ReplacePluginTopicSet scope refresh used at app startup, or the one-shot
// RegisterPluginTopicWithSource push used by the CLI scan). Entries may also
// retain a live file source that is re-read during lookup, with the in-memory
// content serving as a fallback.
//
// This is the correct path for plugins that run as subprocesses and cannot
// register via package init() (e.g. the bundled weft-local plugin in cloud mode).
var (
	pluginMu     sync.RWMutex
	pluginTopics []Topic
	pluginFS     []embed.FS // parallel to pluginTopics: FS containing the topic file
	pluginPaths  []string   // parallel to pluginTopics: path within the FS
	pluginOwners []string   // parallel to pluginTopics: name of the plugin that registered the topic

	pluginSources []SourceInfo
	contentTopics []contentTopicEntry
)

// contentTopicEntry carries a ranked candidate and, when registered, its snapshot.
type contentTopicEntry struct {
	// Empty registered content is a valid snapshot; embed-only candidates have none.
	hasSnapshot bool
	source      SourceInfo
	topic       Topic
	owner       string
	content     string
	path        string
	readFile    func(string) ([]byte, error)
}

// RegisterPluginTopics adds topics from a plugin's embedded FS.
// Each topic's content is read from fs at the given path.
// Safe for concurrent use.
//
// Equivalent to RegisterPluginTopicsFor("", topics, fs, paths). Owner-less
// topics are never filtered by TopicsExcluding/GetExcluding (legacy
// compatibility — disabling a plugin only hides topics that explicitly
// declare ownership via RegisterPluginTopicsFor).
func RegisterPluginTopics(topics []Topic, fs embed.FS, paths []string) {
	RegisterPluginTopicsFor("", topics, fs, paths)
}

// RegisterPluginTopicWithContent registers a single documentation topic with
// pre-loaded content. This is the correct registration path for plugins that
// run as subprocesses (and therefore cannot call RegisterPluginTopicsFor via
// package init) — e.g. the bundled weft-local plugin in cloud mode.
//
// The content is stored in memory; no embed.FS lookup is performed at query
// time. Re-registering the same pluginName + topicName replaces the existing
// entry rather than appending a duplicate.
//
// Topics registered here are visible to TopicsExcluding and GetExcluding, so
// the CLI docs commands (which use those functions directly) and the MCP
// DocsTool both see the same set of topics.
func RegisterPluginTopicWithContent(pluginName, topicName, description, content string) {
	RegisterPluginTopicWithSource(pluginName, topicName, description, content, "", nil)
}

// RegisterPluginTopicWithSource registers a documentation topic with both a
// last-known content snapshot and a live file source. GetExcluding re-reads the
// source on every lookup so long-lived processes observe plugin docs replaced
// on disk; when that read fails, the snapshot keeps the topic available.
//
// Re-registering the same pluginName + topicName + tier + rank updates the entry in
// place. This makes repeated bundle loading refresh all metadata and source
// fields, including a changed path, while preserving one entry per provider tier.
// A nil readFile or empty path creates a snapshot-only registration, matching
// RegisterPluginTopicWithContent.
func RegisterPluginTopicWithSource(pluginName, topicName, description, content, path string, readFile func(string) ([]byte, error), sources ...SourceInfo) {
	source := SourceInfo{Tier: "legacy"}
	if len(sources) > 0 {
		source = sources[0]
	}
	pluginMu.Lock()
	defer pluginMu.Unlock()
	for i, e := range contentTopics {
		if e.owner == pluginName && e.topic.Name == topicName && e.source.Tier == source.Tier && e.source.Rank == source.Rank {
			contentTopics[i] = contentTopicEntry{
				hasSnapshot: true,
				source:      source,
				topic:       Topic{Name: topicName, Description: description},
				owner:       pluginName,
				content:     content,
				path:        path,
				readFile:    readFile,
			}
			return
		}
	}
	contentTopics = append(contentTopics, contentTopicEntry{
		hasSnapshot: true,
		source:      source,
		topic:       Topic{Name: topicName, Description: description},
		owner:       pluginName,
		content:     content,
		path:        path,
		readFile:    readFile,
	})
}

// RegisterPluginTopicsFor is the owner-tagged variant of RegisterPluginTopics. The
// pluginName is recorded alongside each topic so TopicsExcluding/GetExcluding
// can filter out topics owned by a disabled plugin without mutating the
// global registry. Pass "" for unowned topics (same as RegisterPluginTopics).
func RegisterPluginTopicsFor(pluginName string, topics []Topic, fs embed.FS, paths []string, sources ...SourceInfo) {
	source := SourceInfo{Tier: "embedded", Rank: 2}
	if len(sources) > 0 {
		source = sources[0]
	}
	pluginMu.Lock()
	defer pluginMu.Unlock()
	for i, t := range topics {
		pluginSources = append(pluginSources, source)
		pluginTopics = append(pluginTopics, t)
		pluginFS = append(pluginFS, fs)
		if i < len(paths) {
			pluginPaths = append(pluginPaths, paths[i])
		} else {
			pluginPaths = append(pluginPaths, t.Name+".md")
		}
		pluginOwners = append(pluginOwners, pluginName)
	}
}
