package cliartifact

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"wefthq.dev/weft/internal/testutil/e2ehost"
)

func TestArtifactCacheKeys(t *testing.T) {
	first := artifactKey("./cmd/weft", []string{"build"}, map[string][]byte{"a.go": []byte("one"), "b.go": []byte("two")}, nil)
	same := artifactKey("./cmd/weft", []string{"build"}, map[string][]byte{"b.go": []byte("two"), "a.go": []byte("one")}, nil)
	if first != same {
		t.Fatal("overlay map order changed artifact identity")
	}
	for _, other := range []string{
		artifactKey("./cmd/other", []string{"build"}, map[string][]byte{"a.go": []byte("one"), "b.go": []byte("two")}, nil),
		artifactKey("./cmd/weft", []string{"build", "-race"}, map[string][]byte{"a.go": []byte("one"), "b.go": []byte("two")}, nil),
		artifactKey("./cmd/weft", []string{"build"}, map[string][]byte{"a.go": []byte("changed"), "b.go": []byte("two")}, nil),
	} {
		if other == first {
			t.Fatal("different source/flags shared artifact key")
		}
	}
}
func TestArtifactFailuresReachEveryCaller(t *testing.T) {
	const target = "./cmd/weft"
	flags := []string{"build", "-invalid-artifact-control"}
	key := artifactKey(target, flags, nil, nil)
	artifacts.Lock()
	before := artifacts.builds[key]
	artifacts.Unlock()
	var wg sync.WaitGroup
	errors := make(chan error, 2)
	for n := 0; n < 2; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			path, err := buildArtifact(t.Context(), target, flags, nil, nil)
			if path != "" {
				t.Error("failed compile published an artifact")
			}
			errors <- err
		}()
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		if err == nil {
			t.Fatal("compile failure was cached as success")
		}
	}
	artifacts.Lock()
	defer artifacts.Unlock()
	if artifacts.paths[key] != "" || artifacts.builds[key] != before+2 {
		t.Fatal("failure did not reach every dependent caller")
	}
}
func TestStorageCacheEligibility(t *testing.T) {
	for _, name := range []string{"help-and-read-leave-directory-empty", "missing-tasks-list", "existing-empty", "explicit-typo-write", "version", "cold-cache"} {
		if storageCacheEligible("TestStorageReadCLI/execute/" + name) {
			t.Fatalf("cold/no-write control opted in: %s", name)
		}
	}
	if !storageCacheEligible("TestStorageReadCLI/execute/initialized-store-selection") {
		t.Fatal("eligible cache not shared")
	}
}

func TestArtifactSuccessfulBuildShared(t *testing.T) {
	var wg sync.WaitGroup
	paths := make(chan string, 2)
	for n := 0; n < 2; n++ {
		wg.Add(1)
		go func() { defer wg.Done(); paths <- sharedHost(t) }()
	}
	wg.Wait()
	close(paths)
	first := ""
	for path := range paths {
		if err := e2ehost.VerifyBinary(path); err != nil {
			t.Fatal(err)
		}
		if first == "" {
			first = path
		}
		if path != first {
			t.Fatal("identical artifact compiled into two outputs")
		}
	}
	key := artifactKey("./cmd/weft", []string{"build"}, nil, nil)
	artifacts.Lock()
	defer artifacts.Unlock()
	if artifacts.builds[key] != 1 {
		t.Fatalf("identical build count=%d", artifacts.builds[key])
	}
}

