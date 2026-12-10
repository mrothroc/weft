package poolbackend

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/poolstore"
)

func TestProcessPortRecordsLaunch(t *testing.T) {
	s, w, now, root := workerFixture(t)
	ctx := t.Context()
	dispatchFixture(t, s, *now, "process", "task")
	offer, err := s.AcquireNext(ctx, poolstore.AcquireNextRequest{
		WorkerSession: w.session, OperationKey: "process", TTL: fixtureTTL,
	})
	if err != nil {
		t.Fatal(err)
	}
	p := daemonproto.WorkerProcessRecordParams{
		Version: 1, Binding: offer.ExecutionRef(root).Binding,
		Host:   daemonproto.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)},
		Record: daemonproto.ProcessLaunchRecord{Nonce: "launch", Phase: "launch_pending"},
	}
	port := Process{Store: s}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := daemonproto.DispatchRequestDigest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := port.Call(ctx, "unsupported", raw); err == nil {
		t.Fatal("unknown method accepted")
	}
	for _, replay := range []bool{false, true} {
		response, err := port.Call(ctx, daemonproto.MethodWorkerProcessRecord, raw)
		if err != nil {
			t.Fatal(err)
		}
		ack, err := daemonproto.DecodeWorkerProcessRecordResult(response)
		if err != nil || ack.Nonce != p.Record.Nonce || ack.Phase != p.Record.Phase || ack.PayloadDigest != digest || ack.Replayed != replay {
			t.Fatalf("record response = %+v, %v", ack, err)
		}
	}
	p.Binding.ExecutionID += "-forged"
	raw, err = json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := port.Call(ctx, daemonproto.MethodWorkerProcessRecord, raw); !errors.Is(err, poolstore.ErrStaleGrant) {
		t.Fatalf("mismatched binding = %v", err)
	}
}
