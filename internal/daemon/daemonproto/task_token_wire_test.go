package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

// TestWorkerLeaseResult_TaskTokenDecodesFromNeutralTag proves the neutral
// task_token wire tag decodes into WorkerLeaseResult.TaskToken and flows through
// ToTaskLease into the in-memory executor.TaskLease.TaskToken. This is the
// receiver side of the host<->plugin daemon stdio worker-lease contract.
func TestWorkerLeaseResult_TaskTokenDecodesFromNeutralTag(t *testing.T) {
	const payload = `{"lease_token":"lt-1","task_id":"task-1","task_spec":{},"task_token":"tok-xyz"}`

	var wire public.WorkerLeaseResult
	if err := json.Unmarshal([]byte(payload), &wire); err != nil {
		t.Fatalf("unmarshal task_token wire payload: %v", err)
	}
	if wire.TaskToken != "tok-xyz" {
		t.Fatalf("WorkerLeaseResult.TaskToken = %q, want tok-xyz", wire.TaskToken)
	}

	lease := wire.ToTaskLease()
	if lease.TaskToken != "tok-xyz" {
		t.Fatalf("ToTaskLease().TaskToken = %q, want tok-xyz", lease.TaskToken)
	}
}

// TestWorkerLeaseResultFromTaskLease_OmitsTaskTokenOnWire proves the producer
// side: converting a plugin lease that carries a TaskToken never emits any
// token key on the wire (local mode never mints one; the field is omitempty and
// WorkerLeaseResultFromTaskLease intentionally does not copy it).
func TestWorkerLeaseResultFromTaskLease_OmitsTaskTokenOnWire(t *testing.T) {
	lease := executor.TaskLease{
		LeaseToken: "lt-1",
		TaskID:     "task-1",
		TaskSpec:   json.RawMessage(`{}`),
		TaskToken:  "should-not-appear",
	}

	wire := public.WorkerLeaseResultFromTaskLease(&lease)
	if wire.TaskToken != "" {
		t.Fatalf("wire lease carried a task token, got %q", wire.TaskToken)
	}

	data, err := json.Marshal(wire)
	if err != nil {
		t.Fatalf("marshal wire lease: %v", err)
	}
	for _, banned := range []string{"task_token", "should-not-appear"} {
		if strings.Contains(string(data), banned) {
			t.Fatalf("wire lease JSON must not carry %q, got %s", banned, data)
		}
	}
}
