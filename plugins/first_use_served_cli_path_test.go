package plugins

import (
	"strings"
	"testing"

	"wefthq.dev/weft/internal/mcp/docs"
)

// TestFirstUseServedTopicLeadsWithCLIPath renders the first-use topic exactly
// as `weft docs get --topic first-use` does (the CLI surface) and pins the
// served order the guide promises: a self-contained CLI walkthrough from
// `weft init` to a completed, verified task, with MCP registration and dispatch
// only in a later section. The source-only source-tree notice must not serve.
func TestFirstUseServedTopicLeadsWithCLIPath(t *testing.T) {
	served := servedTopic(t, "weft-local/docs/first-use.md", "first-use")
	for _, leaked := range []string{"Reading the repository source", "weft:source-only", "{{invoke"} {
		if strings.Contains(served, leaked) {
			t.Fatalf("served first-use topic leaks %q:\n%s", leaked, served)
		}
	}

	first := firstFencedBlock(served)
	if !strings.Contains(first, "weft init") {
		t.Fatalf("first command block does not lead with weft init:\n%s", first)
	}
	if !strings.Contains(first, "weft plugin list") {
		t.Fatalf("first command block does not include weft plugin list:\n%s", first)
	}

	completeAt := strings.Index(served, "weft tasks complete")
	installAt := strings.Index(served, "weft install")
	if completeAt < 0 {
		t.Fatalf("served first-use topic has no task completion step")
	}
	if installAt < 0 {
		t.Fatalf("served first-use topic has no MCP registration step")
	}
	if installAt < completeAt {
		t.Fatalf("MCP registration appears before the task completion step (install at %d, complete at %d)", installAt, completeAt)
	}
}

// TestSourceOnlyNoticesStrippedFromFirstUseFamily pins that the source-tree
// notice wrapping every guide that carries it never reaches the served body.
func TestSourceOnlyNoticesStrippedFromFirstUseFamily(t *testing.T) {
	for _, tc := range []struct{ path, topic string }{
		{"weft-local/docs/first-use.md", "first-use"},
		{"weft-local/docs/first-use-recipes.md", "first-use-recipes"},
		{"weft-local/docs/first-workflow.md", "first-workflow"},
	} {
		t.Run(tc.topic, func(t *testing.T) {
			raw, err := ReadBuiltinFile(tc.path)
			if err != nil {
				t.Fatalf("ReadBuiltinFile(%s): %v", tc.path, err)
			}
			// The notice must stay visible in the source file, fenced by the
			// source-only markers, even though it never serves.
			if !strings.Contains(string(raw), "<!-- weft:source-only -->") ||
				!strings.Contains(string(raw), "Reading the repository source") {
				t.Fatalf("%s source file lost the source-only notice fence", tc.topic)
			}
			served := servedTopic(t, tc.path, tc.topic)
			for _, leaked := range []string{"Reading the repository source", "weft:source-only"} {
				if strings.Contains(served, leaked) {
					t.Errorf("%s served topic leaks %q", tc.topic, leaked)
				}
			}
		})
	}
}

func servedTopic(t *testing.T, path, topic string) string {
	t.Helper()
	raw, err := ReadBuiltinFile(path)
	if err != nil {
		t.Fatalf("ReadBuiltinFile(%s): %v", path, err)
	}
	served, err := docs.Render(topic, string(raw), docs.CLI)
	if err != nil {
		t.Fatalf("Render(%s): %v", topic, err)
	}
	return served
}

// firstFencedBlock returns the body of the first triple-backtick block in body.
func firstFencedBlock(body string) string {
	_, rest, ok := strings.Cut(body, "```")
	if !ok {
		return ""
	}
	block, _, ok := strings.Cut(rest, "```")
	if !ok {
		return ""
	}
	return block
}
