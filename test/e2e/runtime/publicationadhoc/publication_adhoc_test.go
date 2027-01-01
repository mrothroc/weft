//go:build unix

package publicationadhoc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestAdhocLocalDeliveryPublication(t *testing.T) {
	for _, pass := range []bool{false, true} {
		name, answer := "gate_fails", 41
		if pass {
			name, answer = "gate_passes", 42
		}
		t.Run(name, func(t *testing.T) {
			f, remote := e2eutil.NewPublicationFixture(t, "")
			host := e2eutil.NewPublicationHost(t)
			e2eutil.PreparePublicationWork(t, f, answer, "", true)
			ledger := filepath.Join(f.Observation, "receive-ledger")
			e2eutil.WritePublicationFixture(t, filepath.Join(remote, "hooks", "post-receive"), "#!/bin/sh\ncat >> '"+ledger+"'\n", 0700)
			f.Git("push", "origin", "HEAD:refs/heads/control")
			baseline := f.Observed("receive-ledger")
			before := f.Git("ls-remote", "--refs", remote)
			type result struct {
				out []byte
				err error
			}
			done := make(chan result, 1)
			f.Task = f.Env.CreateTask(t, f.Project, "local fixture", "Commit the local fixture result.")
			go func() {
				out, err := f.CLI("tasks", "dispatch", f.Task, "--placement", "adhoc", "--executor", "codex", "--root", f.Env.Root)
				done <- result{out, err}
			}()
			e2eutil.WorkerConcurrencyWait(t, "ad hoc real build barrier missing", func() bool {
				select {
				case got := <-done:
					t.Fatalf("ad hoc exited before build: %s %v", got.out, got.err)
				default:
				}
				_, err := os.Stat(filepath.Join(f.Observation, "gate-entered"))
				return err == nil
			})
			if f.Git("ls-remote", "--refs", remote) != before || f.Observed("receive-ledger") != baseline {
				t.Fatal("publication before gate verdict")
			}
			host.AssertNoCreates(t)
			e2eutil.WritePublicationFixture(t, filepath.Join(f.Observation, "gate-release"), "release", 0600)
			var got result
			select {
			case got = <-done:
			case <-time.After(90 * time.Second):
				t.Fatal("ad hoc did not settle")
			}
			e2eutil.AssertPublicationPrompt(t, f)
			f.AssertPrivateGitExecution()
			text := string(got.out)
			if !strings.Contains(text, ` gate="verification"`) {
				t.Fatalf("missing real gate output: %s %v", text, got.err)
			}
			expected := "outcome=escalated exit_code=3"
			if pass {
				expected = "outcome=completed exit_code=0"
			}
			if !strings.Contains(text, expected) || pass && got.err != nil {
				t.Fatalf("unexpected ad hoc outcome: %s %v", text, got.err)
			}
			if f.Git("ls-remote", "--refs", remote) != before || f.Observed("receive-ledger") != baseline {
				t.Fatal("publication after gate verdict")
			}
			host.AssertNoCreates(t)
			if f.Git("rev-parse", f.Observed("branch")) != f.Observed("head") {
				t.Fatal("missing retained local branch")
			}
			buildResult := f.Observed("gate-build-result")
			if pass && buildResult != "0" || !pass && strings.Contains("\n"+buildResult+"\n", "\n0\n") {
				t.Fatalf("real build verdict: %q", buildResult)
			}
			if pass {
				e2eutil.AssertPublicationResult(t, f)
			}
			if pass && !strings.Contains(text, f.Observed("branch")) {
				t.Fatalf("missing local result output: %s", text)
			}
		})
	}
}
