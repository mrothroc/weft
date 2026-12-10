//go:build darwin || linux

package procidentity

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

func TestStartObservedCaptureFailureStopsOwnedTree(t *testing.T) {
	for _, callerCancel := range []bool{false, true} {
		t.Run(strconv.FormatBool(callerCancel), func(t *testing.T) { testCaptureFailureTree(t, callerCancel) })
	}
}

func testCaptureFailureTree(t *testing.T, callerCancel bool) {
	t.Helper()
	cmd, ready, release := captureCommand(t, true)
	observer := &captureObserver{}
	injected := errors.New("injected launch capture failure")
	childPID, cancels := 0, 0
	// A caller can override ConfigureCommand's cancellation with leader-only work.
	cmd.Cancel = nil
	if callerCancel {
		cmd.Cancel = func() error {
			cancels++
			if cmd.Process == nil || cmd.Process.Pid <= 1 {
				return errors.New("unsafe cancel pid")
			}
			return cmd.Process.Kill()
		}
	}
	var child execproc.ProcessIdentity
	cleanupCapturedTestTree(t, cmd, &child)
	probe := captureProbe{capture: func(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
		line, err := ready.ReadString('\n')
		if err != nil {
			return execproc.ProcessIdentity{}, err
		}
		childPID, err = strconv.Atoi(strings.TrimSpace(line))
		if err != nil {
			return execproc.ProcessIdentity{}, err
		}
		row, err := executionFixtureRow(ctx, childPID)
		if err != nil || row.ParentPID != pid || row.Group != pid || row.Birth == "" {
			return execproc.ProcessIdentity{}, errors.New("child fork/group proof missing")
		}
		child = row
		_ = release.Close()
		if err := waitFixtureZombie(ctx, pid); err != nil {
			return execproc.ProcessIdentity{}, err
		}
		return execproc.ProcessIdentity{}, injected
	}, census: (ExecutionProbe{}).Census}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ctx = execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, observer), probe)
	err := execproc.StartObserved(ctx, cmd)
	wantCancels := 0
	if callerCancel {
		wantCancels = 1
	}
	if !errors.Is(err, injected) || cancels != wantCancels {
		t.Fatalf("capture failure/caller cancel lost: %v calls=%d", err, cancels)
	}
	if observer.finished.DrainKnown || !observer.finished.Joined {
		t.Fatalf("false capture-failure drain claim: %+v", observer.finished)
	}
	if err := waitCapturedTestChildGone(ctx, child); err != nil {
		t.Fatalf("capture failure left descendant %d unconfirmed: %v", childPID, err)
	}
}

func waitFixtureZombie(ctx context.Context, pid int) error {
	for {
		row, err := executionFixtureRow(ctx, pid)
		if err != nil || row.Zombie {
			return err
		}
		timer := time.NewTimer(5 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
