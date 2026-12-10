package daemonproto

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func maintenanceWireState(t *testing.T) MaintenanceRequest {
	t.Helper()
	d := strings.Repeat("a", 64)
	return MaintenanceRequest{Version: 1, Session: MaintenanceSession{Target: MaintenanceTarget{OwnerID: "owner", StoreID: "namespace", Root: "/project"}, Plan: MaintenancePlanRef{PlanID: "plan", ManifestDigest: d, Digest: d}, SessionID: "session", Epoch: "0", PrincipalID: ""}, OperationID: "", Sources: []MaintenanceSource{}, Targets: []MaintenanceTarget{}, Limit: 1, Payload: MaintenancePayload{Format: "maintenance-state-v1", Digest: MaintenanceBytesDigest(nil), Data: []byte{}}}
}

func TestMaintenanceSessionWireInventory(t *testing.T) {
	want := []string{"maintenance_session_begin", "maintenance_session_resume", "maintenance_session_state", "maintenance_source_inventory", "maintenance_snapshot", "maintenance_progress"}
	if !reflect.DeepEqual(MaintenanceMethods(), want) {
		t.Fatal("method inventory", MaintenanceMethods())
	}
	p := maintenanceWireState(t)
	raw, err := EncodeMaintenanceParams(MethodMaintenanceSessionState, p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeMaintenanceStateParams(raw)
	if err != nil || !reflect.DeepEqual(p, got) {
		t.Fatal("round trip", got, err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for name := range fields {
		t.Run("missing_"+name, func(t *testing.T) {
			bad := map[string]json.RawMessage{}
			for k, v := range fields {
				if k != name {
					bad[k] = v
				}
			}
			b, _ := json.Marshal(bad)
			if _, e := DecodeMaintenanceStateParams(b); e == nil {
				t.Fatal("missing required field accepted", name)
			}
		})
	}
	for _, extra := range []string{`"token":"old"`, `"authorization":{}`, `"seal":"old"`, `"mode":"apply"`, `"offset":0`, `"Limit":1`} {
		b := append(append([]byte{}, raw[:len(raw)-1]...), []byte(","+extra+"}")...)
		if _, err := DecodeMaintenanceStateParams(b); err == nil {
			t.Fatal("unknown/foreign-profile field accepted", extra)
		}
	}
	for _, bad := range []string{`null`, `{}`, string(raw) + ` {}`, strings.Replace(string(raw), `"limit":1`, `"limit":1.0`, 1), strings.Replace(string(raw), `"limit":1`, `"limit":0`, 1), strings.Replace(string(raw), `"sources":[]`, `"sources":null`, 1)} {
		if _, err := DecodeMaintenanceStateParams([]byte(bad)); err == nil {
			t.Fatal("invalid frame accepted", bad)
		}
	}
	p.Mode = "apply"
	if _, err := EncodeMaintenanceParams(MethodMaintenanceSessionState, p); err == nil {
		t.Fatal("encoder accepted foreign-profile field")
	}
}

func TestMaintenanceSessionResumeRequiresPositiveEpoch(t *testing.T) {
	p := maintenanceWireState(t)
	p.Sources = nil
	p.Targets = nil
	p.Limit = 0
	p.OperationID = "resume"
	if _, err := EncodeMaintenanceParams(MethodMaintenanceSessionResume, p); err == nil {
		t.Fatal("zero epoch authorized resume")
	}
	p.Session.Epoch = "1"
	p.Session.PrincipalID = "uid:123"
	if _, err := EncodeMaintenanceParams(MethodMaintenanceSessionResume, p); err != nil {
		t.Fatal(err)
	}
}
