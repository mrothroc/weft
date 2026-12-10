//go:build darwin

package procidentity

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type fixtureEvents struct {
	wait   func(context.Context, bool) error
	closed bool
}

func (e *fixtureEvents) Wait(ctx context.Context, poll bool) error { return e.wait(ctx, poll) }
func (e *fixtureEvents) Close() error                              { e.closed = true; return nil }

func TestCaptureDarwinTransitions(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state int8
		flags int32
		want  error
	}{
		{"NotExec-to-exec", 2, 0x4000, nil},
		{"NotExec-to-exit", 5, 0, ErrProcessExited},
		{"Exiting-to-exit", 5, 0x6000, ErrProcessExited},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kp := fixtureKinfo(2, 0)
			if tc.name == "Exiting-to-exit" {
				kp.Proc.P_flag = 0x6000
			}
			reader := fixtureReader(kp)
			reader.kinfo = func(int) (*unix.KinfoProc, error) { return kp, nil }
			argReads, waits, watches := 0, 0, 0
			reader.args = func(int) ([]byte, error) {
				argReads++
				if kp.Proc.P_flag&0x4000 == 0 || kp.Proc.P_stat == 5 {
					t.Fatal("argv read before exec or after exit")
				}
				return []byte("\x01\x00\x00\x00/bin/exec-child\x00"), nil
			}
			events := &fixtureEvents{wait: func(_ context.Context, poll bool) error {
				waits++
				if poll != (tc.name == "Exiting-to-exit") {
					t.Fatalf("wrong event/state wait mode: %v", poll)
				}
				kp = fixtureKinfo(tc.state, tc.flags)
				return nil
			}}
			watch := func(int) (darwinEvents, error) { watches++; return events, nil }
			id, err := captureDarwin(t.Context(), 42, reader, watch)
			if tc.want == nil {
				if err != nil || id.Exe != "/bin/exec-child" || argReads != 1 {
					t.Fatalf("exec capture: %+v %v args=%d", id, err, argReads)
				}
			} else if !errors.Is(err, tc.want) || errors.Is(err, ErrProcessGone) || argReads != 0 {
				t.Fatalf("exit capture: %+v %v args=%d", id, err, argReads)
			}
			if waits != 1 || watches != 1 || !events.closed {
				t.Fatalf("event lifecycle waits=%d watches=%d closed=%v", waits, watches, events.closed)
			}
		})
	}
}

func TestCaptureDarwinRegistrationRace(t *testing.T) {
	for _, flags := range []int32{0x4000, 0} {
		t.Run(fmt.Sprint(flags), func(t *testing.T) {
			kp := fixtureKinfo(2, 0)
			reader := fixtureReader(kp)
			reader.kinfo = func(int) (*unix.KinfoProc, error) { return kp, nil }
			events := &fixtureEvents{wait: func(context.Context, bool) error { t.Fatal("missed transition during registration"); return nil }}
			watch := func(int) (darwinEvents, error) {
				kp = fixtureKinfo(2, flags)
				if flags == 0 {
					kp.Proc.P_stat = 5
				}
				return events, nil
			}
			id, err := captureDarwin(t.Context(), 42, reader, watch)
			if flags != 0 && (err != nil || id.Exe == "") {
				t.Fatalf("lost exec: %+v %v", id, err)
			}
			if flags == 0 && !errors.Is(err, ErrProcessExited) {
				t.Fatalf("lost exit: %v", err)
			}
			if !events.closed {
				t.Fatal("event source leaked")
			}
		})
	}
}

func TestCaptureDarwinCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	reader := fixtureReader(fixtureKinfo(2, 0))
	events := &fixtureEvents{wait: func(context.Context, bool) error { cancel(); return ctx.Err() }}
	_, err := captureDarwin(ctx, 42, reader, func(int) (darwinEvents, error) { return events, nil })
	if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrProcessNotExec) || !events.closed {
		t.Fatalf("lost cancellation/state or source: %v closed=%v", err, events.closed)
	}
}

func TestCaptureDarwinReusedPID(t *testing.T) {
	kp := fixtureKinfo(2, 0)
	reader := fixtureReader(kp)
	reader.kinfo = func(int) (*unix.KinfoProc, error) { return kp, nil }
	events := &fixtureEvents{wait: func(context.Context, bool) error {
		kp = fixtureKinfo(2, 0x4000)
		kp.Proc.P_starttime.Usec++
		return nil
	}}
	if _, err := captureDarwin(t.Context(), 42, reader, func(int) (darwinEvents, error) { return events, nil }); err == nil {
		t.Fatal("adopted replacement PID during first-exec wait")
	}
}

