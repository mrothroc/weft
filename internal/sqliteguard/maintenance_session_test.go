package sqliteguard

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	public "wefthq.dev/weft/core/plugin/daemonproto"
)

type maintenanceSessionOwner interface {
	BeginSession(context.Context, Plan, public.MaintenanceRequest) (*Session, error)
	ResumeSession(context.Context, public.MaintenanceRequest) (*Session, error)
}

func maintenanceSessionFixture(t *testing.T) (*Owner, Plan, public.MaintenanceRequest) {
	t.Helper()
	root := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(root, "owner.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if e := db.Close(); e != nil {
			t.Error(e)
		}
	})
	if _, err = db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE control(singleton INTEGER PRIMARY KEY,phase TEXT,epoch INTEGER,plan BLOB,permit_active INTEGER,migration_id TEXT,source_fingerprint TEXT,mapping_digest TEXT,provider_namespace TEXT,repo_root TEXT);
 INSERT INTO control VALUES(1,'legacy',0,'{}',0,'','','','','');
 CREATE TABLE receipts(migration_id TEXT,step_id TEXT,epoch INTEGER,kind TEXT,target_id TEXT,command_digest TEXT,original BLOB,PRIMARY KEY(migration_id,step_id));`); err != nil {
		t.Fatal(err)
	}
	d := strings.Repeat("a", 64)
	maps := []Mapping{{SourceIdentity: "source", SourceRoot: root, ProviderNamespace: "namespace", RepoRoot: root}}
	md, err := MappingDigest(maps)
	if err != nil {
		t.Fatal(err)
	}
	plan := Plan{ID: "plan", SourceFingerprint: d, MappingDigest: md, ProviderNamespace: "namespace", RepoRoot: root, Mappings: maps}
	payload := public.MaintenancePayload{Format: "owner-plan-v1", Digest: public.MaintenanceBytesDigest([]byte(`{}`)), Data: []byte(`{}`)}
	ref := public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: "owner", StoreID: "namespace", Root: root}, Plan: public.MaintenancePlanRef{PlanID: "plan", ManifestDigest: d, Digest: payload.Digest}, SessionID: "session", Epoch: "0", PrincipalID: "uid:123"}
	source := public.MaintenanceSource{SourceID: "source", OwnerID: "owner", StoreID: "namespace", Root: root, Aliases: []string{}, Identity: "source", SchemaDigest: d, LogicalDigest: d, ExportDigest: d, PreconditionsClear: true, PreconditionDigest: d, InventoryRequest: payload, SnapshotRequest: payload, Payload: payload}
	req := public.MaintenanceRequest{Version: 1, Session: ref, OperationID: "begin", Payload: payload, Sources: []public.MaintenanceSource{source}, Targets: []public.MaintenanceTarget{ref.Target}}
	req.Session.Plan.ManifestDigest, err = public.MaintenanceManifestDigest(plan.ID, req.Sources, req.Targets)
	if err != nil {
		t.Fatal(err)
	}
	return NewOwner(db, Config{Control: "control", Receipts: "receipts", CurrentSources: func(context.Context, *sql.Conn, Plan) ([]public.MaintenanceSource, error) {
		return []public.MaintenanceSource{source}, nil
	}}), plan, req
}

func TestMaintenanceSessionUnsignedCAS(t *testing.T) {
	owner, plan, begin := maintenanceSessionFixture(t)
	port, ok := any(owner).(maintenanceSessionOwner)
	if !ok {
		t.Fatal("maintenance session CAS port missing")
	}
	first, err := port.BeginSession(t.Context(), plan, begin)
	if err != nil {
		t.Fatal(err)
	}
	state, err := first.State(t.Context())
	if err != nil || state.Epoch != 1 {
		t.Fatal("initial epoch", state, err)
	}
	replay, err := port.BeginSession(t.Context(), plan, begin)
	if err != nil {
		t.Fatal("begin replay", err)
	}
	again, err := replay.State(t.Context())
	if err != nil || again.Epoch != 1 {
		t.Fatal("begin replay advanced epoch", again, err)
	}
	resume := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: "resume", Payload: begin.Payload}
	resume.Session.Epoch = "1"
	current, err := port.ResumeSession(t.Context(), resume)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = first.State(t.Context()); !errors.Is(err, ErrConflict) {
		t.Fatal("old session survived", err)
	}
	replay, err = port.ResumeSession(t.Context(), resume)
	if err != nil {
		t.Fatal("lost resume reply", err)
	}
	state, err = replay.State(t.Context())
	if err != nil || state.Epoch != 2 {
		t.Fatal("resume replay rotated twice", state, err)
	}
	next := resume
	next.OperationID = "next"
	next.Session.Epoch = "2"
	if _, err = port.ResumeSession(t.Context(), next); err != nil {
		t.Fatal(err)
	}
	if _, err = current.State(t.Context()); !errors.Is(err, ErrConflict) {
		t.Fatal("second old session survived", err)
	}
	if _, err = port.ResumeSession(t.Context(), resume); !errors.Is(err, ErrConflict) {
		t.Fatal("historical resume recovered stale epoch", err)
	}
	foreign := next
	foreign.Session.SessionID = "foreign"
	if _, err = port.ResumeSession(t.Context(), foreign); !errors.Is(err, ErrConflict) {
		t.Fatal("foreign session accepted", err)
	}
}

func TestMaintenanceSessionCheckpointRequiresOriginalReceipt(t *testing.T) {
	owner, plan, begin := maintenanceSessionFixture(t)
	port, ok := any(owner).(maintenanceSessionOwner)
	if !ok {
		t.Fatal("maintenance session CAS port missing")
	}
	if _, e := port.BeginSession(t.Context(), plan, begin); e != nil {
		t.Fatal(e)
	}
	if _, e := owner.db.Exec(`DELETE FROM receipts WHERE step_id=?`, maintenanceStep(begin.OperationID)); e != nil {
		t.Fatal(e)
	}
	resume := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: "resume", Payload: begin.Payload}
	resume.Session.Epoch = "1"
	if _, e := port.ResumeSession(t.Context(), resume); e == nil {
		t.Fatal("checkpoint without its original cause receipt authorized resume")
	}
}

func TestMaintenanceSessionSourceDriftBeforeReplay(t *testing.T) {
	owner, plan, begin := maintenanceSessionFixture(t)
	current := append([]public.MaintenanceSource{}, begin.Sources...)
	owner.config.CurrentSources = func(context.Context, *sql.Conn, Plan) ([]public.MaintenanceSource, error) { return current, nil }
	port, ok := any(owner).(maintenanceSessionOwner)
	if !ok {
		t.Fatal("maintenance session CAS port missing")
	}
	first, e := port.BeginSession(t.Context(), plan, begin)
	if e != nil {
		t.Fatal(e)
	}
	original, e := first.OriginalSessionResult(t.Context(), public.MethodMaintenanceSessionBegin, begin)
	if e != nil {
		t.Fatal(e)
	}
	if len(original.Receipts) != 1 || len(original.Checkpoints) != 1 {
		t.Fatal("original response incomplete", original)
	}
	current[0].ExportDigest = strings.Repeat("b", 64)
	if _, e = port.BeginSession(t.Context(), plan, begin); e == nil {
		t.Fatal("drift accepted by begin replay")
	}
	resume := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: "resume", Payload: begin.Payload}
	resume.Session.Epoch = "1"
	if _, e = port.ResumeSession(t.Context(), resume); e == nil {
		t.Fatal("drift accepted by resume")
	}
	if _, e = first.OriginalSessionResult(t.Context(), public.MethodMaintenanceSessionBegin, begin); e == nil {
		t.Fatal("historical response bypassed live drift check")
	}
}

func TestMaintenanceSessionManifestMustMatchFrozenRegistry(t *testing.T) {
	owner, plan, p := maintenanceSessionFixture(t)
	p.Session.Plan.ManifestDigest = strings.Repeat("f", 64)
	if _, e := owner.BeginSession(t.Context(), plan, p); e == nil {
		t.Fatal("unbound manifest accepted at writer")
	}
	state, e := owner.State(t.Context())
	if e != nil || state.Epoch != 0 || state.Phase != "legacy" {
		t.Fatal("invalid manifest changed owner", state, e)
	}
}

func TestMaintenanceSessionRestartRetainsOriginalResponse(t *testing.T) {
	owner, plan, begin := maintenanceSessionFixture(t)
	session, e := owner.BeginSession(t.Context(), plan, begin)
	if e != nil {
		t.Fatal(e)
	}
	original, e := session.OriginalSessionResult(t.Context(), public.MethodMaintenanceSessionBegin, begin)
	if e != nil {
		t.Fatal(e)
	}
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
	t.Cleanup(func() {
		if e := db.Close(); e != nil {
			t.Error(e)
		}
	})
	reopened := NewOwner(db, owner.config)
	resume := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: "resume", Payload: begin.Payload}
	resume.Session.Epoch = "1"
	resumed, e := reopened.ResumeSession(t.Context(), resume)
	if e != nil {
		t.Fatal(e)
	}
	historical, e := resumed.OriginalSessionResult(t.Context(), public.MethodMaintenanceSessionBegin, begin)
	if e != nil {
		t.Fatal(e)
	}
	if historical.Session.Epoch != "2" || !reflect.DeepEqual(original.Receipts, historical.Receipts) || !reflect.DeepEqual(original.Checkpoints, historical.Checkpoints) {
		t.Fatal("original evidence changed across restart", historical)
	}
	if _, e = db.Exec(`UPDATE receipts SET command_digest=? WHERE step_id=?`, strings.Repeat("f", 64), maintenanceStep(begin.OperationID)); e != nil {
		t.Fatal(e)
	}
	if _, e = resumed.State(t.Context()); e == nil {
		t.Fatal("corrupt original response authorized current session")
	}
}

func TestMaintenanceSessionSourceAndDestinationScopes(t *testing.T) {
	owner, plan, p := maintenanceSessionFixture(t)
	sourceRoot := p.Session.Target.Root
	destination := t.TempDir()
	plan.ProviderNamespace = "destination"
	plan.RepoRoot = destination
	for i := range plan.Mappings {
		plan.Mappings[i].ProviderNamespace = "destination"
		plan.Mappings[i].RepoRoot = destination
	}
	var e error
	plan.MappingDigest, e = MappingDigest(plan.Mappings)
	if e != nil {
		t.Fatal(e)
	}
	p.Session.Target.OwnerID = "file-owner"
	p.Session.Target.StoreID = "source-file"
	p.Sources[0].OwnerID = "history-owner"
	p.Sources[0].StoreID = "history-scope"
	second := p.Sources[0]
	second.SourceID = "journal-source"
	second.OwnerID = "journal-owner"
	second.StoreID = "journal-scope"
	p.Sources = append(p.Sources, second)
	p.Targets = []public.MaintenanceTarget{p.Session.Target}
	p.Session.Plan.ManifestDigest, e = public.MaintenanceManifestDigest(plan.ID, p.Sources, p.Targets)
	if e != nil {
		t.Fatal(e)
	}
	owner.config.CurrentSources = func(context.Context, *sql.Conn, Plan) ([]public.MaintenanceSource, error) { return p.Sources, nil }
	owner.config.Verify = func(_ context.Context, _ *sql.Conn, actual Plan) error {
		if actual.ProviderNamespace != "destination" || actual.RepoRoot != destination || actual.Maintenance.Session.Target.Root != sourceRoot || actual.Maintenance.Session.Target.StoreID != "source-file" {
			return ErrConflict
		}
		return nil
	}
	session, e := owner.BeginSession(t.Context(), plan, p)
	if e != nil {
		t.Fatal("native source scopes were conflated with the destination mapping", e)
	}
	result, e := session.OriginalSessionResult(t.Context(), public.MethodMaintenanceSessionBegin, p)
	if e != nil || len(result.Checkpoints) != 2 {
		t.Fatal("delegated read-only scope lost its checkpoint", result, e)
	}
}

func TestMaintenanceSessionRevalidatesOwnerBeforeReplayAndEpoch(t *testing.T) {
	for _, arm := range []string{"begin-replay", "resume"} {
		t.Run(arm, func(t *testing.T) {
			owner, plan, begin := maintenanceSessionFixture(t)
			if _, e := owner.BeginSession(t.Context(), plan, begin); e != nil {
				t.Fatal(e)
			}
			owner.config.Verify = func(context.Context, *sql.Conn, Plan) error { return ErrConflict }
			var e error
			if arm == "begin-replay" {
				_, e = owner.BeginSession(t.Context(), plan, begin)
			} else {
				resume := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: "resume", Payload: begin.Payload}
				resume.Session.Epoch = "1"
				_, e = owner.ResumeSession(t.Context(), resume)
			}
			if e == nil {
				t.Fatal("owner validation was skipped at writer time")
			}
			state, e := owner.State(t.Context())
			if e != nil || state.Epoch != 1 {
				t.Fatal("denied owner advanced epoch", state, e)
			}
		})
	}
}
