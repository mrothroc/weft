package pluginserver

import (
	"context"
	"encoding/json"
	"io/fs"
	"sort"
	"strings"

	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

// sharedDocNames is the set of topics whose bodies live in the shared
// sdlc-contract module rather than weft-local's DocsFS. readTopicBody routes
// these to sdlccontract.ReadDoc so the plugin serves the same bytes the cloud
// plugin ships.
var sharedDocNames = func() map[string]struct{} {
	names := sdlccontract.DocNames()
	out := make(map[string]struct{}, len(names))
	for _, n := range names {
		out[n] = struct{}{}
	}
	return out
}()

// readTopicBody resolves a topic's markdown body: shared SDLC topics from the
// shared sdlc-contract module, everything else from weft-local's DocsFS.
func readTopicBody(topic string) ([]byte, error) {
	if _, ok := sharedDocNames[topic]; ok {
		return sdlccontract.ReadDoc(topic)
	}
	return weftlocal.DocsFS.ReadFile("docs/" + topic + ".md")
}

// topicEntry is the JSON shape returned by docs.list and docs.get.
type topicEntry struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// localTopics converts the canonical BundledTopics slice into topicEntry values.
// This is the single source of truth for what the plugin can serve via stdio.
func localTopics() []topicEntry {
	out := make([]topicEntry, len(weftlocal.BundledTopics))
	for i, t := range weftlocal.BundledTopics {
		out[i] = topicEntry{Name: t.Name, Description: t.Description}
	}
	return out
}

// availableTopicNames returns a comma-separated list of all topic names.
// Computed once and cached for use in NOT_FOUND error messages.
var availableTopicNames = func() string {
	names := make([]string, len(weftlocal.BundledTopics))
	for i, t := range weftlocal.BundledTopics {
		names[i] = t.Name
	}
	return strings.Join(names, ", ")
}()

// skillEntry is the JSON shape returned by skills.list.
type skillEntry struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// cachedSkillsData and cachedSkillsErr hold the pre-computed skills list built
// once at package init from the plugin's embedded SkillsFS. Static embedded
// assets do not change at runtime so computing this once is both correct and
// efficient.
var cachedSkillsData, cachedSkillsErr = func() ([]skillEntry, error) {
	var skills []skillEntry
	err := fs.WalkDir(weftlocal.SkillsFS, "skills", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".md") {
			return nil
		}
		data, readErr := weftlocal.SkillsFS.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		// Derive skill name from filename (strip "skills/" prefix and ".md" suffix).
		name := strings.TrimPrefix(path, "skills/")
		name = strings.TrimSuffix(name, ".md")
		skills = append(skills, skillEntry{Name: name, Content: string(data)})
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Sort by name for a deterministic response regardless of WalkDir ordering.
	sort.Slice(skills, func(i, j int) bool { return skills[i].Name < skills[j].Name })
	return skills, nil
}()

// RegisterDocsSkillsDaemonHandlers registers stdio handlers for docs topic resolution,
// skill catalog enumeration, and the daemon hook surface. It does NOT require a Plugin
// instance - it reads directly from the package-level embed.FS vars (DocsFS, SkillsFS)
// which are compiled into the plugin binary.
//
// It returns the sorted list of component names registered so that callers can
// merge them into the InitResponse.Components list. Callers are responsible for
// deduplicating the final component list; see MergeComponents.
//
// Note: this function registers daemon.list_queue ONLY. It does NOT register
// daemon.enqueue - that is owned by bridge.go::RegisterPluginHandlers.
func RegisterDocsSkillsDaemonHandlers(r *Registry) []string {
	topics := localTopics()

	// -- docs component --

	r.Register("docs", "list", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		result, err := json.Marshal(topics)
		if err != nil {
			return nil, &transport.ProtocolError{Code: "INTERNAL", Message: "marshal topics: " + err.Error()}
		}
		return result, nil
	})

	r.Register("docs", "get", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Topic string `json:"topic"`
		}
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &transport.ProtocolError{Code: "INVALID_PARAMS", Message: "parse params: " + err.Error()}
		}
		if req.Topic == "" {
			return nil, &transport.ProtocolError{Code: "INVALID_PARAMS", Message: "topic is required"}
		}
		// Validate against known topics.
		known := false
		for _, t := range topics {
			if t.Name == req.Topic {
				known = true
				break
			}
		}
		if !known {
			return nil, &transport.ProtocolError{
				Code:    "NOT_FOUND",
				Message: "unknown topic: " + req.Topic + ". Available: " + availableTopicNames,
			}
		}
		// Read the body: shared SDLC topics come from the shared sdlc-contract
		// module, the rest from the plugin's embedded DocsFS.
		data, err := readTopicBody(req.Topic)
		if err != nil {
			return nil, &transport.ProtocolError{Code: "NOT_FOUND", Message: "topic content not found: " + req.Topic}
		}
		result, err := json.Marshal(map[string]string{
			"topic":   req.Topic,
			"content": string(data),
		})
		if err != nil {
			return nil, &transport.ProtocolError{Code: "INTERNAL", Message: "marshal content: " + err.Error()}
		}
		return result, nil
	})

	// -- skills component --

	r.Register("skills", "list", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		// cachedSkillsData/Err are pre-computed at init time from the plugin's embedded SkillsFS.
		if cachedSkillsErr != nil {
			return nil, &transport.ProtocolError{Code: "INTERNAL", Message: "walk skills: " + cachedSkillsErr.Error()}
		}
		skills := cachedSkillsData
		result, marshalErr := json.Marshal(skills)
		if marshalErr != nil {
			return nil, &transport.ProtocolError{Code: "INTERNAL", Message: "marshal skills: " + marshalErr.Error()}
		}
		return result, nil
	})

	// -- daemon component: list_queue (new method; enqueue is owned by bridge.go) --

	r.Register("daemon", "list_queue", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		result, err := json.Marshal(map[string]string{
			"source": "weft-local",
			"queue":  "local",
			"status": "ok",
		})
		if err != nil {
			return nil, &transport.ProtocolError{Code: "INTERNAL", Message: "marshal queue info: " + err.Error()}
		}
		return result, nil
	})

	components := []string{"docs", "skills", "daemon"}
	sort.Strings(components)
	return components
}

// MergeComponents merges two component slices, deduplicates, and returns a
// sorted result. Use this to combine components from RegisterPluginHandlers
// and RegisterDocsSkillsDaemonHandlers (and any future bridges) into a single
// InitResponse.Components list.
func MergeComponents(a, b []string) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, c := range a {
		if _, ok := seen[c]; !ok {
			seen[c] = struct{}{}
			out = append(out, c)
		}
	}
	for _, c := range b {
		if _, ok := seen[c]; !ok {
			seen[c] = struct{}{}
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}