func TestCaptureDarwinReadError(t *testing.T) {
	reader := fixtureReader(fixtureKinfo(2, 0x4000))
	reader.args = func(int) ([]byte, error) { return nil, unix.EINVAL }
	_, err := captureDarwin(t.Context(), 42, reader, func(int) (darwinEvents, error) { t.Fatal("retried live sysctl error as transition"); return nil, nil })
	var read *ReadError
	if !errors.As(err, &read) || !errors.Is(err, unix.EINVAL) {
		t.Fatalf("lost ReadError: %v", err)
	}
}

func TestCaptureDarwinDeadline(t *testing.T) {
	reader := fixtureReader(fixtureKinfo(2, 0))
	events := &fixtureEvents{wait: func(context.Context, bool) error { return context.DeadlineExceeded }}
	_, err := captureDarwin(t.Context(), 42, reader, func(int) (darwinEvents, error) { return events, nil })
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrProcessNotExec) || !events.closed {
		t.Fatalf("lost wait deadline/state: %v", err)
	}
}

// A disappearing event registration is only a wakeup to recheck kernel state.
func TestCaptureDarwinWatchDisappeared(t *testing.T) {
	for _, phase := range []string{"registration", "wait"} {
		for _, errno := range []error{unix.ESRCH, unix.ENOENT} {
			for _, terminal := range []string{"Exited", "Gone", "StillExiting", "ReadError", "ReusedPID"} {
				t.Run(fmt.Sprintf("%s/%s/%s", phase, errno, terminal), func(t *testing.T) {
					kp := fixtureKinfo(2, darwinEXEC|darwinWEXIT)
					reader := fixtureReader(kp)
					transitioned, reads := false, 0
					reader.kinfo = func(int) (*unix.KinfoProc, error) {
						if !transitioned {
							return kp, nil
						}
						reads++
						switch terminal {
						case "Gone":
							return nil, unix.ESRCH
						case "ReadError":
							return nil, unix.EPERM
						case "StillExiting":
							if reads == 1 {
								return kp, nil
							}
						}
						after := fixtureKinfo(darwinSZOMB, darwinEXEC|darwinWEXIT)
						if terminal == "ReusedPID" {
							after.Proc.P_starttime.Usec++
						}
						return after, nil
					}
					reader.readError = func(_ int, err error) error {
						if errors.Is(err, unix.ESRCH) {
							return ErrProcessGone
						}
						return err
					}
					events := &fixtureEvents{wait: func(context.Context, bool) error { transitioned = true; return errno }}
					watch := func(int) (darwinEvents, error) {
						if phase == "registration" {
							transitioned = true
							return nil, errno
						}
						return events, nil
					}
					_, err := captureDarwin(t.Context(), 42, reader, watch)
					want := ErrProcessExited
					if terminal == "Gone" {
						want = ErrProcessGone
					}
					if terminal == "ReadError" || terminal == "ReusedPID" {
						want = ErrReadError
					}
					if !errors.Is(err, want) || errors.Is(err, errno) || errors.Is(err, ErrProcessExiting) {
						t.Fatalf("watch disappearance must resolve through kernel state: want %v, got %v", want, err)
					}
					if phase == "wait" && !events.closed {
						t.Fatal("event source leaked")
					}
				})
			}
		}
	}
}

func TestCaptureDarwinWatchOtherError(t *testing.T) {
	reader := fixtureReader(fixtureKinfo(2, darwinEXEC|darwinWEXIT))
	_, err := captureDarwin(t.Context(), 42, reader, func(int) (darwinEvents, error) { return nil, unix.EPERM })
	if !errors.Is(err, ErrReadError) || !errors.Is(err, unix.EPERM) {
		t.Fatalf("lost genuine watch error: %v", err)
	}
}

func unavailableReader() darwinReader {
	kp := fixtureKinfo(2, darwinEXEC)
	kp.Eproc.Ucred.Uid = 501
	reader := fixtureReader(kp)
	reader.args = func(int) ([]byte, error) { return nil, unix.EINVAL }
	return reader
}

