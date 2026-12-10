package daemonproto

import (
	"encoding/json"
	"reflect"
	"testing"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func TestRenewalWirePreservesLegacyKeys(t *testing.T) {
	oldKeys := []string{"locker_id", "task_id"}
	if got := jsonKeys(t, LockParams{TaskID: "task", LockerID: "holder"}); !reflect.DeepEqual(got, oldKeys) {
		t.Fatalf("unbound lock changed legacy keys: %v", got)
	}
	var oldLock LockParams
	if err := json.Unmarshal([]byte(`{"task_id":"task","locker_id":"holder"}`), &oldLock); err != nil || oldLock.TaskID != "task" || oldLock.LockerID != "holder" || oldLock.Lease != nil {
		t.Fatal("legacy lock decode changed", err)
	}
	var oldLease public.WorkerLeaseResult
	if err := json.Unmarshal([]byte(`{"task_id":"task","lease_token":"old-token"}`), &oldLease); err != nil || oldLease.TaskID != "task" || oldLease.LeaseToken != "old-token" || oldLease.LeaseGeneration != "" {
		t.Fatal("legacy lease decode changed", err)
	}
	assertKeys(t, executor.LeaseRef{Token: "row", Generation: "1"}, []string{"lease_token", "lease_generation"})
}
