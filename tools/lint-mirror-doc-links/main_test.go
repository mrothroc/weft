package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckMirrors(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("other/out-of-scope.md", "[ignored](missing.md)")
	write("internal/mcp/docs-extra/out-of-scope.md", "[prefix lookalike](missing.md)")
	write("docs/guide file.md", "# A heading with `code`\n## A heading with `code`\n<a id=\"explicit-anchor\"></a>\n")
	write("internal/mcp/docs/nested/topic.md", strings.Join([]string{
		"# Here",
		"[local](#here) and [source][Guide]",
		"[Guide]: <../../../../docs/guide file.md#a-heading-with-code-1>",
		"[explicit](../../../../docs/guide%20file.md#explicit-anchor)",
		"![image][missing-image]",
		"[missing-image]: absent.png",
		"[fragment](#absent)",
		"`[inline code](ignored.md)` and {{invoke \"task\" \"verb\" \"arg\" \"[value](ignored.md)\"}}",
		"~~~",
		"[fenced code](ignored.md)",
		"~~~",
	}, "\n"))
	write("internal/plugin/bundled/staged/weft-local/docs/topic.md",
		"[missing source](../../../../../../docs/missing.md) and [external](https://example.org/no-check)\n")

	var output strings.Builder
	if status := run(root, &output); status != 1 {
		t.Fatalf("run exited %d, want 1\n%s", status, &output)
	}
	for _, want := range []string{
		"internal/mcp/docs/nested/topic.md:5: absent.png",
		"internal/mcp/docs/nested/topic.md:7: #absent",
		"internal/plugin/bundled/staged/weft-local/docs/topic.md:1: ../../../../../../docs/missing.md",
	} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("missing diagnostic %q in %s", want, &output)
		}
	}
	if got := strings.Count(output.String(), "\n"); got != 3 {
		t.Errorf("got %d diagnostics, want 3\n%s", got, &output)
	}
}

func TestUnevaluableMirrorWinsOverFindings(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "internal/mcp/docs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "topic.md"), []byte("[missing](absent.md)"), 0o600); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	if status := run(root, &output); status != 2 {
		t.Fatalf("run exited %d, want 2\n%s", status, &output)
	}
	if !strings.Contains(output.String(), "internal/plugin/bundled/staged/weft-local/docs") {
		t.Fatalf("diagnostic does not identify the unavailable mirror: %s", &output)
	}
}
