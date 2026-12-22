package docs

import (
	"os"
	"strings"
	"testing"
)

// TestRegisterPluginTopicWithContent_Basic verifies that a topic registered with
// pre-loaded content is returned by both TopicsExcluding and GetExcluding.
// This covers the CLI docs path (docs.GetExcluding) for subprocess plugins
// whose package init() does not run in the host binary.
func TestRegisterPluginTopicWithContent_Basic(t *testing.T) {
	owner := "test-content-plugin-basic"
	topicName := "content-test-topic-basic"
	desc := "A content-backed test topic"
	content := "# Content Test\nThis is test content."

	RegisterPluginTopicWithContent(owner, topicName, desc, content)

	t.Run("TopicsExcludingListsIt", func(t *testing.T) {
		found := false
		for _, tp := range TopicsExcluding(nil) {
			if tp.Name == topicName {
				found = true
				if tp.Description != desc {
					t.Errorf("description mismatch: got %q, want %q", tp.Description, desc)
				}
				break
			}
		}
		if !found {
			t.Errorf("TopicsExcluding(nil) does not include topic %q", topicName)
		}
	})

	t.Run("GetExcludingResolvesIt", func(t *testing.T) {
		got, ok := GetExcluding(topicName, "", nil)
		if !ok {
			t.Fatalf("GetExcluding(%q) returned not-found", topicName)
		}
		if got != content {
			t.Errorf("GetExcluding returned wrong content: got %q, want %q", got, content)
		}
	})

	t.Run("GetWithOverrideDirTakesPrecedence", func(t *testing.T) {
		overrideDir := t.TempDir()
		override := "# Override Content"
		if err := os.WriteFile(overrideDir+"/"+topicName+".md", []byte(override), 0600); err != nil {
			t.Fatal(err)
		}
		got, ok := GetExcluding(topicName, overrideDir, nil)
		if !ok {
			t.Fatalf("GetExcluding with overrideDir returned not-found")
		}
		if got != override {
			t.Errorf("overrideDir should take precedence: got %q, want %q", got, override)
		}
	})
}

// TestRegisterPluginTopicWithContent_DisabledOwner verifies that a content-backed
// topic is hidden when its owner appears in the disabled set.
func TestRegisterPluginTopicWithContent_DisabledOwner(t *testing.T) {
	owner := "test-content-plugin-disabled"
	topicName := "content-test-topic-disabled"

	RegisterPluginTopicWithContent(owner, topicName, "disabled test", "content")

	disabled := map[string]struct{}{owner: {}}

	t.Run("TopicsExcludingHidesIt", func(t *testing.T) {
		for _, tp := range TopicsExcluding(disabled) {
			if tp.Name == topicName {
				t.Errorf("TopicsExcluding(disabled) should hide topic owned by disabled plugin %q", owner)
			}
		}
	})

	t.Run("GetExcludingReturnsNotFound", func(t *testing.T) {
		_, ok := GetExcluding(topicName, "", disabled)
		if ok {
			t.Errorf("GetExcluding with disabled owner should return not-found")
		}
	})

	t.Run("WithoutDisabledSetStillResolves", func(t *testing.T) {
		_, ok := GetExcluding(topicName, "", nil)
		if !ok {
			t.Errorf("GetExcluding with nil disabled set should still resolve topic")
		}
	})
}

// TestRegisterPluginTopicWithContent_ReregistrationUpdatesInPlace verifies that
// registering the same owner+topic pair replaces the existing entry with the
// latest metadata and content without appending a duplicate.
func TestRegisterPluginTopicWithContent_ReregistrationUpdatesInPlace(t *testing.T) {
	owner := "test-content-plugin-dedup"
	topicName := "content-test-topic-dedup"

	RegisterPluginTopicWithContent(owner, topicName, "first registration", "content v1")
	RegisterPluginTopicWithContent(owner, topicName, "second registration", "content v2")

	count := 0
	gotDescription := ""
	for _, tp := range TopicsExcluding(nil) {
		if tp.Name == topicName {
			count++
			gotDescription = tp.Description
		}
	}
	if count != 1 {
		t.Errorf("expected exactly 1 entry for topic %q, got %d (deduplication failed)", topicName, count)
	}
	if gotDescription != "second registration" {
		t.Errorf("expected updated description, got %q", gotDescription)
	}

	got, ok := GetExcluding(topicName, "", nil)
	if !ok {
		t.Fatalf("GetExcluding(%q) returned not-found after double-registration", topicName)
	}
	if got != "content v2" {
		t.Errorf("expected last-registration content, got %q", got)
	}
}

