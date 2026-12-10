package daemonproto

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func maintenanceResultFixture(t *testing.T) MaintenanceResult {
	t.Helper()
	p := maintenanceWireState(t)
	p.Session.Epoch = "1"
	p.Session.PrincipalID = "uid:123"
	d := strings.Repeat("a", 64)
	c := MaintenanceCheckpoint{Target: p.Session.Target, Plan: p.Session.Plan, SourceID: "source", SourceIdentity: "file", Digest: d, ParentDigest: "", SourceDigest: d, ExportDigest: d, SchemaDigest: d, CauseReceiptID: "receipt"}
	c.Digest, _ = MaintenanceCheckpointDigest(c)
	return MaintenanceResult{Version: 1, Session: p.Session, Phase: "maintenance", Sources: []MaintenanceSource{}, Receipts: []MaintenanceReceipt{{ReceiptID: "receipt", OperationID: "operation", CommandDigest: d, Epoch: "1", AcknowledgedAt: "2026-11-03T00:00:00.000000000Z", PayloadDigest: p.Payload.Digest, ResultDigest: d, BeforeCheckpoints: []MaintenanceCheckpoint{c}, AfterCheckpoints: []MaintenanceCheckpoint{c}}}, Checkpoints: []MaintenanceCheckpoint{c}, Commands: []MaintenanceCommand{}, RequiredSources: []string{}, Artifacts: []MaintenanceArtifact{}, Exports: []MaintenanceExport{}, Payload: p.Payload}
}

func TestMaintenanceSessionAllMethodProfiles(t *testing.T) {
	base := maintenanceWireState(t)
	live := base.Session
	live.Epoch = "1"
	live.PrincipalID = "uid:123"
	d := strings.Repeat("a", 64)
	source := MaintenanceSource{SourceID: "source", OwnerID: "owner", StoreID: "namespace", Root: "/project", Aliases: []string{}, Identity: "file", SchemaDigest: d, LogicalDigest: d, ExportDigest: d, PreconditionsClear: true, PreconditionDigest: d, InventoryRequest: base.Payload, SnapshotRequest: base.Payload, Payload: base.Payload}
	for _, method := range MaintenanceMethods() {
		t.Run(method, func(t *testing.T) {
			p := MaintenanceRequest{Version: 1, Session: live, OperationID: "operation"}
			r := maintenanceResultFixture(t)
			switch method {
			case MethodMaintenanceSessionBegin:
				p.Session.Epoch = "0"
				p.Sources = []MaintenanceSource{source}
				p.Targets = []MaintenanceTarget{live.Target}
				p.Payload = base.Payload
				r.Receipts[0].BeforeCheckpoints = []MaintenanceCheckpoint{}
			case MethodMaintenanceSessionResume:
				p.Payload = base.Payload
				r.Session.Epoch = "2"
				r.Receipts[0].Epoch = "2"
			case MethodMaintenanceSessionState:
				p = base
				r.Receipts = []MaintenanceReceipt{}
			case MethodMaintenanceSourceInventory:
				p.OperationID = ""
				p.SnapshotID = "snapshot"
				p.Cursor = ""
				p.Limit = 1
				p.Payload = base.Payload
				r.SnapshotID = "snapshot"
				r.Receipts = []MaintenanceReceipt{}
			case MethodMaintenanceSnapshot:
				p.Payload = base.Payload
				p.MaxBytes = 1024
				r.SnapshotID = "snapshot"
				r.Artifacts = []MaintenanceArtifact{{ArtifactID: "image", SourceID: "source", SourceIdentity: "file", Format: "sqlite-image-v1", SchemaDigest: d, LogicalDigest: d, ContentDigest: MaintenanceBytesDigest(nil), Data: []byte{}, Complete: true}}
				r.Exports = []MaintenanceExport{{Issuer: live.Target, PlanID: live.Plan.PlanID, ManifestDigest: d, SourceID: "source", SourceIdentity: "file", SnapshotID: "snapshot", Kind: "snapshot", DatasetDigest: d, Complete: true, ArtifactID: "image", ArtifactDigest: r.Artifacts[0].ContentDigest, Checkpoint: r.Checkpoints[0], Payload: base.Payload}}
			case MethodMaintenanceProgress:
				p.Mode = "prepare"
				p.Inputs = []MaintenanceExport{}
				p.Commands = []MaintenanceCommand{}
			}
			raw, e := EncodeMaintenanceParams(method, p)
			if e != nil {
				t.Fatal("valid request", e)
			}
			if _, e = DecodeMaintenanceParams(method, raw); e != nil {
				t.Fatal("request roundtrip", e)
			}
			raw, e = EncodeMaintenanceResult(method, r)
			if e != nil {
				t.Fatal("valid result", e)
			}
			if _, e = DecodeMaintenanceResponse(method, p, raw); e != nil {
				t.Fatal("response correlation", e)
			}
			altered := r
			altered.Session.SessionID = "another-session"
			b, _ := json.Marshal(altered)
			if _, e = DecodeMaintenanceResponse(method, p, b); e == nil {
				t.Fatal("foreign response accepted")
			}
			if method == MethodMaintenanceSessionResume {
				altered = r
				altered.Session.Epoch = "9"
				b, _ = json.Marshal(altered)
				if _, e = DecodeMaintenanceResponse(method, p, b); e == nil {
					t.Fatal("unrelated resume epoch accepted")
				}
			}
		})
	}
}

func TestMaintenanceSessionPublicTypePins(t *testing.T) {
	types := []any{MaintenanceTarget{}, MaintenancePlanRef{}, MaintenancePayload{}, MaintenanceSession{}, MaintenanceSource{}, MaintenanceArtifact{}, MaintenanceReceipt{}, MaintenanceCheckpoint{}, MaintenanceExport{}, MaintenanceCommand{}, MaintenanceRequest{}, MaintenanceResult{}, MaintenanceErrorDetails{}}
	if len(types) != 13 {
		t.Fatal("public type count")
	}
	for _, value := range types {
		typ := reflect.TypeOf(value)
		for _, f := range reflect.VisibleFields(typ) {
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "" || name == "token" || name == "seal" || name == "authorization" {
				t.Fatal("unexpected public field", typ.Name(), f.Name)
			}
		}
	}
}
