package queuepayload

import (
	"encoding/json"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

// Pins the converted decoder on both branches; the supplied row token is
// deliberately distinct so this cannot pass by incidental identity equality.
func TestDecodeQueueLeaseTaskTokenCharacterization(t *testing.T) {
	for _, raw := range []string{`{"task_spec":{"prompt":"work"},"required_engine":"engine"}`, `not-json`} {
		rec := &sqlite.QueueLeaseRecord{Run: poolidentity.Binding("different-token", "7"), RowID: "queue-row", TaskID: "actual-task", LeaseToken: "different-token", LeaseGeneration: "7", RawPayload: json.RawMessage(raw)}
		lease, err := DecodeQueueLease(rec)
		if err != nil || lease.TaskID != "actual-task" || lease.LeaseToken != "different-token" || lease.LeaseGeneration != "7" {
			t.Fatalf("decoder did not carry opaque ref: %+v %v", lease, err)
		}
	}
	if _, err := DecodeQueueLease(nil); err == nil {
		t.Fatal("nil row accepted")
	}
}
