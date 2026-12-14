package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestM0CoverageOneDefinitionOneLine(t *testing.T) {
	root := t.TempDir()
	const native = "internal/daemon/escalation/"
	const provider = "plugins/weft-local/internal/storage/sqlite/"
	const output = "m0_coverage_sites_generated.go"
	write := func(name, data string) {
		t.Helper()
		file := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	write(native+"testdata/m0-source-inputs.txt", native+"\n"+provider+"\n")
	const reviewed = native + "testdata/m0-source-reviewed.json"
	const records = `[
 {"Path":"internal/daemon/escalation/source.go","Symbol":"other","Platform":"source.go:","Class":"E29","ProofRevision":"native-m0-session-artifact-v1"},
 {"Path":"internal/daemon/escalation/source.go","Symbol":"m0NativeCoverage","Digest":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","Platform":"source.go:","Class":"E29","ProofRevision":"native-m0-session-artifact-v1"},
 {"Path":"plugins/weft-local/internal/storage/sqlite/source.go","Symbol":"m0ProviderCoverage","Platform":"source.go:","Class":"E29","ProofRevision":"provider-m0-existing-session-v1"}
]`
	write(reviewed, records)
	write(provider+"source.go", "package sqlite\nfunc m0ProviderCoverage() {}\n")
	renderBody := func(body string) ([]string, string) {
		t.Helper()
		write(native+"source.go", "package escalation\nfunc other() {}\nfunc m0NativeCoverage() int { "+body+" }\n")
		if err := generate(root); err != nil {
			t.Fatal(err)
		}
		if read(reviewed) != records {
			t.Fatal("generation rewrote review")
		}
		return strings.Split(read(native+output), "\n"), read(provider + output)
	}
	before, p := renderBody("return 1")
	after, q := renderBody("return 2")
	if p != q || len(before) != len(after) {
		t.Fatal("provider or native line count changed")
	}
	changes := 0
	for i, line := range before {
		if line == after[i] {
			continue
		}
		changes++
		const field = `DefinitionDigest: "`
		left, old, found := strings.Cut(line, field)
		right, next, _ := strings.Cut(after[i], field)
		if !found || !strings.Contains(left, `Symbol: "m0NativeCoverage"`) || left != right || len(old) < 65 || len(next) < 65 || old[64:] != next[64:] {
			t.Fatalf("unexpected changed line %d: %s", i+1, line)
		}
	}
	if changes != 1 {
		t.Fatalf("changed %d lines, want exactly one", changes)
	}
}
