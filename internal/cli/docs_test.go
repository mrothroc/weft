package cli

import (
	"strings"
	"testing"

	"wefthq.dev/weft/internal/mcp/docs"
)

// TestDocsGet_ServesPluginBundleTopic proves the CLI docs get path resolves a
// plugin-provided bundle.docs topic (release-planning) — which returned
// not-found before the manifest-only plugin-docs scan was wired in. It exercises
// ensurePluginDocsRegistered() -> app.RegisterDiscoveredPluginDocs() ->
// docs.GetExcluding end-to-end against the repo's bundled weft-local plugin.
func TestDocsGet_ServesPluginBundleTopic(t *testing.T) {
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())

	const topic = "release-planning"

	if err := docsGetCmd.Flags().Set("topic", topic); err != nil {
		t.Fatalf("setting --topic: %v", err)
	}
	t.Cleanup(func() { _ = docsGetCmd.Flags().Set("topic", "") })

	var runErr error
	out := captureStdout(t, func() {
		runErr = docsGetCmd.RunE(docsGetCmd, nil)
	})
	if runErr != nil {
		t.Fatalf("docs get --topic %s returned error: %v", topic, runErr)
	}
	if strings.TrimSpace(out) == "" {
		t.Fatalf("docs get --topic %s served an empty body; plugin bundle.docs topic not resolved", topic)
	}
	// The served body is release-planning's markdown, not a core topic.
	if !strings.Contains(out, "Release Planning") {
		t.Fatalf("docs get --topic %s body did not contain expected heading; got:\n%s", topic, out)
	}
}

// TestDocsList_IncludesPluginBundleTopic asserts the CLI docs list surfaces a
// plugin bundle.docs topic exactly once — proving both that plugin topics are
// registered on the CLI path and that duplicate registrations (the installed
// cloud plugin and the bundled weft-local plugin can both declare the shared
// sdlc-contract planning topics) are collapsed by dedupeTopicsByName.
func TestDocsList_IncludesPluginBundleTopic(t *testing.T) {
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())

	const topic = "release-planning"

	var runErr error
	out := captureStdout(t, func() {
		runErr = docsListCmd.RunE(docsListCmd, nil)
	})
	if runErr != nil {
		t.Fatalf("docs list returned error: %v", runErr)
	}

	count := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), topic+" ") ||
			strings.TrimSpace(line) == topic {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("docs list showed topic %q %d times, want exactly 1; output:\n%s", topic, count, out)
	}
}

// TestDedupeTopicsByName keeps the first occurrence per name so the listed row
// matches docs.GetExcluding's first-match resolution.
func TestDedupeTopicsByName(t *testing.T) {
	in := []docs.Topic{
		{Name: "a", Description: "first-a"},
		{Name: "b", Description: "b"},
		{Name: "a", Description: "second-a"},
		{Name: "c", Description: "c"},
		{Name: "b", Description: "second-b"},
	}
	got := dedupeTopicsByName(in)
	want := []docs.Topic{
		{Name: "a", Description: "first-a"},
		{Name: "b", Description: "b"},
		{Name: "c", Description: "c"},
	}
	if len(got) != len(want) {
		t.Fatalf("dedupeTopicsByName len = %d, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("dedupeTopicsByName[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestDocsGet_AdhocResultBranchGuidance(t *testing.T) {
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Chdir(t.TempDir())
	for _, topic := range []string{"executor-adapters", "multi-executor"} {
		t.Run(topic, func(t *testing.T) {
			var runErr error
			out := captureStdout(t, func() {
				runErr = docsGetCmd.RunE(docsGetCmd, []string{topic})
			})
			if runErr != nil {
				t.Fatalf("get served topic: %v", runErr)
			}
			body := strings.Join(strings.Fields(out), " ")
			for _, want := range []string{
				"After integrating a completed ad hoc result, use `weft workspace result-branch` to preview removal and then pass `--remove` with the displayed tip and target OIDs.",
				"A `retention=\"cleanup-ready\"` line reports the disposition recorded before workspace cleanup and can still appear after the worktree has already been removed.",
				"refs/tags/weft-integrated/",
				"--integration-target",
			} {
				if !strings.Contains(body, want) {
					t.Errorf("missing served guidance: %s", want)
				}
			}
		})
	}
}