// TestRegisterPluginTopicWithSource_RereadsLiveFile verifies that a topic's
// body is read from its live source on every lookup, including after the file
// changes without another registration pass.
func TestRegisterPluginTopicWithSource_RereadsLiveFile(t *testing.T) {
	const (
		owner    = "test-content-plugin-live-source"
		topic    = "content-test-topic-live-source"
		initial  = "content from initial file"
		updated  = "content from rewritten file"
		snapshot = "registration snapshot"
	)

	path := t.TempDir() + "/topic.md"
	if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	RegisterPluginTopicWithSource(owner, topic, "live source", snapshot, path, os.ReadFile)

	got, ok := GetExcluding(topic, "", nil)
	if !ok {
		t.Fatalf("first GetExcluding(%q) returned not-found", topic)
	}
	if got != initial {
		t.Fatalf("first GetExcluding(%q) = %q, want %q", topic, got, initial)
	}

	if err := os.WriteFile(path, []byte(updated), 0600); err != nil {
		t.Fatal(err)
	}
	got, ok = GetExcluding(topic, "", nil)
	if !ok {
		t.Fatalf("second GetExcluding(%q) returned not-found", topic)
	}
	if got != updated {
		t.Errorf("second GetExcluding(%q) = %q, want rewritten body %q", topic, got, updated)
	}
}

// TestRegisterPluginTopicWithSource_FallsBackToSnapshot verifies that missing
// or failing live readers preserve the last registered body and found result.
func TestRegisterPluginTopicWithSource_FallsBackToSnapshot(t *testing.T) {
	tests := []struct {
		name     string
		topic    string
		path     string
		readFile func(string) ([]byte, error)
	}{
		{
			name:  "nil reader",
			topic: "content-test-topic-nil-source",
			path:  "unused.md",
		},
		{
			name:  "failing reader",
			topic: "content-test-topic-failing-source",
			path:  "missing.md",
			readFile: func(string) ([]byte, error) {
				return nil, os.ErrNotExist
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const snapshot = "last known content"
			RegisterPluginTopicWithSource("test-content-plugin-source-fallback", tt.topic, "fallback source", snapshot, tt.path, tt.readFile)

			got, ok := GetExcluding(tt.topic, "", nil)
			if !ok {
				t.Fatalf("GetExcluding(%q) returned not-found", tt.topic)
			}
			if got != snapshot {
				t.Errorf("GetExcluding(%q) = %q, want snapshot %q", tt.topic, got, snapshot)
			}
		})
	}
}

// TestMultiExecutorTopicDocumentsAdapterBinaryFlags pins the multi-executor
// topic's instruction for registering an adapter whose binary has a different
// name. `weft init add-executor` offers only adapter-named presets, so a host
// with the pi adapter at /usr/local/bin/pig had to hand-write daemon.yaml. The
// fix exposes --adapter and --binary; the topic must document them or operators
// cannot discover the path.
func TestMultiExecutorTopicDocumentsAdapterBinaryFlags(t *testing.T) {
	const path = "../../../plugins/weft-local/docs/multi-executor.md"
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	content := string(body)
	for _, want := range []string{"--adapter", "--binary", "binary_path"} {
		if !strings.Contains(content, want) {
			t.Errorf("multi-executor topic does not document %q", want)
		}
	}
}

