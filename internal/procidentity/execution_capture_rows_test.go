package procidentity

import (
	"context"
	"errors"
	"os"
	"strconv"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

// waitContext returns at once while ctx is live, so a fixture that never turns
// Z spins only until the test's deadline.
func waitContext(ctx context.Context) error { return ctx.Err() }

func TestExecutionCaptureLinuxZombie(t *testing.T) {
	started := time.Unix(1700000001, 0)
	row := execproc.ProcessIdentity{PID: 42, ParentPID: os.Getpid(), Group: 42, Birth: timefmt.Format(started), Zombie: true}
	for _, readableExe := range []bool{false, true} {
		t.Run(map[bool]string{false: "exe-ENOENT", true: "captured-before-exit"}[readableExe], func(t *testing.T) {
			reads := 0
			id, err := executionCaptureLinuxRows(t.Context(), 42, func(int) ([]string, error) {
				reads++
				fields := censusFixtureFields("42")
				fields[0], fields[1], fields[6] = "Z", strconv.Itoa(os.Getpid()), "0"
				if readableExe && reads == 1 {
					fields[0] = "S"
				}
				return fields, nil
			}, func(int) (string, error) {
				if !readableExe {
					return "", syscall.ENOENT
				}
				return "/bin/child", nil
			}, func() (int64, error) { return 1700000000, nil }, waitContext)
			if err != nil || id != row {
				t.Fatalf("executed owned zombie rejected: %+v %v", id, err)
			}
		})
	}
}

func TestExecutionCaptureBirthMismatchReadError(t *testing.T) {
	started := time.Unix(1700000001, 0)
	_, err := executionCaptureWith(t.Context(), 42, func(context.Context, int) (Identity, error) { return Identity{StartedAt: started}, nil }, func(context.Context, int) (execproc.ProcessIdentity, error) {
		return execproc.ProcessIdentity{PID: 42, Birth: timefmt.Format(started.Add(time.Millisecond))}, nil
	})
	var read *ReadError
	if !errors.Is(err, ErrReadError) || !errors.As(err, &read) || read.PID != 42 || read.Op == "" {
		t.Fatalf("birth mismatch lost classification and PID: %v", err)
	}
}

func TestLinuxCaptureExecProof(t *testing.T) {
	for _, arm := range []string{"fork-no-exec", "kernel-thread", "zombie-fork-no-exec", "invalid-flags", "wrong-parent", "wrong-group", "changed-birth", "unreadable-stat", "live-exe-denied", "cancelled"} {
		t.Run(arm, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			if arm == "cancelled" {
				cancel()
			}
			reads, waited := 0, false
			_, err := executionCaptureLinuxRows(ctx, 42, func(int) ([]string, error) {
				reads++
				fields := censusFixtureFields("42")
				fields[0], fields[1], fields[6] = "Z", strconv.Itoa(os.Getpid()), "0"
				switch arm {
				case "fork-no-exec":
					// A live fork that has not exec'd can still execve: it waits.
					fields[0], fields[6] = "S", "64"
				case "kernel-thread":
					fields[6] = "2097152"
				case "zombie-fork-no-exec":
					// Died before exec: it can never execve and must not wait.
					fields[6] = "64"
				case "invalid-flags":
					fields[6] = "unknown"
				case "wrong-parent":
					fields[1] = "1"
				case "wrong-group":
					fields[2] = "99"
				case "changed-birth":
					if reads > 1 {
						fields[19] = "101"
					}
				case "unreadable-stat":
					return nil, syscall.EACCES
				case "live-exe-denied":
					fields[0] = "S"
				}
				return fields, nil
			}, func(int) (string, error) { return "", syscall.ENOENT }, func() (int64, error) { return 1700000000, nil }, func(ctx context.Context) error {
				waited = true
				return ctx.Err()
			})
			expected := map[string]error{
				"fork-no-exec": ErrProcessNotExec, "kernel-thread": ErrProcessNotExec, "zombie-fork-no-exec": ErrProcessExited,
				"invalid-flags": ErrReadError,
				"wrong-parent":  ErrReadError, "wrong-group": ErrReadError, "changed-birth": ErrReadError,
				"unreadable-stat": syscall.EACCES, "live-exe-denied": syscall.ENOENT, "cancelled": context.Canceled,
			}[arm]
			if !errors.Is(err, expected) {
				t.Fatalf("%s classification: got %v want %v", arm, err, expected)
			}
			if wantWait := arm == "fork-no-exec"; waited != wantWait {
				t.Fatalf("%s waited=%v want %v", arm, waited, wantWait)
			}
			if arm != "fork-no-exec" && arm != "kernel-thread" && arm != "zombie-fork-no-exec" && arm != "cancelled" {
				var read *ReadError
				if !errors.Is(err, ErrReadError) || !errors.As(err, &read) || read.PID != 42 || read.Op == "" {
					t.Fatalf("Linux read failure not classified: %v", err)
				}
			}
		})
	}
}

