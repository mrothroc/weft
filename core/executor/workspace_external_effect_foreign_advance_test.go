package executor

import (
	"errors"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/gate"
)

// A shared origin whose main sits at the run's base commit is the common case:
// the lease branch starts there, so the base is one of the run's observed tips.
// These cases pin which changes of that main belong to the run.
func TestExternalEffectBaseBranchAttribution(t *testing.T) {
	type setup struct {
		remote, base, older string
	}
	cases := []struct {
		name          string
		run           func(t *testing.T, w *Workspace, s setup)
		foreign       func(t *testing.T, s setup)
		wantViolation bool
	}{
		{
			// Another writer fast-forwards main from the base while the run only
			// commits locally. The run could not have written that commit: it is
			// not in the run's object store.
			name: "foreign_fast_forward",
			run: func(t *testing.T, w *Workspace, _ setup) {
				managedCommit(t, w.RootDir, "local-only")
			},
			foreign: func(t *testing.T, s setup) {
				other := filepath.Join(t.TempDir(), "other")
				worktreeCharacterizationGit(t, filepath.Dir(other), "clone", "-q", "-b", "main", s.remote, other)
				worktreeCharacterizationGit(t, other, "-c", "user.name=Other", "-c", "user.email=other@example.invalid",
					"-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "foreign push")
				worktreeCharacterizationGit(t, other, "push", "-q", "origin", "HEAD:refs/heads/main")
			},
		},
		{
			// The run rewinds main from its base to an older commit it already
			// holds. No object is new, so only the base-tip association sees it.
			name: "run_rewinds_main_to_baseline_commit",
			run: func(t *testing.T, w *Workspace, s setup) {
				worktreeCharacterizationGit(t, w.RootDir, "push", "-q", "-f", "origin", s.older+":refs/heads/main")
			},
			wantViolation: true,
		},
		{
			name: "run_pushes_new_commit_to_main",
			run: func(t *testing.T, w *Workspace, _ setup) {
				managedCommit(t, w.RootDir, "pushed")
				worktreeCharacterizationGit(t, w.RootDir, "push", "-q", "origin", "HEAD:refs/heads/main")
			},
			wantViolation: true,
		},
		{
			// The run deletes main. A deletion carries no object to judge, so a
			// deleted observed tip stays the run's.
			name: "run_deletes_main",
			run: func(t *testing.T, w *Workspace, _ setup) {
				worktreeCharacterizationGit(t, w.RootDir, "push", "-q", "origin", ":refs/heads/main")
			},
			wantViolation: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, ws := resultFixture(t)
			s := setup{remote: filepath.Join(t.TempDir(), "origin.git")}
			s.base = worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")
			s.older = worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD~1")
			worktreeCharacterizationGit(t, ws.RootDir, "init", "--bare", "-q", s.remote)
			worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", s.remote)
			worktreeCharacterizationGit(t, ws.RootDir, "push", "-q", "origin", s.base+":refs/heads/main")
			engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
				tc.run(t, w, s)
				if tc.foreign != nil {
					tc.foreign(t, s)
				}
				return gate.StageOutput{Data: "result"}, nil
			}}
			output, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
			var violation *ExternalEffectViolationError
			if tc.wantViolation {
				if !errors.As(err, &violation) || len(violation.Evidence.Changes) != 1 || violation.Evidence.Changes[0].Ref != "refs/heads/main" {
					t.Fatalf("run-authored change of main not detected: %v", err)
				}
				return
			}
			if err != nil || output.Data != "result" {
				t.Fatalf("a foreign change of main was attributed to the run: output=%+v err=%v", output, err)
			}
		})
	}
}
