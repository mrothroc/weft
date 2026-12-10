package gitstate

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"
)

// initRepo initializes a fresh git repo at dir and returns the path.
// Tests run independent commits per-test; no cross-test fixture sharing.
func initRepo(t *testing.T, dir string) {
	t.Helper()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "--initial-branch=main")
	run("config", "user.email", "t@t.test")
	run("config", "user.name", "tester")
	run("commit", "--allow-empty", "-m", "init")
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := exec.Command("touch", path).Run(); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("sh", "-c", "echo "+content+" > "+path).Run(); err != nil {
		t.Fatal(err)
	}
}

func TestInspect_CleanRepo_NoUpstream(t *testing.T) {
	dir := t.TempDir()
	initRepo(t, dir)

	st, err := Inspect(context.Background(), dir)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if st.Branch != "main" {
		t.Errorf("Branch = %q, want main", st.Branch)
	}
	if st.Upstream != "" {
		t.Errorf("Upstream = %q, want empty (no remote configured)", st.Upstream)
	}
	if !st.IsClean() {
		t.Errorf("IsClean = false, want true on fresh repo (uncommitted=%d)", st.UncommittedFiles)
	}
	if st.IsPushed() {
		t.Errorf("IsPushed = true, want false when no upstream is configured")
	}
}

func TestInspect_DirtyRepo_FlagsUncommitted(t *testing.T) {
	dir := t.TempDir()
	initRepo(t, dir)
	writeFile(t, filepath.Join(dir, "uncommitted.txt"), "x")

	st, err := Inspect(context.Background(), dir)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if st.IsClean() {
		t.Errorf("IsClean = true, want false; uncommitted should be > 0")
	}
	if st.UncommittedFiles == 0 {
		t.Errorf("UncommittedFiles = 0, want > 0 with one untracked file")
	}
}

func TestInspect_BadPath(t *testing.T) {
	st, err := Inspect(context.Background(), "/this/path/does/not/exist")
	if err == nil {
		t.Errorf("Inspect of nonexistent path returned nil error; got state=%+v", st)
	}
}

func TestInspect_EmptyPath(t *testing.T) {
	_, err := Inspect(context.Background(), "")
	if err == nil {
		t.Error("Inspect of empty path returned nil error")
	}
}
