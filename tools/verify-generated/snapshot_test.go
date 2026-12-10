package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDifferences(t *testing.T) {
	a := map[string]fileState{"a": {Data: []byte("x"), Mode: 0644}, "empty": {Mode: 0644}}
	b := map[string]fileState{"a": {Data: []byte("x"), Mode: 0755}}
	if got := differences(a, b); len(got) != 2 {
		t.Fatalf("presence/mode comparison lost differences: %v", got)
	}
}
func TestGenerationFailurePreservesSource(t *testing.T) {
	root := fixture(t)
	write(t, root, "Makefile", "generate:\n\tprintf damaged > artifact.txt\n\texit 7\n")
	before := read(t, root, "artifact.txt")
	rc, out := check(t, root, []string{"artifact.txt"}, options{})
	if rc != 2 || !strings.Contains(out, "could not evaluate generation") {
		t.Fatalf("could-not-evaluate status was misclassified: rc=%d output=%s", rc, out)
	}
	if !bytes.Equal(before, read(t, root, "artifact.txt")) {
		t.Fatal("original working bytes were overwritten")
	}
}
func TestPrivateIndexMembership(t *testing.T) {
	root := fixture(t)
	write(t, root, "staged.md", "staged\n")
	gitTest(t, root, "add", "staged.md")
	write(t, root, "untracked.md", "untracked\n")
	write(t, root, "Makefile", "generate:\n\tgit ls-files --cached '*.md' > artifact.txt\n")
	rc, out := check(t, root, []string{"artifact.txt"}, options{runner: func(ctx context.Context, copyRoot string, env []string) ([]byte, error) {
		if copyRoot == root {
			t.Error("generation cwd was original tree")
		}
		cmd := exec.CommandContext(ctx, "git", "ls-files", "--cached", "*.md")
		cmd.Dir = copyRoot
		cmd.Env = env
		b, err := cmd.Output()
		if err != nil {
			return b, err
		}
		if string(b) != "staged.md\n" {
			t.Errorf("private index membership changed: %s", b)
		}
		return generate(ctx, copyRoot, env)
	}})
	if rc != 1 {
		t.Fatalf("staged Markdown discovery failed: rc=%d %s", rc, out)
	}
}
func TestSourceConsistency(t *testing.T) {
	root := fixture(t)
	rc, out := check(t, root, []string{"artifact.txt"}, options{runner: func(ctx context.Context, copyRoot string, env []string) ([]byte, error) {
		write(t, root, "source.txt", "concurrent edit\n")
		return generate(ctx, copyRoot, env)
	}})
	if rc != 2 || !strings.Contains(out, "source changed") {
		t.Fatalf("concurrent input change was accepted: rc=%d output=%s", rc, out)
	}
	if string(read(t, root, "source.txt")) != "concurrent edit\n" {
		t.Fatal("concurrent operator edit was restored")
	}
}
func TestGeneratedPathContainment(t *testing.T) {
	root := fixture(t)
	outside := t.TempDir()
	write(t, outside, "victim.txt", "protected\n")
	if err := os.Remove(filepath.Join(root, "artifact.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "victim.txt"), filepath.Join(root, "artifact.txt")); err != nil {
		t.Fatal(err)
	}
	rc, out := check(t, root, []string{"artifact.txt"}, options{})
	if rc != 2 {
		t.Fatalf("unsafe generated path was accepted: rc=%d output=%s", rc, out)
	}
	if string(read(t, outside, "victim.txt")) != "protected\n" {
		t.Fatal("external path was overwritten")
	}
}
func TestOperationalIsolation(t *testing.T) {
	for _, arm := range []string{"missing", "not-repo", "commitless", "runner"} {
		t.Run(arm, func(t *testing.T) {
			root := t.TempDir()
			opts := options{}
			switch arm {
			case "missing":
				// The deploy gate's random job directory once contained "OK"; keep
				// one in the reported path so only the real success line counts.
				root = filepath.Join(root, "vmqjob-lOKSAz", "missing")
			case "commitless":
				gitTest(t, root, "init", "--template=", "-q")
			case "runner":
				root = fixture(t)
				opts.runner = func(context.Context, string, []string) ([]byte, error) {
					return nil, errors.New("forced generator failure")
				}
			}
			rc, out := check(t, root, []string{"artifact.txt"}, opts)
			if rc != 2 || !strings.Contains(out, "could not evaluate") || strings.Contains(out, "verify-generated: OK") {
				t.Fatalf("could-not-evaluate status was misclassified: rc=%d output=%s", rc, out)
			}
		})
	}
}
func TestTrimpathSurvivesEnvironmentReset(t *testing.T) {
	root := fixture(t)
	rc, out := check(t, root, []string{"artifact.txt"}, options{runner: func(ctx context.Context, copyRoot string, env []string) ([]byte, error) {
		var path string
		for _, v := range env {
			if strings.HasPrefix(v, "PATH=") {
				path = v
			}
		}
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "go env GOFLAGS")
		cmd.Dir = copyRoot
		cmd.Env = []string{path, "HOME=" + os.Getenv("HOME")}
		b, err := cmd.CombinedOutput()
		if err != nil {
			return b, err
		}
		if !strings.Contains(string(b), "-trimpath") {
			t.Errorf("trimpath lost after environment reset: %s", b)
		}
		return generate(ctx, copyRoot, env)
	}})
	if rc != 0 {
		t.Fatalf("flag-forwarding fixture failed: rc=%d %s", rc, out)
	}
}

