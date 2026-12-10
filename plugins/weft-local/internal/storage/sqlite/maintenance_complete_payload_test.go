package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/maintenance/m0inventory"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestM0CompleteProfilePayloads(t *testing.T) {
	p := localPlanFixture()
	p.Data = []byte(strings.Replace(string(p.Data), `"version":1`, `"version":2`, 1))
	p.Digest = public.MaintenanceBytesDigest(p.Data)
	if _, err := decodeLocalMaintenancePlan(p, false); err != nil {
		t.Fatalf("complete private profile refused: %v", err)
	}
	q := localMaintenanceQuery{Version: 1, Query: "source-rows", SourceIdentity: "source", Selection: "session-proof"}
	payload, err := localQueryPayload(q)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = decodeLocalMaintenanceQuery(payload, public.MethodMaintenanceSourceInventory); err != nil {
		t.Fatalf("session proof query refused: %v", err)
	}
	for _, bad := range []string{`"version":3`, `"version":null`, `"Version":2`, `"version":2,"version":2`} {
		b := p
		b.Data = []byte(strings.Replace(string(p.Data), `"version":2`, bad, 1))
		b.Digest = public.MaintenanceBytesDigest(b.Data)
		if _, e := decodeLocalMaintenancePlan(b, false); e == nil {
			t.Fatal("invalid complete private profile accepted", bad)
		}
	}
	if _, err = decodeLocalMaintenanceQuery(payload, public.MethodMaintenanceSnapshot); err == nil {
		t.Fatal("session proof escaped inventory profile")
	}
}

type m0PayloadValidator interface {
	ValidateM0Payload(public.MaintenancePayload) error
}

func TestM0CompleteProfileClosedPayloads(t *testing.T) {
	plan := localMaintenancePlan{Version: 2, MigrationID: "plan", Mappings: []localMaintenanceMapping{{SourceIdentity: "source"}}}
	port, ok := any(plan).(m0PayloadValidator)
	if !ok {
		t.Fatal("closed M0 payload validator missing")
	}
	d := public.MaintenanceBytesDigest([]byte("evidence"))
	evidence := `{"version":1,"manifest_digest":"` + d + `","source_digest":"","destination_digest":"","counts":{"history":0,"intents":0,"reconciled":0,"unresolved":0},"frozen_admission_digest":"","consumer_matrix_digest":"","drain_evidence_digest":"","ready":false}`
	validate := func(format, body string) error {
		b := []byte(body)
		return port.ValidateM0Payload(public.MaintenancePayload{Format: format, Data: b, Digest: public.MaintenanceBytesDigest(b)})
	}
	validateEvidence := func(body string) error {
		return validate("local-maintenance-result-v1", `{"version":1,"result_format":"evidence-v1","original_result":"`+base64.StdEncoding.EncodeToString([]byte(body))+`","result_digest":"`+public.MaintenanceBytesDigest([]byte(body))+`"}`)
	}
	if err := validateEvidence(evidence); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{strings.Replace(evidence, `"version":1`, `"version":1,"foreign":true`, 1), strings.Replace(evidence, `"ready":false`, `"ready":true`, 1), strings.Replace(evidence, `"history":0`, `"other":0`, 1), strings.Replace(evidence, `"counts":{`, `"counts":null,"discard":{`, 1)} {
		if err := validateEvidence(bad); err == nil {
			t.Fatal("invalid M0 evidence accepted")
		}
	}
	step := `{"version":1,"step":"checkpoint","command_format":"evidence-v1","command_bytes":"` + base64.StdEncoding.EncodeToString([]byte(evidence)) + `","command_digest":"` + public.MaintenanceBytesDigest([]byte(evidence)) + `","source_identity":"source","source_digest":"` + d + `"}`
	if err := validate("local-maintenance-step-v1", step); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"recover", "import", "activate"} {
		if err := validate("local-maintenance-step-v1", strings.Replace(step, `"step":"checkpoint"`, `"step":"`+kind+`"`, 1)); err == nil {
			t.Fatal("later-phase effect accepted by M0 codec", kind)
		}
	}
	result := `{"version":1,"result_format":"evidence-v1","original_result":"` + base64.StdEncoding.EncodeToString([]byte(evidence)) + `","result_digest":"` + public.MaintenanceBytesDigest([]byte(evidence)) + `"}`
	if err := validate("local-maintenance-result-v1", result); err != nil {
		t.Fatal(err)
	}
	if err := validate("local-maintenance-result-v1", strings.Replace(result, public.MaintenanceBytesDigest([]byte(evidence)), strings.Repeat("f", 64), 1)); err == nil {
		t.Fatal("invalid M0 result digest accepted")
	}
}

func TestM0CompleteProfileOriginalRows(t *testing.T) {
	plan := localMaintenancePlan{Version: 2, MigrationID: "plan", Mappings: []localMaintenanceMapping{{SourceIdentity: "source"}}}
	port, ok := any(plan).(m0PayloadValidator)
	if !ok {
		t.Fatal("closed M0 payload validator missing")
	}
	d := public.MaintenanceBytesDigest([]byte("original"))
	rows := map[string]string{
		"history": `{"id":"decision","task_id":"task","question":"question","options_json":"[]","metadata_json":"{}","created_at":"2026-11-08T00:00:00Z","resolved_at":null,"answer":"","resolved_by":"","executor_name":"","context_summary":"","worktree_path":""}`,
		"intent":  `{"pause_id":"pause","task_id":"task","project_root":"/project","payload_version":1,"event_json":"{}","created_at":"2026-11-08T00:00:00Z","consumed_at":null}`,
	}
	for kind, original := range rows {
		t.Run(kind, func(t *testing.T) {
			format := "core-history-v0"
			nullable := "resolved_at"
			if kind == "intent" {
				format = "local-intent-v1"
				nullable = "consumed_at"
			}
			validate := func(original string, source string) error {
				record := map[string]any{"version": 1, "kind": kind, "source_identity": source, "source_id": "original", "ordinal": 0, "original_format": format, "original_bytes": []byte(original), "original_digest": public.MaintenanceBytesDigest([]byte(original))}
				batch := map[string]any{"version": 1, "source_identity": "source", "snapshot_id": "snapshot", "batch_id": "batch", "ordinal": 0, "records": []any{record}, "source_digest": d}
				b, err := json.Marshal(batch)
				if err != nil {
					t.Fatal(err)
				}
				result := map[string]any{"version": 1, "result_format": "source-batch-v1", "original_result": b, "result_digest": public.MaintenanceBytesDigest(b)}
				raw, err := json.Marshal(result)
				if err != nil {
					t.Fatal(err)
				}
				before := append([]byte{}, raw...)
				err = port.ValidateM0Payload(public.MaintenancePayload{Format: "local-maintenance-result-v1", Data: raw, Digest: public.MaintenanceBytesDigest(raw)})
				if !bytes.Equal(raw, before) {
					t.Fatal("historical original bytes changed")
				}
				return err
			}
			if err := validate(original, "source"); err != nil {
				t.Fatal(err)
			}
			var missing map[string]json.RawMessage
			if err := json.Unmarshal([]byte(original), &missing); err != nil {
				t.Fatal(err)
			}
			delete(missing, nullable)
			missingBytes, err := json.Marshal(missing)
			if err != nil {
				t.Fatal(err)
			}
			for _, bad := range []string{string(missingBytes), strings.Replace(original, `"task_id":"task"`, `"task_id":null`, 1), strings.Replace(original, `"created_at":"2026-11-08T00:00:00Z"`, `"created_at":"invalid"`, 1)} {
				if err := validate(bad, "source"); err == nil {
					t.Fatal("invalid original row accepted")
				}
			}
			if err := validate(original, "foreign"); err == nil {
				t.Fatal("foreign original source accepted")
			}
		})
	}
}

