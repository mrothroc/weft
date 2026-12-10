package daemonproto

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	publicproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/queuecontract"
)

func TestSchedulerAdapterWireBytes(t *testing.T) {
	raw, err := os.ReadFile("../../../core/plugin/daemonproto/conformancetest/testdata/scheduler_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct {
		Name, Kind string
		JSON       json.RawMessage
	}
	if err = json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, v := range vectors {
		t.Run(v.Name, func(t *testing.T) {
			var got any
			switch v.Kind {
			case "item":
				var q queuecontract.WorkItem
				if e := json.Unmarshal(v.JSON, &q); e != nil {
					t.Fatal(e)
				}
				wire := WorkItemToWire(q)
				if !reflect.DeepEqual(q, WorkItemFromWire(wire)) {
					t.Fatal("item round trip")
				}
				got = wire
			case "window":
				var q queuecontract.FrontierWindow
				if e := json.Unmarshal(v.JSON, &q); e != nil {
					t.Fatal(e)
				}
				wire := FrontierWindowToWire(q)
				if !reflect.DeepEqual(q, FrontierWindowFromWire(wire)) {
					t.Fatal("window round trip")
				}
				got = wire
			case "lease":
				var wire publicproto.SchedulerWorkLease
				if e := json.Unmarshal(v.JSON, &wire); e != nil {
					t.Fatal(e)
				}
				q := SchedulerWorkLeaseFromWire(wire)
				if !reflect.DeepEqual(wire, SchedulerWorkLeaseToWire(q)) {
					t.Fatal("lease round trip")
				}
				got = SchedulerWorkLeaseToWire(q)
			case "request":
				var wire publicproto.SchedulerLeaseParams
				if e := json.Unmarshal(v.JSON, &wire); e != nil {
					t.Fatal(e)
				}
				got = publicproto.SchedulerLeaseParams{Version: wire.Version, Window: FrontierWindowToWire(FrontierWindowFromWire(wire.Window))}
			default:
				return
			}
			b, e := json.Marshal(got)
			if e != nil {
				t.Fatal(e)
			}
			var want bytes.Buffer
			if e = json.Compact(&want, v.JSON); e != nil {
				t.Fatal(e)
			}
			if !bytes.Equal(b, want.Bytes()) {
				t.Fatal("adapter changed captured wire bytes")
			}
		})
	}
}
func TestSchedulerAdapterValueIsolation(t *testing.T) {
	for _, q := range []queuecontract.WorkItem{{}, {Payload: json.RawMessage{}, Metadata: map[string]string{}}, {Key: "key", Kind: "kind", Engine: "fixture", Priority: 2, Payload: json.RawMessage(`{"opaque":true}`), Metadata: map[string]string{"opaque": "original"}}} {
		wire := WorkItemToWire(q)
		round := WorkItemFromWire(wire)
		if !reflect.DeepEqual(q, round) {
			t.Fatal("item presence changed")
		}
		if len(q.Payload) > 0 {
			wire.Payload[0] = 'x'
			round.Payload[0] = 'y'
			wire.Metadata["opaque"] = "wire"
			round.Metadata["opaque"] = "round"
			if q.Payload[0] != '{' || q.Metadata["opaque"] != "original" || wire.Payload[0] != 'x' || wire.Metadata["opaque"] != "wire" {
				t.Fatal("item values alias")
			}
		}
	}
	for _, q := range []queuecontract.FrontierWindow{{}, {IDs: []string{}}, {IDs: []string{"original"}}} {
		wire := FrontierWindowToWire(q)
		round := FrontierWindowFromWire(wire)
		if !reflect.DeepEqual(q, round) {
			t.Fatal("window presence changed")
		}
		if len(wire.IDs) > 0 {
			wire.IDs[0] = "wire"
			round.IDs[0] = "round"
			if q.IDs[0] != "original" || wire.IDs[0] != "wire" {
				t.Fatal("window values alias")
			}
		}
	}
	a := publicproto.SchedulerAcquisition{AcquisitionID: "capture", TaskID: "item", RepoRoot: "/root", ProviderNamespace: "provider", Lease: publicproto.SchedulerLeaseRef{Token: "token", Generation: "2"}}
	q := queuecontract.WorkLease{Item: queuecontract.WorkItem{Key: "item"}, Attempt: 3}
	bound := BindLease(a, q)
	if SchedulerAcquisitionFromLease(bound) != a || bound.Item.Key != q.Item.Key || bound.Attempt != q.Attempt || !bound.ExpiresAt.Equal(q.ExpiresAt) {
		t.Fatal("capture/bind changed fields")
	}
}
