package daemonproto

import (
	"encoding/json"
	"testing"
)

func TestTaskAdhocRequiresSignedV2(t *testing.T) {
	if TaskAdhocContractVersion != 2 || TaskAdhocOperationVersion != 2 {
		t.Fatal("task_adhoc must require the reviewed v2 protocol")
	}
	raw, err := json.Marshal(taskAdhocWireFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeTaskAdhocReserveParams(raw); err == nil {
		t.Fatal("unsigned legacy operation admitted")
	}
}