type m0ProviderFixture struct {
	store    *SQLiteStore
	selected M0ProviderSelection
	payload  public.MaintenancePayload
}

func newM0ProviderFixture(t *testing.T) *m0ProviderFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, err := New(filepath.Join(root, "store", "sdlc.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	namespace, err := queueDedupNamespace(t.Context(), store.db)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := sqliteguard.FileIdentity(store.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	plan := localMaintenancePlan{Version: 2, Purpose: "ownership-transfer", MigrationID: "provider-plan", Mappings: []localMaintenanceMapping{{SourceIdentity: identity, SourceRoot: root, DestinationNamespace: namespace, DestinationRoot: root, Aliases: []string{}, MissingReferencePolicy: "preserve-orphans"}}}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	return &m0ProviderFixture{store: store, selected: M0ProviderSelection{store.dbPath, root, namespace}, payload: public.MaintenancePayload{Format: "local-maintenance-plan-v1", Data: raw, Digest: public.MaintenanceBytesDigest(raw)}}
}
func (f *m0ProviderFixture) request(t *testing.T) public.MaintenanceRequest {
	t.Helper()
	return public.MaintenanceRequest{Version: 1, Session: public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: "provider", StoreID: f.selected.Namespace, Root: f.selected.ProjectRoot}, Plan: public.MaintenancePlanRef{PlanID: "provider-plan", Digest: f.payload.Digest, ManifestDigest: public.MaintenanceBytesDigest(nil)}, SessionID: "provider-session", Epoch: "0", PrincipalID: "operator"}, Payload: f.payload, Prepare: true, Limit: 64, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}}
}
func TestM0ProviderCompleteSupportBeforeOpen(t *testing.T) {
	payload := localPlanFixture()
	request := public.MaintenanceRequest{Version: 1, Session: public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: "provider", StoreID: "namespace", Root: "/project"}, Plan: public.MaintenancePlanRef{PlanID: "plan", Digest: payload.Digest, ManifestDigest: public.MaintenanceBytesDigest(nil)}, SessionID: "session", Epoch: "0", PrincipalID: "operator"}, Payload: payload, Prepare: true, Limit: 64, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}}
	if err := PreflightM0Provider(payload, public.MethodMaintenanceSessionState, request); err == nil || !strings.Contains(err.Error(), "maintenance_profile_unsupported") {
		t.Fatalf("partial maintenance profile accepted before Begin: %v", err)
	}
	parent := filepath.Join(t.TempDir(), "missing")
	if owner, err := OpenM0Provider(t.Context(), M0ProviderSelection{DBPath: filepath.Join(parent, "sdlc.db"), ProjectRoot: "/project", Namespace: "namespace"}, payload); owner != nil || err == nil || !strings.Contains(err.Error(), "maintenance_profile_unsupported") {
		t.Fatalf("partial maintenance profile accepted before Begin: %v", err)
	}
	if _, err := os.Stat(parent); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unsupported profile created parent", err)
	}
	f := newM0ProviderFixture(t)
	owner, err := OpenM0Provider(t.Context(), f.selected, f.payload)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := owner.Close(); e != nil {
			t.Error(e)
		}
	}()
	prepared, err := owner.Prepare(t.Context(), f.request(t))
	if err != nil || !prepared.Prepared || len(prepared.Sources) != 1 {
		t.Fatal("complete provider preparation failed", err)
	}
	state, err := owner.State(sqliteguard.OwnerReadContext(t.Context()))
	if err != nil || state.Epoch != 0 || state.Phase != "legacy" {
		t.Fatal("preparation installed a session", state, err)
	}
}
func TestM0ProviderAllStateRows(t *testing.T) {
	f := newM0ProviderFixture(t)
	for i, consumed := range []any{nil, "2026-11-09T00:00:00.000000000Z"} {
		_, err := f.store.db.ExecContext(t.Context(), "INSERT INTO pending_escalations(pause_id,task_id,project_root,payload_version,event_json,created_at,consumed_at) VALUES(?,?,?,?,?,?,?)", fmt.Sprintf("pause-%d", i), "task", f.selected.ProjectRoot, 1, `{"question":"rich \"value\"","values":[1,true,null]}`, "2026-11-08T00:00:00.1Z", consumed)
		if err != nil {
			t.Fatal(err)
		}
	}
	owner, err := OpenM0Provider(t.Context(), f.selected, f.payload)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := owner.Close(); e != nil {
			t.Error(e)
		}
	}()
	c, err := owner.store.db.Conn(sqliteguard.OwnerReadContext(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := c.Close(); e != nil {
			t.Error(e)
		}
	}()
	rows, err := providerM0Records(sqliteguard.OwnerReadContext(t.Context()), c, "source")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatal("consumed provider intent omitted", len(rows))
	}
	for i, record := range rows {
		var original localMaintenanceIntentRow
		if err = json.Unmarshal(record.OriginalBytes, &original); err != nil {
			t.Fatal(err)
		}
		if original.CreatedAt != "2026-11-08T00:00:00.1Z" || original.EventJSON != `{"question":"rich \"value\"","values":[1,true,null]}` || (original.ConsumedAt != nil) != (i == 1) {
			t.Fatal("provider original bytes changed", original)
		}
	}
}
func TestM0ProviderExistingWAL(t *testing.T) {
	f := newM0ProviderFixture(t)
	reader, err := sql.Open("sqlite", sqliteuri.File(f.store.dbPath, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := reader.Close(); e != nil {
			t.Error(e)
		}
	}()
	tx, err := reader.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := tx.Rollback(); e != nil && !errors.Is(e, sql.ErrTxDone) {
			t.Error(e)
		}
	}()
	var before int
	if err = tx.QueryRowContext(t.Context(), "SELECT count(*) FROM pending_escalations").Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.db.ExecContext(t.Context(), `INSERT INTO pending_escalations VALUES('wal-only','task',?,1,'{"wal":true}','2026-11-08T00:00:00.000000000Z',NULL)`, f.selected.ProjectRoot); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(f.store.dbPath + "-wal")
	if err != nil || info.Size() == 0 {
		t.Fatal("fixture has no committed WAL", err)
	}
	owner, err := OpenM0Provider(t.Context(), f.selected, f.payload)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := owner.Close(); e != nil {
			t.Error(e)
		}
	}()
	prepared, err := owner.Prepare(t.Context(), f.request(t))
	if err != nil || len(prepared.Sources) != 1 {
		t.Fatal(err)
	}
	var count int
	if err = owner.store.db.QueryRowContext(sqliteguard.OwnerReadContext(t.Context()), "SELECT count(*) FROM pending_escalations WHERE pause_id='wal-only'").Scan(&count); err != nil || count != 1 {
		t.Fatal("existing-only provider missed WAL", count, err)
	}
}
func TestM0ProviderExistingOnlyParentReplacement(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		t.Run(fmt.Sprintf("replacement-%v", replacement), func(t *testing.T) {
			f := newM0ProviderFixture(t)
			if err := f.store.Close(); err != nil {
				t.Fatal(err)
			}
			selected, err := selectM0ProviderPath(f.selected)
			if err != nil {
				t.Fatal(err)
			}
			original, err := os.ReadFile(f.selected.DBPath)
			if err != nil {
				t.Fatal(err)
			}
			parent := filepath.Dir(f.selected.DBPath)
			moved := parent + "-moved"
			if err = os.Rename(parent, moved); err != nil {
				t.Fatal(err)
			}
			if replacement {
				other, err := New(f.selected.DBPath, f.selected.ProjectRoot, false)
				if err != nil {
					t.Fatal(err)
				}
				if err = other.Close(); err != nil {
					t.Fatal(err)
				}
			}
			opened, err := openM0ProviderExisting(t.Context(), f.selected, selected)
			if opened != nil {
				_ = opened.Close()
			}
			if err == nil {
				t.Fatal("provider opener accepted replaced/missing source")
			}
			if !replacement {
				if _, e := os.Stat(parent); !errors.Is(e, os.ErrNotExist) {
					t.Fatal("provider maintenance opener recreated parent", e)
				}
			}
			after, err := os.ReadFile(filepath.Join(moved, "sdlc.db"))
			if err != nil || !bytes.Equal(original, after) {
				t.Fatal("provider opener changed moved source", err)
			}
		})
	}
}
func TestM0ProviderOpenerHasNoCreatingPath(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("source location missing")
	}
	declarations := map[string]*ast.FuncDecl{}
	for _, name := range []string{"maintenance_sources.go", "maintenance_sources_complete.go"} {
		source, err := parser.ParseFile(token.NewFileSet(), filepath.Join(filepath.Dir(file), name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range source.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				declarations[fn.Name.Name] = fn
			}
		}
	}
	visited := map[string]bool{}
	var walk func(string)
	walk = func(name string) {
		if visited[name] {
			return
		}
		visited[name] = true
		fn := declarations[name]
		if fn == nil {
			return
		}
		ast.Inspect(fn, func(node ast.Node) bool {
			switch value := node.(type) {
			case *ast.Ident:
				if slices.Contains([]string{"New", "NewReadOnly", "WithDecisionMigrationAccess", "Mkdir", "MkdirAll", "MkdirTemp", "Create", "CreateTemp", "EnsurePrivateDirectory", "WithSourceWAL"}, value.Name) {
					t.Fatalf("provider maintenance opener entered creating path: %s", value.Name)
				}
			case *ast.BasicLit:
				if value.Kind == token.STRING && (strings.Contains(value.Value, "mode=rwc") || strings.Contains(value.Value, "immutable=")) {
					t.Fatalf("provider maintenance opener entered creating path: %s", value.Value)
				}
			case *ast.CallExpr:
				if id, ok := value.Fun.(*ast.Ident); ok {
					walk(id.Name)
				}
				if selector, ok := value.Fun.(*ast.SelectorExpr); ok {
					walk(selector.Sel.Name)
					if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == "sqliteguard" && selector.Sel.Name == "Open" {
						if len(value.Args) != 3 {
							t.Fatal("provider maintenance opener entered creating path")
						}
						// The connection pragmas only configure the connection: a
						// literal list of busy_timeout/query_only settings, nothing
						// that creates, writes or switches journal mode.
						pragmas, ok := value.Args[2].(*ast.CompositeLit)
						if !ok {
							t.Fatal("provider maintenance opener pragmas are not a literal list")
						}
						for _, element := range pragmas.Elts {
							pragma, ok := element.(*ast.BasicLit)
							if !ok || pragma.Kind != token.STRING || !strings.HasPrefix(pragma.Value, `"PRAGMA busy_timeout=`) && !strings.HasPrefix(pragma.Value, `"PRAGMA query_only=`) {
								t.Fatal("provider maintenance opener pragma is not a connection setting", element)
							}
						}
						uri, ok := value.Args[0].(*ast.CallExpr)
						if !ok || len(uri.Args) != 2 {
							t.Fatal("provider maintenance opener entered creating path")
						}
						mode, ok := uri.Args[1].(*ast.BasicLit)
						if !ok || mode.Value != `"mode=rw"` {
							t.Fatal("provider maintenance opener entered creating path")
						}
					}
				}
			}
			return true
		})
	}
	walk("OpenM0Provider")
	if !visited["selectM0ProviderPath"] || !visited["openM0ProviderExisting"] {
		t.Fatal("provider opener graph lost production select/open lifecycle")
	}
}
func TestM0ProviderCoverageRejectsMissingProof(t *testing.T) {
	original := m0ProviderCoverageSites
	defer func() { m0ProviderCoverageSites = original }()
	if len(original) == 0 {
		t.Fatal("provider coverage missing")
	}
	m0ProviderCoverageSites = append([]m0CoverageSite{}, original...)
	m0ProviderCoverageSites[0].ProofRevision = ""
	if _, _, err := m0ProviderCoverage(); err == nil {
		t.Fatal("provider accepted missing concrete proof")
	}
}

