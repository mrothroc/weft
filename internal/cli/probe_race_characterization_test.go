package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

// TestProbeRaceCharacterization_ProbeIsWrittenIntoPackageDir PINS THE DEFECT
// described by this task: TestOutcomeLiteralWalkSeesANewFile used to write
// zz_outcome_literal_probe.go into the REAL checked-out package tree and only
// remove it in t.Cleanup. go test runs packages in parallel, so any other
// test that walks the real repository (tools/lint-sql-offset's
// TestRealRepositoryPassesAndIsNonVacuous, the lint-* real-repo tests,
// verify-generated, docregions) could observe the file and then fail with
// "no such file or directory" when the cleanup removed it — intermittent,
// because the window is the duration of the probe test.
//
// The fix made the walk root injectable and moved the probe into a temp copy.
// This test now asserts the INVERTED expectation: the probe is NEVER observed
// in the real package directory. The inverted assertion is the `if got` check
// below; at the characterization commit it asserted `got` was true. The
// mechanism (a tight os.Stat poller resolved from runtime.Caller exactly like
// the probe) and the package directory are unchanged from that commit.
//
// No t.Parallel: this test deliberately runs the existing probe test as a
// subtest and observes that it no longer touches the shared tree.
func TestProbeRaceCharacterization_ProbeIsWrittenIntoPackageDir(t *testing.T) {
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller")
	}
	dir := filepath.Dir(here)
	path := filepath.Join(dir, "zz_outcome_literal_probe.go")

	var (
		mu       sync.Mutex
		observed bool
	)
	stop := make(chan struct{})
	started := make(chan struct{})
	done := make(chan struct{})
	// A tight loop, not a ticker: the probe's write/remove window is short, so a
	// coarse poll can miss it entirely. Spinning on os.Stat from a second P is
	// what makes "never observed" a meaningful assertion.
	go func() {
		defer close(done)
		first := true
		for {
			select {
			case <-stop:
				return
			default:
			}
			if first {
				first = false
				close(started)
			}
			if _, err := os.Stat(path); err == nil {
				mu.Lock()
				observed = true
				mu.Unlock()
			}
		}
	}()
	<-started

	// Run the real probe test (it writes the file and removes it in cleanup).
	t.Run("probe", TestOutcomeLiteralWalkSeesANewFile)

	close(stop)
	<-done

	mu.Lock()
	got := observed
	mu.Unlock()

	if got {
		t.Fatalf("observed %s inside the real package directory during the run; the probe must write into a temp copy, never into the checked-out tree", path)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("probe file %s present after the subtest; err=%v", path, err)
	}
}
