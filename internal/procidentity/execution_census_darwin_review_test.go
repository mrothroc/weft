//go:build darwin

package procidentity

import (
	"errors"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/execproc"
)

func TestDarwinTransientForeignAndOwnedCensus(t *testing.T) {
	for _, state := range []int8{darwinSIDL, darwinSZOMB} {
		for _, tc := range []struct {
			name    string
			group   int32
			foreign bool
		}{{"foreign", 20, true}, {"own", 10, false}, {"owned_descendant_escape", 20, false}} {
			t.Run(tc.name, func(t *testing.T) {
				row := unix.KinfoProc{}
				row.Proc.P_pid = 11
				row.Proc.P_stat = state
				row.Eproc.Pgid = tc.group
				scope := execproc.ProcessCensusScope{Leader: execproc.ProcessIdentity{PID: 10, Group: 10}}
				if tc.name == "owned_descendant_escape" {
					scope.Owned = []execproc.ProcessIdentity{{PID: 11, Group: 20}}
				}
				ctx := execproc.WithProcessCensusScope(t.Context(), scope)
				rows, err := darwinCensusRows(ctx, []unix.KinfoProc{row}, func(int, *unix.KinfoProc) (time.Time, error) { return time.Time{}, errors.New("incomplete start") }, nil)
				if tc.foreign {
					if err != nil || len(rows) != 0 {
						t.Fatalf("foreign transient poisons execution: %v", err)
					}
				} else if err == nil {
					t.Fatal("own transient admitted drain proof")
				}
			})
		}
	}
}