// This is an isolated real provider-owner session, not a two-owner handoff or
// substituted native census. Full cross-owner staging is exercised in step 4.
func TestM0ProviderViewNamespace(t *testing.T) {
	f := newM0ProviderFixture(t)
	if _, err := f.store.db.ExecContext(t.Context(), `INSERT INTO pending_escalations VALUES('consumed','task',?,1,'{"original":true}','2026-11-08T00:00:00.1Z','2026-11-09T00:00:00.000000000Z')`, f.selected.ProjectRoot); err != nil {
		t.Fatal(err)
	}
	owner, err := OpenM0Provider(t.Context(), f.selected, f.payload)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if e := owner.Close(); e != nil {
			t.Error(e)
		}
	}()
	request := f.request(t)
	prepared, err := owner.Prepare(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	request.Payload = prepared.Payload
	request.Session.Plan.Digest = prepared.Payload.Digest
	request.Sources = prepared.Sources
	request.Targets = []public.MaintenanceTarget{request.Session.Target}
	request.Session.Plan.ManifestDigest, err = public.MaintenanceManifestDigest(request.Session.Plan.PlanID, request.Sources, request.Targets)
	if err != nil {
		t.Fatal(err)
	}
	request.Prepare = false
	request.Limit = 0
	request.OperationID = "provider-begin"
	local, err := decodeLocalMaintenancePlan(request.Payload, true)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := providerM0Plan(local, f.selected)
	if err != nil {
		t.Fatal(err)
	}
	session, err := owner.BeginMaintenanceSession(t.Context(), plan, request)
	if err != nil {
		t.Fatal(err)
	}
	begin, err := session.OriginalSessionResult(t.Context(), public.MethodMaintenanceSessionBegin, request)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: "provider-snapshot", Payload: prepared.Sources[0].SnapshotRequest, MaxBytes: 1024}
	if err = owner.PreflightMaintenance(public.MethodMaintenanceSnapshot, snapshot); err != nil {
		t.Fatal(err)
	}
	image, err := session.Execute(t.Context(), public.MethodMaintenanceSnapshot, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	stateRequest := public.MaintenanceRequest{Version: 1, Session: begin.Session, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}, Limit: 64, Payload: public.MaintenancePayload{Format: "maintenance-state-v1", Data: []byte{}, Digest: public.MaintenanceBytesDigest(nil)}}
	exports := []public.MaintenanceExport{image.Exports[0]}
	views := map[string]public.MaintenanceRequest{}
	for {
		if err = owner.PreflightMaintenance(public.MethodMaintenanceSessionState, stateRequest); err != nil {
			t.Fatalf("view preflight: %v", err)
		}
		descriptor, err := owner.ReadM0Views(t.Context(), stateRequest)
		if err != nil {
			t.Fatal(err)
		}
		if len(descriptor.Sources) != 1 {
			t.Fatal("provider view missing")
		}
		query, err := decodeLocalMaintenanceQuery(descriptor.Sources[0].InventoryRequest, public.MethodMaintenanceSourceInventory)
		if err != nil {
			t.Fatal(err)
		}
		inventory := public.MaintenanceRequest{Version: 1, Session: begin.Session, Payload: descriptor.Sources[0].InventoryRequest, SnapshotID: descriptor.SnapshotID, Limit: 64}
		page, err := owner.ReadInventory(t.Context(), inventory)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Exports) != 1 || !page.Exports[0].Complete {
			t.Fatal("provider complete view missing")
		}
		exports = append(exports, page.Exports[0])
		views[query.Selection] = inventory
		if descriptor.NextCursor == "" {
			break
		}
		stateRequest.Cursor = descriptor.NextCursor
	}
	if len(exports) != 3 || exports[0].SnapshotID == exports[1].SnapshotID || exports[1].SnapshotID == exports[2].SnapshotID {
		t.Fatal("provider data/proof/image namespace collided")
	}
	swapped := views["legacy-intents"]
	swapped.SnapshotID = views["session-proof"].SnapshotID
	if _, err = owner.ReadInventory(t.Context(), swapped); err == nil {
		t.Fatal("cross-view handoff accepted")
	}
	var result localMaintenanceResult
	var batch localMaintenanceBatch
	for _, export := range exports {
		if export.Payload.Format == "local-maintenance-result-v1" {
			if err = json.Unmarshal(export.Payload.Data, &result); err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(result.OriginalResult, &batch); err != nil {
				t.Fatal(err)
			}
			if len(batch.Records) != 1 || !bytes.Contains(batch.Records[0].OriginalBytes, []byte(`"consumed_at":"2026-11-09`)) {
				t.Fatal("consumed original missing from retained image")
			}
		}
	}
}

