package docs

import (
	"embed"
	"testing"
)

// embedTestFS is a tiny FS used to register synthetic plugin topics for the
// owner-tagging tests. It needs at least one file so embed.FS doesn't panic.
//
//go:embed embed.go
var embedTestFS embed.FS

// TestRegisterPluginTopicsFor_OwnerTagging verifies that owner-tagged plugin
// topics are filtered correctly by TopicsExcluding/GetExcluding.
//
// This test depends on package-level state (pluginTopics/pluginOwners), so it
// uses unique synthetic plugin and topic names that no other test or weft-
// local registration can collide with.
func TestRegisterPluginTopicsFor_OwnerTagging(t *testing.T) {
	pluginA := "test-plugin-owner-a"
	pluginB := "test-plugin-owner-b"
	topicA := "owner-test-topic-a"
	topicB := "owner-test-topic-b"

	RegisterPluginTopicsFor(pluginA, []Topic{{Name: topicA, Description: "owned by A"}}, embedTestFS, []string{"embed.go"})
	RegisterPluginTopicsFor(pluginB, []Topic{{Name: topicB, Description: "owned by B"}}, embedTestFS, []string{"embed.go"})

	t.Run("UnfilteredIncludesBoth", func(t *testing.T) {
		seen := topicNames(Topics())
		if !seen[topicA] {
			t.Errorf("Topics() missing %q (owner=%s)", topicA, pluginA)
		}
		if !seen[topicB] {
			t.Errorf("Topics() missing %q (owner=%s)", topicB, pluginB)
		}
	})

	t.Run("ExcludingFiltersOwner", func(t *testing.T) {
		seen := topicNames(TopicsExcluding(map[string]struct{}{pluginA: {}}))
		if seen[topicA] {
			t.Errorf("TopicsExcluding({%s}) should hide topic owned by %s", pluginA, pluginA)
		}
		if !seen[topicB] {
			t.Errorf("TopicsExcluding({%s}) should retain topic owned by %s", pluginA, pluginB)
		}
	})

	t.Run("ExcludingFiltersGet", func(t *testing.T) {
		_, ok := GetExcluding(topicA, "", map[string]struct{}{pluginA: {}})
		if ok {
			t.Errorf("GetExcluding(%s, {%s}) should return not-found", topicA, pluginA)
		}
		// Same disabled set must still resolve the unrelated topic.
		_, ok = GetExcluding(topicB, "", map[string]struct{}{pluginA: {}})
		if !ok {
			t.Errorf("GetExcluding(%s, {%s}) should still resolve owner-B topic", topicB, pluginA)
		}
	})

	t.Run("NilDisabledSetEqualsTopics", func(t *testing.T) {
		if got := len(TopicsExcluding(nil)); got != len(Topics()) {
			t.Errorf("TopicsExcluding(nil) length=%d, Topics() length=%d", got, len(Topics()))
		}
	})
}

func topicNames(ts []Topic) map[string]bool {
	out := make(map[string]bool, len(ts))
	for _, t := range ts {
		out[t.Name] = true
	}
	return out
}