// TestMultiExecutorDocDescribesAdhocRecoverySequence pins the served topic's
// operator sequence after an interrupted or failed ad hoc run. An operator who
// loses a run must be able to find the order: list retained material, settle
// the binding with its record digest and reason, check and release the claim,
// then redispatch or cancel.
func TestMultiExecutorDocDescribesAdhocRecoverySequence(t *testing.T) {
	const path = "../../../plugins/weft-local/docs/multi-executor.md"
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	content := string(body)
	steps := []string{
		"After an interrupted or failed ad hoc run",
		"weft workspace recovery-list",
		"weft adhoc recover-binding",
		"weft tasks release",
		"Redispatch or cancel",
	}
	last := -1
	for _, step := range steps {
		index := strings.Index(content, step)
		if index < 0 {
			t.Fatalf("multi-executor topic does not describe recovery step %q", step)
		}
		if index <= last {
			t.Errorf("recovery step %q appears before the preceding step", step)
		}
		last = index
	}
	for _, want := range []string{
		"--expected-record",
		"--reason",
		"Runtime authority files are never edited by hand",
		"runner-contract.md#retained-ad-hoc-task-bindings",
	} {
		if !strings.Contains(content, want) {
			t.Errorf("multi-executor recovery subsection does not include %q", want)
		}
	}
}

// TestDocsParityContract_SDLCTopicsViaContentRegistry verifies the SDLC process
// docs parity contract: when SDLC topics use snapshot-only content registration,
// they are accessible via GetExcluding (CLI path) AND appear in TopicsExcluding
// (list path). This guards against the regression where cloud mode returned
// "topic not found" for release-planning and related topics.
func TestDocsParityContract_SDLCTopicsViaContentRegistry(t *testing.T) {
	// The canonical SDLC topics declared in weft-local's plugin.yaml — both the
	// four shared planning topics and the local-only agent/workflow topics — so
	// the parity contract covers the full weft-local doc set that the ranked
	// topic-set refresh registers for subprocess plugins.
	sdlcTopics := []struct {
		name string
		desc string
	}{
		{"release-planning", "Breaking work into releases, epics, journeys, and tasks with WSJF prioritization"},
		{"design-documents", "Design document schema, required sections, and review process"},
		{"acceptance-criteria", "Writing acceptance criteria that LLM agents can verify objectively"},
		{"dependency-management", "Task and release dependency chains - when to link, direction, validation"},
		{"task-lifecycle", "Task status transitions, claiming, progress logging, design enforcement"},
		{"agent-onboarding", "How a spawned agent orients itself, discovers tools, and logs progress"},
		{"agent-supervision", "Spawning agents to burn down tasks, monitoring progress, and verifying completion"},
		{"planning-workflow", "Turn a design conversation into structured releases, tasks, dependencies, and KB decisions"},
		{"multi-executor", "Executor capabilities, setup, escalation policies, and enqueue/run guidance"},
	}

	const owner = "weft-local-parity-test"

	for _, sdlc := range sdlcTopics {
		// Simulate a subprocess plugin's declared topics reaching the content
		// registry at app startup.
		content := "# " + sdlc.name + "\nParity test content for " + sdlc.name + "."
		RegisterPluginTopicWithContent(owner, sdlc.name+"-parity", sdlc.desc, content)
	}

	for _, sdlc := range sdlcTopics {
		name := sdlc.name + "-parity"
		t.Run("resolve_"+sdlc.name, func(t *testing.T) {
			// CLI path: GetExcluding must return the content.
			got, ok := GetExcluding(name, "", nil)
			if !ok {
				t.Errorf("CLI path GetExcluding(%q) returned not-found — this is the cloud parity bug", name)
				return
			}
			if !strings.Contains(got, sdlc.name) {
				t.Errorf("GetExcluding(%q) returned unexpected content: %q", name, got)
			}
		})

		t.Run("list_"+sdlc.name, func(t *testing.T) {
			// List path: TopicsExcluding must include the topic.
			found := false
			for _, tp := range TopicsExcluding(nil) {
				if tp.Name == name {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("TopicsExcluding(nil) missing SDLC topic %q — list command would hide it", name)
			}
		})
	}
}
