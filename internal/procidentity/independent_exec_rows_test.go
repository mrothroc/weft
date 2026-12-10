package procidentity

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLinuxIndependentExecState(t *testing.T) {
	const pid = 42
	fields := make([]string, 20)
	fields[0], fields[1], fields[2], fields[19] = "S", "24", "24", "100"
	for _, tc := range []struct {
		name  string
		flags string
		want  error
	}{
		{"fork pending", "64", ErrProcessNotExec},
		{"exec completed", "0", nil},
		{"kernel thread", "2097216", ErrProcessUnverifiable},
		{"unreadable flags", "?", ErrReadError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields[6] = tc.flags
			row, state := linuxIndependentExecState(pid, fields, 1000)
			if !errors.Is(state, tc.want) {
				t.Fatalf("state = %v, want %v", state, tc.want)
			}
			if state == nil {
				return
			}
			rowError := censusReadError(pid, state, func(int) error { return nil })
			if !errors.Is(rowError, ErrReadError) || !errors.Is(rowError, ErrProcessUnverifiable) || !errors.Is(rowError, tc.want) {
				t.Fatalf("census did not preserve the state and read error: %v", rowError)
			}
			observed := NativeProcess{Process: row, UID: 501, ReadError: rowError}
			if observed.PendingExec() != (tc.want == ErrProcessNotExec) {
				t.Fatalf("pending exec classification = %v for %v", observed.PendingExec(), rowError)
			}
			if observed.PendingExec() {
				identity, argv0, err := holdLinuxPreExec(observed)
				if identity != (Identity{}) || argv0 != "" || !errors.Is(err, ErrProcessNotExec) ||
					!errors.Is(err, ErrReadError) || errors.Is(err, ErrProcessGone) || errors.Is(err, ErrProcessExited) {
					t.Fatalf("Linux pre-exec hold returned identity=%+v argv0=%q error=%v", identity, argv0, err)
				}
				table := IndependentTable{OperatorUID: observed.UID, deadline: time.Now().Add(-time.Second)}
				if _, _, err := table.ResolvePreExec(t.Context(), observed); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("expired inspection deadline: %v", err)
				}
			}
			observed.ReadError = censusReadError(pid, errors.Join(state, ErrReadError), func(int) error { return nil })
			if observed.PendingExec() {
				t.Fatal("pending exec masked another read failure")
			}
		})
	}
}
