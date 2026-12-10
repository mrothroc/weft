package gitstate

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

// CHARACTERIZATION: gitstate.Inspect fails CLOSED on git failure. It has no
// internal timeout and relies entirely on the caller's context; if the caller
// supplies a canceled context, the first `rev-parse HEAD` command fails and
// Inspect returns an error rather than a partially usable State. In contrast,
// AcceptanceCheckGate.Check fails OPEN for the same kind of git-inspection
// failure. This per-caller divergence is locked as-is and adjudicated in task
// E3.
func TestCharacterization_InspectFailsClosedOnCanceledContext(t *testing.T) {
	dir := t.TempDir()
	initRepo(t, dir)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	st, err := Inspect(ctx, dir)
	if err == nil {
		t.Fatalf("Inspect with canceled context returned nil error; state=%+v", st)
	}
	if !strings.Contains(err.Error(), "rev-parse HEAD") {
		t.Fatalf("Inspect canceled-context error = %q, want rev-parse HEAD", err)
	}
	if st.Path != dir {
		t.Fatalf("State.Path = %q, want inspected dir %q", st.Path, dir)
	}
	if st.Branch != "" || st.Upstream != "" || st.UncommittedFiles != 0 || st.Ahead != 0 || st.Behind != 0 {
		t.Fatalf("Inspect returned usable state fields after rev-parse failure: %+v", st)
	}
}

func TestCharacterization_InspectFailsClosedForExistingNonGitDir(t *testing.T) {
	dir := t.TempDir()

	st, err := Inspect(context.Background(), dir)
	if err == nil {
		t.Fatalf("Inspect of existing non-git dir returned nil error; state=%+v", st)
	}
	if !strings.Contains(err.Error(), "rev-parse HEAD") {
		t.Fatalf("Inspect non-git error = %q, want rev-parse HEAD", err)
	}
}

func TestCharacterization_InspectDetachedHeadClearsBranch(t *testing.T) {
	dir := t.TempDir()
	initRepo(t, dir)

	headBytes, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("git rev-parse HEAD: %v", err)
	}
	head := strings.TrimSpace(string(headBytes))
	cmd := exec.Command("git", "checkout", "--detach", head)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git checkout --detach %s: %v\n%s", head, err, out)
	}

	st, err := Inspect(context.Background(), dir)
	if err != nil {
		t.Fatalf("Inspect detached HEAD: %v", err)
	}
	if st.Branch != "" {
		t.Fatalf("Branch = %q, want empty string for detached HEAD", st.Branch)
	}
}

func TestCharacterization_InspectNoUpstreamIsNotAnErrorButIsNotPushed(t *testing.T) {
	dir := t.TempDir()
	initRepo(t, dir)

	st, err := Inspect(context.Background(), dir)
	if err != nil {
		t.Fatalf("Inspect clean repo with no upstream: %v", err)
	}
	if st.Upstream != "" {
		t.Fatalf("Upstream = %q, want empty when no upstream is configured", st.Upstream)
	}
	if st.IsPushed() {
		t.Fatal("IsPushed = true, want false when no upstream is configured")
	}
}
