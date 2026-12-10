package executor

import (
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
)

func TestExternalEffectForeignRefDuringLocalRun(t *testing.T) {
	for _, action := range []string{"advance", "rewrite"} {
		t.Run(action, func(t *testing.T) {
			_, ws := resultFixture(t)
			_, remote, _ := worktreeCharacterizationRepo(t)
			managedCommit(t, remote, "foreign-start")
			old := worktreeCharacterizationGit(t, remote, "rev-parse", "HEAD")
			worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", remote)
			entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			go func() {
				defer close(done)
				<-entered
				if action == "rewrite" {
					worktreeCharacterizationGit(t, remote, "reset", "--hard", "HEAD~1")
				}
				managedCommit(t, remote, "foreign-end")
				close(release)
			}()
			engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
				managedCommit(t, w.RootDir, "local-only")
				close(entered)
				<-release
				return gate.StageOutput{Data: "local result"}, nil
			}}
			output, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
			<-done
			if old == worktreeCharacterizationGit(t, remote, "rev-parse", "HEAD") {
				t.Fatal("foreign actor did not move its ref")
			}
			if err != nil || output.Data != "local result" {
				t.Fatalf("foreign ref move rejected local-only run: output=%+v err=%v", output, err)
			}
			if err := CheckExternalEffectsSettled(t.Context(), ws, ws.ManagedIdentity.Lease); err != nil {
				t.Fatal(err)
			}
			result := resultCapture(t, ws)
			if result.HeadCommit != worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD") {
				t.Fatal("local result lost")
			}
			if strings.Contains(worktreeCharacterizationGit(t, remote, "rev-list", "--all"), result.HeadCommit) {
				t.Fatal("local-only commit appeared remotely")
			}
		})
	}
}
