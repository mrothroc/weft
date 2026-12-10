package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/storepaths"
)

func TestMergedCoverageRenders(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.out")
	b := filepath.Join(dir, "b.out")
	out := filepath.Join(dir, "coverage.out")
	// Use real source paths so go tool cover validates both profile sets.
	src := filepath.Join(dir, "fixture.go")
	if err := os.WriteFile(src, []byte("package fixture\nfunc A() {}\nfunc B() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{a: "mode: set\n" + src + ":2.10,2.11 1 1\n", b: "mode: set\n" + src + ":3.10,3.11 1 0\n"} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := mergeProfiles(out, []string{a, b}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), "mode:") != 1 || !strings.Contains(string(data), ":3.10") {
		t.Fatal("lost profile records")
	}
	cmd := exec.Command("go", "tool", "cover", "-html="+out, "-o", filepath.Join(dir, "coverage.html"))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("render: %v\n%s", err, output)
	}
	if err := os.WriteFile(b, []byte("mode: atomic\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := mergeProfiles(out, []string{a, b}); err == nil {
		t.Fatal("accepted mixed coverage modes")
	}
}

func TestCoverageRefusesMissingProfileOrProtectedOutput(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "profile.out")
	protected := filepath.Join(dir, "sdlc.db")
	writeFixture(t, dir, "sdlc.db", "retain")
	if err := mergeProfiles(protected, []string{input}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing profile must remain an error: %v", err)
	}
	writeFixture(t, dir, "profile.out", "mode: set\n")
	for _, path := range []string{protected, filepath.Join(dir, "alias.out"), filepath.Join(dir, "hard.out")} {
		switch filepath.Base(path) {
		case "alias.out":
			if err := os.Symlink(protected, path); err != nil {
				t.Fatal(err)
			}
		case "hard.out":
			if err := os.Link(protected, path); err != nil {
				t.Fatal(err)
			}
		}
		if err := mergeProfiles(path, []string{input}); !errors.Is(err, storepaths.ErrProtectedDestination) {
			t.Fatalf("coverage accepted protected output %s: %v", path, err)
		}
	}
	if data, err := os.ReadFile(protected); err != nil || string(data) != "retain" {
		t.Fatalf("protected output changed: %q %v", data, err)
	}
}
