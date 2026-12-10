package executor

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/gitcompat"
	"wefthq.dev/weft/core/testutil/gitfake"
	"wefthq.dev/weft/core/testutil/gitfixture"
)

func TestRunDiscardGitUsesLocalOnlyEnv(t *testing.T) {
	root := t.TempDir()
	probeEnv := filepath.Join(root, "probe-env")
	t.Setenv("WEFT_TEST_DISCARD_PROBE_ENV", probeEnv)
	git := gitfake.New(t, `/usr/bin/env > "$WEFT_TEST_DISCARD_PROBE_ENV"`+"\n"+gitfake.Version("2.54.0"), "/usr/bin/env")
	t.Setenv("PATH", filepath.Dir(git.Path))
	t.Setenv("GIT_DIR", filepath.Join(root, "inherited-git-dir"))

	var out bytes.Buffer
	if err := runDiscardGit(t.Context(), root, &out, "status"); err != nil {
		t.Fatal(err)
	}
	probe, err := os.ReadFile(probeEnv)
	if err != nil {
		t.Fatal(err)
	}
	for _, invocation := range []struct{ name, env string }{{"version probe", string(probe)}, {"status", out.String()}} {
		fields := strings.Split(invocation.env, "\n")
		for _, want := range []string{"GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1"} {
			if !slices.Contains(fields, want) {
				t.Errorf("%s environment is missing %s", invocation.name, want)
			}
		}
		for _, field := range fields {
			if strings.HasPrefix(field, "GIT_DIR=") {
				t.Errorf("%s inherited GIT_DIR", invocation.name)
			}
		}
	}
}

func TestCheckDiscardEvidenceCheckoutRefusesPromisorOnOlderGit(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	head := strings.Repeat("a", 40)
	record := WorktreeRecord{RootDir: root, CommonDir: root, Branch: "test", BaseCommit: head}
	ref := WorkspaceResultRef{RepositoryCommonDir: root, Branch: "refs/heads/test", BaseCommit: head, HeadCommit: head}
	checkout := strings.Join([]string{root, root, head, head, head, ref.Branch, ""}, "\n")
	for _, config := range []string{"extensions.partialclone=origin", "remote.Origin.PROMISOR=true"} {
		t.Run(config, func(t *testing.T) {
			git := gitfake.New(t, gitfake.Version("2.44.0"), `
case "$*" in
  *" rev-parse "*) `+gitfake.Print(checkout)+` ;;
  *" config --includes --local --list") `+gitfake.Print(config+"\n")+` ;;
  *" config --name-only "*) exit 1 ;;
  *) exit 99 ;;
esac`)
			t.Setenv("PATH", filepath.Dir(git.Path))
			err := checkDiscardEvidenceCheckout(t.Context(), record, ref)
			if !errors.Is(err, ErrWorkspaceDiscardEvidence) || !strings.Contains(err.Error(), "promised objects require Git 2.45") {
				t.Fatalf("checkout error = %v, want typed incomplete-evidence refusal", err)
			}
		})
	}
}

// On Git 2.45 and later the environment keeps a promisor repository local, so
// the checkout check proceeds and every read carries both variables.
func TestCheckDiscardEvidenceCheckoutProceedsOnLazyFetchGit(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	head := strings.Repeat("a", 40)
	record := WorktreeRecord{RootDir: root, CommonDir: root, Branch: "test", BaseCommit: head}
	ref := WorkspaceResultRef{RepositoryCommonDir: root, Branch: "refs/heads/test", BaseCommit: head, HeadCommit: head}
	checkout := strings.Join([]string{root, root, head, head, head, ref.Branch, ""}, "\n")
	envLog := filepath.Join(t.TempDir(), "env")
	t.Setenv("WEFT_TEST_DISCARD_ENV_LOG", envLog)
	git := gitfake.New(t, gitfake.Version("2.45.0"), `
/usr/bin/env >> "$WEFT_TEST_DISCARD_ENV_LOG"
case "$*" in
  *" rev-parse "*) `+gitfake.Print(checkout)+` ;;
  *" config --includes --local --list") `+gitfake.Print("extensions.partialclone=origin\n")+` ;;
  *" config --name-only "*) exit 1 ;;
  *) exit 99 ;;
esac`)
	t.Setenv("PATH", filepath.Dir(git.Path))
	if err := checkDiscardEvidenceCheckout(t.Context(), record, ref); err != nil {
		t.Fatalf("checkout on Git 2.45 = %v, want proceed", err)
	}
	logged, err := os.ReadFile(envLog)
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Split(string(logged), "\n")
	for _, want := range []string{"GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1"} {
		if !slices.Contains(fields, want) {
			t.Errorf("Git 2.45 reads are missing %s", want)
		}
	}
}

