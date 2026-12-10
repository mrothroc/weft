//go:build darwin

package procidentity

import (
	"context"
	"errors"
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

type darwinEvents interface {
	// poll requests a bounded recheck during exit or live argv unavailability:
	// NOTE_EXIT can precede SZOMB, and NOTE_EXEC can precede registration.
	Wait(context.Context, bool) error
	Close() error
}

type darwinWatch func(int) (darwinEvents, error)

func capture(ctx context.Context, pid int) (Identity, error) {
	return captureDarwin(ctx, pid, systemDarwinReader(), watchDarwinProcess)
}

func pendingDarwin(err error) bool {
	return errors.Is(err, ErrProcessNotExec) || errors.Is(err, ErrProcessExiting) || errors.Is(err, ErrProcessArgsUnavailable)
}

const darwinArgsAttempts = 8

func captureDarwin(ctx context.Context, pid int, reader darwinReader, watch darwinWatch) (Identity, error) {
	return captureDarwinWithWait(ctx, pid, reader, watch, waitDarwinState)
}

func captureDarwinWithWait(ctx context.Context, pid int, reader darwinReader, watch darwinWatch, stateWait func(context.Context) error) (Identity, error) {
	identity, _, err := captureDarwinEvidence(ctx, pid, reader, watch, stateWait, false)
	return identity, err
}

func copyDarwinSnapshot(snapshot darwinSnapshot) darwinSnapshot {
	if snapshot.kp != nil {
		kp := *snapshot.kp
		snapshot.kp = &kp
	}
	return snapshot
}

func sameDarwinCapture(a, b darwinSnapshot) bool {
	return a.started.Equal(b.started) && a.kp.Proc.P_pid == b.kp.Proc.P_pid &&
		a.kp.Eproc.Ppid == b.kp.Eproc.Ppid && a.kp.Eproc.Pgid == b.kp.Eproc.Pgid &&
		a.effectiveUID == b.effectiveUID && a.kp.Eproc.Ucred.Uid == b.kp.Eproc.Ucred.Uid &&
		a.kp.Proc.P_flag&darwinSUGID == b.kp.Proc.P_flag&darwinSUGID
}

func captureDarwinEvidence(ctx context.Context, pid int, reader darwinReader, watch darwinWatch, stateWait func(context.Context) error, execution bool) (Identity, darwinSnapshot, error) {
	var started time.Time
	var witness, anchor darwinSnapshot
	var lifecycleOnly error
	recoveringEIO := false
	var lastPending, lastUnavailable error
	var unavailableUID int
	var events darwinEvents
	attempts := 0
	watched, watchUnavailable := false, false
	defer func() {
		if events != nil {
			_ = events.Close()
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			return Identity{}, witness, errors.Join(lastPending, err)
		}
		snapshot, err := readDarwinSnapshot(pid, reader)
		if !started.IsZero() && !snapshot.started.IsZero() && !started.Equal(snapshot.started) {
			return Identity{}, witness, &ReadError{PID: pid, Op: "capture start identity", Err: errors.New("kernel start changed while waiting")}
		}
		if ctx.Err() != nil {
			return Identity{}, witness, errors.Join(lastPending, err, ctx.Err())
		}
		if !snapshot.started.IsZero() {
			if (execution || recoveringEIO) && anchor.kp != nil && !sameDarwinCapture(anchor, snapshot) {
				return Identity{}, witness, &ReadError{PID: pid, Op: "capture kernel evidence", Err: errors.New("topology or credentials changed while capturing")}
			}
			if anchor.kp == nil {
				anchor = copyDarwinSnapshot(snapshot)
			}
			witness = copyDarwinSnapshot(snapshot)
		}
		if lastUnavailable != nil && snapshot.kp != nil && (snapshot.effectiveUID != unavailableUID || int64(snapshot.kp.Eproc.Ucred.Uid) != int64(unavailableUID) || snapshot.kp.Proc.P_flag&darwinSUGID != 0) {
			return Identity{}, witness, &ReadError{PID: pid, Op: "capture arguments unavailable", Err: errors.Join(lastUnavailable, errors.New("credentials changed while waiting"))}
		}
		var identity Identity
		if err == nil {
			// Every live read counts, including the first and registration recheck.
			// At the limit, this snapshot is a final state-only terminal check.
			if attempts >= darwinArgsAttempts {
				return Identity{}, witness, &ReadError{PID: pid, Op: "capture arguments unavailable", Err: errors.Join(lastUnavailable, errors.New("argument read attempt limit reached"))}
			}
			attempts++
			var after darwinSnapshot
			identity, after, err = completeDarwinEvidence(pid, reader, snapshot)
			eioUnavailable := errors.Is(err, ErrProcessArgsUnavailable) && errors.Is(err, unix.EIO)
			if (execution || recoveringEIO || eioUnavailable) && after.kp != nil && !sameDarwinCapture(anchor, after) {
				return Identity{}, witness, &ReadError{PID: pid, Op: "capture kernel evidence", Err: errors.New("topology or credentials changed during argument read")}
			}
			witness = copyDarwinSnapshot(after)
		}
		if ctx.Err() != nil {
			return Identity{}, witness, errors.Join(err, ctx.Err())
		}
		if err == nil && lifecycleOnly != nil {
			return Identity{}, witness, &ReadError{PID: pid, Op: "capture arguments unavailable", Err: lifecycleOnly}
		}
		if execution && (errors.Is(err, ErrProcessExited) || errors.Is(err, ErrProcessExiting) || errors.Is(err, ErrProcessGone)) {
			return identity, witness, err
		}
		if !pendingDarwin(err) {
			return identity, witness, err
		}
		lastPending = err
		if errors.Is(err, ErrProcessArgsUnavailable) {
			if lastUnavailable == nil {
				unavailableUID = snapshot.effectiveUID
			}
			lastUnavailable = err
			if errors.Is(err, unix.EIO) {
				recoveringEIO = true
			}
			if errors.Is(err, unix.ESRCH) {
				lifecycleOnly = err
			}
		}
		if started.IsZero() {
			started = snapshot.started
		}
		if !watched {
			var watchErr error
			events, watchErr = watch(pid)
			watched = true
			watchUnavailable = vanishedDarwinWatch(watchErr)
			if watchErr != nil && !watchUnavailable {
				return Identity{}, witness, &ReadError{PID: pid, Op: "watch process", Err: watchErr}
			}
			continue // Register before rechecking state, closing the missed-exec race.
		}
		if attempts >= darwinArgsAttempts && errors.Is(err, ErrProcessArgsUnavailable) {
			continue // Recheck terminal state once without a ninth argument read.
		}
		var waitErr error
		if watchUnavailable {
			// A missing watch is a wakeup to read kernel lifecycle, never exit proof.
			waitErr = stateWait(ctx)
		} else {
			waitErr = events.Wait(ctx, errors.Is(err, ErrProcessExiting) || errors.Is(err, ErrProcessArgsUnavailable))
		}
		if vanishedDarwinWatch(waitErr) {
			watchUnavailable = true
			continue
		}
		if waitErr != nil {
			if !errors.Is(waitErr, context.Canceled) && !errors.Is(waitErr, context.DeadlineExceeded) {
				waitErr = &ReadError{PID: pid, Op: "watch process", Err: waitErr}
			}
			return Identity{}, witness, errors.Join(err, waitErr)
		}
	}
}

func vanishedDarwinWatch(err error) bool {
	return errors.Is(err, unix.ESRCH) || errors.Is(err, unix.ENOENT)
}

func waitDarwinState(ctx context.Context) error {
	timer := time.NewTimer(25 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type kqueueProcessEvents struct{ fd int }

func watchDarwinProcess(pid int) (darwinEvents, error) {
	if pid < 1 || pid > 1<<31-1 {
		return nil, unix.EINVAL
	}
	fd, err := unix.Kqueue()
	if err != nil {
		return nil, err
	}
	unix.CloseOnExec(fd)
	change := unix.Kevent_t{Ident: uint64(pid), Filter: unix.EVFILT_PROC, Flags: unix.EV_ADD | unix.EV_ENABLE | unix.EV_CLEAR, Fflags: unix.NOTE_EXEC | unix.NOTE_EXIT}
	if _, err := unix.Kevent(fd, []unix.Kevent_t{change}, nil, nil); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return &kqueueProcessEvents{fd: fd}, nil
}

func (e *kqueueProcessEvents) Close() error { return unix.Close(e.fd) }

func (e *kqueueProcessEvents) Wait(ctx context.Context, poll bool) error {
	var events [1]unix.Kevent_t
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		interval := 25 * time.Millisecond
		if deadline, ok := ctx.Deadline(); ok {
			interval = min(interval, max(time.Until(deadline), 0))
		}
		timeout := unix.NsecToTimespec(interval.Nanoseconds())
		n, err := unix.Kevent(e.fd, nil, events[:], &timeout)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if n > 0 {
			if data := events[0].Data; events[0].Flags&unix.EV_ERROR != 0 && data != 0 {
				if data < 0 || data > 1<<31-1 {
					return fmt.Errorf("invalid kqueue error code %d", data)
				}
				return unix.Errno(data)
			}
			return nil
		}
		if poll {
			return nil
		}
	}
}
