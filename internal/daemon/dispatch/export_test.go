package dispatch

import "time"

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
