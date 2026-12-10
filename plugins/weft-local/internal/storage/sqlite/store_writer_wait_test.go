package sqlite

import (
	"testing"

	"wefthq.dev/weft/core/testutil/fixturephase"
)

// The worker-hardening fixture derives its real-time lease from the longest a
// store write may wait for the writer lock. Pin that bound to the pragma this
// store actually sets on its connections.
func TestStoreWriterWaitMatchesBusyTimeout(t *testing.T) {
	store := newTestStore(t)
	var millis int64
	if err := store.DB().QueryRowContext(t.Context(), "PRAGMA busy_timeout").Scan(&millis); err != nil {
		t.Fatal(err)
	}
	if millis != fixturephase.StoreWriterWait.Milliseconds() {
		t.Fatalf("store busy_timeout=%dms, fixturephase.StoreWriterWait=%s", millis, fixturephase.StoreWriterWait)
	}
}
