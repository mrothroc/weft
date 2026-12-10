//go:build linux || darwin

package execproc

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

type finishedFailureObserver struct {
	evidence ProcessEvidence
	err      error
}

func (*finishedFailureObserver) BeforeStart(context.Context, string) error      { return nil }
func (*finishedFailureObserver) Started(context.Context, ProcessIdentity) error { return nil }
func (o *finishedFailureObserver) Finished(_ context.Context, e ProcessEvidence) error {
	o.evidence = e
	return o.err
}

// TestWaitObservedFinishedErrorKeepsReason proves a Finished failure does not
// hide the survivor/drain reason when the drain is not known.
func TestWaitObservedFinishedErrorKeepsReason(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	leader := ProcessIdentity{PID: cmd.Process.Pid, Group: cmd.Process.Pid, Birth: "leader-birth"}
	observer := &finishedFailureObserver{err: errors.New("fixture finished failure")}
	done := make(chan struct{})
	close(done)
	tracked := &observedCommand{observer: observer, probe: censusFailureProbe{}, nonce: "review", leader: leader, owned: map[int]ProcessIdentity{leader.PID: leader}, stop: func() {}, done: done}
	observedCommands.Store(cmd, tracked)
	err := WaitObserved(t.Context(), cmd)
	if !errors.Is(err, observer.err) {
		t.Fatalf("finished error lost: %v", err)
	}
	if !strings.Contains(err.Error(), "process census unavailable") {
		t.Fatalf("drain reason lost from joined error: %v", err)
	}
}
