package sqliteguard

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	public "wefthq.dev/weft/core/plugin/daemonproto"
)

type maintenanceReader interface {
	ReadSession(context.Context, public.MaintenanceRequest) (public.MaintenanceResult, error)
}

func TestMaintenanceHistoricalReadIndependentOfEffectAuthority(t *testing.T) {
	owner, plan, begin := maintenanceSessionFixture(t)
	session, e := owner.BeginSession(t.Context(), plan, begin)
	if e != nil {
		t.Fatal(e)
	}
	original, e := session.OriginalSessionResult(t.Context(), public.MethodMaintenanceSessionBegin, begin)
	if e != nil {
		t.Fatal(e)
	}
	reader, ok := any(owner).(maintenanceReader)
	if !ok {
		t.Fatal("query-only session observation port missing")
	}
	// A retained receipt is independently observable even when its source is no
	// longer a valid effect baseline. Reading it must not run a writer verifier.
	owner.config.CurrentSources = func(context.Context, *sql.Conn, Plan) ([]public.MaintenanceSource, error) {
		return nil, errors.New("effect authority unavailable")
	}
	request := public.MaintenanceRequest{Version: 1, Session: original.Session, OperationID: begin.OperationID, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}, Limit: 1, Payload: public.MaintenancePayload{Format: "maintenance-state-v1", Data: []byte{}, Digest: public.MaintenanceBytesDigest(nil)}}
	got, e := reader.ReadSession(t.Context(), request)
	if e != nil {
		t.Fatal("historical read used effect authority", e)
	}
	if len(got.Receipts) != 1 || got.Receipts[0].ReceiptID != original.Receipts[0].ReceiptID {
		t.Fatal("original receipt missing", got)
	}
	if _, e = session.State(t.Context()); e == nil {
		t.Fatal("historical observation restored effect authority")
	}
	request.Session.PrincipalID = "foreign"
	if _, e = reader.ReadSession(t.Context(), request); e == nil {
		t.Fatal("foreign historical reference accepted")
	}
}

func TestMaintenanceSessionReadHandleCannotWrite(t *testing.T) {
	owner, plan, begin := maintenanceSessionFixture(t)
	if _, e := owner.BeginSession(t.Context(), plan, begin); e != nil {
		t.Fatal(e)
	}
	db, e := owner.sessionReader(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	defer func() {
		if e := db.Close(); e != nil {
			t.Error(e)
		}
	}()
	if _, e = db.Exec(`UPDATE control SET epoch=epoch+1`); e == nil {
		t.Fatal("historical handle accepted a write")
	}
}

func TestMaintenanceSessionReadUsesSingleSnapshot(t *testing.T) {
	owner, plan, begin := maintenanceSessionFixture(t)
	if _, e := owner.BeginSession(t.Context(), plan, begin); e != nil {
		t.Fatal(e)
	}
	q := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: begin.OperationID, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}, Limit: 1, Payload: public.MaintenancePayload{Format: "maintenance-state-v1", Data: []byte{}, Digest: public.MaintenanceBytesDigest(nil)}}
	q.Session.Epoch = "1"
	ran := false
	got, e := owner.readSession(t.Context(), q, func() {
		ran = true
		resume := public.MaintenanceRequest{Version: 1, Session: q.Session, OperationID: "resume", Payload: begin.Payload}
		if _, e := owner.ResumeSession(t.Context(), resume); e != nil {
			t.Fatal("concurrent native writer", e)
		}
	})
	if e != nil || !ran || got.Session.Epoch != "1" || len(got.Receipts) != 1 || got.Receipts[0].Epoch != "1" {
		t.Fatal("split session observation", got, e, ran)
	}
	state, e := owner.State(t.Context())
	if e != nil || state.Epoch != 2 {
		t.Fatal("concurrent writer did not actually commit", state, e)
	}
}

func TestMaintenanceOriginalRequestRetainsRequiredEmptyArrays(t *testing.T) {
	owner, plan, begin := maintenanceSessionFixture(t)
	session, e := owner.BeginSession(t.Context(), plan, begin)
	if e != nil {
		t.Fatal(e)
	}
	original, e := session.OriginalSessionResult(t.Context(), public.MethodMaintenanceSessionBegin, begin)
	if e != nil {
		t.Fatal(e)
	}
	p := public.MaintenanceRequest{Version: 1, Session: original.Session, OperationID: "prepare", Mode: "prepare", Inputs: []public.MaintenanceExport{}, Commands: []public.MaintenanceCommand{}}
	if e = owner.write(t.Context(), func(c *sql.Conn) error {
		s, e := owner.read(t.Context(), c)
		if e != nil {
			return e
		}
		heads, e := owner.metadataHeads(t.Context(), c, s)
		if e != nil {
			return e
		}
		result := sessionResult(s, p)
		result.Payload = begin.Payload
		result.Checkpoints = heads
		if e = owner.storeOperation(t.Context(), c, s, public.MethodMaintenanceProgress, p, "receipt:prepare", heads, &result); e != nil {
			return e
		}
		_, e = owner.operation(t.Context(), c, s, public.MethodMaintenanceProgress, p)
		return e
	}); e != nil {
		t.Fatal("retained original lost its strict method profile", e)
	}
}

func TestMaintenanceRetainedMetadataRequiresOriginalPresence(t *testing.T) {
	for _, arm := range []string{"checkpoint-null", "result-missing"} {
		t.Run(arm, func(t *testing.T) {
			owner, plan, begin := maintenanceSessionFixture(t)
			session, e := owner.BeginSession(t.Context(), plan, begin)
			if e != nil {
				t.Fatal(e)
			}
			if arm == "checkpoint-null" {
				_, e = owner.db.Exec(`UPDATE receipts SET original=json_set(original,'$.checkpoint.parent_digest',NULL) WHERE substr(step_id,1,23)='maintenance:checkpoint:'`)
			} else {
				_, e = owner.db.Exec(`UPDATE receipts SET original=json_remove(original,'$.result.snapshot_required') WHERE step_id=?`, maintenanceStep(begin.OperationID))
			}
			if e != nil {
				t.Fatal(e)
			}
			if _, e = session.State(t.Context()); e == nil {
				t.Fatal("retained metadata silently normalized a forbidden null or missing member")
			}
		})
	}
}
