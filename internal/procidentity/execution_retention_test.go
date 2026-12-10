package procidentity

import (
	"errors"
	"os"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

func TestRetirementCensusRequiresMissingOwnedPIDRead(t *testing.T) {
	for _, gone := range []bool{true, false} {
		t.Run(map[bool]string{true: "independent_gone", false: "unreadable_live"}[gone], func(t *testing.T) {
			ctx := execproc.WithProcessCensusScope(t.Context(), execproc.ProcessCensusScope{Leader: execproc.ProcessIdentity{PID: 10, Group: 10, Birth: "leader"}, Owned: []execproc.ProcessIdentity{{PID: 11, Group: 11, Birth: "child"}}})
			readMissing := false
			rows, err := linuxCensusRows(ctx, []int{10}, func(pid int) ([]string, error) {
				if pid == 11 {
					readMissing = true
					return nil, os.ErrPermission
				}
				return censusFixtureFields("10"), nil
			}, func() (int64, error) { return 1000, nil }, func(pid int) error {
				if pid != 11 {
					t.Fatalf("unexpected existence probe: %d", pid)
				}
				if gone {
					return ErrProcessGone
				}
				return os.ErrPermission
			})
			if !readMissing {
				t.Fatal("enumeration omission was treated as absence without required PID read")
			}
			if gone {
				if err != nil || len(rows) != 1 || rows[0].PID != 10 {
					t.Fatalf("independent absence proof refused: rows=%+v err=%v", rows, err)
				}
			} else if !errors.Is(err, ErrProcessUnverifiable) || !errors.Is(err, os.ErrPermission) {
				t.Fatalf("unreadable retained PID allowed retirement: rows=%+v err=%v", rows, err)
			}
		})
	}
}
