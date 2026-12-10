//go:build linux

package procidentity

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
)

func executionFixtureRow(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	if pid <= 1 {
		return execproc.ProcessIdentity{}, &ReadError{PID: pid, Op: "fixture identity", Err: errors.New("unsafe fixture pid")}
	}

	return linuxCaptureTopology(ctx, pid, linuxStatFields, linuxBootTimeSeconds, censusExistence)
}

func TestLinuxExitedLeaderTracksChild(t *testing.T) {
	cmd, ready, release := captureCommand(t, true)
	observer := &captureObserver{}
	var child execproc.ProcessIdentity
	cleanupCapturedTestTree(t, cmd, &child)
	probe := captureProbe{capture: func(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
		line, err := ready.ReadString('\n')
		if err != nil {
			return execproc.ProcessIdentity{}, err
		}
		childPID, err := strconv.Atoi(strings.TrimSpace(line))
		if err != nil {
			return execproc.ProcessIdentity{}, err
		}
		child, err = executionFixtureRow(ctx, childPID)
		if err != nil || child.ParentPID != pid || child.Group != pid || child.Zombie {
			return execproc.ProcessIdentity{}, fmt.Errorf("fork proof missing: %+v: %v", child, err)
		}
		_ = release.Close()
		if err := waitFixtureZombie(ctx, pid); err != nil {
			return execproc.ProcessIdentity{}, err
		}
		return (ExecutionProbe{}).Capture(ctx, pid)
	}, census: func(ctx context.Context) ([]execproc.ProcessIdentity, error) {
		scope, ok := execproc.CensusScopeFromContext(ctx)
		if !ok || scope.Leader.Group != cmd.Process.Pid {
			return nil, errors.New("exited leader group missing from scope")
		}
		return (ExecutionProbe{}).Census(ctx)
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ctx = execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, observer), probe)
	if err := execproc.StartObserved(ctx, cmd); err != nil {
		t.Fatalf("executed zombie rejected: %v", err)
	}
	if err := execproc.WaitObserved(ctx, cmd); err == nil || !strings.HasPrefix(err.Error(), "owned process remains after join") || !strings.HasPrefix(observer.finished.Reason, "owned process remains after join") || !strings.Contains(observer.finished.Reason, fmt.Sprintf("pid %d", child.PID)) || !strings.Contains(observer.finished.Reason, child.Birth) {
		t.Fatalf("unexpected survivor failure: %v evidence=%+v", err, observer.finished)
	}
	found := false
	for _, row := range observer.finished.Owned {
		if row.PID == child.PID && row.Birth == child.Birth {
			found = true
		}
	}
	if !found || !observer.finished.Joined || observer.finished.DrainKnown {
		t.Fatalf("child lost: %+v", observer.finished)
	}
}
