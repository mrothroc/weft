package procidentity

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"
)

func TestCapturePollExiting(t *testing.T) {
	started := time.Unix(1700000001, 0)
	sequence := []error{
		&ProcessStateError{PID: 42, Identity: Identity{StartedAt: started}, Kind: ErrProcessExiting},
		&ProcessStateError{PID: 42, Identity: Identity{StartedAt: started}, Kind: ErrProcessExiting},
		&ProcessStateError{PID: 42, Identity: Identity{StartedAt: started}, Kind: ErrProcessExited},
	}
	probes, waits := 0, 0
	_, err := captureWithWait(t.Context(), 42, func(int) (Identity, error) {
		err := sequence[probes]
		probes++
		return Identity{}, err
	}, func(context.Context) error {
		waits++
		return nil
	})
	if !errors.Is(err, ErrProcessExited) || probes != 3 || waits != 2 {
		t.Fatalf("Capture = %v after %d probes, %d waits, want Exited after 3 probes and 2 waits", err, probes, waits)
	}
}

func TestCapturePollDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		defer cancel()
		first := &ProcessStateError{PID: 42, Kind: ErrProcessExiting}
		last := &ProcessStateError{PID: 42, Kind: ErrProcessExiting}
		probes, waits := 0, 0
		_, err := captureWithWait(ctx, 42, func(int) (Identity, error) {
			probes++
			if probes == 1 {
				return Identity{}, first
			}
			return Identity{}, last
		}, func(ctx context.Context) error {
			waits++
			if waits == 1 {
				return nil
			}
			<-ctx.Done()
			return ctx.Err()
		})
		if !errors.Is(err, last) || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrProcessGone) {
			t.Fatalf("Capture = %v, want last Exiting error and DeadlineExceeded", err)
		}
	})
}

func TestCapturePollUnsupported(t *testing.T) {
	probes := 0
	_, err := captureWithWait(t.Context(), 42, func(int) (Identity, error) {
		probes++
		return Identity{}, ErrUnsupported
	}, func(context.Context) error {
		t.Fatal("wait called for unsupported probe")
		return nil
	})
	if !errors.Is(err, ErrUnsupported) || probes != 1 {
		t.Fatalf("Capture = %v after %d probes, want Unsupported after 1 probe", err, probes)
	}
}

func TestCapturePollDefinitiveAnswerAtBound(t *testing.T) {
	started := time.Unix(1700000001, 0)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	probes := 0
	_, err := captureWithWait(ctx, 42, func(int) (Identity, error) {
		probes++
		if probes == 1 {
			return Identity{}, &ProcessStateError{PID: 42, Identity: Identity{StartedAt: started}, Kind: ErrProcessExiting}
		}
		cancel() // the bound expires while the re-probe is answering
		return Identity{}, &ProcessStateError{PID: 42, Identity: Identity{StartedAt: started}, Kind: ErrProcessExited}
	}, func(context.Context) error { return nil })
	if !errors.Is(err, ErrProcessExited) || errors.Is(err, ErrProcessExiting) || errors.Is(err, context.Canceled) {
		t.Fatalf("Capture = %v, want the definitive Exited answer", err)
	}
}

// A PID reaped and reused within one wait must not be reported as the
// process that was exiting: a later answer must keep the exiting start time.
func TestCapturePollIdentityChange(t *testing.T) {
	t1 := time.Unix(1700000001, 0)
	t2 := t1.Add(10 * time.Second)
	exiting := &ProcessStateError{PID: 42, Identity: Identity{StartedAt: t1}, Kind: ErrProcessExiting}
	for _, arm := range []struct {
		name     string
		identity Identity
		err      error
		want     error
	}{
		{name: "live-success-other-start", identity: Identity{StartedAt: t2, Exe: "/reused"}, want: ErrReadError},
		{name: "exited-other-start", err: &ProcessStateError{PID: 42, Identity: Identity{StartedAt: t2}, Kind: ErrProcessExited}, want: ErrReadError},
		{name: "exited-same-start", err: &ProcessStateError{PID: 42, Identity: Identity{StartedAt: t1.Add(10 * time.Millisecond)}, Kind: ErrProcessExited}, want: ErrProcessExited},
		{name: "gone", err: fmt.Errorf("procidentity: pid 42: %w", ErrProcessGone), want: ErrProcessGone},
	} {
		t.Run(arm.name, func(t *testing.T) {
			probes := 0
			identity, err := captureWithWait(t.Context(), 42, func(int) (Identity, error) {
				probes++
				if probes == 1 {
					return Identity{}, exiting
				}
				return arm.identity, arm.err
			}, func(context.Context) error { return nil })
			if !errors.Is(err, arm.want) || (arm.want == ErrProcessGone && errors.Is(err, ErrReadError)) {
				t.Fatalf("Capture = %+v, %v; want %v", identity, err, arm.want)
			}
			if arm.want == ErrReadError && (identity != (Identity{}) || errors.Is(err, ErrProcessExited) || errors.Is(err, ErrProcessGone)) {
				t.Fatalf("identity change accepted: %+v, %v", identity, err)
			}
		})
	}
}