// Evaluate the actual private native tuple expressions without exporting a test
// hook or installing a native session. The provider side below is the approved
// design r2:157-169 formula text; P07's implementation is not committed yet.
func TestM0NativeProviderFormulaAgreement(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("test source location unavailable")
	}
	nativeDir := filepath.Join(filepath.Dir(file), "../../../../../internal/daemon/escalation")
	source, image, commitment := "history:fixture", public.MaintenanceBytesDigest([]byte("retained image")), public.MaintenanceBytesDigest([]byte("complete ordered records"))
	sum := func(tuple []any) string {
		raw, err := json.Marshal(tuple)
		if err != nil {
			t.Fatal(err)
		}
		return public.MaintenanceBytesDigest(raw)
	}
	for _, tag := range []string{"image", "data", "session-proof", "witness-transport"} {
		t.Run(tag, func(t *testing.T) {
			values := map[string]any{"source": source, "id": source, "tag": tag, "image": image, "imageID": image}
			evaluate := func(tuple *ast.CompositeLit) []any {
				out := []any{}
				for _, element := range tuple.Elts {
					switch node := element.(type) {
					case *ast.BasicLit:
						n, err := strconv.Atoi(node.Value)
						if node.Kind != token.INT || err != nil {
							t.Fatal("unexpected native formula literal")
						}
						out = append(out, n)
					case *ast.Ident:
						value, ok := values[node.Name]
						if !ok {
							t.Fatal("unexpected native formula operand", node.Name)
						}
						out = append(out, value)
					case *ast.SelectorExpr:
						receiver, ok := node.X.(*ast.Ident)
						if !ok || receiver.Name != "input" || node.Sel.Name != "SourceID" {
							t.Fatal("unexpected native formula selector")
						}
						out = append(out, source)
					case *ast.CallExpr:
						name, ok := node.Fun.(*ast.Ident)
						if !ok || name.Name != "m0Dataset" || len(node.Args) != 1 {
							t.Fatal("unexpected native dataset commitment")
						}
						out = append(out, commitment)
					default:
						t.Fatal("unexpected native formula expression")
					}
				}
				return out
			}
			checked := 0
			for _, subject := range []struct {
				file, function string
				dataset        bool
			}{{"store_open_existing.go", "m0View", false}, {"maintenance_sources.go", "operateM0", true}, {"maintenance_sources.go", "validateM0NativeInputs", true}} {
				parsed, err := parser.ParseFile(token.NewFileSet(), filepath.Join(nativeDir, subject.file), nil, 0)
				if err != nil {
					t.Fatal(err)
				}
				for _, decl := range parsed.Decls {
					fn, ok := decl.(*ast.FuncDecl)
					if !ok || fn.Name.Name != subject.function {
						continue
					}
					ast.Inspect(fn.Body, func(node ast.Node) bool {
						call, ok := node.(*ast.CallExpr)
						if !ok || len(call.Args) != 1 {
							return true
						}
						name, ok := call.Fun.(*ast.Ident)
						if !ok || name.Name != "m0Hash" {
							return true
						}
						tuple, ok := call.Args[0].(*ast.CompositeLit)
						if !ok {
							return true
						}
						hasDataset := false
						for _, element := range tuple.Elts {
							if c, ok := element.(*ast.CallExpr); ok {
								if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "m0Dataset" {
									hasDataset = true
								}
							}
						}
						if hasDataset != subject.dataset {
							return true
						}
						actual := sum(evaluate(tuple))
						expected := sum([]any{1, source, tag, image})
						if subject.dataset {
							expected = sum([]any{1, source, tag, image, commitment})
						}
						if actual != expected {
							t.Fatalf("native/provider hash agreement failed: %s (%s)", subject.function, tag)
						}
						checked++
						return true
					})
				}
			}
			if checked != 3 {
				t.Fatalf("native/provider hash agreement failed: checked %d expressions, want 3", checked)
			}
		})
	}
}

const m0FullHostReason = "full-host census disabled: set WEFT_NATIVE_CENSUS_FULLHOST=1"

func m0FullHostEnabled(value string) bool { return value == "1" }

func m0FullHostGate(value string, skip func(string)) {
	if !m0FullHostEnabled(value) {
		skip(m0FullHostReason)
	}
}
func requireM0FullHost(t *testing.T) {
	t.Helper()
	m0FullHostGate(os.Getenv("WEFT_NATIVE_CENSUS_FULLHOST"), func(reason string) { t.Skip(reason) })
}

func TestM0HandoffFullHostGate(t *testing.T) {
	assertHandoffSkipWiring(t)
	for _, value := range []string{"", "0", "true", "1"} {
		calls := []string{}
		m0FullHostGate(value, func(reason string) { calls = append(calls, reason) })
		if value == "1" {
			if len(calls) != 0 {
				t.Fatal("available full-host path skipped", calls)
			}
		} else if !reflect.DeepEqual(calls, []string{m0FullHostReason}) {
			t.Fatal("disabled full-host path silently passed", value, calls)
		}
	}
}

type handoffFixture struct {
	root, path string
	native     *m0inventory.NativeM0
	selected   m0inventory.NativeM0Selection
	np, pp     public.MaintenanceRequest
	provider   *handoffProcess
	intent     *maintenance.IntentLock
}