func TestLinuxExecFlagsMissing(t *testing.T) {
	err := linuxExecuted(42, make([]string, 6))
	var read *ReadError
	if !errors.Is(err, ErrReadError) || !errors.As(err, &read) || read.PID != 42 || read.Op != "capture exec flags" {
		t.Fatalf("missing flags classification: %v", err)
	}
}

// A killed leader drops /proc/pid/exe while it is still exiting, before the
// kernel marks it Z. The exit flag lets capture wait for the zombie rather
// than report an uncertain identity for a process it owns.
func TestExecutionCaptureLinuxExitingLeader(t *testing.T) {
	started := time.Unix(1700000001, 0)
	row := execproc.ProcessIdentity{PID: 42, ParentPID: os.Getpid(), Group: 42, Birth: timefmt.Format(started), Zombie: true}
	for _, arm := range []string{"exiting-then-zombie", "exiting-birth-changes", "exiting-parent-changes", "exiting-group-changes", "exiting-not-owned", "exiting-never-zombie"} {
		t.Run(arm, func(t *testing.T) {
			ctx := t.Context()
			if arm == "exiting-never-zombie" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
				defer cancel()
			}
			reads := 0
			id, err := executionCaptureLinuxRows(ctx, 42, func(int) ([]string, error) {
				reads++
				fields := censusFixtureFields("42")
				fields[0], fields[1], fields[6] = "S", strconv.Itoa(os.Getpid()), "0"
				if reads > 1 {
					fields[6] = "4" // PF_EXITING
				}
				if arm == "exiting-group-changes" && reads <= 3 {
					// Only the exit loop sees the move to an owned group at the Z read.
					fields[2] = "99"
				}
				if arm == "exiting-not-owned" {
					// Coherent across every read, so only the owned-leader check can refuse it.
					fields[1] = "1"
				}
				if reads > 3 && arm != "exiting-never-zombie" {
					fields[0] = "Z"
					switch arm {
					case "exiting-birth-changes":
						fields[19] = "101"
					case "exiting-parent-changes":
						fields[1] = "1"
					}
				}
				return fields, nil
			}, func(int) (string, error) { return "", syscall.ENOENT }, func() (int64, error) { return 1700000000, nil }, waitContext)
			if arm == "exiting-then-zombie" {
				if err != nil || id != row {
					t.Fatalf("exiting owned leader rejected: %+v %v", id, err)
				}
				return
			}
			var read *ReadError
			if !errors.Is(err, ErrReadError) || !errors.As(err, &read) || read.PID != 42 || !errors.Is(err, syscall.ENOENT) {
				t.Fatalf("%s accepted or lost classification: %+v %v", arm, id, err)
			}
			if arm == "exiting-never-zombie" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("unbounded wait for the zombie: %v", err)
			}
		})
	}
}
