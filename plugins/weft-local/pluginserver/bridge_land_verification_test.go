package pluginserver

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/runtimegates"
)

func TestLandVerificationPreservesCandidateIndex(t *testing.T) {
	const workflow = `process:
  name: fixture
  version: "1.0"
states:
  - name: open
  - name: closed
    terminal: true
    terminal_kind: success
initial: open
transitions:
  - from: open
    to: [closed]
gate_bindings:
  - transition: {from: open, to: closed}
    gate: verification
    auto: true
gates:
  verification: {}
`
	for _, method := range []string{"checkCandidate", "plan", "declared plan"} {
		t.Run(method, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			git := func(root string, args ...string) string {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), "git", append([]string{"--no-optional-locks", "-C", root}, args...)...)
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			project := filepath.Join(dir, "project")
			candidate := filepath.Join(dir, "candidate")
			git(dir, "init", "--quiet", project)
			if err := os.WriteFile(filepath.Join(project, "tracked"), []byte("fixture\n"), 0600); err != nil {
				t.Fatal(err)
			}
			git(project, "add", "tracked")
			if method == "declared plan" {
				if err := os.Mkdir(filepath.Join(project, ".weft"), 0700); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(project, ".weft", "verification.yaml")
				if err := os.WriteFile(path, []byte("verification: {commands: [[/bin/test, -s, tracked]]}\n"), 0600); err != nil {
					t.Fatal(err)
				}
				git(project, "add", ".weft/verification.yaml")
			}
			git(project, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
				"-c", "commit.gpgSign=false", "-c", "core.hooksPath="+os.DevNull, "commit", "--quiet", "-m", "fixture")
			git(project, "worktree", "add", "--quiet", "--detach", candidate, "HEAD")
			p, err := weftlocal.New(filepath.Join(dir, "sdlc.db"), weftlocal.WithProjectRoot(project))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := p.Close(); err != nil {
					t.Error(err)
				}
			})
			prepared := wire.GitLandPrepareResponse{
				Scope: wire.GitLandScope{Project: project}, VerificationRoot: candidate,
				CandidateOID: git(candidate, "rev-parse", "HEAD"), CandidateTreeOID: git(candidate, "rev-parse", "HEAD^{tree}"),
			}
			index := git(candidate, "rev-parse", "--path-format=absolute", "--git-path", "index")
			// Stale cached stat data gives status a reason to refresh a clean index.
			for path, stamp := range map[string]time.Time{
				filepath.Join(candidate, "tracked"): time.Unix(946684800, 0),
				index:                               time.Unix(978307200, 0),
			} {
				if err := os.Chtimes(path, stamp, stamp); err != nil {
					t.Fatal(err)
				}
			}
			snapshot := func() ([]byte, time.Time) {
				t.Helper()
				data, err := os.ReadFile(index)
				if err != nil {
					t.Fatal(err)
				}
				info, err := os.Stat(index)
				if err != nil {
					t.Fatal(err)
				}
				return data, info.ModTime()
			}
			before, beforeMtime := snapshot()
			verifier := landVerification{plugin: p}
			if method == "checkCandidate" {
				err = verifier.checkCandidate(t.Context(), prepared)
			} else {
				request := wire.LandVerificationRequest{Prepared: prepared, Fallback: workflow, Gates: []string{"verification"}}
				plan, policy, planErr := verifier.plan(t.Context(), request)
				if planErr != nil {
					t.Fatal(planErr)
				}
				if method == "declared plan" {
					runner := runtimegates.NewVerificationGateRunner(candidate)
					result, runErr := runner.CheckLanding(t.Context(), "", []string{}, policy)
					if runErr != nil || !result.CheckSucceeded || !result.Declared {
						t.Fatalf("candidate did not run its declared command: %+v, %v", result, runErr)
					}
					after, afterMtime := snapshot()
					if !bytes.Equal(before, after) || beforeMtime != afterMtime {
						t.Fatal("declared plan changed the index")
					}
					path := filepath.Join(candidate, ".weft", "verification.yaml")
					if err := os.WriteFile(path, []byte("verification: {commands: [[/bin/test, -s, missing]]}\n"), 0600); err != nil {
						t.Fatal(err)
					}
					git(candidate, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
						"-c", "commit.gpgSign=false", "-c", "core.hooksPath="+os.DevNull, "commit", "-qam", "change candidate policy")
					request.Prepared.CandidateOID = git(candidate, "rev-parse", "HEAD")
					request.Prepared.CandidateTreeOID = git(candidate, "rev-parse", "HEAD^{tree}")
					next, nextPolicy, err := verifier.plan(t.Context(), request)
					if err != nil || next.Digest == plan.Digest {
						t.Fatalf("changed policy kept the first plan digest: %+v, %v", next, err)
					}
					result, err = runner.CheckLanding(t.Context(), "", []string{}, nextPolicy)
					if err != nil || !result.DirectFailure || result.CheckSucceeded {
						t.Fatalf("rebased command failure did not block: %+v, %v", result, err)
					}
					return
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			after, afterMtime := snapshot()
			if !bytes.Equal(before, after) {
				t.Error("candidate index bytes changed")
			}
			if !beforeMtime.Equal(afterMtime) {
				t.Errorf("candidate index mtime changed from %v to %v", beforeMtime, afterMtime)
			}
		})
	}
}