func TestCaptureDarwinArgsUnavailableSuccess(t *testing.T) {
	for _, failures := range []int{1, 2, 6, 7} {
		t.Run(fmt.Sprint(failures), func(t *testing.T) {
			reader := unavailableReader()
			reads, waits := 0, 0
			reader.args = func(int) ([]byte, error) {
				reads++
				if reads <= failures {
					return nil, unix.EINVAL
				}
				return []byte("\x01\x00\x00\x00/bin/ready\x00"), nil
			}
			events := &fixtureEvents{wait: func(_ context.Context, poll bool) error {
				waits++
				if !poll {
					t.Fatal("unavailable args must allow bounded missed-event recheck")
				}
				return nil // Injected NOTE_EXEC or bounded state tick.
			}}
			id, err := captureDarwin(t.Context(), 42, reader, func(int) (darwinEvents, error) { return events, nil })
			if err != nil || id.Exe != "/bin/ready" || reads != failures+1 || !events.closed || waits != max(failures-1, 0) {
				t.Fatalf("unavailable capture did not recover: id=%+v err=%v reads=%d waits=%d closed=%v", id, err, reads, waits, events.closed)
			}
		})
	}
}

func TestCaptureDarwinArgsUnavailableExhaustion(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	reader := unavailableReader()
	reads, snapshots := 0, 0
	kinfo := reader.kinfo
	reader.kinfo = func(pid int) (*unix.KinfoProc, error) { snapshots++; return kinfo(pid) }
	reader.args = func(int) ([]byte, error) {
		reads++
		// Always EINVAL, including the mutant's ninth attempt. Stop the mutant
		// through context as soon as its work ceiling is visibly breached.
		if reads > 8 {
			cancel()
		}
		return nil, unix.EINVAL
	}
	events := &fixtureEvents{wait: func(context.Context, bool) error { return nil }}
	_, err := captureDarwin(ctx, 42, reader, func(int) (darwinEvents, error) { return events, nil })
	if reads != 8 {
		t.Fatalf("argv ceiling: got %d attempts, want exactly 8 (error=%v)", reads, err)
	}
	if snapshots != 17 {
		t.Fatalf("want 16 coherence reads plus final state-only recheck, got %d", snapshots)
	}
	if !errors.Is(err, ErrReadError) || !errors.Is(err, ErrProcessArgsUnavailable) || !errors.Is(err, unix.EINVAL) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || !events.closed {
		t.Fatalf("exhaustion must be fatal with class/cause retained: %v closed=%v", err, events.closed)
	}
}

func TestCaptureDarwinArgsUnavailableContext(t *testing.T) {
	for _, arm := range []string{"cancel", "deadline"} {
		t.Run(arm, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			reader := unavailableReader()
			reads := 0
			reader.args = func(int) ([]byte, error) { reads++; return nil, unix.EINVAL }
			cause := context.Canceled
			if arm == "deadline" {
				cause = context.DeadlineExceeded
			}
			events := &fixtureEvents{wait: func(context.Context, bool) error {
				if arm == "cancel" {
					cancel()
				}
				return cause
			}}
			_, err := captureDarwin(ctx, 42, reader, func(int) (darwinEvents, error) { return events, nil })
			if !errors.Is(err, cause) || !errors.Is(err, ErrProcessArgsUnavailable) || !errors.Is(err, unix.EINVAL) || reads != 2 || !events.closed {
				t.Fatalf("lost unavailable context: %v reads=%d", err, reads)
			}
		})
	}
}

func TestCaptureDarwinArgsUnavailableChangedCredentials(t *testing.T) {
	for _, arm := range []string{"child-UID", "caller-UID", "SUGID"} {
		t.Run(arm, func(t *testing.T) {
			reader := unavailableReader()
			kp, _ := reader.kinfo(42)
			uid := 501
			reader.effectiveUID = func() int { return uid }
			reads := 0
			reader.args = func(int) ([]byte, error) { reads++; return nil, unix.EINVAL }
			events := &fixtureEvents{wait: func(context.Context, bool) error {
				switch arm {
				case "child-UID":
					kp.Eproc.Ucred.Uid++
				case "caller-UID":
					uid++
				case "SUGID":
					kp.Proc.P_flag |= darwinSUGID
				}
				return nil
			}}
			_, err := captureDarwin(t.Context(), 42, reader, func(int) (darwinEvents, error) { return events, nil })
			if !errors.Is(err, ErrReadError) || reads != 2 || !events.closed {
				t.Fatalf("credential change must refuse before another argv read: %v reads=%d", err, reads)
			}
		})
	}
}

