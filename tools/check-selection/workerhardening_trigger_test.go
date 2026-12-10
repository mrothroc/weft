//go:build darwin || linux

package checkselection

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	workerHardeningPackage = "wefthq.dev/weft/test/e2e/capstones/workerhardening"
	workerHardeningDir     = "test/e2e/capstones/workerhardening"
	repositoryImportPrefix = "wefthq.dev/weft/"
)

// The capstone compiles one companion test binary per package in this table.
var companionBuild = regexp.MustCompile(`\{(source|filepath\.Join\(source, "core"\)), "\./([^"]+)", "[a-z]+\.test"`)

// The worker-hardening capstone runs only in check-full and when a package it
// exercises changes. Those packages are the capstone itself, each package it
// compiles a companion binary from, and every repository package that the
// capstone's files or the companions' worker_hardening_*_test.go files import
// directly. A new import or companion must land in the registry with it.
func TestWorkerHardeningTriggerMatchesImports(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	derived := map[string]bool{workerHardeningDir: true}
	files := goFiles(t, filepath.Join(root, workerHardeningDir), "*.go")
	build, err := os.ReadFile(filepath.Join(root, workerHardeningDir, "companion_build_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	companions := companionBuild.FindAllStringSubmatch(string(build), -1)
	if len(companions) == 0 {
		t.Fatal("found no companion binaries in the capstone's build table")
	}
	for _, match := range companions {
		dir := match[2]
		if match[1] != "source" {
			dir = "core/" + dir
		}
		derived[dir] = true
		companion := goFiles(t, filepath.Join(root, dir), "worker_hardening_*_test.go")
		if len(companion) == 0 {
			t.Fatalf("companion package %s has no worker_hardening_*_test.go file", dir)
		}
		files = append(files, companion...)
	}
	for _, file := range files {
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range parsed.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			if dir, ok := strings.CutPrefix(path, repositoryImportPrefix); ok {
				derived[dir] = true
			}
		}
	}
	want := make([]string, 0, len(derived))
	for dir := range derived {
		want = append(want, dir)
	}
	slices.Sort(want)

	got := registeredPackageDirs(t, root)
	if !slices.Equal(got, want) {
		listing, _ := json.MarshalIndent(want, "    ", "  ")
		t.Fatalf("%s package_dirs in suites.json drifted from the capstone's imports\ngot:  %v\nwant: %s", workerHardeningPackage, got, listing)
	}
}

func goFiles(t *testing.T, dir, pattern string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, pattern))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func registeredPackageDirs(t *testing.T, root string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "tools", "check-selection", "suites.json"))
	if err != nil {
		t.Fatal(err)
	}
	var entries []struct {
		Name        string   `json:"name"`
		Kind        string   `json:"kind"`
		PackageDirs []string `json:"package_dirs"`
	}
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name == workerHardeningPackage && entry.Kind == "package" {
			return slices.Sorted(slices.Values(entry.PackageDirs))
		}
	}
	t.Fatalf("suites.json registers no %s package suite", workerHardeningPackage)
	return nil
}
