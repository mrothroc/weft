//go:build unix

package publication

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestWorkerLocalDeliveryPublication(t *testing.T) {
	for _, pass := range []bool{false, true} {
		name := "gate_fails"
		answer := 41
		if pass {
			name = "gate_passes"
			answer = 42
		}
		t.Run(name, func(t *testing.T) {
			f, remote := e2eutil.NewPublicationFixture(t, "")
			host := e2eutil.NewPublicationHost(t)
			e2eutil.PreparePublicationWork(t, f, answer, "", true)
			// A successful push control proves publication is possible in this fixture.
			ledger := filepath.Join(f.Observation, "receive-ledger")
			e2eutil.WritePublicationFixture(t, filepath.Join(remote, "hooks", "post-receive"), "#!/bin/sh\ncat >> '"+ledger+"'\n", 0700)
			f.Git("push", "origin", "HEAD:refs/heads/control")
			baselineLedger := f.Observed("receive-ledger")
			if !strings.Contains(baselineLedger, "refs/heads/control") {
				t.Fatal("receive ledger control missing")
			}
			before := f.Git("ls-remote", "--refs", remote)
			f.Dispatch()
			e2eutil.WorkerConcurrencyWait(t, "real verification gate was not reached", func() bool { _, err := os.Stat(filepath.Join(f.Observation, "gate-entered")); return err == nil })
			if f.Git("ls-remote", "--refs", remote) != before {
				t.Fatal("remote changed before gate verdict")
			}
			host.AssertNoCreates(t)
			e2eutil.WritePublicationFixture(t, filepath.Join(f.Observation, "gate-release"), "release", 0600)
			f.WaitSettled()
			f.AssertGitExecution()
			e2eutil.AssertPublicationPrompt(t, f)
			rows, err := e2eutil.ReadGateEvaluationsMCP(f.Env.MCP, f.Task)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) == 0 || rows[0].GateName != "verification" || rows[0].Passed != pass || rows[0].Outcome == "unavailable" {
				t.Fatalf("not a real gate verdict: %+v", rows)
			}
			if f.Git("ls-remote", "--refs", remote) != before {
				t.Fatal("remote changed after gates")
			}
			host.AssertNoCreates(t)
			if data, err := os.ReadFile(ledger); err != nil || strings.TrimSpace(string(data)) != baselineLedger {
				t.Fatalf("unexpected receive operation: %q %v", data, err)
			}
			buildResult := f.Observed("gate-build-result")
			if pass && buildResult != "0" || !pass && strings.Contains("\n"+buildResult+"\n", "\n0\n") {
				t.Fatalf("unexpected real build result: %q", buildResult)
			}
			if f.Git("rev-parse", f.Observed("branch")) != f.Observed("head") {
				t.Fatal("retained branch missing")
			}
			if pass {
				e2eutil.AssertPublicationResult(t, f)
				if f.TaskObject()["status"] != "delivered" {
					t.Fatal("passing gate did not complete")
				}
				if f.Git("rev-parse", f.Observed("branch")) != f.Observed("head") {
					t.Fatal("retained delivery missing")
				}
				if !strings.Contains(f.TerminalReason("delivered"), f.Observed("branch")) {
					t.Fatal("result report omitted branch")
				}
				if _, err := os.Stat(f.Observed("cwd")); !os.IsNotExist(err) {
					t.Fatalf("successful tree not cleaned: %v", err)
				}
			} else {
				f.AssertNotDelivered("verification")
			}
			if f.Git("show", "HEAD:answer.go") != "package fixture\nfunc Answer() int { return 0 }" {
				t.Fatal("source checkout changed")
			}
		})
	}
}
