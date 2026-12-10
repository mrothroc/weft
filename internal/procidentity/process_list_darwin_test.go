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

func TestDarwinProcessListFetchAttemptCap(t *testing.T) {
	fetches := 0
	rows, err := fetchDarwinProcessList(t.Context(), func(buf []unix.KinfoProc) (uintptr, error) {
		if buf == nil {
			return unix.SizeofKinfoProc, nil
		}
		fetches++
		// Bound the mutation probe even if production loses its attempt cap.
		if fetches > darwinProcessListMaxAttempts*10 {
			t.Fatal("fetch loop exceeded mutation safety bound")
		}
		return 0, unix.ENOMEM
	}, nil)
	var exhausted *DarwinProcessListIncoherentError
	if rows != nil || !errors.Is(err, unix.ENOMEM) || !errors.As(err, &exhausted) {
		t.Fatalf("rows=%v error=%v; want typed ENOMEM exhaustion", rows, err)
	}
	if fetches != darwinProcessListMaxAttempts || exhausted.Attempts != fetches {
		t.Fatalf("fetches=%d recorded=%d want=%d", fetches, exhausted.Attempts, darwinProcessListMaxAttempts)
	}
	if classified := censusListError(err); classified != err || execproc.IsCensusSnapshotUnavailable(classified) {
		t.Fatalf("ENOMEM exhaustion must remain sticky: %v", classified)
	}
}

// TestDarwinProcessListFetchAbsorbsTableGrowth reproduces the load-sensitive
// failure: the process table grows between the size query and the fetch. The
// fixed five-row slack returned ENOMEM on every attempt and latched the census
// unknown; the scaled headroom absorbs the growth on the first read.
func TestDarwinProcessListFetchAbsorbsTableGrowth(t *testing.T) {
	const queryRows = 100
	const growth = 20
	fetches := 0
	rows, err := fetchDarwinProcessList(t.Context(), func(buf []unix.KinfoProc) (uintptr, error) {
		if buf == nil {
			return queryRows * unix.SizeofKinfoProc, nil
		}
		fetches++
		if len(buf) < queryRows+growth {
			return 0, unix.ENOMEM
		}
		return uintptr((queryRows + growth) * unix.SizeofKinfoProc), nil
	}, nil)
	if err != nil {
		t.Fatalf("table growth of %d rows was not absorbed: %v", growth, err)
	}
	if fetches != 1 {
		t.Fatalf("fetches=%d want=1: scaled headroom should fit the first read", fetches)
	}
	if len(rows) != queryRows+growth {
		t.Fatalf("rows=%d want=%d", len(rows), queryRows+growth)
	}
}

// TestDarwinProcessListFetchGrowthOutrunsHeadroom is the negative control: a
// table that keeps growing past every attempt's headroom still exhausts the
// finite read budget and stays a sticky incoherent error.
func TestDarwinProcessListFetchGrowthOutrunsHeadroom(t *testing.T) {
	const queryRows = 1000
	const tableRows = queryRows * 64
	fetches := 0
	_, err := fetchDarwinProcessList(t.Context(), func(buf []unix.KinfoProc) (uintptr, error) {
		if buf == nil {
			return queryRows * unix.SizeofKinfoProc, nil
		}
		fetches++
		if len(buf) < tableRows {
			return 0, unix.ENOMEM
		}
		return uintptr(tableRows * unix.SizeofKinfoProc), nil
	}, nil)
	var exhausted *DarwinProcessListIncoherentError
	if !errors.As(err, &exhausted) || fetches != darwinProcessListMaxAttempts {
		t.Fatalf("err=%v fetches=%d; want typed exhaustion after %d attempts", err, fetches, darwinProcessListMaxAttempts)
	}
}

func TestDarwinProcessListFetchContext(t *testing.T) {
	for _, when := range []string{"before", "after_size", "after_fetch", "deadline"} {
		t.Run(when, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			want := context.Canceled
			if when == "before" {
				cancel()
			}
			if when == "deadline" {
				var stop context.CancelFunc
				ctx, stop = context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer stop()
				want = context.DeadlineExceeded
			}
			calls, fetches := 0, 0
			_, err := fetchDarwinProcessList(ctx, func(buf []unix.KinfoProc) (uintptr, error) {
				calls++
				if buf == nil {
					if when == "after_size" {
						cancel()
					}
					return unix.SizeofKinfoProc, nil
				}
				fetches++
				if fetches > 1 {
					t.Fatal("retried after cancellation")
				}
				cancel()
				return 0, unix.ENOMEM
			}, nil)
			if !errors.Is(err, want) {
				t.Fatalf("got %v want %v", err, want)
			}
			wantCalls := map[string]int{"before": 0, "deadline": 0, "after_size": 1, "after_fetch": 2}[when]
			if calls != wantCalls {
				t.Fatalf("sysctl calls=%d want=%d", calls, wantCalls)
			}
		})
	}
}

// TestDarwinProcessListFetchRetryAddsHeadroom keeps the retry path covered:
// after an ENOMEM the next attempt reserves more headroom and the eventual
// success still returns the fetched row. The buffer is expected to grow on the
// retry, because the headroom doubles within the attempt cap.
func TestDarwinProcessListFetchRetryAddsHeadroom(t *testing.T) {
	sizes, fetches := 0, 0
	var lengths []int
	rows, err := fetchDarwinProcessList(t.Context(), func(buf []unix.KinfoProc) (uintptr, error) {
		if buf == nil {
			sizes++
			return 2 * unix.SizeofKinfoProc, nil
		}
		fetches++
		lengths = append(lengths, len(buf))
		if len(buf) <= 2 {
			t.Fatal("missing extra slack")
		}
		if fetches == 1 {
			return 0, unix.ENOMEM
		}
		if fetches > 2 {
			t.Fatal("retried after success")
		}
		buf[0].Proc.P_pid = 42
		return unix.SizeofKinfoProc, nil
	}, nil)
	if err != nil || len(rows) != 1 || rows[0].Proc.P_pid != 42 || fetches != 2 || sizes != 2 {
		t.Fatalf("rows=%v err=%v fetches=%d sizes=%d", rows, err, fetches, sizes)
	}
	if lengths[1] <= lengths[0] {
		t.Fatalf("retry did not grow the headroom: %v", lengths)
	}
}
