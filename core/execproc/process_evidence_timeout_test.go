//go:build linux || darwin

package execproc

import (
	"context"
	"os/exec"
	"testing"
)

type deadlineEvidenceObserver struct {
	contextErr error
	evidence   ProcessEvidence
}

func (*deadlineEvidenceObserver) BeforeStart(context.Context, string) error      { return nil }
func (*deadlineEvidenceObserver) Started(context.Context, ProcessIdentity) error { return nil }
func (o *deadlineEvidenceObserver) Finished(ctx context.Context, e ProcessEvidence) error {
	o.contextErr = ctx.Err()
	o.evidence = e
	return ctx.Err()
}

func TestDrainTimeoutStillPersistsEvidence(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	id := ProcessIdentity{PID: cmd.Process.Pid, Group: cmd.Process.Pid, Birth: "fixture-birth"}
	observer := &deadlineEvidenceObserver{}
	done := make(chan struct{})
	close(done)
	tracked := &observedCommand{observer: observer, probe: &fixtureProbe{ctx: context.Background(), leader: id}, nonce: "fixture", leader: id, owned: map[int]ProcessIdentity{id.PID: id}, stop: func() {}, done: done}
	observedCommands.Store(cmd, tracked)
	err := WaitObserved(t.Context(), cmd)
	if err == nil || observer.contextErr != nil || !observer.evidence.Joined || observer.evidence.DrainKnown || observer.evidence.Reason == "" {
		t.Fatalf("timeout evidence lost: err=%v evidence_ctx=%v evidence=%+v", err, observer.contextErr, observer.evidence)
	}
}
