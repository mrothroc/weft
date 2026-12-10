//go:build darwin

package procidentity

import (
	"errors"
	"fmt"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestProbeExitedUnreaped(t *testing.T) {
	child := exec.Command("/usr/bin/true")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if child.Process != nil && child.Process.Pid > 1 {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})
	if child.Process == nil || child.Process.Pid <= 1 {
		t.Fatal("unsafe probe fixture pid")
	}
	pid := child.Process.Pid
	// Wait for kernel state, not a guessed lifetime; leave the child unreaped.
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
		if err != nil {
			t.Fatal(err)
		}
		if kp.Proc.P_stat == 5 { // SDK SZOMB: awaiting collection by parent.
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("owned child did not reach unreaped SZOMB")
		case <-tick.C:
		}
	}
	if err := unix.Kill(pid, 0); err != nil {
		t.Fatalf("zombie must still hold its PID: %v", err)
	}
	_, err := Probe(pid)
	if !errors.Is(err, ErrProcessExited) || errors.Is(err, ErrProcessGone) || errors.Is(err, ErrReadError) {
		t.Fatalf("unreaped zombie: got %v, want Exited distinct from Gone", err)
	}
	var state *ProcessStateError
	var read *ReadError
	if !errors.As(err, &state) || state.Identity.StartedAt.IsZero() || errors.As(err, &read) {
		t.Fatalf("unreaped zombie must have typed exit/start evidence, not ReadError: %v", err)
	}
}

func fixtureKinfo(state int8, flags int32) *unix.KinfoProc {
	kp := &unix.KinfoProc{}
	kp.Proc.P_stat = state
	kp.Proc.P_flag = flags
	kp.Proc.P_starttime = unix.Timeval{Sec: 1_700_000_000, Usec: 123456}
	return kp
}

func fixtureReader(kp *unix.KinfoProc) darwinReader {
	return darwinReader{
		kinfo:        func(int) (*unix.KinfoProc, error) { return kp, nil },
		args:         func(int) ([]byte, error) { return []byte("\x01\x00\x00\x00/bin/child\x00"), nil },
		readError:    func(_ int, err error) error { return err },
		effectiveUID: func() int { return 501 },
	}
}

func assertState(t *testing.T, reader darwinReader, want error) {
	t.Helper()
	id, err := probeDarwin(42, reader)
	if !errors.Is(err, want) || errors.Is(err, ErrProcessGone) || !id.StartedAt.IsZero() {
		t.Fatalf("got identity=%+v error=%v, want typed %v without live success/Gone", id, err, want)
	}
	var state *ProcessStateError
	var read *ReadError
	if !errors.As(err, &state) || state.Identity.StartedAt.IsZero() || errors.As(err, &read) {
		t.Fatalf("missing partial state evidence or confused read error: %v", err)
	}
}

func TestProbeDarwinExited(t *testing.T) {
	// Exited takes precedence even when the child never exec'd.
	assertState(t, fixtureReader(fixtureKinfo(5, 0)), ErrProcessExited)
}

func TestProbeDarwinExiting(t *testing.T) {
	assertState(t, fixtureReader(fixtureKinfo(2, 0x2000)), ErrProcessExiting)
}

func TestProbeDarwinNotExec(t *testing.T) {
	reader := fixtureReader(fixtureKinfo(2, 0))
	reader.args = func(int) ([]byte, error) { t.Fatal("read inherited pre-exec argv"); return nil, nil }
	assertState(t, reader, ErrProcessNotExec)
}

func TestProbeDarwinGone(t *testing.T) {
	reader := fixtureReader(nil)
	reader.kinfo = func(int) (*unix.KinfoProc, error) { return nil, unix.EIO }
	reader.readError = func(int, error) error { return ErrProcessGone }
	_, err := probeDarwin(42, reader)
	if !errors.Is(err, ErrProcessGone) || errors.Is(err, ErrProcessExited) {
		t.Fatalf("got %v, want Gone distinct from Exited", err)
	}
}

