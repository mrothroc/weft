package dispatch

import (
	"os"
	"testing"
	"time"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

// SetDispatchCleanupGraceForTest shrinks the detached dispatch-cleanup budget
// for one test and returns a restore function. The production default is
// dispatchCleanupGraceDefault; only tests call this to cross the grace boundary
// sooner without waiting out the production five seconds.
func SetDispatchCleanupGraceForTest(d time.Duration) (restore func()) {
	previous := dispatchCleanupGrace
	dispatchCleanupGrace = d
	return func() { dispatchCleanupGrace = previous }
}

// DispatchCleanupGraceProductionDefaultForTest returns the production
// dispatchCleanupGrace constant, so a test can assert it independently of any
// in-test override.
func DispatchCleanupGraceProductionDefaultForTest() time.Duration {
	return dispatchCleanupGraceDefault
}

// OpenOutcomeForTest confines publication-loss fixtures to the existing store
// directory and uses the same opaque filename as the foreground publisher.
func OpenOutcomeForTest(t testing.TB, layout runtimepath.Layout, store, id string) (*os.Root, string) {
	t.Helper()
	dir, err := outcomeDirectory(layout, store, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dir.Close(); err != nil {
			t.Error(err)
		}
	})
	return dir, outcomeKey(id) + ".json"
}
