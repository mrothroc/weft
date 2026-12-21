//go:build darwin

package procidentity

import (
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestDetachedProcessFilter(t *testing.T) {
	var base unix.KinfoProc
	base.Proc.P_pid = 42
	base.Proc.P_starttime.Sec = 101
	base.Proc.P_stat = 2
	base.Eproc.Ppid = 1
	base.Eproc.Ucred.Uid = uint32(os.Geteuid()) //nolint:gosec // a user id is never negative on darwin
	copy(base.Proc.P_comm[:], "example")
	for _, tc := range []struct {
		name   string
		change func(*unix.KinfoProc)
		coal   uint64
		want   int
	}{
		{"live", nil, 7, 1},
		{"earlier", func(k *unix.KinfoProc) { k.Proc.P_starttime.Sec = 99 }, 7, 0},
		{"equal", func(k *unix.KinfoProc) { k.Proc.P_starttime.Sec = 100 }, 7, 0},
		{"live parent", func(k *unix.KinfoProc) { k.Eproc.Ppid = 3 }, 7, 0},
		{"other user", func(k *unix.KinfoProc) { k.Eproc.Ucred.Uid++ }, 7, 0},
		{"other coalition", nil, 8, 0},
		{"exited", func(k *unix.KinfoProc) { k.Proc.P_stat = darwinSZOMB }, 7, 0},
		{"exiting", func(k *unix.KinfoProc) { k.Proc.P_flag |= darwinWEXIT }, 7, 0},
		{"reused", nil, 7, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := base
			if tc.change != nil {
				tc.change(&row)
			}
			got, _ := filterDetached([]unix.KinfoProc{row}, time.Unix(100, 0), 7, func(int) uint64 { return tc.coal }, func(int) (*unix.KinfoProc, error) {
				if tc.name == "reused" {
					row.Proc.P_starttime.Sec++
				}
				return &row, nil
			})
			if len(got) != tc.want {
				t.Fatalf("got %+v", got)
			}
		})
	}
	t.Run("sorted partial result", func(t *testing.T) {
		rows := []unix.KinfoProc{base, base, base}
		rows[1].Proc.P_pid = 41
		rows[2].Proc.P_pid = 40
		got, err := filterDetached(rows, time.Unix(100, 0), 7, func(pid int) uint64 {
			if pid == 41 {
				return 0
			}
			return 7
		}, func(pid int) (*unix.KinfoProc, error) { return &rows[42-pid], nil })
		if err == nil || len(got) != 2 || got[0].PID != 40 || got[1].PID != 42 {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
}
