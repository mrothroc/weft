//go:build unix

package publicationadhoc

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// The barrier is inside engine execution, before its observer postcheck.
func foreignPublicationBarrier(f *e2eutil.PublicationFixture) string {
	return fmt.Sprintf(`touch '%s/engine-entered'
i=0
while [ ! -f '%s/engine-release' ]; do
 i=$((i+1)); if [ "$i" -gt 6000 ]; then echo 'engine barrier deadline' >&2; exit 90; fi
 sleep .01
done`, f.Observation, f.Observation)
}

func foreignPublicationCommit(f *e2eutil.PublicationFixture, remote, parent, message string) string {
	return f.Git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "--git-dir", remote, "commit-tree", f.Git("rev-parse", "HEAD^{tree}"), "-p", parent, "-m", message)
}

func TestForeignRefMoveDuringPublicationRun(t *testing.T) {
	for _, placement := range []string{"pool", "adhoc"} {
		t.Run(placement, func(t *testing.T) {
			f, remote := e2eutil.NewPublicationFixture(t, "")
			e2eutil.PreparePublicationWork(t, f, 42, foreignPublicationBarrier(f), false)
			base := f.Git("rev-parse", "HEAD")
			f.Git("push", "origin", "HEAD:refs/heads/control")
			old := foreignPublicationCommit(f, remote, base, "foreign seed")
			f.Git("--git-dir", remote, "update-ref", "refs/heads/foreign", old)
			type result struct {
				out []byte
				err error
			}
			done := make(chan result, 1)
			if placement == "pool" {
				f.Dispatch()
			} else {
				go func() {
					out, err := f.CLI("tasks", "dispatch", "--placement", "adhoc", "--executor", "codex", "--prompt", "Commit the local fixture result.", "--root", f.Env.Root)
					done <- result{out, err}
				}()
			}
			e2eutil.WorkerConcurrencyWait(t, "engine entry barrier missing", func() bool {
				_, err := os.Stat(filepath.Join(f.Observation, "engine-entered"))
				return err == nil
			})
			next := foreignPublicationCommit(f, remote, old, "foreign concurrent advance")
			f.Git("--git-dir", remote, "update-ref", "refs/heads/foreign", next, old)
			e2eutil.WritePublicationFixture(t, filepath.Join(f.Observation, "engine-release"), "release", 0600)
			if placement == "pool" {
				f.WaitSettled()
				if f.TaskObject()["status"] != "delivered" {
					t.Fatalf("foreign ref move prevented local delivery: %+v", f.TaskObject())
				}
				rows, err := e2eutil.ReadGateEvaluationsMCP(f.Env.MCP, f.Task)
				if err != nil || len(rows) == 0 {
					t.Fatalf("real verification gate missing: %+v %v", rows, err)
				}
			} else {
				select {
				case got := <-done:
					if got.err != nil || !strings.Contains(string(got.out), "outcome=completed exit_code=0") || !strings.Contains(string(got.out), `gate="verification"`) {
						t.Fatalf("foreign ref move prevented ad hoc local delivery: %s %v", got.out, got.err)
					}
				case <-time.After(90 * time.Second):
					t.Fatal("ad hoc run did not settle")
				}
			}
			e2eutil.AssertPublicationPrompt(t, f)
			e2eutil.AssertPublicationResult(t, f)
			if placement == "adhoc" {
				f.AssertPrivateGitExecution()
			} else {
				f.AssertGitExecution()
			}
			if actual := f.Git("--git-dir", remote, "rev-parse", "refs/heads/foreign"); actual != next || actual == old {
				t.Fatal("foreign move positive control missing")
			}
			if strings.Contains(f.Git("--git-dir", remote, "rev-list", "--all"), f.Observed("head")) {
				t.Fatal("local-only result appeared remotely")
			}
			if f.Git("rev-parse", f.Observed("branch")) != f.Observed("head") {
				t.Fatal("retained branch missing")
			}
		})
	}
}
