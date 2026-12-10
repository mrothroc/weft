package docs

import "testing"

// isolateRegistry restores all process-global state, including registrations
// installed before this test. These tests deliberately do not run in parallel.
func isolateRegistry(t *testing.T) {
	t.Helper()
	pluginMu.Lock()
	sources := pluginSources
	pluginSources = nil
	topics, files, paths, owners, entries := pluginTopics, pluginFS, pluginPaths, pluginOwners, contentTopics
	pluginTopics, pluginFS, pluginPaths, pluginOwners, contentTopics = nil, nil, nil, nil, nil
	pluginMu.Unlock()
	t.Cleanup(func() {
		pluginMu.Lock()
		pluginSources = sources
		pluginTopics, pluginFS, pluginPaths, pluginOwners, contentTopics = topics, files, paths, owners, entries
		pluginMu.Unlock()
	})
}

func TestResolvePluginRankOrderIndependent(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(map[bool]string{false: "forward", true: "reverse"}[reverse], func(t *testing.T) {
			isolateRegistry(t)
			ranks := []int{1, 2, 3, 4}
			if reverse {
				ranks = []int{4, 3, 2, 1}
			}
			for _, rank := range ranks {
				body := []string{"", "b", "c", "d", "e"}[rank]
				RegisterPluginTopicWithSource(body, "rank-proof", body, body, "", nil, SourceInfo{Rank: rank, Tier: body})
			}
			if got, ok := Get("rank-proof", ""); !ok || got != "e" {
				t.Fatalf("highest rank must win: got %q", got)
			}
			count := 0
			for _, topic := range Topics() {
				if topic.Name == "rank-proof" {
					count++
					if topic.Description != "e" {
						t.Fatalf("list winner: %+v", topic)
					}
				}
			}
			if count != 1 {
				t.Fatalf("list rows=%d, want 1", count)
			}
		})
	}
}

func TestResolveRanksEmbeddedAndContentTogether(t *testing.T) {
	isolateRegistry(t)
	RegisterPluginTopicsFor("embed", []Topic{{Name: "rank-mixed"}}, content, []string{"platform-overview.md"})
	RegisterPluginTopicWithSource("user", "rank-mixed", "user", "user body", "", nil, SourceInfo{Tier: "user", Rank: 3})
	if got, _ := Get("rank-mixed", ""); got != "user body" {
		t.Fatal("embedded arm bypassed rank")
	}
	if got, _ := GetExcluding("rank-mixed", "", map[string]struct{}{"user": {}}); got == "user body" || got == "" {
		t.Fatal("disabled winner did not expose embedded candidate")
	}
}