func handoffPayload(format string, value any) public.MaintenancePayload {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return public.MaintenancePayload{Format: format, Data: raw, Digest: public.MaintenanceBytesDigest(raw)}
}

func newHandoffFixture(t *testing.T, fullHost bool) *handoffFixture {
	t.Helper()
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	f := &handoffFixture{root: root, path: filepath.Join(root, "daemon.db")}
	store, err := escalation.NewStore(f.path)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err = admissionstore.New(f.path).Resolve(t.Context(), admissionstore.Candidate{Scope: "host", Kind: "enqueue", Key: "fixture", Digest: "digest", Placement: "adhoc", FrozenRequest: []byte(`{"prompt":"fixture"}`)}, func() string { return "fixture-run" }); err != nil {
		t.Fatal(err)
	}
	runtimeRoot := filepath.Join(root, "runtime")
	if err = os.Mkdir(runtimeRoot, 0700); err != nil {
		t.Fatal(err)
	}
	layout, err := runtimepath.Resolve(runtimeRoot, "")
	if err != nil {
		t.Fatal(err)
	}
	authority, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := adhoclease.Config{Path: f.path, Layout: layout, IssuerDirectory: filepath.Join(authority, "issuer")}
	adhoc, err := adhoclease.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = adhoc.Close(); err != nil {
		t.Fatal(err)
	}
	providerPath := filepath.Join(root, "provider", "sdlc.db")
	// Same-package owner fixture bootstraps only its provider store.
	providerStore, err := New(providerPath, root, false)
	if err != nil {
		t.Fatal(err)
	}
	namespace, err := NewSQLiteTaskLeaser(providerStore.DB(), "fixture", nil).DedupNamespaceID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = providerStore.Close(); err != nil {
		t.Fatal(err)
	}
	identity, err := sqliteguard.FileIdentity(f.path)
	if err != nil {
		t.Fatal(err)
	}
	providerIdentity, err := sqliteguard.FileIdentity(providerPath)
	if err != nil {
		t.Fatal(err)
	}
	mappings := []sqliteguard.Mapping{{SourceIdentity: identity, SourceRoot: root, ProviderNamespace: namespace, RepoRoot: root}, {SourceIdentity: providerIdentity, SourceRoot: root, ProviderNamespace: namespace, RepoRoot: root}}
	mapping, err := sqliteguard.MappingDigest(mappings)
	if err != nil {
		t.Fatal(err)
	}
	nativePlan := sqliteguard.Plan{ID: "handoff-plan", ProviderNamespace: namespace, RepoRoot: root, Mappings: mappings, MappingDigest: mapping, SourceFingerprint: public.MaintenanceBytesDigest(nil)}
	nativePayload := handoffPayload("native-maintenance-m0-plan-v2", nativePlan)
	providerPayload := handoffPayload("local-maintenance-plan-v1", map[string]any{"version": 2, "purpose": "ownership-transfer", "migration_id": "handoff-plan", "source_fingerprint": "", "mapping_digest": "", "mappings": []any{map[string]any{"source_identity": providerIdentity, "source_root": root, "destination_namespace": namespace, "destination_root": root, "aliases": []string{}, "missing_reference_policy": "preserve-orphans"}, map[string]any{"source_identity": identity, "source_root": root, "destination_namespace": namespace, "destination_root": root, "aliases": []string{}, "missing_reference_policy": "preserve-orphans"}}})
	prepare := func(owner, id, session string, payload public.MaintenancePayload) public.MaintenanceRequest {
		return public.MaintenanceRequest{Version: 1, Session: public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: owner, StoreID: id, Root: root}, Plan: public.MaintenancePlanRef{PlanID: "handoff-plan", ManifestDigest: public.MaintenanceBytesDigest(nil), Digest: payload.Digest}, SessionID: session, Epoch: "0", PrincipalID: fmt.Sprintf("uid:%d", os.Geteuid())}, Prepare: true, Limit: 64, Payload: payload, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}}
	}
	f.np = prepare("native-history", identity, "handoff-session", nativePayload)
	f.pp = prepare("provider", namespace, "handoff-session", providerPayload)
	host, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	request := maintenance.ProjectCensusRequest{SourceIdentity: identity, ProjectRoot: root, Coordinator: procidentity.NativeProcess{Identity: procidentity.Identity{Exe: host}}}
	if fullHost {
		table, e := procidentity.CaptureIndependentTable(t.Context())
		if e != nil {
			t.Fatalf("BLOCKED: native handoff census unavailable: %v", e)
		}
		request.Host = table.Host
		for _, row := range table.Processes {
			if row.Process.PID == os.Getpid() {
				request.Coordinator = row
			}
		}
	}
	f.selected = m0inventory.NativeM0Selection{Path: f.path, Adhoc: cfg, Census: request, CacheRoot: filepath.Join(root, "absent-cache")}
	f.native, err = m0inventory.OpenInactiveNativeM0(t.Context(), f.selected, f.np)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if e := f.native.Close(); e != nil {
			t.Error(e)
		}
	})
	registry, err := maintenance.NewRegistry(filepath.Join(runtimeRoot, "cohorts"))
	if err != nil {
		t.Fatal(err)
	}
	intent := maintenance.Intent{ID: "handoff", Digest: public.MaintenanceBytesDigest([]byte("handoff")), Interests: []maintenance.Interest{{Root: root, Sources: []string{identity, providerIdentity}}}}
	f.intent, err = registry.Acquire(t.Context(), intent)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.intent.Publish(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if e := f.intent.Close(); e != nil {
			t.Error(e)
		}
	})
	f.provider = &handoffProcess{t: t, selected: handoffProviderSelection{DBPath: providerPath, ProjectRoot: root, Namespace: namespace, Plan: providerPayload}, target: f.pp.Session.Target, discovery: f.pp}
	return f
}

func (f *handoffFixture) prepare(t *testing.T) *m0inventory.PreparedM0Handoff {
	t.Helper()
	nb, pb := f.np, f.pp
	nb.Prepare, nb.Limit, nb.OperationID = false, 0, "native-begin"
	pb.Prepare, pb.Limit, pb.OperationID = false, 0, "provider-begin"
	prepared, err := m0inventory.PrepareM0Handoff(t.Context(), f.native, f.provider, f.intent, maintenance.Census{Complete: true}, f.np, f.pp, nb, pb)
	if err != nil {
		t.Fatal("four observations did not bind two owner sessions", err)
	}
	return prepared
}

type handoffProcess struct {
	t             *testing.T
	selected      handoffProviderSelection
	target        public.MaintenanceTarget
	starts, joins int
	discovery     public.MaintenanceRequest
}

type handoffEndpoint struct {
	writer    *transport.Writer
	reader    *transport.Reader
	discovery public.MaintenanceRequest
	target    public.MaintenanceTarget
	next      int
}

func (e *handoffEndpoint) Preflight(method string, p public.MaintenanceRequest) error {
	_, err := public.EncodeMaintenanceParams(method, p)
	return err
}

func (e *handoffEndpoint) Target(ctx context.Context) (public.MaintenanceTarget, error) {
	result, err := e.Call(ctx, public.MethodMaintenanceSessionState, e.discovery)
	if err != nil {
		return public.MaintenanceTarget{}, err
	}
	return result.Session.Target, nil
}

