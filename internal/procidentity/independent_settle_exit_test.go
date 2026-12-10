package procidentity

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSettleExitAcceptsOnlyAKernelReportedEnd(t *testing.T) {
	const pid, uid = 4242, 501
	row := NativeProcess{UID: uid}
	row.Process.PID = pid
	exiting := &ProcessStateError{PID: pid, Kind: ErrProcessExiting}
	open := IndependentTable{OperatorUID: uid, deadline: time.Now().Add(time.Minute)}
	answer := func(err error) func(context.Context, int) (Identity, error) {
		return func(ctx context.Context, got int) (Identity, error) {
			if _, bounded := ctx.Deadline(); !bounded || got != pid {
				t.Fatalf("exit wait for PID %d ran unbounded or for another PID", got)
			}
			return Identity{StartedAt: time.Unix(1, 0)}, err
		}
	}
	for _, end := range []error{ErrProcessExited, ErrProcessGone} {
		if err := open.settleExit(t.Context(), row, answer(end)); !errors.Is(err, end) {
			t.Fatalf("a process reported %v settled as %v", end, err)
		}
	}
	notSettled := func(name string, err error) {
		t.Helper()
		if err == nil || errors.Is(err, ErrProcessGone) || errors.Is(err, ErrProcessExited) {
			t.Fatalf("%s settled the exit: %v", name, err)
		}
	}
	notSettled("a wait that expired while exiting", open.settleExit(t.Context(), row, answer(errors.Join(exiting, context.DeadlineExceeded))))
	notSettled("a live process at the PID", open.settleExit(t.Context(), row, answer(nil)))
	notSettled("a changed start time", open.settleExit(t.Context(), row, answer(&ReadError{PID: pid, Op: "capture exiting process", Err: errors.New("start time changed while the process exited")})))

	never := func(context.Context, int) (Identity, error) {
		t.Fatal("the exit wait ran without a usable bound or owner")
		return Identity{}, ErrProcessGone
	}
	notSettled("a table and caller without a deadline", IndependentTable{OperatorUID: uid}.settleExit(context.Background(), row, never))
	expired := IndependentTable{OperatorUID: uid, deadline: time.Now().Add(-time.Second)}
	if err := expired.settleExit(t.Context(), row, never); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("an expired inspection deadline returned %v", err)
	}
	other := row
	other.UID = uid + 1
	notSettled("a row of another user", open.settleExit(t.Context(), other, never))
	system := row
	system.Process.PID = 1
	notSettled("PID 1", open.settleExit(t.Context(), system, never))
}
