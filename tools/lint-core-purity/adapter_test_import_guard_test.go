package main

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/tools/internal/lintwalk"
)

// Scan every Go file (tests, inactive build tags and testdata included) in the
// supplied module. The adapter may import its own helper, but production files
// may never import test fixtures. Nested modules, vendor and hidden trees are
// separate corpora. This follows the existing WalkDir/ImportsOnly guard pattern;
// there is no consumer allowlist or package list to maintain.
func scanRootModuleAdapterTestImports(corpus fs.FS) ([]string, error) {
	if _, err := fs.Stat(corpus, "go.mod"); err != nil {
		return nil, err
	}
	var problems []string
	files := 0
	err := fs.WalkDir(corpus, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name != "." {
				if lintwalk.SkipDir(d.Name()) && d.Name() != "testdata" {
					return fs.SkipDir
				}
				if _, err := fs.Stat(corpus, path.Join(name, "go.mod")); err == nil {
					return fs.SkipDir
				} else if !os.IsNotExist(err) {
					return err
				}
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") {
			return nil
		}
		files++
		fset := token.NewFileSet()
		source, err := fs.ReadFile(corpus, name)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(fset, name, source, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			relative := name
			if (imported == "wefthq.dev/weft/internal/executor/codex/codextest" || strings.HasPrefix(imported, "wefthq.dev/weft/internal/executor/codex/codextest/")) && !strings.HasPrefix(name, "internal/executor/codex/") {
				problems = append(problems, fmt.Sprintf("%s:%d: adapter test dependency: %s", relative, fset.Position(spec.Pos()).Line, imported))
			}
			if (imported == "wefthq.dev/weft/core/testutil" || strings.HasPrefix(imported, "wefthq.dev/weft/core/testutil/") || imported == "wefthq.dev/weft/internal/testutil/nativecapture" || imported == "wefthq.dev/weft/internal/testutil/pooltest") && !strings.HasSuffix(name, "_test.go") && !strings.Contains(filepath.ToSlash(relative), "testutil/") {
				problems = append(problems, fmt.Sprintf("%s: production imports test fixture", relative))
			}
		}
		return nil
	})
	if err == nil && files == 0 {
		return nil, fmt.Errorf("empty root-module Go corpus")
	}
	return problems, err
}

func TestRootModuleHasNoAdapterTestImports(t *testing.T) {
	for _, module := range []string{"../..", "../../core"} {
		t.Run(module, func(t *testing.T) { checkRootModuleHasNoAdapterTestImports(t, os.DirFS(module)) })
	}
}

func checkRootModuleHasNoAdapterTestImports(t *testing.T, corpus fs.FS) {
	t.Helper()
	problems, err := scanRootModuleAdapterTestImports(corpus)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

func TestAdapterTestImportWalkFindsUnlistedFiles(t *testing.T) {
	root := t.TempDir()
	writeTempGoFile(t, root, "newconsumer/deeper/observer_test.go", "package observer\nimport _ `wefthq.dev/weft/internal/executor/codex/codextest`\n")
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module fixture.invalid/root\n"), 0600); err != nil {
		t.Fatal(err)
	}
	problems, err := scanRootModuleAdapterTestImports(os.DirFS(root))
	if err != nil || len(problems) != 1 || !strings.Contains(problems[0], "newconsumer/deeper/observer_test.go") {
		t.Fatalf("unlisted test import escaped: %v %v", problems, err)
	}
	// Nested modules and the owning adapter's own test helper remain permitted.
	writeTempGoFile(t, root, "nested/other.go", "package other\nimport _ `wefthq.dev/weft/internal/executor/codex/codextest`\n")
	if err := os.WriteFile(filepath.Join(root, "nested/go.mod"), []byte("module fixture.invalid/nested\n"), 0600); err != nil {
		t.Fatal(err)
	}
	writeTempGoFile(t, root, "internal/executor/codex/own_test.go", "package adapter\nimport _ `wefthq.dev/weft/internal/executor/codex/codextest`\n")
	problems, err = scanRootModuleAdapterTestImports(os.DirFS(root))
	if err != nil || len(problems) != 1 {
		t.Fatalf("module/adapter exclusion changed: %v %v", problems, err)
	}
	// Removing the dependency, not merely renaming a file, is the positive control.
	writeTempGoFile(t, root, "newconsumer/deeper/observer_test.go", "package observer\nimport \"testing\"\n")
	problems, err = scanRootModuleAdapterTestImports(os.DirFS(root))
	if err != nil || len(problems) != 0 {
		t.Fatalf("neutral import refused: %v %v", problems, err)
	}
	// Each module is its own corpus. Production fixture imports must be found
	// in both, while tests and test-support packages remain permitted.
	for _, module := range []string{".", "core"} {
		t.Run(module, func(t *testing.T) {
			moduleRoot := filepath.Join(root, module)
			if err := os.MkdirAll(moduleRoot, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(moduleRoot, "go.mod"), []byte("module fixture.invalid/consumer\n"), 0600); err != nil {
				t.Fatal(err)
			}
			dependency := "package consumer\nimport _ `wefthq.dev/weft/core/testutil/workspacerecordfake`\n"
			writeTempGoFile(t, moduleRoot, "shipped/consumer.go", dependency)
			writeTempGoFile(t, moduleRoot, "internal/executor/codex/production.go", dependency)
			writeTempGoFile(t, moduleRoot, "shipped/consumer_test.go", dependency)
			writeTempGoFile(t, moduleRoot, "internal/testutil/fixture.go", dependency)
			problems, err := scanRootModuleAdapterTestImports(os.DirFS(moduleRoot))
			if err != nil || len(problems) != 2 || !strings.Contains(strings.Join(problems, "\n"), "shipped/consumer.go: production imports test fixture") || !strings.Contains(strings.Join(problems, "\n"), "internal/executor/codex/production.go: production imports test fixture") {
				t.Fatalf("production decorator import escaped: %v %v", problems, err)
			}
			for _, problem := range problems {
				t.Logf("mutation guard red: %s", problem)
			}
			writeTempGoFile(t, moduleRoot, "shipped/consumer.go", "package consumer\n")
			writeTempGoFile(t, moduleRoot, "internal/executor/codex/production.go", "package consumer\n")
			problems, err = scanRootModuleAdapterTestImports(os.DirFS(moduleRoot))
			if err != nil || len(problems) != 0 {
				t.Fatalf("removed production import still refused: %v %v", problems, err)
			}
			t.Log("mutation removed: guard green; test and testutil imports allowed")
		})
	}
}
