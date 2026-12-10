package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func selftest(out io.Writer) error {
	// Isolating controls precede every fixture where both comparisons can refuse.
	for _, arm := range []string{"working-only", "missing-working", "HEAD-only", "clean", "scope", "count", "shared", "new-output", "ignored-output", "generation-failure", "private-index-failure", "HEAD-enumeration-failure", "missing-root", "not-repo", "commitless"} {
		_, _ = fmt.Fprintf(out, "selftest arm %s\n", arm)
		if err := selftestArm(out, arm); err != nil {
			return fmt.Errorf("%s: %w", arm, err)
		}
	}
	_, _ = fmt.Fprintln(out, "verify-generated-selftest: OK (isolated working and HEAD refusals precede shared failures; clean, scope, count, discovery and operational controls passed)")
	return nil
}
func selftestArm(out io.Writer, arm string) error {
	root, err := os.MkdirTemp("", "weft_generated_selftest_")
	if err != nil {
		return err
	}
	owner := root
	defer func() {
		if err := os.RemoveAll(owner); err != nil {
			_, _ = fmt.Fprintf(out, "WARNING: selftest cleanup: %v\n", err)
		}
	}()
	ctx := context.Background()
	env := baseEnvironment()
	put := func(path, data string) error { return os.WriteFile(filepath.Join(root, path), []byte(data), 0644) }
	for path, data := range map[string]string{"Makefile": "generate:\n\tcp source.txt artifact.txt\n", "source.txt": "canonical\n", "artifact.txt": "canonical\n", "other.txt": "unrelated\n"} {
		if err := put(path, data); err != nil {
			return err
		}
	}
	for _, args := range [][]string{{"init", "--template=", "-q"}, {"config", "user.email", "fixture@example.invalid"}, {"config", "user.name", "fixture"}, {"add", "."}, {"-c", "core.hooksPath=/dev/null", "commit", "-qm", "fixture"}} {
		if _, err := git(ctx, root, env, nil, args...); err != nil {
			return err
		}
	}
	specs := []string{"artifact.txt", "outputs/*"}
	want := 1
	need := ""
	forbid := ""
	switch arm {
	case "working-only":
		err = put("artifact.txt", "operator edit\n")
		need = "WORKTREE_GENERATED_MISMATCH"
		forbid = "COMMITTED_GENERATED_DRIFT"
	case "missing-working":
		err = os.Remove(filepath.Join(root, "artifact.txt"))
		need = "WORKTREE_GENERATED_MISMATCH"
		forbid = "COMMITTED_GENERATED_DRIFT"
	case "HEAD-only":
		if err = put("source.txt", "new source\n"); err == nil {
			err = put("artifact.txt", "new source\n")
		}
		need = "COMMITTED_GENERATED_DRIFT"
		forbid = "WORKTREE_GENERATED_MISMATCH"
	case "clean":
		want = 0
	case "scope":
		want = 0
		err = put("other.txt", "out of scope\n")
	case "count":
		want = 0
		specs = append(specs, "other.txt")
	case "shared":
		err = put("source.txt", "new source\n")
		need = "COMMITTED_GENERATED_DRIFT"
	case "new-output", "ignored-output":
		err = put("Makefile", "generate:\n\tcp source.txt artifact.txt\n\tmkdir -p outputs\n\tprintf new > outputs/new.txt\n")
		if err == nil && arm == "ignored-output" {
			err = put(".gitignore", "outputs/\n")
		}
		need = "COMMITTED_GENERATED_DRIFT"
	case "generation-failure":
		want = 2
		err = put("Makefile", "generate:\n\tprintf damaged > artifact.txt\n\texit 7\n")
		need = "could not evaluate generation"
	case "private-index-failure", "HEAD-enumeration-failure":
		want = 2
		need = "could not evaluate private index"
		command := "update-index"
		if arm == "HEAD-enumeration-failure" {
			command = "ls-files"
			need = "could not evaluate HEAD enumeration"
		}
		var restore func()
		restore, err = failingGit(root, command)
		if err == nil {
			defer restore()
		}
	case "missing-root":
		want = 2
		root = filepath.Join(root, "missing")
		need = "could not evaluate"
	case "not-repo":
		want = 2
		err = os.RemoveAll(filepath.Join(root, ".git"))
		need = "could not evaluate"
	case "commitless":
		want = 2
		_, err = git(ctx, root, env, nil, "update-ref", "-d", "HEAD")
		need = "could not evaluate"
	}
	if err != nil {
		return err
	}
	before, readErr := os.ReadFile(filepath.Join(root, "artifact.txt"))
	if readErr != nil && !os.IsNotExist(readErr) {
		return readErr
	}
	var verdict bytes.Buffer
	rc := verify(ctx, root, specs, &verdict, options{})
	_, _ = fmt.Fprint(out, verdict.String())
	after, afterErr := os.ReadFile(filepath.Join(root, "artifact.txt"))
	if afterErr != nil && !os.IsNotExist(afterErr) {
		return afterErr
	}
	if !bytes.Equal(before, after) || (readErr == nil) != (afterErr == nil) {
		return fmt.Errorf("original working bytes were overwritten")
	}
	if rc != want {
		switch arm {
		case "working-only":
			return fmt.Errorf("working-only mismatch was accepted: rc=%d, want 1", rc)
		case "HEAD-only":
			return fmt.Errorf("committed generator drift was accepted: rc=%d, want 1", rc)
		case "clean":
			return fmt.Errorf("clean generated tree was refused: rc=%d, want 0", rc)
		}
		return fmt.Errorf("guard rc=%d, want %d", rc, want)
	}
	if need != "" && !strings.Contains(verdict.String(), need) {
		return fmt.Errorf("missing refusal %s", need)
	}
	if forbid != "" && strings.Contains(verdict.String(), forbid) {
		return fmt.Errorf("unexpected refusal %s", forbid)
	}
	if want == 0 && !strings.Contains(verdict.String(), fmt.Sprintf("OK (%d selected pathspecs", len(specs))) {
		return fmt.Errorf("wrong success denominator")
	}
	return nil
}

// failingGit makes the two private metadata failures independently observable.
func failingGit(root, command string) (func(), error) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		return nil, err
	}
	bin := filepath.Join(root, "failure-bin")
	if err := os.MkdirAll(bin, 0755); err != nil {
		return nil, err
	}
	predicate := "true"
	if command == "ls-files" {
		predicate = "[ -n \"${GIT_INDEX_FILE:-}\" ]"
	}
	script := "#!/bin/sh\nfor arg in \"$@\"; do\n if [ \"$arg\" = '" + command + "' ] && " + predicate + "; then echo 'forced private Git failure' >&2; exit 128; fi\ndone\nexec '" + strings.ReplaceAll(realGit, "'", "'\"'\"'") + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0755); err != nil {
		return nil, err
	}
	prior := os.Getenv("PATH")
	if err := os.Setenv("PATH", bin+string(os.PathListSeparator)+prior); err != nil {
		return nil, err
	}
	return func() { _ = os.Setenv("PATH", prior) }, nil
}
