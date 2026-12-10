package procidentity

import (
	"context"
	"errors"
	"os"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

func censusFixtureFields(group string) []string {
	fields := make([]string, 20)
	fields[0] = "S"
	fields[1] = "1"
	fields[2] = group
	fields[19] = "100"
	return fields
}
func TestLinuxCensusReadsBootOnce(t *testing.T) {
	reads := 0
	rows, err := linuxCensusRows(t.Context(), []int{10, 11}, func(int) ([]string, error) { return censusFixtureFields("99"), nil }, func() (int64, error) { reads++; return 1000, nil }, nil)
	if err != nil || len(rows) != 2 || reads != 1 {
		t.Fatalf("per-census boot read budget: rows=%v err=%v reads=%d", rows, err, reads)
	}
}
func TestLinuxUnreadableForeignAndOwnedCensus(t *testing.T) {
	for _, tc := range []struct {
		name string
		pid  int
	}{{"unknown_parent", 20}, {"own_group", 11}, {"captured_escape", 12}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := execproc.WithProcessCensusScope(context.Background(), execproc.ProcessCensusScope{Leader: execproc.ProcessIdentity{PID: 10, Group: 10}, Owned: []execproc.ProcessIdentity{{PID: 11, Group: 10}, {PID: 12, Group: 12}}})
			_, err := linuxCensusRows(ctx, []int{tc.pid}, func(pid int) ([]string, error) {
				if pid == tc.pid {
					return nil, os.ErrPermission
				}
				return censusFixtureFields("10"), nil
			}, func() (int64, error) { return 1000, nil }, func(int) error { return nil })
			var read *ReadError
			if !errors.Is(err, ErrProcessUnverifiable) || !errors.As(err, &read) || read.PID != tc.pid {
				t.Fatalf("unreadable row classification lost: %v", err)
			}
		})
	}
}

func TestHiddenOwnedPIDAndGroupCannotDisappear(t *testing.T) {
	ctx := execproc.WithProcessCensusScope(t.Context(), execproc.ProcessCensusScope{Leader: execproc.ProcessIdentity{PID: 10, Group: 10}, Owned: []execproc.ProcessIdentity{{PID: 11, Group: 10}}})
	got := censusRequiredPIDs(ctx, nil)
	if len(got) != 2 {
		t.Fatalf("hidden owned identities omitted: %v", got)
	}
	if err := scopedGroupVisibility(ctx, nil, func(int) error { return nil }); err == nil {
		t.Fatal("kernel-live hidden group admitted drain")
	}
	if err := scopedGroupVisibility(ctx, nil, func(int) error { return ErrProcessGone }); err != nil {
		t.Fatal("gone group refused:", err)
	}
}

func TestLinuxCaptureTopologyScopedRows(t *testing.T) {
	for _, present := range []bool{true, false} {
		t.Run(map[bool]string{true: "extra-required-pids", false: "target-absent"}[present], func(t *testing.T) {
			scope := execproc.ProcessCensusScope{Leader: execproc.ProcessIdentity{PID: 10, Group: 10}}
			if present {
				scope.Owned = []execproc.ProcessIdentity{{PID: 11, Group: 10}}
			}
			ctx := execproc.WithProcessCensusScope(t.Context(), scope)
			row, err := linuxCaptureTopology(ctx, 42, func(pid int) ([]string, error) {
				if pid == 42 && !present {
					return nil, ErrProcessGone
				}
				return censusFixtureFields("10"), nil
			}, func() (int64, error) { return 1000, nil }, func(int) error { return nil })
			if present {
				if err != nil || row.PID != 42 {
					t.Fatalf("scope displaced captured pid: row=%+v err=%v", row, err)
				}
			} else if !errors.Is(err, ErrProcessGone) {
				t.Fatalf("foreign row substituted for absent target: row=%+v err=%v", row, err)
			}
		})
	}
}