func (e *handoffEndpoint) Call(_ context.Context, method string, p public.MaintenanceRequest) (public.MaintenanceResult, error) {
	raw, err := public.EncodeMaintenanceParams(method, p)
	if err != nil {
		return public.MaintenanceResult{}, err
	}
	e.next++
	id := fmt.Sprintf("handoff-%d", e.next)
	if err = e.writer.WriteFrame(transport.Request{Type: transport.TypeRequest, Component: "daemon", Method: method, Params: raw, RequestID: id}); err != nil {
		return public.MaintenanceResult{}, err
	}
	frame, err := e.reader.ReadFrame()
	if err != nil {
		return public.MaintenanceResult{}, err
	}
	var response transport.Response
	if err = json.Unmarshal(frame, &response); err != nil {
		return public.MaintenanceResult{}, err
	}
	if response.RequestID != id {
		return public.MaintenanceResult{}, errors.New("framed request binding changed")
	}
	if response.Error != nil {
		return public.MaintenanceResult{}, response.Error
	}
	return public.DecodeMaintenanceResponse(method, p, response.Result)
}

func (p *handoffProcess) WithEndpoint(ctx context.Context, accept func(m0inventory.M0Endpoint) error) (err error) {
	selected, err := json.Marshal(p.selected)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestM0HandoffProviderProcess$", "--", "m0-handoff-provider", string(selected))
	execproc.ConfigureCommand(cmd)
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		return errors.Join(err, input.Close())
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err = cmd.Start(); err != nil {
		return errors.Join(err, input.Close(), output.Close())
	}
	p.starts++
	defer func() {
		closeErr := input.Close()
		waitErr := cmd.Wait()
		p.joins++
		if waitErr != nil {
			waitErr = fmt.Errorf("provider child exit=%v stderr=%q", waitErr, stderr.String())
		}
		err = errors.Join(err, closeErr, waitErr)
	}()
	endpoint := &handoffEndpoint{writer: transport.NewWriter(input), reader: transport.NewReader(output), target: p.target, discovery: p.discovery}
	if err = endpoint.writer.WriteFrame(transport.InitMessage{Type: transport.TypeInit, ProtocolVersion: transport.ProtocolVersion, Capabilities: map[string]bool{}}); err != nil {
		return err
	}
	frame, err := endpoint.reader.ReadFrame()
	if err != nil {
		return err
	}
	var ready transport.InitResponse
	if err = json.Unmarshal(frame, &ready); err != nil {
		return err
	}
	if ready.Type != transport.TypeInitResponse {
		return errors.New("provider readiness acknowledgement unavailable")
	}
	return accept(endpoint)
}

