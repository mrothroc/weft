//go:build darwin || linux

package execproc

import (
	"context"
	"errors"
	"os/exec"
	"testing"
)

type censusFailureProbe struct{}

func (censusFailureProbe) Capture(_ context.Context, pid int) (ProcessIdentity, error) {
	return ProcessIdentity{PID: pid, Group: pid, Birth: "fixture-birth", Zombie: true}, nil
}
func (censusFailureProbe) Census(context.Context) ([]ProcessIdentity, error) {
	return nil, errors.New("unverifiable process row")
}

func TestWaitObservedUnverifiableCensusRefusesDrain(t *testing.T) {
	t.Log("CONTROL: any census error must refuse drain")
	observer := &evidenceObserver{started: make(chan ProcessIdentity, 1)}
	ctx := WithProcessIdentityProbe(WithProcessObserver(t.Context(), observer), censusFailureProbe{})
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
	ConfigureCommand(cmd)
	if err := StartObserved(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	if err := WaitObserved(ctx, cmd); err == nil {
		t.Fatal("unverifiable census claimed drain")
	}
	if !observer.evidence.Joined || observer.evidence.DrainKnown {
		t.Fatalf("unsafe drain evidence: %+v", observer.evidence)
	}
}
