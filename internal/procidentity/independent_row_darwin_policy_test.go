//go:build darwin

package procidentity

import (
	"context"
	"errors"
	"testing"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

func TestM0IndependentDarwinUsesCapturePolicy(t *testing.T) {
	for _, name := range []string{"readable", "same-user-unreadable", "other-user-unreadable", "truncated-argv"} {
		t.Run(name, func(t *testing.T) {
			kp := fixtureKinfo(2, darwinEXEC)
			kp.Proc.P_pid = 42
			kp.Eproc.Ppid = 1
			kp.Eproc.Pgid = 42
			kp.Eproc.Ucred.Uid = 501
			if name == "other-user-unreadable" {
				kp.Eproc.Ucred.Uid = 502
			}
			reader := fixtureReader(kp)
			reader.args = func(int) ([]byte, error) {
				switch name {
				case "same-user-unreadable":
					return nil, unix.EINVAL
				case "other-user-unreadable":
					return nil, unix.EPERM
				case "truncated-argv":
					return []byte("\x01\x00\x00\x00/bin/child\x00"), nil
				default:
					return []byte("\x01\x00\x00\x00/bin/child\x00\x00/bin/child\x00"), nil
				}
			}
			born, err := darwinStart(42, kp)
			if err != nil {
				t.Fatal(err)
			}
			row := execproc.ProcessIdentity{PID: 42, ParentPID: 1, Group: 42, Birth: timefmt.Format(born)}
			watch := func(int) (darwinEvents, error) {
				return &fixtureEvents{wait: func(context.Context, bool) error { return nil }}, nil
			}
			observed := captureIndependentDarwin(t.Context(), row, reader, watch)
			if observed.UID != int64(kp.Eproc.Ucred.Uid) {
				t.Fatal("native user evidence lost", observed)
			}
			switch name {
			case "readable":
				if observed.ReadError != nil || observed.Identity.Exe != "/bin/child" {
					t.Fatal(observed)
				}
			case "same-user-unreadable":
				if !errors.Is(observed.ReadError, ErrProcessArgsUnavailable) || !errors.Is(observed.ReadError, unix.EINVAL) {
					t.Fatal("existing Capture classification not preserved", observed.ReadError)
				}
			default:
				if observed.ReadError == nil {
					t.Fatal("unreadable vector accepted", observed)
				}
			}
		})
	}
}

func TestM0IndependentDarwinSnapshotUID(t *testing.T) {
	var native []unix.KinfoProc
	owners := map[int]int64{42: 501, 43: 502}
	for _, fixture := range []struct {
		pid int32
		uid uint32
	}{{42, 501}, {43, 502}} {
		kp := fixtureKinfo(2, darwinEXEC)
		kp.Proc.P_pid = fixture.pid
		kp.Eproc.Ppid = 1
		kp.Eproc.Pgid = fixture.pid
		kp.Eproc.Ucred.Uid = fixture.uid
		native = append(native, *kp)
	}
	reads := 0
	rows, read, err := independentDarwinPlanWithReader(t.Context(), func(context.Context) ([]unix.KinfoProc, error) { reads++; return native, nil }, func(_ context.Context, row execproc.ProcessIdentity) NativeProcess {
		return NativeProcess{Process: row, UID: owners[row.PID], ReadError: ErrProcessArgsUnavailable}
	}, darwinReader{effectiveUID: func() int { return 501 }})
	if err != nil {
		t.Fatal(err)
	}
	observed, err := independentRows(t.Context(), rows, read, func(int) error { return nil })
	if err != nil || reads != 1 || len(observed) != 2 {
		t.Fatal("native prefix aborted on a row", reads, observed, err)
	}
	for _, row := range observed {
		if row.UID != owners[row.Process.PID] {
			t.Fatal("native snapshot owner lost", row)
		}
		if row.UID == 501 && !errors.Is(row.ReadError, ErrProcessArgsUnavailable) {
			t.Fatal("operator unreadability lost", row)
		}
		if row.UID == 502 && (row.ReadError != nil || row.Identity.Exe != "") {
			t.Fatal("foreign row was probed", row)
		}
	}
}