func TestM0HandoffProviderProcess(t *testing.T) {
	for i, arg := range os.Args {
		if arg == "m0-handoff-provider" && i+1 < len(os.Args) {
			var selected handoffProviderSelection
			if err := json.Unmarshal([]byte(os.Args[i+1]), &selected); err != nil {
				t.Fatal(err)
			}
			// T07 drives its real owner directly; T08 separately pins the P09/Serve graph.
			if err := serveHandoffDirectProvider(t.Context(), selected); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
}

func TestM0ProviderCompleteProfileEffects(t *testing.T) {
	requireM0FullHost(t)
	f := newHandoffFixture(t, true)
	prepared := f.prepare(t)
	reached := false
	err := m0inventory.BeginM0Handoff(t.Context(), prepared, func(native, provider m0inventory.M0Endpoint, n, p public.MaintenanceResult) error {
		if n.Session.Target.OwnerID != "native-history" || p.Session.Target.OwnerID != "provider" || n.Session.Target == p.Session.Target || len(n.Checkpoints) != 3 || len(p.Checkpoints) != 1 || len(n.Receipts) != 1 || len(p.Receipts) != 1 {
			t.Fatal("four observations did not bind two owner sessions", n, p)
		}
		for _, result := range []public.MaintenanceResult{n, p} {
			for _, head := range result.Checkpoints {
				if head.Sequence != 0 {
					t.Fatal("initial source head was not zero")
				}
			}
		}
		if f.provider.starts != 2 || f.provider.joins != 1 {
			t.Fatal("provider was alive at final census or not restarted")
		}
		all := append(handoffExportAll(t, native, n), handoffExportAll(t, provider, p)...)
		for _, endpoint := range []struct {
			port    m0inventory.M0Endpoint
			session public.MaintenanceSession
		}{{native, n.Session}, {provider, p.Session}} {
			// P09.Call routes Progress to the real CurrentSession/Execute, never ReadInventory.
			request := public.MaintenanceRequest{Version: 1, Session: endpoint.session, OperationID: "hb-h16-evidence-prepare", Mode: "prepare", Inputs: all, Commands: []public.MaintenanceCommand{}}
			result, e := endpoint.port.Call(t.Context(), public.MethodMaintenanceProgress, request)
			if e != nil {
				return fmt.Errorf("complete data-plus-proof staging rejected: %w", e)
			}
			if len(result.Commands) != 1 || !result.SnapshotRequired || len(result.RequiredSources) != 4 {
				t.Fatal("unprepared handoff command accepted", result)
			}
			recover := handoffState(endpoint.session, "hb-h16-evidence-prepare")
			original, e := endpoint.port.Call(t.Context(), public.MethodMaintenanceSessionState, recover)
			if e != nil {
				return e
			}
			if !reflect.DeepEqual(result.Commands, original.Commands) || !reflect.DeepEqual(result.RequiredSources, original.RequiredSources) || !reflect.DeepEqual(result.Receipts, original.Receipts) || result.SnapshotRequired != original.SnapshotRequired {
				t.Fatal("lost preparation reply changed original command")
			}
			command := result.Commands[0]
			if !m0H16Predicate(command.OperationID) {
				t.Fatal("issued apply operation missed H16 predicate", command.OperationID)
			}
			apply := public.MaintenanceRequest{Version: 1, Session: endpoint.session, OperationID: command.OperationID, Mode: "apply", Inputs: []public.MaintenanceExport{}, Commands: []public.MaintenanceCommand{command}}
			applied, e := endpoint.port.Call(t.Context(), public.MethodMaintenanceProgress, apply)
			if e != nil {
				return e
			}
			recovered, e := endpoint.port.Call(t.Context(), public.MethodMaintenanceSessionState, handoffState(endpoint.session, apply.OperationID))
			if e != nil {
				return e
			}
			if len(applied.Receipts) != 1 || reflect.DeepEqual(applied.Receipts[0].BeforeCheckpoints, applied.Receipts[0].AfterCheckpoints) {
				t.Fatal("apply did not advance a checkpoint")
			}
			if !reflect.DeepEqual(applied.Receipts, recovered.Receipts) || !reflect.DeepEqual(recovered.Receipts[0].AfterCheckpoints, recovered.Checkpoints) {
				t.Fatal("committed receipt and checkpoint diverged")
			}
		}
		reached = true
		t.Log("REACHED: two real fences, full data/proof/image vector, prepare/apply/reply recovery")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reached {
		t.Fatal("handoff assertion not reached")
	}
	if f.provider.starts != f.provider.joins {
		t.Fatal("provider process not joined")
	}
}

func handoffState(session public.MaintenanceSession, operation string) public.MaintenanceRequest {
	return public.MaintenanceRequest{Version: 1, Session: session, OperationID: operation, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}, Limit: 1, Payload: public.MaintenancePayload{Format: "maintenance-state-v1", Data: []byte{}, Digest: public.MaintenanceBytesDigest(nil)}}
}

func handoffExportAll(t *testing.T, endpoint m0inventory.M0Endpoint, begin public.MaintenanceResult) []public.MaintenanceExport {
	t.Helper()
	ctx := t.Context()
	initial := handoffState(begin.Session, "")
	// State/no-operation discovers only RETAINED views, so publish an owner image first.
	sourceID := ""
	for _, head := range begin.Checkpoints {
		if begin.Session.Target.OwnerID == "provider" || strings.HasPrefix(head.SourceID, "history:") {
			sourceID = head.SourceID
			break
		}
	}
	if sourceID == "" {
		t.Fatal("owner-issued source identity unavailable")
	}
	query, err := handoffImageQuery(sourceID)
	if err != nil {
		t.Fatal(err)
	}
	create := public.MaintenanceRequest{Version: 1, Session: begin.Session, OperationID: "handoff-image", Payload: query, MaxBytes: 16384}
	snapshot, err := endpoint.Call(ctx, public.MethodMaintenanceSnapshot, create)
	if err != nil {
		t.Fatal("owner image publication failed", err)
	}
	if len(snapshot.Artifacts) != 1 {
		t.Fatal("owner image missing")
	}
	read := create
	read.ArtifactID = snapshot.Artifacts[0].ArtifactID
	chunks := []public.MaintenanceArtifact{}
	for read.Offset < snapshot.Artifacts[0].SizeBytes {
		result, e := endpoint.Call(ctx, public.MethodMaintenanceSnapshot, read)
		if e != nil {
			t.Fatal(e)
		}
		if len(result.Artifacts) != 1 || len(result.Artifacts[0].Data) == 0 {
			t.Fatal("unverified artifact chunk accepted")
		}
		chunks = append(chunks, result.Artifacts[0])
		read.Offset += uint64(len(result.Artifacts[0].Data))
	}
	if err = (sqliteguard.SnapshotArtifact{Digest: snapshot.Artifacts[0].ContentDigest}).VerifyChunks(snapshot.Artifacts[0], chunks); err != nil {
		t.Fatal("unverified artifact chunk accepted", err)
	}
	recovered, e := endpoint.Call(ctx, public.MethodMaintenanceSessionState, handoffState(begin.Session, create.OperationID))
	if e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(snapshot.Artifacts, recovered.Artifacts) || !reflect.DeepEqual(snapshot.Receipts, recovered.Receipts) {
		t.Fatal("lost snapshot publication changed original artifact")
	}
	exports := append([]public.MaintenanceExport{}, snapshot.Exports...)
	for {
		view, e := endpoint.Call(ctx, public.MethodMaintenanceSessionState, initial)
		if e != nil {
			t.Fatal(e)
		}
		if len(view.Sources) == 0 {
			break
		}
		if len(view.Sources) != 1 {
			t.Fatal("owner view cardinality changed")
		}
		inventory := public.MaintenanceRequest{Version: 1, Session: begin.Session, Payload: view.Sources[0].InventoryRequest, SnapshotID: view.SnapshotID, Limit: 64}
		for {
			page, e := endpoint.Call(ctx, public.MethodMaintenanceSourceInventory, inventory)
			if e != nil {
				t.Fatal(e)
			}
			proof, qe := handoffProofQuery(inventory.Payload)
			if qe != nil {
				t.Fatal(qe)
			}
			if proof {
				for _, export := range page.Exports {
					rows, e := maintenance.DecodeSourceRows(export.Payload)
					if e != nil {
						t.Fatal(e)
					}
					if len(rows.Records) == 0 {
						t.Fatal("session proof became recursive or source drifted")
					}
					for _, format := range rows.RecordFormats {
						if format != public.MethodMaintenanceSessionBegin && format != public.MethodMaintenanceSessionResume {
							t.Fatal("session proof became recursive or source drifted", format)
						}
					}
				}
			}
			exports = append(exports, page.Exports...)
			if page.NextCursor == "" {
				break
			}
			inventory.Cursor = page.NextCursor
		}
		if view.NextCursor == "" {
			break
		}
		initial.Cursor = view.NextCursor
	}
	return exports
}

const m0H16PreparationID = "hb-h16-evidence-prepare"

func m0H16Predicate(operation string) bool {
	return operation == "m0a:"+public.MaintenanceBytesDigest([]byte(m0H16PreparationID))
}

func TestM0H16IssuedOperationPredicate(t *testing.T) {
	issued := "m0a:" + public.MaintenanceBytesDigest([]byte(m0H16PreparationID))
	for _, operation := range []string{issued, "hb-h16-evidence-apply", "", "m0a:" + public.MaintenanceBytesDigest([]byte("other-prepare")), issued + "x"} {
		if m0H16Predicate(operation) != (operation == issued) {
			t.Fatal("H16 predicate selected wrong issued operation", operation)
		}
	}
}

type handoffProviderSelection struct {
	DBPath, ProjectRoot, Namespace string
	Plan                           public.MaintenancePayload
}

func serveHandoffDirectProvider(ctx context.Context, selected handoffProviderSelection) (err error) {
	reader, writer := transport.NewReader(os.Stdin), transport.NewWriter(os.Stdout)
	frame, err := reader.ReadFrame()
	if err != nil {
		return err
	}
	var init transport.InitMessage
	if err = json.Unmarshal(frame, &init); err != nil {
		return err
	}
	if init.Type != transport.TypeInit {
		return errors.New("direct owner init missing")
	}
	if err = writer.WriteFrame(transport.InitResponse{Type: transport.TypeInitResponse, ProtocolVersion: transport.ProtocolVersion}); err != nil {
		return err
	}
	var owner *M0ProviderOwner
	defer func() {
		if owner != nil {
			err = errors.Join(err, owner.Close())
		}
	}()
	for {
		frame, e := reader.ReadFrame()
		if errors.Is(e, io.EOF) {
			return nil
		}
		if e != nil {
			return e
		}
		var request transport.Request
		if e = json.Unmarshal(frame, &request); e != nil {
			return e
		}
		p, e := public.DecodeMaintenanceParams(request.Method, request.Params)
		if e == nil {
			e = PreflightM0Provider(selected.Plan, request.Method, p)
		}
		if e == nil && (p.Session.Target != (public.MaintenanceTarget{OwnerID: "provider", StoreID: selected.Namespace, Root: selected.ProjectRoot}) || p.Session.PrincipalID != fmt.Sprintf("uid:%d", os.Geteuid()) || os.Getenv("WEFT_WORKER_CREDENTIAL") != "") {
			e = sqliteguard.ErrConflict
		}
		if e == nil && owner == nil {
			owner, e = OpenM0Provider(ctx, M0ProviderSelection{DBPath: selected.DBPath, ProjectRoot: selected.ProjectRoot, Namespace: selected.Namespace}, selected.Plan)
		}
		var result public.MaintenanceResult
		if e == nil {
			result, e = callHandoffDirectProvider(ctx, owner, selected, request.Method, p)
		}
		response := transport.Response{Type: transport.TypeResponse, RequestID: request.RequestID}
		if e == nil {
			response.Result, e = public.EncodeMaintenanceResult(request.Method, result)
		}
		if e != nil {
			var protocol *transport.ProtocolError
			if errors.As(e, &protocol) {
				response.Error = protocol
			} else {
				response.Error = public.MaintenanceError("INTERNAL_ERROR", "maintenance_storage_unavailable", request.Method, p.OperationID, p.Session.SessionID)
			}
		}
		if e = writer.WriteFrame(response); e != nil {
			return e
		}
	}
}
func callHandoffDirectProvider(ctx context.Context, owner *M0ProviderOwner, selected handoffProviderSelection, method string, p public.MaintenanceRequest) (out public.MaintenanceResult, err error) {
	switch method {
	case public.MethodMaintenanceSessionState:
		if p.Prepare {
			out, err = owner.Prepare(ctx, p)
			out.Session.Plan.Digest = out.Payload.Digest
			return out, err
		}
		if p.OperationID != "" {
			return owner.ReadSession(ctx, p)
		}
		out, err = owner.ReadM0Views(ctx, p)
		if out.Phase == "legacy" {
			out.Phase = "available"
		}
		return out, err
	case public.MethodMaintenanceSessionBegin:
		local, e := decodeLocalMaintenancePlan(p.Payload, false)
		if e != nil {
			return out, e
		}
		plan, e := providerM0Plan(local, M0ProviderSelection{DBPath: selected.DBPath, ProjectRoot: selected.ProjectRoot, Namespace: selected.Namespace})
		if e != nil {
			return out, e
		}
		session, e := owner.BeginMaintenanceSession(ctx, plan, p)
		if e != nil {
			return out, e
		}
		return session.OriginalSessionResult(ctx, method, p)
	case public.MethodMaintenanceSessionResume:
		session, e := owner.ResumeSession(ctx, p)
		if e != nil {
			return out, e
		}
		return session.OriginalSessionResult(ctx, method, p)
	case public.MethodMaintenanceSourceInventory:
		return owner.ReadInventory(ctx, p)
	case public.MethodMaintenanceSnapshot:
		if p.ArtifactID != "" {
			return owner.ReadRetainedArtifact(ctx, p)
		}
	}
	session, e := owner.CurrentSession(ctx, p.Session)
	if e != nil {
		return out, e
	}
	return session.Execute(ctx, method, p)
}

func TestM0ProviderViewNamespaceLive(t *testing.T) {
	requireM0FullHost(t)
	f := newHandoffFixture(t, true)
	prepared := f.prepare(t)
	reached := false
	err := m0inventory.BeginM0Handoff(t.Context(), prepared, func(native, provider m0inventory.M0Endpoint, n, p public.MaintenanceResult) error {
		inputs := append(handoffExportAll(t, native, n), handoffExportAll(t, provider, p)...)
		base := public.MaintenanceRequest{Version: 1, Session: p.Session, OperationID: "views-positive", Mode: "prepare", Inputs: inputs, Commands: []public.MaintenanceCommand{}}
		if _, e := provider.Call(t.Context(), public.MethodMaintenanceProgress, base); e != nil {
			return fmt.Errorf("complete data-plus-proof staging rejected: %w", e)
		}
		index := -1
		for i, input := range inputs {
			if input.Kind != "records" || input.Payload.Format != maintenance.SourceRowsFormat {
				continue
			}
			rows, e := maintenance.DecodeSourceRows(input.Payload)
			if e != nil {
				return e
			}
			if len(rows.RecordFormats) > 0 && rows.RecordFormats[0] == public.MethodMaintenanceSessionBegin {
				index = i
				break
			}
		}
		if index < 0 {
			t.Fatal("proof-view control not reached")
		}
		missing := base
		missing.OperationID = "missing-view"
		missing.Inputs = append(append([]public.MaintenanceExport{}, inputs[:index]...), inputs[index+1:]...)
		if _, e := provider.Call(t.Context(), public.MethodMaintenanceProgress, missing); e == nil {
			t.Fatal("unprepared handoff command accepted")
		}
		extra := inputs[index]
		extra.SnapshotID = "m0v:" + public.MaintenanceBytesDigest([]byte("foreign-image-view"))
		relabeled := base
		relabeled.OperationID = "foreign-view"
		relabeled.Inputs = append(append([]public.MaintenanceExport{}, inputs...), extra)
		// Payload and base dataset remain unchanged; the codec/session recomputes the
		// neutral request commitment over the new, syntactically valid view label.
		if _, e := provider.Call(t.Context(), public.MethodMaintenanceProgress, relabeled); e == nil {
			t.Fatal("cross-view handoff accepted")
		}
		duplicate := base
		duplicate.OperationID = "duplicate-complete-view"
		duplicate.Inputs = append(append([]public.MaintenanceExport{}, inputs...), inputs[index])
		if _, e := provider.Call(t.Context(), public.MethodMaintenanceProgress, duplicate); e == nil {
			t.Fatal("duplicate complete view accepted")
		}
		base.OperationID = "views-restored"
		if _, e := provider.Call(t.Context(), public.MethodMaintenanceProgress, base); e != nil {
			return e
		}
		reached = true
		t.Log("REACHED: complete staging and missing/foreign/duplicate view refusals without effects")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reached {
		t.Fatal("view/refusal assertion not reached")
	}
}

func assertHandoffSkipWiring(t *testing.T) {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("full-host skip source unavailable")
	}
	source, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, decl := range source.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "requireM0FullHost" {
			continue
		}
		gates, skips, envs := 0, 0, 0
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "m0FullHostGate" {
				gates++
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "t" && sel.Sel.Name == "Skip" {
					skips++
				}
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "os" && sel.Sel.Name == "Getenv" && len(call.Args) == 1 {
					if value, ok := call.Args[0].(*ast.BasicLit); ok && value.Value == `"WEFT_NATIVE_CENSUS_FULLHOST"` {
						envs++
					}
				}
			}
			return true
		})
		found = gates == 1 && skips == 1 && envs == 1
	}
	if !found {
		t.Fatal("full-host named skip changed into pass")
	}
}

// handoffImageQuery aligns the fixture to the selected owner's production codec.
func handoffImageQuery(sourceID string) (public.MaintenancePayload, error) {
	if strings.HasPrefix(sourceID, "provider:") {
		// Same owner composer as providerSource, maintenance_sources.go:75-85.
		return localQueryPayload(localMaintenanceQuery{Version: 1, Query: "backup-image", SourceIdentity: strings.TrimPrefix(sourceID, "provider:"), Selection: "complete-store"})
	}
	return maintenance.EncodeSourceQuery(maintenance.SourceQuery{Version: 1, SourceID: sourceID, Representation: "image"})
}

func TestHandoffImageQueryUsesOwnerRequest(t *testing.T) {
	f := newM0ProviderFixture(t)
	owner, err := OpenM0Provider(t.Context(), f.selected, f.payload)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := owner.Close(); err != nil {
			t.Error(err)
		}
	}()
	prepared, err := owner.Prepare(t.Context(), f.request(t))
	if err != nil {
		t.Fatal(err)
	}
	query, err := handoffImageQuery(prepared.Sources[0].SourceID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(query, prepared.Sources[0].SnapshotRequest) {
		t.Fatal("handoff Snapshot query differs from owner-issued request")
	}
}

// Select the same proof view as each production owner's closed query codec.
func handoffProofQuery(payload public.MaintenancePayload) (bool, error) {
	if payload.Format == "local-maintenance-query-v1" {
		query, err := decodeLocalMaintenanceQuery(payload, public.MethodMaintenanceSourceInventory)
		return query.Selection == "session-proof", err
	}
	query, err := maintenance.DecodeSourceQuery(payload)
	return strings.HasPrefix(query.SourceID, "session-proof:"), err
}