func TestCaptureDarwinArgsUnavailableFinalState(t *testing.T) {
	for _, arm := range []string{"Exited", "Gone", "ReusedPID", "ReadError"} {
		t.Run(arm, func(t *testing.T) {
			reader := unavailableReader()
			kp, _ := reader.kinfo(42)
			reads, snapshots := 0, 0
			reader.args = func(int) ([]byte, error) { reads++; return nil, unix.EINVAL }
			reader.kinfo = func(int) (*unix.KinfoProc, error) {
				snapshots++
				if snapshots <= 16 {
					return kp, nil
				}
				switch arm {
				case "Gone":
					return nil, unix.ESRCH
				case "ReadError":
					return nil, unix.EPERM
				}
				terminal := *kp
				terminal.Proc.P_stat = darwinSZOMB
				if arm == "ReusedPID" {
					terminal.Proc.P_starttime.Usec++
				}
				return &terminal, nil
			}
			reader.readError = func(_ int, err error) error {
				if errors.Is(err, unix.ESRCH) {
					return ErrProcessGone
				}
				return err
			}
			events := &fixtureEvents{wait: func(context.Context, bool) error { return nil }}
			_, err := captureDarwin(t.Context(), 42, reader, func(int) (darwinEvents, error) { return events, nil })
			want := ErrReadError
			switch arm {
			case "Exited":
				want = ErrProcessExited
			case "Gone":
				want = ErrProcessGone
			}
			if !errors.Is(err, want) || reads != 8 || snapshots != 17 || !events.closed {
				t.Fatalf("final state recheck: %v reads=%d snapshots=%d", err, reads, snapshots)
			}
		})
	}
}

// The fixture advances its context deadline at an injected event boundary.
// No wall-clock race determines which read observes cancellation.
type fixtureDeadlineContext struct {
	context.Context
	expired bool
	done    chan struct{}
}

func (c *fixtureDeadlineContext) Err() error {
	if c.expired {
		return context.DeadlineExceeded
	}
	return c.Context.Err()
}
func (c *fixtureDeadlineContext) Done() <-chan struct{} { return c.done }

func TestCaptureDarwinArgsUnavailableDeadlineBoundary(t *testing.T) {
	ctx := &fixtureDeadlineContext{Context: t.Context(), done: make(chan struct{})}
	reader := unavailableReader()
	reads := 0
	reader.args = func(int) ([]byte, error) { reads++; return nil, unix.EINVAL }
	events := &fixtureEvents{wait: func(context.Context, bool) error { ctx.expired = true; close(ctx.done); return nil }}
	_, err := captureDarwin(ctx, 42, reader, func(int) (darwinEvents, error) { return events, nil })
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrProcessArgsUnavailable) || !errors.Is(err, unix.EINVAL) || reads != 2 || !events.closed {
		t.Fatalf("read after deadline boundary: %v reads=%d", err, reads)
	}
}

func TestCaptureDarwinArgsUnavailableTransitions(t *testing.T) {
	for _, arm := range []string{"Exited", "Gone", "Exiting", "ReusedPID", "ReadError", "LostWatch"} {
		t.Run(arm, func(t *testing.T) {
			reader := unavailableReader()
			kp, _ := reader.kinfo(42)
			absent := false
			reader.kinfo = func(int) (*unix.KinfoProc, error) {
				if absent {
					return nil, unix.ESRCH
				}
				return kp, nil
			}
			reader.readError = func(_ int, err error) error {
				if errors.Is(err, unix.ESRCH) {
					return ErrProcessGone
				}
				return err
			}
			reads, waits, fallback := 0, 0, 0
			reader.args = func(int) ([]byte, error) { reads++; return nil, unix.EINVAL }
			events := &fixtureEvents{wait: func(_ context.Context, poll bool) error {
				waits++
				if !poll {
					t.Fatal("transition requires state recheck")
				}
				switch arm {
				case "Gone":
					absent = true
				case "ReadError":
					return unix.EPERM
				case "ReusedPID":
					kp.Proc.P_starttime.Usec++
					kp.Proc.P_stat = darwinSZOMB
				case "Exiting":
					if waits == 1 {
						kp.Proc.P_flag |= darwinWEXIT
					} else {
						kp.Proc.P_stat = darwinSZOMB
					}
				case "LostWatch":
					kp.Proc.P_flag |= darwinWEXIT
					return unix.ESRCH
				default:
					kp.Proc.P_stat = darwinSZOMB
				}
				return nil
			}}
			_, err := captureDarwinWithWait(t.Context(), 42, reader, func(int) (darwinEvents, error) { return events, nil }, func(context.Context) error { fallback++; kp.Proc.P_stat = darwinSZOMB; return nil })
			want := ErrProcessExited
			if arm == "Gone" {
				want = ErrProcessGone
			}
			if arm == "ReadError" || arm == "ReusedPID" {
				want = ErrReadError
			}
			if !errors.Is(err, want) || reads != 2 || !events.closed || (arm == "LostWatch" && fallback != 1) {
				t.Fatalf("unavailable transition %s: %v reads=%d waits=%d fallback=%d", arm, err, reads, waits, fallback)
			}
		})
	}
}
