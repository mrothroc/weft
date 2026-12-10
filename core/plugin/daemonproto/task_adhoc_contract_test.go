package daemonproto

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func taskAdhocWireFixture(t *testing.T) TaskAdhocParams {
	t.Helper()
	i := TaskAdhocIntent{Version: 1, BindingID: "binding", ReservationID: "reservation", ActorID: "actor", StoreID: "store", Command: json.RawMessage(`{}`), Authority: TaskAdhocAuthority{AuthorityID: "authority", Run: executor.RunBinding{RunID: "run", Attempt: 1, Placement: "adhoc", DispatchedAt: time.Now().UTC(), Lease: executor.LeaseRef{Token: "private-token", Generation: "1"}}, OwnerID: "owner", SourceRoot: t.TempDir(), TaskRef: "opaque-subject", TTLNS: int64(time.Minute), CadenceNS: int64(time.Second)}}
	payload, err := json.Marshal(struct {
		Version int             `json:"version"`
		Kind    string          `json:"kind"`
		Value   TaskAdhocIntent `json:"value"`
	}{1, "reserve", i})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	return TaskAdhocParams{Intent: i, Operation: TaskAdhocOperation{ID: "operation", Kind: "reserve", Digest: hex.EncodeToString(sum[:]), Payload: payload}}
}
func TestTaskAdhocWirePinsAndClosedDecoders(t *testing.T) {
	pins := map[string]string{MethodTaskAdhocContract: "task_adhoc_contract", MethodTaskAdhocReserve: "task_adhoc_reserve", MethodTaskAdhocApply: "task_adhoc_apply", MethodTaskAdhocInspect: "task_adhoc_inspect", MethodTaskAdhocRelease: "task_adhoc_release"}
	if len(pins) != 5 {
		t.Fatal("method collision")
	}
	for got, want := range pins {
		if got != want {
			t.Fatalf("method=%q want %q", got, want)
		}
	}
	p := taskAdhocWireFixture(t)
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys["intent"] == nil || keys["operation"] == nil {
		t.Fatal("request wire keys drifted")
	}
	if _, err := DecodeArchivedTaskAdhocParams(raw); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*TaskAdhocParams){func(p *TaskAdhocParams) { p.Intent.ActorID = "other" }, func(p *TaskAdhocParams) { p.Intent.StoreID = "other" }, func(p *TaskAdhocParams) { p.Intent.Version = 2 }, func(p *TaskAdhocParams) { p.Operation.Digest = "changed" }, func(p *TaskAdhocParams) { p.Intent.Authority.Run.Placement = "pool" }} {
		bad := p
		change(&bad)
		raw, err := json.Marshal(bad)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeArchivedTaskAdhocParams(raw); err == nil {
			t.Fatal("partial or changed reference accepted")
		}
	}
	unknown := append(raw[:len(raw)-1], []byte(`,"unknown":true}`)...)
	if _, err := DecodeArchivedTaskAdhocParams(unknown); err == nil {
		t.Fatal("unknown field accepted")
	}
	if TaskAdhocContractVersion != 2 {
		t.Fatal("contract version drifted")
	}
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`null`), json.RawMessage(`{}`), json.RawMessage(`{"version":2,"supported":true,"store_id":"store","source_root":"/source"}`)} {
		if _, err := DecodeTaskAdhocContractResult(raw); err == nil {
			t.Fatal("missing/incompatible coordination accepted")
		}
	}
	r := TaskAdhocReceipt{Version: 1, OperationID: p.Operation.ID, BindingID: p.Intent.BindingID, ReservationID: p.Intent.ReservationID, TaskRef: p.Intent.Authority.TaskRef, ActorID: p.Intent.ActorID, StoreID: p.Intent.StoreID, Run: p.Intent.Authority.Run, Kind: p.Operation.Kind, Digest: p.Operation.Digest, Phase: "reserved"}
	raw, err = json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeArchivedTaskAdhocReceipt(raw, p)
	if err != nil || !sameTaskReceiptForTest(r, decoded) {
		t.Fatal("receipt roundtrip", err)
	}
	r.Run.Attempt++
	raw, err = json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeArchivedTaskAdhocReceipt(raw, p); err == nil {
		t.Fatal("changed receipt attempt accepted")
	}
}

func sameTaskReceiptForTest(a, b TaskAdhocReceipt) bool {
	return sameEscalationEvents(a.Event, b.Event) && a.Run.Equal(b.Run) && a.Version == b.Version && [10]string{a.OperationID, a.BindingID, a.ReservationID, a.TaskRef, a.ActorID, a.StoreID, a.Kind, a.Digest, a.Phase, a.Refusal} == [10]string{b.OperationID, b.BindingID, b.ReservationID, b.TaskRef, b.ActorID, b.StoreID, b.Kind, b.Digest, b.Phase, b.Refusal}
}
