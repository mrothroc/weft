package docs

import (
	"fmt"
	"sort"
	"time"
)

// PluginDocScope identifies precisely one registration tier of an owner.
type PluginDocScope struct {
	Owner, Tier string
	Rank        int
}

// PluginTopicRegistration distinguishes an empty snapshot from no snapshot.
type PluginTopicRegistration struct {
	Topic         Topic
	Source        SourceInfo
	Content, Path string
	ReadFile      func(string) ([]byte, error)
	HasSnapshot   bool
}

// ReplacePluginTopicSet publishes one complete scope; callers prepare all I/O first.
// A still-declared topic without new bytes retains its last registered snapshot.
// A new topic without bytes is not admitted (ADR 0013).
func ReplacePluginTopicSet(scope PluginDocScope, topics []PluginTopicRegistration) {
	pluginMu.Lock()
	defer pluginMu.Unlock()
	previous := make(map[string]contentTopicEntry)
	out := make([]contentTopicEntry, 0, len(contentTopics)+len(topics))
	for _, e := range contentTopics {
		if e.owner == scope.Owner && e.source.Tier == scope.Tier && e.source.Rank == scope.Rank {
			previous[e.topic.Name] = e
		} else {
			out = append(out, e)
		}
	}
	for _, t := range topics {
		if !t.HasSnapshot {
			if old, ok := previous[t.Topic.Name]; ok && old.hasSnapshot {
				t.Content, t.HasSnapshot = old.content, true
			}
		}
		if !t.HasSnapshot {
			continue
		}
		t.Source.Tier, t.Source.Rank = scope.Tier, scope.Rank
		out = append(out, contentTopicEntry{owner: scope.Owner, topic: t.Topic, source: t.Source, content: t.Content, path: t.Path, readFile: t.ReadFile, hasSnapshot: t.HasSnapshot})
	}
	contentTopics = out
}

// TopicCatalog is one immutable metadata generation, shared by both name forms.
// Body readers run after the registry lock has been released.
type TopicCatalog struct{ candidates []contentTopicEntry }

func SnapshotTopicCatalog(disabled map[string]struct{}) TopicCatalog {
	return TopicCatalog{rankedCandidates(disabled)}
}
func (c TopicCatalog) Topics() []Topic {
	out := append([]Topic(nil), coreTopics...)
	seen := map[string]bool{}
	for _, t := range out {
		seen[t.Name] = true
	}
	for _, e := range c.candidates {
		if !seen[e.topic.Name] {
			out = append(out, e.topic)
			seen[e.topic.Name] = true
		}
	}
	return out
}
func (c TopicCatalog) QualifiedTopics() []Topic {
	var out []Topic
	seen := map[string]bool{}
	for _, e := range c.candidates {
		name := e.owner + ":" + e.topic.Name
		if e.owner != "" && !seen[name] {
			out = append(out, Topic{Name: name, Description: e.topic.Description})
			seen[name] = true
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
func (c TopicCatalog) GetForSurface(topic, overrideDir string, surface Surface) (string, bool, error) {
	r, ok := resolveCore(topic, overrideDir)
	if !ok {
		r, ok = resolveCandidates(topic, c.candidates)
	}
	if !ok {
		return "", false, nil
	}
	body, err := Render(topic, r.Content, surface)
	return body, true, err
}

// TopicSetRefresh reports manifest observations scoped independently of topic rank.
type TopicSetRefresh struct {
	Status       map[PluginDocScope]string
	Inventory    []string
	HiddenOwners map[string]struct{}
	// InventorySnapshotAt is zero unless all baseline roots were available and enumerated.
	InventorySnapshotAt time.Time
}

// StatusLines includes every represented scope, even legacy registrations for
// which the app has no manifest source. Unknown observation ages stay explicit.
func (c TopicCatalog) StatusLines(report TopicSetRefresh) []string {
	seen := map[PluginDocScope]bool{}
	var out []string
	for scope, line := range report.Status {
		seen[scope] = true
		out = append(out, line)
	}
	for _, e := range c.candidates {
		key := PluginDocScope{Owner: e.owner, Tier: e.source.Tier, Rank: e.source.Rank}
		if seen[key] {
			continue
		}
		seen[key] = true
		state, mode, reason := "INDETERMINATE", "snapshot", "registration time was not recorded"
		if e.source.Tier == "embedded" {
			state, mode, reason = "BUILD-BOUND", "embedded", "host-embedded manifest"
		}
		out = append(out, fmt.Sprintf("%s %s read_mode=%s snapshot_at=unknown source_sha256=unknown fallback_reason=%q revision_status=unknown revision_reason=%q", state, e.owner+" ["+e.source.Tier+"]", mode, reason, "No revision attestation binds this manifest to a source revision."))
	}
	sort.Strings(out)
	return append(out, report.Inventory...)
}
