package procidentity

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestProbeLinuxExeReadFailure(t *testing.T) {
	for _, tc := range []struct {
		name       string
		exeErr     error
		state      string
		flags      string
		ticks      string
		statErr    error
		gone       bool
		want       error
		cause      error
		statReads  int
		goneChecks int
	}{
		{name: "zombie", exeErr: syscall.ENOENT, state: "Z", flags: "4", ticks: "123", want: ErrProcessExited, cause: syscall.ENOENT, statReads: 1},
		{name: "gone", exeErr: syscall.ENOENT, statErr: syscall.ENOENT, gone: true, want: ErrProcessGone, statReads: 1, goneChecks: 1},
		{name: "exiting", exeErr: syscall.ENOENT, state: "R", flags: "4", ticks: "123", want: ErrProcessExiting, cause: syscall.ENOENT, statReads: 1},
		{name: "live", exeErr: syscall.ENOENT, state: "R", flags: "0", ticks: "123", cause: syscall.ENOENT, statReads: 1},
		{name: "permission", exeErr: syscall.EACCES, cause: syscall.EACCES, goneChecks: 1},
		{name: "bad start", exeErr: syscall.ENOENT, state: "Z", ticks: "bad", cause: strconv.ErrSyntax, statReads: 1},
		{name: "unreadable stat", exeErr: syscall.ENOENT, statErr: syscall.EACCES, cause: syscall.EACCES, statReads: 1, goneChecks: 1},
		{name: "bad flags", exeErr: syscall.ENOENT, state: "R", flags: "bad", ticks: "123", cause: syscall.ENOENT, statReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const pid, boot = 42, 1000
			pathErr := &os.PathError{Op: "readlink", Path: "/proc/42/exe", Err: tc.exeErr}
			statReads, goneChecks := 0, 0
			_, err := probeLinuxWith(pid, func(path string) (string, error) {
				if path != pathErr.Path {
					t.Fatalf("readlink path = %q, want %q", path, pathErr.Path)
				}
				return "", pathErr
			}, func(int) ([]string, error) {
				statReads++
				fields := make([]string, 20)
				fields[0], fields[6], fields[19] = tc.state, tc.flags, tc.ticks
				return fields, tc.statErr
			}, func(pid int, fields []string) (time.Time, error) {
				return processStartFromTicks(pid, fields, boot)
			}, func(pid int, err error) error {
				goneChecks++
				if tc.gone {
					return fmt.Errorf("procidentity: pid %d: %w", pid, ErrProcessGone)
				}
				return err
			})
			for _, kind := range []error{ErrProcessGone, ErrProcessExited, ErrProcessExiting} {
				if errors.Is(err, kind) != (tc.want == kind) {
					t.Errorf("Probe error = %v, errors.Is(%v) = %t, want %t", err, kind, errors.Is(err, kind), tc.want == kind)
				}
			}
			if err == nil || (tc.cause != nil && !errors.Is(err, tc.cause)) {
				t.Errorf("Probe error = %v, want cause %v", err, tc.cause)
			}
			if tc.statErr != nil && !tc.gone && !errors.Is(err, pathErr) {
				t.Errorf("Probe error = %v, want joined readlink cause", err)
			}
			if tc.want == ErrProcessExited || tc.want == ErrProcessExiting {
				var state *ProcessStateError
				if !errors.As(err, &state) {
					t.Errorf("Probe error = %v, want *ProcessStateError", err)
				} else if want := time.Unix(boot+1, int64(230*time.Millisecond)); state.PID != pid ||
					!state.Identity.StartedAt.Equal(want) || !errors.Is(state.Cause, pathErr) {
					t.Errorf("state = %+v, want pid %d, start %v, cause %v", state, pid, want, pathErr)
				}
				if errors.Is(err, ErrReadError) {
					t.Errorf("Probe error = %v, wraps ErrReadError", err)
				}
			}
			if statReads != tc.statReads || goneChecks != tc.goneChecks {
				t.Errorf("stat reads = %d, gone checks = %d, want %d and %d", statReads, goneChecks, tc.statReads, tc.goneChecks)
			}
		})
	}
}