func TestRunDiscardGitDoesNotLazyFetch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell upload-pack fixture")
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skipf("git not available: %v", err)
	}
	rawVersion, err := exec.CommandContext(t.Context(), git, "--version").Output()
	if err != nil {
		t.Fatal(err)
	}
	version, ok := gitcompat.ParseVersion(string(rawVersion))
	if !ok {
		t.Fatalf("could not parse %q", rawVersion)
	}
	if slices.Compare(version[:], []int{2, 45, 0}) < 0 {
		t.Skipf("%s does not honor GIT_NO_LAZY_FETCH", strings.TrimSpace(string(rawVersion)))
	}

	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	fixture := t.TempDir()
	source := filepath.Join(fixture, "source")
	bare := filepath.Join(fixture, "bare")
	clone := filepath.Join(fixture, "clone")
	gitfixture.Init(t, source, gitfixture.InitOptions{Files: map[string]string{"file": "base\n"}})
	gitfixture.Run(t, fixture, "clone", "--bare", source, bare)
	gitfixture.Run(t, bare, "config", "uploadpack.allowFilter", "true")
	gitfixture.Run(t, fixture, "-c", "protocol.file.allow=always", "clone", "--filter=blob:none", "--no-checkout", "file://"+bare, clone)
	// Populate the index from the tree without checking out (and fetching) its blob.
	gitfixture.Run(t, clone, "read-tree", "HEAD")
	if err := os.WriteFile(filepath.Join(clone, "file"), []byte("modified content\n"), 0600); err != nil {
		t.Fatal(err)
	}

	marker := filepath.Join(fixture, "fetch-attempted")
	t.Setenv("WEFT_TEST_DISCARD_FETCH_MARKER", marker)
	uploadPack := filepath.Join(fixture, "upload-pack")
	if err := execproc.WriteExecutable(uploadPack, []byte("#!/bin/sh\n: > \"$WEFT_TEST_DISCARD_FETCH_MARKER\"\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	gitfixture.Run(t, clone, "config", "remote.origin.uploadpack", uploadPack)

	args := discardDiffArgs([]string{"--binary", "--full-index"}, nil)
	controlCtx, cancelControl := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelControl()
	control := exec.CommandContext(controlCtx, git, append([]string{"-C", clone}, args...)...)
	control.Env = slices.DeleteFunc(os.Environ(), func(field string) bool {
		return strings.HasPrefix(field, "GIT_NO_LAZY_FETCH=") || strings.HasPrefix(field, "GIT_NO_REPLACE_OBJECTS=")
	})
	controlOutput, controlErr := control.CombinedOutput()
	if _, err := os.Stat(marker); err != nil || controlCtx.Err() != nil {
		t.Fatalf("fixture cannot observe a lazy fetch: marker=%v, context=%v, git=%v\n%s", err, controlCtx.Err(), controlErr, controlOutput)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err = runDiscardGit(ctx, clone, io.Discard, args...)
	t.Logf("local-only discard diff returned %v", err)
	if ctx.Err() != nil {
		t.Fatalf("discard diff exceeded its deadline: %v", ctx.Err())
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fetch marker must be absent after the discard diff: %v", err)
	}
}
