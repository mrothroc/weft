package procidentity

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
)

func formattingSnapshot(foreign int) *rawCensusSnapshot {
	birth := time.Unix(1234, 567000)
	rows := []rawCensusRow{
		{identity: execproc.ProcessIdentity{PID: 10, Group: 10, ParentPID: 1}, birth: birth},
		{identity: execproc.ProcessIdentity{PID: 11, Group: 11, ParentPID: 10}, birth: birth},
	}
	for i := 0; i < foreign; i++ {
		rows = append(rows, rawCensusRow{identity: execproc.ProcessIdentity{PID: 100 + i, Group: 99, ParentPID: 1}, birth: birth})
	}
	snapshot := &rawCensusSnapshot{rows: rows}
	for _, row := range rows {
		snapshot.topology = append(snapshot.topology, row.identity)
	}
	return snapshot
}
func TestScopedBirthFormattingAllocationBudget(t *testing.T) {
	// AllocsPerRun counts process-wide mallocs. Other correctness fixtures
	// deliberately abandon bounded census callbacks, so measure in a fresh test
	// process rather than weakening the allocation assertion or waiting by sleep.
	if os.Getenv("WEFT_CENSUS_ALLOC_HELPER") != "1" {
		binary, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestScopedBirthFormattingAllocationBudget$", "-test.v")
		cmd.Env = append(os.Environ(), "WEFT_CENSUS_ALLOC_HELPER=1")
		output, err := cmd.CombinedOutput()
		t.Logf("isolated projection allocation measurement:\n%s", output)
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	ctx := execproc.WithProcessCensusScope(t.Context(), execproc.ProcessCensusScope{Leader: execproc.ProcessIdentity{PID: 10, Group: 10}})
	var baseline float64
	for _, n := range []int{0, 100, 1500, 10000} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			snapshot := formattingSnapshot(n)
			calls := 0
			format := func(birth time.Time) string { calls++; return timefmt.Format(birth) }
			rows, err := snapshot.project(ctx, format)
			if err != nil || len(rows) != 2 || calls != 2 {
				t.Fatalf("foreign=%d rows=%v calls=%d err=%v", n, rows, calls, err)
			}
			allocations := testing.AllocsPerRun(20, func() {
				if _, err := snapshot.project(ctx, timefmt.Format); err != nil {
					panic(err)
				}
			})
			if n == 0 {
				baseline = allocations
			} else if allocations != baseline {
				t.Fatalf("foreign=%d allocations=%v baseline=%v", n, allocations, baseline)
			}
			t.Logf("foreign=%d format_calls=%d projection_allocs=%v", n, calls, allocations)
		})
	}
}
func TestRawBirthCompatibilityAndScopeCoverage(t *testing.T) {
	for _, ticks := range []string{"1", "99", "100", "123456"} {
		fields := censusFixtureFields("10")
		fields[1] = "1"
		fields[19] = ticks
		snapshot, err := linuxRawSnapshot(t.Context(), []int{10}, nil, func(int) ([]string, error) { return fields, nil }, func() (int64, error) { return 1000, nil }, nil)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := snapshot.project(t.Context(), timefmt.Format)
		expected, expectedErr := linuxProcessIdentity(10, fields, 1000)
		if err != nil || expectedErr != nil || len(rows) != 1 || rows[0] != expected {
			t.Fatalf("ticks=%s rows=%v expected=%v err=%v", ticks, rows, expected, err)
		}
		scope := execproc.ProcessCensusScope{Leader: expected, Owned: []execproc.ProcessIdentity{expected}}
		calls := 0
		rows, err = snapshot.project(execproc.WithProcessCensusScope(t.Context(), scope), func(time.Time) string { calls++; return "wrong" })
		if err != nil || calls != 0 || rows[0].Birth != expected.Birth {
			t.Fatalf("raw birth reuse: calls=%d rows=%v err=%v", calls, rows, err)
		}
		scope.Owned = append(scope.Owned, execproc.ProcessIdentity{PID: 11, Group: 11})
		if _, err := snapshot.Census(t.Context(), scope); err != execproc.ErrCensusScopeStale {
			t.Fatalf("missing retained coverage accepted: %v", err)
		}
	}
}
func TestRawLinuxForeignReadFailureStaysClosed(t *testing.T) {
	_, err := linuxRawSnapshot(t.Context(), []int{20}, nil, func(int) ([]string, error) { return nil, os.ErrPermission }, func() (int64, error) { return 1000, nil }, func(int) error { return nil })
	assertUnverifiableRow(t, err, 20, os.ErrPermission)
}

func BenchmarkScopedBirthProjection(b *testing.B) {
	for _, n := range []int{0, 100, 1500, 10000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			snapshot := formattingSnapshot(n)
			ctx := execproc.WithProcessCensusScope(context.Background(), execproc.ProcessCensusScope{Leader: execproc.ProcessIdentity{PID: 10, Group: 10}})
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if _, err := snapshot.project(ctx, timefmt.Format); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestRawBirthDoesNotReuseNoncanonicalScopeEncoding(t *testing.T) {
	snapshot := formattingSnapshot(0)
	scope := execproc.ProcessCensusScope{Leader: execproc.ProcessIdentity{PID: 10, Group: 10, Birth: snapshot.rows[0].birth.Format(time.RFC3339Nano)}}
	rows, err := snapshot.Census(t.Context(), scope)
	if err != nil || rows[0].Birth != timefmt.Format(snapshot.rows[0].birth) {
		t.Fatalf("noncanonical scope changed evidence birth: %v %v", rows, err)
	}
}
