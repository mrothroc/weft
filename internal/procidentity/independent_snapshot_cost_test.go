//go:build darwin

package procidentity

import (
	"context"
	"errors"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

func TestM0IndependentSnapshotNeverWaitsForExec(t *testing.T) {
	kp := fixtureKinfo(2, darwinEXEC)
	kp.Proc.P_pid = 42
	kp.Eproc.Ppid = 1
	kp.Eproc.Pgid = 42
	kp.Eproc.Ucred.Uid = 501
	reader := fixtureReader(kp)
	args, kernel, watched := 0, 0, 0
	reader.kinfo = func(int) (*unix.KinfoProc, error) { kernel++; return kp, nil }
	reader.args = func(int) ([]byte, error) { args++; return nil, unix.EINVAL }
	born, err := darwinStart(42, kp)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	observed := captureIndependentDarwin(ctx, execproc.ProcessIdentity{PID: 42, ParentPID: 1, Group: 42, Birth: timefmt.Format(born)}, reader, func(int) (darwinEvents, error) {
		watched++
		return &fixtureEvents{wait: func(ctx context.Context, _ bool) error { <-ctx.Done(); return ctx.Err() }}, nil
	})
	if watched != 0 || args != 1 || kernel != 2 || !errors.Is(observed.ReadError, ErrProcessArgsUnavailable) {
		t.Fatalf("snapshot waited/retried: watches=%d args=%d kernel=%d err=%v", watched, args, kernel, observed.ReadError)
	}
}

func TestM0IndependentSnapshotReusesNativePrefix(t *testing.T) {
	kp := fixtureKinfo(2, darwinEXEC)
	kp.Proc.P_pid = 42
	kp.Eproc.Ppid = 1
	kp.Eproc.Pgid = 42
	kp.Eproc.Ucred.Uid = 501
	foreign := *kp
	foreign.Proc.P_pid = 43
	foreign.Eproc.Ucred.Uid = 502
	reader := fixtureReader(kp)
	args, kernel := 0, 0
	reader.kinfo = func(pid int) (*unix.KinfoProc, error) {
		kernel++
		if pid != 42 {
			t.Errorf("foreign kernel detail read: %d", pid)
		}
		return kp, nil
	}
	reader.args = func(pid int) ([]byte, error) {
		args++
		if pid != 42 {
			t.Errorf("foreign argv read: %d", pid)
		}
		return []byte("\x01\x00\x00\x00/bin/child\x00\x00child\x00"), nil
	}
	rows, read, err := independentDarwinPlanWithReader(t.Context(), func(context.Context) ([]unix.KinfoProc, error) { return []unix.KinfoProc{*kp, foreign}, nil }, nil, reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		observed := read(t.Context(), row)
		if observed.ReadError != nil {
			t.Fatal(observed.ReadError)
		}
	}
	if args != 1 || kernel != 1 {
		t.Fatalf("one operator and one foreign row: argv=%d kernel=%d; want 1/1", args, kernel)
	}
	t.Logf("two native rows: detailed argv reads=%d, post-observation kinfo reads=%d, watches=0", args, kernel)
}
