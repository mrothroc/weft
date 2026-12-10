package e2eutil

import (
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

var fixtureRuntimeNames = []string{"PATH", "TMPDIR", "LANG", "LC_ALL", "TERM"}
var workerFixtureNames = []string{"E2E_ENGINE_EXEC_LOG", "E2E_ENGINE_SLEEP_SECS", "E2E_ENGINE_BARRIER", "E2E_ENGINE_WORKTREE_MARKER"}

// WorkerFixtureEnvConfig opts declared fixture launchers into the controls
// used by the local worker and concurrency harnesses.
func WorkerFixtureEnvConfig(t testing.TB, config string) string {
	t.Helper()
	return WithFixtureExecutorEnv(t, config, workerFixtureNames...)
}

// WithFixtureExecutorEnv adds named test controls to explicit executor entries
// while leaving the rest of the fixture's config intact.
func WithFixtureExecutorEnv(t testing.TB, config string, names ...string) string {
	t.Helper()
	var document yaml.Node
	if err := yaml.Unmarshal([]byte(config), &document); err != nil {
		t.Fatal(err)
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		t.Fatal("fixture requires a daemon config mapping")
	}
	root := document.Content[0]
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value != "executors" {
			continue
		}
		for _, entry := range root.Content[i+1].Content {
			allowlist := slices.Clone(fixtureRuntimeNames)
			var sequence *yaml.Node
			for j := 0; j < len(entry.Content); j += 2 {
				if entry.Content[j].Value == "env_allowlist" {
					sequence = entry.Content[j+1]
					if err := sequence.Decode(&allowlist); err != nil {
						t.Fatal(err)
					}
					break
				}
			}
			if sequence == nil {
				sequence = &yaml.Node{}
				entry.Content = append(entry.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "env_allowlist"}, sequence)
			}
			for _, name := range names {
				if !slices.Contains(allowlist, name) {
					allowlist = append(allowlist, name)
				}
			}
			if err := sequence.Encode(allowlist); err != nil {
				t.Fatal(err)
			}
		}
	}
	out, err := yaml.Marshal(&document)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
