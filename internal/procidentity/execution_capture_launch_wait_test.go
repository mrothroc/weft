package procidentity

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

// launchExecRow returns a coherent live stat row for pid 42 in its own group.
// flags decides PF_FORKNOEXEC (linuxForkNoExec) versus an executed child.
func launchExecRow(flags string) []string {
	fields := censusFixtureFields("42")
	fields[0], fields[1], fields[2], fields[6] = "S", strconv.Itoa(os.Getpid()), "42", flags
	return fields
}

// A launched child is visible in /proc from clone(2), before execve has
// replaced its image. The pre-exec row carries PF_FORKNOEXEC and /proc/<pid>/exe
// still resolves to the parent's image, so it is not the child's executed
// identity. The launch capture must wait for the exec within its bound instead
// of failing an owned, started launch as "launch identity uncertain".
func TestExecutionCaptureWaitsForLaunchedChildExec(t *testing.T) {
	started := time.Unix(1700000001, 0)
	want := execproc.ProcessIdentity{PID: 42, ParentPID: os.Getpid(), Group: 42, Birth: timefmt.Format(started)}
	reads, waits := 0, 0
	id, err := executionCaptureLinuxRows(t.Context(), 42, func(int) ([]string, error) {
		reads++
		if reads <= 2 {
			return launchExecRow(strconv.Itoa(linuxForkNoExec)), nil
		}
		return launchExecRow("0"), nil
	}, func(int) (string, error) { return "/bin/child", nil }, func() (int64, error) { return 1700000000, nil }, func(context.Context) error {
		waits++
		return nil
	})
	if err != nil {
		t.Fatalf("capture refused a child that exec'd within the bound: %v", err)
	}
	if id != want {
		t.Fatalf("identity = %+v want %+v", id, want)
	}
	if waits == 0 {
		t.Fatal("capture never waited for the child's first exec")
	}
}

// A child that never leaves PF_FORKNOEXEC within the bound stays an uncertain
// launch, still classified ErrProcessNotExec: the wait must not invent an
// identity from the inherited pre-exec image.
func TestExecutionCapturePreExecStaysUncertainAtBound(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()
	waits := 0
	_, err := executionCaptureLinuxRows(ctx, 42, func(int) ([]string, error) {
		return launchExecRow(strconv.Itoa(linuxForkNoExec)), nil
	}, func(int) (string, error) {
		t.Error("read the pre-exec image of a child that never exec'd")
		return "/bin/parent", nil
	}, func() (int64, error) { return 1700000000, nil }, func(ctx context.Context) error {
		waits++
		return ctx.Err()
	})
	if !errors.Is(err, ErrProcessNotExec) {
		t.Fatalf("never-exec child classification = %v, want ErrProcessNotExec", err)
	}
	if waits < 2 {
		t.Fatalf("wait attempted %d times, want more than one read before the bound", waits)
	}
}

// The wait only yields to the first exec; a post-exec image that changes
// underneath the capture (here the kernel start time) is still refused rather
// than accepted as an unproven process.
func TestExecutionCaptureRefusesChangedIdentityAfterExec(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	reads := 0
	_, err := executionCaptureLinuxRows(ctx, 42, func(int) ([]string, error) {
		reads++
		switch reads {
		case 1:
			return launchExecRow(strconv.Itoa(linuxForkNoExec)), nil
		case 2:
			return launchExecRow("0"), nil
		default:
			fields := launchExecRow("0")
			fields[19] = "101" // a different start time: PID reuse, not our child
			return fields, nil
		}
	}, func(int) (string, error) { return "/bin/other", nil }, func() (int64, error) { return 1700000000, nil }, func(context.Context) error { return nil })
	var read *ReadError
	if !errors.Is(err, ErrReadError) || !errors.As(err, &read) || read.PID != 42 {
		t.Fatalf("changed identity accepted or unclassified: %v", err)
	}
}

// A PID recycled during the first-exec wait is not the launched child. The
// re-read must match the first row's birth, parent and group before any exec
// fact is trusted; otherwise the capture refuses it as a ReadError and never
// reads the replacement process's image.
func TestExecutionCaptureRefusesRecycledPidWhileWaitingForExec(t *testing.T) {
	reads := 0
	_, err := executionCaptureLinuxRows(t.Context(), 42, func(int) ([]string, error) {
		reads++
		if reads == 1 {
			return launchExecRow(strconv.Itoa(linuxForkNoExec)), nil
		}
		fields := launchExecRow("0")
		fields[19] = "101" // a different kernel start time: the PID was reused
		return fields, nil
	}, func(int) (string, error) {
		t.Error("read the replacement process's executable image")
		return "/bin/other", nil
	}, func() (int64, error) { return 1700000000, nil }, func(context.Context) error { return nil })
	var read *ReadError
	if !errors.Is(err, ErrReadError) || !errors.As(err, &read) || read.PID != 42 {
		t.Fatalf("recycled pid accepted or unclassified: %v", err)
	}
}