func TestProbeDarwinReadError(t *testing.T) {
	for _, errno := range []error{unix.EINVAL, unix.EIO, unix.EPERM} {
		t.Run(errno.Error(), func(t *testing.T) {
			reader := fixtureReader(fixtureKinfo(2, 0x4000))
			reads := 0
			reader.args = func(int) ([]byte, error) { reads++; return nil, errno }
			_, err := probeDarwin(42, reader)
			var read *ReadError
			if !errors.As(err, &read) || !errors.Is(err, ErrReadError) || !errors.Is(err, errno) || reads != 1 {
				t.Fatalf("got %v reads=%d, want one typed read failure preserving %v", err, reads, errno)
			}
			for _, state := range []error{ErrProcessGone, ErrProcessExited, ErrProcessExiting, ErrProcessNotExec} {
				if errors.Is(err, state) {
					t.Fatalf("live sysctl error classified as %v: %v", state, err)
				}
			}
		})
	}
}

func TestProbeDarwinReadRace(t *testing.T) {
	for _, readErr := range []error{nil, unix.EINVAL, unix.EIO, unix.EPERM} {
		t.Run(fmt.Sprint(readErr), func(t *testing.T) {
			reader := fixtureReader(fixtureKinfo(2, 0x4000))
			reads := 0
			reader.kinfo = func(int) (*unix.KinfoProc, error) {
				reads++
				if reads > 1 {
					return fixtureKinfo(5, 0x6000), nil
				}
				return fixtureKinfo(2, 0x4000), nil
			}
			if readErr != nil {
				reader.args = func(int) ([]byte, error) { return nil, readErr }
			}
			assertState(t, reader, ErrProcessExited)
		})
	}
}

func TestProbeDarwinCoherence(t *testing.T) {
	reader := fixtureReader(fixtureKinfo(2, 0x4000))
	reads := 0
	reader.kinfo = func(int) (*unix.KinfoProc, error) {
		reads++
		kp := fixtureKinfo(2, 0x4000)
		if reads > 1 {
			kp.Proc.P_starttime.Usec++
		}
		return kp, nil
	}
	if _, err := probeDarwin(42, reader); err == nil {
		t.Fatal("accepted two different start stamps within Matches tolerance")
	}
}

func TestProbeDarwinMalformedIdentity(t *testing.T) {
	for _, raw := range [][]byte{nil, {1, 0}, []byte("\x01\x00\x00\x00unterminated"), {1, 0, 0, 0, 0}} {
		t.Run(fmt.Sprintf("%x", raw), func(t *testing.T) {
			reader := fixtureReader(fixtureKinfo(2, 0x4000))
			reader.args = func(int) ([]byte, error) { return raw, nil }
			_, err := probeDarwin(42, reader)
			var read *ReadError
			if !errors.As(err, &read) {
				t.Fatalf("malformed argv accepted: %v", err)
			}
		})
	}
	reader := fixtureReader(fixtureKinfo(2, 0x4000))
	reader.kinfo = func(int) (*unix.KinfoProc, error) { return &unix.KinfoProc{}, nil }
	if _, err := probeDarwin(42, reader); err == nil {
		t.Fatal("zero kernel start accepted")
	}
}

func TestProbeDarwinFailedRecheck(t *testing.T) {
	reader := fixtureReader(fixtureKinfo(2, 0x4000))
	reads := 0
	reader.kinfo = func(int) (*unix.KinfoProc, error) {
		reads++
		if reads == 1 {
			return fixtureKinfo(2, 0x4000), nil
		}
		return nil, unix.EPERM
	}
	reader.args = func(int) ([]byte, error) { return nil, unix.EINVAL }
	_, err := probeDarwin(42, reader)
	if !errors.Is(err, unix.EINVAL) || !errors.Is(err, unix.EPERM) || errors.Is(err, ErrProcessExited) || errors.Is(err, ErrProcessGone) {
		t.Fatalf("failed recheck lost causes or claimed exit: %v", err)
	}
}

