package sqliteguard

import (
	"context"
	"database/sql"
	"reflect"
	"testing"

	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func progressFixture(t *testing.T) (*Owner, *Session, Plan, public.MaintenanceRequest) {
	t.Helper()
	owner, plan, begin := maintenanceSessionFixture(t)
	if _, e := owner.db.Exec(`CREATE TABLE original(value INTEGER);INSERT INTO original VALUES(0);CREATE TABLE original_receipts(id TEXT PRIMARY KEY)`); e != nil {
		t.Fatal(e)
	}
	descriptor := begin.Sources[0]
	owner.config.CurrentSources = func(ctx context.Context, c *sql.Conn, _ Plan) ([]public.MaintenanceSource, error) {
		scope, e := FingerprintScope(ctx, c, []string{"original", "original_receipts"})
		if e != nil {
			return nil, e
		}
		s := descriptor
		s.SchemaDigest = scope.SchemaDigest
		s.LogicalDigest = scope.LogicalDigest
		s.ExportDigest = scope.LogicalDigest
		return []public.MaintenanceSource{s}, nil
	}
	c, e := owner.db.Conn(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	sources, e := owner.config.CurrentSources(t.Context(), c, plan)
	if e != nil {
		t.Fatal(e)
	}
	if e = c.Close(); e != nil {
		t.Fatal(e)
	}
	begin.Sources = sources
	plan.SourceFingerprint = sources[0].LogicalDigest
	begin.Session.Plan.ManifestDigest, e = public.MaintenanceManifestDigest(plan.ID, begin.Sources, begin.Targets)
	if e != nil {
		t.Fatal(e)
	}
	owner.config.Operate = func(ctx context.Context, c *sql.Conn, s State, method string, p public.MaintenanceRequest, heads []public.MaintenanceCheckpoint) (public.MaintenanceResult, error) {
		result := sessionResult(s, p)
		result.Payload = begin.Payload
		if method != public.MethodMaintenanceProgress {
			return result, ErrConflict
		}
		if p.Mode == "prepare" {
			payload := public.MaintenancePayload{Format: "owner-step-v1", Data: []byte(`{}`), Digest: public.MaintenanceBytesDigest([]byte(`{}`))}
			command := public.MaintenanceCommand{Target: p.Session.Target, Plan: p.Session.Plan, SessionID: p.Session.SessionID, PrincipalID: p.Session.PrincipalID, CommandID: "command:" + p.OperationID, OperationID: "apply:" + p.OperationID, InputExportIDs: []string{}, InputDigest: public.MaintenanceBytesDigest(nil), ExpectedCheckpoints: heads, Payload: payload}
			command.Digest, e = public.MaintenancePreparedCommandDigest(command)
			if e != nil {
				return result, e
			}
			result.Commands = []public.MaintenanceCommand{command}
			return result, nil
		}
		if p.Commands[0].Payload.Format != "owner-step-v1" {
			return result, ErrConflict
		}
		if _, e := c.ExecContext(ctx, `UPDATE original SET value=value+1`); e != nil {
			return result, e
		}
		_, e := c.ExecContext(ctx, `INSERT INTO original_receipts VALUES(?)`, p.OperationID)
		return result, e
	}
	session, e := owner.BeginSession(t.Context(), plan, begin)
	if e != nil {
		t.Fatal(e)
	}
	begin.Session.Epoch = "1"
	return owner, session, plan, begin
}

func TestMaintenanceCheckpointCommitBeforeReply(t *testing.T) {
	owner, session, plan, begin := progressFixture(t)
	prepare := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: "prepare", Mode: "prepare", Inputs: []public.MaintenanceExport{}, Commands: []public.MaintenanceCommand{}}
	packet, e := session.Execute(t.Context(), public.MethodMaintenanceProgress, prepare)
	if e != nil {
		t.Fatal(e)
	}
	apply := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: packet.Commands[0].OperationID, Mode: "apply", Inputs: []public.MaintenanceExport{}, Commands: packet.Commands}
	first, e := session.Execute(t.Context(), public.MethodMaintenanceProgress, apply)
	if e != nil {
		t.Fatal(e)
	}
	if len(first.Checkpoints) != 1 || first.Checkpoints[0].Sequence != 1 || first.Checkpoints[0].ParentDigest != packet.Checkpoints[0].Digest {
		t.Fatal("effect has no linked checkpoint", first)
	}
	// The effect, native receipt, source head and full original reply have committed;
	// the host has not recorded any replacement baseline or acknowledged the reply.
	var seq int
	var name, path string
	if e = owner.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); e != nil {
		t.Fatal(e)
	}
	if e = owner.db.Close(); e != nil {
		t.Fatal(e)
	}
	db, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	defer func() {
		if e := db.Close(); e != nil {
			t.Error(e)
		}
	}()
	reopened := NewOwner(db, owner.config)
	resume := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: "resume", Payload: begin.Payload}
	current, e := reopened.ResumeSession(t.Context(), resume)
	if e != nil {
		t.Fatal("committed source transition looked like drift after restart", e)
	}
	apply.Session.Epoch = "2"
	replay, e := current.Execute(t.Context(), public.MethodMaintenanceProgress, apply)
	if e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(first.Receipts, replay.Receipts) || replay.Session.Epoch != "2" {
		t.Fatal("lost reply did not recover its original evidence", replay)
	}
	var value, receipts int
	if e = db.QueryRow(`SELECT value FROM original`).Scan(&value); e != nil {
		t.Fatal(e)
	}
	if e = db.QueryRow(`SELECT count(*) FROM original_receipts`).Scan(&receipts); e != nil || value != 1 || receipts != 1 {
		t.Fatal("replay applied another effect", value, receipts, e)
	}
	state, e := reopened.State(t.Context())
	if e != nil || state.Plan.SourceFingerprint != plan.SourceFingerprint {
		t.Fatal("resume rewrote immutable provenance", state, e)
	}
	if _, e = db.Exec(`UPDATE original SET value=99`); e != nil {
		t.Fatal(e)
	}
	resume.Session.Epoch = "2"
	resume.OperationID = "after-unrelated-write"
	if _, e = reopened.ResumeSession(t.Context(), resume); e == nil {
		t.Fatal("unrelated source mutation adopted as a checkpoint")
	}
}

