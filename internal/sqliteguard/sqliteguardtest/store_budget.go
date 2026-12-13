package sqliteguardtest

import (
	"testing"
	"time"

	"wefthq.dev/weft/internal/sqliteguard"
)

// SetStoreBudgetFromDeadline installs sqliteguard's test-only store budget from
// the test's own deadline. A loaded runner can spend longer than the production
// 5s bound on a cold WAL switch or a detached COMMIT; the test already granted
// a budget, so use it. It is a no-op when the test has no deadline or its
// deadline has already passed (the production bound then applies and the test
// reports its own timeout), and the restore runs from t.Cleanup.
func SetStoreBudgetFromDeadline(t *testing.T) {
	t.Helper()
	deadline, ok := t.Deadline()
	if !ok {
		return
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return
	}
	restore := sqliteguard.SetStoreBudgetForTest(remaining)
	t.Cleanup(restore)
}
