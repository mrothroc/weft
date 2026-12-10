package daemonproto

import (
	"encoding/json"
	"testing"
)

func TestMaintenanceSessionManifestIdentity(t *testing.T) {
	p := maintenanceWireState(t)
	source := maintenanceSourceFixture(t)
	sources := []MaintenanceSource{source}
	targets := []MaintenanceTarget{p.Session.Target}
	original, e := MaintenanceManifestDigest("plan", sources, targets)
	if e != nil {
		t.Fatal(e)
	}
	altered := source
	altered.Identity = "another-file"
	changed, e := MaintenanceManifestDigest("plan", []MaintenanceSource{altered}, targets)
	if e != nil || original == changed {
		t.Fatal("physical identity omitted from manifest", e)
	}
	altered = source
	altered.PreconditionsClear = false
	changed, e = MaintenanceManifestDigest("plan", []MaintenanceSource{altered}, targets)
	if e != nil || original == changed {
		t.Fatal("prerequisite report omitted from manifest", e)
	}
	if _, e = MaintenanceManifestDigest("plan", []MaintenanceSource{source, source}, targets); e == nil {
		t.Fatal("duplicate source accepted")
	}
	if _, e = MaintenanceManifestDigest("plan", sources, append(targets, targets...)); e == nil {
		t.Fatal("duplicate target accepted")
	}
}

func maintenanceSourceFixture(t *testing.T) MaintenanceSource {
	p := maintenanceWireState(t)
	d := MaintenanceBytesDigest([]byte("schema"))
	return MaintenanceSource{SourceID: "source", OwnerID: p.Session.Target.OwnerID, StoreID: p.Session.Target.StoreID, Root: p.Session.Target.Root, Aliases: []string{}, Identity: "file", SchemaDigest: d, LogicalDigest: d, ExportDigest: d, PreconditionsClear: true, PreconditionDigest: d, InventoryRequest: p.Payload, SnapshotRequest: p.Payload, Payload: p.Payload}
}

func TestMaintenanceSessionRejectsStaleEmbeddedDigests(t *testing.T) {
	t.Run("checkpoint", func(t *testing.T) {
		result := maintenanceResultFixture(t)
		checkpoint := result.Checkpoints[0]
		var e error
		checkpoint.Digest, e = MaintenanceCheckpointDigest(checkpoint)
		if e != nil {
			t.Fatal(e)
		}
		result.Checkpoints = []MaintenanceCheckpoint{checkpoint}
		result.Receipts[0].BeforeCheckpoints = []MaintenanceCheckpoint{}
		result.Receipts[0].AfterCheckpoints = result.Checkpoints
		raw, e := EncodeMaintenanceResult(MethodMaintenanceSessionBegin, result)
		if e != nil {
			t.Fatal("valid checkpoint", e)
		}
		if _, e = DecodeMaintenanceBeginResult(raw); e != nil {
			t.Fatal(e)
		}
		result.Checkpoints[0].SourceDigest = MaintenanceBytesDigest([]byte("changed"))
		raw, e = json.Marshal(result)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = DecodeMaintenanceBeginResult(raw); e == nil {
			t.Fatal("checkpoint framing accepted a stale digest")
		}
	})
	t.Run("command", func(t *testing.T) {
		ref := maintenanceWireState(t).Session
		ref.Epoch = "1"
		ref.PrincipalID = "uid:123"
		checkpoint := maintenanceResultFixture(t).Checkpoints[0]
		checkpoint.Digest, _ = MaintenanceCheckpointDigest(checkpoint)
		payload := MaintenancePayload{Format: "owner-step-v1", Data: []byte(`{}`), Digest: MaintenanceBytesDigest([]byte(`{}`))}
		command := MaintenanceCommand{Target: ref.Target, Plan: ref.Plan, SessionID: ref.SessionID, PrincipalID: ref.PrincipalID, CommandID: "command", OperationID: "apply", InputExportIDs: []string{}, InputDigest: MaintenanceBytesDigest(nil), ExpectedCheckpoints: []MaintenanceCheckpoint{checkpoint}, Payload: payload}
		var e error
		command.Digest, e = MaintenancePreparedCommandDigest(command)
		if e != nil {
			t.Fatal(e)
		}
		p := MaintenanceRequest{Version: 1, Session: ref, OperationID: "apply", Mode: "apply", Inputs: []MaintenanceExport{}, Commands: []MaintenanceCommand{command}}
		if _, e = EncodeMaintenanceParams(MethodMaintenanceProgress, p); e != nil {
			t.Fatal("valid command", e)
		}
		p.Commands[0].Payload.Data = []byte(`[]`)
		p.Commands[0].Payload.Digest = MaintenanceBytesDigest(p.Commands[0].Payload.Data)
		if _, e = EncodeMaintenanceParams(MethodMaintenanceProgress, p); e == nil {
			t.Fatal("command framing accepted a stale digest")
		}
	})
}
