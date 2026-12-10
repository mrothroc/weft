package docs

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestTopicSetReplacementScopeAndReaders(t *testing.T) {
	scopes := []PluginDocScope{{"scope-a", "project", 4}, {"scope-a", "user", 3}, {"scope-b", "project", 4}}
	for _, scope := range scopes {
		scope := scope
		t.Cleanup(func() { ReplacePluginTopicSet(scope, nil) })
		ReplacePluginTopicSet(scope, []PluginTopicRegistration{{Topic: Topic{Name: "scope-shared"}, Content: scope.Owner + scope.Tier, HasSnapshot: true}})
	}
	ReplacePluginTopicSet(scopes[0], nil)
	for _, name := range []string{"scope-a:scope-shared", "scope-b:scope-shared"} {
		if _, ok := Resolve(name, "", nil); !ok {
			t.Fatalf("cross-scope deletion: %s", name)
		}
	}
	c := SnapshotTopicCatalog(nil)
	ReplacePluginTopicSet(scopes[1], nil)
	if body, ok, err := c.GetForSurface("scope-a:scope-shared", "", MCP); err != nil || !ok || body != "scope-auser" {
		t.Fatalf("captured generation changed: %q %v %v", body, ok, err)
	}
	var wg sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				ReplacePluginTopicSet(scopes[0], []PluginTopicRegistration{{Topic: Topic{Name: "scope-shared"}, Content: fmt.Sprint(i), HasSnapshot: true}})
				snapshot := SnapshotTopicCatalog(nil)
				snapshot.Topics()
				snapshot.QualifiedTopics()
				_, _, _ = snapshot.GetForSurface("scope-a:scope-shared", "", MCP)
			}
		}()
	}
	wg.Wait()
}

func TestTopicSetNoIOUnderRegistryLock(t *testing.T) {
	scope := PluginDocScope{"lock-probe", "project", 4}
	defer ReplacePluginTopicSet(scope, nil)
	ReplacePluginTopicSet(scope, []PluginTopicRegistration{{Topic: Topic{Name: "lock-probe"}, Path: "body", HasSnapshot: true, ReadFile: func(string) ([]byte, error) {
		RegisterPluginTopicWithContent("lock-nested", "lock-nested", "", "nested")
		return []byte("body"), nil
	}}})
	defer ReplacePluginTopicSet(PluginDocScope{"lock-nested", "legacy", 0}, nil)
	if _, ok := Resolve("lock-probe", "", nil); !ok {
		t.Fatal("missing topic")
	}
}

func TestTopicSetStatusUnknownRegistrationNotCurrent(t *testing.T) {
	scope := PluginDocScope{"status-unknown", "legacy", 0}
	defer ReplacePluginTopicSet(scope, nil)
	ReplacePluginTopicSet(scope, []PluginTopicRegistration{{Topic: Topic{Name: "status-unknown"}, HasSnapshot: true}})
	report := TopicSetRefresh{Status: map[PluginDocScope]string{{Owner: "observed", Tier: "user", Rank: 3}: "CURRENT observed"}}
	lines := SnapshotTopicCatalog(nil).StatusLines(report)
	found := false
	for _, line := range lines {
		if strings.Contains(line, "status-unknown") {
			found = true
			if !strings.HasPrefix(line, "INDETERMINATE ") || !strings.Contains(line, "snapshot_at=unknown source_sha256=unknown") || strings.Contains(line, "observed_at=") {
				t.Fatal(line)
			}
		}
	}
	if !found {
		t.Fatal("legacy owner status silently omitted")
	}
}
