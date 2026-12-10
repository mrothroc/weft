package executor

import (
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/gate"
)

// The ref-observation reader directory is only the working directory of
// ls-remote and check-ref-format; nothing writes into it, so the snapshot's
// empty-directory removal leaves nothing behind. A writer added later would
// make this fail instead of leaking a directory per observed invocation.
func TestExternalEffectReaderDirectoryIsRemovedEmpty(t *testing.T) {
	var tmp string
	readers := func() []string {
		matches, err := filepath.Glob(filepath.Join(tmp, "weft-ref-observation-*"))
		if err != nil {
			t.Fatal(err)
		}
		return matches
	}
	for _, push := range []bool{false, true} {
		_, ws := resultFixture(t)
		// The fixture sets its own TMPDIR; observe readers in a dedicated one.
		tmp = t.TempDir()
		t.Setenv("TMPDIR", tmp)
		remote := filepath.Join(t.TempDir(), "remote.git")
		worktreeCharacterizationGit(t, ws.RootDir, "init", "--bare", "-q", remote)
		worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", remote)
		worktreeCharacterizationGit(t, ws.RootDir, "push", "origin", "HEAD:refs/heads/seed")
		observed := 0
		engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
			// Positive control: the live reader is visible to this scan.
			observed = len(readers())
			if push {
				worktreeCharacterizationGit(t, w.RootDir, "push", "origin", "HEAD:refs/heads/created")
			}
			return gate.StageOutput{}, nil
		}}
		_, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
		if observed == 0 {
			t.Fatalf("push=%v: no reader directory under TMPDIR during the turn; the scan proves nothing (err=%v)", push, err)
		}
		if left := readers(); len(left) != 0 {
			t.Fatalf("push=%v: reader directories left behind: %v", push, left)
		}
	}
}