func TestMaintenancePreparedCommandRequiresOriginal(t *testing.T) {
	owner, session, _, begin := progressFixture(t)
	c := public.MaintenanceCommand{Target: begin.Session.Target, Plan: begin.Session.Plan, SessionID: begin.Session.SessionID, PrincipalID: begin.Session.PrincipalID, CommandID: "invented", OperationID: "invented-effect", InputExportIDs: []string{}, InputDigest: public.MaintenanceBytesDigest(nil), ExpectedCheckpoints: []public.MaintenanceCheckpoint{}, Payload: begin.Payload}
	original, e := session.OriginalSessionResult(t.Context(), public.MethodMaintenanceSessionBegin, public.MaintenanceRequest{Version: 1, Session: func() public.MaintenanceSession { r := begin.Session; r.Epoch = "0"; return r }(), OperationID: "begin", Sources: begin.Sources, Targets: begin.Targets, Payload: begin.Payload})
	if e != nil {
		t.Fatal(e)
	}
	c.ExpectedCheckpoints = original.Checkpoints
	c.Digest, e = public.MaintenancePreparedCommandDigest(c)
	if e != nil {
		t.Fatal(e)
	}
	apply := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: c.OperationID, Mode: "apply", Inputs: []public.MaintenanceExport{}, Commands: []public.MaintenanceCommand{c}}
	if _, e = session.Execute(t.Context(), public.MethodMaintenanceProgress, apply); e == nil {
		t.Fatal("self-hashed command without owner preparation executed")
	}
	var value int
	if e = owner.db.QueryRow(`SELECT value FROM original`).Scan(&value); e != nil || value != 0 {
		t.Fatal("unprepared command changed source", value, e)
	}
}
