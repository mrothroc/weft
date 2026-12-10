package docregions

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// TestGeneratorRunConfinedToRepositoryWorkspace pins that a generator run for a
// repository nested inside a foreign go.work workspace resolves the repository's
// own module. Without an explicit GOWORK the go tool walks upward from the
// generator's working directory and adopts the enclosing workspace, so module
// resolution escapes the repository docregions was asked to verify.
func TestGeneratorRunConfinedToRepositoryWorkspace(t *testing.T) {
	outer := t.TempDir()
	// A real workspace module makes the enclosing go.work loadable, so the go
	// tool adopts it rather than failing on a malformed file.
	writeFile(t, outer, "go.work", "go 1.27.0\n\nuse ./mods/outermod\n", 0o644)
	writeFile(t, outer, "mods/outermod/go.mod", "module example.com/outermod\n\ngo 1.27.0\n", 0o644)

	root := filepath.Join(outer, "inner")
	writeFile(t, root, "go.mod", "module example.com/inner\n\ngo 1.27.0\n", 0o644)
	writeFile(t, root, "tools/gen/main.go", "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"BODY\") }\n", 0o644)

	gen := generator{
		ID:      "body",
		Command: []string{"go", "run", "./tools/gen"},
		Target:  "docs/doc.md",
		Timeout: 30 * time.Second,
	}
	doc := &document{Path: "docs/doc.md", Newline: "\n"}
	output, finding := runGenerator(context.Background(), root, gen, doc)
	if finding != nil {
		t.Fatalf("generator run escaped the repository workspace: %+v", finding)
	}
	if string(output) != "BODY\n" {
		t.Fatalf("generator output = %q, want %q", output, "BODY\n")
	}
}