func TestArtifactOverlayBuildReuse(t *testing.T) {
	const target = "./internal/cli/testdata/disabled_remote_plugin"
	const source = "internal/cli/testdata/disabled_remote_plugin/main.go"
	marker := t.TempDir()
	build := func(value string) string {
		t.Helper()
		overlay := map[string][]byte{
			source: []byte(fmt.Sprintf("package main\nfunc main() { println(%q) }\n", marker+value)),
		}
		return SharedArtifact(t, target, []string{"build"}, overlay, nil)
	}
	assertBuilds := func(want int64) {
		t.Helper()
		if got := proofMetrics.compiles.Load(); got != want {
			t.Fatalf("compiler invocations = %d, want %d", got, want)
		}
	}
	assertOutput := func(path, value string) {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), path).CombinedOutput()
		if err != nil || string(out) != marker+value+"\n" {
			t.Fatalf("run overlay artifact: output %q, error %v, want %q", out, err, marker+value+"\n")
		}
	}

	before := proofMetrics.compiles.Load()
	first := build("first")
	assertBuilds(before + 1)
	repeated := build("first")
	assertBuilds(before + 1)
	if repeated != first {
		t.Fatalf("identical overlay returned artifact %q, want %q", repeated, first)
	}
	changed := build("changed")
	assertBuilds(before + 2)
	if changed == first {
		t.Fatalf("changed overlay reused artifact %q", first)
	}
	assertOutput(first, "first")
	assertOutput(changed, "changed")
}

func TestArtifactIdleChild(t *testing.T) {
	if os.Getenv("WEFT_TEST_IDLE_ARTIFACT_CHILD") == "1" {
		os.Exit(0)
	}
}
func TestArtifactIdleChildDoesNotNeedCheckout(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, "-test.run=^TestArtifactIdleChild$")
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "WEFT_TEST_IDLE_ARTIFACT_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("idle child inspected a checkout: %v\n%s", err, out)
	}
}

func TestArtifactRelativeCommandDirectory(t *testing.T) {
	output := filepath.Join(t.TempDir(), "weft")
	command := OwnedGoCommand(t, t.Context(), "build", "-o", output, "./cmd/weft")
	command.Dir = "../../.."
	if out, err := runSharedCompile(t.Context(), command); err != nil {
		t.Fatalf("relative compiler directory changed target: %v\n%s", err, out)
	}
	if _, err := os.Stat(output); err != nil {
		t.Fatal(err)
	}
}

func TestRunFixtureCompileCommands(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		command *exec.Cmd
	}{
		{"already-built-test-binary", exec.CommandContext(t.Context(), self, "-test.list=^$")},
		{"go-version", exec.CommandContext(t.Context(), "go", "version")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runFixtureCompile(tc.command)
			if err == nil {
				t.Fatalf("non-compile command was accepted: %s: %s", tc.command, out)
			}
			if !strings.Contains(err.Error(), filepath.Base(tc.command.Path)) {
				t.Fatalf("refusal did not name command %s: %v", tc.command, err)
			}
			if tc.command.Process != nil || tc.command.ProcessState != nil {
				t.Fatalf("refused command was executed: %s", tc.command)
			}
		})
	}
	for _, args := range [][]string{
		{"go", "test", "-c", "./internal/cli"},
		{"go", "build", "./cmd/weft"},
		{"go", "test", "-count=1", "./plugins/weft-local/testdata/execution-credential"},
	} {
		command := &exec.Cmd{Path: args[0], Args: args}
		if !isFixtureCompileCommand(command) {
			t.Fatalf("Go compile command shape refused: %v", args)
		}
		if command.Process != nil {
			t.Fatalf("shape check executed command: %v", args)
		}
	}

}

func TestSharedCompileOutputNameParity(t *testing.T) {
	directory := t.TempDir()
	for _, name := range []string{"weft", "weft.exe", "fixture.test", "fixture with spaces"} {
		t.Run(name, func(t *testing.T) {
			want := filepath.Join(directory, name)
			if got := sharedCompileOutputPath(directory, name); got != want {
				t.Fatalf("explicit relative -o name changed: got %q, want %q", got, want)
			}
			if got := sharedCompileOutputPath(directory, want); got != want {
				t.Fatalf("explicit absolute -o name changed: got %q, want %q", got, want)
			}
		})
	}
}
