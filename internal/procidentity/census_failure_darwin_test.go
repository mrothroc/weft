//go:build darwin

package procidentity

import (
	"context"
	"errors"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
)

func TestDarwinCensusVanishedRow(t *testing.T) {
	row := *fixtureKinfo(darwinSIDL, 0)
	row.Proc.P_pid = 42
	valid := *fixtureKinfo(2, darwinEXEC)
	valid.Proc.P_pid = 43
	rows, err := darwinCensusRows(t.Context(), []unix.KinfoProc{row, valid}, func(pid int, kp *unix.KinfoProc) (time.Time, error) {
		if pid == 42 {
			return time.Time{}, errors.Join(ErrProcessGone, unix.EIO)
		}
		return darwinStart(pid, kp)
	}, nil)
	if err != nil || len(rows) != 1 || rows[0].PID != 43 {
		t.Fatalf("confirmed-gone row poisoned census: rows=%v err=%v", rows, err)
	}
}

func TestDarwinCensusRowExistence(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		for _, existence := range []error{nil, unix.EPERM, ErrProcessGone} {
			ctx := t.Context()
			row := *fixtureKinfo(darwinSIDL, 0)
			row.Proc.P_pid = 42
			row.Proc.P_starttime.Sec = 0
			if scoped {
				row.Eproc.Pgid = 42
				ctx = execproc.WithProcessCensusScope(ctx, execproc.ProcessCensusScope{Leader: execproc.ProcessIdentity{PID: 42, Group: 42}})
			}
			rows, err := darwinCensusRows(ctx, []unix.KinfoProc{row}, darwinStart, func(int) error { return existence })
			if errors.Is(existence, ErrProcessGone) {
				if err != nil || len(rows) != 0 {
					t.Fatalf("gone row refused: %v %v", rows, err)
				}
			} else if !errors.Is(err, ErrProcessUnverifiable) || (existence != nil && !errors.Is(err, existence)) {
				t.Fatalf("unreadable survivor not classified: %v", err)
			}
		}
	}
}

func TestDarwinCensusTableFailure(t *testing.T) {
	t.Log("CONTROL: whole-table sysctl failure remains fatal")
	for _, cause := range []error{unix.EIO, unix.ESRCH} {
		_, err := darwinCensus(t.Context(), nil, func(context.Context) ([]unix.KinfoProc, error) { return nil, cause }, func(context.Context, []unix.KinfoProc) (*rawCensusSnapshot, error) {
			t.Fatal("decode after table failure")
			return nil, nil
		}, func(context.Context, *rawCensusSnapshot) ([]execproc.ProcessIdentity, error) {
			t.Fatal("projection after table failure")
			return nil, nil
		})
		if !errors.Is(err, cause) || errors.Is(err, ErrProcessUnverifiable) {
			t.Fatalf("global sysctl error misclassified: %v", err)
		}
	}
}

func TestCensusUnverifiableRow(t *testing.T) {
	row := *fixtureKinfo(darwinSIDL, 0)
	row.Proc.P_pid = 42
	_, err := darwinCensusRows(t.Context(), []unix.KinfoProc{row}, func(int, *unix.KinfoProc) (time.Time, error) { return time.Time{}, unix.EIO }, nil)
	assertUnverifiableRow(t, err, 42, unix.EIO)
}

func TestImmediateZombieArgsControl(t *testing.T) {
	t.Log("CONTROL: post-args SZOMB is already classified")
	reader := fixtureReader(fixtureKinfo(2, darwinEXEC))
	reads := 0
	reader.kinfo = func(int) (*unix.KinfoProc, error) {
		reads++
		if reads > 1 {
			return fixtureKinfo(darwinSZOMB, darwinEXEC), nil
		}
		return fixtureKinfo(2, darwinEXEC), nil
	}
	reader.args = func(int) ([]byte, error) { return nil, unix.EIO }
	_, err := probeDarwin(42, reader)
	if !errors.Is(err, ErrProcessExited) || errors.Is(err, ErrReadError) {
		t.Fatalf("lost lifecycle recheck: %v", err)
	}
}

func TestDarwinCensusTopologyControls(t *testing.T) {
	for _, arm := range []string{"escaped-descendant", "foreign", "unscoped", "valid-zombie"} {
		t.Run(arm, func(t *testing.T) {
			parent := *fixtureKinfo(2, darwinEXEC)
			parent.Proc.P_pid = 11
			parent.Eproc.Pgid = 20
			parent.Eproc.Ppid = 10
			row := *fixtureKinfo(darwinSZOMB, darwinEXEC)
			row.Proc.P_pid = 12
			row.Eproc.Pgid = 20
			row.Eproc.Ppid = 11
			if arm == "foreign" || arm == "unscoped" {
				row.Eproc.Ppid = 1
			}
			if arm != "valid-zombie" {
				row.Proc.P_starttime.Sec = 0
			}
			ctx := t.Context()
			if arm != "unscoped" {
				ctx = execproc.WithProcessCensusScope(ctx, execproc.ProcessCensusScope{Leader: execproc.ProcessIdentity{PID: 10, Group: 10}})
			}
			rows, err := darwinCensusRows(ctx, []unix.KinfoProc{row, parent}, darwinStart, nil)
			switch arm {
			case "foreign":
				if err != nil || len(rows) != 1 {
					t.Fatalf("foreign invalid row poisons census: %v %v", rows, err)
				}
			case "valid-zombie":
				if err != nil || len(rows) != 2 || !rows[0].Zombie || rows[0].Birth == "" {
					t.Fatalf("valid zombie evidence lost: %v %v", rows, err)
				}
			default:
				assertUnverifiableRow(t, err, 12, ErrReadError)
			}
		})
	}
}