func TestPrivateGitFailureIsolation(t *testing.T) {
	for _, arm := range []struct{ command, stage string }{{"update-index", "private index"}, {"ls-files", "HEAD enumeration"}} {
		t.Run(arm.stage, func(t *testing.T) {
			root := fixture(t)
			restore, err := failingGit(root, arm.command)
			if err != nil {
				t.Fatal(err)
			}
			defer restore()
			rc, out := check(t, root, []string{"artifact.txt"}, options{})
			if rc != 2 || !strings.Contains(out, "could not evaluate "+arm.stage) {
				t.Fatalf("private Git failure was misclassified: rc=%d output=%s", rc, out)
			}
		})
	}
}

func TestInterruptedGenerationPreservesSource(t *testing.T) {
	root := fixture(t)
	before := read(t, root, "artifact.txt")
	rc, out := check(t, root, []string{"artifact.txt"}, options{runner: func(_ context.Context, copyRoot string, _ []string) ([]byte, error) {
		if err := os.WriteFile(filepath.Join(copyRoot, "artifact.txt"), []byte("partial generation\n"), 0644); err != nil {
			return nil, err
		}
		return nil, context.Canceled
	}})
	if rc != 2 || !strings.Contains(out, "context canceled") {
		t.Fatalf("interrupted generation was misclassified: rc=%d output=%s", rc, out)
	}
	if !bytes.Equal(before, read(t, root, "artifact.txt")) {
		t.Fatal("original working bytes were overwritten")
	}
}

func TestGoShimResolvesRealGoBeforePrependingPATH(t *testing.T) {
	root := t.TempDir()
	realBin := filepath.Join(root, "real go bin")
	if err := os.MkdirAll(realBin, 0755); err != nil {
		t.Fatal(err)
	}
	realGo := filepath.Join(realBin, "go")
	counter := filepath.Join(root, "invocations.txt")
	fake := "#!/bin/sh\nprintf '%s|%s\\n' \"$*\" \"${GOFLAGS-}\" >> \"$TEST_GO_INVOCATIONS\"\nprintf 'go version fake-toolchain\\n'\n"
	if err := os.WriteFile(realGo, []byte(fake), 0755); err != nil {
		t.Fatal(err)
	}
	// The parent lookup sees only this fake; the generated child PATH sees the shim first.
	t.Setenv("PATH", realBin)
	t.Setenv("GOFLAGS", "")
	t.Setenv("TEST_GO_INVOCATIONS", counter)
	bin := filepath.Join(root, "shim")
	env, err := generationEnvironment(root, bin)
	if err != nil {
		t.Fatal(err)
	}
	var childPath string
	for _, entry := range env {
		if strings.HasPrefix(entry, "PATH=") {
			childPath = strings.TrimPrefix(entry, "PATH=")
		}
	}
	if childPath != bin+string(os.PathListSeparator)+realBin {
		t.Fatalf("shim must be first on PATH with fake real go as its only alternative: %q", childPath)
	}
	shim, err := os.ReadFile(filepath.Join(bin, "go"))
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(realGo) || !strings.Contains(string(shim), realGo) {
		t.Errorf("shim must bake the absolute real-go path: %s", shim)
	}
	for _, lookup := range []string{"command -v", "which", "exec go"} {
		if strings.Contains(string(shim), lookup) {
			t.Errorf("shim must not resolve go through PATH at run time: %q", lookup)
		}
	}
	// Ten seconds leaves shared-host load slack while bounding self-exec recursion.
	const bound = 10 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "exec go version")
	cmd.Env = env
	cmd.WaitDelay = 100 * time.Millisecond
	start := time.Now()
	output, err := cmd.CombinedOutput()
	elapsed := time.Since(start)
	if err != nil || ctx.Err() != nil || elapsed >= bound {
		t.Fatalf("shim recursion detected or invocation timed out: elapsed=%s error=%v context=%v output=%s", elapsed, err, ctx.Err(), output)
	}
	if string(output) != "go version fake-toolchain\n" {
		t.Fatalf("fake real go did not supply its version: %s", output)
	}
	invocations, err := os.ReadFile(counter)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(invocations), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("fake real go invocation count: got %d, want exactly 1: %s", len(lines), invocations)
	}
	args, flags, ok := strings.Cut(lines[0], "|")
	if !ok || args != "version" {
		t.Fatalf("fake real go received unexpected arguments: %s", invocations)
	}
	hasTrimpath := false
	for _, flag := range strings.Fields(flags) {
		if flag == "-trimpath" {
			hasTrimpath = true
		}
	}
	if !hasTrimpath {
		t.Fatalf("fake real go did not receive trimpath: %s", invocations)
	}
}