func TestProbeDarwinArgsUnavailableEligibility(t *testing.T) {
	for _, arm := range []string{"eligible", "EIO", "EPERM", "ENOMEM", "decode-empty", "decode-corrupt", "decode-truncated", "changed-start", "changed-child-UID", "changed-caller-UID", "other-UID", "SUGID-before", "SUGID-after", "Exited", "Exiting", "NotExec", "SIDL", "kinfo-EINVAL"} {
		t.Run(arm, func(t *testing.T) {
			before := fixtureKinfo(2, darwinEXEC)
			before.Eproc.Ucred.Uid = 501
			after := *before
			uid := 501
			switch arm {
			case "other-UID":
				before.Eproc.Ucred.Uid = 502
				after.Eproc.Ucred.Uid = 502
			case "changed-child-UID":
				after.Eproc.Ucred.Uid = 502
			case "changed-start":
				after.Proc.P_starttime.Usec++
			case "SUGID-before":
				before.Proc.P_flag |= darwinSUGID
			case "SUGID-after":
				after.Proc.P_flag |= darwinSUGID
			case "Exited":
				after.Proc.P_stat = darwinSZOMB
			case "Exiting":
				after.Proc.P_flag |= darwinWEXIT
			case "NotExec":
				after.Proc.P_flag = 0
			case "SIDL":
				after.Proc.P_stat = darwinSIDL
			}
			reader := fixtureReader(before)
			reader.effectiveUID = func() int { return uid }
			snapshots, args := 0, 0
			reader.kinfo = func(int) (*unix.KinfoProc, error) {
				snapshots++
				if snapshots == 1 {
					return before, nil
				}
				if arm == "kinfo-EINVAL" {
					return nil, unix.EINVAL
				}
				return &after, nil
			}
			reader.args = func(int) ([]byte, error) {
				args++
				switch arm {
				case "changed-caller-UID":
					uid = 502
				case "EIO":
					return nil, unix.EIO
				case "EPERM":
					return nil, unix.EPERM
				case "ENOMEM":
					return nil, unix.ENOMEM
				case "decode-empty":
					// Well formed, but the executable path is empty: caught mid-exec.
					return []byte("\x01\x00\x00\x00\x00/bin/sh\x00"), nil
				case "decode-corrupt":
					return []byte("malformed"), nil
				case "decode-truncated":
					return []byte("\x01\x00"), nil
				}
				return nil, unix.EINVAL
			}
			id, err := probeDarwin(42, reader)
			want := ErrReadError
			switch arm {
			case "eligible", "EIO", "decode-empty":
				want = ErrProcessArgsUnavailable
			case "Exited":
				want = ErrProcessExited
			case "Exiting":
				want = ErrProcessExiting
			case "NotExec", "SIDL":
				want = ErrProcessNotExec
			}
			if !errors.Is(err, want) || !id.StartedAt.IsZero() || args != 1 {
				t.Fatalf("eligibility %s: want %v, got identity=%+v error=%v argv calls=%d", arm, want, id, err, args)
			}
			for _, other := range []error{ErrProcessArgsUnavailable, ErrProcessGone, ErrProcessExited, ErrProcessExiting, ErrProcessNotExec, ErrReadError, ErrUnsupported} {
				if other != want && errors.Is(err, other) {
					t.Fatalf("%s confused with %v: %v", arm, other, err)
				}
			}
			if arm == "eligible" {
				var state *ProcessStateError
				if !errors.Is(err, unix.EINVAL) || !errors.As(err, &state) || state.Identity.StartedAt.IsZero() || state.Identity.Exe != "" {
					t.Fatalf("lost unavailable partial identity/cause: %v", err)
				}
			}
		})
	}
}
