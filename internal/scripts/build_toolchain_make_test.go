package scripts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func toolchainMakeFixture(t *testing.T) *toolchainFixture {
	t.Helper()
	f := newToolchainFixture(t)
	data, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	toolchainWrite(t, filepath.Join(f.root, "Makefile"), string(data))
	toolchainWrite(t, filepath.Join(f.root, "internal/scripts/development-go-build"), "#!/bin/sh\nshift\nexec go build \"$@\"\n")
	return f
}

func TestBuildToolchainMake(t *testing.T) {
	for _, goal := range []string{"build", "stage-bundled-binary"} {
		for _, version := range []string{"go1.25.4", "go1.27.3"} {
			t.Run(goal+"/"+version, func(t *testing.T) {
				f := toolchainMakeFixture(t)
				rc, out := f.command(t, []string{"FAKE_BUILD=" + version}, "make", "-j", "2", goal, "VERSION=0.0.0-dev")
				_, err := os.Stat(filepath.Join(f.root, "compiled"))
				if version == "go1.25.4" {
					toolchainWant(t, rc, out, 2, "unsupported build Go")
					if !os.IsNotExist(err) {
						t.Fatal("compiler ran before refusal")
					}
				} else {
					toolchainWant(t, rc, out, 0, "OK")
					if err != nil {
						t.Fatalf("positive control never compiled: %v", err)
					}
				}
			})
		}
	}
	for _, goal := range []string{"check", "check-full"} {
		t.Run(goal+"_preflight", func(t *testing.T) {
			f := toolchainMakeFixture(t)
			rc, out := f.command(t, []string{"FAKE_BUILD=go1.25.4"}, "make", goal, "VERSION=0.0.0-dev")
			toolchainWant(t, rc, out, 2, "unsupported build Go")
			if strings.Contains(out, "check-cpu-budget") || strings.Contains(out, goal+"-impl") {
				t.Fatalf("%s continued past refused unlocked preflight", goal)
			}
		})
	}
}

func TestBuildToolchainEffectiveOrderingMutation(t *testing.T) {
	f := toolchainMakeFixture(t)
	path := filepath.Join(f.root, "Makefile")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	edge := "build stage-bundled-binary: | check-supported-build-toolchain"
	if strings.Count(string(data), edge) != 1 {
		t.Fatal("effective support dependency rule not found exactly once")
	}
	// Remove BOTH edges: build depends on the staged plugin, so deleting just
	// build's own edge would leave an effective guard and prove nothing.
	mutant := strings.Replace(string(data), edge, "# support ordering removed by test", 1)
	toolchainWrite(t, path, mutant)
	rc, out := f.command(t, []string{"FAKE_BUILD=go1.25.4"}, "make", "-j", "2", "build", "VERSION=0.0.0-dev")
	toolchainWant(t, rc, out, 0)
	if _, err := os.Stat(filepath.Join(f.root, "compiled")); err != nil {
		t.Fatal("ordering mutant did not reach the compiler")
	}
	t.Log("MUTATION: unsupported build became green and compiled after BOTH support edges were removed")
	toolchainWrite(t, path, string(data))
	if err := os.Remove(filepath.Join(f.root, "compiled")); err != nil {
		t.Fatal(err)
	}
	rc, out = f.command(t, []string{"FAKE_BUILD=go1.25.4"}, "make", "-j", "2", "build", "VERSION=0.0.0-dev")
	toolchainWant(t, rc, out, 2, "unsupported build Go")
	if _, err := os.Stat(filepath.Join(f.root, "compiled")); !os.IsNotExist(err) {
		t.Fatal("restored boundary allowed compilation")
	}
}
